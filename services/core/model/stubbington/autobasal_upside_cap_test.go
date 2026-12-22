package stubbington

import (
	"math"
	"testing"
)

func TestAutoBasalUpsideCapMult(t *testing.T) {
	newModel := func(capMult float64) *StubbingtonModel {
		m := NewStubbingtonModel(83.91, 110.0, 1.25, 360.0)
		m.EnableAutoBasal = true
		m.AutoBasalGain = 1.5
		m.SetAutoBasalConfig(1.25, 6.0, 110.0)
		m.AutoBasalUpsideCapMult = capMult
		return m
	}

	// 1. High BG (280 mg/dL, IOB=0): default (0 => 4.0x) surges well above 2.0x adaptive (2.50 U/hr),
	//    while DefaultRolloutAutoBasalCapMult (2.0) caps both automated and automated_max at 2.50 U/hr.
	mDefault := newModel(0.0)
	mDefault.InjectBG(280.0)
	mCapped := newModel(DefaultRolloutAutoBasalCapMult)
	mCapped.InjectBG(280.0)

	defaultAuto := mDefault.effectiveBasalRate(280.0)
	cappedAuto := mCapped.effectiveBasalRate(280.0)
	wantCap := 2.0 * 1.25
	if defaultAuto <= wantCap {
		t.Fatalf("expected default automated rate (%.3f) > %.3f at 280 mg/dL", defaultAuto, wantCap)
	}
	if math.Abs(cappedAuto-wantCap) > 1e-9 {
		t.Errorf("capped automated rate at 280 mg/dL = %.4f, want %.4f", cappedAuto, wantCap)
	}

	mDefault.OP5StateOverride = "automated_max"
	mCapped.OP5StateOverride = "automated_max"
	defaultMax := mDefault.effectiveBasalRate(280.0)
	cappedMax := mCapped.effectiveBasalRate(280.0)
	if defaultMax <= wantCap {
		t.Fatalf("expected default automated_max rate (%.3f) > %.3f", defaultMax, wantCap)
	}
	if math.Abs(cappedMax-wantCap) > 1e-9 {
		t.Errorf("capped automated_max rate = %.4f, want %.4f", cappedMax, wantCap)
	}

	// 2. Hypo suspension stays untouched (0.0 U/hr).
	mCapped.OP5StateOverride = "automated_suspend"
	if got := mCapped.effectiveBasalRate(280.0); got != 0.0 {
		t.Errorf("automated_suspend with upside cap = %.4f, want 0.0", got)
	}

	mCapped.OP5StateOverride = ""
	mCapped.InjectBG(60.0)
	if got := mCapped.effectiveBasalRate(60.0); got != 0.0 {
		t.Errorf("hypo BG=60 with upside cap = %.4f, want 0.0", got)
	}

	// Falling BG toward hypo (G=90, 15m G_cgm slope=-1.0 => gPred=30 <= 65 -> 0.0 U/hr).
	mCapped.InjectBG(90.0)
	mCapped.SeedCGMHistory(100.0, -1.0)
	if got := mCapped.effectiveBasalRate(90.0); got != 0.0 {
		t.Errorf("falling BG=90 (gPred<65) with upside cap = %.4f, want 0.0", got)
	}

	// 3. Below-target ramp-down (G=90 flat, gPred < 110) is bit-identical to default.
	mDefRamp := newModel(0.0)
	mDefRamp.InjectBG(90.0)
	mCapRamp := newModel(DefaultRolloutAutoBasalCapMult)
	mCapRamp.InjectBG(90.0)
	if got, want := mCapRamp.effectiveBasalRate(90.0), mDefRamp.effectiveBasalRate(90.0); got != want {
		t.Errorf("below-target ramp-down differed: capped=%.9f default=%.9f", got, want)
	}

	// 4. Clone preserves AutoBasalUpsideCapMult.
	cloned := mCapped.Clone().(*StubbingtonModel)
	if cloned.AutoBasalUpsideCapMult != DefaultRolloutAutoBasalCapMult {
		t.Errorf("Clone() lost AutoBasalUpsideCapMult: got %.2f, want %.2f",
			cloned.AutoBasalUpsideCapMult, DefaultRolloutAutoBasalCapMult)
	}
}
