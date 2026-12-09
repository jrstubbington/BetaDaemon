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
	defaultCounterfactualDays       = 14
	maxCounterfactualDays           = 90
	counterfactualHorizonMin        = 240
	counterfactualBaselineLabel     = "Model-Estimated Clinical Counterfactual"
	counterfactualSparseObsCount    = 6
	counterfactualMinPostMealObs    = 3
	counterfactualMinMealCarbsG     = 20.0
	counterfactualOverlapMealCarbsG = 15.0
	counterfactualDoseTolPct        = 0.15
	counterfactualDoseTolMinU       = 0.25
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
	SampleCount         int     `json:"sample_count"`
	SparseObs           bool    `json:"sparse_obs"`
	ComparisonMethod    string  `json:"comparison_method"`
	AdherenceStatus     string  `json:"adherence_status"`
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
	IncludeDeviated       bool                    `json:"include_deviated"`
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
	SkippedOverlapping    int                     `json:"skipped_overlapping"`
	SkippedSmallSnack     int                     `json:"skipped_small_snack"`
	SkippedDeviated       int                     `json:"skipped_deviated"`
	SkippedUnoptimized    int                     `json:"skipped_unoptimized"`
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

	includeDeviated := false
	if rawInc := strings.TrimSpace(r.URL.Query().Get("include_deviated")); rawInc != "" {
		parsed, err := strconv.ParseBool(rawInc)
		if err != nil {
			writeJSONError(w, http.StatusBadRequest, "include_deviated must be a boolean")
			return
		}
		includeDeviated = parsed
	}

	resp, err := ComputeCounterfactualScorecardWithOptions(getDB(), days, includeDeviated, nowUTC(), time.Local)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, resp)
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

type counterfactualBolusEntry struct {
	id          int64
	ts          time.Time
	units       float64
	typ         string
	durationMin int
	decisionID  *int64
}

type counterfactualObs struct {
	ts     time.Time
	val    float64
	source string
}

type counterfactualResolvedRec struct {
	rec          RecommendationLogEntry
	decisionTime time.Time
	mealTime     time.Time
	mealName     string
	carbs        float64
	fat          float64
	protein      float64
	sugar        float64
	fiber        float64
	gi           float64
	bestMealIdx  int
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

func queryCounterfactualLoggedMeals(conn *sql.DB, startUTC, endUTC time.Time) []counterfactualMealEntry {
	mealRows, err := conn.Query(
		`SELECT timestamp, COALESCE(name, ''), carbs_g, fat_g, protein_g, sugar_g, fiber_g, glycemic_index
		 FROM meals
		 WHERE carbs_g > 0
		   AND datetime(timestamp) >= datetime(?)
		   AND datetime(timestamp) <= datetime(?)
		 ORDER BY datetime(timestamp) ASC`,
		startUTC.Add(-time.Hour).Format("2006-01-02 15:04:05"),
		endUTC.Add(5*time.Hour).Format("2006-01-02 15:04:05"),
	)
	if err != nil {
		return nil
	}
	defer mealRows.Close()

	var loggedMeals []counterfactualMealEntry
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
	return loggedMeals
}

func queryCounterfactualBoluses(conn *sql.DB, startUTC, endUTC time.Time) []counterfactualBolusEntry {
	rows, err := conn.Query(
		`SELECT id, timestamp, units, COALESCE(NULLIF(type,''), 'rapid'), COALESCE(duration_min, 0), decision_id
		 FROM insulin_doses
		 WHERE units > 0 AND LOWER(COALESCE(type,'')) != 'basal'
		   AND datetime(timestamp) >= datetime(?)
		   AND datetime(timestamp) <= datetime(?)
		 ORDER BY datetime(timestamp) ASC, id ASC`,
		startUTC.Add(-time.Hour).Format("2006-01-02 15:04:05"),
		endUTC.Add(5*time.Hour).Format("2006-01-02 15:04:05"),
	)
	if err != nil {
		return nil
	}
	defer rows.Close()

	var raw []counterfactualBolusEntry
	for rows.Next() {
		var id int64
		var tsStr, typ string
		var units float64
		var durMin int
		var decID sql.NullInt64
		if scanErr := rows.Scan(&id, &tsStr, &units, &typ, &durMin, &decID); scanErr != nil {
			continue
		}
		ts, pErr := parseFlexibleTimestamp(tsStr)
		if pErr != nil {
			continue
		}
		var decPtr *int64
		if decID.Valid {
			v := decID.Int64
			decPtr = &v
		}
		raw = append(raw, counterfactualBolusEntry{
			id:          id,
			ts:          ts.UTC(),
			units:       units,
			typ:         typ,
			durationMin: durMin,
			decisionID:  decPtr,
		})
	}

	// Suppress Glooko deliveredBolus duplicates when a matching manual/rapid bolus is within ±2m.
	deduped := make([]counterfactualBolusEntry, 0, len(raw))
	for _, item := range raw {
		if strings.EqualFold(item.typ, "deliveredBolus") {
			isDup := false
			for _, other := range raw {
				if strings.EqualFold(other.typ, "deliveredBolus") {
					continue
				}
				if math.Abs(other.units-item.units) <= 0.05 && math.Abs(other.ts.Sub(item.ts).Minutes()) <= 2.0 {
					isDup = true
					break
				}
			}
			if isDup {
				continue
			}
		}
		deduped = append(deduped, item)
	}
	return deduped
}

func computeCounterfactualAnchorTime(decisionTime, mealTime time.Time, matchedBoluses []LogbookBolusEvent) time.Time {
	anchor := decisionTime
	if mealTime.Before(anchor) {
		anchor = mealTime
	}
	preWinStart := decisionTime.Add(-10 * time.Minute)
	for _, b := range matchedBoluses {
		bTS, err := parseFlexibleTimestamp(b.Timestamp)
		if err != nil {
			continue
		}
		bUTC := bTS.UTC()
		if !bUTC.Before(preWinStart) && bUTC.Before(anchor) {
			anchor = bUTC
		}
	}
	return anchor
}

func isDuplicateOfMatchedBolus(b counterfactualBolusEntry, matched []LogbookBolusEvent) bool {
	for _, m := range matched {
		mTS, err := parseFlexibleTimestamp(m.Timestamp)
		if err != nil {
			continue
		}
		if math.Abs(m.Units-b.units) <= 0.05 && m.DurationMin == b.durationMin && math.Abs(mTS.UTC().Sub(b.ts).Minutes()) <= 5.0 {
			return true
		}
	}
	return false
}

func plannedLastBolusTimeAndGrace(rec RecommendationLogEntry, decisionTime, mealTime time.Time) (time.Time, time.Duration) {
	latest := decisionTime
	if mealTime.After(latest) {
		latest = mealTime
	}
	hasDelayedPlan := false
	if rec.RecommendedExtended > 0 {
		hasDelayedPlan = true
		extStart := rec.RecommendedExtendedStartMin
		if extStart < 0 {
			extStart = 0
		}
		t := decisionTime.Add(time.Duration(extStart) * time.Minute)
		if t.After(latest) {
			latest = t
		}
	}
	if rec.RecommendedFollowUp > 0 {
		hasDelayedPlan = true
		fuMin := rec.RecommendedFollowUpMin
		if fuMin < 0 {
			fuMin = 0
		}
		t := mealTime.Add(time.Duration(fuMin) * time.Minute)
		if t.After(latest) {
			latest = t
		}
	}
	if rec.RecommendedDelayed > 0 && rec.RecommendedExtended == 0 && rec.RecommendedFollowUp == 0 {
		hasDelayedPlan = true
		delMin := rec.RecommendedDelayMin
		if delMin < 0 {
			delMin = 0
		}
		t := decisionTime.Add(time.Duration(delMin) * time.Minute)
		if t.After(latest) {
			latest = t
		}
	}
	grace := 30 * time.Minute
	if hasDelayedPlan {
		grace = 45 * time.Minute
	}
	return latest, grace
}

func filterDecisionOwnBoluses(rec RecommendationLogEntry, decisionTime, mealTime time.Time) []LogbookBolusEvent {
	if len(rec.MatchedBoluses) == 0 {
		return nil
	}
	plannedLast, grace := plannedLastBolusTimeAndGrace(rec, decisionTime, mealTime)
	cutoff := plannedLast.Add(grace)
	own := make([]LogbookBolusEvent, 0, len(rec.MatchedBoluses))
	for _, b := range rec.MatchedBoluses {
		if b.DecisionID != nil && *b.DecisionID == int64(rec.ID) {
			own = append(own, b)
			continue
		}
		bTS, err := parseFlexibleTimestamp(b.Timestamp)
		if err != nil {
			continue
		}
		if !bTS.UTC().After(cutoff) {
			own = append(own, b)
		}
	}
	return own
}

func withScopedBoluses(rec RecommendationLogEntry, ownBoluses []LogbookBolusEvent) RecommendationLogEntry {
	scoped := rec
	scoped.MatchedBoluses = ownBoluses
	if len(ownBoluses) > 0 {
		sum := 0.0
		for _, b := range ownBoluses {
			sum += b.Units
		}
		rounded := math.Round(sum*100.0) / 100.0
		scoped.AutoActualDose = &rounded
	} else {
		scoped.AutoActualDose = nil
	}
	return scoped
}

func hasCounterfactualWindowOverlap(
	idx int,
	resolved []counterfactualResolvedRec,
	loggedMeals []counterfactualMealEntry,
	allBoluses []counterfactualBolusEntry,
	anchorTime time.Time,
	postEnd time.Time,
) bool {
	cur := resolved[idx]

	// 1. Subsequent meal (>= 15g carbs) in logged meals within (mealTime, mealTime + 4h].
	for j, m := range loggedMeals {
		if j == cur.bestMealIdx {
			continue
		}
		if m.carbsG >= counterfactualOverlapMealCarbsG && m.ts.After(cur.mealTime) && !m.ts.After(postEnd) {
			return true
		}
	}

	// 2. Subsequent recommendation (>= 15g carbs) in recommendation_log within (mealTime, mealTime + 4h].
	for otherIdx, other := range resolved {
		if otherIdx == idx {
			continue
		}
		if cur.bestMealIdx >= 0 && other.bestMealIdx == cur.bestMealIdx {
			continue
		}
		if other.carbs >= counterfactualOverlapMealCarbsG && other.mealTime.After(cur.mealTime) && !other.mealTime.After(postEnd) {
			return true
		}
	}

	// 3. Unrelated boluses inside the evaluation window.
	matchedIDs := make(map[int64]bool, len(cur.rec.MatchedBoluses))
	for _, b := range cur.rec.MatchedBoluses {
		matchedIDs[b.ID] = true
	}
	plannedLast, grace := plannedLastBolusTimeAndGrace(cur.rec, cur.decisionTime, cur.mealTime)
	windowLow := anchorTime.Add(-1 * time.Minute)

	for _, b := range allBoluses {
		if !b.ts.After(windowLow) || b.ts.After(postEnd) {
			continue
		}
		if b.decisionID != nil {
			if *b.decisionID != int64(cur.rec.ID) && b.ts.After(anchorTime) {
				return true
			}
			continue
		}
		if matchedIDs[b.id] {
			if b.ts.After(plannedLast.Add(grace)) {
				return true
			}
			continue
		}
		if isDuplicateOfMatchedBolus(b, cur.rec.MatchedBoluses) {
			continue
		}
		if b.ts.After(anchorTime) {
			return true
		}
	}

	return false
}

func resolveCounterfactualAdherence(rec RecommendationLogEntry) (string, float64) {
	recTotal := recommendedTotalUnits(rec)
	actualTotal := 0.0
	hasActual := false
	if rec.ActualDose != nil && *rec.ActualDose >= 0 {
		actualTotal = *rec.ActualDose
		hasActual = true
	} else if rec.AutoActualDose != nil {
		actualTotal = *rec.AutoActualDose
		hasActual = true
	} else if recTotal == 0 {
		actualTotal = 0
		hasActual = true
	}

	if rec.UserAction != nil {
		manual := strings.ToLower(strings.TrimSpace(*rec.UserAction))
		switch manual {
		case "followed":
			if !hasActual {
				actualTotal = recTotal
			}
			return "followed", round1Clean(actualTotal)
		case "deviated":
			return "deviated", round1Clean(actualTotal)
		case "pending", "ignored", "skipped", "rejected":
			return manual, round1Clean(actualTotal)
		}
	}

	if rec.AutoUserAction == "pending" {
		return "pending", round1Clean(actualTotal)
	}
	if !hasActual {
		return "unlogged", 0
	}

	doseMatches := math.Abs(actualTotal-recTotal) <= math.Max(counterfactualDoseTolMinU, counterfactualDoseTolPct*recTotal)
	hasStructuredType := rec.RecommendedExtended > 0 || rec.RecommendedFollowUp > 0 || rec.DeliveryMode != "" || rec.RecommendedDelayed == 0
	recHasExt := rec.RecommendedExtended > 0
	actHasExt := false
	for _, b := range rec.MatchedBoluses {
		if strings.EqualFold(b.Type, "extended") || b.DurationMin > 0 {
			actHasExt = true
			break
		}
	}
	typeMatches := len(rec.MatchedBoluses) == 0 || !hasStructuredType || (recHasExt == actHasExt)
	if doseMatches && typeMatches {
		return "followed", round1Clean(actualTotal)
	}
	return "deviated", round1Clean(actualTotal)
}

func buildDeliveredDoseSchedule(
	rec RecommendationLogEntry,
	decisionTime, mealTime, anchorTime time.Time,
	mealOffsetMin int,
	actualBolusU float64,
) mpc.DoseSchedule {
	sched := mpc.DoseSchedule{
		MealStartMin: mealOffsetMin,
	}

	if len(rec.MatchedBoluses) > 0 {
		for _, b := range rec.MatchedBoluses {
			if b.Units <= 0 {
				continue
			}
			bTS, err := parseFlexibleTimestamp(b.Timestamp)
			if err != nil {
				continue
			}
			simMin := int(math.Round(bTS.UTC().Sub(anchorTime).Minutes()))
			if simMin < 0 {
				simMin = 0
			}
			relMin := simMin - mealOffsetMin
			if strings.EqualFold(b.Type, "extended") || b.DurationMin > 0 {
				dur := b.DurationMin
				if dur <= 0 {
					dur = rec.RecommendedExtendedDurationMin
				}
				if dur > 0 {
					sched.ExtendedWaves = append(sched.ExtendedWaves, mpc.ExtendedWave{
						StartMin:    relMin,
						DurationMin: dur,
						TotalUnits:  b.Units,
					})
					continue
				}
			}
			sched.Boluses = append(sched.Boluses, mpc.DiscreteBolus{
				AtMin: relMin,
				Units: b.Units,
			})
		}
		return sched
	}

	if actualBolusU <= 0 {
		return sched
	}

	decisionSimMin := int(math.Round(decisionTime.Sub(anchorTime).Minutes()))
	if decisionSimMin < 0 {
		decisionSimMin = 0
	}
	decisionRelMin := decisionSimMin - mealOffsetMin

	recTotal := recommendedTotalUnits(rec)
	if recTotal <= 0 {
		sched.Boluses = append(sched.Boluses, mpc.DiscreteBolus{
			AtMin: decisionRelMin,
			Units: actualBolusU,
		})
		return sched
	}

	scale := actualBolusU / recTotal
	if rec.RecommendedImmediate > 0 {
		immRelMin := decisionRelMin
		if rec.RecommendedPrebolus < 0 {
			immRelMin = -rec.RecommendedPrebolus
		}
		sched.Boluses = append(sched.Boluses, mpc.DiscreteBolus{
			AtMin: immRelMin,
			Units: rec.RecommendedImmediate * scale,
		})
	}
	if rec.RecommendedExtended > 0 {
		extStart := rec.RecommendedExtendedStartMin
		if extStart < 0 {
			extStart = 0
		}
		extRelMin := decisionRelMin + extStart
		if rec.RecommendedExtendedDurationMin > 0 {
			sched.ExtendedWaves = append(sched.ExtendedWaves, mpc.ExtendedWave{
				StartMin:    extRelMin,
				DurationMin: rec.RecommendedExtendedDurationMin,
				TotalUnits:  rec.RecommendedExtended * scale,
			})
		} else {
			sched.Boluses = append(sched.Boluses, mpc.DiscreteBolus{
				AtMin: extRelMin,
				Units: rec.RecommendedExtended * scale,
			})
		}
	}
	if rec.RecommendedFollowUp > 0 {
		fuMin := rec.RecommendedFollowUpMin
		if fuMin < 0 {
			fuMin = 0
		}
		sched.Boluses = append(sched.Boluses, mpc.DiscreteBolus{
			AtMin: fuMin,
			Units: rec.RecommendedFollowUp * scale,
		})
	}
	if rec.RecommendedDelayed > 0 && rec.RecommendedExtended == 0 && rec.RecommendedFollowUp == 0 {
		delMin := rec.RecommendedDelayMin
		if delMin < 0 {
			delMin = 0
		}
		sched.Boluses = append(sched.Boluses, mpc.DiscreteBolus{
			AtMin: decisionRelMin + delMin,
			Units: rec.RecommendedDelayed * scale,
		})
	}
	return sched
}

// ComputeCounterfactualScorecard evaluates past optimized meals from recommendation_log
// against a strictly causal model-estimated clinical upfront bolus counterfactual.
func ComputeCounterfactualScorecard(conn *sql.DB, days int, now time.Time, loc *time.Location) (*CounterfactualScorecardResponse, error) {
	return ComputeCounterfactualScorecardWithOptions(conn, days, false, now, loc)
}

// ComputeCounterfactualScorecardWithOptions evaluates past optimized meals with
// overlap exclusion, sparse-observation exclusion, adherence filtering, and matched sampling parity.
func ComputeCounterfactualScorecardWithOptions(conn *sql.DB, days int, includeDeviated bool, now time.Time, loc *time.Location) (*CounterfactualScorecardResponse, error) {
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
		Days:            days,
		WindowStart:     startUTC.Format(time.RFC3339),
		WindowEnd:       endUTC.Format(time.RFC3339),
		BaselineLabel:   counterfactualBaselineLabel,
		IncludeDeviated: includeDeviated,
		ICR:             settings.ICR,
		CF:              settings.CF,
		TargetBG:        settings.TargetBG,
		Meals:           []CounterfactualMealRow{},
	}
	if conn == nil {
		return resp, nil
	}

	weight := 81.87
	if w, _, err := queryPatientProfileWeight(conn); err == nil && w > 30.0 && w < 250.0 {
		weight = w
	}

	queryStartStr := startUTC.Add(-time.Hour).Format("2006-01-02 15:04:05")
	queryEndStr := endUTC.Add(5 * time.Hour).Format("2006-01-02 15:04:05")

	// Query all non-ignored recommendation_log rows (including 0g correction recommendations)
	// so Decision Logbook enrichment lets correction decisions claim their own boluses.
	logRows, err := conn.Query(
		`SELECT id, created_at, starting_bg, meal_carbs_g, meal_fat_g, meal_protein_g,
		        recommended_immediate, recommended_delayed, recommended_delay_min, recommended_prebolus_min,
		        COALESCE(recommended_extended, 0), COALESCE(recommended_extended_duration_min, 0), COALESCE(recommended_extended_start_min, 0),
		        COALESCE(recommended_followup, 0), COALESCE(recommended_followup_min, 0), COALESCE(delivery_mode, ''),
		        actual_dose, user_notes, user_action
		 FROM recommendation_log
		 WHERE LOWER(COALESCE(user_action, '')) NOT IN ('ignored', 'skipped', 'rejected')
		   AND datetime(created_at) >= datetime(?)
		   AND datetime(created_at) <= datetime(?)
		 ORDER BY datetime(created_at) ASC, id ASC`,
		queryStartStr, queryEndStr,
	)
	if err != nil {
		return nil, err
	}
	defer logRows.Close()

	type parsedLog struct {
		entry     RecommendationLogEntry
		createdAt time.Time
	}
	var rawLogs []parsedLog
	for logRows.Next() {
		var e RecommendationLogEntry
		var tsStr string
		var actualDose sql.NullFloat64
		var userNotes, userAction sql.NullString
		if scanErr := logRows.Scan(
			&e.ID, &tsStr, &e.StartingBG, &e.MealCarbsG, &e.MealFatG, &e.MealProteinG,
			&e.RecommendedImmediate, &e.RecommendedDelayed, &e.RecommendedDelayMin, &e.RecommendedPrebolus,
			&e.RecommendedExtended, &e.RecommendedExtendedDurationMin, &e.RecommendedExtendedStartMin,
			&e.RecommendedFollowUp, &e.RecommendedFollowUpMin, &e.DeliveryMode,
			&actualDose, &userNotes, &userAction,
		); scanErr != nil {
			continue
		}
		ts, pErr := parseFlexibleTimestamp(tsStr)
		if pErr != nil {
			continue
		}
		utcTS := ts.UTC()
		e.CreatedAt = utcTS.Format(time.RFC3339)
		if actualDose.Valid {
			v := actualDose.Float64
			e.ActualDose = &v
		}
		if userNotes.Valid {
			s := userNotes.String
			e.UserNotes = &s
		}
		if userAction.Valid {
			s := userAction.String
			e.UserAction = &s
		}
		rawLogs = append(rawLogs, parsedLog{entry: e, createdAt: utcTS})
	}
	if err := logRows.Err(); err != nil {
		return nil, err
	}

	// Deduplicate rapid re-saves of the same meal within 20 minutes and <=5g carbs (keep latest),
	// never merging 0g correction entries with meal entries.
	allRecs := make([]RecommendationLogEntry, 0, len(rawLogs))
	allRecTimes := make([]time.Time, 0, len(rawLogs))
	for _, item := range rawLogs {
		if n := len(allRecs); n > 0 && item.entry.MealCarbsG > 0 && allRecs[n-1].MealCarbsG > 0 {
			prev := allRecs[n-1]
			if item.createdAt.Sub(allRecTimes[n-1]) <= 20*time.Minute && math.Abs(item.entry.MealCarbsG-prev.MealCarbsG) <= 5.0 {
				allRecs[n-1] = item.entry
				allRecTimes[n-1] = item.createdAt
				continue
			}
		}
		allRecs = append(allRecs, item.entry)
		allRecTimes = append(allRecTimes, item.createdAt)
	}

	enrichRecommendationLogEntriesWithConn(conn, endUTC, allRecs)

	dedupLogs := make([]RecommendationLogEntry, 0, len(allRecs))
	createdTimes := make([]time.Time, 0, len(allRecs))
	for i, rec := range allRecs {
		ts := allRecTimes[i]
		if rec.MealCarbsG <= 0 || ts.Before(startUTC) || ts.After(endUTC) {
			continue
		}
		dedupLogs = append(dedupLogs, rec)
		createdTimes = append(createdTimes, ts)
	}

	loggedMeals := queryCounterfactualLoggedMeals(conn, startUTC, endUTC)
	allBoluses := queryCounterfactualBoluses(conn, startUTC, endUTC)
	exclusions, _ := fetchExclusionsFromConn(conn, startUTC.Add(-time.Hour), endUTC.Add(5*time.Hour))

	// First pass: resolve logged meal matches so overlap checks and unoptimized counting share one mapping.
	matchedMealIdx := make(map[int]bool, len(dedupLogs))
	resolved := make([]counterfactualResolvedRec, 0, len(dedupLogs))
	for i, rec := range dedupLogs {
		decisionTime := createdTimes[i]
		mealTime := decisionTime
		if rec.RecommendedPrebolus > 0 {
			mealTime = decisionTime.Add(time.Duration(rec.RecommendedPrebolus) * time.Minute)
		}
		mealName := ""
		if rec.UserNotes != nil {
			mealName = strings.TrimSpace(*rec.UserNotes)
		}
		if mealName == "" {
			mealName = "Optimized Meal"
		}
		carbs := rec.MealCarbsG
		fat := rec.MealFatG
		protein := rec.MealProteinG
		sugar := 0.0
		fiber := 0.0
		gi := 0.0

		bestIdx := -1
		bestScore := math.MaxFloat64
		carbTol := math.Max(10.0, 0.25*rec.MealCarbsG)
		winStart := decisionTime.Add(-45 * time.Minute)
		winEnd := decisionTime.Add(90 * time.Minute)
		for mIdx, m := range loggedMeals {
			if m.ts.Before(winStart) || m.ts.After(winEnd) {
				continue
			}
			carbDiff := math.Abs(m.carbsG - rec.MealCarbsG)
			if carbDiff > carbTol {
				continue
			}
			timeDiffMin := math.Abs(m.ts.Sub(mealTime).Minutes())
			score := carbDiff*10.0 + timeDiffMin
			if score < bestScore {
				bestScore = score
				bestIdx = mIdx
			}
		}
		if bestIdx >= 0 {
			matchedMealIdx[bestIdx] = true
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

		resolved = append(resolved, counterfactualResolvedRec{
			rec:          rec,
			decisionTime: decisionTime,
			mealTime:     mealTime,
			mealName:     mealName,
			carbs:        carbs,
			fat:          fat,
			protein:      protein,
			sugar:        sugar,
			fiber:        fiber,
			gi:           gi,
			bestMealIdx:  bestIdx,
		})
	}

	var sumPeakDelta, sumTIRDelta float64

	for idx, item := range resolved {
		rec := item.rec
		decisionTime := item.decisionTime
		mealTime := item.mealTime
		postEnd := mealTime.Add(time.Duration(counterfactualHorizonMin) * time.Minute)

		if item.carbs < counterfactualMinMealCarbsG {
			resp.SkippedSmallSnack++
			continue
		}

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
		var cgmObs, fsObs []counterfactualObs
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
			obsUTC := obsTS.UTC()
			normSrc := normalizeBacktestBGSource(src, "cgm")
			if normSrc == "cgm" {
				if IsTimestampExcludedByReasons(obsUTC, exclusions, "bad_sensor") {
					continue
				}
				cgmObs = append(cgmObs, counterfactualObs{ts: obsUTC, val: val, source: normSrc})
			} else {
				fsObs = append(fsObs, counterfactualObs{ts: obsUTC, val: val, source: normSrc})
			}
		}
		obsRows.Close()

		hasCGM := len(cgmObs) > 0
		if hasCGM && len(cgmObs) < counterfactualMinPostMealObs {
			resp.SkippedInsufficientBG++
			continue
		}
		if !hasCGM && len(fsObs) < counterfactualMinPostMealObs {
			resp.SkippedInsufficientBG++
			continue
		}

		ownBoluses := filterDecisionOwnBoluses(rec, decisionTime, mealTime)
		scopedRec := withScopedBoluses(rec, ownBoluses)
		anchorTime := computeCounterfactualAnchorTime(decisionTime, mealTime, ownBoluses)

		// Overlap exclusion applies when observed CGM is compared directly against the Clinical ODE.
		// In fingerstick-only in_silico_ode mode, both BetaDaemon and Clinical roll out this isolated
		// meal from the identical pre-meal EnKF state, so subsequent meals/corrections do not contaminate either curve.
		if hasCGM && hasCounterfactualWindowOverlap(idx, resolved, loggedMeals, allBoluses, anchorTime, postEnd) {
			resp.SkippedOverlapping++
			continue
		}

		adherenceStatus, actualBolusU := resolveCounterfactualAdherence(scopedRec)
		if adherenceStatus == "pending" || adherenceStatus == "unlogged" ||
			adherenceStatus == "ignored" || adherenceStatus == "skipped" || adherenceStatus == "rejected" {
			resp.SkippedDeviated++
			continue
		}
		if adherenceStatus != "followed" && !includeDeviated {
			resp.SkippedDeviated++
			continue
		}

		// Anchor causal state strictly prior to decision, meal, and any pre-meal bolus so the
		// meal's own executed insulin and carbs never leak into starting_iob.
		stateAnchor := anchorTime.Add(-5 * time.Second)
		cState, sErr := buildCausalEnKFStateAt(conn, weight, 8, stateAnchor)
		if sErr != nil || cState.MinutesSinceLastBG > 360.0 {
			resp.SkippedNoState++
			continue
		}

		bg0 := cState.EstMean
		if bg0 <= 0 {
			bg0 = rec.StartingBG
		}
		rawRef, ok := computeICRReferenceBolus(item.carbs, bg0, settings.TargetBG, settings.ICR, settings.CF, cState.IOB)
		if !ok {
			resp.SkippedNoState++
			continue
		}
		clinicalBolusU := round1Clean(rawRef)
		if clinicalBolusU < 0 {
			clinicalBolusU = 0
		}

		mealOffsetMin := int(math.Round(mealTime.Sub(anchorTime).Minutes()))
		if mealOffsetMin < 0 {
			mealOffsetMin = 0
		}
		totalHorizonMin := mealOffsetMin + counterfactualHorizonMin

		clinicalSched := mpc.DoseSchedule{
			MealStartMin: mealOffsetMin,
		}
		if clinicalBolusU > 0 {
			clinicalSched.Boluses = []mpc.DiscreteBolus{{AtMin: 0, Units: clinicalBolusU}}
		}

		var clinicalFullTraj []float64
		if hasCGM {
			clinicalFullTraj, _ = mpc.PredictScheduleTrajectory(
				cState.PosteriorModel.Clone(), clinicalSched, totalHorizonMin,
				item.carbs, item.sugar, item.fat, item.protein, item.fiber, item.gi,
			)
		} else {
			clinicalFullTraj, _ = mpc.PredictScheduleTrajectoryPlasma(
				cState.PosteriorModel.Clone(), clinicalSched, totalHorizonMin,
				item.carbs, item.sugar, item.fat, item.protein, item.fiber, item.gi,
			)
		}
		if len(clinicalFullTraj) == 0 {
			resp.SkippedNoState++
			continue
		}

		var (
			actualPeak, actualMin, actualTIR float64
			cfPeak, cfMin, cfTIR             float64
			obsCount, sampleCount            int
			sparseObs                        bool
			comparisonMethod                 string
			rowMode                          string
		)

		if hasCGM {
			comparisonMethod = "cgm_matched"
			rowMode = "cgm"
			actualVals := make([]float64, 0, len(cgmObs))
			clinicalVals := make([]float64, 0, len(cgmObs))
			for _, obs := range cgmObs {
				postMealMin := obs.ts.Sub(mealTime).Minutes()
				simMin := float64(mealOffsetMin) + postMealMin
				actualVals = append(actualVals, obs.val)
				clinicalVals = append(clinicalVals, interpolateTrajectoryAtMinute(clinicalFullTraj, simMin))
			}
			actualPeak, actualMin, actualTIR = computeTrajectoryMetrics(actualVals)
			cfPeak, cfMin, cfTIR = computeTrajectoryMetrics(clinicalVals)
			obsCount = len(cgmObs)
			sampleCount = len(cgmObs)
			sparseObs = obsCount < counterfactualSparseObsCount
		} else {
			comparisonMethod = "in_silico_ode"
			rowMode = "fingerstick"
			deliveredSched := buildDeliveredDoseSchedule(scopedRec, decisionTime, mealTime, anchorTime, mealOffsetMin, actualBolusU)
			deliveredFullTraj, _ := mpc.PredictScheduleTrajectoryPlasma(
				cState.PosteriorModel.Clone(), deliveredSched, totalHorizonMin,
				item.carbs, item.sugar, item.fat, item.protein, item.fiber, item.gi,
			)
			if len(deliveredFullTraj) == 0 {
				resp.SkippedNoState++
				continue
			}

			gridSteps := counterfactualHorizonMin/5 + 1
			deliveredGrid := make([]float64, gridSteps)
			clinicalGrid := make([]float64, gridSteps)
			for k := 0; k < gridSteps; k++ {
				simMin := float64(mealOffsetMin) + float64(k*5)
				deliveredGrid[k] = interpolateTrajectoryAtMinute(deliveredFullTraj, simMin)
				clinicalGrid[k] = interpolateTrajectoryAtMinute(clinicalFullTraj, simMin)
			}
			actualPeak, actualMin, actualTIR = computeTrajectoryMetrics(deliveredGrid)
			cfPeak, cfMin, cfTIR = computeTrajectoryMetrics(clinicalGrid)
			obsCount = len(fsObs)
			sampleCount = gridSteps
			sparseObs = false
		}

		recTotalU := round1Clean(recommendedTotalUnits(rec))
		delayedU := rec.RecommendedDelayed
		if delayedU == 0 && (rec.RecommendedExtended > 0 || rec.RecommendedFollowUp > 0) {
			delayedU = rec.RecommendedExtended + rec.RecommendedFollowUp
		}

		peakDelta := round1Clean(actualPeak - cfPeak)
		minDelta := round1Clean(actualMin - cfMin)
		tirDelta := round1Clean(actualTIR - cfTIR)
		hypoAvoided := cfMin < 70.0 && actualMin >= 70.0
		hypoIncurred := actualMin < 70.0 && cfMin >= 70.0
		outcome, reason := classifyCounterfactualOutcome(actualPeak, actualMin, actualTIR, cfPeak, cfMin, cfTIR)

		row := CounterfactualMealRow{
			ID:                  rec.ID,
			MealTime:            mealTime.In(loc).Format(time.RFC3339),
			DecisionTime:        decisionTime.In(loc).Format(time.RFC3339),
			MealName:            item.mealName,
			CarbsG:              round1Clean(item.carbs),
			FatG:                round1Clean(item.fat),
			ProteinG:            round1Clean(item.protein),
			StartingBG:          round1Clean(bg0),
			StartingIOB:         round1Clean(cState.IOB),
			Mode:                rowMode,
			ActualBolusU:        actualBolusU,
			RecommendedBolusU:   recTotalU,
			RecommendedPrebolus: rec.RecommendedPrebolus,
			RecommendedDelayedU: round1Clean(delayedU),
			ClinicalBolusU:      clinicalBolusU,
			ObsCount:            obsCount,
			SampleCount:         sampleCount,
			SparseObs:           sparseObs,
			ComparisonMethod:    comparisonMethod,
			AdherenceStatus:     adherenceStatus,
			ActualPeakBG:        actualPeak,
			ClinicalPeakBG:      cfPeak,
			PeakDeltaMgDl:       peakDelta,
			ActualMinBG:         actualMin,
			ClinicalMinBG:       cfMin,
			MinDeltaMgDl:        minDelta,
			ActualTIRPct:        actualTIR,
			ClinicalTIRPct:      cfTIR,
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

	// Count unmatched logged meals inside the lookback window as small snacks or unoptimized.
	for i, m := range loggedMeals {
		if matchedMealIdx[i] {
			continue
		}
		if m.ts.Before(startUTC) || m.ts.After(endUTC) {
			continue
		}
		if m.carbsG < counterfactualMinMealCarbsG {
			resp.SkippedSmallSnack++
		} else {
			resp.SkippedUnoptimized++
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
