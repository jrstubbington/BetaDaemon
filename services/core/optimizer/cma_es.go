package optimizer

import "betadaemon/core/optimizer/cmaes"

// CMAESOptions configures the CMA-ES optimizer.
type CMAESOptions = cmaes.Options

// DefaultCMAESOptions returns sensible defaults for 14D parameter optimization.
func DefaultCMAESOptions() CMAESOptions {
	return cmaes.DefaultOptions()
}

// OptimizeCMAES runs CMA-ES (Covariance Matrix Adaptation Evolution Strategy).
//
// CMA-ES maintains a multivariate normal distribution over the parameter space
// and adapts both the mean (step direction) and the covariance matrix (step shape)
// based on the ranking of sampled solutions. Key advantages over Nelder-Mead:
//   - Population-based: naturally escapes local minima
//   - Learns parameter correlations: if IS and VG are negatively correlated,
//     CMA-ES discovers this and searches along the correlation axis
//   - Invariant to monotone transformations of the objective function
//
// Reference: Hansen, N. (2016). The CMA Evolution Strategy: A Tutorial. arXiv:1604.00772
func OptimizeCMAES(f ObjectiveFunc, x0 []float64, opts CMAESOptions) ([]float64, float64) {
	return cmaes.Optimize(func(params []float64) float64 {
		return f(params)
	}, x0, opts)
}

func eye(n int) [][]float64 {
	return cmaes.Eye(n)
}
