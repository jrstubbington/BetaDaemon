package main

import (
	"math"
	"sort"

	"betadaemon/core/optimizer"
)

// EvalMetrics summarizes point and rate clinical accuracy across evaluated pairs.
type EvalMetrics struct {
	RMSE        float64
	Bias        float64
	ClarkeA     float64
	CGEGAAcc    float64
	CGEGABenign float64
	HypoAcc     float64
	HypoTotal   int
	ObsN        int
	Windows     int
}

// CohortStats holds summary distribution statistics ignoring NaN values.
type CohortStats struct {
	N      int
	Mean   float64
	Median float64
	P25    float64
	P75    float64
	IQR    float64
	P90    float64
	Min    float64
	Max    float64
}

func clarkeZone(predicted, actual float64) string {
	if predicted < 0 {
		return "E"
	}
	if actual < 70 && predicted < 70 {
		return "A"
	}
	if actual >= 70 && math.Abs(predicted-actual) <= 0.20*actual {
		return "A"
	}
	if actual >= 180 && predicted <= 70 {
		return "E"
	}
	if actual <= 70 && predicted >= 180 {
		return "E"
	}
	if actual >= 240 && predicted >= 70 && predicted <= 180 {
		return "D"
	}
	if actual <= 70 && predicted >= 70 && predicted <= 180 {
		return "D"
	}
	if actual >= 70 && actual <= 180 && predicted >= 180 {
		return "C"
	}
	if actual >= 70 && actual <= 180 && predicted < 70 {
		return "C"
	}
	return "B"
}

func rateZone(ratePred, rateActual float64) string {
	diff := math.Abs(ratePred - rateActual)
	if diff <= 1.0 {
		return "AR"
	}
	predFlat := math.Abs(ratePred) <= 0.5
	actualFlat := math.Abs(rateActual) <= 0.5
	sameDirection := false
	if !predFlat && !actualFlat {
		sameDirection = (ratePred > 0 && rateActual > 0) || (ratePred < 0 && rateActual < 0)
	} else if predFlat && actualFlat {
		sameDirection = true
	}
	if !sameDirection && math.Abs(ratePred) > 1.0 && math.Abs(rateActual) > 1.0 {
		return "ER"
	}
	if sameDirection && diff <= 2.0 {
		return "BR"
	}
	if math.Abs(rateActual) > 1.0 && math.Abs(ratePred) <= 1.0 {
		return "DR"
	}
	if math.Abs(ratePred) > 1.0 && math.Abs(rateActual) <= 1.0 {
		return "CR"
	}
	if sameDirection {
		return "BR"
	}
	return "CR"
}

// ComputeMetrics calculates RMSE, signed Bias (Pred-Act), Clarke Zone A %,
// CG-EGA Accurate/Benign %, and Hypo CG-EGA Accurate % over one or more
// contiguous series (applying Dexcom [40, 400] censoring consistently).
func ComputeMetrics(predSeries, actualSeries [][]float64, dtMinutes float64) EvalMetrics {
	m := EvalMetrics{
		RMSE:        math.NaN(),
		Bias:        math.NaN(),
		ClarkeA:     math.NaN(),
		CGEGAAcc:    math.NaN(),
		CGEGABenign: math.NaN(),
		HypoAcc:     math.NaN(),
		Windows:     len(predSeries),
	}
	if len(predSeries) == 0 || len(predSeries) != len(actualSeries) {
		return m
	}

	var (
		sumSE, sumErr     float64
		obsN, clarkeA     int
		cgAcc, cgBen, cgN int
		hAcc, hTot        int
	)
	for s := range predSeries {
		preds := predSeries[s]
		acts := actualSeries[s]
		if len(preds) != len(acts) {
			continue
		}
		var obsIdx []int
		scored := make([]float64, len(preds))
		for i := range acts {
			if acts[i] <= 0 {
				continue
			}
			p := optimizer.CensorDexcomPred(preds[i], acts[i])
			scored[i] = p
			err := p - acts[i]
			sumSE += err * err
			sumErr += err
			obsN++
			if clarkeZone(p, acts[i]) == "A" {
				clarkeA++
			}
			obsIdx = append(obsIdx, i)
		}
		if dtMinutes <= 0 || len(obsIdx) < 2 {
			continue
		}
		for k := 1; k < len(obsIdx); k++ {
			prev, curr := obsIdx[k-1], obsIdx[k]
			dt := float64(curr-prev) * dtMinutes
			if dt <= 0 {
				continue
			}
			rPred := (scored[curr] - scored[prev]) / dt
			rAct := (acts[curr] - acts[prev]) / dt
			pz := clarkeZone(scored[curr], acts[curr])
			rz := rateZone(rPred, rAct)
			ptOK := pz == "A" || pz == "B"
			rtOK := rz == "AR" || rz == "BR"

			cgN++
			if acts[curr] <= 70.0 {
				hTot++
				if ptOK {
					hAcc++
					cgAcc++
					cgBen++
				} else if rtOK {
					cgBen++
				}
			} else {
				if ptOK && rtOK {
					cgAcc++
					cgBen++
				} else if ptOK {
					cgBen++
				}
			}
		}
	}
	m.ObsN = obsN
	m.HypoTotal = hTot
	if obsN > 0 {
		m.RMSE = math.Sqrt(sumSE / float64(obsN))
		m.Bias = sumErr / float64(obsN)
		m.ClarkeA = 100.0 * float64(clarkeA) / float64(obsN)
	}
	if cgN > 0 {
		m.CGEGAAcc = 100.0 * float64(cgAcc) / float64(cgN)
		m.CGEGABenign = 100.0 * float64(cgBen) / float64(cgN)
	}
	if hTot > 0 {
		m.HypoAcc = 100.0 * float64(hAcc) / float64(hTot)
	}
	return m
}

func percentileLinear(sorted []float64, p float64) float64 {
	if len(sorted) == 0 {
		return math.NaN()
	}
	if len(sorted) == 1 {
		return sorted[0]
	}
	pos := p * float64(len(sorted)-1)
	lo := int(math.Floor(pos))
	hi := int(math.Ceil(pos))
	if lo == hi {
		return sorted[lo]
	}
	frac := pos - float64(lo)
	return sorted[lo]*(1.0-frac) + sorted[hi]*frac
}

// ComputeCohortStats calculates Mean, Median, IQR, P90, Min, and Max across valid values.
func ComputeCohortStats(vals []float64) CohortStats {
	clean := make([]float64, 0, len(vals))
	sum := 0.0
	for _, v := range vals {
		if math.IsNaN(v) || math.IsInf(v, 0) {
			continue
		}
		clean = append(clean, v)
		sum += v
	}
	if len(clean) == 0 {
		return CohortStats{
			Mean: math.NaN(), Median: math.NaN(),
			P25: math.NaN(), P75: math.NaN(), IQR: math.NaN(),
			P90: math.NaN(), Min: math.NaN(), Max: math.NaN(),
		}
	}
	sort.Float64s(clean)
	p25 := percentileLinear(clean, 0.25)
	p75 := percentileLinear(clean, 0.75)
	return CohortStats{
		N:      len(clean),
		Mean:   sum / float64(len(clean)),
		Median: percentileLinear(clean, 0.50),
		P25:    p25,
		P75:    p75,
		IQR:    p75 - p25,
		P90:    percentileLinear(clean, 0.90),
		Min:    clean[0],
		Max:    clean[len(clean)-1],
	}
}
