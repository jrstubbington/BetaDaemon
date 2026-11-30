package main

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"time"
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

	// 2. Omnipod / Glooko pump feed (deliveredBolus or basal_rates)
	pumpStream := SyncStreamStatus{ID: "glooko_pump", Name: "Omnipod / Glooko", AgeMinutes: -1, AgeLabel: "Never"}
	bolusTS, hasPumpBolus := queryLatestTimestamp(conn,
		`SELECT timestamp FROM insulin_doses WHERE LOWER(COALESCE(type,'')) = 'deliveredbolus' ORDER BY datetime(timestamp) DESC LIMIT 1`)
	basalTS, hasBasal := queryLatestTimestamp(conn,
		`SELECT timestamp FROM basal_rates ORDER BY datetime(timestamp) DESC LIMIT 1`)

	var pumpTS time.Time
	hasPump := false
	if hasPumpBolus && (!hasBasal || !bolusTS.Before(basalTS)) {
		pumpTS = bolusTS
		hasPump = true
	} else if hasBasal {
		pumpTS = basalTS
		hasPump = true
	}

	if hasPump {
		ageMin := now.Sub(pumpTS).Minutes()
		if ageMin < 0 {
			ageMin = 0
		}
		pumpStream.LastSyncAt = pumpTS.Format(time.RFC3339)
		pumpStream.AgeMinutes = math.Round(ageMin*10.0) / 10.0
		pumpStream.AgeLabel = formatSyncAge(ageMin)
		if ageMin <= 24*60.0 {
			pumpStream.Status = "ok"
			pumpStream.Detail = "Pump boluses & basal synced"
		} else {
			pumpStream.Status = "stale"
			pumpStream.Detail = fmt.Sprintf("No pump sync for %s", pumpStream.AgeLabel)
			resp.Alerts = append(resp.Alerts, SyncAlert{
				Code:     "pump_stale",
				Severity: "warning",
				Title:    "Pump Sync Stale (Glooko)",
				Message:  fmt.Sprintf("Last Omnipod/Glooko pump sync was %s — verify boluses and basal rates are up to date.", pumpStream.AgeLabel),
			})
		}
	} else {
		pumpStream.Status = "never"
		pumpStream.Detail = "No automated pump sync yet"
	}
	resp.Streams = append(resp.Streams, pumpStream)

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
