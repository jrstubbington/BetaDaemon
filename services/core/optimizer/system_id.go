package optimizer

import (
	"math"
	"time"

	"betadaemon/core/model"
	"betadaemon/core/mpc"
	"betadaemon/core/solver"
)

// MedicationDose mirrors the main package's MedicationDose struct.
// Defined here to avoid a circular dependency (optimizer ← main).
type MedicationDose struct {
	ID         int
	Timestamp  string
	Medication string
	DoseMg     float64
	Notes      string
}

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

// getParameterBounds returns the valid [lower, upper] ranges for all tunable parameters.
// Used by clampToBounds, CMA-ES bound handling, and the penalty function.
func getParameterBounds() [][2]float64 {
	return [][2]float64{
		{0.25, 10.0},  // 0: IS — restored from 100.0; P2U=0.0500 fixes insulin timing, IS no longer needs to compensate
		{1.00, 10},    // 1: GER — restored from 10.0; was compensating for late insulin action
		{0.60, 1.5},   // 2: EGP — T1D liver doesn't produce 75% less glucose; 0.25 was crushing Kp1 below Kp2*Gp, flooring EGP
		{0.3, 50.0},   // 3: IAS — tightened from 3.0; base P2U is now 3.3× higher so IA doesn't need to amplify as much
		{0.1, 2.0},    // 4: Carb Bio — restored from 0.1; 0.33 was compensating for overpowered IS
		{0.0, 0.2},    // 5: Fasting EGP Decay
		{0.1, 5.0},    // 6: Fat Delay
		{0.1, 5.0},    // 7: Protein Delay
		{0.5, 2.5},    // 8: Auto-Basal Gain (Omnipod 5 caps at 4× — gain=2.5 gives 3.5× at BG=220)
		{0.50, 5.0},   // 9: VG Multiplier (effective VG = 1.88 × p[9]; range [0.94, 1.50]) — capped at 0.80 to force sharper dynamics; at 1.0 the optimizer over-dampens postprandial swings
		{0.001, 0.05}, // 10: Glucagon Sensitivity (Kg1 — static response to BG below threshold)
		{0.0, 0.1},    // 11: Glucagon Rate Response (Kg2 — response to BG drop rate)
		{0.0, 0.1},    // 12: T1D Paradoxical Glucagon (Kg4 — meal-stimulated alpha cell response)
		{0.2, 2.0},    // 13: Sensor Lag (TauCGM)
		{0.05, 0.35},  // 14: SympGain (sympathetic drive EGP boost from stimulants; default 0.15)
		{0.30, 10.0},  // 15: Km0 Multiplier (Michaelis-Menten half-saturation for glucose utilization)
		//     Published Km0=225.59 is from OGTT in healthy subjects (BG>300).
		//     At physiological BG (80-180), Uid operates at only 16-37% efficiency.
		//     Range [0.30, 1.0] → effective Km0 [68, 226]. Lower = more responsive
		//     utilization at normal BG, allowing IS to come down from 9.8×.
	}
}

// clampToBounds ensures parameters are within their valid ranges.
// Used to correct stale champion params after bounds changes.
func clampToBounds(params []float64) {
	bounds := getParameterBounds()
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

// EvaluateSystemId calculates the composite loss of the UVA/Padova model over a historical
// window using the provided scaling parameters.
// medicationDoses: Adderall/stimulant doses to inject during simulation (critical for proper IS/IA fitting).
func EvaluateSystemId(weight float64, params []float64, history []mpc.TimeStep, medicationDoses []MedicationDose) float64 {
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
			// Tightened to 1.5: with medication injection properly modeling Adderall EGP,
			// the optimizer no longer needs IS=2.0 to compensate for unmodeled glucose.
			lowerBound = 0.25
			upperBound = 10.0
		} else if i == 1 {
			// Gastric Emptying — T1D patients lack amylin, but GER=0.50 was too slow:
			// at 0.50, 50% of carbs remained in stomach at t=90min, suppressing Ra to
			// 2.86 mg/kg/min (vs clinical 4-8). Floor of 0.80 gives realistic 15.5min
			// half-life while still allowing slower-than-normal emptying.
			lowerBound = 1.00
			upperBound = 10
		} else if i == 3 {
			// Insulin Action Speed — now scales P2U (receptor binding), not Kd/Ka.
			// Tightened from 2.5: extreme IA was compensating for missing medication model.
			lowerBound = 0.3
			upperBound = 50.0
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
			lowerBound = 0.1
			upperBound = 2.0
		} else if i == 5 {
			// Fasting EGP Decay is an absolute rate, usually near 0.0
			lowerBound = 0.0
			upperBound = 0.2
		} else if i == 15 {
			// Km0 Multiplier — Michaelis-Menten half-saturation constant.
			// Published Km0=225.59 puts glucose utilization in the linear regime
			// at normal BG, throttling disposal to 16-37% efficiency.
			// Lowering Km0 makes Uid more responsive at physiological BG.
			lowerBound = 0.30
			upperBound = 10.0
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
			upperBound = 5.00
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
		} else if i == 14 {
			// SympGain — fractional EGP boost from sympathetic drive (stimulant medications).
			// User-calibrated: Adderall effect is ~1-1.5U, so 0.10-0.20 range.
			lowerBound = 0.05
			upperBound = 0.35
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
		medDoseIdx := 0

		for _, step := range contextWindow {
			m.SetBasalRate(step.BasalRateUHr)
			m.SetTimeSinceMeal(step.TimeSinceMeal)

			// Propagate wall-clock hour for circadian modifiers
			var stepTime time.Time
			if ts, err := time.Parse(time.RFC3339, step.Timestamp); err == nil {
				stepTime = ts
				wallHour := float64(ts.Hour()) + float64(ts.Minute())/60.0
				m.SetWallClockHour(wallHour)
			}

			// Inject medication doses that fall within this 5-minute timestep
			// Critical: without this, the optimizer compensates for Adderall-driven EGP
			// by pushing IS/IA to extreme values.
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

			// Propagate exercise intensity from step count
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

		// Apply state shock override with rate awareness for smooth transition.
		// Compute BG rate from last 3 context readings so the prediction inherits
		// the slope rather than starting flat.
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
			var stepTime time.Time
			if ts, err := time.Parse(time.RFC3339, step.Timestamp); err == nil {
				stepTime = ts
				wallHour := float64(ts.Hour()) + float64(ts.Minute())/60.0
				m.SetWallClockHour(wallHour)
			}

			// Inject medication doses during eval window (open-loop, but still need drug PK)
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

			// Propagate exercise intensity from step count
			activityLevel := step.StepRate / 120.0
			if activityLevel > 1.0 {
				activityLevel = 1.0
			}
			m.SetActivityLevel(activityLevel)

			// Apply discrete events for this 5-minute bucket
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

			// Simplified cost function (4 terms):
			// 1. Huber loss (point accuracy with postprandial + hypo weighting)
			// 2. Pearson correlation (global shape tracking)
			// 3. Global peak/valley amplitude
			// 4. Postprandial peak amplitude
			// Clarke Zone A and directional derivative matching were removed:
			// - Clarke is redundant with Huber (both penalize large deviations)
			// - Derivative matching is noisy (5-min CGM deltas have ±5-10 mg/dL noise)
			//   and was at 0.2x scale, making it nearly irrelevant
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

			// Shape correlation penalty (Pearson r): punish flat predictions.
			// A flat line at the mean has ~0 correlation with a dynamic signal.
			// This is the sole shape metric — directional derivative matching was
			// removed because 5-min CGM deltas are too noisy to be reliable.
			//
			// Units: normalized to mg/dL² via avgHuber reference.
			// (1-corr) ranges 0 (perfect) to 2 (inverse). At avgHuber=50 mg/dL²
			// and corr=0, penalty ≈ 50 * 50 = 2500 per point — comparable to
			// a 50 mg/dL Huber error, so the optimizer treats shape tracking
			// as equally important to point accuracy.
			if nPts > 3 {
				denom := math.Sqrt((nPts*sumP2 - sumP*sumP) * (nPts*sumA2 - sumA*sumA))
				corr := 0.0
				if denom > 1e-9 {
					corr = (nPts*sumPA - sumP*sumA) / denom
				}
				avgHuber := windowError / nPts // mg/dL² per point
				shapePenalty := math.Max(0, 1.0-corr) * avgHuber * 50.0
				windowError += shapePenalty * nPts
			}

			// Peak/Valley Amplitude Penalty: correlation is scale-invariant —
			// a model predicting 120→140→130 gets perfect correlation with
			// actual 120→220→130 despite missing the peak by 80 mg/dL.
			// This penalty explicitly forces peak/valley AMPLITUDE to match.
			//
			// Units: Huber-equivalent mg/dL². An 80 mg/dL peak miss produces
			// huberLoss(80,0,15) = 15*(80-7.5) = 1087.5, so at 1x scale
			// a peak miss costs the same as ~72 Huber-loss points.
			if nPts > 6 {
				maxPred, minPred := preds[0], preds[0]
				maxActual, minActual := actuals[0], actuals[0]
				for k := 1; k < len(preds); k++ {
					if preds[k] > maxPred {
						maxPred = preds[k]
					}
					if preds[k] < minPred {
						minPred = preds[k]
					}
					if actuals[k] > maxActual {
						maxActual = actuals[k]
					}
					if actuals[k] < minActual {
						minActual = actuals[k]
					}
				}
				// Use Huber loss for peak/valley errors — same unit as the base loss.
				// Scale by nPts so the penalty is amortized across the window.
				peakError := maxActual - maxPred   // positive = model undershot peak
				valleyError := minPred - minActual // positive = model overshot valley

				peakPenalty := 0.0
				if peakError > 0 {
					peakPenalty = huberLoss(maxPred, maxActual, 15.0) * nPts
				}
				valleyPenalty := 0.0
				if valleyError > 0 {
					valleyPenalty = huberLoss(minPred, minActual, 15.0) * nPts * 0.5
				}
				windowError += (peakPenalty + valleyPenalty)
			}

			// Postprandial Peak Penalty: the global peak may occur during fasting.
			// This penalty targets the max BG within 90 min of each meal specifically.
			// Units: Huber mg/dL² — consistent with base loss and peak/valley penalty.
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
								ppPeakPenalty += huberLoss(ppMaxPred, ppMaxActual, 15.0) * nPts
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
				windowError += ppPeakPenalty
			}

			// Clarke Zone A penalty removed: redundant with Huber loss.
			// Huber already penalizes large absolute deviations, which implicitly
			// captures the ±20% clinical corridor.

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
		case 14: // SympGain — let optimizer find personal Adderall sensitivity
			target = 0.15
			localLambda = baseLambda * 0.5
		case 15: // Km0 Multiplier — regularize toward 0.60 (Km0≈135, middle of T1D range)
			target = 0.60
			localLambda = baseLambda * 0.3 // Light regularization — let data decide
		}

		l2Penalty += localLambda * (p - target) * (p - target)
	}

	return blendedScore + penalty + l2Penalty
}
