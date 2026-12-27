package main

// Track A basal telemetry store: identity-based UTC upserts (A1/A3), weighted
// 5-minute bucket materialization with bounded support, and explicit
// NULL-vs-zero semantics. See TRACK_A_PLAN.md §6 A1/A3.
//
// Identity: every event is keyed by (source, subject_key, device_key, stream,
// record_type, data_kind, identity_key) where identity_key is the verified
// provider event ID, or the canonical UTC nanosecond + subtype when the
// contract guarantees a single such event. Rate, poll time, page offset and
// input order are NEVER part of identity, so corrections reuse the same row
// and nearby events within ±150s of each other always survive.
//
// Delivered verdict: this store writes scheduled events (data_kind='scheduled')
// and derived buckets (data_kind='derived_schedule') only. No delivered rows.
// is_suspension/delivered_units are always NULL for non-delivered kinds.
//
// NULL vs zero: a fully covered bucket with an explicit 0.0 U/hr source rate
// stores rate 0.0 + quality 'known'. Unsupported/missing time stores rate NULL
// with quality 'missing'/'partial' — never a numeric default.

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"sort"
	"time"

	"betadaemon/pkg/dbschema"
)

// BasalTelemetryEvent is one parsed provider basal source event.
type BasalTelemetryEvent struct {
	Source        string // e.g. "glooko"
	SubjectKey    string // pseudonymous account key (never the raw patient ID)
	DeviceKey     string // provider device ID or explicit unknown-device namespace
	Stream        string // e.g. "scheduledBasal"
	ProviderEvent string // provider event ID, "" if none
	EventType     string // e.g. "basal_rate_change"
	Timestamp     time.Time
	RawTimestamp  string
	TimezoneName  string
	RateUHr       *float64 // NULL => unknown/missing; 0.0 => explicit suspension
}

// TelemetryStats differentiates inserted/updated/unchanged/explicit-zero rows (A4).
type TelemetryStats struct {
	RawRows             int
	ParsedRows          int
	InvalidRows         int
	BoundarySkippedRows int
	InsertedRows        int
	UpdatedRows         int
	UnchangedRows       int
	ExplicitZeroRows    int
	KnownBuckets        int
	MissingBuckets      int
	NewestEventNs       int64 // 0 => none
}

// Event identity: provider ID when verified, else canonical ns + subtype.
// Rate, poll time, order and page are excluded so corrections are updates,
// not new rows (plan A3).
func basalEventIdentityKey(e BasalTelemetryEvent) string {
	if e.ProviderEvent != "" {
		return e.ProviderEvent
	}
	return fmt.Sprintf("%d|%s", e.Timestamp.UTC().UnixNano(), e.EventType)
}

// payloadHash hashes canonical clinical content — never fetch time.
func basalTelemetryPayloadHash(recordType, dataKind, identity, tsText string, rate *float64, validUntil *int64) string {
	h := sha256.New()
	for _, s := range []string{recordType, dataKind, identity, tsText} {
		_, _ = h.Write([]byte(s))
		_, _ = h.Write([]byte{0})
	}
	if rate != nil {
		_, _ = fmt.Fprintf(h, "rate=%.10f", *rate)
	} else {
		_, _ = h.Write([]byte("rate=NULL"))
	}
	if validUntil != nil {
		_, _ = fmt.Fprintf(h, "validUntil=%d", *validUntil)
	}
	return hex.EncodeToString(h.Sum(nil))
}

const basalUpsertSQL = `INSERT INTO basal_telemetry (
    record_type, source, subject_key, device_key, stream, data_kind,
    identity_key, source_event_id, event_type, ts_utc_ns, timestamp_utc,
    raw_timestamp, timezone_name, normalizer_version, valid_until_utc_ns,
    rate_u_hr, delivered_units, is_suspension, quality, coverage_ns,
    provenance_json, payload_hash, source_updated_utc_ns,
    first_seen_utc_ns, last_seen_utc_ns
) VALUES (
    :record_type, :source, :subject_key, :device_key, :stream, :data_kind,
    :identity_key, :source_event_id, :event_type, :ts_utc_ns, :timestamp_utc,
    :raw_timestamp, :timezone_name, :normalizer_version, :valid_until_utc_ns,
    :rate_u_hr, :delivered_units, :is_suspension, :quality, :coverage_ns,
    :provenance_json, :payload_hash, :source_updated_utc_ns,
    :first_seen_utc_ns, :last_seen_utc_ns
)
ON CONFLICT (source, subject_key, device_key, stream, record_type, data_kind, identity_key)
DO UPDATE SET
    source_event_id = excluded.source_event_id,
    event_type = excluded.event_type,
    ts_utc_ns = excluded.ts_utc_ns,
    timestamp_utc = excluded.timestamp_utc,
    raw_timestamp = excluded.raw_timestamp,
    timezone_name = excluded.timezone_name,
    normalizer_version = excluded.normalizer_version,
    valid_until_utc_ns = excluded.valid_until_utc_ns,
    rate_u_hr = excluded.rate_u_hr,
    delivered_units = excluded.delivered_units,
    is_suspension = excluded.is_suspension,
    quality = excluded.quality,
    coverage_ns = excluded.coverage_ns,
    provenance_json = excluded.provenance_json,
    payload_hash = excluded.payload_hash,
    source_updated_utc_ns = excluded.source_updated_utc_ns,
    last_seen_utc_ns = excluded.last_seen_utc_ns
WHERE excluded.last_seen_utc_ns >= basal_telemetry.last_seen_utc_ns
  AND (basal_telemetry.source_updated_utc_ns IS NULL
       OR excluded.source_updated_utc_ns IS NULL
       OR excluded.source_updated_utc_ns >= basal_telemetry.source_updated_utc_ns);`

const basalNormalizerVersion = "glooko_chicago_v1"

// upsertBasalTelemetryRecord binds every column — including explicit SQL NULL
// for absent rates — and classifies the write by pre-read identity/content
// comparison (SQLite affected-row count alone can't distinguish unchanged).
// Called inside the range transaction; exec/queryRow are *sql.Tx methods.
func upsertBasalTelemetryRecord(ctx context.Context,
	exec func(ctx context.Context, query string, args ...interface{}) (sql.Result, error),
	queryRow func(ctx context.Context, query string, args ...interface{}) *sql.Row,
	rec basalTelemetryRecord, nowNs int64) (inserted, updated, unchanged bool, err error) {

	identity := rec.identityKey
	var existingID int64
	var existingHash string
	var existingFirstSeen int64
	err = queryRow(ctx, `SELECT id, payload_hash, first_seen_utc_ns FROM basal_telemetry
		WHERE source=? AND subject_key=? AND device_key=? AND stream=? AND record_type=? AND data_kind=? AND identity_key=?`,
		rec.source, rec.subjectKey, rec.deviceKey, rec.stream, rec.recordType, rec.dataKind, identity).
		Scan(&existingID, &existingHash, &existingFirstSeen)
	hasExisting := true
	if errors.Is(err, sql.ErrNoRows) {
		hasExisting = false
	} else if err != nil {
		return false, false, false, fmt.Errorf("identity preflight: %w", err)
	}

	res, err := exec(ctx, basalUpsertSQL, namedArgs(rec, nowNs)...)
	if err != nil {
		return false, false, false, fmt.Errorf("upsert: %w", err)
	}
	if n, rerr := res.RowsAffected(); rerr == nil && n == 0 {
		// DO UPDATE WHERE guard rejected a stale revision: treat as unchanged.
		return false, false, true, nil
	}

	if !hasExisting {
		return true, false, false, nil
	}
	if existingHash != rec.payloadHash {
		return false, true, false, nil
	}
	return false, false, true, nil
}

func namedArgs(rec basalTelemetryRecord, nowNs int64) []interface{} {
	args := []interface{}{
		sql.Named("record_type", rec.recordType),
		sql.Named("source", rec.source),
		sql.Named("subject_key", rec.subjectKey),
		sql.Named("device_key", rec.deviceKey),
		sql.Named("stream", rec.stream),
		sql.Named("data_kind", rec.dataKind),
		sql.Named("identity_key", rec.identityKey),
		sql.Named("source_event_id", rec.sourceEventID),
		sql.Named("event_type", rec.eventType),
		sql.Named("ts_utc_ns", rec.tsNs),
		sql.Named("timestamp_utc", rec.timestampUTC),
		sql.Named("raw_timestamp", rec.rawTimestamp),
		sql.Named("timezone_name", rec.timezoneName),
		sql.Named("normalizer_version", rec.normalizerVersion),
		sql.Named("valid_until_utc_ns", rec.validUntilNs),
		sql.Named("rate_u_hr", rec.rate),
		sql.Named("delivered_units", rec.deliveredUnits),
		sql.Named("is_suspension", rec.isSuspension),
		sql.Named("quality", rec.quality),
		sql.Named("coverage_ns", rec.coverageNs),
		sql.Named("provenance_json", rec.provenanceJSON),
		sql.Named("payload_hash", rec.payloadHash),
		sql.Named("source_updated_utc_ns", rec.sourceUpdatedNs),
		sql.Named("first_seen_utc_ns", nowNs),
		sql.Named("last_seen_utc_ns", nowNs),
	}
	if rec.validUntilNs == 0 {
		args[14] = sql.Named("valid_until_utc_ns", nil)
	}
	return args
}

// basalTelemetryRecord is the internal row shape shared by events and buckets.
type basalTelemetryRecord struct {
	recordType        string // 'event' | 'bucket'
	source            string
	subjectKey        string
	deviceKey         string
	stream            string
	dataKind          string // 'scheduled' | 'delivered' | 'derived_schedule'
	identityKey       string
	sourceEventID     interface{} // string or nil
	eventType         string
	tsNs              int64
	timestampUTC      string
	rawTimestamp      interface{} // string or nil
	timezoneName      interface{} // string or nil
	normalizerVersion string
	validUntilNs      int64       // 0 => NULL (events)
	rate              interface{} // float64 or nil
	deliveredUnits    interface{} // float64 or nil (delivered only)
	isSuspension      interface{} // 0/1 or nil (delivered only)
	quality           string
	coverageNs        int64
	provenanceJSON    string
	payloadHash       string
	sourceUpdatedNs   interface{} // int64 or nil
}

// PersistBasalRange validates and persists one fully fetched bounded range inside a
// single transaction, using the DEFAULT carry bound (defaultBasalMaxCarry).
// The coordinator path uses persistBasalRange with the CONFIGURED, validated
// carry bound from BasalSyncConfig (defect fix: the hard-coded constant must
// not override the configuration).
func (c *GlookoClient) PersistBasalRange(ctx context.Context, tx *sql.Tx,
	stream StreamKey, start, end time.Time, events []BasalTelemetryEvent, now time.Time) (TelemetryStats, error) {
	return c.persistBasalRange(ctx, tx, stream, start, end, events, now, defaultBasalMaxCarry)
}

// basalBoundarySpilloverTolerance bounds small boundary spillover outside
// [start, end) (e.g., inclusive ts == end, ts == end + 81s, or a leading
// anchor just before start) that Glooko's graph API may return. Spillover
// points within this margin are skipped so the adjacent overlapping window
// (cfg.Overlap = 2h) ingests them cleanly without deadlocking the cursor;
// points beyond this margin still fail the range loudly as corrupt/misaligned.
const basalBoundarySpilloverTolerance = 15 * time.Minute

// persistBasalRange validates and persists one fully fetched bounded range inside a
// single transaction: source events upserted by identity, derived buckets
// recomputed from supported intervals, then state/cursor advanced by the caller.
// maxCarry bounds forward-fill of an otherwise unbounded schedule point (A3) —
// it is the caller's validated configuration, never an implicit constant.
// All-or-nothing: any error rolls back the whole range (A4).
func (c *GlookoClient) persistBasalRange(ctx context.Context, tx *sql.Tx,
	stream StreamKey, start, end time.Time, events []BasalTelemetryEvent, now time.Time, maxCarry time.Duration) (TelemetryStats, error) {

	var stats TelemetryStats
	stats.RawRows = len(events)
	nowNs := now.UTC().UnixNano()

	hardMin := start.Add(-basalBoundarySpilloverTolerance)
	hardMax := end.Add(basalBoundarySpilloverTolerance)
	inRange := make([]BasalTelemetryEvent, 0, len(events))
	for _, e := range events {
		if e.Timestamp.Before(hardMin) || e.Timestamp.After(hardMax) {
			stats.InvalidRows++
			return stats, fmt.Errorf("stream=%s: event at %s outside requested range [%s,%s) (beyond %s boundary tolerance)",
				e.Stream, e.Timestamp.UTC(), start.UTC(), end.UTC(), basalBoundarySpilloverTolerance)
		}
		if e.Timestamp.Before(start) || !e.Timestamp.Before(end) {
			stats.BoundarySkippedRows++
			continue
		}
		inRange = append(inRange, e)
	}

	// Validate every in-range rate BEFORE coalescing equal timestamps so a
	// corrupt/negative rate on an earlier vertex can never be silently overwritten.
	for _, e := range inRange {
		if e.RateUHr == nil {
			stats.InvalidRows++
			return stats, fmt.Errorf("stream=%s: event at %s has unknown rate; refusing to invent one", e.Stream, e.Timestamp.UTC())
		}
		if math.IsNaN(*e.RateUHr) || math.IsInf(*e.RateUHr, 0) || *e.RateUHr < 0 {
			stats.InvalidRows++
			return stats, fmt.Errorf("stream=%s: invalid rate %v at %s", e.Stream, *e.RateUHr, e.Timestamp.UTC())
		}
	}

	// Events must be sorted after UTC normalization; preserve wire order for
	// equal timestamps so step-line coalescing keeps the final post-step rate.
	sort.SliceStable(inRange, func(i, j int) bool { return inRange[i].Timestamp.Before(inRange[j].Timestamp) })

	deduped := make([]BasalTelemetryEvent, 0, len(inRange))
	for _, e := range inRange {
		if n := len(deduped); n > 0 && deduped[n-1].Timestamp.Equal(e.Timestamp) {
			// Glooko Highcharts step-lines emit closing + opening vertices at the
			// same timestamp; keep the final wire-order rate active from ts onward
			// so intervals remain strictly positive (valid_until_utc_ns > ts_utc_ns).
			deduped[n-1] = e
			continue
		}
		deduped = append(deduped, e)
	}

	for i := range deduped {
		e := deduped[i]
		if *e.RateUHr == 0.0 {
			stats.ExplicitZeroRows++
		}

		// Valid support ends at the next same-stream transition, or the configured
		// max carry for an otherwise unbounded point (A3). Never days of carry.
		var validUntil time.Time
		if i+1 < len(deduped) {
			validUntil = deduped[i+1].Timestamp
		} else {
			validUntil = deduped[i].Timestamp.Add(maxCarry)
			if validUntil.After(end) {
				validUntil = end
			}
		}

		tsNs := e.Timestamp.UTC().UnixNano()
		rawTs := e.RawTimestamp
		tz := e.TimezoneName
		rate := *e.RateUHr
		vu := validUntil.UTC().UnixNano()
		prov, _ := json.Marshal(map[string]interface{}{
			"kind":            "scheduled_basal_rate_change",
			"rate_field":      "alias-set(basalRate|rate|value|y|scheduledBasalRate)",
			"raw_timestamp":   e.RawTimestamp,
			"source_timezone": e.TimezoneName,
			"note":            "programmed schedule point; NOT verified pump delivery",
		})
		rec := basalTelemetryRecord{
			recordType:        "event",
			source:            e.Source,
			subjectKey:        stream.SubjectKey,
			deviceKey:         e.DeviceKey,
			stream:            e.Stream,
			dataKind:          "scheduled",
			identityKey:       basalEventIdentityKey(e),
			sourceEventID:     e.ProviderEvent,
			eventType:         e.EventType,
			tsNs:              tsNs,
			timestampUTC:      dbschema.CanonicalUTC(e.Timestamp),
			rawTimestamp:      rawTs,
			timezoneName:      tz,
			normalizerVersion: basalNormalizerVersion,
			validUntilNs:      vu,
			rate:              rate,
			deliveredUnits:    nil,
			isSuspension:      nil,
			quality:           "known",
			coverageNs:        0,
			provenanceJSON:    string(prov),
			payloadHash:       basalTelemetryPayloadHash("event", "scheduled", basalEventIdentityKey(e), dbschema.CanonicalUTC(e.Timestamp), &rate, &vu),
			sourceUpdatedNs:   nil,
		}
		ins, upd, _, err := upsertBasalTelemetryRecord(ctx, tx.ExecContext, tx.QueryRowContext, rec, nowNs)
		if err != nil {
			return stats, fmt.Errorf("event upsert ts=%s: %w", e.Timestamp.UTC(), err)
		}
		if ins {
			stats.InsertedRows++
		} else if upd {
			stats.UpdatedRows++
		} else {
			stats.UnchangedRows++
		}
		if stats.NewestEventNs == 0 || tsNs > stats.NewestEventNs {
			stats.NewestEventNs = tsNs
		}
	}
	stats.ParsedRows = len(deduped)

	buckets, err := c.deriveBuckets(stream, start, end, deduped, tx, maxCarry)
	if err != nil {
		return stats, err
	}
	for _, b := range buckets {
		if b.quality == "known" {
			stats.KnownBuckets++
		} else {
			stats.MissingBuckets++
		}
		ins, upd, _, err := upsertBasalTelemetryRecord(ctx, tx.ExecContext, tx.QueryRowContext, b, nowNs)
		if err != nil {
			return stats, fmt.Errorf("bucket upsert ts=%s: %w", b.timestampUTC, err)
		}
		if ins {
			stats.InsertedRows++
		} else if upd {
			stats.UpdatedRows++
		} else {
			stats.UnchangedRows++
		}
		if f, ok := b.rate.(float64); ok && f == 0.0 {
			stats.ExplicitZeroRows++
		}
	}
	return stats, nil
}

// StreamKey identifies a logical sync stream (plan A2 "independent streams").
type StreamKey struct {
	Source     string
	SubjectKey string
	DeviceKey  string
	Stream     string // "scheduledBasal" for the basal-only telemetry ranges
}

// defaultBasalMaxCarry bounds forward-fill of an otherwise unbounded schedule
// point (A3): conservative initial 15 minutes, a design choice, not measured.
const defaultBasalMaxCarry = 15 * time.Minute

// deriveBuckets materializes complete UTC 5-minute buckets only through `end`
// from the sorted in-range events plus bounded predecessor context already
// upserted in prior ranges. A "known" bucket requires all 300 seconds supported
// by same-kind scheduled stream intervals; partial/missing buckets keep their
// coverage duration and a NULL rate (never an average that treats unknown as 0).
// maxCarry is the CONFIGURED carry bound (defect fix), never a hard-coded constant.
func (c *GlookoClient) deriveBuckets(stream StreamKey, start, end time.Time, events []BasalTelemetryEvent, tx *sql.Tx, maxCarry time.Duration) ([]basalTelemetryRecord, error) {
	if !end.After(start) {
		return nil, errors.New("deriveBuckets: end must be after start")
	}
	// Predecessor: latest event strictly before `start` for boundary continuation.
	// Bounded lookback: floor the predecessor search at start - maxCarry - 1 bucket.
	predNs := int64(0)
	var predRate *float64
	floorNs := start.Add(-(maxCarry + 5*time.Minute)).UTC().UnixNano()
	var predRaw sql.NullFloat64
	var predNull sql.NullInt64
	err := tx.QueryRowContext(context.Background(),
		`SELECT rate_u_hr, ts_utc_ns FROM basal_telemetry
		 WHERE source=? AND subject_key=? AND device_key=? AND stream=? AND record_type='event' AND data_kind='scheduled'
		   AND ts_utc_ns < ? AND ts_utc_ns >= ? AND quality='known'
		 ORDER BY ts_utc_ns DESC LIMIT 1`,
		stream.Source, stream.SubjectKey, stream.DeviceKey, stream.Stream,
		start.UTC().UnixNano(), floorNs).Scan(&predRaw, &predNull)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("predecessor lookup: %w", err)
	}
	if err == nil && predRaw.Valid && predNull.Valid {
		r := predRaw.Float64
		predRate = &r
		predNs = predNull.Int64
	}

	type interval struct {
		fromNs int64
		rate   *float64
	}
	var intervals []interval
	if predRate != nil {
		intervals = append(intervals, interval{predNs, predRate})
	}
	for _, e := range events {
		intervals = append(intervals, interval{e.Timestamp.UTC().UnixNano(), e.RateUHr})
	}

	var out []basalTelemetryRecord
	bucketNs := int64(dbschema.BasalBucketNs)
	endNs := end.UTC().UnixNano()
	firstBucket := start.UTC().Truncate(5 * time.Minute)

	// Sorted transition points; each known-rate interval runs until the next
	// transition (or the range end). Unsupported time contributes no coverage.
	type span struct {
		start, end int64
		rate       *float64
	}

	for b := firstBucket; ; b = b.Add(5 * time.Minute) {
		bucketStart := b.UTC().UnixNano()
		bucketEnd := bucketStart + bucketNs
		if bucketStart >= endNs || bucketEnd > endNs {
			break // never materialize a bucket extending past the frozen target
		}

		var spans []span
		for i, p := range intervals {
			s := p.fromNs
			// The last interval is an unbounded point: cap its support at the
			// configured max carry (clipped to endNs) per A3; earlier intervals
			// run until the next transition.
			e := endNs
			if i+1 < len(intervals) {
				e = intervals[i+1].fromNs
			} else {
				carried := s + maxCarry.Nanoseconds()
				if carried < e {
					e = carried
				}
			}
			spans = append(spans, span{s, e, p.rate})
		}

		var coveredNs int64
		var weighted float64 // sum(rate * coveredNs), normalized below
		for _, sp := range spans {
			if sp.rate == nil {
				continue // unknown rate: unsupported time, never zero-filled
			}
			lo, hi := sp.start, sp.end
			if hi <= bucketStart || lo >= bucketEnd {
				continue
			}
			if lo < bucketStart {
				lo = bucketStart
			}
			if hi > bucketEnd {
				hi = bucketEnd
			}
			if hi <= lo {
				continue
			}
			d := hi - lo
			coveredNs += d
			weighted += *sp.rate * float64(d)
		}

		quality := "missing"
		var rate interface{}
		if coveredNs >= bucketNs {
			r := weighted / float64(bucketNs)
			rate = r
			quality = "known"
		} else if coveredNs > 0 {
			quality = "partial"
		}

		rec := basalTelemetryRecord{
			recordType:        "bucket",
			source:            stream.Source,
			subjectKey:        stream.SubjectKey,
			deviceKey:         stream.DeviceKey,
			stream:            stream.Stream,
			dataKind:          "derived_schedule",
			identityKey:       fmt.Sprintf("%d", bucketStart),
			sourceEventID:     nil,
			eventType:         "derived_bucket",
			tsNs:              bucketStart,
			timestampUTC:      dbschema.CanonicalUTC(b.UTC()),
			rawTimestamp:      nil,
			timezoneName:      "UTC",
			normalizerVersion: basalNormalizerVersion,
			validUntilNs:      bucketEnd,
			rate:              rate,
			deliveredUnits:    nil,
			isSuspension:      nil,
			quality:           quality,
			coverageNs:        coveredNs,
			provenanceJSON:    fmt.Sprintf(`{"kind":"derived_schedule_bucket","derivation_version":%q,"note":"schedule-derived estimate; NOT verified pump delivery"}`, basalNormalizerVersion),
			payloadHash:       basalTelemetryPayloadHash("bucket", "derived_schedule", fmt.Sprintf("%d", bucketStart), dbschema.CanonicalUTC(b.UTC()), floatPtrOrNil(rate), &bucketEnd),
		}
		out = append(out, rec)
	}
	return out, nil
}

func floatPtrOrNil(v interface{}) *float64 {
	if f, ok := v.(float64); ok {
		return &f
	}
	return nil
}
