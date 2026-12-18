package mpc

import "math"

// Clinical safety thresholds guarding low-fat, low-protein carbohydrate meals
// against delayed-only or overly late split-bolus schedules.
const (
	LowFatMealMinCarbsG      = 15.0
	LowFatMealMaxFatG        = 15.0
	LowFatMealMaxProteinG    = 15.0
	LowFatMinUpfrontFraction = 0.70
	LowFatMaxDelayMin        = 60
	LowFatHypoBypassBG       = 75.0
	LowFatHypoBypassSlope    = -0.5
)

// MealSplitGuardrails describes timing and upfront-fraction constraints for
// split and extended bolus optimizers based on meal macros and hypo status.
type MealSplitGuardrails struct {
	EnforceLowFat      bool
	HypoDelayException bool
	MinUpfrontFraction float64
	MaxDelayMin        int
}

// ResolveMealSplitGuardrails determines whether low-fat upfront/delay limits
// apply for the given meal macros, current glucose, and velocity context.
// Hypo protection remains unrestricted when BG < 75 mg/dL and actively falling
// (BGSlopeMgDlMin < -0.5 mg/dL/min).
func ResolveMealSplitGuardrails(mealCarbsG, mealFatG, mealProteinG, currentBG float64, optCtx *OptimizationContext) MealSplitGuardrails {
	if mealCarbsG < LowFatMealMinCarbsG || mealFatG >= LowFatMealMaxFatG || mealProteinG >= LowFatMealMaxProteinG {
		return MealSplitGuardrails{}
	}
	slope := 0.0
	if optCtx != nil {
		slope = optCtx.BGSlopeMgDlMin
	}
	if currentBG < LowFatHypoBypassBG && slope < LowFatHypoBypassSlope {
		return MealSplitGuardrails{
			HypoDelayException: true,
		}
	}
	return MealSplitGuardrails{
		EnforceLowFat:      true,
		MinUpfrontFraction: LowFatMinUpfrontFraction,
		MaxDelayMin:        LowFatMaxDelayMin,
	}
}

func snapDoseCeil(u float64, c PumpConstraints) float64 {
	if u <= 0 {
		return 0
	}
	if c.IsZero() {
		c = DefaultConstraints()
	}
	step := c.BolusStepU()
	if step <= 0 {
		step = 0.1
	}
	ceiled := math.Ceil((u-1e-9)/step) * step
	d := snapDose(ceiled, c)
	if minU := c.MinBolusU(); minU > 0 && d < minU {
		return snapDose(minU, c)
	}
	return d
}

// EnforceLowFatScheduleGuardrails ensures a post-processed DoseSchedule for a
// low-fat, low-protein meal satisfies the upfront fraction floor and max delay
// bound without exceeding the schedule's total insulin dose.
func EnforceLowFatScheduleGuardrails(sched *DoseSchedule, g MealSplitGuardrails, c PumpConstraints) {
	if sched == nil || !g.EnforceLowFat {
		return
	}
	if c.IsZero() {
		c = DefaultConstraints()
	}
	totalU := sched.TotalUnits()
	if totalU <= 0 {
		return
	}
	immWin := c.ImmediateWindowMin()
	if immWin <= 0 {
		immWin = ImmediateBolusWindowMin
	}
	mealStart := sched.EffectiveMealStartMin()

	// Clamp any delayed bolus or wave finishing past MaxDelayMin.
	if g.MaxDelayMin > 0 {
		for i := range sched.Boluses {
			simT := sched.Boluses[i].AtMin + mealStart
			if simT >= immWin && simT > g.MaxDelayMin {
				sched.Boluses[i].AtMin = g.MaxDelayMin - mealStart
			}
		}
		keptWaves := make([]ExtendedWave, 0, len(sched.ExtendedWaves))
		foldedToImm := 0.0
		for _, w := range sched.ExtendedWaves {
			if w.TotalUnits <= 0 || w.DurationMin <= 0 {
				continue
			}
			if w.DurationMin > g.MaxDelayMin {
				foldedToImm += w.TotalUnits
				continue
			}
			wStartSim := w.StartMin + mealStart
			if wStartSim+w.DurationMin > g.MaxDelayMin {
				w.StartMin = g.MaxDelayMin - w.DurationMin - mealStart
			}
			keptWaves = append(keptWaves, w)
		}
		sched.ExtendedWaves = keptWaves
		if foldedToImm > 0 {
			addImmediateDose(sched, foldedToImm, mealStart, immWin, c)
		}
	}

	totalU = sched.TotalUnits()
	if totalU <= 0 {
		return
	}
	immU := immediateUnitsWithWindow(*sched, mealStart, immWin)
	minImmU := snapDoseCeil(totalU*g.MinUpfrontFraction, c)
	if minImmU > totalU {
		minImmU = snapDose(totalU, c)
	}
	if immU+1e-9 >= minImmU {
		return
	}

	need := minImmU - immU
	gained := 0.0

	for i := len(sched.ExtendedWaves) - 1; i >= 0 && need > 1e-9; i-- {
		w := &sched.ExtendedWaves[i]
		if w.TotalUnits <= 0 {
			continue
		}
		take := math.Min(w.TotalUnits, need)
		newW := snapDose(w.TotalUnits-take, c)
		diff := w.TotalUnits - newW
		if diff > 0 {
			w.TotalUnits = newW
			gained += diff
			need -= diff
		}
	}
	keptWaves := make([]ExtendedWave, 0, len(sched.ExtendedWaves))
	for _, w := range sched.ExtendedWaves {
		if w.TotalUnits > 0 && w.DurationMin > 0 {
			keptWaves = append(keptWaves, w)
		}
	}
	sched.ExtendedWaves = keptWaves

	for i := len(sched.Boluses) - 1; i >= 0 && need > 1e-9; i-- {
		b := &sched.Boluses[i]
		if b.Units <= 0 || b.AtMin+mealStart < immWin {
			continue
		}
		take := math.Min(b.Units, need)
		newB := snapDose(b.Units-take, c)
		diff := b.Units - newB
		if diff > 0 {
			b.Units = newB
			gained += diff
			need -= diff
		}
	}
	keptBoluses := make([]DiscreteBolus, 0, len(sched.Boluses))
	for _, b := range sched.Boluses {
		if b.Units > 0 {
			keptBoluses = append(keptBoluses, b)
		}
	}
	sched.Boluses = keptBoluses

	if gained > 0 {
		addImmediateDose(sched, gained, mealStart, immWin, c)
	}
}

func immediateUnitsWithWindow(sched DoseSchedule, mealStart, immWin int) float64 {
	total := 0.0
	for _, b := range sched.Boluses {
		if b.Units > 0 && b.AtMin+mealStart < immWin {
			total += b.Units
		}
	}
	return total
}

func addImmediateDose(sched *DoseSchedule, addU float64, mealStart, immWin int, c PumpConstraints) {
	if addU <= 0 {
		return
	}
	for i := range sched.Boluses {
		if sched.Boluses[i].AtMin+mealStart < immWin {
			sched.Boluses[i].Units = snapDose(sched.Boluses[i].Units+addU, c)
			return
		}
	}
	sched.Boluses = append([]DiscreteBolus{{
		AtMin: -mealStart,
		Units: snapDose(addU, c),
	}}, sched.Boluses...)
}
