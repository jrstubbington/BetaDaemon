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

// DefaultFatBrakeScale is the validated production dietary-fat gastric-braking multiplier.
const DefaultFatBrakeScale = 1.25

// DefaultFFAClearanceTau is the physiological basal plasma FFA clearance time constant (min),
// producing acute 2-4h post-prandial Randle resistance rather than a multi-hour hangover.
const DefaultFFAClearanceTau = 75.0

// Food-matrix viscosity decoupled carb pyloric floor parameters (M7 ViscOnly):
// low-viscosity meals (e.g., ~0.20 extruded/crisp snacks) relieve only
// carbPhysicalConstraint (leaving fat/protein/LipidBound/fundus lag untouched).
// High-viscosity meals (>= 0.55) and unset meals (matrix_source=="" or viscosity<=0)
// receive zero relief (exact fallback to baseline brake).
const (
	MatrixViscosityCarbFloorMax = 0.80
	MatrixViscosityNeutralRef   = 0.55
	MatrixViscosityReliefSpan   = 0.40

	// Dense-meal onset lag (G3): slows initial fundus release (0.60x) and switches
	// to sharper cubic antral trituration for dense, viscous, fatty meals.
	DenseMealViscosityThreshold = 0.45
	DenseMealFatThresholdMg     = 10000.0
	DenseMealFundusMult         = 0.60
	DenseMealTritK              = 0.40
	DenseMealGrindMult          = 2.0

	// Dense-starch fat+protein gastric brake (G3c, C¹ smoothstep):
	// Carb-heavy dense meals (e.g., 132C/33F/45P pizza, fatFrac=0.20) dilute fatFrac
	// below FatFracBrakeStart yet form a cohesive bolus that empties slowly.
	// Smoothly applies up to a 25% multiplicative restraint (0.75x) on gastricFatBrake
	// across visc in [0.45, 0.55], QstoFat in [12, 24]g, and QstoProt in [12, 24]g.
	DenseStarchViscStart     = 0.45
	DenseStarchViscSpan      = 0.10
	DenseStarchFatStartMg    = 12000.0
	DenseStarchFatSpanMg     = 12000.0
	DenseStarchProtStartMg   = 12000.0
	DenseStarchProtSpanMg    = 12000.0
	DenseStarchMaxExtraBrake = 0.25
)

// LowFatBypassMaxFatG and LowFatBypassMaxProteinG bound when a newly ingested
// meal is treated as low-fat / low-protein for bypassing residual stomach fat
// left behind by an earlier high-fat meal.
const (
	LowFatBypassMaxFatG          = 15.0
	LowFatBypassMaxProteinG      = 15.0
	LowFatBypassMaxLiquidFrac    = 0.75
	LowFatCarbConstraintFloorMax = 0.65
	LowFatPriorFatThresholdG     = 10.0
	LowFatFloorFadeHalfSatG      = 5.0
	// LowFatPriorFatLiquidSugarFrac is the fraction of unentrained simple sugars
	// from a low-fat/low-protein meal ingested over pre-existing gastric fat that
	// channels along the Magenstrasse into the 2-stage liquid cascade (StateQstoLiqCarb).
	LowFatPriorFatLiquidSugarFrac = 0.50
)

// LipidBoundReleaseScale multiplies the lipid-bound carb release rate back into
// StateQsto1Carb (fundus), lifting the effective drain rate from 0.0002/min to
// 0.0006/min at full fat occlusion (~150 min half-life at 60g gastric fat
// under FatBrakeScale=1.25) while keeping LipidBound entrapment untouched.
const LipidBoundReleaseScale = 3.0

// Gastric fat-fraction (F:C density) emptying restraint constants (FC2_Empt50).
// High fat-to-carb density snacks (e.g., 15C/18F truffles, 22C/24F nuggets) have
// modest absolute fat grams yet strongly inhibit early gastric emptying.
// Gating strictly on QstoFat >= 12g and fatFrac > 0.35 leaves low-fat meals
// and carb-heavy meals like 132C/33F pizza (fatFrac = 0.20) untouched.
const (
	FatFracBrakeMinFatMg = 12000.0
	FatFracBrakeStart    = 0.35
	FatFracBrakeSpan     = 0.25
	// FatFracMaxExtraBrake bounds the additional gastric emptying brake applied
	// to high fat-to-carb density snacks.
	FatFracMaxExtraBrake = 0.50
)

// Fasted-stomach initial fat, dense-meal fundus, and trituration relief constants (P2a_Light + E2a_DenseFasted).
// Before duodenal fat accumulates to trigger full CCK/GLP-1 inhibition (QgutFat << 8g),
// an empty fasted stomach (Ghrelin -> 1) relieves pre-CCK fat/grinding braking, lifts
// dense-meal fundus drag by 80%, and blends the dense cubic trituration gate smoothly back
// toward quadratic so fasted dense meals open promptly without altering fed/stacked tails.
const (
	FastedGastricGrindRelief   = 0.50
	FastedGastricFatRelief     = 0.40
	FastedDenseFundusRelief    = 0.80
	FastedDenseTritRelief      = 1.00
	FastedDuodenalFatHalfSatMg = 8000.0
)

// DefaultSugarFructoseShare and MaxMealFructoseFrac convert logged sugars_g into
// an estimated meal fructose fraction for catalytic hepatic GK/GKRP activation.
const (
	DefaultSugarFructoseShare = 0.50
	MaxMealFructoseFrac       = 0.65
)

// Two-stage liquid-phase stomach (Magenstrasse) constants (TP2_08_07):
// Low-viscosity tagged liquids (visc <= 0.20, tapering smoothly to 0 at 0.26)
// bypass solid antral grinding via an independent 2-stage liquid cascade
// StateQstoLiqCarb → StateQstoLiq2Carb → StateQgutCarb, producing zero
// instantaneous duodenal flux at t=0+, preserving solid ActiveViscosity
// untouched, and applying smooth Hill-2 gastric fat braking (HS=12g, floor=0.20)
// with un-damped low-fat glycemicMotility across QstoFat in [3, 8]g.
const (
	PureLiquidViscFull       = 0.20
	PureLiquidViscZero       = 0.26
	PureLiquidStoFatFullG    = 3.0
	PureLiquidStoFatZeroG    = 8.0
	LiquidPhaseTransitK      = 0.08
	LiquidPhaseEmptyingK     = 0.07
	LiquidPhaseFatHalfSatG   = 12.0
	LiquidPhaseFatBrakeFloor = 0.20
)

// Solid-meal aqueous free-sugar routing constants (P2b_Sug45):
// A viscosity- and fat-attenuated fraction of unentrained simple sugars from
// solid/mixed meals dissolves into the gastric aqueous phase and enters the
// 2-stage Magenstrasse liquid cascade (StateQstoLiqCarb -> StateQstoLiq2Carb),
// preserving zero t=0+ flux and 100% carb mass conservation while leaving
// zero-sugar meals and pure-correction insulin kinetics bit-for-bit invariant.
const (
	SolidSugarLiquidBaseFrac    = 0.45
	SolidSugarLiquidDefaultVisc = 0.45
	SolidSugarLiquidViscSlope   = 0.60
	SolidSugarLiquidViscFloor   = 0.20
	SolidSugarLiquidFatHalfSatG = 25.0
)

// Circadian gastric motility parameters (M2b_20_22; Goo et al. 1987; Rao et al. 2004):
// flat 1.00× daytime plateau (08:00–20:00), smoothstep 20:00→22:00 down to a
// 0.65× nocturnal trough (22:00–03:30), and smoothstep 03:30→08:00 back to 1.00×.
const (
	CircadianGastricAmp           = 0.35
	CircadianGastricEveStartHour  = 20.0
	CircadianGastricEveEndHour    = 22.0
	CircadianGastricMornStartHour = 3.5
	CircadianGastricMornEndHour   = 8.0
)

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

	// GI modulation (intestinal Kabs only; gastric emptying and grinding are GI-independent)
	EnableDynamicGI bool

	// ─── Fat Stream Parameters ──────────────────────────────────────────

	// Unbraked base gastric fat emptying rate (modulated by pyloric gate, glycemia, circadian, and GER)
	KemptFat float64 // Unbraked fat gastric emptying base rate (1/min), ~0.016
	KabsFat  float64 // Lymphatic chylomicron transit / fat absorption rate (1/min), ~0.008

	// CCK brake parameters
	CCKHalfSat  float64 // Duodenal fat mass for 50% CCK brake (mg), default 9000
	CCKMaxBrake float64 // Maximum emptying reduction from CCK (fraction, 0.65 = 65% reduction)

	// FatBrakeScale scales dietary-fat carb-emptying braking strength (<=0 uses DefaultFatBrakeScale=1.25; 1.0 = legacy neutral baseline).
	FatBrakeScale float64

	// FFAClearanceTau optionally overrides basal plasma FFA clearance tau (min; <=0 uses DefaultFFAClearanceTau=75.0).
	FFAClearanceTau float64

	// Carb-weighted active stomach food-matrix viscosity state (M7 ViscOnly).
	// Strictly inert when ActiveMatrixValid is false (matrix_source=="" or viscosity<=0).
	ActiveMatrixValid bool
	ActiveViscosity   float64
	// Optional pending planned-meal viscosity applied by AddMealChunk / AddMealWithMealContext
	// during MPC forward rollouts (Log & Optimize) without changing mpc signatures.
	PendingMealMatrixValid bool
	PendingMealViscosity   float64

	// Carb-weighted fructose fraction of active stomach+gut carbs for hepatic
	// GK/GKRP cytosolic translocation (per-instance, race-free across Clone).
	ActiveFructoseFrac      float64
	PendingFructoseShare    float64
	HasPendingFructoseShare bool

	// ─── Protein Stream Parameters ──────────────────────────────────────

	// Unbraked base gastric protein emptying rate (modulated by pyloric gate, glycemia, circadian, and GER)
	KemptProt float64 // Unbraked protein gastric emptying base rate (1/min), ~0.025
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

	// Prior-meal fat-brake bypass floor for newly ingested low-fat carbs (0 = inactive).
	LowFatCarbConstraintFloor float64
}

func smoothstep01(x float64) float64 {
	if x <= 0 {
		return 0
	}
	if x >= 1 {
		return 1
	}
	return x * x * (3.0 - 2.0*x)
}

func (g *GutSubsystem) fatBrakeScale() float64 {
	if g.FatBrakeScale <= 0 {
		return DefaultFatBrakeScale
	}
	return g.FatBrakeScale
}

// AddMeal partitions a meal's macronutrients into their respective streams.
//
// This replaces the UvaPadova AddMeal method for the gut subsystem. Each
// macronutrient goes into its own stomach compartment:
//   - Complex carbs and solid-meal sugars → Qsto1_carb (solid stomach, fundus→antrum)
//   - Free-liquid sugars (solidG <= 5g && fat <= 2g) → Qsto2_carb (liquid, skips grinding)
//   - Fat → Qsto_fat (separate slow emptying)
//   - Protein → Qsto_prot (intermediate emptying)
//
// Returns the TEF (thermic effect of food) energy to charge into the TEF
// state for the disposal subsystem.
func (g *GutSubsystem) AddMeal(state []float64, totalCarbs, sugars, fat, protein, fiber, glycemicIndex float64) float64 {
	return g.AddMealWithMealContext(state, totalCarbs, sugars, fat, protein, fiber, glycemicIndex, 0, 0)
}

// SetPendingMealViscosity configures a planned meal's food-matrix viscosity for
// subsequent AddMealChunk / AddMealWithMealContext calls. Clears pending state
// when matrixSource == "" or viscosity <= 0.
func (g *GutSubsystem) SetPendingMealViscosity(viscosity float64, matrixSource string) {
	if matrixSource == "" || viscosity <= 0 || math.IsNaN(viscosity) || math.IsInf(viscosity, 0) {
		g.PendingMealMatrixValid = false
		g.PendingMealViscosity = 0
		return
	}
	if viscosity > 1.0 {
		viscosity = 1.0
	}
	g.PendingMealMatrixValid = true
	g.PendingMealViscosity = viscosity
}

func (g *GutSubsystem) blendActiveViscosity(state []float64, newCarbsG, viscosity float64, matrixSource string) {
	existingStoCarbG := (state[StateQsto1Carb] + state[StateQsto1_Antrum] + state[StateQsto_LipidBound] + state[StateQsto2Carb]) / 1000.0
	if matrixSource == "" || viscosity <= 0 || math.IsNaN(viscosity) || math.IsInf(viscosity, 0) {
		if existingStoCarbG < 1.0 {
			g.ActiveMatrixValid = false
			g.ActiveViscosity = 0
		} else if g.ActiveMatrixValid && newCarbsG > 0 {
			// Untagged follow-up meal dilutes active viscosity toward the neutral reference by carb mass.
			wTot := existingStoCarbG + newCarbsG
			g.ActiveViscosity = (g.ActiveViscosity*existingStoCarbG + MatrixViscosityNeutralRef*newCarbsG) / wTot
		}
		return
	}
	if viscosity > 1.0 {
		viscosity = 1.0
	}
	if newCarbsG <= 0 {
		return
	}
	if !g.ActiveMatrixValid || existingStoCarbG < 1.0 {
		g.ActiveMatrixValid = true
		g.ActiveViscosity = viscosity
		return
	}
	wTot := existingStoCarbG + newCarbsG
	g.ActiveViscosity = (g.ActiveViscosity*existingStoCarbG + viscosity*newCarbsG) / wTot
}

func (g *GutSubsystem) routeLiquidMeal(state []float64, totalCarbs, sugars, fat, protein, fiber, glycemicIndex, viscosity float64, matrixSource string, totalMealFatG, totalMealSolidG float64) (float64, bool) {
	if matrixSource == "" || viscosity <= 0 || viscosity >= PureLiquidViscZero || totalCarbs <= 0 {
		return 0, false
	}
	liqFrac := 1.0 - smoothstep01((viscosity-PureLiquidViscFull)/(PureLiquidViscZero-PureLiquidViscFull))
	if liqFrac <= 0 {
		return 0, false
	}
	preCarbG := (state[StateQsto1Carb] + state[StateQsto1_Antrum] + state[StateQsto_LipidBound] + state[StateQsto2Carb] + state[StateQstoLiqCarb] + state[StateQstoLiq2Carb] + state[StateQgutCarb]) / 1000.0
	preGutG := state[StateQgutCarb] / 1000.0
	g.updateActiveFructose(preCarbG, totalCarbs, sugars)
	liqCarbsG := totalCarbs * liqFrac
	solidCarbsG := totalCarbs - liqCarbsG
	state[StateQstoLiqCarb] += liqCarbsG * 1000.0

	// Preserve dynamic GI (Kabs), FiberSlowing, and carb TEF across the full meal
	// while keeping solid ActiveViscosity un-diluted by pure liquids.
	g.updateCarbAbsorptionMods(preCarbG, preGutG, totalCarbs, fiber, glycemicIndex)
	liqTEF := liqCarbsG * 4.0 * 0.075
	if solidCarbsG <= 1e-6 {
		return liqTEF + g.addMealWithMealContextOpts(state, 0, 0, fat, protein, fiber, glycemicIndex, totalMealFatG, totalMealSolidG, true), true
	}
	solidSugars := sugars * (solidCarbsG / totalCarbs)
	g.blendActiveViscosity(state, solidCarbsG, viscosity, matrixSource)
	return liqTEF + g.addMealWithMealContextOpts(state, solidCarbsG, solidSugars, fat, protein, fiber, glycemicIndex, totalMealFatG, totalMealSolidG, true), true
}

// SetNextMealFructoseShare configures the fructose share of sugars_g (in [0, 1])
// for the next carbohydrate meal added to this GutSubsystem instance.
func (g *GutSubsystem) SetNextMealFructoseShare(share float64) {
	if share < 0 {
		share = 0
	} else if share > 1.0 {
		share = 1.0
	}
	g.PendingFructoseShare = share
	g.HasPendingFructoseShare = true
}

func (g *GutSubsystem) updateActiveFructose(existingCarbG, totalCarbs, sugars float64) {
	if totalCarbs <= 0 {
		return
	}
	fructShare := DefaultSugarFructoseShare
	if g.HasPendingFructoseShare {
		fructShare = g.PendingFructoseShare
		g.PendingFructoseShare = 0
		g.HasPendingFructoseShare = false
	}
	mealFructFrac := 0.0
	if sugars > 0 && fructShare > 0 {
		mealFructFrac = (sugars * fructShare) / totalCarbs
		if mealFructFrac > MaxMealFructoseFrac {
			mealFructFrac = MaxMealFructoseFrac
		}
	}
	if existingCarbG <= 1.0 {
		g.ActiveFructoseFrac = mealFructFrac
	} else {
		g.ActiveFructoseFrac = (g.ActiveFructoseFrac*existingCarbG + mealFructFrac*totalCarbs) / (existingCarbG + totalCarbs)
	}
}

func (g *GutSubsystem) updateCarbAbsorptionMods(existingCarbG, existingGutG, totalCarbs, fiber, glycemicIndex float64) {
	if totalCarbs <= 0 {
		return
	}
	if g.EnableDynamicGI {
		targetKabs := g.BaseKabs
		if glycemicIndex > 0 {
			targetKabs = g.BaseKabs * GIToKabsMultiplier(glycemicIndex)
		}

		if existingCarbG <= 1.0 {
			g.Kabs = targetKabs
		} else {
			curKabs := g.Kabs
			if curKabs <= 0 {
				curKabs = g.BaseKabs
			}
			kabsWeight := existingCarbG
			if kabsWeight <= 1.0 {
				kabsWeight = existingCarbG
			}
			g.Kabs = (curKabs*kabsWeight + targetKabs*totalCarbs) / (kabsWeight + totalCarbs)
		}
	}

	// Fiber: modifies carb absorption rate (viscosity slowing)
	targetFiberSlowing := 0.0
	if fiber > 0 {
		fiberRatio := fiber / totalCarbs
		// Max 35% reduction at very high fiber (>0.5 g fiber per g carb)
		targetFiberSlowing = 0.35 * fiberRatio / (fiberRatio + 0.3)
	}
	if existingCarbG <= 1.0 {
		g.FiberSlowing = targetFiberSlowing
	} else {
		g.FiberSlowing = (g.FiberSlowing*existingCarbG + targetFiberSlowing*totalCarbs) / (existingCarbG + totalCarbs)
	}
}

// AddMealWithViscosity blends optional stored food-matrix viscosity into the active
// stomach state before calling AddMealWithMealContext. Strictly falls back to baseline
// AddMeal behavior when matrixSource == "" or viscosity <= 0.
func (g *GutSubsystem) AddMealWithViscosity(state []float64, totalCarbs, sugars, fat, protein, fiber, glycemicIndex, viscosity float64, matrixSource string) float64 {
	prevPendingValid := g.PendingMealMatrixValid
	prevPendingVisc := g.PendingMealViscosity
	g.PendingMealMatrixValid = false
	g.PendingMealViscosity = 0
	defer func() {
		g.PendingMealMatrixValid = prevPendingValid
		g.PendingMealViscosity = prevPendingVisc
	}()

	if tef, ok := g.routeLiquidMeal(state, totalCarbs, sugars, fat, protein, fiber, glycemicIndex, viscosity, matrixSource, 0, 0); ok {
		return tef
	}
	g.blendActiveViscosity(state, totalCarbs, viscosity, matrixSource)
	return g.AddMealWithMealContext(state, totalCarbs, sugars, fat, protein, fiber, glycemicIndex, 0, 0)
}

// AddMealWithMealContext partitions a meal chunk using meal-level fat and solid mass context
// so multi-minute meal chunking routes the exact same fraction into StateQsto_LipidBound as
// a single unchunked meal call. When totalMealFatG == 0 (legacy 6-arg callers), it falls back
// to cumulative stomach fat (StateQstoFat/1000 + fat) and re-equilibrates existing fundus carbs.
func (g *GutSubsystem) AddMealWithMealContext(state []float64, totalCarbs, sugars, fat, protein, fiber, glycemicIndex, totalMealFatG, totalMealSolidG float64) float64 {
	return g.addMealWithMealContextOpts(state, totalCarbs, sugars, fat, protein, fiber, glycemicIndex, totalMealFatG, totalMealSolidG, false)
}

func (g *GutSubsystem) addMealWithMealContextOpts(state []float64, totalCarbs, sugars, fat, protein, fiber, glycemicIndex, totalMealFatG, totalMealSolidG float64, skipCarbMods bool) float64 {
	if !skipCarbMods && g.PendingMealMatrixValid && totalCarbs > 0 {
		prevPendingValid := g.PendingMealMatrixValid
		prevPendingVisc := g.PendingMealViscosity
		if prevPendingVisc > 0 && prevPendingVisc < PureLiquidViscZero {
			g.PendingMealMatrixValid = false
			g.PendingMealViscosity = 0
			tef, ok := g.routeLiquidMeal(state, totalCarbs, sugars, fat, protein, fiber, glycemicIndex, prevPendingVisc, "pending", totalMealFatG, totalMealSolidG)
			g.PendingMealMatrixValid = prevPendingValid
			g.PendingMealViscosity = prevPendingVisc
			if ok {
				return tef
			}
		}
		g.blendActiveViscosity(state, totalCarbs, g.PendingMealViscosity, "pending")
	}
	// Capture active remaining carb mass BEFORE adding the new chunk so modifier
	// resets and cross-meal blending reflect true pre-meal gut/stomach state.
	existingCarbG := (state[StateQsto1Carb] + state[StateQsto1_Antrum] + state[StateQsto_LipidBound] + state[StateQsto2Carb] + state[StateQstoLiqCarb] + state[StateQstoLiq2Carb] + state[StateQgutCarb]) / 1000.0
	existingGutG := state[StateQgutCarb] / 1000.0

	// Partition carbs and apply bioavailability F (fraction that passes gut barrier)
	complexCarbs := totalCarbs - sugars
	if complexCarbs < 0 {
		complexCarbs = 0
	}

	priorFatG := (state[StateQstoFat] + state[StateQgutFat]) / 1000.0

	cumulativeStomachFatG := state[StateQstoFat]/1000.0 + fat
	effectiveFatG := cumulativeStomachFatG
	if totalMealFatG > effectiveFatG {
		effectiveFatG = totalMealFatG
	}

	// Distinguish free-liquid meals (e.g. soda/juice: low solid mass & low fat) from
	// solid/mixed meals where sugars are physically entrained in the food matrix.
	hasMealContext := totalMealFatG > 0 || totalMealSolidG > 0
	solidG := totalMealSolidG
	if solidG <= 0 {
		solidG = math.Max(0.0, complexCarbs+fat+protein+fiber)
	}
	mealFatG := totalMealFatG
	if mealFatG <= 0 {
		mealFatG = fat
	}
	mealProtG := protein
	if hasMealContext && totalMealSolidG > 0 {
		chunkSolid := math.Max(0.0, complexCarbs+protein+fiber)
		if chunkSolid > 0 && totalMealSolidG > chunkSolid {
			mealProtG = protein * (totalMealSolidG / chunkSolid)
		}
	}

	hasPriorMealFat := priorFatG > math.Max(LowFatPriorFatThresholdG, mealFatG+5.0)
	chunkLooksLikeFattySpread := !hasMealContext && hasPriorMealFat && totalCarbs > 0 &&
		(fat/totalCarbs >= 0.25 || protein/totalCarbs >= 0.25)
	isLowFatLowProtMeal := totalCarbs > 0 && mealFatG < LowFatBypassMaxFatG && mealProtG < LowFatBypassMaxProteinG && !chunkLooksLikeFattySpread

	if isLowFatLowProtMeal {
		// Prevent residual fat from an earlier high-fat meal from entraining or
		// lipid-trapping a newly ingested low-fat, low-protein meal.
		effectiveFatG = mealFatG
	} else if mealFatG >= LowFatBypassMaxFatG || mealProtG >= LowFatBypassMaxProteinG {
		g.LowFatCarbConstraintFloor = 0.0
	}

	isFreeLiquid := solidG <= 5.0 && mealFatG <= 2.0
	entrainFrac := 0.0
	if sugars > 0 && !isFreeLiquid {
		entrainFrac = 0.65 * (solidG / (solidG + 25.0)) * (0.40 + 0.60*(effectiveFatG/(effectiveFatG+15.0)))
		if entrainFrac < 0.0 {
			entrainFrac = 0.0
		} else if entrainFrac > 0.65 {
			entrainFrac = 0.65
		}
	}
	entrainedSugar := sugars * entrainFrac
	unentrainedSugar := sugars - entrainedSugar
	liquidSugar := 0.0
	solidFreeSugar := 0.0
	if isFreeLiquid {
		liquidSugar = unentrainedSugar
	} else if isLowFatLowProtMeal && hasPriorMealFat {
		// Gastric channeling (Magenstrasse): aqueous sugars from a low-fat/low-protein
		// meal ingested over a pre-existing solid/fat bolus partially bypass the fundus
		// into the 2-stage StateQstoLiqCarb cascade (zero instantaneous t=0+ flux)
		// instead of teleporting into StateQsto2Carb or being entrapped behind prior fat.
		// Empty-stomach low-fat meals stay unchanged (0% bypass).
		liquidSugar = unentrainedSugar * LowFatPriorFatLiquidSugarFrac
		solidFreeSugar = unentrainedSugar - liquidSugar
	} else {
		// Route unentrained solid/mixed-meal sugars through the fundus→antrum
		// Erlang lag (StateQsto1Carb) instead of teleporting into StateQsto2Carb.
		solidFreeSugar = unentrainedSugar
	}
	if !isFreeLiquid && sugars > 0 && SolidSugarLiquidBaseFrac > 0 {
		v := g.ActiveViscosity
		if !g.ActiveMatrixValid || v <= 0 {
			v = SolidSugarLiquidDefaultVisc
		}
		viscScale := math.Max(SolidSugarLiquidViscFloor, 1.0-SolidSugarLiquidViscSlope*v)
		fatScale := 1.0 / (1.0 + mealFatG/SolidSugarLiquidFatHalfSatG)
		aqSugar := unentrainedSugar * (SolidSugarLiquidBaseFrac * viscScale * fatScale)
		if aqSugar > liquidSugar {
			liquidSugar = aqSugar
		}
		solidFreeSugar = unentrainedSugar - liquidSugar
	}
	solidCarbs := complexCarbs + entrainedSugar

	// Smooth Hill-type lipid trapping (no hard 20g cliff): ~7.7% at 18g fat, ~34.4% at 81g fat.
	lipidBoundFraction := 0.0
	if solidCarbs > 0 && effectiveFatG >= 5.0 {
		f2 := effectiveFatG * effectiveFatG
		s := g.fatBrakeScale()
		if s == 1.0 || effectiveFatG <= 10.0 {
			lipidBoundFraction = 0.42 * f2 / (f2 + 38.0*38.0)
			if lipidBoundFraction > 0.45 {
				lipidBoundFraction = 0.45
			}
		} else {
			ex := effectiveFatG - 10.0
			gateMeal := (ex * ex) / (ex*ex + 10.0*10.0)
			sMeal := 1.0 + (s-1.0)*gateMeal
			halfSat := 38.0 / math.Sqrt(sMeal)
			maxTrap := math.Min(0.75, 0.42*math.Sqrt(sMeal))
			lipidBoundFraction = maxTrap * f2 / (f2 + halfSat*halfSat)
			if lipidBoundFraction > 0.75 {
				lipidBoundFraction = 0.75
			}
		}
	}

	freeCarbs := solidCarbs*(1.0-lipidBoundFraction) + solidFreeSugar
	boundCarbs := solidCarbs * lipidBoundFraction

	if isLowFatLowProtMeal {
		if hasPriorMealFat {
			// Do NOT raise LowFatCarbConstraintFloor on pre-existing fatty Q2 chyme:
			// the new meal's own unentrained sugars bypass via the 2-stage
			// StateQstoLiqCarb cascade and avoid prior-fat LipidBound trapping
			// (effectiveFatG = mealFatG above) without retroactively un-braking
			// earlier meals already sitting in StateQsto2Carb.
		} else if existingCarbG <= 1.0 {
			g.LowFatCarbConstraintFloor = 0.0
		}
	}

	// For 6-arg chunked callers (where earlier chunks saw lower cumulative stomach fat before later chunks
	// raised it), shift fundus carbs into LipidBound so chunking stays mass-consistent.
	if totalMealFatG <= 0 && !isLowFatLowProtMeal && lipidBoundFraction > 0 && state[StateQsto1Carb] > 0 {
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
	// Low-viscosity tagged liquids enter the independent 2-stage cascade in routeLiquidMeal,
	// and non-liquid prior-fat channeled sugars enter StateQstoLiqCarb (zero flux at t=0+).
	state[StateQsto1Carb] += freeCarbs * 1000.0
	if !isFreeLiquid && liquidSugar > 0 {
		state[StateQstoLiqCarb] += liquidSugar * 1000.0
	} else {
		state[StateQsto2Carb] += liquidSugar * 1000.0
	}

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

	// Apply GI and fiber modulation (GI governs intestinal Kabs only; zero-carb meals leave existing carb modifiers untouched)
	if totalCarbs > 0 && !skipCarbMods {
		g.updateActiveFructose(existingCarbG, totalCarbs, sugars)
		g.updateCarbAbsorptionMods(existingCarbG, existingGutG, totalCarbs, fiber, glycemicIndex)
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

	// Read independent liquid-phase stomach carb pools (Magenstrasse)
	QstoLiq1 := state[StateQstoLiqCarb]
	QstoLiq2 := state[StateQstoLiq2Carb]
	QstoLiq := QstoLiq1 + QstoLiq2

	Qsto := Qsto1_Fundus + Qsto1_Antrum + Qsto_LipidBound + Qsto2 + QstoLiq

	// =====================================================================
	// CARB STREAM: Solid → Liquid → Gut → Portal → Systemic
	// =====================================================================

	s := g.fatBrakeScale()
	sGut := 1.0
	if s != 1.0 && QgutFat > 0 {
		gutFatG := QgutFat / 1000.0
		gateGut := (gutFatG * gutFatG) / (gutFatG*gutFatG + 6.0*6.0)
		sGut = 1.0 + (s-1.0)*gateGut
	}

	// ─── Intestinal Brake (CCK & GLP-1) ─────────────────────────────────
	fatBrake := 0.0
	if QgutFat > 100.0 {
		cckHalfSat := g.CCKHalfSat
		cckMaxBrake := g.CCKMaxBrake
		if sGut != 1.0 {
			cckHalfSat = g.CCKHalfSat / sGut
			cckMaxBrake = math.Min(0.88, 1.0-(1.0-g.CCKMaxBrake)/sGut)
		}
		fatBrake = cckMaxBrake * (QgutFat / (QgutFat + cckHalfSat))
	}

	stoFatG := QstoFat / 1000.0

	carbBrake := 0.0
	if Qgut > 100.0 {
		carbBrake = 0.35 * (Qgut / (Qgut + 30000.0))
	}

	totalBrake := fatBrake + carbBrake

	// ─── Circadian Modulation ───────────────────────────────────────────
	circadianSlowing := 1.0
	if g.EnableCircadianGastric && ctx.WallClockHour >= 0 {
		// M2b_20_22: 1.00× daytime (08:00–20:00), smoothstep 20:00→22:00 to 0.65×
		// nocturnal trough (22:00–03:30), smoothstep 03:30→08:00 recovery.
		circadianSlowing = CircadianGastricFactor(
			ctx.WallClockHour,
			CircadianGastricAmp,
			CircadianGastricEveStartHour,
			CircadianGastricEveEndHour,
			CircadianGastricMornStartHour,
			CircadianGastricMornEndHour,
		)
	}

	totalBrakeCap := 0.75
	if sGut != 1.0 {
		totalBrakeCap = math.Min(0.90, 1.0-(1.0-0.75)/sGut)
	}
	if totalBrake > totalBrakeCap {
		totalBrake = totalBrakeCap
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
	sSto := 1.0
	totalStomachMass := Qsto1_Fundus + Qsto1_Antrum + Qsto_LipidBound + Qsto2 + QstoLiq + QstoFat + QstoProt
	if QstoFat > 0 {
		fatGrams := QstoFat / 1000.0
		if s != 1.0 {
			f3Gate := fatGrams * fatGrams * fatGrams
			gateSto := f3Gate / (f3Gate + 15.0*15.0*15.0)
			sSto = 1.0 + (s-1.0)*gateSto
		}
		maxFatPenalty := 0.50
		fatHalfMax := 30.0
		if sSto != 1.0 {
			maxFatPenalty = math.Min(0.85, 1.0-(1.0-0.50)/sSto)
			fatHalfMax = 30.0 / sSto
		}
		fatFactor := fatGrams / (fatGrams + fatHalfMax)
		gastricFatBrake = 1.0 - (maxFatPenalty * fatFactor)
	}
	// High fat-to-carb density snacks (e.g., 15C/18F truffles, 22C/24F nuggets) inhibit
	// early gastric emptying more than absolute fat grams alone predict. Apply up to a
	// 50% multiplicative restraint on gastricFatBrake over fatFrac in [0.35, 0.60] when
	// QstoFat >= 12g, leaving low-fat meals and carb-heavy pizza (fatFrac = 0.20) untouched.
	if QstoFat >= FatFracBrakeMinFatMg {
		ffDenom := Qsto1_Fundus + Qsto1_Antrum + Qsto2 + QstoFat
		if ffDenom > 0 {
			if fatFrac := QstoFat / ffDenom; fatFrac > FatFracBrakeStart {
				ffExcess := (fatFrac - FatFracBrakeStart) / FatFracBrakeSpan
				if ffExcess > 1.0 {
					ffExcess = 1.0
				}
				gastricFatBrake *= 1.0 - FatFracMaxExtraBrake*ffExcess
			}
		}
	}
	if g.ActiveMatrixValid && g.ActiveViscosity > DenseStarchViscStart &&
		QstoFat > DenseStarchFatStartMg && QstoProt > DenseStarchProtStartMg {
		vRamp := smoothstep01((g.ActiveViscosity - DenseStarchViscStart) / DenseStarchViscSpan)
		fRamp := smoothstep01((QstoFat - DenseStarchFatStartMg) / DenseStarchFatSpanMg)
		pRamp := smoothstep01((QstoProt - DenseStarchProtStartMg) / DenseStarchProtSpanMg)
		gastricFatBrake *= 1.0 - DenseStarchMaxExtraBrake*vRamp*fRamp*pRamp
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

	// Relieve fasted fatty over-delay only on an empty fasted stomach before
	// duodenal fat CCK inhibition arrives.
	fastedGate := Ghrelin * (1.0 - QgutFat/(QgutFat+FastedDuodenalFatHalfSatMg))
	if fastedGate > 0 && gastricFatBrake < 1.0 {
		gastricFatBrake += (1.0 - gastricFatBrake) * FastedGastricFatRelief * fastedGate
	}

	// ─── LOW PASS FILTER (Stomach & Pyloric Brake Inertia) ──────────────
	// Multiplicatively compound gastric composition brakes (fat + protein load) with
	// duodenal CCK/GLP-1 feedback so gastric and intestinal brakes reinforce each other.
	gastricConstraint := gastricFatBrake * gastricProteinBrake
	cRaw := gastricConstraint * intestinalBrake

	// Apply Fasting Override: When starving, the stomach ignores up to 20% of brakes.
	targetPhysicalConstraint := cRaw + (1.0-cRaw)*fastingBrakeOverride

	// targetBrakeStrength = 1 - c is clamped to [0, 0.82] (up to 82% active pyloric brake
	// above the honest Kmin floor).
	maxBrakeStrength := 0.82
	if sSto != 1.0 {
		maxBrakeStrength = math.Min(0.93, 1.0-(1.0-0.82)/sSto)
	}
	targetBrakeStrength := 1.0 - targetPhysicalConstraint
	if targetBrakeStrength < 0 {
		targetBrakeStrength = 0
	} else if targetBrakeStrength > maxBrakeStrength {
		targetBrakeStrength = maxBrakeStrength
	}
	actualBrakeStrength := state[StatePyloricBrake]

	tauBrake := 12.0 // roughly 10-15 minute physiological latency
	derivs[StatePyloricBrake] = (targetBrakeStrength - actualBrakeStrength) / tauBrake

	actualPhysicalConstraint := 1.0 - actualBrakeStrength

	// ─── Solid → Liquid Grinding ────────────────────────────────────────
	// High-fat + high-protein mixed meals (e.g. >=25g fat & >=25g protein) form a dense,
	// emulsified chyme bolus that slows fundus transit and antral trituration.
	// Smoothly gated on gastric fat*protein product (half-max 900 g^2) so low-fat,
	// pure-carb, and moderate-fat (<=18g F / <=12g P) meals are virtually unaffected.
	mixedMealGrindBrake := 1.0
	if QstoFat > 0 && QstoProt > 0 {
		fg := QstoFat / 1000.0
		pg := QstoProt / 1000.0
		fpProd := fg * pg
		fp2 := fpProd * fpProd
		mixedGate := fp2 / (fp2 + 900.0*900.0)
		mixedMealGrindBrake = 1.0 - 0.55*mixedGate
		if g.LowFatCarbConstraintFloor > mixedMealGrindBrake {
			mixedMealGrindBrake = g.LowFatCarbConstraintFloor
		}
	}
	if fastedGate > 0 && mixedMealGrindBrake < 1.0 {
		mixedMealGrindBrake += (1.0 - mixedMealGrindBrake) * FastedGastricGrindRelief * fastedGate
	}
	envGrindModifier := ghrelinGrindBoost * glycemicMotility * mixedMealGrindBrake

	effectiveKGri := g.KGri * envGrindModifier * circadianSlowing

	// ─── Emergent Lag Phase: The Peristaltic Erlang Chain ───────────────
	// StateQsto1Carb (Fundus) -> StateQsto1_Antrum -> StateQsto2 (Liquid)
	// When fasted, the stomach is empty and lacks tone, so food falls rapidly through the fundus.
	baseFundusTransit := 0.04 // ~25 minute transit time (fed state)
	fastingFundusBoost := 1.0 + (1.0 * Ghrelin) // Gentle up to 2x faster fundus transit when fully fasted
	fundusTransitRate := baseFundusTransit * fastingFundusBoost * mixedMealGrindBrake
	fundusToAntrum := fundusTransitRate * Qsto1_Fundus

	// Grinding only happens to food that has reached the Antrum
	activeGrindingMass := Qsto1_Antrum
	if activeGrindingMass > 60000.0 {
		activeGrindingMass = 60000.0
	}
	solidTotal := Qsto1_Fundus + Qsto1_Antrum
	antralFrac := 1.0
	if solidTotal > 1.0 {
		antralFrac = Qsto1_Antrum / solidTotal
	}
	// Sigmoidal Hill (n=2, K=0.35) gastric trituration gate: solids must
	// progress into the antrum before exiting at full grinding speed (1.8x KGri).
	af2 := antralFrac * antralFrac
	const tritK2 = 0.35 * 0.35
	quadTritGate := af2 / (tritK2 + af2)
	tritGate := quadTritGate
	grindMult := 1.8
	if g.ActiveViscosity >= DenseMealViscosityThreshold && QstoFat >= DenseMealFatThresholdMg {
		effDenseFundus := DenseMealFundusMult
		if fastedGate > 0 {
			effDenseFundus = DenseMealFundusMult + (1.0-DenseMealFundusMult)*FastedDenseFundusRelief*fastedGate
		}
		fundusTransitRate *= effDenseFundus
		fundusToAntrum = fundusTransitRate * Qsto1_Fundus
		af3 := af2 * antralFrac
		const tritK3 = DenseMealTritK * DenseMealTritK * DenseMealTritK
		tritGate = af3 / (tritK3 + af3)
		if fastedGate > 0 {
			tritGate += (quadTritGate - tritGate) * FastedDenseTritRelief * fastedGate
		}
		grindMult = DenseMealGrindMult
	}
	grindingRate := effectiveKGri * grindMult * tritGate * activeGrindingMass

	// ─── Shared Pyloric Gate for Fat & Protein Chyme ────────────────────
	pyloricFactor := 0.20 + 0.80*actualPhysicalConstraint
	kEmptFatEff := g.KemptFat * pyloricFactor * glycemicMotility * circadianSlowing
	kEmptProtEff := g.KemptProt * pyloricFactor * glycemicMotility * circadianSlowing

	// ─── Emergent Biphasic Emptying: Delayed Lipid-Bound Pool Release ───
	// Cubic Hill fat occlusion keeps release suppressed while bulk gastric fat is high
	// and accelerates emulsification/release after gastric fat clears. With kLbBase floored
	// at 0.010/min and scaled by LipidBoundReleaseScale (3.0x), the minimum effective
	// drain floor at complete fat occlusion is 3.0 * 0.010 * 0.02 = 0.0006/min (so trapped
	// carbs never strand), rising to ~0.0045/min (t½ ≈ 153 min) at 60g gastric fat under
	// FatBrakeScale=1.25.
	fatGramsSto := QstoFat / 1000.0
	f3 := fatGramsSto * fatGramsSto * fatGramsSto
	occHalf := 36.0
	if sSto != 1.0 {
		occHalf = 36.0 / math.Sqrt(sSto)
	}
	fatOcclusion := f3 / (f3 + occHalf*occHalf*occHalf)
	lbPyloric := 0.20 + 0.80*math.Min(actualPhysicalConstraint, gastricFatBrake)
	kLbBase := g.KemptFat * lbPyloric * glycemicMotility * circadianSlowing
	if kLbBase < 0.010 {
		kLbBase = 0.010
	}
	kLbEff := LipidBoundReleaseScale * kLbBase * (0.02 + 0.98*(1.0-fatOcclusion))
	boundCarbRelease := kLbEff * Qsto_LipidBound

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
	// When newly ingested low-fat carbs coexist with residual prior-meal fat, cap the
	// effective fat brake via LowFatCarbConstraintFloor (fading smoothly as free stomach
	// carbs empty) while leaving fat/protein/lipid-bound brakes untouched.
	carbPhysicalConstraint := actualPhysicalConstraint
	if g.ActiveMatrixValid {
		stoCarbG := (Qsto1_Fundus + Qsto1_Antrum + Qsto_LipidBound + Qsto2) / 1000.0
		if stoCarbG >= 1.0 {
			vRelief := (MatrixViscosityNeutralRef - g.ActiveViscosity) / MatrixViscosityReliefSpan
			if vRelief < 0 {
				vRelief = 0
			} else if vRelief > 1.0 {
				vRelief = 1.0
			}
			matrixFloor := MatrixViscosityCarbFloorMax * vRelief
			if matrixFloor > carbPhysicalConstraint {
				carbPhysicalConstraint = matrixFloor
			}
		}
	}
	if g.LowFatCarbConstraintFloor > 0 {
		freeStomachCarbG := (Qsto1_Fundus + Qsto1_Antrum + Qsto2) / 1000.0
		if freeStomachCarbG > 0 {
			activeFloor := g.LowFatCarbConstraintFloor * (freeStomachCarbG / (freeStomachCarbG + LowFatFloorFadeHalfSatG))
			if activeFloor > carbPhysicalConstraint {
				carbPhysicalConstraint = activeFloor
			}
		}
	}
	activeEmptying *= carbPhysicalConstraint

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

	// Independent 2-stage liquid-phase stomach cascade (Magenstrasse):
	// skips solid grinding, yields zero duodenal flux at t=0+, decouples from
	// solid antral GER scaling (gerScale=1.0), and applies smooth Hill-2 gastric
	// fat braking plus un-damped low-fat glycemia.
	liqTr := 0.0
	liqOut := 0.0
	if QstoLiq > 0 {
		fRatio := stoFatG / LiquidPhaseFatHalfSatG
		liqFatBrake := LiquidPhaseFatBrakeFloor + (1.0-LiquidPhaseFatBrakeFloor)/(1.0+fRatio*fRatio)
		liqGlycFactor := 0.5 + 0.5*glycemicMotility
		if liqGlycFactor < 1.0 {
			liqLowFatGate := 1.0 - smoothstep01((stoFatG-PureLiquidStoFatFullG)/(PureLiquidStoFatZeroG-PureLiquidStoFatFullG))
			liqGlycFactor += (1.0 - liqGlycFactor) * liqLowFatGate
		}
		liqTr = LiquidPhaseTransitK * circadianSlowing * QstoLiq1
		liqOut = LiquidPhaseEmptyingK * liqFatBrake * (1.0 - 0.5*fatBrake) * circadianSlowing * liqGlycFactor * QstoLiq2
	}

	// Update the ODE using the SATURATED flux to preserve Conservation of Mass
	dQgutdt := kempt*Qsto2 + liqOut - actualAbsorptionFlux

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
	if g.ActiveFructoseFrac > 0 && portalRa > 0 {
		output.PortalFructoseFluxGh = portalRa * g.ActiveFructoseFrac * g.BW * 60.0 / 1000.0
	}

	// =====================================================================
	// FAT STREAM: Stomach → Duodenum → CCK signal → Eliminated
	// =====================================================================
	//
	// Fat does NOT produce glucose. Its emptying is coupled to the shared
	// pyloric gate and drives the duodenal CCK/GLP-1 brake plus plasma FFA
	// substrate competition (Randle cycle in disposal).
	dQstoFatdt := -kEmptFatEff * QstoFat
	dQgutFatdt := kEmptFatEff*QstoFat - g.KabsFat*QgutFat // KabsFat = fat absorption/removal

	// =====================================================================
	// PROTEIN STREAM: Stomach → Gut → Hepatic GNG → Glucose Release
	// =====================================================================
	//
	// Amino acids from dietary protein undergo hepatic gluconeogenesis,
	// producing glucose that appears in plasma 3-5 hours after ingestion.
	// ~25% net protein is converted to glucose (Fromentin 2013; Nuttall & Gannon 2013).
	// Gastric protein emptying shares the pyloric gate with carb and fat chyme.
	dQstoProtdt := -kEmptProtEff * QstoProt
	dQgutProtdt := kEmptProtEff*QstoProt - g.KabsProt*QgutProt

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
	derivs[StateQstoLiqCarb] = -liqTr
	derivs[StateQstoLiq2Carb] = liqTr - liqOut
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
	// Pool decays with tau ~2 hours.

	lipolysis := 0.0
	// 1. Low Insulin Drive (absolute drop below basal)
	if insulinDelayed < g.Ipb && g.Ipb > 0 {
		lipolysis += 10.0 * ((g.Ipb - insulinDelayed) / g.Ipb)
	}
	
	baseFFATau := g.FFAClearanceTau
	if baseFFATau <= 0 {
		baseFFATau = DefaultFFAClearanceTau
	}

	// 2. Fasting/Starvation Drive (Ghrelin)
	// Even if basal insulin is steady, deep fasting releases FFA to spare glucose for the brain.
	// Fasting steady-state FFA ≈ 450 mg ((450/baseFFATau)*baseFFATau = 450). At default baseFFATau=75,
	// basal lipolysis multiplier is 450/75 = 6.0 so fasted muscle/hepatic FFA resistance stays at 0%.
	lipolysis += (450.0 / baseFFATau) * Ghrelin
	
	// 3. Active Clearance: Acute insulin accelerates plasma FFA clearance modestly (up to 2.0×,
	//    keeping clearanceTau in [baseFFATau/2, baseFFATau] min) because post-prandial LPL activity simultaneously liberates
	//    chylomicron spillover FFA rather than flushing exogenous lipid away at 15× basal speed.
	insulinRatio := 1.0
	if g.Ipb > 0 {
		insulinRatio = insulinDelayed / g.Ipb
	}
	if insulinRatio < 1.0 {
		insulinRatio = 1.0
	}
	if insulinRatio > 2.0 {
		insulinRatio = 2.0
	}

	// Physiological FFA clearance tail (default DefaultFFAClearanceTau = 75.0 min).
	clearanceTau := baseFFATau / insulinRatio

	// Exogenous chylomicron spillover scaled from mg to FFA pool units (0.135 calibration:
	// ~18g fat adds modest ~5-10% IR with clear decay by 6h; ~81g fat drives strong ~20-32% IR with meaningful decay by 6h).
	dFFAdt := (g.KabsFat * QgutFat * 0.135) + lipolysis - (FFA / clearanceTau)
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
