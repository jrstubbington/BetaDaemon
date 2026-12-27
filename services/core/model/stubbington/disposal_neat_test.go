package stubbington

import (
	"math"
	"testing"
)

func TestNEATSedentaryZeroLiftInvariance(t *testing.T) {
	run := func(enable bool) (bg, neat float64) {
		m := NewStubbingtonModel(81.87, 110.0, 1.1, 360.0)
		m.Disposal.EnableExerciseInsulinSens = enable
		m.SetActivityLevel(0.0)
		m.InjectBG(120.0)
		d0 := m.Equations(0, m.GetStateVector())
		if d0[StateNEATSens] != 0.0 {
			t.Fatalf("expected d(StateNEATSens)/dt == 0 at rest, got %.12f", d0[StateNEATSens])
		}
		m.AddMeal(60.0, 20.0, 10.0, 15.0, 3.0, 65.0)
		m.AddInsulin(6.0)
		stepModel(m, 360)
		return m.GetBG(), m.State[StateNEATSens]
	}
	bgOn, neatOn := run(true)
	bgOff, neatOff := run(false)
	if neatOn != 0.0 || neatOff != 0.0 {
		t.Fatalf("expected zero StateNEATSens at rest, got on=%.12f off=%.12f", neatOn, neatOff)
	}
	if bgOn != bgOff {
		t.Fatalf("sedentary trajectory differed with EnableExerciseInsulinSens on/off: on=%.12f off=%.12f", bgOn, bgOff)
	}
}

func TestNEATLightWalkingAndSaturationCap(t *testing.T) {
	// ~200 steps/hr = 3.333 steps/min -> ActivityLevel = 3.333 / 120 = 0.02778
	const lightWalkAct = (200.0 / 60.0) / 120.0
	m := NewStubbingtonModel(81.87, 110.0, 1.1, 360.0)
	m.SetActivityLevel(lightWalkAct)

	sumLift := 0.0
	for min := 0; min < 360; min++ {
		stepModel(m, 1)
		sumLift += NEATSensMaxLift * m.State[StateNEATSens]
	}
	meanLiftPct := 100.0 * sumLift / 360.0
	if meanLiftPct < 2.0 || meanLiftPct > 4.0 {
		t.Fatalf("expected mean lift in [2%%, 4%%] over 6h of ~200 steps/hr, got %.2f%% (end=%.2f%%)",
			meanLiftPct, 100.0*NEATSensMaxLift*m.State[StateNEATSens])
	}

	// Sustained vigorous activity (ActivityLevel = 1.0 for 48h) saturates cleanly at/below +16%.
	mMax := NewStubbingtonModel(81.87, 110.0, 1.1, 360.0)
	mMax.SetActivityLevel(1.0)
	stepModel(mMax, 48*60)
	maxLift := NEATSensMaxLift * mMax.State[StateNEATSens]
	if mMax.State[StateNEATSens] > 1.0 || maxLift > NEATSensMaxLift+1e-9 {
		t.Fatalf("NEAT lift exceeded +16%% cap: neat=%.6f lift=%.6f", mMax.State[StateNEATSens], maxLift)
	}
	if maxLift < 0.15 {
		t.Fatalf("expected sustained high activity to approach +16%% cap (>=15%%), got %.4f", maxLift)
	}
}

func TestNEATDecayTimeConstant8h(t *testing.T) {
	m := NewStubbingtonModel(81.87, 110.0, 1.1, 360.0)
	m.SetActivityLevel(0.0)
	m.State[StateNEATSens] = 0.50

	stepModel(m, int(NEATSensTauMin))
	want := 0.50 * math.Exp(-1.0)
	got := m.State[StateNEATSens]
	if math.Abs(got-want) > 1e-3 {
		t.Fatalf("after tau=%.0fm decay: got %.6f, want %.6f (tol 1e-3)", NEATSensTauMin, got, want)
	}
}
