package main

import (
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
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
	// PLUS stale pump (>24h), expired OAuth, and unbolused substantial meal -> "alert"
	_, _ = conn.Exec(`DELETE FROM bg_readings`)
	_, _ = conn.Exec(`INSERT INTO bg_readings (timestamp, value_mgdl, source) VALUES (?, 140, 'cgm'), (?, 155, 'fingerstick')`,
		now.Add(-48*time.Hour).Format(time.RFC3339), now.Add(-2*time.Hour).Format(time.RFC3339))
	_, _ = conn.Exec(`DELETE FROM insulin_doses`)
	_, _ = conn.Exec(`DELETE FROM basal_rates`)
	_, _ = conn.Exec(`DELETE FROM meals`)
	_, _ = conn.Exec(`INSERT INTO insulin_doses (timestamp, units, type) VALUES (?, 5.0, 'deliveredBolus')`, now.Add(-36*time.Hour).Format(time.RFC3339))
	_, _ = conn.Exec(`UPDATE oauth_tokens SET expiry = ? WHERE provider = 'google_health'`, now.Add(-2*time.Hour).Format(time.RFC3339))
	_, _ = conn.Exec(`INSERT INTO meals (timestamp, carbs_g) VALUES (?, 60)`, now.Add(-2*time.Hour).Format(time.RFC3339))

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
	// The manual dose is not reclassified: no deliveredBolus row exists. The
	// effective-timestamp rule drives the status from the recent observed
	// marker (feed observed 30m ago), so the stream reports "ok" — while
	// delivery stays unverified because no stored deliveredBolus row exists.
	if pump.Status != "ok" {
		t.Errorf("pump status = %q, want ok (recent observed marker drives the effective timestamp)", pump.Status)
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

// TestPumpObservedMarkerRefreshesStaleBolusStream: the Omnipod bolus stream's
// age/status must anchor on the MORE RECENT of the stored deliveredBolus row
// and the collector's observed marker, so a poll where every bolus was
// deduped against a manually logged dose cannot leave a months-old stored
// bolus reporting the stream as stale. Invariants proven per case:
//   - DeliveryVerified stays tied to STORED deliveredBolus rows only — the
//     marker never verifies delivery;
//   - the status computation is read-only: no insulin_doses row is created,
//     inserted, or deleted;
//   - observed_recent vs observed_stale stay distinguishable in the payload
//     and are never conflated with status.
func TestPumpObservedMarkerRefreshesStaleBolusStream(t *testing.T) {
	now := time.Date(2026, 12, 3, 18, 0, 0, 0, time.UTC)

	cases := []struct {
		name                 string
		storedBolusAge       time.Duration // 0 => no stored deliveredBolus row
		markerAge            time.Duration // 0 => no observed marker
		wantStatus           string
		wantAgeLabel         string
		wantObservedState    string // "" => expect ObservedState absent
		wantDeliveryVerified bool
		wantPumpStaleAlert   bool
	}{
		{
			name:                 "recent marker refreshes a 134-day-old stored bolus",
			storedBolusAge:       134 * 24 * time.Hour,
			markerAge:            30 * time.Minute,
			wantStatus:           "ok",
			wantAgeLabel:         "30m ago",
			wantObservedState:    "observed_recent",
			wantDeliveryVerified: true,
			wantPumpStaleAlert:   false,
		},
		{
			name:                 "48h-old marker keeps the stream stale with a refresh-tone label",
			storedBolusAge:       134 * 24 * time.Hour,
			markerAge:            48 * time.Hour,
			wantStatus:           "stale",
			wantAgeLabel:         "2d ago",
			wantObservedState:    "observed_stale",
			wantDeliveryVerified: true,
			wantPumpStaleAlert:   true,
		},
		{
			name:                 "stored bolus newer than the marker wins",
			storedBolusAge:       20 * time.Minute,
			markerAge:            2 * time.Hour,
			wantStatus:           "ok",
			wantAgeLabel:         "20m ago",
			wantObservedState:    "observed_recent",
			wantDeliveryVerified: true,
			wantPumpStaleAlert:   false,
		},
		{
			name:                 "marker only (no stored bolus) retains the observation overlay",
			markerAge:            30 * time.Minute,
			wantStatus:           "ok",
			wantAgeLabel:         "30m ago",
			wantObservedState:    "observed_recent",
			wantDeliveryVerified: false,
			wantPumpStaleAlert:   false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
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

			wantDoseRows := 0
			if tc.storedBolusAge > 0 {
				if _, err := conn.Exec(`INSERT INTO insulin_doses (timestamp, units, type) VALUES (?, 5.0, 'deliveredBolus')`,
					now.Add(-tc.storedBolusAge).Format(time.RFC3339)); err != nil {
					t.Fatal(err)
				}
				wantDoseRows = 1
			}
			if tc.markerAge > 0 {
				if _, err := conn.Exec(`INSERT INTO sync_stream_state
					(source, subject_key, device_key, stream, mode, range_floor_utc_ns, committed_until_utc_ns,
					 last_success_utc_ns, last_error_code, last_error_message, version)
					VALUES ('glooko','legacy-poll','legacy-poll','deliveredBolus','live',0,0,?,'','',1)`,
					now.Add(-tc.markerAge).UTC().UnixNano()); err != nil {
					t.Fatal(err)
				}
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
			if pump.Status != tc.wantStatus {
				t.Errorf("status = %q, want %q", pump.Status, tc.wantStatus)
			}
			if pump.AgeLabel != tc.wantAgeLabel {
				t.Errorf("age_label = %q, want %q", pump.AgeLabel, tc.wantAgeLabel)
			}
			if strings.Contains(pump.AgeLabel, "134d") {
				t.Errorf("age_label = %q must not anchor on the 134-day-old stored bolus", pump.AgeLabel)
			}
			if pump.ObservedState != tc.wantObservedState {
				t.Errorf("observed_state = %q, want %q", pump.ObservedState, tc.wantObservedState)
			}
			if pump.DeliveryVerified != tc.wantDeliveryVerified {
				t.Errorf("delivery_verified = %v, want %v (verified only by stored deliveredBolus rows, never by the marker)", pump.DeliveryVerified, tc.wantDeliveryVerified)
			}
			var pumpStale bool
			for _, a := range resp.Alerts {
				if a.Code == "pump_stale" {
					pumpStale = true
				}
			}
			if pumpStale != tc.wantPumpStaleAlert {
				t.Errorf("pump_stale alert present = %v, want %v", pumpStale, tc.wantPumpStaleAlert)
			}
			// Read-only invariant: the status computation must not create,
			// insert, or delete insulin_doses rows.
			var doseRows, deliveredRows int
			if err := conn.QueryRow(`SELECT COUNT(*) FROM insulin_doses`).Scan(&doseRows); err != nil {
				t.Fatal(err)
			}
			if err := conn.QueryRow(`SELECT COUNT(*) FROM insulin_doses WHERE LOWER(COALESCE(type,'')) = 'deliveredbolus'`).Scan(&deliveredRows); err != nil {
				t.Fatal(err)
			}
			if doseRows != wantDoseRows || deliveredRows != wantDoseRows {
				t.Errorf("insulin_doses rows = %d (deliveredBolus = %d), want exactly %d (marker must not create dose rows)", doseRows, deliveredRows, wantDoseRows)
			}
		})
	}
}

func seedHealthySyncBase(t *testing.T, conn *sql.DB, now time.Time, icr float64) {
	t.Helper()
	if _, err := conn.Exec(`INSERT OR REPLACE INTO user_settings (key, value) VALUES ('icr', ?), ('cf', 40.0), ('target_bg', 110.0)`, icr); err != nil {
		t.Fatalf("seed user_settings: %v", err)
	}
	if _, err := conn.Exec(`INSERT INTO insulin_doses (timestamp, units, type) VALUES (?, 4.0, 'deliveredBolus')`,
		now.Add(-20*time.Hour).Format(time.RFC3339)); err != nil {
		t.Fatalf("seed deliveredBolus: %v", err)
	}
	if _, err := conn.Exec(`INSERT INTO basal_rates (timestamp, rate_u_hr) VALUES (?, 1.0)`,
		now.Add(-12*time.Hour).Format(time.RFC3339)); err != nil {
		t.Fatalf("seed basal: %v", err)
	}
	if _, err := conn.Exec(`INSERT INTO activity_data (timestamp, steps) VALUES (?, 800)`,
		now.Add(-2*time.Hour).Format(time.RFC3339)); err != nil {
		t.Fatalf("seed activity: %v", err)
	}
	if _, err := conn.Exec(`INSERT OR REPLACE INTO oauth_tokens (provider, expiry) VALUES ('google_health', ?)`,
		now.Add(24*time.Hour).Format(time.RFC3339)); err != nil {
		t.Fatalf("seed oauth: %v", err)
	}
}

func TestSyncStatusNoFalseAlertOnHypoRescueAndLightMeals(t *testing.T) {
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

	now := time.Date(2026, 12, 7, 18, 0, 0, 0, time.UTC)
	seedHealthySyncBase(t, conn, now, 10.0)

	hypoTime := now.Add(-6 * time.Hour)
	seedCGMBetween(t, conn, now.Add(-10*time.Hour), now, func(ts time.Time) float64 {
		diffMin := ts.Sub(hypoTime).Minutes()
		if diffMin >= -15 && diffMin <= 15 {
			return 68.0
		}
		if diffMin > 15 && diffMin <= 60 {
			return 68.0 + (diffMin-15.0)*1.05
		}
		return 115.0
	})

	// 34g hypo-rescue carbs (+15m after <75 BG) + 5g coffee + 16g light meal, 0U bolus in last 19h.
	if _, err := conn.Exec(`INSERT INTO meals (timestamp, carbs_g, name) VALUES (?, 34, 'Hypo Rescue'), (?, 5, 'Coffee'), (?, 16, 'Light Meal')`,
		hypoTime.Add(15*time.Minute).Format(time.RFC3339),
		now.Add(-4*time.Hour).Format(time.RFC3339),
		now.Add(-2*time.Hour).Format(time.RFC3339),
	); err != nil {
		t.Fatalf("insert meals: %v", err)
	}

	resp := GetSyncStatus(now)
	for _, a := range resp.Alerts {
		if a.Code == "bolus_carb_mismatch" {
			t.Fatalf("unexpected bolus_carb_mismatch alert on hypo rescue + small meals: %+v", a)
		}
	}
	if resp.OverallStatus != "healthy" {
		t.Errorf("overall_status = %q, want healthy (alerts=%+v)", resp.OverallStatus, resp.Alerts)
	}

	// Pre-low boundary (-10m before <75 BG) is also excluded as hypo-rescue carbs.
	if _, err := conn.Exec(`DELETE FROM meals`); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(`INSERT INTO meals (timestamp, carbs_g, name) VALUES (?, 34, 'Pre-Low Rescue'), (?, 5, 'Coffee'), (?, 16, 'Light Meal')`,
		hypoTime.Add(-10*time.Minute).Format(time.RFC3339),
		now.Add(-4*time.Hour).Format(time.RFC3339),
		now.Add(-2*time.Hour).Format(time.RFC3339),
	); err != nil {
		t.Fatal(err)
	}
	respPreLow := GetSyncStatus(now)
	for _, a := range respPreLow.Alerts {
		if a.Code == "bolus_carb_mismatch" {
			t.Fatalf("unexpected bolus_carb_mismatch alert on pre-low [-15m] rescue carbs: %+v", a)
		}
	}

	// Meal logged 45 minutes BEFORE a <75 mg/dL low (outside [-15m, +30m]) must NOT
	// be excluded as hypo rescue when it has 0U bolus and flat/dropping post-meal BG.
	if _, err := conn.Exec(`DELETE FROM meals`); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(`INSERT INTO meals (timestamp, carbs_g, name) VALUES (?, 45, 'Pre-Hypo Unbolused Meal')`,
		hypoTime.Add(-45*time.Minute).Format(time.RFC3339)); err != nil {
		t.Fatal(err)
	}
	respTooEarly := GetSyncStatus(now)
	hasMismatch := false
	for _, a := range respTooEarly.Alerts {
		if a.Code == "bolus_carb_mismatch" {
			hasMismatch = true
			break
		}
	}
	if !hasMismatch {
		t.Fatalf("expected bolus_carb_mismatch alert for 45g meal logged 45m before low with 0U bolus; alerts=%+v", respTooEarly.Alerts)
	}

	// Intentionally unbolused 35g meal whose BG rises in line with the unbolused ODE prediction
	// (no negative residual and not flat/falling) must NOT trigger a missing-bolus alert.
	if _, err := conn.Exec(`DELETE FROM meals`); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(`DELETE FROM bg_readings`); err != nil {
		t.Fatal(err)
	}
	mealTime := now.Add(-3 * time.Hour)
	seedCGMBetween(t, conn, now.Add(-5*time.Hour), now, func(ts time.Time) float64 {
		dt := ts.Sub(mealTime).Minutes()
		if dt <= 0 {
			return 110.0
		}
		if dt <= 90 {
			return 110.0 + 125.0*(dt/90.0)
		}
		return 235.0 - 45.0*((dt-90.0)/90.0)
	})
	if _, err := conn.Exec(`INSERT INTO meals (timestamp, carbs_g, name) VALUES (?, 35, 'Intentionally Unbolused Snack')`,
		mealTime.Format(time.RFC3339)); err != nil {
		t.Fatal(err)
	}
	respRising := GetSyncStatus(now)
	for _, a := range respRising.Alerts {
		if a.Code == "bolus_carb_mismatch" {
			t.Fatalf("unexpected bolus_carb_mismatch alert on rising unbolused meal: %+v", a)
		}
	}
}

func TestSyncStatusTriggersOnLargeUnbolusedMealWithFlatOrDroppingBG(t *testing.T) {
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

	now := time.Date(2026, 12, 7, 18, 0, 0, 0, time.UTC)
	seedHealthySyncBase(t, conn, now, 10.0)

	mealTime := now.Add(-3 * time.Hour)
	seedCGMBetween(t, conn, now.Add(-6*time.Hour), now, func(ts time.Time) float64 {
		dt := ts.Sub(mealTime).Minutes()
		if dt <= 0 {
			return 140.0
		}
		return 140.0 - 30.0*(dt/180.0) // flat/dropping BG despite 60g carbs
	})

	if _, err := conn.Exec(`INSERT INTO meals (timestamp, carbs_g, name) VALUES (?, 60, 'Unlogged Bolus Dinner')`,
		mealTime.Format(time.RFC3339)); err != nil {
		t.Fatal(err)
	}

	resp := GetSyncStatus(now)
	if resp.OverallStatus != "alert" {
		t.Errorf("overall_status = %q, want alert", resp.OverallStatus)
	}
	var mismatch *SyncAlert
	for i := range resp.Alerts {
		if resp.Alerts[i].Code == "bolus_carb_mismatch" {
			mismatch = &resp.Alerts[i]
			break
		}
	}
	if mismatch == nil {
		t.Fatalf("expected bolus_carb_mismatch alert for 60g meal with 0U bolus and dropping BG; alerts=%+v", resp.Alerts)
	}
	if mismatch.Title != "Possible Missing Bolus Logs" {
		t.Errorf("alert title = %q, want Possible Missing Bolus Logs", mismatch.Title)
	}
	if !strings.Contains(mismatch.Message, "1:10g ICR") || strings.Contains(mismatch.Message, "1:6g") {
		t.Errorf("alert message = %q, want active 1:10g ICR and never stale 1:6g", mismatch.Message)
	}

	// Verify configured ICR updates propagate cleanly (both integer and fractional).
	for _, tc := range []struct {
		icr     float64
		want    string
		notWant string
	}{
		{6.5, "1:6.5g ICR", "1:6g"},
		{12.0, "1:12g ICR", ""},
		{8.5, "1:8.5g ICR", "1:8g"},
	} {
		if _, err := conn.Exec(`INSERT OR REPLACE INTO user_settings (key, value) VALUES ('icr', ?)`, tc.icr); err != nil {
			t.Fatal(err)
		}
		r := GetSyncStatus(now)
		found := false
		for _, a := range r.Alerts {
			if a.Code == "bolus_carb_mismatch" {
				found = true
				if !strings.Contains(a.Message, tc.want) {
					t.Errorf("ICR=%.1f alert message = %q, want substring %q", tc.icr, a.Message, tc.want)
				}
				if tc.notWant != "" && strings.Contains(a.Message, tc.notWant) {
					t.Errorf("ICR=%.1f alert message = %q, must not truncate to %q", tc.icr, a.Message, tc.notWant)
				}
			}
		}
		if !found {
			t.Fatalf("expected bolus_carb_mismatch alert when ICR=%.1f", tc.icr)
		}
	}

	// Bolus within [-45m, +90m] resolves the alert (check both -40m pre-bolus and +75m late bolus).
	for _, offset := range []time.Duration{-40 * time.Minute, 75 * time.Minute} {
		if _, err := conn.Exec(`DELETE FROM insulin_doses WHERE timestamp > ?`, now.Add(-10*time.Hour).Format(time.RFC3339)); err != nil {
			t.Fatal(err)
		}
		if _, err := conn.Exec(`INSERT INTO insulin_doses (timestamp, units, type) VALUES (?, 6.0, 'rapid')`,
			mealTime.Add(offset).Format(time.RFC3339)); err != nil {
			t.Fatal(err)
		}
		cleared := GetSyncStatus(now)
		for _, a := range cleared.Alerts {
			if a.Code == "bolus_carb_mismatch" {
				t.Errorf("unexpected bolus_carb_mismatch alert when bolus logged at offset %v: %+v", offset, a)
			}
		}
	}
}

func TestCaseStudiesDoNotMisclassifyHypoRescueDays(t *testing.T) {
	t.Run("hypo rescue plus snacks and coherent afternoon meal stays coherent", func(t *testing.T) {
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

		if _, err := conn.Exec(`INSERT OR REPLACE INTO user_settings (key, value) VALUES ('icr', 10.0), ('cf', 40.0), ('target_bg', 110.0)`); err != nil {
			t.Fatal(err)
		}
		if _, err := conn.Exec(`INSERT INTO basal_rates (timestamp, rate_u_hr) VALUES ('2026-01-01 00:00:00', 1.0)`); err != nil {
			t.Fatal(err)
		}

		localNow := time.Now().Local()
		day := time.Date(localNow.Year(), localNow.Month(), localNow.Day()-2, 0, 0, 0, 0, localNow.Location())
		hypoTime := day.Add(8 * time.Hour)
		mealTime := day.Add(14 * time.Hour)

		seedCGMBetween(t, conn, day.Add(-7*time.Hour), day.Add(24*time.Hour), func(ts time.Time) float64 {
			if dt := ts.Sub(hypoTime).Minutes(); dt >= -10 && dt <= 10 {
				return 65.0
			}
			if dt := ts.Sub(mealTime).Minutes(); dt >= 0 && dt <= 180 {
				if dt <= 60 {
					return 120.0 + 35.0*(dt/60.0)
				}
				return 155.0 - 30.0*((dt-60.0)/120.0)
			}
			return 115.0
		})

		// 34g rescue (+20m), 5g coffee, 16g light snack (all 0U), plus bolused 60g meal (6.0U).
		if _, err := conn.Exec(`INSERT INTO meals (timestamp, carbs_g, name) VALUES (?, 34, 'Hypo Rescue'), (?, 5, 'Coffee'), (?, 16, 'Light Snack'), (?, 60, 'Afternoon Meal')`,
			hypoTime.Add(20*time.Minute).UTC().Format(time.RFC3339),
			day.Add(10*time.Hour).UTC().Format(time.RFC3339),
			day.Add(11*time.Hour+30*time.Minute).UTC().Format(time.RFC3339),
			mealTime.UTC().Format(time.RFC3339),
		); err != nil {
			t.Fatal(err)
		}
		if _, err := conn.Exec(`INSERT INTO insulin_doses (timestamp, units, type) VALUES (?, 6.0, 'rapid')`,
			mealTime.UTC().Format(time.RFC3339)); err != nil {
			t.Fatal(err)
		}

		ok, reason, nonRescueCarbs, bolusU := CheckDayDataCoherence(mealTime.UTC(), 10.0)
		if !ok {
			t.Fatalf("expected coherent day, got ok=false reason=%q (nonRescueCarbs=%.1f, bolusU=%.2f)", reason, nonRescueCarbs, bolusU)
		}

		summary, err := AutoDetectCaseStudiesWithSummary(96)
		if err != nil {
			t.Fatalf("AutoDetectCaseStudiesWithSummary: %v", err)
		}
		if summary.Pinned < 1 {
			t.Fatalf("expected >=1 pinned case study on coherent hypo-rescue day, got pinned=%d skipped=%d reasons=%v",
				summary.Pinned, summary.Skipped, summary.SkippedReasons)
		}
		for _, r := range summary.SkippedReasons {
			if strings.Contains(r, "missing bolus") || strings.Contains(r, "exceeds 2x clinical ICR") {
				t.Errorf("hypo-rescue day should not be skipped as missing-bolus: %q", r)
			}
		}

		// Verify GET /api/casestudies does not mark pinned windows incoherent and SystemID includes them.
		req := httptest.NewRequest(http.MethodGet, "/api/casestudies", nil)
		rec := httptest.NewRecorder()
		handleGetCaseStudies(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET /api/casestudies status=%d", rec.Code)
		}
		var csResp CaseStudyResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &csResp); err != nil {
			t.Fatalf("decode /api/casestudies: %v", err)
		}
		if len(csResp.Windows) == 0 {
			t.Fatal("expected at least 1 case study window in response")
		}
		for _, w := range csResp.Windows {
			if w.Incoherent {
				t.Errorf("case study %d (%s) falsely marked incoherent: %q", w.CaseStudyID, w.Label, w.IncoherentReason)
			}
		}

		calWins, _, err := FetchCaseStudyCalibrationWindows()
		if err != nil {
			t.Fatalf("FetchCaseStudyCalibrationWindows: %v", err)
		}
		if len(calWins) == 0 {
			t.Errorf("expected FetchCaseStudyCalibrationWindows to retain coherent window(s), got 0")
		}
	})

	t.Run("hypo-rescue-only day with 0U rapid bolus stays coherent", func(t *testing.T) {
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

		if _, err := conn.Exec(`INSERT OR REPLACE INTO user_settings (key, value) VALUES ('icr', 10.0), ('cf', 40.0), ('target_bg', 110.0)`); err != nil {
			t.Fatal(err)
		}

		localNow := time.Now().Local()
		day := time.Date(localNow.Year(), localNow.Month(), localNow.Day()-2, 0, 0, 0, 0, localNow.Location())
		hypo1 := day.Add(8 * time.Hour)
		hypo2 := day.Add(16 * time.Hour)
		seedCGMBetween(t, conn, day.Add(-2*time.Hour), day.Add(22*time.Hour), func(ts time.Time) float64 {
			if ts.Equal(hypo1) {
				return 62.0
			}
			if ts.Equal(hypo2) {
				return 68.0
			}
			return 112.0
		})
		if _, err := conn.Exec(`INSERT INTO meals (timestamp, carbs_g, name) VALUES (?, 34, 'AM Rescue'), (?, 30, 'PM Rescue'), (?, 5, 'Coffee'), (?, 16, 'Snack')`,
			hypo1.Add(15*time.Minute).UTC().Format(time.RFC3339),
			hypo2.Add(20*time.Minute).UTC().Format(time.RFC3339),
			day.Add(10*time.Hour).UTC().Format(time.RFC3339),
			day.Add(13*time.Hour).UTC().Format(time.RFC3339),
		); err != nil {
			t.Fatal(err)
		}

		ok, reason, nonRescueCarbs, _ := CheckDayDataCoherence(day.Add(13*time.Hour).UTC(), 10.0)
		if !ok {
			t.Fatalf("expected hypo-rescue-only day to be coherent, got reason=%q (nonRescueCarbs=%.1f)", reason, nonRescueCarbs)
		}
		if nonRescueCarbs != 21.0 {
			t.Errorf("nonRescueCarbs = %.1f, want 21.0 (5g coffee + 16g snack)", nonRescueCarbs)
		}
	})

	t.Run("non-rescue meal outside [-15m, +30m] hypo window with 0U bolus and flat BG is flagged", func(t *testing.T) {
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

		if _, err := conn.Exec(`INSERT OR REPLACE INTO user_settings (key, value) VALUES ('icr', 6.5), ('cf', 40.0), ('target_bg', 110.0)`); err != nil {
			t.Fatal(err)
		}

		localNow := time.Now().Local()
		day := time.Date(localNow.Year(), localNow.Month(), localNow.Day()-2, 0, 0, 0, 0, localNow.Location())
		hypoTime := day.Add(8 * time.Hour)
		mealTime := hypoTime.Add(45 * time.Minute) // outside [-15m, +30m]
		seedCGMBetween(t, conn, day.Add(-2*time.Hour), day.Add(20*time.Hour), func(ts time.Time) float64 {
			if ts.Equal(hypoTime) {
				return 68.0
			}
			return 135.0
		})
		if _, err := conn.Exec(`INSERT INTO meals (timestamp, carbs_g, name) VALUES (?, 60, 'Unbolused Late Meal')`,
			mealTime.UTC().Format(time.RFC3339)); err != nil {
			t.Fatal(err)
		}

		ok, reason, _, _ := CheckDayDataCoherence(mealTime.UTC(), 6.5)
		if ok {
			t.Fatalf("expected 60g meal outside +30m rescue window with 0U bolus and flat BG to be flagged incoherent")
		}
		if !strings.Contains(reason, "1:6.5g ICR") {
			t.Errorf("incoherent reason = %q, want configured 1:6.5g ICR", reason)
		}

		// Also verify a meal 45m BEFORE the low is outside [-15m, +30m] and flagged.
		if _, err := conn.Exec(`DELETE FROM meals`); err != nil {
			t.Fatal(err)
		}
		preHypoMeal := hypoTime.Add(-45 * time.Minute)
		if _, err := conn.Exec(`INSERT INTO meals (timestamp, carbs_g, name) VALUES (?, 60, 'Pre-Hypo Unbolused Meal')`,
			preHypoMeal.UTC().Format(time.RFC3339)); err != nil {
			t.Fatal(err)
		}
		okPre, reasonPre, _, _ := CheckDayDataCoherence(preHypoMeal.UTC(), 6.5)
		if okPre {
			t.Fatalf("expected 60g meal 45m before low with 0U bolus and flat BG to be flagged incoherent")
		}
		if !strings.Contains(reasonPre, "1:6.5g ICR") {
			t.Errorf("pre-hypo incoherent reason = %q, want configured 1:6.5g ICR", reasonPre)
		}
	})
}
