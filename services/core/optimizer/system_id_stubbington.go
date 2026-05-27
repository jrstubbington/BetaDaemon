package optimizer

import (
	"math"
	"time"

	"betadaemon/core/model/stubbington"
	"betadaemon/core/mpc"
	"betadaemon/core/solver"
)

// EvaluateSystemIdStubbington is the Stubbington-Padova equivalent of EvaluateSystemId.
// It uses the SAME tuning vector, case studies, and loss function so the ablation
// study produces apples-to-apples comparisons between the two models.
//
// The only difference is the model instantiation: NewStubbingtonModel instead of
// NewUvaPadovaModel. The ApplyTuning mapping handles the rest.
func EvaluateSystemIdStubbington(weight float64, params []float64, history []mpc.TimeStep, medicationDoses []MedicationDose) float64 {
	// Use the SAME bounds enforcement as UvaPadova for fair comparison
	penalty := 0.0
	for i, p := range params {
		lowerBound := 0.90
		upperBound := 1.20

		if i == 0 {
			lowerBound = 0.25
			upperBound = 10.0
		} else if i == 1 {
			lowerBound = 0.50
			upperBound = 3.0
		} else if i == 3 {
			// IAS bounds can be wider for Stubbington because the 2-step cascade
			// prevents ISM-IAS degeneracy. The optimizer should find the true IAS.
			lowerBound = 0.3
			upperBound = 5.0
		} else if i == 2 {
			lowerBound = 0.60
			upperBound = 10.0
		} else if i == 4 {
			lowerBound = 0.75
			upperBound = 1.25
		} else if i == 5 {
			// Fasting EGP Decay — ignored by Stubbington but kept for vector compat
			lowerBound = 0.0
			upperBound = 0.2
		} else if i == 15 {
			lowerBound = 1.0
			upperBound = 1.0
		} else if i == 6 || i == 7 {
			lowerBound = 0.1
			upperBound = 5.0
		} else if i == 8 {
			lowerBound = 0.5
			upperBound = 5.0
		} else if i == 9 {
			lowerBound = 0.90
			upperBound = 1.10
		} else if i == 10 {
			lowerBound = 0.001
			upperBound = 0.50
		} else if i == 11 {
			lowerBound = 0.0
			upperBound = 1.0
		} else if i == 12 {
			lowerBound = 0.0
			upperBound = 1.0
		} else if i == 13 {
			lowerBound = 0.2
			upperBound = 2.0
		} else if i == 14 {
			lowerBound = 0.01
			upperBound = 0.50
		}

		if p < lowerBound {
			params[i] = lowerBound
			penalty += (lowerBound - p) * (lowerBound - p) * 1e6
		} else if p > upperBound {
			params[i] = upperBound
			penalty += (p - upperBound) * (p - upperBound) * 1e6
		}
	}

	studies := extractCaseStudies(history)
	if len(studies) == 0 {
		return math.MaxFloat64
	}

	var sumDTW float64
	var sumWeights float64
	numWindows := 0

	for _, study := range studies {
		contextWindow := study.ContextWindow
		evalWindow := study.EvalWindow

		var preds, actuals []float64
		validSteps := 0

		// 1. Create Stubbington model (same anchor as UvaPadova)
		trueFastingAnchor := 110.0
		basalRate := contextWindow[0].BasalRateUHr
		initialTimeSinceMeal := contextWindow[0].TimeSinceMeal

		m := stubbington.NewStubbingtonModel(weight, trueFastingAnchor, basalRate, initialTimeSinceMeal)
		m.ApplyTuning(params)
		m.InjectBG(contextWindow[0].BGError)

		// 2. Burn-in Phase (charge compartments)
		var recentBGs []float64
		medDoseIdx := 0

		for _, step := range contextWindow {
			m.SetBasalRate(step.BasalRateUHr)
			m.SetTimeSinceMeal(step.TimeSinceMeal)

			var stepTime time.Time
			if ts, err := time.Parse(time.RFC3339, step.Timestamp); err == nil {
				stepTime = ts
				wallHour := float64(ts.Hour()) + float64(ts.Minute())/60.0
				m.SetWallClockHour(wallHour)
			}

			// Inject medication doses
			if !stepTime.IsZero() {
				for medDoseIdx < len(medicationDoses) {
					doseTime, err := time.Parse(time.RFC3339, medicationDoses[medDoseIdx].Timestamp)
					if err != nil {
						medDoseIdx++
						continue
					}
					if doseTime.Before(stepTime.Add(5 * time.Minute)) {
						isXR := medicationDoses[medDoseIdx].Medication == "adderall_xr"
						m.AddStimulantDose(medicationDoses[medDoseIdx].DoseMg, isXR)
						medDoseIdx++
					} else {
						break
					}
				}
			}

			// Exercise
			activityLevel := step.StepRate / 120.0
			if activityLevel > 1.0 {
				activityLevel = 1.0
			}
			m.SetActivityLevel(activityLevel)

			if step.CarbsG > 0 {
				m.AddMeal(step.CarbsG, step.SugarsG, step.FatG, step.ProteinG, step.FiberG, step.GlycemicIndex)
			}
			if step.ActiveInsulin > 0 {
				m.AddInsulin(step.ActiveInsulin)
			}

			// EGP adaptation (Kalman)
			if step.BGError > 0 {
				recentBGs = append(recentBGs, step.BGError)
				if len(recentBGs) > 6 {
					recentBGs = recentBGs[1:]
				}
				m.AdaptEGPFromBGs(recentBGs, step.TimeSinceMeal)
			}

			dt := 1.0
			for t := 0.0; t < 5.0; t += dt {
				newState := solver.Integrate(t, m.GetStateVector(), dt, m.Equations)
				m.SetStateVector(newState)
			}
		}

		// Context → eval transition
		latestContextBG := contextWindow[len(contextWindow)-1].BGError
		bgRateMgDlMin := 0.0
		if len(contextWindow) >= 3 {
			bg0 := contextWindow[len(contextWindow)-3].BGError
			bg2 := contextWindow[len(contextWindow)-1].BGError
			bgRateMgDlMin = (bg2 - bg0) / (2.0 * 5.0)
		} else if len(contextWindow) >= 2 {
			bg0 := contextWindow[len(contextWindow)-2].BGError
			bg1 := contextWindow[len(contextWindow)-1].BGError
			bgRateMgDlMin = (bg1 - bg0) / 5.0
		}
		m.InjectBGWithRate(latestContextBG, bgRateMgDlMin)
		m.EGPOffset = 0.0

		// 3. Evaluation Phase — pure open-loop
		for _, step := range evalWindow {
			m.SetBasalRate(step.BasalRateUHr)
			m.SetTimeSinceMeal(step.TimeSinceMeal)

			var stepTime time.Time
			if ts, err := time.Parse(time.RFC3339, step.Timestamp); err == nil {
				stepTime = ts
				wallHour := float64(ts.Hour()) + float64(ts.Minute())/60.0
				m.SetWallClockHour(wallHour)
			}

			if !stepTime.IsZero() {
				for medDoseIdx < len(medicationDoses) {
					doseTime, err := time.Parse(time.RFC3339, medicationDoses[medDoseIdx].Timestamp)
					if err != nil {
						medDoseIdx++
						continue
					}
					if doseTime.Before(stepTime.Add(5 * time.Minute)) {
						isXR := medicationDoses[medDoseIdx].Medication == "adderall_xr"
						m.AddStimulantDose(medicationDoses[medDoseIdx].DoseMg, isXR)
						medDoseIdx++
					} else {
						break
					}
				}
			}

			activityLevel := step.StepRate / 120.0
			if activityLevel > 1.0 {
				activityLevel = 1.0
			}
			m.SetActivityLevel(activityLevel)

			if step.CarbsG > 0 {
				m.AddMeal(step.CarbsG, step.SugarsG, step.FatG, step.ProteinG, step.FiberG, step.GlycemicIndex)
			}
			if step.ActiveInsulin > 0 {
				m.AddInsulin(step.ActiveInsulin)
			}

			dt := 1.0
			for t := 0.0; t < 5.0; t += dt {
				newState := solver.Integrate(t, m.GetStateVector(), dt, m.Equations)
				m.SetStateVector(newState)
			}

			nextActual := step.BGError
			if nextActual > 0 {
				pred := m.GetBG()
				preds = append(preds, pred)
				actuals = append(actuals, nextActual)
				validSteps++
			}
		}

		if len(preds) > 0 {
			// Use the EXACT SAME loss function as UvaPadova for fair comparison
			denominator := float64(len(history))
			var progress float64
			if denominator > 0 {
				progress = float64(study.OriginalIdx) / denominator
			} else {
				progress = 1.0
			}
			recencyWeight := math.Exp(2.3 * progress)

			var windowError float64
			var sumP, sumA, sumPA, sumP2, sumA2 float64
			nPts := float64(len(preds))
			minutesSinceMeal := 999.0

			for k := 0; k < len(preds); k++ {
				if k < len(evalWindow) && evalWindow[k].CarbsG > 0 {
					minutesSinceMeal = 0.0
				} else {
					minutesSinceMeal += 5.0
				}

				postprandialWeight := 1.0
				if minutesSinceMeal <= 120.0 {
					postprandialWeight = 1.0 + 14.0*math.Exp(-minutesSinceMeal/40.0)
				}

				bgWeight := 1.0
				if actuals[k] < 70.0 {
					bgWeight = 3.0
				} else if actuals[k] < 90.0 {
					bgWeight = 1.5
				}
				windowError += huberLoss(preds[k], actuals[k], 15.0) * bgWeight * postprandialWeight

				sumP += preds[k]
				sumA += actuals[k]
				sumPA += preds[k] * actuals[k]
				sumP2 += preds[k] * preds[k]
				sumA2 += actuals[k] * actuals[k]
			}

			// Shape correlation penalty (same as UvaPadova)
			actualMin, actualMax := actuals[0], actuals[0]
			for _, a := range actuals {
				if a < actualMin {
					actualMin = a
				}
				if a > actualMax {
					actualMax = a
				}
			}
			actualRange := actualMax - actualMin
			if actualRange < 10.0 {
				actualRange = 10.0
			}

			corrNum := nPts*sumPA - sumP*sumA
			corrDenP := math.Sqrt(nPts*sumP2 - sumP*sumP)
			corrDenA := math.Sqrt(nPts*sumA2 - sumA*sumA)

			shapePenalty := 0.0
			if corrDenP > 1e-6 && corrDenA > 1e-6 {
				correlation := corrNum / (corrDenP * corrDenA)
				shapePenalty = (1.0 - correlation) * actualRange * 10.0
			} else {
				shapePenalty = actualRange * 10.0
			}

			// Peak/valley amplitude
			predMin, predMax := preds[0], preds[0]
			for _, p := range preds {
				if p < predMin {
					predMin = p
				}
				if p > predMax {
					predMax = p
				}
			}
			peakDelta := math.Abs((predMax - predMin) - actualRange)
			peakPenalty := peakDelta * 2.0

			// Postprandial peak amplitude
			ppPeakPenalty := 0.0
			minutesSinceMeal = 999.0
			for k := 0; k < len(preds); k++ {
				if k < len(evalWindow) && evalWindow[k].CarbsG > 0 {
					minutesSinceMeal = 0.0
				} else {
					minutesSinceMeal += 5.0
				}
				if minutesSinceMeal >= 30.0 && minutesSinceMeal <= 90.0 {
					ppError := math.Abs(preds[k] - actuals[k])
					ppPeakPenalty += ppError * 3.0
				}
			}

			avgError := (windowError/nPts + shapePenalty + peakPenalty + ppPeakPenalty/nPts) * recencyWeight * study.Weight
			sumDTW += avgError
			sumWeights += recencyWeight * study.Weight
			numWindows++
		}
	}

	if numWindows == 0 {
		return math.MaxFloat64
	}

	return sumDTW/sumWeights + penalty
}

// createStubbingtonForStudy creates a Stubbington model, applies tuning,
// injects initial BG, and returns it ready for burn-in simulation.
func createStubbingtonForStudy(weight float64, params []float64, contextWindow []mpc.TimeStep) *stubbington.StubbingtonModel {
	trueFastingAnchor := 110.0
	basalRate := contextWindow[0].BasalRateUHr
	initialTimeSinceMeal := contextWindow[0].TimeSinceMeal

	m := stubbington.NewStubbingtonModel(weight, trueFastingAnchor, basalRate, initialTimeSinceMeal)
	m.ApplyTuning(params)
	m.InjectBG(contextWindow[0].BGError)
	return m
}

// runStubbingtonBurnIn runs the context window (burn-in) phase on a Stubbington model.
// Returns the medDoseIdx cursor so the eval phase can continue medication injection.
func runStubbingtonBurnIn(m *stubbington.StubbingtonModel, contextWindow []mpc.TimeStep, medicationDoses []MedicationDose) int {
	var recentBGs []float64
	medDoseIdx := 0

	for _, step := range contextWindow {
		m.SetBasalRate(step.BasalRateUHr)
		m.SetTimeSinceMeal(step.TimeSinceMeal)

		var stepTime time.Time
		if ts, err := time.Parse(time.RFC3339, step.Timestamp); err == nil {
			stepTime = ts
			wallHour := float64(ts.Hour()) + float64(ts.Minute())/60.0
			m.SetWallClockHour(wallHour)
		}

		if !stepTime.IsZero() {
			for medDoseIdx < len(medicationDoses) {
				doseTime, err := time.Parse(time.RFC3339, medicationDoses[medDoseIdx].Timestamp)
				if err != nil {
					medDoseIdx++
					continue
				}
				if doseTime.Before(stepTime.Add(5 * time.Minute)) {
					isXR := medicationDoses[medDoseIdx].Medication == "adderall_xr"
					m.AddStimulantDose(medicationDoses[medDoseIdx].DoseMg, isXR)
					medDoseIdx++
				} else {
					break
				}
			}
		}

		activityLevel := step.StepRate / 120.0
		if activityLevel > 1.0 {
			activityLevel = 1.0
		}
		m.SetActivityLevel(activityLevel)

		if step.CarbsG > 0 {
			m.AddMeal(step.CarbsG, step.SugarsG, step.FatG, step.ProteinG, step.FiberG, step.GlycemicIndex)
		}
		if step.ActiveInsulin > 0 {
			m.AddInsulin(step.ActiveInsulin)
		}

		if step.BGError > 0 {
			recentBGs = append(recentBGs, step.BGError)
			if len(recentBGs) > 6 {
				recentBGs = recentBGs[1:]
			}
			m.AdaptEGPFromBGs(recentBGs, step.TimeSinceMeal)
		}

		dt := 1.0
		for t := 0.0; t < 5.0; t += dt {
			newState := solver.Integrate(t, m.GetStateVector(), dt, m.Equations)
			m.SetStateVector(newState)
		}
	}

	// Inject rate-aware BG at context→eval boundary
	latestContextBG := contextWindow[len(contextWindow)-1].BGError
	bgRateMgDlMin := 0.0
	if len(contextWindow) >= 3 {
		bg0 := contextWindow[len(contextWindow)-3].BGError
		bg2 := contextWindow[len(contextWindow)-1].BGError
		bgRateMgDlMin = (bg2 - bg0) / (2.0 * 5.0)
	} else if len(contextWindow) >= 2 {
		bg0 := contextWindow[len(contextWindow)-2].BGError
		bg1 := contextWindow[len(contextWindow)-1].BGError
		bgRateMgDlMin = (bg1 - bg0) / 5.0
	}
	m.InjectBGWithRate(latestContextBG, bgRateMgDlMin)
	m.EGPOffset = 0.0

	return medDoseIdx
}

// generateStubbingtonTrajectory produces a prediction overlay for the UI using
// the Stubbington model. Mirrors generateTrajectoryWithActuals.
func generateStubbingtonTrajectory(weight float64, params []float64, history []mpc.TimeStep, medicationDoses []MedicationDose) TrajectoryResult {
	studies := extractCaseStudies(history)
	if len(studies) == 0 {
		return TrajectoryResult{}
	}

	study := studies[0]
	paramsCopy := make([]float64, len(params))
	copy(paramsCopy, params)

	m := createStubbingtonForStudy(weight, paramsCopy, study.ContextWindow)
	medDoseIdx := runStubbingtonBurnIn(m, study.ContextWindow, medicationDoses)

	var predictions, actuals []float64
	for _, step := range study.EvalWindow {
		m.SetBasalRate(step.BasalRateUHr)
		m.SetTimeSinceMeal(step.TimeSinceMeal)

		var stepTime time.Time
		if ts, err := time.Parse(time.RFC3339, step.Timestamp); err == nil {
			stepTime = ts
			wallHour := float64(ts.Hour()) + float64(ts.Minute())/60.0
			m.SetWallClockHour(wallHour)
		}

		if !stepTime.IsZero() {
			for medDoseIdx < len(medicationDoses) {
				doseTime, err := time.Parse(time.RFC3339, medicationDoses[medDoseIdx].Timestamp)
				if err != nil {
					medDoseIdx++
					continue
				}
				if doseTime.Before(stepTime.Add(5 * time.Minute)) {
					isXR := medicationDoses[medDoseIdx].Medication == "adderall_xr"
					m.AddStimulantDose(medicationDoses[medDoseIdx].DoseMg, isXR)
					medDoseIdx++
				} else {
					break
				}
			}
		}

		activityLevel := step.StepRate / 120.0
		if activityLevel > 1.0 {
			activityLevel = 1.0
		}
		m.SetActivityLevel(activityLevel)

		if step.CarbsG > 0 {
			m.AddMeal(step.CarbsG, step.SugarsG, step.FatG, step.ProteinG, step.FiberG, step.GlycemicIndex)
		}
		if step.ActiveInsulin > 0 {
			m.AddInsulin(step.ActiveInsulin)
		}

		dt := 1.0
		for t := 0.0; t < 5.0; t += dt {
			newState := solver.Integrate(t, m.GetStateVector(), dt, m.Equations)
			m.SetStateVector(newState)
		}

		predictions = append(predictions, m.GetBG())
		if step.BGError > 0 {
			actuals = append(actuals, step.BGError)
		} else {
			actuals = append(actuals, -1)
		}
	}

	return TrajectoryResult{Predictions: predictions, Actuals: actuals}
}

// computeAveragedCGEGAStubbington computes CG-EGA clinical accuracy across all
// case studies using the Stubbington model. Mirrors computeAveragedCGEGA.
func computeAveragedCGEGAStubbington(weight float64, params []float64, history []mpc.TimeStep, medicationDoses []MedicationDose,
	cgegaFunc func(predictions, actuals []float64, dtMinutes float64) (overall, benign, hypo, eu, hyper float64),
) (overall, benign, hypo, eu, hyper float64) {
	paramsCopy := make([]float64, len(params))
	copy(paramsCopy, params)

	studies := extractCaseStudies(history)
	if len(studies) == 0 || cgegaFunc == nil {
		return 0, 0, 0, 0, 0
	}

	var sumOverall, sumBenign float64
	var sumHypo, sumEu, sumHyper float64
	var hypoWindows, euWindows, hyperWindows int
	validWindows := 0

	for _, study := range studies {
		m := createStubbingtonForStudy(weight, paramsCopy, study.ContextWindow)
		medDoseIdx := runStubbingtonBurnIn(m, study.ContextWindow, medicationDoses)

		var windowPreds, windowActuals []float64
		for _, step := range study.EvalWindow {
			m.SetBasalRate(step.BasalRateUHr)
			m.SetTimeSinceMeal(step.TimeSinceMeal)

			var stepTime time.Time
			if ts, err := time.Parse(time.RFC3339, step.Timestamp); err == nil {
				stepTime = ts
				wallHour := float64(ts.Hour()) + float64(ts.Minute())/60.0
				m.SetWallClockHour(wallHour)
			}

			if !stepTime.IsZero() {
				for medDoseIdx < len(medicationDoses) {
					doseTime, err := time.Parse(time.RFC3339, medicationDoses[medDoseIdx].Timestamp)
					if err != nil {
						medDoseIdx++
						continue
					}
					if doseTime.Before(stepTime.Add(5 * time.Minute)) {
						isXR := medicationDoses[medDoseIdx].Medication == "adderall_xr"
						m.AddStimulantDose(medicationDoses[medDoseIdx].DoseMg, isXR)
						medDoseIdx++
					} else {
						break
					}
				}
			}

			activityLevel := step.StepRate / 120.0
			if activityLevel > 1.0 {
				activityLevel = 1.0
			}
			m.SetActivityLevel(activityLevel)

			if step.CarbsG > 0 {
				m.AddMeal(step.CarbsG, step.SugarsG, step.FatG, step.ProteinG, step.FiberG, step.GlycemicIndex)
			}
			if step.ActiveInsulin > 0 {
				m.AddInsulin(step.ActiveInsulin)
			}

			dt := 1.0
			for t := 0.0; t < 5.0; t += dt {
				newState := solver.Integrate(t, m.GetStateVector(), dt, m.Equations)
				m.SetStateVector(newState)
			}

			if step.BGError > 0 {
				windowPreds = append(windowPreds, m.GetBG())
				windowActuals = append(windowActuals, step.BGError)
			}
		}

		if len(windowPreds) > 1 {
			wOverall, wBenign, wHypo, wEu, wHyper := cgegaFunc(windowPreds, windowActuals, 5.0)
			sumOverall += wOverall
			sumBenign += wBenign
			if wHypo > 0 {
				sumHypo += wHypo
				hypoWindows++
			}
			if wEu > 0 {
				sumEu += wEu
				euWindows++
			}
			if wHyper > 0 {
				sumHyper += wHyper
				hyperWindows++
			}
			validWindows++
		}
	}

	if validWindows == 0 {
		return 0, 0, 0, 0, 0
	}

	n := float64(validWindows)
	overall = sumOverall / n
	benign = sumBenign / n
	if hypoWindows > 0 {
		hypo = sumHypo / float64(hypoWindows)
	}
	if euWindows > 0 {
		eu = sumEu / float64(euWindows)
	}
	if hyperWindows > 0 {
		hyper = sumHyper / float64(hyperWindows)
	}
	return overall, benign, hypo, eu, hyper
}
