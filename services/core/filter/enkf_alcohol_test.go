package filter

import (
	"math"
	"testing"
	"time"

	"betadaemon/core/model/stubbington"
	"betadaemon/core/mpc"
)

func TestEnKFAlcoholFreezesOnlineISM(t *testing.T) {
	baseParams := []float64{1.0, 1.0, 1.0, 1.0, 1.0, 0.0, 1.0, 1.0, 1.5, 1.0, 0.002, 0.005, 0.0, 1.0, 0.15, 1.0, 1.0, 1.0}
	t0 := time.Date(2026, 12, 10, 21, 0, 0, 0, time.UTC)

	runSequence := func(doseGrams float64, contextTag bool) (*EnKF, float64, float64, ObservationDiagnostics) {
		enkf := NewEnKF(80.0, 1.0, 360.0, 130.0, baseParams, true)
		if doseGrams > 0 {
			enkf.AddAlcoholDoseAtOffset(25.0, doseGrams)
		}
		// Give circulating bolus action so onlineISM is identifiable in the control run.
		for _, sm := range enkf.Models {
			sm.AddInsulin(2.0)
			sm.State[stubbington.StateX] = 45.0
		}
		initialISMs := make([]float64, len(enkf.Models))
		for i, sm := range enkf.Models {
			initialISMs[i] = sm.Params.ISM
		}
		initialMeanISM := enkf.MeanISM()
		initialEGP := enkf.MeanEGPOffset()

		var lastDiag ObservationDiagnostics
		for step := 0; step < 12; step++ {
			ts := t0.Add(time.Duration(step*5) * time.Minute)
			enkf.PredictStep(mpc.TimeStep{
				Timestamp:            ts.Format(time.RFC3339),
				BasalRateUHr:         1.0,
				TimeSinceMeal:        360.0,
				AlcoholContextActive: contextTag,
			}, ts, 0)
			// Feed sustained downward CGM residuals (85 mg/dL vs ~130 mg/dL start).
			lastDiag = enkf.AssimilateObservationWithContext(85.0, "cgm", ObservationContext{ObsTime: ts})
		}

		if doseGrams > 0 || contextTag {
			for i, sm := range enkf.Models {
				if math.Abs(sm.Params.ISM-initialISMs[i]) > 1e-12 {
					t.Fatalf("member %d onlineISM mutated while alcohol protected: %.6f -> %.6f",
						i, initialISMs[i], sm.Params.ISM)
				}
			}
		}
		return enkf, initialMeanISM, initialEGP, lastDiag
	}

	// 1. Active ethanol (> 1.0 g): ISM frozen, AlcoholISMProtected=true, delta_EGP absorbs downward residual.
	alcEnKF, alcInitISM, alcInitEGP, alcDiag := runSequence(28.0, false)
	if !alcDiag.AlcoholISMProtected {
		t.Fatalf("expected AlcoholISMProtected=true with active ethanol > 1.0g")
	}
	if math.Abs(alcEnKF.MeanISM()-alcInitISM) > 1e-12 {
		t.Fatalf("MeanISM drifted under active ethanol: %.6f -> %.6f", alcInitISM, alcEnKF.MeanISM())
	}
	if alcEnKF.MeanEGPOffset() >= alcInitEGP {
		t.Fatalf("expected downward residual to be absorbed by delta_EGP (< %.4f), got %.4f",
			alcInitEGP, alcEnKF.MeanEGPOffset())
	}

	// 2. Active Alcohol context tag (0 g logged ethanol): ISM frozen too.
	tagEnKF, tagInitISM, _, tagDiag := runSequence(0.0, true)
	if !tagDiag.AlcoholISMProtected {
		t.Fatalf("expected AlcoholISMProtected=true with Alcohol context tag")
	}
	if math.Abs(tagEnKF.MeanISM()-tagInitISM) > 1e-12 {
		t.Fatalf("MeanISM drifted under Alcohol context tag: %.6f -> %.6f", tagInitISM, tagEnKF.MeanISM())
	}

	// 3. Control (no ethanol, no tag): onlineISM adapts upward under the same downward residuals.
	ctrlEnKF, ctrlInitISM, _, ctrlDiag := runSequence(0.0, false)
	if ctrlDiag.AlcoholISMProtected {
		t.Fatalf("expected AlcoholISMProtected=false in control run")
	}
	if ctrlEnKF.MeanISM() <= ctrlInitISM+0.01 {
		t.Fatalf("expected control MeanISM to increase under downward residuals, got %.4f -> %.4f",
			ctrlInitISM, ctrlEnKF.MeanISM())
	}
}
