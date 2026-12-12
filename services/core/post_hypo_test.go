package main

import (
	"testing"
	"time"
)

func postHypoOpt(t *testing.T, bg float64, withHypo bool) *OptimizeResponse {
	t.Helper()
	setupTestDB(t)
	now := time.Now().UTC()
	if withHypo {
		if err := LogBGReading(now.Add(-60*time.Minute), 35.0, "fingerstick", "Manual"); err != nil {
			t.Fatal(err)
		}
	}
	if err := LogBGReading(now.Add(-3*time.Minute), bg, "fingerstick", "Manual"); err != nil {
		t.Fatal(err)
	}
	resp, err := RunOptimization(OptimizeRequest{Weight: 81.87, CarbsG: 130, InfusionSite: "Abdomen", ModelType: "stubbington"})
	if err != nil {
		t.Fatalf("RunOptimization: %v", err)
	}
	return resp
}

func TestPostHypoNormalMealUnaffected(t *testing.T) {
	resp := postHypoOpt(t, 140, false)
	if resp.PostHypoGuard != nil {
		t.Fatalf("guard must be absent without recent hypo: %+v", resp.PostHypoGuard)
	}
}

func TestPostHypoBelowFloorRecommendsZero(t *testing.T) {
	resp := postHypoOpt(t, 85, true)
	if resp.PostHypoGuard == nil || !resp.PostHypoGuard.Active {
		t.Fatalf("expected active guard")
	}
	if got := resp.DoseSchedule.TotalUnits(); got != 0 {
		t.Errorf("expected 0 U below floor, got %.2f", got)
	}
	if resp.PostHypoGuard.NadirMgDl != 35 {
		t.Errorf("nadir=%.0f", resp.PostHypoGuard.NadirMgDl)
	}
}

func TestPostHypoRebound140Attenuated(t *testing.T) {
	base := postHypoOpt(t, 140, false)
	resp := postHypoOpt(t, 140, true)
	g := resp.PostHypoGuard
	if g == nil || !g.Active || g.Held {
		t.Fatalf("expected active, non-held guard: %+v", g)
	}
	if g.RescueCarbsDeducted != 30 {
		t.Errorf("rescue deducted=%.1f want 30", g.RescueCarbsDeducted)
	}
	got, full := resp.DoseSchedule.TotalUnits(), base.DoseSchedule.TotalUnits()
	t.Logf("guarded=%.2fU unguarded=%.2fU", got, full)
	if got > 0.6*full && full > 0 {
		t.Errorf("expected attenuated dose (<=60%% of %.1fU), got %.1fU", full, got)
	}
}
