package stubbington

import (
	"math"
	"testing"

	"betadaemon/pkg/glucose"
)

func sensorDeriv(m *StubbingtonModel, age float64) float64 {
	st := make([]float64, NumStates)
	st[StateGcgm] = 100
	return m.Sensor.ComputeDerivatives(st, 140, &StepContext{SensorAgeHours: age})
}

// Default model and the Dexcom G6 preset (240 h, tau 8 = model default) must
// be bit-identical at every sensor age.
func TestSensorDefaultAndG6PresetBitIdentical(t *testing.T) {
	def := NewStubbingtonModel(80, 110, 1.0, 360)
	g6 := NewStubbingtonModel(80, 110, 1.0, 360)
	g6.ApplySensorMetadata(glucose.PresetDexcomG6())
	for _, age := range []float64{0, 1, 100, 168, 168.5, 200, 240, 276, 300, 400} {
		a, b := sensorDeriv(def, age), sensorDeriv(g6, age)
		if math.Float64bits(a) != math.Float64bits(b) {
			t.Errorf("age %.1f: default %v != G6 %v", age, a, b)
		}
	}
	// Legacy literals preserved without a preset.
	if got, want := sensorDeriv(def, 240), 40.0/(8.0+10.0*1.0); math.Abs(got-want) > 1e-15 {
		t.Errorf("legacy biofouling at 240h = %v want %v", got, want)
	}
	if def.Sensor.LifeHours != 0 || def.Sensor.WarmupMin != 0 {
		t.Errorf("default sensor must have no preset fields")
	}
}

func TestSensorPresetApplied(t *testing.T) {
	m := NewStubbingtonModel(80, 110, 1.0, 360)
	m.ApplySensorMetadata(glucose.PresetLibre3()) // 336 h, 60 min warmup, tau 7
	if m.Sensor.LifeHours != 336 || m.Sensor.WarmupMin != 60 || m.Sensor.TauCGM != 7 {
		t.Fatalf("preset not applied: %+v", m.Sensor)
	}
	// Libre 3 stays unfouled at 240 h (default sensor would be fouled).
	if got, want := sensorDeriv(m, 240), 40.0/7.0; math.Abs(got-want) > 1e-12 {
		t.Errorf("Libre3 240h = %v want %v", got, want)
	}
	// Onset at 336-72 = 264 h.
	if got, want := sensorDeriv(m, 300), 40.0/(7.0+10.0*0.5); math.Abs(got-want) > 1e-12 {
		t.Errorf("Libre3 300h = %v want %v", got, want)
	}
	if !m.Sensor.InWarmup(0.5) || m.Sensor.InWarmup(1.5) || m.Sensor.InWarmup(0) {
		t.Errorf("InWarmup wrong")
	}
	// Survives ApplyTuning / re-wiring, with param 13 scaling the preset tau.
	m.ApplyTuning(neutralClinicalParams())
	if m.Sensor.LifeHours != 336 || m.Sensor.WarmupMin != 60 {
		t.Errorf("preset lost after ApplyTuning: %+v", m.Sensor)
	}
	// Clone keeps preset.
	c := m.Clone().(*StubbingtonModel)
	if c.Sensor.LifeHours != 336 {
		t.Errorf("clone lost preset")
	}
	// Guardian: 168 h life => onset 96 h, tau 12.
	g := NewStubbingtonModel(80, 110, 1.0, 360)
	g.ApplySensorMetadata(glucose.PresetMedtronicGuardian())
	if g.Sensor.TauCGM != 12 {
		t.Errorf("guardian tau = %v", g.Sensor.TauCGM)
	}
	if got, want := sensorDeriv(g, 120), 40.0/(12.0+10.0*(24.0/72.0)); math.Abs(got-want) > 1e-12 {
		t.Errorf("guardian 120h = %v want %v", got, want)
	}
	// Unset fields change nothing.
	u := NewStubbingtonModel(80, 110, 1.0, 360)
	u.ApplySensorPreset(SensorPreset{})
	if u.Sensor.TauCGM != 8 || u.Sensor.LifeHours != 0 {
		t.Errorf("empty preset altered defaults: %+v", u.Sensor)
	}
}
