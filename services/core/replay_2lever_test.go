package main

import (
	"database/sql"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"betadaemon/core/filter"
	"betadaemon/core/model/stubbington"
	"betadaemon/core/mpc"
	"betadaemon/core/optimizer"
	"betadaemon/core/solver"

	_ "github.com/mattn/go-sqlite3"
)

type replayMealCluster struct {
	Start    time.Time
	End      time.Time
	Name     string
	CarbsG   float64
	FatG     float64
	ProteinG float64
}

type replayBolusCluster struct {
	Start       time.Time
	End         time.Time
	Units       float64
	HasExtended bool
}

type highDynamicWindow struct {
	Start      time.Time
	End        time.Time
	Kind       string // "high_fat_meal", "large_bolus", "both"
	Label      string
	FatG       float64
	CarbsG     float64
	BolusU     float64
	IsDec7Pizz bool
	IsDec7Sush bool
}

type replayHorizonStats struct {
	Count int
	Sum   float64
	SumSq float64
	SumAb float64
}

func (s *replayHorizonStats) add(actual, pred float64) {
	if math.IsNaN(actual) || math.IsNaN(pred) || math.IsInf(actual, 0) || math.IsInf(pred, 0) {
		return
	}
	r := actual - pred
	s.Count++
	s.Sum += r
	s.SumSq += r * r
	s.SumAb += math.Abs(r)
}

func (s replayHorizonStats) metrics() (rmse, mae, meanSigned float64) {
	if s.Count == 0 {
		return 0, 0, 0
	}
	n := float64(s.Count)
	return math.Sqrt(s.SumSq / n), s.SumAb / n, s.Sum / n
}

func combineHorizonStats(stats [4]replayHorizonStats) replayHorizonStats {
	var out replayHorizonStats
	for _, s := range stats {
		out.Count += s.Count
		out.Sum += s.Sum
		out.SumSq += s.SumSq
		out.SumAb += s.SumAb
	}
	return out
}

type replay2LeverConfig struct {
	Name          string
	FatBrakeScale float64
	Lever2Kind    string // "baseline", "ism", "ktr", "custom"
	Lever2Scale   float64
	CustomParams  []float64
}

type pizzaCheckpoint struct {
	Timestamp   time.Time
	OffsetMin   float64
	ActualBG    float64
	Source      string
	HasActual   bool
	BaseEnKFPri float64
	TopEnKFPri  float64
	EnKFPrior   float64
	OpenLoopBG  float64
	OpenLoop02  float64
	CarbPull    float64
	InsulinPull float64
	NetFlux     float64
	Leader      string
}

type baselineOpenLoopSample struct {
	AnchorTS   time.Time
	TargetTS   time.Time
	HorizonMin int
	Actual     float64
	Pred       float64
}

type replay2LeverResult struct {
	Cfg replay2LeverConfig

	// Open-loop horizon stats: [0]=30m, [1]=60m, [2]=120m, [3]=180m
	HighDynHorizon  [4]replayHorizonStats
	BaselineHorizon [4]replayHorizonStats

	// Causal EnKF prior residuals (actual - diag.PriorMean)
	EnKFHighDyn       replayHorizonStats
	EnKFBaseline      replayHorizonStats
	EnKFLargeBolusAll replayHorizonStats
	EnKFLargeEarly    replayHorizonStats // 0-90m
	EnKFLargeMidLate  replayHorizonStats // 90-240m

	// High-fat early CARB SURGE diagnostics (0-90m after >=15g fat meal; pre-rescue 0-95m for Dec7 pizza)
	HighFatSurgeWindows       int
	HighFatTotalWindows       int
	Dec7PizzaPeakEarlyNet     float64
	Dec7PizzaEarlySurge       bool
	Dec7PizzaPreRescuePeakNet float64
	Dec7PizzaPreRescueSurge   bool
	Dec7SushiPeakEarlyNet     float64
	Dec7SushiEarlySurge       bool

	// Per-timestamp causal traces for Dec 7 windows (populated when captureTrace == true)
	PizzaEnKFTrace      map[int64]pizzaCheckpoint
	PizzaOpenLoop       []pizzaCheckpoint // Open-loop from pre-sequence anchor (03:39 UTC / 21:39 CST, BG=81)
	PizzaOpenPre        []pizzaCheckpoint // Open-loop from pre-pizza anchor (02:15 UTC / 20:15 CST, BG=204)
	SushiEnKFTrace      map[int64]pizzaCheckpoint
	BaselineOpenLoopPts []baselineOpenLoopSample
}

type replayDataset struct {
	DBPath          string
	StartUTC        time.Time
	EndUTC          time.Time
	EvalStartUTC    time.Time
	WeightKg        float64
	ChampParams     []float64
	Steps           []mpc.TimeStep
	StepStartUTC    time.Time
	BGs             []rawBGEvent
	CleanBoluses    []BolusEvent
	RawBoluses      []rawBolusEvent
	MealClusters    []replayMealCluster
	BolusClusters   []replayBolusCluster
	HDWindows       []highDynamicWindow
	HighFatWindows  []highDynamicWindow
	Exclusions      []ExclusionWindow
	MedDoses        []optimizer.MedicationDose
	SiteTimes       []time.Time
	SensorTimes     []time.Time
	FirstObsIdx     int
	WarmObsTime     time.Time
	PizzaAnchor339  time.Time
	PizzaAnchor215  time.Time
	PizzaEndUTC     time.Time
	SushiAnchor2255 time.Time
	SushiEndUTC     time.Time
}

func clusterMealsForHighDynamic(meals []struct {
	ts       time.Time
	name     string
	carbsG   float64
	fatG     float64
	proteinG float64
}) []replayMealCluster {
	if len(meals) == 0 {
		return nil
	}
	sorted := append([]struct {
		ts       time.Time
		name     string
		carbsG   float64
		fatG     float64
		proteinG float64
	}(nil), meals...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].ts.Before(sorted[j].ts) })

	var clusters []replayMealCluster
	var cur replayMealCluster
	for i, m := range sorted {
		if i == 0 || m.ts.Sub(cur.End) > 15*time.Minute {
			if i > 0 {
				clusters = append(clusters, cur)
			}
			cur = replayMealCluster{
				Start:    m.ts.UTC(),
				End:      m.ts.UTC(),
				Name:     strings.TrimSpace(m.name),
				CarbsG:   m.carbsG,
				FatG:     m.fatG,
				ProteinG: m.proteinG,
			}
			continue
		}
		cur.End = m.ts.UTC()
		cur.CarbsG += m.carbsG
		cur.FatG += m.fatG
		cur.ProteinG += m.proteinG
		if nm := strings.TrimSpace(m.name); nm != "" {
			if cur.Name == "" {
				cur.Name = nm
			} else if !strings.Contains(cur.Name, nm) {
				cur.Name += " + " + nm
			}
		}
	}
	clusters = append(clusters, cur)
	return clusters
}

func clusterBolusesForHighDynamic(boluses []rawBolusEvent) []replayBolusCluster {
	clean := deduplicateBoluses(boluses)
	if len(clean) == 0 {
		return nil
	}
	sort.Slice(clean, func(i, j int) bool { return clean[i].ts.Before(clean[j].ts) })

	var clusters []replayBolusCluster
	var cur replayBolusCluster
	for i, b := range clean {
		ts := b.ts.UTC()
		if i == 0 || ts.Sub(cur.End) > 15*time.Minute {
			if i > 0 {
				clusters = append(clusters, cur)
			}
			cur = replayBolusCluster{
				Start:       ts,
				End:         ts,
				Units:       b.units,
				HasExtended: b.durationMin > 0,
			}
			continue
		}
		cur.End = ts
		cur.Units += b.units
		if b.durationMin > 0 {
			cur.HasExtended = true
		}
	}
	clusters = append(clusters, cur)
	return clusters
}

func buildHighDynamicWindows(mealClusters []replayMealCluster, bolusClusters []replayBolusCluster) (allWindows []highDynamicWindow, highFatWindows []highDynamicWindow) {
	for _, mc := range mealClusters {
		if mc.FatG >= 15.0 {
			lower := strings.ToLower(mc.Name)
			w := highDynamicWindow{
				Start:      mc.Start,
				End:        mc.Start.Add(240 * time.Minute),
				Kind:       "high_fat_meal",
				Label:      mc.Name,
				FatG:       mc.FatG,
				CarbsG:     mc.CarbsG,
				IsDec7Pizz: strings.Contains(lower, "pizza") && mc.Start.UTC().Format("2006-01-02") == "2026-12-08",
				IsDec7Sush: (strings.Contains(lower, "california") || strings.Contains(lower, "egg roll")) && mc.Start.UTC().Format("2006-01-02") == "2026-12-07",
			}
			allWindows = append(allWindows, w)
			highFatWindows = append(highFatWindows, w)
		}
	}
	for _, bc := range bolusClusters {
		if bc.Units >= 8.0 {
			kind := "large_bolus"
			if bc.HasExtended {
				kind = "large_bolus_ext"
			}
			allWindows = append(allWindows, highDynamicWindow{
				Start:  bc.Start,
				End:    bc.Start.Add(240 * time.Minute),
				Kind:   kind,
				Label:  fmt.Sprintf("%.2fU bolus", bc.Units),
				BolusU: bc.Units,
			})
		}
	}
	sort.Slice(allWindows, func(i, j int) bool { return allWindows[i].Start.Before(allWindows[j].Start) })
	sort.Slice(highFatWindows, func(i, j int) bool { return highFatWindows[i].Start.Before(highFatWindows[j].Start) })
	return allWindows, highFatWindows
}

func isInHighDynamicWindow(ts time.Time, windows []highDynamicWindow) bool {
	u := ts.UTC()
	for _, w := range windows {
		if !u.Before(w.Start) && !u.After(w.End) {
			return true
		}
	}
	return false
}

func querySensorChangesFromConn(conn *sql.DB, endUTC time.Time) []time.Time {
	if conn == nil {
		return nil
	}
	rows, err := conn.Query(
		`SELECT timestamp FROM sensor_changes WHERE datetime(timestamp) <= datetime(?) ORDER BY datetime(timestamp) ASC`,
		endUTC.UTC().Format("2006-01-02 15:04:05"),
	)
	if err != nil {
		return nil
	}
	defer rows.Close()
	var out []time.Time
	for rows.Next() {
		var tsStr string
		if rows.Scan(&tsStr) == nil {
			if ts, pErr := parseFlexibleTimestamp(tsStr); pErr == nil {
				out = append(out, ts.UTC())
			}
		}
	}
	return out
}

func loadReplayDatasetReadOnly(dbPath string, days int) (*replayDataset, error) {
	absPath, err := filepath.Abs(dbPath)
	if err != nil {
		return nil, err
	}
	if _, statErr := os.Stat(absPath); statErr != nil {
		return nil, statErr
	}
	dsn := fmt.Sprintf("file:%s?mode=ro&_query_only=1", absPath)
	conn, err := sql.Open("sqlite3", dsn)
	if err != nil {
		return nil, err
	}
	defer conn.Close()

	var maxBGStr sql.NullString
	if err := conn.QueryRow(`SELECT MAX(timestamp) FROM bg_readings WHERE value_mgdl > 0`).Scan(&maxBGStr); err != nil || !maxBGStr.Valid {
		return nil, fmt.Errorf("failed to find latest bg_readings timestamp: %v", err)
	}
	maxBG, err := parseFlexibleTimestamp(maxBGStr.String)
	if err != nil {
		return nil, err
	}

	endUTC := maxBG.UTC().Add(5 * time.Minute)
	evalStartUTC := endUTC.AddDate(0, 0, -days)
	simLookbackStart := evalStartUTC.Add(-48 * time.Hour)

	startStr := simLookbackStart.Format("2006-01-02 15:04:05")
	endStr := endUTC.Format("2006-01-02 15:04:05")
	loc := time.Local

	bgs := queryReportBGs(conn, startStr, endStr, loc)
	exclusions, _ := fetchExclusionsFromConn(conn, simLookbackStart, endUTC.Add(5*time.Minute))

	warmObsIdx := -1
	for i, b := range bgs {
		if b.source == "fingerstick_hi" || b.value <= 0 {
			continue
		}
		src := normalizeBacktestBGSource(b.source, "cgm")
		if src == "cgm" && IsTimestampExcludedByReasons(b.ts.UTC(), exclusions, "bad_sensor") {
			continue
		}
		if !b.ts.UTC().Before(evalStartUTC) || warmObsIdx == -1 {
			if !b.ts.UTC().Before(evalStartUTC) && warmObsIdx == -1 {
				warmObsIdx = i
				break
			}
		}
	}
	// If there are readings earlier in [evalStartUTC, endUTC), pick the earliest reading in simLookbackStart..endUTC
	// that starts at or near evalStartUTC, or earliest available in window.
	warmObsIdx = -1
	for i, b := range bgs {
		if b.source == "fingerstick_hi" || b.value <= 0 {
			continue
		}
		src := normalizeBacktestBGSource(b.source, "cgm")
		if src == "cgm" && IsTimestampExcludedByReasons(b.ts.UTC(), exclusions, "bad_sensor") {
			continue
		}
		warmObsIdx = i
		break
	}
	if warmObsIdx == -1 {
		return nil, fmt.Errorf("no valid BG readings found in %s .. %s", startStr, endStr)
	}

	type rawMealFull struct {
		ts                            time.Time
		name                          string
		carbs, fat, protein, su, fi, gi float64
	}
	var meals []rawMealFull
	if rows, qErr := conn.Query(`SELECT timestamp, COALESCE(name,''), carbs_g, fat_g, protein_g, COALESCE(sugar_g,0), COALESCE(fiber_g,0), COALESCE(glycemic_index,0)
		FROM meals
		WHERE datetime(timestamp) >= datetime(?) AND datetime(timestamp) < datetime(?)
		ORDER BY datetime(timestamp) ASC`, startStr, endStr); qErr == nil {
		for rows.Next() {
			var tsStr, name string
			var rm rawMealFull
			if scanErr := rows.Scan(&tsStr, &name, &rm.carbs, &rm.fat, &rm.protein, &rm.su, &rm.fi, &rm.gi); scanErr == nil {
				if ts, pErr := parseFlexibleTimestamp(tsStr); pErr == nil {
					rm.ts = ts.UTC()
					rm.name = name
					meals = append(meals, rm)
				}
			}
		}
		rows.Close()
	}

	bolusQueryStartStr := simLookbackStart.Add(-4 * time.Hour).Format("2006-01-02 15:04:05")
	rawBoluses := queryReportBoluses(conn, bolusQueryStartStr, endStr, loc)
	bolusEvents := make([]BolusEvent, 0, len(rawBoluses))
	for _, b := range rawBoluses {
		bolusEvents = append(bolusEvents, BolusEvent{Timestamp: b.ts.UTC(), Units: b.units})
	}
	cleanBoluses := deduplicateBolusEvents(bolusEvents)

	basals := queryReportBasals(conn, endStr)
	oldestPositiveBasal := 1.0
	for _, br := range basals {
		if br.rate > 0 {
			oldestPositiveBasal = br.rate
			break
		}
	}
	basalRateAt := func(t time.Time) float64 {
		var chosen *rawBasalChange
		for i := range basals {
			if !basals[i].ts.After(t) {
				chosen = &basals[i]
			} else {
				break
			}
		}
		if chosen != nil {
			return chosen.rate
		}
		return oldestPositiveBasal
	}

	type activityEntry struct {
		ts    time.Time
		steps float64
	}
	var activities []activityEntry
	if rows, qErr := conn.Query(`SELECT timestamp, steps FROM activity_data
		WHERE steps > 0 AND datetime(timestamp) >= datetime(?) AND datetime(timestamp) < datetime(?)
		ORDER BY datetime(timestamp) ASC`, startStr, endStr); qErr == nil {
		for rows.Next() {
			var tsStr string
			var st float64
			if scanErr := rows.Scan(&tsStr, &st); scanErr == nil && st > 0 {
				if ts, pErr := parseFlexibleTimestamp(tsStr); pErr == nil {
					activities = append(activities, activityEntry{ts: ts.UTC(), steps: st})
				}
			}
		}
		rows.Close()
	}

	siteChanges := queryReportSiteChanges(conn, endStr, loc)
	siteTimes := make([]time.Time, 0, len(siteChanges))
	for _, sc := range siteChanges {
		siteTimes = append(siteTimes, sc.ts.UTC())
	}
	sensorTimes := querySensorChangesFromConn(conn, endUTC)
	rawMeds, _ := fetchMedicationDosesFromConn(conn, simLookbackStart.Add(-48*time.Hour), endUTC.Add(5*time.Minute))
	optMeds := make([]optimizer.MedicationDose, 0, len(rawMeds))
	for _, md := range rawMeds {
		optMeds = append(optMeds, optimizer.MedicationDose{
			ID:         md.ID,
			Timestamp:  md.Timestamp,
			Medication: md.Medication,
			DoseMg:     md.DoseMg,
			Notes:      md.Notes,
		})
	}

	firstObs := bgs[warmObsIdx]
	simStart := firstObs.ts.UTC()
	if len(meals) > 0 && meals[0].ts.Before(simStart) {
		simStart = meals[0].ts
	}
	for _, b := range rawBoluses {
		if !b.ts.Before(simLookbackStart) && b.ts.Before(simStart) {
			simStart = b.ts.UTC()
			break
		}
	}
	simStart = simStart.Truncate(5 * time.Minute)
	numSteps := int(math.Ceil(endUTC.Sub(simStart).Minutes() / 5.0))
	steps := make([]mpc.TimeStep, numSteps)
	lastMealTime := fetchLastMealBeforeFromConn(conn, simStart)
	mealPtr := 0
	for mealPtr < len(meals) && meals[mealPtr].ts.Before(simStart) {
		if meals[mealPtr].carbs > 0 {
			lastMealTime = meals[mealPtr].ts
		}
		mealPtr++
	}
	actPtr := 0
	for actPtr < len(activities) && activities[actPtr].ts.Before(simStart) {
		actPtr++
	}

	for i := 0; i < numSteps; i++ {
		t := simStart.Add(time.Duration(i*5) * time.Minute)
		tEnd := t.Add(5 * time.Minute)
		localT := t.In(loc)
		hr := float64(localT.Hour()) + float64(localT.Minute())/60.0

		var sumCarbs, sumFat, sumProt, sumSugar, sumFiber, giNum float64
		for mealPtr < len(meals) && meals[mealPtr].ts.Before(tEnd) {
			m := meals[mealPtr]
			sumCarbs += m.carbs
			sumFat += m.fat
			sumProt += m.protein
			sumSugar += m.su
			sumFiber += m.fi
			if m.carbs > 0 && m.gi > 0 {
				giNum += m.carbs * m.gi
			}
			if m.carbs > 0 {
				lastMealTime = m.ts
			}
			mealPtr++
		}
		var weightedGI float64
		if sumCarbs > 0 {
			weightedGI = giNum / sumCarbs
		}
		tsm := t.Sub(lastMealTime).Minutes()
		if tsm < 0 {
			tsm = 0
		}
		var stepSum float64
		for actPtr < len(activities) && activities[actPtr].ts.Before(tEnd) {
			stepSum += activities[actPtr].steps
			actPtr++
		}

		steps[i] = mpc.TimeStep{
			Timestamp:     t.Format(time.RFC3339),
			CarbsG:        sumCarbs,
			FatG:          sumFat,
			ProteinG:      sumProt,
			SugarsG:       sumSugar,
			FiberG:        sumFiber,
			GlycemicIndex: weightedGI,
			BasalRateUHr:  basalRateAt(tEnd),
			TimeSin:       math.Sin(2.0 * math.Pi * hr / 24.0),
			TimeCos:       math.Cos(2.0 * math.Pi * hr / 24.0),
			TimeSinceMeal: tsm,
			StepRate:      stepSum / 5.0,
		}
	}

	for _, b := range rawBoluses {
		if b.durationMin > 0 || b.ts.Before(simStart) || !b.ts.Before(endUTC) {
			continue
		}
		idx := int(b.ts.Sub(simStart).Minutes() / 5.0)
		if idx >= 0 && idx < numSteps {
			steps[idx].ActiveInsulin += b.units
		}
	}
	steps = spreadMealMacros(DeduplicateBolusesInHistory(steps))
	applyExtendedBolusesToHistoryUntil(conn, simStart, steps, endUTC)

	weight := 81.87
	if w, _, wErr := queryPatientProfileWeight(conn); wErr == nil && w > 30.0 && w < 250.0 {
		weight = w
	}
	champParams := fetchChampionParamsFromConn(conn)

	var mealInputs []struct {
		ts       time.Time
		name     string
		carbsG   float64
		fatG     float64
		proteinG float64
	}
	for _, m := range meals {
		if !m.ts.Before(evalStartUTC) {
			mealInputs = append(mealInputs, struct {
				ts       time.Time
				name     string
				carbsG   float64
				fatG     float64
				proteinG float64
			}{ts: m.ts, name: m.name, carbsG: m.carbs, fatG: m.fat, proteinG: m.protein})
		}
	}
	var bolusInputs []rawBolusEvent
	for _, b := range rawBoluses {
		if !b.ts.Before(evalStartUTC) {
			bolusInputs = append(bolusInputs, b)
		}
	}
	mealClusters := clusterMealsForHighDynamic(mealInputs)
	bolusClusters := clusterBolusesForHighDynamic(bolusInputs)
	hdWindows, hfWindows := buildHighDynamicWindows(mealClusters, bolusClusters)

	pizzaAnchor339, _ := time.Parse(time.RFC3339, "2026-12-08T03:39:17Z")
	pizzaAnchor215, _ := time.Parse(time.RFC3339, "2026-12-08T02:15:44Z")
	pizzaEnd, _ := time.Parse(time.RFC3339, "2026-12-08T16:05:00Z")
	sushiAnchor2255, _ := time.Parse(time.RFC3339, "2026-12-07T22:55:34Z")
	sushiEnd, _ := time.Parse(time.RFC3339, "2026-12-08T03:30:00Z")

	return &replayDataset{
		DBPath:          absPath,
		StartUTC:        simLookbackStart,
		EndUTC:          endUTC,
		EvalStartUTC:    evalStartUTC,
		WeightKg:        weight,
		ChampParams:     champParams,
		Steps:           steps,
		StepStartUTC:    simStart,
		BGs:             bgs,
		CleanBoluses:    cleanBoluses,
		RawBoluses:      rawBoluses,
		MealClusters:    mealClusters,
		BolusClusters:   bolusClusters,
		HDWindows:       hdWindows,
		HighFatWindows:  hfWindows,
		Exclusions:      exclusions,
		MedDoses:        optMeds,
		SiteTimes:       siteTimes,
		SensorTimes:     sensorTimes,
		FirstObsIdx:     warmObsIdx,
		WarmObsTime:     firstObs.ts.UTC(),
		PizzaAnchor339:  pizzaAnchor339,
		PizzaAnchor215:  pizzaAnchor215,
		PizzaEndUTC:     pizzaEnd,
		SushiAnchor2255: sushiAnchor2255,
		SushiEndUTC:     sushiEnd,
	}, nil
}

func stepModelOpenLoop5Min(sm *stubbington.StubbingtonModel, step mpc.TimeStep, stepTime time.Time, scratch *solver.ScratchBuffer) {
	activityLevel := step.StepRate / 120.0
	if activityLevel < 0 {
		activityLevel = 0
	} else if activityLevel > 1.0 {
		activityLevel = 1.0
	}
	if step.BasalRateUHr >= 0 {
		sm.SetBasalRate(step.BasalRateUHr)
	}
	sm.SetTimeSinceMeal(step.TimeSinceMeal)
	if !stepTime.IsZero() {
		localTS := stepTime.Local()
		sm.SetWallClockHour(float64(localTS.Hour()) + float64(localTS.Minute())/60.0)
	}
	sm.SetActivityLevel(activityLevel)

	if step.CarbsG > 0 || step.FatG > 0 || step.ProteinG > 0 {
		prevEGP := sm.EGPOffset
		sm.AddMeal(step.CarbsG, step.SugarsG, step.FatG, step.ProteinG, step.FiberG, step.GlycemicIndex)
		sm.EGPOffset = prevEGP * 0.5
	}
	if step.ActiveInsulin > 0 {
		sm.AddInsulin(step.ActiveInsulin)
	}

	baseBasalUHr := sm.BasalRateUHr
	useBasalWave := step.ExtendedInsulinUHr > 0 && !sm.EnableAutoBasal
	if useBasalWave {
		sm.SetBasalRate(baseBasalUHr + step.ExtendedInsulinUHr)
	}
	for sub := 0.0; sub < 5.0; sub += 1.0 {
		if step.ExtendedInsulinUHr > 0 && !useBasalWave {
			sm.AddInsulin(step.ExtendedInsulinUHr / 60.0)
		}
		next := solver.IntegrateFast(sub, sm.GetStateVector(), 1.0, sm.EquationsInto, scratch)
		sm.SetStateVector(next)
	}
	if useBasalWave {
		sm.SetBasalRate(baseBasalUHr)
	}
}

type rolloutPoint struct {
	ts          time.Time
	plasmaBG    float64
	cgmBG       float64
	carbPull    float64
	insulinPull float64
	netFlux     float64
	leader      string
}

func rolloutOpenLoopFromPosterior(
	ds *replayDataset,
	post *stubbington.StubbingtonModel,
	startStepIdx int,
	startTime time.Time,
	maxHorizonMin int,
	medIdx int,
) []rolloutPoint {
	clone := post.Clone().(*stubbington.StubbingtonModel)
	scratch := solver.NewScratchBuffer(stubbington.NumStates)
	numRollSteps := int(math.Ceil(float64(maxHorizonMin) / 5.0))
	pts := make([]rolloutPoint, 0, numRollSteps+1)
	cp0, ip0 := ExtractFluxRatesMgDlMin(clone)
	fp0 := MakeFluxPoint(startTime, 0, cp0, ip0)
	pts = append(pts, rolloutPoint{
		ts:          startTime,
		plasmaBG:    clone.GetPlasmaBG(),
		cgmBG:       clone.GetBG(),
		carbPull:    fp0.CarbPullMgDlMin,
		insulinPull: fp0.InsulinPullMgDlMin,
		netFlux:     fp0.NetFluxMgDlMin,
		leader:      classifyFluxLeader(fp0.NetFluxMgDlMin),
	})

	mIdx := medIdx
	for k := 1; k <= numRollSteps; k++ {
		idx := startStepIdx + k
		if idx >= len(ds.Steps) {
			break
		}
		t := ds.StepStartUTC.Add(time.Duration(idx*5) * time.Minute)
		tEnd := t.Add(5 * time.Minute)
		clone.SiteAgeHours = ageHoursAt(ds.SiteTimes, t, 168.0)
		clone.SensorAgeHours = ageHoursAt(ds.SensorTimes, t, 360.0)
		for mIdx < len(ds.MedDoses) {
			dt, err := parseFlexibleTimestamp(ds.MedDoses[mIdx].Timestamp)
			if err != nil || dt.Before(t) {
				mIdx++
				continue
			}
			if dt.Before(tEnd) {
				clone.AddStimulantDose(ds.MedDoses[mIdx].DoseMg, ds.MedDoses[mIdx].Medication == "adderall_xr")
				mIdx++
			} else {
				break
			}
		}
		stepModelOpenLoop5Min(clone, ds.Steps[idx], t, scratch)
		cp, ip := ExtractFluxRatesMgDlMin(clone)
		fp := MakeFluxPoint(tEnd, 0, cp, ip)
		pts = append(pts, rolloutPoint{
			ts:          tEnd,
			plasmaBG:    clone.GetPlasmaBG(),
			cgmBG:       clone.GetBG(),
			carbPull:    fp.CarbPullMgDlMin,
			insulinPull: fp.InsulinPullMgDlMin,
			netFlux:     fp.NetFluxMgDlMin,
			leader:      classifyFluxLeader(fp.NetFluxMgDlMin),
		})
	}
	return pts
}

func interpRolloutBG(pts []rolloutPoint, target time.Time, isFingerstick bool) (float64, bool) {
	if len(pts) == 0 || target.Before(pts[0].ts) || target.After(pts[len(pts)-1].ts) {
		return 0, false
	}
	i := sort.Search(len(pts), func(idx int) bool { return !pts[idx].ts.Before(target) })
	if i == 0 {
		if isFingerstick {
			return pts[0].plasmaBG, true
		}
		return pts[0].cgmBG, true
	}
	if i >= len(pts) {
		last := pts[len(pts)-1]
		if isFingerstick {
			return last.plasmaBG, true
		}
		return last.cgmBG, true
	}
	p0 := pts[i-1]
	p1 := pts[i]
	span := p1.ts.Sub(p0.ts).Seconds()
	if span <= 0 {
		if isFingerstick {
			return p1.plasmaBG, true
		}
		return p1.cgmBG, true
	}
	frac := target.Sub(p0.ts).Seconds() / span
	if isFingerstick {
		return p0.plasmaBG + frac*(p1.plasmaBG-p0.plasmaBG), true
	}
	return p0.cgmBG + frac*(p1.cgmBG-p0.cgmBG), true
}

func run2LeverCandidate(ds *replayDataset, cfg replay2LeverConfig, captureTrace bool) replay2LeverResult {
	res := replay2LeverResult{
		Cfg:            cfg,
		PizzaEnKFTrace: make(map[int64]pizzaCheckpoint),
		SushiEnKFTrace: make(map[int64]pizzaCheckpoint),
	}

	candParams := make([]float64, len(ds.ChampParams))
	if len(cfg.CustomParams) > 0 {
		candParams = make([]float64, len(cfg.CustomParams))
		copy(candParams, cfg.CustomParams)
	} else {
		copy(candParams, ds.ChampParams)
	}
	switch cfg.Lever2Kind {
	case "ism":
		candParams[0] *= cfg.Lever2Scale
	case "ktr":
		if len(candParams) > 16 {
			candParams[16] *= cfg.Lever2Scale
		}
	}

	firstObs := ds.BGs[ds.FirstObsIdx]
	firstSrc := normalizeBacktestBGSource(firstObs.source, "cgm")
	enkf := filter.NewEnKF(ds.WeightKg, ds.Steps[0].BasalRateUHr, ds.Steps[0].TimeSinceMeal, firstObs.value, candParams, firstSrc == "cgm")
	for _, sm := range enkf.Models {
		sm.Gut.FatBrakeScale = cfg.FatBrakeScale
	}

	if len(ds.MedDoses) > 0 {
		for _, sm := range enkf.Models {
			optimizer.PreseedStimulantPKState(sm, ds.StepStartUTC, ds.MedDoses)
		}
	}

	medIdx := 0
	for medIdx < len(ds.MedDoses) {
		if dt, err := parseFlexibleTimestamp(ds.MedDoses[medIdx].Timestamp); err != nil || dt.Before(ds.StepStartUTC) {
			medIdx++
			continue
		}
		break
	}
	bgPtr := 0
	for bgPtr < len(ds.BGs) && ds.BGs[bgPtr].ts.UTC().Before(ds.StepStartUTC) {
		bgPtr++
	}
	siteResetApplied := make([]bool, len(ds.Exclusions))
	bolusIdx := -1

	hfSurge := make([]bool, len(ds.HighFatWindows))
	hfPeakNet := make([]float64, len(ds.HighFatWindows))
	for i := range hfPeakNet {
		hfPeakNet[i] = -math.MaxFloat64
	}
	pizzaPreRescuePeak := -math.MaxFloat64
	pizzaPreRescueSurge := false

	horizonTargets := [4]float64{30, 60, 120, 180}
	horizonLo := [4]float64{15, 45, 90, 150}
	horizonHi := [4]float64{45, 90, 150, 210}

	for i := 0; i < len(ds.Steps); i++ {
		t := ds.StepStartUTC.Add(time.Duration(i*5) * time.Minute)
		tEnd := t.Add(5 * time.Minute)

		enkf.SetAges(ageHoursAt(ds.SiteTimes, t, 168.0), ageHoursAt(ds.SensorTimes, t, 360.0))

		for medIdx < len(ds.MedDoses) {
			dt, err := parseFlexibleTimestamp(ds.MedDoses[medIdx].Timestamp)
			if err != nil || dt.Before(t) {
				medIdx++
				continue
			}
			if dt.Before(tEnd) {
				enkf.AddStimulantDose(ds.MedDoses[medIdx].DoseMg, ds.MedDoses[medIdx].Medication == "adderall_xr")
				medIdx++
			} else {
				break
			}
		}

		activityLevel := ds.Steps[i].StepRate / 120.0
		if activityLevel > 1.0 {
			activityLevel = 1.0
		}
		enkf.PredictStep(ds.Steps[i], t, activityLevel)

		// Track flux during 0-90m of high-fat meals (and clean pre-rescue 0-95m for Dec 7 pizza, before 22:29 mango rescue).
		postForFlux := enkf.PosteriorMeanModel()
		carbPull, insPull := ExtractFluxRatesMgDlMin(postForFlux)
		fp := MakeFluxPoint(tEnd, 0, carbPull, insPull)
		for wIdx, hw := range ds.HighFatWindows {
			dtMin := tEnd.Sub(hw.Start).Minutes()
			if dtMin >= 0 && dtMin <= 90.0 {
				if fp.NetFluxMgDlMin > hfPeakNet[wIdx] {
					hfPeakNet[wIdx] = fp.NetFluxMgDlMin
				}
				if classifyFluxLeader(fp.NetFluxMgDlMin) == "carbs" {
					hfSurge[wIdx] = true
				}
			}
			if hw.IsDec7Pizz && dtMin >= 0 && dtMin <= 95.0 {
				if fp.NetFluxMgDlMin > pizzaPreRescuePeak {
					pizzaPreRescuePeak = fp.NetFluxMgDlMin
				}
				if classifyFluxLeader(fp.NetFluxMgDlMin) == "carbs" {
					pizzaPreRescueSurge = true
				}
			}
		}

		for bgPtr < len(ds.BGs) && ds.BGs[bgPtr].ts.UTC().Before(tEnd) {
			obs := ds.BGs[bgPtr]
			bgPtr++
			obsTS := obs.ts.UTC()
			src := normalizeBacktestBGSource(obs.source, "cgm")
			isCensoredHigh := obs.source == "fingerstick_hi"
			badCGM := src == "cgm" && IsTimestampExcludedByReasons(obsTS, ds.Exclusions, "bad_sensor")
			excluded := badCGM || IsTimestampExcludedByReasons(obsTS, ds.Exclusions, "site_leak", "occlusion")

			var diag filter.ObservationDiagnostics
			if !badCGM {
				diag = enkf.AssimilateObservationWithContext(obs.value, src, filter.ObservationContext{ObsTime: obsTS})
			}

			if captureTrace && !badCGM && !isCensoredHigh {
				postAfterObs := enkf.PosteriorMeanModel()
				cp, ip := ExtractFluxRatesMgDlMin(postAfterObs)
				fObs := MakeFluxPoint(obsTS, 0, cp, ip)
				if !obsTS.Before(ds.PizzaAnchor215.Add(-5*time.Minute)) && !obsTS.After(ds.PizzaEndUTC) {
					res.PizzaEnKFTrace[obsTS.Unix()] = pizzaCheckpoint{
						Timestamp:   obsTS,
						ActualBG:    obs.value,
						Source:      src,
						HasActual:   true,
						EnKFPrior:   diag.PriorMean,
						CarbPull:    fObs.CarbPullMgDlMin,
						InsulinPull: fObs.InsulinPullMgDlMin,
						NetFlux:     fObs.NetFluxMgDlMin,
						Leader:      classifyFluxLeader(fObs.NetFluxMgDlMin),
					}
				}
				if !obsTS.Before(ds.SushiAnchor2255.Add(-5*time.Minute)) && !obsTS.After(ds.SushiEndUTC) {
					res.SushiEnKFTrace[obsTS.Unix()] = pizzaCheckpoint{
						Timestamp:   obsTS,
						ActualBG:    obs.value,
						Source:      src,
						HasActual:   true,
						EnKFPrior:   diag.PriorMean,
						CarbPull:    fObs.CarbPullMgDlMin,
						InsulinPull: fObs.InsulinPullMgDlMin,
						NetFlux:     fObs.NetFluxMgDlMin,
						Leader:      classifyFluxLeader(fObs.NetFluxMgDlMin),
					}
				}
			}

			if obsTS.After(ds.WarmObsTime) && !obsTS.Before(ds.EvalStartUTC) && !isCensoredHigh && !excluded {
				if !math.IsNaN(diag.PriorMean) && !math.IsInf(diag.PriorMean, 0) {
					if isInHighDynamicWindow(obsTS, ds.HDWindows) {
						res.EnKFHighDyn.add(obs.value, diag.PriorMean)
					} else {
						res.EnKFBaseline.add(obs.value, diag.PriorMean)
					}
					for bolusIdx+1 < len(ds.CleanBoluses) && ds.CleanBoluses[bolusIdx+1].Timestamp.Before(obsTS) {
						bolusIdx++
					}
					if bolusIdx >= 0 && ds.CleanBoluses[bolusIdx].Units > 8.0 {
						dtMin := obsTS.Sub(ds.CleanBoluses[bolusIdx].Timestamp).Minutes()
						if dtMin > 0 && dtMin <= 240.0 {
							res.EnKFLargeBolusAll.add(obs.value, diag.PriorMean)
							if dtMin <= 90.0 {
								res.EnKFLargeEarly.add(obs.value, diag.PriorMean)
							} else {
								res.EnKFLargeMidLate.add(obs.value, diag.PriorMean)
							}
						}
					}
				}

				// Multi-horizon open-loop forecast from posterior mean
				post := enkf.PosteriorMeanModel()
				roll := rolloutOpenLoopFromPosterior(ds, post, i, tEnd, 215, medIdx)

				// Pick closest future observation per horizon bin [30, 60, 120, 180]
				var bestIdx [4]int
				var bestDist [4]float64
				for h := 0; h < 4; h++ {
					bestIdx[h] = -1
					bestDist[h] = math.MaxFloat64
				}
				for j := bgPtr; j < len(ds.BGs); j++ {
					fObs := ds.BGs[j]
					fTS := fObs.ts.UTC()
					dtMin := fTS.Sub(obsTS).Minutes()
					if dtMin <= 15.0 {
						continue
					}
					if dtMin > 210.0 {
						break
					}
					if fObs.source == "fingerstick_hi" || fObs.value <= 0 {
						continue
					}
					fSrc := normalizeBacktestBGSource(fObs.source, "cgm")
					fBadCGM := fSrc == "cgm" && IsTimestampExcludedByReasons(fTS, ds.Exclusions, "bad_sensor")
					fExcl := fBadCGM || IsTimestampExcludedByReasons(fTS, ds.Exclusions, "site_leak", "occlusion")
					if fExcl {
						continue
					}
					for h := 0; h < 4; h++ {
						if dtMin > horizonLo[h] && dtMin <= horizonHi[h] {
							d := math.Abs(dtMin - horizonTargets[h])
							if d < bestDist[h] {
								bestDist[h] = d
								bestIdx[h] = j
							}
						}
					}
				}

				for h := 0; h < 4; h++ {
					if bestIdx[h] < 0 {
						continue
					}
					fObs := ds.BGs[bestIdx[h]]
					fTS := fObs.ts.UTC()
					fSrc := normalizeBacktestBGSource(fObs.source, "cgm")
					pred, ok := interpRolloutBG(roll, fTS, fSrc == "fingerstick")
					if !ok {
						continue
					}
					if isInHighDynamicWindow(fTS, ds.HDWindows) {
						res.HighDynHorizon[h].add(fObs.value, pred)
					} else {
						res.BaselineHorizon[h].add(fObs.value, pred)
						if captureTrace {
							res.BaselineOpenLoopPts = append(res.BaselineOpenLoopPts, baselineOpenLoopSample{
								AnchorTS:   obsTS,
								TargetTS:   fTS,
								HorizonMin: int(horizonTargets[h]),
								Actual:     fObs.value,
								Pred:       pred,
							})
						}
					}
				}
			}

			// Capture dedicated long open-loop traces for Dec 7 pizza window
			if captureTrace && !badCGM && !isCensoredHigh {
				if math.Abs(obsTS.Sub(ds.PizzaAnchor339).Minutes()) <= 2.0 {
					post := enkf.PosteriorMeanModel()
					horizonMin := int(math.Ceil(ds.PizzaEndUTC.Sub(tEnd).Minutes())) + 10
					roll := rolloutOpenLoopFromPosterior(ds, post, i, tEnd, horizonMin, medIdx)
					for _, rp := range roll {
						res.PizzaOpenLoop = append(res.PizzaOpenLoop, pizzaCheckpoint{
							Timestamp:   rp.ts,
							OpenLoopBG:  rp.plasmaBG,
							CarbPull:    rp.carbPull,
							InsulinPull: rp.insulinPull,
							NetFlux:     rp.netFlux,
							Leader:      rp.leader,
						})
					}
				}
				if math.Abs(obsTS.Sub(ds.PizzaAnchor215).Minutes()) <= 2.0 {
					post := enkf.PosteriorMeanModel()
					horizonMin := int(math.Ceil(ds.PizzaEndUTC.Sub(tEnd).Minutes())) + 10
					roll := rolloutOpenLoopFromPosterior(ds, post, i, tEnd, horizonMin, medIdx)
					for _, rp := range roll {
						res.PizzaOpenPre = append(res.PizzaOpenPre, pizzaCheckpoint{
							Timestamp:   rp.ts,
							OpenLoopBG:  rp.plasmaBG,
							CarbPull:    rp.carbPull,
							InsulinPull: rp.insulinPull,
							NetFlux:     rp.netFlux,
							Leader:      rp.leader,
						})
					}
				}
			}
		}

		if len(ds.Exclusions) > 0 {
			for j, w := range ds.Exclusions {
				if siteResetApplied[j] || (w.Reason != "site_leak" && w.Reason != "occlusion") {
					continue
				}
				if !w.EndTS.Before(ds.StepStartUTC) && !w.EndTS.After(ds.EndUTC) && !w.EndTS.After(tEnd) {
					enkf.ResetSubcutaneousDepot()
					siteResetApplied[j] = true
				}
			}
		}
	}

	res.HighFatTotalWindows = len(ds.HighFatWindows)
	for wIdx, hw := range ds.HighFatWindows {
		if hfSurge[wIdx] {
			res.HighFatSurgeWindows++
		}
		if hw.IsDec7Pizz {
			res.Dec7PizzaPeakEarlyNet = hfPeakNet[wIdx]
			res.Dec7PizzaEarlySurge = hfSurge[wIdx]
			res.Dec7PizzaPreRescuePeakNet = pizzaPreRescuePeak
			res.Dec7PizzaPreRescueSurge = pizzaPreRescueSurge
		}
		if hw.IsDec7Sush {
			res.Dec7SushiPeakEarlyNet = hfPeakNet[wIdx]
			res.Dec7SushiEarlySurge = hfSurge[wIdx]
		}
	}

	return res
}

func nearestCheckpoint(pts []pizzaCheckpoint, target time.Time) (pizzaCheckpoint, bool) {
	if len(pts) == 0 {
		return pizzaCheckpoint{}, false
	}
	best := pts[0]
	bestDist := math.Abs(pts[0].Timestamp.Sub(target).Seconds())
	for _, p := range pts[1:] {
		d := math.Abs(p.Timestamp.Sub(target).Seconds())
		if d < bestDist {
			bestDist = d
			best = p
		}
	}
	if bestDist > 10*60 {
		return pizzaCheckpoint{}, false
	}
	return best, true
}

func interpCheckpointOpenLoop(pts []pizzaCheckpoint, target time.Time) (float64, bool) {
	if len(pts) == 0 || target.Before(pts[0].Timestamp) || target.After(pts[len(pts)-1].Timestamp) {
		return 0, false
	}
	i := sort.Search(len(pts), func(idx int) bool { return !pts[idx].Timestamp.Before(target) })
	if i == 0 {
		return pts[0].OpenLoopBG, true
	}
	if i >= len(pts) {
		return pts[len(pts)-1].OpenLoopBG, true
	}
	p0, p1 := pts[i-1], pts[i]
	span := p1.Timestamp.Sub(p0.Timestamp).Seconds()
	if span <= 0 {
		return p1.OpenLoopBG, true
	}
	frac := target.Sub(p0.Timestamp).Seconds() / span
	return p0.OpenLoopBG + frac*(p1.OpenLoopBG-p0.OpenLoopBG), true
}

func fmtSigned(v float64) string {
	return fmt.Sprintf("%+.1f", v)
}

func fmtBucketHorizonSummary(stats [4]replayHorizonStats) string {
	labels := [4]string{"30m", "60m", "120m", "180m"}
	parts := make([]string, 0, 5)
	for h := 0; h < 4; h++ {
		if stats[h].Count == 0 {
			parts = append(parts, fmt.Sprintf("%s:n=0", labels[h]))
			continue
		}
		rmse, mae, mean := stats[h].metrics()
		parts = append(parts, fmt.Sprintf("%s(n=%d):R=%.1f/M=%.1f/S=%+.1f", labels[h], stats[h].Count, rmse, mae, mean))
	}
	pooled := combineHorizonStats(stats)
	pr, pm, ps := pooled.metrics()
	parts = append(parts, fmt.Sprintf("ALL(n=%d):R=%.1f/M=%.1f/S=%+.1f", pooled.Count, pr, pm, ps))
	return strings.Join(parts, " | ")
}

func TestFatBrakeScaleNeutralIdentity(t *testing.T) {
	run := func(scale float64, fatG float64) ([]float64, []float64) {
		m := stubbington.NewStubbingtonModel(81.87, 110.0, 1.0, 360.0)
		m.SetWallClockHour(18.0)
		m.Gut.FatBrakeScale = scale
		m.AddInsulin(8.0)
		m.AddMeal(80.0, 10.0, fatG, 25.0, 4.0, 60.0)

		bgs := make([]float64, 0, 48)
		ras := make([]float64, 0, 48)
		scratch := solver.NewScratchBuffer(stubbington.NumStates)
		for step := 0; step < 240; step++ {
			next := solver.IntegrateFast(float64(step%5), m.GetStateVector(), 1.0, m.EquationsInto, scratch)
			m.SetStateVector(next)
			m.AdvanceWallClock(1.0)
			if (step+1)%5 == 0 {
				bgs = append(bgs, m.GetPlasmaBG())
				ras = append(ras, m.GetDiagnostics().Ra)
			}
		}
		return bgs, ras
	}

	// 1. FatBrakeScale <= 0 (default) and == stubbington.DefaultFatBrakeScale (1.50) must be bit-for-bit identical.
	bg0, ra0 := run(0.0, 35.0)
	bgDef, raDef := run(stubbington.DefaultFatBrakeScale, 35.0)
	for i := range bg0 {
		if bg0[i] != bgDef[i] || ra0[i] != raDef[i] {
			t.Fatalf("step %d mismatch between scale=0 and DefaultFatBrakeScale=%.2f: bg %.12f vs %.12f, ra %.12f vs %.12f",
				i, stubbington.DefaultFatBrakeScale, bg0[i], bgDef[i], ra0[i], raDef[i])
		}
	}

	// 2. Zero-fat meal must be invariant across 1.0, default 1.50, and 2.0.
	bgZero1, _ := run(1.0, 0.0)
	bgZeroDef, _ := run(0.0, 0.0)
	bgZero2, _ := run(2.0, 0.0)
	for i := range bgZero1 {
		if math.Abs(bgZero1[i]-bgZeroDef[i]) > 1e-12 {
			t.Fatalf("zero-fat meal changed under default FatBrakeScale at step %d: %.12f vs %.12f", i, bgZero1[i], bgZeroDef[i])
		}
		if math.Abs(bgZero1[i]-bgZero2[i]) > 1e-12 {
			t.Fatalf("zero-fat meal changed under FatBrakeScale=2.0 at step %d: %.12f vs %.12f", i, bgZero1[i], bgZero2[i])
		}
	}

	// 3. Explicit 1.0 runs legacy neutral; higher FatBrakeScale monotonically lowers early 0-90m Ra.
	_, raFat1 := run(1.0, 35.0)
	_, raFat2 := run(2.0, 35.0)
	var early1, earlyDef, early2 float64
	for i := 0; i < 18; i++ { // 90m = 18 * 5m
		early1 += raFat1[i]
		earlyDef += raDef[i]
		early2 += raFat2[i]
	}
	if !(early2 < earlyDef && earlyDef < early1) {
		t.Fatalf("expected monotonic early 0-90m Ra braking (2.0 < %.2f < 1.0): 2.0=%.3f %.2f=%.3f 1.0=%.3f",
			stubbington.DefaultFatBrakeScale, early2, stubbington.DefaultFatBrakeScale, earlyDef, early1)
	}
	if !(early2 < early1*0.85) {
		t.Fatalf("expected FatBrakeScale=2.0 to strongly brake early 0-90m Ra vs 1.0: base=%.3f scaled=%.3f", early1, early2)
	}

	// 4. Low-fat meal (e.g. 6g fat, 90g carb Cheerios) must change by < 3% in early 0-90m Ra under 1.50 and 2.0.
	runCheerios := func(scale float64) float64 {
		m := stubbington.NewStubbingtonModel(81.87, 110.0, 1.0, 360.0)
		m.SetWallClockHour(12.0)
		m.Gut.FatBrakeScale = scale
		m.AddInsulin(8.0)
		m.AddMeal(90.0, 10.0, 6.0, 9.0, 6.0, 74.0)
		scratch := solver.NewScratchBuffer(stubbington.NumStates)
		var earlyRa float64
		for step := 0; step < 90; step++ {
			next := solver.IntegrateFast(float64(step%5), m.GetStateVector(), 1.0, m.EquationsInto, scratch)
			m.SetStateVector(next)
			m.AdvanceWallClock(1.0)
			if (step+1)%5 == 0 {
				earlyRa += m.GetDiagnostics().Ra
			}
		}
		return earlyRa
	}
	ch1 := runCheerios(1.0)
	chDef := runCheerios(0.0)
	ch2 := runCheerios(2.0)
	if ch1 <= 0 || math.Abs(chDef-ch1)/ch1 >= 0.03 {
		t.Fatalf("expected low-fat (6g) Cheerios meal early 0-90m Ra to change <3%% under default 1.50: base=%.3f def=%.3f", ch1, chDef)
	}
	if ch1 <= 0 || math.Abs(ch2-ch1)/ch1 >= 0.03 {
		t.Fatalf("expected low-fat (6g) Cheerios meal early 0-90m Ra to change <3%% under FatBrakeScale=2.0: base=%.3f scaled=%.3f", ch1, ch2)
	}
}

func TestStratifiedBucketClassification(t *testing.T) {
	t0 := time.Date(2026, 12, 7, 17, 18, 0, 0, time.UTC)
	meals := []struct {
		ts       time.Time
		name     string
		carbsG   float64
		fatG     float64
		proteinG float64
	}{
		{ts: t0.Add(10 * time.Minute), name: "California Combo", carbsG: 9.3, fatG: 3.7, proteinG: 1.3},
		{ts: t0.Add(11 * time.Minute), name: "Pork Egg Roll + Combo", carbsG: 77.0, fatG: 19.3, proteinG: 13.0},
		{ts: t0.Add(3 * time.Hour), name: "Small Snack", carbsG: 12.0, fatG: 2.0, proteinG: 1.0},
	}
	boluses := []rawBolusEvent{
		{ts: t0.Add(200 * time.Minute), units: 7.8, kind: "rapid", durationMin: 0},
		{ts: t0.Add(212 * time.Minute), units: 12.55, kind: "extended", durationMin: 60},
	}
	mc := clusterMealsForHighDynamic(meals)
	bc := clusterBolusesForHighDynamic(boluses)
	hd, hf := buildHighDynamicWindows(mc, bc)
	if len(hf) != 1 || hf[0].FatG < 22.0 {
		t.Fatalf("expected 1 clustered high-fat meal (>=22g fat), got %+v", hf)
	}
	if len(hd) != 2 {
		t.Fatalf("expected 2 High-Dynamic windows (high-fat meal + clustered >=8U bolus), got %d", len(hd))
	}
	if !isInHighDynamicWindow(t0.Add(45*time.Minute), hd) {
		t.Fatalf("expected reading 45m after sushi/egg roll to be High-Dynamic")
	}
	if isInHighDynamicWindow(t0.Add(-30*time.Minute), hd) {
		t.Fatalf("expected pre-meal reading to be Baseline/Normal")
	}
}

func TestReplay2LeverSensitivity(t *testing.T) {
	dbPath := strings.TrimSpace(os.Getenv("REPLAY_2LEVER_DB"))
	if dbPath == "" {
		t.Skip("set REPLAY_2LEVER_DB=/path/to/betadaemon.db to run read-only 2-lever offline replay")
	}

	days := 21
	if rawDays := strings.TrimSpace(os.Getenv("REPLAY_2LEVER_DAYS")); rawDays != "" {
		if parsed, err := strconv.Atoi(rawDays); err == nil && parsed >= 7 && parsed <= 90 {
			days = parsed
		}
	}

	ds, err := loadReplayDatasetReadOnly(dbPath, days)
	if err != nil {
		t.Fatalf("loadReplayDatasetReadOnly(%q): %v", dbPath, err)
	}

	t.Logf("Loaded read-only DB: %s (weight=%.2f kg, days=%d)", ds.DBPath, ds.WeightKg, days)
	t.Logf("Eval window: %s .. %s | Total BG rows: %d | High-Dynamic triggers: %d (High-Fat >=15g: %d)",
		ds.EvalStartUTC.Local().Format("2006-01-02 15:04"),
		ds.EndUTC.Local().Format("2006-01-02 15:04"),
		len(ds.BGs), len(ds.HDWindows), len(ds.HighFatWindows))
	t.Logf("Frozen DB Champion: ISM=%.4f GER=%.4f EGP=%.4f IAS=%.4f KtrMult=%.4f VG=%.3f SympGain=%.4f SympWithdraw=%.4f",
		ds.ChampParams[0], ds.ChampParams[1], ds.ChampParams[2], ds.ChampParams[3],
		ds.ChampParams[16], ds.ChampParams[9], ds.ChampParams[14], ds.ChampParams[18])

	fmt.Println("\n=== HIGH-DYNAMIC TRIGGER WINDOWS (0-240m) ===")
	for _, w := range ds.HDWindows {
		tag := ""
		if w.IsDec7Pizz {
			tag = " [DEC 7 PIZZA]"
		} else if w.IsDec7Sush {
			tag = " [DEC 7 SUSHI/EGG ROLL]"
		}
		fmt.Printf("  %s .. %s | %-15s | fat=%4.1fg carbs=%5.1fg bolus=%5.2fU | %s%s\n",
			w.Start.Local().Format("2006-01-02 15:04"),
			w.End.Local().Format("15:04"),
			w.Kind, w.FatG, w.CarbsG, w.BolusU, w.Label, tag)
	}

	fatGrid := []float64{1.00, 1.25, 1.50, 1.75, 2.00, 2.50}
	ismGrid := []float64{1.00, 1.10, 1.20, 1.30, 1.40, 1.50}
	ktrGrid := []float64{1.00, 1.15, 1.30, 1.45, 1.60}

	var configs []replay2LeverConfig
	configs = append(configs, replay2LeverConfig{
		Name:          "Baseline (Frozen)",
		FatBrakeScale: 1.00,
		Lever2Kind:    "baseline",
		Lever2Scale:   1.00,
	})
	for _, fb := range fatGrid {
		for _, ism := range ismGrid {
			if fb == 1.00 && ism == 1.00 {
				continue
			}
			configs = append(configs, replay2LeverConfig{
				Name:          fmt.Sprintf("Fat%.2fx+ISM%.2fx", fb, ism),
				FatBrakeScale: fb,
				Lever2Kind:    "ism",
				Lever2Scale:   ism,
			})
		}
		for _, ktr := range ktrGrid {
			if fb == 1.00 && ktr == 1.00 {
				continue
			}
			configs = append(configs, replay2LeverConfig{
				Name:          fmt.Sprintf("Fat%.2fx+Ktr%.2fx", fb, ktr),
				FatBrakeScale: fb,
				Lever2Kind:    "ktr",
				Lever2Scale:   ktr,
			})
		}
	}

	results := make([]replay2LeverResult, len(configs))
	workers := runtime.NumCPU()
	if workers > 8 {
		workers = 8
	}
	if workers < 1 {
		workers = 1
	}

	jobs := make(chan int, len(configs))
	for i := range configs {
		jobs <- i
	}
	close(jobs)

	var wg sync.WaitGroup
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for idx := range jobs {
				results[idx] = run2LeverCandidate(ds, configs[idx], false)
			}
		}()
	}
	wg.Wait()

	baseRes := run2LeverCandidate(ds, configs[0], true)
	results[0] = baseRes

	baseHDPooled, _, _ := combineHorizonStats(baseRes.HighDynHorizon).metrics()
	baseNormPooled, _, _ := combineHorizonStats(baseRes.BaselineHorizon).metrics()

	fmt.Println("\n=== 2D GRID OVERVIEW: GRID A (FatBrake x ISM) ===")
	fmt.Printf("%-18s | %8s | %8s | %10s | %10s | %8s | %11s\n",
		"Candidate", "HD_RMSE", "NormRMSE", "EnKF_LgAll", "EnKF_Lg90+", "SurgeCnt", "PizzaPreNet")
	for _, r := range results {
		if r.Cfg.Lever2Kind != "baseline" && r.Cfg.Lever2Kind != "ism" {
			continue
		}
		hdR, _, _ := combineHorizonStats(r.HighDynHorizon).metrics()
		noR, _, _ := combineHorizonStats(r.BaselineHorizon).metrics()
		_, _, lgAll := r.EnKFLargeBolusAll.metrics()
		_, _, lgLate := r.EnKFLargeMidLate.metrics()
		fmt.Printf("%-18s | %8.2f | %8.2f | %+10.1f | %+10.1f | %3d/%-4d | %+11.3f\n",
			r.Cfg.Name, hdR, noR, lgAll, lgLate, r.HighFatSurgeWindows, r.HighFatTotalWindows, r.Dec7PizzaPreRescuePeakNet)
	}

	fmt.Println("\n=== 2D GRID OVERVIEW: GRID B (FatBrake x Ktr) ===")
	fmt.Printf("%-18s | %8s | %8s | %10s | %10s | %8s | %11s\n",
		"Candidate", "HD_RMSE", "NormRMSE", "EnKF_LgAll", "EnKF_Lg90+", "SurgeCnt", "PizzaPreNet")
	for _, r := range results {
		if r.Cfg.Lever2Kind != "baseline" && r.Cfg.Lever2Kind != "ktr" {
			continue
		}
		hdR, _, _ := combineHorizonStats(r.HighDynHorizon).metrics()
		noR, _, _ := combineHorizonStats(r.BaselineHorizon).metrics()
		_, _, lgAll := r.EnKFLargeBolusAll.metrics()
		_, _, lgLate := r.EnKFLargeMidLate.metrics()
		fmt.Printf("%-18s | %8.2f | %8.2f | %+10.1f | %+10.1f | %3d/%-4d | %+11.3f\n",
			r.Cfg.Name, hdR, noR, lgAll, lgLate, r.HighFatSurgeWindows, r.HighFatTotalWindows, r.Dec7PizzaPreRescuePeakNet)
	}

	// Tiered Top 3 selection rule: prefer FatBrakeScale > 1.00x candidates that satisfy
	// progressively relaxed Baseline/Normal RMSE guardrails (+0.5, +1.0, +2.0, Pareto-best overall).
	tiers := []struct {
		label string
		tol   float64
	}{
		{"NormRMSE <= Baseline + 0.5", 0.5},
		{"NormRMSE <= Baseline + 1.0", 1.0},
		{"NormRMSE <= Baseline + 2.0", 2.0},
		{"Pareto-best overall (unconstrained)", math.Inf(1)},
	}
	var eligible []replay2LeverResult
	chosenTier := ""
	for _, tier := range tiers {
		var cand []replay2LeverResult
		for _, r := range results[1:] {
			if r.Cfg.FatBrakeScale <= 1.00 {
				continue
			}
			noR, _, _ := combineHorizonStats(r.BaselineHorizon).metrics()
			if noR <= baseNormPooled+tier.tol {
				cand = append(cand, r)
			}
		}
		if len(cand) >= 3 || math.IsInf(tier.tol, 1) {
			eligible = cand
			chosenTier = tier.label
			break
		}
	}
	if len(eligible) < 3 {
		for _, r := range results[1:] {
			noR, _, _ := combineHorizonStats(r.BaselineHorizon).metrics()
			if noR <= baseNormPooled+2.0 {
				eligible = append(eligible, r)
			}
		}
		chosenTier += " (supplemented)"
	}
	sort.Slice(eligible, func(i, j int) bool {
		hi, _, _ := combineHorizonStats(eligible[i].HighDynHorizon).metrics()
		hj, _, _ := combineHorizonStats(eligible[j].HighDynHorizon).metrics()
		ni, _, _ := combineHorizonStats(eligible[i].BaselineHorizon).metrics()
		nj, _, _ := combineHorizonStats(eligible[j].BaselineHorizon).metrics()
		if math.Abs(hi-hj) > 0.25 {
			return hi < hj
		}
		return ni < nj
	})

	topCount := 3
	if len(eligible) < topCount {
		topCount = len(eligible)
	}
	topResults := make([]replay2LeverResult, 0, topCount)
	for k := 0; k < topCount; k++ {
		topResults = append(topResults, run2LeverCandidate(ds, eligible[k].Cfg, true))
	}

	fmt.Printf("\n=== FROZEN BASELINE vs TOP %d CANDIDATES (2-LEVER SWEEP; tier=%s) ===\n", topCount, chosenTier)
	fmt.Printf("Baseline Pooled Open-Loop RMSE: High-Dynamic=%.2f mg/dL (n=%d) | Baseline/Normal=%.2f mg/dL (n=%d)\n",
		baseHDPooled, combineHorizonStats(baseRes.HighDynHorizon).Count,
		baseNormPooled, combineHorizonStats(baseRes.BaselineHorizon).Count)

	allShown := append([]replay2LeverResult{baseRes}, topResults...)
	for rank, r := range allShown {
		tag := "FROZEN BASELINE"
		if rank > 0 {
			tag = fmt.Sprintf("TOP #%d", rank)
		}
		hdR, _, _ := combineHorizonStats(r.HighDynHorizon).metrics()
		noR, _, _ := combineHorizonStats(r.BaselineHorizon).metrics()
		_, _, lgAll := r.EnKFLargeBolusAll.metrics()
		_, _, lgEarly := r.EnKFLargeEarly.metrics()
		_, _, lgLate := r.EnKFLargeMidLate.metrics()
		lgRmse, _, _ := r.EnKFLargeBolusAll.metrics()
		fmt.Printf("\n[%s] %s (FatBrake=%.2fx, %s=%.2fx) | HD_RMSE=%.2f (%+.2f) | NormRMSE=%.2f (%+.2f)\n",
			tag, r.Cfg.Name, r.Cfg.FatBrakeScale, r.Cfg.Lever2Kind, r.Cfg.Lever2Scale,
			hdR, hdR-baseHDPooled, noR, noR-baseNormPooled)
		fmt.Printf("  High-Dynamic Open-Loop : %s\n", fmtBucketHorizonSummary(r.HighDynHorizon))
		fmt.Printf("  Baseline/Norm Open-Loop: %s\n", fmtBucketHorizonSummary(r.BaselineHorizon))
		fmt.Printf("  EnKF Large (>8U) Resid : all(n=%d)=%+.1f (RMSE=%.1f) | 0-90m(n=%d)=%+.1f | 90-240m(n=%d)=%+.1f\n",
			r.EnKFLargeBolusAll.Count, lgAll, lgRmse,
			r.EnKFLargeEarly.Count, lgEarly,
			r.EnKFLargeMidLate.Count, lgLate)
		fmt.Printf("  High-Fat Early Surge   : %d/%d windows (0-90m) | Dec7 Pizza Pre-Rescue(0-95m) PeakNet=%+.3f (surge=%v) | Dec7 Sushi(0-90m) PeakNet=%+.3f (surge=%v)\n",
			r.HighFatSurgeWindows, r.HighFatTotalWindows,
			r.Dec7PizzaPreRescuePeakNet, r.Dec7PizzaPreRescueSurge,
			r.Dec7SushiPeakEarlyNet, r.Dec7SushiEarlySurge)
	}

	// Diagnostic breakdown: 5 worst Baseline/Normal residual deltas between Fat2.00x+ISM1.30x (or Top #1) and Frozen Baseline
	diagCfg := replay2LeverConfig{Name: "Fat2.00x+ISM1.30x", FatBrakeScale: 2.00, Lever2Kind: "ism", Lever2Scale: 1.30}
	diagRes := run2LeverCandidate(ds, diagCfg, true)
	if len(baseRes.BaselineOpenLoopPts) > 0 && len(diagRes.BaselineOpenLoopPts) == len(baseRes.BaselineOpenLoopPts) {
		type normDeltaRow struct {
			AnchorTS   time.Time
			TargetTS   time.Time
			HorizonMin int
			Actual     float64
			BasePred   float64
			DiagPred   float64
			SqDelta    float64
		}
		deltas := make([]normDeltaRow, 0, len(baseRes.BaselineOpenLoopPts))
		for k, bp := range baseRes.BaselineOpenLoopPts {
			dp := diagRes.BaselineOpenLoopPts[k]
			bErr := bp.Actual - bp.Pred
			dErr := dp.Actual - dp.Pred
			deltas = append(deltas, normDeltaRow{
				AnchorTS:   bp.AnchorTS,
				TargetTS:   bp.TargetTS,
				HorizonMin: bp.HorizonMin,
				Actual:     bp.Actual,
				BasePred:   bp.Pred,
				DiagPred:   dp.Pred,
				SqDelta:    (dErr * dErr) - (bErr * bErr),
			})
		}
		sort.Slice(deltas, func(i, j int) bool { return deltas[i].SqDelta > deltas[j].SqDelta })
		fmt.Printf("\n=== BASELINE/NORMAL 5 WORST RESIDUAL DELTAS (%s vs Frozen Baseline) ===\n", diagCfg.Name)
		for k := 0; k < 5 && k < len(deltas); k++ {
			row := deltas[k]
			fmt.Printf("  #%d %s -> %s (%3dm) | Actual=%5.1f | Base=%5.1f (%+5.1f) | %s=%5.1f (%+5.1f)\n",
				k+1,
				row.AnchorTS.Local().Format("2006-01-02 15:04"),
				row.TargetTS.Local().Format("15:04"),
				row.HorizonMin,
				row.Actual,
				row.BasePred, row.Actual-row.BasePred,
				diagCfg.Name, row.DiagPred, row.Actual-row.DiagPred,
			)
		}
	}

	if len(topResults) == 0 {
		return
	}
	top1 := topResults[0]

	// Print Dec 7 Pizza Window Replay: Frozen Baseline vs Top #1
	fmt.Println("\n=== DEC 7 PIZZA WINDOW REPLAY (80 -> 57 -> 77 -> 65 -> 97 -> 275): FROZEN BASELINE vs TOP #1 ===")
	fmt.Printf("Top #1: %s (FatBrake=%.2fx, %s=%.2fx)\n", top1.Cfg.Name, top1.Cfg.FatBrakeScale, top1.Cfg.Lever2Kind, top1.Cfg.Lever2Scale)

	// 30-min open-loop checkpoint trace from 20:15 CST across pizza, 12.55U extended bolus, rescue, and overnight to 09:58 CST
	fmt.Println("\n-- Open-Loop Checkpoints from Pre-Pizza Anchor (20:15 CST BG=204) --")
	fmt.Printf("%-17s | %6s | %9s | %-21s | %9s | %-21s\n",
		"Local Time", "Actual", "BaseOL", "BaseFlux(C/I/Net)", "Top1OL", "Top1Flux(C/I/Net)")
	checkpointTimes := []string{
		"2026-12-08T02:48:00Z", // 20:48 CST pizza
		"2026-12-08T03:15:00Z", // 21:15 CST
		"2026-12-08T03:39:17Z", // 21:39 CST actual 81
		"2026-12-08T04:13:41Z", // 22:13 CST actual 80
		"2026-12-08T04:31:50Z", // 22:31 CST actual 57
		"2026-12-08T04:57:13Z", // 22:57 CST actual 77
		"2026-12-08T05:16:02Z", // 23:16 CST actual 65
		"2026-12-08T06:00:39Z", // 00:00 CST actual 97
		"2026-12-08T09:00:00Z", // 03:00 CST
		"2026-12-08T12:00:00Z", // 06:00 CST
		"2026-12-08T15:58:59Z", // 09:58 CST actual 275
	}
	actualByTime := map[string]float64{
		"2026-12-08T03:39:17Z": 81,
		"2026-12-08T04:13:41Z": 80,
		"2026-12-08T04:31:50Z": 57,
		"2026-12-08T04:57:13Z": 77,
		"2026-12-08T05:16:02Z": 65,
		"2026-12-08T06:00:39Z": 97,
		"2026-12-08T15:58:59Z": 275,
	}
	for _, tsISO := range checkpointTimes {
		target, _ := time.Parse(time.RFC3339, tsISO)
		bCp, bOK := nearestCheckpoint(baseRes.PizzaOpenPre, target)
		tCp, tOK := nearestCheckpoint(top1.PizzaOpenPre, target)
		if !bOK || !tOK {
			continue
		}
		actStr := "    --"
		if av, ok := actualByTime[tsISO]; ok {
			actStr = fmt.Sprintf("%6.0f", av)
		}
		fmt.Printf("%-17s | %s | %9.1f | %.2f/%.2f/%+5.2f(%-7s) | %9.1f | %.2f/%.2f/%+5.2f(%-7s)\n",
			target.Local().Format("2006-01-02 15:04"), actStr,
			bCp.OpenLoopBG, bCp.CarbPull, bCp.InsulinPull, bCp.NetFlux, bCp.Leader,
			tCp.OpenLoopBG, tCp.CarbPull, tCp.InsulinPull, tCp.NetFlux, tCp.Leader)
	}

	// Collect actual readings from 02:15 UTC (20:15 CST) through 16:00 UTC (10:00 CST)
	var pizzaReadings []rawBGEvent
	for _, b := range ds.BGs {
		u := b.ts.UTC()
		if !u.Before(ds.PizzaAnchor215.Add(-time.Minute)) && !u.After(ds.PizzaEndUTC) {
			pizzaReadings = append(pizzaReadings, b)
		}
	}

	fmt.Println("\n-- Causal EnKF Replay & Open-Loop Forecast from Pre-Sequence Anchor (21:39 CST BG=81, covering 80->57->77->65->97->275) --")
	fmt.Printf("%-17s | %6s | %6s | %9s | %9s | %11s | %11s | %-21s | %-21s\n",
		"Local Time", "Actual", "Src", "BaseOL_81", "Top1OL_81", "BaseEnKF(R)", "Top1EnKF(R)", "BaseFlux(C/I/Net)", "Top1Flux(C/I/Net)")
	for _, b := range pizzaReadings {
		u := b.ts.UTC()
		bEn := baseRes.PizzaEnKFTrace[u.Unix()]
		tEn := top1.PizzaEnKFTrace[u.Unix()]
		bOL, bOK := interpCheckpointOpenLoop(baseRes.PizzaOpenLoop, u)
		tOL, tOK := interpCheckpointOpenLoop(top1.PizzaOpenLoop, u)
		bOLStr, tOLStr := "   --", "   --"
		if bOK {
			bOLStr = fmt.Sprintf("%9.1f", bOL)
		}
		if tOK {
			tOLStr = fmt.Sprintf("%9.1f", tOL)
		}
		fmt.Printf("%-17s | %6.0f | %-6s | %s | %s | %5.1f(%+5.1f) | %5.1f(%+5.1f) | %.2f/%.2f/%+5.2f(%-7s) | %.2f/%.2f/%+5.2f(%-7s)\n",
			u.Local().Format("2006-01-02 15:04"),
			b.value, b.source,
			bOLStr, tOLStr,
			bEn.EnKFPrior, b.value-bEn.EnKFPrior,
			tEn.EnKFPrior, b.value-tEn.EnKFPrior,
			bEn.CarbPull, bEn.InsulinPull, bEn.NetFlux, bEn.Leader,
			tEn.CarbPull, tEn.InsulinPull, tEn.NetFlux, tEn.Leader,
		)
	}

	fmt.Println("\n-- Open-Loop Rollout from Pre-Pizza Anchor (20:15 CST BG=204 -> across pizza, 12.55U ext bolus & overnight) --")
	fmt.Printf("%-17s | %6s | %10s | %10s | %10s | %10s\n",
		"Local Time", "Actual", "BaseOL_204", "BaseResid", "Top1OL_204", "Top1Resid")
	for _, b := range pizzaReadings {
		u := b.ts.UTC()
		bOL, bOK := interpCheckpointOpenLoop(baseRes.PizzaOpenPre, u)
		tOL, tOK := interpCheckpointOpenLoop(top1.PizzaOpenPre, u)
		if !bOK && !tOK {
			continue
		}
		fmt.Printf("%-17s | %6.0f | %10.1f | %+10.1f | %10.1f | %+10.1f\n",
			u.Local().Format("2006-01-02 15:04"), b.value, bOL, b.value-bOL, tOL, b.value-tOL)
	}

	fmt.Println("\n-- Dec 7 Sushi & Egg Roll Window Summary (17:18-21:30 CST) --")
	fmt.Printf("%-17s | %6s | %11s | %11s | %-21s | %-21s\n",
		"Local Time", "Actual", "BaseEnKF(R)", "Top1EnKF(R)", "BaseFlux(C/I/Net)", "Top1Flux(C/I/Net)")
	for _, b := range ds.BGs {
		u := b.ts.UTC()
		if u.Before(ds.SushiAnchor2255.Add(-time.Minute)) || u.After(ds.SushiEndUTC) {
			continue
		}
		bEn := baseRes.SushiEnKFTrace[u.Unix()]
		tEn := top1.SushiEnKFTrace[u.Unix()]
		fmt.Printf("%-17s | %6.0f | %5.1f(%+5.1f) | %5.1f(%+5.1f) | %.2f/%.2f/%+5.2f(%-7s) | %.2f/%.2f/%+5.2f(%-7s)\n",
			u.Local().Format("2006-01-02 15:04"),
			b.value,
			bEn.EnKFPrior, b.value-bEn.EnKFPrior,
			tEn.EnKFPrior, b.value-tEn.EnKFPrior,
			bEn.CarbPull, bEn.InsulinPull, bEn.NetFlux, bEn.Leader,
			tEn.CarbPull, tEn.InsulinPull, tEn.NetFlux, tEn.Leader,
		)
	}
}
