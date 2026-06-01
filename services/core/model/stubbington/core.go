package stubbington

import (
	"math"

	"betadaemon/core/solver"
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
	EnableGlucagonResponse bool
	SiteAgeHours           float64
	SensorAgeHours         float64

	// Disposal cascade baseline — computed from initial basal rate.
	// T1D SubQ pump insulin bypasses hepatic first-pass, so peripheral I
	// is ~650× higher than the Dalla Man Ipb=4.5 (calibrated for portal insulin).
	// Hardcoding Ipb=4.5 made the cascade ALWAYS driven (I-Ipb≈2945 pmol/L),
	// providing massive "free" disposal that suppressed ISM to 0.25.
	DisposalIpb float64

	// Optimizer integration
	EGPOffset     float64 // Kalman-like EGP correction from burn-in phase (mg/kg/min)
	AutoBasalGain float64 // Reactive basal scaling (Omnipod 5 virtual pump)
	SympGain      float64 // Sympathetic drive EGP boost from stimulant medications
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
}

// NewStubbingtonModel creates a new model with default T1D literature parameters.
func NewStubbingtonModel(weight, fastingBG, basalRateUHr, timeSinceMeal float64) *StubbingtonModel {
	m := &StubbingtonModel{
		State:                  make([]float64, NumStates),
		BasalRateUHr:           basalRateUHr,
		CurrentTimeSinceMeal:   timeSinceMeal,
		WallClockHour:          -1,
		EnableGlucagonResponse: true,
	}

	p := &m.Params
	p.BW = weight
	p.VG = 1.88
	p.VI = 0.05
	p.Gpb = fastingBG
	p.Ipb = 4.5
	p.K1 = 0.065
	p.K2 = 0.079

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

	// Gut
	p.Kmax = 0.0558
	p.Kmin = 0.008 // Restored from 0.028. Artificially raising this caused a "leaky" lag phase.
	// To stop early glucose spikes, the optimizer floored GEM (0.50x),
	// which forced Kmax down to 0.0279. This made (Kmax - Kmin) approach 0,
	// destroying the sigmoid amplitude and trapping gastric emptying at a
	// constant, glacial pace.
	p.KGri = 0.0558
	p.B = 0.80
	p.C = 0.13
	p.F = 0.90 // Hepatic first-pass extraction: ~10% of ingested glucose is extracted by the liver
	p.BaseKabs = 0.057

	// Fat/protein stream defaults
	p.KemptFat = 0.008
	p.KabsFat = 0.010
	p.KemptProt = 0.015
	p.KabsProt = 0.010
	p.ProteinGNGFraction = 0.50
	p.KProtGNG1 = 0.005
	p.KProtGNG2 = 0.004
	p.CCKHalfSat = 2000.0
	p.CCKMaxBrake = 0.60 // Max 60% reduction in gastric emptying (was 85% which trapped food for hours)
	p.FBaseExtract = 0.10
	p.FInsulinExtract = 0.20
	p.KPortal = 0.30

	// Liver (dual-pathway)
	// Glycogenolysis: Rothman 1991 — fasting EGP ~2.2 mg/kg/min total,
	// glycogenolysis provides ~50-60% initially, declining as stores deplete.
	// Calibrated so VmaxGlycogenolysis + VmaxGNG = 1.48 (matches basal disposal of 1.48)
	// so that p_egp = 1.0 is physiologically stable at fasting.
	p.VmaxGlycogenolysis = 1.0 // mg/kg/min at full stores
	p.KmGlycogen = 400.0       // mg/kg — half-saturation for glycogen dependence
	p.KGlycInsulin = 0.02      // Fast suppression (Hill): Calibrated for T1D SubQ delivery (no portal gradient).
	// Used in a squared function to ignore small basal bumps but crush EGP during meals.
	p.KGlycGlucagon = 2.0  // Up to 3× glycogenolysis at max glucagon
	p.KmGlucagonGlyc = 1.0 // Half-saturation for glucagon activation
	// Gluconeogenesis: Rothman 1991 — GNG provides ~40-50% of fasting EGP,
	// rising to ~90% after 24+ hours as glycogen depletes.
	p.VmaxGNG = 0.43           // mg/kg/min baseline (calibrated for exactly 1.18 mg/kg/min total fasting EGP)
	p.KGNGInsulin = 0.001      // Slow suppression: weaker than fast suppression (transcriptional)
	p.KGNGGlucagon = 0.8       // Weaker activation than glycogenolysis
	p.GlycogenMax = 1500.0     // mg/kg (100g for 67kg person)
	p.GlycogenFasting = 1200.0 // mg/kg (post-meal, well-fed)
	// NHGU: Hepatic glucose uptake peaks at 2.0-4.0 mg/kg/min during 
	// large high-carb meals, driven by portal glucose + insulin.
	p.VmaxNHGU = 4.0      // mg/kg/min max (increased to allow sufficient first-pass extraction)
	p.KmNHGUPortal = 50.0 // mg/kg portal glucose half-saturation
	p.KNHGUInsulin = 1.5  // Insulin activation gain

	p.RenalThreshold = 160.0

	// Disposal (tissue-specific)
	// Muscle: DeFronzo 1985 — ~70% of insulin-mediated disposal
	// GLUT1 (basal): skeletal muscle has LOW GLUT1 density — most GLUT1
	// is in brain/RBC (already in Fcns). GLUT4 is the dominant muscle transporter.
	// Old VmMuscle=1.0 gave <1% ISM contribution at meal peak, making ISM
	// meaningless to the optimizer (stuck at ISM=1.3). VmMuscle=0.40 with
	// VmxMuscle=1.0 gives 12-22% ISM contribution while fixing the BG=302
	// fasting crash (old: 21 mg/dL/hr, new: 0.8 mg/dL/hr, actual: 4.8).
	p.VmMuscle = 0.40   // mg/kg/min basal (GLUT1-driven, insulin-independent)
	p.VmxMuscle = 0.525 // Insulin-dependent scaling (GLUT4 translocation).
	// Increased to 0.525 (1.75x) to provide the massive disposal ceiling required to clear meal spikes.
	// Scaled to 0.30 so that even with ISM=0.58, peak disposal hits ~10-15 mg/kg/min
	// (euglycemic clamp max) instead of falling short.
	p.KmMuscle = 225.59 // Michaelis-Menten half-sat for GLUT4 (~1.4 mM, physiological)
	// Adipose: ~10-15% of insulin-mediated disposal
	p.VmAdipose = 0.08  // mg/kg/min basal
	p.VmxAdipose = 0.07 // Adipose insulin scaling
	p.KmAdipose = 250.0 // Slightly higher Km (less dense GLUT4)
	// Brain: fixed — must be 1.0 to balance fasting EGP with VmMuscle=0.50.
	// Fcns=0.85 caused a +0.38 fasting gap (EGP=1.49 vs disposal=1.11),
	// forcing the optimizer to crank ISM to 2.2 to compensate.
	p.Fcns = 1.0
	// 2-step signaling cascade
	p.KReceptor = 0.20 // τ ≈ 5 min — receptor/Akt forward activation (Saltiel 2001).
	// Physiological kinetics restored.
	p.KGlut4 = 0.05 // τ = 20 min at IAS=1.0.
	// Physiological GLUT4 translocation kinetics restored.
	p.P2U_slow = 0.010 // Slow pathway (glycogen synthase), τ ≈ 100 min
	p.FracSlow = 0.35  // 35% of action goes to the slow pathway, blunting early peak and restoring the long insulin tail.
	p.Kx = 1000.0      // GLUT4 saturation half-sat. Restored to 1000.0 to allow large
	// boluses to actually take effect. Capping at 150 was throwing away active insulin.
	p.SG = 0.010 // Glucose effectiveness — restored to physiological range
	// Exercise
	p.VmExercise = 2.5   // Max exercise disposal (mg/kg/min)
	p.KmExercise = 200.0 // Exercise half-saturation (mg/kg)

	// Insulin absorption
	p.BaseKtr = 0.073
	p.FiaspKtr = 0.25 // Fiasp transit rate (reverted to 0.15 for broader, less powerful peak)
	p.Kn = 0.01
	p.KLymph = 0.012
	p.Kdeg = 0.003

	// Counter-regulatory (T1D Profile)
	// In established T1D, the alpha-cell glucagon response to hypoglycemia is
	// typically blunted or entirely absent (Cryer 2002). We reduce Kg1/Kg2 heavily
	// so you don't "rocket back up" unrealistically. Defense relies on Epinephrine.
	p.Kg1 = 0.01 // Blunted static glucagon sensitivity (was 0.10)
	p.Kg2 = 0.05 // Blunted rate glucagon sensitivity (was 0.44)
	p.Kg3 = 0.10
	p.Kg4 = 0.05 // Keep paradoxical meal response
	p.BGThresholdGlucagon = 80.0
	// Epinephrine kicks in slightly lower, providing the actual IR/EGP defense
	p.KEpi1 = 0.005
	p.KEpi2 = 0.01
	p.KEpiDecay = 0.015
	p.KEpiEGP = 1.5
	p.EpiIR = 0.25

	p.CortisolTauUp = 180.0   // 3 hours to peak stress response
	p.CortisolTauDown = 60.0  // 1 hour to clear when insulin returns
	p.CortisolGain = 1.0      // +100% EGP (doubles basal EGP to ~4.0) to match renal excretion

	// Sensor
	p.TauCGM = 15.0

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

	m.wireSubsystems()
	m.InitializeFastingState()
	return m
}

// wireSubsystems copies parameters from the flat struct into each subsystem.
func (m *StubbingtonModel) wireSubsystems() {
	p := &m.Params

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
	}

	m.Insulin = InsulinSubsystem{
		VI: p.VI, M1: p.M1, M2: p.M2, M4: p.M4, M5: p.M5, M6: p.M6,
		Ki: p.Ki, Ipb: p.Ipb,
		BaseKtr: p.BaseKtr, FiaspKtr: p.FiaspKtr,
		Kn: p.Kn, EnableNiacinamide: true,
		EnableDualPathway: true, KLymph: p.KLymph,
		Kdeg: p.Kdeg, EnableDepotPenalty: true,
		EnableExerciseSCBloodFlow: true,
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
		RenalThreshold: p.RenalThreshold, RenalSlope: 0.017,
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
		EnableFastingReceptorUpReg:      true,
		EnableExerciseContractionUptake: true,
		EnableCircadianInsulinSens:      true,
		EnableGlucoseToxicity:           true,
		EnableMIIR:                      true, // Re-enabled Meal-Induced Insulin Resistance
		TEFGain:                         p.TEFGain, TEFRef: p.TEFRef,
	}

	m.Endocrine = EndocrineSubsystem{
		Kg1: p.Kg1, Kg2: p.Kg2, Kg3: p.Kg3, Kg4: p.Kg4,
		BGThresholdGlucagon: p.BGThresholdGlucagon,
		KEpi1:               p.KEpi1, KEpi2: p.KEpi2, KEpiDecay: p.KEpiDecay,
		KEpiEGP: p.KEpiEGP, EpiIR: p.EpiIR,
		CortisolTauUp:       p.CortisolTauUp,
		CortisolTauDown:     p.CortisolTauDown,
		CortisolGain:        p.CortisolGain,
		EnableSympathetic:   false, // Medication model enabled via modifiers
		SympKa:              0.02,  // Default: 35 min absorption
		SympKe:              0.01,
		SympGain:            1.5,
		SympDoseRef:         30.0,
	}

	m.Sensor = SensorSubsystem{TauCGM: p.TauCGM}
}

// InitializeFastingState sets the state vector to steady-state fasting.
func (m *StubbingtonModel) InitializeFastingState() {
	p := &m.Params
	Gp0 := p.Gpb * p.VG

	basalPmolMin := m.BasalRateUHr * 6000.0 / 60.0

	// Steady-state Niacinamide
	if p.Kn > 0 {
		m.State[StateNia] = basalPmolMin / p.Kn
	}

	// Determine dual-pathway fractions
	fFast := 1.0
	fSlow := 0.0
	if m.Insulin.EnableDualPathway {
		if m.Insulin.EnableNiacinamide {
			fFast = 0.90
			fSlow = 0.10
		} else {
			fFast = 0.80
			fSlow = 0.20
		}
	}
	kLymph := p.KLymph
	if kLymph <= 0 {
		kLymph = 0.012
	}
	kdeg := p.Kdeg

	// Calculate steady-state kFast (finds equilibrium with NiaSc)
	kFast := p.BaseKtr
	
	monomerFraction := 0.0
	if m.Insulin.EnableNiacinamide {
		monomerFraction = 0.30
	}
	monomerRate := basalPmolMin * monomerFraction
	hexamerRate := basalPmolMin * (1.0 - monomerFraction)

	if m.Insulin.EnableNiacinamide && p.FiaspKtr > p.BaseKtr && kFast > 0 {
		NiaSc := m.State[StateNia]
		// Iterate to find equilibrium kFast
		for i := 0; i < 20; i++ {
			// Calculate exact steady state depot for current kFast
			T1 := hexamerRate / (kFast + kdeg)
			T2 := (kFast * T1) / (kFast + kdeg)
			T3 := (kFast * T2) / (kFast + kdeg)
			T4 := monomerRate / kFast
			T5 := T4
			TLymph := (fSlow * kFast * T3) / kLymph

			totalDepot := T1 + T2 + T3 + T4 + T5 + TLymph

			niaRatio := 0.0
			if totalDepot > 0 {
				niaRatio = NiaSc / totalDepot
			}
			if niaRatio > 1.0 {
				niaRatio = 1.0
			}
			kFast = p.BaseKtr + niaRatio*(p.FiaspKtr-p.BaseKtr)
		}
	}

	var RaI_basal float64
	if kFast > 0 {
		T1 := hexamerRate / (kFast + kdeg)
		T2 := (kFast * T1) / (kFast + kdeg)
		T3 := (kFast * T2) / (kFast + kdeg)
		T4 := monomerRate / kFast
		T5 := T4
		TLymph := (fSlow * kFast * T3) / kLymph

		m.State[StateT1] = T1
		m.State[StateT2] = T2
		m.State[StateT3] = T3
		m.State[StateT4] = T4
		m.State[StateT5] = T5
		m.State[StateTLymph] = TLymph

		// Exact delivery into plasma accounting for kdeg loss
		RaI_basal = (kFast*T5 + fFast*kFast*T3 + kLymph*TLymph) / p.BW
	} else {
		RaI_basal = basalPmolMin / p.BW
	}

	// Steady-state plasma insulin concentration (pmol/L)
	// dIl/dt = m2*Ip - (m1+m3)*Il = 0  =>  Il = Ip * m2 / (m1+m3)
	// dIp/dt = -(m2+m4)*Ip + m1*Il + RaI = 0
	// RaI = (m2+m4)*Ip - m1*(Ip * m2 / (m1+m3))
	// RaI = Ip * (m2 + m4 - m1*m2/(m1+m3))
	denom := p.M2 + p.M4 - (p.M1 * p.M2 / (p.M1 + p.M6))
	Ip0 := RaI_basal / denom
	Il0 := Ip0 * p.M2 / (p.M1 + p.M6)
	I_basal := Ip0 / p.VI

	// DisposalIpb: cascade zero-point from basal pump rate
	m.DisposalIpb = I_basal

	m.State[StateGp] = Gp0
	m.State[StateIp] = Ip0
	m.State[StateIl] = Il0
	m.State[StateI1] = I_basal // Delayed insulin tracks actual plasma I, not Dalla Man Ipb
	m.State[StateId] = I_basal
	
	// Pre-charge the X compartment (cascade) so it is in equilibrium with basal insulin
	m.State[StateX] = 0 // Baseline is 0 because cascadeInput = I - IpbAdapt = 0
	m.State[StateXs] = 0
	m.State[StateXReceptor] = 0

	// Compute Gt at true steady state with basal insulin disposal
	effectiveVm := p.VmMuscle + p.VmAdipose
	a := p.K2
	b := p.K2*p.KmMuscle + effectiveVm - p.K1*Gp0
	c := -p.K1 * Gp0 * p.KmMuscle
	disc := b*b - 4*a*c
	if disc >= 0 {
		m.State[StateGt] = (-b + math.Sqrt(disc)) / (2 * a)
	} else {
		m.State[StateGt] = p.K1 * Gp0 / p.K2
	}

	m.State[StateGcgm] = p.Gpb
	m.State[StateRup] = 1.0
	m.State[StateGlycogen] = p.GlycogenFasting
	m.State[StateIpbAdapt] = I_basal // Adaptive zero-point starts at basal I
	m.State[StateGhrelin] = 1.0      // Assume starting in fully fasted/hungry state
	m.State[StatePlasmaFFA] = 450.0  // Steady state for fasting (lipolysis=1.5, clearanceTau=300)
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

func (m *StubbingtonModel) NumODEStates() int { return NumStates }

func (m *StubbingtonModel) AddMeal(totalCarbs, sugars, fat, protein, fiber, gi float64) {
	// Bio multiplier removed: the optimizer must not be allowed to conjure
	// or destroy food mass. Inputs are exactly what was logged.
	tefCharge := m.Gut.AddMeal(m.State, totalCarbs, sugars, fat, protein, fiber, gi)
	m.State[StateTEFGut] += tefCharge
	m.CurrentTimeSinceMeal = 0
	m.EGPOffset = 0.0 // Reset offset when eating — let the carb physics drive everything
}

func (m *StubbingtonModel) AddInsulin(units float64) {
	// Directly convert units to pmol and inject into T1 (start of SC chain)
	// This avoids discrete ODE integration errors caused by finite step sizes
	pmol := units * 6000.0 // 1 U = 6000 pmol

	if m.Insulin.EnableNiacinamide {
		// Fiasp: True biphasic model
		// The "Sprint Pool" (monomers) skips the first two lag compartments
		sprint := pmol * 0.25
		// The "Marathon Pool" (hexamers) goes through the full 5-compartment chain
		marathon := pmol * 0.75
		m.State[StateT1] += marathon
		m.State[StateT3] += sprint
	} else {
		m.State[StateT1] += pmol
	}

	m.State[StateNia] += pmol
}

func (m *StubbingtonModel) SetBasalRate(rateUHr float64) {
	m.BasalRateUHr = rateUHr
}

// Equations computes the full ODE derivative vector by delegating to each
// organ subsystem and assembling the results.
func (m *StubbingtonModel) Equations(t float64, state []float64) []float64 {
	p := &m.Params
	Gp := state[StateGp]
	Gt := state[StateGt]
	G := Gp / p.VG

	ctx := &StepContext{
		T:                t,
		TimeSinceMeal:    m.CurrentTimeSinceMeal,
		WallClockHour:    m.WallClockHour + (t / 60.0),
		ActivityLevel:    m.ActivityLevel,
		BW:               p.BW,
		BasalInsulinRate: m.BasalRateUHr * 6000.0 / 60.0,
		SiteAgeHours:     m.SiteAgeHours,
		SensorAgeHours:   m.SensorAgeHours,
	}

	out := make([]float64, NumStates)

	// 1. Insulin subsystem
	insOut, insDeriv := m.Insulin.ComputeDerivatives(state, ctx, ctx.BasalInsulinRate)
	mergeDerivs(out, insDeriv)

	// 2. Endocrine subsystem
	endoOut, endoDeriv := m.Endocrine.ComputeDerivatives(state,
		G, m.PrevBG, insOut.I, p.Ipb, state[StateQgutCarb], ctx.ActivityLevel)
	mergeDerivs(out, endoDeriv)

	// 3. Gut subsystem
	gutOut, gutDeriv := m.Gut.ComputeDerivatives(state, ctx, insOut.Id, G)
	mergeDerivs(out, gutDeriv)

	// 4. Disposal subsystem
	dispOut, dispDeriv := m.Disposal.ComputeDerivatives(state, ctx,
		insOut, Gp, Gt, p.Gpb, p.VG, m.DisposalIpb, gutOut.Ra, endoOut.EpiEffect, gutOut.FFA)
	mergeDerivs(out, dispDeriv)

	// 5. Liver subsystem — use effective X from disposal output
	effectiveX := dispOut.EffectiveX

	// Decay the EGPOffset over time based on the integration time (t).
	// t represents minutes into the current simulation block.
	// During history replay, t loops 0->5, so decay is negligible.
	// During MPC prediction, t goes 0->horizonMin, so the Kalman offset smoothly fades 
	// back to 0, preventing the model from predicting a permanent freefall.
	decayTimeConstant := 60.0 // 1 hour half-life for transient disturbances
	decayedEGPOffset := m.EGPOffset * math.Exp(-t/decayTimeConstant)

	liverOut, liverDeriv := m.Liver.ComputeDerivatives(state, ctx,
		insOut, endoOut, gutOut, Gp, Gt, effectiveX, state[StateXs], decayedEGPOffset)
	mergeDerivs(out, liverDeriv)

	// 6. Sensor
	plasmaBG := Gp / p.VG
	out[StateGcgm] = m.Sensor.ComputeDerivatives(state, plasmaBG, ctx)

	// 7. MITL: Meal-Induced Transport Limitation
	effectiveK1 := p.K1
	if gutOut.Ra > 0.5 {
		excessRa := gutOut.Ra - 0.5
		transportLimit := 0.50 * excessRa / (excessRa + 0.75)
		effectiveK1 *= (1.0 - transportLimit)
	}

	// 8. Assemble core glucose pool derivatives
	// EffectiveRa from gut already includes portal extraction + protein GNG
	// FPIABoost from liver adds unsuppressed hepatic output
	totalRa := gutOut.EffectiveRa + liverOut.FPIABoost

	out[StateGp] = liverOut.EGP + totalRa - dispOut.Uii -
		effectiveK1*Gp + p.K2*Gt - dispOut.UidNIMGU -
		liverOut.NHGUDisposal - liverOut.RenalExcretion

	out[StateGt] = effectiveK1*Gp - p.K2*Gt - dispOut.Uid

	// Update PrevBG for glucagon rate signal
	m.PrevBG = G

	return out
}

// EquationsInto writes derivatives into a pre-allocated slice (RK4 fast path).
func (m *StubbingtonModel) EquationsInto(t float64, state []float64, dst []float64) {
	result := m.Equations(t, state)
	copy(dst, result)
}

// Clone creates a deep copy for parallel optimizer evaluation.
// Returns solver.Model to satisfy the interface.
func (m *StubbingtonModel) Clone() solver.Model {
	c := *m
	c.State = make([]float64, len(m.State))
	copy(c.State, m.State)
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

	// Compute Gt at steady state WITH current insulin disposal.
	// dGt/dt = K1*Gp - K2*Gt - Uid = 0
	// Uid = (VmMuscle + VmxMuscle*saturatedX) * Gt/(Km + Gt)
	// This is a quadratic in Gt. The naive K1*Gp/K2 formula (Uid=0)
	// OVER-ESTIMATES Gt when insulin is active, creating an artificial
	// glucose bolus in the tissue pool that gets rapidly disposed of.
	XGlut4 := m.State[StateX]
	effectiveVm := p.VmMuscle + p.VmAdipose
	if XGlut4 > 0 {
		saturatedX := p.Kx * XGlut4 / (XGlut4 + p.Kx)
		effectiveVm += (p.VmxMuscle + p.VmxAdipose) * saturatedX
	}
	// Quadratic: K2*Gt^2 + (K2*Km + effectiveVm - K1*Gp)*Gt - K1*Gp*Km = 0
	a := p.K2
	b := p.K2*p.KmMuscle + effectiveVm - p.K1*newGp
	c := -p.K1 * newGp * p.KmMuscle
	disc := b*b - 4*a*c
	if disc >= 0 {
		m.State[StateGt] = (-b + math.Sqrt(disc)) / (2 * a)
	} else {
		// Fallback to naive formula if discriminant is negative (shouldn't happen)
		m.State[StateGt] = p.K1 * newGp / p.K2
	}

	m.State[StateGcgm] = bgMgDl
	m.PrevBG = bgMgDl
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
}

// SetTimeSinceMeal updates the model's internal tracker for fasting kinetics.
func (m *StubbingtonModel) SetTimeSinceMeal(minutes float64) {
	m.CurrentTimeSinceMeal = minutes
}

// SetWallClockHour updates the model's wall-clock hour for circadian modifiers.
func (m *StubbingtonModel) SetWallClockHour(hour float64) {
	m.WallClockHour = hour
}

// SetActivityLevel updates the model's exercise intensity.
func (m *StubbingtonModel) SetActivityLevel(level float64) {
	m.ActivityLevel = level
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
	p := &m.Params

	// p[0] = ISM (Insulin Sensitivity Multiplier)
	// In Stubbington: scales VmxMuscle and VmxAdipose (disposal amplitude only).
	// Does NOT affect receptor kinetics (that's IAS's job).
	p.ISM = params[0]

	// p[1] = GER (Gastric Emptying Rate)
	// Scales Kmax, Kmin, and KGri (grinding and emptying speeds).
	p.GER = params[1]
	p.Kmax *= params[1]
	p.Kmin *= params[1]
	p.KGri *= params[1]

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

	// p[9] = VG Multiplier
	vgRef := 1.88
	if len(params) >= 10 {
		p.VG *= params[9]
		// K1 decoupling: same as UvaPadova — prevent flux inflation
		if p.VG > 0 {
			p.K1 *= vgRef / p.VG
		}
	}

	// p[16] = KtrMultiplier (Insulin Absorption Speed)
	if len(params) >= 17 {
		p.KtrMultiplier = params[16]
		p.BaseKtr *= params[16]
		p.FiaspKtr *= params[16]
	}

	// p[17] = Renal Threshold Multiplier (SGLT2 Upregulation)
	if len(params) >= 18 {
		p.RenalThreshold = 160.0 * params[17]
	}

	// p[2] = EGP multiplier — set BEFORE wireSubsystems so the liver
	// initializes with the correct hepatic output. Previously this was
	// applied after InitializeFastingState, causing the liver to start
	// at EGP=1.0 and then jump to the actual value on the first ODE step.
	p.EGP = params[2]

	// Re-wire subsystems with the new parameters (ISM, IAS, EGP now scale correctly)
	m.wireSubsystems()
	m.InitializeFastingState()

	// p[5] = Fasting EGP Decay — NOT USED in Stubbington (glycogen depletion is emergent)
	// Ignored for compatibility.

	// p[4] = Carb Bioavailability — DISCONNECTED from AddMeal.
	// Bio multiplier was removed from AddMeal to prevent the optimizer from
	// conjuring or destroying food mass. p.Bio is still stored but has no effect.

	// p[6] = Fat Delay Multiplier
	if len(params) >= 7 {
		m.Gut.KabsFat *= params[6]
	}

	// p[7] = Protein Delay Multiplier
	if len(params) >= 8 {
		m.Gut.KabsProt *= params[7]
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

	// p[13] = TauCGM Multiplier
	if len(params) >= 14 {
		m.Sensor.TauCGM *= params[13]
	}

	// p[14] = SympGain
	if len(params) >= 15 {
		m.SympGain = params[14]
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
}

func (m *StubbingtonModel) GetDiagnostics() DiagnosticSnapshot {
	s := m.State
	p := &m.Params
	Gp := s[StateGp]
	Gt := s[StateGt]
	G := Gp / p.VG

	// Recompute subsystem fluxes to populate the diagnostic snapshot.
	// These are transient rates that Equations() computes and discards.
	ctx := &StepContext{
		T:                0,
		TimeSinceMeal:    m.CurrentTimeSinceMeal,
		WallClockHour:    m.WallClockHour,
		ActivityLevel:    m.ActivityLevel,
		BW:               p.BW,
		BasalInsulinRate: m.BasalRateUHr * 6000.0 / 60.0,
		SiteAgeHours:     m.SiteAgeHours,
	}

	insOut, _ := m.Insulin.ComputeDerivatives(s, ctx, ctx.BasalInsulinRate)
	_, _ = m.Endocrine.ComputeDerivatives(s, G, m.PrevBG, insOut.I, p.Ipb, s[StateQgutCarb], ctx.ActivityLevel)
	gutOut, _ := m.Gut.ComputeDerivatives(s, ctx, insOut.Id, G)
	dispOut, _ := m.Disposal.ComputeDerivatives(s, ctx,
		insOut, Gp, Gt, p.Gpb, p.VG, m.DisposalIpb, gutOut.Ra, s[StateEpiEffect], gutOut.FFA)
	liverOut, _ := m.Liver.ComputeDerivatives(s, ctx,
		insOut, EndocrineOutput{SRGlucagon: s[StateSRGlucagon], EpiEffect: s[StateEpiEffect]},
		gutOut, Gp, Gt, dispOut.EffectiveX, s[StateXs], m.EGPOffset)

	return DiagnosticSnapshot{
		BG:         G,
		Ra:         gutOut.EffectiveRa,
		EGP:        liverOut.EGP,
		Uid:        dispOut.Uid,
		Uii:        dispOut.Uii,
		NIMGU:      dispOut.UidNIMGU,
		NHGU:       liverOut.NHGUDisposal,
		E:          liverOut.RenalExcretion,
		SRGlucagon: s[StateSRGlucagon],
		EpiEffect:  s[StateEpiEffect],
		X:          s[StateX],
		Xs:         s[StateXs],
		XReceptor:  s[StateXReceptor],
		I:          insOut.I,
		Rup:        s[StateRup],
		Qsto:       s[StateQsto1Carb] + s[StateQsto2Carb],
		Qgut:       s[StateQgutCarb],
		TotalDepot: insOut.TotalDepot,
		GPortal:    s[StateGPortal],
		QgutFat:    s[StateQgutFat],
		Glycogen:   s[StateGlycogen],
		RaI:        insOut.RaI,
	}
}

// --- solver.MetabolicModel interface adapters ---

func (m *StubbingtonModel) GetEGPOffset() float64       { return m.EGPOffset }
func (m *StubbingtonModel) SetEGPOffset(offset float64) { m.EGPOffset = offset }
func (m *StubbingtonModel) GetWallClockHour() float64   { return m.WallClockHour }
func (m *StubbingtonModel) AdvanceWallClock(dtMinutes float64) {
	m.WallClockHour = math.Mod(m.WallClockHour+dtMinutes/60.0, 24.0)
}
func (m *StubbingtonModel) GetActivityLevelValue() float64 { return m.ActivityLevel }

// GetActiveFood returns total active gut mass (mg) for sensor guard threshold adjustment.
func (m *StubbingtonModel) GetActiveFood() float64 {
	s := m.State
	return s[StateQsto1Carb] + s[StateQsto2Carb] + s[StateQgutCarb] +
		s[StateQstoFat] + s[StateQgutFat] +
		s[StateQstoProt]
}

// GetInsulinAction returns the insulin action signal (XReceptor + X) for sensor guard.
func (m *StubbingtonModel) GetInsulinAction() float64 {
	return m.State[StateXReceptor] + m.State[StateX]
}

// Ensure math import is used
var _ = math.Max
