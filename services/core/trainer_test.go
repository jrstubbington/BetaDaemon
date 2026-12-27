package main

import (
	"math"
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

func TestBuildResidualTrainingSamplesEnKFParity(t *testing.T) {
	params := optimizer.DefaultStubbingtonParams()
	t0 := time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC)

	// 200-step (> 16h) elevated BG history with a correction bolus right after 8h burn-in (step 100)
	hist := make([]mpc.TimeStep, 200)
	for i := range hist {
		hist[i] = mpc.TimeStep{
			Timestamp:     t0.Add(time.Duration(i*5) * time.Minute).Format(time.RFC3339),
			BGError:       220.0,
			HasBG:         true,
			BGSource:      "cgm",
			BasalRateUHr:  1.1,
			TimeSinceMeal: 360.0 + float64(i*5),
		}
		if i == 100 {
			hist[i].ActiveInsulin = 4.0
		}
	}

	// 1. Default >= 168-step history enforces 8h (96-step) EnKF burn-in:
	// burnInEnd = 95, valid i in [95, 127] with stride 3 -> i = 95,98,...,125 (11 samples).
	day1Cfg := TrainerEnKFConfig{
		EnableAutoBasal:     true,
		MaxAutoBasalRateUHr: 6.0,
		TargetBG:            110.0,
		SiteChanges:         []time.Time{t0.Add(8*time.Hour - 12*time.Hour)}, // Day 1 (12h old at 8h mark)
		SiteLifeHours:       168.0,
	}
	day1Samples := BuildResidualTrainingSamplesWithConfig(hist, 83.91, params, nil, nil, day1Cfg)
	if len(day1Samples) != 11 {
		t.Fatalf("expected 11 samples after 8h burn-in (200 steps), got %d", len(day1Samples))
	}
	firstTS := day1Samples[0].History[len(day1Samples[0].History)-1].Timestamp
	wantFirstTS := t0.Add(95 * 5 * time.Minute).Format(time.RFC3339)
	if firstTS != wantFirstTS {
		t.Fatalf("first sample ended at %s, want %s (8h burn-in step 95)", firstTS, wantFirstTS)
	}
	for _, st := range day1Samples[0].History {
		if math.IsNaN(st.BGError) || math.IsInf(st.BGError, 0) {
			t.Fatalf("non-finite EnKF residual in context: %v", st.BGError)
		}
	}

	// 2. SiteAgeHours affects target residuals (Day 1 pod 1.20x drops deeper -> higher act-pred residual than Day 3+ 0.85x).
	day3Cfg := day1Cfg
	day3Cfg.SiteChanges = []time.Time{t0.Add(8*time.Hour - 72*time.Hour)} // Day 3+ (72h old at 8h mark)
	day3Samples := BuildResidualTrainingSamplesWithConfig(hist, 83.91, params, nil, nil, day3Cfg)
	if len(day3Samples) != len(day1Samples) {
		t.Fatalf("sample count mismatch: day1=%d day3=%d", len(day1Samples), len(day3Samples))
	}
	if day1Samples[0].TargetResiduals[35] <= day3Samples[0].TargetResiduals[35]+3.0 {
		t.Errorf("expected Day 1 pod target residual (%.2f) to exceed Day 3+ (%.2f) during 4U bolus",
			day1Samples[0].TargetResiduals[35], day3Samples[0].TargetResiduals[35])
	}

	// 3. EnableAutoBasal affects target residuals on sustained hyperglycemia (220 mg/dL).
	manualCfg := day1Cfg
	manualCfg.EnableAutoBasal = false
	manualSamples := BuildResidualTrainingSamplesWithConfig(hist, 83.91, params, nil, nil, manualCfg)
	if len(manualSamples) != len(day1Samples) {
		t.Fatalf("sample count mismatch: auto=%d manual=%d", len(day1Samples), len(manualSamples))
	}
	// H4a (minISMStd=0.18, tauISM=720m) and FixKISM (cov<=0 + active-X gate) adapt
	// OnlineISM more cleanly during the 8h 220 mg/dL burn-in, narrowing the
	// AutoBasal-vs-Manual step-35 residual gap to ~0.80 mg/dL.
	if math.Abs(day1Samples[0].TargetResiduals[35]-manualSamples[0].TargetResiduals[35]) < 0.5 {
		t.Errorf("expected AutoBasal (%.2f) and Manual (%.2f) target residuals to diverge at 220 mg/dL",
			day1Samples[0].TargetResiduals[35], manualSamples[0].TargetResiduals[35])
	}
}
