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

func TestEvaluatePostHypoWithContext(t *testing.T) {
	now := time.Date(2026, 12, 23, 5, 7, 2, 0, time.UTC)
	rd := func(minAgo, v float64) HypoReading {
		return HypoReading{Time: now.Add(-time.Duration(minAgo) * time.Minute), Value: v}
	}

	// Incident #176: nadir 57 mg/dL 26m ago, BG 112 (<150), 0g entered, 92g logged rescue carbs.
	g := EvaluatePostHypoWithContext([]HypoReading{rd(26, 57), rd(16, 77), rd(1, 115)}, now, 112, 0, 92, 6.5, true, true)
	if !g.Active || !g.Held || g.DoseScale != 0 {
		t.Fatalf("rec_id=176 lockout failed: %+v", g)
	}

	// Outside 90m recovery lockout (120m ago) at BG 160 (>=150), 0g entered, 92g recent logged carbs.
	g2 := EvaluatePostHypoWithContext([]HypoReading{rd(120, 57)}, now, 160, 0, 92, 6.5, true, true)
	if !g2.Active || g2.Held {
		t.Fatalf("expected attenuated (not held) outside recovery lockout: %+v", g2)
	}
	if math.Abs(g2.AttenuationFactor-0.50) > 1e-9 || math.Abs(g2.DoseScale-0.50) > 1e-9 {
		t.Errorf("expected overnight 0.50 factor & DoseScale: %+v", g2)
	}
	if math.Abs(g2.RescueCarbsDeducted-15.0) > 1e-9 {
		t.Errorf("expected 15g rescue carbs deducted, got %.2f", g2.RescueCarbsDeducted)
	}
	wantCap := (92.0 - 15.0) * 0.50 / 6.5
	if math.Abs(g2.DoseCapU-wantCap) > 1e-9 {
		t.Errorf("DoseCapU = %.3f, want %.3f", g2.DoseCapU, wantCap)
	}

	// 0g entered with NO recent logged carbs, BG >= 150 within 180m: still attenuated, never 1.0.
	g3 := EvaluatePostHypoWithContext([]HypoReading{rd(120, 57)}, now, 165, 0, 0, 6.5, true, false)
	if !g3.Active || g3.Held || math.Abs(g3.DoseScale-0.65) > 1e-9 {
		t.Errorf("expected 0g non-lockout attenuation to 0.65, got %+v", g3)
	}

	// Meal entered within 45m of low at BG < 150: hard held at 0U.
	g4 := EvaluatePostHypoWithContext([]HypoReading{rd(30, 58)}, now, 120, 40, 0, 6.5, true, false)
	if !g4.Active || !g4.Held || g4.DoseScale != 0 {
		t.Fatalf("expected acute meal lockout within 45m at BG<150: %+v", g4)
	}

	// Meal entered > 45m after low with prior rescue carbs already logged: consumes allowance first.
	g5 := EvaluatePostHypoWithContext([]HypoReading{rd(60, 58)}, now, 120, 40, 15, 6.5, true, false)
	if !g5.Active || g5.Held {
		t.Fatalf("expected active non-held meal guard at 60m: %+v", g5)
	}
	wantEff := 40.0 * 0.65
	if math.Abs(g5.DoseCapU-wantEff/6.5) > 1e-9 {
		t.Errorf("DoseCapU = %.3f, want %.3f", g5.DoseCapU, wantEff/6.5)
	}
}
