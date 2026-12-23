package mpc

import (
	"math"
	"testing"

	"betadaemon/core/model/stubbington"
)

func TestManualDuringExtendedWavesReEnablesAutoBasal(t *testing.T) {
	newModel := func(enableAB, manualDuringWave bool) *stubbington.StubbingtonModel {
		sm := stubbington.NewStubbingtonModel(83.9, 110.0, 1.25, 240.0)
		sm.EnableAutoBasal = enableAB
		sm.ManualDuringExtendedWaves = manualDuringWave
		sm.AutoBasalGain = 1.5
		sm.AdaptiveBasalRateUHr = 1.25
		sm.MaxAutoBasalRateUHr = 6.0
		sm.TargetBG = 110.0
		sm.AutoBasalUpsideCapMult = stubbington.DefaultRolloutAutoBasalCapMult
		sm.InjectBG(165.0)
		return sm
	}

	// Clone must preserve ManualDuringExtendedWaves.
	orig := newModel(true, true)
	cloned := orig.Clone().(*stubbington.StubbingtonModel)
	if !cloned.ManualDuringExtendedWaves {
		t.Fatal("Clone() did not preserve ManualDuringExtendedWaves")
	}

	// 1. With NO extended wave, ManualDuringExtendedWaves leaves AutoBasal enabled for all 600m.
	zeroSched := DoseSchedule{}
	mAlwaysAB := newModel(true, false)
	mWaveAB := newModel(true, true)
	mAlwaysManual := newModel(false, false)
	tAlwaysAB, _ := PredictScheduleTrajectory(mAlwaysAB, zeroSched, 360, 41, 36, 15.6, 9.2, 3.6, 55)
	tWaveAB, _ := PredictScheduleTrajectory(mWaveAB, zeroSched, 360, 41, 36, 15.6, 9.2, 3.6, 55)
	tAlwaysManual, _ := PredictScheduleTrajectory(mAlwaysManual, zeroSched, 360, 41, 36, 15.6, 9.2, 3.6, 55)
	for i := range tAlwaysAB {
		if math.Abs(tWaveAB[i]-tAlwaysAB[i]) > 1e-6 {
			t.Fatalf("no-wave step %d: ManualDuringExtendedWaves trajectory %.3f != AutoBasal %.3f", i, tWaveAB[i], tAlwaysAB[i])
		}
	}
	if tAlwaysManual[len(tAlwaysManual)-1]-tWaveAB[len(tWaveAB)-1] < 20.0 {
		t.Fatalf("expected AutoBasal to suppress unbolused meal vs manual (manual=%.1f waveAB=%.1f)",
			tAlwaysManual[len(tAlwaysManual)-1], tWaveAB[len(tWaveAB)-1])
	}

	// 2. With a 120m extended wave (0..120m):
	//    - During wave (0..120m), matches full Manual Mode identically.
	//    - After wave completes (125..360m), AutoBasal re-enables and suppresses the post-wave climb vs Manual Mode.
	waveSched := DoseSchedule{
		ExtendedWaves: []ExtendedWave{{StartMin: 0, DurationMin: 120, TotalUnits: 2.0}},
	}
	mManWave := newModel(false, false)
	mDynWave := newModel(true, true)
	tManWave, _ := PredictScheduleTrajectory(mManWave, waveSched, 360, 60, 30, 25, 20, 2, 55)
	tDynWave, _ := PredictScheduleTrajectory(mDynWave, waveSched, 360, 60, 30, 25, 20, 2, 55)

	for m := 0; m <= 120; m += 5 {
		idx := m / 5
		if math.Abs(tDynWave[idx]-tManWave[idx]) > 1e-6 {
			t.Fatalf("during wave t=%dm: dyn=%.4f != manual=%.4f", m, tDynWave[idx], tManWave[idx])
		}
	}
	if !(tDynWave[len(tDynWave)-1] < tManWave[len(tManWave)-1]-5.0) {
		t.Errorf("expected AutoBasal after wave completion to lower 360m BG vs staying Manual: dyn=%.1f manual=%.1f",
			tDynWave[len(tDynWave)-1], tManWave[len(tManWave)-1])
	}
	// Model state must be restored cleanly after PredictScheduleTrajectory returns.
	if !mDynWave.EnableAutoBasal || math.Abs(mDynWave.BasalRateUHr-1.25) > 1e-9 {
		t.Errorf("model state not restored after rollout: EnableAutoBasal=%v BasalRateUHr=%.3f",
			mDynWave.EnableAutoBasal, mDynWave.BasalRateUHr)
	}
}
