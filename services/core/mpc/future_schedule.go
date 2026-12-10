package mpc

import (
	"math"

	"betadaemon/core/model/stubbington"
	"betadaemon/core/solver"
)

// ScheduledMeal represents an already-logged meal scheduled within the forward horizon
// (e.g. a pre-bolused meal whose timestamp is strictly after "now").
type ScheduledMeal struct {
	OffsetMin     int
	CarbsG        float64
	SugarsG       float64
	FatG          float64
	ProteinG      float64
	FiberG        float64
	GlycemicIndex float64
	CaffeineMg    float64
	AlcoholGrams  float64
}

// ScheduledBolus represents an already-logged future or in-progress insulin dose within
// the forward horizon. DurationMin <= 0 indicates a discrete bolus at OffsetMin;
// DurationMin > 0 indicates a continuous extended square wave over [OffsetMin, OffsetMin+DurationMin).
type ScheduledBolus struct {
	OffsetMin   int
	DurationMin int
	Units       float64
}

// FutureSchedule captures background already-logged meals and insulin doses (including
// extended waves) occurring across the forward simulation horizon [0, horizonMin).
type FutureSchedule struct {
	Meals   []ScheduledMeal
	Boluses []ScheduledBolus
}

// IsEmpty reports whether no future meals or boluses are scheduled.
func (s *FutureSchedule) IsEmpty() bool {
	return s == nil || (len(s.Meals) == 0 && len(s.Boluses) == 0)
}

// TotalScheduledCarbsG returns total scheduled meal carbohydrates (grams)
// across all upcoming meals in the background schedule.
func (s *FutureSchedule) TotalScheduledCarbsG() float64 {
	if s == nil {
		return 0
	}
	total := 0.0
	for _, m := range s.Meals {
		carbs := m.CarbsG
		if m.SugarsG > carbs {
			carbs = m.SugarsG
		}
		if carbs > 0 {
			total += carbs
		}
	}
	return total
}

// HasExtendedWaves reports whether any scheduled bolus is a continuous extended wave.
func (s *FutureSchedule) HasExtendedWaves() bool {
	if s == nil {
		return false
	}
	for _, b := range s.Boluses {
		if b.Units > 0 && b.DurationMin > 0 {
			return true
		}
	}
	return false
}

// CloneWithCarbScale returns a copy of the schedule with meal macros scaled by carbScale
// (preserving insulin doses unchanged), used for per-member EnKF ensemble sensitivity.
func (s *FutureSchedule) CloneWithCarbScale(carbScale float64) *FutureSchedule {
	if s == nil {
		return nil
	}
	meals := make([]ScheduledMeal, len(s.Meals))
	for i, m := range s.Meals {
		meals[i] = ScheduledMeal{
			OffsetMin:     m.OffsetMin,
			CarbsG:        m.CarbsG * carbScale,
			SugarsG:       m.SugarsG * carbScale,
			FatG:          m.FatG * carbScale,
			ProteinG:      m.ProteinG * carbScale,
			FiberG:        m.FiberG * carbScale,
			GlycemicIndex: m.GlycemicIndex,
			CaffeineMg:    m.CaffeineMg,
			AlcoholGrams:  m.AlcoholGrams,
		}
	}
	boluses := make([]ScheduledBolus, len(s.Boluses))
	copy(boluses, s.Boluses)
	return &FutureSchedule{
		Meals:   meals,
		Boluses: boluses,
	}
}

type mealChunker interface {
	AddMealChunk(totalCarbs, sugars, fat, protein, fiber, gi, totalMealFatG, totalMealSolidG float64)
}

func addMealChunk(physModel solver.Model, carbs, sugars, fat, protein, fiber, gi, totalMealFatG, totalMealSolidG float64) {
	if mc, ok := physModel.(mealChunker); ok {
		mc.AddMealChunk(carbs, sugars, fat, protein, fiber, gi, totalMealFatG, totalMealSolidG)
		return
	}
	physModel.AddMeal(carbs, sugars, fat, protein, fiber, gi)
}

// ApplyAtMinute injects any scheduled meals and discrete boluses active at simulation
// minute `minute`, and returns the total active extended-wave infusion rate (U/hr)
// for [minute, minute+1).
func (s *FutureSchedule) ApplyAtMinute(physModel solver.Model, minute int, carbScale float64) float64 {
	if s == nil {
		return 0
	}
	for _, m := range s.Meals {
		if m.CaffeineMg > 0 && minute == m.OffsetMin {
			if sm, ok := physModel.(*stubbington.StubbingtonModel); ok {
				sm.AddCaffeineDose(m.CaffeineMg)
			}
		}
		if m.AlcoholGrams > 0 && minute == m.OffsetMin {
			if sm, ok := physModel.(*stubbington.StubbingtonModel); ok {
				sm.AddAlcoholDose(m.AlcoholGrams)
			}
		}
		if m.CarbsG <= 0 && m.FatG <= 0 && m.ProteinG <= 0 {
			continue
		}
		totalMacroMass := m.CarbsG + m.FatG + m.ProteinG + m.FiberG
		if totalMacroMass <= 0 {
			continue
		}
		mealDur := int(math.Max(1.0, math.Ceil(totalMacroMass/22.0)))
		if minute >= m.OffsetMin && minute < m.OffsetMin+mealDur {
			frac := carbScale / float64(mealDur)
			mealSolidG := math.Max(0.0, (m.CarbsG-m.SugarsG)+m.ProteinG+m.FiberG)
			addMealChunk(
				physModel,
				m.CarbsG*frac,
				m.SugarsG*frac,
				m.FatG*frac,
				m.ProteinG*frac,
				m.FiberG*frac,
				m.GlycemicIndex,
				m.FatG,
				mealSolidG,
			)
		}
	}

	extraWaveUHr := 0.0
	for _, b := range s.Boluses {
		if b.Units <= 0 {
			continue
		}
		if b.DurationMin <= 0 {
			if b.OffsetMin == minute {
				physModel.AddInsulin(b.Units)
			}
			continue
		}
		if minute >= b.OffsetMin && minute < b.OffsetMin+b.DurationMin {
			extraWaveUHr += (b.Units / float64(b.DurationMin)) * 60.0
		}
	}
	return extraWaveUHr
}
