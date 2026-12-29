package stubbington

import "math"

// =============================================================================
// Liver Subsystem: Dual-Pathway Hepatic Glucose Model
// =============================================================================
//
// PHASE 2 IMPLEMENTATION: Replaces the linear UVA/Padova EGP equation
//   EGP = Kp1 - Kp2*Gp - Kp3*Id - Kp4*Il
// with a dual-pathway model that separates the two biochemical sources
// of hepatic glucose production:
//
//   1. GLYCOGENOLYSIS: Glycogen phosphorylase cleaves glucose-1-phosphate
//      from glycogen chains → glucose-6-phosphatase → free glucose → blood.
//      FAST insulin suppression (seconds-minutes via Akt→GSK3→phosphorylase).
//      DEPLETABLE: limited by the hepatic glycogen store (~80-100g fed state).
//
//   2. GLUCONEOGENESIS (GNG): De novo synthesis of glucose from lactate,
//      alanine, glycerol, and other 3-carbon substrates. SLOW insulin
//      suppression (hours, via transcriptional regulation of PEPCK/G6Pase).
//      CONTINUOUS: substrates regenerated from muscle proteolysis and lipolysis.
//
// WHY THIS MATTERS:
// The linear EGP equation treats the liver as a black box with a single
// insulin sensitivity (Kp3). But glycogenolysis and GNG respond to insulin
// on completely different timescales:
//   - Fast bolus → glycogenolysis drops in 10-20 min (fast Kp3 pathway)
//   - GNG barely changes for 2-4 hours (slow transcriptional regulation)
//   - The UVA/Padova model patches this with Extensions 18, 41b, 19
//
// With separate pathways, these behaviors are EMERGENT:
//   - Fasting EGP decay → glycogen depletion (was: FastingEGPDecay hack)
//   - EGP floor → GNG baseline (was: DynamicEGPMin clamp)
//   - Post-meal NHGU → glycogen repletion (was: GlycogenRepletionSignal)
//   - EGP ceiling → phosphorylase rate limit (was: maxPhysiologicalEGP clamp)
//
// The glycogen store (StateGlycogen) is a proper ODE state variable:
//   dGlycogen/dt = NHGU_deposition - glycogenolysis_consumption
//
// References:
//   - Rothman DL et al. 1991. "Quantitation of hepatic glycogenolysis and
//     gluconeogenesis in fasting humans with ¹³C NMR." Science.
//   - Petersen KF et al. 2001. "Contribution of net hepatic glycogen synthesis
//     to disposal of an oral glucose load." PNAS.
//   - Edgerton DS et al. 2006. "Insulin's direct effects on the liver
//     dominate the control of hepatic glucose production." J Clin Invest.
//   - Cherrington AD. 1999. "Banting Lecture: Control of glucose uptake and
//     release by the liver in vivo." Diabetes.
//   - Rizza RA et al. 1979. "Role of glucagon, catecholamines, and growth
//     hormone in human glucose counterregulation." J Clin Invest.
//   - Taylor R et al. 1996. "Direct assessment of liver glycogen storage by
//     ¹³C NMR spectroscopy." J Clin Invest.
//   - Moore MC et al. 2012. "Regulation of hepatic glucose uptake and storage
//     in vivo." Adv Nutr.
//   - Basu A et al. 2009. "Effects of type 2 diabetes on the ability of
//     insulin and glucose to regulate splanchnic and muscle glucose metabolism."
//     Diabetes.

// LiverSubsystem holds parameters for the dual-pathway hepatic model.
type LiverSubsystem struct {
	// ─── Glycogenolysis Parameters ──────────────────────────────────────

	// VmaxGlycogenolysis is the maximum glycogenolysis rate at full glycogen
	// stores and zero insulin. This is the rate-limiting step (glycogen
	// phosphorylase activity). Literature: ~2.5 mg/kg/min at full stores
	// (Rothman 1991), matching the Kp1 baseline from UVA/Padova.
	VmaxGlycogenolysis float64

	// KmGlycogen is the Michaelis-Menten half-saturation for glycogen
	// dependence. At this glycogen level, glycogenolysis runs at 50% max.
	// Literature: ~400 mg/kg (Rothman 1991 depletion curves).
	KmGlycogen float64

	// KGlycInsulin controls FAST insulin suppression of glycogenolysis.
	// Insulin activates Akt→GSK3→glycogen synthase and simultaneously
	// inhibits glycogen phosphorylase via PP1 activation.
	// At Id = 1/KGlycInsulin, glycogenolysis is 50% suppressed.
	KGlycInsulin float64

	// ─── Gluconeogenesis Parameters ─────────────────────────────────────

	// VmaxGNG is the baseline gluconeogenesis rate. Always on, fueled by
	// endogenous lactate (Cori cycle), glycerol (lipolysis), and amino
	// acids (muscle proteolysis). Literature: 0.8-1.2 mg/kg/min fasting
	// (Rothman 1991: GNG provides ~50% of overnight fasting EGP).
	VmaxGNG float64

	// KGNGInsulin controls SLOW insulin suppression of GNG. Insulin
	// downregulates PEPCK and G6Pase transcription (hours, not minutes).
	// Much weaker than glycogenolysis suppression.
	KGNGInsulin float64

	// KGNGGlucagon is the glucagon activation gain for GNG. Glucagon
	// activates PEPCK transcription via cAMP→CREB pathway.
	KGNGGlucagon float64

	// ─── Glycogen Store Parameters ──────────────────────────────────────

	// GlycogenMax is the maximum hepatic glycogen capacity. A well-fed
	// adult liver holds ~80-100g of glycogen (Rothman 1991). Expressed
	// in mg/kg body weight: 80g/75kg = ~1067 mg/kg. We use 1500 to
	// account for the full capacity range.
	GlycogenMax float64

	// GlycogenFasting is the steady-state fasting glycogen level.
	// After an overnight fast (10-14 hours), ~50-60% of glycogen is
	// depleted (Rothman 1991). Starting at ~1200 → depletes to ~500-600.
	GlycogenFasting float64

	// ─── NHGU: Net Hepatic Glucose Uptake ───────────────────────────────
	// Glucokinase-driven glucose uptake → glycogen synthesis. Active during
	// meals when portal glucose and insulin are both elevated.

	// VmaxNHGU is the maximum NHGU rate. Literature: peaks at 1.5-2.0
	// mg/kg/min during mixed meals (Moore 2012). At full glycogen stores,
	// NHGU naturally drops to zero (no room for more glycogen).
	VmaxNHGU float64

	// KmNHGUPortal is the half-saturation for portal glucose-driven NHGU.
	// Glucokinase (Km ≈ 8 mM ≈ 144 mg/dL) provides concentration-dependent
	// hepatic uptake (Cherrington 1999).
	KmNHGUPortal float64

	// KNHGUInsulin controls insulin activation of NHGU. Insulin promotes
	// glycogen synthase (via GSK3 inhibition) and glucokinase activity.
	KNHGUInsulin float64

	// ─── Counter-Regulatory Integration ─────────────────────────────────
	// Glucagon and epinephrine drive glycogenolysis. These signals come
	// from the endocrine subsystem.

	// KGlycGlucagon is the glucagon activation gain for glycogenolysis.
	// Glucagon → cAMP → PKA → phosphorylase kinase → active phosphorylase.
	// Saturating Michaelis-Menten: prevents runaway at high SR_glucagon.
	KGlycGlucagon float64

	// KmGlucagonGlyc is the half-saturation for glucagon activation.
	KmGlucagonGlyc float64

	// ─── Epinephrine EGP Boost ──────────────────────────────────────────
	// KEpiEGP is the max EGP boost from β₂-adrenergic activation (mg/kg/min).
	// Wired from Params.KEpiEGP in wireSubsystems (was a dead hard-coded 1.5);
	// falls back to the literature 1.5 only when the stored value is unset (zero).
	KEpiEGP float64

	// ─── Glucagon Response Gate ──────────────────────────────────────────
	// EnableGlucagonResponse mirrors StubbingtonModel.EnableGlucagonResponse
	// (default true). When false, the liver ignores the glucagon-driven
	// glycogenolysis/GNG activation signals — matching the UvaPadova flag
	// semantics. Wired in wireSubsystems so the flag is honored consistently.
	EnableGlucagonResponse bool

	// ─── FPIA (First-Phase Insulin Absence) ─────────────────────────────
	EnableFPIA bool

	// ─── Renal Excretion Parameters ─────────────────────────────────────
	RenalThreshold float64 // The BG level (mg/dL) where SGLT2 saturates
	RenalSlope     float64 // GFR excretion slope (mg/kg/min per mg/dL)

	// ─── Reference Values ───────────────────────────────────────────────
	Gpb     float64 // Fasting plasma glucose (mg/dL)
	Ipb     float64 // Fasting plasma insulin (pmol/L)
	VG      float64 // Volume of distribution of glucose (dL/kg)
	ISM     float64 // Insulin sensitivity multiplier
	KPortal float64 // Portal transit rate (for portal glucose sensing)

	// ─── Sympathetic Drive ──────────────────────────────────────────────
	SympEGPGain   float64 // Additional EGP from sympathetic activation
	SympNHGUInhib float64 // Beta2-adrenergic inhibition of hepatic glycogen synthase / NHGU

	// ─── Morning & Caffeine Analytical Forcing ──────────────────────────
	ADawn float64 // Circadian dawn EGP_glyc peak boost amplitude [0.0, 0.50]
	AFotf float64 // Feet-on-the-Floor EGP_glyc pulse amplitude [0.0, 0.45]
}

// NHGUScale scales postprandial net hepatic glucose uptake (G > 105 mg/dL) to
// relieve high-BG peak clipping while leaving fasting equilibrium untouched.
const NHGUScale = 0.50

// Catalytic fructose-driven hepatic GK/GKRP cytosolic translocation constants (B_125_60_f85).
// Trace portal fructose dissociates glucokinase from GKRP, shifting the hepatic
// glucose-uptake threshold smoothly from 105 -> 85 mg/dL and lifting NHGU up to
// 2.25x at full activation (zero effect when fructose flux and GKAct are 0).
const (
	HepaticGKGain            = 1.25
	HepaticGKTauOnMin        = 60.0
	HepaticGKTauOffMin       = 105.0
	HepaticGKHalfSatGh       = 4.0
	HepaticGKBaseFloorMgDl   = 105.0
	HepaticGKPrimedFloorMgDl = 85.0
)

// EndoFFANHGUGain reuses existing StateEndoFFA ([0=primed, 1=fasting/unprimed])
// to boost postprandial net hepatic glucose uptake (NHGU) by up to +50% on primed
// second meals (EF1_FFA_NHGU_50). Zero new ODE states; strictly 1.00x when fasted
// (StateEndoFFA == 1.0) so fasting equilibrium and single-bolus CF stay unchanged.
const EndoFFANHGUGain = 0.50

// SubIpbEGPDisinhibitionAtHalf sets the fractional hepatic EGP disinhibition
// when plasma insulin drops to 0.5 * Ipb (e.g. during automated pump suspend).
// Smooth saturating curve: +0% for all I >= Ipb, +50% at I = 0.5*Ipb, bounded
// +75% ceiling at I = 0 (T2d_I50).
const SubIpbEGPDisinhibitionAtHalf = 0.50

// HepaticDirectInsulinFrac weights fast direct plasma insulin excess
// max(0, I - Ipb) alongside delayed insulin excess max(0, Id - Ipb) in
// hepatic glycogenolysis suppression (L3b_DirectI50). Preserves exact
// fasting equilibrium at I == Id == Ipb (both excesses are 0).
const HepaticDirectInsulinFrac = 0.50

// CompGNGReciprocityScale scales Rothman reciprocal gluconeogenesis when
// hepatic glycogen falls below GlycogenFasting (C35_CompGNG), preventing
// multi-day EnKF EGP over-production while preserving glycogen-depleted safety.
const CompGNGReciprocityScale = 0.35

// ComputeDerivatives calculates dual-pathway hepatic glucose production,
// glycogen dynamics, and NHGU.
func (l *LiverSubsystem) ComputeDerivatives(state []float64, ctx *StepContext,
	ins InsulinOutput, endocrine EndocrineOutput,
	gutOutput GutOutput, Gp, Gt float64,
	effectiveX, Xs, egpOffset float64) (LiverOutput, [NumStates]float64) {

	var derivs [NumStates]float64
	var output LiverOutput

	I := ins.I
	Id := ins.Id
	G := Gp / l.VG
	Glycogen := state[StateGlycogen]

	// Ensure glycogen stays non-negative
	if Glycogen < 0 {
		Glycogen = 0
	}

	insulinRatio := I / l.Ipb
	if l.Ipb <= 0 {
		insulinRatio = 1.0
	}

	// =====================================================================
	// PATHWAY 1: GLYCOGENOLYSIS
	// =====================================================================
	//
	// Rate = Vmax × [glycogen saturation] × [glucagon activation] × [insulin suppression]
	//
	// Each factor is Michaelis-Menten, giving smooth, physiologically-bounded
	// transitions. The key insight is that glycogen saturation naturally
	// produces fasting EGP decay — no artificial FastingEGPDecay needed.

	// Glycogen availability (Michaelis-Menten):
	// Full stores (1200 mg/kg): factor = 1200/(1200+400) = 0.75
	// Half depleted (600): factor = 600/(600+400) = 0.60
	// Near empty (100): factor = 100/(100+400) = 0.20 → EGP drops naturally
	glycogenFactor := Glycogen / (Glycogen + l.KmGlycogen)

	// Glucagon activation: 1.0 at baseline, up to ~3.0 at max glucagon
	// SR_glucagon from endocrine subsystem drives this.
	// Gate: honor EnableGlucagonResponse (default true) so the liver ignores
	// the glucagon signal when the response is DISABLED — matching the
	// UvaPadova flag semantics without changing the default-true behavior.
	// (The endocrine subsystem still integrates the SR_glucagon ODE; only the
	// hepatic response to it is gated.)
	glucagonGlycFactor := 1.0
	srGlucagon := endocrine.SRGlucagon
	if !l.EnableGlucagonResponse {
		srGlucagon = 0
	}
	if srGlucagon > 0.01 {
		glucagonGlycFactor = 1.0 + l.KGlycGlucagon*srGlucagon/(srGlucagon+l.KmGlucagonGlyc)
	}

	// Hepatic FFA insulin resistance: elevated post-prandial FFA blunts hepatic
	// insulin suppression of both glycogenolysis and gluconeogenesis (neutral at FFA <= 450).
	hepaticFFAFactor := 1.0
	if gutOutput.FFA > 450.0 {
		excessFFA := gutOutput.FFA - 450.0
		hepaticFFAFactor = 1.0 - 0.25*(excessFFA/(excessFFA+500.0))
		if hepaticFFAFactor < 0.75 {
			hepaticFFAFactor = 0.75
		}
	}

	// Fast insulin suppression: Akt→GSK3→phosphorylase pathway (minutes).
	// Blends 50% direct plasma insulin excess with 50% delayed Id excess so
	// bolus-driven glycogenolysis suppression engages promptly while keeping
	// fasting equilibrium exact at I == Id == Ipb (L3b_DirectI50).
	idDeviation := Id - l.Ipb
	if idDeviation < 0 {
		idDeviation = 0
	}
	iDeviation := I - l.Ipb
	if iDeviation < 0 {
		iDeviation = 0
	}
	effectiveHepaticInsDev := (1.0-HepaticDirectInsulinFrac)*idDeviation + HepaticDirectInsulinFrac*iDeviation
	// Hepatic insulin sensitivity multiplier (mirrors peripheral ISM; safe fallback
	// to 1.0 when zero-initialized structs omit ISM).
	hepISM := l.ISM
	if hepISM <= 0 {
		hepISM = 1.0
	}
	// Changed to linear Michaelis-Menten curve instead of squared Hill equation
	// to prevent binary "Bang-Bang" switching of liver glucose production.
	insulinSuppGlyc := 1.0 / (1.0 + l.KGlycInsulin*hepISM*hepaticFFAFactor*effectiveHepaticInsDev)

	// Sympathetic drive modulation (medications, stress, biphasic withdrawal)
	sympBoost := 1.0
	if endocrine.SympEGPBoost > 0 {
		sympBoost = endocrine.SympEGPBoost
	}

	// ─── Gut Signals (Incretin & Vagal Stretch) ─────────────────────────
	// 1. Incretin Effect (GLP-1): Suppresses EGP when carbs are in the gut.
	// Half-saturation at 30000mg (30g). Max suppression 60%.
	incretinBrake := 1.0 // - 0.60*(gutOutput.QgutCarb/(gutOutput.QgutCarb+30000.0))
	vagalBrake := 1.0 // - 0.50*(gutOutput.TotalStomachMass/(gutOutput.TotalStomachMass+100000.0))

	gutEGPBrake := incretinBrake * vagalBrake

	dawnMult := CircadianDawnEGPFactor(ctx.WallClockHour, l.ADawn)
	fotfMult := 1.0
	if ctx.HasWakeTime {
		fotfMult = FOTFEGPFactor(ctx.MinutesSinceWake, l.AFotf)
	}
	caffEGPMult := CaffeineHepaticEGPFactor(ctx.CaffeineNorm)
	alcoholEGPMult := AlcoholEGPFactor(ctx.ActiveAlcoholGrams)
	output.DawnMult = dawnMult
	output.FOTFMult = fotfMult
	output.CaffeineEGPMult = caffEGPMult
	output.AlcoholEGPFactor = alcoholEGPMult

	EGP_glycogenolysis := l.VmaxGlycogenolysis * glycogenFactor * glucagonGlycFactor * insulinSuppGlyc * sympBoost * gutEGPBrake * dawnMult * fotfMult * caffEGPMult * alcoholEGPMult

	// =====================================================================
	// PATHWAY 2: GLUCONEOGENESIS (GNG)
	// =====================================================================
	//
	// GNG is always-on, providing the residual EGP that persists even when
	// glycogen is depleted. This naturally produces the EGP floor — no
	// artificial DynamicEGPMin needed.

	// Slow insulin suppression (transcriptional, hours)
	// PEPCK/G6Pase gene expression responds slowly to insulin.
	// Uses the slow insulin action Xs which has τ≈67 min.
	// Much weaker than glycogenolysis suppression (0.5× the coefficient).
	insulinSuppGNG := 1.0 / (1.0 + l.KGNGInsulin*hepISM*hepaticFFAFactor*math.Max(0, Xs))

	// Glucagon activation of GNG (cAMP→CREB→PEPCK transcription)
	// Weaker than glycogenolysis activation (different pathway kinetics).
	// Gated by EnableGlucagonResponse via srGlucagon above.
	glucagonGNGFactor := 1.0
	if srGlucagon > 0.01 {
		glucagonGNGFactor = 1.0 + l.KGNGGlucagon*srGlucagon/(srGlucagon+l.KmGlucagonGlyc)
	}

	// Rothman 1991: as hepatic glycogen depletes below fasting equilibrium,
	// gluconeogenesis increases reciprocally from lactate/glycerol/amino acids,
	// scaled by CompGNGReciprocityScale (0.35x) while keeping Glycogen==GlycogenFasting exact.
	fastingGlycFactor := 0.6923
	if l.GlycogenFasting > 0 && l.KmGlycogen > 0 {
		fastingGlycFactor = l.GlycogenFasting / (l.GlycogenFasting + l.KmGlycogen)
	}
	compGNG := 0.0
	if glycogenFactor < fastingGlycFactor {
		deficit := l.VmaxGlycogenolysis * (fastingGlycFactor - glycogenFactor)
		compGNG = 0.90 * deficit
		if compGNG > 0.75 {
			compGNG = 0.75
		}
		compGNG *= CompGNGReciprocityScale
	}

	EGP_gng := (l.VmaxGNG + compGNG) * glucagonGNGFactor * insulinSuppGNG * gutEGPBrake * alcoholEGPMult

	// =====================================================================
	// TOTAL EGP
	// =====================================================================
	EGP := EGP_glycogenolysis + EGP_gng

	// Sub-basal hepatic EGP disinhibition (T2d_I50):
	// When plasma insulin drops below fasting basal equilibrium (I < Ipb),
	// hepatic glucose output disinhibits promptly via fast plasma insulin I
	// (rather than 253-min delayed Id) up to a smooth bounded ceiling.
	// Strictly 1.000 for all I >= Ipb so fasting equilibrium and meal peaks
	// remain bit-for-bit identical.
	if l.Ipb > 0 && I < l.Ipb {
		deficitFrac := (l.Ipb - I) / l.Ipb
		if deficitFrac > 1.0 {
			deficitFrac = 1.0
		}
		subIpbLift := 1.0 + (3.0*SubIpbEGPDisinhibitionAtHalf)*deficitFrac/(deficitFrac+1.0)
		EGP *= subIpbLift
	}

	// Epinephrine EGP boost (β₂-adrenergic → cAMP → phosphorylase, separate
	// from glucagon receptor pathway but converges on same effector).
	// Clamp epiEffect to [0, 1] (dimensionless 0–1 effect compartment) and use
	// the STORED KEpiEGP parameter (wired in wireSubsystems) — falling back to
	// the literature 1.5 only when the stored value is unset (zero).
	epiEffect := endocrine.EpiEffect
	if epiEffect < 0 {
		epiEffect = 0
	} else if epiEffect > 1.0 {
		epiEffect = 1.0
	}
	if epiEffect > 0.01 {
		kepiEGP := l.KEpiEGP
		if kepiEGP <= 0 {
			kepiEGP = 0.50
		}
		epiEGPBoost := kepiEGP * epiEffect // Up to KEpiEGP mg/kg/min at full activation
		EGP += epiEGPBoost
	}

	// ─── DKA Starvation Response (Cortisol) ─────────────────────────────
	// Prolonged insulin deficiency triggers a stress response that actively
	// drives up EGP to match the massive passive renal clearance.
	if endocrine.CortisolEGPBoost > 1.0 {
		EGP *= endocrine.CortisolEGPBoost
	}

	// ─── Optimizer Kalman Adjustment ────────────────────────────────────
	// Add the slope-tracking offset (non-cumulative) learned from recent BG history
	EGP += egpOffset

	// Physiological ceiling: phosphorylase + G6Pase capacity limit
	// At full glycogen + max glucagon + max epi: ~5 mg/kg/min
	// This is now MOSTLY emergent (glycogen limits glycogenolysis, GNG is
	// rate-limited by substrate), but we keep a safety ceiling for numerical
	// stability during extreme counter-regulatory cascades.
	if EGP > 5.0 {
		EGP = 5.0
	}

	// Liver glucose effectiveness: high plasma glucose directly suppresses
	// net hepatic glucose output via mass action (glucose auto-inhibition).
	// This only suppresses production; it cannot cause disposal.
	// Clamped at zero to prevent EGP from going negative.
	//
	// T1D Insulin-Gating: The liver only senses high blood glucose if there
	// is sufficient insulin to trigger the intracellular signaling pathway.
	// If insulin is deficient (I < Ipb), the liver ignores the high BG and
	// continues to pump out glucose (which causes DKA in reality).
	// Liver glucose effectiveness: Dalla Man 2008/2014 T1D kp2 = 0.0007 min⁻¹
	// (Basu 2004; Tonelli/Kishore: hepatic glucose effectiveness is blunted in T1D).
	// T1D Insulin-Gating: If insulin is deficient (I < Ipb), auto-inhibition scales down.
	GpBasal := l.Gpb * l.VG
	const kp2T1D = 0.0007
	if Gp > GpBasal {
		glucoseAutoInhibit := kp2T1D * (Gp - GpBasal)

		if insulinRatio < 1.0 {
			glucoseAutoInhibit *= insulinRatio
		}

		EGP -= glucoseAutoInhibit
		if EGP < 0 {
			EGP = 0
		}
	} else if Gp < GpBasal {
		// Symmetric relief of glucose auto-inhibition below fasting anchor
		relief := kp2T1D * (GpBasal - Gp)
		if relief > 0.3 {
			relief = 0.3
		}
		EGP += relief
	}

	// FINAL PHYSIOLOGICAL FLOOR: net hepatic output L (=output.EGP below) can
	// never be negative — the liver does not act as a glucose sink via this
	// pathway (that is NHGU's separate term). A negative EGPOffset at/below
	// the fasting anchor (combined with the symmetric relief/suppression terms
	// above) could previously drive L < 0, silently deleting plasma glucose mass.
	if EGP < 0 {
		EGP = 0
	}

	// HEPATIC AUTOREGULATION: Removed.
	// The hardcoded brake at G>160 (and the G>=200 kill-switch) was a
	// biological hallucination. In T1D, without insulin the liver continues
	// to produce glucose even at BG=300+ (this drives DKA). The underlying
	// ODE mechanisms (insulin suppression, glycogen depletion, auto-inhibition
	// clamped at EGP>=0) naturally regulate hepatic output.

	output.EGP = EGP

	// =====================================================================
	// GLYCOGEN DYNAMICS: dGlycogen/dt
	// =====================================================================

	// Consumption: glycogenolysis depletes the store
	glycConsumption := EGP_glycogenolysis

	// Deposition: NHGU charges the store during meals
	// NHGU = Vmax × [portal glucose drive] × [insulin activation] × [capacity remaining]
	//
	// The (1 - Glycogen/GlycogenMax) term naturally makes NHGU drop to zero
	// as glycogen approaches capacity. This replaces GlycogenRepletionSignal.
	// ─── Extension 40b: NHGU Persistence via Glycogen Repletion Signal ───
	// Charges during meal absorption, decays afterwards.
	//
	// SMOOTH CHARGE/RELAX THRESHOLD (ODE audit, Bucket 2, Item 5): the old
	// strict `raExcess > sigma` flip-flop dropped to pure decay exactly at
	// `==`, giving a discontinuous derivative at the equilibrium
	// sigma == raExcess and RK4 chatter around it. The continuous form below
	// charges when raExcess >= sigma (equality is stationary) and relaxes
	// sigma toward raExcess (not toward 0) when above it — identical to the
	// legacy -sigma/120 decay whenever raExcess == 0 (fasting), same
	// attractor otherwise:
	//
	//	d(sigma)/dt = 0.5 * (raExcess - sigma)     if sigma <= raExcess
	//	            = -(sigma - raExcess) / 120    if sigma > raExcess
	Ra := gutOutput.Ra
	sigma := state[StateSigma]
	raExcess := Ra - 0.5
	if raExcess < 0 {
		raExcess = 0
	}
	derivs[StateSigma] = smoothChargeDecayRate(sigma, raExcess, 0.5, 40.0)

	GPortal := state[StateGPortal]
	portalGlucoseConc := 0.0
	if ctx.BW > 0 {
		portalGlucoseConc = GPortal / ctx.BW // mg/kg
	}

	// Calculate effective portal concentration that persists post-meal via Sigma
	// Kportal=0.5 means steady state portalGlucoseConc ≈ 2.0 * Ra
	effectivePortalConc := portalGlucoseConc + (2.0 * sigma)
	nhguDrive := effectivePortalConc / (effectivePortalConc + l.KmNHGUPortal)

	// Catalytic fructose-driven hepatic GK/GKRP cytosolic translocation state (B_125_60_f85).
	gkAct := state[StateHepaticGKAct]
	if gkAct < 0 {
		gkAct = 0
	} else if gkAct > 1.0 {
		gkAct = 1.0
	}
	fFlux := gutOutput.PortalFructoseFluxGh
	uGK := 0.0
	if fFlux > 0 {
		f2 := fFlux * fFlux
		uGK = f2 / (f2 + HepaticGKHalfSatGh*HepaticGKHalfSatGh)
	}
	if uGK >= gkAct {
		derivs[StateHepaticGKAct] = (uGK - gkAct) / HepaticGKTauOnMin
	} else {
		derivs[StateHepaticGKAct] = (uGK - gkAct) / HepaticGKTauOffMin
	}

	// Glucokinase plasma-glucose threshold: smoothly lowered from 105 -> 85 mg/dL by GKAct.
	gkFloor := HepaticGKBaseFloorMgDl - (HepaticGKBaseFloorMgDl-HepaticGKPrimedFloorMgDl)*gkAct
	gkGate := 0.0
	if G > gkFloor {
		gkGate = (G - gkFloor) / ((G - gkFloor) + 55.0)
	}

	// Insulin activation of glucokinase/glycogen synthase:
	// blunted (~0.25x) at basal-only insulinRatio <= 1.0, rising smoothly with exogenous meal insulin.
	nhguInsulinFactor := 0.25 * math.Min(1.0, math.Max(0.0, insulinRatio))
	if insulinRatio > 1.0 {
		excessIns := insulinRatio - 1.0
		nhguInsulinFactor = 0.25 + (0.75+l.KNHGUInsulin)*excessIns/(excessIns+1.2)
	}

	// Capacity factor: room remaining in the glycogen store.
	// When glycogen is full, capacityFactor = 0 and NHGU stops.
	// The old 0.30 floor was deleting mass: glucose was extracted from the
	// blood but the glycogen clamp at line 403 refused to store it.
	capacityFactor := 1.0 - Glycogen/l.GlycogenMax
	if capacityFactor < 0 {
		capacityFactor = 0
	}

	// Systemic hyperglycemia without portal glucose produces minimal NHGU unless insulin is elevated (Cherrington 1999; Moore 2012)
	systemicDrive := 0.0
	if G > 160.0 && insulinRatio > 1.0 {
		insAct := (insulinRatio - 1.0) / ((insulinRatio - 1.0) + 1.0)
		systemicDrive = 0.2 * insAct * (G - 160.0) / ((G - 160.0) + 100.0)
	}

	nhguRate := l.VmaxNHGU * (nhguDrive*gkGate + systemicDrive) * nhguInsulinFactor * capacityFactor * NHGUScale
	if gkAct > 0 {
		nhguRate *= 1.0 + HepaticGKGain*gkAct
	}
	endoFFA := state[StateEndoFFA]
	if endoFFA < 0 {
		endoFFA = 0
	} else if endoFFA > 1 {
		endoFFA = 1
	}
	if primed := 1.0 - endoFFA; primed > 0 {
		nhguRate *= 1.0 + EndoFFANHGUGain*primed
	}
	if l.SympNHGUInhib > 0 && endocrine.SympTone > 0 {
		nhguRate /= (1.0 + l.SympNHGUInhib*endocrine.SympTone)
	}
	if nhguRate > 5.0 {
		nhguRate = 5.0 // Physiological max NHGU allowed during massive meals
	}

	output.NHGUDisposal = nhguRate

	// Glycogen ODE
	derivs[StateGlycogen] = nhguRate - glycConsumption
	// Prevent glycogen from going below zero
	if Glycogen < 1.0 && derivs[StateGlycogen] < 0 {
		derivs[StateGlycogen] = 0
	}
	// Prevent glycogen from exceeding max
	if Glycogen >= l.GlycogenMax && derivs[StateGlycogen] > 0 {
		derivs[StateGlycogen] = 0
	}

	// =====================================================================
	// FPIA: First-Phase Insulin Absence (T1D-Specific)
	// =====================================================================
	// In T1D, destroyed beta cells cannot produce the rapid first-phase
	// insulin pulse that suppresses hepatic output within 2-5 min of eating.
	// The liver continues producing glucose at its current rate for 20-30 min
	// until exogenous insulin (bolus) acts via the slower SC pathway.
	// This creates the T1D-characteristic "double hit" spike.
	output.FPIABoost = 0.0
	if l.EnableFPIA && Ra > 0.5 {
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
		if bgGating > 0 {
			liverResponse := 0.25 * Ra / (Ra + 3.0)
			clampedX := math.Max(0.0, effectiveX)
			insulinSuppression := 50.0 / (clampedX + 50.0)
			output.FPIABoost = liverResponse * insulinSuppression * bgGating
		}
	}

	// =====================================================================
	// RENAL GLUCOSE EXCRETION
	// =====================================================================
	// SGLT2 saturation above ~160 mg/dL → glucose spills into urine
	// There is NO ceiling (no Michaelis-Menten) on excretion itself. 
	// The kidneys will filter out as much glucose as the blood contains.
	// It is the REABSORPTION (SGLT2) that saturates at TmG, which is what causes the spillover.
	output.RenalExcretion = 0.0
	
	threshold := l.RenalThreshold
	if threshold == 0 {
		threshold = 200.0
	}

	if G > threshold {
		slope := l.RenalSlope
		if slope == 0 {
			slope = 0.0005 * l.VG
		}
		deltaG := G - threshold
		output.RenalExcretion = slope * deltaG
	}

	return output, derivs
}
