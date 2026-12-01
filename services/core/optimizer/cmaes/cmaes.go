package cmaes

import (
	"math"
	"math/rand"
	"sort"
)

// ObjectiveFunc evaluates a single candidate parameter vector.
type ObjectiveFunc func(params []float64) float64

// BatchObjectiveFunc evaluates a full generation of candidate parameter vectors
// (e.g. in parallel across worker goroutines) and returns one cost per candidate.
type BatchObjectiveFunc func(candidates [][]float64) []float64

// cmaIndividual is a single candidate solution in the CMA-ES population.
type cmaIndividual struct {
	x []float64
	z []float64 // N(0,I) sample
	f float64
}

// Options configures the CMA-ES optimizer.
type Options struct {
	MaxGenerations int          // Maximum number of generations
	Sigma0         float64      // Initial step size (standard deviation)
	PopulationSize int          // λ — number of offspring per generation (0 = auto)
	Bounds         [][2]float64 // [lower, upper] per dimension
	Seed           int64        // Optional deterministic RNG seed (0 = global rand)
}

// DefaultOptions returns sensible defaults for 14D parameter optimization.
func DefaultOptions() Options {
	return Options{
		MaxGenerations: 500,
		Sigma0:         0.3,
		PopulationSize: 0, // auto: 4 + floor(3*ln(n))
	}
}

// Optimize runs sequential CMA-ES (Covariance Matrix Adaptation Evolution Strategy).
//
// Reference: Hansen, N. (2016). The CMA Evolution Strategy: A Tutorial. arXiv:1604.00772
func Optimize(f ObjectiveFunc, x0 []float64, opts Options) ([]float64, float64) {
	return OptimizeBatch(func(candidates [][]float64) []float64 {
		out := make([]float64, len(candidates))
		for i, cand := range candidates {
			out[i] = f(cand)
		}
		return out
	}, x0, opts)
}

// OptimizeBatch runs CMA-ES using batchEval to evaluate each generation's population
// (enabling safe parallel candidate evaluation while keeping RNG sampling sequential
// and deterministic when opts.Seed is set).
func OptimizeBatch(batchEval BatchObjectiveFunc, x0 []float64, opts Options) ([]float64, float64) {
	n := len(x0)

	// Population size: λ = 4 + floor(3·ln(n))
	lambda := opts.PopulationSize
	if lambda <= 0 {
		lambda = 4 + int(3.0*math.Log(float64(n)))
	}
	// Ensure even population for symmetric sampling
	if lambda%2 != 0 {
		lambda++
	}

	mu := lambda / 2 // Number of selected parents

	// Recombination weights (log-linear, CMA-ES standard)
	weights := make([]float64, mu)
	sumW := 0.0
	for i := 0; i < mu; i++ {
		weights[i] = math.Log(float64(mu)+0.5) - math.Log(float64(i+1))
		sumW += weights[i]
	}
	for i := range weights {
		weights[i] /= sumW
	}

	// Effective selection mass
	muEff := 0.0
	for _, w := range weights {
		muEff += w * w
	}
	muEff = 1.0 / muEff

	// Adaptation rates (Hansen's recommended values)
	cc := (4.0 + muEff/float64(n)) / (float64(n) + 4.0 + 2.0*muEff/float64(n))
	cs := (muEff + 2.0) / (float64(n) + muEff + 5.0)
	c1 := 2.0 / ((float64(n)+1.3)*(float64(n)+1.3) + muEff)
	cmu := math.Min(1.0-c1, 2.0*(muEff-2.0+1.0/muEff)/((float64(n)+2.0)*(float64(n)+2.0)+muEff))
	damps := 1.0 + 2.0*math.Max(0, math.Sqrt((muEff-1.0)/(float64(n)+1.0))-1.0) + cs

	// Initialize state
	mean := make([]float64, n)
	copy(mean, x0)

	sigma := opts.Sigma0

	// Covariance matrix decomposition: C = B * D² * B^T
	// Start with identity
	B := Eye(n)        // Eigenvectors (rotation)
	D := ones(n)       // Eigenvalues (scaling)
	C := Eye(n)        // Full covariance matrix
	invsqrtC := Eye(n) // C^(-1/2)

	// Evolution paths
	pc := make([]float64, n) // Covariance evolution path
	ps := make([]float64, n) // Step-size evolution path

	// Expected length of a N(0,I) random vector
	chiN := math.Sqrt(float64(n)) * (1.0 - 1.0/(4.0*float64(n)) + 1.0/(21.0*float64(n)*float64(n)))

	// Best solution tracking
	bestX := make([]float64, n)
	copy(bestX, x0)
	bestF := batchEval([][]float64{bestX})[0]

	var localRng *rand.Rand
	if opts.Seed != 0 {
		localRng = rand.New(rand.NewSource(opts.Seed))
	}

	// Generation loop
	eigenUpdateInterval := int(math.Max(1, float64(lambda)/(10.0*float64(n)*float64(c1+cmu))))

	for gen := 0; gen < opts.MaxGenerations; gen++ {
		xs := make([][]float64, lambda)
		zs := make([][]float64, lambda)
		penalties := make([]float64, lambda)

		for i := 0; i < lambda; i++ {
			z := make([]float64, n)
			for j := range z {
				if localRng != nil {
					z[j] = localRng.NormFloat64()
				} else {
					z[j] = rand.NormFloat64()
				}
			}

			// Transform: x = mean + sigma * B * D * z
			x := make([]float64, n)
			y := make([]float64, n)
			for j := 0; j < n; j++ {
				y[j] = D[j] * z[j]
			}
			Bz := make([]float64, n)
			for j := 0; j < n; j++ {
				for k := 0; k < n; k++ {
					Bz[j] += B[j][k] * y[k]
				}
			}
			for j := 0; j < n; j++ {
				x[j] = mean[j] + sigma*Bz[j]
			}

			// Bound handling: repair + penalty
			penalty := 0.0
			if opts.Bounds != nil && len(opts.Bounds) >= n {
				for j := 0; j < n; j++ {
					if x[j] < opts.Bounds[j][0] {
						penalty += (opts.Bounds[j][0] - x[j]) * (opts.Bounds[j][0] - x[j]) * 1e4
						x[j] = opts.Bounds[j][0]
					} else if x[j] > opts.Bounds[j][1] {
						penalty += (x[j] - opts.Bounds[j][1]) * (x[j] - opts.Bounds[j][1]) * 1e4
						x[j] = opts.Bounds[j][1]
					}
				}
			}

			xs[i] = x
			zs[i] = z
			penalties[i] = penalty
		}

		fs := batchEval(xs)
		population := make([]cmaIndividual, lambda)
		for i := 0; i < lambda; i++ {
			population[i] = cmaIndividual{x: xs[i], z: zs[i], f: fs[i] + penalties[i]}
		}

		// Sort by fitness (ascending = better)
		sort.Slice(population, func(i, j int) bool {
			return population[i].f < population[j].f
		})

		// Track best
		if population[0].f < bestF {
			bestF = population[0].f
			copy(bestX, population[0].x)
		}

		// Update mean
		oldMean := make([]float64, n)
		copy(oldMean, mean)
		for j := 0; j < n; j++ {
			mean[j] = 0
			for i := 0; i < mu; i++ {
				mean[j] += weights[i] * population[i].x[j]
			}
		}

		// Update evolution path for step-size control
		// ps = (1-cs)*ps + sqrt(cs*(2-cs)*muEff) * invsqrtC * (mean-oldMean)/sigma
		diff := make([]float64, n)
		for j := 0; j < n; j++ {
			diff[j] = (mean[j] - oldMean[j]) / sigma
		}
		cDiff := matVecMul(invsqrtC, diff)
		for j := 0; j < n; j++ {
			ps[j] = (1.0-cs)*ps[j] + math.Sqrt(cs*(2.0-cs)*muEff)*cDiff[j]
		}

		// Heaviside function for stalling detection
		psNorm := vecNorm(ps)
		hsig := 0.0
		threshold := (1.4+2.0/(float64(n)+1.0)) * chiN * math.Sqrt(1.0-math.Pow(1.0-cs, 2.0*float64(gen+1)))
		if psNorm < threshold {
			hsig = 1.0
		}

		// Update covariance evolution path
		for j := 0; j < n; j++ {
			pc[j] = (1.0-cc)*pc[j] + hsig*math.Sqrt(cc*(2.0-cc)*muEff)*diff[j]
		}

		// Update covariance matrix
		// C = (1-c1-cmu)*C + c1*(pc*pc^T + (1-hsig)*cc*(2-cc)*C) + cmu*sum(wi*(yi*yi^T))
		for i := 0; i < n; i++ {
			for j := 0; j < n; j++ {
				// Rank-one update
				C[i][j] = (1.0-c1-cmu)*C[i][j] + c1*(pc[i]*pc[j]+(1.0-hsig)*cc*(2.0-cc)*C[i][j])

				// Rank-mu update
				for k := 0; k < mu; k++ {
					yi := (population[k].x[i] - oldMean[i]) / sigma
					yj := (population[k].x[j] - oldMean[j]) / sigma
					C[i][j] += cmu * weights[k] * yi * yj
				}
			}
		}

		// Update step size
		sigma *= math.Exp((cs / damps) * (psNorm/chiN - 1.0))

		// Clamp sigma to prevent explosion/collapse
		if sigma > 10.0 {
			sigma = 10.0
		}
		if sigma < 1e-12 {
			sigma = 1e-12
		}

		// Eigen decomposition of C (periodic to save compute)
		if gen%eigenUpdateInterval == 0 {
			// Enforce symmetry
			for i := 0; i < n; i++ {
				for j := i + 1; j < n; j++ {
					C[i][j] = (C[i][j] + C[j][i]) / 2.0
					C[j][i] = C[i][j]
				}
			}

			eigenB, eigenD := eigenDecomposition(C, n)
			B = eigenB
			D = eigenD

			// Compute invsqrtC = B * diag(1/D) * B^T
			for i := 0; i < n; i++ {
				for j := 0; j < n; j++ {
					invsqrtC[i][j] = 0
					for k := 0; k < n; k++ {
						if D[k] > 1e-20 {
							invsqrtC[i][j] += B[i][k] * (1.0 / D[k]) * B[j][k]
						}
					}
				}
			}
		}

		// Convergence check: if sigma * max(D) is tiny, we've converged
		maxD := D[0]
		for _, d := range D {
			if d > maxD {
				maxD = d
			}
		}
		if sigma*maxD < 1e-10 {
			break
		}
	}

	return bestX, bestF
}

// --- Linear algebra helpers ---

// Eye returns an n x n identity matrix.
func Eye(n int) [][]float64 {
	m := make([][]float64, n)
	for i := range m {
		m[i] = make([]float64, n)
		m[i][i] = 1.0
	}
	return m
}

func ones(n int) []float64 {
	v := make([]float64, n)
	for i := range v {
		v[i] = 1.0
	}
	return v
}

func matVecMul(A [][]float64, x []float64) []float64 {
	n := len(x)
	result := make([]float64, n)
	for i := 0; i < n; i++ {
		for j := 0; j < n; j++ {
			result[i] += A[i][j] * x[j]
		}
	}
	return result
}

func vecNorm(x []float64) float64 {
	sum := 0.0
	for _, v := range x {
		sum += v * v
	}
	return math.Sqrt(sum)
}

// eigenDecomposition computes eigenvalues and eigenvectors of a symmetric matrix
// using Jacobi iteration. Returns (eigenvectors, sqrt(eigenvalues)).
func eigenDecomposition(A [][]float64, n int) ([][]float64, []float64) {
	// Copy A to avoid mutation
	M := make([][]float64, n)
	for i := range M {
		M[i] = make([]float64, n)
		copy(M[i], A[i])
	}

	V := Eye(n) // Eigenvectors accumulate here

	maxIter := 100 * n * n
	for iter := 0; iter < maxIter; iter++ {
		// Find largest off-diagonal element
		p, q := 0, 1
		maxVal := math.Abs(M[0][1])
		for i := 0; i < n; i++ {
			for j := i + 1; j < n; j++ {
				if math.Abs(M[i][j]) > maxVal {
					maxVal = math.Abs(M[i][j])
					p, q = i, j
				}
			}
		}

		// Convergence check
		if maxVal < 1e-15 {
			break
		}

		// Compute Jacobi rotation
		theta := 0.5 * math.Atan2(2.0*M[p][q], M[p][p]-M[q][q])
		c := math.Cos(theta)
		s := math.Sin(theta)

		// Apply rotation to M
		newPP := c*c*M[p][p] + 2*s*c*M[p][q] + s*s*M[q][q]
		newQQ := s*s*M[p][p] - 2*s*c*M[p][q] + c*c*M[q][q]
		M[p][q] = 0
		M[q][p] = 0
		M[p][p] = newPP
		M[q][q] = newQQ

		for i := 0; i < n; i++ {
			if i != p && i != q {
				newIP := c*M[i][p] + s*M[i][q]
				newIQ := -s*M[i][p] + c*M[i][q]
				M[i][p] = newIP
				M[p][i] = newIP
				M[i][q] = newIQ
				M[q][i] = newIQ
			}
		}

		// Accumulate eigenvectors
		for i := 0; i < n; i++ {
			newVP := c*V[i][p] + s*V[i][q]
			newVQ := -s*V[i][p] + c*V[i][q]
			V[i][p] = newVP
			V[i][q] = newVQ
		}
	}

	// Extract sqrt(eigenvalues), clamping negatives
	sqrtD := make([]float64, n)
	for i := 0; i < n; i++ {
		if M[i][i] > 0 {
			sqrtD[i] = math.Sqrt(M[i][i])
		} else {
			sqrtD[i] = 1e-10 // Numerical fix for slightly negative eigenvalues
		}
	}

	return V, sqrtD
}
