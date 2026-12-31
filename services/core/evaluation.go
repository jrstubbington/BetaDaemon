package main

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"log"
	"math"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"betadaemon/core/filter"
	"betadaemon/core/model"
	"betadaemon/core/model/stubbington"
	"betadaemon/core/mpc"
	"betadaemon/core/optimizer"
	"betadaemon/core/solver"
	"betadaemon/pkg/dbschema"
)

// ModelScore represents the evaluation of a specific model configuration
type ModelScore struct {
	Name          string    `json:"name"`
	MAE           float64   `json:"mae"`
	RMSE          float64   `json:"rmse"`
	Correlation   float64   `json:"correlation"`
	BlendedScore  float64   `json:"blended_score"`
	ClarkeZoneA   float64   `json:"clarke_zone_a"`
	CGEGAAccurate float64   `json:"cgega_accurate"`
	CGEGABenign   float64   `json:"cgega_benign"`
	CGEGAHypoAcc  float64   `json:"cgega_hypo_acc"`
	CGEGAEuAcc    float64   `json:"cgega_eu_acc"`
	CGEGAHyperAcc float64   `json:"cgega_hyper_acc"`
	Predictions   []float64 `json:"predictions"`
}

type LeaderboardResponse struct {
	ActualBGs []*float64   `json:"actualBGs"`
	Scores    []ModelScore `json:"scores"`
}

type CaseStudyWindow struct {
	WindowIndex        int                   `json:"windowIndex"`
	Label              string                `json:"label"`
	ContextBGs         []float64             `json:"contextBGs"`
	ActualBGs          []float64             `json:"actualBGs"`
	Predictions        []float64             `json:"predictions"`
	RMSE               float64               `json:"rmse"`
	ClarkeZoneA        float64               `json:"clarkeZoneA"`
	CGEGAAccurate      float64               `json:"cgegaAccurate"`
	CGEGABenign        float64               `json:"cgegaBenign"`
	CGEGAHypoAcc       float64               `json:"cgegaHypoAcc"`
	CGEGAEuAcc         float64               `json:"cgegaEuAcc"`
	CGEGAHyperAcc      float64               `json:"cgegaHyperAcc"`
	HasMeal            bool                  `json:"hasMeal"`
	HasCorrection      bool                  `json:"hasCorrection"`
	MealEvents         []CaseStudyMealEvent  `json:"mealEvents"`
	BolusEvents        []CaseStudyBolusEvent `json:"bolusEvents"`
	ContextMealEvents  []CaseStudyMealEvent  `json:"contextMealEvents"`
	ContextBolusEvents []CaseStudyBolusEvent `json:"contextBolusEvents"`
	// Observational heart-rate enrichment (strictly non-model data).
	// ChartOrigin is the explicit UTC timestamp of stepIndex 0 for this
	// window; heartRate samples align to it. Never fed into model inputs,
	// evaluation, scoring, or champion selection.
	ChartOrigin string                     `json:"chartOrigin,omitempty"`
	HeartRate   []CaseStudyHeartRateSample `json:"heartRate,omitempty"`
	// Modeled metabolic glucose flux series aligned to ChartOrigin (5-minute
	// steps; negative = warmup, >=0 = eval). Rates are normalized to mg/dL/min
	// (mg/kg/min / VG) for direct visual comparison against BG slope.
	Fluxes     []CaseStudyFluxSample `json:"fluxes,omitempty"`
	FluxUnits  string                `json:"fluxUnits,omitempty"`
	AppliedISM float64               `json:"appliedIsm,omitempty"`
	// Pinned case study fields
	EventTimestamp string `json:"eventTimestamp,omitempty"`
	EventType      string `json:"eventType,omitempty"`
	Starred        bool   `json:"starred"`
	Notes          string `json:"notes"`
	CaseStudyID    int    `json:"caseStudyId"`
	// Dynamic warmup & tail metadata
	WarmupHours          float64 `json:"warmupHours"`
	TailHours            float64 `json:"tailHours"`
	DynamicBounds        bool    `json:"dynamicBounds"`
	PriorContamination   bool    `json:"priorContamination,omitempty"`
	PriorEventDetail     string  `json:"priorEventDetail,omitempty"`
	TruncatedByExclusion bool    `json:"truncatedByExclusion,omitempty"`
	TruncatedByObs       bool    `json:"truncatedByObs,omitempty"`
	Excluded             bool    `json:"excluded,omitempty"`
	ExclusionReason      string  `json:"exclusionReason,omitempty"`
	Incoherent           bool    `json:"incoherent,omitempty"`
	IncoherentReason     string  `json:"incoherentReason,omitempty"`
	ClippedPct           float64 `json:"clipped_pct,omitempty"`
	ClippedStart         bool    `json:"clipped_start,omitempty"`
	DataQuality          string  `json:"data_quality,omitempty"`
	DataQualityReason    string  `json:"data_quality_reason,omitempty"`
	DataQualityOverride  string  `json:"data_quality_override,omitempty"`
	OP5CoveragePct       float64 `json:"op5_coverage_pct,omitempty"`
}

const caseStudyContextCarryOverSteps = 36 // 3h of 5-min steps prior to eval start

// classifyCaseStudyDataQuality assigns an explicit objective data-quality label
// to an evaluated case study window without consulting RMSE or prediction accuracy.
// In addition to evalHistory, trailing carry-over meals within [-3h, 0] of
// contextHistory are checked for AI-estimated macros and active alcohol.
func classifyCaseStudyDataQuality(
	contextHistory []mpc.TimeStep,
	evalHistory []mpc.TimeStep,
	boundsExcluded bool,
	exclusionReason string,
	incoherent bool,
	incoherentReason string,
	userOverride string,
	expectOP5Telemetry bool,
) (quality, reason string, op5CovPct float64) {
	evalHasAIEstimate := false
	evalAlcoholG := 0.0
	op5Count := 0
	for _, step := range evalHistory {
		if step.OP5BasalState != "" {
			op5Count++
		}
		if strings.EqualFold(strings.TrimSpace(step.MealSourceConfidence), dbschema.MealSourceAIEstimate) {
			evalHasAIEstimate = true
		}
		if step.AlcoholGrams > 0 {
			evalAlcoholG += step.AlcoholGrams
		}
	}
	if len(evalHistory) > 0 {
		op5CovPct = 100.0 * float64(op5Count) / float64(len(evalHistory))
	}

	ctxHasAIEstimate := false
	ctxAlcoholG := 0.0
	ctxStart := len(contextHistory) - caseStudyContextCarryOverSteps
	if ctxStart < 0 {
		ctxStart = 0
	}
	for _, step := range contextHistory[ctxStart:] {
		if strings.EqualFold(strings.TrimSpace(step.MealSourceConfidence), dbschema.MealSourceAIEstimate) {
			ctxHasAIEstimate = true
		}
		if step.AlcoholGrams > 0 {
			ctxAlcoholG += step.AlcoholGrams
		}
	}

	switch strings.ToLower(strings.TrimSpace(userOverride)) {
	case "incomplete_log":
		return "incomplete_log", "Marked incomplete log", op5CovPct
	case "data_anomaly":
		return "data_anomaly", "Marked data anomaly", op5CovPct
	}
	if boundsExcluded {
		r := strings.TrimSpace(exclusionReason)
		if r == "" {
			r = "Excluded by window bounds"
		}
		return "data_anomaly", r, op5CovPct
	}
	if evalAlcoholG+ctxAlcoholG > stubbington.AlcoholActiveThresholdG {
		if evalAlcoholG > 0 {
			return "ethanol", "Active alcohol (>1g) in evaluation window", op5CovPct
		}
		return "ethanol", "Active alcohol (>1g) in prior 3h window", op5CovPct
	}
	if evalHasAIEstimate || ctxHasAIEstimate {
		if evalHasAIEstimate {
			return "ai_estimate", "Contains AI-estimated meal macros", op5CovPct
		}
		return "ai_estimate", "Active AI-estimated meal in prior 3h window", op5CovPct
	}
	if incoherent {
		r := strings.TrimSpace(incoherentReason)
		if r == "" {
			r = "Incomplete daily carb/bolus log"
		}
		return "incomplete_log", r, op5CovPct
	}
	if expectOP5Telemetry && op5CovPct < 50.0 {
		return "no_op5_telemetry", fmt.Sprintf("OP5 basal telemetry %.0f%% (<50%%)", op5CovPct), op5CovPct
	}
	return "verified", "", op5CovPct
}

type CaseStudyMealEvent struct {
	StepIndex int     `json:"stepIndex"` // index into eval window (0 = start of prediction)
	CarbsG    float64 `json:"carbsG"`
}

type CaseStudyBolusEvent struct {
	StepIndex int     `json:"stepIndex"`
	Units     float64 `json:"units"`
}

// CaseStudyHeartRateSample is one observational heart-rate sample aligned to
// the window's ChartOrigin. StepIndex is the 5-minute index relative to that
// origin (negative indices land in the context/warmup span); BPM is nil when
// the source bucket had no heart rate. Buckets with no sample at all are
// simply absent — gaps are never interpolated, summed, or projected.
type CaseStudyHeartRateSample struct {
	StepIndex int      `json:"stepIndex"`
	BPM       *float64 `json:"bpm"`
}

// CaseStudyFluxUnits documents the normalized rate units of CaseStudyFluxSample.
const CaseStudyFluxUnits = "mg/dL/min"

// CaseStudyFluxSample is one modeled metabolic glucose flux snapshot aligned to
// the window's ChartOrigin (5-minute steps: negative = warmup, >=0 = eval).
// Rates are normalized to mg/dL/min (mg/kg/min divided by plasma VG) for direct
// visual comparison against BG slope (dBG/dt).
type CaseStudyFluxSample struct {
	StepIndex int     `json:"stepIndex"`
	Ra        float64 `json:"ra"`
	Disposal  float64 `json:"disposal"`
	NetEGP    float64 `json:"net_egp"`
}

func roundFlux3(v float64) float64 {
	return math.Round(v*1000.0) / 1000.0
}

func sampleStubbingtonFlux(physModel solver.Model, stepIndex int) (CaseStudyFluxSample, bool) {
	sm, ok := physModel.(*stubbington.StubbingtonModel)
	if !ok || sm == nil {
		return CaseStudyFluxSample{}, false
	}
	d := sm.GetDiagnostics()
	vg := sm.Params.VG
	if vg <= 0 || math.IsNaN(vg) || math.IsInf(vg, 0) {
		vg = stubbington.DefaultVG
	}
	ra := d.Ra / vg
	disposal := (d.Uii + d.Uid) / vg
	netEGP := (d.EGP - d.NHGU) / vg
	if math.IsNaN(ra) || math.IsInf(ra, 0) ||
		math.IsNaN(disposal) || math.IsInf(disposal, 0) ||
		math.IsNaN(netEGP) || math.IsInf(netEGP, 0) {
		return CaseStudyFluxSample{}, false
	}
	return CaseStudyFluxSample{
		StepIndex: stepIndex,
		Ra:        roundFlux3(ra),
		Disposal:  roundFlux3(disposal),
		NetEGP:    roundFlux3(netEGP),
	}, true
}

// heartRateSample is a raw activity_data row loaded for observational HR.
type heartRateSample struct {
	ts  time.Time
	bpm *float64
}

// fetchHeartRateSamples loads activity_data rows in [from, to) that carry
// heart rate or steps, in one shared query so per-window mapping does not
// grow into per-card queries. Heart rate stays nullable; nothing is
// aggregated or interpolated.
func fetchHeartRateSamples(from, to time.Time) []heartRateSample {
	if db == nil || !to.After(from) {
		return nil
	}
	fromStr := from.UTC().Format("2006-01-02 15:04:05")
	toStr := to.UTC().Format("2006-01-02 15:04:05")
	rows, err := db.Query(`SELECT timestamp, heart_rate_bpm FROM activity_data
		WHERE datetime(timestamp) >= datetime(?) AND datetime(timestamp) < datetime(?)
		AND (heart_rate_bpm IS NOT NULL OR steps > 0)
		ORDER BY datetime(timestamp) ASC`, fromStr, toStr)
	if err != nil {
		return nil
	}
	defer rows.Close()
	var samples []heartRateSample
	for rows.Next() {
		var tsStr string
		var bpm sql.NullFloat64
		if err := rows.Scan(&tsStr, &bpm); err != nil {
			continue
		}
		ts, err := parseFlexibleTimestamp(tsStr)
		if err != nil || ts.Before(from) || !ts.Before(to) {
			continue
		}
		s := heartRateSample{ts: ts}
		if bpm.Valid {
			v := bpm.Float64
			s.bpm = &v
		}
		samples = append(samples, s)
	}
	return samples
}

// pinnedHRQueryRange computes the union time range spanned by the pinned
// windows' context+eval spans, so heart rate can be fetched with a single
// bounded query. The range is padded by one 5-minute step on each side so
// nearest-bucket rounding never misses edge samples.
func pinnedHRQueryRange(pinned []PinnedCaseStudy, maxWarmupSteps, maxTailSteps int, nowCap time.Time) (time.Time, time.Time, bool) {
	var from, to time.Time
	for _, cs := range pinned {
		eventTime, err := parseFlexibleTimestamp(cs.EventTimestamp)
		if err != nil || eventTime.IsZero() {
			continue
		}
		evalStartTime := eventTime.UTC().Add(-5 * time.Minute).Truncate(5 * time.Minute)
		spanStart := evalStartTime.Add(-time.Duration(maxWarmupSteps) * 5 * time.Minute)
		spanEnd := evalStartTime.Add(time.Duration(maxTailSteps) * 5 * time.Minute)
		if spanEnd.After(nowCap) {
			spanEnd = nowCap
		}
		if from.IsZero() || spanStart.Before(from) {
			from = spanStart
		}
		if to.IsZero() || spanEnd.After(to) {
			to = spanEnd
		}
	}
	if from.IsZero() || !to.After(from) {
		return time.Time{}, time.Time{}, false
	}
	return from.Add(-5 * time.Minute), to.Add(5 * time.Minute), true
}

// mapHeartRateToWindow maps observational HR samples onto the window's
// stepIndex grid. Indices derive from the explicit chart origin (the UTC
// timestamp of stepIndex 0, honoring the event-at-+5-minute convention);
// context/warmup samples get negative indices. Samples whose nearest index
// falls outside [minStepIndex, maxStepIndex] are dropped — never clamped,
// interpolated, summed, or projected beyond the window. Nulls are preserved.
func mapHeartRateToWindow(samples []heartRateSample, origin time.Time, minStepIndex, maxStepIndex int) []CaseStudyHeartRateSample {
	mapped := make([]CaseStudyHeartRateSample, 0, len(samples))
	for _, s := range samples {
		idx := int(math.Round(s.ts.Sub(origin).Minutes() / 5.0))
		if idx < minStepIndex || idx > maxStepIndex {
			continue
		}
		mapped = append(mapped, CaseStudyHeartRateSample{StepIndex: idx, BPM: s.bpm})
	}
	if len(mapped) == 0 {
		return nil
	}
	return mapped
}

type CaseStudyResponse struct {
	ModelName string            `json:"modelName"`
	CausalISM bool              `json:"causalIsm,omitempty"`
	Windows   []CaseStudyWindow `json:"windows"`
}

func countObservedActuals(actuals []float64) int {
	count := 0
	for _, a := range actuals {
		if a > 0 {
			count++
		}
	}
	return count
}

func toNullableBGs(actuals []float64) []*float64 {
	if len(actuals) == 0 {
		return nil
	}
	out := make([]*float64, len(actuals))
	for i, a := range actuals {
		if a > 0 {
			v := a
			out[i] = &v
		}
	}
	return out
}

func hasExplicitBGFlags(steps []mpc.TimeStep) bool {
	for _, s := range steps {
		if s.HasBG {
			return true
		}
	}
	return false
}

func stepObservedBG(step mpc.TimeStep, hasExplicitFlags bool) float64 {
	if step.BGError <= 0 {
		return 0.0
	}
	if hasExplicitFlags && !step.HasBG {
		return 0.0
	}
	return step.BGError
}

const (
	cgmSensorFloorMgDl   = 40.0
	cgmSensorCeilingMgDl = 400.0
	cgmSensorMaxDisplay  = 401.0
)

// sensorSpacePredictions projects model predictions into the CGM sensor's
// observable range for censored scoring without mutating predictions.
// Right-censored actuals (>= 400) cap scored predictions at actuals[i] so
// predictions above the ceiling incur zero error while under-predictions remain
// fully penalized; left-censored actuals (<= 40) apply the symmetric floor.
func sensorSpacePredictions(predictions, actuals []float64) ([]float64, float64) {
	if len(predictions) == 0 || len(predictions) != len(actuals) {
		return predictions, 0.0
	}
	scored := make([]float64, len(predictions))
	copy(scored, predictions)
	obsCount := 0
	clippedCount := 0
	for i := range actuals {
		a := actuals[i]
		if a <= 0 {
			continue
		}
		obsCount++
		if a >= cgmSensorCeilingMgDl {
			clippedCount++
			if scored[i] > a {
				scored[i] = a
			}
		} else if a <= cgmSensorFloorMgDl {
			clippedCount++
			if scored[i] < a {
				scored[i] = a
			}
		}
	}
	if obsCount == 0 {
		return scored, 0.0
	}
	return scored, 100.0 * float64(clippedCount) / float64(obsCount)
}

// contextStartIsClipped reports whether the latest observed BG in contextHistory
// is saturated at the CGM sensor ceiling (>= 400) or floor (<= 40).
func contextStartIsClipped(contextHistory []mpc.TimeStep) bool {
	hasCtxFlags := hasExplicitBGFlags(contextHistory)
	for i := len(contextHistory) - 1; i >= 0; i-- {
		if obs := stepObservedBG(contextHistory[i], hasCtxFlags); obs > 0 {
			return obs >= cgmSensorCeilingMgDl || obs <= cgmSensorFloorMgDl
		}
	}
	return false
}

func calculateMetrics(predictions []float64, actuals []float64) (float64, float64, float64) {
	if len(predictions) != len(actuals) || len(predictions) == 0 {
		return 0.0, 0.0, 0.0
	}
	var sumAE, sumSE float64
	var sumX, sumY, sumXY, sumX2, sumY2 float64
	obsCount := 0

	for i := range predictions {
		a := actuals[i]
		if a <= 0 {
			continue
		}
		p := predictions[i]
		obsCount++

		err := p - a
		sumAE += math.Abs(err)
		sumSE += err * err

		sumX += p
		sumY += a
		sumXY += p * a
		sumX2 += p * p
		sumY2 += a * a
	}

	if obsCount == 0 {
		return 0.0, 0.0, 0.0
	}

	n := float64(obsCount)
	mae := sumAE / n
	rmse := math.Sqrt(sumSE / n)

	// Pearson Correlation Coefficient (requires at least 2 observed points)
	correlation := 0.0
	if obsCount >= 2 {
		numerator := (n * sumXY) - (sumX * sumY)
		varX := (n * sumX2) - (sumX * sumX)
		varY := (n * sumY2) - (sumY * sumY)
		if varX < 0 {
			varX = 0
		}
		if varY < 0 {
			varY = 0
		}
		denominator := math.Sqrt(varX * varY)
		if denominator > 0 {
			correlation = numerator / denominator
		}
	}

	return mae, rmse, correlation
}

func RunModelCompetition(weight float64, evalHours int) ([]ModelScore, []*float64) {
	// Fetch 48 hours to have plenty of windows to randomly select from
	totalStepsNeeded := (6 + evalHours) * 12
	fullHistory := FetchExtendedHistoryFromDB(48)
	if len(fullHistory) < totalStepsNeeded {
		fullHistory = FetchExtendedHistoryFromDB(6 + evalHours)
	}

	inferAutoBasal := optimizer.InferAutoBasalFromHistory(fullHistory)
	models := []struct {
		Name            string
		ModelType       string
		EnableLSTM      bool
		IsBaseline      bool
		EnableAutoBasal bool
	}{
		{"Hovorka", "hovorka", false, false, false},
		{"Hovorka + LSTM", "hovorka", true, false, false},
		{"UVA/Padova (Dalla Man 2014)", "uva_padova_baseline", false, true, false},
		{"UVA/Padova (Champion)", "uva_padova_legacy", false, false, false},
		{"Stubbington-Padova", "stubbington", false, false, inferAutoBasal},
		{"Stubbington-Padova + LSTM", "stubbington", true, false, inferAutoBasal},
	}

	var finalScores []ModelScore
	for _, mConfig := range models {
		finalScores = append(finalScores, ModelScore{Name: mConfig.Name})
	}

	var recentActualBGs []*float64

	// If we don't even have enough for one window, return early
	if len(fullHistory) < totalStepsNeeded {
		log.Println("Not enough history for competition, using padded/dummy data")
		return finalScores, recentActualBGs
	}

	// We will select 5 windows: the most recent one, and 4 random ones
	var startIndices []int

	// Add the most recent window
	recentStartIdx := len(fullHistory) - totalStepsNeeded
	startIndices = append(startIndices, recentStartIdx)

	// Pick up to 4 random windows if we have enough history
	maxStartIdx := len(fullHistory) - totalStepsNeeded
	if maxStartIdx > 0 {
		importRand := false
		for i := 0; i < 4; i++ {
			// To avoid importing math/rand explicitly here if not already imported,
			// we can pseudo-randomly pick based on timestamp or just evenly space them.
			// Actually, let's evenly space them over the available history for stability,
			// instead of true random which makes the UI jitter constantly.
			importRand = true
		}
		if importRand {
			stepSize := maxStartIdx / 4
			if stepSize > 0 {
				for i := 0; i < 4; i++ {
					startIndices = append(startIndices, i*stepSize)
				}
			}
		}
	}

	// For each model, evaluate over all selected windows and average the scores
	for mIdx, mConfig := range models {
		var sumMAE, sumRMSE, sumCorr, sumBlended, sumClarkeA float64
		var sumCGEGAAcc, sumCGEGABenign float64
		var sumCGEGAHypo, sumCGEGAEu, sumCGEGAHyper float64
		var hypoWindows, euWindows, hyperWindows int
		validWindows := 0

		for _, startIdx := range startIndices {
			contextHistory := fullHistory[startIdx : startIdx+72]
			evalHistory := fullHistory[startIdx+72 : startIdx+totalStepsNeeded]

			predictions, actuals := evaluateSingleWindow(mConfig, weight, contextHistory, evalHistory)

			if startIdx == recentStartIdx {
				recentActualBGs = toNullableBGs(actuals)
				finalScores[mIdx].Predictions = predictions
			}

			scoredPreds, _ := sensorSpacePredictions(predictions, actuals)
			mae, rmse, correlation := calculateMetrics(scoredPreds, actuals)
			if countObservedActuals(actuals) > 0 {
				// Clarke Error Grid Analysis (P-EGA)
				zoneAPercent, avgPenalty, _ := ClarkeEGA(scoredPreds, actuals)

				// CG-EGA: Combined Point + Rate accuracy (Kovatchev 2004)
				// Uses 5-minute intervals matching our CGM sampling rate
				cgegaScores := CGEGA(scoredPreds, actuals, 5.0)

				// BlendedScore now uses CG-EGA Overall Accurate% (higher = better)
				// This replaces the old -avgPenalty which was a Clarke-only metric.
				blendedScore := cgegaScores.OverallAccurate
				_ = avgPenalty // retained for backward compatibility in ClarkeZoneA
				sumMAE += mae
				sumRMSE += rmse
				sumCorr += correlation
				sumBlended += blendedScore
				sumClarkeA += zoneAPercent
				sumCGEGAAcc += cgegaScores.OverallAccurate
				sumCGEGABenign += cgegaScores.OverallBenign

				if cgegaScores.HypoTotal > 0 {
					sumCGEGAHypo += cgegaScores.HypoAccurate
					hypoWindows++
				}
				if cgegaScores.EuTotal > 0 {
					sumCGEGAEu += cgegaScores.EuAccurate
					euWindows++
				}
				if cgegaScores.HyperTotal > 0 {
					sumCGEGAHyper += cgegaScores.HyperAccurate
					hyperWindows++
				}

				validWindows++
			}
		}

		if validWindows > 0 {
			n := float64(validWindows)
			finalScores[mIdx].MAE = sumMAE / n
			finalScores[mIdx].RMSE = sumRMSE / n
			finalScores[mIdx].Correlation = sumCorr / n
			finalScores[mIdx].BlendedScore = sumBlended / n
			finalScores[mIdx].ClarkeZoneA = sumClarkeA / n
			finalScores[mIdx].CGEGAAccurate = sumCGEGAAcc / n
			finalScores[mIdx].CGEGABenign = sumCGEGABenign / n
			if hypoWindows > 0 {
				finalScores[mIdx].CGEGAHypoAcc = sumCGEGAHypo / float64(hypoWindows)
			}
			if euWindows > 0 {
				finalScores[mIdx].CGEGAEuAcc = sumCGEGAEu / float64(euWindows)
			}
			if hyperWindows > 0 {
				finalScores[mIdx].CGEGAHyperAcc = sumCGEGAHyper / float64(hyperWindows)
			}
		}
	}

	return finalScores, recentActualBGs
}

func ageHoursAt(changes []time.Time, t time.Time, maxHours float64) float64 {
	if maxHours <= 0 || t.IsZero() || len(changes) == 0 {
		return 0.0
	}
	for i := len(changes) - 1; i >= 0; i-- {
		if !changes[i].After(t) {
			hrs := t.Sub(changes[i]).Hours()
			// Ignore stale logs older than 14 days so missing historical logs don't trigger false wear penalties.
			if hrs > 14.0*24.0 {
				return 0.0
			}
			if hrs > maxHours {
				return maxHours
			}
			return hrs
		}
	}
	return 0.0
}

// integrateStepWithExtendedWave advances physModel by 5 minutes (5 × 1 min RK4),
// delivering any active extended-wave bolus (step.ExtendedInsulinUHr) via
// AddInsulin so extended boluses never pollute BasalRateUHr, ComputeBasalDepotPmol,
// IOB, or MITL.
func integrateStepWithExtendedWave(physModel solver.Model, step mpc.TimeStep) {
	sm, isStub := physModel.(*stubbington.StubbingtonModel)
	dt := 1.0
	for t := 0.0; t < 5.0; t += dt {
		if step.ExtendedInsulinUHr > 0 {
			physModel.AddInsulin(step.ExtendedInsulinUHr / 60.0)
		}
		newState := solver.Integrate(t, physModel.GetStateVector(), dt, physModel.Equations)
		physModel.SetStateVector(newState)
		if isStub {
			sm.AdvanceForcingClocks(dt)
		}
	}
}

// observedBGAndSlope15m returns the observed CGM/BG reading at idx (falling back
// to the most recent reading within 30 minutes) and its backward 15m slope
// (mg/dL/min, scanning back 3..6 steps and falling back to 1..2 steps).
func observedBGAndSlope15m(steps []mpc.TimeStep, idx int, hasFlags bool) (float64, float64) {
	cur := stepObservedBG(steps[idx], hasFlags)
	if cur <= 0 {
		for j := idx - 1; j >= 0 && idx-j <= 6; j-- {
			if o := stepObservedBG(steps[j], hasFlags); o > 0 {
				cur = o
				break
			}
		}
	}
	if cur <= 0 {
		return 0, 0
	}
	slope := 0.0
	for back := 3; back <= 6; back++ {
		if idx-back < 0 {
			break
		}
		if prev := stepObservedBG(steps[idx-back], hasFlags); prev > 0 {
			slope = (cur - prev) / (float64(back) * 5.0)
			return cur, slope
		}
	}
	for back := 1; back <= 2; back++ {
		if idx-back < 0 {
			break
		}
		if prev := stepObservedBG(steps[idx-back], hasFlags); prev > 0 {
			slope = (cur - prev) / (float64(back) * 5.0)
			return cur, slope
		}
	}
	return cur, 0
}

func evaluateSingleWindow(mConfig struct {
	Name            string
	ModelType       string
	EnableLSTM      bool
	IsBaseline      bool
	EnableAutoBasal bool
}, weight float64, contextHistory []mpc.TimeStep, evalHistory []mpc.TimeStep) ([]float64, []float64) {
	preds, actuals, _ := evaluateSingleWindowWithFluxes(mConfig, weight, contextHistory, evalHistory)
	return preds, actuals
}

func evaluateSingleWindowWithFluxes(mConfig struct {
	Name            string
	ModelType       string
	EnableLSTM      bool
	IsBaseline      bool
	EnableAutoBasal bool
}, weight float64, contextHistory []mpc.TimeStep, evalHistory []mpc.TimeStep) ([]float64, []float64, []CaseStudyFluxSample) {
	return evaluateSingleWindowWithParamsAndFluxes(mConfig, weight, nil, contextHistory, evalHistory)
}

func evaluateSingleWindowWithParamsAndFluxes(mConfig struct {
	Name            string
	ModelType       string
	EnableLSTM      bool
	IsBaseline      bool
	EnableAutoBasal bool
}, weight float64, paramsOverride []float64, contextHistory []mpc.TimeStep, evalHistory []mpc.TimeStep) ([]float64, []float64, []CaseStudyFluxSample) {
	fluxes := make([]CaseStudyFluxSample, 0, len(contextHistory)+len(evalHistory))
	hasCtxFlags := hasExplicitBGFlags(contextHistory)
	hasEvalFlags := hasExplicitBGFlags(evalHistory)

	startingBG := 110.0
	for _, step := range contextHistory {
		if obs := stepObservedBG(step, hasCtxFlags); obs > 0 {
			startingBG = obs
			break
		}
	}

	var windowStart, windowEnd time.Time
	if len(contextHistory) > 0 {
		windowStart, _ = time.Parse(time.RFC3339, contextHistory[0].Timestamp)
	}
	if len(evalHistory) > 0 {
		if tEnd, err := time.Parse(time.RFC3339, evalHistory[len(evalHistory)-1].Timestamp); err == nil {
			windowEnd = tEnd.Add(5 * time.Minute)
		}
	}

	var rawMedDoses []MedicationDose
	if !windowStart.IsZero() && !windowEnd.IsZero() {
		rawMedDoses, _ = GetMedicationDosesInRange(windowStart.Add(-48*time.Hour), windowEnd)
	} else {
		rawMedDoses, _ = GetRecentMedicationDoses(72)
	}
	optMedDoses := make([]optimizer.MedicationDose, 0, len(rawMedDoses))
	doseTimes := make([]time.Time, 0, len(rawMedDoses))
	for _, md := range rawMedDoses {
		optMedDoses = append(optMedDoses, optimizer.MedicationDose{
			ID:         md.ID,
			Timestamp:  md.Timestamp,
			Medication: md.Medication,
			DoseMg:     md.DoseMg,
			Notes:      md.Notes,
		})
		if dt, err := parseFlexibleTimestamp(md.Timestamp); err == nil {
			doseTimes = append(doseTimes, dt)
		}
	}
	var siteChanges, sensorChanges []time.Time
	if !windowEnd.IsZero() {
		siteChanges, _ = GetSiteChangeTimesUpTo(windowEnd)
		sensorChanges, _ = GetSensorChangeTimesUpTo(windowEnd)
	}

	var physModel solver.Model
	if mConfig.ModelType == "stubbington" {
		basalRate := contextHistory[0].BasalRateUHr
		initialTimeSinceMeal := contextHistory[0].TimeSinceMeal

		trueFastingAnchor := 110.0
		stubModel := stubbington.NewStubbingtonModel(weight, trueFastingAnchor, basalRate, initialTimeSinceMeal)
		tuneParams := paramsOverride
		if len(tuneParams) == 0 {
			tuneParams = FetchChampionParameters()
		}
		stubModel.ApplyTuning(tuneParams)
		stubModel.EnableAutoBasal = mConfig.EnableAutoBasal
		configureAutoBasalModelAt(stubModel, getDB(), windowStart)
		// Site cap from the active profile (0 disables site tracking for MDI,
		// step 2.10); sensor cap is a sensor property (plan step 3.6).
		stubModel.SiteAgeHours = ageHoursAt(siteChanges, windowStart, ActiveDevicesAt(windowStart).Pump.SiteLifeHours)
		stubModel.SensorAgeHours = ageHoursAt(sensorChanges, windowStart, trackedSensorAgeCapHours(ActiveDevicesAt(windowStart).Sensor))
		if !windowStart.IsZero() {
			stubModel.SetTrailing72hBG(QueryTrailingMeanBG(getDB(), windowStart, 72*time.Hour, 12))
		}
		stubModel.InjectBG(startingBG)
		if !windowStart.IsZero() && len(optMedDoses) > 0 {
			optimizer.PreseedStimulantPKState(stubModel, windowStart, optMedDoses)
		}
		if !windowStart.IsZero() {
			priorCaff := QueryCaffeineDosesInRange(getDB(), windowStart.Add(-time.Duration(stubbington.CaffeineWindowMin)*time.Minute), windowStart)
			for _, cd := range priorCaff {
				elapsedMin := windowStart.Sub(cd.ts).Minutes()
				if elapsedMin >= 0 && elapsedMin <= stubbington.CaffeineWindowMin {
					stubModel.AddCaffeineDoseAtOffset(elapsedMin, cd.mg)
				}
			}
			priorAlc := QueryAlcoholDosesInRange(getDB(), windowStart.Add(-time.Duration(stubbington.AlcoholWindowMin)*time.Minute), windowStart)
			for _, ad := range priorAlc {
				elapsedMin := windowStart.Sub(ad.ts).Minutes()
				if elapsedMin >= 0 && elapsedMin <= stubbington.AlcoholWindowMin {
					stubModel.AddAlcoholDoseAtOffset(elapsedMin, ad.grams)
				}
			}
		}

		physModel = stubModel
	} else if mConfig.ModelType == "uva_padova_legacy" {
		basalRate := contextHistory[0].BasalRateUHr
		initialTimeSinceMeal := contextHistory[0].TimeSinceMeal

		trueFastingAnchor := 110.0
		uvaModel := model.NewUvaPadovaModel(weight, trueFastingAnchor, basalRate, initialTimeSinceMeal)
		uvaModel.ApplyTuning(FetchChampionParameters())
		uvaModel.InjectBG(startingBG)

		physModel = uvaModel
	} else if mConfig.ModelType == "uva_padova" || mConfig.ModelType == "uva_padova_baseline" {
		basalRate := contextHistory[0].BasalRateUHr
		initialTimeSinceMeal := contextHistory[0].TimeSinceMeal

		trueFastingAnchor := 110.0
		// Use published Dalla Man 2014 parameters — NO champion tuning
		baselineModel := model.NewBaselineUvaPadovaModel(weight, trueFastingAnchor, basalRate, initialTimeSinceMeal)
		baselineModel.InjectBG(startingBG)

		physModel = baselineModel
	} else {
		trueFastingAnchor := 110.0
		physModel = model.NewHovorkaModel(weight, trueFastingAnchor/18.0182, 10.0)
		physModel.InjectBG(startingBG)
	}

	// 1. Charge compartments using context
	var recentBGs []float64
	medDoseIdx := 0
	if !windowStart.IsZero() {
		for medDoseIdx < len(rawMedDoses) {
			if dt, err := parseFlexibleTimestamp(rawMedDoses[medDoseIdx].Timestamp); err != nil || dt.Before(windowStart) {
				medDoseIdx++
				continue
			}
			break
		}
	}
	injectDosesAtStep := func(stepTime time.Time) {
		if stepTime.IsZero() {
			return
		}
		sm, ok := physModel.(*stubbington.StubbingtonModel)
		if !ok {
			return
		}
		sm.SiteAgeHours = ageHoursAt(siteChanges, stepTime, ActiveDevicesAt(stepTime).Pump.SiteLifeHours)
		sm.SensorAgeHours = ageHoursAt(sensorChanges, stepTime, trackedSensorAgeCapHours(ActiveDevicesAt(stepTime).Sensor))
		stepEnd := stepTime.Add(5 * time.Minute)
		for medDoseIdx < len(rawMedDoses) {
			dt, err := parseFlexibleTimestamp(rawMedDoses[medDoseIdx].Timestamp)
			if err != nil || dt.Before(stepTime) {
				medDoseIdx++
				continue
			}
			if dt.Before(stepEnd) {
				sm.AddStimulantDose(rawMedDoses[medDoseIdx].DoseMg, rawMedDoses[medDoseIdx].Medication == "adderall_xr")
				medDoseIdx++
			} else {
				break
			}
		}
	}
	localLoc := defaultResidualLocation()
	var sleepSessions []SleepSession
	if !windowStart.IsZero() && !windowEnd.IsZero() {
		sleepSessions = QuerySleepSessionsForReplay(getDB(), windowStart, windowEnd)
	}
	applyForcingStep := func(stepTime time.Time, step mpc.TimeStep) {
		sm, ok := physModel.(*stubbington.StubbingtonModel)
		if !ok {
			return
		}
		if !stepTime.IsZero() {
			if wakeTS := ResolveDailyWakeTimeFromSessions(sleepSessions, stepTime, localLoc); wakeTS != nil {
				sm.SetMinutesSinceWake(stepTime.Sub(*wakeTS).Minutes())
			} else {
				sm.ClearWakeTime()
			}
		}
		if step.CaffeineMg > 0 {
			sm.AddCaffeineDose(step.CaffeineMg)
		}
		if step.AlcoholGrams > 0 {
			sm.AddAlcoholDose(step.AlcoholGrams)
		}
	}

	lstmContextFull := make([]mpc.TimeStep, len(contextHistory))
	copy(lstmContextFull, contextHistory)
	var hrGuard stubbington.HRSpikeGuard

	for idx, step := range contextHistory {
		physModel.SetBasalRate(step.BasalRateUHr)
		if sm, ok := physModel.(*stubbington.StubbingtonModel); ok {
			if mConfig.EnableAutoBasal {
				obsBG, obsSlope := observedBGAndSlope15m(contextHistory, idx, hasCtxFlags)
				if obsBG > 0 {
					// W1 causal warmup: drive AutoBasal from observed CGM BG + 15m slope
					// rather than drifted open-loop predicted BG so t=0 inherits realistic
					// basal IOB momentum without future leakage.
					sm.AutoBasalUpsideCapMult = stubbington.DefaultRolloutAutoBasalCapMult
					rate := sm.ObservedBGAutoBasalRate(obsBG, obsSlope, step.OP5BasalState)
					sm.EnableAutoBasal = false
					sm.OP5StateOverride = ""
					sm.SetBasalRate(rate)
				} else {
					sm.EnableAutoBasal = true
					sm.OP5StateOverride = step.OP5BasalState
				}
			} else {
				sm.EnableAutoBasal = false
				sm.OP5StateOverride = step.OP5BasalState
			}
		}
		physModel.SetTimeSinceMeal(step.TimeSinceMeal)

		// Propagate local wall-clock hour for circadian modifiers
		var stepTime time.Time
		if ts, err := time.Parse(time.RFC3339, step.Timestamp); err == nil {
			stepTime = ts
			localTS := ts.In(localLoc)
			wallHour := float64(localTS.Hour()) + float64(localTS.Minute())/60.0
			physModel.SetWallClockHour(wallHour)
		}
		injectDosesAtStep(stepTime)
		applyForcingStep(stepTime, step)

		// Propagate exercise intensity from step count and causal HR excess
		// Normalization: 120 steps/min = brisk walking = 1.0 activity level
		activityLevel := hrGuard.EffectiveActivityLevel(step.StepRate, step.HeartRateBPM, step.RestingHRBPM)
		physModel.SetActivityLevel(activityLevel)

		if step.CarbsG > 0 || step.FatG > 0 || step.ProteinG > 0 {
			if sm, ok := physModel.(*stubbington.StubbingtonModel); ok {
				if step.HasMealFructoseShare {
					sm.SetNextMealFructoseShare(step.MealFructoseShare)
				}
				sm.AddMealWithViscosity(step.CarbsG, step.SugarsG, step.FatG, step.ProteinG, step.FiberG, step.GlycemicIndex, step.MealViscosity, step.MealMatrixSource)
			} else {
				physModel.AddMeal(step.CarbsG, step.SugarsG, step.FatG, step.ProteinG, step.FiberG, step.GlycemicIndex)
			}
		}
		if step.ActiveInsulin > 0 {
			physModel.AddInsulin(step.ActiveInsulin)
		}

		// Train Liver (Kalman Filter), no teleportation
		if obsBG := stepObservedBG(step, hasCtxFlags); obsBG > 0 {
			recentBGs = append(recentBGs, obsBG)
			if len(recentBGs) > 6 {
				recentBGs = recentBGs[1:]
			}
			if mm, ok := physModel.(solver.MetabolicModel); ok {
				mm.AdaptEGPFromBGs(recentBGs, step.TimeSinceMeal)
			}
		}

		if sm, ok := physModel.(*stubbington.StubbingtonModel); ok {
			endo := sm.Endocrine.GetCurrentOutputs(sm.State)
			lstmContextFull[idx].SympSigma = endo.SympTone
			lstmContextFull[idx].SympTolerance = sm.State[stubbington.StateSympTolerance]
		}
		lstmContextFull[idx].HoursSinceDose = mpc.HoursSinceLastDose(stepTime, doseTimes)
		if obsBG := stepObservedBG(step, hasCtxFlags); obsBG > 0 {
			resid := obsBG - physModel.GetBG()
			if resid > 250.0 {
				resid = 250.0
			} else if resid < -250.0 {
				resid = -250.0
			}
			lstmContextFull[idx].BGError = resid
		} else {
			lstmContextFull[idx].BGError = 0.0
		}

		integrateStepWithExtendedWave(physModel, step)
		if fx, ok := sampleStubbingtonFlux(physModel, idx-len(contextHistory)); ok {
			fluxes = append(fluxes, fx)
		}
	}

	// 2. Force match to the latest observed actual BG at the start of evaluation window.
	// In sparse fingerstick mode, contextHistory[len-1] may be empty (0), so scan backward
	// for the most recent measured observation and compute slope only if a prior point
	// exists within 60 minutes (12 steps).
	lastObsIdx := -1
	latestContextBG := 0.0
	for i := len(contextHistory) - 1; i >= 0; i-- {
		if obs := stepObservedBG(contextHistory[i], hasCtxFlags); obs > 0 {
			lastObsIdx = i
			latestContextBG = obs
			break
		}
	}
	if lastObsIdx >= 0 && latestContextBG > 0 {
		// One-sided anchoring for CGM-saturated starts: never drag a higher
		// warmup state down to 401 (or a lower state up to 40).
		if latestContextBG >= cgmSensorCeilingMgDl {
			target := math.Max(latestContextBG, cgmSensorMaxDisplay)
			if physModel.GetBG() < target {
				if mm, ok := physModel.(solver.MetabolicModel); ok {
					mm.InjectBGWithRate(target, 0.0)
				} else {
					physModel.InjectBG(target)
				}
			}
		} else if latestContextBG <= cgmSensorFloorMgDl {
			if physModel.GetBG() > cgmSensorFloorMgDl {
				if mm, ok := physModel.(solver.MetabolicModel); ok {
					mm.InjectBGWithRate(cgmSensorFloorMgDl, 0.0)
				} else {
					physModel.InjectBG(cgmSensorFloorMgDl)
				}
			}
		} else {
			bgRateMgDlMin := 0.0
			for i := lastObsIdx - 1; i >= 0 && lastObsIdx-i <= 12; i-- {
				if prevObs := stepObservedBG(contextHistory[i], hasCtxFlags); prevObs > 0 {
					dtMin := float64(lastObsIdx-i) * 5.0
					if dtMin > 0 {
						bgRateMgDlMin = (latestContextBG - prevObs) / dtMin
					}
					break
				}
			}
			if mm, ok := physModel.(solver.MetabolicModel); ok {
				mm.InjectBGWithRate(latestContextBG, bgRateMgDlMin)
			} else {
				physModel.InjectBG(latestContextBG)
			}
		}
	}

	// Reset the EGP offset from burn-in. The liver adaptation during context may have
	// set a positive or negative offset (e.g., dawn phenomenon trend), and that bias
	// would carry into the entire eval window causing systematic drift.
	if mm, ok := physModel.(solver.MetabolicModel); ok {
		mm.SetEGPOffset(0.0)
	}
	if sm, ok := physModel.(*stubbington.StubbingtonModel); ok {
		sm.EnableAutoBasal = mConfig.EnableAutoBasal
		sm.AutoBasalUpsideCapMult = stubbington.DefaultRolloutAutoBasalCapMult
		sm.OP5StateOverride = ""
	}

	// 3. Run evaluation window — pure open-loop physics.
	// EGP adaptation is intentionally NOT used here. During eval, live EGP adaptation
	// was acting as a smoothing filter (reading reality and adjusting the liver to match),
	// which suppressed peaks and valleys. The liver state from burn-in is sufficient.
	var predictions []float64
	var actuals []float64
	for evalIdx, step := range evalHistory {
		physModel.SetBasalRate(step.BasalRateUHr)
		if sm, ok := physModel.(*stubbington.StubbingtonModel); ok {
			// Blind forward evaluation runs free SmartAdjust rather than leaking
			// future historical OP5 suspend/max states, EXCEPT during verified
			// interior Manual Mode windows (e.g. extended-bolus or user-selected
			// Manual Mode) where AutoBasal was explicitly off. Unsynced tails past
			// MAX(op5_basal_states.end_ts) stay "" and keep blind SmartAdjust.
			sm.OP5StateOverride = ""
			if step.OP5BasalState == "manual" {
				sm.EnableAutoBasal = false
			} else {
				sm.EnableAutoBasal = mConfig.EnableAutoBasal
			}
		}
		physModel.SetTimeSinceMeal(step.TimeSinceMeal)

		// Propagate local wall-clock hour and replay historical stimulant/site age
		var stepTime time.Time
		if ts, err := time.Parse(time.RFC3339, step.Timestamp); err == nil {
			stepTime = ts
			localTS := ts.In(localLoc)
			wallHour := float64(localTS.Hour()) + float64(localTS.Minute())/60.0
			physModel.SetWallClockHour(wallHour)
		}
		injectDosesAtStep(stepTime)
		applyForcingStep(stepTime, step)

		// Propagate exercise intensity from step count and causal HR excess
		activityLevel := hrGuard.EffectiveActivityLevel(step.StepRate, step.HeartRateBPM, step.RestingHRBPM)
		physModel.SetActivityLevel(activityLevel)

		// Apply actual inputs as they happened
		if step.CarbsG > 0 || step.FatG > 0 || step.ProteinG > 0 {
			if sm, ok := physModel.(*stubbington.StubbingtonModel); ok {
				if step.HasMealFructoseShare {
					sm.SetNextMealFructoseShare(step.MealFructoseShare)
				}
				sm.AddMealWithViscosity(step.CarbsG, step.SugarsG, step.FatG, step.ProteinG, step.FiberG, step.GlycemicIndex, step.MealViscosity, step.MealMatrixSource)
			} else {
				physModel.AddMeal(step.CarbsG, step.SugarsG, step.FatG, step.ProteinG, step.FiberG, step.GlycemicIndex)
			}
		}
		if step.ActiveInsulin > 0 {
			physModel.AddInsulin(step.ActiveInsulin)
		}

		integrateStepWithExtendedWave(physModel, step)
		if fx, ok := sampleStubbingtonFlux(physModel, evalIdx); ok {
			fluxes = append(fluxes, fx)
		}

		predictions = append(predictions, physModel.GetBG())
		actuals = append(actuals, stepObservedBG(step, hasEvalFlags))
	}

	// 4. Apply LSTM residuals if enabled
	if mConfig.EnableLSTM {
		lstmContext := lstmContextFull
		if len(lstmContextFull) > 24 {
			lstmContext = lstmContextFull[len(lstmContextFull)-24:]
		}

		residuals := mpc.FetchResiduals(lstmContext, len(evalHistory))
		if len(residuals) > 0 {
			lastResidual := 0.0
			for i := range predictions {
				if i < len(residuals) {
					lastResidual = residuals[i]
					predictions[i] += lastResidual
				} else {
					lastResidual *= 0.95
					predictions[i] += lastResidual
				}
			}
		}
	}

	return predictions, actuals, fluxes
}

func handleLeaderboard(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	weight := GetPatientWeightKg()

	evalHoursStr := r.URL.Query().Get("hours")
	evalHours := 6
	if evalHoursStr != "" {
		if parsed, err := strconv.Atoi(evalHoursStr); err == nil && parsed > 0 {
			evalHours = parsed
		}
	}

	scores, actualBGs := RunModelCompetition(weight, evalHours)

	w.Header().Set("Content-Type", "application/json")
	err := json.NewEncoder(w).Encode(LeaderboardResponse{
		ActualBGs: actualBGs,
		Scores:    scores,
	})
	if err != nil {
		log.Printf("Error encoding leaderboard response: %v", err)
	}
}

func handleCaseStudies(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		handleGetCaseStudies(w, r)
	case http.MethodPost:
		handleSaveCaseStudy(w, r)
	case http.MethodDelete:
		handleDeleteCaseStudy(w, r)
	default:
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
	}
}

// computeCausalRollingISMForPinned runs a strictly causal segment-clustered
// EnKF over the spans covering evalStarts (with 48h burn-in per cluster,
// splitting whenever consecutive events are >72h apart). RollingISM() is
// recorded BEFORE PredictStep/AssimilateObservation at each timestamp so
// rollMap[t0] depends strictly on observations prior to t0 (t0⁻).
func computeCausalRollingISMForPinned(
	conn *sql.DB,
	evalStarts []time.Time,
	weight float64,
	champ []float64,
	nowCap time.Time,
) map[int64]float64 {
	rollMap := make(map[int64]float64, len(evalStarts))
	if conn == nil || len(evalStarts) == 0 || len(champ) == 0 {
		return rollMap
	}

	sorted := make([]time.Time, 0, len(evalStarts))
	seen := make(map[int64]bool, len(evalStarts))
	for _, ts := range evalStarts {
		u := ts.UTC().Truncate(5 * time.Minute)
		k := u.Unix()
		if seen[k] {
			continue
		}
		seen[k] = true
		sorted = append(sorted, u)
	}
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].Before(sorted[j]) })

	type segment struct {
		start time.Time
		end   time.Time
	}
	const maxGap = 72 * time.Hour
	const burnIn = 48 * time.Hour

	var segs []segment
	cur := segment{start: sorted[0], end: sorted[0]}
	for _, ts := range sorted[1:] {
		if ts.Sub(cur.end) > maxGap {
			segs = append(segs, cur)
			cur = segment{start: ts, end: ts}
		} else {
			cur.end = ts
		}
	}
	segs = append(segs, cur)

	uSettings := getUserSettingsFromConn(conn)
	fallbackBasal := GetCurrentBasalRateUHr()

	for _, seg := range segs {
		burnStart := seg.start.Add(-burnIn).Truncate(5 * time.Minute)
		segEnd := seg.end.Add(5 * time.Minute)
		if !nowCap.IsZero() && segEnd.After(nowCap) {
			segEnd = nowCap
		}
		totalSteps := int(math.Round(segEnd.Sub(burnStart).Minutes() / 5.0))
		if totalSteps <= 0 {
			continue
		}

		rawSteps := spreadMealMacros(FetchHistoryIntervals(burnStart, totalSteps))
		if len(rawSteps) == 0 {
			continue
		}

		startBG := 110.0
		for _, st := range rawSteps {
			if st.HasBG && st.BGError > 0 {
				startBG = st.BGError
				break
			}
		}
		initBasal := rawSteps[0].BasalRateUHr
		if initBasal <= 0 {
			initBasal = fallbackBasal
		}

		enkf := filter.NewEnKF(weight, initBasal, rawSteps[0].TimeSinceMeal, startBG, champ, true)
		enkf.SetAutoBasalConfig(ComputeRollingAdaptiveBasalUHrAt(conn, burnStart, initBasal), uSettings.MaxAutoBasalRate, uSettings.TargetBG)
		g72 := QueryTrailingMeanBG(conn, burnStart, 72*time.Hour, 12)
		if g72 <= 0 {
			g72 = startBG
		}
		enkf.SetTrailing72hBG(g72)

		rawMeds, _ := GetMedicationDosesInRange(burnStart.Add(-48*time.Hour), segEnd)
		optMeds := make([]optimizer.MedicationDose, 0, len(rawMeds))
		for _, md := range rawMeds {
			optMeds = append(optMeds, optimizer.MedicationDose{
				ID:         md.ID,
				Timestamp:  md.Timestamp,
				Medication: md.Medication,
				DoseMg:     md.DoseMg,
				Notes:      md.Notes,
			})
		}
		if len(optMeds) > 0 {
			for _, sm := range enkf.Models {
				optimizer.PreseedStimulantPKState(sm, burnStart, optMeds)
			}
		}
		for _, cd := range QueryCaffeineDosesInRange(conn, burnStart.Add(-time.Duration(stubbington.CaffeineWindowMin)*time.Minute), burnStart) {
			if el := burnStart.Sub(cd.ts).Minutes(); el >= 0 && el <= stubbington.CaffeineWindowMin {
				enkf.AddCaffeineDoseAtOffset(el, cd.mg)
			}
		}
		for _, ad := range QueryAlcoholDosesInRange(conn, burnStart.Add(-time.Duration(stubbington.AlcoholWindowMin)*time.Minute), burnStart) {
			if el := burnStart.Sub(ad.ts).Minutes(); el >= 0 && el <= stubbington.AlcoholWindowMin {
				enkf.AddAlcoholDoseAtOffset(el, ad.grams)
			}
		}

		siteTimes, _ := GetSiteChangeTimesUpTo(segEnd)
		sensorTimes, _ := GetSensorChangeTimesUpTo(segEnd)
		siteIdx := 0
		for siteIdx < len(siteTimes) && !siteTimes[siteIdx].After(burnStart) {
			siteIdx++
		}
		medIdx := 0
		for medIdx < len(optMeds) {
			if dt, err := parseFlexibleTimestamp(optMeds[medIdx].Timestamp); err != nil || dt.Before(burnStart) {
				medIdx++
				continue
			}
			break
		}

		var hrGuard stubbington.HRSpikeGuard
		for _, st := range rawSteps {
			ts, err := parseFlexibleTimestamp(st.Timestamp)
			if err != nil {
				continue
			}
			ts = ts.UTC()
			tsEnd := ts.Add(5 * time.Minute)
			// Strictly causal: capture RollingISM(t⁻) before advancing/assimilating step t.
			rollMap[ts.Truncate(5*time.Minute).Unix()] = enkf.RollingISM()

			enkf.SetAges(
				ageHoursAt(siteTimes, ts, ActiveDevicesAt(ts).Pump.SiteLifeHours),
				ageHoursAt(sensorTimes, ts, trackedSensorAgeCapHours(ActiveDevicesAt(ts).Sensor)),
			)
			for siteIdx < len(siteTimes) && siteTimes[siteIdx].Before(tsEnd) {
				if !siteTimes[siteIdx].Before(ts) {
					enkf.HandleSiteChange()
				}
				siteIdx++
			}
			for medIdx < len(optMeds) {
				dt, err := parseFlexibleTimestamp(optMeds[medIdx].Timestamp)
				if err != nil || dt.Before(ts) {
					medIdx++
					continue
				}
				if dt.Before(tsEnd) {
					enkf.AddStimulantDose(optMeds[medIdx].DoseMg, optMeds[medIdx].Medication == "adderall_xr")
					medIdx++
				} else {
					break
				}
			}
			enkf.PredictStep(st, ts, hrGuard.EffectiveActivityLevel(st.StepRate, st.HeartRateBPM, st.RestingHRBPM))
			if st.HasBG && st.BGError > 0 {
				enkf.AssimilateObservationWithContext(
					st.BGError,
					normalizeBacktestBGSource(st.BGSource, "cgm"),
					filter.ObservationContext{ObsTime: tsEnd},
				)
			}
		}
	}

	return rollMap
}

func handleGetCaseStudies(w http.ResponseWriter, r *http.Request) {
	weight := GetPatientWeightKg()
	clinicalICR := GetUserSettings().ICR
	autoBasal := r.URL.Query().Get("auto_basal") == "true"
	causalISM := r.URL.Query().Get("causal_ism") == "true"
	windowMode := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("window_mode")))

	modelLabel := "Stubbington-Padova (Open-Loop)"
	if autoBasal {
		modelLabel = "Stubbington-Padova (Auto-Basal Sim)"
	}
	if causalISM {
		modelLabel += " · Causal ISM"
	}

	pinned := FetchCaseStudies()
	if len(pinned) == 0 {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(CaseStudyResponse{
			ModelName: modelLabel,
			CausalISM: causalISM,
			Windows:   []CaseStudyWindow{},
		})
		return
	}

	champ := FetchChampionParameters()
	var winCfg optimizer.DynamicWindowConfig
	var maxWarmupSteps, maxTailSteps int
	if windowMode == "fixed" {
		winCfg = optimizer.FixedWindowConfig()
		maxWarmupSteps = optimizer.LegacyFixedContextSteps
		maxTailSteps = optimizer.LegacyFixedEvalSteps
	} else {
		winCfg = optimizer.DefaultDynamicWindowConfig()
		winCfg.WeightKg = weight
		winCfg.ModelParams = champ
		winCfg.AutoBasal = autoBasal
		maxWarmupSteps = optimizer.MaxWarmupSteps
		maxTailSteps = optimizer.MaxTailSteps
	}

	exclusions, _ := GetExclusionWindows(nil, nil)
	optExclusions := toOptimizerExclusions(exclusions)

	mConfig := struct {
		Name            string
		ModelType       string
		EnableLSTM      bool
		IsBaseline      bool
		EnableAutoBasal bool
	}{modelLabel, "stubbington", false, false, autoBasal}

	nowUTC := time.Now().UTC()
	nowCap := nowUTC.Truncate(5 * time.Minute)
	expectOP5Telemetry := getActivePumpProfile().SupportsAutoBasal

	var rollMap map[int64]float64
	if causalISM {
		evalStarts := make([]time.Time, 0, len(pinned))
		for _, cs := range pinned {
			eventTime, err := parseFlexibleTimestamp(cs.EventTimestamp)
			if err != nil || eventTime.IsZero() {
				continue
			}
			evalStarts = append(evalStarts, eventTime.UTC().Add(-5*time.Minute).Truncate(5*time.Minute))
		}
		rollMap = computeCausalRollingISMForPinned(getDB(), evalStarts, weight, champ, nowCap)
	}
	// Observational heart-rate cache: one shared bounded query across all
	// pinned windows (avoids per-card query growth). Strictly enrichment —
	// never used as model input, for scoring, or for champion selection.
	hrFrom, hrTo, hasHRRange := pinnedHRQueryRange(pinned, maxWarmupSteps, maxTailSteps, nowCap)
	var hrCache []heartRateSample
	if hasHRRange {
		hrCache = fetchHeartRateSamples(hrFrom, hrTo)
	}
	var windows []CaseStudyWindow
	for _, cs := range pinned {
		eventTime, err := parseFlexibleTimestamp(cs.EventTimestamp)
		if err != nil || eventTime.IsZero() {
			continue
		}
		coherent, incoherentReason, _, _ := CheckDayDataCoherence(eventTime.UTC(), clinicalICR)

		// Position the event at t+5 (1 eval step in) and fetch enough span for dynamic bounds.
		evalStartTime := eventTime.UTC().Add(-5 * time.Minute).Truncate(5 * time.Minute)
		spanStart := evalStartTime.Add(-time.Duration(maxWarmupSteps) * 5 * time.Minute)
		spanEnd := evalStartTime.Add(time.Duration(maxTailSteps) * 5 * time.Minute)
		if spanEnd.After(nowCap) {
			spanEnd = nowCap
		}
		totalSteps := int(math.Round(spanEnd.Sub(spanStart).Minutes() / 5.0))
		evalStartIdx := maxWarmupSteps
		if totalSteps < evalStartIdx+6 {
			continue
		}

		spanHist := spreadMealMacros(FetchHistoryIntervals(spanStart, totalSteps))
		if len(spanHist) < evalStartIdx+6 {
			continue
		}

		bounds := optimizer.ComputeDynamicWindowBounds(spanHist, evalStartIdx, winCfg, optExclusions...)
		var contextHistory, evalHistory []mpc.TimeStep
		if !bounds.Excluded && bounds.WarmupSteps > 0 && bounds.TailSteps >= 6 {
			contextHistory = spanHist[bounds.ContextStartIdx:bounds.EvalStartIdx]
			evalHistory = spanHist[bounds.EvalStartIdx:bounds.EvalEndIdx]
		} else {
			// Preserve card visibility for excluded windows using default warmup/tail slice.
			ctxStart := evalStartIdx - winCfg.DefaultWarmupSteps
			if ctxStart < 0 {
				ctxStart = 0
			}
			evEnd := evalStartIdx + winCfg.DefaultTailSteps
			if evEnd > len(spanHist) {
				evEnd = len(spanHist)
			}
			if evEnd-evalStartIdx < 6 || evalStartIdx-ctxStart <= 0 {
				continue
			}
			contextHistory = spanHist[ctxStart:evalStartIdx]
			evalHistory = spanHist[evalStartIdx:evEnd]
		}

		// Observational HR aligned to this window's explicit chart origin
		// (evalStartTime = stepIndex 0; the pinned event sits at +5 minutes).
		// Indices cover context (negative) through the eval span; missing
		// buckets stay absent and nulls stay null.
		chartOrigin := evalStartTime.UTC()
		heartRate := mapHeartRateToWindow(hrCache, chartOrigin, -len(contextHistory), len(evalHistory)-1)

		var paramsOverride []float64
		appliedISM := 0.0
		if len(champ) > 0 {
			appliedISM = champ[0]
		}
		if causalISM && len(champ) > 0 {
			if rISM, ok := rollMap[evalStartTime.Unix()]; ok && rISM > 0 && !math.IsNaN(rISM) && !math.IsInf(rISM, 0) {
				paramsOverride = append([]float64(nil), champ...)
				paramsOverride[0] = rISM
				appliedISM = rISM
			}
		}

		predictions, actuals, fluxes := evaluateSingleWindowWithParamsAndFluxes(mConfig, weight, paramsOverride, contextHistory, evalHistory)
		fluxUnits := ""
		if len(fluxes) > 0 {
			fluxUnits = CaseStudyFluxUnits
		}
		scoredPreds, clippedPct := sensorSpacePredictions(predictions, actuals)
		clippedStart := contextStartIsClipped(contextHistory)
		dataQuality, dataQualityReason, op5CoveragePct := classifyCaseStudyDataQuality(
			contextHistory,
			evalHistory,
			bounds.Excluded,
			bounds.ExclusionReason,
			!coherent,
			incoherentReason,
			cs.DataQualityOverride,
			expectOP5Telemetry,
		)
		_, rmse, _ := calculateMetrics(scoredPreds, actuals)

		zoneA := 0.0
		var cgega CGEGAScores
		if countObservedActuals(actuals) > 0 {
			zoneA, _, _ = ClarkeEGA(scoredPreds, actuals)
			cgega = CGEGA(scoredPreds, actuals, 5.0)
		}

		// Extract context BGs and events for plotting
		var contextBGs []float64
		var contextMealEvents []CaseStudyMealEvent
		var contextBolusEvents []CaseStudyBolusEvent
		for stepIdx, step := range contextHistory {
			contextBGs = append(contextBGs, step.BGError)
			if step.CarbsG > 0 {
				contextMealEvents = append(contextMealEvents, CaseStudyMealEvent{StepIndex: stepIdx - len(contextHistory), CarbsG: step.CarbsG})
			}
			if step.ActiveInsulin > 0.5 {
				contextBolusEvents = append(contextBolusEvents, CaseStudyBolusEvent{StepIndex: stepIdx - len(contextHistory), Units: step.ActiveInsulin})
			}
		}

		// Extract individual events with their timestep index
		hasMeal := false
		hasCorrection := false
		var mealEvents []CaseStudyMealEvent
		var bolusEvents []CaseStudyBolusEvent
		for stepIdx, step := range evalHistory {
			if step.CarbsG > 0 {
				hasMeal = true
				mealEvents = append(mealEvents, CaseStudyMealEvent{StepIndex: stepIdx, CarbsG: step.CarbsG})
			}
			if step.ActiveInsulin > 0.5 {
				hasCorrection = true
				bolusEvents = append(bolusEvents, CaseStudyBolusEvent{StepIndex: stepIdx, Units: step.ActiveInsulin})
			}
		}

		windows = append(windows, CaseStudyWindow{
			WindowIndex:          cs.ID,
			Label:                cs.Label,
			ContextBGs:           contextBGs,
			ActualBGs:            actuals,
			Predictions:          predictions,
			RMSE:                 rmse,
			ClarkeZoneA:          zoneA,
			CGEGAAccurate:        cgega.OverallAccurate,
			CGEGABenign:          cgega.OverallBenign,
			CGEGAHypoAcc:         cgega.HypoAccurate,
			CGEGAEuAcc:           cgega.EuAccurate,
			CGEGAHyperAcc:        cgega.HyperAccurate,
			HasMeal:              hasMeal,
			HasCorrection:        hasCorrection,
			MealEvents:           mealEvents,
			BolusEvents:          bolusEvents,
			ContextMealEvents:    contextMealEvents,
			ContextBolusEvents:   contextBolusEvents,
			ChartOrigin:          chartOrigin.Format(time.RFC3339),
			HeartRate:            heartRate,
			Fluxes:               fluxes,
			FluxUnits:            fluxUnits,
			AppliedISM:           appliedISM,
			EventTimestamp:       cs.EventTimestamp,
			EventType:            cs.EventType,
			Starred:              cs.Starred,
			Notes:                cs.Notes,
			CaseStudyID:          cs.ID,
			WarmupHours:          float64(len(contextHistory)) * 5.0 / 60.0,
			TailHours:            float64(len(evalHistory)) * 5.0 / 60.0,
			DynamicBounds:        winCfg.UseDynamicBounds,
			PriorContamination:   bounds.PriorContamination,
			PriorEventDetail:     bounds.PriorEventDetail,
			TruncatedByExclusion: bounds.TruncatedByExclusion,
			TruncatedByObs:       bounds.TruncatedByObs,
			Excluded:             bounds.Excluded,
			ExclusionReason:      bounds.ExclusionReason,
			Incoherent:           !coherent,
			IncoherentReason:     incoherentReason,
			ClippedPct:           clippedPct,
			ClippedStart:         clippedStart,
			DataQuality:          dataQuality,
			DataQualityReason:    dataQualityReason,
			DataQualityOverride:  cs.DataQualityOverride,
			OP5CoveragePct:       op5CoveragePct,
		})
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(CaseStudyResponse{
		ModelName: modelLabel,
		CausalISM: causalISM,
		Windows:   windows,
	})
}

func handleSaveCaseStudy(w http.ResponseWriter, r *http.Request) {
	var req struct {
		EventTimestamp string  `json:"event_timestamp"`
		EventType      string  `json:"event_type"`
		Label          string  `json:"label"`
		CarbsG         float64 `json:"carbs_g"`
		InsulinU       float64 `json:"insulin_u"`
		StartingBG     float64 `json:"starting_bg"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "Invalid request body", http.StatusBadRequest)
		return
	}
	id, err := SaveCaseStudy(req.EventTimestamp, req.EventType, req.Label, req.CarbsG, req.InsulinU, req.StartingBG)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]int64{"id": id})
}

func handleDeleteCaseStudy(w http.ResponseWriter, r *http.Request) {
	var req struct {
		ID int `json:"id"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "Invalid request body", http.StatusBadRequest)
		return
	}
	if err := DeleteCaseStudy(req.ID); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.WriteHeader(http.StatusOK)
}

func handleAutoDetectCaseStudies(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	hours := 168 // 1 week default
	hoursStr := r.URL.Query().Get("hours")
	if hoursStr != "" {
		if parsed, err := strconv.Atoi(hoursStr); err == nil && parsed > 0 {
			hours = parsed
		}
	}
	summary, err := AutoDetectCaseStudiesWithSummary(hours)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(summary)
}

func handleCaseStudyStar(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPut {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var req struct {
		ID int `json:"id"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "Invalid request body", http.StatusBadRequest)
		return
	}
	if err := ToggleCaseStudyStar(req.ID); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.WriteHeader(http.StatusOK)
}

func handleCaseStudyNotes(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPut {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var req struct {
		ID    int    `json:"id"`
		Notes string `json:"notes"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "Invalid request body", http.StatusBadRequest)
		return
	}
	if err := UpdateCaseStudyNotes(req.ID, req.Notes); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.WriteHeader(http.StatusOK)
}

func handleCaseStudyQuality(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPut {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var req struct {
		ID                  int    `json:"id"`
		DataQualityOverride string `json:"data_quality_override"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "Invalid request body", http.StatusBadRequest)
		return
	}
	norm, err := NormalizeCaseStudyQualityOverride(req.DataQualityOverride)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if err := UpdateCaseStudyQuality(req.ID, norm); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]any{
		"status":                "ok",
		"id":                    req.ID,
		"data_quality_override": norm,
	})
}
