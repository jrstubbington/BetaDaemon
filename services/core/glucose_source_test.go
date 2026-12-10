package main

import (
	"math"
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
