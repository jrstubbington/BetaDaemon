package main

import (
	"database/sql"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"log"
	"math"
	"os"
	"os/exec"
	"sort"
	"strconv"
	"strings"
	"time"

	"betadaemon/core/filter"
	"betadaemon/core/model"
	"betadaemon/core/model/stubbington"
	"betadaemon/core/mpc"
	"betadaemon/core/optimizer"
	"betadaemon/core/solver"
)

const (
	stimEvalCalibStartDate = "2026-05-22"
	stimEvalCalibEndDate   = "2026-05-26" // exclusive -> 2026-05-22..2026-05-25
	defaultClinicalICR     = 10.0
)

type CleanBucket struct {
	Time           time.Time // In target local timezone
	Step           mpc.TimeStep
	HasBG          bool
	HasMeal        bool
	HasBolus       bool
	RawCarbsG      float64
	RawBolusU      float64
	DedupBolusU    float64
	SiteAgeHours   float64
	SensorAgeHours float64
}

type DayHygieneRecord struct {
	Date            string  `json:"date"`
	Included        bool    `json:"included"`
	Reason          string  `json:"reason"`
	Stratum         string  `json:"stratum"`
	InCalibBlock    bool    `json:"in_calib_block"`
	DayCGMCount     int     `json:"day_cgm_count"`
	EveningCGMCount int     `json:"evening_cgm_count"`
	HasBurnInAnchor bool    `json:"has_burn_in_anchor"`
	HasEvAnchor     bool    `json:"has_evening_anchor"`
	DailyCarbsG     float64 `json:"daily_carbs_g"`
	DailyRawBolusU  float64 `json:"daily_raw_bolus_u"`
	DailyDedupBolU  float64 `json:"daily_dedup_bolus_u"`
	ImpliedRatioGU  float64 `json:"implied_ratio_g_per_u"`
	StimulantDoseMg float64 `json:"stimulant_dose_mg"`
	StimulantTime   string  `json:"stimulant_time,omitempty"`
}

type CalibratedModelSummary struct {
	ModelName        string    `json:"model_name"`
	GSymp            float64   `json:"g_symp"`
	GWithdraw        float64   `json:"g_withdraw,omitempty"`
	SympNHGUInhib    float64   `json:"symp_nhgu_inhib,omitempty"`
	Active4          []float64 `json:"active4"` // ISM, GER, EGP, Ktr
	TrainRMSE        float64   `json:"train_rmse"`
	TrainMAPObj      float64   `json:"train_map_objective"`
	TrainObsCount    int       `json:"train_obs_count"`
	EmergentCF       float64   `json:"emergent_cf,omitempty"`
	EmergentICR      float64   `json:"emergent_icr,omitempty"`
	PeakActionMin    int       `json:"peak_action_min,omitempty"`
}

type GSympSweepRow struct {
	GSymp         float64   `json:"g_symp"`
	Active4       []float64 `json:"active4"`
	TrainRMSE     float64   `json:"train_rmse"`
	TrainMAPObj   float64   `json:"train_map_objective"`
	TrainObsCount int       `json:"train_obs_count"`
}

type AggregateModelMetrics struct {
	ModelName       string  `json:"model_name"`
	NumDays         int     `json:"num_days"`
	NumPoints       int     `json:"num_points"`
	PooledRMSE      float64 `json:"pooled_rmse"`
	MeanDayRMSE     float64 `json:"mean_day_rmse"`
	MedianDayRMSE   float64 `json:"median_day_rmse"`
	MAE             float64 `json:"mae"`
	Bias            float64 `json:"bias"` // Pred - Actual
	MARDPct         float64 `json:"mard_pct"`
	RMSE2h          float64 `json:"rmse_2h"`
	RMSE4h          float64 `json:"rmse_4h"`
	RMSE6h          float64 `json:"rmse_6h"`
	Bias2h          float64 `json:"bias_2h"`
	Bias4h          float64 `json:"bias_4h"`
	Bias6h          float64 `json:"bias_6h"`
	ClarkeZoneAPct  float64 `json:"clarke_zone_a_pct"`
	ClarkeZoneABPct float64 `json:"clarke_zone_ab_pct"`
	ClarkeZoneCPct  float64 `json:"clarke_zone_c_pct"`
	ClarkeZoneDPct  float64 `json:"clarke_zone_d_pct"`
	ClarkeZoneEPct  float64 `json:"clarke_zone_e_pct"`
	ActualTBR70Pct  float64 `json:"actual_tbr_70_pct"`
	PredTBR70Pct    float64 `json:"pred_tbr_70_pct"`
	PointHypoSens   float64 `json:"point_hypo_sens_pct"`
	PointHypoSpec   float64 `json:"point_hypo_spec_pct"`
	EventActualHypo int     `json:"event_actual_hypo_days"`
	EventTP         int     `json:"event_tp"`
	EventFN         int     `json:"event_fn"`
	EventFP         int     `json:"event_fp"`
	EventTN         int     `json:"event_tn"`
	EventSensPct    float64 `json:"event_sens_pct"`
	EventSpecPct    float64 `json:"event_spec_pct"`
}

type StratumSummary struct {
	Stratum          string                  `json:"stratum"`
	NumDays          int                     `json:"num_days"`
	ActualHypoDays   int                     `json:"actual_hypo_days"`
	Models           []AggregateModelMetrics `json:"models"`
	PairedStimVsOff  *PairedDeltaStats       `json:"paired_asid_on_vs_off,omitempty"`
	PairedStimVsDM   *PairedDeltaStats       `json:"paired_asid_on_vs_dm,omitempty"`
	PairedHybridVsOn *PairedDeltaStats       `json:"paired_hybrid_vs_asid_on,omitempty"`
}

type PairedDeltaStats struct {
	Comparison     string  `json:"comparison"`
	NumDays        int     `json:"num_days"`
	MeanDeltaRMSE  float64 `json:"mean_delta_rmse"`  // A - B (negative = A better)
	MeanDeltaBias  float64 `json:"mean_delta_bias"`  // A - B
	MeanDeltaAbsB  float64 `json:"mean_delta_abs_bias"`
	PairedTStat    float64 `json:"paired_t_stat_rmse"`
	PairedPVal     float64 `json:"paired_p_val_rmse"`
	WilcoxonPVal   float64 `json:"wilcoxon_p_val_rmse"`
	NumImproved    int     `json:"num_improved_rmse"`
}

type DayEvalResult struct {
	Date            string  `json:"date"`
	Stratum         string  `json:"stratum"`
	InCalibBlock    bool    `json:"in_calib_block"`
	StimulantDoseMg float64 `json:"stimulant_dose_mg"`
	StimulantHour   float64 `json:"stimulant_hour"`
	AnchorBG        float64 `json:"anchor_bg"`
	ActualMinBG     float64 `json:"actual_min_bg"`
	ActualMeanBG    float64 `json:"actual_mean_bg"`
	ActualEndBG     float64 `json:"actual_end_bg"`
	ActualTBR70Pts  int     `json:"actual_tbr70_pts"`
	NumEvPts        int     `json:"num_evening_pts"`
	MeanEvSigma     float64 `json:"mean_evening_sigma"`
	EndEvSigma      float64 `json:"end_evening_sigma"`

	DM_RMSE      float64 `json:"dm_rmse"`
	DM_MAE       float64 `json:"dm_mae"`
	DM_Bias      float64 `json:"dm_bias"`
	DM_ClarkeA   float64 `json:"dm_clarke_a_pct"`
	DM_MinBG     float64 `json:"dm_min_bg"`
	DM_TBR70Pts  int     `json:"dm_tbr70_pts"`

	Off_RMSE     float64 `json:"asid_off_rmse"`
	Off_MAE      float64 `json:"asid_off_mae"`
	Off_Bias     float64 `json:"asid_off_bias"`
	Off_ClarkeA  float64 `json:"asid_off_clarke_a_pct"`
	Off_MinBG    float64 `json:"asid_off_min_bg"`
	Off_TBR70Pts int     `json:"asid_off_tbr70_pts"`

	On_RMSE      float64 `json:"asid_on_rmse"`
	On_MAE       float64 `json:"asid_on_mae"`
	On_Bias      float64 `json:"asid_on_bias"`
	On_ClarkeA   float64 `json:"asid_on_clarke_a_pct"`
	On_MinBG     float64 `json:"asid_on_min_bg"`
	On_TBR70Pts  int     `json:"asid_on_tbr70_pts"`

	EnKF_RMSE      float64 `json:"enkf_on_rmse"`
	EnKF_Bias      float64 `json:"enkf_on_bias"`
	EnKF_ClarkeA   float64 `json:"enkf_on_clarke_a_pct"`
	EnKF_P10MinBG  float64 `json:"enkf_on_p10_min_bg"`
	EnKF_P10HypoPt int     `json:"enkf_on_p10_below70_pts"`

	Hybrid_RMSE     float64 `json:"hybrid_lstm_rmse,omitempty"`
	Hybrid_MAE      float64 `json:"hybrid_lstm_mae,omitempty"`
	Hybrid_Bias     float64 `json:"hybrid_lstm_bias,omitempty"`
	Hybrid_ClarkeA  float64 `json:"hybrid_lstm_clarke_a_pct,omitempty"`
	Hybrid_MinBG    float64 `json:"hybrid_lstm_min_bg,omitempty"`
	Hybrid_TBR70Pts int     `json:"hybrid_lstm_tbr70_pts,omitempty"`

	Trace *EveningTrace `json:"trace,omitempty"`
}

type EveningTrace struct {
	HoursAfter18 []float64  `json:"hours_after_18"`
	LocalClockHr []float64  `json:"local_clock_hr"`
	ActualBG     []*float64 `json:"actual_bg"`
	DM_Pred      []float64  `json:"dm_pred"`
	Off_Pred     []float64  `json:"asid_off_pred"`
	On_Pred      []float64  `json:"asid_on_pred"`
	Hybrid_Pred  []float64  `json:"hybrid_lstm_pred,omitempty"`
	LSTM_Resid   []float64  `json:"lstm_resid,omitempty"`
	EnKF_Mean    []float64  `json:"enkf_on_mean"`
	EnKF_P10     []float64  `json:"enkf_on_p10"`
	EnKF_P90     []float64  `json:"enkf_on_p90"`
	Sigma        []float64  `json:"sigma"`
	SympEGPBoost []float64  `json:"symp_egp_boost"`
	Glycogen     []float64  `json:"glycogen,omitempty"`
}

type ReferencePKPoint struct {
	HoursPostDose float64 `json:"hours_post_dose"`
	ClockHour     float64 `json:"clock_hour"`
	SympGutIR     float64 `json:"symp_gut_ir_mg"`
	SympGutXR     float64 `json:"symp_gut_xr_mg"`
	SympPlasma    float64 `json:"symp_plasma_mg"`
	Sigma         float64 `json:"sigma"`
	SympEGPBoost  float64 `json:"symp_egp_boost"`
}

type StimulantEvalReport struct {
	GeneratedAt        string                           `json:"generated_at"`
	Timezone           string                           `json:"timezone"`
	WeightKg           float64                          `json:"weight_kg"`
	ClinicalICR        float64                          `json:"clinical_icr"`
	CalibWindow        string                           `json:"calibration_window"`
	CalibDates         []string                         `json:"calib_dates,omitempty"`
	FirstMedDate       string                           `json:"first_med_date"`
	LastMedDate        string                           `json:"last_med_date"`
	TotalMedDoses      int                              `json:"total_med_doses"`
	BolusDedupRemoved  int                              `json:"bolus_dedup_removed"`
	HygieneRules       map[string]interface{}           `json:"hygiene_rules"`
	CandidateDays      int                              `json:"candidate_days"`
	IncludedDays       int                              `json:"included_days"`
	ExcludedDays       int                              `json:"excluded_days"`
	DayHygiene         []DayHygieneRecord               `json:"day_hygiene"`
	Calibrations       []CalibratedModelSummary         `json:"calibrations"`
	Joint5DCalibration *CalibratedModelSummary          `json:"joint_5d_calibration,omitempty"`
	Identifiability    *optimizer.IdentifiabilityReport `json:"identifiability,omitempty"`
	GSympSweep         []GSympSweepRow                  `json:"g_symp_sweep"`
	SelectedGSymp      float64                          `json:"selected_g_symp"`
	Strata             []StratumSummary                 `json:"strata"`
	DailyResults       []DayEvalResult                  `json:"daily_results"`
	ReferencePKCurve   []ReferencePKPoint               `json:"reference_pk_curve"`
}

type rawPointSample struct {
	Pred    float64
	Actual  float64
	P10     float64
	StepIdx int // 1..72
	DayIdx  int
}

func exactClarkeZone(pred, ref float64) byte {
	if pred < 0 {
		return 'E'
	}
	// Zone A: both <= 70 or within +/-20% of ref
	if (ref <= 70.0 && pred <= 70.0) || (pred <= 1.2*ref && pred >= 0.8*ref) {
		return 'A'
	}
	// Zone E: opposite treatment extremes
	if (ref >= 180.0 && pred <= 70.0) || (ref <= 70.0 && pred >= 180.0) {
		return 'E'
	}
	// Zone C: unnecessary treatment triangles
	if (ref >= 70.0 && ref <= 290.0 && pred >= ref+110.0) ||
		(ref >= 130.0 && ref <= 180.0 && pred <= (7.0/5.0)*ref-182.0) {
		return 'C'
	}
	// Zone D: dangerous failure to detect
	if (ref >= 240.0 && pred >= 70.0 && pred <= 180.0) ||
		(ref <= 175.0/3.0 && pred >= 70.0 && pred <= 180.0) ||
		(ref > 175.0/3.0 && ref < 70.0 && pred > 1.2*ref && pred <= 180.0) {
		return 'D'
	}
	return 'B'
}

func computeSympOutputs(m *stubbington.StubbingtonModel) (sigma, boost float64) {
	endo := m.Endocrine.GetCurrentOutputs(m.State)
	return endo.SympTone, endo.SympEGPBoost
}

func loadPatientProfile(db *sql.DB) (weightKg, icr float64) {
	weightKg = 81.87
	icr = defaultClinicalICR
	var w, c float64
	err := db.QueryRow(`SELECT weight_kg, icr FROM patient_profile LIMIT 1`).Scan(&w, &c)
	if err == nil {
		if w > 30 && w < 250 {
			weightKg = w
		}
		if c > 1 && c < 60 {
			icr = c
		}
	}
	return weightKg, icr
}

func loadAllMedDoses(db *sql.DB) ([]MedDose, error) {
	rows, err := db.Query(`SELECT timestamp, medication, dose_mg FROM medication_doses ORDER BY datetime(timestamp) ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var meds []MedDose
	for rows.Next() {
		var tsStr, medName string
		var doseMg float64
		if err := rows.Scan(&tsStr, &medName, &doseMg); err == nil && doseMg > 0 {
			if t, err := parseFlexibleTime(tsStr); err == nil {
				meds = append(meds, MedDose{
					Timestamp: t.UTC(),
					IsXR:      strings.Contains(strings.ToLower(medName), "xr"),
					DoseMg:    doseMg,
				})
			}
		}
	}
	sort.Slice(meds, func(i, j int) bool { return meds[i].Timestamp.Before(meds[j].Timestamp) })
	return meds, nil
}

func loadCandidateLocalDates(db *sql.DB, loc *time.Location) ([]string, error) {
	rows, err := db.Query(`SELECT DISTINCT timestamp FROM bg_readings WHERE value_mgdl > 0`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	dateSet := map[string]bool{}
	for rows.Next() {
		var tsStr string
		if err := rows.Scan(&tsStr); err == nil {
			if t, err := parseFlexibleTime(tsStr); err == nil {
				dateSet[t.In(loc).Format("2006-01-02")] = true
			}
		}
	}
	var dates []string
	for d := range dateSet {
		dates = append(dates, d)
	}
	sort.Strings(dates)
	return dates, nil
}

// loadCleanSpan loads deduplicated 5-min timeline buckets spanning [spanStart, spanEnd).
func loadCleanSpan(db *sql.DB, spanStart, spanEnd time.Time, loc *time.Location) ([]CleanBucket, int, error) {
	numBuckets := int(spanEnd.Sub(spanStart).Minutes() / 5)
	buckets := make([]CleanBucket, numBuckets)
	for i := 0; i < numBuckets; i++ {
		tLocal := spanStart.Add(time.Duration(i*5) * time.Minute).In(loc)
		hour := float64(tLocal.Hour()) + float64(tLocal.Minute())/60.0
		buckets[i] = CleanBucket{
			Time: tLocal,
			Step: mpc.TimeStep{
				Timestamp: tLocal.Format(time.RFC3339),
				TimeSin:   math.Sin(2.0 * math.Pi * hour / 24.0),
				TimeCos:   math.Cos(2.0 * math.Pi * hour / 24.0),
				BGSource:  "cgm",
			},
		}
	}

	idxOf := func(t time.Time) int {
		if t.Before(spanStart) || !t.Before(spanEnd) {
			return -1
		}
		return int(t.Sub(spanStart).Minutes() / 5.0)
	}

	startUTC := spanStart.UTC().Format("2006-01-02 15:04:05")
	endUTC := spanEnd.UTC().Format("2006-01-02 15:04:05")

	// 1. BG readings
	bgSum := make([]float64, numBuckets)
	bgCnt := make([]int, numBuckets)
	rows, err := db.Query(`SELECT timestamp, value_mgdl FROM bg_readings WHERE value_mgdl > 0 AND datetime(timestamp) >= datetime(?) AND datetime(timestamp) < datetime(?) ORDER BY datetime(timestamp) ASC`, startUTC, endUTC)
	if err != nil {
		return nil, 0, err
	}
	for rows.Next() {
		var tsStr string
		var val float64
		if err := rows.Scan(&tsStr, &val); err == nil && val > 0 {
			if t, err := parseFlexibleTime(tsStr); err == nil {
				if idx := idxOf(t); idx >= 0 {
					bgSum[idx] += val
					bgCnt[idx]++
				}
			}
		}
	}
	rows.Close()
	for i := range buckets {
		if bgCnt[i] > 0 {
			buckets[i].HasBG = true
			buckets[i].Step.HasBG = true
			buckets[i].Step.BGError = bgSum[i] / float64(bgCnt[i])
		} else {
			buckets[i].Step.BGSource = ""
		}
	}

	// 2. Basal rates
	type basalEntry struct {
		t    time.Time
		rate float64
	}
	var basals []basalEntry
	rows, err = db.Query(`SELECT timestamp, rate_u_hr FROM basal_rates WHERE datetime(timestamp) < datetime(?) ORDER BY datetime(timestamp) ASC`, endUTC)
	if err != nil {
		return nil, 0, err
	}
	for rows.Next() {
		var tsStr string
		var rate float64
		if err := rows.Scan(&tsStr, &rate); err == nil && rate > 0 {
			if t, err := parseFlexibleTime(tsStr); err == nil {
				basals = append(basals, basalEntry{t: t, rate: rate})
			}
		}
	}
	rows.Close()
	bPtr := 0
	currBasal := 1.125
	for i := range buckets {
		bucketEnd := buckets[i].Time.Add(5 * time.Minute)
		for bPtr < len(basals) && !basals[bPtr].t.After(bucketEnd) {
			currBasal = basals[bPtr].rate
			bPtr++
		}
		buckets[i].Step.BasalRateUHr = currBasal
	}

	// 3. Insulin boluses (exact sync-duplicate deduplication matching history.go)
	rows, err = db.Query(`SELECT timestamp, units FROM insulin_doses WHERE units > 0 AND LOWER(COALESCE(type,'')) != 'basal' AND datetime(timestamp) >= datetime(?) AND datetime(timestamp) < datetime(?) ORDER BY datetime(timestamp) ASC`, startUTC, endUTC)
	if err != nil {
		return nil, 0, err
	}
	var prevTS time.Time
	var prevU float64
	hasPrev := false
	dedupRemoved := 0
	for rows.Next() {
		var tsStr string
		var u float64
		if err := rows.Scan(&tsStr, &u); err != nil || u <= 0 {
			continue
		}
		t, err := parseFlexibleTime(tsStr)
		if err != nil {
			continue
		}
		idx := idxOf(t)
		if idx >= 0 {
			buckets[idx].RawBolusU += u
		}
		if hasPrev && t.Sub(prevTS) <= 5*time.Minute && math.Abs(u-prevU) <= 0.15 {
			dedupRemoved++
			continue
		}
		if idx >= 0 {
			buckets[idx].Step.ActiveInsulin += u
			buckets[idx].DedupBolusU += u
			buckets[idx].HasBolus = true
		}
		prevTS = t
		prevU = u
		hasPrev = true
	}
	rows.Close()

	// 4. Meals (include prior 12h for TimeSinceMeal initialization)
	type rawMeal struct {
		carbs, fat, protein, sugar, fiber, giWeighted float64
	}
	rawMeals := make([]rawMeal, numBuckets)
	mealStartUTC := spanStart.Add(-12 * time.Hour).UTC().Format("2006-01-02 15:04:05")
	lastMealTime := spanStart.Add(-12 * time.Hour)
	rows, err = db.Query(`SELECT timestamp, carbs_g, fat_g, protein_g, sugar_g, fiber_g, glycemic_index FROM meals WHERE datetime(timestamp) >= datetime(?) AND datetime(timestamp) < datetime(?) ORDER BY datetime(timestamp) ASC`, mealStartUTC, endUTC)
	if err != nil {
		return nil, 0, err
	}
	for rows.Next() {
		var tsStr string
		var c, f, p, su, fi, gi float64
		if err := rows.Scan(&tsStr, &c, &f, &p, &su, &fi, &gi); err == nil {
			if t, err := parseFlexibleTime(tsStr); err == nil {
				if t.Before(spanStart) {
					if c > 0 && t.After(lastMealTime) {
						lastMealTime = t
					}
					continue
				}
				if idx := idxOf(t); idx >= 0 {
					rawMeals[idx].carbs += c
					rawMeals[idx].fat += f
					rawMeals[idx].protein += p
					rawMeals[idx].sugar += su
					rawMeals[idx].fiber += fi
					rawMeals[idx].giWeighted += c * gi
					buckets[idx].RawCarbsG += c
					if c > 0 {
						buckets[idx].HasMeal = true
					}
				}
			}
		}
	}
	rows.Close()

	for i := range buckets {
		if rawMeals[i].carbs > 0 {
			lastMealTime = buckets[i].Time
			buckets[i].Step.GlycemicIndex = rawMeals[i].giWeighted / rawMeals[i].carbs
		}
		tsm := buckets[i].Time.Sub(lastMealTime).Minutes()
		if tsm < 0 {
			tsm = 0
		}
		buckets[i].Step.TimeSinceMeal = tsm

		totalMass := rawMeals[i].carbs + rawMeals[i].fat + rawMeals[i].protein + rawMeals[i].fiber
		if totalMass > 0 {
			durMin := int(math.Max(1.0, math.Ceil(totalMass/22.0)))
			steps := int(math.Ceil(float64(durMin) / 5.0))
			if steps < 1 {
				steps = 1
			}
			for j := 0; j < steps && i+j < numBuckets; j++ {
				buckets[i+j].Step.CarbsG += rawMeals[i].carbs / float64(steps)
				buckets[i+j].Step.FatG += rawMeals[i].fat / float64(steps)
				buckets[i+j].Step.ProteinG += rawMeals[i].protein / float64(steps)
				buckets[i+j].Step.SugarsG += rawMeals[i].sugar / float64(steps)
				buckets[i+j].Step.FiberG += rawMeals[i].fiber / float64(steps)
				if buckets[i+j].Step.GlycemicIndex == 0 && rawMeals[i].carbs > 0 {
					buckets[i+j].Step.GlycemicIndex = rawMeals[i].giWeighted / rawMeals[i].carbs
				}
			}
		}
	}

	// 5. Activity steps
	rows, err = db.Query(`SELECT timestamp, steps FROM activity_data WHERE datetime(timestamp) >= datetime(?) AND datetime(timestamp) < datetime(?) ORDER BY datetime(timestamp) ASC`, startUTC, endUTC)
	if err == nil {
		for rows.Next() {
			var tsStr string
			var steps float64
			if err := rows.Scan(&tsStr, &steps); err == nil && steps > 0 {
				if t, err := parseFlexibleTime(tsStr); err == nil {
					if idx := idxOf(t); idx >= 0 {
						buckets[idx].Step.StepRate += steps / 5.0
					}
				}
			}
		}
		rows.Close()
	}

	// 6. Site and sensor age
	loadChanges := func(table string) []time.Time {
		var out []time.Time
		r, err := db.Query(fmt.Sprintf(`SELECT timestamp FROM %s ORDER BY datetime(timestamp) ASC`, table))
		if err != nil {
			return out
		}
		defer r.Close()
		for r.Next() {
			var s string
			if err := r.Scan(&s); err == nil {
				if t, err := parseFlexibleTime(s); err == nil {
					out = append(out, t)
				}
			}
		}
		sort.Slice(out, func(i, j int) bool { return out[i].Before(out[j]) })
		return out
	}
	siteChanges := loadChanges("site_changes")
	sensorChanges := loadChanges("sensor_changes")
	for i := range buckets {
		t := buckets[i].Time
		for j := len(siteChanges) - 1; j >= 0; j-- {
			if !siteChanges[j].After(t) {
				buckets[i].SiteAgeHours = t.Sub(siteChanges[j]).Hours()
				break
			}
		}
		for j := len(sensorChanges) - 1; j >= 0; j-- {
			if !sensorChanges[j].After(t) {
				buckets[i].SensorAgeHours = t.Sub(sensorChanges[j]).Hours()
				break
			}
		}
	}

	return buckets, dedupRemoved, nil
}

func stepCleanBucket(m solver.Model, b CleanBucket, meds []MedDose, medIdx *int, injectMeds bool, loc *time.Location, scratch *solver.ScratchBuffer) {
	if b.Step.BasalRateUHr > 0 {
		m.SetBasalRate(b.Step.BasalRateUHr)
	}
	m.SetTimeSinceMeal(b.Step.TimeSinceMeal)
	localT := b.Time.In(loc)
	m.SetWallClockHour(float64(localT.Hour()) + float64(localT.Minute())/60.0)

	if sm, ok := m.(*stubbington.StubbingtonModel); ok {
		sm.SiteAgeHours = b.SiteAgeHours
		sm.SensorAgeHours = b.SensorAgeHours
	}

	if injectMeds && medIdx != nil {
		if mm, ok := m.(solver.MetabolicModel); ok {
			bucketEnd := b.Time.Add(5 * time.Minute)
			for *medIdx < len(meds) && meds[*medIdx].Timestamp.Before(bucketEnd) {
				if !meds[*medIdx].Timestamp.Before(b.Time) {
					mm.AddStimulantDose(meds[*medIdx].DoseMg, meds[*medIdx].IsXR)
				}
				*medIdx++
			}
		}
	}

	act := b.Step.StepRate / 120.0
	if act > 1.0 {
		act = 1.0
	}
	m.SetActivityLevel(act)

	if b.Step.CarbsG > 0 || b.Step.FatG > 0 || b.Step.ProteinG > 0 {
		m.AddMeal(b.Step.CarbsG, b.Step.SugarsG, b.Step.FatG, b.Step.ProteinG, b.Step.FiberG, b.Step.GlycemicIndex)
	}
	if b.Step.ActiveInsulin > 0 {
		m.AddInsulin(b.Step.ActiveInsulin)
	}

	if fm, ok := m.(interface{ EquationsInto(float64, []float64, []float64) }); ok {
		for t := 0.0; t < 5.0; t += 1.0 {
			next := solver.IntegrateFast(t, m.GetStateVector(), 1.0, fm.EquationsInto, scratch)
			m.SetStateVector(next)
		}
	} else {
		for t := 0.0; t < 5.0; t += 1.0 {
			next := solver.Integrate(t, m.GetStateVector(), 1.0, m.Equations)
			m.SetStateVector(next)
		}
	}
}

func preseedResidualStimulantState(sm *stubbington.StubbingtonModel, windowStart time.Time, meds []MedDose, loc *time.Location) int {
	// Replay any stimulant doses in [windowStart-48h, windowStart) through the endocrine
	// PK subsystem alone so carried-over residual plasma concentration is exact at burn-in start.
	lookbackStart := windowStart.Add(-48 * time.Hour)
	medIdx := 0
	for medIdx < len(meds) && meds[medIdx].Timestamp.Before(lookbackStart) {
		medIdx++
	}
	hasPrior := false
	for k := medIdx; k < len(meds); k++ {
		if meds[k].Timestamp.Before(windowStart) {
			hasPrior = true
			break
		}
	}
	if !hasPrior {
		return medIdx
	}

	pkScratch := solver.NewScratchBuffer(stubbington.NumStates)
	pkModel := stubbington.NewStubbingtonModel(sm.Params.BW, 110.0, sm.BasalRateUHr, 360.0)
	pkModel.ApplyTuning([]float64{
		sm.Params.ISM, sm.Params.GER, sm.Params.EGP, 1.0, 1.0, 0.0, 1.0, 1.0,
		1.5, 1.0, sm.Endocrine.Kg1, sm.Endocrine.Kg2, sm.Endocrine.Kg4, 1.0,
		sm.Endocrine.SympGain, 1.0, sm.Params.KtrMultiplier, 1.0,
		sm.Endocrine.SympWithdrawGain, sm.Liver.SympNHGUInhib,
	})
	for cur := lookbackStart; cur.Before(windowStart); cur = cur.Add(5 * time.Minute) {
		curEnd := cur.Add(5 * time.Minute)
		for medIdx < len(meds) && meds[medIdx].Timestamp.Before(curEnd) {
			if !meds[medIdx].Timestamp.Before(cur) {
				pkModel.AddStimulantDose(meds[medIdx].DoseMg, meds[medIdx].IsXR)
			}
			medIdx++
		}
		localT := cur.In(loc)
		pkModel.SetWallClockHour(float64(localT.Hour()) + float64(localT.Minute())/60.0)
		for t := 0.0; t < 5.0; t += 1.0 {
			next := solver.IntegrateFast(t, pkModel.GetStateVector(), 1.0, pkModel.EquationsInto, pkScratch)
			pkModel.SetStateVector(next)
		}
	}

	st := pkModel.GetStateVector()
	sm.State[stubbington.StateSympPlasma] = st[stubbington.StateSympPlasma]
	sm.State[stubbington.StateSympXRTimer] = st[stubbington.StateSympXRTimer]
	sm.State[stubbington.StateSympGutXR] = st[stubbington.StateSympGutXR]
	sm.State[stubbington.StateSympGutIR] = st[stubbington.StateSympGutIR]
	sm.State[stubbington.StateSympTolerance] = st[stubbington.StateSympTolerance]
	return medIdx
}

func makeDallaManModel(weight float64, active4 []float64, b0 CleanBucket, loc *time.Location) *model.UvaPadovaModel {
	basal := b0.Step.BasalRateUHr
	if basal <= 0 {
		basal = 0.75
	}
	dm := model.NewBaselineUvaPadovaModel(weight, 110.0, basal, b0.Step.TimeSinceMeal)
	dm.Params.Vmx *= active4[0]
	dm.Params.Kmax *= active4[1]
	dm.Params.Kd *= active4[3]
	dm.Params.Ka1 *= active4[3]
	dm.Params.Ka2 *= active4[3]
	dm.InitializeFastingState()
	dm.Params.Kp1 *= active4[2]
	localT := b0.Time.In(loc)
	dm.SetWallClockHour(float64(localT.Hour()) + float64(localT.Minute())/60.0)
	dm.InjectBG(b0.Step.BGError)
	return dm
}

func simulateReference24hPK(weight, gSymp, gWithdraw, nhguInhib float64) []ReferencePKPoint {
	sm := stubbington.NewStubbingtonModel(weight, 110.0, 1.0, 360.0)
	full := optimizer.DefaultStubbingtonParams()
	full[14] = gSymp
	full[18] = gWithdraw
	full[19] = nhguInhib
	sm.ApplyTuning(full)
	scratch := solver.NewScratchBuffer(stubbington.NumStates)
	pts := make([]ReferencePKPoint, 0, 289)
	// Start at 06:00 local, dose 20mg XR at 08:00 (+2h), run 24h post-dose (08:00 -> 08:00+24h)
	for min := 0; min <= 24*60; min += 5 {
		if min == 0 {
			sm.AddStimulantDose(20.0, true)
		}
		sigma, boost := computeSympOutputs(sm)
		clock := math.Mod(8.0+float64(min)/60.0, 24.0)
		pts = append(pts, ReferencePKPoint{
			HoursPostDose: float64(min) / 60.0,
			ClockHour:     clock,
			SympGutIR:     sm.State[stubbington.StateSympGutIR],
			SympGutXR:     sm.State[stubbington.StateSympGutXR],
			SympPlasma:    sm.State[stubbington.StateSympPlasma],
			Sigma:         sigma,
			SympEGPBoost:  boost,
		})
		for t := 0.0; t < 5.0; t += 1.0 {
			next := solver.IntegrateFast(t, sm.GetStateVector(), 1.0, sm.EquationsInto, scratch)
			sm.SetStateVector(next)
		}
	}
	return pts
}

func computeAggregateMetrics(modelName string, dayRMSEs []float64, pts []rawPointSample, actualHypoDays []bool, predHypoDays []bool) AggregateModelMetrics {
	out := AggregateModelMetrics{
		ModelName: modelName,
		NumDays:   len(dayRMSEs),
		NumPoints: len(pts),
	}
	if len(pts) == 0 {
		return out
	}

	var sumAE, sumSE, sumBias, sumARD float64
	var sumSE2, sumSE4, sumSE6, sumB2, sumB4, sumB6 float64
	var n2, n4, n6 int
	zones := map[byte]int{'A': 0, 'B': 0, 'C': 0, 'D': 0, 'E': 0}
	actTBR, predTBR := 0, 0
	tpPt, fnPt, fpPt, tnPt := 0, 0, 0, 0

	for _, p := range pts {
		err := p.Pred - p.Actual
		sumAE += math.Abs(err)
		sumSE += err * err
		sumBias += err
		if p.Actual > 0 {
			sumARD += math.Abs(err) / p.Actual
		}
		z := exactClarkeZone(p.Pred, p.Actual)
		zones[z]++

		if p.StepIdx <= 24 {
			sumSE2 += err * err
			sumB2 += err
			n2++
		} else if p.StepIdx <= 48 {
			sumSE4 += err * err
			sumB4 += err
			n4++
		} else {
			sumSE6 += err * err
			sumB6 += err
			n6++
		}

		aHyp := p.Actual < 70.0
		pHyp := p.Pred < 70.0
		if aHyp {
			actTBR++
			if pHyp {
				tpPt++
			} else {
				fnPt++
			}
		} else {
			if pHyp {
				fpPt++
			} else {
				tnPt++
			}
		}
		if pHyp {
			predTBR++
		}
	}

	n := float64(len(pts))
	out.PooledRMSE = math.Sqrt(sumSE / n)
	out.MAE = sumAE / n
	out.Bias = sumBias / n
	out.MARDPct = 100.0 * sumARD / n

	if len(dayRMSEs) > 0 {
		s := 0.0
		cp := make([]float64, len(dayRMSEs))
		copy(cp, dayRMSEs)
		sort.Float64s(cp)
		for _, v := range cp {
			s += v
		}
		out.MeanDayRMSE = s / float64(len(cp))
		if len(cp)%2 == 1 {
			out.MedianDayRMSE = cp[len(cp)/2]
		} else {
			out.MedianDayRMSE = 0.5 * (cp[len(cp)/2-1] + cp[len(cp)/2])
		}
	}

	if n2 > 0 {
		out.RMSE2h = math.Sqrt(sumSE2 / float64(n2))
		out.Bias2h = sumB2 / float64(n2)
	}
	if n4 > 0 {
		out.RMSE4h = math.Sqrt(sumSE4 / float64(n4))
		out.Bias4h = sumB4 / float64(n4)
	}
	if n6 > 0 {
		out.RMSE6h = math.Sqrt(sumSE6 / float64(n6))
		out.Bias6h = sumB6 / float64(n6)
	}

	out.ClarkeZoneAPct = 100.0 * float64(zones['A']) / n
	out.ClarkeZoneABPct = 100.0 * float64(zones['A']+zones['B']) / n
	out.ClarkeZoneCPct = 100.0 * float64(zones['C']) / n
	out.ClarkeZoneDPct = 100.0 * float64(zones['D']) / n
	out.ClarkeZoneEPct = 100.0 * float64(zones['E']) / n

	out.ActualTBR70Pct = 100.0 * float64(actTBR) / n
	out.PredTBR70Pct = 100.0 * float64(predTBR) / n
	if tpPt+fnPt > 0 {
		out.PointHypoSens = 100.0 * float64(tpPt) / float64(tpPt+fnPt)
	}
	if fpPt+tnPt > 0 {
		out.PointHypoSpec = 100.0 * float64(tnPt) / float64(fpPt+tnPt)
	}

	for i := range actualHypoDays {
		if actualHypoDays[i] {
			out.EventActualHypo++
			if predHypoDays[i] {
				out.EventTP++
			} else {
				out.EventFN++
			}
		} else {
			if predHypoDays[i] {
				out.EventFP++
			} else {
				out.EventTN++
			}
		}
	}
	if out.EventTP+out.EventFN > 0 {
		out.EventSensPct = 100.0 * float64(out.EventTP) / float64(out.EventTP+out.EventFN)
	}
	if out.EventFP+out.EventTN > 0 {
		out.EventSpecPct = 100.0 * float64(out.EventTN) / float64(out.EventFP+out.EventTN)
	}
	return out
}

// NormalCDF approximation and exact two-sided paired t-test / Wilcoxon p-values.
func normalCDF(z float64) float64 {
	return 0.5 * math.Erfc(-z/math.Sqrt2)
}

func twoSidedPairedP(diffs []float64) (tStat, tPVal, wPVal float64) {
	n := len(diffs)
	if n < 2 {
		return 0, 1.0, 1.0
	}
	mean := 0.0
	for _, d := range diffs {
		mean += d
	}
	mean /= float64(n)
	var ss float64
	for _, d := range diffs {
		x := d - mean
		ss += x * x
	}
	sd := math.Sqrt(ss / float64(n-1))
	if sd > 1e-12 {
		tStat = mean / (sd / math.Sqrt(float64(n)))
		// Normal approx for reporting + Student-t via numerical integration for exactness
		df := float64(n - 1)
		// Simpson integration on [0, |tStat|] of t-PDF
		absT := math.Abs(tStat)
		const steps = 400
		h := absT / float64(steps)
		lgHalfDfPlus1, _ := math.Lgamma(0.5 * (df + 1.0))
		lgHalfDf, _ := math.Lgamma(0.5 * df)
		c := math.Exp(lgHalfDfPlus1-lgHalfDf) / math.Sqrt(df*math.Pi)
		integral := 0.0
		for i := 0; i <= steps; i++ {
			x := float64(i) * h
			y := c * math.Pow(1.0+(x*x)/df, -0.5*(df+1.0))
			w := 2.0
			if i == 0 || i == steps {
				w = 1.0
			} else if i%2 == 1 {
				w = 4.0
			}
			integral += w * y
		}
		integral *= h / 3.0
		tPVal = 1.0 - 2.0*integral
		if tPVal < 0 {
			tPVal = 0
		}
	} else {
		tPVal = 1.0
	}

	// Exact two-sided Wilcoxon signed-rank test (feasible directly via enumeration for n <= 22)
	type rk struct {
		abs  float64
		sign int
	}
	var nz []rk
	for _, d := range diffs {
		if math.Abs(d) > 1e-12 {
			sg := 1
			if d < 0 {
				sg = -1
			}
			nz = append(nz, rk{abs: math.Abs(d), sign: sg})
		}
	}
	m := len(nz)
	if m == 0 {
		return tStat, tPVal, 1.0
	}
	sort.Slice(nz, func(i, j int) bool { return nz[i].abs < nz[j].abs })
	ranks := make([]float64, m)
	for i := 0; i < m; {
		j := i
		for j < m && math.Abs(nz[j].abs-nz[i].abs) < 1e-12 {
			j++
		}
		avgRank := 0.5 * (float64(i+1) + float64(j))
		for k := i; k < j; k++ {
			ranks[k] = avgRank
		}
		i = j
	}
	wPlus := 0.0
	wMinus := 0.0
	for i := 0; i < m; i++ {
		if nz[i].sign > 0 {
			wPlus += ranks[i]
		} else {
			wMinus += ranks[i]
		}
	}
	wObs := math.Min(wPlus, wMinus)
	if m <= 20 {
		total := 1 << uint(m)
		extreme := 0
		for mask := 0; mask < total; mask++ {
			wp := 0.0
			for i := 0; i < m; i++ {
				if (mask & (1 << uint(i))) != 0 {
					wp += ranks[i]
				}
			}
			if wp <= wObs+1e-9 {
				extreme++
			}
		}
		wPVal = 2.0 * float64(extreme) / float64(total)
		if wPVal > 1.0 {
			wPVal = 1.0
		}
	} else {
		meanW := float64(m*(m+1)) / 4.0
		sdW := math.Sqrt(float64(m*(m+1)*(2*m+1)) / 24.0)
		z := (wObs - meanW) / sdW
		wPVal = 2.0 * normalCDF(-math.Abs(z))
	}
	return tStat, tPVal, wPVal
}

func computePairedStats(label string, rmseA, biasA, rmseB, biasB []float64) *PairedDeltaStats {
	n := len(rmseA)
	if n == 0 || len(rmseB) != n {
		return nil
	}
	diffsRMSE := make([]float64, n)
	var sumDR, sumDB, sumDAB float64
	improved := 0
	for i := 0; i < n; i++ {
		dr := rmseA[i] - rmseB[i]
		diffsRMSE[i] = dr
		sumDR += dr
		sumDB += (biasA[i] - biasB[i])
		sumDAB += (math.Abs(biasA[i]) - math.Abs(biasB[i]))
		if dr < 0 {
			improved++
		}
	}
	tStat, tP, wP := twoSidedPairedP(diffsRMSE)
	return &PairedDeltaStats{
		Comparison:    label,
		NumDays:       n,
		MeanDeltaRMSE: sumDR / float64(n),
		MeanDeltaBias: sumDB / float64(n),
		MeanDeltaAbsB: sumDAB / float64(n),
		PairedTStat:   tStat,
		PairedPVal:    tP,
		WilcoxonPVal:  wP,
		NumImproved:   improved,
	}
}

func parseCalibDates(calibDatesCSV string, loc *time.Location) ([]string, map[string]bool, string) {
	calibDateSet := map[string]bool{}
	var calibDates []string
	trimmed := strings.TrimSpace(calibDatesCSV)
	if trimmed == "" {
		calibDates = []string{"2026-05-22", "2026-05-23", "2026-05-24", "2026-05-25"}
		for _, d := range calibDates {
			calibDateSet[d] = true
		}
		return calibDates, calibDateSet, fmt.Sprintf("%s to %s (exclusive)", stimEvalCalibStartDate, stimEvalCalibEndDate)
	}
	for _, raw := range strings.Split(trimmed, ",") {
		d := strings.TrimSpace(raw)
		if d == "" {
			continue
		}
		if _, err := time.ParseInLocation("2006-01-02", d, loc); err != nil {
			log.Fatalf("invalid -calib-dates entry %q (want YYYY-MM-DD): %v", d, err)
		}
		if !calibDateSet[d] {
			calibDateSet[d] = true
			calibDates = append(calibDates, d)
		}
	}
	if len(calibDates) == 0 {
		log.Fatalf("-calib-dates produced empty date set")
	}
	sort.Strings(calibDates)
	return calibDates, calibDateSet, strings.Join(calibDates, ",")
}

type causalLSTMSample struct {
	Date            string         `json:"date"`
	AnchorIndex     int            `json:"anchor_index"`
	History         []mpc.TimeStep `json:"history"`
	TargetResiduals []float64      `json:"target_residuals"`
	TargetMask      []bool         `json:"target_mask"`
}

type causalLSTMDataset struct {
	CalibDates   []string                  `json:"calib_dates"`
	Samples      []causalLSTMSample        `json:"samples"`
	EvalContexts map[string][]mpc.TimeStep `json:"eval_contexts"`
}

type offlineLSTMPreds struct {
	Mode        string               `json:"mode"`
	Backend     string               `json:"backend"`
	InputDim    int                  `json:"input_dim"`
	OutputDim   int                  `json:"output_dim"`
	Predictions map[string][]float64 `json:"predictions"`
}

func clampStimEvalResidual(v float64) float64 {
	if v > 250.0 {
		return 250.0
	}
	if v < -250.0 {
		return -250.0
	}
	return v
}

func buildCausalLSTMDataset(
	weightKg float64,
	paramsOn []float64,
	cleanDates []string,
	dayBucketsCache map[string][]CleanBucket,
	allMeds []MedDose,
	calibDates []string,
	loc *time.Location,
) causalLSTMDataset {
	doseTimes := make([]time.Time, len(allMeds))
	for i, md := range allMeds {
		doseTimes[i] = md.Timestamp
	}

	ds := causalLSTMDataset{
		CalibDates:   calibDates,
		EvalContexts: make(map[string][]mpc.TimeStep, len(cleanDates)),
	}
	scratch := solver.NewScratchBuffer(stubbington.NumStates)

	for _, dateStr := range cleanDates {
		buckets := dayBucketsCache[dateStr]
		burnStartIdx := -1
		for i := 0; i <= 78; i++ {
			if buckets[i].HasBG {
				burnStartIdx = i
				break
			}
		}
		evAnchorIdx := -1
		for i := 215; i >= 213; i-- {
			if buckets[i].HasBG {
				evAnchorIdx = i
				break
			}
		}
		if burnStartIdx < 0 || evAnchorIdx < 0 {
			continue
		}

		b0 := buckets[burnStartIdx]
		basal0 := b0.Step.BasalRateUHr
		if basal0 <= 0 {
			basal0 = 0.75
		}
		m := stubbington.NewStubbingtonModel(weightKg, 110.0, basal0, b0.Step.TimeSinceMeal)
		m.ApplyTuning(paramsOn)
		m.EnableAutoBasal = false
		m.SiteAgeHours = b0.SiteAgeHours
		m.SensorAgeHours = b0.SensorAgeHours
		medIdx := preseedResidualStimulantState(m, b0.Time, allMeds, loc)
		m.InjectBG(b0.Step.BGError)

		type anchorSnapshot struct {
			idx    int
			state  []float64
			medIdx int
			rate   float64
			bg     float64
		}

		causalSteps := make([]mpc.TimeStep, len(buckets))
		var anchors []anchorSnapshot

		for i := burnStartIdx; i <= evAnchorIdx; i++ {
			b := buckets[i]
			odePred := m.GetBG()
			odeResid := 0.0
			if b.HasBG {
				odeResid = clampStimEvalResidual(b.Step.BGError - odePred)
			}
			endo := m.Endocrine.GetCurrentOutputs(m.State)

			cs := b.Step
			cs.BGError = odeResid
			cs.SympSigma = endo.SympTone
			cs.SympTolerance = m.State[stubbington.StateSympTolerance]
			cs.HoursSinceDose = mpc.HoursSinceLastDose(b.Time, doseTimes)
			causalSteps[i] = cs

			stepCleanBucket(m, b, allMeds, &medIdx, true, loc, scratch)

			if i >= burnStartIdx+23 && i+72 < len(buckets) && b.HasBG && ((i-burnStartIdx)%6 == 0 || i == evAnchorIdx) {
				rate := 0.0
				for j := i - 1; j >= i-3 && j >= burnStartIdx; j-- {
					if buckets[j].HasBG {
						dt := float64(i-j) * 5.0
						rate = (b.Step.BGError - buckets[j].Step.BGError) / dt
						break
					}
				}
				snap := make([]float64, len(m.State))
				copy(snap, m.State)
				anchors = append(anchors, anchorSnapshot{
					idx:    i,
					state:  snap,
					medIdx: medIdx,
					rate:   rate,
					bg:     b.Step.BGError,
				})
			}
		}

		if evAnchorIdx >= burnStartIdx+23 {
			ctx := make([]mpc.TimeStep, 24)
			copy(ctx, causalSteps[evAnchorIdx-23:evAnchorIdx+1])
			ds.EvalContexts[dateStr] = ctx
		}

		for _, anc := range anchors {
			if anc.idx+72 >= len(buckets) || anc.idx-23 < burnStartIdx {
				continue
			}
			mRoll := m.Clone().(*stubbington.StubbingtonModel)
			mRoll.SetStateVector(anc.state)
			mRoll.InjectBGWithRate(anc.bg, anc.rate)
			mRoll.SetEGPOffset(0.0)
			medRoll := anc.medIdx

			targRes := make([]float64, 72)
			targMask := make([]bool, 72)
			obsCount := 0
			for k := 1; k <= 72; k++ {
				bk := buckets[anc.idx+k]
				stepCleanBucket(mRoll, bk, allMeds, &medRoll, true, loc, scratch)
				if bk.HasBG {
					targRes[k-1] = clampStimEvalResidual(bk.Step.BGError - mRoll.GetBG())
					targMask[k-1] = true
					obsCount++
				}
			}
			if obsCount >= 36 {
				hist := make([]mpc.TimeStep, 24)
				copy(hist, causalSteps[anc.idx-23:anc.idx+1])
				ds.Samples = append(ds.Samples, causalLSTMSample{
					Date:            dateStr,
					AnchorIndex:     anc.idx,
					History:         hist,
					TargetResiduals: targRes,
					TargetMask:      targMask,
				})
			}
		}
	}

	return ds
}

func runStimulantWithdrawalBenchmark(db *sql.DB, tzName, exportJSONPath, exportCSVPath, calibDatesCSV string, jointGSymp, biphasicWithdrawal bool, nhguInhib float64, lstmMode, pythonBin, lstmDatasetOut, lstmPredsIn string) {
	loc, err := time.LoadLocation(tzName)
	if err != nil {
		log.Printf("Warning: could not load timezone %q (%v), falling back to fixed UTC-5 CDT", tzName, err)
		loc = time.FixedZone("CDT", -5*3600)
	}
	calibDates, calibDateSet, calibWindowLabel := parseCalibDates(calibDatesCSV, loc)

	weightKg, clinicalICR := loadPatientProfile(db)
	allMeds, err := loadAllMedDoses(db)
	if err != nil {
		log.Fatalf("load medication_doses: %v", err)
	}
	var firstMedDate, lastMedDate string
	medsByDate := map[string][]MedDose{}
	var allOptMeds []optimizer.MedicationDose
	for _, md := range allMeds {
		localDate := md.Timestamp.In(loc).Format("2006-01-02")
		medsByDate[localDate] = append(medsByDate[localDate], md)
		if firstMedDate == "" || localDate < firstMedDate {
			firstMedDate = localDate
		}
		if lastMedDate == "" || localDate > lastMedDate {
			lastMedDate = localDate
		}
		medName := "adderall_ir"
		if md.IsXR {
			medName = "adderall_xr"
		}
		allOptMeds = append(allOptMeds, optimizer.MedicationDose{
			Timestamp:  md.Timestamp.In(loc).Format(time.RFC3339),
			Medication: medName,
			DoseMg:     md.DoseMg,
		})
	}

	candidateDates, err := loadCandidateLocalDates(db, loc)
	if err != nil {
		log.Fatalf("load candidate dates: %v", err)
	}

	fmt.Printf("================================================================================\n")
	fmt.Printf("EXTENSION 29 STIMULANT PK EVENING WITHDRAWAL BENCHMARK (18:00-24:00 %s)\n", loc.String())
	fmt.Printf("Subject Weight=%.2f kg | Clinical ICR=1:%.1fg | Med Doses=%d (%s..%s)\n",
		weightKg, clinicalICR, len(allMeds), firstMedDate, lastMedDate)
	fmt.Printf("================================================================================\n")

	// Automated data-hygiene audit over all candidate local calendar days
	const minDayCGM = 200
	const minEvCGM = 45
	const minCarbsG = 60.0
	const minRatioMult = 0.35
	const maxRatioMult = 2.00
	minRatio := clinicalICR * minRatioMult
	maxRatio := clinicalICR * maxRatioMult

	var hygieneRecords []DayHygieneRecord
	var cleanDates []string
	dayBucketsCache := map[string][]CleanBucket{}
	totalDedupRemoved := 0

	for _, dateStr := range candidateDates {
		dayStart, err := time.ParseInLocation("2006-01-02", dateStr, loc)
		if err != nil {
			continue
		}
		// Load [00:00, 24:00) for day evaluation cleanly
		dayEnd := dayStart.Add(24 * time.Hour)
		buckets, dedupCnt, err := loadCleanSpan(db, dayStart, dayEnd, loc)
		if err != nil || len(buckets) < 288 {
			continue
		}
		totalDedupRemoved += dedupCnt

		dayCGM, evCGM := 0, 0
		var dailyCarbs, dailyRawBol, dailyDedupBol float64
		hasBurnInAnchor := false
		hasEvAnchor := false

		for i, b := range buckets {
			if b.HasBG {
				dayCGM++
				if i <= 78 { // 00:00..06:30
					hasBurnInAnchor = true
				}
				if i >= 213 && i <= 215 { // 17:45, 17:50, 17:55
					hasEvAnchor = true
				}
				if i >= 216 { // 18:00..23:55
					evCGM++
				}
			}
			dailyCarbs += b.RawCarbsG
			dailyRawBol += b.RawBolusU
			dailyDedupBol += b.DedupBolusU
		}

		ratio := 0.0
		if dailyDedupBol > 0 {
			ratio = dailyCarbs / dailyDedupBol
		}

		stimMg := 0.0
		stimTime := ""
		for _, md := range medsByDate[dateStr] {
			stimMg += md.DoseMg
			if stimTime == "" {
				stimTime = md.Timestamp.In(loc).Format("15:04")
			}
		}

		stratum := "non_stimulant_pre_tracking"
		if stimMg > 0 {
			stratum = "stimulant"
		} else if firstMedDate != "" && dateStr >= firstMedDate {
			stratum = "non_stimulant_active_era"
		}
		inCalib := calibDateSet[dateStr]

		included := true
		reason := "passed"
		switch {
		case dayCGM < minDayCGM:
			included = false
			reason = fmt.Sprintf("low_day_cgm(%d<%d)", dayCGM, minDayCGM)
		case evCGM < minEvCGM:
			included = false
			reason = fmt.Sprintf("low_evening_cgm(%d<%d)", evCGM, minEvCGM)
		case !hasBurnInAnchor:
			included = false
			reason = "missing_burn_in_anchor(00:00-06:30)"
		case !hasEvAnchor:
			included = false
			reason = "missing_evening_anchor(17:45-18:00)"
		case dailyCarbs < minCarbsG:
			included = false
			reason = fmt.Sprintf("low_logged_carbs(%.1fg<%.0fg)", dailyCarbs, minCarbsG)
		case dailyDedupBol <= 0:
			included = false
			reason = "zero_logged_bolus"
		case ratio < minRatio || ratio > maxRatio:
			included = false
			reason = fmt.Sprintf("carb_bolus_ratio_out_of_bounds(1:%.1fg_outside_[%.1f,%.1f])", ratio, minRatio, maxRatio)
		}

		hygieneRecords = append(hygieneRecords, DayHygieneRecord{
			Date:            dateStr,
			Included:        included,
			Reason:          reason,
			Stratum:         stratum,
			InCalibBlock:    inCalib,
			DayCGMCount:     dayCGM,
			EveningCGMCount: evCGM,
			HasBurnInAnchor: hasBurnInAnchor,
			HasEvAnchor:     hasEvAnchor,
			DailyCarbsG:     dailyCarbs,
			DailyRawBolusU:  dailyRawBol,
			DailyDedupBolU:  dailyDedupBol,
			ImpliedRatioGU:  ratio,
			StimulantDoseMg: stimMg,
			StimulantTime:   stimTime,
		})
		if included {
			cleanDates = append(cleanDates, dateStr)
			dayBucketsCache[dateStr] = buckets
		}
	}

	fmt.Printf("\n--- Automated Data-Hygiene Filter Summary (%d candidate days -> %d clean, %d excluded) ---\n",
		len(hygieneRecords), len(cleanDates), len(hygieneRecords)-len(cleanDates))
	for _, r := range hygieneRecords {
		if r.Included || (r.DayCGMCount >= minDayCGM && r.DailyCarbsG > 0) || r.StimulantDoseMg > 0 {
			mark := "KEEP"
			if !r.Included {
				mark = "DROP"
			}
			calTag := ""
			if r.InCalibBlock {
				calTag = " [CALIB]"
			}
			fmt.Printf("  %s | %-4s | %-26s | CGM=%3d Ev=%2d | Carbs=%5.0fg Bolus=%4.1fU (1:%4.1fg) | Med=%4.0fmg %-5s | %s%s\n",
				r.Date, mark, r.Stratum, r.DayCGMCount, r.EveningCGMCount,
				r.DailyCarbsG, r.DailyDedupBolU, r.ImpliedRatioGU, r.StimulantDoseMg, r.StimulantTime, r.Reason, calTag)
		}
	}

	// Step 2: Apples-to-apples 4D/5D MAP calibration on calibration dates (grouped into contiguous spans)
	type dateBlock struct {
		start time.Time
		end   time.Time
	}
	var blocks []dateBlock
	stimCalibDays, nonStimCalibDays := 0, 0
	for _, d := range calibDates {
		dayStart, _ := time.ParseInLocation("2006-01-02", d, loc)
		dayEnd := dayStart.Add(24 * time.Hour)
		if len(medsByDate[d]) > 0 {
			stimCalibDays++
		} else {
			nonStimCalibDays++
		}
		if len(blocks) > 0 && blocks[len(blocks)-1].end.Equal(dayStart) {
			blocks[len(blocks)-1].end = dayEnd
		} else {
			blocks = append(blocks, dateBlock{start: dayStart, end: dayEnd})
		}
	}

	trainSpans := make([][]mpc.TimeStep, 0, len(blocks))
	for _, blk := range blocks {
		buckets, _, err := loadCleanSpan(db, blk.start, blk.end, loc)
		if err != nil {
			log.Fatalf("load calibration block %s..%s: %v", blk.start.Format("2006-01-02"), blk.end.Format("2006-01-02"), err)
		}
		steps := make([]mpc.TimeStep, len(buckets))
		for i, b := range buckets {
			steps[i] = b.Step
		}
		trainSpans = append(trainSpans, steps)
	}

	opts := optimizer.DefaultMAPOptimizeOptions()
	dmActive4, dmMapObj := optimizer.OptimizeMAP4DDallaManSpans(weightKg, trainSpans, opts)
	dmTrainRMSE, dmTrainObs := optimizer.EvaluateDallaManSpansRMSE(weightKg, dmActive4, trainSpans)

	baseOff := optimizer.DefaultStubbingtonParams()
	baseOff[14] = 0.0
	paramsOff, offMapObj := optimizer.OptimizeMAP4DSpans(weightKg, trainSpans, baseOff, nil, false, opts)
	paramsOff[14] = 0.0
	offTrainRMSE, offTrainObs := optimizer.EvaluateStubbingtonSpansRMSE(weightKg, paramsOff, trainSpans, nil, false)
	ratiosOff := optimizer.DiscoverEmergentClinicalRatios(weightKg, paramsOff)

	// G_symp sensitivity sweep on training block ONLY (no test leakage!)
	gGrid := []float64{0.05, 0.10, 0.15, 0.20, 0.25, 0.30}
	var sweepRows []GSympSweepRow
	bestGSymp := 0.15
	bestParamsOn := optimizer.DefaultStubbingtonParams()
	bestObjOn := math.MaxFloat64
	bestRMSEOn := math.MaxFloat64
	bestObsOn := 0

	for _, g := range gGrid {
		baseG := optimizer.DefaultStubbingtonParams()
		baseG[14] = g
		pG, objG := optimizer.OptimizeMAP4DSpans(weightKg, trainSpans, baseG, allOptMeds, false, opts)
		pG[14] = g
		rmseG, obsG := optimizer.EvaluateStubbingtonSpansRMSE(weightKg, pG, trainSpans, allOptMeds, false)
		sweepRows = append(sweepRows, GSympSweepRow{
			GSymp:         g,
			Active4:       optimizer.ExtractMAPParams(pG),
			TrainRMSE:     rmseG,
			TrainMAPObj:   objG,
			TrainObsCount: obsG,
		})
		if objG < bestObjOn {
			bestObjOn = objG
			bestRMSEOn = rmseG
			bestObsOn = obsG
			bestParamsOn = pG
			bestGSymp = g
		}
	}
	ratiosOn := optimizer.DiscoverEmergentClinicalRatios(weightKg, bestParamsOn)

	var joint5DSummary *CalibratedModelSummary
	var identReport *optimizer.IdentifiabilityReport
	bestGWithdraw := 0.0
	bestNHGUInhib := 0.0
	if biphasicWithdrawal {
		opts6D := optimizer.MAPOptimizeOptions{
			MaxGenerations: 75,
			PopulationSize: 14,
			Sigma0:         0.25,
			Seed:           42,
		}
		baseBiphasic := optimizer.DefaultStubbingtonParams()
		baseBiphasic[19] = nhguInhib
		params6D, obj6D := optimizer.OptimizeMAP6DSpans(weightKg, trainSpans, baseBiphasic, allOptMeds, false, opts6D)
		rmse6D, obs6D := optimizer.EvaluateStubbingtonSpansRMSE(weightKg, params6D, trainSpans, allOptMeds, false)
		ratios6D := optimizer.DiscoverEmergentClinicalRatios(weightKg, params6D)
		ident := optimizer.ComputeMAPIdentifiability(params6D, optimizer.MAPParamSpecs6D, func(full []float64) []float64 {
			return optimizer.EvaluateStubbingtonSpansResiduals(weightKg, full, trainSpans, allOptMeds, false)
		})
		identReport = &ident
		joint5DSummary = &CalibratedModelSummary{
			ModelName:     "ASID + Biphasic Stim PK (6D)",
			GSymp:         params6D[14],
			GWithdraw:     params6D[18],
			SympNHGUInhib: params6D[19],
			Active4:       optimizer.ExtractMAPParams(params6D),
			TrainRMSE:     rmse6D,
			TrainMAPObj:   obj6D,
			TrainObsCount: obs6D,
			EmergentCF:    ratios6D.DiscoveredCF,
			EmergentICR:   ratios6D.DiscoveredICR,
			PeakActionMin: ratios6D.PeakActionMin,
		}
		bestParamsOn = params6D
		bestGSymp = params6D[14]
		bestGWithdraw = params6D[18]
		bestNHGUInhib = params6D[19]
		bestRMSEOn = rmse6D
		bestObjOn = obj6D
		bestObsOn = obs6D
		ratiosOn = ratios6D
	} else if jointGSymp {
		opts5D := optimizer.MAPOptimizeOptions{
			MaxGenerations: 60,
			PopulationSize: 12,
			Sigma0:         0.25,
			Seed:           42,
		}
		params5D, obj5D := optimizer.OptimizeMAP5DSpans(weightKg, trainSpans, optimizer.DefaultStubbingtonParams(), allOptMeds, false, opts5D)
		rmse5D, obs5D := optimizer.EvaluateStubbingtonSpansRMSE(weightKg, params5D, trainSpans, allOptMeds, false)
		ratios5D := optimizer.DiscoverEmergentClinicalRatios(weightKg, params5D)
		ident := optimizer.ComputeMAPIdentifiability(params5D, optimizer.MAPParamSpecs5D, func(full []float64) []float64 {
			return optimizer.EvaluateStubbingtonSpansResiduals(weightKg, full, trainSpans, allOptMeds, false)
		})
		identReport = &ident
		joint5DSummary = &CalibratedModelSummary{
			ModelName:     "ASID + Stimulant PK (Joint 5D)",
			GSymp:         params5D[14],
			Active4:       optimizer.ExtractMAPParams(params5D),
			TrainRMSE:     rmse5D,
			TrainMAPObj:   obj5D,
			TrainObsCount: obs5D,
			EmergentCF:    ratios5D.DiscoveredCF,
			EmergentICR:   ratios5D.DiscoveredICR,
			PeakActionMin: ratios5D.PeakActionMin,
		}
		bestParamsOn = params5D
		bestGSymp = params5D[14]
		bestRMSEOn = rmse5D
		bestObjOn = obj5D
		bestObsOn = obs5D
		ratiosOn = ratios5D
	}

	calibrations := []CalibratedModelSummary{
		{
			ModelName:     "MAP Dalla Man 2014",
			GSymp:         0.0,
			Active4:       dmActive4,
			TrainRMSE:     dmTrainRMSE,
			TrainMAPObj:   dmMapObj,
			TrainObsCount: dmTrainObs,
		},
		{
			ModelName:     "ASID (G_symp = 0)",
			GSymp:         0.0,
			Active4:       optimizer.ExtractMAPParams(paramsOff),
			TrainRMSE:     offTrainRMSE,
			TrainMAPObj:   offMapObj,
			TrainObsCount: offTrainObs,
			EmergentCF:    ratiosOff.DiscoveredCF,
			EmergentICR:   ratiosOff.DiscoveredICR,
			PeakActionMin: ratiosOff.PeakActionMin,
		},
		{
			ModelName:     "ASID + Stimulant PK",
			GSymp:         bestGSymp,
			GWithdraw:     bestGWithdraw,
			SympNHGUInhib: bestNHGUInhib,
			Active4:       optimizer.ExtractMAPParams(bestParamsOn),
			TrainRMSE:     bestRMSEOn,
			TrainMAPObj:   bestObjOn,
			TrainObsCount: bestObsOn,
			EmergentCF:    ratiosOn.DiscoveredCF,
			EmergentICR:   ratiosOn.DiscoveredICR,
			PeakActionMin: ratiosOn.PeakActionMin,
		},
	}

	fmt.Printf("\n--- Locked Multi-Stratum MAP Calibration (%s | spans=%d days=%d [stim=%d, non_stim=%d], train obs=%d) ---\n",
		calibWindowLabel, len(trainSpans), len(calibDates), stimCalibDays, nonStimCalibDays, offTrainObs)
	for _, c := range calibrations {
		fmt.Printf("  %-22s | G_symp=%.3f G_w=%.3f NHGU_inh=%.2f | ISM=%.3f GER=%.3f EGP=%.3f Ktr=%.3f | TrainRMSE=%.2f (MAPObj=%.2f)\n",
			c.ModelName, c.GSymp, c.GWithdraw, c.SympNHGUInhib, c.Active4[0], c.Active4[1], c.Active4[2], c.Active4[3], c.TrainRMSE, c.TrainMAPObj)
	}
	fmt.Printf("  Training G_symp sensitivity sweep:\n")
	for _, s := range sweepRows {
		fmt.Printf("    G_symp=%.2f -> TrainRMSE=%.2f MAPObj=%.2f | ISM=%.3f GER=%.3f EGP=%.3f Ktr=%.3f\n",
			s.GSymp, s.TrainRMSE, s.TrainMAPObj, s.Active4[0], s.Active4[1], s.Active4[2], s.Active4[3])
	}
	if joint5DSummary != nil && identReport != nil {
		fmt.Printf("  Joint %dD CMA-ES + Laplace Identifiability:\n", len(identReport.ParamNames))
		for i, name := range identReport.ParamNames {
			fmt.Printf("    %-14s = %6.3f ± %6.3f\n", name, identReport.Values[i], identReport.StdErrors[i])
		}
		fmt.Printf("    corr(EGP, G_symp) = %+.3f", identReport.EGPGSympCorr)
		if biphasicWithdrawal {
			fmt.Printf(" | corr(EGP, G_withdraw) = %+.3f | corr(G_symp, G_withdraw) = %+.3f",
				identReport.EGPWithdrawCorr, identReport.GSympWithdrawCorr)
		}
		fmt.Printf(" | CondNum = %.2f | MinHessianEig = %.2f\n", identReport.ConditionNum, identReport.HessianMinEig)
	}

	// Optional causal 13-feature LSTM residual pipeline (export-only, precomputed JSON, or live offline_eval.py)
	var hybridResidsByDate map[string][]float64
	if lstmDatasetOut != "" || lstmPredsIn != "" || lstmMode != "" {
		ds := buildCausalLSTMDataset(weightKg, bestParamsOn, cleanDates, dayBucketsCache, allMeds, calibDates, loc)
		if lstmDatasetOut != "" {
			raw, err := json.Marshal(ds)
			if err != nil {
				log.Fatalf("marshal lstm dataset: %v", err)
			}
			if err := os.WriteFile(lstmDatasetOut, raw, 0644); err != nil {
				log.Fatalf("write lstm dataset %s: %v", lstmDatasetOut, err)
			}
			fmt.Printf("\nExported causal 13-feature LSTM dataset (%d samples, %d eval days) to %s\n",
				len(ds.Samples), len(ds.EvalContexts), lstmDatasetOut)
			return
		}
		predsPath := lstmPredsIn
		if predsPath == "" && lstmMode != "" {
			tmpIn, err := os.CreateTemp("", "betadaemon_lstm_ds_*.json")
			if err != nil {
				log.Fatalf("create temp lstm dataset: %v", err)
			}
			tmpInPath := tmpIn.Name()
			tmpIn.Close()
			defer os.Remove(tmpInPath)

			tmpOut, err := os.CreateTemp("", "betadaemon_lstm_preds_*.json")
			if err != nil {
				log.Fatalf("create temp lstm preds: %v", err)
			}
			tmpOutPath := tmpOut.Name()
			tmpOut.Close()
			defer os.Remove(tmpOutPath)

			raw, err := json.Marshal(ds)
			if err != nil {
				log.Fatalf("marshal temp lstm dataset: %v", err)
			}
			if err := os.WriteFile(tmpInPath, raw, 0644); err != nil {
				log.Fatalf("write temp lstm dataset: %v", err)
			}
			if pythonBin != "python3" {
				if _, err := os.Stat(pythonBin); err != nil {
					fmt.Printf("Notice: pythonBin %s unavailable (%v); falling back to python3\n", pythonBin, err)
					pythonBin = "python3"
				}
			}
			cmd := exec.Command(pythonBin, "../../services/ml/offline_eval.py", "--input", tmpInPath, "--output", tmpOutPath, "--mode", lstmMode)
			outBytes, err := cmd.CombinedOutput()
			if err != nil {
				log.Fatalf("offline_eval.py failed (%v): %s", err, string(outBytes))
			}
			predsPath = tmpOutPath
		}
		if predsPath != "" {
			rawPreds, err := os.ReadFile(predsPath)
			if err != nil {
				log.Fatalf("read lstm preds %s: %v", predsPath, err)
			}
			var parsed offlineLSTMPreds
			if err := json.Unmarshal(rawPreds, &parsed); err != nil {
				log.Fatalf("parse lstm preds %s: %v", predsPath, err)
			}
			hybridResidsByDate = parsed.Predictions
			fmt.Printf("\nLoaded leak-free Residual LSTM predictions (mode=%s, backend=%s, input_dim=%d, days=%d)\n",
				parsed.Mode, parsed.Backend, parsed.InputDim, len(hybridResidsByDate))
		}
	}

	// Step 3: Evaluate all clean days in evening withdrawal window (18:00-24:00 local)
	var dayResults []DayEvalResult
	var dmPts, offPts, onPts, enkfPts, enkfP10Pts, hybridPts []rawPointSample

	for dayIdx, dateStr := range cleanDates {
		buckets := dayBucketsCache[dateStr]
		var rec DayHygieneRecord
		for _, hr := range hygieneRecords {
			if hr.Date == dateStr {
				rec = hr
				break
			}
		}

		// Burn-in start: first CGM bucket in [00:00, 06:30] (index 0..78)
		burnStartIdx := -1
		for i := 0; i <= 78; i++ {
			if buckets[i].HasBG {
				burnStartIdx = i
				break
			}
		}
		// Evening anchor: latest CGM bucket in [17:45, 18:00) (index 213..215)
		evAnchorIdx := -1
		for i := 215; i >= 213; i-- {
			if buckets[i].HasBG {
				evAnchorIdx = i
				break
			}
		}
		if burnStartIdx < 0 || evAnchorIdx < 0 {
			continue
		}

		// Compute 18:00 BG rate from [-15m..-5m] prior reading
		anchorRate := 0.0
		for j := evAnchorIdx - 1; j >= evAnchorIdx-3 && j >= 0; j-- {
			if buckets[j].HasBG {
				dt := float64(evAnchorIdx-j) * 5.0
				anchorRate = (buckets[evAnchorIdx].Step.BGError - buckets[j].Step.BGError) / dt
				break
			}
		}
		anchorBG := buckets[evAnchorIdx].Step.BGError

		// Initialize 3 point models + 1 EnKF model at burnStartIdx
		b0 := buckets[burnStartIdx]
		basal0 := b0.Step.BasalRateUHr
		if basal0 <= 0 {
			basal0 = 0.75
		}

		dm := makeDallaManModel(weightKg, dmActive4, b0, loc)
		dmScratch := solver.NewScratchBuffer(len(dm.GetStateVector()))

		mOff := stubbington.NewStubbingtonModel(weightKg, 110.0, basal0, b0.Step.TimeSinceMeal)
		mOff.ApplyTuning(paramsOff)
		mOff.EnableAutoBasal = false
		mOff.SiteAgeHours = b0.SiteAgeHours
		mOff.SensorAgeHours = b0.SensorAgeHours
		mOff.InjectBG(b0.Step.BGError)
		offScratch := solver.NewScratchBuffer(stubbington.NumStates)

		mOn := stubbington.NewStubbingtonModel(weightKg, 110.0, basal0, b0.Step.TimeSinceMeal)
		mOn.ApplyTuning(bestParamsOn)
		mOn.EnableAutoBasal = false
		mOn.SiteAgeHours = b0.SiteAgeHours
		mOn.SensorAgeHours = b0.SensorAgeHours
		medIdxOn := preseedResidualStimulantState(mOn, b0.Time, allMeds, loc)
		mOn.InjectBG(b0.Step.BGError)
		onScratch := solver.NewScratchBuffer(stubbington.NumStates)

		enkf := filter.NewEnKF(weightKg, basal0, b0.Step.TimeSinceMeal, b0.Step.BGError, bestParamsOn, false)
		for _, member := range enkf.Models {
			preseedResidualStimulantState(member, b0.Time, allMeds, loc)
		}
		medIdxEnKF := medIdxOn

		// Burn-in loop: [burnStartIdx .. 216) (up to 18:00 local)
		for i := burnStartIdx; i < 216; i++ {
			b := buckets[i]
			stepCleanBucket(dm, b, nil, nil, false, loc, dmScratch)
			stepCleanBucket(mOff, b, nil, nil, false, loc, offScratch)
			stepCleanBucket(mOn, b, allMeds, &medIdxOn, true, loc, onScratch)

			enkf.SetAges(b.SiteAgeHours, b.SensorAgeHours)
			bucketEnd := b.Time.Add(5 * time.Minute)
			for medIdxEnKF < len(allMeds) && allMeds[medIdxEnKF].Timestamp.Before(bucketEnd) {
				if !allMeds[medIdxEnKF].Timestamp.Before(b.Time) {
					enkf.AddStimulantDose(allMeds[medIdxEnKF].DoseMg, allMeds[medIdxEnKF].IsXR)
				}
				medIdxEnKF++
			}
			act := b.Step.StepRate / 120.0
			if act > 1.0 {
				act = 1.0
			}
			// EnKF runs on local time: set WallClockHour accurately inside PredictStep via b.Time.In(loc)
			enkf.PredictStep(b.Step, b.Time.In(loc), act)
			if b.HasBG && i > burnStartIdx {
				enkf.AssimilateObservation(b.Step.BGError, "cgm")
			}

			// Re-anchor at evAnchorIdx just as evaluation starts cleanly at 18:00
			if i == evAnchorIdx {
				dm.InjectBG(anchorBG)
				mOff.InjectBGWithRate(anchorBG, anchorRate)
				mOff.SetEGPOffset(0.0)
				mOn.InjectBGWithRate(anchorBG, anchorRate)
				mOn.SetEGPOffset(0.0)
			}
		}

		// Freeze EnKF assimilation at 18:00 and evaluate [216 .. 288) open-loop!
		trace := &EveningTrace{}
		var actMin, actSum, actEnd float64
		actMin = 9999.0
		actCnt, actTBR := 0, 0
		var sumSigmaEv float64

		var dmSumSE, dmSumAE, dmSumB, offSumSE, offSumAE, offSumB, onSumSE, onSumAE, onSumB, eSumSE, eSumB float64
		var hySumSE, hySumAE, hySumB float64
		var dmZA, offZA, onZA, eZA, hyZA int
		dmMin, offMin, onMin, eP10Min, hyMin := 9999.0, 9999.0, 9999.0, 9999.0, 9999.0
		dmTBR, offTBR, onTBR, eP10TBR, hyTBR := 0, 0, 0, 0, 0

		dayResids := hybridResidsByDate[dateStr]
		hasHybridDay := len(dayResids) == 72

		for stepIdx := 1; stepIdx <= 72; stepIdx++ {
			bIdx := 216 + stepIdx - 1
			b := buckets[bIdx]

			stepCleanBucket(dm, b, nil, nil, false, loc, dmScratch)
			stepCleanBucket(mOff, b, nil, nil, false, loc, offScratch)
			stepCleanBucket(mOn, b, allMeds, &medIdxOn, true, loc, onScratch)

			enkf.SetAges(b.SiteAgeHours, b.SensorAgeHours)
			bucketEnd := b.Time.Add(5 * time.Minute)
			for medIdxEnKF < len(allMeds) && allMeds[medIdxEnKF].Timestamp.Before(bucketEnd) {
				if !allMeds[medIdxEnKF].Timestamp.Before(b.Time) {
					enkf.AddStimulantDose(allMeds[medIdxEnKF].DoseMg, allMeds[medIdxEnKF].IsXR)
				}
				medIdxEnKF++
			}
			act := b.Step.StepRate / 120.0
			if act > 1.0 {
				act = 1.0
			}
			enkf.PredictStep(b.Step, b.Time.In(loc), act)

			pDM := dm.GetBG()
			pOff := mOff.GetBG()
			pOn := mOn.GetBG()
			pHybrid := pOn
			if hasHybridDay {
				rVal := dayResids[stepIdx-1]
				pHybrid = math.Max(30.0, pOn+rVal)
				trace.Hybrid_Pred = append(trace.Hybrid_Pred, pHybrid)
				trace.LSTM_Resid = append(trace.LSTM_Resid, rVal)
			}
			eMean, eP10, eP90, _, _ := enkf.Summary("cgm")
			sigma, boost := computeSympOutputs(mOn)
			sumSigmaEv += sigma

			hrAfter18 := float64(stepIdx) * 5.0 / 60.0
			trace.HoursAfter18 = append(trace.HoursAfter18, hrAfter18)
			trace.LocalClockHr = append(trace.LocalClockHr, 18.0+hrAfter18)
			trace.DM_Pred = append(trace.DM_Pred, pDM)
			trace.Off_Pred = append(trace.Off_Pred, pOff)
			trace.On_Pred = append(trace.On_Pred, pOn)
			trace.EnKF_Mean = append(trace.EnKF_Mean, eMean)
			trace.EnKF_P10 = append(trace.EnKF_P10, eP10)
			trace.EnKF_P90 = append(trace.EnKF_P90, eP90)
			trace.Sigma = append(trace.Sigma, sigma)
			trace.SympEGPBoost = append(trace.SympEGPBoost, boost)
			trace.Glycogen = append(trace.Glycogen, mOn.State[stubbington.StateGlycogen])

			if b.HasBG {
				obs := b.Step.BGError
				v := obs
				trace.ActualBG = append(trace.ActualBG, &v)

				actCnt++
				actSum += obs
				actEnd = obs
				if obs < actMin {
					actMin = obs
				}
				if obs < 70.0 {
					actTBR++
				}

				if pDM < dmMin {
					dmMin = pDM
				}
				if pOff < offMin {
					offMin = pOff
				}
				if pOn < onMin {
					onMin = pOn
				}
				if eP10 < eP10Min {
					eP10Min = eP10
				}
				if pDM < 70.0 {
					dmTBR++
				}
				if pOff < 70.0 {
					offTBR++
				}
				if pOn < 70.0 {
					onTBR++
				}
				if eP10 < 70.0 {
					eP10TBR++
				}

				eDM := pDM - obs
				eOff := pOff - obs
				eOn := pOn - obs
				eEnk := eMean - obs

				dmSumSE += eDM * eDM
				dmSumAE += math.Abs(eDM)
				dmSumB += eDM
				offSumSE += eOff * eOff
				offSumAE += math.Abs(eOff)
				offSumB += eOff
				onSumSE += eOn * eOn
				onSumAE += math.Abs(eOn)
				onSumB += eOn
				eSumSE += eEnk * eEnk
				eSumB += eEnk

				if exactClarkeZone(pDM, obs) == 'A' {
					dmZA++
				}
				if exactClarkeZone(pOff, obs) == 'A' {
					offZA++
				}
				if exactClarkeZone(pOn, obs) == 'A' {
					onZA++
				}
				if exactClarkeZone(eMean, obs) == 'A' {
					eZA++
				}

				dmPts = append(dmPts, rawPointSample{Pred: pDM, Actual: obs, StepIdx: stepIdx, DayIdx: dayIdx})
				offPts = append(offPts, rawPointSample{Pred: pOff, Actual: obs, StepIdx: stepIdx, DayIdx: dayIdx})
				onPts = append(onPts, rawPointSample{Pred: pOn, Actual: obs, StepIdx: stepIdx, DayIdx: dayIdx})
				enkfPts = append(enkfPts, rawPointSample{Pred: eMean, Actual: obs, P10: eP10, StepIdx: stepIdx, DayIdx: dayIdx})
				enkfP10Pts = append(enkfP10Pts, rawPointSample{Pred: eP10, Actual: obs, P10: eP10, StepIdx: stepIdx, DayIdx: dayIdx})

				if hasHybridDay {
					if pHybrid < hyMin {
						hyMin = pHybrid
					}
					if pHybrid < 70.0 {
						hyTBR++
					}
					eHy := pHybrid - obs
					hySumSE += eHy * eHy
					hySumAE += math.Abs(eHy)
					hySumB += eHy
					if exactClarkeZone(pHybrid, obs) == 'A' {
						hyZA++
					}
					hybridPts = append(hybridPts, rawPointSample{Pred: pHybrid, Actual: obs, StepIdx: stepIdx, DayIdx: dayIdx})
				}
			} else {
				trace.ActualBG = append(trace.ActualBG, nil)
			}
		}

		stimHr := 0.0
		if len(medsByDate[dateStr]) > 0 {
			mt := medsByDate[dateStr][0].Timestamp.In(loc)
			stimHr = float64(mt.Hour()) + float64(mt.Minute())/60.0
		}
		endSigma, _ := computeSympOutputs(mOn)
		nf := float64(actCnt)

		dayResults = append(dayResults, DayEvalResult{
			Date:            dateStr,
			Stratum:         rec.Stratum,
			InCalibBlock:    rec.InCalibBlock,
			StimulantDoseMg: rec.StimulantDoseMg,
			StimulantHour:   stimHr,
			AnchorBG:        anchorBG,
			ActualMinBG:     actMin,
			ActualMeanBG:    actSum / nf,
			ActualEndBG:     actEnd,
			ActualTBR70Pts:  actTBR,
			NumEvPts:        actCnt,
			MeanEvSigma:     sumSigmaEv / 72.0,
			EndEvSigma:      endSigma,

			DM_RMSE:     math.Sqrt(dmSumSE / nf),
			DM_MAE:      dmSumAE / nf,
			DM_Bias:     dmSumB / nf,
			DM_ClarkeA:  100.0 * float64(dmZA) / nf,
			DM_MinBG:    dmMin,
			DM_TBR70Pts: dmTBR,

			Off_RMSE:     math.Sqrt(offSumSE / nf),
			Off_MAE:      offSumAE / nf,
			Off_Bias:     offSumB / nf,
			Off_ClarkeA:  100.0 * float64(offZA) / nf,
			Off_MinBG:    offMin,
			Off_TBR70Pts: offTBR,

			On_RMSE:     math.Sqrt(onSumSE / nf),
			On_MAE:      onSumAE / nf,
			On_Bias:     onSumB / nf,
			On_ClarkeA:  100.0 * float64(onZA) / nf,
			On_MinBG:    onMin,
			On_TBR70Pts: onTBR,

			EnKF_RMSE:      math.Sqrt(eSumSE / nf),
			EnKF_Bias:      eSumB / nf,
			EnKF_ClarkeA:   100.0 * float64(eZA) / nf,
			EnKF_P10MinBG:  eP10Min,
			EnKF_P10HypoPt: eP10TBR,

			Hybrid_RMSE: func() float64 {
				if hasHybridDay {
					return math.Sqrt(hySumSE / nf)
				}
				return 0
			}(),
			Hybrid_MAE: func() float64 {
				if hasHybridDay {
					return hySumAE / nf
				}
				return 0
			}(),
			Hybrid_Bias: func() float64 {
				if hasHybridDay {
					return hySumB / nf
				}
				return 0
			}(),
			Hybrid_ClarkeA: func() float64 {
				if hasHybridDay {
					return 100.0 * float64(hyZA) / nf
				}
				return 0
			}(),
			Hybrid_MinBG: func() float64 {
				if hasHybridDay {
					return hyMin
				}
				return 0
			}(),
			Hybrid_TBR70Pts: hyTBR,

			Trace: trace,
		})
	}

	// Build stratified summaries cleanly
	strataDefs := []struct {
		name string
		pred func(DayEvalResult) bool
	}{
		{"All Clean Days", func(d DayEvalResult) bool { return true }},
		{"All Holdout Days (Out-of-Sample)", func(d DayEvalResult) bool { return !d.InCalibBlock }},
		{"Stimulant Days (All)", func(d DayEvalResult) bool { return d.Stratum == "stimulant" }},
		{"Stimulant Days (Holdout)", func(d DayEvalResult) bool { return d.Stratum == "stimulant" && !d.InCalibBlock }},
		{"Non-Stimulant Days (Active Era)", func(d DayEvalResult) bool { return d.Stratum == "non_stimulant_active_era" }},
		{"Non-Stimulant Days (Active Era Holdout)", func(d DayEvalResult) bool { return d.Stratum == "non_stimulant_active_era" && !d.InCalibBlock }},
		{"Non-Stimulant Days (All)", func(d DayEvalResult) bool { return d.Stratum != "stimulant" }},
	}

	filterPtsByDaySet := func(src []rawPointSample, keep map[int]bool) []rawPointSample {
		var out []rawPointSample
		for _, p := range src {
			if keep[p.DayIdx] {
				out = append(out, p)
			}
		}
		return out
	}

	hasHybrid := len(hybridPts) > 0
	var strataSummaries []StratumSummary
	for _, sd := range strataDefs {
		keep := map[int]bool{}
		var dmDR, offDR, onDR, eDR, hyDR []float64
		var offDB, onDB, dmDB, hyDB []float64
		var actHypDays, dmHypDays, offHypDays, onHypDays, eP10HypDays, hyHypDays []bool
		actHypCnt := 0

		for idx, d := range dayResults {
			if !sd.pred(d) {
				continue
			}
			keep[idx] = true
			dmDR = append(dmDR, d.DM_RMSE)
			offDR = append(offDR, d.Off_RMSE)
			onDR = append(onDR, d.On_RMSE)
			eDR = append(eDR, d.EnKF_RMSE)
			hyDR = append(hyDR, d.Hybrid_RMSE)
			dmDB = append(dmDB, d.DM_Bias)
			offDB = append(offDB, d.Off_Bias)
			onDB = append(onDB, d.On_Bias)
			hyDB = append(hyDB, d.Hybrid_Bias)

			ah := d.ActualTBR70Pts > 0
			actHypDays = append(actHypDays, ah)
			if ah {
				actHypCnt++
			}
			dmHypDays = append(dmHypDays, d.DM_TBR70Pts > 0)
			offHypDays = append(offHypDays, d.Off_TBR70Pts > 0)
			onHypDays = append(onHypDays, d.On_TBR70Pts > 0)
			eP10HypDays = append(eP10HypDays, d.EnKF_P10HypoPt > 0)
			hyHypDays = append(hyHypDays, d.Hybrid_TBR70Pts > 0)
		}

		dmM := computeAggregateMetrics("MAP Dalla Man 2014", dmDR, filterPtsByDaySet(dmPts, keep), actHypDays, dmHypDays)
		offM := computeAggregateMetrics("ASID (G_symp = 0)", offDR, filterPtsByDaySet(offPts, keep), actHypDays, offHypDays)
		onM := computeAggregateMetrics("ASID + Stimulant PK", onDR, filterPtsByDaySet(onPts, keep), actHypDays, onHypDays)
		eM := computeAggregateMetrics("ASID + Stimulant PK (EnKF Mean)", eDR, filterPtsByDaySet(enkfPts, keep), actHypDays, eP10HypDays)
		// EnKF p10<70 alert evaluation separately stored cleanly in EnKF p10 row
		eP10M := computeAggregateMetrics("ASID + Stimulant PK (EnKF p10<70)", eDR, filterPtsByDaySet(enkfP10Pts, keep), actHypDays, eP10HypDays)

		modelsList := []AggregateModelMetrics{dmM, offM, onM, eM, eP10M}
		var pairedHybrid *PairedDeltaStats
		if hasHybrid {
			hyM := computeAggregateMetrics("ASID + Stimulant PK + Residual LSTM", hyDR, filterPtsByDaySet(hybridPts, keep), actHypDays, hyHypDays)
			modelsList = append(modelsList, hyM)
			pairedHybrid = computePairedStats("Hybrid(LSTM) minus ASID+PK", hyDR, hyDB, onDR, onDB)
		}

		strataSummaries = append(strataSummaries, StratumSummary{
			Stratum:          sd.name,
			NumDays:          len(keep),
			ActualHypoDays:   actHypCnt,
			Models:           modelsList,
			PairedStimVsOff:  computePairedStats("ASID+PK minus ASID(G_symp=0)", onDR, onDB, offDR, offDB),
			PairedStimVsDM:   computePairedStats("ASID+PK minus MAP DallaMan", onDR, onDB, dmDR, dmDB),
			PairedHybridVsOn: pairedHybrid,
		})
	}

	fmt.Printf("\n--- Evening Withdrawal (18:00-24:00) Stratified Results ---\n")
	for _, st := range strataSummaries {
		fmt.Printf("\n[%s] n=%d days (hypo evenings=%d)\n", st.Stratum, st.NumDays, st.ActualHypoDays)
		for _, m := range st.Models {
			fmt.Printf("  %-35s | RMSE=%5.1f (mean=%5.1f) | MAE=%5.1f | Bias=%+6.1f | ZoneA=%5.1f%% AB=%5.1f%% | TBR70=%.1f%%(act=%.1f%%) | EvHypo=%d/%d (FP=%d)\n",
				m.ModelName, m.PooledRMSE, m.MeanDayRMSE, m.MAE, m.Bias, m.ClarkeZoneAPct, m.ClarkeZoneABPct,
				m.PredTBR70Pct, m.ActualTBR70Pct, m.EventTP, m.EventActualHypo, m.EventFP)
		}
		if st.PairedStimVsOff != nil {
			p := st.PairedStimVsOff
			fmt.Printf("  Paired (On - Off):     dRMSE=%+.2f (improved %d/%d, t=%.2f, p=%.4f, Wilcoxon p=%.4f) | dBias=%+.2f\n",
				p.MeanDeltaRMSE, p.NumImproved, p.NumDays, p.PairedTStat, p.PairedPVal, p.WilcoxonPVal, p.MeanDeltaBias)
		}
		if st.PairedStimVsDM != nil {
			p := st.PairedStimVsDM
			fmt.Printf("  Paired (On - DM ):     dRMSE=%+.2f (improved %d/%d, t=%.2f, p=%.4f, Wilcoxon p=%.4f) | dBias=%+.2f\n",
				p.MeanDeltaRMSE, p.NumImproved, p.NumDays, p.PairedTStat, p.PairedPVal, p.WilcoxonPVal, p.MeanDeltaBias)
		}
		if st.PairedHybridVsOn != nil {
			p := st.PairedHybridVsOn
			fmt.Printf("  Paired (Hybrid - On):  dRMSE=%+.2f (improved %d/%d, t=%.2f, p=%.4f, Wilcoxon p=%.4f) | dBias=%+.2f\n",
				p.MeanDeltaRMSE, p.NumImproved, p.NumDays, p.PairedTStat, p.PairedPVal, p.WilcoxonPVal, p.MeanDeltaBias)
		}
	}

	fmt.Printf("\n--- Per-Day Evening Breakdown ---\n")
	for _, d := range dayResults {
		cal := ""
		if d.InCalibBlock {
			cal = "*"
		}
		fmt.Printf("  %s%1s (%-24s) | ActMin=%3.0f TBR=%2d | RMSE: DM=%5.1f Off=%5.1f On=%5.1f EnKF=%5.1f | Bias: DM=%+5.1f Off=%+5.1f On=%+5.1f | P10Min=%4.0f\n",
			d.Date, cal, d.Stratum, d.ActualMinBG, d.ActualTBR70Pts,
			d.DM_RMSE, d.Off_RMSE, d.On_RMSE, d.EnKF_RMSE,
			d.DM_Bias, d.Off_Bias, d.On_Bias, d.EnKF_P10MinBG)
	}
	if biphasicWithdrawal && len(dayResults) > 0 {
		var stimG18, stimG24, stimBMin, stimBMax, nonG18, nonG24 float64
		stimN, nonN := 0, 0
		stimBMin = 99.0
		for _, d := range dayResults {
			if d.Trace == nil || len(d.Trace.Glycogen) == 0 || len(d.Trace.SympEGPBoost) == 0 {
				continue
			}
			g18 := d.Trace.Glycogen[0]
			g24 := d.Trace.Glycogen[len(d.Trace.Glycogen)-1]
			if d.Stratum == "stimulant" {
				stimG18 += g18
				stimG24 += g24
				stimN++
				for _, b := range d.Trace.SympEGPBoost {
					if b < stimBMin {
						stimBMin = b
					}
					if b > stimBMax {
						stimBMax = b
					}
				}
			} else if d.Stratum == "non_stimulant_active_era" {
				nonG18 += g18
				nonG24 += g24
				nonN++
			}
		}
		fmt.Printf("\n--- Biphasic Evening M_symp & Hepatic Glycogen Diagnostics ---\n")
		if stimN > 0 {
			fmt.Printf("  Stimulant days (n=%d): mean Glycogen 18:00=%.0f -> 24:00=%.0f mg/kg | Evening M_symp range=[%.3f, %.3f]\n",
				stimN, stimG18/float64(stimN), stimG24/float64(stimN), stimBMin, stimBMax)
		}
		if nonN > 0 {
			fmt.Printf("  Non-stim active-era days (n=%d): mean Glycogen 18:00=%.0f -> 24:00=%.0f mg/kg\n",
				nonN, nonG18/float64(nonN), nonG24/float64(nonN))
		}
	}

	report := StimulantEvalReport{
		GeneratedAt:        time.Now().UTC().Format(time.RFC3339),
		Timezone:           loc.String(),
		WeightKg:           weightKg,
		ClinicalICR:        clinicalICR,
		CalibWindow:        calibWindowLabel,
		CalibDates:         calibDates,
		FirstMedDate:       firstMedDate,
		LastMedDate:        lastMedDate,
		TotalMedDoses:      len(allMeds),
		BolusDedupRemoved:  totalDedupRemoved,
		HygieneRules: map[string]interface{}{
			"min_day_cgm_buckets":       minDayCGM,
			"min_evening_cgm_buckets":   minEvCGM,
			"min_daily_carbs_g":         minCarbsG,
			"implied_icr_min_mult":      minRatioMult,
			"implied_icr_max_mult":      maxRatioMult,
			"implied_ratio_bounds_g_u":  []float64{minRatio, maxRatio},
			"evening_window_local":      "18:00-24:00",
			"burn_in_start_local_range": "00:00-06:30",
		},
		CandidateDays:      len(hygieneRecords),
		IncludedDays:       len(cleanDates),
		ExcludedDays:       len(hygieneRecords) - len(cleanDates),
		DayHygiene:         hygieneRecords,
		Calibrations:       calibrations,
		Joint5DCalibration: joint5DSummary,
		Identifiability:    identReport,
		GSympSweep:         sweepRows,
		SelectedGSymp:      bestGSymp,
		Strata:             strataSummaries,
		DailyResults:       dayResults,
		ReferencePKCurve:   simulateReference24hPK(weightKg, bestGSymp, bestGWithdraw, bestNHGUInhib),
	}

	if exportJSONPath != "" {
		raw, err := json.MarshalIndent(report, "", "  ")
		if err != nil {
			log.Fatalf("marshal report json: %v", err)
		}
		if err := os.WriteFile(exportJSONPath, raw, 0644); err != nil {
			log.Fatalf("write json %s: %v", exportJSONPath, err)
		}
		fmt.Printf("\nExported stimulant eval JSON to %s\n", exportJSONPath)
	}

	if exportCSVPath != "" {
		if err := writeStimulantCSV(exportCSVPath, dayResults); err != nil {
			log.Fatalf("write csv %s: %v", exportCSVPath, err)
		}
		fmt.Printf("Exported stimulant eval CSV to %s\n", exportCSVPath)
	}
}

func writeStimulantCSV(path string, rows []DayEvalResult) error {
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	defer f.Close()
	w := csv.NewWriter(f)
	defer w.Flush()

	header := []string{
		"date", "stratum", "in_calib_block", "stimulant_dose_mg", "stimulant_hour",
		"anchor_bg", "actual_min_bg", "actual_mean_bg", "actual_end_bg", "actual_tbr70_pts", "num_evening_pts",
		"mean_evening_sigma", "end_evening_sigma",
		"dm_rmse", "dm_mae", "dm_bias", "dm_clarke_a_pct", "dm_min_bg", "dm_tbr70_pts",
		"asid_off_rmse", "asid_off_mae", "asid_off_bias", "asid_off_clarke_a_pct", "asid_off_min_bg", "asid_off_tbr70_pts",
		"asid_on_rmse", "asid_on_mae", "asid_on_bias", "asid_on_clarke_a_pct", "asid_on_min_bg", "asid_on_tbr70_pts",
		"enkf_on_rmse", "enkf_on_bias", "enkf_on_clarke_a_pct", "enkf_on_p10_min_bg", "enkf_on_p10_below70_pts",
	}
	if err := w.Write(header); err != nil {
		return err
	}
	fmtF := func(v float64, prec int) string { return strconv.FormatFloat(v, 'f', prec, 64) }
	for _, r := range rows {
		rec := []string{
			r.Date, r.Stratum, strconv.FormatBool(r.InCalibBlock), fmtF(r.StimulantDoseMg, 1), fmtF(r.StimulantHour, 2),
			fmtF(r.AnchorBG, 1), fmtF(r.ActualMinBG, 1), fmtF(r.ActualMeanBG, 1), fmtF(r.ActualEndBG, 1),
			strconv.Itoa(r.ActualTBR70Pts), strconv.Itoa(r.NumEvPts),
			fmtF(r.MeanEvSigma, 4), fmtF(r.EndEvSigma, 4),
			fmtF(r.DM_RMSE, 2), fmtF(r.DM_MAE, 2), fmtF(r.DM_Bias, 2), fmtF(r.DM_ClarkeA, 1), fmtF(r.DM_MinBG, 1), strconv.Itoa(r.DM_TBR70Pts),
			fmtF(r.Off_RMSE, 2), fmtF(r.Off_MAE, 2), fmtF(r.Off_Bias, 2), fmtF(r.Off_ClarkeA, 1), fmtF(r.Off_MinBG, 1), strconv.Itoa(r.Off_TBR70Pts),
			fmtF(r.On_RMSE, 2), fmtF(r.On_MAE, 2), fmtF(r.On_Bias, 2), fmtF(r.On_ClarkeA, 1), fmtF(r.On_MinBG, 1), strconv.Itoa(r.On_TBR70Pts),
			fmtF(r.EnKF_RMSE, 2), fmtF(r.EnKF_Bias, 2), fmtF(r.EnKF_ClarkeA, 1), fmtF(r.EnKF_P10MinBG, 1), strconv.Itoa(r.EnKF_P10HypoPt),
		}
		if err := w.Write(rec); err != nil {
			return err
		}
	}
	return w.Error()
}
