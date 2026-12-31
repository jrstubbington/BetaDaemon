package main

import (
	"context"
	"database/sql"
	"math"
	"net/http"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"

	"betadaemon/core/filter"
	"betadaemon/core/foodlib"
	"betadaemon/core/model/stubbington"
	"betadaemon/core/mpc"
	"betadaemon/core/optimizer"
)

const (
	defaultResearchResidualsDays = 14
	maxResearchResidualsDays     = 90
	residualLowSampleThreshold   = 5
	defaultResidualTimezone      = "America/Chicago"
)

// defaultResidualLocation resolves the fallback local timezone for EnKF residual
// time-of-day bucketing, preferring explicit profile/process configuration and
// defaulting to America/Chicago so UTC container hosts do not shift clock blocks.
func defaultResidualLocation() *time.Location {
	if raw := strings.TrimSpace(os.Getenv("BETADAEMON_TIMEZONE")); raw != "" {
		if loc, err := time.LoadLocation(raw); err == nil {
			return loc
		}
	}
	if raw := strings.TrimSpace(os.Getenv("TZ")); raw != "" {
		upper := strings.ToUpper(raw)
		if upper != "UTC" && upper != "ETC/UTC" && upper != "GMT" {
			if loc, err := time.LoadLocation(raw); err == nil {
				return loc
			}
		}
	}
	if loc, err := time.LoadLocation(defaultResidualTimezone); err == nil {
		return loc
	}
	if time.Local != nil {
		return time.Local
	}
	return time.FixedZone("CST", -6*3600)
}

func resolveResearchResidualsLocation(r *http.Request) *time.Location {
	if r != nil {
		q := r.URL.Query()
		if rawTZ := strings.TrimSpace(q.Get("tz")); rawTZ != "" {
			if loc, err := time.LoadLocation(rawTZ); err == nil {
				return loc
			}
		}
		if rawOffset := strings.TrimSpace(q.Get("tz_offset")); rawOffset != "" {
			if offsetMin, err := strconv.Atoi(rawOffset); err == nil && offsetMin >= -840 && offsetMin <= 840 {
				return time.FixedZone("ClientLocal", -offsetMin*60)
			}
		}
	}
	return defaultResidualLocation()
}

// ResidualBucketStats summarizes signed EnKF prediction residuals (actual - predicted)
// for a single slice. When SampleCount == 0, metric pointers remain nil so callers
// never confuse missing data with zero error.
type ResidualBucketStats struct {
	Key              string   `json:"key"`
	Label            string   `json:"label"`
	Sublabel         string   `json:"sublabel,omitempty"`
	SampleCount      int      `json:"n"`
	MeanResidualMgDl *float64 `json:"mean_residual_mgdl"`
	RMSEMgDl         *float64 `json:"rmse_mgdl"`
	MAEMgDl          *float64 `json:"mae_mgdl"`
	LowSample        bool     `json:"low_sample"`
}

// BolusSizeResidualRow pairs Early (0–90m) and Mid-to-Late (90–240m) post-bolus
// residuals for a given bolus size tier.
type BolusSizeResidualRow struct {
	SizeKey   string              `json:"size_key"`
	SizeLabel string              `json:"size_label"`
	Early     ResidualBucketStats `json:"early"`
	MidLate   ResidualBucketStats `json:"mid_late"`
}

// EnKFResidualBreakdownResponse is returned by GET /api/research/enkf-residuals.
type EnKFResidualBreakdownResponse struct {
	Days                    int                    `json:"days"`
	WindowStart             string                 `json:"window_start"`
	WindowEnd               string                 `json:"window_end"`
	TotalObservations       int                    `json:"total_observations"`
	CGMObservations         int                    `json:"cgm_observations"`
	FingerstickObservations int                    `json:"fingerstick_observations"`
	ExcludedCount           int                    `json:"excluded_count"`
	CGMCoveragePct          float64                `json:"cgm_coverage_pct"`
	DataMode                string                 `json:"data_mode"`
	SparseData              bool                   `json:"sparse_data"`
	Overall                 ResidualBucketStats    `json:"overall"`
	ByBolusSizeTiming       []BolusSizeResidualRow `json:"by_bolus_size_timing"`
	ByTimeOfDay             []ResidualBucketStats  `json:"by_time_of_day"`
	ByPodSiteAge            []ResidualBucketStats  `json:"by_pod_site_age"`
	UnattributedPodAge      int                    `json:"unattributed_pod_age"`
}

// EnKFResidualPoint represents one out-of-sample observation residual (actual - predicted).
type EnKFResidualPoint struct {
	Timestamp time.Time
	Source    string // "cgm" or "fingerstick"
	Residual  float64
}

// BolusEvent represents a discrete or extended insulin bolus timestamp and dose.
type BolusEvent struct {
	Timestamp time.Time
	Units     float64
}

type residualAccumulator struct {
	key      string
	label    string
	sublabel string
	count    int
	sum      float64
	sumSq    float64
	sumAbs   float64
}

func (a *residualAccumulator) add(residual float64) {
	if math.IsNaN(residual) || math.IsInf(residual, 0) {
		return
	}
	a.count++
	a.sum += residual
	a.sumSq += residual * residual
	a.sumAbs += math.Abs(residual)
}

func (a *residualAccumulator) stats() ResidualBucketStats {
	out := ResidualBucketStats{
		Key:         a.key,
		Label:       a.label,
		Sublabel:    a.sublabel,
		SampleCount: a.count,
		LowSample:   a.count < residualLowSampleThreshold,
	}
	if a.count == 0 {
		return out
	}
	nf := float64(a.count)
	mean := round1Clean(a.sum / nf)
	rmse := round1Clean(math.Sqrt(a.sumSq / nf))
	mae := round1Clean(a.sumAbs / nf)
	out.MeanResidualMgDl = &mean
	out.RMSEMgDl = &rmse
	out.MAEMgDl = &mae
	return out
}

func round1Clean(v float64) float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return 0
	}
	r := math.Round(v*10.0) / 10.0
	if r == 0 {
		return 0
	}
	return r
}

func handleEnKFResiduals(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodOptions {
		w.WriteHeader(http.StatusOK)
		return
	}
	if r.Method != http.MethodGet {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	days := defaultResearchResidualsDays
	if rawDays := strings.TrimSpace(r.URL.Query().Get("days")); rawDays != "" {
		parsed, err := strconv.Atoi(rawDays)
		if err != nil || parsed <= 0 {
			writeJSONError(w, http.StatusBadRequest, "days must be a positive integer")
			return
		}
		if parsed > maxResearchResidualsDays {
			parsed = maxResearchResidualsDays
		}
		days = parsed
	}

	loc := resolveResearchResidualsLocation(r)
	resp, err := ComputeEnKFResidualBreakdown(getDB(), days, nowUTC(), loc)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

func emptyEnKFResidualBreakdown(days int, startUTC, endUTC time.Time) *EnKFResidualBreakdownResponse {
	resp := &EnKFResidualBreakdownResponse{
		Days:        days,
		WindowStart: startUTC.UTC().Format(time.RFC3339),
		WindowEnd:   endUTC.UTC().Format(time.RFC3339),
		DataMode:    "empty",
		SparseData:  true,
		Overall: ResidualBucketStats{
			Key:       "overall",
			Label:     "All Observations",
			LowSample: true,
		},
		ByBolusSizeTiming: []BolusSizeResidualRow{
			{
				SizeKey:   "small",
				SizeLabel: "Small (<4U)",
				Early:     ResidualBucketStats{Key: "small_early", Label: "Small (<4U) · Early", Sublabel: "0–90m", LowSample: true},
				MidLate:   ResidualBucketStats{Key: "small_mid_late", Label: "Small (<4U) · Mid-to-Late", Sublabel: "90–240m", LowSample: true},
			},
			{
				SizeKey:   "medium",
				SizeLabel: "Medium (4–8U)",
				Early:     ResidualBucketStats{Key: "medium_early", Label: "Medium (4–8U) · Early", Sublabel: "0–90m", LowSample: true},
				MidLate:   ResidualBucketStats{Key: "medium_mid_late", Label: "Medium (4–8U) · Mid-to-Late", Sublabel: "90–240m", LowSample: true},
			},
			{
				SizeKey:   "large",
				SizeLabel: "Large (>8U)",
				Early:     ResidualBucketStats{Key: "large_early", Label: "Large (>8U) · Early", Sublabel: "0–90m", LowSample: true},
				MidLate:   ResidualBucketStats{Key: "large_mid_late", Label: "Large (>8U) · Mid-to-Late", Sublabel: "90–240m", LowSample: true},
			},
		},
		ByTimeOfDay: []ResidualBucketStats{
			{Key: "overnight", Label: "Overnight", Sublabel: "00:00–06:00", LowSample: true},
			{Key: "morning", Label: "Morning", Sublabel: "06:00–12:00", LowSample: true},
			{Key: "afternoon", Label: "Afternoon", Sublabel: "12:00–18:00", LowSample: true},
			{Key: "evening", Label: "Evening", Sublabel: "18:00–24:00", LowSample: true},
		},
		ByPodSiteAge: []ResidualBucketStats{
			{Key: "0_24h", Label: "0–24h", Sublabel: "Fresh site", LowSample: true},
			{Key: "24_48h", Label: "24–48h", Sublabel: "Mid wear", LowSample: true},
			{Key: "gt_48h", Label: ">48h", Sublabel: "Aging site", LowSample: true},
		},
	}
	return resp
}

// deduplicateBolusEvents removes adjacent sync-duplicate boluses within 5 minutes
// whose units differ by <= 0.15 U, matching DeduplicateBolusesInHistory.
func deduplicateBolusEvents(events []BolusEvent) []BolusEvent {
	if len(events) == 0 {
		return nil
	}
	sorted := make([]BolusEvent, 0, len(events))
	for _, ev := range events {
		if ev.Timestamp.IsZero() || ev.Units <= 0 || math.IsNaN(ev.Units) || math.IsInf(ev.Units, 0) {
			continue
		}
		sorted = append(sorted, BolusEvent{Timestamp: ev.Timestamp.UTC(), Units: ev.Units})
	}
	sort.Slice(sorted, func(i, j int) bool {
		return sorted[i].Timestamp.Before(sorted[j].Timestamp)
	})
	if len(sorted) <= 1 {
		return sorted
	}
	out := make([]BolusEvent, 0, len(sorted))
	out = append(out, sorted[0])
	for i := 1; i < len(sorted); i++ {
		prev := out[len(out)-1]
		cur := sorted[i]
		if cur.Timestamp.Sub(prev.Timestamp) <= 5*time.Minute && math.Abs(cur.Units-prev.Units) <= 0.15 {
			continue
		}
		out = append(out, cur)
	}
	return out
}

// AggregateEnKFResiduals slices a collection of signed EnKF residuals (actual - predicted)
// across bolus size & post-bolus timing, local time of day, and pod/site age.
func AggregateEnKFResiduals(
	points []EnKFResidualPoint,
	boluses []BolusEvent,
	siteChanges []time.Time,
	loc *time.Location,
	days int,
	startUTC, endUTC time.Time,
) *EnKFResidualBreakdownResponse {
	if days <= 0 {
		days = defaultResearchResidualsDays
	}
	if loc == nil {
		loc = defaultResidualLocation()
	}
	resp := emptyEnKFResidualBreakdown(days, startUTC, endUTC)

	cleanBoluses := deduplicateBolusEvents(boluses)
	cleanSites := make([]time.Time, 0, len(siteChanges))
	for _, sc := range siteChanges {
		if !sc.IsZero() {
			cleanSites = append(cleanSites, sc.UTC())
		}
	}
	sort.Slice(cleanSites, func(i, j int) bool { return cleanSites[i].Before(cleanSites[j]) })

	overallAcc := residualAccumulator{key: "overall", label: "All Observations"}
	bolusAccs := [3][2]residualAccumulator{
		{
			{key: "small_early", label: "Small (<4U) · Early", sublabel: "0–90m"},
			{key: "small_mid_late", label: "Small (<4U) · Mid-to-Late", sublabel: "90–240m"},
		},
		{
			{key: "medium_early", label: "Medium (4–8U) · Early", sublabel: "0–90m"},
			{key: "medium_mid_late", label: "Medium (4–8U) · Mid-to-Late", sublabel: "90–240m"},
		},
		{
			{key: "large_early", label: "Large (>8U) · Early", sublabel: "0–90m"},
			{key: "large_mid_late", label: "Large (>8U) · Mid-to-Late", sublabel: "90–240m"},
		},
	}
	todAccs := [4]residualAccumulator{
		{key: "overnight", label: "Overnight", sublabel: "00:00–06:00"},
		{key: "morning", label: "Morning", sublabel: "06:00–12:00"},
		{key: "afternoon", label: "Afternoon", sublabel: "12:00–18:00"},
		{key: "evening", label: "Evening", sublabel: "18:00–24:00"},
	}
	siteAccs := [3]residualAccumulator{
		{key: "0_24h", label: "0–24h", sublabel: "Fresh site"},
		{key: "24_48h", label: "24–48h", sublabel: "Mid wear"},
		{key: "gt_48h", label: ">48h", sublabel: "Aging site"},
	}

	sortedPts := make([]EnKFResidualPoint, len(points))
	copy(sortedPts, points)
	sort.Slice(sortedPts, func(i, j int) bool {
		return sortedPts[i].Timestamp.Before(sortedPts[j].Timestamp)
	})

	bolusIdx := -1
	siteIdx := -1

	for _, pt := range sortedPts {
		if pt.Timestamp.IsZero() || math.IsNaN(pt.Residual) || math.IsInf(pt.Residual, 0) {
			continue
		}
		ts := pt.Timestamp.UTC()

		resp.TotalObservations++
		if pt.Source == "cgm" {
			resp.CGMObservations++
		} else {
			resp.FingerstickObservations++
		}
		overallAcc.add(pt.Residual)

		// 1. Bolus Size & Post-Bolus Timing (most recent bolus strictly before observation within (0, 240m])
		for bolusIdx+1 < len(cleanBoluses) && cleanBoluses[bolusIdx+1].Timestamp.Before(ts) {
			bolusIdx++
		}
		if bolusIdx >= 0 {
			dtMin := ts.Sub(cleanBoluses[bolusIdx].Timestamp).Minutes()
			if dtMin > 0 && dtMin <= 240.0 {
				var sizeIdx int
				switch u := cleanBoluses[bolusIdx].Units; {
				case u < 4.0:
					sizeIdx = 0
				case u <= 8.0:
					sizeIdx = 1
				default:
					sizeIdx = 2
				}
				winIdx := 0
				if dtMin > 90.0 {
					winIdx = 1
				}
				bolusAccs[sizeIdx][winIdx].add(pt.Residual)
			}
		}

		// 2. Time of Day (local clock)
		h := ts.In(loc).Hour()
		todIdx := h / 6
		if todIdx >= 0 && todIdx < 4 {
			todAccs[todIdx].add(pt.Residual)
		}

		// 3. Pod / Site Age (most recent site change <= observation, ignoring >14d stale logs)
		for siteIdx+1 < len(cleanSites) && !cleanSites[siteIdx+1].After(ts) {
			siteIdx++
		}
		if siteIdx < 0 {
			resp.UnattributedPodAge++
		} else {
			ageHours := ts.Sub(cleanSites[siteIdx]).Hours()
			if ageHours > 14.0*24.0 {
				resp.UnattributedPodAge++
			} else if ageHours < 24.0 {
				siteAccs[0].add(pt.Residual)
			} else if ageHours < 48.0 {
				siteAccs[1].add(pt.Residual)
			} else {
				siteAccs[2].add(pt.Residual)
			}
		}
	}

	resp.Overall = overallAcc.stats()
	for i := 0; i < 3; i++ {
		resp.ByBolusSizeTiming[i].Early = bolusAccs[i][0].stats()
		resp.ByBolusSizeTiming[i].MidLate = bolusAccs[i][1].stats()
	}
	for i := 0; i < 4; i++ {
		resp.ByTimeOfDay[i] = todAccs[i].stats()
	}
	for i := 0; i < 3; i++ {
		resp.ByPodSiteAge[i] = siteAccs[i].stats()
	}
	return resp
}

// EnKFReplayForcingConfig parameterizes Dawn, FOTF, Stimulant, and Caffeine forcing
// during causal EnKF residual replay (used by production breakdown and local diagnostics).
type EnKFReplayForcingConfig struct {
	UseCustomForcing  bool
	ADawn             float64
	AFotf             float64
	AFotfIR           float64
	UseCustomSympGain bool
	SympGain          float64
	DisableFOTF       bool
	DisableCaffeine   bool
	BackfillCaffeine  bool
}

func connTableHasColumn(conn *sql.DB, table, column string) bool {
	if conn == nil {
		return false
	}
	rows, err := conn.Query(`PRAGMA table_info(` + table + `)`)
	if err != nil {
		return false
	}
	defer rows.Close()
	for rows.Next() {
		var cid int
		var name, colType string
		var notNull int
		var dflt sql.NullString
		var pk int
		if err := rows.Scan(&cid, &name, &colType, &notNull, &dflt, &pk); err == nil {
			if strings.EqualFold(name, column) {
				return true
			}
		}
	}
	return false
}

func querySensorChangeTimesFromConn(conn *sql.DB, end time.Time) []time.Time {
	if conn == nil {
		return nil
	}
	rows, err := conn.Query(
		`SELECT timestamp FROM sensor_changes WHERE datetime(timestamp) <= datetime(?) ORDER BY datetime(timestamp) ASC`,
		end.UTC().Format("2006-01-02 15:04:05"),
	)
	if err != nil {
		return nil
	}
	defer rows.Close()
	var out []time.Time
	for rows.Next() {
		var tsStr string
		if rows.Scan(&tsStr) == nil {
			if ts, pErr := parseFlexibleTimestamp(tsStr); pErr == nil {
				out = append(out, ts.UTC())
			}
		}
	}
	return out
}

// ComputeEnKFResidualBreakdown runs a strictly causal read-only EnKF replay over
// the trailing `days` window and aggregates signed residuals (actual - predicted).
func ComputeEnKFResidualBreakdown(conn *sql.DB, days int, now time.Time, loc *time.Location) (*EnKFResidualBreakdownResponse, error) {
	resp, _, err := computeEnKFResidualsWithForcing(conn, days, now, loc, EnKFReplayForcingConfig{})
	return resp, err
}

func computeEnKFResidualsWithForcing(conn *sql.DB, days int, now time.Time, loc *time.Location, cfg EnKFReplayForcingConfig) (*EnKFResidualBreakdownResponse, []EnKFResidualPoint, error) {
	if days <= 0 {
		days = defaultResearchResidualsDays
	}
	if days > maxResearchResidualsDays {
		days = maxResearchResidualsDays
	}
	if now.IsZero() {
		now = nowUTC()
	}
	if loc == nil {
		loc = defaultResidualLocation()
	}
	endUTC := now.UTC()
	startUTC := endUTC.AddDate(0, 0, -days)

	resp := emptyEnKFResidualBreakdown(days, startUTC, endUTC)
	if conn == nil {
		return resp, nil, nil
	}

	startStr := startUTC.Format("2006-01-02 15:04:05")
	endStr := endUTC.Format("2006-01-02 15:04:05")

	bgs := queryReportBGs(conn, startStr, endStr, loc)
	var rawCGMCount, rawFSCount int
	for _, b := range bgs {
		if isBGM(b.source) {
			rawFSCount++
		} else {
			rawCGMCount++
		}
	}

	expectedCGM := float64(days) * 288.0
	cgmCoveragePct := 0.0
	if expectedCGM > 0 && rawCGMCount > 0 {
		cgmCoveragePct = math.Min(100.0, (float64(rawCGMCount)/expectedCGM)*100.0)
	}
	cgmCoveragePct = round1Clean(cgmCoveragePct)

	dataMode := classifyResidualDataMode(rawCGMCount, rawFSCount, cgmCoveragePct)

	exclusions, _ := fetchExclusionsFromConn(conn, startUTC, endUTC.Add(5*time.Minute))

	// Find first non-censored, non-bad_sensor BG reading to warm-start the EnKF.
	warmObsIdx := -1
	numericObsCount := 0
	for i, b := range bgs {
		if isCensoredHigh(b.source) || b.value <= 0 {
			continue
		}
		src := normalizeBacktestBGSource(b.source, "cgm")
		if isCGM(src) && IsTimestampExcludedByReasons(b.ts.UTC(), exclusions, "bad_sensor") {
			continue
		}
		numericObsCount++
		if warmObsIdx == -1 {
			warmObsIdx = i
		}
	}

	if warmObsIdx == -1 || numericObsCount < 2 {
		resp.DataMode = dataMode
		resp.CGMCoveragePct = cgmCoveragePct
		resp.SparseData = true
		return resp, nil, nil
	}

	// Preload linked food caffeine for BackfillCaffeine (prefers food.caffeine_mg * servings, e.g. Coffee=150mg).
	linkedMealCaff := make(map[int64]float64)
	if cfg.BackfillCaffeine && connTableHasColumn(conn, "meal_food_links", "food_id") && connTableHasColumn(conn, "foods", "caffeine_mg") {
		if lRows, lErr := conn.Query(`SELECT l.meal_id, l.servings, COALESCE(f.caffeine_mg, 0), f.name
			FROM meal_food_links l JOIN foods f ON f.id = l.food_id`); lErr == nil {
			for lRows.Next() {
				var mealID int64
				var servings, fCaff float64
				var fName string
				if lRows.Scan(&mealID, &servings, &fCaff, &fName) == nil && servings > 0 {
					c := fCaff
					if c <= 0 {
						c = foodlib.InferDefaultCaffeineMg(fName)
					}
					if c > 0 {
						linkedMealCaff[mealID] += c * servings
					}
				}
			}
			lRows.Close()
		}
	}

	// Bulk-load meals (including prior 24h window for caffeine/alcohol pre-seeding), boluses,
	// programmed basals, activity steps, site/sensor changes, sleep sessions, and meds.
	type residualMeal struct {
		id                                       int64
		ts                                       time.Time
		name                                     string
		carbs, fat, protein, su, fi, gi, cf, alc float64
	}
	hasMealCaffCol := connTableHasColumn(conn, "meals", "caffeine_mg")
	mealCaffSelect := "0.0"
	if hasMealCaffCol {
		mealCaffSelect = "COALESCE(caffeine_mg,0)"
	}
	hasMealAlcCol := connTableHasColumn(conn, "meals", "alcohol_grams")
	mealAlcSelect := "0.0"
	if hasMealAlcCol {
		mealAlcSelect = "COALESCE(alcohol_grams,0)"
	}
	mealQueryStartStr := startUTC.Add(-24 * time.Hour).Format("2006-01-02 15:04:05")
	var allMeals []residualMeal
	if rows, err := conn.Query(`SELECT id, timestamp, COALESCE(name,''), carbs_g, fat_g, protein_g, COALESCE(sugar_g,0), COALESCE(fiber_g,0), COALESCE(glycemic_index,0), `+mealCaffSelect+`, `+mealAlcSelect+`
		FROM meals
		WHERE datetime(timestamp) >= datetime(?) AND datetime(timestamp) < datetime(?)
		ORDER BY datetime(timestamp) ASC`, mealQueryStartStr, endStr); err == nil {
		for rows.Next() {
			var tsStr string
			var rm residualMeal
			if scanErr := rows.Scan(&rm.id, &tsStr, &rm.name, &rm.carbs, &rm.fat, &rm.protein, &rm.su, &rm.fi, &rm.gi, &rm.cf, &rm.alc); scanErr == nil {
				if ts, pErr := parseFlexibleTimestamp(tsStr); pErr == nil {
					rm.ts = ts.UTC()
					if cfg.DisableCaffeine {
						rm.cf = 0
					} else if cfg.BackfillCaffeine && rm.cf <= 0 {
						if lc := linkedMealCaff[rm.id]; lc > 0 {
							rm.cf = lc
						} else {
							rm.cf = foodlib.InferDefaultCaffeineMg(rm.name)
						}
					}
					allMeals = append(allMeals, rm)
				}
			}
		}
		rows.Close()
	}
	var meals []residualMeal
	for _, rm := range allMeals {
		if !rm.ts.Before(startUTC) {
			meals = append(meals, rm)
		}
	}

	bolusQueryStartStr := startUTC.Add(-4 * time.Hour).Format("2006-01-02 15:04:05")
	rawBoluses := queryReportBoluses(conn, bolusQueryStartStr, endStr, loc)
	bolusEvents := make([]BolusEvent, 0, len(rawBoluses))
	for _, b := range rawBoluses {
		bolusEvents = append(bolusEvents, BolusEvent{Timestamp: b.ts.UTC(), Units: b.units})
	}
	cleanBoluses := deduplicateBolusEvents(bolusEvents)

	basals := queryReportBasals(conn, endStr)
	oldestPositiveBasal := 1.0
	for _, br := range basals {
		if br.rate > 0 {
			oldestPositiveBasal = br.rate
			break
		}
	}
	basalRateAt := func(t time.Time) float64 {
		var chosen *rawBasalChange
		for i := range basals {
			if !basals[i].ts.After(t) {
				chosen = &basals[i]
			} else {
				break
			}
		}
		if chosen != nil {
			return chosen.rate
		}
		return oldestPositiveBasal
	}

	type activityEntry struct {
		ts    time.Time
		steps float64
	}
	var activities []activityEntry
	if rows, err := conn.Query(`SELECT timestamp, steps FROM activity_data
		WHERE steps > 0 AND datetime(timestamp) >= datetime(?) AND datetime(timestamp) < datetime(?)
		ORDER BY datetime(timestamp) ASC`, startStr, endStr); err == nil {
		for rows.Next() {
			var tsStr string
			var st float64
			if scanErr := rows.Scan(&tsStr, &st); scanErr == nil && st > 0 {
				if ts, pErr := parseFlexibleTimestamp(tsStr); pErr == nil {
					activities = append(activities, activityEntry{ts: ts.UTC(), steps: st})
				}
			}
		}
		rows.Close()
	}

	siteChanges := queryReportSiteChanges(conn, endStr, loc)
	siteTimes := make([]time.Time, 0, len(siteChanges))
	for _, sc := range siteChanges {
		siteTimes = append(siteTimes, sc.ts.UTC())
	}
	sensorTimes := querySensorChangeTimesFromConn(conn, endUTC)
	medDoses, _ := fetchMedicationDosesFromConn(conn, startUTC.Add(-48*time.Hour), endUTC.Add(5*time.Minute))

	// Anchor simulation start to the earliest event in [startUTC, endUTC).
	firstObs := bgs[warmObsIdx]
	simStart := firstObs.ts.UTC()
	if len(meals) > 0 && meals[0].ts.Before(simStart) {
		simStart = meals[0].ts
	}
	for _, b := range rawBoluses {
		if !b.ts.Before(startUTC) && b.ts.Before(simStart) {
			simStart = b.ts.UTC()
			break
		}
	}
	simStart = simStart.Truncate(5 * time.Minute)
	numSteps := int(math.Ceil(endUTC.Sub(simStart).Minutes() / 5.0))
	if numSteps < 2 {
		resp.DataMode = dataMode
		resp.CGMCoveragePct = cgmCoveragePct
		resp.SparseData = true
		return resp, nil, nil
	}

	var sleepSessions []SleepSession
	if !cfg.DisableFOTF {
		sleepSessions = QuerySleepSessionsForReplay(conn, simStart, endUTC)
	}

	steps := make([]mpc.TimeStep, numSteps)
	lastMealTime := fetchLastMealBeforeFromConn(conn, simStart)
	mealPtr := 0
	for mealPtr < len(meals) && meals[mealPtr].ts.Before(simStart) {
		if meals[mealPtr].carbs > 0 {
			lastMealTime = meals[mealPtr].ts
		}
		mealPtr++
	}
	actPtr := 0
	for actPtr < len(activities) && activities[actPtr].ts.Before(simStart) {
		actPtr++
	}

	alcoholTags, _ := ReadContextTagsRange(context.Background(), conn, simStart, endUTC, "alcohol")

	for i := 0; i < numSteps; i++ {
		t := simStart.Add(time.Duration(i*5) * time.Minute)
		tEnd := t.Add(5 * time.Minute)
		localT := t.In(loc)
		hr := float64(localT.Hour()) + float64(localT.Minute())/60.0

		var sumCarbs, sumFat, sumProt, sumSugar, sumFiber, sumCaff, sumAlc, giNum float64
		for mealPtr < len(meals) && meals[mealPtr].ts.Before(tEnd) {
			m := meals[mealPtr]
			sumCarbs += m.carbs
			sumFat += m.fat
			sumProt += m.protein
			sumSugar += m.su
			sumFiber += m.fi
			sumCaff += m.cf
			sumAlc += m.alc
			if m.carbs > 0 && m.gi > 0 {
				giNum += m.carbs * m.gi
			}
			if m.carbs > 0 {
				lastMealTime = m.ts
			}
			mealPtr++
		}
		var weightedGI float64
		if sumCarbs > 0 {
			weightedGI = giNum / sumCarbs
		}
		tsm := t.Sub(lastMealTime).Minutes()
		if tsm < 0 {
			tsm = 0
		}

		var stepSum float64
		for actPtr < len(activities) && activities[actPtr].ts.Before(tEnd) {
			stepSum += activities[actPtr].steps
			actPtr++
		}

		tsStep := mpc.TimeStep{
			Timestamp:            t.Format(time.RFC3339),
			CarbsG:               sumCarbs,
			FatG:                 sumFat,
			ProteinG:             sumProt,
			SugarsG:              sumSugar,
			FiberG:               sumFiber,
			CaffeineMg:           sumCaff,
			AlcoholGrams:         sumAlc,
			AlcoholContextActive: isContextTagActiveAt(t, alcoholTags),
			GlycemicIndex:        weightedGI,
			BasalRateUHr:         basalRateAt(tEnd),
			TimeSin:              math.Sin(2.0 * math.Pi * hr / 24.0),
			TimeCos:              math.Cos(2.0 * math.Pi * hr / 24.0),
			TimeSinceMeal:        tsm,
			StepRate:             stepSum / 5.0,
		}
		if !cfg.DisableFOTF {
			if wakeTS := ResolveDailyWakeTimeFromSessions(sleepSessions, t, loc); wakeTS != nil {
				tsStep.HasWakeTime = true
				tsStep.MinutesSinceWake = t.Sub(*wakeTS).Minutes()
			}
		}
		steps[i] = tsStep
	}

	// Populate discrete boluses (deduplicated) and extended square waves.
	for _, b := range rawBoluses {
		if b.durationMin > 0 || b.ts.Before(simStart) || !b.ts.Before(endUTC) {
			continue
		}
		idx := int(b.ts.Sub(simStart).Minutes() / 5.0)
		if idx >= 0 && idx < numSteps {
			steps[idx].ActiveInsulin += b.units
		}
	}
	steps = spreadMealMacros(DeduplicateBolusesInHistory(steps))
	applyExtendedBolusesToHistoryUntil(conn, simStart, steps, endUTC)

	weight := getPatientWeightKgFromConn(conn)
	champParams := fetchChampionParamsFromConn(conn)
	firstSrc := normalizeBacktestBGSource(firstObs.source, "cgm")
	enkf := filter.NewEnKF(weight, steps[0].BasalRateUHr, steps[0].TimeSinceMeal, firstObs.value, champParams, filter.AutoBasalEnabled(ActiveDevicesAt(simStart).Pump.SupportsAutoBasal, firstSrc))
	{
		uSettings := getUserSettingsFromConn(conn)
		enkf.SetAutoBasalConfig(ComputeRollingAdaptiveBasalUHrAt(conn, simStart, steps[0].BasalRateUHr), uSettings.MaxAutoBasalRate, uSettings.TargetBG)
	}
	if !simStart.IsZero() {
		enkf.SetTrailing72hBG(QueryTrailingMeanBG(conn, simStart, 72*time.Hour, 12))
	}
	if cfg.UseCustomForcing {
		for _, sm := range enkf.Models {
			sm.SetDawnAndFOTF(cfg.ADawn, cfg.AFotf)
			sm.SetFOTFPeripheralIR(cfg.AFotfIR)
		}
	}
	if cfg.UseCustomSympGain {
		for _, sm := range enkf.Models {
			sm.SetSympGain(cfg.SympGain)
		}
	}
	if !cfg.DisableCaffeine {
		for _, rm := range allMeals {
			if rm.cf <= 0 || !rm.ts.Before(simStart) {
				continue
			}
			elapsedMin := simStart.Sub(rm.ts).Minutes()
			if elapsedMin >= 0 && elapsedMin <= stubbington.CaffeineWindowMin {
				enkf.AddCaffeineDoseAtOffset(elapsedMin, rm.cf)
			}
		}
	}
	for _, rm := range allMeals {
		if rm.alc <= 0 || !rm.ts.Before(simStart) {
			continue
		}
		elapsedMin := simStart.Sub(rm.ts).Minutes()
		if elapsedMin >= 0 && elapsedMin <= stubbington.AlcoholWindowMin {
			enkf.AddAlcoholDoseAtOffset(elapsedMin, rm.alc)
		}
	}

	optMeds := make([]optimizer.MedicationDose, 0, len(medDoses))
	for _, md := range medDoses {
		optMeds = append(optMeds, optimizer.MedicationDose{
			ID:         md.ID,
			Timestamp:  md.Timestamp,
			Medication: md.Medication,
			DoseMg:     md.DoseMg,
			Notes:      md.Notes,
		})
	}
	for _, sm := range enkf.Models {
		if len(optMeds) > 0 {
			optimizer.PreseedStimulantPKState(sm, simStart, optMeds)
		}
	}
	medIdx := 0
	for medIdx < len(optMeds) {
		if dt, err := parseFlexibleTimestamp(optMeds[medIdx].Timestamp); err != nil || dt.Before(simStart) {
			medIdx++
			continue
		}
		break
	}

	siteResetApplied := make([]bool, len(exclusions))
	siteChangeIdx := 0
	for siteChangeIdx < len(siteTimes) && !siteTimes[siteChangeIdx].After(simStart) {
		siteChangeIdx++
	}
	bgPtr := 0
	for bgPtr < len(bgs) && bgs[bgPtr].ts.Before(simStart) {
		bgPtr++
	}

	warmObsTime := firstObs.ts.UTC()
	var residualPts []EnKFResidualPoint
	excludedCount := 0
	var hrGuard stubbington.HRSpikeGuard

	for i := 0; i < numSteps; i++ {
		t := simStart.Add(time.Duration(i*5) * time.Minute)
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

		activityLevel := hrGuard.EffectiveActivityLevel(steps[i].StepRate, steps[i].HeartRateBPM, steps[i].RestingHRBPM)
		enkf.PredictStep(steps[i], t.In(loc), activityLevel)

		for bgPtr < len(bgs) && bgs[bgPtr].ts.Before(tEnd) {
			obs := bgs[bgPtr]
			bgPtr++
			obsTS := obs.ts.UTC()
			src := normalizeBacktestBGSource(obs.source, "cgm")
			censoredHigh := isCensoredHigh(obs.source)
			badCGM := isCGM(src) && IsTimestampExcludedByReasons(obsTS, exclusions, "bad_sensor")
			excluded := badCGM || IsTimestampExcludedByReasons(obsTS, exclusions, "site_leak", "occlusion")

			var diag filter.ObservationDiagnostics
			if !badCGM {
				diag = enkf.AssimilateObservationWithContext(obs.value, src, filter.ObservationContext{
					ObsTime: obsTS,
					Meta:    sensorMetaFor(src, ActiveDevicesAt(obsTS)),
				})
			}

			// Score strictly out-of-sample readings after the warm-start observation.
			if obsTS.After(warmObsTime) && !censoredHigh {
				if excluded {
					excludedCount++
				} else if !math.IsNaN(diag.PriorMean) && !math.IsInf(diag.PriorMean, 0) {
					residualPts = append(residualPts, EnKFResidualPoint{
						Timestamp: obsTS,
						Source:    src,
						Residual:  diag.ObsBG - diag.PriorMean,
					})
				}
			}
		}

		if siteChangeIdx < len(siteTimes) {
			upTo := tEnd
			if endUTC.Before(upTo) {
				upTo = endUTC
			}
			advanceSiteChangesUpTo(enkf, siteTimes, &siteChangeIdx, upTo)
		}

		if len(exclusions) > 0 {
			for j, w := range exclusions {
				if siteResetApplied[j] || (w.Reason != "site_leak" && w.Reason != "occlusion") {
					continue
				}
				if !w.EndTS.Before(simStart) && !w.EndTS.After(endUTC) && !w.EndTS.After(tEnd) {
					enkf.ResetSubcutaneousDepot()
					siteResetApplied[j] = true
				}
			}
		}
	}

	agg := AggregateEnKFResiduals(residualPts, cleanBoluses, siteTimes, loc, days, startUTC, endUTC)
	agg.ExcludedCount = excludedCount
	agg.CGMCoveragePct = cgmCoveragePct
	agg.DataMode = dataMode
	agg.SparseData = dataMode != "cgm" || cgmCoveragePct < 50.0 || agg.TotalObservations < residualLowSampleThreshold
	return agg, residualPts, nil
}

func classifyResidualDataMode(cgmCount, fsCount int, cgmCoveragePct float64) string {
	switch {
	case cgmCount == 0 && fsCount == 0:
		return "empty"
	case cgmCount == 0:
		return "fingerstick"
	case fsCount == 0 || cgmCoveragePct >= 50.0:
		return "cgm"
	default:
		return "hybrid"
	}
}
