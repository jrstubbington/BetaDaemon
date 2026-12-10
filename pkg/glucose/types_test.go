package glucose

import (
	"math"
	"testing"
)

// TestDefaultCGMNoiseCurve verifies DefaultCGM().NoiseSigma reproduces the
// current CGM observation noise literals max(10, 0.09*y) from
// services/core/filter/enkf.go, including the crossover at y = 111.11...
// where 0.09*y overtakes the 10 mg/dL floor.
func TestDefaultCGMNoiseCurve(t *testing.T) {
	meta := DefaultCGM()
	if meta.Kind != KindCGM {
		t.Fatalf("DefaultCGM().Kind = %q, want %q", meta.Kind, KindCGM)
	}
	for _, y := range []float64{0, 40, 80, 100, 111, 111.12, 120, 150, 200, 400} {
		want := math.Max(10.0, 0.09*y)
		if got := meta.NoiseSigma(y); got != want {
			t.Errorf("DefaultCGM().NoiseSigma(%v) = %v, want max(10, 0.09*%v) = %v", y, got, y, want)
		}
	}
}

// TestDefaultBGMNoiseCurve verifies DefaultBGM().NoiseSigma reproduces the
// current fingerstick observation noise literals max(4, 0.025*y) from
// services/core/filter/enkf.go, including the crossover at y = 160 where
// 0.025*y overtakes the 4 mg/dL floor.
func TestDefaultBGMNoiseCurve(t *testing.T) {
	meta := DefaultBGM()
	if meta.Kind != KindBGM {
		t.Fatalf("DefaultBGM().Kind = %q, want %q", meta.Kind, KindBGM)
	}
	for _, y := range []float64{0, 20, 50, 100, 160, 200, 300, 400, 600} {
		want := math.Max(4.0, 0.025*y)
		if got := meta.NoiseSigma(y); got != want {
			t.Errorf("DefaultBGM().NoiseSigma(%v) = %v, want max(4, 0.025*%v) = %v", y, got, y, want)
		}
	}
}

// TestDefaultSensorMetadataFields pins the noise coefficients to the exact
// literals used by the EnKF observation model.
func TestDefaultSensorMetadataFields(t *testing.T) {
	cgm := DefaultCGM()
	if cgm.NoiseFloor != 10.0 || cgm.NoiseRel != 0.09 {
		t.Errorf("DefaultCGM noise = (floor %v, rel %v), want (10, 0.09)", cgm.NoiseFloor, cgm.NoiseRel)
	}
	bgm := DefaultBGM()
	if bgm.NoiseFloor != 4.0 || bgm.NoiseRel != 0.025 {
		t.Errorf("DefaultBGM noise = (floor %v, rel %v), want (4, 0.025)", bgm.NoiseFloor, bgm.NoiseRel)
	}
}
