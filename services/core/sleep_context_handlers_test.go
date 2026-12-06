package main

// Sleep + context telemetry core tests (design doc §10.4, scoped to this
// increment): context_tags full CRUD over the real mux, sleep range reads,
// and the trailing-24h overlap-deduplicated summary. Disposable temporary DBs
// only (setupTestDB); no network, no production data, no server startup.
// Existing clinical/replay suites are untouched.

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"
)

// doRawRequest sends a literal string body (for trailing-JSON/oversize cases
// the JSON-encoding helper cannot express).
func doRawRequest(t *testing.T, handler http.Handler, method, target, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, target, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}

// seedSleepSession inserts one sleep_sessions row with canonical bounds.
// externalID and isNap accept nil (SQL NULL); isNap also accepts 0/1.
func seedSleepSession(t *testing.T, source string, externalID interface{}, startUTC, endUTC string, durationMin float64, isNap interface{}, stages map[string]float64) {
	t.Helper()
	deep, light, rem, awake := interface{}(nil), interface{}(nil), interface{}(nil), interface{}(nil)
	if v, ok := stages["deep_min"]; ok {
		deep = v
	}
	if v, ok := stages["light_min"]; ok {
		light = v
	}
	if v, ok := stages["rem_min"]; ok {
		rem = v
	}
	if v, ok := stages["awake_min"]; ok {
		awake = v
	}
	hash := fmt.Sprintf("%064d", time.Now().UnixNano()%1000000000000000000)
	_, err := db.Exec(`INSERT INTO sleep_sessions
		(source, external_id, start_utc, end_utc, duration_min,
		 deep_min, light_min, rem_min, awake_min, is_nap,
		 payload_hash, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		source, externalID, startUTC, endUTC, durationMin,
		deep, light, rem, awake, isNap,
		hash, startUTC, startUTC)
	if err != nil {
		t.Fatalf("seed sleep session %s %s..%s: %v", source, startUTC, endUTC, err)
	}
}

func countRows(t *testing.T, table string) int {
	t.Helper()
	var count int
	if err := db.QueryRow(`SELECT COUNT(*) FROM ` + table).Scan(&count); err != nil {
		t.Fatalf("count %s: %v", table, err)
	}
	return count
}

// ── Context tags: full CRUD + range filtering ─────────────────────────

func TestContextTagsFullCRUDAndRangeFiltering(t *testing.T) {
	setupTestDB(t)
	handler := enableCORS(buildAPIMux())

	// POST create: full daily illness annotation.
	rec := doJSONRequest(t, handler, http.MethodPost, "/api/context_tags", map[string]interface{}{
		"tag":       "illness",
		"severity":  2,
		"start_utc": "2026-12-05T00:00:00-06:00",
		"end_utc":   "2026-12-06T00:00:00-06:00",
		"notes":     "Cold symptoms",
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("POST /api/context_tags status = %d, body = %s", rec.Code, rec.Body.String())
	}
	if loc := rec.Header().Get("Location"); loc != "/api/context_tags/1" {
		t.Errorf("Location header = %q, want /api/context_tags/1", loc)
	}
	var illness ContextTag
	if err := json.Unmarshal(rec.Body.Bytes(), &illness); err != nil {
		t.Fatalf("unmarshal created tag: %v", err)
	}
	if illness.ID != 1 || illness.Tag != "illness" {
		t.Errorf("created tag id/tag = %d/%q, want 1/illness", illness.ID, illness.Tag)
	}
	if illness.Severity == nil || *illness.Severity != 2 {
		t.Errorf("created severity = %v, want 2", illness.Severity)
	}
	// Explicit-offset input normalizes to canonical UTC.
	if illness.StartUTC != "2026-12-05T06:00:00.000000000Z" {
		t.Errorf("start_utc = %q, want canonical 2026-12-05T06:00:00.000000000Z", illness.StartUTC)
	}
	if illness.EndUTC == nil || *illness.EndUTC != "2026-12-06T06:00:00.000000000Z" {
		t.Errorf("end_utc = %v, want canonical 2026-12-06T06:00:00.000000000Z", illness.EndUTC)
	}
	if illness.Notes == nil || *illness.Notes != "Cold symptoms" {
		t.Errorf("notes = %v, want Cold symptoms", illness.Notes)
	}
	if strings.Contains(rec.Body.String(), "replayed_from") || strings.Contains(rec.Body.String(), "\"state\"") {
		t.Errorf("mutation response must not contain replay/state fields: %s", rec.Body.String())
	}

	// POST create: ongoing high_stress tag started before the range.
	rec = doJSONRequest(t, handler, http.MethodPost, "/api/context_tags", map[string]interface{}{
		"tag":       "high_stress",
		"start_utc": "2026-12-04T20:00:00Z",
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("POST ongoing tag status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var ongoing ContextTag
	if err := json.Unmarshal(rec.Body.Bytes(), &ongoing); err != nil {
		t.Fatalf("unmarshal ongoing tag: %v", err)
	}
	if ongoing.EndUTC != nil {
		t.Errorf("ongoing tag end_utc = %v, want nil", ongoing.EndUTC)
	}
	if ongoing.Severity != nil {
		t.Errorf("omitted severity should be unknown (nil), got %v", ongoing.Severity)
	}

	// POST create: travel tag entirely outside the queried range.
	rec = doJSONRequest(t, handler, http.MethodPost, "/api/context_tags", map[string]interface{}{
		"tag":       "travel",
		"start_utc": "2026-12-01T00:00:00Z",
		"end_utc":   "2026-12-02T00:00:00Z",
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("POST travel tag status = %d, body = %s", rec.Code, rec.Body.String())
	}

	// Boundary rows seeded directly: one ending exactly at range start, one
	// starting exactly at range end — both must be excluded (half-open).
	for _, seed := range []struct {
		tag, start, end, notes string
	}{
		{"alcohol", "2026-12-04T22:00:00.000000000Z", "2026-12-05T00:00:00.000000000Z", ""},
		{"custom", "2026-12-07T00:00:00.000000000Z", "2026-12-07T12:00:00.000000000Z", "Direct seed"},
	} {
		var notesArg interface{}
		if seed.notes != "" {
			notesArg = seed.notes
		}
		if _, err := db.Exec(`INSERT INTO context_tags (tag, start_utc, end_utc, notes, created_at, updated_at)
			VALUES (?, ?, ?, ?, '2026-12-05T14:00:00.000000000Z', '2026-12-05T14:00:00.000000000Z')`,
			seed.tag, seed.start, seed.end, notesArg); err != nil {
			t.Fatalf("seed boundary tag: %v", err)
		}
	}

	// GET list by range: interval overlap, not starts-within. The ongoing
	// tag started before the range must appear; travel and both boundary
	// rows must not. Ordered by start_utc descending.
	rec = doJSONRequest(t, handler, http.MethodGet,
		"/api/context_tags?start=2026-12-05T00:00:00Z&end=2026-12-07T00:00:00Z", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/context_tags status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var listResp struct {
		StartUTC    string       `json:"start_utc"`
		EndUTC      string       `json:"end_utc"`
		ContextTags []ContextTag `json:"context_tags"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &listResp); err != nil {
		t.Fatalf("unmarshal list: %v", err)
	}
	if listResp.StartUTC != "2026-12-05T00:00:00.000000000Z" || listResp.EndUTC != "2026-12-07T00:00:00.000000000Z" {
		t.Errorf("range echo = %q..%q", listResp.StartUTC, listResp.EndUTC)
	}
	if len(listResp.ContextTags) != 2 {
		t.Fatalf("range returned %d tags, want 2 (illness + ongoing high_stress): %s",
			len(listResp.ContextTags), rec.Body.String())
	}
	if listResp.ContextTags[0].ID != illness.ID || listResp.ContextTags[1].ID != ongoing.ID {
		t.Errorf("order = [%d, %d], want illness(%d) then high_stress(%d) by start desc",
			listResp.ContextTags[0].ID, listResp.ContextTags[1].ID, illness.ID, ongoing.ID)
	}

	// Tag filter.
	rec = doJSONRequest(t, handler, http.MethodGet,
		"/api/context_tags?start=2026-12-05T00:00:00Z&end=2026-12-07T00:00:00Z&tag=illness", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET filtered status = %d", rec.Code)
	}
	listResp.ContextTags = nil
	if err := json.Unmarshal(rec.Body.Bytes(), &listResp); err != nil {
		t.Fatalf("unmarshal filtered list: %v", err)
	}
	if len(listResp.ContextTags) != 1 || listResp.ContextTags[0].Tag != "illness" {
		t.Errorf("tag=illness filter returned %s", rec.Body.String())
	}
	rec = doJSONRequest(t, handler, http.MethodGet,
		"/api/context_tags?start=2026-12-05T00:00:00Z&end=2026-12-07T00:00:00Z&tag=nonexistent", nil)
	if rec.Code != http.StatusBadRequest {
		t.Errorf("unsupported tag filter status = %d, want 400", rec.Code)
	}

	// GET single resource.
	rec = doJSONRequest(t, handler, http.MethodGet, fmt.Sprintf("/api/context_tags/%d", illness.ID), nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET by id status = %d", rec.Code)
	}
	rec = doJSONRequest(t, handler, http.MethodGet, "/api/context_tags/999999", nil)
	if rec.Code != http.StatusNotFound {
		t.Errorf("GET missing id status = %d, want 404", rec.Code)
	}
	rec = doJSONRequest(t, handler, http.MethodGet, "/api/context_tags/abc", nil)
	if rec.Code != http.StatusBadRequest {
		t.Errorf("GET invalid id status = %d, want 400", rec.Code)
	}

	// Invalid creates: 400 with no partial writes.
	rowsBefore := countRows(t, "context_tags")
	for _, tc := range []struct {
		name string
		body interface{}
	}{
		{"invalid tag enum", map[string]interface{}{"tag": "sadness", "start_utc": "2026-12-05T06:00:00Z"}},
		{"severity 4", map[string]interface{}{"tag": "illness", "severity": 4, "start_utc": "2026-12-05T06:00:00Z"}},
		{"severity 0", map[string]interface{}{"tag": "illness", "severity": 0, "start_utc": "2026-12-05T06:00:00Z"}},
		{"missing start", map[string]interface{}{"tag": "illness"}},
		{"null start", map[string]interface{}{"tag": "illness", "start_utc": nil}},
		{"bad start format", map[string]interface{}{"tag": "illness", "start_utc": "not-a-timestamp"}},
		{"start without offset", map[string]interface{}{"tag": "illness", "start_utc": "2026-12-05 06:00:00"}},
		{"end before start", map[string]interface{}{"tag": "illness", "start_utc": "2026-12-06T00:00:00Z", "end_utc": "2026-12-05T00:00:00Z"}},
		{"custom without notes", map[string]interface{}{"tag": "custom", "start_utc": "2026-12-05T06:00:00Z"}},
		{"read-only id field", map[string]interface{}{"tag": "illness", "start_utc": "2026-12-05T06:00:00Z", "id": 5}},
		{"read-only created_at", map[string]interface{}{"tag": "illness", "start_utc": "2026-12-05T06:00:00Z", "created_at": "2026-12-05T06:00:00Z"}},
		{"wrong severity type", map[string]interface{}{"tag": "illness", "severity": "high", "start_utc": "2026-12-05T06:00:00Z"}},
		{"oversize body", map[string]interface{}{"tag": "illness", "start_utc": "2026-12-05T06:00:00Z", "notes": strings.Repeat("x", 17000)}},
	} {
		rec := doJSONRequest(t, handler, http.MethodPost, "/api/context_tags", tc.body)
		if rec.Code != http.StatusBadRequest {
			t.Errorf("%s: POST status = %d, want 400 (body=%s)", tc.name, rec.Code, rec.Body.String())
		}
	}
	// Trailing JSON after the object.
	rec = doRawRequest(t, handler, http.MethodPost, "/api/context_tags",
		`{"tag":"illness","start_utc":"2026-12-05T06:00:00Z"} {"tag":"travel"}`)
	if rec.Code != http.StatusBadRequest {
		t.Errorf("trailing JSON status = %d, want 400", rec.Code)
	}
	if got := countRows(t, "context_tags"); got != rowsBefore {
		t.Errorf("invalid creates wrote rows: %d -> %d", rowsBefore, got)
	}

	// PATCH: material update of severity + notes.
	rec = doJSONRequest(t, handler, http.MethodPatch, fmt.Sprintf("/api/context_tags/%d", illness.ID), map[string]interface{}{
		"severity": 3,
		"notes":    "Symptoms continuing",
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("PATCH status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var updated ContextTag
	if err := json.Unmarshal(rec.Body.Bytes(), &updated); err != nil {
		t.Fatalf("unmarshal patched tag: %v", err)
	}
	if updated.Severity == nil || *updated.Severity != 3 {
		t.Errorf("patched severity = %v, want 3", updated.Severity)
	}
	if updated.Notes == nil || *updated.Notes != "Symptoms continuing" {
		t.Errorf("patched notes = %v", updated.Notes)
	}
	if updated.CreatedAt != illness.CreatedAt {
		t.Errorf("created_at changed on patch: %q -> %q", illness.CreatedAt, updated.CreatedAt)
	}
	if updated.UpdatedAt <= updated.CreatedAt {
		t.Errorf("updated_at (%q) should advance past created_at (%q) on material change", updated.UpdatedAt, updated.CreatedAt)
	}
	if strings.Contains(rec.Body.String(), "replayed_from") || strings.Contains(rec.Body.String(), "\"state\"") {
		t.Errorf("patch response must not contain replay/state fields: %s", rec.Body.String())
	}

	// PATCH: equivalent patch is a no-op that preserves updated_at.
	rec = doJSONRequest(t, handler, http.MethodPatch, fmt.Sprintf("/api/context_tags/%d", illness.ID), map[string]interface{}{
		"severity": 3,
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("no-op PATCH status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var noOp ContextTag
	if err := json.Unmarshal(rec.Body.Bytes(), &noOp); err != nil {
		t.Fatalf("unmarshal no-op patch: %v", err)
	}
	if noOp.UpdatedAt != updated.UpdatedAt {
		t.Errorf("no-op patch changed updated_at: %q -> %q", updated.UpdatedAt, noOp.UpdatedAt)
	}

	// PATCH: explicit null clears nullable severity.
	rec = doJSONRequest(t, handler, http.MethodPatch, fmt.Sprintf("/api/context_tags/%d", illness.ID), map[string]interface{}{
		"severity": nil,
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("null-severity PATCH status = %d", rec.Code)
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &noOp); err != nil {
		t.Fatalf("unmarshal null-severity patch: %v", err)
	}
	if noOp.Severity != nil {
		t.Errorf("explicit null severity should clear, got %v", noOp.Severity)
	}

	// PATCH: end_utc closes an ongoing tag; explicit null end reopens it.
	rec = doJSONRequest(t, handler, http.MethodPatch, fmt.Sprintf("/api/context_tags/%d", ongoing.ID), map[string]interface{}{
		"end_utc": "2026-12-05T12:00:00Z",
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("close-ongoing PATCH status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var closed ContextTag
	if err := json.Unmarshal(rec.Body.Bytes(), &closed); err != nil {
		t.Fatalf("unmarshal closed tag: %v", err)
	}
	if closed.EndUTC == nil || *closed.EndUTC != "2026-12-05T12:00:00.000000000Z" {
		t.Errorf("closed end_utc = %v, want canonical 12:00", closed.EndUTC)
	}
	rec = doJSONRequest(t, handler, http.MethodPatch, fmt.Sprintf("/api/context_tags/%d", ongoing.ID), map[string]interface{}{
		"end_utc": nil,
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("reopen PATCH status = %d", rec.Code)
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &closed); err != nil {
		t.Fatalf("unmarshal reopened tag: %v", err)
	}
	if closed.EndUTC != nil {
		t.Errorf("explicit null end_utc should reopen, got %v", closed.EndUTC)
	}

	// PATCH: invalid inputs fail without partial writes.
	severityBefore := countRows(t, "context_tags")
	for _, tc := range []struct {
		name string
		body interface{}
	}{
		{"null tag", map[string]interface{}{"tag": nil}},
		{"null start", map[string]interface{}{"start_utc": nil}},
		{"invalid tag enum", map[string]interface{}{"tag": "sadness"}},
		{"end before merged start", map[string]interface{}{"end_utc": "2026-12-04T00:00:00Z"}},
		{"custom without notes", map[string]interface{}{"tag": "custom", "notes": nil}},
		{"unknown field", map[string]interface{}{"replayed_from": "2026-12-05T00:00:00Z"}},
		{"bad end format", map[string]interface{}{"end_utc": "tomorrow"}},
	} {
		rec := doJSONRequest(t, handler, http.MethodPatch, fmt.Sprintf("/api/context_tags/%d", illness.ID), tc.body)
		if rec.Code != http.StatusBadRequest {
			t.Errorf("%s: PATCH status = %d, want 400 (body=%s)", tc.name, rec.Code, rec.Body.String())
		}
	}
	if got := countRows(t, "context_tags"); got != severityBefore {
		t.Errorf("invalid patches changed row count: %d -> %d", severityBefore, got)
	}
	rec = doJSONRequest(t, handler, http.MethodPatch, "/api/context_tags/999999", map[string]interface{}{"severity": 2})
	if rec.Code != http.StatusNotFound {
		t.Errorf("PATCH missing id status = %d, want 404", rec.Code)
	}

	// DELETE: 204 on success, 404 when absent, row gone.
	rec = doJSONRequest(t, handler, http.MethodDelete, fmt.Sprintf("/api/context_tags/%d", illness.ID), nil)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("DELETE status = %d, want 204", rec.Code)
	}
	if rec.Body.Len() != 0 {
		t.Errorf("204 response should have an empty body, got %q", rec.Body.String())
	}
	rec = doJSONRequest(t, handler, http.MethodDelete, fmt.Sprintf("/api/context_tags/%d", illness.ID), nil)
	if rec.Code != http.StatusNotFound {
		t.Errorf("repeat DELETE status = %d, want 404", rec.Code)
	}
	rec = doJSONRequest(t, handler, http.MethodGet, fmt.Sprintf("/api/context_tags/%d", illness.ID), nil)
	if rec.Code != http.StatusNotFound {
		t.Errorf("GET after delete status = %d, want 404", rec.Code)
	}

	// Unsupported methods: JSON 405 with an Allow header.
	rec = doJSONRequest(t, handler, http.MethodPut, "/api/context_tags", map[string]interface{}{"tag": "illness"})
	if rec.Code != http.StatusMethodNotAllowed {
		t.Errorf("PUT collection status = %d, want 405", rec.Code)
	}
	if rec.Header().Get("Allow") == "" {
		t.Error("405 response missing Allow header")
	}
	rec = doJSONRequest(t, handler, http.MethodPost, fmt.Sprintf("/api/context_tags/%d", ongoing.ID), map[string]interface{}{"severity": 2})
	if rec.Code != http.StatusMethodNotAllowed {
		t.Errorf("POST by-id status = %d, want 405", rec.Code)
	}

	// Observational isolation: no clinical rows were created or mutated.
	for _, table := range []string{"meals", "insulin_doses", "bg_readings", "predictions"} {
		if got := countRows(t, table); got != 0 {
			t.Errorf("clinical table %s has %d rows after context CRUD; want 0", table, got)
		}
	}
}

// ── Sleep sessions: range reads ───────────────────────────────────────

func TestSleepSessionsRangeReturnsFragmentsAndNap(t *testing.T) {
	setupTestDB(t)
	handler := enableCORS(buildAPIMux())

	// Fragmented night + nap inside the range; extra rows outside or exactly
	// on the half-open boundaries.
	seedSleepSession(t, "google_health", nil,
		"2026-12-05T04:00:00.000000000Z", "2026-12-05T07:00:00.000000000Z", 180, 0, nil)
	seedSleepSession(t, "google_health", "provider-resource-2",
		"2026-12-05T08:00:00.000000000Z", "2026-12-05T13:00:00.000000000Z", 300, 0,
		map[string]float64{"deep_min": 60, "light_min": 150, "rem_min": 60, "awake_min": 30})
	seedSleepSession(t, "google_health", nil,
		"2026-12-05T16:00:00.000000000Z", "2026-12-05T16:30:00.000000000Z", 30, 1, nil)
	seedSleepSession(t, "google_health", nil,
		"2026-12-04T02:00:00.000000000Z", "2026-12-04T04:00:00.000000000Z", 120, nil, nil)
	// Ends exactly at range start / starts exactly at range end: excluded.
	seedSleepSession(t, "google_health", nil,
		"2026-12-04T22:00:00.000000000Z", "2026-12-05T00:00:00.000000000Z", 120, nil, nil)
	seedSleepSession(t, "google_health", nil,
		"2026-12-06T00:00:00.000000000Z", "2026-12-06T01:00:00.000000000Z", 60, nil, nil)

	rec := doJSONRequest(t, handler, http.MethodGet,
		"/api/sleep/sessions?start=2026-12-05T00:00:00Z&end=2026-12-06T00:00:00Z", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/sleep/sessions status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var rangeResp struct {
		StartUTC string         `json:"start_utc"`
		EndUTC   string         `json:"end_utc"`
		Sessions []SleepSession `json:"sessions"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &rangeResp); err != nil {
		t.Fatalf("unmarshal sessions response: %v", err)
	}
	if rangeResp.StartUTC != "2026-12-05T00:00:00.000000000Z" || rangeResp.EndUTC != "2026-12-06T00:00:00.000000000Z" {
		t.Errorf("range echo = %q..%q", rangeResp.StartUTC, rangeResp.EndUTC)
	}
	if len(rangeResp.Sessions) != 3 {
		t.Fatalf("range returned %d sessions, want 3 (fragments + nap): %s",
			len(rangeResp.Sessions), rec.Body.String())
	}
	// Ordered by start_utc descending: nap, frag2, frag1.
	if rangeResp.Sessions[0].StartUTC != "2026-12-05T16:00:00.000000000Z" ||
		rangeResp.Sessions[1].StartUTC != "2026-12-05T08:00:00.000000000Z" ||
		rangeResp.Sessions[2].StartUTC != "2026-12-05T04:00:00.000000000Z" {
		t.Errorf("sessions not ordered by start_utc desc: %+v", rangeResp.Sessions)
	}
	nap := rangeResp.Sessions[0]
	if nap.IsNap == nil || !*nap.IsNap {
		t.Errorf("nap is_nap = %v, want explicit true", nap.IsNap)
	}
	frag1 := rangeResp.Sessions[2]
	if frag1.IsNap == nil || *frag1.IsNap {
		t.Errorf("fragment is_nap = %v, want explicit false", frag1.IsNap)
	}
	if frag1.ExternalID != nil || frag1.DeepMin != nil || frag1.LightMin != nil || frag1.REMMin != nil || frag1.AwakeMin != nil {
		t.Errorf("unstaged fragment must keep null stage totals/external_id: %+v", frag1)
	}
	frag2 := rangeResp.Sessions[1]
	if frag2.ExternalID == nil || *frag2.ExternalID != "provider-resource-2" {
		t.Errorf("frag2 external_id = %v", frag2.ExternalID)
	}
	if frag2.DeepMin == nil || *frag2.DeepMin != 60 || frag2.AwakeMin == nil || *frag2.AwakeMin != 30 {
		t.Errorf("frag2 stage totals = %+v", frag2)
	}
	if frag2.DurationMin != 300 {
		t.Errorf("frag2 duration_min = %v, want 300", frag2.DurationMin)
	}
	// The internal payload_hash must never appear in public JSON.
	if strings.Contains(rec.Body.String(), "payload_hash") {
		t.Errorf("payload_hash leaked into public JSON: %s", rec.Body.String())
	}

	// Source filter: manual only -> empty array (never JSON null).
	seedSleepSession(t, "manual", nil,
		"2026-12-03T22:00:00.000000000Z", "2026-12-04T06:00:00.000000000Z", 480, nil, nil)
	rec = doJSONRequest(t, handler, http.MethodGet,
		"/api/sleep/sessions?start=2026-12-05T00:00:00Z&end=2026-12-06T00:00:00Z&source=manual", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET source=manual status = %d", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), `"sessions":[]`) {
		t.Errorf("empty source filter must return an empty array, got %s", rec.Body.String())
	}
	rec = doJSONRequest(t, handler, http.MethodGet,
		"/api/sleep/sessions?start=2026-12-05T00:00:00Z&end=2026-12-06T00:00:00Z&source=fitbit", nil)
	if rec.Code != http.StatusBadRequest {
		t.Errorf("unsupported source filter status = %d, want 400", rec.Code)
	}

	// Invalid ranges.
	for _, target := range []string{
		"/api/sleep/sessions?start=2026-12-06T00:00:00Z&end=2026-12-05T00:00:00Z", // end before start
		"/api/sleep/sessions?start=2026-12-06T00:00:00Z&end=2026-12-06T00:00:00Z", // zero length
		"/api/sleep/sessions?start=2026-12-05T00:00:00Z",                         // only start
		"/api/sleep/sessions?end=2026-12-06T00:00:00Z",                           // only end
		"/api/sleep/sessions?start=not-a-time&end=2026-12-06T00:00:00Z",           // bad format
		"/api/sleep/sessions?start=2025-01-01T00:00:00Z&end=2026-12-06T00:00:00Z", // > 366 days
	} {
		rec = doJSONRequest(t, handler, http.MethodGet, target, nil)
		if rec.Code != http.StatusBadRequest {
			t.Errorf("GET %s status = %d, want 400", target, rec.Code)
		}
	}

	// Default range (both params omitted) is the trailing 7 days.
	rec = doJSONRequest(t, handler, http.MethodGet, "/api/sleep/sessions", nil)
	if rec.Code != http.StatusOK {
		t.Errorf("GET default range status = %d, want 200 (body=%s)", rec.Code, rec.Body.String())
	}

	// Unsupported method.
	rec = doJSONRequest(t, handler, http.MethodPost, "/api/sleep/sessions", map[string]interface{}{})
	if rec.Code != http.StatusMethodNotAllowed {
		t.Errorf("POST /api/sleep/sessions status = %d, want 405", rec.Code)
	}
	if rec.Header().Get("Allow") == "" {
		t.Error("405 response missing Allow header")
	}
}

// ── Trailing-24h summary: fragments + nap, no double-counted overlaps ──

func TestSleepSummary24hCountsFragmentsWithoutDoubleCounting(t *testing.T) {
	setupTestDB(t)
	handler := enableCORS(buildAPIMux())

	// Window: [2026-12-04T18:00Z, 2026-12-05T18:00Z).
	// A crosses the lower bound (contributes only 18:00–20:00 = 120 min).
	seedSleepSession(t, "google_health", nil,
		"2026-12-04T15:00:00.000000000Z", "2026-12-04T20:00:00.000000000Z", 300, 0, nil)
	// B, C: fragmented main sleep (180 + 300).
	seedSleepSession(t, "google_health", nil,
		"2026-12-05T04:00:00.000000000Z", "2026-12-05T07:00:00.000000000Z", 180, 0, nil)
	seedSleepSession(t, "google_health", nil,
		"2026-12-05T08:00:00.000000000Z", "2026-12-05T13:00:00.000000000Z", 300, 0, nil)
	// D: nap (30).
	seedSleepSession(t, "google_health", nil,
		"2026-12-05T16:00:00.000000000Z", "2026-12-05T16:30:00.000000000Z", 30, 1, nil)
	// E: manual row overlapping C (12:00–14:00). Its 60-minute overlap with
	// C must not be double-counted; only 13:00–14:00 adds to the union.
	seedSleepSession(t, "manual", nil,
		"2026-12-05T12:00:00.000000000Z", "2026-12-05T14:00:00.000000000Z", 120, 0, nil)
	// Outside the window entirely.
	seedSleepSession(t, "google_health", nil,
		"2026-12-06T04:00:00.000000000Z", "2026-12-06T07:00:00.000000000Z", 180, nil, nil)

	rec := doJSONRequest(t, handler, http.MethodGet, "/api/sleep/summary?at=2026-12-05T18:00:00Z", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/sleep/summary status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var summary SleepSummary
	if err := json.Unmarshal(rec.Body.Bytes(), &summary); err != nil {
		t.Fatalf("unmarshal summary: %v", err)
	}
	if summary.StartUTC != "2026-12-04T18:00:00.000000000Z" || summary.EndUTC != "2026-12-05T18:00:00.000000000Z" {
		t.Errorf("summary window = %q..%q, want trailing 24h of the anchor", summary.StartUTC, summary.EndUTC)
	}
	if !summary.DataAvailable {
		t.Fatalf("data_available = false with seeded sessions: %s", rec.Body.String())
	}
	// Union: 120 (clipped A) + 180 (B) + 300 (C) + 60 (E beyond C) + 30 (D) = 690.
	const wantTotal = 690.0
	if summary.TotalDurationMin == nil || diffMinutes(*summary.TotalDurationMin, wantTotal) > 1e-6 {
		t.Errorf("total_duration_min = %v, want %v", summary.TotalDurationMin, wantTotal)
	}
	if summary.TotalMin == nil || diffMinutes(*summary.TotalMin, wantTotal) > 1e-6 {
		t.Errorf("total_min = %v, want %v", summary.TotalMin, wantTotal)
	}
	if *summary.TotalDurationMin > 1440 {
		t.Errorf("total %v exceeds the 1440-minute ceiling", *summary.TotalDurationMin)
	}
	if summary.SessionCount != 5 {
		t.Errorf("session_count = %d, want 5 (A,B,C,D,E)", summary.SessionCount)
	}
	if summary.NapCount != 1 {
		t.Errorf("nap_count = %d, want 1", summary.NapCount)
	}
	if summary.UnclassifiedCount != 0 {
		t.Errorf("unclassified_count = %d, want 0 (all rows explicitly classified)", summary.UnclassifiedCount)
	}
	if summary.LatestEndUTC == nil || *summary.LatestEndUTC != "2026-12-05T16:30:00.000000000Z" {
		t.Errorf("latest_end_utc = %v, want 2026-12-05T16:30:00.000000000Z", summary.LatestEndUTC)
	}
	// Unmerged clipped durations (120+180+300+120+30 = 750) exceed the union.
	if !summary.OverlapDeduplicated {
		t.Error("overlap_deduplicated = false, want true for the overlapping manual row")
	}
	if summary.DurationBasis != "session_intervals" {
		t.Errorf("duration_basis = %q", summary.DurationBasis)
	}
	if len(summary.Sessions) != 5 {
		t.Errorf("summary sessions breakdown len = %d, want 5", len(summary.Sessions))
	}
	if strings.Contains(rec.Body.String(), "payload_hash") {
		t.Errorf("payload_hash leaked into summary JSON: %s", rec.Body.String())
	}

	// Empty window: unavailable, null totals — never zero sleep.
	rec = doJSONRequest(t, handler, http.MethodGet, "/api/sleep/summary?at=2026-11-01T00:00:00Z", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("empty summary status = %d", rec.Code)
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &summary); err != nil {
		t.Fatalf("unmarshal empty summary: %v", err)
	}
	if summary.DataAvailable {
		t.Error("empty window data_available = true, want false")
	}
	if summary.TotalDurationMin != nil || summary.TotalMin != nil || summary.LatestEndUTC != nil {
		t.Errorf("empty window totals must be null, got total=%v total_min=%v latest=%v",
			summary.TotalDurationMin, summary.TotalMin, summary.LatestEndUTC)
	}
	if summary.SessionCount != 0 || summary.NapCount != 0 || summary.OverlapDeduplicated {
		t.Errorf("empty window counts = %d/%d, dedup=%v; want 0/0/false",
			summary.SessionCount, summary.NapCount, summary.OverlapDeduplicated)
	}
	if !strings.Contains(rec.Body.String(), `"sessions":[]`) {
		t.Errorf("empty summary sessions must be an empty array, got %s", rec.Body.String())
	}

	// start/end are not supported on the summary endpoint; bad at is 400.
	rec = doJSONRequest(t, handler, http.MethodGet, "/api/sleep/summary?start=2026-12-05T00:00:00Z", nil)
	if rec.Code != http.StatusBadRequest {
		t.Errorf("summary with start status = %d, want 400", rec.Code)
	}
	rec = doJSONRequest(t, handler, http.MethodGet, "/api/sleep/summary?at=not-a-time", nil)
	if rec.Code != http.StatusBadRequest {
		t.Errorf("summary with bad at status = %d, want 400", rec.Code)
	}
	rec = doJSONRequest(t, handler, http.MethodPost, "/api/sleep/summary", map[string]interface{}{})
	if rec.Code != http.StatusMethodNotAllowed {
		t.Errorf("POST /api/sleep/summary status = %d, want 405", rec.Code)
	}
}

func diffMinutes(got, want float64) float64 {
	d := got - want
	if d < 0 {
		return -d
	}
	return d
}

// ── Schema: init wiring, idempotence, collector parity ────────────────

func TestSleepContextSchemaAppliedByConfigureDBAndIdempotent(t *testing.T) {
	setupTestDB(t)

	// configureDB (via setupTestDB) must have applied the migration.
	ready, err := SleepContextTelemetrySchemaReady(db)
	if err != nil || !ready {
		t.Fatalf("sleep schema ready after configureDB = %v, err = %v; want true, nil", ready, err)
	}

	// Seed a row, then re-apply: idempotent, row and audit times preserved.
	if _, err := db.Exec(`INSERT INTO context_tags (tag, start_utc, created_at, updated_at)
		VALUES ('illness', '2026-12-05T06:00:00.000000000Z', '2026-12-05T14:00:00.000000000Z', '2026-12-05T14:00:00.000000000Z')`); err != nil {
		t.Fatalf("seed tag: %v", err)
	}
	if err := ApplySleepContextTelemetrySchema(db); err != nil {
		t.Fatalf("re-apply: %v", err)
	}
	var id int
	var createdAt string
	if err := db.QueryRow(`SELECT id, created_at FROM context_tags LIMIT 1`).Scan(&id, &createdAt); err != nil {
		t.Fatalf("seeded row missing after re-apply: %v", err)
	}
	if id != 1 || createdAt != "2026-12-05T14:00:00.000000000Z" {
		t.Errorf("re-apply changed row: id=%d created_at=%q", id, createdAt)
	}
	var ledgerRows int
	if err := db.QueryRow(`SELECT COUNT(*) FROM telemetry_schema_migrations WHERE migration_id = ?`,
		sleepContextMigrationID).Scan(&ledgerRows); err != nil {
		t.Fatalf("ledger read: %v", err)
	}
	if ledgerRows != 1 {
		t.Errorf("sleep_context_001 ledger rows = %d, want 1", ledgerRows)
	}
}

// TestSleepContextSchemaParityWithCollector asserts the core DDL constant is
// byte-identical to the collector's, so both services can safely share one
// SQLite file (design §4.2 step 5).
func TestSleepContextSchemaParityWithCollector(t *testing.T) {
	src, err := os.ReadFile("../collector/sleep_context_schema.go")
	if err != nil {
		t.Fatalf("read collector schema source: %v", err)
	}
	const marker = "sleepContextTelemetryDDL = `"
	i := strings.Index(string(src), marker)
	if i < 0 {
		t.Fatalf("collector DDL marker not found")
	}
	start := i + len(marker)
	j := strings.Index(string(src)[start:], "`")
	if j < 0 {
		t.Fatalf("collector DDL terminator not found")
	}
	collectorDDL := string(src)[start : start+j]
	if collectorDDL != sleepContextTelemetryDDL {
		t.Errorf("core and collector sleep/context DDL differ:\ncore len=%d\ncollector len=%d",
			len(sleepContextTelemetryDDL), len(collectorDDL))
	}
	if sleepContextTelemetryChecksum() == "" {
		t.Error("checksum must not be empty")
	}
}
