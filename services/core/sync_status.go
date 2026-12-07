package main

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"strings"
	"time"

	"betadaemon/pkg/dbschema"
)

// SyncStreamStatus summarizes freshness and health for one external telemetry feed.
type SyncStreamStatus struct {
	ID         string  `json:"id"`
	Name       string  `json:"name"`
	Status     string  `json:"status"` // "ok", "stale", "disconnected", "never"
	LastSyncAt string  `json:"last_sync_at,omitempty"`
	AgeMinutes float64 `json:"age_minutes"`
	AgeLabel   string  `json:"age_label"`
	Detail     string  `json:"detail"`

	// Track A (A5) additive basal telemetry health fields. Zero values mean
	// "not applicable to this stream", NOT healthy/zero data.
	DataKind             string  `json:"data_kind,omitempty"`         // active basal data kind (e.g. "derived_schedule")
	CommittedThrough     string  `json:"committed_through,omitempty"` // durable cursor boundary (RFC3339)
	CursorLagMinutes     float64 `json:"cursor_lag_minutes"`          // max(0, H - committed)
	LastAttemptAt        string  `json:"last_attempt_at,omitempty"`   // last fetch attempt (RFC3339)
	LastSuccessAt        string  `json:"last_success_at,omitempty"`   // last fully persisted range (RFC3339)
	DailyBucketsKnown    int     `json:"daily_buckets_known"`         // known 5-min buckets today
	DailyBucketsExpected int     `json:"daily_buckets_expected"`      // elapsed expected buckets today (≤288)
	DailyBucketsNominal  int     `json:"daily_buckets_nominal"`       // 288 for a full UTC day

	// Machine-readable sync-health states for UI branching. These supplement
	// (never replace) Status/Detail/AgeLabel above, which stay authoritative
	// for older consumers; State/CollectionState are omitted when the legacy
	// status enum fully describes the stream.
	State              string `json:"state,omitempty"`            // "disabled" | "attempted_failed" | "successful_empty" | "successful_with_events" | "scheduled_only" | "observed"
	CollectionState    string `json:"collection_state,omitempty"` // collector pipeline outcome, independent of legacy basal_rates rows
	HasLegacyScheduled bool   `json:"has_legacy_scheduled"`       // legacy basal_rates rows exist (programmed schedule — NOT telemetry, NOT delivered insulin)
	DeliveryVerified   bool   `json:"delivery_verified"`          // delivered insulin verified; programmed/scheduled basal never satisfies this
	ObservedAt         string `json:"observed_at,omitempty"`      // collector "Glooko observed a bolus" marker time (RFC3339)
	ObservedState      string `json:"observed_state,omitempty"`   // "observed_recent" (≤24h) or "observed_stale" (>24h)
}

// SyncAlert describes an actionable sync dropout, token expiration, or data mismatch.
type SyncAlert struct {
	Code     string `json:"code"`
	Severity string `json:"severity"` // "error", "warning"
	Title    string `json:"title"`
	Message  string `json:"message"`
}

// SyncStatusResponse is returned by GET /api/sync/status.
type SyncStatusResponse struct {
	OverallStatus   string             `json:"overall_status"` // "healthy", "degraded", "alert"
	FingerstickMode bool               `json:"fingerstick_mode"`
	Streams         []SyncStreamStatus `json:"streams"`
	Alerts          []SyncAlert        `json:"alerts"`
	Carbs24h        float64            `json:"carbs_24h"`
	Bolus24h        float64            `json:"bolus_24h"`
	CheckedAt       string             `json:"checked_at"`
}

func formatSyncAge(minutes float64) string {
	if minutes < 0 || math.IsNaN(minutes) || math.IsInf(minutes, 0) {
		return "Never"
	}
	if minutes < 2.0 {
		return "Just now"
	}
	if minutes < 60.0 {
		return fmt.Sprintf("%dm ago", int(math.Round(minutes)))
	}
	hours := minutes / 60.0
	if hours < 48.0 {
		return fmt.Sprintf("%.1fh ago", hours)
	}
	return fmt.Sprintf("%.0fd ago", math.Round(hours/24.0))
}

func queryLatestTimestamp(conn *sql.DB, query string) (time.Time, bool) {
	if conn == nil {
		return time.Time{}, false
	}
	var tsStr sql.NullString
	if err := conn.QueryRow(query).Scan(&tsStr); err != nil || !tsStr.Valid || tsStr.String == "" {
		return time.Time{}, false
	}
	ts, err := parseFlexibleTimestamp(tsStr.String)
	if err != nil {
		return time.Time{}, false
	}
	return ts.UTC(), true
}

// GetSyncStatus inspects all telemetry streams, OAuth token expiry, and rolling 24h
// carb-vs-bolus coherence so silent sync dropouts are surfaced immediately.
func GetSyncStatus(now time.Time) SyncStatusResponse {
	if now.IsZero() {
		now = time.Now().UTC()
	} else {
		now = now.UTC()
	}

	resp := SyncStatusResponse{
		OverallStatus: "healthy",
		Streams:       make([]SyncStreamStatus, 0, 3),
		Alerts:        make([]SyncAlert, 0),
		CheckedAt:     now.Format(time.RFC3339),
	}

	conn := getDB()
	if conn == nil {
		resp.OverallStatus = "alert"
		resp.Alerts = append(resp.Alerts, SyncAlert{
			Code:     "db_unavailable",
			Severity: "error",
			Title:    "Database Unavailable",
			Message:  "Core SQLite storage is not initialized.",
		})
		return resp
	}

	// 1. Dexcom CGM + manual fingerstick check
	cgmStream := SyncStreamStatus{ID: "dexcom_cgm", Name: "Dexcom CGM", AgeMinutes: -1, AgeLabel: "Never"}
	cgmTS, hasCGM := queryLatestTimestamp(conn,
		`SELECT timestamp FROM bg_readings WHERE value_mgdl > 0 AND COALESCE(NULLIF(source,''),'cgm') = 'cgm' ORDER BY datetime(timestamp) DESC LIMIT 1`)
	fsTS, hasFS := queryLatestTimestamp(conn,
		`SELECT timestamp FROM bg_readings WHERE value_mgdl > 0 AND source IN ('fingerstick','fingerstick_hi') ORDER BY datetime(timestamp) DESC LIMIT 1`)

	fsRecent := hasFS && now.Sub(fsTS) <= 24*time.Hour
	if hasCGM {
		ageMin := now.Sub(cgmTS).Minutes()
		if ageMin < 0 {
			ageMin = 0
		}
		cgmStream.LastSyncAt = cgmTS.Format(time.RFC3339)
		cgmStream.AgeMinutes = math.Round(ageMin*10.0) / 10.0
		cgmStream.AgeLabel = formatSyncAge(ageMin)
		switch {
		case ageMin <= 25.0:
			cgmStream.Status = "ok"
			cgmStream.Detail = "Live CGM stream active"
		case ageMin <= 12*60.0:
			cgmStream.Status = "stale"
			cgmStream.Detail = fmt.Sprintf("No CGM reading for %s", formatSyncAge(ageMin))
			resp.Alerts = append(resp.Alerts, SyncAlert{
				Code:     "cgm_stale",
				Severity: "warning",
				Title:    "Dexcom CGM Stale",
				Message:  fmt.Sprintf("Last CGM reading was %s. Check Dexcom Share / collector.", cgmStream.AgeLabel),
			})
		case fsRecent:
			resp.FingerstickMode = true
			cgmStream.Status = "disconnected"
			cgmStream.Detail = fmt.Sprintf("Manual fingerstick mode (last BGM %s)", formatSyncAge(now.Sub(fsTS).Minutes()))
		default:
			cgmStream.Status = "stale"
			cgmStream.Detail = fmt.Sprintf("No CGM for %s and no recent fingerstick", cgmStream.AgeLabel)
			resp.Alerts = append(resp.Alerts, SyncAlert{
				Code:     "cgm_stale",
				Severity: "warning",
				Title:    "No Recent Glucose Data",
				Message:  fmt.Sprintf("Last CGM reading was %s with no fingerstick in the last 24h.", cgmStream.AgeLabel),
			})
		}
	} else if fsRecent {
		resp.FingerstickMode = true
		cgmStream.Status = "disconnected"
		cgmStream.Detail = "Manual fingerstick mode"
	} else {
		cgmStream.Status = "never"
		cgmStream.Detail = "No CGM readings recorded"
	}
	resp.Streams = append(resp.Streams, cgmStream)

	// 2. Omnipod / Glooko pump feed — BOLUS ONLY (Track A A5: decoupled from basal).
	// A recent bolus must never mask a broken basal stream, and vice versa.
	// Manual-typed doses are never counted as Glooko-delivered (type filter below).
	pumpStream := SyncStreamStatus{ID: "glooko_pump", Name: "Omnipod Boluses", AgeMinutes: -1, AgeLabel: "Never"}
	bolusTS, hasPumpBolus := queryLatestTimestamp(conn,
		`SELECT timestamp FROM insulin_doses WHERE LOWER(COALESCE(type,'')) = 'deliveredbolus' ORDER BY datetime(timestamp) DESC LIMIT 1`)

	// 2a. Collector observed marker (additive feed-observation health): the
	// collector upserts a PII-free sync_stream_state row whenever Glooko
	// observed a delivered bolus that the dedupe window suppressed (e.g. it
	// matched a manually logged dose). The marker proves feed observation
	// ONLY — it never creates, reclassifies, or verifies a dose, and the
	// manual-typed doses excluded above stay excluded.
	observedTS, hasObserved := queryGlookoBolusObservedMarker(conn)

	// Effective timestamp: the more recent of the stored deliveredBolus row
	// and the observed marker drives AgeMinutes/AgeLabel/LastSyncAt and the
	// Status/alert decision. Without this, a poll where every bolus was
	// deduped against a manually logged dose leaves a months-old stored
	// bolus anchoring the stream as stale even though the feed was observed
	// minutes ago. sourceObserved records which input won so the detail
	// stays truthful about provenance.
	var effectiveTS time.Time
	var sourceObserved bool
	switch {
	case hasPumpBolus && (!hasObserved || !observedTS.After(bolusTS)):
		effectiveTS = bolusTS
	case hasObserved:
		effectiveTS, sourceObserved = observedTS, true
	}

	if hasPumpBolus || hasObserved {
		ageMin := now.Sub(effectiveTS).Minutes()
		if ageMin < 0 {
			ageMin = 0
		}
		pumpStream.LastSyncAt = effectiveTS.Format(time.RFC3339)
		pumpStream.AgeMinutes = math.Round(ageMin*10.0) / 10.0
		pumpStream.AgeLabel = formatSyncAge(ageMin)
		// Invariant: DeliveryVerified is tied to STORED deliveredBolus rows
		// only — the observed marker never creates, reclassifies, or
		// verifies a dose.
		if hasPumpBolus {
			pumpStream.DeliveryVerified = true // stored deliveredBolus rows are pump-delivered insulin records
		}
		if ageMin <= 24*60.0 {
			pumpStream.Status = "ok"
			switch {
			case !sourceObserved:
				pumpStream.Detail = "Pump boluses synced"
			case hasPumpBolus:
				// The marker won over a stored bolus: the observed bolus was
				// deduped against an existing entry — no new dose was stored.
				pumpStream.Detail = fmt.Sprintf("Glooko observed a bolus %s that was deduped against an existing entry (no separate dose stored)", pumpStream.AgeLabel)
			default:
				pumpStream.Detail = fmt.Sprintf("Glooko feed observed a bolus %s (deduped against an existing entry — no separate dose stored)", pumpStream.AgeLabel)
			}
		} else {
			pumpStream.Status = "stale"
			pumpStream.Detail = fmt.Sprintf("No pump bolus sync for %s", pumpStream.AgeLabel)
			resp.Alerts = append(resp.Alerts, SyncAlert{
				Code:     "pump_stale",
				Severity: "warning",
				Title:    "Pump Bolus Sync Stale (Glooko)",
				Message:  fmt.Sprintf("Last Omnipod/Glooko bolus sync was %s — verify boluses are up to date. Basal stream health is reported separately.", pumpStream.AgeLabel),
			})
		}
	} else {
		pumpStream.Status = "never"
		pumpStream.Detail = "No automated pump bolus sync yet (basal reported separately)"
	}

	// Marker overlay fields stay exactly as today whenever hasObserved: they
	// describe the observation itself and are never conflated with Status.
	// Threshold unchanged: strictly > 24h is observed_stale.
	if hasObserved {
		pumpStream.State = "observed"
		pumpStream.ObservedAt = observedTS.Format(time.RFC3339)
		obsAge := now.Sub(observedTS)
		if obsAge < 0 {
			obsAge = 0
		}
		pumpStream.ObservedState = "observed_recent"
		if obsAge > 24*time.Hour {
			pumpStream.ObservedState = "observed_stale"
		}
	}
	resp.Streams = append(resp.Streams, pumpStream)

	// 2b. Track A basal telemetry stream — INDEPENDENT health (A5). Schedule-derived
	// labeling only; delivered basal is unverified for this integration and is
	// never claimed. Legacy basal_rates rows are NOT telemetry coverage.
	basalStream := buildBasalTelemetryStreamStatus(conn, now)
	resp.Streams = append(resp.Streams, basalStream)
	// A5: only error/stale degrade health from healthy streams. A "never"
	// telemetry stream means NO basal data has ever been collected — but never
	// is NOT the same as unattempted (defect fix):
	//   - unattempted (no last_attempt either): the collector feature is
	//     disabled or a fresh install; the stream is visible in the payload but
	//     does not alert on its own;
	//   - attempted but never succeeded (last_attempt set, no last_success):
	//     sync IS configured and actively failing — that must alert (error
	//     severity: no basal data has ever landed) and degrade overall health,
	//     instead of reporting overall=healthy with alerts=[].
	if basalStream.Status == "error" || basalStream.Status == "stale" {
		severity := "warning"
		if basalStream.Status == "error" {
			severity = "error"
		}
		code := "basal_telemetry_" + basalStream.Status
		resp.Alerts = append(resp.Alerts, SyncAlert{
			Code:     code,
			Severity: severity,
			Title:    "Basal Telemetry " + titlecaseSync(basalStream.Status),
			Message:  basalStream.Detail,
		})
	} else if basalStream.Status == "never" && basalStream.LastAttemptAt != "" && basalStream.LastSuccessAt == "" {
		resp.Alerts = append(resp.Alerts, SyncAlert{
			Code:     "basal_telemetry_never_succeeded",
			Severity: "error",
			Title:    "Basal Telemetry Never Succeeded",
			Message:  basalStream.Detail,
		})
	}

	// 3. Google Health activity & OAuth token expiration
	ghStream := SyncStreamStatus{ID: "google_health", Name: "Google Health", AgeMinutes: -1, AgeLabel: "Never"}
	actTS, hasAct := queryLatestTimestamp(conn,
		`SELECT timestamp FROM activity_data ORDER BY datetime(timestamp) DESC LIMIT 1`)
	expiryTS, hasToken := queryLatestTimestamp(conn,
		`SELECT expiry FROM oauth_tokens WHERE provider = 'google_health' LIMIT 1`)

	if hasAct {
		ageMin := now.Sub(actTS).Minutes()
		if ageMin < 0 {
			ageMin = 0
		}
		ghStream.LastSyncAt = actTS.Format(time.RFC3339)
		ghStream.AgeMinutes = math.Round(ageMin*10.0) / 10.0
		ghStream.AgeLabel = formatSyncAge(ageMin)
	}
	if hasToken && expiryTS.Before(now) {
		ghStream.Status = "disconnected"
		ghStream.Detail = fmt.Sprintf("OAuth token expired %s", formatSyncAge(now.Sub(expiryTS).Minutes()))
		resp.Alerts = append(resp.Alerts, SyncAlert{
			Code:     "oauth_expired",
			Severity: "warning",
			Title:    "Google Health Auth Expired",
			Message:  "Google Health OAuth token expired — reconnect Google Health in the collector to resume step tracking.",
		})
	} else if hasAct {
		if now.Sub(actTS) <= 24*time.Hour {
			ghStream.Status = "ok"
			ghStream.Detail = "Activity sync active"
		} else {
			ghStream.Status = "stale"
			ghStream.Detail = fmt.Sprintf("No activity data for %s", ghStream.AgeLabel)
			resp.Alerts = append(resp.Alerts, SyncAlert{
				Code:     "activity_stale",
				Severity: "warning",
				Title:    "Google Health Activity Stale",
				Message:  fmt.Sprintf("Last step/activity sync was %s.", ghStream.AgeLabel),
			})
		}
	} else {
		ghStream.Status = "never"
		ghStream.Detail = "No activity data recorded"
	}
	resp.Streams = append(resp.Streams, ghStream)

	// 4. Active 24h bolus-vs-carb mismatch detector (catches silent missing-bolus days like May 27)
	winStart := now.Add(-24 * time.Hour)
	var carbs24h float64
	_ = conn.QueryRow(`SELECT COALESCE(SUM(carbs_g), 0) FROM meals WHERE carbs_g > 0 AND datetime(timestamp) >= datetime(?) AND datetime(timestamp) <= datetime(?)`,
		winStart.Format("2006-01-02 15:04:05"), now.Format("2006-01-02 15:04:05")).Scan(&carbs24h)
	bolus24h := queryDeduplicatedBolusSum(conn, winStart, now.Add(time.Minute))
	resp.Carbs24h = math.Round(carbs24h*10.0) / 10.0
	resp.Bolus24h = math.Round(bolus24h*100.0) / 100.0

	clinicalICR := GetUserSettings().ICR
	if clinicalICR <= 0 {
		clinicalICR = 10.0
	}
	if carbs24h >= 80.0 && (bolus24h <= 0 || carbs24h/bolus24h > 2.0*clinicalICR) {
		resp.Alerts = append(resp.Alerts, SyncAlert{
			Code:     "bolus_carb_mismatch",
			Severity: "error",
			Title:    "Possible Missing Bolus Logs",
			Message: fmt.Sprintf("%.0fg carbs logged in the last 24h with %.1fU rapid insulin (vs your 1:%.0fg ICR). Check pump sync or log missing boluses.",
				carbs24h, bolus24h, clinicalICR),
		})
	}

	for _, a := range resp.Alerts {
		if a.Severity == "error" {
			resp.OverallStatus = "alert"
			break
		}
		if a.Severity == "warning" && resp.OverallStatus == "healthy" {
			resp.OverallStatus = "degraded"
		}
	}
	return resp
}

func handleSyncStatus(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Access-Control-Allow-Origin", "*")
	w.Header().Set("Access-Control-Allow-Methods", "GET, OPTIONS")
	w.Header().Set("Access-Control-Allow-Headers", "Content-Type")
	if r.Method == http.MethodOptions {
		w.WriteHeader(http.StatusOK)
		return
	}
	if r.Method != http.MethodGet {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(GetSyncStatus(time.Now().UTC()))
}

// --- Track A A5: independent basal telemetry stream health ---------------------
//
// Basal health is fully decoupled from bolus freshness: a recent bolus can never
// mask a broken basal stream and vice versa. The stream reports schedule-derived
// coverage only; a verified delivered-basal series is unavailable to this
// integration and is never claimed.

const (
	// basalStaleAfterNoSuccess bounds "no successful basal fetch" staleness.
	basalStaleAfterNoSuccess = 15 * time.Minute
	// basalStaleCursorLag bounds cursor lag (H - committed).
	basalStaleCursorLag = 15 * time.Minute
	// basalStaleMissingBuckets bounds missing elapsed expected buckets today.
	basalStaleMissingBuckets = 3
	// basalExpectedBucketsPerDay is the full UTC-day denominator (288 x 5min).
	basalExpectedBucketsPerDay = 288
)

// titlecaseSync title-cases a status token for alert titles.
func titlecaseSync(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}

// buildBasalTelemetryStreamStatus computes the Track A basal stream status from
// the additive telemetry tables. Query/schema errors surface as an "error"
// stream, never "never"/no-data (plan A5). Raw counts are always reported so
// thresholds cannot disguise gaps; 285/288 is never called complete.
func buildBasalTelemetryStreamStatus(conn *sql.DB, now time.Time) SyncStreamStatus {
	stream := SyncStreamStatus{
		ID: "glooko_basal", Name: "Omnipod Basal (derived schedule)", AgeMinutes: -1, AgeLabel: "Never",
		DailyBucketsNominal: basalExpectedBucketsPerDay,
	}

	ready, err := dbschema.BasalTelemetrySchemaReady(conn)
	if err != nil || !ready {
		stream.Status = "error"
		stream.DataKind = "unavailable"
		if err != nil {
			stream.Detail = fmt.Sprintf("Basal telemetry store error: %v", err)
		} else {
			stream.Detail = "Basal telemetry store unavailable (schema not applied)"
		}
		return stream
	}

	// Per-mode stream state: max(last attempt|success) across modes; live cursor drives lag.
	var anyAttempt, anySuccess bool
	var lastAttempt, lastSuccess time.Time
	var lastErr string
	rows, err := conn.Query(`SELECT mode, last_attempt_utc_ns, last_success_utc_ns, last_error_code, last_error_message
		FROM sync_stream_state WHERE source='glooko' AND stream='scheduledBasal'`)
	if err != nil {
		stream.Status = "error"
		stream.Detail = fmt.Sprintf("basal stream state query failed: %v", err)
		return stream
	}
	defer rows.Close()
	for rows.Next() {
		var mode string
		var attempt, success sql.NullInt64
		var code, msg sql.NullString
		if err := rows.Scan(&mode, &attempt, &success, &code, &msg); err != nil {
			stream.Status = "error"
			stream.Detail = fmt.Sprintf("basal stream state scan failed: %v", err)
			return stream
		}
		if attempt.Valid {
			t := time.Unix(0, attempt.Int64).UTC()
			if t.After(lastAttempt) {
				lastAttempt = t
			}
			anyAttempt = true
		}
		if success.Valid {
			t := time.Unix(0, success.Int64).UTC()
			if t.After(lastSuccess) {
				lastSuccess = t
			}
			anySuccess = true
		}
		if code.Valid && code.String != "" {
			lastErr = fmt.Sprintf("%s: %s", code.String, msg.String)
		}
	}
	if err := rows.Err(); err != nil {
		stream.Status = "error"
		stream.Detail = fmt.Sprintf("basal stream state iteration failed: %v", err)
		return stream
	}

	// Live committed cursor.
	var committed sql.NullInt64
	err = conn.QueryRow(`SELECT committed_until_utc_ns FROM sync_stream_state
		WHERE source='glooko' AND stream='scheduledBasal' AND mode='live'`).Scan(&committed)
	var committedThrough time.Time
	hasCursor := false
	if err == nil && committed.Valid {
		committedThrough = time.Unix(0, committed.Int64).UTC()
		hasCursor = true
	} else if err != nil && err != sql.ErrNoRows {
		stream.Status = "error"
		stream.Detail = fmt.Sprintf("basal cursor query failed: %v", err)
		return stream
	}

	// Latest source event (event time, distinct from fetch success).
	var lastEvent time.Time
	var evNs sql.NullInt64
	_ = conn.QueryRow(`SELECT MAX(ts_utc_ns) FROM basal_telemetry
		WHERE source='glooko' AND stream='scheduledBasal' AND record_type='event' AND data_kind='scheduled'`).Scan(&evNs)
	if evNs.Valid {
		lastEvent = time.Unix(0, evNs.Int64).UTC()
	}

	// Legacy scheduled-basal rows (basal_rates) are programmed-schedule records,
	// NOT telemetry and NOT delivered insulin: they can never make this stream
	// healthy, but they do mean schedule data exists. A missing legacy table is
	// normal on fresh installs, so this probe is lenient.
	hasLegacyScheduled := false
	var legacyRows int
	if err := conn.QueryRow(`SELECT COUNT(*) FROM basal_rates`).Scan(&legacyRows); err == nil && legacyRows > 0 {
		hasLegacyScheduled = true
	}

	// Any stored telemetry record (event or bucket) for this stream — separates
	// a successful-but-empty sync from one with actual coverage.
	var telemetryRecords int
	if err := conn.QueryRow(`SELECT COUNT(*) FROM basal_telemetry
		WHERE source='glooko' AND stream='scheduledBasal'`).Scan(&telemetryRecords); err != nil {
		stream.Status = "error"
		stream.Detail = fmt.Sprintf("basal telemetry record count query failed: %v", err)
		return stream
	}

	// Daily coverage: distinct fully-known derived bucket starts in today's UTC day.
	dayStart := now.UTC().Truncate(24 * time.Hour)
	dayEnd := dayStart.Add(24 * time.Hour)
	var known int
	if err := conn.QueryRow(`SELECT COUNT(DISTINCT ts_utc_ns) FROM basal_telemetry
		WHERE source='glooko' AND stream='scheduledBasal' AND record_type='bucket'
		  AND data_kind='derived_schedule' AND quality='known'
		  AND ts_utc_ns >= ? AND ts_utc_ns < ?`,
		dayStart.UnixNano(), dayEnd.UnixNano()).Scan(&known); err != nil {
		stream.Status = "error"
		stream.Detail = fmt.Sprintf("basal coverage query failed: %v", err)
		return stream
	}

	// H mirrors the collector target: clock - safetyDelay, complete 5-min boundary.
	hTarget := now.UTC().Add(-5 * time.Minute).Truncate(5 * time.Minute)
	expectedElapsed := int(hTarget.Sub(dayStart).Minutes() / 5)
	if expectedElapsed < 0 {
		expectedElapsed = 0
	}
	if expectedElapsed > basalExpectedBucketsPerDay {
		expectedElapsed = basalExpectedBucketsPerDay
	}

	// Data kind reflects what CAN be claimed: only schedule-derived buckets exist
	// in the telemetry store (delivered basal is unverified for this integration).
	// With no telemetry at all, "unavailable" is the honest label.
	if anySuccess {
		stream.DataKind = "derived_schedule"
	} else {
		stream.DataKind = "unavailable"
	}
	if anyAttempt {
		stream.LastAttemptAt = lastAttempt.Format(time.RFC3339)
	}
	if anySuccess {
		stream.LastSuccessAt = lastSuccess.Format(time.RFC3339)
	}
	stream.DailyBucketsKnown = known
	stream.DailyBucketsExpected = expectedElapsed

	// Machine-readable collection state: what the collector pipeline achieved,
	// independent of legacy basal_rates rows. DeliveryVerified stays false in
	// every state — programmed/scheduled basal is never delivered insulin, so
	// even successful_with_events never claims verified delivery.
	switch {
	case anySuccess && telemetryRecords > 0:
		stream.State = "successful_with_events"
		stream.CollectionState = "successful_with_events"
	case anySuccess:
		stream.State = "successful_empty"
		stream.CollectionState = "successful_empty"
	case anyAttempt:
		stream.State = "attempted_failed"
		stream.CollectionState = "attempted_failed"
	default:
		stream.State = "disabled"
		stream.CollectionState = "disabled"
	}
	stream.HasLegacyScheduled = hasLegacyScheduled
	stream.DeliveryVerified = false
	if hasLegacyScheduled && !anySuccess {
		// Legacy schedule rows exist with no telemetry success: the display
		// state is scheduled-only, while CollectionState keeps the raw
		// pipeline outcome (disabled vs attempted_failed).
		stream.State = "scheduled_only"
	}

	if !lastEvent.IsZero() {
		ageMin := now.Sub(lastEvent).Minutes()
		if ageMin < 0 {
			ageMin = 0
		}
		stream.LastSyncAt = lastEvent.Format(time.RFC3339)
		stream.AgeMinutes = math.Round(ageMin*10.0) / 10.0
		stream.AgeLabel = formatSyncAge(ageMin)
	}

	var lag time.Duration
	if hasCursor {
		stream.CommittedThrough = committedThrough.Format(time.RFC3339)
		lag = hTarget.Sub(committedThrough)
		if lag < 0 {
			lag = 0
		}
		stream.CursorLagMinutes = math.Round(lag.Minutes()*10.0) / 10.0
	}

	missingExpected := 0
	if expectedElapsed > known {
		missingExpected = expectedElapsed - known
	}

	switch {
	case !anySuccess:
		stream.Status = "never"
		stream.Detail = "No successful basal telemetry sync recorded yet (schedule-derived; delivered basal unverified)"
		if lastErr != "" {
			stream.Detail += fmt.Sprintf("; last error: %s", lastErr)
		}
	case now.Sub(lastSuccess) > basalStaleAfterNoSuccess:
		stream.Status = "stale"
		stream.Detail = fmt.Sprintf("No successful basal fetch for %s", formatSyncAge(now.Sub(lastSuccess).Minutes()))
	case hasCursor && lag > basalStaleCursorLag:
		stream.Status = "stale"
		stream.Detail = fmt.Sprintf("Basal cursor lag %.0fm (committed through %s)", lag.Minutes(), committedThrough.Format(time.RFC3339))
	case missingExpected > basalStaleMissingBuckets:
		stream.Status = "stale"
		stream.Detail = fmt.Sprintf("Basal coverage gaps: %d/%d expected buckets known today", known, expectedElapsed)
	default:
		committedStr := "not yet"
		if hasCursor {
			committedStr = committedThrough.Format(time.RFC3339)
		}
		stream.Status = "ok"
		stream.Detail = fmt.Sprintf("Schedule-derived basal buckets synced (%d/%d today, committed through %s) — not verified pump delivery",
			known, expectedElapsed, committedStr)
	}

	// Scheduled-only display (exact wording): legacy programmed-schedule rows
	// exist and no delivered/scheduled telemetry sync has ever succeeded.
	// Schedule data is real coverage information, so a bare "Never" would
	// misrepresent it — but delivered basal remains unverified, which the
	// label states explicitly and never claims otherwise.
	if hasLegacyScheduled && !anySuccess {
		stream.AgeLabel = basalScheduledOnlyUnverifiedLabel
		stream.Detail = basalScheduledOnlyUnverifiedLabel
	}
	return stream
}

// basalScheduledOnlyUnverifiedLabel is the exact display wording for legacy
// scheduled-basal coverage without telemetry success: the programmed schedule
// exists, delivered basal was never verified.
const basalScheduledOnlyUnverifiedLabel = "Scheduled only — delivery unverified"

// queryGlookoBolusObservedMarker reads the collector's PII-free observed marker
// (source='glooko', stream='deliveredBolus', constant 'legacy-poll' subject and
// device keys, mode='live'). The marker proves Glooko observed at least one
// delivered bolus that the ±300s/±0.2U dedupe suppressed — feed observation
// ONLY, never a stored dose. A missing marker or a missing sync_stream_state
// table yields (zero, false): the marker is an additive overlay, never a gate.
func queryGlookoBolusObservedMarker(conn *sql.DB) (time.Time, bool) {
	if conn == nil {
		return time.Time{}, false
	}
	var ns sql.NullInt64
	err := conn.QueryRow(`SELECT last_success_utc_ns FROM sync_stream_state
		WHERE source='glooko' AND stream='deliveredBolus'
		  AND subject_key='legacy-poll' AND device_key='legacy-poll' AND mode='live'`).Scan(&ns)
	if err != nil || !ns.Valid || ns.Int64 <= 0 {
		return time.Time{}, false
	}
	return time.Unix(0, ns.Int64).UTC(), true
}
