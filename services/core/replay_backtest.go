package main

import (
	"database/sql"
	"fmt"
	"log"
	"math"
	"sort"
	"strings"
	"time"

	"betadaemon/core/filter"
	"betadaemon/core/model/stubbington"
	"betadaemon/core/mpc"
	"betadaemon/core/optimizer"
	"betadaemon/core/solver"
	"betadaemon/pkg/glucose"
)

// CalibrationBacktestConfig configures a strictly causal EnKF observation-calibration replay.
type CalibrationBacktestConfig struct {
	StartUTC     time.Time
	EndUTC       time.Time
	Weight       float64
	SourceFilter string // "", "fingerstick", or "cgm"
}

// CalibrationRecord captures one out-of-sample observation step from a causal EnKF replay.
type CalibrationRecord struct {
	Timestamp           time.Time                     `json:"timestamp"`
	MinutesSincePrevObs float64                       `json:"minutes_since_prev_obs"`
	IOB                 float64                       `json:"iob"`
	COB                 float64                       `json:"cob"`
	OnlineISM           float64                       `json:"online_ism"`
	EGPOffset           float64                       `json:"egp_offset"`
	Excluded            bool                          `json:"excluded"`
	Diag                filter.ObservationDiagnostics `json:"diag"`
}

// CalibrationBacktestResult summarizes an out-of-sample EnKF uncertainty calibration replay.
type CalibrationBacktestResult struct {
	Records       []CalibrationRecord                  `json:"records"`
	Overall       filter.CalibrationSummary            `json:"overall"`
	ByGapBucket   map[string]filter.CalibrationSummary `json:"by_gap_bucket"`
	WarmStartTime time.Time                            `json:"warm_start_time"`
	ExcludedCount int                                  `json:"excluded_count"`
}

// MealReplayConfig configures a strictly causal closed-loop meal optimization replay.
type MealReplayConfig struct {
	StartUTC      time.Time
	EndUTC        time.Time
	Weight        float64
	MinCarbsG     float64
	LookbackHours int
	DeliveryMode  string // "extended_wave" (default) or "split_bolus"
}

// MealReplayRecord captures one historical meal and counterfactual Stochastic vs Deterministic optimization.
type MealReplayRecord struct {
	MealTime            time.Time `json:"meal_time"`
	DecisionTime        time.Time `json:"decision_time"`
	MealName            string    `json:"meal_name"`
	CarbsG              float64   `json:"carbs_g"`
	FatG                float64   `json:"fat_g"`
	ProteinG            float64   `json:"protein_g"`
	FiberG              float64   `json:"fiber_g"`
	GlycemicIndex       float64   `json:"glycemic_index"`
	Mode                string    `json:"mode"`
	MinutesSinceLastBG  float64   `json:"minutes_since_last_bg"`
	StartMeanBG         float64   `json:"start_mean_bg"`
	StartP10BG          float64   `json:"start_p10_bg"`
	StartIOB            float64   `json:"start_iob"`
	BGSlopeMgDlMin      float64   `json:"bg_slope_mg_dl_min"`
	ActualBolusU        float64   `json:"actual_bolus_u"`
	ActualPreBolusMin   int       `json:"actual_pre_bolus_min"`
	DetTotalU           float64   `json:"det_total_u"`
	DetImmU             float64   `json:"det_imm_u"`
	DetPreBolusMin      int       `json:"det_pre_bolus_min"`
	DetP10MinBG         float64   `json:"det_p10_min_bg"`
	DetMeanMinBG        float64   `json:"det_mean_min_bg"`
	StochTotalU         float64   `json:"stoch_total_u"`
	StochImmU           float64   `json:"stoch_imm_u"`
	StochDelayedU       float64   `json:"stoch_delayed_u"`
	StochPreBolusMin    int       `json:"stoch_pre_bolus_min"`
	StochP10MinBG       float64   `json:"stoch_p10_min_bg"`
	StochMeanMinBG      float64   `json:"stoch_mean_min_bg"`
	GuardThrottled      bool      `json:"guard_throttled"`
	ObservedMinPostBG   float64   `json:"observed_min_post_bg"`
	ObservedPostBGCount int       `json:"observed_post_bg_count"`
}

// MealReplaySummary aggregates closed-loop meal replay safety and dosing comparisons.
type MealReplaySummary struct {
	MealsReplayed         int     `json:"meals_replayed"`
	SkippedExcluded       int     `json:"skipped_excluded"`
	SkippedNoRecentBG     int     `json:"skipped_no_recent_bg"`
	MeanActualBolusU      float64 `json:"mean_actual_bolus_u"`
	MeanDetTotalU         float64 `json:"mean_det_total_u"`
	MeanStochTotalU       float64 `json:"mean_stoch_total_u"`
	MeanDetPreBolusMin    float64 `json:"mean_det_pre_bolus_min"`
	MeanStochPreBolusMin  float64 `json:"mean_stoch_pre_bolus_min"`
	MeanDetP10MinBG       float64 `json:"mean_det_p10_min_bg"`
	MeanStochP10MinBG     float64 `json:"mean_stoch_p10_min_bg"`
	DetP10Below70Count    int     `json:"det_p10_below_70_count"`
	StochP10Below70Count  int     `json:"stoch_p10_below_70_count"`
	GuardThrottledCount   int     `json:"guard_throttled_count"`
	ObservedPostHypoCount int     `json:"observed_post_hypo_count"`
}

// MealReplayResult holds per-meal replay records and aggregate summary statistics.
type MealReplayResult struct {
	Records []MealReplayRecord `json:"records"`
	Summary MealReplaySummary  `json:"summary"`
}

func fetchChampionParamsFromConn(conn *sql.DB) []float64 {
	defaultParams := optimizer.DefaultStubbingtonParams()
	if conn == nil {
		return defaultParams
	}
	var pIS, pGER, pEGP, pIA, pMeal, pDecay, pFat, pProtein, pAutoBasal, pVG float64
	var pGlucagonSens, pGlucagonRate, pKg4, pTauCGM, pSympGain, pKm0, pKtrMult, pRenalMult float64
	var pSympWithdraw, pSympNHGUInhib float64
	aDawnCol := "0.20"
	if connTableHasColumn(conn, "patient_parameters", "p_a_dawn") {
		aDawnCol = "COALESCE(p_a_dawn, 0.20)"
	}
	aFotfCol := "0.40"
	if connTableHasColumn(conn, "patient_parameters", "p_a_fotf") {
		aFotfCol = "COALESCE(p_a_fotf, 0.40)"
	}
	aFotfIRCol := "0.0"
	if connTableHasColumn(conn, "patient_parameters", "p_a_fotf_ir") {
		aFotfIRCol = "COALESCE(p_a_fotf_ir, 0.0)"
	}
	var pADawn, pAFotf, pAFotfIR float64
	err := conn.QueryRow(`
		SELECT p_is, p_ger, p_egp, p_ia, p_meal, p_decay, p_fat, p_protein, p_autobasal, p_vg,
		       p_glucagon_sens, p_glucagon_rate, p_kg4, p_tau_cgm, p_symp_gain, p_km0, p_ktr_mult, p_renal_mult,
		       COALESCE(p_symp_withdraw, 0.0), COALESCE(p_symp_nhgu_inhib, 0.0),
		       `+aDawnCol+`, `+aFotfCol+`, `+aFotfIRCol+`
		FROM patient_parameters
		WHERE `+validChampionWhere+`
		ORDER BY created_at DESC LIMIT 1
	`).Scan(&pIS, &pGER, &pEGP, &pIA, &pMeal, &pDecay, &pFat, &pProtein, &pAutoBasal, &pVG,
		&pGlucagonSens, &pGlucagonRate, &pKg4, &pTauCGM, &pSympGain, &pKm0, &pKtrMult, &pRenalMult,
		&pSympWithdraw, &pSympNHGUInhib, &pADawn, &pAFotf, &pAFotfIR)
	if err != nil {
		return defaultParams
	}
	return []float64{
		pIS, pGER, pEGP, pIA, pMeal, pDecay, pFat, pProtein, pAutoBasal, pVG,
		pGlucagonSens, pGlucagonRate, pKg4, pTauCGM, pSympGain, pKm0, pKtrMult, pRenalMult,
		pSympWithdraw, pSympNHGUInhib, pADawn, pAFotf, pAFotfIR,
	}
}

func fetchExclusionsFromConn(conn *sql.DB, start, end time.Time) ([]ExclusionWindow, error) {
	if conn == nil {
		return nil, nil
	}
	rows, err := conn.Query(
		`SELECT id, start_ts, end_ts, reason, COALESCE(notes,''), created_at
		 FROM exclusion_windows
		 WHERE datetime(end_ts) >= datetime(?) AND datetime(start_ts) <= datetime(?)
		 ORDER BY datetime(start_ts) ASC, id ASC`,
		start.UTC().Format("2006-01-02 15:04:05"),
		end.UTC().Format("2006-01-02 15:04:05"),
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ExclusionWindow
	for rows.Next() {
		w, scanErr := scanExclusionWindow(rows)
		if scanErr == nil && w != nil {
			out = append(out, *w)
		}
	}
	return out, rows.Err()
}

func fetchMedicationDosesFromConn(conn *sql.DB, start, end time.Time) ([]MedicationDose, error) {
	if conn == nil {
		return nil, nil
	}
	rows, err := conn.Query(
		`SELECT id, timestamp, medication, dose_mg, COALESCE(notes, '')
		 FROM medication_doses
		 WHERE datetime(timestamp) >= datetime(?) AND datetime(timestamp) < datetime(?)
		 ORDER BY datetime(timestamp) ASC`,
		start.UTC().Format("2006-01-02 15:04:05"),
		end.UTC().Format("2006-01-02 15:04:05"),
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []MedicationDose
	for rows.Next() {
		var d MedicationDose
		if err := rows.Scan(&d.ID, &d.Timestamp, &d.Medication, &d.DoseMg, &d.Notes); err == nil {
			out = append(out, d)
		}
	}
	return out, rows.Err()
}

func fetchLastMealBeforeFromConn(conn *sql.DB, t time.Time) time.Time {
	fallback := t.UTC().Add(-12 * time.Hour)
	if conn == nil {
		return fallback
	}
	var lastMealStr sql.NullString
	_ = conn.QueryRow(
		`SELECT timestamp FROM meals WHERE datetime(timestamp) <= datetime(?) AND carbs_g > 0 ORDER BY datetime(timestamp) DESC LIMIT 1`,
		t.UTC().Format("2006-01-02 15:04:05"),
	).Scan(&lastMealStr)
	if lastMealStr.Valid {
		if pt, err := parseFlexibleTimestamp(lastMealStr.String); err == nil {
			return pt.UTC()
		}
	}
	return fallback
}

func fetchLatestSiteOrSensorBeforeFromConn(conn *sql.DB, table string, t time.Time) *time.Time {
	if conn == nil || (table != "site_changes" && table != "sensor_changes") {
		return nil
	}
	var tsStr string
	err := conn.QueryRow(
		fmt.Sprintf(`SELECT timestamp FROM %s WHERE datetime(timestamp) <= datetime(?) ORDER BY datetime(timestamp) DESC LIMIT 1`, table),
		t.UTC().Format("2006-01-02 15:04:05"),
	).Scan(&tsStr)
	if err != nil {
		return nil
	}
	ts, err := parseFlexibleTimestamp(tsStr)
	if err != nil {
		return nil
	}
	u := ts.UTC()
	return &u
}

func fetchSiteChangeTimesInRangeFromConn(conn *sql.DB, startUTC, endUTC time.Time) []time.Time {
	if conn == nil || !endUTC.After(startUTC) {
		return nil
	}
	rows, err := conn.Query(
		`SELECT timestamp FROM site_changes WHERE datetime(timestamp) > datetime(?) AND datetime(timestamp) <= datetime(?) ORDER BY datetime(timestamp) ASC`,
		startUTC.UTC().Format("2006-01-02 15:04:05"),
		endUTC.UTC().Format("2006-01-02 15:04:05"),
	)
	if err != nil {
		return nil
	}
	defer rows.Close()
	var out []time.Time
	for rows.Next() {
		var tsStr string
		if err := rows.Scan(&tsStr); err != nil {
			continue
		}
		if ts, err := parseFlexibleTimestamp(tsStr); err == nil {
			out = append(out, ts.UTC())
		}
	}
	return out
}

func advanceSiteChangesUpTo(enkf *filter.EnKF, siteChanges []time.Time, idx *int, upTo time.Time) {
	if enkf == nil || idx == nil {
		return
	}
	fired := false
	for *idx < len(siteChanges) && !siteChanges[*idx].After(upTo) {
		fired = true
		*idx++
	}
	// MDI (SiteLifeHours == 0) has no infusion site: consume the events but do
	// not reset ISM (step 2.10).
	if fired && siteTrackingEnabled(ActiveDevicesAt(upTo).Pump) {
		enkf.HandleSiteChange()
	}
}

func fetchCausalHistoryRange(conn *sql.DB, startUTC, endUTC time.Time) []mpc.TimeStep {
	if conn == nil || !endUTC.After(startUTC) {
		return nil
	}
	startBucket := startUTC.UTC().Truncate(5 * time.Minute)
	nowCutoff := endUTC.UTC().Truncate(time.Second).Add(time.Second)

	var firstEventStr sql.NullString
	err := conn.QueryRow(`SELECT ts FROM (
		SELECT timestamp AS ts FROM bg_readings
		UNION ALL
		SELECT timestamp AS ts FROM insulin_doses
		UNION ALL
		SELECT timestamp AS ts FROM meals
	) WHERE datetime(ts) <= datetime(?) ORDER BY datetime(ts) ASC LIMIT 1`,
		endUTC.UTC().Format("2006-01-02 15:04:05"),
	).Scan(&firstEventStr)
	if err == nil && firstEventStr.Valid {
		if firstEvent, pErr := parseFlexibleTimestamp(firstEventStr.String); pErr == nil && firstEvent.After(startBucket) {
			startBucket = firstEvent.UTC().Truncate(5 * time.Minute)
		}
	}

	totalDuration := endUTC.UTC().Sub(startBucket)
	numSteps := int(math.Ceil(totalDuration.Minutes() / 5.0))
	if numSteps <= 0 {
		return nil
	}

	history := make([]mpc.TimeStep, numSteps)
	lastMealTime := fetchLastMealBeforeFromConn(conn, startBucket)
	for i := 0; i < numSteps; i++ {
		bucketTime := startBucket.Add(time.Duration(i*5) * time.Minute)
		bucketEnd := bucketTime.Add(5 * time.Minute)
		if bucketEnd.After(nowCutoff) {
			bucketEnd = nowCutoff
		}
		history[i] = queryHistoryBucketRange(conn, bucketTime, bucketEnd, &lastMealTime)
	}

	reconcileCrossSourceBolusesInHistory(conn, startBucket, history, nowCutoff)
	out := spreadMealMacros(DeduplicateBolusesInHistory(history))
	applyExtendedBolusesToHistoryUntil(conn, startBucket, out, nowCutoff)
	return out
}

func normalizeBacktestBGSource(raw, fallback string) string {
	trimmed := strings.ToLower(strings.TrimSpace(raw))
	if trimmed == "" {
		return fallback
	}
	if isBGM(trimmed) {
		return glucose.SourceFingerstick
	}
	if trimmed == glucose.SourceCGM {
		return glucose.SourceCGM
	}
	return fallback
}

func gapBucketLabel(mins float64) string {
	switch {
	case mins <= 60.0:
		return "<=60m"
	case mins <= 180.0:
		return "60-180m"
	default:
		return ">180m"
	}
}

// RunEnKFCalibrationBacktest replays historical observations strictly causally against conn
// and reports out-of-sample EnKF predictive uncertainty and innovation calibration metrics.
func RunEnKFCalibrationBacktest(conn *sql.DB, cfg CalibrationBacktestConfig) (*CalibrationBacktestResult, error) {
	if conn == nil {
		return nil, fmt.Errorf("database connection is nil")
	}
	weight := cfg.Weight
	if weight <= 0 {
		weight = getPatientWeightKgFromConn(conn)
	}
	startUTC := cfg.StartUTC.UTC()
	endUTC := cfg.EndUTC.UTC()
	if !endUTC.After(startUTC) {
		return nil, fmt.Errorf("end time (%s) must be after start time (%s)", endUTC, startUTC)
	}
	srcFilter := normalizeBacktestBGSource(cfg.SourceFilter, "")

	history := fetchCausalHistoryRange(conn, startUTC, endUTC)
	if len(history) == 0 {
		return &CalibrationBacktestResult{ByGapBucket: map[string]filter.CalibrationSummary{}}, nil
	}

	defaultMode := "fingerstick"
	if srcFilter == "cgm" {
		defaultMode = "cgm"
	}

	firstObsIdx := -1
	simStartIdx := -1
	for i, step := range history {
		if step.HasBG && step.BGError > 0 && firstObsIdx == -1 {
			src := normalizeBacktestBGSource(step.BGSource, defaultMode)
			if srcFilter == "" || src == srcFilter {
				firstObsIdx = i
			}
		}
		if simStartIdx == -1 && ((step.HasBG && step.BGError > 0) || step.ActiveInsulin > 0 || step.ExtendedInsulinUHr > 0 || step.CarbsG > 0 || step.FatG > 0 || step.ProteinG > 0) {
			simStartIdx = i
		}
	}
	if firstObsIdx == -1 {
		return &CalibrationBacktestResult{ByGapBucket: map[string]filter.CalibrationSummary{}}, nil
	}
	if simStartIdx < 0 {
		simStartIdx = firstObsIdx
	}

	firstObsTime, _ := parseFlexibleTimestamp(history[firstObsIdx].Timestamp)
	firstObsTime = firstObsTime.UTC()
	simHistory := history[simStartIdx:]
	warmIdxInSim := firstObsIdx - simStartIdx

	basalRate := 1.0
	initialTSM := 360.0
	if simHistory[0].BasalRateUHr > 0 {
		basalRate = simHistory[0].BasalRateUHr
	}
	if simHistory[0].TimeSinceMeal > 0 {
		initialTSM = simHistory[0].TimeSinceMeal
	}

	startBG := history[firstObsIdx].BGError
	firstSrc := normalizeBacktestBGSource(history[firstObsIdx].BGSource, defaultMode)
	champParams := fetchChampionParamsFromConn(conn)
	// Devices actually in use over this window (not today's): see device_history.go.
	devTL := loadDeviceTimeline(conn)
	devAtStart := devTL.At(startUTC)
	enkf := filter.NewEnKF(weight, basalRate, initialTSM, startBG, champParams, filter.AutoBasalEnabled(devAtStart.Pump.SupportsAutoBasal, firstSrc))
	{
		uSettings := getUserSettingsFromConn(conn)
		enkf.SetAutoBasalConfig(ComputeRollingAdaptiveBasalUHrAt(conn, startUTC, basalRate), uSettings.MaxAutoBasalRate, uSettings.TargetBG)
	}

	simStartTime := startUTC
	if t0, err := parseFlexibleTimestamp(simHistory[0].Timestamp); err == nil {
		simStartTime = t0.UTC()
		var siteAge, sensorAge float64
		if p := devTL.At(t0).Pump; siteTrackingEnabled(p) {
			if lastSite := fetchLatestSiteOrSensorBeforeFromConn(conn, "site_changes", t0); lastSite != nil {
				if age := t0.Sub(*lastSite).Hours(); age > 0 && age <= p.SiteLifeHours {
					siteAge = age
				}
			}
		}
		if lastSensor := fetchLatestSiteOrSensorBeforeFromConn(conn, "sensor_changes", t0); lastSensor != nil {
			if age := t0.Sub(*lastSensor).Hours(); age > 0 && age <= trackedSensorAgeCapHours(devTL.At(t0).Sensor) {
				sensorAge = age
			}
		}
		enkf.SetAges(siteAge, sensorAge)
	}
	if !simStartTime.IsZero() {
		enkf.SetTrailing72hBG(QueryTrailingMeanBG(conn, simStartTime, 72*time.Hour, 12))
	}

	siteChanges := fetchSiteChangeTimesInRangeFromConn(conn, simStartTime, endUTC)
	siteChangeIdx := 0
	exclusions, _ := fetchExclusionsFromConn(conn, startUTC, endUTC.Add(5*time.Minute))
	siteResetApplied := make([]bool, len(exclusions))
	medDoses, _ := fetchMedicationDosesFromConn(conn, startUTC.Add(-48*time.Hour), endUTC.Add(5*time.Minute))
	medIdx := 0

	var (
		records       []CalibrationRecord
		validDiags    []filter.ObservationDiagnostics
		bucketDiags   = make(map[string][]filter.ObservationDiagnostics)
		excludedCount int
		prevObsTime   = firstObsTime
	)
	var hrGuard stubbington.HRSpikeGuard

	for i, step := range simHistory {
		stepTime, _ := parseFlexibleTimestamp(step.Timestamp)
		stepTime = stepTime.UTC()

		if !stepTime.IsZero() {
			for medIdx < len(medDoses) {
				doseTime, err := parseFlexibleTimestamp(medDoses[medIdx].Timestamp)
				if err != nil {
					medIdx++
					continue
				}
				if doseTime.Before(stepTime.Add(5 * time.Minute)) {
					isXR := medDoses[medIdx].Medication == "adderall_xr"
					enkf.AddStimulantDose(medDoses[medIdx].DoseMg, isXR)
					medIdx++
				} else {
					break
				}
			}
		}

		activityLevel := hrGuard.EffectiveActivityLevel(step.StepRate, step.HeartRateBPM, step.RestingHRBPM)
		enkf.PredictStep(step, stepTime, activityLevel)

		if step.HasBG && step.BGError > 0 {
			src := normalizeBacktestBGSource(step.BGSource, defaultMode)
			badCGM := isCGM(src) && IsTimestampExcludedByReasons(stepTime, exclusions, "bad_sensor")
			excluded := badCGM || IsTimestampExcludedByReasons(stepTime, exclusions, "site_leak", "occlusion")

			var diag filter.ObservationDiagnostics
			if !badCGM {
				diag = enkf.AssimilateObservationWithContext(step.BGError, src, filter.ObservationContext{
					ObsTime: stepTime,
					Meta:    sensorMetaFor(src, devTL.At(stepTime)),
				})
				if diag.SparseGated {
					log.Printf("[EnKF-SparseUpdate] calibration t=%s src=%s gap=%.0fmin reason=%s obs=%.0f innov=%.1f ISM=%.3f->%.3f EGP=%.3f->%.3f",
						stepTime.Format(time.RFC3339), src, diag.GapMin, diag.SparseReason,
						diag.ObsBG, diag.Innovation,
						diag.PreISM, diag.PostISM, diag.PreEGPOffset, diag.PostEGPOffset)
				}
			}

			// Skip scoring the initial warm-start reading (and anything before it) so metrics stay strictly out-of-sample.
			if i > warmIdxInSim && (srcFilter == "" || src == srcFilter) && !badCGM {
				gapMin := stepTime.Sub(prevObsTime).Minutes()
				if gapMin < 0 {
					gapMin = 0
				}
				prevObsTime = stepTime

				_, _, _, iob, cob := enkf.Summary(src)
				rec := CalibrationRecord{
					Timestamp:           stepTime,
					MinutesSincePrevObs: gapMin,
					IOB:                 iob,
					COB:                 cob,
					OnlineISM:           enkf.MeanISM(),
					EGPOffset:           enkf.MeanEGPOffset(),
					Excluded:            excluded,
					Diag:                diag,
				}
				records = append(records, rec)
				if excluded {
					excludedCount++
				} else {
					validDiags = append(validDiags, diag)
					lbl := gapBucketLabel(gapMin)
					bucketDiags[lbl] = append(bucketDiags[lbl], diag)
				}
			} else if i == warmIdxInSim && !stepTime.IsZero() {
				prevObsTime = stepTime
			}
		}

		if !stepTime.IsZero() && siteChangeIdx < len(siteChanges) {
			advanceSiteChangesUpTo(enkf, siteChanges, &siteChangeIdx, stepTime.Add(5*time.Minute))
		}

		if !stepTime.IsZero() && len(exclusions) > 0 {
			bucketEnd := stepTime.Add(5 * time.Minute)
			for j, w := range exclusions {
				if siteResetApplied[j] || (w.Reason != "site_leak" && w.Reason != "occlusion") {
					continue
				}
				if !w.EndTS.Before(startUTC) && !w.EndTS.After(endUTC) && !w.EndTS.After(bucketEnd) {
					enkf.ResetSubcutaneousDepot()
					siteResetApplied[j] = true
				}
			}
		}
	}

	advanceSiteChangesUpTo(enkf, siteChanges, &siteChangeIdx, endUTC)

	byGap := make(map[string]filter.CalibrationSummary, len(bucketDiags))
	for lbl, ds := range bucketDiags {
		byGap[lbl] = filter.SummarizeCalibration(ds)
	}

	return &CalibrationBacktestResult{
		Records:       records,
		Overall:       filter.SummarizeCalibration(validDiags),
		ByGapBucket:   byGap,
		WarmStartTime: firstObsTime,
		ExcludedCount: excludedCount,
	}, nil
}

type causalEnKFState struct {
	EnKF               *filter.EnKF
	PosteriorModel     solver.Model
	Mode               string
	EstMean            float64
	EstLow             float64
	IOB                float64
	BGSlopeMgDlMin     float64
	MinutesSinceLastBG float64
}

func buildCausalEnKFStateAt(conn *sql.DB, weight float64, lookbackHours int, decisionTime time.Time) (*causalEnKFState, error) {
	decisionTime = decisionTime.UTC()
	var tsStr, source string
	var lastVal float64
	err := conn.QueryRow(
		`SELECT timestamp, value_mgdl, COALESCE(NULLIF(source,''), 'cgm')
		 FROM bg_readings
		 WHERE value_mgdl > 0 AND datetime(timestamp) <= datetime(?)
		 ORDER BY datetime(timestamp) DESC LIMIT 1`,
		decisionTime.Format("2006-01-02 15:04:05"),
	).Scan(&tsStr, &lastVal, &source)
	if err != nil {
		return nil, err
	}
	lastTS, err := parseFlexibleTimestamp(tsStr)
	if err != nil {
		return nil, err
	}
	lastTS = lastTS.UTC()

	minsSinceLastBG := decisionTime.Sub(lastTS).Minutes()
	if minsSinceLastBG < 0 {
		minsSinceLastBG = 0
	}
	mode := "fingerstick"
	if isCGM(normalizeBacktestBGSource(source, glucose.SourceCGM)) && minsSinceLastBG <= 20.0 {
		mode = "cgm"
	}

	fetchHours := int(math.Ceil(minsSinceLastBG/60.0)) + 2
	if fetchHours < lookbackHours {
		fetchHours = lookbackHours
	}
	if fetchHours < 8 {
		fetchHours = 8
	}
	if fetchHours > 26 {
		fetchHours = 26
	}

	startUTC := decisionTime.Add(-time.Duration(fetchHours) * time.Hour)
	history := fetchCausalHistoryRange(conn, startUTC, decisionTime)
	if len(history) == 0 {
		return nil, fmt.Errorf("no causal history prior to %s", decisionTime)
	}

	startBG := lastVal
	simStartIdx := -1
	firstObsFound := false
	for i, step := range history {
		if step.HasBG && step.BGError > 0 && !firstObsFound {
			firstObsFound = true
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

	basalRate := 1.0
	initialTSM := 360.0
	if len(simHistory) > 0 {
		if simHistory[0].BasalRateUHr > 0 {
			basalRate = simHistory[0].BasalRateUHr
		}
		if simHistory[0].TimeSinceMeal > 0 {
			initialTSM = simHistory[0].TimeSinceMeal
		}
	}

	champParams := fetchChampionParamsFromConn(conn)
	devTL := loadDeviceTimeline(conn)
	devAtStart := devTL.At(startUTC)
	enkf := filter.NewEnKF(weight, basalRate, initialTSM, startBG, champParams, filter.AutoBasalEnabled(devAtStart.Pump.SupportsAutoBasal, mode))
	{
		uSettings := getUserSettingsFromConn(conn)
		enkf.SetAutoBasalConfig(ComputeRollingAdaptiveBasalUHrAt(conn, decisionTime, basalRate), uSettings.MaxAutoBasalRate, uSettings.TargetBG)
	}

	simStartTime := startUTC
	if len(simHistory) > 0 {
		if t0, pErr := parseFlexibleTimestamp(simHistory[0].Timestamp); pErr == nil {
			simStartTime = t0.UTC()
			var siteAge, sensorAge float64
			if p := devTL.At(t0).Pump; siteTrackingEnabled(p) {
				if lastSite := fetchLatestSiteOrSensorBeforeFromConn(conn, "site_changes", t0); lastSite != nil {
					if age := t0.Sub(*lastSite).Hours(); age > 0 && age <= p.SiteLifeHours {
						siteAge = age
					}
				}
			}
			if lastSensor := fetchLatestSiteOrSensorBeforeFromConn(conn, "sensor_changes", t0); lastSensor != nil {
				if age := t0.Sub(*lastSensor).Hours(); age > 0 && age <= trackedSensorAgeCapHours(devTL.At(t0).Sensor) {
					sensorAge = age
				}
			}
			enkf.SetAges(siteAge, sensorAge)
		}
	}
	if !simStartTime.IsZero() {
		enkf.SetTrailing72hBG(QueryTrailingMeanBG(conn, simStartTime, 72*time.Hour, 12))
	}

	siteChanges := fetchSiteChangeTimesInRangeFromConn(conn, simStartTime, decisionTime)
	siteChangeIdx := 0
	exclusions, _ := fetchExclusionsFromConn(conn, startUTC, decisionTime.Add(5*time.Minute))
	siteResetApplied := make([]bool, len(exclusions))
	medDoses, _ := fetchMedicationDosesFromConn(conn, startUTC.Add(-48*time.Hour), decisionTime.Add(time.Minute))
	medIdx := 0

	// Velocity-safety evidence tracked across accepted assimilations
	// (EnKF velocity safety plan §4).
	var lastAcceptedBG, prevAcceptedBG *AcceptedBGReading
	var lastUpdateSparse bool
	var hrGuard stubbington.HRSpikeGuard
	for _, step := range simHistory {
		stepTime, _ := parseFlexibleTimestamp(step.Timestamp)
		stepTime = stepTime.UTC()
		if !stepTime.IsZero() {
			for medIdx < len(medDoses) {
				doseTime, pErr := parseFlexibleTimestamp(medDoses[medIdx].Timestamp)
				if pErr != nil {
					medIdx++
					continue
				}
				if doseTime.Before(stepTime.Add(5 * time.Minute)) {
					isXR := medDoses[medIdx].Medication == "adderall_xr"
					enkf.AddStimulantDose(medDoses[medIdx].DoseMg, isXR)
					medIdx++
				} else {
					break
				}
			}
		}

		activityLevel := hrGuard.EffectiveActivityLevel(step.StepRate, step.HeartRateBPM, step.RestingHRBPM)
		enkf.PredictStep(step, stepTime, activityLevel)

		if step.HasBG && step.BGError > 0 {
			src := normalizeBacktestBGSource(step.BGSource, mode)
			if !(isCGM(src) && IsTimestampExcludedByReasons(stepTime, exclusions, "bad_sensor")) {
				diag := enkf.AssimilateObservationWithContext(step.BGError, src, filter.ObservationContext{
					ObsTime: stepTime,
					Meta:    sensorMetaFor(src, devTL.At(stepTime)),
				})
				prevAcceptedBG = lastAcceptedBG
				lastAcceptedBG = &AcceptedBGReading{Time: stepTime, ValueMgDl: step.BGError, Source: src}
				lastUpdateSparse = diag.SparseGated
				if diag.SparseGated {
					log.Printf("[EnKF-SparseUpdate] causal t=%s src=%s gap=%.0fmin reason=%s obs=%.0f innov=%.1f ISM=%.3f->%.3f EGP=%.3f->%.3f",
						stepTime.Format(time.RFC3339), src, diag.GapMin, diag.SparseReason,
						diag.ObsBG, diag.Innovation,
						diag.PreISM, diag.PostISM, diag.PreEGPOffset, diag.PostEGPOffset)
				}
			}
		}

		if !stepTime.IsZero() && siteChangeIdx < len(siteChanges) {
			advanceSiteChangesUpTo(enkf, siteChanges, &siteChangeIdx, stepTime.Add(5*time.Minute))
		}

		if !stepTime.IsZero() && len(exclusions) > 0 {
			bucketEnd := stepTime.Add(5 * time.Minute)
			for j, w := range exclusions {
				if siteResetApplied[j] || (w.Reason != "site_leak" && w.Reason != "occlusion") {
					continue
				}
				if !w.EndTS.Before(startUTC) && !w.EndTS.After(decisionTime) && !w.EndTS.After(bucketEnd) {
					enkf.ResetSubcutaneousDepot()
					siteResetApplied[j] = true
				}
			}
		}
	}

	advanceSiteChangesUpTo(enkf, siteChanges, &siteChangeIdx, decisionTime)

	for j, w := range exclusions {
		if siteResetApplied[j] || (w.Reason != "site_leak" && w.Reason != "occlusion") {
			continue
		}
		if !w.EndTS.Before(startUTC) && !w.EndTS.After(decisionTime) {
			enkf.ResetSubcutaneousDepot()
			siteResetApplied[j] = true
		}
	}

	estMean, estLow, _, rawIOB, _ := enkf.Summary(mode)

	startBolusStr := decisionTime.Add(-12 * time.Hour).Format("2006-01-02 15:04:05")
	endBolusStr := decisionTime.Format("2006-01-02 15:04:05")
	recentBoluses := deduplicateBoluses(queryReportBoluses(conn, startBolusStr, endBolusStr, time.UTC))
	if len(recentBoluses) > 0 && len(exclusions) > 0 {
		filtered := make([]rawBolusEvent, 0, len(recentBoluses))
		for _, b := range recentBoluses {
			if !IsTimestampExcludedByReasons(b.ts, exclusions, "site_leak", "occlusion") {
				filtered = append(filtered, b)
			}
		}
		recentBoluses = filtered
	}
	iob := rawIOB
	if len(recentBoluses) > 0 {
		if clinIOB := ComputeClinicalIOB(recentBoluses, decisionTime, devTL.At(decisionTime).Formulation.PeakMin, devTL.At(decisionTime).Formulation.DIAMin); clinIOB > iob {
			iob = clinIOB
		}
	}

	// Shared dG/dt source selector (EnKF velocity safety plan §4): identical
	// logic to the live optimizer path. dG/dt is never computed by
	// differencing replayed posterior means across a measurement-update
	// discontinuity; sparse / fingerstick-only re-anchors use the post-update
	// ODE derivative and dense CGM uses a <=20-min same-stream measured pair.
	postModel := enkf.PosteriorMeanModel()
	ev := filter.BGSlopeEvidence{
		Mode:         mode,
		SparseUpdate: lastUpdateSparse,
		LatestAgeMin: minsSinceLastBG,
		Posterior:    postModel,
		Meta:         sensorMetaFor("cgm", devTL.At(decisionTime)),
	}
	if prevAcceptedBG != nil {
		ev.PrevBG = prevAcceptedBG.ValueMgDl
		ev.PrevTime = prevAcceptedBG.Time
	}
	if lastAcceptedBG != nil {
		ev.LatestBG = lastAcceptedBG.ValueMgDl
		ev.LatestTime = lastAcceptedBG.Time
		ev.LatestIsCGM = isCGM(lastAcceptedBG.Source) &&
			prevAcceptedBG != nil && isCGM(prevAcceptedBG.Source)
	}
	vel := filter.SelectBGSlope(ev)
	bgSlope := vel.MgDlMin
	log.Printf("[MPC Velocity] causal replay source=%s slope=%.3f mg/dL/min (lastUpdateSparse=%v)",
		vel.Source, bgSlope, lastUpdateSparse)

	return &causalEnKFState{
		EnKF:               enkf,
		PosteriorModel:     postModel,
		Mode:               mode,
		EstMean:            estMean,
		EstLow:             estLow,
		IOB:                iob,
		BGSlopeMgDlMin:     bgSlope,
		MinutesSinceLastBG: minsSinceLastBG,
	}, nil
}

// RunMealReplayBacktest replays historical meals >= MinCarbsG strictly causally from conn
// and compares Deterministic CMA-ES vs Stochastic CVaR-MPC (+ meal-delay jitter + EnKF Guard).
func RunMealReplayBacktest(conn *sql.DB, cfg MealReplayConfig) (*MealReplayResult, error) {
	if conn == nil {
		return nil, fmt.Errorf("database connection is nil")
	}
	weight := cfg.Weight
	if weight <= 0 {
		weight = getPatientWeightKgFromConn(conn)
	}
	minCarbs := cfg.MinCarbsG
	if minCarbs <= 0 {
		minCarbs = 15.0
	}
	lookbackH := cfg.LookbackHours
	if lookbackH <= 0 {
		lookbackH = 12
	}
	deliveryMode := strings.ToLower(strings.TrimSpace(cfg.DeliveryMode))
	if deliveryMode != "split_bolus" {
		deliveryMode = "extended_wave"
	}

	startUTC := cfg.StartUTC.UTC()
	endUTC := cfg.EndUTC.UTC()
	exclusions, _ := fetchExclusionsFromConn(conn, startUTC.Add(-time.Hour), endUTC.Add(time.Hour))

	rows, err := conn.Query(
		`SELECT timestamp, COALESCE(name,''), carbs_g, fat_g, protein_g, sugar_g, fiber_g, glycemic_index
		 FROM meals
		 WHERE carbs_g >= ? AND datetime(timestamp) >= datetime(?) AND datetime(timestamp) <= datetime(?)
		 ORDER BY datetime(timestamp) ASC`,
		minCarbs,
		startUTC.Format("2006-01-02 15:04:05"),
		endUTC.Format("2006-01-02 15:04:05"),
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	type rawMealRow struct {
		ts                                    time.Time
		name                                  string
		carbs, fat, protein, sugar, fiber, gi float64
	}
	var meals []rawMealRow
	for rows.Next() {
		var tsStr, name string
		var carbs, fat, protein, sugar, fiber, gi float64
		if scanErr := rows.Scan(&tsStr, &name, &carbs, &fat, &protein, &sugar, &fiber, &gi); scanErr != nil {
			continue
		}
		ts, pErr := parseFlexibleTimestamp(tsStr)
		if pErr != nil {
			continue
		}
		meals = append(meals, rawMealRow{
			ts: ts.UTC(), name: name, carbs: carbs, fat: fat, protein: protein, sugar: sugar, fiber: fiber, gi: gi,
		})
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	res := &MealReplayResult{}
	dummyHist := make([]mpc.TimeStep, 24)
	const horizonMin = 600
	// Pump capabilities from the default profile (provider/pump plan steps 1.20, 2.1-2.4);
	// DefaultConstraints().MaxBolusU() == 30.0, byte-identical to the old literal.
	pumpConstraints := mpc.DefaultConstraints()
	maxBolus := pumpConstraints.MaxBolusU()

	for _, m := range meals {
		if IsTimestampExcludedByReasons(m.ts, exclusions, "site_leak", "occlusion") {
			res.Summary.SkippedExcluded++
			continue
		}

		// Collect associated boluses near the meal to determine actual pre-bolus decision time.
		winStart := m.ts.Add(-45 * time.Minute).Format("2006-01-02 15:04:05")
		winEnd := m.ts.Add(15 * time.Minute).Format("2006-01-02 15:04:05")
		nearBoluses := deduplicateBoluses(queryReportBoluses(conn, winStart, winEnd, time.UTC))

		var actualBolusU float64
		var earliestBolus time.Time
		for _, b := range nearBoluses {
			actualBolusU += b.units
			if earliestBolus.IsZero() || b.ts.Before(earliestBolus) {
				earliestBolus = b.ts
			}
		}

		decisionTime := m.ts.Add(-time.Minute)
		actualPB := 0
		if !earliestBolus.IsZero() && earliestBolus.Before(m.ts) {
			actualPB = int(math.Round(m.ts.Sub(earliestBolus).Minutes()))
			if bDec := earliestBolus.Add(-time.Minute); bDec.Before(decisionTime) {
				decisionTime = bDec
			}
		}

		cState, sErr := buildCausalEnKFStateAt(conn, weight, lookbackH, decisionTime)
		if sErr != nil || cState.MinutesSinceLastBG > 60.0 {
			res.Summary.SkippedNoRecentBG++
			continue
		}

		optCtx := &mpc.OptimizationContext{
			Ensemble:           cState.EnKF.StratifiedMPCMembers(),
			EstLowBG:           cState.EstLow,
			ActiveIOB:          cState.IOB,
			BGSlopeMgDlMin:     cState.BGSlopeMgDlMin,
			MinutesSinceLastBG: cState.MinutesSinceLastBG,
			UsePlasmaBG:        cState.Mode == "fingerstick",
			CVaRLambda:         0.65,
			Constraints:        &pumpConstraints,
			AutoBasalActive:    cState.Mode == "cgm",
		}

		var detRes, stochRes mpc.CMAESBolusResult
		if deliveryMode == "split_bolus" {
			detRes = mpc.OptimizeBolusSplitCMAESWithContext(
				cState.PosteriorModel.Clone(), dummyHist, horizonMin, maxBolus,
				m.carbs, m.sugar, m.fat, m.protein, m.fiber, m.gi, false, nil, nil,
			)
			stochRes = mpc.OptimizeBolusSplitCMAESWithContext(
				cState.PosteriorModel.Clone(), dummyHist, horizonMin, maxBolus,
				m.carbs, m.sugar, m.fat, m.protein, m.fiber, m.gi, false, nil, optCtx,
			)
		} else {
			detRes = mpc.OptimizeBolusMultiWaveCMAESWithContext(
				cState.PosteriorModel.Clone(), dummyHist, horizonMin, maxBolus,
				m.carbs, m.sugar, m.fat, m.protein, m.fiber, m.gi, false, nil, nil,
			)
			stochRes = mpc.OptimizeBolusMultiWaveCMAESWithContext(
				cState.PosteriorModel.Clone(), dummyHist, horizonMin, maxBolus,
				m.carbs, m.sugar, m.fat, m.protein, m.fiber, m.gi, false, nil, optCtx,
			)
		}

		// Apply the production 15-member EnKF Guard to stochSched.
		stochSched := stochRes.Schedule
		guardHorizon := mpc.GuardHorizonMin(horizonMin, stochSched.LastDeliveryMin())
		stochP10, stochMeanMin := cState.EnKF.PredictScheduleLowerBound(
			stochSched, guardHorizon, m.carbs, m.sugar, m.fat, m.protein, m.fiber, m.gi,
		)
		throttled := false
		for iter := 0; iter < 10 && stochP10 < 70.0 && stochSched.TotalUnits() > 0.1; iter++ {
			stochSched.Scale(0.85)
			throttled = true
			guardHorizon = mpc.GuardHorizonMin(horizonMin, stochSched.LastDeliveryMin())
			stochP10, stochMeanMin = cState.EnKF.PredictScheduleLowerBound(
				stochSched, guardHorizon, m.carbs, m.sugar, m.fat, m.protein, m.fiber, m.gi,
			)
		}
		stochPlan := stochRes.Plan
		if throttled {
			stochPlan = summarizeScheduleToBolusPlan(stochSched, deliveryMode)
			res.Summary.GuardThrottledCount++
		}

		detHorizon := mpc.GuardHorizonMin(horizonMin, detRes.Schedule.LastDeliveryMin())
		detP10, detMeanMin := cState.EnKF.PredictScheduleLowerBound(
			detRes.Schedule, detHorizon, m.carbs, m.sugar, m.fat, m.protein, m.fiber, m.gi,
		)

		// Check observed postprandial BG nadir in (decisionTime, decisionTime + 4h].
		postRows, _ := conn.Query(
			`SELECT value_mgdl FROM bg_readings
			 WHERE value_mgdl > 0 AND datetime(timestamp) > datetime(?) AND datetime(timestamp) <= datetime(?)`,
			decisionTime.Format("2006-01-02 15:04:05"),
			decisionTime.Add(4*time.Hour).Format("2006-01-02 15:04:05"),
		)
		obsMin := 0.0
		obsCount := 0
		if postRows != nil {
			for postRows.Next() {
				var v float64
				if postRows.Scan(&v) == nil && v > 0 {
					if obsCount == 0 || v < obsMin {
						obsMin = v
					}
					obsCount++
				}
			}
			postRows.Close()
		}

		rec := MealReplayRecord{
			MealTime:            m.ts,
			DecisionTime:        decisionTime,
			MealName:            m.name,
			CarbsG:              m.carbs,
			FatG:                m.fat,
			ProteinG:            m.protein,
			FiberG:              m.fiber,
			GlycemicIndex:       m.gi,
			Mode:                cState.Mode,
			MinutesSinceLastBG:  cState.MinutesSinceLastBG,
			StartMeanBG:         cState.EstMean,
			StartP10BG:          cState.EstLow,
			StartIOB:            cState.IOB,
			BGSlopeMgDlMin:      cState.BGSlopeMgDlMin,
			ActualBolusU:        actualBolusU,
			ActualPreBolusMin:   actualPB,
			DetTotalU:           detRes.Schedule.TotalUnits(),
			DetImmU:             detRes.Plan.ImmediateUnits,
			DetPreBolusMin:      detRes.Plan.PreBolusMin,
			DetP10MinBG:         detP10,
			DetMeanMinBG:        detMeanMin,
			StochTotalU:         stochSched.TotalUnits(),
			StochImmU:           stochPlan.ImmediateUnits,
			StochDelayedU:       stochPlan.DelayedUnits,
			StochPreBolusMin:    stochPlan.PreBolusMin,
			StochP10MinBG:       stochP10,
			StochMeanMinBG:      stochMeanMin,
			GuardThrottled:      throttled,
			ObservedMinPostBG:   obsMin,
			ObservedPostBGCount: obsCount,
		}
		res.Records = append(res.Records, rec)

		res.Summary.MealsReplayed++
		res.Summary.MeanActualBolusU += actualBolusU
		res.Summary.MeanDetTotalU += rec.DetTotalU
		res.Summary.MeanStochTotalU += rec.StochTotalU
		res.Summary.MeanDetPreBolusMin += float64(rec.DetPreBolusMin)
		res.Summary.MeanStochPreBolusMin += float64(rec.StochPreBolusMin)
		res.Summary.MeanDetP10MinBG += detP10
		res.Summary.MeanStochP10MinBG += stochP10
		if detP10 < 70.0 {
			res.Summary.DetP10Below70Count++
		}
		if stochP10 < 70.0 {
			res.Summary.StochP10Below70Count++
		}
		if obsCount > 0 && obsMin < 70.0 {
			res.Summary.ObservedPostHypoCount++
		}
	}

	if n := float64(res.Summary.MealsReplayed); n > 0 {
		res.Summary.MeanActualBolusU /= n
		res.Summary.MeanDetTotalU /= n
		res.Summary.MeanStochTotalU /= n
		res.Summary.MeanDetPreBolusMin /= n
		res.Summary.MeanStochPreBolusMin /= n
		res.Summary.MeanDetP10MinBG /= n
		res.Summary.MeanStochP10MinBG /= n
	}

	// Keep gap buckets deterministic if callers inspect sorted keys elsewhere.
	sort.Slice(res.Records, func(i, j int) bool {
		return res.Records[i].MealTime.Before(res.Records[j].MealTime)
	})

	return res, nil
}
