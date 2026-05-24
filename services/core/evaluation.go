package main

import (
	"encoding/json"
	"log"
	"math"
	"net/http"
	"strconv"
	"time"

	"betadaemon/core/model"
	"betadaemon/core/mpc"
	"betadaemon/core/solver"
)

// ModelScore represents the evaluation of a specific model configuration
type ModelScore struct {
	Name            string    `json:"name"`
	MAE             float64   `json:"mae"`
	RMSE            float64   `json:"rmse"`
	Correlation     float64   `json:"correlation"`
	BlendedScore    float64   `json:"blended_score"`
	ClarkeZoneA     float64   `json:"clarke_zone_a"`
	CGEGAAccurate   float64   `json:"cgega_accurate"`
	CGEGABenign     float64   `json:"cgega_benign"`
	CGEGAHypoAcc    float64   `json:"cgega_hypo_acc"`
	CGEGAEuAcc      float64   `json:"cgega_eu_acc"`
	CGEGAHyperAcc   float64   `json:"cgega_hyper_acc"`
	Predictions     []float64 `json:"predictions"`
}

type LeaderboardResponse struct {
	ActualBGs []float64    `json:"actualBGs"`
	Scores    []ModelScore `json:"scores"`
}

type CaseStudyWindow struct {
	WindowIndex     int                    `json:"windowIndex"`
	Label           string                 `json:"label"`
	ContextBGs      []float64              `json:"contextBGs"`
	ActualBGs       []float64              `json:"actualBGs"`
	Predictions     []float64              `json:"predictions"`
	RMSE            float64                `json:"rmse"`
	ClarkeZoneA     float64                `json:"clarkeZoneA"`
	CGEGAAccurate   float64                `json:"cgegaAccurate"`
	CGEGABenign     float64                `json:"cgegaBenign"`
	CGEGAHypoAcc    float64                `json:"cgegaHypoAcc"`
	CGEGAEuAcc      float64                `json:"cgegaEuAcc"`
	CGEGAHyperAcc   float64                `json:"cgegaHyperAcc"`
	HasMeal         bool                   `json:"hasMeal"`
	HasCorrection   bool                   `json:"hasCorrection"`
	MealEvents      []CaseStudyMealEvent   `json:"mealEvents"`
	BolusEvents     []CaseStudyBolusEvent  `json:"bolusEvents"`
}

type CaseStudyMealEvent struct {
	StepIndex int     `json:"stepIndex"` // index into eval window (0 = start of prediction)
	CarbsG    float64 `json:"carbsG"`
}

type CaseStudyBolusEvent struct {
	StepIndex int     `json:"stepIndex"`
	Units     float64 `json:"units"`
}

type CaseStudyResponse struct {
	ModelName string            `json:"modelName"`
	Windows   []CaseStudyWindow `json:"windows"`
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
	// Fetch 48 hours to have plenty of windows to randomly select from
	totalStepsNeeded := (6 + evalHours) * 12
	fullHistory := FetchExtendedHistoryFromDB(48)
	if len(fullHistory) < totalStepsNeeded {
		fullHistory = FetchExtendedHistoryFromDB(6 + evalHours)
	}

	models := []struct {
		Name       string
		ModelType  string
		EnableLSTM bool
		IsBaseline bool
	}{
		{"Hovorka", "hovorka", false, false},
		{"Hovorka + LSTM", "hovorka", true, false},
		{"UVA/Padova (Dalla Man 2014)", "uva_padova_baseline", false, true},
		{"Stubbington-Padova", "uva_padova", false, false},
		{"Stubbington-Padova + LSTM", "uva_padova", true, false},
	}

	var finalScores []ModelScore
	for _, mConfig := range models {
		finalScores = append(finalScores, ModelScore{Name: mConfig.Name})
	}

	var recentActualBGs []float64

	// If we don't even have enough for one window, return early
	if len(fullHistory) < totalStepsNeeded {
		log.Println("Not enough history for competition, using padded/dummy data")
		return finalScores, recentActualBGs
	}

	// We will select 5 windows: the most recent one, and 4 random ones
	var startIndices []int

	// Add the most recent window
	recentStartIdx := len(fullHistory) - totalStepsNeeded
	startIndices = append(startIndices, recentStartIdx)

	// Pick up to 4 random windows if we have enough history
	maxStartIdx := len(fullHistory) - totalStepsNeeded
	if maxStartIdx > 0 {
		importRand := false
		for i := 0; i < 4; i++ {
			// To avoid importing math/rand explicitly here if not already imported,
			// we can pseudo-randomly pick based on timestamp or just evenly space them.
			// Actually, let's evenly space them over the available history for stability,
			// instead of true random which makes the UI jitter constantly.
			importRand = true
		}
		if importRand {
			stepSize := maxStartIdx / 4
			if stepSize > 0 {
				for i := 0; i < 4; i++ {
					startIndices = append(startIndices, i*stepSize)
				}
			}
		}
	}

	// For each model, evaluate over all selected windows and average the scores
	for mIdx, mConfig := range models {
		var sumMAE, sumRMSE, sumCorr, sumBlended, sumClarkeA float64
		var sumCGEGAAcc, sumCGEGABenign float64
		var sumCGEGAHypo, sumCGEGAEu, sumCGEGAHyper float64
		var hypoWindows, euWindows, hyperWindows int
		validWindows := 0

		for _, startIdx := range startIndices {
			contextHistory := fullHistory[startIdx : startIdx+72]
			evalHistory := fullHistory[startIdx+72 : startIdx+totalStepsNeeded]

			predictions, actuals := evaluateSingleWindow(mConfig, weight, contextHistory, evalHistory)

			if startIdx == recentStartIdx {
				recentActualBGs = actuals
				finalScores[mIdx].Predictions = predictions
			}

			mae, rmse, correlation := calculateMetrics(predictions, actuals)
			if rmse > 0 {
				// Clarke Error Grid Analysis (P-EGA)
				zoneAPercent, avgPenalty, _ := ClarkeEGA(predictions, actuals)

				// CG-EGA: Combined Point + Rate accuracy (Kovatchev 2004)
				// Uses 5-minute intervals matching our CGM sampling rate
				cgegaScores := CGEGA(predictions, actuals, 5.0)

				// BlendedScore now uses CG-EGA Overall Accurate% (higher = better)
				// This replaces the old -avgPenalty which was a Clarke-only metric.
				blendedScore := cgegaScores.OverallAccurate
				_ = avgPenalty // retained for backward compatibility in ClarkeZoneA
				sumMAE += mae
				sumRMSE += rmse
				sumCorr += correlation
				sumBlended += blendedScore
				sumClarkeA += zoneAPercent
				sumCGEGAAcc += cgegaScores.OverallAccurate
				sumCGEGABenign += cgegaScores.OverallBenign

				if cgegaScores.HypoTotal > 0 {
					sumCGEGAHypo += cgegaScores.HypoAccurate
					hypoWindows++
				}
				if cgegaScores.EuTotal > 0 {
					sumCGEGAEu += cgegaScores.EuAccurate
					euWindows++
				}
				if cgegaScores.HyperTotal > 0 {
					sumCGEGAHyper += cgegaScores.HyperAccurate
					hyperWindows++
				}

				validWindows++
			}
		}

		if validWindows > 0 {
			n := float64(validWindows)
			finalScores[mIdx].MAE = sumMAE / n
			finalScores[mIdx].RMSE = sumRMSE / n
			finalScores[mIdx].Correlation = sumCorr / n
			finalScores[mIdx].BlendedScore = sumBlended / n
			finalScores[mIdx].ClarkeZoneA = sumClarkeA / n
			finalScores[mIdx].CGEGAAccurate = sumCGEGAAcc / n
			finalScores[mIdx].CGEGABenign = sumCGEGABenign / n
			if hypoWindows > 0 {
				finalScores[mIdx].CGEGAHypoAcc = sumCGEGAHypo / float64(hypoWindows)
			}
			if euWindows > 0 {
				finalScores[mIdx].CGEGAEuAcc = sumCGEGAEu / float64(euWindows)
			}
			if hyperWindows > 0 {
				finalScores[mIdx].CGEGAHyperAcc = sumCGEGAHyper / float64(hyperWindows)
			}
		}
	}

	return finalScores, recentActualBGs
}

func evaluateSingleWindow(mConfig struct {
	Name       string
	ModelType  string
	EnableLSTM bool
	IsBaseline bool
}, weight float64, contextHistory []mpc.TimeStep, evalHistory []mpc.TimeStep) ([]float64, []float64) {
	startingBG := contextHistory[0].BGError

	var physModel solver.Model
	if mConfig.ModelType == "uva_padova" {
		basalRate := contextHistory[0].BasalRateUHr
		initialTimeSinceMeal := contextHistory[0].TimeSinceMeal // FIXED to use the start of the window

		// Anchor to true physiological fasting baseline
		trueFastingAnchor := 110.0
		uvaModel := model.NewUvaPadovaModel(weight, trueFastingAnchor, basalRate, initialTimeSinceMeal)
		uvaModel.ApplyTuning(FetchChampionParameters())

		// Gently inject the actual starting Dexcom reading
		uvaModel.InjectBG(startingBG)

		physModel = uvaModel
	} else if mConfig.ModelType == "uva_padova_baseline" {
		basalRate := contextHistory[0].BasalRateUHr
		initialTimeSinceMeal := contextHistory[0].TimeSinceMeal

		trueFastingAnchor := 110.0
		// Use published Dalla Man 2014 parameters — NO champion tuning
		baselineModel := model.NewBaselineUvaPadovaModel(weight, trueFastingAnchor, basalRate, initialTimeSinceMeal)
		baselineModel.InjectBG(startingBG)

		physModel = baselineModel
	} else {
		trueFastingAnchor := 110.0
		physModel = model.NewHovorkaModel(weight, trueFastingAnchor/18.0182, 10.0)
		physModel.InjectBG(startingBG)
	}

	// 1. Charge compartments using context
	var recentBGs []float64

	for _, step := range contextHistory {
		physModel.SetBasalRate(step.BasalRateUHr)
		physModel.SetTimeSinceMeal(step.TimeSinceMeal)

		// Propagate wall-clock hour for circadian modifiers
		if ts, err := time.Parse(time.RFC3339, step.Timestamp); err == nil {
			wallHour := float64(ts.Hour()) + float64(ts.Minute())/60.0
			physModel.SetWallClockHour(wallHour)
		}

		// Propagate exercise intensity from step count
		// Normalization: 120 steps/min = brisk walking = 1.0 activity level
		activityLevel := step.StepRate / 120.0
		if activityLevel > 1.0 {
			activityLevel = 1.0
		}
		physModel.SetActivityLevel(activityLevel)

		if step.CarbsG > 0 {
			physModel.AddMeal(step.CarbsG, step.SugarsG, step.FatG, step.ProteinG, step.FiberG, step.GlycemicIndex)
		}
		if step.ActiveInsulin > 0 {
			physModel.AddInsulin(step.ActiveInsulin)
		}

		// Train Liver (Kalman Filter), no teleportation
		if step.BGError > 0 {
			recentBGs = append(recentBGs, step.BGError)
			if len(recentBGs) > 6 {
				recentBGs = recentBGs[1:]
			}
			if uva, ok := physModel.(*model.UvaPadovaModel); ok {
				uva.AdaptEGPFromBGs(recentBGs, step.TimeSinceMeal)
			}
		}

		dt := 1.0
		for t := 0.0; t < 5.0; t += dt {
			newState := solver.Integrate(t, physModel.GetStateVector(), dt, physModel.Equations)
			physModel.SetStateVector(newState)
		}
	}

	// 2. Force match to actual BG at the start of evaluation window.
	// Compute rate from the last 3 context readings (~15 min) so the prediction
	// inherits the slope rather than starting with a flat tangent.
	latestContextBG := contextHistory[len(contextHistory)-1].BGError
	bgRateMgDlMin := 0.0
	if len(contextHistory) >= 3 {
		bg0 := contextHistory[len(contextHistory)-3].BGError
		bg2 := contextHistory[len(contextHistory)-1].BGError
		bgRateMgDlMin = (bg2 - bg0) / (2.0 * 5.0) // mg/dL per minute
	} else if len(contextHistory) >= 2 {
		bg0 := contextHistory[len(contextHistory)-2].BGError
		bg1 := contextHistory[len(contextHistory)-1].BGError
		bgRateMgDlMin = (bg1 - bg0) / 5.0
	}
	if uva, ok := physModel.(*model.UvaPadovaModel); ok {
		uva.InjectBGWithRate(latestContextBG, bgRateMgDlMin)
	} else {
		physModel.InjectBG(latestContextBG)
	}

	// Reset the EGP offset from burn-in. The liver adaptation during context may have
	// set a positive or negative offset (e.g., dawn phenomenon trend), and that bias
	// would carry into the entire eval window causing systematic drift.
	if uva, ok := physModel.(*model.UvaPadovaModel); ok {
		uva.EGPOffset = 0.0
	}

	// 3. Run evaluation window — pure open-loop physics.
	// EGP adaptation is intentionally NOT used here. During eval, live EGP adaptation
	// was acting as a smoothing filter (reading reality and adjusting the liver to match),
	// which suppressed peaks and valleys. The liver state from burn-in is sufficient.
	var predictions []float64
	var actuals []float64
	for _, step := range evalHistory {
		physModel.SetBasalRate(step.BasalRateUHr)
		physModel.SetTimeSinceMeal(step.TimeSinceMeal)

		// Propagate wall-clock hour for circadian modifiers
		if ts, err := time.Parse(time.RFC3339, step.Timestamp); err == nil {
			wallHour := float64(ts.Hour()) + float64(ts.Minute())/60.0
			physModel.SetWallClockHour(wallHour)
		}

		// Propagate exercise intensity from step count
		activityLevel := step.StepRate / 120.0
		if activityLevel > 1.0 {
			activityLevel = 1.0
		}
		physModel.SetActivityLevel(activityLevel)

		// Apply actual inputs as they happened
		if step.CarbsG > 0 {
			physModel.AddMeal(step.CarbsG, step.SugarsG, step.FatG, step.ProteinG, step.FiberG, step.GlycemicIndex)
		}
		if step.ActiveInsulin > 0 {
			physModel.AddInsulin(step.ActiveInsulin)
		}

		dt := 1.0
		for t := 0.0; t < 5.0; t += dt {
			newState := solver.Integrate(t, physModel.GetStateVector(), dt, physModel.Equations)
			physModel.SetStateVector(newState)
		}

		predictions = append(predictions, physModel.GetBG())
		actuals = append(actuals, step.BGError)
	}

	// 4. Apply LSTM residuals if enabled
	if mConfig.EnableLSTM {
		lstmContext := contextHistory
		if len(contextHistory) > 24 {
			lstmContext = contextHistory[len(contextHistory)-24:]
		}

		residuals := mpc.FetchResiduals(lstmContext, len(evalHistory))
		if len(residuals) > 0 {
			lastResidual := 0.0
			for i := range predictions {
				if i < len(residuals) {
					lastResidual = residuals[i]
					predictions[i] += lastResidual
				} else {
					lastResidual *= 0.95
					predictions[i] += lastResidual
				}
			}
		}
	}

	return predictions, actuals
}

func handleLeaderboard(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	// For weight, we should ideally fetch from DB or config.
	// We'll use the default 81.87 as used in the UI for now.
	weight := 81.87

	evalHoursStr := r.URL.Query().Get("hours")
	evalHours := 6
	if evalHoursStr != "" {
		if parsed, err := strconv.Atoi(evalHoursStr); err == nil && parsed > 0 {
			evalHours = parsed
		}
	}

	scores, actualBGs := RunModelCompetition(weight, evalHours)

	w.Header().Set("Content-Type", "application/json")
	err := json.NewEncoder(w).Encode(LeaderboardResponse{
		ActualBGs: actualBGs,
		Scores:    scores,
	})
	if err != nil {
		log.Printf("Error encoding leaderboard response: %v", err)
	}
}

func handleCaseStudies(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	weight := 81.87
	evalHours := 6
	contextSteps := 72 // 6 hours context (charging)
	evalSteps := evalHours * 12
	totalStepsNeeded := contextSteps + evalSteps

	fullHistory := FetchExtendedHistoryFromDB(48)
	if len(fullHistory) < totalStepsNeeded {
		http.Error(w, "Not enough history for case studies", http.StatusServiceUnavailable)
		return
	}

	// Build window start indices — same strategy as RunModelCompetition
	var startIndices []int
	recentStartIdx := len(fullHistory) - totalStepsNeeded
	startIndices = append(startIndices, recentStartIdx)

	maxStartIdx := len(fullHistory) - totalStepsNeeded
	if maxStartIdx > 0 {
		stepSize := maxStartIdx / 4
		if stepSize > 0 {
			for i := 0; i < 4; i++ {
				startIndices = append(startIndices, i*stepSize)
			}
		}
	}

	mConfig := struct {
		Name       string
		ModelType  string
		EnableLSTM bool
		IsBaseline bool
	}{"Stubbington-Padova", "uva_padova", false, false}

	var windows []CaseStudyWindow
	for wIdx, startIdx := range startIndices {
		contextHistory := fullHistory[startIdx : startIdx+contextSteps]
		evalHistory := fullHistory[startIdx+contextSteps : startIdx+totalStepsNeeded]

		predictions, actuals := evaluateSingleWindow(mConfig, weight, contextHistory, evalHistory)
		mae, rmse, _ := calculateMetrics(predictions, actuals)
		_ = mae

		zoneA := 0.0
		var cgega CGEGAScores
		if rmse > 0 {
			zoneA, _, _ = ClarkeEGA(predictions, actuals)
			cgega = CGEGA(predictions, actuals, 5.0)
		}

		// Extract context BGs for plotting the charge-up phase
		var contextBGs []float64
		for _, step := range contextHistory {
			contextBGs = append(contextBGs, step.BGError)
		}

		// Extract individual events with their timestep index
		hasMeal := false
		hasCorrection := false
		var mealEvents []CaseStudyMealEvent
		var bolusEvents []CaseStudyBolusEvent
		for stepIdx, step := range evalHistory {
			if step.CarbsG > 0 {
				hasMeal = true
				mealEvents = append(mealEvents, CaseStudyMealEvent{StepIndex: stepIdx, CarbsG: step.CarbsG})
			}
			if step.ActiveInsulin > 0.5 {
				hasCorrection = true
				bolusEvents = append(bolusEvents, CaseStudyBolusEvent{StepIndex: stepIdx, Units: step.ActiveInsulin})
			}
		}

		label := "Fasting"
		if hasMeal && hasCorrection {
			label = "Meal + Correction"
		} else if hasMeal {
			label = "Postprandial"
		} else if hasCorrection {
			label = "Correction Bolus"
		}

		if wIdx == 0 {
			label += " (Most Recent)"
		}

		windows = append(windows, CaseStudyWindow{
			WindowIndex:     wIdx,
			Label:           label,
			ContextBGs:      contextBGs,
			ActualBGs:       actuals,
			Predictions:     predictions,
			RMSE:            rmse,
			ClarkeZoneA:     zoneA,
			CGEGAAccurate:   cgega.OverallAccurate,
			CGEGABenign:     cgega.OverallBenign,
			CGEGAHypoAcc:    cgega.HypoAccurate,
			CGEGAEuAcc:      cgega.EuAccurate,
			CGEGAHyperAcc:   cgega.HyperAccurate,
			HasMeal:         hasMeal,
			HasCorrection:   hasCorrection,
			MealEvents:      mealEvents,
			BolusEvents:     bolusEvents,
		})
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(CaseStudyResponse{
		ModelName: "Stubbington-Padova",
		Windows:   windows,
	})
}
