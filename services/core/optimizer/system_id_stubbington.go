package optimizer

import (
	"fmt"
	"log"
	"math"
	"time"

	"betadaemon/core/model/stubbington"
	"betadaemon/core/mpc"
	"betadaemon/core/solver"
)

// EvaluateSystemIdStubbingtonDiag is a diagnostic version that logs per-case-study loss.
func EvaluateSystemIdStubbingtonDiag(weight float64, params []float64, history []mpc.TimeStep, medicationDoses []MedicationDose, testISM float64) {
	// Clone params so we don't mutate
	p := make([]float64, len(params))
	copy(p, params)
	p[0] = testISM

	studies := extractCaseStudies(history)
	log.Printf("[ISM-Diag] ISM=%.2f: %d case studies", testISM, len(studies))

	for si, study := range studies {
		contextWindow := study.ContextWindow
		evalWindow := study.EvalWindow

		trueFastingAnchor := 110.0
		basalRate := contextWindow[0].BasalRateUHr
		initialTimeSinceMeal := contextWindow[0].TimeSinceMeal

		m := stubbington.NewStubbingtonModel(weight, trueFastingAnchor, basalRate, initialTimeSinceMeal)
		m.ApplyTuning(p)
		m.InjectBG(contextWindow[0].BGError)

		var recentBGs []float64
		medDoseIdx := 0
		hasMeal := false

		for _, step := range contextWindow {
			m.SetBasalRate(step.BasalRateUHr)
			m.SetTimeSinceMeal(step.TimeSinceMeal)
			if ts, err := time.Parse(time.RFC3339, step.Timestamp); err == nil {
				wallHour := float64(ts.Hour()) + float64(ts.Minute())/60.0
				m.SetWallClockHour(wallHour)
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

		// Capture state at context→eval boundary
		stateVec := m.GetStateVector()
		xAtStart := stateVec[stubbington.StateX]
		xsAtStart := stateVec[stubbington.StateXs]
		xrAtStart := stateVec[stubbington.StateXReceptor]

		latestContextBG := contextWindow[len(contextWindow)-1].BGError
		m.AlignToSensor(latestContextBG)
		m.EGPOffset = 0.0

		var preds, actuals []float64
		for _, step := range evalWindow {
			m.SetBasalRate(step.BasalRateUHr)
			m.SetTimeSinceMeal(step.TimeSinceMeal)
			if ts, err := time.Parse(time.RFC3339, step.Timestamp); err == nil {
				wallHour := float64(ts.Hour()) + float64(ts.Minute())/60.0
				m.SetWallClockHour(wallHour)
			}
			activityLevel := step.StepRate / 120.0
			if activityLevel > 1.0 {
				activityLevel = 1.0
			}
			m.SetActivityLevel(activityLevel)
			if step.CarbsG > 0 {
				m.AddMeal(step.CarbsG, step.SugarsG, step.FatG, step.ProteinG, step.FiberG, step.GlycemicIndex)
				hasMeal = true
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
				preds = append(preds, m.GetBG())
				actuals = append(actuals, step.BGError)
			}
		}

		if len(preds) == 0 {
			continue
		}

		// Compute simple RMSE for this case study
		var sse float64
		for k := range preds {
			d := preds[k] - actuals[k]
			sse += d * d
		}
		rmse := math.Sqrt(sse / float64(len(preds)))

		mealStr := "FAST"
		if hasMeal {
			mealStr = "MEAL"
		}

		// Log first and last predictions
		firstPred := preds[0]
		lastPred := preds[len(preds)-1]
		firstActual := actuals[0]
		lastActual := actuals[len(actuals)-1]

		_ = medDoseIdx
		log.Printf("[ISM-Diag] ISM=%.2f CS#%d %s RMSE=%.1f | X0=%.1f Xs0=%.1f Xr0=%.1f | P0=%.0f→%.0f A0=%.0f→%.0f",
			testISM, si, mealStr, rmse,
			xAtStart, xsAtStart, xrAtStart,
			firstPred, lastPred, firstActual, lastActual)
		_ = fmt.Sprintf("") // satisfy import
	}
}

// EvaluateSystemIdStubbington is the Stubbington-Padova equivalent of EvaluateSystemId.
// It uses the SAME tuning vector, case studies, and loss function so the ablation
// study produces apples-to-apples comparisons between the two models.
//
// The only difference is the model instantiation: NewStubbingtonModel instead of
// NewUvaPadovaModel. The ApplyTuning mapping handles the rest.
func EvaluateSystemIdStubbington(weight float64, params []float64, history []mpc.TimeStep, medicationDoses []MedicationDose) float64 {
	// Use the SAME bounds enforcement as UvaPadova for fair comparison
	penalty := 0.0
	bounds := getParameterBounds()
	for i, p := range params {
		if i >= len(bounds) {
			continue
		}
		lowerBound := bounds[i][0]
		upperBound := bounds[i][1]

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
		m.AlignToSensor(latestContextBG)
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

			// Down-weight case studies starting at extreme BG (>220 mg/dL).
			// These represent pathological states (site failures, missed boluses)
			// where open-loop prediction is inherently unreliable. Without this,
			// a single BG=302 case study accounts for 29% of the ISM loss gap,
			// preventing convergence to physiological insulin sensitivity.
			bgRangeWeight := 1.0
			startBG := contextWindow[len(contextWindow)-1].BGError
			if startBG > 220.0 {
				excess := (startBG - 220.0) / 40.0          // normalized: 1.0 at BG=260
				bgRangeWeight = 1.0 / (1.0 + excess*excess) // at BG=260: 0.50, BG=302: 0.05
			}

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
				if minutesSinceMeal <= 300.0 {
					postprandialWeight = 1.0 + 14.0*math.Exp(-minutesSinceMeal/80.0)
				}

				bgWeight := 1.0
				if actuals[k] < 70.0 {
					bgWeight = 3.0
				} else if actuals[k] < 90.0 {
					bgWeight = 1.5
				}
				windowError += cauchyLoss(preds[k], actuals[k], 40.0) * bgWeight * postprandialWeight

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

			// Peak/valley amplitude penalty (using directional Huber loss like UvaPadova)
			predMin, predMax := preds[0], preds[0]
			for _, p := range preds {
				if p < predMin {
					predMin = p
				}
				if p > predMax {
					predMax = p
				}
			}

			// Scale by nPts so the penalty is amortized across the window.
			peakError := actualMax - predMax   // positive = model undershot peak
			valleyError := predMin - actualMin // positive = model overshot valley

			peakPenalty := 0.0
			if peakError > 0 {
				peakPenalty = cauchyLoss(predMax, actualMax, 15.0) * nPts
			}
			valleyPenalty := 0.0
			if valleyError > 0 {
				valleyPenalty = cauchyLoss(predMin, actualMin, 15.0) * nPts * 0.5
			}
			windowError += (peakPenalty + valleyPenalty)

			// Postprandial Peak Penalty: the global peak may occur during fasting.
			// This penalty targets the max BG within 90 min of each meal specifically.
			// Units: Huber mg/dL² — consistent with base loss and peak/valley penalty.
			ppPeakPenalty := 0.0
			if nPts > 6 {
				ppMinutesSinceMeal := 999.0
				ppMaxPred := 0.0
				ppMaxActual := 0.0
				ppPeakCount := 0
				for k := 0; k < len(preds); k++ {
					if k < len(evalWindow) && evalWindow[k].CarbsG > 0 {
						if ppPeakCount > 0 && ppMaxActual > 0 {
							ppErr := ppMaxActual - ppMaxPred
							if ppErr > 0 {
								ppPeakPenalty += cauchyLoss(ppMaxPred, ppMaxActual, 15.0) * nPts
							}
						}
						ppMinutesSinceMeal = 0.0
						ppMaxPred = preds[k]
						ppMaxActual = actuals[k]
						ppPeakCount++
					} else {
						ppMinutesSinceMeal += 5.0
					}
					if ppMinutesSinceMeal <= 300.0 {
						if preds[k] > ppMaxPred {
							ppMaxPred = preds[k]
						}
						if actuals[k] > ppMaxActual {
							ppMaxActual = actuals[k]
						}
					}
				}
				if ppPeakCount > 0 && ppMaxActual > 0 {
					ppErr := ppMaxActual - ppMaxPred
					if ppErr > 0 {
						ppPeakPenalty += huberLoss(ppMaxPred, ppMaxActual, 15.0) * nPts
					}
				}
			}

			avgError := (windowError/nPts + shapePenalty + ppPeakPenalty/nPts) * recencyWeight * study.Weight * bgRangeWeight
			sumDTW += avgError
			sumWeights += recencyWeight * study.Weight * bgRangeWeight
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
	m.AlignToSensor(latestContextBG)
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
