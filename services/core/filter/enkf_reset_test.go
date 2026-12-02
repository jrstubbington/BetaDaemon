package filter

import (
	"math"
	"testing"
	"time"

	"betadaemon/core/model/stubbington"
	"betadaemon/core/mpc"
	"betadaemon/core/solver"
)

func stateVariance(f *EnKF, idx int) (mean, variance float64) {
	n := float64(len(f.Models))
	for _, sm := range f.Models {
		mean += sm.State[idx]
	}
	mean /= n
	for _, sm := range f.Models {
		d := sm.State[idx] - mean
		variance += d * d
	}
	variance /= float64(len(f.Models) - 1)
	return mean, variance
}

func TestEnKFResetSubcutaneousDepotZerosStatesInflatesCovarianceAndConservesMass(t *testing.T) {
	champParams := []float64{
		1.009, 0.762, 1.008, 1.0, 1.0,
		0.0, 1.0, 1.0, 1.5, 1.0,
		0.01, 0.02, 0.0, 1.0, 0.15,
		1.0, 0.990, 1.0, 0.0, 0.0,
	}
	enkf := NewEnKF(81.87, 0.75, 360.0, 180.0, champParams, false)
	enkf.SetAges(54.0, 48.0)

	// Inject a large 10U bolus and advance 15 minutes so T1..T5, TLymph, and Nia are populated.
	baseTime := time.Date(2026, 6, 1, 10, 0, 0, 0, time.UTC)
	for stepIdx := 0; stepIdx < 3; stepIdx++ {
		bolus := 0.0
		if stepIdx == 0 {
			bolus = 10.0
		}
		step := mpc.TimeStep{
			Timestamp:     baseTime.Add(time.Duration(stepIdx*5) * time.Minute).Format(time.RFC3339),
			BasalRateUHr:  0.75,
			TimeSinceMeal: 360.0,
			ActiveInsulin: bolus,
		}
		enkf.PredictStep(step, baseTime.Add(time.Duration(stepIdx*5)*time.Minute), 0)
	}

	preGpMean, preGpVar := stateVariance(enkf, stubbington.StateGp)
	preIpMean, preIpVar := stateVariance(enkf, stubbington.StateIp)

	// Confirm SC depot is non-trivial before reset.
	if depot0 := enkf.Models[0].State[stubbington.StateT1] + enkf.Models[0].State[stubbington.StateT4]; depot0 <= 0 {
		t.Fatalf("expected populated SC depot before reset, got %.2f", depot0)
	}

	enkf.ResetSubcutaneousDepot()

	// 1. All subcutaneous depot states and site age must be zero across every member.
	for i, sm := range enkf.Models {
		for _, idx := range []int{
			stubbington.StateT1,
			stubbington.StateT2,
			stubbington.StateT3,
			stubbington.StateT4,
			stubbington.StateT5,
			stubbington.StateTLymph,
			stubbington.StateNia,
		} {
			if sm.State[idx] != 0.0 {
				t.Fatalf("member %d state[%d] = %.6f, want 0", i, idx, sm.State[idx])
			}
		}
		if sm.SiteAgeHours != 0.0 {
			t.Fatalf("member %d SiteAgeHours = %.2f, want 0", i, sm.SiteAgeHours)
		}
	}

	// 2. Glucose and plasma insulin covariance must modestly increase while means stay valid.
	postGpMean, postGpVar := stateVariance(enkf, stubbington.StateGp)
	postIpMean, postIpVar := stateVariance(enkf, stubbington.StateIp)
	if postGpVar <= preGpVar {
		t.Errorf("expected StateGp variance to increase on reset: pre=%.4f post=%.4f", preGpVar, postGpVar)
	}
	if postIpVar <= preIpVar {
		t.Errorf("expected StateIp variance to increase on reset: pre=%.4f post=%.4f", preIpVar, postIpVar)
	}
	if math.Abs(postGpMean-preGpMean) > 1.0 {
		t.Errorf("expected StateGp mean preserved: pre=%.2f post=%.2f", preGpMean, postGpMean)
	}
	if math.Abs(postIpMean-preIpMean) > 0.5 {
		t.Errorf("expected StateIp mean preserved: pre=%.2f post=%.2f", preIpMean, postIpMean)
	}

	// 3. Subsequent ODE integration on a post-reset member must conserve newly injected insulin mass
	// with zero phantom appearance from the pre-reset 10U bolus.
	m := enkf.Models[0].Clone().(*stubbington.StubbingtonModel)
	m.Params.Kdeg = 0.0
	m.Insulin.Kdeg = 0.0
	m.SetBasalRate(0.0)
	m.EnableAutoBasal = false

	const newBolusU = 5.0
	m.AddInsulin(newBolusU)
	expectedPmol := newBolusU * 6000.0
	totalAppearedPmol := 0.0
	scratch := solver.NewScratchBuffer(stubbington.NumStates)

	insAppearanceRate := func(st []float64) float64 {
		ctx := &stubbington.StepContext{
			TimeSinceMeal: m.CurrentTimeSinceMeal,
			WallClockHour: m.WallClockHour,
			ActivityLevel: m.ActivityLevel,
			BW:            m.Params.BW,
			SiteAgeHours:  m.SiteAgeHours,
		}
		insOut, _ := m.Insulin.ComputeDerivatives(st, ctx, 0)
		return insOut.RaI * m.Params.BW
	}

	for min := 0; min < 720; min++ {
		s0 := make([]float64, len(m.State))
		copy(s0, m.State)
		rateStart := insAppearanceRate(s0)
		s1 := solver.IntegrateFast(float64(min), s0, 1.0, m.EquationsInto, scratch)
		m.SetStateVector(s1)
		rateEnd := insAppearanceRate(s1)
		totalAppearedPmol += 0.5 * (rateStart + rateEnd)
	}

	remainingDepot := m.State[stubbington.StateT1] + m.State[stubbington.StateT2] +
		m.State[stubbington.StateT3] + m.State[stubbington.StateT4] +
		m.State[stubbington.StateT5] + m.State[stubbington.StateTLymph]
	accounted := totalAppearedPmol + remainingDepot
	relErr := math.Abs(accounted-expectedPmol) / expectedPmol
	if relErr > 0.005 {
		t.Fatalf("post-reset insulin mass conservation error = %.3f%% (accounted=%.1f, expected=%.1f, appeared=%.1f, rem=%.1f)",
			relErr*100.0, accounted, expectedPmol, totalAppearedPmol, remainingDepot)
	}
}
