package optimizer

import (
	"fmt"
	"math"
	"strings"
	"time"

	"betadaemon/core/model/stubbington"
	"betadaemon/core/mpc"
	"betadaemon/core/solver"
)

const (
	// FastingFFABaseline is the Stubbington fasting steady-state plasma FFA level (mg/dL eq).
	// Arm 3a fix: basal lipolysis is scaled 2/3 (3.75 → 2.50) so the fasting equilibrium
	// stays 450 mg under the 1.5× slower clearance tail (2.50 × clearanceTau 180). The
	// interim 675 mg value (3.75 × 180) applied ~13% muscle / ~8% hepatic FFA resistance
	// even when fully fasted; 450 keeps the physics-decay tail criterion satisfiable.
	FastingFFABaseline = 450.0

	// DefaultWarmupSteps is the default 4h pre-meal warmup (48 x 5-min steps).
	DefaultWarmupSteps = 48
	// MinExtendedWarmupSteps is the minimum extended 6h warmup (72 x 5-min steps) when prior events contaminate 4h.
	MinExtendedWarmupSteps = 72
	// MaxWarmupSteps is the hard 8h warmup cap (96 x 5-min steps).
	MaxWarmupSteps = 96
	// WarmupBufferSteps is the 1h pre-event buffer (12 x 5-min steps) prepended before an earlier contaminating event.
	WarmupBufferSteps = 12

	// DefaultTailSteps is the default 6h post-meal evaluation horizon (72 x 5-min steps).
	DefaultTailSteps = 72
	// MinHeavyTailSteps is the minimum 10h tail (120 x 5-min steps) for heavy-fat/high-protein meals.
	MinHeavyTailSteps = 120
	// MaxTailSteps is the maximum 12h tail (144 x 5-min steps) for heavy-fat/high-protein meals or slow decay.
	MaxTailSteps = 144

	// LegacyFixedContextSteps and LegacyFixedEvalSteps preserve backward-compatible 6h+6h windows.
	LegacyFixedContextSteps = 72
	LegacyFixedEvalSteps    = 72
	DefaultMinEvalSteps     = 6
)

// DynamicWindowConfig configures dynamic pre-meal warmup and post-meal tail sizing.
type DynamicWindowConfig struct {
	UseDynamicBounds bool

	// Pre-meal warmup sizing (5-min steps)
	DefaultWarmupSteps     int
	MinExtendedWarmupSteps int
	MaxWarmupSteps         int
	WarmupBufferSteps      int
	PriorMealCarbThreshG   float64
	PriorMealFatThreshG    float64
	PriorBolusThreshU      float64

	// Post-meal tail sizing (5-min steps)
	DefaultTailSteps    int
	MinHeavyTailSteps   int
	MaxTailSteps        int
	HeavyFatThreshG     float64
	HeavyProteinThreshG float64
	MaxMacroScaleG      float64
	DecayThresholdFrac  float64
	MinEvalSteps        int

	// Physics decay check parameters
	UsePhysicsDecay bool
	WeightKg        float64
	ModelParams     []float64
	AutoBasal       bool
}

// DefaultDynamicWindowConfig returns the production dynamic warmup/tail configuration:
// 4h default warmup (extending to 6-8h on prior meals/boluses), 6h default tail
// (extending to 10-12h on fat/protein >= 30g or until COB/FFA decay within 5% of baseline).
func DefaultDynamicWindowConfig() DynamicWindowConfig {
	return DynamicWindowConfig{
		UseDynamicBounds:       true,
		DefaultWarmupSteps:     DefaultWarmupSteps,
		MinExtendedWarmupSteps: MinExtendedWarmupSteps,
		MaxWarmupSteps:         MaxWarmupSteps,
		WarmupBufferSteps:      WarmupBufferSteps,
		PriorMealCarbThreshG:   20.0,
		PriorMealFatThreshG:    15.0,
		PriorBolusThreshU:      1.0,
		DefaultTailSteps:       DefaultTailSteps,
		MinHeavyTailSteps:      MinHeavyTailSteps,
		MaxTailSteps:           MaxTailSteps,
		HeavyFatThreshG:        30.0,
		HeavyProteinThreshG:    30.0,
		MaxMacroScaleG:         55.0,
		DecayThresholdFrac:     0.05,
		MinEvalSteps:           DefaultMinEvalSteps,
		UsePhysicsDecay:        true,
		WeightKg:               81.87,
	}
}

// FixedWindowConfig returns a backward-compatible fixed 6h context / 6h eval configuration.
func FixedWindowConfig() DynamicWindowConfig {
	return DynamicWindowConfig{
		UseDynamicBounds:   false,
		DefaultWarmupSteps: LegacyFixedContextSteps,
		DefaultTailSteps:   LegacyFixedEvalSteps,
		MinEvalSteps:       DefaultMinEvalSteps,
	}
}

func (c DynamicWindowConfig) normalized() DynamicWindowConfig {
	if c.DefaultWarmupSteps <= 0 {
		if c.UseDynamicBounds {
			c.DefaultWarmupSteps = DefaultWarmupSteps
		} else {
			c.DefaultWarmupSteps = LegacyFixedContextSteps
		}
	}
	if c.MinExtendedWarmupSteps <= 0 {
		c.MinExtendedWarmupSteps = MinExtendedWarmupSteps
	}
	if c.MaxWarmupSteps <= 0 {
		c.MaxWarmupSteps = MaxWarmupSteps
	}
	if c.MaxWarmupSteps < c.DefaultWarmupSteps {
		c.MaxWarmupSteps = c.DefaultWarmupSteps
	}
	if c.MinExtendedWarmupSteps < c.DefaultWarmupSteps {
		c.MinExtendedWarmupSteps = c.DefaultWarmupSteps
	}
	if c.MinExtendedWarmupSteps > c.MaxWarmupSteps {
		c.MinExtendedWarmupSteps = c.MaxWarmupSteps
	}
	if c.WarmupBufferSteps <= 0 {
		c.WarmupBufferSteps = WarmupBufferSteps
	}
	if c.PriorMealCarbThreshG <= 0 {
		c.PriorMealCarbThreshG = 20.0
	}
	if c.PriorMealFatThreshG <= 0 {
		c.PriorMealFatThreshG = 15.0
	}
	if c.PriorBolusThreshU <= 0 {
		c.PriorBolusThreshU = 1.0
	}
	if c.DefaultTailSteps <= 0 {
		c.DefaultTailSteps = DefaultTailSteps
	}
	if c.MinHeavyTailSteps <= 0 {
		c.MinHeavyTailSteps = MinHeavyTailSteps
	}
	if c.MaxTailSteps <= 0 {
		c.MaxTailSteps = MaxTailSteps
	}
	if c.MaxTailSteps < c.DefaultTailSteps {
		c.MaxTailSteps = c.DefaultTailSteps
	}
	if c.MinHeavyTailSteps < c.DefaultTailSteps {
		c.MinHeavyTailSteps = c.DefaultTailSteps
	}
	if c.MinHeavyTailSteps > c.MaxTailSteps {
		c.MinHeavyTailSteps = c.MaxTailSteps
	}
	if c.HeavyFatThreshG <= 0 {
		c.HeavyFatThreshG = 30.0
	}
	if c.HeavyProteinThreshG <= 0 {
		c.HeavyProteinThreshG = 30.0
	}
	if c.MaxMacroScaleG <= c.HeavyFatThreshG {
		c.MaxMacroScaleG = c.HeavyFatThreshG + 25.0
	}
	if c.DecayThresholdFrac <= 0 {
		c.DecayThresholdFrac = 0.05
	}
	if c.MinEvalSteps <= 0 {
		c.MinEvalSteps = DefaultMinEvalSteps
	}
	if c.WeightKg <= 0 {
		c.WeightKg = 81.87
	}
	if len(c.ModelParams) == 0 {
		c.ModelParams = DefaultStubbingtonParams()
	}
	return c
}

// DynamicWindowBounds describes the resolved context/eval slice indices and diagnostic metadata.
type DynamicWindowBounds struct {
	ContextStartIdx      int
	EvalStartIdx         int
	EvalEndIdx           int
	WarmupSteps          int
	TailSteps            int
	RequestedTailSteps   int
	MacroTailSteps       int
	PhysicsTailSteps     int
	AnchorCarbsG         float64
	AnchorFatG           float64
	AnchorProteinG       float64
	PriorContamination   bool
	PriorEventAgeMin     int
	PriorEventDetail     string
	TruncatedByExclusion bool
	TruncatedByObs       bool
	Excluded             bool
	ExclusionReason      string
}

// ComputeStubbingtonCOBG returns total carbohydrates on board (grams) across all 5
// carbohydrate gut compartments of the Stubbington-Padova state vector.
func ComputeStubbingtonCOBG(s []float64) float64 {
	if len(s) <= stubbington.StateQsto_LipidBound {
		return 0
	}
	cobG := (s[stubbington.StateQsto1Carb] + s[stubbington.StateQsto1_Antrum] +
		s[stubbington.StateQsto_LipidBound] + s[stubbington.StateQsto2Carb] +
		s[stubbington.StateQgutCarb]) / 1000.0
	if cobG < 0 {
		return 0
	}
	return cobG
}

func parseStepTimestamp(raw string) (time.Time, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return time.Time{}, false
	}
	if ts, err := time.Parse(time.RFC3339Nano, raw); err == nil {
		return ts.UTC(), true
	}
	if ts, err := time.Parse(time.RFC3339, raw); err == nil {
		return ts.UTC(), true
	}
	if ts, err := time.Parse("2006-01-02 15:04:05", raw); err == nil {
		return ts.UTC(), true
	}
	return time.Time{}, false
}

func stepOverlapsExclusions(stepTS time.Time, exclusions []ExclusionInterval) bool {
	if stepTS.IsZero() || len(exclusions) == 0 {
		return false
	}
	stepStart := stepTS.UTC()
	stepEnd := stepStart.Add(5 * time.Minute)
	for _, ex := range exclusions {
		if ex.Start.IsZero() || ex.End.IsZero() {
			continue
		}
		exStart := ex.Start.UTC()
		exEnd := ex.End.UTC()
		if !exEnd.After(exStart) {
			continue
		}
		if stepStart.Before(exEnd) && stepEnd.After(exStart) {
			return true
		}
	}
	return false
}

func detectUseHasBG(steps []mpc.TimeStep) bool {
	for _, step := range steps {
		if step.HasBG {
			return true
		}
	}
	return false
}

// ComputeDynamicWindowBounds computes adaptive pre-meal warmup and post-meal tail bounds
// around evalStartIdx in timeline, honoring exclusion_windows and BG/CGM availability.
func ComputeDynamicWindowBounds(timeline []mpc.TimeStep, evalStartIdx int, cfg DynamicWindowConfig, exclusions ...ExclusionInterval) DynamicWindowBounds {
	cfg = cfg.normalized()
	bounds := DynamicWindowBounds{
		EvalStartIdx: evalStartIdx,
	}

	if evalStartIdx <= 0 || evalStartIdx >= len(timeline) {
		bounds.Excluded = true
		bounds.ExclusionReason = "invalid evalStartIdx"
		return bounds
	}

	// 1. Aggregate anchor meal macros around evalStartIdx: [evalStartIdx-2, evalStartIdx+9)
	// covers both t=0 and t+5m anchors as well as spreadMealMacros multi-bucket meals,
	// while avoiding separate meals >= 55m later.
	anchorStart := evalStartIdx - 2
	if anchorStart < 0 {
		anchorStart = 0
	}
	anchorEnd := evalStartIdx + 9
	if anchorEnd > len(timeline) {
		anchorEnd = len(timeline)
	}
	for i := anchorStart; i < anchorEnd; i++ {
		bounds.AnchorCarbsG += timeline[i].CarbsG
		bounds.AnchorFatG += timeline[i].FatG
		bounds.AnchorProteinG += timeline[i].ProteinG
	}

	// 2. Dynamic Warmup (Pre-Meal Anchor)
	warmupSteps := cfg.DefaultWarmupSteps
	if cfg.UseDynamicBounds {
		scanStart := evalStartIdx - cfg.MaxWarmupSteps
		if scanStart < 0 {
			scanStart = 0
		}
		scanEnd := evalStartIdx - cfg.DefaultWarmupSteps + 6
		if scanEnd > evalStartIdx {
			scanEnd = evalStartIdx
		}

		earliestQualifyingIdx := -1
		var detail string

		// Cluster contiguous/spread prior meals (separated by <= 6 steps = 30 min).
		if scanEnd > scanStart {
			inMealCluster := false
			clusterStart := -1
			lastMealStep := -1
			var clusterCarbs, clusterFat float64
			flushMeal := func() {
				if !inMealCluster {
					return
				}
				ageSteps := evalStartIdx - clusterStart
				if ageSteps >= cfg.DefaultWarmupSteps && ageSteps <= cfg.MaxWarmupSteps &&
					(clusterCarbs >= cfg.PriorMealCarbThreshG || clusterFat >= cfg.PriorMealFatThreshG) {
					if earliestQualifyingIdx == -1 || clusterStart < earliestQualifyingIdx {
						earliestQualifyingIdx = clusterStart
						detail = fmt.Sprintf("meal %.0fgC/%.0fgF at -%.1fh", clusterCarbs, clusterFat, float64(ageSteps)*5.0/60.0)
					}
				}
				inMealCluster = false
				clusterStart = -1
				lastMealStep = -1
				clusterCarbs = 0
				clusterFat = 0
			}
			for i := scanStart; i < scanEnd; i++ {
				s := timeline[i]
				if s.CarbsG > 0 || s.FatG > 0 || s.ProteinG > 0 {
					if inMealCluster && i-lastMealStep <= 6 {
						clusterCarbs += s.CarbsG
						clusterFat += s.FatG
						lastMealStep = i
					} else {
						flushMeal()
						inMealCluster = true
						clusterStart = i
						lastMealStep = i
						clusterCarbs = s.CarbsG
						clusterFat = s.FatG
					}
				} else if inMealCluster && i-lastMealStep > 6 {
					flushMeal()
				}
			}
			flushMeal()

			// Cluster prior boluses (discrete + extended wave insulin, separated by <= 6 steps).
			inBolusCluster := false
			bClusterStart := -1
			lastBolusStep := -1
			var clusterUnits float64
			flushBolus := func() {
				if !inBolusCluster {
					return
				}
				ageSteps := evalStartIdx - bClusterStart
				if ageSteps >= cfg.DefaultWarmupSteps && ageSteps <= cfg.MaxWarmupSteps &&
					clusterUnits >= cfg.PriorBolusThreshU {
					if earliestQualifyingIdx == -1 || bClusterStart < earliestQualifyingIdx {
						earliestQualifyingIdx = bClusterStart
						detail = fmt.Sprintf("bolus %.1fU at -%.1fh", clusterUnits, float64(ageSteps)*5.0/60.0)
					}
				}
				inBolusCluster = false
				bClusterStart = -1
				lastBolusStep = -1
				clusterUnits = 0
			}
			for i := scanStart; i < scanEnd; i++ {
				s := timeline[i]
				stepUnits := s.ActiveInsulin + s.ExtendedInsulinUHr*(5.0/60.0)
				if stepUnits > 0 {
					if inBolusCluster && i-lastBolusStep <= 6 {
						clusterUnits += stepUnits
						lastBolusStep = i
					} else {
						flushBolus()
						inBolusCluster = true
						bClusterStart = i
						lastBolusStep = i
						clusterUnits = stepUnits
					}
				} else if inBolusCluster && i-lastBolusStep > 6 {
					flushBolus()
				}
			}
			flushBolus()
		}

		if earliestQualifyingIdx >= 0 {
			ageSteps := evalStartIdx - earliestQualifyingIdx
			bounds.PriorContamination = true
			bounds.PriorEventAgeMin = ageSteps * 5
			bounds.PriorEventDetail = detail
			warmupSteps = ageSteps + cfg.WarmupBufferSteps
			if warmupSteps < cfg.MinExtendedWarmupSteps {
				warmupSteps = cfg.MinExtendedWarmupSteps
			}
			if warmupSteps > cfg.MaxWarmupSteps {
				warmupSteps = cfg.MaxWarmupSteps
			}
		}
	}

	contextStartIdx := evalStartIdx - warmupSteps
	if contextStartIdx < 0 {
		contextStartIdx = 0
	}

	// If an exclusion overlaps the extended pre-4h warmup region, trim warmup forward
	// past the exclusion (up to the 4h default boundary) rather than dropping the window.
	if len(exclusions) > 0 {
		defaultCtxStart := evalStartIdx - cfg.DefaultWarmupSteps
		if defaultCtxStart < 0 {
			defaultCtxStart = 0
		}
		if contextStartIdx < defaultCtxStart {
			for i := defaultCtxStart - 1; i >= contextStartIdx; i-- {
				if ts, ok := parseStepTimestamp(timeline[i].Timestamp); ok && stepOverlapsExclusions(ts, exclusions) {
					contextStartIdx = i + 1
					break
				}
			}
		}
		for i := contextStartIdx; i < evalStartIdx; i++ {
			if ts, ok := parseStepTimestamp(timeline[i].Timestamp); ok && stepOverlapsExclusions(ts, exclusions) {
				bounds.Excluded = true
				bounds.ExclusionReason = "exclusion overlaps pre-meal warmup"
				break
			}
		}
	}

	bounds.ContextStartIdx = contextStartIdx
	bounds.WarmupSteps = evalStartIdx - contextStartIdx

	// 3. Dynamic Tail (Post-Meal Horizon)
	requestedTail := cfg.DefaultTailSteps
	if cfg.UseDynamicBounds {
		macroTail := cfg.DefaultTailSteps
		if bounds.AnchorFatG >= cfg.HeavyFatThreshG || bounds.AnchorProteinG >= cfg.HeavyProteinThreshG {
			span := math.Max(1.0, cfg.MaxMacroScaleG-cfg.HeavyFatThreshG)
			fatFrac := (bounds.AnchorFatG - cfg.HeavyFatThreshG) / span
			protSpan := math.Max(1.0, cfg.MaxMacroScaleG-cfg.HeavyProteinThreshG)
			protFrac := (bounds.AnchorProteinG - cfg.HeavyProteinThreshG) / protSpan
			frac := math.Max(fatFrac, protFrac)
			if frac < 0 {
				frac = 0
			} else if frac > 1 {
				frac = 1
			}
			macroTail = cfg.MinHeavyTailSteps + int(math.Round(frac*float64(cfg.MaxTailSteps-cfg.MinHeavyTailSteps)))
		}
		bounds.MacroTailSteps = macroTail

		physicsTail := 0
		if cfg.UsePhysicsDecay && (bounds.AnchorCarbsG > 0 || bounds.AnchorFatG > 0 || bounds.AnchorProteinG > 0) {
			physicsTail = estimatePhysicsDecayTailSteps(timeline, contextStartIdx, evalStartIdx, anchorEnd, cfg)
		}
		bounds.PhysicsTailSteps = physicsTail

		requestedTail = macroTail
		if physicsTail > requestedTail {
			requestedTail = physicsTail
		}
		if requestedTail < cfg.DefaultTailSteps {
			requestedTail = cfg.DefaultTailSteps
		}
		if requestedTail > cfg.MaxTailSteps {
			requestedTail = cfg.MaxTailSteps
		}
	} else {
		bounds.MacroTailSteps = cfg.DefaultTailSteps
	}
	bounds.RequestedTailSteps = requestedTail

	// 4. Clean Truncation & Hygiene
	evalEndIdx := evalStartIdx + requestedTail
	if evalEndIdx > len(timeline) {
		evalEndIdx = len(timeline)
		bounds.TruncatedByObs = true
	}

	if len(exclusions) > 0 {
		for i := evalStartIdx; i < evalEndIdx; i++ {
			if ts, ok := parseStepTimestamp(timeline[i].Timestamp); ok && stepOverlapsExclusions(ts, exclusions) {
				evalEndIdx = i
				bounds.TruncatedByExclusion = true
				break
			}
		}
	}

	// Trim trailing steps that have no BG/CGM observations.
	if evalEndIdx > evalStartIdx {
		useHasBG := detectUseHasBG(timeline[contextStartIdx:evalEndIdx])
		lastObsIdx := -1
		for i := evalEndIdx - 1; i >= evalStartIdx; i-- {
			if hasObservation(timeline[i], useHasBG) {
				lastObsIdx = i
				break
			}
		}
		if lastObsIdx < 0 {
			evalEndIdx = evalStartIdx
			bounds.TruncatedByObs = true
			if !bounds.Excluded {
				bounds.Excluded = true
				bounds.ExclusionReason = "no BG/CGM observations in eval window"
			}
		} else if lastObsIdx+1 < evalEndIdx {
			evalEndIdx = lastObsIdx + 1
			bounds.TruncatedByObs = true
		}
	}

	bounds.EvalEndIdx = evalEndIdx
	bounds.TailSteps = evalEndIdx - evalStartIdx
	if !bounds.Excluded && bounds.TailSteps < cfg.MinEvalSteps {
		bounds.Excluded = true
		if bounds.TruncatedByExclusion {
			bounds.ExclusionReason = "eval tail truncated below minimum steps by exclusion window"
		} else {
			bounds.ExclusionReason = "insufficient post-meal BG/CGM observations"
		}
	}

	return bounds
}

func estimatePhysicsDecayTailSteps(timeline []mpc.TimeStep, contextStartIdx, evalStartIdx, anchorEnd int, cfg DynamicWindowConfig) int {
	if contextStartIdx < 0 || evalStartIdx <= contextStartIdx || evalStartIdx >= len(timeline) {
		return cfg.DefaultTailSteps
	}

	useHasBG := detectUseHasBG(timeline[contextStartIdx:evalStartIdx])
	startingBG := 110.0
	startIdx := contextStartIdx
	for i := contextStartIdx; i < evalStartIdx; i++ {
		if hasObservation(timeline[i], useHasBG) {
			startingBG = timeline[i].BGError
			startIdx = i
			break
		}
	}

	basalRate := timeline[startIdx].BasalRateUHr
	if basalRate <= 0 {
		basalRate = 0.75
	}
	m := stubbington.NewStubbingtonModel(cfg.WeightKg, 110.0, basalRate, timeline[startIdx].TimeSinceMeal)
	m.ApplyTuning(cfg.ModelParams)
	m.EnableAutoBasal = cfg.AutoBasal
	m.InjectBG(startingBG)

	scratch := solver.NewScratchBuffer(stubbington.NumStates)
	var recentBGs []float64
	for i := startIdx; i < evalStartIdx; i++ {
		step := timeline[i]
		applyReplayStep(m, step, nil, nil)
		if hasObservation(step, useHasBG) {
			recentBGs = append(recentBGs, step.BGError)
			if len(recentBGs) > 3 {
				recentBGs = recentBGs[1:]
			}
		}
		for t := 0.0; t < 5.0; t += 1.0 {
			next := solver.IntegrateFast(t, m.GetStateVector(), 1.0, m.EquationsInto, scratch)
			m.SetStateVector(next)
		}
	}

	if len(recentBGs) > 0 {
		latestBG := recentBGs[len(recentBGs)-1]
		rate := 0.0
		if len(recentBGs) == 3 {
			rate = (recentBGs[2] - recentBGs[0]) / 10.0
		} else if len(recentBGs) == 2 {
			rate = (recentBGs[1] - recentBGs[0]) / 5.0
		}
		m.InjectBGWithRate(latestBG, rate)
	}

	peakCOB := ComputeStubbingtonCOBG(m.State)
	ffaExcessThresh := cfg.DecayThresholdFrac * FastingFFABaseline

	lastTemplateStep := timeline[evalStartIdx-1]
	for stepOffset := 0; stepOffset < cfg.MaxTailSteps; stepOffset++ {
		idx := evalStartIdx + stepOffset
		var step mpc.TimeStep
		if idx < len(timeline) {
			step = timeline[idx]
			lastTemplateStep = step
		} else {
			step = lastTemplateStep
			step.CarbsG = 0
			step.SugarsG = 0
			step.FatG = 0
			step.ProteinG = 0
			step.FiberG = 0
			step.ActiveInsulin = 0
			step.ExtendedInsulinUHr = 0
		}

		// Only inject anchor meal macros (avoid letting later unrelated meals extend this anchor's tail).
		if idx >= anchorEnd {
			step.CarbsG = 0
			step.SugarsG = 0
			step.FatG = 0
			step.ProteinG = 0
			step.FiberG = 0
			step.GlycemicIndex = 0
		}

		applyReplayStep(m, step, nil, nil)
		if cob := ComputeStubbingtonCOBG(m.State); cob > peakCOB {
			peakCOB = cob
		}

		for t := 0.0; t < 5.0; t += 1.0 {
			next := solver.IntegrateFast(t, m.GetStateVector(), 1.0, m.EquationsInto, scratch)
			m.SetStateVector(next)
		}

		cob := ComputeStubbingtonCOBG(m.State)
		if cob > peakCOB {
			peakCOB = cob
		}

		tailStep := stepOffset + 1
		if tailStep >= cfg.DefaultTailSteps {
			cobThresh := math.Max(1.0, cfg.DecayThresholdFrac*peakCOB)
			ffaExcess := math.Max(0.0, m.State[stubbington.StatePlasmaFFA]-FastingFFABaseline)
			if cob <= cobThresh && ffaExcess <= ffaExcessThresh {
				return tailStep
			}
		}
	}

	return cfg.MaxTailSteps
}

// BuildDynamicCalibrationWindow computes dynamic bounds and slices a CalibrationWindow if valid.
func BuildDynamicCalibrationWindow(timeline []mpc.TimeStep, evalStartIdx int, cfg DynamicWindowConfig, exclusions ...ExclusionInterval) (CalibrationWindow, DynamicWindowBounds, bool) {
	bounds := ComputeDynamicWindowBounds(timeline, evalStartIdx, cfg, exclusions...)
	if bounds.Excluded || bounds.WarmupSteps <= 0 || bounds.TailSteps < cfg.normalized().MinEvalSteps {
		return CalibrationWindow{}, bounds, false
	}
	return CalibrationWindow{
		Context: timeline[bounds.ContextStartIdx:bounds.EvalStartIdx],
		Eval:    timeline[bounds.EvalStartIdx:bounds.EvalEndIdx],
	}, bounds, true
}
