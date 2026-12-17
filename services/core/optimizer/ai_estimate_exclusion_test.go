package optimizer

import (
	"math"
	"testing"
	"time"

	"betadaemon/core/mpc"
	"betadaemon/pkg/dbschema"
)

func makeConfidenceTestWindow(ctxSrc, evalSrc string, ctxIdx, evalIdx int) CalibrationWindow {
	t0 := time.Date(2026, 12, 10, 8, 0, 0, 0, time.UTC)
	ctx := make([]mpc.TimeStep, 24)
	for i := range ctx {
		ts := t0.Add(time.Duration(i*5) * time.Minute)
		ctx[i] = mpc.TimeStep{
			Timestamp:     ts.Format(time.RFC3339),
			BGError:       110.0,
			HasBG:         true,
			BGSource:      "cgm",
			BasalRateUHr:  1.0,
			TimeSinceMeal: 360.0,
		}
		if ctxSrc != "" && i == ctxIdx {
			ctx[i].CarbsG = 45.0
			ctx[i].MealSourceConfidence = ctxSrc
		}
	}
	eval := make([]mpc.TimeStep, 24)
	for i := range eval {
		ts := t0.Add(time.Duration((24+i)*5) * time.Minute)
		eval[i] = mpc.TimeStep{
			Timestamp:     ts.Format(time.RFC3339),
			BGError:       110.0,
			HasBG:         true,
			BGSource:      "cgm",
			BasalRateUHr:  1.0,
			TimeSinceMeal: 360.0,
		}
		if evalSrc != "" && i == evalIdx {
			eval[i].CarbsG = 50.0
			eval[i].MealSourceConfidence = evalSrc
		}
	}
	return CalibrationWindow{Context: ctx, Eval: eval}
}

func TestFilterAIEstimateCalibrationWindows(t *testing.T) {
	verifiedWin := makeConfidenceTestWindow("", dbschema.MealSourceVerifiedWeighed, 0, 3)
	chainWin := makeConfidenceTestWindow("", dbschema.MealSourceChainMenuAPI, 0, 3)
	aiEvalWin := makeConfidenceTestWindow("", dbschema.MealSourceAIEstimate, 0, 2)
	aiCtxCarryoverWin := makeConfidenceTestWindow(dbschema.MealSourceAIEstimate, "", 20, 0)

	if WindowHasAIEstimateMeal(verifiedWin) {
		t.Fatalf("verified_weighed window unexpectedly flagged")
	}
	if WindowHasAIEstimateMeal(chainWin) {
		t.Fatalf("chain_menu_api window unexpectedly flagged")
	}
	if !WindowHasAIEstimateMeal(aiEvalWin) {
		t.Fatalf("ai_estimate eval window not flagged")
	}
	if !WindowHasAIEstimateMeal(aiCtxCarryoverWin) {
		t.Fatalf("ai_estimate context carryover window not flagged")
	}

	kept := FilterAIEstimateCalibrationWindows([]CalibrationWindow{
		verifiedWin,
		chainWin,
		aiEvalWin,
		aiCtxCarryoverWin,
	})
	if len(kept) != 2 {
		t.Fatalf("FilterAIEstimateCalibrationWindows kept %d windows, want 2", len(kept))
	}
}

func TestEvaluateStubbingtonReplayRMSEMasksAIEstimateHorizon(t *testing.T) {
	base := DefaultStubbingtonParams()
	t0 := time.Date(2026, 12, 10, 8, 0, 0, 0, time.UTC)

	buildSpan := func(srcConf string, spikeBG bool) []mpc.TimeStep {
		steps := make([]mpc.TimeStep, 80)
		for i := range steps {
			bg := 110.0
			if spikeBG && i >= 20 && i < 20+AIEstimateExclusionSteps {
				bg = 280.0
			}
			steps[i] = mpc.TimeStep{
				Timestamp:     t0.Add(time.Duration(i*5) * time.Minute).Format(time.RFC3339),
				BGError:       bg,
				HasBG:         true,
				BGSource:      "cgm",
				BasalRateUHr:  1.0,
				TimeSinceMeal: 360.0,
			}
			if i == 20 {
				steps[i].CarbsG = 65.0
				steps[i].MealSourceConfidence = srcConf
			}
		}
		return steps
	}

	verifiedSpan := buildSpan(dbschema.MealSourceVerifiedWeighed, false)
	rmseVerified, obsVerified := EvaluateStubbingtonReplayRMSE(80.0, base, verifiedSpan, nil, false)
	if obsVerified != len(verifiedSpan)-1 {
		t.Fatalf("expected all %d observations scored for verified meal, got %d", len(verifiedSpan)-1, obsVerified)
	}

	aiMaskedSpan := buildSpan(dbschema.MealSourceAIEstimate, true)
	rmseAI, obsAI := EvaluateStubbingtonReplayRMSE(80.0, base, aiMaskedSpan, nil, false)
	wantObs := (len(aiMaskedSpan) - 1) - AIEstimateExclusionSteps
	if obsAI != wantObs {
		t.Fatalf("expected %d observations scored after masking %d ai_estimate steps, got %d", wantObs, AIEstimateExclusionSteps, obsAI)
	}
	if math.IsNaN(rmseAI) || rmseAI > rmseVerified+30.0 {
		t.Fatalf("expected spiked ai_estimate horizon to be masked out of RMSE: rmseAI=%.2f rmseVerified=%.2f", rmseAI, rmseVerified)
	}
}
