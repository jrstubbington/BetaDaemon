package filter

import (
	"testing"
	"time"

	"betadaemon/core/mpc"
	"betadaemon/pkg/glucose"
)

// gapDiag assimilates two CGM readings gapMin apart and returns the second diag.
func gapDiag(t *testing.T, gapMin int, meta *glucose.SensorMetadata) ObservationDiagnostics {
	t.Helper()
	t0 := time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC)
	f := NewEnKF(81.87, 1.05, 360.0, 140.0, sparseUpdateTestParams, true)
	f.AssimilateObservationWithContext(140.0, "cgm", ObservationContext{ObsTime: t0, Meta: meta})
	for m := 5; m <= gapMin; m += 5 {
		f.PredictStep(mpc.TimeStep{BasalRateUHr: 1.05, TimeSinceMeal: 360.0}, t0.Add(time.Duration(m)*time.Minute), 0)
	}
	return f.AssimilateObservationWithContext(144.0, "cgm", ObservationContext{
		ObsTime: t0.Add(time.Duration(gapMin) * time.Minute), Meta: meta,
	})
}

func TestEnKFSparseGateCadence(t *testing.T) {
	m5 := glucose.DefaultCGM()
	m15 := glucose.DefaultCGM()
	m15.CadenceMin = 15
	m1 := glucose.DefaultCGM()
	m1.CadenceMin = 1

	// 5-min default (nil and explicit): a 45-min gap is sparse.
	for name, meta := range map[string]*glucose.SensorMetadata{"nil": nil, "5min": &m5, "1min": &m1} {
		if d := gapDiag(t, 45, meta); !d.SparseGated || d.SparseReason != "long_gap" {
			t.Errorf("%s: 45-min gap must gate as long_gap, got %+v", name, d.SparseGated)
		}
		if d := gapDiag(t, 30, meta); d.SparseGated {
			t.Errorf("%s: 30-min gap must not gate", name)
		}
	}
	// 15-min cadence: 45-min gap (3 missed samples) is not sparse; >90 is.
	if d := gapDiag(t, 45, &m15); d.SparseGated {
		t.Errorf("15-min cadence: 45-min gap falsely flagged sparse")
	}
	if d := gapDiag(t, 90, &m15); d.SparseGated {
		t.Errorf("15-min cadence: exactly 90-min gap must not gate")
	}
	if d := gapDiag(t, 95, &m15); !d.SparseGated {
		t.Errorf("15-min cadence: 95-min gap must gate")
	}
}

func TestEnKFFingerstickOnlyWindowCadence(t *testing.T) {
	run := func(meta *glucose.SensorMetadata) bool {
		t0 := time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC)
		f := NewEnKF(81.87, 1.05, 360.0, 140.0, sparseUpdateTestParams, true)
		f.AssimilateObservationWithContext(140.0, "cgm", ObservationContext{ObsTime: t0, Meta: meta})
		for m := 5; m <= 40; m += 5 {
			f.PredictStep(mpc.TimeStep{BasalRateUHr: 1.05, TimeSinceMeal: 360.0}, t0.Add(time.Duration(m)*time.Minute), 0)
		}
		bgm := glucose.DefaultBGM()
		bgm.CadenceMin = 0
		if meta != nil {
			bgm.CadenceMin = meta.CadenceMin
		}
		d := f.AssimilateObservationWithContext(150.0, "fingerstick", ObservationContext{ObsTime: t0.Add(40 * time.Minute), Meta: &bgm})
		return d.SparseGated && d.SparseReason == "fingerstick_only"
	}
	m15 := glucose.DefaultCGM()
	m15.CadenceMin = 15
	if !run(nil) {
		t.Errorf("default: fingerstick 40 min after last CGM must be fingerstick_only")
	}
	if run(&m15) {
		t.Errorf("15-min cadence: CGM 40 min ago is still a live stream")
	}
}

func TestMeasuredPairCadence(t *testing.T) {
	t0 := time.Date(2026, 12, 5, 11, 0, 0, 0, time.UTC)
	m15 := glucose.DefaultCGM()
	m15.CadenceMin = 15
	m1 := glucose.DefaultCGM()
	m1.CadenceMin = 1

	// 15-minute pair is valid in both (<=20).
	if _, dt, ok := MeasuredPairSlopeMgDlMin(140, t0, 150, t0.Add(15*time.Minute)); !ok || dt != 15 {
		t.Fatalf("legacy 15-min pair rejected")
	}
	// 30-minute pair: rejected by default / 1-min, accepted at 15-min cadence.
	for _, meta := range []*glucose.SensorMetadata{nil, &m1} {
		if _, _, ok := MeasuredPairSlopeMgDlMinMeta(140, t0, 150, t0.Add(30*time.Minute), meta); ok {
			t.Errorf("30-min pair must be rejected at <=5-min cadence")
		}
	}
	slope, dt, ok := MeasuredPairSlopeMgDlMinMeta(140, t0, 150, t0.Add(30*time.Minute), &m15)
	if !ok || dt != 30 || slope != 10.0/30.0 {
		t.Errorf("15-min cadence 30-min pair: slope=%v dt=%v ok=%v", slope, dt, ok)
	}
	if _, _, ok := MeasuredPairSlopeMgDlMinMeta(140, t0, 150, t0.Add(61*time.Minute), &m15); ok {
		t.Errorf("61-min pair must be rejected even at 15-min cadence")
	}
}

func TestSelectBGSlopeCadence(t *testing.T) {
	enkf := NewEnKF(81.87, 1.05, 360.0, 140.0, sparseUpdateTestParams, true)
	post := enkf.PosteriorMeanModel()
	t0 := time.Date(2026, 12, 5, 11, 0, 0, 0, time.UTC)
	m15 := glucose.DefaultCGM()
	m15.CadenceMin = 15
	ev := BGSlopeEvidence{
		Mode: "cgm", PrevBG: 140, PrevTime: t0, LatestBG: 155,
		LatestTime: t0.Add(15 * time.Minute), LatestIsCGM: true,
		LatestAgeMin: 25, Posterior: post,
	}
	if v := SelectBGSlope(ev); v.Source != VelocitySourcePostUpdateODE {
		t.Errorf("default cadence, 25-min-old reading: source=%s want ODE", v.Source)
	}
	ev.Meta = &m15
	if v := SelectBGSlope(ev); v.Source != VelocitySourceMeasuredPair || v.MgDlMin != 1.0 {
		t.Errorf("15-min cadence: source=%s slope=%v want measured_pair 1.0", v.Source, v.MgDlMin)
	}
}
