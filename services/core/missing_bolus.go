package main

import (
	"database/sql"
	"fmt"
	"math"
	"sort"
	"strings"
	"time"

	"betadaemon/core/model/stubbington"
	"betadaemon/core/mpc"
)

const (
	// Hypo-rescue carb exclusion window: any carb entry within [-15m, +30m] of a
	// BG reading < 75 mg/dL (at most 15m before or 30m after the low) is treated as
	// hypoglycemia rescue, not a bolusable meal.
	hypoRescueBGThreshold   = 75.0
	hypoRescueCarbBeforeLow = 15 * time.Minute
	hypoRescueCarbAfterLow  = 30 * time.Minute

	// Per-meal missing-bolus heuristic thresholds.
	missingBolusMinCarbsG        = 30.0
	missingBolusMealClusterGap   = 15 * time.Minute
	missingBolusBolusBefore      = 45 * time.Minute
	missingBolusBolusAfter       = 90 * time.Minute
	missingBolusPostObsStart     = 30 * time.Minute
	missingBolusPostObsEnd       = 180 * time.Minute
	missingBolusNoObsGrace       = 45 * time.Minute
	missingBolusNegResidualMgDl  = -50.0
	missingBolusFlatCarbsMinG    = 40.0
	missingBolusFlatMinObsOffset = 60 * time.Minute
	missingBolusFlatMaxRiseMgDl  = 15.0
	missingBolusDropMaxPeakRise  = 35.0
)

type mealEntry struct {
	ts           time.Time
	carbsG       float64
	sugarsG      float64
	fatG         float64
	proteinG     float64
	fiberG       float64
	gi           float64
	isHypoRescue bool
}

type mealCluster struct {
	start    time.Time
	end      time.Time
	carbsG   float64
	sugarsG  float64
	fatG     float64
	proteinG float64
	fiberG   float64
	gi       float64
}

type bolusEntry struct {
	start time.Time
	end   time.Time
	units float64
}

type bgObs struct {
	ts     time.Time
	value  float64
	source string
}

// MissingBolusCandidate describes a substantial non-rescue meal with no logged
// bolus in [-45m, +90m] and a post-meal glucose signature consistent with an
// unlogged bolus (rather than an intentionally unbolused rising excursion).
type MissingBolusCandidate struct {
	Time            time.Time
	CarbsG          float64
	SignalKind      string // "negative_residual", "flat_or_falling", "no_post_bg"
	SignalDetail    string
	MinResidualMgDl float64
	HasPostBG       bool
}

func isFingerstickSource(src string) bool {
	s := strings.ToLower(strings.TrimSpace(src))
	return s == "fingerstick" || s == "fingerstick_hi"
}

func queryLowBGTimestamps(conn *sql.DB, startUTC, endUTC time.Time) []time.Time {
	if conn == nil {
		return nil
	}
	padStart := startUTC.Add(-2 * time.Hour).UTC().Format("2006-01-02 15:04:05")
	padEnd := endUTC.Add(2 * time.Hour).UTC().Format("2006-01-02 15:04:05")
	rows, err := conn.Query(
		`SELECT timestamp FROM bg_readings
		 WHERE value_mgdl > 0 AND value_mgdl < ?
		   AND COALESCE(NULLIF(source,''), 'cgm') != 'fingerstick_hi'
		   AND datetime(timestamp) >= datetime(?) AND datetime(timestamp) <= datetime(?)
		 ORDER BY datetime(timestamp) ASC`,
		hypoRescueBGThreshold, padStart, padEnd,
	)
	if err != nil {
		return nil
	}
	defer rows.Close()

	var lowBGs []time.Time
	for rows.Next() {
		var tsStr string
		if scanErr := rows.Scan(&tsStr); scanErr != nil {
			continue
		}
		ts, parseErr := parseFlexibleTimestamp(tsStr)
		if parseErr != nil {
			continue
		}
		tsUTC := ts.UTC()
		if tsUTC.Before(startUTC) || tsUTC.After(endUTC) {
			continue
		}
		lowBGs = append(lowBGs, tsUTC)
	}
	return lowBGs
}

func isWithinHypoRescueWindow(carbTimeUTC time.Time, lowBGs []time.Time) bool {
	for _, bgTS := range lowBGs {
		winStart := bgTS.Add(-hypoRescueCarbBeforeLow)
		winEnd := bgTS.Add(hypoRescueCarbAfterLow)
		if !carbTimeUTC.Before(winStart) && !carbTimeUTC.After(winEnd) {
			return true
		}
	}
	return false
}

func loadWindowMealsWithRescueFlag(conn *sql.DB, winStartUTC, winEndUTC time.Time, endInclusive bool) ([]mealEntry, float64) {
	if conn == nil {
		return nil, 0
	}
	// Query low BG timestamps before opening the meals cursor so single-connection
	// in-memory SQLite test DBs never open a second isolated :memory: connection.
	lowBGs := queryLowBGTimestamps(conn, winStartUTC.Add(-hypoRescueCarbAfterLow), winEndUTC.Add(hypoRescueCarbBeforeLow))

	padStart := winStartUTC.Add(-2 * time.Hour).UTC().Format("2006-01-02 15:04:05")
	padEnd := winEndUTC.Add(2 * time.Hour).UTC().Format("2006-01-02 15:04:05")
	rows, err := conn.Query(
		`SELECT timestamp, carbs_g, COALESCE(sugar_g, 0), COALESCE(fat_g, 0), COALESCE(protein_g, 0), COALESCE(fiber_g, 0), COALESCE(glycemic_index, 0)
		 FROM meals
		 WHERE carbs_g > 0 AND datetime(timestamp) >= datetime(?) AND datetime(timestamp) <= datetime(?)
		 ORDER BY datetime(timestamp) ASC`,
		padStart, padEnd,
	)
	if err != nil {
		return nil, 0
	}
	defer rows.Close()

	var entries []mealEntry
	var nonRescueCarbsG float64
	for rows.Next() {
		var tsStr string
		var m mealEntry
		if scanErr := rows.Scan(&tsStr, &m.carbsG, &m.sugarsG, &m.fatG, &m.proteinG, &m.fiberG, &m.gi); scanErr != nil {
			continue
		}
		ts, parseErr := parseFlexibleTimestamp(tsStr)
		if parseErr != nil {
			continue
		}
		m.ts = ts.UTC()
		if m.ts.Before(winStartUTC) {
			continue
		}
		if endInclusive {
			if m.ts.After(winEndUTC) {
				continue
			}
		} else if !m.ts.Before(winEndUTC) {
			continue
		}
		m.isHypoRescue = isWithinHypoRescueWindow(m.ts, lowBGs)
		if !m.isHypoRescue {
			nonRescueCarbsG += m.carbsG
		}
		entries = append(entries, m)
	}
	return entries, nonRescueCarbsG
}

func clusterNonRescueMeals(meals []mealEntry) []mealCluster {
	var filtered []mealEntry
	for _, m := range meals {
		if !m.isHypoRescue && m.carbsG > 0 {
			filtered = append(filtered, m)
		}
	}
	if len(filtered) == 0 {
		return nil
	}
	sort.Slice(filtered, func(i, j int) bool {
		return filtered[i].ts.Before(filtered[j].ts)
	})

	clusters := make([]mealCluster, 0, len(filtered))
	var cur mealCluster
	var giWeightedSum, giCarbsSum float64
	flush := func() {
		if giCarbsSum > 0 {
			cur.gi = giWeightedSum / giCarbsSum
		}
		clusters = append(clusters, cur)
	}

	for i, m := range filtered {
		if i == 0 || m.ts.Sub(cur.end) > missingBolusMealClusterGap {
			if i > 0 {
				flush()
			}
			cur = mealCluster{
				start:    m.ts,
				end:      m.ts,
				carbsG:   m.carbsG,
				sugarsG:  m.sugarsG,
				fatG:     m.fatG,
				proteinG: m.proteinG,
				fiberG:   m.fiberG,
			}
			giWeightedSum = 0
			giCarbsSum = 0
			if m.gi > 0 {
				giWeightedSum = m.carbsG * m.gi
				giCarbsSum = m.carbsG
			}
			continue
		}
		cur.end = m.ts
		cur.carbsG += m.carbsG
		cur.sugarsG += m.sugarsG
		cur.fatG += m.fatG
		cur.proteinG += m.proteinG
		cur.fiberG += m.fiberG
		if m.gi > 0 {
			giWeightedSum += m.carbsG * m.gi
			giCarbsSum += m.carbsG
		}
	}
	flush()
	return clusters
}

func queryNonBasalBoluses(conn *sql.DB, startUTC, endUTC time.Time) []bolusEntry {
	if conn == nil {
		return nil
	}
	padStart := startUTC.Add(-8 * time.Hour).UTC().Format("2006-01-02 15:04:05")
	padEnd := endUTC.Add(2 * time.Hour).UTC().Format("2006-01-02 15:04:05")
	rows, err := conn.Query(
		`SELECT timestamp, units, COALESCE(duration_min, 0)
		 FROM insulin_doses
		 WHERE units > 0 AND LOWER(COALESCE(type, '')) != 'basal'
		   AND datetime(timestamp) >= datetime(?) AND datetime(timestamp) <= datetime(?)
		 ORDER BY datetime(timestamp) ASC`,
		padStart, padEnd,
	)
	if err != nil {
		return nil
	}
	defer rows.Close()

	var boluses []bolusEntry
	for rows.Next() {
		var tsStr string
		var units float64
		var durMin int
		if scanErr := rows.Scan(&tsStr, &units, &durMin); scanErr != nil {
			continue
		}
		ts, parseErr := parseFlexibleTimestamp(tsStr)
		if parseErr != nil {
			continue
		}
		bStart := ts.UTC()
		if durMin < 0 {
			durMin = 0
		}
		bEnd := bStart.Add(time.Duration(durMin) * time.Minute)
		if bEnd.Before(startUTC) || bStart.After(endUTC) {
			continue
		}
		boluses = append(boluses, bolusEntry{
			start: bStart,
			end:   bEnd,
			units: units,
		})
	}
	return boluses
}

func mealHasNearbyBolus(cluster mealCluster, boluses []bolusEntry) bool {
	wStart := cluster.start.Add(-missingBolusBolusBefore)
	wEnd := cluster.end.Add(missingBolusBolusAfter)
	for _, b := range boluses {
		if !b.end.Before(wStart) && !b.start.After(wEnd) {
			return true
		}
	}
	return false
}

func queryBGObsInRange(conn *sql.DB, startUTC, endUTC time.Time) []bgObs {
	if conn == nil {
		return nil
	}
	padStart := startUTC.Add(-2 * time.Hour).UTC().Format("2006-01-02 15:04:05")
	padEnd := endUTC.Add(2 * time.Hour).UTC().Format("2006-01-02 15:04:05")
	rows, err := conn.Query(
		`SELECT timestamp, value_mgdl, COALESCE(NULLIF(source, ''), 'cgm')
		 FROM bg_readings
		 WHERE value_mgdl > 0
		   AND COALESCE(NULLIF(source, ''), 'cgm') != 'fingerstick_hi'
		   AND datetime(timestamp) >= datetime(?) AND datetime(timestamp) <= datetime(?)
		 ORDER BY datetime(timestamp) ASC`,
		padStart, padEnd,
	)
	if err != nil {
		return nil
	}
	defer rows.Close()

	var obs []bgObs
	for rows.Next() {
		var tsStr, source string
		var val float64
		if scanErr := rows.Scan(&tsStr, &val, &source); scanErr != nil {
			continue
		}
		ts, parseErr := parseFlexibleTimestamp(tsStr)
		if parseErr != nil {
			continue
		}
		tsUTC := ts.UTC()
		if tsUTC.Before(startUTC) || tsUTC.After(endUTC) {
			continue
		}
		obs = append(obs, bgObs{
			ts:     tsUTC,
			value:  val,
			source: source,
		})
	}
	sort.Slice(obs, func(i, j int) bool {
		return obs[i].ts.Before(obs[j].ts)
	})
	return obs
}

func queryBasalRateAt(conn *sql.DB, tUTC time.Time) float64 {
	const fallbackBasal = 1.0
	if conn == nil {
		return fallbackBasal
	}
	var rate sql.NullFloat64
	if err := conn.QueryRow(
		`SELECT rate_u_hr FROM basal_rates WHERE datetime(timestamp) <= datetime(?) ORDER BY datetime(timestamp) DESC LIMIT 1`,
		tUTC.UTC().Format("2006-01-02 15:04:05"),
	).Scan(&rate); err == nil && rate.Valid {
		if rate.Float64 == 0.0 {
			return 0.0
		}
		if rate.Float64 > 0.1 && rate.Float64 < 10.0 {
			return rate.Float64
		}
	}
	return GetCurrentBasalRateUHr()
}

func findMealStartBG(clusterStart time.Time, allBG []bgObs) (float64, bool) {
	// 1. Latest reading in [start - 30m, start + 5m]
	bestVal := 0.0
	found := false
	w1Start := clusterStart.Add(-30 * time.Minute)
	w1End := clusterStart.Add(5 * time.Minute)
	for _, obs := range allBG {
		if !obs.ts.Before(w1Start) && !obs.ts.After(w1End) {
			bestVal = obs.value
			found = true
		}
	}
	if found {
		return bestVal, true
	}

	// 2. Earliest reading in (start + 5m, start + 15m]
	w2End := clusterStart.Add(15 * time.Minute)
	for _, obs := range allBG {
		if obs.ts.After(w1End) && !obs.ts.After(w2End) {
			return obs.value, true
		}
	}

	// 3. Latest reading in [start - 60m, start - 30m)
	w3Start := clusterStart.Add(-60 * time.Minute)
	for _, obs := range allBG {
		if !obs.ts.Before(w3Start) && obs.ts.Before(w1Start) {
			bestVal = obs.value
			found = true
		}
	}
	return bestVal, found
}

func evaluateUnbolusedMealSignal(conn *sql.DB, cluster mealCluster, allBG []bgObs, boluses []bolusEntry, evalNowUTC time.Time) (MissingBolusCandidate, bool) {
	postStart := cluster.start.Add(missingBolusPostObsStart)
	postEnd := cluster.start.Add(missingBolusPostObsEnd)
	if !evalNowUTC.IsZero() && !cluster.start.After(evalNowUTC) && evalNowUTC.Before(postEnd) {
		postEnd = evalNowUTC
	}

	// Cap post-meal window if a later correction bolus arrives after the meal's
	// [-45m, +90m] bolus window so later insulin does not create a false negative residual.
	lateBolusThreshold := cluster.end.Add(missingBolusBolusAfter)
	for _, b := range boluses {
		if b.start.After(lateBolusThreshold) && !b.start.After(postEnd) {
			capEnd := b.start.Add(15 * time.Minute)
			if capEnd.Before(postEnd) {
				postEnd = capEnd
			}
		}
	}

	var postObs []bgObs
	for _, obs := range allBG {
		if !obs.ts.Before(postStart) && !obs.ts.After(postEnd) {
			postObs = append(postObs, obs)
		}
	}

	if len(postObs) == 0 {
		if !evalNowUTC.IsZero() && !cluster.start.After(evalNowUTC) && evalNowUTC.Sub(cluster.start) < missingBolusNoObsGrace {
			return MissingBolusCandidate{}, false
		}
		return MissingBolusCandidate{
			Time:         cluster.start,
			CarbsG:       cluster.carbsG,
			SignalKind:   "no_post_bg",
			SignalDetail: "no post-meal BG readings",
			HasPostBG:    false,
		}, true
	}

	startBG, hasStart := findMealStartBG(cluster.start, allBG)
	if !hasStart || startBG <= 0 {
		return MissingBolusCandidate{}, false
	}

	horizonMin := int(math.Ceil(postEnd.Sub(cluster.start).Minutes()/5.0)) * 5
	if horizonMin < 60 {
		horizonMin = 60
	}
	if horizonMin > 180 {
		horizonMin = 180
	}

	stubModel := stubbington.NewStubbingtonModel(GetPatientWeightKg(), 110.0, queryBasalRateAt(conn, cluster.start), 240.0)
	stubModel.ApplyTuning(FetchChampionParameters())
	stubModel.EnableAutoBasal = false
	stubModel.InjectBG(startBG)

	predCGM, predStates := mpc.PredictScheduleTrajectory(
		stubModel,
		mpc.DoseSchedule{MealStartMin: 0},
		horizonMin,
		cluster.carbsG,
		cluster.sugarsG,
		cluster.fatG,
		cluster.proteinG,
		cluster.fiberG,
		cluster.gi,
	)

	vg := stubModel.Params.VG
	if vg <= 0 {
		vg = 1.0
	}
	interpPred := func(dtMin float64, plasma bool) float64 {
		if len(predCGM) == 0 {
			return startBG
		}
		if dtMin < 0 {
			dtMin = 0
		}
		idxF := dtMin / 5.0
		idx0 := int(math.Floor(idxF))
		idx1 := int(math.Ceil(idxF))
		maxIdx := len(predCGM) - 1
		if plasma && len(predStates)-1 < maxIdx {
			maxIdx = len(predStates) - 1
		}
		if maxIdx < 0 {
			return startBG
		}
		if idx0 > maxIdx {
			idx0 = maxIdx
		}
		if idx1 > maxIdx {
			idx1 = maxIdx
		}
		sample := func(idx int) float64 {
			if plasma && idx < len(predStates) && len(predStates[idx]) > stubbington.StateGp {
				return predStates[idx][stubbington.StateGp] / vg
			}
			return predCGM[idx]
		}
		v0 := sample(idx0)
		v1 := sample(idx1)
		return v0 + (v1-v0)*(idxF-float64(idx0))
	}

	minRes := math.Inf(1)
	negCount := 0
	maxPostBG := -1.0
	for _, obs := range postObs {
		dtMin := obs.ts.Sub(cluster.start).Minutes()
		pred := interpPred(dtMin, isFingerstickSource(obs.source))
		res := obs.value - pred
		if res < minRes {
			minRes = res
		}
		if res <= missingBolusNegResidualMgDl {
			negCount++
		}
		if obs.value > maxPostBG {
			maxPostBG = obs.value
		}
	}

	requiredHits := 1
	if len(postObs) >= 3 {
		requiredHits = 2
	}
	if negCount >= requiredHits {
		return MissingBolusCandidate{
			Time:            cluster.start,
			CarbsG:          cluster.carbsG,
			SignalKind:      "negative_residual",
			SignalDetail:    fmt.Sprintf("actual BG %.0f mg/dL below unbolused prediction", math.Abs(minRes)),
			MinResidualMgDl: minRes,
			HasPostBG:       true,
		}, true
	}

	if cluster.carbsG >= missingBolusFlatCarbsMinG {
		lastObs := postObs[len(postObs)-1]
		if lastObs.ts.Sub(cluster.start) >= missingBolusFlatMinObsOffset {
			maxRise := maxPostBG - startBG
			endDelta := lastObs.value - startBG
			if maxRise <= missingBolusFlatMaxRiseMgDl || (endDelta <= 0.0 && maxRise <= missingBolusDropMaxPeakRise) {
				return MissingBolusCandidate{
					Time:            cluster.start,
					CarbsG:          cluster.carbsG,
					SignalKind:      "flat_or_falling",
					SignalDetail:    fmt.Sprintf("flat/falling BG (%+.0f mg/dL peak) after %.0fg carbs", maxRise, cluster.carbsG),
					MinResidualMgDl: minRes,
					HasPostBG:       true,
				}, true
			}
		}
	}

	return MissingBolusCandidate{}, false
}

func detectMissingBolusMeals(conn *sql.DB, winStartUTC, winEndUTC, evalNowUTC time.Time, endInclusive bool) ([]MissingBolusCandidate, float64) {
	if conn == nil {
		return nil, 0
	}
	meals, nonRescueCarbsG := loadWindowMealsWithRescueFlag(conn, winStartUTC, winEndUTC, endInclusive)
	clusters := clusterNonRescueMeals(meals)

	var substantial []mealCluster
	for _, c := range clusters {
		if c.carbsG >= missingBolusMinCarbsG {
			substantial = append(substantial, c)
		}
	}
	if len(substantial) == 0 {
		return nil, nonRescueCarbsG
	}

	boluses := queryNonBasalBoluses(conn, winStartUTC.Add(-missingBolusBolusBefore), winEndUTC.Add(missingBolusPostObsEnd))
	var unbolused []mealCluster
	for _, c := range substantial {
		if !mealHasNearbyBolus(c, boluses) {
			unbolused = append(unbolused, c)
		}
	}
	if len(unbolused) == 0 {
		return nil, nonRescueCarbsG
	}

	allBG := queryBGObsInRange(conn, winStartUTC.Add(-60*time.Minute), winEndUTC.Add(missingBolusPostObsEnd))
	var suspects []MissingBolusCandidate
	for _, c := range unbolused {
		if cand, ok := evaluateUnbolusedMealSignal(conn, c, allBG, boluses, evalNowUTC); ok {
			suspects = append(suspects, cand)
		}
	}
	return suspects, nonRescueCarbsG
}

func formatMissingBolusSyncAlertMessage(suspects []MissingBolusCandidate, clinicalICR float64) string {
	icrStr := formatICRValue(clinicalICR)
	if len(suspects) == 1 {
		m := suspects[0]
		return fmt.Sprintf("%.0fg meal at %s has no bolus logged within [-45m, +90m] (%s; configured 1:%sg ICR). Check pump sync or log missing boluses.",
			m.CarbsG, m.Time.Local().Format("15:04"), m.SignalDetail, icrStr)
	}
	totalCarbs := 0.0
	for _, s := range suspects {
		totalCarbs += s.CarbsG
	}
	first := suspects[0]
	return fmt.Sprintf("%d meals (%.0fg total, e.g. %.0fg at %s: %s) in the last 24h have no bolus within [-45m, +90m] (configured 1:%sg ICR). Check pump sync or log missing boluses.",
		len(suspects), totalCarbs, first.CarbsG, first.Time.Local().Format("15:04"), first.SignalDetail, icrStr)
}
