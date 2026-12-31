package filter

import (
	"math"
	"testing"
	"time"

	"betadaemon/core/model/stubbington"
	"betadaemon/core/mpc"
	"betadaemon/core/solver"
)

func ismMeanAndStd(f *EnKF) (mean, std float64) {
	n := float64(len(f.Models))
	for _, sm := range f.Models {
		mean += sm.Params.ISM
	}
	mean /= n
	var variance float64
	for _, sm := range f.Models {
		d := sm.Params.ISM - mean
		variance += d * d
	}
	std = math.Sqrt(variance / float64(len(f.Models)-1))
	return mean, std
}

func setConvergedOldPodISM(f *EnKF, meanISM, targetStd float64) {
	n := len(f.Models)
	var specVar float64
	for i := 0; i < n && i < len(f.Specs); i++ {
		d := f.Specs[i].ISMScale - 1.0
		specVar += d * d
	}
	specStd := math.Sqrt(specVar / float64(n-1))
	baseISM := f.BaseISM
	if baseISM <= 0 {
		baseISM = 1.0
	}
	minISM, maxISM := 0.50*baseISM, 1.80*baseISM
	for i, sm := range f.Models {
		v := meanISM + (f.Specs[i].ISMScale-1.0)*(targetStd/specStd)
		if v < minISM {
			v = minISM
		} else if v > maxISM {
			v = maxISM
		}
		sm.SetOnlineISM(v)
	}
}

func TestEnKFHandleSiteChangeResetsISMInflatesSpreadAndPreservesDepot(t *testing.T) {
	baseISM := 0.855
	params := make([]float64, len(sparseUpdateTestParams))
	copy(params, sparseUpdateTestParams)
	params[0] = baseISM

	enkf := NewEnKF(81.87, 1.0, 360.0, 140.0, params, true)
	enkf.SetAges(65.0, 48.0)

	// Populate SC depots via a 10U bolus and 15 minutes of integration.
	t0 := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	for i := 0; i < 3; i++ {
		bolus := 0.0
		if i == 0 {
			bolus = 10.0
		}
		st := mpc.TimeStep{
			Timestamp:     t0.Add(time.Duration(i*5) * time.Minute).Format(time.RFC3339),
			BasalRateUHr:  1.0,
			TimeSinceMeal: 360.0,
			ActiveInsulin: bolus,
		}
		enkf.PredictStep(st, t0.Add(time.Duration(i*5)*time.Minute), 0.0)
	}

	// Push online ISM away from BaseISM and compress spread (simulating converged old pod).
	for i, sm := range enkf.Models {
		sm.SetOnlineISM(baseISM * (1.35 + 0.04*(enkf.Specs[i].ISMScale-1.0)))
	}
	enkf.RecentInnovations = []float64{-22.0, -18.5, -15.0}

	preMean, preStd := ismMeanAndStd(enkf)
	if math.Abs(preMean-1.35*baseISM) > 1e-6 {
		t.Fatalf("pre-reset mean ISM = %.6f, want %.6f", preMean, 1.35*baseISM)
	}

	// Snapshot SC depots, glucose/insulin states, and EGPOffset across all members.
	n := len(enkf.Models)
	stateCols := []int{
		stubbington.StateT1, stubbington.StateT2, stubbington.StateT3,
		stubbington.StateT4, stubbington.StateT5, stubbington.StateTLymph,
		stubbington.StateNia,
		stubbington.StateGp, stubbington.StateGt, stubbington.StateGcgm,
		stubbington.StateIp, stubbington.StateIl, stubbington.StateX, stubbington.StateXs,
	}
	preStates := make([][]float64, n)
	preEGP := make([]float64, n)
	for i, sm := range enkf.Models {
		preStates[i] = make([]float64, len(stateCols))
		for k, idx := range stateCols {
			preStates[i][k] = sm.State[idx]
		}
		preEGP[i] = sm.EGPOffset
	}
	if preStates[0][0]+preStates[0][3] <= 0 {
		t.Fatalf("expected non-zero SC insulin depot before HandleSiteChange")
	}

	enkf.HandleSiteChange()

	postMean, postStd := ismMeanAndStd(enkf)
	if math.Abs(postMean-baseISM) > 1e-9 {
		t.Errorf("post-reset mean ISM = %.9f, want BaseISM %.9f", postMean, baseISM)
	}
	if postStd <= preStd {
		t.Errorf("expected ISM spread to widen: preStd=%.6f postStd=%.6f", preStd, postStd)
	}
	wantStd := 0.25 * baseISM
	if math.Abs(postStd-wantStd) > 1e-6 {
		t.Errorf("post-reset ISM std = %.6f, want %.6f (±25%% 1σ prior)", postStd, wantStd)
	}

	minISM, maxISM := 0.50*baseISM, 1.80*baseISM
	minSeen, maxSeen := math.Inf(1), math.Inf(-1)
	for i, sm := range enkf.Models {
		if sm.Params.ISM < minISM-1e-12 || sm.Params.ISM > maxISM+1e-12 {
			t.Errorf("member %d ISM=%.6f outside clamp [%.6f, %.6f]", i, sm.Params.ISM, minISM, maxISM)
		}
		if sm.Params.ISM < minSeen {
			minSeen = sm.Params.ISM
		}
		if sm.Params.ISM > maxSeen {
			maxSeen = sm.Params.ISM
		}
		if math.Abs(sm.Liver.ISM-sm.Params.ISM) > 1e-12 {
			t.Errorf("member %d Liver.ISM=%.6f != Params.ISM=%.6f", i, sm.Liver.ISM, sm.Params.ISM)
		}
		if math.Abs(sm.Disposal.VmxMuscle-sm.Params.VmxMuscle*sm.Params.ISM) > 1e-12 {
			t.Errorf("member %d Disposal.VmxMuscle not synced to online ISM", i)
		}
		if math.Abs(sm.Disposal.VmxAdipose-sm.Params.VmxAdipose*sm.Params.ISM) > 1e-12 {
			t.Errorf("member %d Disposal.VmxAdipose not synced to online ISM", i)
		}
		if sm.SiteAgeHours != 0.0 {
			t.Errorf("member %d SiteAgeHours = %.2f, want 0.0", i, sm.SiteAgeHours)
		}
		if sm.EGPOffset != preEGP[i] {
			t.Errorf("member %d EGPOffset mutated: %.6f -> %.6f", i, preEGP[i], sm.EGPOffset)
		}
		for k, idx := range stateCols {
			if sm.State[idx] != preStates[i][k] {
				t.Errorf("member %d state[%d] mutated across HandleSiteChange: %.6f -> %.6f",
					i, idx, preStates[i][k], sm.State[idx])
			}
		}
	}
	if minSeen >= 0.65*baseISM || maxSeen <= 1.35*baseISM {
		t.Errorf("expected member ISMs to span ~[0.60, 1.40]*BaseISM, got [%.6f, %.6f] (BaseISM=%.3f)",
			minSeen, maxSeen, baseISM)
	}
	if len(enkf.RecentInnovations) != 0 {
		t.Errorf("expected RecentInnovations cleared, got len=%d", len(enkf.RecentInnovations))
	}
}

func TestEnKFHandleSiteChangeAcceleratesContinuousCGMConvergence(t *testing.T) {
	cases := []struct {
		name           string
		oldPotency     float64
		newPotency     float64
		minMAEReduce   float64 // minimum relative MAE improvement (1 - maeReset/maeNoReset)
		checkConverged func(t *testing.T, resetISM, targetISM float64)
	}{
		{
			name:         "switch_1.35x_to_0.75x_pod",
			oldPotency:   1.35,
			newPotency:   0.75,
			minMAEReduce: 0.20,
			checkConverged: func(t *testing.T, resetISM, targetISM float64) {
				t.Helper()
				if resetISM >= 0.93 {
					t.Errorf("withReset 6h ISM = %.3f, expected convergence < 0.93 (target %.3f)", resetISM, targetISM)
				}
			},
		},
		{
			name:         "switch_0.75x_to_1.35x_pod",
			oldPotency:   0.75,
			newPotency:   1.35,
			minMAEReduce: 0.20,
			checkConverged: func(t *testing.T, resetISM, targetISM float64) {
				t.Helper()
				if resetISM <= 1.065 {
					t.Errorf("withReset 6h ISM = %.3f, expected convergence > 1.065 (target %.3f)", resetISM, targetISM)
				}
			},
		},
		{
			name:         "neutral_1.00x_to_0.75x_spread_only",
			oldPotency:   1.00,
			newPotency:   0.75,
			minMAEReduce: 0.0,
			checkConverged: func(t *testing.T, resetISM, targetISM float64) {
				t.Helper()
				if resetISM >= 0.93 {
					t.Errorf("withReset 6h ISM = %.3f, expected convergence < 0.93 (target %.3f)", resetISM, targetISM)
				}
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			const weight = 81.87
			const basalRate = 1.0
			baseParams := make([]float64, len(sparseUpdateTestParams))
			copy(baseParams, sparseUpdateTestParams)
			baseParams[0] = 1.0

			plant := stubbington.NewStubbingtonModel(weight, 110.0, basalRate, 360.0)
			plant.ApplyTuning(baseParams)
			plant.EnableAutoBasal = false
			plant.InjectBG(120.0)
			plant.SetOnlineISM(tc.oldPotency * baseParams[0])
			scratch := solver.NewScratchBuffer(stubbington.NumStates)

			withReset := NewEnKF(weight, basalRate, 360.0, 120.0, baseParams, false)
			withoutReset := NewEnKF(weight, basalRate, 360.0, 120.0, baseParams, false)

			t0 := time.Date(2026, 12, 1, 8, 0, 0, 0, time.UTC)
			tsm := 360.0

			runOneStep := func(ts time.Time, carbs, bolus float64) float64 {
				localTS := ts.Local()
				hr := float64(localTS.Hour()) + float64(localTS.Minute())/60.0
				var sugars, fat, protein, fiber, gi float64
				if carbs > 0 {
					sugars = carbs * 0.3
					fat = 10.0
					protein = 15.0
					fiber = 3.0
					gi = 65.0
					tsm = 0.0
				}
				step := mpc.TimeStep{
					Timestamp:     ts.Format(time.RFC3339),
					BasalRateUHr:  basalRate,
					TimeSinceMeal: tsm,
					TimeSin:       math.Sin(2.0 * math.Pi * hr / 24.0),
					TimeCos:       math.Cos(2.0 * math.Pi * hr / 24.0),
					CarbsG:        carbs,
					SugarsG:       sugars,
					FatG:          fat,
					ProteinG:      protein,
					FiberG:        fiber,
					GlycemicIndex: gi,
					ActiveInsulin: bolus,
				}
				plant.SetBasalRate(basalRate)
				plant.SetWallClockHour(hr)
				plant.SetTimeSinceMeal(tsm)
				if carbs > 0 {
					plant.AddMeal(carbs, sugars, fat, protein, fiber, gi)
				}
				if bolus > 0 {
					plant.AddInsulin(bolus)
				}
				for sub := 0.0; sub < 5.0; sub += 1.0 {
					next := solver.IntegrateFast(sub, plant.GetStateVector(), 1.0, plant.EquationsInto, scratch)
					plant.SetStateVector(next)
					plant.AdvanceForcingClocks(1.0)
				}
				cgmObs := plant.GetBG()
				tsm += 5.0

				withReset.PredictStep(step, ts, 0.0)
				withoutReset.PredictStep(step, ts, 0.0)
				withReset.AssimilateObservationWithContext(cgmObs, "cgm", ObservationContext{ObsTime: ts})
				withoutReset.AssimilateObservationWithContext(cgmObs, "cgm", ObservationContext{ObsTime: ts})
				return cgmObs
			}

			// Warm up 6 steps (30 min) on continuous CGM so hasCGM and lastCGMObsTime are set.
			const warmSteps = 6
			for i := 0; i < warmSteps; i++ {
				runOneStep(t0.Add(time.Duration(i*5)*time.Minute), 0.0, 0.0)
			}

			// Represent a converged old-pod ensemble at oldPotency*BaseISM with steady-state floor std=0.12*BaseISM.
			setConvergedOldPodISM(withReset, tc.oldPotency*baseParams[0], 0.12*baseParams[0])
			setConvergedOldPodISM(withoutReset, tc.oldPotency*baseParams[0], 0.12*baseParams[0])

			// Site change at step warmSteps: plant switches to newPotency; only withReset calls HandleSiteChange().
			plant.SetOnlineISM(tc.newPotency * baseParams[0])
			withReset.HandleSiteChange()

			const postSteps = 72 // 6 hours
			targetISM := tc.newPotency * baseParams[0]
			var errSumReset, errSumNoReset float64
			var ism3hReset, ism3hNoReset float64
			for j := 0; j < postSteps; j++ {
				ts := t0.Add(time.Duration((warmSteps+j)*5) * time.Minute)
				var carbs, bolus float64
				if j == 2 || j == 38 {
					carbs, bolus = 45.0, 6.0
				}
				runOneStep(ts, carbs, bolus)

				rISM := withReset.MeanISM()
				nrISM := withoutReset.MeanISM()
				errSumReset += math.Abs(rISM - targetISM)
				errSumNoReset += math.Abs(nrISM - targetISM)
				if j == 35 { // +3h
					ism3hReset = rISM
					ism3hNoReset = nrISM
				}
			}

			maeReset := errSumReset / float64(postSteps)
			maeNoReset := errSumNoReset / float64(postSteps)
			endReset := withReset.MeanISM()
			endNoReset := withoutReset.MeanISM()

			t.Logf("%s: 3h ISM reset=%.3f noReset=%.3f | 6h ISM reset=%.3f noReset=%.3f | 6h MAE reset=%.3f noReset=%.3f (target=%.3f)",
				tc.name, ism3hReset, ism3hNoReset, endReset, endNoReset, maeReset, maeNoReset, targetISM)

			if maeReset >= maeNoReset*(1.0-tc.minMAEReduce) {
				t.Errorf("expected 6h ISM MAE with HandleSiteChange (%.4f) <= %.2f * withoutReset (%.4f)",
					maeReset, 1.0-tc.minMAEReduce, maeNoReset)
			}
			if math.Abs(ism3hReset-targetISM) >= math.Abs(ism3hNoReset-targetISM) {
				t.Errorf("expected closer 3h ISM with HandleSiteChange: reset=%.3f noReset=%.3f target=%.3f",
					ism3hReset, ism3hNoReset, targetISM)
			}
			// Under H2_C3_Hep84 + UVA0_F180_COB, noReset also converges close to target
			// by 6h; allow 0.04 parity tolerance on the final tick while keeping strict
			// superiority on both 3h convergence (0.855 vs 0.949) and 6h MAE (0.109 vs 0.222).
			if math.Abs(endReset-targetISM) > math.Abs(endNoReset-targetISM)+0.04 {
				t.Errorf("expected 6h ISM with HandleSiteChange within 0.04 of noReset: reset=%.3f noReset=%.3f target=%.3f",
					endReset, endNoReset, targetISM)
			}
			tc.checkConverged(t, endReset, targetISM)
		})
	}
}

func TestEnKFHandleSiteChangePreservesSparseFingerstickGating(t *testing.T) {
	baseISM := 0.855
	params := make([]float64, len(sparseUpdateTestParams))
	copy(params, sparseUpdateTestParams)
	params[0] = baseISM

	enkf := NewEnKF(81.87, 1.0, 360.0, 140.0, params, false)
	t0 := time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC)

	// Warm-start fingerstick observation
	enkf.AssimilateObservationWithContext(140.0, "fingerstick", ObservationContext{ObsTime: t0})

	// Site change resets online ISM back to BaseISM with widened spread
	enkf.HandleSiteChange()

	// Advance 90 minutes with a meal + bolus
	for i := 0; i < 18; i++ {
		ts := t0.Add(time.Duration(i*5) * time.Minute)
		step := mpc.TimeStep{
			Timestamp:     ts.Format(time.RFC3339),
			BasalRateUHr:  1.0,
			TimeSinceMeal: float64(i * 5),
		}
		if i == 1 {
			step.CarbsG = 50.0
			step.GlycemicIndex = 65.0
			step.ActiveInsulin = 5.0
		}
		enkf.PredictStep(step, ts, 0.0)
	}

	preSnap := snapshotHiddenStates(enkf)
	obsTime := t0.Add(90 * time.Minute)
	priorMean, _, _, _, _ := enkf.Summary("fingerstick")
	diag := enkf.AssimilateObservationWithContext(priorMean+60.0, "fingerstick", ObservationContext{ObsTime: obsTime})

	if !diag.SparseGated || diag.SparseReason != "fingerstick_only" {
		t.Fatalf("expected SparseGated=true reason=fingerstick_only, got SparseGated=%v reason=%q",
			diag.SparseGated, diag.SparseReason)
	}
	if diag.PreISM != diag.PostISM {
		t.Errorf("expected PreISM == PostISM across sparse fingerstick update, got %.6f -> %.6f", diag.PreISM, diag.PostISM)
	}
	preSnap.assertUnchanged(t, enkf, "post-site-change sparse fingerstick")
}

func TestEnKFHandleSiteChangeSoft50RollingISM(t *testing.T) {
	baseISM := 1.00
	params := make([]float64, len(sparseUpdateTestParams))
	copy(params, sparseUpdateTestParams)
	params[0] = baseISM

	// 1. Upward multi-day drift: RollingISM rises above BaseISM, HandleSiteChange
	// soft-blends 50% toward RollingISM while widening spread to ~25% and preserving depots.
	enkfUp := NewEnKF(81.87, 1.0, 360.0, 140.0, params, true)
	enkfUp.SetAges(60.0, 48.0)
	if math.Abs(enkfUp.RollingISM()-baseISM) > 1e-12 {
		t.Fatalf("initial RollingISM = %.6f, want BaseISM %.6f", enkfUp.RollingISM(), baseISM)
	}
	setConvergedOldPodISM(enkfUp, 1.45*baseISM, 0.05)
	// Advance 4 days of dense non-sparse assimilation steps.
	for step := 0; step < 4*288; step++ {
		enkfUp.updateRollingISM(5.0)
	}
	rollUp := enkfUp.RollingISM()
	if rollUp <= baseISM+0.15 {
		t.Fatalf("expected upward RollingISM drift > %.2f, got %.4f", baseISM+0.15, rollUp)
	}
	// Verify Clone preserves RollingISM.
	cloned := enkfUp.Clone()
	if math.Abs(cloned.RollingISM()-rollUp) > 1e-12 {
		t.Fatalf("Clone() RollingISM = %.6f, want %.6f", cloned.RollingISM(), rollUp)
	}
	// Verify inRetroReplay does not advance rollingISM.
	enkfUp.inRetroReplay = true
	setConvergedOldPodISM(enkfUp, 1.80*baseISM, 0.05)
	enkfUp.updateRollingISM(5.0)
	enkfUp.inRetroReplay = false
	if math.Abs(enkfUp.RollingISM()-rollUp) > 1e-12 {
		t.Fatalf("inRetroReplay mutated RollingISM: got %.6f, want %.6f", enkfUp.RollingISM(), rollUp)
	}

	// Populate SC depot & EGPOffset before site change.
	enkfUp.Models[0].AddInsulin(5.0)
	enkfUp.Models[0].EGPOffset = 0.25
	preT1 := enkfUp.Models[0].State[stubbington.StateT1]
	wantResetUp := 0.50*rollUp + 0.50*baseISM
	enkfUp.HandleSiteChange()
	postMeanUp, postStdUp := ismMeanAndStd(enkfUp)
	if math.Abs(postMeanUp-wantResetUp) > 1e-6 {
		t.Errorf("upward HandleSiteChange mean = %.6f, want 0.5*roll+0.5*base = %.6f", postMeanUp, wantResetUp)
	}
	if math.Abs(postStdUp-0.25*wantResetUp) > 1e-4 {
		t.Errorf("upward HandleSiteChange std = %.6f, want ~%.6f", postStdUp, 0.25*wantResetUp)
	}
	if enkfUp.Models[0].State[stubbington.StateT1] != preT1 || enkfUp.Models[0].EGPOffset != 0.25 {
		t.Errorf("HandleSiteChange failed to preserve SC depot / EGPOffset")
	}

	// 2. Downward multi-day drift: RollingISM falls below BaseISM.
	enkfDn := NewEnKF(81.87, 1.0, 360.0, 140.0, params, true)
	setConvergedOldPodISM(enkfDn, 0.60*baseISM, 0.05)
	for step := 0; step < 4*288; step++ {
		enkfDn.updateRollingISM(5.0)
	}
	rollDn := enkfDn.RollingISM()
	if rollDn >= baseISM-0.12 {
		t.Fatalf("expected downward RollingISM drift < %.2f, got %.4f", baseISM-0.12, rollDn)
	}
	wantResetDn := 0.50*rollDn + 0.50*baseISM
	enkfDn.HandleSiteChange()
	postMeanDn, _ := ismMeanAndStd(enkfDn)
	if math.Abs(postMeanDn-wantResetDn) > 1e-6 {
		t.Errorf("downward HandleSiteChange mean = %.6f, want %.6f", postMeanDn, wantResetDn)
	}

	// 3. Upper/lower clamp check ([0.65*BaseISM, 1.50*BaseISM]).
	enkfHi := NewEnKF(81.87, 1.0, 360.0, 140.0, params, true)
	setConvergedOldPodISM(enkfHi, 1.80*baseISM, 0.05)
	for step := 0; step < 30*288; step++ {
		enkfHi.updateRollingISM(5.0)
	}
	if enkfHi.RollingISM() > 1.50*baseISM+1e-9 {
		t.Errorf("RollingISM exceeded upper clamp: %.6f > %.6f", enkfHi.RollingISM(), 1.50*baseISM)
	}
	enkfLo := NewEnKF(81.87, 1.0, 360.0, 140.0, params, true)
	setConvergedOldPodISM(enkfLo, 0.50*baseISM, 0.05)
	for step := 0; step < 30*288; step++ {
		enkfLo.updateRollingISM(5.0)
	}
	if enkfLo.RollingISM() < 0.65*baseISM-1e-9 {
		t.Errorf("RollingISM below lower clamp: %.6f < %.6f", enkfLo.RollingISM(), 0.65*baseISM)
	}
}
