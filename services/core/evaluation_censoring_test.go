package main

import (
	"math"
	"testing"

	"betadaemon/core/model/stubbington"
	"betadaemon/core/mpc"
)

func TestSensorSpacePredictionsCensoring(t *testing.T) {
	preds := []float64{520.0, 340.0, 200.0, 35.0, 55.0}
	origPreds := append([]float64(nil), preds...)
	actuals := []float64{401.0, 401.0, 190.0, 40.0, 40.0}

	scored, clippedPct := sensorSpacePredictions(preds, actuals)
	// Must never mutate the uncapped UI prediction slice.
	for i := range preds {
		if preds[i] != origPreds[i] {
			t.Fatalf("predictions[%d] mutated: got %.1f, want %.1f", i, preds[i], origPreds[i])
		}
	}

	want := []float64{401.0, 340.0, 200.0, 40.0, 55.0}
	for i := range want {
		if math.Abs(scored[i]-want[i]) > 1e-9 {
			t.Errorf("scored[%d] = %.3f, want %.3f", i, scored[i], want[i])
		}
	}
	if math.Abs(clippedPct-80.0) > 1e-9 {
		t.Errorf("clippedPct = %.2f, want 80.00", clippedPct)
	}

	// Verify right-censored over-prediction scores exact 0 error while under-prediction stays penalized.
	_, rmseOver, _ := calculateMetrics([]float64{744.0}, []float64{401.0})
	if rmseOver == 0 {
		t.Fatalf("expected raw uncensored RMSE > 0 as control")
	}
	sOver, _ := sensorSpacePredictions([]float64{744.0}, []float64{401.0})
	_, rmseCensOver, _ := calculateMetrics(sOver, []float64{401.0})
	if rmseCensOver != 0 {
		t.Errorf("right-censored over-prediction RMSE = %.3f, want 0", rmseCensOver)
	}
	sUnder, _ := sensorSpacePredictions([]float64{300.0}, []float64{401.0})
	_, rmseCensUnder, _ := calculateMetrics(sUnder, []float64{401.0})
	if math.Abs(rmseCensUnder-101.0) > 1e-9 {
		t.Errorf("right-censored under-prediction RMSE = %.3f, want 101.0", rmseCensUnder)
	}
	sLeftUnder, _ := sensorSpacePredictions([]float64{28.0}, []float64{40.0})
	_, rmseLeftUnder, _ := calculateMetrics(sLeftUnder, []float64{40.0})
	if rmseLeftUnder != 0 {
		t.Errorf("left-censored under-prediction RMSE = %.3f, want 0", rmseLeftUnder)
	}
}

func TestContextStartIsClipped(t *testing.T) {
	cases := []struct {
		name string
		bgs  []float64
		want bool
	}{
		{"normal", []float64{180, 220}, false},
		{"ceiling_401", []float64{350, 401}, true},
		{"ceiling_400", []float64{350, 400}, true},
		{"floor_40", []float64{65, 40}, true},
		{"prior_clipped_latest_normal", []float64{401, 370}, false},
		{"trailing_zero_uses_latest_obs", []float64{401, 0}, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			steps := make([]mpc.TimeStep, len(tc.bgs))
			for i, bg := range tc.bgs {
				steps[i] = mpc.TimeStep{BGError: bg, HasBG: bg > 0}
			}
			if got := contextStartIsClipped(steps); got != tc.want {
				t.Errorf("contextStartIsClipped(%v) = %v, want %v", tc.bgs, got, tc.want)
			}
		})
	}
}

func TestOneSidedClippedStartAnchor(t *testing.T) {
	// Direct model check matching evaluateSingleWindow's one-sided anchor rules.
	anchor := func(warmupBG, latestObs float64) float64 {
		m := stubbington.NewStubbingtonModel(83.91, 110.0, 1.1, 360.0)
		m.InjectBG(warmupBG)
		if latestObs >= cgmSensorCeilingMgDl {
			target := math.Max(latestObs, cgmSensorMaxDisplay)
			if m.GetBG() < target {
				m.InjectBGWithRate(target, 0.0)
			}
		} else if latestObs <= cgmSensorFloorMgDl {
			if m.GetBG() > cgmSensorFloorMgDl {
				m.InjectBGWithRate(cgmSensorFloorMgDl, 0.0)
			}
		} else {
			m.InjectBGWithRate(latestObs, 0.0)
		}
		return m.GetBG()
	}

	if got := anchor(520.0, 401.0); got < 520.0 {
		t.Errorf("high warmup 520 with obs 401 was dragged down to %.1f", got)
	}
	if got := anchor(320.0, 401.0); math.Abs(got-401.0) > 1e-6 {
		t.Errorf("low warmup 320 with obs 401 = %.1f, want 401.0", got)
	}
	if got := anchor(32.0, 40.0); got > 32.0 {
		t.Errorf("low warmup 32 with obs 40 was dragged up to %.1f", got)
	}
	if got := anchor(58.0, 40.0); math.Abs(got-40.0) > 1e-6 {
		t.Errorf("warmup 58 with obs 40 = %.1f, want 40.0", got)
	}
	if got := anchor(260.0, 220.0); math.Abs(got-220.0) > 1e-6 {
		t.Errorf("normal unclipped warmup 260 with obs 220 = %.1f, want 220.0", got)
	}
}
