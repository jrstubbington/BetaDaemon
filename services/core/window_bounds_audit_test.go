package main

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"os"
	"testing"
	"time"

	"betadaemon/core/model/stubbington"
	"betadaemon/core/mpc"
	"betadaemon/core/optimizer"
	"betadaemon/core/solver"
)

func TestFetchCaseStudyCalibrationWindowsDynamicAndExclusionTruncation(t *testing.T) {
	conn := setupTestSyncCoherenceDB(t)
	defer conn.Close()
	oldDB := db
	db = conn
	defer func() { db = oldDB }()

	base := time.Now().UTC().Add(-72 * time.Hour).Truncate(5 * time.Minute)
	seedCGMBetween(t, conn, base.Add(-12*time.Hour), base.Add(48*time.Hour), func(ts time.Time) float64 {
		return 135.0
	})

	// Window 1: Clean low-fat / low-protein meal -> 4h warmup (48), 6h tail (72)
	cs1Time := base
	_, _ = conn.Exec(`INSERT INTO meals (timestamp, carbs_g, fat_g, protein_g) VALUES (?, 30, 8, 10)`, cs1Time.Format(time.RFC3339))
	_, _ = conn.Exec(`INSERT INTO insulin_doses (timestamp, units, type) VALUES (?, 3.0, 'rapid')`, cs1Time.Format(time.RFC3339))
	if _, err := SaveCaseStudy(cs1Time.Format(time.RFC3339), "meal", "30g carbs + 8g fat", 30, 3.0, 135.0); err != nil {
		t.Fatalf("SaveCaseStudy 1: %v", err)
	}

	// Window 2 (24h later): Prior meal at -5.5h + heavy-fat meal (110g C / 60g F / 40g P)
	// with an exclusion window starting at T+7h -> 6-8h warmup, 7h truncated tail (84 steps).
	cs2Time := base.Add(24 * time.Hour)
	priorMeal := cs2Time.Add(-330 * time.Minute)
	_, _ = conn.Exec(`INSERT INTO meals (timestamp, carbs_g, fat_g, protein_g) VALUES (?, 35, 16, 12), (?, 110, 60, 40)`,
		priorMeal.Format(time.RFC3339), cs2Time.Format(time.RFC3339))
	_, _ = conn.Exec(`INSERT INTO insulin_doses (timestamp, units, type) VALUES (?, 3.5, 'rapid'), (?, 11.0, 'rapid')`,
		priorMeal.Format(time.RFC3339), cs2Time.Format(time.RFC3339))
	if _, err := SaveCaseStudy(cs2Time.Format(time.RFC3339), "meal", "110g carbs + 60g fat", 110, 11.0, 135.0); err != nil {
		t.Fatalf("SaveCaseStudy 2: %v", err)
	}

	exclStart := cs2Time.Add(-5 * time.Minute).Truncate(5 * time.Minute).Add(7 * time.Hour)
	if _, err := CreateExclusionWindow(exclStart, exclStart.Add(6*time.Hour), "site_leak", "post-meal leak"); err != nil {
		t.Fatalf("CreateExclusionWindow: %v", err)
	}

	dynWins, _, err := FetchCaseStudyCalibrationWindows()
	if err != nil {
		t.Fatalf("FetchCaseStudyCalibrationWindows: %v", err)
	}
	if len(dynWins) != 2 {
		t.Fatalf("expected 2 calibration windows, got %d", len(dynWins))
	}

	if len(dynWins[0].Context) != optimizer.DefaultWarmupSteps || len(dynWins[0].Eval) != optimizer.DefaultTailSteps {
		t.Errorf("CS1 low-fat got ctx=%d eval=%d, want ctx=%d eval=%d",
			len(dynWins[0].Context), len(dynWins[0].Eval), optimizer.DefaultWarmupSteps, optimizer.DefaultTailSteps)
	}
	if len(dynWins[1].Context) < optimizer.MinExtendedWarmupSteps || len(dynWins[1].Context) > optimizer.MaxWarmupSteps {
		t.Errorf("CS2 contaminated warmup got ctx=%d, want [%d, %d]",
			len(dynWins[1].Context), optimizer.MinExtendedWarmupSteps, optimizer.MaxWarmupSteps)
	}
	if len(dynWins[1].Eval) != 84 {
		t.Errorf("CS2 exclusion-truncated tail got eval=%d, want 84 (7h)", len(dynWins[1].Eval))
	}

	// Backward-compatible FixedWindowConfig returns fixed 6h/6h windows when no exclusion overlaps T+0..T+6h.
	fixedWins, _, err := FetchCaseStudyCalibrationWindowsWithConfig(optimizer.FixedWindowConfig())
	if err != nil {
		t.Fatalf("FetchCaseStudyCalibrationWindowsWithConfig(Fixed): %v", err)
	}
	if len(fixedWins) != 2 {
		t.Fatalf("expected 2 fixed windows, got %d", len(fixedWins))
	}
	for i, w := range fixedWins {
		if len(w.Context) != optimizer.LegacyFixedContextSteps || len(w.Eval) != optimizer.LegacyFixedEvalSteps {
			t.Errorf("fixed window %d got ctx=%d eval=%d, want 72/72", i, len(w.Context), len(w.Eval))
		}
	}
}

func simulateStateAtTail(weight float64, params []float64, ctx []mpc.TimeStep, eval []mpc.TimeStep, medDoses []optimizer.MedicationDose, autoBasal bool) (cobG, ffaExcess, iobU float64, preds, acts []float64) {
	if len(ctx) == 0 || len(eval) == 0 {
		return 0, 0, 0, nil, nil
	}
	startingBG := 110.0
	startIdx := 0
	for i, step := range ctx {
		if step.HasBG && step.BGError > 0 {
			startingBG = step.BGError
			startIdx = i
			break
		}
	}
	basal := ctx[startIdx].BasalRateUHr
	if basal <= 0 {
		basal = 0.75
	}
	m := stubbington.NewStubbingtonModel(weight, 110.0, basal, ctx[startIdx].TimeSinceMeal)
	m.ApplyTuning(params)
	m.EnableAutoBasal = autoBasal
	m.InjectBG(startingBG)

	scratch := solver.NewScratchBuffer(stubbington.NumStates)
	var recentBGs []float64
	medIdx := 0
	if startTS, err := time.Parse(time.RFC3339, ctx[startIdx].Timestamp); err == nil {
		medIdx = optimizer.PreseedStimulantPKState(m, startTS, medDoses)
	}

	applyStep := func(step mpc.TimeStep) {
		if step.BasalRateUHr > 0 {
			m.SetBasalRate(step.BasalRateUHr)
		}
		m.SetTimeSinceMeal(step.TimeSinceMeal)
		if ts, err := time.Parse(time.RFC3339, step.Timestamp); err == nil {
			loc := ts.Local()
			m.SetWallClockHour(float64(loc.Hour()) + float64(loc.Minute())/60.0)
			for medIdx < len(medDoses) {
				dt, derr := time.Parse(time.RFC3339, medDoses[medIdx].Timestamp)
				if derr != nil {
					medIdx++
					continue
				}
				if dt.Before(ts.Add(5 * time.Minute)) {
					m.AddStimulantDose(medDoses[medIdx].DoseMg, medDoses[medIdx].Medication == "adderall_xr")
					medIdx++
				} else {
					break
				}
			}
		}
		act := step.StepRate / 120.0
		if act > 1.0 {
			act = 1.0
		}
		m.SetActivityLevel(act)
		if step.CarbsG > 0 || step.FatG > 0 || step.ProteinG > 0 {
			m.AddMeal(step.CarbsG, step.SugarsG, step.FatG, step.ProteinG, step.FiberG, step.GlycemicIndex)
		}
		if step.ActiveInsulin > 0 {
			m.AddInsulin(step.ActiveInsulin)
		}
	}

	for i := startIdx; i < len(ctx); i++ {
		applyStep(ctx[i])
		if ctx[i].HasBG && ctx[i].BGError > 0 {
			recentBGs = append(recentBGs, ctx[i].BGError)
			if len(recentBGs) > 3 {
				recentBGs = recentBGs[1:]
			}
		}
		for t := 0.0; t < 5.0; t += 1.0 {
			next := solver.IntegrateFast(t, m.GetStateVector(), 1.0, m.EquationsInto, scratch)
			m.SetStateVector(next)
		}
	}

	if len(recentBGs) > 0 {
		latest := recentBGs[len(recentBGs)-1]
		rate := 0.0
		if len(recentBGs) == 3 {
			rate = (recentBGs[2] - recentBGs[0]) / 10.0
		} else if len(recentBGs) == 2 {
			rate = (recentBGs[1] - recentBGs[0]) / 5.0
		}
		m.InjectBGWithRate(latest, rate)
	}

	preds = make([]float64, len(eval))
	acts = make([]float64, len(eval))
	for i, step := range eval {
		applyStep(step)
		for t := 0.0; t < 5.0; t += 1.0 {
			next := solver.IntegrateFast(t, m.GetStateVector(), 1.0, m.EquationsInto, scratch)
			m.SetStateVector(next)
		}
		preds[i] = m.GetBG()
		if step.HasBG && step.BGError > 0 {
			acts[i] = step.BGError
		}
	}

	cobG = optimizer.ComputeStubbingtonCOBG(m.State)
	ffaExcess = math.Max(0.0, m.State[stubbington.StatePlasmaFFA]-optimizer.FastingFFABaseline)
	iobU = m.ComputeIOB()
	return cobG, ffaExcess, iobU, preds, acts
}

func sliceRMSE(preds, acts []float64, start, end int) (rmse, meanAbs float64, count int) {
	if start < 0 {
		start = 0
	}
	if end > len(preds) {
		end = len(preds)
	}
	if end > len(acts) {
		end = len(acts)
	}
	var sumSE, sumAbs float64
	for i := start; i < end; i++ {
		if acts[i] <= 0 {
			continue
		}
		diff := preds[i] - acts[i]
		sumSE += diff * diff
		sumAbs += math.Abs(diff)
		count++
	}
	if count == 0 {
		return 0, 0, 0
	}
	return math.Sqrt(sumSE / float64(count)), sumAbs / float64(count), count
}

func TestCaseStudyDynamicBoundsAudit(t *testing.T) {
	const dbPath = "../../data/betadaemon.db"
	if _, err := os.Stat(dbPath); err != nil {
		t.Skipf("skipping live case study audit: %s not found (%v)", dbPath, err)
	}

	roConn, err := sql.Open("sqlite3", fmt.Sprintf("file:%s?mode=ro", dbPath))
	if err != nil {
		t.Skipf("unable to open %s read-only: %v", dbPath, err)
	}
	defer roConn.Close()

	oldDB := db
	db = roConn
	defer func() { db = oldDB }()

	pinned := FetchCaseStudies()
	if len(pinned) == 0 {
		t.Skip("no pinned case studies in database")
	}

	weight := 81.87
	params := FetchChampionParameters()
	clinicalICR := GetUserSettings().ICR
	exclusions, _ := GetExclusionWindows(nil, nil)
	optExclusions := toOptimizerExclusions(exclusions)

	// Sort chronologically oldest first
	type csEntry struct {
		cs     PinnedCaseStudy
		evTime time.Time
	}
	var entries []csEntry
	for i := len(pinned) - 1; i >= 0; i-- {
		ts, parseErr := parseFlexibleTimestamp(pinned[i].EventTimestamp)
		if parseErr != nil {
			continue
		}
		entries = append(entries, csEntry{cs: pinned[i], evTime: ts.UTC()})
	}

	minTime, maxTime := entries[0].evTime, entries[0].evTime
	for _, e := range entries {
		if e.evTime.Before(minTime) {
			minTime = e.evTime
		}
		if e.evTime.After(maxTime) {
			maxTime = e.evTime
		}
	}

	spanStart := minTime.Add(-time.Duration(optimizer.MaxWarmupSteps)*5*time.Minute - 10*time.Minute).Truncate(5 * time.Minute)
	spanEnd := maxTime.Add(time.Duration(optimizer.MaxTailSteps)*5*time.Minute + 10*time.Minute).Truncate(5 * time.Minute)
	numSteps := int(math.Ceil(spanEnd.Sub(spanStart).Minutes() / 5.0))
	spanHistory := spreadMealMacros(FetchHistoryIntervals(spanStart, numSteps))

	rawMeds, _ := GetMedicationDosesInRange(spanStart.Add(-48*time.Hour), spanEnd)
	medDoses := make([]optimizer.MedicationDose, 0, len(rawMeds))
	for _, md := range rawMeds {
		medDoses = append(medDoses, optimizer.MedicationDose{
			ID: md.ID, Timestamp: md.Timestamp, Medication: md.Medication, DoseMg: md.DoseMg, Notes: md.Notes,
		})
	}

	dynCfg := optimizer.DefaultDynamicWindowConfig()
	dynCfg.WeightKg = weight
	dynCfg.ModelParams = params
	dynCfg.AutoBasal = true

	var fixedCoherentWindows, dynCoherentWindows []optimizer.CalibrationWindow

	t.Logf("=== CASE STUDY DYNAMIC BOUNDS AUDIT (n=%d, params=champion, autoBasal=true) ===", len(entries))
	t.Logf("%-5s | %-20s | %-11s | %-5s | %-14s | %-23s | %-22s | %-13s | %-17s | %-23s",
		"ID", "Timestamp (UTC)", "C/F/P (g)", "Coher", "Pre-4h Contam", "At T+6h (COB/FFA+/IOB)", "Tail Signal (6-10/6-12)", "Fixed 6h RMSE", "Dyn Bounds (W/T)", "At Dyn Tail (COB/FFA+/IOB | RMSE)")

	for _, e := range entries {
		coherent, reason, _, _ := CheckDayDataCoherence(e.evTime, clinicalICR)
		evalStartTime := e.evTime.Add(-5 * time.Minute).Truncate(5 * time.Minute)
		evalStartIdx := int(math.Round(evalStartTime.Sub(spanStart).Minutes() / 5.0))
		if evalStartIdx < 96 || evalStartIdx+144 > len(spanHistory) {
			t.Logf("CS#%-2d | skipped out of span", e.cs.ID)
			continue
		}

		// Fixed 4h warmup -> 6h eval baseline, plus 12h rollout from 8h clean baseline for residual signal audit.
		ctx4h := spanHistory[evalStartIdx-48 : evalStartIdx]
		eval6h := spanHistory[evalStartIdx : evalStartIdx+72]
		cob6, ffa6, iob6, preds6, acts6 := simulateStateAtTail(weight, params, ctx4h, eval6h, medDoses, true)
		rmse6, _, _ := sliceRMSE(preds6, acts6, 0, len(eval6h))

		// Measure pre-meal contamination entering T-4h by simulating T-8h -> T-4h.
		ctxPre4h := spanHistory[evalStartIdx-96 : evalStartIdx-48]
		preCOB, preFFA, preIOB, _, _ := simulateStateAtTail(weight, params, ctxPre4h[:12], ctxPre4h[12:], medDoses, true)

		// Roll out up to 12h from dynamic bounds and measure 6-10h / 6-12h residual signal.
		dynWin, bounds, ok := optimizer.BuildDynamicCalibrationWindow(spanHistory, evalStartIdx, dynCfg, optExclusions...)
		eval12h := spanHistory[evalStartIdx : evalStartIdx+144]
		_, _, _, preds12, acts12 := simulateStateAtTail(weight, params, spanHistory[bounds.ContextStartIdx:evalStartIdx], eval12h, medDoses, true)
		rmse6to10, _, n6to10 := sliceRMSE(preds12, acts12, 72, 120)
		rmse6to12, _, n6to12 := sliceRMSE(preds12, acts12, 72, 144)

		var cobDyn, ffaDyn, iobDyn, rmseDyn float64
		if ok {
			var predsDyn, actsDyn []float64
			cobDyn, ffaDyn, iobDyn, predsDyn, actsDyn = simulateStateAtTail(weight, params, dynWin.Context, dynWin.Eval, medDoses, true)
			rmseDyn, _, _ = sliceRMSE(predsDyn, actsDyn, 0, len(dynWin.Eval))
		}

		// Also collect legacy fixed 6h/6h coherent windows vs dynamic coherent windows for pooled check.
		fixedWin, _, fixedOK := optimizer.BuildDynamicCalibrationWindow(spanHistory, evalStartIdx, optimizer.FixedWindowConfig(), optExclusions...)
		if coherent {
			if fixedOK {
				fixedCoherentWindows = append(fixedCoherentWindows, fixedWin)
			}
			if ok {
				dynCoherentWindows = append(dynCoherentWindows, dynWin)
			}
		}

		contamStr := "clean"
		if bounds.PriorContamination {
			contamStr = fmt.Sprintf("YES (-%.1fh)", float64(bounds.PriorEventAgeMin)/60.0)
		} else if preCOB > 1.0 || preFFA > 10.0 || preIOB > 0.2 {
			contamStr = fmt.Sprintf("res(%.0fg/%.1fU)", preCOB, preIOB)
		}

		coherStr := "ok"
		if !coherent {
			coherStr = "skip"
			_ = reason
		}

		t.Logf("CS#%-2d | %s | %3.0f/%2.0f/%2.0f   | %-5s | %-14s | %4.1fg / %5.1f / %4.2fU | %4.1f(n=%d) / %4.1f(n=%d) | %5.1f         | %4.1fh / %4.1fh (%3d/%3d) | %4.1fg / %5.1f / %4.2fU | %5.1f",
			e.cs.ID,
			e.evTime.Format("2006-01-02 15:04"),
			bounds.AnchorCarbsG, bounds.AnchorFatG, bounds.AnchorProteinG,
			coherStr,
			contamStr,
			cob6, ffa6, iob6,
			rmse6to10, n6to10, rmse6to12, n6to12,
			rmse6,
			float64(bounds.WarmupSteps)*5.0/60.0, float64(bounds.TailSteps)*5.0/60.0, bounds.WarmupSteps, bounds.TailSteps,
			cobDyn, ffaDyn, iobDyn, rmseDyn,
		)
	}

	if len(fixedCoherentWindows) > 0 && len(dynCoherentWindows) > 0 {
		fixedPoolRMSE, fixedObs := optimizer.EvaluateStubbingtonWindowsRMSEWithExclusions(weight, params, fixedCoherentWindows, medDoses, true, optExclusions)
		dynPoolRMSE, dynObs := optimizer.EvaluateStubbingtonWindowsRMSEWithExclusions(weight, params, dynCoherentWindows, medDoses, true, optExclusions)
		t.Logf("POOLED COHERENT WINDOWS (%d): Fixed 6h/6h RMSE=%.2f (obs=%d) | Dynamic Bounds RMSE=%.2f (obs=%d)",
			len(dynCoherentWindows), fixedPoolRMSE, fixedObs, dynPoolRMSE, dynObs)
	}
}

func TestHandleGetCaseStudiesDynamicAndFixedModes(t *testing.T) {
	conn := setupTestSyncCoherenceDB(t)
	defer conn.Close()
	oldDB := db
	db = conn
	defer func() { db = oldDB }()

	base := time.Now().UTC().Add(-72 * time.Hour).Truncate(5 * time.Minute)
	seedCGMBetween(t, conn, base.Add(-12*time.Hour), base.Add(48*time.Hour), func(ts time.Time) float64 {
		return 135.0
	})

	cs1Time := base
	_, _ = conn.Exec(`INSERT INTO meals (timestamp, carbs_g, fat_g, protein_g) VALUES (?, 30, 8, 10)`, cs1Time.Format(time.RFC3339))
	_, _ = conn.Exec(`INSERT INTO insulin_doses (timestamp, units, type) VALUES (?, 3.0, 'rapid')`, cs1Time.Format(time.RFC3339))
	if _, err := SaveCaseStudy(cs1Time.Format(time.RFC3339), "meal", "30g carbs + 8g fat", 30, 3.0, 135.0); err != nil {
		t.Fatalf("SaveCaseStudy 1: %v", err)
	}

	cs2Time := base.Add(24 * time.Hour)
	priorMeal := cs2Time.Add(-330 * time.Minute)
	_, _ = conn.Exec(`INSERT INTO meals (timestamp, carbs_g, fat_g, protein_g) VALUES (?, 35, 16, 12), (?, 110, 60, 40)`,
		priorMeal.Format(time.RFC3339), cs2Time.Format(time.RFC3339))
	_, _ = conn.Exec(`INSERT INTO insulin_doses (timestamp, units, type) VALUES (?, 3.5, 'rapid'), (?, 11.0, 'rapid')`,
		priorMeal.Format(time.RFC3339), cs2Time.Format(time.RFC3339))
	if _, err := SaveCaseStudy(cs2Time.Format(time.RFC3339), "meal", "110g carbs + 60g fat", 110, 11.0, 135.0); err != nil {
		t.Fatalf("SaveCaseStudy 2: %v", err)
	}

	exclStart := cs2Time.Add(-5 * time.Minute).Truncate(5 * time.Minute).Add(7 * time.Hour)
	if _, err := CreateExclusionWindow(exclStart, exclStart.Add(6*time.Hour), "site_leak", "post-meal leak"); err != nil {
		t.Fatalf("CreateExclusionWindow: %v", err)
	}

	handler := enableCORS(buildAPIMux())

	// 1. Default (dynamic) mode
	dynRec := doJSONRequest(t, handler, http.MethodGet, "/api/casestudies?auto_basal=false", nil)
	if dynRec.Code != http.StatusOK {
		t.Fatalf("GET /api/casestudies status = %d, body = %s", dynRec.Code, dynRec.Body.String())
	}
	var dynResp CaseStudyResponse
	if err := json.Unmarshal(dynRec.Body.Bytes(), &dynResp); err != nil {
		t.Fatalf("decode dynamic response: %v", err)
	}
	if len(dynResp.Windows) != 2 {
		t.Fatalf("expected 2 dynamic windows, got %d", len(dynResp.Windows))
	}

	var lowFatWin, heavyFatWin *CaseStudyWindow
	for i := range dynResp.Windows {
		w := &dynResp.Windows[i]
		if w.Label == "30g carbs + 8g fat" {
			lowFatWin = w
		} else if w.Label == "110g carbs + 60g fat" {
			heavyFatWin = w
		}
	}
	if lowFatWin == nil || heavyFatWin == nil {
		t.Fatalf("missing expected case study windows in response: %+v", dynResp.Windows)
	}

	if math.Abs(lowFatWin.WarmupHours-4.0) > 1e-6 || math.Abs(lowFatWin.TailHours-6.0) > 1e-6 || !lowFatWin.DynamicBounds {
		t.Errorf("low-fat dynamic card got warmup=%.2fh tail=%.2fh dynamic=%v, want 4h/6h/true",
			lowFatWin.WarmupHours, lowFatWin.TailHours, lowFatWin.DynamicBounds)
	}
	if heavyFatWin.WarmupHours < 6.0 || heavyFatWin.WarmupHours > 8.0 || !heavyFatWin.PriorContamination {
		t.Errorf("heavy-fat dynamic card got warmup=%.2fh priorContam=%v, want [6,8]h and true",
			heavyFatWin.WarmupHours, heavyFatWin.PriorContamination)
	}
	if math.Abs(heavyFatWin.TailHours-7.0) > 1e-6 || !heavyFatWin.TruncatedByExclusion {
		t.Errorf("heavy-fat dynamic card got tail=%.2fh truncExcl=%v, want 7.0h and true",
			heavyFatWin.TailHours, heavyFatWin.TruncatedByExclusion)
	}
	if len(heavyFatWin.ActualBGs) != 84 || len(heavyFatWin.Predictions) != 84 {
		t.Errorf("heavy-fat dynamic card len(actuals)=%d len(preds)=%d, want 84/84",
			len(heavyFatWin.ActualBGs), len(heavyFatWin.Predictions))
	}

	// 2. Fixed mode (window_mode=fixed)
	fixedRec := doJSONRequest(t, handler, http.MethodGet, "/api/casestudies?auto_basal=false&window_mode=fixed", nil)
	if fixedRec.Code != http.StatusOK {
		t.Fatalf("GET /api/casestudies?window_mode=fixed status = %d", fixedRec.Code)
	}
	var fixedResp CaseStudyResponse
	if err := json.Unmarshal(fixedRec.Body.Bytes(), &fixedResp); err != nil {
		t.Fatalf("decode fixed response: %v", err)
	}
	if len(fixedResp.Windows) != 2 {
		t.Fatalf("expected 2 fixed windows, got %d", len(fixedResp.Windows))
	}
	for _, w := range fixedResp.Windows {
		if math.Abs(w.WarmupHours-6.0) > 1e-6 || math.Abs(w.TailHours-6.0) > 1e-6 || w.DynamicBounds {
			t.Errorf("fixed card %q got warmup=%.2fh tail=%.2fh dynamic=%v, want 6h/6h/false",
				w.Label, w.WarmupHours, w.TailHours, w.DynamicBounds)
		}
	}
}
