package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestCountEligibleLSTMTrainingWindows(t *testing.T) {
	setupTestDB(t)
	now := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)

	// 1. Sparse fingersticks yield 0 eligible 8h continuous windows.
	for i := 0; i < 6; i++ {
		if err := LogBGReading(now.Add(-time.Duration(i*4)*time.Hour), 120.0, "fingerstick", "Manual"); err != nil {
			t.Fatalf("LogBGReading fingerstick: %v", err)
		}
	}
	eligible, longest := CountEligibleLSTMTrainingWindows(getDB(), 28, now)
	if eligible != 0 {
		t.Fatalf("expected 0 eligible windows for sparse fingersticks, got %d", eligible)
	}
	if longest <= 0 || longest > 0.2 {
		t.Fatalf("expected longest continuous streak ~0.1h, got %.2fh", longest)
	}

	// 2. A 5h CGM run (-16h to -11h, leaving a 1h gap before -10h) yields 0 windows (<72 target steps).
	gapRun1 := now.Add(-16 * time.Hour)
	for s := 0; s < 60; s++ {
		if err := LogBGReading(gapRun1.Add(time.Duration(s*5)*time.Minute), 120.0, "cgm", "Flat"); err != nil {
			t.Fatalf("LogBGReading gapRun1[%d]: %v", s, err)
		}
	}
	eligibleGap, _ := CountEligibleLSTMTrainingWindows(getDB(), 28, now)
	if eligibleGap != 0 {
		t.Fatalf("expected 0 eligible windows for 5h CGM run (<6h target), got %d", eligibleGap)
	}

	// 3. Add an unbroken 10h CGM run (120 x 5-min steps):
	// Any stride-3 window whose 72 target steps lie within the 120 steps (and >=1 context step
	// overlaps) is eligible (48 possible start offsets => 16 or 17 depending on stride alignment).
	runStart := now.Add(-10 * time.Hour)
	for s := 0; s < 120; s++ {
		ts := runStart.Add(time.Duration(s*5) * time.Minute)
		if err := LogBGReading(ts, 115.0+float64(s%10), "cgm", "Flat"); err != nil {
			t.Fatalf("LogBGReading cgm[%d]: %v", s, err)
		}
	}
	eligible2, longest2 := CountEligibleLSTMTrainingWindows(getDB(), 28, now)
	if eligible2 < 16 || eligible2 > 17 {
		t.Fatalf("expected 16-17 eligible windows for 10h continuous CGM, got %d", eligible2)
	}
	if longest2 < 9.9 || longest2 > 10.1 {
		t.Fatalf("expected longest continuous streak ~10.0h, got %.2fh", longest2)
	}
}

func TestComputeMLStatus_OnlineFallbackAndOffline(t *testing.T) {
	setupTestDB(t)
	now := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)

	// Seed 10h continuous CGM so eligible_training_windows >= 2.
	runStart := now.Add(-10 * time.Hour)
	for s := 0; s < 120; s++ {
		if err := LogBGReading(runStart.Add(time.Duration(s*5)*time.Minute), 125.0, "cgm", "Flat"); err != nil {
			t.Fatalf("seed cgm: %v", err)
		}
	}

	// 1. Healthy /status endpoint.
	srvStatus := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/status" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"status":                "healthy",
			"model_loaded":          true,
			"checkpoint_exists":     true,
			"checkpoint_path":       "/data/models/model.pt",
			"model_dir":             "/data/models",
			"checkpoint_updated_at": "2026-12-06T20:00:00Z",
			"last_trained_at":       "2026-12-06T20:00:00Z",
		})
	}))
	defer srvStatus.Close()

	resOnline := ComputeMLStatus(getDB(), srvStatus.URL, srvStatus.Client(), now)
	if !resOnline.SidecarReachable || resOnline.SidecarStatus != "healthy" || !resOnline.ModelLoaded || !resOnline.CheckpointExists || !resOnline.TrainingReady {
		t.Fatalf("unexpected online status response: %+v", resOnline)
	}
	wantWindows, _ := CountEligibleLSTMTrainingWindows(getDB(), 28, now)
	if resOnline.ModelDir != "/data/models" || resOnline.EligibleTrainingWindows != wantWindows || wantWindows < 16 {
		t.Fatalf("expected model_dir=/data/models and windows=%d (>=16), got %+v", wantWindows, resOnline)
	}

	// 2. Fallback to /health when /status returns 404.
	srvLegacy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/health" {
			_ = json.NewEncoder(w).Encode(map[string]any{"status": "healthy"})
			return
		}
		http.NotFound(w, r)
	}))
	defer srvLegacy.Close()

	resFallback := ComputeMLStatus(getDB(), srvLegacy.URL, srvLegacy.Client(), now)
	if !resFallback.SidecarReachable || resFallback.SidecarStatus != "healthy" || resFallback.CheckpointExists {
		t.Fatalf("unexpected fallback status response: %+v", resFallback)
	}

	// 3. Offline / unreachable sidecar degrades gracefully.
	resOffline := ComputeMLStatus(getDB(), "http://127.0.0.1:1", &http.Client{Timeout: 100 * time.Millisecond}, now)
	if resOffline.SidecarReachable || resOffline.SidecarStatus != "offline" || resOffline.TrainingReady {
		t.Fatalf("expected offline graceful status, got %+v", resOffline)
	}
	if resOffline.EligibleTrainingWindows != wantWindows {
		t.Fatalf("expected SQLite window count (%d) preserved while sidecar offline, got %d", wantWindows, resOffline.EligibleTrainingWindows)
	}

	// 4. HTTP handler smoke check via buildAPIMux.
	t.Setenv("ML_SERVICE_URL", srvStatus.URL)
	handler := enableCORS(buildAPIMux())
	rec := doJSONRequest(t, handler, http.MethodGet, "/api/research/ml-status", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/research/ml-status status=%d body=%s", rec.Code, rec.Body.String())
	}
	var httpResp MLStatusResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &httpResp); err != nil {
		t.Fatalf("decode ml-status: %v", err)
	}
	if !httpResp.SidecarReachable || httpResp.ModelDir != "/data/models" {
		t.Fatalf("unexpected HTTP ml-status response: %+v", httpResp)
	}
}
