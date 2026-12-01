package mpc

import (
	"bytes"
	"encoding/json"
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
	HasBG         bool    `json:"has_bg"`
	BGSource      string  `json:"bg_source"` // "cgm", "fingerstick", or ""
	CarbsG        float64 `json:"carbs_g"`
	SugarsG       float64 `json:"sugars_g"`
	FatG          float64 `json:"fat_g"`
	ProteinG      float64 `json:"protein_g"`
	FiberG        float64 `json:"fiber_g"`
	GlycemicIndex float64 `json:"glycemic_index"` // GI value (0 = use legacy heuristic)
	ActiveInsulin float64 `json:"active_insulin"`
	BasalRateUHr  float64 `json:"basal_rate_u_hr"`
	TimeSin        float64 `json:"time_sin"`
	TimeCos        float64 `json:"time_cos"`
	TimeSinceMeal  float64 `json:"time_since_meal"`
	StepRate       float64 `json:"step_rate"` // Steps per minute in this 5-min bucket (0 = rest, ~100 = walking)
	SympSigma      float64 `json:"symp_sigma"`
	SympTolerance  float64 `json:"symp_tolerance"`
	HoursSinceDose float64 `json:"hours_since_dose"`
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
func PredictTrajectory(physModel solver.Model, plan BolusPlan, horizonMin int, mealCarbsG, mealSugarsG, mealFatG, mealProteinG, mealFiberG, mealGlycemicIndex float64) ([]float64, [][]float64) {
	// A horizon of 240 mins divided by 5 min intervals = 48 steps + 1 for t=0.
	var bgPredictions []float64
	var statePredictions [][]float64

	bolusStartMin := 0
	mealStartMin := plan.PreBolusMin
	if plan.PreBolusMin < 0 {
		bolusStartMin = -plan.PreBolusMin
		mealStartMin = 0
	}

	// Apply the immediate wave of the bolus if it's at t=0
	if plan.ImmediateUnits > 0 && bolusStartMin == 0 {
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

		// Inject the meal gradually over the calculated meal duration.
		// Heuristic: Estimate food volume by summing macros. Average eating speed of ~22g of macros per minute.
		// A granola bar (~22g macros) takes 1 min. A large pizza (~220g macros) takes 10 mins.
		totalMacroMass := mealCarbsG + mealFatG + mealProteinG + mealFiberG
		mealDurationMin := int(math.Max(1.0, math.Ceil(totalMacroMass/22.0)))
		mealEndMin := mealStartMin + mealDurationMin
		
		if int(t) >= mealStartMin && int(t) < mealEndMin && mealCarbsG > 0 {
			fraction := 1.0 / float64(mealDurationMin)
			physModel.AddMeal(mealCarbsG*fraction, mealSugarsG*fraction, mealFatG*fraction, mealProteinG*fraction, mealFiberG*fraction, mealGlycemicIndex)
		}

		// Apply the immediate wave of the bolus if it's delayed (post-bolus)
		if int(t) == bolusStartMin && bolusStartMin > 0 && plan.ImmediateUnits > 0 {
			physModel.AddInsulin(plan.ImmediateUnits)
		}

		// Apply the delayed wave of the bolus when we reach the precise minute
		if int(t) == plan.DelayMin && plan.DelayedUnits > 0 {
			physModel.AddInsulin(plan.DelayedUnits)
		}

		// Step physics simulation forward by 1 minute.
		//
		// CLOCK CONVENTION (shared with the replay path — see evaluation.go/main.go):
		// `t` is integration time WITHIN the current solver step (it restarts at 0
		// each step here and stays < 5 in replay). It must NEVER be interpreted as
		// wall-clock time. The ONLY clock advancing the model's WallClockHour is the
		// explicit AdvanceWallClock call below — exactly one 1/60-hour increment per
		// elapsed minute, identical to replay's per-bucket SetWallClockHour.
		newState := solver.Integrate(t, physModel.GetStateVector(), dt, physModel.Equations)
		physModel.SetStateVector(newState)

		// Advance wall-clock for circadian modifiers (1 min = 1/60 hour).
		// The loop is inclusive (t = 0..horizonMin) so the t=horizonMin iteration
		// performs one extra integration whose result is never sampled; it must
		// NOT advance the clock, or the trajectory ends horizonMin+1 minutes ahead.
		if t < float64(horizonMin) {
			if mm, ok := physModel.(solver.MetabolicModel); ok {
				mm.AdvanceWallClock(dt)
			}
		}
	}

	return bgPredictions, statePredictions
}

// PredictTrajectoryFast runs the RK4 solver forward using pre-allocated scratch buffers.
// Returns BG predictions only (no state snapshots) for MPC grid search performance.
// Eliminates ~4,800 heap allocations per trajectory by reusing solver.ScratchBuffer.
func PredictTrajectoryFast(physModel solver.Model, plan BolusPlan, horizonMin int, mealCarbsG, mealSugarsG, mealFatG, mealProteinG, mealFiberG, mealGlycemicIndex float64, scratch *solver.ScratchBuffer) []float64 {
	var bgPredictions []float64

	bolusStartMin := 0
	mealStartMin := plan.PreBolusMin
	if plan.PreBolusMin < 0 {
		bolusStartMin = -plan.PreBolusMin
		mealStartMin = 0
	}

	// Apply the immediate wave of the bolus if it's at t=0
	if plan.ImmediateUnits > 0 && bolusStartMin == 0 {
		physModel.AddInsulin(plan.ImmediateUnits)
	}

	// Get the EquationsInto function for zero-alloc RK4
	var eqInto solver.SystemEqInto
	if mm, ok := physModel.(solver.MetabolicModel); ok {
		eqInto = mm.EquationsInto
	} else {
		// Fallback: wrap Equations() in an adapter (still allocates internally)
		eqFn := physModel.Equations
		eqInto = func(t float64, state []float64, out []float64) {
			result := eqFn(t, state)
			copy(out, result)
		}
	}

	dt := 1.0
	for t := 0.0; t <= float64(horizonMin); t += dt {
		if int(t)%5 == 0 {
			bgPredictions = append(bgPredictions, physModel.GetBG())
		}

		// Inject the meal gradually over the calculated meal duration.
		totalMacroMass := mealCarbsG + mealFatG + mealProteinG + mealFiberG
		mealDurationMin := int(math.Max(1.0, math.Ceil(totalMacroMass/22.0)))
		mealEndMin := mealStartMin + mealDurationMin

		if int(t) >= mealStartMin && int(t) < mealEndMin && mealCarbsG > 0 {
			fraction := 1.0 / float64(mealDurationMin)
			physModel.AddMeal(mealCarbsG*fraction, mealSugarsG*fraction, mealFatG*fraction, mealProteinG*fraction, mealFiberG*fraction, mealGlycemicIndex)
		}

		// Apply the immediate wave of the bolus if it's delayed (post-bolus)
		if int(t) == bolusStartMin && bolusStartMin > 0 && plan.ImmediateUnits > 0 {
			physModel.AddInsulin(plan.ImmediateUnits)
		}

		// Apply the delayed wave of the bolus when we reach the precise minute
		if int(t) == plan.DelayMin && plan.DelayedUnits > 0 {
			physModel.AddInsulin(plan.DelayedUnits)
		}

		// Step physics simulation forward by 1 minute (zero-allocation)
		// NOTE: IntegrateFast returns scratch.Result (shared memory). We must copy
		// into the model's state rather than using SetStateVector (which would alias
		// the scratch buffer, causing read-after-write corruption on the next step).
		//
		// CLOCK CONVENTION: `t` is integration time WITHIN the current solver step
		// (restarts at 0 each step). It is NOT wall-clock time. WallClockHour is
		// advanced ONLY by the explicit AdvanceWallClock call below — one 1/60-hour
		// increment per elapsed minute, identical to PredictTrajectory and to the
		// replay path's per-bucket SetWallClockHour.
		newState := solver.IntegrateFast(t, physModel.GetStateVector(), dt, eqInto, scratch)
		physModel.SetStateVector(newState)

		// Advance wall-clock for circadian modifiers (1 min = 1/60 hour).
		// Same inclusive-loop guard as PredictTrajectory: the final t=horizonMin
		// integration is unsampled and must not advance the clock.
		if t < float64(horizonMin) {
			if mm, ok := physModel.(solver.MetabolicModel); ok {
				mm.AdvanceWallClock(dt)
			}
		}
	}

	return bgPredictions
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
		if len(residuals) > expectedOutputLen {
			return residuals[:expectedOutputLen]
		}
		return residuals // return shorter array, let MergePredictions handle padding
	}

	return residuals
}

// MaxAbsDelta returns the maximum absolute difference (mg/dL) between two
// aligned 5-minute glucose curves — e.g. the hybrid LSTM trajectory vs. the
// pure-ODE baseline — across their shared horizon.
func MaxAbsDelta(hybrid []float64, ode []float64) float64 {
	n := len(hybrid)
	if len(ode) < n {
		n = len(ode)
	}
	maxDelta := 0.0
	for i := 0; i < n; i++ {
		if d := math.Abs(hybrid[i] - ode[i]); d > maxDelta {
			maxDelta = d
		}
	}
	return maxDelta
}

// MergePredictions adds the physics trajectory and the ML residuals together.
func MergePredictions(physics []float64, residuals []float64) []float64 {
	final := make([]float64, len(physics))
	final[0] = physics[0]

	lastResidual := 0.0

	for i := 1; i < len(physics); i++ {
		if i-1 < len(residuals) && len(residuals) > 0 {
			// The ML model predicts additive residuals on top of the physics model.
			lastResidual = residuals[i-1]
			final[i] = physics[i] + lastResidual
		} else {
			// Smoothly decay the last residual back to the physics baseline (0 residual)
			// Decay by 5% every 5 minutes (time constant of roughly ~100 minutes)
			lastResidual *= 0.95
			final[i] = physics[i] + lastResidual
		}
	}

	return final
}

// HoursSinceLastDose returns the hours elapsed since the most recent stimulant dose
// at or before stepTime, capped at 48.0 hours (and returning 48.0 when none is within 48h).
func HoursSinceLastDose(stepTime time.Time, doseTimes []time.Time) float64 {
	if stepTime.IsZero() || len(doseTimes) == 0 {
		return 48.0
	}
	minHours := 48.0
	for _, dt := range doseTimes {
		if dt.IsZero() || dt.After(stepTime) {
			continue
		}
		h := stepTime.Sub(dt).Hours()
		if h >= 0 && h < minHours {
			minHours = h
		}
	}
	if minHours > 48.0 {
		return 48.0
	}
	return minHours
}
