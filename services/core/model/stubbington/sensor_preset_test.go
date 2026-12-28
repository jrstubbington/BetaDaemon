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

// Default model uses S3-calibrated TauCGM = 7.0 min; the Dexcom G6 preset
// explicitly applies TauMin = 8.0 min while sharing the 240 h biofouling ramp.
func TestSensorDefaultAndG6PresetBitIdentical(t *testing.T) {
	def := NewStubbingtonModel(80, 110, 1.0, 360)
	g6 := NewStubbingtonModel(80, 110, 1.0, 360)
	g6.ApplySensorMetadata(glucose.PresetDexcomG6())
	if got, want := def.Sensor.TauCGM, DefaultTauCGM; math.Abs(got-want) > 1e-15 {
		t.Fatalf("default TauCGM = %v want %v", got, want)
	}
	if got, want := g6.Sensor.TauCGM, 8.0; math.Abs(got-want) > 1e-15 {
		t.Fatalf("G6 TauCGM = %v want %v", got, want)
	}
	// Legacy biofouling ramp at 240h (10d) adds +10.0 min to each sensor's base tau.
	if got, want := sensorDeriv(def, 240), 40.0/(DefaultTauCGM+10.0*1.0); math.Abs(got-want) > 1e-15 {
		t.Errorf("default biofouling at 240h = %v want %v", got, want)
	}
	if got, want := sensorDeriv(g6, 240), 40.0/(8.0+10.0*1.0); math.Abs(got-want) > 1e-15 {
		t.Errorf("G6 biofouling at 240h = %v want %v", got, want)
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
	if u.Sensor.TauCGM != DefaultTauCGM || u.Sensor.LifeHours != 0 {
		t.Errorf("empty preset altered defaults: %+v", u.Sensor)
	}
}

func TestDexcomG715DayBiofoulingOnset(t *testing.T) {
	m := NewStubbingtonModel(80, 110, 1.0, 360)
	m.ApplySensorMetadata(glucose.PresetDexcomG715Day()) // 372 h life, onset 300 h, tau 6
	if m.Sensor.LifeHours != 372 || m.Sensor.WarmupMin != 30 || m.Sensor.TauCGM != 6 {
		t.Fatalf("15-day G7 preset not applied: %+v", m.Sensor)
	}
	// At 12.1 days (290.4 h), the 15-day sensor must have zero biofouling lag penalty.
	if got, want := sensorDeriv(m, 290.4), 40.0/6.0; math.Abs(got-want) > 1e-12 {
		t.Errorf("G7 15-day at 12.1d (290.4h) = %v want %v (no biofouling)", got, want)
	}
	// Biofouling starts ramping at 300 h (372 - 72).
	if got, want := sensorDeriv(m, 300.0), 40.0/6.0; math.Abs(got-want) > 1e-12 {
		t.Errorf("G7 15-day at 300h = %v want %v (onset boundary)", got, want)
	}
	// At 372 h (15.5 d), foulFactor = 1.0 => tau = 6 + 10 = 16 min.
	if got, want := sensorDeriv(m, 372.0), 40.0/16.0; math.Abs(got-want) > 1e-12 {
		t.Errorf("G7 15-day at 372h = %v want %v (foulFactor=1.0)", got, want)
	}
}
