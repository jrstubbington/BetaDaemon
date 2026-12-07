package main

// Track A core-side tests: schema equivalence with the collector initializer,
// NULL-vs-zero semantics through the strict readers, and bounded forward-fill.
// Disposable temp DBs only; no production data; explicit clocks.

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"path/filepath"
	"testing"
	"time"

	_ "github.com/mattn/go-sqlite3"
)

func newTrackACoreTestDB(t *testing.T) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite3", filepath.Join(t.TempDir(), "track_a_core.db"))
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

// TestTrackACoreMigrationAdditiveAndLegacyPreserved: the core migration is
// additive/idempotent and leaves legacy basal_rates rows byte-identical.
func TestTrackACoreMigrationAdditiveAndLegacyPreserved(t *testing.T) {
	db := newTrackACoreTestDB(t)
	if _, err := db.Exec(`CREATE TABLE IF NOT EXISTS basal_rates (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		timestamp DATETIME NOT NULL,
		rate_u_hr REAL NOT NULL DEFAULT 1.0
	)`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO basal_rates (timestamp, rate_u_hr) VALUES ('2026-12-03 18:24:24', 0.0), ('2026-12-03 19:00:00', 1.1)`); err != nil {
		t.Fatal(err)
	}

	if err := ApplyBasalTelemetrySchema(db); err != nil {
		t.Fatalf("apply: %v", err)
	}
	if err := ApplyBasalTelemetrySchema(db); err != nil {
		t.Fatalf("re-apply: %v", err)
	}

	var n int
	if err := db.QueryRow(`SELECT COUNT(*) FROM basal_rates`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 2 {
		t.Fatalf("legacy rows changed: %d", n)
	}
	var zero int
	if err := db.QueryRow(`SELECT COUNT(*) FROM basal_rates WHERE rate_u_hr = 0.0`).Scan(&zero); err != nil {
		t.Fatal(err)
	}
	if zero != 1 {
		t.Errorf("legacy explicit zero preserved = %d, want 1", zero)
	}
}

// TestTrackACoreChecksumMatchesPlanConstant: the ledger must record this exact DDL.
func TestTrackACoreChecksumMatchesPlanConstant(t *testing.T) {
	db := newTrackACoreTestDB(t)
	if err := ApplyBasalTelemetrySchema(db); err != nil {
		t.Fatal(err)
	}
	var checksum string
	if err := db.QueryRow(`SELECT checksum FROM telemetry_schema_migrations WHERE migration_id = ?`, basalTelemetryMigrationID).Scan(&checksum); err != nil {
		t.Fatal(err)
	}
	if checksum != basalTelemetryChecksum() {
		t.Errorf("ledger checksum %s != binary checksum %s", checksum, basalTelemetryChecksum())
	}
}

// pinnedCollectorBasalTelemetryDDL is the byte-exact DDL from the COLLECTOR
// initializer (services/collector/basal_schema.go basalTelemetryDDL). Core and
// collector are separate main-package modules that cannot import each other,
// so the collector DDL is pinned here for the core-side equivalence test
// (defect fix: TestTrackASchemaEquivalenceCollectorAndCoreInit previously
// invoked the collector initializer for BOTH fixtures, so the core DDL was
// never exercised). This test applies the CORE initializer's DDL and asserts
// byte-identical DDL (same sha256) plus an identical object set.
const pinnedCollectorBasalTelemetryDDL = `
CREATE TABLE IF NOT EXISTS basal_telemetry (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    record_type TEXT NOT NULL CHECK (record_type IN ('event','bucket')),
    source TEXT NOT NULL,
    subject_key TEXT NOT NULL,
    device_key TEXT NOT NULL,
    stream TEXT NOT NULL,
    data_kind TEXT NOT NULL CHECK (data_kind IN ('scheduled','delivered','derived_schedule')),
    identity_key TEXT NOT NULL,
    source_event_id TEXT,
    event_type TEXT NOT NULL,
    ts_utc_ns INTEGER NOT NULL,
    timestamp_utc TEXT NOT NULL,
    raw_timestamp TEXT,
    timezone_name TEXT,
    normalizer_version TEXT NOT NULL,
    valid_until_utc_ns INTEGER,
    rate_u_hr REAL CHECK (rate_u_hr IS NULL OR rate_u_hr >= 0),
    delivered_units REAL CHECK (delivered_units IS NULL OR delivered_units >= 0),
    is_suspension INTEGER CHECK (is_suspension IN (0,1) OR is_suspension IS NULL),
    quality TEXT NOT NULL CHECK (quality IN ('known','missing','invalid','ambiguous_time','stale','partial')),
    coverage_ns INTEGER NOT NULL DEFAULT 0 CHECK (coverage_ns BETWEEN 0 AND 300000000000),
    provenance_json TEXT NOT NULL,
    payload_hash TEXT NOT NULL,
    source_updated_utc_ns INTEGER,
    first_seen_utc_ns INTEGER NOT NULL,
    last_seen_utc_ns INTEGER NOT NULL,
    CHECK (valid_until_utc_ns IS NULL OR valid_until_utc_ns > ts_utc_ns),
    CHECK (record_type != 'bucket' OR ts_utc_ns % 300000000000 = 0),
    CHECK (record_type != 'bucket' OR data_kind != 'scheduled'),
    CHECK (record_type != 'bucket' OR
           (valid_until_utc_ns IS NOT NULL AND valid_until_utc_ns = ts_utc_ns + 300000000000)),
    CHECK (record_type != 'bucket' OR quality != 'known' OR
           (rate_u_hr IS NOT NULL AND coverage_ns = 300000000000)),
    CHECK (quality != 'known' OR rate_u_hr IS NOT NULL OR delivered_units IS NOT NULL),
    CHECK (data_kind = 'delivered' OR (delivered_units IS NULL AND is_suspension IS NULL)),
    UNIQUE (source, subject_key, device_key, stream, record_type, data_kind, identity_key)
);
CREATE INDEX IF NOT EXISTS idx_basal_telemetry_range
    ON basal_telemetry(source, subject_key, device_key, stream, record_type, data_kind, ts_utc_ns);
CREATE INDEX IF NOT EXISTS idx_basal_telemetry_quality
    ON basal_telemetry(record_type, data_kind, quality, ts_utc_ns);

CREATE TABLE IF NOT EXISTS sync_stream_state (
    source TEXT NOT NULL,
    subject_key TEXT NOT NULL,
    device_key TEXT NOT NULL,
    stream TEXT NOT NULL,
    mode TEXT NOT NULL CHECK (mode IN ('live','backfill','reconcile')),
    range_floor_utc_ns INTEGER NOT NULL,
    committed_until_utc_ns INTEGER NOT NULL,
    target_until_utc_ns INTEGER,
    pending_start_utc_ns INTEGER,
    pending_end_utc_ns INTEGER,
    last_attempt_utc_ns INTEGER,
    last_success_utc_ns INTEGER,
    last_error_code TEXT,
    last_error_message TEXT,
    version INTEGER NOT NULL DEFAULT 0,
    PRIMARY KEY (source, subject_key, device_key, stream, mode),
    CHECK (committed_until_utc_ns >= range_floor_utc_ns),
    CHECK ((pending_start_utc_ns IS NULL AND pending_end_utc_ns IS NULL) OR
           (pending_start_utc_ns IS NOT NULL AND pending_end_utc_ns IS NOT NULL AND
            pending_end_utc_ns > pending_start_utc_ns))
);

CREATE TABLE IF NOT EXISTS sync_range_attempts (
    attempt_id TEXT PRIMARY KEY,
    source TEXT NOT NULL,
    subject_key TEXT NOT NULL,
    device_key TEXT NOT NULL,
    stream TEXT NOT NULL,
    mode TEXT NOT NULL CHECK (mode IN ('live','backfill','reconcile')),
    range_start_utc_ns INTEGER NOT NULL,
    range_end_utc_ns INTEGER NOT NULL,
    started_at_utc_ns INTEGER NOT NULL,
    finished_at_utc_ns INTEGER,
    status TEXT NOT NULL CHECK (status IN ('running','succeeded','failed','abandoned')),
    stage TEXT NOT NULL,
    http_status INTEGER,
    page_count INTEGER NOT NULL DEFAULT 0,
    raw_rows INTEGER NOT NULL DEFAULT 0,
    parsed_rows INTEGER NOT NULL DEFAULT 0,
    invalid_rows INTEGER NOT NULL DEFAULT 0,
    inserted_rows INTEGER NOT NULL DEFAULT 0,
    updated_rows INTEGER NOT NULL DEFAULT 0,
    unchanged_rows INTEGER NOT NULL DEFAULT 0,
    explicit_zero_rows INTEGER NOT NULL DEFAULT 0,
    known_buckets INTEGER NOT NULL DEFAULT 0,
    missing_buckets INTEGER NOT NULL DEFAULT 0,
    newest_event_utc_ns INTEGER,
    error_code TEXT,
    error_message TEXT,
    CHECK (range_end_utc_ns > range_start_utc_ns)
);
CREATE INDEX IF NOT EXISTS idx_sync_attempts_stream
    ON sync_range_attempts(source, subject_key, device_key, stream, started_at_utc_ns);
`

// TestTrackACoreSchemaEquivalenceWithCollectorDDL: the CORE initializer
// (services/core/basal_schema.go, genuinely exercised here via
// ApplyBasalTelemetrySchema) must produce the identical Track A object set as
// the pinned collector DDL, and the core DDL must be byte-identical to the
// collector DDL (same sha256) — collector/core DDL equivalence.
func TestTrackACoreSchemaEquivalenceWithCollectorDDL(t *testing.T) {
	coreDB := newTrackACoreTestDB(t)
	// Minimal legacy core-shaped schema (history.go configureDB subset),
	// then the CORE initializer's migration on top.
	if _, err := coreDB.Exec(`CREATE TABLE IF NOT EXISTS basal_rates (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		timestamp DATETIME NOT NULL,
		rate_u_hr REAL NOT NULL DEFAULT 1.0
	)`); err != nil {
		t.Fatal(err)
	}
	if err := ApplyBasalTelemetrySchema(coreDB); err != nil {
		t.Fatalf("core apply: %v", err)
	}

	collectorDB, err := sql.Open("sqlite3", filepath.Join(t.TempDir(), "collector_pinned.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { collectorDB.Close() })
	// Apply the pinned COLLECTOR DDL verbatim as the collector-side fixture.
	// The ledger table is created separately by the initializer
	// (ApplyBasalTelemetrySchema); create it here too so the object sets match.
	if _, err := collectorDB.Exec(`CREATE TABLE IF NOT EXISTS telemetry_schema_migrations (
		migration_id TEXT PRIMARY KEY,
		checksum TEXT NOT NULL,
		applied_at_utc_ns INTEGER NOT NULL
	)`); err != nil {
		t.Fatalf("collector ledger table: %v", err)
	}
	if _, err := collectorDB.Exec(pinnedCollectorBasalTelemetryDDL); err != nil {
		t.Fatalf("collector pinned DDL apply: %v", err)
	}

	// DDL byte-identity (same sha256): collector and core share the exact DDL.
	coreSum := sha256.Sum256([]byte(basalTelemetryDDL))
	pinnedSum := sha256.Sum256([]byte(pinnedCollectorBasalTelemetryDDL))
	if hex.EncodeToString(coreSum[:]) != hex.EncodeToString(pinnedSum[:]) {
		t.Fatalf("core DDL sha256 %s != pinned collector DDL sha256 %s (DDL drifted)",
			hex.EncodeToString(coreSum[:]), hex.EncodeToString(pinnedSum[:]))
	}

	listObjects := func(db *sql.DB) map[string]bool {
		t.Helper()
		rows, err := db.Query(`SELECT name FROM sqlite_master WHERE type IN ('table','index') AND name LIKE '%basal_telemetry%' OR name IN ('telemetry_schema_migrations','sync_stream_state','sync_range_attempts','idx_sync_attempts_stream')`)
		if err != nil {
			t.Fatalf("list: %v", err)
		}
		defer rows.Close()
		out := map[string]bool{}
		for rows.Next() {
			var n string
			_ = rows.Scan(&n)
			out[n] = true
		}
		return out
	}
	coreObjs := listObjects(coreDB)
	collectorObjs := listObjects(collectorDB)
	if len(coreObjs) != len(collectorObjs) {
		t.Fatalf("object sets differ: core=%v collector=%v", coreObjs, collectorObjs)
	}
	for name := range coreObjs {
		if !collectorObjs[name] {
			t.Errorf("object %s missing in collector pinned DDL output", name)
		}
	}
	for _, name := range expectedBasalTelemetryObjects() {
		if !coreObjs[name] {
			t.Errorf("expected Track A object %s missing from core initializer output", name)
		}
	}
}

// seedTelemetryEvent inserts one scheduled event row through direct SQL for
// reader tests (the writer lives in the collector module).
func seedTelemetryEvent(t *testing.T, db *sql.DB, ts time.Time, rate *float64, quality string, validUntil *time.Time) {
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
		 NULL,'basal_rate_change',?,?,NULL,?,'test_v1',?,?,NULL,NULL,?,0,'{}','hash',NULL,?,?)`,
		ts.UTC().UnixNano(),                     // identity_key
		ts.UTC().UnixNano(),                     // ts_utc_ns
		ts.UTC().Format("2006-01-02T15:04:05Z"), // timestamp_utc
		"America/Chicago",                       // timezone_name
		vuArg,                                   // valid_until_utc_ns
		rateArg,                                 // rate_u_hr
		quality,                                 // quality
		ts.UTC().UnixNano(),                     // first_seen
		ts.UTC().UnixNano()); err != nil {       // last_seen
		t.Fatalf("seed event: %v", err)
	}
}

// TestTrackAUnknownRateIsNULLNotZero: the strict reader returns nil (unknown)
// for NULL quality rows and a known 0.0 for explicit suspensions — never conflated.
func TestTrackAUnknownRateIsNULLNotZero(t *testing.T) {
	db := newTrackACoreTestDB(t)
	if err := ApplyBasalTelemetrySchema(db); err != nil {
		t.Fatal(err)
	}
	base := time.Date(2026, 12, 3, 18, 0, 0, 0, time.UTC)

	zero := 0.0
	known := "known"
	seedTelemetryEvent(t, db, base, &zero, known, nil)
	seedTelemetryEvent(t, db, base.Add(10*time.Minute), nil, "missing", nil) // unknown: NULL rate

	samples, err := ReadBasalTelemetryRange(db, base.Add(-5*time.Minute), base.Add(20*time.Minute))
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if len(samples) != 2 {
		t.Fatalf("samples = %d, want 2", len(samples))
	}
	if samples[0].RateUHr == nil || *samples[0].RateUHr != 0.0 {
		t.Errorf("explicit zero read as %v, want 0.0", samples[0].RateUHr)
	}
	if samples[1].RateUHr != nil {
		t.Errorf("unknown read as %v, want nil (never zero)", samples[1].RateUHr)
	}
}

// TestTrackACurrentRateValidityWindow: GetCurrentBasalRateTelemetry returns the
// fresh point inside its window, unknown after expiry (bounded carry), and
// passes known zero through unchanged.
func TestTrackACurrentRateValidityWindow(t *testing.T) {
	db := newTrackACoreTestDB(t)
	if err := ApplyBasalTelemetrySchema(db); err != nil {
		t.Fatal(err)
	}
	base := time.Date(2026, 12, 3, 18, 0, 0, 0, time.UTC)

	zero := 0.0
	seedTelemetryEvent(t, db, base, &zero, "known", nil) // unbounded point -> 15m carry

	// Inside the carry bound: known zero passes through.
	rate, sample, err := GetCurrentBasalRateTelemetry(db, base.Add(10*time.Minute))
	if err != nil {
		t.Fatalf("current rate: %v", err)
	}
	if rate == nil || *rate != 0.0 {
		t.Fatalf("rate = %v, want known 0.0 within carry", rate)
	}
	if sample == nil || sample.DataKind != "scheduled" {
		t.Errorf("sample kind = %+v, want scheduled", sample)
	}

	// Beyond the carry bound: unknown, NOT zero, NOT stale-carry.
	rate, _, err = GetCurrentBasalRateTelemetry(db, base.Add(30*time.Minute))
	if err != nil {
		t.Fatalf("expired lookup: %v", err)
	}
	if rate != nil {
		t.Errorf("expired lookup rate = %v, want nil (unknown != zero)", *rate)
	}
}

// TestTrackAIntegrationBoundedAndWeighted: IntegrateBasalUnits counts only
// supported time; unknown duration is explicit and never zero-filled.
func TestTrackAIntegrationBoundedAndWeighted(t *testing.T) {
	db := newTrackACoreTestDB(t)
	if err := ApplyBasalTelemetrySchema(db); err != nil {
		t.Fatal(err)
	}
	base := time.Date(2026, 12, 3, 18, 0, 0, 0, time.UTC)

	r1 := 1.0
	r0 := 0.0
	seedTelemetryEvent(t, db, base, &r1, "known", nil)
	seedTelemetryEvent(t, db, base.Add(2*time.Minute), &r0, "known", nil)

	agg, err := IntegrateBasalUnits(db, base, base.Add(10*time.Minute))
	if err != nil {
		t.Fatalf("integrate: %v", err)
	}
	// 2 min at 1.0 U/hr then 8 min at 0.0: 2/60 units.
	wantUnits := (2.0 / 60.0)
	aggUnitsRounded := float64(int64(agg.TotalUnits*1e9)) / 1e9
	if aggUnitsRounded < wantUnits-1e-6 || aggUnitsRounded > wantUnits+1e-6 {
		t.Errorf("TotalUnits = %.9f, want %.9f (weighted, zero preserved)", aggUnitsRounded, wantUnits)
	}
	if agg.CoveredNs != int64(10*time.Minute) {
		t.Errorf("CoveredNs = %d, want %d", agg.CoveredNs, int64(10*time.Minute))
	}
	if agg.UnknownNs != 0 {
		t.Errorf("UnknownNs = %d, want 0", agg.UnknownNs)
	}

	// A window with no support at all: everything unknown, zero units.
	agg2, err := IntegrateBasalUnits(db, base.Add(2*time.Hour), base.Add(3*time.Hour))
	if err != nil {
		t.Fatalf("integrate unknown window: %v", err)
	}
	if agg2.TotalUnits != 0 || agg2.UnknownNs != int64(time.Hour) {
		t.Errorf("unsupported window: units=%.4f unknown=%d, want 0/%d (never zero-filled)", agg2.TotalUnits, agg2.UnknownNs, int64(time.Hour))
	}
}

// TestTrackABasalStreamIndependentOfBolusFreshness: with a FRESH bolus but no
// basal telemetry success, the basal stream reports never/stale — a recent bolus
// must not mask it (A5 decoupling).
func TestTrackABasalStreamIndependentOfBolusFreshness(t *testing.T) {
	conn, err := sql.Open("sqlite3", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	conn.SetMaxOpenConns(1)
	configureDB(conn)

	// GetSyncStatus reads the global handle: swap and restore it (not parallel-safe).
	dbMu.Lock()
	oldDB := db
	db = conn
	dbMu.Unlock()
	t.Cleanup(func() {
		dbMu.Lock()
		db = oldDB
		dbMu.Unlock()
	})

	now := time.Date(2026, 11, 29, 20, 0, 0, 0, time.UTC)
	// Fresh bolus, fresh CGM, no basal telemetry at all.
	_, _ = conn.Exec(`INSERT INTO bg_readings (timestamp, value_mgdl, source) VALUES (?, 125, 'cgm')`, now.Add(-5*time.Minute).Format(time.RFC3339))
	_, _ = conn.Exec(`INSERT INTO insulin_doses (timestamp, units, type) VALUES (?, 6.0, 'deliveredBolus')`, now.Add(-2*time.Minute).Format(time.RFC3339))

	resp := GetSyncStatus(now)
	var basalStream *SyncStreamStatus
	for i := range resp.Streams {
		if resp.Streams[i].ID == "glooko_basal" {
			basalStream = &resp.Streams[i]
		}
	}
	if basalStream == nil {
		t.Fatal("glooko_basal stream missing from response")
	}
	// No telemetry recorded: the basal stream reports "never"/unavailable.
	if basalStream.Status != "never" && basalStream.Status != "error" {
		t.Errorf("basal stream status = %s, want never/error (no telemetry)", basalStream.Status)
	}
	// A fresh bolus must NOT mask basal telemetry absence: the basal stream
	// status itself must be visible as never/unavailable even while the
	// pump-bolus stream is ok. Per A5, a "never" telemetry stream does not by
	// itself alert (it's visible in the stream payload), but it can never be
	// reported as "ok"/synced either.
	if basalStream.Status == "ok" {
		t.Error("basal stream reported ok with zero telemetry — bolus freshness masked basal absence")
	}
	// The bolus stream itself is healthy — decoupled, not masked.
	var pump *SyncStreamStatus
	for i := range resp.Streams {
		if resp.Streams[i].ID == "glooko_pump" {
			pump = &resp.Streams[i]
		}
	}
	if pump == nil || pump.Status != "ok" {
		t.Errorf("pump bolus stream = %+v, want ok (independent)", pump)
	}
}

// TestTrackABasalCoverageCounting: distinct fully-known derived buckets per UTC
// day are counted out of 288; duplicates and non-known qualities cannot inflate.
func TestTrackABasalCoverageCounting(t *testing.T) {
	conn, err := sql.Open("sqlite3", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	conn.SetMaxOpenConns(1)
	configureDB(conn)

	now := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	dayStart := now.UTC().Truncate(24 * time.Hour)

	// A recorded successful sync so DataKind reflects the active derivation.
	if _, err := conn.Exec(`INSERT INTO sync_stream_state
		(source, subject_key, device_key, stream, mode, range_floor_utc_ns, committed_until_utc_ns,
		 last_attempt_utc_ns, last_success_utc_ns, version)
		VALUES ('glooko','acct','urn:glooko:device:unknown:acct','scheduledBasal','live',?,?,?,?,?)`,
		now.Add(-24*time.Hour).UTC().UnixNano(), now.Add(-10*time.Minute).UTC().UnixNano(),
		now.Add(-10*time.Minute).UTC().UnixNano(), now.Add(-10*time.Minute).UTC().UnixNano(), 1); err != nil {
		t.Fatalf("seed stream state: %v", err)
	}

	insertBucket := func(offset time.Duration, rate *float64, quality string) {
		t.Helper()
		var rateArg interface{}
		if rate != nil {
			rateArg = *rate
		}
		ts := dayStart.Add(offset)
		coverage := int64(0)
		if quality == "known" {
			coverage = int64(BasalBucketNs) // fully-known buckets carry full coverage
		}
		if _, err := conn.Exec(`INSERT INTO basal_telemetry
			(record_type, source, subject_key, device_key, stream, data_kind, identity_key,
			 source_event_id, event_type, ts_utc_ns, timestamp_utc, raw_timestamp, timezone_name,
			 normalizer_version, valid_until_utc_ns, rate_u_hr, delivered_units, is_suspension,
			 quality, coverage_ns, provenance_json, payload_hash, source_updated_utc_ns,
			 first_seen_utc_ns, last_seen_utc_ns)
			VALUES ('bucket','glooko','acct','urn:glooko:device:unknown:acct','scheduledBasal','derived_schedule',?,
			 NULL,'derived_bucket',?,?,NULL,'UTC','test_v1',?,?,NULL,NULL,?,?, '{}','hash',NULL,1,1)`,
			ts.UTC().UnixNano(),                     // identity_key (bucket start)
			ts.UTC().UnixNano(),                     // ts_utc_ns
			ts.UTC().Format("2006-01-02T15:04:05Z"), // timestamp_utc
			ts.Add(5*time.Minute).UTC().UnixNano(),  // valid_until_utc_ns
			rateArg,                                 // rate_u_hr
			quality,                                 // quality
			coverage); err != nil {                  // coverage_ns
			t.Fatalf("insert bucket: %v", err)
		}
	}
	one := 1.0
	zero := 0.0
	insertBucket(0, &one, "known")
	insertBucket(5*time.Minute, &zero, "known")  // known zero bucket counts as known
	insertBucket(10*time.Minute, nil, "partial") // partial does not count
	insertBucket(15*time.Minute, &one, "known")

	stream := buildBasalTelemetryStreamStatus(conn, now)
	if stream.DailyBucketsKnown != 3 {
		t.Errorf("DailyBucketsKnown = %d, want 3 (only fully-known buckets)", stream.DailyBucketsKnown)
	}
	if stream.DailyBucketsNominal != 288 {
		t.Errorf("DailyBucketsNominal = %d, want 288", stream.DailyBucketsNominal)
	}
	if stream.DataKind != "derived_schedule" {
		t.Errorf("DataKind = %s, want derived_schedule", stream.DataKind)
	}
}

// --- Sync-health state model: legacy scheduled-only + state matrix ----------

// seedBasalStreamStateRow inserts one scheduledBasal stream-state row with
// optional attempt/success timestamps (nil = NULL). The committed cursor tracks
// the success time when present so the live lag stays small.
func seedBasalStreamStateRow(t *testing.T, db *sql.DB, floor time.Time, attempt, success *time.Time) {
	t.Helper()
	var a, s interface{}
	if attempt != nil {
		a = attempt.UTC().UnixNano()
	}
	if success != nil {
		s = success.UTC().UnixNano()
	}
	committed := floor
	if success != nil {
		committed = *success
	}
	if _, err := db.Exec(`INSERT INTO sync_stream_state
		(source, subject_key, device_key, stream, mode, range_floor_utc_ns, committed_until_utc_ns,
		 last_attempt_utc_ns, last_success_utc_ns, version)
		VALUES ('glooko','acct','urn:glooko:device:unknown:acct','scheduledBasal','live',?,?,?,?,1)`,
		floor.UTC().UnixNano(), committed.UTC().UnixNano(), a, s); err != nil {
		t.Fatalf("seed basal stream state: %v", err)
	}
}

// TestBasalLegacyScheduledRowsDisplayScheduledOnly: three legacy basal_rates
// rows with NO telemetry success display the exact scheduled-only wording
// (programmed schedule exists, delivery unverified) — never a bare "Never" —
// while the compat Status stays "never" and delivery is never claimed.
func TestBasalLegacyScheduledRowsDisplayScheduledOnly(t *testing.T) {
	conn, err := sql.Open("sqlite3", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	conn.SetMaxOpenConns(1)
	configureDB(conn)

	now := time.Date(2026, 12, 3, 18, 0, 0, 0, time.UTC)
	// Three legacy programmed-schedule rows, no telemetry anywhere.
	for i := 1; i <= 3; i++ {
		if _, err := conn.Exec(`INSERT INTO basal_rates (timestamp, rate_u_hr) VALUES (?, 1.1)`,
			now.Add(-time.Duration(i)*time.Hour).UTC().Format("2006-01-02 15:04:05")); err != nil {
			t.Fatal(err)
		}
	}

	stream := buildBasalTelemetryStreamStatus(conn, now)
	if stream.State != "scheduled_only" {
		t.Errorf("State = %q, want scheduled_only (legacy rows, no telemetry success)", stream.State)
	}
	if stream.CollectionState != "disabled" {
		t.Errorf("CollectionState = %q, want disabled (no attempts recorded)", stream.CollectionState)
	}
	if !stream.HasLegacyScheduled {
		t.Error("HasLegacyScheduled = false, want true (3 legacy basal_rates rows)")
	}
	if stream.DeliveryVerified {
		t.Error("DeliveryVerified = true, want false (scheduled is never delivered insulin)")
	}
	// Exact display wording, pinned literally so wording drift fails here.
	if stream.AgeLabel != "Scheduled only — delivery unverified" {
		t.Errorf("AgeLabel = %q, want exact scheduled-only wording", stream.AgeLabel)
	}
	if stream.Detail != "Scheduled only — delivery unverified" {
		t.Errorf("Detail = %q, want exact scheduled-only wording", stream.Detail)
	}
	// Compat: no telemetry success ever recorded, so the legacy enum says never.
	if stream.Status != "never" {
		t.Errorf("Status = %q, want never (compat field; no telemetry success)", stream.Status)
	}
}

// TestBasalTelemetryStateMatrix: the four machine states are distinct —
// disabled (never attempted), attempted_failed (attempts, no success),
// successful_empty (success, no records), successful_with_events (success
// with records) — and none of them claims delivered basal.
func TestBasalTelemetryStateMatrix(t *testing.T) {
	now := time.Date(2026, 12, 3, 18, 0, 0, 0, time.UTC)
	floor := now.Add(-2 * time.Hour)

	stateFor := func(seed func(db *sql.DB)) SyncStreamStatus {
		t.Helper()
		db := newTrackACoreTestDB(t)
		if err := ApplyBasalTelemetrySchema(db); err != nil {
			t.Fatalf("apply: %v", err)
		}
		seed(db)
		return buildBasalTelemetryStreamStatus(db, now)
	}

	// disabled: feature off / never attempted (no state rows, no records).
	s := stateFor(func(*sql.DB) {})
	if s.State != "disabled" || s.CollectionState != "disabled" {
		t.Errorf("disabled: State=%q CollectionState=%q, want disabled/disabled", s.State, s.CollectionState)
	}
	if s.HasLegacyScheduled || s.DeliveryVerified {
		t.Errorf("disabled: HasLegacyScheduled=%v DeliveryVerified=%v, want false/false", s.HasLegacyScheduled, s.DeliveryVerified)
	}
	if s.AgeLabel != "Never" {
		t.Errorf("disabled: AgeLabel=%q, want Never (no legacy rows to show)", s.AgeLabel)
	}

	// attempted_failed: attempts recorded, no success ever.
	attempt := now.Add(-10 * time.Minute)
	s = stateFor(func(db *sql.DB) { seedBasalStreamStateRow(t, db, floor, &attempt, nil) })
	if s.State != "attempted_failed" || s.CollectionState != "attempted_failed" {
		t.Errorf("attempted_failed: State=%q CollectionState=%q, want attempted_failed/attempted_failed", s.State, s.CollectionState)
	}
	if s.Status != "never" {
		t.Errorf("attempted_failed: Status=%q, want never (no success recorded)", s.Status)
	}

	// successful_empty: success recorded, zero telemetry records.
	success := now.Add(-10 * time.Minute)
	s = stateFor(func(db *sql.DB) { seedBasalStreamStateRow(t, db, floor, &success, &success) })
	if s.State != "successful_empty" || s.CollectionState != "successful_empty" {
		t.Errorf("successful_empty: State=%q CollectionState=%q, want successful_empty/successful_empty", s.State, s.CollectionState)
	}
	if s.DataKind != "derived_schedule" {
		t.Errorf("successful_empty: DataKind=%q, want derived_schedule", s.DataKind)
	}

	// successful_with_events: success plus a stored scheduled event.
	one := 1.1
	s = stateFor(func(db *sql.DB) {
		seedBasalStreamStateRow(t, db, floor, &success, &success)
		seedTelemetryEvent(t, db, now.Add(-1*time.Hour), &one, "known", nil)
	})
	if s.State != "successful_with_events" || s.CollectionState != "successful_with_events" {
		t.Errorf("successful_with_events: State=%q CollectionState=%q, want successful_with_events/successful_with_events", s.State, s.CollectionState)
	}
	if s.DeliveryVerified {
		t.Error("successful_with_events: DeliveryVerified=true; schedule-derived coverage never verifies delivery")
	}
}
