package main

import (
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func setupTestSyncCoherenceDB(t *testing.T) *sql.DB {
	t.Helper()
	conn, err := sql.Open("sqlite3", ":memory:")
	if err != nil {
		t.Fatalf("open in-memory db: %v", err)
	}
	configureDB(conn)
	if _, err := conn.Exec(`CREATE TABLE IF NOT EXISTS oauth_tokens (
		provider TEXT PRIMARY KEY,
		access_token TEXT,
		refresh_token TEXT,
		token_type TEXT,
		expiry TEXT
	)`); err != nil {
		t.Fatalf("create oauth_tokens: %v", err)
	}
	return conn
}

func seedCGMBetween(t *testing.T, conn *sql.DB, startUTC, endUTC time.Time, valFn func(time.Time) float64) {
	t.Helper()
	for ts := startUTC; !ts.After(endUTC); ts = ts.Add(5 * time.Minute) {
		val := valFn(ts)
		if _, err := conn.Exec(
			`INSERT INTO bg_readings (timestamp, value_mgdl, source) VALUES (?, ?, 'cgm')`,
			ts.UTC().Format(time.RFC3339), val,
		); err != nil {
			t.Fatalf("insert cgm: %v", err)
		}
	}
}

func TestCaseStudyCoherenceFilter(t *testing.T) {
	conn := setupTestSyncCoherenceDB(t)
	defer conn.Close()
	oldDB := db
	db = conn
	defer func() { db = oldDB }()

	now := time.Now().UTC()
	localNow := now.Local()
	// Day A (2 days ago): coherent day (120g total carbs, 12.0U total rapid -> 1:10g matching ICR=10)
	dayA := time.Date(localNow.Year(), localNow.Month(), localNow.Day()-2, 12, 0, 0, 0, localNow.Location())
	seedCGMBetween(t, conn, dayA.Add(-7*time.Hour), dayA.Add(7*time.Hour), func(ts time.Time) float64 {
		return 140.0
	})
	mealA1 := dayA.UTC().Format(time.RFC3339)
	mealA2 := dayA.Add(25 * time.Minute).UTC().Format(time.RFC3339) // within 90m of mealA1 -> should merge/skip duplicate card
	_, _ = conn.Exec(`INSERT INTO meals (timestamp, carbs_g, fat_g, protein_g) VALUES (?, 80, 15, 20), (?, 40, 8, 10)`, mealA1, mealA2)
	_, _ = conn.Exec(`INSERT INTO insulin_doses (timestamp, units, type) VALUES (?, 8.0, 'rapid'), (?, 4.0, 'rapid')`, mealA1, mealA2)

	// Day B (yesterday): partial-sync day like May 27 (320g carbs, only 10U bolus -> 1:32g > 2x clinical ICR)
	dayB := time.Date(localNow.Year(), localNow.Month(), localNow.Day()-1, 16, 0, 0, 0, localNow.Location())
	seedCGMBetween(t, conn, dayB.Add(-7*time.Hour), dayB.Add(7*time.Hour), func(ts time.Time) float64 {
		return 165.0
	})
	mealB1 := dayB.UTC().Format(time.RFC3339)
	mealB2 := dayB.Add(2 * time.Hour).UTC().Format(time.RFC3339)
	_, _ = conn.Exec(`INSERT INTO meals (timestamp, carbs_g, fat_g, protein_g) VALUES (?, 140, 40, 20), (?, 180, 50, 25)`, mealB1, mealB2)
	_, _ = conn.Exec(`INSERT INTO insulin_doses (timestamp, units, type) VALUES (?, 10.0, 'rapid')`, mealB1)

	summary, err := AutoDetectCaseStudiesWithSummary(96)
	if err != nil {
		t.Fatalf("AutoDetectCaseStudiesWithSummary failed: %v", err)
	}
	if summary.Pinned != 1 {
		t.Errorf("expected exactly 1 coherent pinned case (from Day A), got pinned=%d, skipped=%d, reasons=%v",
			summary.Pinned, summary.Skipped, summary.SkippedReasons)
	}
	if summary.Skipped < 2 {
		t.Errorf("expected Day B partial-sync candidates to be skipped (>=2), got skipped=%d", summary.Skipped)
	}

	// Manually pin Day B's incoherent event and confirm FetchCaseStudyCalibrationWindows omits it
	if _, err := SaveCaseStudy(mealB2, "meal", "180g carbs + 50g fat", 180, 0, 165); err != nil {
		t.Fatalf("SaveCaseStudy manual incoherent: %v", err)
	}
	calWins, _, err := FetchCaseStudyCalibrationWindows()
	if err != nil {
		t.Fatalf("FetchCaseStudyCalibrationWindows: %v", err)
	}
	if len(calWins) != 1 {
		t.Errorf("expected FetchCaseStudyCalibrationWindows to skip manually-pinned Day B and return 1 coherent window, got %d", len(calWins))
	}
}

func TestSyncStatusDetection(t *testing.T) {
	conn := setupTestSyncCoherenceDB(t)
	defer conn.Close()
	oldDB := db
	db = conn
	defer func() { db = oldDB }()

	now := time.Date(2026, 11, 29, 20, 0, 0, 0, time.UTC)

	// Case 1: All telemetry fresh & coherent
	_, _ = conn.Exec(`INSERT INTO bg_readings (timestamp, value_mgdl, source) VALUES (?, 125, 'cgm')`, now.Add(-5*time.Minute).Format(time.RFC3339))
	_, _ = conn.Exec(`INSERT INTO insulin_doses (timestamp, units, type) VALUES (?, 6.0, 'deliveredBolus')`, now.Add(-2*time.Hour).Format(time.RFC3339))
	_, _ = conn.Exec(`INSERT INTO basal_rates (timestamp, rate_u_hr) VALUES (?, 1.1)`, now.Add(-1*time.Hour).Format(time.RFC3339))
	_, _ = conn.Exec(`INSERT INTO activity_data (timestamp, steps) VALUES (?, 500)`, now.Add(-3*time.Hour).Format(time.RFC3339))
	_, _ = conn.Exec(`INSERT INTO oauth_tokens (provider, expiry) VALUES ('google_health', ?)`, now.Add(24*time.Hour).Format(time.RFC3339))
	_, _ = conn.Exec(`INSERT INTO meals (timestamp, carbs_g) VALUES (?, 55)`, now.Add(-2*time.Hour).Format(time.RFC3339))

	healthy := GetSyncStatus(now)
	if healthy.OverallStatus != "healthy" || len(healthy.Alerts) != 0 {
		t.Fatalf("expected healthy status with 0 alerts, got %s (%+v)", healthy.OverallStatus, healthy.Alerts)
	}
	// Track A (A5): the independent glooko_basal telemetry stream correctly
	// reports "never" in this fixture (no telemetry sync recorded); a "never"
	// telemetry stream must NOT itself degrade overall health or alert — the
	// legacy CGM/pump streams remain coherent, and the basal alert fires only
	// on error/stale states.
	var basalStreamSeen bool
	for _, s := range healthy.Streams {
		if s.ID == "glooko_basal" {
			basalStreamSeen = true
			if s.Status != "never" {
				t.Errorf("glooko_basal status = %s, want never (no telemetry recorded)", s.Status)
			}
			if s.DataKind != "unavailable" {
				t.Errorf("glooko_basal DataKind = %s, want unavailable (schema applied but no telemetry)", s.DataKind)
			}
		}
	}
	if !basalStreamSeen {
		t.Error("expected glooko_basal telemetry stream in response")
	}

	// Case 2: CGM disconnected (>12h) WITH fingerstick <24h -> fingerstick mode (no cgm_stale alarm),
	// PLUS stale pump (>24h), expired OAuth, and 24h carb/bolus mismatch -> "alert"
	_, _ = conn.Exec(`DELETE FROM bg_readings`)
	_, _ = conn.Exec(`INSERT INTO bg_readings (timestamp, value_mgdl, source) VALUES (?, 140, 'cgm'), (?, 155, 'fingerstick')`,
		now.Add(-48*time.Hour).Format(time.RFC3339), now.Add(-2*time.Hour).Format(time.RFC3339))
	_, _ = conn.Exec(`DELETE FROM insulin_doses`)
	_, _ = conn.Exec(`DELETE FROM basal_rates`)
	_, _ = conn.Exec(`INSERT INTO insulin_doses (timestamp, units, type) VALUES (?, 5.0, 'deliveredBolus')`, now.Add(-36*time.Hour).Format(time.RFC3339))
	_, _ = conn.Exec(`UPDATE oauth_tokens SET expiry = ? WHERE provider = 'google_health'`, now.Add(-2*time.Hour).Format(time.RFC3339))
	_, _ = conn.Exec(`INSERT INTO meals (timestamp, carbs_g) VALUES (?, 180)`, now.Add(-1*time.Hour).Format(time.RFC3339))
	_, _ = conn.Exec(`INSERT INTO insulin_doses (timestamp, units, type) VALUES (?, 4.0, 'rapid')`, now.Add(-1*time.Hour).Format(time.RFC3339))

	alertResp := GetSyncStatus(now)
	if !alertResp.FingerstickMode {
		t.Errorf("expected FingerstickMode=true when CGM >12h old and fingerstick <24h old")
	}
	if alertResp.OverallStatus != "alert" {
		t.Errorf("expected overall_status='alert', got %q", alertResp.OverallStatus)
	}
	codes := map[string]bool{}
	for _, a := range alertResp.Alerts {
		codes[a.Code] = true
	}
	for _, want := range []string{"pump_stale", "oauth_expired", "bolus_carb_mismatch"} {
		if !codes[want] {
			t.Errorf("expected alert %q in %+v", want, alertResp.Alerts)
		}
	}
	if codes["cgm_stale"] {
		t.Errorf("did not expect cgm_stale alarm while actively using fingersticks: %+v", alertResp.Alerts)
	}

	// Verify HTTP handler JSON response
	req := httptest.NewRequest(http.MethodGet, "/api/sync/status", nil)
	rec := httptest.NewRecorder()
	handleSyncStatus(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/sync/status status=%d", rec.Code)
	}
	var decoded SyncStatusResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &decoded); err != nil {
		t.Fatalf("decode /api/sync/status JSON: %v", err)
	}
	if len(decoded.Streams) != 4 {
		// Track A (A5): 4 streams now — dexcom_cgm, glooko_pump (boluses only),
		// glooko_basal (independent schedule-derived telemetry), google_health.
		t.Errorf("expected 4 sync streams in JSON response, got %d: %+v", len(decoded.Streams), decoded.Streams)
	}
}

// TestPumpObservedMarkerSurfacesWithoutReclassifyingDoses: the collector's
// PII-free observed marker (sync_stream_state 'legacy-poll' deliveredBolus
// row) surfaces as additive feed-observation health on the pump stream. A
// manual-typed dose is never counted as a Glooko-delivered bolus, the marker
// never creates or reclassifies a dose row, and it never verifies delivery.
func TestPumpObservedMarkerSurfacesWithoutReclassifyingDoses(t *testing.T) {
	conn := setupTestSyncCoherenceDB(t)
	defer conn.Close()

	dbMu.Lock()
	oldDB := db
	db = conn
	dbMu.Unlock()
	t.Cleanup(func() {
		dbMu.Lock()
		db = oldDB
		dbMu.Unlock()
	})

	now := time.Date(2026, 12, 3, 18, 0, 0, 0, time.UTC)
	// Manual-typed dose only: must never satisfy the Glooko-delivered query.
	if _, err := conn.Exec(`INSERT INTO insulin_doses (timestamp, units, type) VALUES (?, 7.6, 'rapid')`,
		now.Add(-30*time.Minute).Format(time.RFC3339)); err != nil {
		t.Fatal(err)
	}
	// Collector observed marker: Glooko observed the same bolus; dedupe
	// suppressed the duplicate, so only the PII-free marker records it.
	if _, err := conn.Exec(`INSERT INTO sync_stream_state
		(source, subject_key, device_key, stream, mode, range_floor_utc_ns, committed_until_utc_ns,
		 last_success_utc_ns, last_error_code, last_error_message, version)
		VALUES ('glooko','legacy-poll','legacy-poll','deliveredBolus','live',0,0,?,'','',1)`,
		now.Add(-30*time.Minute).UTC().UnixNano()); err != nil {
		t.Fatal(err)
	}

	resp := GetSyncStatus(now)
	var pump *SyncStreamStatus
	for i := range resp.Streams {
		if resp.Streams[i].ID == "glooko_pump" {
			pump = &resp.Streams[i]
		}
	}
	if pump == nil {
		t.Fatal("glooko_pump stream missing")
	}
	// The manual dose is not reclassified: no deliveredBolus row exists, so the
	// compat status remains "never".
	if pump.Status != "never" {
		t.Errorf("pump status = %q, want never (manual-typed dose must not count as Glooko-delivered)", pump.Status)
	}
	if pump.State != "observed" {
		t.Errorf("pump State = %q, want observed (marker present)", pump.State)
	}
	if pump.ObservedAt == "" {
		t.Error("pump ObservedAt empty, want the marker time surfaced")
	}
	if pump.ObservedState != "observed_recent" {
		t.Errorf("pump ObservedState = %q, want observed_recent (marker 30m old)", pump.ObservedState)
	}
	if pump.AgeLabel == "" || pump.AgeLabel == "Never" {
		t.Errorf("pump AgeLabel = %q, want the observation age surfaced instead of Never", pump.AgeLabel)
	}
	if pump.DeliveryVerified {
		t.Error("pump DeliveryVerified = true; the marker proves observation only, never delivery")
	}
	// The marker must not create or reclassify any dose row.
	var deliveredRows int
	if err := conn.QueryRow(`SELECT COUNT(*) FROM insulin_doses WHERE LOWER(COALESCE(type,'')) = 'deliveredbolus'`).Scan(&deliveredRows); err != nil {
		t.Fatal(err)
	}
	if deliveredRows != 0 {
		t.Errorf("deliveredBolus rows = %d, want 0 (marker must not create dose rows)", deliveredRows)
	}

	// A stale marker (>24h) is qualified as observed_stale.
	if _, err := conn.Exec(`UPDATE sync_stream_state SET last_success_utc_ns = ? WHERE stream='deliveredBolus'`,
		now.Add(-48*time.Hour).UTC().UnixNano()); err != nil {
		t.Fatal(err)
	}
	respStale := GetSyncStatus(now)
	for i := range respStale.Streams {
		if respStale.Streams[i].ID == "glooko_pump" {
			if respStale.Streams[i].ObservedState != "observed_stale" {
				t.Errorf("ObservedState = %q, want observed_stale for a 48h-old marker", respStale.Streams[i].ObservedState)
			}
		}
	}

	// With a stored deliveredBolus row the stream is ok, delivery is verified
	// by the stored pump record, and the marker stays informational.
	if _, err := conn.Exec(`INSERT INTO insulin_doses (timestamp, units, type) VALUES (?, 5.0, 'deliveredBolus')`,
		now.Add(-2*time.Hour).Format(time.RFC3339)); err != nil {
		t.Fatal(err)
	}
	respStored := GetSyncStatus(now)
	for i := range respStored.Streams {
		if respStored.Streams[i].ID != "glooko_pump" {
			continue
		}
		p := respStored.Streams[i]
		if p.Status != "ok" {
			t.Errorf("pump status = %q, want ok with a stored deliveredBolus row", p.Status)
		}
		if !p.DeliveryVerified {
			t.Error("pump DeliveryVerified = false with a stored deliveredBolus row, want true")
		}
		if p.ObservedAt == "" {
			t.Error("pump ObservedAt empty, want the marker preserved alongside stored rows")
		}
	}
}
