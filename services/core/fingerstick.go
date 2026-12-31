package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"log"
	"math"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"betadaemon/core/filter"
	"betadaemon/core/model/stubbington"
	"betadaemon/core/mpc"
	"betadaemon/core/optimizer"
	"betadaemon/pkg/delivery"
	"betadaemon/pkg/glucose"
)

// Pump-capability constants backed by delivery.DefaultProfile()
// (provider/pump plan step 1.18, Phase 1E). Every value reproduces the
// previous literal exactly; the delivery profile is the single source of
// truth for future pump presets. Phase 1E changes no dosing behavior.
//
// Beyond these tracking horizons, site/sensor logs are stale leftovers from an
// older wear cycle rather than an active 4,000-hour pod or 160-day sensor.
// Per-sensor LifeHours presets (plan step 3.6) live in the Stubbington sensor
// model (ApplySensorPreset); this tracking cap stays 360.0 and defaults do not
// change biofouling constants.
var (
	maxTrackedSiteAgeHours   = delivery.DefaultProfile().SiteLifeHours // 7 days (168.0)
	maxTrackedSensorAgeHours = sensorLifeCapHours                      // 15 days (360.0)
	// fiaspPeakMin/fiaspDIAMin parameterize ComputeClinicalIOB
	// (delivery.Fiasp(): 60-min peak / 300-min DIA), matching today's
	// call-site literals 60.0/300.0 exactly.
	fiaspPeakMin = delivery.Fiasp().PeakMin
	fiaspDIAMin  = delivery.Fiasp().DIAMin
)

// sensorLifeCapHours pins the sensor-age tracking horizon (15 days). It is
// NOT part of delivery.DefaultProfile() (a pump profile); it stays local
// until per-sensor metadata (plan step 3.6) supersedes it.
const sensorLifeCapHours = 360.0

// trackedSensorAgeCapHours returns the maximum sensor age (hours) tracked
// before a sensor_changes row is treated as stale. Preserves the legacy
// 360 h cap for default/<=10-day sensors while extending proportionally
// (1.5x LifeHours) for longer-wear sensors (e.g. 15-day G7: 372h -> 558h).
func trackedSensorAgeCapHours(meta glucose.SensorMetadata) float64 {
	if meta.LifeHours > 0 {
		return math.Max(maxTrackedSensorAgeHours, meta.LifeHours*1.5)
	}
	return maxTrackedSensorAgeHours
}

// ForecastPoint represents one 5-minute step of the projected glucose trajectory
// along with the ensemble uncertainty envelope [Low, High].
type ForecastPoint struct {
	Timestamp string  `json:"timestamp"`
	Mean      float64 `json:"mean"`
	Low       float64 `json:"low"`
	High      float64 `json:"high"`
}

// CurrentStateResponse summarizes live metabolic state in either CGM, fingerstick,
// or no_data mode without ever fabricating a missing 100 mg/dL reading.
type CurrentStateResponse struct {
	Mode                   string                   `json:"mode"` // "cgm", "fingerstick", "no_data"
	LastBG                 *float64                 `json:"last_bg"`
	LastBGTimestamp        string                   `json:"last_bg_timestamp,omitempty"`
	LastBGSource           string                   `json:"last_bg_source,omitempty"`
	MinutesSinceLastBG     float64                  `json:"minutes_since_last_bg"`
	CGMActive              bool                     `json:"cgm_active"`
	MinutesSinceLastCGM    *float64                 `json:"minutes_since_last_cgm,omitempty"`
	EstimatedBG            *float64                 `json:"estimated_bg"`
	EstimatedBGLow         *float64                 `json:"estimated_bg_low"`
	EstimatedBGHigh        *float64                 `json:"estimated_bg_high"`
	UncertaintyPM          float64                  `json:"uncertainty_pm"`
	IOB                    float64                  `json:"iob"`
	COB                    float64                  `json:"cob"`
	Trend                  string                   `json:"trend"`
	ObservedSlopeMgDlMin   *float64                 `json:"observed_slope_mg_dl_min,omitempty"`
	NeedsFingerstick       bool                     `json:"needs_fingerstick"`
	FingerstickReason      string                   `json:"fingerstick_reason"`
	SiteOcclusionSuspected bool                     `json:"site_occlusion_suspected"`
	OcclusionReason        string                   `json:"occlusion_reason,omitempty"`
	BioStats               *BioStatSuite            `json:"bio_stats,omitempty"`
	HistoryTrajectory      []ForecastPoint          `json:"history_trajectory"`
	Forecast               []ForecastPoint          `json:"forecast"`
	NextCheck              NextCheck                `json:"next_check"`
	UpcomingCarbsG         float64                  `json:"upcoming_carbs_g,omitempty"`
	NextMealInMin          int                      `json:"next_meal_in_min,omitempty"`
	UpcomingBolusU         float64                  `json:"upcoming_bolus_u,omitempty"`
	NextBolusInMin         int                      `json:"next_bolus_in_min,omitempty"`
	PureODEForecast        []float64                `json:"pure_ode_forecast,omitempty"`
	BedtimeReadiness       *BedtimeReadiness        `json:"bedtime_readiness,omitempty"`
	FluxTimeline           []FluxPoint              `json:"flux_timeline,omitempty"`
	FluxSummary            *FluxSummary             `json:"flux_summary,omitempty"`
	MorningForcing         *MorningForcingTelemetry `json:"morning_forcing,omitempty"`
}

// MorningForcingTelemetry exposes the zero-state analytical Dawn Phenomenon,
// Feet-on-the-Floor (FOTF), and Caffeine PK/PD contributions at "now".
type MorningForcingTelemetry struct {
	ADawn              float64  `json:"a_dawn"`
	AFotf              float64  `json:"a_fotf"`
	DawnMult           float64  `json:"dawn_mult"`
	FOTFMult           float64  `json:"fotf_mult"`
	FOTFActive         bool     `json:"fotf_active"`
	WakeTimeUTC        *string  `json:"wake_time_utc,omitempty"`
	MinutesSinceWake   *float64 `json:"minutes_since_wake,omitempty"`
	ActiveCaffeineMg   float64  `json:"active_caffeine_mg"`
	CaffeineNorm       float64  `json:"caffeine_norm"`
	CaffeineISFactor   float64  `json:"caffeine_is_factor"`
	CaffeineEGPMult    float64  `json:"caffeine_egp_mult"`
	ActiveAlcoholGrams float64  `json:"active_alcohol_grams"`
	AlcoholEGPFactor   float64  `json:"alcohol_egp_factor"`
}

// NextCheck recommends when the user should take their next high-value
// fingerstick check (active sensing), derived from the EnKF forecast cone and VOI.
type NextCheck struct {
	MinutesFromNow int     `json:"minutes_from_now"`
	SuggestedTime  string  `json:"suggested_time"`
	Reason         string  `json:"reason"`
	Urgency        string  `json:"urgency"`                  // "high" | "medium" | "low"
	VOIScore       float64 `json:"voi_score,omitempty"`      // Normalized VOI [0..100] at suggested check time
	HypoProbPct    float64 `json:"hypo_prob_pct,omitempty"`  // P(BG < 75 mg/dL) at suggested check time [0..100]
	InfoGainBits   float64 `json:"info_gain_bits,omitempty"` // Expected Shannon entropy reduction (bits)
	TriggerKind    string  `json:"trigger_kind,omitempty"`   // "cgm_active" | "hypo_floor" | "rapid_drop" | "voi_hypo" | "voi_occlusion" | "cone_widening" | "voi_high_leverage" | "hyperglycemia" | "voi_uncertainty" | "coasting"
}

// VOICheckContext supplies live metabolic flux and posterior diagnostics for
// Value-of-Information (VOI) active fingerstick scheduling.
type VOICheckContext struct {
	IOB                float64 // Active insulin on board (Units)
	COB                float64 // Active carbs on board (grams)
	UpcomingCarbsG     float64 // Scheduled upcoming carbs (e.g. pre-bolus meal)
	NextMealInMin      int     // Minutes until next scheduled meal
	OnlineISMRatio     float64 // Current EnKF MeanISM / BaseISM
	RecentMeanInnov    float64 // Recent EnKF mean innovation (mg/dL)
	SiteOcclusionAlert bool    // True when empirical occlusion suspicion is active
	CGMActive          bool    // True when a valid CGM reading is fresh (< 20 min at 5m cadence)
	MinutesSinceLastCGM float64 // Age of latest non-excluded CGM reading in minutes
}

type stepVOI struct {
	sigmaEns     float64
	sigmaEff     float64
	infoGainBits float64
	hypoProbPct  float64
	evpiHypo     float64
	evpiHyper    float64
	voiScore     float64
}

var (
	ghNodes5   = [5]float64{-2.8569700138728056, -1.3556261799742659, 0.0, 1.3556261799742659, 2.8569700138728056}
	ghWeights5 = [5]float64{0.011257411327720689, 0.22207592200561264, 0.5333333333333333, 0.22207592200561264, 0.011257411327720689}
)

func evaluateStepVOI(pt ForecastPoint, stepIdx int, ctx *VOICheckContext) stepVOI {
	sigmaEns := math.Max(0.0, (pt.High-pt.Low)/(2.0*1.2815515655446004))
	sigmaEff := sigmaEns
	if ctx != nil && stepIdx > 0 {
		fluxRate := 6.0 + 2.5*math.Min(math.Max(ctx.IOB, 0.0), 6.0) + 0.08*math.Min(math.Max(ctx.COB+ctx.UpcomingCarbsG, 0.0), 80.0)
		sigmaRW := math.Sqrt(float64(stepIdx*5)/60.0) * fluxRate
		sigmaEff = math.Min(45.0, math.Hypot(sigmaEns, sigmaRW))
	}

	// TODO(provider/pump plan step 3.5): keep VOI obsSigma as-is for Phase 1D;
	// revisit with SensorMetadata.NoiseSigma and SensorMetadata.CadenceMin.
	obsSigma := math.Max(4.0, 0.025*math.Max(pt.Mean, 50.0))
	infoGainBits := 0.5 * math.Log2(1.0+(sigmaEff*sigmaEff)/(obsSigma*obsSigma))

	hypoProbPct := 0.0
	if sigmaEff > 1e-6 {
		hypoProbPct = 100.0 * 0.5 * (1.0 + math.Erf(((75.0-pt.Mean)/sigmaEff)/math.Sqrt2))
	} else if pt.Mean < 75.0 {
		hypoProbPct = 100.0
	}

	r0Hypo, r0Hyper := mpc.EvaluateRiskComponents([]float64{pt.Mean})
	var expectedHypo, expectedHyper float64
	if sigmaEff > 1e-6 {
		var sample [1]float64
		for k := 0; k < 5; k++ {
			sample[0] = pt.Mean + sigmaEff*ghNodes5[k]
			hLow, hHigh := mpc.EvaluateRiskComponents(sample[:])
			expectedHypo += ghWeights5[k] * hLow
			expectedHyper += ghWeights5[k] * hHigh
		}
	} else {
		expectedHypo, expectedHyper = r0Hypo, r0Hyper
	}
	evpiHypo := math.Max(0.0, expectedHypo-r0Hypo)
	evpiHyper := math.Max(0.0, expectedHyper-r0Hyper)

	evpiScore := 100.0 * (1.0 - math.Exp(-evpiHypo/4000.0-evpiHyper/3000.0))
	igScore := math.Min(100.0, infoGainBits*25.0)
	voiScore := math.Min(100.0, 0.70*evpiScore+0.30*igScore)

	return stepVOI{
		sigmaEns:     sigmaEns,
		sigmaEff:     sigmaEff,
		infoGainBits: math.Round(infoGainBits*100.0) / 100.0,
		hypoProbPct:  math.Round(hypoProbPct*10.0) / 10.0,
		evpiHypo:     evpiHypo,
		evpiHyper:    evpiHyper,
		voiScore:     math.Round(voiScore*10.0) / 10.0,
	}
}

func withVOIMetadata(nc NextCheck, v stepVOI, kind string) NextCheck {
	nc.VOIScore = v.voiScore
	nc.HypoProbPct = v.hypoProbPct
	nc.InfoGainBits = v.infoGainBits
	nc.TriggerKind = kind
	return nc
}

// ComputeNextCheck scans the forward 5-minute forecast horizon (up to +180 min)
// using per-step EnKF ensemble percentiles (p10 = Low, p50 = Mean, p90 = High)
// and returns the earliest step matching threshold or coasting fallback rules.
func ComputeNextCheck(now time.Time, forecast []ForecastPoint, lastCheck *time.Time) NextCheck {
	return ComputeNextCheckVOI(now, forecast, lastCheck, nil)
}

// ComputeNextCheckVOI scans the forward 5-minute forecast horizon (up to +180 min)
// combining clinical threshold rules with Bayes Value-of-Information (EVPI on Kovatchev
// BGRI risk via 5-point Gauss-Hermite quadrature, Shannon information gain, and
// metabolic flux uncertainty) to schedule active fingerstick checks.
func ComputeNextCheckVOI(now time.Time, forecast []ForecastPoint, lastCheck *time.Time, ctx *VOICheckContext) NextCheck {
	if ctx != nil && ctx.CGMActive {
		return NextCheck{
			MinutesFromNow: 0,
			SuggestedTime:  "",
			Reason:         "Continuous CGM active",
			Urgency:        "low",
			TriggerKind:    "cgm_active",
		}
	}
	var v0 stepVOI
	if len(forecast) > 0 {
		v0 = evaluateStepVOI(forecast[0], 0, ctx)
		if forecast[0].Low <= 80.0 {
			return withVOIMetadata(NextCheck{
				MinutesFromNow: 0,
				SuggestedTime:  now.Format(time.RFC3339),
				Reason:         "Check now",
				Urgency:        "high",
			}, v0, "hypo_floor")
		}
		if ctx != nil && (v0.evpiHypo >= 4500.0 || v0.hypoProbPct >= 10.0) {
			return withVOIMetadata(NextCheck{
				MinutesFromNow: 0,
				SuggestedTime:  now.Format(time.RFC3339),
				Reason:         fmt.Sprintf("High hypo risk (%.0f%% chance <75) — check now", v0.hypoProbPct),
				Urgency:        "high",
			}, v0, "voi_hypo")
		}
	}

	// Whole minutes since the last fingerstick check; -1 means unknown.
	minutesSinceLastCheck := -1
	if lastCheck != nil {
		minutesSinceLastCheck = int(now.Sub(*lastCheck) / time.Minute)
		if minutesSinceLastCheck < 0 {
			minutesSinceLastCheck = 0
		}
	}

	if ctx != nil && ctx.SiteOcclusionAlert && (minutesSinceLastCheck < 0 || minutesSinceLastCheck >= 30) {
		return withVOIMetadata(NextCheck{
			MinutesFromNow: 0,
			SuggestedTime:  now.Format(time.RFC3339),
			Reason:         "Possible site issue — verify BG & ketones now",
			Urgency:        "high",
		}, v0, "voi_occlusion")
	}

	if len(forecast) > 0 && forecast[0].Mean >= 220.0 &&
		(minutesSinceLastCheck < 0 || minutesSinceLastCheck >= 60) {
		return withVOIMetadata(NextCheck{
			MinutesFromNow: 0,
			SuggestedTime:  now.Format(time.RFC3339),
			Reason:         "Elevated / rising — verify before correcting",
			Urgency:        "medium",
		}, v0, "hyperglycemia")
	}

	const maxSteps = 36 // +180 min at 5-minute resolution
	scan := forecast
	if len(scan) > maxSteps+1 {
		scan = scan[:maxSteps+1]
	}

	for t := 1; t < len(scan); t++ {
		rising := t >= 3 && scan[t].Mean > scan[t-3].Mean
		vt := evaluateStepVOI(scan[t], t, ctx)
		elapsedAtT := t * 5
		if minutesSinceLastCheck >= 0 {
			elapsedAtT = minutesSinceLastCheck + t*5
		}

		switch {
		case scan[t].Low <= 80.0:
			return withVOIMetadata(nextCheckAt(now, t*5, "Approaching low risk (p10 ≤ 80)", "high"), vt, "hypo_floor")
		case t >= 3 && (scan[t].Mean-scan[t-3].Mean)/15.0 <= -1.5 && scan[t].Mean < 180.0:
			return withVOIMetadata(nextCheckAt(now, t*5, "Rapid drop (≥ 1.5 mg/dL/min)", "high"), vt, "rapid_drop")
		case ctx != nil && ctx.SiteOcclusionAlert && elapsedAtT >= 30:
			return withVOIMetadata(nextCheckAt(now, t*5, "Possible site issue — re-check BG & ketones", "high"), vt, "voi_occlusion")
		case ctx != nil && (vt.evpiHypo >= 2500.0 || vt.hypoProbPct >= 5.0):
			urg := "medium"
			if vt.hypoProbPct >= 10.0 || vt.evpiHypo >= 5000.0 {
				urg = "high"
			}
			return withVOIMetadata(nextCheckAt(now, t*5, fmt.Sprintf("Rising hypo uncertainty (%.0f%% chance <75)", vt.hypoProbPct), urg), vt, "voi_hypo")
		case scan[t].High-scan[t].Low >= 75.0:
			return withVOIMetadata(nextCheckAt(now, t*5, "Uncertainty cone widening", "medium"), vt, "cone_widening")
		case ctx != nil && (ctx.IOB >= 2.0 || ctx.COB >= 30.0 || ctx.UpcomingCarbsG >= 25.0) &&
			vt.infoGainBits >= 2.25 && vt.sigmaEff >= 20.0 &&
			(minutesSinceLastCheck < 0 || elapsedAtT >= 45):
			reason := "Post-meal check — high information value"
			if ctx.IOB >= 2.0 {
				reason = "Peak insulin check — high information value"
			}
			return withVOIMetadata(nextCheckAt(now, t*5, reason, "medium"), vt, "voi_high_leverage")
		case (scan[t].Mean >= 220.0 || (scan[t].Mean >= 200.0 && rising)) &&
			(minutesSinceLastCheck < 0 || minutesSinceLastCheck >= 60):
			return withVOIMetadata(nextCheckAt(now, t*5, "Elevated / rising — verify before correcting", "medium"), vt, "hyperglycemia")
		case ctx != nil && vt.infoGainBits >= 2.65 && vt.sigmaEff >= 28.0 &&
			(minutesSinceLastCheck < 0 || elapsedAtT >= 90):
			return withVOIMetadata(nextCheckAt(now, t*5, "Forecast uncertainty growing — verify to re-anchor", "medium"), vt, "voi_uncertainty")
		}
	}

	// Coasting fallback anchored to the last fingerstick check: whatever
	// remains of the 180-min re-check window, floored at 0.
	coastRemaining := 180
	if minutesSinceLastCheck >= 0 {
		coastRemaining = 180 - minutesSinceLastCheck
		if coastRemaining < 0 {
			coastRemaining = 0
		}
	}
	reason := "Stable trajectory — coasting"
	if len(forecast) >= 4 && forecast[0].Low > 80.0 {
		if slope := (forecast[3].Mean - forecast[0].Mean) / 15.0; slope < -0.3 {
			reason = "Descending safely — coasting"
		}
	}
	nc := NextCheck{
		MinutesFromNow: coastRemaining,
		SuggestedTime:  now.Add(time.Duration(coastRemaining) * time.Minute).Format(time.RFC3339),
		Reason:         reason,
		Urgency:        "low",
	}
	if len(forecast) > 0 {
		coastIdx := coastRemaining / 5
		if coastIdx >= len(forecast) {
			coastIdx = len(forecast) - 1
		}
		if coastIdx < 0 {
			coastIdx = 0
		}
		vCoast := evaluateStepVOI(forecast[coastIdx], coastIdx, ctx)
		return withVOIMetadata(nc, vCoast, "coasting")
	}
	nc.TriggerKind = "coasting"
	return nc
}

// nextCheckAt builds a NextCheck at +minutes from now, clamped to a minimum
// horizon of 15 minutes so a triggered check is never suggested "immediately"
// (the immediate case is handled explicitly by ComputeNextCheck).
func nextCheckAt(now time.Time, minutes int, reason, urgency string) NextCheck {
	if minutes < 15 {
		minutes = 15
	}
	return NextCheck{
		MinutesFromNow: minutes,
		SuggestedTime:  now.Add(time.Duration(minutes) * time.Minute).Format(time.RFC3339),
		Reason:         reason,
		Urgency:        urgency,
	}
}

// AcceptedBGReading records one ACCEPTED (assimilated) actual BG observation
// with its exact replay-bucket timestamp and normalized source, for use as
// measured-trend evidence by the shared dG/dt velocity selector.
type AcceptedBGReading struct {
	Time      time.Time
	ValueMgDl float64
	Source    string // "fingerstick" or "cgm"
}

const liveSnapshotCacheTTL = 30 * time.Second

// LiveEnKFSnapshot captures a single deterministic EnKF replay up to Now so both
// the Dashboard (/api/state/current) and Log & Optimize (/api/optimize) consume the
// exact same posterior ODE state, tuned parameters, IOB, COB, and estimated BG.
type LiveEnKFSnapshot struct {
	Now                   time.Time
	Weight                float64
	Mode                  string // "cgm", "fingerstick", "no_data"
	LastReading           *LatestBGReading
	MinutesSinceLastBG    float64
	CGMActive             bool
	MinutesSinceLastCGM   *float64
	ChampionParams        []float64
	HasCalibratedChampion bool
	EnKF                  *filter.EnKF
	PosteriorModel        *stubbington.StubbingtonModel
	EstMean               float64
	EstLow                float64
	EstHigh               float64
	UncertaintyPM         float64
	RawIOB                float64
	ClinicalIOB           float64
	IOB                   float64
	COB                   float64
	RecentBoluses         []rawBolusEvent
	SimHistory            []mpc.TimeStep
	EvalHistory           []mpc.TimeStep
	LstmHistory           []mpc.TimeStep
	EvalStates            []TrajectoryState
	SimulatedBGs          []float64
	ActualBGs             []float64
	ResidualTimestamps    []time.Time
	HistoryTrajectory     []ForecastPoint
	HistoryFlux           []FluxPoint
	// Velocity-safety evidence (EnKF velocity safety plan §4): the two most
	// recent ACCEPTED (assimilated) BG observations plus the gating metadata
	// of the most recent assimilation, consumed by the shared dG/dt source
	// selector in RunOptimization and causal replay.
	LastAcceptedBG      *AcceptedBGReading
	PrevAcceptedBG      *AcceptedBGReading
	LastUpdateGapMin    float64
	LastUpdateGapKnown  bool
	LastUpdateSparse    bool
	LastSite            *SiteChangeRecord
	LastSensor          *SensorChangeRecord
	MedicationDoses     []MedicationDose
	WakeTime            *time.Time
	HistoryCoveredUntil time.Time
	Fingerprint         string
}

var (
	liveStateMu       sync.RWMutex
	cachedLiveState   *CurrentStateResponse
	cachedLiveStateAt time.Time
	cachedLiveSnap    *LiveEnKFSnapshot
	cachedLiveSnapAt  time.Time
	nowUTC            = func() time.Time { return time.Now().UTC() }
)

func setCachedCurrentState(resp *CurrentStateResponse) {
	liveStateMu.Lock()
	cachedLiveState = resp
	cachedLiveStateAt = nowUTC()
	liveStateMu.Unlock()
}

func invalidateLiveSnapshotCache() {
	liveStateMu.Lock()
	cachedLiveSnap = nil
	cachedLiveSnapAt = time.Time{}
	liveStateMu.Unlock()
}

// GetCachedCurrentState returns the most recently computed/replayed CurrentStateResponse
// along with when it was cached, if available.
func GetCachedCurrentState() (*CurrentStateResponse, time.Time) {
	liveStateMu.RLock()
	defer liveStateMu.RUnlock()
	return cachedLiveState, cachedLiveStateAt
}

// queryLiveStateFingerprint builds a lightweight DB-state signature so any direct
// SQLite insert/update/delete or DB connection swap immediately invalidates the snapshot cache.
func queryLiveStateFingerprint(conn *sql.DB, weight float64, now time.Time) string {
	var b strings.Builder
	p := getActivePumpProfile()
	fmt.Fprintf(&b, "db=%p|w=%.4f|pump=%s:%t:%.1f:%s|sensor=%s:%.0f|", conn, weight, p.Name, p.SupportsAutoBasal, p.SiteLifeHours, p.Formulation.Name, getActiveSensorPresetID(), getActiveCGMMetadata().LifeHours)
	if conn == nil {
		return b.String()
	}

	queries := []struct {
		name string
		sql  string
	}{
		{"bg", `SELECT COUNT(*), COALESCE(MAX(id), 0), COALESCE(MAX(timestamp), ''), COALESCE(SUM(value_mgdl), 0) FROM bg_readings`},
		{"meal", `SELECT COUNT(*), COALESCE(MAX(id), 0), COALESCE(MAX(timestamp), ''), COALESCE(SUM(carbs_g + fat_g + protein_g + sugar_g + fiber_g + glycemic_index + COALESCE(caffeine_mg, 0) + COALESCE(alcohol_grams, 0)), 0) FROM meals`},
		{"ins", `SELECT COUNT(*), COALESCE(MAX(id), 0), COALESCE(MAX(timestamp), ''), COALESCE(SUM(units + COALESCE(duration_min, 0) * 0.001), 0) FROM insulin_doses`},
		{"basal", `SELECT COUNT(*), COALESCE(MAX(id), 0), COALESCE(MAX(timestamp), ''), COALESCE(SUM(rate_u_hr), 0) FROM basal_rates`},
		{"act", `SELECT COUNT(*), COALESCE(MAX(id), 0), COALESCE(MAX(timestamp), ''), COALESCE(SUM(steps), 0) FROM activity_data`},
		{"med", `SELECT COUNT(*), COALESCE(MAX(id), 0), COALESCE(MAX(timestamp), ''), COALESCE(SUM(dose_mg), 0) FROM medication_doses`},
		{"sleep", `SELECT COUNT(*), COALESCE(MAX(id), 0), COALESCE(MAX(end_utc), ''), 0.0 FROM sleep_sessions`},
		{"site", `SELECT COUNT(*), COALESCE(MAX(id), 0), COALESCE(MAX(timestamp), ''), 0.0 FROM site_changes`},
		{"sens", `SELECT COUNT(*), COALESCE(MAX(id), 0), COALESCE(MAX(timestamp), ''), 0.0 FROM sensor_changes`},
		{"excl", `SELECT COUNT(*), COALESCE(MAX(id), 0), COALESCE(MAX(end_ts), ''), 0.0 FROM exclusion_windows`},
		{"param", `SELECT COUNT(*), COALESCE(MAX(id), 0), COALESCE(MAX(created_at), ''), COALESCE(SUM(p_is + p_ger + p_egp + p_ktr_mult + COALESCE(p_a_dawn, 0.20) + COALESCE(p_a_fotf, 0.20)), 0) FROM patient_parameters WHERE is_champion = 1`},
	}

	for _, q := range queries {
		var cnt int64
		var maxID int64
		var maxTS string
		var sumVal float64
		if err := conn.QueryRow(q.sql).Scan(&cnt, &maxID, &maxTS, &sumVal); err == nil {
			fmt.Fprintf(&b, "%s:%d:%d:%s:%.4f|", q.name, cnt, maxID, maxTS, sumVal)
		} else {
			fmt.Fprintf(&b, "%s:err|", q.name)
		}
	}
	_ = now
	return b.String()
}

// GetOrBuildLiveEnKFSnapshot returns a fresh cached LiveEnKFSnapshot when earliestAffected is nil
// and the underlying DB state + weight have not changed within liveSnapshotCacheTTL; otherwise
// it runs BuildLiveEnKFSnapshot at time.Now().UTC().
func GetOrBuildLiveEnKFSnapshot(weight float64, earliestAffected *time.Time) (*LiveEnKFSnapshot, error) {
	if weight <= 0 {
		weight = GetPatientWeightKg()
	}
	now := nowUTC()
	if earliestAffected == nil {
		fp := queryLiveStateFingerprint(getDB(), weight, now)
		liveStateMu.RLock()
		snap := cachedLiveSnap
		snapAt := cachedLiveSnapAt
		liveStateMu.RUnlock()
		if snap != nil && snap.Fingerprint == fp && now.Sub(snapAt) < liveSnapshotCacheTTL {
			return snap, nil
		}
	}
	return BuildLiveEnKFSnapshot(weight, earliestAffected, now)
}

// BuildLiveEnKFSnapshot performs a deterministic EnKF replay up to the given UTC timestamp now,
// updates the live snapshot cache, and returns the resulting snapshot.
func BuildLiveEnKFSnapshot(weight float64, earliestAffected *time.Time, now time.Time) (*LiveEnKFSnapshot, error) {
	if weight <= 0 {
		weight = GetPatientWeightKg()
	}
	now = now.UTC()
	fp := queryLiveStateFingerprint(getDB(), weight, now)

	last, err := GetLatestBGReading()
	if err != nil {
		return nil, err
	}
	if last == nil || now.Sub(last.Timestamp) > 24*time.Hour {
		snap := &LiveEnKFSnapshot{
			Now:         now,
			Weight:      weight,
			Mode:        "no_data",
			LastReading: last,
			Fingerprint: fp,
		}
		liveStateMu.Lock()
		cachedLiveSnap = snap
		cachedLiveSnapAt = now
		liveStateMu.Unlock()
		return snap, nil
	}

	minutesSinceLastBG := now.Sub(last.Timestamp).Minutes()
	if minutesSinceLastBG < 0 {
		minutesSinceLastBG = 0
	}

	mode := "fingerstick"
	// Cadence-aware CGM freshness gate (plan step 3.5): 20 min at 5-min cadence.
	if isCGM(last.Source) && minutesSinceLastBG <= cgmFreshnessMin() {
		mode = "cgm"
	}

	// Fetch enough history to cover at least 2h prior to the latest BG (clamped to [8, 26] hours),
	// or at least 2h prior to earliestAffected (clamped up to 48h) on edit/delete re-replays.
	fetchHours := int(math.Ceil(minutesSinceLastBG/60.0)) + 2
	if fetchHours < 8 {
		fetchHours = 8
	}
	if fetchHours > 26 {
		fetchHours = 26
	}
	if earliestAffected != nil && !earliestAffected.IsZero() && earliestAffected.Before(now) {
		affectedHours := int(math.Ceil(now.Sub(*earliestAffected).Hours())) + 2
		if affectedHours > 48 {
			affectedHours = 48
		}
		if affectedHours > fetchHours {
			fetchHours = affectedHours
		}
	}
	history := FetchExtendedHistoryFromDBAt(fetchHours, now)

	// Find earliest real BG observation and earliest active event (BG, bolus, or meal)
	// so we never integrate or plot unanchored phantom history prior to actual data.
	startBG := last.ValueMgDl
	firstObsIdx := -1
	simStartIdx := -1
	for i, step := range history {
		if step.HasBG && step.BGError > 0 && firstObsIdx == -1 {
			firstObsIdx = i
			startBG = step.BGError
		}
		if simStartIdx == -1 && ((step.HasBG && step.BGError > 0) || step.ActiveInsulin > 0 || step.ExtendedInsulinUHr > 0 || step.CarbsG > 0 || step.FatG > 0 || step.ProteinG > 0) {
			simStartIdx = i
		}
	}
	simHistory := history
	if simStartIdx > 0 {
		simHistory = history[simStartIdx:]
	}
	firstObsTime := last.Timestamp
	if firstObsIdx >= 0 {
		if ts, err := time.Parse(time.RFC3339, history[firstObsIdx].Timestamp); err == nil {
			firstObsTime = ts
		}
	}

	basalRate := 1.0
	initialTSM := 360.0
	if len(simHistory) > 0 {
		if simHistory[0].BasalRateUHr > 0 {
			basalRate = simHistory[0].BasalRateUHr
		}
		initialTSM = simHistory[0].TimeSinceMeal
	}

	lastSite, _ := GetLatestSiteChange()
	lastSensor, _ := GetLatestSensorChange()
	medicationDoses, _ := GetMedicationDosesInRange(now.Add(-time.Duration(fetchHours+48)*time.Hour), now.Add(5*time.Minute))
	var doseTimes []time.Time
	for _, md := range medicationDoses {
		if dt, err := time.Parse(time.RFC3339, md.Timestamp); err == nil {
			doseTimes = append(doseTimes, dt)
		}
	}

	var recentBoluses []rawBolusEvent
	if conn := getDB(); conn != nil {
		startBolusStr := now.Add(-12 * time.Hour).Format("2006-01-02 15:04:05")
		endBolusStr := now.Add(time.Minute).Format("2006-01-02 15:04:05")
		recentBoluses = deduplicateBoluses(queryReportBoluses(conn, startBolusStr, endBolusStr, time.UTC))
	}

	simStart := now.Add(-time.Duration(fetchHours) * time.Hour)
	if len(simHistory) > 0 {
		if t0, err := time.Parse(time.RFC3339, simHistory[0].Timestamp); err == nil {
			simStart = t0
		}
	}
	exclusions, _ := GetExclusionWindowsInRange(simStart, now.Add(5*time.Minute))
	var cgmActive bool
	var minutesSinceLastCGM *float64
	lastCGM := last
	if !isCGM(last.Source) {
		lastCGM, _ = GetLatestCGMReading()
	}
	if lastCGM != nil && !IsTimestampExcludedByReasons(lastCGM.Timestamp, exclusions, "bad_sensor") {
		cgmAgeMin := now.Sub(lastCGM.Timestamp).Minutes()
		if cgmAgeMin < 0 {
			cgmAgeMin = 0
		}
		minutesSinceLastCGM = &cgmAgeMin
		cgmActive = cgmAgeMin < cgmFreshnessMin()
	}
	siteResetApplied := make([]bool, len(exclusions))
	// Site semantics are optional (step 2.10): profiles with SiteLifeHours == 0
	// (MDI) have no infusion site, so no site-change resets are replayed and no
	// site age is fed to the filter. site_leak/occlusion exclusions still apply.
	pumpProfile := getActivePumpProfile()
	trackSite := siteTrackingEnabled(pumpProfile)
	var siteChanges []time.Time
	var allSiteChanges []time.Time
	if trackSite {
		siteChanges = fetchSiteChangeTimesInRangeFromConn(getDB(), simStart, now)
		allSiteChanges = fetchSiteChangeTimesInRangeFromConn(getDB(), simStart.Add(-time.Duration(pumpProfile.SiteLifeHours)*time.Hour), now)
	}
	siteChangeIdx := 0

	if len(recentBoluses) > 0 && len(exclusions) > 0 {
		filtered := make([]rawBolusEvent, 0, len(recentBoluses))
		for _, b := range recentBoluses {
			if IsTimestampExcludedByReasons(b.ts, exclusions, "site_leak", "occlusion") {
				continue
			}
			filtered = append(filtered, b)
		}
		recentBoluses = filtered
	}

	champParams := FetchChampionParameters()
	hasCalibrated := HasCalibratedChampion()
	enkf := filter.NewEnKF(weight, basalRate, initialTSM, startBG, champParams, filter.AutoBasalEnabled(pumpProfile.SupportsAutoBasal, mode))
	{
		dbConn := getDB()
		uSettings := getUserSettingsFromConn(dbConn)
		enkf.SetAutoBasalConfig(ComputeRollingAdaptiveBasalUHr(dbConn, basalRate), uSettings.MaxAutoBasalRate, uSettings.TargetBG)
	}

	activeSensor := getActiveCGMMetadata()
	enkf.SetSensorLifeHours(activeSensor.LifeHours)
	sensorAgeCap := trackedSensorAgeCapHours(activeSensor)
	if len(simHistory) > 0 {
		if t0, err := time.Parse(time.RFC3339, simHistory[0].Timestamp); err == nil {
			var siteAge, sensorAge float64
			if trackSite {
				siteAge = ageHoursAt(allSiteChanges, t0, pumpProfile.SiteLifeHours)
			}
			if lastSensor != nil {
				if age := t0.Sub(lastSensor.Timestamp).Hours(); age > 0 && age <= sensorAgeCap {
					sensorAge = age
				}
			}
			enkf.SetAges(siteAge, sensorAge)
		}
	}
	if !simStart.IsZero() {
		enkf.SetTrailing72hBG(QueryTrailingMeanBG(getDB(), simStart, 72*time.Hour, 12))
	}

	// Pre-age any stimulant doses logged before the replay start (e.g. yesterday's
	// Adderall XR) through the sympathetic PK subsystem, so only their decayed
	// residual — not a fresh dose — is initialized at t = 0. Without this, the
	// wider lookback query dumps prior doses fresh into the first replay bucket.
	// Mirrors optimizer.PreseedStimulantPKState usage in evaluation.go and trainer.go.
	optMedDoses := make([]optimizer.MedicationDose, len(medicationDoses))
	for i, md := range medicationDoses {
		optMedDoses[i] = optimizer.MedicationDose{
			ID:         md.ID,
			Timestamp:  md.Timestamp,
			Medication: md.Medication,
			DoseMg:     md.DoseMg,
			Notes:      md.Notes,
		}
	}
	medDoseIdx := 0
	if !simStart.IsZero() {
		for _, sm := range enkf.Models {
			medDoseIdx = optimizer.PreseedStimulantPKState(sm, simStart, optMedDoses)
		}
		priorCaff := QueryCaffeineDosesInRange(getDB(), simStart.Add(-time.Duration(stubbington.CaffeineWindowMin)*time.Minute), simStart)
		for _, cd := range priorCaff {
			elapsedMin := simStart.Sub(cd.ts).Minutes()
			if elapsedMin >= 0 && elapsedMin <= stubbington.CaffeineWindowMin {
				enkf.AddCaffeineDoseAtOffset(elapsedMin, cd.mg)
			}
		}
		priorAlc := QueryAlcoholDosesInRange(getDB(), simStart.Add(-time.Duration(stubbington.AlcoholWindowMin)*time.Minute), simStart)
		for _, ad := range priorAlc {
			elapsedMin := simStart.Sub(ad.ts).Minutes()
			if elapsedMin >= 0 && elapsedMin <= stubbington.AlcoholWindowMin {
				enkf.AddAlcoholDoseAtOffset(elapsedMin, ad.grams)
			}
		}
	}

	localLoc := defaultResidualLocation()
	sleepSessions := QuerySleepSessionsForReplay(getDB(), simStart, now)
	var alcoholTags []ContextTag
	if conn := getDB(); conn != nil && !simStart.IsZero() {
		alcoholTags, _ = ReadContextTagsRange(context.Background(), conn, simStart, now.Add(5*time.Minute), "alcohol")
	}

	evalStartIdx := 0
	if len(simHistory) > 72 {
		evalStartIdx = len(simHistory) - 72
	}
	evalHistory := simHistory[evalStartIdx:]
	lstmHistory := make([]mpc.TimeStep, 0, len(evalHistory))
	evalStates := make([]TrajectoryState, 0, len(evalHistory))
	var simulatedBGs, actualBGs []float64
	var residualTimestamps []time.Time
	// Velocity-safety evidence tracked across accepted assimilations.
	var lastAcceptedBG, prevAcceptedBG *AcceptedBGReading
	var lastUpdateGapMin float64
	var lastUpdateGapKnown, lastUpdateSparse bool

	historyTrajectory := make([]ForecastPoint, 0, 75)
	sixHoursAgo := now.Add(-6 * time.Hour)
	historyFlux := make([]FluxPoint, 0, 13)
	oneHourAgo := now.Add(-fluxHistoryWindowMin * time.Minute)
	var hrGuard stubbington.HRSpikeGuard

	for i, step := range simHistory {
		var stepTime time.Time
		if ts, err := time.Parse(time.RFC3339, step.Timestamp); err == nil {
			stepTime = ts
		}
		// Inject any stimulant medications falling in this bucket into all ensemble members
		if !stepTime.IsZero() {
			for medDoseIdx < len(medicationDoses) {
				doseTime, err := time.Parse(time.RFC3339, medicationDoses[medDoseIdx].Timestamp)
				if err != nil {
					medDoseIdx++
					continue
				}
				if doseTime.Before(stepTime.Add(5 * time.Minute)) {
					isXR := medicationDoses[medDoseIdx].Medication == "adderall_xr"
					enkf.AddStimulantDose(medicationDoses[medDoseIdx].DoseMg, isXR)
					medDoseIdx++
				} else {
					break
				}
			}
		}

		if i >= evalStartIdx {
			evalIdx := i - evalStartIdx
			timeMin := (evalIdx - len(evalHistory)) * 5
			postPre := enkf.PosteriorMeanModel()
			st := mapStateToTrajectoryState(timeMin, postPre)
			if !stepTime.IsZero() && len(recentBoluses) > 0 {
				if clinIOB := ComputeClinicalIOB(recentBoluses, stepTime, ActiveDevicesAt(stepTime).Formulation.PeakMin, ActiveDevicesAt(stepTime).Formulation.DIAMin); clinIOB > st.IOB {
					st.IOB = clinIOB
				}
			}
			evalStates = append(evalStates, st)

			obsMode := mode
			if step.BGSource != "" {
				if isBGM(step.BGSource) {
					obsMode = "fingerstick"
				} else if isCGM(step.BGSource) {
					obsMode = "cgm"
				}
			}
			predMeanPre, _, _, _, _ := enkf.Summary(obsMode)
			lstmStep := step
			if postPre != nil {
				endo := postPre.Endocrine.GetCurrentOutputs(postPre.State)
				lstmStep.SympSigma = endo.SympTone
				lstmStep.SympTolerance = postPre.State[stubbington.StateSympTolerance]
			}
			lstmStep.HoursSinceDose = mpc.HoursSinceLastDose(stepTime, doseTimes)
			if step.HasBG && step.BGError > 0 {
				resid := step.BGError - predMeanPre
				if resid > 250.0 {
					resid = 250.0
				} else if resid < -250.0 {
					resid = -250.0
				}
				lstmStep.BGError = resid
			} else {
				lstmStep.BGError = 0.0
			}
			lstmHistory = append(lstmHistory, lstmStep)
		}

		activityLevel := hrGuard.EffectiveActivityLevel(step.StepRate, step.HeartRateBPM, step.RestingHRBPM)

		if !stepTime.IsZero() {
			if wakeTS := ResolveDailyWakeTimeFromSessions(sleepSessions, stepTime, localLoc); wakeTS != nil {
				step.HasWakeTime = true
				step.MinutesSinceWake = stepTime.Sub(*wakeTS).Minutes()
			}
			step.AlcoholContextActive = isContextTagActiveAt(stepTime, alcoholTags)
		}

		enkf.PredictStep(step, stepTime.In(localLoc), activityLevel)
		if step.HasBG && step.BGError > 0 {
			src := mode
			if step.BGSource != "" {
				if isBGM(step.BGSource) {
					src = glucose.SourceFingerstick
				} else {
					src = glucose.SourceCGM
				}
			}
			if i >= evalStartIdx {
				predMean, _, _, _, _ := enkf.Summary(src)
				simulatedBGs = append(simulatedBGs, predMean)
				actualBGs = append(actualBGs, step.BGError)
				residualTimestamps = append(residualTimestamps, stepTime)
			}
			if !(isCGM(src) && IsTimestampExcludedByReasons(stepTime, exclusions, "bad_sensor")) {
				diag := enkf.AssimilateObservationWithContext(step.BGError, src, filter.ObservationContext{
					ObsTime: stepTime,
					Meta:    sensorMetaFor(src, ActiveDevicesAt(stepTime)),
				})
				prevAcceptedBG = lastAcceptedBG
				lastAcceptedBG = &AcceptedBGReading{Time: stepTime, ValueMgDl: step.BGError, Source: src}
				lastUpdateGapMin = diag.GapMin
				lastUpdateGapKnown = diag.GapKnown
				lastUpdateSparse = diag.SparseGated
				if diag.SparseGated {
					log.Printf("[EnKF-SparseUpdate] t=%s src=%s gap=%.0fmin reason=%s obs=%.0f innov=%.1f levelJump=%.1f ISM=%.3f->%.3f EGP=%.3f->%.3f",
						stepTime.Format(time.RFC3339), src, diag.GapMin, diag.SparseReason,
						diag.ObsBG, diag.Innovation, diag.PostMean-diag.PriorMean,
						diag.PreISM, diag.PostISM, diag.PreEGPOffset, diag.PostEGPOffset)
				}
			}
		}

		if !stepTime.IsZero() && siteChangeIdx < len(siteChanges) {
			advanceSiteChangesUpTo(enkf, siteChanges, &siteChangeIdx, stepTime.Add(5*time.Minute))
		}
		if !stepTime.IsZero() && trackSite && len(allSiteChanges) > 0 {
			if age := ageHoursAt(allSiteChanges, stepTime, pumpProfile.SiteLifeHours); age > 0 {
				enkf.SetAges(age, 0)
			}
		}

		if !stepTime.IsZero() && len(exclusions) > 0 {
			bucketEnd := stepTime.Add(5 * time.Minute)
			for j, w := range exclusions {
				if siteResetApplied[j] || (w.Reason != "site_leak" && w.Reason != "occlusion") {
					continue
				}
				if !w.EndTS.Before(simStart) && !w.EndTS.After(now) && !w.EndTS.After(bucketEnd) {
					enkf.ResetSubcutaneousDepot()
					siteResetApplied[j] = true
				}
			}
		}

		if !stepTime.IsZero() && !stepTime.Before(sixHoursAgo) && !stepTime.Before(firstObsTime) && stepTime.Before(now) {
			hMean, hLow, hHigh, _, _ := enkf.Summary(mode)
			historyTrajectory = append(historyTrajectory, ForecastPoint{
				Timestamp: stepTime.Format(time.RFC3339),
				Mean:      hMean,
				Low:       hLow,
				High:      hHigh,
			})
			if !stepTime.Before(oneHourAgo) {
				offsetMin := int(math.Round(stepTime.Sub(now).Minutes()))
				if offsetMin >= -fluxHistoryWindowMin && offsetMin < 0 &&
					(len(historyFlux) == 0 || historyFlux[len(historyFlux)-1].OffsetMin != offsetMin) {
					post := enkf.PosteriorMeanModel()
					cPull, iPull := ExtractFluxRatesMgDlMin(post)
					historyFlux = append(historyFlux, MakeFluxPoint(stepTime, offsetMin, cPull, iPull))
				}
			}
		}
	}

	advanceSiteChangesUpTo(enkf, siteChanges, &siteChangeIdx, now)

	// Apply any trailing site failure reset whose EndTS fell between the last bucket start and now.
	for j, w := range exclusions {
		if siteResetApplied[j] || (w.Reason != "site_leak" && w.Reason != "occlusion") {
			continue
		}
		if !w.EndTS.Before(simStart) && !w.EndTS.After(now) {
			enkf.ResetSubcutaneousDepot()
			siteResetApplied[j] = true
		}
	}

	estMean, estLow, estHigh, rawIOB, cobGrams := enkf.Summary(mode)
	clinicalIOB := 0.0
	if len(recentBoluses) > 0 {
		clinicalIOB = ComputeClinicalIOB(recentBoluses, now, getActivePumpProfile().Formulation.PeakMin, getActivePumpProfile().Formulation.DIAMin)
	}
	iob := rawIOB
	if clinicalIOB > iob {
		iob = clinicalIOB
	}
	uncertaintyPM := (estHigh - estLow) / 2.0

	postModel := enkf.PosteriorMeanModel()
	if postModel != nil && mode == "fingerstick" {
		// Align the reported estimate with the posterior model's plasma BG
		// (quotient-of-means) so the dashboard EstimatedBG, the optimizer
		// StartingState.BG, and the plasma-sampled CMA-ES trajectory t=0
		// point are bit-identical by construction. The ensemble mean-of-quotients
		// (Σ Gp_i/VG)/n and the quotient-of-means ((Σ Gp_i)/n)/VG are
		// mathematically equal but can differ by 1 ULP of rounding.
		estMean = postModel.GetPlasmaBG()
	}
	historyTrajectory = append(historyTrajectory, ForecastPoint{
		Timestamp: now.Format(time.RFC3339),
		Mean:      estMean,
		Low:       estLow,
		High:      estHigh,
	})

	nowWake := ResolveDailyWakeTimeFromSessions(sleepSessions, now, localLoc)
	if nowWake != nil {
		minSinceWake := now.Sub(*nowWake).Minutes()
		enkf.SetWakeMinutes(true, minSinceWake)
		if postModel != nil {
			postModel.SetMinutesSinceWake(minSinceWake)
		}
	} else {
		enkf.SetWakeMinutes(false, -1)
		if postModel != nil {
			postModel.ClearWakeTime()
		}
	}

	if postModel != nil {
		// Align the sensor state with the live EnKF estimate (cgm or plasma in fingerstick mode)
		// without altering StateGp/StateGt, so physModel.GetBG() matches EstimatedBG bit-for-bit.
		postModel.State[stubbington.StateGcgm] = estMean
		postModel.PrevBG = estMean
	}

	snap := &LiveEnKFSnapshot{
		Now:                   now,
		Weight:                weight,
		Mode:                  mode,
		LastReading:           last,
		MinutesSinceLastBG:    minutesSinceLastBG,
		CGMActive:             cgmActive,
		MinutesSinceLastCGM:   minutesSinceLastCGM,
		ChampionParams:        champParams,
		HasCalibratedChampion: hasCalibrated,
		EnKF:                  enkf,
		PosteriorModel:        postModel,
		EstMean:               estMean,
		EstLow:                estLow,
		EstHigh:               estHigh,
		UncertaintyPM:         uncertaintyPM,
		RawIOB:                rawIOB,
		ClinicalIOB:           clinicalIOB,
		IOB:                   iob,
		COB:                   cobGrams,
		RecentBoluses:         recentBoluses,
		SimHistory:            simHistory,
		EvalHistory:           evalHistory,
		LstmHistory:           lstmHistory,
		EvalStates:            evalStates,
		SimulatedBGs:          simulatedBGs,
		ActualBGs:             actualBGs,
		ResidualTimestamps:    residualTimestamps,
		HistoryTrajectory:     historyTrajectory,
		HistoryFlux:           historyFlux,
		LastAcceptedBG:        lastAcceptedBG,
		PrevAcceptedBG:        prevAcceptedBG,
		LastUpdateGapMin:      lastUpdateGapMin,
		LastUpdateGapKnown:    lastUpdateGapKnown,
		LastUpdateSparse:      lastUpdateSparse,
		LastSite:              lastSite,
		LastSensor:            lastSensor,
		MedicationDoses:       medicationDoses,
		WakeTime:              nowWake,
		HistoryCoveredUntil:   historyCoverageEnd(history, now),
		Fingerprint:           fp,
	}

	liveStateMu.Lock()
	cachedLiveSnap = snap
	cachedLiveSnapAt = now
	liveStateMu.Unlock()

	return snap, nil
}

// ComputeCurrentState propagates a 15-member deterministic Square-Root Ensemble Kalman Filter
// (EnKF) from recent history, assimilating sparse fingersticks or CGM readings with distinct
// observation operators to estimate current BG, uncertainty, IOB, COB, and a 6-hour forecast cone.
func ComputeCurrentState(weight float64) (*CurrentStateResponse, error) {
	return ComputeCurrentStateWithLoc(weight, nil)
}

// ComputeCurrentStateWithLoc computes the live EnKF state and formats clock-based
// bedtime guidance in the caller's display location (falling back to time.Local).
func ComputeCurrentStateWithLoc(weight float64, displayLoc *time.Location) (*CurrentStateResponse, error) {
	snap, err := GetOrBuildLiveEnKFSnapshot(weight, nil)
	if err != nil {
		return nil, err
	}
	resp, err := computeCurrentStateFromSnapshotWithLoc(snap, displayLoc)
	if err != nil {
		return nil, err
	}
	setCachedCurrentState(resp)
	return resp, nil
}

// ComputeCurrentStateFrom propagates the 15-member deterministic EnKF from at least 2h prior
// to earliestAffected (when non-nil, up to 48h) forward to now, updates the live state cache,
// and returns the refreshed summary.
func ComputeCurrentStateFrom(weight float64, earliestAffected *time.Time) (*CurrentStateResponse, error) {
	snap, err := GetOrBuildLiveEnKFSnapshot(weight, earliestAffected)
	if err != nil {
		return nil, err
	}
	resp, err := computeCurrentStateFromSnapshot(snap)
	if err != nil {
		return nil, err
	}
	setCachedCurrentState(resp)
	return resp, nil
}

// ComputeCurrentStateAt evaluates the full live state and forward EnKF/Pure-ODE forecasts at
// an explicit UTC timestamp `now` (primarily used by parity and replay tests).
func ComputeCurrentStateAt(weight float64, earliestAffected *time.Time, now time.Time) (*CurrentStateResponse, error) {
	snap, err := BuildLiveEnKFSnapshot(weight, earliestAffected, now)
	if err != nil {
		return nil, err
	}
	return computeCurrentStateFromSnapshot(snap)
}

func computeCurrentStateFromSnapshot(snap *LiveEnKFSnapshot) (*CurrentStateResponse, error) {
	return computeCurrentStateFromSnapshotWithLoc(snap, nil)
}

func computeCurrentStateFromSnapshotWithLoc(snap *LiveEnKFSnapshot, displayLoc *time.Location) (*CurrentStateResponse, error) {
	now := snap.Now
	last := snap.LastReading
	if snap.Mode == "no_data" || last == nil {
		reason := "No blood glucose reading in the last 24 hours — log a fingerstick reading to anchor the model."
		nextCheck := NextCheck{
			MinutesFromNow: 0,
			SuggestedTime:  now.Format(time.RFC3339),
			Reason:         "No BG data in the last 24 hours — log a fingerstick now",
			Urgency:        "high",
		}
		resp := &CurrentStateResponse{
			Mode:              "no_data",
			Trend:             "unknown",
			NeedsFingerstick:  true,
			FingerstickReason: reason,
			HistoryTrajectory: []ForecastPoint{},
			Forecast:          []ForecastPoint{},
			NextCheck:         nextCheck,
			BedtimeReadiness: ComputeBedtimeReadiness(BedtimeReadinessInput{
				Now:        now,
				DisplayLoc: displayLoc,
				Mode:       "no_data",
				NextCheck:  nextCheck,
			}),
			FluxTimeline: []FluxPoint{},
			FluxSummary:  &FluxSummary{Leader: "balanced"},
		}
		return resp, nil
	}

	mode := snap.Mode
	minutesSinceLastBG := snap.MinutesSinceLastBG
	estMean := snap.EstMean
	estLow := snap.EstLow
	estHigh := snap.EstHigh
	uncertaintyPM := snap.UncertaintyPM
	iob := snap.IOB
	cobGrams := snap.COB
	simHistory := snap.SimHistory
	historyTrajectory := make([]ForecastPoint, len(snap.HistoryTrajectory))
	copy(historyTrajectory, snap.HistoryTrajectory)

	// Capture posterior ODE snapshot at "now" before rolling a clone of the ensemble 6h forward.
	nowModel := snap.PosteriorModel.Clone().(*stubbington.StubbingtonModel)
	nowDiag := nowModel.GetDiagnostics()
	nowEGPOffset := snap.EnKF.MeanEGPOffset()
	nowISMRatio := 1.0
	if snap.EnKF.BaseISM > 0 {
		nowISMRatio = snap.EnKF.MeanISM() / snap.EnKF.BaseISM
	}
	nowMeanInnov := snap.EnKF.MeanRecentInnovation()

	siteAgeHoursNow := -1.0
	if p := getActivePumpProfile(); snap.LastSite != nil && siteTrackingEnabled(p) {
		if age := now.Sub(snap.LastSite.Timestamp).Hours(); age >= 0 && age <= p.SiteLifeHours {
			siteAgeHoursNow = age
		}
	}
	hoursSinceStim := -1.0
	for _, md := range snap.MedicationDoses {
		if md.Medication != "adderall_xr" && md.Medication != "adderall" {
			continue
		}
		if dTS, parseErr := parseFlexibleTimestamp(md.Timestamp); parseErr == nil {
			h := now.Sub(dTS).Hours()
			if h >= 0 && h <= 24.0 && (hoursSinceStim < 0 || h < hoursSinceStim) {
				hoursSinceStim = h
			}
		}
	}

	// Project 6 hours (72 x 5-min steps) forward on an isolated EnKF clone, injecting
	// any future-scheduled meals, discrete boluses, and remaining extended waves from SQLite.
	const horizonSteps = 72
	futureSched, upcoming := QueryFutureSchedule(getDB(), snap.HistoryCoveredUntil, now, horizonSteps*5)
	rolloutModel := nowModel.Clone().(*stubbington.StubbingtonModel)
	rolloutModel.AutoBasalUpsideCapMult = stubbington.DefaultRolloutAutoBasalCapMult
	rolloutModel.OP5StateOverride = ""
	pureODEForecast := filter.RolloutModelWithSchedule(rolloutModel, horizonSteps, futureSched, mode)

	forecastEnKF := snap.EnKF.Clone()
	forecastEnKF.SetAutoBasalUpsideCapMult(stubbington.DefaultRolloutAutoBasalCapMult)
	forecastEnKF.ClearOP5StateOverride()
	forecast := make([]ForecastPoint, 0, horizonSteps+1)
	forecastIOB := make([]float64, 0, horizonSteps+1)
	forecastCOB := make([]float64, 0, horizonSteps+1)
	fluxTimeline := make([]FluxPoint, 0, len(snap.HistoryFlux)+fluxHorizonSteps+1)
	fluxTimeline = append(fluxTimeline, snap.HistoryFlux...)
	cNow, iNow := ExtractFluxRatesMgDlMin(nowModel)
	fluxTimeline = append(fluxTimeline, MakeFluxPoint(now, 0, cNow, iNow))

	forecast = append(forecast, ForecastPoint{
		Timestamp: now.Format(time.RFC3339),
		Mean:      estMean,
		Low:       estLow,
		High:      estHigh,
	})
	forecastIOB = append(forecastIOB, iob)
	forecastCOB = append(forecastCOB, cobGrams)

	for stepIdx := 1; stepIdx <= horizonSteps; stepIdx++ {
		forecastEnKF.ForecastStepWithSchedule((stepIdx-1)*5, 5, futureSched)
		fMean, fLow, fHigh, fIOB, fCOB := forecastEnKF.Summary(mode)
		stepTS := now.Add(time.Duration(stepIdx*5) * time.Minute)
		forecast = append(forecast, ForecastPoint{
			Timestamp: stepTS.Format(time.RFC3339),
			Mean:      fMean,
			Low:       fLow,
			High:      fHigh,
		})
		forecastIOB = append(forecastIOB, fIOB)
		forecastCOB = append(forecastCOB, fCOB)
		if stepIdx <= fluxHorizonSteps {
			fPost := forecastEnKF.PosteriorMeanModel()
			cPull, iPull := ExtractFluxRatesMgDlMin(fPost)
			fluxTimeline = append(fluxTimeline, MakeFluxPoint(stepTS, stepIdx*fluxStepMin, cPull, iPull))
		}
	}
	fluxSummary := SummarizeFluxTimeline(fluxTimeline)

	var observedSlopePtr *float64

	trend := "flat"
	hasObservedTrend := false
	if snap.CGMActive {
		cgmMeta := sensorMetaFor("cgm", ActiveDevicesAt(now))
		obsSlope, hasObsSlope := snap.EnKF.ObservedCGMVelocity(now, cgmMeta)
		if !hasObsSlope && snap.PrevAcceptedBG != nil && snap.LastAcceptedBG != nil &&
			isCGM(snap.PrevAcceptedBG.Source) && isCGM(snap.LastAcceptedBG.Source) &&
			now.Sub(snap.LastAcceptedBG.Time).Minutes() <= 20.0*glucose.CadenceScaleOf(cgmMeta) {
			if pairSlope, _, ok := filter.MeasuredPairSlopeMgDlMinMeta(
				snap.PrevAcceptedBG.ValueMgDl, snap.PrevAcceptedBG.Time,
				snap.LastAcceptedBG.ValueMgDl, snap.LastAcceptedBG.Time,
				cgmMeta,
			); ok {
				obsSlope = pairSlope
				hasObsSlope = true
			}
		}
		if hasObsSlope {
			roundedSlope := math.Round(obsSlope*1000.0) / 1000.0
			observedSlopePtr = &roundedSlope
			trend = TrendFromCGMSlope(obsSlope)
			hasObservedTrend = true
		}
	}
	if !hasObservedTrend && len(forecast) > 6 {
		delta30 := forecast[6].Mean - forecast[0].Mean
		switch {
		case delta30 > 15.0:
			trend = "rising_fast"
		case delta30 > 5.0:
			trend = "rising"
		case delta30 < -15.0:
			trend = "falling_fast"
		case delta30 < -5.0:
			trend = "falling"
		}
	}

	needsFingerstick := false
	fingerstickReason := ""
	siteOcclusionSuspected := false
	occlusionReason := ""

	hiProfile := getActivePumpProfile()
	if isCensoredHigh(last.Source) {
		needsFingerstick = true
		fingerstickReason = fmt.Sprintf(
			"Meter read HI (>600 mg/dL) — check ketones and %s; log a numeric BG once below 600 mg/dL.",
			fingerstickSiteNoun(hiProfile),
		)
		siteOcclusionSuspected = true
		if siteTrackingEnabled(hiProfile) {
			occlusionReason = fmt.Sprintf(
				"Meter HI (>600 mg/dL) logged — inspect %s for occlusion.",
				occlusionSitePhrase(hiProfile),
			)
		} else {
			occlusionReason = "Meter HI (>600 mg/dL) logged — check ketones, your insulin pen and injection technique."
		}
	} else {
		switch {
		case estLow < 75.0:
			needsFingerstick = true
			fingerstickReason = "Lower uncertainty bound is approaching hypoglycemia (<75 mg/dL) — check fingerstick now."
		case iob >= 3.0 && (estMean < 230.0 || last.ValueMgDl < 230.0) && (trend == "falling" || trend == "falling_fast"):
			needsFingerstick = true
			fingerstickReason = fmt.Sprintf("High active insulin (%.1fU IOB) while falling — re-check fingerstick in 15–20 min and keep fast carbs nearby.", iob)
		case estHigh > 300.0:
			needsFingerstick = true
			fingerstickReason = fmt.Sprintf(
				"Estimated BG is above 300 mg/dL — check fingerstick, ketones, and %s.",
				fingerstickSiteNoun(getActivePumpProfile()),
			)
		case minutesSinceLastBG > 120.0:
			needsFingerstick = true
			fingerstickReason = fmt.Sprintf("Last BG check was %.0f min ago (>2h) — check fingerstick to re-anchor.", minutesSinceLastBG)
		case uncertaintyPM > 35.0:
			needsFingerstick = true
			fingerstickReason = fmt.Sprintf("Model uncertainty is wide (±%.0f mg/dL) — check fingerstick to narrow estimate.", uncertaintyPM)
		}

		egpDrift := nowEGPOffset
		ismRatio := nowISMRatio

		occNoun, occHint := occlusionWording(getActivePumpProfile())
		// Empirical occlusion / severe resistance check using actual measured boluses & BG deltas
		occlusionExcl, _ := GetExclusionWindowsInRange(now.Add(-4*time.Hour), now.Add(5*time.Minute))
		var priorBolusU, earlierBG float64
		hasEarlierBG := false
		bolusWindowStart := now.Add(-4 * time.Hour)
		bolusWindowEnd := now.Add(-45 * time.Minute)
		earlierBGEnd := last.Timestamp.Add(-45 * time.Minute)
		for _, step := range simHistory {
			ts, err := time.Parse(time.RFC3339, step.Timestamp)
			if err != nil {
				continue
			}
			if step.ActiveInsulin > 0 && !ts.Before(bolusWindowStart) && !ts.After(bolusWindowEnd) &&
				!IsTimestampExcludedByReasons(ts, occlusionExcl, "site_leak", "occlusion") {
				priorBolusU += step.ActiveInsulin
			}
			if !hasEarlierBG && step.HasBG && step.BGError > 0 && !ts.Before(bolusWindowStart) && !ts.After(earlierBGEnd) {
				earlierBG = step.BGError
				hasEarlierBG = true
			}
		}

		if last.ValueMgDl > 250.0 && cobGrams < 25.0 && priorBolusU >= 4.0 &&
			hasEarlierBG && (earlierBG-last.ValueMgDl) < 30.0 {
			siteOcclusionSuspected = true
			occlusionReason = fmt.Sprintf(
				"Possible %s or insulin resistance: BG stayed at %.0f mg/dL (%+.0f mg/dL vs %.0f) despite %.1fU bolused earlier (est. insulin efficacy %.0f%%) — check %s and ketones.",
				occNoun, last.ValueMgDl, last.ValueMgDl-earlierBG, earlierBG, priorBolusU, ismRatio*100.0, occHint,
			)
		} else if last.ValueMgDl > 250.0 && cobGrams < 25.0 && priorBolusU >= 4.0 && ismRatio < 0.60 {
			siteOcclusionSuspected = true
			occlusionReason = fmt.Sprintf(
				"Possible %s or severe insulin resistance: %.1fU prior insulin achieved only %.0f%% expected efficacy with BG at %.0f mg/dL — check %s and ketones.",
				occNoun, priorBolusU, ismRatio*100.0, last.ValueMgDl, occHint,
			)
		} else if ((estMean > 250.0 || last.ValueMgDl > 250.0) && iob >= 2.5 && cobGrams < 25.0 &&
			(trend == "rising" || trend == "rising_fast" || egpDrift >= 0.45)) ||
			(estHigh > 350.0 && iob >= 2.0 && trend != "falling" && trend != "falling_fast") {
			siteOcclusionSuspected = true
			occlusionReason = fmt.Sprintf(
				"Possible %s: BG elevated with %.1fU IOB and non-falling trend (drift=%+.2f mg/kg/min) — check %s and ketones.",
				occNoun, iob, egpDrift, occHint,
			)
		}
	}

	// Active Value-of-Information (VOI) fingerstick check scheduling combining
	// threshold scan rules, Gauss-Hermite BGRI EVPI, Shannon info gain, and
	// metabolic flux / occlusion signals.
	cgmAgeForVOI := 0.0
	if snap.MinutesSinceLastCGM != nil {
		cgmAgeForVOI = *snap.MinutesSinceLastCGM
	}
	nextCheck := ComputeNextCheckVOI(now, forecast, &last.Timestamp, &VOICheckContext{
		IOB:                 iob,
		COB:                 cobGrams,
		UpcomingCarbsG:      upcoming.UpcomingCarbsG,
		NextMealInMin:       upcoming.NextMealInMin,
		OnlineISMRatio:      nowISMRatio,
		RecentMeanInnov:     nowMeanInnov,
		SiteOcclusionAlert:  siteOcclusionSuspected,
		CGMActive:           snap.CGMActive,
		MinutesSinceLastCGM: cgmAgeForVOI,
	})

	bioStats := ComputeBioStats(BioStatsInput{
		Now:                    now,
		Model:                  nowModel,
		Diag:                   nowDiag,
		EstimatedBG:            estMean,
		UncertaintyPM:          uncertaintyPM,
		IOB:                    iob,
		Forecast:               forecast,
		SiteAgeHours:           siteAgeHoursNow,
		HoursSinceStimulant:    hoursSinceStim,
		EGPOffset:              nowEGPOffset,
		ISMRatio:               nowISMRatio,
		MeanInnovation:         nowMeanInnov,
		SiteOcclusionSuspected: siteOcclusionSuspected,
		HistoryTrajectory:      historyTrajectory,
	})

	bedtimeReadiness := ComputeBedtimeReadiness(BedtimeReadinessInput{
		Now:                now,
		DisplayLoc:         displayLoc,
		Mode:               mode,
		CurrentBG:          &estMean,
		LastBGSource:       last.Source,
		MinutesSinceLastBG: minutesSinceLastBG,
		UncertaintyPM:      uncertaintyPM,
		IOB:                iob,
		COB:                cobGrams,
		Trend:              trend,
		Forecast:           forecast,
		ForecastIOB:        forecastIOB,
		ForecastCOB:        forecastCOB,
		NextCheck:          nextCheck,
		RecentBoluses:      snap.RecentBoluses,
	})

	morningForcing := &MorningForcingTelemetry{
		ADawn:              math.Round(nowDiag.ADawn*1000.0) / 1000.0,
		AFotf:              math.Round(nowDiag.AFotf*1000.0) / 1000.0,
		DawnMult:           math.Round(nowDiag.DawnMult*1000.0) / 1000.0,
		FOTFMult:           math.Round(nowDiag.FOTFMult*1000.0) / 1000.0,
		FOTFActive:         nowDiag.HasWakeTime && nowDiag.MinutesSinceWake > 0 && nowDiag.MinutesSinceWake <= stubbington.FOTFMaxDurationMin,
		ActiveCaffeineMg:   math.Round(nowDiag.ActiveCaffeineMg*10.0) / 10.0,
		CaffeineNorm:       math.Round(nowDiag.CaffeineNorm*1000.0) / 1000.0,
		CaffeineISFactor:   math.Round(nowDiag.CaffeineISFactor*1000.0) / 1000.0,
		CaffeineEGPMult:    math.Round(nowDiag.CaffeineEGPMult*1000.0) / 1000.0,
		ActiveAlcoholGrams: math.Round(nowDiag.ActiveAlcoholGrams*10.0) / 10.0,
		AlcoholEGPFactor:   math.Round(nowDiag.AlcoholEGPFactor*1000.0) / 1000.0,
	}
	if snap.WakeTime != nil {
		wakeStr := snap.WakeTime.UTC().Format(time.RFC3339)
		minWake := math.Round(nowDiag.MinutesSinceWake*10.0) / 10.0
		morningForcing.WakeTimeUTC = &wakeStr
		morningForcing.MinutesSinceWake = &minWake
	}

	lastBGVal := last.ValueMgDl
	resp := &CurrentStateResponse{
		Mode:                   mode,
		LastBG:                 &lastBGVal,
		LastBGTimestamp:        last.Timestamp.Format(time.RFC3339),
		LastBGSource:           last.Source,
		MinutesSinceLastBG:     minutesSinceLastBG,
		CGMActive:              snap.CGMActive,
		MinutesSinceLastCGM:    snap.MinutesSinceLastCGM,
		EstimatedBG:            &estMean,
		EstimatedBGLow:         &estLow,
		EstimatedBGHigh:        &estHigh,
		UncertaintyPM:          uncertaintyPM,
		IOB:                    iob,
		COB:                    cobGrams,
		Trend:                  trend,
		ObservedSlopeMgDlMin:   observedSlopePtr,
		NeedsFingerstick:       needsFingerstick,
		FingerstickReason:      fingerstickReason,
		SiteOcclusionSuspected: siteOcclusionSuspected,
		OcclusionReason:        occlusionReason,
		BioStats:               bioStats,
		HistoryTrajectory:      historyTrajectory,
		Forecast:               forecast,
		NextCheck:              nextCheck,
		UpcomingCarbsG:         upcoming.UpcomingCarbsG,
		NextMealInMin:          upcoming.NextMealInMin,
		UpcomingBolusU:         upcoming.UpcomingBolusU,
		NextBolusInMin:         upcoming.NextBolusInMin,
		PureODEForecast:        pureODEForecast,
		BedtimeReadiness:       bedtimeReadiness,
		FluxTimeline:           fluxTimeline,
		FluxSummary:            fluxSummary,
		MorningForcing:         morningForcing,
	}
	return resp, nil
}

// TrendFromCGMSlope maps an observed CGM rate of change (mg/dL/min) to the
// dashboard trend arrow label.
func TrendFromCGMSlope(slopeMgDlMin float64) string {
	if math.IsNaN(slopeMgDlMin) || math.IsInf(slopeMgDlMin, 0) {
		return "flat"
	}
	switch {
	case slopeMgDlMin > 2.0:
		return "rising_fast"
	case slopeMgDlMin > 0.5:
		return "rising"
	case slopeMgDlMin < -2.0:
		return "falling_fast"
	case slopeMgDlMin < -0.5:
		return "falling"
	default:
		return "flat"
	}
}

// ComputeClinicalIOB calculates remaining pharmacodynamic Insulin on Board (Units)
// using the standard Loop / OpenAPS exponential insulin action model parameterized
// by time-to-peak (peakMin, e.g. 60m for Fiasp) and duration of insulin action (diaMin, e.g. 300m).
func ComputeClinicalIOB(boluses []rawBolusEvent, now time.Time, peakMin, diaMin float64) float64 {
	if diaMin <= 0 || peakMin <= 0 || peakMin >= 0.5*diaMin {
		return 0
	}
	tau := peakMin * (1.0 - peakMin/diaMin) / (1.0 - 2.0*peakMin/diaMin)
	a := 2.0 * tau / diaMin
	S := 1.0 / (1.0 - a + (1.0+a)*math.Exp(-diaMin/tau))

	var totalIOB float64
	for _, b := range boluses {
		if b.units <= 0 {
			continue
		}
		if b.durationMin > 0 {
			chunkU := b.units / float64(b.durationMin)
			for m := 0; m < b.durationMin; m++ {
				dt := now.Sub(b.ts.Add(time.Duration(m) * time.Minute)).Minutes()
				if dt < 0 || dt >= diaMin {
					continue
				}
				rem := 1.0 - S*(1.0-a)*(((dt*dt)/(tau*diaMin*(1.0-a))-(dt/tau)-1.0)*math.Exp(-dt/tau)+1.0)
				if rem < 0 {
					rem = 0
				} else if rem > 1.0 {
					rem = 1.0
				}
				totalIOB += chunkU * rem
			}
			continue
		}
		dt := now.Sub(b.ts).Minutes()
		if dt < 0 || dt >= diaMin {
			continue
		}
		rem := 1.0 - S*(1.0-a)*(((dt*dt)/(tau*diaMin*(1.0-a))-(dt/tau)-1.0)*math.Exp(-dt/tau)+1.0)
		if rem < 0 {
			rem = 0
		} else if rem > 1.0 {
			rem = 1.0
		}
		totalIOB += b.units * rem
	}
	return math.Round(totalIOB*100.0) / 100.0
}

type LogBGRequest struct {
	ValueMgDl    float64 `json:"value_mgdl"`
	Source       string  `json:"source"`
	Trend        string  `json:"trend"`
	Timestamp    string  `json:"timestamp"`
	CensoredHigh bool    `json:"censored_high,omitempty"`
}

// canonicalManualBGSource maps an optional /api/log/bg source payload to the
// canonical stored source string via glucose.NormalizeSource (provider/pump
// plan step 3.4). Unlike the collector ingest path (canonicalBGSource), an
// empty source stays "fingerstick": this endpoint logs manual meter
// readings, so the previous default must not change. Unknown values
// normalize to "cgm" — matching NormalizeSource's legacy-row contract — so
// no non-contract string is ever persisted.
func canonicalManualBGSource(s string) string {
	if s == "" {
		return glucose.SourceFingerstick
	}
	kind, censor := glucose.NormalizeSource(s)
	switch {
	case kind == glucose.KindBGM && censor == glucose.CensorHigh:
		return glucose.SourceFingerstickHI
	case kind == glucose.KindBGM:
		return glucose.SourceFingerstick
	default:
		return glucose.SourceCGM
	}
}

func handleLogBG(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var req LogBGRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	source := req.Source
	if req.CensoredHigh || isCensoredHigh(source) {
		req.ValueMgDl = 600.0
		source = glucose.SourceFingerstickHI
		req.Trend = "HI"
	} else {
		if req.ValueMgDl < 20.0 || req.ValueMgDl > 600.0 {
			http.Error(w, "value_mgdl must be between 20 and 600", http.StatusBadRequest)
			return
		}
		// Manual fingerstick provider (provider/pump plan step 3.4): the
		// stored source is routed through the same NormalizeSource contract
		// as the collector ingest path, keeping the 20-600 validation range
		// and the fingerstick_hi (HI) handling above untouched.
		source = canonicalManualBGSource(source)
	}
	ts := time.Now().UTC()
	if req.Timestamp != "" {
		if parsed, err := parseFlexibleTimestamp(req.Timestamp); err == nil {
			ts = parsed
		}
	}
	if err := LogBGReading(ts, req.ValueMgDl, source, req.Trend); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	invalidateOptCache()

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]interface{}{
		"status":     "ok",
		"value_mgdl": req.ValueMgDl,
		"source":     source,
		"timestamp":  ts.Format(time.RFC3339),
	})
}

func handleGetCurrentState(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var displayLoc *time.Location
	if rawTZ := r.URL.Query().Get("tz_offset"); rawTZ != "" {
		if tzOffsetMin, err := strconv.Atoi(rawTZ); err == nil && tzOffsetMin >= -840 && tzOffsetMin <= 840 {
			displayLoc = time.FixedZone("ClientLocal", -tzOffsetMin*60)
		}
	}
	resp, err := ComputeCurrentStateWithLoc(GetPatientWeightKg(), displayLoc)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(resp)
}
