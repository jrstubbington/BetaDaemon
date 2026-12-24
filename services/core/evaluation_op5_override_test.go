package main

import (
	"math"
	"testing"
	"time"

	"betadaemon/core/mpc"
)

func TestEvaluateSingleWindowClearsOP5StateOverrideInEval(t *testing.T) {
	setupTestDB(t)

	mConfig := struct {
		Name            string
		ModelType       string
		EnableLSTM      bool
		IsBaseline      bool
		EnableAutoBasal bool
	}{
		Name:            "Stubbington-Padova (Auto-Basal Sim)",
		ModelType:       "stubbington",
		EnableLSTM:      false,
		IsBaseline:      true,
		EnableAutoBasal: true,
	}

	makeWindow := func(ctxOverride, evalOverride string) ([]mpc.TimeStep, []mpc.TimeStep) {
		t0 := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
		ctx := make([]mpc.TimeStep, 12)
		for i := range ctx {
			ctx[i] = mpc.TimeStep{
				Timestamp:     t0.Add(time.Duration(i*5) * time.Minute).Format(time.RFC3339),
				BGError:       180.0,
				HasBG:         true,
				BGSource:      "cgm",
				BasalRateUHr:  1.1,
				TimeSinceMeal: 300.0 + float64(i*5),
				OP5BasalState: ctxOverride,
			}
		}
		ev := make([]mpc.TimeStep, 18)
		for i := range ev {
			ev[i] = mpc.TimeStep{
				Timestamp:     t0.Add(time.Duration((12+i)*5) * time.Minute).Format(time.RFC3339),
				BGError:       180.0,
				HasBG:         true,
				BGSource:      "cgm",
				BasalRateUHr:  1.1,
				TimeSinceMeal: 360.0 + float64(i*5),
				OP5BasalState: evalOverride,
			}
		}
		return ctx, ev
	}

	// 1. Future evalHistory OP5 overrides must NOT leak into blind eval predictions.
	ctxClean, evClean := makeWindow("", "")
	predClean, _ := evaluateSingleWindow(mConfig, 83.91, ctxClean, evClean)

	for _, evalOverride := range []string{"automated_suspend", "automated_max"} {
		ctx, ev := makeWindow("", evalOverride)
		pred, _ := evaluateSingleWindow(mConfig, 83.91, ctx, ev)
		if len(pred) != len(predClean) {
			t.Fatalf("eval override %q: len mismatch %d vs %d", evalOverride, len(pred), len(predClean))
		}
		for i := range pred {
			if math.Abs(pred[i]-predClean[i]) > 1e-6 {
				t.Fatalf("eval override %q leaked into blind prediction at step %d: got %.6f want %.6f", evalOverride, i, pred[i], predClean[i])
			}
		}
	}

	// 2. Causal contextHistory OP5 overrides must still be honored during warmup
	// (showing up in diverged IOB and forward BG trajectory once eval runs).
	ctxSusp, evSusp := makeWindow("automated_suspend", "")
	predSuspCtx, _ := evaluateSingleWindow(mConfig, 83.91, ctxSusp, evSusp)
	ctxMax, evMax := makeWindow("automated_max", "")
	predMaxCtx, _ := evaluateSingleWindow(mConfig, 83.91, ctxMax, evMax)
	if math.Abs(predMaxCtx[len(predMaxCtx)-1]-predSuspCtx[len(predSuspCtx)-1]) < 1.0 {
		t.Fatalf("expected causal contextHistory OP5 overrides to affect forward trajectory: suspend=%.2f max=%.2f",
			predSuspCtx[len(predSuspCtx)-1], predMaxCtx[len(predMaxCtx)-1])
	}
}

func TestEvaluateSingleWindowHonorsVerifiedManualModeInEval(t *testing.T) {
	setupTestDB(t)

	autoCfg := struct {
		Name            string
		ModelType       string
		EnableLSTM      bool
		IsBaseline      bool
		EnableAutoBasal bool
	}{
		Name:            "Stubbington-Padova (Auto-Basal Sim)",
		ModelType:       "stubbington",
		EnableLSTM:      false,
		IsBaseline:      true,
		EnableAutoBasal: true,
	}
	manualCfg := autoCfg
	manualCfg.EnableAutoBasal = false

	makeWindow := func(evalOverride string) ([]mpc.TimeStep, []mpc.TimeStep) {
		t0 := time.Date(2026, 12, 20, 18, 0, 0, 0, time.UTC)
		ctx := make([]mpc.TimeStep, 12)
		for i := range ctx {
			ctx[i] = mpc.TimeStep{
				Timestamp:     t0.Add(time.Duration(i*5) * time.Minute).Format(time.RFC3339),
				BGError:       220.0,
				HasBG:         true,
				BGSource:      "cgm",
				BasalRateUHr:  1.0,
				TimeSinceMeal: 360.0 + float64(i*5),
			}
		}
		ev := make([]mpc.TimeStep, 24)
		for i := range ev {
			ev[i] = mpc.TimeStep{
				Timestamp:     t0.Add(time.Duration((12+i)*5) * time.Minute).Format(time.RFC3339),
				BGError:       220.0,
				HasBG:         true,
				BGSource:      "cgm",
				BasalRateUHr:  1.0,
				TimeSinceMeal: 420.0 + float64(i*5),
				OP5BasalState: evalOverride,
			}
		}
		return ctx, ev
	}

	ctxAuto, evAuto := makeWindow("")
	predAuto, _ := evaluateSingleWindow(autoCfg, 81.87, ctxAuto, evAuto)

	ctxMan, evMan := makeWindow("manual")
	predMan, _ := evaluateSingleWindow(autoCfg, 81.87, ctxMan, evMan)

	// 1. Verified "manual" eval bars must disable SimAB and stay noticeably higher
	// at BG=220 (where SmartAdjust ramps above the flat 1.0 U/hr scheduled basal).
	if predMan[len(predMan)-1] <= predAuto[len(predAuto)-1]+5.0 {
		t.Fatalf("expected verified manual mode in eval to disable SimAB and stay higher at BG=220: manual=%.2f auto=%.2f",
			predMan[len(predMan)-1], predAuto[len(predAuto)-1])
	}
	// When contextHistory is also marked "manual", ObservedBGAutoBasalRate holds
	// flat programmed basal identically to EnableAutoBasal=false, so the entire
	// forecast must match the EnableAutoBasal=false reference run bit-for-bit.
	for i := range ctxMan {
		ctxMan[i].OP5BasalState = "manual"
	}
	predManFull, _ := evaluateSingleWindow(autoCfg, 81.87, ctxMan, evMan)
	predManRef, _ := evaluateSingleWindow(manualCfg, 81.87, ctxMan, evMan)
	if len(predManFull) != len(predManRef) {
		t.Fatalf("len mismatch: manual=%d ref=%d", len(predManFull), len(predManRef))
	}
	for i := range predManFull {
		if math.Abs(predManFull[i]-predManRef[i]) > 1e-6 {
			t.Fatalf("manual eval diverged from EnableAutoBasal=false ref at step %d: got %.6f want %.6f", i, predManFull[i], predManRef[i])
		}
	}

	// 2. Unsynced tails (""), "automated_suspend", and "automated_max" must keep blind SimAB.
	for _, st := range []string{"automated_suspend", "automated_max"} {
		ctx, ev := makeWindow(st)
		pred, _ := evaluateSingleWindow(autoCfg, 81.87, ctx, ev)
		if len(pred) != len(predAuto) {
			t.Fatalf("state %q len mismatch: %d vs %d", st, len(pred), len(predAuto))
		}
		for i := range pred {
			if math.Abs(pred[i]-predAuto[i]) > 1e-6 {
				t.Fatalf("state %q leaked into blind SimAB at step %d: got %.6f want %.6f", st, i, pred[i], predAuto[i])
			}
		}
	}
}
