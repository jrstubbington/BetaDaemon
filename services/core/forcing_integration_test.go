package main

import (
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"testing"
	"time"

	"betadaemon/core/filter"
	"betadaemon/core/mpc"
	"betadaemon/core/optimizer"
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

func TestZeroCarbAlcoholDrinkCRUDAndTelemetry(t *testing.T) {
	setupTestDB(t)
	invalidateOptCache()
	t.Cleanup(invalidateOptCache)
	seedChampionParamsForSyncTest(t)

	handler := enableCORS(buildAPIMux())

	fixedNow := time.Date(2026, 12, 10, 23, 0, 0, 0, time.UTC)
	origNowUTC := nowUTC
	nowUTC = func() time.Time { return fixedNow }
	t.Cleanup(func() { nowUTC = origNowUTC })

	seedCounterfactualClinicalBasics(t, fixedNow)
	for i := 12; i >= 0; i-- {
		if err := LogBGReading(fixedNow.Add(-time.Duration(i*5)*time.Minute), 105.0, "cgm", "Dexcom"); err != nil {
			t.Fatalf("LogBGReading: %v", err)
		}
	}

	// Log a 0g-carb neat spirit 30 min ago directly, and another via POST /api/log/meal at fixedNow.
	if _, err := LogMealWithFoodsAndForcing(fixedNow.Add(-30*time.Minute), "Neat Spirit / Diet Mixer", 0, 0, 0, 0, 0, 0, 0, 14.0, nil); err != nil {
		t.Fatalf("LogMealWithFoodsAndForcing: %v", err)
	}
	recLog := doJSONRequest(t, handler, http.MethodPost, "/api/log/meal", map[string]interface{}{
		"name":          "Tequila Soda",
		"carbs_g":       0,
		"fat_g":         0,
		"protein_g":     0,
		"sugar_g":       0,
		"fiber_g":       0,
		"alcohol_grams": 14.0,
	})
	if recLog.Code != http.StatusOK {
		t.Fatalf("POST /api/log/meal status=%d body=%s", recLog.Code, recLog.Body.String())
	}

	var id int
	var alc float64
	if err := db.QueryRow(`SELECT id, alcohol_grams FROM meals WHERE name = 'Tequila Soda'`).Scan(&id, &alc); err != nil {
		t.Fatalf("query Tequila Soda: %v", err)
	}
	if alc != 14.0 {
		t.Fatalf("persisted alcohol_grams = %.1f, want 14.0", alc)
	}

	// Edit alcohol_grams via PUT /api/meals/{id}.
	recPut := doJSONRequest(t, handler, http.MethodPut, fmt.Sprintf("/api/meals/%d", id), map[string]interface{}{
		"alcohol_grams": 21.0,
	})
	if recPut.Code != http.StatusOK {
		t.Fatalf("PUT /api/meals/%d status=%d body=%s", id, recPut.Code, recPut.Body.String())
	}
	if err := db.QueryRow(`SELECT alcohol_grams FROM meals WHERE id = ?`, id).Scan(&alc); err != nil {
		t.Fatalf("query updated alcohol_grams: %v", err)
	}
	if alc != 21.0 {
		t.Fatalf("updated alcohol_grams = %.1f, want 21.0", alc)
	}

	// /api/state/current exposes MorningForcing with ActiveAlcoholGrams > 1.0 and AlcoholEGPFactor < 1.0.
	recState := doJSONRequest(t, handler, http.MethodGet, "/api/state/current", nil)
	if recState.Code != http.StatusOK {
		t.Fatalf("GET /api/state/current status=%d body=%s", recState.Code, recState.Body.String())
	}
	var stateResp CurrentStateResponse
	if err := json.Unmarshal(recState.Body.Bytes(), &stateResp); err != nil {
		t.Fatalf("decode /api/state/current: %v", err)
	}
	if stateResp.MorningForcing == nil {
		t.Fatalf("expected MorningForcing telemetry")
	}
	if stateResp.MorningForcing.ActiveAlcoholGrams <= 1.0 || stateResp.MorningForcing.AlcoholEGPFactor >= 1.0 || stateResp.MorningForcing.AlcoholEGPFactor < 0.50 {
		t.Fatalf("unexpected alcohol telemetry: %+v", stateResp.MorningForcing)
	}
}

func TestResolveDailyWakeTimeFromSessions_ProdShapesAndUTCContainer(t *testing.T) {
	// Simulate an Alpine container whose process timezone is UTC while user sleeps
	// and wakes in America/Chicago (CST, UTC-6).
	origLocal := time.Local
	time.Local = time.UTC
	t.Cleanup(func() { time.Local = origLocal })
	t.Setenv("TZ", "")
	t.Setenv("BETADAEMON_TIMEZONE", "America/Chicago")

	tr := true
	sessions := []SleepSession{
		// Dec 5: fragmented overnight sleep marked is_nap=1 by Fitbit/Google Health (<3h chunks)
		{Source: "google_health", StartUTC: "2026-12-05T05:48:00.000000000Z", EndUTC: "2026-12-05T08:39:00.000000000Z", DurationMin: 171, IsNap: &tr},
		{Source: "google_health", StartUTC: "2026-12-05T09:42:00.000000000Z", EndUTC: "2026-12-05T12:14:00.000000000Z", DurationMin: 152, IsNap: &tr},
		// Dec 7: overnight NULL + morning continuation is_nap=1 ending 09:01 CST (15:01Z)
		{Source: "google_health", StartUTC: "2026-12-07T05:34:00.000000000Z", EndUTC: "2026-12-07T13:23:00.000000000Z", DurationMin: 469, IsNap: nil},
		{Source: "google_health", StartUTC: "2026-12-07T13:48:00.000000000Z", EndUTC: "2026-12-07T15:01:00.000000000Z", DurationMin: 73, IsNap: &tr},
		// Dec 9 (today): single 10h 43m session ending 09:32 CST (15:32Z > 14:00Z)
		{Source: "google_health", StartUTC: "2026-12-09T04:49:00.000000000Z", EndUTC: "2026-12-09T15:32:00.000000000Z", DurationMin: 643, IsNap: nil},
		// Daytime afternoon nap (13:00..13:45 CST on Dec 9) must be ignored
		{Source: "google_health", StartUTC: "2026-12-09T19:00:00.000000000Z", EndUTC: "2026-12-09T19:45:00.000000000Z", DurationMin: 45, IsNap: &tr},
	}

	// Passing loc=nil on a UTC container must resolve America/Chicago wake times accurately.
	atTodayMorning := time.Date(2026, 12, 9, 16, 15, 0, 0, time.UTC) // 10:15 CST
	gotToday := ResolveDailyWakeTimeFromSessions(sessions, atTodayMorning, nil)
	wantToday := time.Date(2026, 12, 9, 15, 32, 0, 0, time.UTC)
	if gotToday == nil || !gotToday.Equal(wantToday) {
		t.Fatalf("today wake on UTC host (loc=nil) = %v, want %v", gotToday, wantToday)
	}

	// Still asleep at 08:30 CST (14:30Z) -> must return nil.
	atStillAsleep := time.Date(2026, 12, 9, 14, 30, 0, 0, time.UTC)
	if got := ResolveDailyWakeTimeFromSessions(sessions, atStillAsleep, nil); got != nil {
		t.Fatalf("expected nil while asleep at 14:30Z, got %v", *got)
	}

	// Daytime afternoon nap must not alter Dec 9 wake at 14:30 CST (20:30Z).
	gotAfternoon := ResolveDailyWakeTimeFromSessions(sessions, time.Date(2026, 12, 9, 20, 30, 0, 0, time.UTC), nil)
	if gotAfternoon == nil || !gotAfternoon.Equal(wantToday) {
		t.Fatalf("afternoon wake with nap present = %v, want %v", gotAfternoon, wantToday)
	}

	// Dec 7 fragmented overnight + morning continuation (is_nap=1) merges to 15:01Z (09:01 CST).
	atDec7 := time.Date(2026, 12, 7, 16, 0, 0, 0, time.UTC)
	gotDec7 := ResolveDailyWakeTimeFromSessions(sessions, atDec7, nil)
	wantDec7 := time.Date(2026, 12, 7, 15, 1, 0, 0, time.UTC)
	if gotDec7 == nil || !gotDec7.Equal(wantDec7) {
		t.Fatalf("Dec 7 merged wake = %v, want %v", gotDec7, wantDec7)
	}

	// Dec 5 overnight segments marked is_nap=1 merge to 12:14Z (06:14 CST).
	atDec5 := time.Date(2026, 12, 5, 15, 0, 0, 0, time.UTC)
	gotDec5 := ResolveDailyWakeTimeFromSessions(sessions, atDec5, nil)
	wantDec5 := time.Date(2026, 12, 5, 12, 14, 0, 0, time.UTC)
	if gotDec5 == nil || !gotDec5.Equal(wantDec5) {
		t.Fatalf("Dec 5 overnight wake = %v, want %v", gotDec5, wantDec5)
	}

	// Verify EnKF.PredictStep honors explicit non-UTC location on stepTime even when time.Local == UTC.
	chicagoLoc, err := time.LoadLocation("America/Chicago")
	if err != nil {
		t.Fatalf("LoadLocation: %v", err)
	}
	enkf := filter.NewEnKF(81.87, 1.0, 600, 100, optimizer.DefaultStubbingtonParams(), true)
	stepTS := time.Date(2026, 12, 9, 15, 30, 0, 0, time.UTC).In(chicagoLoc) // 09:30 CST
	enkf.PredictStep(mpc.TimeStep{BasalRateUHr: 1.0, TimeSinceMeal: 600}, stepTS, 0)
	// PredictStep sets WallClockHour to the step timestamp's local hour (09:30 CST = 9.500),
	// rather than UTC (15:30).
	gotHour := enkf.Models[0].WallClockHour
	if math.Abs(gotHour-9.5) > 0.05 {
		t.Fatalf("EnKF WallClockHour on UTC host with Chicago stepTime = %.3f, want 9.500", gotHour)
	}
}

func TestMorningForcingDefaultsMigrationIdempotent(t *testing.T) {
	setupTestDB(t)

	// Simulate a pre-migration legacy champion on prod (p_is=1.0881, p_ger=1.0125,
	// p_egp=1.0308, p_ktr_mult=1.0, p_symp_gain=0.1524, p_a_dawn=0.20, p_a_fotf=0.20).
	if _, err := db.Exec(`DELETE FROM core_migrations WHERE name = ?`, morningForcingDefaultsMigrationID); err != nil {
		t.Fatalf("clear migration row: %v", err)
	}
	if _, err := db.Exec(`
		INSERT INTO patient_parameters (
			created_at, is_champion, p_is, p_ger, p_egp, p_ia, p_ktr_mult,
			p_symp_gain, p_symp_withdraw, p_a_dawn, p_a_fotf, p_a_fotf_ir, model_version, eval_rmse
		) VALUES ('2026-12-08 19:19:17', 1, 1.0881, 1.0125, 1.0308, 1.0, 1.0, 0.152371, 0.199715, 0.20, 0.20, 0.0, 'stubbington_map_v4', 51.43)
	`); err != nil {
		t.Fatalf("seed legacy champion: %v", err)
	}

	// First migration pass updates champion to 0.20 / 0.40 / 0.00 / 0.30 while keeping locked 4D MAP params.
	applyMorningForcingDefaultsMigration(db)
	params := FetchChampionParameters()
	if math.Abs(params[0]-1.0881) > 1e-4 || math.Abs(params[1]-1.0125) > 1e-4 ||
		math.Abs(params[2]-1.0308) > 1e-4 || math.Abs(params[16]-1.0) > 1e-4 {
		t.Fatalf("locked 4D MAP parameters altered: ISM=%.4f GER=%.4f EGP=%.4f Ktr=%.4f", params[0], params[1], params[2], params[16])
	}
	if math.Abs(params[14]-0.30) > 1e-6 || math.Abs(params[18]-0.199715) > 1e-6 ||
		math.Abs(params[20]-0.20) > 1e-6 || math.Abs(params[21]-0.40) > 1e-6 || math.Abs(params[22]-0.0) > 1e-6 {
		t.Fatalf("expected validated defaults (GSymp=0.30, Withdraw=0.199715, ADawn=0.20, AFotf=0.40, AFotfIR=0.00), got %.4f / %.6f / %.2f / %.2f / %.2f",
			params[14], params[18], params[20], params[21], params[22])
	}

	// Simulate a later manual/calibrated adjustment; re-running migration must remain idempotent.
	if _, err := db.Exec(`UPDATE patient_parameters SET p_a_fotf = 0.25 WHERE is_champion = 1`); err != nil {
		t.Fatalf("update test champion: %v", err)
	}
	applyMorningForcingDefaultsMigration(db)
	after := FetchChampionParameters()
	if math.Abs(after[21]-0.25) > 1e-6 {
		t.Fatalf("expected idempotent migration not to overwrite subsequent p_a_fotf=0.25, got %.2f", after[21])
	}
}
