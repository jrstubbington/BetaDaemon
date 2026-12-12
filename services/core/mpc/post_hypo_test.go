package mpc

import (
	"math"
	"testing"
	"time"
)

func TestEvaluatePostHypo(t *testing.T) {
	now := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	rd := func(minAgo, v float64) HypoReading {
		return HypoReading{Time: now.Add(-time.Duration(minAgo) * time.Minute), Value: v}
	}
	tests := []struct {
		name       string
		readings   []HypoReading
		bg, carbs  float64
		cgm, night bool
		active     bool
		held       bool
		allow      float64
		factor     float64
	}{
		{"no hypo", []HypoReading{rd(30, 110), rd(5, 120)}, 120, 50, true, false, false, false, 0, 0},
		{"hypo outside window", []HypoReading{rd(200, 40)}, 120, 50, true, false, false, false, 0, 0},
		{"exactly 70 not hypo", []HypoReading{rd(30, 70)}, 120, 50, true, false, false, false, 0, 0},
		{"moderate", []HypoReading{rd(60, 65)}, 140, 50, true, false, true, false, 15, 0.65},
		{"severe", []HypoReading{rd(60, 35)}, 140, 130, true, false, true, false, 30, 0.65},
		{"severe no cgm stricter", []HypoReading{rd(60, 35)}, 140, 130, false, false, true, false, 30, 0.5},
		{"overnight stricter", []HypoReading{rd(60, 50)}, 140, 130, true, true, true, false, 20, 0.5},
		{"floor holds", []HypoReading{rd(60, 35)}, 85, 130, true, false, true, true, 0, 0},
	}
	for _, tc := range tests {
		g := EvaluatePostHypo(tc.readings, now, tc.bg, tc.carbs, 6.0, tc.cgm, tc.night)
		if g.Active != tc.active || g.Held != tc.held {
			t.Fatalf("%s: active=%v held=%v", tc.name, g.Active, g.Held)
		}
		if !tc.active {
			if g.DoseScale != 1 || g.DoseCapU != 0 || g.RescueCarbsDeducted != 0 {
				t.Errorf("%s: inactive guard must be neutral: %+v", tc.name, g)
			}
			continue
		}
		if tc.held {
			if g.DoseScale != 0 {
				t.Errorf("%s: held must scale to 0", tc.name)
			}
			continue
		}
		if math.Abs(g.RescueCarbsDeducted-tc.allow) > 1e-9 || math.Abs(g.AttenuationFactor-tc.factor) > 1e-9 {
			t.Errorf("%s: allow=%.2f factor=%.2f", tc.name, g.RescueCarbsDeducted, g.AttenuationFactor)
		}
		want := (tc.carbs - tc.allow) * tc.factor / 6.0
		if math.Abs(g.DoseCapU-want) > 1e-9 {
			t.Errorf("%s: cap=%.3f want %.3f", tc.name, g.DoseCapU, want)
		}
	}
}
