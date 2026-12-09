package main

import (
	"betadaemon/core/mpc"
	"encoding/json"
	"math"
	"net/http"
	"testing"
	"time"
)

func TestRunOptimization_IncludesClinicalCounterfactual(t *testing.T) {
	setupTestDB(t)
	invalidateOptCache()
	t.Cleanup(invalidateOptCache)
	seedChampionParamsForSyncTest(t)

	fixedNow := time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)
	origNowUTC := nowUTC
	nowUTC = func() time.Time { return fixedNow }
	t.Cleanup(func() { nowUTC = origNowUTC })

	if _, err := db.Exec(`INSERT INTO basal_rates (timestamp, rate_u_hr) VALUES (?, ?)`,
		fixedNow.Add(-9*time.Hour).Format("2006-01-02 15:04:05"), 1.05); err != nil {
		t.Fatalf("seed basal: %v", err)
	}
	for _, kv := range []struct {
		key   string
		value float64
	}{{"icr", 10.0}, {"cf", 40.0}, {"target_bg", 110.0}} {
		if _, err := db.Exec(`INSERT OR REPLACE INTO user_settings (key, value) VALUES (?, ?)`, kv.key, kv.value); err != nil {
			t.Fatalf("set user setting %s: %v", kv.key, err)
		}
	}

	// Seed 2 hours of steady CGM history ending at 150 mg/dL, plus 1.0U bolus 60m ago.
	for i := 24; i >= 0; i-- {
		ts := fixedNow.Add(-time.Duration(i*5) * time.Minute)
		if err := LogBGReading(ts, 150.0, "cgm", "Dexcom"); err != nil {
			t.Fatalf("LogBGReading(-%dm): %v", i*5, err)
		}
	}
	if err := LogInsulinWithDuration(fixedNow.Add(-60*time.Minute), 1.0, "rapid", 0); err != nil {
		t.Fatalf("LogInsulinWithDuration: %v", err)
	}

	resp, err := RunOptimization(OptimizeRequest{
		Weight:       81.87,
		CarbsG:       60.0,
		FatG:         15.0,
		ProteinG:     20.0,
		DeliveryMode: "split_bolus",
	})
	if err != nil {
		t.Fatalf("RunOptimization: %v", err)
	}
	if !resp.IsCoherent {
		t.Fatalf("expected coherent run, got reason=%q", resp.CoherenceReason)
	}
	if resp.ClinicalCounterfactual == nil {
		t.Fatalf("expected clinical_counterfactual to be populated on coherent run")
	}

	cf := resp.ClinicalCounterfactual
	expRef, ok := computeICRReferenceBolus(60.0, resp.StartingState.BG, 110.0, 10.0, 40.0, resp.StartingState.IOB)
	if !ok {
		t.Fatalf("expected valid reference bolus")
	}
	wantBolus := round1Clean(expRef)
	if math.Abs(cf.BolusU-wantBolus) > 1e-6 {
		t.Errorf("clinical_counterfactual.bolus_u = %.2f, want %.2f (BG0=%.1f, IOB0=%.2f)",
			cf.BolusU, wantBolus, resp.StartingState.BG, resp.StartingState.IOB)
	}
	if len(cf.Trajectory) != len(resp.BgCurve) || len(cf.Trajectory) == 0 {
		t.Errorf("trajectory length mismatch: cf=%d opt=%d", len(cf.Trajectory), len(resp.BgCurve))
	}
	if cf.PeakBG < cf.MinBG || cf.TIRPct < 0 || cf.TIRPct > 100 {
		t.Errorf("invalid counterfactual metrics: %+v", cf)
	}

	// Zero-clamp case: 0g carbs at 100 mg/dL (< target 110) with active IOB -> 0.0U.
	respClamp, err := RunOptimization(OptimizeRequest{
		Weight:       81.87,
		CarbsG:       0.0,
		DeliveryMode: "split_bolus",
	})
	if err != nil {
		t.Fatalf("RunOptimization(0g): %v", err)
	}
	if respClamp.ClinicalCounterfactual == nil {
		t.Fatalf("expected clinical_counterfactual on 0g run")
	}
	// With BG~150, (150-110)/40 = 1.0U minus IOB (~0.8U) >= 0; verify clamping via large IOB0 in helper.
	clampedCF := runClinicalCounterfactual(nil, "cgm", 240, nil, 10, 0, 0, 0, 0, 0, 90, 5.0, UserSettings{ICR: 10, CF: 40, TargetBG: 110})
	if clampedCF != nil {
		t.Errorf("expected nil when physModel is nil")
	}
	refNeg, okNeg := computeICRReferenceBolus(10.0, 90.0, 110.0, 10.0, 40.0, 5.0)
	if !okNeg || refNeg != 0.0 {
		t.Errorf("expected clamped ref=0.0 when IOB exceeds need, got %.2f (ok=%v)", refNeg, okNeg)
	}

	// Stale BG lockout (>60m) must omit clinical_counterfactual.
	nowUTC = func() time.Time { return fixedNow.Add(90 * time.Minute) }
	invalidateOptCache()
	respStale, err := RunOptimization(OptimizeRequest{
		Weight:       81.87,
		CarbsG:       50.0,
		DeliveryMode: "split_bolus",
	})
	if err != nil {
		t.Fatalf("RunOptimization(stale): %v", err)
	}
	if respStale.IsCoherent {
		t.Fatalf("expected stale run to be incoherent")
	}
	if respStale.ClinicalCounterfactual != nil {
		t.Errorf("expected nil clinical_counterfactual on stale lockout, got %+v", respStale.ClinicalCounterfactual)
	}
}

func TestClassifyCounterfactualOutcome_WinsTiesLosses(t *testing.T) {
	cases := []struct {
		name                             string
		actPeak, actMin, actTIR          float64
		cfPeak, cfMin, cfTIR             float64
		wantOutcome                      string
		wantReasonSubstr                 string
	}{
		{
			name: "win by hypo avoided",
			actPeak: 175, actMin: 84, actTIR: 92,
			cfPeak: 165, cfMin: 62, cfTIR: 88,
			wantOutcome: "win",
		},
		{
			name: "loss by actual hypo incurred",
			actPeak: 150, actMin: 64, actTIR: 85,
			cfPeak: 172, cfMin: 88, cfTIR: 88,
			wantOutcome: "loss",
		},
		{
			name: "win by higher TIR",
			actPeak: 178, actMin: 95, actTIR: 90,
			cfPeak: 192, cfMin: 90, cfTIR: 78,
			wantOutcome: "win",
		},
		{
			name: "loss by clinical higher TIR",
			actPeak: 215, actMin: 105, actTIR: 62,
			cfPeak: 178, cfMin: 95, cfTIR: 85,
			wantOutcome: "loss",
		},
		{
			name: "win by lower peak within TIR deadband",
			actPeak: 155, actMin: 95, actTIR: 100,
			cfPeak: 172, cfMin: 92, cfTIR: 98,
			wantOutcome: "win",
		},
		{
			name: "loss by clinical lower peak within TIR deadband",
			actPeak: 176, actMin: 95, actTIR: 98,
			cfPeak: 158, cfMin: 92, cfTIR: 100,
			wantOutcome: "loss",
		},
		{
			name: "tie within deadbands",
			actPeak: 164, actMin: 92, actTIR: 92,
			cfPeak: 169, cfMin: 90, cfTIR: 90,
			wantOutcome: "tie",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, reason := classifyCounterfactualOutcome(tc.actPeak, tc.actMin, tc.actTIR, tc.cfPeak, tc.cfMin, tc.cfTIR)
			if got != tc.wantOutcome {
				t.Errorf("outcome = %q (%q), want %q", got, reason, tc.wantOutcome)
			}
			if reason == "" {
				t.Errorf("expected non-empty outcome reason")
			}
		})
	}
}

func TestCounterfactualScorecardEndpoint_SyntheticMealsAndCausality(t *testing.T) {
	setupTestDB(t)
	seedChampionParamsForSyncTest(t)
	handler := enableCORS(buildAPIMux())

	// 1. Empty DB returns structured 200 with nil delta averages and empty meals array.
	recEmpty := doJSONRequest(t, handler, http.MethodGet, "/api/research/counterfactual?days=14", nil)
	if recEmpty.Code != http.StatusOK {
		t.Fatalf("empty GET /api/research/counterfactual status=%d body=%s", recEmpty.Code, recEmpty.Body.String())
	}
	var emptyResp CounterfactualScorecardResponse
	if err := json.Unmarshal(recEmpty.Body.Bytes(), &emptyResp); err != nil {
		t.Fatalf("decode empty response: %v", err)
	}
	if emptyResp.MealsEvaluated != 0 || emptyResp.AvgPeakDeltaMgDl != nil || emptyResp.AvgTIRDeltaPct != nil || len(emptyResp.Meals) != 0 {
		t.Fatalf("unexpected empty scorecard: %+v", emptyResp)
	}
	if emptyResp.BaselineLabel != counterfactualBaselineLabel {
		t.Fatalf("baseline_label = %q, want %q", emptyResp.BaselineLabel, counterfactualBaselineLabel)
	}

	// 2. Seed synthetic clinical settings, basal rate, and 4 past optimized meals:
	//    - Meal 1 (-3d): Win (flat ~125 mg/dL post-meal vs higher/spiking clinical upfront)
	//    - Meal 2 (-2d): Loss (post-meal dipped to 62 mg/dL hypo; clinical stayed >=70)
	//    - Meal 3 (-1d): Excluded by site_leak window
	//    - Meal 4 (-12h): No post-meal BG readings in 0-4h
	now := nowUTC().Truncate(time.Minute)
	for _, kv := range []struct {
		key   string
		value float64
	}{{"icr", 10.0}, {"cf", 40.0}, {"target_bg", 110.0}} {
		if _, err := db.Exec(`INSERT OR REPLACE INTO user_settings (key, value) VALUES (?, ?)`, kv.key, kv.value); err != nil {
			t.Fatalf("set user setting %s: %v", kv.key, err)
		}
	}
	if _, err := db.Exec(`INSERT INTO basal_rates (timestamp, rate_u_hr) VALUES (?, ?)`,
		now.Add(-5*24*time.Hour).Format("2006-01-02 15:04:05"), 1.05); err != nil {
		t.Fatalf("seed basal: %v", err)
	}

	insertRec := func(ts time.Time, startBG, carbs, fat, prot, immU, delU float64, prebolus int, notes string) {
		t.Helper()
		_, err := db.Exec(`INSERT INTO recommendation_log
			(created_at, starting_bg, model_name, lstm_enabled, meal_carbs_g, meal_fat_g, meal_protein_g,
			 recommended_immediate, recommended_delayed, recommended_delay_min, recommended_prebolus_min, user_notes)
			VALUES (?, ?, 'Stubbington-Padova', 0, ?, ?, ?, ?, ?, 60, ?, ?)`,
			ts.UTC().Format("2006-01-02 15:04:05"),
			startBG, carbs, fat, prot, immU, delU, prebolus, notes,
		)
		if err != nil {
			t.Fatalf("insert recommendation_log: %v", err)
		}
	}

	// Meal 1: 3 days ago — pre-meal CGM at 135 mg/dL, meal 75g carbs, 0 IOB before decision,
	// executed bolus at decision time (must NOT leak into starting_iob!).
	m1Decision := now.Add(-72 * time.Hour)
	m1Meal := m1Decision.Add(15 * time.Minute)
	for k := 12; k >= 0; k-- {
		if err := LogBGReading(m1Decision.Add(-time.Duration(k*5)*time.Minute), 135.0, "cgm", "Dexcom"); err != nil {
			t.Fatalf("m1 pre BG: %v", err)
		}
	}
	if err := LogMealWithTime(m1Meal, "Chicken Bowl", 75.0, 12.0, 35.0, 6.0, 5.0, 55); err != nil {
		t.Fatalf("m1 meal: %v", err)
	}
	if err := LogInsulinWithDuration(m1Decision, 8.0, "rapid", 0); err != nil {
		t.Fatalf("m1 bolus: %v", err)
	}
	insertRec(m1Decision, 135.0, 75.0, 12.0, 35.0, 5.5, 2.5, 15, "Chicken Bowl")
	// Post-meal observations for Meal 1: well-controlled 125-145 mg/dL (100% TIR, peak 145).
	for k := 1; k <= 24; k++ {
		bg := 130.0 + float64(k%4)*5.0
		if err := LogBGReading(m1Meal.Add(time.Duration(k*10)*time.Minute), bg, "cgm", "Dexcom"); err != nil {
			t.Fatalf("m1 post BG: %v", err)
		}
	}

	// Meal 2: 2 days ago — pre-meal BG 112 mg/dL, small 30g carb snack, actual post-meal hit 62 mg/dL hypo
	// and spiked to 220 mg/dL while clinical stayed in range -> explicit LOSS!
	m2Decision := now.Add(-48 * time.Hour)
	m2Meal := m2Decision
	for k := 12; k >= 0; k-- {
		if err := LogBGReading(m2Decision.Add(-time.Duration(k*5)*time.Minute), 112.0, "cgm", "Dexcom"); err != nil {
			t.Fatalf("m2 pre BG: %v", err)
		}
	}
	if err := LogMealWithTime(m2Meal, "Bagel Snack", 30.0, 4.0, 8.0, 4.0, 2.0, 70); err != nil {
		t.Fatalf("m2 meal: %v", err)
	}
	if err := LogInsulinWithDuration(m2Decision, 4.5, "rapid", 0); err != nil {
		t.Fatalf("m2 bolus: %v", err)
	}
	insertRec(m2Decision, 112.0, 30.0, 4.0, 8.0, 4.5, 0.0, 0, "Bagel Snack")
	for k := 1; k <= 12; k++ {
		bg := 215.0
		if k >= 10 {
			bg = 62.0
		}
		if err := LogBGReading(m2Meal.Add(time.Duration(k*15)*time.Minute), bg, "cgm", "Dexcom"); err != nil {
			t.Fatalf("m2 post BG: %v", err)
		}
	}

	// Meal 3: 1 day ago — site_leak exclusion window overlaps post-meal window -> skipped_excluded.
	m3Decision := now.Add(-24 * time.Hour)
	if err := LogBGReading(m3Decision.Add(-10*time.Minute), 130.0, "cgm", "Dexcom"); err != nil {
		t.Fatalf("m3 pre BG: %v", err)
	}
	insertRec(m3Decision, 130.0, 45.0, 10.0, 15.0, 4.5, 0.0, 0, "Site Leak Dinner")
	if err := LogBGReading(m3Decision.Add(60*time.Minute), 290.0, "cgm", "Dexcom"); err != nil {
		t.Fatalf("m3 post BG: %v", err)
	}
	if _, err := CreateExclusionWindow(m3Decision.Add(30*time.Minute), m3Decision.Add(2*time.Hour), "site_leak", "kinked cannula"); err != nil {
		t.Fatalf("m3 exclusion: %v", err)
	}

	// Meal 4: 12 hours ago — followed bolus, but no post-meal BG readings -> skipped_insufficient_bg.
	m4Decision := now.Add(-12 * time.Hour)
	if err := LogBGReading(m4Decision.Add(-5*time.Minute), 120.0, "cgm", "Dexcom"); err != nil {
		t.Fatalf("m4 pre BG: %v", err)
	}
	if err := LogInsulinWithDuration(m4Decision, 4.0, "rapid", 0); err != nil {
		t.Fatalf("m4 bolus: %v", err)
	}
	insertRec(m4Decision, 120.0, 40.0, 8.0, 12.0, 4.0, 0.0, 0, "Unobserved Meal")

	recPop := doJSONRequest(t, handler, http.MethodGet, "/api/research/counterfactual?days=14", nil)
	if recPop.Code != http.StatusOK {
		t.Fatalf("populated GET status=%d body=%s", recPop.Code, recPop.Body.String())
	}
	var resp CounterfactualScorecardResponse
	if err := json.Unmarshal(recPop.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode populated response: %v", err)
	}

	if resp.MealsEvaluated != 2 {
		t.Fatalf("meals_evaluated = %d, want 2 (skipped_excluded=%d, skipped_insufficient_bg=%d, skipped_no_state=%d)",
			resp.MealsEvaluated, resp.SkippedExcluded, resp.SkippedInsufficientBG, resp.SkippedNoState)
	}
	if resp.SkippedExcluded != 1 || resp.SkippedInsufficientBG != 1 {
		t.Errorf("skips = (excl=%d, insuff_bg=%d), want (1, 1)", resp.SkippedExcluded, resp.SkippedInsufficientBG)
	}
	if resp.Wins+resp.Ties+resp.Losses != resp.MealsEvaluated {
		t.Errorf("wins(%d)+ties(%d)+losses(%d) != meals_evaluated(%d)", resp.Wins, resp.Ties, resp.Losses, resp.MealsEvaluated)
	}
	if resp.Losses < 1 {
		t.Errorf("expected at least 1 explicit loss from Meal 2 hypo/spike, got losses=%d (meals=%+v)", resp.Losses, resp.Meals)
	}
	if resp.AvgPeakDeltaMgDl == nil || resp.AvgTIRDeltaPct == nil {
		t.Fatalf("expected non-nil aggregate deltas when meals_evaluated > 0")
	}
	for _, row := range resp.Meals {
		// Verify causal anchor prevented the meal's own 4.5U-8.0U bolus from leaking into starting_iob.
		if row.StartingIOB > 0.5 {
			t.Errorf("meal %q starting_iob = %.2f (own bolus leaked into pre-meal state!)", row.MealName, row.StartingIOB)
		}
		if row.ComparisonMethod != "cgm_matched" {
			t.Errorf("meal %q comparison_method = %q, want cgm_matched", row.MealName, row.ComparisonMethod)
		}
		if row.AdherenceStatus != "followed" {
			t.Errorf("meal %q adherence_status = %q, want followed", row.MealName, row.AdherenceStatus)
		}
		if row.SampleCount != row.ObsCount {
			t.Errorf("meal %q sample_count = %d, want obs_count = %d", row.MealName, row.SampleCount, row.ObsCount)
		}
	}

	// 3. Invalid params / methods.
	recBad := doJSONRequest(t, handler, http.MethodGet, "/api/research/counterfactual?days=0", nil)
	if recBad.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for days=0, got %d", recBad.Code)
	}
	recPost := doJSONRequest(t, handler, http.MethodPost, "/api/research/counterfactual", nil)
	if recPost.Code != http.StatusMethodNotAllowed {
		t.Fatalf("expected 405 for POST, got %d", recPost.Code)
	}
}

func seedCounterfactualClinicalBasics(t *testing.T, now time.Time) {
	t.Helper()
	for _, kv := range []struct {
		key   string
		value float64
	}{{"icr", 10.0}, {"cf", 40.0}, {"target_bg", 110.0}} {
		if _, err := db.Exec(`INSERT OR REPLACE INTO user_settings (key, value) VALUES (?, ?)`, kv.key, kv.value); err != nil {
			t.Fatalf("set user setting %s: %v", kv.key, err)
		}
	}
	if _, err := db.Exec(`INSERT INTO basal_rates (timestamp, rate_u_hr) VALUES (?, ?)`,
		now.Add(-7*24*time.Hour).Format("2006-01-02 15:04:05"), 1.05); err != nil {
		t.Fatalf("seed basal: %v", err)
	}
}

func seedCounterfactualRec(t *testing.T, ts time.Time, startBG, carbs, fat, prot, immU, delU float64, prebolus int, notes string) int64 {
	t.Helper()
	res, err := db.Exec(`INSERT INTO recommendation_log
		(created_at, starting_bg, model_name, lstm_enabled, meal_carbs_g, meal_fat_g, meal_protein_g,
		 recommended_immediate, recommended_delayed, recommended_delay_min, recommended_prebolus_min, user_notes)
		VALUES (?, ?, 'Stubbington-Padova', 0, ?, ?, ?, ?, ?, 60, ?, ?)`,
		ts.UTC().Format("2006-01-02 15:04:05"),
		startBG, carbs, fat, prot, immU, delU, prebolus, notes,
	)
	if err != nil {
		t.Fatalf("insert recommendation_log: %v", err)
	}
	id, _ := res.LastInsertId()
	return id
}

func TestCounterfactualScorecard_OverlappingMealAndSmallSnackExclusion(t *testing.T) {
	setupTestDB(t)
	seedChampionParamsForSyncTest(t)
	handler := enableCORS(buildAPIMux())

	now := nowUTC().Truncate(time.Minute)
	seedCounterfactualClinicalBasics(t, now)

	seedPreAndPostCGM := func(tMeal time.Time, preBG float64, postBGs []float64) {
		t.Helper()
		for k := 12; k >= 0; k-- {
			if err := LogBGReading(tMeal.Add(-time.Duration(k*5)*time.Minute), preBG, "cgm", "Dexcom"); err != nil {
				t.Fatalf("pre CGM: %v", err)
			}
		}
		for idx, val := range postBGs {
			if err := LogBGReading(tMeal.Add(time.Duration((idx+1)*15)*time.Minute), val, "cgm", "Dexcom"); err != nil {
				t.Fatalf("post CGM: %v", err)
			}
		}
	}

	// 1. 15g truffle snack (-48h) followed 60m later by a 110g pizza dinner + 22U bolus + hypo (58 mg/dL).
	truffleTime := now.Add(-48 * time.Hour)
	seedPreAndPostCGM(truffleTime, 120.0, []float64{130, 145, 160, 175, 140, 95, 58, 65})
	if err := LogMealWithTime(truffleTime, "Single Truffle", 15.0, 6.0, 2.0, 10.0, 1.0, 65); err != nil {
		t.Fatalf("truffle meal: %v", err)
	}
	if err := LogInsulinWithDuration(truffleTime, 1.5, "rapid", 0); err != nil {
		t.Fatalf("truffle bolus: %v", err)
	}
	seedCounterfactualRec(t, truffleTime, 120.0, 15.0, 6.0, 2.0, 1.5, 0, 0, "Single Truffle")

	pizzaTime := truffleTime.Add(60 * time.Minute)
	if err := LogMealWithTime(pizzaTime, "Pizza Feast", 110.0, 40.0, 38.0, 8.0, 4.0, 60); err != nil {
		t.Fatalf("pizza meal: %v", err)
	}
	if err := LogInsulinWithDuration(pizzaTime, 22.0, "rapid", 0); err != nil {
		t.Fatalf("pizza bolus: %v", err)
	}

	// 2. 30g snack (-36h) followed 90m later by a 55g lunch + 5.5U bolus -> overlapping window.
	snackTime := now.Add(-36 * time.Hour)
	seedPreAndPostCGM(snackTime, 125.0, []float64{135, 145, 155, 170, 185, 160, 140, 120})
	if err := LogMealWithTime(snackTime, "Granola Bar", 30.0, 5.0, 4.0, 10.0, 2.0, 60); err != nil {
		t.Fatalf("granola meal: %v", err)
	}
	if err := LogInsulinWithDuration(snackTime, 3.0, "rapid", 0); err != nil {
		t.Fatalf("granola bolus: %v", err)
	}
	seedCounterfactualRec(t, snackTime, 125.0, 30.0, 5.0, 4.0, 3.0, 0, 0, "Granola Bar")

	lunchTime := snackTime.Add(90 * time.Minute)
	if err := LogMealWithTime(lunchTime, "Sandwich Lunch", 55.0, 12.0, 22.0, 5.0, 4.0, 55); err != nil {
		t.Fatalf("lunch meal: %v", err)
	}
	if err := LogInsulinWithDuration(lunchTime, 5.5, "rapid", 0); err != nil {
		t.Fatalf("lunch bolus: %v", err)
	}

	// 3. 40g breakfast (-24h) followed 75m later by an unlinked 6.0U correction bolus -> overlapping window.
	bfastTime := now.Add(-24 * time.Hour)
	seedPreAndPostCGM(bfastTime, 130.0, []float64{145, 160, 180, 190, 150, 120, 105, 95})
	if err := LogMealWithTime(bfastTime, "Toast Breakfast", 40.0, 6.0, 10.0, 4.0, 3.0, 65); err != nil {
		t.Fatalf("bfast meal: %v", err)
	}
	if err := LogInsulinWithDuration(bfastTime, 4.0, "rapid", 0); err != nil {
		t.Fatalf("bfast bolus: %v", err)
	}
	seedCounterfactualRec(t, bfastTime, 130.0, 40.0, 6.0, 10.0, 4.0, 0, 0, "Toast Breakfast")
	if err := LogInsulinWithDuration(bfastTime.Add(75*time.Minute), 6.0, "rapid", 0); err != nil {
		t.Fatalf("unrelated correction bolus: %v", err)
	}

	// 4. Clean isolated 60g dinner (-12h) with followed 6.0U bolus and 12 post-meal CGM readings.
	cleanTime := now.Add(-12 * time.Hour)
	seedPreAndPostCGM(cleanTime, 128.0, []float64{135, 142, 148, 146, 140, 134, 128, 122, 118, 115, 114, 112})
	if err := LogMealWithTime(cleanTime, "Clean Salmon Dinner", 60.0, 16.0, 35.0, 4.0, 5.0, 50); err != nil {
		t.Fatalf("clean meal: %v", err)
	}
	if err := LogInsulinWithDuration(cleanTime, 6.0, "rapid", 0); err != nil {
		t.Fatalf("clean bolus: %v", err)
	}
	seedCounterfactualRec(t, cleanTime, 128.0, 60.0, 16.0, 35.0, 6.0, 0, 0, "Clean Salmon Dinner")

	rec := doJSONRequest(t, handler, http.MethodGet, "/api/research/counterfactual?days=14", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET counterfactual status=%d body=%s", rec.Code, rec.Body.String())
	}
	var resp CounterfactualScorecardResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}

	if resp.MealsEvaluated != 1 {
		t.Fatalf("meals_evaluated = %d, want 1 (meals=%+v)", resp.MealsEvaluated, resp.Meals)
	}
	if resp.Meals[0].MealName != "Clean Salmon Dinner" {
		t.Errorf("evaluated meal = %q, want Clean Salmon Dinner", resp.Meals[0].MealName)
	}
	if resp.SkippedSmallSnack < 1 {
		t.Errorf("skipped_small_snack = %d, want >= 1", resp.SkippedSmallSnack)
	}
	if resp.SkippedOverlapping != 2 {
		t.Errorf("skipped_overlapping = %d, want 2", resp.SkippedOverlapping)
	}
	if resp.SkippedUnoptimized != 2 {
		t.Errorf("skipped_unoptimized = %d, want 2 (pizza + sandwich)", resp.SkippedUnoptimized)
	}
}

func TestCounterfactualScorecard_SparseFingerstickExclusion(t *testing.T) {
	setupTestDB(t)
	seedChampionParamsForSyncTest(t)
	handler := enableCORS(buildAPIMux())

	now := nowUTC().Truncate(time.Minute)
	seedCounterfactualClinicalBasics(t, now)

	// Meal A (-36h): fingerstick-only with only n=2 post-meal readings -> skipped_insufficient_bg.
	mA := now.Add(-36 * time.Hour)
	for _, off := range []int{-60, -30, -5} {
		if err := LogBGReading(mA.Add(time.Duration(off)*time.Minute), 125.0, "fingerstick", "manual"); err != nil {
			t.Fatalf("mA pre FS: %v", err)
		}
	}
	if err := LogMealWithTime(mA, "Sparse FS Meal", 45.0, 10.0, 15.0, 5.0, 2.0, 60); err != nil {
		t.Fatalf("mA meal: %v", err)
	}
	if err := LogInsulinWithDuration(mA, 4.5, "rapid", 0); err != nil {
		t.Fatalf("mA bolus: %v", err)
	}
	seedCounterfactualRec(t, mA, 125.0, 45.0, 10.0, 15.0, 4.5, 0, 0, "Sparse FS Meal")
	for _, off := range []int{60, 150} {
		if err := LogBGReading(mA.Add(time.Duration(off)*time.Minute), 160.0, "fingerstick", "manual"); err != nil {
			t.Fatalf("mA post FS: %v", err)
		}
	}

	// Meal B (-18h): fingerstick-only with n=3 post-meal readings -> evaluated via in_silico_ode.
	mB := now.Add(-18 * time.Hour)
	for _, off := range []int{-60, -30, -5} {
		if err := LogBGReading(mB.Add(time.Duration(off)*time.Minute), 130.0, "fingerstick", "manual"); err != nil {
			t.Fatalf("mB pre FS: %v", err)
		}
	}
	if err := LogMealWithTime(mB, "Three Check Meal", 55.0, 12.0, 20.0, 5.0, 3.0, 55); err != nil {
		t.Fatalf("mB meal: %v", err)
	}
	if err := LogInsulinWithDuration(mB, 5.5, "rapid", 0); err != nil {
		t.Fatalf("mB bolus: %v", err)
	}
	seedCounterfactualRec(t, mB, 130.0, 55.0, 12.0, 20.0, 5.5, 0, 0, "Three Check Meal")
	for _, off := range []int{60, 120, 180} {
		if err := LogBGReading(mB.Add(time.Duration(off)*time.Minute), 145.0, "fingerstick", "manual"); err != nil {
			t.Fatalf("mB post FS: %v", err)
		}
	}

	rec := doJSONRequest(t, handler, http.MethodGet, "/api/research/counterfactual?days=14", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET counterfactual status=%d body=%s", rec.Code, rec.Body.String())
	}
	var resp CounterfactualScorecardResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}

	if resp.SkippedInsufficientBG != 1 {
		t.Errorf("skipped_insufficient_bg = %d, want 1", resp.SkippedInsufficientBG)
	}
	if resp.MealsEvaluated != 1 {
		t.Fatalf("meals_evaluated = %d, want 1 (meals=%+v)", resp.MealsEvaluated, resp.Meals)
	}
	row := resp.Meals[0]
	if row.MealName != "Three Check Meal" {
		t.Errorf("evaluated meal = %q, want Three Check Meal", row.MealName)
	}
	if row.ComparisonMethod != "in_silico_ode" {
		t.Errorf("comparison_method = %q, want in_silico_ode", row.ComparisonMethod)
	}
	if row.ObsCount != 3 || row.SampleCount != 49 || row.SparseObs {
		t.Errorf("obs/sample/sparse = (%d, %d, %v), want (3, 49, false)", row.ObsCount, row.SampleCount, row.SparseObs)
	}
}

func TestCounterfactualScorecard_AdherenceAndUnoptimizedFiltering(t *testing.T) {
	setupTestDB(t)
	seedChampionParamsForSyncTest(t)
	handler := enableCORS(buildAPIMux())

	now := nowUTC().Truncate(time.Minute)
	seedCounterfactualClinicalBasics(t, now)

	seedMealCGM := func(tMeal time.Time) {
		t.Helper()
		for k := 12; k >= 0; k-- {
			if err := LogBGReading(tMeal.Add(-time.Duration(k*5)*time.Minute), 130.0, "cgm", "Dexcom"); err != nil {
				t.Fatalf("pre CGM: %v", err)
			}
		}
		for k := 1; k <= 12; k++ {
			if err := LogBGReading(tMeal.Add(time.Duration(k*15)*time.Minute), 140.0, "cgm", "Dexcom"); err != nil {
				t.Fatalf("post CGM: %v", err)
			}
		}
	}

	// 1. FOLLOWED: 50g carbs, rec 5.0U upfront, delivered 5.0U rapid.
	m1 := now.Add(-60 * time.Hour)
	seedMealCGM(m1)
	if err := LogMealWithTime(m1, "Followed Bowl", 50.0, 10.0, 20.0, 4.0, 3.0, 55); err != nil {
		t.Fatalf("m1 meal: %v", err)
	}
	if err := LogInsulinWithDuration(m1, 5.0, "rapid", 0); err != nil {
		t.Fatalf("m1 bolus: %v", err)
	}
	seedCounterfactualRec(t, m1, 130.0, 50.0, 10.0, 20.0, 5.0, 0, 0, "Followed Bowl")

	// 2. DEVIATED by dose (> +-15%): 50g carbs, rec 5.0U upfront, delivered 2.0U rapid.
	m2 := now.Add(-48 * time.Hour)
	seedMealCGM(m2)
	if err := LogMealWithTime(m2, "Underdosed Pasta", 50.0, 10.0, 15.0, 4.0, 2.0, 60); err != nil {
		t.Fatalf("m2 meal: %v", err)
	}
	if err := LogInsulinWithDuration(m2, 2.0, "rapid", 0); err != nil {
		t.Fatalf("m2 bolus: %v", err)
	}
	seedCounterfactualRec(t, m2, 130.0, 50.0, 10.0, 15.0, 5.0, 0, 0, "Underdosed Pasta")

	// 3. DEVIATED by delivery strategy: rec 2.0U imm + 4.0U extended/90m, delivered 6.0U rapid upfront.
	m3 := now.Add(-36 * time.Hour)
	seedMealCGM(m3)
	if err := LogMealWithTime(m3, "Strategy Deviated Pizza", 60.0, 25.0, 22.0, 5.0, 3.0, 60); err != nil {
		t.Fatalf("m3 meal: %v", err)
	}
	if err := LogInsulinWithDuration(m3, 6.0, "rapid", 0); err != nil {
		t.Fatalf("m3 bolus: %v", err)
	}
	if _, err := db.Exec(`INSERT INTO recommendation_log
		(created_at, starting_bg, model_name, lstm_enabled, meal_carbs_g, meal_fat_g, meal_protein_g,
		 recommended_immediate, recommended_delayed, recommended_delay_min, recommended_prebolus_min,
		 recommended_extended, recommended_extended_duration_min, recommended_extended_start_min, delivery_mode, user_notes)
		VALUES (?, 130.0, 'Stubbington-Padova', 0, 60.0, 25.0, 22.0, 2.0, 4.0, 0, 0, 4.0, 90, 0, 'extended_wave', 'Strategy Deviated Pizza')`,
		m3.UTC().Format("2006-01-02 15:04:05"),
	); err != nil {
		t.Fatalf("m3 rec: %v", err)
	}

	// 4. Unoptimized meal: 45g logged in meals + 4.5U bolus, no recommendation_log row.
	m4 := now.Add(-24 * time.Hour)
	seedMealCGM(m4)
	if err := LogMealWithTime(m4, "Unoptimized Taco", 45.0, 12.0, 18.0, 3.0, 2.0, 55); err != nil {
		t.Fatalf("m4 meal: %v", err)
	}
	if err := LogInsulinWithDuration(m4, 4.5, "rapid", 0); err != nil {
		t.Fatalf("m4 bolus: %v", err)
	}

	// Default include_deviated=false
	recDefault := doJSONRequest(t, handler, http.MethodGet, "/api/research/counterfactual?days=14", nil)
	if recDefault.Code != http.StatusOK {
		t.Fatalf("default GET status=%d body=%s", recDefault.Code, recDefault.Body.String())
	}
	var respDefault CounterfactualScorecardResponse
	if err := json.Unmarshal(recDefault.Body.Bytes(), &respDefault); err != nil {
		t.Fatalf("decode default: %v", err)
	}
	if respDefault.IncludeDeviated {
		t.Errorf("expected include_deviated=false by default")
	}
	if respDefault.MealsEvaluated != 1 {
		t.Fatalf("default meals_evaluated = %d, want 1", respDefault.MealsEvaluated)
	}
	if respDefault.Meals[0].MealName != "Followed Bowl" || respDefault.Meals[0].AdherenceStatus != "followed" {
		t.Errorf("unexpected default meal: %+v", respDefault.Meals[0])
	}
	if respDefault.SkippedDeviated != 2 || respDefault.SkippedUnoptimized != 1 {
		t.Errorf("skips = (deviated=%d, unopt=%d), want (2, 1)", respDefault.SkippedDeviated, respDefault.SkippedUnoptimized)
	}

	// Opt-in include_deviated=true
	recInc := doJSONRequest(t, handler, http.MethodGet, "/api/research/counterfactual?days=14&include_deviated=true", nil)
	if recInc.Code != http.StatusOK {
		t.Fatalf("include_deviated GET status=%d body=%s", recInc.Code, recInc.Body.String())
	}
	var respInc CounterfactualScorecardResponse
	if err := json.Unmarshal(recInc.Body.Bytes(), &respInc); err != nil {
		t.Fatalf("decode include_deviated: %v", err)
	}
	if !respInc.IncludeDeviated {
		t.Errorf("expected include_deviated=true")
	}
	if respInc.MealsEvaluated != 3 {
		t.Fatalf("include_deviated meals_evaluated = %d, want 3", respInc.MealsEvaluated)
	}
	if respInc.SkippedDeviated != 0 || respInc.SkippedUnoptimized != 1 {
		t.Errorf("include_deviated skips = (deviated=%d, unopt=%d), want (0, 1)", respInc.SkippedDeviated, respInc.SkippedUnoptimized)
	}
	deviatedCount := 0
	for _, m := range respInc.Meals {
		if m.AdherenceStatus == "deviated" {
			deviatedCount++
		}
	}
	if deviatedCount != 2 {
		t.Errorf("deviated rows count = %d, want 2", deviatedCount)
	}

	// Invalid include_deviated param
	recBad := doJSONRequest(t, handler, http.MethodGet, "/api/research/counterfactual?days=14&include_deviated=invalid", nil)
	if recBad.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for invalid include_deviated, got %d", recBad.Code)
	}
}

func TestCounterfactualScorecard_SamplingParity(t *testing.T) {
	t.Run("in_silico_ode identity parity", func(t *testing.T) {
		setupTestDB(t)
		seedChampionParamsForSyncTest(t)
		now := nowUTC().Truncate(time.Minute)
		seedCounterfactualClinicalBasics(t, now)

		mealTime := now.Add(-12 * time.Hour)
		for _, off := range []int{-90, -45, -10} {
			if err := LogBGReading(mealTime.Add(time.Duration(off)*time.Minute), 132.0, "fingerstick", "manual"); err != nil {
				t.Fatalf("pre FS: %v", err)
			}
		}

		cState, err := buildCausalEnKFStateAt(db, 81.87, 8, mealTime.Add(-5*time.Second))
		if err != nil {
			t.Fatalf("buildCausalEnKFStateAt: %v", err)
		}
		rawRef, ok := computeICRReferenceBolus(50.0, cState.EstMean, 110.0, 10.0, 40.0, cState.IOB)
		if !ok {
			t.Fatalf("computeICRReferenceBolus failed")
		}
		exactClinicalU := round1Clean(rawRef)

		if err := LogMealWithTime(mealTime, "Parity FS Meal", 50.0, 8.0, 18.0, 4.0, 3.0, 55); err != nil {
			t.Fatalf("meal: %v", err)
		}
		if err := LogInsulinWithDuration(mealTime, exactClinicalU, "rapid", 0); err != nil {
			t.Fatalf("bolus: %v", err)
		}
		seedCounterfactualRec(t, mealTime, cState.EstMean, 50.0, 8.0, 18.0, exactClinicalU, 0, 0, "Parity FS Meal")
		for _, off := range []int{60, 120, 180} {
			if err := LogBGReading(mealTime.Add(time.Duration(off)*time.Minute), 150.0, "fingerstick", "manual"); err != nil {
				t.Fatalf("post FS: %v", err)
			}
		}

		resp, err := ComputeCounterfactualScorecard(db, 14, now, time.UTC)
		if err != nil {
			t.Fatalf("ComputeCounterfactualScorecard: %v", err)
		}
		if resp.MealsEvaluated != 1 {
			t.Fatalf("meals_evaluated = %d, want 1", resp.MealsEvaluated)
		}
		row := resp.Meals[0]
		if row.ComparisonMethod != "in_silico_ode" || row.SampleCount != 49 {
			t.Fatalf("method/sample = (%q, %d), want (in_silico_ode, 49)", row.ComparisonMethod, row.SampleCount)
		}
		if row.ActualPeakBG != row.ClinicalPeakBG || row.ActualMinBG != row.ClinicalMinBG || row.ActualTIRPct != row.ClinicalTIRPct {
			t.Errorf("expected identical metrics for identical upfront bolus: actual=(%.1f, %.1f, %.1f) clinical=(%.1f, %.1f, %.1f)",
				row.ActualPeakBG, row.ActualMinBG, row.ActualTIRPct, row.ClinicalPeakBG, row.ClinicalMinBG, row.ClinicalTIRPct)
		}
		if row.PeakDeltaMgDl != 0 || row.MinDeltaMgDl != 0 || row.TIRDeltaPct != 0 || row.Outcome != "tie" {
			t.Errorf("expected zero deltas and tie, got peakDelta=%.1f minDelta=%.1f tirDelta=%.1f outcome=%q",
				row.PeakDeltaMgDl, row.MinDeltaMgDl, row.TIRDeltaPct, row.Outcome)
		}
	})

	t.Run("cgm_matched timestamp parity", func(t *testing.T) {
		setupTestDB(t)
		seedChampionParamsForSyncTest(t)
		now := nowUTC().Truncate(time.Minute)
		seedCounterfactualClinicalBasics(t, now)

		mealTime := now.Add(-12 * time.Hour)
		for k := 12; k >= 0; k-- {
			if err := LogBGReading(mealTime.Add(-time.Duration(k*5)*time.Minute), 135.0, "cgm", "Dexcom"); err != nil {
				t.Fatalf("pre CGM: %v", err)
			}
		}

		cState, err := buildCausalEnKFStateAt(db, 81.87, 8, mealTime.Add(-5*time.Second))
		if err != nil {
			t.Fatalf("buildCausalEnKFStateAt: %v", err)
		}
		rawRef, ok := computeICRReferenceBolus(60.0, cState.EstMean, 110.0, 10.0, 40.0, cState.IOB)
		if !ok {
			t.Fatalf("computeICRReferenceBolus failed")
		}
		clinicalU := round1Clean(rawRef)
		sched := mpc.DoseSchedule{
			MealStartMin: 0,
			Boluses:      []mpc.DiscreteBolus{{AtMin: 0, Units: clinicalU}},
		}
		cfTraj, _ := mpc.PredictScheduleTrajectory(cState.PosteriorModel.Clone(), sched, 240, 60.0, 0, 0, 0, 0, 0)
		if len(cfTraj) == 0 {
			t.Fatalf("empty cfTraj")
		}

		// Seed CGM readings ONLY at [15, 180, 210, 240] min (skipping the +60..+120m peak!),
		// with exact values from the clinical trajectory at those exact timestamps.
		sampleMins := []int{15, 180, 210, 240}
		for _, m := range sampleMins {
			val := interpolateTrajectoryAtMinute(cfTraj, float64(m))
			if err := LogBGReading(mealTime.Add(time.Duration(m)*time.Minute), val, "cgm", "Dexcom"); err != nil {
				t.Fatalf("post CGM @%dm: %v", m, err)
			}
		}
		if err := LogMealWithTime(mealTime, "Matched Timestamp Meal", 60.0, 0.0, 0.0, 0.0, 0.0, 0); err != nil {
			t.Fatalf("meal: %v", err)
		}
		if err := LogInsulinWithDuration(mealTime, clinicalU, "rapid", 0); err != nil {
			t.Fatalf("bolus: %v", err)
		}
		seedCounterfactualRec(t, mealTime, cState.EstMean, 60.0, 0.0, 0.0, clinicalU, 0, 0, "Matched Timestamp Meal")

		resp, err := ComputeCounterfactualScorecard(db, 14, now, time.UTC)
		if err != nil {
			t.Fatalf("ComputeCounterfactualScorecard: %v", err)
		}
		if resp.MealsEvaluated != 1 {
			t.Fatalf("meals_evaluated = %d, want 1", resp.MealsEvaluated)
		}
		row := resp.Meals[0]
		if row.ComparisonMethod != "cgm_matched" || row.SampleCount != 4 || row.ObsCount != 4 {
			t.Fatalf("method/sample/obs = (%q, %d, %d), want (cgm_matched, 4, 4)", row.ComparisonMethod, row.SampleCount, row.ObsCount)
		}
		if row.ActualPeakBG != row.ClinicalPeakBG || row.ActualMinBG != row.ClinicalMinBG || row.ActualTIRPct != row.ClinicalTIRPct {
			t.Errorf("expected matched-timestamp parity: actual=(%.1f, %.1f, %.1f) clinical=(%.1f, %.1f, %.1f)",
				row.ActualPeakBG, row.ActualMinBG, row.ActualTIRPct, row.ClinicalPeakBG, row.ClinicalMinBG, row.ClinicalTIRPct)
		}
		if row.PeakDeltaMgDl != 0 || row.TIRDeltaPct != 0 || row.Outcome != "tie" {
			t.Errorf("expected zero deltas and tie, got peakDelta=%.1f tirDelta=%.1f outcome=%q",
				row.PeakDeltaMgDl, row.TIRDeltaPct, row.Outcome)
		}
	})
}

func TestCounterfactualScorecard_FingerstickCorrectionAndFollowOnMealsIsolated(t *testing.T) {
	setupTestDB(t)
	seedChampionParamsForSyncTest(t)

	now := nowUTC().Truncate(time.Minute)
	seedCounterfactualClinicalBasics(t, now)

	// Scenario 1 (-48h): 69g Cheerios (7.6U imm + 1.8U @ 45m, 30m prebolus) followed by two 0g correction recs (+105m, +166m).
	cDec := now.Add(-48 * time.Hour)
	cMeal := cDec.Add(30 * time.Minute)
	for _, off := range []int{-90, -45, -5} {
		if err := LogBGReading(cDec.Add(time.Duration(off)*time.Minute), 165.0, "fingerstick", "manual"); err != nil {
			t.Fatalf("cheerios pre FS: %v", err)
		}
	}
	if err := LogMealWithTime(cMeal, "Cheerios", 69.0, 4.0, 8.0, 6.0, 5.0, 74); err != nil {
		t.Fatalf("cheerios meal: %v", err)
	}
	if err := LogInsulinWithDuration(cDec, 7.6, "rapid", 0); err != nil {
		t.Fatalf("cheerios imm bolus: %v", err)
	}
	if err := LogInsulinWithDuration(cDec.Add(45*time.Minute), 1.8, "rapid", 0); err != nil {
		t.Fatalf("cheerios delayed bolus: %v", err)
	}
	if _, err := db.Exec(`INSERT INTO recommendation_log
		(created_at, starting_bg, model_name, lstm_enabled, meal_carbs_g, meal_fat_g, meal_protein_g,
		 recommended_immediate, recommended_delayed, recommended_delay_min, recommended_prebolus_min, user_notes)
		VALUES (?, 165.0, 'Stubbington-Padova', 0, 69.0, 4.0, 8.0, 7.6, 1.8, 45, 30, 'Cheerios')`,
		cDec.UTC().Format("2006-01-02 15:04:05"),
	); err != nil {
		t.Fatalf("cheerios rec: %v", err)
	}
	// Two 0g correction recommendations and boluses inside Cheerios's 4h window.
	corr1 := cDec.Add(105 * time.Minute)
	seedCounterfactualRec(t, corr1, 210.0, 0.0, 0.0, 0.0, 5.7, 0.0, 0, "Correction 1")
	if err := LogInsulinWithDuration(corr1, 5.7, "rapid", 0); err != nil {
		t.Fatalf("corr1 bolus: %v", err)
	}
	corr2 := cDec.Add(166 * time.Minute)
	seedCounterfactualRec(t, corr2, 185.0, 0.0, 0.0, 0.0, 1.6, 0.0, 0, "Correction 2")
	if err := LogInsulinWithDuration(corr2, 1.6, "rapid", 0); err != nil {
		t.Fatalf("corr2 bolus: %v", err)
	}
	for _, off := range []int{60, 120, 180, 220} {
		if err := LogBGReading(cMeal.Add(time.Duration(off)*time.Minute), 155.0, "fingerstick", "manual"); err != nil {
			t.Fatalf("cheerios post FS: %v", err)
		}
	}

	// Scenario 2 (-24h): 0g coffee correction (0.9U at t-1m) right before 50g Crackers (5.2U upfront, 30m prebolus),
	// followed by a 39g Soup meal (4.7U upfront, 30m prebolus) at +193m.
	crDec := now.Add(-24 * time.Hour)
	crMeal := crDec.Add(30 * time.Minute)
	for _, off := range []int{-90, -45, -10} {
		if err := LogBGReading(crDec.Add(time.Duration(off)*time.Minute), 145.0, "fingerstick", "manual"); err != nil {
			t.Fatalf("crackers pre FS: %v", err)
		}
	}
	coffeeCorr := crDec.Add(-1 * time.Minute)
	seedCounterfactualRec(t, coffeeCorr, 145.0, 0.0, 0.0, 0.0, 0.9, 0.0, 0, "Coffee Correction")
	if err := LogInsulinWithDuration(coffeeCorr, 0.9, "rapid", 0); err != nil {
		t.Fatalf("coffee corr bolus: %v", err)
	}
	if err := LogMealWithTime(crMeal, "Crackers", 50.0, 14.0, 6.0, 3.0, 2.0, 65); err != nil {
		t.Fatalf("crackers meal: %v", err)
	}
	if err := LogInsulinWithDuration(crDec, 5.2, "rapid", 0); err != nil {
		t.Fatalf("crackers bolus: %v", err)
	}
	seedCounterfactualRec(t, crDec, 145.0, 50.0, 14.0, 6.0, 5.2, 0.0, 30, "Crackers")
	for _, off := range []int{60, 120, 180, 210} {
		if err := LogBGReading(crMeal.Add(time.Duration(off)*time.Minute), 148.0, "fingerstick", "manual"); err != nil {
			t.Fatalf("crackers post FS: %v", err)
		}
	}

	soupDec := crDec.Add(193 * time.Minute)
	soupMeal := soupDec.Add(30 * time.Minute)
	if err := LogMealWithTime(soupMeal, "Loaded Soup", 39.0, 15.0, 12.0, 2.0, 2.0, 55); err != nil {
		t.Fatalf("soup meal: %v", err)
	}
	if err := LogInsulinWithDuration(soupDec, 4.7, "rapid", 0); err != nil {
		t.Fatalf("soup bolus: %v", err)
	}
	seedCounterfactualRec(t, soupDec, 150.0, 39.0, 15.0, 12.0, 4.7, 0.0, 30, "Loaded Soup")
	for _, off := range []int{60, 120, 180} {
		if err := LogBGReading(soupMeal.Add(time.Duration(off)*time.Minute), 140.0, "fingerstick", "manual"); err != nil {
			t.Fatalf("soup post FS: %v", err)
		}
	}

	resp, err := ComputeCounterfactualScorecard(db, 14, now, time.UTC)
	if err != nil {
		t.Fatalf("ComputeCounterfactualScorecard: %v", err)
	}
	if resp.MealsEvaluated != 3 {
		t.Fatalf("meals_evaluated = %d, want 3 (skipped_overlapping=%d, skipped_deviated=%d, skipped_insuff=%d)",
			resp.MealsEvaluated, resp.SkippedOverlapping, resp.SkippedDeviated, resp.SkippedInsufficientBG)
	}
	if resp.SkippedOverlapping != 0 || resp.SkippedDeviated != 0 {
		t.Errorf("expected 0 overlapping/deviated skips, got overlapping=%d deviated=%d",
			resp.SkippedOverlapping, resp.SkippedDeviated)
	}

	byName := make(map[string]CounterfactualMealRow, len(resp.Meals))
	for _, row := range resp.Meals {
		if row.ComparisonMethod != "in_silico_ode" || row.AdherenceStatus != "followed" || row.SampleCount != 49 {
			t.Errorf("meal %q unexpected mode/adherence/samples = (%q, %q, %d)",
				row.MealName, row.ComparisonMethod, row.AdherenceStatus, row.SampleCount)
		}
		byName[row.MealName] = row
	}

	if got := byName["Cheerios"].ActualBolusU; got != 9.4 {
		t.Errorf("Cheerios actual_bolus_u = %.1f, want 9.4", got)
	}
	if got := byName["Crackers"].ActualBolusU; got != 5.2 {
		t.Errorf("Crackers actual_bolus_u = %.1f, want 5.2", got)
	}
	if got := byName["Loaded Soup"].ActualBolusU; got != 4.7 {
		t.Errorf("Loaded Soup actual_bolus_u = %.1f, want 4.7", got)
	}
}
