package main

import (
	"database/sql"
	"fmt"
	"math"
	"sort"
	"time"

	"betadaemon/core/mpc"
	"betadaemon/core/optimizer"
	"betadaemon/pkg/dbschema"
)

const (
	stepMinutes    = 5
	minEvalCGMFrac = 0.70
)

// LoadTimelineFromDB reads bg_readings, meals, insulin_doses, and basal_rates
// from an isolated subject SQLite database into a uniform 5-minute timeline.
func LoadTimelineFromDB(db *sql.DB) ([]mpc.TimeStep, float64, error) {
	if db == nil {
		return nil, 0, fmt.Errorf("nil database handle")
	}
	var minStr, maxStr sql.NullString
	if err := db.QueryRow(`SELECT MIN(timestamp), MAX(timestamp) FROM bg_readings`).Scan(&minStr, &maxStr); err != nil {
		return nil, 0, fmt.Errorf("query bg bounds: %w", err)
	}
	if !minStr.Valid || !maxStr.Valid {
		return nil, 0, fmt.Errorf("no bg_readings found in subject database")
	}
	tMin, err := parseFlexibleTime(minStr.String)
	if err != nil {
		return nil, 0, err
	}
	tMax, err := parseFlexibleTime(maxStr.String)
	if err != nil {
		return nil, 0, err
	}
	start := tMin.Truncate(stepMinutes * time.Minute)
	end := tMax.Truncate(stepMinutes * time.Minute).Add(stepMinutes * time.Minute)
	numBuckets := int(end.Sub(start).Minutes() / stepMinutes)
	if numBuckets < 24 {
		return nil, 0, fmt.Errorf("subject timeline too short (%d buckets)", numBuckets)
	}

	steps := make([]mpc.TimeStep, numBuckets)
	for i := 0; i < numBuckets; i++ {
		t := start.Add(time.Duration(i*stepMinutes) * time.Minute)
		hour := float64(t.Hour()) + float64(t.Minute())/60.0
		steps[i] = mpc.TimeStep{
			Timestamp:     t.Format(time.RFC3339),
			TimeSin:       math.Sin(2.0 * math.Pi * hour / 24.0),
			TimeCos:       math.Cos(2.0 * math.Pi * hour / 24.0),
			TimeSinceMeal: 360.0,
		}
	}

	idxOf := func(t time.Time) int {
		if t.Before(start) || !t.Before(end) {
			return -1
		}
		return int(t.Sub(start).Minutes() / stepMinutes)
	}

	// 1. CGM readings (mean per 5-min bucket; missing stays HasBG=false).
	bgSum := make([]float64, numBuckets)
	bgCnt := make([]int, numBuckets)
	if rows, err := db.Query(`SELECT timestamp, value_mgdl FROM bg_readings ORDER BY timestamp ASC`); err != nil {
		return nil, 0, err
	} else {
		for rows.Next() {
			var tsStr string
			var val float64
			if err := rows.Scan(&tsStr, &val); err != nil {
				continue
			}
			ts, err := parseFlexibleTime(tsStr)
			if err != nil || val < 20 || val > 600 {
				continue
			}
			if idx := idxOf(ts); idx >= 0 {
				bgSum[idx] += val
				bgCnt[idx]++
			}
		}
		_ = rows.Close()
	}
	for i := 0; i < numBuckets; i++ {
		if bgCnt[i] > 0 {
			steps[i].BGError = bgSum[i] / float64(bgCnt[i])
			steps[i].HasBG = true
			steps[i].BGSource = "cgm"
		}
	}

	// 2. Meals (preserve source_confidence so ai_estimate filtering runs accurately).
	if rows, err := db.Query(`SELECT timestamp, carbs_g, sugar_g, fat_g, protein_g, fiber_g, glycemic_index, source_confidence FROM meals ORDER BY timestamp ASC`); err != nil {
		return nil, 0, err
	} else {
		for rows.Next() {
			var tsStr, conf string
			var carbs, sugars, fat, prot, fiber float64
			var gi int
			if err := rows.Scan(&tsStr, &carbs, &sugars, &fat, &prot, &fiber, &gi, &conf); err != nil {
				continue
			}
			ts, err := parseFlexibleTime(tsStr)
			if err != nil {
				continue
			}
			idx := idxOf(ts)
			if idx < 0 {
				continue
			}
			steps[idx].CarbsG += carbs
			steps[idx].SugarsG += sugars
			steps[idx].FatG += fat
			steps[idx].ProteinG += prot
			steps[idx].FiberG += fiber
			if gi > 0 {
				steps[idx].GlycemicIndex = float64(gi)
			}
			norm := dbschema.NormalizeMealSourceConfidence(conf)
			if norm == dbschema.MealSourceAIEstimate || steps[idx].MealSourceConfidence == "" {
				steps[idx].MealSourceConfidence = norm
			}
		}
		_ = rows.Close()
	}

	// Populate TimeSinceMeal forward from meals.
	tsm := 360.0
	for i := 0; i < numBuckets; i++ {
		if steps[i].CarbsG > 0 {
			tsm = 0.0
		}
		steps[i].TimeSinceMeal = tsm
		tsm += stepMinutes
	}

	// 3. Bolus insulin (immediate or extended square wave spread across duration_min).
	if rows, err := db.Query(`SELECT timestamp, units, duration_min FROM insulin_doses ORDER BY timestamp ASC`); err != nil {
		return nil, 0, err
	} else {
		for rows.Next() {
			var tsStr string
			var units float64
			var durMin int
			if err := rows.Scan(&tsStr, &units, &durMin); err != nil {
				continue
			}
			ts, err := parseFlexibleTime(tsStr)
			if err != nil || units <= 0 {
				continue
			}
			idx := idxOf(ts)
			if idx < 0 {
				continue
			}
			if durMin <= 5 {
				steps[idx].ActiveInsulin += units
			} else {
				rateUHr := units / (float64(durMin) / 60.0)
				nSteps := int(math.Ceil(float64(durMin) / stepMinutes))
				for k := 0; k < nSteps && idx+k < numBuckets; k++ {
					steps[idx+k].ExtendedInsulinUHr += rateUHr
				}
			}
		}
		_ = rows.Close()
	}

	// 4. Basal rates (piecewise-constant step function forward-filled).
	type basalPt struct {
		ts   time.Time
		rate float64
	}
	var basalPts []basalPt
	if rows, err := db.Query(`SELECT timestamp, rate_u_hr FROM basal_rates ORDER BY timestamp ASC`); err == nil {
		for rows.Next() {
			var tsStr string
			var rate float64
			if err := rows.Scan(&tsStr, &rate); err != nil {
				continue
			}
			ts, err := parseFlexibleTime(tsStr)
			if err != nil || rate < 0 {
				continue
			}
			basalPts = append(basalPts, basalPt{ts: ts, rate: rate})
		}
		_ = rows.Close()
	}
	curBasal := 1.0
	if len(basalPts) > 0 {
		curBasal = basalPts[0].rate
	}
	bpIdx := 0
	for i := 0; i < numBuckets; i++ {
		t := start.Add(time.Duration(i*stepMinutes) * time.Minute)
		for bpIdx < len(basalPts) && !basalPts[bpIdx].ts.After(t) {
			curBasal = basalPts[bpIdx].rate
			bpIdx++
		}
		steps[i].BasalRateUHr = curBasal
	}

	// 5. Activity steps (optional).
	if rows, err := db.Query(`SELECT timestamp, steps FROM activity_data ORDER BY timestamp ASC`); err == nil {
		for rows.Next() {
			var tsStr string
			var st int
			if err := rows.Scan(&tsStr, &st); err != nil {
				continue
			}
			ts, err := parseFlexibleTime(tsStr)
			if err != nil || st <= 0 {
				continue
			}
			if idx := idxOf(ts); idx >= 0 {
				steps[idx].StepRate += float64(st) / stepMinutes
			}
		}
		_ = rows.Close()
	}

	return steps, MeanDeliveredBasal(steps), nil
}

// SplitTimeline performs a strict chronological split with zero overlap:
// max(train timestamps) < min(test timestamps).
func SplitTimeline(steps []mpc.TimeStep, trainFrac float64) (train, test []mpc.TimeStep, splitTime time.Time, err error) {
	if trainFrac <= 0.1 || trainFrac >= 0.9 {
		return nil, nil, time.Time{}, fmt.Errorf("invalid train-frac %.2f (want in (0.1, 0.9))", trainFrac)
	}
	if len(steps) < 96 {
		return nil, nil, time.Time{}, fmt.Errorf("timeline too short to split (%d steps)", len(steps))
	}
	splitIdx := int(math.Floor(float64(len(steps)) * trainFrac))
	if splitIdx < 48 || len(steps)-splitIdx < 48 {
		return nil, nil, time.Time{}, fmt.Errorf("split yields insufficient data (train=%d, test=%d)", splitIdx, len(steps)-splitIdx)
	}
	train = steps[:splitIdx]
	test = steps[splitIdx:]
	splitTime, err = parseFlexibleTime(test[0].Timestamp)
	if err != nil {
		return nil, nil, time.Time{}, err
	}
	return train, test, splitTime, nil
}

// EstimateTrainTDI computes empirical Total Daily Insulin (U/day) strictly from
// the cleaned training split, skipping outlier basal (>15 U/hr) or bolus (>50 U)
// rows. Returns (tdi, true) when at least 1 full day and >=5 U/day are present.
func EstimateTrainTDI(train []mpc.TimeStep) (tdiUDay float64, valid bool) {
	days := float64(len(train)) * float64(stepMinutes) / 1440.0
	if days < 1.0 {
		return 0, false
	}
	totalU := 0.0
	for _, s := range train {
		if s.BasalRateUHr > 0 && s.BasalRateUHr <= 15.0 {
			totalU += s.BasalRateUHr * (float64(stepMinutes) / 60.0)
		}
		if s.ActiveInsulin > 0 && s.ActiveInsulin <= 50.0 {
			totalU += s.ActiveInsulin
		}
		if s.ExtendedInsulinUHr > 0 && s.ExtendedInsulinUHr <= 15.0 {
			totalU += s.ExtendedInsulinUHr * (float64(stepMinutes) / 60.0)
		}
	}
	tdi := totalU / days
	if math.IsNaN(tdi) || math.IsInf(tdi, 0) || tdi < 5.0 {
		return 0, false
	}
	return tdi, true
}

// ComputeDay0ISMPrior estimates a patient's Day-0 insulin sensitivity multiplier
// from training-split TDI (or fasting BaseBasal when TDI is sparse) using
// asymmetric allometric scaling anchored to HEAD 2b85f7b (TDI_ref=55 U/day,
// BaseBasal_ref=1.20 U/hr -> ISM_prior=1.00):
//   - Resistant (ratio <= 1.0): clamp(ratio^0.65, 0.20, 1.00)
//   - Sensitive (ratio >  1.0): clamp(ratio^0.30, 1.00, 1.40)
func ComputeDay0ISMPrior(train []mpc.TimeStep, baseBasal float64) (ismPrior, tdiUDay float64, source string) {
	const (
		tdiRef       = 55.0
		baseBasalRef = 1.20
		expResist    = 0.65
		expSens      = 0.30
		minPrior     = 0.20
		maxPrior     = 1.40
	)
	scale := func(ratio float64) float64 {
		if ratio <= 1.0 {
			v := math.Pow(ratio, expResist)
			if v < minPrior {
				return minPrior
			}
			return v
		}
		v := math.Pow(ratio, expSens)
		if v > maxPrior {
			return maxPrior
		}
		return v
	}
	if tdi, ok := EstimateTrainTDI(train); ok {
		return scale(tdiRef / tdi), tdi, "tdi"
	}
	if baseBasal > 0 && !math.IsNaN(baseBasal) && !math.IsInf(baseBasal, 0) {
		return scale(baseBasalRef / baseBasal), 0, "base_basal"
	}
	return 1.0, 0, "default"
}

// MeanDeliveredBasal computes the average delivered basal rate (total valid
// basal units / total valid hours, including legitimate 0.0 suspend buckets)
// while skipping negative/NaN/Inf or outlier (>10 U/hr) values, clamped to
// [0.25, 4.0] U/hr (fallback 1.0 U/hr when empty or all-zero).
// For closed-loop AID datasets (e.g. Control-IQ) where mean delivery exceeds
// the scheduled median, this aligns fasting EGP equilibrium with actual
// average basal delivery rather than the lower median.
func MeanDeliveredBasal(steps []mpc.TimeStep) float64 {
	var sum float64
	var validN int
	var hasPositive bool
	for _, s := range steps {
		r := s.BasalRateUHr
		if math.IsNaN(r) || math.IsInf(r, 0) || r < 0 || r > 10.0 {
			continue
		}
		sum += r
		validN++
		if r > 0 {
			hasPositive = true
		}
	}
	if validN == 0 || !hasPositive {
		return 1.0
	}
	mean := sum / float64(validN)
	if mean < 0.25 {
		return 0.25
	}
	if mean > 4.0 {
		return 4.0
	}
	return mean
}

// MedianPositiveBasal computes a fasting basal anchor from positive basal rates,
// clamped to [0.25, 4.0] U/hr (fallback 1.0 U/hr).
func MedianPositiveBasal(steps []mpc.TimeStep) float64 {
	var vals []float64
	for _, s := range steps {
		if s.BasalRateUHr > 0 && s.BasalRateUHr <= 10.0 {
			vals = append(vals, s.BasalRateUHr)
		}
	}
	if len(vals) == 0 {
		return 1.0
	}
	sort.Float64s(vals)
	med := vals[len(vals)/2]
	if med < 0.25 {
		return 0.25
	}
	if med > 4.0 {
		return 4.0
	}
	return med
}

func evalWindowCGMCoverage(win optimizer.CalibrationWindow) float64 {
	if len(win.Eval) == 0 {
		return 0
	}
	obs := 0
	for _, s := range win.Eval {
		if s.HasBG && s.BGError > 0 {
			obs++
		}
	}
	return float64(obs) / float64(len(win.Eval))
}

func filterCleanWindows(wins []optimizer.CalibrationWindow, weightKg float64) []optimizer.CalibrationWindow {
	wins = optimizer.FilterAIEstimateCalibrationWindows(wins)
	wins = optimizer.FilterAlcoholCalibrationWindows(wins, weightKg)
	out := make([]optimizer.CalibrationWindow, 0, len(wins))
	for _, w := range wins {
		if len(w.Context) == 0 || len(w.Eval) == 0 {
			continue
		}
		if evalWindowCGMCoverage(w) < minEvalCGMFrac {
			continue
		}
		out = append(out, w)
	}
	return out
}

// BuildCleanTrainWindows builds clean rolling calibration windows strictly
// inside the chronological training split.
func BuildCleanTrainWindows(train []mpc.TimeStep, weightKg float64) []optimizer.CalibrationWindow {
	wins := filterCleanWindows(optimizer.BuildRollingCalibrationWindows(train, 36, 72, 36), weightKg)
	if len(wins) < 3 {
		wins = filterCleanWindows(optimizer.BuildRollingCalibrationWindows(train, 24, 36, 18), weightKg)
	}
	return wins
}

// BuildHoldoutEventWindows extracts well-separated meal/correction event
// windows strictly inside the chronological holdout split (zero leakage from
// train), excluding ai_estimate meals and low-coverage CGM windows.
func BuildHoldoutEventWindows(test []mpc.TimeStep, weightKg float64) []optimizer.CalibrationWindow {
	wins := extractEventWindows(test, 36, 72, 36, weightKg)
	if len(wins) < 2 {
		wins = extractEventWindows(test, 24, 36, 24, weightKg)
	}
	return wins
}

func extractEventWindows(steps []mpc.TimeStep, warmupSteps, evalSteps, minGapSteps int, weightKg float64) []optimizer.CalibrationWindow {
	var raw []optimizer.CalibrationWindow
	lastTrigger := -minGapSteps - 1
	for i := warmupSteps; i+evalSteps <= len(steps); i++ {
		if i-lastTrigger < minGapSteps {
			continue
		}
		s := steps[i]
		isMeal := s.CarbsG >= 10.0
		isCorr := s.ActiveInsulin >= 0.5
		if !isMeal && !isCorr {
			continue
		}
		if !s.HasBG || s.BGError <= 0 {
			continue
		}
		raw = append(raw, optimizer.CalibrationWindow{
			Context: steps[i-warmupSteps : i],
			Eval:    steps[i : i+evalSteps],
		})
		lastTrigger = i
	}
	return filterCleanWindows(raw, weightKg)
}
