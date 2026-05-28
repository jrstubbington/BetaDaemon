package optimizer

import (
	"math"
)

// huberLoss calculates the Huber loss between a predicted and actual value.
// It acts as L2 (squared) for errors smaller than delta, and L1 (linear) for errors larger than delta.
func huberLoss(predicted, actual, delta float64) float64 {
	errorVal := math.Abs(predicted - actual)
	if errorVal <= delta {
		return 0.5 * errorVal * errorVal
	}
	return delta * (errorVal - 0.5*delta)
}

// cauchyLoss calculates the Cauchy loss between a predicted and actual value.
// It is heavily robust to extreme outliers, growing logarithmically rather than linearly.
func cauchyLoss(predicted, actual, c float64) float64 {
	errorVal := math.Abs(predicted - actual)
	return (c * c / 2.0) * math.Log1p((errorVal*errorVal)/(c*c))
}

// computeDTW calculates the Dynamic Time Warping distance between two time series.
// It uses a Sakoe-Chiba band to prevent extreme warping (e.g. max 30 min shift).
func computeDTW(preds, actuals []float64, evalSize int) float64 {
	n := len(preds)
	m := len(actuals)
	if n == 0 || m == 0 {
		return 0
	}

	dtw := make([][]float64, n+1)
	for i := range dtw {
		dtw[i] = make([]float64, m+1)
		for j := range dtw[i] {
			dtw[i][j] = math.MaxFloat64
		}
	}
	dtw[0][0] = 0

	// 120 minute window (24 steps) allows aligning severely delayed meal responses
	// or insulin absorption without destroying the physiological parameters.
	// This makes DTW significantly more forgiving of phase shifts as requested.
	window := 24
	w := int(math.Max(float64(window), math.Abs(float64(n-m))))

	for i := 1; i <= n; i++ {
		start := int(math.Max(1, float64(i-w)))
		end := int(math.Min(float64(m), float64(i+w)))
		for j := start; j <= end; j++ {
			// 1. Calculate the 2-step derivative
			predSlope := 0.0
			if i > 2 {
				predSlope = (preds[i-1] - preds[i-3]) / 2.0
			}
			actSlope := 0.0
			if j > 2 {
				actSlope = (actuals[j-1] - actuals[j-3]) / 2.0
			}

			// 2. Reintroduce Absolute Error (Altitude)
			huberAbs := huberLoss(preds[i-1], actuals[j-1], 15.0)

			// 3. Keep Shape Error (Velocity)
			huberShape := huberLoss(predSlope, actSlope, 2.0)

			// 4. Apply weights to balance the scales
			// We scale down the absolute error so it acts only as an anchor,
			// while letting the shape error drive the pathfinding.
			weightAbs := 0.2
			weightShape := 1.0

			// 5. Keep the mild temporal penalty
			timeShift := math.Abs(float64(i - j))
			temporalPenalty := timeShift * 0.1

			// 6. Physiological impossibility penalty: predictions below 20 mg/dL
			// are impossible in a living person and indicate a broken model.
			physPenalty := 0.0
			if preds[i-1] < 20.0 {
				physPenalty = (20.0 - preds[i-1]) * 10.0
			}

			// 7. Calculate the blended cost
			cost := (weightAbs * huberAbs) + (weightShape * huberShape) + temporalPenalty + physPenalty

			minPrev := math.Min(dtw[i-1][j], math.Min(dtw[i][j-1], dtw[i-1][j-1]))
			dtw[i][j] = cost + minPrev
		}
	}
	baseLoss := dtw[n][m] / float64(n)

	return baseLoss
}
