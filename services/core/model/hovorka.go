package model

import (
	"betadaemon/core/solver"
	"math"
)

// HovorkaParameters holds the constants and patient parameters required
// for calculating the rate of change of the body state.
type HovorkaParameters struct {
	// Glucose subsystem parameters
	VG   float64 // Distribution volume of accessible compartment (L/kg)
	K12  float64 // Transfer rate from non-accessible to accessible (1/min)
	F01c float64 // Total non-insulin-dependent glucose flux (mmol/min)
	EGP0 float64 // Endogenous glucose production at zero insulin action (mmol/kg/min)
	
	// Insulin action parameters
	Ka1 float64 // Deactivation rate of X1 (1/min)
	Ka2 float64 // Deactivation rate of X2 (1/min)
	Ka3 float64 // Deactivation rate of X3 (1/min)
	SIT float64 // Insulin sensitivity of distribution (L/mU/min)
	SID float64 // Insulin sensitivity of disposal (L/mU/min)
	SIE float64 // Insulin sensitivity of EGP (L/mU)
	
	// Insulin subsystem parameters
	VI float64 // Insulin distribution volume (L/kg)
	Ke float64 // Insulin elimination from plasma (1/min)
	
	// Absorption parameters
	TMaxI float64 // Time-to-maximum insulin absorption (min)
	TMaxG float64 // Time-to-maximum CHO absorption (min)
	BioG  float64 // Bioavailability of CHO (fraction, e.g., 0.8)

	// Patient specific
	Weight float64 // Body weight (kg)
}

// HovorkaModel implements the 10-compartment Hovorka model.
type HovorkaModel struct {
	Params       HovorkaParameters
	State        []float64
	MealInput    func(t float64) float64
	InsulinInput func(t float64) float64
	BasalRateUHr float64
}

// NewHovorkaModel creates a new instance of the Hovorka model.
func NewHovorkaModel(weight float64, fastingBG_mmolL float64, fastingInsulin_mUL float64) *HovorkaModel {
	params := HovorkaParameters{
		VG:     0.16,
		K12:    0.066,
		F01c:   0.0097 * weight,
		EGP0:   0.0161,
		Ka1:    0.006,
		Ka2:    0.06,
		Ka3:    0.03,
		SIT:    51.2e-4,
		SID:    8.2e-4,
		SIE:    520e-4,
		VI:     0.12,
		Ke:     0.138,
		TMaxI:  55.0,
		TMaxG:  40.0,
		BioG:   0.8,
		Weight: weight,
	}

	model := &HovorkaModel{
		Params:       params,
		State:        make([]float64, 10),
		BasalRateUHr: -1.0,
	}

	model.InitializeFastingState(fastingBG_mmolL, fastingInsulin_mUL)
	return model
}

func (m *HovorkaModel) Clone() solver.Model {
	newState := make([]float64, len(m.State))
	copy(newState, m.State)

	return &HovorkaModel{
		Params:       m.Params,
		State:        newState,
		MealInput:    m.MealInput,
		InsulinInput: m.InsulinInput,
		BasalRateUHr: m.BasalRateUHr,
	}
}

func (m *HovorkaModel) GetStateVector() []float64 {
	return m.State
}

func (m *HovorkaModel) SetStateVector(state []float64) {
	if len(state) == 10 {
		m.State = state
	}
}

func (m *HovorkaModel) GetBG() float64 {
	// BG in mmol/L = Q1 / (VG * Weight)
	// Return in mg/dL = mmol/L * 18.0182
	bg_mmolL := m.State[0] / (m.Params.VG * m.Params.Weight)
	return bg_mmolL * 18.0182
}

func (m *HovorkaModel) AddMeal(carbs_g, sugars_g, fat_g, protein_g, fiber_g, glycemicIndex float64) {
	// Add directly to D1 compartment (mmol)
	// 1g carbs approx 5.55 mmol. Hovorka natively treats all carbs identically in D1.
	m.State[8] += carbs_g * 5.55
}

func (m *HovorkaModel) AddInsulin(units float64) {
	// Add directly to S1 compartment (mU)
	m.State[2] += units * 1000.0
}

func (m *HovorkaModel) SetBasalRate(rateUHr float64) {
	m.BasalRateUHr = rateUHr
}

func (m *HovorkaModel) SetTimeSinceMeal(minutes float64) {
	// Not used in Hovorka model currently, but required by interface
}

func (m *HovorkaModel) SetWallClockHour(hour float64) {
	// Not used in Hovorka model — no circadian modifiers
}

func (m *HovorkaModel) SetActivityLevel(level float64) {
	// Not used in Hovorka model — no exercise modifiers
}

func (m *HovorkaModel) InjectBG(bgMgDl float64) {
	if m.State[0] > 0 {
		m.State[0] = (bgMgDl / 18.0182) * (m.Params.VG * m.Params.Weight)
		m.State[1] = (m.State[5] * m.State[0]) / (m.Params.K12 + m.State[6])
	}
}

func (m *HovorkaModel) Equations(t float64, state []float64) []float64 {
	Q1 := state[0]
	Q2 := state[1]
	S1 := state[2]
	S2 := state[3]
	I := state[4]
	X1 := state[5]
	X2 := state[6]
	X3 := state[7]
	D1 := state[8]
	D2 := state[9]

	tMaxI := m.Params.TMaxI
	if tMaxI <= 0 { tMaxI = 1.0 }
	tMaxG := m.Params.TMaxG
	if tMaxG <= 0 { tMaxG = 1.0 }

	var uG, uI float64
	if m.MealInput != nil {
		uG = m.MealInput(t)
	}
	if m.InsulinInput != nil {
		uI = m.InsulinInput(t)
	}
	
	if m.BasalRateUHr >= 0 {
		uI += (m.BasalRateUHr / 60.0) * 1000.0 // U/hr -> U/min -> mU/min
	} else {
		// Default basal insulin to maintain fasting state
		uI += m.Params.Ke * 10.0 * m.Params.VI * m.Params.Weight
	}

	rateUG := (D2 / tMaxG) * m.Params.BioG
	dD1dt := uG - (D1 / tMaxG)
	dD2dt := (D1 / tMaxG) - (D2 / tMaxG)

	rateUI := S2 / tMaxI
	dS1dt := uI - (S1 / tMaxI)
	dS2dt := (S1 / tMaxI) - (S2 / tMaxI)

	dIdt := (rateUI / (m.Params.VI * m.Params.Weight)) - (m.Params.Ke * I)

	dX1dt := -m.Params.Ka1*X1 + m.Params.Ka1*m.Params.SIT*I
	dX2dt := -m.Params.Ka2*X2 + m.Params.Ka2*m.Params.SID*I
	dX3dt := -m.Params.Ka3*X3 + m.Params.Ka3*m.Params.SIE*I

	bg := Q1 / (m.Params.VG * m.Params.Weight)
	F_R := 0.0
	if bg > 9.0 {
		F_R = 0.003 * (bg - 9.0) * (m.Params.VG * m.Params.Weight)
	}

	EGP := m.Params.EGP0 * m.Params.Weight * math.Max(0.0, 1.0 - X3)

	f01 := m.Params.F01c
	if bg < 4.5 {
		f01 = m.Params.F01c * (bg / 4.5)
	}

	dQ1dt := -(f01 + F_R) - X1*Q1 + m.Params.K12*Q2 + rateUG + EGP
	dQ2dt := X1*Q1 - (m.Params.K12 + X2)*Q2

	return []float64{dQ1dt, dQ2dt, dS1dt, dS2dt, dIdt, dX1dt, dX2dt, dX3dt, dD1dt, dD2dt}
}

func (m *HovorkaModel) InitializeFastingState(fastingBG_mmolL float64, fastingInsulin_mUL float64) {
	Q1 := fastingBG_mmolL * (m.Params.VG * m.Params.Weight)
	I := fastingInsulin_mUL

	X1 := m.Params.SIT * I
	X2 := m.Params.SID * I
	X3 := m.Params.SIE * I

	Q2 := (X1 * Q1) / (m.Params.K12 + X2)

	rateUI := m.Params.Ke * I * m.Params.VI * m.Params.Weight
	S2 := rateUI * m.Params.TMaxI
	S1 := S2

	requiredEGP := m.Params.F01c + X1*Q1 - m.Params.K12*Q2
	m.Params.EGP0 = requiredEGP / (m.Params.Weight * math.Max(0.001, 1.0 - X3))

	m.State = []float64{Q1, Q2, S1, S2, I, X1, X2, X3, 0.0, 0.0}
}
