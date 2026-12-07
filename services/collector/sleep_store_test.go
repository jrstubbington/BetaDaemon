package main

// Sleep store tests: idempotent re-sync (counts and rows stable), in-place
// content correction, and canonical payload-hash stability across equivalent
// offset spellings. Uses the existing in-memory test DB setup
// (newGlookoTestDB); no network.

import (
	"context"
	"database/sql"
	"reflect"
	"testing"
	"time"

	"betadaemon/pkg/dbschema"
)

// sleepSessionRow is a full snapshot of one stored sleep_sessions row.
type sleepSessionRow struct {
	ID          int64
	Source      string
	ExternalID  sql.NullString
	StartUTC    string
	EndUTC      string
	DurationMin float64
	DeepMin     sql.NullFloat64
	LightMin    sql.NullFloat64
	REMMin      sql.NullFloat64
	AwakeMin    sql.NullFloat64
	IsNap       sql.NullInt64
	PayloadHash string
	CreatedAt   string
	UpdatedAt   string
}

// snapshotSleepSessions reads all stored sleep sessions in a stable order.
// The single-connection test DB requires the result set to be fully iterated
// (and closed) before other operations.
func snapshotSleepSessions(t *testing.T, db *sql.DB) []sleepSessionRow {
	t.Helper()
	rows, err := db.Query(`SELECT id, source, external_id, start_utc, end_utc, duration_min,
		deep_min, light_min, rem_min, awake_min, is_nap, payload_hash, created_at, updated_at
		FROM sleep_sessions ORDER BY start_utc ASC, id ASC`)
	if err != nil {
		t.Fatalf("snapshot sleep sessions: %v", err)
	}
	defer rows.Close()
	var out []sleepSessionRow
	for rows.Next() {
		var r sleepSessionRow
		if err := rows.Scan(&r.ID, &r.Source, &r.ExternalID, &r.StartUTC, &r.EndUTC, &r.DurationMin,
			&r.DeepMin, &r.LightMin, &r.REMMin, &r.AwakeMin, &r.IsNap,
			&r.PayloadHash, &r.CreatedAt, &r.UpdatedAt); err != nil {
			t.Fatalf("scan sleep session: %v", err)
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate sleep sessions: %v", err)
	}
	return out
}

func sleepTestFloat(v float64) *float64 { return &v }

// mustSleepTestSession builds a normalized session with the computed elapsed
// duration and canonical payload hash.
func mustSleepTestSession(t *testing.T, start, end string, deep, light, rem, awake *float64) NormalizedSleepSession {
	t.Helper()
	s := NormalizedSleepSession{
		Source:   "google_health",
		StartUTC: mustGlookoTestTime(t, start),
		EndUTC:   mustGlookoTestTime(t, end),
		DeepMin:  deep,
		LightMin: light,
		REMMin:   rem,
		AwakeMin: awake,
	}
	s.DurationMin = s.EndUTC.Sub(s.StartUTC).Minutes()
	hash, err := sleepSessionPayloadHash(s)
	if err != nil {
		t.Fatalf("payload hash: %v", err)
	}
	s.PayloadHash = hash
	return s
}

// TestSleepStoreIdempotentResync proves the required upsert idempotency:
// first sync writes N rows; an identical re-sync writes zero, counts N
// unchanged, and preserves every row ID, value, and audit timestamp; a
// corrected session updates that row in place without duplicating or
// disturbing its neighbors.
func TestSleepStoreIdempotentResync(t *testing.T) {
	db := newGlookoTestDB(t)
	now := mustGlookoTestTime(t, "2026-12-05T12:00:00Z")

	sessions := []NormalizedSleepSession{
		mustSleepTestSession(t, "2026-12-05T04:00:00Z", "2026-12-05T07:00:00Z",
			sleepTestFloat(30), sleepTestFloat(120), sleepTestFloat(20), sleepTestFloat(10)),
		mustSleepTestSession(t, "2026-12-05T08:00:00Z", "2026-12-05T12:30:00Z", nil, nil, nil, nil),
		mustSleepTestSession(t, "2026-12-05T21:10:00Z", "2026-12-05T21:50:00Z", nil, nil, nil, nil),
	}

	// First sync: all three written.
	written, unchanged, err := persistSleepSessions(context.Background(), db, sessions, now)
	if err != nil {
		t.Fatalf("first persist: %v", err)
	}
	if written != 3 || unchanged != 0 {
		t.Errorf("first persist: written=%d unchanged=%d, want 3/0", written, unchanged)
	}
	rows := snapshotSleepSessions(t, db)
	if len(rows) != 3 {
		t.Fatalf("row count after first sync = %d, want 3", len(rows))
	}
	wantAudit := dbschema.CanonicalUTC(now)
	for i, r := range rows {
		if r.CreatedAt != wantAudit || r.UpdatedAt != wantAudit {
			t.Errorf("row %d audit = created %s updated %s, want %s/%s", i, r.CreatedAt, r.UpdatedAt, wantAudit, wantAudit)
		}
	}

	// Identical re-sync: zero written, all unchanged, rows byte-stable.
	written, unchanged, err = persistSleepSessions(context.Background(), db, sessions, now.Add(time.Minute))
	if err != nil {
		t.Fatalf("re-sync persist: %v", err)
	}
	if written != 0 || unchanged != 3 {
		t.Errorf("re-sync persist: written=%d unchanged=%d, want 0/3", written, unchanged)
	}
	rowsAfterResync := snapshotSleepSessions(t, db)
	if len(rowsAfterResync) != 3 {
		t.Fatalf("row count after re-sync = %d, want 3 (no duplicates)", len(rowsAfterResync))
	}
	if !reflect.DeepEqual(rows, rowsAfterResync) {
		t.Errorf("re-sync changed stored rows:\nbefore=%+v\nafter=%+v", rows, rowsAfterResync)
	}

	// Corrected content on one session: same row updated in place, same ID,
	// created_at preserved, updated_at advanced, neighbors untouched.
	later := now.Add(time.Hour)
	corrected := sessions[0]
	corrected.DeepMin = sleepTestFloat(45)
	correctedHash, err := sleepSessionPayloadHash(corrected)
	if err != nil {
		t.Fatalf("corrected payload hash: %v", err)
	}
	corrected.PayloadHash = correctedHash
	written, unchanged, err = persistSleepSessions(context.Background(), db,
		[]NormalizedSleepSession{corrected, sessions[1], sessions[2]}, later)
	if err != nil {
		t.Fatalf("corrected persist: %v", err)
	}
	if written != 1 || unchanged != 2 {
		t.Errorf("corrected persist: written=%d unchanged=%d, want 1/2", written, unchanged)
	}
	rowsCorrected := snapshotSleepSessions(t, db)
	if len(rowsCorrected) != 3 {
		t.Fatalf("row count after correction = %d, want 3", len(rowsCorrected))
	}
	got := rowsCorrected[0]
	if got.ID != rows[0].ID {
		t.Errorf("corrected row ID = %d, want %d (in-place update, no delete/reinsert)", got.ID, rows[0].ID)
	}
	if got.CreatedAt != rows[0].CreatedAt {
		t.Errorf("corrected row created_at = %s, want %s (preserved)", got.CreatedAt, rows[0].CreatedAt)
	}
	if got.UpdatedAt != dbschema.CanonicalUTC(later) {
		t.Errorf("corrected row updated_at = %s, want %s", got.UpdatedAt, dbschema.CanonicalUTC(later))
	}
	if !got.DeepMin.Valid || got.DeepMin.Float64 != 45 {
		t.Errorf("corrected deep_min = %+v, want 45", got.DeepMin)
	}
	if !reflect.DeepEqual(rowsCorrected[1], rowsAfterResync[1]) || !reflect.DeepEqual(rowsCorrected[2], rowsAfterResync[2]) {
		t.Error("correction disturbed untouched sibling rows")
	}
}

// TestSleepStoreExternalIdentityBoundsCorrection proves a stable external ID
// survives a bounds correction as an in-place update rather than a duplicate.
func TestSleepStoreExternalIdentityBoundsCorrection(t *testing.T) {
	db := newGlookoTestDB(t)
	now := mustGlookoTestTime(t, "2026-12-05T12:00:00Z")

	id := "provider-sleep-1"
	first := mustSleepTestSession(t, "2026-12-05T04:00:00Z", "2026-12-05T07:00:00Z", nil, nil, nil, nil)
	first.ExternalID = &id
	first.PayloadHash = mustSleepHash(t, first)

	written, unchanged, err := persistSleepSessions(context.Background(), db, []NormalizedSleepSession{first}, now)
	if err != nil {
		t.Fatalf("first persist: %v", err)
	}
	if written != 1 || unchanged != 0 {
		t.Fatalf("first persist: written=%d unchanged=%d, want 1/0", written, unchanged)
	}

	// Same provider identity, corrected end bound.
	corrected := mustSleepTestSession(t, "2026-12-05T04:00:00Z", "2026-12-05T07:30:00Z", nil, nil, nil, nil)
	corrected.ExternalID = &id
	corrected.PayloadHash = mustSleepHash(t, corrected)

	written, unchanged, err = persistSleepSessions(context.Background(), db, []NormalizedSleepSession{corrected}, now.Add(time.Minute))
	if err != nil {
		t.Fatalf("corrected persist: %v", err)
	}
	if written != 1 || unchanged != 0 {
		t.Errorf("corrected persist: written=%d unchanged=%d, want 1/0 (update, not duplicate)", written, unchanged)
	}
	rows := snapshotSleepSessions(t, db)
	if len(rows) != 1 {
		t.Fatalf("row count after bounds correction = %d, want 1", len(rows))
	}
	if rows[0].EndUTC != dbschema.CanonicalUTC(corrected.EndUTC) {
		t.Errorf("corrected end_utc = %s, want %s", rows[0].EndUTC, dbschema.CanonicalUTC(corrected.EndUTC))
	}
	if !rows[0].ExternalID.Valid || rows[0].ExternalID.String != id {
		t.Errorf("external_id = %+v, want %q", rows[0].ExternalID, id)
	}
}

// TestSleepStoreIdentityCollisionFailsLoudly proves that an interval occupied
// by a different non-null provider identity is an explicit collision: the
// write fails without deleting or merging either row.
func TestSleepStoreIdentityCollisionFailsLoudly(t *testing.T) {
	db := newGlookoTestDB(t)
	now := mustGlookoTestTime(t, "2026-12-05T12:00:00Z")

	idA, idB := "provider-sleep-a", "provider-sleep-b"
	a := mustSleepTestSession(t, "2026-12-05T04:00:00Z", "2026-12-05T07:00:00Z", nil, nil, nil, nil)
	a.ExternalID = &idA
	a.PayloadHash = mustSleepHash(t, a)
	if _, _, err := persistSleepSessions(context.Background(), db, []NormalizedSleepSession{a}, now); err != nil {
		t.Fatalf("persist A: %v", err)
	}

	// Same bounds, different provider identity: collision.
	b := mustSleepTestSession(t, "2026-12-05T04:00:00Z", "2026-12-05T07:00:00Z", nil, nil, nil, nil)
	b.ExternalID = &idB
	b.PayloadHash = mustSleepHash(t, b)
	written, unchanged, err := persistSleepSessions(context.Background(), db, []NormalizedSleepSession{b}, now.Add(time.Minute))
	if err == nil {
		t.Fatal("expected identity collision error, got nil")
	}
	if written != 0 || unchanged != 0 {
		t.Errorf("collision persist: written=%d unchanged=%d, want 0/0 (rolled back)", written, unchanged)
	}
	rows := snapshotSleepSessions(t, db)
	if len(rows) != 1 {
		t.Fatalf("row count after collision = %d, want 1 (nothing deleted)", len(rows))
	}
	if !rows[0].ExternalID.Valid || rows[0].ExternalID.String != idA {
		t.Errorf("surviving row external_id = %+v, want %q (row A untouched)", rows[0].ExternalID, idA)
	}
}

// TestSleepPayloadHashStableAcrossOffsetSpellings proves the canonical hash
// covers content, not wire spelling: equivalent instants expressed with
// different explicit offsets hash identically.
func TestSleepPayloadHashStableAcrossOffsetSpellings(t *testing.T) {
	utc := mustSleepTestSession(t, "2026-12-05T04:00:00Z", "2026-12-05T07:00:00Z",
		sleepTestFloat(30), nil, sleepTestFloat(20), nil)
	chicago := mustSleepTestSession(t, "2026-12-04T22:00:00-06:00", "2026-12-05T01:00:00-06:00",
		sleepTestFloat(30), nil, sleepTestFloat(20), nil)
	if utc.PayloadHash != chicago.PayloadHash {
		t.Errorf("equivalent sessions hashed differently: utc=%s chicago=%s", utc.PayloadHash, chicago.PayloadHash)
	}

	// A material content change (null -> explicit zero) must change the hash.
	changed := utc
	zero := 0.0
	changed.LightMin = &zero
	changedHash, err := sleepSessionPayloadHash(changed)
	if err != nil {
		t.Fatalf("changed hash: %v", err)
	}
	if changedHash == utc.PayloadHash {
		t.Error("null -> explicit zero stage change did not change the payload hash")
	}
}

func mustSleepHash(t *testing.T, s NormalizedSleepSession) string {
	t.Helper()
	hash, err := sleepSessionPayloadHash(s)
	if err != nil {
		t.Fatalf("payload hash: %v", err)
	}
	return hash
}
