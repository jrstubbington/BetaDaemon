package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestSettingsEndpointValidationPersistenceAndEndoReport(t *testing.T) {
	setupTestDB(t)

	// 1. Default settings returned on GET
	getReq := httptest.NewRequest(http.MethodGet, "/api/settings", nil)
	getRec := httptest.NewRecorder()
	handleSettings(getRec, getReq)
	if getRec.Code != http.StatusOK {
		t.Fatalf("GET /api/settings status = %d, want 200", getRec.Code)
	}
	var defaults UserSettings
	if err := json.Unmarshal(getRec.Body.Bytes(), &defaults); err != nil {
		t.Fatalf("unmarshal defaults: %v", err)
	}
	if defaults.ICR != 10 || defaults.CF != 40 || defaults.TargetBG != 110 {
		t.Fatalf("unexpected defaults: %+v", defaults)
	}

	// 2. Invalid/out-of-range payloads are rejected with 400 without mutating stored settings
	invalidPayloads := []string{
		`{"icr":0,"cf":40,"target_bg":110}`,
		`{"icr":10,"cf":-5,"target_bg":110}`,
		`{"icr":10,"cf":40,"target_bg":300}`,
		`{"icr":10,"cf":40,"target_bg":50}`,
		`{invalid`,
	}
	for _, body := range invalidPayloads {
		req := httptest.NewRequest(http.MethodPut, "/api/settings", bytes.NewBufferString(body))
		rec := httptest.NewRecorder()
		handleSettings(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Errorf("PUT %s status = %d, want 400 (body=%s)", body, rec.Code, rec.Body.String())
		}
	}
	stillDefault := GetUserSettings()
	if stillDefault != defaults {
		t.Fatalf("invalid PUT mutated stored settings: got %+v, want %+v", stillDefault, defaults)
	}

	// 3. Valid PUT persists fractional ICR, CF, TargetBG and propagates to GET + Endo Report
	putBody := `{"icr":8.5,"cf":32,"target_bg":105}`
	putReq := httptest.NewRequest(http.MethodPut, "/api/settings", bytes.NewBufferString(putBody))
	putRec := httptest.NewRecorder()
	handleSettings(putRec, putReq)
	if putRec.Code != http.StatusOK {
		t.Fatalf("PUT /api/settings status = %d, want 200 (%s)", putRec.Code, putRec.Body.String())
	}

	var saved UserSettings
	if err := json.Unmarshal(putRec.Body.Bytes(), &saved); err != nil {
		t.Fatalf("unmarshal PUT response: %v", err)
	}
	if saved.ICR != 8.5 || saved.CF != 32 || saved.TargetBG != 105 {
		t.Fatalf("unexpected PUT response: %+v", saved)
	}

	getReq2 := httptest.NewRequest(http.MethodGet, "/api/settings", nil)
	getRec2 := httptest.NewRecorder()
	handleSettings(getRec2, getReq2)
	var fetched UserSettings
	if err := json.Unmarshal(getRec2.Body.Bytes(), &fetched); err != nil {
		t.Fatalf("unmarshal GET after PUT: %v", err)
	}
	if fetched != saved {
		t.Fatalf("GET after PUT = %+v, want %+v", fetched, saved)
	}

	report, err := BuildEndoReport(14, "", "", 0, time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatalf("BuildEndoReport: %v", err)
	}
	if report.Profile.ICR != 8.5 || report.Profile.CF != 32 || report.Profile.TargetBG != 105 {
		t.Fatalf("Endo Report profile = %+v, want ICR=8.5 CF=32 TargetBG=105", report.Profile)
	}

	// 4. POST is also supported for compatibility
	postBody := `{"icr":12,"cf":45,"target_bg":115}`
	postReq := httptest.NewRequest(http.MethodPost, "/api/settings", bytes.NewBufferString(postBody))
	postRec := httptest.NewRecorder()
	handleSettings(postRec, postReq)
	if postRec.Code != http.StatusOK {
		t.Fatalf("POST /api/settings status = %d, want 200", postRec.Code)
	}
	if got := GetUserSettings(); got.ICR != 12 || got.CF != 45 || got.TargetBG != 115 {
		t.Fatalf("settings after POST = %+v, want {12 45 115}", got)
	}
}
