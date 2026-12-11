package main

import (
	"encoding/json"
	"math"
	"net/http"
	"testing"
	"time"

	"betadaemon/pkg/glucose"
)

func TestGlucoseSourceHelpers(t *testing.T) {
	cases := []struct {
		src      string
		wantBGM  bool
		wantCGM  bool
		wantHi   bool
		wantKind glucose.Kind
	}{
		{glucose.SourceCGM, false, true, false, glucose.KindCGM},
		{"", false, true, false, glucose.KindCGM},
		{"legacy_unknown", false, true, false, glucose.KindCGM},
		{glucose.SourceFingerstick, true, false, false, glucose.KindBGM},
		{glucose.SourceFingerstickHI, true, false, true, glucose.KindBGM},
	}
	for _, tc := range cases {
		if got := isBGM(tc.src); got != tc.wantBGM {
			t.Errorf("isBGM(%q) = %v, want %v", tc.src, got, tc.wantBGM)
		}
		if got := isCGM(tc.src); got != tc.wantCGM {
			t.Errorf("isCGM(%q) = %v, want %v", tc.src, got, tc.wantCGM)
		}
		if got := isCensoredHigh(tc.src); got != tc.wantHi {
			t.Errorf("isCensoredHigh(%q) = %v, want %v", tc.src, got, tc.wantHi)
		}
		meta := defaultSensorMeta(tc.src)
		if meta == nil || meta.Kind != tc.wantKind {
			t.Fatalf("defaultSensorMeta(%q) = %+v, want Kind=%q", tc.src, meta, tc.wantKind)
		}
		for _, y := range []float64{50, 110, 200, 400} {
			wantSigma := math.Max(10.0, 0.09*y)
			if tc.wantBGM {
				wantSigma = math.Max(4.0, 0.025*y)
			}
			if got := meta.NoiseSigma(y); got != wantSigma {
				t.Errorf("defaultSensorMeta(%q).NoiseSigma(%.0f) = %.6f, want %.6f", tc.src, y, got, wantSigma)
			}
		}
	}
}

func TestBuildLiveEnKFSnapshotCensorHighAndEmptySource(t *testing.T) {
	t.Run("fingerstick_hi_routes_as_bgm_and_preserves_censor_alerts", func(t *testing.T) {
		setupTestDB(t)
		invalidateOptCache()
		t.Cleanup(invalidateOptCache)
		seedChampionParamsForSyncTest(t)

		fixedNow := time.Date(2026, 12, 10, 14, 0, 0, 0, time.UTC)
		if err := LogBGReading(fixedNow.Add(-90*time.Minute), 380.0, glucose.SourceFingerstick, "Manual"); err != nil {
			t.Fatalf("LogBGReading prior: %v", err)
		}
		if err := LogBGReading(fixedNow.Add(-5*time.Minute), 600.0, glucose.SourceFingerstickHI, "HI"); err != nil {
			t.Fatalf("LogBGReading HI: %v", err)
		}

		snap, err := BuildLiveEnKFSnapshot(81.87, nil, fixedNow)
		if err != nil {
			t.Fatalf("BuildLiveEnKFSnapshot: %v", err)
		}
		if snap.Mode != "fingerstick" {
			t.Fatalf("Mode = %q, want fingerstick", snap.Mode)
		}
		if snap.LastReading == nil || snap.LastReading.Source != glucose.SourceFingerstickHI {
			t.Fatalf("LastReading.Source = %+v, want %q", snap.LastReading, glucose.SourceFingerstickHI)
		}
		if snap.LastAcceptedBG == nil || snap.LastAcceptedBG.Source != glucose.SourceFingerstick {
			t.Fatalf("LastAcceptedBG = %+v, want Source=%q", snap.LastAcceptedBG, glucose.SourceFingerstick)
		}
		if !snap.LastUpdateSparse {
			t.Fatalf("expected fingerstick_hi stream to remain sparse-gated")
		}

		state, err := computeCurrentStateFromSnapshot(snap)
		if err != nil {
			t.Fatalf("computeCurrentStateFromSnapshot: %v", err)
		}
		if !state.NeedsFingerstick || !state.SiteOcclusionSuspected {
			t.Fatalf("expected NeedsFingerstick=true and SiteOcclusionSuspected=true for fingerstick_hi, got %+v", state)
		}
	})

	t.Run("empty_db_source_defaults_to_cgm", func(t *testing.T) {
		setupTestDB(t)
		invalidateOptCache()
		t.Cleanup(invalidateOptCache)
		seedChampionParamsForSyncTest(t)

		fixedNow := time.Date(2026, 12, 10, 14, 0, 0, 0, time.UTC)
		for m := 30; m >= 5; m -= 5 {
			ts := fixedNow.Add(-time.Duration(m) * time.Minute).Format("2006-01-02 15:04:05")
			if _, err := db.Exec(`INSERT INTO bg_readings (timestamp, value_mgdl, trend, source) VALUES (?, ?, ?, '')`, ts, 125.0, "Flat"); err != nil {
				t.Fatalf("insert empty-source bg: %v", err)
			}
		}

		snap, err := BuildLiveEnKFSnapshot(81.87, nil, fixedNow)
		if err != nil {
			t.Fatalf("BuildLiveEnKFSnapshot: %v", err)
		}
		if snap.Mode != "cgm" {
			t.Fatalf("Mode = %q, want cgm for empty DB source", snap.Mode)
		}
		if snap.LastAcceptedBG == nil || snap.LastAcceptedBG.Source != glucose.SourceCGM {
			t.Fatalf("LastAcceptedBG = %+v, want Source=%q", snap.LastAcceptedBG, glucose.SourceCGM)
		}
	})
}

// TestHandleLogBGNormalizesSource pins the manual fingerstick provider
// routing (provider/pump plan step 3.4): /api/log/bg must canonicalize its
// source via glucose.NormalizeSource while preserving the 20-600 mg/dL
// validation range and the fingerstick_hi (HI) handling.
func TestHandleLogBGNormalizesSource(t *testing.T) {
	setupTestDB(t)
	handler := enableCORS(buildAPIMux())

	post := func(t *testing.T, req LogBGRequest) map[string]interface{} {
		t.Helper()
		rec := doJSONRequest(t, handler, http.MethodPost, "/api/log/bg", req)
		if rec.Code != http.StatusOK {
			t.Fatalf("POST /api/log/bg (%+v) status = %d, body = %s", req, rec.Code, rec.Body.String())
		}
		var resp map[string]interface{}
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatalf("decode /api/log/bg response: %v", err)
		}
		return resp
	}
	storedSource := func(t *testing.T, value float64) string {
		t.Helper()
		var source string
		if err := db.QueryRow(`SELECT source FROM bg_readings WHERE value_mgdl = ?`, value).Scan(&source); err != nil {
			t.Fatalf("query stored row for value %.0f: %v", value, err)
		}
		return source
	}

	// Empty source still defaults to fingerstick: this is the manual meter
	// endpoint, and the previous default must not change.
	resp := post(t, LogBGRequest{ValueMgDl: 120.0, Trend: "Manual"})
	if resp["source"] != glucose.SourceFingerstick {
		t.Errorf("empty source response = %v, want %q", resp["source"], glucose.SourceFingerstick)
	}
	if got := storedSource(t, 120.0); got != glucose.SourceFingerstick {
		t.Errorf("empty source stored = %q, want %q", got, glucose.SourceFingerstick)
	}

	// Explicit contract sources round-trip unchanged.
	post(t, LogBGRequest{ValueMgDl: 130.0, Source: glucose.SourceFingerstick})
	if got := storedSource(t, 130.0); got != glucose.SourceFingerstick {
		t.Errorf("fingerstick stored = %q, want %q", got, glucose.SourceFingerstick)
	}
	post(t, LogBGRequest{ValueMgDl: 122.0, Source: glucose.SourceCGM})
	if got := storedSource(t, 122.0); got != glucose.SourceCGM {
		t.Errorf("cgm stored = %q, want %q", got, glucose.SourceCGM)
	}

	// Unknown sources normalize to the stored "cgm" contract string, exactly
	// like the collector ingest path (plan step 1.11).
	post(t, LogBGRequest{ValueMgDl: 111.0, Source: "nightscout"})
	if got := storedSource(t, 111.0); got != glucose.SourceCGM {
		t.Errorf("unknown source stored = %q, want normalized %q", got, glucose.SourceCGM)
	}

	// HI handling preserved: source fingerstick_hi and the explicit
	// censored_high flag both store a 600 mg/dL fingerstick_hi reading.
	post(t, LogBGRequest{ValueMgDl: 640.0, Source: glucose.SourceFingerstickHI})
	post(t, LogBGRequest{ValueMgDl: 610.0, CensoredHigh: true})
	var hiCount int
	if err := db.QueryRow(
		`SELECT COUNT(*) FROM bg_readings WHERE value_mgdl = 600.0 AND source = 'fingerstick_hi'`).
		Scan(&hiCount); err != nil {
		t.Fatalf("count fingerstick_hi rows: %v", err)
	}
	if hiCount != 2 {
		t.Errorf("fingerstick_hi rows = %d, want 2 (source string + censored_high flag)", hiCount)
	}

	// The 20-600 mg/dL validation range is unchanged for uncensored posts.
	for _, bad := range []float64{19.9, 600.1} {
		rec := doJSONRequest(t, handler, http.MethodPost, "/api/log/bg", LogBGRequest{ValueMgDl: bad})
		if rec.Code != http.StatusBadRequest {
			t.Errorf("value %.1f status = %d, want %d", bad, rec.Code, http.StatusBadRequest)
		}
	}
}
