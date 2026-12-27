package optimizer

import (
	"math"
	"math/rand"
	"testing"
	"time"

	"betadaemon/core/model/stubbington"
	"betadaemon/core/mpc"
	"betadaemon/core/solver"
)

func generateSyntheticTimeline(hours int, true4 []float64, sparseFingerstick bool, noiseStd float64, seed int64) []mpc.TimeStep {
	const weight = 81.87
	const basal = 0.75
	stepsCount := hours * 12

	trueFull := ExpandMAPParams(DefaultStubbingtonParams(), true4)
	m := stubbington.NewStubbingtonModel(weight, 110.0, basal, 360.0)
	m.ApplyTuning(trueFull)
	m.EnableAutoBasal = !sparseFingerstick
	m.InjectBG(120.0)

	scratch := solver.NewScratchBuffer(stubbington.NumStates)
	rng := rand.New(rand.NewSource(seed))
	startTime := time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)

	timeline := make([]mpc.TimeStep, stepsCount)
	tsm := 360.0

	// Sparse fingerstick hours per day: wake (7:00), pre-lunch (12:00), post-lunch (14:00),
	// pre-dinner (18:00), post-dinner (20:30), bedtime (23:00)
	fsSlots := map[int]bool{
		7 * 12:  true,
		12 * 12: true,
		14 * 12: true,
		18 * 12: true,
		20*12 + 6: true,
		23 * 12: true,
	}

	for i := 0; i < stepsCount; i++ {
		t := startTime.Add(time.Duration(i*5) * time.Minute)
		hour := float64(t.Hour()) + float64(t.Minute())/60.0
		todStep := i % 288

		var carbs, sugars, fat, prot, bolus float64
		switch todStep {
		case 7*12 + 3: // 07:15 breakfast: 50g carbs + 4U
			carbs, sugars, fat, prot, bolus = 50, 12, 10, 18, 4.0
		case 12*12 + 3: // 12:15 lunch: 65g carbs + 5U
			carbs, sugars, fat, prot, bolus = 65, 15, 18, 25, 5.0
		case 18*12 + 3: // 18:15 dinner: 80g carbs + 6U
			carbs, sugars, fat, prot, bolus = 80, 18, 25, 30, 6.0
		}

		if carbs > 0 {
			tsm = 0
		} else {
			tsm += 5
		}

		m.SetBasalRate(basal)
		m.SetTimeSinceMeal(tsm)
		m.SetWallClockHour(hour)
		if carbs > 0 {
			m.AddMeal(carbs, sugars, fat, prot, 4.0, 55.0)
		}
		if bolus > 0 {
			m.AddInsulin(bolus)
		}

		// Record observation before integrating step i -> i+1 (matches replay loop order)
		var trueObs float64
		if sparseFingerstick {
			trueObs = m.GetPlasmaBG()
		} else {
			trueObs = m.GetBG()
		}
		hasBG := !sparseFingerstick || i == 0 || fsSlots[todStep]
		obs := 0.0
		src := ""
		if hasBG {
			obs = math.Max(40.0, trueObs+rng.NormFloat64()*noiseStd)
			if sparseFingerstick {
				src = "fingerstick"
			} else {
				src = "cgm"
			}
		}

		timeline[i] = mpc.TimeStep{
			Timestamp:     t.Format(time.RFC3339),
			BGError:       obs,
			HasBG:         hasBG,
			BGSource:      src,
			CarbsG:        carbs,
			SugarsG:       sugars,
			FatG:          fat,
			ProteinG:      prot,
			FiberG:        4.0,
			GlycemicIndex: 55.0,
			ActiveInsulin: bolus,
			BasalRateUHr:  basal,
			TimeSinceMeal: tsm,
		}

		for sub := 0.0; sub < 5.0; sub += 1.0 {
			next := solver.IntegrateFast(sub, m.GetStateVector(), 1.0, m.EquationsInto, scratch)
			m.SetStateVector(next)
			m.AdvanceForcingClocks(1.0)
		}
	}

	return timeline
}

func TestSyntheticTwinDenseCGMRecovery(t *testing.T) {
	true4 := []float64{1.35, 0.75, 0.85, 1.15}
	timeline := generateSyntheticTimeline(48, true4, false, 4.0, 101)

	trainHist := timeline[:36*12] // Hours 0-36
	holdout := timeline[36*12:]    // Unseen Hours 36-48

	base := DefaultStubbingtonParams()
	baseRMSE, _ := EvaluateStubbingtonReplayRMSE(81.87, base, holdout, nil, true)

	promoted, newParams, champRMSE, chalRMSE := RunSystemIdPipeline(81.87, append([]mpc.TimeStep{}, timeline...), base, nil)
	if !promoted {
		t.Fatalf("expected synthetic dense CGM twin to promote improved params (champ=%.2f, chal=%.2f)", champRMSE, chalRMSE)
	}

	fittedFull, _ := OptimizeMAP4D(81.87, trainHist, base, nil, true, DefaultMAPOptimizeOptions())
	holdoutRMSE, _ := EvaluateStubbingtonReplayRMSE(81.87, fittedFull, holdout, nil, true)

	t.Logf("Dense Synthetic Recovery | True=(%.2f, %.2f, %.2f, %.2f) -> Fitted=(%.2f, %.2f, %.2f, %.2f) | Holdout RMSE: base=%.2f -> fitted=%.2f",
		true4[0], true4[1], true4[2], true4[3],
		fittedFull[0], fittedFull[1], fittedFull[2], fittedFull[16],
		baseRMSE, holdoutRMSE)

	if math.Abs(fittedFull[0]-true4[0]) > 0.18 {
		t.Errorf("ISM recovery error too large: got %.3f, want %.2f (±0.18)", fittedFull[0], true4[0])
	}
	if math.Abs(fittedFull[2]-true4[2]) > 0.15 {
		t.Errorf("EGP recovery error too large: got %.3f, want %.2f (±0.15)", fittedFull[2], true4[2])
	}
	if math.Abs(fittedFull[1]-true4[1]) > 0.25 {
		t.Errorf("GER recovery error too large: got %.3f, want %.2f (±0.25)", fittedFull[1], true4[1])
	}
	// Arm 3a clinical Fiasp timing weakens Ktr identifiability from BG alone, and
	// tightening GER Sigma 0.30 -> 0.15 shrinks synthetic GER=0.75 (-1.67σ) toward
	// 0.85 (holdout RMSE ~13.02 vs base ~19.51, a 33% reduction).
	if holdoutRMSE >= 15.0 || holdoutRMSE >= baseRMSE*0.70 {
		t.Errorf("unseen holdout RMSE not clean enough: fitted=%.2f vs base=%.2f", holdoutRMSE, baseRMSE)
	}
	_ = newParams
}

func TestSyntheticTwinSparseFingerstickRecovery(t *testing.T) {
	true4 := []float64{1.30, 1.00, 0.82, 1.00}
	timeline := generateSyntheticTimeline(72, true4, true, 5.0, 202)

	trainHist := timeline[:48*12] // Days 1-2 (~12 fingersticks)
	holdout := timeline[48*12:]    // Unseen Day 3 (~6 fingersticks)

	base := DefaultStubbingtonParams()
	baseRMSE, obsHoldout := EvaluateStubbingtonReplayRMSE(81.87, base, holdout, nil, false)
	if obsHoldout < 5 {
		t.Fatalf("expected >=5 holdout fingersticks, got %d", obsHoldout)
	}

	fittedFull, _ := OptimizeMAP4D(81.87, trainHist, base, nil, false, DefaultMAPOptimizeOptions())
	holdoutRMSE, _ := EvaluateStubbingtonReplayRMSE(81.87, fittedFull, holdout, nil, false)

	t.Logf("Sparse Fingerstick Recovery (holdout n=%d) | True=(%.2f, %.2f, %.2f, %.2f) -> Fitted=(%.2f, %.2f, %.2f, %.2f) | Day-3 RMSE: base=%.2f -> fitted=%.2f",
		obsHoldout,
		true4[0], true4[1], true4[2], true4[3],
		fittedFull[0], fittedFull[1], fittedFull[2], fittedFull[16],
		baseRMSE, holdoutRMSE)

	if math.Abs(fittedFull[0]-true4[0]) > 0.22 {
		t.Errorf("sparse ISM recovery error too large: got %.3f, want %.2f (±0.22)", fittedFull[0], true4[0])
	}
	if math.Abs(fittedFull[2]-true4[2]) > 0.16 {
		t.Errorf("sparse EGP recovery error too large: got %.3f, want %.2f (±0.16)", fittedFull[2], true4[2])
	}
	if holdoutRMSE >= baseRMSE*0.75 {
		t.Errorf("expected Day-3 unseen fingerstick RMSE to beat baseline substantially: fitted=%.2f vs base=%.2f", holdoutRMSE, baseRMSE)
	}
}

func generateSyntheticStimulantSpan(startTime time.Time, hours int, trueFull []float64, stimDoseMg float64, noiseStd float64, seed int64) ([]mpc.TimeStep, []MedicationDose) {
	const weight = 81.87
	const basal = 0.75
	stepsCount := hours * 12

	m := stubbington.NewStubbingtonModel(weight, 110.0, basal, 360.0)
	m.ApplyTuning(trueFull)
	m.EnableAutoBasal = false
	m.InjectBG(120.0)

	scratch := solver.NewScratchBuffer(stubbington.NumStates)
	rng := rand.New(rand.NewSource(seed))
	timeline := make([]mpc.TimeStep, stepsCount)
	var meds []MedicationDose
	tsm := 360.0

	for i := 0; i < stepsCount; i++ {
		t := startTime.Add(time.Duration(i*5) * time.Minute)
		hour := float64(t.Hour()) + float64(t.Minute())/60.0
		todStep := i % 288

		var carbs, sugars, fat, prot, bolus float64
		switch todStep {
		case 7*12 + 3: // 07:15 breakfast
			carbs, sugars, fat, prot, bolus = 50, 12, 10, 18, 4.0
		case 12*12 + 3: // 12:15 lunch
			carbs, sugars, fat, prot, bolus = 65, 15, 18, 25, 5.0
		case 18*12 + 3: // 18:15 dinner
			carbs, sugars, fat, prot, bolus = 80, 18, 25, 30, 6.0
		}
		if stimDoseMg > 0 && todStep == 7*12+6 { // 07:30 morning stimulant XR
			m.AddStimulantDose(stimDoseMg, true)
			meds = append(meds, MedicationDose{
				Timestamp:  t.Format(time.RFC3339),
				Medication: "adderall_xr",
				DoseMg:     stimDoseMg,
			})
		}

		if carbs > 0 {
			tsm = 0
		} else {
			tsm += 5
		}

		m.SetBasalRate(basal)
		m.SetTimeSinceMeal(tsm)
		m.SetWallClockHour(hour)
		if carbs > 0 {
			m.AddMeal(carbs, sugars, fat, prot, 4.0, 55.0)
		}
		if bolus > 0 {
			m.AddInsulin(bolus)
		}

		obs := math.Max(40.0, m.GetBG()+rng.NormFloat64()*noiseStd)
		timeline[i] = mpc.TimeStep{
			Timestamp:     t.Format(time.RFC3339),
			BGError:       obs,
			HasBG:         true,
			BGSource:      "cgm",
			CarbsG:        carbs,
			SugarsG:       sugars,
			FatG:          fat,
			ProteinG:      prot,
			FiberG:        4.0,
			GlycemicIndex: 55.0,
			ActiveInsulin: bolus,
			BasalRateUHr:  basal,
			TimeSinceMeal: tsm,
		}

		for sub := 0.0; sub < 5.0; sub += 1.0 {
			next := solver.IntegrateFast(sub, m.GetStateVector(), 1.0, m.EquationsInto, scratch)
			m.SetStateVector(next)
			m.AdvanceForcingClocks(1.0)
		}
	}

	return timeline, meds
}

func TestPreseedStimulantPKStateAndBaseParamPreservation(t *testing.T) {
	doseTime := time.Date(2026, 6, 1, 8, 0, 0, 0, time.UTC)
	windowStart := doseTime.Add(16 * time.Hour)
	meds := []MedicationDose{
		{Timestamp: doseTime.Format(time.RFC3339), Medication: "adderall_xr", DoseMg: 20.0},
		{Timestamp: windowStart.Add(2 * time.Hour).Format(time.RFC3339), Medication: "adderall_xr", DoseMg: 20.0},
	}

	mOn := stubbington.NewStubbingtonModel(81.87, 110.0, 0.75, 360.0)
	fullOn := DefaultStubbingtonParams()
	fullOn[14] = 0.22
	mOn.ApplyTuning(fullOn)
	idx := PreseedStimulantPKState(mOn, windowStart, meds)
	if idx != 1 {
		t.Fatalf("expected next medIdx=1, got %d", idx)
	}
	if mOn.State[stubbington.StateSympPlasma] <= 0.1 {
		t.Errorf("expected non-zero carried-over StateSympPlasma at +16h, got %.6f", mOn.State[stubbington.StateSympPlasma])
	}

	mOff := stubbington.NewStubbingtonModel(81.87, 110.0, 0.75, 360.0)
	fullOff := DefaultStubbingtonParams()
	fullOff[14] = 0.0
	mOff.ApplyTuning(fullOff)
	PreseedStimulantPKState(mOff, windowStart, meds)
	if mOff.State[stubbington.StateSympPlasma] != 0 {
		t.Errorf("expected 0 plasma when G_symp=0, got %.6f", mOff.State[stubbington.StateSympPlasma])
	}

	mEmpty := stubbington.NewStubbingtonModel(81.87, 110.0, 0.75, 360.0)
	mEmpty.ApplyTuning(fullOn)
	PreseedStimulantPKState(mEmpty, windowStart, nil)
	if mEmpty.State[stubbington.StateSympPlasma] != 0 {
		t.Errorf("expected 0 plasma with no prior doses, got %.6f", mEmpty.State[stubbington.StateSympPlasma])
	}

	// Verify OptimizeMAP4DSpans preserves fixed G_symp = 0.0 and 0.25 from baseParams
	span, _ := generateSyntheticStimulantSpan(doseTime, 12, fullOff, 0, 2.0, 11)
	fittedZero, _ := OptimizeMAP4DSpans(81.87, [][]mpc.TimeStep{span}, fullOff, nil, false, MAPOptimizeOptions{MaxGenerations: 5, PopulationSize: 6, Sigma0: 0.2, Seed: 7})
	if fittedZero[14] != 0.0 {
		t.Errorf("OptimizeMAP4DSpans clobbered G_symp=0.0 to %.3f", fittedZero[14])
	}
	full25 := DefaultStubbingtonParams()
	full25[14] = 0.25
	fitted25, _ := OptimizeMAP4DSpans(81.87, [][]mpc.TimeStep{span}, full25, nil, false, MAPOptimizeOptions{MaxGenerations: 5, PopulationSize: 6, Sigma0: 0.2, Seed: 7})
	if fitted25[14] != 0.25 {
		t.Errorf("OptimizeMAP4DSpans clobbered G_symp=0.25 to %.3f", fitted25[14])
	}
}

func TestSyntheticTwinJointMultiStratumIdentifiability(t *testing.T) {
	trueFull := ExpandMAPParamsWithSpecs(DefaultStubbingtonParams(), []float64{1.20, 0.90, 0.88, 1.10, 0.25}, MAPParamSpecs5D)

	dayNonStim, _ := generateSyntheticStimulantSpan(time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC), 24, trueFull, 0.0, 4.0, 301)
	dayStimA, medsA := generateSyntheticStimulantSpan(time.Date(2026, 6, 5, 0, 0, 0, 0, time.UTC), 24, trueFull, 20.0, 4.0, 302)
	dayStimB, medsB := generateSyntheticStimulantSpan(time.Date(2026, 6, 9, 0, 0, 0, 0, time.UTC), 24, trueFull, 20.0, 4.0, 303)

	allMeds := append(append([]MedicationDose{}, medsA...), medsB...)
	opts5D := MAPOptimizeOptions{MaxGenerations: 60, PopulationSize: 12, Sigma0: 0.25, Seed: 42}

	mixedSpans := [][]mpc.TimeStep{dayNonStim, dayStimA}
	fittedMixed, _ := OptimizeMAP5DSpans(81.87, mixedSpans, DefaultStubbingtonParams(), allMeds, false, opts5D)
	mixedIdent := ComputeMAPIdentifiability(fittedMixed, MAPParamSpecs5D, func(full []float64) []float64 {
		return EvaluateStubbingtonSpansResiduals(81.87, full, mixedSpans, allMeds, false)
	})

	stimOnlySpans := [][]mpc.TimeStep{dayStimA, dayStimB}
	fittedStimOnly, _ := OptimizeMAP5DSpans(81.87, stimOnlySpans, DefaultStubbingtonParams(), allMeds, false, opts5D)
	stimOnlyIdent := ComputeMAPIdentifiability(fittedStimOnly, MAPParamSpecs5D, func(full []float64) []float64 {
		return EvaluateStubbingtonSpansResiduals(81.87, full, stimOnlySpans, allMeds, false)
	})

	t.Logf("Mixed 5D fit:     ISM=%.3f GER=%.3f EGP=%.3f Ktr=%.3f G_symp=%.3f | corr(EGP,G_symp)=%+.3f cond=%.1f",
		fittedMixed[0], fittedMixed[1], fittedMixed[2], fittedMixed[16], fittedMixed[14], mixedIdent.EGPGSympCorr, mixedIdent.ConditionNum)
	t.Logf("Stim-only 5D fit: ISM=%.3f GER=%.3f EGP=%.3f Ktr=%.3f G_symp=%.3f | corr(EGP,G_symp)=%+.3f cond=%.1f",
		fittedStimOnly[0], fittedStimOnly[1], fittedStimOnly[2], fittedStimOnly[16], fittedStimOnly[14], stimOnlyIdent.EGPGSympCorr, stimOnlyIdent.ConditionNum)

	if math.Abs(fittedMixed[2]-0.88) > 0.12 {
		t.Errorf("mixed EGP recovery error too large: got %.3f, want 0.88 (±0.12)", fittedMixed[2])
	}
	if math.Abs(fittedMixed[14]-0.25) > 0.12 {
		t.Errorf("mixed G_symp recovery error too large: got %.3f, want 0.25 (±0.12)", fittedMixed[14])
	}
	if math.Abs(mixedIdent.EGPGSympCorr) >= math.Abs(stimOnlyIdent.EGPGSympCorr) {
		t.Errorf("expected multi-stratum |corr(EGP,G_symp)| (%.3f) < stimulant-only |corr(EGP,G_symp)| (%.3f)",
			math.Abs(mixedIdent.EGPGSympCorr), math.Abs(stimOnlyIdent.EGPGSympCorr))
	}
}

func TestSyntheticTwinBiphasic6DRecovery(t *testing.T) {
	trueFull := ExpandMAPParamsWithSpecs(DefaultStubbingtonParams(), []float64{1.15, 0.95, 0.95, 1.05, 0.25, 0.35}, MAPParamSpecs6D)
	trueFull[19] = 0.50

	dayNonStim, _ := generateSyntheticStimulantSpan(time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC), 24, trueFull, 0.0, 2.0, 401)
	dayStim, meds := generateSyntheticStimulantSpan(time.Date(2026, 6, 5, 0, 0, 0, 0, time.UTC), 24, trueFull, 20.0, 2.0, 402)

	// Verify PreseedStimulantPKState carries over StateSympTolerance > 0 after a prior stimulant dose
	mCheck := stubbington.NewStubbingtonModel(81.87, 110.0, 0.75, 360.0)
	mCheck.ApplyTuning(trueFull)
	PreseedStimulantPKState(mCheck, time.Date(2026, 6, 5, 23, 30, 0, 0, time.UTC), meds)
	if mCheck.State[stubbington.StateSympTolerance] <= 0.1 {
		t.Errorf("expected PreseedStimulantPKState to carry over StateSympTolerance > 0.1, got %.4f", mCheck.State[stubbington.StateSympTolerance])
	}

	base := DefaultStubbingtonParams()
	base[19] = 0.50
	spans := [][]mpc.TimeStep{dayNonStim, dayStim}
	opts6D := MAPOptimizeOptions{MaxGenerations: 75, PopulationSize: 14, Sigma0: 0.25, Seed: 42}
	fitted6D, obj6D := OptimizeMAP6DSpans(81.87, spans, base, meds, false, opts6D)
	ident6D := ComputeMAPIdentifiability(fitted6D, MAPParamSpecs6D, func(full []float64) []float64 {
		return EvaluateStubbingtonSpansResiduals(81.87, full, spans, meds, false)
	})

	t.Logf("Biphasic 6D fit (obj=%.2f): ISM=%.3f GER=%.3f EGP=%.3f Ktr=%.3f G_symp=%.3f G_withdraw=%.3f | corr(EGP,G_symp)=%+.3f corr(EGP,G_w)=%+.3f corr(G_s,G_w)=%+.3f",
		obj6D, fitted6D[0], fitted6D[1], fitted6D[2], fitted6D[16], fitted6D[14], fitted6D[18],
		ident6D.EGPGSympCorr, ident6D.EGPWithdrawCorr, ident6D.GSympWithdrawCorr)

	if math.Abs(fitted6D[2]-0.95) > 0.12 {
		t.Errorf("6D EGP recovery error too large: got %.3f, want 0.95 (±0.12)", fitted6D[2])
	}
	if math.Abs(fitted6D[14]-0.25) > 0.15 {
		t.Errorf("6D G_symp recovery error too large: got %.3f, want 0.25 (±0.15)", fitted6D[14])
	}
	if math.Abs(fitted6D[18]-0.35) > 0.15 {
		t.Errorf("6D G_withdraw recovery error too large: got %.3f, want 0.35 (±0.15)", fitted6D[18])
	}
}
