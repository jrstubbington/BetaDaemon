package stubbington

// =============================================================================
// Gut Subsystem: Multi-Stream Digestion Model
// =============================================================================
//
// THE KEY PHASE 1 DELIVERABLE. Replaces the single-pool UVA/Padova stomach
// (Qsto1→Qsto2→Qgut) with a three-stream digestion model where each
// macronutrient has its own gastric emptying and intestinal absorption pathway.
//
// PROBLEM WITH THE OLD MODEL:
// The UVA/Padova model treats the stomach as a single pool with one emptying
// rate (kempt). Fat, protein, and fiber modify kempt via multiplicative factors.
// This creates several issues:
//   1. Fat and carb share a single emptying pipeline, so fat delays ALL glucose
//      appearance — but in reality, fat exits the stomach slower than carbs and
//      its CCK signal modulates carb emptying via a FEEDBACK mechanism, not a
//      shared rate constant
//   2. The duodenal brake is computed from total meal calories, not from actual
//      fat/protein reaching the duodenum. A rescue juice on top of a delayed
//      dinner gets the same brake as the dinner alone.
//   3. Protein gluconeogenesis is bolted on as a separate 3-compartment chain
//      (States 20-22) rather than being a native stream with its own transit
//
// THE MULTI-STREAM ARCHITECTURE:
//
//   Carb stream:  Qsto1_carb → Qsto2_carb → Qgut_carb → G_portal → Gp
//                 (solid→liquid→absorbed→portal→systemic)
//
//   Fat stream:   Qsto_fat → Qgut_fat → [CCK signal] → eliminated
//                 (stomach→duodenum→CCK→brake on carb kempt)
//
//   Protein:      Qsto_prot → Qgut_prot → P_hepatic → P_glucose → Gp
//                 (stomach→gut→liver GNG→glucose release→systemic)
//
// KEY INSIGHT: In this architecture, the duodenal brake is EMERGENT from the
// fat stream. When fat reaches the duodenum (Qgut_fat > 0), CCK/GLP-1 are
// released, which physically slows the pyloric valve for carbs. The more fat
// in the duodenum, the stronger the brake. This is the physiologically correct
// direction (fat→brake→carbs) vs. the old approach (total_kcal→modifier).
//
// References:
//   - Dalla Man C et al. 2006. "A system model of oral glucose absorption."
//     IEEE Trans BME.
//   - Hunt JN, Stubbs DF. 1975. "The volume and energy content of meals as
//     determinants of gastric emptying." J Physiol.
//   - Liddle RA. 1985. "CCK cells of the gastrointestinal tract."
//   - Hellström PM et al. 2006. "GLP-1 and CCK in nutrient-mediated gut-brain
//     signaling." Int J Obes.
//   - Conn JW, Newburgh LH. 1936. "The glycemic response to isoglucogenic
//     quantities of protein and carbohydrate." J Clin Invest.

// GutSubsystem holds parameters for multi-stream digestion.
type GutSubsystem struct {
	// ─── Carb Stream Parameters ─────────────────────────────────────────

	// Gastric emptying (Dalla Man double-tanh kempt function)
	Kmax float64 // Maximum emptying rate (1/min) — fed state
	Kmin float64 // Minimum emptying rate (1/min) — post-fed slowing
	KGri float64 // Grinding rate: solid→liquid transfer (1/min)
	B    float64 // kempt transition midpoint parameter (fraction of D)
	C    float64 // kempt transition width parameter (fraction of D)
	D    float64 // Initial total meal dose for kempt calculation (mg)

	// Intestinal absorption
	BaseKabs float64 // Base intestinal absorption rate (1/min)
	Kabs     float64 // Current effective absorption rate (modified by GI)

	// Bioavailability
	F float64 // Fraction of ingested carbs reaching systemic circulation

	// Portal transit
	KPortal         float64 // Portal→systemic transit rate (1/min)
	FBaseExtract    float64 // Baseline hepatic extraction fraction (0.10)
	FInsulinExtract float64 // Additional extraction at high insulin (0.20)

	// GI modulation
	EnableDynamicGI bool
	GIGastricBoost  float64 // Current GI-based gastric emptying multiplier

	// ─── Fat Stream Parameters ──────────────────────────────────────────

	// Fat gastric emptying is much slower than carbs
	KemptFat float64 // Fat gastric emptying rate (1/min), ~0.008 (t½ ≈ 87 min)
	KabsFat  float64 // Fat intestinal absorption rate (1/min), ~0.010

	// CCK brake parameters
	CCKHalfSat  float64 // Duodenal fat mass for 50% brake (mg), default 5000
	CCKMaxBrake float64 // Maximum emptying reduction from CCK (fraction, 0.6 = 60% reduction)

	// ─── Protein Stream Parameters ──────────────────────────────────────

	// Protein empties at intermediate rate between carb and fat
	KemptProt float64 // Protein gastric emptying rate (1/min), ~0.015
	KabsProt  float64 // Protein intestinal absorption rate (1/min), ~0.010

	// Gluconeogenesis (GNG) transit chain
	ProteinGNGFraction float64 // Fraction of protein→glucose (0.50, Conn 1936)
	KProtGNG1          float64 // Amino acid→hepatic processing rate (1/min)
	KProtGNG2          float64 // Hepatic processing→glucose release rate (1/min)

	// ─── 4. Glycemic-Dependent Motility (Vagus Nerve Feedback) ──────────
	// Hyperglycemia drastically slows down gastric emptying, while hypoglycemia
	// accelerates it. This prevents the model from dumping food too fast when
	// the starting BG is already high.
	// glycemicMotility := 1.0 - 0.5*(G-100.0)/100.0
	// if glycemicMotility < 0.3 {
	// 	glycemicMotility = 0.3 // Maximum slowing during extreme hyperglycemia
	// } else if glycemicMotility > 1.5 {
	// 	glycemicMotility = 1.5 // Maximum acceleration during hypoglycemia
	// }

	// ─── COMBINED MODULATORS ────────────────────────────────────────────
	EnableCircadianGastric bool

	// ─── Meal Tracking (runtime state, not ODE) ─────────────────────────
	CurrentMealDose float64 // Meal carb amount used for kempt calculation (mg)

	// Body weight and insulin references for portal extraction
	BW  float64 // Body weight (kg)
	Ipb float64 // Basal plasma insulin (pmol/L)

	// Fiber state (modifies carb absorption)
	FiberSlowing float64 // Current fiber-induced Kabs reduction factor
}

// AddMeal partitions a meal's macronutrients into their respective streams.
//
// This replaces the UvaPadova AddMeal method for the gut subsystem. Each
// macronutrient goes into its own stomach compartment:
//   - Complex carbs → Qsto1_carb (solid stomach, needs grinding)
//   - Simple sugars → Qsto2_carb (liquid, skips grinding)
//   - Fat → Qsto_fat (separate slow emptying)
//   - Protein → Qsto_prot (intermediate emptying)
//
// Returns the TEF (thermic effect of food) energy to charge into the TEF
// state for the disposal subsystem.
func (g *GutSubsystem) AddMeal(state []float64, totalCarbs, sugars, fat, protein, fiber, glycemicIndex float64) float64 {
	return g.AddMealWithMealContext(state, totalCarbs, sugars, fat, protein, fiber, glycemicIndex, 0, 0)
}

// AddMealWithMealContext partitions a meal chunk using meal-level fat and solid mass context
// so multi-minute meal chunking routes the exact same fraction into StateQsto_LipidBound as
// a single unchunked meal call. When totalMealFatG == 0 (legacy 6-arg callers), it falls back
// to cumulative stomach fat (StateQstoFat/1000 + fat) and re-equilibrates existing fundus carbs.
func (g *GutSubsystem) AddMealWithMealContext(state []float64, totalCarbs, sugars, fat, protein, fiber, glycemicIndex, totalMealFatG, totalMealSolidG float64) float64 {
	// Partition carbs and apply bioavailability F (fraction that passes gut barrier)
	complexCarbs := totalCarbs - sugars
	if complexCarbs < 0 {
		complexCarbs = 0
	}

	cumulativeStomachFatG := state[StateQstoFat]/1000.0 + fat
	effectiveFatG := cumulativeStomachFatG
	if totalMealFatG > effectiveFatG {
		effectiveFatG = totalMealFatG
	}

	// Calculate how much of the carbohydrate mass is physically trapped by high dietary fat
	lipidBoundFraction := 0.0
	if effectiveFatG > 20.0 {
		lipidBoundFraction = (effectiveFatG - 20.0) / 140.0
		if lipidBoundFraction > 0.40 {
			lipidBoundFraction = 0.40 // Max 40% of complex carbs trapped in lipid phase
		}
	}

	freeCarbs := complexCarbs * (1.0 - lipidBoundFraction)
	boundCarbs := complexCarbs * lipidBoundFraction

	// For 6-arg chunked callers (where earlier chunks saw <20g stomach fat before later chunks pushed
	// cumulative stomach fat >20g), shift fundus carbs into LipidBound so chunking stays mass-consistent.
	if totalMealFatG <= 0 && lipidBoundFraction > 0 && state[StateQsto1Carb] > 0 {
		totalFundusPool := state[StateQsto1Carb] + state[StateQsto_LipidBound]
		desiredBound := totalFundusPool * lipidBoundFraction
		if desiredBound > state[StateQsto_LipidBound] {
			shift := desiredBound - state[StateQsto_LipidBound]
			if shift > state[StateQsto1Carb] {
				shift = state[StateQsto1Carb]
			}
			state[StateQsto1Carb] -= shift
			state[StateQsto_LipidBound] += shift
		}
	}

	// Route full carb masses to stomach compartments; intestinal bioavailability g.F (0.90)
	// is applied once at systemic absorption (ComputeDerivatives: Ra = fBio * actualAbsorptionFlux / BW).
	state[StateQsto1Carb] += freeCarbs * 1000.0
	state[StateQsto2Carb] += sugars * 1000.0

	// Route the trapped dough to a new Lipid-Bound state (Peak 2)
	state[StateQsto_LipidBound] += boundCarbs * 1000.0

	// Fat → own compartment
	state[StateQstoFat] += fat * 1000.0

	// Protein → own compartment
	state[StateQstoProt] += protein * 1000.0

	// Update meal dose for kempt calculation
	// Mass-weighted: stacking meals accumulates
	existingStomach := state[StateQsto1Carb] + state[StateQsto1_Antrum] + state[StateQsto_LipidBound] + state[StateQsto2Carb]
	newCarbsMg := totalCarbs * 1000.0

	if existingStomach < 100.0 || newCarbsMg > 5000.0 {
		// If stomach is empty OR a significant new snack is eaten (> 5g carbs),
		// treat this as a fresh meal and reset the dose to trigger a new lag phase
		// (resetting D to Qsto puts the double-tanh curve back into Kmax mode).
		g.CurrentMealDose = existingStomach + newCarbsMg
	} else if newCarbsMg > 0 {
		// For tiny micro-snacks (e.g. 1 Skittle), just add to the dose to avoid
		// instantly dumping the stomach.
		g.CurrentMealDose += newCarbsMg
	}

	// Apply GI modulation (carb-specific — fat and protein are unaffected)
	if g.EnableDynamicGI && totalCarbs > 0 && glycemicIndex > 0 {
		glycemicSpeed := GIToKabsMultiplier(glycemicIndex)
		newKabs := g.BaseKabs * glycemicSpeed

		// Mass-weighted average with existing gut contents
		existingGut := state[StateQgutCarb] / 1000.0
		if existingGut > 1.0 {
			g.Kabs = (g.Kabs*existingGut + newKabs*totalCarbs) / (existingGut + totalCarbs)
		} else {
			g.Kabs = newKabs
		}

		g.GIGastricBoost = GIToGastricBoost(glycemicIndex)
	}

	// Fiber: modifies carb absorption rate (viscosity slowing)
	if fiber > 0 && totalCarbs > 0 {
		fiberRatio := fiber / totalCarbs
		// Max 35% reduction at very high fiber (>0.5 g fiber per g carb)
		g.FiberSlowing = 0.35 * fiberRatio / (fiberRatio + 0.3)
	}

	// Gastric flush: liquid sugars wash down delayed solid chyme.
	// Previously this mutated StateQgutFat directly (*= 0.60), which
	// violated Conservation of Mass by deleting physical fat matter.
	// The CCK brake signal is now handled entirely by the ODE loop
	// (intestinalBrake in ComputeDerivatives), so no state mutation is needed.

	// TEF charge (thermic effect of food)
	// Protein: 25% of calories, Carbs: 7.5%, Fat: 1.5% (Westerterp 2004)
	thermicKcal := protein*4.0*0.25 + totalCarbs*4.0*0.075 + fat*9.0*0.015
	return thermicKcal
}

// ComputeDerivatives calculates the instantaneous fluxes for the gut subsystem.
func (g *GutSubsystem) ComputeDerivatives(state []float64, ctx *StepContext,
	insulinDelayed float64, G float64) (GutOutput, [NumStates]float64) {

	var derivs [NumStates]float64
	var output GutOutput

	// Read carb stream states
	Qsto1_Fundus := state[StateQsto1Carb]
	Qsto2 := state[StateQsto2Carb]
	Qgut := state[StateQgutCarb]
	GPortal := state[StateGPortal]
	
	// Read new carb states
	Qsto1_Antrum := state[StateQsto1_Antrum]
	Qsto_LipidBound := state[StateQsto_LipidBound]

	// Read fat stream states
	QstoFat := state[StateQstoFat]
	QgutFat := state[StateQgutFat]

	// Read protein stream states
	QstoProt := state[StateQstoProt]
	QgutProt := state[StateQgutProt]
	PHepatic := state[StatePHepatic]
	PGlucose := state[StatePGlucose]

	// Read Ghrelin / Fasting state
	Ghrelin := state[StateGhrelin]

	// Read FFA state
	FFA := state[StatePlasmaFFA]

	Qsto := Qsto1_Fundus + Qsto1_Antrum + Qsto_LipidBound + Qsto2

	// =====================================================================
	// CARB STREAM: Solid → Liquid → Gut → Portal → Systemic
	// =====================================================================

	// ─── Intestinal Brake (CCK & GLP-1) ─────────────────────────────────
	fatBrake := 0.0
	if QgutFat > 100.0 {
		fatBrake = g.CCKMaxBrake * (QgutFat / (QgutFat + g.CCKHalfSat))
	}

	carbBrake := 0.0
	if Qgut > 100.0 {
		carbBrake = 0.35 * (Qgut / (Qgut + 30000.0))
	}

	totalBrake := fatBrake + carbBrake

	// ─── Circadian Modulation ───────────────────────────────────────────
	circadianSlowing := 1.0
	if g.EnableCircadianGastric && ctx.WallClockHour >= 0 {
		// nadirHour = 20.0 (8 PM), amplitude = 0.20 (20% slower)
		// Goo et al. 1987: Gastric emptying is slower in the evening.
		circadianSlowing = CircadianGastricFactor(ctx.WallClockHour, 0.20, 20.0)
	}

	if totalBrake > 0.65 {
		totalBrake = 0.65
	}

	intestinalBrake := 1.0 - totalBrake
	output.CCKSignal = totalBrake

	// ─── Glycemic Motility ──────────────────────────────────────────────
	// Horowitz 1996 / Schvarcz 1997: acute hyperglycemia slows gastric emptying ~25-40%.
	glycemicMotility := 1.0 - 0.40*(G-100.0)/125.0
	if glycemicMotility < 0.60 {
		glycemicMotility = 0.60
	} else if glycemicMotility > 1.35 {
		glycemicMotility = 1.35
	}

	// ─── Gastric Composition Brake (Immediate Lag Extension) ────────────
	gastricFatBrake := 1.0
	totalStomachMass := Qsto1_Fundus + Qsto1_Antrum + Qsto_LipidBound + Qsto2 + QstoFat + QstoProt
	if QstoFat > 0 {
		fatGrams := QstoFat / 1000.0
		maxFatPenalty := 0.50
		fatHalfMax := 30.0
		fatFactor := fatGrams / (fatGrams + fatHalfMax)
		gastricFatBrake = 1.0 - (maxFatPenalty * fatFactor)
	}

	gastricProteinBrake := 1.0
	if QstoProt > 0 {
		totalMass := totalStomachMass
		if totalMass < 10.0 {
			totalMass = 10.0
		}
		protRatio := QstoProt / totalMass
		gastricProteinBrake = 1.0 - (protRatio * 0.5)
	}

	// ─── Fasting / Hunger Accelerator ───────────────────────────────────
	// When fasted, stomach grinds slightly faster and ignores emptying brakes.
	// Ghrelin ranges from 0.0 (fed) to 1.0 (fasted)
	ghrelinGrindBoost := 1.0 + (0.3 * Ghrelin) // Up to 30% faster grinding when fully fasted (was 2x)
	fastingBrakeOverride := Ghrelin * 0.20     // Ignore up to 20% of brakes when starving (was 80%)

	// ─── LOW PASS FILTER (Stomach & Pyloric Brake Inertia) ──────────────
	// Find the strongest physical brake target
	targetPhysicalConstraint := intestinalBrake
	if gastricFatBrake < targetPhysicalConstraint {
		targetPhysicalConstraint = gastricFatBrake
	}
	if gastricProteinBrake < targetPhysicalConstraint {
		targetPhysicalConstraint = gastricProteinBrake
	}

	// Apply Fasting Override: When starving, the stomach ignores most brakes
	targetPhysicalConstraint = targetPhysicalConstraint + (1.0-targetPhysicalConstraint)*fastingBrakeOverride

	// Apply GI Boost as a smooth scalar multiplier (removes the binary cliff)
	if g.GIGastricBoost > 0 {
		targetPhysicalConstraint *= g.GIGastricBoost
	}

	// targetPhysicalConstraint is ~1.0 (wide open) to ~0.25 (clamped)
	// We define the ODE state StatePyloricBrake as the "Brake Strength" (0.0 to 0.75)
	// so that when the state is initialized to 0.0, the stomach is wide open.
	//
	// CLAMP: the brake target B = 1 - c is bounded to [0, 1]. The GI gastric
	// boost (GIGastricBoost, up to 2.0× at GI=100) multiplies c and can push
	// targetPhysicalConstraint above 1.0, driving the target brake strength
	// NEGATIVE — which would reverse-integrate the pyloric brake state below
	// zero (an open sphincter cannot be "more than fully open").
	targetBrakeStrength := 1.0 - targetPhysicalConstraint
	if targetBrakeStrength < 0 {
		targetBrakeStrength = 0
	} else if targetBrakeStrength > 1 {
		targetBrakeStrength = 1
	}
	actualBrakeStrength := state[StatePyloricBrake]
	
	tauBrake := 12.0 // roughly 10-15 minute physiological latency
	derivs[StatePyloricBrake] = (targetBrakeStrength - actualBrakeStrength) / tauBrake
	
	actualPhysicalConstraint := 1.0 - actualBrakeStrength

	// ─── Solid → Liquid Grinding ────────────────────────────────────────
	envGrindModifier := ghrelinGrindBoost * glycemicMotility

	effectiveKGri := g.KGri * envGrindModifier * circadianSlowing
	if g.GIGastricBoost > 0 {
		effectiveKGri *= g.GIGastricBoost
	}

	// ─── Emergent Lag Phase: The Peristaltic Erlang Chain ───────────────
	// StateQsto1Carb (Fundus) -> StateQsto1_Antrum -> StateQsto2 (Liquid)
	// When fasted, the stomach is empty and lacks tone, so food falls rapidly through the fundus.
	baseFundusTransit := 0.04 // ~25 minute transit time (fed state)
	fastingFundusBoost := 1.0 + (5 * Ghrelin) // Up to 5x faster transit when fully fasted (10 min transit)
	fundusTransitRate := baseFundusTransit * fastingFundusBoost
	fundusToAntrum := fundusTransitRate * Qsto1_Fundus

	// Grinding only happens to food that has reached the Antrum
	activeGrindingMass := Qsto1_Antrum
	if activeGrindingMass > 60000.0 {
		activeGrindingMass = 60000.0
	}
	grindingRate := effectiveKGri * activeGrindingMass
	
	// ─── Emergent Biphasic Emptying: Lipid-Bound Pool Release ───────────
	// Release the trapped carbs proportionally as the fat empties from the stomach
	fatEmptyingRate := g.KemptFat * QstoFat
	boundCarbRelease := 0.0
	if QstoFat > 0 {
		releaseFraction := fatEmptyingRate / QstoFat
		boundCarbRelease = releaseFraction * Qsto_LipidBound
	}

	dQsto_LipidBound_dt := -boundCarbRelease
	dQsto1_Fundus_dt := boundCarbRelease - fundusToAntrum
	dQsto1_Antrum_dt := fundusToAntrum - grindingRate

	// ─── Gastric Emptying Rate (kempt) ──────────────────────────────────
	// Pure emergent "brake-only" model.
	// We start with a flat, maximal baseline emptying rate (Kmax). The explicit
	// physiological brakes (CCK, GLP-1, Fat, Protein) will dynamically slow this down.
	/*
		// --- Commented out Dalla Man phenomenological curve ---
		D := g.CurrentMealDose
		if D < 1000.0 {
			D = math.Max(Qsto, 1000.0)
		}

		b_frac := g.B
		if b_frac <= 0 {
			b_frac = 0.82
		}
		c_frac := g.C
		if c_frac <= 0 {
			c_frac = 0.13
		}

		alphaK := 5.0 / (2.0 * D * (1.0 - b_frac))
		betaK := 5.0 / (2.0 * D * c_frac)

		baselineKempt := g.Kmin + (g.Kmax-g.Kmin)/2.0*(math.Tanh(alphaK*(Qsto-b_frac*D))-math.Tanh(betaK*(Qsto-c_frac*D))+2.0)
	*/
	baselineKempt := g.Kmax

	activeEmptying := baselineKempt - g.Kmin

	// Combine environmental modifiers (Ghrelin + Glycemic)
	// (ghrelinBoost removed, we now use glycemicMotility directly below)

	// Apply the actual inertial physical constraints ONLY to the active emptying above Kmin.
	// This protects g.Kmin as a "hard floor" so that digestion doesn't stall completely.
	activeEmptying *= actualPhysicalConstraint

	// Apply environmental modifiers (Glycemic/Circadian) to the TOTAL rate
	kempt := (g.Kmin + activeEmptying) * glycemicMotility * circadianSlowing

	dQsto2dt := grindingRate - kempt*Qsto2

	// ─── Intestinal Carb Absorption (with SGLT1 Saturation) ─────────────
	effectiveKabs := g.Kabs
	if g.FiberSlowing > 0 {
		effectiveKabs *= (1.0 - g.FiberSlowing)
	}

	// Calculate the raw mass trying to leave the gut (mg/min)
	rawAbsorptionFlux := effectiveKabs * Qgut

	// Calculate the physical limit of the SGLT1 transporters (mg/min)
	// BW * 18.0 mg/kg/min gives the absolute max mg/min the body can absorb
	// (roughly 1.0-1.5g of glucose per minute for an average adult)
	maxFluxLimit := 18.0 * g.BW

	// Apply Michaelis-Menten saturation to the flux
	actualAbsorptionFlux := maxFluxLimit * rawAbsorptionFlux / (rawAbsorptionFlux + maxFluxLimit)

	// Update the ODE using the SATURATED flux to preserve Conservation of Mass
	dQgutdt := kempt*Qsto2 - actualAbsorptionFlux

	// ─── Glucose Appearance Rate ────────────────────────────────────────
	// Apply intestinal enterocyte bioavailability F (~0.90, Dalla Man 2007/2014)
	fBio := g.F
	if fBio <= 0 {
		fBio = 0.90
	}
	Ra := fBio * actualAbsorptionFlux / g.BW

	// ─── Portal Transit + Hepatic First-Pass Extraction ─────────────────
	// Glucose from carb absorption enters the portal vein and transits
	// through the liver. The liver extracts a fraction (insulin-dependent)
	// during first-pass, routing it to glycogen synthesis (glucokinase).
	// The liver extraction is handled explicitly by the LiverSubsystem's NHGU
	// calculation. Using fExtract here would double-count hepatic extraction!
	fExtract := 0.0

	dGPortaldt := Ra*g.BW - g.KPortal*GPortal

	// Glucose arriving in systemic circulation after hepatic extraction
	portalRa := (1.0 - fExtract) * g.KPortal * GPortal / g.BW

	// =====================================================================
	// FAT STREAM: Stomach → Duodenum → CCK signal → Eliminated
	// =====================================================================
	//
	// Fat does NOT produce glucose. Its sole role is producing the CCK/GLP-1
	// brake signal that modulates carb emptying. Fat in the duodenum also
	// contributes to FFA substrate competition (modeled in disposal via
	// the meal resistance factor in Phase 3).
	dQstoFatdt := -g.KemptFat * QstoFat
	dQgutFatdt := g.KemptFat*QstoFat - g.KabsFat*QgutFat // KabsFat = fat absorption/removal

	// =====================================================================
	// PROTEIN STREAM: Stomach → Gut → Hepatic GNG → Glucose Release
	// =====================================================================
	//
	// Amino acids from dietary protein undergo hepatic gluconeogenesis,
	// producing glucose that appears in plasma 3-5 hours after ingestion.
	// ~50% of ingested protein is converted to glucose (Conn & Newburgh 1936).
	// The 3-compartment transit chain produces the characteristic slow,
	// sustained glucose appearance from protein-heavy meals.
	dQstoProtdt := -g.KemptProt * QstoProt
	dQgutProtdt := g.KemptProt*QstoProt - g.KabsProt*QgutProt

	// Only the GNG fraction enters the hepatic processing chain
	gngInput := g.ProteinGNGFraction * g.KabsProt * QgutProt
	dPHepaticdt := gngInput - g.KProtGNG1*PHepatic
	dPGlucosedt := g.KProtGNG1*PHepatic - g.KProtGNG2*PGlucose

	// Protein glucose appearance (from liver, NOT subject to portal extraction)
	RaProtein := g.KProtGNG2 * PGlucose / g.BW

	// =====================================================================
	// Write Derivatives
	// =====================================================================
	derivs[StateQsto1Carb] = dQsto1_Fundus_dt
	derivs[StateQsto1_Antrum] = dQsto1_Antrum_dt
	derivs[StateQsto_LipidBound] = dQsto_LipidBound_dt
	derivs[StateQsto2Carb] = dQsto2dt
	derivs[StateQgutCarb] = dQgutdt
	derivs[StateGPortal] = dGPortaldt
	derivs[StateQstoFat] = dQstoFatdt
	derivs[StateQgutFat] = dQgutFatdt
	derivs[StateQstoProt] = dQstoProtdt
	derivs[StateQgutProt] = dQgutProtdt
	derivs[StatePHepatic] = dPHepaticdt
	derivs[StatePGlucose] = dPGlucosedt

	// ─── Ghrelin / Fasting ODE ──────────────────────────────────────────
	// Smooth Hill equation transition instead of a hard if/else cliff.
	// The boolean cliff caused RK4 slope discontinuities at the 20g boundary,
	// producing violent micro-oscillations in insulin absorption multipliers.
	totalDigestingMass := totalStomachMass + Qgut + QgutFat + QgutProt
	satietyFactor := totalDigestingMass / (totalDigestingMass + 10000.0)
	targetGhrelin := 1.0 - satietyFactor
	tauGhrelin := 120.0 - (90.0 * satietyFactor) // Smoothly shifts from 120m (fasted) to 30m (fed)
	derivs[StateGhrelin] = (targetGhrelin - Ghrelin) / tauGhrelin

	// ─── Plasma FFA ODE (Randle Cycle / MIIR) ───────────────────────────
	// 1. Exogenous: Fat absorption increases FFA pool.
	// 2. Endogenous (Lipolysis): Fasting / low insulin drives fat breakdown.
	// Pool decays with tau ~4 hours.

	lipolysis := 0.0
	// 1. Low Insulin Drive (absolute drop below basal)
	if insulinDelayed < g.Ipb && g.Ipb > 0 {
		lipolysis += 10.0 * ((g.Ipb - insulinDelayed) / g.Ipb)
	}
	
	// 2. Fasting/Starvation Drive (Ghrelin)
	// Even if basal insulin is steady, deep fasting releases FFA to spare glucose for the brain.
	// Calibrated so fasting steady-state FFA ≈ 450 mg (lipolysis=1.5, tau=300 → 1.5*300=450).
	lipolysis += 1.5 * Ghrelin
	
	// 3. Active Clearance: Insulin accelerates FFA clearance (momentum shift from fat to carb oxidation).
	// Basal clearance tau is ~5 hours (300.0). High insulin can drop this to < 30 mins.
	// We allow high insulin to rapidly clear FFA. Because `insulinDelayed` naturally lags by 40-60 mins,
	// this creates a perfect physiological delay: the resistance holds strong for the first hour,
	// then rapidly collapses as insulin peaks, preventing the optimizer from panic-overdosing.
	insulinRatio := 1.0
	if g.Ipb > 0 {
		insulinRatio = insulinDelayed / g.Ipb
	}
	if insulinRatio < 1.0 {
		insulinRatio = 1.0
	}
	// Cap removed: a large bolus (e.g. 10x basal) will drop tau to 30 mins, sweeping FFA away.
	if insulinRatio > 15.0 {
		insulinRatio = 15.0 // Absolute safety floor (tau = 20 mins)
	}
	
	clearanceTau := 300.0 / insulinRatio

	// Exogenous fat entering plasma must be scaled from raw milligrams to relative FFA pool units.
	// 0.015 calibration: 30g fat adds ~216 to the FFA pool (dropping sensitivity from ~52% to ~42%).
	dFFAdt := (g.KabsFat * QgutFat * 0.015) + lipolysis - (FFA / clearanceTau)
	derivs[StatePlasmaFFA] = dFFAdt

	// =====================================================================
	// Output Assembly
	// =====================================================================
	output.Ra = Ra
	output.RaProtein = RaProtein
	output.PortalRa = portalRa
	output.Qsto = Qsto
	output.EffectiveRa = portalRa + RaProtein // Total glucose entering systemic plasma
	output.QgutFat = QgutFat
	output.TotalStomachMass = totalStomachMass
	output.QgutCarb = Qgut
	output.FFA = FFA

	return output, derivs
}
