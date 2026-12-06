package filter

import (
	"math"
	"testing"
	"time"

	"betadaemon/core/model/stubbington"
	"betadaemon/core/mpc"
)

func plasmaBGStd(f *EnKF) float64 {
	n := len(f.Models)
	if n < 2 {
		return 0
	}
	var mean float64
	vals := make([]float64, n)
	for i, sm := range f.Models {
		vals[i] = sm.GetPlasmaBG()
		mean += vals[i]
	}
	mean /= float64(n)
	var v float64
	for _, x := range vals {
		d := x - mean
		v += d * d
	}
	return math.Sqrt(v / float64(n-1))
}

func TestEnKFProcessNoiseGrowthWithoutCGM(t *testing.T) {
	baseParams := []float64{0.855, 1.134, 0.880, 1.0, 1.0, 0.0, 1.0, 1.0, 1.5, 1.0, 0.002, 0.005, 0.0, 1.0, 0.15, 1.0, 1.107, 1.0, 0.20, 0.0}
	enkf := NewEnKF(81.87, 1.05, 360.0, 152.0, baseParams, false)
	enkf.AssimilateObservation(152.0, "fingerstick")

	postObsStd := plasmaBGStd(enkf)
	if postObsStd >= 5.0 {
		t.Fatalf("expected narrow posterior std (<5 mg/dL) right after fingerstick, got %.2f", postObsStd)
	}

	t0 := time.Date(2026, 12, 2, 22, 15, 0, 0, time.UTC)
	for step := 0; step < 12; step++ { // 60 minutes without CGM
		enkf.PredictStep(mpc.TimeStep{
			BasalRateUHr:  1.05,
			TimeSinceMeal: 360.0,
		}, t0.Add(time.Duration(step*5)*time.Minute), 0)
	}

	std60 := plasmaBGStd(enkf)
	if std60 < 10.0 || std60 > 28.0 {
		t.Errorf("60-min no-CGM plasma stdBG = %.2f mg/dL, want in [10.0, 28.0]", std60)
	}
}

func TestEnKFAdaptiveNISFingerstickSnap(t *testing.T) {
	baseParams := []float64{0.855, 1.134, 0.880, 1.0, 1.0, 0.0, 1.0, 1.0, 1.5, 1.0, 0.002, 0.005, 0.0, 1.0, 0.15, 1.0, 1.107, 1.0, 0.20, 0.0}
	enkf := NewEnKF(81.87, 1.05, 360.0, 140.0, baseParams, false)

	// Narrow spread around ~140 mg/dL before assimilating an unexpected 53 mg/dL fingerstick
	t0 := time.Date(2026, 12, 2, 23, 0, 0, 0, time.UTC)
	enkf.PredictStep(mpc.TimeStep{BasalRateUHr: 1.05, TimeSinceMeal: 360.0}, t0, 0)
	preStd := plasmaBGStd(enkf)
	preISM := enkf.MeanISM()

	enkf.AssimilateObservation(53.0, "fingerstick")
	postMean, _, _, _, _ := enkf.Summary("fingerstick")
	postStd := plasmaBGStd(enkf)

	if postMean < 53.0 || postMean > 57.5 {
		t.Errorf("posterior mean after 53 mg/dL fingerstick = %.2f mg/dL, want in [53.0, 57.5]", postMean)
	}
	if postStd >= preStd {
		t.Errorf("expected posterior std (%.2f) < prior std (%.2f)", postStd, preStd)
	}
	for i, sm := range enkf.Models {
		if diff := math.Abs(sm.State[stubbington.StateGcgm] - sm.GetPlasmaBG()); diff > 1.0 {
			t.Errorf("member %d StateGcgm (%.2f) out of sync with GetPlasmaBG() (%.2f) after fingerstick",
				i, sm.State[stubbington.StateGcgm], sm.GetPlasmaBG())
		}
	}
	if ismShift := math.Abs(enkf.MeanISM() - preISM); ismShift > 0.25*enkf.BaseISM+1e-9 {
		t.Errorf("single-reading ISM shift = %.4f exceeds 0.25*BaseISM (%.4f)", ismShift, 0.25*enkf.BaseISM)
	}
}

func TestEnKFOnlineISMBoundedStepAndMeanReversion(t *testing.T) {
	baseParams := []float64{1.0, 1.0, 1.0, 1.0, 1.0, 0.0, 1.0, 1.0, 1.5, 1.0, 0.002, 0.005, 0.0, 1.0, 0.15, 1.0, 1.0, 1.0}
	enkf := NewEnKF(80.0, 1.0, 360.0, 190.0, baseParams, false)

	t0 := time.Date(2026, 12, 2, 18, 0, 0, 0, time.UTC)
	for step := 0; step < 6; step++ {
		enkf.PredictStep(mpc.TimeStep{BasalRateUHr: 1.0, TimeSinceMeal: 360.0}, t0.Add(time.Duration(step*5)*time.Minute), 0)
	}
	preISM := enkf.MeanISM()

	// 1. Single +150 mg/dL spike must not shift MeanISM by more than 0.25*BaseISM
	enkf.AssimilateObservation(340.0, "fingerstick")
	if shift := math.Abs(enkf.MeanISM() - preISM); shift > 0.25*enkf.BaseISM+1e-9 {
		t.Errorf("single +150 spike shifted MeanISM by %.4f > 0.25*BaseISM (%.4f)", shift, 0.25*enkf.BaseISM)
	}

	// 2. Refractory highs after 8U bolus must still drive MeanISM < 0.85*BaseISM.
	// (Cadence/source updated per the EnKF velocity safety plan risk #4: sparse
	// fingerstick-only assimilations — like the original 35-min-apart meter
	// checks — are now hidden-state gated, so this dense-path learning
	// expectation is exercised with a dense 5-min CGM stream instead.)
	enkf2 := NewEnKF(80.0, 1.0, 360.0, 395.0, baseParams, false)
	for step := 0; step < 15; step++ {
		bolus := 0.0
		if step == 0 {
			bolus = 8.0
		}
		enkf2.PredictStep(mpc.TimeStep{
			BasalRateUHr:  1.0,
			ActiveInsulin: bolus,
			TimeSinceMeal: 360.0,
		}, t0.Add(time.Duration(step*5)*time.Minute), 0)
		if step >= 7 {
			enkf2.AssimilateObservation(395.0, "cgm")
		}
	}
	adaptedISM := enkf2.MeanISM()
	if adaptedISM >= 0.85*enkf2.BaseISM {
		t.Fatalf("expected refractory highs after 8U to drop MeanISM < 0.85*BaseISM, got %.4f", adaptedISM)
	}

	// 3. 6h of fasting PredictSteps must revert MeanISM back toward BaseISM
	for step := 0; step < 72; step++ {
		enkf2.PredictStep(mpc.TimeStep{
			BasalRateUHr:  1.0,
			TimeSinceMeal: 360.0 + float64(step*5),
		}, t0.Add(time.Duration((15+step)*5)*time.Minute), 0)
	}
	revertedISM := enkf2.MeanISM()
	if math.Abs(revertedISM-enkf2.BaseISM) >= math.Abs(adaptedISM-enkf2.BaseISM) {
		t.Errorf("expected 6h fasting OU reversion toward BaseISM (%.3f): adapted=%.3f -> reverted=%.3f",
			enkf2.BaseISM, adaptedISM, revertedISM)
	}
}

func TestEnKFAddMealPreservesEGPOffsetSpread(t *testing.T) {
	baseParams := []float64{1.0, 1.0, 1.0, 1.0, 1.0, 0.0, 1.0, 1.0, 1.5, 1.0, 0.002, 0.005, 0.0, 1.0, 0.15, 1.0, 1.0, 1.0}
	enkf := NewEnKF(81.87, 1.05, 360.0, 140.0, baseParams, false)

	t0 := time.Date(2026, 12, 2, 22, 45, 0, 0, time.UTC)
	enkf.PredictStep(mpc.TimeStep{
		BasalRateUHr:  1.05,
		CarbsG:        29.0,
		SugarsG:       4.0,
		FatG:          21.0,
		ProteinG:      16.0,
		FiberG:        3.0,
		GlycemicIndex: 55.0,
		TimeSinceMeal: 0.0,
	}, t0, 0)

	var meanEGP float64
	for _, sm := range enkf.Models {
		meanEGP += sm.EGPOffset
	}
	meanEGP /= float64(len(enkf.Models))
	var varEGP float64
	for _, sm := range enkf.Models {
		d := sm.EGPOffset - meanEGP
		varEGP += d * d
	}
	stdEGP := math.Sqrt(varEGP / float64(len(enkf.Models)-1))
	if stdEGP <= 0.02 {
		t.Errorf("expected PredictStep with meal to preserve non-zero EGPOffset spread, got std=%.5f", stdEGP)
	}
}

func TestStratifiedMPCMembers(t *testing.T) {
	baseParams := []float64{0.855, 1.134, 0.880, 1.0, 1.0, 0.0, 1.0, 1.0, 1.5, 1.0, 0.002, 0.005, 0.0, 1.0, 0.15, 1.0, 1.107, 1.0, 0.20, 0.0}
	enkf := NewEnKF(81.87, 1.05, 360.0, 145.0, baseParams, false)

	members := enkf.StratifiedMPCMembers()
	if len(members) != 5 {
		t.Fatalf("expected 5 stratified MPC members, got %d", len(members))
	}
	expectedJitters := []int{10, 5, 0, 0, -5}
	for i, mem := range members {
		if mem.Model == nil {
			t.Fatalf("member %d has nil model", i)
		}
		if mem.CarbScale < 0.80 || mem.CarbScale > 1.20 {
			t.Errorf("member %d CarbScale = %.3f out of expected [0.80, 1.20]", i, mem.CarbScale)
		}
		if mem.MealDelayJitterMin != expectedJitters[i] {
			t.Errorf("member %d MealDelayJitterMin = %d, want %d", i, mem.MealDelayJitterMin, expectedJitters[i])
		}
	}

	// Mutating a cloned member must not mutate parent ensemble
	origBG := enkf.Models[0].GetPlasmaBG()
	members[0].Model.InjectBG(250.0)
	if math.Abs(enkf.Models[0].GetPlasmaBG()-origBG) > 1e-9 {
		t.Errorf("mutating stratified clone affected parent ensemble: got %.2f, want %.2f",
			enkf.Models[0].GetPlasmaBG(), origBG)
	}
}
