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

// MetabolicModel extends Model with patient-specific adaptation methods
// shared by physiological glucose models (UvaPadova, Stubbington-Padova).
// This interface allows the optimizer, prediction pipeline, and MPC to
// work with either model without concrete type assertions.
type MetabolicModel interface {
	Model

	// AddStimulantDose injects a stimulant (e.g., Adderall) dose for sympathetic drive modeling.
	AddStimulantDose(doseMg float64, isXR bool)

	// AdaptEGPFromBGs runs Kalman-like liver production correction from recent CGM readings.
	AdaptEGPFromBGs(recentBGs []float64, timeSinceMeal float64)

	// InjectBGWithRate aligns simulation state to CGM with rate-of-change awareness.
	InjectBGWithRate(bgMgDl, rateMgDlMin float64)

	// ApplyTuning maps the 16-element optimizer tuning vector to model parameters.
	ApplyTuning(params []float64)

	// EquationsInto is the zero-allocation variant of Equations for MPC grid search.
	EquationsInto(t float64, state []float64, dst []float64)

	// GetEGPOffset returns the current Kalman-adapted EGP offset.
	GetEGPOffset() float64

	// SetEGPOffset sets the Kalman-adapted EGP offset.
	SetEGPOffset(offset float64)

	// GetWallClockHour returns the current wall-clock hour (0.0-24.0).
	GetWallClockHour() float64

	// AdvanceWallClock advances the wall-clock by the given number of minutes.
	AdvanceWallClock(dtMinutes float64)

	// GetActivityLevelValue returns the current exercise activity level (0.0-1.0).
	GetActivityLevelValue() float64

	// GetActiveFood returns total active gut mass (mg) for sensor guard threshold scaling.
	GetActiveFood() float64

	// GetInsulinAction returns the current insulin action signal strength for threshold scaling.
	GetInsulinAction() float64
}

// SystemEq represents a system of ordinary differential equations (ODEs)
// acting on a generic state vector.
type SystemEq func(t float64, state []float64) []float64

// PostStepClamp is an optional package-level hook applied to the integrated
// state vector after EVERY RK4 step, on both solver paths (Integrate and
// IntegrateFast). Models with piecewise-constant derivative terms (e.g. a
// -1/min countdown) can overshoot their physical floor under RK4 sub-steps;
// registering a clamp here enforces per-state bounds on every integration
// route without changing the state vector layout or the RK4 mathematics.
// Registrants must length-guard their clamps so foreign state vectors pass
// through untouched. Set once at package init; not synchronized.
var PostStepClamp func(state []float64)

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

	// Post-step clamp hook (ODE audit, Bucket 2, Item 6): applied identically
	// on both solver paths so every integration route enforces registered
	// state bounds (e.g. StateSympXRTimer >= 0 in the stubbington model).
	if PostStepClamp != nil {
		PostStepClamp(newState)
	}
	
	return newState
}
