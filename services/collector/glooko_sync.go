package main

// Track A sync coordinator: bounded resumable basal telemetry ranges backed by a
// committed durable cursor, configurable overlap, and a daily deep reconciliation
// mode (TRACK_A_PLAN.md §6 A2/A4).
//
// GUARDRAILS:
//   - The legacy FetchInsulinData poll (±150s proximity writer into basal_rates)
//     keeps running unchanged in the same process. New telemetry is a separate,
//     shadow-collection destination behind an explicit feature flag (GLOOKO_BASAL_TELEMETRY).
//     Legacy poll failure and telemetry failure are logged independently; neither
//     suppresses the other.
//   - The cursor commits ONLY inside the same transaction that persists the full
//     range (events + buckets). Any failure rolls back rows AND leaves C unchanged.
//   - last_attempt is set before network work; last_success only after the full
//     range is persisted and the cursor advanced (A4).
//   - No delivered-basal stream is scheduled: delivered capability is unverified.
//     Only stream "scheduledBasal" is synced, writing scheduled events and
//     derived_schedule buckets.
//
// Range selection (A2): start = max(floor, C - overlap); end = min(target, start + maxSpan).
// Target H = clock - safetyDelay truncated to a complete UTC 5-minute boundary.

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"math"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
)

// BasalSyncConfig holds validated collector range/derivation settings (A2).
// Defaults are design choices, not measured Glooko capabilities.
type BasalSyncConfig struct {
	PollInterval      time.Duration // 5m
	Overlap           time.Duration // 2h replay window for late arrivals/corrections
	MaxRequestSpan    time.Duration // 6h per bounded HTTP range
	MaxCatchupRanges  int           // 4 per cycle
	BootstrapLookback time.Duration // 7d initial floor
	SafetyDelay       time.Duration // 5m ingestion delay
	ReconcileHorizon  time.Duration // 30d daily sweep
	MaxCarry          time.Duration // 15m unbounded-point forward-fill bound
}

// DefaultBasalSyncConfig returns the plan's proposed defaults (§6 A2).
func DefaultBasalSyncConfig() BasalSyncConfig {
	return BasalSyncConfig{
		PollInterval:      5 * time.Minute,
		Overlap:           2 * time.Hour,
		MaxRequestSpan:    6 * time.Hour,
		MaxCatchupRanges:  4,
		BootstrapLookback: 7 * 24 * time.Hour,
		SafetyDelay:       5 * time.Minute,
		ReconcileHorizon:  30 * 24 * time.Hour,
		MaxCarry:          15 * time.Minute,
	}
}

// Validate enforces positive spans and overlap < max span.
func (c BasalSyncConfig) Validate() error {
	if c.PollInterval <= 0 || c.Overlap <= 0 || c.MaxRequestSpan <= 0 ||
		c.BootstrapLookback <= 0 || c.SafetyDelay < 0 || c.ReconcileHorizon <= 0 || c.MaxCarry <= 0 {
		return errors.New("basal sync config: all spans must be positive")
	}
	if c.Overlap >= c.MaxRequestSpan {
		return errors.New("basal sync config: overlap must be smaller than max request span")
	}
	if c.MaxCatchupRanges <= 0 {
		return errors.New("basal sync config: max catch-up ranges must be positive")
	}
	return nil
}

// BasalSyncClock is injectable for deterministic tests.
type BasalSyncClock func() time.Time

// basalTelemetryEnabled gates the shadow-collection feature (default off).
func basalTelemetryEnabled() bool {
	v := strings.TrimSpace(strings.ToLower(os.Getenv("GLOOKO_BASAL_TELEMETRY")))
	return v == "1" || v == "true" || v == "yes"
}

const basalStreamName = "scheduledBasal"

// streamKey builds the logical stream identity. subjectKey is a stable pseudonymous
// account identifier (never the raw patient ID in logs); deviceKey uses the provider
// device ID when available, else an explicit unknown-device namespace scoped to the
// account+stream (plan A1 provenance contract).
func basalStreamKey(patientID string) StreamKey {
	subject := patientID
	if subject == "" {
		subject = "unknown-account"
	}
	return StreamKey{
		Source:     "glooko",
		SubjectKey: subject,
		DeviceKey:  "urn:glooko:device:unknown:" + subject,
		Stream:     basalStreamName,
	}
}

// syncStreamStateRow is the durable per-stream cursor/progress (A1/A2).
type syncStreamStateRow struct {
	RangeFloorNs   int64
	CommittedNs    int64
	TargetNs       int64 // 0 => NULL
	PendingStartNs int64 // 0 => NULL
	PendingEndNs   int64 // 0 => NULL
	LastAttemptNs  int64
	LastSuccessNs  int64
	LastError      string
	Version        int64
}

func loadSyncStreamState(db *sql.DB, sk StreamKey, mode string) (*syncStreamStateRow, error) {
	var row syncStreamStateRow
	var target, pendStart, pendEnd, lastAttempt, lastSuccess sql.NullInt64
	var errCode, errMsg sql.NullString
	err := db.QueryRow(`SELECT range_floor_utc_ns, committed_until_utc_ns, target_until_utc_ns,
		pending_start_utc_ns, pending_end_utc_ns, last_attempt_utc_ns, last_success_utc_ns,
		last_error_code, last_error_message, version
		FROM sync_stream_state WHERE source=? AND subject_key=? AND device_key=? AND stream=? AND mode=?`,
		sk.Source, sk.SubjectKey, sk.DeviceKey, sk.Stream, mode).
		Scan(&row.RangeFloorNs, &row.CommittedNs, &target, &pendStart, &pendEnd,
			&lastAttempt, &lastSuccess, &errCode, &errMsg, &row.Version)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("load sync_stream_state: %w", err)
	}
	if target.Valid {
		row.TargetNs = target.Int64
	}
	if pendStart.Valid {
		row.PendingStartNs = pendStart.Int64
	}
	if pendEnd.Valid {
		row.PendingEndNs = pendEnd.Int64
	}
	if lastAttempt.Valid {
		row.LastAttemptNs = lastAttempt.Int64
	}
	if lastSuccess.Valid {
		row.LastSuccessNs = lastSuccess.Int64
	}
	if errCode.Valid {
		row.LastError = fmt.Sprintf("%s: %s", errCode.String, errMsg.String)
	}
	return &row, nil
}

// ensureSyncStreamState bootstraps a fresh stream: explicit floor F = now - lookback,
// cursor C = F. No legacy-timestamp-derived initialization (plan A1 protocol step 4).
//
// The lookback is mode-aware (defect fix): normal incremental modes bootstrap
// from BootstrapLookback, but the daily reconciliation sweep must initialize
// from the CONFIGURED ReconcileHorizon so a 30-day horizon is actually swept
// from 30 days back, never silently truncated to the bootstrap floor.
func ensureSyncStreamState(db *sql.DB, sk StreamKey, mode string, cfg BasalSyncConfig, now time.Time) (*syncStreamStateRow, error) {
	row, err := loadSyncStreamState(db, sk, mode)
	if err != nil {
		return nil, err
	}
	if row != nil {
		return row, nil
	}
	lookback := cfg.BootstrapLookback
	if mode == "reconcile" {
		lookback = cfg.ReconcileHorizon
	}
	floorNs := now.Add(-lookback).UTC().Truncate(5 * time.Minute).UnixNano()
	// Ensure floor < now so the range CHECK (end > start) holds on first range.
	committed := floorNs
	_, err = db.Exec(`INSERT INTO sync_stream_state
		(source, subject_key, device_key, stream, mode, range_floor_utc_ns, committed_until_utc_ns,
		 last_attempt_utc_ns, last_success_utc_ns, version)
		VALUES (?, ?, ?, ?, ?, ?, ?, NULL, NULL, 0)`,
		sk.Source, sk.SubjectKey, sk.DeviceKey, sk.Stream, mode, floorNs, committed)
	if err != nil {
		return nil, fmt.Errorf("bootstrap sync_stream_state: %w", err)
	}
	return loadSyncStreamState(db, sk, mode)
}

// basalTarget truncates (clock - safetyDelay) to a complete UTC 5-minute boundary.
func basalTarget(clock time.Time, cfg BasalSyncConfig) time.Time {
	t := clock.UTC().Add(-cfg.SafetyDelay).Truncate(5 * time.Minute)
	return t
}

// nextRange picks the next bounded contiguous range: preserves pending bounds on
// restart, else start = max(floor, C - overlap), end = min(target, start + span).
func nextRange(row *syncStreamStateRow, target time.Time, cfg BasalSyncConfig) (start, end time.Time) {
	tgtNs := target.UTC().UnixNano()
	if row.PendingStartNs != 0 && row.PendingEndNs != 0 && row.PendingEndNs > row.PendingStartNs {
		return time.Unix(0, row.PendingStartNs).UTC(), time.Unix(0, row.PendingEndNs).UTC()
	}
	startNs := row.CommittedNs - cfg.Overlap.Nanoseconds()
	if startNs < row.RangeFloorNs {
		startNs = row.RangeFloorNs
	}
	if startNs > tgtNs {
		startNs = tgtNs
	}
	endNs := startNs + cfg.MaxRequestSpan.Nanoseconds()
	if endNs > tgtNs {
		endNs = tgtNs
	}
	return time.Unix(0, startNs).UTC(), time.Unix(0, endNs).UTC()
}

// SyncAttemptResult is one bounded range's outcome, returned to the coordinator (A4).
type SyncAttemptResult struct {
	AttemptID  string
	Stream     StreamKey
	Mode       string
	Start, End time.Time
	Stats      TelemetryStats
	Err        error
}

// RunBasalTelemetryCycle advances the basal telemetry stream by at most
// cfg.MaxCatchupRanges bounded ranges, then runs the daily reconciliation sweep if
// due. Each range is one HTTP fetch + one all-or-nothing transaction. The injected
// fetcher decouples network transport from persistence for tests.
type BasalRangeFetcher func(ctx context.Context, sk StreamKey, start, end time.Time) ([]BasalTelemetryEvent, *FetchPageInfo, error)

// FetchPageInfo records page/validation counts for the fetch abstraction (A2
// pagination/completeness gate). The current Glooko contract is single-response;
// pageCount > 1 is only possible in synthetic multi-page tests of the abstraction.
//
// Raw/Parsed/Invalid row counts observe the wire payload BEFORE persistence so a
// failed range still records what the provider returned (defect fix: diagnostics
// observed by the parser must survive into the failed attempt row, never be
// discarded alongside the rolled-back transaction).
type FetchPageInfo struct {
	PageCount   int
	HTTPStatus  int
	RawRows     int // entries present in the response series
	ParsedRows  int // entries that fully parsed
	InvalidRows int // entries rejected by validation
}

func RunBasalTelemetryCycle(ctx context.Context, db *sql.DB, c *GlookoClient, fetcher BasalRangeFetcher,
	cfg BasalSyncConfig, clock BasalSyncClock, sk StreamKey, patientID string) []SyncAttemptResult {

	if err := cfg.Validate(); err != nil {
		log.Printf("[GlookoBasal] invalid sync config: %v", err)
		return nil
	}
	now := clock().UTC()
	results := make([]SyncAttemptResult, 0, cfg.MaxCatchupRanges)

	state, err := ensureSyncStreamState(db, sk, "live", cfg, now)
	if err != nil {
		log.Printf("[GlookoBasal] stream=%s state error: %v", sk.Stream, err)
		return results
	}

	target := basalTarget(now, cfg)
	for i := 0; i < cfg.MaxCatchupRanges; i++ {
		start, end := nextRange(state, target, cfg)
		if !end.After(start) {
			break // caught up: target reached; recent overlap replays next cycle
		}
		res := runOneBasalRange(ctx, db, c, fetcher, cfg, clock, sk, patientID, state, start, end, "live")
		results = append(results, res)
		if res.Err != nil {
			break // cursor unchanged; exact pending interval retried on restart
		}
		// reload committed cursor
		state, err = loadSyncStreamState(db, sk, "live")
		if err != nil || state == nil {
			log.Printf("[GlookoBasal] stream=%s reload failed: %v", sk.Stream, err)
			break
		}
		if state.CommittedNs >= target.UTC().UnixNano() {
			break
		}
	}
	return results
}

// CommittedNsBefOrEq reports whether the committed cursor is at or before t.
// Retained for potential external diagnostics; the cycle loop itself relies on
// the range selection (start = max(floor, C-overlap)) which always makes
// positive forward progress without regressing C.
func (r *syncStreamStateRow) CommittedNsBefOrEq(start time.Time) bool {
	return r.CommittedNs <= start.UTC().UnixNano()
}

// runOneBasalRange fetches the ENTIRE bounded range, then persists events + buckets +
// cursor advancement in ONE transaction. Any failure: rows rolled back, cursor and
// last-success unchanged, pending bounds retained (A2 steps 4-6, A4).
func runOneBasalRange(ctx context.Context, db *sql.DB, c *GlookoClient, fetcher BasalRangeFetcher,
	cfg BasalSyncConfig, clock BasalSyncClock, sk StreamKey, patientID string,
	state *syncStreamStateRow, start, end time.Time, mode string) SyncAttemptResult {

	now := clock().UTC()
	attemptID := fmt.Sprintf("%s-%d-%d", sk.Stream, start.UnixNano(), now.UnixNano())
	res := SyncAttemptResult{AttemptID: attemptID, Stream: sk, Mode: mode, Start: start, End: end}

	if err := recordAttemptStart(db, attemptID, sk, mode, start, end, now); err != nil {
		log.Printf("[GlookoBasal] stream=%s range=[%s,%s) attempt=%s failed to record attempt start: %v",
			sk.Stream, start.UTC(), end.UTC(), attemptID, err)
	}
	if err := markLastAttempt(db, sk, mode, now, start, end); err != nil {
		log.Printf("[GlookoBasal] stream=%s mark last_attempt failed: %v", sk.Stream, err)
	}

	// Network fetch OUTSIDE any DB transaction (A2 step 4).
	events, pageInfo, fetchErr := fetcher(ctx, sk, start, end)
	if fetchErr != nil {
		res.Err = fetchErr
		failAttempt(db, attemptID, sk, mode, start, end, now, fetchErr, pageInfo)
		return res
	}
	// One transaction: events + buckets + cursor (A2 step 5 / A4).
	tx, txErr := db.BeginTx(ctx, nil)
	if txErr != nil {
		res.Err = fmt.Errorf("begin range transaction: %w", txErr)
		failAttempt(db, attemptID, sk, mode, start, end, now, res.Err, pageInfo)
		return res
	}
	defer func() { _ = tx.Rollback() }() // no-op after Commit

	// Persist with the CONFIGURED, validated carry bound (defect fix): the
	// derivation/persistence path must never silently substitute the
	// hard-coded 15-minute default for cfg.MaxCarry.
	stats, pErr := c.persistBasalRange(ctx, tx, sk, start, end, events, now, cfg.MaxCarry)
	if pErr != nil {
		res.Err = pErr
		_ = tx.Rollback()
		failAttempt(db, attemptID, sk, mode, start, end, now, pErr, pageInfo)
		return res
	}
	res.Stats = stats

	// Compare-and-swap cursor advance INSIDE the same transaction (A4 SQL).
	adv, advErr := tx.ExecContext(ctx, `UPDATE sync_stream_state
		SET committed_until_utc_ns = ?,
		    pending_start_utc_ns = NULL,
		    pending_end_utc_ns = NULL,
		    last_success_utc_ns = ?,
		    last_error_code = NULL,
		    last_error_message = NULL,
		    version = version + 1
		WHERE source = ? AND subject_key = ? AND device_key = ? AND stream = ? AND mode = ?
		  AND committed_until_utc_ns = ? AND version = ?`,
		end.UTC().UnixNano(), now.UnixNano(),
		sk.Source, sk.SubjectKey, sk.DeviceKey, sk.Stream, mode,
		state.CommittedNs, state.Version)
	if advErr != nil {
		res.Err = fmt.Errorf("cursor compare-and-swap: %w", advErr)
		_ = tx.Rollback()
		failAttempt(db, attemptID, sk, mode, start, end, now, advErr, pageInfo)
		return res
	}
	if n, _ := adv.RowsAffected(); n != 1 {
		res.Err = fmt.Errorf("cursor compare-and-swap affected %d rows, want 1 (concurrent advance?)", n)
		_ = tx.Rollback()
		failAttempt(db, attemptID, sk, mode, start, end, now, res.Err, pageInfo)
		return res
	}

	if err := finishAttemptInTx(ctx, tx, attemptID, sk, mode, start, end, now, stats, pageInfo); err != nil {
		res.Err = fmt.Errorf("complete attempt in tx: %w", err)
		_ = tx.Rollback()
		failAttempt(db, attemptID, sk, mode, start, end, now, err, pageInfo)
		return res
	}

	if err := tx.Commit(); err != nil {
		res.Err = fmt.Errorf("commit range: %w", err)
		failAttempt(db, attemptID, sk, mode, start, end, now, err, pageInfo)
		return res
	}

	log.Printf("[GlookoBasal] stream=%s mode=%s range=[%s,%s) committed: raw=%d parsed=%d invalid=%d boundary_skipped=%d inserted=%d updated=%d unchanged=%d explicit_zero=%d known_buckets=%d missing_buckets=%d newest_event=%s pages=%d",
		sk.Stream, mode, start.UTC(), end.UTC(),
		stats.RawRows, stats.ParsedRows, stats.InvalidRows, stats.BoundarySkippedRows, stats.InsertedRows, stats.UpdatedRows,
		stats.UnchangedRows, stats.ExplicitZeroRows, stats.KnownBuckets, stats.MissingBuckets,
		nsTime(stats.NewestEventNs).UTC().Format(time.RFC3339), pageInfoPageCount(pageInfo))
	return res
}

func nsTime(ns int64) time.Time {
	if ns == 0 {
		return time.Time{}
	}
	return time.Unix(0, ns).UTC()
}

func pageInfoPageCount(p *FetchPageInfo) int {
	if p == nil {
		return 0
	}
	return p.PageCount
}

// recordAttemptStart persists the attempt row BEFORE network work.
func recordAttemptStart(db *sql.DB, attemptID string, sk StreamKey, mode string, start, end, now time.Time) error {
	_, err := db.Exec(`INSERT INTO sync_range_attempts
		(attempt_id, source, subject_key, device_key, stream, mode,
		 range_start_utc_ns, range_end_utc_ns, started_at_utc_ns, status, stage)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, 'running', 'start')`,
		attemptID, sk.Source, sk.SubjectKey, sk.DeviceKey, sk.Stream, mode,
		start.UTC().UnixNano(), end.UTC().UnixNano(), now.UTC().UnixNano())
	return err
}

// markLastAttempt sets last_attempt and pending bounds before network work (A2 step 3).
func markLastAttempt(db *sql.DB, sk StreamKey, mode string, now, start, end time.Time) error {
	_, err := db.Exec(`UPDATE sync_stream_state
		SET last_attempt_utc_ns = ?, pending_start_utc_ns = ?, pending_end_utc_ns = ?
		WHERE source = ? AND subject_key = ? AND device_key = ? AND stream = ? AND mode = ?`,
		now.UTC().UnixNano(), start.UTC().UnixNano(), end.UTC().UnixNano(),
		sk.Source, sk.SubjectKey, sk.DeviceKey, sk.Stream, mode)
	return err
}

func failAttempt(db *sql.DB, attemptID string, sk StreamKey, mode string, start, end, now time.Time, err error, pageInfo *FetchPageInfo) {
	httpStatus := 0
	pages := 0
	rawRows, parsedRows, invalidRows := 0, 0, 0
	if pageInfo != nil {
		httpStatus = pageInfo.HTTPStatus
		pages = pageInfo.PageCount
		rawRows = pageInfo.RawRows
		parsedRows = pageInfo.ParsedRows
		invalidRows = pageInfo.InvalidRows
	}
	// Row/page/HTTP diagnostics are persisted on failure (defect fix): a failed
	// range still records what the provider returned, so operators can
	// distinguish "empty response" from "2 rows, 1 unparseable" at a glance.
	_, _ = db.Exec(`UPDATE sync_range_attempts
		SET status='failed', stage='fetch_or_persist', finished_at_utc_ns=?,
		    http_status=?, page_count=?, raw_rows=?, parsed_rows=?, invalid_rows=?,
		    error_code=?, error_message=?
		WHERE attempt_id = ?`,
		now.UTC().UnixNano(), httpStatus, pages, rawRows, parsedRows, invalidRows,
		"basal_range_error", err.Error(), attemptID)
	_, _ = db.Exec(`UPDATE sync_stream_state
		SET last_error_code = ?, last_error_message = ?
		WHERE source = ? AND subject_key = ? AND device_key = ? AND stream = ? AND mode = ?`,
		"basal_range_error", err.Error(),
		sk.Source, sk.SubjectKey, sk.DeviceKey, sk.Stream, mode)
	log.Printf("[GlookoBasal] stream=%s mode=%s range=[%s,%s) FAILED: %v (cursor not advanced; pending retained)",
		sk.Stream, mode, start.UTC(), end.UTC(), err)
}

func finishAttemptInTx(ctx context.Context, tx *sql.Tx, attemptID string, sk StreamKey, mode string,
	start, end, now time.Time, stats TelemetryStats, pageInfo *FetchPageInfo) error {
	httpStatus, pages := 0, 0
	if pageInfo != nil {
		httpStatus = pageInfo.HTTPStatus
		pages = pageInfo.PageCount
	}
	var newest sql.NullInt64
	if stats.NewestEventNs != 0 {
		newest = sql.NullInt64{Int64: stats.NewestEventNs, Valid: true}
	}
	_, err := tx.ExecContext(ctx, `UPDATE sync_range_attempts
		SET status='succeeded', stage='committed', finished_at_utc_ns=?,
		    http_status=?, page_count=?, raw_rows=?, parsed_rows=?, invalid_rows=?,
		    inserted_rows=?, updated_rows=?, unchanged_rows=?, explicit_zero_rows=?,
		    known_buckets=?, missing_buckets=?, newest_event_utc_ns=?
		WHERE attempt_id = ?`,
		now.UTC().UnixNano(), httpStatus, pages, stats.RawRows, stats.ParsedRows, stats.InvalidRows,
		stats.InsertedRows, stats.UpdatedRows, stats.UnchangedRows, stats.ExplicitZeroRows,
		stats.KnownBuckets, stats.MissingBuckets, newest, attemptID)
	return err
}

// --- Reconciliation (A2 step 8) -----------------------------------------------
//
// A separate durable 'reconcile' mode sweeps the trailing configured horizon in
// bounded contiguous ranges. It must never jump or rewind the live cursor: its
// own sweep progress lives in its own sync_stream_state row.

// ShouldRunBasalReconcile reports whether the reconciliation sweep should run
// this cycle: an unreadable state (attempt the sweep so its failure is
// observable, never silently skipped), a fresh/uninitialized reconcile stream,
// an INCOMPLETE sweep (the recorded sweep target has not been reached by the
// committed cursor — a per-range success is never a completed sweep, defect
// fix), or a completed sweep older than 24h (a new daily sweep of the full
// trailing horizon is then due).
func ShouldRunBasalReconcile(db *sql.DB, sk StreamKey, cfg BasalSyncConfig, now time.Time) bool {
	row, err := loadSyncStreamState(db, sk, "reconcile")
	if err != nil {
		return true
	}
	if row == nil {
		return true // fresh stream: never swept
	}
	if row.TargetNs == 0 {
		return true // no sweep initialized yet
	}
	if row.CommittedNs < row.TargetNs {
		return true // incomplete sweep: continue immediately, not in 24h (defect fix)
	}
	if row.LastSuccessNs == 0 {
		return true // no completed sweep recorded yet
	}
	return now.UTC().Sub(nsTime(row.LastSuccessNs)) >= 24*time.Hour
}

// startBasalReconcileSweep resets the reconcile mode's durable sweep state for a
// NEW sweep of the trailing configured horizon (the completed-sweep reset,
// defect fix): floor = now - ReconcileHorizon truncated to a complete UTC
// 5-minute boundary, committed cursor = floor, and target = the sweep end (the
// live committed cursor capped at now). Called when no sweep has been
// initialized or the previous sweep COMPLETED, so the full trailing horizon is
// revisited rather than resumed from the previous sweep's edge. The live cursor
// is never touched.
func startBasalReconcileSweep(db *sql.DB, sk StreamKey, cfg BasalSyncConfig, now time.Time, live *syncStreamStateRow) (*syncStreamStateRow, error) {
	sweepEndNs := min64(live.CommittedNs, now.UTC().UnixNano())
	floorNs := now.Add(-cfg.ReconcileHorizon).UTC().Truncate(5 * time.Minute).UnixNano()
	if floorNs > sweepEndNs {
		// Degenerate: the live cursor is older than the horizon — nothing to sweep.
		floorNs = sweepEndNs
	}
	if _, err := db.Exec(`UPDATE sync_stream_state
		SET range_floor_utc_ns = ?, committed_until_utc_ns = ?, target_until_utc_ns = ?,
		    pending_start_utc_ns = NULL, pending_end_utc_ns = NULL, version = version + 1
		WHERE source = ? AND subject_key = ? AND device_key = ? AND stream = ? AND mode = 'reconcile'`,
		floorNs, floorNs, sweepEndNs,
		sk.Source, sk.SubjectKey, sk.DeviceKey, sk.Stream, "reconcile"); err != nil {
		return nil, fmt.Errorf("reset reconcile sweep state: %w", err)
	}
	return loadSyncStreamState(db, sk, "reconcile")
}

// RunBasalReconcileSweep sweeps reconcile ranges older than the live overlap within
// the trailing horizon, repairing corrections/late arrivals into the same identities
// and recomputing affected buckets. A sweep is tracked as COMPLETE only when the
// committed cursor reaches its recorded target (the full horizon swept, defect
// fix); a new sweep then resets the state so the trailing horizon is revisited.
// Live cursor untouched.
func RunBasalReconcileSweep(ctx context.Context, db *sql.DB, c *GlookoClient, fetcher BasalRangeFetcher,
	cfg BasalSyncConfig, clock BasalSyncClock, sk StreamKey, patientID string, maxRanges int) []SyncAttemptResult {

	now := clock().UTC()
	results := make([]SyncAttemptResult, 0, maxRanges)
	state, err := ensureSyncStreamState(db, sk, "reconcile", cfg, now)
	if err != nil {
		log.Printf("[GlookoBasal] reconcile state error: %v", err)
		return results
	}
	live, err := loadSyncStreamState(db, sk, "live")
	if err != nil || live == nil {
		return results
	}
	// New sweep when none was initialized (no recorded target) or the previous
	// sweep COMPLETED (committed reached its target): reset so the full
	// trailing horizon is swept again. An incomplete sweep resumes from the
	// committed cursor without resetting.
	if state.TargetNs == 0 || state.CommittedNs >= state.TargetNs {
		state, err = startBasalReconcileSweep(db, sk, cfg, now, live)
		if err != nil {
			log.Printf("[GlookoBasal] reconcile sweep reset failed: %v", err)
			return results
		}
	}
	// Sweep from max(floor, committed) up to the live committed cursor (exclusive),
	// never overlapping what live already guarantees contiguous.
	sweepEnd := time.Unix(0, min64(live.CommittedNs, now.UTC().UnixNano())).UTC()
	for i := 0; i < maxRanges; i++ {
		startNs := state.CommittedNs - cfg.Overlap.Nanoseconds()
		if startNs < state.RangeFloorNs {
			startNs = state.RangeFloorNs
		}
		if startNs >= sweepEnd.UnixNano() {
			break
		}
		endNs := startNs + cfg.MaxRequestSpan.Nanoseconds()
		if endNs > sweepEnd.UnixNano() {
			endNs = sweepEnd.UnixNano()
		}
		if endNs <= startNs {
			break
		}
		start, end := time.Unix(0, startNs).UTC(), time.Unix(0, endNs).UTC()
		res := runOneBasalRange(ctx, db, c, fetcher, cfg, clock, sk, patientID, state, start, end, "reconcile")
		results = append(results, res)
		if res.Err != nil {
			break
		}
		state, err = loadSyncStreamState(db, sk, "reconcile")
		if err != nil || state == nil {
			break
		}
	}
	return results
}

func min64(a, b int64) int64 {
	if a < b {
		return a
	}
	return b
}

// --- Glooko fetch adapter ------------------------------------------------------

// FetchBasalTelemetryRange is the production fetcher: one bounded graph request for
// the basal-only series, full validation, and dynamic decode like the legacy path.
// The current Glooko wire contract is single-response (no page tokens exist in any
// observed payload); FetchPageInfo.PageCount is 1. A malformed/missing scheduledBasal
// key is an error (never silently treated as a valid empty array).
// glookoWallClockQueryBounds formats [start, end) as America/Chicago wall-clock
// timestamps with the misleading 'Z' suffix expected by /api/v3/graph/data
// (matching parseGlookoTimestamp).
func glookoWallClockQueryBounds(start, end time.Time) (string, string, error) {
	if glookoPumpLocationErr != nil || glookoPumpLocation == nil {
		return "", "", fmt.Errorf("cannot format pump-local query bounds: %v", glookoPumpLocationErr)
	}
	sLoc := start.In(glookoPumpLocation)
	eLoc := end.In(glookoPumpLocation)
	sWall := time.Date(sLoc.Year(), sLoc.Month(), sLoc.Day(), sLoc.Hour(), sLoc.Minute(), sLoc.Second(), sLoc.Nanosecond(), time.UTC)
	eWall := time.Date(eLoc.Year(), eLoc.Month(), eLoc.Day(), eLoc.Hour(), eLoc.Minute(), eLoc.Second(), eLoc.Nanosecond(), time.UTC)
	if !eWall.After(sWall) {
		// Guard against <1h spans straddling DST fall-back.
		eWall = sWall.Add(end.Sub(start))
	}
	const layout = "2006-01-02T15:04:05.000Z"
	return sWall.Format(layout), eWall.Format(layout), nil
}

func (c *GlookoClient) FetchBasalTelemetryRange(ctx context.Context, sk StreamKey, start, end time.Time) ([]BasalTelemetryEvent, *FetchPageInfo, error) {
	if c.PatientID == "" {
		return nil, nil, errors.New("not authenticated with Glooko")
	}
	startParam, endParam, err := glookoWallClockQueryBounds(start, end)
	if err != nil {
		return nil, nil, err
	}
	// Delivered-basal verdict: request ONLY the scheduled basal series. A delivered
	// basal series is NOT requested or claimed — it is unverified for this integration.
	//
	// URL construction (defect fix): the query is built with proper query encoding
	// exactly once — patient/start/end/locale flags plus ONE series[] parameter.
	// The previous opaque-path construction appended an already-encoded query to
	// the path, producing series values like "scheduledBasal?patient=p" and
	// duplicated start/end parameters on the wire.
	query := url.Values{}
	query.Set("patient", c.PatientID)
	query.Set("startDate", startParam)
	query.Set("endDate", endParam)
	query.Set("locale", "en-GB")
	query.Set("insulinTooltips", "true")
	query.Set("filterBgReadings", "true")
	query.Set("splitByDay", "false")
	query.Add("series[]", basalStreamName)

	reqURL := c.APIBase + "/api/v3/graph/data?" + query.Encode()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, reqURL, nil)
	if err != nil {
		return nil, nil, fmt.Errorf("build graph request: %w", err)
	}
	req.Header.Set("Accept", "application/json, text/plain, */*")
	req.Header.Set("X-Requested-With", "XMLHttpRequest")
	req.Header.Set("Origin", c.DashboardOrigin)
	req.Header.Set("Referer", c.DashboardOrigin+"/")
	req.Header.Set("User-Agent", "Mozilla/5.0 (Macintosh; Intel Mac OS X 10.15; rv:148.0) Gecko/20100101 Firefox/148.0")

	resp, err := c.Client.Do(req)
	if err != nil {
		return nil, nil, fmt.Errorf("graph transport: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, &FetchPageInfo{PageCount: 1, HTTPStatus: resp.StatusCode},
			fmt.Errorf("graph http status %d for stream=%s range=[%s,%s)", resp.StatusCode, sk.Stream, start.UTC(), end.UTC())
	}

	var data map[string]interface{}
	if err := json.NewDecoder(resp.Body).Decode(&data); err != nil {
		return nil, &FetchPageInfo{PageCount: 1, HTTPStatus: resp.StatusCode}, fmt.Errorf("decode graph body: %w", err)
	}
	seriesMap, ok := data["series"].(map[string]interface{})
	if !ok {
		return nil, &FetchPageInfo{PageCount: 1, HTTPStatus: resp.StatusCode}, errors.New("no series data found in response")
	}
	raw, ok := seriesMap[basalStreamName].([]interface{})
	if !ok {
		// A missing or wrong-typed required basal key is a FAILED range, not success.
		return nil, &FetchPageInfo{PageCount: 1, HTTPStatus: resp.StatusCode},
			fmt.Errorf("stream=%s: required series missing or wrong type in response", basalStreamName)
	}

	// Diagnostics observed before persistence (defect fix): raw counts the wire
	// entries; parsed/invalid accumulate per entry so a failed range still
	// records exactly how far the payload got.
	pageInfo := &FetchPageInfo{PageCount: 1, HTTPStatus: resp.StatusCode, RawRows: len(raw)}

	events := make([]BasalTelemetryEvent, 0, len(raw))
	for _, bRaw := range raw {
		b, ok := bRaw.(map[string]interface{})
		if !ok {
			pageInfo.InvalidRows++
			return nil, pageInfo, errors.New("scheduledBasal entry is not an object")
		}
		tsStr, _ := b["timestamp"].(string)
		if strings.TrimSpace(tsStr) == "" {
			pageInfo.InvalidRows++
			return nil, pageInfo, errors.New("scheduledBasal entry missing timestamp")
		}
		parsed := c.parseGlookoTimestamp(tsStr)
		if parsed.IsZero() {
			pageInfo.InvalidRows++
			return nil, pageInfo, fmt.Errorf("scheduledBasal entry timestamp %q unparseable", tsStr)
		}
		// Rate alias resolution with conflict rejection (plan §1.1): a negative alias
		// must not be bypassed by a later nonnegative alias.
		var rate *float64
		var conflict bool
		for _, field := range []string{"basalRate", "rate", "value", "y", "scheduledBasalRate"} {
			v, ok := b[field].(float64)
			if !ok {
				continue
			}
			if v < 0 || math.IsNaN(v) || math.IsInf(v, 0) {
				conflict = true
				break
			}
			r := v
			rate = &r
			break
		}
		if conflict || rate == nil {
			pageInfo.InvalidRows++
			return nil, pageInfo, fmt.Errorf("scheduledBasal entry at %s has invalid/missing rate", tsStr)
		}
		evID, _ := b["id"].(string)
		events = append(events, BasalTelemetryEvent{
			Source:        sk.Source,
			SubjectKey:    sk.SubjectKey,
			DeviceKey:     sk.DeviceKey,
			Stream:        sk.Stream,
			ProviderEvent: evID,
			EventType:     "basal_rate_change",
			Timestamp:     parsed,
			RawTimestamp:  tsStr,
			TimezoneName:  "America/Chicago",
			RateUHr:       rate,
		})
		// Count each fully parsed entry as it lands, so an error partway through
		// the series still reports how many rows parsed before the failure.
		pageInfo.ParsedRows++
	}
	return events, pageInfo, nil
}
