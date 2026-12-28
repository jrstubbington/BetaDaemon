package optimizer

import (
	"math"
	"strings"
	"testing"
)

func TestPreserveUntunedParamsAcrossTier1Run(t *testing.T) {
	champ := DefaultStubbingtonParams()
	champ[1] = 1.12  // GER
	champ[3] = 1.08  // IAS
	champ[6] = 1.15  // FatDelay
	champ[7] = 0.92  // ProtDelay
	champ[9] = 1.06  // VG
	champ[13] = 0.90 // TauCGM
	champ[14] = 0.22 // GSymp
	champ[16] = 0.93 // KtrMultiplier
	champ[18] = 0.18 // GWithdraw

	preserved := PreserveUntunedParams(champ)
	for _, tc := range []struct {
		idx  int
		name string
		want float64
	}{
		{1, "GER", 1.12},
		{3, "IAS", 1.08},
		{6, "FatDelay", 1.15},
		{7, "ProtDelay", 0.92},
		{9, "VG", 1.06},
		{13, "TauCGM", 0.90},
		{14, "GSymp", 0.22},
		{16, "KtrMultiplier", 0.93},
		{18, "GWithdraw", 0.18},
	} {
		if math.Abs(preserved[tc.idx]-tc.want) > 1e-12 {
			t.Fatalf("PreserveUntunedParams[%d %s] = %.6f, want %.6f", tc.idx, tc.name, preserved[tc.idx], tc.want)
		}
	}

	// Verify Tier 1 multi-window run tunes ISM/EGP while leaving every untuned
	// structural slot and biphasic gain verbatim intact.
	full := generateSyntheticTimeline(108, []float64{1.30, 1.12, 0.90, 0.93}, false, 2.0, 77)
	var windows []CalibrationWindow
	for i := 0; i < 9; i++ {
		start := i * 144
		if start+144 > len(full) {
			break
		}
		windows = append(windows, CalibrationWindow{
			Context: full[start : start+72],
			Eval:    full[start+72 : start+144],
		})
	}
	_, fitted, _, _ := RunMultiWindowSystemIdPipeline(81.87, windows, champ, nil)
	for _, tc := range []struct {
		idx  int
		name string
		want float64
	}{
		{1, "GER", 1.12},
		{3, "IAS", 1.08},
		{6, "FatDelay", 1.15},
		{7, "ProtDelay", 0.92},
		{9, "VG", 1.06},
		{13, "TauCGM", 0.90},
		{14, "GSymp", 0.22},
		{16, "KtrMultiplier", 0.93},
		{18, "GWithdraw", 0.18},
	} {
		if math.Abs(fitted[tc.idx]-tc.want) > 1e-9 {
			t.Errorf("Tier 1 run altered %s (p[%d]): got %.9f, want %.9f", tc.name, tc.idx, fitted[tc.idx], tc.want)
		}
	}
}

func TestDiscoverEmergentClinicalRatiosHonorsCustomVG(t *testing.T) {
	makeVG := func(vgMult float64) EmergentClinicalRatios {
		p := DefaultStubbingtonParams()
		p[9] = vgMult
		return DiscoverEmergentClinicalRatiosWithBasal(81.87, 1.1, p)
	}
	rLow := makeVG(0.88)
	rMid := makeVG(1.00)
	rHigh := makeVG(1.12)

	t.Logf("VG=0.88 -> CF=%.1f ICR=1:%.1fg | VG=1.00 -> CF=%.1f ICR=1:%.1fg | VG=1.12 -> CF=%.1f ICR=1:%.1fg",
		rLow.DiscoveredCF, rLow.DiscoveredICR,
		rMid.DiscoveredCF, rMid.DiscoveredICR,
		rHigh.DiscoveredCF, rHigh.DiscoveredICR)

	if rLow.DiscoveredCF == rMid.DiscoveredCF && rMid.DiscoveredCF == rHigh.DiscoveredCF {
		t.Fatalf("expected DiscoveredCF to respond to p[9] (VG), got identical %.1f across VG=0.88/1.00/1.12", rMid.DiscoveredCF)
	}
	if rLow.DiscoveredCF <= rHigh.DiscoveredCF {
		t.Errorf("expected smaller VG (0.88) to yield larger CF than larger VG (1.12): %.1f vs %.1f", rLow.DiscoveredCF, rHigh.DiscoveredCF)
	}
}

func TestApplyCommitDamping(t *testing.T) {
	champ := DefaultStubbingtonParams()
	champ[0] = 1.00
	champ[2] = 1.00
	champ[14] = 0.10
	champ[18] = 0.20
	champ[9] = 1.05
	champ[1] = 1.10

	fitted := DefaultStubbingtonParams()
	fitted[0] = 1.40
	fitted[2] = 0.80
	fitted[14] = 0.30
	fitted[18] = 0.40
	fitted[9] = 1.05
	fitted[1] = 1.10

	got := ApplyCommitDamping(champ, fitted, CommitDampingAlpha, Tier1MetabolicSpecs4D)
	want := []struct {
		idx  int
		name string
		val  float64
	}{
		{0, "ISM", 1.12},
		{2, "EGP", 0.94},
		{14, "GSymp", 0.16},
		{18, "GWithdraw", 0.26},
		{9, "VG", 1.05},
		{1, "GER", 1.10},
	}
	for _, tc := range want {
		if math.Abs(got[tc.idx]-tc.val) > 1e-9 {
			t.Errorf("damped %s (p[%d]) = %.6f, want %.6f", tc.name, tc.idx, got[tc.idx], tc.val)
		}
	}

	// Empty champion bypasses damping cleanly (cold start).
	cold := ApplyCommitDamping(nil, fitted, CommitDampingAlpha, Tier1MetabolicSpecs4D)
	if math.Abs(cold[0]-1.40) > 1e-9 {
		t.Errorf("cold-start damping altered fitted ISM: got %.4f, want 1.40", cold[0])
	}
}

func TestCheckClinicalPreCommitGate(t *testing.T) {
	// Neutral baseline passes all three gates.
	base := DefaultStubbingtonParams()
	if reason := CheckClinicalPreCommitGate(base, 81.87, 1.1); reason != "" {
		t.Fatalf("expected default params to pass pre-commit gate, got %q", reason)
	}

	// Slow KtrMultiplier pushes PeakActionMin above 60m -> rejected.
	slowKtr := DefaultStubbingtonParams()
	slowKtr[16] = 0.65
	if reason := CheckClinicalPreCommitGate(slowKtr, 81.87, 1.1); !strings.Contains(reason, "PeakActionMin") {
		t.Errorf("expected PeakActionMin rejection for Ktr=0.65, got %q", reason)
	}

	// Shrunken plasma glucose distribution volume preserves fasting equilibrium and
	// PeakActionMin while amplifying the 10.7U bolus swing below LateHypo safety floors.
	smallVG := DefaultStubbingtonParams()
	smallVG[9] = 0.65
	if reason := CheckClinicalPreCommitGate(smallVG, 81.87, 1.1); !strings.Contains(reason, "LateHypo") {
		t.Errorf("expected LateHypo rejection for VG=0.65, got %q", reason)
	}

	// Healthy calibrated ISM=1.15, GER=1.05, EGP=0.95 passes both structural and
	// ICR-matched calibrated LateHypo stress checks.
	inRange := DefaultStubbingtonParams()
	inRange[0] = 1.15
	inRange[1] = 1.05
	inRange[2] = 0.95
	if reason := CheckClinicalPreCommitGate(inRange, 81.87, 1.1); reason != "" {
		t.Errorf("expected healthy calibrated ISM=1.15/GER=1.05/EGP=0.95 to pass pre-commit gate, got %q", reason)
	}

	// Check equilibrium path stays clean with extreme custom VG + EGP.
	customVG := DefaultStubbingtonParams()
	customVG[9] = 1.15
	if reason := CheckClinicalPreCommitGate(customVG, 81.87, 1.1); strings.Contains(reason, "equilibrium") {
		t.Errorf("expected custom VG=1.15 to preserve fasting equilibrium, got %q", reason)
	}
}

func TestComputeCoherenceScoreCentersEGPAtOne(t *testing.T) {
	base := DefaultStubbingtonParams()
	resBase := ComputeCoherenceScore(base)
	if math.Abs(resBase.Score-100.0) > 1e-9 || math.Abs(resBase.TotalDivergence) > 1e-9 {
		t.Fatalf("expected default params (EGP=1.0) coherence=100.0 div=0.0, got score=%.2f div=%.4f",
			resBase.Score, resBase.TotalDivergence)
	}

	low := DefaultStubbingtonParams()
	low[2] = 0.5
	high := DefaultStubbingtonParams()
	high[2] = 2.0
	resLow := ComputeCoherenceScore(low)
	resHigh := ComputeCoherenceScore(high)
	if math.Abs(resLow.TotalDivergence-1.0) > 1e-9 || math.Abs(resHigh.TotalDivergence-1.0) > 1e-9 {
		t.Errorf("expected symmetric 1.0-octave divergence for EGP=0.5/2.0 around 1.0, got %.4f / %.4f",
			resLow.TotalDivergence, resHigh.TotalDivergence)
	}
}
