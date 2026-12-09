package main

import (
	"encoding/json"
	"math"
	"net/http"
	"testing"
	"time"

	"betadaemon/core/mpc"
)

func TestResolveDailyWakeTimeFromSessions(t *testing.T) {
	loc := time.FixedZone("CST", -6*3600)
	day := func(h, m int) time.Time {
		return time.Date(2026, 12, 8, h, m, 0, 0, loc)
	}
	sess := func(start, end time.Time, isNap *bool) SleepSession {
		return SleepSession{
			Source:      "google_health",
			StartUTC:    start.UTC().Format(sleepContextCanonicalLayout),
			EndUTC:      end.UTC().Format(sleepContextCanonicalLayout),
			DurationMin: end.Sub(start).Minutes(),
			IsNap:       isNap,
		}
	}
	f := false
	tr := true

	// Missing sleep returns nil (graceful FOTF fallback).
	if got := ResolveDailyWakeTimeFromSessions(nil, day(9, 0), loc); got != nil {
		t.Fatalf("expected nil wake time when sleep missing, got %v", *got)
	}

	// Overnight fragmented sleep (23:00..03:30 + 30m awake + 04:00..07:05) + afternoon nap.
	sessions := []SleepSession{
		sess(day(0, 0).Add(-1*time.Hour), day(3, 30), &f),
		sess(day(4, 0), day(7, 5), &f),
		sess(day(13, 0), day(13, 45), &tr),
	}

	// Strictly causal before 07:05 -> merged episode end 07:05 > 06:45, so not yet concluded.
	gotEarly := ResolveDailyWakeTimeFromSessions(sessions, day(6, 45), loc)
	if gotEarly != nil {
		t.Fatalf("expected nil wake time at 06:45, got %v", *gotEarly)
	}

	// At 08:30 local -> merged episode ends at 07:05 local.
	gotMorning := ResolveDailyWakeTimeFromSessions(sessions, day(8, 30), loc)
	if gotMorning == nil || !gotMorning.Equal(day(7, 5).UTC()) {
		t.Fatalf("got wake=%v, want %v", gotMorning, day(7, 5).UTC())
	}

	// At 15:00 local -> nap must be ignored, still resolves to 07:05 local.
	gotAfternoon := ResolveDailyWakeTimeFromSessions(sessions, day(15, 0), loc)
	if gotAfternoon == nil || !gotAfternoon.Equal(day(7, 5).UTC()) {
		t.Fatalf("got afternoon wake=%v (nap leaked?), want %v", gotAfternoon, day(7, 5).UTC())
	}
}

func TestZeroCarbCaffeineDrinkPreservesFastingAndCounterfactuals(t *testing.T) {
	setupTestDB(t)
	invalidateOptCache()
	t.Cleanup(invalidateOptCache)
	seedChampionParamsForSyncTest(t)

	handler := enableCORS(buildAPIMux())

	fixedNow := time.Date(2026, 12, 5, 16, 0, 0, 0, time.UTC) // 10:00 CST (post-dawn, mid-morning)
	origNowUTC := nowUTC
	nowUTC = func() time.Time { return fixedNow }
	t.Cleanup(func() { nowUTC = origNowUTC })

	seedCounterfactualClinicalBasics(t, fixedNow)

	// Log an old dinner (-16h) so TimeSinceMeal should stay ~16h (>900m),
	// plus steady CGM readings ending at 96 mg/dL.
	if err := LogMealWithTime(fixedNow.Add(-16*time.Hour), "Last Night Dinner", 50.0, 15.0, 30.0, 5.0, 4.0, 55); err != nil {
		t.Fatalf("LogMealWithTime dinner: %v", err)
	}
	for i := 12; i >= 0; i-- {
		if err := LogBGReading(fixedNow.Add(-time.Duration(i*5)*time.Minute), 96.0, "cgm", "Dexcom"); err != nil {
			t.Fatalf("LogBGReading: %v", err)
		}
	}

	// 1. Log a 0g-carb, 46 mg caffeine Diet Coke via /api/log/meal at fixedNow-45m (so active caffeine is near peak at fixedNow).
	if _, err := LogMealWithFoodsAndCaffeine(fixedNow.Add(-45*time.Minute), "Diet Coke", 0, 0, 0, 0, 0, 0, 46.0, nil); err != nil {
		t.Fatalf("LogMealWithFoodsAndCaffeine Diet Coke: %v", err)
	}
	// Also test /api/log/meal HTTP endpoint for another 0g-carb drink at fixedNow with explicit caffeine_mg.
	recLog := doJSONRequest(t, handler, http.MethodPost, "/api/log/meal", map[string]interface{}{
		"name":        "Diet Coke Can",
		"carbs_g":     0,
		"fat_g":       0,
		"protein_g":   0,
		"sugar_g":     0,
		"fiber_g":     0,
		"caffeine_mg": 46,
	})
	if recLog.Code != http.StatusOK {
		t.Fatalf("POST /api/log/meal status=%d body=%s", recLog.Code, recLog.Body.String())
	}
	var loggedCaff float64
	if err := db.QueryRow(`SELECT caffeine_mg FROM meals WHERE name = 'Diet Coke Can'`).Scan(&loggedCaff); err != nil {
		t.Fatalf("query persisted caffeine_mg: %v", err)
	}
	if loggedCaff != 46 {
		t.Fatalf("persisted Diet Coke Can caffeine_mg = %.1f, want 46", loggedCaff)
	}

	// Verify 0g-carb drink did NOT reset TimeSinceMeal (getLastMealTimeBefore only tracks carbs_g > 0).
	lastCarbMeal := getLastMealTimeBefore(fixedNow)
	if lastCarbMeal.IsZero() || fixedNow.Sub(lastCarbMeal) < 15*time.Hour {
		t.Fatalf("0g-carb Diet Coke reset lastCarbMeal to %v (expected >=15h ago)", lastCarbMeal)
	}

	// Verify /api/state/current exposes MorningForcing with ActiveCaffeineMg > 0 and no fabricated wake time.
	recState := doJSONRequest(t, handler, http.MethodGet, "/api/state/current", nil)
	if recState.Code != http.StatusOK {
		t.Fatalf("GET /api/state/current status=%d body=%s", recState.Code, recState.Body.String())
	}
	var stateResp CurrentStateResponse
	if err := json.Unmarshal(recState.Body.Bytes(), &stateResp); err != nil {
		t.Fatalf("decode /api/state/current: %v", err)
	}
	if stateResp.MorningForcing == nil {
		t.Fatalf("expected MorningForcing telemetry on CurrentStateResponse")
	}
	if stateResp.MorningForcing.ActiveCaffeineMg <= 0 {
		t.Fatalf("expected ActiveCaffeineMg > 0 after Diet Coke, got %.2f", stateResp.MorningForcing.ActiveCaffeineMg)
	}
	if stateResp.MorningForcing.WakeTimeUTC != nil {
		t.Fatalf("expected nil WakeTimeUTC when no sleep_sessions exist, got %v", *stateResp.MorningForcing.WakeTimeUTC)
	}
	if stateResp.MorningForcing.FOTFMult != 1.0 {
		t.Fatalf("expected FOTFMult == 1.0 without sleep data, got %.4f", stateResp.MorningForcing.FOTFMult)
	}
	if stateResp.MorningForcing.CaffeineISFactor >= 1.0 || stateResp.MorningForcing.CaffeineEGPMult <= 1.0 {
		t.Fatalf("expected caffeine modulation in telemetry, got %+v", stateResp.MorningForcing)
	}

	// Verify /api/optimize for fasting (carbs=0, caffeine=46) keeps 0.0U no-action when BG=96.
	optResp := runOptimizeHTTP(t, handler, OptimizeRequest{
		Weight:       81.87,
		CarbsG:       0,
		CaffeineMg:   46,
		InfusionSite: "Abdomen",
		ModelType:    "stubbington",
		DeliveryMode: "split_bolus",
	})
	if !optResp.IsCoherent {
		t.Fatalf("expected coherent optimize response, got reason=%q", optResp.CoherenceReason)
	}
	if optResp.StartingState.COB > mpc.FastingCOBThresholdG {
		t.Fatalf("expected fasting COB <= %.1fg, got %.2fg", mpc.FastingCOBThresholdG, optResp.StartingState.COB)
	}
	if optResp.DoseSchedule.TotalUnits() != 0 {
		t.Fatalf("expected 0.0U fasting no-action with Diet Coke at BG=96, got %.2fU (%s)",
			optResp.DoseSchedule.TotalUnits(), optResp.ScheduleBreakdown)
	}

	// Verify Counterfactual overlap exclusion does NOT trigger on a 0g-carb Diet Coke or 5g-carb 130mg Espresso.
	// Place Balanced Bowl at -8h (well clear of Last Night Dinner at -16h and live CGM at -1h).
	mealTime := fixedNow.Add(-8 * time.Hour)
	for k := 12; k >= 0; k-- {
		_ = LogBGReading(mealTime.Add(-time.Duration(k*5)*time.Minute), 125.0, "cgm", "Dexcom")
	}
	for idx, val := range []float64{132, 138, 144, 140, 134, 128, 124, 120, 118, 116} {
		_ = LogBGReading(mealTime.Add(time.Duration((idx+1)*15)*time.Minute), val, "cgm", "Dexcom")
	}
	if err := LogMealWithTime(mealTime, "Balanced Bowl", 50.0, 12.0, 28.0, 4.0, 5.0, 50); err != nil {
		t.Fatalf("LogMealWithTime Balanced Bowl: %v", err)
	}
	if err := LogInsulinWithDuration(mealTime, 5.0, "rapid", 0); err != nil {
		t.Fatalf("LogInsulinWithDuration: %v", err)
	}
	seedCounterfactualRec(t, mealTime, 125.0, 50.0, 12.0, 28.0, 5.0, 0, 0, "Balanced Bowl")

	// Follow with Diet Coke (0g C, 46mg Caff) 30m later and Espresso (5g C, 130mg Caff) 60m later.
	if _, err := LogMealWithFoodsAndCaffeine(mealTime.Add(30*time.Minute), "Diet Coke", 0, 0, 0, 0, 0, 0, 46.0, nil); err != nil {
		t.Fatalf("Log Diet Coke post-meal: %v", err)
	}
	if _, err := LogMealWithFoodsAndCaffeine(mealTime.Add(60*time.Minute), "Espresso", 5.0, 0, 0, 0, 0, 0, 130.0, nil); err != nil {
		t.Fatalf("Log Espresso post-meal: %v", err)
	}

	cfResp, err := ComputeCounterfactualScorecardWithOptions(db, 14, false, fixedNow, time.Local)
	if err != nil {
		t.Fatalf("ComputeCounterfactualScorecardWithOptions: %v", err)
	}
	if cfResp.SkippedOverlapping != 0 {
		t.Fatalf("expected 0 overlapping-meal exclusions for 0g Diet Coke + 5g Espresso, got %d", cfResp.SkippedOverlapping)
	}
	if cfResp.MealsEvaluated != 1 {
		t.Fatalf("expected MealsEvaluated=1, got %d (math check: skipped_small=%d)", cfResp.MealsEvaluated, cfResp.SkippedSmallSnack)
	}
	if math.IsNaN(stateResp.MorningForcing.ADawn) || math.IsNaN(stateResp.MorningForcing.AFotf) {
		t.Fatalf("unexpected NaN forcing amplitudes: %+v", stateResp.MorningForcing)
	}
}
