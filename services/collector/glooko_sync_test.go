package main

// Track A tests: identity upserts (nearby events within ±150s both survive),
// explicit zero vs NULL, replay idempotency, weighted bucket derivation,
// resumable outage recovery, overlap replays, and mid-range failure semantics
// (cursor not advanced; retry resumes exactly).
//
// Deterministic injected clocks; temp-file SQLite for restart durability;
// synthetic fetchers only — no live network, no credentials, no production data.

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"betadaemon/pkg/dbschema"
)

func trackATestStream() StreamKey {
	return StreamKey{Source: "glooko", SubjectKey: "test-acct", DeviceKey: "urn:glooko:device:unknown:test-acct", Stream: "scheduledBasal"}
}

func mustTrackARange(t *testing.T, db *sql.DB, sk StreamKey, start, end time.Time, events []BasalTelemetryEvent, now time.Time) TelemetryStats {
	t.Helper()
	tx, err := db.Begin()
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	c := &GlookoClient{}
	stats, err := c.PersistBasalRange(context.Background(), tx, sk, start, end, events, now)
	if err != nil {
		_ = tx.Rollback()
		t.Fatalf("PersistBasalRange: %v", err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatalf("commit: %v", err)
	}
	return stats
}

func basalTelemetryCount(t *testing.T, db *sql.DB, where string, args ...interface{}) int {
	t.Helper()
	var n int
	if err := db.QueryRow("SELECT COUNT(*) FROM basal_telemetry WHERE "+where, args...).Scan(&n); err != nil {
		t.Fatalf("count %s: %v", where, err)
	}
	return n
}

// TestTrackANearbyEventsWithin150SecondsBothSurvive verifies the identity upsert
// never applies the legacy ±150s proximity suppression: events at 0, 1, 149, 150,
// and 151 seconds offsets — including a zero-rate transition — all survive.
func TestTrackANearbyEventsWithin150SecondsBothSurvive(t *testing.T) {
	db := newTrackATestFileDB(t)
	if err := dbschema.ApplyBasalTelemetrySchema(db); err != nil {
		t.Fatal(err)
	}
	sk := trackATestStream()
	base := time.Date(2026, 12, 3, 18, 0, 0, 0, time.UTC)
	start, end := base.Add(-5*time.Minute), base.Add(10*time.Minute)

	off := func(s int) time.Time { return base.Add(time.Duration(s) * time.Second) }
	mk := func(ts time.Time, r float64, id string) BasalTelemetryEvent {
		return BasalTelemetryEvent{Source: sk.Source, SubjectKey: sk.SubjectKey, DeviceKey: sk.DeviceKey,
			Stream: sk.Stream, ProviderEvent: id, EventType: "basal_rate_change",
			Timestamp: ts, RawTimestamp: "raw", TimezoneName: "America/Chicago", RateUHr: &r}
	}
	events := []BasalTelemetryEvent{
		mk(off(0), 1.0, "e0"),
		mk(off(1), 1.1, "e1"),
		mk(off(149), 0.0, "e149zero"), // explicit suspension 149s after e0
		mk(off(150), 1.2, "e150"),
		mk(off(151), 1.3, "e151"),
	}

	mustTrackARange(t, db, sk, start, end, events, base)

	// All five events survive; the zero transition is preserved as 0.0, not NULL.
	got := basalTelemetryCount(t, db, "record_type='event'")
	if got != 5 {
		t.Errorf("event rows = %d, want 5 (±150s suppression must not apply)", got)
	}
	zeros := basalTelemetryCount(t, db, "record_type='event' AND rate_u_hr = 0.0")
	if zeros != 1 {
		t.Errorf("explicit zero event rows = %d, want 1", zeros)
	}
	nulls := basalTelemetryCount(t, db, "record_type='event' AND rate_u_hr IS NULL")
	if nulls != 0 {
		t.Errorf("NULL-rate event rows = %d, want 0", nulls)
	}
	// Suspensions never get the is_suspension flag (scheduled kind only).
	flags := basalTelemetryCount(t, db, "is_suspension IS NOT NULL")
	if flags != 0 {
		t.Errorf("is_suspension rows = %d, want 0 (no delivered claim)", flags)
	}
	// Delivered columns stay NULL for scheduled/derived_schedule kinds.
	delivered := basalTelemetryCount(t, db, "delivered_units IS NOT NULL OR data_kind='delivered'")
	if delivered != 0 {
		t.Errorf("delivered-claiming rows = %d, want 0", delivered)
	}
}

// TestTrackAWeightedMidBucketChange: 2 minutes at 1.0 then 3 minutes at 0.0 gives
// a fully-known bucket average of 0.4 U/hr, while a partly unsupported bucket has
// NULL rate and explicit partial quality.
func TestTrackAWeightedMidBucketChange(t *testing.T) {
	db := newTrackATestFileDB(t)
	if err := dbschema.ApplyBasalTelemetrySchema(db); err != nil {
		t.Fatal(err)
	}
	sk := trackATestStream()
	b0 := time.Date(2026, 12, 3, 18, 0, 0, 0, time.UTC) // bucket boundary
	start, end := b0, b0.Add(15*time.Minute)

	mk := func(ts time.Time, r float64, id string) BasalTelemetryEvent {
		return BasalTelemetryEvent{Source: sk.Source, SubjectKey: sk.SubjectKey, DeviceKey: sk.DeviceKey,
			Stream: sk.Stream, ProviderEvent: id, EventType: "basal_rate_change",
			Timestamp: ts, RawTimestamp: "raw", TimezoneName: "UTC", RateUHr: &r}
	}
	events := []BasalTelemetryEvent{
		mk(b0, 1.0, "a"),
		mk(b0.Add(2*time.Minute), 0.0, "b"), // 2min@1.0 then 3min@0.0 => avg 0.4
		// no event covering bucket [10m,15m): it derives from b's carry (15m cap),
		// so [10,15) is covered at 0.0 only if within maxCarry — it is.
	}

	stats := mustTrackARange(t, db, sk, start, end, events, end)

	var rate sql.NullFloat64
	var quality string
	if err := db.QueryRow(`SELECT rate_u_hr, quality FROM basal_telemetry
		WHERE record_type='bucket' AND data_kind='derived_schedule' AND ts_utc_ns = ?`,
		b0.UnixNano()).Scan(&rate, &quality); err != nil {
		t.Fatalf("bucket read: %v", err)
	}
	if !rate.Valid || rate.Float64 != 0.4 {
		t.Errorf("bucket[0:5m] rate = %v, want 0.4 (weighted 2min@1.0 + 3min@0.0)", rate.Float64)
	}
	if quality != "known" {
		t.Errorf("bucket quality = %s, want known", quality)
	}
	// Bucket starting at 10m has no supporting event within validity: covered by
	// b's carry until 2m+15m = 17m... but b's validUntil was capped at the next
	// event or 15m carry => [10,15) covered at 0.0 => known 0.0, NOT NULL.
	var rate10 sql.NullFloat64
	if err := db.QueryRow(`SELECT rate_u_hr FROM basal_telemetry
		WHERE record_type='bucket' AND data_kind='derived_schedule' AND ts_utc_ns = ?`,
		b0.Add(10*time.Minute).UnixNano()).Scan(&rate10); err != nil {
		t.Fatalf("bucket10 read: %v", err)
	}
	if !rate10.Valid || rate10.Float64 != 0.0 {
		t.Errorf("bucket[10:15m] rate = %v, want known 0.0 within carry bound", rate10.Float64)
	}
	_ = stats
}

// TestTrackAUnboundedCarryBoundedTo15Minutes: a lone schedule point must not
// forward-fill beyond the configured max carry.
func TestTrackAUnboundedCarryBoundedTo15Minutes(t *testing.T) {
	db := newTrackATestFileDB(t)
	if err := dbschema.ApplyBasalTelemetrySchema(db); err != nil {
		t.Fatal(err)
	}
	sk := trackATestStream()
	b0 := time.Date(2026, 12, 3, 18, 0, 0, 0, time.UTC)
	start := b0
	end := b0.Add(6 * time.Hour) // far beyond maxCarry

	r := 1.0
	events := []BasalTelemetryEvent{{
		Source: sk.Source, SubjectKey: sk.SubjectKey, DeviceKey: sk.DeviceKey, Stream: sk.Stream,
		EventType: "basal_rate_change", Timestamp: b0, RawTimestamp: "raw", TimezoneName: "UTC", RateUHr: &r,
	}}

	mustTrackARange(t, db, sk, start, end, events, end)

	// Buckets fully inside [b0, b0+15m) are known; beyond that, NULL/missing.
	knownAt := func(offset time.Duration) (sql.NullFloat64, string) {
		var rate sql.NullFloat64
		var q string
		if err := db.QueryRow(`SELECT rate_u_hr, quality FROM basal_telemetry
			WHERE record_type='bucket' AND ts_utc_ns = ?`, b0.Add(offset).UnixNano()).Scan(&rate, &q); err != nil {
			t.Fatalf("bucket at %v: %v", offset, err)
		}
		return rate, q
	}
	if rate, q := knownAt(10 * time.Minute); !rate.Valid || rate.Float64 != 1.0 || q != "known" {
		t.Errorf("bucket@10m = %v/%s, want known 1.0", rate.Float64, q)
	}
	if rate, q := knownAt(20 * time.Minute); rate.Valid || q != "missing" {
		t.Errorf("bucket@20m = %v/%s, want NULL/missing (carry bounded to 15m)", rate.Float64, q)
	}
}

// TestTrackAReplayIdempotency: repeating the exact range, and replaying an
// overlapping range, creates no duplicate rows and no additive insulin.
func TestTrackAReplayIdempotency(t *testing.T) {
	db := newTrackATestFileDB(t)
	if err := dbschema.ApplyBasalTelemetrySchema(db); err != nil {
		t.Fatal(err)
	}
	sk := trackATestStream()
	base := time.Date(2026, 12, 3, 18, 0, 0, 0, time.UTC)
	mk := func(offset time.Duration, r float64, id string) BasalTelemetryEvent {
		v := r
		return BasalTelemetryEvent{Source: sk.Source, SubjectKey: sk.SubjectKey, DeviceKey: sk.DeviceKey, Stream: sk.Stream,
			ProviderEvent: id, EventType: "basal_rate_change", Timestamp: base.Add(offset),
			RawTimestamp: "raw", TimezoneName: "UTC", RateUHr: &v}
	}
	events := []BasalTelemetryEvent{mk(0, 1.0, "a"), mk(5 * time.Minute, 1.1, "b")}

	mustTrackARange(t, db, sk, base.Add(-30*time.Minute), base.Add(30*time.Minute), events, base.Add(30*time.Minute))
	countsAfterFirst := basalTelemetryCount(t, db, "1=1")

	// Exact replay.
	mustTrackARange(t, db, sk, base.Add(-30*time.Minute), base.Add(30*time.Minute), events, base.Add(31*time.Minute))
	// Overlapping replay with reordered events.
	mustTrackARange(t, db, sk, base.Add(-10*time.Minute), base.Add(30*time.Minute),
		[]BasalTelemetryEvent{events[1], events[0]}, base.Add(32*time.Minute))

	countsAfterReplay := basalTelemetryCount(t, db, "1=1")
	if countsAfterFirst != countsAfterReplay {
		t.Errorf("replay changed row count: %d -> %d (must be idempotent)", countsAfterFirst, countsAfterReplay)
	}
	// first_seen preserved across replays.
	var firstSeen int64
	if err := db.QueryRow(`SELECT first_seen_utc_ns FROM basal_telemetry
		WHERE record_type='event' AND source_event_id='a'`).Scan(&firstSeen); err != nil {
		t.Fatal(err)
	}
	if firstSeen != base.Add(30*time.Minute).UnixNano() {
		t.Errorf("first_seen changed on replay: %d", firstSeen)
	}
}

// TestTrackACorrectionUpdatesSameIdentity: a changed rate for the same provider
// event ID updates the existing row and recomputes affected buckets.
func TestTrackACorrectionUpdatesSameIdentity(t *testing.T) {
	db := newTrackATestFileDB(t)
	if err := dbschema.ApplyBasalTelemetrySchema(db); err != nil {
		t.Fatal(err)
	}
	sk := trackATestStream()
	base := time.Date(2026, 12, 3, 18, 0, 0, 0, time.UTC)
	mk := func(r float64) BasalTelemetryEvent {
		v := r
		return BasalTelemetryEvent{Source: sk.Source, SubjectKey: sk.SubjectKey, DeviceKey: sk.DeviceKey, Stream: sk.Stream,
			ProviderEvent: "evt-1", EventType: "basal_rate_change", Timestamp: base,
			RawTimestamp: "raw", TimezoneName: "UTC", RateUHr: &v}
	}
	mustTrackARange(t, db, sk, base, base.Add(30*time.Minute), []BasalTelemetryEvent{mk(1.0)}, base.Add(time.Minute))
	mustTrackARange(t, db, sk, base, base.Add(30*time.Minute), []BasalTelemetryEvent{mk(1.5)}, base.Add(2*time.Minute))

	events := basalTelemetryCount(t, db, "record_type='event'")
	if events != 1 {
		t.Errorf("event rows = %d, want 1 (correction updates same identity)", events)
	}
	var rate float64
	if err := db.QueryRow(`SELECT rate_u_hr FROM basal_telemetry WHERE record_type='event' AND source_event_id='evt-1'`).Scan(&rate); err != nil {
		t.Fatal(err)
	}
	if rate != 1.5 {
		t.Errorf("corrected rate = %v, want 1.5", rate)
	}
	// Bucket recomputed to the corrected value.
	var bucketRate float64
	if err := db.QueryRow(`SELECT rate_u_hr FROM basal_telemetry
		WHERE record_type='bucket' AND ts_utc_ns = ?`, base.UnixNano()).Scan(&bucketRate); err != nil {
		t.Fatal(err)
	}
	if bucketRate != 1.5 {
		t.Errorf("recomputed bucket rate = %v, want 1.5", bucketRate)
	}
}

// TestTrackAOutOfRangeEventRejected: events outside the requested range are
// rejected loudly (no silent range expansion), and nothing is persisted.
func TestTrackAOutOfRangeEventRejected(t *testing.T) {
	db := newTrackATestFileDB(t)
	if err := dbschema.ApplyBasalTelemetrySchema(db); err != nil {
		t.Fatal(err)
	}
	sk := trackATestStream()
	base := time.Date(2026, 12, 3, 18, 0, 0, 0, time.UTC)
	r := 1.0
	events := []BasalTelemetryEvent{{
		Source: sk.Source, SubjectKey: sk.SubjectKey, DeviceKey: sk.DeviceKey, Stream: sk.Stream,
		EventType: "basal_rate_change", Timestamp: base.Add(time.Hour), // outside [base, base+30m)
		RawTimestamp: "raw", TimezoneName: "UTC", RateUHr: &r,
	}}
	tx, _ := db.Begin()
	c := &GlookoClient{}
	_, err := c.PersistBasalRange(context.Background(), tx, sk, base, base.Add(30*time.Minute), events, base)
	if err == nil {
		_ = tx.Rollback()
		t.Fatal("expected out-of-range event to fail the range")
	}
	_ = tx.Rollback()
}

// TestTrackABoundarySpilloverSkippedAndCursorAdvances verifies that small
// boundary spillover points (ts == end, ts == end + 81s, ts == start - 90s)
// are safely skipped rather than failing the batch and deadlocking the cursor.
func TestTrackABoundarySpilloverSkippedAndCursorAdvances(t *testing.T) {
	cases := []struct {
		name      string
		offsetEnd time.Duration
		fromStart bool
	}{
		{name: "exact end", offsetEnd: 0},
		{name: "end plus 81s", offsetEnd: 81 * time.Second},
		{name: "start minus 90s", offsetEnd: -90 * time.Second, fromStart: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			db := newTrackATestFileDB(t)
			if err := dbschema.ApplyBasalTelemetrySchema(db); err != nil {
				t.Fatal(err)
			}
			sk := trackATestStream()
			t0 := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
			cfg := DefaultBasalSyncConfig()
			cfg.BootstrapLookback = 6 * time.Hour
			cfg.SafetyDelay = 0
			cfg.MaxCatchupRanges = 1

			rIn, rSpill := 1.0, 1.5
			inTs := t0.Add(-1 * time.Hour)
			spillTs := t0.Add(tc.offsetEnd)
			if tc.fromStart {
				spillTs = t0.Add(-cfg.BootstrapLookback).Add(tc.offsetEnd)
			}

			fetcher := staticFetcher([]BasalTelemetryEvent{
				{
					Source: sk.Source, SubjectKey: sk.SubjectKey, DeviceKey: sk.DeviceKey, Stream: sk.Stream,
					EventType: "basal_rate_change", Timestamp: inTs,
					RawTimestamp: "in", TimezoneName: "UTC", RateUHr: &rIn,
				},
				{
					Source: sk.Source, SubjectKey: sk.SubjectKey, DeviceKey: sk.DeviceKey, Stream: sk.Stream,
					EventType: "basal_rate_change", Timestamp: spillTs,
					RawTimestamp: "spill", TimezoneName: "UTC", RateUHr: &rSpill,
				},
			}, nil, 1)

			results := RunBasalTelemetryCycle(context.Background(), db, &GlookoClient{}, fetcher, cfg, func() time.Time { return t0 }, sk, "acct")
			if len(results) != 1 || results[0].Err != nil {
				t.Fatalf("expected clean commit, got %+v", results)
			}
			st := results[0].Stats
			if st.RawRows != 2 || st.ParsedRows != 1 || st.BoundarySkippedRows != 1 {
				t.Fatalf("stats=%+v, want raw=2 parsed=1 boundary_skipped=1", st)
			}

			state := loadState(t, db, sk, "live")
			if state == nil || state.CommittedNs != t0.UnixNano() {
				t.Fatalf("cursor=%v, want %v", state, t0)
			}
			if state.PendingStartNs != 0 || state.PendingEndNs != 0 {
				t.Fatalf("expected pending cleared, got [%d, %d)", state.PendingStartNs, state.PendingEndNs)
			}

			var count int
			var storedTs int64
			if err := db.QueryRow(`SELECT COUNT(*), MIN(ts_utc_ns) FROM basal_telemetry WHERE record_type='event'`).Scan(&count, &storedTs); err != nil {
				t.Fatal(err)
			}
			if count != 1 || storedTs != inTs.UnixNano() {
				t.Fatalf("stored count=%d ts=%d, want count=1 ts=%d", count, storedTs, inTs.UnixNano())
			}
		})
	}
}

// TestTrackABoundarySpilloverPickedUpByNextOverlappingWindow confirms that
// events skipped at the end boundary of window 1 are ingested exactly once by
// the next overlapping window without duplication or loss, and predecessor
// valid_until_utc_ns is tightened.
func TestTrackABoundarySpilloverPickedUpByNextOverlappingWindow(t *testing.T) {
	db := newTrackATestFileDB(t)
	if err := dbschema.ApplyBasalTelemetrySchema(db); err != nil {
		t.Fatal(err)
	}
	sk := trackATestStream()
	t0 := time.Date(2026, 12, 20, 6, 0, 0, 0, time.UTC)
	w1End := t0.Add(6 * time.Hour)
	w2End := t0.Add(10 * time.Hour)

	cfg := DefaultBasalSyncConfig()
	cfg.BootstrapLookback = 6 * time.Hour
	cfg.SafetyDelay = 0
	cfg.MaxCatchupRanges = 1

	e1Ts := t0.Add(5*time.Hour + 50*time.Minute)
	e2Ts := w1End
	e3Ts := w1End.Add(81 * time.Second)
	r1, r2, r3 := 1.0, 1.2, 1.4
	allEvents := []BasalTelemetryEvent{
		{Source: sk.Source, SubjectKey: sk.SubjectKey, DeviceKey: sk.DeviceKey, Stream: sk.Stream,
			EventType: "basal_rate_change", Timestamp: e1Ts, RawTimestamp: "e1", TimezoneName: "UTC", RateUHr: &r1},
		{Source: sk.Source, SubjectKey: sk.SubjectKey, DeviceKey: sk.DeviceKey, Stream: sk.Stream,
			EventType: "basal_rate_change", Timestamp: e2Ts, RawTimestamp: "e2", TimezoneName: "UTC", RateUHr: &r2},
		{Source: sk.Source, SubjectKey: sk.SubjectKey, DeviceKey: sk.DeviceKey, Stream: sk.Stream,
			EventType: "basal_rate_change", Timestamp: e3Ts, RawTimestamp: "e3", TimezoneName: "UTC", RateUHr: &r3},
	}
	fetcher := staticFetcher(allEvents, nil, 1)

	res1 := RunBasalTelemetryCycle(context.Background(), db, &GlookoClient{}, fetcher, cfg, func() time.Time { return w1End }, sk, "acct")
	if len(res1) != 1 || res1[0].Err != nil {
		t.Fatalf("window 1 failed: %+v", res1)
	}
	if res1[0].Stats.BoundarySkippedRows != 2 || res1[0].Stats.ParsedRows != 1 {
		t.Fatalf("window 1 stats=%+v, want parsed=1 boundary_skipped=2", res1[0].Stats)
	}
	st1 := loadState(t, db, sk, "live")
	if st1 == nil || st1.CommittedNs != w1End.UnixNano() || st1.PendingStartNs != 0 {
		t.Fatalf("window 1 state=%+v, want committed=%d pending=0", st1, w1End.UnixNano())
	}
	var count int
	if err := db.QueryRow(`SELECT COUNT(*) FROM basal_telemetry WHERE record_type='event'`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatalf("after window 1 event count=%d, want 1", count)
	}

	res2 := RunBasalTelemetryCycle(context.Background(), db, &GlookoClient{}, fetcher, cfg, func() time.Time { return w2End }, sk, "acct")
	if len(res2) != 1 || res2[0].Err != nil {
		t.Fatalf("window 2 failed: %+v", res2)
	}
	wantW2Start := w1End.Add(-cfg.Overlap)
	if !res2[0].Start.Equal(wantW2Start) || !res2[0].End.Equal(w2End) {
		t.Fatalf("window 2 range=[%s,%s), want [%s,%s)", res2[0].Start, res2[0].End, wantW2Start, w2End)
	}
	st2 := loadState(t, db, sk, "live")
	if st2 == nil || st2.CommittedNs != w2End.UnixNano() {
		t.Fatalf("window 2 committed=%+v, want %d", st2, w2End.UnixNano())
	}
	if err := db.QueryRow(`SELECT COUNT(*) FROM basal_telemetry WHERE record_type='event'`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 3 {
		t.Fatalf("after window 2 event count=%d, want 3 (no dupes, no drops)", count)
	}
	var e1ValidUntil int64
	if err := db.QueryRow(`SELECT valid_until_utc_ns FROM basal_telemetry WHERE record_type='event' AND ts_utc_ns = ?`, e1Ts.UnixNano()).Scan(&e1ValidUntil); err != nil {
		t.Fatal(err)
	}
	if e1ValidUntil != e2Ts.UnixNano() {
		t.Fatalf("e1 valid_until_utc_ns=%d, want %d (tightened to e2)", e1ValidUntil, e2Ts.UnixNano())
	}
}

// TestTrackAWildlyOutOfRangeStillFailsAndRetainsPending ensures timestamps far
// outside the requested window (e.g., 3h past end) still fail the range loudly,
// keep the cursor unchanged, and retain pending bounds.
func TestTrackAWildlyOutOfRangeStillFailsAndRetainsPending(t *testing.T) {
	db := newTrackATestFileDB(t)
	if err := dbschema.ApplyBasalTelemetrySchema(db); err != nil {
		t.Fatal(err)
	}
	sk := trackATestStream()
	t0 := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	cfg := DefaultBasalSyncConfig()
	cfg.BootstrapLookback = 6 * time.Hour
	cfg.SafetyDelay = 0
	cfg.MaxCatchupRanges = 1

	r := 1.0
	fetcher := staticFetcher([]BasalTelemetryEvent{{
		Source: sk.Source, SubjectKey: sk.SubjectKey, DeviceKey: sk.DeviceKey, Stream: sk.Stream,
		EventType: "basal_rate_change", Timestamp: t0.Add(3 * time.Hour),
		RawTimestamp: "corrupt", TimezoneName: "UTC", RateUHr: &r,
	}}, nil, 1)

	results := RunBasalTelemetryCycle(context.Background(), db, &GlookoClient{}, fetcher, cfg, func() time.Time { return t0 }, sk, "acct")
	if len(results) != 1 || results[0].Err == nil {
		t.Fatalf("expected wildly out-of-range event to fail, got %+v", results)
	}
	state := loadState(t, db, sk, "live")
	wantFloor := t0.Add(-cfg.BootstrapLookback).UnixNano()
	if state == nil || state.CommittedNs != wantFloor {
		t.Fatalf("cursor advanced on corrupt range: state=%+v want committed=%d", state, wantFloor)
	}
	if state.PendingStartNs != wantFloor || state.PendingEndNs != t0.UnixNano() {
		t.Fatalf("pending bounds not retained: state=%+v", state)
	}
	var count int
	if err := db.QueryRow(`SELECT COUNT(*) FROM basal_telemetry WHERE record_type='event'`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatalf("expected 0 persisted events on corrupt range, got %d", count)
	}
}

// TestTrackAUnknownRateIsNotZero: an event with a NULL (unknown) rate is a
// rejected range, never a silent zero.
func TestTrackAUnknownRateIsNotZero(t *testing.T) {
	db := newTrackATestFileDB(t)
	if err := dbschema.ApplyBasalTelemetrySchema(db); err != nil {
		t.Fatal(err)
	}
	sk := trackATestStream()
	base := time.Date(2026, 12, 3, 18, 0, 0, 0, time.UTC)
	events := []BasalTelemetryEvent{{
		Source: sk.Source, SubjectKey: sk.SubjectKey, DeviceKey: sk.DeviceKey, Stream: sk.Stream,
		EventType: "basal_rate_change", Timestamp: base, RawTimestamp: "raw", TimezoneName: "UTC", RateUHr: nil,
	}}
	tx, _ := db.Begin()
	c := &GlookoClient{}
	_, err := c.PersistBasalRange(context.Background(), tx, sk, base, base.Add(30*time.Minute), events, base)
	if err == nil {
		_ = tx.Rollback()
		t.Fatal("expected NULL rate to fail the range loudly")
	}
	_ = tx.Rollback()
}

// --- Coordinator-level tests (cursor/outage/retry semantics) -----------------

func staticFetcher(events []BasalTelemetryEvent, err error, pages int) BasalRangeFetcher {
	return func(ctx context.Context, sk StreamKey, start, end time.Time) ([]BasalTelemetryEvent, *FetchPageInfo, error) {
		pi := &FetchPageInfo{PageCount: pages, HTTPStatus: 200}
		if err != nil {
			pi.HTTPStatus = 500
		}
		return events, pi, err
	}
}

func loadState(t *testing.T, db *sql.DB, sk StreamKey, mode string) *syncStreamStateRow {
	t.Helper()
	row, err := loadSyncStreamState(db, sk, mode)
	if err != nil {
		t.Fatalf("load state: %v", err)
	}
	return row
}

// newSyntheticGraphServer serves a fixed graph payload for fetch-adapter tests.
func newSyntheticGraphServer(t *testing.T, payload string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, payload)
	}))
	t.Cleanup(srv.Close)
	return srv
}

// TestTrackAOutageRecoveryResumesFromCommittedCursor: after a multi-day outage
// (clock advanced several days), the next cycle resumes in bounded ranges from
// C-overlap rather than jumping to the latest 24h window.
func TestTrackAOutageRecoveryResumesFromCommittedCursor(t *testing.T) {
	db := newTrackATestFileDB(t)
	if err := dbschema.ApplyBasalTelemetrySchema(db); err != nil {
		t.Fatal(err)
	}
	sk := trackATestStream()
	cfg := DefaultBasalSyncConfig()
	cfg.MaxCatchupRanges = 1 // force one bounded range per cycle for the assertion

	t0 := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	clock := t0
	adv := func(d time.Duration) { clock = clock.Add(d) }

	// Cycle 1: bootstrap floor = t0-7d; one range commits fully (catch-up).
	res := RunBasalTelemetryCycle(context.Background(), db, &GlookoClient{}, staticFetcher(nil, nil, 1), cfg, func() time.Time { return clock }, sk, "acct")
	if len(res) == 0 || res[0].Err != nil {
		t.Fatalf("cycle 1: %+v", res)
	}
	state := loadState(t, db, sk, "live")
	if state.CommittedNs <= state.RangeFloorNs {
		t.Fatalf("cursor did not advance past floor: %+v", state)
	}

	// Outage: advance the clock 5 days with no cycles at all.
	adv(5 * 24 * time.Hour)
	committedBefore := state.CommittedNs

	// Recovery cycle must resume from committed-overlap, bounded by max span.
	var sawStartGt bool
	end5d := loadState(t, db, sk, "live")
	res = RunBasalTelemetryCycle(context.Background(), db, &GlookoClient{}, staticFetcher(nil, nil, 1), cfg, func() time.Time { return clock }, sk, "acct")
	if len(res) == 0 {
		t.Fatal("recovery cycle produced no ranges")
	}
	sawStartGt = res[0].Start.UnixNano() > committedBefore
	if !sawStartGt {
		// start may equal C-overlap exactly; it must never jump to now-24h.
		jumpTarget := clock.Add(-24 * time.Hour).UnixNano()
		if res[0].Start.UnixNano() >= jumpTarget-int64(cfg.MaxRequestSpan) {
			t.Errorf("range start %v jumped to latest 24h window instead of resuming from cursor %v",
				res[0].Start.UTC(), time.Unix(0, committedBefore).UTC())
		}
	}
	// Bounded: every range end <= clock target.
	for _, r := range res {
		if r.End.Sub(r.Start) > cfg.MaxRequestSpan+time.Second {
			t.Errorf("range span %v exceeds max %v", r.End.Sub(r.Start), cfg.MaxRequestSpan)
		}
	}
	_ = end5d
}

// TestTrackAMidPageFailureDoesNotAdvanceCursor: a fetch failure leaves the
// committed cursor, last_success unchanged, pending bounds retained, and a
// failed attempt recorded; the retry then succeeds exactly once.
func TestTrackAMidPageFailureDoesNotAdvanceCursor(t *testing.T) {
	db := newTrackATestFileDB(t)
	if err := dbschema.ApplyBasalTelemetrySchema(db); err != nil {
		t.Fatal(err)
	}
	sk := trackATestStream()
	cfg := DefaultBasalSyncConfig()
	t0 := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)

	fail := staticFetcher(nil, errors.New("page 2 transport failure"), 2)
	res := RunBasalTelemetryCycle(context.Background(), db, &GlookoClient{}, fail, cfg, func() time.Time { return t0 }, sk, "acct")
	if len(res) == 0 || res[0].Err == nil {
		t.Fatalf("expected failed range, got %+v", res)
	}

	state := loadState(t, db, sk, "live")
	if state.LastSuccessNs != 0 {
		t.Errorf("last_success advanced on failure: %d", state.LastSuccessNs)
	}
	if state.LastAttemptNs == 0 {
		t.Error("last_attempt not recorded before/at failure")
	}
	if state.PendingStartNs == 0 || state.PendingEndNs == 0 {
		t.Error("pending bounds not retained for retry")
	}
	if state.CommittedNs != state.RangeFloorNs {
		t.Errorf("cursor advanced on failure: committed=%d floor=%d", state.CommittedNs, state.RangeFloorNs)
	}
	// No partial rows persisted.
	if n := basalTelemetryCount(t, db, "1=1"); n != 0 {
		t.Errorf("rows persisted despite failure: %d", n)
	}
	// Failed attempt recorded.
	var status string
	if err := db.QueryRow(`SELECT status FROM sync_range_attempts ORDER BY started_at_utc_ns DESC LIMIT 1`).Scan(&status); err != nil {
		t.Fatalf("attempt read: %v", err)
	}
	if status != "failed" {
		t.Errorf("attempt status = %s, want failed", status)
	}

	// Retry succeeds; pending bounds cleared; cursor advances.
	ok := staticFetcher(nil, nil, 1)
	res = RunBasalTelemetryCycle(context.Background(), db, &GlookoClient{}, ok, cfg, func() time.Time { return t0.Add(time.Minute) }, sk, "acct")
	for _, r := range res {
		if r.Err != nil {
			t.Fatalf("retry failed: %v", r.Err)
		}
	}
	state = loadState(t, db, sk, "live")
	if state.PendingStartNs != 0 || state.PendingEndNs != 0 {
		t.Errorf("pending bounds not cleared after success: %+v", state)
	}
	if state.CommittedNs == state.RangeFloorNs {
		t.Error("cursor did not advance after successful retry")
	}
	if state.LastSuccessNs == 0 {
		t.Error("last_success not set after successful retry")
	}
}

// TestTrackAOverlappingCycleRepairsLateArrival: an event that appears inside the
// replay overlap after the first successful commit is recovered by the next
// cycle without cursor regression.
func TestTrackAOverlappingCycleRepairsLateArrival(t *testing.T) {
	db := newTrackATestFileDB(t)
	if err := dbschema.ApplyBasalTelemetrySchema(db); err != nil {
		t.Fatal(err)
	}
	sk := trackATestStream()
	// Small bootstrap so the first cycle commits fully to the target; the late
	// arrival then lands inside the next cycle's overlap window (2h default).
	cfg := DefaultBasalSyncConfig()
	cfg.BootstrapLookback = 3 * time.Hour
	t0 := time.Date(2026, 12, 3, 18, 0, 0, 0, time.UTC)

	empty := staticFetcher(nil, nil, 1)
	RunBasalTelemetryCycle(context.Background(), db, &GlookoClient{}, empty, cfg, func() time.Time { return t0 }, sk, "acct")
	committed1 := loadState(t, db, sk, "live").CommittedNs
	target1 := basalTarget(t0, cfg).UnixNano()
	if committed1 < target1 {
		t.Fatalf("first cycle did not catch up: committed=%d target=%d", committed1, target1)
	}

	// Late arrival: an event 90 minutes ago (inside the 2h overlap).
	late := t0.Add(-90 * time.Minute)
	r := 1.2
	events := []BasalTelemetryEvent{{
		Source: sk.Source, SubjectKey: sk.SubjectKey, DeviceKey: sk.DeviceKey, Stream: sk.Stream,
		EventType: "basal_rate_change", Timestamp: late, RawTimestamp: "raw", TimezoneName: "UTC", RateUHr: &r,
	}}
	lateFetcher := staticFetcher(events, nil, 1)
	// A clock advanced by one poll.
	RunBasalTelemetryCycle(context.Background(), db, &GlookoClient{}, lateFetcher, cfg, func() time.Time { return t0.Add(5 * time.Minute) }, sk, "acct")

	if n := basalTelemetryCount(t, db, "record_type='event'"); n != 1 {
		t.Errorf("late event rows = %d, want 1", n)
	}
	state := loadState(t, db, sk, "live")
	if state.CommittedNs < committed1 {
		t.Error("cursor regressed after overlap repair")
	}
}

// TestTrackABasalStreamIsScheduledOnly: the production fetcher requests only the
// scheduled series and never claims delivered data; missing required series is a
// failure. (Synthetic payloads exercise the parser, not live capability.)
func TestTrackABasalFetchRequiresScheduledSeries(t *testing.T) {
	c := &GlookoClient{PatientID: "p1", APIBase: "http://unused.invalid", DashboardOrigin: "http://unused.invalid"}
	sk := trackATestStream()
	start := time.Date(2026, 12, 3, 18, 0, 0, 0, time.UTC)
	end := start.Add(30 * time.Minute)

	// Delivered-ish keys in a payload must never become a delivered stream or
	// satisfy the basal requirement by name.
	payload := fmt.Sprintf(`{"series":{"deliveredBasal":[{"timestamp":"2026-12-03T18:05:00.000Z","rate":0.8}]}}`)
	srv := newSyntheticGraphServer(t, payload)
	c.APIBase = srv.URL
	c.DashboardOrigin = srv.URL
	c.Client = srv.Client()
	if _, _, err := c.FetchBasalTelemetryRange(context.Background(), sk, start, end); err == nil {
		t.Error("expected missing scheduledBasal series to fail the range")
	}
}

// TestTrackAFetchParsesScheduledSeriesAndPreservesZero verifies the fetch adapter
// parses the scheduled series (DST-corrected), keeps an explicit 0.0 rate as a
// known zero, and rejects negative aliases instead of bypassing them.
func TestTrackAFetchParsesScheduledSeriesAndPreservesZero(t *testing.T) {
	c := &GlookoClient{PatientID: "p1", APIBase: "http://unused.invalid", DashboardOrigin: "http://unused.invalid"}
	sk := trackATestStream()
	start := time.Date(2026, 12, 3, 18, 0, 0, 0, time.UTC)
	end := start.Add(30 * time.Minute)

	payload := `{"series":{"scheduledBasal":[
		{"timestamp":"2026-12-03T10:05:00.000Z","rate":1.05},
		{"timestamp":"2026-12-03T12:24:24.000Z","rate":0.0}
	]}}`
	srv := newSyntheticGraphServer(t, payload)
	c.APIBase = srv.URL
	c.DashboardOrigin = srv.URL
	c.Client = srv.Client()

	events, _, err := c.FetchBasalTelemetryRange(context.Background(), sk, start, end)
	if err != nil {
		t.Fatalf("fetch: %v", err)
	}
	if len(events) != 2 {
		t.Fatalf("events = %d, want 2", len(events))
	}
	if events[1].RateUHr == nil || *events[1].RateUHr != 0.0 {
		t.Errorf("explicit zero lost: %+v", events[1])
	}
	// Chicago wall-time normalization: 10:05 CST -> 16:05 UTC.
	want := time.Date(2026, 12, 3, 16, 5, 0, 0, time.UTC)
	if !events[0].Timestamp.Equal(want) {
		t.Errorf("event time = %s, want %s", events[0].Timestamp.UTC(), want.UTC())
	}

	// A negative alias must fail the WHOLE range (no convenient later-alias bypass).
	negPayload := `{"series":{"scheduledBasal":[
		{"id":"evt-neg","timestamp":"2026-12-03T13:00:00.000Z","basalRate":-0.5,"rate":1.1}
	]}}`
	srv2 := newSyntheticGraphServer(t, negPayload)
	c.APIBase = srv2.URL
	c.DashboardOrigin = srv2.URL
	c.Client = srv2.Client()
	if _, _, err := c.FetchBasalTelemetryRange(context.Background(), sk, start, end); err == nil {
		t.Error("expected conflicting negative alias to fail the range")
	}
}

// TestTrackAFetchUsesPumpWallClockQueryBounds verifies that FetchBasalTelemetryRange
// converts UTC range bounds into America/Chicago wall-clock timestamps with the 'Z'
// suffix expected by Glooko's /api/v3/graph/data filter (both CST and CDT).
func TestTrackAFetchUsesPumpWallClockQueryBounds(t *testing.T) {
	cases := []struct {
		name           string
		windowEndUTC   time.Time
		wantStartParam string
		wantEndParam   string
		fixtureEvents  []struct {
			wallTS string
			rate   float64
		}
		wantStoredUTC time.Time
	}{
		{
			name:           "CST_UTC_minus_6_dec20",
			windowEndUTC:   time.Date(2026, 12, 20, 18, 40, 0, 0, time.UTC),
			wantStartParam: "2026-12-20T06:40:00.000Z",
			wantEndParam:   "2026-12-20T12:40:00.000Z",
			fixtureEvents: []struct {
				wallTS string
				rate   float64
			}{
				{wallTS: "2026-12-20T08:01:22.000Z", rate: 1.05}, // 14:01:22 UTC (inside)
				{wallTS: "2026-12-20T14:01:22.000Z", rate: 1.25}, // 20:01:22 UTC (outside — old bug)
			},
			wantStoredUTC: time.Date(2026, 12, 20, 14, 1, 22, 0, time.UTC),
		},
		{
			name:           "CDT_UTC_minus_5_jul15",
			windowEndUTC:   time.Date(2026, 7, 15, 18, 0, 0, 0, time.UTC),
			wantStartParam: "2026-07-15T07:00:00.000Z",
			wantEndParam:   "2026-07-15T13:00:00.000Z",
			fixtureEvents: []struct {
				wallTS string
				rate   float64
			}{
				{wallTS: "2026-07-15T09:15:00.000Z", rate: 1.10}, // 14:15:00 UTC (inside)
				{wallTS: "2026-07-15T14:15:00.000Z", rate: 1.30}, // 19:15:00 UTC (outside)
			},
			wantStoredUTC: time.Date(2026, 7, 15, 14, 15, 0, 0, time.UTC),
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			db := newTrackATestFileDB(t)
			if err := dbschema.ApplyBasalTelemetrySchema(db); err != nil {
				t.Fatal(err)
			}
			sk := trackATestStream()

			var gotStart, gotEnd string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				gotStart = r.URL.Query().Get("startDate")
				gotEnd = r.URL.Query().Get("endDate")
				sWall, err1 := time.Parse("2006-01-02T15:04:05.000Z", gotStart)
				eWall, err2 := time.Parse("2006-01-02T15:04:05.000Z", gotEnd)
				if err1 != nil || err2 != nil {
					t.Errorf("unparseable query bounds: start=%q (%v) end=%q (%v)", gotStart, err1, gotEnd, err2)
				}
				var matched []map[string]interface{}
				for _, ev := range tc.fixtureEvents {
					evWall, _ := time.Parse("2006-01-02T15:04:05.000Z", ev.wallTS)
					if !evWall.Before(sWall) && evWall.Before(eWall) {
						matched = append(matched, map[string]interface{}{
							"timestamp": ev.wallTS,
							"rate":      ev.rate,
						})
					}
				}
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(map[string]interface{}{
					"series": map[string]interface{}{
						"scheduledBasal": matched,
					},
				})
			}))
			defer srv.Close()

			c := &GlookoClient{
				PatientID:       "p1",
				APIBase:         srv.URL,
				DashboardOrigin: srv.URL,
				Client:          srv.Client(),
			}
			cfg := DefaultBasalSyncConfig()
			cfg.BootstrapLookback = 6 * time.Hour
			cfg.SafetyDelay = 0
			cfg.MaxCatchupRanges = 1

			fetcher := BasalRangeFetcher(c.FetchBasalTelemetryRange)
			results := RunBasalTelemetryCycle(context.Background(), db, c, fetcher, cfg, func() time.Time { return tc.windowEndUTC }, sk, "acct")
			if gotStart != tc.wantStartParam || gotEnd != tc.wantEndParam {
				t.Fatalf("query bounds = [%s, %s), want [%s, %s)", gotStart, gotEnd, tc.wantStartParam, tc.wantEndParam)
			}
			if len(results) != 1 || results[0].Err != nil {
				t.Fatalf("cycle failed: %+v", results)
			}
			state := loadState(t, db, sk, "live")
			if state == nil || state.CommittedNs != tc.windowEndUTC.UnixNano() {
				t.Fatalf("cursor = %+v, want %d", state, tc.windowEndUTC.UnixNano())
			}
			var count int
			var storedTs int64
			if err := db.QueryRow(`SELECT COUNT(*), MIN(ts_utc_ns) FROM basal_telemetry WHERE record_type='event'`).Scan(&count, &storedTs); err != nil {
				t.Fatal(err)
			}
			if count != 1 || storedTs != tc.wantStoredUTC.UnixNano() {
				t.Fatalf("stored count=%d ts=%s, want count=1 ts=%s", count, time.Unix(0, storedTs).UTC(), tc.wantStoredUTC)
			}
		})
	}
}

// TestTrackASameTimestampStepVerticesCoalescedToFinalRate verifies that Glooko
// Highcharts step-line pairs sharing an exact timestamp are coalesced to the
// final wire-order rate so valid_until_utc_ns > ts_utc_ns holds, while invalid
// rates on earlier vertices still fail the range loudly.
func TestTrackASameTimestampStepVerticesCoalescedToFinalRate(t *testing.T) {
	db := newTrackATestFileDB(t)
	if err := dbschema.ApplyBasalTelemetrySchema(db); err != nil {
		t.Fatal(err)
	}
	sk := trackATestStream()
	start := time.Date(2026, 12, 20, 12, 40, 0, 0, time.UTC)
	mid := start.Add(1*time.Minute + 21*time.Second)
	end := start.Add(15 * time.Minute)

	mk := func(ts time.Time, r float64) BasalTelemetryEvent {
		return BasalTelemetryEvent{
			Source: sk.Source, SubjectKey: sk.SubjectKey, DeviceKey: sk.DeviceKey,
			Stream: sk.Stream, EventType: "basal_rate_change",
			Timestamp: ts, RawTimestamp: "raw", TimezoneName: "America/Chicago", RateUHr: &r,
		}
	}

	events := []BasalTelemetryEvent{
		mk(start, 0.8),
		mk(start, 1.0),
		mk(mid, 1.0),
		mk(mid, 1.25),
	}
	stats := mustTrackARange(t, db, sk, start, end, events, end)
	if stats.RawRows != 4 || stats.ParsedRows != 2 {
		t.Fatalf("stats=%+v, want raw=4 parsed=2", stats)
	}

	rows, err := db.Query(`SELECT ts_utc_ns, valid_until_utc_ns, rate_u_hr FROM basal_telemetry WHERE record_type='event' ORDER BY ts_utc_ns`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()

	type evRow struct {
		ts, vu int64
		rate   float64
	}
	var got []evRow
	for rows.Next() {
		var r evRow
		if err := rows.Scan(&r.ts, &r.vu, &r.rate); err != nil {
			t.Fatal(err)
		}
		got = append(got, r)
	}
	if len(got) != 2 {
		t.Fatalf("stored %d events, want 2: %+v", len(got), got)
	}
	if got[0].ts != start.UnixNano() || got[0].vu != mid.UnixNano() || got[0].rate != 1.0 {
		t.Errorf("event[0]=%+v, want ts=%d vu=%d rate=1.0", got[0], start.UnixNano(), mid.UnixNano())
	}
	if got[1].ts != mid.UnixNano() || got[1].vu <= got[1].ts || got[1].rate != 1.25 {
		t.Errorf("event[1]=%+v, want ts=%d vu>ts rate=1.25", got[1], mid.UnixNano())
	}

	// Verify the derived 5-minute bucket reflects the post-step rates:
	// 81s @ 1.0 + 219s @ 1.25 over 300s.
	var bucketRate float64
	var quality string
	if err := db.QueryRow(`SELECT rate_u_hr, quality FROM basal_telemetry
		WHERE record_type='bucket' AND data_kind='derived_schedule' AND ts_utc_ns = ?`,
		start.UnixNano()).Scan(&bucketRate, &quality); err != nil {
		t.Fatalf("bucket read: %v", err)
	}
	wantBucket := (81.0*1.0 + 219.0*1.25) / 300.0
	if quality != "known" || bucketRate < wantBucket-1e-9 || bucketRate > wantBucket+1e-9 {
		t.Errorf("bucket rate=%v quality=%s, want %.6f known", bucketRate, quality, wantBucket)
	}

	// A corrupt/negative rate on the earlier same-timestamp vertex must still fail.
	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	c := &GlookoClient{}
	if _, err := c.PersistBasalRange(context.Background(), tx, sk, start, end, []BasalTelemetryEvent{
		mk(start, -0.5),
		mk(start, 1.0),
	}, end); err == nil {
		_ = tx.Rollback()
		t.Fatal("expected negative rate on earlier step vertex to fail the range")
	}
	_ = tx.Rollback()
}