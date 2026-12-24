package main

import (
	"math"
	"testing"
	"time"

	"betadaemon/core/model/stubbington"
	"betadaemon/core/mpc"
	"betadaemon/core/solver"
)

func TestEvaluateSingleWindowAppliesCaffeineAlcoholAndOP5States(t *testing.T) {
	setupTestDB(t)

	start := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	makeSteps := func(n, offsetMin int, bg float64) []mpc.TimeStep {
		steps := make([]mpc.TimeStep, n)
		for i := 0; i < n; i++ {
			ts := start.Add(time.Duration(offsetMin+i*5) * time.Minute)
			steps[i] = mpc.TimeStep{
				Timestamp:     ts.Format(time.RFC3339),
				BGError:       bg,
				HasBG:         true,
				BasalRateUHr:  1.0,
				TimeSinceMeal: 360.0,
			}
		}
		return steps
	}

	cfg := struct {
		Name            string
		ModelType       string
		EnableLSTM      bool
		IsBaseline      bool
		EnableAutoBasal bool
	}{"Stubbington-Padova", "stubbington", false, false, false}

	ctx := makeSteps(24, -120, 120.0)
	baseEval := makeSteps(36, 0, 120.0)
	basePred, _ := evaluateSingleWindow(cfg, 81.87, ctx, baseEval)

	// Alcohol (28g) must lower predicted BG via hepatic EGP suppression + forcing clock advancement.
	alcEval := makeSteps(36, 0, 120.0)
	alcEval[0].AlcoholGrams = 28.0
	alcPred, _ := evaluateSingleWindow(cfg, 81.87, ctx, alcEval)
	if alcPred[len(alcPred)-1] >= basePred[len(basePred)-1]-1.0 {
		t.Errorf("expected 28g alcohol to lower 3h BG vs baseline: alc=%.1f base=%.1f",
			alcPred[len(alcPred)-1], basePred[len(basePred)-1])
	}

	// Caffeine (200mg) must raise predicted BG vs baseline.
	cafEval := makeSteps(36, 0, 120.0)
	cafEval[0].CaffeineMg = 200.0
	cafPred, _ := evaluateSingleWindow(cfg, 81.87, ctx, cafEval)
	if cafPred[len(cafPred)-1] <= basePred[len(basePred)-1]+1.0 {
		t.Errorf("expected 200mg caffeine to raise 3h BG vs baseline: caf=%.1f base=%.1f",
			cafPred[len(cafPred)-1], basePred[len(basePred)-1])
	}

	// FetchHistoryIntervals must populate OP5BasalState from op5_basal_states.
	// Seed a later automated bar so hist[10] (start+50m) is a bounded interior
	// gap rather than an unsynced tail past MAX(end_ts).
	if _, err := db.Exec(
		`INSERT INTO op5_basal_states (start_ts, end_ts, state, source) VALUES (?, ?, 'automated_max', 'glooko'), (?, ?, 'automated_max', 'glooko')`,
		start.Format("2006-01-02 15:04:05"),
		start.Add(30*time.Minute).Format("2006-01-02 15:04:05"),
		start.Add(60*time.Minute).Format("2006-01-02 15:04:05"),
		start.Add(90*time.Minute).Format("2006-01-02 15:04:05"),
	); err != nil {
		t.Fatalf("seed op5_basal_states: %v", err)
	}
	hist := FetchHistoryIntervals(start, 20)
	if hist[1].OP5BasalState != "automated_max" {
		t.Errorf("FetchHistoryIntervals[1].OP5BasalState = %q, want automated_max", hist[1].OP5BasalState)
	}
	if hist[10].OP5BasalState != "manual" {
		t.Errorf("FetchHistoryIntervals[10].OP5BasalState = %q, want manual (bounded interior gap)", hist[10].OP5BasalState)
	}
	if hist[19].OP5BasalState != "" {
		t.Errorf("FetchHistoryIntervals[19].OP5BasalState = %q, want empty (unsynced tail past MAX(end_ts))", hist[19].OP5BasalState)
	}
}

func TestIntegrateStubbingtonStepFastAdvancesForcingClocks(t *testing.T) {
	sm := stubbington.NewStubbingtonModel(81.87, 110.0, 1.0, 360.0)
	sm.AddCaffeineDose(100.0)
	sm.AddAlcoholDose(14.0)
	sm.SetMinutesSinceWake(20.0)

	scratch := solver.NewScratchBuffer(stubbington.NumStates)
	integrateStubbingtonStepFast(sm, mpc.TimeStep{}, scratch)

	if len(sm.CaffeineDoses) != 1 || math.Abs(sm.CaffeineDoses[0].ElapsedMin-5.0) > 1e-9 {
		t.Errorf("expected caffeine clock to advance 5.0 min, got %+v", sm.CaffeineDoses)
	}
	if len(sm.AlcoholDoses) != 1 || math.Abs(sm.AlcoholDoses[0].ElapsedMin-5.0) > 1e-9 {
		t.Errorf("expected alcohol clock to advance 5.0 min, got %+v", sm.AlcoholDoses)
	}
	if math.Abs(sm.MinutesSinceWake-25.0) > 1e-9 {
		t.Errorf("expected MinutesSinceWake == 25.0, got %.4f", sm.MinutesSinceWake)
	}
}
