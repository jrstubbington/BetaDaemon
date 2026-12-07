package main

import (
	"database/sql"
	"fmt"
	"math"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"betadaemon/core/mpc"
	"betadaemon/core/solver"
)

const (
	defaultCounterfactualDays    = 14
	maxCounterfactualDays        = 90
	counterfactualHorizonMin     = 240
	counterfactualBaselineLabel  = "Model-Estimated Clinical Counterfactual"
	counterfactualSparseObsCount = 6
)

// ClinicalCounterfactual holds the simulated forward ODE trajectory and summary
// metrics for a standard 100%-upfront ICR/CF clinical bolus from the exact same
// starting physiological state as /api/optimize.
type ClinicalCounterfactual struct {
	BolusU     float64   `json:"bolus_u"`
	Trajectory []float64 `json:"trajectory"`
	PeakBG     float64   `json:"peak_bg"`
	MinBG      float64   `json:"min_bg"`
	TIRPct     float64   `json:"tir_pct"`
}

// CounterfactualMealRow compares one historical optimized meal's observed 0-4h
// post-meal BG outcome against its model-estimated clinical upfront baseline.
type CounterfactualMealRow struct {
	ID                  int     `json:"id"`
	MealTime            string  `json:"meal_time"`
	DecisionTime        string  `json:"decision_time"`
	MealName            string  `json:"meal_name"`
	CarbsG              float64 `json:"carbs_g"`
	FatG                float64 `json:"fat_g"`
	ProteinG            float64 `json:"protein_g"`
	StartingBG          float64 `json:"starting_bg"`
	StartingIOB         float64 `json:"starting_iob"`
	Mode                string  `json:"mode"`
	ActualBolusU        float64 `json:"actual_bolus_u"`
	RecommendedBolusU   float64 `json:"recommended_bolus_u"`
	RecommendedPrebolus int     `json:"recommended_prebolus_min"`
	RecommendedDelayedU float64 `json:"recommended_delayed_u"`
	ClinicalBolusU      float64 `json:"clinical_bolus_u"`
	ObsCount            int     `json:"obs_count"`
	SparseObs           bool    `json:"sparse_obs"`
	ActualPeakBG        float64 `json:"actual_peak_bg"`
	ClinicalPeakBG      float64 `json:"clinical_peak_bg"`
	PeakDeltaMgDl       float64 `json:"peak_delta_mg_dl"`
	ActualMinBG         float64 `json:"actual_min_bg"`
	ClinicalMinBG       float64 `json:"clinical_min_bg"`
	MinDeltaMgDl        float64 `json:"min_delta_mg_dl"`
	ActualTIRPct        float64 `json:"actual_tir_pct"`
	ClinicalTIRPct      float64 `json:"clinical_tir_pct"`
	TIRDeltaPct         float64 `json:"tir_delta_pct"`
	HypoAvoided         bool    `json:"hypo_avoided"`
	HypoIncurred        bool    `json:"hypo_incurred"`
	Outcome             string  `json:"outcome"`
	OutcomeReason       string  `json:"outcome_reason"`
}

// CounterfactualScorecardResponse is returned by GET /api/research/counterfactual.
type CounterfactualScorecardResponse struct {
	Days                  int                     `json:"days"`
	WindowStart           string                  `json:"window_start"`
	WindowEnd             string                  `json:"window_end"`
	BaselineLabel         string                  `json:"baseline_label"`
	ICR                   float64                 `json:"icr"`
	CF                    float64                 `json:"cf"`
	TargetBG              float64                 `json:"target_bg"`
	MealsEvaluated        int                     `json:"meals_evaluated"`
	AvgPeakDeltaMgDl      *float64                `json:"avg_peak_delta_mg_dl"`
	AvgTIRDeltaPct        *float64                `json:"avg_tir_delta_pct"`
	HyposAvoided          int                     `json:"hypos_avoided"`
	Wins                  int                     `json:"wins"`
	Ties                  int                     `json:"ties"`
	Losses                int                     `json:"losses"`
	SkippedExcluded       int                     `json:"skipped_excluded"`
	SkippedInsufficientBG int                     `json:"skipped_insufficient_bg"`
	SkippedNoState        int                     `json:"skipped_no_state"`
	Meals                 []CounterfactualMealRow `json:"meals"`
}

func computeTrajectoryMetrics(values []float64) (peakBG, minBG, tirPct float64) {
	count := 0
	inRange := 0
	peak := 0.0
	minVal := 0.0
	for _, raw := range values {
		if math.IsNaN(raw) || math.IsInf(raw, 0) {
			continue
		}
		v := raw
		if v < 0 {
			v = 0
		}
		if count == 0 {
			peak = v
			minVal = v
		} else {
			if v > peak {
				peak = v
			}
			if v < minVal {
				minVal = v
			}
		}
		if v >= 70.0 && v <= 180.0 {
			inRange++
		}
		count++
	}
	if count == 0 {
		return 0, 0, 0
	}
	tir := (float64(inRange) / float64(count)) * 100.0
	return round1Clean(peak), round1Clean(minVal), round1Clean(tir)
}

func buildClinicalUpfrontSchedule(bolusU float64, bgSched *mpc.FutureSchedule) mpc.DoseSchedule {
	var boluses []mpc.DiscreteBolus
	if bolusU > 0 {
		boluses = []mpc.DiscreteBolus{{AtMin: 0, Units: bolusU}}
	}
	return mpc.DoseSchedule{
		MealStartMin: 0,
		Boluses:      boluses,
		Background:   bgSched,
	}
}

func runClinicalCounterfactual(
	physModel solver.Model,
	startMode string,
	horizonMin int,
	bgSched *mpc.FutureSchedule,
	carbs, sugar, fat, protein, fiber, gi float64,
	bg0, iob0 float64,
	settings UserSettings,
) *ClinicalCounterfactual {
	if physModel == nil || horizonMin <= 0 {
		return nil
	}
	rawRef, ok := computeICRReferenceBolus(carbs, bg0, settings.TargetBG, settings.ICR, settings.CF, iob0)
	if !ok {
		return nil
	}
	bolusU := round1Clean(rawRef)
	if bolusU < 0 {
		bolusU = 0
	}
	sched := buildClinicalUpfrontSchedule(bolusU, bgSched)
	modelClone := physModel.Clone()
	var traj []float64
	if startMode == "fingerstick" {
		traj, _ = mpc.PredictScheduleTrajectoryPlasma(modelClone, sched, horizonMin, carbs, sugar, fat, protein, fiber, gi)
	} else {
		traj, _ = mpc.PredictScheduleTrajectory(modelClone, sched, horizonMin, carbs, sugar, fat, protein, fiber, gi)
	}
	if len(traj) == 0 {
		return nil
	}
	peakBG, minBG, tirPct := computeTrajectoryMetrics(traj)
	return &ClinicalCounterfactual{
		BolusU:     bolusU,
		Trajectory: traj,
		PeakBG:     peakBG,
		MinBG:      minBG,
		TIRPct:     tirPct,
	}
}

func getUserSettingsFromConn(conn *sql.DB) UserSettings {
	settings := UserSettings{ICR: 10.0, CF: 40.0, TargetBG: 110.0}
	if conn == nil {
		return settings
	}
	rows, err := conn.Query(`SELECT key, value FROM user_settings`)
	if err != nil {
		return settings
	}
	defer rows.Close()
	for rows.Next() {
		var key string
		var value float64
		if err := rows.Scan(&key, &value); err == nil {
			switch key {
			case "icr":
				settings.ICR = value
			case "cf":
				settings.CF = value
			case "target_bg":
				settings.TargetBG = value
			}
		}
	}
	return settings
}

func classifyCounterfactualOutcome(actualPeak, actualMin, actualTIR, cfPeak, cfMin, cfTIR float64) (string, string) {
	if cfMin < 70.0 && actualMin >= 70.0 {
		return "win", "Avoided simulated hypo (<70 mg/dL)"
	}
	if actualMin < 70.0 && cfMin >= 70.0 {
		return "loss", "Actual hypo (<70 mg/dL); clinical stayed >=70"
	}
	if actualMin < 70.0 && cfMin < 70.0 {
		if actualMin-cfMin >= 10.0 {
			return "win", "Higher nadir during low"
		}
		if cfMin-actualMin >= 10.0 {
			return "loss", "Clinical nadir estimated higher"
		}
	}

	tirDelta := actualTIR - cfTIR
	if tirDelta >= 5.0 {
		return "win", fmt.Sprintf("+%.1f%% higher TIR", tirDelta)
	}
	if tirDelta <= -5.0 {
		return "loss", fmt.Sprintf("Clinical estimated +%.1f%% higher TIR", -tirDelta)
	}

	peakDelta := actualPeak - cfPeak
	if peakDelta <= -10.0 {
		return "win", fmt.Sprintf("Peak %.0f mg/dL lower", -peakDelta)
	}
	if peakDelta >= 10.0 {
		return "loss", fmt.Sprintf("Clinical peak %.0f mg/dL lower", peakDelta)
	}

	return "tie", "Equivalent glycemic outcome"
}

func handleResearchCounterfactual(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodOptions {
		w.WriteHeader(http.StatusOK)
		return
	}
	if r.Method != http.MethodGet {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	days := defaultCounterfactualDays
	if rawDays := strings.TrimSpace(r.URL.Query().Get("days")); rawDays != "" {
		parsed, err := strconv.Atoi(rawDays)
		if err != nil || parsed <= 0 {
			writeJSONError(w, http.StatusBadRequest, "days must be a positive integer")
			return
		}
		if parsed > maxCounterfactualDays {
			parsed = maxCounterfactualDays
		}
		days = parsed
	}

	resp, err := ComputeCounterfactualScorecard(getDB(), days, nowUTC(), time.Local)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

type counterfactualLogRow struct {
	id                   int
	createdAt            time.Time
	startingBG           float64
	carbsG               float64
	fatG                 float64
	proteinG             float64
	recommendedImmediate float64
	recommendedDelayed   float64
	recommendedPrebolus  int
	actualDose           *float64
	userNotes            string
}

type counterfactualMealEntry struct {
	ts      time.Time
	name    string
	carbsG  float64
	fatG    float64
	protein float64
	sugarG  float64
	fiberG  float64
	gi      float64
}

func hasExclusionOverlap(start, end time.Time, exclusions []ExclusionWindow, reasons ...string) bool {
	for _, w := range exclusions {
		reasonMatched := false
		for _, r := range reasons {
			if w.Reason == r {
				reasonMatched = true
				break
			}
		}
		if !reasonMatched {
			continue
		}
		if !w.EndTS.Before(start) && !w.StartTS.After(end) {
			return true
		}
	}
	return false
}

// ComputeCounterfactualScorecard evaluates past optimized meals from recommendation_log
// against a strictly causal model-estimated clinical upfront bolus counterfactual.
func ComputeCounterfactualScorecard(conn *sql.DB, days int, now time.Time, loc *time.Location) (*CounterfactualScorecardResponse, error) {
	if days <= 0 {
		days = defaultCounterfactualDays
	}
	if days > maxCounterfactualDays {
		days = maxCounterfactualDays
	}
	if loc == nil {
		loc = time.Local
	}
	endUTC := now.UTC()
	startUTC := endUTC.Add(-time.Duration(days) * 24 * time.Hour)

	settings := getUserSettingsFromConn(conn)
	resp := &CounterfactualScorecardResponse{
		Days:          days,
		WindowStart:   startUTC.Format(time.RFC3339),
		WindowEnd:     endUTC.Format(time.RFC3339),
		BaselineLabel: counterfactualBaselineLabel,
		ICR:           settings.ICR,
		CF:            settings.CF,
		TargetBG:      settings.TargetBG,
		Meals:         []CounterfactualMealRow{},
	}
	if conn == nil {
		return resp, nil
	}

	weight := 81.87
	if w, _, err := queryPatientProfileWeight(conn); err == nil && w > 30.0 && w < 250.0 {
		weight = w
	}

	startStr := startUTC.Format("2006-01-02 15:04:05")
	endStr := endUTC.Format("2006-01-02 15:04:05")

	logRows, err := conn.Query(
		`SELECT id, created_at, starting_bg, meal_carbs_g, meal_fat_g, meal_protein_g,
		        recommended_immediate, recommended_delayed, recommended_prebolus_min,
		        actual_dose, COALESCE(user_notes, '')
		 FROM recommendation_log
		 WHERE meal_carbs_g > 0
		   AND LOWER(COALESCE(user_action, '')) NOT IN ('ignored', 'skipped', 'rejected')
		   AND datetime(created_at) >= datetime(?)
		   AND datetime(created_at) <= datetime(?)
		 ORDER BY datetime(created_at) ASC, id ASC`,
		startStr, endStr,
	)
	if err != nil {
		return nil, err
	}
	defer logRows.Close()

	var rawLogs []counterfactualLogRow
	for logRows.Next() {
		var r counterfactualLogRow
		var tsStr string
		var actualDose sql.NullFloat64
		if scanErr := logRows.Scan(
			&r.id, &tsStr, &r.startingBG, &r.carbsG, &r.fatG, &r.proteinG,
			&r.recommendedImmediate, &r.recommendedDelayed, &r.recommendedPrebolus,
			&actualDose, &r.userNotes,
		); scanErr != nil {
			continue
		}
		ts, pErr := parseFlexibleTimestamp(tsStr)
		if pErr != nil {
			continue
		}
		r.createdAt = ts.UTC()
		if actualDose.Valid {
			v := actualDose.Float64
			r.actualDose = &v
		}
		rawLogs = append(rawLogs, r)
	}
	if err := logRows.Err(); err != nil {
		return nil, err
	}
	if len(rawLogs) == 0 {
		return resp, nil
	}

	// Deduplicate rapid re-saves of the same meal within 20 minutes and <=5g carbs (keep latest).
	logs := make([]counterfactualLogRow, 0, len(rawLogs))
	for _, r := range rawLogs {
		if len(logs) > 0 {
			prev := logs[len(logs)-1]
			if r.createdAt.Sub(prev.createdAt) <= 20*time.Minute && math.Abs(r.carbsG-prev.carbsG) <= 5.0 {
				logs[len(logs)-1] = r
				continue
			}
		}
		logs = append(logs, r)
	}

	mealRows, err := conn.Query(
		`SELECT timestamp, COALESCE(name, ''), carbs_g, fat_g, protein_g, sugar_g, fiber_g, glycemic_index
		 FROM meals
		 WHERE carbs_g > 0
		   AND datetime(timestamp) >= datetime(?)
		   AND datetime(timestamp) <= datetime(?)
		 ORDER BY datetime(timestamp) ASC`,
		startUTC.Add(-time.Hour).Format("2006-01-02 15:04:05"),
		endUTC.Add(2*time.Hour).Format("2006-01-02 15:04:05"),
	)
	var loggedMeals []counterfactualMealEntry
	if err == nil {
		defer mealRows.Close()
		for mealRows.Next() {
			var tsStr, name string
			var carbs, fat, prot, sugar, fiber, gi float64
			if scanErr := mealRows.Scan(&tsStr, &name, &carbs, &fat, &prot, &sugar, &fiber, &gi); scanErr != nil {
				continue
			}
			ts, pErr := parseFlexibleTimestamp(tsStr)
			if pErr != nil {
				continue
			}
			loggedMeals = append(loggedMeals, counterfactualMealEntry{
				ts:      ts.UTC(),
				name:    strings.TrimSpace(name),
				carbsG:  carbs,
				fatG:    fat,
				protein: prot,
				sugarG:  sugar,
				fiberG:  fiber,
				gi:      gi,
			})
		}
	}

	exclusions, _ := fetchExclusionsFromConn(conn, startUTC.Add(-time.Hour), endUTC.Add(5*time.Hour))

	var sumPeakDelta, sumTIRDelta float64

	for _, rec := range logs {
		decisionTime := rec.createdAt
		mealTime := decisionTime
		if rec.recommendedPrebolus > 0 {
			mealTime = decisionTime.Add(time.Duration(rec.recommendedPrebolus) * time.Minute)
		}
		mealName := strings.TrimSpace(rec.userNotes)
		if mealName == "" {
			mealName = "Optimized Meal"
		}
		carbs := rec.carbsG
		fat := rec.fatG
		protein := rec.proteinG
		sugar := 0.0
		fiber := 0.0
		gi := 0.0

		// Enrich from matching logged meal when available.
		bestIdx := -1
		bestScore := math.MaxFloat64
		carbTol := math.Max(10.0, 0.25*rec.carbsG)
		winStart := decisionTime.Add(-45 * time.Minute)
		winEnd := decisionTime.Add(90 * time.Minute)
		for i, m := range loggedMeals {
			if m.ts.Before(winStart) || m.ts.After(winEnd) {
				continue
			}
			carbDiff := math.Abs(m.carbsG - rec.carbsG)
			if carbDiff > carbTol {
				continue
			}
			timeDiffMin := math.Abs(m.ts.Sub(mealTime).Minutes())
			score := carbDiff*10.0 + timeDiffMin
			if score < bestScore {
				bestScore = score
				bestIdx = i
			}
		}
		if bestIdx >= 0 {
			m := loggedMeals[bestIdx]
			if m.name != "" {
				mealName = m.name
			}
			mealTime = m.ts
			carbs = m.carbsG
			fat = m.fatG
			protein = m.protein
			sugar = m.sugarG
			fiber = m.fiberG
			gi = m.gi
		}

		postEnd := mealTime.Add(time.Duration(counterfactualHorizonMin) * time.Minute)
		if hasExclusionOverlap(decisionTime, postEnd, exclusions, "site_leak", "occlusion") {
			resp.SkippedExcluded++
			continue
		}

		obsRows, qErr := conn.Query(
			`SELECT timestamp, value_mgdl, COALESCE(NULLIF(source,''), 'cgm')
			 FROM bg_readings
			 WHERE value_mgdl > 0
			   AND LOWER(COALESCE(source, '')) != 'fingerstick_hi'
			   AND datetime(timestamp) > datetime(?)
			   AND datetime(timestamp) <= datetime(?)
			 ORDER BY datetime(timestamp) ASC`,
			mealTime.Format("2006-01-02 15:04:05"),
			postEnd.Format("2006-01-02 15:04:05"),
		)
		if qErr != nil {
			continue
		}
		var obsValues []float64
		for obsRows.Next() {
			var tsStr, src string
			var val float64
			if scanErr := obsRows.Scan(&tsStr, &val, &src); scanErr != nil {
				continue
			}
			obsTS, pErr := parseFlexibleTimestamp(tsStr)
			if pErr != nil {
				continue
			}
			normSrc := normalizeBacktestBGSource(src, "cgm")
			if normSrc == "cgm" && IsTimestampExcludedByReasons(obsTS.UTC(), exclusions, "bad_sensor") {
				continue
			}
			obsValues = append(obsValues, val)
		}
		obsRows.Close()

		if len(obsValues) == 0 {
			resp.SkippedInsufficientBG++
			continue
		}

		// Anchor causal state strictly prior to both decisionTime and mealTime so the
		// meal's own executed immediate bolus and meal carbs never leak into IOB0.
		anchorTime := decisionTime
		if mealTime.Before(anchorTime) {
			anchorTime = mealTime
		}
		stateAnchor := anchorTime.Add(-5 * time.Second)
		cState, sErr := buildCausalEnKFStateAt(conn, weight, 8, stateAnchor)
		if sErr != nil || cState.MinutesSinceLastBG > 360.0 {
			resp.SkippedNoState++
			continue
		}

		bg0 := cState.EstMean
		if bg0 <= 0 {
			bg0 = rec.startingBG
		}
		cf := runClinicalCounterfactual(
			cState.PosteriorModel,
			cState.Mode,
			counterfactualHorizonMin,
			nil,
			carbs, sugar, fat, protein, fiber, gi,
			bg0, cState.IOB, settings,
		)
		if cf == nil {
			resp.SkippedNoState++
			continue
		}

		actualPeak, actualMin, actualTIR := computeTrajectoryMetrics(obsValues)

		recTotalU := round1Clean(rec.recommendedImmediate + rec.recommendedDelayed)
		actualBolusU := recTotalU
		if rec.actualDose != nil && *rec.actualDose >= 0 {
			actualBolusU = round1Clean(*rec.actualDose)
		} else {
			bWinStart := decisionTime.Add(-2 * time.Minute).Format("2006-01-02 15:04:05")
			bWinEnd := mealTime.Add(2 * time.Hour).Format("2006-01-02 15:04:05")
			boluses := deduplicateBoluses(queryReportBoluses(conn, bWinStart, bWinEnd, time.UTC))
			if len(boluses) > 0 {
				sumU := 0.0
				for _, b := range boluses {
					sumU += b.units
				}
				actualBolusU = round1Clean(sumU)
			}
		}

		peakDelta := round1Clean(actualPeak - cf.PeakBG)
		minDelta := round1Clean(actualMin - cf.MinBG)
		tirDelta := round1Clean(actualTIR - cf.TIRPct)
		hypoAvoided := cf.MinBG < 70.0 && actualMin >= 70.0
		hypoIncurred := actualMin < 70.0 && cf.MinBG >= 70.0
		outcome, reason := classifyCounterfactualOutcome(actualPeak, actualMin, actualTIR, cf.PeakBG, cf.MinBG, cf.TIRPct)

		row := CounterfactualMealRow{
			ID:                  rec.id,
			MealTime:            mealTime.In(loc).Format(time.RFC3339),
			DecisionTime:        decisionTime.In(loc).Format(time.RFC3339),
			MealName:            mealName,
			CarbsG:              round1Clean(carbs),
			FatG:                round1Clean(fat),
			ProteinG:            round1Clean(protein),
			StartingBG:          round1Clean(bg0),
			StartingIOB:         round1Clean(cState.IOB),
			Mode:                cState.Mode,
			ActualBolusU:        actualBolusU,
			RecommendedBolusU:   recTotalU,
			RecommendedPrebolus: rec.recommendedPrebolus,
			RecommendedDelayedU: round1Clean(rec.recommendedDelayed),
			ClinicalBolusU:      cf.BolusU,
			ObsCount:            len(obsValues),
			SparseObs:           len(obsValues) < counterfactualSparseObsCount,
			ActualPeakBG:        actualPeak,
			ClinicalPeakBG:      cf.PeakBG,
			PeakDeltaMgDl:       peakDelta,
			ActualMinBG:         actualMin,
			ClinicalMinBG:       cf.MinBG,
			MinDeltaMgDl:        minDelta,
			ActualTIRPct:        actualTIR,
			ClinicalTIRPct:      cf.TIRPct,
			TIRDeltaPct:         tirDelta,
			HypoAvoided:         hypoAvoided,
			HypoIncurred:        hypoIncurred,
			Outcome:             outcome,
			OutcomeReason:       reason,
		}
		resp.Meals = append(resp.Meals, row)

		resp.MealsEvaluated++
		sumPeakDelta += peakDelta
		sumTIRDelta += tirDelta
		if hypoAvoided {
			resp.HyposAvoided++
		}
		switch outcome {
		case "win":
			resp.Wins++
		case "loss":
			resp.Losses++
		default:
			resp.Ties++
		}
	}

	if resp.MealsEvaluated > 0 {
		n := float64(resp.MealsEvaluated)
		avgPeak := round1Clean(sumPeakDelta / n)
		avgTIR := round1Clean(sumTIRDelta / n)
		resp.AvgPeakDeltaMgDl = &avgPeak
		resp.AvgTIRDeltaPct = &avgTIR
	}

	sort.Slice(resp.Meals, func(i, j int) bool {
		return resp.Meals[i].MealTime > resp.Meals[j].MealTime
	})

	return resp, nil
}
