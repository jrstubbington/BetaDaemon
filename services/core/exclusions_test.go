package main

import (
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"testing"
	"time"

	"betadaemon/core/model/stubbington"
)

func TestExclusionsCRUDAndFailedSiteChangeAPI(t *testing.T) {
	setupTestDB(t)
	invalidateOptCache()
	t.Cleanup(invalidateOptCache)

	handler := enableCORS(buildAPIMux())
	now := time.Now().UTC().Truncate(time.Second)

	// Seed an insulin bolus 3h ago so we can verify historical rows are never mutated.
	bolusTime := now.Add(-3 * time.Hour)
	if err := LogInsulinWithTime(bolusTime, 6.5, "rapid"); err != nil {
		t.Fatalf("LogInsulinWithTime: %v", err)
	}

	// 1. POST /api/exclusions validation + creation
	badReq := doJSONRequest(t, handler, http.MethodPost, "/api/exclusions", map[string]interface{}{
		"start_ts": now.Format(time.RFC3339),
		"end_ts":   now.Add(-time.Hour).Format(time.RFC3339),
		"reason":   "bad_sensor",
	})
	if badReq.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for end_ts <= start_ts, got %d", badReq.Code)
	}

	badReason := doJSONRequest(t, handler, http.MethodPost, "/api/exclusions", map[string]interface{}{
		"start_ts": now.Add(-2 * time.Hour).Format(time.RFC3339),
		"end_ts":   now.Add(-1 * time.Hour).Format(time.RFC3339),
		"reason":   "bogus_reason",
	})
	if badReason.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for invalid reason, got %d", badReason.Code)
	}

	postExcl := doJSONRequest(t, handler, http.MethodPost, "/api/exclusions", map[string]interface{}{
		"start_ts": now.Add(-4 * time.Hour).Format(time.RFC3339),
		"end_ts":   now.Add(-2 * time.Hour).Format(time.RFC3339),
		"reason":   "bad_sensor",
		"notes":    "Compression low",
	})
	if postExcl.Code != http.StatusCreated {
		t.Fatalf("POST /api/exclusions = %d, body=%s", postExcl.Code, postExcl.Body.String())
	}
	var created ExclusionWindow
	if err := json.Unmarshal(postExcl.Body.Bytes(), &created); err != nil {
		t.Fatalf("decode created exclusion: %v", err)
	}
	if created.ID <= 0 || created.Reason != "bad_sensor" || created.Notes != "Compression low" {
		t.Fatalf("unexpected created exclusion: %+v", created)
	}

	// 2. GET /api/exclusions lists created row
	getExcl := doJSONRequest(t, handler, http.MethodGet, "/api/exclusions", nil)
	if getExcl.Code != http.StatusOK {
		t.Fatalf("GET /api/exclusions = %d", getExcl.Code)
	}
	var listed []ExclusionWindow
	if err := json.Unmarshal(getExcl.Body.Bytes(), &listed); err != nil {
		t.Fatalf("decode GET /api/exclusions: %v", err)
	}
	if len(listed) != 1 || listed[0].ID != created.ID {
		t.Fatalf("expected 1 listed exclusion with id=%d, got %+v", created.ID, listed)
	}

	// 3. DELETE /api/exclusions/{id} removes row and repeat returns 404
	delExcl := doJSONRequest(t, handler, http.MethodDelete, fmt.Sprintf("/api/exclusions/%d", created.ID), nil)
	if delExcl.Code != http.StatusOK {
		t.Fatalf("DELETE /api/exclusions/%d = %d, body=%s", created.ID, delExcl.Code, delExcl.Body.String())
	}
	delAgain := doJSONRequest(t, handler, http.MethodDelete, fmt.Sprintf("/api/exclusions/%d", created.ID), nil)
	if delAgain.Code != http.StatusNotFound {
		t.Fatalf("repeat DELETE /api/exclusions/%d = %d, want 404", created.ID, delAgain.Code)
	}

	// 4. POST /api/log/site_change with previous_site_failed=true creates default 8h site_leak window
	siteTS := now.Add(-10 * time.Minute)
	postSite := doJSONRequest(t, handler, http.MethodPost, "/api/log/site_change", map[string]interface{}{
		"timestamp":            siteTS.Format(time.RFC3339),
		"location":             "Thigh",
		"notes":                "Wet adhesive",
		"previous_site_failed": true,
	})
	if postSite.Code != http.StatusOK {
		t.Fatalf("POST /api/log/site_change = %d, body=%s", postSite.Code, postSite.Body.String())
	}

	windows, err := GetExclusionWindows(nil, nil)
	if err != nil {
		t.Fatalf("GetExclusionWindows: %v", err)
	}
	if len(windows) != 1 {
		t.Fatalf("expected 1 exclusion window after failed site change, got %d", len(windows))
	}
	w := windows[0]
	if w.Reason != "site_leak" {
		t.Errorf("expected reason=site_leak, got %q", w.Reason)
	}
	if diff := w.EndTS.Sub(w.StartTS).Hours(); math.Abs(diff-8.0) > 0.05 {
		t.Errorf("expected default 8.0h lookback span, got %.2fh", diff)
	}
	if math.Abs(w.EndTS.Sub(siteTS).Seconds()) > 2.0 {
		t.Errorf("expected end_ts=%s, got %s", siteTS, w.EndTS)
	}

	// Historical bolus row in insulin_doses must remain untouched.
	var bolusCount int
	var bolusUnits float64
	if err := db.QueryRow(`SELECT COUNT(*), COALESCE(SUM(units), 0) FROM insulin_doses`).Scan(&bolusCount, &bolusUnits); err != nil {
		t.Fatalf("query insulin_doses: %v", err)
	}
	if bolusCount != 1 || math.Abs(bolusUnits-6.5) > 1e-6 {
		t.Fatalf("historical insulin_doses mutated: count=%d sum=%.2f", bolusCount, bolusUnits)
	}
}

func TestCoherenceRMSEIgnoresExcludedTimestamps(t *testing.T) {
	// Unit check on ComputeCoherenceRMSE
	base := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	sim := []float64{120, 120, 120, 120}
	act := []float64{320, 300, 125, 118} // first 2 have huge 200/180 mg/dL bad-site errors
	ts := []time.Time{base, base.Add(30 * time.Minute), base.Add(90 * time.Minute), base.Add(120 * time.Minute)}

	rawRMSE, rawCnt := ComputeCoherenceRMSE(sim, act, ts, nil)
	if rawCnt != 4 || rawRMSE <= 35.0 {
		t.Fatalf("expected raw RMSE > 35 across 4 pts, got %.2f (cnt=%d)", rawRMSE, rawCnt)
	}

	excl := []ExclusionWindow{{
		StartTS: base.Add(-10 * time.Minute),
		EndTS:   base.Add(45 * time.Minute),
		Reason:  "site_leak",
	}}
	filteredRMSE, filteredCnt := ComputeCoherenceRMSE(sim, act, ts, excl)
	if filteredCnt != 2 {
		t.Fatalf("expected 2 non-excluded residuals, got %d", filteredCnt)
	}
	if filteredRMSE >= 10.0 {
		t.Fatalf("expected filtered RMSE < 10 mg/dL, got %.2f", filteredRMSE)
	}

	// End-to-end RunOptimization coherence gate test:
	// Seed a bad-site spike 3h ago followed by coherent post-change readings near ~120 mg/dL.
	setupTestDB(t)
	invalidateOptCache()
	t.Cleanup(invalidateOptCache)
	seedChampionParamsForSyncTest(t)

	now := time.Now().UTC().Truncate(5 * time.Minute)
	if err := LogBGReading(now.Add(-5*time.Hour), 120.0, "cgm", "Flat"); err != nil {
		t.Fatalf("LogBGReading anchor: %v", err)
	}
	// Bad-site hyperglycemia despite bolus 3h ago (causes RMSE > 35 mg/dL)
	if err := LogInsulinWithTime(now.Add(-3*time.Hour), 6.0, "rapid"); err != nil {
		t.Fatalf("LogInsulinWithTime: %v", err)
	}
	for mins := 170; mins >= 120; mins -= 10 {
		if err := LogBGReading(now.Add(-time.Duration(mins)*time.Minute), 320.0, "cgm", "DoubleUp"); err != nil {
			t.Fatalf("LogBGReading spike: %v", err)
		}
	}
	// Fresh coherent readings after site change 90m ago (steady post-leak BG without phantom bolus absorption)
	for mins := 60; mins >= 5; mins -= 5 {
		if err := LogBGReading(now.Add(-time.Duration(mins)*time.Minute), 315.0, "cgm", "Flat"); err != nil {
			t.Fatalf("LogBGReading post-change: %v", err)
		}
	}

	optReq := OptimizeRequest{
		Weight:       81.87,
		CarbsG:       40.0,
		InfusionSite: "Abdomen",
		ModelType:    "stubbington",
		EnableLSTM:   false,
	}
	blockedResp, err := RunOptimization(optReq)
	if err != nil {
		t.Fatalf("RunOptimization before exclusion: %v", err)
	}
	if blockedResp.IsCoherent {
		t.Fatalf("expected IsCoherent=false due to bad-site RMSE spike, got true")
	}

	// Log failed site change covering the bad-site window up to 90m ago.
	handler := enableCORS(buildAPIMux())
	rec := doJSONRequest(t, handler, http.MethodPost, "/api/log/site_change", map[string]interface{}{
		"timestamp":            now.Add(-90 * time.Minute).Format(time.RFC3339),
		"location":             "Arm",
		"notes":                "Failed cannula",
		"previous_site_failed": true,
		"failure_lookback_hours": 4.0,
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /api/log/site_change = %d, body=%s", rec.Code, rec.Body.String())
	}

	clearedResp, err := RunOptimization(optReq)
	if err != nil {
		t.Fatalf("RunOptimization after exclusion: %v", err)
	}
	if !clearedResp.IsCoherent {
		t.Fatalf("expected IsCoherent=true after excluding bad-site window, reason=%q", clearedResp.CoherenceReason)
	}
}

func TestFailedSiteChangeResetsLiveEnKFDepotEndToEnd(t *testing.T) {
	setupTestDB(t)
	invalidateOptCache()
	t.Cleanup(invalidateOptCache)
	seedChampionParamsForSyncTest(t)

	fixedNow := time.Now().UTC().Truncate(5 * time.Minute)
	// Seed a programmed basal rate. Real pump users always have basal data; a
	// 0.0 U/hr step now means a genuine suspension (Bug 4 preservation fix), so
	// without this row the replay would deliver no basal insulin at all.
	if _, err := db.Exec(`INSERT INTO basal_rates (timestamp, rate_u_hr) VALUES (?, 1.0)`,
		fixedNow.Add(-4*time.Hour).UTC().Format("2006-01-02 15:04:05")); err != nil {
		t.Fatalf("seed basal rate: %v", err)
	}
	if err := LogBGReading(fixedNow.Add(-3*time.Hour), 140.0, "fingerstick", "Manual"); err != nil {
		t.Fatalf("LogBGReading start: %v", err)
	}
	if err := LogInsulinWithTime(fixedNow.Add(-45*time.Minute), 8.0, "rapid"); err != nil {
		t.Fatalf("LogInsulinWithTime: %v", err)
	}
	if err := LogBGReading(fixedNow.Add(-10*time.Minute), 260.0, "fingerstick", "Manual"); err != nil {
		t.Fatalf("LogBGReading end: %v", err)
	}

	snapBefore, err := BuildLiveEnKFSnapshot(81.87, nil, fixedNow)
	if err != nil {
		t.Fatalf("BuildLiveEnKFSnapshot before: %v", err)
	}
	preDepot := snapBefore.PosteriorModel.State[stubbington.StateT1] +
		snapBefore.PosteriorModel.State[stubbington.StateT2] +
		snapBefore.PosteriorModel.State[stubbington.StateT3] +
		snapBefore.PosteriorModel.State[stubbington.StateT4] +
		snapBefore.PosteriorModel.State[stubbington.StateT5] +
		snapBefore.PosteriorModel.State[stubbington.StateTLymph]
	if preDepot < 4000.0 || snapBefore.IOB < 3.0 {
		t.Fatalf("expected large pre-reset SC depot & IOB from 8U bolus, got depot=%.1f pmol, IOB=%.2fU", preDepot, snapBefore.IOB)
	}

	// Log failed site change at fixedNow - 2m via HTTP endpoint.
	handler := enableCORS(buildAPIMux())
	siteTS := fixedNow.Add(-2 * time.Minute)
	rec := doJSONRequest(t, handler, http.MethodPost, "/api/log/site_change", map[string]interface{}{
		"timestamp":              siteTS.Format(time.RFC3339),
		"location":               "Buttocks",
		"notes":                  "Leaked bolus",
		"previous_site_failed":   true,
		"failure_lookback_hours": 6.0,
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /api/log/site_change = %d, body=%s", rec.Code, rec.Body.String())
	}

	invalidateLiveSnapshotCache()
	snapAfter, err := BuildLiveEnKFSnapshot(81.87, nil, fixedNow)
	if err != nil {
		t.Fatalf("BuildLiveEnKFSnapshot after: %v", err)
	}

	for _, sm := range snapAfter.EnKF.Models {
		for _, idx := range []int{
			stubbington.StateT1,
			stubbington.StateT2,
			stubbington.StateT3,
			stubbington.StateT4,
			stubbington.StateT5,
			stubbington.StateTLymph,
			stubbington.StateNia,
		} {
			if sm.State[idx] != 0.0 {
				t.Fatalf("expected zeroed SC depot state[%d] after failed site change, got %.4f", idx, sm.State[idx])
			}
		}
	}
	if snapAfter.IOB >= 1.5 {
		t.Fatalf("expected sharply reduced IOB after clearing phantom SC depot & clinical bolus, got %.2fU", snapAfter.IOB)
	}

	// Historical bolus row in insulin_doses must remain untouched.
	var bolusCount int
	var bolusUnits float64
	if err := db.QueryRow(`SELECT COUNT(*), COALESCE(SUM(units), 0) FROM insulin_doses`).Scan(&bolusCount, &bolusUnits); err != nil {
		t.Fatalf("query insulin_doses: %v", err)
	}
	if bolusCount != 1 || math.Abs(bolusUnits-8.0) > 1e-6 {
		t.Fatalf("historical insulin_doses mutated: count=%d sum=%.2f", bolusCount, bolusUnits)
	}
}

func TestUpdateSiteChangeTogglesPreviousSiteFailedExclusion(t *testing.T) {
	setupTestDB(t)
	invalidateOptCache()
	t.Cleanup(invalidateOptCache)
	seedChampionParamsForSyncTest(t)

	handler := enableCORS(buildAPIMux())
	now := time.Now().UTC().Truncate(5 * time.Minute)

	if err := LogBGReading(now.Add(-4*time.Hour), 135.0, "fingerstick", "Manual"); err != nil {
		t.Fatalf("LogBGReading start: %v", err)
	}
	if err := LogInsulinWithTime(now.Add(-45*time.Minute), 7.5, "rapid"); err != nil {
		t.Fatalf("LogInsulinWithTime: %v", err)
	}
	if err := LogBGReading(now.Add(-10*time.Minute), 245.0, "fingerstick", "Manual"); err != nil {
		t.Fatalf("LogBGReading end: %v", err)
	}

	siteTS := now.Add(-2 * time.Minute)
	postSite := doJSONRequest(t, handler, http.MethodPost, "/api/log/site_change", map[string]interface{}{
		"timestamp": siteTS.Format(time.RFC3339),
		"location":  "Abdomen",
		"notes":     "Initial normal change",
	})
	if postSite.Code != http.StatusOK {
		t.Fatalf("POST /api/log/site_change = %d, body=%s", postSite.Code, postSite.Body.String())
	}

	hist, err := GetHistoricalData(24)
	if err != nil || len(hist.SiteChanges) != 1 {
		t.Fatalf("expected 1 site change, got len=%d err=%v", len(hist.SiteChanges), err)
	}
	siteID := hist.SiteChanges[0].ID
	if hist.SiteChanges[0].PreviousSiteFailed {
		t.Fatalf("expected PreviousSiteFailed=false initially")
	}

	// 1. Mark previous site failed with 6h lookback via PUT /api/site_changes/{id}
	putFailed := doJSONRequest(t, handler, http.MethodPut, fmt.Sprintf("/api/site_changes/%d", siteID), map[string]interface{}{
		"timestamp":              siteTS.Format(time.RFC3339),
		"location":               "Abdomen",
		"notes":                  "Retroactively noticed leak",
		"previous_site_failed":   true,
		"failure_lookback_hours": 6.0,
	})
	if putFailed.Code != http.StatusOK {
		t.Fatalf("PUT failed site change = %d, body=%s", putFailed.Code, putFailed.Body.String())
	}

	windows, err := GetExclusionWindows(nil, nil)
	if err != nil || len(windows) != 1 {
		t.Fatalf("expected 1 exclusion window after edit, got %d (err=%v)", len(windows), err)
	}
	if diff := windows[0].EndTS.Sub(windows[0].StartTS).Hours(); math.Abs(diff-6.0) > 0.05 {
		t.Errorf("expected 6.0h lookback, got %.2fh", diff)
	}

	histAfter, err := GetHistoricalData(24)
	if err != nil || len(histAfter.SiteChanges) != 1 {
		t.Fatalf("GetHistoricalData after edit: err=%v len=%d", err, len(histAfter.SiteChanges))
	}
	if !histAfter.SiteChanges[0].PreviousSiteFailed || math.Abs(histAfter.SiteChanges[0].FailureLookbackHours-6.0) > 0.1 {
		t.Errorf("expected history site change failure flags (true, 6.0), got (%v, %.1f)",
			histAfter.SiteChanges[0].PreviousSiteFailed, histAfter.SiteChanges[0].FailureLookbackHours)
	}

	// Verify live EnKF SC depot was zeroed
	snap, err := BuildLiveEnKFSnapshot(81.87, nil, now)
	if err != nil {
		t.Fatalf("BuildLiveEnKFSnapshot: %v", err)
	}
	for _, sm := range snap.EnKF.Models {
		if sm.State[stubbington.StateT1] != 0.0 || sm.State[stubbington.StateT4] != 0.0 {
			t.Fatalf("expected zeroed SC depot after editing site change as failed, got T1=%.2f T4=%.2f",
				sm.State[stubbington.StateT1], sm.State[stubbington.StateT4])
		}
	}

	// 2. Update lookback to 10h in-place (still 1 exclusion row)
	putLookback := doJSONRequest(t, handler, http.MethodPut, fmt.Sprintf("/api/site_changes/%d", siteID), map[string]interface{}{
		"timestamp":              siteTS.Format(time.RFC3339),
		"location":               "Abdomen",
		"notes":                  "Extended leak lookback",
		"previous_site_failed":   true,
		"failure_lookback_hours": 10.0,
	})
	if putLookback.Code != http.StatusOK {
		t.Fatalf("PUT 10h lookback = %d, body=%s", putLookback.Code, putLookback.Body.String())
	}
	windows10, err := GetExclusionWindows(nil, nil)
	if err != nil || len(windows10) != 1 {
		t.Fatalf("expected 1 exclusion window after in-place update, got %d (err=%v)", len(windows10), err)
	}
	if diff := windows10[0].EndTS.Sub(windows10[0].StartTS).Hours(); math.Abs(diff-10.0) > 0.05 {
		t.Errorf("expected 10.0h lookback after update, got %.2fh", diff)
	}

	// 3. Uncheck previous_site_failed removes the linked exclusion window
	putClear := doJSONRequest(t, handler, http.MethodPut, fmt.Sprintf("/api/site_changes/%d", siteID), map[string]interface{}{
		"timestamp":            siteTS.Format(time.RFC3339),
		"location":             "Abdomen",
		"notes":                "Cleared failure flag",
		"previous_site_failed": false,
	})
	if putClear.Code != http.StatusOK {
		t.Fatalf("PUT clear failed flag = %d, body=%s", putClear.Code, putClear.Body.String())
	}
	windowsCleared, err := GetExclusionWindows(nil, nil)
	if err != nil || len(windowsCleared) != 0 {
		t.Fatalf("expected 0 exclusion windows after unchecking failed flag, got %d (err=%v)", len(windowsCleared), err)
	}
}
