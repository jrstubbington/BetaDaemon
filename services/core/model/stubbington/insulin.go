package stubbington

import "math"

// =============================================================================
// Insulin Subsystem: SC Absorption + Plasma Kinetics
// =============================================================================
//
// This subsystem models subcutaneous insulin absorption (injection site →
// plasma) and plasma/hepatic insulin kinetics. It is the most mature
// subsystem, having been extensively validated in the UvaPadova variant.
//
// Architecture:
//   1. 2-compartment Erlang transit chain (T1→T2→plasma) + Sprint Pool (Tsprint1→Tsprint2)
//      Produces rapid-onset appearance matching Fiasp PK (Haahr 2017)
//   2. Dual-pathway absorption: fast capillary (90%) + slow lymphatic (10%)
//   3. Niacinamide (Fiasp) vasodilation modulation of transit rate
//   4. SC insulin degradation (IDE/cathepsins, ~20% loss)
//   5. Two-compartment plasma kinetics (Ip ↔ Il) with hepatic extraction
//   6. Delayed insulin signal chain (I1, Id) for EGP suppression
//
// References:
//   - Haahr H, Heise T. 2017. "Fiasp pharmacokinetics." Diabetes Obes Metab.
//   - Heise T et al. 2017. "Faster-acting insulin aspart." Clin Pharmacokinet.
//   - Dalla Man C et al. 2014. "UVA/PADOVA T1D Simulator." JDST.

// InsulinSubsystem holds parameters and computes derivatives for SC absorption
// and plasma insulin kinetics.
type InsulinSubsystem struct {
	// Plasma kinetics (Dalla Man 2014)
	VI  float64 // Insulin distribution volume (L/kg)
	M1  float64 // Hepatic→peripheral rate (1/min)
	M2  float64 // Peripheral→hepatic rate (1/min)
	M4  float64 // Peripheral clearance rate (1/min)
	M5  float64 // Hepatic extraction coefficient (min*kg/pmol)
	M6  float64 // Hepatic extraction fraction
	Ki  float64 // Delayed insulin signal rate (1/min)
	Ipb float64 // Basal plasma insulin concentration (pmol/L)

	// Erlang chain parameters
	BaseKtr float64 // Conventional aspart transit rate (1/min), default 0.073
	FiaspKtr float64 // Fiasp transit rate with full niacinamide (1/min), default 0.30

	// Niacinamide
	Kn float64 // Niacinamide clearance rate (1/min), t½≈14 min
	EnableNiacinamide bool

	// Dual-pathway absorption
	EnableDualPathway bool
	KLymph float64 // Lymphatic drainage rate (1/min), ~58 min time constant

	// SC degradation
	Kdeg float64 // SC protease degradation rate (1/min)

	// Depot penalty
	EnableDepotPenalty bool

	// Exercise SC blood flow
	EnableExerciseSCBloodFlow bool
}

// ComputeDerivatives calculates all insulin subsystem derivatives.
//
// Returns InsulinOutput with key values for other subsystems.
func (ins *InsulinSubsystem) ComputeDerivatives(state []float64, ctx *StepContext,
	insulinRate float64) (InsulinOutput, [NumStates]float64) {

	var derivs [NumStates]float64

	// ─── Continuous Bolus Delivery ──────────────────────────────────────
	// Boluses are now injected instantaneously via AddInsulin, avoiding ODE step artifacts.
	// We only process the basal rate here.
	derivs[StatePendingBolusU] = 0 // Deprecated state

	// Read insulin states
	Ip := state[StateIp]
	Il := state[StateIl]
	T1 := state[StateT1]
	T2 := state[StateT2]
	T3 := state[StateT3]
	T4 := state[StateT4]
	T5 := state[StateT5]
	TLymph := state[StateTLymph]
	Tsprint1 := state[StateTsprint1]
	Tsprint2 := state[StateTsprint2]
	NiaSc := state[StateNia]
	I1 := state[StateI1]
	Id := state[StateId]

	I := Ip / ins.VI

	// ─── Niacinamide Vasodilation ────────────────────────────────────────
	derivs[StateNia] = insulinRate - ins.Kn*NiaSc

	// ─── Depot Penalty (Square-Cube Law) ────────────────────────────────
	totalDepot := T1 + T2 + T3 + T4 + T5 + Tsprint1 + Tsprint2
	if TLymph > 0 {
		totalDepot += TLymph
	}

	depotPenalty := 1.0
	if ins.EnableDepotPenalty && totalDepot > 30000.0 {
		depotPenalty = math.Pow(totalDepot/30000.0, -0.15)
	}

	// Niacinamide vasodilation negation of depot penalty
	niaRatio := 0.0
	if totalDepot > 0 {
		niaRatio = NiaSc / totalDepot
	}
	if niaRatio > 1.0 {
		niaRatio = 1.0
	}

	vasoNegate := 0.0
	if ins.EnableNiacinamide {
		vasoNegate = 0.8 * niaRatio
	}
	adjustedPenalty := depotPenalty + vasoNegate*(1.0-depotPenalty)

	// ─── Transit Rate ───────────────────────────────────────────────────
	var kFast float64
	if ins.EnableNiacinamide {
		niaMix := niaRatio
		kFast = ins.BaseKtr + niaMix*(ins.FiaspKtr-ins.BaseKtr)
	} else {
		kFast = ins.BaseKtr
	}

	// Exercise-induced SC blood flow acceleration
	if ins.EnableExerciseSCBloodFlow && ctx.ActivityLevel > 0 {
		kFast *= ExerciseSCBloodFlowFactor(ctx.ActivityLevel)
	}

	// Apply depot penalty
	kFast *= adjustedPenalty

	// ─── Dual-Pathway Fractions ─────────────────────────────────────────
	fFast := 1.0
	fSlow := 0.0
	if ins.EnableDualPathway {
		if ins.EnableNiacinamide {
			fFast = 0.90 // 90% fast capillary for Fiasp
			fSlow = 0.10
		} else {
			fFast = 0.80 // 80% fast capillary for standard aspart
			fSlow = 0.20
		}
	}

	kLymph := ins.KLymph
	if kLymph <= 0 {
		kLymph = 0.012
	}

	// ─── 2-Compartment Erlang Chain (UvaPadova Standard) ─────────────────
	// kdeg applies only to T1 (pre-capillary proteolysis in SC tissue)
	kdeg := ins.Kdeg

	// Capillary path directly uses T1 -> T2 -> Plasma
	derivs[StateT1] = insulinRate - kFast*T1 - kdeg*T1
	derivs[StateT2] = fFast*kFast*T1 - kFast*T2
	derivs[StateTLymph] = fSlow*kFast*T1 - kLymph*TLymph

	// Unused legacy compartments (zeroed to preserve NumStates = 42 for DB compatibility)
	derivs[StateT3] = -kFast*T3
	derivs[StateT4] = -kFast*T4
	derivs[StateT5] = -kFast*T5

	// ─── Sprint Pool (Biphasic Hand-Off) ─────────────────────────────────
	// The sprint pool absorbs roughly 2x faster than the marathon pool, bypassing the long T1-T3 delay.
	kSprint := kFast * 2.0 
	derivs[StateTsprint1] = -kSprint*Tsprint1 - kdeg*Tsprint1
	derivs[StateTsprint2] = kSprint*Tsprint1 - kSprint*Tsprint2

	// Insulin appearance from both pathways
	RaI := (kFast*T2 + kLymph*TLymph + kSprint*Tsprint2) / ctx.BW

	// ─── Plasma Kinetics ────────────────────────────────────────────────
	HE := ins.M5 * Il
	if HE > 0.9 {
		HE = 0.9
	}
	m3 := ins.M6

	// Receptor-mediated saturable insulin clearance.
	// We split clearance into a basal component (linear) and an excess component (saturable).
	// This preserves the exact steady-state fasting equilibrium while correctly modeling 
	// the receptor traffic-jam that causes long tails after massive boluses.
	basalIp := ins.Ipb * ins.VI
	if Ip < basalIp {
		basalIp = Ip
	}
	excessIp := Ip - basalIp

	// KmIp is the half-saturation point for excess insulin. 
	// For T1D, clinical clearance saturates earlier than in healthy subjects.
	// We lower this to 100 pmol/L to create a very strong long-tail effect for large boluses.
	KmIp := 100.0 * ins.VI

	clearedBasal := ins.M4 * basalIp
	clearedExcess := (ins.M4 * excessIp) / (1.0 + excessIp/KmIp)

	derivs[StateIp] = -ins.M2*Ip - clearedBasal - clearedExcess + ins.M1*Il + RaI
	derivs[StateIl] = ins.M2*Ip - (ins.M1+m3)*Il

	// ─── Delayed Insulin Signal ─────────────────────────────────────────
	derivs[StateI1] = -ins.Ki * (I1 - I)
	derivs[StateId] = -ins.Ki * (Id - I1)

	return InsulinOutput{
		I:          I,
		Id:         Id,
		Il:         Il,
		RaI:        RaI,
		TotalDepot: totalDepot,
	}, derivs
}
