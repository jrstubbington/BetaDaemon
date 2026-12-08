package main

import (
	"database/sql"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"betadaemon/core/filter"
	"betadaemon/core/model/stubbington"
	"betadaemon/core/mpc"
	"betadaemon/core/optimizer"
	"betadaemon/core/solver"

	_ "github.com/mattn/go-sqlite3"
)

func TestOptimizeMAP4DWithFatBrakeNeutral(t *testing.T) {
	base := optimizer.DefaultStubbingtonParams()
	t0 := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	buildHist := func(fatG float64) []mpc.TimeStep {
		steps := make([]mpc.TimeStep, 37)
		for i := range steps {
			ts := t0.Add(time.Duration(i*5) * time.Minute)
			steps[i] = mpc.TimeStep{
				Timestamp:     ts.Format(time.RFC3339),
				BasalRateUHr:  1.0,
				TimeSinceMeal: float64(i * 5),
				BGSource:      "fingerstick",
			}
			if i == 0 {
				steps[i].HasBG = true
				steps[i].BGError = 110.0
			}
			if i == 2 {
				steps[i].CarbsG = 80.0
				steps[i].FatG = fatG
				steps[i].ProteinG = 25.0
				steps[i].ActiveInsulin = 8.0
			}
			if i%6 == 0 && i > 0 {
				steps[i].HasBG = true
				steps[i].BGError = 125.0 + float64(i)
			}
		}
		return steps
	}

	histFat := buildHist(35.0)
	lossDefault, obsDefault := optimizer.EvaluateStubbingtonReplayLoss(81.87, base, histFat, nil, false, optimizer.DerivativeLossWeight)
	rmseDefault, _ := optimizer.EvaluateStubbingtonReplayRMSEWithFatBrake(81.87, base, histFat, nil, false, stubbington.DefaultFatBrakeScale)
	rmsePlain, _ := optimizer.EvaluateStubbingtonReplayRMSE(81.87, base, histFat, nil, false)
	if obsDefault == 0 || math.Abs(rmseDefault-rmsePlain) > 1e-12 {
		t.Fatalf("Default FatBrake=%.2f RMSE mismatch: %.12f vs %.12f (loss=%.4f)",
			stubbington.DefaultFatBrakeScale, rmseDefault, rmsePlain, lossDefault)
	}

	histZero := buildHist(0.0)
	rmseZ1, _ := optimizer.EvaluateStubbingtonReplayRMSEWithFatBrake(81.87, base, histZero, nil, false, 1.0)
	rmseZ2, _ := optimizer.EvaluateStubbingtonReplayRMSEWithFatBrake(81.87, base, histZero, nil, false, 1.50)
	if math.Abs(rmseZ1-rmseZ2) > 1e-12 {
		t.Fatalf("zero-fat RMSE changed under FatBrake=1.50: %.12f vs %.12f", rmseZ1, rmseZ2)
	}

	rmseF1, _ := optimizer.EvaluateStubbingtonReplayRMSEWithFatBrake(81.87, base, histFat, nil, false, 1.0)
	rmseF2, _ := optimizer.EvaluateStubbingtonReplayRMSEWithFatBrake(81.87, base, histFat, nil, false, 1.50)
	if math.Abs(rmseF1-rmseF2) < 1e-3 {
		t.Fatalf("expected explicit neutral FatBrake=1.0 to differ from default 1.50 on high-fat replay RMSE, got %.6f vs %.6f", rmseF1, rmseF2)
	}
}

func TestMAPDryRunFatBrake(t *testing.T) {
	dbPath := strings.TrimSpace(os.Getenv("REPLAY_2LEVER_DB"))
	if dbPath == "" {
		t.Skip("set REPLAY_2LEVER_DB=/path/to/betadaemon.db to run read-only MAP dry-run fit")
	}

	absPath, err := filepath.Abs(dbPath)
	if err != nil {
		t.Fatalf("filepath.Abs(%q): %v", dbPath, err)
	}
	beforeStat, err := os.Stat(absPath)
	if err != nil {
		t.Fatalf("stat(%q): %v", absPath, err)
	}

	dsn := fmt.Sprintf("file:%s?mode=ro&_query_only=1", absPath)
	roConn, err := sql.Open("sqlite3", dsn)
	if err != nil {
		t.Fatalf("open read-only sqlite: %v", err)
	}
	defer roConn.Close()

	// Verify DB remains untouched at the end of the test.
	defer func() {
		afterStat, statErr := os.Stat(absPath)
		if statErr != nil {
			t.Fatalf("post-test stat(%q): %v", absPath, statErr)
		}
		if afterStat.Size() != beforeStat.Size() || !afterStat.ModTime().Equal(beforeStat.ModTime()) {
			t.Fatalf("read-only violation: %s changed (size %d->%d, mod %v->%v)",
				absPath, beforeStat.Size(), afterStat.Size(), beforeStat.ModTime(), afterStat.ModTime())
		}
	}()

	// Load production calibration inputs strictly read-only via roConn.
	weight := 81.87
	if w, _, wErr := queryPatientProfileWeight(roConn); wErr == nil && w > 30.0 && w < 250.0 {
		weight = w
	}
	champParams := fetchChampionParamsFromConn(roConn)
	exclusions, _ := fetchExclusionsFromConn(roConn, time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC), time.Now().UTC().Add(24*time.Hour))
	optExclusions := toOptimizerExclusions(exclusions)

	var (
		prodWindows  []optimizer.CalibrationWindow
		prodLabel    string
		prodMedDoses []optimizer.MedicationDose
		basalUHr     float64
		isRecent     bool
	)
	func() {
		oldDB := db
		db = roConn
		defer func() { db = oldDB }()

		basalUHr = GetCurrentBasalRateUHr()
		_, histLabel, rec, histErr := FetchCalibrationHistory(5)
		if histErr != nil {
			t.Logf("FetchCalibrationHistory(5) note: %v", histErr)
		}
		isRecent = rec
		winCfg := optimizer.DefaultDynamicWindowConfig()
		winCfg.WeightKg = weight
		winCfg.ModelParams = champParams
		wins, csLabel, csErr := FetchCaseStudyCalibrationWindowsWithConfig(winCfg, optExclusions...)
		if csErr != nil {
			t.Fatalf("FetchCaseStudyCalibrationWindowsWithConfig: %v", csErr)
		}
		prodWindows = wins
		prodLabel = fmt.Sprintf("%s (isRecent5d=%v, fallback=%s)", csLabel, isRecent, histLabel)

		if len(prodWindows) > 0 {
			var earliestStart, latestEnd time.Time
			for _, w := range prodWindows {
				if len(w.Context) > 0 {
					if ts, pErr := parseFlexibleTimestamp(w.Context[0].Timestamp); pErr == nil {
						if earliestStart.IsZero() || ts.Before(earliestStart) {
							earliestStart = ts
						}
					}
				}
				if len(w.Eval) > 0 {
					if ts, pErr := parseFlexibleTimestamp(w.Eval[len(w.Eval)-1].Timestamp); pErr == nil {
						endTs := ts.Add(5 * time.Minute)
						if latestEnd.IsZero() || endTs.After(latestEnd) {
							latestEnd = endTs
						}
					}
				}
			}
			if !earliestStart.IsZero() && !latestEnd.IsZero() {
				rawMeds, _ := fetchMedicationDosesFromConn(roConn, earliestStart.Add(-48*time.Hour), latestEnd)
				for _, md := range rawMeds {
					prodMedDoses = append(prodMedDoses, optimizer.MedicationDose{
						ID: md.ID, Timestamp: md.Timestamp, Medication: md.Medication, DoseMg: md.DoseMg, Notes: md.Notes,
					})
				}
			}
		}
	}()

	if len(prodWindows) < 6 {
		t.Fatalf("expected >= 6 coherent production calibration windows, got %d", len(prodWindows))
	}
	t.Logf("Production calibration path: %s | windows=%d | meds=%d | basal=%.3f U/hr",
		prodLabel, len(prodWindows), len(prodMedDoses), basalUHr)

	// Run Pass A: Production multi-window MAP dry-run at FatBrakeScale = 1.25 and 1.50
	prod125, cvChamp125, cvChal125, fitRMSE125, obj125, prom125 := optimizer.DryRunMultiWindowMAPWithFatBrake(
		weight, prodWindows, champParams, prodMedDoses, 1.25, optExclusions...,
	)
	prod150, _, cvChal150, fitRMSE150, obj150, prom150 := optimizer.DryRunMultiWindowMAPWithFatBrake(
		weight, prodWindows, champParams, prodMedDoses, 1.50, optExclusions...,
	)

	// Load 21-day stratified replay dataset (exact same loader as replay_2lever_test.go)
	ds, err := loadReplayDatasetReadOnly(absPath, 21)
	if err != nil {
		t.Fatalf("loadReplayDatasetReadOnly: %v", err)
	}

	// Build Pass B: Recent fingerstick window (Nov 29 - Dec 8, 2026) causal history for 4D MAP dry-run
	recentStart := ds.WarmObsTime.Truncate(5 * time.Minute)
	recentHistory := fetchCausalHistoryRange(roConn, recentStart, ds.EndUTC)
	recentFiltered := make([]mpc.TimeStep, len(recentHistory))
	copy(recentFiltered, recentHistory)
	recentObsCount := 0
	for i := range recentFiltered {
		if ts, pErr := parseFlexibleTimestamp(recentFiltered[i].Timestamp); pErr == nil {
			if IsTimestampExcluded(ts, exclusions) {
				recentFiltered[i].HasBG = false
			}
		}
		if recentFiltered[i].BGSource == "fingerstick_hi" {
			recentFiltered[i].HasBG = false
		}
		if recentFiltered[i].HasBG && recentFiltered[i].BGError > 0 {
			recentObsCount++
		}
	}
	recentMedDoses, _ := fetchMedicationDosesFromConn(roConn, recentStart.Add(-48*time.Hour), ds.EndUTC.Add(5*time.Minute))
	recentOptMeds := make([]optimizer.MedicationDose, 0, len(recentMedDoses))
	for _, md := range recentMedDoses {
		recentOptMeds = append(recentOptMeds, optimizer.MedicationDose{
			ID: md.ID, Timestamp: md.Timestamp, Medication: md.Medication, DoseMg: md.DoseMg, Notes: md.Notes,
		})
	}
	recentAutoBasal := optimizer.InferAutoBasalFromHistory(recentFiltered)
	mapOpts := optimizer.DefaultMAPOptimizeOptions()

	// Walk-forward 75/25 holdout check + full recent window fit for FatBrake 1.25 and 1.50
	splitIdx := (len(recentFiltered) * 3) / 4
	recSplit125, _ := optimizer.OptimizeMAP4DWithFatBrake(weight, recentFiltered[:splitIdx], champParams, recentOptMeds, recentAutoBasal, mapOpts, 1.25)
	recHoldChamp125, recHoldObs := optimizer.EvaluateStubbingtonReplayRMSEWithFatBrake(weight, champParams, recentFiltered[splitIdx:], recentOptMeds, recentAutoBasal, 1.0)
	recHoldChal125, _ := optimizer.EvaluateStubbingtonReplayRMSEWithFatBrake(weight, recSplit125, recentFiltered[splitIdx:], recentOptMeds, recentAutoBasal, 1.25)

	recSplit150, _ := optimizer.OptimizeMAP4DWithFatBrake(weight, recentFiltered[:splitIdx], champParams, recentOptMeds, recentAutoBasal, mapOpts, 1.50)
	recHoldChal150, _ := optimizer.EvaluateStubbingtonReplayRMSEWithFatBrake(weight, recSplit150, recentFiltered[splitIdx:], recentOptMeds, recentAutoBasal, 1.50)

	recent125, recObj125 := optimizer.OptimizeMAP4DWithFatBrake(weight, recentFiltered, champParams, recentOptMeds, recentAutoBasal, mapOpts, 1.25)
	recent150, recObj150 := optimizer.OptimizeMAP4DWithFatBrake(weight, recentFiltered, champParams, recentOptMeds, recentAutoBasal, mapOpts, 1.50)
	recFullRMSE125, _ := optimizer.EvaluateStubbingtonReplayRMSEWithFatBrake(weight, recent125, recentFiltered, recentOptMeds, recentAutoBasal, 1.25)
	recFullRMSE150, _ := optimizer.EvaluateStubbingtonReplayRMSEWithFatBrake(weight, recent150, recentFiltered, recentOptMeds, recentAutoBasal, 1.50)

	t.Logf("Recent Fingerstick window (%s .. %s): steps=%d obs=%d autoBasal=%v",
		recentStart.Local().Format("2006-01-02 15:04"), ds.EndUTC.Local().Format("2006-01-02 15:04"),
		len(recentFiltered), recentObsCount, recentAutoBasal)

	// Print Side-by-Side Parameter Comparison Table
	type fitRow struct {
		Label       string
		FatBrake    float64
		Params      []float64
		CVOrHoldout string
		AllFitNote  string
	}
	rows := []fitRow{
		{
			Label:       "DB Champion (Frozen)",
			FatBrake:    1.00,
			Params:      champParams,
			CVOrHoldout: fmt.Sprintf("CV=%.2f | Hold=%.2f", cvChamp125, recHoldChamp125),
			AllFitNote:  "stored champ",
		},
		{
			Label:       "Prod-Win MAP @1.25x",
			FatBrake:    1.25,
			Params:      prod125,
			CVOrHoldout: fmt.Sprintf("CV=%.2f (prom=%v)", cvChal125, prom125),
			AllFitNote:  fmt.Sprintf("fitRMSE=%.2f obj=%.2f", fitRMSE125, obj125),
		},
		{
			Label:       "Prod-Win MAP @1.50x",
			FatBrake:    1.50,
			Params:      prod150,
			CVOrHoldout: fmt.Sprintf("CV=%.2f (prom=%v)", cvChal150, prom150),
			AllFitNote:  fmt.Sprintf("fitRMSE=%.2f obj=%.2f", fitRMSE150, obj150),
		},
		{
			Label:       "Recent-FS MAP @1.25x",
			FatBrake:    1.25,
			Params:      recent125,
			CVOrHoldout: fmt.Sprintf("Hold(n=%d)=%.2f", recHoldObs, recHoldChal125),
			AllFitNote:  fmt.Sprintf("fullRMSE=%.2f obj=%.2f", recFullRMSE125, recObj125),
		},
		{
			Label:       "Recent-FS MAP @1.50x",
			FatBrake:    1.50,
			Params:      recent150,
			CVOrHoldout: fmt.Sprintf("Hold(n=%d)=%.2f", recHoldObs, recHoldChal150),
			AllFitNote:  fmt.Sprintf("fullRMSE=%.2f obj=%.2f", recFullRMSE150, recObj150),
		},
	}

	fmt.Println("\n=== DRY-RUN MAP PARAMETER FIT COMPARISON (READ-ONLY) ===")
	fmt.Printf("%-21s | %6s | %7s | %7s | %7s | %11s | %7s | %7s | %7s | %5s | %11s | %-20s | %s\n",
		"Model", "FatBrk", "ISM", "GER", "EGP", "IAS(fixed)", "KtrMult", "GSymp", "GWithdr", "Coher", "CF / ICR", "CV/Holdout", "Fit Note")
	for _, r := range rows {
		coh := optimizer.ComputeCoherenceScore(r.Params)
		rat := optimizer.DiscoverEmergentClinicalRatiosWithBasal(weight, basalUHr, r.Params)
		fmt.Printf("%-21s | %5.2fx | %7.4f | %7.4f | %7.4f | %5.4f(fix) | %7.4f | %7.4f | %7.4f | %3.0f   | %4.1f / 1:%4.1f | %-20s | %s\n",
			r.Label, r.FatBrake,
			r.Params[0], r.Params[1], r.Params[2], r.Params[3], r.Params[16], r.Params[14], r.Params[18],
			coh.Score, rat.DiscoveredCF, rat.DiscoveredICR, r.CVOrHoldout, r.AllFitNote)
	}

	// Run exact stratified replay from replay_2lever_test.go for each parameter set
	evalResults := make([]replay2LeverResult, len(rows))
	for i, r := range rows {
		kind := "custom"
		if i == 0 {
			kind = "baseline"
		}
		evalResults[i] = run2LeverCandidate(ds, replay2LeverConfig{
			Name:          r.Label,
			FatBrakeScale: r.FatBrake,
			Lever2Kind:    kind,
			Lever2Scale:   1.0,
			CustomParams:  r.Params,
		}, true)
	}

	baseRes := evalResults[0]
	baseHDPooled, _, _ := combineHorizonStats(baseRes.HighDynHorizon).metrics()
	baseNormPooled, _, _ := combineHorizonStats(baseRes.BaselineHorizon).metrics()

	fmt.Println("\n=== STRATIFIED REPLAY COMPARISON (EXACT replay_2lever_test.go EVALUATION) ===")
	for _, res := range evalResults {
		hdR, _, _ := combineHorizonStats(res.HighDynHorizon).metrics()
		noR, _, _ := combineHorizonStats(res.BaselineHorizon).metrics()
		lgRmse, _, lgAll := res.EnKFLargeBolusAll.metrics()
		_, _, lgEarly := res.EnKFLargeEarly.metrics()
		_, _, lgLate := res.EnKFLargeMidLate.metrics()
		fmt.Printf("\n[%s] (FatBrake=%.2fx) | HD_RMSE=%.2f (%+.2f) | NormRMSE=%.2f (%+.2f)\n",
			res.Cfg.Name, res.Cfg.FatBrakeScale, hdR, hdR-baseHDPooled, noR, noR-baseNormPooled)
		fmt.Printf("  High-Dynamic Open-Loop : %s\n", fmtBucketHorizonSummary(res.HighDynHorizon))
		fmt.Printf("  Baseline/Norm Open-Loop: %s\n", fmtBucketHorizonSummary(res.BaselineHorizon))
		fmt.Printf("  EnKF Large (>8U) Resid : all(n=%d)=%+.1f (RMSE=%.1f) | 0-90m(n=%d)=%+.1f | 90-240m(n=%d)=%+.1f\n",
			res.EnKFLargeBolusAll.Count, lgAll, lgRmse,
			res.EnKFLargeEarly.Count, lgEarly,
			res.EnKFLargeMidLate.Count, lgLate)
		fmt.Printf("  High-Fat Early Surge   : %d/%d windows (0-90m) | Dec7 Pizza Pre-Rescue(0-95m) PeakNet=%+.3f (surge=%v) | Dec7 Sushi(0-90m) PeakNet=%+.3f (surge=%v)\n",
			res.HighFatSurgeWindows, res.HighFatTotalWindows,
			res.Dec7PizzaPreRescuePeakNet, res.Dec7PizzaPreRescueSurge,
			res.Dec7SushiPeakEarlyNet, res.Dec7SushiEarlySurge)
	}

	// Print Dec 7 Pizza Window Replay (80 -> 57 -> 77 -> 65 -> 97 -> 275) across all 5 models
	fmt.Println("\n=== DEC 7 PIZZA WINDOW REPLAY (80 -> 57 -> 77 -> 65 -> 97 -> 275): CHAMPION vs DRY-RUN MAP FITS ===")
	var pizzaReadings []rawBGEvent
	for _, b := range ds.BGs {
		u := b.ts.UTC()
		if !u.Before(ds.PizzaAnchor215.Add(-time.Minute)) && !u.After(ds.PizzaEndUTC) {
			pizzaReadings = append(pizzaReadings, b)
		}
	}

	fmt.Println("\n-- Causal EnKF Priors (Pred / Residual = Actual - Prior) & 21:39 CST BG=81 Open-Loop --")
	fmt.Printf("%-16s | %4s | %-13s | %-13s | %-13s | %-13s | %-13s | %-10s | %-10s | %-10s\n",
		"Local Time", "Act", "ChampEnKF(R)", "Prod1.25(R)", "Prod1.50(R)", "Rec1.25(R)", "Rec1.50(R)", "ChampOL81", "Prod1.50OL", "Rec1.50OL")
	for _, b := range pizzaReadings {
		u := b.ts.UTC()
		var enStr [5]string
		for k, er := range evalResults {
			cp := er.PizzaEnKFTrace[u.Unix()]
			enStr[k] = fmt.Sprintf("%5.1f(%+5.1f)", cp.EnKFPrior, b.value-cp.EnKFPrior)
		}
		olChamp, okC := interpCheckpointOpenLoop(evalResults[0].PizzaOpenLoop, u)
		olP150, okP := interpCheckpointOpenLoop(evalResults[2].PizzaOpenLoop, u)
		olR150, okR := interpCheckpointOpenLoop(evalResults[4].PizzaOpenLoop, u)
		fmtStr := func(v float64, ok bool) string {
			if !ok {
				return "    --"
			}
			return fmt.Sprintf("%10.1f", v)
		}
		fmt.Printf("%-16s | %4.0f | %-13s | %-13s | %-13s | %-13s | %-13s | %s | %s | %s\n",
			u.Local().Format("2006-01-02 15:04"), b.value,
			enStr[0], enStr[1], enStr[2], enStr[3], enStr[4],
			fmtStr(olChamp, okC), fmtStr(olP150, okP), fmtStr(olR150, okR))
	}

	fmt.Println("\n-- Open-Loop Rollout from Pre-Pizza Anchor (20:15 CST BG=204) --")
	fmt.Printf("%-16s | %4s | %-11s | %-11s | %-11s | %-11s | %-11s\n",
		"Local Time", "Act", "Champ(R)", "Prod1.25(R)", "Prod1.50(R)", "Rec1.25(R)", "Rec1.50(R)")
	for _, b := range pizzaReadings {
		u := b.ts.UTC()
		if u.Equal(ds.PizzaAnchor215) {
			continue
		}
		var olStr [5]string
		anyOK := false
		for k, er := range evalResults {
			v, ok := interpCheckpointOpenLoop(er.PizzaOpenPre, u)
			if ok {
				anyOK = true
				olStr[k] = fmt.Sprintf("%5.1f(%+5.1f)", v, b.value-v)
			} else {
				olStr[k] = "    --"
			}
		}
		if anyOK {
			fmt.Printf("%-16s | %4.0f | %-11s | %-11s | %-11s | %-11s | %-11s\n",
				u.Local().Format("2006-01-02 15:04"), b.value,
				olStr[0], olStr[1], olStr[2], olStr[3], olStr[4])
		}
	}
}

func measureClamp5UTiming(weight, basalUHr float64, params []float64) (tMaxI, tMaxUid float64) {
	m := stubbington.NewStubbingtonModel(weight, 110.0, basalUHr, 360.0)
	m.ApplyTuning(params)
	m.EnableAutoBasal = false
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

type dec8MorningTrace struct {
	AnchorTS      time.Time
	AnchorBG      float64
	TargetTS      time.Time
	TargetBG      float64
	TargetEnKF    float64
	TargetOL      float64
	Rollout       []rolloutPoint
}

func replayDec8MorningCorrection(ds *replayDataset, params []float64, fatBrakeScale float64) dec8MorningTrace {
	var out dec8MorningTrace
	candParams := make([]float64, len(params))
	copy(candParams, params)

	firstObs := ds.BGs[ds.FirstObsIdx]
	firstSrc := normalizeBacktestBGSource(firstObs.source, "cgm")
	enkf := filter.NewEnKF(ds.WeightKg, ds.Steps[0].BasalRateUHr, ds.Steps[0].TimeSinceMeal, firstObs.value, candParams, firstSrc == "cgm")
	for _, sm := range enkf.Models {
		sm.Gut.FatBrakeScale = fatBrakeScale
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

	// Dec 8 09:58:59 CST = 15:58:59Z, Dec 8 11:32:12 CST = 17:32:12Z
	anchorRef := time.Date(2026, 12, 8, 15, 58, 59, 0, time.UTC)
	targetRef := time.Date(2026, 12, 8, 17, 32, 12, 0, time.UTC)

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

		for bgPtr < len(ds.BGs) && ds.BGs[bgPtr].ts.UTC().Before(tEnd) {
			obs := ds.BGs[bgPtr]
			bgPtr++
			obsTS := obs.ts.UTC()
			src := normalizeBacktestBGSource(obs.source, "cgm")
			badCGM := src == "cgm" && IsTimestampExcludedByReasons(obsTS, ds.Exclusions, "bad_sensor")
			var diag filter.ObservationDiagnostics
			if !badCGM {
				diag = enkf.AssimilateObservationWithContext(obs.value, src, filter.ObservationContext{ObsTime: obsTS})
			}

			if math.Abs(obsTS.Sub(anchorRef).Minutes()) <= 5.0 {
				out.AnchorTS = obsTS
				out.AnchorBG = obs.value
				post := enkf.PosteriorMeanModel()
				// Roll out 185m (37 steps) through 13:05 CST, extending basal-only beyond ds.Steps end.
				clone := post.Clone().(*stubbington.StubbingtonModel)
				scratch := solver.NewScratchBuffer(stubbington.NumStates)
				cp0, ip0 := ExtractFluxRatesMgDlMin(clone)
				fp0 := MakeFluxPoint(tEnd, 0, cp0, ip0)
				out.Rollout = append(out.Rollout, rolloutPoint{
					ts: tEnd, plasmaBG: clone.GetPlasmaBG(), cgmBG: clone.GetBG(),
					carbPull: fp0.CarbPullMgDlMin, insulinPull: fp0.InsulinPullMgDlMin,
					netFlux: fp0.NetFluxMgDlMin, leader: classifyFluxLeader(fp0.NetFluxMgDlMin),
				})
				mIdx := medIdx
				lastBasal := ds.Steps[i].BasalRateUHr
				for k := 1; k <= 37; k++ {
					idx := i + k
					stepTime := t.Add(time.Duration(k*5) * time.Minute)
					stepEnd := stepTime.Add(5 * time.Minute)
					var st mpc.TimeStep
					if idx < len(ds.Steps) {
						st = ds.Steps[idx]
						if st.BasalRateUHr > 0 {
							lastBasal = st.BasalRateUHr
						}
					} else {
						st = mpc.TimeStep{BasalRateUHr: lastBasal}
					}
					for mIdx < len(ds.MedDoses) {
						dt, err := parseFlexibleTimestamp(ds.MedDoses[mIdx].Timestamp)
						if err != nil || dt.Before(stepTime) {
							mIdx++
							continue
						}
						if dt.Before(stepEnd) {
							clone.AddStimulantDose(ds.MedDoses[mIdx].DoseMg, ds.MedDoses[mIdx].Medication == "adderall_xr")
							mIdx++
						} else {
							break
						}
					}
					stepModelOpenLoop5Min(clone, st, stepTime, scratch)
					cp, ip := ExtractFluxRatesMgDlMin(clone)
					fp := MakeFluxPoint(stepEnd, 0, cp, ip)
					out.Rollout = append(out.Rollout, rolloutPoint{
						ts: stepEnd, plasmaBG: clone.GetPlasmaBG(), cgmBG: clone.GetBG(),
						carbPull: fp.CarbPullMgDlMin, insulinPull: fp.InsulinPullMgDlMin,
						netFlux: fp.NetFluxMgDlMin, leader: classifyFluxLeader(fp.NetFluxMgDlMin),
					})
				}
			}

			if math.Abs(obsTS.Sub(targetRef).Minutes()) <= 5.0 {
				out.TargetTS = obsTS
				out.TargetBG = obs.value
				out.TargetEnKF = diag.PriorMean
				if olVal, ok := interpRolloutBG(out.Rollout, obsTS, src == "fingerstick"); ok {
					out.TargetOL = olVal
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
	return out
}

func TestFiaspKineticsReplayVerification(t *testing.T) {
	dbPath := strings.TrimSpace(os.Getenv("REPLAY_2LEVER_DB"))
	if dbPath == "" {
		t.Skip("set REPLAY_2LEVER_DB=/path/to/betadaemon.db to run read-only Fiasp kinetics replay")
	}

	absPath, err := filepath.Abs(dbPath)
	if err != nil {
		t.Fatalf("filepath.Abs(%q): %v", dbPath, err)
	}
	beforeStat, err := os.Stat(absPath)
	if err != nil {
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

	ds, err := loadReplayDatasetReadOnly(absPath, 21)
	if err != nil {
		t.Fatalf("loadReplayDatasetReadOnly: %v", err)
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

	makeSeedParams := func(ktr float64) []float64 {
		p := make([]float64, len(ds.ChampParams))
		copy(p, ds.ChampParams)
		p[0] = 1.0881 // ISM
		p[1] = 1.0125 // GER
		p[2] = 1.0308 // EGP
		p[3] = 1.0000 // IAS
		p[16] = ktr
		return p
	}

	cfgs := []struct {
		Label  string
		Params []float64
	}{
		{"Seeded @ Ktr=1.00 (Neutral)", makeSeedParams(1.0000)},
		{"Seeded @ Ktr=0.9230", makeSeedParams(0.9230)},
	}

	fmt.Println("\n=== FIASP KINETICS CLAMP & EMERGENT CLINICAL RATIOS (DefaultFatBrake=1.50x) ===")
	fmt.Printf("%-26s | %7s | %8s | %8s | %8s | %6s | %s\n",
		"Config", "KtrMult", "t_max(I)", "t_maxUid", "PeakAct", "CF/ICR", "Coherence")
	for _, c := range cfgs {
		tI, tU := measureClamp5UTiming(ds.WeightKg, basalUHr, c.Params)
		rat := optimizer.DiscoverEmergentClinicalRatiosWithBasal(ds.WeightKg, basalUHr, c.Params)
		coh := optimizer.ComputeCoherenceScore(c.Params)
		fmt.Printf("%-26s | %7.4f | %6.1f m | %6.1f m | %6d m | %4.1f/1:%.1f | %.0f\n",
			c.Label, c.Params[16], tI, tU, rat.PeakActionMin, rat.DiscoveredCF, rat.DiscoveredICR, coh.Score)
	}

	fmt.Println("\n=== STRATIFIED 21-DAY REPLAY COMPARISON (READ-ONLY) ===")
	traces := make([]dec8MorningTrace, len(cfgs))
	for idx, c := range cfgs {
		res := run2LeverCandidate(ds, replay2LeverConfig{
			Name:          c.Label,
			FatBrakeScale: stubbington.DefaultFatBrakeScale,
			Lever2Kind:    "custom",
			Lever2Scale:   1.0,
			CustomParams:  c.Params,
		}, false)
		hdR, hdM, hdS := combineHorizonStats(res.HighDynHorizon).metrics()
		noR, noM, noS := combineHorizonStats(res.BaselineHorizon).metrics()
		lgR, lgM, lgS := res.EnKFLargeBolusAll.metrics()
		_, _, lgEarly := res.EnKFLargeEarly.metrics()
		_, _, lgLate := res.EnKFLargeMidLate.metrics()

		fmt.Printf("\n[%s] (FatBrake=%.2fx) | HighDyn(n=%d): RMSE=%.2f MAE=%.2f Signed=%+.2f | Norm(n=%d): RMSE=%.2f MAE=%.2f Signed=%+.2f\n",
			c.Label, stubbington.DefaultFatBrakeScale,
			combineHorizonStats(res.HighDynHorizon).Count, hdR, hdM, hdS,
			combineHorizonStats(res.BaselineHorizon).Count, noR, noM, noS)
		fmt.Printf("  High-Dynamic Open-Loop : %s\n", fmtBucketHorizonSummary(res.HighDynHorizon))
		fmt.Printf("  Baseline/Norm Open-Loop: %s\n", fmtBucketHorizonSummary(res.BaselineHorizon))
		fmt.Printf("  EnKF Large (>8U) Resid : all(n=%d)=%+.1f (RMSE=%.1f, MAE=%.1f) | 0-90m(n=%d)=%+.1f | 90-240m(n=%d)=%+.1f\n",
			res.EnKFLargeBolusAll.Count, lgS, lgR, lgM,
			res.EnKFLargeEarly.Count, lgEarly,
			res.EnKFLargeMidLate.Count, lgLate)
		fmt.Printf("  High-Fat Early Surge   : %d/%d windows (0-90m)\n", res.HighFatSurgeWindows, res.HighFatTotalWindows)

		traces[idx] = replayDec8MorningCorrection(ds, c.Params, stubbington.DefaultFatBrakeScale)
	}

	fmt.Println("\n=== DEC 8 MORNING CORRECTION REPLAY (09:58 AM 275 + 4.9U rapid -> 10:33 Coffee 4.8g C -> 11:32 AM 164) ===")
	for idx, c := range cfgs {
		tr := traces[idx]
		fmt.Printf("\n[%s] Anchor %s=%.0f | Target %s=%.0f -> OpenLoop=%.1f (resid %+.1f) | Causal EnKFPrior=%.1f (resid %+.1f)\n",
			c.Label,
			tr.AnchorTS.Local().Format("15:04"), tr.AnchorBG,
			tr.TargetTS.Local().Format("15:04"), tr.TargetBG,
			tr.TargetOL, tr.TargetBG-tr.TargetOL,
			tr.TargetEnKF, tr.TargetBG-tr.TargetEnKF)
	}

	fmt.Println("\n-- Open-Loop Checkpoints from 09:58 CST (275 mg/dL + 4.9U rapid) through 13:00 CST --")
	fmt.Printf("%-16s | %6s | %-11s | %-21s | %-11s | %-21s\n",
		"Local Time", "Actual", "Ktr1.00_BG", "Ktr1.00_Flux(C/I/Net)", "Ktr0.923_BG", "Ktr0.923_Flux(C/I/Net)")
	r0, r1 := traces[0].Rollout, traces[1].Rollout
	for k := 0; k < len(r0) && k < len(r1); k += 3 {
		pt0, pt1 := r0[k], r1[k]
		actStr := "    --"
		if math.Abs(pt0.ts.Sub(traces[0].AnchorTS).Minutes()) <= 2.5 {
			actStr = fmt.Sprintf("%6.0f", traces[0].AnchorBG)
		} else if math.Abs(pt0.ts.Sub(traces[0].TargetTS).Minutes()) <= 2.5 {
			actStr = fmt.Sprintf("%6.0f", traces[0].TargetBG)
		}
		fmt.Printf("%-16s | %s | %11.1f | %.2f/%.2f/%+5.2f(%-7s) | %11.1f | %.2f/%.2f/%+5.2f(%-7s)\n",
			pt0.ts.Local().Format("2006-01-02 15:04"), actStr,
			pt0.plasmaBG, pt0.carbPull, pt0.insulinPull, pt0.netFlux, pt0.leader,
			pt1.plasmaBG, pt1.carbPull, pt1.insulinPull, pt1.netFlux, pt1.leader)
	}
}
