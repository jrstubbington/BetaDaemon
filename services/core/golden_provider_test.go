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
// tauDown=120m, tauUp=240m, IHalf=30 pmol/L),
// and L3b_DirectI50 (50% direct plasma-I + 50% delayed Id hepatic
// glycogenolysis suppression),
// and Pair_Cap185_C35_W3 (IpbAdapt 1.85x anti-windup ceiling, 0.35x compGNG,
// removal of FatFracBrake/DenseStarch and dead Rup/LowFatCarbConstraintFloor),
// and Circ_Shift22 + W3a_SoftCortisol (circadian IS peak 22:00, cortisol DKA gate IR < 0.40),
// and S3_Km62_Cap16_VG178_Gut15 (KmMuscle/KmAdipose 0.62x matched @110, CapSat 16U,
// deepFrac max 0.125, fSlow 0.12, Ktr 1.05x, VG 1.78 with K1*VG preserved,
// liquid kTr/kEmp 1.18x, BaseKabs 1.12x, TauCGM 7.0m, vmxScale 0.99018),
// and H2_C3_Hep84 (VG 1.424 [0.80x], K1/K2 1.65x, solid gut 0.90x, BaseKabs 1.80x,
// fMono 0.70, fSlow 0.06, Ktr 0.95x, Km0 0.60x, hepSens 0.84x, vmx 0.91797),
// and SG2_SugarGate_Dead12_k09,
// and ST6b_Frac14_Vmx1038 (FracSlow=0.14, P2U_slow=0.006, VmxMult=1.038, t95=224.8m),
// and A3_Vmx_0.94 (IpbAdaptMaxMult=1.25, DefaultIpbAdaptVmxMult=0.94),
// and S4_Taper_k6_f100 (AutoBasalSuspendIOBWeight=6.0, AutoBasalSuspendTaperBandMgDl=10.0)).
var goldenProviderWant = map[string]goldenSnapshot{
	"cgm_only_dense":                {Mode: "cgm", EstMean: 121.26580040560839, EstLow: 113.38685695136725, EstHigh: 127.55836614609491, UncertaintyPM: 7.085754597363831, LastUpdateSparse: false, LastUpdateGapKnown: true, LastUpdateGapMin: 5, MeanISMRatio: 1.0109086193189287, MeanEGPOffset: 0.1406490909944775, LastAcceptedSource: "cgm", PrevAcceptedSource: "cgm"},
	"fingerstick_only_sparse":       {Mode: "fingerstick", EstMean: 135.58561422721826, EstLow: 129.15626011885396, EstHigh: 142.02329963326395, UncertaintyPM: 6.433519757204991, LastUpdateSparse: true, LastUpdateGapKnown: true, LastUpdateGapMin: 100, MeanISMRatio: 0.9999999999999998, MeanEGPOffset: 0, LastAcceptedSource: "fingerstick", PrevAcceptedSource: "fingerstick"},
	"cgm_then_fingerstick_last":     {Mode: "fingerstick", EstMean: 130.4371300265515, EstLow: 125.18291740533765, EstHigh: 135.691248547883, UncertaintyPM: 5.254165571272672, LastUpdateSparse: false, LastUpdateGapKnown: true, LastUpdateGapMin: 20, MeanISMRatio: 1.00867970439157, MeanEGPOffset: 0.12879413103421203, LastAcceptedSource: "fingerstick", PrevAcceptedSource: "cgm"},
	"cgm_with_embedded_fingerstick": {Mode: "cgm", EstMean: 97.08009672003865, EstLow: 89.36764326989167, EstHigh: 102.22131741452324, UncertaintyPM: 6.426837072315784, LastUpdateSparse: false, LastUpdateGapKnown: true, LastUpdateGapMin: 5, MeanISMRatio: 1.0128071444059572, MeanEGPOffset: -0.2981342944873802, LastAcceptedSource: "cgm", PrevAcceptedSource: "cgm"},
	"cgm_long_gap_then_resume":      {Mode: "cgm", EstMean: 134.95981963322123, EstLow: 130.14529059716938, EstHigh: 142.9718837629704, UncertaintyPM: 6.413296582900514, LastUpdateSparse: false, LastUpdateGapKnown: true, LastUpdateGapMin: 5, MeanISMRatio: 1.0216103208823133, MeanEGPOffset: 0.02201922299212554, LastAcceptedSource: "cgm", PrevAcceptedSource: "cgm"},
}
