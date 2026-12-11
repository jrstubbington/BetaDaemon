package main

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"

	"betadaemon/core/optimizer"
	"betadaemon/pkg/delivery"
)

// ExclusionWindow represents a time range excluded from SystemID refits,
// coherence RMSE checks, and (for site failures) active subcutaneous depot tracking.
type ExclusionWindow struct {
	ID        int       `json:"id"`
	StartTS   time.Time `json:"start_ts"`
	EndTS     time.Time `json:"end_ts"`
	Reason    string    `json:"reason"`
	Notes     string    `json:"notes"`
	CreatedAt time.Time `json:"created_at"`
}

var allowedExclusionReasons = map[string]bool{
	"site_leak":  true,
	"occlusion":  true,
	"bad_sensor": true,
	"illness":    true,
}

// NormalizeExclusionReason validates and normalizes an exclusion reason string,
// defaulting empty input to "site_leak".
func NormalizeExclusionReason(raw string) (string, error) {
	norm := strings.ToLower(strings.TrimSpace(raw))
	if norm == "" {
		return "site_leak", nil
	}
	if !allowedExclusionReasons[norm] {
		return "", fmt.Errorf("invalid exclusion reason %q (expected site_leak, occlusion, bad_sensor, or illness)", raw)
	}
	return norm, nil
}

func scanExclusionWindow(scanner interface {
	Scan(dest ...interface{}) error
}) (*ExclusionWindow, error) {
	var w ExclusionWindow
	var startStr, endStr, createdStr string
	if err := scanner.Scan(&w.ID, &startStr, &endStr, &w.Reason, &w.Notes, &createdStr); err != nil {
		return nil, err
	}
	if ts, err := parseFlexibleTimestamp(startStr); err == nil {
		w.StartTS = ts.UTC()
	}
	if ts, err := parseFlexibleTimestamp(endStr); err == nil {
		w.EndTS = ts.UTC()
	}
	if ts, err := parseFlexibleTimestamp(createdStr); err == nil {
		w.CreatedAt = ts.UTC()
	}
	return &w, nil
}

// CreateExclusionWindow validates and persists a new exclusion window in SQLite.
func CreateExclusionWindow(startTS, endTS time.Time, reason, notes string) (*ExclusionWindow, error) {
	if startTS.IsZero() || endTS.IsZero() {
		return nil, fmt.Errorf("start_ts and end_ts are required")
	}
	startUTC := startTS.UTC()
	endUTC := endTS.UTC()
	if !endUTC.After(startUTC) {
		return nil, fmt.Errorf("end_ts must be strictly after start_ts")
	}
	normReason, err := NormalizeExclusionReason(reason)
	if err != nil {
		return nil, err
	}
	notes = strings.TrimSpace(notes)
	createdAt := nowUTC()

	conn := getDB()
	if conn == nil {
		return nil, fmt.Errorf("database unavailable")
	}

	dbMu.Lock()
	defer dbMu.Unlock()

	res, err := conn.Exec(
		`INSERT INTO exclusion_windows (start_ts, end_ts, reason, notes, created_at) VALUES (?, ?, ?, ?, ?)`,
		startUTC.Format("2006-01-02 15:04:05"),
		endUTC.Format("2006-01-02 15:04:05"),
		normReason,
		notes,
		createdAt.Format("2006-01-02 15:04:05"),
	)
	if err != nil {
		return nil, err
	}
	id64, err := res.LastInsertId()
	if err != nil {
		return nil, err
	}

	row := conn.QueryRow(
		`SELECT id, start_ts, end_ts, reason, COALESCE(notes,''), created_at FROM exclusion_windows WHERE id = ?`,
		int(id64),
	)
	return scanExclusionWindow(row)
}

// GetExclusionWindows lists exclusion windows, optionally filtered to those overlapping [since, until].
func GetExclusionWindows(since, until *time.Time) ([]ExclusionWindow, error) {
	conn := getDB()
	if conn == nil {
		return []ExclusionWindow{}, nil
	}

	var rows *sql.Rows
	var err error
	if since != nil && until != nil {
		rows, err = conn.Query(
			`SELECT id, start_ts, end_ts, reason, COALESCE(notes,''), created_at
			 FROM exclusion_windows
			 WHERE datetime(end_ts) >= datetime(?) AND datetime(start_ts) <= datetime(?)
			 ORDER BY datetime(start_ts) DESC, id DESC`,
			since.UTC().Format("2006-01-02 15:04:05"),
			until.UTC().Format("2006-01-02 15:04:05"),
		)
	} else if since != nil {
		rows, err = conn.Query(
			`SELECT id, start_ts, end_ts, reason, COALESCE(notes,''), created_at
			 FROM exclusion_windows
			 WHERE datetime(end_ts) >= datetime(?)
			 ORDER BY datetime(start_ts) DESC, id DESC`,
			since.UTC().Format("2006-01-02 15:04:05"),
		)
	} else if until != nil {
		rows, err = conn.Query(
			`SELECT id, start_ts, end_ts, reason, COALESCE(notes,''), created_at
			 FROM exclusion_windows
			 WHERE datetime(start_ts) <= datetime(?)
			 ORDER BY datetime(start_ts) DESC, id DESC`,
			until.UTC().Format("2006-01-02 15:04:05"),
		)
	} else {
		rows, err = conn.Query(
			`SELECT id, start_ts, end_ts, reason, COALESCE(notes,''), created_at
			 FROM exclusion_windows
			 ORDER BY datetime(start_ts) DESC, id DESC`,
		)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := []ExclusionWindow{}
	for rows.Next() {
		w, scanErr := scanExclusionWindow(rows)
		if scanErr == nil && w != nil {
			out = append(out, *w)
		}
	}
	return out, rows.Err()
}

// GetExclusionWindowsInRange returns exclusion windows overlapping [start, end] in chronological order.
func GetExclusionWindowsInRange(start, end time.Time) ([]ExclusionWindow, error) {
	conn := getDB()
	if conn == nil {
		return []ExclusionWindow{}, nil
	}

	rows, err := conn.Query(
		`SELECT id, start_ts, end_ts, reason, COALESCE(notes,''), created_at
		 FROM exclusion_windows
		 WHERE datetime(end_ts) >= datetime(?) AND datetime(start_ts) <= datetime(?)
		 ORDER BY datetime(start_ts) ASC, id ASC`,
		start.UTC().Format("2006-01-02 15:04:05"),
		end.UTC().Format("2006-01-02 15:04:05"),
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := []ExclusionWindow{}
	for rows.Next() {
		w, scanErr := scanExclusionWindow(rows)
		if scanErr == nil && w != nil {
			out = append(out, *w)
		}
	}
	return out, rows.Err()
}

// DeleteExclusionWindow removes an exclusion window by ID and returns the deleted row.
func DeleteExclusionWindow(id int) (*ExclusionWindow, error) {
	if id <= 0 {
		return nil, fmt.Errorf("id must be a positive integer")
	}

	conn := getDB()
	if conn == nil {
		return nil, fmt.Errorf("database unavailable")
	}

	dbMu.Lock()
	defer dbMu.Unlock()

	existing, err := scanExclusionWindow(conn.QueryRow(
		`SELECT id, start_ts, end_ts, reason, COALESCE(notes,''), created_at FROM exclusion_windows WHERE id = ?`,
		id,
	))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrEventNotFound
	}
	if err != nil {
		return nil, err
	}

	res, err := conn.Exec(`DELETE FROM exclusion_windows WHERE id = ?`, id)
	if err != nil {
		return nil, err
	}
	if rows, _ := res.RowsAffected(); rows == 0 {
		return nil, ErrEventNotFound
	}
	return existing, nil
}

// FindSiteLeakExclusionNear returns the closest site_leak exclusion window whose end_ts
// falls within ±90 seconds of siteChangeTS, or nil if none exists.
func FindSiteLeakExclusionNear(siteChangeTS time.Time) (*ExclusionWindow, error) {
	conn := getDB()
	if conn == nil || siteChangeTS.IsZero() {
		return nil, nil
	}
	tsStr := siteChangeTS.UTC().Format("2006-01-02 15:04:05")
	row := conn.QueryRow(
		`SELECT id, start_ts, end_ts, reason, COALESCE(notes,''), created_at
		 FROM exclusion_windows
		 WHERE reason = 'site_leak'
		   AND ABS(strftime('%s', datetime(end_ts)) - strftime('%s', datetime(?))) <= 90
		 ORDER BY ABS(strftime('%s', datetime(end_ts)) - strftime('%s', datetime(?))) ASC, id DESC
		 LIMIT 1`,
		tsStr, tsStr,
	)
	w, err := scanExclusionWindow(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return w, nil
}

// UpsertSiteLeakExclusion links, updates, or removes a site_leak exclusion window
// associated with an edited site change, returning the updated/created window (if any)
// and the earliest affected timestamp for EnKF replay.
func UpsertSiteLeakExclusion(oldSiteTS, newSiteTS time.Time, failed bool, lookbackHours float64, location, notes string) (*ExclusionWindow, time.Time, error) {
	existing, err := FindSiteLeakExclusionNear(oldSiteTS)
	if err != nil {
		return nil, time.Time{}, err
	}
	if existing == nil && !newSiteTS.Equal(oldSiteTS) {
		existing, err = FindSiteLeakExclusionNear(newSiteTS)
		if err != nil {
			return nil, time.Time{}, err
		}
	}

	if !failed {
		if existing != nil {
			if _, delErr := DeleteExclusionWindow(existing.ID); delErr != nil && !errors.Is(delErr, ErrEventNotFound) {
				return nil, time.Time{}, delErr
			}
			return nil, existing.StartTS, nil
		}
		return nil, time.Time{}, nil
	}

	if lookbackHours <= 0 {
		lookbackHours = 8.0
	}
	endTS := newSiteTS.UTC()
	startTS := endTS.Add(-time.Duration(lookbackHours * float64(time.Hour)))

	exclNotes := strings.TrimSpace(notes)
	if loc := strings.TrimSpace(location); loc != "" {
		if exclNotes != "" {
			exclNotes = fmt.Sprintf("Previous site failed before change to %s: %s", loc, exclNotes)
		} else {
			exclNotes = fmt.Sprintf("Previous site failed before change to %s", loc)
		}
	} else if exclNotes == "" {
		exclNotes = "Previous site failed"
	}

	if existing != nil {
		conn := getDB()
		if conn == nil {
			return nil, time.Time{}, fmt.Errorf("database unavailable")
		}
		dbMu.Lock()
		_, err := conn.Exec(
			`UPDATE exclusion_windows SET start_ts = ?, end_ts = ?, notes = ? WHERE id = ?`,
			startTS.Format("2006-01-02 15:04:05"),
			endTS.Format("2006-01-02 15:04:05"),
			exclNotes,
			existing.ID,
		)
		dbMu.Unlock()
		if err != nil {
			return nil, time.Time{}, err
		}
		updated, err := scanExclusionWindow(conn.QueryRow(
			`SELECT id, start_ts, end_ts, reason, COALESCE(notes,''), created_at FROM exclusion_windows WHERE id = ?`,
			existing.ID,
		))
		if err != nil {
			return nil, time.Time{}, err
		}
		return updated, earliestTime(existing.StartTS, startTS), nil
	}

	created, err := CreateExclusionWindow(startTS, endTS, "site_leak", exclNotes)
	if err != nil {
		return nil, time.Time{}, err
	}
	return created, startTS, nil
}

// IsTimestampExcluded reports whether ts falls inside any exclusion window (inclusive endpoints).
func IsTimestampExcluded(ts time.Time, exclusions []ExclusionWindow) bool {
	if ts.IsZero() || len(exclusions) == 0 {
		return false
	}
	tUTC := ts.UTC()
	for _, w := range exclusions {
		if w.StartTS.IsZero() || w.EndTS.IsZero() || !w.EndTS.After(w.StartTS) {
			continue
		}
		if !tUTC.Before(w.StartTS.UTC()) && !tUTC.After(w.EndTS.UTC()) {
			return true
		}
	}
	return false
}

// IsTimestampExcludedByReasons reports whether ts falls inside any exclusion window matching one of reasons.
func IsTimestampExcludedByReasons(ts time.Time, exclusions []ExclusionWindow, reasons ...string) bool {
	if ts.IsZero() || len(exclusions) == 0 || len(reasons) == 0 {
		return false
	}
	tUTC := ts.UTC()
	for _, w := range exclusions {
		if w.StartTS.IsZero() || w.EndTS.IsZero() || !w.EndTS.After(w.StartTS) {
			continue
		}
		if tUTC.Before(w.StartTS.UTC()) || tUTC.After(w.EndTS.UTC()) {
			continue
		}
		for _, r := range reasons {
			if w.Reason == r {
				return true
			}
		}
	}
	return false
}

// ComputeCoherenceRMSE calculates the root-mean-square error across BG residuals whose
// timestamps do not fall inside any exclusion window.
func ComputeCoherenceRMSE(simulatedBGs, actualBGs []float64, timestamps []time.Time, exclusions []ExclusionWindow) (rmse float64, count int) {
	n := len(simulatedBGs)
	if len(actualBGs) < n {
		n = len(actualBGs)
	}
	var sumSE float64
	for i := 0; i < n; i++ {
		if i < len(timestamps) && IsTimestampExcluded(timestamps[i], exclusions) {
			continue
		}
		diff := simulatedBGs[i] - actualBGs[i]
		sumSE += diff * diff
		count++
	}
	if count == 0 {
		return 0, 0
	}
	return math.Sqrt(sumSE / float64(count)), count
}

func toOptimizerExclusions(windows []ExclusionWindow) []optimizer.ExclusionInterval {
	if len(windows) == 0 {
		return nil
	}
	out := make([]optimizer.ExclusionInterval, 0, len(windows))
	for _, w := range windows {
		out = append(out, optimizer.ExclusionInterval{
			Start:  w.StartTS,
			End:    w.EndTS,
			Reason: w.Reason,
		})
	}
	return out
}

func handleExclusionsCollection(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		var sincePtr, untilPtr *time.Time
		if hStr := strings.TrimSpace(r.URL.Query().Get("hours")); hStr != "" {
			h, err := strconv.Atoi(hStr)
			if err != nil || h <= 0 {
				writeJSONError(w, http.StatusBadRequest, "hours must be a positive integer")
				return
			}
			now := nowUTC()
			s := now.Add(-time.Duration(h) * time.Hour)
			u := now.Add(24 * time.Hour)
			sincePtr = &s
			untilPtr = &u
		} else {
			if sStr := strings.TrimSpace(r.URL.Query().Get("start")); sStr != "" {
				parsed, err := parseFlexibleTimestamp(sStr)
				if err != nil {
					writeJSONError(w, http.StatusBadRequest, "invalid start timestamp: "+err.Error())
					return
				}
				u := parsed.UTC()
				sincePtr = &u
			}
			if eStr := strings.TrimSpace(r.URL.Query().Get("end")); eStr != "" {
				parsed, err := parseFlexibleTimestamp(eStr)
				if err != nil {
					writeJSONError(w, http.StatusBadRequest, "invalid end timestamp: "+err.Error())
					return
				}
				u := parsed.UTC()
				untilPtr = &u
			}
		}

		windows, err := GetExclusionWindows(sincePtr, untilPtr)
		if err != nil {
			writeJSONError(w, http.StatusInternalServerError, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, windows)

	case http.MethodPost:
		var req struct {
			StartTS string `json:"start_ts"`
			EndTS   string `json:"end_ts"`
			Reason  string `json:"reason"`
			Notes   string `json:"notes"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSONError(w, http.StatusBadRequest, "invalid request body: "+err.Error())
			return
		}
		if strings.TrimSpace(req.StartTS) == "" || strings.TrimSpace(req.EndTS) == "" {
			writeJSONError(w, http.StatusBadRequest, "start_ts and end_ts are required")
			return
		}
		startTS, err := parseFlexibleTimestamp(req.StartTS)
		if err != nil {
			writeJSONError(w, http.StatusBadRequest, "invalid start_ts: "+err.Error())
			return
		}
		endTS, err := parseFlexibleTimestamp(req.EndTS)
		if err != nil {
			writeJSONError(w, http.StatusBadRequest, "invalid end_ts: "+err.Error())
			return
		}
		created, err := CreateExclusionWindow(startTS, endTS, req.Reason, req.Notes)
		if err != nil {
			writeJSONError(w, http.StatusBadRequest, err.Error())
			return
		}
		invalidateOptCache()
		writeJSON(w, http.StatusCreated, created)

	case http.MethodDelete:
		id := 0
		if qID := strings.TrimSpace(r.URL.Query().Get("id")); qID != "" {
			parsed, err := strconv.Atoi(qID)
			if err != nil || parsed <= 0 {
				writeJSONError(w, http.StatusBadRequest, "id must be a positive integer")
				return
			}
			id = parsed
		} else if r.Body != nil {
			var body struct {
				ID int `json:"id"`
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil && !errors.Is(err, io.EOF) {
				writeJSONError(w, http.StatusBadRequest, "invalid request body: "+err.Error())
				return
			}
			id = body.ID
		}
		if id <= 0 {
			writeJSONError(w, http.StatusBadRequest, "id must be a positive integer")
			return
		}
		deleted, err := DeleteExclusionWindow(id)
		if err != nil {
			writeJSONError(w, mapCRUDErrorStatus(err), err.Error())
			return
		}
		invalidateOptCache()
		writeJSON(w, http.StatusOK, map[string]interface{}{
			"status": "deleted",
			"id":     id,
			"window": deleted,
		})

	default:
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

func handleExclusionByID(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodDelete {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	id, err := extractRecordID(r, "/api/exclusions/")
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	deleted, err := DeleteExclusionWindow(id)
	if err != nil {
		writeJSONError(w, mapCRUDErrorStatus(err), err.Error())
		return
	}
	invalidateOptCache()
	writeJSON(w, http.StatusOK, map[string]interface{}{
		"status": "deleted",
		"id":     id,
		"window": deleted,
	})
}

// occlusionWording returns the (noun phrase, inspect hint) used in empirical
// occlusion messages. Pump profiles keep the "infusion site occlusion" noun;
// the inspect hint follows the profile's site kind (pod for patch pumps,
// infusion set/cannula for tube pumps — plan step 2.12). MDI (SiteLifeHours
// == 0) has no pod or cannula, so the text refers to injection delivery
// instead. The stored exclusion reasons (site_leak / occlusion) are unaffected.
func occlusionWording(p delivery.PumpProfile) (noun, hint string) {
	if siteTrackingEnabled(p) {
		return "infusion site occlusion", occlusionCheckHint(p)
	}
	return "insulin delivery problem (e.g. a blocked pen needle or poor absorption)", occlusionCheckHint(p)
}
