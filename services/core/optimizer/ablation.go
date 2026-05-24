package optimizer

import (
	"fmt"
	"log"
	"math"
	"time"

	"betadaemon/core/model"
	"betadaemon/core/mpc"
	"betadaemon/core/solver"
)

// AblationStudyResult captures the outcome of a single ablation configuration.
type AblationStudyResult struct {
	ConfigName    string             `json:"configName"`
	Description   string             `json:"description"`
	ExtRef        string             `json:"extRef"`
	RMSE          float64            `json:"rmse"`
	DeltaRMSE     float64            `json:"deltaRmse"`    // RMSE - productionRMSE (positive = worse)
	DeltaPct      float64            `json:"deltaPct"`      // (RMSE - productionRMSE) / productionRMSE * 100
	LearnedParams []float64          `json:"learnedParams"`
	Divergence    map[string]float64 `json:"divergence"`    // param_name → % change from production
	Predictions   []float64          `json:"predictions"`   // predicted BG trajectory for overlay
	Actuals       []float64          `json:"actuals"`       // actual CGM values for overlay
	// CG-EGA clinical accuracy (Kovatchev 2004)
	CGEGAOverall float64 `json:"cgegaOverall"` // overall % clinically accurate
	CGEGABenign  float64 `json:"cgegaBenign"`  // % clinically acceptable (accurate + benign)
	CGEGAHypo    float64 `json:"cgegaHypo"`    // hypo region accuracy %
	CGEGAEu      float64 `json:"cgegaEu"`      // euglycemia region accuracy %
	CGEGAHyper   float64 `json:"cgegaHyper"`   // hyperglycemia region accuracy %
}

// TrajectoryResult holds both predicted and actual BG values from a case study evaluation.
type TrajectoryResult struct {
	Predictions []float64
	Actuals     []float64
}

// CGEGAFunc is a callback to compute CG-EGA scores from predictions and actuals.
// This bridges package boundaries since CGEGA() lives in package main.
type CGEGAFunc func(predictions, actuals []float64, dtMinutes float64) (overall, benign, hypo, eu, hyper float64)

// AblationStudyProgress reports the current state of a running ablation study.
type AblationStudyProgress struct {
	Running       bool                  `json:"running"`
	TotalConfigs  int                   `json:"totalConfigs"`
	CompletedNum  int                   `json:"completedNum"`
	CurrentConfig string                `json:"currentConfig"`
	Results       []AblationStudyResult `json:"results"`
}

// Package-level progress state for the ablation study.
var ablationProgress = AblationStudyProgress{}

// GetAblationProgress returns the current progress of the ablation study.
func GetAblationProgress() AblationStudyProgress {
	return ablationProgress
}

// parameterNames maps parameter indices to human-readable names for divergence analysis.
var parameterNames = []string{
	"IS (Insulin Sensitivity)",
	"GER (Gastric Emptying Rate)",
	"EGP (Endogenous Glucose Production)",
	"IA (Insulin Action Speed)",
	"Bio (Carb Bioavailability)",
	"Decay (Fasting EGP Decay)",
	"Fat (Fat Delay Multiplier)",
	"Protein (Protein Delay Multiplier)",
	"AutoBasal (Reactive Basal Gain)",
	"VG (Volume of Distribution)",
	"Kg1 (Glucagon Sensitivity)",
	"Kg2 (Glucagon Rate Response)",
	"Kg4 (Meal Glucagon)",
	"TauCGM (Sensor Lag)",
	"SympGain (Sympathetic Drive)",
	"Km0 (Michaelis-Menten)",
}

// SaveResultFunc is a callback to persist a single ablation result immediately.
// This enables checkpointing — if the study is interrupted, completed configs
// are already in the database and will be skipped on resume.
type SaveResultFunc func(result AblationStudyResult) error


// RunAblationStudy executes the leave-one-out ablation pipeline.
// It re-optimizes parameters for each configuration and computes divergence.
// completedConfigs: config names that already have results (will be skipped).
// saveFunc: callback to persist each result immediately (nil = don't persist).
// cgegaFunc: callback to compute CG-EGA scores (nil = skip CG-EGA).
// This runs synchronously (call from a goroutine for async).
func RunAblationStudy(
	weight float64,
	fullHistory []mpc.TimeStep,
	productionParams []float64,
	medicationDoses []MedicationDose,
	completedConfigs map[string]bool,
	saveFunc SaveResultFunc,
	cgegaFunc CGEGAFunc,
) []AblationStudyResult {
	configs := model.LeaveOneOutConfigs()

	// Add baseline (all features off) as the first config
	allConfigs := make([]model.AblationConfig, 0, len(configs)+2)
	allConfigs = append(allConfigs, model.AblationConfig{
		Name:        "All Features (Production)",
		Description: "Full Stubbington-Padova model — production baseline",
		ExtRef:      "—",
		Flags:       model.AllFeaturesEnabled(),
	})
	allConfigs = append(allConfigs, configs...)
	allConfigs = append(allConfigs, model.AblationConfig{
		Name:        "Baseline Dalla Man",
		Description: "All extensions disabled — original Dalla Man 2014",
		ExtRef:      "Control",
		Flags:       model.BaselineDallaMan(),
	})

	if completedConfigs == nil {
		completedConfigs = make(map[string]bool)
	}

	// Count how many are already done
	alreadyDone := 0
	for _, c := range allConfigs {
		if completedConfigs[c.Name] {
			alreadyDone++
		}
	}

	// Initialize progress tracking
	ablationProgress = AblationStudyProgress{
		Running:      true,
		TotalConfigs: len(allConfigs),
		CompletedNum: alreadyDone,
		Results:      make([]AblationStudyResult, 0, len(allConfigs)),
	}

	if alreadyDone > 0 {
		log.Printf("[Ablation] Resuming study: %d/%d configs already completed, %d remaining",
			alreadyDone, len(allConfigs), len(allConfigs)-alreadyDone)
	} else {
		log.Printf("[Ablation] Starting leave-one-out ablation study with %d configurations", len(allConfigs))
	}

	// Compute production RMSE as baseline
	productionRMSE := EvaluateSystemIdWithFlags(weight, productionParams, fullHistory, medicationDoses, model.AllFeaturesEnabled())
	log.Printf("[Ablation] Production baseline RMSE: %.2f", productionRMSE)

	var results []AblationStudyResult

	for i, config := range allConfigs {
		// Skip already-completed configs (resumability)
		if completedConfigs[config.Name] {
			log.Printf("[Ablation] [%d/%d] SKIP (already completed): %s", i+1, len(allConfigs), config.Name)
			continue
		}

		ablationProgress.CurrentConfig = config.Name
		log.Printf("[Ablation] [%d/%d] Running: %s", i+1, len(allConfigs), config.Name)

		startTime := time.Now()

		// Optimize parameters for this ablation configuration
		f := func(p []float64) float64 {
			return EvaluateSystemIdWithFlags(weight, p, fullHistory, medicationDoses, config.Flags)
		}

		opts := DefaultNelderMeadOptions()
		opts.MaxIter = 2000 // Deep exploration — each ablated config needs room to find its own optimum
		opts.Step = 1.0     // WIDE initial simplex (was 0.2). With a disabled feature, the loss landscape
		                    // shifts significantly — the optimizer needs a large enough simplex to detect
		                    // the gradient and move away from the champion's local minimum.
		opts.TolX = 1e-2    // Looser spatial convergence (was 1e-4). Prevents premature collapse when
		                    // the simplex is near-flat around the champion point.
		opts.TolF = 1e-2    // Looser functional convergence (was 1e-4). The loss differences between
		                    // ablated configs are small (~0.1-1.0 RMSE), so 1e-4 was treating real
		                    // gradients as noise.

		// Start from production champion as initial point
		startParams := make([]float64, len(productionParams))
		copy(startParams, productionParams)
		clampToBounds(startParams)

		learnedParams, bestLoss, nmIters := Optimize(f, startParams, opts)

		// Compute open-loop RMSE (not the penalized loss)
		ablationRMSE := EvaluateSystemIdWithFlags(weight, learnedParams, fullHistory, medicationDoses, config.Flags)

		// Compute parameter divergence from production
		divergence := computeDivergence(productionParams, learnedParams)

		// Generate prediction trajectory + actual CGM for the first case study (for UI overlay)
		traj := generateTrajectoryWithActuals(weight, learnedParams, fullHistory, medicationDoses, config.Flags)

		result := AblationStudyResult{
			ConfigName:    config.Name,
			Description:   config.Description,
			ExtRef:        config.ExtRef,
			RMSE:          ablationRMSE,
			DeltaRMSE:     ablationRMSE - productionRMSE,
			DeltaPct:      0,
			LearnedParams: learnedParams,
			Divergence:    divergence,
			Predictions:   traj.Predictions,
			Actuals:       traj.Actuals,
		}
		if productionRMSE > 0 {
			result.DeltaPct = (ablationRMSE - productionRMSE) / productionRMSE * 100.0
		}

		// Compute CG-EGA clinical accuracy using RE-TUNED learnedParams.
		// Each config gets its own optimized params (with one feature disabled),
		// then we evaluate clinical accuracy with those params across ALL case studies.
		if cgegaFunc != nil {
			allPreds, allActuals := collectAllPredictions(weight, learnedParams, fullHistory, medicationDoses, config.Flags)
			if len(allPreds) > 1 && len(allPreds) == len(allActuals) {
				result.CGEGAOverall, result.CGEGABenign, result.CGEGAHypo, result.CGEGAEu, result.CGEGAHyper = cgegaFunc(allPreds, allActuals, 5.0)
			}
		}

		results = append(results, result)
		ablationProgress.Results = append(ablationProgress.Results, result)
		ablationProgress.CompletedNum++

		// Checkpoint: persist immediately so interruption doesn't lose this result
		if saveFunc != nil {
			if err := saveFunc(result); err != nil {
				log.Printf("[Ablation] WARNING: Failed to checkpoint '%s': %v", config.Name, err)
			}
		}

		elapsed := time.Since(startTime)
		log.Printf("[Ablation] [%d/%d] %s: RMSE=%.2f (Δ=%.2f, %.1f%%) CG-EGA=%.1f%% Loss=%.2f NM=%d/%d [%s]",
			i+1, len(allConfigs), config.Name, ablationRMSE, result.DeltaRMSE, result.DeltaPct, result.CGEGAOverall, bestLoss, nmIters, opts.MaxIter, elapsed.Round(time.Second))
	}

	ablationProgress.Running = false
	ablationProgress.CompletedNum = len(allConfigs)
	ablationProgress.CurrentConfig = "Complete"

	log.Printf("[Ablation] Study complete. %d configurations evaluated (%d new, %d resumed).",
		len(allConfigs), len(results), alreadyDone)
	return results
}

// EvaluateSystemIdWithFlags evaluates the system ID loss with specific feature flags.
// This is a thin wrapper around EvaluateSystemId that injects feature flags into the model.
func EvaluateSystemIdWithFlags(weight float64, params []float64, history []mpc.TimeStep, medicationDoses []MedicationDose, flags model.FeatureFlags) float64 {
	// Boundary constraints (same as production)
	penalty := 0.0
	paramsCopy := make([]float64, len(params))
	copy(paramsCopy, params)
	for i, p := range paramsCopy {
		lb, ub := getParamBounds(i)
		if p < lb {
			paramsCopy[i] = lb
			penalty += (lb - p) * (lb - p) * 1e6
		} else if p > ub {
			paramsCopy[i] = ub
			penalty += (p - ub) * (p - ub) * 1e6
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

		trueFastingAnchor := 110.0
		basalRate := contextWindow[0].BasalRateUHr
		initialTimeSinceMeal := contextWindow[0].TimeSinceMeal

		m := model.NewUvaPadovaModel(weight, trueFastingAnchor, basalRate, initialTimeSinceMeal)
		m.Features = flags // <-- INJECT ABLATION FLAGS
		m.ApplyTuning(paramsCopy)
		m.InjectBG(contextWindow[0].BGError)

		// Burn-in Phase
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

		// State shock override with rate awareness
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

		// Evaluation Phase — pure open-loop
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

			predBG := m.GetBG()
			if step.BGError > 0 {
				preds = append(preds, predBG)
				actuals = append(actuals, step.BGError)
				validSteps++
			}
		}

		if validSteps > 0 {
			windowDTW := computeRMSE(preds, actuals)
			sumDTW += windowDTW * study.Weight
			sumWeights += study.Weight
			numWindows++
		}
	}

	if numWindows == 0 || sumWeights == 0 {
		return math.MaxFloat64
	}

	return sumDTW/sumWeights + penalty
}

// getParamBounds returns the lower and upper bounds for a parameter by index.
func getParamBounds(i int) (float64, float64) {
	switch i {
	case 0: return 0.25, 10.0    // IS
	case 1: return 1.00, 10.0    // GER
	case 2: return 0.60, 10.0    // EGP
	case 3: return 0.3, 50.0     // IA
	case 4: return 0.1, 2.0      // Bio
	case 5: return 0.0, 0.2      // Decay
	case 6: return 0.1, 5.0      // Fat
	case 7: return 0.1, 5.0      // Protein
	case 8: return 0.5, 5.0      // AutoBasal
	case 9: return 0.50, 1.50    // VG
	case 10: return 0.001, 0.50  // Kg1
	case 11: return 0.0, 1.0     // Kg2
	case 12: return 0.0, 1.0     // Kg4
	case 13: return 0.2, 2.0     // TauCGM
	case 14: return 0.01, 1.0    // SympGain
	case 15: return 0.30, 10.0   // Km0
	default: return 0.90, 1.20
	}
}

// computeDivergence calculates the % change for each parameter between production and ablation.
func computeDivergence(production, ablation []float64) map[string]float64 {
	divergence := make(map[string]float64)
	n := len(production)
	if len(ablation) < n {
		n = len(ablation)
	}
	for i := 0; i < n; i++ {
		name := fmt.Sprintf("p[%d]", i)
		if i < len(parameterNames) {
			name = parameterNames[i]
		}
		if production[i] != 0 {
			pctChange := (ablation[i] - production[i]) / math.Abs(production[i]) * 100.0
			divergence[name] = math.Round(pctChange*100) / 100 // 2 decimal places
		}
	}
	return divergence
}

// computeRMSE computes the root mean squared error between predicted and actual values.
func computeRMSE(preds, actuals []float64) float64 {
	if len(preds) == 0 {
		return 0
	}
	sumSq := 0.0
	for i := range preds {
		diff := preds[i] - actuals[i]
		sumSq += diff * diff
	}
	return math.Sqrt(sumSq / float64(len(preds)))
}

// collectAllPredictions runs the model across ALL case studies and returns
// concatenated predicted and actual BG values. This provides a comprehensive
// sample for CG-EGA scoring (not just one overlay window).
func collectAllPredictions(weight float64, params []float64, history []mpc.TimeStep, medicationDoses []MedicationDose, flags model.FeatureFlags) ([]float64, []float64) {
	paramsCopy := make([]float64, len(params))
	copy(paramsCopy, params)
	clampToBounds(paramsCopy)

	studies := extractCaseStudies(history)
	if len(studies) == 0 {
		return nil, nil
	}

	var allPreds, allActuals []float64

	for _, study := range studies {
		contextWindow := study.ContextWindow
		evalWindow := study.EvalWindow

		trueFastingAnchor := 110.0
		basalRate := contextWindow[0].BasalRateUHr
		initialTimeSinceMeal := contextWindow[0].TimeSinceMeal

		m := model.NewUvaPadovaModel(weight, trueFastingAnchor, basalRate, initialTimeSinceMeal)
		m.Features = flags
		m.ApplyTuning(paramsCopy)
		m.InjectBG(contextWindow[0].BGError)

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

		// State shock override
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

		// Evaluation phase — collect predictions + actuals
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

			if step.BGError > 0 {
				allPreds = append(allPreds, m.GetBG())
				allActuals = append(allActuals, step.BGError)
			}
		}
	}

	return allPreds, allActuals
}

// generateTrajectoryWithActuals runs the model once to produce a prediction
// overlay for the UI. Returns both predicted and actual BG values at each evaluation step.
func generateTrajectoryWithActuals(weight float64, params []float64, history []mpc.TimeStep, medicationDoses []MedicationDose, flags model.FeatureFlags) TrajectoryResult {
	studies := extractCaseStudies(history)
	if len(studies) == 0 {
		return TrajectoryResult{}
	}

	// Use the first case study for the overlay
	study := studies[0]
	contextWindow := study.ContextWindow
	evalWindow := study.EvalWindow

	trueFastingAnchor := 110.0
	basalRate := contextWindow[0].BasalRateUHr
	initialTimeSinceMeal := contextWindow[0].TimeSinceMeal

	m := model.NewUvaPadovaModel(weight, trueFastingAnchor, basalRate, initialTimeSinceMeal)
	m.Features = flags
	paramsCopy := make([]float64, len(params))
	copy(paramsCopy, params)
	clampToBounds(paramsCopy)
	m.ApplyTuning(paramsCopy)
	m.InjectBG(contextWindow[0].BGError)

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

	// State shock override
	latestContextBG := contextWindow[len(contextWindow)-1].BGError
	bgRateMgDlMin := 0.0
	if len(contextWindow) >= 3 {
		bg0 := contextWindow[len(contextWindow)-3].BGError
		bg2 := contextWindow[len(contextWindow)-1].BGError
		bgRateMgDlMin = (bg2 - bg0) / (2.0 * 5.0)
	}
	m.InjectBGWithRate(latestContextBG, bgRateMgDlMin)
	m.EGPOffset = 0.0

	// Collect predictions AND actuals
	var predictions []float64
	var actuals []float64
	for _, step := range evalWindow {
		m.SetBasalRate(step.BasalRateUHr)
		m.SetTimeSinceMeal(step.TimeSinceMeal)

		if ts, err := time.Parse(time.RFC3339, step.Timestamp); err == nil {
			wallHour := float64(ts.Hour()) + float64(ts.Minute())/60.0
			m.SetWallClockHour(wallHour)
		}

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
			actuals = append(actuals, -1) // marker for missing CGM
		}
	}

	return TrajectoryResult{Predictions: predictions, Actuals: actuals}
}
