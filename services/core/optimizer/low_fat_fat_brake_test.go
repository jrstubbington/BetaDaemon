package optimizer

import (
	"testing"
	"time"

	"betadaemon/core/mpc"
	"betadaemon/pkg/dbschema"
)

func TestLowFatMealReplayEvaluatesCleanlyAfterHighFatMeal(t *testing.T) {
	base := DefaultStubbingtonParams()
	t0 := time.Date(2026, 12, 10, 18, 0, 0, 0, time.UTC)

	// 4 hours of 5-min steps: high-fat dinner (37C/44F/41P) at step 2,
	// low-fat fast-carb snack (68C/4F/4P) ~87m later at step 19.
	history := make([]mpc.TimeStep, 48)
	for i := range history {
		ts := t0.Add(time.Duration(i*5) * time.Minute)
		bg := 105.0
		if i == 19 {
			bg = 92.0
		} else if i > 19 {
			bg = 92.0 + float64(i-19)*3.0
			if bg > 155.0 {
				bg = 155.0
			}
		}
		history[i] = mpc.TimeStep{
			Timestamp:            ts.Format(time.RFC3339),
			BGError:              bg,
			HasBG:                true,
			BGSource:             "cgm",
			BasalRateUHr:         0.75,
			TimeSinceMeal:        360.0,
			MealSourceConfidence: dbschema.MealSourceVerifiedWeighed,
		}
	}
	history[2].CarbsG = 37.0
	history[2].SugarsG = 5.0
	history[2].FatG = 44.0
	history[2].ProteinG = 41.0
	history[2].FiberG = 3.0
	history[2].GlycemicIndex = 55.0
	history[2].ActiveInsulin = 3.5

	history[19].CarbsG = 68.0
	history[19].FatG = 4.0
	history[19].ProteinG = 4.0
	history[19].GlycemicIndex = 75.0
	history[19].ActiveInsulin = 4.5

	residuals := make([]float64, 0, len(history))
	sumSE, obsCount, _, _ := evaluateStubbingtonSpanMetricsWithFatBrake(81.87, base, history, nil, false, true, false, &residuals, 0)
	if obsCount <= 0 {
		t.Fatalf("expected positive observation count, got %d", obsCount)
	}
	if sumSE <= 0 {
		t.Fatalf("expected finite non-negative SSE, got %v", sumSE)
	}

	// Verify optimizer guardrail resolution alignment for both meals in package optimizer tests.
	if g := mpc.ResolveMealSplitGuardrails(68, 4, 4, 92, &mpc.OptimizationContext{BGSlopeMgDlMin: 0}); !g.EnforceLowFat {
		t.Fatalf("expected EnforceLowFat=true for 68C/4F/4P at 92 mg/dL, got %+v", g)
	}
	if g := mpc.ResolveMealSplitGuardrails(68, 4, 4, 70, &mpc.OptimizationContext{BGSlopeMgDlMin: -0.8}); !g.HypoDelayException || g.EnforceLowFat {
		t.Fatalf("expected HypoDelayException=true at 70 mg/dL falling, got %+v", g)
	}
	if g := mpc.ResolveMealSplitGuardrails(45, 40, 35, 115, nil); g.EnforceLowFat || g.HypoDelayException {
		t.Fatalf("expected unrestricted split for high-fat 45C/40F/35P meal, got %+v", g)
	}
}
