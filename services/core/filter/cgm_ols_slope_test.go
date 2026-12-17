package filter

import (
	"math"
	"testing"
	"time"

	"betadaemon/core/mpc"
)

func TestComputeCGMOLSSlopeWindowsAndJitterRejection(t *testing.T) {
	t0 := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)

	t.Run("exact_15m_slope_from_4_readings", func(t *testing.T) {
		pts := []CGMReadingPoint{
			{Time: t0.Add(-15 * time.Minute), BG: 195.0},
			{Time: t0.Add(-10 * time.Minute), BG: 180.0},
			{Time: t0.Add(-5 * time.Minute), BG: 165.0},
			{Time: t0, BG: 150.0},
		}
		slope, span, cnt, ok := ComputeCGMOLSSlope(pts, nil)
		if !ok || cnt != 4 || math.Abs(span-15.0) > 1e-6 || math.Abs(slope-(-3.0)) > 1e-6 {
			t.Fatalf("got slope=%.4f span=%.1f cnt=%d ok=%v, want -3.0/15/4/true", slope, span, cnt, ok)
		}
	})

	t.Run("widens_to_20m_when_fewer_than_3_in_15m", func(t *testing.T) {
		pts := []CGMReadingPoint{
			{Time: t0.Add(-18 * time.Minute), BG: 172.0},
			{Time: t0.Add(-9 * time.Minute), BG: 154.0},
			{Time: t0, BG: 136.0},
		}
		slope, span, cnt, ok := ComputeCGMOLSSlope(pts, nil)
		if !ok || cnt != 3 || math.Abs(span-18.0) > 1e-6 || math.Abs(slope-(-2.0)) > 1e-6 {
			t.Fatalf("got slope=%.4f span=%.1f cnt=%d ok=%v, want -2.0/18/3/true", slope, span, cnt, ok)
		}
	})

	t.Run("rejects_fewer_than_3_or_gapped_readings", func(t *testing.T) {
		two := []CGMReadingPoint{
			{Time: t0.Add(-5 * time.Minute), BG: 150.0},
			{Time: t0, BG: 135.0},
		}
		if _, _, _, ok := ComputeCGMOLSSlope(two, nil); ok {
			t.Fatalf("expected <3 readings to be rejected")
		}
		gapped := []CGMReadingPoint{
			{Time: t0.Add(-20 * time.Minute), BG: 180.0},
			{Time: t0.Add(-19 * time.Minute), BG: 178.0},
			{Time: t0, BG: 120.0},
		}
		if _, _, _, ok := ComputeCGMOLSSlope(gapped, nil); ok {
			t.Fatalf("expected internal 19m gap (>15m) to be rejected")
		}
	})

	t.Run("ols_attenuates_alternating_5m_jitter_vs_raw_first_diff", func(t *testing.T) {
		pts := []CGMReadingPoint{
			{Time: t0.Add(-15 * time.Minute), BG: 135.0},
			{Time: t0.Add(-10 * time.Minute), BG: 145.0},
			{Time: t0.Add(-5 * time.Minute), BG: 135.0},
			{Time: t0, BG: 145.0},
		}
		slope, _, _, ok := ComputeCGMOLSSlope(pts, nil)
		if !ok {
			t.Fatalf("expected ok=true")
		}
		rawPair := (145.0 - 135.0) / 5.0
		if math.Abs(slope) >= 0.5*math.Abs(rawPair) {
			t.Fatalf("OLS slope=%.3f did not attenuate alternating jitter (raw=%.3f)", slope, rawPair)
		}
	})
}

func TestEnKFObservedCGMVelocityFreshVsStale(t *testing.T) {
	baseParams := []float64{1.0, 1.0, 1.0, 1.0, 1.0, 0.0, 1.0, 1.0, 1.5, 1.0, 0.002, 0.005, 0.0, 1.0, 0.15, 1.0, 1.0, 1.0}
	enkf := NewEnKF(81.87, 1.05, 360.0, 180.0, baseParams, false)
	t0 := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)

	for i, bg := range []float64{180.0, 165.0, 150.0, 135.0} {
		ts := t0.Add(time.Duration(i*5) * time.Minute)
		if i > 0 {
			enkf.PredictStep(mpc.TimeStep{BasalRateUHr: 1.05, TimeSinceMeal: 360.0}, ts, 0)
		}
		enkf.AssimilateObservationWithContext(bg, "cgm", ObservationContext{ObsTime: ts})
	}

	latest := t0.Add(15 * time.Minute)
	if slope, ok := enkf.ObservedCGMVelocity(latest, nil); !ok || math.Abs(slope-(-3.0)) > 1e-6 {
		t.Fatalf("fresh ObservedCGMVelocity = (%.4f, %v), want (-3.0, true)", slope, ok)
	}
	// Clones preserve recent CGM velocity evidence.
	cloned := enkf.Clone()
	if slope, ok := cloned.ObservedCGMVelocity(latest, nil); !ok || math.Abs(slope-(-3.0)) > 1e-6 {
		t.Fatalf("cloned ObservedCGMVelocity = (%.4f, %v), want (-3.0, true)", slope, ok)
	}
	// Stale beyond 20 min returns ok=false.
	if _, ok := enkf.ObservedCGMVelocity(latest.Add(25*time.Minute), nil); ok {
		t.Fatalf("expected ObservedCGMVelocity to return ok=false when >20m stale")
	}
}
