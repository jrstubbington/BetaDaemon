package optimizer

import (
	"math"
	"strings"
	"testing"
)

func TestBuildTier2StructuralSpecsCentersVGPrior(t *testing.T) {
	const vgPriorMult = 0.85
	specs := BuildTier2StructuralSpecs(vgPriorMult)
	if len(specs) != 6 {
		t.Fatalf("expected 6 Tier 2 specs, got %d", len(specs))
	}

	byIdx := make(map[int]MAPParamSpec, len(specs))
	for _, s := range specs {
		byIdx[s.Index] = s
	}

	vg, ok := byIdx[9]
	if !ok {
		t.Fatalf("missing VG (p[9]) in Tier 2 specs")
	}
	if vg.Prior != vgPriorMult || vg.Sigma != 0.08 || vg.Min != 0.80 || vg.Max != 1.20 {
		t.Errorf("unexpected VG spec: %+v", vg)
	}
	if s := byIdx[1]; s.Prior != 1.0 || s.Sigma != 0.12 || s.Min != 0.70 || s.Max != 1.40 {
		t.Errorf("unexpected GER spec: %+v", s)
	}
	if s := byIdx[16]; s.Prior != 1.0 || s.Sigma != 0.15 || s.Min != 0.70 || s.Max != 1.35 {
		t.Errorf("unexpected KtrMultiplier spec: %+v", s)
	}
	if s := byIdx[13]; s.Prior != 1.0 || s.Sigma != 0.12 || s.Min != 0.70 || s.Max != 1.40 {
		t.Errorf("unexpected TauCGM spec: %+v", s)
	}
	if s := byIdx[0]; s.Prior != 1.0 || s.Sigma != 0.20 {
		t.Errorf("unexpected ISM anchor spec: %+v", s)
	}
	if s := byIdx[2]; s.Prior != 1.0 || s.Sigma != 0.20 {
		t.Errorf("unexpected EGP anchor spec: %+v", s)
	}
	if _, hasKm0 := byIdx[15]; hasKm0 {
		t.Errorf("Km0 (p[15]) must remain frozen outside Tier 2 specs")
	}

	// Fallback to 1.0 on non-positive / NaN priors.
	for _, bad := range []float64{0, -0.5, math.NaN(), math.Inf(1)} {
		fb := BuildTier2StructuralSpecs(bad)
		for _, s := range fb {
			if s.Index == 9 && s.Prior != 1.0 {
				t.Errorf("bad vgPriorMult=%v: expected fallback prior 1.0, got %.4f", bad, s.Prior)
			}
		}
	}

	// PreserveUntunedParams must retain forcing/structural slots untouched.
	champ := DefaultStubbingtonParams()
	champ[14] = 0.22
	champ[18] = 0.18
	champ[20] = 0.31
	champ[21] = 0.27
	champ[22] = 0.12
	champ[9] = 0.88
	preserved := PreserveUntunedParams(champ)
	if preserved[14] != 0.22 || preserved[18] != 0.18 || preserved[20] != 0.31 || preserved[21] != 0.27 || preserved[22] != 0.12 || preserved[9] != 0.88 {
		t.Errorf("PreserveUntunedParams altered untuned slots: %+v", preserved)
	}
}

func TestCheckTier2StructuralPreCommitGate(t *testing.T) {
	base := DefaultStubbingtonParams()
	if reason := CheckTier2StructuralPreCommitGate(base, 81.87, 1.1); reason != "" {
		t.Fatalf("expected neutral baseline to pass Tier 2 structural pre-commit gate, got %q", reason)
	}

	slowKtr := DefaultStubbingtonParams()
	slowKtr[16] = 0.65
	if reason := CheckTier2StructuralPreCommitGate(slowKtr, 81.87, 1.1); !strings.Contains(reason, "PeakActionMin") {
		t.Errorf("expected PeakActionMin rejection for Ktr=0.65, got %q", reason)
	}

	smallVG := DefaultStubbingtonParams()
	smallVG[9] = 0.65
	if reason := CheckTier2StructuralPreCommitGate(smallVG, 81.87, 1.1); !strings.Contains(reason, "LateHypo") {
		t.Errorf("expected LateHypo rejection for VG=0.65, got %q", reason)
	}
}

func TestPatientRelativePreCommitGates(t *testing.T) {
	// Severely insulin-resistant patient (e.g. Subject 1 phenotype).
	resistant := DefaultStubbingtonParams()
	resistant[0] = 0.25
	if reason := CheckClinicalPreCommitGate(resistant, 70.0, 2.0); reason != "" {
		t.Errorf("expected healthy resistant patient (ISM=0.25, 70kg, 2.0 U/hr) to pass Tier-1 gate, got %q", reason)
	}
	if reason := CheckTier2StructuralPreCommitGate(resistant, 70.0, 2.0); reason != "" {
		t.Errorf("expected healthy resistant patient (ISM=0.25, 70kg, 2.0 U/hr) to pass Tier-2 gate, got %q", reason)
	}

	// Highly insulin-sensitive patient (e.g. Subject 2/19 phenotype).
	sensitive := DefaultStubbingtonParams()
	sensitive[0] = 1.60
	if reason := CheckClinicalPreCommitGate(sensitive, 65.0, 0.35); reason != "" {
		t.Errorf("expected healthy sensitive patient (ISM=1.60, 65kg, 0.35 U/hr) to pass Tier-1 gate, got %q", reason)
	}
	if reason := CheckTier2StructuralPreCommitGate(sensitive, 65.0, 0.35); reason != "" {
		t.Errorf("expected healthy sensitive patient (ISM=1.60, 65kg, 0.35 U/hr) to pass Tier-2 gate, got %q", reason)
	}

	// Verify ISM floor allows 0.15 and centers around custom ismPrior.
	t1 := BuildTier1MetabolicSpecsWithISMPrior(0.42)
	if t1[0].Min != 0.15 || math.Abs(t1[0].Prior-0.42) > 1e-9 {
		t.Errorf("unexpected Tier-1 TDI-prior ISM spec: %+v", t1[0])
	}
	t2 := BuildTier2StructuralSpecsWithISMPrior(0.95, 0.42)
	if t2[0].Min != 0.15 || math.Abs(t2[0].Prior-0.42) > 1e-9 {
		t.Errorf("unexpected Tier-2 TDI-prior ISM spec: %+v", t2[0])
	}
}
