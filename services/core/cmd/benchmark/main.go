package main

import (
	"database/sql"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"math"
	"os"
	"sort"
	"strings"
	"time"

	"betadaemon/core/filter"
	"betadaemon/core/model"
	"betadaemon/core/model/stubbington"
	"betadaemon/core/mpc"
	"betadaemon/core/optimizer"
	"betadaemon/core/solver"

	_ "github.com/mattn/go-sqlite3"
)

type Bucket struct {
	Time          time.Time
	Step          mpc.TimeStep
	HasBG         bool
	HasMeal       bool
	HasBolus      bool
	SiteAgeHours  float64
	SensorAgeHours float64
}

type MedDose struct {
	Timestamp time.Time
	IsXR      bool
	DoseMg    float64
}

type EvalPoint struct {
	Pred   float64
	Actual float64
}

type HorizonStats struct {
	Points []EvalPoint
}

func parseFlexibleTime(s string) (time.Time, error) {
	s = strings.TrimSpace(s)
	layouts := []string{
		time.RFC3339Nano,
		time.RFC3339,
		"2006-01-02 15:04:05.999999999Z07:00",
		"2006-01-02 15:04:05.999999999-07:00",
		"2006-01-02 15:04:05Z07:00",
		"2006-01-02 15:04:05-07:00",
		"2006-01-02 15:04:05.999999999",
		"2006-01-02 15:04:05",
	}
	for _, layout := range layouts {
		if t, err := time.Parse(layout, s); err == nil {
			return t.UTC(), nil
		}
	}
	return time.Time{}, fmt.Errorf("cannot parse time %q", s)
}

func loadTimeline(db *sql.DB, start, end time.Time) ([]Bucket, []MedDose, error) {
	numBuckets := int(end.Sub(start).Minutes() / 5)
	buckets := make([]Bucket, numBuckets)
	for i := 0; i < numBuckets; i++ {
		t := start.Add(time.Duration(i*5) * time.Minute)
		hour := float64(t.Hour()) + float64(t.Minute())/60.0
		buckets[i] = Bucket{
			Time: t,
			Step: mpc.TimeStep{
				Timestamp: t.Format(time.RFC3339),
				TimeSin:   math.Sin(2.0 * math.Pi * hour / 24.0),
				TimeCos:   math.Cos(2.0 * math.Pi * hour / 24.0),
			},
		}
	}

	idxOf := func(t time.Time) int {
		if t.Before(start) || !t.Before(end) {
			return -1
		}
		return int(t.Sub(start).Minutes() / 5.0)
	}

	// 1. BG readings (average per 5-min bucket, keep HasBG=false when missing)
	bgSum := make([]float64, numBuckets)
	bgCnt := make([]int, numBuckets)
	rows, err := db.Query(`SELECT timestamp, value_mgdl FROM bg_readings WHERE datetime(timestamp) >= datetime(?) AND datetime(timestamp) < datetime(?) ORDER BY datetime(timestamp) ASC`,
		start.Format("2006-01-02 15:04:05"), end.Format("2006-01-02 15:04:05"))
	if err != nil {
		return nil, nil, err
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
			buckets[i].Step.BGError = bgSum[i] / float64(bgCnt[i])
		}
	}

	// 2. Basal rates (forward-filled from latest prior entry)
	type basalEntry struct {
		t    time.Time
		rate float64
	}
	var basals []basalEntry
	rows, err = db.Query(`SELECT timestamp, rate_u_hr FROM basal_rates WHERE datetime(timestamp) < datetime(?) ORDER BY datetime(timestamp) ASC`,
		end.Format("2006-01-02 15:04:05"))
	if err != nil {
		return nil, nil, err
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

	// 3. Insulin boluses
	rows, err = db.Query(`SELECT timestamp, units FROM insulin_doses WHERE datetime(timestamp) >= datetime(?) AND datetime(timestamp) < datetime(?) ORDER BY datetime(timestamp) ASC`,
		start.Format("2006-01-02 15:04:05"), end.Format("2006-01-02 15:04:05"))
	if err != nil {
		return nil, nil, err
	}
	for rows.Next() {
		var tsStr string
		var units float64
		if err := rows.Scan(&tsStr, &units); err == nil && units > 0 {
			if t, err := parseFlexibleTime(tsStr); err == nil {
				if idx := idxOf(t); idx >= 0 {
					buckets[idx].Step.ActiveInsulin += units
					buckets[idx].HasBolus = true
				}
			}
		}
	}
	rows.Close()

	// 4. Meals (raw bucket first, then spread + compute TimeSinceMeal matching history.go)
	type rawMeal struct {
		carbs, fat, protein, sugar, fiber, giWeighted float64
	}
	rawMeals := make([]rawMeal, numBuckets)
	rows, err = db.Query(`SELECT timestamp, carbs_g, fat_g, protein_g, sugar_g, fiber_g, glycemic_index FROM meals WHERE datetime(timestamp) >= datetime(?) AND datetime(timestamp) < datetime(?) ORDER BY datetime(timestamp) ASC`,
		start.Format("2006-01-02 15:04:05"), end.Format("2006-01-02 15:04:05"))
	if err != nil {
		return nil, nil, err
	}
	for rows.Next() {
		var tsStr string
		var c, f, p, su, fi, gi float64
		if err := rows.Scan(&tsStr, &c, &f, &p, &su, &fi, &gi); err == nil {
			if t, err := parseFlexibleTime(tsStr); err == nil {
				if idx := idxOf(t); idx >= 0 {
					rawMeals[idx].carbs += c
					rawMeals[idx].fat += f
					rawMeals[idx].protein += p
					rawMeals[idx].sugar += su
					rawMeals[idx].fiber += fi
					rawMeals[idx].giWeighted += c * gi
					if c > 0 {
						buckets[idx].HasMeal = true
					}
				}
			}
		}
	}
	rows.Close()

	lastMealTime := start.Add(-12 * time.Hour)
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
	rows, err = db.Query(`SELECT timestamp, steps FROM activity_data WHERE datetime(timestamp) >= datetime(?) AND datetime(timestamp) < datetime(?) ORDER BY datetime(timestamp) ASC`,
		start.Format("2006-01-02 15:04:05"), end.Format("2006-01-02 15:04:05"))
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

	// 6. Site and sensor changes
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

	// 7. Medication doses (including 48h prior for XR PK tail)
	var meds []MedDose
	medStart := start.Add(-48 * time.Hour)
	rows, err = db.Query(`SELECT timestamp, medication, dose_mg FROM medication_doses WHERE datetime(timestamp) >= datetime(?) AND datetime(timestamp) < datetime(?) ORDER BY datetime(timestamp) ASC`,
		medStart.Format("2006-01-02 15:04:05"), end.Format("2006-01-02 15:04:05"))
	if err == nil {
		for rows.Next() {
			var tsStr, medName string
			var doseMg float64
			if err := rows.Scan(&tsStr, &medName, &doseMg); err == nil && doseMg > 0 {
				if t, err := parseFlexibleTime(tsStr); err == nil {
					meds = append(meds, MedDose{
						Timestamp: t,
						IsXR:      medName == "adderall_xr",
						DoseMg:    doseMg,
					})
				}
			}
		}
		rows.Close()
	}

	return buckets, meds, nil
}

type ModelKind int

const (
	ModelDallaMan2014 ModelKind = iota
	ModelStubISM100
	ModelStubISM058
	ModelStubAutoBasal
)

func newModel(kind ModelKind, weight float64, startBucket Bucket) solver.Model {
	anchor := 110.0
	basal := startBucket.Step.BasalRateUHr
	tsm := startBucket.Step.TimeSinceMeal
	if kind == ModelDallaMan2014 {
		m := model.NewBaselineUvaPadovaModel(weight, anchor, basal, tsm)
		m.InjectBG(startBucket.Step.BGError)
		return m
	}
	sm := stubbington.NewStubbingtonModel(weight, anchor, basal, tsm)
	sm.SiteAgeHours = startBucket.SiteAgeHours
	sm.SensorAgeHours = startBucket.SensorAgeHours
	switch kind {
	case ModelStubISM058:
		sm.Params.ISM = 0.58
		sm.ApplyTuning([]float64{0.58, 1.0, 1.0, 1.0, 1.0, 0.0, 1.0, 1.0, 1.5, 1.0, 0.01, 0.02, 0.0, 1.0, 0.15, 1.0, 1.0, 1.0})
	case ModelStubAutoBasal:
		sm.EnableAutoBasal = true
		sm.AutoBasalGain = 1.5
	}
	sm.InjectBG(startBucket.Step.BGError)
	return sm
}

func stepBucket(m solver.Model, b Bucket, meds []MedDose, medIdx *int, adaptEGP bool, recentBGs *[]float64) {
	m.SetBasalRate(b.Step.BasalRateUHr)
	m.SetTimeSinceMeal(b.Step.TimeSinceMeal)
	wallHour := float64(b.Time.Hour()) + float64(b.Time.Minute())/60.0
	m.SetWallClockHour(wallHour)

	if sm, ok := m.(*stubbington.StubbingtonModel); ok {
		sm.SiteAgeHours = b.SiteAgeHours
		sm.SensorAgeHours = b.SensorAgeHours
	}

	if mm, ok := m.(solver.MetabolicModel); ok {
		bucketEnd := b.Time.Add(5 * time.Minute)
		for *medIdx < len(meds) && meds[*medIdx].Timestamp.Before(bucketEnd) {
			if !meds[*medIdx].Timestamp.Before(b.Time) {
				mm.AddStimulantDose(meds[*medIdx].DoseMg, meds[*medIdx].IsXR)
			}
			*medIdx++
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

	if adaptEGP && b.HasBG {
		*recentBGs = append(*recentBGs, b.Step.BGError)
		if len(*recentBGs) > 6 {
			*recentBGs = (*recentBGs)[1:]
		}
		if mm, ok := m.(solver.MetabolicModel); ok {
			mm.AdaptEGPFromBGs(*recentBGs, b.Step.TimeSinceMeal)
		}
	}

	for t := 0.0; t < 5.0; t += 1.0 {
		next := solver.Integrate(t, m.GetStateVector(), 1.0, m.Equations)
		m.SetStateVector(next)
	}
}

func summarize(title string, horizons []int, stats map[int]*HorizonStats) {
	fmt.Printf("\n=== %s ===\n", title)
	for _, h := range horizons {
		pts := stats[h].Points
		if len(pts) == 0 {
			continue
		}
		var sumAE, sumSE, sumARD, sumBias float64
		within20 := 0
		hypoTotal := 0
		hypoMiss := 0
		for _, p := range pts {
			err := p.Pred - p.Actual
			sumAE += math.Abs(err)
			sumSE += err * err
			sumARD += math.Abs(err) / p.Actual
			sumBias += err
			if p.Actual < 100.0 {
				if math.Abs(err) <= 20.0 {
					within20++
				}
			} else if math.Abs(err)/p.Actual <= 0.20 {
				within20++
			}
			if p.Actual < 70.0 {
				hypoTotal++
				if p.Pred >= 80.0 {
					hypoMiss++
				}
			}
		}
		n := float64(len(pts))
		hypoStr := "n/a"
		if hypoTotal > 0 {
			hypoStr = fmt.Sprintf("%5.1f%% (%d/%d)", 100.0*float64(hypoMiss)/float64(hypoTotal), hypoMiss, hypoTotal)
		}
		fmt.Printf("  +%3dmin (n=%4d): MAE=%5.1f | RMSE=%5.1f | MARD=%5.1f%% | Bias=%+6.1f | ±20/20%%=%5.1f%% | Hypo(<70) pred>=80: %s\n",
			h*5, len(pts), sumAE/n, math.Sqrt(sumSE/n), 100.0*sumARD/n, sumBias/n, 100.0*float64(within20)/n, hypoStr)
	}
}

type FingerstickMetric struct {
	IntervalHours int     `json:"interval_hours"`
	Method        string  `json:"method"`
	N             int     `json:"n"`
	MAE           float64 `json:"mae"`
	RMSE          float64 `json:"rmse"`
	MARD          float64 `json:"mard"`
	Bias          float64 `json:"bias"`
	Within20Pct   float64 `json:"within20_pct"`
}

type EnKFSampleCone struct {
	Hours            []float64  `json:"hours"`
	ActualBG         []*float64 `json:"actual_bg"`
	EnKFMean         []float64  `json:"enkf_mean"`
	EnKFLow          []float64  `json:"enkf_low"`
	EnKFHigh         []float64  `json:"enkf_high"`
	FingerstickHours []float64  `json:"fingerstick_hours"`
	FingerstickBG    []float64  `json:"fingerstick_bg"`
}

type ModelWindowSummary struct {
	Name    string  `json:"name"`
	N       int     `json:"n"`
	RMSE    float64 `json:"rmse"`
	Bias    float64 `json:"bias"`
	ZoneA   float64 `json:"zone_a"`
	Peak    float64 `json:"peak,omitempty"`
	End     float64 `json:"end,omitempty"`
}

type Figure1Report struct {
	Hours        []float64            `json:"hours"`
	ActualBG     []float64            `json:"actual_bg"`
	DallaManBG   []float64            `json:"dalla_man_bg"`
	StubbingtonBG []float64           `json:"stubbington_bg"`
	Summaries    []ModelWindowSummary `json:"summaries"`
}

type WalkForwardRow struct {
	Name               string    `json:"name"`
	Params             []float64 `json:"params"`
	June6hCGMRMSE      float64   `json:"june_6h_cgm_rmse"`
	June2hFingerRMSE   float64   `json:"june_2h_finger_rmse"`
	June2hFingerMAE    float64   `json:"june_2h_finger_mae"`
	June2hFingerBias   float64   `json:"june_2h_finger_bias"`
	June2hWithin20Pct  float64   `json:"june_2h_within20_pct"`
}

type CorrectionModelRow struct {
	Name     string  `json:"name"`
	MeanISF  float64 `json:"mean_isf"`
	Bias     float64 `json:"bias"`
	RMSE     float64 `json:"rmse"`
}

type CorrectionReport struct {
	N            int                  `json:"n"`
	ActualMeanISF float64             `json:"actual_mean_isf"`
	Models       []CorrectionModelRow `json:"models"`
}

type PaperBenchmarkReport struct {
	Figure1             Figure1Report                  `json:"figure1"`
	CaseStudies         []ModelWindowSummary           `json:"case_studies"`
	FingerstickMay      map[string]FingerstickMetric   `json:"fingerstick_may"`
	FingerstickJune     map[string]FingerstickMetric   `json:"fingerstick_june"`
	EnKFSampleCone      EnKFSampleCone                 `json:"enkf_sample_cone"`
	WalkForward         []WalkForwardRow               `json:"walk_forward"`
	IsolatedCorrections CorrectionReport               `json:"isolated_corrections"`
}

func runEraBenchmark(db *sql.DB, label string, start, end time.Time, weight float64, captureSample bool) (map[string]FingerstickMetric, EnKFSampleCone) {
	fsReport := make(map[string]FingerstickMetric)
	var sampleCone EnKFSampleCone
	buckets, meds, err := loadTimeline(db, start, end)
	if err != nil {
		log.Fatalf("load timeline (%s): %v", label, err)
	}
	fmt.Printf("\n====================================================================\n")
	fmt.Printf("ERA: %s (%d buckets, %d meds)\n", label, len(buckets), len(meds))
	fmt.Printf("====================================================================\n", )

	const ctxSteps = 24  // 2h context burn-in
	const evalSteps = 72 // 6h open-loop eval
	horizons := []int{6, 12, 24, 48, 72}

	configs := []struct {
		name string
		kind ModelKind
	}{
		{"Baseline Dalla Man 2014", ModelDallaMan2014},
		{"Stubbington Phase 1C (Pure Physics, ISM=1.00)", ModelStubISM100},
		{"Stubbington Phase 1C (Pure Physics, ISM=0.58)", ModelStubISM058},
	}

	for _, cfg := range configs {
		allStats := map[int]*HorizonStats{}
		fastStats := map[int]*HorizonStats{}
		mealStats := map[int]*HorizonStats{}
		for _, h := range horizons {
			allStats[h] = &HorizonStats{}
			fastStats[h] = &HorizonStats{}
			mealStats[h] = &HorizonStats{}
		}

		// Sample every 6 steps (30 minutes)
		for t0Idx := ctxSteps; t0Idx+evalSteps < len(buckets); t0Idx += 6 {
			anchor := buckets[t0Idx-1]
			if !anchor.HasBG || !buckets[t0Idx-ctxSteps].HasBG {
				continue
			}

			m := newModel(cfg.kind, weight, buckets[t0Idx-ctxSteps])
			medIdx := 0
			var recentBGs []float64

			for i := t0Idx - ctxSteps; i < t0Idx; i++ {
				stepBucket(m, buckets[i], meds, &medIdx, true, &recentBGs)
			}

			rate := 0.0
			if buckets[t0Idx-3].HasBG && buckets[t0Idx-1].HasBG {
				rate = (buckets[t0Idx-1].Step.BGError - buckets[t0Idx-3].Step.BGError) / 10.0
			}
			if mm, ok := m.(solver.MetabolicModel); ok {
				mm.InjectBGWithRate(anchor.Step.BGError, rate)
				mm.SetEGPOffset(0.0)
			} else {
				m.InjectBG(anchor.Step.BGError)
			}

			preds := make([]float64, evalSteps+1)
			preds[0] = m.GetBG()
			for s := 1; s <= evalSteps; s++ {
				stepBucket(m, buckets[t0Idx+s-1], meds, &medIdx, false, &recentBGs)
				preds[s] = m.GetBG()
			}

			hadPriorEvent2h := false
			for i := t0Idx - 24; i < t0Idx; i++ {
				if buckets[i].HasMeal || buckets[i].HasBolus {
					hadPriorEvent2h = true
					break
				}
			}
			hadMeal1h := false
			for i := t0Idx - 12; i < t0Idx; i++ {
				if buckets[i].HasMeal {
					hadMeal1h = true
					break
				}
			}

			for _, h := range horizons {
				target := buckets[t0Idx+h-1]
				if !target.HasBG {
					continue
				}
				pt := EvalPoint{Pred: preds[h], Actual: target.Step.BGError}
				allStats[h].Points = append(allStats[h].Points, pt)

				eventInEval := false
				for k := t0Idx; k < t0Idx+h; k++ {
					if buckets[k].HasMeal || buckets[k].HasBolus {
						eventInEval = true
						break
					}
				}
				if !eventInEval && !hadPriorEvent2h {
					fastStats[h].Points = append(fastStats[h].Points, pt)
				} else if !eventInEval && hadMeal1h {
					mealStats[h].Points = append(mealStats[h].Points, pt)
				}
			}
		}

		summarize(cfg.name+" — ALL WINDOWS", horizons, allStats)
		summarize(cfg.name+" — FASTING ONLY", horizons, fastStats)
		summarize(cfg.name+" — POST-MEAL", horizons, mealStats)
	}

	// Simulate Fingerstick-Anchored Replay (zero CGM between fingersticks!)
	for _, intervalMin := range []int{120, 240} {
		intervalSteps := intervalMin / 5
		for _, cfg := range []struct {
			name string
			kind ModelKind
		}{
			{"Stubbington Phase 1C (ISM=1.00)", ModelStubISM100},
			{"Stubbington Phase 1C (ISM=0.58)", ModelStubISM058},
		} {
			startIdx := 0
			for startIdx < len(buckets) && !buckets[startIdx].HasBG {
				startIdx++
			}
			if startIdx >= len(buckets) {
				continue
			}
			m := newModel(cfg.kind, weight, buckets[startIdx])
			medIdx := 0
			var recentBGs []float64
			var pts []EvalPoint
			stepsSinceFingerstick := 0

			for i := startIdx; i < len(buckets); i++ {
				stepBucket(m, buckets[i], meds, &medIdx, false, &recentBGs)
				if buckets[i].HasBG {
					pts = append(pts, EvalPoint{Pred: m.GetBG(), Actual: buckets[i].Step.BGError})
				}
				stepsSinceFingerstick++
				if stepsSinceFingerstick >= intervalSteps && buckets[i].HasBG {
					m.InjectBG(buckets[i].Step.BGError)
					stepsSinceFingerstick = 0
				}
			}
			var sumAE, sumSE, sumARD, sumBias float64
			within20, hypoTot, hypoMiss := 0, 0, 0
			for _, p := range pts {
				err := p.Pred - p.Actual
				sumAE += math.Abs(err)
				sumSE += err * err
				sumARD += math.Abs(err) / p.Actual
				sumBias += err
				if p.Actual < 100.0 {
					if math.Abs(err) <= 20.0 {
						within20++
					}
				} else if math.Abs(err)/p.Actual <= 0.20 {
					within20++
				}
				if p.Actual < 70.0 {
					hypoTot++
					if p.Pred >= 80.0 {
						hypoMiss++
					}
				}
			}
			n := float64(len(pts))
			hypoStr := "n/a"
			if hypoTot > 0 {
				hypoStr = fmt.Sprintf("%.1f%% (%d/%d)", 100.0*float64(hypoMiss)/float64(hypoTot), hypoMiss, hypoTot)
			}
			fmt.Printf("  [Fingerstick %dh | %s] n=%d | MAE=%.1f | RMSE=%.1f | MARD=%.1f%% | Bias=%+.1f | ±20/20%%=%.1f%% | Hypo miss: %s\n",
				intervalMin/60, cfg.name, len(pts), sumAE/n, math.Sqrt(sumSE/n), 100.0*sumARD/n, sumBias/n, 100.0*float64(within20)/n, hypoStr)
			if cfg.kind == ModelStubISM100 {
				key := fmt.Sprintf("%dh_hardsnap", intervalMin/60)
				fsReport[key] = FingerstickMetric{
					IntervalHours: intervalMin / 60,
					Method:        "Hard-Snap",
					N:             len(pts),
					MAE:           sumAE / n,
					RMSE:          math.Sqrt(sumSE / n),
					MARD:          100.0 * sumARD / n,
					Bias:          sumBias / n,
					Within20Pct:   100.0 * float64(within20) / n,
				}
			}
		}

		// Compare deterministic Square-Root EnKF across the same fingerstick interval
		startIdx := 0
		for startIdx < len(buckets) && !buckets[startIdx].HasBG {
			startIdx++
		}
		if startIdx < len(buckets) {
			b0 := buckets[startIdx]
			defaultParams := optimizer.DefaultStubbingtonParams()
			enkf := filter.NewEnKF(weight, b0.Step.BasalRateUHr, b0.Step.TimeSinceMeal, b0.Step.BGError, defaultParams, false)
			medIdx := 0
			type enkfPt struct {
				Pred, Low, Actual float64
			}
			var pts []enkfPt
			stepsSinceFingerstick := 0
			sampleStart := startIdx + 288
			sampleEnd := sampleStart + 144

			for i := startIdx; i < len(buckets); i++ {
				b := buckets[i]
				enkf.SetAges(b.SiteAgeHours, b.SensorAgeHours)
				bucketEnd := b.Time.Add(5 * time.Minute)
				for medIdx < len(meds) && meds[medIdx].Timestamp.Before(bucketEnd) {
					if !meds[medIdx].Timestamp.Before(b.Time) {
						enkf.AddStimulantDose(meds[medIdx].DoseMg, meds[medIdx].IsXR)
					}
					medIdx++
				}
				act := b.Step.StepRate / 120.0
				if act > 1.0 {
					act = 1.0
				}
				enkf.PredictStep(b.Step, b.Time, act)
				predMean, predLow, predHigh, _, _ := enkf.Summary("fingerstick")
				if b.HasBG {
					pts = append(pts, enkfPt{Pred: predMean, Low: predLow, Actual: b.Step.BGError})
				}
				didAssimilate := false
				stepsSinceFingerstick++
				if stepsSinceFingerstick >= intervalSteps && b.HasBG {
					enkf.AssimilateObservation(b.Step.BGError, "fingerstick")
					didAssimilate = true
					stepsSinceFingerstick = 0
					predMean, predLow, predHigh, _, _ = enkf.Summary("fingerstick")
				}
				if captureSample && intervalMin == 120 && i >= sampleStart && i < sampleEnd {
					hr := float64(i-sampleStart) * 5.0 / 60.0
					sampleCone.Hours = append(sampleCone.Hours, hr)
					var actPtr *float64
					if b.HasBG {
						v := b.Step.BGError
						actPtr = &v
					}
					sampleCone.ActualBG = append(sampleCone.ActualBG, actPtr)
					sampleCone.EnKFMean = append(sampleCone.EnKFMean, predMean)
					sampleCone.EnKFLow = append(sampleCone.EnKFLow, predLow)
					sampleCone.EnKFHigh = append(sampleCone.EnKFHigh, predHigh)
					if didAssimilate {
						sampleCone.FingerstickHours = append(sampleCone.FingerstickHours, hr)
						sampleCone.FingerstickBG = append(sampleCone.FingerstickBG, b.Step.BGError)
					}
				}
			}

			var sumAE, sumSE, sumARD, sumBias float64
			within20, hypoTot, hypoMiss, coneCatch := 0, 0, 0, 0
			for _, p := range pts {
				err := p.Pred - p.Actual
				sumAE += math.Abs(err)
				sumSE += err * err
				sumARD += math.Abs(err) / p.Actual
				sumBias += err
				if p.Actual < 100.0 {
					if math.Abs(err) <= 20.0 {
						within20++
					}
				} else if math.Abs(err)/p.Actual <= 0.20 {
					within20++
				}
				if p.Actual < 70.0 {
					hypoTot++
					if p.Pred >= 80.0 {
						hypoMiss++
					}
					if p.Low < 75.0 {
						coneCatch++
					}
				}
			}
			n := float64(len(pts))
			hypoStr := "n/a"
			coneStr := "n/a"
			if hypoTot > 0 {
				hypoStr = fmt.Sprintf("%.1f%% (%d/%d)", 100.0*float64(hypoMiss)/float64(hypoTot), hypoMiss, hypoTot)
				coneStr = fmt.Sprintf("%.1f%% (%d/%d)", 100.0*float64(coneCatch)/float64(hypoTot), coneCatch, hypoTot)
			}
			fmt.Printf("  [Fingerstick %dh | Stubbington EnKF] n=%d | MAE=%.1f | RMSE=%.1f | MARD=%.1f%% | Bias=%+.1f | ±20/20%%=%.1f%% | Hypo miss: %s | Cone(<75) recall: %s\n",
				intervalMin/60, len(pts), sumAE/n, math.Sqrt(sumSE/n), 100.0*sumARD/n, sumBias/n, 100.0*float64(within20)/n, hypoStr, coneStr)
			key := fmt.Sprintf("%dh_enkf", intervalMin/60)
			fsReport[key] = FingerstickMetric{
				IntervalHours: intervalMin / 60,
				Method:        "Square-Root EnKF",
				N:             len(pts),
				MAE:           sumAE / n,
				RMSE:          math.Sqrt(sumSE / n),
				MARD:          100.0 * sumARD / n,
				Bias:          sumBias / n,
				Within20Pct:   100.0 * float64(within20) / n,
			}
		}
	}
	return fsReport, sampleCone
}

func main() {
	exportJSON := flag.String("export-json", "", "optional path to write structured benchmark JSON report")
	exportCSV := flag.String("export-csv", "", "optional path to write per-day stimulant eval CSV")
	stimulantEval := flag.Bool("stimulant-eval", false, "run locked Extension 29 evening withdrawal benchmark")
	calibDates := flag.String("calib-dates", "", "optional comma-separated YYYY-MM-DD local dates for multi-stratum calibration (default: locked 2026-05-22..2026-05-25)")
	jointGSymp := flag.Bool("joint-gsymp", false, "also run 5D joint CMA-ES (ISM,GER,EGP,Ktr,G_symp) + Laplace Hessian identifiability analysis")
	biphasicWithdrawal := flag.Bool("biphasic-withdrawal", false, "enable biphasic evening stimulant withdrawal (G_withdraw, tau=240m) in joint 6D calibration")
	nhguInhib := flag.Float64("nhgu-inhib", 0.0, "sympathetic NHGU inhibition coefficient in biphasic mode (default 0.0)")
	lstmMode := flag.String("lstm-mode", "", "leak-free residual LSTM evaluation mode: 'lodo' or 'locked' (empty = disabled)")
	pythonBin := flag.String("python-bin", "../../services/ml/venv/bin/python", "Python interpreter with PyTorch for offline_eval.py")
	lstmDatasetOut := flag.String("lstm-dataset-out", "", "optional path to export causal 13-feature residual LSTM dataset JSON and exit")
	lstmPredsIn := flag.String("lstm-preds-in", "", "optional path to precomputed offline_eval.py predictions JSON for hybrid arm scoring")
	dbPath := flag.String("db", "../../data/betadaemon.db", "path to SQLite database (opened read-only)")
	tzName := flag.String("tz", "America/Chicago", "IANA local timezone for evening window alignment")
	flag.Parse()

	dsn := fmt.Sprintf("file:%s?mode=ro", *dbPath)
	db, err := sql.Open("sqlite3", dsn)
	if err != nil {
		log.Fatalf("open db: %v", err)
	}
	defer db.Close()

	if *stimulantEval {
		runStimulantWithdrawalBenchmark(db, *tzName, *exportJSON, *exportCSV, *calibDates, *jointGSymp, *biphasicWithdrawal, *nhguInhib, *lstmMode, *pythonBin, *lstmDatasetOut, *lstmPredsIn)
		return
	}

	const weight = 81.87
	fig1, csSummary := runPaperAndCaseStudyBenchmark(db, weight)
	fsMay, sampleCone := runEraBenchmark(db, "May 24-28, 2026 (Case Studies Era — 27 meals)",
		time.Date(2026, 5, 24, 0, 0, 0, 0, time.UTC),
		time.Date(2026, 5, 29, 0, 0, 0, 0, time.UTC), weight, true)
	fsJune, _ := runEraBenchmark(db, "June 1-10, 2026 (Active Stubbington Logging — 42 meals)",
		time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC),
		time.Date(2026, 6, 11, 0, 0, 0, 0, time.UTC), weight, false)

	corrReport := isolatedCorrectionReplay(db, weight)
	wfRows := runWalkForwardMAPBenchmark(db, weight)

	if *exportJSON != "" {
		report := PaperBenchmarkReport{
			Figure1:             fig1,
			CaseStudies:         csSummary,
			FingerstickMay:      fsMay,
			FingerstickJune:     fsJune,
			EnKFSampleCone:      sampleCone,
			WalkForward:         wfRows,
			IsolatedCorrections: corrReport,
		}
		raw, err := json.MarshalIndent(report, "", "  ")
		if err != nil {
			log.Fatalf("marshal benchmark json: %v", err)
		}
		if err := os.WriteFile(*exportJSON, raw, 0644); err != nil {
			log.Fatalf("write benchmark json: %v", err)
		}
		fmt.Printf("\nExported benchmark results JSON to %s\n", *exportJSON)
	}
}

func bucketsToTimelineSteps(buckets []Bucket, sparseFingerstick bool) []mpc.TimeStep {
	// 6 daily fingerstick target slots (07:00, 12:00, 14:00, 18:00, 20:30, 23:00 UTC)
	slotSet := map[int]bool{
		7 * 12:    true,
		12 * 12:   true,
		14 * 12:   true,
		18 * 12:   true,
		20*12 + 6: true,
		23 * 12:   true,
	}
	steps := make([]mpc.TimeStep, len(buckets))
	firstKept := false
	for i, b := range buckets {
		s := b.Step
		s.HasBG = b.HasBG && s.BGError > 0
		if !s.HasBG {
			s.BGError = 0
			s.BGSource = ""
		} else if sparseFingerstick {
			todStep := i % 288
			if !firstKept || slotSet[todStep] {
				s.BGSource = "fingerstick"
				firstKept = true
			} else {
				s.HasBG = false
				s.BGError = 0
				s.BGSource = ""
			}
		} else {
			s.BGSource = "cgm"
		}
		steps[i] = s
	}
	return steps
}

func evalEnKF2h(weight float64, buckets []Bucket, meds []MedDose, params []float64) (rmse, mae, bias, within20Pct float64) {
	startIdx := 0
	for startIdx < len(buckets) && !buckets[startIdx].HasBG {
		startIdx++
	}
	if startIdx >= len(buckets) {
		return 0, 0, 0, 0
	}
	b0 := buckets[startIdx]
	enkf := filter.NewEnKF(weight, b0.Step.BasalRateUHr, b0.Step.TimeSinceMeal, b0.Step.BGError, params, false)
	medIdx := 0
	var pts []EvalPoint
	stepsSince := 0
	for i := startIdx; i < len(buckets); i++ {
		b := buckets[i]
		enkf.SetAges(b.SiteAgeHours, b.SensorAgeHours)
		bucketEnd := b.Time.Add(5 * time.Minute)
		for medIdx < len(meds) && meds[medIdx].Timestamp.Before(bucketEnd) {
			if !meds[medIdx].Timestamp.Before(b.Time) {
				enkf.AddStimulantDose(meds[medIdx].DoseMg, meds[medIdx].IsXR)
			}
			medIdx++
		}
		act := b.Step.StepRate / 120.0
		if act > 1.0 {
			act = 1.0
		}
		enkf.PredictStep(b.Step, b.Time, act)
		if b.HasBG {
			predMean, _, _, _, _ := enkf.Summary("fingerstick")
			pts = append(pts, EvalPoint{Pred: predMean, Actual: b.Step.BGError})
		}
		stepsSince++
		if stepsSince >= 24 && b.HasBG {
			enkf.AssimilateObservation(b.Step.BGError, "fingerstick")
			stepsSince = 0
		}
	}
	if len(pts) == 0 {
		return 0, 0, 0, 0
	}
	var sumAE, sumSE, sumBias float64
	w20 := 0
	for _, p := range pts {
		e := p.Pred - p.Actual
		sumAE += math.Abs(e)
		sumSE += e * e
		sumBias += e
		if p.Actual < 100 {
			if math.Abs(e) <= 20 {
				w20++
			}
		} else if math.Abs(e)/p.Actual <= 0.20 {
			w20++
		}
	}
	n := float64(len(pts))
	return math.Sqrt(sumSE / n), sumAE / n, sumBias / n, 100.0 * float64(w20) / n
}

func bucketsTo2hFingerstickSteps(buckets []Bucket) []mpc.TimeStep {
	steps := make([]mpc.TimeStep, len(buckets))
	since := 24
	for i, b := range buckets {
		s := b.Step
		if b.HasBG && s.BGError > 0 && since >= 24 {
			s.HasBG = true
			s.BGSource = "fingerstick"
			since = 0
		} else if b.HasBG && s.BGError > 0 {
			s.HasBG = true
			s.BGSource = "cgm" // Scored in RMSE when compared? Set only every 2h for Dalla Man
		} else {
			s.HasBG = false
			s.BGError = 0
			s.BGSource = ""
		}
		since++
		steps[i] = s
	}
	return steps
}

func evalDallaMan2h(weight float64, buckets []Bucket, active4 []float64) (rmse, mae, bias, within20Pct float64) {
	steps := bucketsTo2hFingerstickSteps(buckets)
	startIdx := 0
	for startIdx < len(steps) && !steps[startIdx].HasBG {
		startIdx++
	}
	if startIdx >= len(steps) {
		return 0, 0, 0, 0
	}
	m := model.NewBaselineUvaPadovaModel(weight, 110.0, steps[startIdx].BasalRateUHr, steps[startIdx].TimeSinceMeal)
	m.Params.Vmx *= active4[0]
	m.Params.Kmax *= active4[1]
	m.Params.Kd *= active4[3]
	m.Params.Ka1 *= active4[3]
	m.Params.Ka2 *= active4[3]
	m.InitializeFastingState()
	m.Params.Kp1 *= active4[2]
	m.InjectBG(steps[startIdx].BGError)

	scratch := solver.NewScratchBuffer(len(m.GetStateVector()))
	var pts []EvalPoint
	stepsSince := 0
	for i := startIdx; i < len(buckets); i++ {
		b := buckets[i]
		if b.Step.BasalRateUHr > 0 {
			m.SetBasalRate(b.Step.BasalRateUHr)
		}
		m.SetTimeSinceMeal(b.Step.TimeSinceMeal)
		m.SetWallClockHour(float64(b.Time.Hour()) + float64(b.Time.Minute())/60.0)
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
		for t := 0.0; t < 5.0; t += 1.0 {
			next := solver.IntegrateFast(t, m.GetStateVector(), 1.0, m.EquationsInto, scratch)
			m.SetStateVector(next)
		}
		if b.HasBG {
			pts = append(pts, EvalPoint{Pred: m.GetBG(), Actual: b.Step.BGError})
		}
		stepsSince++
		if stepsSince >= 24 && b.HasBG {
			m.InjectBG(b.Step.BGError)
			stepsSince = 0
		}
	}
	if len(pts) == 0 {
		return 0, 0, 0, 0
	}
	var sumAE, sumSE, sumBias float64
	w20 := 0
	for _, p := range pts {
		e := p.Pred - p.Actual
		sumAE += math.Abs(e)
		sumSE += e * e
		sumBias += e
		if (p.Actual < 100 && math.Abs(e) <= 20) || (p.Actual >= 100 && math.Abs(e)/p.Actual <= 0.20) {
			w20++
		}
	}
	n := float64(len(pts))
	return math.Sqrt(sumSE / n), sumAE / n, sumBias / n, 100.0 * float64(w20) / n
}

func runWalkForwardMAPBenchmark(db *sql.DB, weight float64) []WalkForwardRow {
	mayBuckets, mayMeds, err := loadTimeline(db,
		time.Date(2026, 5, 24, 0, 0, 0, 0, time.UTC),
		time.Date(2026, 5, 29, 0, 0, 0, 0, time.UTC))
	if err != nil {
		log.Printf("walk-forward May load error: %v", err)
		return nil
	}
	junBuckets, junMeds, err := loadTimeline(db,
		time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC),
		time.Date(2026, 6, 11, 0, 0, 0, 0, time.UTC))
	if err != nil {
		log.Printf("walk-forward June load error: %v", err)
		return nil
	}

	toOptMeds := func(meds []MedDose) []optimizer.MedicationDose {
		out := make([]optimizer.MedicationDose, len(meds))
		for i, m := range meds {
			medName := "adderall_ir"
			if m.IsXR {
				medName = "adderall_xr"
			}
			out[i] = optimizer.MedicationDose{
				Timestamp:  m.Timestamp.Format(time.RFC3339),
				Medication: medName,
				DoseMg:     m.DoseMg,
			}
		}
		return out
	}

	trainDense := bucketsToTimelineSteps(mayBuckets, false)
	trainSparseFS := bucketsToTimelineSteps(mayBuckets, true)
	testJune := bucketsToTimelineSteps(junBuckets, false)
	mayOptMeds := toOptMeds(mayMeds)
	junOptMeds := toOptMeds(junMeds)

	base := optimizer.DefaultStubbingtonParams()
	dmUntuned4 := []float64{1.0, 1.0, 1.0, 1.0}
	dmFitted4, _ := optimizer.OptimizeMAP4DDallaMan(weight, trainDense, optimizer.DefaultMAPOptimizeOptions())
	fittedDense, _ := optimizer.OptimizeMAP4D(weight, trainDense, base, mayOptMeds, true, optimizer.DefaultMAPOptimizeOptions())
	fittedSparse, _ := optimizer.OptimizeMAP4D(weight, trainSparseFS, base, mayOptMeds, false, optimizer.DefaultMAPOptimizeOptions())

	fmt.Printf("\n====================================================================\n")
	fmt.Printf("WALK-FORWARD 4D MAP SYSTEM-ID (Fit May 24-28 -> Unseen June 1-10)\n")
	fmt.Printf("====================================================================\n")

	var rows []WalkForwardRow
	for _, dm := range []struct {
		name string
		a4   []float64
	}{
		{"Untuned Dalla Man 2014", dmUntuned4},
		{"MAP-Tuned Dalla Man 2014 (May CGM)", dmFitted4},
	} {
		junCGMRMSE, _ := optimizer.EvaluateDallaManReplayRMSE(weight, dm.a4, testJune)
		fsRMSE, fsMAE, fsBias, fs20 := evalDallaMan2h(weight, junBuckets, dm.a4)
		fmt.Printf("  %-38s | Params=(ISM=%.2f GER=%.2f EGP=%.2f Ktr=%.2f)\n",
			dm.name, dm.a4[0], dm.a4[1], dm.a4[2], dm.a4[3])
		fmt.Printf("      -> Unseen June CGM 6h RMSE=%.1f | June 2h Fingerstick Hard-Snap: RMSE=%.1f MAE=%.1f Bias=%+.1f ±20/20%%=%.1f%%\n",
			junCGMRMSE, fsRMSE, fsMAE, fsBias, fs20)
		rows = append(rows, WalkForwardRow{
			Name:              dm.name,
			Params:            dm.a4,
			June6hCGMRMSE:     junCGMRMSE,
			June2hFingerRMSE:  fsRMSE,
			June2hFingerMAE:   fsMAE,
			June2hFingerBias:  fsBias,
			June2hWithin20Pct: fs20,
		})
	}

	for _, c := range []struct {
		name   string
		params []float64
	}{
		{"Neutral Stubbington (1, 1, 1, 1)", base},
		{"MAP-Tuned Stubbington (May CGM)", fittedDense},
		{"MAP-Tuned Stubbington (May 6-FS/day)", fittedSparse},
	} {
		junCGMRMSE, _ := optimizer.EvaluateStubbingtonReplayRMSE(weight, c.params, testJune, junOptMeds, true)
		fsRMSE, fsMAE, fsBias, fs20 := evalEnKF2h(weight, junBuckets, junMeds, c.params)
		p4 := []float64{c.params[0], c.params[1], c.params[2], c.params[16]}
		fmt.Printf("  %-38s | Params=(ISM=%.2f GER=%.2f EGP=%.2f Ktr=%.2f)\n",
			c.name, p4[0], p4[1], p4[2], p4[3])
		fmt.Printf("      -> Unseen June CGM 6h RMSE=%.1f | June 2h Fingerstick EnKF: RMSE=%.1f MAE=%.1f Bias=%+.1f ±20/20%%=%.1f%%\n",
			junCGMRMSE, fsRMSE, fsMAE, fsBias, fs20)
		rows = append(rows, WalkForwardRow{
			Name:              c.name,
			Params:            p4,
			June6hCGMRMSE:     junCGMRMSE,
			June2hFingerRMSE:  fsRMSE,
			June2hFingerMAE:   fsMAE,
			June2hFingerBias:  fsBias,
			June2hWithin20Pct: fs20,
		})
	}
	return rows
}

func evalBenchmarkWindowTrace(kind ModelKind, weight float64, buckets []Bucket, meds []MedDose, startIdx, ctxSteps, evalSteps int) (rmse, bias, zoneA, peak, end float64, preds, acts []float64) {
	ctxStart := startIdx - ctxSteps
	m := newModel(kind, weight, buckets[ctxStart])
	medIdx := 0
	var recentBGs []float64
	for i := ctxStart; i < startIdx; i++ {
		stepBucket(m, buckets[i], meds, &medIdx, true, &recentBGs)
	}
	lastIdx := startIdx - 1
	for lastIdx >= ctxStart && !buckets[lastIdx].HasBG {
		lastIdx--
	}
	if lastIdx >= ctxStart {
		rate := 0.0
		if lastIdx-2 >= ctxStart && buckets[lastIdx-2].HasBG {
			rate = (buckets[lastIdx].Step.BGError - buckets[lastIdx-2].Step.BGError) / 10.0
		}
		if mm, ok := m.(solver.MetabolicModel); ok {
			mm.InjectBGWithRate(buckets[lastIdx].Step.BGError, rate)
			mm.SetEGPOffset(0.0)
		} else {
			m.InjectBG(buckets[lastIdx].Step.BGError)
		}
	}
	for s := 0; s < evalSteps && startIdx+s < len(buckets); s++ {
		b := buckets[startIdx+s]
		stepBucket(m, b, meds, &medIdx, false, &recentBGs)
		if b.HasBG {
			preds = append(preds, m.GetBG())
			acts = append(acts, b.Step.BGError)
		}
	}
	if len(preds) == 0 {
		return 0, 0, 0, 0, 0, nil, nil
	}
	var sumSE, sumErr float64
	za := 0
	for i := range preds {
		e := preds[i] - acts[i]
		sumSE += e * e
		sumErr += e
		if preds[i] > peak {
			peak = preds[i]
		}
		if (acts[i] <= 70 && preds[i] <= 70) || (acts[i] > 0 && math.Abs(e)/acts[i] <= 0.20) {
			za++
		}
	}
	n := float64(len(preds))
	return math.Sqrt(sumSE / n), sumErr / n, 100.0 * float64(za) / n, peak, preds[len(preds)-1], preds, acts
}

func evalBenchmarkWindow(kind ModelKind, weight float64, buckets []Bucket, meds []MedDose, startIdx, ctxSteps, evalSteps int) (rmse, bias, zoneA, peak, end float64) {
	rmse, bias, zoneA, peak, end, _, _ = evalBenchmarkWindowTrace(kind, weight, buckets, meds, startIdx, ctxSteps, evalSteps)
	return
}

func runPaperAndCaseStudyBenchmark(db *sql.DB, weight float64) (Figure1Report, []ModelWindowSummary) {
	var figReport Figure1Report
	var csSummaries []ModelWindowSummary

	models := []struct {
		name string
		kind ModelKind
	}{
		{"DallaMan2014", ModelDallaMan2014},
		{"Stub(AB=ON)", ModelStubAutoBasal},
		{"Stub(AB=OFF)", ModelStubISM100},
	}

	fmt.Printf("\n====================================================================\n")
	fmt.Printf("PAPER FIGURE 1 WINDOW (2026-05-21 19:40 -> 2026-05-22 01:40, 2h ctx)\n")
	fmt.Printf("====================================================================\n")
	figStart := time.Date(2026, 5, 21, 17, 40, 0, 0, time.UTC)
	figEnd := time.Date(2026, 5, 22, 1, 40, 0, 0, time.UTC)
	figBuckets, figMeds, err := loadTimeline(db, figStart, figEnd)
	if err != nil {
		log.Printf("figure 1 load error: %v", err)
	} else {
		for _, mod := range models {
			rmse, bias, za, peak, end, preds, acts := evalBenchmarkWindowTrace(mod.kind, weight, figBuckets, figMeds, 24, 24, 72)
			fmt.Printf("  %-14s | RMSE=%5.1f | Bias=%+6.1f | ClarkeZoneA=%5.1f%% | Peak=%3.0f | End=%3.0f\n",
				mod.name, rmse, bias, za, peak, end)
			figReport.Summaries = append(figReport.Summaries, ModelWindowSummary{
				Name: mod.name, N: len(preds), RMSE: rmse, Bias: bias, ZoneA: za, Peak: peak, End: end,
			})
			if mod.kind == ModelDallaMan2014 {
				figReport.ActualBG = acts
				figReport.DallaManBG = preds
				hrs := make([]float64, len(acts))
				for i := range hrs {
					hrs[i] = float64(i) * 5.0 / 60.0
				}
				figReport.Hours = hrs
			} else if mod.kind == ModelStubAutoBasal {
				figReport.StubbingtonBG = preds
			}
		}
	}

	fmt.Printf("\n====================================================================\n")
	fmt.Printf("PINNED CASE STUDIES (May 24-28, 6h context -> 6h open-loop eval)\n")
	fmt.Printf("====================================================================\n")
	mayStart := time.Date(2026, 5, 24, 0, 0, 0, 0, time.UTC)
	mayEnd := time.Date(2026, 5, 29, 0, 0, 0, 0, time.UTC)
	mayBuckets, mayMeds, err := loadTimeline(db, mayStart, mayEnd)
	if err != nil {
		log.Printf("case study load error: %v", err)
		return figReport, csSummaries
	}
	rows, err := db.Query(`SELECT event_timestamp FROM case_studies ORDER BY datetime(event_timestamp) ASC`)
	if err != nil {
		log.Printf("case_studies query error: %v", err)
		return figReport, csSummaries
	}
	var csTimes []time.Time
	for rows.Next() {
		var ts string
		if rows.Scan(&ts) == nil {
			if t, err := parseFlexibleTime(ts); err == nil {
				csTimes = append(csTimes, t)
			}
		}
	}
	rows.Close()

	for _, mod := range models {
		var sumRMSE, sumBias, sumZA float64
		cnt := 0
		for _, evTime := range csTimes {
			evalStart := evTime.Add(-5 * time.Minute)
			startIdx := int(evalStart.Sub(mayStart).Minutes() / 5.0)
			if startIdx < 72 || startIdx+72 > len(mayBuckets) {
				continue
			}
			rmse, bias, za, _, _ := evalBenchmarkWindow(mod.kind, weight, mayBuckets, mayMeds, startIdx, 72, 72)
			sumRMSE += rmse
			sumBias += bias
			sumZA += za
			cnt++
		}
		if cnt > 0 {
			fmt.Printf("  %-14s (n=%d) | Mean 6h RMSE=%5.1f | Mean Bias=%+6.1f | Mean ZoneA=%5.1f%%\n",
				mod.name, cnt, sumRMSE/float64(cnt), sumBias/float64(cnt), sumZA/float64(cnt))
			csSummaries = append(csSummaries, ModelWindowSummary{
				Name: mod.name, N: cnt, RMSE: sumRMSE / float64(cnt), Bias: sumBias / float64(cnt), ZoneA: sumZA / float64(cnt),
			})
		}
	}
	return figReport, csSummaries
}

func isolatedCorrectionReplay(db *sql.DB, weight float64) CorrectionReport {
	var report CorrectionReport
	start := time.Date(2026, 5, 16, 0, 0, 0, 0, time.UTC)
	end := time.Date(2026, 6, 18, 0, 0, 0, 0, time.UTC)
	buckets, meds, err := loadTimeline(db, start, end)
	if err != nil {
		log.Printf("isolated correction load failed: %v", err)
		return report
	}

	fmt.Printf("\n=== ISOLATED CORRECTION BOLUS REPLAY (May 16 - Jun 17, clean drops > 20 mg/dL) ===\n")
	const ctxSteps = 24
	models := []struct {
		name string
		kind ModelKind
	}{
		{"DallaMan2014", ModelDallaMan2014},
		{"Stub(ISM=1.00)", ModelStubISM100},
		{"Stub(ISM=0.58)", ModelStubISM058},
	}

	sumPredErr := make([]float64, len(models))
	sumPredSE := make([]float64, len(models))
	sumPredISF := make([]float64, len(models))
	var sumActISF float64
	count := 0

	for idx := ctxSteps; idx+48 < len(buckets); idx++ {
		b := buckets[idx]
		if !b.HasBolus || b.Step.ActiveInsulin < 1.0 || !b.HasBG {
			continue
		}
		// Check no meal in [-2h, +3h] and no other bolus in [-2h, +2h]
		clean := true
		for k := idx - 24; k <= idx+36; k++ {
			if buckets[k].HasMeal {
				clean = false
				break
			}
			if k != idx && math.Abs(float64(k-idx)) < 24 && buckets[k].HasBolus {
				clean = false
				break
			}
		}
		if !clean || !buckets[idx-ctxSteps].HasBG {
			continue
		}
		bg0 := b.Step.BGError
		bg1 := buckets[idx+12]
		bg2 := buckets[idx+24]
		bg3 := buckets[idx+36]
		bg4 := buckets[idx+48]
		if !bg2.HasBG || !bg3.HasBG {
			continue
		}
		actDrop3 := bg0 - bg3.Step.BGError
		if actDrop3 <= 20.0 {
			continue
		}

		u := b.Step.ActiveInsulin
		actISF := actDrop3 / u
		sumActISF += actISF
		count++

		fmt.Printf("  %s | %4.1fU | BG0=%5.0f -> Actual 1h:%5.0f 2h:%5.0f 3h:%5.0f 4h:%5.0f (3h ISF=%.1f)\n",
			b.Time.Format("01-02 15:04"), u, bg0, bg1.Step.BGError, bg2.Step.BGError, bg3.Step.BGError, bg4.Step.BGError, actISF)

		for mi, mod := range models {
			m := newModel(mod.kind, weight, buckets[idx-ctxSteps])
			medIdx := 0
			var recentBGs []float64
			for i := idx - ctxSteps; i < idx; i++ {
				stepBucket(m, buckets[i], meds, &medIdx, true, &recentBGs)
			}
			rate := 0.0
			if buckets[idx-2].HasBG {
				rate = (bg0 - buckets[idx-2].Step.BGError) / 10.0
			}
			if mm, ok := m.(solver.MetabolicModel); ok {
				mm.InjectBGWithRate(bg0, rate)
				mm.SetEGPOffset(0.0)
			} else {
				m.InjectBG(bg0)
			}
			p := make([]float64, 49)
			p[0] = m.GetBG()
			for s := 0; s < 48; s++ {
				stepBucket(m, buckets[idx+s], meds, &medIdx, false, &recentBGs)
				p[s+1] = m.GetBG()
			}
			predISF := (bg0 - p[36]) / u
			err3 := p[36] - bg3.Step.BGError
			sumPredErr[mi] += err3
			sumPredSE[mi] += err3 * err3
			sumPredISF[mi] += predISF
			fmt.Printf("     %-14s | Pred 1h:%5.0f 2h:%5.0f 3h:%5.0f 4h:%5.0f (3h ISF=%5.1f, 3h err=%+5.0f)\n",
				mod.name, p[12], p[24], p[36], p[48], predISF, err3)
		}
	}

	if count > 0 {
		report.N = count
		report.ActualMeanISF = sumActISF / float64(count)
		fmt.Printf("\n  [Correction Summary n=%d] Actual mean 3h ISF = %.1f mg/dL/U\n", count, report.ActualMeanISF)
		for mi, mod := range models {
			meanISF := sumPredISF[mi] / float64(count)
			bias := sumPredErr[mi] / float64(count)
			rmse := math.Sqrt(sumPredSE[mi] / float64(count))
			fmt.Printf("    %-14s: mean 3h ISF = %5.1f mg/dL/U | 3h Bias = %+6.1f | 3h RMSE = %5.1f mg/dL\n",
				mod.name, meanISF, bias, rmse)
			report.Models = append(report.Models, CorrectionModelRow{
				Name: mod.name, MeanISF: meanISF, Bias: bias, RMSE: rmse,
			})
		}
	}
	return report
}
