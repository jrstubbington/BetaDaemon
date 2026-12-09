package main

import (
	"encoding/json"
	"math"
	"net/http"
	"net/url"
	"testing"
	"time"
)

func TestLogbookStructuredExecuteLinksDosesAndAutoStatuses(t *testing.T) {
	setupTestDB(t)
	invalidateOptCache()
	t.Cleanup(invalidateOptCache)
	seedChampionParamsForSyncTest(t)

	handler := enableCORS(buildAPIMux())
	decisionTime := time.Date(2026, 12, 8, 18, 36, 0, 0, time.UTC)
	simNow := decisionTime

	origNowUTC := nowUTC
	nowUTC = func() time.Time { return simNow }
	t.Cleanup(func() { nowUTC = origNowUTC })

	// Execute a structured extended-wave + follow-up plan:
	// 0U immediate, 15.9U ext / 105m @ +20m, 5.0U follow-up @ +225m.
	execRec := doJSONRequest(t, handler, http.MethodPost, "/api/log/execute", ExecutePlanRequest{
		Name:                "Taco Bell Feast",
		CarbsG:              161,
		FatG:                71,
		ProteinG:            45,
		FiberG:              16,
		GlycemicIndex:       55,
		DeliveryMode:        "extended_wave",
		ImmediateUnits:      0,
		ExtendedUnits:       15.9,
		ExtendedDurationMin: 105,
		ExtendedStartMin:    20,
		FollowUpUnits:       5.0,
		FollowUpMin:         225,
		PreBolusMin:         0,
		LogbookEntry: RecommendationLogEntry{
			StartingBG:                     78.32038,
			ModelName:                      "Stubbington-Padova",
			MealCarbsG:                     161,
			MealFatG:                       71,
			MealProteinG:                   45,
			DeliveryMode:                   "extended_wave",
			RecommendedImmediate:           0,
			RecommendedDelayed:             20.9,
			RecommendedDelayMin:            20,
			RecommendedExtended:            15.9,
			RecommendedExtendedDurationMin: 105,
			RecommendedExtendedStartMin:    20,
			RecommendedFollowUp:            5.0,
			RecommendedFollowUpMin:         225,
			PredictedTrajectory:            []float64{78, 95, 130, 165, 185, 170, 145},
		},
	})
	if execRec.Code != http.StatusOK {
		t.Fatalf("POST /api/log/execute = %d: %s", execRec.Code, execRec.Body.String())
	}

	// 1. At execution time (simNow = decisionTime), boluses are in the future -> PENDING.
	entries := FetchRecommendationLog(10)
	if len(entries) != 1 {
		t.Fatalf("expected 1 logbook entry, got %d", len(entries))
	}
	got := entries[0]
	if got.RecommendedExtended != 15.9 || got.RecommendedExtendedDurationMin != 105 || got.RecommendedExtendedStartMin != 20 {
		t.Errorf("extended fields mismatch: %+v", got)
	}
	if got.RecommendedFollowUp != 5.0 || got.RecommendedFollowUpMin != 225 {
		t.Errorf("followup fields mismatch: %+v", got)
	}
	if got.DeliveryMode != "extended_wave" {
		t.Errorf("delivery_mode = %q, want extended_wave", got.DeliveryMode)
	}
	if len(got.MatchedBoluses) != 2 {
		t.Fatalf("expected 2 linked boluses, got %d", len(got.MatchedBoluses))
	}
	if got.MatchedBoluses[0].DecisionID == nil || int(*got.MatchedBoluses[0].DecisionID) != got.ID {
		t.Errorf("expected first bolus decision_id = %d, got %v", got.ID, got.MatchedBoluses[0].DecisionID)
	}
	if !got.MatchedBoluses[0].IsFuture || !got.MatchedBoluses[1].IsFuture {
		t.Errorf("expected both boluses marked IsFuture at execution time: %+v", got.MatchedBoluses)
	}
	if got.AutoActualDose == nil || math.Abs(*got.AutoActualDose-20.9) > 0.01 {
		t.Errorf("AutoActualDose = %v, want 20.9", got.AutoActualDose)
	}
	if got.AutoUserAction != "pending" {
		t.Errorf("AutoUserAction = %q, want pending while future boluses are scheduled", got.AutoUserAction)
	}

	// 2. Advance clock past both scheduled boluses (+240m) -> auto-tagged FOLLOWED.
	simNow = decisionTime.Add(240 * time.Minute)
	entriesAfter := FetchRecommendationLog(10)
	if entriesAfter[0].AutoUserAction != "followed" {
		t.Errorf("after delivery, AutoUserAction = %q, want followed", entriesAfter[0].AutoUserAction)
	}

	// 3. Test DEVIATED when delivered dose differs >10% (e.g., saved 10U recommended, delivered 4U rapid).
	simNow = decisionTime.Add(260 * time.Minute)
	_, err := SaveRecommendationLog(RecommendationLogEntry{
		StartingBG:                     140,
		ModelName:                      "Stubbington-Padova",
		MealCarbsG:                     60,
		DeliveryMode:                   "extended_wave",
		RecommendedImmediate:           4.0,
		RecommendedExtended:            6.0,
		RecommendedExtendedDurationMin: 90,
		RecommendedExtendedStartMin:    15,
	})
	if err != nil {
		t.Fatalf("SaveRecommendationLog(2): %v", err)
	}
	if err := LogInsulinWithDuration(simNow.Add(2*time.Minute), 4.0, "rapid", 0); err != nil {
		t.Fatalf("LogInsulinWithDuration(2): %v", err)
	}
	simNow = simNow.Add(40 * time.Minute)
	entriesDev := FetchRecommendationLog(10)
	if len(entriesDev) != 2 {
		t.Fatalf("expected 2 entries, got %d", len(entriesDev))
	}
	// Newest entry is index 0; unlinked 4U rapid belongs to it and differs from 10U extended -> deviated.
	if entriesDev[0].AutoUserAction != "deviated" {
		t.Errorf("deviated entry AutoUserAction = %q, want deviated", entriesDev[0].AutoUserAction)
	}
	// Older entry (index 1) must keep its 2 linked boluses untouched (no stealing).
	if len(entriesDev[1].MatchedBoluses) != 2 {
		t.Errorf("older entry matched boluses = %d, want 2", len(entriesDev[1].MatchedBoluses))
	}

	// 4. Manual override in UpdateRecommendationLog must still persist independently.
	manualDose := 9.5
	manualAct := "ignored"
	if err := UpdateRecommendationLog(entriesDev[0].ID, &manualDose, nil, nil, nil, &manualAct); err != nil {
		t.Fatalf("UpdateRecommendationLog: %v", err)
	}
	entriesManual := FetchRecommendationLog(10)
	if entriesManual[0].ActualDose == nil || math.Abs(*entriesManual[0].ActualDose-9.5) > 0.01 {
		t.Errorf("manual actual_dose = %v, want 9.5", entriesManual[0].ActualDose)
	}
	if entriesManual[0].UserAction == nil || *entriesManual[0].UserAction != "ignored" {
		t.Errorf("manual user_action = %v, want ignored", entriesManual[0].UserAction)
	}
}

func TestLogbookUnlinkedBolusesAssignToLatestWindowAndDedupGlooko(t *testing.T) {
	setupTestDB(t)
	invalidateOptCache()
	t.Cleanup(invalidateOptCache)
	seedChampionParamsForSyncTest(t)

	t1 := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	simNow := t1
	origNowUTC := nowUTC
	nowUTC = func() time.Time { return simNow }
	t.Cleanup(func() { nowUTC = origNowUTC })

	if _, err := SaveRecommendationLog(RecommendationLogEntry{
		StartingBG:           110,
		ModelName:            "Stubbington-Padova",
		RecommendedImmediate: 4.0,
	}); err != nil {
		t.Fatalf("SaveRecommendationLog(t1): %v", err)
	}

	// Second decision 35m later, followed by an unlinked rapid bolus + Glooko deliveredBolus duplicate.
	t2 := t1.Add(35 * time.Minute)
	simNow = t2
	if _, err := SaveRecommendationLog(RecommendationLogEntry{
		StartingBG:           125,
		ModelName:            "Stubbington-Padova",
		RecommendedImmediate: 6.0,
	}); err != nil {
		t.Fatalf("SaveRecommendationLog(t2): %v", err)
	}

	bolusTS := t2.Add(5 * time.Minute)
	if err := LogInsulinWithDuration(bolusTS, 6.0, "rapid", 0); err != nil {
		t.Fatalf("LogInsulinWithDuration(rapid): %v", err)
	}
	if err := LogInsulinWithDuration(bolusTS.Add(45*time.Second), 6.0, "deliveredBolus", 0); err != nil {
		t.Fatalf("LogInsulinWithDuration(deliveredBolus): %v", err)
	}

	simNow = t2.Add(60 * time.Minute)
	entries := FetchRecommendationLog(10)
	if len(entries) != 2 {
		t.Fatalf("expected 2 entries, got %d", len(entries))
	}
	// Newest entry (t2) owns the 6U rapid bolus and deduplicates deliveredBolus.
	if len(entries[0].MatchedBoluses) != 1 || math.Abs(entries[0].MatchedBoluses[0].Units-6.0) > 0.01 {
		t.Errorf("t2 matched_boluses = %+v, want 1 bolus of 6.0U", entries[0].MatchedBoluses)
	}
	if entries[0].AutoUserAction != "followed" {
		t.Errorf("t2 AutoUserAction = %q, want followed", entries[0].AutoUserAction)
	}
	// Earlier entry (t1) must not double-count t2's bolus.
	if len(entries[1].MatchedBoluses) != 0 {
		t.Errorf("t1 matched_boluses = %+v, want 0", entries[1].MatchedBoluses)
	}
}

func TestLogbookAccuracyAndCGMOverlayEndpoint(t *testing.T) {
	setupTestDB(t)
	invalidateOptCache()
	t.Cleanup(invalidateOptCache)
	seedChampionParamsForSyncTest(t)

	handler := enableCORS(buildAPIMux())
	t0 := time.Date(2026, 12, 8, 16, 0, 0, 0, time.UTC)
	simNow := t0
	origNowUTC := nowUTC
	nowUTC = func() time.Time { return simNow }
	t.Cleanup(func() { nowUTC = origNowUTC })

	// 7-point trajectory spanning 0..30m: [100, 110, 120, 130, 140, 150, 160].
	if _, err := SaveRecommendationLog(RecommendationLogEntry{
		StartingBG:          100,
		ModelName:           "Stubbington-Padova",
		PredictedTrajectory: []float64{100, 110, 120, 130, 140, 150, 160},
	}); err != nil {
		t.Fatalf("SaveRecommendationLog: %v", err)
	}

	// Pre-decision reading (-5m) must be excluded.
	_ = LogBGReading(t0.Add(-5*time.Minute), 80.0, "fingerstick", "Manual")
	// +10m predicted=120, actual=130 -> residual +10
	_ = LogBGReading(t0.Add(10*time.Minute), 130.0, "cgm", "Flat")
	// +12.5m (interpolated halfway between 120 and 130 -> pred=125), actual=115 -> residual -10
	_ = LogBGReading(t0.Add(12*time.Minute+30*time.Second), 115.0, "fingerstick", "Manual")
	// +25m predicted=150, actual=132 -> residual -18
	_ = LogBGReading(t0.Add(25*time.Minute), 132.0, "fingerstick", "Manual")

	entries := FetchRecommendationLog(10)
	if len(entries) != 1 || entries[0].Accuracy == nil {
		t.Fatalf("expected 1 entry with Accuracy, got %+v", entries)
	}
	acc := entries[0].Accuracy
	// Residuals: +10, -10, -18 => n=3, MAE=(10+10+18)/3=12.7, Bias=(10-10-18)/3=-6.0
	if acc.Count != 3 || acc.CGMCount != 1 || acc.FingerstickCount != 2 {
		t.Errorf("counts mismatch: %+v", acc)
	}
	if math.Abs(acc.MAE-12.7) > 0.1 || math.Abs(acc.Bias-(-6.0)) > 0.1 {
		t.Errorf("accuracy MAE/Bias = %.1f / %.1f, want 12.7 / -6.0", acc.MAE, acc.Bias)
	}

	// Verify /api/cgm returns both CGM and fingerstick points with source and min offset.
	q := url.Values{}
	q.Set("start", entries[0].CreatedAt)
	q.Set("duration", "60")
	rec := doJSONRequest(t, handler, http.MethodGet, "/api/cgm?"+q.Encode(), nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/cgm = %d: %s", rec.Code, rec.Body.String())
	}
	var pts []struct {
		Min    float64 `json:"min"`
		Value  float64 `json:"value"`
		Source string  `json:"source"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &pts); err != nil {
		t.Fatalf("decode /api/cgm: %v", err)
	}
	if len(pts) != 3 {
		t.Fatalf("expected 3 in-window BG points, got %d (%+v)", len(pts), pts)
	}
	if pts[0].Source != "cgm" || math.Abs(pts[0].Min-10.0) > 0.1 {
		t.Errorf("pt[0] = %+v, want cgm @ 10.0m", pts[0])
	}
	if pts[1].Source != "fingerstick" || math.Abs(pts[1].Min-12.5) > 0.1 {
		t.Errorf("pt[1] = %+v, want fingerstick @ 12.5m", pts[1])
	}
}
