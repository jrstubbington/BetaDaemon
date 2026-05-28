package stubbington

import "math"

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

	// ─── Circadian Modifiers ────────────────────────────────────────────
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
	// Partition carbs and apply bioavailability F (fraction that passes gut barrier)
	complexCarbs := totalCarbs - sugars
	if complexCarbs < 0 {
		complexCarbs = 0
	}
	state[StateQsto1Carb] += complexCarbs * g.F * 1000.0 // mg
	state[StateQsto2Carb] += sugars * g.F * 1000.0       // mg

	// Fat → own compartment
	state[StateQstoFat] += fat * 1000.0

	// Protein → own compartment
	state[StateQstoProt] += protein * 1000.0

	// Update meal dose for kempt calculation
	// Mass-weighted: stacking meals accumulates
	existingStomach := state[StateQsto1Carb] + state[StateQsto2Carb]
	newCarbsMg := totalCarbs * 1000.0

	if existingStomach < 100.0 || newCarbsMg > existingStomach {
		// If stomach is empty OR the new meal is larger than the leftovers,
		// treat this as a fresh meal and reset the dose to trigger a new lag phase.
		g.CurrentMealDose = existingStomach + newCarbsMg
	} else {
		// For small snacks during active digestion, just add to the dose.
		// This prevents a single Skittle from halting an active stomach.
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

	// Gastric flush: liquid sugars wash down delayed solid chyme
	if complexCarbs <= 0 && sugars > 0 {
		existingQsto1 := state[StateQsto1Carb]
		if existingQsto1 > 100.0 {
			// Liquid reduces the effective delay on existing solids
			// by washing fat/protein past duodenal receptors
			// (modeled as partial CCK signal reduction — fat in duodenum
			// drops by 40% from the flush)
			existingFatInGut := state[StateQgutFat]
			if existingFatInGut > 100.0 {
				state[StateQgutFat] *= 0.60 // 40% reduction in CCK signal
			}
		}
	}

	// TEF charge (thermic effect of food)
	// Protein: 25% of calories, Carbs: 7.5%, Fat: 1.5% (Westerterp 2004)
	thermicKcal := protein*4.0*0.25 + totalCarbs*4.0*0.075 + fat*9.0*0.015
	return thermicKcal
}

// ComputeDerivatives calculates all gut subsystem ODE derivatives.
//
// The three nutrient streams are computed independently. The fat stream
// produces a CCK signal that modulates carb gastric emptying — this is
// the key architectural difference from the UVA/Padova model.
//
// Parameters:
//   - state: full ODE state vector
//   - ctx: shared step context
//   - insulinDelayed: Id for portal extraction insulin dependence (pmol/L)
func (g *GutSubsystem) ComputeDerivatives(state []float64, ctx *StepContext,
	insulinDelayed float64) (GutOutput, [NumStates]float64) {

	var derivs [NumStates]float64
	var output GutOutput

	// Read carb stream states
	Qsto1 := state[StateQsto1Carb]
	Qsto2 := state[StateQsto2Carb]
	Qgut := state[StateQgutCarb]
	GPortal := state[StateGPortal]

	// Read fat stream states
	QstoFat := state[StateQstoFat]
	QgutFat := state[StateQgutFat]

	// Read protein stream states
	QstoProt := state[StateQstoProt]
	QgutProt := state[StateQgutProt]
	PHepatic := state[StatePHepatic]
	PGlucose := state[StatePGlucose]

	Qsto := Qsto1 + Qsto2

	// =====================================================================
	// CARB STREAM: Solid → Liquid → Gut → Portal → Systemic
	// =====================================================================

	// ─── Intestinal Brake (CCK & GLP-1) ─────────────────────────────────
	// Fat (CCK) and Carbs (GLP-1) in the duodenum trigger a feedback loop
	// that slows gastric motility. This prevents massive high-carb meals
	// from emptying instantly without a brake.
	intestinalBrake := 1.0

	fatBrake := 0.0
	if QgutFat > 100.0 {
		fatBrake = g.CCKMaxBrake * (QgutFat / (QgutFat + g.CCKHalfSat))
	}

	carbBrake := 0.0
	if Qgut > 100.0 {
		// GLP-1/GIP brake. Assumes half-sat at 15g (15000mg) of carbs in the gut.
		// Max carb brake is 55% reduction to prevent completely stopping food appearance.
		carbBrake = 0.55 * (Qgut / (Qgut + 15000.0))
	}

	totalBrake := fatBrake + carbBrake
	if totalBrake > 0.95 {
		totalBrake = 0.95 // Cap at 95% total reduction (maintaining at least 5% motility)
	}

	intestinalBrake = 1.0 - totalBrake
	output.CCKSignal = totalBrake

	// ─── Gastric Composition Brake (Immediate Lag Extension) ────────────
	// The Dalla Man lag phase is ~4 minutes (tuned for liquid meals).
	// For solid mixed meals, fat in the stomach immediately slows gastric
	// motility and extends the lag phase, long before it reaches the duodenum.
	gastricFatBrake := 1.0
	totalStomachMass := Qsto1 + Qsto2 + QstoFat + QstoProt
	if totalStomachMass > 100.0 && QstoFat > 0 {
		fatRatio := QstoFat / totalStomachMass
		// E.g., 30% fat meal -> 1.0 - 0.45 = 0.55 brake -> 45% reduction
		gastricFatBrake = 1.0 - (fatRatio * 1.5)
		if gastricFatBrake < 0.20 {
			gastricFatBrake = 0.20 // Cap at 80% reduction
		}
	}

	// ─── Solid → Liquid Grinding ────────────────────────────────────────
	// Grinding is a constant mechanical process, but solid food has a lag phase
	// (receptive relaxation and initial trituration) before it reaches the antral mill.
	// We model this physiological lag using a smooth time-based activation curve
	// based on the time since the meal.
	lagPhase := 1.0
	if ctx.TimeSinceMeal >= 0 {
		// Minimum grinding is 10% to prevent deadlock. Ramps up to 100% over ~30 mins.
		// A snack resetting TimeSinceMeal correctly mimics physiological receptive relaxation.
		lagPhase = 0.10 + 0.90*(1.0-math.Exp(-ctx.TimeSinceMeal/15))
	}

	// ─── Zero-Order Volumetric Grinding Limit ───────────────────────────
	// The pyloric mill has a maximum volumetric capacity for grinding solid food.
	// Massive meals saturate this capacity, causing them to grind at a constant
	// maximum rate (zero-order) rather than emptying exponentially fast.
	// We apply the gastric fat brake to grinding, but let the intestinal brake
	// primarily govern the pyloric valve (kempt), preventing double-damping.
	effectiveKGri := g.KGri * gastricFatBrake * lagPhase

	grindingRate := effectiveKGri * Qsto1
	maxGrindingRate := 1000.0 // mg/min (60g/hour max solid grinding capacity)
	if grindingRate > maxGrindingRate {
		grindingRate = maxGrindingRate
	}

	dQsto1dt := -grindingRate

	// ─── Gastric Emptying Rate (kempt) ──────────────────────────────────
	// In the Stubbington model, we do NOT use the artificial Dalla Man double-tanh
	// curve to simulate the Fast-Slow-Fast emptying phases. Instead, we let the
	// emergent physics of the intestinal brake (CCK/GLP-1) dynamically close the
	// pyloric valve when food reaches the duodenum, naturally creating the slow phase.
	// Therefore, the baseline active emptying is always fully open (1.0), and gets
	// restricted downstream by the brakes.
	activeEmptying := (g.Kmax - g.Kmin)

	// GI-dependent gastric boost (high-GI liquids accelerate pyloric relaxation)
	// Apply ONLY to the active emptying phase so we don't blow open the baseline pyloric seal (Kmin leak)
	if g.GIGastricBoost > 0 {
		activeEmptying *= g.GIGastricBoost
	}

	// Apply brakes ONLY to the active emptying phase. The baseline pyloric seal
	// (Kmin leak) represents liquids squeezing past the closed valve, which cannot
	// be completely paralyzed by CCK/GLP-1.
	activeEmptying *= intestinalBrake * gastricFatBrake

	kempt := g.Kmin + activeEmptying

	// Circadian gastric modulation (nighttime slowing)
	if g.EnableCircadianGastric && ctx.WallClockHour >= 0 {
		kempt *= CircadianGastricFactor(ctx.WallClockHour, 0.50, 3.0)
	}

	dQsto2dt := grindingRate - kempt*Qsto2

	// ─── Intestinal Carb Absorption ─────────────────────────────────────
	effectiveKabs := g.Kabs
	if g.FiberSlowing > 0 {
		effectiveKabs *= (1.0 - g.FiberSlowing)
	}
	dQgutdt := kempt*Qsto2 - effectiveKabs*Qgut

	// ─── Glucose Appearance Rate ────────────────────────────────────────
	Ra := effectiveKabs * Qgut / g.BW // F removed: portal extraction handles first-pass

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
	derivs[StateQsto1Carb] = dQsto1dt
	derivs[StateQsto2Carb] = dQsto2dt
	derivs[StateQgutCarb] = dQgutdt
	derivs[StateGPortal] = dGPortaldt
	derivs[StateQstoFat] = dQstoFatdt
	derivs[StateQgutFat] = dQgutFatdt
	derivs[StateQstoProt] = dQstoProtdt
	derivs[StateQgutProt] = dQgutProtdt
	derivs[StatePHepatic] = dPHepaticdt
	derivs[StatePGlucose] = dPGlucosedt

	// =====================================================================
	// Output Assembly
	// =====================================================================
	output.Ra = Ra
	output.RaProtein = RaProtein
	output.PortalRa = portalRa
	output.Qsto = Qsto
	output.EffectiveRa = portalRa + RaProtein // Total glucose entering systemic plasma
	output.QgutFat = QgutFat

	return output, derivs
}
