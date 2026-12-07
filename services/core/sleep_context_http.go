package main

// Sleep + context telemetry HTTP handlers (design doc §6.2/§7/§8).
//
// GUARDRAILS (docs/SLEEP_CONTEXT_TELEMETRY_DESIGN.md §1/§6):
//   - Observational endpoints only. No handler here calls
//     ReplayFromAffectedTimestamp, prunes predictions, invalidates optimizer
//     state, or mutates the live-state fingerprint. Mutation responses carry
//     no replayed_from/state/dose fields.
//   - Handlers obtain the current DB at request time (getDB) and check
//     new-feature readiness; an unavailable DB or a failed new-feature schema
//     is 503, never a 200 empty array or a zero sleep value.
//   - Error bodies are {"error":"..."} through the existing JSON helper; no
//     raw SQL, tokens, private notes, or provider bodies reach the browser.
//     Unexpected storage errors are logged server-side and sanitized.
//   - Unsupported methods return JSON 405 with an Allow header. The outer
//     CORS wrapper supplies OPTIONS.
//
// Route contract (registered in buildAPIMux):
//   GET    /api/sleep/sessions      range read (start/end RFC3339, optional source)
//   GET    /api/sleep/summary       trailing-24h summary (optional at anchor)
//   GET    /api/context_tags        range list (start/end RFC3339, optional tag)
//   POST   /api/context_tags        create (201 + created row)
//   GET    /api/context_tags/{id}   single row (200/404)
//   PATCH  /api/context_tags/{id}   partial update incl. closing end_utc (200 + updated row)
//   PUT    /api/context_tags/{id}   same as PATCH
//   DELETE /api/context_tags/{id}   delete (204; 404 when absent)

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"time"

	"betadaemon/pkg/dbschema"
)

// maxSleepContextBodyBytes bounds POST/PATCH bodies (design §6.2).
const maxSleepContextBodyBytes = 16 * 1024

// sleepContextDefaultRangeDays is the default trailing range when both
// start and end are omitted (design §6.2).
const sleepContextDefaultRangeDays = 7

// sleepContextMaxRangeDays bounds any explicit requested range.
const sleepContextMaxRangeDays = 366

// parseSleepContextRange parses the shared start/end range contract: both
// parameters are explicit-offset RFC3339 instants normalized to UTC; both
// absent defaults to the trailing seven elapsed days ending at the supplied
// captured clock; exactly one absent is an error; end must be after start
// and at most 366 elapsed days.
func parseSleepContextRange(r *http.Request, now time.Time) (start, end time.Time, err error) {
	q := r.URL.Query()
	startStr, endStr := q.Get("start"), q.Get("end")
	if startStr == "" && endStr == "" {
		end = now.UTC()
		return end.Add(-time.Duration(sleepContextDefaultRangeDays) * 24 * time.Hour), end, nil
	}
	if startStr == "" || endStr == "" {
		return time.Time{}, time.Time{}, errors.New("both start and end must be provided (or both omitted for the trailing 7 days)")
	}
	start, err = time.Parse(time.RFC3339, startStr)
	if err != nil {
		return time.Time{}, time.Time{}, fmt.Errorf("start must be an RFC3339 timestamp with explicit offset: %v", err)
	}
	end, err = time.Parse(time.RFC3339, endStr)
	if err != nil {
		return time.Time{}, time.Time{}, fmt.Errorf("end must be an RFC3339 timestamp with explicit offset: %v", err)
	}
	start, end = start.UTC(), end.UTC()
	if !end.After(start) {
		return time.Time{}, time.Time{}, errors.New("end must be after start")
	}
	if end.Sub(start) > time.Duration(sleepContextMaxRangeDays)*24*time.Hour {
		return time.Time{}, time.Time{}, fmt.Errorf("range must be at most %d elapsed days", sleepContextMaxRangeDays)
	}
	return start, end, nil
}

// sleepContextDB returns the current DB handle when the new-feature schema is
// ready. Otherwise it writes a 503 and returns nil. Readiness is checked on
// the current handle at request time, never cached across reconnects.
func sleepContextDB(w http.ResponseWriter) *sql.DB {
	conn := getDB()
	if conn == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "sleep/context telemetry unavailable: database not ready")
		return nil
	}
	ready, err := dbschema.SleepContextTelemetrySchemaReady(conn)
	if err != nil || !ready {
		writeJSONError(w, http.StatusServiceUnavailable, "sleep/context telemetry unavailable: schema not ready")
		return nil
	}
	return conn
}

// writeSleepContextMethodNotAllowed emits the JSON 405 with an Allow header.
func writeSleepContextMethodNotAllowed(w http.ResponseWriter, allow string) {
	w.Header().Set("Allow", allow)
	writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
}

// decodeStrictJSONObject decodes exactly one JSON object with no unknown
// keys and no trailing data, enforcing the 16 KiB body bound.
func decodeStrictJSONObject(w http.ResponseWriter, r *http.Request, allowedFields map[string]bool) (map[string]json.RawMessage, bool) {
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxSleepContextBodyBytes))
	var raw map[string]json.RawMessage
	if err := dec.Decode(&raw); err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			writeJSONError(w, http.StatusBadRequest, "request body exceeds the 16 KiB limit")
			return nil, false
		}
		writeJSONError(w, http.StatusBadRequest, "invalid request body: expected a single JSON object: "+err.Error())
		return nil, false
	}
	if err := dec.Decode(&json.RawMessage{}); !errors.Is(err, io.EOF) {
		writeJSONError(w, http.StatusBadRequest, "invalid request body: trailing data after JSON object")
		return nil, false
	}
	for field := range raw {
		if !allowedFields[field] {
			writeJSONError(w, http.StatusBadRequest, fmt.Sprintf("unknown or read-only field %q", field))
			return nil, false
		}
	}
	return raw, true
}

// mapSleepContextStorageError sanitizes unexpected storage failures: details
// are logged server-side, the browser sees a generic 500 message.
func mapSleepContextStorageError(w http.ResponseWriter, err error) {
	log.Printf("[SleepContext] storage error: %v", err)
	writeJSONError(w, http.StatusInternalServerError, "sleep/context storage error")
}

// handleGetSleepSessions serves GET /api/sleep/sessions.
func handleGetSleepSessions(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeSleepContextMethodNotAllowed(w, http.MethodGet)
		return
	}
	conn := sleepContextDB(w)
	if conn == nil {
		return
	}
	start, end, err := parseSleepContextRange(r, time.Now().UTC())
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	source := r.URL.Query().Get("source")
	if source != "" && source != "google_health" && source != "manual" {
		writeJSONError(w, http.StatusBadRequest, "source must be 'google_health' or 'manual'")
		return
	}
	sessions, err := ReadSleepSessionsRange(context.Background(), conn, start, end, source)
	if err != nil {
		mapSleepContextStorageError(w, err)
		return
	}
	if sessions == nil {
		sessions = []SleepSession{}
	}
	writeJSON(w, http.StatusOK, map[string]interface{}{
		"start_utc": dbschema.CanonicalUTC(start),
		"end_utc":   dbschema.CanonicalUTC(end),
		"sessions":  sessions,
	})
}

// handleGetSleepSummary serves GET /api/sleep/summary. The optional at
// parameter is an explicit-offset RFC3339 anchor; absent uses one captured
// current UTC clock. The window is always the trailing 24 elapsed hours.
func handleGetSleepSummary(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeSleepContextMethodNotAllowed(w, http.MethodGet)
		return
	}
	conn := sleepContextDB(w)
	if conn == nil {
		return
	}
	q := r.URL.Query()
	if q.Has("start") || q.Has("end") {
		writeJSONError(w, http.StatusBadRequest, "start/end are not supported on the summary endpoint; use the optional at anchor")
		return
	}
	at := time.Now().UTC()
	if atStr := q.Get("at"); atStr != "" {
		parsed, err := time.Parse(time.RFC3339, atStr)
		if err != nil {
			writeJSONError(w, http.StatusBadRequest, "at must be an RFC3339 timestamp with explicit offset: "+err.Error())
			return
		}
		at = parsed.UTC()
	}
	summary, err := GetSleepSummary24h(context.Background(), conn, at)
	if err != nil {
		mapSleepContextStorageError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, summary)
}

// handleContextTagsCollection serves GET/POST /api/context_tags.
func handleContextTagsCollection(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		conn := sleepContextDB(w)
		if conn == nil {
			return
		}
		start, end, err := parseSleepContextRange(r, time.Now().UTC())
		if err != nil {
			writeJSONError(w, http.StatusBadRequest, err.Error())
			return
		}
		tag := r.URL.Query().Get("tag")
		if tag != "" && !isValidContextTag(tag) {
			writeJSONError(w, http.StatusBadRequest, "tag must be one of: illness, high_stress, poor_sleep, travel, alcohol, custom")
			return
		}
		tags, err := ReadContextTagsRange(context.Background(), conn, start, end, tag)
		if err != nil {
			var validation *contextTagValidationError
			if errors.As(err, &validation) {
				writeJSONError(w, http.StatusBadRequest, err.Error())
				return
			}
			mapSleepContextStorageError(w, err)
			return
		}
		if tags == nil {
			tags = []ContextTag{}
		}
		writeJSON(w, http.StatusOK, map[string]interface{}{
			"start_utc":    dbschema.CanonicalUTC(start),
			"end_utc":      dbschema.CanonicalUTC(end),
			"context_tags": tags,
		})
	case http.MethodPost:
		conn := sleepContextDB(w)
		if conn == nil {
			return
		}
		raw, ok := decodeStrictJSONObject(w, r, contextTagPatchFieldNames)
		if !ok {
			return
		}
		input, err := contextTagInputFromRaw(raw)
		if err != nil {
			writeJSONError(w, http.StatusBadRequest, err.Error())
			return
		}
		created, err := CreateContextTag(context.Background(), conn, input, time.Now().UTC())
		if err != nil {
			var validation *contextTagValidationError
			if errors.As(err, &validation) {
				writeJSONError(w, http.StatusBadRequest, err.Error())
				return
			}
			mapSleepContextStorageError(w, err)
			return
		}
		w.Header().Set("Location", fmt.Sprintf("/api/context_tags/%d", created.ID))
		writeJSON(w, http.StatusCreated, created)
	default:
		writeSleepContextMethodNotAllowed(w, http.MethodGet+", "+http.MethodPost)
	}
}

// contextTagInputFromRaw builds a ContextTagInput from a strict create body:
// tag and start_utc are required; severity, end_utc, and notes are optional.
func contextTagInputFromRaw(raw map[string]json.RawMessage) (ContextTagInput, error) {
	var input ContextTagInput

	tagRaw, ok := raw["tag"]
	if !ok || rawJSONIsNull(tagRaw) {
		return input, invalidContextTagf("field \"tag\" is required")
	}
	tagValue, presentNull, err := decodeContextTagString("tag", tagRaw)
	if err != nil {
		return input, err
	}
	if presentNull || tagValue == nil {
		return input, invalidContextTagf("field \"tag\" is required")
	}
	input.Tag = *tagValue

	if rawSeverity, ok := raw["severity"]; ok {
		severity, err := decodeContextTagSeverity(rawSeverity)
		if err != nil {
			return input, err
		}
		input.Severity = severity
	}

	startRaw, ok := raw["start_utc"]
	if !ok || rawJSONIsNull(startRaw) {
		return input, invalidContextTagf("field \"start_utc\" is required")
	}
	start, err := decodeContextTagTimestamp("start_utc", startRaw)
	if err != nil {
		return input, err
	}
	input.StartUTC = *start

	if rawEnd, ok := raw["end_utc"]; ok && !rawJSONIsNull(rawEnd) {
		endValue, _, err := decodeContextTagString("end_utc", rawEnd)
		if err != nil {
			return input, err
		}
		if endValue != nil {
			parsed, parseErr := time.Parse(time.RFC3339, *endValue)
			if parseErr != nil {
				return input, invalidContextTagf("field \"end_utc\" must be an RFC3339 timestamp with explicit offset: %v", parseErr)
			}
			t := parsed.UTC()
			input.EndUTC = &t
		}
	}

	if rawNotes, ok := raw["notes"]; ok && !rawJSONIsNull(rawNotes) {
		notesValue, _, err := decodeContextTagString("notes", rawNotes)
		if err != nil {
			return input, err
		}
		merged, normErr := normalizeContextTagNotes(notesValue)
		if normErr != nil {
			return input, normErr
		}
		input.Notes = merged
	}
	return input, nil
}

// handleContextTagByID serves GET/PATCH/PUT/DELETE /api/context_tags/{id}.
func handleContextTagByID(w http.ResponseWriter, r *http.Request) {
	id, err := extractRecordID(r, "/api/context_tags/")
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	switch r.Method {
	case http.MethodGet:
		conn := sleepContextDB(w)
		if conn == nil {
			return
		}
		tag, err := GetContextTagByID(context.Background(), conn, id)
		if err != nil {
			if errors.Is(err, ErrEventNotFound) {
				writeJSONError(w, http.StatusNotFound, "context tag not found")
				return
			}
			mapSleepContextStorageError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, tag)
	case http.MethodPatch, http.MethodPut:
		conn := sleepContextDB(w)
		if conn == nil {
			return
		}
		raw, ok := decodeStrictJSONObject(w, r, contextTagPatchFieldNames)
		if !ok {
			return
		}
		updated, err := PatchContextTag(context.Background(), conn, id, raw, time.Now().UTC())
		if err != nil {
			var validation *contextTagValidationError
			switch {
			case errors.As(err, &validation):
				writeJSONError(w, http.StatusBadRequest, err.Error())
			case errors.Is(err, ErrEventNotFound):
				writeJSONError(w, http.StatusNotFound, "context tag not found")
			default:
				mapSleepContextStorageError(w, err)
			}
			return
		}
		writeJSON(w, http.StatusOK, updated)
	case http.MethodDelete:
		conn := sleepContextDB(w)
		if conn == nil {
			return
		}
		if err := DeleteContextTagByID(context.Background(), conn, id); err != nil {
			if errors.Is(err, ErrEventNotFound) {
				writeJSONError(w, http.StatusNotFound, "context tag not found")
				return
			}
			mapSleepContextStorageError(w, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	default:
		writeSleepContextMethodNotAllowed(w, http.MethodGet+", "+http.MethodPatch+", "+http.MethodPut+", "+http.MethodDelete)
	}
}
