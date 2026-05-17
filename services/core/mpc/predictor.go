package mpc

import (
	"bytes"
	"encoding/json"
	"log"
	"math"
	"net/http"
	"time"

	"betadaemon/core/solver"
)

// BolusPlan represents a multi-level (dual-wave) insulin bolus.
type BolusPlan struct {
	ImmediateUnits float64
	DelayedUnits   float64
	DelayMin       int
	PreBolusMin    int
}

// TimeStep represents a 5-minute interval for ML residual prediction
type TimeStep struct {
	Timestamp     string  `json:"timestamp"`
	BGError       float64 `json:"bg_error"`
	CarbsG        float64 `json:"carbs_g"`
	FatG          float64 `json:"fat_g"`
	ProteinG      float64 `json:"protein_g"`
	ActiveInsulin float64 `json:"active_insulin"`
	TimeSin       float64 `json:"time_sin"`
	TimeCos       float64 `json:"time_cos"`
}

type PredictRequest struct {
	History []TimeStep `json:"history"`
}

type PredictResponse struct {
	PredictedResiduals []float64 `json:"predicted_residuals"`
}

// PredictTrajectory runs the RK4 solver forward for a given horizon (in minutes).
// It returns an array of Blood Glucose (mg/dL) predictions at 5-minute intervals,
// along with the full physiological state at each interval.
func PredictTrajectory(physModel solver.Model, plan BolusPlan, horizonMin int, mealCarbsG float64) ([]float64, [][]float64) {
	// A horizon of 240 mins divided by 5 min intervals = 48 steps + 1 for t=0.
	var bgPredictions []float64
	var statePredictions [][]float64
	
	// Apply the immediate wave of the bolus
	if plan.ImmediateUnits > 0 {
		physModel.AddInsulin(plan.ImmediateUnits)
	}

	dt := 1.0
	for t := 0.0; t <= float64(horizonMin); t += dt {
		if int(t)%5 == 0 {
			bgPredictions = append(bgPredictions, physModel.GetBG())
			
			// Copy the state vector for historical recording
			currentState := physModel.GetStateVector()
			stateCopy := make([]float64, len(currentState))
			copy(stateCopy, currentState)
			statePredictions = append(statePredictions, stateCopy)
		}

		// Inject the meal when the pre-bolus wait time is over
		if int(t) == plan.PreBolusMin && mealCarbsG > 0 {
			physModel.AddMeal(mealCarbsG)
		}

		// Apply the delayed wave of the bolus when we reach the precise minute
		if int(t) == plan.DelayMin && plan.DelayedUnits > 0 {
			physModel.AddInsulin(plan.DelayedUnits)
		}

		// Step physics simulation forward by 1 minute
		newState := solver.Integrate(t, physModel.GetStateVector(), dt, physModel.Equations)
		physModel.SetStateVector(newState)
	}

	return bgPredictions, statePredictions
}

// FetchResiduals calls the local Python ML service to get the predicted residuals.
// If it fails (e.g. timeout, service down), it defaults gracefully to zeros.
func FetchResiduals(history []TimeStep, expectedOutputLen int) []float64 {
	fallback := make([]float64, expectedOutputLen)

	if len(history) != 24 {
		return fallback // Must be exactly 120 minutes of history
	}

	reqBody := PredictRequest{History: history}
	jsonData, err := json.Marshal(reqBody)
	if err != nil {
		return fallback
	}

	client := http.Client{Timeout: 2 * time.Second}
	resp, err := client.Post("http://127.0.0.1:8000/predict", "application/json", bytes.NewBuffer(jsonData))
	if err != nil || resp.StatusCode != 200 {
		return fallback
	}
	defer resp.Body.Close()

	var pResp PredictResponse
	if err := json.NewDecoder(resp.Body).Decode(&pResp); err != nil {
		return fallback
	}

	residuals := pResp.PredictedResiduals
	if len(residuals) != expectedOutputLen {
		log.Printf("[Dexcom] WARNING: ML service returned %d residuals, but Go MPC expects %d. Slicing ML output if needed.", len(residuals), expectedOutputLen)
		if len(residuals) > expectedOutputLen {
			return residuals[:expectedOutputLen]
		}
		return residuals // return shorter array, let MergePredictions handle padding
	}

	return residuals
}

// MergePredictions adds the physics trajectory and the ML residuals together.
func MergePredictions(physics []float64, residuals []float64) []float64 {
	final := make([]float64, len(physics))
	final[0] = physics[0]

	lastBoundaryDiff := 0.0

	for i := 1; i < len(physics); i++ {
		// Calculate a smooth transition weight that starts at 0.0 and approaches 1.0
		// with a time constant of 30 minutes.
		timeMin := float64(i) * 5.0
		w := 1.0 - math.Exp(-timeMin/30.0)

		if i-1 < len(residuals) && len(residuals) > 0 {
			mlVal := residuals[i-1]
			// The ML model (trainer.py) is currently trained to predict absolute BG values, not residuals.
			// Instead of additive deltas (which double-counts drops if both physics and ML predict a drop),
			// we must ensemble (weighted average) the two absolute predictions.
			final[i] = (physics[i] * (1.0 - w)) + (mlVal * w)
			
			// Capture the difference at the end of the ML horizon
			if i-1 == len(residuals)-1 {
				lastBoundaryDiff = final[i] - physics[i]
			}
		} else {
			// Smoothly decay the difference from the ML model back to the physics model trajectory
			lastBoundaryDiff *= 0.95
			final[i] = physics[i] + lastBoundaryDiff
		}
	}

	return final
}
