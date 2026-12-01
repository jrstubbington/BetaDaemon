package mpc

import (
	"math"
	"testing"

	"betadaemon/core/model/stubbington"
	"betadaemon/core/solver"
)

// newTunedModel builds a default-constructed Stubbington model (untuned
// parameters, fasting steady state) for clock-convention tests.
func newTunedModel() *stubbington.StubbingtonModel {
	return stubbington.NewStubbingtonModel(81.87, 110.0, 1.125, 360.0)
}

// TestForecastCircadianClockMatchesElapsedTime is the ITEM 1 regression test.
//
// Convention (documented in PredictTrajectory/PredictTrajectoryFast and
// StubbingtonModel.EquationsInto): the integration argument `t` is time WITHIN
// the current solver step, NOT wall-clock time. The model's WallClockHour is
// advanced exclusively by AdvanceWallClock — one 1/60-hour increment per
// elapsed minute — identically in the forecast path and the replay path.
//
// This test verifies, over a 180-minute forecast starting at a known hour,
// that (a) the model's circadian hour at the end equals start+3h mod 24
// exactly (no double-counted t/60 term), and (b) the forecast is consistent
// with the replay path (identical per-minute AdvanceWallClock convention).
func TestForecastCircadianClockMatchesElapsedTime(t *testing.T) {
	const startHour = 22.0     // 10 PM — wraps past midnight
	const horizonMin = 180      // 3 hours → end hour 1.0 (25 mod 24)

	// hourDelta returns the wrapped difference of two circadian hours on the
	// 24-hour ring (robust to the 23.999... ↔ 0.000... boundary).
	hourDelta := func(a, b float64) float64 {
		d := math.Mod(a-b, 24.0)
		if d < -12.0 {
			d += 24.0
		} else if d > 12.0 {
			d -= 24.0
		}
		return d
	}

	// ── Forecast path (PredictTrajectory) ─────────────────────────────────
	mForecast := newTunedModel()
	mForecast.SetWallClockHour(startHour)

	plan := BolusPlan{ImmediateUnits: 2.0, PreBolusMin: 15}
	bg, states := PredictTrajectory(mForecast, plan, horizonMin,
		45.0 /*carbs*/, 12.0 /*sugars*/, 8.0 /*fat*/, 15.0 /*protein*/, 4.0 /*fiber*/, 65.0 /*GI*/)

	if len(bg) != horizonMin/5+1 {
		t.Fatalf("PredictTrajectory produced %d BG samples, want %d", len(bg), horizonMin/5+1)
	}
	if len(states) != horizonMin/5+1 {
		t.Fatalf("PredictTrajectory produced %d state snapshots, want %d", len(states), horizonMin/5+1)
	}
	for i, s := range states {
		if len(s) != stubbington.NumStates {
			t.Fatalf("state snapshot %d has %d entries, want NumStates=%d", i, len(s), stubbington.NumStates)
		}
	}

	endHour := mForecast.GetWallClockHour()
	wantEnd := math.Mod(startHour+float64(horizonMin)/60.0, 24.0) // 22 + 3 = 25 → 1.0
	if d := hourDelta(endHour, wantEnd); math.Abs(d) > 1e-6 {
		t.Errorf("ITEM 1: forecast circadian hour after %d min = %.6f, want %.6f (start+3h mod 24). "+
			"The clock was advanced twice (per-step AdvanceWallClock AND +t/60 inside the RHS) or not at all.",
			horizonMin, endHour, wantEnd)
	}

	// ── Forecast fast path (PredictTrajectoryFast) ────────────────────────
	mFast := newTunedModel()
	mFast.SetWallClockHour(startHour)
	scratch := solver.NewScratchBuffer(stubbington.NumStates)
	bgFast := PredictTrajectoryFast(mFast, plan, horizonMin,
		45.0, 12.0, 8.0, 15.0, 4.0, 65.0, scratch)

	if len(bgFast) != len(bg) {
		t.Fatalf("PredictTrajectoryFast produced %d samples, want %d (parity with PredictTrajectory)", len(bgFast), len(bg))
	}
	if math.Abs(mFast.GetWallClockHour()-wantEnd) > 1e-9 {
		t.Errorf("ITEM 1: fast forecast circadian hour = %.6f, want %.6f",
			mFast.GetWallClockHour(), wantEnd)
	}

	// ── Replay path consistency ───────────────────────────────────────────
	// The replay path (evaluation.go / main.go / benchmark) advances the wall
	// clock once per elapsed minute via SetWallClockHour per 5-min bucket (or
	// AdvanceWallClock per minute in EnKF). Replaying the same meal/bolus
	// events with the per-minute AdvanceWallClock convention must land on the
	// SAME final circadian hour as the forecast.
	mReplay := newTunedModel()
	mReplay.SetWallClockHour(startHour)
	mReplay.AddInsulin(2.0) // bolus at t=0 (plan.ImmediateUnits)
	mealStart := 15          // plan.PreBolusMin
	replayBG0 := mReplay.GetBG()
	for t := 0; t < horizonMin; t++ {
		// Meal spread over the same 1-minute-window heuristic as the forecast:
		// 45+8+15+4=72g macros → duration = ceil(72/22) = 4 minutes.
		if t >= mealStart && t < mealStart+4 {
			mReplay.AddMeal(45.0/4, 12.0/4, 8.0/4, 15.0/4, 4.0/4, 65.0)
		}
		next := solver.Integrate(float64(t), mReplay.GetStateVector(), 1.0, mReplay.Equations)
		mReplay.SetStateVector(next)
		mReplay.AdvanceWallClock(1.0) // the ONE clock convention
	}
	if d := hourDelta(mReplay.GetWallClockHour(), wantEnd); math.Abs(d) > 1e-6 {
		t.Errorf("ITEM 1: replay circadian hour = %.6f, want %.6f (must match forecast convention)",
			mReplay.GetWallClockHour(), wantEnd)
	}

	// Physiological consistency: forecast BG at t=0 must equal the replay
	// model's INITIAL BG (same fresh fasting state before any events).
	if math.Abs(bg[0]-replayBG0) > 1e-9 {
		t.Errorf("forecast t=0 BG (%.4f) differs from fresh replay BG (%.4f)", bg[0], replayBG0)
	}

	// Elapsed-time consistency: at each 5-minute boundary of the replay, the
	// circadian hour must equal start + elapsed/60 (mod 24) — one 1/60-hour
	// increment per elapsed minute, the single shared convention.
	mCheck := newTunedModel()
	mCheck.SetWallClockHour(startHour)
	for min := 0; min <= horizonMin; min += 5 {
		want := math.Mod(startHour+float64(min)/60.0, 24.0)
		if d := hourDelta(mCheck.GetWallClockHour(), want); math.Abs(d) > 1e-6 {
			t.Errorf("replay clock at minute %d = %.6f, want %.6f", min, mCheck.GetWallClockHour(), want)
		}
		for s := 0; s < 5 && min < horizonMin; s++ {
			next := solver.Integrate(float64(s), mCheck.GetStateVector(), 1.0, mCheck.Equations)
			mCheck.SetStateVector(next)
			mCheck.AdvanceWallClock(1.0)
		}
	}
}

// TestEquationsRHSDoesNotAdvanceCircadianHour verifies the ITEM 1 fix at the
// RHS level: calling Equations with an increasing `t` must NOT change the
// wall-clock-driven circadian inputs. Before the fix, the RHS added
// WallClockHour + t/60 so late-step derivative evaluations saw a different
// circadian phase than the replay path (which resets t every bucket).
func TestEquationsRHSDoesNotAdvanceCircadianHour(t *testing.T) {
	m := newTunedModel()
	m.SetWallClockHour(8.0) // 8 AM — steep circadian insulin-sensitivity slope

	d0 := m.Equations(0.0, m.GetStateVector())
	d4 := m.Equations(4.0, m.GetStateVector()) // late RK4 stage within the 5-min step

	// With the double-count bug, d4 was evaluated at circadian hour 8 + 4/60,
	// producing different derivatives than d0. After the fix, `t` does not
	// influence the RHS, so both must be bit-identical.
	for i := 0; i < stubbington.NumStates; i++ {
		if d0[i] != d4[i] {
			t.Errorf("RHS depends on integration time t: deriv[%d](t=0)=%.10f != deriv(t=4)=%.10f — "+
				"circadian wall clock is being advanced inside the RHS", i, d0[i], d4[i])
		}
	}

	// And the model's own clock must be untouched by RHS evaluation.
	if m.GetWallClockHour() != 8.0 {
		t.Errorf("Equations mutated WallClockHour: %.6f, want 8.0", m.GetWallClockHour())
	}
}