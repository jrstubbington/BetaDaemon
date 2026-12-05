package main

// Track A A6: strict, validity/provenance-aware basal telemetry readers for core.
//
// GUARDRAILS (TRACK_A_PLAN.md §6 A6):
//   - The existing numeric adapters (GetCurrentBasalRateUHr, queryHistoryBucketRange,
//     queryReportBasals, loadInsightBasals) stay behaviorally unchanged by default:
//     they feed frozen evaluation/calibration inputs. Only NEW strict callers use the
//     readers in this file. A later switch of live model inputs is a separately
//     reviewed change, not part of Track A.
//   - Missing/unknown must NEVER become a known zero. Known zero (0.0 U/hr) passes
//     through unchanged. Rates are nullable; validity windows are explicit; the
//   - Forward-fill is bounded by source validity intervals and a freshness cap,
//     never unlimited carry.
//
// The delivered-basal verdict stands: only scheduled events and derived_schedule
// buckets exist in the telemetry store. is_suspension/delivered_units are NULL
// for non-delivered kinds, and no reader in this file may relabel a
// derived_schedule bucket as delivered insulin.

import (
	"database/sql"
	"errors"
	"fmt"
	"math"
	"time"
)

// BasalTelemetrySample is one bounded, validity-aware basal observation.
type BasalTelemetrySample struct {
	Timestamp     time.Time
	RateUHr       *float64 // nil => unknown/missing; 0.0 => explicit suspension
	DataKind      string   // "scheduled" | "derived_schedule"
	SourceEvent   bool     // true => raw source event, false => derived bucket
	ValidFrom     time.Time
	ValidUntil    time.Time // exclusive; 5-min buckets end at +300s
	Quality       string    // "known" | "missing" | "invalid" | "ambiguous_time" | "stale" | "partial"
	CoverageNs    int64
	DeviceUnknown bool
}

// MaxBasalForwardFill bounds forward-fill of an otherwise unbounded schedule point
// when reading telemetry (mirrors the collector's derivation bound). A design
// choice, not measured capability.
const MaxBasalForwardFill = 15 * time.Minute

// ReadBasalTelemetryRange returns derived_schedule buckets (and their source
// validity) overlapping [start, end) for the glooko scheduledBasal stream.
// Missing/partial buckets are returned with NULL rates — never fabricated.
// Query errors are returned, never collapsed into "no data".
func ReadBasalTelemetryRange(conn *sql.DB, start, end time.Time) ([]BasalTelemetrySample, error) {
	if conn == nil {
		return nil, errors.New("basal telemetry: no database connection")
	}
	if !end.After(start) {
		return nil, errors.New("basal telemetry: end must be after start")
	}

	rows, err := conn.Query(`SELECT ts_utc_ns, timestamp_utc, rate_u_hr, data_kind, record_type,
		valid_until_utc_ns, quality, coverage_ns, device_key
		FROM basal_telemetry
		WHERE source='glooko' AND stream='scheduledBasal'
		  AND ts_utc_ns >= ? AND ts_utc_ns < ?
		ORDER BY ts_utc_ns ASC`,
		start.UTC().UnixNano(), end.UTC().UnixNano())
	if err != nil {
		return nil, fmt.Errorf("basal telemetry range query: %w", err)
	}
	defer rows.Close()

	var out []BasalTelemetrySample
	for rows.Next() {
		var tsNs int64
		var tsUTC string
		var rate sql.NullFloat64
		var dataKind, recordType string
		var validUntil sql.NullInt64
		var quality string
		var coverage int64
		var deviceKey string
		if err := rows.Scan(&tsNs, &tsUTC, &rate, &dataKind, &recordType,
			&validUntil, &quality, &coverage, &deviceKey); err != nil {
			return nil, fmt.Errorf("basal telemetry scan: %w", err)
		}
		s := BasalTelemetrySample{
			Timestamp:     time.Unix(0, tsNs).UTC(),
			DataKind:      dataKind,
			SourceEvent:   recordType == "event",
			Quality:       quality,
			CoverageNs:    coverage,
			DeviceUnknown: deviceKey != "" && deviceKey[:min(len("urn:glooko:device:unknown:"), len(deviceKey))] == "urn:glooko:device:unknown:",
		}
		if rate.Valid {
			r := rate.Float64
			if !math.IsNaN(r) && !math.IsInf(r, 0) && r >= 0 {
				s.RateUHr = &r
			}
		}
		s.ValidFrom = s.Timestamp
		if validUntil.Valid {
			s.ValidUntil = time.Unix(0, validUntil.Int64).UTC()
		} else if recordType == "bucket" {
			s.ValidUntil = s.Timestamp.Add(5 * time.Minute)
		} else {
			// Unbounded point: apply the read-side forward-fill bound.
			s.ValidUntil = s.Timestamp.Add(MaxBasalForwardFill)
		}
		out = append(out, s)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("basal telemetry iteration: %w", err)
	}
	return out, nil
}

func min(a, b int) int {
	if a < b {
		return a
	}
	return b
}

// BasalIntegral accumulates weighted U and covered duration over a bounded window.
type BasalIntegral struct {
	TotalUnits float64
	CoveredNs  int64
	UnknownNs  int64
}

// IntegrateBasalUnits integrates known derived_schedule buckets/events over
// [start, end), clipped to validity windows. Only fully-known supported time
// contributes units; unsupported time accrues to UnknownNs and is NEVER treated
// as zero (A6). Preceding-context lookback is bounded by MaxBasalForwardFill
// plus one bucket so an old point cannot be carried indefinitely.
func IntegrateBasalUnits(conn *sql.DB, start, end time.Time) (BasalIntegral, error) {
	var agg BasalIntegral
	if !end.After(start) {
		return agg, errors.New("basal telemetry integration: end must be after start")
	}
	// Bounded predecessor lookback.
	predStart := start.Add(-(MaxBasalForwardFill + 5*time.Minute))
	samples, err := ReadBasalTelemetryRange(conn, predStart, end)
	if err != nil {
		return agg, err
	}
	startNs, endNs := start.UTC().UnixNano(), end.UTC().UnixNano()

	// Build supported spans from known-rate samples; event runs until the next
	// sample's start (or its own valid_until, whichever is earlier), buckets run
	// [ts, ts+300s).
	var spans []basalSpan
	for i, s := range samples {
		var to int64
		if s.SourceEvent {
			next := endNs
			if i+1 < len(samples) {
				next = samples[i+1].Timestamp.UTC().UnixNano()
			}
			vu := s.ValidUntil.UTC().UnixNano()
			to = vu
			if next < to {
				to = next
			}
		} else {
			to = s.ValidUntil.UTC().UnixNano()
		}
		if s.RateUHr == nil || s.Quality != "known" {
			continue
		}
		spans = append(spans, basalSpan{s.Timestamp.UTC().UnixNano(), to, s.RateUHr})
	}
	if len(spans) == 0 {
		agg.UnknownNs = endNs - startNs
		return agg, nil
	}
	// Walk spans over the window; each span's coverage counted once (spans may
	// overlap at transitions, dedupe by tracking a covered cursor in time order).
	spans = sortSpans(spans)
	cursor := startNs
	for _, sp := range spans {
		lo, hi := sp.from, sp.to
		if hi <= cursor || lo >= endNs {
			continue
		}
		if lo < cursor {
			lo = cursor
		}
		if hi > endNs {
			hi = endNs
		}
		if hi <= lo {
			continue
		}
		d := hi - lo
		agg.CoveredNs += d
		agg.TotalUnits += *sp.rate * float64(d) / 3.6e12 // ns -> hours
		if hi > cursor {
			cursor = hi
		}
	}
	// Unknown = window duration minus the UNION of covered spans (defect fix):
	// leading gaps (window start to the first span), internal gaps (between
	// spans), and trailing gaps (last span to window end) are all unknown time.
	// The cursor walk above counts each covered moment exactly once, so
	// CoveredNs is the union size within [startNs, endNs).
	agg.UnknownNs = (endNs - startNs) - agg.CoveredNs
	if agg.UnknownNs < 0 {
		agg.UnknownNs = 0 // defensive: never negative
	}
	return agg, nil
}

// basalSpan is one known-rate supported interval in nanoseconds.
type basalSpan struct {
	from, to int64
	rate     *float64
}

func sortSpans(spans []basalSpan) []basalSpan {
	for i := 1; i < len(spans); i++ {
		for j := i; j > 0 && spans[j].from < spans[j-1].from; j-- {
			spans[j], spans[j-1] = spans[j-1], spans[j]
		}
	}
	return spans
}

// GetCurrentBasalRateTelemetry is the strict current-rate reader (A6 table row
// history.go:436): the latest event at-or-before now whose validity window still
// covers now, with a freshness cap. Unknown/invalid is (nil, nil) — the caller
// decides policy — never a silent zero or a stale historical value.
func GetCurrentBasalRateTelemetry(conn *sql.DB, now time.Time) (*float64, *BasalTelemetrySample, error) {
	if conn == nil {
		return nil, nil, errors.New("basal telemetry: no database connection")
	}
	nowNs := now.UTC().UnixNano()
	floorNs := now.Add(-(MaxBasalForwardFill + 5*time.Minute)).UTC().UnixNano()
	rows, err := conn.Query(`SELECT ts_utc_ns, rate_u_hr, valid_until_utc_ns, device_key, quality
		FROM basal_telemetry
		WHERE source='glooko' AND stream='scheduledBasal' AND record_type='event' AND data_kind='scheduled'
		  AND ts_utc_ns <= ? AND ts_utc_ns >= ?
		ORDER BY ts_utc_ns DESC LIMIT 8`, nowNs, floorNs)
	if err != nil {
		return nil, nil, fmt.Errorf("basal telemetry current-rate query: %w", err)
	}
	defer rows.Close()
	type ev struct {
		ts      int64
		rate    sql.NullFloat64
		valid   int64
		dev     string
		quality string
	}
	var evs []ev
	for rows.Next() {
		var e ev
		var valid sql.NullInt64
		if err := rows.Scan(&e.ts, &e.rate, &valid, &e.dev, &e.quality); err != nil {
			return nil, nil, fmt.Errorf("basal telemetry current-rate scan: %w", err)
		}
		if valid.Valid {
			e.valid = valid.Int64
		}
		evs = append(evs, e)
	}
	if err := rows.Err(); err != nil {
		return nil, nil, fmt.Errorf("basal telemetry current-rate iteration: %w", err)
	}
	for i := range evs {
		e := evs[i]
		if !e.rate.Valid {
			continue
		}
		// Quality gate (defect fix): only a KNOWN-quality row may be returned as
		// a known current rate. An invalid/missing/stale/partial quality — even
		// with a numeric rate such as an invalid zero — is unknown, never
		// coerced to a known zero.
		if e.quality != "known" {
			continue
		}
		r := e.rate.Float64
		if math.IsNaN(r) || math.IsInf(r, 0) || r < 0 {
			continue
		}
		// Valid support: until the next event, capped at its valid_until, and
		// never extending beyond now + nothing future.
		vu := e.valid
		if i > 0 {
			next := evs[i-1].ts // evs sorted DESC; the previous element is later in time
			if vu == 0 || next < vu {
				vu = next
			}
		}
		if vu == 0 {
			vu = e.ts + MaxBasalForwardFill.Nanoseconds()
		}
		if nowNs >= e.ts && nowNs < vu {
			sample := &BasalTelemetrySample{
				Timestamp:     time.Unix(0, e.ts).UTC(),
				RateUHr:       &r,
				DataKind:      "scheduled",
				SourceEvent:   true,
				ValidFrom:     time.Unix(0, e.ts).UTC(),
				ValidUntil:    time.Unix(0, vu).UTC(),
				Quality:       "known",
				DeviceUnknown: e.dev != "" && e.dev[:min(len("urn:glooko:device:unknown:"), len(e.dev))] == "urn:glooko:device:unknown:",
			}
			return &r, sample, nil
		}
	}
	return nil, nil, nil // no currently-valid known rate: unknown, NOT zero
}
