package main

import (
	"math"

	"betadaemon/core/mpc"
)

// computeICRReferenceBolus computes the IOB-adjusted ICR/CF reference bolus
// used for display-only comparison metadata (EnKF velocity safety plan §5):
//
//	ref_bolus_u = max(0, carbs/ICR + (bg - target_bg)/CF - active_IOB)
//
// It requires finite inputs, positive ICR/CF, a usable BG/target, and
// nonnegative carbs/IOB; otherwise it reports unavailable so a missing
// reference is never confused with a genuine 0 U reference. This is NOT a
// dosing recommendation and never constrains the model: the optimizer remains
// free to recommend doses above standard ICR math, and no reference value is
// passed into CMA-ES, grid bounds, seeds, objective penalties, safety guards,
// smoothing, or confidence.
func computeICRReferenceBolus(totalCarbs, bg, targetBG, icr, cf, activeIOB float64) (float64, bool) {
	if !(icr > 0) || !(cf > 0) || !(bg > 0) || !(targetBG > 0) {
		return 0, false
	}
	if totalCarbs < 0 || activeIOB < 0 {
		return 0, false
	}
	ref := totalCarbs/icr + (bg-targetBG)/cf - activeIOB
	if math.IsNaN(ref) || math.IsInf(ref, 0) {
		return 0, false
	}
	if ref < 0 {
		ref = 0
	}
	return ref, true
}

// finalRecommendedTotalU returns the actual final recommended total from the
// dose schedule, falling back to immediate+delayed only when no schedule
// total exists. Background insulin is excluded by DoseSchedule.TotalUnits().
func finalRecommendedTotalU(sched mpc.DoseSchedule, plan mpc.BolusPlan) float64 {
	if t := sched.TotalUnits(); t > 0 {
		return t
	}
	return plan.ImmediateUnits + plan.DelayedUnits
}
