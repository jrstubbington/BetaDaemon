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

// PreserveUntunedParams starts from DefaultStubbingtonParams and retains all
// valid untuned structural and metabolic slots from currentChampion so nightly
// Tier 1 runs never wipe Tier 2 / forcing parameters back to 1.0.
func PreserveUntunedParams(currentChampion []float64) []float64 {
	base := DefaultStubbingtonParams()
	positiveSlots := []int{0, 1, 2, 3, 6, 7, 9, 13, 16, 17}
	for _, idx := range positiveSlots {
		if idx < len(currentChampion) {
			v := currentChampion[idx]
			if !math.IsNaN(v) && !math.IsInf(v, 0) && v > 0 {
				base[idx] = v
			}
		}
	}
	nonNegSlots := []int{14, 18, 19, 20, 21, 22}
	for _, idx := range nonNegSlots {
		if idx < len(currentChampion) {
			v := currentChampion[idx]
			if !math.IsNaN(v) && !math.IsInf(v, 0) && v >= 0 {
				base[idx] = v
			}
		}
	}
	return base
}

// CommitDampingAlpha controls the step fraction moved from the previous
// champion toward a newly promoted Challenger during non-forced nightly runs.
const CommitDampingAlpha = 0.30

// ApplyCommitDamping blends only the specified active slots between champ and
// fitted via (1-alpha)*champ + alpha*fitted while preserving untuned slots
// verbatim and clamping blended slots to their spec bounds.
func ApplyCommitDamping(champ, fitted []float64, alpha float64, specs []MAPParamSpec) []float64 {
	out := PreserveUntunedParams(fitted)
	if len(champ) == 0 || alpha >= 1.0 {
		return out
	}
	if alpha < 0 {
		alpha = 0
	}
	if len(specs) == 0 {
		specs = Tier1MetabolicSpecs4D
	}
	champFull := PreserveUntunedParams(champ)
	for _, spec := range specs {
		blended := (1.0-alpha)*champFull[spec.Index] + alpha*out[spec.Index]
		if blended < spec.Min {
			blended = spec.Min
		} else if blended > spec.Max {
			blended = spec.Max
		}
		out[spec.Index] = blended
	}
	return out
}

// RunSystemIdPipeline runs the 4-parameter MAP Champion-Challenger parameter estimation
// using seeded CMA-ES on a chronological train/walk-forward holdout split.
func RunSystemIdPipeline(
	weight float64,
	fullHistory []mpc.TimeStep,
	currentChampion []float64,
	medicationDoses []MedicationDose,
) (promoted bool, newParams []float64, champRmse float64, chalRmse float64) {
	return runSystemIdPipeline(weight, fullHistory, currentChampion, medicationDoses, false, AutoBasalConfig{})
}

// RunSystemIdPipelineForce is RunSystemIdPipeline but always returns the fitted
// Challenger as promoted=true (the caller still applies physiological validity checks).
func RunSystemIdPipelineForce(
	weight float64,
	fullHistory []mpc.TimeStep,
	currentChampion []float64,
	medicationDoses []MedicationDose,
) (promoted bool, newParams []float64, champRmse float64, chalRmse float64) {
	return runSystemIdPipeline(weight, fullHistory, currentChampion, medicationDoses, true, AutoBasalConfig{})
}

// RunSystemIdPipelineWithConfig is RunSystemIdPipeline with explicit force flag and
// Omnipod 5 SmartAdjust AutoBasal settings.
func RunSystemIdPipelineWithConfig(
	weight float64,
	fullHistory []mpc.TimeStep,
	currentChampion []float64,
	medicationDoses []MedicationDose,
	force bool,
	autoBasalCfg AutoBasalConfig,
) (promoted bool, newParams []float64, champRmse float64, chalRmse float64) {
	return runSystemIdPipeline(weight, fullHistory, currentChampion, medicationDoses, force, autoBasalCfg)
}

// Promotion thresholds: a Challenger must beat the Champion's holdout RMSE by
// at least MinPromoteRelImprovement (fraction) OR MinPromoteAbsImprovement (mg/dL).
const (
	MinPromoteRelImprovement = 0.02
	MinPromoteAbsImprovement = 1.0

	// Auto-promotion guardrail bounds prevent noisy 5-day windows from promoting
	// runaway physiological multipliers unless explicitly forced by the user.
	AutoPromoteMinISM = 0.65
	AutoPromoteMaxISM = 1.45
	AutoPromoteMinEGP = 0.65
	AutoPromoteMaxEGP = 1.40

	AutoPromoteMaxCFRatio  = 1.75
	AutoPromoteMinCFRatio  = 0.50
	AutoPromoteMaxICRRatio = 2.00
	AutoPromoteMinICRRatio = 0.45

	// Clinical pre-commit safety gate thresholds run on the exact committed
	// parameter vector before promoting any non-forced Challenger.
	PreCommitMaxEquilDGp       = 1e-3
	PreCommitMaxEquilIOB       = 1e-3
	PreCommitMinPeakActionMin  = 48
	PreCommitMaxPeakActionMin  = 60
	PreCommitLateHypoManualMin = 62.0
	PreCommitLateHypoAutoMin   = 68.0
	PreCommitLateHypoDepMin    = 65.0

	// Tier 2 structural pre-commit Split/ExtWave MPC feasibility bounds
	// evaluated at neutral ISM=1.0, EGP=1.0 on the 70g fast-carb benchmark.
	PreCommitSplitAutoMin     = 8.0
	PreCommitSplitAutoMax     = 12.5
	PreCommitExtWaveMin       = 8.5
	PreCommitExtWaveMax       = 12.5
	PreCommitRelativeDoseBand = 0.35
)

// CheckClinicalPreCommitGate rejects parameter vectors that break fasting
// equilibrium, shift emergent insulin peak timing outside [48, 60] min, or
// breach synthetic patient-relative ICR LateHypo safety floors. Returns "" when acceptable.
func CheckClinicalPreCommitGate(params []float64, weight, basalRate float64) string {
	if weight <= 0 {
		weight = 81.87
	}
	if basalRate <= 0 {
		basalRate = 1.1
	}
	full := PreserveUntunedParams(params)

	// 1. Structural fasting equilibrium invariant (evaluated at neutral ISM=1.0, EGP=1.0
	// so calibrated EGP != 1.0 is not falsely blocked) plus full-vector finite dGp/dt & |IOB|.
	equilFull := PreserveUntunedParams(params)
	equilFull[0] = 1.0
	equilFull[2] = 1.0
	mEq := stubbington.NewStubbingtonModel(weight, 110.0, basalRate, 360.0)
	mEq.ApplyTuning(equilFull)
	dEq := mEq.Equations(0, mEq.GetStateVector())
	iobEq := mEq.ComputeIOB()
	if math.IsNaN(dEq[stubbington.StateGp]) || math.IsInf(dEq[stubbington.StateGp], 0) || math.Abs(dEq[stubbington.StateGp]) > PreCommitMaxEquilDGp {
		return fmt.Sprintf("fasting equilibrium drift |dGp/dt|=%.6f exceeds %.4f", math.Abs(dEq[stubbington.StateGp]), PreCommitMaxEquilDGp)
	}
	if math.IsNaN(iobEq) || math.IsInf(iobEq, 0) || math.Abs(iobEq) > PreCommitMaxEquilIOB {
		return fmt.Sprintf("fasting equilibrium drift |IOB|=%.6f exceeds %.4f", math.Abs(iobEq), PreCommitMaxEquilIOB)
	}
	mFull := stubbington.NewStubbingtonModel(weight, 110.0, basalRate, 360.0)
	mFull.ApplyTuning(full)
	dFull := mFull.Equations(0, mFull.GetStateVector())
	iobFull := mFull.ComputeIOB()
	if math.IsNaN(dFull[stubbington.StateGp]) || math.IsInf(dFull[stubbington.StateGp], 0) {
		return fmt.Sprintf("non-finite fasting dGp/dt=%v", dFull[stubbington.StateGp])
	}
	if math.IsNaN(iobFull) || math.IsInf(iobFull, 0) || math.Abs(iobFull) > PreCommitMaxEquilIOB {
		return fmt.Sprintf("fasting equilibrium drift |IOB|=%.6f exceeds %.4f", math.Abs(iobFull), PreCommitMaxEquilIOB)
	}

	// 2. Emergent PeakActionMin window [48, 60] min.
	ratios := DiscoverEmergentClinicalRatiosWithBasal(weight, basalRate, full)
	if ratios.PeakActionMin < PreCommitMinPeakActionMin || ratios.PeakActionMin > PreCommitMaxPeakActionMin {
		return fmt.Sprintf("discovered PeakActionMin %dm outside clinical gate [%d, %d]m",
			ratios.PeakActionMin, PreCommitMinPeakActionMin, PreCommitMaxPeakActionMin)
	}

	// 3. Synthetic patient-relative LateHypo safety floors (weight-scaled 70g fast-carb
	// @ 115 mg/dL, 6h). Un-confound bolus ICR discovery at EGP=1.0 so calibrated EGP != 1.0
	// does not distort the 5h meal bolus; neutral metabolic structural checks (ISM=1, EGP=1)
	// preserve the exact 10.7U (1.2076x) n=1 stress probe, while calibrated patients use
	// their own ICR-matched meal bolus (refCarbs / candidateICR).
	const (
		preCommitRefWeight  = 81.87
		preCommitRefICR     = 7.9
		preCommitRefStressU = 10.7
	)
	mealScale := weight / preCommitRefWeight
	refCarbs := 70.0 * mealScale
	refSugars := 34.0 * mealScale
	refFat := 4.0 * mealScale
	refProt := 4.0 * mealScale
	refFiber := 2.0 * mealScale

	egpNeutral := PreserveUntunedParams(params)
	egpNeutral[2] = 1.0
	icrRatios := DiscoverEmergentClinicalRatiosWithBasal(weight, basalRate, egpNeutral)
	candidateICR := icrRatios.DiscoveredICR
	if candidateICR <= 0 || math.IsNaN(candidateICR) || math.IsInf(candidateICR, 0) {
		candidateICR = preCommitRefICR
	}
	isNeutralMetabolic := math.Abs(full[0]-1.0) <= 1e-6 && math.Abs(full[2]-1.0) <= 1e-6
	stressDose := refCarbs / candidateICR
	if isNeutralMetabolic {
		stressDose = (preCommitRefStressU * mealScale) * (preCommitRefICR / candidateICR)
	}
	if stressDose < 2.0 {
		stressDose = 2.0
	} else if stressDose > 50.0 {
		stressDose = 50.0
	}

	scratch := solver.NewScratchBuffer(stubbington.NumStates)
	for _, tc := range []struct {
		name      string
		autoBasal bool
		initGlyc  float64
		floor     float64
	}{
		{name: "manual_basal", autoBasal: false, initGlyc: 900.0, floor: PreCommitLateHypoManualMin},
		{name: "autobasal_nominal", autoBasal: true, initGlyc: 900.0, floor: PreCommitLateHypoAutoMin},
		{name: "autobasal_depleted", autoBasal: true, initGlyc: 360.0, floor: PreCommitLateHypoDepMin},
	} {
		m := stubbington.NewStubbingtonModel(weight, 110.0, basalRate, 360.0)
		m.ApplyTuning(full)
		m.EnableAutoBasal = tc.autoBasal
		m.AutoBasalGain = 1.5
		m.State[stubbington.StateGlycogen] = tc.initGlyc
		m.InjectBG(115.0)
		m.AddMeal(refCarbs, refSugars, refFat, refProt, refFiber, 75.0)
		m.AddInsulin(stressDose)
		minBG := m.GetBG()
		for step := 1; step <= 360; step++ {
			next := solver.IntegrateFast(0, m.State, 1.0, m.EquationsInto, scratch)
			copy(m.State, next)
			m.AdvanceForcingClocks(1.0)
			m.CurrentTimeSinceMeal += 1.0
			if bg := m.GetBG(); bg < minBG {
				minBG = bg
			}
		}
		if math.IsNaN(minBG) || math.IsInf(minBG, 0) || minBG < tc.floor {
			return fmt.Sprintf("LateHypo (candidate %.1fU) %s nadir %.1f mg/dL below clinical floor %.1f mg/dL",
				stressDose, tc.name, minBG, tc.floor)
		}
	}
	return ""
}

// CheckTier2StructuralPreCommitGate runs the full clinical pre-commit gate
// (fasting equilibrium, PeakActionMin, patient-relative LateHypo) plus
// patient-relative Split/ExtWave MPC feasibility checks (±25% around the
// candidate patient's own discovered ICR bolus) before promoting Tier 2.
func CheckTier2StructuralPreCommitGate(params []float64, weight, basalRate float64) string {
	if weight <= 0 {
		weight = 81.87
	}
	if basalRate <= 0 {
		basalRate = 1.1
	}
	if reason := CheckClinicalPreCommitGate(params, weight, basalRate); reason != "" {
		return reason
	}

	full := PreserveUntunedParams(params)
	egpNeutral := PreserveUntunedParams(params)
	egpNeutral[2] = 1.0
	icrRatios := DiscoverEmergentClinicalRatiosWithBasal(weight, basalRate, egpNeutral)
	refICR := icrRatios.DiscoveredICR
	if refICR <= 0 || math.IsNaN(refICR) || math.IsInf(refICR, 0) {
		refICR = 7.9
	}
	refCF := icrRatios.DiscoveredCF
	if refCF <= 0 || math.IsNaN(refCF) || math.IsInf(refCF, 0) {
		refCF = 28.0
	}

	const (
		benchRefWeight = 81.87
		benchStartBG   = 115.0
		benchGI        = 75.0
		benchTarget    = 110.0
	)
	mealScale := weight / benchRefWeight
	benchCarbs := 70.0 * mealScale
	benchSugars := 34.0 * mealScale
	benchFat := 4.0 * mealScale
	benchProtein := 4.0 * mealScale
	benchFiber := 2.0 * mealScale

	refBolus := benchCarbs / refICR
	clinicalICR := refICR * (6.5 / 7.9)
	clinicalCF := refCF * (32.0 / 28.0)
	minDose := (1.0 - PreCommitRelativeDoseBand) * refBolus
	maxDose := (1.0 + PreCommitRelativeDoseBand) * refBolus
	maxBolus := math.Max(30.0, math.Min(60.0, refBolus*2.0))

	makeBenchModel := func(autoBasal bool) *stubbington.StubbingtonModel {
		m := stubbington.NewStubbingtonModel(weight, 110.0, basalRate, 360.0)
		m.ApplyTuning(full)
		m.EnableAutoBasal = autoBasal
		m.AutoBasalGain = 1.5
		m.InjectBG(benchStartBG)
		return m
	}

	splitCtx := &mpc.OptimizationContext{
		ActiveIOB:       0.0,
		AutoBasalActive: true,
		ClinicalICR:     clinicalICR,
		ClinicalCF:      clinicalCF,
		TargetBG:        benchTarget,
	}
	splitRes := mpc.OptimizeBolusSplitCMAESWithContext(
		makeBenchModel(true), nil, 600, maxBolus,
		benchCarbs, benchSugars, benchFat, benchProtein, benchFiber, benchGI,
		false, nil, splitCtx,
	)
	if splitRes.Feasibility != nil && splitRes.Feasibility.Infeasible {
		return fmt.Sprintf("Tier 2 Split(Auto) MPC infeasible: %s", splitRes.Feasibility.Reason)
	}
	if splitRes.TotalDose < minDose || splitRes.TotalDose > maxDose {
		return fmt.Sprintf("Tier 2 Split(Auto) dose %.1fU outside relative gate [%.1f, %.1f]U (ref %.1fU ±%.0f%%)",
			splitRes.TotalDose, minDose, maxDose, refBolus, 100*PreCommitRelativeDoseBand)
	}

	mwCtx := &mpc.OptimizationContext{
		ActiveIOB:       0.0,
		AutoBasalActive: false,
		ClinicalICR:     clinicalICR,
		ClinicalCF:      clinicalCF,
		TargetBG:        benchTarget,
	}
	mwRes := mpc.OptimizeBolusMultiWaveCMAESWithContext(
		makeBenchModel(false), nil, 600, maxBolus,
		benchCarbs, benchSugars, benchFat, benchProtein, benchFiber, benchGI,
		false, nil, mwCtx,
	)
	if mwRes.Feasibility != nil && mwRes.Feasibility.Infeasible {
		return fmt.Sprintf("Tier 2 ExtWave MPC infeasible: %s", mwRes.Feasibility.Reason)
	}
	if mwRes.TotalDose < minDose || mwRes.TotalDose > maxDose {
		return fmt.Sprintf("Tier 2 ExtWave dose %.1fU outside relative gate [%.1f, %.1f]U (ref %.1fU ±%.0f%%)",
			mwRes.TotalDose, minDose, maxDose, refBolus, 100*PreCommitRelativeDoseBand)
	}
	return ""
}

// CheckAutoPromotionGuardrail rejects non-forced Challengers whose key multipliers
// or discovered clinical ratios drift far outside clinical coherence. Returns ""
// when acceptable.
func CheckAutoPromotionGuardrail(params []float64, weight, basalRate, clinicalICR, clinicalCF float64) string {
	if len(params) < 3 {
		return "incomplete parameter vector"
	}
	ism := params[0]
	egp := params[2]
	if ism < AutoPromoteMinISM || ism > AutoPromoteMaxISM {
		return fmt.Sprintf("ISM %.2fx outside auto-promotion guardrail (%.2f-%.2fx)", ism, AutoPromoteMinISM, AutoPromoteMaxISM)
	}
	if egp < AutoPromoteMinEGP || egp > AutoPromoteMaxEGP {
		return fmt.Sprintf("EGP %.2fx outside auto-promotion guardrail (%.2f-%.2fx)", egp, AutoPromoteMinEGP, AutoPromoteMaxEGP)
	}
	if clinicalCF > 0 || clinicalICR > 0 {
		ratios := DiscoverEmergentClinicalRatiosWithBasal(weight, basalRate, params)
		if clinicalCF > 0 {
			ratio := ratios.DiscoveredCF / clinicalCF
			if ratio > AutoPromoteMaxCFRatio || ratio < AutoPromoteMinCFRatio {
				return fmt.Sprintf("discovered CF %.1f diverges from clinical CF %.1f (%.2fx, allowed %.2f-%.2fx)",
					ratios.DiscoveredCF, clinicalCF, ratio, AutoPromoteMinCFRatio, AutoPromoteMaxCFRatio)
			}
		}
		if clinicalICR > 0 {
			ratio := ratios.DiscoveredICR / clinicalICR
			if ratio > AutoPromoteMaxICRRatio || ratio < AutoPromoteMinICRRatio {
				return fmt.Sprintf("discovered ICR 1:%.1fg diverges from clinical ICR 1:%.1fg (%.2fx, allowed %.2f-%.2fx)",
					ratios.DiscoveredICR, clinicalICR, ratio, AutoPromoteMinICRRatio, AutoPromoteMaxICRRatio)
			}
		}
	}
	if reason := CheckClinicalPreCommitGate(params, weight, basalRate); reason != "" {
		return reason
	}
	return ""
}

// MaxPromoteRateMAERegression bounds acceptable 15-minute smoothed dG/dt MAE
// regression (mg/dL/min) when promoting a Challenger on out-of-sample CVRMSE.
const MaxPromoteRateMAERegression = 0.02

// ShouldPromote reports whether chalRMSE improves on champRMSE enough to promote.
func ShouldPromote(champRMSE, chalRMSE float64) bool {
	if math.IsNaN(champRMSE) || math.IsNaN(chalRMSE) || champRMSE <= 0 || chalRMSE <= 0 {
		return false
	}
	d := champRMSE - chalRMSE
	return d > 0 && (d >= champRMSE*MinPromoteRelImprovement || d >= MinPromoteAbsImprovement)
}

// ShouldPromoteWithRateGuard evaluates the promotion improvement threshold on
// out-of-sample CVRMSE (avoiding dilution from the 35*rateMAE additive term in
// composite CVScore) while enforcing rateMAE non-regression.
func ShouldPromoteWithRateGuard(champRMSE, chalRMSE, champRateMAE, chalRateMAE float64) bool {
	if !ShouldPromote(champRMSE, chalRMSE) {
		return false
	}
	if math.IsNaN(champRateMAE) || math.IsInf(champRateMAE, 0) ||
		math.IsNaN(chalRateMAE) || math.IsInf(chalRateMAE, 0) {
		return false
	}
	return chalRateMAE <= champRateMAE+MaxPromoteRateMAERegression+1e-12
}

// PromotionShortfallReason explains why a Challenger did not clear the RMSE gate.
func PromotionShortfallReason(champRMSE, chalRMSE float64) string {
	d := champRMSE - chalRMSE
	pct := 0.0
	if champRMSE > 0 {
		pct = 100 * d / champRMSE
	}
	return fmt.Sprintf("RMSE improvement %.1f%% (%.2f mg/dL) below required %.0f%% or %.1f mg/dL",
		pct, d, MinPromoteRelImprovement*100, MinPromoteAbsImprovement)
}

func runSystemIdPipeline(
	weight float64,
	fullHistory []mpc.TimeStep,
	currentChampion []float64,
	medicationDoses []MedicationDose,
	force bool,
	autoBasalCfg AutoBasalConfig,
) (promoted bool, newParams []float64, champRmse float64, chalRmse float64) {
	clampedChampion := ExpandMAPParamsWithSpecs(PreserveUntunedParams(currentChampion), ExtractMAPParamsWithSpecs(currentChampion, Tier1MetabolicSpecs[:]), Tier1MetabolicSpecs[:])

	if len(fullHistory) < 48 {
		log.Printf("[SystemID] Not enough history for walk-forward fit. Expected >= 48 steps, got %d", len(fullHistory))
		return false, clampedChampion, 0, 0
	}

	// Chronological walk-forward split: 75% train / 25% unseen holdout
	splitIdx := (len(fullHistory) * 3) / 4
	if splitIdx < 24 || len(fullHistory)-splitIdx < 12 {
		return false, clampedChampion, 0, 0
	}
	trainHistory := fullHistory[:splitIdx]
	evalHistory := fullHistory[splitIdx:]

	autoBasal := InferAutoBasalFromHistory(fullHistory)
	log.Printf("[SystemID-MAP] Starting Tier-1 2D CMA-ES fit (train=%d, eval=%d steps, autoBasal=%v)",
		len(trainHistory), len(evalHistory), autoBasal)

	challengerParams, trainMapObj := OptimizeMAPTier1WithConfig(
		weight, trainHistory, clampedChampion, medicationDoses, autoBasal, DefaultMAPOptimizeOptions(), autoBasalCfg,
	)

	var champObs, chalObs int
	champRmse, champObs = EvaluateStubbingtonReplayRMSEWithConfig(weight, clampedChampion, evalHistory, medicationDoses, autoBasal, autoBasalCfg)
	chalRmse, chalObs = EvaluateStubbingtonReplayRMSEWithConfig(weight, challengerParams, evalHistory, medicationDoses, autoBasal, autoBasalCfg)

	log.Printf("[SystemID-MAP] Holdout (obs=%d): Champion RMSE=%.2f | Challenger RMSE=%.2f (Train MAP=%.2f) | ISM=%.2f GER=%.2f EGP=%.2f Ktr=%.2f",
		chalObs, champRmse, chalRmse, trainMapObj,
		challengerParams[0], challengerParams[1], challengerParams[2], challengerParams[16])

	// Promote when unseen walk-forward holdout RMSE improves by >=2% or >=1.0 mg/dL (or forced).
	if chalObs > 0 && champObs > 0 && (force || ShouldPromote(champRmse, chalRmse)) {
		log.Printf("[SystemID-MAP] PROMOTION! Challenger improved unseen holdout RMSE %.2f -> %.2f", champRmse, chalRmse)
		return true, challengerParams, champRmse, chalRmse
	}

	log.Printf("[SystemID-MAP] Champion retained.")
	return false, clampedChampion, champRmse, chalRmse
}

// Keep rest of champion diagnostics compiled without unused warning until removed.
var _ = solver.Integrate


// runDiagnosticTrace runs the winning params through the first meal case study
// and prints the glucose/insulin budget at each step to identify peak suppressors.
func runDiagnosticTrace(weight float64, params []float64, history []mpc.TimeStep, medicationDoses []MedicationDose) {
	studies := extractCaseStudies(history)

	// Find first meal study
	var mealStudy *CaseStudy
	for i := range studies {
		if studies[i].Type == "Meal" {
			mealStudy = &studies[i]
			break
		}
	}
	if mealStudy == nil {
		log.Println("[Diagnostic] No meal case studies found")
		return
	}

	contextWindow := mealStudy.ContextWindow
	evalWindow := mealStudy.EvalWindow

	trueFastingAnchor := 110.0
	basalRate := contextWindow[0].BasalRateUHr
	initialTimeSinceMeal := contextWindow[0].TimeSinceMeal

	m := stubbington.NewStubbingtonModel(weight, trueFastingAnchor, basalRate, initialTimeSinceMeal)
	m.ApplyTuning(params)
	m.InjectBG(contextWindow[0].BGError)

	// Burn-in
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

		// Inject medication doses during burn-in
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
					log.Printf("[Diagnostic] Injected %.0fmg %s at step %s",
						medicationDoses[medDoseIdx].DoseMg, medicationDoses[medDoseIdx].Medication, step.Timestamp)
					medDoseIdx++
				} else {
					break
				}
			}
		}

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

	log.Println("[Diagnostic] === MEAL WINDOW GLUCOSE BUDGET ===")
	log.Println("[Diagnostic] t(min) | Actual | Pred  | Ra    | EGP   | Uid   | NIMGU | NHGU  | X     | Xs    | XRecep| Qsto  | Qgut  | Carbs | Bolus | Glycog")

	maxSteps := len(evalWindow)

	for i := 0; i < maxSteps; i++ {
		step := evalWindow[i]
		m.SetBasalRate(step.BasalRateUHr)
		m.SetTimeSinceMeal(step.TimeSinceMeal)

		// Propagate wall-clock hour for circadian modifiers
		var stepTime time.Time
		if ts, err := time.Parse(time.RFC3339, step.Timestamp); err == nil {
			stepTime = ts
			wallHour := float64(ts.Hour()) + float64(ts.Minute())/60.0
			m.SetWallClockHour(wallHour)
		}

		// Inject medication doses during eval trace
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
					log.Printf("[Diagnostic] Injected %.0fmg %s at eval step %d",
						medicationDoses[medDoseIdx].DoseMg, medicationDoses[medDoseIdx].Medication, (i+1)*5)
					medDoseIdx++
				} else {
					break
				}
			}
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
			m.AdvanceForcingClocks(dt)
		}

		diag := m.GetDiagnostics()
		actual := step.BGError
		log.Printf("[Diagnostic] %3d    | %5.1f  | %5.1f | %5.2f | %5.2f | %5.2f | %5.3f | %5.2f | %5.1f | %5.1f | %5.2f | %5.0f  | %5.0f  | %4.1f  | %4.1f  | %6.0f",
			(i+1)*5, actual, diag.BG, diag.Ra, diag.EGP, diag.Uid, diag.NIMGU, diag.NHGU,
			diag.X, diag.Xs, diag.XReceptor, diag.Qsto, diag.Qgut,
			step.CarbsG, step.ActiveInsulin, diag.Glycogen)
	}

	log.Println("[Diagnostic] === END MEAL WINDOW ===")
	log.Printf("[Diagnostic] Model params: VmxMuscle=%.4f (ISM=%.2f), VmxAdipose=%.4f, KReceptor=%.4f (IAS=%.2f), KGlut4=%.4f, VG=%.3f, KmMuscle=%.1f, SympGain=%.3f, VmaxGlyc=%.2f, VmaxGNG=%.2f, Glycogen=%.0f, F=%.3f, BaseKabs=%.4f, KtrMult=%.2f, RenalThresh=%.1f",
		m.Disposal.VmxMuscle, m.Params.ISM, m.Disposal.VmxAdipose, m.Disposal.KReceptor, m.Params.IAS, m.Disposal.KGlut4, m.Params.VG, m.Disposal.KmMuscle, m.SympGain, m.Liver.VmaxGlycogenolysis, m.Liver.VmaxGNG, m.State[stubbington.StateGlycogen], m.Params.F, m.Params.BaseKabs, m.Params.KtrMultiplier, m.Params.RenalThreshold)
	fmt.Println() // blank line for readability
}
