package main

import (
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"time"

	"betadaemon/core/filter"
)

const (
	// Beyond these tracking horizons, site/sensor logs are stale leftovers from an older wear cycle
	// rather than an active 4,000-hour pod or 160-day sensor.
	maxTrackedSiteAgeHours   = 168.0 // 7 days
	maxTrackedSensorAgeHours = 360.0 // 15 days
)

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
	Mode               string          `json:"mode"` // "cgm", "fingerstick", "no_data"
	LastBG             *float64        `json:"last_bg"`
	LastBGTimestamp    string          `json:"last_bg_timestamp,omitempty"`
	LastBGSource       string          `json:"last_bg_source,omitempty"`
	MinutesSinceLastBG float64         `json:"minutes_since_last_bg"`
	EstimatedBG        *float64        `json:"estimated_bg"`
	EstimatedBGLow     *float64        `json:"estimated_bg_low"`
	EstimatedBGHigh    *float64        `json:"estimated_bg_high"`
	UncertaintyPM      float64         `json:"uncertainty_pm"`
	IOB                float64         `json:"iob"`
	COB                float64         `json:"cob"`
	Trend                  string          `json:"trend"`
	NeedsFingerstick       bool            `json:"needs_fingerstick"`
	FingerstickReason      string          `json:"fingerstick_reason"`
	SiteOcclusionSuspected bool            `json:"site_occlusion_suspected"`
	OcclusionReason        string          `json:"occlusion_reason,omitempty"`
	BioStats               *BioStatSuite   `json:"bio_stats,omitempty"`
	HistoryTrajectory      []ForecastPoint `json:"history_trajectory"`
	Forecast               []ForecastPoint `json:"forecast"`
	NextCheck              NextCheck       `json:"next_check"`
}

// NextCheck recommends when the user should take their next high-value
// fingerstick check (active sensing), derived from the EnKF forecast cone.
type NextCheck struct {
	MinutesFromNow int    `json:"minutes_from_now"`
	SuggestedTime  string `json:"suggested_time"`
	Reason         string `json:"reason"`
	Urgency        string `json:"urgency"` // "high" | "medium" | "low"
}

// ComputeNextCheck scans the forward 5-minute forecast horizon (up to +180 min)
// using per-step EnKF ensemble percentiles (p10 = Low, p50 = Mean, p90 = High)
// and returns the earliest step matching, in priority order:
//  1. Hypo floor: p10 <= 80 → urgency "high"
//  2. Rapid drop: (p50[t]-p50[t-3])/15 <= -1.5 while p50 < 180 → urgency "high"
//  3. Uncertainty widening: p90-p10 >= 75 → urgency "medium"
//  4. Hyperglycemia / rising: p50 >= 220, or p50 >= 200 with a positive 15-min
//     slope (p50[t] > p50[t-3]), gated on the last check being >= 60 min old
//     → urgency "medium"
// falling back to a coasting check anchored to the last fingerstick check:
// remaining = max(0, 180 - minutes_since_last_check), or a plain +180 min
// when no last check is known (urgency "low").
// minutes_from_now is clamped to at least 15 — except when p10[0] <= 80,
// which demands an immediate check (reason "Check now"), a Rule 4 trigger
// at t == 0 (p50 already >= 220 now), which also demands an immediate
// check, and the coasting fallback, which may be 0 (the frontend renders
// 0 as "Check now").
func ComputeNextCheck(now time.Time, forecast []ForecastPoint, lastCheck *time.Time) NextCheck {
	if len(forecast) > 0 && forecast[0].Low <= 80.0 {
		return NextCheck{
			MinutesFromNow: 0,
			SuggestedTime:  now.Format(time.RFC3339),
			Reason:         "Check now",
			Urgency:        "high",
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

	// Rule 4 (hyperglycemia) can trigger at t == 0 when p50 is already
	// >= 220 now: demand an immediate check instead of clamping t*5 to a
	// 15-minute minimum, which would otherwise slide the suggested check
	// forward forever on an unchanged elevated forecast (the frontend
	// renders minutes_from_now == 0 as "Check now"). The rising-slope
	// branch needs t >= 3, so only the flat >= 220 arm applies here.
	if len(forecast) > 0 && forecast[0].Mean >= 220.0 &&
		(minutesSinceLastCheck < 0 || minutesSinceLastCheck >= 60) {
		return NextCheck{
			MinutesFromNow: 0,
			SuggestedTime:  now.Format(time.RFC3339),
			Reason:         "Elevated / rising — verify before correcting",
			Urgency:        "medium",
		}
	}

	const maxSteps = 36 // +180 min at 5-minute resolution
	scan := forecast
	if len(scan) > maxSteps+1 {
		scan = scan[:maxSteps+1]
	}

	for t := 1; t < len(scan); t++ {
		// 15-min slope term for the rising branch of the hyperglycemia rule.
		rising := t >= 3 && scan[t].Mean > scan[t-3].Mean
		switch {
		case scan[t].Low <= 80.0:
			return nextCheckAt(now, t*5, "Approaching low risk (p10 ≤ 80)", "high")
		case t >= 3 && (scan[t].Mean-scan[t-3].Mean)/15.0 <= -1.5 && scan[t].Mean < 180.0:
			return nextCheckAt(now, t*5, "Rapid drop (≥ 1.5 mg/dL/min)", "high")
		case scan[t].High-scan[t].Low >= 75.0:
			return nextCheckAt(now, t*5, "Uncertainty cone widening", "medium")
		case (scan[t].Mean >= 220.0 || (scan[t].Mean >= 200.0 && rising)) &&
			// 60-min staleness gate so a freshly verified high is not nagged.
			// When the last check is unknown, we skip the gate and let the
			// elevated / rising trajectory speak for itself.
			(minutesSinceLastCheck < 0 || minutesSinceLastCheck >= 60):
			return nextCheckAt(now, t*5, "Elevated / rising — verify before correcting", "medium")
		}
	}

	// Coasting fallback anchored to the last fingerstick check: whatever
	// remains of the 180-min re-check window, floored at 0 (never clamped
	// to 15 — the frontend renders 0 as "Check now").
	coastRemaining := 180
	if minutesSinceLastCheck >= 0 {
		coastRemaining = 180 - minutesSinceLastCheck
		if coastRemaining < 0 {
			coastRemaining = 0
		}
	}
	// A gently descending current trajectory (15-min slope < -0.3 mg/dL/min)
	// while safely above the hypo floor (p10 > 80, the same threshold the
	// scan rules use) is "Descending safely" rather than "Stable", so the
	// copy does not clash with the Falling / Falling Fast trend messaging.
	reason := "Stable trajectory — coasting"
	if len(forecast) >= 4 && forecast[0].Low > 80.0 {
		if slope := (forecast[3].Mean - forecast[0].Mean) / 15.0; slope < -0.3 {
			reason = "Descending safely — coasting"
		}
	}
	return NextCheck{
		MinutesFromNow: coastRemaining,
		SuggestedTime:  now.Add(time.Duration(coastRemaining) * time.Minute).Format(time.RFC3339),
		Reason:         reason,
		Urgency:        "low",
	}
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
		Reason:          reason,
		Urgency:         urgency,
	}
}

// ComputeCurrentState propagates a 15-member deterministic Square-Root Ensemble Kalman Filter
// (EnKF) from recent history, assimilating sparse fingersticks or CGM readings with distinct
// observation operators to estimate current BG, uncertainty, IOB, COB, and a 6-hour forecast cone.
func ComputeCurrentState(weight float64) (*CurrentStateResponse, error) {
	now := time.Now().UTC()
	last, err := GetLatestBGReading()
	if err != nil {
		return nil, err
	}

	if last == nil || now.Sub(last.Timestamp) > 24*time.Hour {
		reason := "No blood glucose reading in the last 24 hours — log a fingerstick reading to anchor the model."
		return &CurrentStateResponse{
			Mode:              "no_data",
			Trend:             "unknown",
			NeedsFingerstick:  true,
			FingerstickReason: reason,
			HistoryTrajectory: []ForecastPoint{},
			Forecast:          []ForecastPoint{},
			NextCheck: NextCheck{
				MinutesFromNow: 0,
				SuggestedTime:  now.Format(time.RFC3339),
				Reason:          "No BG data in the last 24 hours — log a fingerstick now",
				Urgency:         "high",
			},
		}, nil
	}

	minutesSinceLastBG := now.Sub(last.Timestamp).Minutes()
	if minutesSinceLastBG < 0 {
		minutesSinceLastBG = 0
	}

	mode := "fingerstick"
	if last.Source == "cgm" && minutesSinceLastBG <= 20.0 {
		mode = "cgm"
	}

	// Fetch enough history to cover at least 2h prior to the latest BG (clamped to [8, 26] hours).
	fetchHours := int(math.Ceil(minutesSinceLastBG/60.0)) + 2
	if fetchHours < 8 {
		fetchHours = 8
	}
	if fetchHours > 26 {
		fetchHours = 26
	}
	history := FetchExtendedHistoryFromDB(fetchHours)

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
		if simStartIdx == -1 && ((step.HasBG && step.BGError > 0) || step.ActiveInsulin > 0 || step.CarbsG > 0) {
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
	medicationDoses, _ := GetRecentMedicationDoses(fetchHours + 48)

	enkf := filter.NewEnKF(weight, basalRate, initialTSM, startBG, FetchChampionParameters(), mode == "cgm")

	if len(simHistory) > 0 {
		if t0, err := time.Parse(time.RFC3339, simHistory[0].Timestamp); err == nil {
			var siteAge, sensorAge float64
			if lastSite != nil {
				if age := t0.Sub(lastSite.Timestamp).Hours(); age > 0 && age <= maxTrackedSiteAgeHours {
					siteAge = age
				}
			}
			if lastSensor != nil {
				if age := t0.Sub(lastSensor.Timestamp).Hours(); age > 0 && age <= maxTrackedSensorAgeHours {
					sensorAge = age
				}
			}
			enkf.SetAges(siteAge, sensorAge)
		}
	}

	historyTrajectory := make([]ForecastPoint, 0, 75)
	sixHoursAgo := now.Add(-6 * time.Hour)

	medDoseIdx := 0
	for _, step := range simHistory {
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

		activityLevel := step.StepRate / 120.0
		if activityLevel > 1.0 {
			activityLevel = 1.0
		}

		enkf.PredictStep(step, stepTime, activityLevel)
		if step.HasBG && step.BGError > 0 {
			src := step.BGSource
			if src == "fingerstick_hi" {
				src = "fingerstick"
			} else if src == "" {
				src = mode
			}
			enkf.AssimilateObservation(step.BGError, src)
		}

		if !stepTime.IsZero() && !stepTime.Before(sixHoursAgo) && !stepTime.Before(firstObsTime) && stepTime.Before(now) {
			hMean, hLow, hHigh, _, _ := enkf.Summary(mode)
			historyTrajectory = append(historyTrajectory, ForecastPoint{
				Timestamp: stepTime.Format(time.RFC3339),
				Mean:      hMean,
				Low:       hLow,
				High:      hHigh,
			})
		}
	}

	estMean, estLow, estHigh, iob, cobGrams := enkf.Summary(mode)
	if conn := getDB(); conn != nil {
		startBolusStr := now.Add(-6 * time.Hour).Format("2006-01-02 15:04:05")
		endBolusStr := now.Add(time.Minute).Format("2006-01-02 15:04:05")
		recentBoluses := deduplicateBoluses(queryReportBoluses(conn, startBolusStr, endBolusStr, time.UTC))
		if clinicalIOB := ComputeClinicalIOB(recentBoluses, now, 60.0, 300.0); clinicalIOB > iob {
			iob = clinicalIOB
		}
	}
	uncertaintyPM := (estHigh - estLow) / 2.0
	historyTrajectory = append(historyTrajectory, ForecastPoint{
		Timestamp: now.Format(time.RFC3339),
		Mean:      estMean,
		Low:       estLow,
		High:      estHigh,
	})

	// Capture posterior ODE snapshot at "now" before rolling the ensemble 6h forward.
	nowModel := enkf.PosteriorMeanModel()
	nowDiag := nowModel.GetDiagnostics()
	nowEGPOffset := enkf.MeanEGPOffset()
	nowISMRatio := 1.0
	if enkf.BaseISM > 0 {
		nowISMRatio = enkf.MeanISM() / enkf.BaseISM
	}
	nowMeanInnov := enkf.MeanRecentInnovation()

	siteAgeHoursNow := -1.0
	if lastSite != nil {
		if age := now.Sub(lastSite.Timestamp).Hours(); age >= 0 && age <= maxTrackedSiteAgeHours {
			siteAgeHoursNow = age
		}
	}
	hoursSinceStim := -1.0
	for _, md := range medicationDoses {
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

	// Project 6 hours (72 x 5-min steps) forward
	const horizonSteps = 72
	forecast := make([]ForecastPoint, 0, horizonSteps+1)
	forecast = append(forecast, ForecastPoint{
		Timestamp: now.Format(time.RFC3339),
		Mean:      estMean,
		Low:       estLow,
		High:      estHigh,
	})

	for stepIdx := 1; stepIdx <= horizonSteps; stepIdx++ {
		enkf.ForecastStep(5)
		fMean, fLow, fHigh, _, _ := enkf.Summary(mode)
		forecast = append(forecast, ForecastPoint{
			Timestamp: now.Add(time.Duration(stepIdx*5) * time.Minute).Format(time.RFC3339),
			Mean:      fMean,
			Low:       fLow,
			High:      fHigh,
		})
	}

	// Next high-value fingerstick check (active sensing): scan the forward
	// 5-minute EnKF percentile horizon for hypo risk, rapid drops, a widening
	// uncertainty cone, or an elevated / rising hyperglycemia trajectory and
	// recommend the earliest useful check time, anchoring the coasting
	// fallback to the last logged BG check.
	nextCheck := ComputeNextCheck(now, forecast, &last.Timestamp)

	trend := "flat"
	if len(forecast) > 6 {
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

	if last.Source == "fingerstick_hi" {
		needsFingerstick = true
		fingerstickReason = "Meter read HI (>600 mg/dL) — check ketones and infusion site; log a numeric BG once below 600 mg/dL."
		siteOcclusionSuspected = true
		occlusionReason = "Meter HI (>600 mg/dL) logged — inspect infusion site/pod for occlusion."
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
			fingerstickReason = "Estimated BG is above 300 mg/dL — check fingerstick, ketones, and infusion site."
		case minutesSinceLastBG > 120.0:
			needsFingerstick = true
			fingerstickReason = fmt.Sprintf("Last BG check was %.0f min ago (>2h) — check fingerstick to re-anchor.", minutesSinceLastBG)
		case uncertaintyPM > 35.0:
			needsFingerstick = true
			fingerstickReason = fmt.Sprintf("Model uncertainty is wide (±%.0f mg/dL) — check fingerstick to narrow estimate.", uncertaintyPM)
		}

		egpDrift := enkf.MeanEGPOffset()
		ismRatio := 1.0
		if enkf.BaseISM > 0 {
			ismRatio = enkf.MeanISM() / enkf.BaseISM
		}

		// Empirical occlusion / severe resistance check using actual measured boluses & BG deltas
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
			if step.ActiveInsulin > 0 && !ts.Before(bolusWindowStart) && !ts.After(bolusWindowEnd) {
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
				"Possible infusion site occlusion or insulin resistance: BG stayed at %.0f mg/dL (%+.0f mg/dL vs %.0f) despite %.1fU bolused earlier (est. insulin efficacy %.0f%%) — check pod/cannula and ketones.",
				last.ValueMgDl, last.ValueMgDl-earlierBG, earlierBG, priorBolusU, ismRatio*100.0,
			)
		} else if last.ValueMgDl > 250.0 && cobGrams < 25.0 && priorBolusU >= 4.0 && ismRatio < 0.60 {
			siteOcclusionSuspected = true
			occlusionReason = fmt.Sprintf(
				"Possible infusion site occlusion or severe insulin resistance: %.1fU prior insulin achieved only %.0f%% expected efficacy with BG at %.0f mg/dL — check pod/cannula and ketones.",
				priorBolusU, ismRatio*100.0, last.ValueMgDl,
			)
		} else if ((estMean > 250.0 || last.ValueMgDl > 250.0) && iob >= 2.5 && cobGrams < 25.0 &&
			(trend == "rising" || trend == "rising_fast" || egpDrift >= 0.45)) ||
			(estHigh > 350.0 && iob >= 2.0 && trend != "falling" && trend != "falling_fast") {
			siteOcclusionSuspected = true
			occlusionReason = fmt.Sprintf(
				"Possible infusion site occlusion: BG elevated with %.1fU IOB and non-falling trend (drift=%+.2f mg/kg/min) — check pod/cannula and ketones.",
				iob, egpDrift,
			)
		}
	}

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
	})

	lastBGVal := last.ValueMgDl
	return &CurrentStateResponse{
		Mode:                   mode,
		LastBG:                 &lastBGVal,
		LastBGTimestamp:        last.Timestamp.Format(time.RFC3339),
		LastBGSource:           last.Source,
		MinutesSinceLastBG:     minutesSinceLastBG,
		EstimatedBG:            &estMean,
		EstimatedBGLow:         &estLow,
		EstimatedBGHigh:        &estHigh,
		UncertaintyPM:          uncertaintyPM,
		IOB:                    iob,
		COB:                    cobGrams,
		Trend:                  trend,
		NeedsFingerstick:       needsFingerstick,
		FingerstickReason:      fingerstickReason,
		SiteOcclusionSuspected: siteOcclusionSuspected,
		OcclusionReason:        occlusionReason,
		BioStats:               bioStats,
		HistoryTrajectory:      historyTrajectory,
		Forecast:               forecast,
		NextCheck:              nextCheck,
	}, nil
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
	if req.CensoredHigh || source == "fingerstick_hi" {
		req.ValueMgDl = 600.0
		source = "fingerstick_hi"
		req.Trend = "HI"
	} else {
		if req.ValueMgDl < 20.0 || req.ValueMgDl > 600.0 {
			http.Error(w, "value_mgdl must be between 20 and 600", http.StatusBadRequest)
			return
		}
		if source == "" {
			source = "fingerstick"
		}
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
	doseHistoryMu.Lock()
	lastCacheKey = ""
	doseHistoryMu.Unlock()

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
	resp, err := ComputeCurrentState(81.87)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(resp)
}
