package main

import (
	"database/sql"
	"encoding/json"
	"math"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"betadaemon/core/foodlib"
	"betadaemon/core/model/stubbington"
	"betadaemon/core/solver"
)

const (
	defaultInsightsDays   = 90
	maxInsightsDays       = 365
	maxODERolloutMeals    = 120
	postMealWindowHours   = 6
	earlyWindowMaxMinutes = 240.0
	lateWindowMinMinutes  = 180.0
	lateWindowMaxMinutes  = 360.0
)

// FoodSurpriseEntry summarizes prediction error for one Food Library item over 0–4h post-meal.
type FoodSurpriseEntry struct {
	FoodID           int      `json:"food_id"`
	FoodName         string   `json:"food_name"`
	Brand            string   `json:"brand,omitempty"`
	SampleCount      int      `json:"sample_count"`
	ObservationCount int      `json:"observation_count"`
	MeanSurpriseMgDl float64  `json:"mean_surprise_mgdl"`
	RMSEMgDl         float64  `json:"rmse_mgdl"`
	Direction        string   `json:"direction"`
	LowSample        bool     `json:"low_sample"`
	NovaGroup        *int     `json:"nova_group,omitempty"`
	NutriscoreGrade  string   `json:"nutriscore_grade,omitempty"`
	SaturatedFatG    *float64 `json:"saturated_fat_g,omitempty"`
	FatG             float64  `json:"fat_g"`
	AdditivesCount   *int     `json:"additives_count,omitempty"`
}

// NovaMatrixBucket aggregates 0–4h post-meal residuals by NOVA food-processing group (1–4).
type NovaMatrixBucket struct {
	NovaGroup        int     `json:"nova_group"`
	Label            string  `json:"label"`
	MealCount        int     `json:"meal_count"`
	ObservationCount int     `json:"observation_count"`
	MeanResidualMgDl float64 `json:"mean_residual_mgdl"`
	MAEMgDl          float64 `json:"mae_mgdl"`
	LowSample        bool    `json:"low_sample"`
}

// SaturatedFatBucket aggregates 3–6h late post-meal residuals by meal saturated-fat load.
type SaturatedFatBucket struct {
	Bucket               string  `json:"bucket"`
	Label                string  `json:"label"`
	MealCount            int     `json:"meal_count"`
	ObservationCount     int     `json:"observation_count"`
	MeanLateResidualMgDl float64 `json:"mean_late_residual_mgdl"`
	MAELateMgDl          float64 `json:"mae_late_mgdl"`
	AvgSatFatG           float64 `json:"avg_sat_fat_g"`
	AvgSatFatRatio       float64 `json:"avg_sat_fat_ratio"`
	LowSample            bool    `json:"low_sample"`
}

// SaturatedFatCorrelation captures bucketed and linear relationships between meal saturated fat and 3–6h late resistance.
type SaturatedFatCorrelation struct {
	Buckets       []SaturatedFatBucket `json:"buckets"`
	SatFatGramsR  *float64             `json:"sat_fat_grams_r"`
	SatFatRatioR  *float64             `json:"sat_fat_ratio_r"`
	SampleMeals   int                  `json:"sample_meals"`
	LowSample     bool                 `json:"low_sample"`
}

// WeeklyDietQualityPoint captures weekly NOVA 1–3 vs NOVA 4 share and additive density.
type WeeklyDietQualityPoint struct {
	WeekStart    string   `json:"week_start"`
	TotalMeals   int      `json:"total_meals"`
	Nova1To3Meal int      `json:"nova_1_to_3_meals"`
	Nova4Meals   int      `json:"nova_4_meals"`
	Nova4MealPct float64  `json:"nova_4_meal_pct"`
	Nova1To3Kcal float64  `json:"nova_1_to_3_kcal"`
	Nova4Kcal    float64  `json:"nova_4_kcal"`
	Nova4KcalPct float64  `json:"nova_4_kcal_pct"`
	AvgAdditives *float64 `json:"avg_additives"`
}

// NutriscoreBucket counts tagged food logs across Nutri-Score grades a–e.
type NutriscoreBucket struct {
	Grade string  `json:"grade"`
	Count int     `json:"count"`
	Pct   float64 `json:"pct"`
}

// DietQualityDriftSummary summarizes passive dietary quality trends over the lookback window.
type DietQualityDriftSummary struct {
	Weekly                 []WeeklyDietQualityPoint `json:"weekly"`
	TotalTaggedMeals       int                      `json:"total_tagged_meals"`
	OverallNova4MealPct    float64                  `json:"overall_nova_4_meal_pct"`
	OverallNova4KcalPct    float64                  `json:"overall_nova_4_kcal_pct"`
	AvgAdditivesPerMeal    *float64                 `json:"avg_additives_per_meal"`
	NutriscoreDistribution []NutriscoreBucket       `json:"nutriscore_distribution"`
	SparseData             bool                     `json:"sparse_data"`
}

// FoodCorrelationsResponse is the JSON payload returned by GET /api/insights/food-correlations.
type FoodCorrelationsResponse struct {
	Days                int                      `json:"days"`
	TotalMealsInWindow  int                      `json:"total_meals_in_window"`
	ExcludedMealsCount  int                      `json:"excluded_meals_count"`
	LinkedMealsCount    int                      `json:"linked_meals_count"`
	EvaluatedMealsCount int                      `json:"evaluated_meals_count"`
	SparseData          bool                     `json:"sparse_data"`
	SurpriseLeaderboard []FoodSurpriseEntry      `json:"surprise_leaderboard"`
	NovaMatrix          []NovaMatrixBucket       `json:"nova_matrix"`
	SaturatedFatImpact  SaturatedFatCorrelation  `json:"saturated_fat_impact"`
	DietQualityDrift    DietQualityDriftSummary  `json:"diet_quality_drift"`
}

type insightFoodMeta struct {
	id              int
	name            string
	brand           string
	carbsG          float64
	fatG            float64
	proteinG        float64
	novaGroup       *int
	nutriscoreGrade string
	saturatedFatG   *float64
	additivesCount  *int
}

type insightMeal struct {
	id            int
	ts            time.Time
	name          string
	carbsG        float64
	fatG          float64
	proteinG      float64
	sugarG        float64
	fiberG        float64
	glycemicIndex int
	links         []MealFoodLink
}

type insightBGPoint struct {
	ts  time.Time
	val float64
}

type insightPrediction struct {
	createdAt time.Time
	curve     []float64
}

type insightBolus struct {
	ts          time.Time
	units       float64
	kind        string
	durationMin int
}

type insightBasal struct {
	ts   time.Time
	rate float64
}

type mealResidualStats struct {
	mean04     float64
	mae04      float64
	mse04      float64
	obsCount04 int

	mean36     float64
	mae36      float64
	obsCount36 int
}

func handleFoodCorrelations(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodOptions {
		w.WriteHeader(http.StatusOK)
		return
	}
	if r.Method != http.MethodGet {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	days := defaultInsightsDays
	if rawDays := strings.TrimSpace(r.URL.Query().Get("days")); rawDays != "" {
		parsed, err := strconv.Atoi(rawDays)
		if err != nil || parsed <= 0 {
			writeJSONError(w, http.StatusBadRequest, "days must be a positive integer")
			return
		}
		if parsed > maxInsightsDays {
			parsed = maxInsightsDays
		}
		days = parsed
	}

	resp, err := ComputeFoodCorrelations(days, nowUTC())
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

// ComputeFoodCorrelations correlates linked Food Library quality metadata with
// post-meal prediction residuals while excluding meals overlapping exclusion_windows.
func ComputeFoodCorrelations(days int, now time.Time) (*FoodCorrelationsResponse, error) {
	if days <= 0 {
		days = defaultInsightsDays
	}
	if days > maxInsightsDays {
		days = maxInsightsDays
	}
	if now.IsZero() {
		now = nowUTC()
	}
	now = now.UTC()
	startUTC := now.AddDate(0, 0, -days)

	resp := emptyFoodCorrelationsResponse(days)
	conn := getDB()
	if conn == nil {
		return resp, nil
	}

	exclusions, err := GetExclusionWindowsInRange(startUTC.Add(-postMealWindowHours*time.Hour), now.Add(postMealWindowHours*time.Hour))
	if err != nil {
		exclusions = nil
	}

	foodsByID, foodIDByName, err := loadInsightFoods(conn)
	if err != nil {
		return nil, err
	}

	meals, err := loadInsightMeals(conn, startUTC, now, foodIDByName)
	if err != nil {
		return nil, err
	}
	resp.TotalMealsInWindow = len(meals)
	if len(meals) == 0 {
		return resp, nil
	}

	bgs, err := loadInsightBGs(conn, startUTC.Add(-2*time.Hour), now)
	if err != nil {
		return nil, err
	}
	preds := loadInsightPredictions(conn, startUTC.Add(-2*time.Hour), now)
	boluses := loadInsightBoluses(conn, startUTC.Add(-4*time.Hour), now)
	basals := loadInsightBasals(conn)
	weight := 81.87
	if w, _, err := queryPatientProfileWeight(conn); err == nil && w > 20 {
		weight = w
	}
	champParams := FetchChampionParameters()

	// Partition meals: strictly exclude any meal whose 0–6h post-prandial window overlaps an exclusion_windows entry.
	var validMeals []insightMeal
	for _, m := range meals {
		if mealOverlapsExclusion(m.ts, exclusions) {
			resp.ExcludedMealsCount++
			continue
		}
		validMeals = append(validMeals, m)
	}

	// Accumulators for the 4 metrics.
	type foodAcc struct {
		meta      insightFoodMeta
		mealCount int
		obsCount  int
		sumMean04 float64
		sumMSE04  float64
	}
	foodAccs := make(map[int]*foodAcc)

	type novaAcc struct {
		mealCount int
		obsCount  int
		sumMean04 float64
		sumMAE04  float64
	}
	novaAccs := make(map[int]*novaAcc)

	type satFatSample struct {
		satFatG float64
		ratio   float64
		hasRatio bool
		mean36  float64
		mae36   float64
		obs36   int
	}
	var satFatSamples []satFatSample

	type weekAcc struct {
		totalMeals     int
		nova13Meals    int
		nova4Meals     int
		nova13Kcal     float64
		nova4Kcal      float64
		additiveSum    float64
		additiveMeals  int
	}
	weeklyAccs := make(map[string]*weekAcc)
	nutriCounts := map[string]int{"a": 0, "b": 0, "c": 0, "d": 0, "e": 0}
	totalNutriLogs := 0
	totalTaggedMeals := 0
	totalAdditiveSum := 0.0
	totalAdditiveMeals := 0

	odeRolloutsUsed := 0

	for _, m := range validMeals {
		if len(m.links) == 0 {
			continue
		}
		resp.LinkedMealsCount++

		// Resolve linked food items that actually exist in foodsByID.
		type resolvedLink struct {
			food     insightFoodMeta
			servings float64
		}
		var resolved []resolvedLink
		for _, lnk := range m.links {
			if fm, ok := foodsByID[lnk.FoodID]; ok {
				srv := lnk.Servings
				if srv <= 0 || math.IsNaN(srv) || math.IsInf(srv, 0) {
					srv = 1.0
				}
				resolved = append(resolved, resolvedLink{food: fm, servings: srv})
			}
		}
		if len(resolved) == 0 {
			continue
		}

		// ── Metric 4: Passive Diet-Quality Drift (even if no CGM/BG readings exist) ──
		maxNova := 0
		hasNova := false
		mealAdditives := 0.0
		hasAdditives := false
		nova13MealKcal := 0.0
		nova4MealKcal := 0.0

		for _, rl := range resolved {
			itemKcal := (rl.food.carbsG*4.0 + rl.food.fatG*9.0 + rl.food.proteinG*4.0) * rl.servings
			if itemKcal < 0 || math.IsNaN(itemKcal) || math.IsInf(itemKcal, 0) {
				itemKcal = 0
			}
			if rl.food.novaGroup != nil {
				ng := *rl.food.novaGroup
				hasNova = true
				if ng > maxNova {
					maxNova = ng
				}
				if ng == 4 {
					nova4MealKcal += itemKcal
				} else {
					nova13MealKcal += itemKcal
				}
			}
			if rl.food.additivesCount != nil {
				hasAdditives = true
				mealAdditives += float64(*rl.food.additivesCount)
			}
			if rl.food.nutriscoreGrade != "" {
				if _, ok := nutriCounts[rl.food.nutriscoreGrade]; ok {
					nutriCounts[rl.food.nutriscoreGrade]++
					totalNutriLogs++
				}
			}
		}

		if hasNova || hasAdditives {
			totalTaggedMeals++
			wkKey := mondayWeekStart(m.ts.UTC())
			wa := weeklyAccs[wkKey]
			if wa == nil {
				wa = &weekAcc{}
				weeklyAccs[wkKey] = wa
			}
			wa.totalMeals++
			if hasNova {
				if nova13MealKcal == 0 && nova4MealKcal == 0 {
					macroKcal := math.Max(0, m.carbsG*4.0+m.fatG*9.0+m.proteinG*4.0)
					if maxNova == 4 {
						nova4MealKcal = macroKcal
					} else {
						nova13MealKcal = macroKcal
					}
				}
				if maxNova == 4 {
					wa.nova4Meals++
				} else {
					wa.nova13Meals++
				}
				wa.nova13Kcal += nova13MealKcal
				wa.nova4Kcal += nova4MealKcal
			}
			if hasAdditives {
				wa.additiveSum += mealAdditives
				wa.additiveMeals++
				totalAdditiveSum += mealAdditives
				totalAdditiveMeals++
			}
		}

		// ── Compute post-meal prediction residuals (0–4h and 3–6h) ──
		mealBGs := filterBGsInWindow(bgs, m.ts, postMealWindowHours*time.Hour)
		if len(mealBGs) == 0 {
			continue
		}

		allowODE := odeRolloutsUsed < maxODERolloutMeals
		resStats, usedODE := computeMealResiduals(
			m, mealBGs, preds, validMeals, boluses, basals, bgs, weight, champParams, allowODE,
		)
		if usedODE {
			odeRolloutsUsed++
		}
		if resStats.obsCount04 == 0 && resStats.obsCount36 == 0 {
			continue
		}
		resp.EvaluatedMealsCount++

		// ── Metric 1: Model Surprise Leaderboard (0–4h) ──
		if resStats.obsCount04 > 0 {
			seenFood := make(map[int]bool, len(resolved))
			for _, rl := range resolved {
				if seenFood[rl.food.id] {
					continue
				}
				seenFood[rl.food.id] = true
				acc := foodAccs[rl.food.id]
				if acc == nil {
					acc = &foodAcc{meta: rl.food}
					foodAccs[rl.food.id] = acc
				}
				acc.mealCount++
				acc.obsCount += resStats.obsCount04
				acc.sumMean04 += resStats.mean04
				acc.sumMSE04 += resStats.mse04
			}

			// ── Metric 2: NOVA Matrix Effect (0–4h) ──
			if hasNova && maxNova >= 1 && maxNova <= 4 {
				na := novaAccs[maxNova]
				if na == nil {
					na = &novaAcc{}
					novaAccs[maxNova] = na
				}
				na.mealCount++
				na.obsCount += resStats.obsCount04
				na.sumMean04 += resStats.mean04
				na.sumMAE04 += resStats.mae04
			}
		}

		// ── Metric 3: Saturated Fat vs Late Resistance (3–6h) ──
		if resStats.obsCount36 > 0 {
			mealSatFat := 0.0
			hasSatFat := false
			linkedTotalFat := 0.0
			for _, rl := range resolved {
				linkedTotalFat += rl.food.fatG * rl.servings
				if rl.food.saturatedFatG != nil {
					hasSatFat = true
					mealSatFat += *rl.food.saturatedFatG * rl.servings
				}
			}
			if hasSatFat {
				totalFat := m.fatG
				if totalFat <= 0 {
					totalFat = linkedTotalFat
				}
				ratio := 0.0
				hasRatio := false
				if totalFat > 0 {
					ratio = math.Min(1.0, math.Max(0.0, mealSatFat/totalFat))
					hasRatio = true
				}
				satFatSamples = append(satFatSamples, satFatSample{
					satFatG:  mealSatFat,
					ratio:    ratio,
					hasRatio: hasRatio,
					mean36:   resStats.mean36,
					mae36:    resStats.mae36,
					obs36:    resStats.obsCount36,
				})
			}
		}
	}

	// Build Metric 1: Surprise Leaderboard
	leaderboard := make([]FoodSurpriseEntry, 0, len(foodAccs))
	for _, acc := range foodAccs {
		if acc.mealCount == 0 {
			continue
		}
		meanSurp := safeDiv(acc.sumMean04, float64(acc.mealCount))
		rmse := safeSqrt(safeDiv(acc.sumMSE04, float64(acc.mealCount)))
		dir := "aligned"
		if meanSurp >= 10.0 {
			dir = "harder"
		} else if meanSurp <= -10.0 {
			dir = "lighter"
		}
		leaderboard = append(leaderboard, FoodSurpriseEntry{
			FoodID:           acc.meta.id,
			FoodName:         acc.meta.name,
			Brand:            acc.meta.brand,
			SampleCount:      acc.mealCount,
			ObservationCount: acc.obsCount,
			MeanSurpriseMgDl: safeRound1(meanSurp),
			RMSEMgDl:         safeRound1(rmse),
			Direction:        dir,
			LowSample:        acc.mealCount < 3,
			NovaGroup:        acc.meta.novaGroup,
			NutriscoreGrade:  acc.meta.nutriscoreGrade,
			SaturatedFatG:    acc.meta.saturatedFatG,
			FatG:             safeRound1(acc.meta.fatG),
			AdditivesCount:   acc.meta.additivesCount,
		})
	}
	sort.Slice(leaderboard, func(i, j int) bool {
		ai := math.Abs(leaderboard[i].MeanSurpriseMgDl)
		aj := math.Abs(leaderboard[j].MeanSurpriseMgDl)
		if ai != aj {
			return ai > aj
		}
		if leaderboard[i].SampleCount != leaderboard[j].SampleCount {
			return leaderboard[i].SampleCount > leaderboard[j].SampleCount
		}
		return leaderboard[i].FoodName < leaderboard[j].FoodName
	})
	resp.SurpriseLeaderboard = leaderboard

	// Build Metric 2: NOVA Matrix Effect (always 1..4)
	novaLabels := map[int]string{
		1: "Unprocessed",
		2: "Culinary Ingredients",
		3: "Processed",
		4: "Ultra-Processed",
	}
	for g := 1; g <= 4; g++ {
		na := novaAccs[g]
		b := NovaMatrixBucket{
			NovaGroup: g,
			Label:     novaLabels[g],
			LowSample: true,
		}
		if na != nil && na.mealCount > 0 {
			b.MealCount = na.mealCount
			b.ObservationCount = na.obsCount
			b.MeanResidualMgDl = safeRound1(safeDiv(na.sumMean04, float64(na.mealCount)))
			b.MAEMgDl = safeRound1(safeDiv(na.sumMAE04, float64(na.mealCount)))
			b.LowSample = na.mealCount < 3
		}
		resp.NovaMatrix[g-1] = b
	}

	// Build Metric 3: Saturated Fat vs Late Resistance (3–6h)
	satBuckets := []struct {
		key   string
		label string
		match func(g float64) bool
	}{
		{"low", "Low (<5g)", func(g float64) bool { return g < 5.0 }},
		{"moderate", "Moderate (5–12g)", func(g float64) bool { return g >= 5.0 && g <= 12.0 }},
		{"high", "High (>12g)", func(g float64) bool { return g > 12.0 }},
	}

	var xsGrams, ysGrams, xsRatio, ysRatio []float64
	for _, s := range satFatSamples {
		xsGrams = append(xsGrams, s.satFatG)
		ysGrams = append(ysGrams, s.mean36)
		if s.hasRatio {
			xsRatio = append(xsRatio, s.ratio)
			ysRatio = append(ysRatio, s.mean36)
		}
	}

	outSatBuckets := make([]SaturatedFatBucket, 0, len(satBuckets))
	for _, def := range satBuckets {
		var cnt, obs, ratioCnt int
		var sumRes, sumMAE, sumSat, sumRatio float64
		for _, s := range satFatSamples {
			if !def.match(s.satFatG) {
				continue
			}
			cnt++
			obs += s.obs36
			sumRes += s.mean36
			sumMAE += s.mae36
			sumSat += s.satFatG
			if s.hasRatio {
				sumRatio += s.ratio
				ratioCnt++
			}
		}
		b := SaturatedFatBucket{
			Bucket:    def.key,
			Label:     def.label,
			LowSample: cnt < 3,
		}
		if cnt > 0 {
			b.MealCount = cnt
			b.ObservationCount = obs
			b.MeanLateResidualMgDl = safeRound1(safeDiv(sumRes, float64(cnt)))
			b.MAELateMgDl = safeRound1(safeDiv(sumMAE, float64(cnt)))
			b.AvgSatFatG = safeRound1(safeDiv(sumSat, float64(cnt)))
			if ratioCnt > 0 {
				b.AvgSatFatRatio = safeRound2(safeDiv(sumRatio, float64(ratioCnt)))
			}
		}
		outSatBuckets = append(outSatBuckets, b)
	}
	resp.SaturatedFatImpact = SaturatedFatCorrelation{
		Buckets:      outSatBuckets,
		SatFatGramsR: safePearsonR(xsGrams, ysGrams),
		SatFatRatioR: safePearsonR(xsRatio, ysRatio),
		SampleMeals:  len(satFatSamples),
		LowSample:    len(satFatSamples) < 3,
	}

	// Build Metric 4: Passive Diet-Quality Drift
	weekKeys := make([]string, 0, len(weeklyAccs))
	for wk := range weeklyAccs {
		weekKeys = append(weekKeys, wk)
	}
	sort.Strings(weekKeys)

	weeklyOut := make([]WeeklyDietQualityPoint, 0, len(weekKeys))
	var sumAllNova13Meals, sumAllNova4Meals int
	var sumAllNova13Kcal, sumAllNova4Kcal float64
	for _, wk := range weekKeys {
		wa := weeklyAccs[wk]
		totalNovaMeals := wa.nova13Meals + wa.nova4Meals
		totalKcal := wa.nova13Kcal + wa.nova4Kcal
		var avgAdd *float64
		if wa.additiveMeals > 0 {
			v := safeRound1(safeDiv(wa.additiveSum, float64(wa.additiveMeals)))
			avgAdd = &v
		}
		weeklyOut = append(weeklyOut, WeeklyDietQualityPoint{
			WeekStart:    wk,
			TotalMeals:   wa.totalMeals,
			Nova1To3Meal: wa.nova13Meals,
			Nova4Meals:   wa.nova4Meals,
			Nova4MealPct: safeRound1(safeDiv(float64(wa.nova4Meals)*100.0, float64(totalNovaMeals))),
			Nova1To3Kcal: safeRound1(wa.nova13Kcal),
			Nova4Kcal:    safeRound1(wa.nova4Kcal),
			Nova4KcalPct: safeRound1(safeDiv(wa.nova4Kcal*100.0, totalKcal)),
			AvgAdditives: avgAdd,
		})
		sumAllNova13Meals += wa.nova13Meals
		sumAllNova4Meals += wa.nova4Meals
		sumAllNova13Kcal += wa.nova13Kcal
		sumAllNova4Kcal += wa.nova4Kcal
	}

	var overallAvgAdd *float64
	if totalAdditiveMeals > 0 {
		v := safeRound1(safeDiv(totalAdditiveSum, float64(totalAdditiveMeals)))
		overallAvgAdd = &v
	}

	nutriDist := make([]NutriscoreBucket, 0, 5)
	for _, grade := range []string{"a", "b", "c", "d", "e"} {
		cnt := nutriCounts[grade]
		nutriDist = append(nutriDist, NutriscoreBucket{
			Grade: grade,
			Count: cnt,
			Pct:   safeRound1(safeDiv(float64(cnt)*100.0, float64(totalNutriLogs))),
		})
	}

	resp.DietQualityDrift = DietQualityDriftSummary{
		Weekly:                 weeklyOut,
		TotalTaggedMeals:       totalTaggedMeals,
		OverallNova4MealPct:    safeRound1(safeDiv(float64(sumAllNova4Meals)*100.0, float64(sumAllNova13Meals+sumAllNova4Meals))),
		OverallNova4KcalPct:    safeRound1(safeDiv(sumAllNova4Kcal*100.0, sumAllNova13Kcal+sumAllNova4Kcal)),
		AvgAdditivesPerMeal:    overallAvgAdd,
		NutriscoreDistribution: nutriDist,
		SparseData:             totalTaggedMeals < 3,
	}

	resp.SparseData = resp.EvaluatedMealsCount < 3 && totalTaggedMeals < 3
	return resp, nil
}

func emptyFoodCorrelationsResponse(days int) *FoodCorrelationsResponse {
	novaLabels := []string{"Unprocessed", "Culinary Ingredients", "Processed", "Ultra-Processed"}
	novaMatrix := make([]NovaMatrixBucket, 4)
	for i := 0; i < 4; i++ {
		novaMatrix[i] = NovaMatrixBucket{
			NovaGroup: i + 1,
			Label:     novaLabels[i],
			LowSample: true,
		}
	}
	nutriDist := make([]NutriscoreBucket, 0, 5)
	for _, g := range []string{"a", "b", "c", "d", "e"} {
		nutriDist = append(nutriDist, NutriscoreBucket{Grade: g})
	}
	return &FoodCorrelationsResponse{
		Days:                days,
		SparseData:          true,
		SurpriseLeaderboard: []FoodSurpriseEntry{},
		NovaMatrix:          novaMatrix,
		SaturatedFatImpact: SaturatedFatCorrelation{
			Buckets: []SaturatedFatBucket{
				{Bucket: "low", Label: "Low (<5g)", LowSample: true},
				{Bucket: "moderate", Label: "Moderate (5–12g)", LowSample: true},
				{Bucket: "high", Label: "High (>12g)", LowSample: true},
			},
			LowSample: true,
		},
		DietQualityDrift: DietQualityDriftSummary{
			Weekly:                 []WeeklyDietQualityPoint{},
			NutriscoreDistribution: nutriDist,
			SparseData:             true,
		},
	}
}

func mealOverlapsExclusion(mealTS time.Time, exclusions []ExclusionWindow) bool {
	if mealTS.IsZero() || len(exclusions) == 0 {
		return false
	}
	winStart := mealTS.UTC()
	winEnd := winStart.Add(postMealWindowHours * time.Hour)
	for _, w := range exclusions {
		if w.StartTS.IsZero() || w.EndTS.IsZero() || !w.EndTS.After(w.StartTS) {
			continue
		}
		if !w.EndTS.UTC().Before(winStart) && !w.StartTS.UTC().After(winEnd) {
			return true
		}
	}
	return false
}

func loadInsightFoods(conn *sql.DB) (map[int]insightFoodMeta, map[string]int, error) {
	rows, err := conn.Query(`
		SELECT id, name, COALESCE(brand,''), carbs_g, fat_g, protein_g,
		       nova_group, COALESCE(nutriscore_grade,''), saturated_fat_g, additives_count
		FROM foods`)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()

	byID := make(map[int]insightFoodMeta)
	byName := make(map[string]int)
	for rows.Next() {
		var fm insightFoodMeta
		var nova, add sql.NullInt64
		var sat sql.NullFloat64
		var nutri string
		if err := rows.Scan(
			&fm.id, &fm.name, &fm.brand, &fm.carbsG, &fm.fatG, &fm.proteinG,
			&nova, &nutri, &sat, &add,
		); err != nil {
			continue
		}
		if nova.Valid {
			fm.novaGroup = foodlib.NormalizeNovaGroup(int(nova.Int64))
		}
		fm.nutriscoreGrade = foodlib.NormalizeNutriscoreGrade(nutri)
		if sat.Valid && sat.Float64 >= 0 && !math.IsNaN(sat.Float64) && !math.IsInf(sat.Float64, 0) {
			v := safeRound1(sat.Float64)
			fm.saturatedFatG = &v
		}
		if add.Valid && add.Int64 >= 0 {
			v := int(add.Int64)
			fm.additivesCount = &v
		}
		byID[fm.id] = fm
		normName := strings.ToLower(strings.TrimSpace(fm.name))
		if normName != "" {
			if _, exists := byName[normName]; !exists {
				byName[normName] = fm.id
			}
		}
	}
	return byID, byName, rows.Err()
}

func loadInsightMeals(conn *sql.DB, startUTC, endUTC time.Time, foodIDByName map[string]int) ([]insightMeal, error) {
	rows, err := conn.Query(
		`SELECT id, timestamp, COALESCE(name,''), carbs_g, fat_g, protein_g, sugar_g, fiber_g, glycemic_index
		 FROM meals
		 WHERE datetime(timestamp) >= datetime(?) AND datetime(timestamp) <= datetime(?)
		 ORDER BY datetime(timestamp) ASC`,
		startUTC.UTC().Format("2006-01-02 15:04:05"),
		endUTC.UTC().Format("2006-01-02 15:04:05"),
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var meals []insightMeal
	mealIdxByID := make(map[int]int)
	for rows.Next() {
		var m insightMeal
		var tsStr string
		if err := rows.Scan(&m.id, &tsStr, &m.name, &m.carbsG, &m.fatG, &m.proteinG, &m.sugarG, &m.fiberG, &m.glycemicIndex); err != nil {
			continue
		}
		ts, parseErr := parseFlexibleTimestamp(tsStr)
		if parseErr != nil {
			continue
		}
		m.ts = ts.UTC()
		mealIdxByID[m.id] = len(meals)
		meals = append(meals, m)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(meals) == 0 {
		return meals, nil
	}

	linkRows, err := conn.Query(
		`SELECT l.meal_id, l.food_id, l.servings
		 FROM meal_food_links l
		 INNER JOIN meals m ON m.id = l.meal_id
		 WHERE datetime(m.timestamp) >= datetime(?) AND datetime(m.timestamp) <= datetime(?)`,
		startUTC.UTC().Format("2006-01-02 15:04:05"),
		endUTC.UTC().Format("2006-01-02 15:04:05"),
	)
	if err == nil {
		defer linkRows.Close()
		for linkRows.Next() {
			var mealID, foodID int
			var servings float64
			if err := linkRows.Scan(&mealID, &foodID, &servings); err != nil {
				continue
			}
			if idx, ok := mealIdxByID[mealID]; ok && foodID > 0 {
				if servings <= 0 || math.IsNaN(servings) || math.IsInf(servings, 0) {
					servings = 1.0
				}
				meals[idx].links = append(meals[idx].links, MealFoodLink{FoodID: foodID, Servings: servings})
			}
		}
	}

	// Best-effort fallback for legacy meals logged without meal_food_links
	for i := range meals {
		if len(meals[i].links) == 0 && len(foodIDByName) > 0 {
			meals[i].links = matchLegacyMealNameToFoods(meals[i].name, foodIDByName)
		}
	}
	return meals, nil
}

func matchLegacyMealNameToFoods(mealName string, foodIDByName map[string]int) []MealFoodLink {
	trimmed := strings.TrimSpace(mealName)
	if trimmed == "" {
		return nil
	}
	if id, ok := foodIDByName[strings.ToLower(trimmed)]; ok {
		return []MealFoodLink{{FoodID: id, Servings: 1.0}}
	}
	parts := strings.Split(trimmed, " + ")
	if len(parts) == 1 {
		return nil
	}
	var links []MealFoodLink
	for _, part := range parts {
		p := strings.TrimSpace(part)
		if p == "" {
			continue
		}
		servings := 1.0
		nameCandidate := p
		if xIdx := strings.Index(p, "x "); xIdx > 0 && xIdx < 8 {
			if parsed, err := strconv.ParseFloat(strings.TrimSpace(p[:xIdx]), 64); err == nil && parsed > 0 {
				servings = parsed
				nameCandidate = strings.TrimSpace(p[xIdx+2:])
			}
		}
		if id, ok := foodIDByName[strings.ToLower(nameCandidate)]; ok {
			links = append(links, MealFoodLink{FoodID: id, Servings: servings})
		}
	}
	return links
}

func loadInsightBGs(conn *sql.DB, startUTC, endUTC time.Time) ([]insightBGPoint, error) {
	rows, err := conn.Query(
		`SELECT timestamp, value_mgdl
		 FROM bg_readings
		 WHERE datetime(timestamp) >= datetime(?) AND datetime(timestamp) <= datetime(?)
		   AND value_mgdl > 0 AND value_mgdl < 600
		   AND COALESCE(source, 'cgm') != 'fingerstick_hi'
		 ORDER BY datetime(timestamp) ASC`,
		startUTC.UTC().Format("2006-01-02 15:04:05"),
		endUTC.UTC().Format("2006-01-02 15:04:05"),
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []insightBGPoint
	for rows.Next() {
		var tsStr string
		var val float64
		if err := rows.Scan(&tsStr, &val); err != nil {
			continue
		}
		if math.IsNaN(val) || math.IsInf(val, 0) {
			continue
		}
		if ts, parseErr := parseFlexibleTimestamp(tsStr); parseErr == nil {
			out = append(out, insightBGPoint{ts: ts.UTC(), val: val})
		}
	}
	return out, rows.Err()
}

func loadInsightPredictions(conn *sql.DB, startUTC, endUTC time.Time) []insightPrediction {
	var out []insightPrediction
	sStr := startUTC.UTC().Format("2006-01-02 15:04:05")
	eStr := endUTC.UTC().Format("2006-01-02 15:04:05")

	if rows, err := conn.Query(
		`SELECT created_at, curve_json FROM predictions
		 WHERE datetime(created_at) >= datetime(?) AND datetime(created_at) <= datetime(?)
		 ORDER BY datetime(created_at) ASC`, sStr, eStr,
	); err == nil {
		for rows.Next() {
			var tsStr, curveJSON string
			if err := rows.Scan(&tsStr, &curveJSON); err != nil {
				continue
			}
			ts, err := parseFlexibleTimestamp(tsStr)
			if err != nil {
				continue
			}
			var curve []float64
			if err := json.Unmarshal([]byte(curveJSON), &curve); err == nil && len(curve) > 1 {
				out = append(out, insightPrediction{createdAt: ts.UTC(), curve: curve})
			}
		}
		rows.Close()
	}

	if rows, err := conn.Query(
		`SELECT created_at, predicted_trajectory FROM recommendation_log
		 WHERE datetime(created_at) >= datetime(?) AND datetime(created_at) <= datetime(?)
		   AND predicted_trajectory IS NOT NULL AND predicted_trajectory != ''
		 ORDER BY datetime(created_at) ASC`, sStr, eStr,
	); err == nil {
		for rows.Next() {
			var tsStr, curveJSON string
			if err := rows.Scan(&tsStr, &curveJSON); err != nil {
				continue
			}
			ts, err := parseFlexibleTimestamp(tsStr)
			if err != nil {
				continue
			}
			var curve []float64
			if err := json.Unmarshal([]byte(curveJSON), &curve); err == nil && len(curve) > 1 {
				out = append(out, insightPrediction{createdAt: ts.UTC(), curve: curve})
			}
		}
		rows.Close()
	}

	sort.Slice(out, func(i, j int) bool {
		return out[i].createdAt.Before(out[j].createdAt)
	})
	return out
}

func loadInsightBoluses(conn *sql.DB, startUTC, endUTC time.Time) []insightBolus {
	rows, err := conn.Query(
		`SELECT timestamp, units, COALESCE(NULLIF(type,''), 'rapid'), COALESCE(duration_min, 0)
		 FROM insulin_doses
		 WHERE datetime(timestamp) >= datetime(?) AND datetime(timestamp) <= datetime(?)
		 ORDER BY datetime(timestamp) ASC`,
		startUTC.UTC().Format("2006-01-02 15:04:05"),
		endUTC.UTC().Format("2006-01-02 15:04:05"),
	)
	if err != nil {
		return nil
	}
	defer rows.Close()

	var out []insightBolus
	for rows.Next() {
		var tsStr, kind string
		var units float64
		var dur int
		if err := rows.Scan(&tsStr, &units, &kind, &dur); err != nil {
			continue
		}
		if ts, parseErr := parseFlexibleTimestamp(tsStr); parseErr == nil && units > 0 {
			out = append(out, insightBolus{ts: ts.UTC(), units: units, kind: kind, durationMin: dur})
		}
	}
	return out
}

func loadInsightBasals(conn *sql.DB) []insightBasal {
	rows, err := conn.Query(`SELECT timestamp, rate_u_hr FROM basal_rates ORDER BY datetime(timestamp) ASC`)
	if err != nil {
		return nil
	}
	defer rows.Close()

	var out []insightBasal
	for rows.Next() {
		var tsStr string
		var rate float64
		if err := rows.Scan(&tsStr, &rate); err != nil {
			continue
		}
		// Track A (A6): explicit 0.0 U/hr suspensions are real data and are kept;
		// only corrupt negative rates are dropped. Rate positivity is never used
		// as a validity bit.
		if ts, parseErr := parseFlexibleTimestamp(tsStr); parseErr == nil && rate >= 0 {
			out = append(out, insightBasal{ts: ts.UTC(), rate: rate})
		}
	}
	return out
}

func filterBGsInWindow(bgs []insightBGPoint, mealTS time.Time, dur time.Duration) []insightBGPoint {
	if len(bgs) == 0 {
		return nil
	}
	endTS := mealTS.Add(dur)
	startIdx := sort.Search(len(bgs), func(i int) bool {
		return bgs[i].ts.After(mealTS)
	})
	var out []insightBGPoint
	for i := startIdx; i < len(bgs); i++ {
		if bgs[i].ts.After(endTS) {
			break
		}
		out = append(out, bgs[i])
	}
	return out
}

func findStoredPredictionForMeal(preds []insightPrediction, mealTS time.Time) *insightPrediction {
	if len(preds) == 0 {
		return nil
	}
	// Prefer a prediction created in [mealTS, mealTS+20m] (meal already reflected in forecast),
	// otherwise fall back to [mealTS-30m, mealTS].
	var bestAfter *insightPrediction
	var bestAfterDiff time.Duration
	var bestBefore *insightPrediction
	var bestBeforeDiff time.Duration

	for i := range preds {
		diff := preds[i].createdAt.Sub(mealTS)
		if diff >= 0 && diff <= 20*time.Minute {
			if bestAfter == nil || diff < bestAfterDiff {
				bestAfter = &preds[i]
				bestAfterDiff = diff
			}
		} else if diff < 0 && diff >= -30*time.Minute {
			absDiff := -diff
			if bestBefore == nil || absDiff < bestBeforeDiff {
				bestBefore = &preds[i]
				bestBeforeDiff = absDiff
			}
		}
	}
	if bestAfter != nil {
		return bestAfter
	}
	return bestBefore
}

func interpolateCurveAt(curve []float64, createdAt, targetTS time.Time) (float64, bool) {
	if len(curve) == 0 {
		return 0, false
	}
	stepF := targetTS.Sub(createdAt).Minutes() / 5.0
	if stepF < 0 || stepF > float64(len(curve)-1) {
		return 0, false
	}
	i0 := int(math.Floor(stepF))
	i1 := int(math.Ceil(stepF))
	if i0 < 0 || i1 >= len(curve) {
		return 0, false
	}
	v0, v1 := curve[i0], curve[i1]
	if math.IsNaN(v0) || math.IsInf(v0, 0) || v0 <= 0 {
		return 0, false
	}
	if i0 == i1 {
		return v0, true
	}
	if math.IsNaN(v1) || math.IsInf(v1, 0) || v1 <= 0 {
		return v0, true
	}
	frac := stepF - float64(i0)
	return v0 + frac*(v1-v0), true
}

func computeMealResiduals(
	m insightMeal,
	mealBGs []insightBGPoint,
	preds []insightPrediction,
	allMeals []insightMeal,
	boluses []insightBolus,
	basals []insightBasal,
	allBGs []insightBGPoint,
	weight float64,
	champParams []float64,
	allowODERollout bool,
) (mealResidualStats, bool) {
	var stats mealResidualStats
	pred := findStoredPredictionForMeal(preds, m.ts)
	var rolloutCurve []float64
	rolloutStart := m.ts
	usedODE := false

	if pred != nil {
		rolloutCurve = pred.curve
		rolloutStart = pred.createdAt
	} else if allowODERollout {
		if anchorBG, ok := findPreMealAnchorBG(allBGs, m.ts); ok {
			rolloutCurve = simulateMealRolloutCurve(m, anchorBG, allMeals, boluses, basals, weight, champParams)
			rolloutStart = m.ts
			usedODE = true
		}
	}

	if len(rolloutCurve) == 0 {
		return stats, usedODE
	}

	var sum04, sumAbs04, sumSq04 float64
	var sum36, sumAbs36 float64
	for _, bg := range mealBGs {
		dtMin := bg.ts.Sub(m.ts).Minutes()
		if dtMin <= 0 || dtMin > lateWindowMaxMinutes {
			continue
		}
		predBG, ok := interpolateCurveAt(rolloutCurve, rolloutStart, bg.ts)
		if !ok {
			continue
		}
		resid := bg.val - predBG
		if math.IsNaN(resid) || math.IsInf(resid, 0) {
			continue
		}
		if dtMin <= earlyWindowMaxMinutes {
			sum04 += resid
			sumAbs04 += math.Abs(resid)
			sumSq04 += resid * resid
			stats.obsCount04++
		}
		if dtMin >= lateWindowMinMinutes && dtMin <= lateWindowMaxMinutes {
			sum36 += resid
			sumAbs36 += math.Abs(resid)
			stats.obsCount36++
		}
	}

	if stats.obsCount04 > 0 {
		n := float64(stats.obsCount04)
		stats.mean04 = sum04 / n
		stats.mae04 = sumAbs04 / n
		stats.mse04 = sumSq04 / n
	}
	if stats.obsCount36 > 0 {
		n := float64(stats.obsCount36)
		stats.mean36 = sum36 / n
		stats.mae36 = sumAbs36 / n
	}
	return stats, usedODE
}

func findPreMealAnchorBG(allBGs []insightBGPoint, mealTS time.Time) (float64, bool) {
	if len(allBGs) == 0 {
		return 0, false
	}
	minTS := mealTS.Add(-90 * time.Minute)
	maxTS := mealTS.Add(15 * time.Minute)
	bestDiff := time.Duration(1<<62 - 1)
	bestVal := 0.0
	found := false
	for _, bg := range allBGs {
		if bg.ts.Before(minTS) || bg.ts.After(maxTS) {
			continue
		}
		diff := mealTS.Sub(bg.ts)
		if diff < 0 {
			diff = -diff
		}
		if !found || diff < bestDiff {
			bestDiff = diff
			bestVal = bg.val
			found = true
		}
	}
	return bestVal, found
}

func simulateMealRolloutCurve(
	meal insightMeal,
	anchorBG float64,
	allMeals []insightMeal,
	boluses []insightBolus,
	basals []insightBasal,
	weight float64,
	champParams []float64,
) []float64 {
	// Track A (A6): bound how long a programmed rate is carried. Previously the
	// latest-before-t rate was carried indefinitely (and defaulted to 1.125 with
	// no data); now a point older than insightBasalFreshness is not treated as
	// valid evidence, and the configured modeling assumption (1.125) is used
	// explicitly as an assumption, never presented as observed. A known 0.0 U/hr
	// suspension within its freshness window passes through unchanged.
	const insightBasalFreshness = 2 * time.Hour
	basalAt := func(t time.Time) float64 {
		var chosen *insightBasal
		for i := range basals {
			if !basals[i].ts.After(t) {
				chosen = &basals[i]
			} else {
				break
			}
		}
		if chosen != nil && t.Sub(chosen.ts) <= insightBasalFreshness {
			return chosen.rate // known point, including explicit 0.0 suspensions
		}
		// No fresh evidence: explicit configured modeling assumption (not observed).
		return 1.125
	}

	sm := stubbington.NewStubbingtonModel(weight, 110.0, basalAt(meal.ts), 720.0)
	if len(champParams) > 0 {
		sm.ApplyTuning(champParams)
	}
	sm.InjectBG(anchorBG)

	const numSteps = (postMealWindowHours * 60) / 5
	curve := make([]float64, numSteps+1)
	curve[0] = anchorBG

	windowEnd := meal.ts.Add(postMealWindowHours * time.Hour)
	var windowMeals []insightMeal
	for _, m := range allMeals {
		if !m.ts.Before(meal.ts) && m.ts.Before(windowEnd) {
			windowMeals = append(windowMeals, m)
		}
	}
	var windowBoluses []insightBolus
	for _, b := range boluses {
		if !b.ts.Before(meal.ts.Add(-30*time.Minute)) && b.ts.Before(windowEnd) {
			windowBoluses = append(windowBoluses, b)
		}
	}

	for step := 0; step < numSteps; step++ {
		tStart := meal.ts.Add(time.Duration(step*5) * time.Minute)
		tEnd := tStart.Add(5 * time.Minute)
		sm.SetBasalRate(basalAt(tStart))
		localTS := tStart.Local()
		sm.SetWallClockHour(float64(localTS.Hour()) + float64(localTS.Minute())/60.0)

		for _, wm := range windowMeals {
			if !wm.ts.Before(tStart) && wm.ts.Before(tEnd) {
				if wm.carbsG > 0 || wm.fatG > 0 || wm.proteinG > 0 {
					sm.AddMeal(wm.carbsG, wm.sugarG, wm.fatG, wm.proteinG, wm.fiberG, float64(wm.glycemicIndex))
				}
			}
		}
		for _, wb := range windowBoluses {
			if wb.kind == "extended" && wb.durationMin > 0 {
				extEnd := wb.ts.Add(time.Duration(wb.durationMin) * time.Minute)
				if !tStart.Before(wb.ts) && tStart.Before(extEnd) {
					stepU := wb.units * (5.0 / float64(wb.durationMin))
					sm.AddInsulin(stepU)
				}
			} else if !wb.ts.Before(tStart) && wb.ts.Before(tEnd) {
				sm.AddInsulin(wb.units)
			}
		}

		for t := 0.0; t < 5.0; t += 1.0 {
			nextState := solver.Integrate(t, sm.GetStateVector(), 1.0, sm.Equations)
			sm.SetStateVector(nextState)
		}
		bg := sm.GetBG()
		if math.IsNaN(bg) || math.IsInf(bg, 0) || bg <= 0 {
			bg = curve[step]
		}
		curve[step+1] = bg
	}
	return curve
}

func mondayWeekStart(ts time.Time) string {
	utc := ts.UTC()
	wd := int(utc.Weekday())
	// Sunday=0 -> offset 6; Monday=1 -> offset 0; ...
	offset := (wd + 6) % 7
	monday := time.Date(utc.Year(), utc.Month(), utc.Day(), 0, 0, 0, 0, time.UTC).AddDate(0, 0, -offset)
	return monday.Format("2006-01-02")
}

func safeDiv(num, den float64) float64 {
	if den == 0 || math.IsNaN(num) || math.IsInf(num, 0) || math.IsNaN(den) || math.IsInf(den, 0) {
		return 0
	}
	res := num / den
	if math.IsNaN(res) || math.IsInf(res, 0) {
		return 0
	}
	return res
}

func safeSqrt(v float64) float64 {
	if v <= 0 || math.IsNaN(v) || math.IsInf(v, 0) {
		return 0
	}
	return math.Sqrt(v)
}

func safeRound1(v float64) float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return 0
	}
	return math.Round(v*10.0) / 10.0
}

func safeRound2(v float64) float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return 0
	}
	return math.Round(v*100.0) / 100.0
}

func safePearsonR(xs, ys []float64) *float64 {
	n := len(xs)
	if n < 3 || len(ys) != n {
		return nil
	}
	var sumX, sumY float64
	for i := 0; i < n; i++ {
		if math.IsNaN(xs[i]) || math.IsInf(xs[i], 0) || math.IsNaN(ys[i]) || math.IsInf(ys[i], 0) {
			return nil
		}
		sumX += xs[i]
		sumY += ys[i]
	}
	meanX := sumX / float64(n)
	meanY := sumY / float64(n)
	var num, denX, denY float64
	for i := 0; i < n; i++ {
		dx := xs[i] - meanX
		dy := ys[i] - meanY
		num += dx * dy
		denX += dx * dx
		denY += dy * dy
	}
	denom := math.Sqrt(denX * denY)
	if denom <= 1e-12 || math.IsNaN(denom) || math.IsInf(denom, 0) {
		return nil
	}
	r := num / denom
	if math.IsNaN(r) || math.IsInf(r, 0) {
		return nil
	}
	if r > 1 {
		r = 1
	} else if r < -1 {
		r = -1
	}
	out := safeRound2(r)
	return &out
}
