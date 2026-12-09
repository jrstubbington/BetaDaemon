package main

import (
	"database/sql"
	"fmt"
	"math"
	"os"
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
			label: "2. Dawn + Fixed FOTF only (0.20/0.20, caff=0)",
			cfg:   EnKFReplayForcingConfig{UseCustomForcing: true, ADawn: 0.20, AFotf: 0.20, DisableFOTF: false, DisableCaffeine: true},
		},
		{
			label: "3. Dawn + Fixed FOTF + Backfilled Caffeine",
			cfg:   EnKFReplayForcingConfig{UseCustomForcing: true, ADawn: 0.20, AFotf: 0.20, DisableFOTF: false, DisableCaffeine: false, BackfillCaffeine: true},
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

	type mealRow struct {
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
	if rows, err := conn.Query(`SELECT timestamp, COALESCE(name,''), carbs_g, fat_g, protein_g, COALESCE(sugar_g,0), COALESCE(fiber_g,0), COALESCE(glycemic_index,0), `+caffSel+`
		FROM meals WHERE datetime(timestamp) >= datetime(?) AND datetime(timestamp) < datetime(?) ORDER BY datetime(timestamp) ASC`,
		startTS.Add(-18*time.Hour).Format("2006-01-02 15:04:05"), rollEndStr); err == nil {
		for rows.Next() {
			var tsStr string
			var rm mealRow
			if rows.Scan(&tsStr, &rm.name, &rm.carbs, &rm.fat, &rm.protein, &rm.su, &rm.fi, &rm.gi, &rm.cf) == nil {
				if ts, pErr := parseFlexibleTimestamp(tsStr); pErr == nil {
					rm.ts = ts.UTC()
					if cfg.DisableCaffeine {
						rm.cf = 0
					} else if cfg.BackfillCaffeine && rm.cf <= 0 {
						rm.cf = foodlib.InferDefaultCaffeineMg(rm.name)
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
