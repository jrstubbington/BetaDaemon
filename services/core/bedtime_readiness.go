package main

import (
	"fmt"
	"math"
	"time"

	"betadaemon/pkg/delivery"
)

// BedtimeReadiness summarizes whether it is safe to go to sleep right now based
// on active insulin, remaining carbs, extended boluses, glucose trend, 4h trajectory,
// and sensor/EnKF uncertainty state.
type BedtimeReadiness struct {
	Status             string   `json:"status"`                         // "green" | "amber" | "red"
	Headline           string   `json:"headline"`                       // Short actionable 1-line verdict
	Reasons            []string `json:"reasons"`                        // Concise factor chips (always non-nil)
	SuggestedRecheckAt string   `json:"suggested_recheck_at,omitempty"` // RFC3339 UTC timestamp
	EstimatedClearAt   string   `json:"estimated_clear_at,omitempty"`   // RFC3339 UTC timestamp
}

// ActiveExtendedBolus describes a multi-minute extended bolus currently delivering at Now.
type ActiveExtendedBolus struct {
	StartTime      time.Time
	EndTime        time.Time
	TotalUnits     float64
	RemainingUnits float64
	DurationMin    int
}

// BedtimeReadinessInput provides the live metabolic, forecast, and sensor context
// used to evaluate overnight bedtime readiness.
type BedtimeReadinessInput struct {
	Now                time.Time
	DisplayLoc         *time.Location // Optional; defaults to time.Local when nil
	Mode               string         // "cgm" | "fingerstick" | "no_data"
	CurrentBG          *float64       // EstimatedBG (or fallback LastBG)
	LastBGSource       string         // "cgm" | "fingerstick" | "fingerstick_hi" | ""
	MinutesSinceLastBG float64
	UncertaintyPM      float64
	IOB                float64
	COB                float64
	Trend              string // "flat" | "rising" | "rising_fast" | "falling" | "falling_fast" | "unknown"
	Forecast           []ForecastPoint
	ForecastIOB        []float64 // Optional parallel to Forecast (from EnKF rollout)
	ForecastCOB        []float64 // Optional parallel to Forecast (from EnKF rollout)
	NextCheck          NextCheck
	RecentBoluses      []rawBolusEvent
}

func findActiveExtendedBoluses(boluses []rawBolusEvent, now time.Time) []ActiveExtendedBolus {
	var active []ActiveExtendedBolus
	for _, b := range boluses {
		if b.units <= 0 || b.durationMin <= 0 {
			continue
		}
		endTime := b.ts.Add(time.Duration(b.durationMin) * time.Minute)
		if !b.ts.After(now) && endTime.After(now) {
			remMin := endTime.Sub(now).Minutes()
			remUnits := b.units * (remMin / float64(b.durationMin))
			active = append(active, ActiveExtendedBolus{
				StartTime:      b.ts.UTC(),
				EndTime:        endTime.UTC(),
				TotalUnits:     b.units,
				RemainingUnits: remUnits,
				DurationMin:    b.durationMin,
			})
		}
	}
	return active
}

func formatBedtimeClock(t time.Time, loc *time.Location) string {
	if loc == nil {
		loc = time.Local
	}
	return t.In(loc).Format("3:04 PM")
}

func formatBedtimeTrend(trend string) string {
	switch trend {
	case "flat":
		return "Steady"
	case "rising":
		return "Rising"
	case "rising_fast":
		return "Rising fast"
	case "falling":
		return "Falling"
	case "falling_fast":
		return "Falling fast"
	default:
		return "Unknown trend"
	}
}

func forecastStepTime(now time.Time, pt ForecastPoint, idx int) time.Time {
	if pt.Timestamp != "" {
		if ts, err := parseFlexibleTimestamp(pt.Timestamp); err == nil {
			return ts.UTC()
		}
	}
	return now.Add(time.Duration(idx*5) * time.Minute).UTC()
}

// ComputeBedtimeReadiness evaluates whether it is safe to sleep right now using
// conservative thresholds, especially during CGM gaps.
func ComputeBedtimeReadiness(in BedtimeReadinessInput) *BedtimeReadiness {
	now := in.Now.UTC()
	if now.IsZero() {
		now = time.Now().UTC()
	}
	loc := in.DisplayLoc
	if loc == nil {
		loc = time.Local
	}

	hasBG := in.CurrentBG != nil && *in.CurrentBG > 0 && !math.IsNaN(*in.CurrentBG) && !math.IsInf(*in.CurrentBG, 0)
	bg := 0.0
	if hasBG {
		bg = *in.CurrentBG
	}

	if in.Mode == "no_data" || !hasBG {
		return &BedtimeReadiness{
			Status:             "red",
			Headline:           "Hold off — no recent BG reading; check fingerstick before sleep",
			Reasons:            []string{"No BG data (>24h)"},
			SuggestedRecheckAt: now.Format(time.RFC3339),
		}
	}

	activeExt := findActiveExtendedBoluses(in.RecentBoluses, now)
	var latestExtEnd time.Time
	var totalExtUnits, remExtUnits float64
	for _, eb := range activeExt {
		totalExtUnits += eb.TotalUnits
		remExtUnits += eb.RemainingUnits
		if eb.EndTime.After(latestExtEnd) {
			latestExtEnd = eb.EndTime
		}
	}

	// Scan 0..4h forecast for nadir and 0..6h forecast for last <80 mg/dL step.
	nadir4h := math.Inf(1)
	var nadir4hTime time.Time
	hasForecast4h := false
	var lastSub80Time time.Time
	for i, pt := range in.Forecast {
		if pt.Mean <= 0 || math.IsNaN(pt.Mean) || math.IsInf(pt.Mean, 0) {
			continue
		}
		stepT := forecastStepTime(now, pt, i)
		offsetMin := stepT.Sub(now).Minutes()
		if offsetMin < -1e-6 {
			continue
		}
		if pt.Mean < 80.0 && offsetMin <= 360.0 {
			if stepT.After(lastSub80Time) {
				lastSub80Time = stepT
			}
		}
		if offsetMin <= 240.0 {
			if !hasForecast4h || pt.Mean < nadir4h {
				nadir4h = pt.Mean
				nadir4hTime = stepT
				hasForecast4h = true
			}
		}
	}
	_ = nadir4hTime

	isCGMGap := in.Mode != "cgm"
	hasRecentFingerstick := (in.LastBGSource == "fingerstick" || in.LastBGSource == "fingerstick_hi") &&
		in.MinutesSinceLastBG <= 30.0
	isFalling := in.Trend == "falling" || in.Trend == "falling_fast"
	wideUncertainty := in.UncertaintyPM >= 30.0 && !hasRecentFingerstick

	// Tier classification (strictly matching clinical rules).
	redLowNow := bg < 75.0
	redNadir4h := hasForecast4h && nadir4h < 75.0
	redExtBolus := len(activeExt) > 0
	redHighIOBFalling := in.IOB >= 5.0 && isFalling
	redHighLoadCGMGap := in.IOB >= 5.0 && in.COB >= 60.0 && isCGMGap
	isRed := redLowNow || redNadir4h || redExtBolus || redHighIOBFalling || redHighLoadCGMGap

	amberModIOB := in.IOB >= 2.0
	amberRemCOB := in.COB >= 25.0
	amberBGOutOfRange := bg < 95.0 || bg > 220.0
	amberNadirSub80 := hasForecast4h && nadir4h < 80.0
	amberFallingFast := in.Trend == "falling_fast"
	isAmber := !isRed && (amberModIOB || amberRemCOB || wideUncertainty || amberBGOutOfRange || amberNadirSub80 || amberFallingFast)

	status := "green"
	if isRed {
		status = "red"
	} else if isAmber {
		status = "amber"
	}

	// Build concise reason chips.
	reasons := make([]string, 0, 6)
	if status == "green" {
		reasons = append(reasons, fmt.Sprintf("BG %.0f mg/dL · %s", bg, formatBedtimeTrend(in.Trend)))
		reasons = append(reasons, fmt.Sprintf("IOB %.1fU · COB %.0fg", in.IOB, in.COB))
		if hasForecast4h {
			reasons = append(reasons, fmt.Sprintf("4h nadir %.0f mg/dL", nadir4h))
		}
		return &BedtimeReadiness{
			Status:   "green",
			Headline: "Steady & clear — safe to sleep",
			Reasons:  reasons,
		}
	}

	if redExtBolus {
		reasons = append(reasons, fmt.Sprintf("Extended %.1fU · ends %s", totalExtUnits, formatBedtimeClock(latestExtEnd, loc)))
	}
	if redLowNow {
		reasons = append(reasons, fmt.Sprintf("Low BG %.0f mg/dL", bg))
	} else if bg < 95.0 {
		reasons = append(reasons, fmt.Sprintf("BG %.0f mg/dL (<95)", bg))
	} else if bg > 220.0 {
		reasons = append(reasons, fmt.Sprintf("High BG %.0f mg/dL (>220)", bg))
	}
	if amberNadirSub80 {
		reasons = append(reasons, fmt.Sprintf("4h nadir %.0f mg/dL", nadir4h))
	}
	if amberModIOB {
		reasons = append(reasons, fmt.Sprintf("IOB %.1fU", in.IOB))
	}
	if amberRemCOB {
		reasons = append(reasons, fmt.Sprintf("COB %.0fg", in.COB))
	}
	if isCGMGap && (redHighLoadCGMGap || redExtBolus || wideUncertainty) {
		reasons = append(reasons, "CGM gap (no alarms)")
	}
	if in.Trend == "falling_fast" {
		reasons = append(reasons, "Falling fast")
	} else if in.Trend == "falling" && in.IOB >= 2.0 {
		reasons = append(reasons, "Falling trend")
	}
	if wideUncertainty {
		reasons = append(reasons, fmt.Sprintf("Uncertainty ±%.0f mg/dL", in.UncertaintyPM))
	}
	if len(reasons) == 0 {
		reasons = append(reasons, fmt.Sprintf("BG %.0f mg/dL", bg))
	}

	// Determine suggested_recheck_at (UTC).
	var nextCheckTime time.Time
	if in.NextCheck.SuggestedTime != "" {
		if parsed, err := parseFlexibleTimestamp(in.NextCheck.SuggestedTime); err == nil {
			nextCheckTime = parsed.UTC()
		}
	}

	var suggestedRecheck time.Time
	if redExtBolus {
		if !nextCheckTime.IsZero() && !nextCheckTime.After(latestExtEnd) {
			suggestedRecheck = nextCheckTime
		} else {
			suggestedRecheck = latestExtEnd
		}
	} else if !nextCheckTime.IsZero() {
		suggestedRecheck = nextCheckTime
	} else if redLowNow {
		suggestedRecheck = now
	} else if isRed {
		suggestedRecheck = now.Add(15 * time.Minute)
	} else {
		suggestedRecheck = now.Add(30 * time.Minute)
	}
	if suggestedRecheck.Before(now) {
		suggestedRecheck = now
	}

	// Determine estimated_clear_at (UTC).
	estimatedClear := computeEstimatedClearAt(
		now,
		latestExtEnd,
		lastSub80Time,
		in.IOB,
		in.COB,
		amberNadirSub80,
		in.Forecast,
		in.ForecastIOB,
		in.ForecastCOB,
		in.RecentBoluses,
	)

	// Build actionable 1-line headline.
	recheckPhrase := "check BG now"
	if suggestedRecheck.Sub(now) > time.Minute {
		recheckPhrase = fmt.Sprintf("recheck at %s", formatBedtimeClock(suggestedRecheck, loc))
	}

	var headline string
	if isRed {
		switch {
		case redLowNow:
			headline = "Hold off — glucose is low right now; treat & recheck before sleep"
		case redExtBolus:
			endClock := formatBedtimeClock(latestExtEnd, loc)
			if suggestedRecheck.Before(latestExtEnd) && suggestedRecheck.Sub(now) > time.Minute {
				headline = fmt.Sprintf("Hold off — extended bolus finishes at %s; recheck at %s", endClock, formatBedtimeClock(suggestedRecheck, loc))
			} else if suggestedRecheck.Sub(now) <= time.Minute {
				headline = fmt.Sprintf("Hold off — extended bolus finishes at %s; check BG now", endClock)
			} else {
				headline = fmt.Sprintf("Hold off — extended bolus finishes at %s", endClock)
			}
		case redNadir4h:
			headline = fmt.Sprintf("Hold off — projected 4h nadir %.0f mg/dL; %s", nadir4h, recheckPhrase)
		case redHighIOBFalling:
			headline = fmt.Sprintf("Hold off — high IOB (%.1fU) with falling trend; %s", in.IOB, recheckPhrase)
		default:
			headline = fmt.Sprintf("Hold off — high IOB (%.1fU) & COB (%.0fg) during CGM gap; %s", in.IOB, in.COB, recheckPhrase)
		}
	} else {
		switch {
		case wideUncertainty:
			headline = fmt.Sprintf("Caution — wide uncertainty (±%.0f mg/dL); %s", in.UncertaintyPM, recheckPhrase)
		case bg < 95.0:
			headline = fmt.Sprintf("Caution — BG %.0f mg/dL is near low threshold; %s", bg, recheckPhrase)
		case bg > 220.0:
			headline = fmt.Sprintf("Caution — BG %.0f mg/dL is elevated; %s", bg, recheckPhrase)
		case amberNadirSub80:
			headline = fmt.Sprintf("Caution — 4h trajectory dips to %.0f mg/dL; %s", nadir4h, recheckPhrase)
		case amberModIOB && amberRemCOB:
			headline = fmt.Sprintf("Caution — active IOB (%.1fU) & COB (%.0fg); %s", in.IOB, in.COB, recheckPhrase)
		case amberModIOB:
			headline = fmt.Sprintf("Caution — active IOB (%.1fU) still clearing; %s", in.IOB, recheckPhrase)
		case amberRemCOB:
			headline = fmt.Sprintf("Caution — %.0fg carbs still absorbing; %s", in.COB, recheckPhrase)
		default:
			headline = fmt.Sprintf("Caution — glucose falling fast; %s", recheckPhrase)
		}
	}

	var clearStr string
	if !estimatedClear.IsZero() && estimatedClear.After(now) {
		clearStr = estimatedClear.UTC().Format(time.RFC3339)
	}

	_ = remExtUnits
	return &BedtimeReadiness{
		Status:             status,
		Headline:           headline,
		Reasons:            reasons,
		SuggestedRecheckAt: suggestedRecheck.UTC().Format(time.RFC3339),
		EstimatedClearAt:   clearStr,
	}
}

func computeEstimatedClearAt(
	now time.Time,
	latestExtEnd time.Time,
	lastSub80Time time.Time,
	currentIOB float64,
	currentCOB float64,
	hasNadirSub80 bool,
	forecast []ForecastPoint,
	forecastIOB []float64,
	forecastCOB []float64,
	recentBoluses []rawBolusEvent,
) time.Time {
	var clearAt time.Time
	bump := func(candidate time.Time) {
		if candidate.After(clearAt) {
			clearAt = candidate
		}
	}

	if !latestExtEnd.IsZero() && latestExtEnd.After(now) {
		bump(latestExtEnd)
	}

	needsMetabolicSettle := !latestExtEnd.IsZero() || currentIOB >= 2.0 || currentCOB >= 25.0 || hasNadirSub80
	if !needsMetabolicSettle {
		return clearAt
	}

	// First try scanning the rolled-out EnKF forecast trajectory + parallel IOB/COB arrays.
	hasParallelArrays := len(forecast) > 0 && len(forecastIOB) == len(forecast) && len(forecastCOB) == len(forecast)
	if hasParallelArrays {
		// Precompute suffix minimum of Mean >= 80 mg/dL from each index i onward.
		suffixSafe := make([]bool, len(forecast))
		safe := true
		for i := len(forecast) - 1; i >= 0; i-- {
			if forecast[i].Mean > 0 && forecast[i].Mean < 80.0 {
				safe = false
			}
			suffixSafe[i] = safe
		}
		for i, pt := range forecast {
			stepT := forecastStepTime(now, pt, i)
			if stepT.Before(now) {
				continue
			}
			if !latestExtEnd.IsZero() && stepT.Before(latestExtEnd) {
				continue
			}
			stepIOB := forecastIOB[i]
			if len(recentBoluses) > 0 {
				if clinIOB := ComputeClinicalIOB(recentBoluses, stepT, delivery.Fiasp().PeakMin, delivery.Fiasp().DIAMin); clinIOB > stepIOB {
					stepIOB = clinIOB
				}
			}
			if stepIOB < 2.0 && forecastCOB[i] < 25.0 && suffixSafe[i] {
				bump(stepT)
				return clearAt
			}
		}
	}

	// Conservative fallback estimates when clearance occurs beyond the 6h rollout
	// or when parallel EnKF IOB/COB arrays are not provided.
	if currentIOB >= 2.0 {
		foundIOBClear := false
		if len(recentBoluses) > 0 {
			for min := 15; min <= 480; min += 15 {
				t := now.Add(time.Duration(min) * time.Minute)
				if !latestExtEnd.IsZero() && t.Before(latestExtEnd) {
					continue
				}
				if ComputeClinicalIOB(recentBoluses, t, delivery.Fiasp().PeakMin, delivery.Fiasp().DIAMin) < 2.0 {
					bump(t)
					foundIOBClear = true
					break
				}
			}
		}
		if !foundIOBClear {
			// Exponential fallback (~75m half-life for rapid analog, capped at 6h).
			rawMin := 75.0 * math.Log2(currentIOB/2.0)
			if rawMin < 15.0 {
				rawMin = 15.0
			}
			if rawMin > 360.0 {
				rawMin = 360.0
			}
			roundedMin := int(math.Ceil(rawMin/5.0) * 5.0)
			bump(now.Add(time.Duration(roundedMin) * time.Minute))
		}
	}

	if currentCOB >= 25.0 {
		// Conservative ~30 g/hr (0.5 g/min) gastric absorption estimate, capped at 6h.
		rawMin := (currentCOB - 25.0) / 0.5
		if rawMin < 15.0 {
			rawMin = 15.0
		}
		if rawMin > 360.0 {
			rawMin = 360.0
		}
		roundedMin := int(math.Ceil(rawMin/5.0) * 5.0)
		bump(now.Add(time.Duration(roundedMin) * time.Minute))
	}

	if hasNadirSub80 && !lastSub80Time.IsZero() {
		bump(lastSub80Time.Add(30 * time.Minute))
	}

	return clearAt
}
