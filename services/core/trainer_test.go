package main

import (
	"testing"
	"time"

	"betadaemon/core/mpc"
	"betadaemon/core/optimizer"
	"betadaemon/pkg/dbschema"
)

func buildTrainerTestHistory(totalSteps int, aiMealIdx int) []mpc.TimeStep {
	t0 := time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC)
	hist := make([]mpc.TimeStep, totalSteps)
	for i := range hist {
		hist[i] = mpc.TimeStep{
			Timestamp:     t0.Add(time.Duration(i*5) * time.Minute).Format(time.RFC3339),
			BGError:       115.0,
			HasBG:         true,
			BGSource:      "cgm",
			BasalRateUHr:  0.8,
			TimeSinceMeal: 240.0,
		}
		if i == 10 {
			hist[i].CarbsG = 40.0
			hist[i].MealSourceConfidence = dbschema.MealSourceVerifiedWeighed
		}
		if aiMealIdx >= 0 && i == aiMealIdx {
			hist[i].CarbsG = 70.0
			hist[i].MealSourceConfidence = dbschema.MealSourceAIEstimate
		}
	}
	return hist
}

func TestBuildResidualTrainingSamplesExcludesAIEstimateMeals(t *testing.T) {
	params := optimizer.DefaultStubbingtonParams()

	// Clean history of 110 steps -> windows i=0,3,6,9,12 (5 samples).
	cleanHist := buildTrainerTestHistory(110, -1)
	cleanSamples := BuildResidualTrainingSamples(cleanHist, 80.0, params, nil, nil)
	if len(cleanSamples) != 5 {
		t.Fatalf("expected 5 clean training samples, got %d", len(cleanSamples))
	}

	// Place an ai_estimate meal at step 50 -> aiContaminated spans [50, 98),
	// which overlaps every 96-step window starting in [0, 12]. Zero samples allowed.
	aiHist := buildTrainerTestHistory(110, 50)
	aiSamples := BuildResidualTrainingSamples(aiHist, 80.0, params, nil, nil)
	if len(aiSamples) != 0 {
		t.Fatalf("expected 0 training samples when ai_estimate meal overlaps all windows, got %d", len(aiSamples))
	}

	// Longer history (220 steps) with ai_estimate meal at step 20:
	// contaminated horizon is [20, 68), so windows starting at i >= 69 are clean.
	mixedHist := buildTrainerTestHistory(220, 20)
	mixedSamples := BuildResidualTrainingSamples(mixedHist, 80.0, params, nil, nil)
	if len(mixedSamples) == 0 {
		t.Fatalf("expected clean windows after ai_estimate horizon to produce training samples")
	}
	for idx, s := range mixedSamples {
		for _, step := range s.History {
			if step.MealSourceConfidence == dbschema.MealSourceAIEstimate {
				t.Fatalf("sample %d unexpectedly contains ai_estimate step in context", idx)
			}
		}
	}
}
