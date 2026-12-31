package stubbington

import (
	"math"

	"betadaemon/core/solver"
	"betadaemon/pkg/glucose"
)

// StubbingtonModel is the central coordinator for the anatomically-organized
// T1D metabolic simulator. It implements the solver.Model interface.
type StubbingtonModel struct {
	State  []float64
	Params StubbingtonParameters

	// Organ subsystems
	Gut       GutSubsystem
	Liver     LiverSubsystem
	Insulin   InsulinSubsystem
	Disposal  DisposalSubsystem
	Endocrine EndocrineSubsystem
	Sensor    SensorSubsystem

	// Runtime state (not in ODE vector)
	BasalRateUHr           float64
	WallClockHour          float64
	ActivityLevel          float64
	CurrentTimeSinceMeal   float64
	PrevBG                 float64
	// Rolling 15-minute CGM history (4 x 5-min samples: [t-15m, t-10m, t-5m, t])
	// used by SmartAdjust effectiveBasalRateFromState for causal 15-min velocity.
	CGMHistory5m           [4]float64
	CGMHistoryCount        int
	CGMHistoryAccumMn      float64
	EnableGlucagonResponse bool
	SiteAgeHours           float64
	Trailing72hBG          float64
	SensorAgeHours         float64
	HasWakeTime            bool
	MinutesSinceWake       float64
	CaffeineDoses          []CaffeineDose
	AlcoholDoses           []AlcoholDose

	// Disposal cascade baseline — computed from initial basal rate.
	// T1D SubQ pump insulin bypasses hepatic first-pass, so peripheral I
	// is ~650× higher than the Dalla Man Ipb=4.5 (calibrated for portal insulin).
	// Hardcoding Ipb=4.5 made the cascade ALWAYS driven (I-Ipb≈2945 pmol/L),
	// providing massive "free" disposal that suppressed ISM to 0.25.
	DisposalIpb float64

	// baseParams is an immutable snapshot of the untuned constructor-default
	// parameters, captured once in NewStubbingtonModel. ApplyTuning applies its
	// multipliers relative to these ORIGINAL values so repeated calls are
	// strictly idempotent (never compounding on already-tuned fields).
	baseParams StubbingtonParameters

	// formulation is an optional insulin FormulationPreset (provider/pump plan
	// step 2.8). nil (the default) leaves the frozen Fiasp wiring untouched;
	// when set it is re-applied by every wireSubsystems call so ApplyTuning
	// cannot silently revert it. The pointee is never mutated after creation,
	// so the shallow copy made by Clone is safe.
	formulation *FormulationPreset

	// sensorPreset is an optional per-sensor SensorPreset (plan step 3.6).
	// nil (default) leaves the frozen Dexcom sensor physics untouched; when
	// set it is re-applied by every wireSubsystems call.
	sensorPreset *SensorPreset

	// Optimizer integration
	EGPOffset            float64 // Kalman-like EGP correction from burn-in phase (mg/kg/min)
	AutoBasalGain        float64 // Reactive basal scaling (Omnipod 5 virtual pump)
	EnableAutoBasal           bool    // Disabled by default (pure physics / manual basal); opt-in for Omnipod 5 approximation
	ManualDuringExtendedWaves bool    // When true and EnableAutoBasal is true, temporarily suspend AutoBasal only during active extended waves
	AdaptiveBasalRateUHr   float64 // Omnipod 5 SmartAdjust adaptive baseline (U/hr; <=0 falls back to BasalRateUHr)
	MaxAutoBasalRateUHr    float64 // Omnipod 5 SmartAdjust ceiling (U/hr; <=0 defaults to 6.0)
	AutoBasalUpsideCapMult float64 // Upside surge cap multiplier vs adaptive basal (0 => default 4.0 during assimilation; forward rollouts use DefaultRolloutAutoBasalCapMult)
	TargetBG             float64 // Omnipod 5 SmartAdjust target BG (mg/dL; <=0 defaults to 110.0)
	OP5StateOverride     string  // Optional Glooko OP5 mode state: automated|automated_max|automated_suspend|limited|manual
	EnableMITL           bool    // Meal-Induced Transport Limitation (K1 throttle during Ra > 0.5); default true
	SympGain             float64 // Sympathetic drive EGP boost from stimulant medications
}

// StubbingtonParameters is the flat parameter struct for SystemID compatibility.
// Uses the same tuning vector semantics as UvaPadovaParameters for ablation comparison.
type StubbingtonParameters struct {
	// Patient constants
	BW  float64
	VG  float64
	VI  float64
	Gpb float64
	Ipb float64

	// Glucose kinetics
	K1 float64
	K2 float64

	// Insulin kinetics
	M1, M2, M4, M5, M6 float64
	Ki                 float64

	// Gut (Dalla Man)
	Kmax, Kmin, KGri float64
	B, C             float64
	F                float64
	BaseKabs         float64

	// Fat/protein stream
	KemptFat, KabsFat             float64
	KemptProt, KabsProt           float64
	ProteinGNGFraction            float64
	KProtGNG1, KProtGNG2          float64
	CCKHalfSat, CCKMaxBrake       float64
	FBaseExtract, FInsulinExtract float64
	KPortal                       float64

	// Liver (dual-pathway hepatic model)
	VmaxGlycogenolysis float64 // Max glycogenolysis rate (mg/kg/min)
	KmGlycogen         float64 // Glycogen half-saturation (mg/kg)
	KGlycInsulin       float64 // Fast insulin suppression coefficient
	KGlycGlucagon      float64 // Glucagon activation gain
	KmGlucagonGlyc     float64 // Glucagon half-saturation
	VmaxGNG            float64 // Baseline GNG rate (mg/kg/min)
	KGNGInsulin        float64 // Slow insulin suppression coefficient
	KGNGGlucagon       float64 // Glucagon activation of GNG
	GlycogenMax        float64 // Max glycogen capacity (mg/kg)
	GlycogenFasting    float64 // Steady-state fasting glycogen (mg/kg)
	VmaxNHGU           float64 // Max NHGU rate (mg/kg/min)
	KmNHGUPortal       float64 // Portal glucose half-sat for NHGU (mg/kg)
	KNHGUInsulin       float64 // Insulin activation of NHGU

	// Disposal (tissue-specific, Phase 3)
	VmMuscle, VmxMuscle, KmMuscle    float64
	VmAdipose, VmxAdipose, KmAdipose float64
	Fcns                             float64
	KReceptor                        float64 // Step 1: receptor→Akt (1/min)
	KGlut4                           float64 // Step 2: Akt→GLUT4 translocation (1/min)
	P2U_slow                         float64
	FracSlow                         float64
	Kx                               float64
	SG                               float64
	VmExercise, KmExercise           float64

	// Insulin absorption
	BaseKtr, FiaspKtr float64
	Kn                float64
	KLymph            float64
	Kdeg              float64

	// Counter-regulatory
	Kg1, Kg2, Kg3, Kg4      float64
	BGThresholdGlucagon     float64
	BGThresholdEpi          float64
	KEpi1, KEpi2, KEpiDecay float64
	KEpiEGP, EpiIR          float64
	CortisolTauUp           float64
	CortisolTauDown         float64
	CortisolGain            float64

	// Sensor
	TauCGM float64

	// TEF
	TEFGain float64
	TEFRef  float64

	// Tuning parameters (same as UvaPadova for comparability)
	ISM            float64
	GER            float64
	EGP            float64
	IAS            float64
	Bio            float64
	KtrMultiplier  float64
	RenalThreshold float64
	ADawn          float64 // Circadian dawn EGP_glyc amplitude [0.0, 0.50]
	AFotf          float64 // Feet-on-the-Floor EGP_glyc amplitude [0.0, 0.45]
	AFotfIR        float64 // Feet-on-the-Floor peripheral IR amplitude [0.0, 0.50]
}

// Default glucose distribution, exchange, hepatic insulin sensitivity, and CGM
// lag constants calibrated under H2_C3_Hep84. DefaultK1 and DefaultK2 co-scale
// by DefaultK12Mult while preserving the exact plasma-to-tissue ratio.
const (
	DefaultVG      = 1.78 * 0.80 // 1.424 dL/kg (H2_C3_Hep84)
	DefaultK12Mult = 1.65        // Co-scaled plasma<->tissue exchange multiplier
	DefaultK1      = (0.065 * 1.88 / DefaultVG) * DefaultK12Mult
	DefaultK2      = 0.079 * DefaultK12Mult
	DefaultTauCGM  = 7.0
	DefaultHepSens = 0.84 // T1D subcutaneous hepatic insulin sensitivity (no 3:1 portal gradient)
)

// NewStubbingtonModel creates a new model with default T1D literature parameters.
func NewStubbingtonModel(weight, fastingBG, basalRateUHr, timeSinceMeal float64) *StubbingtonModel {
	m := &StubbingtonModel{
		State:                  make([]float64, NumStates),
		BasalRateUHr:           basalRateUHr,
		CurrentTimeSinceMeal:   timeSinceMeal,
		WallClockHour:          -1,
		MinutesSinceWake:       -1,
		EnableGlucagonResponse: true,
		EnableMITL:             true,
	}

	p := &m.Params
	p.BW = weight
	p.VG = DefaultVG
	p.VI = 0.05
	p.Gpb = fastingBG
	p.Ipb = 4.5
	p.K1 = DefaultK1
	p.K2 = DefaultK2

	// Insulin kinetics
	p.M1 = 0.190
	p.M2 = 0.484
	// In T1D, exogenous insulin is cleared from systemic circulation slower than
	// endogenous insulin from the portal vein. We use a plasma half-life of ~7 mins
	// (ln(2) / 7.0 ≈ 0.099) instead of the healthy ~3.5 mins (0.194).
	p.M4 = 0.099
	p.M5 = 0.0304
	p.M6 = 0.6471
	p.Ki = 0.0079

	// Gut (H2_C3_Hep84: solid gastric 0.90x, duodenal BaseKabs 1.80x)
	p.Kmax = 0.0558 * 0.90
	p.Kmin = 0.003 * 0.90 // Honest pyloric floor (prevents 44% unbraked leakage under heavy lipid loads)
	p.KGri = 0.0558 * 0.90
	p.B = 0.80
	p.C = 0.13
	p.F = 0.90 // Hepatic first-pass extraction: ~10% of ingested glucose is extracted by the liver
	p.BaseKabs = 0.057 * 1.12 * 1.80

	// Fat/protein stream defaults (unbraked base rates; coupled to pyloric gate in ComputeDerivatives)
	p.KemptFat = 0.016
	p.KabsFat = 0.008 // Lymphatic chylomicron transit delay (crisper post-peak intestinal fat clearance)
	p.KemptProt = 0.025
	p.KabsProt = 0.010
	p.ProteinGNGFraction = 0.35 // Calibrated with T1 trituration gate + 0.85x Fiasp SC timing + FracSlow=0.08
	p.KProtGNG1 = 0.012         // Amino acid → hepatic GNG processing rate (~2.5-4.5h Ra_prot peak)
	p.KProtGNG2 = 0.010         // Hepatic GNG → glucose release rate
	p.CCKHalfSat = 9000.0
	p.CCKMaxBrake = 0.65 // Max 65% CCK duodenal fat brake component (total duodenal cap 75%)
	p.FBaseExtract = 0.10
	p.FInsulinExtract = 0.20
	p.KPortal = 0.30

	// Liver (dual-pathway)
	// Glycogenolysis: Rothman 1991 — fasting EGP ~2.2 mg/kg/min total,
	// glycogenolysis provides ~50-60% initially, declining as stores deplete.
	// Calibrated so VmaxGlycogenolysis*(900/(900+400)) + VmaxGNG = 0.810 + 0.433 = 1.243 mg/kg/min
	// (matches basal disposal so p_egp = 1.0 is physiologically stable at fasting).
	p.VmaxGlycogenolysis = 1.17 // mg/kg/min (1.17 * 0.6923 = 0.810)
	p.KmGlycogen = 400.0        // mg/kg — half-saturation for glycogen dependence
	p.KGlycInsulin = 0.02 * DefaultHepSens // Fast suppression (Hill): T1D SubQ delivery (no 3:1 portal gradient)
	// Used in a squared function to ignore small basal bumps but crush EGP during meals.
	p.KGlycGlucagon = 0.35 // Attenuated T1D residual hepatic glucagon activation (was 2.0)
	p.KmGlucagonGlyc = 1.0 // Half-saturation for glucagon activation
	// Gluconeogenesis: Rothman 1991 — GNG provides ~40-50% of fasting EGP,
	// rising to ~90% after 24+ hours as glycogen depletes.
	p.VmaxGNG = 0.433          // mg/kg/min baseline (0.810 + 0.433 = 1.243 mg/kg/min matches basal disposal)
	p.KGNGInsulin = 0.001 * DefaultHepSens // Slow suppression: weaker than fast suppression (transcriptional)
	p.KGNGGlucagon = 0.15      // Attenuated T1D residual GNG glucagon activation (was 0.8)
	p.GlycogenMax = 1500.0     // mg/kg (100g for 67kg person)
	p.GlycogenFasting = 900.0  // mg/kg (Rothman 1991: ~60% overnight-fasted capacity, leaving post-meal NHGU headroom)
	// NHGU: T1D subcutaneous delivery lacks the 3:1 portal insulin gradient
	// (Cherrington 1999; Basu 2009), yielding ~20% hepatic extraction vs. ~34% in healthy.
	p.VmaxNHGU = 1.8      // mg/kg/min max (calibrated T1D splanchnic extraction; ablation-verified)
	p.KmNHGUPortal = 15.0 // mg/kg portal glucose half-saturation (Cherrington 1999 / Moore 2012)
	p.KNHGUInsulin = 1.0 * DefaultHepSens // Insulin activation gain (T1D peripheral insulin profile)

	// Chronic hyperglycemia upregulates proximal tubular SGLT2, elevating the
	// renal threshold from ~180 mg/dL to 200-240 mg/dL (Mogensen 1971; DeFronzo 2013).
	p.RenalThreshold = 200.0

	// Disposal (tissue-specific)
	// Muscle: DeFronzo 1985 — ~70% of insulin-mediated disposal
	// GLUT1 (basal): skeletal muscle has LOW GLUT1 density — most GLUT1
	// is in brain/RBC (already in Fcns). GLUT4 is the dominant muscle transporter.
	// Old VmMuscle=1.0 gave <1% ISM contribution at meal peak, making ISM
	// meaningless to the optimizer (stuck at ISM=1.3). VmMuscle=0.40 with
	// VmxMuscle=0.085 gives realistic ISM sensitivity without fasting crash.
	p.VmMuscle = 0.40   // mg/kg/min basal (GLUT1-driven, insulin-independent)
	// Grounded to Dalla Man 2007/2014 whole-body Vmx across muscle (~82%, DeFronzo 1985)
	// and adipose (~18%), co-centered with H2_C3_Hep84, ST6b_Frac14_Vmx1038,
	// and A3_Vmx_0.94 so ISM=1.00x stays neutral at CF=26.9 / ICR=1:7.6g.
	p.VmxMuscle = 0.0558 * 0.99018 * 0.91797 * DefaultSlowTailVmxMult * DefaultIpbAdaptVmxMult
	p.KmMuscle = 225.59 // Michaelis-Menten half-sat for GLUT4 (~1.4 mM, physiological)
	// Adipose: ~10-15% of insulin-mediated disposal
	p.VmAdipose = 0.08                                                // mg/kg/min basal
	p.VmxAdipose = 0.0126 * 0.99018 * 0.91797 * DefaultSlowTailVmxMult * DefaultIpbAdaptVmxMult // Adipose insulin scaling (co-centered with H2_C3_Hep84 + ST6b + A3_Vmx_0.94)
	p.KmAdipose = 250.0 // Slightly higher Km (less dense GLUT4)
	// Brain: fixed — must be 1.0 to balance fasting EGP with VmMuscle=0.50.
	// Fcns=0.85 caused a +0.38 fasting gap (EGP=1.49 vs disposal=1.11),
	// forcing the optimizer to crank ISM to 2.2 to compensate.
	p.Fcns = 1.0
	// Disposal cascade kinetics (ablation-calibrated for crisp peaks/valleys without over-damping)
	p.KReceptor = 0.055 // τ ≈ 18.2 min receptor/GLUT4 cascade effector
	// Physiological GLUT4 translocation kinetics
	p.KGlut4 = 0.05
	p.P2U_slow = DefaultP2USlow  // Parallel slow insulin-action tail (glycogen synthase), τ ≈ 167 min
	p.FracSlow = DefaultFracSlow // ST6b_Frac14_Vmx1038: 14% parallel slow pathway (t95 ≈ 224.8 min)
	p.Kx = 0.0         // Unclamped GLUT4 effector (avoids large-bolus CF compression)
	// SG = 0.0: Bergman's lumped SG combines brain (Fcns), peripheral GLUT1
	// (UidMuscleBasal/UidAdipose), and hepatic glucose effectiveness (Liver.kp2).
	// Keeping SG > 0 double-counts NIMGU (Bergman 1981; Best 1996; Dalla Man 2007).
	p.SG = 0.0
	// Exercise
	p.VmExercise = 2.5   // Max exercise disposal (mg/kg/min)
	p.KmExercise = 200.0 // Exercise half-saturation (mg/kg)

	// Insulin absorption (calibrated at neutral KtrMult = 1.00 to clinical Fiasp clamp:
	// t_max(I) ≈ 40–45 min, t_max(Uid) ≈ 55–65 min; conventional aspart without
	// niacinamide lands near t_max(I) ≈ 55–60 min, t_max(Uid) ≈ 75–85 min).
	p.BaseKtr = DefaultBaseKtr
	p.FiaspKtr = DefaultFiaspKtr
	p.Kn = 0.05 // Niacinamide SC clearance rate (1/min), t½ = ln(2)/0.05 ≈ 13.9 min
	p.KLymph = 0.010 // H7 biphasic tail: slightly slower lymphatic drainage (τ=100m)
	p.Kdeg = 0.003

	// Counter-regulatory (T1D Profile)
	// In established T1D, the alpha-cell glucagon response to hypoglycemia is
	// blunted/absent (Cryer 2002). Defense relies on Epinephrine below ~68 mg/dL.
	p.Kg1 = 0.002 // Heavily blunted T1D static glucagon sensitivity (was 0.01)
	p.Kg2 = 0.005 // Heavily blunted T1D rate glucagon sensitivity (was 0.05)
	p.Kg3 = 0.10
	p.Kg4 = 0.05 // Keep paradoxical meal response
	p.BGThresholdGlucagon = 70.0
	p.BGThresholdEpi = 68.0
	// Epinephrine kicks in below ~68 mg/dL; realistic T1D EGP boost under hyperinsulinemia
	p.KEpi1 = 0.005
	p.KEpi2 = 0.01
	p.KEpiDecay = 0.007
	p.KEpiEGP = 0.50
	p.EpiIR = 0.45

	p.CortisolTauUp = 180.0   // 3 hours to peak stress response
	p.CortisolTauDown = 60.0  // 1 hour to clear when insulin returns
	p.CortisolGain = 1.0      // +100% EGP (doubles basal EGP to ~4.0) to match renal excretion

	// Sensor (modern Dexcom G6/G7 interstitial lag calibrated under S3)
	p.TauCGM = DefaultTauCGM

	// TEF
	p.TEFGain = 0.10
	p.TEFRef = 17.0

	// Tuning defaults
	p.ISM = 1.0
	p.GER = 1.0
	p.EGP = 1.0
	p.IAS = 1.0
	p.Bio = 1.0
	p.KtrMultiplier = 1.0
	p.ADawn = DefaultADawn
	p.AFotf = DefaultAFotf
	p.AFotfIR = DefaultAFotfIR

	// Exact analytical fasting equilibrium at BG = 110 mg/dL (X = 0) under H2_C3_Hep84.
	gt0 := m.steadyStateTissueGlucose(110.0*p.VG, 0)
	effKmA := p.KmAdipose * KmAdiposeScale
	adipMatch := (effKmA + kmMuscleRefGt110) / (p.KmAdipose + kmMuscleRefGt110)
	uidBasal := p.VmMuscle*gt0/(150.0+gt0) + p.VmAdipose*adipMatch*gt0/(effKmA+gt0)
	glycF := p.GlycogenFasting / (p.GlycogenFasting + p.KmGlycogen)
	egpScale := (p.Fcns + uidBasal) / (1.17*glycF + 0.433)
	p.VmaxGlycogenolysis = 1.17 * egpScale
	p.VmaxGNG = 0.433 * egpScale

	// Immutable snapshot of the untuned base parameters. ApplyTuning applies all
	// of its multipliers relative to THIS copy so that repeated ApplyTuning calls
	// are strictly idempotent (they can never compound on tuned values).
	m.baseParams = *p

	m.wireSubsystems()
	m.InitializeFastingState()
	return m
}

// NewStubbingtonModelWithFormulation is NewStubbingtonModel followed by
// ApplyFormulationPreset.
func NewStubbingtonModelWithFormulation(weight, fastingBG, basalRateUHr, timeSinceMeal float64, preset FormulationPreset) *StubbingtonModel {
	m := NewStubbingtonModel(weight, fastingBG, basalRateUHr, timeSinceMeal)
	m.ApplyFormulationPreset(preset)
	return m
}

// ApplyFormulationPreset installs an insulin formulation preset. The preset's
// transit rates become the base values that ApplyTuning's param 16
// (KtrMultiplier) scales, and the preset persists across later ApplyTuning
// calls. Call it before simulating: like ApplyTuning it re-wires the
// subsystems and re-initializes the fasting state.
func (m *StubbingtonModel) ApplyFormulationPreset(preset FormulationPreset) {
	if m.baseParams.RenalThreshold == 0 {
		m.baseParams = m.Params
	}
	p := preset
	m.formulation = &p
	m.baseParams.BaseKtr = preset.BaseKtr
	m.baseParams.FiaspKtr = preset.FiaspKtr
	mult := m.Params.KtrMultiplier
	if mult <= 0 {
		mult = 1.0
	}
	m.Params.BaseKtr = preset.BaseKtr * mult
	m.Params.FiaspKtr = preset.FiaspKtr * mult
	m.wireSubsystems()
	m.InitializeFastingState()
}

// wireSubsystems copies parameters from the flat struct into each subsystem.
func (m *StubbingtonModel) wireSubsystems() {
	p := &m.Params

	prevGut := m.Gut
	m.Gut = GutSubsystem{
		Kmax: p.Kmax, Kmin: p.Kmin, KGri: p.KGri,
		B: p.B, C: p.C,
		BaseKabs: p.BaseKabs, Kabs: p.BaseKabs,
		F:            p.F,
		KPortal:      p.KPortal,
		FBaseExtract: p.FBaseExtract, FInsulinExtract: p.FInsulinExtract,
		KemptFat: p.KemptFat, KabsFat: p.KabsFat,
		CCKHalfSat: p.CCKHalfSat, CCKMaxBrake: p.CCKMaxBrake,
		KemptProt: p.KemptProt, KabsProt: p.KabsProt,
		ProteinGNGFraction: p.ProteinGNGFraction,
		KProtGNG1:          p.KProtGNG1, KProtGNG2: p.KProtGNG2,
		EnableDynamicGI: true, EnableCircadianGastric: true,
		BW: p.BW, Ipb: p.Ipb,
		LiqDeadBuf: prevGut.LiqDeadBuf, LiqDeadHead: prevGut.LiqDeadHead, LiqDeadFrac: prevGut.LiqDeadFrac,
	}

	m.Insulin = InsulinSubsystem{
		VI: p.VI, M1: p.M1, M2: p.M2, M4: p.M4, M5: p.M5, M6: p.M6,
		Ki: p.Ki, Ipb: p.Ipb,
		BaseKtr: p.BaseKtr, FiaspKtr: p.FiaspKtr,
		Kn: p.Kn, EnableNiacinamide: true,
		EnableDualPathway: true, KLymph: p.KLymph,
		Kdeg: p.Kdeg, EnableDepotPenalty: false,
		EnableSiteAgePenalty:      false,
		EnableExerciseSCBloodFlow: true,
	}
	if m.formulation != nil {
		m.Insulin.EnableNiacinamide = m.formulation.EnableNiacinamide
		m.Insulin.MonomerFractionOverride = m.formulation.MonomerFraction
	}

	m.Liver = LiverSubsystem{
		VmaxGlycogenolysis: p.VmaxGlycogenolysis * p.EGP, // EGP tuning scales glycogenolysis
		KmGlycogen:         p.KmGlycogen,
		KGlycInsulin:       p.KGlycInsulin, // Decoupled from ISM — hepatic insulin sensitivity is independent of peripheral
		KGlycGlucagon:      p.KGlycGlucagon,
		KmGlucagonGlyc:     p.KmGlucagonGlyc,
		VmaxGNG:            p.VmaxGNG * p.EGP, // EGP tuning scales GNG too
		KGNGInsulin:        p.KGNGInsulin,
		KGNGGlucagon:       p.KGNGGlucagon,
		GlycogenMax:        p.GlycogenMax,
		GlycogenFasting:    p.GlycogenFasting,
		VmaxNHGU:           p.VmaxNHGU,
		KmNHGUPortal:       p.KmNHGUPortal,
		KNHGUInsulin:       p.KNHGUInsulin,
		EnableFPIA:         true,
		Gpb:                p.Gpb, Ipb: p.Ipb, VG: p.VG,
		ISM: p.ISM, KPortal: p.KPortal,
		// Dalla Man 2007/2014 ke1 = 0.0005 min⁻¹ -> 0.0005 * VG mg/kg/min per mg/dL
		RenalThreshold: p.RenalThreshold, RenalSlope: 0.0005 * p.VG,
		// Epinephrine EGP boost (Params.KEpiEGP replaces a dead 1.5 literal)
		KEpiEGP: p.KEpiEGP,
		// Glucagon response gate (default true — see StubbingtonModel field)
		EnableGlucagonResponse: m.EnableGlucagonResponse,
		ADawn:                  ClampADawn(p.ADawn),
		AFotf:                  ClampAFotf(p.AFotf),
	}

	m.Disposal = DisposalSubsystem{
		VmMuscle: p.VmMuscle, VmxMuscle: p.VmxMuscle * p.ISM, KmMuscle: p.KmMuscle,
		VmAdipose: p.VmAdipose, VmxAdipose: p.VmxAdipose * p.ISM, KmAdipose: p.KmAdipose,
		Fcns: p.Fcns, Kx: p.Kx,
		KReceptor: p.KReceptor * p.IAS, // IAS scales BOTH cascade steps proportionally
		KGlut4:    p.KGlut4 * p.IAS,    // This makes IAS control overall cascade SPEED (timing)
		// while maintaining the step-1:step-2 ratio. ISM controls
		// amplitude. Orthogonal effects break the degeneracy.
		P2U_slow: p.P2U_slow, FracSlow: p.FracSlow,
		SG:         p.SG,
		VmExercise: p.VmExercise, KmExercise: p.KmExercise,
		EnableExerciseContractionUptake: true,
		EnableExerciseInsulinSens:       true, // P3B_16_8h: slow NEAT sensitivity integrator (tau=8h, +16% cap) + AMPK receptor boost
		EnableEndoFFAPriming:            true, // FFA_C28_120_H30: endogenous insulin-suppressed lipolysis / second-meal priming (0.82x->1.10x)
		EnableCircadianInsulinSens:      true,
		EnableGlucoseToxicity:           false, // Chronic glucotoxicity is captured by T1D kp2=0.0007 and RenalThreshold=200; acute feedback loop disabled per ablation findings
		EnableSiteAgeEfficacy:           true,  // P3 centered pod-age efficacy (1.20x Day 1-2 -> 0.85x at 72h; neutral 1.0x when unknown)
		EnableMIIR:                      true,  // Re-enabled Meal-Induced Insulin Resistance
		TEFGain:                         p.TEFGain, TEFRef: p.TEFRef,
		// Epinephrine peripheral IR (Params.EpiIR replaces a dead 0.25 literal)
		EpiIR:   p.EpiIR,
		AFotfIR: ClampAFotfIR(p.AFotfIR),
	}

	m.Endocrine = EndocrineSubsystem{
		Kg1: p.Kg1, Kg2: p.Kg2, Kg3: p.Kg3, Kg4: p.Kg4,
		BGThresholdGlucagon: p.BGThresholdGlucagon,
		// Glucagon response gate (default true) — honored consistently in both
		// the endocrine (secretion) and liver (hepatic response) subsystems.
		EnableGlucagonResponse: m.EnableGlucagonResponse,
		BGThresholdEpi:         p.BGThresholdEpi,
		KEpi1:                  p.KEpi1, KEpi2: p.KEpi2, KEpiDecay: p.KEpiDecay,
		KEpiEGP: p.KEpiEGP, EpiIR: p.EpiIR,
		CortisolTauUp:       p.CortisolTauUp,
		CortisolTauDown:     p.CortisolTauDown,
		CortisolGain:        p.CortisolGain,
		EnableSympathetic:   true,
		SympKa:              0.01167, // 0.7/hr -> per-minute oral absorption rate (IR Tmax ~3h)
		SympKe:              0.00105, // 0.063/hr -> per-minute blended d/l-amphetamine elimination (t1/2 ~11h)
		SympGain:            DefaultSympGain,
		SympWithdrawGain:    0.0,
		SympTolTau:          240.0,
		SympDoseRef:         20.0,
	}
	m.SympGain = DefaultSympGain

	m.Sensor = SensorSubsystem{TauCGM: p.TauCGM}
	if sp := m.sensorPreset; sp != nil {
		m.Sensor.LifeHours = sp.LifeHours
		m.Sensor.WarmupMin = sp.WarmupMin
	}
}

// ApplySensorPreset installs a per-sensor preset. A positive TauMin becomes
// the base TauCGM that ApplyTuning's param 13 scales; LifeHours/WarmupMin
// feed the sensor subsystem. Unset (0) fields change nothing. Persists across
// ApplyTuning. Biofouling constants (10 min tau gain, 72 h span) are
// unchanged; only the onset follows LifeHours.
func (m *StubbingtonModel) ApplySensorPreset(preset SensorPreset) {
	if m.baseParams.RenalThreshold == 0 {
		m.baseParams = m.Params
	}
	p := preset
	m.sensorPreset = &p
	if preset.TauMin > 0 {
		mult := 1.0
		if b := m.baseParams.TauCGM; b > 0 && m.Params.TauCGM > 0 {
			mult = m.Params.TauCGM / b
		}
		m.baseParams.TauCGM = preset.TauMin
		m.Params.TauCGM = preset.TauMin * mult
	}
	m.wireSubsystems()
}

// ApplySensorMetadata applies glucose.SensorMetadata as a sensor preset.
func (m *StubbingtonModel) ApplySensorMetadata(meta glucose.SensorMetadata) {
	m.ApplySensorPreset(SensorPresetFromMetadata(meta))
}

// steadyStateTissueGlucose solves dGt/dt = K1*Gp - K2*Gt - Uid(Gt) = 0
// via fixed-point iteration using the exact muscle + adipose saturation equations.
func (m *StubbingtonModel) steadyStateTissueGlucose(gp, xGlut4 float64) float64 {
	p := &m.Params
	vmxMuscle := 0.0
	vmxAdipose := 0.0
	if xGlut4 > 0 {
		saturatedX := xGlut4
		if p.Kx > 0 {
			saturatedX = p.Kx * xGlut4 / (xGlut4 + p.Kx)
		}
		if saturatedX > 0 {
			r := saturatedX / HighXRecruitmentHalfSat
			saturatedX *= 1.0 + HighXRecruitmentGain*(r*r/(1.0+r*r))
		}
		userMuscleKg := 28.1
		userAdiposeKg := p.BW * 0.26
		refMuscleKg := 70.0 * 0.40
		refAdiposeKg := 70.0 * 0.20
		muscleScale := (userMuscleKg / p.BW) / (refMuscleKg / 70.0)
		adiposeScale := (userAdiposeKg / p.BW) / (refAdiposeKg / 70.0)
		vmxMuscle = p.VmxMuscle * p.ISM * muscleScale * saturatedX
		vmxAdipose = p.VmxAdipose * p.ISM * adiposeScale * saturatedX
	}

	effKmMuscle := p.KmMuscle * KmMuscleScale
	vmxMuscleMatched := vmxMuscle * (effKmMuscle + kmMuscleRefGt110) / (p.KmMuscle + kmMuscleRefGt110)
	effKmAdipose := p.KmAdipose * KmAdiposeScale
	adipMatch := (effKmAdipose + kmMuscleRefGt110) / (p.KmAdipose + kmMuscleRefGt110)

	gt := p.K1 * gp / p.K2
	for iter := 0; iter < 15; iter++ {
		uidMuscle := p.VmMuscle*gt/(150.0+gt) + vmxMuscleMatched*gt/(effKmMuscle+gt)
		uidAdipose := (p.VmAdipose + vmxAdipose) * adipMatch * gt / (effKmAdipose + gt)
		nextGt := (p.K1*gp - (uidMuscle + uidAdipose)) / p.K2
		if nextGt < 0 {
			nextGt = 0
		}
		gt = nextGt
	}
	return gt
}

// ComputeBasalDepotPmol returns the steady-state SC insulin depot (pmol) and
// steady-state plasma/hepatic insulin masses (Ip_ss, Il_ss) for m.BasalRateUHr.
// solveSubQBasalSteadyState computes exact steady-state SC depot states accounting
// for niacinamide-accelerated kFast and local Sub-Q capillary saturation.
// Uses a single coupled fixed-point loop with tight early exit (typically 3-5
// iterations) so ComputeBasalDepotPmol stays cheap inside RK4 EquationsInto.
func (m *StubbingtonModel) solveSubQBasalSteadyState(hexamerRate, monomerRate, niaSS, fSlow, kLymph, kdeg float64) (T1, T2, T3, T4, T5, TLymph, kFast, capSat float64) {
	p := &m.Params
	kFast = p.BaseKtr
	capSat = 1.0
	if kFast <= 0 {
		return
	}
	useNia := m.Insulin.EnableNiacinamide && p.FiaspKtr > 0
	twoTank := m.Insulin.HexamerTwoTank
	invKm := 1.0 / CapillarySatKmPmol
	invKL := 1.0 / kLymph
	const tol = 1e-12

	for i := 0; i < 30; i++ {
		kd := kFast + kdeg
		invKd := 1.0 / kd
		T1 = hexamerRate * invKd
		T2 = (kFast * T1) * invKd
		T3 = (kFast * T2) * invKd
		hexIn := kFast * T2
		if twoTank {
			hexIn = kFast * T1
		}
		T4 = monomerRate / kFast
		T5 = T4 / capSat
		hexExit := hexIn / (kFast*capSat + kdeg)
		newCS := 1.0 / (1.0 + (T5+hexExit)*invKm)
		if twoTank {
			T2 = hexExit
			T3 = 0
		} else {
			T3 = hexExit
		}
		TLymph = (fSlow * kFast * newCS * hexExit) * invKL

		newKF := kFast
		if useNia {
			totalDepot := T1 + T2 + T3 + T4 + T5 + TLymph
			niaRatio := 0.0
			if totalDepot > 0 {
				niaRatio = niaSS / totalDepot
				if niaRatio > 1.0 {
					niaRatio = 1.0
				}
			}
			newKF = p.BaseKtr + niaRatio*(p.FiaspKtr-p.BaseKtr)
		}
		dCS := newCS - capSat
		if dCS < 0 {
			dCS = -dCS
		}
		dKF := newKF - kFast
		if dKF < 0 {
			dKF = -dKF
		}
		capSat = newCS
		kFast = newKF
		if dCS <= tol && dKF <= tol {
			break
		}
	}
	// Ensure T5/hexExit/TLymph match the final converged (kFast, capSat).
	kd := kFast + kdeg
	invKd := 1.0 / kd
	T1 = hexamerRate * invKd
	T2 = (kFast * T1) * invKd
	T3 = (kFast * T2) * invKd
	hexIn := kFast * T2
	if twoTank {
		hexIn = kFast * T1
	}
	T4 = monomerRate / kFast
	T5 = T4 / capSat
	hexExit := hexIn / (kFast*capSat + kdeg)
	if twoTank {
		T2 = hexExit
		T3 = 0
	} else {
		T3 = hexExit
	}
	TLymph = (fSlow * kFast * capSat * hexExit) * invKL
	return
}

func (m *StubbingtonModel) ComputeBasalDepotPmol() (depotPmol, ipSS, ilSS float64) {
	p := &m.Params
	// Anchor steady-state basal reference to nominal/adaptive basal when configured
	// so instantaneous AutoBasal suspends (0 U/h) or upside surges (2.2+ U/h) never
	// invert IOB or falsely choke MITL.
	rateUHr := m.BasalRateUHr
	if m.AdaptiveBasalRateUHr > 0 {
		rateUHr = m.AdaptiveBasalRateUHr
	}
	basalPmolMin := rateUHr * 6000.0 / 60.0

	niaSS := 0.0
	if p.Kn > 0 {
		niaSS = basalPmolMin / p.Kn
	}

	fFast := 1.0
	fSlow := 0.0
	if m.Insulin.EnableDualPathway {
		fFast = DualPathwayFastFrac
		fSlow = DualPathwaySlowFrac
	}
	kLymph := p.KLymph
	if kLymph <= 0 {
		kLymph = 0.010
	}
	// At fasted steady state (Ghrelin = 1.0), enzymaticClamp = 0.50 in insulin.go.
	kdeg := p.Kdeg * 0.50

	monomerFraction := m.Insulin.monomerFraction()
	monomerRate := basalPmolMin * monomerFraction
	hexamerRate := basalPmolMin * (1.0 - monomerFraction)

	var raIBasal float64
	if p.BaseKtr > 0 {
		T1, T2, T3, T4, T5, TLymph, kFast, capSat := m.solveSubQBasalSteadyState(hexamerRate, monomerRate, niaSS, fSlow, kLymph, kdeg)
		hexExit := T3
		if m.Insulin.HexamerTwoTank {
			hexExit = T2
		}
		depotPmol = T1 + T2 + T3 + T4 + T5 + TLymph
		raIBasal = (kFast*capSat*T5 + fFast*kFast*capSat*hexExit + kLymph*TLymph) / p.BW
	} else {
		raIBasal = basalPmolMin / p.BW
	}

	denom := p.M2 + p.M4 - (p.M1 * p.M2 / (p.M1 + p.M6))
	if denom > 0 {
		ipSS = raIBasal / denom
		ilSS = ipSS * p.M2 / (p.M1 + p.M6)
	}
	return depotPmol, ipSS, ilSS
}

// ComputeIOB calculates total active insulin on board (Units) above the basal steady state,
// summing subcutaneous depot, plasma/hepatic insulin, and signaling action compartments.
func (m *StubbingtonModel) ComputeIOB() float64 {
	return m.computeIOBFromState(m.State)
}

// computeIOBFromState is the pure state-vector form of ComputeIOB (safe inside EquationsInto).
func (m *StubbingtonModel) computeIOBFromState(s []float64) float64 {
	if len(s) <= StateId {
		return 0
	}
	p := &m.Params

	totalDepot := s[StateT1] + s[StateT2] + s[StateT3] + s[StateT4] + s[StateT5] + s[StateTLymph]
	basalDepot, ipSS, ilSS := m.ComputeBasalDepotPmol()

	subqIOB := (totalDepot - basalDepot) / 6000.0
	if subqIOB < 0 {
		subqIOB = 0
	}

	plasmaExcess := (s[StateIp] - ipSS) + (s[StateIl] - ilSS)
	if plasmaExcess < 0 {
		plasmaExcess = 0
	}
	plasmaIOB := plasmaExcess * p.BW / 6000.0

	ipb := m.DisposalIpb
	if ipb <= 0 {
		ipb = p.Ipb
	}
	actionExcess := s[StateX] + s[StateXReceptor] + (s[StateI1] - ipb) + (s[StateId] - ipb)
	if actionExcess < 0 {
		actionExcess = 0
	}
	actionIOB := actionExcess * p.VI * p.BW / 6000.0

	return subqIOB + plasmaIOB + actionIOB
}

// Microvascular capillary recruitment constants (StateCapillaryPerf, MI50_v90):
// luminal plasma insulin excess (I_ex = max(0, I - Ib)) opens muscle capillaries
// rapidly (tauOn=8m, tauOff=15m hysteresis) unless blunted by elevated FFA (>450 uM).
const (
	CapillaryPerfIHalfPmolL  = 50.0
	CapillaryPerfTauOnMin    = 8.0
	CapillaryPerfTauOffMin   = 15.0
	CapillaryPerfFFAThreshUM = 450.0
	CapillaryPerfFFAHalfUM   = 350.0
)

// CapillaryPerfFFAFactor returns the FFA blunting factor on endothelial capillary
// recruitment: 1.0 for FFA <= 450 uM, smoothly decaying above 450 uM.
func CapillaryPerfFFAFactor(ffa float64) float64 {
	if ffa <= CapillaryPerfFFAThreshUM {
		return 1.0
	}
	ex := (ffa - CapillaryPerfFFAThreshUM) / CapillaryPerfFFAHalfUM
	return 1.0 / (1.0 + ex*ex)
}

// MITLTransportLimit returns the fractional reduction in K1 caused by MITL
// for gut glucose appearance rate ra (mg/kg/min) and capillary recruitment
// fraction mPerf in [0, 1].
func MITLTransportLimit(ra, mPerf float64) float64 {
	if ra <= 0.5 {
		return 0.0
	}
	if mPerf < 0 {
		mPerf = 0
	} else if mPerf > 1.0 {
		mPerf = 1.0
	}
	excessRa := ra - 0.5
	return 0.50 * (excessRa / (excessRa + 0.75)) * (1.0 - mPerf)
}

// DefaultRolloutAutoBasalCapMult caps speculative upside AutoBasal surges
// during forward rollouts at 2.0x adaptive basal while leaving hypo suspension
// and gPred < target ramp-down untouched (validated in AB4b rollout audit).
const DefaultRolloutAutoBasalCapMult = 2.0

// RecordCGMHistorySample appends a 5-minute G_cgm sample to the rolling
// 15-minute velocity buffer ([t-15m, t-10m, t-5m, t]) and resets the 5-min accumulator.
func (m *StubbingtonModel) RecordCGMHistorySample(bgMgDl float64) {
	if m == nil || bgMgDl <= 0 || math.IsNaN(bgMgDl) || math.IsInf(bgMgDl, 0) {
		return
	}
	if m.CGMHistoryCount < len(m.CGMHistory5m) {
		m.CGMHistory5m[m.CGMHistoryCount] = bgMgDl
		m.CGMHistoryCount++
	} else {
		m.CGMHistory5m[0] = m.CGMHistory5m[1]
		m.CGMHistory5m[1] = m.CGMHistory5m[2]
		m.CGMHistory5m[2] = m.CGMHistory5m[3]
		m.CGMHistory5m[3] = bgMgDl
	}
	m.CGMHistoryAccumMn = 0
}

// UpdateLatestCGMHistorySample updates the most recent buffered G_cgm sample
// (e.g., after EnKF CGM assimilation) without advancing the 5-minute ring.
func (m *StubbingtonModel) UpdateLatestCGMHistorySample(bgMgDl float64) {
	if m == nil || bgMgDl <= 0 || math.IsNaN(bgMgDl) || math.IsInf(bgMgDl, 0) {
		return
	}
	if m.CGMHistoryCount == 0 {
		m.RecordCGMHistorySample(bgMgDl)
		return
	}
	m.CGMHistory5m[m.CGMHistoryCount-1] = bgMgDl
}

// SeedCGMHistory fills the rolling 15-minute buffer from bgMgDl and rateMgDlMin
// ([bg-15*rate, bg-10*rate, bg-5*rate, bg], clamped >= 30 mg/dL).
func (m *StubbingtonModel) SeedCGMHistory(bgMgDl, rateMgDlMin float64) {
	if m == nil || bgMgDl <= 0 || math.IsNaN(bgMgDl) || math.IsInf(bgMgDl, 0) {
		return
	}
	if math.IsNaN(rateMgDlMin) || math.IsInf(rateMgDlMin, 0) {
		rateMgDlMin = 0
	}
	for i := 0; i < len(m.CGMHistory5m); i++ {
		dtBack := float64((len(m.CGMHistory5m) - 1 - i) * 5)
		v := bgMgDl - dtBack*rateMgDlMin
		if v < 30.0 {
			v = 30.0
		}
		m.CGMHistory5m[i] = v
	}
	m.CGMHistoryCount = len(m.CGMHistory5m)
	m.CGMHistoryAccumMn = 0
}

// CGMVelocity15m returns the causal 15-minute G_cgm velocity (mg/dL/min),
// clamped to [-3.0, +3.0]. Returns 0.0 until a full 15-min history exists.
func (m *StubbingtonModel) CGMVelocity15m(currentGcgm float64) float64 {
	if m == nil || m.CGMHistoryCount < len(m.CGMHistory5m) || currentGcgm <= 0 || m.CGMHistory5m[0] <= 0 {
		return 0.0
	}
	dt := 15.0 + m.CGMHistoryAccumMn
	if dt <= 0 {
		return 0.0
	}
	v := (currentGcgm - m.CGMHistory5m[0]) / dt
	if v > 3.0 {
		return 3.0
	}
	if v < -3.0 {
		return -3.0
	}
	return v
}

func (m *StubbingtonModel) effectiveBasalRate(G float64) float64 {
	return m.effectiveBasalRateFromState(m.State, G)
}

const (
	// AutoBasalSuspendIOBWeight shifts the effective 60-min predicted BG used by
	// SmartAdjust suspend/taper logic downward by 6.0 mg/dL per U active IOB.
	AutoBasalSuspendIOBWeight = 6.0
	// AutoBasalSuspendTaperBandMgDl linearly tapers automated basal from adaptive
	// at TargetBG down to 0.0 U/hr at TargetBG - 10.0 mg/dL (100.0 mg/dL at the
	// default 110.0 mg/dL target).
	AutoBasalSuspendTaperBandMgDl = 10.0
)

// effectiveBasalRateFromState models Omnipod 5 SmartAdjust automated basal delivery
// anchored to adaptive_basal_rate, capped at min(4.0*adaptive, max_auto_basal_rate),
// using 60-minute predicted glucose (from interstitial lag velocity), IOB-aware
// predictive suspend (gPred60 - 6.0*IOB), a 10 mg/dL linear taper across
// [TargetBG - 10, TargetBG], and IOB dampening above TargetBG.
func (m *StubbingtonModel) effectiveBasalRateFromState(state []float64, G float64) float64 {
	if !m.EnableAutoBasal || m.AutoBasalGain <= 0 {
		return m.BasalRateUHr
	}
	if m.OP5StateOverride == "manual" {
		return m.BasalRateUHr
	}
	adaptive := m.AdaptiveBasalRateUHr
	if adaptive <= 0 {
		adaptive = m.BasalRateUHr
	}
	maxCap := m.MaxAutoBasalRateUHr
	if maxCap <= 0 {
		maxCap = 6.0
	}
	ceiling := math.Min(4.0*adaptive, maxCap)
	upsideCapMult := m.AutoBasalUpsideCapMult
	if upsideCapMult <= 0 {
		upsideCapMult = 4.0
	}
	upsideCeiling := math.Min(upsideCapMult*adaptive, maxCap)
	iob := 0.0
	if len(state) > StateId {
		iob = m.computeIOBFromState(state)
	}
	iobDamp := 1.0 / (1.0 + 0.35*math.Max(0.0, iob))
	switch m.OP5StateOverride {
	case "automated_suspend":
		return 0.0
	case "automated_max":
		rate := adaptive + (ceiling-adaptive)*iobDamp
		if rate > upsideCeiling {
			rate = upsideCeiling
		}
		return rate
	}

	target := m.TargetBG
	if target <= 0 {
		target = 110.0
	}
	dGdt := 0.0
	if len(state) > StateGcgm && state[StateGcgm] > 0 {
		dGdt = m.CGMVelocity15m(state[StateGcgm])
	}
	gPred := G + 60.0*dGdt
	if gPred < 40.0 {
		gPred = 40.0
	} else if gPred > 450.0 {
		gPred = 450.0
	}

	gEff := gPred - AutoBasalSuspendIOBWeight*math.Max(0.0, iob)
	suspendFloor := target - AutoBasalSuspendTaperBandMgDl
	if gEff <= suspendFloor {
		return 0.0
	}
	if gEff < target {
		return adaptive * (gEff - suspendFloor) / (target - suspendFloor)
	}

	gainScale := m.AutoBasalGain / 1.5
	rawMult := 1.0 + 3.0*gainScale*(gPred-target)/140.0
	if rawMult < 1.0 {
		rawMult = 1.0
	} else if rawMult > 4.0 {
		rawMult = 4.0
	}
	effMult := 1.0 + (rawMult-1.0)*iobDamp
	rate := adaptive * effMult
	if rate > upsideCeiling {
		rate = upsideCeiling
	}
	return rate
}

// ObservedBGAutoBasalRate computes the causal SmartAdjust basal rate (U/hr)
// that would be delivered given an observed CGM BG and observed rate of change
// (mg/dL/min) plus an optional OP5 mode state override, using the model's
// current IOB, AdaptiveBasalRateUHr, TargetBG, AutoBasalGain, and caps.
// Matches effectiveBasalRateFromState's IOB-aware predictive suspend
// (gPred60 - 6.0*IOB) and 10 mg/dL linear taper across [TargetBG - 10, TargetBG].
func (m *StubbingtonModel) ObservedBGAutoBasalRate(obsBG, obsSlopeMgDlMin float64, op5State string) float64 {
	if m.AutoBasalGain <= 0 {
		return m.BasalRateUHr
	}
	if op5State == "manual" {
		return m.BasalRateUHr
	}
	adaptive := m.AdaptiveBasalRateUHr
	if adaptive <= 0 {
		adaptive = m.BasalRateUHr
	}
	maxCap := m.MaxAutoBasalRateUHr
	if maxCap <= 0 {
		maxCap = 6.0
	}
	ceiling := math.Min(4.0*adaptive, maxCap)
	upsideCapMult := m.AutoBasalUpsideCapMult
	if upsideCapMult <= 0 {
		upsideCapMult = 4.0
	}
	upsideCeiling := math.Min(upsideCapMult*adaptive, maxCap)
	iob := m.ComputeIOB()
	iobDamp := 1.0 / (1.0 + 0.35*math.Max(0.0, iob))
	switch op5State {
	case "automated_suspend":
		return 0.0
	case "automated_max":
		rate := adaptive + (ceiling-adaptive)*iobDamp
		if rate > upsideCeiling {
			rate = upsideCeiling
		}
		return rate
	}

	target := m.TargetBG
	if target <= 0 {
		target = 110.0
	}
	gPred := obsBG + 60.0*obsSlopeMgDlMin
	if gPred < 40.0 {
		gPred = 40.0
	} else if gPred > 450.0 {
		gPred = 450.0
	}
	gEff := gPred - AutoBasalSuspendIOBWeight*math.Max(0.0, iob)
	suspendFloor := target - AutoBasalSuspendTaperBandMgDl
	if gEff <= suspendFloor {
		return 0.0
	}
	if gEff < target {
		return adaptive * (gEff - suspendFloor) / (target - suspendFloor)
	}
	gainScale := m.AutoBasalGain / 1.5
	rawMult := 1.0 + 3.0*gainScale*(gPred-target)/140.0
	if rawMult < 1.0 {
		rawMult = 1.0
	} else if rawMult > 4.0 {
		rawMult = 4.0
	}
	effMult := 1.0 + (rawMult-1.0)*iobDamp
	rate := adaptive * effMult
	if rate > upsideCeiling {
		rate = upsideCeiling
	}
	return rate
}

func (m *StubbingtonModel) effectiveFastingBasalRate() float64 {
	if m.EnableAutoBasal && m.AdaptiveBasalRateUHr > 0 {
		return m.AdaptiveBasalRateUHr
	}
	return m.BasalRateUHr
}

// SetAutoBasalConfig sets Omnipod 5 SmartAdjust settings and re-seeds the fasting
// steady-state insulin depot and DisposalIpb when AutoBasal is active so euglycemic
// equilibrium matches AdaptiveBasalRateUHr (preventing spurious fasting drift).
func (m *StubbingtonModel) SetAutoBasalConfig(adaptiveUHr, maxCapUHr, targetBG float64) {
	if m == nil {
		return
	}
	changedAdaptive := false
	if adaptiveUHr > 0 {
		if m.AdaptiveBasalRateUHr != adaptiveUHr {
			changedAdaptive = true
		}
		m.AdaptiveBasalRateUHr = adaptiveUHr
	}
	if maxCapUHr > 0 {
		m.MaxAutoBasalRateUHr = maxCapUHr
	}
	if targetBG > 0 {
		m.TargetBG = targetBG
	}
	if changedAdaptive && m.EnableAutoBasal && m.AdaptiveBasalRateUHr > 0 {
		m.InitializeFastingState()
	}
}

// InitializeFastingState sets the state vector to steady-state fasting.
func (m *StubbingtonModel) InitializeFastingState() {
	p := &m.Params
	Gp0 := p.Gpb * p.VG

	basalPmolMin := m.effectiveFastingBasalRate() * 6000.0 / 60.0

	// Steady-state Niacinamide
	if p.Kn > 0 {
		m.State[StateNia] = basalPmolMin / p.Kn
	}

	// Determine dual-pathway fractions
	fFast := 1.0
	fSlow := 0.0
	if m.Insulin.EnableDualPathway {
		fFast = DualPathwayFastFrac
		fSlow = DualPathwaySlowFrac
	}
	kLymph := p.KLymph
	if kLymph <= 0 {
		kLymph = 0.010
	}
	// At fasted steady state (Ghrelin = 1.0), enzymaticClamp = 0.50 in insulin.go.
	kdeg := p.Kdeg * 0.50

	monomerFraction := m.Insulin.monomerFraction()
	monomerRate := basalPmolMin * monomerFraction
	hexamerRate := basalPmolMin * (1.0 - monomerFraction)

	var RaI_basal float64
	if p.BaseKtr > 0 {
		T1, T2, T3, T4, T5, TLymph, kFast, capSat := m.solveSubQBasalSteadyState(hexamerRate, monomerRate, m.State[StateNia], fSlow, kLymph, kdeg)
		hexExit := T3
		if m.Insulin.HexamerTwoTank {
			hexExit = T2
		}

		m.State[StateT1] = T1
		m.State[StateT2] = T2
		m.State[StateT3] = T3
		m.State[StateT4] = T4
		m.State[StateT5] = T5
		m.State[StateTLymph] = TLymph

		// Exact delivery into plasma accounting for kdeg loss and capillary saturation
		RaI_basal = (kFast*capSat*T5 + fFast*kFast*capSat*hexExit + kLymph*TLymph) / p.BW
	} else {
		RaI_basal = basalPmolMin / p.BW
	}

	// Steady-state plasma insulin concentration (pmol/L)
	// dIl/dt = m2*Ip - (m1+m3)*Il = 0  =>  Il = Ip * m2 / (m1+m3)
	// dIp/dt = -(m2+m4)*Ip + m1*Il + RaI = 0
	// RaI = Ip * (m2 + m4 - m1*m2/(m1+m3))
	denom := p.M2 + p.M4 - (p.M1 * p.M2 / (p.M1 + p.M6))
	Ip0 := RaI_basal / denom
	Il0 := Ip0 * p.M2 / (p.M1 + p.M6)
	I_basal := Ip0 / p.VI

	// Sync peripheral basal insulin baseline across ALL subsystems so fasting
	// basal insulin is treated as the physiological 1.0x reference everywhere
	// (prevents Dalla Man's portal Ipb=4.5 from suppressing fasting EGP/glucagon/FFA).
	effectiveIpb := I_basal
	if effectiveIpb < p.Ipb {
		effectiveIpb = p.Ipb
	}
	m.DisposalIpb = effectiveIpb
	m.Insulin.Ipb = effectiveIpb
	m.Liver.Ipb = effectiveIpb
	m.Gut.Ipb = effectiveIpb

	m.State[StateGp] = Gp0
	m.State[StateIp] = Ip0
	m.State[StateIl] = Il0
	m.State[StateI1] = I_basal // Delayed insulin tracks actual plasma I, not Dalla Man Ipb
	m.State[StateId] = I_basal

	// Pre-charge the X compartment (cascade) so it is in equilibrium with basal insulin
	m.State[StateX] = 0 // Baseline is 0 because cascadeInput = I - IpbAdapt = 0
	m.State[StateXs] = 0
	m.State[StateXReceptor] = 0

	// Compute Gt at true steady state with basal muscle + adipose disposal
	m.State[StateGt] = m.steadyStateTissueGlucose(Gp0, 0)

	m.State[StateGcgm] = p.Gpb
	m.CGMHistoryCount = 0
	m.CGMHistoryAccumMn = 0
	m.RecordCGMHistorySample(p.Gpb)
	m.State[StateRup] = 1.0
	m.State[StateGlycogen] = p.GlycogenFasting
	m.State[StateIpbAdapt] = effectiveIpb // Adaptive zero-point starts at peripheral basal I
	m.State[StateGhrelin] = 1.0           // Assume starting in fully fasted/hungry state
	m.State[StatePlasmaFFA] = 450.0       // Steady state for fasting ((450/tau)*tau = 450, default tau=75)
	m.State[StateHepaticGKAct] = 0.0
	m.State[StateCapillaryPerf] = 0.0
	m.State[StateNEATSens] = 0.0
	m.State[StateEndoFFA] = 1.0
	m.Gut.ResetDeadTime()
	m.PrevBG = p.Gpb
}

// ─── solver.Model Interface ─────────────────────────────────────────────────

func (m *StubbingtonModel) GetBG() float64 {
	return m.State[StateGcgm]
}

func (m *StubbingtonModel) GetPlasmaBG() float64 {
	return m.State[StateGp] / m.Params.VG
}

func (m *StubbingtonModel) GetStateVector() []float64 {
	return m.State
}

func (m *StubbingtonModel) SetStateVector(s []float64) {
	copy(m.State, s)
}

// Post-step clamp registration (ODE audit, Bucket 2, Item 6).
//
// StateSympXRTimer counts down at a piecewise-constant -1/min (endocrine.go)
// and can overshoot below zero under RK4 sub-steps (e.g. a 5-min step from
// 3.5 min evaluates k4 at -1.5 and lands at -0.67), skewing the XR
// delayed-release boundary. Registering solver.PostStepClamp applies the
// >= 0 clamp after EVERY RK4 step on BOTH solver paths (solver.Integrate and
// solver.IntegrateFast) without altering the state vector layout or the RK4
// mathematics. The hook is length-guarded so foreign state vectors
// (Hovorka = 10, UvaPadova = 24/27) pass through untouched.
func init() {
	solver.PostStepClamp = clampPostStepState
}

// clampPostStepState enforces physical floors on states whose derivatives
// are piecewise constant and can overshoot under RK4. Guarded to the exact
// Stubbington state vector length.
func clampPostStepState(s []float64) {
	if len(s) != NumStates {
		return // foreign model vector — leave untouched
	}
	if s[StateSympXRTimer] < 0 {
		s[StateSympXRTimer] = 0
	}
	if s[StateHepaticGKAct] < 0 {
		s[StateHepaticGKAct] = 0
	} else if s[StateHepaticGKAct] > 1.0 {
		s[StateHepaticGKAct] = 1.0
	}
	if s[StateCapillaryPerf] < 0 {
		s[StateCapillaryPerf] = 0
	} else if s[StateCapillaryPerf] > 1.0 {
		s[StateCapillaryPerf] = 1.0
	}
	if s[StateNEATSens] < 0 {
		s[StateNEATSens] = 0
	} else if s[StateNEATSens] > 1.0 {
		s[StateNEATSens] = 1.0
	}
	if s[StateEndoFFA] < 0 {
		s[StateEndoFFA] = 0
	} else if s[StateEndoFFA] > 1.0 {
		s[StateEndoFFA] = 1.0
	}
}

func (m *StubbingtonModel) NumODEStates() int { return NumStates }

func (m *StubbingtonModel) AddMeal(totalCarbs, sugars, fat, protein, fiber, gi float64) {
	// Bio multiplier removed: the optimizer must not be allowed to conjure
	// or destroy food mass. Inputs are exactly what was logged.
	tefCharge := m.Gut.AddMeal(m.State, totalCarbs, sugars, fat, protein, fiber, gi)
	m.State[StateTEFGut] += tefCharge
	m.CurrentTimeSinceMeal = 0
	m.EGPOffset = 0.0 // Reset offset when eating — let the carb physics drive everything
}

// AddMealWithViscosity adds a meal carrying optional stored food-matrix viscosity.
// Strictly falls back to AddMeal behavior when matrixSource == "" or viscosity <= 0.
func (m *StubbingtonModel) AddMealWithViscosity(totalCarbs, sugars, fat, protein, fiber, gi, viscosity float64, matrixSource string) {
	tefCharge := m.Gut.AddMealWithViscosity(m.State, totalCarbs, sugars, fat, protein, fiber, gi, viscosity, matrixSource)
	m.State[StateTEFGut] += tefCharge
	m.CurrentTimeSinceMeal = 0
	m.EGPOffset = 0.0
}

// SetPendingMealViscosity configures a planned meal's viscosity for subsequent
// AddMealChunk calls during MPC forward rollouts (Log & Optimize).
func (m *StubbingtonModel) SetPendingMealViscosity(viscosity float64, matrixSource string) {
	m.Gut.SetPendingMealViscosity(viscosity, matrixSource)
}

// SetNextMealFructoseShare configures the fructose share of sugars_g (in [0, 1])
// for the next carbohydrate meal added to this model.
func (m *StubbingtonModel) SetNextMealFructoseShare(share float64) {
	m.Gut.SetNextMealFructoseShare(share)
}

// AddMealChunk adds a 1-minute or multi-minute meal chunk while passing full-meal fat and solid
// context so lipid trapping and matrix partitioning remain invariant to chunking duration.
func (m *StubbingtonModel) AddMealChunk(totalCarbs, sugars, fat, protein, fiber, gi, totalMealFatG, totalMealSolidG float64) {
	tefCharge := m.Gut.AddMealWithMealContext(m.State, totalCarbs, sugars, fat, protein, fiber, gi, totalMealFatG, totalMealSolidG)
	m.State[StateTEFGut] += tefCharge
	m.CurrentTimeSinceMeal = 0
	m.EGPOffset = 0.0
}

func (m *StubbingtonModel) AddInsulin(units float64) {
	// Directly convert units to pmol and inject into SC compartments.
	// This avoids discrete ODE integration errors caused by finite step sizes.
	pmol := units * 6000.0 // 1 U = 6000 pmol

	currentDepot := m.State[StateT1] + m.State[StateT2] + m.State[StateT3] +
		m.State[StateT4] + m.State[StateT5] + m.State[StateTLymph]
	postDepot := currentDepot + pmol

	// Binder Large-Bolus Dual-Pool Split: larger depots (>3.0U) sequester a rising fraction
	// of hexamers into deep low-surface-area tissue (TLymph) that releases slowly over 2–5h.
	deepFraction := 0.0
	if m.Insulin.EnableDepotPenalty && postDepot > 18000.0 {
		deepFraction = (postDepot - 18000.0) / 120000.0
		if deepFraction < 0.0 {
			deepFraction = 0.0
		} else if deepFraction > 0.35 {
			deepFraction = 0.35
		}
	}

	if m.Insulin.EnableNiacinamide {
		// Fiasp: True biphasic model matching insulin.go (60% default monomer / 40% hexamer).
		// Monomers enter the 2-compartment diffusion chain (T4 -> T5 -> plasma).
		// Hexamers split between superficial dissociation and deep TLymph pool.
		monomer := pmol * m.Insulin.monomerFraction()
		hexamer := pmol - monomer
		deepHex := hexamer * deepFraction
		fastHex := hexamer - deepHex
		m.State[StateT1] += fastHex
		m.State[StateTLymph] += deepHex
		m.State[StateT4] += monomer
	} else {
		deepHex := pmol * deepFraction
		fastHex := pmol - deepHex
		m.State[StateT1] += fastHex
		m.State[StateTLymph] += deepHex
	}

	m.State[StateNia] += pmol
}

func (m *StubbingtonModel) SetBasalRate(rateUHr float64) {
	m.BasalRateUHr = rateUHr
}

// SetOnlineISM updates effective insulin sensitivity across peripheral disposal and liver
// without resetting ODE state, enabling online EnKF adaptation to temporary resistance or occlusion.
func (m *StubbingtonModel) SetOnlineISM(ism float64) {
	if ism <= 0 {
		return
	}
	m.Params.ISM = ism
	m.Disposal.VmxMuscle = m.Params.VmxMuscle * ism
	m.Disposal.VmxAdipose = m.Params.VmxAdipose * ism
	m.Liver.ISM = ism
}

// Equations computes the full ODE derivative vector by delegating to each
// organ subsystem and assembling the results.
func (m *StubbingtonModel) Equations(t float64, state []float64) []float64 {
	out := make([]float64, NumStates)
	m.EquationsInto(t, state, out)
	return out
}

// EquationsInto writes derivatives into a pre-allocated slice (RK4 fast path)
// without allocating or mutating any model struct fields.
func (m *StubbingtonModel) EquationsInto(t float64, state []float64, dst []float64) {
	for i := range dst {
		dst[i] = 0
	}

	p := &m.Params
	Gp := state[StateGp]
	Gt := state[StateGt]
	G := Gp / p.VG

	effBasal := m.effectiveBasalRateFromState(state, G)

	// CLOCK CONVENTION: `t` is integration time WITHIN the current solver step
	// (each driver restarts it at 0 every ≤5-minute bucket). It is NOT wall-clock
	// time and must never be added to the circadian hour. The model's
	// WallClockHour is advanced exclusively by SetWallClockHour /
	// AdvanceWallClock — exactly one 1/60-hour increment per elapsed minute in
	// both the replay path and PredictTrajectory/PredictTrajectoryFast. The old
	// `+ t/60.0` here double-counted elapsed time in the forecast path (which
	// already advances the clock per step) and made the RHS depend on step
	// position within a bucket.
	ctx := &StepContext{
		T:                t,
		TimeSinceMeal:    m.CurrentTimeSinceMeal,
		WallClockHour:    m.WallClockHour,
		ActivityLevel:    clampActivityLevel(m.ActivityLevel),
		BW:               p.BW,
		BasalInsulinRate: effBasal * 6000.0 / 60.0,
		SiteAgeHours:       m.SiteAgeHours,
		Trailing72hBG:      m.Trailing72hBG,
		SensorAgeHours:     m.SensorAgeHours,
		HasWakeTime:        m.HasWakeTime,
		MinutesSinceWake:   m.MinutesSinceWake,
		CaffeineNorm:       NormalizedCaffeineLoad(m.ActiveCaffeineLoadMg()),
		ActiveAlcoholGrams: m.ActiveAlcoholLoadGrams(),
	}

	// 1. Read current endocrine effectors from state (pure, no struct mutation)
	endoOut := m.Endocrine.GetCurrentOutputs(state)

	// 2. Insulin subsystem
	insOut, insDeriv := m.Insulin.ComputeDerivatives(state, ctx, ctx.BasalInsulinRate)
	mergeDerivs(dst, insDeriv)

	// 3. Gut subsystem
	gutOut, gutDeriv := m.Gut.ComputeDerivatives(state, ctx, insOut.Id, G)
	mergeDerivs(dst, gutDeriv)

	// 4. Disposal subsystem
	dispOut, dispDeriv := m.Disposal.ComputeDerivatives(state, ctx,
		insOut, Gp, Gt, p.Gpb, p.VG, m.DisposalIpb, gutOut.Ra, endoOut.EpiEffect, gutOut.FFA)
	mergeDerivs(dst, dispDeriv)

	// 5. Liver subsystem — use effective X from disposal output
	effectiveX := dispOut.EffectiveX

	// Decay the EGPOffset over time based on the integration time (t).
	decayedEGPOffset := m.EGPOffset * math.Exp(-t/EGPOffsetDecayTauMin)

	liverOut, liverDeriv := m.Liver.ComputeDerivatives(state, ctx,
		insOut, endoOut, gutOut, Gp, Gt, effectiveX, state[StateXs], decayedEGPOffset)
	mergeDerivs(dst, liverDeriv)

	// 6. Sensor
	plasmaBG := Gp / p.VG
	dst[StateGcgm] = m.Sensor.ComputeDerivatives(state, plasmaBG, ctx)

	// 7. Microvascular capillary recruitment (StateCapillaryPerf) + MITL.
	// Luminal plasma insulin excess (I_ex = max(0, I - Ib)) opens muscle capillaries
	// rapidly (tauOn=8m, tauOff=15m) unless blunted by elevated plasma FFA (>450 uM).
	mPerf := state[StateCapillaryPerf]
	if mPerf < 0 {
		mPerf = 0
	} else if mPerf > 1.0 {
		mPerf = 1.0
	}
	ibRef := m.DisposalIpb
	if ibRef <= 0 {
		ibRef = p.Ipb
	}
	iEx := insOut.I - ibRef
	if iEx < 0 {
		iEx = 0
	}
	targetPerf := 0.0
	if iEx > 0 {
		i2 := iEx * iEx
		ih2 := CapillaryPerfIHalfPmolL * CapillaryPerfIHalfPmolL
		targetPerf = (i2 / (i2 + ih2)) * CapillaryPerfFFAFactor(gutOut.FFA)
	}
	if targetPerf >= mPerf {
		dst[StateCapillaryPerf] = (targetPerf - mPerf) / CapillaryPerfTauOnMin
	} else {
		dst[StateCapillaryPerf] = (targetPerf - mPerf) / CapillaryPerfTauOffMin
	}

	effectiveK1 := p.K1
	if m.EnableMITL && gutOut.Ra > 0.5 {
		transportLimit := MITLTransportLimit(gutOut.Ra, mPerf)
		effectiveK1 *= (1.0 - transportLimit)
	}

	// 8. Assemble core glucose pool derivatives
	totalRa := gutOut.EffectiveRa + liverOut.FPIABoost

	dst[StateGp] = liverOut.EGP + totalRa - dispOut.Uii -
		effectiveK1*Gp + p.K2*Gt - dispOut.UidNIMGU -
		liverOut.NHGUDisposal - liverOut.RenalExcretion

	dst[StateGt] = effectiveK1*Gp - p.K2*Gt - dispOut.Uid

	// 9. Endocrine derivatives using instantaneous plasma glucose rate dG/dt
	bgRateMgDlMin := dst[StateGp] / p.VG
	ipbRef := m.DisposalIpb
	if ipbRef <= 0 {
		ipbRef = p.Ipb
	}
	_, endoDeriv := m.Endocrine.ComputeDerivatives(state,
		G, bgRateMgDlMin, insOut.I, ipbRef, state[StateQgutCarb], ctx.ActivityLevel)
	mergeDerivs(dst, endoDeriv)
}

// Clone creates a deep copy for parallel optimizer evaluation.
// Returns solver.Model to satisfy the interface.
func (m *StubbingtonModel) Clone() solver.Model {
	c := *m
	c.State = make([]float64, len(m.State))
	copy(c.State, m.State)
	if len(m.CaffeineDoses) > 0 {
		c.CaffeineDoses = make([]CaffeineDose, len(m.CaffeineDoses))
		copy(c.CaffeineDoses, m.CaffeineDoses)
	}
	if len(m.AlcoholDoses) > 0 {
		c.AlcoholDoses = make([]AlcoholDose, len(m.AlcoholDoses))
		copy(c.AlcoholDoses, m.AlcoholDoses)
	}
	return &c
}

// ─── Missing solver.Model Interface Methods ─────────────────────────────────

// InjectBG gently aligns the simulation to the actual CGM reading
// without recalculating the basal steady-state parameters.
func (m *StubbingtonModel) InjectBG(bgMgDl float64) {
	p := &m.Params
	if bgMgDl <= 0 {
		return
	}
	newGp := bgMgDl * p.VG
	m.State[StateGp] = newGp
	m.State[StateGt] = m.steadyStateTissueGlucose(newGp, m.State[StateX])
	m.State[StateGcgm] = bgMgDl
	m.PrevBG = bgMgDl
	m.CGMHistoryCount = 0
	m.CGMHistoryAccumMn = 0
	m.RecordCGMHistorySample(bgMgDl)
}

// InjectBGWithRate aligns simulation to CGM reading while preserving rate information.
// Used at the context→eval boundary so the prediction inherits the BG slope.
//
// CRITICAL: The CGM measures interstitial fluid glucose (Gcgm), which LAGS plasma
// glucose (Gp/VG) by TauCGM (~15 min). When BG is changing, we must DECONVOLVE
// the sensor lag to recover the true plasma glucose:
//
//	dGcgm/dt = (Gp/VG - Gcgm) / TauCGM
//	→ Gp/VG = Gcgm + dGcgm/dt × TauCGM
//
// Without this correction, a falling BG at -1.3 mg/dL/min sets Gp 20 mg/dL too
// high (plasma has already dropped but CGM hasn't caught up). This systematic
// upward bias at every meal case study forces ISM to its floor.
//
// Matches UvaPadova InjectBGWithRate (lines 1139-1202) which does the same offset.
func (m *StubbingtonModel) InjectBGWithRate(bgMgDl, rateMgDlMin float64) {
	p := &m.Params
	if bgMgDl <= 0 {
		return
	}

	// Step 1: Deconvolve CGM lag to recover true plasma glucose
	// plasmaBG = Gcgm + rate × TauCGM
	// Clamp to ±20 mg/dL to prevent non-physiological gaps (Basu 2013)
	rateOffset := rateMgDlMin * p.TauCGM
	if rateOffset > 20.0 {
		rateOffset = 20.0
	} else if rateOffset < -20.0 {
		rateOffset = -20.0
	}
	plasmaBG := bgMgDl + rateOffset
	if plasmaBG < 30.0 {
		plasmaBG = 30.0 // Physiological floor
	}

	// Step 2: Calculate how far our current plasma state is from the target
	currentPlasmaBG := m.State[StateGp] / p.VG
	bgOffset := plasmaBG - currentPlasmaBG

	// Step 3: Shift plasma glucose mass to correct the offset
	deltaGp := bgOffset * p.VG
	oldGp := m.State[StateGp]
	m.State[StateGp] += deltaGp
	if m.State[StateGp] < 30.0*p.VG {
		m.State[StateGp] = 30.0 * p.VG
	}
	actualDeltaGp := m.State[StateGp] - oldGp

	// Step 4: Shift tissue glucose mass to EXACTLY preserve dGt/dt.
	// This prevents the prediction trajectory from artificially flattening
	// by wiping out the momentum of the incoming carbohydrates or active insulin.
	deltaGt := actualDeltaGp * p.K1 / p.K2
	m.State[StateGt] += deltaGt
	if m.State[StateGt] < 0 {
		m.State[StateGt] = 0
	}

	// Step 5: Set CGM sensor to the actual reading (NOT the deconvolved plasma)
	m.State[StateGcgm] = bgMgDl
	m.PrevBG = bgMgDl
	m.SeedCGMHistory(bgMgDl, rateMgDlMin)
}

// AlignToSensor gently teleports the glucose state to match the sensor reading
// WITHOUT destroying the physical derivatives (dGp/dt and dGt/dt).
// This is critical for preserving the model's awareness of impending peaks/dips
// driven by meal absorption or insulin action.
func (m *StubbingtonModel) AlignToSensor(actualBG float64) {
	if actualBG <= 0 {
		return
	}

	// How far off is our sensor state?
	bgOffset := actualBG - m.State[StateGcgm]

	// Shift plasma glucose mass to correct the sensor offset
	deltaGp := bgOffset * m.Params.VG
	oldGp := m.State[StateGp]
	m.State[StateGp] += deltaGp
	if m.State[StateGp] < 30.0*m.Params.VG {
		// Enforce physiological floor (30 mg/dL)
		m.State[StateGp] = 30.0 * m.Params.VG
	}
	actualDeltaGp := m.State[StateGp] - oldGp

	// Shift tissue glucose mass to EXACTLY preserve dGt/dt.
	// dGt/dt = K1*Gp - K2*Gt - Uid
	// To keep dGt/dt constant when Gp changes by deltaGp, Gt must change by deltaGt:
	// K1*(Gp + actualDeltaGp) - K2*(Gt + deltaGt) = K1*Gp - K2*Gt
	// K1*actualDeltaGp - K2*deltaGt = 0  =>  deltaGt = actualDeltaGp * K1 / K2
	deltaGt := actualDeltaGp * m.Params.K1 / m.Params.K2
	m.State[StateGt] += deltaGt
	if m.State[StateGt] < 0 {
		m.State[StateGt] = 0
	}

	// Snap sensor to actual
	m.State[StateGcgm] = actualBG
	m.PrevBG = actualBG
	m.CGMHistoryCount = 0
	m.CGMHistoryAccumMn = 0
	m.RecordCGMHistorySample(actualBG)
}

// SetTimeSinceMeal updates the model's internal tracker for fasting kinetics.
func (m *StubbingtonModel) SetTimeSinceMeal(minutes float64) {
	m.CurrentTimeSinceMeal = minutes
}

// SetWallClockHour updates the model's wall-clock hour for circadian modifiers.
func (m *StubbingtonModel) SetWallClockHour(hour float64) {
	m.WallClockHour = hour
}

// clampActivityLevel clamps a raw activity intensity to the physiological
// [0, 1] range. Step-rate inputs (e.g. steps/min ÷ 120) or UI values can exceed
// the range; downstream modifiers (AMPK charge, ExerciseSCBloodFlowFactor,
// anaerobic epinephrine in endocrine.go) all assume a normalized input.
func clampActivityLevel(level float64) float64 {
	if level < 0 {
		return 0
	}
	if level > 1 {
		return 1
	}
	return level
}

// SetActivityLevel updates the model's exercise intensity (clamped to [0, 1]).
func (m *StubbingtonModel) SetActivityLevel(level float64) {
	m.ActivityLevel = clampActivityLevel(level)
}

// ─── Optimizer Integration Methods ──────────────────────────────────────────

// AddStimulantDose adds a sympathomimetic (e.g. Adderall) dose for EGP boost.
// isXR indicates extended release formulation.
func (m *StubbingtonModel) AddStimulantDose(doseMg float64, isXR bool) {
	// For Stubbington, sympathetic drive uses proper ODE states for gut absorption.
	if isXR {
		// XR: 50% immediate, 50% delayed (4 hour / 240m delay)
		m.State[StateSympGutIR] += doseMg * 0.5
		m.State[StateSympGutXR] += doseMg * 0.5
		m.State[StateSympXRTimer] = 240.0 // Set timer to 4 hours (240 min)
	} else {
		m.State[StateSympGutIR] += doseMg
	}
}

// AdaptEGPFromBGs dynamically tunes the EGP based on the recent CGM drift.
// CRITICAL: We do NOT use an integral controller on absolute error. That causes infinite 
// memory winding and extrapolates transient drops/climbs forever into the future. 
// Instead, we extract the actual BG slope and apply a proportional, decaying EGPOffset.
func (m *StubbingtonModel) AdaptEGPFromBGs(recentBGs []float64, timeSinceMeal float64) {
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
		egpAdjustment := slope * m.Params.VG * 2.0

		// Clamp the offset to prevent extreme divergence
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

// ApplyTuning maps the 16-element optimizer tuning vector to model parameters.
// Uses the SAME parameter indices as UvaPadova for head-to-head comparison.
//
// Key difference from UvaPadova: ISM and IAS now affect different things:
//   - ISM → VmxMuscle, VmxAdipose (disposal amplitude)
//   - IAS → KReceptor (disposal onset shape)
//
// This breaks the ISM×IAS degeneracy that plagues the UvaPadova model.
func (m *StubbingtonModel) ApplyTuning(params []float64) {
	if len(params) < 3 {
		return
	}

	// IDEMPOTENCY: ApplyTuning applies all multipliers relative to the
	// immutable baseParams snapshot captured at construction, never relative
	// to the current (possibly already-tuned) values. Repeated calls with the
	// same vector therefore converge to bit-identical parameters instead of
	// compounding. A lazy back-fill guard covers models constructed via a
	// zero-value struct literal (baseParams unset) — the first ApplyTuning
	// snapshots the then-current params as the untuned base.
	if m.baseParams.RenalThreshold == 0 {
		m.baseParams = m.Params
	}
	b := &m.baseParams

	p := &m.Params

	// p[0] = ISM (Insulin Sensitivity Multiplier)
	// In Stubbington: scales VmxMuscle and VmxAdipose (disposal amplitude only).
	// Does NOT affect receptor kinetics (that's IAS's job).
	p.ISM = params[0]

	// p[1] = GER (Gastric Emptying Rate)
	// Scales Kmax, Kmin, KGri, and coupled KemptFat/KemptProt — always
	// relative to the untuned base (idempotent).
	p.GER = params[1]
	p.Kmax = b.Kmax * params[1]
	p.Kmin = b.Kmin * params[1]
	p.KGri = b.KGri * params[1]
	p.KemptFat = b.KemptFat * params[1]
	p.KemptProt = b.KemptProt * params[1]

	// p[2] = EGP Multiplier
	p.EGP = params[2]

	// p[3] = IAS (Insulin Action Speed)
	// In Stubbington: scales BOTH KReceptor and KGlut4 proportionally.
	// This controls overall cascade TIMING without affecting amplitude (ISM's job).
	if len(params) >= 4 {
		p.IAS = params[3]
	}

	// p[4] = Meal Size Multiplier (Carb Bioavailability / Counting Error)
	// Because Stubbington handles true bioavailability via dynamic portal extraction,
	// this parameter strictly represents user carb counting errors (e.g. 1.2 = ate 20% more than logged).
	if len(params) >= 5 {
		p.Bio = params[4]
	}

	// p[9] = VG Multiplier — applied to the base value (idempotent)
	vgRef := b.VG
	if vgRef <= 0 {
		vgRef = DefaultVG
	}
	if len(params) >= 10 {
		p.VG = b.VG * params[9]
		// K1 decoupling: same as UvaPadova — prevent flux inflation.
		// Derived from the base pair (b.K1, b.VG) so it does not compound.
		if p.VG > 0 {
			p.K1 = b.K1 * (vgRef / p.VG)
		}
	}

	// p[16] = KtrMultiplier (Insulin Absorption Speed) — relative to base
	if len(params) >= 17 {
		p.KtrMultiplier = params[16]
		p.BaseKtr = b.BaseKtr * params[16]
		p.FiaspKtr = b.FiaspKtr * params[16]
	}

	// p[17] = Renal Threshold Multiplier (SGLT2 Upregulation) — anchored at 200
	if len(params) >= 18 {
		p.RenalThreshold = 200.0 * params[17]
	}

	// p[2] = EGP multiplier — set BEFORE wireSubsystems so the liver
	// initializes with the correct hepatic output. Previously this was
	// applied after InitializeFastingState, causing the liver to start
	// at EGP=1.0 and then jump to the actual value on the first ODE step.
	p.EGP = params[2]

	// Re-wire subsystems with the new parameters (ISM, IAS, EGP now scale correctly).
	// wireSubsystems preserves all feature-switch booleans that the caller may
	// have set on the subsystems (EnableExerciseInsulinSens, EnableGlucoseToxicity,
	// the model's EnableAutoBasal, etc.) — no feature switch is silently reset.
	m.wireSubsystems()
	m.InitializeFastingState()

	// p[5] = Fasting EGP Decay — NOT USED in Stubbington (glycogen depletion is emergent)
	// Ignored for compatibility.

	// p[4] = Carb Bioavailability — DISCONNECTED from AddMeal.
	// Bio multiplier was removed from AddMeal to prevent the optimizer from
	// conjuring or destroying food mass. p.Bio is still stored but has no effect.

	// p[6] = Fat Delay Multiplier — relative to base KabsFat (idempotent)
	if len(params) >= 7 {
		m.Gut.KabsFat = b.KabsFat * params[6]
	}

	// p[7] = Protein Delay Multiplier — relative to base KabsProt (idempotent)
	if len(params) >= 8 {
		m.Gut.KabsProt = b.KabsProt * params[7]
	}

	// p[8] = Auto-Basal Gain
	if len(params) >= 9 {
		m.AutoBasalGain = params[8]
	}

	// p[10] = Glucagon Sensitivity (Kg1)
	if len(params) >= 11 {
		m.Endocrine.Kg1 = params[10]
	}

	// p[11] = Glucagon Rate Response (Kg2)
	if len(params) >= 12 {
		m.Endocrine.Kg2 = params[11]
	}

	// p[12] = T1D Paradoxical Glucagon (Kg4)
	if len(params) >= 13 {
		m.Endocrine.Kg4 = params[12]
	}

	// p[13] = TauCGM Multiplier — relative to base TauCGM (idempotent)
	if len(params) >= 14 {
		m.Sensor.TauCGM = b.TauCGM * params[13]
	}

	// p[14] = SympGain
	if len(params) >= 15 {
		m.SympGain = params[14]
		m.Endocrine.SympGain = params[14]
	}

	// p[18] = SympWithdrawGain (optional biphasic evening withdrawal gain)
	if len(params) >= 19 {
		m.Endocrine.SympWithdrawGain = params[18]
	}

	// p[19] = SympNHGUInhib (optional sympathetic inhibition of NHGU glycogen storage)
	if len(params) >= 20 {
		m.Liver.SympNHGUInhib = params[19]
	}

	// p[20] = ADawn (circadian dawn EGP_glyc amplitude [0.0, 0.50])
	if len(params) >= 21 {
		p.ADawn = ClampADawn(params[20])
		m.Liver.ADawn = p.ADawn
	}

	// p[21] = AFotf (wake-triggered FOTF EGP_glyc amplitude [0.0, 0.45])
	if len(params) >= 22 {
		p.AFotf = ClampAFotf(params[21])
		m.Liver.AFotf = p.AFotf
	}

	// p[22] = AFotfIR (wake-triggered FOTF peripheral IR amplitude [0.0, 0.50])
	if len(params) >= 23 {
		p.AFotfIR = ClampAFotfIR(params[22])
		m.Disposal.AFotfIR = p.AFotfIR
	}

	if len(params) >= 15 {
		m.Endocrine.EnableSympathetic = m.Endocrine.SympGain > 0 || m.Endocrine.SympWithdrawGain > 0
	}

	// p[15] = Km0 — FIXED at 1.0 (molecular constant)
	// No-op for Stubbington: we have tissue-specific Km values that aren't scaled.
}

// mergeDerivs adds non-zero derivatives from src into dst.
func mergeDerivs(dst []float64, src [NumStates]float64) {
	for i, v := range src {
		if v != 0 {
			dst[i] += v
		}
	}
}

// DiagnosticSnapshot for debugging (matches UvaPadova format).
type DiagnosticSnapshot struct {
	BG, Ra, EGP, Uid, Uii, NIMGU, NHGU float64
	E, SRGlucagon, EpiEffect           float64
	X, Xs, XReceptor, I, Rup           float64
	Qsto, Qgut, TotalDepot             float64
	GPortal, QgutFat                   float64
	Glycogen                           float64
	RaI                                float64
	ADawn, AFotf, AFotfIR              float64
	DawnMult, FOTFMult                 float64
	FOTFISFactor                       float64
	HasWakeTime                        bool
	MinutesSinceWake                   float64
	ActiveCaffeineMg                   float64
	CaffeineNorm                       float64
	CaffeineISFactor                   float64
	CaffeineEGPMult                    float64
	ActiveAlcoholGrams                 float64
	AlcoholEGPFactor                   float64
}

func (m *StubbingtonModel) GetDiagnostics() DiagnosticSnapshot {
	s := m.State
	p := &m.Params
	Gp := s[StateGp]
	Gt := s[StateGt]
	G := Gp / p.VG

	activeCaffMg := m.ActiveCaffeineLoadMg()
	caffNorm := NormalizedCaffeineLoad(activeCaffMg)
	activeAlcG := m.ActiveAlcoholLoadGrams()

	// Recompute subsystem fluxes to populate the diagnostic snapshot.
	// These are transient rates that Equations() computes and discards.
	ctx := &StepContext{
		T:                  0,
		TimeSinceMeal:      m.CurrentTimeSinceMeal,
		WallClockHour:      m.WallClockHour,
		ActivityLevel:      m.ActivityLevel,
		BW:                 p.BW,
		BasalInsulinRate:   m.BasalRateUHr * 6000.0 / 60.0,
		SiteAgeHours:       m.SiteAgeHours,
		Trailing72hBG:      m.Trailing72hBG,
		HasWakeTime:        m.HasWakeTime,
		MinutesSinceWake:   m.MinutesSinceWake,
		CaffeineNorm:       caffNorm,
		ActiveAlcoholGrams: activeAlcG,
	}

	insOut, _ := m.Insulin.ComputeDerivatives(s, ctx, ctx.BasalInsulinRate)
	endoOut := m.Endocrine.GetCurrentOutputs(s)
	gutOut, _ := m.Gut.ComputeDerivatives(s, ctx, insOut.Id, G)
	dispOut, _ := m.Disposal.ComputeDerivatives(s, ctx,
		insOut, Gp, Gt, p.Gpb, p.VG, m.DisposalIpb, gutOut.Ra, endoOut.EpiEffect, gutOut.FFA)
	liverOut, _ := m.Liver.ComputeDerivatives(s, ctx,
		insOut, endoOut, gutOut, Gp, Gt, dispOut.EffectiveX, s[StateXs], m.EGPOffset)

	return DiagnosticSnapshot{
		BG:               G,
		Ra:               gutOut.EffectiveRa,
		EGP:              liverOut.EGP,
		Uid:              dispOut.Uid,
		Uii:              dispOut.Uii,
		NIMGU:            dispOut.UidNIMGU,
		NHGU:             liverOut.NHGUDisposal,
		E:                liverOut.RenalExcretion,
		SRGlucagon:       s[StateSRGlucagon],
		EpiEffect:        s[StateEpiEffect],
		X:                s[StateX],
		Xs:               s[StateXs],
		XReceptor:        s[StateXReceptor],
		I:                insOut.I,
		Rup:              s[StateRup],
		Qsto:             s[StateQsto1Carb] + s[StateQsto2Carb] + s[StateQstoLiqCarb] + s[StateQstoLiq2Carb],
		Qgut:             s[StateQgutCarb],
		TotalDepot:       insOut.TotalDepot,
		GPortal:          s[StateGPortal],
		QgutFat:          s[StateQgutFat],
		Glycogen:         s[StateGlycogen],
		RaI:              insOut.RaI,
		ADawn:            m.Liver.ADawn,
		AFotf:            m.Liver.AFotf,
		AFotfIR:          m.Disposal.AFotfIR,
		DawnMult:         liverOut.DawnMult,
		FOTFMult:         liverOut.FOTFMult,
		FOTFISFactor:     dispOut.FOTFISFactor,
		HasWakeTime:      m.HasWakeTime,
		MinutesSinceWake: m.MinutesSinceWake,
		ActiveCaffeineMg:   activeCaffMg,
		CaffeineNorm:       caffNorm,
		CaffeineISFactor:   dispOut.CaffeineISFactor,
		CaffeineEGPMult:    liverOut.CaffeineEGPMult,
		ActiveAlcoholGrams: activeAlcG,
		AlcoholEGPFactor:   liverOut.AlcoholEGPFactor,
	}
}

// --- Dawn, FOTF & Caffeine forcing helpers ---

// SetDawnAndFOTF configures bounded Dawn Phenomenon and FOTF amplitudes.
func (m *StubbingtonModel) SetDawnAndFOTF(aDawn, aFotf float64) {
	m.Params.ADawn = ClampADawn(aDawn)
	m.Params.AFotf = ClampAFotf(aFotf)
	m.Liver.ADawn = m.Params.ADawn
	m.Liver.AFotf = m.Params.AFotf
}

// SetFOTFPeripheralIR configures bounded FOTF peripheral insulin resistance [0.0, 0.50].
func (m *StubbingtonModel) SetFOTFPeripheralIR(aFotfIR float64) {
	m.Params.AFotfIR = ClampAFotfIR(aFotfIR)
	m.Disposal.AFotfIR = m.Params.AFotfIR
}

// SetSympGain configures the daytime sympathetic stimulant EGP gain on this model.
func (m *StubbingtonModel) SetSympGain(gain float64) {
	if math.IsNaN(gain) || math.IsInf(gain, 0) || gain < 0 {
		gain = 0
	}
	m.SympGain = gain
	m.Endocrine.SympGain = gain
	m.Endocrine.EnableSympathetic = gain > 0 || m.Endocrine.SympWithdrawGain > 0
}

// SetMinutesSinceWake sets elapsed minutes since the daily wake event for FOTF.
func (m *StubbingtonModel) SetMinutesSinceWake(minutes float64) {
	if math.IsNaN(minutes) || math.IsInf(minutes, 0) {
		m.ClearWakeTime()
		return
	}
	m.HasWakeTime = true
	m.MinutesSinceWake = minutes
}

// ClearWakeTime disables the wake-triggered FOTF pulse when no wake event is available.
func (m *StubbingtonModel) ClearWakeTime() {
	m.HasWakeTime = false
	m.MinutesSinceWake = -1
}

func (m *StubbingtonModel) pruneExpiredCaffeineDoses() {
	if len(m.CaffeineDoses) == 0 {
		return
	}
	kept := m.CaffeineDoses[:0]
	for _, d := range m.CaffeineDoses {
		if d.DoseMg > 0 && d.ElapsedMin <= CaffeineWindowMin {
			kept = append(kept, d)
		}
	}
	m.CaffeineDoses = kept
}

// AddCaffeineDose appends a newly ingested caffeine dose (mg) at t=0.
func (m *StubbingtonModel) AddCaffeineDose(doseMg float64) {
	m.AddCaffeineDoseAtOffset(0.0, doseMg)
}

// AddCaffeineDoseAtOffset appends a caffeine dose (mg) ingested elapsedMin minutes ago.
func (m *StubbingtonModel) AddCaffeineDoseAtOffset(elapsedMin, doseMg float64) {
	if math.IsNaN(doseMg) || math.IsInf(doseMg, 0) || doseMg <= 0 ||
		math.IsNaN(elapsedMin) || math.IsInf(elapsedMin, 0) || elapsedMin < 0 || elapsedMin > CaffeineWindowMin {
		return
	}
	m.pruneExpiredCaffeineDoses()
	m.CaffeineDoses = append(m.CaffeineDoses, CaffeineDose{
		ElapsedMin: elapsedMin,
		DoseMg:     doseMg,
	})
}

// SetCaffeineDoses replaces the active caffeine dose history with a deep copy.
func (m *StubbingtonModel) SetCaffeineDoses(doses []CaffeineDose) {
	m.CaffeineDoses = nil
	for _, d := range doses {
		m.AddCaffeineDoseAtOffset(d.ElapsedMin, d.DoseMg)
	}
}

// ActiveCaffeineLoadMg returns the current total analytical plasma-equivalent caffeine (mg).
func (m *StubbingtonModel) ActiveCaffeineLoadMg() float64 {
	return ActiveCaffeineLoadMg(m.CaffeineDoses)
}

func (m *StubbingtonModel) pruneExpiredAlcoholDoses() {
	if len(m.AlcoholDoses) == 0 {
		return
	}
	kept := m.AlcoholDoses[:0]
	for _, d := range m.AlcoholDoses {
		if d.DoseGrams > 0 && d.ElapsedMin <= AlcoholWindowMin {
			kept = append(kept, d)
		}
	}
	m.AlcoholDoses = kept
}

// AddAlcoholDose appends a newly ingested ethanol dose (grams) at t=0.
func (m *StubbingtonModel) AddAlcoholDose(doseGrams float64) {
	m.AddAlcoholDoseAtOffset(0.0, doseGrams)
}

// AddAlcoholDoseAtOffset appends an ethanol dose (grams) ingested elapsedMin minutes ago.
func (m *StubbingtonModel) AddAlcoholDoseAtOffset(elapsedMin, doseGrams float64) {
	if math.IsNaN(doseGrams) || math.IsInf(doseGrams, 0) || doseGrams <= 0 ||
		math.IsNaN(elapsedMin) || math.IsInf(elapsedMin, 0) || elapsedMin < 0 || elapsedMin > AlcoholWindowMin {
		return
	}
	m.pruneExpiredAlcoholDoses()
	m.AlcoholDoses = append(m.AlcoholDoses, AlcoholDose{
		ElapsedMin: elapsedMin,
		DoseGrams:  doseGrams,
	})
}

// SetAlcoholDoses replaces the active ethanol dose history with a deep copy.
func (m *StubbingtonModel) SetAlcoholDoses(doses []AlcoholDose) {
	m.AlcoholDoses = nil
	for _, d := range doses {
		m.AddAlcoholDoseAtOffset(d.ElapsedMin, d.DoseGrams)
	}
}

// ActiveAlcoholLoadGrams returns the current active hepatic ethanol load (grams).
func (m *StubbingtonModel) ActiveAlcoholLoadGrams() float64 {
	return ActiveAlcoholLoadGrams(m.AlcoholDoses, m.Params.BW)
}

// EGPOffsetDecayTauMin is the exponential decay time constant (minutes) for
// EnKF-estimated hepatic EGP offsets during forward forecasts.
const EGPOffsetDecayTauMin = 180.0

// DecayEGPOffset exponentially decays the EnKF-estimated hepatic EGP offset
// toward 0 over dtMinutes with time constant EGPOffsetDecayTauMin (180 min).
// Forward rollout loops that restart solver t=0 each bucket must call this
// explicitly so EGPOffset does not stay frozen across multi-hour forecasts.
func (m *StubbingtonModel) DecayEGPOffset(dtMinutes float64) {
	if m == nil || m.EGPOffset == 0 || dtMinutes <= 0 || math.IsNaN(dtMinutes) || math.IsInf(dtMinutes, 0) {
		return
	}
	m.EGPOffset *= math.Exp(-dtMinutes / EGPOffsetDecayTauMin)
}

// Step integrates the model forward by dt minutes using RK4 and drains the
// liquid transport dead-time FIFO along with forcing clocks.
func (m *StubbingtonModel) Step(t, dt float64) {
	next := solver.Integrate(t, m.State, dt, m.Equations)
	copy(m.State, next)
	m.AdvanceForcingClocks(dt)
}

// StepFast integrates the model forward by dt minutes using zero-allocation RK4
// and drains the liquid transport dead-time FIFO along with forcing clocks.
func (m *StubbingtonModel) StepFast(t, dt float64, scratch *solver.ScratchBuffer) {
	next := solver.IntegrateFast(t, m.State, dt, m.EquationsInto, scratch)
	copy(m.State, next)
	m.AdvanceForcingClocks(dt)
}

// SetTrailing72hBG seeds the causal 72-hour EWMA glucose (mg/dL) used by
// SlowGlucotoxFactor. Passing <= 0 or non-finite disables slow glucotoxicity.
func (m *StubbingtonModel) SetTrailing72hBG(bg float64) {
	if m == nil {
		return
	}
	if math.IsNaN(bg) || math.IsInf(bg, 0) || bg <= 0 {
		m.Trailing72hBG = 0
		return
	}
	m.Trailing72hBG = bg
}

// AdvanceForcingClocks advances the liquid transport dead-time FIFO buffer,
// wake-relative FOTF, caffeine, and alcohol elapsed clocks without modifying
// WallClockHour.
func (m *StubbingtonModel) AdvanceForcingClocks(dtMinutes float64) {
	if math.IsNaN(dtMinutes) || math.IsInf(dtMinutes, 0) || dtMinutes <= 0 {
		return
	}
	m.Gut.AdvanceDeadTime(m.State, dtMinutes)
	if m.HasWakeTime {
		m.MinutesSinceWake += dtMinutes
	}
	if m.SiteAgeHours > 0 {
		m.SiteAgeHours += dtMinutes / 60.0
	}
	if m.Trailing72hBG > 0 && len(m.State) > StateGp && m.Params.VG > 0 {
		gNow := m.State[StateGp] / m.Params.VG
		if gNow > 0 && !math.IsNaN(gNow) && !math.IsInf(gNow, 0) {
			alpha := 1.0 - math.Exp(-dtMinutes/SlowGlucotoxTauMin)
			m.Trailing72hBG += alpha * (gNow - m.Trailing72hBG)
		}
	}
	m.CGMHistoryAccumMn += dtMinutes
	if m.CGMHistoryAccumMn >= 5.0-1e-9 && len(m.State) > StateGcgm {
		m.RecordCGMHistorySample(m.State[StateGcgm])
	}
	if len(m.CaffeineDoses) > 0 {
		for i := range m.CaffeineDoses {
			m.CaffeineDoses[i].ElapsedMin += dtMinutes
		}
		m.pruneExpiredCaffeineDoses()
	}
	if len(m.AlcoholDoses) > 0 {
		for i := range m.AlcoholDoses {
			m.AlcoholDoses[i].ElapsedMin += dtMinutes
		}
		m.pruneExpiredAlcoholDoses()
	}
}

// --- solver.MetabolicModel interface adapters ---

func (m *StubbingtonModel) GetEGPOffset() float64       { return m.EGPOffset }
func (m *StubbingtonModel) SetEGPOffset(offset float64) { m.EGPOffset = offset }
func (m *StubbingtonModel) GetWallClockHour() float64   { return m.WallClockHour }
func (m *StubbingtonModel) AdvanceWallClock(dtMinutes float64) {
	m.WallClockHour = math.Mod(m.WallClockHour+dtMinutes/60.0, 24.0)
	m.AdvanceForcingClocks(dtMinutes)
}
func (m *StubbingtonModel) GetActivityLevelValue() float64 { return m.ActivityLevel }

// GetActiveFood returns total active gut mass (mg) for sensor guard threshold adjustment.
func (m *StubbingtonModel) GetActiveFood() float64 {
	s := m.State
	return s[StateQsto1Carb] + s[StateQsto2Carb] + s[StateQstoLiqCarb] + s[StateQstoLiq2Carb] + s[StateQgutCarb] +
		s[StateQstoFat] + s[StateQgutFat] +
		s[StateQstoProt]
}

// GetInsulinAction returns the insulin action signal (XReceptor + X) for sensor guard.
func (m *StubbingtonModel) GetInsulinAction() float64 {
	return m.State[StateXReceptor] + m.State[StateX]
}

// Ensure math import is used
var _ = math.Max
