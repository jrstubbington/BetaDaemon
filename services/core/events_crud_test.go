package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func doJSONRequest(t *testing.T, handler http.Handler, method, target string, body interface{}) *httptest.ResponseRecorder {
	t.Helper()
	var buf bytes.Buffer
	if body != nil {
		if err := json.NewEncoder(&buf).Encode(body); err != nil {
			t.Fatalf("encode body: %v", err)
		}
	}
	req := httptest.NewRequest(method, target, &buf)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}

func TestShiftMealTimestampUpdatesDBAndReplayedTrajectory(t *testing.T) {
	setupTestDB(t)
	handler := enableCORS(buildAPIMux())

	now := time.Now().UTC().Truncate(time.Minute)
	anchorTime := now.Add(-3 * time.Hour)
	if err := LogBGReading(anchorTime, 125.0, "fingerstick", "Manual"); err != nil {
		t.Fatalf("LogBGReading: %v", err)
	}

	mealTime := now.Add(-15 * time.Minute)
	if err := LogMealWithTime(mealTime, "Pasta Bowl", 75.0, 5.0, 12.0, 8.0, 3.0, 65); err != nil {
		t.Fatalf("LogMealWithTime: %v", err)
	}

	var mealID int
	if err := db.QueryRow(`SELECT id FROM meals ORDER BY id DESC LIMIT 1`).Scan(&mealID); err != nil {
		t.Fatalf("fetch meal id: %v", err)
	}

	baseState, err := ComputeCurrentState(81.87)
	if err != nil {
		t.Fatalf("ComputeCurrentState baseline: %v", err)
	}
	if baseState.COB <= 30.0 {
		t.Fatalf("expected baseline COB > 30g for 75g meal 15m ago, got %.2fg", baseState.COB)
	}

	// (a) Shift meal timestamp backward by 2.5 hours (to now - 165m) via PATCH
	shiftedBack := now.Add(-165 * time.Minute)
	rec := doJSONRequest(t, handler, http.MethodPatch, fmt.Sprintf("/api/meals/%d", mealID), map[string]interface{}{
		"timestamp": shiftedBack.Format(time.RFC3339),
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("PATCH /api/meals/%d status = %d, body = %s", mealID, rec.Code, rec.Body.String())
	}

	var backResp struct {
		Status       string               `json:"status"`
		ID           int                  `json:"id"`
		Meal         Meal                 `json:"meal"`
		ReplayedFrom string               `json:"replayed_from"`
		State        CurrentStateResponse `json:"state"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &backResp); err != nil {
		t.Fatalf("unmarshal backResp: %v", err)
	}

	if backResp.Status != "updated" || backResp.ID != mealID {
		t.Errorf("unexpected response metadata: status=%q id=%d", backResp.Status, backResp.ID)
	}
	if math.Abs(backResp.Meal.Timestamp.Sub(shiftedBack).Seconds()) > 2.0 {
		t.Errorf("DB meal timestamp = %s, want %s", backResp.Meal.Timestamp.Format(time.RFC3339), shiftedBack.Format(time.RFC3339))
	}
	replayedFrom, err := time.Parse(time.RFC3339, backResp.ReplayedFrom)
	if err != nil {
		t.Fatalf("parse replayed_from: %v", err)
	}
	if replayedFrom.After(shiftedBack.Add(2 * time.Second)) {
		t.Errorf("replayed_from (%s) should be <= shiftedBack (%s)", replayedFrom, shiftedBack)
	}
	if backResp.State.COB >= baseState.COB-10.0 {
		t.Errorf("expected COB after shifting meal back 2.5h (%.2fg) to drop markedly below baseline (%.2fg)",
			backResp.State.COB, baseState.COB)
	}

	// Verify earlier HistoryTrajectory BG rises earlier after backward timestamp shift
	findBGAt := func(pts []ForecastPoint, target time.Time) (float64, bool) {
		for _, pt := range pts {
			ts, parseErr := time.Parse(time.RFC3339, pt.Timestamp)
			if parseErr != nil {
				continue
			}
			if math.Abs(ts.Sub(target).Minutes()) <= 5.0 {
				return pt.Mean, true
			}
		}
		return 0, false
	}
	earlyProbe := now.Add(-60 * time.Minute)
	baseEarlyBG, okBase := findBGAt(baseState.HistoryTrajectory, earlyProbe)
	backEarlyBG, okBack := findBGAt(backResp.State.HistoryTrajectory, earlyProbe)
	if !okBase || !okBack {
		t.Fatalf("missing trajectory point near %s (okBase=%v okBack=%v)", earlyProbe.Format(time.RFC3339), okBase, okBack)
	}
	if backEarlyBG <= baseEarlyBG+10.0 {
		t.Errorf("expected trajectory at -60m to be higher after shifting meal to -165m: back=%.1f vs base=%.1f",
			backEarlyBG, baseEarlyBG)
	}

	// (b) Shift meal timestamp forward to now - 10m and update macros via PUT
	shiftedForward := now.Add(-10 * time.Minute)
	recFwd := doJSONRequest(t, handler, http.MethodPut, fmt.Sprintf("/api/meals/%d", mealID), map[string]interface{}{
		"timestamp":      shiftedForward.Format(time.RFC3339),
		"name":           "Large Pasta Bowl",
		"carbs_g":        90.0,
		"fat_g":          6.0,
		"protein_g":      15.0,
		"sugar_g":        10.0,
		"fiber_g":        10.0,
		"glycemic_index": 75,
	})
	if recFwd.Code != http.StatusOK {
		t.Fatalf("PUT /api/meals/%d status = %d, body = %s", mealID, recFwd.Code, recFwd.Body.String())
	}

	var fwdResp struct {
		Meal  Meal                 `json:"meal"`
		State CurrentStateResponse `json:"state"`
	}
	if err := json.Unmarshal(recFwd.Body.Bytes(), &fwdResp); err != nil {
		t.Fatalf("unmarshal fwdResp: %v", err)
	}
	if fwdResp.Meal.Name != "Large Pasta Bowl" || fwdResp.Meal.CarbsG != 90.0 || fwdResp.Meal.FiberG != 10.0 || fwdResp.Meal.GlycemicIndex != 75 {
		t.Errorf("meal fields not updated in DB: %+v", fwdResp.Meal)
	}
	if fwdResp.State.COB <= baseState.COB {
		t.Errorf("expected COB after shifting meal forward to -10m with 90g carbs (%.2fg) to exceed baseline (%.2fg)",
			fwdResp.State.COB, baseState.COB)
	}
}

func TestDeleteBolusRemovesIOBAndClearsStaleState(t *testing.T) {
	setupTestDB(t)
	handler := enableCORS(buildAPIMux())

	now := time.Now().UTC().Truncate(time.Minute)
	if err := LogBGReading(now.Add(-45*time.Minute), 180.0, "fingerstick", "Manual"); err != nil {
		t.Fatalf("LogBGReading: %v", err)
	}
	if err := LogInsulinWithTime(now.Add(-30*time.Minute), 6.0, "rapid"); err != nil {
		t.Fatalf("LogInsulin 6.0U: %v", err)
	}
	if err := LogInsulinWithTime(now.Add(-20*time.Minute), 2.0, "rapid"); err != nil {
		t.Fatalf("LogInsulin 2.0U: %v", err)
	}

	var bolus6ID, bolus2ID int
	if err := db.QueryRow(`SELECT id FROM insulin_doses WHERE units = 6.0 LIMIT 1`).Scan(&bolus6ID); err != nil {
		t.Fatalf("query 6.0U bolus id: %v", err)
	}
	if err := db.QueryRow(`SELECT id FROM insulin_doses WHERE units = 2.0 LIMIT 1`).Scan(&bolus2ID); err != nil {
		t.Fatalf("query 2.0U bolus id: %v", err)
	}

	// Seed stale optimizer cache & stale prediction created after the 6.0U bolus
	doseHistoryMu.Lock()
	lastCacheKey = "stale-key"
	lastResponse = &OptimizeResponse{}
	doseHistory = []DoseHistoryEntry{{Timestamp: now, RawDose: 5.0, TotalDose: 5.0}}
	doseHistoryMu.Unlock()

	if _, err := db.Exec(`INSERT INTO predictions (created_at, curve_json) VALUES (?, ?)`,
		now.Add(-15*time.Minute).Format("2006-01-02 15:04:05"), `[180,175,170]`); err != nil {
		t.Fatalf("insert stale prediction: %v", err)
	}

	baseState, err := ComputeCurrentState(81.87)
	if err != nil {
		t.Fatalf("ComputeCurrentState baseline: %v", err)
	}
	if baseState.IOB <= 5.0 {
		t.Fatalf("expected baseline IOB > 5.0U, got %.2fU", baseState.IOB)
	}

	// Delete the 6.0U bolus
	rec := doJSONRequest(t, handler, http.MethodDelete, fmt.Sprintf("/api/boluses/%d", bolus6ID), nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("DELETE /api/boluses/%d status = %d, body = %s", bolus6ID, rec.Code, rec.Body.String())
	}

	var del1Resp struct {
		Status string               `json:"status"`
		ID     int                  `json:"id"`
		State  CurrentStateResponse `json:"state"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &del1Resp); err != nil {
		t.Fatalf("unmarshal del1Resp: %v", err)
	}
	if del1Resp.Status != "deleted" || del1Resp.ID != bolus6ID {
		t.Errorf("unexpected delete response: %+v", del1Resp)
	}

	// Verify DB row deleted, optimizer cache cleared, and stale prediction pruned
	var remainingCount int
	_ = db.QueryRow(`SELECT COUNT(*) FROM insulin_doses WHERE id = ?`, bolus6ID).Scan(&remainingCount)
	if remainingCount != 0 {
		t.Errorf("expected bolus id=%d to be deleted, found count=%d", bolus6ID, remainingCount)
	}
	doseHistoryMu.Lock()
	ck := lastCacheKey
	lr := lastResponse
	dhLen := len(doseHistory)
	doseHistoryMu.Unlock()
	if ck != "" || lr != nil || dhLen != 0 {
		t.Errorf("expected optimizer cache cleared after delete, got key=%q resp=%v histLen=%d", ck, lr != nil, dhLen)
	}
	var predCount int
	_ = db.QueryRow(`SELECT COUNT(*) FROM predictions`).Scan(&predCount)
	if predCount != 0 {
		t.Errorf("expected stale prediction >= deleted bolus timestamp to be pruned, got count=%d", predCount)
	}

	// Remaining 2.0U bolus at -20m should leave IOB in (0.5, 2.5)
	if del1Resp.State.IOB <= 0.5 || del1Resp.State.IOB >= 2.5 {
		t.Errorf("expected replayed IOB for remaining 2.0U bolus in (0.5, 2.5), got %.2fU", del1Resp.State.IOB)
	}

	// Delete the remaining 2.0U bolus
	rec2 := doJSONRequest(t, handler, http.MethodDelete, fmt.Sprintf("/api/boluses/%d", bolus2ID), nil)
	if rec2.Code != http.StatusOK {
		t.Fatalf("DELETE /api/boluses/%d status = %d, body = %s", bolus2ID, rec2.Code, rec2.Body.String())
	}
	var del2Resp struct {
		State CurrentStateResponse `json:"state"`
	}
	if err := json.Unmarshal(rec2.Body.Bytes(), &del2Resp); err != nil {
		t.Fatalf("unmarshal del2Resp: %v", err)
	}
	// Arm 3a clinical Fiasp transit + SubQ basal steady-state initializer fix:
	// with no boluses remaining, replayed IOB is basal-driven depot insulin.
	// The EnKF construction seeds the basal depot at the true slow effective
	// transit (0.038/min), and the test-DB history carries no basal records
	// (pump-suspension semantics → ComputeIOB counts the full depot), so the
	// residual basal depot reads ~0.63U. Only the bolus contribution (previously
	// >1.0U for the 2.0U at -20m) must be gone.
	if del2Resp.State.IOB >= 0.85 {
		t.Errorf("expected IOB < 0.85U after deleting all boluses, got %.3fU", del2Resp.State.IOB)
	}

	freshState, err := ComputeCurrentState(81.87)
	if err != nil {
		t.Fatalf("ComputeCurrentState fresh: %v", err)
	}
	if math.Abs(freshState.IOB-del2Resp.State.IOB) > 0.01 {
		t.Errorf("replayed IOB (%.3fU) differs from fresh ComputeCurrentState (%.3fU)", del2Resp.State.IOB, freshState.IOB)
	}
}

func TestEditAndDeleteFingerstickUpdatesState(t *testing.T) {
	setupTestDB(t)
	handler := enableCORS(buildAPIMux())

	now := time.Now().UTC().Truncate(time.Minute)
	if err := LogBGReading(now.Add(-90*time.Minute), 115.0, "fingerstick", "Manual"); err != nil {
		t.Fatalf("LogBGReading 115: %v", err)
	}
	if err := LogBGReading(now.Add(-15*time.Minute), 245.0, "fingerstick", "Manual"); err != nil {
		t.Fatalf("LogBGReading 245: %v", err)
	}

	var fs1ID, fs2ID int
	_ = db.QueryRow(`SELECT id FROM bg_readings WHERE value_mgdl = 115.0 LIMIT 1`).Scan(&fs1ID)
	_ = db.QueryRow(`SELECT id FROM bg_readings WHERE value_mgdl = 245.0 LIMIT 1`).Scan(&fs2ID)

	rec := doJSONRequest(t, handler, http.MethodPatch, fmt.Sprintf("/api/fingersticks/%d", fs2ID), map[string]interface{}{
		"value_mgdl": 130.0,
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("PATCH /api/fingersticks/%d status = %d, body = %s", fs2ID, rec.Code, rec.Body.String())
	}
	var editResp struct {
		State CurrentStateResponse `json:"state"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &editResp); err != nil {
		t.Fatalf("unmarshal editResp: %v", err)
	}
	if editResp.State.LastBG == nil || *editResp.State.LastBG != 130.0 {
		t.Errorf("expected LastBG=130.0, got %v", editResp.State.LastBG)
	}
	if editResp.State.EstimatedBG == nil || *editResp.State.EstimatedBG > 160.0 {
		t.Errorf("expected EstimatedBG <= 160 after lowering fingerstick to 130, got %v", editResp.State.EstimatedBG)
	}

	// Delete recent reading -> reverts LastBG to 115 (~90m ago)
	recDel := doJSONRequest(t, handler, http.MethodDelete, fmt.Sprintf("/api/fingersticks/%d", fs2ID), nil)
	if recDel.Code != http.StatusOK {
		t.Fatalf("DELETE /api/fingersticks/%d status = %d, body = %s", fs2ID, recDel.Code, recDel.Body.String())
	}
	var delResp struct {
		State CurrentStateResponse `json:"state"`
	}
	if err := json.Unmarshal(recDel.Body.Bytes(), &delResp); err != nil {
		t.Fatalf("unmarshal delResp: %v", err)
	}
	if delResp.State.LastBG == nil || *delResp.State.LastBG != 115.0 {
		t.Errorf("expected LastBG=115.0 after deleting newer check, got %v", delResp.State.LastBG)
	}
	if delResp.State.MinutesSinceLastBG < 80.0 {
		t.Errorf("expected MinutesSinceLastBG >= 80, got %.1f", delResp.State.MinutesSinceLastBG)
	}

	// Delete final remaining reading -> transitions cleanly to no_data
	recDelLast := doJSONRequest(t, handler, http.MethodDelete, fmt.Sprintf("/api/fingersticks/%d", fs1ID), nil)
	if recDelLast.Code != http.StatusOK {
		t.Fatalf("DELETE last fingerstick status = %d, body = %s", recDelLast.Code, recDelLast.Body.String())
	}
	var delLastResp struct {
		State CurrentStateResponse `json:"state"`
	}
	if err := json.Unmarshal(recDelLast.Body.Bytes(), &delLastResp); err != nil {
		t.Fatalf("unmarshal delLastResp: %v", err)
	}
	if delLastResp.State.Mode != "no_data" {
		t.Errorf("expected Mode=no_data when all BG readings deleted, got %q", delLastResp.State.Mode)
	}
}

func TestCRUDValidationAndInvalidIDGuards(t *testing.T) {
	setupTestDB(t)
	handler := enableCORS(buildAPIMux())

	now := time.Now().UTC()
	if err := LogMealWithTime(now, "Apple", 20, 0, 0, 15, 3, 40); err != nil {
		t.Fatalf("LogMealWithTime: %v", err)
	}
	if err := LogInsulinWithTime(now, 2.0, "rapid"); err != nil {
		t.Fatalf("LogInsulinWithTime: %v", err)
	}
	if err := LogBGReading(now, 140.0, "fingerstick", "Manual"); err != nil {
		t.Fatalf("LogBGReading fingerstick: %v", err)
	}
	if err := LogBGReading(now, 142.0, "cgm", "Flat"); err != nil {
		t.Fatalf("LogBGReading cgm: %v", err)
	}

	var mealID, bolusID, fsID, cgmID int
	_ = db.QueryRow(`SELECT id FROM meals LIMIT 1`).Scan(&mealID)
	_ = db.QueryRow(`SELECT id FROM insulin_doses LIMIT 1`).Scan(&bolusID)
	_ = db.QueryRow(`SELECT id FROM bg_readings WHERE source='fingerstick' LIMIT 1`).Scan(&fsID)
	_ = db.QueryRow(`SELECT id FROM bg_readings WHERE source='cgm' LIMIT 1`).Scan(&cgmID)

	// 404 on non-existent IDs
	for _, tc := range []struct {
		method string
		path   string
		body   interface{}
	}{
		{http.MethodPut, "/api/meals/999999", map[string]interface{}{"carbs_g": 30}},
		{http.MethodPatch, "/api/meals/999999", map[string]interface{}{"carbs_g": 30}},
		{http.MethodDelete, "/api/meals/999999", nil},
		{http.MethodPut, "/api/boluses/999999", map[string]interface{}{"units": 2.0}},
		{http.MethodPatch, "/api/boluses/999999", map[string]interface{}{"units": 2.0}},
		{http.MethodDelete, "/api/boluses/999999", nil},
		{http.MethodPut, "/api/fingersticks/999999", map[string]interface{}{"value_mgdl": 120}},
		{http.MethodPatch, "/api/fingersticks/999999", map[string]interface{}{"value_mgdl": 120}},
		{http.MethodDelete, "/api/fingersticks/999999", nil},
	} {
		rec := doJSONRequest(t, handler, tc.method, tc.path, tc.body)
		if rec.Code != http.StatusNotFound {
			t.Errorf("%s %s status = %d, want 404 (body=%s)", tc.method, tc.path, rec.Code, rec.Body.String())
		}
	}

	// 400 on invalid IDs, invalid payloads, and CGM protection
	for _, tc := range []struct {
		method string
		path   string
		body   interface{}
	}{
		{http.MethodDelete, "/api/meals/abc", nil},
		{http.MethodDelete, "/api/boluses/0", nil},
		{http.MethodDelete, "/api/fingersticks/-5", nil},
		{http.MethodDelete, "/api/site_changes/abc", nil},
		{http.MethodDelete, "/api/sensor_changes/0", nil},
		{http.MethodPatch, fmt.Sprintf("/api/meals/%d", mealID), map[string]interface{}{"carbs_g": -5.0}},
		{http.MethodPatch, fmt.Sprintf("/api/meals/%d", mealID), map[string]interface{}{"timestamp": "not-a-timestamp"}},
		{http.MethodPatch, fmt.Sprintf("/api/boluses/%d", bolusID), map[string]interface{}{"units": 0}},
		{http.MethodPatch, fmt.Sprintf("/api/boluses/%d", bolusID), map[string]interface{}{"units": 250}},
		{http.MethodPatch, fmt.Sprintf("/api/fingersticks/%d", fsID), map[string]interface{}{"value_mgdl": 5}},
		{http.MethodPatch, fmt.Sprintf("/api/fingersticks/%d", fsID), map[string]interface{}{"value_mgdl": 900}},
		{http.MethodPatch, fmt.Sprintf("/api/fingersticks/%d", cgmID), map[string]interface{}{"value_mgdl": 150}},
		{http.MethodDelete, fmt.Sprintf("/api/fingersticks/%d", cgmID), nil},
	} {
		rec := doJSONRequest(t, handler, tc.method, tc.path, tc.body)
		if rec.Code != http.StatusBadRequest {
			t.Errorf("%s %s status = %d, want 400 (body=%s)", tc.method, tc.path, rec.Code, rec.Body.String())
		}
	}
}

func TestSiteAndSensorChangeHistoryAndCRUD(t *testing.T) {
	setupTestDB(t)
	handler := enableCORS(buildAPIMux())

	now := time.Now().UTC().Truncate(time.Minute)
	if err := LogBGReading(now.Add(-2*time.Hour), 120.0, "fingerstick", "Manual"); err != nil {
		t.Fatalf("LogBGReading: %v", err)
	}

	// (a) Invalid timestamp on POST /api/log/site_change and /api/log/sensor_change returns 400
	badSiteRec := doJSONRequest(t, handler, http.MethodPost, "/api/log/site_change", map[string]interface{}{
		"timestamp": "not-a-date",
		"location":  "Abdomen",
	})
	if badSiteRec.Code != http.StatusBadRequest {
		t.Errorf("POST invalid site timestamp = %d, want 400", badSiteRec.Code)
	}
	badSensorRec := doJSONRequest(t, handler, http.MethodPost, "/api/log/sensor_change", map[string]interface{}{
		"timestamp": "not-a-date",
		"location":  "Arm",
	})
	if badSensorRec.Code != http.StatusBadRequest {
		t.Errorf("POST invalid sensor timestamp = %d, want 400", badSensorRec.Code)
	}

	// (b) Commit site_change and sensor_change via POST (one with default now, one with explicit backdated timestamp)
	siteTS := now.Add(-10 * time.Minute)
	postSite := doJSONRequest(t, handler, http.MethodPost, "/api/log/site_change", map[string]interface{}{
		"timestamp": siteTS.Format(time.RFC3339),
		"location":  "Abdomen",
		"notes":     "Initial log",
	})
	if postSite.Code != http.StatusOK {
		t.Fatalf("POST /api/log/site_change = %d, body=%s", postSite.Code, postSite.Body.String())
	}

	sensorTS := now.Add(-36 * time.Hour)
	postSensor := doJSONRequest(t, handler, http.MethodPost, "/api/log/sensor_change", map[string]interface{}{
		"timestamp": sensorTS.Format(time.RFC3339),
		"location":  "Arm",
		"notes":     "Left arm back",
	})
	if postSensor.Code != http.StatusOK {
		t.Fatalf("POST /api/log/sensor_change = %d, body=%s", postSensor.Code, postSensor.Body.String())
	}

	// (c) Verify GetHistoricalData exposes both site_changes and sensor_changes with RFC3339 timestamps
	hist, err := GetHistoricalData(72)
	if err != nil {
		t.Fatalf("GetHistoricalData(72): %v", err)
	}
	if len(hist.SiteChanges) != 1 {
		t.Fatalf("expected 1 site change in history, got %d", len(hist.SiteChanges))
	}
	if len(hist.SensorChanges) != 1 {
		t.Fatalf("expected 1 sensor change in history, got %d", len(hist.SensorChanges))
	}
	siteID := hist.SiteChanges[0].ID
	sensorID := hist.SensorChanges[0].ID
	if hist.SiteChanges[0].Location != "Abdomen" || hist.SiteChanges[0].Notes != "Initial log" {
		t.Errorf("unexpected history site change: %+v", hist.SiteChanges[0])
	}
	if _, err := time.Parse(time.RFC3339, hist.SiteChanges[0].Timestamp); err != nil {
		t.Errorf("site change history timestamp not RFC3339: %q", hist.SiteChanges[0].Timestamp)
	}

	// (d) Backdate site change by 54 hours via PUT /api/site_changes/{id}
	backdatedSiteTS := now.Add(-54 * time.Hour)
	putSite := doJSONRequest(t, handler, http.MethodPut, fmt.Sprintf("/api/site_changes/%d", siteID), map[string]interface{}{
		"timestamp": backdatedSiteTS.Format(time.RFC3339),
		"location":  "Thigh",
		"notes":     "Corrected Saturday site change",
	})
	if putSite.Code != http.StatusOK {
		t.Fatalf("PUT /api/site_changes/%d = %d, body=%s", siteID, putSite.Code, putSite.Body.String())
	}
	var putSiteResp struct {
		Status     string                `json:"status"`
		ID         int                   `json:"id"`
		SiteChange SiteChangeRecord      `json:"site_change"`
		State      *CurrentStateResponse `json:"state"`
	}
	if err := json.Unmarshal(putSite.Body.Bytes(), &putSiteResp); err != nil {
		t.Fatalf("unmarshal putSiteResp: %v", err)
	}
	if putSiteResp.Status != "updated" || putSiteResp.SiteChange.Location != "Thigh" || putSiteResp.SiteChange.Notes != "Corrected Saturday site change" {
		t.Errorf("unexpected putSiteResp: %+v", putSiteResp)
	}
	if math.Abs(putSiteResp.SiteChange.Timestamp.Sub(backdatedSiteTS).Seconds()) > 2.0 {
		t.Errorf("updated site timestamp = %s, want %s", putSiteResp.SiteChange.Timestamp, backdatedSiteTS)
	}
	if putSiteResp.State == nil {
		t.Errorf("expected non-nil replayed state after site change edit")
	}
	latestSite, err := GetLatestSiteChange()
	if err != nil || latestSite == nil {
		t.Fatalf("GetLatestSiteChange: %v", err)
	}
	if latestSite.Location != "Thigh" || math.Abs(latestSite.Timestamp.Sub(backdatedSiteTS).Seconds()) > 2.0 {
		t.Errorf("GetLatestSiteChange mismatch: %+v", latestSite)
	}

	// (e) Edit sensor change via PUT /api/sensor_changes/{id}
	newSensorTS := now.Add(-12 * time.Hour)
	putSensor := doJSONRequest(t, handler, http.MethodPut, fmt.Sprintf("/api/sensor_changes/%d", sensorID), map[string]interface{}{
		"timestamp": newSensorTS.Format(time.RFC3339),
		"location":  "Abdomen",
		"notes":     "Replaced sensor",
	})
	if putSensor.Code != http.StatusOK {
		t.Fatalf("PUT /api/sensor_changes/%d = %d, body=%s", sensorID, putSensor.Code, putSensor.Body.String())
	}
	latestSensor, err := GetLatestSensorChange()
	if err != nil || latestSensor == nil {
		t.Fatalf("GetLatestSensorChange: %v", err)
	}
	if latestSensor.Location != "Abdomen" || latestSensor.Notes != "Replaced sensor" {
		t.Errorf("GetLatestSensorChange mismatch: %+v", latestSensor)
	}

	// (f) Delete site change and sensor change, verify 404 on repeat
	delSite := doJSONRequest(t, handler, http.MethodDelete, fmt.Sprintf("/api/site_changes/%d", siteID), nil)
	if delSite.Code != http.StatusOK {
		t.Fatalf("DELETE /api/site_changes/%d = %d, body=%s", siteID, delSite.Code, delSite.Body.String())
	}
	delSiteAgain := doJSONRequest(t, handler, http.MethodDelete, fmt.Sprintf("/api/site_changes/%d", siteID), nil)
	if delSiteAgain.Code != http.StatusNotFound {
		t.Errorf("repeat DELETE /api/site_changes/%d = %d, want 404", siteID, delSiteAgain.Code)
	}

	delSensor := doJSONRequest(t, handler, http.MethodDelete, fmt.Sprintf("/api/sensor_changes/%d", sensorID), nil)
	if delSensor.Code != http.StatusOK {
		t.Fatalf("DELETE /api/sensor_changes/%d = %d, body=%s", sensorID, delSensor.Code, delSensor.Body.String())
	}
	delSensorAgain := doJSONRequest(t, handler, http.MethodDelete, fmt.Sprintf("/api/sensor_changes/%d", sensorID), nil)
	if delSensorAgain.Code != http.StatusNotFound {
		t.Errorf("repeat DELETE /api/sensor_changes/%d = %d, want 404", sensorID, delSensorAgain.Code)
	}
}
