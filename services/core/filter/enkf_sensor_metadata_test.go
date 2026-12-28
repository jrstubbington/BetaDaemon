package filter

import (
	"math"
	"testing"
	"time"

	"betadaemon/core/mpc"
	"betadaemon/pkg/glucose"
)

func sensorMetaTestParams() []float64 {
	return []float64{
		0.855, 1.134, 0.880, 1.0, 1.0, 0.0, 1.0, 1.0, 1.5, 1.0,
		0.002, 0.005, 0.0, 1.0, 0.15, 1.0, 1.107, 1.0, 0.20, 0.0,
	}
}

func TestEnKFSensorMetadataLegacyNoiseCurves(t *testing.T) {
	baseParams := sensorMetaTestParams()
	t0 := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	obsValues := []float64{45, 70, 100, 111, 120, 160, 200, 300, 450, 600}

	defaultCGM := glucose.DefaultCGM()
	defaultBGM := glucose.DefaultBGM()

	for _, y := range obsValues {
		wantCGM := math.Max(8.0, 0.08*y)
		wantBGM := math.Max(4.0, 0.025*y)

		// CGM: nil Meta with "cgm", "", and unknown source must match DefaultCGM() and max(8, 0.08*y).
		for _, src := range []string{glucose.SourceCGM, "", "unknown_legacy"} {
			fNil := NewEnKF(81.87, 1.0, 360.0, 130.0, baseParams, true)
			fDef := NewEnKF(81.87, 1.0, 360.0, 130.0, baseParams, true)

			dNil := fNil.AssimilateObservationWithContext(y, src, ObservationContext{ObsTime: t0})
			dDef := fDef.AssimilateObservationWithContext(y, src, ObservationContext{ObsTime: t0, Meta: &defaultCGM})

			if dNil.ObsSigma != wantCGM {
				t.Fatalf("CGM(src=%q, y=%.1f) nil Meta ObsSigma = %.12f, want %.12f", src, y, dNil.ObsSigma, wantCGM)
			}
			if dDef.ObsSigma != wantCGM {
				t.Fatalf("CGM(src=%q, y=%.1f) DefaultCGM ObsSigma = %.12f, want %.12f", src, y, dDef.ObsSigma, wantCGM)
			}
			if dNil != dDef {
				t.Fatalf("CGM(src=%q, y=%.1f) diagnostics mismatch:\n nil=%+v\n def=%+v", src, y, dNil, dDef)
			}
		}

		// BGM: nil Meta with "fingerstick" and "fingerstick_hi" must match DefaultBGM() and legacy max(4, 0.025*y).
		for _, src := range []string{glucose.SourceFingerstick, glucose.SourceFingerstickHI} {
			fNil := NewEnKF(81.87, 1.0, 360.0, 130.0, baseParams, false)
			fDef := NewEnKF(81.87, 1.0, 360.0, 130.0, baseParams, false)

			dNil := fNil.AssimilateObservationWithContext(y, src, ObservationContext{ObsTime: t0})
			dDef := fDef.AssimilateObservationWithContext(y, src, ObservationContext{ObsTime: t0, Meta: &defaultBGM})

			if dNil.ObsSigma != wantBGM {
				t.Fatalf("BGM(src=%q, y=%.1f) nil Meta ObsSigma = %.12f, want %.12f", src, y, dNil.ObsSigma, wantBGM)
			}
			if dDef.ObsSigma != wantBGM {
				t.Fatalf("BGM(src=%q, y=%.1f) DefaultBGM ObsSigma = %.12f, want %.12f", src, y, dDef.ObsSigma, wantBGM)
			}
			if dNil != dDef {
				t.Fatalf("BGM(src=%q, y=%.1f) diagnostics mismatch:\n nil=%+v\n def=%+v", src, y, dNil, dDef)
			}
		}
	}
}

func TestEnKFSensorMetadataKindRoutingAndCensorHigh(t *testing.T) {
	baseParams := sensorMetaTestParams()
	t0 := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)

	// Advance models with a carb meal so plasma BG diverges from interstitial CGM BG.
	advanceWithMeal := func(autoBasal bool) *EnKF {
		f := NewEnKF(81.87, 1.0, 360.0, 120.0, baseParams, autoBasal)
		f.PredictStep(mpc.TimeStep{BasalRateUHr: 1.0, TimeSinceMeal: 0, CarbsG: 60.0, GlycemicIndex: 75}, t0, 0)
		for i := 1; i <= 4; i++ {
			f.PredictStep(mpc.TimeStep{BasalRateUHr: 1.0, TimeSinceMeal: float64(i * 5)}, t0.Add(time.Duration(i*5)*time.Minute), 0)
		}
		return f
	}

	// 1. "fingerstick_hi" (KindBGM + CensorHigh) and explicit KindBGM Meta must match legacy "fingerstick" bit-for-bit.
	obsTime := t0.Add(25 * time.Minute)
	fLegacyFS := advanceWithMeal(false)
	fFSHi := advanceWithMeal(false)
	fKindOnlyBGM := advanceWithMeal(false)

	dLegacy := fLegacyFS.AssimilateObservationWithContext(220.0, glucose.SourceFingerstick, ObservationContext{ObsTime: obsTime})
	dHi := fFSHi.AssimilateObservationWithContext(220.0, glucose.SourceFingerstickHI, ObservationContext{ObsTime: obsTime})
	dKindOnly := fKindOnlyBGM.AssimilateObservationWithContext(220.0, "", ObservationContext{
		ObsTime: obsTime,
		Meta:    &glucose.SensorMetadata{Kind: glucose.KindBGM},
	})

	if !dLegacy.SparseGated || dLegacy.SparseReason != "fingerstick_only" {
		t.Fatalf("expected legacy fingerstick to be sparse-gated (fingerstick_only), got %+v", dLegacy)
	}
	if dHi.PriorMean != dLegacy.PriorMean || dHi.ObsSigma != dLegacy.ObsSigma || dHi.PostMean != dLegacy.PostMean ||
		dHi.PostStd != dLegacy.PostStd || dHi.SparseGated != dLegacy.SparseGated || dHi.SparseReason != dLegacy.SparseReason {
		t.Fatalf("fingerstick_hi assimilation diverged from fingerstick:\n hi=%+v\n fs=%+v", dHi, dLegacy)
	}
	if dKindOnly.PriorMean != dLegacy.PriorMean || dKindOnly.ObsSigma != dLegacy.ObsSigma || dKindOnly.PostMean != dLegacy.PostMean ||
		dKindOnly.PostStd != dLegacy.PostStd || dKindOnly.SparseGated != dLegacy.SparseGated || dKindOnly.SparseReason != dLegacy.SparseReason {
		t.Fatalf("KindBGM metadata assimilation diverged from fingerstick:\n meta=%+v\n fs=%+v", dKindOnly, dLegacy)
	}

	// 2. Summary and RolloutModelWithSchedule treat "fingerstick_hi" as BGM (plasma), matching "fingerstick".
	fCheck := advanceWithMeal(false)
	mFS, lFS, hFS, _, _ := fCheck.Summary(glucose.SourceFingerstick)
	mHI, lHI, hHI, _, _ := fCheck.Summary(glucose.SourceFingerstickHI)
	mCGM, _, _, _, _ := fCheck.Summary(glucose.SourceCGM)
	if mFS != mHI || lFS != lHI || hFS != hHI {
		t.Fatalf("Summary(fingerstick_hi)=(%.6f,%.6f,%.6f) != Summary(fingerstick)=(%.6f,%.6f,%.6f)", mHI, lHI, hHI, mFS, lFS, hFS)
	}
	if math.Abs(mFS-mCGM) < 0.5 {
		t.Fatalf("expected plasma (%.3f) and interstitial CGM (%.3f) to diverge post-meal", mFS, mCGM)
	}
	postModel := fCheck.PosteriorMeanModel()
	rollFS := RolloutModelWithSchedule(postModel, 4, nil, glucose.SourceFingerstick)
	rollHI := RolloutModelWithSchedule(postModel, 4, nil, glucose.SourceFingerstickHI)
	if len(rollFS) != len(rollHI) {
		t.Fatalf("rollout length mismatch: %d vs %d", len(rollFS), len(rollHI))
	}
	for i := range rollFS {
		if rollFS[i] != rollHI[i] {
			t.Fatalf("Rollout[%d]: fingerstick_hi=%.6f != fingerstick=%.6f", i, rollHI[i], rollFS[i])
		}
	}

	// 3. Custom SensorMetadata overrides NoiseSigma cleanly.
	customMeta := glucose.SensorMetadata{Kind: glucose.KindCGM, NoiseFloor: 6.0, NoiseRel: 0.05}
	fCustom := advanceWithMeal(true)
	fDefault := advanceWithMeal(true)
	dCustom := fCustom.AssimilateObservationWithContext(200.0, glucose.SourceCGM, ObservationContext{ObsTime: obsTime, Meta: &customMeta})
	dDefault := fDefault.AssimilateObservationWithContext(200.0, glucose.SourceCGM, ObservationContext{ObsTime: obsTime})
	if dCustom.ObsSigma != 10.0 { // max(6.0, 0.05*200) = 10.0
		t.Fatalf("custom ObsSigma = %.6f, want 10.0", dCustom.ObsSigma)
	}
	if dDefault.ObsSigma != 16.0 { // max(8.0, 0.08*200) = 16.0
		t.Fatalf("default CGM ObsSigma = %.6f, want 16.0", dDefault.ObsSigma)
	}
	// Verify tighter PostStd contraction at zero innovation (isolates ObsSigma from NIS>4.0 surprise inflation).
	fCustomEq := advanceWithMeal(true)
	fDefaultEq := advanceWithMeal(true)
	eqBG, _, _, _, _ := fCustomEq.Summary(glucose.SourceCGM)
	dCustomEq := fCustomEq.AssimilateObservationWithContext(eqBG, glucose.SourceCGM, ObservationContext{ObsTime: obsTime, Meta: &customMeta})
	dDefaultEq := fDefaultEq.AssimilateObservationWithContext(eqBG, glucose.SourceCGM, ObservationContext{ObsTime: obsTime})
	if dCustomEq.Inflated || dDefaultEq.Inflated {
		t.Fatalf("zero-innovation contraction check unexpectedly inflated: custom=%v default=%v", dCustomEq.Inflated, dDefaultEq.Inflated)
	}
	if dCustomEq.PostStd >= dDefaultEq.PostStd {
		t.Fatalf("tighter custom sensor noise should yield tighter PostStd: custom=%.4f default=%.4f", dCustomEq.PostStd, dDefaultEq.PostStd)
	}
}
