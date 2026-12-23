package main

import (
	"math"
	"testing"
	"time"

	"betadaemon/core/model/stubbington"
	"betadaemon/core/mpc"
)

func TestObservedBGAutoBasalRateModesAndSuspend(t *testing.T) {
	sm := stubbington.NewStubbingtonModel(83.91, 110.0, 1.1, 360.0)
	sm.EnableAutoBasal = true
	sm.AutoBasalGain = 1.5
	sm.SetAutoBasalConfig(1.2, 6.0, 110.0)
	sm.AutoBasalUpsideCapMult = stubbington.DefaultRolloutAutoBasalCapMult // 2.0x => 2.4 U/hr cap

	if got := sm.ObservedBGAutoBasalRate(280.0, 0.0, "automated_suspend"); got != 0.0 {
		t.Errorf("automated_suspend = %.4f, want 0.0", got)
	}
	if got := sm.ObservedBGAutoBasalRate(280.0, 0.0, "manual"); math.Abs(got-sm.BasalRateUHr) > 1e-9 {
		t.Errorf("manual = %.4f, want BasalRateUHr %.4f", got, sm.BasalRateUHr)
	}
	wantMax := math.Min(sm.AutoBasalUpsideCapMult*1.2, 6.0)
	if got := sm.ObservedBGAutoBasalRate(180.0, 0.0, "automated_max"); math.Abs(got-wantMax) > 1e-6 {
		t.Errorf("automated_max (IOB~0) = %.4f, want capped %.4f", got, wantMax)
	}
	// Falling fast enough that 60m predicted BG < TargetBG (130 + 60*(-0.5) = 100 < 110) must suspend.
	if got := sm.ObservedBGAutoBasalRate(130.0, -0.5, ""); got != 0.0 {
		t.Errorf("falling observed BG suspend = %.4f, want 0.0", got)
	}
	// High flat BG must boost above adaptive basal up to upsideCeiling.
	if got := sm.ObservedBGAutoBasalRate(300.0, 0.0, ""); got <= 1.2 || got > wantMax+1e-9 {
		t.Errorf("high flat BG rate = %.4f, want in (1.2, %.4f]", got, wantMax)
	}
}

func TestEvaluateSingleWindowWarmupUsesObservedBG(t *testing.T) {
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

	build := func(ctxBG float64) ([]mpc.TimeStep, []mpc.TimeStep) {
		t0 := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
		ctx := make([]mpc.TimeStep, 36) // 3h warmup
		for i := range ctx {
			bolus := 0.0
			if i == 0 {
				bolus = 4.0 // drags open-loop BG down while observed CGM stays at ctxBG
			}
			ctx[i] = mpc.TimeStep{
				Timestamp:     t0.Add(time.Duration(i*5) * time.Minute).Format(time.RFC3339),
				BGError:       ctxBG,
				HasBG:         true,
				BGSource:      "cgm",
				BasalRateUHr:  1.1,
				ActiveInsulin: bolus,
				TimeSinceMeal: 300.0 + float64(i*5),
			}
		}
		ev := make([]mpc.TimeStep, 24) // 2h blind eval starting from same anchor BG
		for i := range ev {
			ev[i] = mpc.TimeStep{
				Timestamp:     t0.Add(time.Duration((36+i)*5) * time.Minute).Format(time.RFC3339),
				BGError:       200.0,
				HasBG:         true,
				BGSource:      "cgm",
				BasalRateUHr:  1.1,
				TimeSinceMeal: 480.0 + float64(i*5),
			}
		}
		return ctx, ev
	}

	// Compare warmups anchored to the exact same final observed BG (200 mg/dL)
	// after 2.5h of either high observed CGM (280, keeps basal flowing) or low
	// observed CGM (85, suspends basal).
	ctxHigh, evHigh := build(280.0)
	ctxHigh[len(ctxHigh)-1].BGError = 200.0
	ctxLow, evLow := build(85.0)
	ctxLow[len(ctxLow)-1].BGError = 200.0

	predHigh, _ := evaluateSingleWindow(mConfig, 83.91, ctxHigh, evHigh)
	predLow, _ := evaluateSingleWindow(mConfig, 83.91, ctxLow, evLow)

	// Because W1 reads observed CGM BG during warmup, the high-CGM warmup must
	// carry more basal IOB momentum into t=0 and predict a meaningfully lower BG
	// during the blind eval window than the low-CGM (suspended) warmup.
	if predHigh[12] >= predLow[12]-5.0 {
		t.Fatalf("expected W1 high-CGM warmup to carry stronger basal momentum into eval (t+60m): high=%.2f low=%.2f",
			predHigh[12], predLow[12])
	}

	// Verify evalHistory OP5StateOverride still does not leak into blind eval.
	ctxLeak, evLeak := build(280.0)
	ctxLeak[len(ctxLeak)-1].BGError = 200.0
	for i := range evLeak {
		evLeak[i].OP5BasalState = "automated_suspend"
	}
	predLeak, _ := evaluateSingleWindow(mConfig, 83.91, ctxLeak, evLeak)
	for i := range predHigh {
		if math.Abs(predLeak[i]-predHigh[i]) > 1e-6 {
			t.Fatalf("future eval OP5StateOverride leaked at step %d: got %.6f want %.6f", i, predLeak[i], predHigh[i])
		}
	}
}
