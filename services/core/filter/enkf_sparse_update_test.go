package filter

import (
	"math"
	"testing"
	"time"

	"betadaemon/core/model/stubbington"
	"betadaemon/core/mpc"
)

// sparseUpdateTestParams is the frozen baseline tuning vector used by the
// existing filter calibration tests (EnKF velocity safety plan §1: freeze a
// test-only full tuning vector; the stored Champion 1318 row is not modified).
var sparseUpdateTestParams = []float64{0.855, 1.134, 0.880, 1.0, 1.0, 0.0, 1.0, 1.0, 1.5, 1.0, 0.002, 0.005, 0.0, 1.0, 0.15, 1.0, 1.107, 1.0, 0.20, 0.0}

// hiddenStateSnapshot captures every slow/structural hidden quantity that a
// sparse observation must NOT rewrite: online ISM (Params.ISM plus the
// disposal/hepatic copies SetOnlineISM propagates), EGP offset, insulin
// action states X/Xs, and all seven gut carbohydrate pools.
type hiddenStateSnapshot struct {
	ism        []float64
	liverISM   []float64
	vmxMuscle  []float64
	egpOffset  []float64
	x          []float64
	xs         []float64
	qgutCarb   []float64
	qsto1Carb  []float64
	qsto1Antr  []float64
	qstoLipid  []float64
	qsto2Carb  []float64
	qstoLiq1   []float64
	qstoLiq2   []float64
}

func snapshotHiddenStates(f *EnKF) hiddenStateSnapshot {
	n := len(f.Models)
	s := hiddenStateSnapshot{
		ism:       make([]float64, n),
		liverISM:  make([]float64, n),
		vmxMuscle: make([]float64, n),
		egpOffset: make([]float64, n),
		x:         make([]float64, n),
		xs:        make([]float64, n),
		qgutCarb:  make([]float64, n),
		qsto1Carb: make([]float64, n),
		qsto1Antr: make([]float64, n),
		qstoLipid: make([]float64, n),
		qsto2Carb: make([]float64, n),
		qstoLiq1:  make([]float64, n),
		qstoLiq2:  make([]float64, n),
	}
	for i, sm := range f.Models {
		s.ism[i] = sm.Params.ISM
		s.liverISM[i] = sm.Liver.ISM
		s.vmxMuscle[i] = sm.Disposal.VmxMuscle
		s.egpOffset[i] = sm.EGPOffset
		s.x[i] = sm.State[stubbington.StateX]
		s.xs[i] = sm.State[stubbington.StateXs]
		s.qgutCarb[i] = sm.State[stubbington.StateQgutCarb]
		s.qsto1Carb[i] = sm.State[stubbington.StateQsto1Carb]
		s.qsto1Antr[i] = sm.State[stubbington.StateQsto1_Antrum]
		s.qstoLipid[i] = sm.State[stubbington.StateQsto_LipidBound]
		s.qsto2Carb[i] = sm.State[stubbington.StateQsto2Carb]
		s.qstoLiq1[i] = sm.State[stubbington.StateQstoLiqCarb]
		s.qstoLiq2[i] = sm.State[stubbington.StateQstoLiq2Carb]
	}
	return s
}

func (s hiddenStateSnapshot) assertUnchanged(t *testing.T, f *EnKF, label string) {
	t.Helper()
	now := snapshotHiddenStates(f)
	for i := range f.Models {
		if now.ism[i] != s.ism[i] {
			t.Errorf("%s: member %d Params.ISM changed across sparse assimilation: %.6f -> %.6f", label, i, s.ism[i], now.ism[i])
		}
		if now.liverISM[i] != s.liverISM[i] {
			t.Errorf("%s: member %d Liver.ISM changed across sparse assimilation: %.6f -> %.6f", label, i, s.liverISM[i], now.liverISM[i])
		}
		if now.vmxMuscle[i] != s.vmxMuscle[i] {
			t.Errorf("%s: member %d Disposal.VmxMuscle changed across sparse assimilation: %.6f -> %.6f", label, i, s.vmxMuscle[i], now.vmxMuscle[i])
		}
		if now.egpOffset[i] != s.egpOffset[i] {
			t.Errorf("%s: member %d EGPOffset changed across sparse assimilation: %.6f -> %.6f", label, i, s.egpOffset[i], now.egpOffset[i])
		}
		if now.x[i] != s.x[i] {
			t.Errorf("%s: member %d StateX changed across sparse assimilation: %.6f -> %.6f", label, i, s.x[i], now.x[i])
		}
		if now.xs[i] != s.xs[i] {
			t.Errorf("%s: member %d StateXs changed across sparse assimilation: %.6f -> %.6f", label, i, s.xs[i], now.xs[i])
		}
		if now.qgutCarb[i] != s.qgutCarb[i] {
			t.Errorf("%s: member %d StateQgutCarb changed across sparse assimilation: %.6f -> %.6f", label, i, s.qgutCarb[i], now.qgutCarb[i])
		}
		if now.qsto1Carb[i] != s.qsto1Carb[i] {
			t.Errorf("%s: member %d StateQsto1Carb changed across sparse assimilation: %.6f -> %.6f", label, i, s.qsto1Carb[i], now.qsto1Carb[i])
		}
		if now.qsto1Antr[i] != s.qsto1Antr[i] {
			t.Errorf("%s: member %d StateQsto1_Antrum changed across sparse assimilation: %.6f -> %.6f", label, i, s.qsto1Antr[i], now.qsto1Antr[i])
		}
		if now.qstoLipid[i] != s.qstoLipid[i] {
			t.Errorf("%s: member %d StateQsto_LipidBound changed across sparse assimilation: %.6f -> %.6f", label, i, s.qstoLipid[i], now.qstoLipid[i])
		}
		if now.qsto2Carb[i] != s.qsto2Carb[i] {
			t.Errorf("%s: member %d StateQsto2Carb changed across sparse assimilation: %.6f -> %.6f", label, i, s.qsto2Carb[i], now.qsto2Carb[i])
		}
		if now.qstoLiq1[i] != s.qstoLiq1[i] {
			t.Errorf("%s: member %d StateQstoLiqCarb changed across sparse assimilation: %.6f -> %.6f", label, i, s.qstoLiq1[i], now.qstoLiq1[i])
		}
		if now.qstoLiq2[i] != s.qstoLiq2[i] {
			t.Errorf("%s: member %d StateQstoLiq2Carb changed across sparse assimilation: %.6f -> %.6f", label, i, s.qstoLiq2[i], now.qstoLiq2[i])
		}
	}
}

// TestSparseFingerstickGapFreezesHiddenStates reproduces the incident
// fixture at filter level (EnKF velocity safety plan R1): 131 mg/dL
// fingerstick at t=0, exactly 28 five-minute predictions (140 minutes) with
// no intermediate BG, then a 143 mg/dL fingerstick. The glucose compartment
// must assimilate the level jump while every hidden state stays bit-identical,
// and the post-update physiological rate must show no synthetic spike.
func TestSparseFingerstickGapFreezesHiddenStates(t *testing.T) {
	enkf := NewEnKF(81.87, 1.05, 360.0, 131.0, sparseUpdateTestParams, false)
	t0 := time.Date(2026, 12, 5, 7, 0, 0, 0, time.UTC)

	// First anchor at t=0 (fingerstick-only stream: gated, but innovation ~0).
	enkf.AssimilateObservationWithContext(131.0, "fingerstick", ObservationContext{ObsTime: t0})

	// Exactly 28 five-minute predictions = 140 minutes with no BG.
	for step := 0; step < 28; step++ {
		enkf.PredictStep(mpc.TimeStep{
			BasalRateUHr:  1.05,
			TimeSinceMeal: 360.0 + float64(step+1)*5.0,
		}, t0.Add(time.Duration(step+1)*5*time.Minute), 0)
	}

	// Snapshot all member hidden values AFTER prediction, BEFORE assimilation.
	pre := snapshotHiddenStates(enkf)
	priorMean, _, _, _, _ := enkf.Summary("fingerstick")

	diag := enkf.AssimilateObservationWithContext(143.0, "fingerstick", ObservationContext{
		ObsTime: t0.Add(140 * time.Minute),
	})

	// 1. Gating diagnostics: 140-minute gap in a fingerstick-only stream.
	if !diag.SparseGated {
		t.Fatalf("expected sparse gating for a 140-min fingerstick-only update, got gap=%.1f known=%v", diag.GapMin, diag.GapKnown)
	}
	if !diag.GapKnown || math.Abs(diag.GapMin-140.0) > 1e-9 {
		t.Errorf("GapMin = %.2f (known=%v), want exactly 140", diag.GapMin, diag.GapKnown)
	}
	if diag.SparseReason == "" {
		t.Errorf("expected non-empty SparseReason on a gated update")
	}

	// 2. Hidden states frozen exactly across the assimilation.
	pre.assertUnchanged(t, enkf, "sparse 143 mg/dL fingerstick")

	// 3. Glucose compartment still assimilates the measurement.
	postMean, _, _, _, _ := enkf.Summary("fingerstick")
	if math.Abs(postMean-143.0) >= math.Abs(priorMean-143.0) {
		t.Errorf("posterior mean %.2f not closer to obs 143 than prior %.2f", postMean, priorMean)
	}
	if math.Abs(postMean-143.0) > 6.0 {
		t.Errorf("posterior mean %.2f too far from the 143 mg/dL re-anchor", postMean)
	}
	for i, sm := range enkf.Models {
		if math.Abs(sm.State[stubbington.StateGcgm]-sm.GetPlasmaBG()) > 1.0 {
			t.Errorf("member %d StateGcgm (%.2f) out of sync with plasma (%.2f) after fingerstick", i, sm.State[stubbington.StateGcgm], sm.GetPlasmaBG())
		}
	}

	// 4. Post-update physiological rate: no fake +2 mg/dL/min spike. The
	// fabricated incident slopes were (143-131)/5 = +2.4 and /15 = +0.8; the
	// quiet-fixture bound is |dG/dt| < 0.5 (plan R1.5).
	post := enkf.PosteriorMeanModel()
	rate, ok := PosteriorPlasmaSlopeMgDlMin(post)
	if !ok {
		t.Fatalf("posterior ODE derivative unavailable")
	}
	if math.Abs(rate) >= 0.5 {
		t.Errorf("post-update ODE dG/dt = %.3f mg/dL/min, want |rate| < 0.5 (no synthetic spike)", rate)
	}

	// 5. The shared selector must pick the ODE branch for this evidence and
	// never difference the 140-minute pair.
	vel := SelectBGSlope(BGSlopeEvidence{
		Mode:         "fingerstick",
		SparseUpdate: diag.SparseGated,
		PrevBG:       131.0,
		PrevTime:     t0,
		LatestBG:     143.0,
		LatestTime:   t0.Add(140 * time.Minute),
		LatestAgeMin: 1.0,
		Posterior:    post,
	})
	if vel.Source != VelocitySourcePostUpdateODE {
		t.Errorf("velocity source = %q, want %q for sparse fingerstick re-anchor", vel.Source, VelocitySourcePostUpdateODE)
	}
	if math.Abs(vel.MgDlMin-rate) > 1e-9 {
		t.Errorf("selected velocity %.4f != posterior ODE derivative %.4f", vel.MgDlMin, rate)
	}
}

// TestSparseUpdateWithActiveGutPool exercises the old gut cross-gain path with
// a non-empty intestinal carb pool (>100 mg) so a zero-only fixture cannot
// hide an accidental hidden-state update (plan R1.6).
func TestSparseUpdateWithActiveGutPool(t *testing.T) {
	enkf := NewEnKF(81.87, 1.05, 360.0, 140.0, sparseUpdateTestParams, false)
	t0 := time.Date(2026, 12, 5, 8, 0, 0, 0, time.UTC)

	// Ingest a meal so the gut pools are populated, then anchor.
	enkf.PredictStep(mpc.TimeStep{
		BasalRateUHr:  1.05,
		CarbsG:        80.0,
		SugarsG:       10.0,
		FatG:          5.0,
		TimeSinceMeal: 0.0,
	}, t0, 0)
	enkf.AssimilateObservationWithContext(140.0, "fingerstick", ObservationContext{ObsTime: t0.Add(5 * time.Minute)})

	// 7 more predictions (35-minute gap > 30 min).
	for step := 0; step < 7; step++ {
		enkf.PredictStep(mpc.TimeStep{
			BasalRateUHr:  1.05,
			TimeSinceMeal: float64(step+2) * 5.0,
		}, t0.Add(time.Duration(step+2)*5*time.Minute), 0)
	}

	var qgutMean float64
	for _, sm := range enkf.Models {
		qgutMean += sm.State[stubbington.StateQgutCarb]
	}
	qgutMean /= float64(len(enkf.Models))
	if qgutMean <= 100.0 {
		t.Fatalf("fixture failed to populate gut pool: mean StateQgutCarb = %.1f mg, want > 100", qgutMean)
	}

	pre := snapshotHiddenStates(enkf)
	diag := enkf.AssimilateObservationWithContext(165.0, "fingerstick", ObservationContext{
		ObsTime: t0.Add(40 * time.Minute),
	})
	if !diag.SparseGated {
		t.Fatalf("expected sparse gating for 35-min fingerstick-only gap, got gap=%.1f", diag.GapMin)
	}
	pre.assertUnchanged(t, enkf, "sparse update with active gut pool")
}

// TestDenseCGMCadenceDoesNotGateSparseUpdate proves the sparse gating never
// activates for a normal continuous 5-minute CGM stream and that hidden-state
// adaptation (the dense EnSRF path) remains fully live (plan R3).
func TestDenseCGMCadenceDoesNotGateSparseUpdate(t *testing.T) {
	enkf := NewEnKF(81.87, 1.05, 360.0, 140.0, sparseUpdateTestParams, true)
	t0 := time.Date(2026, 12, 5, 9, 0, 0, 0, time.UTC)

	pre := snapshotHiddenStates(enkf)
	n := float64(len(pre.ism))
	var preISMMean, preEGPMean, preXMean float64
	for i := range pre.ism {
		preISMMean += pre.ism[i]
		preEGPMean += pre.egpOffset[i]
		preXMean += pre.x[i]
	}
	preISMMean /= n
	preEGPMean /= n
	preXMean /= n

	for step := 0; step < 12; step++ {
		enkf.PredictStep(mpc.TimeStep{
			BasalRateUHr:  1.05,
			TimeSinceMeal: 360.0,
		}, t0.Add(time.Duration(step)*5*time.Minute), 0)
		obs := 140.0 + float64(step)*2.0 // rising stream forces nonzero cross-gains
		diag := enkf.AssimilateObservationWithContext(obs, "cgm", ObservationContext{
			ObsTime: t0.Add(time.Duration(step+1) * 5 * time.Minute),
		})
		if diag.SparseGated {
			t.Fatalf("step %d: sparse gating fired on a dense 5-min CGM stream (gap=%.1f reason=%q)", step, diag.GapMin, diag.SparseReason)
		}
		if step > 0 && (!diag.GapKnown || math.Abs(diag.GapMin-5.0) > 1e-9) {
			t.Errorf("step %d: CGM gap = %.2f (known=%v), want 5", step, diag.GapMin, diag.GapKnown)
		}
	}

	// Hidden-state gains must still be live on the dense path: with a rising
	// CGM stream the parameter cross-gains must have moved at least one hidden
	// quantity (insulin action X, online ISM, or EGP offset). StateX alone is
	// all-zero in a fasting fixture and cannot detect accidental freezing.
	post := snapshotHiddenStates(enkf)
	var postISMMean, postEGPMean, postXMean float64
	for i := range post.ism {
		postISMMean += post.ism[i]
		postEGPMean += post.egpOffset[i]
		postXMean += post.x[i]
	}
	postISMMean /= n
	postEGPMean /= n
	postXMean /= n
	if math.Abs(postISMMean-preISMMean) < 1e-6 &&
		math.Abs(postEGPMean-preEGPMean) < 1e-6 &&
		math.Abs(postXMean-preXMean) < 1e-6 {
		t.Errorf("dense CGM path left ISM (%.6f->%.6f), EGP (%.6f->%.6f), and X (%.6f->%.6f) means unchanged; hidden-state gains appear frozen",
			preISMMean, postISMMean, preEGPMean, postEGPMean, preXMean, postXMean)
	}
}

// TestSparseGateThirtyMinuteBoundary checks the strict >30-minute threshold
// with real timestamps: exactly 30 minutes does NOT gate; 30 minutes + 1s
// does (plan R1.7). A CGM source is used so only the gap can trigger.
func TestSparseGateThirtyMinuteBoundary(t *testing.T) {
	t0 := time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC)

	exact30 := NewEnKF(81.87, 1.05, 360.0, 140.0, sparseUpdateTestParams, true)
	exact30.AssimilateObservationWithContext(140.0, "cgm", ObservationContext{ObsTime: t0})
	for step := 0; step < 6; step++ {
		exact30.PredictStep(mpc.TimeStep{BasalRateUHr: 1.05, TimeSinceMeal: 360.0},
			t0.Add(time.Duration(step+1)*5*time.Minute), 0)
	}
	d30 := exact30.AssimilateObservationWithContext(146.0, "cgm", ObservationContext{
		ObsTime: t0.Add(30 * time.Minute),
	})
	if d30.SparseGated {
		t.Errorf("exactly 30-min CGM gap must not gate (gap=%.2f reason=%q)", d30.GapMin, d30.SparseReason)
	}
	if !d30.GapKnown || math.Abs(d30.GapMin-30.0) > 1e-9 {
		t.Errorf("GapMin = %.2f (known=%v), want exactly 30", d30.GapMin, d30.GapKnown)
	}

	justOver30 := NewEnKF(81.87, 1.05, 360.0, 140.0, sparseUpdateTestParams, true)
	justOver30.AssimilateObservationWithContext(140.0, "cgm", ObservationContext{ObsTime: t0})
	for step := 0; step < 6; step++ {
		justOver30.PredictStep(mpc.TimeStep{BasalRateUHr: 1.05, TimeSinceMeal: 360.0},
			t0.Add(time.Duration(step+1)*5*time.Minute), 0)
	}
	d30e := justOver30.AssimilateObservationWithContext(146.0, "cgm", ObservationContext{
		ObsTime: t0.Add(30*time.Minute + time.Second),
	})
	if !d30e.SparseGated {
		t.Errorf("30-min + 1s CGM gap must gate (gap=%.4f)", d30e.GapMin)
	}
	if d30e.SparseReason != "long_gap" {
		t.Errorf("SparseReason = %q, want long_gap", d30e.SparseReason)
	}
}

// TestSelectBGSlopeSources verifies the shared dG/dt source selector in
// isolation (EnKF velocity safety plan §4): sparse/fingerstick evidence uses
// the post-update ODE derivative; a fresh same-stream CGM pair within
// 0 < dt <= 20 min is measured trend evidence; wider or stale pairs fall back
// to the ODE derivative.
func TestSelectBGSlopeSources(t *testing.T) {
	enkf := NewEnKF(81.87, 1.05, 360.0, 140.0, sparseUpdateTestParams, true)
	post := enkf.PosteriorMeanModel()
	odeRate, ok := PosteriorPlasmaSlopeMgDlMin(post)
	if !ok {
		t.Fatalf("posterior ODE derivative unavailable")
	}
	t0 := time.Date(2026, 12, 5, 11, 0, 0, 0, time.UTC)

	// Dense CGM, 5-minute same-stream pair, fresh: measured-pair evidence.
	vel := SelectBGSlope(BGSlopeEvidence{
		Mode:         "cgm",
		PrevBG:       140.0,
		PrevTime:     t0,
		LatestBG:     146.0,
		LatestTime:   t0.Add(5 * time.Minute),
		LatestIsCGM:  true,
		LatestAgeMin: 1.0,
		Posterior:    post,
	})
	if vel.Source != VelocitySourceMeasuredPair || math.Abs(vel.MgDlMin-1.2) > 1e-9 || math.Abs(vel.EvidenceMin-5.0) > 1e-9 {
		t.Errorf("5-min CGM pair: got source=%s slope=%.3f dt=%.1f, want measured_pair 1.2 mg/dL/min over 5m", vel.Source, vel.MgDlMin, vel.EvidenceMin)
	}

	// Exactly 20 minutes still qualifies; 21 minutes does not.
	vel20 := SelectBGSlope(BGSlopeEvidence{
		Mode: "cgm", PrevBG: 140.0, PrevTime: t0,
		LatestBG: 160.0, LatestTime: t0.Add(20 * time.Minute),
		LatestIsCGM: true, LatestAgeMin: 1.0, Posterior: post,
	})
	if vel20.Source != VelocitySourceMeasuredPair || math.Abs(vel20.MgDlMin-1.0) > 1e-9 {
		t.Errorf("20-min CGM pair: got source=%s slope=%.3f, want measured_pair 1.0", vel20.Source, vel20.MgDlMin)
	}
	vel21 := SelectBGSlope(BGSlopeEvidence{
		Mode: "cgm", PrevBG: 140.0, PrevTime: t0,
		LatestBG: 161.0, LatestTime: t0.Add(21 * time.Minute),
		LatestIsCGM: true, LatestAgeMin: 1.0, Posterior: post,
	})
	if vel21.Source != VelocitySourcePostUpdateODE || math.Abs(vel21.MgDlMin-odeRate) > 1e-9 {
		t.Errorf("21-min CGM pair: got source=%s slope=%.4f, want ODE fallback %.4f", vel21.Source, vel21.MgDlMin, odeRate)
	}

	// Sparse / fingerstick-only evidence: ODE derivative, never the pair.
	velSparse := SelectBGSlope(BGSlopeEvidence{
		Mode: "fingerstick", SparseUpdate: true,
		PrevBG: 131.0, PrevTime: t0,
		LatestBG: 143.0, LatestTime: t0.Add(140 * time.Minute),
		LatestAgeMin: 1.0, Posterior: post,
	})
	if velSparse.Source != VelocitySourcePostUpdateODE || math.Abs(velSparse.MgDlMin-odeRate) > 1e-9 {
		t.Errorf("sparse pair: got source=%s slope=%.4f, want ODE %.4f (never (143-131)/dt)", velSparse.Source, velSparse.MgDlMin, odeRate)
	}

	// Mixed-source pair (fingerstick then CGM) is not measured evidence.
	velMixed := SelectBGSlope(BGSlopeEvidence{
		Mode: "cgm", PrevBG: 140.0, PrevTime: t0,
		LatestBG: 146.0, LatestTime: t0.Add(5 * time.Minute),
		LatestIsCGM: false, LatestAgeMin: 1.0, Posterior: post,
	})
	if velMixed.Source != VelocitySourcePostUpdateODE {
		t.Errorf("mixed-source pair: got source=%s, want ODE fallback", velMixed.Source)
	}

	// Stale latest reading: ODE fallback even for a valid 5-min pair.
	velStale := SelectBGSlope(BGSlopeEvidence{
		Mode: "cgm", PrevBG: 140.0, PrevTime: t0,
		LatestBG: 146.0, LatestTime: t0.Add(5 * time.Minute),
		LatestIsCGM: true, LatestAgeMin: 45.0, Posterior: post,
	})
	if velStale.Source != VelocitySourcePostUpdateODE {
		t.Errorf("stale pair: got source=%s, want ODE fallback", velStale.Source)
	}

	// No posterior: unavailable, exactly zero.
	velNone := SelectBGSlope(BGSlopeEvidence{Mode: "fingerstick", SparseUpdate: true})
	if velNone.Source != VelocitySourceUnavailable || velNone.MgDlMin != 0 {
		t.Errorf("missing posterior: got source=%s slope=%.3f, want unavailable 0", velNone.Source, velNone.MgDlMin)
	}
}
