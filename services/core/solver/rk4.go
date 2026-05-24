package solver

// Model represents a physiological model that can be simulated
// using numerical integration.
type Model interface {
	// Equations returns the derivatives (rates of change) for each
	// state variable given the current time and state vector.
	Equations(t float64, state []float64) []float64

	// GetStateVector returns the current physiological state as a float64 array.
	GetStateVector() []float64

	// SetStateVector updates the current physiological state.
	SetStateVector(state []float64)

	// GetBG returns the current blood glucose concentration in mg/dL.
	GetBG() float64
	
	// AddMeal adds a meal with carbs, sugars, fat, protein, and fiber in grams.
	// glycemicIndex: GI value (0 = use legacy sugar/fiber heuristic, >0 = direct GI lookup)
	AddMeal(carbs_g, sugars_g, fat_g, protein_g, fiber_g, glycemicIndex float64)

	// AddInsulin adds an instantaneous insulin bolus (in units)
	AddInsulin(units float64)

	// SetBasalRate sets the continuous basal rate delivery (in units per hour)
	SetBasalRate(rateUHr float64)

	// InjectBG gently aligns the simulation to the actual CGM reading
	// without recalculating the basal steady-state parameters.
	InjectBG(bgMgDl float64)

	// SetTimeSinceMeal updates the model's internal tracker for fasting kinetics
	SetTimeSinceMeal(minutes float64)

	// SetWallClockHour updates the model's wall-clock hour (0.0-24.0) for circadian modifiers
	SetWallClockHour(hour float64)

	// SetActivityLevel updates the model's exercise intensity (0.0-1.0) for metabolic modifiers
	SetActivityLevel(level float64)

	// Clone returns a deep copy of the model to allow safe branching
	// during the MPC grid search.
	Clone() Model
}

// SystemEq represents a system of ordinary differential equations (ODEs)
// acting on a generic state vector.
type SystemEq func(t float64, state []float64) []float64

// Integrate steps the physiological state forward in time by 'dt' using the
// 4th-Order Runge-Kutta (RK4) numerical integration method.
func Integrate(t float64, currentState []float64, dt float64, eq SystemEq) []float64 {
	n := len(currentState)
	
	k1 := eq(t, currentState)
	
	stateK2 := make([]float64, n)
	for i := 0; i < n; i++ {
		stateK2[i] = currentState[i] + (k1[i] * dt / 2.0)
	}
	k2 := eq(t+dt/2.0, stateK2)
	
	stateK3 := make([]float64, n)
	for i := 0; i < n; i++ {
		stateK3[i] = currentState[i] + (k2[i] * dt / 2.0)
	}
	k3 := eq(t+dt/2.0, stateK3)
	
	stateK4 := make([]float64, n)
	for i := 0; i < n; i++ {
		stateK4[i] = currentState[i] + (k3[i] * dt)
	}
	k4 := eq(t+dt, stateK4)

	newState := make([]float64, n)
	for i := 0; i < n; i++ {
		newState[i] = currentState[i] + (dt/6.0)*(k1[i]+2*k2[i]+2*k3[i]+k4[i])
	}
	
	return newState
}
