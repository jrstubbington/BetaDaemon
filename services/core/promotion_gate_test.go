package main

import (
	"strings"
	"testing"

	"betadaemon/core/optimizer"
)

func TestShouldPromoteChallenger(t *testing.T) {
	cases := []struct {
		name       string
		champ, chal float64
		want       bool
	}{
		{"reported 35.8 vs 32.7", 35.8, 32.7, true},
		{"reported 94.5 vs 89.6", 94.5, 89.6, true},
		{"2% relative", 100, 98, true},
		{"1.0 mg/dL absolute", 100, 99, true},
		{"too small", 100, 99.5, false},
		{"worse", 30, 31, false},
		{"nan", 30, 0, false},
	}
	for _, c := range cases {
		if got := optimizer.ShouldPromote(c.champ, c.chal); got != c.want {
			t.Errorf("%s: ShouldPromote(%v,%v)=%v want %v", c.name, c.champ, c.chal, got, c.want)
		}
	}
}

func TestChallengerRejectionReason(t *testing.T) {
	// Stale-pre-fix-like champion params are coherent enough to evaluate; use defaults.
	good := optimizer.DefaultStubbingtonParams()
	if r := challengerRejectionReason(good, 32.7, false, true); strings.Contains(r, "bounds") {
		t.Errorf("default params should be in bounds, got %q", r)
	}
	// Absolute cap must not block an improving Challenger (94.5 -> 89.6).
	if r := challengerRejectionReason(good, 89.6, false, true); strings.Contains(r, "cap") {
		t.Errorf("absolute cap applied to relative comparison: %q", r)
	}
	if r := challengerRejectionReason(good, 89.6, false, false); !strings.Contains(r, "cap") {
		t.Errorf("bootstrap should keep absolute cap, got %q", r)
	}
	bad := append([]float64{}, good...)
	bad[0] = 3.5
	if r := challengerRejectionReason(bad, 30, true, true); !strings.Contains(r, "sensitivity") {
		t.Errorf("force must still enforce bounds, got %q", r)
	}
}

func TestFormatCalibrationStatus(t *testing.T) {
	got := formatCalibrationStatus(false, 35.8, 32.7, "coherence score 60/100 below required 70")
	want := "Kept Champion (RMSE 35.8 vs. Challenger 32.7 — rejected: coherence score 60/100 below required 70)"
	if got != want {
		t.Errorf("got %q want %q", got, want)
	}
	if s := formatCalibrationStatus(true, 35.8, 32.7, ""); !strings.HasPrefix(s, "Promoted") {
		t.Errorf("unexpected %q", s)
	}
}
