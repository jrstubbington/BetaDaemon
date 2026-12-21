package main

import (
	"bytes"
	"encoding/json"
	"log"
	"math"
	"net/http"
	"sort"
	"strings"
	"time"

	"betadaemon/core/model/stubbington"
	"betadaemon/core/mpc"
	"betadaemon/core/optimizer"
	"betadaemon/core/solver"
	"betadaemon/pkg/dbschema"
)

// TrainSample represents a training sample to send to ML service
type TrainSample struct {
	History         []mpc.TimeStep `json:"history"`
	TargetResiduals []float64      `json:"target_residuals"`
}

type TrainRequest struct {
	Samples []TrainSample `json:"samples"`
}

func clampTrainerResidual(v float64) float64 {
	if v > 250.0 {
		return 250.0
	}
	if v < -250.0 {
		return -250.0
	}
	return v
}

func loadTrainerMedDoses(hours int) ([]optimizer.MedicationDose, []time.Time) {
	rawDoses, err := GetRecentMedicationDoses(hours)
	if err != nil || len(rawDoses) == 0 {
		return nil, nil
	}
	optMeds := make([]optimizer.MedicationDose, 0, len(rawDoses))
	doseTimes := make([]time.Time, 0, len(rawDoses))
	for _, d := range rawDoses {
		optMeds = append(optMeds, optimizer.MedicationDose{
			ID:         d.ID,
			Timestamp:  d.Timestamp,
			Medication: d.Medication,
			DoseMg:     d.DoseMg,
			Notes:      d.Notes,
		})
		if dt, err := time.Parse(time.RFC3339, d.Timestamp); err == nil {
			doseTimes = append(doseTimes, dt)
		}
	}
	sort.Slice(doseTimes, func(i, j int) bool { return doseTimes[i].Before(doseTimes[j]) })
	return optMeds, doseTimes
}

func loadTrainerWeight() float64 {
	return GetPatientWeightKg()
}

func applyTrainerStimulantDoses(sm *stubbington.StubbingtonModel, stepTime time.Time, optMeds []optimizer.MedicationDose, medIdx *int) {
	if stepTime.IsZero() || medIdx == nil {
		return
	}
	bucketEnd := stepTime.Add(5 * time.Minute)
	for *medIdx < len(optMeds) {
		doseTime, err := time.Parse(time.RFC3339, optMeds[*medIdx].Timestamp)
		if err != nil {
			*medIdx++
			continue
		}
		if doseTime.Before(bucketEnd) {
			isXR := optMeds[*medIdx].Medication == "adderall_xr"
			sm.AddStimulantDose(optMeds[*medIdx].DoseMg, isXR)
			*medIdx++
		} else {
			break
		}
	}
}

func StartAutonomousTrainer() {
	go func() {
		// Wait a bit before first run
		time.Sleep(30 * time.Second)

		for {
			log.Println("[Trainer] Starting autonomous 47-state Stubbington-Padova residual training cycle...")

			// We need 96 steps total (24 context + 72 target)
			// Fetch up to 28 days (8064 steps) to generate a rich dataset across weeks
			history := FetchExtendedHistoryFromDB(28 * 24)

			if len(history) < 96 {
				log.Println("[Trainer] Not enough history to train ML model.")
			} else {
				weight := loadTrainerWeight()
				champParams := FetchChampionParameters()
				optMeds, doseTimes := loadTrainerMedDoses(28*24 + 48)
				samples := BuildResidualTrainingSamples(history, weight, champParams, optMeds, doseTimes)

				if len(samples) > 0 {
					log.Printf("[Trainer] Sending %d 47-state residual samples to ML service...", len(samples))

					reqBody, _ := json.Marshal(TrainRequest{Samples: samples})
					resp, err := http.Post("http://127.0.0.1:8000/train", "application/json", bytes.NewBuffer(reqBody))
					if err != nil {
						log.Printf("[Trainer] Failed to send training data: %v", err)
					} else {
						resp.Body.Close()
						log.Printf("[Trainer] Successfully sent training data. Status: %s", resp.Status)
					}
				} else {
					log.Println("[Trainer] No valid training samples found in the last 28d.")
				}
			}

			// Run once every 24 hours
			time.Sleep(24 * time.Hour)
		}
	}()
}

// BuildResidualTrainingSamples builds 96-step (24 context + 72 target) residual training
// samples while excluding any window contaminated by an ai_estimate meal or its 4h postprandial horizon.
func BuildResidualTrainingSamples(history []mpc.TimeStep, weight float64, champParams []float64, optMeds []optimizer.MedicationDose, doseTimes []time.Time) []TrainSample {
	if len(history) < 96 {
		return nil
	}

	aiContaminated := make([]bool, len(history))
	for j, step := range history {
		if strings.EqualFold(strings.TrimSpace(step.MealSourceConfidence), dbschema.MealSourceAIEstimate) {
			end := j + optimizer.AIEstimateExclusionSteps
			if end > len(history) {
				end = len(history)
			}
			for k := j; k < end; k++ {
				aiContaminated[k] = true
			}
		}
	}

	var samples []TrainSample
	scratch := solver.NewScratchBuffer(stubbington.NumStates)

	for i := 0; i <= len(history)-96; i += 3 { // step by 15 mins (3 * 5m)
		windowClean := true
		for k := i; k < i+96; k++ {
			if aiContaminated[k] {
				windowClean = false
				break
			}
		}
		if !windowClean {
			continue
		}

		contextHistory := history[i : i+24]
		targetHistory := history[i+24 : i+96]

		startingBG := contextHistory[0].BGError
		if startingBG <= 0 {
			startingBG = 100.0
		}

		basalRate := contextHistory[0].BasalRateUHr
		if basalRate <= 0 {
			basalRate = 0.75
		}
		initialTSM := contextHistory[0].TimeSinceMeal
		sm := stubbington.NewStubbingtonModel(weight, 110.0, basalRate, initialTSM)
		configureAutoBasalModel(sm, getDB())
		sm.ApplyTuning(champParams)
		sm.EnableAutoBasal = false

		medIdx := 0
		if startTime, err := time.Parse(time.RFC3339, contextHistory[0].Timestamp); err == nil {
			medIdx = optimizer.PreseedStimulantPKState(sm, startTime, optMeds)
			priorCaff := QueryCaffeineDosesInRange(getDB(), startTime.Add(-time.Duration(stubbington.CaffeineWindowMin)*time.Minute), startTime)
			for _, cd := range priorCaff {
				elapsedMin := startTime.Sub(cd.ts).Minutes()
				if elapsedMin >= 0 && elapsedMin <= stubbington.CaffeineWindowMin {
					sm.AddCaffeineDoseAtOffset(elapsedMin, cd.mg)
				}
			}
			priorAlc := QueryAlcoholDosesInRange(getDB(), startTime.Add(-time.Duration(stubbington.AlcoholWindowMin)*time.Minute), startTime)
			for _, ad := range priorAlc {
				elapsedMin := startTime.Sub(ad.ts).Minutes()
				if elapsedMin >= 0 && elapsedMin <= stubbington.AlcoholWindowMin {
					sm.AddAlcoholDoseAtOffset(elapsedMin, ad.grams)
				}
			}
		}
		sm.InjectBG(startingBG)

		lstmContext := make([]mpc.TimeStep, len(contextHistory))
		copy(lstmContext, contextHistory)

		var recentContextBGs []float64
		for k, step := range contextHistory {
			// BasalRateUHr == 0.0 is a real pump suspension — pass it through.
			if step.BasalRateUHr >= 0 {
				sm.SetBasalRate(step.BasalRateUHr)
			}
			sm.OP5StateOverride = step.OP5BasalState
			sm.SetTimeSinceMeal(step.TimeSinceMeal)

			var stepTime time.Time
			if ts, err := time.Parse(time.RFC3339, step.Timestamp); err == nil {
				stepTime = ts
				localTS := ts.Local()
				sm.SetWallClockHour(float64(localTS.Hour()) + float64(localTS.Minute())/60.0)
			}
			applyTrainerStimulantDoses(sm, stepTime, optMeds, &medIdx)

			act := step.StepRate / 120.0
			if act > 1.0 {
				act = 1.0
			}
			sm.SetActivityLevel(act)
			if step.HasWakeTime {
				sm.SetMinutesSinceWake(step.MinutesSinceWake)
			} else {
				sm.ClearWakeTime()
			}

			if step.CarbsG > 0 || step.FatG > 0 || step.ProteinG > 0 {
				sm.AddMeal(step.CarbsG, step.SugarsG, step.FatG, step.ProteinG, step.FiberG, step.GlycemicIndex)
			}
			if step.CaffeineMg > 0 {
				sm.AddCaffeineDose(step.CaffeineMg)
			}
			if step.AlcoholGrams > 0 {
				sm.AddAlcoholDose(step.AlcoholGrams)
			}
			if step.ActiveInsulin > 0 {
				sm.AddInsulin(step.ActiveInsulin)
			}

			odePred := sm.GetBG()
			odeResid := 0.0
			if step.BGError > 0 {
				odeResid = clampTrainerResidual(step.BGError - odePred)
				recentContextBGs = append(recentContextBGs, step.BGError)
				if len(recentContextBGs) > 3 {
					recentContextBGs = recentContextBGs[1:]
				}
			}

			endo := sm.Endocrine.GetCurrentOutputs(sm.State)
			lstmContext[k].BGError = odeResid
			lstmContext[k].SympSigma = endo.SympTone
			lstmContext[k].SympTolerance = sm.State[stubbington.StateSympTolerance]
			lstmContext[k].HoursSinceDose = mpc.HoursSinceLastDose(stepTime, doseTimes)

			integrateStubbingtonStepFast(sm, step, scratch)
		}

		// Force match to actual BG + rate at start of evaluation window
		if len(recentContextBGs) > 0 {
			latestContextBG := recentContextBGs[len(recentContextBGs)-1]
			rate := 0.0
			if len(recentContextBGs) == 3 {
				rate = (recentContextBGs[2] - recentContextBGs[0]) / 10.0
			} else if len(recentContextBGs) == 2 {
				rate = (recentContextBGs[1] - recentContextBGs[0]) / 5.0
			}
			sm.InjectBGWithRate(latestContextBG, rate)
		} else if latestBG := contextHistory[len(contextHistory)-1].BGError; latestBG > 0 {
			sm.InjectBG(latestBG)
		}
		sm.SetEGPOffset(0.0)

		// Run evaluation window open-loop and calculate residuals (actual - 47-state ODE)
		targetResiduals := make([]float64, 0, len(targetHistory))
		for _, step := range targetHistory {
			// BasalRateUHr == 0.0 is a real pump suspension — pass it through.
			if step.BasalRateUHr >= 0 {
				sm.SetBasalRate(step.BasalRateUHr)
			}
			sm.OP5StateOverride = step.OP5BasalState
			sm.SetTimeSinceMeal(step.TimeSinceMeal)

			var stepTime time.Time
			if ts, err := time.Parse(time.RFC3339, step.Timestamp); err == nil {
				stepTime = ts
				localTS := ts.Local()
				sm.SetWallClockHour(float64(localTS.Hour()) + float64(localTS.Minute())/60.0)
			}
			applyTrainerStimulantDoses(sm, stepTime, optMeds, &medIdx)

			act := step.StepRate / 120.0
			if act > 1.0 {
				act = 1.0
			}
			sm.SetActivityLevel(act)
			if step.HasWakeTime {
				sm.SetMinutesSinceWake(step.MinutesSinceWake)
			} else {
				sm.ClearWakeTime()
			}

			if step.CarbsG > 0 || step.FatG > 0 || step.ProteinG > 0 {
				sm.AddMeal(step.CarbsG, step.SugarsG, step.FatG, step.ProteinG, step.FiberG, step.GlycemicIndex)
			}
			if step.CaffeineMg > 0 {
				sm.AddCaffeineDose(step.CaffeineMg)
			}
			if step.AlcoholGrams > 0 {
				sm.AddAlcoholDose(step.AlcoholGrams)
			}
			if step.ActiveInsulin > 0 {
				sm.AddInsulin(step.ActiveInsulin)
			}

			integrateStubbingtonStepFast(sm, step, scratch)

			predicted := sm.GetBG()
			actual := step.BGError
			if actual <= 0 || math.IsNaN(predicted) || math.IsInf(predicted, 0) {
				targetResiduals = nil
				break
			}
			targetResiduals = append(targetResiduals, actual-predicted)
		}

		if targetResiduals != nil && len(targetResiduals) == 72 {
			samples = append(samples, TrainSample{
				History:         lstmContext,
				TargetResiduals: targetResiduals,
			})
		}
	}

	return samples
}

// integrateStubbingtonStepFast advances sm by 5 minutes (5 × 1 min RK4), delivering any
// active extended-wave bolus (step.ExtendedInsulinUHr) without letting EnableAutoBasal
// suspend or scale the extended wave.
func integrateStubbingtonStepFast(sm *stubbington.StubbingtonModel, step mpc.TimeStep, scratch *solver.ScratchBuffer) {
	baseBasalUHr := sm.BasalRateUHr
	useBasalWave := step.ExtendedInsulinUHr > 0 && !sm.EnableAutoBasal
	if useBasalWave {
		sm.SetBasalRate(baseBasalUHr + step.ExtendedInsulinUHr)
	}
	for t := 0.0; t < 5.0; t += 1.0 {
		if step.ExtendedInsulinUHr > 0 && !useBasalWave {
			sm.AddInsulin(step.ExtendedInsulinUHr / 60.0)
		}
		next := solver.IntegrateFast(t, sm.GetStateVector(), 1.0, sm.EquationsInto, scratch)
		sm.SetStateVector(next)
		sm.AdvanceForcingClocks(1.0)
	}
	if useBasalWave {
		sm.SetBasalRate(baseBasalUHr)
	}
}
