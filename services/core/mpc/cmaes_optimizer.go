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
// staleness, observation mode, and pump delivery constraints to CMA-ES for
// risk-aware dosing and pre-bolusing.
type OptimizationContext struct {
	Ensemble           []EnsembleMember // Optional stratified EnKF subset; nil => deterministic physModel
	EstLowBG           float64          // 10th-percentile posterior BG (0 = unknown)
	ActiveIOB          float64          // Active IOB in Units (max of clinical & ODE)
	BGSlopeMgDlMin     float64          // Recent/projected BG slope (mg/dL/min)
	MinutesSinceLastBG float64          // Age of last BG reading (min)
	UsePlasmaBG        bool             // Evaluate plasma BG (fingerstick mode)
	CVaRLambda         float64          // Tail hypo CVaR weight (<=0 defaults to 0.65)
	Constraints        *PumpConstraints // Optional pump delivery constraints; nil/zero => DefaultConstraints()
	AutoBasalActive    bool             // True when closed-loop auto-basal is active (gates AutoModeDisablesExtended)
	ClinicalICR        float64          // Optional clinical ICR (g/U) for feasibility / mismatch checking
	ClinicalCF         float64          // Optional clinical correction factor (mg/dL/U)
	TargetBG           float64          // Optional target BG (mg/dL) for correction reference
}

func (ctx *OptimizationContext) effectiveConstraints() PumpConstraints {
	if ctx == nil {
		return DefaultConstraints()
	}
	return resolveConstraints(ctx.Constraints)
}

func autoBasalActiveForContext(physModel solver.Model, optCtx *OptimizationContext) bool {
	if optCtx != nil && optCtx.AutoBasalActive {
		return true
	}
	if sm, ok := physModel.(*stubbington.StubbingtonModel); ok && sm.EnableAutoBasal {
		return true
	}
	return false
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
	Feasibility *PlanFeasibility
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
	return DefaultConstraints().SnapUnits(v)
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

func trimToMaxBolus(doses []float64, maxBolus float64, c PumpConstraints) {
	if c.IsZero() {
		c = DefaultConstraints()
	}
	step := c.BolusStepU()
	if step <= 0 {
		step = 0.1
	}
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
		if maxIdx < 0 || maxVal < step-1e-12 {
			break
		}
		doses[maxIdx] = snapDose(doses[maxIdx]-step, c)
		sum = 0.0
		for _, d := range doses {
			sum += d
		}
	}
}

func decodeMultiWave(u []float64, maxBolus float64, maxPreBolus int, clampImmediate bool, minExtStart int) (DoseSchedule, BolusPlan, float64, string) {
	return decodeMultiWaveWithConstraints(u, maxBolus, maxPreBolus, clampImmediate, minExtStart, DefaultConstraints(), false)
}

func decodeMultiWaveWithConstraints(
	u []float64,
	maxBolus float64,
	maxPreBolus int,
	clampImmediate bool,
	minExtStart int,
	c PumpConstraints,
	autoBasalActive bool,
) (DoseSchedule, BolusPlan, float64, string) {
	return decodeMultiWaveWithGuardrails(
		u, maxBolus, maxPreBolus, clampImmediate, minExtStart, c, autoBasalActive, MealSplitGuardrails{},
	)
}

func decodeMultiWaveWithGuardrails(
	u []float64,
	maxBolus float64,
	maxPreBolus int,
	clampImmediate bool,
	minExtStart int,
	c PumpConstraints,
	autoBasalActive bool,
	guardrails MealSplitGuardrails,
) (DoseSchedule, BolusPlan, float64, string) {
	if c.IsZero() {
		c = DefaultConstraints()
	}
	maxBolus = effectiveMaxBolus(maxBolus, c)
	extendedAllowed := c.ExtendedAllowed(autoBasalActive)

	maxPre := maxPreBolus
	if maxPre > 30 {
		maxPre = 30
	}

	preStep := float64(c.StartDelayStepMin())
	if preStep <= 0 {
		preStep = 5.0
	}
	immWin := c.ImmediateWindowMin()
	if immWin <= 0 {
		immWin = ImmediateBolusWindowMin
	}

	// Parameter 0: preBolusMin in [-maxPre, +45] (negative = before meal, positive = post-meal delay).
	// Low-fat guardrails forbid post-meal delaying of the upfront bolus (upper bound = 0).
	maxPostDelay := 45.0
	if guardrails.EnforceLowFat {
		maxPostDelay = 0.0
	}
	rawPre := -float64(maxPre) + clamp01(u[0])*(float64(maxPre)+maxPostDelay)
	preBolusMin := snapStep(rawPre, -float64(maxPre), maxPostDelay, preStep)

	// Parameters 1, 2, 4: immediate, extended, follow-up doses in [0, maxBolus]
	immediateU := snapDose(clamp01(u[1])*maxBolus, c)
	if clampImmediate && !guardrails.EnforceLowFat {
		immediateU = 0
	}
	extendedU := 0.0
	if extendedAllowed && guardrails.EnforceLowFat && c.ExtendedDurMin() > guardrails.MaxDelayMin {
		extendedAllowed = false
	}
	if extendedAllowed {
		extendedU = snapDose(clamp01(u[2])*maxBolus, c)
	}
	followUpU := snapDose(clamp01(u[4])*maxBolus, c)
	if !guardrails.EnforceLowFat && followUpU < 1.0 {
		followUpU = 0
	}

	// Parameter 3: extended wave duration in [ExtendedDurMin, ExtendedDurMax] (ExtendedStepMin steps)
	extendedDurMin := 0
	if extendedAllowed {
		durMin := float64(c.ExtendedDurMin())
		durMax := float64(c.ExtendedDurMax())
		if guardrails.EnforceLowFat && guardrails.MaxDelayMin > 0 && float64(guardrails.MaxDelayMin) < durMax {
			durMax = float64(guardrails.MaxDelayMin)
		}
		durStep := float64(c.ExtendedStepMin())
		if durStep <= 0 {
			durStep = 15.0
		}
		if durMax < durMin {
			durMax = durMin
		}
		rawExtDur := durMin + clamp01(u[3])*(durMax-durMin)
		extendedDurMin = c.ClampExtendedDuration(snapStep(rawExtDur, durMin, durMax, durStep))
		if guardrails.EnforceLowFat && guardrails.MaxDelayMin > 0 && extendedDurMin > guardrails.MaxDelayMin {
			extendedAllowed = false
			extendedU = 0
			extendedDurMin = 0
		}
	}

	// Parameter 6: extended wave start delay in [max(minExtStart, StartDelayMin), StartDelayMax] (StartDelayStepMin steps)
	extendedStartMin := 0
	if extendedAllowed {
		startMin := c.StartDelayMin()
		if startMin < 0 {
			startMin = 0
		}
		startMax := c.StartDelayMax()
		if guardrails.EnforceLowFat && guardrails.MaxDelayMin > 0 {
			maxWaveStart := guardrails.MaxDelayMin - extendedDurMin
			if maxWaveStart < startMax {
				startMax = maxWaveStart
			}
		}
		if startMax < startMin {
			extendedAllowed = false
			extendedU = 0
			extendedDurMin = 0
		} else {
			startStep := float64(c.StartDelayStepMin())
			if startStep <= 0 {
				startStep = 5.0
			}
			effMinExtStart := minExtStart
			if effMinExtStart < startMin {
				effMinExtStart = startMin
			}
			if effMinExtStart > startMax {
				effMinExtStart = startMax
			}
			extendedStartMin = effMinExtStart
			if len(u) >= 7 {
				rawExtStart := float64(effMinExtStart) + clamp01(u[6])*float64(startMax-effMinExtStart)
				extendedStartMin = snapStep(rawExtStart, float64(effMinExtStart), float64(startMax), startStep)
			}

			// Step 2.4: Enforce AllowRapidDuringExtended == false.
			if immediateU > 0 && extendedU > 0 && !c.AllowRapidDuringExtended() {
				immSimMin := 0
				if preBolusMin > 0 {
					immSimMin = preBolusMin
				}
				if immSimMin > extendedStartMin && immSimMin < extendedStartMin+extendedDurMin {
					neededStart := int(math.Ceil(float64(immSimMin)/startStep) * startStep)
					if neededStart <= startMax {
						extendedStartMin = neededStart
					} else {
						clampedPre := int(math.Floor(float64(extendedStartMin)/preStep) * preStep)
						if clampedPre < -maxPre {
							clampedPre = -maxPre
						}
						preBolusMin = clampedPre
					}
				}
			}
		}
	}

	// Parameter 5: follow-up timing.
	// Standard high-fat/protein mode: [minFollowUp, 300] min (15-min steps, default minFollowMin = 150).
	// Low-fat guardrail mode: capped so simulation delivery never exceeds MaxDelayMin (<= 60m).
	followUpMin := 150
	if guardrails.EnforceLowFat {
		mealShift := 0
		if preBolusMin < 0 {
			mealShift = -preBolusMin
		}
		minFollowRel := immWin - mealShift
		if minFollowRel < 15 {
			minFollowRel = 15
		}
		maxFollowRel := guardrails.MaxDelayMin - mealShift
		if extendedU > 0 {
			waveEndRel := extendedStartMin + extendedDurMin - mealShift
			if waveEndRel > minFollowRel {
				minFollowRel = waveEndRel
			}
		}
		if minFollowRel > maxFollowRel || maxFollowRel < 15 {
			followUpU = 0
			followUpMin = minFollowRel
		} else {
			followUpMin = minFollowRel
			if followUpU > 0 {
				rawFollowMin := float64(minFollowRel) + clamp01(u[5])*float64(maxFollowRel-minFollowRel)
				followUpMin = snapStep(rawFollowMin, float64(minFollowRel), float64(maxFollowRel), preStep)
			}
		}
	} else {
		minFollowMin := 150
		if extendedU > 0 {
			waveEndMin := extendedStartMin + extendedDurMin
			if waveEndMin > 300 {
				followUpU = 0
			} else if waveEndMin > minFollowMin {
				minFollowMin = waveEndMin
			}
		}
		followUpMin = minFollowMin
		if followUpU > 0 {
			rawFollowMin := float64(minFollowMin) + clamp01(u[5])*float64(300-minFollowMin)
			followUpMin = snapStep(rawFollowMin, float64(minFollowMin), 300.0, 15.0)
		}
	}

	rawTotal := immediateU + extendedU + followUpU
	capPenalty := 0.0
	if rawTotal > maxBolus && rawTotal > 0 {
		excess := rawTotal - maxBolus
		capPenalty = 1e6 * excess * excess
		scale := maxBolus / rawTotal
		immediateU = snapDose(immediateU*scale, c)
		extendedU = snapDose(extendedU*scale, c)
		followUpU = snapDose(followUpU*scale, c)
		if !guardrails.EnforceLowFat && followUpU < 1.0 {
			followUpU = 0
		}
		doses := []float64{immediateU, extendedU, followUpU}
		trimToMaxBolus(doses, maxBolus, c)
		immediateU, extendedU, followUpU = doses[0], doses[1], doses[2]
		if !guardrails.EnforceLowFat && followUpU < 1.0 {
			followUpU = 0
		}
	}

	if guardrails.EnforceLowFat {
		totalU := immediateU + extendedU + followUpU
		if totalU > 0 && immediateU < guardrails.MinUpfrontFraction*totalU-1e-9 {
			targetImm := math.Min(snapDoseCeil(totalU*guardrails.MinUpfrontFraction, c), maxBolus)
			cappedTotal := math.Min(totalU, maxBolus)
			rem := snapDose(math.Max(0, cappedTotal-targetImm), c)
			immediateU = targetImm
			tailSum := extendedU + followUpU
			if tailSum > 0 && rem > 0 {
				if extendedAllowed && extendedU > 0 && followUpU > 0 {
					extShare := extendedU / tailSum
					extendedU = snapDose(rem*extShare, c)
					followUpU = snapDose(math.Max(0, rem-extendedU), c)
				} else if extendedAllowed && extendedU > 0 {
					extendedU = rem
					followUpU = 0
				} else {
					extendedU = 0
					followUpU = rem
				}
			} else {
				extendedU = 0
				followUpU = 0
			}
			for finalTotal := immediateU + extendedU + followUpU; finalTotal > 0 && immediateU < guardrails.MinUpfrontFraction*finalTotal-1e-9; finalTotal = immediateU + extendedU + followUpU {
				step := c.BolusStepU()
				if step <= 0 {
					step = 0.1
				}
				if followUpU >= step-1e-9 {
					followUpU = snapDose(followUpU-step, c)
				} else if extendedU >= step-1e-9 {
					extendedU = snapDose(extendedU-step, c)
				} else {
					break
				}
			}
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
		DelayedUnits:   snapDose(extendedU+followUpU, c),
		DelayMin:       delayMin,
		PreBolusMin:    legacyPreBolus,
	}

	var parts []string
	if immediateU > 0 {
		parts = append(parts, fmt.Sprintf("Imm %sU @ %+dm", formatDoseU(immediateU, c), preBolusMin))
	}
	if extendedU > 0 {
		if extendedStartMin > 0 {
			parts = append(parts, fmt.Sprintf("Ext %sU/%dm (+%dm)", formatDoseU(extendedU, c), extendedDurMin, extendedStartMin))
		} else {
			parts = append(parts, fmt.Sprintf("Ext %sU/%dm", formatDoseU(extendedU, c), extendedDurMin))
		}
	}
	if followUpU > 0 {
		parts = append(parts, fmt.Sprintf("FU %sU @ +%dm", formatDoseU(followUpU, c), followUpMin))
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
	c := optCtx.effectiveConstraints()
	autoBasalActive := autoBasalActiveForContext(physModel, optCtx)
	extendedAllowed := c.ExtendedAllowed(autoBasalActive)
	maxBolus = effectiveMaxBolus(maxBolus, c)
	immWin := c.ImmediateWindowMin()
	if immWin <= 0 {
		immWin = ImmediateBolusWindowMin
	}

	residuals := prepareResiduals(history, horizonMin, enableLSTM)
	currentBG := physModel.GetBG()
	startBG, effectiveStartBG := startingBGForContext(physModel, optCtx)
	earlyZeroNadir := evaluateEarlyZeroNadir(
		physModel, background,
		mealCarbsG, mealSugarsG, mealFatG, mealProteinG, mealFiberG, mealGlycemicIndex, optCtx,
	)
	guardrails := ResolveMealSplitGuardrails(mealCarbsG, mealFatG, mealProteinG, startBG, optCtx)
	clampImmediate := !guardrails.EnforceLowFat && (startBG < 80.0 || effectiveStartBG < 80.0 || earlyZeroNadir < 75.0)
	minExtStart := 0
	if !guardrails.EnforceLowFat && (startBG < 80.0 || effectiveStartBG < 80.0) {
		minExtStart = immWin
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
	seedFrac := func(units float64) float64 {
		if maxBolus <= 0 {
			return 0
		}
		return clamp01(units / maxBolus)
	}
	uPreZero := float64(maxPre) / (float64(maxPre) + 45.0)

	var (
		bounds [][2]float64
		x0     []float64
	)
	expandCandidate := func(v []float64) []float64 { return v }
	if extendedAllowed {
		bounds = make([][2]float64, 7)
		for i := range bounds {
			bounds[i] = [2]float64{0.0, 1.0}
		}
		immSeed := seedFrac(0.40 * seedTotal)
		extSeed := seedFrac(0.40 * seedTotal)
		if clampImmediate {
			immSeed = 0.0
			extSeed = seedFrac(0.75 * seedTotal)
		} else if guardrails.EnforceLowFat {
			immSeed = seedFrac(0.85 * seedTotal)
			extSeed = seedFrac(0.15 * seedTotal)
		}
		preSeed := uPreZero
		durSeed := 0.50
		fuSeed := seedFrac(0.20 * seedTotal)
		fuTimeSeed := 0.40
		if guardrails.EnforceLowFat {
			preSeed = 0.80
			durSeed = 0.15
			fuSeed = 0.02
			fuTimeSeed = 0.25
		}
		x0 = []float64{
			preSeed,
			immSeed,
			extSeed,
			durSeed,
			fuSeed,
			fuTimeSeed,
			0.0, // default extended wave start at minExtStart
		}
	} else {
		// Extended waves are disabled (SupportsExtended == false or
		// AutoModeDisablesExtended with active auto-basal): collapse the 3
		// extended-wave dimensions (u[2] dose, u[3] duration, u[6] start) so
		// CMA-ES optimizes only deliverable discrete boluses {pre, imm, fu, fuMin}.
		bounds = make([][2]float64, 4)
		for i := range bounds {
			bounds[i] = [2]float64{0.0, 1.0}
		}
		immSeed := seedFrac(0.80 * seedTotal)
		fuSeed := seedFrac(0.20 * seedTotal)
		if clampImmediate {
			immSeed = 0.0
			fuSeed = seedFrac(0.80 * seedTotal)
		} else if guardrails.EnforceLowFat {
			immSeed = seedFrac(0.85 * seedTotal)
			fuSeed = seedFrac(0.15 * seedTotal)
		}
		preSeed := uPreZero
		fuTimeSeed := 0.40
		if guardrails.EnforceLowFat {
			preSeed = 0.80
			fuTimeSeed = 0.25
		}
		x0 = []float64{preSeed, immSeed, fuSeed, fuTimeSeed}
		expandCandidate = func(v []float64) []float64 {
			return []float64{v[0], v[1], 0.0, 0.0, v[2], v[3], 0.0}
		}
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
			schedules[i], plans[i], penalties[i], _ = decodeMultiWaveWithGuardrails(
				expandCandidate(u), maxBolus, maxPre, clampImmediate, minExtStart, c, autoBasalActive, guardrails,
			)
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

	bestSched, bestPlan, _, breakdown := decodeMultiWaveWithGuardrails(
		expandCandidate(bestU), maxBolus, maxPre, clampImmediate, minExtStart, c, autoBasalActive, guardrails,
	)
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
	feasibility := evaluateCMAESFeasibility(mealCarbsG, startBG, totalDose, metrics, optCtx)

	return CMAESBolusResult{
		Schedule:    bestSched,
		Plan:        bestPlan,
		Trajectory:  mergedTraj,
		RawCost:     rawCost,
		SearchCost:  bestSearchCost,
		TotalDose:   totalDose,
		Breakdown:   breakdown,
		Metrics:     metrics,
		Feasibility: feasibility,
		Evaluations: evals,
	}
}

func decodeSplitBolus(u []float64, horizonMin int, maxBolus float64, maxPreBolus int, clampImmediate bool) (DoseSchedule, BolusPlan, float64, string) {
	return decodeSplitBolusWithConstraints(u, horizonMin, maxBolus, maxPreBolus, clampImmediate, DefaultConstraints())
}

func decodeSplitBolusWithConstraints(
	u []float64,
	horizonMin int,
	maxBolus float64,
	maxPreBolus int,
	clampImmediate bool,
	c PumpConstraints,
) (DoseSchedule, BolusPlan, float64, string) {
	return decodeSplitBolusWithGuardrails(u, horizonMin, maxBolus, maxPreBolus, clampImmediate, c, MealSplitGuardrails{})
}

func decodeSplitBolusWithGuardrails(
	u []float64,
	horizonMin int,
	maxBolus float64,
	maxPreBolus int,
	clampImmediate bool,
	c PumpConstraints,
	guardrails MealSplitGuardrails,
) (DoseSchedule, BolusPlan, float64, string) {
	if c.IsZero() {
		c = DefaultConstraints()
	}
	maxBolus = effectiveMaxBolus(maxBolus, c)

	preStep := float64(c.StartDelayStepMin())
	if preStep <= 0 {
		preStep = 5.0
	}
	lateStep := float64(c.ExtendedStepMin())
	if lateStep <= 0 {
		lateStep = 15.0
	}
	immWin := c.ImmediateWindowMin()
	if immWin <= 0 {
		immWin = ImmediateBolusWindowMin
	}

	// Parameter 0: preBolusMin in [-45, maxPreBolus] using BolusPlan sign convention
	// (+ = pre-bolus before meal, - = post-bolus delay after meal).
	// Low-fat guardrails forbid post-meal delaying of the upfront bolus (lower bound = 0).
	minPre := -45.0
	if guardrails.EnforceLowFat {
		minPre = 0.0
	}
	rawPre := minPre + clamp01(u[0])*(float64(maxPreBolus)-minPre)
	preBolusMin := snapStep(rawPre, minPre, float64(maxPreBolus), preStep)

	immediateU := snapDose(clamp01(u[1])*maxBolus, c)
	if clampImmediate && !guardrails.EnforceLowFat {
		immediateU = 0
	}
	delayedU := snapDose(clamp01(u[2])*maxBolus, c)

	rawTotal := immediateU + delayedU
	capPenalty := 0.0
	if rawTotal > maxBolus && rawTotal > 0 {
		excess := rawTotal - maxBolus
		capPenalty = 1e6 * excess * excess
		scale := maxBolus / rawTotal
		immediateU = snapDose(immediateU*scale, c)
		delayedU = snapDose(delayedU*scale, c)
		doses := []float64{immediateU, delayedU}
		trimToMaxBolus(doses, maxBolus, c)
		immediateU, delayedU = doses[0], doses[1]
	}

	if guardrails.EnforceLowFat {
		totalU := immediateU + delayedU
		if totalU > 0 && immediateU < guardrails.MinUpfrontFraction*totalU-1e-9 {
			targetImm := math.Min(snapDoseCeil(totalU*guardrails.MinUpfrontFraction, c), maxBolus)
			cappedTotal := math.Min(totalU, maxBolus)
			immediateU = targetImm
			delayedU = snapDose(math.Max(0, cappedTotal-targetImm), c)
			for finalTotal := immediateU + delayedU; finalTotal > 0 && immediateU < guardrails.MinUpfrontFraction*finalTotal-1e-9; finalTotal = immediateU + delayedU {
				step := c.BolusStepU()
				if step <= 0 {
					step = 0.1
				}
				if delayedU >= step-1e-9 {
					delayedU = snapDose(delayedU-step, c)
				} else {
					break
				}
			}
		}
	}

	if immediateU == 0 {
		preBolusMin = 0
	}

	firstDoseMin := 0
	if preBolusMin < 0 {
		firstDoseMin = -preBolusMin
	}
	minDelay := firstDoseMin + 15
	if clampImmediate && !guardrails.EnforceLowFat && minDelay < immWin {
		minDelay = immWin
	}
	maxDelay := horizonMin - 180
	if maxDelay > 360 {
		maxDelay = 360
	}
	if guardrails.EnforceLowFat && guardrails.MaxDelayMin > 0 && guardrails.MaxDelayMin < maxDelay {
		maxDelay = guardrails.MaxDelayMin
	}
	if maxDelay < minDelay {
		maxDelay = minDelay
	}

	delayMin := 0
	if delayedU > 0 {
		rawDelay := float64(minDelay) + clamp01(u[3])*float64(maxDelay-minDelay)
		if rawDelay <= 60.0 {
			maxEarly := math.Min(60.0, float64(maxDelay))
			delayMin = snapStep(rawDelay, float64(minDelay), maxEarly, preStep)
		} else {
			delayMin = snapStep(rawDelay, float64(minDelay), float64(maxDelay), lateStep)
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
		breakdown = fmt.Sprintf("Imm %sU (pb=%+dm) + Del %sU @ +%dm", formatDoseU(immediateU, c), preBolusMin, formatDoseU(delayedU, c), delayMin)
	} else if immediateU > 0 {
		breakdown = fmt.Sprintf("Imm %sU (pb=%+dm)", formatDoseU(immediateU, c), preBolusMin)
	} else if delayedU > 0 {
		breakdown = fmt.Sprintf("Del %sU @ +%dm", formatDoseU(delayedU, c), delayMin)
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
	c := optCtx.effectiveConstraints()
	maxBolus = effectiveMaxBolus(maxBolus, c)
	immWin := c.ImmediateWindowMin()
	if immWin <= 0 {
		immWin = ImmediateBolusWindowMin
	}

	residuals := prepareResiduals(history, horizonMin, enableLSTM)
	currentBG := physModel.GetBG()
	startBG, effectiveStartBG := startingBGForContext(physModel, optCtx)
	earlyZeroNadir := evaluateEarlyZeroNadir(
		physModel, background,
		mealCarbsG, mealSugarsG, mealFatG, mealProteinG, mealFiberG, mealGlycemicIndex, optCtx,
	)
	guardrails := ResolveMealSplitGuardrails(mealCarbsG, mealFatG, mealProteinG, startBG, optCtx)
	clampImmediate := !guardrails.EnforceLowFat && (startBG < 80.0 || effectiveStartBG < 80.0 || earlyZeroNadir < 75.0)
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
	seedFrac := func(units float64) float64 {
		if maxBolus <= 0 {
			return 0
		}
		return clamp01(units / maxBolus)
	}
	uPreZero := 45.0 / (float64(maxPre) + 45.0)
	x0Broad := []float64{
		clamp01(uPreZero),
		seedFrac(0.60 * seedTotal),
		seedFrac(0.40 * seedTotal),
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
		seedFrac(0.50 * seedTotal),
		seedFrac(0.50 * seedTotal),
		0.12,
	}
	if clampImmediate {
		maxDelay := horizonMin - 180
		if maxDelay > 360 {
			maxDelay = 360
		}
		if maxDelay <= immWin {
			maxDelay = immWin + 1
		}
		span := float64(maxDelay - immWin)
		x0Broad = []float64{
			clamp01(uPreZero),
			0.0,
			seedFrac(seedTotal),
			clamp01((40.0 - float64(immWin)) / span),
		}
		x0Split = []float64{
			clamp01(uPreZero),
			0.0,
			seedFrac(0.80 * seedTotal),
			clamp01((25.0 - float64(immWin)) / span),
		}
	} else if guardrails.EnforceLowFat {
		x0Broad = []float64{
			0.0,
			seedFrac(0.85 * seedTotal),
			seedFrac(0.15 * seedTotal),
			0.35,
		}
		x0Split = []float64{
			0.33,
			seedFrac(seedTotal),
			0.0,
			0.0,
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
				schedules[i], plans[i], penalties[i], _ = decodeSplitBolusWithGuardrails(u, horizonMin, maxBolus, maxPre, clampImmediate, c, guardrails)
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

	bestSched, bestPlan, _, breakdown := decodeSplitBolusWithGuardrails(bestU, horizonMin, maxBolus, maxPre, clampImmediate, c, guardrails)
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
	feasibility := evaluateCMAESFeasibility(mealCarbsG, startBG, totalDose, metrics, optCtx)

	return CMAESBolusResult{
		Schedule:    bestSched,
		Plan:        bestPlan,
		Trajectory:  mergedTraj,
		RawCost:     rawCost,
		SearchCost:  bestSearchCost,
		TotalDose:   totalDose,
		Breakdown:   breakdown,
		Metrics:     metrics,
		Feasibility: feasibility,
		Evaluations: evals,
	}
}

func decodeBuckets(u []float64, maxBolus float64, maxPreBolus int) (DoseSchedule, float64, string) {
	return decodeBucketsWithConstraints(u, maxBolus, maxPreBolus, DefaultConstraints())
}

func decodeBucketsWithConstraints(u []float64, maxBolus float64, maxPreBolus int, c PumpConstraints) (DoseSchedule, float64, string) {
	return decodeBucketsWithGuardrails(u, maxBolus, maxPreBolus, c, MealSplitGuardrails{})
}

func decodeBucketsWithGuardrails(u []float64, maxBolus float64, maxPreBolus int, c PumpConstraints, guardrails MealSplitGuardrails) (DoseSchedule, float64, string) {
	if c.IsZero() {
		c = DefaultConstraints()
	}
	maxBolus = effectiveMaxBolus(maxBolus, c)
	immWin := c.ImmediateWindowMin()
	if immWin <= 0 {
		immWin = ImmediateBolusWindowMin
	}

	kCount := len(BucketTimes)
	slotU := make([]float64, kCount)
	rawTotal := 0.0

	for k := 0; k < kCount; k++ {
		if BucketTimes[k] < 0 && maxPreBolus < -BucketTimes[k] {
			slotU[k] = 0
			continue
		}
		if guardrails.EnforceLowFat && guardrails.MaxDelayMin > 0 && BucketTimes[k] > guardrails.MaxDelayMin {
			slotU[k] = 0
			continue
		}
		d := snapDose(clamp01(u[k])*maxBolus, c)
		slotU[k] = d
		rawTotal += d
	}

	capPenalty := 0.0
	if rawTotal > maxBolus && rawTotal > 0 {
		excess := rawTotal - maxBolus
		capPenalty = 1e6 * excess * excess
		scale := maxBolus / rawTotal
		for k := 0; k < kCount; k++ {
			slotU[k] = snapDose(slotU[k]*scale, c)
		}
		trimToMaxBolus(slotU, maxBolus, c)
	}

	if guardrails.EnforceLowFat {
		immU := 0.0
		totalU := 0.0
		for k, tMin := range BucketTimes {
			totalU += slotU[k]
			if tMin < immWin {
				immU += slotU[k]
			}
		}
		if totalU > 0 && immU < guardrails.MinUpfrontFraction*totalU-1e-9 {
			targetImm := math.Min(snapDoseCeil(totalU*guardrails.MinUpfrontFraction, c), maxBolus)
			need := targetImm - immU
			gained := 0.0
			for k := kCount - 1; k >= 0 && need > 1e-9; k-- {
				if BucketTimes[k] < immWin || slotU[k] <= 0 {
					continue
				}
				take := math.Min(slotU[k], need)
				newVal := snapDose(slotU[k]-take, c)
				diff := slotU[k] - newVal
				if diff > 0 {
					slotU[k] = newVal
					gained += diff
					need -= diff
				}
			}
			if gained > 0 && len(slotU) > 1 {
				slotU[1] = snapDose(slotU[1]+gained, c)
			}
		}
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
			parts = append(parts, fmt.Sprintf("%+dm:%sU", tMin, formatDoseU(slotU[k], c)))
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
	return OptimizeBolusBucketsCMAESWithContext(
		physModel, history, horizonMin, maxBolus,
		mealCarbsG, mealSugarsG, mealFatG, mealProteinG, mealFiberG, mealGlycemicIndex,
		enableLSTM, nil,
	)
}

// OptimizeBolusBucketsCMAESWithContext optimizes 11 non-negative 30-minute MPC
// bolus buckets under optional OptimizationContext constraints and ensemble settings.
func OptimizeBolusBucketsCMAESWithContext(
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
	optCtx *OptimizationContext,
) CMAESBolusResult {
	c := optCtx.effectiveConstraints()
	maxBolus = effectiveMaxBolus(maxBolus, c)

	residuals := prepareResiduals(history, horizonMin, enableLSTM)
	currentBG := physModel.GetBG()
	startBG, _ := startingBGForContext(physModel, optCtx)
	guardrails := ResolveMealSplitGuardrails(mealCarbsG, mealFatG, mealProteinG, startBG, optCtx)
	maxPre := MaxSafePreBolusForContext(currentBG, optCtx, mealCarbsG, mealFatG, mealGlycemicIndex)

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
		} else if guardrails.EnforceLowFat && guardrails.MaxDelayMin > 0 && BucketTimes[i] > guardrails.MaxDelayMin {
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
	if seedTotal > 0 && maxBolus > 0 {
		if guardrails.EnforceLowFat {
			x0[1] = clamp01((0.85 * seedTotal) / maxBolus)
			x0[2] = clamp01((0.15 * seedTotal) / maxBolus)
		} else {
			// Spread gently across t=0..120m (indices 1..5)
			weights := []float64{0, 0.30, 0.25, 0.20, 0.15, 0.10}
			for idx, w := range weights {
				x0[idx] = clamp01((w * seedTotal) / maxBolus)
			}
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
			schedules[i], penalties[i], _ = decodeBucketsWithGuardrails(u, maxBolus, maxPre, c, guardrails)
		}
		evals += len(candidates)
		return parallelEvaluateSchedulesWithContext(
			schedules, penalties, physModel, horizonMin, residuals,
			mealCarbsG, mealSugarsG, mealFatG, mealProteinG, mealFiberG, mealGlycemicIndex, optCtx,
		)
	}, x0, opts)

	bestSched, _, breakdown := decodeBucketsWithGuardrails(bestU, maxBolus, maxPre, c, guardrails)
	scratch := solver.NewScratchBuffer(len(physModel.GetStateVector()))
	bucketRollout := PredictScheduleFast
	if optCtx != nil && optCtx.UsePlasmaBG {
		bucketRollout = PredictScheduleFastPlasma
	}
	physTraj := bucketRollout(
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
