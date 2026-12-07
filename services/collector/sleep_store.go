package main

// Sleep session store: provider-neutral normalized records, canonical-content
// payload hashing, and idempotent UTC upserts keyed on the required
// UNIQUE(source, start_utc, end_utc) constraint.
//
// Hashing/idempotency precedent is the basal store (glooko_basal_store.go):
// the payload hash covers canonical clinical content only — never fetch time,
// raw JSON ordering, or audit times — and the upsert distinguishes inserted,
// updated, and unchanged records by a pre-read identity/content comparison
// (SQLite affected-row counts alone cannot distinguish unchanged).
//
// Identity rules (design doc §5.4, simplified per the collector scope):
//   - A stable provider external ID, when present, identifies the row across
//     boundary corrections; the interval key is the complete fallback when
//     the provider supplies no stable identity.
//   - If the interval key and the external identity identify two DIFFERENT
//     rows, that is an explicit collision: fail loudly, never delete or merge
//     either row.
//   - Same canonical content hash means no update at all: row ID, values,
//     created_at and updated_at are all preserved.
//   - Plain INSERT/UPDATE (never INSERT OR REPLACE, which can delete a row
//     and change its ID); database uniqueness is the final concurrent-writer
//     guard, and a constraint race rolls back the whole window for a later
//     poll to retry.

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"betadaemon/pkg/dbschema"
)

// NormalizedSleepSession is one provider-neutral, UTC-normalized sleep
// session ready for persistence. Nullable stage totals and nap classification
// are pointers so SQL NULL (unknown) stays distinct from an explicit zero or
// false.
type NormalizedSleepSession struct {
	Source      string
	ExternalID  *string
	StartUTC    time.Time
	EndUTC      time.Time
	DurationMin float64
	DeepMin     *float64
	LightMin    *float64
	REMMin      *float64
	AwakeMin    *float64
	IsNap       *bool
	PayloadHash string
}

// sleepHashContent is the fixed-order canonical content structure hashed by
// sleepSessionPayloadHash. Field order is fixed by the struct definition, so
// encoding/json output is deterministic. Pointer nil marshals to null,
// keeping unknown distinct from an explicit zero.
type sleepHashContent struct {
	Domain      string   `json:"domain"`
	Source      string   `json:"source"`
	ExternalID  *string  `json:"external_id"`
	StartUTC    string   `json:"start_utc"`
	EndUTC      string   `json:"end_utc"`
	DurationMin float64  `json:"duration_min"`
	DeepMin     *float64 `json:"deep_min"`
	LightMin    *float64 `json:"light_min"`
	REMMin      *float64 `json:"rem_min"`
	AwakeMin    *float64 `json:"awake_min"`
	IsNap       *bool    `json:"is_nap"`
}

// sleepSessionPayloadHash hashes the canonical content of one session,
// domain-separated as sleep_v1, with SHA-256 and lowercase hex. It excludes
// fetch time, raw JSON ordering/whitespace, local offset spelling, audit
// times, and the hash field itself. Negative zero is normalized to zero.
// Nonfinite values surface as json.Marshal errors rather than being silently
// coerced.
func sleepSessionPayloadHash(session NormalizedSleepSession) (string, error) {
	content := sleepHashContent{
		Domain:      "sleep_v1",
		Source:      session.Source,
		ExternalID:  session.ExternalID,
		StartUTC:    dbschema.CanonicalUTC(session.StartUTC),
		EndUTC:      dbschema.CanonicalUTC(session.EndUTC),
		DurationMin: normalizeSleepNegativeZero(session.DurationMin),
		DeepMin:     normalizeSleepNullableNegativeZero(session.DeepMin),
		LightMin:    normalizeSleepNullableNegativeZero(session.LightMin),
		REMMin:      normalizeSleepNullableNegativeZero(session.REMMin),
		AwakeMin:    normalizeSleepNullableNegativeZero(session.AwakeMin),
		IsNap:       session.IsNap,
	}
	payload, err := json.Marshal(content)
	if err != nil {
		return "", fmt.Errorf("sleep payload hash: %w", err)
	}
	sum := sha256.Sum256(payload)
	return hex.EncodeToString(sum[:]), nil
}

// normalizeSleepNegativeZero maps -0.0 to +0.0 so equivalent values hash
// identically.
func normalizeSleepNegativeZero(v float64) float64 {
	if v == 0 {
		return 0
	}
	return v
}

func normalizeSleepNullableNegativeZero(v *float64) *float64 {
	if v == nil {
		return nil
	}
	n := normalizeSleepNegativeZero(*v)
	return &n
}

// nullableSleepFloat converts a pointer stage total to a SQL argument,
// preserving SQL NULL for unknown.
func nullableSleepFloat(v *float64) interface{} {
	if v == nil {
		return nil
	}
	return *v
}

// nullableSleepBool converts a pointer nap classification to a SQL 0/1/NULL
// argument, preserving SQL NULL for unknown.
func nullableSleepBool(v *bool) interface{} {
	if v == nil {
		return nil
	}
	if *v {
		return 1
	}
	return 0
}

// upsertSleepSession writes one normalized session inside the caller's
// transaction. It returns written=true when a row was inserted or materially
// updated, and written=false when the persisted canonical content is
// unchanged (row ID, values, and audit times all preserved).
//
// Lookup order: the required interval key (source, start_utc, end_utc), then
// the stable provider identity (source, external_id) when present. A row with
// an unknown external identity may acquire the verified identity later; a
// session without identity never clears an existing one (COALESCE).
func upsertSleepSession(ctx context.Context, tx *sql.Tx, session NormalizedSleepSession, now time.Time) (written bool, err error) {
	startUTC := dbschema.CanonicalUTC(session.StartUTC)
	endUTC := dbschema.CanonicalUTC(session.EndUTC)
	nowUTC := dbschema.CanonicalUTC(now)

	// Interval-keyed preflight (the required UNIQUE(source, start_utc, end_utc)).
	var boundsID int64
	var boundsHash string
	var boundsExternalID sql.NullString
	boundsErr := tx.QueryRowContext(ctx,
		`SELECT id, payload_hash, external_id FROM sleep_sessions WHERE source = ? AND start_utc = ? AND end_utc = ?`,
		session.Source, startUTC, endUTC).Scan(&boundsID, &boundsHash, &boundsExternalID)
	hasBounds := true
	switch {
	case errors.Is(boundsErr, sql.ErrNoRows):
		hasBounds = false
	case boundsErr != nil:
		return false, fmt.Errorf("sleep interval preflight: %w", boundsErr)
	}

	// Provider-identity preflight, only when a stable external ID exists.
	hasExt := false
	var extID int64
	var extHash string
	if session.ExternalID != nil {
		extErr := tx.QueryRowContext(ctx,
			`SELECT id, payload_hash FROM sleep_sessions WHERE source = ? AND external_id = ?`,
			session.Source, *session.ExternalID).Scan(&extID, &extHash)
		switch {
		case errors.Is(extErr, sql.ErrNoRows):
			// No row carries this identity yet.
		case extErr != nil:
			return false, fmt.Errorf("sleep identity preflight: %w", extErr)
		default:
			hasExt = true
		}
	}

	// A matching interval occupied by a DIFFERENT non-null provider identity
	// is an explicit identity collision, not an unchanged record and never
	// permission to overwrite another provider record (design §5.4).
	if hasBounds && session.ExternalID != nil && boundsExternalID.Valid && boundsExternalID.String != *session.ExternalID {
		return false, fmt.Errorf("sleep session identity collision: interval %s..%s holds row %d with external id %q, refusing to overwrite it with external id %q",
			startUTC, endUTC, boundsID, boundsExternalID.String, *session.ExternalID)
	}

	targetID, targetHash, found := int64(0), "", false
	switch {
	case hasBounds && hasExt:
		if boundsID != extID {
			// Explicit identity collision: the interval is occupied by a
			// different provider record. Fail loudly; never delete or merge.
			return false, fmt.Errorf("sleep session identity collision: interval %s..%s holds row %d while external id %q holds row %d; refusing to overwrite either",
				startUTC, endUTC, boundsID, *session.ExternalID, extID)
		}
		targetID, targetHash, found = boundsID, boundsHash, true
	case hasExt:
		// Stable identity with corrected bounds: update that row in place.
		targetID, targetHash, found = extID, extHash, true
	case hasBounds:
		// Interval key fallback (also the complete fallback for missing
		// provider identity); the row may acquire the identity now.
		targetID, targetHash, found = boundsID, boundsHash, true
	}

	if !found {
		var extArg interface{}
		if session.ExternalID != nil {
			extArg = *session.ExternalID
		}
		// Plain INSERT (never INSERT OR REPLACE): a constraint race with a
		// concurrent writer surfaces as an error, rolling back the window
		// for a later poll to retry.
		_, err := tx.ExecContext(ctx, `INSERT INTO sleep_sessions (
			source, external_id, start_utc, end_utc, duration_min,
			deep_min, light_min, rem_min, awake_min, is_nap,
			payload_hash, created_at, updated_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			session.Source, extArg, startUTC, endUTC, session.DurationMin,
			nullableSleepFloat(session.DeepMin), nullableSleepFloat(session.LightMin),
			nullableSleepFloat(session.REMMin), nullableSleepFloat(session.AwakeMin),
			nullableSleepBool(session.IsNap),
			session.PayloadHash, nowUTC, nowUTC)
		if err != nil {
			return false, fmt.Errorf("sleep insert: %w", err)
		}
		return true, nil
	}

	if targetHash == session.PayloadHash {
		// Same canonical content: no update at all — preserve ID, values,
		// created_at and updated_at.
		return false, nil
	}

	var extArg interface{}
	if session.ExternalID != nil {
		extArg = *session.ExternalID
	}
	_, err = tx.ExecContext(ctx, `UPDATE sleep_sessions SET
		external_id = COALESCE(?, external_id),
		start_utc = ?, end_utc = ?, duration_min = ?,
		deep_min = ?, light_min = ?, rem_min = ?, awake_min = ?, is_nap = ?,
		payload_hash = ?, updated_at = ?
		WHERE id = ?`,
		extArg, startUTC, endUTC, session.DurationMin,
		nullableSleepFloat(session.DeepMin), nullableSleepFloat(session.LightMin),
		nullableSleepFloat(session.REMMin), nullableSleepFloat(session.AwakeMin),
		nullableSleepBool(session.IsNap),
		session.PayloadHash, nowUTC, targetID)
	if err != nil {
		return false, fmt.Errorf("sleep update: %w", err)
	}
	return true, nil
}

// persistSleepSessions persists one fully fetched/normalized window's valid
// sessions in a single transaction: no network work happens while it is open,
// and any query/constraint/write/commit failure rolls back the whole window
// and returns an error with zero committed writes (a later poll retries).
// Written/unchanged counters are only reported after a successful commit.
func persistSleepSessions(ctx context.Context, conn *sql.DB, sessions []NormalizedSleepSession, now time.Time) (written, unchanged int, err error) {
	if conn == nil {
		return 0, 0, errors.New("sleep persist: nil database handle")
	}
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return 0, 0, fmt.Errorf("sleep persist: begin: %w", err)
	}
	for _, session := range sessions {
		w, err := upsertSleepSession(ctx, tx, session, now)
		if err != nil {
			_ = tx.Rollback()
			return 0, 0, fmt.Errorf("sleep persist: %w", err)
		}
		if w {
			written++
		} else {
			unchanged++
		}
	}
	if err := tx.Commit(); err != nil {
		return 0, 0, fmt.Errorf("sleep persist: commit: %w", err)
	}
	return written, unchanged, nil
}
