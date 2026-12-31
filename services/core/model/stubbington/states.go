// Package stubbington implements the Stubbington-Padova T1D metabolic model.
//
// This is an anatomically-organized decomposition of the UVA/Padova Type 1
// Diabetes Simulator (Dalla Man 2014), designed to eliminate the double-counting
// problems that arise when extending the lumped-compartmental UVA/Padova model
// with mechanistic sub-models.
//
// The key insight: UVA/Padova uses aggregate rate constants that implicitly
// account for processes (e.g., hepatic first-pass extraction is embedded in the
// bioavailability constant F=0.90). Adding explicit models of those same
// processes on top creates mathematical degeneracy — the optimizer resolves
// the conflict by pushing physiological constants to non-physical values.
//
// The Stubbington-Padova model decomposes the monolithic ODE into organ-level
// subsystems (gut, liver, insulin, disposal, endocrine, sensor), each with
// its own state variables and physiologically-grounded equations. Extensions
// that previously fought the base model are absorbed natively into the
// subsystem that owns the underlying physiology.
//
// Reference: Stubbington JR (2026). "Decomposition of the UVA/Padova T1D
// Simulator for Patient-Specific Metabolic Modeling." [In preparation]
package stubbington

// =============================================================================
// State Vector Index Constants
// =============================================================================
//
// The ODE state vector is organized by subsystem. Each subsystem owns a
// contiguous block of indices. This makes it easy to:
//   1. Read/write subsystem-specific states without collision
//   2. Add states to a subsystem without renumbering others (append at end)
//   3. Debug by inspecting a subsystem's slice of the state vector
//
// IMPORTANT: Adding a new state? Append it BEFORE NumStates and update the
// owning subsystem's documentation. Never reorder existing indices — the
// optimizer's saved parameter vectors reference these positions.

const (
	// ─── Core Glucose Pools ─────────────────────────────────────────────
	StateGp = iota // 0: Plasma glucose mass (mg/kg)
	StateGt        // 1: Tissue glucose mass (mg/kg)

	// ─── Insulin Subsystem ──────────────────────────────────────────────
	StateIp     // 2: Plasma insulin (pmol/kg)
	StateIl     // 3: Hepatic insulin (pmol/kg)
	StateT1     // 4: SC transit compartment 1 — injection site (pmol)
	StateT2     // 5: SC transit compartment 2 (pmol)
	StateT3     // 6: SC transit compartment 3 (pmol)
	StateT4     // 7: SC transit compartment 4 (pmol)
	StateT5     // 8: SC transit compartment 5 — exits to plasma (pmol)
	StateTLymph // 9: Slow lymphatic drainage pool (pmol)
	StateNia    // 10: Niacinamide (vasodilator) SC concentration (pmol)
	StateI1     // 11: Delayed insulin signal 1 (pmol/L)
	StateId     // 12: Delayed insulin signal 2 (pmol/L)

	// ─── Gut Subsystem (Multi-Stream Digestion) ─────────────────────────
	StateQsto1Carb // 13: Solid carbohydrate in stomach — grinding (mg)
	StateQsto2Carb // 14: Liquid carbohydrate in stomach — pyloric emptying (mg)
	StateQgutCarb  // 15: Intestinal carbohydrate absorption pool (mg)
	StateGPortal   // 16: Portal vein glucose mass (mg)
	StateQstoFat   // 17: Fat in stomach (mg)
	StateQgutFat   // 18: Duodenal fat — drives CCK brake signal (mg)
	StateQstoProt  // 19: Protein in stomach (mg)
	StateQgutProt  // 20: Intestinal amino acid pool (mg)
	StatePHepatic  // 21: Hepatic GNG processing pool (mg)
	StatePGlucose  // 22: GNG glucose release pool (mg)

	// ─── Disposal Subsystem ─────────────────────────────────────────────
	// Two-step insulin signaling cascade (Phase 3):
	// I → XReceptor (receptor/Akt activation, fast τ≈5 min)
	//   → X (GLUT4 translocation, medium τ≈20 min)
	// The convolution breaks ISM×IAS degeneracy.
	StateX          // 23: GLUT4 translocation — final disposal effector (pmol/L above basal)
	StateXs         // 24: Slow insulin action — glycogen synthase (pmol/L above basal)
	StateRup        // 25: Reserved legacy no-op slot (kept to preserve ODE state indices)
	StateXReceptor  // 26: Upstream insulin receptor/Akt activation (pmol/L above basal)

	// ─── Liver Subsystem ────────────────────────────────────────────────
	StateGlycogen // 27: Hepatic glycogen store (mg/kg) — dual-pathway model

	// ─── Endocrine Subsystem ────────────────────────────────────────────
	StateSRGlucagon // 28: Glucagon-driven hepatic stimulation (mg/kg/min)
	StateEpiEffect  // 29: Epinephrine effect compartment (dimensionless, 0–1)

	// ─── Sensor Subsystem ───────────────────────────────────────────────
	StateGcgm // 30: CGM sensor glucose (mg/dL)

	// ─── TEF (promoted from forward Euler to proper ODE) ────────────────
	StateTEFGut    // 31: Thermic energy in gut (kcal)
	StateTEFActive // 32: Thermic energy being actively metabolized (kcal)

	// ─── Sympathetic Drive (promoted from forward Euler to proper ODE) ──
	StateSympPlasma // 33: Stimulant plasma concentration (mg)

	// ─── Adaptive Disposal Zero-Point ────────────────────────────────────
	// Insulin receptor desensitization / tachyphylaxis: the cascade's
	// zero-point slowly tracks ambient plasma insulin I with τ≈200 min.
	// EFFECT: Sustained autobasal changes get absorbed (I ≈ IpbAdapt),
	// so the cascade stays silent during homeostatic basal modulation.
	// Fast bolus spikes still drive the cascade (I >> IpbAdapt).
	// PHYSIOLOGY: Prolonged insulin exposure → receptor internalization
	// → reduced surface receptor density (Gavin 1974, Roth 1975).
	StateIpbAdapt // 34: Adaptive cascade zero-point (pmol/L)
	StatePyloricBrake // 35: Inertial state of the pyloric sphincter (0=open, 1=closed)
	StateGhrelin  // 36: Ghrelin / fasting motility accelerator (dimensionless, 0-1)
	StateSigma    // 37: Glycogen repletion signal (keeps NHGU active post-meal)
	StateAMPK     // 38: AMPK activity flux (persists insulin sensitivity post-exercise)
	StatePlasmaFFA // 39: Plasma Free Fatty Acids (mg/dL or relative scale)

	// ─── Endocrine Sympathetic ODEs (New) ───────────────────────────────
	StateSympXRTimer // 40: XR delayed-release timer (minutes)
	StateSympGutXR   // 41: XR gut absorption compartment (mg)
	StateSympGutIR   // 42: IR gut absorption compartment (mg)

	// ─── Gut Erlang & Lipid-Bound Biphasic Emptying (New) ───────────────
	StateQsto1_Antrum    // 43: Lower stomach grinding zone (mg)
	StateQsto_LipidBound // 44: Carbs physically trapped by fat, awaiting emulsification (mg)
	
	// ─── Stress Response ODEs (New) ─────────────────────────────────────
	StateCortisol      // 45: Cortisol effect from prolonged insulin deficiency (dimensionless)
	StateSympTolerance // 46: Slow sympathetic receptor desensitization / withdrawal state (dimensionless)
	StateQstoLiqCarb   // 47: Liquid-phase stomach carb pool stage 1 (Magenstrasse, mg)
	StateQstoLiq2Carb  // 48: Pre-pyloric liquid-phase stomach carb pool stage 2 (mg)
	StateHepaticGKAct  // 49: Catalytic fructose-driven hepatic GK/GKRP cytosolic translocation [0, 1]
	StateCapillaryPerf // 50: Microvascular capillary recruitment effector M_perf [0, 1]
	StateNEATSens      // 51: Slow low-intensity walking/NEAT insulin sensitivity integrator [0, 1]
	StateEndoFFA       // 52: Endogenous insulin-suppressed lipolysis / second-meal priming state [0=fully primed, 1=fasting/unprimed]

	NumStates // 53: Total number of ODE state variables
)

// =============================================================================
// Subsystem Communication Types
// =============================================================================
//
// Each subsystem's ComputeDerivatives method returns an output struct containing
// the key physiological values that other subsystems need. This makes cross-organ
// coupling explicit and traceable.

// StepContext holds shared per-step values that multiple subsystems need.
// Computed once at the top of Equations() to avoid redundant calculation.
type StepContext struct {
	T                float64 // Current integration time within the 5-min step (0–5)
	TimeSinceMeal    float64 // Minutes since last meal (for fasting/fed transitions)
	WallClockHour    float64 // Wall clock hour (0.0–24.0) for circadian modifiers
	ActivityLevel    float64 // Normalized exercise intensity [0.0–1.0]
	BW               float64 // Body weight (kg)
	BasalInsulinRate float64 // Current basal insulin delivery (pmol/min)
	SiteAgeHours       float64 // Infusion site age in hours (0.0 - 72.0+)
	Trailing72hBG      float64 // Causal 72h EWMA glucose (mg/dL; 0 = disabled/unseeded)
	SensorAgeHours     float64 // CGM sensor age in hours (0.0 - 240.0+)
	HasWakeTime        bool    // True when a daily wake timestamp is available for FOTF
	MinutesSinceWake   float64 // Minutes elapsed since daily wake (0–240 active)
	CaffeineNorm       float64 // Active plasma caffeine load normalized to 150 mg reference
	ActiveAlcoholGrams float64 // Active hepatic ethanol load E_active(t) in grams
}

// GutOutput carries values from the gut subsystem to liver and core.
type GutOutput struct {
	Ra               float64 // Carb glucose appearance rate BEFORE portal extraction (mg/kg/min)
	RaProtein        float64 // Glucose from protein GNG (mg/kg/min) — bypasses portal extraction
	PortalRa         float64 // Glucose arriving in systemic plasma AFTER portal extraction (mg/kg/min)
	CCKSignal        float64 // CCK/GLP-1 brake signal from duodenal fat (dimensionless, 0–1)
	Qsto             float64 // Total stomach carb contents for kempt calculation (mg)
	EffectiveRa      float64 // Total glucose appearance in systemic plasma (mg/kg/min)
	QgutFat          float64 // Fat in duodenum (for external diagnostics)
	TotalStomachMass float64 // Total mass in stomach (carbs+fat+protein) in mg (for Vagal stretch signal)
	QgutCarb             float64 // Carbs in small intestine in mg (for Incretin/GLP-1 signal)
	FFA                  float64 // Plasma Free Fatty Acids (for Randle Cycle MIIR signal)
	PortalFructoseFluxGh float64 // Portal fructose appearance rate driving catalytic hepatic GK/GKRP translocation (g/hr)
}

// InsulinOutput carries values from the insulin subsystem to disposal and liver.
type InsulinOutput struct {
	I            float64 // Plasma insulin concentration (pmol/L)
	Id           float64 // Delayed insulin signal for EGP suppression (pmol/L)
	Il           float64 // Hepatic insulin for hepatic extraction (pmol/L)
	RaI          float64 // Insulin appearance rate from SC depot (pmol/kg/min)
	TotalDepot   float64 // Total SC insulin across all compartments (pmol)
}

// DisposalOutput carries values from the disposal subsystem to core.
type DisposalOutput struct {
	Uid      float64 // Total insulin-dependent glucose disposal (mg/kg/min)
	Uii      float64 // Insulin-independent disposal — CNS (mg/kg/min)
	UidNIMGU float64 // Non-insulin-mediated glucose uptake (mg/kg/min)
	UidTEF   float64 // Thermic effect of food disposal boost (mg/kg/min)

	// Tissue-specific breakdown (Phase 3)
	UidMuscle        float64 // Skeletal muscle GLUT4 disposal (mg/kg/min)
	UidAdipose       float64 // Adipose tissue GLUT4 disposal (mg/kg/min)
	UidExercise      float64 // AMPK-mediated contraction uptake (mg/kg/min)
	EffectiveX       float64 // Final GLUT4 effector value for liver cross-coupling
	CaffeineISFactor float64 // Caffeine peripheral insulin-sensitivity factor (1.0 = neutral)
	FOTFISFactor     float64 // FOTF peripheral insulin-sensitivity factor (1.0 = neutral)
}

// LiverOutput carries values from the liver subsystem to core.
type LiverOutput struct {
	EGP             float64 // Endogenous glucose production (mg/kg/min)
	FPIABoost       float64 // First-Phase Insulin Absence hepatic surge (mg/kg/min)
	NHGUDisposal    float64 // Net hepatic glucose uptake (mg/kg/min)
	RenalExcretion  float64 // Renal glucose clearance (mg/kg/min)
	DawnMult         float64 // Circadian dawn EGP_glyc multiplier (1.0 = neutral)
	FOTFMult         float64 // Feet-on-the-Floor EGP_glyc multiplier (1.0 = neutral)
	CaffeineEGPMult  float64 // Caffeine catecholamine EGP_glyc multiplier (1.0 = neutral)
	AlcoholEGPFactor float64 // Ethanol hepatic EGP suppression multiplier in [0.50, 1.0]
}

// EndocrineOutput carries counter-regulatory signals to liver and disposal.
type EndocrineOutput struct {
	SRGlucagon       float64 // Glucagon-driven EGP boost (mg/kg/min)
	EpiEffect        float64 // Epinephrine effect level (0–1, drives peripheral IR and EGP)
	SympTone         float64 // Normalized sympathetic tone sigma(t) (0–1.5)
	SympEGPBoost     float64 // Sympathetic drive EGP multiplier (1.0 = baseline, <1.0 = withdrawal)
	CortisolEGPBoost float64 // Cortisol DKA stress response EGP multiplier (1.0 = no boost)
}
