package main

import (
	"math"
	"time"

	"betadaemon/core/model/stubbington"
)

const (
	fluxHistoryWindowMin       = 60
	fluxHorizonSteps           = 48
	fluxStepMin                = 5
	fluxBalancedNetThreshold   = 0.10
	fluxMinimalActiveThreshold = 0.15
)

// FluxPoint represents one 5-minute snapshot of glycemic carb absorption pull
// (upward) vs insulin action pull (downward) in mg/dL/min.
type FluxPoint struct {
	Timestamp          string  `json:"timestamp"`
	OffsetMin          int     `json:"offset_min"`
	CarbPullMgDlMin    float64 `json:"carb_pull_mg_dl_min"`
	InsulinPullMgDlMin float64 `json:"insulin_pull_mg_dl_min"`
	NetFluxMgDlMin     float64 `json:"net_flux_mg_dl_min"`
}

// FluxSummary highlights which metabolic force currently leads, when a sign flip
// (crossover) occurs next, and when carb and insulin pulls peak over the horizon.
type FluxSummary struct {
	Leader        string `json:"leader"`
	CrossoverAt   string `json:"crossover_at,omitempty"`
	PeakCarbAt    string `json:"peak_carb_at,omitempty"`
	PeakInsulinAt string `json:"peak_insulin_at,omitempty"`
}

// ExtractFluxRatesMgDlMin reads instantaneous gut carb appearance (Ra) and net
// insulin-driven glucose disposal minus endogenous hepatic production in mg/dL/min
// from a StubbingtonModel without mutating ODE state or parameters.
func ExtractFluxRatesMgDlMin(m *stubbington.StubbingtonModel) (carbPull, insulinPull float64) {
	if m == nil {
		return 0, 0
	}
	vg := m.Params.VG
	if !(vg > 0) || math.IsNaN(vg) || math.IsInf(vg, 0) {
		vg = 1.88
	}

	diag := m.GetDiagnostics()
	if !math.IsNaN(diag.Ra) && !math.IsInf(diag.Ra, 0) && diag.Ra > 0 {
		carbPull = diag.Ra / vg
	}

	// Basal Uii + Uid_basal cancels basal EGP at steady-state fasting, so
	// subtracting EGP isolates net downward insulin pull (active Uid + NHGU +
	// hepatic EGP suppression).
	rawInsulinPull := diag.Uid + diag.Uii + diag.NHGU - diag.EGP
	if !math.IsNaN(rawInsulinPull) && !math.IsInf(rawInsulinPull, 0) && rawInsulinPull > 0 {
		insulinPull = rawInsulinPull / vg
	}

	return carbPull, insulinPull
}

func roundFluxRate(v float64) float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return 0
	}
	r := math.Round(v*1000.0) / 1000.0
	if r == 0 {
		return 0
	}
	return r
}

// MakeFluxPoint normalizes, rounds, and packages one FluxPoint.
func MakeFluxPoint(ts time.Time, offsetMin int, carbPull, insulinPull float64) FluxPoint {
	if carbPull < 0 || math.IsNaN(carbPull) || math.IsInf(carbPull, 0) {
		carbPull = 0
	}
	if insulinPull < 0 || math.IsNaN(insulinPull) || math.IsInf(insulinPull, 0) {
		insulinPull = 0
	}
	c := roundFluxRate(carbPull)
	ins := roundFluxRate(insulinPull)
	net := roundFluxRate(c - ins)
	return FluxPoint{
		Timestamp:          ts.UTC().Format(time.RFC3339),
		OffsetMin:          offsetMin,
		CarbPullMgDlMin:    c,
		InsulinPullMgDlMin: ins,
		NetFluxMgDlMin:     net,
	}
}

func classifyFluxLeader(net float64) string {
	switch {
	case net >= fluxBalancedNetThreshold:
		return "carbs"
	case net <= -fluxBalancedNetThreshold:
		return "insulin"
	default:
		return "balanced"
	}
}

// SummarizeFluxTimeline determines the current tug-of-war leader at offset 0,
// future peak carb/insulin timestamps, and the next decisive net-flux crossover.
func SummarizeFluxTimeline(points []FluxPoint) *FluxSummary {
	if len(points) == 0 {
		return &FluxSummary{Leader: "balanced"}
	}

	nowIdx := -1
	for i, pt := range points {
		if pt.OffsetMin == 0 {
			nowIdx = i
			break
		}
		if pt.OffsetMin > 0 && nowIdx == -1 {
			nowIdx = i
		}
	}
	if nowIdx == -1 {
		nowIdx = len(points) - 1
	}

	leader := classifyFluxLeader(points[nowIdx].NetFluxMgDlMin)

	var maxCarb, maxInsulin float64
	var peakCarbAt, peakInsulinAt string
	for i := nowIdx; i < len(points); i++ {
		pt := points[i]
		if pt.CarbPullMgDlMin > maxCarb {
			maxCarb = pt.CarbPullMgDlMin
			peakCarbAt = pt.Timestamp
		}
		if pt.InsulinPullMgDlMin > maxInsulin {
			maxInsulin = pt.InsulinPullMgDlMin
			peakInsulinAt = pt.Timestamp
		}
	}

	summary := &FluxSummary{
		Leader: leader,
	}
	if maxCarb >= fluxMinimalActiveThreshold {
		summary.PeakCarbAt = peakCarbAt
	}
	if maxInsulin >= fluxMinimalActiveThreshold {
		summary.PeakInsulinAt = peakInsulinAt
	}

	activeLeader := leader
	scanStart := nowIdx + 1
	if activeLeader == "balanced" {
		for k := nowIdx + 1; k < len(points); k++ {
			if c := classifyFluxLeader(points[k].NetFluxMgDlMin); c != "balanced" {
				activeLeader = c
				scanStart = k + 1
				break
			}
		}
	}

	if activeLeader != "balanced" {
		for i := scanStart; i < len(points); i++ {
			if activeLeader == "insulin" && points[i].NetFluxMgDlMin >= fluxBalancedNetThreshold {
				j := i
				for j > scanStart && points[j-1].NetFluxMgDlMin > 0 {
					j--
				}
				summary.CrossoverAt = points[j].Timestamp
				break
			}
			if activeLeader == "carbs" && points[i].NetFluxMgDlMin <= -fluxBalancedNetThreshold {
				j := i
				for j > scanStart && points[j-1].NetFluxMgDlMin < 0 {
					j--
				}
				summary.CrossoverAt = points[j].Timestamp
				break
			}
		}
	}

	return summary
}
