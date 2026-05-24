package main

import (
	"bytes"
	"encoding/json"
	"log"
	"net/http"
	"time"

	"betadaemon/core/model"
	"betadaemon/core/mpc"
	"betadaemon/core/solver"
)

// TrainSample represents a training sample to send to ML service
type TrainSample struct {
	History         []mpc.TimeStep `json:"history"`
	TargetResiduals []float64      `json:"target_residuals"`
}

type TrainRequest struct {
	Samples []TrainSample `json:"samples"`
}

func StartAutonomousTrainer() {
	go func() {
		// Wait a bit before first run
		time.Sleep(30 * time.Second)

		for {
			log.Println("[Trainer] Starting autonomous training cycle...")

			// We need 96 steps total (24 context + 72 target)
			// Let's fetch up to 28 days (8064 steps) to generate a rich dataset across weeks
			history := FetchExtendedHistoryFromDB(28 * 24)

			if len(history) < 96 {
				log.Println("[Trainer] Not enough history to train ML model.")
			} else {
				var samples []TrainSample
				weight := 70.0 // Default

				for i := 0; i <= len(history)-96; i += 3 { // step by 15 mins (3 * 5m) to increase sample density
					contextHistory := history[i : i+24]
					targetHistory := history[i+24 : i+96]

					startingBG := contextHistory[0].BGError
					if startingBG <= 0 {
						startingBG = 100.0
					}

					// Always train against UVA/Padova for now as it performs best
					basalRate := contextHistory[0].BasalRateUHr
					initialTimeSinceMeal := contextHistory[len(contextHistory)-1].TimeSinceMeal
					
					// Anchor to true physiological fasting baseline
					trueFastingAnchor := 110.0
					uvaModel := model.NewUvaPadovaModel(weight, trueFastingAnchor, basalRate, initialTimeSinceMeal)
					uvaModel.ApplyTuning(FetchChampionParameters())
					
					// Gently inject the actual starting Dexcom reading
					uvaModel.InjectBG(startingBG)
					
					var physModel solver.Model = uvaModel
					// 1. Charge compartments using context
					var recentBGs []float64

					for _, step := range contextHistory {
						if step.CarbsG > 0 {
							physModel.AddMeal(step.CarbsG, step.SugarsG, step.FatG, step.ProteinG, step.FiberG, step.GlycemicIndex)
						}
						if step.ActiveInsulin > 0 {
							physModel.AddInsulin(step.ActiveInsulin)
						}
						physModel.SetBasalRate(step.BasalRateUHr)
						physModel.SetTimeSinceMeal(step.TimeSinceMeal)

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

					// 2. Force match to actual BG at the start of evaluation window
					latestContextBG := contextHistory[len(contextHistory)-1].BGError
					physModel.InjectBG(latestContextBG)

					// 3. Run evaluation window open-loop and calculate residuals
					var targetResiduals []float64
					for _, step := range targetHistory {
						if step.CarbsG > 0 {
							physModel.AddMeal(step.CarbsG, step.SugarsG, step.FatG, step.ProteinG, step.FiberG, step.GlycemicIndex)
						}
						if step.ActiveInsulin > 0 {
							physModel.AddInsulin(step.ActiveInsulin)
						}
						physModel.SetBasalRate(step.BasalRateUHr)
						physModel.SetTimeSinceMeal(step.TimeSinceMeal)

						dt := 1.0
						for t := 0.0; t < 5.0; t += dt {
							newState := solver.Integrate(t, physModel.GetStateVector(), dt, physModel.Equations)
							physModel.SetStateVector(newState)
						}

						predicted := physModel.GetBG()
						actual := step.BGError
						// If missing data, we fallback to predicting 0 residual,
						// or we could skip. For robust training, let's skip invalid samples.
						if actual <= 0 {
							targetResiduals = nil
							break
						}

						// Residual = Actual - Physics
						targetResiduals = append(targetResiduals, actual-predicted)
					}

					if targetResiduals != nil && len(targetResiduals) == 72 {
						// Create a copy of the context history for the sample
						historyCopy := make([]mpc.TimeStep, len(contextHistory))
						copy(historyCopy, contextHistory)

						samples = append(samples, TrainSample{
							History:         historyCopy,
							TargetResiduals: targetResiduals,
						})
					}
				}

				if len(samples) > 0 {
					log.Printf("[Trainer] Sending %d samples to ML service...", len(samples))

					reqBody, _ := json.Marshal(TrainRequest{Samples: samples})
					resp, err := http.Post("http://127.0.0.1:8000/train", "application/json", bytes.NewBuffer(reqBody))
					if err != nil {
						log.Printf("[Trainer] Failed to send training data: %v", err)
					} else {
						resp.Body.Close()
						log.Printf("[Trainer] Successfully sent training data. Status: %s", resp.Status)
					}
				} else {
					log.Println("[Trainer] No valid training samples found in the last 24h.")
				}
			}

			// Run once every 24 hours
			time.Sleep(24 * time.Hour)
		}
	}()
}
