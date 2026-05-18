package main

import (
	"encoding/json"
	"log"
	"math"
	"net/http"
	"strconv"

	"betadaemon/core/model"
	"betadaemon/core/mpc"
	"betadaemon/core/solver"
)

// ModelScore represents the evaluation of a specific model configuration
type ModelScore struct {
	Name         string    `json:"name"`
	MAE          float64   `json:"mae"`
	RMSE         float64   `json:"rmse"`
	Correlation  float64   `json:"correlation"`
	BlendedScore float64   `json:"blended_score"`
	Predictions  []float64 `json:"predictions"`
}

type LeaderboardResponse struct {
	ActualBGs []float64    `json:"actualBGs"`
	Scores    []ModelScore `json:"scores"`
}

func calculateMetrics(predictions []float64, actuals []float64) (float64, float64, float64) {
	if len(predictions) != len(actuals) || len(predictions) == 0 {
		return 0.0, 0.0, 0.0
	}
	var sumAE, sumSE float64
	var sumX, sumY, sumXY, sumX2, sumY2 float64
	
	n := float64(len(predictions))
	
	for i := range predictions {
		p := predictions[i]
		a := actuals[i]
		
		err := p - a
		sumAE += math.Abs(err)
		sumSE += err * err
		
		sumX += p
		sumY += a
		sumXY += p * a
		sumX2 += p * p
		sumY2 += a * a
	}
	
	mae := sumAE / n
	rmse := math.Sqrt(sumSE / n)
	
	// Pearson Correlation Coefficient
	numerator := (n * sumXY) - (sumX * sumY)
	varX := (n * sumX2) - (sumX * sumX)
	varY := (n * sumY2) - (sumY * sumY)
	if varX < 0 {
		varX = 0
	}
	if varY < 0 {
		varY = 0
	}
	denominator := math.Sqrt(varX * varY)
	
	correlation := 0.0
	if denominator != 0 {
		correlation = numerator / denominator
	}
	
	return mae, rmse, correlation
}

func RunModelCompetition(weight float64, evalHours int) ([]ModelScore, []float64) {
	// Fetch context + eval hours: 6 hours context + evalHours
	totalHours := 6 + evalHours
	totalSteps := totalHours * 12 // 12 steps/hour
	contextSteps := 72 // 6 hours context

	fullHistory := FetchExtendedHistoryFromDB(totalHours)
	if len(fullHistory) < totalSteps {
		log.Println("Not enough history for competition, using padded/dummy data")
	}

	// Split history
	// context (first 24 steps = 2 hours)
	// evaluation (remaining steps = evalHours)
	contextHistory := fullHistory[:contextSteps]
	evalHistory := fullHistory[contextSteps:]

	actualBGs := make([]float64, len(evalHistory))
	for i, step := range evalHistory {
		actualBGs[i] = step.BGError
	}

	models := []struct {
		Name       string
		ModelType  string
		EnableLSTM bool
	}{
		{"Hovorka", "hovorka", false},
		{"Hovorka + LSTM", "hovorka", true},
		{"UVA/Padova", "uva_padova", false},
		{"UVA/Padova + LSTM", "uva_padova", true},
	}

	var scores []ModelScore

	for _, mConfig := range models {
		startingBG := contextHistory[0].BGError

		var physModel solver.Model
		if mConfig.ModelType == "uva_padova" {
			basalRate := contextHistory[0].BasalRateUHr
			uvaModel := model.NewUvaPadovaModel(weight, startingBG, basalRate)
			uvaModel.ApplyTuning(FetchChampionParameters())
			physModel = uvaModel
		} else {
			physModel = model.NewHovorkaModel(weight, startingBG/18.0182, 10.0)
		}

		// 1. Charge compartments using context
		for _, step := range contextHistory {
			physModel.SetBasalRate(step.BasalRateUHr)
			if step.CarbsG > 0 { physModel.AddMeal(step.CarbsG) }
			if step.ActiveInsulin > 0 { physModel.AddInsulin(step.ActiveInsulin) }
			
			dt := 1.0
			for t := 0.0; t < 5.0; t += dt {
				newState := solver.Integrate(t, physModel.GetStateVector(), dt, physModel.Equations)
				physModel.SetStateVector(newState)
			}
		}

		// 2. Force match to actual BG at the start of evaluation window
		latestContextBG := contextHistory[len(contextHistory)-1].BGError
		if hModel, ok := physModel.(*model.HovorkaModel); ok {
			state := hModel.GetStateVector()
			if state[0] > 0 {
				oldEGP := hModel.Params.EGP0 * hModel.Params.Weight * math.Max(0.0, 1.0 - state[7])
				state[0] = (latestContextBG / 18.0182) * (hModel.Params.VG * hModel.Params.Weight)
				state[1] = (state[5] * state[0]) / (hModel.Params.K12 + state[6])
				hModel.Params.EGP0 = oldEGP / (hModel.Params.Weight * math.Max(0.001, 1.0 - state[7]))
			}
			hModel.SetStateVector(state)
		} else if uvaModel, ok := physModel.(*model.UvaPadovaModel); ok {
			state := uvaModel.GetStateVector()
			oldGp := state[0]
			newGp := latestContextBG * uvaModel.Params.VG
			state[0] = newGp
			if oldGp > 0 {
				state[1] = state[1] * (newGp / oldGp)
			} else {
				state[1] = newGp
			}

			champParams := FetchChampionParameters()
			pEGP := 1.0
			if len(champParams) > 2 {
				pEGP = champParams[2]
			}

			Uid_ss := uvaModel.Params.K1*state[0] - uvaModel.Params.K2*state[1]
			EGP_ss := uvaModel.Params.Fcns + Uid_ss
			Ip_ss := uvaModel.Params.Ipb * uvaModel.Params.VI
			Il_ss := Ip_ss * uvaModel.Params.M2 / (uvaModel.Params.M1 + uvaModel.Params.M6)
			uvaModel.Params.Kp1 = (EGP_ss + uvaModel.Params.Kp2*state[0] + uvaModel.Params.Kp3*uvaModel.Params.Ipb + uvaModel.Params.Kp4*Il_ss) * pEGP

			uvaModel.SetStateVector(state)
		}

		// 3. Run evaluation window open-loop
		var predictions []float64
		for _, step := range evalHistory {
			physModel.SetBasalRate(step.BasalRateUHr)
			// Apply actual inputs as they happened
			if step.CarbsG > 0 { physModel.AddMeal(step.CarbsG) }
			if step.ActiveInsulin > 0 { physModel.AddInsulin(step.ActiveInsulin) }

			dt := 1.0
			for t := 0.0; t < 5.0; t += dt {
				newState := solver.Integrate(t, physModel.GetStateVector(), dt, physModel.Equations)
				physModel.SetStateVector(newState)
			}

			// Record BG at the end of the 5-min step
			predictions = append(predictions, physModel.GetBG())
		}

		// 4. Apply LSTM residuals if enabled
		if mConfig.EnableLSTM {
			// Use the context history to predict the next 72 steps (6 hours).
			// For longer windows (12h/24h), we apply the 72 residuals we have
			// and smoothly decay the correction back to the physics baseline.
			residuals := mpc.FetchResiduals(contextHistory, len(evalHistory))
			if len(residuals) > 0 {
				lastResidual := 0.0
				for i := range predictions {
					if i < len(residuals) {
						lastResidual = residuals[i]
						predictions[i] += lastResidual
					} else {
						// Decay by 5% per 5-min step (~100 min time constant)
						lastResidual *= 0.95
						predictions[i] += lastResidual
					}
				}
			}
		}

		mae, rmse, correlation := calculateMetrics(predictions, actualBGs)
		
		// Blended Score logic
		// We want a higher score to be better.
		// A correlation of 1.0 is perfect, 0 is none, -1 is inverse.
		// RMSE is an error term (lower is better, typically 20-60).
		// Blended Score = (Max(0, Correlation) * 100) - RMSE
		// This prioritizes a strong positive correlation, while penalizing high RMSE.
		rVal := math.Max(0, correlation)
		blendedScore := (rVal * 100) - rmse

		scores = append(scores, ModelScore{
			Name:         mConfig.Name,
			MAE:          mae,
			RMSE:         rmse,
			Correlation:  correlation,
			BlendedScore: blendedScore,
			Predictions:  predictions,
		})
	}

	return scores, actualBGs
}

func handleLeaderboard(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	// For weight, we should ideally fetch from DB or config. 
	// We'll use the default 83.91 as used in the UI for now.
	weight := 83.91
	
	evalHoursStr := r.URL.Query().Get("hours")
	evalHours := 6
	if evalHoursStr != "" {
		if parsed, err := strconv.Atoi(evalHoursStr); err == nil && parsed > 0 {
			evalHours = parsed
		}
	}
	
	scores, actualBGs := RunModelCompetition(weight, evalHours)

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(LeaderboardResponse{
		ActualBGs: actualBGs,
		Scores:    scores,
	})
}
