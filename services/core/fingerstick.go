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
