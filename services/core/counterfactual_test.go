package main

import (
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

	// Meal 4: 12 hours ago — no post-meal BG readings -> skipped_insufficient_bg.
	m4Decision := now.Add(-12 * time.Hour)
	if err := LogBGReading(m4Decision.Add(-5*time.Minute), 120.0, "cgm", "Dexcom"); err != nil {
		t.Fatalf("m4 pre BG: %v", err)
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
