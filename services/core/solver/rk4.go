package solver

// BodyState represents the physiological state at a given point in time
// for the 10-compartment Hovorka model.
type BodyState struct {
	Q1 float64 // Mass of glucose in accessible compartment (mmol)
	Q2 float64 // Mass of glucose in non-accessible compartment (mmol)
	S1 float64 // Amount of insulin in first subcutaneous compartment (mU)
	S2 float64 // Amount of insulin in second subcutaneous compartment (mU)
	I  float64 // Plasma insulin concentration (mU/L)
	X1 float64 // Insulin action on glucose transport (1/min)
	X2 float64 // Insulin action on glucose disposal (1/min)
	X3 float64 // Insulin action on endogenous glucose production (dimensionless)
	D1 float64 // Amount of glucose in first gut compartment (mmol)
	D2 float64 // Amount of glucose in second gut compartment (mmol)
}

// Parameters holds the constants and patient parameters required
// for calculating the rate of change of the body state.
type Parameters struct {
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
	
	// External Inputs (as functions of time)
	MealInput    func(t float64) float64 // Carbohydrate input rate (mmol/min)
	InsulinInput func(t float64) float64 // Insulin infusion rate (mU/min)
}

// SystemEq represents a system of ordinary differential equations (ODEs).
type SystemEq func(t float64, state BodyState, params Parameters) BodyState

// Integrate steps the physiological state forward in time by 'dt' using the
// 4th-Order Runge-Kutta (RK4) numerical integration method.
func Integrate(t float64, currentState BodyState, params Parameters, dt float64, eq SystemEq) BodyState {
	k1 := eq(t, currentState, params)
	stateK2 := addStates(currentState, multiplyState(k1, dt/2.0))
	k2 := eq(t+dt/2.0, stateK2, params)
	stateK3 := addStates(currentState, multiplyState(k2, dt/2.0))
	k3 := eq(t+dt/2.0, stateK3, params)
	stateK4 := addStates(currentState, multiplyState(k3, dt))
	k4 := eq(t+dt, stateK4, params)

	newState := BodyState{
		Q1: currentState.Q1 + (dt/6.0)*(k1.Q1+2*k2.Q1+2*k3.Q1+k4.Q1),
		Q2: currentState.Q2 + (dt/6.0)*(k1.Q2+2*k2.Q2+2*k3.Q2+k4.Q2),
		S1: currentState.S1 + (dt/6.0)*(k1.S1+2*k2.S1+2*k3.S1+k4.S1),
		S2: currentState.S2 + (dt/6.0)*(k1.S2+2*k2.S2+2*k3.S2+k4.S2),
		I:  currentState.I + (dt/6.0)*(k1.I+2*k2.I+2*k3.I+k4.I),
		X1: currentState.X1 + (dt/6.0)*(k1.X1+2*k2.X1+2*k3.X1+k4.X1),
		X2: currentState.X2 + (dt/6.0)*(k1.X2+2*k2.X2+2*k3.X2+k4.X2),
		X3: currentState.X3 + (dt/6.0)*(k1.X3+2*k2.X3+2*k3.X3+k4.X3),
		D1: currentState.D1 + (dt/6.0)*(k1.D1+2*k2.D1+2*k3.D1+k4.D1),
		D2: currentState.D2 + (dt/6.0)*(k1.D2+2*k2.D2+2*k3.D2+k4.D2),
	}
	return newState
}

// addStates is a helper function to add two BodyStates together.
func addStates(a, b BodyState) BodyState {
	return BodyState{
		Q1: a.Q1 + b.Q1, Q2: a.Q2 + b.Q2,
		S1: a.S1 + b.S1, S2: a.S2 + b.S2,
		I: a.I + b.I,
		X1: a.X1 + b.X1, X2: a.X2 + b.X2, X3: a.X3 + b.X3,
		D1: a.D1 + b.D1, D2: a.D2 + b.D2,
	}
}

// multiplyState is a helper function to multiply a BodyState by a scalar.
func multiplyState(state BodyState, scalar float64) BodyState {
	return BodyState{
		Q1: state.Q1 * scalar, Q2: state.Q2 * scalar,
		S1: state.S1 * scalar, S2: state.S2 * scalar,
		I: state.I * scalar,
		X1: state.X1 * scalar, X2: state.X2 * scalar, X3: state.X3 * scalar,
		D1: state.D1 * scalar, D2: state.D2 * scalar,
	}
}
