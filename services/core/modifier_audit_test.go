package main

import (
	"database/sql"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"sort"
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

type modifierAuditConfig struct {
	Name                 string
	NoSiteAge            bool
	NoRup                bool
	NoRandle             bool
	NoSlowTail           bool
	NoCircadianIS        bool
	NoCircadianGastric   bool
	EnableLegacySiteAge  bool
	EnableLegacyRup      bool
	FastPathIpbAdaptMode int
	FFAClearanceTau      float64
	HexamerTwoTank       bool
	MonomerFraction      float64
	KReceptorScale       float64
	BaseKtr              float64
	FiaspKtr             float64
	Kn                   float64
	ISMOverride          float64
}

func applyAuditModifiersModel(m *stubbington.StubbingtonModel, cfg modifierAuditConfig, reinitFasting bool) {
	if m == nil {
		return
	}
	m.Gut.FatBrakeScale = stubbington.DefaultFatBrakeScale
	if cfg.FFAClearanceTau > 0 {
		m.Gut.FFAClearanceTau = cfg.FFAClearanceTau
	}
	if cfg.EnableLegacySiteAge {
		m.Insulin.EnableSiteAgePenalty = true
	}
	if cfg.EnableLegacyRup {
		m.Disposal.EnableFastingReceptorUpReg = true
	}
	if cfg.FastPathIpbAdaptMode != 0 {
		m.Disposal.FastPathIpbAdaptMode = cfg.FastPathIpbAdaptMode
	}
	if cfg.NoSiteAge {
		m.SiteAgeHours = 0.0
	}
	if cfg.NoRup {
		m.Disposal.EnableFastingReceptorUpReg = false
		m.State[stubbington.StateRup] = 1.0
	}
	if cfg.NoRandle {
		m.Disposal.EnableMIIR = false
	}
	if cfg.NoSlowTail {
		m.Disposal.FracSlow = 0.0
		m.Insulin.EnableDualPathway = false
	}
	if cfg.HexamerTwoTank {
		m.Insulin.HexamerTwoTank = true
	}
	if cfg.MonomerFraction > 0 {
		m.Insulin.MonomerFractionOverride = cfg.MonomerFraction
	}
	if cfg.KReceptorScale > 0 {
		m.Disposal.KReceptor *= cfg.KReceptorScale
		m.Disposal.KGlut4 *= cfg.KReceptorScale
	}
	needKtr := cfg.BaseKtr > 0 || cfg.FiaspKtr > 0 || cfg.Kn > 0
	if needKtr {
		ktrScale := 1.0
		if m.Insulin.BaseKtr > 0 {
			ktrScale = m.Insulin.BaseKtr / 0.038
		}
		if cfg.BaseKtr > 0 {
			m.Params.BaseKtr = cfg.BaseKtr * ktrScale
			m.Insulin.BaseKtr = m.Params.BaseKtr
		}
		if cfg.FiaspKtr > 0 {
			m.Params.FiaspKtr = cfg.FiaspKtr * ktrScale
			m.Insulin.FiaspKtr = m.Params.FiaspKtr
		}
		if cfg.Kn > 0 {
			m.Params.Kn = cfg.Kn
			m.Insulin.Kn = cfg.Kn
		}
	}
	if reinitFasting && (cfg.NoSlowTail || cfg.HexamerTwoTank || cfg.MonomerFraction > 0 || needKtr) {
		curPlasmaBG := m.GetPlasmaBG()
		curCGMBG := m.GetBG()
		m.InitializeFastingState()
		if curCGMBG > 0 {
			m.InjectBG(curCGMBG)
		} else if curPlasmaBG > 0 {
			m.InjectBG(curPlasmaBG)
		}
	}
	if cfg.NoCircadianIS {
		m.Disposal.EnableCircadianInsulinSens = false
	}
	if cfg.NoCircadianGastric {
		m.Gut.EnableCircadianGastric = false
	}
}

func applyAuditModifiersEnKF(enkf *filter.EnKF, ds *replayDataset, cfg modifierAuditConfig) {
	for _, sm := range enkf.Models {
		applyAuditModifiersModel(sm, cfg, true)
		if len(ds.MedDoses) > 0 {
			optimizer.PreseedStimulantPKState(sm, ds.StepStartUTC, ds.MedDoses)
		}
	}
}

func loadReplayDatasetWindowReadOnly(dbPath string, evalStartUTC, endUTC time.Time) (*replayDataset, error) {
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
		warmObsIdx = i
		break
	}
	if warmObsIdx == -1 {
		return nil, fmt.Errorf("no valid BG readings found in %s .. %s", startStr, endStr)
	}

	type rawMealFull struct {
		ts                              time.Time
		name                            string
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

	return &replayDataset{
		DBPath:         absPath,
		StartUTC:       simLookbackStart,
		EndUTC:         endUTC,
		EvalStartUTC:   evalStartUTC,
		WeightKg:       weight,
		ChampParams:    champParams,
		Steps:          steps,
		StepStartUTC:   simStart,
		BGs:            bgs,
		CleanBoluses:   cleanBoluses,
		RawBoluses:     rawBoluses,
		MealClusters:   mealClusters,
		BolusClusters:  bolusClusters,
		HDWindows:      hdWindows,
		HighFatWindows: hfWindows,
		Exclusions:     exclusions,
		MedDoses:       optMeds,
		SiteTimes:      siteTimes,
		SensorTimes:    sensorTimes,
		FirstObsIdx:    warmObsIdx,
		WarmObsTime:    firstObs.ts.UTC(),
	}, nil
}

type auditRunResult struct {
	Cfg modifierAuditConfig

	// Stratified by site age (only readings where latest site change is strictly known and < 120h)
	SiteAgeBins [3]replayHorizonStats // 0: 0-24h, 1: 24-48h, 2: 48h+
	Site60mBins [3]replayHorizonStats
	Site120Bins [3]replayHorizonStats
	Site180Bins [3]replayHorizonStats

	// Pooled / HighDyn / Baseline open-loop horizons [30, 60, 120, 180]
	HighDynHorizon  [4]replayHorizonStats
	BaselineHorizon [4]replayHorizonStats
	PooledHorizon   [4]replayHorizonStats

	// EnKF prior stats
	EnKFLargeAll    replayHorizonStats
	EnKFLargeEarly  replayHorizonStats
	EnKFLargeLate   replayHorizonStats
	EnKFAll         replayHorizonStats

	// Dec 8 morning checkpoints (present when ds covers Dec 8)
	Dec8AnchorBG     float64
	Dec8OL1132       float64
	Dec8OL1228       float64
	Dec8EnKF1132     float64
	Dec8EnKF1228     float64
	Dec8Post1228IOB  float64
	Dec8Diag1000     dec8DiagSnap
	Dec8Diag1130     dec8DiagSnap
	Dec8Diag1228     dec8DiagSnap

	// Per-bolus open-loop traces captured for Part A clean correction boluses
	CorrCurveDropsPerU map[int64][7]float64 // keyed by bolus Unix sec -> [30, 60, 90, 120, 150, 180, 240] predicted drop/U
}

type dec8DiagSnap struct {
	Set            bool
	BG             float64
	SiteAgeH       float64
	BarrierPenalty float64
	ImmuneMod      float64
	Rup            float64
	FFA            float64
	RandleBrake    float64
	Circadian      float64
	IOB            float64
	COB            float64
}

func snapshotModelDiagnostics(sm *stubbington.StubbingtonModel, cfg modifierAuditConfig, hour float64) dec8DiagSnap {
	siteAge := sm.SiteAgeHours
	if cfg.NoSiteAge {
		siteAge = 0.0
	}
	barrierPenalty := 0.0
	if siteAge > 48.0 {
		barrierPenalty = 0.40 * (siteAge - 48.0) / 24.0
		if barrierPenalty > 0.60 {
			barrierPenalty = 0.60
		}
	}
	immuneMod := 1.0
	if siteAge > 24.0 {
		immuneMod = 1.0 + (siteAge-24.0)/48.0
		if immuneMod > 3.0 {
			immuneMod = 3.0
		}
	}
	ffa := sm.State[stubbington.StatePlasmaFFA]
	randle := 1.0
	if !cfg.NoRandle && sm.Disposal.EnableMIIR && ffa > 450.0 {
		ex := ffa - 450.0
		randle = 1.0 - 0.40*(ex/(ex+450.0))
	}
	circ := 1.0
	if !cfg.NoCircadianIS && sm.Disposal.EnableCircadianInsulinSens && hour >= 0 {
		circ = stubbington.CircadianInsulinSensFactor(hour, 20.0, 0.10)
	}
	cob := (sm.State[stubbington.StateQsto1Carb] + sm.State[stubbington.StateQsto1_Antrum] +
		sm.State[stubbington.StateQsto_LipidBound] + sm.State[stubbington.StateQsto2Carb] +
		sm.State[stubbington.StateQstoLiqCarb] + sm.State[stubbington.StateQstoLiq2Carb] +
		sm.State[stubbington.StateQgutCarb]) / 1000.0
	return dec8DiagSnap{
		Set:            true,
		BG:             sm.GetPlasmaBG(),
		SiteAgeH:       siteAge,
		BarrierPenalty: barrierPenalty,
		ImmuneMod:      immuneMod,
		Rup:            sm.State[stubbington.StateRup],
		FFA:            ffa,
		RandleBrake:    randle,
		Circadian:      circ,
		IOB:            sm.ComputeIOB(),
		COB:            cob,
	}
}

type cleanCorrectionEvent struct {
	BolusTS   time.Time
	Units     float64
	SiteAgeH  float64
	StartBG   float64
	DropAtMin [7]float64 // 30, 60, 90, 120, 150, 180, 240; NaN if missing
	HasAtMin  [7]bool
}

func knownSiteAgeHours(siteTimes []time.Time, t time.Time) (float64, bool) {
	for i := len(siteTimes) - 1; i >= 0; i-- {
		if !siteTimes[i].After(t) {
			hrs := t.Sub(siteTimes[i]).Hours()
			if hrs >= 0 && hrs <= 168.0 {
				return hrs, true
			}
			return 0, false
		}
	}
	return 0, false
}

func runAuditConfigOnDataset(
	ds *replayDataset,
	baseParams []float64,
	cfg modifierAuditConfig,
	minAnchorSpacingMin float64,
	cleanCorrections []cleanCorrectionEvent,
	captureDec8 bool,
) auditRunResult {
	res := auditRunResult{
		Cfg:                cfg,
		CorrCurveDropsPerU: make(map[int64][7]float64),
	}

	firstObs := ds.BGs[ds.FirstObsIdx]
	firstSrc := normalizeBacktestBGSource(firstObs.source, "cgm")
	enkf := filter.NewEnKF(ds.WeightKg, ds.Steps[0].BasalRateUHr, ds.Steps[0].TimeSinceMeal, firstObs.value, baseParams, firstSrc == "cgm")
	applyAuditModifiersEnKF(enkf, ds, cfg)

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
	var lastAnchorTS time.Time

	horizonTargets := [4]float64{30, 60, 120, 180}
	horizonLo := [4]float64{15, 45, 90, 150}
	horizonHi := [4]float64{45, 90, 150, 210}

	dec8AnchorRef := time.Date(2026, 12, 8, 15, 58, 59, 0, time.UTC) // 09:58:59 CST
	dec8Ref1132 := time.Date(2026, 12, 8, 17, 32, 12, 0, time.UTC)   // 11:32:12 CST
	dec8Ref1228 := time.Date(2026, 12, 8, 18, 28, 39, 0, time.UTC)   // 12:28:39 CST
	dec8Check1000 := time.Date(2026, 12, 8, 16, 0, 0, 0, time.UTC)
	dec8Check1130 := time.Date(2026, 12, 8, 17, 30, 0, 0, time.UTC)
	dec8Check1228 := time.Date(2026, 12, 8, 18, 30, 0, 0, time.UTC)

	var dec8Rollout []rolloutPoint
	corrCaptured := make([]bool, len(cleanCorrections))

	for i := 0; i < len(ds.Steps); i++ {
		t := ds.StepStartUTC.Add(time.Duration(i*5) * time.Minute)
		tEnd := t.Add(5 * time.Minute)

		effSiteAge := ageHoursAt(ds.SiteTimes, t, 168.0)
		if cfg.NoSiteAge {
			effSiteAge = 0.0
		}
		enkf.SetAges(effSiteAge, ageHoursAt(ds.SensorTimes, t, 360.0))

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

		if captureDec8 {
			localHr := float64(tEnd.Local().Hour()) + float64(tEnd.Local().Minute())/60.0
			if math.Abs(tEnd.Sub(dec8Check1000).Minutes()) < 2.5 && !res.Dec8Diag1000.Set {
				res.Dec8Diag1000 = snapshotModelDiagnostics(enkf.PosteriorMeanModel(), cfg, localHr)
			}
			if math.Abs(tEnd.Sub(dec8Check1130).Minutes()) < 2.5 && !res.Dec8Diag1130.Set {
				res.Dec8Diag1130 = snapshotModelDiagnostics(enkf.PosteriorMeanModel(), cfg, localHr)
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

			if captureDec8 && !badCGM {
				if math.Abs(obsTS.Sub(dec8AnchorRef).Minutes()) <= 5.0 {
					res.Dec8AnchorBG = obs.value
					post := enkf.PosteriorMeanModel()
					dec8Rollout = rolloutOpenLoopFromPosterior(ds, post, i, tEnd, 180, medIdx)
				}
				if math.Abs(obsTS.Sub(dec8Ref1132).Minutes()) <= 5.0 {
					res.Dec8EnKF1132 = diag.PriorMean
					if v, ok := interpRolloutBG(dec8Rollout, obsTS, src == "fingerstick"); ok {
						res.Dec8OL1132 = v
					}
				}
				if math.Abs(obsTS.Sub(dec8Ref1228).Minutes()) <= 5.0 {
					res.Dec8EnKF1228 = diag.PriorMean
					if v, ok := interpRolloutBG(dec8Rollout, obsTS, src == "fingerstick"); ok {
						res.Dec8OL1228 = v
					}
					post := enkf.PosteriorMeanModel()
					res.Dec8Post1228IOB = post.ComputeIOB()
					localHr := float64(obsTS.Local().Hour()) + float64(obsTS.Local().Minute())/60.0
					res.Dec8Diag1228 = snapshotModelDiagnostics(post, cfg, localHr)
				}
			}

			if obsTS.After(ds.WarmObsTime) && !obsTS.Before(ds.EvalStartUTC) && !isCensoredHigh && !excluded {
				if !math.IsNaN(diag.PriorMean) && !math.IsInf(diag.PriorMean, 0) {
					res.EnKFAll.add(obs.value, diag.PriorMean)
					for bolusIdx+1 < len(ds.CleanBoluses) && ds.CleanBoluses[bolusIdx+1].Timestamp.Before(obsTS) {
						bolusIdx++
					}
					if bolusIdx >= 0 && ds.CleanBoluses[bolusIdx].Units > 8.0 {
						dtMin := obsTS.Sub(ds.CleanBoluses[bolusIdx].Timestamp).Minutes()
						if dtMin > 0 && dtMin <= 240.0 {
							res.EnKFLargeAll.add(obs.value, diag.PriorMean)
							if dtMin <= 90.0 {
								res.EnKFLargeEarly.add(obs.value, diag.PriorMean)
							} else {
								res.EnKFLargeLate.add(obs.value, diag.PriorMean)
							}
						}
					}
				}

				// Open-loop anchor rollout (sampled at >= minAnchorSpacingMin if > 0)
				if minAnchorSpacingMin <= 0 || lastAnchorTS.IsZero() || obsTS.Sub(lastAnchorTS).Minutes() >= minAnchorSpacingMin {
					lastAnchorTS = obsTS
					post := enkf.PosteriorMeanModel()
					roll := rolloutOpenLoopFromPosterior(ds, post, i, tEnd, 215, medIdx)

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

					siteBin := -1
					if anchorSiteAge, knownSite := knownSiteAgeHours(ds.SiteTimes, obsTS); knownSite {
						switch {
						case anchorSiteAge < 24.0:
							siteBin = 0
						case anchorSiteAge < 48.0:
							siteBin = 1
						default:
							siteBin = 2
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
						res.PooledHorizon[h].add(fObs.value, pred)
						if isInHighDynamicWindow(fTS, ds.HDWindows) {
							res.HighDynHorizon[h].add(fObs.value, pred)
						} else {
							res.BaselineHorizon[h].add(fObs.value, pred)
						}
						if siteBin >= 0 {
							res.SiteAgeBins[siteBin].add(fObs.value, pred)
							if h == 1 {
								res.Site60mBins[siteBin].add(fObs.value, pred)
							} else if h == 2 {
								res.Site120Bins[siteBin].add(fObs.value, pred)
							} else if h == 3 {
								res.Site180Bins[siteBin].add(fObs.value, pred)
							}
						}
					}
				}
			}
		}

		// Capture counterfactual clean correction curves at bolus bucket completion
		for cIdx, cc := range cleanCorrections {
			if corrCaptured[cIdx] {
				continue
			}
			if !cc.BolusTS.Before(t) && cc.BolusTS.Before(tEnd) {
				corrCaptured[cIdx] = true
				post := enkf.PosteriorMeanModel()
				// Roll out 250m from post (which already includes the bolus at cc.BolusTS!)
				roll := rolloutOpenLoopFromPosterior(ds, post, i, tEnd, 250, medIdx)
				startPred := post.GetBG()
				targets := [7]int{30, 60, 90, 120, 150, 180, 240}
				var drops [7]float64
				for k, mins := range targets {
					targetTS := cc.BolusTS.Add(time.Duration(mins) * time.Minute)
					if p, ok := interpRolloutBG(roll, targetTS, false); ok {
						drops[k] = (startPred - p) / cc.Units
					}
				}
				res.CorrCurveDropsPerU[cc.BolusTS.Unix()] = drops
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

	// Silence unused helper check if realSiteAge check isn't expanded further
	_ = dec8Check1228
	return res
}

func findCleanCGMCorrectionBoluses(ds *replayDataset) []cleanCorrectionEvent {
	var out []cleanCorrectionEvent
	targets := [7]int{30, 60, 90, 120, 150, 180, 240}

	nearestCGM := func(target time.Time) (float64, bool) {
		idx := sort.Search(len(ds.BGs), func(i int) bool { return !ds.BGs[i].ts.UTC().Before(target) })
		bestVal := 0.0
		bestDist := 11 * time.Minute
		for k := idx - 2; k <= idx+2; k++ {
			if k < 0 || k >= len(ds.BGs) {
				continue
			}
			b := ds.BGs[k]
			if b.value <= 0 || b.source == "fingerstick_hi" {
				continue
			}
			if d := absDuration(b.ts.UTC().Sub(target)); d < bestDist {
				bestDist = d
				bestVal = b.value
			}
		}
		if bestDist > 10*time.Minute || bestVal <= 0 {
			return 0, false
		}
		return bestVal, true
	}

	dedupBoluses := deduplicateBoluses(ds.RawBoluses)
	for _, b := range dedupBoluses {
		ts := b.ts.UTC()
		if ts.Before(ds.EvalStartUTC) || ts.After(ds.EndUTC.Add(-190*time.Minute)) {
			continue
		}
		if b.durationMin > 0 || b.units < 1.5 {
			continue
		}
		// Skip if any exclusion overlaps [-60m, +180m]
		exclOverlap := false
		for _, ex := range ds.Exclusions {
			if ts.Add(-60*time.Minute).Before(ex.EndTS) && ts.Add(180*time.Minute).After(ex.StartTS) {
				exclOverlap = true
				break
			}
		}
		if exclOverlap {
			continue
		}
		// Require zero other boluses in [-90m, +180m]
		isolatedBolus := true
		for _, ob := range dedupBoluses {
			if ob.ts.Equal(b.ts) {
				continue
			}
			dt := ob.ts.UTC().Sub(ts).Minutes()
			if dt >= -90.0 && dt <= 180.0 {
				isolatedBolus = false
				break
			}
		}
		if !isolatedBolus {
			continue
		}
		// Require zero meals in [-120m, +180m]
		mealFree := true
		for _, st := range ds.Steps {
			if st.CarbsG <= 0 && st.FatG <= 0 && st.ProteinG <= 0 {
				continue
			}
			stTS, pErr := time.Parse(time.RFC3339, st.Timestamp)
			if pErr != nil {
				continue
			}
			dt := stTS.UTC().Sub(ts).Minutes()
			if dt >= -120.0 && dt <= 180.0 {
				mealFree = false
				break
			}
		}
		if !mealFree {
			continue
		}
		startBG, ok0 := nearestCGM(ts)
		if !ok0 || startBG < 150.0 {
			continue
		}
		siteAgeH, _ := knownSiteAgeHours(ds.SiteTimes, ts)
		ev := cleanCorrectionEvent{
			BolusTS:  ts,
			Units:    b.units,
			SiteAgeH: siteAgeH,
			StartBG:  startBG,
		}
		if _, hasKnown := knownSiteAgeHours(ds.SiteTimes, ts); !hasKnown {
			ev.SiteAgeH = -1.0
		}
		validHorizons := 0
		for k, mins := range targets {
			if bg, ok := nearestCGM(ts.Add(time.Duration(mins) * time.Minute)); ok {
				ev.HasAtMin[k] = true
				ev.DropAtMin[k] = (startBG - bg) / b.units
				if mins <= 180 {
					validHorizons++
				}
			}
		}
		// Require coverage at 60m, 120m, 180m at minimum
		if ev.HasAtMin[1] && ev.HasAtMin[3] && ev.HasAtMin[5] && validHorizons >= 4 {
			out = append(out, ev)
		}
	}
	return out
}

func absDuration(d time.Duration) time.Duration {
	if d < 0 {
		return -d
	}
	return d
}

func TestModifierAndDIAAudit(t *testing.T) {
	dbPath := strings.TrimSpace(os.Getenv("REPLAY_2LEVER_DB"))
	if dbPath == "" {
		t.Skip("set REPLAY_2LEVER_DB=/path/to/betadaemon.db to run read-only modifier & DIA audit")
	}

	absPath, err := filepath.Abs(dbPath)
	if err != nil {
		t.Fatalf("filepath.Abs(%q): %v", dbPath, err)
	}
	beforeStat, err := os.Stat(absPath)
	if err != nil {
		if os.IsNotExist(err) {
			t.Skipf("REPLAY_2LEVER_DB file %q not present; skipping read-only modifier & DIA audit", absPath)
		}
		t.Fatalf("stat(%q): %v", absPath, err)
	}
	defer func() {
		afterStat, statErr := os.Stat(absPath)
		if statErr != nil {
			t.Fatalf("post-test stat(%q): %v", absPath, statErr)
		}
		if afterStat.Size() != beforeStat.Size() || !afterStat.ModTime().Equal(beforeStat.ModTime()) {
			t.Fatalf("read-only violation: %s changed", absPath)
		}
	}()

	// Load two clean eras strictly read-only:
	// 1. CGM Era: 2026-05-16 .. 2026-06-18 (meals + boluses + dense 5-min CGM)
	// 2. Paired Site-Change + CGM subwindow: 2026-06-02 .. 2026-06-18
	// 3. Recent Fingerstick Era: last 14 days through Dec 8 12:28 PM
	cgmStart := time.Date(2026, 5, 16, 6, 0, 0, 0, time.UTC)
	cgmEnd := time.Date(2026, 6, 18, 6, 0, 0, 0, time.UTC)
	cgmDS, err := loadReplayDatasetWindowReadOnly(absPath, cgmStart, cgmEnd)
	if err != nil {
		t.Fatalf("load cgm era: %v", err)
	}
	recentDS, err := loadReplayDatasetReadOnly(absPath, 14)
	if err != nil {
		t.Fatalf("load recent fingerstick era: %v", err)
	}

	// Active seeded champion params (preserving DB GSymp/GWithdraw, neutral KtrMult=1.00)
	baseParams := make([]float64, len(recentDS.ChampParams))
	copy(baseParams, recentDS.ChampParams)
	baseParams[0] = 1.0881
	baseParams[1] = 1.0125
	baseParams[2] = 1.0308
	baseParams[3] = 1.0000
	baseParams[16] = 1.0000

	cleanCorrs := findCleanCGMCorrectionBoluses(cgmDS)

	configs := []modifierAuditConfig{
		{Name: "Baseline (Prod)"},
		{Name: "No Site-Age Penalty", NoSiteAge: true},
		{Name: "No Fasting Rup", NoRup: true},
		{Name: "No Randle/FFA Brake", NoRandle: true},
		{Name: "No Slow Tail (Short DIA)", NoSlowTail: true},
		{Name: "No Circadian IS", NoCircadianIS: true},
		{Name: "No Circadian Gastric", NoCircadianGastric: true},
		{Name: "Combo: NoSiteAge+NoRup", NoSiteAge: true, NoRup: true},
		{Name: "Combo: NoSiteAge+ShortDIA", NoSiteAge: true, NoSlowTail: true},
		{Name: "Combo: NoSite+NoRup+ShortDIA", NoSiteAge: true, NoRup: true, NoSlowTail: true},
	}

	cgmResults := make([]auditRunResult, len(configs))
	recentResults := make([]auditRunResult, len(configs))

	workers := runtime.NumCPU()
	if workers > 6 {
		workers = 6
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
				cfg := configs[idx]
				cgmResults[idx] = runAuditConfigOnDataset(cgmDS, baseParams, cfg, 30.0, cleanCorrs, false)
				recentResults[idx] = runAuditConfigOnDataset(recentDS, baseParams, cfg, 0.0, nil, true)
			}
		}()
	}
	wg.Wait()

	// ─── PART A: Empirical Clean Correction Action Curve ──────────────────
	fmt.Printf("\n=== PART A: EMPIRICAL CLEAN RAPID CORRECTION CURVE (May 16–Jun 17 CGM Era, n=%d) ===\n", len(cleanCorrs))
	if len(cleanCorrs) > 0 {
		fmt.Printf("%-16s | %5s | %7s | %6s | %6s | %6s | %6s | %6s | %7s\n",
			"Bolus Time", "Units", "SiteAge", "StartBG", "d30/U", "d60/U", "d90/U", "d120/U", "d180/U")
		for _, cc := range cleanCorrs {
			siteStr := "  unk  "
			if cc.SiteAgeH >= 0 && cc.SiteAgeH <= 120 {
				siteStr = fmt.Sprintf("%5.1fh ", cc.SiteAgeH)
			}
			fD := func(idx int) string {
				if !cc.HasAtMin[idx] {
					return "    --"
				}
				return fmt.Sprintf("%+6.1f", cc.DropAtMin[idx])
			}
			fmt.Printf("%-16s | %4.2fU | %s | %7.0f | %s | %s | %s | %s | %s\n",
				cc.BolusTS.Local().Format("2006-01-02 15:04"), cc.Units, siteStr, cc.StartBG,
				fD(0), fD(1), fD(2), fD(3), fD(5))
		}

		// Mean empirical vs model drop/U and % of 180m drop
		horizons := [7]int{30, 60, 90, 120, 150, 180, 240}
		var empMean [7]float64
		var empCnt [7]int
		for _, cc := range cleanCorrs {
			for k := 0; k < 7; k++ {
				if cc.HasAtMin[k] {
					empMean[k] += cc.DropAtMin[k]
					empCnt[k]++
				}
			}
		}
		for k := 0; k < 7; k++ {
			if empCnt[k] > 0 {
				empMean[k] /= float64(empCnt[k])
			}
		}

		modelAvgDrop := func(cfgIdx int) [7]float64 {
			var sum [7]float64
			var cnt [7]int
			for _, cc := range cleanCorrs {
				drops, ok := cgmResults[cfgIdx].CorrCurveDropsPerU[cc.BolusTS.Unix()]
				if !ok {
					continue
				}
				for k := 0; k < 7; k++ {
					if cc.HasAtMin[k] {
						sum[k] += drops[k]
						cnt[k]++
					}
				}
			}
			var avg [7]float64
			for k := 0; k < 7; k++ {
				if cnt[k] > 0 {
					avg[k] = sum[k] / float64(cnt[k])
				}
			}
			return avg
		}

		baseCorr := modelAvgDrop(0)
		noSiteCorr := modelAvgDrop(1)
		shortDIACorr := modelAvgDrop(4)
		comboNS := modelAvgDrop(8)
		comboAll := modelAvgDrop(9)

		fmt.Println("\n-- Mean Drop per 1U (mg/dL/U) & Share of 180m Action: Empirical CGM vs Open-Loop ODE --")
		fmt.Printf("%-7s | %3s | %-15s | %-15s | %-15s | %-15s | %-15s | %-15s\n",
			"Horizon", "n", "Empirical CGM", "Baseline(Prod)", "NoSiteAge", "ShortDIA", "NoSite+Short", "NoSite+NoRup+Sh")
		fmtRow := func(v, ref180 float64) string {
			pct := 0.0
			if math.Abs(ref180) > 1e-6 {
				pct = 100.0 * v / ref180
			}
			return fmt.Sprintf("%+5.1f (%5.0f%%)", v, pct)
		}
		for k, mins := range horizons {
			fmt.Printf("%4dm   | %3d | %-15s | %-15s | %-15s | %-15s | %-15s | %-15s\n",
				mins, empCnt[k],
				fmtRow(empMean[k], empMean[5]),
				fmtRow(baseCorr[k], baseCorr[5]),
				fmtRow(noSiteCorr[k], noSiteCorr[5]),
				fmtRow(shortDIACorr[k], shortDIACorr[5]),
				fmtRow(comboNS[k], comboNS[5]),
				fmtRow(comboAll[k], comboAll[5]),
			)
		}
	}

	// ─── PART B: Site-Age Stratification (0-24h vs 24-48h vs 48h+) ────────
	fmt.Println("\n=== PART B: SITE-AGE STRATIFICATION (Baseline Penalty ON vs OFF) ===")
	binLabels := [3]string{"0-24h", "24-48h", "48h+"}
	printSiteEra := func(title string, baseRes, noSiteRes auditRunResult) {
		fmt.Printf("\n-- %s --\n", title)
		fmt.Printf("%-7s | %4s | %-22s | %-22s | %-16s | %-16s | %-16s\n",
			"SiteAge", "n", "Base All(RMSE/MAE/Sgn)", "NoSite All(R/M/Sgn)", "60m Sign(B->N)", "120m Sign(B->N)", "180m Sign(B->N)")
		for b := 0; b < 3; b++ {
			bR, bM, bS := baseRes.SiteAgeBins[b].metrics()
			nR, nM, nS := noSiteRes.SiteAgeBins[b].metrics()
			_, _, b60 := baseRes.Site60mBins[b].metrics()
			_, _, n60 := noSiteRes.Site60mBins[b].metrics()
			_, _, b120 := baseRes.Site120Bins[b].metrics()
			_, _, n120 := noSiteRes.Site120Bins[b].metrics()
			_, _, b180 := baseRes.Site180Bins[b].metrics()
			_, _, n180 := noSiteRes.Site180Bins[b].metrics()
			fmt.Printf("%-7s | %4d | %5.1f / %5.1f / %+6.1f  | %5.1f / %5.1f / %+6.1f  | %+6.1f -> %+6.1f | %+6.1f -> %+6.1f | %+6.1f -> %+6.1f\n",
				binLabels[b], baseRes.SiteAgeBins[b].Count,
				bR, bM, bS, nR, nM, nS,
				b60, n60, b120, n120, b180, n180)
		}
	}
	printSiteEra("CGM Era w/ Known Site Age (Jun 1–Jun 17)", cgmResults[0], cgmResults[1])
	printSiteEra("Recent Fingersticks w/ Known Site Age (Nov 29–Dec 8)", recentResults[0], recentResults[1])

	// ─── PART C: Leave-One-Out Modifier Ablation Table ────────────────────
	fmt.Println("\n=== PART C: LEAVE-ONE-OUT MODIFIER ABLATION (Open-Loop Multi-Horizon & EnKF >8U) ===")
	fmt.Printf("%-26s | %-23s | %-18s | %-18s | %-18s | %-15s\n",
		"Config", "CGM Pooled(R/M/Sign)", "CGM 60/120/180 R", "Rec HighDyn(R/S)", "Rec Norm(R/S)", "Rec EnKF>8U(S)")
	for i := range configs {
		cPooled := combineHorizonStats(cgmResults[i].PooledHorizon)
		cR, cM, cS := cPooled.metrics()
		c60, _, _ := cgmResults[i].PooledHorizon[1].metrics()
		c120, _, _ := cgmResults[i].PooledHorizon[2].metrics()
		c180, _, _ := cgmResults[i].PooledHorizon[3].metrics()

		hd := combineHorizonStats(recentResults[i].HighDynHorizon)
		hdR, _, hdS := hd.metrics()
		no := combineHorizonStats(recentResults[i].BaselineHorizon)
		noR, _, noS := no.metrics()
		lgR, _, lgS := recentResults[i].EnKFLargeAll.metrics()

		fmt.Printf("%-26s | %5.2f / %5.2f / %+6.2f | %5.1f / %5.1f / %5.1f | %5.2f / %+6.2f   | %5.2f / %+6.2f   | %+6.1f (R=%4.1f)\n",
			configs[i].Name,
			cR, cM, cS,
			c60, c120, c180,
			hdR, hdS,
			noR, noS,
			lgS, lgR)
	}

	// ─── PART D: Dec 8 Morning Correction & Modifier Internals ─────────────
	b0 := recentResults[0]
	fmt.Println("\n=== PART D: DEC 8 MORNING CORRECTION (09:58 AM 275 + 4.9U -> 11:32 AM 164 -> 12:28 PM 149) ===")
	fmt.Println("-- Baseline (Prod) Internal Modifier State During Correction --")
	fmt.Printf("%-8s | %6s | %7s | %7s | %6s | %5s | %6s | %6s | %5s | %5s | %5s\n",
		"Time", "BG", "SiteAge", "Barrier", "ImmDeg", "Rup", "FFA", "Randle", "Circ", "IOB", "COB")
	printDiag := func(lbl string, d dec8DiagSnap) {
		fmt.Printf("%-8s | %6.1f | %6.1fh | %6.1f%% | %5.2fx | %5.2f | %6.0f | %5.2fx | %5.2f | %4.2fU | %4.1fg\n",
			lbl, d.BG, d.SiteAgeH, d.BarrierPenalty*100.0, d.ImmuneMod, d.Rup, d.FFA, d.RandleBrake, d.Circadian, d.IOB, d.COB)
	}
	printDiag("10:00 AM", b0.Dec8Diag1000)
	printDiag("11:30 AM", b0.Dec8Diag1130)
	printDiag("12:28 PM", b0.Dec8Diag1228)

	fmt.Println("\n-- Config Comparison vs Actual 11:32 AM (164 mg/dL) and 12:28 PM (149 mg/dL) --")
	fmt.Printf("%-26s | %-15s | %-15s | %-15s | %-15s | %7s\n",
		"Config", "OL@11:32 (Res)", "OL@12:28 (Res)", "EnKF@11:32(Res)", "EnKF@12:28(Res)", "IOB@12:28")
	for _, r := range recentResults {
		fmt.Printf("%-26s | %5.1f (%+6.1f)  | %5.1f (%+6.1f)  | %5.1f (%+6.1f)  | %5.1f (%+6.1f)  | %6.2fU\n",
			r.Cfg.Name,
			r.Dec8OL1132, 164.0-r.Dec8OL1132,
			r.Dec8OL1228, 149.0-r.Dec8OL1228,
			r.Dec8EnKF1132, 164.0-r.Dec8EnKF1132,
			r.Dec8EnKF1228, 149.0-r.Dec8EnKF1228,
			r.Dec8Post1228IOB)
	}
}

func measureAuditClamp5U(weight, basalUHr float64, params []float64, cfg modifierAuditConfig) (tMaxI, tMaxUid float64) {
	m := stubbington.NewStubbingtonModel(weight, 110.0, basalUHr, 360.0)
	m.ApplyTuning(params)
	applyAuditModifiersModel(m, cfg, true)
	m.EnableAutoBasal = false
	m.SiteAgeHours = 0.0
	m.AddInsulin(5.0)
	var peakI, peakUid float64
	for step := 1; step <= 3000; step++ {
		ts := float64(step-1) * 0.1
		next := solver.Integrate(ts, m.GetStateVector(), 0.1, m.Equations)
		m.SetStateVector(next)
		m.InjectBG(110.0)
		if i := m.State[stubbington.StateIp] / m.Insulin.VI; i > peakI {
			peakI = i
			tMaxI = ts + 0.1
		}
		if uid := m.GetDiagnostics().Uid; uid > peakUid {
			peakUid = uid
			tMaxUid = ts + 0.1
		}
	}
	return tMaxI, tMaxUid
}

func TestAuditOptInFieldsNeutralIdentity(t *testing.T) {
	run := func(twoTank bool, mono float64, ffaTau float64, ipbMode int, withMeal bool) (bgs []float64, dIp0, dFFA0, appearedPmol, remPmol float64) {
		m := stubbington.NewStubbingtonModel(81.87, 110.0, 1.0, 360.0)
		m.SetWallClockHour(12.0)
		m.Insulin.HexamerTwoTank = twoTank
		m.Insulin.MonomerFractionOverride = mono
		m.Gut.FFAClearanceTau = ffaTau
		m.Disposal.FastPathIpbAdaptMode = ipbMode
		m.InitializeFastingState()

		d0 := m.Equations(0, m.GetStateVector())
		dIp0 = d0[stubbington.StateIp]
		dFFA0 = d0[stubbington.StatePlasmaFFA]

		mMass := m.Clone().(*stubbington.StubbingtonModel)
		mMass.BasalRateUHr = 0.0
		mMass.Params.Kdeg = 0.0
		mMass.Insulin.Kdeg = 0.0
		mMass.InitializeFastingState()
		mMass.AddInsulin(5.0)
		for min := 0; min < 720; min++ {
			snap := mMass.GetDiagnostics()
			appearedPmol += snap.RaI * mMass.Params.BW
			next := solver.Integrate(float64(min%5), mMass.GetStateVector(), 1.0, mMass.Equations)
			mMass.SetStateVector(next)
		}
		st := mMass.State
		remPmol = st[stubbington.StateT1] + st[stubbington.StateT2] + st[stubbington.StateT3] +
			st[stubbington.StateT4] + st[stubbington.StateT5] + st[stubbington.StateTLymph]

		m.AddInsulin(4.0)
		if withMeal {
			m.AddMeal(60.0, 10.0, 30.0, 20.0, 4.0, 65.0)
		}
		bgs = make([]float64, 0, 48)
		for min := 0; min < 240; min++ {
			next := solver.Integrate(float64(min%5), m.GetStateVector(), 1.0, m.Equations)
			m.SetStateVector(next)
			if (min+1)%5 == 0 {
				bgs = append(bgs, m.GetPlasmaBG())
			}
		}
		return bgs, dIp0, dFFA0, appearedPmol, remPmol
	}

	// 1. Zero-value opt-in fields must match explicit Clean-B + SubQ-2b production defaults bit-for-bit.
	bgZero, _, _, _, _ := run(false, 0.0, 0.0, 0, true)
	bgExplicit, _, _, _, _ := run(false, stubbington.DefaultMonomerFraction, stubbington.DefaultFFAClearanceTau, 0, true)
	for i := range bgZero {
		if bgZero[i] != bgExplicit[i] {
			t.Fatalf("step %d mismatch between zero defaults and explicit (false,%.2f,%.0f,0): %.12f vs %.12f",
				i, stubbington.DefaultMonomerFraction, stubbington.DefaultFFAClearanceTau, bgZero[i], bgExplicit[i])
		}
	}

	// 2. Opt-in modes and explicit legacy overrides preserve exact fasting equilibrium and 100% SC insulin mass conservation.
	cases := []struct {
		name    string
		twoTank bool
		mono    float64
		ffaTau  float64
		ipbMode int
	}{
		{"TwoTank", true, 0.0, 0.0, 0},
		{"LegacyMono30", false, 0.30, 0.0, 0},
		{"LegacyFFA180", false, 0.0, 180.0, 0},
		{"PureIpbAdapt", false, 0.0, 0.0, 1},
		{"NoIpbAdapt", false, 0.0, 0.0, 2},
		{"TwoTank+Mono50+FFA180", true, 0.50, 180.0, 0},
	}
	for _, tc := range cases {
		_, dIp0, dFFA0, app, rem := run(tc.twoTank, tc.mono, tc.ffaTau, tc.ipbMode, false)
		if math.Abs(dIp0) > 1e-6 || math.Abs(dFFA0) > 1e-6 {
			t.Fatalf("%s fasting equilibrium violated: dIp0=%.2e dFFA0=%.2e", tc.name, dIp0, dFFA0)
		}
		const expectedPmol = 5.0 * 6000.0
		relErr := math.Abs((app+rem)-expectedPmol) / expectedPmol
		if relErr > 0.005 {
			t.Fatalf("%s insulin mass conservation error %.3f%% (app=%.1f rem=%.1f exp=%.1f)",
				tc.name, relErr*100.0, app, rem, expectedPmol)
		}
	}
}

func TestCleanupAndSubQBenchmark(t *testing.T) {
	dbPath := strings.TrimSpace(os.Getenv("REPLAY_2LEVER_DB"))
	if dbPath == "" {
		t.Skip("set REPLAY_2LEVER_DB=/path/to/betadaemon.db to run read-only cleanup & SubQ benchmark")
	}

	absPath, err := filepath.Abs(dbPath)
	if err != nil {
		t.Fatalf("filepath.Abs(%q): %v", dbPath, err)
	}
	beforeStat, err := os.Stat(absPath)
	if err != nil {
		if os.IsNotExist(err) {
			t.Skipf("REPLAY_2LEVER_DB file %q not present; skipping read-only modifier & DIA audit", absPath)
		}
		t.Fatalf("stat(%q): %v", absPath, err)
	}
	defer func() {
		afterStat, statErr := os.Stat(absPath)
		if statErr != nil {
			t.Fatalf("post-test stat(%q): %v", absPath, statErr)
		}
		if afterStat.Size() != beforeStat.Size() || !afterStat.ModTime().Equal(beforeStat.ModTime()) {
			t.Fatalf("read-only violation: %s changed", absPath)
		}
	}()

	cgmStart := time.Date(2026, 5, 16, 6, 0, 0, 0, time.UTC)
	cgmEnd := time.Date(2026, 6, 18, 6, 0, 0, 0, time.UTC)
	cgmDS, err := loadReplayDatasetWindowReadOnly(absPath, cgmStart, cgmEnd)
	if err != nil {
		t.Fatalf("load cgm era: %v", err)
	}
	recentDS, err := loadReplayDatasetReadOnly(absPath, 14)
	if err != nil {
		t.Fatalf("load recent fingerstick era: %v", err)
	}

	roConn, err := sql.Open("sqlite3", fmt.Sprintf("file:%s?mode=ro&_query_only=1", absPath))
	if err != nil {
		t.Fatalf("open ro sqlite: %v", err)
	}
	basalUHr := 1.0
	func() {
		oldDB := db
		db = roConn
		defer func() { db = oldDB }()
		if b := GetCurrentBasalRateUHr(); b > 0 {
			basalUHr = b
		}
	}()
	roConn.Close()

	baseParams := make([]float64, len(recentDS.ChampParams))
	copy(baseParams, recentDS.ChampParams)
	baseParams[0] = 1.0881
	baseParams[1] = 1.0125
	baseParams[2] = 1.0308
	baseParams[3] = 1.0000
	baseParams[16] = 1.0000

	cleanCorrs := findCleanCGMCorrectionBoluses(cgmDS)

	runBatch := func(cfgs []modifierAuditConfig) ([]auditRunResult, []auditRunResult, [][2]float64) {
		cgmRes := make([]auditRunResult, len(cfgs))
		recRes := make([]auditRunResult, len(cfgs))
		clamps := make([][2]float64, len(cfgs))

		workers := runtime.NumCPU()
		if workers > 6 {
			workers = 6
		}
		jobs := make(chan int, len(cfgs))
		for i := range cfgs {
			jobs <- i
		}
		close(jobs)

		var wg sync.WaitGroup
		for w := 0; w < workers; w++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for idx := range jobs {
					cfg := cfgs[idx]
					cgmRes[idx] = runAuditConfigOnDataset(cgmDS, baseParams, cfg, 30.0, cleanCorrs, false)
					recRes[idx] = runAuditConfigOnDataset(recentDS, baseParams, cfg, 0.0, nil, true)
					tI, tU := measureAuditClamp5U(recentDS.WeightKg, basalUHr, baseParams, cfg)
					clamps[idx] = [2]float64{tI, tU}
				}
			}()
		}
		wg.Wait()
		return cgmRes, recRes, clamps
	}

	// ─── PART 1: Combined Heuristic Cleanup Ablation ──────────────────────
	cleanCfgs := []modifierAuditConfig{
		{Name: "Baseline (Prod)"},
		{Name: "Clean-A (NoSite+NoRup+NoFFA)", NoSiteAge: true, NoRup: true, NoRandle: true},
		{Name: "Clean-B (NoSite+NoRup+FFA75m)", NoSiteAge: true, NoRup: true, FFAClearanceTau: 75.0},
		{Name: "Clean-C (CleanA+NoCircIS/G)", NoSiteAge: true, NoRup: true, NoRandle: true, NoCircadianIS: true, NoCircadianGastric: true},
	}
	cgmClean, recClean, clampClean := runBatch(cleanCfgs)

	// Pick best Clean-* (idx 1..3) by combined CGM Pooled RMSE + Recent HighDyn RMSE
	bestCleanIdx := 1
	bestScore := math.MaxFloat64
	for idx := 1; idx < len(cleanCfgs); idx++ {
		cR, _, _ := combineHorizonStats(cgmClean[idx].PooledHorizon).metrics()
		hdR, _, _ := combineHorizonStats(recClean[idx].HighDynHorizon).metrics()
		score := cR + hdR
		if score < bestScore {
			bestScore = score
			bestCleanIdx = idx
		}
	}
	winClean := cleanCfgs[bestCleanIdx]

	// ─── PART 2: Early SubQ Transit / Hexamer Chain on Top of Winner ──────
	withSubQ := func(name string, twoTank bool, mono, recScale float64) modifierAuditConfig {
		c := winClean
		c.Name = name
		c.HexamerTwoTank = twoTank
		c.MonomerFraction = mono
		c.KReceptorScale = recScale
		return c
	}
	subqCfgs := []modifierAuditConfig{
		withSubQ("SubQ-1 (2-Tank Hexamer)", true, 0, 0),
		withSubQ("SubQ-2a (50% Monomer)", false, 0.50, 0),
		withSubQ("SubQ-2b (60% Monomer)", false, 0.60, 0),
		withSubQ("SubQ-3 (1.5x KReceptor)", false, 0, 1.50),
		withSubQ("SubQ-C1 (2-Tank+1.5xRec)", true, 0, 1.50),
		withSubQ("SubQ-C2 (50%Mono+1.5xRec)", false, 0.50, 1.50),
		withSubQ("SubQ-C3 (2Tank+50%M+1.5Rec)", true, 0.50, 1.50),
	}
	cgmSubQ, recSubQ, clampSubQ := runBatch(subqCfgs)

	// Merge all rows for compact printing
	allCfgs := append(append([]modifierAuditConfig(nil), cleanCfgs...), subqCfgs...)
	allCGM := append(append([]auditRunResult(nil), cgmClean...), cgmSubQ...)
	allRec := append(append([]auditRunResult(nil), recClean...), recSubQ...)
	allClamps := append(append([][2]float64(nil), clampClean...), clampSubQ...)

	// ─── TABLE 1: Stratified Benchmark Table ──────────────────────────────
	fmt.Printf("\n=== TABLE 1: STRATIFIED BENCHMARK TABLE (Part 2 base winner = %s) ===\n", winClean.Name)
	fmt.Printf("%-29s | %-11s | %-15s | %-7s | %-7s | %-14s | %-14s | %-10s | %-12s | %-12s | %7s\n",
		"Config", "Clamp tI/tU", "CGM Pool(R/30..)", "CGM180R", "CGMSign",
		"Rec HighDynR(S)", "Rec Norm R(S)", "EnKF>8U S",
		"Dec8@11:32", "Dec8@12:28", "IOB@1228")
	for i := range allCfgs {
		cPooled := combineHorizonStats(allCGM[i].PooledHorizon)
		cR, _, cS := cPooled.metrics()
		c180, _, _ := allCGM[i].PooledHorizon[3].metrics()
		hdR, _, hdS := combineHorizonStats(allRec[i].HighDynHorizon).metrics()
		noR, _, noS := combineHorizonStats(allRec[i].BaselineHorizon).metrics()
		_, _, lgS := allRec[i].EnKFLargeAll.metrics()

		r := allRec[i]
		fmt.Printf("%-29s | %4.1f /%4.1fm | %5.2f           | %7.1f | %+7.2f | %5.2f (%+6.2f) | %5.2f (%+6.2f) | %+9.1f | %5.1f(%+5.1f) | %5.1f(%+5.1f) | %6.2fU\n",
			allCfgs[i].Name,
			allClamps[i][0], allClamps[i][1],
			cR, c180, cS,
			hdR, hdS,
			noR, noS,
			lgS,
			r.Dec8EnKF1132, 164.0-r.Dec8EnKF1132,
			r.Dec8EnKF1228, 149.0-r.Dec8EnKF1228,
			r.Dec8Post1228IOB)
	}

	// Print CGM 30/60/120/180 breakdown cleanly
	fmt.Println("\n-- CGM Horizon RMSE Breakdown (May 16–Jun 17, 5-min traces) --")
	fmt.Printf("%-29s | %6s | %6s | %6s | %6s | %7s\n", "Config", "30m R", "60m R", "120m R", "180m R", "PooledR")
	for i := range allCfgs {
		r30, _, _ := allCGM[i].PooledHorizon[0].metrics()
		r60, _, _ := allCGM[i].PooledHorizon[1].metrics()
		r120, _, _ := allCGM[i].PooledHorizon[2].metrics()
		r180, _, _ := allCGM[i].PooledHorizon[3].metrics()
		rp, _, _ := combineHorizonStats(allCGM[i].PooledHorizon).metrics()
		fmt.Printf("%-29s | %6.2f | %6.2f | %6.2f | %6.2f | %7.2f\n",
			allCfgs[i].Name, r30, r60, r120, r180, rp)
	}

	// ─── TABLE 2: 14-Bolus Empirical Action Curve Table ───────────────────
	fmt.Printf("\n=== TABLE 2: 14-BOLUS EMPIRICAL ACTION CURVE (Mean Drop mg/dL per 1U) ===\n")
	horizons := [7]int{30, 60, 90, 120, 150, 180, 240}
	var empMean [7]float64
	var empCnt [7]int
	for _, cc := range cleanCorrs {
		for k := 0; k < 7; k++ {
			if cc.HasAtMin[k] {
				empMean[k] += cc.DropAtMin[k]
				empCnt[k]++
			}
		}
	}
	for k := 0; k < 7; k++ {
		if empCnt[k] > 0 {
			empMean[k] /= float64(empCnt[k])
		}
	}

	avgCorrForResult := func(res auditRunResult) [7]float64 {
		var sum [7]float64
		var cnt [7]int
		for _, cc := range cleanCorrs {
			drops, ok := res.CorrCurveDropsPerU[cc.BolusTS.Unix()]
			if !ok {
				continue
			}
			for k := 0; k < 7; k++ {
				if cc.HasAtMin[k] {
					sum[k] += drops[k]
					cnt[k]++
				}
			}
		}
		var avg [7]float64
		for k := 0; k < 7; k++ {
			if cnt[k] > 0 {
				avg[k] = sum[k] / float64(cnt[k])
			}
		}
		return avg
	}

	fmt.Printf("%-29s | %7s | %7s | %7s | %7s | %7s | %7s\n",
		"Series", "30m/U", "60m/U", "90m/U", "120m/U", "180m/U", "240m/U")
	printCurveRow := func(label string, vals [7]float64) {
		fmt.Printf("%-29s | %+7.1f | %+7.1f | %+7.1f | %+7.1f | %+7.1f | %+7.1f\n",
			label, vals[0], vals[1], vals[2], vals[3], vals[5], vals[6])
	}
	_ = horizons
	printCurveRow("ACTUAL CGM (n=14)", empMean)
	for i := range allCfgs {
		printCurveRow(allCfgs[i].Name, avgCorrForResult(allCGM[i]))
	}
}

func TestArm3aProofBenchmark(t *testing.T) {
	dbPath := strings.TrimSpace(os.Getenv("REPLAY_2LEVER_DB"))
	if dbPath == "" {
		t.Skip("set REPLAY_2LEVER_DB=/path/to/betadaemon.db to run read-only Arm 3a proof benchmark")
	}

	absPath, err := filepath.Abs(dbPath)
	if err != nil {
		t.Fatalf("filepath.Abs(%q): %v", dbPath, err)
	}
	beforeStat, err := os.Stat(absPath)
	if err != nil {
		if os.IsNotExist(err) {
			t.Skipf("REPLAY_2LEVER_DB file %q not present; skipping read-only Arm 3a proof benchmark", absPath)
		}
		t.Fatalf("stat(%q): %v", absPath, err)
	}
	defer func() {
		afterStat, statErr := os.Stat(absPath)
		if statErr != nil {
			t.Fatalf("post-test stat(%q): %v", absPath, statErr)
		}
		if afterStat.Size() != beforeStat.Size() || !afterStat.ModTime().Equal(beforeStat.ModTime()) {
			t.Fatalf("read-only violation: %s changed", absPath)
		}
	}()

	cgmStart := time.Date(2026, 5, 16, 6, 0, 0, 0, time.UTC)
	cgmEnd := time.Date(2026, 6, 18, 6, 0, 0, 0, time.UTC)
	cgmDS, err := loadReplayDatasetWindowReadOnly(absPath, cgmStart, cgmEnd)
	if err != nil {
		t.Fatalf("load cgm era: %v", err)
	}
	recentDS, err := loadReplayDatasetReadOnly(absPath, 14)
	if err != nil {
		t.Fatalf("load recent fingerstick era: %v", err)
	}

	roConn, err := sql.Open("sqlite3", fmt.Sprintf("file:%s?mode=ro&_query_only=1", absPath))
	if err != nil {
		t.Fatalf("open ro sqlite: %v", err)
	}
	basalUHr := 1.0
	func() {
		oldDB := db
		db = roConn
		defer func() { db = oldDB }()
		if b := GetCurrentBasalRateUHr(); b > 0 {
			basalUHr = b
		}
	}()
	roConn.Close()

	baseParams := make([]float64, len(recentDS.ChampParams))
	copy(baseParams, recentDS.ChampParams)
	baseParams[0] = 1.0881
	baseParams[1] = 1.0125
	baseParams[2] = 1.0308
	baseParams[3] = 1.0000
	baseParams[16] = 1.0000

	cleanCorrs := findCleanCGMCorrectionBoluses(cgmDS)

	cfgs := []modifierAuditConfig{
		{Name: "Current Prod (ISM=1.0881)"},
		{Name: "Current Prod (ISM=1.0000)", ISMOverride: 1.0000},
		{Name: "Pure IpbAdapt (ISM=1.0881)", FastPathIpbAdaptMode: 1},
		{Name: "Pure IpbAdapt (ISM=1.0000)", FastPathIpbAdaptMode: 1, ISMOverride: 1.0000},
		{Name: "No IpbAdapt (ISM=1.0000)", FastPathIpbAdaptMode: 2, ISMOverride: 1.0000},
		{Name: "Pre-Arm3a SubQ+CleanB (1.088)", BaseKtr: 0.073, FiaspKtr: 0.16, Kn: 0.01, MonomerFraction: 0.30},
		{Name: "Pre-Arm3a SubQ+CleanB (1.000)", BaseKtr: 0.073, FiaspKtr: 0.16, Kn: 0.01, MonomerFraction: 0.30, ISMOverride: 1.0000},
		{Name: "Full Pre-Arm3a (93c4c02~1)", BaseKtr: 0.073, FiaspKtr: 0.16, Kn: 0.01, MonomerFraction: 0.30, FFAClearanceTau: 120.0, FastPathIpbAdaptMode: 1, EnableLegacySiteAge: true, EnableLegacyRup: true, ISMOverride: 1.0000},
		{Name: "Full Arm3a (93c4c02, 1.088)", BaseKtr: 0.073, FiaspKtr: 0.03432, Kn: 0.01, MonomerFraction: 0.30, FFAClearanceTau: 180.0, EnableLegacySiteAge: true, EnableLegacyRup: true},
	}

	cgmRes := make([]auditRunResult, len(cfgs))
	recRes := make([]auditRunResult, len(cfgs))
	clamps := make([][2]float64, len(cfgs))

	workers := runtime.NumCPU()
	if workers > 6 {
		workers = 6
	}
	jobs := make(chan int, len(cfgs))
	for i := range cfgs {
		jobs <- i
	}
	close(jobs)

	var wg sync.WaitGroup
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for idx := range jobs {
				cfg := cfgs[idx]
				rowParams := make([]float64, len(baseParams))
				copy(rowParams, baseParams)
				if cfg.ISMOverride > 0 {
					rowParams[0] = cfg.ISMOverride
				}
				cgmRes[idx] = runAuditConfigOnDataset(cgmDS, rowParams, cfg, 30.0, cleanCorrs, false)
				recRes[idx] = runAuditConfigOnDataset(recentDS, rowParams, cfg, 0.0, nil, true)
				tI, tU := measureAuditClamp5U(recentDS.WeightKg, basalUHr, rowParams, cfg)
				clamps[idx] = [2]float64{tI, tU}
			}
		}()
	}
	wg.Wait()

	fmt.Printf("\n=== ARM 3A PROOF BENCHMARK: STRATIFIED COMPARISON ===\n")
	fmt.Printf("%-29s | %-11s | %-10s | %-7s | %-7s | %-14s | %-14s | %-10s | %-12s | %-12s | %7s\n",
		"Config", "Clamp tI/tU", "CGM Pool R", "CGM180R", "CGMSign",
		"Rec HighDynR(S)", "Rec Norm R(S)", "EnKF>8U S",
		"Dec8@11:32", "Dec8@12:28", "IOB@1228")
	for i := range cfgs {
		cPooled := combineHorizonStats(cgmRes[i].PooledHorizon)
		cR, _, cS := cPooled.metrics()
		c180, _, _ := cgmRes[i].PooledHorizon[3].metrics()
		hdR, _, hdS := combineHorizonStats(recRes[i].HighDynHorizon).metrics()
		noR, _, noS := combineHorizonStats(recRes[i].BaselineHorizon).metrics()
		_, _, lgS := recRes[i].EnKFLargeAll.metrics()

		r := recRes[i]
		fmt.Printf("%-29s | %4.1f /%4.1fm | %10.2f | %7.1f | %+7.2f | %5.2f (%+6.2f) | %5.2f (%+6.2f) | %+9.1f | %5.1f(%+5.1f) | %5.1f(%+5.1f) | %6.2fU\n",
			cfgs[i].Name,
			clamps[i][0], clamps[i][1],
			cR, c180, cS,
			hdR, hdS,
			noR, noS,
			lgS,
			r.Dec8EnKF1132, 164.0-r.Dec8EnKF1132,
			r.Dec8EnKF1228, 149.0-r.Dec8EnKF1228,
			r.Dec8Post1228IOB)
	}

	fmt.Println("\n-- CGM Horizon RMSE Breakdown (May 16–Jun 17, 5-min traces) --")
	fmt.Printf("%-29s | %6s | %6s | %6s | %6s | %7s\n", "Config", "30m R", "60m R", "120m R", "180m R", "PooledR")
	for i := range cfgs {
		r30, _, _ := cgmRes[i].PooledHorizon[0].metrics()
		r60, _, _ := cgmRes[i].PooledHorizon[1].metrics()
		r120, _, _ := cgmRes[i].PooledHorizon[2].metrics()
		r180, _, _ := cgmRes[i].PooledHorizon[3].metrics()
		rp, _, _ := combineHorizonStats(cgmRes[i].PooledHorizon).metrics()
		fmt.Printf("%-29s | %6.2f | %6.2f | %6.2f | %6.2f | %7.2f\n",
			cfgs[i].Name, r30, r60, r120, r180, rp)
	}

	fmt.Printf("\n=== ARM 3A PROOF: 14-BOLUS EMPIRICAL ACTION CURVE (Mean Drop mg/dL per 1U) ===\n")
	var empMean [7]float64
	var empCnt [7]int
	for _, cc := range cleanCorrs {
		for k := 0; k < 7; k++ {
			if cc.HasAtMin[k] {
				empMean[k] += cc.DropAtMin[k]
				empCnt[k]++
			}
		}
	}
	for k := 0; k < 7; k++ {
		if empCnt[k] > 0 {
			empMean[k] /= float64(empCnt[k])
		}
	}
	avgCorrForResult := func(res auditRunResult) [7]float64 {
		var sum [7]float64
		var cnt [7]int
		for _, cc := range cleanCorrs {
			drops, ok := res.CorrCurveDropsPerU[cc.BolusTS.Unix()]
			if !ok {
				continue
			}
			for k := 0; k < 7; k++ {
				if cc.HasAtMin[k] {
					sum[k] += drops[k]
					cnt[k]++
				}
			}
		}
		var avg [7]float64
		for k := 0; k < 7; k++ {
			if cnt[k] > 0 {
				avg[k] = sum[k] / float64(cnt[k])
			}
		}
		return avg
	}

	fmt.Printf("%-29s | %7s | %7s | %7s | %7s | %7s | %7s\n",
		"Series", "30m/U", "60m/U", "90m/U", "120m/U", "180m/U", "240m/U")
	printCurveRow := func(label string, vals [7]float64) {
		fmt.Printf("%-29s | %+7.1f | %+7.1f | %+7.1f | %+7.1f | %+7.1f | %+7.1f\n",
			label, vals[0], vals[1], vals[2], vals[3], vals[5], vals[6])
	}
	printCurveRow("ACTUAL CGM (n=14)", empMean)
	for i := range cfgs {
		printCurveRow(cfgs[i].Name, avgCorrForResult(cgmRes[i]))
	}
}
