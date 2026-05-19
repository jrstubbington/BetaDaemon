package optimizer

import (
	"math"
)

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

	// 120 minute window (24 steps) allows aligning delayed insulin crashes
	window := 24 
	w := int(math.Max(float64(window), math.Abs(float64(n-m))))

	for i := 1; i <= n; i++ {
		start := int(math.Max(1, float64(i-w)))
		end := int(math.Min(float64(m), float64(i+w)))
		for j := start; j <= end; j++ {
			// Hybrid DTW + DDTW (Derivative DTW) for Feature/Shape Matching
			// Calculate the slope (derivative) of the prediction and actual curves
			predSlope := 0.0
			if i > 1 {
				predSlope = preds[i-1] - preds[i-2]
			}
			actSlope := 0.0
			if j > 1 {
				actSlope = actuals[j-1] - actuals[j-2]
			}

			absErr := math.Abs(preds[i-1] - actuals[j-1])
			
			// Multiply derivative error by 5.0 to give it strong weight in the feature matching.
			// A 2 mg/dL/min slope difference becomes a 10 mg/dL penalty.
			shapeErr := math.Abs(predSlope - actSlope) * 5.0 
			
			// Mild temporal penalty: 0.5 mg/dL penalty per 5-minute shift.
			timeShift := math.Abs(float64(i - j))
			temporalPenalty := timeShift * 0.5
			
			cost := absErr + shapeErr + temporalPenalty

			minPrev := math.Min(dtw[i-1][j], math.Min(dtw[i][j-1], dtw[i-1][j-1]))
			dtw[i][j] = cost + minPrev
		}
	}
	return dtw[n][m] / float64(n)
}
