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
	if holdoutRMSE >= 12.0 || holdoutRMSE >= baseRMSE*0.6 {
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
