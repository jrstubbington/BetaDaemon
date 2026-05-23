package optimizer

import (
	
	"testing"

	"betadaemon/core/mpc"
)

func TestSystemIdPipeline(t *testing.T) {
	// Create mock history that strongly benefits from high Insulin Sensitivity
	// We'll create a history where BG stays relatively flat despite low insulin,
	// implying the person is very sensitive.
	var history []mpc.TimeStep
	for i := 0; i < 288*7; i++ { // 7 days
		step := mpc.TimeStep{
			BGError:       100.0, // Stable BG
			CarbsG:        0.0,
			ActiveInsulin: 0.0, // No bolus during fasting
			BasalRateUHr:  0.5,
		}
		
		// Introduce a large meal to create variance
		if i%288 == 100 {
			step.CarbsG = 60.0
			step.ActiveInsulin = 2.0 // Very small amount of insulin for 60g carbs!
		}
		
		// BG rises, but not as much as expected due to high sensitivity
		if i%288 > 100 && i%288 < 140 {
			step.BGError = 100.0 + float64(i%288 - 100) * 1.5 // peaks around 160
		}
		
		history = append(history, step)
	}

	weight := 80.0
	currentChampion := []float64{1.0, 1.0, 1.0, 1.0, 1.0, 0.0, 1.0, 1.0, 1.5, 0.90, 0.01, 0.02, 0.0, 1.0, 0.15} // Baseline 15-param adult

	// Run Pipeline
	promoted, newParams, champRMSE, chalRMSE := RunSystemIdPipeline(weight, history, currentChampion, nil)

	// We expect promotion because baseline will predict a massive spike (60g carbs vs 2U insulin),
	// but the actual BG only went to 160. So IS needs to increase.
	if !promoted {
		t.Errorf("Expected Challenger to be promoted!")
	}

	if chalRMSE >= champRMSE {
		t.Errorf("Expected Challenger RMSE (%.2f) to be lower than Champion RMSE (%.2f)", chalRMSE, champRMSE)
	}

	// We expect IS (p[0]) to increase above 1.0
	if newParams[0] <= 1.0 {
		t.Errorf("Expected Insulin Sensitivity parameter to increase above 1.0, got %.2f", newParams[0])
	}
	
	// We expect EGP (p[2]) to decrease slightly since basal is low but BG is flat
	if newParams[2] > 1.05 {
		t.Errorf("Expected EGP parameter to stay stable or decrease, got %.2f", newParams[2])
	}
}
