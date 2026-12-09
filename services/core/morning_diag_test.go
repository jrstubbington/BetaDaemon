package main

import (
	"database/sql"
	"fmt"
	"math"
	"os"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"betadaemon/core/filter"
	"betadaemon/core/foodlib"
	"betadaemon/core/mpc"
	"betadaemon/core/optimizer"

	_ "github.com/mattn/go-sqlite3"
)

func TestLocalMorningDiagnostic(t *testing.T) {
	dbPath := os.Getenv("BETADAEMON_DIAG_DB")
	if dbPath == "" {
		t.Skip("set BETADAEMON_DIAG_DB=/path/to/dev.db to run local read-only 7-day morning diagnostic")
	}

	dsn := fmt.Sprintf("file:%s?mode=ro&_query_only=1", dbPath)
	conn, err := sql.Open("sqlite3", dsn)
	if err != nil {
		t.Fatalf("open read-only diagnostic DB %s: %v", dbPath, err)
	}
	defer conn.Close()

	loc, err := time.LoadLocation("America/Chicago")
	if err != nil {
		t.Fatalf("LoadLocation(America/Chicago): %v", err)
	}

	// Determine snapshot end timestamp from latest observation.
	var maxBSStr sql.NullString
	if err := conn.QueryRow(`SELECT MAX(timestamp) FROM bg_readings`).Scan(&maxBSStr); err != nil || !maxBSStr.Valid {
		t.Fatalf("read max bg timestamp: %v", err)
	}
	maxBGTS, err := parseFlexibleTimestamp(maxBSStr.String)
	if err != nil {
		t.Fatalf("parse max bg timestamp %q: %v", maxBSStr.String, err)
	}
	diagNow := maxBGTS.UTC().Add(5 * time.Minute)

	// 1. Print resolved wake timestamps for each of the last 7 local calendar days.
	sessions := QuerySleepSessionsForReplay(conn, diagNow.AddDate(0, 0, -7), diagNow)
	fmt.Println("\n=== 7-Day Resolved Daily Wake Times (America/Chicago) ===")
	diagDayLocal := diagNow.In(loc)
	for d := 6; d >= 0; d-- {
		dayDate := time.Date(diagDayLocal.Year(), diagDayLocal.Month(), diagDayLocal.Day(), 13, 55, 0, 0, loc).AddDate(0, 0, -d)
		if dayDate.After(diagNow) {
			dayDate = diagNow
		}
		wake := ResolveDailyWakeTimeFromSessions(sessions, dayDate, loc)
		if wake == nil {
			fmt.Printf("  %s (eval %s): No wake data\n", dayDate.Format("2006-01-02"), dayDate.Format("15:04 MST"))
		} else {
			fmt.Printf("  %s (eval %s): %s (UTC %s)\n",
				dayDate.Format("2006-01-02"), dayDate.Format("15:04 MST"),
				wake.In(loc).Format("15:04:05 MST"), wake.UTC().Format("15:04:05Z"))
		}
	}

	// 2. Compare 7-day EnKF residuals across all three configs.
	type diagConfig struct {
		label string
		cfg   EnKFReplayForcingConfig
	}
	configs := []diagConfig{
		{
			label: "1. Baseline (A_dawn=0, A_fotf=0, caff=0)",
			cfg:   EnKFReplayForcingConfig{UseCustomForcing: true, ADawn: 0, AFotf: 0, DisableFOTF: true, DisableCaffeine: true},
		},
		{
			label: "2. Dawn + Fixed FOTF only (0.20/0.40, caff=0)",
			cfg:   EnKFReplayForcingConfig{UseCustomForcing: true, ADawn: 0.20, AFotf: 0.40, DisableFOTF: false, DisableCaffeine: true},
		},
		{
			label: "3. Validated Defaults + Caffeine (0.20/0.40/0.30)",
			cfg:   EnKFReplayForcingConfig{UseCustomForcing: true, ADawn: 0.20, AFotf: 0.40, AFotfIR: 0.0, UseCustomSympGain: true, SympGain: 0.30, DisableFOTF: false, DisableCaffeine: false, BackfillCaffeine: true},
		},
	}

	type metricRow struct {
		label      string
		morningN   int
		mMean      string
		mRMSE      string
		mMAE       string
		allMean    string
		allRMSE    string
		pred1200   float64
		pred1220   float64
		actual1220 float64
	}
	var rows []metricRow

	fmtVal := func(p *float64) string {
		if p == nil {
			return "N/A"
		}
		return fmt.Sprintf("%+.1f", *p)
	}
	fmtPos := func(p *float64) string {
		if p == nil {
			return "N/A"
		}
		return fmt.Sprintf("%.1f", *p)
	}

	for _, dc := range configs {
		resp, _, err := computeEnKFResidualsWithForcing(conn, 7, diagNow, loc, dc.cfg)
		if err != nil {
			t.Fatalf("computeEnKFResidualsWithForcing(%s): %v", dc.label, err)
		}
		morning := resp.ByTimeOfDay[1]
		pred1200, pred1220, actual1220 := simulateTodayMorningTrajectory(t, conn, loc, dc.cfg)
		rows = append(rows, metricRow{
			label:      dc.label,
			morningN:   morning.SampleCount,
			mMean:      fmtVal(morning.MeanResidualMgDl),
			mRMSE:      fmtPos(morning.RMSEMgDl),
			mMAE:       fmtPos(morning.MAEMgDl),
			allMean:    fmtVal(resp.Overall.MeanResidualMgDl),
			allRMSE:    fmtPos(resp.Overall.RMSEMgDl),
			pred1200:   pred1200,
			pred1220:   pred1220,
			actual1220: actual1220,
		})
	}

	fmt.Println("\n=== 7-Day Morning (06:00-12:00 America/Chicago) EnKF Residuals & Today's 09:37 -> 12:00/12:20 Trajectory ===")
	fmt.Printf("%-46s | %4s | %8s | %6s | %6s | %8s | %7s | %9s | %12s\n",
		"Configuration", "MornN", "MornMean", "MornRMSE", "MornMAE", "AllMean", "AllRMSE", "Pred@12:00", "Pred@12:20")
	for _, r := range rows {
		fmt.Printf("%-46s | %4d | %8s | %6s | %6s | %8s | %7s | %9.1f | %6.1f (act %.0f)\n",
			r.label, r.morningN, r.mMean, r.mRMSE, r.mMAE, r.allMean, r.allRMSE, r.pred1200, r.pred1220, r.actual1220)
	}
}

// simulateTodayMorningTrajectory replays EnKF cleanly up to 2026-12-09 09:40 CST
// (right after the 89 mg/dL fingerstick), then rolls open-loop forward through
// 12:25 CST injecting the 10:02 Adderall XR + 10:03 Coffee + active Dawn/FOTF.
func simulateTodayMorningTrajectory(t *testing.T, conn *sql.DB, loc *time.Location, cfg EnKFReplayForcingConfig) (pred1200 float64, pred1220 float64, actual1220 float64) {
	t.Helper()
	// Warm up EnKF on trailing 48h up to 09:40 CST (15:40 UTC), right after the 09:37:12 fingerstick.
	anchorTS := time.Date(2026, 12, 9, 9, 40, 0, 0, loc).UTC()
	rollEndTS := time.Date(2026, 12, 9, 12, 25, 0, 0, loc).UTC()
	startTS := anchorTS.Add(-48 * time.Hour)

	startStr := startTS.Format("2006-01-02 15:04:05")
	anchorStr := anchorTS.Format("2006-01-02 15:04:05")
	rollEndStr := rollEndTS.Format("2006-01-02 15:04:05")

	// Read actual post-morning fingerstick around 12:20 CST.
	var actVal sql.NullFloat64
	_ = conn.QueryRow(`SELECT value_mgdl FROM bg_readings WHERE timestamp >= '2026-12-09 18:00' AND timestamp <= '2026-12-09 18:40' ORDER BY timestamp DESC LIMIT 1`).Scan(&actVal)
	if actVal.Valid {
		actual1220 = actVal.Float64
	}

	bgs := queryReportBGs(conn, startStr, anchorStr, loc)
	if len(bgs) == 0 {
		return 0, 0, actual1220
	}

	linkedMealCaff := make(map[int64]float64)
	if cfg.BackfillCaffeine && connTableHasColumn(conn, "meal_food_links", "food_id") && connTableHasColumn(conn, "foods", "caffeine_mg") {
		if lRows, lErr := conn.Query(`SELECT l.meal_id, l.servings, COALESCE(f.caffeine_mg, 0), f.name
			FROM meal_food_links l JOIN foods f ON f.id = l.food_id`); lErr == nil {
			for lRows.Next() {
				var mealID int64
				var servings, fCaff float64
				var fName string
				if lRows.Scan(&mealID, &servings, &fCaff, &fName) == nil && servings > 0 {
					c := fCaff
					if c <= 0 {
						c = foodlib.InferDefaultCaffeineMg(fName)
					}
					if c > 0 {
						linkedMealCaff[mealID] += c * servings
					}
				}
			}
			lRows.Close()
		}
	}

	type mealRow struct {
		id                                  int64
		ts                                  time.Time
		name                                string
		carbs, fat, protein, su, fi, gi, cf float64
	}
	hasCaffCol := connTableHasColumn(conn, "meals", "caffeine_mg")
	caffSel := "0.0"
	if hasCaffCol {
		caffSel = "COALESCE(caffeine_mg,0)"
	}
	var allMeals []mealRow
	if rows, err := conn.Query(`SELECT id, timestamp, COALESCE(name,''), carbs_g, fat_g, protein_g, COALESCE(sugar_g,0), COALESCE(fiber_g,0), COALESCE(glycemic_index,0), `+caffSel+`
		FROM meals WHERE datetime(timestamp) >= datetime(?) AND datetime(timestamp) < datetime(?) ORDER BY datetime(timestamp) ASC`,
		startTS.Add(-18*time.Hour).Format("2006-01-02 15:04:05"), rollEndStr); err == nil {
		for rows.Next() {
			var tsStr string
			var rm mealRow
			if rows.Scan(&rm.id, &tsStr, &rm.name, &rm.carbs, &rm.fat, &rm.protein, &rm.su, &rm.fi, &rm.gi, &rm.cf) == nil {
				if ts, pErr := parseFlexibleTimestamp(tsStr); pErr == nil {
					rm.ts = ts.UTC()
					if cfg.DisableCaffeine {
						rm.cf = 0
					} else if cfg.BackfillCaffeine && rm.cf <= 0 {
						if lc := linkedMealCaff[rm.id]; lc > 0 {
							rm.cf = lc
						} else {
							rm.cf = foodlib.InferDefaultCaffeineMg(rm.name)
						}
					}
					allMeals = append(allMeals, rm)
				}
			}
		}
		rows.Close()
	}

	basals := queryReportBasals(conn, rollEndStr)
	oldestPos := 1.0
	for _, br := range basals {
		if br.rate > 0 {
			oldestPos = br.rate
			break
		}
	}
	basalAt := func(ts time.Time) float64 {
		chosen := oldestPos
		for _, br := range basals {
			if !br.ts.After(ts) {
				chosen = br.rate
			}
		}
		return chosen
	}

	boluses := queryReportBoluses(conn, startTS.Add(-4*time.Hour).Format("2006-01-02 15:04:05"), rollEndStr, loc)
	siteChanges := queryReportSiteChanges(conn, rollEndStr, loc)
	siteTimes := make([]time.Time, 0, len(siteChanges))
	for _, sc := range siteChanges {
		siteTimes = append(siteTimes, sc.ts.UTC())
	}
	sensorTimes := querySensorChangeTimesFromConn(conn, rollEndTS)
	medDoses, _ := fetchMedicationDosesFromConn(conn, startTS.Add(-48*time.Hour), rollEndTS)
	sleepSessions := QuerySleepSessionsForReplay(conn, startTS, rollEndTS)

	simStart := bgs[0].ts.UTC().Truncate(5 * time.Minute)
	totalSteps := int(math.Ceil(rollEndTS.Sub(simStart).Minutes() / 5.0))
	steps := make([]mpc.TimeStep, totalSteps)
	lastMeal := fetchLastMealBeforeFromConn(conn, simStart)
	var mPtr int
	for mPtr < len(allMeals) && allMeals[mPtr].ts.Before(simStart) {
		if allMeals[mPtr].carbs > 0 {
			lastMeal = allMeals[mPtr].ts
		}
		mPtr++
	}
	for i := 0; i < totalSteps; i++ {
		st := simStart.Add(time.Duration(i*5) * time.Minute)
		en := st.Add(5 * time.Minute)
		var sc, sf, sp, ssu, sfi, scf, giN float64
		for mPtr < len(allMeals) && allMeals[mPtr].ts.Before(en) {
			m := allMeals[mPtr]
			sc += m.carbs
			sf += m.fat
			sp += m.protein
			ssu += m.su
			sfi += m.fi
			scf += m.cf
			if m.carbs > 0 && m.gi > 0 {
				giN += m.carbs * m.gi
			}
			if m.carbs > 0 {
				lastMeal = m.ts
			}
			mPtr++
		}
		gi := 0.0
		if sc > 0 {
			gi = giN / sc
		}
		tsm := math.Max(0, st.Sub(lastMeal).Minutes())
		tsStep := mpc.TimeStep{
			Timestamp:     st.Format(time.RFC3339),
			CarbsG:        sc,
			FatG:          sf,
			ProteinG:      sp,
			SugarsG:       ssu,
			FiberG:        sfi,
			CaffeineMg:    scf,
			GlycemicIndex: gi,
			BasalRateUHr:  basalAt(en),
			TimeSinceMeal: tsm,
		}
		if !cfg.DisableFOTF {
			if wakeTS := ResolveDailyWakeTimeFromSessions(sleepSessions, st, loc); wakeTS != nil {
				tsStep.HasWakeTime = true
				tsStep.MinutesSinceWake = st.Sub(*wakeTS).Minutes()
			}
		}
		steps[i] = tsStep
	}
	for _, b := range boluses {
		if b.durationMin > 0 || b.ts.Before(simStart) || !b.ts.Before(rollEndTS) {
			continue
		}
		idx := int(b.ts.Sub(simStart).Minutes() / 5.0)
		if idx >= 0 && idx < totalSteps {
			steps[idx].ActiveInsulin += b.units
		}
	}
	steps = spreadMealMacros(DeduplicateBolusesInHistory(steps))
	applyExtendedBolusesToHistoryUntil(conn, simStart, steps, rollEndTS)

	weight := 81.87
	if w, _, err := queryPatientProfileWeight(conn); err == nil && w > 30.0 && w < 250.0 {
		weight = w
	}
	champParams := fetchChampionParamsFromConn(conn)
	firstSrc := normalizeBacktestBGSource(bgs[0].source, "cgm")
	enkf := filter.NewEnKF(weight, steps[0].BasalRateUHr, steps[0].TimeSinceMeal, bgs[0].value, champParams, firstSrc == "cgm")
	if cfg.UseCustomForcing {
		for _, sm := range enkf.Models {
			sm.SetDawnAndFOTF(cfg.ADawn, cfg.AFotf)
			sm.SetFOTFPeripheralIR(cfg.AFotfIR)
		}
	}
	if cfg.UseCustomSympGain {
		for _, sm := range enkf.Models {
			sm.SetSympGain(cfg.SympGain)
		}
	}
	optMeds := make([]optimizer.MedicationDose, 0, len(medDoses))
	for _, md := range medDoses {
		optMeds = append(optMeds, optimizer.MedicationDose{ID: md.ID, Timestamp: md.Timestamp, Medication: md.Medication, DoseMg: md.DoseMg})
	}
	for _, sm := range enkf.Models {
		if len(optMeds) > 0 {
			optimizer.PreseedStimulantPKState(sm, simStart, optMeds)
		}
	}
	medIdx := 0
	for medIdx < len(optMeds) {
		if dt, err := parseFlexibleTimestamp(optMeds[medIdx].Timestamp); err != nil || dt.Before(simStart) {
			medIdx++
			continue
		}
		break
	}
	bgPtr := 0
	t1200 := time.Date(2026, 12, 9, 12, 0, 0, 0, loc).UTC()
	t1220 := time.Date(2026, 12, 9, 12, 20, 0, 0, loc).UTC()

	for i := 0; i < totalSteps; i++ {
		st := simStart.Add(time.Duration(i*5) * time.Minute)
		en := st.Add(5 * time.Minute)
		enkf.SetAges(ageHoursAt(siteTimes, st, 168.0), ageHoursAt(sensorTimes, st, 360.0))
		for medIdx < len(optMeds) {
			dt, err := parseFlexibleTimestamp(optMeds[medIdx].Timestamp)
			if err != nil || dt.Before(st) {
				medIdx++
				continue
			}
			if dt.Before(en) {
				enkf.AddStimulantDose(optMeds[medIdx].DoseMg, optMeds[medIdx].Medication == "adderall_xr")
				medIdx++
			} else {
				break
			}
		}
		enkf.PredictStep(steps[i], st.In(loc), 0)
		// Assimilate observations ONLY before anchorTS (09:40 CST); after anchorTS run open-loop.
		for bgPtr < len(bgs) && bgs[bgPtr].ts.Before(en) {
			obs := bgs[bgPtr]
			bgPtr++
			if !obs.ts.After(anchorTS) {
				src := normalizeBacktestBGSource(obs.source, "cgm")
				enkf.AssimilateObservationWithContext(obs.value, src, filter.ObservationContext{ObsTime: obs.ts.UTC()})
			}
		}
		meanBG, _, _, _, _ := enkf.Summary("fingerstick")
		if st.Equal(t1200) {
			pred1200 = meanBG
		}
		if st.Equal(t1220) {
			pred1220 = meanBG
		}
	}
	return pred1200, pred1220, actual1220
}

// simulateMorningWindowOpenLoop warms EnKF over the preceding 48h up through anchorTS,
// assimilates readings up to anchorTS, and rolls open-loop forward to evalTS.
func simulateMorningWindowOpenLoop(t *testing.T, conn *sql.DB, loc *time.Location, anchorTS, evalTS time.Time, cfg EnKFReplayForcingConfig) float64 {
	t.Helper()
	if !evalTS.After(anchorTS) {
		return 0
	}
	rollEndTS := evalTS.UTC().Truncate(5 * time.Minute).Add(5 * time.Minute)
	startTS := anchorTS.Add(-48 * time.Hour)
	startStr := startTS.Format("2006-01-02 15:04:05")
	anchorStr := anchorTS.Format("2006-01-02 15:04:05")
	rollEndStr := rollEndTS.Format("2006-01-02 15:04:05")

	bgs := queryReportBGs(conn, startStr, anchorStr, loc)
	if len(bgs) == 0 {
		return 0
	}

	linkedMealCaff := make(map[int64]float64)
	if cfg.BackfillCaffeine && connTableHasColumn(conn, "meal_food_links", "food_id") && connTableHasColumn(conn, "foods", "caffeine_mg") {
		if lRows, lErr := conn.Query(`SELECT l.meal_id, l.servings, COALESCE(f.caffeine_mg, 0), f.name
			FROM meal_food_links l JOIN foods f ON f.id = l.food_id`); lErr == nil {
			for lRows.Next() {
				var mealID int64
				var servings, fCaff float64
				var fName string
				if lRows.Scan(&mealID, &servings, &fCaff, &fName) == nil && servings > 0 {
					c := fCaff
					if c <= 0 {
						c = foodlib.InferDefaultCaffeineMg(fName)
					}
					if c > 0 {
						linkedMealCaff[mealID] += c * servings
					}
				}
			}
			lRows.Close()
		}
	}

	type mealRow struct {
		id                                  int64
		ts                                  time.Time
		name                                string
		carbs, fat, protein, su, fi, gi, cf float64
	}
	hasCaffCol := connTableHasColumn(conn, "meals", "caffeine_mg")
	caffSel := "0.0"
	if hasCaffCol {
		caffSel = "COALESCE(caffeine_mg,0)"
	}
	var allMeals []mealRow
	if rows, err := conn.Query(`SELECT id, timestamp, COALESCE(name,''), carbs_g, fat_g, protein_g, COALESCE(sugar_g,0), COALESCE(fiber_g,0), COALESCE(glycemic_index,0), `+caffSel+`
		FROM meals WHERE datetime(timestamp) >= datetime(?) AND datetime(timestamp) < datetime(?) ORDER BY datetime(timestamp) ASC`,
		startTS.Add(-18*time.Hour).Format("2006-01-02 15:04:05"), rollEndStr); err == nil {
		for rows.Next() {
			var tsStr string
			var rm mealRow
			if rows.Scan(&rm.id, &tsStr, &rm.name, &rm.carbs, &rm.fat, &rm.protein, &rm.su, &rm.fi, &rm.gi, &rm.cf) == nil {
				if ts, pErr := parseFlexibleTimestamp(tsStr); pErr == nil {
					rm.ts = ts.UTC()
					if cfg.DisableCaffeine {
						rm.cf = 0
					} else if cfg.BackfillCaffeine && rm.cf <= 0 {
						if lc := linkedMealCaff[rm.id]; lc > 0 {
							rm.cf = lc
						} else {
							rm.cf = foodlib.InferDefaultCaffeineMg(rm.name)
						}
					}
					allMeals = append(allMeals, rm)
				}
			}
		}
		rows.Close()
	}

	basals := queryReportBasals(conn, rollEndStr)
	oldestPos := 1.0
	for _, br := range basals {
		if br.rate > 0 {
			oldestPos = br.rate
			break
		}
	}
	basalAt := func(ts time.Time) float64 {
		chosen := oldestPos
		for _, br := range basals {
			if !br.ts.After(ts) {
				chosen = br.rate
			}
		}
		return chosen
	}

	boluses := queryReportBoluses(conn, startTS.Add(-4*time.Hour).Format("2006-01-02 15:04:05"), rollEndStr, loc)
	siteChanges := queryReportSiteChanges(conn, rollEndStr, loc)
	siteTimes := make([]time.Time, 0, len(siteChanges))
	for _, sc := range siteChanges {
		siteTimes = append(siteTimes, sc.ts.UTC())
	}
	sensorTimes := querySensorChangeTimesFromConn(conn, rollEndTS)
	medDoses, _ := fetchMedicationDosesFromConn(conn, startTS.Add(-48*time.Hour), rollEndTS)
	sleepSessions := QuerySleepSessionsForReplay(conn, startTS, rollEndTS)

	simStart := bgs[0].ts.UTC().Truncate(5 * time.Minute)
	totalSteps := int(math.Ceil(rollEndTS.Sub(simStart).Minutes() / 5.0))
	steps := make([]mpc.TimeStep, totalSteps)
	lastMeal := fetchLastMealBeforeFromConn(conn, simStart)
	var mPtr int
	for mPtr < len(allMeals) && allMeals[mPtr].ts.Before(simStart) {
		if allMeals[mPtr].carbs > 0 {
			lastMeal = allMeals[mPtr].ts
		}
		mPtr++
	}
	for i := 0; i < totalSteps; i++ {
		st := simStart.Add(time.Duration(i*5) * time.Minute)
		en := st.Add(5 * time.Minute)
		var sc, sf, sp, ssu, sfi, scf, giN float64
		for mPtr < len(allMeals) && allMeals[mPtr].ts.Before(en) {
			m := allMeals[mPtr]
			sc += m.carbs
			sf += m.fat
			sp += m.protein
			ssu += m.su
			sfi += m.fi
			scf += m.cf
			if m.carbs > 0 && m.gi > 0 {
				giN += m.carbs * m.gi
			}
			if m.carbs > 0 {
				lastMeal = m.ts
			}
			mPtr++
		}
		gi := 0.0
		if sc > 0 {
			gi = giN / sc
		}
		tsm := math.Max(0, st.Sub(lastMeal).Minutes())
		tsStep := mpc.TimeStep{
			Timestamp:     st.Format(time.RFC3339),
			CarbsG:        sc,
			FatG:          sf,
			ProteinG:      sp,
			SugarsG:       ssu,
			FiberG:        sfi,
			CaffeineMg:    scf,
			GlycemicIndex: gi,
			BasalRateUHr:  basalAt(en),
			TimeSinceMeal: tsm,
		}
		if !cfg.DisableFOTF {
			if wakeTS := ResolveDailyWakeTimeFromSessions(sleepSessions, st, loc); wakeTS != nil {
				tsStep.HasWakeTime = true
				tsStep.MinutesSinceWake = st.Sub(*wakeTS).Minutes()
			}
		}
		steps[i] = tsStep
	}
	for _, b := range boluses {
		if b.durationMin > 0 || b.ts.Before(simStart) || !b.ts.Before(rollEndTS) {
			continue
		}
		idx := int(b.ts.Sub(simStart).Minutes() / 5.0)
		if idx >= 0 && idx < totalSteps {
			steps[idx].ActiveInsulin += b.units
		}
	}
	steps = spreadMealMacros(DeduplicateBolusesInHistory(steps))
	applyExtendedBolusesToHistoryUntil(conn, simStart, steps, rollEndTS)

	weight := 81.87
	if w, _, err := queryPatientProfileWeight(conn); err == nil && w > 30.0 && w < 250.0 {
		weight = w
	}
	champParams := fetchChampionParamsFromConn(conn)
	firstSrc := normalizeBacktestBGSource(bgs[0].source, "cgm")
	enkf := filter.NewEnKF(weight, steps[0].BasalRateUHr, steps[0].TimeSinceMeal, bgs[0].value, champParams, firstSrc == "cgm")
	if cfg.UseCustomForcing {
		for _, sm := range enkf.Models {
			sm.SetDawnAndFOTF(cfg.ADawn, cfg.AFotf)
			sm.SetFOTFPeripheralIR(cfg.AFotfIR)
		}
	}
	if cfg.UseCustomSympGain {
		for _, sm := range enkf.Models {
			sm.SetSympGain(cfg.SympGain)
		}
	}
	if !cfg.DisableCaffeine {
		for _, rm := range allMeals {
			if rm.cf <= 0 || !rm.ts.Before(simStart) {
				continue
			}
			elapsed := simStart.Sub(rm.ts).Minutes()
			if elapsed >= 0 && elapsed <= 1080.0 {
				enkf.AddCaffeineDoseAtOffset(elapsed, rm.cf)
			}
		}
	}
	optMeds := make([]optimizer.MedicationDose, 0, len(medDoses))
	for _, md := range medDoses {
		optMeds = append(optMeds, optimizer.MedicationDose{ID: md.ID, Timestamp: md.Timestamp, Medication: md.Medication, DoseMg: md.DoseMg})
	}
	for _, sm := range enkf.Models {
		if len(optMeds) > 0 {
			optimizer.PreseedStimulantPKState(sm, simStart, optMeds)
		}
	}
	medIdx := 0
	for medIdx < len(optMeds) {
		if dt, err := parseFlexibleTimestamp(optMeds[medIdx].Timestamp); err != nil || dt.Before(simStart) {
			medIdx++
			continue
		}
		break
	}
	bgPtr := 0
	targetBucket := evalTS.UTC().Truncate(5 * time.Minute)
	var pred float64
	for i := 0; i < totalSteps; i++ {
		st := simStart.Add(time.Duration(i*5) * time.Minute)
		en := st.Add(5 * time.Minute)
		enkf.SetAges(ageHoursAt(siteTimes, st, 168.0), ageHoursAt(sensorTimes, st, 360.0))
		for medIdx < len(optMeds) {
			dt, err := parseFlexibleTimestamp(optMeds[medIdx].Timestamp)
			if err != nil || dt.Before(st) {
				medIdx++
				continue
			}
			if dt.Before(en) {
				enkf.AddStimulantDose(optMeds[medIdx].DoseMg, optMeds[medIdx].Medication == "adderall_xr")
				medIdx++
			} else {
				break
			}
		}
		enkf.PredictStep(steps[i], st.In(loc), 0)
		for bgPtr < len(bgs) && bgs[bgPtr].ts.Before(en) {
			obs := bgs[bgPtr]
			bgPtr++
			if !obs.ts.After(anchorTS) {
				src := normalizeBacktestBGSource(obs.source, "cgm")
				enkf.AssimilateObservationWithContext(obs.value, src, filter.ObservationContext{ObsTime: obs.ts.UTC()})
			}
		}
		if st.Equal(targetBucket) {
			meanBG, _, _, _, _ := enkf.Summary("fingerstick")
			pred = meanBG
		}
	}
	return pred
}

func TestLocalMorningAttributionAndSweep(t *testing.T) {
	dbPath := os.Getenv("BETADAEMON_DIAG_DB")
	if dbPath == "" {
		t.Skip("set BETADAEMON_DIAG_DB=/path/to/dev.db to run local read-only attribution & sweep")
	}

	dsn := fmt.Sprintf("file:%s?mode=ro&_query_only=1", dbPath)
	conn, err := sql.Open("sqlite3", dsn)
	if err != nil {
		t.Fatalf("open read-only DB: %v", err)
	}
	defer conn.Close()
	conn.SetMaxOpenConns(8)

	loc, err := time.LoadLocation("America/Chicago")
	if err != nil {
		t.Fatalf("LoadLocation: %v", err)
	}

	var maxBSStr sql.NullString
	if err := conn.QueryRow(`SELECT MAX(timestamp) FROM bg_readings`).Scan(&maxBSStr); err != nil || !maxBSStr.Valid {
		t.Fatalf("max bg timestamp: %v", err)
	}
	maxBGTS, err := parseFlexibleTimestamp(maxBSStr.String)
	if err != nil {
		t.Fatalf("parse max bg: %v", err)
	}
	diagNow := maxBGTS.UTC().Add(5 * time.Minute)

	// Load food caffeine lookup for attribution display.
	foodCaff := make(map[int64]float64)
	if fRows, err := conn.Query(`SELECT id, COALESCE(caffeine_mg, 0), name FROM foods`); err == nil {
		for fRows.Next() {
			var id int64
			var cf float64
			var name string
			if fRows.Scan(&id, &cf, &name) == nil {
				if cf <= 0 {
					cf = foodlib.InferDefaultCaffeineMg(name)
				}
				foodCaff[id] = cf
			}
		}
		fRows.Close()
	}
	mealLinkCaff := make(map[int64]float64)
	if lRows, err := conn.Query(`SELECT meal_id, food_id, COALESCE(servings, 1.0) FROM meal_food_links`); err == nil {
		for lRows.Next() {
			var mid, fid int64
			var serv float64
			if lRows.Scan(&mid, &fid, &serv) == nil && serv > 0 {
				mealLinkCaff[mid] += foodCaff[fid] * serv
			}
		}
		lRows.Close()
	}

	sessions := QuerySleepSessionsForReplay(conn, diagNow.AddDate(0, 0, -9), diagNow)
	medDoses, _ := fetchMedicationDosesFromConn(conn, diagNow.AddDate(0, 0, -9), diagNow)
	type dayMedInfo struct {
		ts    time.Time
		label string
	}
	medByDay := make(map[string]dayMedInfo)
	var allMeds []dayMedInfo
	for _, md := range medDoses {
		if ts, pErr := parseFlexibleTimestamp(md.Timestamp); pErr == nil {
			dayStr := ts.In(loc).Format("2006-01-02")
			lbl := fmt.Sprintf("%.0fmg@%s", md.DoseMg, ts.In(loc).Format("15:04"))
			medByDay[dayStr] = dayMedInfo{ts: ts.UTC(), label: lbl}
			allMeds = append(allMeds, dayMedInfo{ts: ts.UTC(), label: lbl})
		}
	}

	// Part A: Per-Day Morning Breakdown (2026-12-03 .. 2026-12-09, 06:00-12:30 CST)
	baselineCfg := EnKFReplayForcingConfig{UseCustomForcing: true, ADawn: 0, AFotf: 0, AFotfIR: 0, DisableFOTF: true, DisableCaffeine: true}
	fmt.Println("\n=== PART A: Per-Day Morning Breakdown (2026-12-03 .. 2026-12-09, 06:00-12:30 CST) ===")
	fmt.Printf("%-10s | %-8s | %-18s | %-18s | %-6s | %-13s | %-18s | %-15s | %s\n",
		"Date", "Wake", "Earliest BG", "Late BG", "Delta", "Adderall XR", "Caffeine (mg)", "BaseOL Pred/Act", "Morning Boluses")
	for d := 6; d >= 0; d-- {
		dayLocal := time.Date(2026, 12, 9, 0, 0, 0, 0, loc).AddDate(0, 0, -d)
		dayStr := dayLocal.Format("2006-01-02")
		winStart := dayLocal.Add(6 * time.Hour).UTC()
		winEnd := dayLocal.Add(12*time.Hour + 30*time.Minute).UTC()

		wakeEval := dayLocal.Add(13*time.Hour + 55*time.Minute).UTC()
		if wakeEval.After(diagNow) {
			wakeEval = diagNow
		}
		wakeTS := ResolveDailyWakeTimeFromSessions(sessions, wakeEval, loc)
		wakeStr := "No wake"
		if wakeTS != nil {
			wakeStr = wakeTS.In(loc).Format("15:04")
		}

		bgs := queryReportBGs(conn, winStart.Format("2006-01-02 15:04:05"), winEnd.Add(time.Minute).Format("2006-01-02 15:04:05"), loc)
		earlyStr, lateStr, deltaStr, predActStr := "—", "—", "—", "—"
		if len(bgs) > 0 {
			early := bgs[0]
			late := bgs[len(bgs)-1]
			earlyStr = fmt.Sprintf("%.0f @ %s", early.value, early.ts.In(loc).Format("15:04"))
			lateStr = fmt.Sprintf("%.0f @ %s", late.value, late.ts.In(loc).Format("15:04"))
			deltaStr = fmt.Sprintf("%+.0f", late.value-early.value)
			if len(bgs) >= 2 && late.ts.Sub(early.ts) >= 20*time.Minute {
				predLate := simulateMorningWindowOpenLoop(t, conn, loc, early.ts.Add(2*time.Minute), late.ts, baselineCfg)
				predActStr = fmt.Sprintf("%.1f / %.0f", predLate, late.value)
			}
		}

		medStr := "None"
		if mi, ok := medByDay[dayStr]; ok {
			medStr = mi.label
		}

		var caffParts []string
		if mRows, mErr := conn.Query(`SELECT id, timestamp, COALESCE(name,''), COALESCE(caffeine_mg, 0)
			FROM meals WHERE datetime(timestamp) >= datetime(?) AND datetime(timestamp) <= datetime(?) ORDER BY datetime(timestamp) ASC`,
			winStart.Format("2006-01-02 15:04:05"), winEnd.Format("2006-01-02 15:04:05")); mErr == nil {
			for mRows.Next() {
				var mid int64
				var tsStr, name string
				var cmg float64
				if mRows.Scan(&mid, &tsStr, &name, &cmg) == nil {
					if cmg <= 0 {
						if lc := mealLinkCaff[mid]; lc > 0 {
							cmg = lc
						} else {
							cmg = foodlib.InferDefaultCaffeineMg(name)
						}
					}
					if cmg > 0 {
						if ts, pErr := parseFlexibleTimestamp(tsStr); pErr == nil {
							caffParts = append(caffParts, fmt.Sprintf("%.0fmg@%s", cmg, ts.In(loc).Format("15:04")))
						}
					}
				}
			}
			mRows.Close()
		}
		caffStr := "0mg"
		if len(caffParts) > 0 {
			caffStr = strings.Join(caffParts, ",")
		}

		bols := queryReportBoluses(conn, winStart.Format("2006-01-02 15:04:05"), winEnd.Format("2006-01-02 15:04:05"), loc)
		var bolParts []string
		for _, b := range bols {
			bolParts = append(bolParts, fmt.Sprintf("%.1fU@%s", b.units, b.ts.In(loc).Format("15:04")))
		}
		bolStr := "0U"
		if len(bolParts) > 0 {
			bolStr = strings.Join(bolParts, ",")
		}

		fmt.Printf("%-10s | %-8s | %-18s | %-18s | %-6s | %-13s | %-18s | %-15s | %s\n",
			dayStr, wakeStr, earlyStr, lateStr, deltaStr, medStr, caffStr, predActStr, bolStr)
	}

	// Helper to split Morning residuals into Post-Adderall vs Pre/Non-Adderall morning observations.
	calcBucket := func(vals []float64) (int, float64, float64) {
		if len(vals) == 0 {
			return 0, 0, 0
		}
		var sum, sq float64
		for _, v := range vals {
			sum += v
			sq += v * v
		}
		n := float64(len(vals))
		return len(vals), sum / n, math.Sqrt(sq / n)
	}

	splitMorningStats := func(pts []EnKFResidualPoint) (postN int, postMean, postRMSE float64, preN int, preMean, preRMSE float64) {
		var postVals, preVals []float64
		for _, pt := range pts {
			localT := pt.Timestamp.In(loc)
			if localT.Hour() < 6 || localT.Hour() >= 12 {
				continue
			}
			dayStr := localT.Format("2006-01-02")
			mi, hasMed := medByDay[dayStr]
			if hasMed && pt.Timestamp.After(mi.ts) {
				postVals = append(postVals, pt.Residual)
			} else {
				preVals = append(preVals, pt.Residual)
			}
		}
		postN, postMean, postRMSE = calcBucket(postVals)
		preN, preMean, preRMSE = calcBucket(preVals)
		return
	}

	// Part B: Reference Baseline + 80-Combo Grid Sweep
	baseResp, basePts, err := computeEnKFResidualsWithForcing(conn, 7, diagNow, loc, baselineCfg)
	if err != nil {
		t.Fatalf("baseline residuals: %v", err)
	}
	baseAllRMSE := *baseResp.Overall.RMSEMgDl
	baseMornRMSE := *baseResp.ByTimeOfDay[1].RMSEMgDl
	baseMornMean := *baseResp.ByTimeOfDay[1].MeanResidualMgDl
	basePostN, basePostMean, basePostRMSE, basePreN, basePreMean, basePreRMSE := splitMorningStats(basePts)
	t0940 := time.Date(2026, 12, 9, 9, 40, 0, 0, loc).UTC()
	t1220 := time.Date(2026, 12, 9, 12, 20, 0, 0, loc).UTC()
	basePred1220 := simulateMorningWindowOpenLoop(t, conn, loc, t0940, t1220, baselineCfg)

	fmt.Printf("\n=== PART B: Baseline Reference (A_dawn=0, A_fotf=0, A_fotf_ir=0, caff=0, champion G_symp) ===\n")
	fmt.Printf("Morning (n=%d): Mean=%+.1f RMSE=%.1f | Post-Adderall (n=%d): Mean=%+.1f RMSE=%.1f | Pre-Adderall (n=%d): Mean=%+.1f RMSE=%.1f | All-Day (n=%d): Mean=%+.1f RMSE=%.1f | Today@12:20=%.1f (act 194)\n",
		baseResp.ByTimeOfDay[1].SampleCount, baseMornMean, baseMornRMSE,
		basePostN, basePostMean, basePostRMSE,
		basePreN, basePreMean, basePreRMSE,
		baseResp.Overall.SampleCount, *baseResp.Overall.MeanResidualMgDl, baseAllRMSE, basePred1220)

	fotfEGPVals := []float64{0.20, 0.30, 0.40, 0.45}
	fotfIRVals := []float64{0.00, 0.15, 0.30, 0.45}
	sympGainVals := []float64{0.00, 0.15, 0.30, 0.45, 0.60}

	type sweepResult struct {
		aFotf, aFotfIR, gSymp     float64
		mornMean, mornRMSE        float64
		postMean, postRMSE        float64
		preMean, preRMSE          float64
		allMean, allRMSE          float64
		pred1220                  float64
	}

	var jobs []EnKFReplayForcingConfig
	for _, ae := range fotfEGPVals {
		for _, air := range fotfIRVals {
			for _, gs := range sympGainVals {
				jobs = append(jobs, EnKFReplayForcingConfig{
					UseCustomForcing:  true,
					ADawn:             0.20,
					AFotf:             ae,
					AFotfIR:           air,
					UseCustomSympGain: true,
					SympGain:          gs,
					DisableFOTF:       false,
					DisableCaffeine:   false,
					BackfillCaffeine:  true,
				})
			}
		}
	}

	results := make([]sweepResult, len(jobs))
	var wg sync.WaitGroup
	jobCh := make(chan int, len(jobs))
	for i := range jobs {
		jobCh <- i
	}
	close(jobCh)

	workers := 8
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			wConn, oErr := sql.Open("sqlite3", dsn)
			if oErr != nil {
				return
			}
			defer wConn.Close()
			for idx := range jobCh {
				cfg := jobs[idx]
				resp, pts, rErr := computeEnKFResidualsWithForcing(wConn, 7, diagNow, loc, cfg)
				if rErr != nil || resp.ByTimeOfDay[1].RMSEMgDl == nil || resp.Overall.RMSEMgDl == nil {
					continue
				}
				_, pMean, pRMSE, preM, preR := func() (int, float64, float64, float64, float64) {
					n1, m1, r1, _, m2, r2 := splitMorningStats(pts)
					return n1, m1, r1, m2, r2
				}()
				pred := simulateMorningWindowOpenLoop(t, wConn, loc, t0940, t1220, cfg)
				results[idx] = sweepResult{
					aFotf:     cfg.AFotf,
					aFotfIR:   cfg.AFotfIR,
					gSymp:     cfg.SympGain,
					mornMean:  *resp.ByTimeOfDay[1].MeanResidualMgDl,
					mornRMSE:  *resp.ByTimeOfDay[1].RMSEMgDl,
					postMean:  pMean,
					postRMSE:  pRMSE,
					preMean:   preM,
					preRMSE:   preR,
					allMean:   *resp.Overall.MeanResidualMgDl,
					allRMSE:   *resp.Overall.RMSEMgDl,
					pred1220:  pred,
				}
			}
		}()
	}
	wg.Wait()

	var nonRegressing []sweepResult
	for _, r := range results {
		if r.allRMSE > 0 && r.allRMSE <= baseAllRMSE+0.05 {
			nonRegressing = append(nonRegressing, r)
		}
	}
	sort.Slice(nonRegressing, func(i, j int) bool {
		if nonRegressing[i].mornRMSE != nonRegressing[j].mornRMSE {
			return nonRegressing[i].mornRMSE < nonRegressing[j].mornRMSE
		}
		return nonRegressing[i].allRMSE < nonRegressing[j].allRMSE
	})

	fmt.Printf("\n=== PART C: Top 5 Non-Regressing Grid Combos (All-Day RMSE <= %.1f mg/dL, A_dawn=0.20 + Backfilled Caffeine) ===\n", baseAllRMSE)
	fmt.Printf("%-6s | %-8s | %-6s | %-9s | %-9s | %-11s | %-11s | %-9s | %-9s | %s\n",
		"A_fotf", "AFotf_IR", "G_symp", "MornMean", "MornRMSE", "PostAddRMSE", "PreAddRMSE", "AllMean", "AllRMSE", "Today@12:20")
	limit := 5
	if len(nonRegressing) < limit {
		limit = len(nonRegressing)
	}
	for i := 0; i < limit; i++ {
		r := nonRegressing[i]
		fmt.Printf("%6.2f | %8.2f | %6.2f | %+9.1f | %9.1f | %11.1f | %11.1f | %+9.1f | %9.1f | %.1f (act 194)\n",
			r.aFotf, r.aFotfIR, r.gSymp, r.mornMean, r.mornRMSE, r.postRMSE, r.preRMSE, r.allMean, r.allRMSE, r.pred1220)
	}

	sort.Slice(results, func(i, j int) bool {
		if results[i].mornRMSE == 0 {
			return false
		}
		if results[j].mornRMSE == 0 {
			return true
		}
		return results[i].mornRMSE < results[j].mornRMSE
	})
	if len(results) > 0 {
		best := results[0]
		fmt.Printf("\nBest Morning RMSE overall (unconstrained): A_fotf=%.2f A_fotf_ir=%.2f G_symp=%.2f -> MornMean=%+.1f MornRMSE=%.1f AllRMSE=%.1f Today@12:20=%.1f\n",
			best.aFotf, best.aFotfIR, best.gSymp, best.mornMean, best.mornRMSE, best.allRMSE, best.pred1220)
	}
}
