package optimizer

import (
	"fmt"
	"log"
	"math"
	"sync"
	"time"

	"betadaemon/core/model"
	"betadaemon/core/model/stubbington"
	"betadaemon/core/mpc"
	"betadaemon/core/solver"
)

// AblationStudyResult captures the outcome of a single ablation configuration.
type AblationStudyResult struct {
	ConfigName    string             `json:"configName"`
	Description   string             `json:"description"`
	ExtRef        string             `json:"extRef"`
	Depth         int                `json:"depth"`         // 0=reference, 1=single, 2=pair, 3=triple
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

// Package-level progress state for the ablation study (guarded by ablationMu).
var (
	ablationMu       sync.Mutex
	ablationProgress = AblationStudyProgress{}
)

func cloneAblationProgressLocked() AblationStudyProgress {
	cp := ablationProgress
	if ablationProgress.Results != nil {
		cp.Results = make([]AblationStudyResult, len(ablationProgress.Results))
		copy(cp.Results, ablationProgress.Results)
	}
	return cp
}

// GetAblationProgress returns a thread-safe snapshot of the ablation study progress.
func GetAblationProgress() AblationStudyProgress {
	ablationMu.Lock()
	defer ablationMu.Unlock()
	return cloneAblationProgressLocked()
}

// TryStartAblationStudy atomically reserves the single-flight ablation slot.
// Returns (true, snapshot) if the caller now owns the run, or (false, snapshot)
// if a study is already running. Callers that receive true must invoke
// RunAblationStudyWithConfig (or ReleaseAblationStudyLock on early error).
func TryStartAblationStudy() (bool, AblationStudyProgress) {
	ablationMu.Lock()
	defer ablationMu.Unlock()
	if ablationProgress.Running {
		return false, cloneAblationProgressLocked()
	}
	ablationProgress = AblationStudyProgress{
		Running:       true,
		CurrentConfig: "Initializing...",
		StartedAt:     time.Now().UTC().Format(time.RFC3339),
	}
	return true, cloneAblationProgressLocked()
}

// ReleaseAblationStudyLock clears the Running flag if startup aborts before RunAblationStudyWithConfig.
func ReleaseAblationStudyLock() {
	ablationMu.Lock()
	defer ablationMu.Unlock()
	ablationProgress.Running = false
}

// StubbingtonAblationFeature defines one real toggleable feature in StubbingtonModel.
type StubbingtonAblationFeature struct {
	Name        string
	Description string
	ExtRef      string
	Disable     func(m *stubbington.StubbingtonModel)
}

// StubbingtonAblationFeatures lists the 12 active physiological features toggled in Stubbington ablation.
func StubbingtonAblationFeatures() []StubbingtonAblationFeature {
	return []StubbingtonAblationFeature{
		{
			Name: "No Auto-Basal", Description: "Disable Omnipod 5 SmartAdjust automated basal modulation", ExtRef: "OP5",
			Disable: func(m *stubbington.StubbingtonModel) { m.EnableAutoBasal = false },
		},
		{
			Name: "No Niacinamide", Description: "Disable Fiasp niacinamide monomer acceleration", ExtRef: "SubQ",
			Disable: func(m *stubbington.StubbingtonModel) { m.Insulin.EnableNiacinamide = false },
		},
		{
			Name: "No Dual-Pathway Insulin", Description: "Disable fast/slow dual-pathway subcutaneous absorption", ExtRef: "SubQ",
			Disable: func(m *stubbington.StubbingtonModel) { m.Insulin.EnableDualPathway = false },
		},
		{
			Name: "No Dynamic GI", Description: "Disable meal glycemic-index modulation of intestinal Kabs", ExtRef: "Gut",
			Disable: func(m *stubbington.StubbingtonModel) { m.Gut.EnableDynamicGI = false },
		},
		{
			Name: "No Circadian Gastric", Description: "Disable circadian slowing of gastric emptying", ExtRef: "Gut",
			Disable: func(m *stubbington.StubbingtonModel) { m.Gut.EnableCircadianGastric = false },
		},
		{
			Name: "No Glucagon Response", Description: "Disable alpha-cell glucagon secretion and hepatic/endocrine effect", ExtRef: "Endo",
			Disable: func(m *stubbington.StubbingtonModel) {
				m.EnableGlucagonResponse = false
				m.Liver.EnableGlucagonResponse = false
				m.Endocrine.EnableGlucagonResponse = false
			},
		},
		{
			Name: "No MITL", Description: "Disable meal-induced transport limitation (K1 throttle during Ra > 0.5)", ExtRef: "Disp",
			Disable: func(m *stubbington.StubbingtonModel) { m.EnableMITL = false },
		},
		{
			Name: "No FPIA", Description: "Disable first-pass insulin action suppression of liver EGP", ExtRef: "Liver",
			Disable: func(m *stubbington.StubbingtonModel) { m.Liver.EnableFPIA = false },
		},
		{
			Name: "No Circadian IS", Description: "Disable circadian peripheral insulin sensitivity modulation", ExtRef: "Disp",
			Disable: func(m *stubbington.StubbingtonModel) { m.Disposal.EnableCircadianInsulinSens = false },
		},
		{
			Name: "No MIIR", Description: "Disable meal-induced FFA/Randle peripheral insulin resistance", ExtRef: "Disp",
			Disable: func(m *stubbington.StubbingtonModel) { m.Disposal.EnableMIIR = false },
		},
		{
			Name: "No Sympathetic Drive", Description: "Disable stimulant sympathetic EGP/withdrawal drive", ExtRef: "Endo",
			Disable: func(m *stubbington.StubbingtonModel) { m.Endocrine.EnableSympathetic = false },
		},
		{
			Name: "No Exercise Uptake", Description: "Disable exercise contraction-mediated uptake and SC blood flow boost", ExtRef: "Ex",
			Disable: func(m *stubbington.StubbingtonModel) {
				m.Disposal.EnableExerciseContractionUptake = false
				m.Insulin.EnableExerciseSCBloodFlow = false
			},
		},
	}
}

type stubbingtonAblationConfig struct {
	Name                 string
	Description          string
	ExtRef               string
	Depth                int
	Disables             []func(m *stubbington.StubbingtonModel)
	UsePublishedBaseline bool
}

func buildStubbingtonAblationConfigs() []stubbingtonAblationConfig {
	features := StubbingtonAblationFeatures()
	configs := make([]stubbingtonAblationConfig, 0, 2+len(features)+len(features)*(len(features)-1)/2)
	configs = append(configs, stubbingtonAblationConfig{
		Name:        "All Features (Production)",
		Description: "Full Stubbington-Padova model with live input parity — production baseline",
		ExtRef:      "—",
		Depth:       0,
	})
	for _, f := range features {
		configs = append(configs, stubbingtonAblationConfig{
			Name:        f.Name,
			Description: f.Description,
			ExtRef:      f.ExtRef,
			Depth:       1,
			Disables:    []func(m *stubbington.StubbingtonModel){f.Disable},
		})
	}
	for i := 0; i < len(features); i++ {
		for j := i + 1; j < len(features); j++ {
			configs = append(configs, stubbingtonAblationConfig{
				Name:        features[i].Name + " + " + features[j].Name,
				Description: features[i].Description + "; " + features[j].Description,
				ExtRef:      features[i].ExtRef + "+" + features[j].ExtRef,
				Depth:       2,
				Disables:    []func(m *stubbington.StubbingtonModel){features[i].Disable, features[j].Disable},
			})
		}
	}
	configs = append(configs, stubbingtonAblationConfig{
		Name:                 "Original Dalla Man 2014",
		Description:          "Published UVA/Padova reference control — no Stubbington modifications, no tuning",
		ExtRef:               "Reference",
		Depth:                0,
		UsePublishedBaseline: true,
	})
	return configs
}

func evaluateStubbingtonAblationSinglePass(
	weight float64,
	params []float64,
	studies []CaseStudy,
	medicationDoses []MedicationDose,
	autoBasal bool,
	autoBasalCfg AutoBasalConfig,
	disables []func(m *stubbington.StubbingtonModel),
	wantTrajectory bool,
	cgegaFunc CGEGAFunc,
) (rmse float64, traj TrajectoryResult, cgOverall, cgBenign, cgHypo, cgEu, cgHyper float64) {
	if len(studies) == 0 {
		return math.MaxFloat64, traj, 0, 0, 0, 0, 0
	}

	var totalSE float64
	var totalObs int
	var sumOverall, sumBenign, sumHypo, sumEu, sumHyper float64
	var cgegaCount int
	scratch := solver.NewScratchBuffer(stubbington.NumStates)

	for sIdx, study := range studies {
		ctx := study.ContextWindow
		ev := study.EvalWindow
		if len(ctx) == 0 || len(ev) == 0 {
			continue
		}

		basalRate := ctx[0].BasalRateUHr
		if basalRate <= 0 {
			basalRate = 1.0
		}
		m := stubbington.NewStubbingtonModel(weight, 110.0, basalRate, ctx[0].TimeSinceMeal)
		m.ApplyTuning(params)
		m.EnableAutoBasal = autoBasal
		applyAutoBasalConfig(m, autoBasalCfg)
		applySiteAgeAtTimestamp(m, ctx[0].Timestamp, autoBasalCfg)
		for _, fn := range disables {
			fn(m)
		}

		startBG := 110.0
		for _, step := range ctx {
			if step.BGError > 0 {
				startBG = step.BGError
				break
			}
		}
		m.InjectBG(startBG)

		var windowStart time.Time
		if ts, err := time.Parse(time.RFC3339, ctx[0].Timestamp); err == nil {
			windowStart = ts
		}
		medIdx := PreseedStimulantPKState(m, windowStart, medicationDoses)

		var recentBGs []float64
		var hrGuard stubbington.HRSpikeGuard
		for _, step := range ctx {
			applyReplayStep(m, step, medicationDoses, &medIdx, &hrGuard)
			applySiteAgeAtTimestamp(m, step.Timestamp, autoBasalCfg)
			if step.BGError > 0 {
				recentBGs = append(recentBGs, step.BGError)
				if len(recentBGs) > 6 {
					recentBGs = recentBGs[1:]
				}
				m.AdaptEGPFromBGs(recentBGs, step.TimeSinceMeal)
			}
			integrateReplayStep(m, step, scratch, true)
		}

		latestCtxIdx := -1
		latestCtxBG := 0.0
		for i := len(ctx) - 1; i >= 0; i-- {
			if ctx[i].BGError > 0 {
				latestCtxIdx = i
				latestCtxBG = ctx[i].BGError
				break
			}
		}
		if latestCtxIdx >= 0 && latestCtxBG > 0 {
			rate := 0.0
			for i := latestCtxIdx - 1; i >= 0 && latestCtxIdx-i <= 12; i-- {
				if ctx[i].BGError > 0 {
					dtMin := float64(latestCtxIdx-i) * 5.0
					if dtMin > 0 {
						rate = (latestCtxBG - ctx[i].BGError) / dtMin
					}
					break
				}
			}
			m.InjectBGWithRate(latestCtxBG, rate)
		}
		m.SetEGPOffset(0.0)
		m.AutoBasalUpsideCapMult = stubbington.DefaultRolloutAutoBasalCapMult

		preds := make([]float64, 0, len(ev))
		acts := make([]float64, 0, len(ev))
		for _, step := range ev {
			applyReplayStep(m, step, medicationDoses, &medIdx, &hrGuard)
			applySiteAgeAtTimestamp(m, step.Timestamp, autoBasalCfg)
			integrateReplayStep(m, step, scratch, true)
			p := m.GetBG()
			preds = append(preds, p)
			if step.BGError > 0 {
				a := step.BGError
				acts = append(acts, a)
				if !math.IsNaN(p) && !math.IsInf(p, 0) {
					d := p - a
					totalSE += d * d
					totalObs++
				}
			} else {
				acts = append(acts, -1)
			}
		}

		if wantTrajectory && sIdx == 0 {
			traj = TrajectoryResult{Predictions: preds, Actuals: acts}
		}
		if cgegaFunc != nil && len(preds) >= 4 {
			o, b, h, eu, hy := cgegaFunc(preds, acts, 5.0)
			if !math.IsNaN(o) && !math.IsInf(o, 0) {
				sumOverall += o
				sumBenign += b
				sumHypo += h
				sumEu += eu
				sumHyper += hy
				cgegaCount++
			}
		}
	}

	if totalObs == 0 {
		return math.MaxFloat64, traj, 0, 0, 0, 0, 0
	}
	rmse = math.Sqrt(totalSE / float64(totalObs))
	if cgegaCount > 0 {
		n := float64(cgegaCount)
		cgOverall = sumOverall / n
		cgBenign = sumBenign / n
		cgHypo = sumHypo / n
		cgEu = sumEu / n
		cgHyper = sumHyper / n
	}
	return rmse, traj, cgOverall, cgBenign, cgHypo, cgEu, cgHyper
}

func evaluateDallaManBaselineSinglePass(
	weight float64,
	studies []CaseStudy,
	cgegaFunc CGEGAFunc,
) (rmse float64, traj TrajectoryResult, cgOverall, cgBenign, cgHypo, cgEu, cgHyper float64) {
	if len(studies) == 0 {
		return math.MaxFloat64, traj, 0, 0, 0, 0, 0
	}
	var totalSE float64
	var totalObs int
	var sumOverall, sumBenign, sumHypo, sumEu, sumHyper float64
	var cgegaCount int
	for sIdx, study := range studies {
		ctx := study.ContextWindow
		ev := study.EvalWindow
		if len(ctx) == 0 || len(ev) == 0 {
			continue
		}
		basalRate := ctx[0].BasalRateUHr
		if basalRate <= 0 {
			basalRate = 1.0
		}
		m := model.NewBaselineUvaPadovaModel(weight, 110.0, basalRate, ctx[0].TimeSinceMeal)
		startBG := 110.0
		for _, step := range ctx {
			if step.BGError > 0 {
				startBG = step.BGError
				break
			}
		}
		m.InjectBG(startBG)
		for _, step := range ctx {
			if step.BasalRateUHr > 0 {
				m.SetBasalRate(step.BasalRateUHr)
			}
			m.SetTimeSinceMeal(step.TimeSinceMeal)
			if step.CarbsG > 0 || step.FatG > 0 || step.ProteinG > 0 {
				m.AddMeal(step.CarbsG, step.SugarsG, step.FatG, step.ProteinG, step.FiberG, step.GlycemicIndex)
			}
			if step.ActiveInsulin > 0 {
				m.AddInsulin(step.ActiveInsulin)
			}
			for t := 0.0; t < 5.0; t += 1.0 {
				m.SetStateVector(solver.Integrate(t, m.GetStateVector(), 1.0, m.Equations))
			}
		}
		latestCtxBG := startBG
		for i := len(ctx) - 1; i >= 0; i-- {
			if ctx[i].BGError > 0 {
				latestCtxBG = ctx[i].BGError
				break
			}
		}
		m.InjectBG(latestCtxBG)
		preds := make([]float64, 0, len(ev))
		acts := make([]float64, 0, len(ev))
		for _, step := range ev {
			if step.BasalRateUHr > 0 {
				m.SetBasalRate(step.BasalRateUHr)
			}
			m.SetTimeSinceMeal(step.TimeSinceMeal)
			if step.CarbsG > 0 || step.FatG > 0 || step.ProteinG > 0 {
				m.AddMeal(step.CarbsG, step.SugarsG, step.FatG, step.ProteinG, step.FiberG, step.GlycemicIndex)
			}
			if step.ActiveInsulin > 0 {
				m.AddInsulin(step.ActiveInsulin)
			}
			for t := 0.0; t < 5.0; t += 1.0 {
				m.SetStateVector(solver.Integrate(t, m.GetStateVector(), 1.0, m.Equations))
			}
			p := m.GetBG()
			preds = append(preds, p)
			if step.BGError > 0 {
				a := step.BGError
				acts = append(acts, a)
				if !math.IsNaN(p) && !math.IsInf(p, 0) {
					d := p - a
					totalSE += d * d
					totalObs++
				}
			} else {
				acts = append(acts, -1)
			}
		}
		if sIdx == 0 {
			traj = TrajectoryResult{Predictions: preds, Actuals: acts}
		}
		if cgegaFunc != nil && len(preds) >= 4 {
			o, b, h, eu, hy := cgegaFunc(preds, acts, 5.0)
			if !math.IsNaN(o) && !math.IsInf(o, 0) {
				sumOverall += o
				sumBenign += b
				sumHypo += h
				sumEu += eu
				sumHyper += hy
				cgegaCount++
			}
		}
	}
	if totalObs == 0 {
		return math.MaxFloat64, traj, 0, 0, 0, 0, 0
	}
	rmse = math.Sqrt(totalSE / float64(totalObs))
	if cgegaCount > 0 {
		n := float64(cgegaCount)
		cgOverall = sumOverall / n
		cgBenign = sumBenign / n
		cgHypo = sumHypo / n
		cgEu = sumEu / n
		cgHyper = sumHyper / n
	}
	return rmse, traj, cgOverall, cgBenign, cgHypo, cgEu, cgHyper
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


// RunAblationStudy executes the Stubbington leave-one-out and pairwise ablation
// pipeline with default AutoBasalConfig. Kept for backwards compatibility.
func RunAblationStudy(
	weight float64,
	fullHistory []mpc.TimeStep,
	productionParams []float64,
	medicationDoses []MedicationDose,
	completedConfigs map[string]bool,
	saveFunc SaveResultFunc,
	cgegaFunc CGEGAFunc,
) []AblationStudyResult {
	return RunAblationStudyWithConfig(weight, fullHistory, productionParams, medicationDoses, AutoBasalConfig{}, completedConfigs, saveFunc, cgegaFunc)
}

// RunAblationStudyWithConfig executes the Stubbington leave-one-out and pairwise
// ablation study (80 configs total) in a single pass per config with full input parity.
// It is thread-safe and single-flight guarded via ablationMu.
func RunAblationStudyWithConfig(
	weight float64,
	fullHistory []mpc.TimeStep,
	productionParams []float64,
	medicationDoses []MedicationDose,
	autoBasalCfg AutoBasalConfig,
	completedConfigs map[string]bool,
	saveFunc SaveResultFunc,
	cgegaFunc CGEGAFunc,
) []AblationStudyResult {
	allConfigs := buildStubbingtonAblationConfigs()
	if completedConfigs == nil {
		completedConfigs = make(map[string]bool)
	}
	alreadyDone := 0
	for _, c := range allConfigs {
		if completedConfigs[c.Name] {
			alreadyDone++
		}
	}
	if alreadyDone > len(allConfigs) {
		alreadyDone = len(allConfigs)
	}

	ablationMu.Lock()
	ablationProgress = AblationStudyProgress{
		Running:      true,
		TotalConfigs: len(allConfigs),
		CompletedNum: alreadyDone,
		StartedAt:    time.Now().UTC().Format(time.RFC3339),
		Results:      make([]AblationStudyResult, 0, len(allConfigs)),
	}
	ablationMu.Unlock()
	defer func() {
		ablationMu.Lock()
		ablationProgress.Running = false
		if ablationProgress.CompletedNum > ablationProgress.TotalConfigs {
			ablationProgress.CompletedNum = ablationProgress.TotalConfigs
		}
		if ablationProgress.CurrentConfig != "Complete" {
			ablationProgress.CurrentConfig = "Complete"
		}
		ablationMu.Unlock()
	}()

	studies := extractCaseStudies(fullHistory)
	if len(studies) == 0 {
		log.Printf("[Ablation] Aborting: no valid case-study windows extracted from %d history steps", len(fullHistory))
		return nil
	}
	autoBasal := InferAutoBasalFromHistory(fullHistory)
	learnedParams := make([]float64, len(productionParams))
	copy(learnedParams, productionParams)
	clampToBounds(learnedParams)

	if alreadyDone > 0 {
		log.Printf("[Ablation] Resuming Stubbington study: %d/%d configs already completed, %d remaining (studies=%d, autoBasal=%v)",
			alreadyDone, len(allConfigs), len(allConfigs)-alreadyDone, len(studies), autoBasal)
	} else {
		log.Printf("[Ablation] Starting Stubbington ablation study with %d configurations (studies=%d, autoBasal=%v)",
			len(allConfigs), len(studies), autoBasal)
	}

	// Compute production Stubbington baseline RMSE once.
	productionRMSE, _, _, _, _, _, _ := evaluateStubbingtonAblationSinglePass(
		weight, learnedParams, studies, medicationDoses, autoBasal, autoBasalCfg, nil, false, nil,
	)
	log.Printf("[Ablation] Stubbington production baseline RMSE: %.2f", productionRMSE)

	var results []AblationStudyResult
	divergence := computeDivergence(productionParams, learnedParams)

	for i, config := range allConfigs {
		if completedConfigs[config.Name] {
			log.Printf("[Ablation] [%d/%d] SKIP (already completed): %s", i+1, len(allConfigs), config.Name)
			continue
		}

		ablationMu.Lock()
		ablationProgress.CurrentConfig = config.Name
		ablationMu.Unlock()

		startTime := time.Now()
		var ablationRMSE float64
		var traj TrajectoryResult
		var cgOverall, cgBenign, cgHypo, cgEu, cgHyper float64

		if config.UsePublishedBaseline {
			ablationRMSE, traj, cgOverall, cgBenign, cgHypo, cgEu, cgHyper = evaluateDallaManBaselineSinglePass(
				weight, studies, cgegaFunc,
			)
		} else {
			ablationRMSE, traj, cgOverall, cgBenign, cgHypo, cgEu, cgHyper = evaluateStubbingtonAblationSinglePass(
				weight, learnedParams, studies, medicationDoses, autoBasal, autoBasalCfg, config.Disables, config.Depth <= 1, cgegaFunc,
			)
		}

		result := AblationStudyResult{
			ConfigName:    config.Name,
			Description:   config.Description,
			ExtRef:        config.ExtRef,
			Depth:         config.Depth,
			RMSE:          ablationRMSE,
			DeltaRMSE:     ablationRMSE - productionRMSE,
			DeltaPct:      0,
			LearnedParams: learnedParams,
			Divergence:    divergence,
			Predictions:   traj.Predictions,
			Actuals:       traj.Actuals,
			CGEGAOverall:  cgOverall,
			CGEGABenign:   cgBenign,
			CGEGAHypo:     cgHypo,
			CGEGAEu:       cgEu,
			CGEGAHyper:    cgHyper,
		}
		if productionRMSE > 0 && !math.IsInf(productionRMSE, 0) && !math.IsNaN(productionRMSE) {
			result.DeltaPct = (ablationRMSE - productionRMSE) / productionRMSE * 100.0
		}

		results = append(results, result)
		ablationMu.Lock()
		ablationProgress.Results = append(ablationProgress.Results, result)
		if ablationProgress.CompletedNum < ablationProgress.TotalConfigs {
			ablationProgress.CompletedNum++
		}
		ablationMu.Unlock()

		if saveFunc != nil {
			if err := saveFunc(result); err != nil {
				log.Printf("[Ablation] WARNING: Failed to checkpoint '%s': %v", config.Name, err)
			}
		}

		log.Printf("[Ablation] [%d/%d] %s: RMSE=%.2f (Δ=%.2f, %.1f%%) CG-EGA=%.1f%% [%s]",
			i+1, len(allConfigs), config.Name, ablationRMSE, result.DeltaRMSE, result.DeltaPct, result.CGEGAOverall, time.Since(startTime).Round(time.Millisecond))
	}

	ablationMu.Lock()
	ablationProgress.CompletedNum = len(allConfigs)
	ablationProgress.CurrentConfig = "Complete"
	ablationMu.Unlock()

	log.Printf("[Ablation] Study complete. %d configurations evaluated (%d new, %d resumed).",
		len(allConfigs), len(results), alreadyDone)
	return results
}

// createAblationModel creates the appropriate model for an ablation evaluation.
// When useBaseline is true, it creates the published Dalla Man 2014 model with no tuning.
// Otherwise, it creates the Stubbington model with the given feature flags and tuning params.
func createAblationModel(weight, fastingBG, basalRate, timeSinceMeal float64, params []float64, flags model.FeatureFlags, useBaseline bool) *model.UvaPadovaModel {
	if useBaseline {
		m := model.NewBaselineUvaPadovaModel(weight, fastingBG, basalRate, timeSinceMeal)
		// No ApplyTuning — use published parameters as-is
		return m
	}
	m := model.NewUvaPadovaModel(weight, fastingBG, basalRate, timeSinceMeal)
	m.Features = flags
	m.ApplyTuning(params)
	return m
}

// EvaluateSystemIdWithFlags evaluates the system ID loss with specific feature flags.
// When useBaseline is true, uses the published Dalla Man 2014 model with no tuning.
func EvaluateSystemIdWithFlags(weight float64, params []float64, history []mpc.TimeStep, medicationDoses []MedicationDose, flags model.FeatureFlags, useBaseline bool) float64 {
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

		m := createAblationModel(weight, trueFastingAnchor, basalRate, initialTimeSinceMeal, paramsCopy, flags, useBaseline)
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
	case 15: return 1.0, 1.0     // Km0 FIXED — molecular constant, not patient-specific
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
	useBaseline bool,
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

		m := createAblationModel(weight, trueFastingAnchor, basalRate, initialTimeSinceMeal, paramsCopy, flags, useBaseline)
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
func generateTrajectoryWithActuals(weight float64, params []float64, history []mpc.TimeStep, medicationDoses []MedicationDose, flags model.FeatureFlags, useBaseline bool) TrajectoryResult {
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

	paramsCopy := make([]float64, len(params))
	copy(paramsCopy, params)
	clampToBounds(paramsCopy)
	m := createAblationModel(weight, trueFastingAnchor, basalRate, initialTimeSinceMeal, paramsCopy, flags, useBaseline)
	m.InjectBG(contextWindow[0].BGError)

	var recentBGs []float64
	medDoseIdx := 0
	var hrGuard stubbington.HRSpikeGuard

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

		activityLevel := hrGuard.EffectiveActivityLevel(step.StepRate, step.HeartRateBPM, step.RestingHRBPM)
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
