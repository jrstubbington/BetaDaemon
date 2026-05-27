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
	BasalRateUHr         float64
	WallClockHour        float64
	ActivityLevel        float64
	CurrentTimeSinceMeal float64
	PrevBG               float64
	EnableGlucagonResponse bool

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
	p.VmMuscle = 1.00    // mg/kg/min basal — low so model NEEDS insulin for disposal
	p.VmxMuscle = 0.075  // Insulin-dependent scaling. With Kx=500 and peak X=300:
	                      // saturatedX = 500*300/800 = 188. At ISM=0.5 (clinical target):
	                      // disposal_boost = 0.075 × 0.5 × 188 = 7.0 mg/kg/min.
	                      // Matches legacy UvaPadova Vmx=0.047 × X=300 = 14.1 at ISM=1.0
	                      // (our 7.0 is correctly half, reflecting half-normal sensitivity).
	                      // Old value 0.10 made ISM=0.25 equivalent to legacy ISM=1.0,
	                      // causing GER-ISM degeneracy (optimizer halved both food & insulin).
	p.KmMuscle = 225.59  // Michaelis-Menten half-sat (same as old Km0)
	// Adipose: ~10-15% of insulin-mediated disposal
	p.VmAdipose = 0.15   // mg/kg/min basal — proportional reduction
	p.VmxAdipose = 0.0135 // Adipose insulin scaling — proportional with VmxMuscle (18%)
	p.KmAdipose = 250.0  // Slightly higher Km (less dense GLUT4)
	// Brain: fixed
	p.Fcns = 1.0
	// 2-step signaling cascade
	p.KReceptor = 0.06  // τ ≈ 16.7 min — receptor/Akt forward activation (Saltiel 2001).
	                    // IAS scales this proportionally with KGlut4.
	p.KGlut4 = 0.015    // τ = 67 min — rate-limited by GLUT4 endocytosis/recycling, NOT
	                     // exocytosis. Bogan 2012: GLUT4 surface dwell time 30-60 min.
	                     // Old value (0.04, τ=25 min) was exocytosis-limited → disposal
	                     // pulse too narrow (40 min FWHM). At 0.015: FWHM ≈ 134 min,
	                     // matching DeFronzo clamp steady-state (~60-90 min to full effect).
	                     // Cascade ratio KReceptor:KGlut4 = 4:1 → clean bell-shaped pulse
	                     // peaking at ~31 min (IAS=1.0), aligned with gastric Ra peak.
	p.P2U_slow = 0.015  // Slow pathway (glycogen synthase), τ ≈ 67 min
	p.FracSlow = 0.30
	p.Kx = 500.0        // GLUT4 saturation half-sat. At X=300: saturatedX=188 (37% cut).
	                     // Legacy UvaPadova used Kx=100 but formula was Vmx*Kx*X/(X+Kx);
	                     // Stubbington uses Kx*X/(X+Kx) then multiplies by VmxMuscle,
	                     // so Kx=500 here gives comparable effective disposal ceiling.
	p.SG = 0.005        // Glucose effectiveness — halved so insulin dominates disposal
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
		KGlycInsulin:       p.KGlycInsulin, // Decoupled from ISM — hepatic insulin sensitivity is independent of peripheral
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
		KReceptor: p.KReceptor * p.IAS, // IAS scales BOTH cascade steps proportionally
		KGlut4:    p.KGlut4 * p.IAS,   // This makes IAS control overall cascade SPEED (timing)
		                                // while maintaining the step-1:step-2 ratio. ISM controls
		                                // amplitude. Orthogonal effects break the degeneracy.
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

	// Steady-state plasma insulin from SubQ pump delivery
	basalPmolMin := m.BasalRateUHr * 6000.0 / 60.0
	Ip0 := basalPmolMin / (p.M2 + p.M4)
	Il0 := Ip0 * p.M2 / p.M1

	// DisposalIpb: the steady-state plasma insulin concentration from the
	// current basal pump rate. This is the CASCADE's zero-point: at basal
	// delivery, (I - DisposalIpb) ≈ 0, so the cascade is silent.
	// Only BOLUSES and AUTOBASAL changes above/below this level drive disposal.
	// NOTE: Liver and endocrine subsystems keep using p.Ipb=4.5 (Dalla Man).
	m.DisposalIpb = Ip0 / p.VI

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
		insOut, Gp, Gt, p.Gpb, p.VG, m.DisposalIpb, gutOut.Ra, endoOut.EpiEffect)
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
	m.State[StateGt] = p.K1 * newGp / p.K2
	m.State[StateGcgm] = bgMgDl
	m.PrevBG = bgMgDl
}

// InjectBGWithRate aligns simulation to CGM reading while preserving rate information.
// Used at the context→eval boundary so the prediction inherits the BG slope.
func (m *StubbingtonModel) InjectBGWithRate(bgMgDl, rateMgDlMin float64) {
	m.InjectBG(bgMgDl)
	// Encode the rate into the tissue glucose pool offset so the derivative
	// carries over the slope. Rate = dGp/dt ≈ rate * VG
	if math.Abs(rateMgDlMin) > 0.01 {
		// The slope is encoded in Gt: a higher Gt relative to K1*Gp/K2
		// means glucose is moving from plasma to tissue (falling BG).
		// Lower Gt means tissue→plasma flow (rising BG).
		p := &m.Params
		Gp := m.State[StateGp]
		equilibriumGt := p.K1 * Gp / p.K2
		// rateMgDlMin > 0 means rising BG → less Gt (tissue → plasma)
		// rateMgDlMin < 0 means falling BG → more Gt (plasma → tissue)
		rateOffset := -rateMgDlMin * p.VG / p.K2 * 0.5 // Damped to prevent overshoot
		m.State[StateGt] = equilibriumGt + rateOffset
	}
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
	// For Stubbington, sympathetic drive is a proper ODE state (StateSympPlasma).
	// Add the dose to the gut absorption pool. XR gets split into IR+delayed.
	if isXR {
		// XR: 50% immediate, 50% delayed (modeled as two boluses)
		m.State[StateSympPlasma] += doseMg * 0.5
		// The delayed component is simplified — charge the state directly
		// with a reduced amount (the ODE decay handles the PK tail)
		m.State[StateSympPlasma] += doseMg * 0.3 // Reduced delayed fraction
	} else {
		m.State[StateSympPlasma] += doseMg
	}
}

// AdaptEGPFromBGs performs Kalman-like EGP adaptation during burn-in.
// Adjusts EGPOffset to match predicted BG to recent observed BGs.
func (m *StubbingtonModel) AdaptEGPFromBGs(recentBGs []float64, timeSinceMeal float64) {
	if len(recentBGs) < 2 {
		return
	}

	predictedBG := m.GetBG()
	actualBG := recentBGs[len(recentBGs)-1]
	error := actualBG - predictedBG

	// Only adapt during fasting (>60 min since meal) to avoid fighting meal dynamics
	if timeSinceMeal > 60.0 {
		// Conservative adaptation: 5% of error per observation
		adaptRate := 0.05
		// Convert BG error to EGP adjustment:
		// ΔBG ≈ ΔEGP × VG × dt, so ΔEGP ≈ ΔBG / (VG × dt)
		// With VG≈1.88 and dt≈5 min: ΔEGP ≈ error / 9.4
		m.EGPOffset += adaptRate * error / (m.Params.VG * 5.0)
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
	// Scales Kmax (pyloric valve opening speed). Same as UvaPadova.
	p.GER = params[1]
	p.Kmax *= params[1]

	// p[3] = IAS (Insulin Action Speed)
	// In Stubbington: scales BOTH KReceptor and KGlut4 proportionally.
	// This controls overall cascade TIMING without affecting amplitude (ISM's job).
	if len(params) >= 4 {
		p.IAS = params[3]
	}

	// p[4] = Carb Bioavailability
	if len(params) >= 5 {
		p.Bio = params[4]
		p.F *= params[4]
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

	// Re-wire subsystems with the new parameters (ISM, IAS now scale correctly)
	m.wireSubsystems()
	m.InitializeFastingState()

	// p[2] = EGP multiplier (applied after InitializeFastingState)
	p.EGP = params[2]
	// In Stubbington, EGP scales VmaxGlycogenolysis (the dominant fasting EGP source)
	m.Liver.VmaxGlycogenolysis *= params[2]

	// p[5] = Fasting EGP Decay — NOT USED in Stubbington (glycogen depletion is emergent)
	// Ignored for compatibility.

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
	E, SRGlucagon, EpiEffect            float64
	X, Xs, XReceptor, I, Rup            float64
	Qsto, Qgut, TotalDepot              float64
	GPortal, QgutFat                     float64
	Glycogen                             float64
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
	}

	insOut, _ := m.Insulin.ComputeDerivatives(s, ctx, ctx.BasalInsulinRate)
	_, _ = m.Endocrine.ComputeDerivatives(s, G, m.PrevBG, insOut.I, p.Ipb, s[StateQgutCarb])
	gutOut, _ := m.Gut.ComputeDerivatives(s, ctx, insOut.Id)
	dispOut, _ := m.Disposal.ComputeDerivatives(s, ctx,
		insOut, Gp, Gt, p.Gpb, p.VG, m.DisposalIpb, gutOut.Ra, s[StateEpiEffect])
	liverOut, _ := m.Liver.ComputeDerivatives(s, ctx,
		insOut, EndocrineOutput{SRGlucagon: s[StateSRGlucagon], EpiEffect: s[StateEpiEffect]},
		gutOut, Gp, Gt, dispOut.EffectiveX, s[StateXs])

	return DiagnosticSnapshot{
		BG:          G,
		Ra:          gutOut.EffectiveRa,
		EGP:         liverOut.EGP,
		Uid:         dispOut.Uid,
		Uii:         dispOut.Uii,
		NIMGU:       dispOut.UidNIMGU,
		NHGU:        liverOut.NHGUDisposal,
		E:           liverOut.E,
		SRGlucagon:  s[StateSRGlucagon],
		EpiEffect:   s[StateEpiEffect],
		X:           s[StateX],
		Xs:          s[StateXs],
		XReceptor:   s[StateXReceptor],
		I:           insOut.I,
		Rup:         s[StateRup],
		Qsto:        s[StateQsto1Carb] + s[StateQsto2Carb],
		Qgut:        s[StateQgutCarb],
		TotalDepot:  insOut.TotalDepot,
		GPortal:     s[StateGPortal],
		QgutFat:     s[StateQgutFat],
		Glycogen:    s[StateGlycogen],
	}
}

// --- solver.MetabolicModel interface adapters ---

func (m *StubbingtonModel) GetEGPOffset() float64       { return m.EGPOffset }
func (m *StubbingtonModel) SetEGPOffset(offset float64)  { m.EGPOffset = offset }
func (m *StubbingtonModel) GetWallClockHour() float64     { return m.WallClockHour }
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
