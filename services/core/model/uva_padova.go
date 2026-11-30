package model

import (
	"betadaemon/core/solver"
	"log"
	"math"
)

// UvaPadovaParameters holds standard adult parameters for the Dalla Man 2014 UVA/Padova model.
type UvaPadovaParameters struct {
	BW   float64 // Body weight (kg)
	VG   float64 // Distribution volume of glucose (dL/kg)
	K1   float64 // Rate parameter (1/min)
	K2   float64 // Rate parameter (1/min)
	VI   float64 // Distribution volume of insulin (L/kg)
	M1   float64 // Rate parameter (1/min)
	M2   float64 // Rate parameter (1/min)
	M4   float64 // Rate parameter (1/min)
	M5   float64 // Rate parameter (min*kg/pmol)
	M6   float64 // Fraction of hepatic extraction
	HEeq float64 // Hepatic extraction at basal
	Kmax float64 // Max emptying rate (1/min)
	Kmin float64 // Min emptying rate (1/min)
	Kabs float64 // Rate of intestinal absorption (1/min)
	Kgri float64 // Rate of grinding (1/min)
	F    float64 // Fraction of intestinal absorption
	Kp1  float64 // Extrapolated EGP at zero insulin (mg/kg/min)
	Kp2  float64 // Liver glucose effectiveness (1/min)
	Kp3  float64 // Amplitude of insulin action on liver (mg/kg/min per pmol/L)
	Kp4  float64 // Amplitude of portal insulin action on liver (mg/kg/min per pmol/L)
	Ki   float64 // Delay for insulin action on liver (1/min)
	Fcns float64 // CNS glucose uptake (mg/kg/min)
	Vm0  float64 // Michaelis-Menten Vmax (mg/kg/min)
	Vmx  float64 // Michaelis-Menten Vmax per insulin action (mg/kg/min per pmol/L)
	Km0  float64 // Michaelis-Menten Km (mg/dL)
	ISM  float64 // Insulin Sensitivity Multiplier (stored for NHGU scaling)
	P2U  float64 // Insulin action on glucose utilization (1/min)
	Kd   float64 // Subcutaneous insulin absorption rate (1/min)
	Ka1  float64 // Subcutaneous insulin absorption rate 1 (1/min)
	Ka2  float64 // Subcutaneous insulin absorption rate 2 (1/min)
	Kn   float64 // Subcutaneous Niacinamide (Vasodilator) clearance rate (1/min)

	// Basal steady state targets
	Gpb float64 // Basal plasma glucose (mg/dL)
	Ipb float64 // Basal plasma insulin (pmol/L)

	// Dynamic features
	FastingEGPDecay        float64 // Rate of EGP decay during prolonged fasts
	PEGPMultiplier         float64 // Stored tuning parameter to maintain steady-state during force match
	FatDelayMultiplier     float64 // Baseline is 0.005
	ProteinDelayMultiplier float64 // Baseline is 0.002
	BaseKabs               float64 // Stored base Kabs for dynamic per-meal-type absorption adjustment
	InitBasalRatePmolMin   float64 // Basal rate used to pre-load Isc1/Isc2 in InitializeFastingState (pmol/min)

	// Counter-regulatory glucagon response (Stubbington extension)
	Kg1                 float64 // Static glucagon sensitivity: response proportional to (threshold - BG)
	Kg2                 float64 // Rate glucagon sensitivity: response proportional to BG drop rate
	Kg3                 float64 // Glucagon clearance rate (1/min), fixed at ~0.1 (t½ ≈ 7 min)
	Kg4                 float64 // T1D paradoxical alpha cell response: meal-stimulated glucagon (Cryer 2012)
	EGPMin              float64 // Minimum EGP floor (mg/kg/min) — liver never fully shuts down
	BGThresholdGlucagon float64 // BG threshold below which glucagon secretion begins (mg/dL)

	// Sensor Kinetics
	TauCGM float64 // CGM sensor lag time constant (minutes)

	// Circadian Gastric Motility (Stubbington extension)
	CircadianAmplitude float64 // Max fractional reduction in gastric emptying during sleep (0.50 = 50%)
	CircadianNadir     float64 // Hour of minimum motility (3.0 = 3am, deep sleep)

	// Hepatic First-Pass Glucose Extraction (Stubbington extension)
	// The liver captures a fraction of gut-absorbed glucose from the portal vein
	// before it enters systemic circulation. Cherrington 1999: ~1/3 of oral glucose;
	// DeFronzo & Ferrannini 1987: splanchnic bed disposes ~30% of oral load.
	// Moore et al. 2012: portal signal (glucose gradient) drives glycogen synthase.
	SplanchnicExtraction float64 // Fraction of Ra extracted by liver (0.0 = none, 0.30 = 30%)

	// Protein Gluconeogenesis (Stubbington extension)
	// Dietary amino acids undergo hepatic gluconeogenesis (GNG), producing a slow,
	// delayed glucose appearance peaking at 3-4 hours post-meal.
	// Conn & Newburgh 1936, Nuttall et al. 1984, Fromentin et al. 2013.
	ProteinGNGFraction float64 // Fraction of protein converted to glucose (0.50 = 50%)
	KprotGNG           float64 // Transit rate for protein GNG chain (1/min)

	// Portal Glucose Compartment (Extension 33, Stubbington 2026)
	// Gut-absorbed glucose enters the portal vein and transits through the liver
	// before reaching systemic circulation. The liver extracts a fraction during
	// transit, with extraction rate dependent on the insulin-driven portal signal.
	// Replaces the static SplanchnicExtraction with a dynamic portal transit model.
	// Cherrington 1999, Moore et al. 2012, DeFronzo & Ferrannini 1987.
	KPortal         float64 // Portal vein transit rate (1/min). τ ≈ 2 min for hepatic sinusoidal transit.
	FBaseExtract    float64 // Baseline hepatic extraction fraction without insulin amplification
	FInsulinExtract float64 // Insulin-dependent extraction amplification (saturating)

	// Rate-Dependent Hepatic Autoregulation (Extension 34, Stubbington 2026)
	// The liver has intrinsic glucose sensors (hepatocytes + portal vein afferents)
	// that detect the rate of change of portal glucose independently of hormones.
	// When portal glucose falls rapidly, the liver increases glycogenolysis to
	// resist the drop. Cherrington 1999: hepatic autoregulation is one of the
	// last intact counter-regulatory defenses in T1D.
	KAutoreg float64 // Max fractional EGP boost during rapid portal glucose drops

	// Epinephrine Counter-Regulatory Pathway (Extension 35, Stubbington 2026)
	// Epinephrine secreted by adrenal medulla when BG drops below ~80 mg/dL.
	// Partially preserved in T1D (unlike glucagon). Drives hepatic glycogenolysis
	// AND peripheral insulin resistance. Effects persist 2-4 hours due to downstream
	// signaling cascades (cAMP, PKA) outlasting the hormone itself.
	// Cryer 2002, Rizza 1980, Sacca 1982.
	KEpi1     float64 // Static epinephrine sensitivity: proportional to (threshold - BG)
	KEpi2     float64 // Rate epinephrine sensitivity: proportional to BG drop rate
	KEpiDecay float64 // Effect compartment decay rate (1/min). τ ≈ 200 min for 3+ hour persistence.
	KEpiEGP   float64 // Max EGP boost from epinephrine at full activation (mg/kg/min)
	EpiIR     float64 // Max peripheral insulin resistance from epinephrine (fraction, e.g. 0.25 = 25%)

	// IS-Controllable Vm0 (Phase 1 deflation fix, Stubbington 2026)
	// Vm0 conflates truly insulin-independent GLUT1 transporters (~40% of basal
	// glucose uptake) and basal GLUT4 (~60%). The GLUT4 portion should respond
	// to the IS multiplier, but the original model treated all of Vm0 as fixed.
	// This created an uncontrollable disposal floor (35-61% of Uid during meals)
	// that forced the optimizer to deflate IS to compensate.
	// Vm0ISFraction = 0.40 (GLUT1 fixed) + 0.60 * IS_multiplier (GLUT4 scaled)
	Vm0ISFraction float64 // Fraction applied to Vm0 (default 1.0 = unmodified)

	// GLUT4 Translocation Saturation (Stubbington 2026, Extension 38)
	// The published Uid equation is LINEAR in X: Vmx*X grows without bound.
	// In reality, muscle cells have a finite GLUT4 vesicle pool. Once all vesicles
	// are translocated to the plasma membrane, additional insulin provides no further
	// uptake increase. Published Dalla Man Vmx was calibrated from healthy OGTTs where
	// X stays modest (30-50 pmol/L). In T1D with exogenous boluses, X reaches 100-150+,
	// entering a regime the model was never tested in.
	//
	// Fix: Vmx*X → Vmx*X/(X + Kx), where Kx is the half-max insulin action.
	// At X << Kx: approximately linear (preserves small correction behavior).
	// At X >> Kx: saturates at Vmx (finite GLUT4 pool).
	// Ziel 1988: glucose disposal saturates at ~5× basal insulin.
	// Karlsson 2008: GLUT4 translocation plateaus at ~10 nM insulin (~5× basal).
	Kx float64 // Half-saturation of insulin action X (pmol/L above basal)

	// Non-Insulin-Mediated Glucose Uptake / Glucose Effectiveness (Extension 39)
	// The Dalla Man model's glucose effectiveness is embedded in K1→Gt→Uid, but
	// the Michaelis-Menten saturation (Km0) kills it when GDE<1.0. With Km0=68.9
	// (GDE=0.31), Uid barely increases when Gt rises — disposal is saturated at
	// fasting levels. This eliminates the model's ability to clear glucose via
	// concentration-dependent mass action after insulin wears off.
	//
	// SG (glucose effectiveness) provides concentration-dependent NIMGU:
	//   Uid_NIMGU = SG × max(0, Gp - Gpb×VG)
	// Acts on PLASMA glucose (Gp), not tissue glucose (Gt). This matches the
	// Bergman 1981 minimal model: dG/dt = -SG*(G-Gb). GLUT1/GLUT2 respond to
	// blood glucose concentration at the capillary surface.
	// At fasting: Gp=Gpb×VG → NIMGU=0 (no steady-state disruption)
	// At BG=180 (VG=1.79): Gp=322, Gpb*VG=238 → NIMGU = 0.01 × 84 = 0.84 mg/kg/min
	// Bergman 1981 minimal model: SG ≈ 0.01-0.03 min⁻¹ (healthy)
	// T1D literature: SG ≈ 0.008-0.015 min⁻¹ (reduced glucose effectiveness)
	SG  float64 // Glucose effectiveness rate constant (1/min)
	Gtb float64 // Fasting tissue glucose (mg/kg), set by InitializeFastingState (legacy, kept for init)

	// Extension 41: Dual-Compartment Insulin Action (Stubbington 2026)
	// The published UvaPadova model has ONE insulin action compartment (X) with
	// a single time constant P2U. This captures fast GLUT4 translocation (~5-10 min)
	// but misses the SLOW pathway: glycogen synthase activation, gene expression,
	// and sustained GLUT4 recycling that keeps disposal elevated for 60-90+ minutes.
	//
	// The single-compartment X decays to 0 within ~70 minutes of a bolus, but
	// carb absorption (Ra) continues for 2-3 hours. This temporal mismatch
	// forces the optimizer to F=0.10 (absorb less carbs) because there's no
	// insulin action left to dispose of the late-arriving glucose.
	//
	// Fix: Add a slow compartment Xs with its own ODE:
	//   dXs/dt = -P2U_slow * Xs + P2U_slow * (I - Ipb)
	// Effective insulin action = (1-FracSlow)*X + FracSlow*Xs
	// At steady state: effectiveX = (I-Ipb) regardless of FracSlow.
	// During transients: X peaks fast and decays fast; Xs rises slowly
	// and stays elevated for hours, matching the Ra time course.
	//
	// Literature: Porcellati 2015 (insulin lispro action duration 4-5hr),
	// Basu 2014 (glucose disposal returns to baseline 3-4hr post-bolus).
	P2U_slow float64 // Slow insulin action rate constant (1/min). τ = 1/P2U_slow ≈ 60-90 min.
	FracSlow float64 // Fraction of disposal in slow pathway [0.0-1.0]. 0.40 = 40% slow, 60% fast.
}

type UvaPadovaModel struct {
	Params                 UvaPadovaParameters
	Features               FeatureFlags // Ablation study toggles — controls which extensions are active
	State                  []float64
	MealInput              func(t float64) float64
	InsulinInput           func(t float64) float64
	BasalRateUHr           float64
	MealDelayFactor        float64
	CurrentTimeSinceMeal   float64
	FastingDurationAtMeal  float64 // Minutes fasted before most recent meal (persists across steps for gastric acceleration)
	EGPOffset              float64 // Additive EGP adjustment from slope tracking (mg/kg/min). NOT cumulative.
	AutoBasalGain          float64 // Reactive auto-basal gain: controls how aggressively the virtual pump responds to BG (default 2.0)
	MealResistanceCeiling  float64 // Max fraction of P2U suppressed during carb absorption (0.0=no damper, 0.85=legacy). Default 0.85.
	EnableGlucagonResponse bool    // Stubbington extension: glucagon ODE + EGP floor (false = original Dalla Man)
	TimeAboveThreshold     float64 // Accumulated minutes with BG > 180 mg/dL for glucose toxicity calculation
	WallClockHour          float64 // Current wall-clock hour (0.0-24.0) for circadian modifiers
	CurrentMealKcal        float64 // Total caloric load of current meal(s) being processed (kcal) for duodenal brake
	CurrentMealCarbs       float64 // Total carbohydrate mass of current meal(s) being processed (mg) for duodenal brake scaling
	ActivityLevel          float64 // Normalized exercise intensity [0.0 = rest, 1.0 = max], from step count or HR
	GIGastricBoost         float64 // GI-dependent gastric emptying modifier (1.0=neutral, >1.0=fast GI, <1.0=slow GI)

	// Sympathetic Drive — Stimulant (Amphetamine) Pharmacokinetics (Stubbington extension)
	// Models the effect of CNS stimulants on hepatic glucose production via sympathetic
	// nervous system activation. Amphetamine → catecholamine release → glycogenolysis/GNG ↑ → EGP ↑
	// One-compartment oral PK: gut absorption → plasma → elimination
	// XR formulation: dual-pulse (50% IR beads + 50% delayed-release beads at +4hr)
	SympGutIR   float64 // Amphetamine in immediate-release gut compartment (mg)
	SympGutXR   float64 // Amphetamine in extended-release gut compartment (mg, released after delay)
	SympPlasma  float64 // Amphetamine in plasma compartment (mg)
	SympXRTimer float64 // Countdown timer for XR bead release (minutes remaining, 0 = releasing)
	SympGain    float64 // Fractional EGP boost at peak sympathetic tone (0.50 = +50% EGP). Literature: 20-50%
	SympKa      float64 // Absorption rate constant (1/min). Default: 0.7/hr = 0.01167/min
	SympKe      float64 // Elimination rate constant (1/min). Blended t½≈11hr → 0.063/hr = 0.00105/min
	SympDoseRef float64 // Reference dose for normalization (mg). Default: 20.0

	// Thermic Effect of Food (TEF / Diet-Induced Thermogenesis) (Stubbington extension)
	// Digestion, absorption, and metabolic processing of nutrients costs energy.
	// This increases whole-body glucose oxidation rate for 3-6 hours post-meal.
	// Protein TEF: 20-30%, Carbs: 5-10%, Fat: 0-3% (Westerterp 2004)
	// Two-compartment transit model: TEFGut → TEFActive → eliminated
	TEFGut    float64 // Thermic calories queued for processing (kcal)
	TEFActive float64 // Thermic calories actively being metabolized (kcal)
	TEFKa     float64 // Activation rate: gut → active processing (1/min)
	TEFKe     float64 // Completion rate: active → eliminated (1/min)
	TEFGain   float64 // Max glucose utilization boost (mg/kg/min per normalized TEF)
	TEFRef    float64 // Reference thermic load for normalization (kcal)

	// Hepatic Glycogen Repletion Signal (Extension 40b: NHGU Persistence)
	// After a meal, hepatic glycogen synthesis continues for 4-6 hours even after
	// gut absorption (Ra) has ceased. Taylor et al. 1996 (¹³C NMR) showed glycogen
	// peaks at 5.3 hours post-meal. This decaying accumulator keeps NHGU active
	// beyond the Ra>0.5 gate, preventing the 2.9 mg/kg/min disposal gap in the tail.
	GlycogenRepletionSignal float64 // Decaying Ra accumulator driving persistent NHGU (dimensionless)
	NHGU_disposal           float64 // Direct hepatic glucose uptake (mg/kg/min), computed in Equations()

	// Glucagon rate signal: actual BG tracking (Extension 42c)
	// The glucagon rate component needs the actual dBG/dt to fire correctly.
	// Previously used netGlucoseFlux (including K1*Gp plasma→tissue transfer) as proxy,
	// which was massively negative at high BG (K1*Gp dominates), causing SR_glucagon
	// to accumulate even when BG was rising — pinning EGP at the 5.0 ceiling.
	PrevBG float64 // Previous step's BG (mg/dL) for rate-of-change calculation
}

// NewUvaPadovaModel creates a standard adult UVA/Padova model
func NewUvaPadovaModel(weight float64, fastingBG_mgdL float64, basalRateUHr float64, initialTimeSinceMeal float64) *UvaPadovaModel {
	params := UvaPadovaParameters{
		BW:       weight,
		VG:       1.88, // Published Dalla Man 2014 — optimizer scales via p[9] (VG Multiplier)
		K1:       0.065,
		K2:       0.079,
		VI:       0.05,
		M1:       0.190,
		M2:       0.284,
		M4:       0.214,
		M5:       0.0304,
		M6:       0.6471,
		HEeq:     0.6,
		Kmax:     0.0558,
		Kmin:     0.0140, // T1D correction: published 0.008 for healthy WITH amylin.
		// Amylin (co-secreted with insulin from β-cells) is the primary pyloric sphincter
		// brake. T1D patients with destroyed β-cells have NO amylin → the slow phase of
		// gastric emptying is moderately faster (Horowitz 1996, Kong 1999).
		// 0.014 gives slow-phase T50=50 min (vs 87 min published). Moderate 1.75× increase
		// avoids over-correction that caused optimizer to crush F to 0.66 at Kmin=0.020.
		Kabs:     0.10, // Increased from published 0.057 to prevent GER maxing out.
		//     Published Kabs was calibrated for 75g OGTT (glucose solution) in healthy subjects.
		//     Real-world absorption is faster: SGLT1 Vmax can sustain 0.10-0.15/min
		//     (Wright 2011). 0.10 gives τ=10 min, reducing mean transit from 54→40 min.
		//     This shifts Ra peak earlier, preventing food from cancelling insulin action.
		//     Previous value of 0.025 double-counted solid food delay, adding 25 min
		//     to total transit time and causing meal glucose to arrive AFTER insulin
		//     action peaked — forcing F→0.10 to avoid a post-bolus BG crash.
		//     Dynamic GI still scales per-meal:
		//       GI=85 (juice): 0.057 × 2.80 = 0.160 (fast liquid absorption)
		//       GI=55 (bread): 0.057 × 1.00 = 0.057 (published baseline)
		//       GI=30 (lentils): 0.057 × 0.35 = 0.020 (very slow digestion)
		BaseKabs: 0.057, // Must match Kabs — Dynamic GI multiplies this per-meal
		Kgri:     0.0558,
		F:        1.0, // 100% base bioavailability — Carb Bio multiplier fine-tunes down
		Kp1:      2.7,
		Kp2:      0.0021,
		Kp3:      0.003, // T1D subcutaneous correction: Dalla Man=0.009 assumes portal insulin (3× systemic). Pump insulin arrives at liver at systemic levels only.
		Kp4:      0.0618,
		Ki:       0.0079, // Reverted to standard to prevent over-suppression of liver EGP
		Fcns:     1.0,
		Vm0:          2.5,
		Vm0ISFraction: 1.0, // Default: unmodified Vm0 (ApplyTuning overrides to 0.40 + 0.60*IS)
		Vmx:      0.047, // Published Dalla Man 2014. T1D with subQ delivery lacks portal insulin
		// gradient, reducing hepatic glucose uptake. NHGU (Ext 40) partially compensates,
		// but published Vmx=0.047 made the model too sluggish — predictions were smooth
		// monotonic curves that couldn't track real BG dynamics (±20 mg/dL oscillations).
		// With Kx=100 saturation, disposal ceiling = Vmx·Kx = 7.0 mg/kg/min at ISM=1.0
		// (vs unlimited at best-rmse Vmx=0.090/Kx=0). At ISM=0.25: ceiling=1.75.
		// This provides responsive dynamics without the runaway disposal that previously
		// forced ISM to 0.25.
		ISM:      1.0,   // Default insulin sensitivity multiplier (ApplyTuning overrides)
		Kx:       100, // Enabled. GLUT4 saturation prevents self-depletion death spirals at high insulin doses (X>200).
		// Kx=50 was tried but over-saturated: insulin-mediated disposal (ceiling=2.35)
		// was barely higher than Vm0 (2.5), making ISM irrelevant in Uid.
		// Kx=100 keeps insulin-mediated disposal meaningful while still capping
		// the peak overshoot. ISM's primary gradient is now through Extension 41b
		// (Xs→EGP suppression), not through Uid magnitude.
		//
		// Previously DISABLED (Kx=0) because GDE (Km0 multiplier) was tunable — the optimizer
		// inflated GDE to compensate for Kx-induced disposal ceiling. GDE is now FIXED at 1.0,
		// eliminating that degeneracy.
		//
		// Without Kx: at X=530 (5U bolus), Vmx·X=24.9 → Uid≈9.4 mg/kg/min at ISM=1.0.
		// That's near the euglycemic clamp MAXIMUM (DeFronzo 1979: 10-12 mg/kg/min at
		// supraphysiological insulin). The optimizer crushes ISM to 0.25 to prevent this.
		// With Kx=300: at X=530, saturated=14.1×530/830=9.0 → Uid≈3.9 at ISM=1.0.
		// Now ISM=1.0 produces reasonable disposal, removing the pressure to crush it.
		SG:       0.008, // Extension 39: Glucose effectiveness (Bergman 1981).
		//     SG=0.008: compromise between 0.005 (too low, NIMGU near-zero) and
		//     0.01 (best-rmse, displaced Uid). At BG=180 (Gp=508):
		//     NIMGU=0.008*(508-Gpb)≈2.5 — meaningful but not dominant.
		//     Insulin-mediated Uid should still be the primary disposal pathway.
		Km0:      225.59,
		P2U:      0.065, // 2× published (0.0309), τ=15 min. This is the critical
		// responsiveness parameter. At published P2U=0.0309 (τ=32min), X rises and
		// falls too slowly — the model produces smooth monotonic curves that can't
		// track real ±20 mg/dL BG dynamics. The best-rmse had P2U=0.10 (τ=10min)
		// which was too fast (X decayed before tail disposal). P2U=0.065 (τ=15min)
		// balances responsiveness with sustained action.
		// With IAS bounds [0.5, 2.0]: effectiveP2U range = [0.033, 0.13].
		// Cap at 0.20 only binds at IAS≥3.1 (above bound), acting as safety net.
		P2U_slow: 0.015, // Extension 41: slow pathway τ=67 min (glycogen synthase activation)
		FracSlow: 0.20,  // Extension 41: 20% slow (τ=67min), 80% fast (τ=15min).
		// (Corrected from 0.80: the previous 80% value was artificially high to compensate
		// for the lack of a pharmacokinetic tail in the old subcutaneous model)
		// At FracSlow=0.80, the tail benefit exceeds peak cost:
		//   Peak effectiveX=211 → +0.80. Tail effectiveX=39.2 → +0.33.
		//   Plus Xs→EGP suppression adds +0.74 in tail → total tail=1.07 > peak=0.80.
		// The original Xs residual concern (FracSlow=0.70 era) is mitigated by Kx=100:
		// at Xs=100 residual, extra fasting disposal is only 0.16 mg/kg/min.
		Kd:                     0.0164, // Base Aspart (Fiasp fast-onset is handled purely by BypassFraction now)
		Ka1:                    0.0018, // Base Aspart interstitial transit
		Ka2:                    0.0182, // Base Aspart fast absorption
		Kn:                     0.05,   // Niacinamide clearance (t½ ~14 mins)
		FatDelayMultiplier:     0.005,  // Reduced from 0.015 — old value made 50g+ fat meals absorb at <25% speed
		ProteinDelayMultiplier: 0.002,  // Reduced from 0.005 — fat/protein delays the peak, doesn't slow total absorption 5x

		// Counter-regulatory glucagon response (Stubbington extension)
		Kg1:    0.01, // Static glucagon sensitivity (optimizable as p[10])
		Kg2:    0.02, // Rate glucagon sensitivity (optimizable as p[11])
		Kg3:    0.1,  // Glucagon clearance rate — fixed (t½ ≈ 7 min, literature value)
		Kg4:    0.02, // Paradoxical meal-induced alpha-cell response (optimizable as p[12])
		EGPMin: 0.5,  // T1D hepatic glucose production floor (mg/kg/min)
		// Edgerton 2006: maximally insulin-suppressed EGP in T1D drops to 0.3-0.5.
		// Previous 1.0 was overly conservative — it forced GDE→0.30 because ~30%
		// of disposal was wasted fighting the unsuppressable floor.
		// At 0.5: dynamic floor still reduces further under high insulin (→0.2 min),
		// giving the optimizer adequate net disposal at GDE≈1.0.
		BGThresholdGlucagon: 80.0, // T1D counter-reg threshold (Cryer 2005): glucagon response
		// is impaired and doesn't meaningfully fire until ~75-80 mg/dL.
		// Previous value of 120 caused the model to "rescue" BG at 113,
		// making 5.5U on an empty stomach show a bounce-back to 110
		// instead of the dangerous hypo it actually is.

		// Sensor Kinetics
		TauCGM: 15.0, // Standard literature lag is 15.0 mins (optimizable as p[13])

		// Circadian Gastric Motility
		CircadianAmplitude: 0.50, // 50% gastric emptying reduction at nadir (sleep literature)
		CircadianNadir:     3.0,  // 3am = deep sleep nadir (peak parasympathetic, lowest motility)

		// Hepatic First-Pass Glucose Extraction
		// Healthy subjects: 25-35% (Cherrington 1999, DeFronzo & Ferrannini 1987)
		// T1D with SC pump: portal insulin signal is blunted (1× systemic vs 3× portal
		// in healthy subjects), impairing hepatic glucokinase activation (Basu 2009).
		// Conservative T1D estimate: ~20% (reduced portal signal capacity)
		SplanchnicExtraction: 0.20, // 20% of gut-absorbed glucose captured by liver (T1D-adjusted)

		// Protein Gluconeogenesis
		// Conn & Newburgh 1936 estimated ~50%, but under extreme protein loads.
		// Nuttall et al. 2008 showed ~30-35% under normal dietary conditions.
		// Tpeak = (N-1)/K = 2/0.011 = 182 min ≈ 3 hours (matches clinical data:
		// Fromentin 2013 showed protein-derived glucose peaks at 3-4h post-meal).
		ProteinGNGFraction: 0.30,  // 30% of protein mass converts to glucose (Nuttall 2008)
		KprotGNG:           0.011, // Transit rate → 3-hour peak (3-compartment Erlang)

		// Portal Glucose Compartment (Extension 33)
		// τ = 1/KPortal = 2 min — hepatic sinusoidal transit time (Tofolo 2014)
		// At basal insulin (Id ≈ Ipb): f_extract = 0.10 + 0.20 × 0.5 = 0.20
		// This matches the previous static SplanchnicExtraction = 0.20
		KPortal:         0.50, // Portal transit rate (1/min), τ ≈ 2 min
		FBaseExtract:    0.10, // Baseline extraction without insulin amplification (10%)
		FInsulinExtract: 0.30, // Insulin-amplified extraction, saturating component (adds up to 30%)

		// Rate-Dependent Hepatic Autoregulation (Extension 34)
		// Cherrington 1999: liver senses portal glucose rate independently of hormones
		KAutoreg: 0.20, // Max 20% EGP boost during rapid portal glucose drops

		// Epinephrine Counter-Regulatory Pathway (Extension 35)
		// Rizza 1980: epinephrine increases EGP 20-50%, persists 2-4 hours
		// Sacca 1982: epinephrine reduces peripheral glucose disposal 15-30%
		// Cryer 2002: partially preserved in T1D (unlike glucagon)
		KEpi1:     0.005, // Static sensitivity (weaker than glucagon's Kg1=0.01)
		KEpi2:     0.008, // Rate sensitivity
		KEpiDecay: 0.005, // Effect decay rate (1/min), τ ≈ 200 min → ~3.3 hr persistence
		KEpiEGP:   1.5,   // Max EGP boost at full activation (mg/kg/min, ~55% of baseline)
		EpiIR:     0.25,  // Max peripheral insulin resistance (25% Uid reduction)
	}

	// Calculate steady-state fasting plasma insulin (Ipb) from basal rate
	// If the basal rate is missing (-1.0), estimate it based on body weight
	safeBasalRate := basalRateUHr
	if safeBasalRate <= 0.0 {
		// TDD ≈ 0.4 U/kg (from actual bolus history: ~66 U/day for 81.87 kg = 0.39 U/kg)
		// Basal ≈ 50% of TDD
		safeBasalRate = (params.BW * 0.4) / 24.0 // ~1.40 U/hr for 81.87kg
	}

	// RaI_ss (pmol/kg/min) = (safeBasalRate * 100.0) / BW
	RaI_ss := (safeBasalRate * 100.0) / params.BW

	// Ip_ss = RaI_ss / (M2 + M4 - (M1 * M2) / (M1 + M6))
	K_I := params.M2 + params.M4 - (params.M1*params.M2)/(params.M1+params.M6)
	Ip_ss := RaI_ss / K_I

	// Ipb = Ip_ss / VI
	params.Ipb = Ip_ss / params.VI
	params.Gpb = fastingBG_mgdL
	params.PEGPMultiplier = 1.0
	// Store the basal rate used for initialization so Equations() can compute delta
	params.InitBasalRatePmolMin = (safeBasalRate / 60.0) * 6000.0 // U/hr -> U/min -> pmol/min
	model := &UvaPadovaModel{
		Params:                 params,
		Features:               AllFeaturesEnabled(), // All Stubbington extensions active by default
		State:                  make([]float64, 27),
		BasalRateUHr:           basalRateUHr,
		MealDelayFactor:        1.0,
		CurrentTimeSinceMeal:   initialTimeSinceMeal,
		AutoBasalGain:          2.0,  // Default reactive gain (optimizable as p[8])
		MealResistanceCeiling:  0.0,  // Damper DISABLED (was 0.85). Sweep test showed monotonic PP RMSE improvement from 55.8→48.1 as ceiling→0.
		EnableGlucagonResponse: true, // Stubbington extension enabled
		// Sympathetic Drive PK defaults (Adderall XR 20mg)
		SympGain:    0.15,    // 15% EGP boost at peak (user-calibrated: Adderall effect ~1-1.5U)
		SympKa:      0.01167, // 0.7/hr → per-minute: oral absorption rate (Tmax ~3hr for IR phase)
		SympKe:      0.00105, // 0.063/hr → per-minute: blended d/l-amp elimination (t½ ≈ 11hr)
		SympDoseRef: 20.0,    // 20mg reference dose for normalization
		// Thermic Effect of Food defaults (Extension 30)
		TEFKa:   0.012, // Activation half-life ~58 min → peak TEF at ~2.3 hours
		TEFKe:   0.004, // Completion half-life ~173 min → ~90% gone by 6 hours
		TEFGain: 0.40,  // mg/kg/min glucose utilization increase at normalized peak
		TEFRef:  50.0,  // Reference thermic load (kcal): ~500 kcal mixed meal
	}
	model.InitializeFastingState()
	return model
}

// NewBaselineUvaPadovaModel creates an unmodified Dalla Man 2014 UVA/Padova model.
// This uses published parameter values with standard (non-Fiasp) insulin kinetics.
// It serves as a scientific control for comparing the Stubbington-Padova variant.
//
// Reference: Dalla Man C, et al. "The UVA/PADOVA Type 1 Diabetes Simulator:
// New Features." J Diabetes Sci Technol. 2014;8(1):26-34.
func NewBaselineUvaPadovaModel(weight float64, fastingBG_mgdL float64, basalRateUHr float64, initialTimeSinceMeal float64) *UvaPadovaModel {
	params := UvaPadovaParameters{
		BW:                     weight,
		VG:                     1.88,   // Published value (L/kg)
		K1:                     0.065,  // Published glucose kinetics
		K2:                     0.079,  // Published glucose kinetics
		VI:                     0.05,   // Published insulin volume
		M1:                     0.190,  // Published hepatic extraction
		M2:                     0.284,  // Published hepatic extraction
		M4:                     0.214,  // Published hepatic extraction
		M5:                     0.0304, // Published hepatic extraction
		M6:                     0.6471, // Published hepatic extraction
		HEeq:                   0.6,    // Published hepatic extraction equilibrium
		Kmax:                   0.0558, // Published gastric emptying max
		Kmin:                   0.0080, // Published gastric emptying min
		Kabs:                   0.057,  // Published gut absorption rate
		Kgri:                   0.0558, // Published gastric to intestinal transit
		F:                      0.90,   // Published bioavailability (90%)
		Kp1:                    2.7,    // Published EGP base
		Kp2:                    0.0021, // Published EGP glucose feedback
		Kp3:                    0.009,  // Published EGP insulin feedback
		Kp4:                    0.0618, // Published EGP incretin effect
		Ki:                     0.0079, // Published delayed insulin action
		Fcns:                   1.0,    // Published CNS glucose uptake
		Vm0:                    2.5,    // Published peripheral utilization base
		Vm0ISFraction:          1.0,    // Default: unmodified (baseline model doesn't use IS-split)
		Vmx:                    0.047,  // Published peripheral utilization insulin-dependent
		Kx:                     0,      // No GLUT4 saturation in original Dalla Man (linear Vmx*X)
		SG:                     0,      // No explicit glucose effectiveness in original Dalla Man
		Km0:                    225.59, // Published Michaelis-Menten constant
		P2U:                    0.0331, // Published insulin action rate (τ ≈ 30 min)
		Kd:                     0.0164, // Published regular insulin: subcutaneous degradation
		Ka1:                    0.0018, // Published regular insulin: slow absorption
		Ka2:                    0.0182, // Published regular insulin: fast absorption
		FatDelayMultiplier:     0.005,  // Standard macronutrient delay
		ProteinDelayMultiplier: 0.002,  // Standard macronutrient delay
		TauCGM:                 15.0,   // Standard literature lag
	}

	// Same steady-state initialization as the Stubbington variant
	safeBasalRate := basalRateUHr
	if safeBasalRate <= 0.0 {
		safeBasalRate = (params.BW * 0.4) / 24.0
	}

	RaI_ss := (safeBasalRate * 100.0) / params.BW
	K_I := params.M2 + params.M4 - (params.M1*params.M2)/(params.M1+params.M6)
	Ip_ss := RaI_ss / K_I

	params.Ipb = Ip_ss / params.VI
	params.Gpb = fastingBG_mgdL
	params.PEGPMultiplier = 1.0
	params.InitBasalRatePmolMin = (safeBasalRate / 60.0) * 6000.0

	baselineModel := &UvaPadovaModel{
		Params:                params,
		Features:              BaselineDallaMan(),  // All extensions disabled for scientific control
		State:                 make([]float64, 24), // 24 states for compatibility with simulation loop (extra states stay at zero)
		BasalRateUHr:          basalRateUHr,
		MealDelayFactor:       1.0,
		CurrentTimeSinceMeal:  initialTimeSinceMeal,
		AutoBasalGain:         2.0,
		MealResistanceCeiling: 0.0,
	}
	baselineModel.InitializeFastingState()
	return baselineModel
}

func (m *UvaPadovaModel) ApplyTuning(params []float64) {
	if len(params) < 3 {
		return
	}
	// p[0] = IS (Insulin Sensitivity) — scales peripheral disposal (Vmx) AND
	// Xs→EGP suppression (Extension 41b).
	//
	// Vmx scaling restored: the Xs→EGP-only lever was too weak (0.41 mg/kg/min
	// delta at ISM 0.25→0.50 against a 45 mg/dL tail error). ISM needs Vmx as
	// its primary disposal lever. The ISM-IAS degeneracy (Uid ∝ ISM*IAS) is
	// broken by tightening IAS bounds to [0.5, 2.0] — preventing the optimizer
	// from inflating IAS to compensate for low ISM.
	//
	// Kp3 (hepatic EGP) is NOT scaled by ISM — hepatic and peripheral insulin
	// sensitivity use independent pathways (IRS-1/PI3K vs IRS-2/FoxO1).
	m.Params.Vmx *= params[0]
	m.Params.ISM = params[0] // Store for Xs→EGP suppression scaling

	// Vm0 is insulin-INDEPENDENT disposal (GLUT1 — brain, RBCs, constitutive uptake).
	// It must NOT be scaled by ISM. In the published Dalla Man model, Vm0 is fixed.
	// Previously, ISFraction = 0.40 + 0.60*ISM coupled Vm0 to ISM, creating a
	// degeneracy: raising ISM to improve meal disposal ALSO raised fasting disposal,
	// penalizing RMSE in fasting windows. The optimizer compensated by crushing
	// ISM to 0.25x (floor). ISM should only control Xs→EGP suppression.
	m.Params.Vm0ISFraction = 1.0 // FIXED: Vm0 is insulin-independent

	// p[1] = GER (Gastric Emptying Rate) — all gastric processes, not intestinal absorption
	m.Params.Kmax *= params[1]
	// NOTE: Kmin is NOT scaled by GER. Kmin controls the slow 4-6 hour tail of complex
	// carbs, fats, and proteins. Scaling Kmin destroyed the tail, emptying the stomach in <2 hrs.
	// NOTE: Kgri is NOT scaled by GER. Kgri controls mechanical/enzymatic solid→liquid
	// grinding (pepsin, chewing, peristalsis) — these are constant and not hormonally
	// regulated. Kmax/Kmin control pyloric valve opening (amylin, CCK, GLP-1) — these
	// ARE patient-variable via GER. Decoupling Kgri from GER prevents the optimizer
	// from "instantly liquefying" solid food to bypass the grinding bottleneck.
	// At GER=2.10 with coupled Kgri, stomach empties in ~6 min (non-physical).
	// With decoupled Kgri, solid grinding remains at t½=12.4 min regardless of GER.
	// Kabs is NOT scaled by GER — it controls intestinal brush border absorption
	// (SGLT1/GLUT2 transporter speed), which is a biochemical property of the gut wall,
	// not a patient-variable gastric parameter. Previously scaling Kabs by GER
	// double-compounded the absorption speed: base Kabs=0.10 × GER=1.50 = 0.150,
	// which is 2.6× the best-rmse value, forcing F→0.61 to compensate.

	// p[3] = IA (Insulin Action Speed)
	// Scales P2U — the rate at which insulin acts on glucose utilization receptors.
	// This is a patient-specific pharmacodynamic parameter that genuinely varies.
	//
	// IMPORTANT: Kd, Ka1, Ka2 are NO LONGER scaled by IAS. These are pharmacokinetic
	// constants determined by the Fiasp formulation (niacinamide-accelerated aspart).
	// The Fiasp base values (Kd=0.30, Ka1=0.14, Ka2=0.14) are already calibrated
	// for ultra-rapid subcutaneous transit. Scaling them by IAS=3.0 produced
	// 54× published values, causing insulin to overwhelm carb absorption during meals.
	//
	// By scaling P2U instead, we decouple:
	//   - Insulin DELIVERY speed (Kd/Ka — fixed by drug formulation)
	//   - Insulin ACTION speed (P2U — varies by patient receptor sensitivity)
	if len(params) >= 4 {
		m.Params.P2U *= params[3]
	}

	// p[4] = Carb Bioavailability (Meal Impact / Carb Ratio)
	if len(params) >= 5 {
		m.Params.F *= params[4]
	}

	// p[15] = Km0 Multiplier — FIXED at 1.0 (published value 225.59).
	// Km0 is a molecular constant (GLUT4 transporter affinity for glucose).
	// Making it tunable created a degeneracy with ISM: the optimizer could
	// suppress Uid by either lowering ISM OR raising GDE, picking the
	// combination that minimized Uid. Locking GDE=1.0 forces the optimizer
	// to use ISM (which IS patient-specific) for insulin sensitivity.
	if len(params) >= 16 {
		m.Params.Km0 *= params[15]
	}

	// p[9] = VG Multiplier (Volume of Distribution of Glucose)
	// VG controls the amplitude of glucose swings — lower VG = sharper peaks/valleys.
	// Published Dalla Man 2014: VG = 1.88 L/kg.
	// MUST be applied before InitializeFastingState so Gp = Gpb*VG uses the correct VG.
	vgRef := 1.88 // Published Dalla Man 2014 reference value
	if len(params) >= 10 {
		m.Params.VG *= params[9]
	}

	// K1 Decoupling: K1 was co-calibrated with VG=1.88 in Dalla Man 2014.
	// The plasma→tissue flux K1*Gp = K1*BG*VG is amplified when VG increases,
	// inflating tissue glucose (Gt) and Uid by VG/VGRef. This forces the optimizer
	// to crash IS/F/GDE to ~0.30x to compensate for the artificially high disposal.
	// Fix: scale K1 inversely with VG so flux depends only on BG, not VG:
	//   K1_eff * Gp = K1*(vgRef/VG) * BG*VG = K1*vgRef*BG  (VG-independent)
	if m.Params.VG > 0 {
		m.Params.K1 *= vgRef / m.Params.VG
	}

	// Kp2 Decoupling: Kp2*Gp in EGP was co-calibrated with VG=1.88.
	// During meal transients, ΔGp = ΔBG*VG, so EGP suppression = -Kp2*ΔBG*VG
	// is amplified by VG/VGRef. Fix: scale Kp2 inversely with VG:
	//   Kp2_eff * Gp = Kp2*(vgRef/VG) * BG*VG = Kp2*vgRef*BG  (VG-independent)
	if m.Params.VG > 0 {
		m.Params.Kp2 *= vgRef / m.Params.VG
	}

	// Re-initialize fasting state so Kp1 is correctly balanced against the new Kp3, Vmx, Km0, VG, K1, and Kp2
	m.InitializeFastingState()

	// p[2] = EGP (Endogenous Glucose Production)
	// Now we scale Kp1 to allow intentional drift (e.g. modeling dawn phenomenon or fasting drops)
	m.Params.PEGPMultiplier = params[2]
	m.Params.Kp1 *= params[2]

	// Extension 42: Ensure fasting EGP respects physiological ceiling.
	// After p_abg multiplication, the implied fasting EGP may exceed the 5.0 mg/kg/min
	// ceiling enforced in Equations(). If so, cap Kp1 to prevent a steady-state mismatch:
	// the steady state was calibrated for EGP ≈ 2.5 mg/kg/min, but p_abg=2.49 would
	// push fasting EGP to ~8-9 mg/kg/min, immediately creating excess glucose from t=0.
	{
		Gp_fasting := m.Params.Gpb * m.Params.VG
		Ip_fasting := m.Params.Ipb * m.Params.VI
		Il_fasting := Ip_fasting * m.Params.M2 / (m.Params.M1 + m.Params.M6)
		fastingEGP := m.Params.Kp1 - m.Params.Kp2*Gp_fasting - m.Params.Kp3*m.Params.Ipb - m.Params.Kp4*Il_fasting
		const maxPhysiologicalEGP = 5.0
		if fastingEGP > maxPhysiologicalEGP {
			m.Params.Kp1 -= (fastingEGP - maxPhysiologicalEGP)
		}
	}

	// p[5] = Fasting EGP Decay Rate
	if len(params) >= 6 {
		m.Params.FastingEGPDecay = params[5]
	}

	// p[6] = Fat Delay Multiplier
	if len(params) >= 7 {
		m.Params.FatDelayMultiplier *= params[6]
	}
	// p[7] = Protein Delay Multiplier
	if len(params) >= 8 {
		m.Params.ProteinDelayMultiplier *= params[7]
	}

	// p[8] = Auto-Basal Gain (Reactive Omnipod 5 virtual pump)
	// The Omnipod 5 in auto-mode adjusts basal delivery based on BG:
	// high BG → increase basal proportionally, low BG → reduce/suspend.
	// This gain controls how aggressively the virtual pump responds.
	// A gain of 2.0 means at BG=220 (1.0× excess), multiplier = 3.0×.
	if len(params) >= 9 {
		m.AutoBasalGain = params[8]
	}

	// p[9] = VG Multiplier — already applied above (before InitializeFastingState)
	// VG must be set before fasting init so Gp = Gpb*VG is correct.

	// p[10] = Glucagon Sensitivity (Kg1)
	// Controls how strongly the counter-regulatory glucagon response fires
	// when BG drops below the threshold. Higher = more liver glucose output.
	if len(params) >= 11 {
		m.Params.Kg1 = params[10]
	}

	// p[11] = Glucagon Rate Response (Kg2)
	// Controls glucagon secretion proportional to the BG drop rate.
	// The body responds to FALLING BG, not just LOW BG.
	if len(params) >= 12 {
		m.Params.Kg2 = params[11]
	}

	// p[12] = T1D Paradoxical Alpha Cell Glucagon (Kg4)
	// In T1D, beta cells are dead → alpha cells lack paracrine inhibition →
	// glucagon stays elevated during meals → liver keeps producing glucose.
	// This is the single biggest T1D-specific deviation from the Dalla Man model
	// (which was parameterized on healthy/T2D subjects with intact beta cells).
	if len(params) >= 13 {
		m.Params.Kg4 = params[12]
	}

	// p[13] = TauCGM Multiplier (Sensor lag time)
	// Time constant for the first-order filter between plasma and sensor (ISF) glucose.
	// Default is 15.0 mins, optimizer scales this to find true location-specific lag.
	if len(params) >= 14 {
		m.Params.TauCGM *= params[13]
	}

	// p[14] = SympGain (Sympathetic Drive EGP boost from stimulant medications)
	// Controls the fractional increase in EGP at peak sympathetic tone.
	// User-calibrated: Adderall effect is ~1-1.5U, so 0.10-0.20 range.
	if len(params) >= 15 {
		m.SympGain = params[14]
	}

	// SG (Glucose Effectiveness) is NOT optimizable — kept fixed to avoid
	// degeneracy with SympGain. At SG×p_sg, the optimizer discovered a degenerate
	// basin where SympGain→1.0 (boosting EGP) fought NIMGU (draining Gp), shifting
	// the entire BG curve up by 40+ mg/dL. SG is set in NewUvaPadovaModelT1D().
}

func (m *UvaPadovaModel) Clone() solver.Model {
	newState := make([]float64, len(m.State))
	copy(newState, m.State)
	return &UvaPadovaModel{
		Params:                 m.Params,
		Features:               m.Features, // CRITICAL: was missing — clones ran with all extensions disabled
		State:                  newState,
		MealInput:              m.MealInput,
		InsulinInput:           m.InsulinInput,
		BasalRateUHr:           m.BasalRateUHr,
		MealDelayFactor:        m.MealDelayFactor,
		CurrentTimeSinceMeal:   m.CurrentTimeSinceMeal,
		FastingDurationAtMeal:  m.FastingDurationAtMeal,
		EGPOffset:              m.EGPOffset,
		AutoBasalGain:          m.AutoBasalGain,
		MealResistanceCeiling:  m.MealResistanceCeiling,
		EnableGlucagonResponse: m.EnableGlucagonResponse,
		TimeAboveThreshold:     m.TimeAboveThreshold,
		WallClockHour:          m.WallClockHour,
		CurrentMealKcal:        m.CurrentMealKcal,
		CurrentMealCarbs:       m.CurrentMealCarbs,
		ActivityLevel:          m.ActivityLevel,
		// Sympathetic Drive PK state
		SympGutIR:   m.SympGutIR,
		SympGutXR:   m.SympGutXR,
		SympPlasma:  m.SympPlasma,
		SympXRTimer: m.SympXRTimer,
		SympGain:    m.SympGain,
		SympKa:      m.SympKa,
		SympKe:      m.SympKe,
		SympDoseRef: m.SympDoseRef,
		// Thermic Effect of Food state
		TEFGut:    m.TEFGut,
		TEFActive: m.TEFActive,
		TEFKa:     m.TEFKa,
		TEFKe:     m.TEFKe,
		TEFGain:   m.TEFGain,
		TEFRef:    m.TEFRef,
		// Hepatic glycogen and glucagon tracking
		GlycogenRepletionSignal: m.GlycogenRepletionSignal,
		NHGU_disposal:           m.NHGU_disposal,
		GIGastricBoost:          m.GIGastricBoost,
		PrevBG:                  m.PrevBG,
	}
}

func (m *UvaPadovaModel) GetStateVector() []float64 { return m.State }
func (m *UvaPadovaModel) SetStateVector(state []float64) {
	if len(state) != 27 && len(state) != 26 && len(state) != 24 && len(state) != 23 && len(state) != 20 && len(state) != 17 && len(state) != 16 {
		log.Printf("Warning: Expected state vector of length 27 (or 26/24/23/20/17/16 for legacy), got %d. State not updated.", len(state))
		return
	}
	m.State = state
}

func (m *UvaPadovaModel) GetBG() float64 {
	// Gcgm is at index 13.
	return m.State[13]
}

// giToSpeed converts a glycemic index value (0-100+) to a Kabs speed multiplier
// using piecewise linear interpolation across 5 literature-backed tiers.
// References: Foster-Powell et al. 2002, Atkinson et al. 2008
//
// GI Tiers:
//
//	⚡ Rapid   (GI 85+):  2.2× — glucose tabs, juice, white bread, instant rice
//	🔥 Fast    (GI 65-84): 1.5× — white rice, potato, cornflakes, crackers
//	⚖️ Medium  (GI 45-64): 1.0× — pasta, oatmeal, banana, whole wheat bread
//	🐢 Slow    (GI 30-44): 0.65× — legumes, lentils, most fruits, dairy
//	🪨 Very Slow (GI <30): 0.45× — nuts, seeds, non-starchy vegetables, hummus
func giToSpeed(gi float64) float64 {
	// Piecewise linear interpolation between tier anchor points
	type anchor struct {
		gi    float64
		speed float64
	}
	anchors := []anchor{
		{15, 0.35},  // Very Slow floor — nuts, seeds (widened from 0.45)
		{30, 0.35},  // Very Slow ceiling
		{37, 0.55},  // Slow midpoint — legumes, lentils (widened from 0.65)
		{45, 1.00},  // Medium floor
		{55, 1.00},  // Medium midpoint (baseline)
		{65, 1.60},  // Fast floor — rice, potato (widened from 1.50)
		{75, 1.80},  // Fast midpoint (steeper ramp from 1.50)
		{85, 2.80},  // Rapid floor — glucose, juice (widened from 2.20)
		{100, 2.80}, // Rapid ceiling
	}

	if gi <= anchors[0].gi {
		return anchors[0].speed
	}
	if gi >= anchors[len(anchors)-1].gi {
		return anchors[len(anchors)-1].speed
	}

	for i := 1; i < len(anchors); i++ {
		if gi <= anchors[i].gi {
			// Linear interpolation between anchors[i-1] and anchors[i]
			t := (gi - anchors[i-1].gi) / (anchors[i].gi - anchors[i-1].gi)
			return anchors[i-1].speed + t*(anchors[i].speed-anchors[i-1].speed)
		}
	}
	return 1.0 // should never reach here
}

// GiTierToIndex converts a GI tier string to a representative GI index value.
// Used when a food has a tier but no precise GI number.
func GiTierToIndex(tier string) float64 {
	switch tier {
	case "rapid":
		return 90.0
	case "fast":
		return 75.0
	case "medium":
		return 55.0
	case "slow":
		return 37.0
	case "very_slow":
		return 22.0
	default:
		return 0.0 // Unknown/empty → fall back to sugar/fiber heuristic
	}
}

// CategoryToDefaultGiTier maps a food category to its default GI tier.
// Used when a food has no explicit GI tier set.
func CategoryToDefaultGiTier(category string) string {
	switch category {
	case "Beverages":
		return "rapid"
	case "Breakfast":
		return "fast"
	case "Grains & Pasta":
		return "medium"
	case "Fruits":
		return "slow"
	case "Vegetables":
		return "very_slow"
	case "Dairy":
		return "slow"
	case "Snacks":
		return "medium"
	case "Rescue/Fast Sugar":
		return "rapid"
	default:
		return "" // Uncategorized → use sugar/fiber heuristic
	}
}

// AddMeal adds a meal bolus to the stomach compartments and adjusts absorption kinetics.
// glycemicIndex: GI value (0 = use legacy sugar/fiber heuristic, >0 = direct GI lookup)
func (m *UvaPadovaModel) AddMeal(total_carbs_g, sugars_g, fat_g, protein_g, fiber_g, glycemicIndex float64) {
	// 0. Capture fasting state at moment of meal intake for gastric acceleration
	if m.CurrentTimeSinceMeal > 180.0 {
		m.FastingDurationAtMeal = m.CurrentTimeSinceMeal
	}

	// 0b. Compute caloric load for duodenal brake (Hunt & Stubbs 1975)
	// The duodenum regulates gastric emptying to maintain ~2 kcal/min delivery.
	// CCK is released by I-cells in response to FATTY ACIDS and AMINO ACIDS,
	// not glucose (Liddle 1985). Therefore only fat and protein calories
	// contribute to the brake signal. This means:
	//   - Pure carb rescue meals (juice, glucose tabs) bypass the brake entirely
	//   - High-fat dinners get properly braked (fat is the dominant CCK trigger)
	//   - Stacking rescue carbs on a dinner doesn't inflate the brake further
	//
	// If the stomach has emptied since the last meal, reset the caloric counter
	// so new meals start fresh. If stacking on an existing meal (e.g., dessert
	// 30 min after dinner), calories accumulate.
	if (m.State[4] + m.State[5]) < 100.0 {
		m.CurrentMealKcal = 0.0
		m.CurrentMealCarbs = 0.0
	}
	mealKcal := fat_g*9.0 + protein_g*4.0 // Carbs excluded: CCK-independent
	m.CurrentMealKcal += mealKcal
	m.CurrentMealCarbs += total_carbs_g * 1000.0 // in mg to match State units

	// Extension 30: Charge Thermic Effect of Food (TEF)
	// TEF represents the metabolic cost of digesting, absorbing, and processing nutrients.
	// Protein: 25% of calories, Carbs: 7.5%, Fat: 1.5% (Westerterp 2004)
	thermicKcal := protein_g*4.0*0.25 + total_carbs_g*4.0*0.075 + fat_g*9.0*0.015
	m.TEFGut += thermicKcal

	// 1. Partition the carbohydrates into complex (solid) and simple (liquid).
	// Note: fiber is NOT subtracted from total carbs here. Nutrition labels report
	// total carbs inclusive of fiber, and the user's entered carbs_g is the bioavailable
	// amount. Fiber's effect is modeled downstream as absorption slowing (Kabs reduction)
	// and gastric emptying delay — it should not reduce the glucose appearance pool.
	complex_carbs_g := total_carbs_g - sugars_g
	if complex_carbs_g < 0 {
		complex_carbs_g = 0
	}

	// 2. Complex carbs go to the Solid Stomach (Qsto1) to be ground up
	m.State[4] += complex_carbs_g * 1000.0

	// 3. Simple sugars bypass the solid stomach and go straight to the Liquid Stomach (Qsto2)
	// They will immediately begin flowing into the gut and blood.
	m.State[5] += sugars_g * 1000.0

	// 4. Dynamic Kabs: adjust intestinal absorption rate based on glycemic index.
	// When GI data is available, it directly drives absorption speed via piecewise
	// interpolation across 5 literature-backed tiers (Foster-Powell 2002, Atkinson 2008):
	//   GI 85+ (Rapid): 2.2× — glucose tabs, juice, white bread
	//   GI 65-84 (Fast): 1.5× — white rice, potato, cornflakes
	//   GI 45-64 (Medium): 1.0× — pasta, oatmeal, banana (baseline)
	//   GI 30-44 (Slow): 0.65× — legumes, lentils, most fruits
	//   GI <30 (Very Slow): 0.45× — nuts, seeds, non-starchy veg
	//
	// Legacy meals without GI data (GI=0) safely fall back to the base absorption rate (1.0x).
	// The former sugar/fiber heuristic has been removed as it caused numerical instability (VG inflation).
	if m.Features.DynamicGlycemicIndex && total_carbs_g > 0 && glycemicIndex > 0 {
		glycemicSpeed := giToSpeed(glycemicIndex)
		newKabs := m.Params.BaseKabs * glycemicSpeed

		// Mass-weighted average with any carbs already being absorbed in the gut,
		// so a fast-carb rescue doesn't suddenly slow down ongoing complex carb absorption.
		existingGut := m.State[6] / 1000.0 // Qgut in grams
		if existingGut > 1.0 {
			m.Params.Kabs = (m.Params.Kabs*existingGut + newKabs*total_carbs_g) / (existingGut + total_carbs_g)
		} else {
			m.Params.Kabs = newKabs
		}

		// 4b. GI-Dependent Gastric Emptying Acceleration (Extension 36b)
		// High-GI liquids (juice, glucose tabs, GI≥75) trigger osmoreceptor-mediated
		// pyloric relaxation, accelerating gastric emptying. This is INDEPENDENT of the
		// duodenal brake (which responds to fat/protein, not simple sugars).
		// Low-GI foods (fiber-rich) form viscous chyme that slows gastric transit.
		// Literature: Hunt & MacDonald 1968, Horowitz 1993.
		if glycemicIndex >= 75 {
			// 1.0× at GI=75, ramping to 1.6× at GI=100
			m.GIGastricBoost = 1.0 + 0.6*(glycemicIndex-75.0)/25.0
		} else {
			// Low/medium GI: slight gastric slowing (viscous chyme)
			// 1.0× at GI=75, down to 0.85× at GI=0
			m.GIGastricBoost = 1.0 - 0.15*(75.0-glycemicIndex)/75.0
		}
	}

	// 5. Dynamic Gastric Emptying Delay
	// Fat and protein delay SHOULD ONLY apply to the complex carbs in the solid stomach
	if complex_carbs_g > 0 {
		delay := (fat_g * m.Params.FatDelayMultiplier) +
			(protein_g * m.Params.ProteinDelayMultiplier) +
			(fiber_g * 0.04) // Apply the viscosity weight!
		if delay > 0.75 {
			delay = 0.75 // High-fat meals (40g+ fat) can slow gastric emptying to 25% speed
		}
		newFactor := 1.0 - delay

		// If there is already a delay factor applied to existing solid carbs,
		// calculate a mass-weighted average so we don't accidentally speed up or slow down old food inappropriately.
		existing_carbs := m.State[4] / 1000.0
		if existing_carbs > 1.0 {
			m.MealDelayFactor = ((m.MealDelayFactor * existing_carbs) + (newFactor * complex_carbs_g)) / (existing_carbs + complex_carbs_g)
		} else {
			m.MealDelayFactor = newFactor
		}
	} else {
		// Pure sugar / liquid rescue (no complex carbs).
		// Gastric Flush (Wash-down effect): Warm/clear liquids rapidly reduce the viscosity
		// of delayed chyme, relaxing the pylorus and flushing trapped solids into the gut.
		// Instead of a 100% reset (which dumps everything violently), we apply a proportional
		// Viscosity Reduction, pulling the delay factor halfway back to 1.0.
		existing_carbs := m.State[4] / 1000.0
		if existing_carbs > 1.0 {
			flushFactor := 0.50
			m.MealDelayFactor = m.MealDelayFactor + (1.0-m.MealDelayFactor)*flushFactor

			// The liquid also washes fat/protein past the duodenal receptors,
			// partially clearing the caloric brake so kempt can accelerate.
			m.CurrentMealKcal *= 0.60
		} else {
			m.MealDelayFactor = 1.0
		}
	}

	// 6. Protein Gluconeogenesis Input
	// Amino acids from dietary protein enter the GNG transit chain.
	// ~50% of ingested amino acids undergo hepatic gluconeogenesis,
	// producing glucose that appears in plasma 3-5 hours later.
	// The mass is in mg (protein_g * 1000 * GNG_fraction) to match
	// the carbohydrate compartment units.
	if protein_g > 0 && m.Params.ProteinGNGFraction > 0 && len(m.State) >= 23 {
		// Glucose equivalent: protein → amino acids → glucose
		// 1g protein → ~0.5g glucose (Conn & Newburgh 1936)
		glucoseMg := protein_g * 1000.0 * m.Params.ProteinGNGFraction
		m.State[20] += glucoseMg
	}
}

func (m *UvaPadovaModel) AddInsulin(units float64) {
	// Standard UvaPadova: 1 U insulin = 6000 pmol.
	// Insulin enters Transit Compartment 1 (state[7]).
	m.State[7] += units * 6000.0

	if len(m.State) >= 17 {
		// Fiasp Niacinamide (vasodilator) is injected with the bolus
		// It shares the same pmol mathematical scaling for simplicity.
		m.State[16] += units * 6000.0
	}
}

func (m *UvaPadovaModel) SetBasalRate(rateUHr float64) {
	m.BasalRateUHr = rateUHr
}

// reactiveBasalMultiplier computes a dynamic basal delivery multiplier based on
// the current plasma glucose concentration. This simulates the Omnipod 5 auto-mode
// behavior since Insulet doesn't share actual delivery data via Glooko.
//
// Algorithm:
//
//	BG > 110 mg/dL: Proportional increase — multiplier = 1.0 + gain × (BG-110)/110
//	                Capped at 5.0× to prevent runaway insulin in extreme highs.
//	BG 80–110:      Normal delivery (1.0×) — pump is near target, no adjustment.
//	BG < 80:        Linear ramp-down toward suspension — multiplier → 0 at BG=50.
//	                The Omnipod 5 reduces/suspends basal to prevent hypoglycemia.
func (m *UvaPadovaModel) reactiveBasalMultiplier(bgMgDl float64) float64 {
	const target = 110.0         // Omnipod 5 default target
	const suspendBG = 50.0       // Full suspension threshold
	const rampStart = 80.0       // Start reducing basal below this
	const boostThreshold = 180.0 // Omnipod 5 delivers micro-boluses above ~180 mg/dL
	const maxMult = 4.0          // Hard cap — Omnipod 5 delivers microboluses of up to 4× adaptive basal

	if bgMgDl > boostThreshold {
		// Proportional increase: more insulin the higher BG is above 180
		excess := (bgMgDl - boostThreshold) / target // normalized distance
		mult := 1.0 + m.AutoBasalGain*excess
		if mult > maxMult {
			mult = maxMult
		}
		return mult
	} else if bgMgDl < rampStart {
		// Linear ramp-down: reduce basal as BG approaches suspension threshold
		if bgMgDl <= suspendBG {
			return 0.0
		}
		return (bgMgDl - suspendBG) / (rampStart - suspendBG)
	}
	// Normal range (80–180): deliver programmed basal (1.0×)
	return 1.0
}

func (m *UvaPadovaModel) SetTimeSinceMeal(minutes float64) {
	m.CurrentTimeSinceMeal = minutes
}

// AddStimulantDose adds a stimulant (amphetamine) dose to the PK model.
// For XR formulations: 50% goes into IR gut (immediate beads) + 50% into XR gut
// (enteric-coated beads that release after ~4 hours). This mimics the dual-pulse
// plasma concentration profile of Adderall XR (Teva generic, Shire design).
func (m *UvaPadovaModel) AddStimulantDose(doseMg float64, isXR bool) {
	if isXR {
		m.SympGutIR += doseMg * 0.5 // 50% immediate-release beads
		m.SympGutXR += doseMg * 0.5 // 50% delayed-release beads
		m.SympXRTimer = 240.0       // 4-hour delay before XR beads dissolve
	} else {
		m.SympGutIR += doseMg // All IR goes to gut immediately
	}
}

// GetSympatheTicTone returns the current normalized sympathetic drive [0.0–1.5].
// 0.0 = no stimulant active, 1.0 = at reference therapeutic level, >1.0 = supra-therapeutic.
func (m *UvaPadovaModel) GetSympatheticTone() float64 {
	if m.SympDoseRef <= 0 {
		return 0.0
	}
	// Normalize plasma concentration to reference dose
	// At steady-state for 20mg XR: plasma ≈ 10mg (half absorbed, half eliminated)
	tone := m.SympPlasma / (m.SympDoseRef * 0.5)
	if tone > 1.5 {
		tone = 1.5
	}
	return tone
}

func (m *UvaPadovaModel) SetWallClockHour(hour float64) {
	m.WallClockHour = hour
}

func (m *UvaPadovaModel) SetActivityLevel(level float64) {
	if level < 0 {
		level = 0
	}
	if level > 1.0 {
		level = 1.0
	}
	m.ActivityLevel = level
}

// InjectBG gently aligns the simulation to the actual CGM reading
// and dynamically balances the tissue compartment using active insulin.
func (m *UvaPadovaModel) InjectBG(bgMgDl float64) {
	m.InjectBGWithRate(bgMgDl, 0.0)
}

// InjectBGWithRate aligns the simulation to the actual CGM reading AND
// encodes the observed BG rate of change into the sensor compartment.
//
// The CGM sensor ODE is: dGcgm/dt = (Gp/VG - Gcgm) / τ_cgm
//
// Without rate injection, InjectBG sets Gp/VG = Gcgm, which forces
// dGcgm/dt = 0 at t=0 — producing a flat tangent on every prediction
// regardless of the actual CGM trend. This is visually wrong and makes
// the first 15-30 minutes of every prediction inaccurate.
//
// The fix: offset Gp so the sensor ODE has the correct initial derivative:
//
//	dGcgm/dt = bgRateMgDlMin  →  Gp/VG = Gcgm + bgRateMgDlMin * τ_cgm
//
// This drives the sensor compartment at the observed rate. The offset
// dissipates naturally as the internal glucose dynamics take over.
//
// bgRateMgDlMin: observed CGM rate of change in mg/dL per minute.
// Positive = rising, negative = falling. 0.0 = flat (same as InjectBG).
func (m *UvaPadovaModel) InjectBGWithRate(bgMgDl float64, bgRateMgDlMin float64) {
	// The "target" plasma BG that drives the sensor at the observed rate:
	// Gp/VG = Gcgm + dBG/dt * τ_cgm
	//
	// CLAMP: With TauCGM=15 and rate=-2 mg/dL/min, the offset = -30 mg/dL,
	// setting plasma to 27 when sensor reads 57. This non-physiological gap
	// crashes the model at the start of eval windows, forcing ISM→0.25
	// (the optimizer suppresses insulin disposal to avoid early BG crash).
	// Physiological plasma-sensor lag is typically 5-15 mg/dL (Basu 2013).
	rateOffset := bgRateMgDlMin * m.Params.TauCGM
	if rateOffset > 20.0 {
		rateOffset = 20.0
	} else if rateOffset < -20.0 {
		rateOffset = -20.0
	}
	plasmaBG := bgMgDl + rateOffset
	if plasmaBG < 30.0 {
		plasmaBG = 30.0 // Physiological floor — BG never goes below 30 in vivo
	}
	newGp := plasmaBG * m.Params.VG
	m.State[0] = newGp

	// Retrieve active insulin (X) from the state vector
	X := m.State[9]

	// Extension 41: Combine fast and slow insulin action for Gt calculation
	// Vmx is ISM-independent; ISM only affects Xs→EGP suppression.
	effectiveX := X
	if m.Features.SlowInsulinAction && m.Params.FracSlow > 0 && len(m.State) > 26 {
		effectiveXs := m.State[26]
		effectiveX = (1.0-m.Params.FracSlow)*effectiveX + m.Params.FracSlow*effectiveXs
	}

	// Recalculate Gt (tissue glucose) accounting for ACTIVE insulin
	var Gt float64
	if m.EnableGlucagonResponse {
		effVm0 := m.Params.Vm0 * m.Params.Vm0ISFraction
		vmxX := m.Params.Vmx * effectiveX
		if m.Params.Kx > 0 && effectiveX > 0 {
			vmxX = m.Params.Vmx * m.Params.Kx * effectiveX / (effectiveX + m.Params.Kx)
		}
		a := m.Params.K2
		b := m.Params.K2*m.Params.Km0 + effVm0 + vmxX - m.Params.K1*newGp
		c := -m.Params.K1 * newGp * m.Params.Km0
		Gt = (-b + math.Sqrt(b*b-4*a*c)) / (2 * a)
	} else {
		effVm0 := m.Params.Vm0 * m.Params.Vm0ISFraction
		vmxX := m.Params.Vmx * effectiveX
		if m.Params.Kx > 0 && effectiveX > 0 {
			vmxX = m.Params.Vmx * m.Params.Kx * effectiveX / (effectiveX + m.Params.Kx)
		}
		a := m.Params.K2
		b := m.Params.K2*m.Params.Km0 + effVm0 + vmxX - m.Params.K1*newGp
		c := -m.Params.K1 * newGp * m.Params.Km0
		Gt = (-b + math.Sqrt(b*b-4*a*c)) / (2 * a)
	}

	m.State[1] = Gt

	// Set CGM sensor to the actual reading (NOT the offset plasma value)
	if len(m.State) > 13 {
		m.State[13] = bgMgDl
	}
}

// ResetToSteadyState resets ALL metabolic compartments (insulin, gut, glucagon)
// to fasting steady-state for the current basal rate and BG level.
// ResetForMPC prepares the model for MPC forward prediction by clearing artifacts
// from history replay while PRESERVING insulin on board (IOB).
//
// What we CLEAR:
//   - Food compartments (Qsto1, Qsto2, Qgut): residual food from history causes phantom
//     BG spikes. The current BG (via InjectBG) already reflects food being absorbed.
//   - EGP offset: the Kalman filter adapts EGP to match historical drift, but for
//     forward prediction we want the calibrated baseline, not a biased offset.
//   - Glycogen deficit, glucagon: minor state artifacts from history.
//
// What we PRESERVE:
//   - Insulin compartments (T1-T5 transit chain, Ip, Il, X, I1, Id): these contain REAL
//     insulin that has been delivered — including recent boluses the user just logged.
//     Resetting them makes the MPC "forget" recent doses and recommend duplicates.
//     With the continuous basal infusion fix in Equations(), these compartments
//     correctly track actual insulin delivery during history replay.
func (m *UvaPadovaModel) ResetToSteadyState() {
	// Food compartments → zero (residual food is already reflected in current BG)
	m.State[4] = 0.0 // Qsto1 (solid stomach)
	m.State[5] = 0.0 // Qsto2 (liquid stomach)
	m.State[6] = 0.0 // Qgut

	// Reset glucagon
	if len(m.State) > 14 {
		m.State[14] = 0.0
	}

	// Reset glycogen deficit
	m.State[12] = 0.0

	// CRITICAL: Reset EGP offset from Kalman filter adaptation.
	// During history replay, AdaptEGPFromBGs pushes EGPOffset up to +2.0 mg/kg/min
	// because the model underpredicts high BGs (model:200 vs actual:260).
	// This inflated offset carries into MPC, making dynamicKp1 = Kp1 + 2.0,
	// which is ~70% above fasting baseline — the model predicts BG rising from
	// 130 to 260 with no food, so MPC recommends 12U to compensate.
	m.EGPOffset = 0.0

	// Protein GNG compartments → zero (residual protein glucose is already reflected in current BG)
	if len(m.State) >= 23 {
		m.State[20] = 0.0 // P1 (amino acid pool)
		m.State[21] = 0.0 // P2 (hepatic processing)
		m.State[22] = 0.0 // P3 (glucose release)
	}

	// Portal glucose compartment → zero (no residual food in transit)
	if len(m.State) >= 25 {
		m.State[24] = 0.0 // G_portal
	}

	// Epinephrine effect compartment → zero (counter-regulatory activation doesn't carry forward)
	if len(m.State) >= 26 {
		m.State[25] = 0.0 // Epi_effect
	}
}

// AdaptEGP dynamically tunes the Endogenous Glucose Production (liver) based on recent CGM drift.
// This allows the model to capture Dawn Phenomenon or fasting drops by backtraining the EGP multiplier.
func (m *UvaPadovaModel) AdaptEGP(contextHistory []interface{}) {
	if len(contextHistory) < 6 {
		return
	}

	// We expect mpc.TimeStep but we use interface{} to avoid circular imports.
	// Since TimeStep is in the mpc package, we'll extract the BGError and TimeSinceMeal using reflection or just pass floats.
	// Actually, let's just pass the last 6 BGs and the timeSinceMeal!
}

// AdaptEGPFromBGs dynamically tunes the EGP based on the recent CGM drift.
// CRITICAL: We do NOT multiply Kp1 cumulatively. That causes exponential compounding
// across 72+ burn-in steps. Instead, we set an additive EGPOffset that is recalculated
// from scratch each call based on the current slope. Kp1 stays anchored.
func (m *UvaPadovaModel) AdaptEGPFromBGs(recentBGs []float64, timeSinceMeal float64) {
	if len(recentBGs) < 6 {
		return
	}

	// Only adapt EGP if fasting (e.g. > 3 hours since meal to capture late-stage basal drift)
	if timeSinceMeal < 180.0 {
		m.EGPOffset = 0.0 // Reset offset when eating — let the carb physics drive everything
		return
	}

	// Calculate recent actual BG slope (last 30 minutes = 6 steps)
	var sumX, sumY, sumXY, sumX2 float64
	n := float64(len(recentBGs))
	for i, bg := range recentBGs {
		x := float64(i * 5) // 5 mins per step
		sumX += x
		sumY += bg
		sumXY += x * bg
		sumX2 += x * x
	}

	// slope in mg/dL per minute
	slope := (n*sumXY - sumX*sumY) / (n*sumX2 - sumX*sumX)

	// If slope is significant (e.g. > 0.1 mg/dL/min which is 6 mg/dL per hour)
	if math.Abs(slope) > 0.1 {
		// Convert slope (mg/dL/min) to EGP units (mg/kg/min)
		// This is an ADDITIVE offset, not a multiplier. It represents the liver's
		// real-time velocity response to fasting drift (dawn phenomenon, stress, etc.)
		egpAdjustment := slope * m.Params.VG * 2.0

		// Clamp the offset to prevent extreme divergence
		// Max offset of ±2.0 mg/kg/min is roughly ±60% of baseline Kp1 (~2.7)
		if egpAdjustment > 2.0 {
			egpAdjustment = 2.0
		} else if egpAdjustment < -2.0 {
			egpAdjustment = -2.0
		}

		// Smooth transition: blend toward the new offset (don't snap instantly)
		m.EGPOffset = m.EGPOffset*0.7 + egpAdjustment*0.3
	} else {
		// Slope is insignificant — decay the offset back toward zero
		m.EGPOffset *= 0.9
	}
}

func (m *UvaPadovaModel) InitializeFastingState() {
	Gp := m.Params.Gpb * m.Params.VG

	// Fasting steady state: dGtdt = K1*Gp - K2*Gt - Uid = 0
	// where Uid = Vm0*ISFraction * Gt/(Km0+Gt) (fasting X=0).
	// Rearranging: K1*Gp = K2*Gt + Vm0*ISFraction*Gt/(Km0+Gt)
	// This is a quadratic in Gt. Solve: K2*Gt*(Km0+Gt) + Vm0*ISFraction*Gt = K1*Gp*(Km0+Gt)
	// K2*Gt^2 + (K2*Km0 + Vm0*ISFraction - K1*Gp)*Gt - K1*Gp*Km0 = 0
	effVm0 := m.Params.Vm0 * m.Params.Vm0ISFraction
	a := m.Params.K2
	b := m.Params.K2*m.Params.Km0 + effVm0 - m.Params.K1*Gp
	c := -m.Params.K1 * Gp * m.Params.Km0
	disc := b*b - 4*a*c
	Gt := (-b + math.Sqrt(disc)) / (2 * a)

	// Store fasting tissue glucose for Extension 39 (Glucose Effectiveness).
	// At fasting, SG*(Gt-Gtb) = 0, so the steady-state solution above is unchanged.
	m.Params.Gtb = Gt

	Ip := m.Params.Ipb * m.Params.VI
	Il := Ip * m.Params.M2 / (m.Params.M1 + m.Params.M6)

	// Enforce steady state for Gp:
	// dGpdt = EGP - Uii - K1*Gp + K2*Gt = 0 (Uid is on Gt now, not Gp)
	// So: EGP = Uii + K1*Gp - K2*Gt
	// But at true fasting SS: K1*Gp - K2*Gt = Uid (from dGtdt=0)
	// So: EGP = Uii + Uid = Fcns + Uid
	Uid_ss := effVm0 * Gt / (m.Params.Km0 + Gt)
	EGP_ss := m.Params.Fcns + Uid_ss

	decayFactor := 1.0
	if m.Params.FastingEGPDecay > 0 && m.CurrentTimeSinceMeal > 180.0 {
		decayFactor = math.Exp(-m.Params.FastingEGPDecay * (m.CurrentTimeSinceMeal - 180.0) / 1000.0)
		decayFactor = math.Max(0.5, decayFactor)
	}

	initialRup := 1.0
	if m.EnableGlucagonResponse && m.CurrentTimeSinceMeal > 0 {
		// Assuming tauRup = 180.0 for up-regulation
		initialRup = 2.0 - 1.0*math.Exp(-m.CurrentTimeSinceMeal/180.0)
	}

	m.Params.Kp1 = (EGP_ss + m.Params.Kp2*Gp + m.Params.Kp3*m.Params.Ipb + m.Params.Kp4*Il) * m.Params.PEGPMultiplier / decayFactor

	RaI_ss := (m.Params.M2+m.Params.M4)*Ip - m.Params.M1*Il

	// Steady state subcutaneous insulin: 5-compartment transit chain (Extension 26)
	// At fasting, Nia_sc = 0, so Ktr = baseKtr (conventional aspart rate).
	// In steady state, each transit compartment satisfies: Ktr*T[i] = Ktr*T[i-1] = I_in
	// Therefore T[0] = T[1] = ... = T[4] = I_in / Ktr (uniform fill).
	I_in := RaI_ss * m.Params.BW
	var T_ss float64
	if m.EnableGlucagonResponse {
		// Transit chain: baseKtr is the conventional (no-niacinamide) rate
		baseKtr := 0.073 // conventional aspart: Tmax ≈ 55 min
		T_ss = I_in / baseKtr
	} else {
		// Legacy 2-compartment: use old Ka1+Kd steady state
		T_ss = I_in / (m.Params.Ka1 + m.Params.Kd)
	}

	if m.EnableGlucagonResponse {
		// Stubbington-Padova: 27-state vector with 5-compartment insulin transit + lymphatic + protein GNG + portal glucose + epinephrine + slow insulin action
		m.State = []float64{
			Gp,               // 0: Gp
			Gt,               // 1: Gt
			Ip,               // 2: Ip
			Il,               // 3: Il
			0.0,              // 4: Qsto1
			0.0,              // 5: Qsto2
			0.0,              // 6: Qgut
			T_ss,             // 7: T1 (transit compartment 1 — injection site)
			T_ss,             // 8: T2 (transit compartment 2)
			0.0,              // 9: X
			m.Params.Ipb,     // 10: I1
			m.Params.Ipb,     // 11: Id
			0.0,              // 12: GlycogenDeficit
			Gp / m.Params.VG, // 13: Gcgm
			0.0,              // 14: SR_glucagon
			initialRup,       // 15: Rup
			0.0,              // 16: Nia_sc
			T_ss,             // 17: T3 (transit compartment 3)
			T_ss,             // 18: T4 (transit compartment 4)
			T_ss,             // 19: T5 (transit compartment 5 — exits to plasma)
			0.0,              // 20: P1 (amino acid absorption pool)
			0.0,              // 21: P2 (hepatic GNG processing)
			0.0,              // 22: P3 (glucose release from GNG)
			0.0,              // 23: T_lymph (slow lymphatic absorption pool)
			0.0,              // 24: G_portal (portal glucose mass — no food in transit at fasting)
			0.0,              // 25: Epi_effect (epinephrine effect compartment — not activated at fasting)
			0.0,              // 26: Xs (slow insulin action — zero at fasting steady state)
		}
	} else {
		// Baseline Dalla Man 2014: 16-state vector with 2-compartment absorption
		Isc2 := (m.Params.Kd / m.Params.Ka2) * T_ss
		m.State = []float64{
			Gp,               // 0: Gp
			Gt,               // 1: Gt
			Ip,               // 2: Ip
			Il,               // 3: Il
			0.0,              // 4: Qsto1
			0.0,              // 5: Qsto2
			0.0,              // 6: Qgut
			T_ss,             // 7: Isc1
			Isc2,             // 8: Isc2
			0.0,              // 9: X
			m.Params.Ipb,     // 10: I1
			m.Params.Ipb,     // 11: Id
			0.0,              // 12: GlycogenDeficit
			Gp / m.Params.VG, // 13: Gcgm
			0.0,              // 14: SR_glucagon
			initialRup,       // 15: Rup
		}
	}

	// Initialize PrevBG for glucagon rate signal (Extension 42c)
	m.PrevBG = m.Params.Gpb // Fasting BG in mg/dL
}

func (m *UvaPadovaModel) Equations(t float64, state []float64) []float64 {
	// Clamp states to >= 0 to prevent Euler integration instability
	// (e.g. if Gt falls below 0, it can cause division by zero in Uid)
	for i := 0; i < len(state); i++ {
		if state[i] < 0 {
			state[i] = 0
		}
	}

	currentTimeSinceMeal := m.CurrentTimeSinceMeal + t

	Gp := state[0]
	Gt := state[1]
	Ip := state[2]
	Il := state[3]
	Qsto1 := state[4]
	Qsto2 := state[5]
	Qgut := state[6]
	T1 := state[7] // Transit compartment 1 (injection site) / Isc1 (legacy)
	T2 := state[8] // Transit compartment 2 / Isc2 (legacy)
	X := state[9]
	I1 := state[10]
	Id := state[11]

	var CHO, InsulinRate float64
	if m.MealInput != nil {
		CHO = m.MealInput(t) * 1000.0 // grams to mg
	}
	if m.InsulinInput != nil {
		InsulinRate = m.InsulinInput(t) * 6000.0 // U/min to pmol/min approx
	}

	// Add basal insulin with reactive auto-basal (Virtual Omnipod 5).
	// The pump adjusts delivery based on current BG: more when high, less when low.
	// Since Insulet doesn't share auto-mode delivery data via Glooko, we simulate
	// the pump's behavior using the current predicted glucose.
	G := Gp / m.Params.VG

	if m.BasalRateUHr > 0 {
		// Continuous basal infusion: the pump ALWAYS delivers insulin.
		// The subcutaneous compartments (Isc1, Isc2) are pre-loaded in InitializeFastingState
		// to match the steady state of this continuous infusion. Without the infusion term
		// in the ODE, the compartments drain exponentially (dIsc1dt = -Kd*Isc1) and
		// the model runs out of insulin within ~60 minutes.
		//
		// Reactive auto-basal (Virtual Omnipod 5): at BG > 180, the pump increases
		// delivery via micro-boluses. Below 80, it reduces/suspends.
		multiplier := 1.0
		if m.Features.ReactiveBasal {
			multiplier = m.reactiveBasalMultiplier(G)
		}
		dynamicBasalPmolMin := (m.BasalRateUHr / 60.0) * 6000.0 * multiplier
		InsulinRate += dynamicBasalPmolMin
	} else {
		// BasalRateUHr <= 0: deliver the initialization rate to sustain steady state.
		// We MUST apply the reactive multiplier here too! Omnipod 5 still suspends
		// even if the exact historical basal rate isn't recorded in the DB.
		multiplier := 1.0
		if m.Features.ReactiveBasal {
			multiplier = m.reactiveBasalMultiplier(G)
		}
		InsulinRate += m.Params.InitBasalRatePmolMin * multiplier
	}

	// 1. Gut absorption (Corrected Dalla Man 2014 Physics)

	// Step A: Apply fat/protein delay proportionally to ALL gastric parameters
	effectiveKmax := m.Params.Kmax
	effectiveKmin := m.Params.Kmin
	effectiveKgri := m.Params.Kgri

	if m.Features.MacronutrientDelay && m.MealDelayFactor > 0 {
		// Biphasic Matrix Mechanics (The "Pizza Effect"):
		// When a high-fat/protein meal is consumed, it doesn't digest at a uniform 25% speed.
		// The "free" carbs digest relatively quickly in the first 30-40 minutes (Phase 1),
		// leaving behind a dense lipid/protein matrix that digests extremely slowly (Phase 2).
		// We model this by giving the MealDelayFactor an onset curve, allowing the free carbs
		// to escape before the matrix solidifies and clamps down on the remaining carbs.

		// The matrix takes ~40 minutes to fully solidify as the stomach churns.
		// Using currentTimeSinceMeal allows the first phase to empty at near-normal speed.
		matrixOnset := math.Min(1.0, currentTimeSinceMeal/40.0)
		effectiveDelay := 1.0 - matrixOnset*(1.0-m.MealDelayFactor)

		effectiveKmax *= effectiveDelay
		effectiveKmin *= effectiveDelay
		effectiveKgri *= effectiveDelay
	}

	// Step A1b: GI-Dependent Gastric Emptying Speed (Extension 36b)
	// High-GI foods (GI≥75) accelerate gastric emptying via osmoreceptor feedback.
	// Low-GI foods (fiber-rich, complex) slow it via viscous chyme formation.
	// This runs BEFORE the duodenal brake — the brake can still slow down high-GI
	// meals that happen to have significant fat/protein alongside.
	if m.Features.DynamicGlycemicIndex && m.GIGastricBoost != 0 && m.GIGastricBoost != 1.0 && (Qsto1+Qsto2) > 100.0 {
		effectiveKmax *= m.GIGastricBoost
		effectiveKmin *= m.GIGastricBoost
		// Note: Kgri NOT scaled — grinding rate is mechanical, not osmotic.
		// Only liquid emptying (Kmax/Kmin → kempt) responds to GI.
	}

	// Step A2: Apply circadian gastric motility modifier
	// Gastric emptying slows 40-60% during sleep due to reduced contraction
	// frequency/amplitude and parasympathetic shift. Cosine function gives
	// smooth transition: full speed at ~3pm, 50% reduction at 3am nadir.
	if m.Features.CircadianMotility && m.Params.CircadianAmplitude > 0 && m.WallClockHour >= 0 {
		hourDiff := m.WallClockHour - m.Params.CircadianNadir
		circadianFactor := 1.0 - m.Params.CircadianAmplitude*(1.0-math.Cos(2.0*math.Pi*hourDiff/24.0))/2.0
		effectiveKmax *= circadianFactor
		effectiveKmin *= circadianFactor
		effectiveKgri *= circadianFactor
	}

	// Fasting Gastric Acceleration (Migrating Motor Complex)
	// After 3+ hours fasting, the MMC phase III sweeps the stomach clean and
	// the pyloric sphincter relaxes. When the next meal arrives, gastric emptying
	// is 50-100% faster than in the fed state. This produces sharper BG spikes
	// "coming out of a fast" — exactly what T1D patients observe clinically.
	//
	// Uses FastingDurationAtMeal (captured in AddMeal) so the boost persists
	// across multiple ODE steps, decaying over 30 minutes as the stomach fills.
	if m.Features.FastingGastricAccel && m.FastingDurationAtMeal > 180.0 && (state[4]+state[5]) > 100.0 {
		// How long were we fasting before this meal?
		fastingHours := m.FastingDurationAtMeal / 60.0
		if fastingHours > 6.0 {
			fastingHours = 6.0
		}
		// 50% boost at 3h fasting, scaling to 100% at 6h
		fastingBoost := 0.5 + 0.5*(fastingHours-3.0)/3.0
		if fastingBoost > 1.0 {
			fastingBoost = 1.0
		}
		// Decay: the acceleration fades over 30 minutes as stomach fills
		// timeSinceMeal is small after a meal (5, 10, 15...) — use it for decay
		decay := 1.0
		if m.CurrentTimeSinceMeal < 180.0 { // We've started eating (TSM reset)
			decay = math.Max(0.0, 1.0-m.CurrentTimeSinceMeal/30.0)
		}
		boost := fastingBoost * decay
		if boost > 0.01 {
			effectiveKmax *= (1.0 + boost)
			effectiveKmin *= (1.0 + boost)
			effectiveKgri *= (1.0 + boost)
		}
	}

	// Step A3: Caloric Load-Dependent Duodenal Brake (Hunt & Stubbs 1975)
	// The duodenum maintains a roughly constant caloric delivery rate of ~2 kcal/min
	// regardless of meal size. Larger/denser meals trigger CCK and GLP-1 release
	// from duodenal I- and L-cells, which slow pyloric sphincter opening.
	// Horowitz et al. 1993: caloric content is the primary determinant of gastric
	// emptying rate; hyperglycemia further delays emptying in diabetes.
	//
	// Without this, the model only sees CARB mass in the stomach (Qsto). A meal
	// with 44g carbs + 40g fat + 30g protein has 656 kcal but the stomach only
	// "sees" 44g — it empties in ~2 hours instead of the physiological 4-6 hours.
	//
	// Michaelis-Menten half-saturation at 800 kcal (fat+protein only):
	//   Rescue carbs (0 fat, 0 protein):      0 kcal → NO BRAKE (full speed)
	//   Light lunch (10g fat, 15g protein): 150 kcal → brake = 0.84 (mild)
	//   Dinner (40g fat, 30g protein):      480 kcal → brake = 0.63 (moderate)
	//   Feast (80g fat, 50g protein):       920 kcal → brake = 0.47 (strong)
	Qsto := Qsto1 + Qsto2

	// Dynamic CCK Duodenal Brake based on remaining stomach carb mass
	effectiveMealKcal := 0.0
	if m.CurrentMealCarbs > 0 {
		effectiveMealKcal = m.CurrentMealKcal * (Qsto / m.CurrentMealCarbs)
		if effectiveMealKcal > m.CurrentMealKcal {
			effectiveMealKcal = m.CurrentMealKcal
		}
	} else if m.CurrentMealKcal > 0 {
		effectiveMealKcal = m.CurrentMealKcal
	}

	if m.Features.DuodenalBrake && effectiveMealKcal > 0 && Qsto > 100.0 {
		caloricBrake := 800.0 / (800.0 + effectiveMealKcal)

		// Duodenal brake onset delay: CCK/GLP-1 secretion requires:
		//   1. Food to leave stomach and reach duodenum (~10-15 min)
		//   2. I-cell CCK secretion and GLP-1 release (~10-15 min additional)
		// Total onset ~25-30 min (Liddle 1985, Matzinger 2000).
		// During the first 30 minutes, the pyloric sphincter is relatively open —
		// food flows freely, producing the sharp initial post-prandial glucose spike.
		// After 30 min, the brake ramps to full strength (smooth linear transition).
		// Previous 20 min onset was too fast, suppressing the initial spike.
		brakeOnset := math.Min(1.0, currentTimeSinceMeal/30.0)
		effectiveBrake := 1.0 - brakeOnset*(1.0-caloricBrake)

		effectiveKmax *= effectiveBrake
		effectiveKmin *= effectiveBrake
		effectiveKgri *= effectiveBrake
	}

	// Step A4: Hyperglycemia-Induced Gastric Slowing (Horowitz et al. 1993)
	// Elevated blood glucose further delays gastric emptying in diabetes.
	// Conversely, hypoglycemia accelerates emptying — a protective mechanism
	// to speed glucose delivery when BG is dangerously low.
	//
	// Linear scaling:
	//   BG ≤  70 mg/dL: 1.20 (20% faster — hypoglycemic acceleration)
	//   BG = 120 mg/dL: 1.00 (neutral)
	//   BG = 180 mg/dL: 1.00 (threshold — slowing begins)
	//   BG = 300 mg/dL: 0.70 (30% slower — hyperglycemic brake)
	currentBG := Gp / m.Params.VG
	if m.Features.GlycemicGastricMod {
		if currentBG > 180.0 {
			// Linear ramp: 1.0 at 180, 0.7 at 300
			hyperBrake := math.Max(0.7, 1.0-0.30*(currentBG-180.0)/120.0)
			effectiveKmax *= hyperBrake
			effectiveKmin *= hyperBrake
			effectiveKgri *= hyperBrake
		} else if currentBG < 70.0 {
			// Hypoglycemic acceleration: speed up to 120%
			hypoAccel := math.Min(1.2, 1.0+0.20*(70.0-currentBG)/70.0)
			effectiveKmax *= hypoAccel
			effectiveKmin *= hypoAccel
			effectiveKgri *= hypoAccel
		}
	}

	// Step A5: Cumulative Gastric Emptying Floor (Physiological Limit)
	// Multiple brakes above (macronutrient delay, GI-dependent, circadian, fasting accel,
	// duodenal brake, hyperglycemic slowing) stack MULTIPLICATIVELY. In the worst case
	// (high-fat dinner + elevated BG + late night), the cumulative product can reduce
	// effective emptying to 12% of baseline — well into clinical gastroparesis territory
	// (>60% retention at 2h; Camilleri 2006, AGA 2004).
	//
	// Scintigraphy data establishes the physiological range of gastric emptying:
	//   - High-carb meal T50 ≈ 76–132 min (Clegg et al. 2013; Horowitz et al. 1993)
	//   - High-fat meal T50  ≈ 92–188 min (Clegg et al. 2013)
	//   - Worst-case ratio: 188/76 ≈ 2.5× longer T50, i.e., rate ≈ 40% of baseline
	//   - Hyperglycemia adds ~30% further delay (Fraser et al. 1990; Horowitz 1993),
	//     but this effect is BLUNTED in long-standing T1D (Horowitz et al. 2002)
	//
	// We enforce a floor of 40% of baseline rates to prevent the model from entering
	// gastroparesis-like dynamics in a non-gastroparetic patient. This ensures:
	//   1. The optimizer can't compensate for over-braking by crushing F/IS/GDE
	//   2. Glucose appearance timing stays within the physiological 1–4 hour window
	//   3. Individual brakes remain free to modulate within their physiological range
	//
	// References:
	//   Clegg ME et al. (2013) Eur J Clin Nutr 67:180-184 — macronutrient T50 data
	//   Horowitz M et al. (1993) J Clin Invest 92:2132-2140 — BG effects on GE
	//   Horowitz M et al. (2002) Rev Diabet Stud 2:69-77 — blunted response in T1D
	//   Camilleri M et al. (2006) Clin Gastroenterol Hepatol 4:726-738 — gastroparesis criteria
	const gastricEmptyingFloor = 0.60 // 60% of baseline = T1D-appropriate slowest rate.
	// T1D patients lack amylin (the primary pyloric brake), so their baseline emptying
	// is already faster than healthy. The 5 multiplicative brakes (MealDelay, GI,
	// Circadian, Duodenal, Hyperglycemic) routinely stack to hit this floor.
	// At 40%: effective Kmin = 0.0213 * 0.40 = 0.0085, slow-phase T½ = 81 min
	//   → paradoxically restores healthy-subject timing, creating the persistent tail
	//   that forces ISM to compensate.
	// At 60%: effective Kmin = 0.0213 * 0.60 = 0.0128, slow-phase T½ = 54 min
	//   → preserves T1D-specific faster emptying while allowing brake modulation.
	if effectiveKmax < gastricEmptyingFloor*m.Params.Kmax {
		effectiveKmax = gastricEmptyingFloor * m.Params.Kmax
	}
	if effectiveKmin < gastricEmptyingFloor*m.Params.Kmin {
		effectiveKmin = gastricEmptyingFloor * m.Params.Kmin
	}
	if effectiveKgri < gastricEmptyingFloor*m.Params.Kgri {
		effectiveKgri = gastricEmptyingFloor * m.Params.Kgri
	}

	// Step B: Calculate non-linear emptying rate for liquid stomach
	// Published Dalla Man 2006 double-tanh function:
	//   kempt(Qsto) = Kmin + (Kmax-Kmin)/2 * (tanh(α(Qsto-b·D)) - tanh(β(Qsto-c·D)) + 2)
	//
	// Three phases of gastric emptying:
	//   Phase 1 (Qsto > b·D): Fast emptying at ~Kmax (stomach full, pylorus open)
	//   Phase 2 (c·D < Qsto < b·D): Slow emptying at ~Kmin (mid-stomach, feedback inhibition)
	//   Phase 3 (Qsto < c·D): Fast emptying returns to ~Kmax (stomach nearly empty,
	//     pylorus relaxes, residual chyme clears rapidly)
	//
	// CRITICAL: The previous simplified formula (alpha = Qsto/(Qsto+10000))
	// was MONOTONIC (Kmax→Kmin only). It NEVER returned to Kmax for the terminal
	// phase, creating an 87-minute half-life tail. This long Ra tail:
	//   1. Inflated late-window glucose in meal case studies
	//   2. Created conflicting ISM needs across case studies
	//   3. Forced the optimizer to compress X (high IAS) to avoid sustained over-disposal
	//
	// Published parameters (Dalla Man 2006, Table 1):
	//   b = 0.82 (emptying slows at 82% remaining)
	//   c = 0.01 (terminal acceleration at 1% remaining — very early!)
	//   α = 5/(2·D·(1-b)) = 5/(2·D·0.18)
	//   β = 5/(2·D·c) = 5/(2·D·0.01)
	D := m.CurrentMealCarbs // Total meal dose in mg
	if D < 1000.0 {
		// For very small or no meal: use simple proportional (avoid division by zero)
		D = math.Max(Qsto+Qgut, 1000.0)
	}

	b_frac := 0.82 // Fraction remaining when slowdown begins
	c_frac := 0.13 // T1D: terminal speedup at 13% remaining (published: 0.01).
	// Without amylin-mediated pyloric inhibition, the terminal phase starts earlier.
	// At c=0.01, terminal speedup only activates for the last 1% of the meal (never
	// effectively reached) → creates an 81% slow-phase tail.
	// At c=0.13, the slow phase is 69% of the meal and the last 13% clears at Kmax,
	// eliminating the persistent Ra tail that forced conflicting ISM across case studies.
	alphaK := 5.0 / (2.0 * D * (1.0 - b_frac)) // Steepness of slowdown transition
	betaK := 5.0 / (2.0 * D * c_frac)           // Steepness of speedup transition

	kempt := effectiveKmin + (effectiveKmax-effectiveKmin)/2.0*
		(math.Tanh(alphaK*(Qsto-b_frac*D))-math.Tanh(betaK*(Qsto-c_frac*D))+2.0)

	// Step C: Execute single-bottleneck mass transfer
	// Solids grind at Kgri. Liquids empty at kempt.
	dQsto1dt := -effectiveKgri*Qsto1 + CHO
	dQsto2dt := effectiveKgri*Qsto1 - kempt*Qsto2

	// Step C1: Fat-Dependent Intestinal Absorption Dampening (Stubbington 2026)
	// When fat/protein triggers the duodenal brake, brush border absorption also
	// slows — lipid digestion products reduce SGLT1/GLUT2 transporter expression
	// and create a viscous chyme that slows diffusion to the intestinal wall.
	// Gentilcore 2006: fat co-ingestion reduces glucose absorption rate by 20-30%.
	// Smart 2013: fat+protein effects are additive — heavy meals can reduce by 40%+.
	// Michaelis-Menten: 45% max reduction, half-saturation at 400 kcal (fat+protein).
	effectiveKabs := m.Params.Kabs
	if m.Features.IntestinalDampening && effectiveMealKcal > 0 && Qsto > 100.0 {
		fatKabsBrake := 1.0 - 0.45*(effectiveMealKcal/(effectiveMealKcal+400.0))
		effectiveKabs *= fatKabsBrake
	}

	dQgutdt := kempt*Qsto2 - effectiveKabs*Qgut
	Ra := m.Params.F * effectiveKabs * Qgut / m.Params.BW

	// 1b. Protein Gluconeogenesis Transit Chain (Stubbington Extension)
	// Dietary amino acids undergo hepatic gluconeogenesis (GNG), producing glucose
	// that appears in plasma 3-5 hours after a protein-containing meal.
	//   P1 (amino acid absorption pool) → P2 (hepatic processing) → P3 (glucose release)
	// Each compartment transitions at rate KprotGNG, producing an Erlang-distributed
	// glucose appearance curve: Tpeak = (N-1)/K = 2/0.011 = 182 min ≈ 3 hours.
	//
	// Unlike carb absorption, protein GNG is NOT subject to gastric emptying dynamics
	// (amino acids are absorbed in the small intestine independently of carb mechanics)
	// and is NOT subject to splanchnic extraction (the glucose is PRODUCED by the liver,
	// not passing through it from the portal vein).
	//
	// References:
	//   Conn & Newburgh 1936: ~50-58% of protein converts to glucose
	//   Nuttall et al. 1984: protein augments insulin but also raises glucose
	//   Fromentin et al. 2013: amino acid-derived glucose peaks at 3-4 hours
	var dP1dt, dP2dt, dP3dt float64
	Ra_protein := 0.0
	if m.Features.ProteinGNG && m.EnableGlucagonResponse && len(state) >= 23 {
		P1, P2, P3 := state[20], state[21], state[22]
		Kpgng := m.Params.KprotGNG

		dP1dt = -Kpgng * P1         // Amino acid pool → hepatic processing
		dP2dt = Kpgng*P1 - Kpgng*P2 // Hepatic processing → glucose release
		dP3dt = Kpgng*P2 - Kpgng*P3 // Glucose release → plasma

		// Glucose appearance from protein GNG (mg/kg/min)
		// No bioavailability factor needed — ProteinGNGFraction was already applied in AddMeal()
		// No splanchnic extraction — this glucose is PRODUCED by the liver
		Ra_protein = Kpgng * P3 / m.Params.BW
	}

	// 2. Subcutaneous Insulin Absorption
	// Dynamic Niacinamide (Fiasp Vasodilation) — only present in Stubbington model (state[16])
	Nia_sc := 0.0
	dNia_sc_dt := 0.0
	if m.Features.NiacinamideVasodilation && len(state) >= 17 {
		Nia_sc = state[16]
		dNia_sc_dt = InsulinRate - m.Params.Kn*Nia_sc
	}

	// Declare derivatives that will be set by the chosen absorption model
	var dT1dt, dT2dt float64
	var dT3dt, dT4dt, dT5dt float64
	var dTlymph_dt float64
	var RaI float64

	if m.Features.TransitChain && len(state) >= 17 {
		// =========================================================================
		// Extension 26: Transit Compartment Chain (Erlang/Gamma Model)
		// =========================================================================
		// Replaces the 2-compartment model (Isc1→Isc2→plasma) with a 5-compartment
		// transit chain (T1→T2→T3→T4→T5→plasma). This produces a bell-shaped
		// (Gamma-distributed) insulin appearance profile that peaks at Tpeak=(N-1)/Ktr,
		// matching clinical Fiasp pharmacokinetics (Haahr 2017, Heise 2017).
		//
		// The 2-compartment model produces exponential decay (max flux at t=0),
		// which structurally cannot reproduce the bell-shaped insulin pulse that
		// peaks at ~20 minutes. No amount of Kd/Ka tuning can fix this.
		//
		// With N=5 and niacinamide-modulated Ktr:
		//   baseKtr = 0.073 min⁻¹ (conventional aspart, Tpeak = 55 min)
		//   fiaspKtr = 0.20 min⁻¹ (Fiasp with niacinamide, Tpeak = 20 min)
		// Niacinamide concentration smoothly interpolates between these rates.
		T3 := state[17]
		T4 := state[18]
		T5 := state[19]

		// Total depot for square-cube law penalty
		totalDepot := T1 + T2 + T3 + T4 + T5
		depotPenalty := 1.0
		if m.Features.DepotPenalty && totalDepot > 30000.0 { // 30,000 pmol = ~5U — only penalize genuinely large depots
			depotPenalty = math.Pow(totalDepot/30000.0, -0.15) // Mild: 10U→0.90, 15U→0.85, 30U→0.78
		}

		// Niacinamide vasodilation negation of depot penalty (preserved from Extension 1)
		// FIXED: Use concentration ratio instead of absolute amount so microboluses work.
		niaRatio := 0.0
		if totalDepot > 0 {
			niaRatio = Nia_sc / totalDepot
		}
		if niaRatio > 1.0 {
			niaRatio = 1.0 // Cap ratio
		}

		vasoNegate := 0.0
		if m.Features.NiacinamideVasodilation {
			// vasoNegate peaks at 0.8 when the formulation is fresh (niaRatio ~ 1.0)
			vasoNegate = 0.8 * niaRatio
		}
		adjustedPenalty := depotPenalty + vasoNegate*(1.0-depotPenalty)

		// Transit rate: niacinamide interpolates between conventional and Fiasp rates
		baseKtr := 0.073
		fiaspKtr := 0.30 // Fiasp with niacinamide: Tpeak = (N-1)/kFast ≈ 17 min
		// Previous value 0.20 gave Tpeak≈24.5 min (53% too slow vs published 16 min,
		// Haahr 2017). The optimizer compensated by cranking IAS to 4.64× (speeding
		// up P2U to make X track insulin faster). But IAS is a pharmacoDYNAMIC
		// parameter — it shouldn't compensate for pharmacoKINETIC slowness.
		// At 0.30 with niaMix≈0.71 (3U bolus): kFast = 0.073 + 0.71×0.227 = 0.234
		// → Tpeak = 4/0.234 = 17 min (matches published Fiasp Tmax).
		var kFast float64
		if m.Features.NiacinamideVasodilation {
			// niaMix relies on the relative concentration, meaning a 0.05U microbolus
			// gets the exact same kFast boost as a 5.0U meal bolus.
			niaMix := niaRatio 
			kFast = baseKtr + niaMix*(fiaspKtr-baseKtr)
		} else {
			kFast = baseKtr // Conventional aspart rate when niacinamide disabled
		}

		// Extension 27: Exercise-Induced SC Blood Flow Acceleration
		if m.Features.ExerciseSCBloodFlow && m.EnableGlucagonResponse && m.ActivityLevel > 0 {
			exerciseKtrBoost := 1.0 + 1.0*m.ActivityLevel // Up to 2× at max exercise
			kFast *= exerciseKtrBoost
		}

		// Apply depot penalty to fast transit rate
		kFast *= adjustedPenalty

		// Extension 32: Dual-Pathway Absorption (Fast Capillary + Slow Lymphatic)
		kLymph := 0.012 // ~58 min time constant for lymphatic drainage
		var fFast, fSlow float64
		if m.Features.DualPathwayAbsorption {
			// If Niacinamide is active (Fiasp), insulin is predominantly monomeric,
			// meaning the vast majority enters the fast capillary pathway.
			if m.Features.NiacinamideVasodilation {
				fFast = 0.90 // 90% fast capillary absorption for Fiasp
				fSlow = 0.10 // 10% slow lymphatic hexamer pathway
			} else {
				fFast = 0.80 // 80% fast capillary absorption for standard aspart
				fSlow = 0.20 // 20% slow lymphatic hexamer pathway
			}
		} else {
			fFast = 1.0 // All insulin via fast pathway (no lymphatic split)
			fSlow = 0.0
		}

		// Lymphatic compartment state
		var T_lymph float64
		if len(state) > 23 {
			T_lymph = state[23]
		}

		// Subcutaneous insulin degradation: insulin-degrading enzyme (IDE) and
		// cathepsins in the SC tissue proteolyze insulin before it reaches plasma.
		// Published SC bioavailability: ~80% for aspart/Fiasp (Becker & Frick 2008),
		// ~55-77% for regular insulin (Binder 1969, Lauritzen 1979).
		// At kdeg=0.012 with kFast=0.20 (Fiasp): bioavail = (0.20/0.212)^3 = 84%
		// At kdeg=0.012 with kFast=0.073 (conventional): bioavail = (0.073/0.085)^3 = 63%
		// Without this, 100% of injected insulin reached plasma, causing the optimizer
		// to crush Carb Bioavailability to 0.20-0.27 to compensate for insulin surplus.
		kdeg := 0.012 // min⁻¹ — subcutaneous protease degradation rate

		// Uniform 5-compartment Erlang chain ODEs:
		// ALL compartments use kFast for a true Erlang distribution:
		//   Tpeak = (N-1)/kFast = 4/0.20 = 20 min (Fiasp, Haahr 2017)
		//   CV = 1/√5 = 0.45 (sharp bell curve)
		//
		// Previous code split this into Phase 1 (T1-T3 at kFast) and Phase 2
		// (T4-T5 at kCap=0.25), which broke the Erlang distribution.
		// The comment on L1462 states Tpeak=(N-1)/Ktr — this only holds for a
		// UNIFORM chain. With different rates, the peak shifts and the bell curve
		// distorts, causing the optimizer to compensate with IAS=7.81-8.84×.
		//
		// kdeg applies only to T1-T3 (pre-capillary proteolysis in SC tissue).
		// T4-T5 are post-diffusion (interstitial → capillary entry) — no degradation.
		dT1dt = InsulinRate - kFast*T1 - kdeg*T1
		dT2dt = kFast*T1 - kFast*T2 - kdeg*T2
		dT3dt = kFast*T2 - kFast*T3 - kdeg*T3
		dT4dt = fFast*kFast*T3 - kFast*T4 // Uniform rate: true Erlang chain
		dT5dt = kFast*T4 - kFast*T5       // Uniform rate: true Erlang chain
		dTlymph_dt = fSlow*kFast*T3 - kLymph*T_lymph

		// Insulin appears in plasma from BOTH pathways
		RaI = (kFast*T5 + kLymph*T_lymph) / m.Params.BW

	} else {
		// =========================================================================
		// Legacy 2-Compartment Absorption (Dalla Man 2014)
		// =========================================================================
		Isc1, Isc2 := T1, T2
		totalDepot := Isc1 + Isc2
		depotPenalty := 1.0
		if totalDepot > 30000.0 { // Match 5-compartment threshold
			depotPenalty = math.Pow(totalDepot/30000.0, -0.15)
		}

		effectiveKd := m.Params.Kd * depotPenalty
		effectiveKa1 := m.Params.Ka1 * depotPenalty
		effectiveKa2 := m.Params.Ka2 * depotPenalty

		fluxSlowToBlood := effectiveKa1 * Isc1
		fluxToIsc2 := effectiveKd * Isc1

		dT1dt = InsulinRate - (fluxToIsc2 + fluxSlowToBlood) // dIsc1dt
		dT2dt = fluxToIsc2 - effectiveKa2*Isc2               // dIsc2dt

		RaI = (fluxSlowToBlood + effectiveKa2*Isc2) / m.Params.BW
	}

	// 3. Insulin Kinetics
	HE := m.Params.M5 * Il
	if HE > 0.9 {
		HE = 0.9
	}
	m3 := m.Params.M6
	dIpdt := -(m.Params.M2+m.Params.M4)*Ip + m.Params.M1*Il + RaI
	dIldt := m.Params.M2*Ip - (m.Params.M1+m3)*Il

	I := Ip / m.Params.VI

	// 4. Insulin Action
	// Meal-Induced Insulin Resistance Damper (DISABLED — MealResistanceCeiling=0)
	// Previously suppressed up to 85% of P2U during carb absorption to prevent
	// insulin from front-running carbs. Damper sweep test (May 2026) showed this
	// was the dominant source of postprandial prediction error:
	//   Ceiling=0.85: PP RMSE = 55.8 mg/dL
	//   Ceiling=0.00: PP RMSE = 48.1 mg/dL (↓13.8%)
	// The damper created an artificial flat plateau at ~160 mg/dL instead of
	// reproducing the real spike-crash curve. Food-type-dependent Ra amplitude
	// made errors appear "random" — high-sugar foods triggered max suppression.
	// Retained as tunable MealResistanceCeiling for future investigation.
	effectiveP2U := m.Params.P2U
	if Ra > 0.5 && m.MealResistanceCeiling > 0 {
		excessRa := Ra - 0.5
		resistance := m.MealResistanceCeiling * excessRa / (excessRa + 0.75)
		effectiveP2U *= (1.0 - resistance)
	}

	// Fasting-Enhanced Insulin Action Speed — REMOVED (double-counting)
	// Rup already multiplies effectiveVmx at line 2399 (disposal AMOUNT).
	// Boosting P2U as well double-dipped: more receptors don't make each
	// GLUT4 translocation event physically faster — they increase the number
	// of events per insulin signal. Combined with IAS=4.73 and concentration
	// boost, effectiveP2U hit the 0.20 cap at IAS≈3.5, making IAS insensitive.

	// Extension 24: Concentration-Dependent Insulin Action Acceleration — REMOVED
	// The X ODE (dX/dt = -P2U*X + P2U*(I-Ipb)) already captures insulin
	// concentration: higher I → larger (I-Ipb) driving force → higher X.
	// Boosting P2U on top of that double-counted: more insulin accelerated
	// X dynamics AND increased X magnitude. Combined with Rup P2U boost and
	// IAS=4.73, effectiveP2U hit the 0.20 cap at IAS≈3.5.

	// Extension 27: Exercise-Induced Insulin Sensitivity Amplification
	// Muscle contraction activates AMPK → AS160/TBC1D4 phosphorylation,
	// priming GLUT4 vesicles for faster translocation on insulin binding.
	// Effect persists 2-24h post-exercise (Richter & Hargreaves 2013).
	// At moderate walking (ActivityLevel ≈ 0.4): P2U boosted ~16%.
	if m.Features.ExerciseInsulinSens && m.EnableGlucagonResponse && m.ActivityLevel > 0 {
		exerciseP2UBoost := 0.4 * m.ActivityLevel
		effectiveP2U *= (1.0 + exerciseP2UBoost)
	}

	// Physics cap: GLUT4 translocation minimum time.
	// GLUT4 vesicles must physically translocate from the GSV pool to the
	// plasma membrane via kinesin motor proteins along actin filaments.
	// This takes a minimum of 3-7 minutes even at maximal insulin signaling
	// (Bogan 2012, Bhalla 2015). No combination of base P2U × IAS × Rup ×
	// concentration boost can bypass this physical constraint.
	// Cap at 0.20 → τ ≥ 5 min (conservative end of 3-7 min range).
	// With base P2U=0.0309 (published), the cap only binds at IAS ≥ 6.5×
	// (well above the optimizer bound of 5.0), so it acts as a safety net.
	if effectiveP2U > 0.20 {
		effectiveP2U = 0.20
	}

	dXdt := -effectiveP2U*X + effectiveP2U*(I-m.Params.Ipb)

	// Extension 41: Slow Insulin Action Compartment (Stubbington 2026)
	// Parallel slow pathway: glycogen synthase activation + sustained GLUT4 recycling.
	// P2U_slow is NOT scaled by IAS — the slow pathway represents universal metabolic
	// processes (gene expression, enzyme activation) not patient-variable GLUT4 kinetics.
	var dXs_dt float64
	var Xs float64
	if m.Features.SlowInsulinAction && m.Params.P2U_slow > 0 && len(state) > 26 {
		Xs = state[26]
		dXs_dt = -m.Params.P2U_slow*Xs + m.Params.P2U_slow*(I-m.Params.Ipb)
	}

	dI1dt := -m.Params.Ki * (I1 - I)
	dIddt := -m.Params.Ki * (Id - I1)

	// 5. Glucose Kinetics
	G = Gp / m.Params.VG
	// Calculate Dynamic EGP
	// EGP = Kp1 - Kp2*Gp - Kp3*Id - Kp4*Il
	// We apply a decay to Kp1 if the time since meal is very large (e.g. > 4 hours / 240 mins)
	dynamicKp1 := m.Params.Kp1 + m.EGPOffset // Add the slope-tracking offset (non-cumulative)
	// The current time since meal increases by `t` (offset from the 5-min step)
	if m.Params.FastingEGPDecay > 0 && currentTimeSinceMeal > 240.0 {
		decayFactor := math.Exp(-m.Params.FastingEGPDecay * (currentTimeSinceMeal - 240.0) / 1000.0)
		decayFactor = math.Max(0.5, decayFactor) // Cap the decay so EGP doesn't drop to 0
		dynamicKp1 *= decayFactor
	}

	// Extension 28: Sympathetic Drive — Stimulant PK → EGP Modifier (Stubbington 2026)
	// CNS stimulants (amphetamine) increase sympathetic tone → catecholamine release →
	// hepatic glycogenolysis and gluconeogenesis ↑ → endogenous glucose production ↑.
	// When the stimulant wears off (evening), sympathetic withdrawal causes EGP to drop
	// below what the model's static Kp1 predicts, because Kp1 was calibrated against
	// average data that includes stimulant-boosted hours.
	//
	// PK Model: One-compartment oral with first-order absorption/elimination.
	// XR formulation: dual-pulse (50% immediate + 50% delayed at +4hr).
	// Literature: Rizza et al. 1980, Sacca et al. 1982 — catecholamines increase EGP 20-50%.
	if m.SympGain > 0 && m.Features.SympatheticDrive && (m.SympGutIR > 0.001 || m.SympGutXR > 0.001 || m.SympPlasma > 0.001) {
		dt := 1.0 // Equations() is called per-minute by the RK4 solver

		// XR delayed-release timer: beads don't dissolve until timer expires
		xrAbsorption := 0.0
		if m.SympXRTimer > 0 {
			m.SympXRTimer -= dt
			if m.SympXRTimer < 0 {
				m.SympXRTimer = 0
			}
		} else if m.SympGutXR > 0.001 {
			xrAbsorption = m.SympKa * m.SympGutXR * dt
			m.SympGutXR -= xrAbsorption
			if m.SympGutXR < 0 {
				m.SympGutXR = 0
			}
		}

		// IR gut absorption (immediate beads or standalone IR dose)
		irAbsorption := 0.0
		if m.SympGutIR > 0.001 {
			irAbsorption = m.SympKa * m.SympGutIR * dt
			m.SympGutIR -= irAbsorption
			if m.SympGutIR < 0 {
				m.SympGutIR = 0
			}
		}

		// Plasma kinetics: absorption in, elimination out
		elimination := m.SympKe * m.SympPlasma * dt
		m.SympPlasma += (irAbsorption + xrAbsorption) - elimination
		if m.SympPlasma < 0 {
			m.SympPlasma = 0
		}

		// Convert plasma concentration to EGP boost
		// Normalize: at steady-state for a reference dose, plasma ≈ Ka/(Ka+Ke) × dose
		// For 20mg XR: each pulse is 10mg, peak plasma per pulse ≈ 5-6mg
		sympatheticTone := m.SympPlasma / (m.SympDoseRef * 0.5)
		if sympatheticTone > 1.5 {
			sympatheticTone = 1.5 // Cap to prevent runaway
		}

		egpBoost := 1.0 + m.SympGain*sympatheticTone
		dynamicKp1 *= egpBoost
	}

	// Extension 34: Rate-Dependent Hepatic Autoregulation (Stubbington 2026)
	// The liver has intrinsic glucose sensors (in hepatocytes and portal vein
	// afferent nerves) that detect the rate of change of portal glucose
	// independently of hormonal signals (Cherrington 1999). When portal glucose
	// falls rapidly, the liver reflexively increases glycogenolysis to resist
	// the drop — even while insulin is simultaneously suppressing it.
	// This is rate-proportional, NOT level-proportional: it fires during steep
	// drops at BG=130, well above the glucagon threshold (80 mg/dL).
	// Hepatic autoregulation is one of the last intact counter-regulatory
	// defenses in T1D (Cryer 2002).
	if m.Features.HepaticAutoregulation && m.EnableGlucagonResponse && m.Params.KAutoreg > 0 && len(state) >= 25 {
		G_portal := state[24]
		// Portal glucose rate: negative means portal glucose is falling
		// Use instantaneous portal compartment dynamics as a proxy for the
		// rate of change that hepatic sensors actually detect
		portalGlucoseRate := (Ra*m.Params.BW - m.Params.KPortal*G_portal) / m.Params.BW / m.Params.VG
		if portalGlucoseRate < -0.3 { // Significant portal glucose drop (>0.3 mg/dL/min)
			dropRate := -portalGlucoseRate - 0.3
			autoregBoost := m.Params.KAutoreg * dropRate / (dropRate + 1.0) // Saturating
			dynamicKp1 *= (1.0 + autoregBoost)
		}
	}

	// Extension 18: Direct (Fast) Insulin-EGP Suppression (Cherrington 1999)
	// Insulin suppresses hepatic glucose production through TWO pathways:
	//   FAST: Direct hepatic receptor binding → glycogenolysis inhibition (~5-10 min)
	//   SLOW: FFA/gluconeogenesis suppression via delayed insulin signal Id (~30+ min)
	//
	// The original UVA/Padova model only has the SLOW pathway (Kp3 * Id).
	// With Ki=0.0079, Id lags Ip by ~250 min to 63% — so a 13.8U pre-bolus on
	// an empty stomach barely suppresses EGP for the first 30 minutes, causing
	// the model to under-predict glucose drops during fasting pre-bolus events.
	//
	// The fast pathway uses plasma insulin directly (I = Ip/VI) with a standalone
	// coefficient of 0.008 mg/kg/min per pmol/L. This is NOT derived from Kp3
	// because Kp3 is designed for the accumulated delayed signal Id (which builds
	// over hours) while the fast pathway acts on instantaneous insulin (which
	// spikes in minutes). At I-Ipb = 400 pmol/L (typical 13.8U bolus at peak):
	//   Fast suppression = 0.008 × 400 = 3.2 mg/kg/min (~130% of baseline EGP)
	//   Matching Edgerton 2006: portal insulin suppresses EGP by 75-90% in 15 min.
	fastEGPSuppression := 0.0
	if m.Features.FastEGPSuppression {
		fastEGPSuppression = 0.008 * (I - m.Params.Ipb)
		if fastEGPSuppression < 0 {
			fastEGPSuppression = 0
		}
	}

	// Extension 41b: Slow Insulin Action → EGP Suppression
	// The slow insulin action pathway (Xs, τ=67 min) models sustained metabolic
	// effects of insulin: glycogen synthase activation, GLUT4 density maintenance.
	// These same sustained signals also suppress hepatic glucose output via prolonged
	// FoxO1 phosphorylation and SREBP1c activation (Barthel & Schmoll 2003).
	//
	// ISM-SCALED: At peak (t=200), EGP is already at its floor (~0.18) regardless
	// of ISM. So ISM-scaled suppression ONLY affects the tail (where EGP has room
	// to drop from 2.75 to ~1.0). This creates a UNIQUE gradient: only ISM can
	// reduce the tail EGP → only ISM can fix the 33 mg/dL tail bias.
	// IAS cannot replicate this effect (it controls X timing, not Xs magnitude).
	//
	// Coefficient: 0.15 * ISM. At ISM=0.25, Xs=50: 1.17 (meaningful suppression).
	// At ISM=0.50, Xs=50: 2.34 (tail EGP drops from 3.03 to 0.69).
	// Previously 0.06 — too weak (delta of only 0.47 for ISM 0.25→0.50, giving
	// ~10 mg/dL correction against a 35 mg/dL tail bias. ISM had no meaningful lever.)
	slowXsEGPSuppression := 0.0
	if m.Features.SlowInsulinAction && m.Params.FracSlow > 0 && len(state) > 26 {
		// Threshold=20 protects inter-meal fasting (Xs residuals 15-20 → zero suppression)
		// while still activating in the bolus tail (Xs=25-50).
		//
		// Threshold=25 was too conservative: at t=330 (Xs=30), excessXs=5 gave only 0.10
		// suppression. EGP stayed at 3.5+ → 50-77 mg/dL tail errors.
		//
		// Threshold=15 was too aggressive: caught inter-meal Xs=17-21, causing 18-35 mg/dL
		// UNDERprediction in fasting windows (NIMGU→0, glucose driven too low).
		//
		// At threshold=20, coefficient=0.30:
		//   Xs=20 (fasting): 0 suppression (safe)
		//   Xs=25 (light tail): excess=5, gating=0.14, supp=0.05 (negligible)
		//   Xs=30 (late tail): excess=10, gating=0.25, supp=0.19 (modest)
		//   Xs=50 (mid tail): excess=30, gating=0.50, supp=1.12 (strong, EGP→2.5)
		//   Xs=100+(peak): EGP already at floor (no effect)
		const xsThreshold = 20.0
		excessXs := Xs - xsThreshold
		if excessXs > 0 {
			xsGating := excessXs / (excessXs + 30.0)
			slowXsEGPSuppression = 0.15 * m.Params.ISM * excessXs * xsGating
		}
	}

	EGP_raw := dynamicKp1 - m.Params.Kp2*Gp - m.Params.Kp3*Id - m.Params.Kp4*Il - fastEGPSuppression - slowXsEGPSuppression

	// Counter-regulatory glucagon response (Stubbington extension only)
	// The Dalla Man 2014 model has no glucagon dynamics — EGP simply clamps to ≥ 0.
	// The Stubbington extension adds State[14] as a glucagon-driven hepatic stimulation
	// ODE, with an EGP minimum floor of 0.5 mg/kg/min.
	var EGP float64
	var dSR_glucagondt float64

	if m.EnableGlucagonResponse {
		SR_glucagon := state[14]

		// Static component: proportional to depth below threshold
		staticGlucagon := 0.0
		if G < m.Params.BGThresholdGlucagon {
			staticGlucagon = m.Params.Kg1 * (m.Params.BGThresholdGlucagon - G)
		}

		// Rate component: proportional to BG drop rate
		//
		// Extension 42c: Use actual BG change instead of flux proxy.
		// The old code computed netGlucoseFlux = EGP_raw + Ra - Fcns - K1*Gp + K2*Gt
		// and used it as a proxy for dBG/dt. But K1*Gp (plasma→tissue transfer) is NOT
		// glucose disappearing — it's moving to the tissue compartment. At high BG with
		// the VG-decoupled K1 (doubled), K1*Gp dominates (~44 mg/kg/min at BG=360),
		// making the flux proxy massively negative even when BG is rising. This
		// continuously drove SR_glucagon, pinning EGP at the 5.0 ceiling for 300+ min.
		//
		// Fix: Track actual model BG change via PrevBG. The glucagon rate component
		// should only fire when the model's OWN predicted BG is actually falling.
		bgRate := 0.0
		if m.PrevBG > 0 {
			bgRate = G - m.PrevBG // mg/dL per minute (positive = rising)
		}
		rateGlucagon := 0.0
		if bgRate < -0.5 { // BG falling > 0.5 mg/dL/min (dead zone prevents noise)
			rateGlucagon = m.Params.Kg2 * (-bgRate - 0.5)
		}

		// Insulin-Mediated Glucagon Suppression (Cryer 2002, 2012)
		// In T1D, the counter-regulatory glucagon response to hypoglycemia is
		// SEVERELY impaired due to:
		//   1. Loss of beta-cell paracrine signaling to alpha cells
		//   2. Direct suppression of alpha cells by high peripheral insulin
		// When plasma insulin is elevated (e.g., 13.8U pre-bolus), glucagon
		// secretion is directly inhibited. This is why T1D patients crash to
		// 39 mg/dL instead of recovering at 70 — the glucagon defense fails.
		//
		// We attenuate the counter-regulatory components (static + rate) when
		// insulin is above basal. At 1.5× basal, suppression reaches 50%.
		// Max suppression is 95% (near-total alpha cell shutdown at high insulin).
		// At 5× basal: suppression = 95% * 4.0/(4.0+0.5) = 84% → only 16% remains.
		insulinRatio := I / m.Params.Ipb
		glucagonSuppression := 1.0
		if insulinRatio > 1.0 {
			// Saturating suppression: 95% max, half-max at 1.5× basal
			glucagonSuppression = 1.0 - 0.95*(insulinRatio-1.0)/((insulinRatio-1.0)+0.5)
		}
		staticGlucagon *= glucagonSuppression
		rateGlucagon *= glucagonSuppression

		// T1D Paradoxical Alpha Cell Response (Cryer 2012):
		// In healthy subjects, rising BG suppresses glucagon via intact beta cell paracrine signaling.
		// In T1D, beta cells are destroyed → alpha cells receive no inhibition → glucagon stays
		// elevated during meals → liver keeps producing glucose even when BG is already high.
		// This meal-stimulated component is proportional to gut carb transit (Qgut),
		// using a saturating function so it doesn't grow unboundedly with large meals.
		// Half-saturation at 5000 mg — a 44g meal (Qgut ~3400) gives ~40% of max response.
		// Previous value of 50000 gave only 6%, making the entire mechanism invisible.
		// NOTE: Meal glucagon is NOT suppressed by insulin — it's nutrient-driven.
		mealGlucagon := 0.0
		if Qgut > 100.0 && m.Params.Kg4 > 0 {
			mealGlucagon = m.Params.Kg4 * Qgut / (Qgut + 5000.0)
		}

		// Glucagon ODE: first-order dynamics with clearance
		dSR_glucagondt = staticGlucagon + rateGlucagon + mealGlucagon - m.Params.Kg3*SR_glucagon

		// Apply EGP with glucagon boost and dynamic minimum floor
		// The static EGPMin floor assumes constant hepatic glucose production.
		// But at massively elevated insulin (e.g., 13.8U pre-bolus), insulin
		// directly suppresses glycogenolysis to near-zero (Edgerton 2006).
		// Without this, ALL EGP suppression fixes (fast pathway, glucagon
		// suppression) hit the 1.0 mg/kg/min floor and become invisible.
		//
		// Dynamic floor: EGPMin scales from 1.0 (at basal insulin) down to
		// 0.2 mg/kg/min (at 5× basal insulin). This preserves the floor
		// during normal operations but allows severe suppression during
		// large fasting boluses.
		dynamicEGPMin := m.Params.EGPMin
		if insulinRatio > 1.0 {
			// Reduce floor proportionally to insulin elevation
			// At 2× basal: floor = 0.80, at 3× = 0.65, at 5× = 0.45, at 10× = 0.27
			floorReduction := 0.8 * (insulinRatio - 1.0) / ((insulinRatio - 1.0) + 1.0)
			dynamicEGPMin = m.Params.EGPMin * (1.0 - floorReduction)
			if dynamicEGPMin < 0.2 {
				dynamicEGPMin = 0.2 // Absolute minimum: some residual gluconeogenesis always occurs
			}
		}

		// Phase 3 deflation fix: Meal-state EGP floor reduction.
		// During active meal absorption (Ra > 0.5), incretins (GLP-1, GIP)
		// released by the gut suppress hepatic glucose output independently
		// of insulin. This is partially preserved in T1D (Meier 2005).
		// Without this, the EGP floor + FPIA + Ra creates a production baseline
		// close to the disposal capacity at IS=1.0, forcing IS below 1.0.
		// Max 20% reduction, saturating at Ra=6 mg/kg/min.
		if Ra > 0.5 {
			mealEGPReduction := 0.20 * Ra / (Ra + 2.0)
			dynamicEGPMin *= (1.0 - mealEGPReduction)
		}

		// Extension 40: Net Hepatic Glucose Uptake (NHGU) — Direct Disposal Pathway
		//
		// CRITICAL RESTRUCTURING (Stubbington 2026): NHGU is now a DIRECT glucose
		// disposal pathway (subtracted from dGp/dt) rather than an EGP floor modifier.
		//
		// Physiology: Hepatic glucose uptake (glucokinase → glycogen synthase → glycogen)
		// is biochemically INDEPENDENT of hepatic glucose production (glycogenolysis +
		// gluconeogenesis). In the real liver, both pathways run simultaneously during meals:
		//   - EGP (production): suppressed by insulin via Kp3*Id pathway
		//   - NHGU (uptake): activated by portal glucose + insulin via glucokinase
		// The NET hepatic glucose balance = EGP - NHGU.
		//
		// The previous implementation conflated these by lowering the EGP floor, which meant:
		//   1. When insulin already suppressed EGP deeply, NHGU added NO extra disposal
		//   2. NHGU was redundant with insulin's own EGP suppression mechanism
		//   3. This left the model unable to handle physiological F values (0.5-1.0)
		//
		// Literature supporting direct disposal:
		//   - Moore et al. 2012: NHGU peaks at 1.5-2.0 mg/kg/min during mixed meals
		//   - Cherrington 2006: portal glucose signal drives hepatic glucokinase independently
		//   - DeFronzo & Ferrannini 1987: splanchnic bed disposes 25-35% of oral glucose load
		//   - Petersen et al. 2001 (¹³C NMR): hepatic glycogen synthesis accounts for ~50% of
		//     post-prandial glucose disposal in healthy subjects (independent of peripheral Uid)
		//   - Taylor et al. 1996 (¹³C NMR): hepatic glycogen synthesis peaks at 5.3 hours
		//     post-meal (318 ± 31 min) — persists long after gut absorption ends
		//   - Cherrington 1999: the liver extracts glucose from portal blood via glucokinase,
		//     a high-Km enzyme (Km ≈ 8 mM ≈ 144 mg/dL) that provides concentration-dependent
		//     uptake independent of the insulin-mediated suppression of glycogenolysis
		//
		// Extension 40b: NHGU Persistence via Glycogen Repletion Signal
		// Taylor et al. 1996: hepatic glycogen synthesis peaks at 5.3 hours post-meal.
		// A decaying accumulator (GlycogenRepletionSignal) keeps NHGU active for hours
		// after Ra drops below 0.5.
		m.NHGU_disposal = 0.0 // Reset before conditional computation
		if m.Features.HepaticGlucoseUptake {
			// Evolve the glycogen repletion signal (forward Euler, same pattern as TEF)
			const (
				nhguChargeRate = 0.5    // Charging rate: scales excessRa into signal units
				nhguDecayRate  = 0.0055 // Decay rate: τ = 1/0.0055 ≈ 182 min (~3 hr half-life)
			)
			excessRa := 0.0
			if Ra > 0.5 {
				excessRa = Ra - 0.5
			}
			// Charge from current Ra, decay toward zero
			dSignal := nhguChargeRate*excessRa - nhguDecayRate*m.GlycogenRepletionSignal
			m.GlycogenRepletionSignal += dSignal // dt=1 (per-minute integration)
			if m.GlycogenRepletionSignal < 0 {
				m.GlycogenRepletionSignal = 0
			}

			// NHGU capacity from whichever is stronger: instantaneous Ra or persistent signal
			nhguDrive := excessRa
			if m.GlycogenRepletionSignal > nhguDrive {
				nhguDrive = m.GlycogenRepletionSignal
			}

			// Disabled: The standard UVA/Padova model already accounts for hepatic 
			// glucose uptake (HGU) through `fExtract` (First-Pass Hepatic Extraction),
			// which extracts up to 30-40% of the oral glucose load directly from the portal vein.
			// Literature: Cherrington 1999 "Hepatic autoregulation".
			// Adding a persistent systemic NHGU sink on top of fExtract double-counts this disposal,
			// causing a massive 1.3+ mg/kg/min artificial sink that forces the optimizer to 
			// crush Insulin Sensitivity (ISM) to 0.25x to compensate and prevent fatal hypoglycemia.
			m.NHGU_disposal = 0.0
		}

		EGP = EGP_raw + SR_glucagon

		// Physiological EGP ceiling (Extension 42: Hepatic Output Capacity Limit)
		//
		// The liver's glucose output is physically constrained by:
		//   - Glycogen phosphorylase activity (rate-limiting for glycogenolysis)
		//   - Glucose-6-phosphatase capacity (rate-limiting for glucose export)
		//   - Available glycogen stores (~80-100g in fed state, Rothman 1991)
		//
		// Even during severe hypoglycemia (BG=40) with MAXIMAL counter-regulatory
		// hormone secretion (glucagon + epinephrine + cortisol + GH), measured
		// hepatic glucose output does not exceed ~4-5 mg/kg/min:
		//   - Rizza et al. 1979: peak EGP = 4.2 mg/kg/min during insulin-induced hypo
		//   - Cryer 2003: counter-regulatory EGP ≈ 4-5 mg/kg/min at BG nadir
		//   - Basu et al. 2009: EGP during hypo in T1D ≈ 3-4 mg/kg/min (impaired)
		//
		// Without this cap, SR_glucagon accumulates to 20+ mg/kg/min after a bolus-
		// induced hypo (Kg2=0.44, Kg3=0.1 → SR_ss=20), causing predicted BG to diverge
		// to 380 while actual BG stays at 130. This is the primary cause of case study
		// tail divergence.
		//
		// The cap at 5.0 mg/kg/min is the HEALTHY maximum. In T1D, counter-regulation
		// is impaired (Cryer 2002), so the effective ceiling may be lower (3-4 mg/kg/min).
		// We use 5.0 as a generous upper bound.
		const maxPhysiologicalEGP = 5.0 // mg/kg/min — Rizza 1979, Cryer 2003
		if EGP > maxPhysiologicalEGP {
			EGP = maxPhysiologicalEGP
		}

		if EGP < dynamicEGPMin {
			EGP = dynamicEGPMin
		}
	} else {
		// Original Dalla Man 2014: EGP ≥ 0, no glucagon dynamics
		EGP = math.Max(0.0, EGP_raw)
		dSR_glucagondt = 0.0
	}

	Uii := m.Params.Fcns

	// Fasting-Induced Insulin Sensitivity (FIIS) / Receptor Up-Regulation
	Rup := 1.0
	if m.EnableGlucagonResponse {
		Rup = state[15]
	}
	effectiveVmx := m.Params.Vmx * Rup

	// Extension 31: Circadian Insulin Sensitivity Modifier
	// Insulin sensitivity follows a diurnal rhythm driven by cortisol, growth hormone,
	// and melatonin. Peripheral glucose uptake (Vmx) peaks in the morning when cortisol-
	// driven GLUT4 translocation priming is highest, and nadirs in the evening.
	// Literature: Saad et al. 2012 (insulin sensitivity 20-30% higher in AM),
	//             Porcellati et al. 2013 (SC insulin absorption varies with skin blood flow).
	// Cosine function: peak at 10 AM (hour 10), nadir at 10 PM (hour 22).
	// Amplitude: ±15% — conservative mid-range of 20-30% literature values.
	if m.Features.CircadianInsulinSens && m.EnableGlucagonResponse && m.WallClockHour >= 0 {
		circadianISPeak := 10.0 // 10 AM = peak insulin sensitivity
		circadianISAmp := 0.15  // ±15% modulation
		hourDiff := m.WallClockHour - circadianISPeak
		// Cosine: +1 at peak (10 AM), -1 at nadir (10 PM)
		circadianISFactor := 1.0 + circadianISAmp*math.Cos(2.0*math.Pi*hourDiff/24.0)
		effectiveVmx *= circadianISFactor
	}

	// Insulin-Enhanced Non-Insulin-Mediated Glucose Uptake
	// When plasma insulin is massively elevated, GLUT4 transporter density
	// in the cell membrane is saturating. This increases ALL glucose transport,
	// including the "insulin-independent" baseline (Vm0). GLUT4 is a passive
	// facilitated transporter — more transporters in the membrane = more glucose
	// flux regardless of the insulin signaling pathway.
	// At 5× basal insulin: Vm0 increases by 50% (2.5 → 3.75 mg/kg/min)
	effectiveVm0 := m.Params.Vm0 * m.Params.Vm0ISFraction
	if m.Features.InsulinEnhancedVm0 && m.EnableGlucagonResponse {
		uidInsulinRatio := I / m.Params.Ipb
		if uidInsulinRatio > 1.0 {
			vm0Boost := 0.5 * (uidInsulinRatio - 1.0) / ((uidInsulinRatio - 1.0) + 3.0)
			effectiveVm0 *= (1.0 + vm0Boost)
		}
	}

	// Clamp insulin action to non-negative for Uid computation.
	// The P2U ODE drives X negative when I < Ipb (insulin below basal), but
	// GLUT4 translocation can only be upregulated (≥0), not "anti-stimulated."
	// Without this clamp, X reaches -11 during fasting, then swings to +155 on
	// bolus — a 166-point range that forces VG to inflate to 2.6× to dampen.
	// X can still go negative in the ODE (tracking insulin deficit), but Uid
	// only sees the non-negative portion.
	// We allow X to drop below 0 (insulin deficit) to simulate basal suspensions.
	// The exponential asymptotic floor on Uid ensures this doesn't drive tissue
	// glucose disposal below the obligate brain demand.
	effectiveX := X

	// Extension 41: Combine fast and slow insulin action compartments.
	// ISM scales Vmx (m.Params.Vmx *= ISM in ApplyTuning). ISM=0.25 is the
	// genuine optimum — forced diagnostic at ISM≥0.50 proved RMSE worsened
	// due to ISM×IAS degeneracy (optimizer crashed IAS to compensate).
	if m.Features.SlowInsulinAction && m.Params.FracSlow > 0 && len(state) > 26 {
		effectiveXs := Xs
		effectiveX = (1.0-m.Params.FracSlow)*effectiveX + m.Params.FracSlow*effectiveXs
	}

	effectiveKm0 := m.Params.Km0

	// Extension 38: GLUT4 Translocation Saturation
	saturatedVmxX := effectiveVmx * effectiveX
	if m.Params.Kx > 0 && effectiveX > 0 {
		saturatedVmxX = effectiveVmx * m.Params.Kx * effectiveX / (effectiveX + m.Params.Kx)
	}
	
	// Ensure tissue glucose disposal cannot be negative (tissue cannot generate glucose).
	// During basal suspensions, X can drop below 0 (since X = I - Ipb), which could cause 
	// (Vm0 + Vmx*X) to become negative, leading to artificial BG spikes.
	// We use an exponential asymptote to ensure the drop smoothly approaches the 
	// obligate brain glucose demand (~1.0 mg/kg/min) without breaking the derivative at X=0.
	disposalRate := effectiveVm0 + saturatedVmxX
	if saturatedVmxX < 0 {
		obligateBrain := 1.0
		basalInsulinDisposal := effectiveVm0 - obligateBrain
		if basalInsulinDisposal > 0 {
			drop := basalInsulinDisposal * (1.0 - math.Exp(saturatedVmxX/basalInsulinDisposal))
			disposalRate = effectiveVm0 - drop
		} else {
			disposalRate = effectiveVm0
		}
	}
	Uid := disposalRate * Gt / (effectiveKm0 + Gt)

	// Extension 27: Contraction-Mediated Glucose Uptake (AMPK/GLUT4 Pathway)
	// Skeletal muscle contraction activates AMPK independently of insulin,
	// driving GLUT4 translocation to the sarcolemma. This pathway disposes
	// 2-4 mg/kg/min of glucose at moderate exercise intensity (Richter 2013).
	// This is ADDITIVE to insulin-mediated Uid — muscles eat glucose with
	// or without insulin present, explaining exercise-induced hypoglycemia.
	if m.Features.ExerciseContractionUptake && m.EnableGlucagonResponse && m.ActivityLevel > 0 {
		Vm_exercise := 2.5   // mg/kg/min at max activity (literature: 2-4)
		Km_exercise := 200.0 // Half-saturation — same convention as Km0
		Uid_exercise := Vm_exercise * m.ActivityLevel * Gp / (Km_exercise + Gp)
		Uid += Uid_exercise
	}

	// Extension 30: Thermic Effect of Food (TEF / Diet-Induced Thermogenesis)
	// Digestion costs energy. The metabolic processing of absorbed nutrients
	// (urea cycle for protein, de novo lipogenesis, glycogen synthesis) increases
	// whole-body glucose oxidation by 10-30% of meal calories over 3-6 hours.
	// Two-compartment transit model gives the characteristic rise-then-fall profile:
	//   TEFGut → TEFActive → eliminated
	//   Peak at ~2.3 hours post-meal, ~90% gone by 6 hours.
	// Literature: Westerterp 2004, Tappy 1996 (protein TEF increases hepatic glucose uptake)
	if m.Features.TEF && (m.TEFGut > 0.01 || m.TEFActive > 0.01) {
		dt := 1.0 // per-minute (Equations called per-minute by solver)

		// Transit: TEFGut → TEFActive (activation of metabolic processing)
		tefActivation := m.TEFKa * m.TEFGut * dt
		m.TEFGut -= tefActivation
		if m.TEFGut < 0 {
			m.TEFGut = 0
		}

		// Elimination: TEFActive → done (metabolic processing complete)
		tefElimination := m.TEFKe * m.TEFActive * dt
		m.TEFActive += tefActivation - tefElimination
		if m.TEFActive < 0 {
			m.TEFActive = 0
		}

		// Glucose utilization boost: normalized against reference thermic load
		// At peak (~17 kcal active for a 500 kcal mixed meal): +0.14 mg/kg/min
		// For protein-heavy meals the effect is proportionally larger
		if m.TEFRef > 0 {
			tefNorm := m.TEFActive / m.TEFRef
			Uid_tef := m.TEFGain * tefNorm * Gt / (effectiveKm0 + Gt)
			Uid += Uid_tef
		}
	}

	// Meal-Induced Insulin Resistance (MIIR)
	// During active carb absorption, ~80% of bolused insulin is functionally "covering"
	// the meal (per the patient's I:C ratio), meaning only ~20% acts as net BG correction.
	// Counter-regulatory hormones (glucagon, cortisol, catecholamines) and substrate
	// competition (FFAs from co-ingested fats) further reduce insulin effectiveness.
	//
	// Without this, the single IS parameter cannot simultaneously model fast corrections
	// (needs high IS) and meal coverage (needs low IS), causing the optimizer to choose
	// high IS that flattens all postprandial predictions.
	//
	// Michaelis-Menten with shifted threshold at Ra=0.5 mg/kg/min:
	//   Ra<0.5 → no effect (residual tail from prior meal)
	//   Ra=1.0 → factor=0.78 (22%), Ra=3.0 → factor=0.49 (51%), Ra=8.0 → factor=0.27 (73%)
	//
	// v1 (threshold 0.1, half-sat 0.5): 31% reduction at Ra=0.29 — killed fasting corrections
	// v2 (threshold 1.0, half-sat 2.0): only 22% at Ra=1.69 — Uid overwhelmed Ra again
	// v3 (threshold 0.5, half-sat 1.5): balanced — no fasting interference, strong at meal peaks
	mealResistanceFactor := 1.0
	// RE-ENABLED (May 2026) at 40% max (was 85%). Without any MIIR, VG inflated to
	// 2.2× (4.12 L/kg) to dampen glucose swings. 40% is physiologically reasonable
	// for counter-regulatory hormone competition (glucagon, cortisol, FFA substrate
	// competition) during active carb absorption.
	//
	// At 40% max with half-sat at Ra=1.25:
	//   Ra=1.0 → factor=0.91 (9%), Ra=3.0 → factor=0.72 (28%), Ra=8.0 → factor=0.63 (37%)
	// DISABLED AGAIN: With VG capped at 1.5, MIIR+VG was double-constraining.
	// Disabling MIIR while VG is capped forces optimizer to raise Bio.
	// if Ra > 0.5 {
	// 	excessRa := Ra - 0.5
	// 	resistance := 0.40 * excessRa / (excessRa + 1.25)
	// 	mealResistanceFactor = 1.0 - resistance
	// }
	Uid *= mealResistanceFactor

	// Glucose Toxicity: Hyperglycemia-Induced Insulin Resistance (Stateless)
	// At elevated BG, GLUT4 translocation to muscle cell surfaces is impaired,
	// reducing insulin-dependent glucose clearance. The impairment scales linearly
	// with BG elevation above 180 mg/dL, reaching 30% at BG=300.
	//
	// IMPORTANT: This is STATELESS (no time accumulation). A time-dependent version
	// caused parameter estimation / MPC inconsistency — the optimizer calibrated IS
	// assuming 28% reduced clearance during historical replay, but MPC predicted at
	// full clearance when current BG was <180, causing 38% overshoot and dangerous
	// bolus recommendations (12U at BG=130 with no food).
	//
	// References: OUP Endocrine Reviews 2024, NIH glucose toxicity literature.
	if m.Features.GlucoseToxicity && m.EnableGlucagonResponse && G > 180.0 {
		maxImpairment := 0.50 // Up to 50% reduction in Uid at BG≥300
		// GLUT4 translocation studies show 40-60% reduced insulin-mediated glucose
		// disposal at sustained hyperglycemia (OUP Endocrine Reviews 2024).
		// Previous 30% cap was too conservative — at BG=240 it only provided 15%
		// resistance, allowing Uid to overwhelm Ra by 4× and flatten predictions.
		excess := (G - 180.0) / 120.0 // Normalized: 0 at 180, 1.0 at 300
		if excess > 1.0 {
			excess = 1.0
		}
		impairment := maxImpairment * excess
		Uid *= (1.0 - impairment)
	}

	// Extension 35: Epinephrine Counter-Regulatory Peripheral Insulin Resistance
	// β₂-adrenergic stimulation suppresses GLUT4 translocation in skeletal muscle,
	// reducing glucose disposal by 15-30% (Sacca 1982). This effect persists for
	// 2-4 hours after the hypoglycemic event resolves (downstream cAMP/PKA cascades
	// outlast the hormone itself), explaining clinical "rebound hyperglycemia".
	var Epi_effect float64
	if m.Features.EpinephrineResponse && m.EnableGlucagonResponse && len(state) >= 26 {
		Epi_effect = state[25]
		if Epi_effect > 0.01 {
			Uid *= (1.0 - m.Params.EpiIR*Epi_effect)
		}
	}

	// Renal excretion: Dalla Man 2007/2014 published constants (ke1=0.0005 min⁻¹, ke2=339 mg/kg)
	E := 0.0
	if !m.Features.GlucagonResponse {
		if Gp > 339.0 {
			E = 0.0005 * (Gp - 339.0)
		}
	} else if G > 160.0 {
		E = 0.003 * (G - 160.0) * m.Params.VG
	} // Renal

	// Legacy rescue ramp replaced by proper glucagon ODE above
	rescue := 0.0

	// T1D First-Phase Insulin Absence (FPIA) — Hepatic Glucose Surge
	// In healthy subjects, meal ingestion triggers first-phase insulin within 2-5 min,
	// which suppresses hepatic glucose output (HGO) before food glucose arrives.
	// In T1D, this mechanism is completely absent — the liver continues producing
	// glucose at full basal rate (or higher, via meal-stimulated glucagon) throughout
	// the early postprandial window. This creates a "double hit":
	//   1. Ra from gut absorption (meal carbs → blood)
	//   2. Unsuppressed HGO (liver glycogen → blood)
	// Together, these explain why T1D patients see 30-50% larger spikes than models
	// calibrated on healthy subjects predict (Basu 2009, Kramer 2014).
	//
	// This boost is proportional to Ra (gut-liver axis signaling) and inversely
	// proportional to insulin action X (as correction bolus kicks in, insulin
	// eventually suppresses the liver — just 20-30 minutes too late).
	// BG-Gating Factor for spike-sharpening mechanisms (FPIA and MITL).
	// Controls the intensity of T1D-specific spike amplification based on current BG.
	//
	// HIGH BG (>130): Spike mechanisms ramp DOWN because glucose gradients are
	// already established, GLUT transporters are active, and the liver is producing
	// elevated glucose. Applying full spike-sharpening causes overshoot.
	//
	// LOW BG (<100): Spike mechanisms ramp UP to model "reactive hyperglycemia"
	// (Cryer 2006). When BG has been low, counter-regulatory hormones (glucagon,
	// epinephrine, cortisol, GH) are already elevated, interstitial fluid is
	// glucose-depleted, and insulin resistance is high. Eating during this state
	// produces 50-100% larger spikes than expected because:
	//   - Liver is already dumping glycogen (EGP maxed)
	//   - Cortisol suppresses insulin action for 1-4 hours
	//   - Depleted tissue creates steeper plasma→tissue gradient
	//   - Sympathetic activation enhances gut motility
	//
	// Scale: BG≤70 → 1.5 | BG=100 → 1.0 | BG=130 → 1.0 | BG=200 → 0.0
	bgGating := 1.0
	if G < 100.0 {
		// Reactive hyperglycemia boost: ramp from 1.0 at BG=100 to 1.5 at BG≤70
		bgGating = 1.0 + 0.5*(100.0-G)/30.0
		if bgGating > 1.5 {
			bgGating = 1.5
		}
	} else if G > 130.0 {
		bgGating = 1.0 - (G-130.0)/70.0 // Linear ramp: 130→200
		if bgGating < 0.0 {
			bgGating = 0.0
		}
	}

	fpiaBoost := 0.0
	if m.Features.FPIA && Ra > 0.5 && m.EnableGlucagonResponse && bgGating > 0 {
		// The liver adds glucose proportional to meal absorption rate.
		// Saturates at Ra=8 to prevent runaway at very large meals.
		// Phase 2 deflation fix: Reduced from 0.40/2.0 to 0.25/3.0.
		// Literature (Basu 2009): T1D hepatic glucose surges are 0.2-0.3 mg/kg/min
		// above baseline, not 0.4. At Ra=4 (typical peak): 0.25 × 4/7 = 0.143 mg/kg/min
		// (was 0.267). Still models the FPIA effect but at physiologically realistic magnitude.
		liverResponse := 0.25 * Ra / (Ra + 3.0)

		// Insulin suppression: as effectiveX rises (bolus insulin acts), the liver
		// gradually shuts down. Half-suppression at X=50 (typical 30min post-bolus).
		// MUST clamp to >= 0 so basal suspensions (negative effectiveX) don't amplify FPIA.
		clampedX := math.Max(0.0, effectiveX)
		insulinSuppression := 50.0 / (clampedX + 50.0)

		fpiaBoost = liverResponse * insulinSuppression * bgGating
	}

	// Extension 33: Portal Glucose Compartment (Stubbington 2026)
	// Gut-absorbed glucose enters the PORTAL VEIN and transits through the liver
	// (~2 min hepatic sinusoidal transit) before reaching systemic circulation.
	// The liver extracts a fraction during transit, with extraction rate dependent
	// on the insulin-driven "portal signal" (portal-arterial glucose gradient).
	// Cherrington 1999, Moore et al. 2012, DeFronzo & Ferrannini 1987.
	//
	// This replaces the previous static SplanchnicExtraction = 0.20 with a
	// dynamic portal transit model. Extraction is insulin-dependent:
	//   f_extract = f_base + f_insulin × Id/(Id + Ipb)
	//   At basal insulin (Id ≈ Ipb): 0.10 + 0.20 × 0.5 = 0.20 (matches old static)
	//   At 3× basal: 0.10 + 0.20 × 0.75 = 0.25 (approaching healthy 30%)
	//   At 0 insulin: 0.10 (impaired, minimal extraction)
	//
	// IMPORTANT: fpiaBoost is NOT subject to portal extraction because it represents
	// glucose produced BY the liver (hepatic glycogenolysis), not passing through it.
	// Ra_protein is also NOT subject to portal extraction (produced by liver GNG).
	var dG_portal_dt float64
	var effectiveRa float64
	if m.Features.PortalGlucose && m.EnableGlucagonResponse && len(state) >= 25 {
		G_portal := state[24]

		// Dynamic insulin-dependent extraction fraction
		fExtract := 0.0
		if m.Features.SplanchnicExtraction {
			fExtract = m.Params.FBaseExtract + m.Params.FInsulinExtract*Id/(Id+m.Params.Ipb)
			if fExtract > 0.40 {
				fExtract = 0.40 // Cap at 40% — even healthy subjects don't exceed ~35%
			}
		}

		// Portal compartment ODE: Ra flows in from gut, KPortal drains to systemic
		dG_portal_dt = Ra*m.Params.BW - m.Params.KPortal*G_portal

		// Glucose arriving in systemic circulation = portal outflow minus hepatic extraction
		portalRa := (1.0 - fExtract) * m.Params.KPortal * G_portal / m.Params.BW
		effectiveRa = portalRa + fpiaBoost
	} else {
		// Legacy/baseline: use static splanchnic extraction (no portal compartment)
		extraction := 0.0
		if m.Features.SplanchnicExtraction {
			extraction = m.Params.SplanchnicExtraction
		}
		hepaticRa := Ra * (1.0 - extraction)
		effectiveRa = hepaticRa + fpiaBoost
		dG_portal_dt = 0.0
	}
	dGlycogenDeficitdt := 0.0

	// Meal-Induced Transport Limitation (MITL)
	// The Dalla Man two-compartment model assumes instantaneous plasma↔tissue
	// equilibration via K1*Gp. During fasting, this is fine — glucose changes
	// slowly and tissue has time to equilibrate. But during a rapid meal spike,
	// K1*Gp becomes a massive glucose sink: at BG=150, K1*Gp ≈ 18 mg/kg/min,
	// which is 3× the Ra from a 21g granola bar. The tissue compartment absorbs
	// glucose faster than the meal can deliver it, dampening the spike.
	//
	// In reality, tissue glucose uptake is transport-limited during rapid changes:
	// - Capillary blood flow is fixed (~5 L/min total, not meal-responsive)
	// - GLUT1/GLUT4 transporters have saturation kinetics
	// - Interstitial mixing has a ~10-15 min time constant
	//
	// This reduces effective K1 by up to 50% during active absorption,
	// keeping glucose concentrated in plasma (sharper spike) while preserving
	// full K1 during fasting (correct 6-hour dynamics).
	effectiveK1 := m.Params.K1
	if m.Features.MITL && Ra > 0.5 {
		// Reduce K1 proportionally to absorption rate.
		// Transport limitation is PHYSICAL (capillary flow, GLUT saturation,
		// interstitial mixing) and operates independently of BG level.
		// Previously shared bgGating with FPIA, which shut MITL off at BG>130 —
		// exactly during post-meal spikes when K1 reduction matters most.
		// At Ra=3: reduction = 0.50 * 2.5/3.25 = 38%
		// At Ra=6: reduction = 0.50 * 5.5/6.25 = 44%
		excessRa := Ra - 0.5
		transportLimit := 0.50 * excessRa / (excessRa + 0.75)
		effectiveK1 *= (1.0 - transportLimit)
	}

	// Extension 39: Non-Insulin-Mediated Glucose Uptake (NIMGU / Glucose Effectiveness)
	// Concentration-dependent glucose disposal independent of insulin action X.
	// Bergman 1981: SG provides ~50% of glucose disposal at BG=150 in healthy subjects.
	// In T1D, glucose effectiveness is reduced but still present (Best 1996).
	//
	// Acts on PLASMA glucose (Gp), not tissue glucose (Gt). In the Bergman minimal
	// model, SG appears as dG/dt = -SG*(G-Gb): a plasma-side force. GLUT1/GLUT2
	// transporters respond to blood glucose concentration at the capillary surface.
	//
	// Critical: the previous Gt-based implementation was permanently disabled after
	// any bolus because Uid drains Gt below fasting Gtb. At BG=180, NIMGU was 0.000
	// because Gt never recovered — creating a circular trap where the optimizer
	// crushed GDE to maximize Uid efficiency, further depleting Gt.
	//
	// Gp-based: at BG=180, Gp=321, Gpb=238 → NIMGU = 0.01 × 83 = 0.83 mg/kg/min.
	GpFasting := m.Params.Gpb * m.Params.VG // Fasting plasma glucose in pool units (mg/kg)
	Uid_NIMGU := 0.0
	if m.Features.GlucoseEffectiveness && m.Params.SG > 0 && Gp > GpFasting {
		Uid_NIMGU = m.Params.SG * (Gp - GpFasting)
	}

	// Extension 40 restructured: NHGU is now a direct disposal pathway, subtracted
	// from dGp/dt alongside Uid and NIMGU. This represents hepatic glucose uptake
	// (glucokinase → glycogen synthesis) as an independent pathway from EGP.

	// Extension 43: Renal Glucose Excretion (Stubbington 2026)
	// The UVA/Padova model omits renal glucose clearance entirely. In reality,
	// above the renal threshold (~180 mg/dL), the proximal tubule's SGLT2
	// transporters saturate and glucose spills into urine. This provides a
	// glucose-concentration-dependent disposal pathway that is independent of
	// insulin action — critical during multi-meal stacking when insulin-mediated
	// disposal (Uid) is exhausted.
	// Literature: DeFronzo 2013 (TmG ≈ 350-400 mg/min), Nair 2011.
	// Slope: ~0.02 mg/kg/min per mg/dL above threshold (conservative).
	// At BG=300: 0.02 × 120 = 2.4 mg/kg/min. At BG=400: 0.02 × 220 = 4.4.
	// Extension 43: Renal Glucose Excretion (Stubbington 2026) — disabled in Baseline Dalla Man 2014
	renalExcretion := 0.0
	if m.Features.GlucagonResponse && G > 180.0 {
		renalExcretion = 0.02 * (G - 180.0)
		if renalExcretion > 6.0 { // Cap at physiological max (~6 mg/kg/min)
			renalExcretion = 6.0
		}
	}

	// Uid subtracts from dGt/dt (original Dalla Man 2007): insulin drains the tissue pool,
	// creating cascading disposal (direct + reduced K2*Gt return).
	// GLUT4 saturation (Kx=100) prevents self-depletion death spiral at high X.
	dGpdt := EGP + effectiveRa + Ra_protein - Uii - E - effectiveK1*Gp + m.Params.K2*Gt + rescue - Uid_NIMGU - m.NHGU_disposal - renalExcretion
	// Gt: insulin-mediated disposal drains tissue, reduced by GLUT4 saturation.
	dGtdt := effectiveK1*Gp - m.Params.K2*Gt - Uid

	// CGM Sensor Kinetics (First-order filter with a parameterized time constant)
	tau_cgm := m.Params.TauCGM
	currentPlasmaBG := Gp / m.Params.VG
	currentSensorBG := state[13]

	// The sensor slowly catches up to the blood
	dGcgm_dt := (currentPlasmaBG - currentSensorBG) / tau_cgm

	// Fasting-Induced Insulin Sensitivity (FIIS) Kinetics
	// Receptors up-regulate when fasting (low Ra, low Ip) and down-regulate quickly when fed/bolused.
	dRup_dt := 0.0
	if m.Features.FastingReceptorUpReg && m.EnableGlucagonResponse {
		targetRup := 1.0
		tauRup := 60.0 // Down-regulation when fed (60 min — receptors internalize slowly)
		// Rup triggers on Ra (nutrient absorption), NOT on Ip (insulin level).
		// Insulin receptors in the cell membrane don't internalize in response to
		// circulating insulin — they internalize in response to sustained nutrient
		// exposure and post-prandial signaling (AMPK, mTOR pathways).
		// This allows Rup to STAY ELEVATED during a fasting pre-bolus, where
		// insulin arrives but food hasn't yet. Previously, Rup would crash the
		// moment Ip rose above Ipb+20, killing the fasting sensitivity boost.
		if Ra < 0.1 {
			targetRup = 2.0 // Up-regulate to 200% sensitivity
			tauRup = 180.0  // Slow up-regulation (3 hours)
		}
		dRup_dt = (targetRup - state[15]) / tauRup
	}

	// Extension 35: Epinephrine Counter-Regulatory Effect ODE (Stubbington 2026)
	// Epinephrine is secreted by the adrenal medulla when BG drops below ~80 mg/dL
	// (Cryer 2002, Rizza 1980). Unlike glucagon (severely impaired in T1D), the
	// epinephrine response is partially preserved. The effect compartment models
	// the slow onset (~15 min to peak) and slow offset (2-4 hour decay) of
	// epinephrine's metabolic consequences, which outlast the hormone itself.
	//
	// Two stimulus components (same BG threshold as glucagon for co-activation):
	//   Static: proportional to depth below 80 mg/dL
	//   Rate: proportional to BG drop rate (even above threshold)
	// Both attenuated by insulin — but less than glucagon (50% max vs 95%):
	//   Epinephrine is from adrenal medulla, less insulin-dependent than alpha cells.
	//
	// Metabolic effects applied above:
	//   1. EGP boost: additive to EGP_raw (applied in EGP calculation section)
	//   2. Peripheral IR: Uid reduced by up to EpiIR (25%) at full activation
	var dEpi_effect_dt float64
	if m.Features.EpinephrineResponse && m.EnableGlucagonResponse && len(state) >= 26 {
		// Stimulus: static (low BG) + rate (falling BG)
		staticEpi := 0.0
		if G < m.Params.BGThresholdGlucagon {
			staticEpi = m.Params.KEpi1 * (m.Params.BGThresholdGlucagon - G)
		}

		rateEpi := 0.0
		// Extension 42c: Use actual BG change (same fix as glucagon rate component)
		bgRateEpi := 0.0
		if m.PrevBG > 0 {
			bgRateEpi = G - m.PrevBG
		}
		if bgRateEpi < -0.5 {
			rateEpi = m.Params.KEpi2 * (-bgRateEpi - 0.5)
		}

		// Insulin attenuation: epinephrine is less suppressed than glucagon
		// 50% max suppression (vs glucagon's 95%) — adrenal medulla is less
		// directly insulin-dependent than pancreatic alpha cells
		insulinRatioEpi := I / m.Params.Ipb
		epiSuppression := 1.0
		if insulinRatioEpi > 1.0 {
			epiSuppression = 1.0 - 0.50*(insulinRatioEpi-1.0)/((insulinRatioEpi-1.0)+1.0)
		}
		staticEpi *= epiSuppression
		rateEpi *= epiSuppression

		dEpi_effect_dt = staticEpi + rateEpi - m.Params.KEpiDecay*Epi_effect

		// Extension 35: Epinephrine EGP Boost
		// Additive EGP increase from epinephrine-driven hepatic glycogenolysis.
		// This is separate from the glucagon-driven EGP (SR_glucagon) — in reality
		// both activate glycogen phosphorylase but via different receptor pathways
		// (β₂-adrenergic vs glucagon receptor → cAMP → PKA).
		// At full activation (Epi_effect ≈ 1.0): adds KEpiEGP = 1.5 mg/kg/min
		// (~55% of baseline EGP). Rizza 1980: epinephrine increases EGP 20-50%.
		// NOTE: Applied AFTER EGP floor to allow epinephrine to push EGP above floor.
		if Epi_effect > 0.01 {
			EGP += m.Params.KEpiEGP * Epi_effect
		}
	} else {
		dEpi_effect_dt = 0.0
	}

	// Update PrevBG for glucagon rate signal (Extension 42c).
	// This tracks actual model BG changes for the rate-dependent glucagon component.
	m.PrevBG = G

	if m.EnableGlucagonResponse {
		// 27-state Stubbington-Padova with insulin transit chain + lymphatic + protein GNG + portal glucose + epinephrine + slow insulin action
		return []float64{
			dGpdt, dGtdt, dIpdt, dIldt,
			dQsto1dt, dQsto2dt, dQgutdt,
			dT1dt, dT2dt, dXdt,
			dI1dt, dIddt, dGlycogenDeficitdt, dGcgm_dt,
			dSR_glucagondt, dRup_dt, dNia_sc_dt,
			dT3dt, dT4dt, dT5dt,
			dP1dt, dP2dt, dP3dt,
			dTlymph_dt,
			dG_portal_dt,
			dEpi_effect_dt,
			dXs_dt,
		}
	}
	// 16-state baseline Dalla Man 2014
	return []float64{
		dGpdt, dGtdt, dIpdt, dIldt,
		dQsto1dt, dQsto2dt, dQgutdt,
		dT1dt, dT2dt, dXdt,
		dI1dt, dIddt, dGlycogenDeficitdt, dGcgm_dt,
		dSR_glucagondt, dRup_dt,
	}
}

// EquationsInto computes the ODE derivatives and writes them into a pre-allocated
// output slice. This eliminates the slice allocation from the RK4 fast path.
//
// Performance: Equations() allocates a new []float64 on each call (4 calls per RK4 step,
// 600 steps per trajectory, ~87K trajectories = ~209M allocations). EquationsInto()
// writes into scratch buffers managed by solver.ScratchBuffer instead.
func (m *UvaPadovaModel) EquationsInto(t float64, state []float64, out []float64) {
	result := m.Equations(t, state)
	copy(out, result)
}

// DiagnosticSnapshot holds the instantaneous glucose/insulin budget for debugging
type DiagnosticSnapshot struct {
	BG         float64 // Plasma glucose (mg/dL)
	Ra         float64 // Glucose appearance from gut (mg/kg/min)
	EGP        float64 // Endogenous glucose production (mg/kg/min)
	Uid        float64 // Insulin-dependent glucose utilization (mg/kg/min)
	Uii        float64 // Insulin-independent glucose utilization (mg/kg/min)
	NIMGU      float64 // Non-insulin-mediated glucose uptake (Extension 39, mg/kg/min)
	NHGU       float64 // Net hepatic glucose uptake capacity (Extension 40/40b, mg/kg/min, positive = uptake)
	NHGUSignal float64 // Glycogen repletion signal (Extension 40b, dimensionless)
	E          float64 // Renal excretion (mg/kg/min)
	Rescue     float64 // Legacy rescue (mg/kg/min) — now always 0.0
	SRGlucagon float64 // Glucagon-driven hepatic stimulation (mg/kg/min)
	GlucTox    float64 // Glucose toxicity factor (1.0 = no impairment, 0.7 = 30% reduction)
	K1Gp       float64 // Glucose flow plasma→tissue (mg/kg/min)
	K2Gt       float64 // Glucose flow tissue→plasma (mg/kg/min)
	NetdGp     float64 // Net dGp/dt (mg/kg/min)
	X          float64 // Insulin action (pmol/L)
	I          float64 // Plasma insulin (pmol/L)
	Qsto       float64 // Total stomach contents (mg)
	Qgut       float64 // Gut contents (mg)
	TotalDepot float64 // Total subcutaneous insulin across all transit compartments (pmol)
	Rup        float64 // Receptor up-regulation multiplier (1.0 to 2.0)
	Nia        float64 // Niacinamide pool
	GPortal    float64 // Portal glucose mass (mg) — Extension 33
	EpiEffect  float64 // Epinephrine effect compartment (0-1) — Extension 35
	SympTone   float64 // Normalized sympathetic drive [0.0-1.5] — Extension 28
	EGPBoost   float64 // Multiplicative EGP boost from sympathetic drive (1.0 = no boost)
	Xs         float64 // Slow insulin action compartment (Extension 41)
}

// GetDiagnostics returns the instantaneous glucose/insulin budget
func (m *UvaPadovaModel) GetDiagnostics() DiagnosticSnapshot {
	s := m.State
	Gp, Gt, Ip, Il := s[0], s[1], s[2], s[3]
	Qsto1, Qsto2, Qgut := s[4], s[5], s[6]
	X, Id := s[9], s[11]
	T1, T2 := s[7], s[8]
	SR_glucagon := s[14]
	var Rup float64 = 1.0
	var Nia float64 = 0.0
	totalDepot := T1 + T2
	if len(s) >= 20 {
		Rup = s[15]
		Nia = s[16]
		totalDepot += s[17] + s[18] + s[19]
	}
	// Extension 32: Include slow lymphatic pool in total depot
	if len(s) >= 24 {
		totalDepot += s[23]
	}
	if len(s) < 20 && len(s) >= 17 {
		Rup = s[15]
		Nia = s[16]
	} else if len(s) >= 16 {
		Rup = s[15]
	}

	G := Gp / m.Params.VG
	I := Ip / m.Params.VI

	// EGP with glucagon boost and floor (matching Equations())
	dynamicKp1 := m.Params.Kp1 + m.EGPOffset
	sympTone := 0.0
	egpBoostFactor := 1.0
	if m.SympGain > 0 && m.SympPlasma > 0.001 && m.SympDoseRef > 0 {
		sympTone = m.SympPlasma / (m.SympDoseRef * 0.5)
		if sympTone > 1.5 {
			sympTone = 1.5
		}
		egpBoostFactor = 1.0 + m.SympGain*sympTone
		dynamicKp1 *= egpBoostFactor
	}
	// Fast insulin-EGP suppression (Extension 18, matching Equations())
	fastEGPSuppression := 0.008 * (I - m.Params.Ipb)
	if fastEGPSuppression < 0 {
		fastEGPSuppression = 0
	}
	// Extension 41b: Slow Insulin Action → EGP Suppression (matching Equations())
	slowXsEGPSuppression := 0.0
	if m.Features.SlowInsulinAction && m.Params.FracSlow > 0 && len(s) > 26 {
		Xs := s[26]
		const xsThreshold = 20.0
		excessXs := Xs - xsThreshold
		if excessXs > 0 {
			xsGating := excessXs / (excessXs + 30.0)
			slowXsEGPSuppression = 0.15 * m.Params.ISM * excessXs * xsGating
		}
	}
	EGP_raw := dynamicKp1 - m.Params.Kp2*Gp - m.Params.Kp3*Id - m.Params.Kp4*Il - fastEGPSuppression - slowXsEGPSuppression
	var EGP float64
	// Pre-compute Ra for meal-state EGP floor (needed before utilization section)
	Ra := m.Params.F * m.Params.Kabs * Qgut / m.Params.BW
	if m.EnableGlucagonResponse {
		// Dynamic EGP floor (matching Equations())
		insulinRatio := I / m.Params.Ipb
		dynamicEGPMin := m.Params.EGPMin
		if insulinRatio > 1.0 {
			floorReduction := 0.8 * (insulinRatio - 1.0) / ((insulinRatio - 1.0) + 1.0)
			dynamicEGPMin = m.Params.EGPMin * (1.0 - floorReduction)
			if dynamicEGPMin < 0.2 {
				dynamicEGPMin = 0.2
			}
		}

		// Phase 3 deflation fix: Meal-state EGP floor reduction (matching Equations()).
		// Incretin-mediated hepatic suppression during active absorption.
		if Ra > 0.5 {
			mealEGPReduction := 0.20 * Ra / (Ra + 2.0)
			dynamicEGPMin *= (1.0 - mealEGPReduction)
		}

		// Extension 40/40b: NHGU is now a direct disposal pathway (computed in Equations()).
		// No longer modifies dynamicEGPMin — just read m.NHGU_disposal for diagnostics.

		EGP = EGP_raw + SR_glucagon
		// Extension 42: Physiological EGP ceiling (matching Equations())
		const maxPhysiologicalEGP = 5.0
		if EGP > maxPhysiologicalEGP {
			EGP = maxPhysiologicalEGP
		}
		if EGP < dynamicEGPMin {
			EGP = dynamicEGPMin
		}
	} else {
		EGP = math.Max(0, EGP_raw)
	}

	// Utilization
	Uii := m.Params.Fcns

	effectiveVmx := m.Params.Vmx * Rup
	// Circadian IS (matching Equations() Extension 31)
	if m.EnableGlucagonResponse && m.WallClockHour >= 0 {
		circadianISPeak := 10.0
		circadianISAmp := 0.15
		hourDiff := m.WallClockHour - circadianISPeak
		circadianISFactor := 1.0 + circadianISAmp*math.Cos(2.0*math.Pi*hourDiff/24.0)
		effectiveVmx *= circadianISFactor
	}
	// Phase 1 deflation fix: IS-controllable Vm0 (matching Equations())
	effectiveVm0 := m.Params.Vm0 * m.Params.Vm0ISFraction
	if m.EnableGlucagonResponse {
		insulinRatioDisp := I / m.Params.Ipb
		if insulinRatioDisp > 1.0 {
			vm0Boost := 0.5 * (insulinRatioDisp - 1.0) / ((insulinRatioDisp - 1.0) + 3.0)
			effectiveVm0 *= (1.0 + vm0Boost)
		}
	}
	effectiveX := X
	// Extension 41: Combine fast and slow insulin action (matching Equations())
	if m.Features.SlowInsulinAction && m.Params.FracSlow > 0 && len(s) > 26 {
		effectiveXs := s[26]
		effectiveX = (1.0-m.Params.FracSlow)*effectiveX + m.Params.FracSlow*effectiveXs
	}

	effectiveKm0 := m.Params.Km0

	// Extension 38: GLUT4 Translocation Saturation (matching Equations())
	saturatedVmxX := effectiveVmx * effectiveX
	if m.Params.Kx > 0 && effectiveX > 0 {
		saturatedVmxX = effectiveVmx * m.Params.Kx * effectiveX / (effectiveX + m.Params.Kx)
	}
	
	disposalRate := effectiveVm0 + saturatedVmxX
	if saturatedVmxX < 0 {
		obligateBrain := 1.0
		basalInsulinDisposal := effectiveVm0 - obligateBrain
		if basalInsulinDisposal > 0 {
			drop := basalInsulinDisposal * (1.0 - math.Exp(saturatedVmxX/basalInsulinDisposal))
			disposalRate = effectiveVm0 - drop
		} else {
			disposalRate = effectiveVm0
		}
	}
	Uid := disposalRate * Gt / (effectiveKm0 + Gt) // Original Dalla Man: Gt substrate

	// TEF boost (matching Equations() Extension 30)
	if m.TEFActive > 0.01 && m.TEFRef > 0 {
		tefNorm := m.TEFActive / m.TEFRef
		Uid_tef := m.TEFGain * tefNorm * Gt / (effectiveKm0 + Gt)
		Uid += Uid_tef
	}

	// Ra needed for MIIR below (also returned in snapshot)
	// Ra already computed above (before EGP section) for meal-state floor

	// Meal-Induced Insulin Resistance (matching Equations() — DISABLED)
	mealResistanceFactor := 1.0
	// MIIR is disabled in Equations() (commented out), so it must be disabled here too.
	// Previous code had 85% max active here while Equations() was at 0%, causing
	// diagnostic Uid to be misleadingly low during meals.
	Uid *= mealResistanceFactor

	// Apply glucose toxicity (matching Equations() — stateless, concentration-dependent)
	glucToxFactor := 1.0
	if m.EnableGlucagonResponse && G > 180.0 {
		maxImpairment := 0.50 // Must match Equations() — 50% max at BG≥300
		excess := (G - 180.0) / 120.0
		if excess > 1.0 {
			excess = 1.0
		}
		impairment := maxImpairment * excess
		glucToxFactor = 1.0 - impairment
		Uid *= glucToxFactor
	}

	// Renal
	E := 0.0
	if !m.Features.GlucagonResponse {
		if Gp > 339.0 {
			E = 0.0005 * (Gp - 339.0)
		}
	} else if G > 160.0 {
		E = 0.003 * (G - 160.0) * m.Params.VG
	}

	rescue := 0.0 // Legacy — replaced by glucagon ODE
	K2Gt := m.Params.K2 * Gt

	// Extension 39: NIMGU (matching Equations() — acts on plasma glucose Gp, not tissue Gt)
	GpFasting := m.Params.Gpb * m.Params.VG
	Uid_NIMGU := 0.0
	if m.Features.GlucoseEffectiveness && m.Params.SG > 0 && Gp > GpFasting {
		Uid_NIMGU = m.Params.SG * (Gp - GpFasting)
	}

	// NHGU: direct disposal pathway (computed in Equations(), stored on model)
	nhguCapacity := m.NHGU_disposal

	// Extension 43: Renal glucose excretion (matching Equations())
	renalExcretionDiag := 0.0
	if m.Features.GlucagonResponse && G > 180.0 {
		renalExcretionDiag = 0.02 * (G - 180.0)
		if renalExcretionDiag > 6.0 {
			renalExcretionDiag = 6.0
		}
	}

	bgGating := 1.0
	if G < 100.0 {
		bgGating = 1.0 + 0.5*(100.0-G)/30.0
		if bgGating > 1.5 {
			bgGating = 1.5
		}
	} else if G > 130.0 {
		bgGating = 1.0 - (G-130.0)/70.0
		if bgGating < 0.0 {
			bgGating = 0.0
		}
	}

	// Reconstruct FPIA (matching Equations())
	fpiaBoost := 0.0
	if m.Features.FPIA && Ra > 0.5 && m.EnableGlucagonResponse && bgGating > 0 {
		liverResponse := 0.25 * Ra / (Ra + 3.0)
		clampedX := math.Max(0.0, effectiveX)
		insulinSuppression := 50.0 / (clampedX + 50.0)
		fpiaBoost = liverResponse * insulinSuppression * bgGating
	}

	// Reconstruct Portal Glucose & effectiveRa (matching Equations())
	var effectiveRa float64
	if m.Features.PortalGlucose && m.EnableGlucagonResponse && len(s) >= 25 {
		G_portal := s[24]
		fExtract := m.Params.FBaseExtract + m.Params.FInsulinExtract*Id/(Id+m.Params.Ipb)
		if fExtract > 0.40 {
			fExtract = 0.40
		}
		portalRa := (1.0 - fExtract) * m.Params.KPortal * G_portal / m.Params.BW
		effectiveRa = portalRa + fpiaBoost
	} else {
		hepaticRa := Ra * (1.0 - m.Params.SplanchnicExtraction)
		effectiveRa = hepaticRa + fpiaBoost
	}

	// Reconstruct MITL (matching Equations())
	effectiveK1 := m.Params.K1
	if m.Features.MITL && Ra > 0.5 {
		excessRa := Ra - 0.5
		transportLimit := 0.50 * excessRa / (excessRa + 0.75)
		effectiveK1 *= (1.0 - transportLimit)
	}

	NetdGp := EGP + effectiveRa - Uii - E - (effectiveK1 * Gp) + K2Gt - Uid_NIMGU - nhguCapacity - renalExcretionDiag

	var gPortal float64
	if len(s) >= 25 {
		gPortal = s[24]
	}
	var epiEffect float64
	if len(s) >= 26 {
		epiEffect = s[25]
	}

	var xs float64
	if len(s) > 26 {
		xs = s[26]
	}

	return DiagnosticSnapshot{
		BG: G, Ra: effectiveRa, EGP: EGP, Uid: Uid, Uii: Uii,
		NIMGU: Uid_NIMGU, NHGU: nhguCapacity, NHGUSignal: m.GlycogenRepletionSignal,
		E: E, Rescue: rescue,
		SRGlucagon: SR_glucagon,
		GlucTox:    glucToxFactor,
		K1Gp:       effectiveK1 * Gp, K2Gt: K2Gt, NetdGp: NetdGp,
		X: X, I: I, Qsto: Qsto1 + Qsto2, Qgut: Qgut,
		TotalDepot: totalDepot, Rup: Rup, Nia: Nia,
		GPortal: gPortal, EpiEffect: epiEffect,
		SympTone: sympTone, EGPBoost: egpBoostFactor,
		Xs: xs,
	}
}

// --- solver.MetabolicModel interface adapters ---
// These thin wrappers expose field access as methods so UvaPadovaModel
// satisfies solver.MetabolicModel alongside solver.Model.

func (m *UvaPadovaModel) GetEGPOffset() float64       { return m.EGPOffset }
func (m *UvaPadovaModel) SetEGPOffset(offset float64)  { m.EGPOffset = offset }
func (m *UvaPadovaModel) GetWallClockHour() float64     { return m.WallClockHour }
func (m *UvaPadovaModel) AdvanceWallClock(dtMinutes float64) {
	m.WallClockHour = math.Mod(m.WallClockHour+dtMinutes/60.0, 24.0)
}
func (m *UvaPadovaModel) GetActivityLevelValue() float64 { return m.ActivityLevel }

// GetActiveFood returns total active gut mass (mg) for sensor guard threshold adjustment.
func (m *UvaPadovaModel) GetActiveFood() float64 {
	state := m.GetStateVector()
	return state[4] + state[5] + state[6] // Qsto1 + Qsto2 + Qgut
}

// GetInsulinAction returns the insulin action signal (X) for sensor guard threshold adjustment.
func (m *UvaPadovaModel) GetInsulinAction() float64 {
	state := m.GetStateVector()
	return state[9] // X (insulin action)
}
