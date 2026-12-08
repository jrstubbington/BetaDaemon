package mpc

import (
	"encoding/json"
	"math"
	"testing"
	"time"
)

func TestHoursSinceLastDoseAndTimeStepJSON(t *testing.T) {
	dose1 := time.Date(2026, 5, 22, 12, 0, 0, 0, time.UTC)
	dose2 := time.Date(2026, 5, 25, 12, 0, 0, 0, time.UTC)
	doses := []time.Time{dose1, dose2}

	if got := HoursSinceLastDose(time.Time{}, doses); got != 48.0 {
		t.Errorf("zero time: got %.2f, want 48.0", got)
	}
	if got := HoursSinceLastDose(dose1, nil); got != 48.0 {
		t.Errorf("empty doses: got %.2f, want 48.0", got)
	}
	if got := HoursSinceLastDose(dose1.Add(-1*time.Hour), doses); got != 48.0 {
		t.Errorf("before first dose: got %.2f, want 48.0", got)
	}
	if got := HoursSinceLastDose(dose1, doses); math.Abs(got-0.0) > 1e-9 {
		t.Errorf("exact dose time: got %.4f, want 0.0", got)
	}
	if got := HoursSinceLastDose(dose1.Add(10*time.Hour), doses); math.Abs(got-10.0) > 1e-9 {
		t.Errorf("+10h post-dose: got %.4f, want 10.0", got)
	}
	if got := HoursSinceLastDose(dose1.Add(60*time.Hour), doses); got != 48.0 {
		t.Errorf(">48h cap: got %.4f, want 48.0", got)
	}
	if got := HoursSinceLastDose(dose2.Add(3*time.Hour), doses); math.Abs(got-3.0) > 1e-9 {
		t.Errorf("after second dose: got %.4f, want 3.0", got)
	}

	step := TimeStep{
		BGError:        -12.5,
		SympSigma:      1.25,
		SympTolerance:  0.84,
		HoursSinceDose: 10.5,
	}
	raw, err := json.Marshal(step)
	if err != nil {
		t.Fatalf("marshal TimeStep: %v", err)
	}
	var decoded map[string]interface{}
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("unmarshal TimeStep: %v", err)
	}
	for _, k := range []string{"symp_sigma", "symp_tolerance", "hours_since_dose", "bg_error"} {
		if _, ok := decoded[k]; !ok {
			t.Errorf("expected JSON key %q in marshaled TimeStep", k)
		}
	}
}

func TestDoseScheduleSplitScalingPreservesSimClocks(t *testing.T) {
	base := DoseSchedule{
		MealStartMin: 15,
		Boluses: []DiscreteBolus{
			{AtMin: -15, Units: 2.5}, // simT = 0 (< 20m -> immediate)
			{AtMin: 15, Units: 4.0},  // simT = 30 (>= 20m -> delayed)
		},
		ExtendedWaves: []ExtendedWave{
			{StartMin: 10, DurationMin: 120, TotalUnits: 1.5}, // simStart = 25 (>= 20m -> delayed)
		},
	}

	if got := base.ImmediateUnits(); math.Abs(got-2.5) > 1e-9 {
		t.Fatalf("ImmediateUnits() = %.2f, want 2.50", got)
	}
	if got := base.DelayedUnits(); math.Abs(got-5.5) > 1e-9 {
		t.Fatalf("DelayedUnits() = %.2f, want 5.50", got)
	}

	// Scaling immediate by 0.5 keeps pre-bolus MealStartMin=15 and leaves delayed insulin untouched.
	halfImm := DoseSchedule{
		MealStartMin:  base.MealStartMin,
		Boluses:       append([]DiscreteBolus(nil), base.Boluses...),
		ExtendedWaves: append([]ExtendedWave(nil), base.ExtendedWaves...),
	}
	halfImm.ScaleImmediate(0.5)
	if got := halfImm.ImmediateUnits(); math.Abs(got-1.3) > 1e-9 {
		t.Fatalf("after ScaleImmediate(0.5): ImmediateUnits() = %.2f, want 1.30", got)
	}
	if got := halfImm.DelayedUnits(); math.Abs(got-5.5) > 1e-9 {
		t.Fatalf("after ScaleImmediate(0.5): DelayedUnits() = %.2f, want 5.50", got)
	}
	if got := halfImm.EffectiveMealStartMin(); got != 15 {
		t.Fatalf("after ScaleImmediate(0.5): EffectiveMealStartMin() = %d, want 15", got)
	}
	if b1Sim := halfImm.Boluses[1].AtMin + halfImm.EffectiveMealStartMin(); b1Sim != 30 {
		t.Fatalf("after ScaleImmediate(0.5): delayed bolus simT = %d, want 30", b1Sim)
	}

	// Clamping immediate to 0 drops the pre-bolus, resets MealStartMin=0, and preserves delayed sim-clocks.
	clampedImm := DoseSchedule{
		MealStartMin:  base.MealStartMin,
		Boluses:       append([]DiscreteBolus(nil), base.Boluses...),
		ExtendedWaves: append([]ExtendedWave(nil), base.ExtendedWaves...),
	}
	clampedImm.ClampImmediateToZero()
	if got := clampedImm.ImmediateUnits(); got != 0 {
		t.Fatalf("after ClampImmediateToZero: ImmediateUnits() = %.2f, want 0", got)
	}
	if got := clampedImm.DelayedUnits(); math.Abs(got-5.5) > 1e-9 {
		t.Fatalf("after ClampImmediateToZero: DelayedUnits() = %.2f, want 5.50", got)
	}
	if got := clampedImm.EffectiveMealStartMin(); got != 0 {
		t.Fatalf("after ClampImmediateToZero: EffectiveMealStartMin() = %d, want 0", got)
	}
	if len(clampedImm.Boluses) != 1 || clampedImm.Boluses[0].AtMin != 30 || math.Abs(clampedImm.Boluses[0].Units-4.0) > 1e-9 {
		t.Fatalf("after ClampImmediateToZero: unexpected boluses %+v", clampedImm.Boluses)
	}
	if len(clampedImm.ExtendedWaves) != 1 || clampedImm.ExtendedWaves[0].StartMin != 25 || math.Abs(clampedImm.ExtendedWaves[0].TotalUnits-1.5) > 1e-9 {
		t.Fatalf("after ClampImmediateToZero: unexpected waves %+v", clampedImm.ExtendedWaves)
	}

	// Scaling delayed by 0.5 leaves immediate bolus untouched and scales delayed bolus + wave.
	halfDel := DoseSchedule{
		MealStartMin:  base.MealStartMin,
		Boluses:       append([]DiscreteBolus(nil), base.Boluses...),
		ExtendedWaves: append([]ExtendedWave(nil), base.ExtendedWaves...),
	}
	halfDel.ScaleDelayed(0.5)
	if got := halfDel.ImmediateUnits(); math.Abs(got-2.5) > 1e-9 {
		t.Fatalf("after ScaleDelayed(0.5): ImmediateUnits() = %.2f, want 2.50", got)
	}
	if got := halfDel.DelayedUnits(); math.Abs(got-2.8) > 1e-9 {
		t.Fatalf("after ScaleDelayed(0.5): DelayedUnits() = %.2f, want 2.80", got)
	}
	if got := halfDel.EffectiveMealStartMin(); got != 15 {
		t.Fatalf("after ScaleDelayed(0.5): EffectiveMealStartMin() = %d, want 15", got)
	}
}
