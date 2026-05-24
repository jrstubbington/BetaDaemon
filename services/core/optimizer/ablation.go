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
	StartedAt     string                `json:"startedAt"` // RFC3339 timestamp of when the study began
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
		StartedAt:    time.Now().UTC().Format(time.RFC3339),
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

		// Optimize parameters for this ablation configuration using the SAME
		// multi-start + CMA-ES pipeline as production SystemID (champion.go).
		// A single NM run from the champion converges in ~500 iters and produces
		// nearly identical params regardless of which feature is disabled.
		f := func(p []float64) float64 {
			return EvaluateSystemIdWithFlags(weight, p, fullHistory, medicationDoses, config.Flags)
		}

		opts := DefaultNelderMeadOptions()
		opts.MaxIter = 2000
		opts.Step = 0.2

		// Run 1: Start from production champion
		startParams := make([]float64, len(productionParams))
		copy(startParams, productionParams)
		clampToBounds(startParams)
		p1, f1, _ := Optimize(f, startParams, opts)

		// Run 2: Fast Metabolism baseline
		baselineFast := []float64{
			1.0, 1.5, 1.0, 2.0, 1.0, 0.0, 1.0, 1.0, 1.5, 0.85,
			0.03, 0.05, 0.04, 1.0, 0.20, 0.30,
		}
		p2, f2, _ := Optimize(f, baselineFast, opts)

		// Run 3: Slow Metabolism baseline
		baselineSlow := []float64{
			1.0, 0.8, 1.0, 0.5, 1.0, 0.0, 1.0, 1.0, 2.5, 0.75,
			0.005, 0.01, 0.01, 1.0, 0.10, 0.80,
		}
		p3, f3, _ := Optimize(f, baselineSlow, opts)

		// Run 4: Physiological Reset
		baselineReset := []float64{1.0, 1.0, 1.0, 1.0, 1.0, 0.0, 1.0, 1.0, 2.0, 0.90, 0.01, 0.02, 0.02, 1.0, 0.15, 0.60}
		p4, f4, _ := Optimize(f, baselineReset, opts)

		// Run 5: CMA-ES — population-based, covariance-adaptive optimizer
		cmaOpts := DefaultCMAESOptions()
		cmaOpts.Bounds = getParameterBounds()
		p5, f5 := OptimizeCMAES(f, startParams, cmaOpts)

		// Select best across all runs
		learnedParams, bestLoss := p1, f1
		bestRun := "Champion"
		if f2 < bestLoss { learnedParams, bestLoss, bestRun = p2, f2, "Fast" }
		if f3 < bestLoss { learnedParams, bestLoss, bestRun = p3, f3, "Slow" }
		if f4 < bestLoss { learnedParams, bestLoss, bestRun = p4, f4, "Reset" }
		if f5 < bestLoss { learnedParams, bestLoss, bestRun = p5, f5, "CMA-ES" }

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
		// then we compute CG-EGA per-window and average — matching leaderboard methodology.
		if cgegaFunc != nil {
			result.CGEGAOverall, result.CGEGABenign, result.CGEGAHypo, result.CGEGAEu, result.CGEGAHyper =
				computeAveragedCGEGA(weight, learnedParams, fullHistory, medicationDoses, config.Flags, cgegaFunc)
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
		log.Printf("[Ablation] [%d/%d] %s: RMSE=%.2f (Δ=%.2f, %.1f%%) CG-EGA=%.1f%% Loss=%.2f Best=%s [%s]",
			i+1, len(allConfigs), config.Name, ablationRMSE, result.DeltaRMSE, result.DeltaPct, result.CGEGAOverall, bestLoss, bestRun, elapsed.Round(time.Second))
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

// computeAveragedCGEGA runs the model across ALL case studies and computes
// CG-EGA per-window, then averages the percentages — matching the leaderboard
// methodology. This gives each evaluation window equal weight regardless of
// length, preventing fasting periods from diluting meal-response signal.
func computeAveragedCGEGA(weight float64, params []float64, history []mpc.TimeStep, medicationDoses []MedicationDose, flags model.FeatureFlags,
	cgegaFunc func(predictions, actuals []float64, dtMinutes float64) (overall, benign, hypo, eu, hyper float64),
) (overall, benign, hypo, eu, hyper float64) {
	paramsCopy := make([]float64, len(params))
	copy(paramsCopy, params)
	clampToBounds(paramsCopy)

	studies := extractCaseStudies(history)
	if len(studies) == 0 || cgegaFunc == nil {
		return 0, 0, 0, 0, 0
	}

	var sumOverall, sumBenign float64
	var sumHypo, sumEu, sumHyper float64
	var hypoWindows, euWindows, hyperWindows int
	validWindows := 0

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

		// Evaluation phase — collect per-window predictions + actuals
		var windowPreds, windowActuals []float64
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
				windowPreds = append(windowPreds, m.GetBG())
				windowActuals = append(windowActuals, step.BGError)
			}
		}

		// Compute CG-EGA for THIS window (matching leaderboard methodology)
		if len(windowPreds) > 1 {
			wOverall, wBenign, wHypo, wEu, wHyper := cgegaFunc(windowPreds, windowActuals, 5.0)
			sumOverall += wOverall
			sumBenign += wBenign
			// Only count region scores when that region has data points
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
