package main

import "math"

// Clarke Error Grid Analysis (Clarke et al., 1987)
// The gold standard for evaluating glucose prediction accuracy.
// Classifies each (predicted, actual) pair into zones A–E based on clinical danger.

// ClarkeZone classifies a single (predicted, actual) glucose pair into a Clarke Error Grid zone.
// Zone A: Clinically accurate — no dangerous treatment decisions would result.
// Zone B: Benign errors — would not lead to inappropriate treatment.
// Zone C: Unnecessary treatment — overcorrection that could cause mild harm.
// Zone D: Failure to detect — missed hypo/hyperglycemia events.
// Zone E: Erroneous treatment — opposite of correct treatment, most dangerous.
func ClarkeZone(predicted, actual float64) string {
	// Physiologically impossible predictions are always Zone E
	if predicted < 0 {
		return "E"
	}

	// Zone A: clinically accurate
	// Both hypo, or within 20% of reference when reference ≥ 70
	if actual < 70 && predicted < 70 {
		return "A"
	}
	if actual >= 70 && math.Abs(predicted-actual) <= 0.20*actual {
		return "A"
	}

	// Zone E: erroneous treatment (most dangerous)
	// Predicting safe/high when actually hypoglycemic, or vice versa
	if actual >= 180 && predicted <= 70 {
		return "E"
	}
	if actual <= 70 && predicted >= 180 {
		return "E"
	}

	// Zone D: failure to detect dangerous conditions
	// Predicting normal when actually severely hyperglycemic
	if actual >= 240 && predicted >= 70 && predicted <= 180 {
		return "D"
	}
	// Predicting normal when actually hypoglycemic
	if actual <= 70 && predicted >= 70 && predicted <= 180 {
		return "D"
	}

	// Zone C: unnecessary treatment
	// Predicting hyperglycemia when actually normal (could cause unnecessary insulin)
	if actual >= 70 && actual <= 180 && predicted >= 180 {
		return "C"
	}
	// Predicting hypoglycemia when actually normal (could cause unnecessary carbs)
	if actual >= 70 && actual <= 180 && predicted < 70 {
		return "C"
	}

	// Zone B: benign errors (everything else)
	return "B"
}

// ClarkeZonePenalty returns a numerical penalty for each Clarke zone.
// Lower is better. Zone A = 0 (perfect), Zone E = 50 (catastrophic).
func ClarkeZonePenalty(zone string) float64 {
	switch zone {
	case "A":
		return 0.0
	case "B":
		return 2.0
	case "C":
		return 10.0
	case "D":
		return 20.0
	case "E":
		return 50.0
	default:
		return 50.0
	}
}

// ClarkeEGA computes a Clarke Error Grid Analysis score for a set of predictions.
// Unobserved/missing actual slots (actuals[i] <= 0) are skipped so sparse fingerstick
// series are evaluated strictly at measured timestamps.
// Returns: zoneAPercent, avgPenalty, zoneCounts
func ClarkeEGA(predictions, actuals []float64) (float64, float64, map[string]int) {
	n := len(predictions)
	if n == 0 || n != len(actuals) {
		return 0.0, 0.0, nil
	}

	counts := map[string]int{"A": 0, "B": 0, "C": 0, "D": 0, "E": 0}
	totalPenalty := 0.0
	obsCount := 0

	for i := 0; i < n; i++ {
		if actuals[i] <= 0 {
			continue
		}
		obsCount++
		zone := ClarkeZone(predictions[i], actuals[i])
		counts[zone]++
		totalPenalty += ClarkeZonePenalty(zone)
	}

	if obsCount == 0 {
		return 0.0, 0.0, nil
	}

	zoneAPercent := float64(counts["A"]) / float64(obsCount) * 100.0
	avgPenalty := totalPenalty / float64(obsCount)

	return zoneAPercent, avgPenalty, counts
}
