package filter

import (
	"math"
	"sort"
)

// CalibrationSummary aggregates out-of-sample probabilistic calibration and accuracy
// metrics over a sequence of EnKF observation assimilations.
type CalibrationSummary struct {
	Count               int     `json:"count"`
	RMSE                float64 `json:"rmse"`
	MAE                 float64 `json:"mae"`
	Bias                float64 `json:"bias"` // Mean(ObsBG - PriorMean)
	MeanNIS             float64 `json:"mean_nis"`
	MedianNIS           float64 `json:"median_nis"`
	P90NIS              float64 `json:"p90_nis"`
	FracNISOver4        float64 `json:"frac_nis_over_4"`
	CoverageP10P90      float64 `json:"coverage_p10_p90"`
	CoveragePred80      float64 `json:"coverage_pred_80"`
	BelowP10Rate        float64 `json:"below_p10_rate"`
	AboveP90Rate        float64 `json:"above_p90_rate"`
	MeanPriorStd        float64 `json:"mean_prior_std"`
	MeanTotalStd        float64 `json:"mean_total_std"`
	MeanSharpness       float64 `json:"mean_sharpness"`
	MeanCRPS            float64 `json:"mean_crps"`
	InflatedRate        float64 `json:"inflated_rate"`
	HypoObsCount        int     `json:"hypo_obs_count"`
	HypoDetectedP10Count int    `json:"hypo_detected_p10_count"`
}

// GaussianCRPS computes the closed-form Continuous Ranked Probability Score for a
// Normal predictive distribution N(mean, std^2) evaluated against observation obs.
func GaussianCRPS(mean, std, obs float64) float64 {
	if std <= 1e-9 {
		return math.Abs(obs - mean)
	}
	z := (obs - mean) / std
	phi := math.Exp(-0.5*z*z) / math.Sqrt(2.0*math.Pi)
	bigPhi := 0.5 * (1.0 + math.Erf(z/math.Sqrt2))
	return std * (z*(2.0*bigPhi-1.0) + 2.0*phi - 1.0/math.Sqrt(math.Pi))
}

// SummarizeCalibration computes accuracy, innovation consistency (NIS), empirical
// interval coverage ([p10, p90] and 80% predictive), CRPS, and hypoglycemia
// detection metrics across a slice of ObservationDiagnostics.
func SummarizeCalibration(diags []ObservationDiagnostics) CalibrationSummary {
	n := len(diags)
	if n == 0 {
		return CalibrationSummary{}
	}

	var (
		sumSqErr     float64
		sumAbsErr    float64
		sumBias      float64
		sumNIS       float64
		nisOver4     int
		inP10P90     int
		inPred80     int
		belowP10     int
		aboveP90     int
		sumPriorStd  float64
		sumTotalStd  float64
		sumSharpness float64
		sumCRPS      float64
		inflated     int
		hypoObs      int
		hypoDet      int
	)
	nisVals := make([]float64, n)

	for i, d := range diags {
		err := d.ObsBG - d.PriorMean
		sumSqErr += err * err
		sumAbsErr += math.Abs(err)
		sumBias += err
		sumNIS += d.NIS
		nisVals[i] = d.NIS
		if d.NIS > 4.0 {
			nisOver4++
		}
		if d.InP10P90 {
			inP10P90++
		}
		if d.InPred80 {
			inPred80++
		}
		if d.BelowP10 {
			belowP10++
		}
		if d.AboveP90 {
			aboveP90++
		}
		sumPriorStd += d.PriorStd
		sumTotalStd += d.TotalStd
		sumSharpness += d.PriorP90 - d.PriorP10
		sumCRPS += GaussianCRPS(d.PriorMean, d.TotalStd, d.ObsBG)
		if d.Inflated {
			inflated++
		}
		if d.ObsBG < 70.0 {
			hypoObs++
			if d.PriorP10 < 80.0 {
				hypoDet++
			}
		}
	}

	sort.Float64s(nisVals)
	var medianNIS float64
	if n%2 == 1 {
		medianNIS = nisVals[n/2]
	} else {
		medianNIS = 0.5 * (nisVals[n/2-1] + nisVals[n/2])
	}
	p90Idx := int(math.Ceil(0.90*float64(n))) - 1
	if p90Idx < 0 {
		p90Idx = 0
	} else if p90Idx >= n {
		p90Idx = n - 1
	}

	nf := float64(n)
	return CalibrationSummary{
		Count:                n,
		RMSE:                 math.Sqrt(sumSqErr / nf),
		MAE:                  sumAbsErr / nf,
		Bias:                 sumBias / nf,
		MeanNIS:              sumNIS / nf,
		MedianNIS:            medianNIS,
		P90NIS:               nisVals[p90Idx],
		FracNISOver4:         float64(nisOver4) / nf,
		CoverageP10P90:       float64(inP10P90) / nf,
		CoveragePred80:       float64(inPred80) / nf,
		BelowP10Rate:         float64(belowP10) / nf,
		AboveP90Rate:         float64(aboveP90) / nf,
		MeanPriorStd:         sumPriorStd / nf,
		MeanTotalStd:         sumTotalStd / nf,
		MeanSharpness:        sumSharpness / nf,
		MeanCRPS:             sumCRPS / nf,
		InflatedRate:         float64(inflated) / nf,
		HypoObsCount:         hypoObs,
		HypoDetectedP10Count: hypoDet,
	}
}
