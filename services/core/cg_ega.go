package main

import "math"

// Continuous Glucose Error Grid Analysis (CG-EGA)
// Reference: Kovatchev BP, Gonder-Frederick LA, Cox DJ, Clarke WL.
// "Evaluating the Accuracy of Continuous Glucose-Monitoring Sensors."
// Diabetes Care. 2004;27(8):1922–1928.
//
// CG-EGA combines Point-EGA (Clarke zones) with Rate-EGA (trend accuracy)
// to produce a clinically grounded assessment of continuous glucose predictions.
// Results are stratified by glycemic region because the clinical consequences
// of errors differ fundamentally in hypo vs. eu vs. hyperglycemia.

// GlycemicRegion classifies an actual BG reading into clinical regions.
type GlycemicRegion int

const (
	RegionHypo  GlycemicRegion = iota // ≤ 70 mg/dL
	RegionEu                          // 70–180 mg/dL
	RegionHyper                       // > 180 mg/dL
)

// CGEGAResult represents the clinical accuracy of a single data point.
type CGEGAResult int

const (
	CGEGAAccurate         CGEGAResult = iota // Clinically accurate
	CGEGABenignError                         // Inaccurate but unlikely to cause harm
	CGEGASignificantError                    // Could lead to inappropriate treatment
)

// CGEGAScores holds aggregate CG-EGA results stratified by glycemic region.
type CGEGAScores struct {
	// Per-region accuracy percentages (0–100)
	HypoAccurate  float64 // % of hypo points classified as "Accurate"
	EuAccurate    float64 // % of euglycemia points classified as "Accurate"
	HyperAccurate float64 // % of hyper points classified as "Accurate"

	// Overall metrics
	OverallAccurate float64 // weighted average across all regions
	OverallBenign   float64 // % clinically acceptable (Accurate + Benign)

	// Per-region counts for detailed reporting
	HypoTotal  int
	EuTotal    int
	HyperTotal int

	// R-EGA distribution (for diagnostics)
	RateZoneA int
	RateZoneB int
	RateZoneC int
	RateZoneD int
	RateZoneE int
}

// classifyGlycemicRegion returns the clinical glycemic region for a BG reading.
func classifyGlycemicRegion(actualBG float64) GlycemicRegion {
	if actualBG <= 70.0 {
		return RegionHypo
	}
	if actualBG <= 180.0 {
		return RegionEu
	}
	return RegionHyper
}

// RateZone classifies a (predicted rate, actual rate) pair into an R-EGA zone.
//
// R-EGA evaluates the sensor's ability to track the direction and tempo of
// glucose fluctuations. Rates are in mg/dL/min.
//
// Zone AR: Accurate — rates agree within ±1 mg/dL/min
// Zone BR: Benign — same direction, magnitude within ±2 mg/dL/min
// Zone CR: Overcorrection — predicts significant change when stable
// Zone DR: Failure to detect — misses significant actual change
// Zone ER: Erroneous — opposite direction with significant magnitude
func RateZone(ratePred, rateActual float64) string {
	diff := math.Abs(ratePred - rateActual)

	// Zone AR: rates match closely (within ±1 mg/dL/min)
	if diff <= 1.0 {
		return "AR"
	}

	// Check direction agreement
	// Rates within ±0.5 mg/dL/min are considered "flat" (no directional intent).
	// This prevents a flat prediction from being classified as "same direction"
	// as a significantly rising/falling actual.
	predFlat := math.Abs(ratePred) <= 0.5
	actualFlat := math.Abs(rateActual) <= 0.5
	sameDirection := false
	if !predFlat && !actualFlat {
		// Both have meaningful direction — check if they agree
		sameDirection = (ratePred > 0 && rateActual > 0) || (ratePred < 0 && rateActual < 0)
	} else if predFlat && actualFlat {
		// Both flat — they agree
		sameDirection = true
	}
	// If one is flat and the other isn't, sameDirection stays false

	// Zone ER: opposite directions with significant predicted magnitude
	// This is the most dangerous — would trigger wrong treatment direction
	if !sameDirection && math.Abs(ratePred) > 1.0 && math.Abs(rateActual) > 1.0 {
		return "ER"
	}

	// Zone BR: same direction but magnitude off by 1–2 mg/dL/min
	if sameDirection && diff <= 2.0 {
		return "BR"
	}

	// Zone DR: failure to detect — actual rate is significant but predicted is flat
	// The model thinks glucose is stable when it's actually changing fast
	if math.Abs(rateActual) > 1.0 && math.Abs(ratePred) <= 1.0 {
		return "DR"
	}

	// Zone CR: overcorrection — predicted rate is significant but actual is flat
	// The model thinks glucose is changing when it's actually stable
	if math.Abs(ratePred) > 1.0 && math.Abs(rateActual) <= 1.0 {
		return "CR"
	}

	// Remaining cases: same direction with large magnitude difference (>2)
	// or edge cases — classify as BR (benign) if same direction, CR otherwise
	if sameDirection {
		return "BR"
	}
	return "CR"
}

// classifyCGEGA combines P-EGA (Clarke zone) and R-EGA zone classification
// with the glycemic region to produce a clinical accuracy assessment.
//
// The combination rules reflect clinical reality:
// - In hypoglycemia, POINT accuracy is paramount (knowing you're low saves lives)
// - In euglycemia, both point and rate must be accurate for safe dosing
// - In hyperglycemia, both matter but rate errors are somewhat less critical
func classifyCGEGA(pZone string, rZone string, region GlycemicRegion) CGEGAResult {
	pointAccurate := pZone == "A" || pZone == "B"
	rateAccurate := rZone == "AR" || rZone == "BR"

	switch region {
	case RegionHypo:
		// In hypoglycemia, point accuracy is the primary concern.
		// Correctly detecting "you are low" is more important than
		// correctly predicting the rate of descent.
		if pointAccurate {
			return CGEGAAccurate
		}
		if rateAccurate {
			return CGEGABenignError
		}
		return CGEGASignificantError

	case RegionEu:
		// In euglycemia, both dimensions matter for safe insulin dosing.
		// Correct point + wrong trend = benign (you know the level, just not where it's going)
		// Wrong point + any trend = significant (you'll dose wrong)
		if pointAccurate && rateAccurate {
			return CGEGAAccurate
		}
		if pointAccurate {
			return CGEGABenignError
		}
		return CGEGASignificantError

	case RegionHyper:
		// In hyperglycemia, both matter but similar to euglycemia.
		// Point accuracy slightly more important than rate for correction dosing.
		if pointAccurate && rateAccurate {
			return CGEGAAccurate
		}
		if pointAccurate {
			return CGEGABenignError
		}
		return CGEGASignificantError
	}

	return CGEGASignificantError
}

// CGEGA computes the full Continuous Glucose Error Grid Analysis.
//
// It requires time-series data (predictions and actuals at regular intervals)
// rather than independent point pairs like Clarke EGA. The rate of change
// is computed from successive readings over the interval dt (minutes).
//
// Parameters:
//   - predictions: predicted BG values at each time step (mg/dL)
//   - actuals: actual BG values at each time step (mg/dL)
//   - dtMinutes: time interval between readings (typically 5.0 for CGM)
//
// Returns CGEGAScores with per-region and overall accuracy metrics.
func CGEGA(predictions, actuals []float64, dtMinutes float64) CGEGAScores {
	n := len(predictions)
	if n < 2 || n != len(actuals) || dtMinutes <= 0 {
		return CGEGAScores{}
	}

	// Collect indices with valid actual BG observations so unmeasured 5-min slots
	// (0 mg/dL in sparse fingerstick windows) are skipped cleanly.
	obsIdx := make([]int, 0, n)
	for i := 0; i < n; i++ {
		if actuals[i] > 0 {
			obsIdx = append(obsIdx, i)
		}
	}
	if len(obsIdx) < 2 {
		return CGEGAScores{}
	}

	var scores CGEGAScores

	// Region-specific counters
	var hypoAcc, hypoTotal int
	var euAcc, euBenign, euTotal int
	var hyperAcc, hyperBenign, hyperTotal int
	var totalAcc, totalBenign int

	// Compute rates of change (mg/dL/min) between successive observed timestamps.
	for k := 1; k < len(obsIdx); k++ {
		prev := obsIdx[k-1]
		curr := obsIdx[k]
		dt := float64(curr-prev) * dtMinutes
		if dt <= 0 {
			continue
		}

		ratePred := (predictions[curr] - predictions[prev]) / dt
		rateActual := (actuals[curr] - actuals[prev]) / dt

		// P-EGA classification (Clarke zone for this observed point)
		pZone := ClarkeZone(predictions[curr], actuals[curr])

		// R-EGA classification
		rZone := RateZone(ratePred, rateActual)

		// Track R-EGA distribution
		switch rZone {
		case "AR":
			scores.RateZoneA++
		case "BR":
			scores.RateZoneB++
		case "CR":
			scores.RateZoneC++
		case "DR":
			scores.RateZoneD++
		case "ER":
			scores.RateZoneE++
		}

		// Glycemic region
		region := classifyGlycemicRegion(actuals[curr])

		// Combined CG-EGA classification
		result := classifyCGEGA(pZone, rZone, region)

		// Accumulate per-region
		switch region {
		case RegionHypo:
			hypoTotal++
			if result == CGEGAAccurate {
				hypoAcc++
			}
		case RegionEu:
			euTotal++
			if result == CGEGAAccurate {
				euAcc++
			}
			if result == CGEGABenignError {
				euBenign++
			}
		case RegionHyper:
			hyperTotal++
			if result == CGEGAAccurate {
				hyperAcc++
			}
			if result == CGEGABenignError {
				hyperBenign++
			}
		}

		if result == CGEGAAccurate {
			totalAcc++
		}
		if result == CGEGAAccurate || result == CGEGABenignError {
			totalBenign++
		}
	}

	totalPoints := len(obsIdx) - 1 // we skip the first observed point (no prior for rate)

	// Per-region accuracy percentages
	if hypoTotal > 0 {
		scores.HypoAccurate = float64(hypoAcc) / float64(hypoTotal) * 100.0
	}
	if euTotal > 0 {
		scores.EuAccurate = float64(euAcc) / float64(euTotal) * 100.0
	}
	if hyperTotal > 0 {
		scores.HyperAccurate = float64(hyperAcc) / float64(hyperTotal) * 100.0
	}

	// Overall metrics
	if totalPoints > 0 {
		scores.OverallAccurate = float64(totalAcc) / float64(totalPoints) * 100.0
		scores.OverallBenign = float64(totalBenign) / float64(totalPoints) * 100.0
	}

	scores.HypoTotal = hypoTotal
	scores.EuTotal = euTotal
	scores.HyperTotal = hyperTotal

	return scores
}
