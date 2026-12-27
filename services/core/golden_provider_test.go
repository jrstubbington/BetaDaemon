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
// for 8% MARD CGM noise, anti-collapse inflation, post-gap recovery, 15m G_cgm velocity,
// TargetBG suspend threshold, UidAdipose MIIR/pod-age parity, 0.85x Fiasp SC timing /
// FracSlow=0.08 / ProteinGNG=0.35, Q3 high-X quadratic recruitment / NHGUScale=0.50,
// and I4a 0.65x matched KmMuscle / G3 dense-meal onset lag, circadian gastric
// nadir 01:30 AM (amp=0.30), P2a+P3b (Erlang-2 signaling k=2*p2 +
// mass-conserving Sub-Q capillary saturation Km=10U, FracSlow=0.0),
// R1 SteepFFA (Hill-2 RandleBrakeFactor: max 0.50, half-sat excess 360 mg/dL),
// H7 biphasic SC tail (FracSlow=0.20, KLymph=0.010, hexScale=1.00),
// Liver.ISM wired into KGlycInsulin / KGNGInsulin, and
// E1+E3+E4 EnKF updates (Dexcom [40, 400] censoring, low-IOB gate 0.75U,
// high-IOB COBGate relaxation), H4a EnKF headroom (minISMStd=0.18, tauISM=720m),
// and MI50_v90 (StateCapillaryPerf + co-centered VmxMuscle/VmxAdipose),
// and UVA0_F180_COB (60m retroactive pure-ISM-freeze EnKF smoother, maxISM=1.80,
// minISMStd=0.22, tauISM=1080m, p=0 COBGate=90g),
// and FixKISM (sign-safe K_ISM <= 0 + active-X gate X/(X+15)),
// and T2d_I50 (plasma-I sub-Ib hepatic EGP disinhibition +50% @ 0.5*Ipb),
// and P3a_P1Gate + P3b_EGP180 (COB > 10g p=1 gate, high-IOB drop exit,
// EGPOffsetDecayTauMin=180m, meal retain 0.85),
// and StateEndoFFA second-meal priming (FFA_C28_120_H30: 0.82x->1.10x,
// tauDown=120m, tauUp=240m, IHalf=30 pmol/L)).
var goldenProviderWant = map[string]goldenSnapshot{
	"cgm_only_dense":                {Mode: "cgm", EstMean: 121.7191669992202, EstLow: 114.12746495416219, EstHigh: 129.71994044199698, UncertaintyPM: 7.796237743917395, LastUpdateSparse: false, LastUpdateGapKnown: true, LastUpdateGapMin: 5, MeanISMRatio: 1.0107053453154702, MeanEGPOffset: 0.10192248995783373, LastAcceptedSource: "cgm", PrevAcceptedSource: "cgm"},
	"fingerstick_only_sparse":       {Mode: "fingerstick", EstMean: 135.6859249912817, EstLow: 129.43803739752883, EstHigh: 141.93725058108714, UncertaintyPM: 6.2496065917791555, LastUpdateSparse: true, LastUpdateGapKnown: true, LastUpdateGapMin: 100, MeanISMRatio: 0.9999999999999998, MeanEGPOffset: 0, LastAcceptedSource: "fingerstick", PrevAcceptedSource: "fingerstick"},
	"cgm_then_fingerstick_last":     {Mode: "fingerstick", EstMean: 130.4322563045147, EstLow: 125.21194117762478, EstHigh: 135.65417625137846, UncertaintyPM: 5.221117536876839, LastUpdateSparse: false, LastUpdateGapKnown: true, LastUpdateGapMin: 20, MeanISMRatio: 1.0080966384855223, MeanEGPOffset: 0.1327405062995674, LastAcceptedSource: "fingerstick", PrevAcceptedSource: "cgm"},
	"cgm_with_embedded_fingerstick": {Mode: "cgm", EstMean: 97.62765380074765, EstLow: 88.78625559241951, EstHigh: 101.53405328272444, UncertaintyPM: 6.373898845152468, LastUpdateSparse: false, LastUpdateGapKnown: true, LastUpdateGapMin: 5, MeanISMRatio: 1.01212886651612, MeanEGPOffset: -0.35445327838522345, LastAcceptedSource: "cgm", PrevAcceptedSource: "cgm"},
	"cgm_long_gap_then_resume":      {Mode: "cgm", EstMean: 135.40185915641842, EstLow: 128.6964996302118, EstHigh: 145.1477547401023, UncertaintyPM: 8.225627554945248, LastUpdateSparse: false, LastUpdateGapKnown: true, LastUpdateGapMin: 5, MeanISMRatio: 1.022488298582049, MeanEGPOffset: -0.023064759706149424, LastAcceptedSource: "cgm", PrevAcceptedSource: "cgm"},
}
