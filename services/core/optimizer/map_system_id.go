package optimizer

import (
	"log"
	"math"
	"sort"
	"time"

	"betadaemon/core/model/stubbington"
	"betadaemon/core/mpc"
	"betadaemon/core/solver"
)

// MAPParamSpec defines the physiological bounds and Gaussian prior for a single
// identifiable patient-specific multiplier in the 4-parameter MAP subspace.
type MAPParamSpec struct {
	Index int     // Index into the 18-element Stubbington tuning vector
	Name  string  // Human-readable name
	Prior float64 // Population prior mean (theta_prior)
	Sigma float64 // Prior standard deviation (sigma)
	Min   float64 // Lower physiological bound
	Max   float64 // Upper physiological bound
}

// MAPParamSpecs defines the 4 orthogonal personal parameters tuned by SystemID:
//   - p[0]  ISM: peripheral insulin sensitivity (muscle + adipose Vmx)
//   - p[1]  GER: gastric emptying rate scaling (Kmax, Kmin, KGri)
//   - p[2]  EGP: hepatic endogenous glucose production scaling
//   - p[16] KtrMultiplier: subcutaneous insulin depot absorption speed
var MAPParamSpecs = [4]MAPParamSpec{
	{Index: 0, Name: "ISM", Prior: 1.0, Sigma: 0.40, Min: 0.35, Max: 3.00},
	{Index: 1, Name: "GER", Prior: 1.0, Sigma: 0.30, Min: 0.50, Max: 2.00},
	{Index: 2, Name: "EGP", Prior: 1.0, Sigma: 0.25, Min: 0.50, Max: 1.80},
	{Index: 16, Name: "KtrMultiplier", Prior: 1.0, Sigma: 0.25, Min: 0.50, Max: 1.80},
}

// MAPOptimizeOptions configures the 4D CMA-ES MAP estimator.
type MAPOptimizeOptions struct {
	MaxGenerations int
	PopulationSize int
	Sigma0         float64
	Seed           int64
}

// DefaultMAPOptimizeOptions returns fast, well-regularized settings for 4D MAP search.
func DefaultMAPOptimizeOptions() MAPOptimizeOptions {
	return MAPOptimizeOptions{
		MaxGenerations: 45,
		PopulationSize: 10,
		Sigma0:         0.25,
		Seed:           42,
	}
}

// DefaultStubbingtonParams returns the calibrated 18-element neutral physics vector.
func DefaultStubbingtonParams() []float64 {
	return []float64{
		1.0,  // 0: ISM
		1.0,  // 1: GER
		1.0,  // 2: EGP
		1.0,  // 3: IAS
		1.0,  // 4: Carb Bio (unused in AddMeal, retained for vector shape)
		0.0,  // 5: Fasting EGP Decay
		1.0,  // 6: Fat Delay
		1.0,  // 7: Protein Delay
		1.5,  // 8: Auto-Basal Gain
		1.0,  // 9: VG Multiplier
		0.01, // 10: Glucagon Sensitivity (Kg1)
		0.02, // 11: Glucagon Rate Response (Kg2)
		0.0,  // 12: T1D Paradoxical Glucagon (Kg4)
		1.0,  // 13: Sensor Lag (TauCGM)
		0.15, // 14: Sympathetic EGP Gain
		1.0,  // 15: Km0 (fixed at calibrated physical constant)
		1.0,  // 16: KtrMultiplier
		1.0,  // 17: RenalThresholdMultiplier
	}
}

// ExtractMAPParams extracts the 4 active MAP parameters from a full tuning slice.
func ExtractMAPParams(full []float64) []float64 {
	active := make([]float64, len(MAPParamSpecs))
	for k, spec := range MAPParamSpecs {
		val := spec.Prior
		if spec.Index < len(full) && full[spec.Index] > 0 {
			val = full[spec.Index]
		}
		if val < spec.Min {
			val = spec.Min
		} else if val > spec.Max {
			val = spec.Max
		}
		active[k] = val
	}
	return active
}

// ExpandMAPParams overlays the 4 active MAP parameters onto a frozen baseline vector.
func ExpandMAPParams(base []float64, active4 []float64) []float64 {
	out := DefaultStubbingtonParams()
	for i := 0; i < len(base) && i < len(out); i++ {
		out[i] = base[i]
	}
	for k, spec := range MAPParamSpecs {
		if k < len(active4) {
			val := active4[k]
			if val < spec.Min {
				val = spec.Min
			} else if val > spec.Max {
				val = spec.Max
			}
			out[spec.Index] = val
		}
	}
	return out
}

// ComputeMAPPenalty computes the Gaussian MAP regularization penalty anchoring
// personal parameters toward their physiological priors, using O(1/sqrt(obsCount))
// decay with a >=0.50 floor so sparse fingersticks keep strong prior anchoring
// while dense CGM still prevents non-identifiable ISM/EGP parameter slosh.
func ComputeMAPPenalty(active4 []float64, obsCount int) float64 {
	lambda := 3.0
	if obsCount > 0 {
		lambda = 3.0 / math.Sqrt(float64(obsCount)/36.0)
		if lambda > 3.0 {
			lambda = 3.0
		}
		if lambda < 0.50 {
			lambda = 0.50
		}
	}
	sumSq := 0.0
	for k, spec := range MAPParamSpecs {
		if k >= len(active4) {
			continue
		}
		z := (active4[k] - spec.Prior) / spec.Sigma
		sumSq += z * z
	}
	return lambda * sumSq
}

func mapBounds() [][2]float64 {
	bounds := make([][2]float64, len(MAPParamSpecs))
	for k, spec := range MAPParamSpecs {
		bounds[k] = [2]float64{spec.Min, spec.Max}
	}
	return bounds
}

func hasObservation(step mpc.TimeStep, useHasBG bool) bool {
	if step.BGError <= 0 {
		return false
	}
	if useHasBG {
		return step.HasBG
	}
	return true
}

// InferAutoBasalFromHistory returns true when observations look like a live CGM feed
// (predominantly non-fingerstick with median observation interval <= 20 min).
func InferAutoBasalFromHistory(history []mpc.TimeStep) bool {
	useHasBG := false
	for _, s := range history {
		if s.HasBG {
			useHasBG = true
			break
		}
	}

	var prevIdx int = -1
	var deltas []int
	cgmCount := 0
	fsCount := 0
	for i, s := range history {
		if !hasObservation(s, useHasBG) {
			continue
		}
		if s.BGSource == "fingerstick" {
			fsCount++
		} else {
			cgmCount++
		}
		if prevIdx >= 0 {
			deltas = append(deltas, (i-prevIdx)*5)
		}
		prevIdx = i
	}
	if len(deltas) == 0 || fsCount >= cgmCount {
		return false
	}
	sort.Ints(deltas)
	medianMin := deltas[len(deltas)/2]
	return medianMin <= 20
}

func advanceMedDoseIndex(startTime time.Time, medicationDoses []MedicationDose) int {
	idx := 0
	for idx < len(medicationDoses) {
		doseTime, err := time.Parse(time.RFC3339, medicationDoses[idx].Timestamp)
		if err != nil || doseTime.Before(startTime) {
			idx++
			continue
		}
		break
	}
	return idx
}

func applyReplayStep(m *stubbington.StubbingtonModel, step mpc.TimeStep, medicationDoses []MedicationDose, medDoseIdx *int) {
	if step.BasalRateUHr > 0 {
		m.SetBasalRate(step.BasalRateUHr)
	}
	m.SetTimeSinceMeal(step.TimeSinceMeal)

	var stepTime time.Time
	if ts, err := time.Parse(time.RFC3339, step.Timestamp); err == nil {
		stepTime = ts
		localTS := ts.Local()
		m.SetWallClockHour(float64(localTS.Hour()) + float64(localTS.Minute())/60.0)
	}
	if !stepTime.IsZero() && medDoseIdx != nil {
		for *medDoseIdx < len(medicationDoses) {
			doseTime, err := time.Parse(time.RFC3339, medicationDoses[*medDoseIdx].Timestamp)
			if err != nil {
				*medDoseIdx++
				continue
			}
			if doseTime.Before(stepTime.Add(5 * time.Minute)) {
				isXR := medicationDoses[*medDoseIdx].Medication == "adderall_xr"
				m.AddStimulantDose(medicationDoses[*medDoseIdx].DoseMg, isXR)
				*medDoseIdx++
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

	if step.CarbsG > 0 || step.FatG > 0 || step.ProteinG > 0 {
		m.AddMeal(step.CarbsG, step.SugarsG, step.FatG, step.ProteinG, step.FiberG, step.GlycemicIndex)
	}
	if step.ActiveInsulin > 0 {
		m.AddInsulin(step.ActiveInsulin)
	}
}

// EvaluateStubbingtonReplayRMSE evaluates open-loop physiological replay RMSE across
// sparse fingerstick or dense CGM observations using the appropriate observation function
// (plasma BG for fingerstick, interstitial sensor BG for CGM).
func EvaluateStubbingtonReplayRMSE(weight float64, fullParams []float64, history []mpc.TimeStep, medicationDoses []MedicationDose, autoBasal bool) (float64, int) {
	if len(history) < 2 {
		return math.MaxFloat64, 0
	}

	useHasBG := false
	for _, step := range history {
		if step.HasBG {
			useHasBG = true
			break
		}
	}

	startIdx := -1
	for i, step := range history {
		if hasObservation(step, useHasBG) {
			startIdx = i
			break
		}
	}
	if startIdx < 0 || startIdx >= len(history)-1 {
		return math.MaxFloat64, 0
	}

	basalRate := history[startIdx].BasalRateUHr
	if basalRate <= 0 {
		basalRate = 0.75
	}
	m := stubbington.NewStubbingtonModel(weight, 110.0, basalRate, history[startIdx].TimeSinceMeal)
	m.ApplyTuning(fullParams)
	m.EnableAutoBasal = autoBasal
	m.InjectBG(history[startIdx].BGError)

	scratch := solver.NewScratchBuffer(stubbington.NumStates)
	medDoseIdx := 0

	// Advance medication pointer past startIdx
	if startTime, err := time.Parse(time.RFC3339, history[startIdx].Timestamp); err == nil {
		medDoseIdx = advanceMedDoseIndex(startTime, medicationDoses)
	}

	stepsSinceAnchor := 0
	var sumSE float64
	obsCount := 0

	for i := startIdx; i < len(history); i++ {
		step := history[i]
		applyReplayStep(m, step, medicationDoses, &medDoseIdx)

		if i > startIdx && hasObservation(step, useHasBG) {
			var pred float64
			if step.BGSource == "fingerstick" {
				pred = m.GetPlasmaBG()
			} else {
				pred = m.GetBG()
			}
			diff := pred - step.BGError
			sumSE += diff * diff
			obsCount++

			elapsedMin := stepsSinceAnchor * 5
			if elapsedMin >= 360 || (step.BGSource == "fingerstick" && elapsedMin >= 120) {
				m.InjectBG(step.BGError)
				stepsSinceAnchor = 0
			}
		}

		for t := 0.0; t < 5.0; t += 1.0 {
			next := solver.IntegrateFast(t, m.GetStateVector(), 1.0, m.EquationsInto, scratch)
			m.SetStateVector(next)
		}
		stepsSinceAnchor++
	}

	if obsCount == 0 {
		return math.MaxFloat64, 0
	}
	return math.Sqrt(sumSE / float64(obsCount)), obsCount
}

// CalibrationWindow pairs a pre-event physiological burn-in context with an open-loop evaluation slice.
type CalibrationWindow struct {
	Context []mpc.TimeStep
	Eval    []mpc.TimeStep
}

// EvaluateStubbingtonWindowsRMSE evaluates open-loop physiological prediction RMSE across
// multiple curated context+eval windows (such as pinned Case Studies) using pure ODE physics.
func EvaluateStubbingtonWindowsRMSE(weight float64, fullParams []float64, windows []CalibrationWindow, medicationDoses []MedicationDose, autoBasal bool) (float64, int) {
	if len(windows) == 0 {
		return math.MaxFloat64, 0
	}

	scratch := solver.NewScratchBuffer(stubbington.NumStates)
	var sumSE float64
	obsCount := 0

	for _, win := range windows {
		if len(win.Context) == 0 || len(win.Eval) == 0 {
			continue
		}

		startingBG := 0.0
		startIdx := 0
		for i, step := range win.Context {
			if step.BGError > 0 {
				startingBG = step.BGError
				startIdx = i
				break
			}
		}
		if startingBG <= 0 {
			continue
		}

		basalRate := win.Context[startIdx].BasalRateUHr
		if basalRate <= 0 {
			basalRate = 0.75
		}
		m := stubbington.NewStubbingtonModel(weight, 110.0, basalRate, win.Context[startIdx].TimeSinceMeal)
		m.ApplyTuning(fullParams)
		m.EnableAutoBasal = autoBasal
		m.InjectBG(startingBG)

		medDoseIdx := 0
		if startTime, err := time.Parse(time.RFC3339, win.Context[startIdx].Timestamp); err == nil {
			medDoseIdx = advanceMedDoseIndex(startTime, medicationDoses)
		}

		var recentContextBGs []float64
		for i := startIdx; i < len(win.Context); i++ {
			step := win.Context[i]
			applyReplayStep(m, step, medicationDoses, &medDoseIdx)
			if step.BGError > 0 {
				recentContextBGs = append(recentContextBGs, step.BGError)
				if len(recentContextBGs) > 3 {
					recentContextBGs = recentContextBGs[1:]
				}
			}
			for t := 0.0; t < 5.0; t += 1.0 {
				next := solver.IntegrateFast(t, m.GetStateVector(), 1.0, m.EquationsInto, scratch)
				m.SetStateVector(next)
			}
		}

		// Anchor at context->eval boundary with sensor-lag rate deconvolution.
		if len(recentContextBGs) > 0 {
			latestBG := recentContextBGs[len(recentContextBGs)-1]
			rate := 0.0
			if len(recentContextBGs) == 3 {
				rate = (recentContextBGs[2] - recentContextBGs[0]) / 10.0
			} else if len(recentContextBGs) == 2 {
				rate = (recentContextBGs[1] - recentContextBGs[0]) / 5.0
			}
			m.InjectBGWithRate(latestBG, rate)
		}

		for _, step := range win.Eval {
			applyReplayStep(m, step, medicationDoses, &medDoseIdx)
			for t := 0.0; t < 5.0; t += 1.0 {
				next := solver.IntegrateFast(t, m.GetStateVector(), 1.0, m.EquationsInto, scratch)
				m.SetStateVector(next)
			}
			if step.BGError > 0 {
				diff := m.GetBG() - step.BGError
				sumSE += diff * diff
				obsCount++
			}
		}
	}

	if obsCount == 0 {
		return math.MaxFloat64, 0
	}
	return math.Sqrt(sumSE / float64(obsCount)), obsCount
}

func optimizeMAP4DWithEval(baseParams []float64, opts MAPOptimizeOptions, evalFn func([]float64) (float64, int)) ([]float64, float64) {
	if opts.MaxGenerations <= 0 {
		opts = DefaultMAPOptimizeOptions()
	}

	obj := func(active4 []float64) float64 {
		full := ExpandMAPParams(baseParams, active4)
		rmse, obs := evalFn(full)
		if obs == 0 || math.IsInf(rmse, 0) || math.IsNaN(rmse) {
			return math.MaxFloat64
		}
		return rmse + ComputeMAPPenalty(active4, obs)
	}

	cmaOpts := CMAESOptions{
		MaxGenerations: opts.MaxGenerations,
		PopulationSize: opts.PopulationSize,
		Sigma0:         opts.Sigma0,
		Bounds:         mapBounds(),
		Seed:           opts.Seed,
	}

	xStart := ExtractMAPParams(baseParams)
	bestActive, bestLoss := OptimizeCMAES(obj, xStart, cmaOpts)

	// If current base starts far from nominal priors, also run from [1, 1, 1, 1] prior mean
	xPrior := []float64{MAPParamSpecs[0].Prior, MAPParamSpecs[1].Prior, MAPParamSpecs[2].Prior, MAPParamSpecs[3].Prior}
	dist := 0.0
	for i := range xPrior {
		dist += math.Abs(xStart[i] - xPrior[i])
	}
	if dist > 0.05 {
		if opts.Seed != 0 {
			cmaOpts.Seed = opts.Seed + 1
		}
		priorActive, priorLoss := OptimizeCMAES(obj, xPrior, cmaOpts)
		if priorLoss < bestLoss {
			bestLoss = priorLoss
			bestActive = priorActive
		}
	}

	return ExpandMAPParams(DefaultStubbingtonParams(), bestActive), bestLoss
}

// OptimizeMAP4D fits the 4 orthogonal personal parameters using CMA-ES under Gaussian MAP priors.
func OptimizeMAP4D(weight float64, trainHistory []mpc.TimeStep, baseParams []float64, medicationDoses []MedicationDose, autoBasal bool, opts MAPOptimizeOptions) ([]float64, float64) {
	return optimizeMAP4DWithEval(baseParams, opts, func(full []float64) (float64, int) {
		return EvaluateStubbingtonReplayRMSE(weight, full, trainHistory, medicationDoses, autoBasal)
	})
}

// RunMultiWindowSystemIdPipeline fits the 4-parameter MAP subspace across curated multi-window
// events (e.g. pinned Case Studies) using a deterministic 2/3 train, 1/3 interleaved holdout split.
func RunMultiWindowSystemIdPipeline(
	weight float64,
	windows []CalibrationWindow,
	currentChampion []float64,
	medicationDoses []MedicationDose,
) (promoted bool, bestParams []float64, champRMSE float64, chalRMSE float64) {
	clampedChampion := ExpandMAPParams(DefaultStubbingtonParams(), ExtractMAPParams(currentChampion))
	if len(windows) < 6 {
		return false, clampedChampion, 0, 0
	}

	var trainWindows, evalWindows []CalibrationWindow
	var combinedTrain []mpc.TimeStep
	for i, win := range windows {
		if i%3 == 1 {
			evalWindows = append(evalWindows, win)
		} else {
			trainWindows = append(trainWindows, win)
			combinedTrain = append(combinedTrain, win.Eval...)
		}
	}
	if len(trainWindows) < 4 || len(evalWindows) < 2 {
		return false, clampedChampion, 0, 0
	}

	autoBasal := InferAutoBasalFromHistory(combinedTrain)
	log.Printf("[SystemID-MAP] Starting 4D CMA-ES multi-window fit (train=%d, eval=%d windows, autoBasal=%v)",
		len(trainWindows), len(evalWindows), autoBasal)

	challengerParams, trainMapObj := optimizeMAP4DWithEval(clampedChampion, DefaultMAPOptimizeOptions(), func(full []float64) (float64, int) {
		return EvaluateStubbingtonWindowsRMSE(weight, full, trainWindows, medicationDoses, autoBasal)
	})

	champRMSE, champObs := EvaluateStubbingtonWindowsRMSE(weight, clampedChampion, evalWindows, medicationDoses, autoBasal)
	chalRMSE, chalObs := EvaluateStubbingtonWindowsRMSE(weight, challengerParams, evalWindows, medicationDoses, autoBasal)

	log.Printf("[SystemID-MAP] Multi-window Holdout (obs=%d): Champion RMSE=%.2f | Challenger RMSE=%.2f (Train MAP=%.2f) | ISM=%.2f GER=%.2f EGP=%.2f Ktr=%.2f",
		chalObs, champRMSE, chalRMSE, trainMapObj,
		challengerParams[0], challengerParams[1], challengerParams[2], challengerParams[16])

	if chalObs > 0 && champObs > 0 && chalRMSE < champRMSE*0.98 && (champRMSE-chalRMSE) > 1.0 {
		log.Printf("[SystemID-MAP] PROMOTION! Challenger improved multi-window holdout RMSE %.2f -> %.2f", champRMSE, chalRMSE)
		return true, challengerParams, champRMSE, chalRMSE
	}

	log.Printf("[SystemID-MAP] Champion retained.")
	return false, clampedChampion, champRMSE, chalRMSE
}

// EmergentClinicalRatios translates calibrated Stubbington physiology multipliers
// into practical clinical dosing rules (CF and ICR) discovered directly from ODE rollout.
type EmergentClinicalRatios struct {
	DiscoveredCF  float64 `json:"discovered_cf"`   // mg/dL drop per 1U over 5h
	DiscoveredICR float64 `json:"discovered_icr"`  // grams carb covered by 1U over 5h
	PeakActionMin int     `json:"peak_action_min"` // minutes to peak insulin action (EffectiveX)
	ISM           float64 `json:"ism"`
	GER           float64 `json:"ger"`
	EGP           float64 `json:"egp"`
	Ktr           float64 `json:"ktr"`
}

// DiscoverEmergentClinicalRatios computes implied CF (from 250 mg/dL +/- 2U bolus)
// and ICR (binary search for dose returning 50g carb meal to 110 mg/dL over 5h).
func DiscoverEmergentClinicalRatios(weight float64, params []float64) EmergentClinicalRatios {
	if weight <= 0 {
		weight = 81.87
	}
	active4 := ExtractMAPParams(params)
	full := ExpandMAPParams(DefaultStubbingtonParams(), active4)
	scratch := solver.NewScratchBuffer(stubbington.NumStates)

	simCF := func(bolusU float64) (endBG float64, peakMin int) {
		m := stubbington.NewStubbingtonModel(weight, 110.0, 1.0, 360.0)
		m.ApplyTuning(full)
		m.EnableAutoBasal = false
		// Probe below RenalThreshold (200 mg/dL) so renal excretion does not confound insulin CF.
		m.InjectBG(195.0)
		if bolusU > 0 {
			m.AddInsulin(bolusU)
		}
		maxEffX := -1.0
		for min := 0; min < 300; min++ {
			next := solver.IntegrateFast(float64(min), m.GetStateVector(), 1.0, m.EquationsInto, scratch)
			m.SetStateVector(next)
			if min >= 5 {
				diag := m.GetDiagnostics()
				effX := (1.0-m.Params.FracSlow)*diag.X + m.Params.FracSlow*diag.Xs
				if effX > maxEffX {
					maxEffX = effX
					peakMin = min + 1
				}
			}
		}
		return m.GetBG(), peakMin
	}

	bg0, _ := simCF(0.0)
	bg1, peakMin := simCF(1.0)
	cf := bg0 - bg1
	if cf < 5.0 || math.IsNaN(cf) || math.IsInf(cf, 0) {
		cf = 5.0
	}
	if peakMin <= 0 {
		peakMin = 60
	}

	simMeal := func(doseU float64) float64 {
		m := stubbington.NewStubbingtonModel(weight, 110.0, 1.0, 360.0)
		m.ApplyTuning(full)
		m.EnableAutoBasal = false
		m.InjectBG(110.0)
		m.AddMeal(50.0, 10.0, 10.0, 15.0, 4.0, 55.0)
		m.AddInsulin(doseU)
		for min := 0; min < 300; min++ {
			next := solver.IntegrateFast(float64(min), m.GetStateVector(), 1.0, m.EquationsInto, scratch)
			m.SetStateVector(next)
		}
		return m.GetBG()
	}

	lo, hi := 0.5, 18.0
	for step := 0; step < 12; step++ {
		mid := 0.5 * (lo + hi)
		endBG := simMeal(mid)
		if endBG > 110.0 {
			lo = mid
		} else {
			hi = mid
		}
	}
	bestDose := 0.5 * (lo + hi)
	icr := 50.0 / bestDose
	if icr < 1.0 || math.IsNaN(icr) || math.IsInf(icr, 0) {
		icr = 1.0
	}

	return EmergentClinicalRatios{
		DiscoveredCF:  math.Round(cf*10.0) / 10.0,
		DiscoveredICR: math.Round(icr*10.0) / 10.0,
		PeakActionMin: peakMin,
		ISM:           math.Round(active4[0]*100.0) / 100.0,
		GER:           math.Round(active4[1]*100.0) / 100.0,
		EGP:           math.Round(active4[2]*100.0) / 100.0,
		Ktr:           math.Round(active4[3]*100.0) / 100.0,
	}
}
