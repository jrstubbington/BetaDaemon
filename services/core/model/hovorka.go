package model

import (
	"betadaemon/core/solver"
	"math"
)

// HovorkaEquations implements the 10-compartment Hovorka model for Type 1 Diabetes.
// It returns the derivatives (rates of change) for each of the 10 state variables.
func HovorkaEquations(t float64, state solver.BodyState, params solver.Parameters) solver.BodyState {
	// Safe division helpers to prevent division by zero
	tMaxI := params.TMaxI
	if tMaxI <= 0 {
		tMaxI = 1.0 // safeguard
	}
	tMaxG := params.TMaxG
	if tMaxG <= 0 {
		tMaxG = 1.0 // safeguard
	}

	// External inputs at time t
	var uG float64
	var uI float64
	if params.MealInput != nil {
		uG = params.MealInput(t)
	}
	if params.InsulinInput != nil {
		uI = params.InsulinInput(t)
	}

	// Add continuous background basal insulin infusion to prevent decay
	uI += params.Ke * 10.0 * params.VI * params.Weight

	// 1. Gut Absorption Subsystem (D1, D2)
	// uG is the rate of CHO appearance (mmol/min)
	// D1 is the first compartment, D2 is the second.
	// Rate of glucose appearance U_G (mmol/min)
	rateUG := (state.D2 / tMaxG) * params.BioG
	
	dD1dt := uG - (state.D1 / tMaxG)
	dD2dt := (state.D1 / tMaxG) - (state.D2 / tMaxG)

	// 2. Insulin Absorption Subsystem (S1, S2)
	// uI is the rate of insulin infusion (mU/min)
	// Rate of insulin appearance U_I (mU/min)
	rateUI := state.S2 / tMaxI

	dS1dt := uI - (state.S1 / tMaxI)
	dS2dt := (state.S1 / tMaxI) - (state.S2 / tMaxI)

	// 3. Plasma Insulin Kinetics (I)
	// I is plasma insulin concentration (mU/L)
	dIdt := (rateUI / (params.VI * params.Weight)) - (params.Ke * state.I)

	// 4. Insulin Action Subsystem (X1, X2, X3)
	// X1: effect on distribution/transport
	// X2: effect on disposal
	// X3: effect on EGP
	dX1dt := -params.Ka1*state.X1 + params.Ka1*params.SIT*state.I
	dX2dt := -params.Ka2*state.X2 + params.Ka2*params.SID*state.I
	dX3dt := -params.Ka3*state.X3 + params.Ka3*params.SIE*state.I

	// 5. Glucose Subsystem (Q1, Q2)
	// Q1: Accessible glucose mass (mmol)
	// Q2: Non-accessible glucose mass (mmol)
	// F01c is non-insulin-dependent glucose flux
	
	// Renal clearance of glucose
	// F_R = max(0, 0.003 * (BG - 9.0) * VG * weight) where BG = Q1 / (VG * weight)
	bg := state.Q1 / (params.VG * params.Weight)
	F_R := 0.0
	if bg > 9.0 {
		F_R = 0.003 * (bg - 9.0) * (params.VG * params.Weight)
	}

	// Insulin-dependent glucose utilization F_01
	F_01 := params.F01c
	
	// EGP: Endogenous glucose production
	EGP := params.EGP0 * params.Weight * math.Max(0.0, 1.0 - state.X3)

	dQ1dt := - (F_01 + F_R) - state.X1*state.Q1 + params.K12*state.Q2 + rateUG + EGP
	dQ2dt := state.X1*state.Q1 - (params.K12 + state.X2)*state.Q2

	return solver.BodyState{
		Q1: dQ1dt, Q2: dQ2dt,
		S1: dS1dt, S2: dS2dt,
		I:  dIdt,
		X1: dX1dt, X2: dX2dt, X3: dX3dt,
		D1: dD1dt, D2: dD2dt,
	}
}

// InitializePatient returns a set of baseline parameters for a given weight
// based on standard Hovorka model population averages.
func InitializePatient(weight float64) solver.Parameters {
	return solver.Parameters{
		VG:     0.16,     // L/kg
		K12:    0.066,    // 1/min
		F01c:   0.0097 * weight, // mmol/min (approximation: 0.0097 mmol/kg/min)
		EGP0:   0.0161,   // mmol/kg/min
		Ka1:    0.006,    // 1/min
		Ka2:    0.06,     // 1/min
		Ka3:    0.03,     // 1/min
		SIT:    51.2e-4,  // L/mU/min
		SID:    8.2e-4,   // L/mU/min
		SIE:    520e-4,   // L/mU
		VI:     0.12,     // L/kg
		Ke:     0.138,    // 1/min
		TMaxI:  55.0,     // min
		TMaxG:  40.0,     // min
		BioG:   0.8,      // 80% bioavailability
		Weight: weight,
	}
}

// GetFastingState calculates an approximate fasting steady state for the given parameters.
// This is a simplified estimation used to initialize the integrator.
func GetFastingState(params *solver.Parameters, fastingBG_mmolL float64, fastingInsulin_mUL float64) solver.BodyState {
	// Baseline mass in accessible compartment Q1
	Q1 := fastingBG_mmolL * (params.VG * params.Weight)
	
	// Assuming steady state I = fastingInsulin_mUL
	I := fastingInsulin_mUL

	// At steady state, X1, X2, X3 reach their equilibrium
	X1 := params.SIT * I
	X2 := params.SID * I
	X3 := params.SIE * I

	// At steady state for Q2: dQ2dt = 0 => X1*Q1 - (K12 + X2)*Q2 = 0
	Q2 := (X1 * Q1) / (params.K12 + X2)

	// S1, S2, D1, D2 are 0 in true fasting state (no active absorption)
	// However, basal insulin infusion rate maintains I
	// dIdt = 0 => rateUI / (VI*Weight) = Ke * I => rateUI = Ke * I * VI * Weight
	// Since rateUI = S2 / TMaxI => S2 = rateUI * TMaxI
	rateUI := params.Ke * I * params.VI * params.Weight
	S2 := rateUI * params.TMaxI
	// dS2dt = 0 => S1/TMaxI = S2/TMaxI => S1 = S2
	S1 := S2

	// Dynamically adjust EGP0 to ensure perfect steady state at fasting BG
	// dQ1dt = 0 => 0 = -F01c - X1*Q1 + K12*Q2 + EGP0 * weight * (1 - X3)
	requiredEGP := params.F01c + X1*Q1 - params.K12*Q2
	params.EGP0 = requiredEGP / (params.Weight * math.Max(0.001, 1.0 - X3))

	return solver.BodyState{
		Q1: Q1,
		Q2: Q2,
		S1: S1,
		S2: S2,
		I:  I,
		X1: X1,
		X2: X2,
		X3: X3,
		D1: 0,
		D2: 0,
	}
}
