package stubbington

// ODE audit — BUCKET 2: RK4 smoothness hygiene.
//
// Item 5: eliminate equality-switch chatter in StateSigma (liver.go) and
// StateAMPK (disposal.go) via the continuous smoothChargeDecayRate threshold.
// Item 6: clamp StateSympXRTimer >= 0 after every RK4 step via the
// solver.PostStepClamp hook (registered in core.go, applied in both
// solver.Integrate and solver.IntegrateFast).

import (
	"math"
	"testing"

	"betadaemon/core/solver"
)

// ============================================================================
// ITEM 5: StateSigma / StateAMPK smooth charge/relax threshold
// ============================================================================

// TestSmoothChargeDecayRateEquilibriumIsStationary verifies that the smooth
// charge/relax threshold makes the fixed point state == input stationary:
// the derivative is EXACTLY zero at equality, so RK4 cannot chatter around
// the threshold. Both parameterizations (Sigma 0.5/120, AMPK 0.5/360) and a
// grid of inputs are checked, along with the charge/relax branch signs.
func TestSmoothChargeDecayRateEquilibriumIsStationary(t *testing.T) {
	cases := []struct{ kCharge, tauDecay float64 }{
		{0.5, 120.0}, // StateSigma (liver.go)
		{0.5, 360.0}, // StateAMPK (disposal.go)
	}
	inputs := []float64{0.0, 0.1, 0.3, 0.6, 0.8, 2.5}

	for _, c := range cases {
		for _, in := range inputs {
			d := smoothChargeDecayRate(in, in, c.kCharge, c.tauDecay)
			if d != 0 {
				t.Errorf("k=%.1f tau=%.0f input=%g: derivative at equilibrium = %.3e, want exactly 0",
					c.kCharge, c.tauDecay, in, d)
			}
			// Below the input: charge toward it (positive, pulling up).
			if d := smoothChargeDecayRate(in-1e-6, in, c.kCharge, c.tauDecay); d <= 0 {
				t.Errorf("k=%.1f tau=%.0f input=%g: below-threshold derivative = %.3e, want > 0 (charge)",
					c.kCharge, c.tauDecay, in, d)
			}
			// Above the input: relax back toward it (negative, pulling down).
			if d := smoothChargeDecayRate(in+1e-6, in, c.kCharge, c.tauDecay); d >= 0 {
				t.Errorf("k=%.1f tau=%.0f input=%g: above-threshold derivative = %.3e, want < 0 (relax)",
					c.kCharge, c.tauDecay, in, d)
			}
		}
	}
}

// TestSmoothChargeDecayRateDerivativeContinuousAcrossThreshold verifies the
// derivative is CONTINUOUS across the state == input threshold: the left and
// right limits agree within a tiny epsilon, so a small perturbation of the
// equilibrium produces no discontinuous jump (unlike the legacy strict `>`
// flip-flop, whose right limit at a nonzero equilibrium was -input/tau).
func TestSmoothChargeDecayRateDerivativeContinuousAcrossThreshold(t *testing.T) {
	const eps = 1e-9
	cases := []struct{ kCharge, tauDecay float64 }{
		{0.5, 120.0}, // StateSigma
		{0.5, 360.0}, // StateAMPK
	}
	inputs := []float64{0.0, 0.3, 0.8, 2.5}

	for _, c := range cases {
		for _, in := range inputs {
			left := smoothChargeDecayRate(in-eps, in, c.kCharge, c.tauDecay)
			right := smoothChargeDecayRate(in+eps, in, c.kCharge, c.tauDecay)
			jump := math.Abs(left - right)
			if jump > 1e-8 {
				t.Errorf("k=%.1f tau=%.0f input=%g: |left-right| = %.3e, want <= 1e-8 (continuous)",
					c.kCharge, c.tauDecay, in, jump)
			}
			// The legacy strict `>` form jumped by input/tau at the threshold
			// (right limit -input/tau vs left limit 0). The new jump must be
			// many orders of magnitude smaller where that legacy jump was nonzero.
			if in > 0 {
				legacyJump := in / c.tauDecay
				if jump > 1e-6*legacyJump {
					t.Errorf("k=%.1f tau=%.0f input=%g: jump %.3e not << legacy discontinuity %.3e",
						c.kCharge, c.tauDecay, in, jump, legacyJump)
				}
			}
		}
	}
}

// TestStateSigmaConvergesStationaryUnderConstantInput integrates the scalar
// Sigma ODE (via the production RK4 stepper) under a CONSTANT input and
// asserts it converges to input and then remains stationary there: no
// chatter, no overshoot, from either side of the threshold.
func TestStateSigmaConvergesStationaryUnderConstantInput(t *testing.T) {
	const input = 0.8 // constant raExcess (mg/kg/min above the 0.5 threshold)
	eq := func(t float64, s []float64) []float64 {
		return []float64{smoothChargeDecayRate(s[0], input, 0.5, 120.0)}
	}

	// Charge phase: start at 0 (below input), 1-min steps for 300 min.
	s := []float64{0}
	for min := 0; min < 300; min++ {
		s = solver.Integrate(float64(min), s, 1.0, eq)
		if s[0] > input+1e-9 {
			t.Fatalf("charge phase min %d: sigma = %.9f overshot input %g (chatter)",
				min, s[0], input)
		}
	}
	if math.Abs(s[0]-input) > 1e-6 {
		t.Errorf("after 300 min constant input: sigma = %.9f, want converged to %g", s[0], input)
	}

	// Stationary tail: remain exactly at the equilibrium, never oscillating.
	for min := 300; min < 420; min++ {
		prev := s[0]
		s = solver.Integrate(float64(min), s, 1.0, eq)
		if math.Abs(s[0]-input) > 1e-9 {
			t.Errorf("stationary phase min %d: sigma = %.12f drifted from %g (chatter)",
				min, s[0], input)
		}
		if math.Abs(s[0]-prev) > 1e-12 && s[0] != prev {
			// Allow pure float noise; any systematic move is chatter.
			if math.Abs(s[0]-prev) > 1e-9 {
				t.Errorf("stationary phase min %d: sigma moved %.3e -> %.3e (chatter)", min, prev, s[0])
			}
		}
	}

	// Relax phase: start above input, 5-min steps (the solver's coarse route)
	// for 2400 min — decays TO the input (not past it) and settles there.
	r := []float64{3.0}
	for min := 0; min < 2400; min += 5 {
		r = solver.Integrate(float64(min), r, 5.0, eq)
		if r[0] < input-1e-9 {
			t.Fatalf("relax phase min %d: sigma = %.9f undershot input %g (chatter)",
				min, r[0], input)
		}
	}
	if math.Abs(r[0]-input) > 1e-6 {
		t.Errorf("after 2400 min relax: sigma = %.9f, want settled at %g", r[0], input)
	}
}

// TestStateAMPKConvergesStationaryUnderConstantActivity drives the FULL
// model with a constant ActivityLevel and asserts the AMPK state converges to
// that level and remains stationary there (no chatter around the threshold),
// including through the coarse 5-min RK4 step.
func TestStateAMPKConvergesStationaryUnderConstantActivity(t *testing.T) {
	const level = 0.6
	m := NewStubbingtonModel(81.87, 110.0, 1.125, 360.0)
	m.SetActivityLevel(level)

	if m.ActivityLevel != level {
		t.Fatalf("SetActivityLevel(%g) = %g, want unchanged", level, m.ActivityLevel)
	}

	// Convergence: 1-min steps for 120 min (>> 1/kCharge = 2 min).
	for min := 0; min < 120; min++ {
		next := solver.Integrate(float64(min), m.GetStateVector(), 1.0, m.Equations)
		m.SetStateVector(next)
		if m.State[StateAMPK] > level+1e-9 {
			t.Fatalf("min %d: AMPK = %.9f overshot activity %g (chatter)",
				min, m.State[StateAMPK], level)
		}
	}
	if math.Abs(m.State[StateAMPK]-level) > 1e-6 {
		t.Errorf("after 120 min at activity %g: AMPK = %.9f, want converged", level, m.State[StateAMPK])
	}

	// Stationary tail through the coarse 5-min route: stays put, exactly.
	settled := m.State[StateAMPK]
	for min := 120; min < 300; min += 5 {
		next := solver.Integrate(float64(min), m.GetStateVector(), 5.0, m.Equations)
		m.SetStateVector(next)
		if math.Abs(m.State[StateAMPK]-level) > 1e-9 {
			t.Errorf("stationary phase min %d: AMPK = %.12f drifted from %g (chatter)",
				min, m.State[StateAMPK], level)
		}
	}
	_ = settled
}

// TestSmoothThresholdModelDerivativesZeroAtEquilibrium asserts the full-model
// derivatives are exactly zero at the equilibrium fixed points: StateSigma
// under fasting (empty gut -> raExcess = 0, sigma = 0) and StateAMPK with
// activity equal to the state.
func TestSmoothThresholdModelDerivativesZeroAtEquilibrium(t *testing.T) {
	// Sigma: fresh fasting model, sigma already at 0 with empty gut (input 0).
	m := NewStubbingtonModel(81.87, 110.0, 1.125, 360.0)
	m.State[StateSigma] = 0.0
	d := m.Equations(0, m.GetStateVector())
	if d[StateSigma] != 0 {
		t.Errorf("fasting equilibrium: dSigma = %.3e, want exactly 0 (stationary fixed point)", d[StateSigma])
	}

	// AMPK: state exactly equal to a nonzero constant activity level.
	const level = 0.45
	m2 := NewStubbingtonModel(81.87, 110.0, 1.125, 360.0)
	m2.SetActivityLevel(level)
	m2.State[StateAMPK] = level
	d2 := m2.Equations(0, m2.GetStateVector())
	if d2[StateAMPK] != 0 {
		t.Errorf("AMPK at activity equilibrium: dAMPK = %.3e, want exactly 0 (stationary fixed point)", d2[StateAMPK])
	}
}

// ============================================================================
// ITEM 6: StateSympXRTimer post-step clamp (>= 0)
// ============================================================================

// TestSympXRTimerClampHook verifies the registered post-step clamp hook
// floors a negative XR timer to exactly 0 and leaves foreign-length vectors
// untouched.
func TestSympXRTimerClampHook(t *testing.T) {
	if solver.PostStepClamp == nil {
		t.Fatal("solver.PostStepClamp not registered by the stubbington package")
	}

	// Negative timer in a full stubbington vector -> floored to exactly 0.
	v := make([]float64, NumStates)
	v[StateSympXRTimer] = -0.6667
	clampPostStepState(v)
	if v[StateSympXRTimer] != 0 {
		t.Errorf("clampPostStepState: timer = %.6f, want exactly 0", v[StateSympXRTimer])
	}

	// Zero and positive timers are untouched.
	v[StateSympXRTimer] = 0.0
	clampPostStepState(v)
	if v[StateSympXRTimer] != 0 {
		t.Errorf("clampPostStepState: zero timer changed to %.6f", v[StateSympXRTimer])
	}
	v[StateSympXRTimer] = 12.5
	clampPostStepState(v)
	if v[StateSympXRTimer] != 12.5 {
		t.Errorf("clampPostStepState: positive timer changed to %.6f", v[StateSympXRTimer])
	}

	// Foreign-length vectors (Hovorka=10, UvaPadova=27) pass through untouched.
	for _, n := range []int{1, 10, 27} {
		w := make([]float64, n)
		for i := range w {
			w[i] = -1.0
		}
		clampPostStepState(w) // must not panic or modify
		for i, val := range w {
			if val != -1.0 {
				t.Fatalf("foreign vector (len %d) modified at %d", n, i)
			}
		}
	}
}

// TestSympXRTimerNeverNegativeSettlesExactlyZero drives the XR timer to its
// boundary on BOTH RK4 solver paths and asserts it never goes negative and
// settles at exactly 0. The timer counts down at a piecewise-constant -1/min
// (endocrine.go); a 5-min RK4 step from 3.5 min evaluates k4 at t+dt < 0 and
// lands at -0.67 without the clamp.
func TestSympXRTimerNeverNegativeSettlesExactlyZero(t *testing.T) {
	// --- Path 1: solver.Integrate, single coarse 5-min step from 3.5 min. ---
	m := NewStubbingtonModel(81.87, 110.0, 1.125, 360.0)
	if !m.Endocrine.EnableSympathetic {
		t.Fatal("EnableSympathetic must default true for the XR timer derivative to run")
	}
	m.State[StateSympXRTimer] = 3.5 // small positive value, boundary-crossing under dt=5

	next := solver.Integrate(0, m.GetStateVector(), 5.0, m.Equations)
	if next[StateSympXRTimer] < 0 {
		t.Errorf("Integrate dt=5: XR timer = %.6f, want never negative", next[StateSympXRTimer])
	}
	if next[StateSympXRTimer] != 0 {
		t.Errorf("Integrate dt=5 from 3.5: XR timer = %.6f, want clamped to exactly 0", next[StateSympXRTimer])
	}

	// --- Path 2: solver.IntegrateFast, same coarse step. ---
	m2 := NewStubbingtonModel(81.87, 110.0, 1.125, 360.0)
	m2.State[StateSympXRTimer] = 3.5
	scratch := solver.NewScratchBuffer(NumStates)

	next2 := solver.IntegrateFast(0, m2.GetStateVector(), 5.0, m2.EquationsInto, scratch)
	if next2[StateSympXRTimer] < 0 {
		t.Errorf("IntegrateFast dt=5: XR timer = %.6f, want never negative", next2[StateSympXRTimer])
	}
	if next2[StateSympXRTimer] != 0 {
		t.Errorf("IntegrateFast dt=5 from 3.5: XR timer = %.6f, want clamped to exactly 0", next2[StateSympXRTimer])
	}

	// --- Path 3 (fast route), full countdown: XR dose -> 240-min timer,
	// integrated down and past the release boundary. Must stay >= 0 at every
	// step and settle at exactly 0. ---
	m3 := NewStubbingtonModel(81.87, 110.0, 1.125, 360.0)
	m3.AddStimulantDose(20.0, true)
	if got := m3.State[StateSympXRTimer]; got != 240.0 {
		t.Fatalf("AddStimulantDose(XR): timer = %g, want 240 min", got)
	}

	scratch3 := solver.NewScratchBuffer(NumStates)
	for min := 0; min < 300; min += 5 {
		next3 := solver.IntegrateFast(float64(min), m3.GetStateVector(), 5.0, m3.EquationsInto, scratch3)
		m3.SetStateVector(next3)
		if m3.State[StateSympXRTimer] < 0 {
			t.Fatalf("fast route min %d: XR timer = %.9f, want never negative", min, m3.State[StateSympXRTimer])
		}
	}
	if m3.State[StateSympXRTimer] != 0 {
		t.Errorf("after 300 min: XR timer = %.9f, want settled at exactly 0", m3.State[StateSympXRTimer])
	}
}