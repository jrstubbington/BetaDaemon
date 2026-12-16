package filter

import (
	"math"
	"testing"
	"time"

	"betadaemon/core/mpc"
	"betadaemon/pkg/glucose"
)

// TestEnKFPostGapCGMSnap verifies that when a CGM reading arrives after a >30m
// gap, the filter inflates glucose covariance to snap cleanly to the live sensor
// reading instead of splitting the difference with stale open-loop drift, while
// keeping slow hidden parameters (ISM, EGP, insulin action, gut carb pools)
// frozen across the long-gap update.
func TestEnKFPostGapCGMSnap(t *testing.T) {
	t0 := time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC)
	g7 := glucose.PresetDexcomG7()

	enkf := NewEnKF(81.87, 1.0, 360.0, 220.0, sparseUpdateTestParams, true)
	enkf.SetAges(12.0, 2.4) // Sensor 0.1d (2.4 hours)

	// Anchor initial CGM at 220 mg/dL, then simulate a 60-minute CGM gap.
	enkf.AssimilateObservationWithContext(220.0, glucose.SourceCGM, ObservationContext{
		ObsTime: t0,
		Meta:    &g7,
	})
	for step := 1; step <= 12; step++ {
		enkf.PredictStep(mpc.TimeStep{
			BasalRateUHr:  1.0,
			TimeSinceMeal: 360.0,
		}, t0.Add(time.Duration(step*5)*time.Minute), 0)
	}

	preHidden := snapshotHiddenStates(enkf)
	priorMean, _, _, _, _ := enkf.Summary(glucose.SourceCGM)
	const postGapObs = 319.0
	if math.Abs(postGapObs-priorMean) < 60.0 {
		t.Fatalf("expected large pre-gap divergence before 319 mg/dL arrival; priorMean=%.1f", priorMean)
	}

	gapTime := t0.Add(60 * time.Minute)
	diag := enkf.AssimilateObservationWithContext(postGapObs, glucose.SourceCGM, ObservationContext{
		ObsTime: gapTime,
		Meta:    &g7,
	})

	if !diag.Inflated {
		t.Errorf("expected Inflated=true on post-gap CGM arrival")
	}
	if !diag.SparseGated || diag.SparseReason != "long_gap" {
		t.Errorf("expected SparseGated=true reason=long_gap, got SparseGated=%v reason=%q", diag.SparseGated, diag.SparseReason)
	}
	preHidden.assertUnchanged(t, enkf, "post-gap 319 mg/dL CGM snap")

	postMean, _, _, _, _ := enkf.Summary(glucose.SourceCGM)
	if errMag := math.Abs(postMean - postGapObs); errMag > 10.0 {
		t.Errorf("post-gap CGM snap mean = %.1f mg/dL (prior %.1f, obs %.1f), want within 10 mg/dL of obs",
			postMean, priorMean, postGapObs)
	}

	// One 5-min PredictStep afterward should stay anchored near the new level rather
	// than rebounding toward the stale pre-gap drift.
	enkf.PredictStep(mpc.TimeStep{
		BasalRateUHr:  1.0,
		TimeSinceMeal: 360.0,
	}, gapTime.Add(5*time.Minute), 0)
	nextMean, _, _, _, _ := enkf.Summary(glucose.SourceCGM)
	if errAfter := math.Abs(nextMean - postGapObs); errAfter > 15.0 {
		t.Errorf("post-gap next-step mean = %.1f mg/dL, drifted >15 mg/dL away from %.1f", nextMean, postGapObs)
	}
}

// TestEnKFSustainedCGMRiseDay1NoCollapse verifies that during Day-1 sensor wear
// (Sensor 0.1d = 2.4h), a sustained rapid unmodeled CGM rise (180 -> 320 mg/dL
// at +7 mg/dL per 5 min) is tracked within <=10 mg/dL without ensemble collapse.
func TestEnKFSustainedCGMRiseDay1NoCollapse(t *testing.T) {
	t0 := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	g7 := glucose.PresetDexcomG7()

	enkf := NewEnKF(81.87, 1.0, 360.0, 180.0, sparseUpdateTestParams, true)
	enkf.SetAges(12.0, 2.4) // Sensor 0.1d
	enkf.AssimilateObservationWithContext(180.0, glucose.SourceCGM, ObservationContext{
		ObsTime: t0,
		Meta:    &g7,
	})

	const steps = 20
	for step := 1; step <= steps; step++ {
		ts := t0.Add(time.Duration(step*5) * time.Minute)
		enkf.PredictStep(mpc.TimeStep{
			BasalRateUHr:  1.0,
			TimeSinceMeal: 360.0,
		}, ts, 0)

		obs := 180.0 + float64(step)*7.0 // 187 .. 320 mg/dL (+1.4 mg/dL/min)
		diag := enkf.AssimilateObservationWithContext(obs, glucose.SourceCGM, ObservationContext{
			ObsTime: ts,
			Meta:    &g7,
		})
		postMean, low, high, _, _ := enkf.Summary(glucose.SourceCGM)

		minPostStd := 4.0
		if step >= 4 {
			minPostStd = 5.0
			if lag := math.Abs(obs - postMean); lag > 10.0 {
				t.Errorf("step %d (obs=%.0f): CGM lag = %.1f mg/dL (postMean=%.1f, PostStd=%.1f), want <= 10.0 mg/dL",
					step, obs, lag, postMean, diag.PostStd)
			}
		}
		if diag.PostStd < minPostStd || diag.PostStd > 35.0 {
			t.Errorf("step %d (obs=%.0f): PostStd = %.2f mg/dL, want in [%.1f, 35.0] (no collapse or blow-up)",
				step, obs, diag.PostStd, minPostStd)
		}
		if bandWidth := high - low; bandWidth < 10.0 {
			t.Errorf("step %d (obs=%.0f): [p10, p90] band width = %.2f mg/dL ([%.1f, %.1f]), want >= 10.0 mg/dL",
				step, obs, bandWidth, low, high)
		}
	}
}
