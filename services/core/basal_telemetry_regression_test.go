package main

// Track A core-side regression tests for the independent-verification defect fixes:
//   D5  IntegrateBasalUnits unknown accounting: unknown = window duration minus the
//        UNION of covered spans (leading + internal + trailing gaps all count);
//   D6  GetCurrentBasalRateTelemetry reads/filters `quality`: an invalid-quality
//        zero is unknown, never coerced to a known current zero;
//   D7  attempted-but-never-succeeded basal sync alerts (error severity) and
//        degrades overall health, while a never-attempted stream stays quiet;
//   D9  legacy GetCurrentBasalRateUHr preserves an explicit known 0.0 U/hr and
//        retains the 1.0 U/hr fallback ONLY for unknown/missing data.
//
// Disposable temp DBs only; no production data; explicit clocks.

import (
	"database/sql"
	"fmt"
	"testing"
	"time"

	"betadaemon/pkg/dbschema"
	_ "github.com/mattn/go-sqlite3"
)

// --- D5: unknown-duration accounting ---------------------------------------------

// TestTrackAIntegrateUnknownDurationCountsAllGaps: a 30-minute window with two
// 5-minute supported spans reports 10 covered + 20 unknown. Defect evidence:
// leading/internal/trailing gaps were dropped, reporting 10 covered + 5 unknown.
func TestTrackAIntegrateUnknownDurationCountsAllGaps(t *testing.T) {
	db := newTrackACoreTestDB(t)
	if err := dbschema.ApplyBasalTelemetrySchema(db); err != nil {
		t.Fatal(err)
	}
	winStart := time.Date(2026, 12, 3, 18, 0, 0, 0, time.UTC)
	winEnd := winStart.Add(30 * time.Minute)

	// Two supported spans INSIDE the window: [05,10) and [20,25) minutes.
	// Explicit valid_until bounds (valid_until > ts, CHECK enforced) so each
	// event covers exactly 5 minutes: leading [00,05) and [10,20) internal and
	// trailing [25,30) gaps are all unknown.
	r1 := 1.0
	spans := [][2]time.Duration{
		{5 * time.Minute, 10 * time.Minute},
		{20 * time.Minute, 25 * time.Minute},
	}
	for _, s := range spans {
		ts := winStart.Add(s[0])
		vu := winStart.Add(s[1])
		seedBoundedTelemetryEvent(t, db, ts, &r1, "known", &vu)
	}

	agg, err := IntegrateBasalUnits(db, winStart, winEnd)
	if err != nil {
		t.Fatalf("integrate: %v", err)
	}
	if agg.CoveredNs != int64(10*time.Minute) {
		t.Errorf("CoveredNs = %d, want %d (two 5-min spans)", agg.CoveredNs, int64(10*time.Minute))
	}
	// Unknown = 30m window - 10m union of covered = 20m: leading 5m + internal
	// 10m + trailing 5m all counted.
	if agg.UnknownNs != int64(20*time.Minute) {
		t.Errorf("UnknownNs = %d, want %d (leading + internal + trailing gaps)", agg.UnknownNs, int64(20*time.Minute))
	}
	if agg.CoveredNs+agg.UnknownNs != int64(30*time.Minute) {
		t.Errorf("Covered(%d) + Unknown(%d) != window %d", agg.CoveredNs, agg.UnknownNs, int64(30*time.Minute))
	}
	// Units only from covered time: 10 min at 1.0 U/hr.
	if agg.TotalUnits < (10.0/60.0)-1e-9 || agg.TotalUnits > (10.0/60.0)+1e-9 {
		t.Errorf("TotalUnits = %.9f, want %.9f", agg.TotalUnits, 10.0/60.0)
	}
}

// TestTrackAIntegrateLeadingGapOnly: coverage starting mid-window counts the
// leading gap as unknown (no support before the first span).
func TestTrackAIntegrateLeadingGapOnly(t *testing.T) {
	db := newTrackACoreTestDB(t)
	if err := dbschema.ApplyBasalTelemetrySchema(db); err != nil {
		t.Fatal(err)
	}
	winStart := time.Date(2026, 12, 3, 18, 0, 0, 0, time.UTC)
	winEnd := winStart.Add(30 * time.Minute)

	r := 2.0
	ts := winStart.Add(15 * time.Minute)
	vu := winStart.Add(30 * time.Minute)
	seedBoundedTelemetryEvent(t, db, ts, &r, "known", &vu)

	agg, err := IntegrateBasalUnits(db, winStart, winEnd)
	if err != nil {
		t.Fatalf("integrate: %v", err)
	}
	if agg.CoveredNs != int64(15*time.Minute) {
		t.Errorf("CoveredNs = %d, want %d", agg.CoveredNs, int64(15*time.Minute))
	}
	if agg.UnknownNs != int64(15*time.Minute) {
		t.Errorf("UnknownNs = %d, want %d (leading gap counted)", agg.UnknownNs, int64(15*time.Minute))
	}
}

// seedBoundedTelemetryEvent inserts one scheduled event row with an explicit
// valid_until bound (for controlled, bucket-shaped support intervals).
func seedBoundedTelemetryEvent(t *testing.T, db *sql.DB, ts time.Time, rate *float64, quality string, validUntil *time.Time) {
	t.Helper()
	var rateArg interface{}
	if rate != nil {
		rateArg = *rate
	}
	var vuArg interface{}
	if validUntil != nil {
		vuArg = validUntil.UTC().UnixNano()
	}
	if _, err := db.Exec(`INSERT INTO basal_telemetry
		(record_type, source, subject_key, device_key, stream, data_kind, identity_key,
		 source_event_id, event_type, ts_utc_ns, timestamp_utc, raw_timestamp, timezone_name,
		 normalizer_version, valid_until_utc_ns, rate_u_hr, delivered_units, is_suspension,
		 quality, coverage_ns, provenance_json, payload_hash, source_updated_utc_ns,
		 first_seen_utc_ns, last_seen_utc_ns)
		VALUES ('event','glooko','acct','urn:glooko:device:unknown:acct','scheduledBasal','scheduled',?,
		 NULL,'basal_rate_change',?,?,NULL,'America/Chicago','test_v1',?,?,NULL,NULL,?,300000000000,'{}','hash',NULL,?,?)`,
		fmt.Sprintf("%d|%s", ts.UTC().UnixNano(), "bounded"),
		ts.UTC().UnixNano(),
		ts.UTC().Format("2006-01-02T15:04:05Z"),
		vuArg,
		rateArg,
		quality,
		ts.UTC().UnixNano(),
		ts.UTC().UnixNano()); err != nil {
		t.Fatalf("seed bounded event: %v", err)
	}
}

// --- D6: quality-filtered current-rate reader ------------------------------------

// TestTrackACurrentRateInvalidQualityNotKnownZero: an invalid-quality 0.0 row
// must NOT be returned as a known current zero. Defect evidence: the current
// -rate query did not read `quality`, so an invalid-quality zero surfaced as a
// known current zero.
func TestTrackACurrentRateInvalidQualityNotKnownZero(t *testing.T) {
	db := newTrackACoreTestDB(t)
	if err := dbschema.ApplyBasalTelemetrySchema(db); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 3, 18, 0, 0, 0, time.UTC)

	// Invalid-quality zero, currently-valid window: unknown, NOT a known zero.
	zero := 0.0
	vu := now.Add(10 * time.Minute)
	seedBoundedTelemetryEvent(t, db, now, &zero, "invalid", &vu)

	rate, sample, err := GetCurrentBasalRateTelemetry(db, now.Add(1*time.Minute))
	if err != nil {
		t.Fatalf("current rate: %v", err)
	}
	if rate != nil {
		t.Errorf("invalid-quality zero returned as known rate %v; want unknown (nil)", *rate)
	}
	if sample != nil {
		t.Errorf("invalid-quality zero returned sample %+v; want nil", sample)
	}

	// Same row with KNOWN quality passes the zero through unchanged.
	db2 := newTrackACoreTestDB(t)
	if err := dbschema.ApplyBasalTelemetrySchema(db2); err != nil {
		t.Fatal(err)
	}
	seedBoundedTelemetryEvent(t, db2, now, &zero, "known", &vu)
	rate, sample, err = GetCurrentBasalRateTelemetry(db2, now.Add(1*time.Minute))
	if err != nil {
		t.Fatalf("current rate known: %v", err)
	}
	if rate == nil || *rate != 0.0 {
		t.Errorf("known zero = %v, want 0.0 passing through unchanged", rate)
	}
	if sample == nil || sample.Quality != "known" {
		t.Errorf("sample quality = %+v, want known", sample)
	}
}

// --- D7: attempted-but-never-succeeded alerts -------------------------------------

// TestTrackABasalAttemptedNeverSucceededAlerts: with telemetry configured and
// attempted but never successful (e.g. persistent unauthorized), the basal
// stream reports never AND GetSyncStatus emits a basal alert with error
// severity, degrading overall health to alert. Defect evidence: an attempted
// unauthorized initial sync returned status=never, overall=healthy, alerts=[].
func TestTrackABasalAttemptedNeverSucceededAlerts(t *testing.T) {
	conn, err := sql.Open("sqlite3", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	conn.SetMaxOpenConns(1)
	configureDB(conn)

	// Swap the global DB handle (not parallel-safe).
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
	// Attempted (last_attempt set) but NEVER successful (last_success NULL),
	// exactly as an unauthorized first fetch records it.
	if _, err := conn.Exec(`INSERT INTO sync_stream_state
		(source, subject_key, device_key, stream, mode, range_floor_utc_ns, committed_until_utc_ns,
		 last_attempt_utc_ns, last_success_utc_ns, last_error_code, last_error_message, version)
		VALUES ('glooko','acct','urn:glooko:device:unknown:acct','scheduledBasal','live',?,?,?,NULL,'basal_range_error','graph http status 401',1)`,
		now.Add(-24*time.Hour).UTC().UnixNano(), now.Add(-24*time.Hour).UTC().UnixNano(),
		now.Add(-2*time.Minute).UTC().UnixNano()); err != nil {
		t.Fatalf("seed attempted-never-succeeded state: %v", err)
	}

	resp := GetSyncStatus(now)
	var basal *SyncStreamStatus
	for i := range resp.Streams {
		if resp.Streams[i].ID == "glooko_basal" {
			basal = &resp.Streams[i]
		}
	}
	if basal == nil {
		t.Fatal("glooko_basal stream missing")
	}
	if basal.Status != "never" {
		t.Errorf("basal status = %s, want never (no success ever recorded)", basal.Status)
	}
	var alert *SyncAlert
	for i := range resp.Alerts {
		if resp.Alerts[i].Code == "basal_telemetry_never_succeeded" {
			alert = &resp.Alerts[i]
		}
	}
	if alert == nil {
		t.Fatalf("no basal_telemetry_never_succeeded alert emitted; alerts=%+v", resp.Alerts)
	}
	if alert.Severity != "error" {
		t.Errorf("alert severity = %s, want error", alert.Severity)
	}
	if resp.OverallStatus != "alert" {
		t.Errorf("overall status = %s, want alert (attempted-but-never-succeeded degrades health)", resp.OverallStatus)
	}
}

// TestTrackABasalUnattemptedStreamStaysQuiet: a fresh stream with NO attempts
// (telemetry disabled / fresh install) does NOT alert on its own — only the
// attempted-but-never-succeeded condition alerts.
func TestTrackABasalUnattemptedStreamStaysQuiet(t *testing.T) {
	conn, err := sql.Open("sqlite3", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	conn.SetMaxOpenConns(1)
	configureDB(conn)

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
	// No sync_stream_state rows at all: nothing attempted.
	resp := GetSyncStatus(now)
	var basal *SyncStreamStatus
	for i := range resp.Streams {
		if resp.Streams[i].ID == "glooko_basal" {
			basal = &resp.Streams[i]
		}
	}
	if basal == nil || basal.Status != "never" {
		t.Fatalf("basal status = %+v, want never (fresh stream)", basal)
	}
	for _, a := range resp.Alerts {
		if a.Code == "basal_telemetry_never_succeeded" {
			t.Errorf("unattempted stream emitted a never-succeeded alert: %+v", a)
		}
	}
}

// --- D9: legacy adapter known-zero vs unknown --------------------------------------

// TestTrackALegacyCurrentBasalRatePreservesExplicitZero: an explicitly recorded
// 0.0 U/hr in the legacy table passes through as 0.0 — never substituted by the
// 1.0 U/hr fallback. Defect evidence: the <=0.1 gate dropped the explicit zero.
func TestTrackALegacyCurrentBasalRatePreservesExplicitZero(t *testing.T) {
	conn, err := sql.Open("sqlite3", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	conn.SetMaxOpenConns(1)
	configureDB(conn)

	dbMu.Lock()
	oldDB := db
	db = conn
	dbMu.Unlock()
	t.Cleanup(func() {
		dbMu.Lock()
		db = oldDB
		dbMu.Unlock()
	})

	if _, err := conn.Exec(`INSERT INTO basal_rates (timestamp, rate_u_hr) VALUES (?, ?)`,
		time.Date(2026, 12, 3, 18, 0, 0, 0, time.UTC).Format("2006-01-02 15:04:05"), 0.0); err != nil {
		t.Fatal(err)
	}
	if got := GetCurrentBasalRateUHr(); got != 0.0 {
		t.Errorf("GetCurrentBasalRateUHr() = %v with an explicit 0.0 recorded, want 0.0 (known zero preserved)", got)
	}
}

// TestTrackALegacyCurrentBasalRateFallbackOnlyForUnknown: with NO basal data
// (unknown), the legacy adapter still falls back to 1.0 U/hr; a corrupt
// negative also falls back. Positive rates above the 0.1 floor pass through.
func TestTrackALegacyCurrentBasalRateFallbackOnlyForUnknown(t *testing.T) {
	conn, err := sql.Open("sqlite3", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	conn.SetMaxOpenConns(1)
	configureDB(conn)

	dbMu.Lock()
	oldDB := db
	db = conn
	dbMu.Unlock()
	t.Cleanup(func() {
		dbMu.Lock()
		db = oldDB
		dbMu.Unlock()
	})

	// Unknown: no rows at all.
	if got := GetCurrentBasalRateUHr(); got != 1.0 {
		t.Errorf("GetCurrentBasalRateUHr() = %v with no data, want 1.0 fallback (unknown only)", got)
	}

	// Corrupt negative: fallback, not a negative return.
	if _, err := conn.Exec(`INSERT INTO basal_rates (timestamp, rate_u_hr) VALUES (?, ?)`,
		time.Date(2026, 12, 3, 18, 0, 0, 0, time.UTC).Format("2006-01-02 15:04:05"), -0.5); err != nil {
		t.Fatal(err)
	}
	if got := GetCurrentBasalRateUHr(); got != 1.0 {
		t.Errorf("GetCurrentBasalRateUHr() = %v with a corrupt negative, want 1.0 fallback", got)
	}

	// Plausible positive rate passes through.
	conn2, err := sql.Open("sqlite3", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer conn2.Close()
	conn2.SetMaxOpenConns(1)
	configureDB(conn2)
	if _, err := conn2.Exec(`INSERT INTO basal_rates (timestamp, rate_u_hr) VALUES (?, ?)`,
		time.Date(2026, 12, 3, 18, 0, 0, 0, time.UTC).Format("2006-01-02 15:04:05"), 1.05); err != nil {
		t.Fatal(err)
	}
	dbMu.Lock()
	db = conn2
	dbMu.Unlock()
	t.Cleanup(func() {
		dbMu.Lock()
		db = oldDB
		dbMu.Unlock()
	})
	if got := GetCurrentBasalRateUHr(); got != 1.05 {
		t.Errorf("GetCurrentBasalRateUHr() = %v with 1.05 recorded, want 1.05", got)
	}
}

// --- Scheduled-only display vs attempted-failed alert ----------------------------

// TestBasalAttemptedFailedWithLegacyRowsStillAlerts: legacy scheduled rows
// change the DISPLAY to the exact scheduled-only wording, but never silence
// the attempted-but-never-succeeded error alert (D7 invariant) and never
// claim delivered basal.
func TestBasalAttemptedFailedWithLegacyRowsStillAlerts(t *testing.T) {
	conn, err := sql.Open("sqlite3", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	conn.SetMaxOpenConns(1)
	configureDB(conn)

	// Swap the global DB handle (not parallel-safe).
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
	// One legacy programmed-schedule row (schedule data exists).
	if _, err := conn.Exec(`INSERT INTO basal_rates (timestamp, rate_u_hr) VALUES (?, 1.1)`,
		now.Add(-1*time.Hour).UTC().Format("2006-01-02 15:04:05")); err != nil {
		t.Fatal(err)
	}
	// Attempted (last_attempt set) but NEVER successful (last_success NULL).
	if _, err := conn.Exec(`INSERT INTO sync_stream_state
		(source, subject_key, device_key, stream, mode, range_floor_utc_ns, committed_until_utc_ns,
		 last_attempt_utc_ns, last_success_utc_ns, last_error_code, last_error_message, version)
		VALUES ('glooko','acct','urn:glooko:device:unknown:acct','scheduledBasal','live',?,?,?,NULL,'basal_range_error','graph http status 401',1)`,
		now.Add(-24*time.Hour).UTC().UnixNano(), now.Add(-24*time.Hour).UTC().UnixNano(),
		now.Add(-2*time.Minute).UTC().UnixNano()); err != nil {
		t.Fatalf("seed attempted-never-succeeded state: %v", err)
	}

	resp := GetSyncStatus(now)
	var basal *SyncStreamStatus
	for i := range resp.Streams {
		if resp.Streams[i].ID == "glooko_basal" {
			basal = &resp.Streams[i]
		}
	}
	if basal == nil {
		t.Fatal("glooko_basal stream missing")
	}
	if basal.State != "scheduled_only" {
		t.Errorf("State = %q, want scheduled_only (legacy rows, no telemetry success)", basal.State)
	}
	if basal.CollectionState != "attempted_failed" {
		t.Errorf("CollectionState = %q, want attempted_failed (pipeline outcome preserved)", basal.CollectionState)
	}
	if !basal.HasLegacyScheduled {
		t.Error("HasLegacyScheduled = false, want true")
	}
	if basal.DeliveryVerified {
		t.Error("DeliveryVerified = true; scheduled-only coverage never verifies delivery")
	}
	// Exact display wording, pinned literally.
	if basal.AgeLabel != "Scheduled only — delivery unverified" {
		t.Errorf("AgeLabel = %q, want exact scheduled-only wording", basal.AgeLabel)
	}
	if basal.Detail != "Scheduled only — delivery unverified" {
		t.Errorf("Detail = %q, want exact scheduled-only wording", basal.Detail)
	}
	// D7 invariant: legacy rows must NOT silence the failure alert.
	var alert *SyncAlert
	for i := range resp.Alerts {
		if resp.Alerts[i].Code == "basal_telemetry_never_succeeded" {
			alert = &resp.Alerts[i]
		}
	}
	if alert == nil {
		t.Fatalf("legacy rows silenced the never-succeeded alert; alerts=%+v", resp.Alerts)
	}
	if alert.Severity != "error" {
		t.Errorf("alert severity = %q, want error", alert.Severity)
	}
	if resp.OverallStatus != "alert" {
		t.Errorf("overall status = %q, want alert (attempted-but-never-succeeded still degrades health)", resp.OverallStatus)
	}
}
