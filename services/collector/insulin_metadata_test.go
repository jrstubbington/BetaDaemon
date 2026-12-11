package main

import (
	"bytes"
	"database/sql"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestHandleIngestInsulinMetadataAndLegacyFallback(t *testing.T) {
	conn := newCollectorTestDB(t)
	withGlobalDB(t, conn)

	mux := http.NewServeMux()
	mux.HandleFunc("/api/ingest/insulin", handleIngestInsulin)
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	post := func(t *testing.T, body string) *http.Response {
		t.Helper()
		resp, err := http.Post(srv.URL+"/api/ingest/insulin", "application/json", bytes.NewBufferString(body))
		if err != nil {
			t.Fatalf("POST %s: %v", body, err)
		}
		return resp
	}

	// 1. Omitted formulation/delivery_mode: stores empty defaults (legacy-compatible).
	tsLegacy := time.Date(2026, 12, 10, 10, 0, 0, 0, time.UTC)
	resp := post(t, fmt.Sprintf(`{"timestamp":%q,"units":4.2,"type":"rapid"}`, tsLegacy.Format(time.RFC3339)))
	resp.Body.Close()
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("legacy POST status = %d, want 201", resp.StatusCode)
	}
	var form, mode string
	if err := conn.QueryRow(`SELECT formulation, delivery_mode FROM insulin_doses WHERE timestamp = ?`, tsLegacy).Scan(&form, &mode); err != nil {
		t.Fatalf("query legacy row: %v", err)
	}
	if form != "" || mode != "" {
		t.Fatalf("legacy row metadata = (%q, %q), want empty", form, mode)
	}

	// 2. Explicit formulation and delivery_mode persisted.
	tsMDI := time.Date(2026, 12, 10, 10, 5, 0, 0, time.UTC)
	resp = post(t, fmt.Sprintf(`{"timestamp":%q,"units":5.0,"type":"rapid","formulation":"novolog","delivery_mode":"mdi"}`, tsMDI.Format(time.RFC3339)))
	resp.Body.Close()
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("mdi POST status = %d, want 201", resp.StatusCode)
	}
	if err := conn.QueryRow(`SELECT formulation, delivery_mode FROM insulin_doses WHERE timestamp = ?`, tsMDI).Scan(&form, &mode); err != nil {
		t.Fatalf("query mdi row: %v", err)
	}
	if form != "novolog" || mode != "mdi" {
		t.Fatalf("mdi row metadata = (%q, %q), want (novolog, mdi)", form, mode)
	}

	// 3. Legacy database without formulation/delivery_mode columns falls back cleanly.
	legacyDB, err := sql.Open("sqlite3", filepath.Join(t.TempDir(), "legacy.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = legacyDB.Close() })
	if _, err := legacyDB.Exec(`CREATE TABLE insulin_doses (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		timestamp DATETIME NOT NULL,
		units REAL NOT NULL,
		type TEXT NOT NULL,
		UNIQUE(timestamp, type)
	)`); err != nil {
		t.Fatal(err)
	}
	withGlobalDB(t, legacyDB)
	resp = post(t, fmt.Sprintf(`{"timestamp":%q,"units":3.0,"type":"rapid","formulation":"fiasp","delivery_mode":"mdi"}`, tsMDI.Format(time.RFC3339)))
	resp.Body.Close()
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("legacy-schema POST status = %d, want 201", resp.StatusCode)
	}
	var cnt int
	if err := legacyDB.QueryRow(`SELECT COUNT(*) FROM insulin_doses`).Scan(&cnt); err != nil || cnt != 1 {
		t.Fatalf("legacy-schema count = %d (err=%v), want 1", cnt, err)
	}
}

func TestGlookoDedupeIgnoresMDIAndPreservesUniqueConstraint(t *testing.T) {
	conn := newCollectorTestDB(t)
	c := NewGlookoClient()

	// Confirm UNIQUE(timestamp, type) constraint is untouched in collector schema.
	var tableSQL string
	if err := conn.QueryRow(`SELECT sql FROM sqlite_master WHERE type='table' AND name='insulin_doses'`).Scan(&tableSQL); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(tableSQL, "UNIQUE(timestamp, type)") {
		t.Fatalf("collector insulin_doses schema lost UNIQUE(timestamp, type): %s", tableSQL)
	}

	bolusTS := mustGlookoTestTime(t, "2026-12-03T16:38:20Z")
	payload := map[string]interface{}{
		"timestamp":        "2026-12-03T10:38:20.000Z", // 16:38:20Z in America/Chicago
		"insulinDelivered": 7.6,
	}

	// 1. Pre-existing MDI row within 1 minute and same units must NOT suppress Glooko pump bolus.
	if _, err := conn.Exec(
		`INSERT INTO insulin_doses (timestamp, units, type, formulation, delivery_mode) VALUES (?, 7.6, 'rapid', 'fiasp', 'mdi')`,
		bolusTS.Add(45*time.Second),
	); err != nil {
		t.Fatal(err)
	}
	diag := &bolusDiagnostics{}
	res := c.parseAndInsertBolus(conn, payload, "deliveredBolus", diag)
	if !res.Parsed || !res.Inserted || diag.Duplicates != 0 {
		t.Fatalf("Glooko bolus was wrongly suppressed by MDI row: res=%+v diag=%+v", res, diag)
	}
	assertGlookoRowCount(t, conn, "insulin_doses", 2)

	// 2. A second identical Glooko bolus IS suppressed by the existing pump/legacy row.
	diag2 := &bolusDiagnostics{}
	res2 := c.parseAndInsertBolus(conn, payload, "deliveredBolus", diag2)
	if !res2.Parsed || res2.Inserted || diag2.Duplicates != 1 {
		t.Fatalf("duplicate Glooko bolus should be suppressed: res=%+v diag=%+v", res2, diag2)
	}
	assertGlookoRowCount(t, conn, "insulin_doses", 2)

	// 3. Patch-pump row within ±5m and ±0.2U still suppresses a matching Glooko echo.
	connPump := newCollectorTestDB(t)
	if _, err := connPump.Exec(
		`INSERT INTO insulin_doses (timestamp, units, type, formulation, delivery_mode) VALUES (?, 7.6, 'rapid', 'fiasp', 'patch_pump')`,
		bolusTS.Add(45*time.Second),
	); err != nil {
		t.Fatal(err)
	}
	diagPump := &bolusDiagnostics{}
	resPump := c.parseAndInsertBolus(connPump, payload, "deliveredBolus", diagPump)
	if !resPump.Parsed || resPump.Inserted || diagPump.Duplicates != 1 {
		t.Fatalf("patch_pump bolus should still dedupe Glooko echo: res=%+v diag=%+v", resPump, diagPump)
	}
	assertGlookoRowCount(t, connPump, "insulin_doses", 1)
}
