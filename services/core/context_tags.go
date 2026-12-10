package main

// Core daily-context/confounder tag storage (design doc §6.1/§8).
//
// GUARDRAILS (docs/SLEEP_CONTEXT_TELEMETRY_DESIGN.md §1/§8):
//   - Observational annotations only. A context tag is never a model input,
//     never an exclusion window, never a scoring/grading factor. Creating,
//     editing, or deleting a tag must not call ReplayFromAffectedTimestamp,
//     prune predictions, invalidate optimizer state, or touch the clinical
//     live-state fingerprint.
//   - Allowed tag values are exactly the six-enum set; severity is null or
//     an integer 1..3 (metadata, never a numerical model multiplier).
//   - Null end means explicitly ONGOING; it is never an inferred calendar
//     day and never expires automatically.
//   - Notes are trimmed, at most 2,000 Unicode characters; blank notes
//     normalize to null. A custom tag requires nonblank descriptive notes.
//   - All timestamps are written through CanonicalUTC; range comparisons use
//     the fixed canonical text bounds, never SQLite datetime() conversion.
//   - Patch processing uses raw-message presence to distinguish an omitted
//     field (unchanged) from an explicit JSON null (clear nullable value).
//     Load/merge/validate/update happen inside one transaction.

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"betadaemon/pkg/dbschema"
)

// contextTagValidationError marks a client-input problem so handlers can map
// it to 400 without conflating it with storage failures (500) or a missing
// row (404 via ErrEventNotFound).
type contextTagValidationError struct{ msg string }

func (e *contextTagValidationError) Error() string { return e.msg }

func invalidContextTagf(format string, args ...interface{}) error {
	return &contextTagValidationError{fmt.Sprintf(format, args...)}
}

// allowedContextTags is the exact allowed tag enum (design §8.1).
func allowedContextTags() []string {
	return []string{"illness", "high_stress", "poor_sleep", "travel", "alcohol", "custom"}
}

func isValidContextTag(tag string) bool {
	switch tag {
	case "illness", "high_stress", "poor_sleep", "travel", "alcohol", "custom":
		return true
	}
	return false
}

// maxContextTagNotesRunes bounds notes after trimming.
const maxContextTagNotesRunes = 2000

// normalizeContextTagNotes trims, maps blank to null, and enforces the
// 2,000-rune bound. It returns a validation error on overlong input.
func normalizeContextTagNotes(notes *string) (*string, error) {
	if notes == nil {
		return nil, nil
	}
	trimmed := strings.TrimSpace(*notes)
	if trimmed == "" {
		return nil, nil
	}
	if len([]rune(trimmed)) > maxContextTagNotesRunes {
		return nil, invalidContextTagf("notes must be at most %d characters", maxContextTagNotesRunes)
	}
	return &trimmed, nil
}

// validateContextTag checks the merged field set. start is required; end is
// null (ongoing) or strictly later than start; a custom tag requires
// nonblank notes.
func validateContextTag(tag string, severity *int, start, end *time.Time, notes *string) error {
	if !isValidContextTag(tag) {
		return invalidContextTagf("tag must be one of: %s", strings.Join(allowedContextTags(), ", "))
	}
	if severity != nil {
		if *severity < 1 || *severity > 3 {
			return invalidContextTagf("severity must be null or an integer between 1 and 3")
		}
	}
	if start == nil || start.IsZero() {
		return invalidContextTagf("start_utc is required")
	}
	if end != nil && !end.After(*start) {
		return invalidContextTagf("end_utc must be null (ongoing) or strictly after start_utc")
	}
	if tag == "custom" && (notes == nil || strings.TrimSpace(*notes) == "") {
		return invalidContextTagf("a custom tag requires descriptive notes")
	}
	return nil
}

// ContextTag is one stored context_tags row. Nullable columns are pointers
// serialized as null (never omitted). Timestamps are the stored canonical
// fixed-width UTC strings.
type ContextTag struct {
	ID        int     `json:"id"`
	Tag       string  `json:"tag"`
	Severity  *int    `json:"severity"`
	StartUTC  string  `json:"start_utc"`
	EndUTC    *string `json:"end_utc"`
	Notes     *string `json:"notes"`
	CreatedAt string  `json:"created_at"`
	UpdatedAt string  `json:"updated_at"`
}

// ContextTagInput carries only the five editable fields for create/patch.
type ContextTagInput struct {
	Tag      string
	Severity *int
	StartUTC time.Time
	EndUTC   *time.Time
	Notes    *string
}

const contextTagColumns = `id, tag, severity, start_utc, end_utc, notes, created_at, updated_at`

// scanContextTag reads one row preserving SQL NULLs.
func scanContextTag(scanner interface{ Scan(...interface{}) error }) (ContextTag, error) {
	var t ContextTag
	var severity sql.NullInt64
	var endUTC, notes sql.NullString
	err := scanner.Scan(&t.ID, &t.Tag, &severity, &t.StartUTC, &endUTC, &notes, &t.CreatedAt, &t.UpdatedAt)
	if err != nil {
		return ContextTag{}, err
	}
	if severity.Valid {
		v := int(severity.Int64)
		t.Severity = &v
	}
	if endUTC.Valid {
		v := endUTC.String
		t.EndUTC = &v
	}
	if notes.Valid {
		v := notes.String
		t.Notes = &v
	}
	return t, nil
}

// ReadContextTagsRange returns stored tags overlapping the half-open range
// [start, end): a tag overlaps when its start is before the range end and
// its (possibly null/open-ended) end is after the range start. Full stored
// intervals are returned, never clipped records. An empty tag filter means
// all tags. Rows are ordered by start_utc descending, then id descending.
// Query, scan, and iteration errors are returned, never collapsed into an
// empty list.
func ReadContextTagsRange(ctx context.Context, conn *sql.DB, start, end time.Time, tag string) ([]ContextTag, error) {
	if conn == nil {
		return nil, errors.New("context tags: no database connection")
	}
	if !end.After(start) {
		return nil, errors.New("context tags: end must be after start")
	}
	if tag != "" && !isValidContextTag(tag) {
		return nil, invalidContextTagf("unsupported tag filter %q", tag)
	}

	query := `SELECT ` + contextTagColumns + ` FROM context_tags
		WHERE start_utc < ? AND (end_utc IS NULL OR end_utc > ?)`
	args := []interface{}{dbschema.CanonicalUTC(end), dbschema.CanonicalUTC(start)}
	if tag != "" {
		query += ` AND tag = ?`
		args = append(args, tag)
	}
	query += ` ORDER BY start_utc DESC, id DESC`

	rows, err := conn.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("context tags range query: %w", err)
	}
	defer rows.Close()

	var out []ContextTag
	for rows.Next() {
		t, err := scanContextTag(rows)
		if err != nil {
			return nil, fmt.Errorf("context tags scan: %w", err)
		}
		out = append(out, t)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("context tags iteration: %w", err)
	}
	return out, nil
}

// GetContextTagByID returns a single row or ErrEventNotFound.
func GetContextTagByID(ctx context.Context, conn *sql.DB, id int) (*ContextTag, error) {
	if conn == nil {
		return nil, errors.New("context tags: no database connection")
	}
	row := conn.QueryRowContext(ctx,
		`SELECT `+contextTagColumns+` FROM context_tags WHERE id = ?`, id)
	t, err := scanContextTag(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrEventNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("context tag by id query: %w", err)
	}
	return &t, nil
}

// CreateContextTag validates and inserts one new annotation. Creation is
// never an upsert: every successful call creates a new row. Audit timestamps
// use the supplied captured clock.
func CreateContextTag(ctx context.Context, conn *sql.DB, input ContextTagInput, now time.Time) (*ContextTag, error) {
	if conn == nil {
		return nil, errors.New("context tags: no database connection")
	}
	notes, err := normalizeContextTagNotes(input.Notes)
	if err != nil {
		return nil, err
	}
	end := input.EndUTC
	if err := validateContextTag(input.Tag, input.Severity, &input.StartUTC, end, notes); err != nil {
		return nil, err
	}

	var endArg interface{}
	if end != nil {
		endArg = dbschema.CanonicalUTC(*end)
	}
	var notesArg interface{}
	if notes != nil {
		notesArg = *notes
	}
	var severityArg interface{}
	if input.Severity != nil {
		severityArg = *input.Severity
	}
	nowUTC := dbschema.CanonicalUTC(now)

	res, err := conn.ExecContext(ctx, `INSERT INTO context_tags
		(tag, severity, start_utc, end_utc, notes, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?)`,
		input.Tag, severityArg, dbschema.CanonicalUTC(input.StartUTC), endArg, notesArg, nowUTC, nowUTC)
	if err != nil {
		return nil, fmt.Errorf("context tag insert: %w", err)
	}
	id64, err := res.LastInsertId()
	if err != nil {
		return nil, fmt.Errorf("context tag insert id: %w", err)
	}
	return GetContextTagByID(ctx, conn, int(id64))
}

// contextTagPatchFieldNames are the only editable fields; any other key in a
// patch/create body is rejected.
var contextTagPatchFieldNames = map[string]bool{
	"tag": true, "severity": true, "start_utc": true, "end_utc": true, "notes": true,
}

// rawJSONIsNull reports whether a raw JSON value is the literal null.
func rawJSONIsNull(raw json.RawMessage) bool {
	return strings.TrimSpace(string(raw)) == "null"
}

// decodeContextTagString unmarshals a required-or-optional string field.
// presentNull is returned when the raw value is an explicit JSON null.
func decodeContextTagString(field string, raw json.RawMessage) (value *string, presentNull bool, err error) {
	if rawJSONIsNull(raw) {
		return nil, true, nil
	}
	if err := json.Unmarshal(raw, &value); err != nil {
		return nil, false, invalidContextTagf("field %q must be a string", field)
	}
	if value == nil {
		return nil, true, nil
	}
	return value, false, nil
}

// decodeContextTagSeverity unmarshals an optional integer severity field.
func decodeContextTagSeverity(raw json.RawMessage) (*int, error) {
	if rawJSONIsNull(raw) {
		return nil, nil
	}
	var severity *int
	if err := json.Unmarshal(raw, &severity); err != nil {
		return nil, invalidContextTagf("field \"severity\" must be null or an integer")
	}
	return severity, nil
}

// decodeContextTagTimestamp parses an explicit-offset RFC3339 instant and
// normalizes it to UTC.
func decodeContextTagTimestamp(field string, raw json.RawMessage) (*time.Time, error) {
	value, presentNull, err := decodeContextTagString(field, raw)
	if err != nil {
		return nil, err
	}
	if presentNull || value == nil {
		return nil, invalidContextTagf("field %q may not be null", field)
	}
	parsed, parseErr := time.Parse(time.RFC3339, *value)
	if parseErr != nil {
		return nil, invalidContextTagf("field %q must be an RFC3339 timestamp with explicit offset: %v", field, parseErr)
	}
	t := parsed.UTC()
	return &t, nil
}

// PatchContextTag merges a partial update onto the existing row and writes
// it in one transaction. Raw-message presence distinguishes an omitted field
// (unchanged) from an explicit JSON null (clear a nullable value). Null
// tag/start_utc is invalid. The merged start/end and custom-note rules are
// validated before any write. An empty or equivalent patch is a successful
// no-op that returns the current record without touching updated_at.
func PatchContextTag(ctx context.Context, conn *sql.DB, id int, fields map[string]json.RawMessage, now time.Time) (*ContextTag, error) {
	if conn == nil {
		return nil, errors.New("context tags: no database connection")
	}
	for field := range fields {
		if !contextTagPatchFieldNames[field] {
			return nil, invalidContextTagf("unknown or read-only field %q", field)
		}
	}

	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("context tag patch: begin: %w", err)
	}
	committed := false
	defer func() {
		if !committed {
			_ = tx.Rollback()
		}
	}()

	row := tx.QueryRowContext(ctx, `SELECT `+contextTagColumns+` FROM context_tags WHERE id = ?`, id)
	existing, err := scanContextTag(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrEventNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("context tag patch: load: %w", err)
	}

	// Merge onto the existing values.
	tag := existing.Tag
	severity := existing.Severity
	start, err := parseCanonicalUTC(existing.StartUTC)
	if err != nil {
		return nil, err
	}
	var end *time.Time
	if existing.EndUTC != nil {
		parsed, parseErr := parseCanonicalUTC(*existing.EndUTC)
		if parseErr != nil {
			return nil, parseErr
		}
		end = &parsed
	}
	notes := existing.Notes

	if raw, ok := fields["tag"]; ok {
		value, presentNull, err := decodeContextTagString("tag", raw)
		if err != nil {
			return nil, err
		}
		if presentNull || value == nil {
			return nil, invalidContextTagf("field \"tag\" may not be null")
		}
		tag = *value
	}
	if raw, ok := fields["severity"]; ok {
		merged, err := decodeContextTagSeverity(raw)
		if err != nil {
			return nil, err
		}
		severity = merged
	}
	if raw, ok := fields["start_utc"]; ok {
		merged, err := decodeContextTagTimestamp("start_utc", raw)
		if err != nil {
			return nil, err
		}
		start = *merged
	}
	if raw, ok := fields["end_utc"]; ok {
		if rawJSONIsNull(raw) {
			end = nil // explicit null reopens an ongoing annotation
		} else {
			value, _, err := decodeContextTagString("end_utc", raw)
			if err != nil {
				return nil, err
			}
			if value == nil {
				end = nil
			} else {
				parsed, parseErr := time.Parse(time.RFC3339, *value)
				if parseErr != nil {
					return nil, invalidContextTagf("field \"end_utc\" must be an RFC3339 timestamp with explicit offset: %v", parseErr)
				}
				t := parsed.UTC()
				end = &t
			}
		}
	}
	if raw, ok := fields["notes"]; ok {
		if rawJSONIsNull(raw) {
			notes = nil
		} else {
			value, _, err := decodeContextTagString("notes", raw)
			if err != nil {
				return nil, err
			}
			merged, normErr := normalizeContextTagNotes(value)
			if normErr != nil {
				return nil, normErr
			}
			notes = merged
		}
	}

	normalizedNotes, err := normalizeContextTagNotes(notes)
	if err != nil {
		return nil, err
	}
	notes = normalizedNotes
	if err := validateContextTag(tag, severity, &start, end, notes); err != nil {
		return nil, err
	}

	// Material-change detection: an equivalent patch is a no-op that
	// preserves updated_at.
	changed := tag != existing.Tag ||
		!sameContextTagInt(severity, existing.Severity) ||
		dbschema.CanonicalUTC(start) != existing.StartUTC ||
		!sameContextTagTimePtr(end, existing.EndUTC) ||
		!sameContextTagStringPtr(notes, existing.Notes)

	if changed {
		var endArg interface{}
		if end != nil {
			endArg = dbschema.CanonicalUTC(*end)
		}
		var notesArg interface{}
		if notes != nil {
			notesArg = *notes
		}
		var severityArg interface{}
		if severity != nil {
			severityArg = *severity
		}
		if _, err := tx.ExecContext(ctx, `UPDATE context_tags SET
			tag = ?, severity = ?, start_utc = ?, end_utc = ?, notes = ?, updated_at = ?
			WHERE id = ?`,
			tag, severityArg, dbschema.CanonicalUTC(start), endArg, notesArg, dbschema.CanonicalUTC(now), id); err != nil {
			return nil, fmt.Errorf("context tag patch: update: %w", err)
		}
	}

	updated := tx.QueryRowContext(ctx, `SELECT `+contextTagColumns+` FROM context_tags WHERE id = ?`, id)
	result, err := scanContextTag(updated)
	if err != nil {
		return nil, fmt.Errorf("context tag patch: reload: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("context tag patch: commit: %w", err)
	}
	committed = true
	return &result, nil
}

// DeleteContextTagByID removes one annotation. It is an explicit user
// deletion of a new-table row only; it never deletes from any existing
// clinical table and never deletes an independently existing illness
// exclusion. A missing ID returns ErrEventNotFound.
func DeleteContextTagByID(ctx context.Context, conn *sql.DB, id int) error {
	if conn == nil {
		return errors.New("context tags: no database connection")
	}
	res, err := conn.ExecContext(ctx, `DELETE FROM context_tags WHERE id = ?`, id)
	if err != nil {
		return fmt.Errorf("context tag delete: %w", err)
	}
	if rows, _ := res.RowsAffected(); rows == 0 {
		return ErrEventNotFound
	}
	return nil
}

func sameContextTagInt(a, b *int) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return *a == *b
}

func sameContextTagStringPtr(a, b *string) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return *a == *b
}

// sameContextTagTimePtr compares a merged time against the stored canonical
// string so an equivalent patch is detected without clock skew.
func sameContextTagTimePtr(end *time.Time, stored *string) bool {
	if end == nil || stored == nil {
		return end == nil && stored == nil
	}
	return dbschema.CanonicalUTC(*end) == *stored
}

// isContextTagActiveAt reports whether any tag covers ts in the half-open interval [StartUTC, EndUTC).
func isContextTagActiveAt(ts time.Time, tags []ContextTag) bool {
	if ts.IsZero() || len(tags) == 0 {
		return false
	}
	u := ts.UTC()
	for _, tg := range tags {
		start, err := parseFlexibleTimestamp(tg.StartUTC)
		if err != nil {
			continue
		}
		if u.Before(start.UTC()) {
			continue
		}
		if tg.EndUTC == nil || strings.TrimSpace(*tg.EndUTC) == "" {
			return true
		}
		end, err := parseFlexibleTimestamp(*tg.EndUTC)
		if err != nil {
			continue
		}
		if u.Before(end.UTC()) {
			return true
		}
	}
	return false
}
