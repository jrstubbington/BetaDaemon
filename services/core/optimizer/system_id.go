package optimizer

import (
	"math"
	"time"

	"betadaemon/core/model"
	"betadaemon/core/mpc"
	"betadaemon/core/solver"
)

// CaseStudy represents a specific period of metabolic activity
type CaseStudy struct {
	Type          string
	ContextWindow []mpc.TimeStep
	EvalWindow    []mpc.TimeStep
	Weight        float64
	OriginalIdx   int
}

func extractCaseStudies(history []mpc.TimeStep) []CaseStudy {
	var studies []CaseStudy
	n := len(history)

	mealContextSize := 24 // 2 hours
	fastContextSize := 24 // 2 hours
	evalSize := 72        // 6 hours — matches the leaderboard display for consistent optimization.

	if n < mealContextSize+evalSize {
		return studies
	}

	i := 0
	for i <= n-(mealContextSize+evalSize) {
		hasMeal := false
		var mealIdx int
		for j := i; j < i+(mealContextSize+evalSize); j++ {
			if history[j].CarbsG > 0 || history[j].ActiveInsulin > 0 {
				hasMeal = true
				mealIdx = j
				break
			}
		}

		if hasMeal {
			if mealIdx >= mealContextSize && mealIdx+evalSize <= n {
				studies = append(studies, CaseStudy{
					Type:          "Meal",
					ContextWindow: history[mealIdx-mealContextSize : mealIdx],
					EvalWindow:    history[mealIdx : mealIdx+evalSize],
					Weight:        1.0,
					OriginalIdx:   mealIdx,
				})
				i = mealIdx + evalSize
				continue
			} else {
				i = mealIdx + 1
				continue
			}
		} else {
			studies = append(studies, CaseStudy{
				Type:          "Fasting",
				ContextWindow: history[i : i+fastContextSize],
				EvalWindow:    history[i+fastContextSize : i+fastContextSize+evalSize],
				Weight:        0.5,
				OriginalIdx:   i,
			})
			i += (fastContextSize + evalSize)
		}
	}

	return studies
}

// clampToBounds ensures parameters are within their valid ranges.
// Used to correct stale champion params after bounds changes.
func clampToBounds(params []float64) {
	bounds := [][2]float64{
		{0.25, 2.0},  // 0: IS (MIIR handles meal-time Uid reduction — IS only drives fasting corrections)
		{0.80, 2.5},  // 1: GER (floor raised from 0.50 — at 0.50, 50% of carbs still in stomach at t=90min)
		{0.60, 1.5},  // 2: EGP — T1D liver doesn't produce 75% less glucose; 0.25 was crushing Kp1 below Kp2*Gp, flooring EGP
		{0.5, 2.5},   // 3: IAS (scales P2U receptor binding)
		{0.8, 2.0},   // 4: Carb Bio (0.80 floor — no human absorbs <72% of carbs without disease)
		{0.0, 0.2},   // 5: Fasting EGP Decay
		{0.1, 5.0},   // 6: Fat Delay
		{0.1, 5.0},   // 7: Protein Delay
		{0.5, 2.5},   // 8: Auto-Basal Gain (Omnipod 5 caps at 4× — gain=2.5 gives 3.5× at BG=220)
		{0.50, 1.0},  // 9: VG Multiplier (effective VG = 1.88 × p[9]; range [0.94, 1.88])
		{0.001, 0.05}, // 10: Glucagon Sensitivity (Kg1 — static response to BG below threshold)
		{0.0, 0.1},   // 11: Glucagon Rate Response (Kg2 — response to BG drop rate)
		{0.0, 0.1},   // 12: T1D Paradoxical Glucagon (Kg4 — meal-stimulated alpha cell response)
	}
	for i := range params {
		if i < len(bounds) {
			if params[i] < bounds[i][0] {
				params[i] = bounds[i][0]
			}
			if params[i] > bounds[i][1] {
				params[i] = bounds[i][1]
			}
		}
	}
}

// EvaluateSystemId calculates the RMSE of the UVA/Padova model over a historical
// window using the provided scaling parameters: [IS_scalar, GER_scalar, EGP_scalar]
func EvaluateSystemId(weight float64, params []float64, history []mpc.TimeStep) float64 {
	// Boundary Constraint: If parameters deviate more than 40% (i.e. < 0.6 or > 1.4),
	// apply a heavy penalty to ensure physiological feasibility.
	penalty := 0.0
	for i, p := range params {
		lowerBound := 0.90
		upperBound := 1.20

		// Allow wider bounds for Gastric Emptying (p[1]) and Insulin Action Speed (p[3])
		// since digestion and site absorption can vary more significantly.
		if i == 0 {
			// Insulin Sensitivity — peripheral tissue utilization only.
			// Capped at 2.0: MIIR (85% Uid reduction during meals) now decouples
			// meal coverage from fasting corrections, so IS=2.0 gives full
			// correction power without flattening postprandial predictions.
			lowerBound = 0.25
			upperBound = 2.0
		} else if i == 1 {
			// Gastric Emptying — T1D patients lack amylin, but GER=0.50 was too slow:
			// at 0.50, 50% of carbs remained in stomach at t=90min, suppressing Ra to
			// 2.86 mg/kg/min (vs clinical 4-8). Floor of 0.80 gives realistic 15.5min
			// half-life while still allowing slower-than-normal emptying.
			lowerBound = 0.80
			upperBound = 2.5
		} else if i == 3 {
			// Insulin Action Speed — now scales P2U (receptor binding), not Kd/Ka.
			lowerBound = 0.5
			upperBound = 2.5
		} else if i == 2 {
			// EGP (Liver glucose production) — at 0.25x, Kp1=0.675 which is below
			// Kp2*Gp=0.945 at BG=240, flooring EGP to 0.50 during any hyperglycemia.
			// T1D livers don't produce 75% less glucose — they lack portal insulin
			// for effective suppression. Floor at 0.60 gives Kp1=1.62.
			lowerBound = 0.60
			upperBound = 1.5
		} else if i == 4 {
			// Carb Bioavailability — how much glucose actually reaches the blood from food.
			// Diagnostic showed F=0.270 (Carb Bio=0.30) produced Ra=1.33 for a 44g meal.
			// Clinical peak Ra should be 4-8 mg/kg/min. At 0.30, only 27% of carbs absorbed
			// — that's severe celiac disease territory. Floor at 0.80 gives F=0.72 (72%
			// absorption), the low end of normal even for very high-fiber meals.
			lowerBound = 0.8
			upperBound = 2.0
		} else if i == 5 {
			// Fasting EGP Decay is an absolute rate, usually near 0.0
			lowerBound = 0.0
			upperBound = 0.2
		} else if i == 6 || i == 7 {
			// Fat and Protein Delays (Indian food, pizza, etc., can vastly exceed baseline delays)
			lowerBound = 0.1
			upperBound = 5.0
		} else if i == 8 {
			// Auto-Basal Gain — reactive Omnipod 5 virtual pump.
			// Real Omnipod 5 caps microboluses at 4× adaptive basal rate.
			// By allowing a higher gain (up to 5.0), the optimizer can sharply ramp up
			// insulin delivery as soon as BG crosses the lower boost threshold.
			lowerBound = 0.5
			upperBound = 5.0
		} else if i == 9 {
			// VG Multiplier — Volume of Distribution of Glucose.
			// Controls amplitude of glucose swings. Lower = sharper dynamics.
			// Effective VG = 1.88 × p[9]. Range: 0.94 to 1.88 L/kg.
			lowerBound = 0.50
			upperBound = 1.0
		} else if i == 10 {
			// Glucagon Sensitivity (Kg1) — counter-regulatory static response.
			// Controls liver glucose output when BG drops below threshold.
			lowerBound = 0.001
			upperBound = 0.05
		} else if i == 11 {
			// Glucagon Rate Response (Kg2) — counter-regulatory rate response.
			// Controls liver glucose output proportional to BG drop rate.
			lowerBound = 0.0
			upperBound = 0.1
		} else if i == 12 {
			// T1D Paradoxical Glucagon (Kg4) — meal-stimulated alpha cell response.
			// In T1D, dead beta cells can't suppress alpha cells during meals.
			lowerBound = 0.0
			upperBound = 0.1
		} else if i == 13 {
			// Sensor Lag (TauCGM) — physiological delay between plasma and ISF glucose.
			// Default is 15.0 mins. Range 0.2 to 2.0 -> 3.0 mins to 30.0 mins.
			lowerBound = 0.2
			upperBound = 2.0
		}

		if p < lowerBound {
			// Hard clamp: force the parameter to the bound for evaluation
			params[i] = lowerBound
			// Residual penalty: gives optimizer gradient to move back into bounds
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

		// 1. Anchor the model to a true physiological fasting baseline (e.g., 110 mg/dL)
		// Do NOT use contextWindow[0].BGError here, or it will permanently corrupt the liver output (Kp1).
		trueFastingAnchor := 110.0 
		basalRate := contextWindow[0].BasalRateUHr
		initialTimeSinceMeal := contextWindow[0].TimeSinceMeal
		
		m := model.NewUvaPadovaModel(weight, trueFastingAnchor, basalRate, initialTimeSinceMeal)

		// Apply Scaling Parameters (Nelder-Mead testing these)
		m.ApplyTuning(params)
		
		// 2. NOW gently inject the actual starting Dexcom reading to sync the plasma and sensor 
		// without destroying the anchored Kp1 baseline we just built.
		m.InjectBG(contextWindow[0].BGError)

		// 3. Burn-in Phase (charge compartments)
		var recentBGs []float64

		for _, step := range contextWindow {
			m.SetBasalRate(step.BasalRateUHr)
			m.SetTimeSinceMeal(step.TimeSinceMeal)

			// Propagate wall-clock hour for circadian modifiers
			if ts, err := time.Parse(time.RFC3339, step.Timestamp); err == nil {
				wallHour := float64(ts.Hour()) + float64(ts.Minute())/60.0
				m.SetWallClockHour(wallHour)
			}

			if step.CarbsG > 0 {
				m.AddMeal(step.CarbsG, step.SugarsG, step.FatG, step.ProteinG, step.FiberG)
			}
			if step.ActiveInsulin > 0 {
				m.AddInsulin(step.ActiveInsulin)
			}

			// Train the Liver (Kalman Filter), do NOT teleport the blood!
			if step.BGError > 0 {
				recentBGs = append(recentBGs, step.BGError)
				if len(recentBGs) > 6 {
					recentBGs = recentBGs[1:]
				}
				// Let the engine organically learn the velocity
				m.AdaptEGPFromBGs(recentBGs, step.TimeSinceMeal)
			}

			dt := 1.0
			for t := 0.0; t < 5.0; t += dt {
				newState := solver.Integrate(t, m.GetStateVector(), dt, m.Equations)
				m.SetStateVector(newState)
			}
		}

		// Apply state shock override for prediction to match the start of the evaluation window exactly
		latestContextBG := contextWindow[len(contextWindow)-1].BGError
		m.InjectBG(latestContextBG)

		// Reset EGP offset from burn-in to prevent systematic drift in the eval window
		m.EGPOffset = 0.0

		// 2. Evaluation Phase — pure open-loop (no data assimilation)
		// The optimizer MUST find parameters that work for the full 6-hour window.
		// Previous versions nudged the model every 30 min, which masked bad physics
		// and let extreme parameters (IS=1.85, IAS=3.0) survive despite producing
		// trajectories that were 100 mg/dL off in open-loop.

		for _, step := range evalWindow {
			m.SetBasalRate(step.BasalRateUHr)
			m.SetTimeSinceMeal(step.TimeSinceMeal)

			// Propagate wall-clock hour for circadian modifiers
			if ts, err := time.Parse(time.RFC3339, step.Timestamp); err == nil {
				wallHour := float64(ts.Hour()) + float64(ts.Minute())/60.0
				m.SetWallClockHour(wallHour)
			}

			// Apply discrete events for this 5-minute bucket
			if step.CarbsG > 0 {
				m.AddMeal(step.CarbsG, step.SugarsG, step.FatG, step.ProteinG, step.FiberG)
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
			if nextActual > 0 { // Ignore gaps if BG is 0
				pred := m.GetBG()
				preds = append(preds, pred)
				actuals = append(actuals, nextActual)
				validSteps++
			}
		}

		if len(preds) > 0 {
			// Recency Weighting: Weight recent windows exponentially more to capture physiological drift
			denominator := float64(len(history))
			var progress float64
			if denominator > 0 {
				progress = float64(study.OriginalIdx) / denominator
			} else {
				progress = 1.0
			}
			recencyWeight := math.Exp(2.3 * progress) // 1.0 to ~10.0 scale

			// Asymmetric, shape-aware cost function.
			// Two goals: (1) Prioritize accuracy at low BGs, (2) Prevent mean-reversion flatline.
			var windowError float64
			var sumP, sumA, sumPA, sumP2, sumA2 float64
			nPts := float64(len(preds))

			// Postprandial weighting: track time since last meal to boost
			// the importance of postprandial steps in the loss function.
			// Without this, the optimizer sacrifices spike accuracy to minimize
			// error during the ~80% of steps that are relatively flat,
			// producing parameters (high VG, slow GER) that flatten predictions.
			minutesSinceMeal := 999.0 // start high = no recent meal

			for k := 0; k < len(preds); k++ {
				// Update meal tracker from the eval window
				if k < len(evalWindow) && evalWindow[k].CarbsG > 0 {
					minutesSinceMeal = 0.0
				} else {
					minutesSinceMeal += 5.0 // each step = 5 minutes
				}

				// Postprandial weight: 15x at meal time, decaying to 1x over ~120 min
				// tau=40 min gives: t=0 -> 15.0, t=40 -> 4.74, t=80 -> 1.91, t=120 -> 1.28
				// Previous 5x was too weak: with meals covering ~12% of steps,
				// 5x gave meals only ~40% effective influence vs 88% for fasting.
				// At 15x, meals get ~67% influence, forcing the optimizer to fit
				// meal dynamics rather than sacrificing them for fasting accuracy.
				postprandialWeight := 1.0
				if minutesSinceMeal <= 120.0 {
					postprandialWeight = 1.0 + 14.0*math.Exp(-minutesSinceMeal/40.0)
				}

				// Asymmetric weighting: errors at clinically dangerous lows are
				// life-threatening and must be weighted heavily. The model can't
				// simulate Omnipod 5 basal suspension, so we need the optimizer
				// to find parameters that naturally produce deep BG drops.
				bgWeight := 1.0
				if actuals[k] < 70.0 {
					bgWeight = 3.0 // 3x boost for hypo events — highest clinical priority
				} else if actuals[k] < 90.0 {
					bgWeight = 1.5 // Moderate boost for near-hypo range
				}
				windowError += huberLoss(preds[k], actuals[k], 15.0) * bgWeight * postprandialWeight

				// Accumulate for Pearson correlation
				sumP += preds[k]
				sumA += actuals[k]
				sumPA += preds[k] * actuals[k]
				sumP2 += preds[k] * preds[k]
				sumA2 += actuals[k] * actuals[k]
			}

			// Directional (Derivative) Matching Penalty:
			// The optimizer rewards flat predictions because a flat line at the mean
			// minimizes L2/Huber loss. But flat = clinically useless.
			// This penalty checks: "is the model going the SAME DIRECTION as reality?"
			// If actual rose +20 and model fell -10, that's a 30 mg/dL directional error.
			// Weight by the magnitude of the actual change — big swings matter more.
			if len(preds) > 2 {
				var dirPenalty float64
				for k := 1; k < len(preds); k++ {
					actualDelta := actuals[k] - actuals[k-1]
					predDelta := preds[k] - preds[k-1]

					// Only penalize when model goes wrong direction or has wrong magnitude
					if actualDelta*predDelta < 0 {
						// WRONG DIRECTION: model rising when actual falling (or vice versa)
						// Full magnitude of disagreement is penalized
						dirPenalty += math.Abs(actualDelta-predDelta) * math.Abs(actualDelta)
					} else {
						// Right direction but wrong magnitude — mild penalty
						dirPenalty += math.Abs(actualDelta-predDelta) * math.Abs(actualDelta) * 0.25
					}
				}
				// Scale to be ~20% of the base window error — significant but not overwhelming
				dirScale := 0.2
				if nPts > 1 {
					windowError += dirPenalty * dirScale / (nPts - 1)
				}
			}

			// Shape correlation penalty: punish flat predictions that don't track the curve.
			// A flat line at the mean has ~0 correlation with a dynamic signal.
			// This forces the optimizer to find parameters that produce peaks and valleys.
			if nPts > 3 {
				denom := math.Sqrt((nPts*sumP2 - sumP*sumP) * (nPts*sumA2 - sumA*sumA))
				corr := 0.0
				if denom > 1e-9 {
					corr = (nPts*sumPA - sumP*sumA) / denom
				}
				// Penalty scales with window error so it's proportional to the data range.
				// (1 - corr) ranges from 0 (perfect tracking) to 2 (inverse tracking).
				// Multiplier must be high enough that the optimizer prefers chasing peaks
				// over staying flat. At 5.0x the penalty was only ~4% of total loss,
				// making a flat-line prediction optimal. At 50.0x, shape tracking
				// dominates enough to force the model to produce peaks and valleys.
				shapePenalty := math.Max(0, 1.0-corr) * (windowError / nPts) * 50.0
				windowError += shapePenalty * nPts
			}

			// Peak/Valley Amplitude Penalty: correlation is scale-invariant —
			// a model predicting 120→140→130 gets perfect correlation with
			// actual 120→220→130 despite missing the peak by 80 mg/dL.
			// This penalty explicitly forces peak/valley AMPLITUDE to match.
			if nPts > 6 {
				maxPred, minPred := preds[0], preds[0]
				maxActual, minActual := actuals[0], actuals[0]
				for k := 1; k < len(preds); k++ {
					if preds[k] > maxPred { maxPred = preds[k] }
					if preds[k] < minPred { minPred = preds[k] }
					if actuals[k] > maxActual { maxActual = actuals[k] }
					if actuals[k] < minActual { minActual = actuals[k] }
				}
				// Penalize peak undershoot and valley overshoot with squared error
				// so large misses (>50 mg/dL) are heavily punished.
				// At 0.5x, an 80 mg/dL peak miss was only ~3% of total loss. At 10x, ~60%.
				peakError := maxActual - maxPred // positive = model undershot peak
				valleyError := minPred - minActual // positive = model overshot valley
				
				peakPenalty := 0.0
				if peakError > 0 {
					peakPenalty = peakError * peakError * 10.0
				}
				valleyPenalty := 0.0
				if valleyError > 0 {
					valleyPenalty = valleyError * valleyError * 5.0
				}
				windowError += (peakPenalty + valleyPenalty)
			}

			// Postprandial Peak Penalty: the global peak may occur during fasting.
			// This penalty targets the max BG within 90 min of each meal specifically.
			if nPts > 6 {
				ppMinutesSinceMeal := 999.0
				ppMaxPred := 0.0
				ppMaxActual := 0.0
				ppPeakCount := 0
				var ppPeakPenalty float64
				for k := 0; k < len(preds); k++ {
					if k < len(evalWindow) && evalWindow[k].CarbsG > 0 {
						if ppPeakCount > 0 && ppMaxActual > 0 {
							ppErr := ppMaxActual - ppMaxPred
							if ppErr > 0 {
								ppPeakPenalty += ppErr * ppErr * 15.0
							}
						}
						ppMinutesSinceMeal = 0.0
						ppMaxPred = preds[k]
						ppMaxActual = actuals[k]
						ppPeakCount++
					} else {
						ppMinutesSinceMeal += 5.0
					}
					if ppMinutesSinceMeal <= 90.0 {
						if preds[k] > ppMaxPred { ppMaxPred = preds[k] }
						if actuals[k] > ppMaxActual { ppMaxActual = actuals[k] }
					}
				}
				if ppPeakCount > 0 && ppMaxActual > 0 {
					ppErr := ppMaxActual - ppMaxPred
					if ppErr > 0 {
						ppPeakPenalty += ppErr * ppErr * 15.0
					}
				}
				windowError += ppPeakPenalty
			}

			// Clarke Zone A Clinical Penalty:
			// RMSE can be low with a consistent bias (e.g. always 25% below actual),
			// but this puts predictions outside the ±20% clinical corridor.
			// The base Padova model beats SP on Zone A because it doesn't have this
			// systematic offset. This penalty directly incentivizes the optimizer to
			// keep predictions within the Clarke Zone A band.
			if nPts > 3 {
				zoneAMisses := 0.0
				for k := 0; k < len(preds); k++ {
					// Clarke Zone A: both < 70, or within 20% when actual >= 70
					inZoneA := false
					if actuals[k] < 70 && preds[k] < 70 {
						inZoneA = true
					} else if actuals[k] >= 70 && math.Abs(preds[k]-actuals[k]) <= 0.20*actuals[k] {
						inZoneA = true
					}
					if !inZoneA {
						// Proportional penalty: how far outside the ±20% band
						var margin float64
						if actuals[k] >= 70 {
							margin = math.Abs(preds[k]-actuals[k]) - 0.20*actuals[k]
						} else {
							margin = math.Max(preds[k]-70, 0)
						}
						zoneAMisses += 1.0 + margin*0.1 // base miss + proportional overshoot
					}
				}
				// Scale so that 50% Zone A miss rate adds ~30% to base window error
				clarkePenalty := (zoneAMisses / nPts) * (windowError / nPts) * 15.0
				windowError += clarkePenalty * nPts
			}

			avgWindowError := windowError / nPts

			sumDTW += avgWindowError * recencyWeight * study.Weight
			sumWeights += recencyWeight * study.Weight
			numWindows++
		}
	}

	if numWindows == 0 {
		return math.MaxFloat64
	}

	mae := sumDTW / sumWeights

	blendedScore := mae

	// Parameter-Specific L2 Regularization (Ridge Regression)
	l2Penalty := 0.0
	
	// We drop the global lambda from 1.0 down to a much smaller baseline
	baseLambda := 0.05 
	
	for i, p := range params {
		// L2 targets reflect the EXPECTED center of the parameter space after
		// our physics changes (Vmx reduction, Kp3 decoupling). Previously all
		// targets were 1.0, which actively fought the optimizer when it needed
		// IS>1.0 or EGP<1.0 to compensate for the changed baseline.
		target := 1.0
		switch i {
		case 0: // IS — with Vmx=0.047 (restored to published), optimizer should settle near 1.0
			target = 1.0
		case 2: // EGP — with Kp3 decoupled, liver runs hotter; optimizer may need EGP<1
			target = 0.85
		case 5: // Fasting EGP Decay — naturally near 0
			target = 0.0
		case 8: // Auto-Basal — Omnipod 5 typically delivers ~1.5x programmed basal
			target = 1.5
		case 9: // VG Multiplier — regularize toward 0.90 (VG=1.69, conservative reduction)
			target = 0.90
		case 10: // Glucagon Sensitivity (Kg1) — default 0.01
			target = 0.01
		case 11: // Glucagon Rate Response (Kg2) — default 0.02
			target = 0.02
		}

		// Apply specific slack based on biological volatility
		localLambda := baseLambda
		switch i {
		case 0: // IS (Insulin Sensitivity) - Moderately stable, but fluctuates with stress
			localLambda = baseLambda * 0.5 
		case 1: // GER (Gastric Emptying) - Highly volatile based on meal composition. Loosen the band.
			localLambda = baseLambda * 0.1 
		case 2: // EGP (Liver) - More stable but not as rigid since Kp3 is decoupled now
			localLambda = baseLambda * 1.0 
		case 3: // IA (Insulin Action) - Pharmacokinetics are stable. Keep the band tight.
			localLambda = baseLambda * 2.0 
		case 4: // Carb Bioavailability - Moderately volatile based on fiber.
			localLambda = baseLambda * 0.5 
		case 6, 7: // Fat / Protein delays - Extremely volatile depending on meal type.
			localLambda = baseLambda * 0.05
		case 8: // Auto-Basal — Moderate regularization, let optimizer discover the actual ratio
			localLambda = baseLambda * 0.5
		case 9: // VG — Moderate regularization, let data determine glucose volume
			localLambda = baseLambda * 1.0
		case 10, 11: // Glucagon — novel extension, moderate regularization
			localLambda = baseLambda * 1.0
		}

		l2Penalty += localLambda * (p - target) * (p - target)
	}

	return blendedScore + penalty + l2Penalty
}
