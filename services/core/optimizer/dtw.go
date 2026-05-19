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
			err := math.Abs(preds[i-1] - actuals[j-1])
			
			// Mild temporal penalty: 0.5 mg/dL penalty per 5-minute shift.
			// This forces the optimizer to align the timing of the V-shape (increasing insulin speed)
			// rather than just matching the shape 30-minutes late.
			timeShift := math.Abs(float64(i - j))
			temporalPenalty := timeShift * 0.5
			cost := err + temporalPenalty

			minPrev := math.Min(dtw[i-1][j], math.Min(dtw[i][j-1], dtw[i-1][j-1]))
			dtw[i][j] = cost + minPrev
		}
	}
	return dtw[n][m] / float64(n)
}
