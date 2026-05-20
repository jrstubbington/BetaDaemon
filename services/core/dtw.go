package main

import (
	"math"
)

// computeDTW calculates the Dynamic Time Warping distance between two time series.
// It uses a Sakoe-Chiba band to prevent extreme warping (e.g. max 30 min shift).
func computeDTW(preds, actuals []float64) float64 {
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

	// 30 minute window (6 steps) restricts how far ahead/behind the model can match
	window := 6
	w := int(math.Max(float64(window), math.Abs(float64(n-m))))

	for i := 1; i <= n; i++ {
		start := int(math.Max(1, float64(i-w)))
		end := int(math.Min(float64(m), float64(i+w)))
		for j := start; j <= end; j++ {
			err := math.Abs(preds[i-1] - actuals[j-1])

			// Physiological impossibility penalty: predictions below 20 mg/dL
			// are impossible in a living person. A model that predicts negative
			// BG is fundamentally broken and should not win via DTW time-warping.
			penalty := 0.0
			if preds[i-1] < 20.0 {
				// Steep penalty: 10× the deficit below 20 mg/dL
				penalty = (20.0 - preds[i-1]) * 10.0
			}

			cost := err + penalty

			minPrev := math.Min(dtw[i-1][j], math.Min(dtw[i][j-1], dtw[i-1][j-1]))
			dtw[i][j] = cost + minPrev
		}
	}
	return dtw[n][m] / float64(n)
}
