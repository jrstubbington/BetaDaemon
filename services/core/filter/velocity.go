package filter

import (
	"math"
	"sort"
	"time"

	"betadaemon/core/model/stubbington"
	"betadaemon/pkg/glucose"
)

// Velocity source labels identifying the provenance of a dG/dt estimate
// selected by SelectBGSlope (EnKF velocity safety plan §4).
const (
	// VelocitySourcePostUpdateODE: dG/dt evaluated from the post-assimilation
	// posterior ODE derivative at the current state. This is the only
	// trustworthy instantaneous rate after a sparse re-anchor.
	VelocitySourcePostUpdateODE = "post_update_ode"
	// VelocitySourceMeasuredPair: dG/dt differencing two consecutive ACCEPTED
	// actual CGM measurements separated by a short interval (0 < dt <= 20 min).
	VelocitySourceMeasuredPair = "measured_pair"
	// VelocitySourceUnavailable: no trustworthy velocity evidence existed and
	// the estimate is exactly zero.
	VelocitySourceUnavailable = "unavailable"
)

// VelocityEstimate is the output of the shared dG/dt source selector. MgDlMin
// is the selected plasma glucose rate in mg/dL/min; Source documents which
// evidence produced it so call sites can log an auditable provenance.
type VelocityEstimate struct {
	MgDlMin     float64
	Source      string
	EvidenceMin float64 // measured-pair interval (minutes) when Source == VelocitySourceMeasuredPair
}

// PosteriorPlasmaSlopeMgDlMin evaluates the post-update ODE plasma glucose
// derivative dG/dt (mg/dL/min) at the model's CURRENT state, using the pure
// EquationsInto derivative (model/stubbington/core.go:947 convention:
// dst[StateGp] / VG) at solver-local time zero. It never advances, mutates,
// or clones the model. Returns ok=false when the model/state/params are
// unusable or the derivative is non-finite; callers fall back to zero.
func PosteriorPlasmaSlopeMgDlMin(m *stubbington.StubbingtonModel) (float64, bool) {
	if m == nil {
		return 0, false
	}
	state := m.GetStateVector()
	if len(state) < stubbington.NumStates {
		return 0, false
	}
	vg := m.Params.VG
	if !(vg > 0) || math.IsNaN(vg) || math.IsInf(vg, 0) {
		return 0, false
	}
	dst := make([]float64, stubbington.NumStates)
	m.EquationsInto(0.0, state, dst)
	rate := dst[stubbington.StateGp] / vg
	if math.IsNaN(rate) || math.IsInf(rate, 0) {
		return 0, false
	}
	return rate, true
}

// CGMReadingPoint represents a single timestamped CGM reading (mg/dL) used to
// compute ordinary least-squares velocity dG_obs.
type CGMReadingPoint struct {
	Time time.Time
	BG   float64
}

// ComputeCGMOLSSlope computes the observed CGM rate of change (mg/dL/min) via
// ordinary least-squares linear regression over recent consecutive CGM
// readings. It requires at least 3 positive readings inside a 15-minute window
// (scaled by meta cadence, widening to 20 minutes only if fewer than 3 readings
// fell within 15 minutes) with no internal gap exceeding 15*scale minutes and a
// strictly positive time span.
func ComputeCGMOLSSlope(pts []CGMReadingPoint, meta *glucose.SensorMetadata) (slopeMgDlMin float64, spanMin float64, count int, ok bool) {
	if len(pts) < 3 {
		return 0, 0, 0, false
	}
	valid := make([]CGMReadingPoint, 0, len(pts))
	for _, pt := range pts {
		if pt.Time.IsZero() || pt.BG <= 0 || math.IsNaN(pt.BG) || math.IsInf(pt.BG, 0) {
			continue
		}
		valid = append(valid, pt)
	}
	if len(valid) < 3 {
		return 0, 0, 0, false
	}
	sort.Slice(valid, func(i, j int) bool {
		return valid[i].Time.Before(valid[j].Time)
	})

	scale := glucose.CadenceScaleOf(meta)
	latest := valid[len(valid)-1].Time

	selectWindow := func(windowMin float64) []CGMReadingPoint {
		cutoff := latest.Add(-time.Duration(math.Round(windowMin*60)) * time.Second)
		out := make([]CGMReadingPoint, 0, len(valid))
		for _, pt := range valid {
			if !pt.Time.Before(cutoff) {
				out = append(out, pt)
			}
		}
		return out
	}

	windowPts := selectWindow(15.0 * scale)
	if len(windowPts) < 3 {
		windowPts = selectWindow(20.0 * scale)
	}
	if len(windowPts) < 3 {
		return 0, 0, 0, false
	}

	maxStepGap := 15.0*scale + 1e-6
	for i := 1; i < len(windowPts); i++ {
		if windowPts[i].Time.Sub(windowPts[i-1].Time).Minutes() > maxStepGap {
			return 0, 0, 0, false
		}
	}

	origin := windowPts[0].Time
	spanMin = windowPts[len(windowPts)-1].Time.Sub(origin).Minutes()
	if spanMin <= 0 || math.IsNaN(spanMin) {
		return 0, 0, 0, false
	}

	n := float64(len(windowPts))
	var meanX, meanY float64
	xs := make([]float64, len(windowPts))
	for i, pt := range windowPts {
		xs[i] = pt.Time.Sub(origin).Minutes()
		meanX += xs[i]
		meanY += pt.BG
	}
	meanX /= n
	meanY /= n

	var num, den float64
	for i, pt := range windowPts {
		dx := xs[i] - meanX
		dy := pt.BG - meanY
		num += dx * dy
		den += dx * dx
	}
	if den <= 1e-9 || math.IsNaN(num) || math.IsInf(num, 0) {
		return 0, 0, 0, false
	}
	slope := num / den
	if math.IsNaN(slope) || math.IsInf(slope, 0) {
		return 0, 0, 0, false
	}
	return slope, spanMin, len(windowPts), true
}

// MeasuredPairSlopeMgDlMin computes dG/dt from two consecutive actual BG
// measurements. A measured pair is only valid instantaneous trend evidence
// when both readings are finite/positive and separated by a short CGM-scale
// interval: 0 < dt <= 20 min. Widely spaced pairs (e.g. a 140-minute
// fingerstick gap) are NOT trend evidence — their full-gap average says
// nothing about the present derivative. Returns ok=false when the pair is
// unusable as evidence.
func MeasuredPairSlopeMgDlMin(prevBG float64, prevTime time.Time, latestBG float64, latestTime time.Time) (slope, intervalMin float64, ok bool) {
	return MeasuredPairSlopeMgDlMinMeta(prevBG, prevTime, latestBG, latestTime, nil)
}

// MeasuredPairSlopeMgDlMinMeta is MeasuredPairSlopeMgDlMin with the 20-min
// pair-interval ceiling scaled by meta's cadence (plan step 3.5). A nil meta,
// or cadence <= 5 min, keeps the legacy 20-min ceiling bit-identically; a
// 15-min feed widens it to 60 min so consecutive graph points still qualify.
func MeasuredPairSlopeMgDlMinMeta(prevBG float64, prevTime time.Time, latestBG float64, latestTime time.Time, meta *glucose.SensorMetadata) (slope, intervalMin float64, ok bool) {
	if prevBG <= 0 || latestBG <= 0 || math.IsNaN(prevBG) || math.IsNaN(latestBG) {
		return 0, 0, false
	}
	if prevTime.IsZero() || latestTime.IsZero() {
		return 0, 0, false
	}
	dt := latestTime.Sub(prevTime).Minutes()
	if math.IsNaN(dt) || dt <= 0 || dt > 20.0*glucose.CadenceScaleOf(meta) {
		return 0, 0, false
	}
	return (latestBG - prevBG) / dt, dt, true
}

// BGSlopeEvidence carries the causal evidence needed by the shared dG/dt
// source selector. Both the live optimizer path (main.go RunOptimization) and
// causal replay (replay_backtest.go buildCausalEnKFStateAt) build this from
// the same EnKF snapshot bookkeeping so the two call sites share identical
// logic.
type BGSlopeEvidence struct {
	// Mode is the live observation mode ("cgm" or "fingerstick").
	Mode string
	// SparseUpdate reports that the most recent EnKF assimilation was
	// sparse-gated (fingerstick-only stream or an inter-observation gap
	// > 30 minutes).
	SparseUpdate bool
	// PrevBG/PrevTime and LatestBG/LatestTime are the two most recent
	// ACCEPTED (assimilated) actual BG measurements, in mg/dL with their
	// observation timestamps.
	PrevBG   float64
	PrevTime time.Time
	LatestBG float64
	// LatestIsCGM reports that BOTH of the two most recent accepted readings
	// came from the CGM stream. Mixed-source pairs (e.g. fingerstick vs CGM)
	// are not measured-trend evidence.
	LatestTime  time.Time
	LatestIsCGM bool
	// LatestAgeMin is the age of the latest accepted reading at decision time
	// (minutes). Measured-pair evidence additionally requires the newest
	// reading to be fresh.
	LatestAgeMin float64
	// Posterior is the current post-assimilation posterior model used to
	// evaluate the ODE derivative branch. It is only read, never mutated.
	Posterior *stubbington.StubbingtonModel
	// Meta optionally supplies the sensor cadence (plan step 3.5). nil keeps
	// the legacy 5-minute (20-min window) behavior.
	Meta *glucose.SensorMetadata
}

// SelectBGSlope picks the safest trustworthy dG/dt source per the EnKF
// velocity safety plan §4:
//
//  1. Sparse / fingerstick-only re-anchor (long gap or fingerstick-only
//     stream): use the post-update ODE plasma derivative. A widely spaced
//     measurement pair is never differenced into a synthetic velocity spike.
//  2. Dense CGM stream with a fresh same-stream pair separated by
//     0 < dt <= 20 min: use the measured pair difference.
//  3. Otherwise (e.g. 21–30 min cadence, stale/mixed-source pair): fall
//     back to the post-update ODE derivative. Note this fallback threshold
//     is deliberately independent of the >30 min hidden-state gating
//     threshold.
//
// The returned estimate never mixes a pre-update predicted glucose with a
// post-update assimilated glucose.
func SelectBGSlope(ev BGSlopeEvidence) VelocityEstimate {
	odeFallback := func() VelocityEstimate {
		if rate, ok := PosteriorPlasmaSlopeMgDlMin(ev.Posterior); ok {
			return VelocityEstimate{MgDlMin: rate, Source: VelocitySourcePostUpdateODE}
		}
		return VelocityEstimate{MgDlMin: 0, Source: VelocitySourceUnavailable}
	}

	// Sparse re-anchor or fingerstick-only mode: only the post-update ODE
	// derivative is trustworthy; the measurement pair spans the correction.
	if ev.SparseUpdate || ev.Mode == "fingerstick" {
		return odeFallback()
	}

	// Dense CGM: prefer a short-interval same-stream measured pair.
	if ev.LatestIsCGM && ev.LatestAgeMin >= 0 && ev.LatestAgeMin <= 20.0*glucose.CadenceScaleOf(ev.Meta) {
		if slope, dt, ok := MeasuredPairSlopeMgDlMinMeta(ev.PrevBG, ev.PrevTime, ev.LatestBG, ev.LatestTime, ev.Meta); ok {
			return VelocityEstimate{MgDlMin: slope, Source: VelocitySourceMeasuredPair, EvidenceMin: dt}
		}
	}

	return odeFallback()
}
