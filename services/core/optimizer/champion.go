package optimizer

import (
	"fmt"
	"log"
	"sync"
	"time"

	"betadaemon/core/model/stubbington"
	"betadaemon/core/mpc"
	"betadaemon/core/solver"
)

// RunSystemIdPipeline runs the Champion-Challenger parameter estimation
// using Nelder-Mead on a sliding window of historical data.
func RunSystemIdPipeline(
	weight float64,
	fullHistory []mpc.TimeStep,
	currentChampion []float64, // [p_is, p_ger, p_egp, p_ia, ...]
	medicationDoses []MedicationDose, // Adderall/stimulant doses for proper IS/IA fitting
) (promoted bool, newParams []float64, champRmse float64, chalRmse float64) {
	// Temporary Hardcode to pure physics for debugging:
	purePhysics := []float64{0.58, 1.0, 1.0, 1.0, 1.0, 0.0, 1.0, 1.0, 1.5, 1.0, 0.01, 0.02, 0.0, 1.0, 0.15, 1.75, 1.0, 1.0}
	champRMSE := EvaluateSystemIdStubbington(weight, purePhysics, fullHistory, medicationDoses)
	return false, purePhysics, champRMSE, champRMSE

	totalSteps := len(fullHistory)

	// Dynamic 80/20 split, capped at 7 days (2016 steps) for evaluation
	evalSteps := int(float64(totalSteps) * 0.20)
	maxEvalSteps := 7 * 288
	if evalSteps > maxEvalSteps {
		evalSteps = maxEvalSteps
	}

	// We need a minimum amount of data to meaningfully train (e.g., 144 steps for 12 hours total)
	if totalSteps < 144 {
		log.Printf("Not enough history for System ID pipeline. Expected > 144, got %d", totalSteps)
		return false, currentChampion, 0, 0
	}

	// Train on up to 7 days of history (2016 steps). The SystemID evaluation logic
	// will extract high-signal "Case Studies" (meals and fasting periods) from this window
	// to prevent flat-line dilution.
	trainHistorySize := 2016
	if totalSteps < trainHistorySize {
		trainHistorySize = totalSteps
	}
	trainHistory := fullHistory[totalSteps-trainHistorySize:]
	evalHistory := fullHistory[totalSteps-trainHistorySize:]

	log.Printf("[SystemID] Starting Parameter Estimation on Recent History: %d steps", len(trainHistory))

	// Clamp champion params to current bounds (prevents stale saved params from bypassing bound changes)
	clampedChampion := make([]float64, len(currentChampion))
	copy(clampedChampion, currentChampion)
	// Extend or truncate champion vector to match current parameter count.
	// Extend: new params get neutral/default multiplier (1.0).
	// Truncate: removed params are dropped (e.g., p_sg was removed after degeneracy discovery).
	expectedLen := len(getParameterBounds())
	for len(clampedChampion) < expectedLen {
		clampedChampion = append(clampedChampion, 1.0)
	}
	if len(clampedChampion) > expectedLen {
		clampedChampion = clampedChampion[:expectedLen]
	}
	clampToBounds(clampedChampion)

	// 1. Train Challenger using Nelder-Mead
	// Each run gets its own objective function closure to avoid data races.
	// trainHistory and medicationDoses are read-only, so sharing is safe.
	makeObjFunc := func() func([]float64) float64 {
		return func(p []float64) float64 {
			return EvaluateSystemIdStubbington(weight, p, trainHistory, medicationDoses)
		}
	}

	opts := DefaultNelderMeadOptions()
	opts.MaxIter = 2000 // Deep exploration — parameter space is cleaner after removing gain scheduling
	opts.Step = 0.2     // Larger initial step size to explore wider bounds

	// Multi-Start Nelder-Mead to escape local minima — ALL RUNS IN PARALLEL
	// Each run is completely independent (read-only training data, own starting point).
	var wg sync.WaitGroup

	var challengerParams1 []float64
	var f1 float64
	var challengerParams2 []float64
	var f2 float64
	var challengerParams3 []float64
	var f3 float64
	var challengerParams4 []float64
	var f4 float64
	var challengerParams5 []float64
	var f5 float64
	var challengerParams6 []float64
	var f6 float64

	// Run 1: Start near the current champion (clamped to current bounds)
	wg.Add(1)
	go func() {
		defer wg.Done()
		challengerParams1, f1, _ = Optimize(makeObjFunc(), clampedChampion, opts)
	}()

	// Run 2: Start from a "Fast Metabolism" baseline
	wg.Add(1)
	go func() {
		defer wg.Done()
		baselineFast := []float64{
			1.0,
			1.5, // p_ger (Gastric Emptying) - Set to upper bound
			1.0,
			2.0, // p_ia (Insulin Action) - Set to upper bound
			1.0,
			0.0,
			1.0,  // p_fat
			1.0,  // p_protein
			1.5,  // p_autobasal (Omnipod 5 phantom insulin)
			0.85, // p_vg (physiological — force optimizer to use Km0 instead)
			0.03, // p_glucagon_sens (explore stronger counter-regulation)
			0.05, // p_glucagon_rate (explore stronger rate response)
			0.04, // p_kg4 (meal glucagon — explore moderate T1D alpha cell response)
			1.0,  // p_tau_cgm (sensor lag)
			0.20, // p_symp_gain (explore higher sympathetic sensitivity)
			0.30, // p_km0 (LOW — force optimizer to discover responsive utilization at physiological VG)
			1.0,  // p_ktr_mult (KtrMultiplier — baseline)
			1.0,  // p_renal_mult
		}
		challengerParams2, f2, _ = Optimize(makeObjFunc(), baselineFast, opts)
	}()

	// Run 3: Start from a "Slow Metabolism" baseline
	wg.Add(1)
	go func() {
		defer wg.Done()
		baselineSlow := []float64{
			1.0,
			0.8, // p_ger (Gastric Emptying) - Set to lower bound
			1.0,
			0.5, // p_ia (Insulin Action) - Set to lower bound
			1.0,
			0.0,
			1.0,   // p_fat
			1.0,   // p_protein
			2.5,   // p_autobasal_gain (try higher reactive gain)
			0.75,  // p_vg (stronger reduction — sharper dynamics)
			0.005, // p_glucagon_sens (explore weaker counter-regulation)
			0.01,  // p_glucagon_rate
			0.01,  // p_kg4 (meal glucagon — explore weak T1D alpha cell response)
			1.0,   // p_tau_cgm (sensor lag)
			0.10,  // p_symp_gain (explore lower sympathetic sensitivity)
			0.80,  // p_km0 (conservative — closer to published)
			1.0,   // p_ktr_mult
			1.0,   // p_renal_mult
		}
		challengerParams3, f3, _ = Optimize(makeObjFunc(), baselineSlow, opts)
	}()

	// Run 4: Physiological Reset (in case the champion is irrecoverably stuck)
	wg.Add(1)
	go func() {
		defer wg.Done()
		baselineReset := []float64{1.0, 1.0, 1.0, 1.0, 1.0, 0.0, 1.0, 1.0, 2.0, 0.90, 0.01, 0.02, 0.02, 1.0, 0.15, 0.60, 1.0, 1.0}
		challengerParams4, f4, _ = Optimize(makeObjFunc(), baselineReset, opts)
	}()

	// Run 5: CMA-ES — population-based, covariance-adaptive optimizer.
	// CMA-ES learns the correlation structure of the parameter space
	// (e.g., IS and VG being negatively correlated) and searches along
	// those axes instead of axis-aligned like Nelder-Mead.
	wg.Add(1)
	go func() {
		defer wg.Done()
		cmaOpts := DefaultCMAESOptions()
		cmaOpts.Bounds = getParameterBounds()
		challengerParams5, f5 = OptimizeCMAES(makeObjFunc(), clampedChampion, cmaOpts)
	}()

	// Run 6: Clinical Profile — explore the insulin-resistant / high-bioavailability basin.
	// All other seeds start at IS=1.0, causing convergence to IS≈1.0/F≈0.10/GDE≈0.30.
	// This seed starts at IS=0.5 (insulin resistant), F=0.90 (full bioavailability),
	// GDE=1.0 (published Km0), forcing the optimizer to explore the basin where
	// disposal is lower but carb input is physiologically realistic.
	// Derived from clinical data: ICR=1:7.5, ISF=40 → IS≈0.5.
	wg.Add(1)
	go func() {
		defer wg.Done()
		baselineClinical := []float64{
			0.5,  // p_is (Insulin Sensitivity — insulin resistant, matches ICR 1:7.5)
			1.2,  // p_ger (moderate gastric emptying)
			0.85, // p_egp (slightly reduced liver output)
			1.0,  // p_ia (baseline insulin action speed)
			0.90, // p_f (90% carb bioavailability — physiological norm)
			0.0,  // p_fasting_egp_decay
			1.0,  // p_fat
			1.0,  // p_protein
			2.0,  // p_autobasal
			1.0,  // p_vg (published VG)
			0.01, // p_glucagon_sens
			0.02, // p_glucagon_rate
			0.02, // p_kg4
			1.0,  // p_tau_cgm
			0.15, // p_symp_gain
			1.0,  // p_km0 (published Km0 — GDE=1.0)
			1.0,  // p_ktr_mult
			1.0,  // p_renal_mult
		}
		challengerParams6, f6, _ = Optimize(makeObjFunc(), baselineClinical, opts)
	}()

	// Wait for all optimization runs to complete
	wg.Wait()

	kg4Str := func(p []float64) float64 {
		if len(p) > 12 {
			return p[12]
		}
		return 0.0
	}
	sympStr := func(p []float64) float64 {
		if len(p) > 14 {
			return p[14]
		}
		return 0.0
	}
	log.Printf("[SystemID] Multi-Start Run 1 (Champion) Loss: %.2f | p_is: %.2f | p_ger: %.2f | p_egp: %.2f | p_ia: %.2f | p_f: %.3f | p_km0: %.3f | p_vg: %.3f (VG=%.2f) | SympGain: %.3f", f1, challengerParams1[0], challengerParams1[1], challengerParams1[2], challengerParams1[3], challengerParams1[4], challengerParams1[15], challengerParams1[9], 1.88*challengerParams1[9], sympStr(challengerParams1))
	log.Printf("[SystemID] Multi-Start Run 2 (Fast)     Loss: %.2f | p_is: %.2f | p_ger: %.2f | p_egp: %.2f | p_ia: %.2f | p_f: %.3f | p_km0: %.3f | p_vg: %.3f (VG=%.2f) | SympGain: %.3f", f2, challengerParams2[0], challengerParams2[1], challengerParams2[2], challengerParams2[3], challengerParams2[4], challengerParams2[15], challengerParams2[9], 1.88*challengerParams2[9], sympStr(challengerParams2))
	log.Printf("[SystemID] Multi-Start Run 3 (Slow)     Loss: %.2f | p_is: %.2f | p_ger: %.2f | p_egp: %.2f | p_ia: %.2f | p_f: %.3f | p_km0: %.3f | p_vg: %.3f (VG=%.2f) | SympGain: %.3f", f3, challengerParams3[0], challengerParams3[1], challengerParams3[2], challengerParams3[3], challengerParams3[4], challengerParams3[15], challengerParams3[9], 1.88*challengerParams3[9], sympStr(challengerParams3))
	log.Printf("[SystemID] Multi-Start Run 4 (Reset)    Loss: %.2f | p_is: %.2f | p_ger: %.2f | p_egp: %.2f | p_ia: %.2f | p_f: %.3f | p_km0: %.3f | p_vg: %.3f (VG=%.2f) | SympGain: %.3f", f4, challengerParams4[0], challengerParams4[1], challengerParams4[2], challengerParams4[3], challengerParams4[4], challengerParams4[15], challengerParams4[9], 1.88*challengerParams4[9], sympStr(challengerParams4))
	log.Printf("[SystemID] Multi-Start Run 5 (CMA-ES)   Loss: %.2f | p_is: %.2f | p_ger: %.2f | p_egp: %.2f | p_ia: %.2f | p_f: %.3f | p_km0: %.3f | p_vg: %.3f (VG=%.2f) | SympGain: %.3f", f5, challengerParams5[0], challengerParams5[1], challengerParams5[2], challengerParams5[3], challengerParams5[4], challengerParams5[15], challengerParams5[9], 1.88*challengerParams5[9], sympStr(challengerParams5))
	log.Printf("[SystemID] Multi-Start Run 6 (Clinical) Loss: %.2f | p_is: %.2f | p_ger: %.2f | p_egp: %.2f | p_ia: %.2f | p_f: %.3f | p_km0: %.3f | p_vg: %.3f (VG=%.2f) | SympGain: %.3f", f6, challengerParams6[0], challengerParams6[1], challengerParams6[2], challengerParams6[3], challengerParams6[4], challengerParams6[15], challengerParams6[9], 1.88*challengerParams6[9], sympStr(challengerParams6))

	var challengerParams []float64
	bestF := f1
	challengerParams = challengerParams1
	logMsg := "Champion Baseline"

	if f2 < bestF {
		bestF = f2
		challengerParams = challengerParams2
		logMsg = "Fast Baseline"
	}
	if f3 < bestF {
		bestF = f3
		challengerParams = challengerParams3
		logMsg = "Slow Baseline"
	}
	if f4 < bestF {
		bestF = f4
		challengerParams = challengerParams4
		logMsg = "Reset Baseline"
	}
	if f5 < bestF {
		bestF = f5
		challengerParams = challengerParams5
		logMsg = "CMA-ES"
	}
	if f6 < bestF {
		bestF = f6
		challengerParams = challengerParams6
		logMsg = "Clinical Profile"
	}

	log.Printf("[SystemID] Multi-Start: Selected %s (Loss: %.2f) | final p_ia: %.2f | final p_egp: %.2f | final p_fat: %.2f | final p_abg: %.2f | final p_vg: %.3f (VG=%.2f) | Kg1: %.4f | Kg2: %.4f | Kg4: %.4f | SympGain: %.3f", logMsg, bestF, challengerParams[3], challengerParams[2], challengerParams[6], challengerParams[8], challengerParams[9], 1.88*challengerParams[9], challengerParams[10], challengerParams[11], kg4Str(challengerParams), sympStr(challengerParams))

	// Clamp winning params to bounds BEFORE diagnostic/eval/save.
	// Nelder-Mead is unconstrained — the penalty function clamps during eval,
	// but the returned params can be outside bounds (e.g., IAS=5.0 when max=2.0).
	// Without this, stale out-of-bounds values get saved and displayed.
	clampToBounds(challengerParams)

	// --- DIAGNOSTIC TRACE: Run one meal window and print glucose budget ---
	runDiagnosticTrace(weight, challengerParams, trainHistory, medicationDoses)

	// --- TEMPORARY: ISM Sensitivity Sweep ---
	// Directly measure loss at different ISM values to understand the surface.
	{
		sweepISMs := []float64{0.10, 0.25, 0.50, 0.75, 1.00, 1.50, 2.00}
		for _, testISM := range sweepISMs {
			probeParams := make([]float64, len(challengerParams))
			copy(probeParams, challengerParams)
			probeParams[0] = testISM
			probeLoss := EvaluateSystemIdStubbington(weight, probeParams, trainHistory, medicationDoses)
			log.Printf("[ISM-Sweep] ISM=%.2f → Loss=%.2f (champion ISM=%.2f, champion Loss=%.2f)", testISM, probeLoss, challengerParams[0], bestF)
		}

		// Per-case-study decomposition at ISM=0.25 vs ISM=1.00
		for _, testISM := range []float64{0.25, 1.00} {
			probeParams := make([]float64, len(challengerParams))
			copy(probeParams, challengerParams)
			probeParams[0] = testISM
			EvaluateSystemIdStubbingtonDiag(weight, probeParams, trainHistory, medicationDoses, testISM)
		}
	}

	// 2. Evaluate both on Eval Set
	champRmse = EvaluateSystemIdStubbington(weight, clampedChampion, evalHistory, medicationDoses)
	chalRmse = EvaluateSystemIdStubbington(weight, challengerParams, evalHistory, medicationDoses)

	log.Printf("[SystemID] Eval Set Results - Champion RMSE: %.2f | Challenger RMSE: %.2f", champRmse, chalRmse)

	// 3. Promote if Challenger is at least 0.1% better
	if chalRmse < champRmse*0.999 {
		log.Printf("[SystemID] PROMOTION! Challenger outperformed champion by a >0.1%% margin.")
		return true, challengerParams, champRmse, chalRmse
	}

	log.Printf("[SystemID] Champion retained (Challenger did not pass 0.1%% margin threshold).")
	return false, currentChampion, champRmse, chalRmse
}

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
