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
