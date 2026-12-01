package solver

// ScratchBuffer holds pre-allocated memory for zero-allocation RK4 integration.
// Create one per goroutine — no synchronization needed.
// This eliminates ~417 million heap allocations from the MPC grid search.
type ScratchBuffer struct {
	K1      []float64
	K2      []float64
	K3      []float64
	K4      []float64
	StateK2 []float64
	StateK3 []float64
	StateK4 []float64
	Result  []float64
}

// NewScratchBuffer creates a pre-allocated buffer for a state vector of size n.
func NewScratchBuffer(n int) *ScratchBuffer {
	return &ScratchBuffer{
		K1:      make([]float64, n),
		K2:      make([]float64, n),
		K3:      make([]float64, n),
		K4:      make([]float64, n),
		StateK2: make([]float64, n),
		StateK3: make([]float64, n),
		StateK4: make([]float64, n),
		Result:  make([]float64, n),
	}
}

// SystemEqInto computes ODE derivatives and writes them into a pre-allocated output slice.
// This avoids the allocation that occurs when SystemEq returns a new []float64 each call.
type SystemEqInto func(t float64, state []float64, out []float64)

// IntegrateFast steps the state forward by dt using RK4, writing into scratch buffers.
// Returns scratch.Result — the caller must copy if the result is needed beyond the next call.
//
// Performance: eliminates 8 allocations per RK4 step (4 from Equations return + 4 from
// intermediate state vectors). Over a 600-step trajectory, this saves 4,800 allocations.
func IntegrateFast(t float64, currentState []float64, dt float64, eq SystemEqInto, scratch *ScratchBuffer) []float64 {
	n := len(currentState)

	// k1 = f(t, y)
	eq(t, currentState, scratch.K1)

	// stateK2 = y + k1 * dt/2
	for i := 0; i < n; i++ {
		scratch.StateK2[i] = currentState[i] + (scratch.K1[i] * dt / 2.0)
	}
	// k2 = f(t + dt/2, stateK2)
	eq(t+dt/2.0, scratch.StateK2, scratch.K2)

	// stateK3 = y + k2 * dt/2
	for i := 0; i < n; i++ {
		scratch.StateK3[i] = currentState[i] + (scratch.K2[i] * dt / 2.0)
	}
	// k3 = f(t + dt/2, stateK3)
	eq(t+dt/2.0, scratch.StateK3, scratch.K3)

	// stateK4 = y + k3 * dt
	for i := 0; i < n; i++ {
		scratch.StateK4[i] = currentState[i] + (scratch.K3[i] * dt)
	}
	// k4 = f(t + dt, stateK4)
	eq(t+dt, scratch.StateK4, scratch.K4)

	// result = y + (dt/6) * (k1 + 2*k2 + 2*k3 + k4)
	dt6 := dt / 6.0
	for i := 0; i < n; i++ {
		scratch.Result[i] = currentState[i] + dt6*(scratch.K1[i]+2*scratch.K2[i]+2*scratch.K3[i]+scratch.K4[i])
	}

	// Post-step clamp hook (ODE audit, Bucket 2, Item 6): same hook as
	// Integrate — both integration routes must enforce the registered
	// state bounds (e.g. StateSympXRTimer >= 0 in the stubbington model).
	if PostStepClamp != nil {
		PostStepClamp(scratch.Result)
	}

	return scratch.Result
}
