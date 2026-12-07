package main

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"os"
	"strings"
	"time"
)

const (
	lstmLookbackDays   = 28
	lstmMinWindows     = 2
	lstmContextSteps   = 24
	lstmTargetSteps    = 72
	lstmTotalSteps     = lstmContextSteps + lstmTargetSteps // 96
	lstmStrideSteps    = 3                                  // 15-minute stride matching trainer.go
	defaultMLURL       = "http://127.0.0.1:8000"
	mlProbeTimeout     = 2 * time.Second
)

// MLStatusResponse is returned by GET /api/research/ml-status.
type MLStatusResponse struct {
	SidecarReachable       bool    `json:"sidecar_reachable"`
	SidecarStatus          string  `json:"sidecar_status"` // "healthy", "degraded", "offline"
	SidecarError           string  `json:"sidecar_error,omitempty"`
	ModelLoaded            bool    `json:"model_loaded"`
	CheckpointExists       bool    `json:"checkpoint_exists"`
	CheckpointPath         string  `json:"checkpoint_path,omitempty"`
	ModelDir               string  `json:"model_dir,omitempty"`
	CheckpointUpdatedAt    *string `json:"checkpoint_updated_at"`
	LastTrainedAt          *string `json:"last_trained_at"`
	EligibleTrainingWindows int    `json:"eligible_training_windows"`
	MinWindowsToTrain      int     `json:"min_windows_to_train"`
	LookbackDays           int     `json:"lookback_days"`
	LongestContinuousHours float64 `json:"longest_continuous_hours"`
	TrainingReady          bool    `json:"training_ready"`
}

type mlSidecarStatusPayload struct {
	Status              string  `json:"status"`
	ModelLoaded         bool    `json:"model_loaded"`
	CheckpointExists    bool    `json:"checkpoint_exists"`
	CheckpointPath      string  `json:"checkpoint_path"`
	ModelDir            string  `json:"model_dir"`
	CheckpointUpdatedAt *string `json:"checkpoint_updated_at"`
	LastTrainedAt       *string `json:"last_trained_at"`
}

func resolveMLServiceBaseURL() string {
	raw := strings.TrimSpace(os.Getenv("ML_SERVICE_URL"))
	if raw == "" {
		raw = defaultMLURL
	}
	return strings.TrimRight(raw, "/")
}

func handleResearchMLStatus(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodOptions {
		w.WriteHeader(http.StatusOK)
		return
	}
	if r.Method != http.MethodGet {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	resp := ComputeMLStatus(getDB(), resolveMLServiceBaseURL(), nil, nowUTC())
	writeJSON(w, http.StatusOK, resp)
}

// ComputeMLStatus combines ML sidecar health/checkpoint status with the count of
// eligible continuous 8h training windows (2h context + 6h continuous target) in SQLite.
func ComputeMLStatus(conn *sql.DB, mlBaseURL string, client *http.Client, now time.Time) *MLStatusResponse {
	if now.IsZero() {
		now = nowUTC()
	}
	if client == nil {
		client = &http.Client{Timeout: mlProbeTimeout}
	}
	mlBaseURL = strings.TrimRight(strings.TrimSpace(mlBaseURL), "/")
	if mlBaseURL == "" {
		mlBaseURL = defaultMLURL
	}

	eligible, longestHours := CountEligibleLSTMTrainingWindows(conn, lstmLookbackDays, now)
	resp := &MLStatusResponse{
		SidecarStatus:           "offline",
		EligibleTrainingWindows: eligible,
		MinWindowsToTrain:       lstmMinWindows,
		LookbackDays:            lstmLookbackDays,
		LongestContinuousHours:  longestHours,
	}

	payload, statusCode, err := fetchMLStatusPayload(client, mlBaseURL+"/status")
	if err == nil && statusCode == http.StatusNotFound {
		payload, statusCode, err = fetchMLStatusPayload(client, mlBaseURL+"/health")
	}

	if err != nil {
		resp.SidecarReachable = false
		resp.SidecarStatus = "offline"
		resp.SidecarError = err.Error()
		return resp
	}

	if statusCode < 200 || statusCode >= 300 {
		resp.SidecarReachable = false
		resp.SidecarStatus = "degraded"
		resp.SidecarError = fmt.Sprintf("ML sidecar returned HTTP %d", statusCode)
		return resp
	}

	resp.SidecarReachable = true
	if strings.TrimSpace(payload.Status) != "" {
		resp.SidecarStatus = payload.Status
	} else {
		resp.SidecarStatus = "healthy"
	}
	resp.ModelLoaded = payload.ModelLoaded
	resp.CheckpointExists = payload.CheckpointExists
	resp.CheckpointPath = payload.CheckpointPath
	resp.ModelDir = payload.ModelDir
	resp.CheckpointUpdatedAt = payload.CheckpointUpdatedAt
	resp.LastTrainedAt = payload.LastTrainedAt
	resp.TrainingReady = resp.SidecarReachable && resp.EligibleTrainingWindows >= resp.MinWindowsToTrain
	return resp
}

func fetchMLStatusPayload(client *http.Client, url string) (*mlSidecarStatusPayload, int, error) {
	req, err := http.NewRequest(http.MethodGet, url, nil)
	if err != nil {
		return nil, 0, err
	}
	res, err := client.Do(req)
	if err != nil {
		return nil, 0, err
	}
	defer res.Body.Close()

	if res.StatusCode == http.StatusNotFound {
		return nil, res.StatusCode, nil
	}
	body, err := io.ReadAll(io.LimitReader(res.Body, 64*1024))
	if err != nil {
		return nil, res.StatusCode, err
	}
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		return nil, res.StatusCode, nil
	}
	var payload mlSidecarStatusPayload
	if err := json.Unmarshal(body, &payload); err != nil {
		return nil, res.StatusCode, fmt.Errorf("invalid JSON from ML sidecar: %w", err)
	}
	return &payload, res.StatusCode, nil
}

// CountEligibleLSTMTrainingWindows counts sliding 96-step (8-hour) windows over the
// trailing lookbackDays whose 72 target 5-minute slots all contain numeric BG readings
// and whose 24 context slots contain at least one reading (matching trainer.go).
func CountEligibleLSTMTrainingWindows(conn *sql.DB, lookbackDays int, now time.Time) (int, float64) {
	if conn == nil || lookbackDays <= 0 {
		return 0, 0
	}
	if now.IsZero() {
		now = nowUTC()
	}
	endUTC := now.UTC().Truncate(5 * time.Minute).Add(5 * time.Minute)
	startUTC := endUTC.Add(-time.Duration(lookbackDays) * 24 * time.Hour)
	numSteps := int(math.Round(endUTC.Sub(startUTC).Minutes() / 5.0))
	if numSteps <= 0 {
		return 0, 0
	}

	rows, err := conn.Query(
		`SELECT timestamp FROM bg_readings
		 WHERE value_mgdl > 0
		   AND COALESCE(source, 'cgm') != 'fingerstick_hi'
		   AND datetime(timestamp) >= datetime(?)
		   AND datetime(timestamp) < datetime(?)
		 ORDER BY datetime(timestamp) ASC`,
		startUTC.Format("2006-01-02 15:04:05"),
		endUTC.Format("2006-01-02 15:04:05"),
	)
	if err != nil {
		return 0, 0
	}
	defer rows.Close()

	hasBG := make([]bool, numSteps)
	for rows.Next() {
		var tsStr string
		if scanErr := rows.Scan(&tsStr); scanErr != nil {
			continue
		}
		ts, parseErr := parseFlexibleTimestamp(tsStr)
		if parseErr != nil {
			continue
		}
		idx := int(math.Floor(ts.UTC().Sub(startUTC).Minutes() / 5.0))
		if idx >= 0 && idx < numSteps {
			hasBG[idx] = true
		}
	}

	maxRun := 0
	curRun := 0
	prefix := make([]int, numSteps+1)
	for i := 0; i < numSteps; i++ {
		prefix[i+1] = prefix[i]
		if hasBG[i] {
			prefix[i+1]++
			curRun++
			if curRun > maxRun {
				maxRun = curRun
			}
		} else {
			curRun = 0
		}
	}

	longestHours := round1Clean(float64(maxRun) * 5.0 / 60.0)
	if numSteps < lstmTotalSteps {
		return 0, longestHours
	}

	eligible := 0
	for i := 0; i <= numSteps-lstmTotalSteps; i += lstmStrideSteps {
		ctxCount := prefix[i+lstmContextSteps] - prefix[i]
		tgtCount := prefix[i+lstmTotalSteps] - prefix[i+lstmContextSteps]
		if ctxCount > 0 && tgtCount == lstmTargetSteps {
			eligible++
		}
	}
	return eligible, longestHours
}
