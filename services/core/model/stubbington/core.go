package stubbington

import "math"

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
	BasalRateUHr         float64
	WallClockHour        float64
	ActivityLevel        float64
	CurrentTimeSinceMeal float64
	PrevBG               float64
	EnableGlucagonResponse bool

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
	K1  float64
	K2  float64

	// Insulin kinetics
	M1, M2, M4, M5, M6 float64
	Ki                  float64

	// Gut (Dalla Man)
	Kmax, Kmin, KGri float64
	B, C             float64
	F                float64
	BaseKabs         float64

	// Fat/protein stream
	KemptFat, KabsFat         float64
	KemptProt, KabsProt       float64
	ProteinGNGFraction        float64
	KProtGNG1, KProtGNG2      float64
	CCKHalfSat, CCKMaxBrake   float64
	FBaseExtract, FInsulinExtract float64
	KPortal                   float64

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
	VmMuscle, VmxMuscle, KmMuscle   float64
	VmAdipose, VmxAdipose, KmAdipose float64
	Fcns                            float64
	KReceptor                       float64 // Step 1: receptor→Akt (1/min)
	KGlut4                          float64 // Step 2: Akt→GLUT4 translocation (1/min)
	P2U_slow                        float64
	FracSlow                        float64
	Kx                              float64
	SG                              float64
	VmExercise, KmExercise          float64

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

	// Sensor
	TauCGM float64

	// TEF
	TEFGain float64
	TEFRef  float64

	// Tuning parameters (same as UvaPadova for comparability)
	ISM float64
	GER float64
	EGP float64
	IAS float64
	Bio float64
}

// NewStubbingtonModel creates a new model with default T1D literature parameters.
func NewStubbingtonModel(weight, fastingBG, basalRateUHr, timeSinceMeal float64) *StubbingtonModel {
	m := &StubbingtonModel{
		State:                make([]float64, NumStates),
		BasalRateUHr:         basalRateUHr,
		CurrentTimeSinceMeal: timeSinceMeal,
		WallClockHour:        -1,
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
	p.M4 = 0.194
	p.M5 = 0.0304
	p.M6 = 0.6471
	p.Ki = 0.0079

	// Gut
	p.Kmax = 0.0558
	p.Kmin = 0.014
	p.KGri = 0.0558
	p.B = 0.82
	p.C = 0.13
	p.F = 0.90
	p.BaseKabs = 0.057

	// Fat/protein stream defaults
	p.KemptFat = 0.008
	p.KabsFat = 0.010
	p.KemptProt = 0.015
	p.KabsProt = 0.010
	p.ProteinGNGFraction = 0.50
	p.KProtGNG1 = 0.005
	p.KProtGNG2 = 0.004
	p.CCKHalfSat = 5000.0
	p.CCKMaxBrake = 0.60
	p.FBaseExtract = 0.10
	p.FInsulinExtract = 0.20
	p.KPortal = 0.30

	// Liver (dual-pathway)
	// Glycogenolysis: Rothman 1991 — fasting EGP ~2.2 mg/kg/min total,
	// glycogenolysis provides ~50-60% initially, declining as stores deplete.
	p.VmaxGlycogenolysis = 2.5   // mg/kg/min at full stores (matches old Kp1)
	p.KmGlycogen = 400.0         // mg/kg — half-saturation for glycogen dependence
	p.KGlycInsulin = 0.15        // Fast suppression: 50% at Id≈6.7 pmol/L above basal
	p.KGlycGlucagon = 2.0        // Up to 3× glycogenolysis at max glucagon
	p.KmGlucagonGlyc = 1.0       // Half-saturation for glucagon activation
	// Gluconeogenesis: Rothman 1991 — GNG provides ~40-50% of fasting EGP,
	// rising to ~90% after 24+ hours as glycogen depletes.
	p.VmaxGNG = 1.0              // mg/kg/min baseline (the irreducible floor)
	p.KGNGInsulin = 0.03         // Slow suppression: 50% at Xs≈33
	p.KGNGGlucagon = 0.8         // Weaker activation than glycogenolysis
	p.GlycogenMax = 1500.0       // mg/kg (100g for 67kg person)
	p.GlycogenFasting = 1200.0   // mg/kg (post-meal, well-fed)
	// NHGU: Moore 2012, Petersen 2001 — hepatic glucose uptake peaks at
	// 1.5-2.0 mg/kg/min during mixed meals, driven by portal glucose + insulin.
	p.VmaxNHGU = 2.0             // mg/kg/min max
	p.KmNHGUPortal = 50.0        // mg/kg portal glucose half-saturation
	p.KNHGUInsulin = 1.5         // Insulin activation gain

	// Disposal (tissue-specific)
	// Muscle: DeFronzo 1985 — ~70% of insulin-mediated disposal
	p.VmMuscle = 2.10    // mg/kg/min basal (70% of old Vm0=2.50)
	p.VmxMuscle = 0.040  // Insulin-dependent scaling (bulk of old Vmx)
	p.KmMuscle = 225.59  // Michaelis-Menten half-sat (same as old Km0)
	// Adipose: ~10-15% of insulin-mediated disposal
	p.VmAdipose = 0.35   // mg/kg/min basal (15% of old Vm0)
	p.VmxAdipose = 0.007 // Smaller insulin scaling
	p.KmAdipose = 250.0  // Slightly higher Km (less dense GLUT4)
	// Brain: fixed
	p.Fcns = 1.0
	// 2-step signaling cascade
	p.KReceptor = 0.20  // τ ≈ 5 min (fast receptor/Akt, Saltiel 2001)
	p.KGlut4 = 0.05     // τ ≈ 20 min (GLUT4 translocation, Bogan 2012)
	p.P2U_slow = 0.015  // Slow pathway (glycogen synthase), τ ≈ 67 min
	p.FracSlow = 0.30
	p.Kx = 100.0
	p.SG = 0.01
	// Exercise
	p.VmExercise = 2.5   // Max exercise disposal (mg/kg/min)
	p.KmExercise = 200.0 // Exercise half-saturation (mg/kg)

	// Insulin absorption
	p.BaseKtr = 0.073
	p.FiaspKtr = 0.30
	p.Kn = 0.05
	p.KLymph = 0.012
	p.Kdeg = 0.003

	// Counter-regulatory
	p.Kg1 = 0.10
	p.Kg2 = 0.44
	p.Kg3 = 0.10
	p.Kg4 = 0.05
	p.BGThresholdGlucagon = 80.0
	p.KEpi1 = 0.005
	p.KEpi2 = 0.01
	p.KEpiDecay = 0.015
	p.KEpiEGP = 1.5
	p.EpiIR = 0.25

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
		F: p.F * p.Bio,
		KPortal: p.KPortal,
		FBaseExtract: p.FBaseExtract, FInsulinExtract: p.FInsulinExtract,
		KemptFat: p.KemptFat, KabsFat: p.KabsFat,
		CCKHalfSat: p.CCKHalfSat, CCKMaxBrake: p.CCKMaxBrake,
		KemptProt: p.KemptProt, KabsProt: p.KabsProt,
		ProteinGNGFraction: p.ProteinGNGFraction,
		KProtGNG1: p.KProtGNG1, KProtGNG2: p.KProtGNG2,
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
		KGlycInsulin:       p.KGlycInsulin * p.ISM, // ISM modulates hepatic insulin sensitivity
		KGlycGlucagon:      p.KGlycGlucagon,
		KmGlucagonGlyc:     p.KmGlucagonGlyc,
		VmaxGNG:            p.VmaxGNG,
		KGNGInsulin:        p.KGNGInsulin,
		KGNGGlucagon:       p.KGNGGlucagon,
		GlycogenMax:        p.GlycogenMax,
		GlycogenFasting:    p.GlycogenFasting,
		VmaxNHGU:           p.VmaxNHGU,
		KmNHGUPortal:       p.KmNHGUPortal,
		KNHGUInsulin:       p.KNHGUInsulin,
		EnableFPIA:         true,
		Gpb: p.Gpb, Ipb: p.Ipb, VG: p.VG,
		ISM: p.ISM, KPortal: p.KPortal,
	}

	m.Disposal = DisposalSubsystem{
		VmMuscle: p.VmMuscle, VmxMuscle: p.VmxMuscle * p.ISM, KmMuscle: p.KmMuscle,
		VmAdipose: p.VmAdipose, VmxAdipose: p.VmxAdipose * p.ISM, KmAdipose: p.KmAdipose,
		Fcns: p.Fcns, Kx: p.Kx,
		KReceptor: p.KReceptor * p.IAS, // IAS scales onset shape (step 1)
		KGlut4:    p.KGlut4,            // Intrinsic tissue property (step 2)
		P2U_slow: p.P2U_slow, FracSlow: p.FracSlow,
		SG: p.SG,
		VmExercise: p.VmExercise, KmExercise: p.KmExercise,
		EnableFastingReceptorUpReg:      true,
		EnableExerciseContractionUptake: true,
		EnableExerciseInsulinSens:       true,
		EnableCircadianInsulinSens:      true,
		EnableGlucoseToxicity:           true,
		TEFGain: p.TEFGain, TEFRef: p.TEFRef,
	}

	m.Endocrine = EndocrineSubsystem{
		Kg1: p.Kg1, Kg2: p.Kg2, Kg3: p.Kg3, Kg4: p.Kg4,
		BGThresholdGlucagon: p.BGThresholdGlucagon,
		KEpi1: p.KEpi1, KEpi2: p.KEpi2, KEpiDecay: p.KEpiDecay,
		KEpiEGP: p.KEpiEGP, EpiIR: p.EpiIR,
	}

	m.Sensor = SensorSubsystem{TauCGM: p.TauCGM}
}

// InitializeFastingState sets the state vector to steady-state fasting.
func (m *StubbingtonModel) InitializeFastingState() {
	p := &m.Params
	Gp0 := p.Gpb * p.VG
	Gt0 := p.K1 * Gp0 / p.K2

	// Steady-state plasma insulin
	basalPmolMin := m.BasalRateUHr * 6000.0 / 60.0
	Ip0 := basalPmolMin / (p.M2 + p.M4)
	Il0 := Ip0 * p.M2 / p.M1

	m.State[StateGp] = Gp0
	m.State[StateGt] = Gt0
	m.State[StateIp] = Ip0
	m.State[StateIl] = Il0
	m.State[StateI1] = p.Ipb
	m.State[StateId] = p.Ipb
	m.State[StateGcgm] = p.Gpb
	m.State[StateRup] = 1.0
	m.State[StateGlycogen] = p.GlycogenFasting // Glycogen store initialized to fed level (mg/kg)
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
	out := make([]float64, len(m.State))
	copy(out, m.State)
	return out
}

func (m *StubbingtonModel) SetStateVector(s []float64) {
	copy(m.State, s)
}

func (m *StubbingtonModel) NumODEStates() int { return NumStates }

func (m *StubbingtonModel) AddMeal(totalCarbs, sugars, fat, protein, fiber, gi float64) {
	tefCharge := m.Gut.AddMeal(m.State, totalCarbs, sugars, fat, protein, fiber, gi)
	m.State[StateTEFGut] += tefCharge
	m.CurrentTimeSinceMeal = 0
}

func (m *StubbingtonModel) AddInsulin(units float64) {
	m.State[StateT1] += units * 6000.0
	m.State[StateNia] += units * 6000.0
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
		WallClockHour:    m.WallClockHour,
		ActivityLevel:    m.ActivityLevel,
		BW:               p.BW,
		BasalInsulinRate: m.BasalRateUHr * 6000.0 / 60.0,
	}

	out := make([]float64, NumStates)

	// 1. Insulin subsystem
	insOut, insDeriv := m.Insulin.ComputeDerivatives(state, ctx, ctx.BasalInsulinRate)
	mergeDerivs(out, insDeriv)

	// 2. Endocrine subsystem
	endoOut, endoDeriv := m.Endocrine.ComputeDerivatives(state,
		G, m.PrevBG, insOut.I, p.Ipb, state[StateQgutCarb])
	mergeDerivs(out, endoDeriv)

	// 3. Gut subsystem
	gutOut, gutDeriv := m.Gut.ComputeDerivatives(state, ctx, insOut.Id)
	mergeDerivs(out, gutDeriv)

	// 4. Disposal subsystem
	dispOut, dispDeriv := m.Disposal.ComputeDerivatives(state, ctx,
		insOut, Gp, Gt, p.Gpb, p.VG, p.Ipb, gutOut.Ra, endoOut.EpiEffect)
	mergeDerivs(out, dispDeriv)

	// 5. Liver subsystem — use effective X from disposal output
	effectiveX := dispOut.EffectiveX
	liverOut, liverDeriv := m.Liver.ComputeDerivatives(state, ctx,
		insOut, endoOut, gutOut, Gp, Gt, effectiveX, state[StateXs])
	mergeDerivs(out, liverDeriv)

	// 6. Sensor
	plasmaBG := Gp / p.VG
	out[StateGcgm] = m.Sensor.ComputeDerivatives(state, plasmaBG)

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

	out[StateGp] = liverOut.EGP + totalRa - dispOut.Uii - liverOut.E -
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
func (m *StubbingtonModel) Clone() *StubbingtonModel {
	c := *m
	c.State = make([]float64, len(m.State))
	copy(c.State, m.State)
	return &c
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
	E, SRGlucagon, EpiEffect            float64
	X, Xs, I, Rup                        float64
	Qsto, Qgut, TotalDepot              float64
	GPortal, QgutFat                     float64
}

func (m *StubbingtonModel) GetDiagnostics() DiagnosticSnapshot {
	s := m.State
	return DiagnosticSnapshot{
		BG:          s[StateGp] / m.Params.VG,
		X:           s[StateX],
		Xs:          s[StateXs],
		I:           s[StateIp] / m.Params.VI,
		Rup:         s[StateRup],
		Qsto:        s[StateQsto1Carb] + s[StateQsto2Carb],
		Qgut:        s[StateQgutCarb],
		TotalDepot:  s[StateT1] + s[StateT2] + s[StateT3] + s[StateT4] + s[StateT5] + s[StateTLymph],
		GPortal:     s[StateGPortal],
		SRGlucagon:  s[StateSRGlucagon],
		EpiEffect:   s[StateEpiEffect],
		QgutFat:     s[StateQgutFat],
	}
}

// Ensure math import is used
var _ = math.Max
