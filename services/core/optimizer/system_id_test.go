package optimizer

import (
	"math"
	"testing"
	"time"

	"betadaemon/core/mpc"
)

func TestSystemIdPipeline(t *testing.T) {
	// Generate a physically consistent high-sensitivity CGM timeline (ISM=1.45, EGP=0.90)
	// and verify RunSystemIdPipeline discovers high IS on walk-forward holdout.
	history := generateSyntheticTimeline(72, []float64{1.45, 1.0, 0.90, 1.0}, false, 3.0, 303)

	weight := 81.87
	currentChampion := DefaultStubbingtonParams()

	// Run Pipeline
	promoted, newParams, champRMSE, chalRMSE := RunSystemIdPipeline(weight, history, currentChampion, nil)

	if !promoted {
		t.Errorf("Expected Challenger to be promoted! (champ=%.2f, chal=%.2f)", champRMSE, chalRMSE)
	}

	if chalRMSE >= champRMSE {
		t.Errorf("Expected Challenger RMSE (%.2f) to be lower than Champion RMSE (%.2f)", chalRMSE, champRMSE)
	}

	// We expect IS (p[0]) to increase above 1.0
	if newParams[0] <= 1.0 {
		t.Errorf("Expected Insulin Sensitivity parameter to increase above 1.0, got %.2f", newParams[0])
	}

	// We expect EGP (p[2]) to stay stable or decrease
	if newParams[2] > 1.15 {
		t.Errorf("Expected EGP parameter to stay stable or decrease, got %.2f", newParams[2])
	}
}

func TestDiscoverEmergentClinicalRatios(t *testing.T) {
	base := DefaultStubbingtonParams()
	r1 := DiscoverEmergentClinicalRatios(81.87, base)
	t.Logf("Neutral (ISM=1.00x) discovered ratios: CF=%.1f mg/dL/U, ICR=1:%.1fg, PeakAction=%d min",
		r1.DiscoveredCF, r1.DiscoveredICR, r1.PeakActionMin)

	// Arm 3a clinical Fiasp timing: CF is measured as the 5h-window BG drop of a
	// 1U bolus; with clinically slower absorption (t_max(I) ≈ 44.5 min) more
	// insulin action extends beyond the measurement window, lowering discovered CF.
	if r1.DiscoveredCF < 15.0 || r1.DiscoveredCF > 35.0 {
		t.Errorf("expected neutral DiscoveredCF in [15, 35] mg/dL/U, got %.1f", r1.DiscoveredCF)
	}
	if r1.DiscoveredICR < 7.0 || r1.DiscoveredICR > 12.0 {
		t.Errorf("expected neutral DiscoveredICR in [7.0, 12.0] g/U, got 1:%.1fg", r1.DiscoveredICR)
	}
	ratio := r1.DiscoveredCF / r1.DiscoveredICR
	if ratio < 2.0 || ratio > 5.0 {
		t.Errorf("expected CF/ICR ratio in [2.0, 5.0] mg/dL/g, got %.2f (CF=%.1f, ICR=1:%.1f)",
			ratio, r1.DiscoveredCF, r1.DiscoveredICR)
	}

	highISM := DefaultStubbingtonParams()
	highISM[0] = 2.0
	r2 := DiscoverEmergentClinicalRatios(81.87, highISM)

	if r2.DiscoveredCF <= r1.DiscoveredCF {
		t.Errorf("expected ISM=2.0 to yield higher DiscoveredCF than ISM=1.0: r2=%.1f vs r1=%.1f",
			r2.DiscoveredCF, r1.DiscoveredCF)
	}
	if r2.DiscoveredICR <= r1.DiscoveredICR {
		t.Errorf("expected ISM=2.0 to yield higher DiscoveredICR than ISM=1.0: r2=%.1f vs r1=%.1f",
			r2.DiscoveredICR, r1.DiscoveredICR)
	}
	if r1.PeakActionMin < 48 || r1.PeakActionMin > 58 {
		t.Errorf("expected PeakActionMin (net Uid / clinical GIR peak) in [48, 58], got %d min", r1.PeakActionMin)
	}
}

func TestMultiWindowSystemIdPipelineAndMAPFloor(t *testing.T) {
	// Even with thousands of CGM points, lambda stays anchored >= 0.50
	extreme := []float64{2.5, 1.0, 1.5, 1.0}
	penSparse := ComputeMAPPenalty(extreme, 20)
	penDense := ComputeMAPPenalty(extreme, 2000)
	if penDense < 0.50*10.0 {
		t.Errorf("expected MAP penalty floor >= 0.50 on dense obs, got %.2f (sparse=%.2f)", penDense, penSparse)
	}

	// Build 9 synthetic 12h windows (6h context + 6h eval) from true ISM=1.40, EGP=0.88
	full := generateSyntheticTimeline(108, []float64{1.40, 1.0, 0.88, 1.0}, false, 2.0, 77)
	var windows []CalibrationWindow
	for i := 0; i < 9; i++ {
		start := i * 144
		if start+144 > len(full) {
			break
		}
		windows = append(windows, CalibrationWindow{
			Context: full[start : start+72],
			Eval:    full[start+72 : start+144],
		})
	}
	if len(windows) < 6 {
		t.Fatalf("expected >=6 synthetic windows, got %d", len(windows))
	}

	promoted, fitted, champRMSE, chalRMSE := RunMultiWindowSystemIdPipeline(81.87, windows, DefaultStubbingtonParams(), nil)
	if !promoted {
		t.Errorf("expected multi-window promotion: champ=%.2f, chal=%.2f", champRMSE, chalRMSE)
	}
	if chalRMSE >= champRMSE {
		t.Errorf("expected challenger RMSE (%.2f) < champion RMSE (%.2f)", chalRMSE, champRMSE)
	}
	if fitted[0] <= 1.10 || fitted[0] > 2.0 {
		t.Errorf("expected recovered ISM in (1.10, 2.00], got %.2f", fitted[0])
	}
}

func TestMultiWindowSystemIdFiltersOverlappingExclusions(t *testing.T) {
	// Generate 11 x 12h windows = 132 hours from true ISM=1.40, EGP=0.88.
	full := generateSyntheticTimeline(132, []float64{1.40, 1.0, 0.88, 1.0}, false, 2.0, 99)
	var windows []CalibrationWindow
	for i := 0; i < 11; i++ {
		start := i * 144
		if start+144 > len(full) {
			break
		}
		ctx := append([]mpc.TimeStep(nil), full[start:start+72]...)
		eval := append([]mpc.TimeStep(nil), full[start+72:start+144]...)
		windows = append(windows, CalibrationWindow{Context: ctx, Eval: eval})
	}
	if len(windows) != 11 {
		t.Fatalf("expected 11 windows, got %d", len(windows))
	}

	// Corrupt windows 1 and 4 (e.g. severe site leak spikes +250 mg/dL)
	for _, badIdx := range []int{1, 4} {
		for j := range windows[badIdx].Eval {
			if windows[badIdx].Eval[j].HasBG {
				windows[badIdx].Eval[j].BGError += 250.0
			}
		}
	}

	// Exclusion intervals covering windows[1] (partial overlap on eval) and windows[4] (full overlap).
	w1Start, w1End, ok1 := CalibrationWindowBounds(windows[1])
	w4Start, w4End, ok4 := CalibrationWindowBounds(windows[4])
	if !ok1 || !ok4 {
		t.Fatalf("expected valid window bounds")
	}
	exclusions := []ExclusionInterval{
		{Start: w1Start.Add(7 * time.Hour), End: w1End.Add(-1 * time.Hour), Reason: "site_leak"},
		{Start: w4Start, End: w4End, Reason: "occlusion"},
		// Adjacent boundary touching w0 end must NOT exclude w0 (half-open overlap).
		{Start: w1Start.Add(-10 * time.Minute), End: w1Start, Reason: "bad_sensor"},
	}

	// Note: windows[0] ends right at w1Start, so adjacent exclusion [w1Start-10m, w1Start] overlaps w0's last 10m;
	// test pure adjacent non-overlap directly with an interval starting exactly at w0End.
	w0Start, w0End, ok0 := CalibrationWindowBounds(windows[0])
	if !ok0 {
		t.Fatalf("expected valid bounds for window 0")
	}
	if WindowOverlapsExclusions(windows[0], []ExclusionInterval{{Start: w0End, End: w0End.Add(time.Hour), Reason: "site_leak"}}) {
		t.Errorf("adjacent interval starting at w0End should not overlap w0")
	}
	if !WindowOverlapsExclusions(windows[0], []ExclusionInterval{{Start: w0Start.Add(time.Hour), End: w0Start.Add(2 * time.Hour), Reason: "site_leak"}}) {
		t.Errorf("interior interval should overlap w0")
	}

	// Filter only the two corrupted windows.
	cleanExcl := exclusions[:2]
	filtered := FilterExcludedCalibrationWindows(windows, cleanExcl)
	if len(filtered) != 9 {
		t.Fatalf("expected 9 windows after filtering 2 excluded windows, got %d", len(filtered))
	}

	promoted, fitted, champRMSE, chalRMSE := RunMultiWindowSystemIdPipeline(81.87, windows, DefaultStubbingtonParams(), nil, cleanExcl...)
	if !promoted {
		t.Errorf("expected promotion when corrupted windows are excluded (champ=%.2f, chal=%.2f)", champRMSE, chalRMSE)
	}
	if chalRMSE >= 25.0 {
		t.Errorf("expected clean holdout RMSE < 25 mg/dL after excluding corrupted windows, got %.2f", chalRMSE)
	}
	if fitted[0] <= 1.10 || fitted[0] > 2.0 {
		t.Errorf("expected recovered ISM in (1.10, 2.00], got %.2f", fitted[0])
	}

	// When exclusions leave < 6 windows, pipeline must abort safely without promoting.
	var manyExcl []ExclusionInterval
	for i := 0; i < 6; i++ {
		s, e, _ := CalibrationWindowBounds(windows[i])
		manyExcl = append(manyExcl, ExclusionInterval{Start: s, End: e, Reason: "site_leak"})
	}
	promotedFew, _, _, _ := RunMultiWindowSystemIdPipeline(81.87, windows, DefaultStubbingtonParams(), nil, manyExcl...)
	if promotedFew {
		t.Errorf("expected no promotion when fewer than 6 non-excluded windows remain")
	}
}

func TestDerivativeLossPenalizesOverDampedFlatTrajectory(t *testing.T) {
	// 25 steps (2h at 5-min resolution): sharp post-meal peak (110 -> 250 -> 115 mg/dL)
	actual := []float64{
		110, 118, 132, 152, 178, 206, 230, 246, 250, 242,
		226, 206, 186, 168, 152, 140, 131, 125, 121, 118,
		116, 115, 115, 115, 115,
	}

	var sum float64
	for _, v := range actual {
		sum += v
	}
	meanVal := sum / float64(len(actual))

	flatPred := make([]float64, len(actual))
	for i := range flatPred {
		flatPred[i] = meanVal
	}

	flatTotal, flatRMSE, flatRateMAE, flatObs := ComputeMAPObjectiveLoss(flatPred, actual, DerivativeLossWeight)
	if flatObs != len(actual) {
		t.Fatalf("expected %d observations, got %d", len(actual), flatObs)
	}
	if flatRateMAE <= 1.0 {
		t.Fatalf("expected over-damped flat prediction to have large 15m rate MAE (>1.0 mg/dL/min), got %.3f", flatRateMAE)
	}

	// Construct a swing-matched trajectory shifted up by flatRMSE + 1.0 so its point RMSE
	// is slightly WORSE than flatPred, while its 15-min dG/dt matches actual exactly.
	swingPred := make([]float64, len(actual))
	for i, v := range actual {
		swingPred[i] = v + flatRMSE + 1.0
	}

	swingTotal, swingRMSE, swingRateMAE, _ := ComputeMAPObjectiveLoss(swingPred, actual, DerivativeLossWeight)
	if swingRMSE <= flatRMSE {
		t.Fatalf("expected swingPred RMSE (%.2f) > flatPred RMSE (%.2f) by construction", swingRMSE, flatRMSE)
	}
	if swingRateMAE > 1e-9 {
		t.Fatalf("expected swing-matched rate MAE ~0, got %.6f", swingRateMAE)
	}
	if flatTotal <= swingTotal {
		t.Errorf("expected derivative loss to penalize flat trajectory over swing-matched trajectory: flatTotal=%.2f (RMSE=%.2f, rateMAE=%.3f) <= swingTotal=%.2f (RMSE=%.2f, rateMAE=%.3f)",
			flatTotal, flatRMSE, flatRateMAE, swingTotal, swingRMSE, swingRateMAE)
	}

	// Sparse observations (>15 min apart, 0 in between) must yield zero 15-min rate pairs and pure RMSE.
	sparseActual := make([]float64, len(actual))
	for i := 0; i < len(actual); i += 6 {
		sparseActual[i] = actual[i]
	}
	rateMAE, pairs := ComputeDerivativeMAE15m(flatPred, sparseActual)
	if pairs != 0 || rateMAE != 0 {
		t.Errorf("expected 0 derivative pairs on >15m sparse observations, got pairs=%d rateMAE=%.4f", pairs, rateMAE)
	}
	sparseTotal, sparseRMSE, _, sparseObs := ComputeMAPObjectiveLoss(flatPred, sparseActual, DerivativeLossWeight)
	sparseZeroDeriv, _, _, _ := ComputeMAPObjectiveLoss(flatPred, sparseActual, 0.0)
	if sparseObs != 5 || math.Abs(sparseTotal-sparseZeroDeriv) > 1e-9 {
		t.Errorf("expected sparse totalLoss == zero-deriv Huber RMSE (%.2f == %.2f, obs=%d)", sparseTotal, sparseZeroDeriv, sparseObs)
	}
	if sparseTotal >= sparseRMSE {
		t.Errorf("expected point-level Huber loss to damp >%.0f mg/dL sparse errors below raw RMSE: huber=%.2f >= rmse=%.2f",
			MAPHuberDelta, sparseTotal, sparseRMSE)
	}
}

func TestDiscoverEmergentClinicalRatiosWithBasal(t *testing.T) {
	base := DefaultStubbingtonParams()
	r := DiscoverEmergentClinicalRatiosWithBasal(81.87, 1.12, base)
	t.Logf("Custom basal 1.12 U/hr: CF=%.1f mg/dL/U, ICR=1:%.1fg, PeakAction=%d min",
		r.DiscoveredCF, r.DiscoveredICR, r.PeakActionMin)
	// Clinical Fiasp GIR timing under SubQ-2b (60% fast monomer): PeakActionMin
	// tracks net insulin-mediated disposal (Uid) peak in [48, 58] min at KtrMult=1.00.
	if r.PeakActionMin < 48 || r.PeakActionMin > 58 {
		t.Errorf("expected PeakActionMin (net Uid) in [48, 58], got %d min", r.PeakActionMin)
	}
	if r.DiscoveredCF <= 15.0 || r.DiscoveredICR <= 5.0 {
		t.Errorf("unexpected custom-basal ratios: CF=%.1f ICR=%.1f", r.DiscoveredCF, r.DiscoveredICR)
	}
}

func TestMultiWindowPipeline4DFallbackOnSmallStimSet(t *testing.T) {
	full := generateSyntheticTimeline(108, []float64{1.25, 1.0, 0.90, 1.0}, false, 2.0, 99)
	var windows []CalibrationWindow
	for i := 0; i < 9; i++ {
		start := i * 144
		if start+144 > len(full) {
			break
		}
		windows = append(windows, CalibrationWindow{
			Context: full[start : start+72],
			Eval:    full[start+72 : start+144],
		})
	}
	champ := DefaultStubbingtonParams()
	champ[14] = 0.21
	champ[18] = 0.17
	meds := []MedicationDose{{
		ID: 1, Timestamp: windows[0].Eval[0].Timestamp, Medication: "adderall_xr", DoseMg: 20.0,
	}}

	_, fitted, _, _ := RunMultiWindowSystemIdPipeline(81.87, windows, champ, meds)
	if math.Abs(fitted[14]-0.21) > 1e-9 || math.Abs(fitted[18]-0.17) > 1e-9 {
		t.Errorf("expected 9-window single-stim fit to stay in 4D and preserve GSymp=0.21/GWithdraw=0.17, got %.4f/%.4f",
			fitted[14], fitted[18])
	}
}

func TestMAPCalibrationMasksActiveAlcoholWindows(t *testing.T) {
	base := DefaultStubbingtonParams()
	t0 := time.Date(2026, 12, 10, 18, 0, 0, 0, time.UTC)

	makeWindow := func(alcInContext, alcInEval float64, corruptEvalBG float64) CalibrationWindow {
		ctx := make([]mpc.TimeStep, 24)
		for i := range ctx {
			ts := t0.Add(time.Duration(i*5) * time.Minute)
			ctx[i] = mpc.TimeStep{
				Timestamp:     ts.Format(time.RFC3339),
				BGError:       110.0,
				HasBG:         true,
				BGSource:      "cgm",
				BasalRateUHr:  1.0,
				TimeSinceMeal: 360.0,
			}
			if i == 20 && alcInContext > 0 {
				ctx[i].AlcoholGrams = alcInContext
			}
		}
		eval := make([]mpc.TimeStep, 24)
		for i := range eval {
			ts := t0.Add(time.Duration((24+i)*5) * time.Minute)
			bg := 110.0
			if corruptEvalBG > 0 {
				bg = corruptEvalBG
			}
			eval[i] = mpc.TimeStep{
				Timestamp:     ts.Format(time.RFC3339),
				BGError:       bg,
				HasBG:         true,
				BGSource:      "cgm",
				BasalRateUHr:  1.0,
				TimeSinceMeal: 360.0,
			}
			if i == 2 && alcInEval > 0 {
				eval[i].AlcoholGrams = alcInEval
			}
		}
		return CalibrationWindow{Context: ctx, Eval: eval}
	}

	cleanWin := makeWindow(0, 0, 0)
	evalDrinkWin := makeWindow(0, 21.0, 250.0)
	ctxCarryoverWin := makeWindow(21.0, 0, 250.0)

	if WindowHasActiveAlcohol(cleanWin, 80.0) {
		t.Fatalf("clean window unexpectedly flagged as having active alcohol")
	}
	if !WindowHasActiveAlcohol(evalDrinkWin, 80.0) {
		t.Fatalf("eval-drink window not flagged by WindowHasActiveAlcohol")
	}
	if !WindowHasActiveAlcohol(ctxCarryoverWin, 80.0) {
		t.Fatalf("context-carryover drink window not flagged by WindowHasActiveAlcohol")
	}

	kept := FilterAlcoholCalibrationWindows([]CalibrationWindow{cleanWin, evalDrinkWin, ctxCarryoverWin}, 80.0)
	if len(kept) != 1 {
		t.Fatalf("FilterAlcoholCalibrationWindows kept %d windows, want 1", len(kept))
	}

	// EvaluateStubbingtonWindowsRMSE must mask individual steps where ActiveAlcoholGrams > 1.0g.
	rmseClean, obsClean := EvaluateStubbingtonWindowsRMSE(80.0, base, []CalibrationWindow{cleanWin}, nil, false)
	rmseAllMasked, obsAllMasked := EvaluateStubbingtonWindowsRMSE(80.0, base, []CalibrationWindow{ctxCarryoverWin}, nil, false)
	if obsClean == 0 {
		t.Fatalf("expected >0 observations in clean window")
	}
	// 21g at t=-20m before a 120m eval at 8g/hr stays > 1.0g for the full 120m eval -> all 24 steps masked.
	if obsAllMasked != 0 || rmseAllMasked != math.MaxFloat64 {
		t.Fatalf("expected all 24 eval steps masked for 21g carryover, got obs=%d rmse=%.2f", obsAllMasked, rmseAllMasked)
	}

	// Window where a 14g drink at ctx[12] (60m before eval) clears partway through eval:
	// at 8 g/hr (80 kg), active ethanol drops below 1.0 g at ~97.5m post-drink (eval step 7 -> 40m into eval).
	partialWin := makeWindow(0, 0, 0)
	partialWin.Context[12].AlcoholGrams = 14.0
	for i := 0; i < 7; i++ {
		partialWin.Eval[i].BGError = 250.0 // corrupted only while ActiveAlcoholGrams > 1.0 g
	}
	rmsePartial, obsPartial := EvaluateStubbingtonWindowsRMSE(80.0, base, []CalibrationWindow{partialWin}, nil, false)
	if obsPartial == 0 || obsPartial >= obsClean {
		t.Fatalf("expected partial active-alcohol masking: obsPartial=%d obsClean=%d", obsPartial, obsClean)
	}
	if rmsePartial > 25.0 || math.IsNaN(rmseClean) {
		t.Fatalf("unexpected masked RMSE (rmseClean=%.2f, rmsePartial=%.2f)", rmseClean, rmsePartial)
	}

	// EvaluateStubbingtonReplayLoss must also skip active-alcohol steps in flat span replay.
	spanWithAlcohol := append(append([]mpc.TimeStep{}, partialWin.Context...), partialWin.Eval...)
	lossMasked, spanObs := EvaluateStubbingtonReplayLoss(80.0, base, spanWithAlcohol, nil, false, 0)
	if spanObs >= len(spanWithAlcohol)-1 {
		t.Fatalf("expected span replay to mask active-alcohol steps: spanObs=%d total=%d", spanObs, len(spanWithAlcohol)-1)
	}
	if lossMasked > 25.0 {
		t.Fatalf("expected active-alcohol observations to be masked out of span loss, got %.2f", lossMasked)
	}
}

func TestExtendedWaveNotSuspendedByAutoBasal(t *testing.T) {
	base := DefaultStubbingtonParams()
	start := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)

	makeSpan := func(extUHr float64) []mpc.TimeStep {
		steps := make([]mpc.TimeStep, 36) // 3h at 5-min resolution
		for i := range steps {
			ts := start.Add(time.Duration(i*5) * time.Minute)
			wave := 0.0
			if i < 12 {
				wave = extUHr
			}
			steps[i] = mpc.TimeStep{
				Timestamp:          ts.Format(time.RFC3339),
				BGError:            68.0, // Below AutoBasal suspend threshold (<= 70 mg/dL)
				HasBG:              true,
				BasalRateUHr:       1.0,
				TimeSinceMeal:      360.0,
				ExtendedInsulinUHr: wave,
			}
		}
		return steps
	}

	var resNoWave, resWave []float64
	_, obs0 := evaluateStubbingtonSpanSE(81.87, base, makeSpan(0.0), nil, true, false, &resNoWave)
	_, obs1 := evaluateStubbingtonSpanSE(81.87, base, makeSpan(6.0), nil, true, false, &resWave)
	if obs0 == 0 || obs1 != obs0 || len(resNoWave) != len(resWave) {
		t.Fatalf("expected matching observation counts, got obs0=%d obs1=%d", obs0, obs1)
	}

	// diff = pred - actual, so resNoWave[last] - resWave[last] = predNoWave - predWave.
	drop := resNoWave[len(resNoWave)-1] - resWave[len(resWave)-1]
	if drop < 15.0 {
		t.Fatalf("autoBasal=true at BG=68: expected 6U/60m extended wave to NOT be suspended (drop >= 15 mg/dL), got %.2f (noWaveResid=%.1f, waveResid=%.1f)",
			drop, resNoWave[len(resNoWave)-1], resWave[len(resWave)-1])
	}
}

func TestApplyReplayStepAppliesCaffeineAndWakeTime(t *testing.T) {
	base := DefaultStubbingtonParams()
	start := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)

	makeSpan := func(cafMg float64, withWake bool) []mpc.TimeStep {
		steps := make([]mpc.TimeStep, 36) // 3h at 5-min resolution
		for i := range steps {
			ts := start.Add(time.Duration(i*5) * time.Minute)
			steps[i] = mpc.TimeStep{
				Timestamp:     ts.Format(time.RFC3339),
				BGError:       110.0,
				HasBG:         true,
				BasalRateUHr:  1.0,
				TimeSinceMeal: 360.0,
			}
			if i == 0 && cafMg > 0 {
				steps[i].CaffeineMg = cafMg
			}
			if withWake {
				steps[i].HasWakeTime = true
				steps[i].MinutesSinceWake = float64(10 + i*5)
			}
		}
		return steps
	}

	var resBase, resCaf, resWake []float64
	_, obs0 := evaluateStubbingtonSpanSE(81.87, base, makeSpan(0, false), nil, false, false, &resBase)
	_, obs1 := evaluateStubbingtonSpanSE(81.87, base, makeSpan(200.0, false), nil, false, false, &resCaf)
	_, obs2 := evaluateStubbingtonSpanSE(81.87, base, makeSpan(0, true), nil, false, false, &resWake)
	if obs0 == 0 || obs1 != obs0 || obs2 != obs0 {
		t.Fatalf("mismatched observation counts: base=%d caf=%d wake=%d", obs0, obs1, obs2)
	}

	baseEnd := resBase[len(resBase)-1]
	cafEnd := resCaf[len(resCaf)-1]
	wakeEnd := resWake[len(resWake)-1]
	if cafEnd-baseEnd <= 1.0 {
		t.Errorf("expected 200mg caffeine to raise 3h BG by >1.0 mg/dL: caf=%.2f base=%.2f (delta=%.2f)", cafEnd, baseEnd, cafEnd-baseEnd)
	}
	if wakeEnd-baseEnd <= 1.0 {
		t.Errorf("expected FOTF wake time to raise 3h BG by >1.0 mg/dL: wake=%.2f base=%.2f (delta=%.2f)", wakeEnd, baseEnd, wakeEnd-baseEnd)
	}
}

func TestCompositeCVScoreRejectsFlatMeanHuggingCandidate(t *testing.T) {
	// Actual oscillating BG curve (e.g., 150 +/- 80 mg/dL meal swings, 5-min steps).
	const n = 72
	actual := make([]float64, n)
	flat := make([]float64, n)
	tracker := make([]float64, n)
	for i := 0; i < n; i++ {
		actual[i] = 150.0 + 80.0*math.Sin(float64(i)*0.22)
		flat[i] = 150.0 // flat mean-hugging prediction (0 amplitude)
		// Tracks swings faithfully with a 1-step (5-min) phase lag and 95% amplitude.
		tracker[i] = 150.0 + 76.0*math.Sin(float64(i-1)*0.22)
	}

	flatScore, flatRMSE, flatRateMAE, _ := ComputeMAPObjectiveLoss(flat, actual, CVDerivativeLossWeight)
	trackScore, trackRMSE, trackRateMAE, _ := ComputeMAPObjectiveLoss(tracker, actual, CVDerivativeLossWeight)

	t.Logf("Flat: RMSE=%.2f rateMAE=%.3f score=%.2f | Tracker: RMSE=%.2f rateMAE=%.3f score=%.2f",
		flatRMSE, flatRateMAE, flatScore, trackRMSE, trackRateMAE, trackScore)

	// Confirm the tracking candidate clearly beats the flat mean-hugging candidate under composite CV scoring.
	if !ShouldPromote(flatScore, trackScore) {
		t.Fatalf("expected composite CV score to promote tracking candidate (%.2f) over flat candidate (%.2f)",
			trackScore, flatScore)
	}
	if ShouldPromote(trackScore, flatScore) {
		t.Fatalf("flat candidate (%.2f) must never promote over tracking candidate (%.2f)", flatScore, trackScore)
	}
}

func TestTightenedISMPriorPenalizesRunawayValues(t *testing.T) {
	mod := ExtractMAPParams([]float64{1.25, 1.0, 1.0, 1.0, 1.0, 1.0, 1.0, 1.0, 1.0, 1.0, 1.0, 1.0, 1.0, 1.0, 1.0, 1.0, 1.0})
	high := ExtractMAPParams([]float64{1.80, 1.0, 1.0, 1.0, 1.0, 1.0, 1.0, 1.0, 1.0, 1.0, 1.0, 1.0, 1.0, 1.0, 1.0, 1.0, 1.0})

	penMod := ComputeMAPPenalty(mod, 1440)
	penHigh := ComputeMAPPenalty(high, 1440)
	// With Sigma(ISM)=0.20 and lambda floor=0.50: z=4.0 -> 0.50*16 = 8.0 vs. z=1.25 -> 0.50*1.5625 = 0.78125.
	if penHigh < 7.5 {
		t.Errorf("expected strong MAP penalty (>=7.5) for ISM=1.80, got %.3f", penHigh)
	}
	if penHigh <= penMod*8.0 {
		t.Errorf("expected ISM=1.80 penalty (%.3f) to vastly exceed ISM=1.25 penalty (%.3f)", penHigh, penMod)
	}
	if MAPParamSpecs[0].Sigma > 0.20 {
		t.Errorf("expected tightened ISM Sigma <= 0.20, got %.2f", MAPParamSpecs[0].Sigma)
	}
	if MAPParamSpecs[1].Sigma > 0.15 {
		t.Errorf("expected tightened GER Sigma <= 0.15, got %.2f", MAPParamSpecs[1].Sigma)
	}
}

func TestBuildRollingCalibrationWindows(t *testing.T) {
	start := time.Date(2026, 12, 16, 0, 0, 0, 0, time.UTC)
	steps := make([]mpc.TimeStep, 1440) // 5 days at 5-min steps
	for i := range steps {
		steps[i] = mpc.TimeStep{
			Timestamp: start.Add(time.Duration(i*5) * time.Minute).Format(time.RFC3339),
			BGError:   120.0,
			HasBG:     true,
		}
	}
	// Blank out a full eval span so one window is skipped.
	for i := 36 + 72; i < 36+144; i++ {
		steps[i].HasBG = false
		steps[i].BGError = 0
	}

	wins := BuildRollingCalibrationWindows(steps, 36, 72, 72)
	// Expected positions: (1440 - 108)/72 + 1 = 19 candidate windows; blanking [108,180) empties window 1's eval and window 2's context -> 17.
	if len(wins) != 17 {
		t.Fatalf("got %d rolling windows, want 17", len(wins))
	}
	for idx, w := range wins {
		if len(w.Context) != 36 || len(w.Eval) != 72 {
			t.Errorf("window %d: got ctx=%d eval=%d, want 36/72", idx, len(w.Context), len(w.Eval))
		}
	}
}

func TestAmplitudeUnderPenaltyPenalizesCompression(t *testing.T) {
	const n = 24
	actual := make([]float64, n)
	compressed := make([]float64, n)
	tracked := make([]float64, n)
	flatActual := make([]float64, n)
	flatPred := make([]float64, n)
	for i := 0; i < n; i++ {
		sw := 60.0 * math.Sin(float64(i)*0.4)
		actual[i] = 150.0 + sw
		compressed[i] = 150.0 + 0.50*sw // ampRatio = 0.50 < 0.85
		tracked[i] = 150.0 + 0.90*sw    // ampRatio = 0.90 >= 0.85
		flatActual[i] = 150.0 + 5.0*math.Sin(float64(i)*0.4)
		flatPred[i] = 150.0
	}

	if pen := ComputeAmplitudeUnderPenalty(compressed, actual); pen <= 1.0 {
		t.Errorf("expected positive penalty (>1.0) for compressed curve, got %.3f", pen)
	}
	if pen := ComputeAmplitudeUnderPenalty(tracked, actual); pen != 0 {
		t.Errorf("expected 0 penalty for ampRatio=0.90 (>=0.85), got %.3f", pen)
	}
	if pen := ComputeAmplitudeUnderPenalty(flatPred, flatActual); pen != 0 {
		t.Errorf("expected 0 penalty for low-variability actual (SD<15), got %.3f", pen)
	}
	if pen := ComputeAmplitudeUnderPenalty(compressed[:4], actual[:4]); pen != 0 {
		t.Errorf("expected 0 penalty for sparse observations (<6), got %.3f", pen)
	}
}

func TestRobustMAPResistsOutlierWindow(t *testing.T) {
	// (a) SoftCapWindowLoss is identity at/below cap and strictly sublinear above cap.
	for _, x := range []float64{0, 25, MAPWindowLossSoftCap} {
		if got := SoftCapWindowLoss(x, MAPWindowLossSoftCap, MAPWindowLossSoftScale); got != x {
			t.Errorf("SoftCapWindowLoss(%.1f) = %.6f, want %.1f", x, got, x)
		}
	}
	hi1 := SoftCapWindowLoss(120, MAPWindowLossSoftCap, MAPWindowLossSoftScale)
	hi2 := SoftCapWindowLoss(180, MAPWindowLossSoftCap, MAPWindowLossSoftScale)
	if hi1 >= 120 || hi2 >= 180 || hi2 <= hi1 || (hi2-hi1) >= (180-120)*0.5 {
		t.Errorf("expected strictly increasing sublinear soft cap above %.0f: f(120)=%.2f f(180)=%.2f", MAPWindowLossSoftCap, hi1, hi2)
	}

	// (b) Point-level Huber equals RMSE inside +/-MAPHuberDelta and damps extreme outliers.
	cleanAct := []float64{100, 110, 120, 130, 140, 150, 160}
	cleanPred := []float64{110, 100, 135, 115, 150, 140, 170} // all |err| <= 15 <= 40
	cleanLoss, cleanRMSE, _, _ := ComputeMAPObjectiveLoss(cleanPred, cleanAct, 0.0)
	if math.Abs(cleanLoss-cleanRMSE) > 1e-9 {
		t.Errorf("expected exact RMSE equivalence when |err|<=%.0f: huber=%.6f rmse=%.6f", MAPHuberDelta, cleanLoss, cleanRMSE)
	}
	outPred := []float64{260, 270, 280, 290, 300, 310, 320} // +160 mg/dL bias
	outLoss, outRMSE, _, _ := ComputeMAPObjectiveLoss(outPred, cleanAct, 0.0)
	if outLoss >= outRMSE*0.75 {
		t.Errorf("expected Huber loss to strongly damp +160 mg/dL outlier: huber=%.2f vs rmse=%.2f", outLoss, outRMSE)
	}

	// (c) Multi-window fit with 7 clean baseline windows + 1 extreme +160 mg/dL outlier window.
	// Robust Huber + soft-capped window aggregation must keep ISM and GER near 1.0 and
	// drift strictly less than a raw pooled-L2 fit on the exact same windows.
	base := DefaultStubbingtonParams()
	windows := make([]CalibrationWindow, 8)
	for i := 0; i < 8; i++ {
		tl := generateSyntheticTimeline(9, []float64{1.0, 1.0, 1.0, 1.0}, false, 2.0, int64(700+i))
		ctx := append([]mpc.TimeStep(nil), tl[:36]...)
		ev := append([]mpc.TimeStep(nil), tl[36:108]...)
		if i == 7 {
			// Inject extreme +160 mg/dL outlier into eval segment (simulating ~160 RMSE crash/artifact).
			for j := range ev {
				if ev[j].HasBG {
					ev[j].BGError += 160.0
				}
			}
		}
		windows[i] = CalibrationWindow{Context: ctx, Eval: ev}
	}

	opts := MAPOptimizeOptions{
		MaxGenerations: 16,
		PopulationSize: 10,
		Sigma0:         0.20,
		Seed:           42,
	}

	// Robust fit via evaluateStubbingtonWindowsLossWithConfig (Huber + soft window cap).
	robustParams, _ := optimizeMAP4DWithEval(base, opts, func(full []float64) (float64, int) {
		loss, _, _, obs := evaluateStubbingtonWindowsLossWithConfig(81.87, full, windows, nil, false, nil, DerivativeLossWeight, 0, AutoBasalConfig{})
		return loss, obs
	})

	// Raw pooled-L2 comparison fit on the exact same 8 windows (no Huber, no window cap).
	rawL2Params, _ := optimizeMAP4DWithEval(base, opts, func(full []float64) (float64, int) {
		_, rmse, rateMAE, obs := evaluateStubbingtonWindowsLossWithConfig(81.87, full, windows, nil, false, nil, DerivativeLossWeight, 0, AutoBasalConfig{})
		if obs == 0 {
			return math.MaxFloat64, 0
		}
		return rmse + DerivativeLossWeight*rateMAE, obs
	})

	robustDCDrift := math.Abs(robustParams[0]-1.0) + math.Abs(robustParams[2]-1.0)
	rawL2DCDrift := math.Abs(rawL2Params[0]-1.0) + math.Abs(rawL2Params[2]-1.0)
	robustEGPDrift := math.Abs(robustParams[2] - 1.0)
	rawL2EGPDrift := math.Abs(rawL2Params[2] - 1.0)
	t.Logf("Robust fit: ISM=%.3f GER=%.3f EGP=%.3f Ktr=%.3f (DC drift=%.3f, EGP drift=%.3f) | Raw L2 fit: ISM=%.3f GER=%.3f EGP=%.3f Ktr=%.3f (DC drift=%.3f, EGP drift=%.3f)",
		robustParams[0], robustParams[1], robustParams[2], robustParams[16], robustDCDrift, robustEGPDrift,
		rawL2Params[0], rawL2Params[1], rawL2Params[2], rawL2Params[16], rawL2DCDrift, rawL2EGPDrift)

	if robustParams[0] < 0.80 || robustParams[0] > 1.20 {
		t.Errorf("expected robust ISM in [0.80, 1.20], got %.3f", robustParams[0])
	}
	if robustParams[1] < 0.80 || robustParams[1] > 1.20 {
		t.Errorf("expected robust GER in [0.80, 1.20], got %.3f", robustParams[1])
	}
	if robustParams[2] < 0.80 || robustParams[2] > 1.20 {
		t.Errorf("expected robust EGP in [0.80, 1.20], got %.3f", robustParams[2])
	}
	if robustEGPDrift >= rawL2EGPDrift {
		t.Errorf("expected robust fit EGP drift (%.3f) < raw pooled L2 EGP drift (%.3f)", robustEGPDrift, rawL2EGPDrift)
	}
	if robustDCDrift >= rawL2DCDrift {
		t.Errorf("expected robust fit DC drift (%.3f) < raw pooled L2 DC drift (%.3f)", robustDCDrift, rawL2DCDrift)
	}
}
