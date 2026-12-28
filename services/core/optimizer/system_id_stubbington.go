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
				m.AdvanceForcingClocks(dt)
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
				m.AdvanceForcingClocks(dt)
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
				m.AdvanceForcingClocks(dt)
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
				m.AdvanceForcingClocks(dt)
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


			// 1. Calculate DTW (computes a normalized error per point with heavy velocity/shape weighting)
			dtwLoss := computeDTW(preds, actuals, len(preds))

			// 2. Implement Peak & Valley Amplitude Matching
			var pMax, pMin, aMax, aMin float64
			pMax = -math.MaxFloat64
			pMin = math.MaxFloat64
			aMax = -math.MaxFloat64
			aMin = math.MaxFloat64

			for k := 0; k < len(preds); k++ {
				if preds[k] > pMax {
					pMax = preds[k]
				}
				if preds[k] < pMin {
					pMin = preds[k]
				}
				if actuals[k] > aMax {
					aMax = actuals[k]
				}
				if actuals[k] < aMin {
					aMin = actuals[k]
				}
			}

			// The user explicitly wants the optimizer to be punished/rewarded for getting 
			// close to the true dips and peaks, regardless of exactly when they happen (phase shift).
			// If it flatlines, it will fail to reach both the peak and the valley.
			peakError := math.Abs(pMax - aMax)
			valleyError := math.Abs(pMin - aMin)
			
			amplitudePenalty := (peakError + valleyError) * 200.0

			// 3. Dynamic weighting for this case study window
			minutesSinceMeal := 999.0
			postprandialWeight := 1.0
			bgWeight := 1.0
			
			for k := 0; k < len(preds); k++ {
				if k < len(evalWindow) && evalWindow[k].CarbsG > 0 {
					minutesSinceMeal = 0.0
				} else {
					minutesSinceMeal += 5.0
				}
				
				// Keep the maximum weight applied during this window
				currentPPWeight := 1.0
				if minutesSinceMeal <= 300.0 {
					currentPPWeight = 1.0 + 4.0*math.Exp(-minutesSinceMeal/80.0)
				}
				if currentPPWeight > postprandialWeight {
					postprandialWeight = currentPPWeight
				}
				
				if actuals[k] < 70.0 && 3.0 > bgWeight {
					bgWeight = 3.0
				} else if actuals[k] < 90.0 && 1.5 > bgWeight {
					bgWeight = 1.5
				}
			}

			// Combine DTW (weighted) and Amplitude Penalty
			avgError := (dtwLoss*postprandialWeight*bgWeight + amplitudePenalty) * recencyWeight * study.Weight * bgRangeWeight

			sumDTW += avgError
			sumWeights += recencyWeight * study.Weight * bgRangeWeight
			numWindows++
		}
	}

	if numWindows == 0 {
		return math.MaxFloat64
	}

	// Tikhonov Regularization (L2 penalty)
	// Anchors parameters to physiological reality unless deviation provides massive tracking improvements.
	regPenalty := 0.0
	for i, p := range params {
		nominal := 1.0
		switch i {
		case 0: // IS
			nominal = 0.5
		case 2: // EGP
			nominal = 0.85
		case 5: // Fasting EGP Decay
			nominal = 0.0
		case 8: // Auto-Basal
			nominal = 1.5
		case 9: // VG Multiplier
			nominal = 0.90
		case 10: // Glucagon Sensitivity (Kg1)
			nominal = 0.01
		case 11: // Glucagon Rate Response (Kg2)
			nominal = 0.02
		case 14: // SympGain
			nominal = 0.15
		}

		// Penalize the squared distance from the nominal value
		deviation := p - nominal

		// Weight the penalty: 50.0 means moving from 1.0 to 3.0 adds 200 points of loss,
		// completely destroying any minor math advantage from overfitting.
		regPenalty += (deviation * deviation) * 50.0
	}

	return sumDTW/sumWeights + penalty + regPenalty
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
			m.AdvanceForcingClocks(dt)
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
			m.AdvanceForcingClocks(dt)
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
				m.AdvanceForcingClocks(dt)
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
