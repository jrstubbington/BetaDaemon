package glucose

import (
	"math"
	"testing"
)

// TestDefaultCGMNoiseCurve verifies DefaultCGM().NoiseSigma reproduces the
// CGM observation noise curve max(8, 0.08*y) (8% MARD), including the
// crossover at y = 100 where 0.08*y overtakes the 8 mg/dL floor.
func TestDefaultCGMNoiseCurve(t *testing.T) {
	meta := DefaultCGM()
	if meta.Kind != KindCGM {
		t.Fatalf("DefaultCGM().Kind = %q, want %q", meta.Kind, KindCGM)
	}
	for _, y := range []float64{0, 40, 80, 99, 100, 101, 120, 150, 200, 400} {
		want := math.Max(8.0, 0.08*y)
		if got := meta.NoiseSigma(y); got != want {
			t.Errorf("DefaultCGM().NoiseSigma(%v) = %v, want max(8, 0.08*%v) = %v", y, got, y, want)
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
	if cgm.NoiseFloor != 8.0 || cgm.NoiseRel != 0.08 {
		t.Errorf("DefaultCGM noise = (floor %v, rel %v), want (8, 0.08)", cgm.NoiseFloor, cgm.NoiseRel)
	}
	bgm := DefaultBGM()
	if bgm.NoiseFloor != 4.0 || bgm.NoiseRel != 0.025 {
		t.Errorf("DefaultBGM noise = (floor %v, rel %v), want (4, 0.025)", bgm.NoiseFloor, bgm.NoiseRel)
	}
}

func TestCadenceScale(t *testing.T) {
	var nilMeta *SensorMetadata
	if CadenceScaleOf(nilMeta) != 1.0 {
		t.Errorf("nil scale != 1")
	}
	cases := map[float64]float64{0: 1, 1: 1, 5: 1, 15: 3}
	for cad, want := range cases {
		m := SensorMetadata{CadenceMin: cad}
		if got := m.CadenceScale(); got != want {
			t.Errorf("cadence %v scale %v want %v", cad, got, want)
		}
	}
}

func TestSensorPresets(t *testing.T) {
	g6 := PresetDexcomG6()
	if g6.LifeHours != 240 || g6.TauMin != 8 || g6.CadenceMin != 5 {
		t.Errorf("G6 preset %+v", g6)
	}
	if PresetLibre3().LifeHours != 336 || PresetMedtronicGuardian().LifeHours != 168 {
		t.Errorf("preset lifetimes wrong")
	}
}

func TestSensorPresetByID(t *testing.T) {
	for _, id := range SensorPresetIDs() {
		if _, ok := SensorPresetByID(id); !ok {
			t.Fatalf("preset id %q must resolve", id)
		}
	}
	if m, ok := SensorPresetByID(""); !ok || m != DefaultCGM() {
		t.Fatalf("empty id must resolve to DefaultCGM, got %+v", m)
	}
	if _, ok := SensorPresetByID("bogus"); ok {
		t.Fatal("unknown id must not resolve")
	}
	l2, _ := SensorPresetByID(SensorPresetLibre2)
	if l2.CadenceMin != 15 || l2.CadenceScale() != 3 {
		t.Fatalf("Libre 2 should use 15-min cadence, got %+v", l2)
	}
	g7, _ := SensorPresetByID(SensorPresetDexcomG7)
	if g7.LifeHours != 252 || g7.WarmupMin != 30 {
		t.Fatalf("G7 preset mismatch: %+v", g7)
	}
	g715 := PresetDexcomG715Day()
	if g715.Provider != "dexcom" || g715.LifeHours != 372 || g715.WarmupMin != 30 || g715.TauMin != 6 || g715.CadenceMin != 5 {
		t.Fatalf("G7 15-day preset mismatch: %+v", g715)
	}
	g715ByID, ok := SensorPresetByID(SensorPresetDexcomG715Day)
	if !ok || g715ByID != g715 {
		t.Fatalf("SensorPresetByID(%q) = (%+v, %v), want (%+v, true)", SensorPresetDexcomG715Day, g715ByID, ok, g715)
	}
	none, _ := SensorPresetByID(SensorPresetNoCGM)
	if none.Kind != KindBGM {
		t.Fatalf("none must be BGM kind, got %+v", none)
	}
}
