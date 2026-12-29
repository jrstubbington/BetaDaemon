package filter

import (
	"testing"
	"time"

	"betadaemon/core/model/stubbington"
	"betadaemon/core/mpc"
)

func TestEnKFHRActivityCausalFilteringAndRolloutZero(t *testing.T) {
	baseParams := []float64{0.855, 1.134, 0.880, 1.0, 1.0, 0.0, 1.0, 1.0, 1.5, 1.0, 0.002, 0.005, 0.0, 1.0, 0.15, 1.0, 1.107, 1.0, 0.20, 0.0}
	t0 := time.Date(2026, 12, 27, 15, 0, 0, 0, time.UTC)

	rest := NewEnKF(80.0, 1.0, 360.0, 110.0, baseParams, false)
	active := NewEnKF(80.0, 1.0, 360.0, 110.0, baseParams, false)

	hrAct := stubbington.EffectiveActivityLevel(0.0, 120.0, 68.0)
	if hrAct <= 0 {
		t.Fatalf("expected positive hrAct, got %.4f", hrAct)
	}

	// Filter 30 minutes of elevated HR (zero steps).
	for i := 0; i < 6; i++ {
		step := mpc.TimeStep{BasalRateUHr: 1.0, TimeSinceMeal: 360.0}
		ts := t0.Add(time.Duration(i*5) * time.Minute)
		rest.PredictStep(step, ts, 0.0)
		active.PredictStep(step, ts, hrAct)
	}

	restPost := rest.PosteriorMeanModel()
	activePost := active.PosteriorMeanModel()
	if activePost.State[stubbington.StateAMPK] <= restPost.State[stubbington.StateAMPK] {
		t.Fatalf("expected elevated HR filtering to charge StateAMPK: active=%.6f rest=%.6f",
			activePost.State[stubbington.StateAMPK], restPost.State[stubbington.StateAMPK])
	}
	if activePost.State[stubbington.StateNEATSens] <= restPost.State[stubbington.StateNEATSens] {
		t.Fatalf("expected elevated HR filtering to charge StateNEATSens: active=%.6f rest=%.6f",
			activePost.State[stubbington.StateNEATSens], restPost.State[stubbington.StateNEATSens])
	}

	// ForecastStep must zero instantaneous ActivityLevel while preserving AMPK decay tail.
	ampkBefore := active.Models[0].State[stubbington.StateAMPK]
	f1 := active.Clone()
	f1.ForecastStep(15)
	for i, sm := range f1.Models {
		if sm.ActivityLevel != 0.0 {
			t.Fatalf("ForecastStep member %d retained ActivityLevel=%.4f, want 0", i, sm.ActivityLevel)
		}
	}
	if f1.Models[0].State[stubbington.StateAMPK] <= 0 || f1.Models[0].State[stubbington.StateAMPK] >= ampkBefore {
		t.Fatalf("expected ForecastStep AMPK decay tail in (0, %.6f), got %.6f",
			ampkBefore, f1.Models[0].State[stubbington.StateAMPK])
	}

	// ForecastStepWithSchedule must also zero instantaneous ActivityLevel.
	f2 := active.Clone()
	sched := &mpc.FutureSchedule{
		Meals: []mpc.ScheduledMeal{{OffsetMin: 5, CarbsG: 15.0}},
	}
	f2.ForecastStepWithSchedule(0, 15, sched)
	for i, sm := range f2.Models {
		if sm.ActivityLevel != 0.0 {
			t.Fatalf("ForecastStepWithSchedule member %d retained ActivityLevel=%.4f, want 0", i, sm.ActivityLevel)
		}
	}

	// RolloutModelWithSchedule must zero ActivityLevel without mutating source model.
	src := active.Models[0].Clone().(*stubbington.StubbingtonModel)
	srcActBefore := src.ActivityLevel
	_ = RolloutModelWithSchedule(src, 3, sched, "cgm")
	if src.ActivityLevel != srcActBefore {
		t.Fatalf("RolloutModelWithSchedule mutated source ActivityLevel: got %.4f want %.4f",
			src.ActivityLevel, srcActBefore)
	}
	// Compare RolloutModelWithSchedule on active vs zeroed ActivityLevel — must be identical.
	srcZero := src.Clone().(*stubbington.StubbingtonModel)
	srcZero.SetActivityLevel(0.0)
	c1 := RolloutModelWithSchedule(src, 6, sched, "cgm")
	c2 := RolloutModelWithSchedule(srcZero, 6, sched, "cgm")
	for i := range c1 {
		if c1[i] != c2[i] {
			t.Fatalf("RolloutModelWithSchedule step %d did not zero ActivityLevel: %.6f vs %.6f", i, c1[i], c2[i])
		}
	}
}
