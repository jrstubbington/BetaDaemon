package mpc

import (
	"fmt"
	"math"
	"runtime"
	"sort"
	"strings"
	"sync"

	"betadaemon/core/model/stubbington"
	"betadaemon/core/optimizer/cmaes"
	"betadaemon/core/solver"
)

// EnsembleMember pairs a cloned metabolic model from the EnKF posterior with its
// meal carbohydrate scaling factor and optional meal-start timing jitter (minutes;
// positive = meal arrives late) for stochastic MPC rollout.
type EnsembleMember struct {
	Model              solver.Model
	CarbScale          float64
	MealDelayJitterMin int
}

// OptimizationContext supplies posterior ensemble uncertainty, IOB, BG trend,
// staleness, and observation mode to CMA-ES for risk-aware dosing and pre-bolusing.
type OptimizationContext struct {
	Ensemble           []EnsembleMember // Optional stratified EnKF subset; nil => deterministic physModel
	EstLowBG           float64          // 10th-percentile posterior BG (0 = unknown)
	ActiveIOB          float64          // Active IOB in Units (max of clinical & ODE)
	BGSlopeMgDlMin     float64          // Recent/projected BG slope (mg/dL/min)
	MinutesSinceLastBG float64          // Age of last BG reading (min)
	UsePlasmaBG        bool             // Evaluate plasma BG (fingerstick mode)
	CVaRLambda         float64          // Tail hypo CVaR weight (<=0 defaults to 0.65)
}

// CMAESBolusResult holds the optimal dosing schedule and evaluation telemetry
// returned by the CMA-ES bolus solvers.
type CMAESBolusResult struct {
	Schedule    DoseSchedule
	Plan        BolusPlan
	Trajectory  []float64
	RawCost     float64 // Unpenalized EvaluateCost over horizonMin
	SearchCost  float64 // Penalized objective minimized by CMA-ES
	TotalDose   float64
	Breakdown   string
	Metrics     ConfidenceMetrics
	Evaluations int
}

type evaluatedCandidate struct {
	imm   float64
	del   float64
	total float64
	cost  float64
}

func computeScheduleConfidenceMetrics(evals []evaluatedCandidate, bestCost float64, fallback BolusPlan) ConfidenceMetrics {
	if len(evals) == 0 {
		total := fallback.ImmediateUnits + fallback.DelayedUnits
		return ConfidenceMetrics{
			MinTotalDose:     total,
			MaxTotalDose:     total,
			MinImmediateDose: fallback.ImmediateUnits,
			MaxImmediateDose: fallback.ImmediateUnits,
			MinDelayedDose:   fallback.DelayedUnits,
			MaxDelayedDose:   fallback.DelayedUnits,
		}
	}

	threshold := bestCost * 1.05
	if threshold <= 0 {
		threshold = bestCost + 100.0
	}

	minTot, maxTot := math.MaxFloat64, -math.MaxFloat64
	minImm, maxImm := math.MaxFloat64, -math.MaxFloat64
	minDel, maxDel := math.MaxFloat64, -math.MaxFloat64
	matched := 0

	for _, e := range evals {
		if e.cost <= threshold {
			matched++
			if e.total < minTot {
				minTot = e.total
			}
			if e.total > maxTot {
				maxTot = e.total
			}
			if e.imm < minImm {
				minImm = e.imm
			}
			if e.imm > maxImm {
				maxImm = e.imm
			}
			if e.del < minDel {
				minDel = e.del
			}
			if e.del > maxDel {
				maxDel = e.del
			}
		}
	}

	if matched == 0 {
		total := fallback.ImmediateUnits + fallback.DelayedUnits
		return ConfidenceMetrics{
			MinTotalDose:     total,
			MaxTotalDose:     total,
			MinImmediateDose: fallback.ImmediateUnits,
			MaxImmediateDose: fallback.ImmediateUnits,
			MinDelayedDose:   fallback.DelayedUnits,
			MaxDelayedDose:   fallback.DelayedUnits,
		}
	}

	fallbackTot := fallback.ImmediateUnits + fallback.DelayedUnits
	if fallbackTot < minTot {
		minTot = fallbackTot
	}
	if fallbackTot > maxTot {
		maxTot = fallbackTot
	}
	if fallback.ImmediateUnits < minImm {
		minImm = fallback.ImmediateUnits
	}
	if fallback.ImmediateUnits > maxImm {
		maxImm = fallback.ImmediateUnits
	}
	if fallback.DelayedUnits < minDel {
		minDel = fallback.DelayedUnits
	}
	if fallback.DelayedUnits > maxDel {
		maxDel = fallback.DelayedUnits
	}

	return ConfidenceMetrics{
		MinTotalDose:     minTot,
		MaxTotalDose:     maxTot,
		MinImmediateDose: minImm,
		MaxImmediateDose: maxImm,
		MinDelayedDose:   minDel,
		MaxDelayedDose:   maxDel,
	}
}

func minEvalCost(evals []evaluatedCandidate, fallback float64) float64 {
	if len(evals) == 0 {
		return fallback
	}
	best := math.MaxFloat64
	for _, e := range evals {
		if e.cost < best {
			best = e.cost
		}
	}
	if best == math.MaxFloat64 {
		return fallback
	}
	return best
}

func startingBGForContext(physModel solver.Model, optCtx *OptimizationContext) (startBG, effectiveStartBG float64) {
	startBG = physModel.GetBG()
	if optCtx != nil && optCtx.UsePlasmaBG {
		if sm, ok := physModel.(*stubbington.StubbingtonModel); ok {
			startBG = sm.GetPlasmaBG()
		}
	}
	effectiveStartBG = startBG
	if optCtx != nil && optCtx.EstLowBG > 0 && optCtx.EstLowBG < effectiveStartBG {
		effectiveStartBG = optCtx.EstLowBG
	}
	return startBG, effectiveStartBG
}

func evaluateEarlyZeroNadir(
	physModel solver.Model,
	background *FutureSchedule,
	mealCarbsG, mealSugarsG, mealFatG, mealProteinG, mealFiberG, mealGlycemicIndex float64,
	optCtx *OptimizationContext,
) float64 {
	const earlyHorizonMin = 45
	hasMeal := mealCarbsG > 0 || mealFatG > 0 || mealProteinG > 0
	rollout := PredictScheduleFast
	if optCtx != nil && optCtx.UsePlasmaBG {
		rollout = PredictScheduleFastPlasma
	}
	scratch := solver.NewScratchBuffer(len(physModel.GetStateVector()))
	zeroSched := DoseSchedule{Background: background}
	traj := rollout(
		physModel.Clone(), zeroSched, earlyHorizonMin,
		mealCarbsG, mealSugarsG, mealFatG, mealProteinG, mealFiberG, mealGlycemicIndex, scratch,
	)
	minBG := math.MaxFloat64
	for _, bg := range traj {
		if bg < minBG {
			minBG = bg
		}
	}
	if optCtx != nil && len(optCtx.Ensemble) > 0 && optCtx.Ensemble[0].Model != nil {
		mem := optCtx.Ensemble[0]
		cScale := mem.CarbScale
		if cScale <= 0 {
			cScale = 1.0
		}
		memSched := zeroSched
		if background != nil && !background.IsEmpty() {
			memSched.Background = background.CloneWithCarbScale(cScale)
		}
		if hasMeal && mem.MealDelayJitterMin != 0 {
			memSched = memSched.WithMealDelay(mem.MealDelayJitterMin)
		}
		memTraj := rollout(
			mem.Model.Clone(), memSched, earlyHorizonMin,
			mealCarbsG*cScale, mealSugarsG*cScale, mealFatG*cScale, mealProteinG*cScale, mealFiberG*cScale, mealGlycemicIndex, scratch,
		)
		for _, bg := range memTraj {
			if bg < minBG {
				minBG = bg
			}
		}
	}
	if minBG == math.MaxFloat64 {
		minBG = physModel.GetBG()
	}
	return minBG
}

// BucketTimes defines the 11 half-hourly MPC dosing slots (minutes relative to meal start)
// used by OptimizeBolusBucketsCMAES.
var BucketTimes = []int{-15, 0, 30, 60, 90, 120, 150, 180, 210, 240, 270}

func clamp01(v float64) float64 {
	if v < 0 {
		return 0
	}
	if v > 1 {
		return 1
	}
	return v
}

func round01U(v float64) float64 {
	r := math.Round(v*10.0) / 10.0
	if r < 0.05 {
		return 0
	}
	return r
}

func snapStep(val, minVal, maxVal, step float64) int {
	if val < minVal {
		val = minVal
	}
	if val > maxVal {
		val = maxVal
	}
	snapped := math.Round(val/step) * step
	if snapped < minVal {
		snapped = minVal
	}
	if snapped > maxVal {
		snapped = maxVal
	}
	return int(math.Round(snapped))
}

func prepareResiduals(history []TimeStep, horizonMin int, enableLSTM bool) []float64 {
	if !enableLSTM {
		return nil
	}
	expectedMLPoints := horizonMin / 5
	lstmContext := history
	if len(history) > 24 {
		lstmContext = history[len(history)-24:]
	}
	return FetchResiduals(lstmContext, expectedMLPoints)
}

func parallelEvaluateSchedules(
	schedules []DoseSchedule,
	extraPenalties []float64,
	physModel solver.Model,
	horizonMin int,
	residuals []float64,
	mealCarbsG, mealSugarsG, mealFatG, mealProteinG, mealFiberG, mealGlycemicIndex float64,
) []float64 {
	return parallelEvaluateSchedulesWithContext(
		schedules, extraPenalties, physModel, horizonMin, residuals,
		mealCarbsG, mealSugarsG, mealFatG, mealProteinG, mealFiberG, mealGlycemicIndex, nil,
	)
}

func parallelEvaluateSchedulesWithContext(
	schedules []DoseSchedule,
	extraPenalties []float64,
	physModel solver.Model,
	horizonMin int,
	residuals []float64,
	mealCarbsG, mealSugarsG, mealFatG, mealProteinG, mealFiberG, mealGlycemicIndex float64,
	optCtx *OptimizationContext,
) []float64 {
	n := len(schedules)
	if n == 0 {
		return nil
	}

	numWorkers := runtime.NumCPU()
	if numWorkers > n {
		numWorkers = n
	}
	if numWorkers < 1 {
		numWorkers = 1
	}

	hasMeal := mealCarbsG > 0 || mealFatG > 0 || mealProteinG > 0
	useEnsemble := optCtx != nil && len(optCtx.Ensemble) > 0
	usePlasma := optCtx != nil && optCtx.UsePlasmaBG
	cvarLambda := 0.65
	if optCtx != nil && optCtx.CVaRLambda > 0 {
		cvarLambda = optCtx.CVaRLambda
	}

	rollout := func(m solver.Model, sched DoseSchedule, carbs, sugars, fat, protein, fiber float64, scratch *solver.ScratchBuffer) []float64 {
		if usePlasma {
			return PredictScheduleFastPlasma(m, sched, horizonMin, carbs, sugars, fat, protein, fiber, mealGlycemicIndex, scratch)
		}
		return PredictScheduleFast(m, sched, horizonMin, carbs, sugars, fat, protein, fiber, mealGlycemicIndex, scratch)
	}

	costs := make([]float64, n)
	jobs := make(chan int, n)
	var wg sync.WaitGroup
	stateSize := len(physModel.GetStateVector())
	if useEnsemble && optCtx.Ensemble[0].Model != nil {
		stateSize = len(optCtx.Ensemble[0].Model.GetStateVector())
	}

	for w := 0; w < numWorkers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			scratch := solver.NewScratchBuffer(stateSize)
			var memberHypos []float64
			if useEnsemble {
				memberHypos = make([]float64, len(optCtx.Ensemble))
			}

			for idx := range jobs {
				sched := schedules[idx]
				totalUnits := sched.TotalUnits()
				rTerm := 1000.0 * totalUnits * totalUnits
				preBolusPen := EvaluatePreBolusPenalty(sched.EffectiveMealStartMin(), hasMeal)

				var objCost float64
				if !useEnsemble {
					bgTraj := rollout(physModel.Clone(), sched, mealCarbsG, mealSugarsG, mealFatG, mealProteinG, mealFiberG, scratch)
					merged := MergePredictions(bgTraj, residuals)
					hypo, hyper := EvaluateRiskComponents(merged)
					objCost = hypo + hyper + rTerm + preBolusPen
				} else {
					mCount := len(optCtx.Ensemble)
					var sumTotal float64
					for mIdx, mem := range optCtx.Ensemble {
						cScale := mem.CarbScale
						if cScale <= 0 {
							cScale = 1.0
						}
						memberSched := sched
						if sched.Background != nil && !sched.Background.IsEmpty() {
							memberSched.Background = sched.Background.CloneWithCarbScale(cScale)
						}
						if hasMeal && mem.MealDelayJitterMin != 0 {
							memberSched = memberSched.WithMealDelay(mem.MealDelayJitterMin)
						}
						bgTraj := rollout(
							mem.Model.Clone(), memberSched,
							mealCarbsG*cScale, mealSugarsG*cScale, mealFatG*cScale, mealProteinG*cScale, mealFiberG*cScale,
							scratch,
						)
						merged := MergePredictions(bgTraj, residuals)
						hLow, hHigh := EvaluateRiskComponents(merged)
						memberHypos[mIdx] = hLow
						sumTotal += hLow + hHigh
					}
					meanRisk := sumTotal / float64(mCount)
					sort.Slice(memberHypos, func(i, j int) bool { return memberHypos[i] > memberHypos[j] })
					tailK := int(math.Ceil(0.20 * float64(mCount)))
					if tailK < 1 {
						tailK = 1
					}
					var tailSum float64
					for k := 0; k < tailK; k++ {
						tailSum += memberHypos[k]
					}
					cvarHypo := tailSum / float64(tailK)
					objCost = meanRisk + cvarLambda*cvarHypo + rTerm + preBolusPen
				}

				pen := 0.0
				if idx < len(extraPenalties) {
					pen = extraPenalties[idx]
				}
				costs[idx] = objCost + pen
			}
		}()
	}

	for i := 0; i < n; i++ {
		jobs <- i
	}
	close(jobs)
	wg.Wait()

	return costs
}

func trimToMaxBolus(doses []float64, maxBolus float64) {
	sum := 0.0
	for _, d := range doses {
		sum += d
	}
	for sum > maxBolus+1e-9 {
		maxIdx := -1
		maxVal := 0.0
		for i, d := range doses {
			if d > maxVal {
				maxVal = d
				maxIdx = i
			}
		}
		if maxIdx < 0 || maxVal < 0.1 {
			break
		}
		doses[maxIdx] = round01U(doses[maxIdx] - 0.1)
		sum = 0.0
		for _, d := range doses {
			sum += d
		}
	}
}

func decodeMultiWave(u []float64, maxBolus float64, maxPreBolus int, clampImmediate bool, minExtStart int) (DoseSchedule, BolusPlan, float64, string) {
	maxPre := maxPreBolus
	if maxPre > 30 {
		maxPre = 30
	}

	// Parameter 0: preBolusMin in [-maxPre, +45] (negative = before meal, positive = post-meal delay)
	rawPre := -float64(maxPre) + clamp01(u[0])*(float64(maxPre)+45.0)
	preBolusMin := snapStep(rawPre, -float64(maxPre), 45.0, 5.0)

	// Parameters 1, 2, 4: immediate, extended, follow-up doses in [0, maxBolus]
	immediateU := round01U(clamp01(u[1]) * maxBolus)
	if clampImmediate {
		immediateU = 0
	}
	extendedU := round01U(clamp01(u[2]) * maxBolus)
	followUpU := round01U(clamp01(u[4]) * maxBolus)
	if followUpU < 1.0 {
		followUpU = 0
	}

	// Parameter 3: extended wave duration in [60, 240] min (15-min steps)
	rawExtDur := 60.0 + clamp01(u[3])*(240.0-60.0)
	extendedDurMin := snapStep(rawExtDur, 60.0, 240.0, 15.0)

	// Parameter 6: extended wave start delay in [minExtStart, 60] min from t=0 (5-min steps)
	if minExtStart < 0 {
		minExtStart = 0
	}
	if minExtStart > 60 {
		minExtStart = 60
	}
	extendedStartMin := minExtStart
	if len(u) >= 7 {
		rawExtStart := float64(minExtStart) + clamp01(u[6])*float64(60-minExtStart)
		extendedStartMin = snapStep(rawExtStart, float64(minExtStart), 60.0, 5.0)
	}

	// Parameter 5: follow-up timing in [minFollowUp, 300] min (15-min steps).
	// When an extended wave is active, any non-zero follow-up must occur strictly after
	// the extended wave finishes (followUpMin >= extendedStartMin + extendedDurMin);
	// if the extended wave runs past the 300-min follow-up window, zero out followUpU.
	minFollowMin := 150
	if extendedU > 0 {
		waveEndMin := extendedStartMin + extendedDurMin
		if waveEndMin > 300 {
			followUpU = 0
		} else if waveEndMin > minFollowMin {
			minFollowMin = waveEndMin
		}
	}
	followUpMin := minFollowMin
	if followUpU > 0 {
		rawFollowMin := float64(minFollowMin) + clamp01(u[5])*float64(300-minFollowMin)
		followUpMin = snapStep(rawFollowMin, float64(minFollowMin), 300.0, 15.0)
	}

	rawTotal := immediateU + extendedU + followUpU
	capPenalty := 0.0
	if rawTotal > maxBolus && rawTotal > 0 {
		excess := rawTotal - maxBolus
		capPenalty = 1e6 * excess * excess
		scale := maxBolus / rawTotal
		immediateU = round01U(immediateU * scale)
		extendedU = round01U(extendedU * scale)
		followUpU = round01U(followUpU * scale)
		if followUpU < 1.0 {
			followUpU = 0
		}
		doses := []float64{immediateU, extendedU, followUpU}
		trimToMaxBolus(doses, maxBolus)
		immediateU, extendedU, followUpU = doses[0], doses[1], doses[2]
		if followUpU < 1.0 {
			followUpU = 0
		}
	}

	// Only shift mealStartMin when an immediate pre-bolus is actually delivered before the meal.
	mealStartMin := 0
	if immediateU > 0 && preBolusMin < 0 {
		mealStartMin = -preBolusMin
	}

	var boluses []DiscreteBolus
	if immediateU > 0 {
		boluses = append(boluses, DiscreteBolus{
			AtMin: preBolusMin,
			Units: immediateU,
		})
	}
	if followUpU > 0 {
		boluses = append(boluses, DiscreteBolus{
			AtMin: followUpMin,
			Units: followUpU,
		})
	}

	var waves []ExtendedWave
	if extendedU > 0 {
		waves = append(waves, ExtendedWave{
			StartMin:    extendedStartMin - mealStartMin, // simulation clock start = extendedStartMin
			DurationMin: extendedDurMin,
			TotalUnits:  extendedU,
		})
	}

	sched := DoseSchedule{
		MealStartMin:  mealStartMin,
		Boluses:       boluses,
		ExtendedWaves: waves,
	}

	legacyPreBolus := 0
	if immediateU > 0 {
		legacyPreBolus = -preBolusMin // BolusPlan: + = pre-bolus, - = post-bolus
	}
	delayMin := 0
	if extendedU > 0 {
		delayMin = extendedStartMin
	} else if followUpU > 0 {
		delayMin = followUpMin
	}
	plan := BolusPlan{
		ImmediateUnits: immediateU,
		DelayedUnits:   round01U(extendedU + followUpU),
		DelayMin:       delayMin,
		PreBolusMin:    legacyPreBolus,
	}

	var parts []string
	if immediateU > 0 {
		parts = append(parts, fmt.Sprintf("Imm %.1fU @ %+dm", immediateU, preBolusMin))
	}
	if extendedU > 0 {
		if extendedStartMin > 0 {
			parts = append(parts, fmt.Sprintf("Ext %.1fU/%dm (+%dm)", extendedU, extendedDurMin, extendedStartMin))
		} else {
			parts = append(parts, fmt.Sprintf("Ext %.1fU/%dm", extendedU, extendedDurMin))
		}
	}
	if followUpU > 0 {
		parts = append(parts, fmt.Sprintf("FU %.1fU @ +%dm", followUpU, followUpMin))
	}
	if len(parts) == 0 {
		parts = append(parts, "0.0U")
	}

	return sched, plan, capPenalty, strings.Join(parts, " + ")
}

// OptimizeBolusMultiWaveCMAES optimizes a 7-parameter pump-friendly multi-wave schedule
// (immediate bolus + extended square wave with start delay + optional follow-up bolus) using CMA-ES.
func OptimizeBolusMultiWaveCMAES(
	physModel solver.Model,
	history []TimeStep,
	horizonMin int,
	maxBolus float64,
	mealCarbsG float64,
	mealSugarsG float64,
	mealFatG float64,
	mealProteinG float64,
	mealFiberG float64,
	mealGlycemicIndex float64,
	enableLSTM bool,
) CMAESBolusResult {
	return OptimizeBolusMultiWaveCMAESWithBackground(
		physModel, history, horizonMin, maxBolus,
		mealCarbsG, mealSugarsG, mealFatG, mealProteinG, mealFiberG, mealGlycemicIndex,
		enableLSTM, nil,
	)
}

// OptimizeBolusMultiWaveCMAESWithBackground optimizes a 7-parameter pump-friendly multi-wave
// schedule atop any already-logged background scheduled meals and boluses.
func OptimizeBolusMultiWaveCMAESWithBackground(
	physModel solver.Model,
	history []TimeStep,
	horizonMin int,
	maxBolus float64,
	mealCarbsG float64,
	mealSugarsG float64,
	mealFatG float64,
	mealProteinG float64,
	mealFiberG float64,
	mealGlycemicIndex float64,
	enableLSTM bool,
	background *FutureSchedule,
) CMAESBolusResult {
	return OptimizeBolusMultiWaveCMAESWithContext(
		physModel, history, horizonMin, maxBolus,
		mealCarbsG, mealSugarsG, mealFatG, mealProteinG, mealFiberG, mealGlycemicIndex,
		enableLSTM, background, nil,
	)
}

// OptimizeBolusMultiWaveCMAESWithContext optimizes a 7-parameter pump-friendly multi-wave
// schedule using state-aware pre-bolus limits and optional ensemble CVaR risk evaluation.
func OptimizeBolusMultiWaveCMAESWithContext(
	physModel solver.Model,
	history []TimeStep,
	horizonMin int,
	maxBolus float64,
	mealCarbsG float64,
	mealSugarsG float64,
	mealFatG float64,
	mealProteinG float64,
	mealFiberG float64,
	mealGlycemicIndex float64,
	enableLSTM bool,
	background *FutureSchedule,
	optCtx *OptimizationContext,
) CMAESBolusResult {
	residuals := prepareResiduals(history, horizonMin, enableLSTM)
	currentBG := physModel.GetBG()
	startBG, effectiveStartBG := startingBGForContext(physModel, optCtx)
	earlyZeroNadir := evaluateEarlyZeroNadir(
		physModel, background,
		mealCarbsG, mealSugarsG, mealFatG, mealProteinG, mealFiberG, mealGlycemicIndex, optCtx,
	)
	clampImmediate := startBG < 80.0 || effectiveStartBG < 80.0 || earlyZeroNadir < 75.0
	minExtStart := 0
	if startBG < 80.0 || effectiveStartBG < 80.0 {
		minExtStart = ImmediateBolusWindowMin
	}
	maxPre := MaxSafePreBolusForContext(currentBG, optCtx, mealCarbsG, mealFatG, mealGlycemicIndex)
	if maxPre > 30 {
		maxPre = 30
	}

	fasting := isFastingRun(physModel, mealCarbsG, mealSugarsG, background)
	var (
		zeroSched      DoseSchedule
		zeroMergedTraj []float64
		zeroCost       float64
	)
	evals := 0
	var evalRecords []evaluatedCandidate
	if fasting {
		zeroSched, zeroMergedTraj, zeroCost = evaluateZeroScheduleBaseline(
			physModel, horizonMin, residuals,
			mealCarbsG, mealSugarsG, mealFatG, mealProteinG, mealFiberG, mealGlycemicIndex, background,
		)
		evals = 1
		if shouldSkipFastingBolus(currentBG, zeroMergedTraj) {
			return zeroFastingCMAESResult(zeroSched, zeroMergedTraj, zeroCost, evals)
		}
		evalRecords = append(evalRecords, evaluatedCandidate{
			imm:   0,
			del:   0,
			total: 0,
			cost:  zeroCost,
		})
	}

	bounds := make([][2]float64, 7)
	for i := range bounds {
		bounds[i] = [2]float64{0.0, 1.0}
	}

	// Clinical ICR-inspired initial seed
	seedTotal := mealCarbsG / 10.0
	if currentBG > 120.0 {
		seedTotal += (currentBG - 120.0) / 40.0
	}
	if seedTotal > maxBolus*0.9 {
		seedTotal = maxBolus * 0.9
	}
	if seedTotal < 0 {
		seedTotal = 0
	}
	uPreZero := float64(maxPre) / (float64(maxPre) + 45.0)
	immSeed := clamp01((0.40 * seedTotal) / maxBolus)
	extSeed := clamp01((0.40 * seedTotal) / maxBolus)
	if clampImmediate {
		immSeed = 0.0
		extSeed = clamp01((0.75 * seedTotal) / maxBolus)
	}
	x0 := []float64{
		uPreZero,
		immSeed,
		extSeed,
		0.50, // 150 min extended duration
		clamp01((0.20 * seedTotal) / maxBolus),
		0.40, // 210 min follow-up
		0.0,  // default extended wave start at minExtStart
	}

	opts := cmaes.Options{
		MaxGenerations: 85,
		Sigma0:         0.28,
		PopulationSize: 20,
		Bounds:         bounds,
		Seed:           42,
	}

	bestU, bestSearchCost := cmaes.OptimizeBatch(func(candidates [][]float64) []float64 {
		schedules := make([]DoseSchedule, len(candidates))
		plans := make([]BolusPlan, len(candidates))
		penalties := make([]float64, len(candidates))
		for i, u := range candidates {
			schedules[i], plans[i], penalties[i], _ = decodeMultiWave(u, maxBolus, maxPre, clampImmediate, minExtStart)
			schedules[i].Background = background
		}
		evals += len(candidates)
		costs := parallelEvaluateSchedulesWithContext(
			schedules, penalties, physModel, horizonMin, residuals,
			mealCarbsG, mealSugarsG, mealFatG, mealProteinG, mealFiberG, mealGlycemicIndex, optCtx,
		)
		for i := range candidates {
			if penalties[i] < 100.0 {
				evalRecords = append(evalRecords, evaluatedCandidate{
					imm:   plans[i].ImmediateUnits,
					del:   plans[i].DelayedUnits,
					total: schedules[i].TotalUnits(),
					cost:  costs[i] - penalties[i],
				})
			}
		}
		return costs
	}, x0, opts)

	bestSched, bestPlan, _, breakdown := decodeMultiWave(bestU, maxBolus, maxPre, clampImmediate, minExtStart)
	bestSched.Background = background
	scratch := solver.NewScratchBuffer(len(physModel.GetStateVector()))
	// In fingerstick mode (optCtx.UsePlasmaBG) the returned trajectory must sample
	// plasma BG, matching both the candidate cost rollouts above and the dashboard
	// forecast path. Interstitial GetBG sampling would let TauCGM lag mask nadirs.
	rolloutTraj := PredictScheduleFast
	if optCtx != nil && optCtx.UsePlasmaBG {
		rolloutTraj = PredictScheduleFastPlasma
	}
	physTraj := rolloutTraj(
		physModel.Clone(), bestSched, horizonMin,
		mealCarbsG, mealSugarsG, mealFatG, mealProteinG, mealFiberG, mealGlycemicIndex, scratch,
	)
	mergedTraj := MergePredictions(physTraj, residuals)
	totalDose := bestSched.TotalUnits()
	rawCost := EvaluateCost(physTraj, mergedTraj, totalDose)
	if fasting && zeroCost <= rawCost {
		return zeroFastingCMAESResult(zeroSched, zeroMergedTraj, zeroCost, evals)
	}
	metricsAnchorCost := rawCost
	if optCtx != nil && len(optCtx.Ensemble) > 0 && len(evalRecords) > 0 {
		metricsAnchorCost = minEvalCost(evalRecords, rawCost)
	}
	metrics := computeScheduleConfidenceMetrics(evalRecords, metricsAnchorCost, bestPlan)
	if fasting {
		clearFastingMinDoseFloor(&metrics)
	}

	return CMAESBolusResult{
		Schedule:    bestSched,
		Plan:        bestPlan,
		Trajectory:  mergedTraj,
		RawCost:     rawCost,
		SearchCost:  bestSearchCost,
		TotalDose:   totalDose,
		Breakdown:   breakdown,
		Metrics:     metrics,
		Evaluations: evals,
	}
}

func decodeSplitBolus(u []float64, horizonMin int, maxBolus float64, maxPreBolus int, clampImmediate bool) (DoseSchedule, BolusPlan, float64, string) {
	// Parameter 0: preBolusMin in [-45, maxPreBolus] using BolusPlan sign convention
	// (+ = pre-bolus before meal, - = post-bolus delay after meal)
	rawPre := -45.0 + clamp01(u[0])*(float64(maxPreBolus)+45.0)
	preBolusMin := snapStep(rawPre, -45.0, float64(maxPreBolus), 5.0)

	immediateU := round01U(clamp01(u[1]) * maxBolus)
	if clampImmediate {
		immediateU = 0
	}
	delayedU := round01U(clamp01(u[2]) * maxBolus)
	if delayedU < 0.1 {
		delayedU = 0
	}

	rawTotal := immediateU + delayedU
	capPenalty := 0.0
	if rawTotal > maxBolus && rawTotal > 0 {
		excess := rawTotal - maxBolus
		capPenalty = 1e6 * excess * excess
		scale := maxBolus / rawTotal
		immediateU = round01U(immediateU * scale)
		delayedU = round01U(delayedU * scale)
		if delayedU < 0.1 {
			delayedU = 0
		}
		doses := []float64{immediateU, delayedU}
		trimToMaxBolus(doses, maxBolus)
		immediateU, delayedU = doses[0], doses[1]
	}

	if immediateU == 0 {
		preBolusMin = 0
	}

	firstDoseMin := 0
	if preBolusMin < 0 {
		firstDoseMin = -preBolusMin
	}
	minDelay := firstDoseMin + 15
	if clampImmediate && minDelay < ImmediateBolusWindowMin {
		minDelay = ImmediateBolusWindowMin
	}
	maxDelay := horizonMin - 180
	if maxDelay > 360 {
		maxDelay = 360
	}
	if maxDelay < minDelay {
		maxDelay = minDelay
	}

	delayMin := 0
	if delayedU > 0 {
		rawDelay := float64(minDelay) + clamp01(u[3])*float64(maxDelay-minDelay)
		if rawDelay <= 60.0 {
			maxEarly := math.Min(60.0, float64(maxDelay))
			delayMin = snapStep(rawDelay, float64(minDelay), maxEarly, 5.0)
		} else {
			delayMin = snapStep(rawDelay, float64(minDelay), float64(maxDelay), 15.0)
		}
	}

	plan := BolusPlan{
		ImmediateUnits: immediateU,
		DelayedUnits:   delayedU,
		DelayMin:       delayMin,
		PreBolusMin:    preBolusMin,
	}
	sched := ScheduleFromBolusPlan(plan)

	var breakdown string
	if immediateU > 0 && delayedU > 0 {
		breakdown = fmt.Sprintf("Imm %.1fU (pb=%+dm) + Del %.1fU @ +%dm", immediateU, preBolusMin, delayedU, delayMin)
	} else if immediateU > 0 {
		breakdown = fmt.Sprintf("Imm %.1fU (pb=%+dm)", immediateU, preBolusMin)
	} else if delayedU > 0 {
		breakdown = fmt.Sprintf("Del %.1fU @ +%dm", delayedU, delayMin)
	} else {
		breakdown = "0.0U"
	}

	return sched, plan, capPenalty, breakdown
}

// OptimizeBolusSplitCMAES optimizes a 4-parameter discrete split bolus (BolusPlan shape)
// compatible with automated insulin delivery modes that disallow extended square waves.
func OptimizeBolusSplitCMAES(
	physModel solver.Model,
	history []TimeStep,
	horizonMin int,
	maxBolus float64,
	mealCarbsG float64,
	mealSugarsG float64,
	mealFatG float64,
	mealProteinG float64,
	mealFiberG float64,
	mealGlycemicIndex float64,
	enableLSTM bool,
) CMAESBolusResult {
	return OptimizeBolusSplitCMAESWithBackground(
		physModel, history, horizonMin, maxBolus,
		mealCarbsG, mealSugarsG, mealFatG, mealProteinG, mealFiberG, mealGlycemicIndex,
		enableLSTM, nil,
	)
}

// OptimizeBolusSplitCMAESWithBackground optimizes a 4-parameter discrete split bolus atop
// any already-logged background scheduled meals and boluses.
func OptimizeBolusSplitCMAESWithBackground(
	physModel solver.Model,
	history []TimeStep,
	horizonMin int,
	maxBolus float64,
	mealCarbsG float64,
	mealSugarsG float64,
	mealFatG float64,
	mealProteinG float64,
	mealFiberG float64,
	mealGlycemicIndex float64,
	enableLSTM bool,
	background *FutureSchedule,
) CMAESBolusResult {
	return OptimizeBolusSplitCMAESWithContext(
		physModel, history, horizonMin, maxBolus,
		mealCarbsG, mealSugarsG, mealFatG, mealProteinG, mealFiberG, mealGlycemicIndex,
		enableLSTM, background, nil,
	)
}

// OptimizeBolusSplitCMAESWithContext optimizes a 4-parameter discrete split bolus using
// state-aware pre-bolus limits and optional ensemble CVaR risk evaluation.
func OptimizeBolusSplitCMAESWithContext(
	physModel solver.Model,
	history []TimeStep,
	horizonMin int,
	maxBolus float64,
	mealCarbsG float64,
	mealSugarsG float64,
	mealFatG float64,
	mealProteinG float64,
	mealFiberG float64,
	mealGlycemicIndex float64,
	enableLSTM bool,
	background *FutureSchedule,
	optCtx *OptimizationContext,
) CMAESBolusResult {
	residuals := prepareResiduals(history, horizonMin, enableLSTM)
	currentBG := physModel.GetBG()
	startBG, effectiveStartBG := startingBGForContext(physModel, optCtx)
	earlyZeroNadir := evaluateEarlyZeroNadir(
		physModel, background,
		mealCarbsG, mealSugarsG, mealFatG, mealProteinG, mealFiberG, mealGlycemicIndex, optCtx,
	)
	clampImmediate := startBG < 80.0 || effectiveStartBG < 80.0 || earlyZeroNadir < 75.0
	maxPre := MaxSafePreBolusForContext(currentBG, optCtx, mealCarbsG, mealFatG, mealGlycemicIndex)

	fasting := isFastingRun(physModel, mealCarbsG, mealSugarsG, background)
	var (
		zeroSched      DoseSchedule
		zeroMergedTraj []float64
		zeroCost       float64
	)
	evals := 0
	var evalRecords []evaluatedCandidate
	if fasting {
		zeroSched, zeroMergedTraj, zeroCost = evaluateZeroScheduleBaseline(
			physModel, horizonMin, residuals,
			mealCarbsG, mealSugarsG, mealFatG, mealProteinG, mealFiberG, mealGlycemicIndex, background,
		)
		evals = 1
		if shouldSkipFastingBolus(currentBG, zeroMergedTraj) {
			return zeroFastingCMAESResult(zeroSched, zeroMergedTraj, zeroCost, evals)
		}
		evalRecords = append(evalRecords, evaluatedCandidate{
			imm:   0,
			del:   0,
			total: 0,
			cost:  zeroCost,
		})
	}

	bounds := make([][2]float64, 4)
	for i := range bounds {
		bounds[i] = [2]float64{0.0, 1.0}
	}

	seedTotal := mealCarbsG / 10.0
	if currentBG > 120.0 {
		seedTotal += (currentBG - 120.0) / 40.0
	}
	if seedTotal > maxBolus*0.9 {
		seedTotal = maxBolus * 0.9
	}
	if seedTotal < 0 {
		seedTotal = 0
	}
	uPreZero := 45.0 / (float64(maxPre) + 45.0)
	x0Broad := []float64{
		clamp01(uPreZero),
		clamp01((0.60 * seedTotal) / maxBolus),
		clamp01((0.40 * seedTotal) / maxBolus),
		0.35,
	}

	// Second seeded start targets a classic 50/50 split with moderate pre-bolus (+15m when safe)
	// and ~60-75m delay so 4D CMA-ES reliably captures the dual-wave basin on standard mixed meals.
	uPreSplit := uPreZero
	if maxPre >= 15 {
		uPreSplit = (15.0 + 45.0) / (float64(maxPre) + 45.0)
	}
	x0Split := []float64{
		clamp01(uPreSplit),
		clamp01((0.50 * seedTotal) / maxBolus),
		clamp01((0.50 * seedTotal) / maxBolus),
		0.12,
	}
	if clampImmediate {
		maxDelay := horizonMin - 180
		if maxDelay > 360 {
			maxDelay = 360
		}
		if maxDelay <= ImmediateBolusWindowMin {
			maxDelay = ImmediateBolusWindowMin + 1
		}
		span := float64(maxDelay - ImmediateBolusWindowMin)
		x0Broad = []float64{
			clamp01(uPreZero),
			0.0,
			clamp01(seedTotal / maxBolus),
			clamp01((40.0 - float64(ImmediateBolusWindowMin)) / span),
		}
		x0Split = []float64{
			clamp01(uPreZero),
			0.0,
			clamp01((0.80 * seedTotal) / maxBolus),
			clamp01((25.0 - float64(ImmediateBolusWindowMin)) / span),
		}
	}

	starts := []struct {
		x0   []float64
		opts cmaes.Options
	}{
		{
			x0: x0Broad,
			opts: cmaes.Options{
				MaxGenerations: 35,
				Sigma0:         0.25,
				PopulationSize: 16,
				Bounds:         bounds,
				Seed:           42,
			},
		},
		{
			x0: x0Split,
			opts: cmaes.Options{
				MaxGenerations: 35,
				Sigma0:         0.16,
				PopulationSize: 16,
				Bounds:         bounds,
				Seed:           137,
			},
		},
	}

	var bestU []float64
	bestSearchCost := math.Inf(1)

	for _, start := range starts {
		candU, candCost := cmaes.OptimizeBatch(func(candidates [][]float64) []float64 {
			schedules := make([]DoseSchedule, len(candidates))
			plans := make([]BolusPlan, len(candidates))
			penalties := make([]float64, len(candidates))
			for i, u := range candidates {
				schedules[i], plans[i], penalties[i], _ = decodeSplitBolus(u, horizonMin, maxBolus, maxPre, clampImmediate)
				schedules[i].Background = background
			}
			evals += len(candidates)
			costs := parallelEvaluateSchedulesWithContext(
				schedules, penalties, physModel, horizonMin, residuals,
				mealCarbsG, mealSugarsG, mealFatG, mealProteinG, mealFiberG, mealGlycemicIndex, optCtx,
			)
			for i := range candidates {
				if penalties[i] < 100.0 {
					evalRecords = append(evalRecords, evaluatedCandidate{
						imm:   plans[i].ImmediateUnits,
						del:   plans[i].DelayedUnits,
						total: schedules[i].TotalUnits(),
						cost:  costs[i] - penalties[i],
					})
				}
			}
			return costs
		}, start.x0, start.opts)

		if bestU == nil || candCost < bestSearchCost {
			bestU = candU
			bestSearchCost = candCost
		}
	}

	bestSched, bestPlan, _, breakdown := decodeSplitBolus(bestU, horizonMin, maxBolus, maxPre, clampImmediate)
	bestSched.Background = background
	scratch := solver.NewScratchBuffer(len(physModel.GetStateVector()))
	// In fingerstick mode (optCtx.UsePlasmaBG) the returned trajectory must sample
	// plasma BG, matching both the candidate cost rollouts above and the dashboard
	// forecast path. Interstitial GetBG sampling would let TauCGM lag mask nadirs.
	splitRollout := PredictScheduleFast
	if optCtx != nil && optCtx.UsePlasmaBG {
		splitRollout = PredictScheduleFastPlasma
	}
	physTraj := splitRollout(
		physModel.Clone(), bestSched, horizonMin,
		mealCarbsG, mealSugarsG, mealFatG, mealProteinG, mealFiberG, mealGlycemicIndex, scratch,
	)
	mergedTraj := MergePredictions(physTraj, residuals)
	totalDose := bestSched.TotalUnits()
	rawCost := EvaluateCost(physTraj, mergedTraj, totalDose)
	if fasting && zeroCost <= rawCost {
		return zeroFastingCMAESResult(zeroSched, zeroMergedTraj, zeroCost, evals)
	}
	metricsAnchorCost := rawCost
	if optCtx != nil && len(optCtx.Ensemble) > 0 && len(evalRecords) > 0 {
		metricsAnchorCost = minEvalCost(evalRecords, rawCost)
	}
	metrics := computeScheduleConfidenceMetrics(evalRecords, metricsAnchorCost, bestPlan)
	if fasting {
		clearFastingMinDoseFloor(&metrics)
	}

	return CMAESBolusResult{
		Schedule:    bestSched,
		Plan:        bestPlan,
		Trajectory:  mergedTraj,
		RawCost:     rawCost,
		SearchCost:  bestSearchCost,
		TotalDose:   totalDose,
		Breakdown:   breakdown,
		Metrics:     metrics,
		Evaluations: evals,
	}
}

func decodeBuckets(u []float64, maxBolus float64, maxPreBolus int) (DoseSchedule, float64, string) {
	kCount := len(BucketTimes)
	slotU := make([]float64, kCount)
	rawTotal := 0.0

	for k := 0; k < kCount; k++ {
		if BucketTimes[k] < 0 && maxPreBolus < -BucketTimes[k] {
			slotU[k] = 0
			continue
		}
		d := round01U(clamp01(u[k]) * maxBolus)
		if d < 0.1 {
			d = 0
		}
		slotU[k] = d
		rawTotal += d
	}

	capPenalty := 0.0
	if rawTotal > maxBolus && rawTotal > 0 {
		excess := rawTotal - maxBolus
		capPenalty = 1e6 * excess * excess
		scale := maxBolus / rawTotal
		for k := 0; k < kCount; k++ {
			d := round01U(slotU[k] * scale)
			if d < 0.1 {
				d = 0
			}
			slotU[k] = d
		}
		trimToMaxBolus(slotU, maxBolus)
	}

	jitterPenalty := 0.0
	for k := 1; k < kCount; k++ {
		diff := slotU[k] - slotU[k-1]
		jitterPenalty += 1e-2 * diff * diff
	}

	var boluses []DiscreteBolus
	var parts []string
	for k, tMin := range BucketTimes {
		if slotU[k] > 0 {
			boluses = append(boluses, DiscreteBolus{
				AtMin: tMin,
				Units: slotU[k],
			})
			parts = append(parts, fmt.Sprintf("%+dm:%.1fU", tMin, slotU[k]))
		}
	}
	if len(parts) == 0 {
		parts = append(parts, "0.0U")
	}

	sched := DoseSchedule{
		MealStartMin: 0,
		Boluses:      boluses,
	}
	return sched, capPenalty + jitterPenalty, strings.Join(parts, " ")
}

// OptimizeBolusBucketsCMAES optimizes 11 non-negative 30-minute MPC bolus buckets
// over {-15, 0, 30, 60, 90, 120, 150, 180, 210, 240, 270} min using CMA-ES.
func OptimizeBolusBucketsCMAES(
	physModel solver.Model,
	history []TimeStep,
	horizonMin int,
	maxBolus float64,
	mealCarbsG float64,
	mealSugarsG float64,
	mealFatG float64,
	mealProteinG float64,
	mealFiberG float64,
	mealGlycemicIndex float64,
	enableLSTM bool,
) CMAESBolusResult {
	residuals := prepareResiduals(history, horizonMin, enableLSTM)
	currentBG := physModel.GetBG()
	maxPre := MaxSafePreBolusMin(currentBG)

	fasting := isFastingRun(physModel, mealCarbsG, mealSugarsG, nil)
	var (
		zeroSched      DoseSchedule
		zeroMergedTraj []float64
		zeroCost       float64
	)
	evals := 0
	if fasting {
		zeroSched, zeroMergedTraj, zeroCost = evaluateZeroScheduleBaseline(
			physModel, horizonMin, residuals,
			mealCarbsG, mealSugarsG, mealFatG, mealProteinG, mealFiberG, mealGlycemicIndex, nil,
		)
		evals = 1
		if shouldSkipFastingBolus(currentBG, zeroMergedTraj) {
			return zeroFastingCMAESResult(zeroSched, zeroMergedTraj, zeroCost, evals)
		}
	}

	n := len(BucketTimes)
	bounds := make([][2]float64, n)
	for i := range bounds {
		if BucketTimes[i] < 0 && maxPre < -BucketTimes[i] {
			bounds[i] = [2]float64{0.0, 0.0}
		} else {
			bounds[i] = [2]float64{0.0, 1.0}
		}
	}

	seedTotal := mealCarbsG / 10.0
	if currentBG > 120.0 {
		seedTotal += (currentBG - 120.0) / 40.0
	}
	if seedTotal > maxBolus*0.9 {
		seedTotal = maxBolus * 0.9
	}
	if seedTotal < 0 {
		seedTotal = 0
	}
	x0 := make([]float64, n)
	if seedTotal > 0 {
		// Spread gently across t=0..120m (indices 1..5)
		weights := []float64{0, 0.30, 0.25, 0.20, 0.15, 0.10}
		for idx, w := range weights {
			x0[idx] = clamp01((w * seedTotal) / maxBolus)
		}
	}

	opts := cmaes.Options{
		MaxGenerations: 120,
		Sigma0:         0.25,
		PopulationSize: 24,
		Bounds:         bounds,
		Seed:           42,
	}

	bestU, bestSearchCost := cmaes.OptimizeBatch(func(candidates [][]float64) []float64 {
		schedules := make([]DoseSchedule, len(candidates))
		penalties := make([]float64, len(candidates))
		for i, u := range candidates {
			schedules[i], penalties[i], _ = decodeBuckets(u, maxBolus, maxPre)
		}
		evals += len(candidates)
		return parallelEvaluateSchedules(
			schedules, penalties, physModel, horizonMin, residuals,
			mealCarbsG, mealSugarsG, mealFatG, mealProteinG, mealFiberG, mealGlycemicIndex,
		)
	}, x0, opts)

	bestSched, _, breakdown := decodeBuckets(bestU, maxBolus, maxPre)
	scratch := solver.NewScratchBuffer(len(physModel.GetStateVector()))
	physTraj := PredictScheduleFast(
		physModel.Clone(), bestSched, horizonMin,
		mealCarbsG, mealSugarsG, mealFatG, mealProteinG, mealFiberG, mealGlycemicIndex, scratch,
	)
	mergedTraj := MergePredictions(physTraj, residuals)
	totalDose := bestSched.TotalUnits()
	rawCost := EvaluateCost(physTraj, mergedTraj, totalDose)
	if fasting && zeroCost <= rawCost {
		return zeroFastingCMAESResult(zeroSched, zeroMergedTraj, zeroCost, evals)
	}

	return CMAESBolusResult{
		Schedule:    bestSched,
		Trajectory:  mergedTraj,
		RawCost:     rawCost,
		SearchCost:  bestSearchCost,
		TotalDose:   totalDose,
		Breakdown:   breakdown,
		Evaluations: evals,
	}
}
