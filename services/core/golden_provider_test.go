package main

import (
	"math"
	"os"
	"testing"
	"time"
)

// Golden characterization tests for the glucose-source assimilation path
// (Phase 0, step 0.2 of docs/PROVIDER_PUMP_ABSTRACTION_PLAN.md).
//
// They pin the observable output of BuildLiveEnKFSnapshot for CGM-only,
// fingerstick-only, and mixed streams so the GlucoseProvider / SensorMetadata
// refactor can be proven to be zero-behavior-change. Everything is synthetic:
// temporary SQLite, an injected clock, fixed basal and no network.
//
// To regenerate expectations after an INTENTIONAL behavior change, run:
//
//	GOLDEN_CAPTURE=1 go test -run TestGoldenGlucoseSourceAssimilation -v ./services/core
//
// and copy the logged values into goldenProviderCases.

type goldenReading struct {
	minsAgo float64
	value   float64
	source  string
}

type goldenSnapshot struct {
	Mode               string
	EstMean            float64
	EstLow             float64
	EstHigh            float64
	UncertaintyPM      float64
	LastUpdateSparse   bool
	LastUpdateGapKnown bool
	LastUpdateGapMin   float64
	MeanISMRatio       float64
	MeanEGPOffset      float64
	LastAcceptedSource string
	PrevAcceptedSource string
}

type goldenProviderCase struct {
	name     string
	readings []goldenReading
	want     goldenSnapshot
}

const goldenTol = 1e-6

func cgmStream(fromMinsAgo, toMinsAgo float64, valueAt func(minsAgo float64) float64) []goldenReading {
	var out []goldenReading
	for m := fromMinsAgo; m >= toMinsAgo; m -= 5 {
		out = append(out, goldenReading{minsAgo: m, value: valueAt(m), source: "cgm"})
	}
	return out
}

func goldenProviderCases() []goldenProviderCase {
	flatish := func(m float64) float64 { return 118.0 + 10.0*math.Sin(m/40.0) }
	descending := func(m float64) float64 { return 90.0 + 0.3*m }

	mixed := cgmStream(180, 25, flatish)
	mixed = append(mixed, goldenReading{minsAgo: 5, value: 131.0, source: "fingerstick"})

	cgmWithEmbeddedFingerstick := cgmStream(180, 0, descending)
	cgmWithEmbeddedFingerstick = append(cgmWithEmbeddedFingerstick,
		goldenReading{minsAgo: 62, value: 160.0, source: "fingerstick"})

	return []goldenProviderCase{
		{
			name:     "cgm_only_dense",
			readings: cgmStream(180, 0, flatish),
		},
		{
			name: "fingerstick_only_sparse",
			readings: []goldenReading{
				{minsAgo: 230, value: 120, source: "fingerstick"},
				{minsAgo: 110, value: 150, source: "fingerstick"},
				{minsAgo: 10, value: 135, source: "fingerstick"},
			},
		},
		{
			name:     "cgm_then_fingerstick_last",
			readings: mixed,
		},
		{
			name:     "cgm_with_embedded_fingerstick",
			readings: cgmWithEmbeddedFingerstick,
		},
		{
			name: "cgm_long_gap_then_resume",
			readings: append(
				cgmStream(240, 150, flatish),
				cgmStream(60, 0, func(m float64) float64 { return 140.0 - 0.2*m })...,
			),
		},
	}
}

func buildGoldenSnapshot(t *testing.T, readings []goldenReading) goldenSnapshot {
	t.Helper()
	setupTestDB(t)
	invalidateOptCache()
	t.Cleanup(invalidateOptCache)
	seedChampionParamsForSyncTest(t)

	fixedNow := time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)
	origNowUTC := nowUTC
	nowUTC = func() time.Time { return fixedNow }
	t.Cleanup(func() { nowUTC = origNowUTC })

	// Explicit programmed basal so the replay is not on an implicit 0 U/hr suspension.
	if _, err := db.Exec(`INSERT INTO basal_rates (timestamp, rate_u_hr) VALUES (?, ?)`,
		fixedNow.Add(-12*time.Hour).Format("2006-01-02 15:04:05"), 1.0); err != nil {
		t.Fatalf("seed basal: %v", err)
	}

	for _, r := range readings {
		ts := fixedNow.Add(-time.Duration(r.minsAgo * float64(time.Minute)))
		if err := LogBGReading(ts, r.value, r.source, "Flat"); err != nil {
			t.Fatalf("LogBGReading(%v, %.0f, %s): %v", ts, r.value, r.source, err)
		}
	}

	snap, err := BuildLiveEnKFSnapshot(81.87, nil, fixedNow)
	if err != nil {
		t.Fatalf("BuildLiveEnKFSnapshot: %v", err)
	}

	g := goldenSnapshot{
		Mode:               snap.Mode,
		EstMean:            snap.EstMean,
		EstLow:             snap.EstLow,
		EstHigh:            snap.EstHigh,
		UncertaintyPM:      snap.UncertaintyPM,
		LastUpdateSparse:   snap.LastUpdateSparse,
		LastUpdateGapKnown: snap.LastUpdateGapKnown,
		LastUpdateGapMin:   snap.LastUpdateGapMin,
	}
	if snap.EnKF != nil {
		if snap.EnKF.BaseISM > 0 {
			g.MeanISMRatio = snap.EnKF.MeanISM() / snap.EnKF.BaseISM
		}
		g.MeanEGPOffset = snap.EnKF.MeanEGPOffset()
	}
	if snap.LastAcceptedBG != nil {
		g.LastAcceptedSource = snap.LastAcceptedBG.Source
	}
	if snap.PrevAcceptedBG != nil {
		g.PrevAcceptedSource = snap.PrevAcceptedBG.Source
	}
	return g
}

func TestGoldenGlucoseSourceAssimilation(t *testing.T) {
	capture := os.Getenv("GOLDEN_CAPTURE") != ""

	for _, tc := range goldenProviderCases() {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			got := buildGoldenSnapshot(t, tc.readings)

			if capture {
				t.Logf("GOLDEN %s: %#v", tc.name, got)
				return
			}

			// Determinism: a second identical build must match bit-for-bit.
			again := buildGoldenSnapshot(t, tc.readings)
			if got != again {
				t.Fatalf("non-deterministic snapshot:\n first=%#v\nsecond=%#v", got, again)
			}

			want, ok := goldenProviderWant[tc.name]
			if !ok {
				t.Fatalf("no golden expectation recorded for %q; got %#v", tc.name, got)
			}
			assertGoldenSnapshot(t, got, want)
		})
	}
}

func assertGoldenSnapshot(t *testing.T, got, want goldenSnapshot) {
	t.Helper()
	if got.Mode != want.Mode {
		t.Errorf("Mode = %q, want %q", got.Mode, want.Mode)
	}
	if got.LastUpdateSparse != want.LastUpdateSparse {
		t.Errorf("LastUpdateSparse = %v, want %v", got.LastUpdateSparse, want.LastUpdateSparse)
	}
	if got.LastUpdateGapKnown != want.LastUpdateGapKnown {
		t.Errorf("LastUpdateGapKnown = %v, want %v", got.LastUpdateGapKnown, want.LastUpdateGapKnown)
	}
	if got.LastAcceptedSource != want.LastAcceptedSource {
		t.Errorf("LastAcceptedSource = %q, want %q", got.LastAcceptedSource, want.LastAcceptedSource)
	}
	if got.PrevAcceptedSource != want.PrevAcceptedSource {
		t.Errorf("PrevAcceptedSource = %q, want %q", got.PrevAcceptedSource, want.PrevAcceptedSource)
	}
	for _, f := range []struct {
		name      string
		got, want float64
	}{
		{"EstMean", got.EstMean, want.EstMean},
		{"EstLow", got.EstLow, want.EstLow},
		{"EstHigh", got.EstHigh, want.EstHigh},
		{"UncertaintyPM", got.UncertaintyPM, want.UncertaintyPM},
		{"LastUpdateGapMin", got.LastUpdateGapMin, want.LastUpdateGapMin},
		{"MeanISMRatio", got.MeanISMRatio, want.MeanISMRatio},
		{"MeanEGPOffset", got.MeanEGPOffset, want.MeanEGPOffset},
	} {
		if math.Abs(f.got-f.want) > goldenTol {
			t.Errorf("%s = %.9f, want %.9f (tol %g)", f.name, f.got, f.want, goldenTol)
		}
	}
}

// goldenProviderWant holds the recorded baseline (updated via GOLDEN_CAPTURE=1
// for 8% MARD CGM noise, anti-collapse inflation, post-gap recovery, and 15m G_cgm velocity).
var goldenProviderWant = map[string]goldenSnapshot{
	"cgm_only_dense":                {Mode: "cgm", EstMean: 121.22258584257038, EstLow: 113.50168051587941, EstHigh: 128.66768961186267, UncertaintyPM: 7.583004547991628, LastUpdateSparse: false, LastUpdateGapKnown: true, LastUpdateGapMin: 5, MeanISMRatio: 0.9401656209759252, MeanEGPOffset: 0.13624523150148615, LastAcceptedSource: "cgm", PrevAcceptedSource: "cgm"},
	"fingerstick_only_sparse":       {Mode: "fingerstick", EstMean: 135.6959443720932, EstLow: 129.50897595267776, EstHigh: 141.88610230430638, UncertaintyPM: 6.188563175814309, LastUpdateSparse: true, LastUpdateGapKnown: true, LastUpdateGapMin: 100.0, MeanISMRatio: 0.9999999999999998, MeanEGPOffset: 0.0, LastAcceptedSource: "fingerstick", PrevAcceptedSource: "fingerstick"},
	"cgm_then_fingerstick_last":     {Mode: "fingerstick", EstMean: 130.42460905840625, EstLow: 125.21251340357588, EstHigh: 135.63819276580318, UncertaintyPM: 5.21283968111365, LastUpdateSparse: false, LastUpdateGapKnown: true, LastUpdateGapMin: 20.0, MeanISMRatio: 0.9398476863977141, MeanEGPOffset: 0.13315358760762955, LastAcceptedSource: "fingerstick", PrevAcceptedSource: "cgm"},
	"cgm_with_embedded_fingerstick": {Mode: "cgm", EstMean: 94.52613109465774, EstLow: 87.25776122254202, EstHigh: 101.28236412523967, UncertaintyPM: 7.012301451348826, LastUpdateSparse: false, LastUpdateGapKnown: true, LastUpdateGapMin: 5, MeanISMRatio: 1.0967008894815644, MeanEGPOffset: -0.19413505586022164, LastAcceptedSource: "cgm", PrevAcceptedSource: "cgm"},
	"cgm_long_gap_then_resume":      {Mode: "cgm", EstMean: 135.04111130326328, EstLow: 125.3858608405606, EstHigh: 142.73483628586203, UncertaintyPM: 8.674487722650717, LastUpdateSparse: false, LastUpdateGapKnown: true, LastUpdateGapMin: 5, MeanISMRatio: 1.0675278786950606, MeanEGPOffset: 0.05346997837417233, LastAcceptedSource: "cgm", PrevAcceptedSource: "cgm"},
}
