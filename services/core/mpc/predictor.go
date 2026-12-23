package mpc

import (
	"bytes"
	"encoding/json"
	"math"
	"net/http"
	"time"

	"betadaemon/core/model/stubbington"
	"betadaemon/core/solver"
)

// BolusPlan represents a multi-level (dual-wave) insulin bolus.
type BolusPlan struct {
	ImmediateUnits float64
	DelayedUnits   float64
	DelayMin       int
	PreBolusMin    int
}

// DiscreteBolus represents a discrete insulin bolus delivered at AtMin minutes
// relative to the meal start (negative = before meal, positive = after meal).
type DiscreteBolus struct {
	AtMin int     `json:"at_min"`
	Units float64 `json:"units"`
}

// ExtendedWave represents a continuous square-wave SC insulin infusion delivered
// over [StartMin, StartMin+DurationMin) minutes relative to meal start.
type ExtendedWave struct {
	StartMin    int     `json:"start_min"`
	DurationMin int     `json:"duration_min"`
	TotalUnits  float64 `json:"total_units"`
}

// ImmediateBolusWindowMin defines the simulation-clock window [0, ImmediateBolusWindowMin)
// treated as immediate bolus delivery for hypo-guardrail gating.
const ImmediateBolusWindowMin = 20

// DoseSchedule represents a general multi-event and extended-wave dosing schedule.
type DoseSchedule struct {
	MealStartMin  int             `json:"meal_start_min"`
	Boluses       []DiscreteBolus `json:"boluses"`
	ExtendedWaves []ExtendedWave  `json:"extended_waves"`
	// Background holds already-logged future/in-progress meals and boluses from SQLite
	// so candidate bolus plans are simulated on top of scheduled pre-bolus events.
	Background *FutureSchedule `json:"-"`
}

// ImmediateUnits returns the total discrete bolus insulin (Units) delivered
// within the immediate simulation-clock window [0, ImmediateBolusWindowMin).
func (s DoseSchedule) ImmediateUnits() float64 {
	mealStart := s.EffectiveMealStartMin()
	total := 0.0
	for _, b := range s.Boluses {
		if b.Units > 0 && b.AtMin+mealStart < ImmediateBolusWindowMin {
			total += b.Units
		}
	}
	return total
}

// DelayedUnits returns the total insulin (Units) scheduled at or after
// ImmediateBolusWindowMin, including delayed discrete boluses and extended waves.
func (s DoseSchedule) DelayedUnits() float64 {
	delayed := s.TotalUnits() - s.ImmediateUnits()
	if delayed < 0 {
		return 0
	}
	return delayed
}

// ScaleImmediate scales only discrete boluses within [0, ImmediateBolusWindowMin)
// by factor (rounded to 0.1U, dropping sub-0.1U entries), while preserving the
// absolute simulation-clock delivery times of all remaining boluses and extended waves.
func (s *DoseSchedule) ScaleImmediate(factor float64) {
	if s == nil {
		return
	}
	oldMealStart := s.EffectiveMealStartMin()

	type simBolus struct {
		simT      int
		origAtMin int
		units     float64
	}
	kept := make([]simBolus, 0, len(s.Boluses))
	hasNegativeOffset := false

	for _, b := range s.Boluses {
		if b.Units <= 0 {
			continue
		}
		simT := b.AtMin + oldMealStart
		u := b.Units
		if simT < ImmediateBolusWindowMin {
			if factor <= 0 {
				continue
			}
			u = math.Round(b.Units*factor*10.0) / 10.0
			if u < 0.1 {
				continue
			}
		}
		if b.AtMin < 0 {
			hasNegativeOffset = true
		}
		kept = append(kept, simBolus{
			simT:      simT,
			origAtMin: b.AtMin,
			units:     u,
		})
	}

	type simWave struct {
		simStart int
		duration int
		units    float64
	}
	keptWaves := make([]simWave, 0, len(s.ExtendedWaves))
	for _, w := range s.ExtendedWaves {
		if w.TotalUnits <= 0 || w.DurationMin <= 0 {
			continue
		}
		if w.StartMin < 0 {
			hasNegativeOffset = true
		}
		keptWaves = append(keptWaves, simWave{
			simStart: w.StartMin + oldMealStart,
			duration: w.DurationMin,
			units:    w.TotalUnits,
		})
	}

	newMealStart := 0
	if hasNegativeOffset {
		newMealStart = oldMealStart
	}

	s.Boluses = make([]DiscreteBolus, 0, len(kept))
	for _, kb := range kept {
		s.Boluses = append(s.Boluses, DiscreteBolus{
			AtMin: kb.simT - newMealStart,
			Units: kb.units,
		})
	}
	s.ExtendedWaves = make([]ExtendedWave, 0, len(keptWaves))
	for _, kw := range keptWaves {
		s.ExtendedWaves = append(s.ExtendedWaves, ExtendedWave{
			StartMin:    kw.simStart - newMealStart,
			DurationMin: kw.duration,
			TotalUnits:  kw.units,
		})
	}
	s.MealStartMin = newMealStart
}

// ClampImmediateToZero drops all discrete boluses in [0, ImmediateBolusWindowMin)
// while preserving delayed boluses and extended waves at their original simulation-clock times.
func (s *DoseSchedule) ClampImmediateToZero() {
	s.ScaleImmediate(0)
}

// ScaleDelayed scales delayed discrete boluses (at simulation time >= ImmediateBolusWindowMin)
// and all extended waves by factor (rounded to 0.1U, dropping sub-0.1U entries) while
// leaving immediate boluses untouched.
func (s *DoseSchedule) ScaleDelayed(factor float64) {
	if s == nil {
		return
	}
	mealStart := s.EffectiveMealStartMin()
	keptBoluses := make([]DiscreteBolus, 0, len(s.Boluses))
	for _, b := range s.Boluses {
		if b.Units <= 0 {
			continue
		}
		if b.AtMin+mealStart < ImmediateBolusWindowMin {
			keptBoluses = append(keptBoluses, b)
			continue
		}
		if factor <= 0 {
			continue
		}
		u := math.Round(b.Units*factor*10.0) / 10.0
		if u >= 0.1 {
			keptBoluses = append(keptBoluses, DiscreteBolus{
				AtMin: b.AtMin,
				Units: u,
			})
		}
	}
	s.Boluses = keptBoluses

	if factor <= 0 {
		s.ExtendedWaves = nil
	} else {
		keptWaves := make([]ExtendedWave, 0, len(s.ExtendedWaves))
		for _, w := range s.ExtendedWaves {
			u := math.Round(w.TotalUnits*factor*10.0) / 10.0
			if u >= 0.1 && w.DurationMin > 0 {
				keptWaves = append(keptWaves, ExtendedWave{
					StartMin:    w.StartMin,
					DurationMin: w.DurationMin,
					TotalUnits:  u,
				})
			}
		}
		s.ExtendedWaves = keptWaves
	}
	s.MealStartMin = s.EffectiveMealStartMin()
}

// Scale multiplies all bolus and extended-wave doses in the schedule by factor,
// rounding to 0.1U, dropping sub-0.1U entries, and updating MealStartMin.
func (s *DoseSchedule) Scale(factor float64) {
	if s == nil {
		return
	}
	if factor <= 0 {
		s.Boluses = nil
		s.ExtendedWaves = nil
		s.MealStartMin = 0
		return
	}
	keptBoluses := make([]DiscreteBolus, 0, len(s.Boluses))
	for _, b := range s.Boluses {
		u := math.Round(b.Units*factor*10.0) / 10.0
		if u >= 0.1 {
			keptBoluses = append(keptBoluses, DiscreteBolus{
				AtMin: b.AtMin,
				Units: u,
			})
		}
	}
	s.Boluses = keptBoluses

	keptWaves := make([]ExtendedWave, 0, len(s.ExtendedWaves))
	for _, w := range s.ExtendedWaves {
		u := math.Round(w.TotalUnits*factor*10.0) / 10.0
		if u >= 0.1 && w.DurationMin > 0 {
			keptWaves = append(keptWaves, ExtendedWave{
				StartMin:    w.StartMin,
				DurationMin: w.DurationMin,
				TotalUnits:  u,
			})
		}
	}
	s.ExtendedWaves = keptWaves
	s.MealStartMin = s.EffectiveMealStartMin()
}

// TotalUnits returns the total insulin dose (Units) across all discrete boluses
// and extended waves in the schedule.
func (s DoseSchedule) TotalUnits() float64 {
	total := 0.0
	for _, b := range s.Boluses {
		if b.Units > 0 {
			total += b.Units
		}
	}
	for _, w := range s.ExtendedWaves {
		if w.TotalUnits > 0 && w.DurationMin > 0 {
			total += w.TotalUnits
		}
	}
	return total
}

// EffectiveMealStartMin returns the simulation-clock minute (>= 0) at which the meal starts,
// shifting forward if any active bolus or extended wave has a negative offset relative to meal start.
func (s DoseSchedule) EffectiveMealStartMin() int {
	minRel := 0
	for _, b := range s.Boluses {
		if b.Units > 0 && b.AtMin < minRel {
			minRel = b.AtMin
		}
	}
	for _, w := range s.ExtendedWaves {
		if w.TotalUnits > 0 && w.DurationMin > 0 && w.StartMin < minRel {
			minRel = w.StartMin
		}
	}
	mealStart := s.MealStartMin
	if -minRel > mealStart {
		mealStart = -minRel
	}
	if mealStart < 0 {
		mealStart = 0
	}
	return mealStart
}

// WithMealDelay returns a deep-copied DoseSchedule in which meal onset is shifted by
// delayMin minutes (positive = meal arrives late, negative = meal arrives early, clamped
// so EffectiveMealStartMin >= 0) while keeping every discrete bolus and extended wave
// pinned to its original simulation-clock minute.
func (s DoseSchedule) WithMealDelay(delayMin int) DoseSchedule {
	if delayMin == 0 {
		return s
	}
	baseMealStart := s.EffectiveMealStartMin()
	newMealStart := baseMealStart + delayMin
	if newMealStart < 0 {
		newMealStart = 0
	}
	effectiveDelay := newMealStart - baseMealStart
	if effectiveDelay == 0 {
		return s
	}

	out := s
	out.MealStartMin = newMealStart
	if len(s.Boluses) > 0 {
		out.Boluses = make([]DiscreteBolus, len(s.Boluses))
		for i, b := range s.Boluses {
			b.AtMin -= effectiveDelay
			out.Boluses[i] = b
		}
	}
	if len(s.ExtendedWaves) > 0 {
		out.ExtendedWaves = make([]ExtendedWave, len(s.ExtendedWaves))
		for i, w := range s.ExtendedWaves {
			w.StartMin -= effectiveDelay
			out.ExtendedWaves[i] = w
		}
	}
	return out
}

// LastDeliveryMin returns the latest simulation-clock minute (>= 0) at which any
// bolus or extended wave finishes delivering insulin.
func (s DoseSchedule) LastDeliveryMin() int {
	mealStart := s.EffectiveMealStartMin()
	last := 0
	for _, b := range s.Boluses {
		if b.Units > 0 {
			t := b.AtMin + mealStart
			if t > last {
				last = t
			}
		}
	}
	for _, w := range s.ExtendedWaves {
		if w.TotalUnits > 0 && w.DurationMin > 0 {
			t := w.StartMin + mealStart + w.DurationMin
			if t > last {
				last = t
			}
		}
	}
	return last
}

// ScheduleFromBolusPlan converts a legacy 2-bolus BolusPlan into an equivalent DoseSchedule.
func ScheduleFromBolusPlan(plan BolusPlan) DoseSchedule {
	mealStart := 0
	if plan.PreBolusMin > 0 {
		mealStart = plan.PreBolusMin
	}
	var boluses []DiscreteBolus
	if plan.ImmediateUnits > 0 {
		boluses = append(boluses, DiscreteBolus{
			AtMin: -plan.PreBolusMin,
			Units: plan.ImmediateUnits,
		})
	}
	if plan.DelayedUnits > 0 {
		boluses = append(boluses, DiscreteBolus{
			AtMin: plan.DelayMin - mealStart,
			Units: plan.DelayedUnits,
		})
	}
	return DoseSchedule{
		MealStartMin: mealStart,
		Boluses:      boluses,
	}
}

// BolusPlanLastDeliveryMin returns the latest simulation-clock delivery minute (>= 0)
// for a 2-bolus BolusPlan.
func BolusPlanLastDeliveryMin(plan BolusPlan) int {
	return ScheduleFromBolusPlan(plan).LastDeliveryMin()
}

// GuardHorizonMin returns the minimum EnKF-Guard evaluation horizon (minutes),
// ensuring delayed boluses or extended waves are always observed for at least 240 min
// past their final delivery minute.
func GuardHorizonMin(horizonMin int, lastDeliveryMin int) int {
	minTail := lastDeliveryMin + 240
	if minTail > horizonMin {
		return minTail
	}
	return horizonMin
}

// TimeStep represents a 5-minute interval for ML residual prediction
type TimeStep struct {
	Timestamp     string  `json:"timestamp"`
	BGError       float64 `json:"bg_error"`
	HasBG         bool    `json:"has_bg"`
	BGSource      string  `json:"bg_source"` // "cgm", "fingerstick", or ""
	CarbsG        float64 `json:"carbs_g"`
	SugarsG       float64 `json:"sugars_g"`
	FatG          float64 `json:"fat_g"`
	ProteinG      float64 `json:"protein_g"`
	FiberG           float64 `json:"fiber_g"`
	GlycemicIndex        float64 `json:"glycemic_index"` // GI value (0 = use legacy heuristic)
	MealViscosity        float64 `json:"meal_viscosity,omitempty"`
	MealMatrixSource     string  `json:"meal_matrix_source,omitempty"`
	CaffeineMg           float64 `json:"caffeine_mg,omitempty"`
	AlcoholGrams         float64 `json:"alcohol_grams,omitempty"`
	MealSourceConfidence string  `json:"meal_source_confidence,omitempty"`
	AlcoholContextActive bool    `json:"-"`
	HasWakeTime          bool    `json:"-"`
	MinutesSinceWake float64 `json:"-"`
	ActiveInsulin      float64 `json:"active_insulin"`
	ExtendedInsulinUHr float64 `json:"extended_insulin_u_hr,omitempty"`
	BasalRateUHr       float64 `json:"basal_rate_u_hr"`
	OP5BasalState      string  `json:"op5_basal_state,omitempty"`
	TimeSin        float64 `json:"time_sin"`
	TimeCos        float64 `json:"time_cos"`
	TimeSinceMeal  float64 `json:"time_since_meal"`
	StepRate       float64 `json:"step_rate"` // Steps per minute in this 5-min bucket (0 = rest, ~100 = walking)
	SympSigma      float64 `json:"symp_sigma"`
	SympTolerance  float64 `json:"symp_tolerance"`
	HoursSinceDose float64 `json:"hours_since_dose"`
}

type PredictRequest struct {
	History []TimeStep `json:"history"`
}

type PredictResponse struct {
	PredictedResiduals []float64 `json:"predicted_residuals"`
}

// PredictTrajectory runs the RK4 solver forward for a given horizon (in minutes).
// It returns an array of Blood Glucose (mg/dL) predictions at 5-minute intervals,
// along with the full physiological state at each interval.
func PredictTrajectory(physModel solver.Model, plan BolusPlan, horizonMin int, mealCarbsG, mealSugarsG, mealFatG, mealProteinG, mealFiberG, mealGlycemicIndex float64) ([]float64, [][]float64) {
	// A horizon of 240 mins divided by 5 min intervals = 48 steps + 1 for t=0.
	var bgPredictions []float64
	var statePredictions [][]float64

	bolusStartMin := 0
	mealStartMin := plan.PreBolusMin
	if plan.PreBolusMin < 0 {
		bolusStartMin = -plan.PreBolusMin
		mealStartMin = 0
	}

	// Apply the immediate wave of the bolus if it's at t=0
	if plan.ImmediateUnits > 0 && bolusStartMin == 0 {
		physModel.AddInsulin(plan.ImmediateUnits)
	}

	dt := 1.0
	for t := 0.0; t <= float64(horizonMin); t += dt {
		if int(t)%5 == 0 {
			bgPredictions = append(bgPredictions, physModel.GetBG())

			// Copy the state vector for historical recording
			currentState := physModel.GetStateVector()
			stateCopy := make([]float64, len(currentState))
			copy(stateCopy, currentState)
			statePredictions = append(statePredictions, stateCopy)
		}

		// Inject the meal gradually over the calculated meal duration.
		// Heuristic: Estimate food volume by summing macros. Average eating speed of ~22g of macros per minute.
		// A granola bar (~22g macros) takes 1 min. A large pizza (~220g macros) takes 10 mins.
		totalMacroMass := mealCarbsG + mealFatG + mealProteinG + mealFiberG
		mealDurationMin := int(math.Max(1.0, math.Ceil(totalMacroMass/22.0)))
		mealEndMin := mealStartMin + mealDurationMin
		
		if int(t) >= mealStartMin && int(t) < mealEndMin && (mealCarbsG > 0 || mealFatG > 0 || mealProteinG > 0) {
			fraction := 1.0 / float64(mealDurationMin)
			mealSolidG := math.Max(0.0, (mealCarbsG-mealSugarsG)+mealProteinG+mealFiberG)
			addMealChunk(physModel, mealCarbsG*fraction, mealSugarsG*fraction, mealFatG*fraction, mealProteinG*fraction, mealFiberG*fraction, mealGlycemicIndex, mealFatG, mealSolidG)
		}

		// Apply the immediate wave of the bolus if it's delayed (post-bolus)
		if int(t) == bolusStartMin && bolusStartMin > 0 && plan.ImmediateUnits > 0 {
			physModel.AddInsulin(plan.ImmediateUnits)
		}

		// Apply the delayed wave of the bolus when we reach the precise minute
		if int(t) == plan.DelayMin && plan.DelayedUnits > 0 {
			physModel.AddInsulin(plan.DelayedUnits)
		}

		// Step physics simulation forward by 1 minute.
		//
		// CLOCK CONVENTION (shared with the replay path — see evaluation.go/main.go):
		// `t` is integration time WITHIN the current solver step (it restarts at 0
		// each step here and stays < 5 in replay). It must NEVER be interpreted as
		// wall-clock time. The ONLY clock advancing the model's WallClockHour is the
		// explicit AdvanceWallClock call below — exactly one 1/60-hour increment per
		// elapsed minute, identical to replay's per-bucket SetWallClockHour.
		newState := solver.Integrate(t, physModel.GetStateVector(), dt, physModel.Equations)
		physModel.SetStateVector(newState)

		// Advance wall-clock for circadian modifiers (1 min = 1/60 hour).
		// The loop is inclusive (t = 0..horizonMin) so the t=horizonMin iteration
		// performs one extra integration whose result is never sampled; it must
		// NOT advance the clock, or the trajectory ends horizonMin+1 minutes ahead.
		if t < float64(horizonMin) {
			if mm, ok := physModel.(solver.MetabolicModel); ok {
				mm.AdvanceWallClock(dt)
			}
		}
	}

	return bgPredictions, statePredictions
}

// PredictTrajectoryFast runs the RK4 solver forward using pre-allocated scratch buffers.
// Returns BG predictions only (no state snapshots) for MPC grid search performance.
// Eliminates ~4,800 heap allocations per trajectory by reusing solver.ScratchBuffer.
func PredictTrajectoryFast(physModel solver.Model, plan BolusPlan, horizonMin int, mealCarbsG, mealSugarsG, mealFatG, mealProteinG, mealFiberG, mealGlycemicIndex float64, scratch *solver.ScratchBuffer) []float64 {
	var bgPredictions []float64

	bolusStartMin := 0
	mealStartMin := plan.PreBolusMin
	if plan.PreBolusMin < 0 {
		bolusStartMin = -plan.PreBolusMin
		mealStartMin = 0
	}

	// Apply the immediate wave of the bolus if it's at t=0
	if plan.ImmediateUnits > 0 && bolusStartMin == 0 {
		physModel.AddInsulin(plan.ImmediateUnits)
	}

	// Get the EquationsInto function for zero-alloc RK4
	var eqInto solver.SystemEqInto
	if mm, ok := physModel.(solver.MetabolicModel); ok {
		eqInto = mm.EquationsInto
	} else {
		// Fallback: wrap Equations() in an adapter (still allocates internally)
		eqFn := physModel.Equations
		eqInto = func(t float64, state []float64, out []float64) {
			result := eqFn(t, state)
			copy(out, result)
		}
	}

	dt := 1.0
	for t := 0.0; t <= float64(horizonMin); t += dt {
		if int(t)%5 == 0 {
			bgPredictions = append(bgPredictions, physModel.GetBG())
		}

		// Inject the meal gradually over the calculated meal duration.
		totalMacroMass := mealCarbsG + mealFatG + mealProteinG + mealFiberG
		mealDurationMin := int(math.Max(1.0, math.Ceil(totalMacroMass/22.0)))
		mealEndMin := mealStartMin + mealDurationMin

		if int(t) >= mealStartMin && int(t) < mealEndMin && (mealCarbsG > 0 || mealFatG > 0 || mealProteinG > 0) {
			fraction := 1.0 / float64(mealDurationMin)
			mealSolidG := math.Max(0.0, (mealCarbsG-mealSugarsG)+mealProteinG+mealFiberG)
			addMealChunk(physModel, mealCarbsG*fraction, mealSugarsG*fraction, mealFatG*fraction, mealProteinG*fraction, mealFiberG*fraction, mealGlycemicIndex, mealFatG, mealSolidG)
		}

		// Apply the immediate wave of the bolus if it's delayed (post-bolus)
		if int(t) == bolusStartMin && bolusStartMin > 0 && plan.ImmediateUnits > 0 {
			physModel.AddInsulin(plan.ImmediateUnits)
		}

		// Apply the delayed wave of the bolus when we reach the precise minute
		if int(t) == plan.DelayMin && plan.DelayedUnits > 0 {
			physModel.AddInsulin(plan.DelayedUnits)
		}

		// Step physics simulation forward by 1 minute (zero-allocation)
		// NOTE: IntegrateFast returns scratch.Result (shared memory). We must copy
		// into the model's state rather than using SetStateVector (which would alias
		// the scratch buffer, causing read-after-write corruption on the next step).
		//
		// CLOCK CONVENTION: `t` is integration time WITHIN the current solver step
		// (restarts at 0 each step). It is NOT wall-clock time. WallClockHour is
		// advanced ONLY by the explicit AdvanceWallClock call below — one 1/60-hour
		// increment per elapsed minute, identical to PredictTrajectory and to the
		// replay path's per-bucket SetWallClockHour.
		newState := solver.IntegrateFast(t, physModel.GetStateVector(), dt, eqInto, scratch)
		physModel.SetStateVector(newState)

	// Advance wall-clock for circadian modifiers (1 min = 1/60 hour).
		// Same inclusive-loop guard as PredictTrajectory: the final t=horizonMin
		// integration is unsampled and must not advance the clock.
		if t < float64(horizonMin) {
			if mm, ok := physModel.(solver.MetabolicModel); ok {
				mm.AdvanceWallClock(dt)
			}
		}
	}

	return bgPredictions
}

// PredictScheduleFast runs the zero-allocation RK4 solver forward for a general DoseSchedule
// (supporting arbitrary discrete boluses and continuous extended/square waves) over horizonMin.
// When given ScheduleFromBolusPlan(plan), it reproduces PredictTrajectoryFast bit-for-bit.
func PredictScheduleFast(physModel solver.Model, schedule DoseSchedule, horizonMin int, mealCarbsG, mealSugarsG, mealFatG, mealProteinG, mealFiberG, mealGlycemicIndex float64, scratch *solver.ScratchBuffer) []float64 {
	return predictScheduleFast(physModel, schedule, horizonMin, mealCarbsG, mealSugarsG, mealFatG, mealProteinG, mealFiberG, mealGlycemicIndex, scratch, false)
}

// PredictScheduleFastPlasma is identical to PredictScheduleFast except it samples
// plasma BG (GetPlasmaBG) on StubbingtonModel rather than lagged interstitial CGM (GetBG),
// preventing TauCGM lag from masking acute nadirs in the EnKF safety guard.
func PredictScheduleFastPlasma(physModel solver.Model, schedule DoseSchedule, horizonMin int, mealCarbsG, mealSugarsG, mealFatG, mealProteinG, mealFiberG, mealGlycemicIndex float64, scratch *solver.ScratchBuffer) []float64 {
	return predictScheduleFast(physModel, schedule, horizonMin, mealCarbsG, mealSugarsG, mealFatG, mealProteinG, mealFiberG, mealGlycemicIndex, scratch, true)
}

func predictScheduleFast(physModel solver.Model, schedule DoseSchedule, horizonMin int, mealCarbsG, mealSugarsG, mealFatG, mealProteinG, mealFiberG, mealGlycemicIndex float64, scratch *solver.ScratchBuffer, usePlasma bool) []float64 {
	bgPredictions := make([]float64, 0, horizonMin/5+1)

	mealStartMin := schedule.EffectiveMealStartMin()

	// Apply discrete boluses occurring at simulation t=0 before the loop.
	for _, b := range schedule.Boluses {
		if b.Units > 0 && b.AtMin+mealStartMin == 0 {
			physModel.AddInsulin(b.Units)
		}
	}

	var eqInto solver.SystemEqInto
	if mm, ok := physModel.(solver.MetabolicModel); ok {
		eqInto = mm.EquationsInto
	} else {
		eqFn := physModel.Equations
		eqInto = func(t float64, state []float64, out []float64) {
			result := eqFn(t, state)
			copy(out, result)
		}
	}

	hasExtended := schedule.Background != nil && schedule.Background.HasExtendedWaves()
	if !hasExtended {
		for _, w := range schedule.ExtendedWaves {
			if w.TotalUnits > 0 && w.DurationMin > 0 {
				hasExtended = true
				break
			}
		}
	}

	sm, isStub := physModel.(*stubbington.StubbingtonModel)
	baseBasalUHr := 0.0
	origAutoBasal := isStub && sm.EnableAutoBasal
	manualDuringWave := isStub && sm.ManualDuringExtendedWaves
	useBasalRateWave := isStub && !sm.EnableAutoBasal
	if isStub && (useBasalRateWave || manualDuringWave) {
		baseBasalUHr = sm.BasalRateUHr
		if hasExtended {
			defer func() {
				sm.SetBasalRate(baseBasalUHr)
				sm.EnableAutoBasal = origAutoBasal
			}()
		}
	}

	totalMacroMass := mealCarbsG + mealFatG + mealProteinG + mealFiberG
	mealDurationMin := int(math.Max(1.0, math.Ceil(totalMacroMass/22.0)))
	mealEndMin := mealStartMin + mealDurationMin

	dt := 1.0
	for t := 0.0; t <= float64(horizonMin); t += dt {
		tInt := int(t)
		if tInt%5 == 0 {
			if usePlasma && isStub {
				bgPredictions = append(bgPredictions, sm.GetPlasmaBG())
			} else {
				bgPredictions = append(bgPredictions, physModel.GetBG())
			}
		}

		if tInt >= mealStartMin && tInt < mealEndMin && (mealCarbsG > 0 || mealFatG > 0 || mealProteinG > 0) {
			fraction := 1.0 / float64(mealDurationMin)
			mealSolidG := math.Max(0.0, (mealCarbsG-mealSugarsG)+mealProteinG+mealFiberG)
			addMealChunk(physModel, mealCarbsG*fraction, mealSugarsG*fraction, mealFatG*fraction, mealProteinG*fraction, mealFiberG*fraction, mealGlycemicIndex, mealFatG, mealSolidG)
		}

		// Apply discrete boluses occurring at t > 0
		if tInt > 0 {
			for _, b := range schedule.Boluses {
				if b.Units > 0 && b.AtMin+mealStartMin == tInt {
					physModel.AddInsulin(b.Units)
				}
			}
		}

		// Apply continuous extended/square waves active during [t, t+1), plus any
		// already-logged background scheduled meals and boluses for this minute.
		bgWaveUHr := 0.0
		if tInt < horizonMin && schedule.Background != nil && !schedule.Background.IsEmpty() {
			bgWaveUHr = schedule.Background.ApplyAtMinute(physModel, tInt, 1.0)
		}
		if hasExtended || bgWaveUHr > 0 {
			extraWaveUHr := bgWaveUHr
			for _, w := range schedule.ExtendedWaves {
				if w.TotalUnits <= 0 || w.DurationMin <= 0 {
					continue
				}
				wStart := w.StartMin + mealStartMin
				wEnd := wStart + w.DurationMin
				if tInt >= wStart && tInt < wEnd {
					extraWaveUHr += (w.TotalUnits / float64(w.DurationMin)) * 60.0
				}
			}
			if manualDuringWave {
				if extraWaveUHr > 0 {
					sm.EnableAutoBasal = false
					sm.SetBasalRate(baseBasalUHr + extraWaveUHr)
				} else {
					sm.EnableAutoBasal = origAutoBasal
					sm.SetBasalRate(baseBasalUHr)
				}
			} else if useBasalRateWave {
				sm.SetBasalRate(baseBasalUHr + extraWaveUHr)
			} else if extraWaveUHr > 0 {
				physModel.AddInsulin(extraWaveUHr / 60.0)
			}
		}

		newState := solver.IntegrateFast(t, physModel.GetStateVector(), dt, eqInto, scratch)
		physModel.SetStateVector(newState)

		if t < float64(horizonMin) {
			if mm, ok := physModel.(solver.MetabolicModel); ok {
				mm.AdvanceWallClock(dt)
			}
		}
	}

	return bgPredictions
}

// PredictScheduleTrajectory runs the forward RK4 solver for a general DoseSchedule,
// returning both the 5-minute BG curve and the full physiological state vectors at each 5-minute step.
// The BG curve samples lagged interstitial CGM (GetBG), matching CGM-mode forecasts.
func PredictScheduleTrajectory(physModel solver.Model, schedule DoseSchedule, horizonMin int, mealCarbsG, mealSugarsG, mealFatG, mealProteinG, mealFiberG, mealGlycemicIndex float64) ([]float64, [][]float64) {
	return predictScheduleTrajectory(physModel, schedule, horizonMin, mealCarbsG, mealSugarsG, mealFatG, mealProteinG, mealFiberG, mealGlycemicIndex, false)
}

// PredictScheduleTrajectoryPlasma is identical to PredictScheduleTrajectory except it samples
// plasma BG (GetPlasmaBG) on StubbingtonModel rather than lagged interstitial CGM (GetBG).
// Fingerstick-mode forecasts must match the dashboard forecast path, which reports plasma BG.
func PredictScheduleTrajectoryPlasma(physModel solver.Model, schedule DoseSchedule, horizonMin int, mealCarbsG, mealSugarsG, mealFatG, mealProteinG, mealFiberG, mealGlycemicIndex float64) ([]float64, [][]float64) {
	return predictScheduleTrajectory(physModel, schedule, horizonMin, mealCarbsG, mealSugarsG, mealFatG, mealProteinG, mealFiberG, mealGlycemicIndex, true)
}

func predictScheduleTrajectory(physModel solver.Model, schedule DoseSchedule, horizonMin int, mealCarbsG, mealSugarsG, mealFatG, mealProteinG, mealFiberG, mealGlycemicIndex float64, usePlasma bool) ([]float64, [][]float64) {
	bgPredictions := make([]float64, 0, horizonMin/5+1)
	statePredictions := make([][]float64, 0, horizonMin/5+1)
	scratch := solver.NewScratchBuffer(len(physModel.GetStateVector()))

	mealStartMin := schedule.EffectiveMealStartMin()

	for _, b := range schedule.Boluses {
		if b.Units > 0 && b.AtMin+mealStartMin == 0 {
			physModel.AddInsulin(b.Units)
		}
	}

	var eqInto solver.SystemEqInto
	if mm, ok := physModel.(solver.MetabolicModel); ok {
		eqInto = mm.EquationsInto
	} else {
		eqFn := physModel.Equations
		eqInto = func(t float64, state []float64, out []float64) {
			result := eqFn(t, state)
			copy(out, result)
		}
	}

	hasExtended := schedule.Background != nil && schedule.Background.HasExtendedWaves()
	if !hasExtended {
		for _, w := range schedule.ExtendedWaves {
			if w.TotalUnits > 0 && w.DurationMin > 0 {
				hasExtended = true
				break
			}
		}
	}

	sm, isStub := physModel.(*stubbington.StubbingtonModel)
	baseBasalUHr := 0.0
	origAutoBasal := isStub && sm.EnableAutoBasal
	manualDuringWave := isStub && sm.ManualDuringExtendedWaves
	useBasalRateWave := isStub && !sm.EnableAutoBasal
	if isStub && (useBasalRateWave || manualDuringWave) {
		baseBasalUHr = sm.BasalRateUHr
		if hasExtended {
			defer func() {
				sm.SetBasalRate(baseBasalUHr)
				sm.EnableAutoBasal = origAutoBasal
			}()
		}
	}

	totalMacroMass := mealCarbsG + mealFatG + mealProteinG + mealFiberG
	mealDurationMin := int(math.Max(1.0, math.Ceil(totalMacroMass/22.0)))
	mealEndMin := mealStartMin + mealDurationMin

	dt := 1.0
	for t := 0.0; t <= float64(horizonMin); t += dt {
		tInt := int(t)
		if tInt%5 == 0 {
			if usePlasma && isStub {
				bgPredictions = append(bgPredictions, sm.GetPlasmaBG())
			} else {
				bgPredictions = append(bgPredictions, physModel.GetBG())
			}
			currentState := physModel.GetStateVector()
			stateCopy := make([]float64, len(currentState))
			copy(stateCopy, currentState)
			statePredictions = append(statePredictions, stateCopy)
		}

		if tInt >= mealStartMin && tInt < mealEndMin && (mealCarbsG > 0 || mealFatG > 0 || mealProteinG > 0) {
			fraction := 1.0 / float64(mealDurationMin)
			mealSolidG := math.Max(0.0, (mealCarbsG-mealSugarsG)+mealProteinG+mealFiberG)
			addMealChunk(physModel, mealCarbsG*fraction, mealSugarsG*fraction, mealFatG*fraction, mealProteinG*fraction, mealFiberG*fraction, mealGlycemicIndex, mealFatG, mealSolidG)
		}

		if tInt > 0 {
			for _, b := range schedule.Boluses {
				if b.Units > 0 && b.AtMin+mealStartMin == tInt {
					physModel.AddInsulin(b.Units)
				}
			}
		}

		bgWaveUHr := 0.0
		if tInt < horizonMin && schedule.Background != nil && !schedule.Background.IsEmpty() {
			bgWaveUHr = schedule.Background.ApplyAtMinute(physModel, tInt, 1.0)
		}
		if hasExtended || bgWaveUHr > 0 {
			extraWaveUHr := bgWaveUHr
			for _, w := range schedule.ExtendedWaves {
				if w.TotalUnits <= 0 || w.DurationMin <= 0 {
					continue
				}
				wStart := w.StartMin + mealStartMin
				wEnd := wStart + w.DurationMin
				if tInt >= wStart && tInt < wEnd {
					extraWaveUHr += (w.TotalUnits / float64(w.DurationMin)) * 60.0
				}
			}
			if manualDuringWave {
				if extraWaveUHr > 0 {
					sm.EnableAutoBasal = false
					sm.SetBasalRate(baseBasalUHr + extraWaveUHr)
				} else {
					sm.EnableAutoBasal = origAutoBasal
					sm.SetBasalRate(baseBasalUHr)
				}
			} else if useBasalRateWave {
				sm.SetBasalRate(baseBasalUHr + extraWaveUHr)
			} else if extraWaveUHr > 0 {
				physModel.AddInsulin(extraWaveUHr / 60.0)
			}
		}

		newState := solver.IntegrateFast(t, physModel.GetStateVector(), dt, eqInto, scratch)
		physModel.SetStateVector(newState)

		if t < float64(horizonMin) {
			if mm, ok := physModel.(solver.MetabolicModel); ok {
				mm.AdvanceWallClock(dt)
			}
		}
	}

	return bgPredictions, statePredictions
}

// FetchResiduals calls the local Python ML service to get the predicted residuals.
// If it fails (e.g. timeout, service down), it defaults gracefully to zeros.
func FetchResiduals(history []TimeStep, expectedOutputLen int) []float64 {
	fallback := make([]float64, expectedOutputLen)

	if len(history) != 24 {
		return fallback // Must be exactly 120 minutes of history
	}

	reqBody := PredictRequest{History: history}
	jsonData, err := json.Marshal(reqBody)
	if err != nil {
		return fallback
	}

	client := http.Client{Timeout: 2 * time.Second}
	resp, err := client.Post("http://127.0.0.1:8000/predict", "application/json", bytes.NewBuffer(jsonData))
	if err != nil || resp.StatusCode != 200 {
		return fallback
	}
	defer resp.Body.Close()

	var pResp PredictResponse
	if err := json.NewDecoder(resp.Body).Decode(&pResp); err != nil {
		return fallback
	}

	residuals := pResp.PredictedResiduals
	if len(residuals) != expectedOutputLen {
		if len(residuals) > expectedOutputLen {
			return residuals[:expectedOutputLen]
		}
		return residuals // return shorter array, let MergePredictions handle padding
	}

	return residuals
}

// MaxAbsDelta returns the maximum absolute difference (mg/dL) between two
// aligned 5-minute glucose curves — e.g. the hybrid LSTM trajectory vs. the
// pure-ODE baseline — across their shared horizon.
func MaxAbsDelta(hybrid []float64, ode []float64) float64 {
	n := len(hybrid)
	if len(ode) < n {
		n = len(ode)
	}
	maxDelta := 0.0
	for i := 0; i < n; i++ {
		if d := math.Abs(hybrid[i] - ode[i]); d > maxDelta {
			maxDelta = d
		}
	}
	return maxDelta
}

// MergePredictions adds the physics trajectory and the ML residuals together.
func MergePredictions(physics []float64, residuals []float64) []float64 {
	final := make([]float64, len(physics))
	final[0] = physics[0]

	lastResidual := 0.0

	for i := 1; i < len(physics); i++ {
		if i-1 < len(residuals) && len(residuals) > 0 {
			// The ML model predicts additive residuals on top of the physics model.
			lastResidual = residuals[i-1]
			final[i] = physics[i] + lastResidual
		} else {
			// Smoothly decay the last residual back to the physics baseline (0 residual)
			// Decay by 5% every 5 minutes (time constant of roughly ~100 minutes)
			lastResidual *= 0.95
			final[i] = physics[i] + lastResidual
		}
	}

	return final
}

// HoursSinceLastDose returns the hours elapsed since the most recent stimulant dose
// at or before stepTime, capped at 48.0 hours (and returning 48.0 when none is within 48h).
func HoursSinceLastDose(stepTime time.Time, doseTimes []time.Time) float64 {
	if stepTime.IsZero() || len(doseTimes) == 0 {
		return 48.0
	}
	minHours := 48.0
	for _, dt := range doseTimes {
		if dt.IsZero() || dt.After(stepTime) {
			continue
		}
		h := stepTime.Sub(dt).Hours()
		if h >= 0 && h < minHours {
			minHours = h
		}
	}
	if minHours > 48.0 {
		return 48.0
	}
	return minHours
}
