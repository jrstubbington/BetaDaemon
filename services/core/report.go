package main

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"betadaemon/core/filter"
	"betadaemon/core/mpc"
	"betadaemon/core/optimizer"
	"betadaemon/pkg/delivery"
	"betadaemon/pkg/glucose"
)

// EndoReportPeriod describes the time window, timezone, and available DB bounds for the clinical report.
type EndoReportPeriod struct {
	StartDate      string `json:"start_date"`
	EndDate        string `json:"end_date"`
	Days           int    `json:"days"`
	GeneratedAt    string `json:"generated_at"`
	TzOffsetMin    int    `json:"tz_offset_min"`
	DataMode       string `json:"data_mode"` // "cgm", "fingerstick", "hybrid", "empty"
	EarliestDBDate string `json:"earliest_db_date,omitempty"`
	LatestDBDate   string `json:"latest_db_date,omitempty"`
	LatestCGMDate  string `json:"latest_cgm_date,omitempty"`
}

// EndoKPIs contains standardized AGP metrics (ADA/ATTD consensus targets) and tracking totals.
type EndoKPIs struct {
	TotalReadings       int     `json:"total_readings"`
	CGMReadings         int     `json:"cgm_readings"`
	FingerstickReadings int     `json:"fingerstick_readings"`
	HICount             int     `json:"hi_count"`
	ActiveDays          int     `json:"active_days"`
	CGMActivePct        float64 `json:"cgm_active_pct"`
	ChecksPerActiveDay  float64 `json:"checks_per_active_day"`
	MeanBG              float64 `json:"mean_bg"`
	SDBG                float64 `json:"sd_bg"`
	CVPct               float64 `json:"cv_pct"`
	CVReliable          bool    `json:"cv_reliable"`
	GMI                 float64 `json:"gmi"`
	GMIReliable         bool    `json:"gmi_reliable"`
	TBRVeryLowPct       float64 `json:"tbr_very_low_pct"`  // <54
	TBRLowPct           float64 `json:"tbr_low_pct"`       // 54-69
	TBRTotalPct         float64 `json:"tbr_total_pct"`     // <70
	TIRPct              float64 `json:"tir_pct"`           // 70-180
	TARHighPct          float64 `json:"tar_high_pct"`      // 181-250
	TARVeryHighPct      float64 `json:"tar_very_high_pct"` // >250
	TARTotalPct         float64 `json:"tar_total_pct"`     // >180
	AvgDailyBolusU      float64 `json:"avg_daily_bolus_u"`
	AvgDailyBasalU      float64 `json:"avg_daily_basal_u"`
	AvgDailyTDDU        float64 `json:"avg_daily_tdd_u"`
	BasalPct            float64 `json:"basal_pct"`
	BolusPct            float64 `json:"bolus_pct"`
	AvgDailyCarbsG      float64 `json:"avg_daily_carbs_g"`
	TotalMealsLogged    int     `json:"total_meals_logged"`
	TotalBolusesLogged  int     `json:"total_boluses_logged"`
}

// EndoHourlyAGP summarizes glucose percentiles across a 24-hour clock hour.
type EndoHourlyAGP struct {
	Hour   int     `json:"hour"`
	Label  string  `json:"label"`
	Count  int     `json:"count"`
	P10    float64 `json:"p10"`
	P25    float64 `json:"p25"`
	Median float64 `json:"median"`
	P75    float64 `json:"p75"`
	P90    float64 `json:"p90"`
	Mean   float64 `json:"mean"`
}

// EndoBGEntry represents a single capillary fingerstick reading for a day's log.
type EndoBGEntry struct {
	Time   string  `json:"time"`
	Value  float64 `json:"value"`
	Source string  `json:"source"`
}

// EndoMealEntry represents a logged meal entry in a day's clinical log.
type EndoMealEntry struct {
	Time     string  `json:"time"`
	Name     string  `json:"name"`
	CarbsG   float64 `json:"carbs_g"`
	ProteinG float64 `json:"protein_g"`
	FatG     float64 `json:"fat_g"`
}

// EndoBolusEntry represents an insulin bolus dose in a day's clinical log.
type EndoBolusEntry struct {
	Time  string  `json:"time"`
	Units float64 `json:"units"`
	Type  string  `json:"type"`
}

// EndoDailyLog aggregates one local calendar day's readings, meals, boluses, and site changes.
type EndoDailyLog struct {
	Date             string           `json:"date"`
	DayLabel         string           `json:"day_label"`
	CGMCount         int              `json:"cgm_count"`
	FingerstickCount int              `json:"fingerstick_count"`
	HICount          int              `json:"hi_count"`
	MeanBG           float64          `json:"mean_bg"`
	MinBG            float64          `json:"min_bg"`
	MaxBG            float64          `json:"max_bg"`
	TIRPct           float64          `json:"tir_pct"`
	TotalCarbsG      float64          `json:"total_carbs_g"`
	TotalBolusU      float64          `json:"total_bolus_u"`
	MealCount        int              `json:"meal_count"`
	BolusCount       int              `json:"bolus_count"`
	SiteChangeNote   string           `json:"site_change_note,omitempty"`
	Fingersticks     []EndoBGEntry    `json:"fingersticks"`
	Meals            []EndoMealEntry  `json:"meals"`
	Boluses          []EndoBolusEntry `json:"boluses"`
}

// EndoInsight presents one clinical observation in plain English.
type EndoInsight struct {
	ID           string `json:"id"`
	Category     string `json:"category"`
	Severity     string `json:"severity"` // "positive", "warning", "info"
	Title        string `json:"title"`
	Summary      string `json:"summary"`
	Metric       string `json:"metric"`
	PrintTitle   string `json:"print_title,omitempty"`
	PrintSummary string `json:"print_summary,omitempty"`
}

// EndoAGPPoint represents an individual capillary fingerstick reading plotted at exact minute-of-day.
type EndoAGPPoint struct {
	MinuteOfDay int     `json:"minute_of_day"`
	Time        string  `json:"time"`
	Date        string  `json:"date"`
	Value       float64 `json:"value"`
	Source      string  `json:"source"`
}

// EndoEstimatedTIR represents gap-capped EnKF continuous trajectory Time in Ranges
// reconstructed between fingerstick checks to mitigate check-time sampling bias.
type EndoEstimatedTIR struct {
	Available      bool    `json:"available"`
	Method         string  `json:"method"`        // "enkf_47state_continuous"
	MaxGapHours    float64 `json:"max_gap_hours"` // 8.0
	CoveredHours   float64 `json:"covered_hours"`
	CoveredSteps   int     `json:"covered_steps"`
	SpanCount      int     `json:"span_count"`
	MeanBG         float64 `json:"mean_bg"`
	TBRVeryLowPct  float64 `json:"tbr_very_low_pct"`
	TBRLowPct      float64 `json:"tbr_low_pct"`
	TBRTotalPct    float64 `json:"tbr_total_pct"`
	TIRPct         float64 `json:"tir_pct"`
	TIRLowPct      float64 `json:"tir_low_pct"`  // Ensemble p10 TIR across 15 EnKF members
	TIRHighPct     float64 `json:"tir_high_pct"` // Ensemble p90 TIR across 15 EnKF members
	TARHighPct     float64 `json:"tar_high_pct"`
	TARVeryHighPct float64 `json:"tar_very_high_pct"`
	TARTotalPct    float64 `json:"tar_total_pct"`
}

// EndoProfile captures the user's clinical dosing settings (ICR/CF/target) and,
// when a calibrated champion exists, the CF/ICR ratios discovered from the
// calibrated ODE rollout.
type EndoProfile struct {
	ICR      float64 `json:"icr"`       // Insulin-to-carb ratio (g/U)
	CF       float64 `json:"cf"`        // Correction factor (mg/dL/U)
	TargetBG float64 `json:"target_bg"` // Target blood glucose (mg/dL)

	IsCalibrated  bool    `json:"is_calibrated"`
	DiscoveredCF  float64 `json:"discovered_cf"`  // Model-discovered CF (mg/dL/U)
	DiscoveredICR float64 `json:"discovered_icr"` // Model-discovered ICR (g/U)
}

// EndoSparklinePoint represents one point in a 24-hour trajectory sparkline for a single day.
type EndoSparklinePoint struct {
	Hour        int     `json:"hour"`
	MinuteOfDay int     `json:"minute_of_day"`
	Value       float64 `json:"value"`
	Count       int     `json:"count"`
}

// EndoBestDay summarizes the highest-TIR qualifying day within the reporting window.
type EndoBestDay struct {
	Date           string               `json:"date"`
	DayLabel       string               `json:"day_label"`
	ReadingCount   int                  `json:"reading_count"`
	CGMCoveragePct float64              `json:"cgm_coverage_pct"`
	TIRPct         float64              `json:"tir_pct"`
	MeanBG         float64              `json:"mean_bg"`
	CVPct          float64              `json:"cv_pct"`
	TotalCarbsG    float64              `json:"total_carbs_g"`
	TotalBolusU    float64              `json:"total_bolus_u"`
	TotalBasalU    float64              `json:"total_basal_u"`
	TotalInsulinU  float64              `json:"total_insulin_u"`
	Trajectory     []EndoSparklinePoint `json:"trajectory"`
}

// EndoPeriodComparison contains signed deltas (current - prior) against an equal-length prior window.
type EndoPeriodComparison struct {
	PriorStartDate     string   `json:"prior_start_date"`
	PriorEndDate       string   `json:"prior_end_date"`
	PriorDataMode      string   `json:"prior_data_mode"`
	PriorReadings      int      `json:"prior_readings"`
	TIRPctDelta        *float64 `json:"tir_pct_delta,omitempty"`
	TARTotalPctDelta   *float64 `json:"tar_total_pct_delta,omitempty"`
	TBRTotalPctDelta   *float64 `json:"tbr_total_pct_delta,omitempty"`
	MeanBGDelta        *float64 `json:"mean_bg_delta,omitempty"`
	GMIDelta           *float64 `json:"gmi_delta,omitempty"`
	CVPctDelta         *float64 `json:"cv_pct_delta,omitempty"`
	AvgDailyTDDUDelta  *float64 `json:"avg_daily_tdd_u_delta,omitempty"`
	AvgDailyCarbsDelta *float64 `json:"avg_daily_carbs_g_delta,omitempty"`
}

// EndoTimeOfDayBlock aggregates glycemic control metrics for one 6-hour clock block.
type EndoTimeOfDayBlock struct {
	Key          string  `json:"key"`
	Label        string  `json:"label"`
	TimeRange    string  `json:"time_range"`
	ReadingCount int     `json:"reading_count"`
	MeanBG       float64 `json:"mean_bg"`
	TIRPct       float64 `json:"tir_pct"`
	TARPct       float64 `json:"tar_pct"`
	TBRPct       float64 `json:"tbr_pct"`
}

// EndoDayGroupStats aggregates glycemic and intake metrics across a subset of calendar days.
type EndoDayGroupStats struct {
	WindowDays       int     `json:"window_days"`
	ActiveDays       int     `json:"active_days"`
	ReadingCount     int     `json:"reading_count"`
	MealCount        int     `json:"meal_count"`
	BolusCount       int     `json:"bolus_count"`
	TIRPct           float64 `json:"tir_pct"`
	MeanBG           float64 `json:"mean_bg"`
	AvgDailyCarbsG   float64 `json:"avg_daily_carbs_g"`
	AvgDailyBolusU   float64 `json:"avg_daily_bolus_u"`
	AvgDailyBasalU   float64 `json:"avg_daily_basal_u"`
	AvgDailyInsulinU float64 `json:"avg_daily_insulin_u"`
}

// EndoWeekdayWeekend compares weekday (Mon-Fri) and weekend (Sat-Sun) glycemic patterns.
type EndoWeekdayWeekend struct {
	Weekday EndoDayGroupStats `json:"weekday"`
	Weekend EndoDayGroupStats `json:"weekend"`
}

// EndoEventSummary counts distinct hypoglycemic, severe hyperglycemic, and rebound-high episodes.
type EndoEventSummary struct {
	Low70Count       int `json:"low_70_count"`
	Low54Count       int `json:"low_54_count"`
	High250Count     int `json:"high_250_count"`
	ReboundHighCount int `json:"rebound_high_count"`
}

// EndoReportResponse is the complete JSON payload returned by GET /api/report/endo.
type EndoReportResponse struct {
	Period             EndoReportPeriod      `json:"period"`
	KPIs               EndoKPIs              `json:"kpis"`
	Profile            EndoProfile           `json:"profile"`
	EstimatedTIR       *EndoEstimatedTIR     `json:"estimated_tir,omitempty"`
	EstimatedAGPHourly []EndoHourlyAGP       `json:"estimated_agp_hourly,omitempty"`
	AGPHourly          []EndoHourlyAGP       `json:"agp_hourly"`
	FingerstickPoints  []EndoAGPPoint        `json:"fingerstick_points"`
	DailyLog           []EndoDailyLog        `json:"daily_log"`
	Insights           []EndoInsight         `json:"insights"`
	BestDay            *EndoBestDay          `json:"best_day,omitempty"`
	PriorComparison    *EndoPeriodComparison `json:"prior_comparison,omitempty"`
	TimeOfDay          []EndoTimeOfDayBlock  `json:"time_of_day"`
	WeekdayWeekend     *EndoWeekdayWeekend   `json:"weekday_weekend,omitempty"`
	EventSummary       EndoEventSummary      `json:"event_summary"`
}

type rawBGEvent struct {
	ts     time.Time
	local  time.Time
	value  float64
	source string
}

type rawMealEvent struct {
	ts      time.Time
	local   time.Time
	name    string
	carbs   float64
	protein float64
	fat     float64
}

type rawBolusEvent struct {
	ts          time.Time
	local       time.Time
	units       float64
	kind        string
	durationMin int
	// deliveryMode is insulin_doses.delivery_mode ("" for legacy rows).
	deliveryMode string
}

type rawSiteChange struct {
	ts       time.Time
	local    time.Time
	location string
	notes    string
}

type rawBasalChange struct {
	ts   time.Time
	rate float64
}

func handleEndoReport(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Access-Control-Allow-Origin", "*")
	w.Header().Set("Access-Control-Allow-Methods", "GET, OPTIONS")
	w.Header().Set("Access-Control-Allow-Headers", "Content-Type")
	if r.Method == http.MethodOptions {
		w.WriteHeader(http.StatusOK)
		return
	}
	if r.Method != http.MethodGet {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	q := r.URL.Query()
	days := 14
	if rawDays := q.Get("days"); rawDays != "" {
		if parsed, err := strconv.Atoi(rawDays); err == nil {
			days = parsed
		}
	}
	if days < 1 {
		days = 1
	} else if days > 365 {
		days = 365
	}

	tzOffsetMin := 0
	if rawTZ := q.Get("tz_offset"); rawTZ != "" {
		if parsed, err := strconv.Atoi(rawTZ); err == nil {
			tzOffsetMin = parsed
		}
	}

	report, err := BuildEndoReport(days, q.Get("start"), q.Get("end"), tzOffsetMin, time.Now().UTC())
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(report)
}

// BuildEndoReport compiles AGP KPIs, 24h hourly percentiles, daily tracking logs, and plain-English clinical insights.
func BuildEndoReport(days int, startParam, endParam string, tzOffsetMin int, nowUTC time.Time) (*EndoReportResponse, error) {
	conn := getDB()
	if conn == nil {
		return nil, fmt.Errorf("database unavailable")
	}

	if days < 1 {
		days = 1
	} else if days > 365 {
		days = 365
	}

	loc := time.FixedZone("ReportLocal", -tzOffsetMin*60)
	nowLocal := nowUTC.In(loc)

	startLocal, endLocal, windowDays, err := resolveReportWindow(startParam, endParam, days, loc, nowLocal)
	if err != nil {
		return nil, err
	}

	startUTC := startLocal.UTC()
	endUTC := endLocal.UTC()
	startStr := startUTC.Format("2006-01-02 15:04:05")
	endStr := endUTC.Format("2006-01-02 15:04:05")

	earliestDB, latestDB, latestCGM := queryDBDateBounds(conn, loc)
	bgEvents := queryReportBGs(conn, startStr, endStr, loc)
	mealEvents := queryReportMeals(conn, startStr, endStr, loc)
	bolusEvents := deduplicateBoluses(queryReportBoluses(conn, startStr, endStr, loc))
	allSites := queryReportSiteChanges(conn, endStr, loc)
	basalChanges := queryReportBasals(conn, endStr)

	isCalibrated := HasCalibratedChampion()

	dataMode := classifyReportDataMode(bgEvents)
	kpis := computeEndoKPIs(bgEvents, mealEvents, bolusEvents, basalChanges, startUTC, endUTC, windowDays, dataMode)
	agpHourly := computeHourlyAGP(bgEvents)
	fsPoints := extractFingerstickPoints(bgEvents)
	dailyLog := buildDailyLogs(bgEvents, mealEvents, bolusEvents, allSites, startLocal, endLocal)
	insights := generateClinicalInsights(kpis, bgEvents, mealEvents, allSites, dataMode, isCalibrated)

	bestDay := computeBestDay(bgEvents, mealEvents, bolusEvents, basalChanges, dataMode, kpis.CGMActivePct, loc)
	priorComparison := computePriorComparison(conn, kpis, basalChanges, startLocal, windowDays, loc)
	timeOfDay := computeTimeOfDayBreakdown(bgEvents)
	weekdayWeekend := computeWeekdayWeekend(bgEvents, mealEvents, bolusEvents, basalChanges, startLocal, endLocal, dataMode)
	eventSummary := computeEventSummary(bgEvents)

	var estTIR *EndoEstimatedTIR
	var estAGP []EndoHourlyAGP
	if dataMode == "fingerstick" || (dataMode == "hybrid" && kpis.CGMActivePct < 50.0) {
		estTIR, estAGP = computeEstimatedContinuousTIR(conn, bgEvents, bolusEvents, basalChanges, allSites, startUTC, endUTC, loc)
	}

	profile := buildEndoProfile(conn, isCalibrated)

	return &EndoReportResponse{
		Period: EndoReportPeriod{
			StartDate:      startLocal.Format("2006-01-02"),
			EndDate:        endLocal.Add(-time.Second).Format("2006-01-02"),
			Days:           windowDays,
			GeneratedAt:    nowUTC.Format(time.RFC3339),
			TzOffsetMin:    tzOffsetMin,
			DataMode:       dataMode,
			EarliestDBDate: earliestDB,
			LatestDBDate:   latestDB,
			LatestCGMDate:  latestCGM,
		},
		KPIs:               kpis,
		Profile:            profile,
		EstimatedTIR:       estTIR,
		EstimatedAGPHourly: estAGP,
		AGPHourly:          agpHourly,
		FingerstickPoints:  fsPoints,
		DailyLog:           dailyLog,
		Insights:           insights,
		BestDay:            bestDay,
		PriorComparison:    priorComparison,
		TimeOfDay:          timeOfDay,
		WeekdayWeekend:     weekdayWeekend,
		EventSummary:       eventSummary,
	}, nil
}

// buildEndoProfile assembles the user's clinical settings and, when a valid
// calibrated champion exists, the emergent CF/ICR ratios discovered from the
// calibrated ODE rollout.
func buildEndoProfile(conn *sql.DB, isCalibrated bool) EndoProfile {
	settings := GetUserSettings()
	profile := EndoProfile{
		ICR:      settings.ICR,
		CF:       settings.CF,
		TargetBG: settings.TargetBG,
	}
	if !isCalibrated {
		return profile
	}

	params := FetchChampionParameters()
	if len(params) < 20 {
		// No usable champion vector; leave discovered ratios zeroed.
		return profile
	}

	profile.IsCalibrated = true

	weight := GetPatientWeightKg()
	ratios := optimizer.DiscoverEmergentClinicalRatiosWithBasal(weight, GetCurrentBasalRateUHr(), params)
	profile.DiscoveredCF = ratios.DiscoveredCF
	profile.DiscoveredICR = ratios.DiscoveredICR

	return profile
}

func resolveReportWindow(startParam, endParam string, days int, loc *time.Location, nowLocal time.Time) (time.Time, time.Time, int, error) {
	todayStart := time.Date(nowLocal.Year(), nowLocal.Month(), nowLocal.Day(), 0, 0, 0, 0, loc)
	var startLocal, endLocal time.Time

	if startParam != "" && endParam != "" {
		s, err1 := time.ParseInLocation("2006-01-02", startParam, loc)
		e, err2 := time.ParseInLocation("2006-01-02", endParam, loc)
		if err1 != nil || err2 != nil {
			return time.Time{}, time.Time{}, 0, fmt.Errorf("invalid start/end date format, expected YYYY-MM-DD")
		}
		if e.Before(s) {
			s, e = e, s
		}
		startLocal = s
		endLocal = e.AddDate(0, 0, 1) // inclusive end date
		wDays := int(math.Round(endLocal.Sub(startLocal).Hours() / 24.0))
		if wDays < 1 {
			wDays = 1
		}
		if wDays > 365 {
			startLocal = endLocal.AddDate(0, 0, -365)
			wDays = 365
		}
		return startLocal, endLocal, wDays, nil
	}

	endLocal = todayStart.AddDate(0, 0, 1)
	startLocal = todayStart.AddDate(0, 0, -(days - 1))
	return startLocal, endLocal, days, nil
}

func queryDBDateBounds(conn *sql.DB, loc *time.Location) (earliest, latest, latestCGM string) {
	var eStr, lStr sql.NullString
	_ = conn.QueryRow(`SELECT
		(SELECT timestamp FROM bg_readings WHERE value_mgdl > 0 ORDER BY datetime(timestamp) ASC LIMIT 1),
		(SELECT timestamp FROM bg_readings WHERE value_mgdl > 0 ORDER BY datetime(timestamp) DESC LIMIT 1)`).Scan(&eStr, &lStr)
	if eStr.Valid {
		if t, err := parseFlexibleTimestamp(eStr.String); err == nil {
			earliest = t.In(loc).Format("2006-01-02")
		}
	}
	if lStr.Valid {
		if t, err := parseFlexibleTimestamp(lStr.String); err == nil {
			latest = t.In(loc).Format("2006-01-02")
		}
	}

	var cStr sql.NullString
	_ = conn.QueryRow(`SELECT timestamp FROM bg_readings
		WHERE value_mgdl > 0 AND COALESCE(NULLIF(source,''), 'cgm') = 'cgm'
		ORDER BY datetime(timestamp) DESC LIMIT 1`).Scan(&cStr)
	if cStr.Valid {
		if t, err := parseFlexibleTimestamp(cStr.String); err == nil {
			latestCGM = t.In(loc).Format("2006-01-02")
		}
	}
	return earliest, latest, latestCGM
}

func queryReportBGs(conn *sql.DB, startStr, endStr string, loc *time.Location) []rawBGEvent {
	rows, err := conn.Query(`SELECT timestamp, value_mgdl, COALESCE(NULLIF(source,''), 'cgm')
		FROM bg_readings
		WHERE value_mgdl > 0 AND datetime(timestamp) >= datetime(?) AND datetime(timestamp) < datetime(?)
		ORDER BY datetime(timestamp) ASC`, startStr, endStr)
	if err != nil {
		return nil
	}
	defer rows.Close()

	var events []rawBGEvent
	for rows.Next() {
		var tsStr, src string
		var val float64
		if err := rows.Scan(&tsStr, &val, &src); err != nil {
			continue
		}
		ts, err := parseFlexibleTimestamp(tsStr)
		if err != nil {
			continue
		}
		events = append(events, rawBGEvent{
			ts:     ts,
			local:  ts.In(loc),
			value:  val,
			source: src,
		})
	}
	return events
}

func queryReportMeals(conn *sql.DB, startStr, endStr string, loc *time.Location) []rawMealEvent {
	rows, err := conn.Query(`SELECT timestamp, COALESCE(name,''), carbs_g, protein_g, fat_g
		FROM meals
		WHERE datetime(timestamp) >= datetime(?) AND datetime(timestamp) < datetime(?)
		ORDER BY datetime(timestamp) ASC`, startStr, endStr)
	if err != nil {
		return nil
	}
	defer rows.Close()

	var events []rawMealEvent
	for rows.Next() {
		var tsStr, name string
		var carbs, protein, fat float64
		if err := rows.Scan(&tsStr, &name, &carbs, &protein, &fat); err != nil {
			continue
		}
		ts, err := parseFlexibleTimestamp(tsStr)
		if err != nil {
			continue
		}
		events = append(events, rawMealEvent{
			ts:      ts,
			local:   ts.In(loc),
			name:    name,
			carbs:   carbs,
			protein: protein,
			fat:     fat,
		})
	}
	return events
}

func queryReportBoluses(conn *sql.DB, startStr, endStr string, loc *time.Location) []rawBolusEvent {
	rows, err := conn.Query(`SELECT timestamp, units, COALESCE(NULLIF(type,''), 'rapid'), COALESCE(duration_min, 0), COALESCE(delivery_mode, '')
		FROM insulin_doses
		WHERE units > 0 AND LOWER(COALESCE(type,'')) != 'basal'
		AND datetime(timestamp) >= datetime(?) AND datetime(timestamp) < datetime(?)
		ORDER BY datetime(timestamp) ASC`, startStr, endStr)
	hasMode := true
	if err != nil {
		// Older schema without the additive delivery_mode column.
		hasMode = false
		rows, err = conn.Query(`SELECT timestamp, units, COALESCE(NULLIF(type,''), 'rapid'), COALESCE(duration_min, 0)
		FROM insulin_doses
		WHERE units > 0 AND LOWER(COALESCE(type,'')) != 'basal'
		AND datetime(timestamp) >= datetime(?) AND datetime(timestamp) < datetime(?)
		ORDER BY datetime(timestamp) ASC`, startStr, endStr)
	}
	if err != nil {
		return nil
	}
	defer rows.Close()

	var events []rawBolusEvent
	for rows.Next() {
		var tsStr, kind, deliveryMode string
		var units float64
		var durationMin int
		var scanErr error
		if hasMode {
			scanErr = rows.Scan(&tsStr, &units, &kind, &durationMin, &deliveryMode)
		} else {
			scanErr = rows.Scan(&tsStr, &units, &kind, &durationMin)
		}
		if scanErr != nil {
			continue
		}
		ts, err := parseFlexibleTimestamp(tsStr)
		if err != nil {
			continue
		}
		events = append(events, rawBolusEvent{
			ts:           ts,
			local:        ts.In(loc),
			units:        units,
			kind:         kind,
			durationMin:  durationMin,
			deliveryMode: deliveryMode,
		})
	}
	return events
}

func deduplicateBoluses(sorted []rawBolusEvent) []rawBolusEvent {
	if len(sorted) <= 1 {
		return sorted
	}
	deduped := make([]rawBolusEvent, 0, len(sorted))
	for _, cur := range sorted {
		isDup := false
		for i := len(deduped) - 1; i >= 0; i-- {
			prev := deduped[i]
			if cur.ts.Sub(prev.ts) > 5*time.Minute {
				break
			}
			// MDI pen injections are never cross-source duplicates (the
			// dedupe exists to collapse a logged pump bolus and its Glooko
			// echo), so two same-size MDI doses close together are distinct.
			if cur.deliveryMode == string(delivery.ModalityMDI) || prev.deliveryMode == string(delivery.ModalityMDI) {
				continue
			}
			if math.Abs(cur.units-prev.units) < 0.05 && cur.durationMin == prev.durationMin {
				isDup = true
				break
			}
		}
		if !isDup {
			deduped = append(deduped, cur)
		}
	}
	return deduped
}

func queryReportSiteChanges(conn *sql.DB, endStr string, loc *time.Location) []rawSiteChange {
	rows, err := conn.Query(`SELECT timestamp, COALESCE(location,''), COALESCE(notes,'')
		FROM site_changes
		WHERE datetime(timestamp) <= datetime(?)
		ORDER BY datetime(timestamp) ASC`, endStr)
	if err != nil {
		return nil
	}
	defer rows.Close()

	var changes []rawSiteChange
	for rows.Next() {
		var tsStr, locName, notes string
		if err := rows.Scan(&tsStr, &locName, &notes); err != nil {
			continue
		}
		ts, err := parseFlexibleTimestamp(tsStr)
		if err != nil {
			continue
		}
		changes = append(changes, rawSiteChange{
			ts:       ts,
			local:    ts.In(loc),
			location: locName,
			notes:    notes,
		})
	}
	return changes
}

// queryReportBasals loads programmed basal changes up to the report end.
//
// Track A (A6): the previous `rate_u_hr > 0` filter dropped explicit 0.0 U/hr
// pump-suspension rows; suspensions are now preserved. Only corrupt negative
// rates are rejected. The loaded rates are PROGRAMMED schedule values, not
// verified delivered insulin (delivered basal is unverified for this
// integration); reports must label basal totals as schedule-derived.
func queryReportBasals(conn *sql.DB, endStr string) []rawBasalChange {
	rows, err := conn.Query(`SELECT timestamp, rate_u_hr
		FROM basal_rates
		WHERE rate_u_hr >= 0 AND datetime(timestamp) <= datetime(?)
		ORDER BY datetime(timestamp) ASC`, endStr)
	if err != nil {
		return nil
	}
	defer rows.Close()

	var rates []rawBasalChange
	for rows.Next() {
		var tsStr string
		var rate float64
		if err := rows.Scan(&tsStr, &rate); err != nil {
			continue
		}
		ts, err := parseFlexibleTimestamp(tsStr)
		if err != nil {
			continue
		}
		rates = append(rates, rawBasalChange{ts: ts, rate: rate})
	}
	return rates
}

func classifyReportDataMode(bgs []rawBGEvent) string {
	var hasCGM, hasFS bool
	for _, b := range bgs {
		if isBGM(b.source) {
			hasFS = true
		} else {
			hasCGM = true
		}
	}
	switch {
	case hasCGM && hasFS:
		return "hybrid"
	case hasCGM:
		return "cgm"
	case hasFS:
		return "fingerstick"
	default:
		return "empty"
	}
}

func computeEndoKPIs(
	bgs []rawBGEvent,
	meals []rawMealEvent,
	boluses []rawBolusEvent,
	basals []rawBasalChange,
	startUTC, endUTC time.Time,
	windowDays int,
	dataMode string,
) EndoKPIs {
	var k EndoKPIs
	k.TotalMealsLogged = len(meals)
	k.TotalBolusesLogged = len(boluses)

	activeDaysMap := make(map[string]bool)
	bgActiveDays := make(map[string]bool)
	numericVals := make([]float64, 0, len(bgs))

	var veryLow, low, inRange, high, veryHigh int
	for _, b := range bgs {
		dayKey := b.local.Format("2006-01-02")
		activeDaysMap[dayKey] = true
		bgActiveDays[dayKey] = true
		k.TotalReadings++

		if isCensoredHigh(b.source) {
			k.FingerstickReadings++
			k.HICount++
			veryHigh++
			continue
		}
		if isBGM(b.source) {
			k.FingerstickReadings++
		} else {
			k.CGMReadings++
		}

		numericVals = append(numericVals, b.value)
		switch {
		case b.value < 54.0:
			veryLow++
		case b.value < 70.0:
			low++
		case b.value <= 180.0:
			inRange++
		case b.value <= 250.0:
			high++
		default:
			veryHigh++
		}
	}

	for _, m := range meals {
		activeDaysMap[m.local.Format("2006-01-02")] = true
	}
	for _, b := range boluses {
		activeDaysMap[b.local.Format("2006-01-02")] = true
	}
	k.ActiveDays = len(activeDaysMap)

	if k.TotalReadings > 0 {
		total := float64(k.TotalReadings)
		k.TBRVeryLowPct = round1(100.0 * float64(veryLow) / total)
		k.TBRLowPct = round1(100.0 * float64(low) / total)
		k.TBRTotalPct = round1(100.0 * float64(veryLow+low) / total)
		k.TIRPct = round1(100.0 * float64(inRange) / total)
		k.TARHighPct = round1(100.0 * float64(high) / total)
		k.TARVeryHighPct = round1(100.0 * float64(veryHigh) / total)
		k.TARTotalPct = round1(100.0 * float64(high+veryHigh) / total)
	}

	if len(bgActiveDays) > 0 {
		checks := k.TotalReadings
		if dataMode == "fingerstick" {
			checks = k.FingerstickReadings
		}
		k.ChecksPerActiveDay = round1(float64(checks) / float64(len(bgActiveDays)))
	}

	if k.CGMReadings > 0 && windowDays > 0 {
		expectedCGM := float64(windowDays * 288)
		k.CGMActivePct = round1(math.Min(100.0, 100.0*float64(k.CGMReadings)/expectedCGM))
	}

	if len(numericVals) > 0 {
		var sum float64
		for _, v := range numericVals {
			sum += v
		}
		mean := sum / float64(len(numericVals))
		k.MeanBG = round1(mean)
		k.GMI = round2(3.31 + 0.02392*mean)
		k.GMIReliable = len(numericVals) >= 14 && len(bgActiveDays) >= 3
		k.CVReliable = len(numericVals) >= 10 && len(bgActiveDays) >= 2

		if len(numericVals) > 1 && mean > 0 {
			var sq float64
			for _, v := range numericVals {
				d := v - mean
				sq += d * d
			}
			sd := math.Sqrt(sq / float64(len(numericVals)-1))
			k.SDBG = round1(sd)
			k.CVPct = round1(100.0 * sd / mean)
		}
	}

	var totalCarbs, totalBolus float64
	for _, m := range meals {
		totalCarbs += m.carbs
	}
	for _, b := range boluses {
		totalBolus += b.units
	}

	denomDays := float64(windowDays)
	if (dataMode == "fingerstick" || dataMode == "empty") && k.ActiveDays > 0 {
		denomDays = float64(k.ActiveDays)
	} else if dataMode == "cgm" || dataMode == "hybrid" {
		if len(bgActiveDays) > 0 && len(bgActiveDays) < windowDays {
			denomDays = float64(len(bgActiveDays))
		}
	}
	if denomDays < 1 {
		denomDays = 1
	}

	k.AvgDailyCarbsG = round1(totalCarbs / denomDays)
	k.AvgDailyBolusU = round2(totalBolus / denomDays)
	k.AvgDailyBasalU = round2(integrateDailyBasal(basals, startUTC, endUTC))
	k.AvgDailyTDDU = round2(k.AvgDailyBolusU + k.AvgDailyBasalU)
	if k.AvgDailyTDDU > 0 {
		k.BasalPct = round1(100.0 * k.AvgDailyBasalU / k.AvgDailyTDDU)
		k.BolusPct = round1(100.0 * k.AvgDailyBolusU / k.AvgDailyTDDU)
	}
	return k
}

// maxReportBasalCarry bounds the validity of a programmed rate lookup for EnKF
// input (basalRateAt): a point older than this is not treated as fresh evidence
// for a model input time (Track A A6). Unbounded carry let a stale historical
// rate feed the model indefinitely.
const maxReportBasalCarry = 4 * time.Hour

func integrateDailyBasal(basals []rawBasalChange, startUTC, endUTC time.Time) float64 {
	if len(basals) == 0 || !endUTC.After(startUTC) {
		return 0
	}
	// Track A (A6): rates are PROGRAMMED schedule points, carried until the next
	// transition, integrated within [startUTC, endUTC) — the requested window
	// itself is the integration bound (this is a windowed daily-dose estimate,
	// not a validity claim about the schedule beyond the window). Zero
	// suspensions integrate as zero (previously `rate > 0` dropped them); only
	// corrupt negative rates would be excluded by the loader.
	currentRate := 0.0
	cursor := startUTC
	idx := 0
	for idx < len(basals) && !basals[idx].ts.After(startUTC) {
		currentRate = basals[idx].rate
		idx++
	}

	totalBasalU := 0.0
	for idx < len(basals) && basals[idx].ts.Before(endUTC) {
		durHours := basals[idx].ts.Sub(cursor).Hours()
		if durHours > 0 && currentRate >= 0 {
			totalBasalU += durHours * currentRate
		}
		currentRate = basals[idx].rate
		cursor = basals[idx].ts
		idx++
	}
	if endUTC.After(cursor) && currentRate >= 0 {
		totalBasalU += endUTC.Sub(cursor).Hours() * currentRate
	}

	windowHours := endUTC.Sub(startUTC).Hours()
	if windowHours <= 0 {
		return 0
	}
	return totalBasalU / (windowHours / 24.0)
}

func computeHourlyAGP(bgs []rawBGEvent) []EndoHourlyAGP {
	buckets := make([][]float64, 24)
	for _, b := range bgs {
		if isCensoredHigh(b.source) {
			continue
		}
		h := b.local.Hour()
		if h >= 0 && h < 24 {
			buckets[h] = append(buckets[h], b.value)
		}
	}

	out := make([]EndoHourlyAGP, 24)
	for h := 0; h < 24; h++ {
		vals := buckets[h]
		label := fmt.Sprintf("%02d:00", h)
		if len(vals) == 0 {
			out[h] = EndoHourlyAGP{Hour: h, Label: label}
			continue
		}
		sort.Float64s(vals)
		var sum float64
		for _, v := range vals {
			sum += v
		}
		out[h] = EndoHourlyAGP{
			Hour:   h,
			Label:  label,
			Count:  len(vals),
			P10:    round1(linearPercentile(vals, 0.10)),
			P25:    round1(linearPercentile(vals, 0.25)),
			Median: round1(linearPercentile(vals, 0.50)),
			P75:    round1(linearPercentile(vals, 0.75)),
			P90:    round1(linearPercentile(vals, 0.90)),
			Mean:   round1(sum / float64(len(vals))),
		}
	}
	return out
}

func extractFingerstickPoints(bgs []rawBGEvent) []EndoAGPPoint {
	pts := make([]EndoAGPPoint, 0)
	for _, b := range bgs {
		if !isBGM(b.source) {
			continue
		}
		val := round1(b.value)
		if isCensoredHigh(b.source) {
			val = 600.0
		}
		pts = append(pts, EndoAGPPoint{
			MinuteOfDay: b.local.Hour()*60 + b.local.Minute(),
			Time:        b.local.Format("03:04 PM"),
			Date:        b.local.Format("2006-01-02"),
			Value:       val,
			Source:      b.source,
		})
	}
	return pts
}

func linearPercentile(sorted []float64, q float64) float64 {
	n := len(sorted)
	if n == 0 {
		return 0
	}
	if n == 1 {
		return sorted[0]
	}
	pos := q * float64(n-1)
	lo := int(math.Floor(pos))
	hi := int(math.Ceil(pos))
	if lo == hi {
		return sorted[lo]
	}
	frac := pos - float64(lo)
	return sorted[lo]*(1.0-frac) + sorted[hi]*frac
}

func buildDailyLogs(
	bgs []rawBGEvent,
	meals []rawMealEvent,
	boluses []rawBolusEvent,
	sites []rawSiteChange,
	startLocal, endLocal time.Time,
) []EndoDailyLog {
	type dayAcc struct {
		date         time.Time
		log          EndoDailyLog
		numericSum   float64
		numericCount int
		tirCount     int
	}
	daysMap := make(map[string]*dayAcc)
	getOrCreate := func(t time.Time) *dayAcc {
		key := t.Format("2006-01-02")
		if acc, ok := daysMap[key]; ok {
			return acc
		}
		d := &dayAcc{
			date: time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, t.Location()),
			log: EndoDailyLog{
				Date:         key,
				DayLabel:     t.Format("Mon, Jan 2"),
				Fingersticks: []EndoBGEntry{},
				Meals:        []EndoMealEntry{},
				Boluses:      []EndoBolusEntry{},
			},
		}
		daysMap[key] = d
		return d
	}

	for _, b := range bgs {
		acc := getOrCreate(b.local)
		if isCensoredHigh(b.source) {
			acc.log.FingerstickCount++
			acc.log.HICount++
			acc.log.Fingersticks = append(acc.log.Fingersticks, EndoBGEntry{
				Time:   b.local.Format("03:04 PM"),
				Value:  b.value,
				Source: b.source,
			})
			continue
		}
		if isBGM(b.source) {
			acc.log.FingerstickCount++
			acc.log.Fingersticks = append(acc.log.Fingersticks, EndoBGEntry{
				Time:   b.local.Format("03:04 PM"),
				Value:  round1(b.value),
				Source: b.source,
			})
		} else {
			acc.log.CGMCount++
		}
		acc.numericSum += b.value
		acc.numericCount++
		if acc.numericCount == 1 || b.value < acc.log.MinBG {
			acc.log.MinBG = round1(b.value)
		}
		if acc.numericCount == 1 || b.value > acc.log.MaxBG {
			acc.log.MaxBG = round1(b.value)
		}
		if b.value >= 70.0 && b.value <= 180.0 {
			acc.tirCount++
		}
	}

	for _, m := range meals {
		acc := getOrCreate(m.local)
		name := strings.TrimSpace(m.name)
		if name == "" {
			name = "Logged Meal"
		}
		acc.log.MealCount++
		acc.log.TotalCarbsG += m.carbs
		acc.log.Meals = append(acc.log.Meals, EndoMealEntry{
			Time:     m.local.Format("03:04 PM"),
			Name:     name,
			CarbsG:   round1(m.carbs),
			ProteinG: round1(m.protein),
			FatG:     round1(m.fat),
		})
	}

	for _, b := range boluses {
		acc := getOrCreate(b.local)
		acc.log.BolusCount++
		acc.log.TotalBolusU += b.units
		acc.log.Boluses = append(acc.log.Boluses, EndoBolusEntry{
			Time:  b.local.Format("03:04 PM"),
			Units: round2(b.units),
			Type:  b.kind,
		})
	}

	for _, s := range sites {
		if s.local.Before(startLocal) || !s.local.Before(endLocal) {
			continue
		}
		acc := getOrCreate(s.local)
		note := fmt.Sprintf("Site change @ %s", s.local.Format("03:04 PM"))
		if s.location != "" {
			note += fmt.Sprintf(" (%s)", s.location)
		}
		if acc.log.SiteChangeNote == "" {
			acc.log.SiteChangeNote = note
		} else {
			acc.log.SiteChangeNote += "; " + note
		}
	}

	out := make([]EndoDailyLog, 0, len(daysMap))
	for _, acc := range daysMap {
		if acc.numericCount > 0 {
			acc.log.MeanBG = round1(acc.numericSum / float64(acc.numericCount))
		}
		totalWithHI := acc.numericCount + acc.log.HICount
		if totalWithHI > 0 {
			acc.log.TIRPct = round1(100.0 * float64(acc.tirCount) / float64(totalWithHI))
		}
		acc.log.TotalCarbsG = round1(acc.log.TotalCarbsG)
		acc.log.TotalBolusU = round2(acc.log.TotalBolusU)
		out = append(out, acc.log)
	}

	sort.Slice(out, func(i, j int) bool {
		return out[i].Date > out[j].Date // newest day first
	})
	return out
}

func generateClinicalInsights(
	kpis EndoKPIs,
	bgs []rawBGEvent,
	meals []rawMealEvent,
	sites []rawSiteChange,
	dataMode string,
	isCalibrated bool,
) []EndoInsight {
	insights := make([]EndoInsight, 0, 6)
	if len(bgs) == 0 && len(meals) == 0 {
		insights = append(insights, EndoInsight{
			ID:       "empty_window",
			Category: "Data Coverage",
			Severity: "info",
			Title:    "No readings in selected date range",
			Summary:  "Switch to a window with CGM or fingerstick history, or log a capillary BG check to generate clinical pattern callouts.",
			Metric:   "0 readings",
		})
		return insights
	}

	// 1. Sensor Gap & Active Fingerstick Self-Monitoring
	if kpis.FingerstickReadings > 0 {
		sev := "info"
		var summary string
		if kpis.HICount > 0 {
			sev = "warning"
			summary = fmt.Sprintf(
				"Logged %d capillary fingerstick checks across %d active day(s) (%.1f checks/active day). Includes %d meter HI (>600 mg/dL) event(s); verify ketones and infusion site patency.",
				kpis.FingerstickReadings, kpis.ActiveDays, kpis.ChecksPerActiveDay, kpis.HICount,
			)
		} else if dataMode == "fingerstick" && kpis.ActiveDays >= 3 {
			sev = "positive"
			summary = fmt.Sprintf(
				"Logged %d capillary fingerstick checks across %d active day(s) (%.1f checks/active day). Active tracking maintained continuously during CGM sensor gap.",
				kpis.FingerstickReadings, kpis.ActiveDays, kpis.ChecksPerActiveDay,
			)
		} else {
			summary = fmt.Sprintf(
				"Logged %d capillary check(s) across %d day(s) during the current CGM gap. Aim for 4+ checks/day (fasting, pre-meal, bedtime) for clearer clinical trends.",
				kpis.FingerstickReadings, kpis.ActiveDays,
			)
		}
		insights = append(insights, EndoInsight{
			ID:       "fingerstick_tracking",
			Category: "Monitoring",
			Severity: sev,
			Title:    "Capillary Fingerstick Coverage",
			Summary:  summary,
			Metric:   fmt.Sprintf("%d checks", kpis.FingerstickReadings),
		})
	}

	// 2. ADA / ATTD Clinical Targets Assessment
	if kpis.TotalReadings > 0 {
		switch {
		case kpis.TBRTotalPct >= 4.0:
			insights = append(insights, EndoInsight{
				ID:       "clinical_targets",
				Category: "Glycemic Targets",
				Severity: "warning",
				Title:    "Hypoglycemia Exposure Above 4% Target",
				Summary:  fmt.Sprintf("Time below 70 mg/dL is %.1f%% (%.1f%% <54 mg/dL), exceeding the ADA <4%% safety target. Review basal rates and aggressive correction factors.", kpis.TBRTotalPct, kpis.TBRVeryLowPct),
				Metric:   fmt.Sprintf("%.1f%% TBR", kpis.TBRTotalPct),
			})
		case kpis.TIRPct >= 70.0 && kpis.CVPct <= 36.0:
			insights = append(insights, EndoInsight{
				ID:       "clinical_targets",
				Category: "Glycemic Targets",
				Severity: "positive",
				Title:    "Meeting ADA Time-in-Range & Stability Targets",
				Summary:  fmt.Sprintf("Time in Range (70–180 mg/dL) is %.1f%% with low glycemic variability (CV %.1f%% vs <=36%% target).", kpis.TIRPct, kpis.CVPct),
				Metric:   fmt.Sprintf("%.1f%% TIR", kpis.TIRPct),
			})
		case kpis.TARTotalPct > 25.0:
			insights = append(insights, EndoInsight{
				ID:       "clinical_targets",
				Category: "Glycemic Targets",
				Severity: "warning",
				Title:    "Elevated Time Above Range (>180 mg/dL)",
				Summary:  fmt.Sprintf("%.1f%% of readings exceed 180 mg/dL (%.1f%% >250 mg/dL; Mean %.0f mg/dL). Evaluate carb ratios, pre-bolus lead time, and site absorption.", kpis.TARTotalPct, kpis.TARVeryHighPct, math.Round(kpis.MeanBG)),
				Metric:   fmt.Sprintf("%.1f%% TAR", kpis.TARTotalPct),
			})
		}
	}

	// 3. Site-Wear Absorption Analysis (<48h vs >=48h)
	if insight := analyzeSiteWear(bgs, sites); insight != nil {
		insights = append(insights, *insight)
	}

	// 4. Time-of-Day Block & Drift Analysis
	if insight := analyzeTimeOfDayPatterns(bgs); insight != nil {
		insights = append(insights, *insight)
	}

	// 5. Post-Meal Excursion Analysis
	if insight := analyzePostMealExcursions(bgs, meals); insight != nil {
		insights = append(insights, *insight)
	}

	// 6. BetaDaemon Active Personal Physiology Translation
	if !isCalibrated {
		insights = append(insights, EndoInsight{
			ID:       "model_physiology",
			Category: "Model Insights",
			Severity: "info",
			Title:    "Metabolic Model Using Population Baseline",
			Summary:  "BetaDaemon is currently using population baseline parameters (1.0x default). Personalization activates automatically once System ID calibrates on multi-day logged meals, insulin, and BG.",
			Metric:   "Baseline (1.0x)",
		})
	} else {
		champ := FetchChampionParameters()
		if len(champ) >= 17 {
			ratios := optimizer.DiscoverEmergentClinicalRatiosWithBasal(GetPatientWeightKg(), GetCurrentBasalRateUHr(), champ)
			insights = append(insights, EndoInsight{
				ID:       "model_physiology",
				Category: "Model Insights",
				Severity: "info",
				Title:    "Personalized Metabolic Model Profile",
				Summary: fmt.Sprintf(
					"Model-discovered CF ~%.0f mg/dL/U, ICR ~1:%.0fg | ISM %.2fx, EGP %.2fx, GER %.2fx, Ktr %.2fx.",
					math.Round(ratios.DiscoveredCF), math.Round(ratios.DiscoveredICR),
					ratios.ISM, ratios.EGP, ratios.GER, ratios.Ktr,
				),
				Metric: fmt.Sprintf("CF %.0f | ICR 1:%.0f", math.Round(ratios.DiscoveredCF), math.Round(ratios.DiscoveredICR)),
			})
		}
	}

	return insights
}

func analyzeSiteWear(bgs []rawBGEvent, sites []rawSiteChange) *EndoInsight {
	if len(sites) == 0 || len(bgs) == 0 {
		return &EndoInsight{
			ID:           "site_wear",
			Category:     "Infusion Site",
			Severity:     "info",
			Title:        "Log Site Changes to Unlock Pod-Wear Sensitivity Tracking",
			Summary:      "No recent infusion site changes were recorded alongside this window. Logging pod/site replacements enables BetaDaemon to compare Hour 0–48 vs. Hour 48–72 insulin efficacy.",
			Metric:       "No site logs",
			PrintTitle:   "Infusion Site Changes Not Logged",
			PrintSummary: "No infusion site changes were logged in this reporting window.",
		}
	}

	var freshSum, lateSum float64
	var freshN, lateN int
	siteIdx := 0

	for _, b := range bgs {
		if isCensoredHigh(b.source) {
			continue
		}
		for siteIdx+1 < len(sites) && !sites[siteIdx+1].ts.After(b.ts) {
			siteIdx++
		}
		if sites[siteIdx].ts.After(b.ts) {
			continue
		}
		ageH := b.ts.Sub(sites[siteIdx].ts).Hours()
		if ageH > maxTrackedSiteAgeHours {
			continue
		}
		if ageH < 48.0 {
			freshSum += b.value
			freshN++
		} else {
			lateSum += b.value
			lateN++
		}
	}

	if freshN >= 5 && lateN >= 5 {
		freshMean := freshSum / float64(freshN)
		lateMean := lateSum / float64(lateN)
		delta := lateMean - freshMean
		if delta >= 15.0 {
			return &EndoInsight{
				ID:       "site_wear",
				Category: "Infusion Site",
				Severity: "warning",
				Title:    "Late Pod Wear Shows Elevated Mean Glucose After Hour 48",
				Summary:  fmt.Sprintf("Mean BG rises from %.0f mg/dL (0–48h, n=%d) to %.0f mg/dL (>=48h, n=%d), a %+.0f mg/dL shift consistent with site-fibrosis absorption attenuation.", math.Round(freshMean), freshN, math.Round(lateMean), lateN, math.Round(delta)),
				Metric:   fmt.Sprintf("%+.0f mg/dL >48h", math.Round(delta)),
			}
		}
		return &EndoInsight{
			ID:       "site_wear",
			Category: "Infusion Site",
			Severity: "positive",
			Title:    "Stable Infusion Site Performance Across Wear Cycle",
			Summary:  fmt.Sprintf("Glucose averages %.0f mg/dL in hours 0–48 (n=%d) vs. %.0f mg/dL after hour 48 (n=%d), showing minimal late-site degradation.", math.Round(freshMean), freshN, math.Round(lateMean), lateN),
			Metric:   fmt.Sprintf("%+.0f mg/dL >48h", math.Round(delta)),
		}
	}

	latest := sites[len(sites)-1]
	ageDays := bgs[len(bgs)-1].ts.Sub(latest.ts).Hours() / 24.0
	if ageDays > 7.0 {
		return &EndoInsight{
			ID:           "site_wear",
			Category:     "Infusion Site",
			Severity:     "warning",
			Title:        "Infusion Site Log Is Stale",
			Summary:      fmt.Sprintf("Most recent recorded site change was on %s (%.0f days before latest BG). Click 'Log Site Change' on the Dashboard after changing your pod or infusion set.", latest.local.Format("Jan 2, 2006"), math.Round(ageDays)),
			Metric:       latest.local.Format("Jan 2"),
			PrintTitle:   "Infusion Site Changes Not Logged",
			PrintSummary: fmt.Sprintf("No infusion site changes were logged in this reporting window (most recent log: %s).", latest.local.Format("Jan 2, 2006")),
		}
	}
	return nil
}

func analyzeTimeOfDayPatterns(bgs []rawBGEvent) *EndoInsight {
	type todBlock struct {
		name     string
		short    string
		vals     []float64
		dayMap   map[string][]rawBGEvent
		dayRates []float64
	}
	blocks := []*todBlock{
		{name: "Overnight (12 AM–6 AM)", short: "overnights", dayMap: make(map[string][]rawBGEvent)},
		{name: "Morning (6 AM–12 PM)", short: "mornings", dayMap: make(map[string][]rawBGEvent)},
		{name: "Afternoon (12 PM–6 PM)", short: "afternoons", dayMap: make(map[string][]rawBGEvent)},
		{name: "Evening (6 PM–12 AM)", short: "evenings", dayMap: make(map[string][]rawBGEvent)},
	}

	for _, b := range bgs {
		if isCensoredHigh(b.source) {
			continue
		}
		h := b.local.Hour()
		blk := blocks[h/6]
		blk.vals = append(blk.vals, b.value)
		dayKey := b.local.Format("2006-01-02")
		blk.dayMap[dayKey] = append(blk.dayMap[dayKey], b)
	}

	var bestDriftBlk *todBlock
	bestMedianDrift := 0.0
	bestAbsDrift := 0.0
	var highestBlk *todBlock
	highestMean := 0.0

	for _, blk := range blocks {
		if len(blk.vals) >= 3 {
			var sum float64
			for _, v := range blk.vals {
				sum += v
			}
			m := sum / float64(len(blk.vals))
			if m > highestMean {
				highestMean = m
				highestBlk = blk
			}
		}

		for _, evs := range blk.dayMap {
			if len(evs) < 2 {
				continue
			}
			firstTS := evs[0].ts
			lastTS := evs[len(evs)-1].ts
			spanH := lastTS.Sub(firstTS).Hours()
			if spanH < 2.0 {
				continue
			}
			var startSum, endSum, startSecSum, endSecSum float64
			var startN, endN int
			for _, ev := range evs {
				if ev.ts.Sub(firstTS) <= 30*time.Minute {
					startSum += ev.value
					startSecSum += ev.ts.Sub(firstTS).Seconds()
					startN++
				}
				if lastTS.Sub(ev.ts) <= 30*time.Minute {
					endSum += ev.value
					endSecSum += ev.ts.Sub(firstTS).Seconds()
					endN++
				}
			}
			if startN > 0 && endN > 0 {
				effSpanH := (endSecSum/float64(endN) - startSecSum/float64(startN)) / 3600.0
				if effSpanH >= 1.5 {
					rate := (endSum/float64(endN) - startSum/float64(startN)) / effSpanH
					blk.dayRates = append(blk.dayRates, rate)
				}
			}
		}

		if len(blk.dayRates) >= 3 {
			sorted := make([]float64, len(blk.dayRates))
			copy(sorted, blk.dayRates)
			sort.Float64s(sorted)
			med := linearPercentile(sorted, 0.50)
			if math.Abs(med) >= 6.0 && math.Abs(med) > bestAbsDrift {
				bestAbsDrift = math.Abs(med)
				bestMedianDrift = med
				bestDriftBlk = blk
			}
		}
	}

	if bestDriftBlk != nil {
		dir := "upward"
		if bestMedianDrift < 0 {
			dir = "downward"
		}
		roundedDrift := math.Round(bestMedianDrift)
		return &EndoInsight{
			ID:       "tod_pattern",
			Category: "Time-of-Day Drift",
			Severity: "warning",
			Title:    fmt.Sprintf("Consistent %s %s Drift", bestDriftBlk.name, dir),
			Summary:  fmt.Sprintf("Across %d %s (%s), median glucose drifted %+.0f mg/dL/hr. Review scheduled basal rates or meal timing in this block.", len(bestDriftBlk.dayRates), bestDriftBlk.short, bestDriftBlk.name[strings.Index(bestDriftBlk.name, "("):], roundedDrift),
			Metric:   fmt.Sprintf("%+.0f mg/dL/hr", roundedDrift),
		}
	}

	if highestBlk != nil {
		sev := "info"
		if highestMean > 200.0 {
			sev = "warning"
		}
		roundedMean := math.Round(highestMean)
		return &EndoInsight{
			ID:       "tod_pattern",
			Category: "Time-of-Day Pattern",
			Severity: sev,
			Title:    fmt.Sprintf("Highest Average Glucose in %s", highestBlk.name),
			Summary:  fmt.Sprintf("Glucose averages %.0f mg/dL during %s across %d readings.", roundedMean, highestBlk.name, len(highestBlk.vals)),
			Metric:   fmt.Sprintf("%.0f mg/dL avg", roundedMean),
		}
	}
	return nil
}

func analyzePostMealExcursions(bgs []rawBGEvent, meals []rawMealEvent) *EndoInsight {
	if len(meals) == 0 || len(bgs) < 4 {
		return nil
	}

	var deltaSum, peakSum float64
	var matched int
	for _, m := range meals {
		if m.carbs < 10.0 {
			continue
		}
		var preVal float64
		bestPreDist := 46.0
		var peakVal float64
		foundPeak := false

		for _, b := range bgs {
			if isCensoredHigh(b.source) {
				continue
			}
			dt := b.ts.Sub(m.ts).Minutes()
			if dt >= -45.0 && dt <= 15.0 && math.Abs(dt) < bestPreDist {
				bestPreDist = math.Abs(dt)
				preVal = b.value
			}
			if dt >= 45.0 && dt <= 180.0 {
				if !foundPeak || b.value > peakVal {
					peakVal = b.value
					foundPeak = true
				}
			}
		}

		if bestPreDist <= 45.0 && foundPeak {
			deltaSum += peakVal - preVal
			peakSum += peakVal
			matched++
		}
	}

	if matched < 2 {
		return nil
	}
	avgDelta := deltaSum / float64(matched)
	avgPeak := peakSum / float64(matched)
	sev := "positive"
	if avgDelta > 60.0 || avgPeak > 220.0 {
		sev = "warning"
	}
	return &EndoInsight{
		ID:       "post_meal_excursion",
		Category: "Post-Meal Response",
		Severity: sev,
		Title:    "Post-Prandial Glucose Excursion Summary",
		Summary:  fmt.Sprintf("Across %d evaluable meals (>=10g carbs), post-meal peaks averaged %.0f mg/dL (%+.0f mg/dL rise from pre-meal baseline).", matched, math.Round(avgPeak), math.Round(avgDelta)),
		Metric:   fmt.Sprintf("%+.0f mg/dL rise", math.Round(avgDelta)),
	}
}

func round1(v float64) float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return 0
	}
	r := math.Round(v*10.0) / 10.0
	if r == 0 {
		return 0
	}
	return r
}

func round2(v float64) float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return 0
	}
	r := math.Round(v*100.0) / 100.0
	if r == 0 {
		return 0
	}
	return r
}

func ptrDelta(v float64) *float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return nil
	}
	if v == 0 {
		v = 0
	}
	return &v
}

func computeBestDay(
	bgs []rawBGEvent,
	meals []rawMealEvent,
	boluses []rawBolusEvent,
	basals []rawBasalChange,
	dataMode string,
	cgmActivePct float64,
	loc *time.Location,
) *EndoBestDay {
	if len(bgs) == 0 {
		return nil
	}

	type dayStats struct {
		date        string
		dayLabel    string
		dayStart    time.Time
		bgs         []rawBGEvent
		numericVals []float64
		cgmCount    int
		totalCount  int
		inRange     int
		totalCarbs  float64
		totalBolus  float64
	}

	daysMap := make(map[string]*dayStats)
	getOrCreate := func(localT time.Time) *dayStats {
		key := localT.Format("2006-01-02")
		if d, ok := daysMap[key]; ok {
			return d
		}
		d := &dayStats{
			date:     key,
			dayLabel: localT.Format("Mon, Jan 2"),
			dayStart: time.Date(localT.Year(), localT.Month(), localT.Day(), 0, 0, 0, 0, loc),
		}
		daysMap[key] = d
		return d
	}

	for _, b := range bgs {
		d := getOrCreate(b.local)
		d.bgs = append(d.bgs, b)
		d.totalCount++
		if isCensoredHigh(b.source) {
			continue
		}
		if isCGM(b.source) {
			d.cgmCount++
		}
		d.numericVals = append(d.numericVals, b.value)
		if b.value >= 70.0 && b.value <= 180.0 {
			d.inRange++
		}
	}

	for _, m := range meals {
		if d, ok := daysMap[m.local.Format("2006-01-02")]; ok {
			d.totalCarbs += m.carbs
		}
	}
	for _, bo := range boluses {
		if d, ok := daysMap[bo.local.Format("2006-01-02")]; ok {
			d.totalBolus += bo.units
		}
	}

	cgmActive := dataMode == "cgm" || (dataMode == "hybrid" && cgmActivePct >= 50.0)

	type candidate struct {
		stats *dayStats
		tir   float64
		mean  float64
		cv    float64
		hasCV bool
	}

	var best *candidate
	for _, d := range daysMap {
		if len(d.numericVals) == 0 {
			continue
		}
		if cgmActive {
			if d.cgmCount < 144 {
				continue
			}
		} else if d.totalCount < 4 {
			continue
		}

		tir := 100.0 * float64(d.inRange) / float64(d.totalCount)
		var sum float64
		for _, v := range d.numericVals {
			sum += v
		}
		mean := sum / float64(len(d.numericVals))

		var cv float64
		hasCV := len(d.numericVals) >= 2 && mean > 0
		if hasCV {
			var sq float64
			for _, v := range d.numericVals {
				diff := v - mean
				sq += diff * diff
			}
			sd := math.Sqrt(sq / float64(len(d.numericVals)-1))
			cv = 100.0 * sd / mean
		}

		cand := &candidate{
			stats: d,
			tir:   tir,
			mean:  mean,
			cv:    cv,
			hasCV: hasCV,
		}
		if best == nil {
			best = cand
			continue
		}

		const eps = 1e-9
		if cand.tir > best.tir+eps {
			best = cand
		} else if math.Abs(cand.tir-best.tir) <= eps {
			if cand.hasCV && best.hasCV && math.Abs(cand.cv-best.cv) > eps {
				if cand.cv < best.cv {
					best = cand
				}
			} else {
				candDist := math.Abs(cand.mean - 115.0)
				bestDist := math.Abs(best.mean - 115.0)
				if candDist < bestDist-eps {
					best = cand
				} else if math.Abs(candDist-bestDist) <= eps && cand.stats.date > best.stats.date {
					best = cand
				}
			}
		}
	}

	if best == nil {
		return nil
	}

	d := best.stats
	type hourBucket struct {
		sumVal float64
		sumMin float64
		count  int
	}
	var buckets [24]hourBucket
	for _, b := range d.bgs {
		if isCensoredHigh(b.source) {
			continue
		}
		h := b.local.Hour()
		if h >= 0 && h < 24 {
			buckets[h].sumVal += b.value
			buckets[h].sumMin += float64(h*60 + b.local.Minute())
			buckets[h].count++
		}
	}

	trajectory := make([]EndoSparklinePoint, 0, 24)
	for h := 0; h < 24; h++ {
		if buckets[h].count == 0 {
			continue
		}
		cnt := float64(buckets[h].count)
		trajectory = append(trajectory, EndoSparklinePoint{
			Hour:        h,
			MinuteOfDay: int(math.Round(buckets[h].sumMin / cnt)),
			Value:       round1(buckets[h].sumVal / cnt),
			Count:       buckets[h].count,
		})
	}

	dayStartUTC := d.dayStart.UTC()
	dayEndUTC := d.dayStart.AddDate(0, 0, 1).UTC()
	totalBasalU := round2(integrateDailyBasal(basals, dayStartUTC, dayEndUTC))
	totalBolusU := round2(d.totalBolus)
	totalInsulinU := round2(totalBolusU + totalBasalU)
	cgmCoveragePct := round1(math.Min(100.0, 100.0*float64(d.cgmCount)/288.0))

	return &EndoBestDay{
		Date:           d.date,
		DayLabel:       d.dayLabel,
		ReadingCount:   d.totalCount,
		CGMCoveragePct: cgmCoveragePct,
		TIRPct:         round1(best.tir),
		MeanBG:         round1(best.mean),
		CVPct:          round1(best.cv),
		TotalCarbsG:    round1(d.totalCarbs),
		TotalBolusU:    totalBolusU,
		TotalBasalU:    totalBasalU,
		TotalInsulinU:  totalInsulinU,
		Trajectory:     trajectory,
	}
}

func computePriorComparison(
	conn *sql.DB,
	currKPIs EndoKPIs,
	basals []rawBasalChange,
	startLocal time.Time,
	windowDays int,
	loc *time.Location,
) *EndoPeriodComparison {
	if windowDays <= 0 {
		return nil
	}
	priorStartLocal := startLocal.AddDate(0, 0, -windowDays)
	priorEndLocal := startLocal
	priorStartUTC := priorStartLocal.UTC()
	priorEndUTC := priorEndLocal.UTC()
	priorStartStr := priorStartUTC.Format("2006-01-02 15:04:05")
	priorEndStr := priorEndUTC.Format("2006-01-02 15:04:05")

	priorBGs := queryReportBGs(conn, priorStartStr, priorEndStr, loc)
	priorMeals := queryReportMeals(conn, priorStartStr, priorEndStr, loc)
	priorBoluses := deduplicateBoluses(queryReportBoluses(conn, priorStartStr, priorEndStr, loc))

	if len(priorBGs) == 0 && len(priorMeals) == 0 && len(priorBoluses) == 0 {
		return nil
	}

	priorMode := classifyReportDataMode(priorBGs)
	priorKPIs := computeEndoKPIs(priorBGs, priorMeals, priorBoluses, basals, priorStartUTC, priorEndUTC, windowDays, priorMode)

	comp := &EndoPeriodComparison{
		PriorStartDate: priorStartLocal.Format("2006-01-02"),
		PriorEndDate:   priorEndLocal.Add(-time.Second).Format("2006-01-02"),
		PriorDataMode:  priorMode,
		PriorReadings:  priorKPIs.TotalReadings,
	}

	hasAnyDelta := false
	if currKPIs.TotalReadings > 0 && priorKPIs.TotalReadings > 0 {
		comp.TIRPctDelta = ptrDelta(round1(currKPIs.TIRPct - priorKPIs.TIRPct))
		comp.TARTotalPctDelta = ptrDelta(round1(currKPIs.TARTotalPct - priorKPIs.TARTotalPct))
		comp.TBRTotalPctDelta = ptrDelta(round1(currKPIs.TBRTotalPct - priorKPIs.TBRTotalPct))
		hasAnyDelta = true
		if currKPIs.MeanBG > 0 && priorKPIs.MeanBG > 0 {
			comp.MeanBGDelta = ptrDelta(round1(currKPIs.MeanBG - priorKPIs.MeanBG))
		}
	}
	if currKPIs.GMIReliable && priorKPIs.GMIReliable && currKPIs.GMI > 0 && priorKPIs.GMI > 0 {
		comp.GMIDelta = ptrDelta(round2(currKPIs.GMI - priorKPIs.GMI))
		hasAnyDelta = true
	}
	if currKPIs.CVReliable && priorKPIs.CVReliable && currKPIs.CVPct > 0 && priorKPIs.CVPct > 0 {
		comp.CVPctDelta = ptrDelta(round1(currKPIs.CVPct - priorKPIs.CVPct))
		hasAnyDelta = true
	}
	if currKPIs.AvgDailyTDDU > 0 && priorKPIs.AvgDailyTDDU > 0 {
		comp.AvgDailyTDDUDelta = ptrDelta(round2(currKPIs.AvgDailyTDDU - priorKPIs.AvgDailyTDDU))
		hasAnyDelta = true
	}
	if currKPIs.TotalMealsLogged > 0 && priorKPIs.TotalMealsLogged > 0 {
		comp.AvgDailyCarbsDelta = ptrDelta(round1(currKPIs.AvgDailyCarbsG - priorKPIs.AvgDailyCarbsG))
		hasAnyDelta = true
	}

	if !hasAnyDelta {
		return nil
	}
	return comp
}

func computeTimeOfDayBreakdown(bgs []rawBGEvent) []EndoTimeOfDayBlock {
	blocks := []EndoTimeOfDayBlock{
		{Key: "overnight", Label: "Overnight", TimeRange: "00:00–06:00"},
		{Key: "morning", Label: "Morning", TimeRange: "06:00–12:00"},
		{Key: "afternoon", Label: "Afternoon", TimeRange: "12:00–18:00"},
		{Key: "evening", Label: "Evening", TimeRange: "18:00–24:00"},
	}

	type acc struct {
		numericSum   float64
		numericCount int
		tbr          int
		tir          int
		tar          int
	}
	var accs [4]acc

	for _, b := range bgs {
		h := b.local.Hour()
		idx := h / 6
		if idx < 0 || idx > 3 {
			continue
		}
		blocks[idx].ReadingCount++
		if isCensoredHigh(b.source) {
			accs[idx].tar++
			continue
		}
		accs[idx].numericSum += b.value
		accs[idx].numericCount++
		switch {
		case b.value < 70.0:
			accs[idx].tbr++
		case b.value <= 180.0:
			accs[idx].tir++
		default:
			accs[idx].tar++
		}
	}

	for i := 0; i < 4; i++ {
		if accs[i].numericCount > 0 {
			blocks[i].MeanBG = round1(accs[i].numericSum / float64(accs[i].numericCount))
		}
		if blocks[i].ReadingCount > 0 {
			tot := float64(blocks[i].ReadingCount)
			blocks[i].TBRPct = round1(100.0 * float64(accs[i].tbr) / tot)
			blocks[i].TIRPct = round1(100.0 * float64(accs[i].tir) / tot)
			blocks[i].TARPct = round1(100.0 * float64(accs[i].tar) / tot)
		}
	}

	return blocks
}

func computeWeekdayWeekend(
	bgs []rawBGEvent,
	meals []rawMealEvent,
	boluses []rawBolusEvent,
	basals []rawBasalChange,
	startLocal, endLocal time.Time,
	dataMode string,
) *EndoWeekdayWeekend {
	if len(bgs) == 0 && len(meals) == 0 && len(boluses) == 0 {
		return nil
	}

	type groupAcc struct {
		stats        EndoDayGroupStats
		activeDays   map[string]bool
		bgActiveDays map[string]bool
		numericSum   float64
		numericCount int
		tirCount     int
		totalCarbs   float64
		totalBolus   float64
		totalBasal   float64
	}
	makeAcc := func() *groupAcc {
		return &groupAcc{
			activeDays:   make(map[string]bool),
			bgActiveDays: make(map[string]bool),
		}
	}
	wkday := makeAcc()
	wkend := makeAcc()

	pickGroup := func(localT time.Time) *groupAcc {
		wd := localT.Weekday()
		if wd == time.Saturday || wd == time.Sunday {
			return wkend
		}
		return wkday
	}

	for d := startLocal; d.Before(endLocal); d = d.AddDate(0, 0, 1) {
		g := pickGroup(d)
		g.stats.WindowDays++
		g.totalBasal += integrateDailyBasal(basals, d.UTC(), d.AddDate(0, 0, 1).UTC())
	}

	for _, b := range bgs {
		g := pickGroup(b.local)
		dayKey := b.local.Format("2006-01-02")
		g.activeDays[dayKey] = true
		g.bgActiveDays[dayKey] = true
		g.stats.ReadingCount++
		if isCensoredHigh(b.source) {
			continue
		}
		g.numericSum += b.value
		g.numericCount++
		if b.value >= 70.0 && b.value <= 180.0 {
			g.tirCount++
		}
	}

	for _, m := range meals {
		g := pickGroup(m.local)
		g.activeDays[m.local.Format("2006-01-02")] = true
		g.stats.MealCount++
		g.totalCarbs += m.carbs
	}

	for _, bo := range boluses {
		g := pickGroup(bo.local)
		g.activeDays[bo.local.Format("2006-01-02")] = true
		g.stats.BolusCount++
		g.totalBolus += bo.units
	}

	finalize := func(g *groupAcc) EndoDayGroupStats {
		s := g.stats
		s.ActiveDays = len(g.activeDays)
		if s.ReadingCount > 0 {
			s.TIRPct = round1(100.0 * float64(g.tirCount) / float64(s.ReadingCount))
		}
		if g.numericCount > 0 {
			s.MeanBG = round1(g.numericSum / float64(g.numericCount))
		}

		denom := float64(s.WindowDays)
		if dataMode == "fingerstick" || dataMode == "empty" {
			if s.ActiveDays > 0 {
				denom = float64(s.ActiveDays)
			}
		} else if len(g.bgActiveDays) > 0 && len(g.bgActiveDays) < s.WindowDays {
			denom = float64(len(g.bgActiveDays))
		}
		if denom < 1 {
			denom = 1
		}

		if s.ActiveDays > 0 {
			s.AvgDailyCarbsG = round1(g.totalCarbs / denom)
			s.AvgDailyBolusU = round2(g.totalBolus / denom)
			if s.WindowDays > 0 {
				s.AvgDailyBasalU = round2(g.totalBasal / float64(s.WindowDays))
			}
			s.AvgDailyInsulinU = round2(s.AvgDailyBolusU + s.AvgDailyBasalU)
		}
		return s
	}

	return &EndoWeekdayWeekend{
		Weekday: finalize(wkday),
		Weekend: finalize(wkend),
	}
}

type bgEpisode struct {
	start time.Time
	end   time.Time
	nadir float64
}

func detectBGEpisodes(bgs []rawBGEvent, trigger func(rawBGEvent) bool) []bgEpisode {
	const maxGap = 60 * time.Minute
	const minRecovery = 15 * time.Minute

	var episodes []bgEpisode
	inEp := false
	var ep bgEpisode
	var lastTriggerTS time.Time
	hasRecoveryStart := false
	var recoveryStartTS time.Time

	closeEp := func() {
		if inEp {
			episodes = append(episodes, ep)
			inEp = false
			hasRecoveryStart = false
		}
	}

	for _, b := range bgs {
		if inEp {
			if b.ts.Sub(lastTriggerTS) > maxGap || (hasRecoveryStart && b.ts.Sub(recoveryStartTS) >= minRecovery) {
				closeEp()
			}
		}

		triggered := trigger(b)
		if !inEp {
			if triggered {
				inEp = true
				ep = bgEpisode{start: b.ts, end: b.ts, nadir: b.value}
				lastTriggerTS = b.ts
				hasRecoveryStart = false
			}
			continue
		}

		if triggered {
			ep.end = b.ts
			lastTriggerTS = b.ts
			hasRecoveryStart = false
			if !isCensoredHigh(b.source) && b.value < ep.nadir {
				ep.nadir = b.value
			}
		} else {
			if !hasRecoveryStart {
				hasRecoveryStart = true
				recoveryStartTS = b.ts
			}
		}
	}

	closeEp()
	return episodes
}

func computeEventSummary(bgs []rawBGEvent) EndoEventSummary {
	if len(bgs) == 0 {
		return EndoEventSummary{}
	}

	lows := detectBGEpisodes(bgs, func(b rawBGEvent) bool {
		return !isCensoredHigh(b.source) && b.value < 70.0
	})
	highs := detectBGEpisodes(bgs, func(b rawBGEvent) bool {
		return isCensoredHigh(b.source) || b.value > 250.0
	})

	low54Count := 0
	for _, ep := range lows {
		if ep.nadir < 54.0 {
			low54Count++
		}
	}

	reboundCount := 0
	bgIdx := 0
	for i, ep := range lows {
		winEnd := ep.end.Add(3 * time.Hour)
		if i+1 < len(lows) && lows[i+1].start.Before(winEnd) {
			winEnd = lows[i+1].start
		}
		for bgIdx < len(bgs) && !bgs[bgIdx].ts.After(ep.end) {
			bgIdx++
		}
		for j := bgIdx; j < len(bgs); j++ {
			b := bgs[j]
			if !b.ts.Before(winEnd) && b.ts.After(ep.end.Add(3*time.Hour)) {
				break
			}
			if i+1 < len(lows) && !b.ts.Before(lows[i+1].start) {
				break
			}
			if b.ts.After(ep.end) && !b.ts.After(ep.end.Add(3*time.Hour)) {
				if isCensoredHigh(b.source) || b.value > 180.0 {
					reboundCount++
					break
				}
			}
		}
	}

	return EndoEventSummary{
		Low70Count:       len(lows),
		Low54Count:       low54Count,
		High250Count:     len(highs),
		ReboundHighCount: reboundCount,
	}
}

type richReportMeal struct {
	ts                          time.Time
	carbs, fat, protein, su, fi float64
	gi                          float64
}

func computeEstimatedContinuousTIR(
	conn *sql.DB,
	bgEvents []rawBGEvent,
	boluses []rawBolusEvent,
	basals []rawBasalChange,
	allSites []rawSiteChange,
	startUTC, endUTC time.Time,
	loc *time.Location,
) (*EndoEstimatedTIR, []EndoHourlyAGP) {
	const maxGapHours = 8.0
	const maxGap = 8 * time.Hour

	anchors := make([]rawBGEvent, 0, len(bgEvents))
	for _, b := range bgEvents {
		if isCensoredHigh(b.source) || b.value <= 0 || b.value >= 600.0 {
			continue
		}
		anchors = append(anchors, b)
	}
	if len(anchors) < 2 {
		return nil, nil
	}

	// Partition anchors into contiguous spans separated by at most maxGap (8h).
	var clusters [][]rawBGEvent
	currCluster := []rawBGEvent{anchors[0]}
	for i := 1; i < len(anchors); i++ {
		if anchors[i].ts.Sub(anchors[i-1].ts) <= maxGap {
			currCluster = append(currCluster, anchors[i])
		} else {
			if len(currCluster) >= 2 {
				clusters = append(clusters, currCluster)
			}
			currCluster = []rawBGEvent{anchors[i]}
		}
	}
	if len(currCluster) >= 2 {
		clusters = append(clusters, currCluster)
	}
	if len(clusters) == 0 {
		return nil, nil
	}

	weight := GetPatientWeightKg()
	champParams := FetchChampionParameters()

	firstStart := clusters[0][0].ts.Add(-4 * time.Hour)
	lastEnd := clusters[len(clusters)-1][len(clusters[len(clusters)-1])-1].ts.Add(5 * time.Minute)
	if !firstStart.After(startUTC.Add(-4 * time.Hour)) {
		firstStart = startUTC.Add(-4 * time.Hour)
	}

	var richMeals []richReportMeal
	if rows, err := conn.Query(
		`SELECT timestamp, COALESCE(carbs_g,0), COALESCE(fat_g,0), COALESCE(protein_g,0),
		        COALESCE(sugar_g,0), COALESCE(fiber_g,0), COALESCE(glycemic_index,0)
		 FROM meals WHERE datetime(timestamp) >= datetime(?) AND datetime(timestamp) < datetime(?)
		 ORDER BY datetime(timestamp) ASC`,
		firstStart.UTC().Format("2006-01-02 15:04:05"),
		lastEnd.UTC().Format("2006-01-02 15:04:05"),
	); err == nil {
		for rows.Next() {
			var tsStr string
			var rm richReportMeal
			if err := rows.Scan(&tsStr, &rm.carbs, &rm.fat, &rm.protein, &rm.su, &rm.fi, &rm.gi); err == nil {
				if ts, err := parseFlexibleTimestamp(tsStr); err == nil {
					rm.ts = ts
					richMeals = append(richMeals, rm)
				}
			}
		}
		rows.Close()
	}

	rawMeds, _ := GetMedicationDosesInRange(firstStart.Add(-48*time.Hour), lastEnd)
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
	siteTimes := make([]time.Time, 0, len(allSites))
	for _, s := range allSites {
		siteTimes = append(siteTimes, s.ts)
	}
	sensorTimes, _ := GetSensorChangeTimesUpTo(lastEnd)

	// Track A (A6): bounded rate lookup for EnKF input. An unbounded carry let a
	// stale historical rate feed model input indefinitely; now only points within
	// maxReportBasalCarry of t count as valid evidence, and 1.125 is used only as
	// an explicit modeling assumption when no fresh evidence exists. A known
	// 0.0 U/hr suspension within its validity window passes through unchanged
	// (EnKF accepts nonnegative zero; unknown is NOT zero).
	basalRateAt := func(t time.Time) float64 {
		var chosen *rawBasalChange
		for i := range basals {
			if !basals[i].ts.After(t) {
				chosen = &basals[i]
			} else {
				break
			}
		}
		if chosen != nil && t.Sub(chosen.ts) <= maxReportBasalCarry {
			return chosen.rate
		}
		return 1.125 // explicit configured modeling assumption, not observed telemetry
	}

	agpBuckets := make([][]float64, 24)
	var coveredSteps int
	var veryLow, low, inRange, high, veryHigh int
	var sumBG float64
	const nMembers = 15
	memberInRange := make([]int, nMembers)

	for _, cluster := range clusters {
		cStart := cluster[0].ts.Truncate(5 * time.Minute)
		cEnd := cluster[len(cluster)-1].ts.Truncate(5 * time.Minute)
		numSteps := int(cEnd.Sub(cStart).Minutes()/5.0) + 1
		if numSteps < 2 {
			continue
		}

		steps := make([]mpc.TimeStep, numSteps)
		for i := 0; i < numSteps; i++ {
			t := cStart.Add(time.Duration(i*5) * time.Minute)
			localT := t.In(loc)
			hr := float64(localT.Hour()) + float64(localT.Minute())/60.0
			steps[i] = mpc.TimeStep{
				Timestamp:     t.Format(time.RFC3339),
				BasalRateUHr:  basalRateAt(t.Add(5 * time.Minute)),
				TimeSin:       math.Sin(2.0 * math.Pi * hr / 24.0),
				TimeCos:       math.Cos(2.0 * math.Pi * hr / 24.0),
				TimeSinceMeal: 720.0,
			}
		}

		// Populate boluses in [cStart, cEnd+5m)
		for _, bo := range boluses {
			if bo.ts.Before(cStart) || !bo.ts.Before(cEnd.Add(5*time.Minute)) {
				continue
			}
			idx := int(bo.ts.Sub(cStart).Minutes() / 5.0)
			if idx >= 0 && idx < numSteps {
				steps[idx].ActiveInsulin += bo.units
			}
		}

		// Track last meal and spread overlapping meals matching history.go / benchmark
		lastMealTS := cStart.Add(-12 * time.Hour)
		mealPtr := 0
		for mealPtr < len(richMeals) && richMeals[mealPtr].ts.Before(cStart) {
			if richMeals[mealPtr].carbs > 0 {
				lastMealTS = richMeals[mealPtr].ts
			}
			totalMass := richMeals[mealPtr].carbs + richMeals[mealPtr].fat + richMeals[mealPtr].protein + richMeals[mealPtr].fi
			if totalMass > 0 {
				durMin := int(math.Max(1.0, math.Ceil(totalMass/22.0)))
				spread := int(math.Ceil(float64(durMin) / 5.0))
				if spread < 1 {
					spread = 1
				}
				mStartIdx := int(math.Floor(richMeals[mealPtr].ts.Sub(cStart).Minutes() / 5.0))
				for j := 0; j < spread; j++ {
					k := mStartIdx + j
					if k >= 0 && k < numSteps {
						steps[k].CarbsG += richMeals[mealPtr].carbs / float64(spread)
						steps[k].FatG += richMeals[mealPtr].fat / float64(spread)
						steps[k].ProteinG += richMeals[mealPtr].protein / float64(spread)
						steps[k].SugarsG += richMeals[mealPtr].su / float64(spread)
						steps[k].FiberG += richMeals[mealPtr].fi / float64(spread)
						if steps[k].GlycemicIndex == 0 && richMeals[mealPtr].carbs > 0 && richMeals[mealPtr].gi > 0 {
							steps[k].GlycemicIndex = richMeals[mealPtr].gi
						}
					}
				}
			}
			mealPtr++
		}
		for i := 0; i < numSteps; i++ {
			t := cStart.Add(time.Duration(i*5) * time.Minute)
			tEnd := t.Add(5 * time.Minute)
			for mealPtr < len(richMeals) && richMeals[mealPtr].ts.Before(tEnd) {
				rm := richMeals[mealPtr]
				if rm.carbs > 0 {
					lastMealTS = rm.ts
				}
				totalMass := rm.carbs + rm.fat + rm.protein + rm.fi
				if totalMass > 0 {
					durMin := int(math.Max(1.0, math.Ceil(totalMass/22.0)))
					spread := int(math.Ceil(float64(durMin) / 5.0))
					if spread < 1 {
						spread = 1
					}
					for j := 0; j < spread && i+j < numSteps; j++ {
						steps[i+j].CarbsG += rm.carbs / float64(spread)
						steps[i+j].FatG += rm.fat / float64(spread)
						steps[i+j].ProteinG += rm.protein / float64(spread)
						steps[i+j].SugarsG += rm.su / float64(spread)
						steps[i+j].FiberG += rm.fi / float64(spread)
						if steps[i+j].GlycemicIndex == 0 && rm.carbs > 0 && rm.gi > 0 {
							steps[i+j].GlycemicIndex = rm.gi
						}
					}
				}
				mealPtr++
			}
			tsm := t.Sub(lastMealTS).Minutes()
			if tsm < 0 {
				tsm = 0
			}
			steps[i].TimeSinceMeal = tsm
		}

		initTSM := steps[0].TimeSinceMeal
		initBasal := steps[0].BasalRateUHr
		enkf := filter.NewEnKF(weight, initBasal, initTSM, cluster[0].value, champParams, false)
		if !cStart.IsZero() {
			enkf.SetTrailing72hBG(QueryTrailingMeanBG(getDB(), cStart, 72*time.Hour, 12))
		}
		for _, sm := range enkf.Models {
			if len(optMeds) > 0 {
				optimizer.PreseedStimulantPKState(sm, cStart, optMeds)
			}
		}

		medIdx := 0
		for medIdx < len(optMeds) {
			if dt, err := parseFlexibleTimestamp(optMeds[medIdx].Timestamp); err != nil || dt.Before(cStart) {
				medIdx++
				continue
			}
			break
		}
		anchorIdx := 0
		siteChangeIdx := 0
		for siteChangeIdx < len(siteTimes) && !siteTimes[siteChangeIdx].After(cStart) {
			siteChangeIdx++
		}

		for i := 0; i < numSteps; i++ {
			t := cStart.Add(time.Duration(i*5) * time.Minute)
			tEnd := t.Add(5 * time.Minute)
			enkf.SetAges(ageHoursAt(siteTimes, t, ActiveDevicesAt(t).Pump.SiteLifeHours), ageHoursAt(sensorTimes, t, trackedSensorAgeCapHours(ActiveDevicesAt(t).Sensor)))

			for medIdx < len(optMeds) {
				dt, err := parseFlexibleTimestamp(optMeds[medIdx].Timestamp)
				if err != nil || dt.Before(t) {
					medIdx++
					continue
				}
				if dt.Before(tEnd) {
					enkf.AddStimulantDose(optMeds[medIdx].DoseMg, optMeds[medIdx].Medication == "adderall_xr")
					medIdx++
				} else {
					break
				}
			}

			if i > 0 {
				enkf.PredictStep(steps[i], t, 0.0)
			}
			for anchorIdx < len(cluster) && cluster[anchorIdx].ts.Before(tEnd) {
				if !cluster[anchorIdx].ts.Before(t) {
					src := glucose.SourceCGM
					if isBGM(cluster[anchorIdx].source) {
						src = glucose.SourceFingerstick
					}
					enkf.AssimilateObservation(cluster[anchorIdx].value, src)
				}
				anchorIdx++
			}
			if siteChangeIdx < len(siteTimes) {
				upTo := tEnd
				if cEnd.Before(upTo) {
					upTo = cEnd
				}
				advanceSiteChangesUpTo(enkf, siteTimes, &siteChangeIdx, upTo)
			}

			meanBG, _, _, _, _ := enkf.Summary("fingerstick")
			if math.IsNaN(meanBG) || math.IsInf(meanBG, 0) || meanBG < 20.0 {
				meanBG = 40.0
			}
			sumBG += meanBG
			coveredSteps++

			switch {
			case meanBG < 54.0:
				veryLow++
			case meanBG < 70.0:
				low++
			case meanBG <= 180.0:
				inRange++
			case meanBG <= 250.0:
				high++
			default:
				veryHigh++
			}

			for mi, sm := range enkf.Models {
				if mi < nMembers {
					mbg := sm.GetPlasmaBG()
					if mbg >= 70.0 && mbg <= 180.0 {
						memberInRange[mi]++
					}
				}
			}

			hrIdx := t.In(loc).Hour()
			if hrIdx >= 0 && hrIdx < 24 {
				agpBuckets[hrIdx] = append(agpBuckets[hrIdx], meanBG)
			}
		}
	}

	if coveredSteps == 0 {
		return nil, nil
	}

	total := float64(coveredSteps)
	memberTIRs := make([]float64, nMembers)
	for mi := 0; mi < nMembers; mi++ {
		memberTIRs[mi] = 100.0 * float64(memberInRange[mi]) / total
	}
	sort.Float64s(memberTIRs)

	estAGP := make([]EndoHourlyAGP, 24)
	for h := 0; h < 24; h++ {
		vals := agpBuckets[h]
		label := fmt.Sprintf("%02d:00", h)
		if len(vals) == 0 {
			estAGP[h] = EndoHourlyAGP{Hour: h, Label: label}
			continue
		}
		sort.Float64s(vals)
		var bSum float64
		for _, v := range vals {
			bSum += v
		}
		estAGP[h] = EndoHourlyAGP{
			Hour:   h,
			Label:  label,
			Count:  len(vals),
			P10:    round1(linearPercentile(vals, 0.10)),
			P25:    round1(linearPercentile(vals, 0.25)),
			Median: round1(linearPercentile(vals, 0.50)),
			P75:    round1(linearPercentile(vals, 0.75)),
			P90:    round1(linearPercentile(vals, 0.90)),
			Mean:   round1(bSum / float64(len(vals))),
		}
	}

	return &EndoEstimatedTIR{
		Available:      true,
		Method:         "enkf_47state_continuous",
		MaxGapHours:    maxGapHours,
		CoveredHours:   round1(total * 5.0 / 60.0),
		CoveredSteps:   coveredSteps,
		SpanCount:      len(clusters),
		MeanBG:         round1(sumBG / total),
		TBRVeryLowPct:  round1(100.0 * float64(veryLow) / total),
		TBRLowPct:      round1(100.0 * float64(low) / total),
		TBRTotalPct:    round1(100.0 * float64(veryLow+low) / total),
		TIRPct:         round1(100.0 * float64(inRange) / total),
		TIRLowPct:      round1(linearPercentile(memberTIRs, 0.10)),
		TIRHighPct:     round1(linearPercentile(memberTIRs, 0.90)),
		TARHighPct:     round1(100.0 * float64(high) / total),
		TARVeryHighPct: round1(100.0 * float64(veryHigh) / total),
		TARTotalPct:    round1(100.0 * float64(high+veryHigh) / total),
	}, estAGP
}

func queryPatientProfileWeight(conn *sql.DB) (float64, string, error) {
	var w float64
	err := conn.QueryRow(`SELECT weight_kg FROM patient_profile LIMIT 1`).Scan(&w)
	return w, "", err
}
