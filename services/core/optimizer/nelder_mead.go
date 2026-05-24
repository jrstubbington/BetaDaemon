package optimizer

import (
	"math"
	"sort"
)

type ObjectiveFunc func([]float64) float64

type NelderMeadOptions struct {
	MaxIter int
	TolX    float64
	TolF    float64
	Alpha   float64 // Reflection
	Gamma   float64 // Expansion
	Rho     float64 // Contraction
	Sigma   float64 // Shrink
	Step    float64 // Initial step size
}

func DefaultNelderMeadOptions() NelderMeadOptions {
	return NelderMeadOptions{
		MaxIter: 200,
		TolX:    1e-4,
		TolF:    1e-4,
		Alpha:   1.0,
		Gamma:   2.0,
		Rho:     0.5,
		Sigma:   0.5,
		Step:    0.1,
	}
}

type point struct {
	x []float64
	f float64
}

// Optimize runs the Nelder-Mead algorithm.
// Returns (bestParams, bestLoss, iterationsRun).
func Optimize(f ObjectiveFunc, x0 []float64, opts NelderMeadOptions) ([]float64, float64, int) {
	n := len(x0)
	simplex := make([]point, n+1)

	// Initialize simplex
	for i := 0; i <= n; i++ {
		simplex[i].x = make([]float64, n)
		copy(simplex[i].x, x0)
		if i > 0 {
			simplex[i].x[i-1] += opts.Step
		}
		simplex[i].f = f(simplex[i].x)
	}

	actualIters := 0
	for iter := 0; iter < opts.MaxIter; iter++ {
		actualIters = iter + 1
		// Sort simplex by objective value
		sort.Slice(simplex, func(i, j int) bool {
			return simplex[i].f < simplex[j].f
		})

		// Check convergence
		maxDiffX := 0.0
		for i := 1; i <= n; i++ {
			for j := 0; j < n; j++ {
				diff := math.Abs(simplex[i].x[j] - simplex[0].x[j])
				if diff > maxDiffX {
					maxDiffX = diff
				}
			}
		}
		maxDiffF := simplex[n].f - simplex[0].f
		if maxDiffX < opts.TolX && maxDiffF < opts.TolF {
			break
		}

		// Calculate centroid of the best n points
		centroid := make([]float64, n)
		for i := 0; i < n; i++ {
			for j := 0; j < n; j++ {
				centroid[j] += simplex[i].x[j]
			}
		}
		for j := 0; j < n; j++ {
			centroid[j] /= float64(n)
		}

		// Reflection
		xr := make([]float64, n)
		for j := 0; j < n; j++ {
			xr[j] = centroid[j] + opts.Alpha*(centroid[j]-simplex[n].x[j])
		}
		fr := f(xr)

		if fr >= simplex[0].f && fr < simplex[n-1].f {
			simplex[n] = point{x: xr, f: fr}
			continue
		}

		// Expansion
		if fr < simplex[0].f {
			xe := make([]float64, n)
			for j := 0; j < n; j++ {
				xe[j] = centroid[j] + opts.Gamma*(xr[j]-centroid[j])
			}
			fe := f(xe)

			if fe < fr {
				simplex[n] = point{x: xe, f: fe}
			} else {
				simplex[n] = point{x: xr, f: fr}
			}
			continue
		}

		// Contraction
		if fr >= simplex[n-1].f {
			if fr < simplex[n].f {
				// Outside contraction
				xc := make([]float64, n)
				for j := 0; j < n; j++ {
					xc[j] = centroid[j] + opts.Rho*(xr[j]-centroid[j])
				}
				fc := f(xc)
				if fc <= fr {
					simplex[n] = point{x: xc, f: fc}
					continue
				}
			} else {
				// Inside contraction
				xc := make([]float64, n)
				for j := 0; j < n; j++ {
					xc[j] = centroid[j] + opts.Rho*(simplex[n].x[j]-centroid[j])
				}
				fc := f(xc)
				if fc < simplex[n].f {
					simplex[n] = point{x: xc, f: fc}
					continue
				}
			}
		}

		// Shrink
		for i := 1; i <= n; i++ {
			for j := 0; j < n; j++ {
				simplex[i].x[j] = simplex[0].x[j] + opts.Sigma*(simplex[i].x[j]-simplex[0].x[j])
			}
			simplex[i].f = f(simplex[i].x)
		}
	}

	sort.Slice(simplex, func(i, j int) bool {
		return simplex[i].f < simplex[j].f
	})

	return simplex[0].x, simplex[0].f, actualIters
}
