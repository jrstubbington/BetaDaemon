package stubbington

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
	BaseKtr  float64 // Conventional aspart transit rate (1/min), default 0.034238 (1.06x of 0.0323)
	FiaspKtr float64 // Fiasp transit rate with niacinamide (1/min; > BaseKtr), default 0.040545 (1.06x of 0.03825)

	// Niacinamide
	Kn                float64 // Niacinamide clearance rate (1/min), default 0.05 (t½≈13.9 min)
	EnableNiacinamide bool

	// Dual-pathway absorption
	EnableDualPathway bool
	KLymph float64 // Lymphatic drainage rate (1/min), ~58 min time constant

	// SC degradation
	Kdeg float64 // SC protease degradation rate (1/min)

	// Depot penalty
	EnableDepotPenalty bool

	// Site-age barrier & macrophage degradation penalties (default off; opt-in for legacy ablations).
	EnableSiteAgePenalty bool

	// Exercise SC blood flow
	EnableExerciseSCBloodFlow bool

	// Opt-in SubQ architecture switches (HexamerTwoTank default false; MonomerFractionOverride <=0 uses DefaultMonomerFraction).
	HexamerTwoTank          bool    // Bypass T3: 2-tank T1->T2 hexamer chain instead of T1->T2->T3
	MonomerFractionOverride float64 // Overrides DefaultMonomerFraction (0.60) when > 0 && <= 1
}

// DefaultMonomerFraction is the fast-absorbing monomer fraction for Fiasp boluses
// calibrated under H2_C3_Hep84 (70% fast monomer / 30% hexamer).
const DefaultMonomerFraction = 0.70

// CapillarySatKmU and CapillarySatKmPmol parameterize Michaelis-Menten
// subcutaneous capillary transport saturation on the terminal exit pool
// (T5 + T2 in 2-tank hexamer mode, T5 + T3 in 3-tank mode), replacing
// the empirical fractal depot exponent with a local, mass-conserving law.
// DualPathwaySlowFrac/FastFrac and Default*Ktr reflect the H2_C3_Hep84 calibration.
const (
	CapillarySatKmU    = 16.0
	CapillarySatKmPmol = CapillarySatKmU * 6000.0

	DualPathwaySlowFrac = 0.06
	DualPathwayFastFrac = 1.0 - DualPathwaySlowFrac

	DeepDepotThresholdPmol = 18000.0 // 3.0U threshold (18,000 pmol)
	DeepDepotSpanPmol      = 84000.0
	DeepDepotMaxFrac       = 0.125

	// V1_MildDepot volume-dependent SC entry-pool (T1 + T4) slowdown constants.
	EntryPoolDepotThreshU   = 6.0
	EntryPoolDepotAlpha     = 0.12
	EntryPoolDepotMinFactor = 0.25

	DefaultBaseKtr  = 0.034238 * 1.05 * 0.95
	DefaultFiaspKtr = 0.040545 * 1.05 * 0.95
)

func (ins *InsulinSubsystem) monomerFraction() float64 {
	if !ins.EnableNiacinamide {
		return 0.0
	}
	if ins.MonomerFractionOverride > 0 && ins.MonomerFractionOverride <= 1.0 {
		return ins.MonomerFractionOverride
	}
	return DefaultMonomerFraction
}

// FormulationPreset is an additive, opt-in rapid-acting insulin preset
// (provider/pump plan step 2.8). It selects the niacinamide switch, the
// BASE (pre-KtrMultiplier) transit rates and the monomer fraction; the
// NumStates / parameter-vector layout is unchanged, and tuning parameter 16
// (KtrMultiplier) still scales both transit rates multiplicatively.
//
// The zero default (no preset applied) and PresetFiasp reproduce the frozen
// Fiasp wiring bit-for-bit. PresetNovolog / PresetHumalog are DESIGN
// DEFAULTS (no niacinamide, no stabilised monomer fraction) that must be
// verified against clinical PK data before being relied upon.
type FormulationPreset struct {
	Name string
	// EnableNiacinamide turns on the niacinamide-accelerated biphasic model
	// (Fiasp-like). Conventional analogues leave it off.
	EnableNiacinamide bool
	// BaseKtr / FiaspKtr are the base Erlang transit rates (1/min) before
	// the param-16 KtrMultiplier. FiaspKtr is only used with niacinamide.
	BaseKtr, FiaspKtr float64
	// MonomerFraction is the fast-absorbing monomer fraction (0 = none).
	// Only effective when EnableNiacinamide is true (see monomerFraction).
	MonomerFraction float64
}

// PresetFiasp returns the preset matching the frozen constructor defaults.
func PresetFiasp() FormulationPreset {
	return FormulationPreset{
		Name: "fiasp", EnableNiacinamide: true,
		BaseKtr: DefaultBaseKtr, FiaspKtr: DefaultFiaspKtr, MonomerFraction: DefaultMonomerFraction,
	}
}

// PresetNovolog returns a conventional insulin aspart preset (no
// niacinamide). Design default: the Fiasp BaseKtr, which the model comments
// identify as conventional aspart.
func PresetNovolog() FormulationPreset {
	return FormulationPreset{Name: "novolog", BaseKtr: DefaultBaseKtr, FiaspKtr: DefaultBaseKtr}
}

// PresetHumalog returns a conventional insulin lispro preset (no
// niacinamide). Design default: marginally faster transit than aspart.
func PresetHumalog() FormulationPreset {
	return FormulationPreset{Name: "humalog", BaseKtr: 0.034, FiaspKtr: 0.034}
}

// FormulationPresetByName resolves "fiasp", "novolog" or "humalog".
func FormulationPresetByName(name string) (FormulationPreset, bool) {
	switch name {
	case "fiasp":
		return PresetFiasp(), true
	case "novolog":
		return PresetNovolog(), true
	case "humalog":
		return PresetHumalog(), true
	}
	return FormulationPreset{}, false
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

	// Read insulin states
	Ip := state[StateIp]
	Il := state[StateIl]
	T1 := state[StateT1]
	T2 := state[StateT2]
	T3 := state[StateT3]
	T4 := state[StateT4]
	T5 := state[StateT5]
	TLymph := state[StateTLymph]
	NiaSc := state[StateNia]
	I1 := state[StateI1]
	Id := state[StateId]
	I := Ip / ins.VI

	// ─── Niacinamide Vasodilation ────────────────────────────────────────
	derivs[StateNia] = insulinRate - ins.Kn*NiaSc

	// ─── Depot Penalty (Replaced by Dual-Pool Split) ───────────────────────
	// We no longer use a dynamic penalty on kDissoc because it decays too quickly.
	// Instead, we use Approach B: splitting large payloads into a deep-tissue compartment (TLymph).

	totalDepot := T1 + T2 + T3 + T4 + T5
	if TLymph > 0 {
		totalDepot += TLymph
	}

	niaRatio := 0.0
	if totalDepot > 0 {
		niaRatio = NiaSc / totalDepot
	}
	if niaRatio > 1.0 {
		niaRatio = 1.0
	}

	// ─── Transit Rate ───────────────────────────────────────────────────
	// FiaspKtr > BaseKtr so high niacinamide saturation right after injection (niaRatio -> 1)
	// accelerates kFast to FiaspKtr and relaxes back toward BaseKtr as NiaSc clears.
	var kFast float64
	if ins.EnableNiacinamide {
		niaMix := niaRatio
		kFast = ins.BaseKtr + niaMix*(ins.FiaspKtr-ins.BaseKtr)
	} else {
		kFast = ins.BaseKtr
	}

	// ─── Site Age: Fibrous Encapsulation ────────────────────────────────
	// Disabled by default (Clean-B); enable via EnableSiteAgePenalty for legacy ablations.
	if ins.EnableSiteAgePenalty {
		siteAge := ctx.SiteAgeHours // Ranges from 0.0 to 72.0+

		// 1. The Fibrous Barrier Penalty (Slows Absorption)
		// Drops kFast by up to 40% as the site approaches 72 hours
		barrierPenalty := 0.0
		if siteAge > 48.0 {
			// Scales smoothly from 0% at 48h to ~40% at 72h
			barrierPenalty = 0.40 * (siteAge - 48.0) / 24.0
			if barrierPenalty > 0.60 {
				barrierPenalty = 0.60 // Cap at 60% degradation
			}
		}
		kFast *= (1.0 - barrierPenalty)
	}

	// Exercise-induced SC blood flow acceleration
	if ins.EnableExerciseSCBloodFlow && ctx.ActivityLevel > 0 {
		kFast *= ExerciseSCBloodFlowFactor(ctx.ActivityLevel)
	}

	// ATBF Trap (Fasting Vasoconstriction)
	// Removed the 95% clamp. Trapping 95% of basal insulin created a massive
	// unphysiological depot that flooded the system upon eating, simulating
	// a huge endogenous insulin spike and causing the optimizer to recommend 0.0U.
	ghrelin := state[StateGhrelin]
	atbfClamp := 1.0 // 1.0 - 0.95*ghrelin
	kFast *= atbfClamp

	// ─── Dual-Pathway Fractions ─────────────────────────────────────────
	fFast := 1.0
	fSlow := 0.0
	if ins.EnableDualPathway {
		fFast = DualPathwayFastFrac
		fSlow = DualPathwaySlowFrac
	}

	kLymph := ins.KLymph
	if kLymph <= 0 {
		kLymph = 0.010
	}
	kLymph *= atbfClamp

	// ─── 5-Compartment Erlang Chain ODEs ─────────────────────────────────
	// Fiasp contains a stabilized monomer fraction (~30% default) that absorbs almost immediately,
	// while the remaining hexamers (~70%) must dissociate (T1 -> T3, or T1 -> T2 if HexamerTwoTank).
	monomerFraction := ins.monomerFraction()
	
	monomerRate := insulinRate * monomerFraction
	hexamerRate := insulinRate * (1.0 - monomerFraction)
	
	// Approach B: Dual-Pool Split for Large Boluses
	// A massive injection forces insulin deep into the subcutaneous tissue, where it is trapped 
	// (surface area to volume ratio) and slowly leaks out over 5-6 hours.
	deepFraction := 0.0
	if totalDepot > DeepDepotThresholdPmol {
		deepFraction = (totalDepot - DeepDepotThresholdPmol) / DeepDepotSpanPmol
		if deepFraction < 0.0 {
			deepFraction = 0.0
		} else if deepFraction > DeepDepotMaxFrac {
			deepFraction = DeepDepotMaxFrac
		}
	}
	
	deepRate := hexamerRate * deepFraction
	normalHexamerRate := hexamerRate * (1.0 - deepFraction)

	// Optional legacy depot penalty (disabled by default; capillary saturation below
	// provides the local, mass-conserving large-bolus transport slowdown).
	depotSpeedFactor := 1.0
	if ins.EnableDepotPenalty && totalDepot > 18000.0 {
		excessU := (totalDepot - 18000.0) / 6000.0
		depotSpeedFactor = 1.0 / (1.0 + 0.11*excessU)
		if depotSpeedFactor < 0.55 {
			depotSpeedFactor = 0.55
		}
	}

	// kdeg applies only to T1-T3 (pre-capillary proteolysis in SC tissue).
	// Vasoconstriction slows local enzymatic activity slightly (temperature drop),
	// but proteases still aggressively destroy trapped insulin. We use a much softer
	// clamp (max 50% reduction) so that insulin trapped by fasting IS actually destroyed,
	// matching real-world bioavailability loss during extreme vasoconstriction.
	//
	// CLAMP: floor the enzymatic factor at 0.10. During deep fasting
	// (Ghrelin > 1.8 from RK4 step overshoot) the raw expression
	// 1 - 0.50*ghrelin could drop below 0 and flip kdeg NEGATIVE —
	// turning proteolytic destruction into creation of insulin mass.
	// Real SC proteases retain activity during vasoconstriction (never <10%).
	enzymaticClamp := 1.0 - 0.50*ghrelin
	if enzymaticClamp < 0.10 {
		enzymaticClamp = 0.10
	}

	// 2. The Macrophage Degradation Modifier (Destroys Insulin)
	// Increases kdeg as the immune system swarms the site (when EnableSiteAgePenalty is enabled).
	immuneResponseModifier := 1.0
	if ins.EnableSiteAgePenalty && ctx.SiteAgeHours > 24.0 {
		// kdeg slowly doubles by hour 72 and caps at 3.0 (120h wear)
		immuneResponseModifier = 1.0 + (ctx.SiteAgeHours-24.0)/48.0
		if immuneResponseModifier > 3.0 {
			immuneResponseModifier = 3.0
		}
	}
	kdeg := ins.Kdeg * enzymaticClamp * immuneResponseModifier

	// V1_MildDepot: volume-dependent SC depot slowdown on the fresh injection entry
	// pool (T1 + T4). Boluses <= 6.0U and split/extended waves stay bit-identical
	// (factor = 1.0), while single 12-16U boluses smoothly delay absorption (~+16m at 15U).
	depotVolFactor := 1.0
	if entryU := (T1 + T4) / 6000.0; entryU > EntryPoolDepotThreshU {
		depotVolFactor = 1.0 / (1.0 + EntryPoolDepotAlpha*(entryU-EntryPoolDepotThreshU))
		if depotVolFactor < EntryPoolDepotMinFactor {
			depotVolFactor = EntryPoolDepotMinFactor
		}
	}

	// Physically decouple Dissociation (T1->T3) from Diffusion (T4->T5)
	// Niacinamide speeds up capillary diffusion (kDiff) via vasodilation.
	kDissoc := kFast * depotSpeedFactor * depotVolFactor

	kDiff := kFast * depotSpeedFactor * depotVolFactor

	// Mass-conserving local capillary transport saturation on the terminal SC exit pool.
	capPool := T5 + T3
	if ins.HexamerTwoTank {
		capPool = T5 + T2
	}
	capSat := 1.0
	if capPool > 0 {
		capSat = 1.0 / (1.0 + capPool/CapillarySatKmPmol)
	}

	exitT5 := kDiff * capSat * T5
	derivs[StateT1] = normalHexamerRate - kDissoc*T1 - kdeg*T1
	derivs[StateT4] = monomerRate - kDiff*T4 // Monomers only
	derivs[StateT5] = kDiff*T4 - exitT5

	var RaI float64
	if ins.HexamerTwoTank {
		exitT2 := kDissoc * capSat * T2
		exitT3 := kDissoc * capSat * T3
		derivs[StateT2] = kDissoc*T1 - exitT2 - kdeg*T2
		// 2-tank hexamer chain: T2 exits directly to plasma/lymph; drain any residual T3 safely.
		derivs[StateT3] = -exitT3 - kdeg*T3
		derivs[StateTLymph] = deepRate + fSlow*exitT2 - kLymph*TLymph
		RaI = (exitT5 + fFast*exitT2 + exitT3 + kLymph*TLymph) / ctx.BW
	} else {
		exitT3 := kDissoc * capSat * T3
		derivs[StateT2] = kDissoc*T1 - kDissoc*T2 - kdeg*T2
		derivs[StateT3] = kDissoc*T2 - exitT3 - kdeg*T3
		derivs[StateTLymph] = deepRate + fSlow*exitT3 - kLymph*TLymph
		RaI = (exitT5 + fFast*exitT3 + kLymph*TLymph) / ctx.BW
	}

	// ─── Plasma Kinetics ────────────────────────────────────────────────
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
	// Old value of 100.0 created a clearance ceiling of 0.5 pmol/min, trapping
	// insulin in plasma for 200+ hours. Raised to 2500.0 for a realistic
	// ceiling of ~12 pmol/min, clearing a 1U bolus within 4-5 hours.
	KmIp := 2500.0 * ins.VI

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
