package stubbington

import (
	"math"
	"testing"

	"betadaemon/core/solver"
)

func TestST6SlowTailClampProfileAndEquilibrium(t *testing.T) {
	// 1. Default wiring and exact analytical fasting equilibrium.
	mDef := NewStubbingtonModel(81.87, 110.0, 1.1, 360.0)
	if math.Abs(mDef.Params.P2U_slow-DefaultP2USlow) > 1e-12 || math.Abs(mDef.Disposal.P2U_slow-DefaultP2USlow) > 1e-12 {
		t.Fatalf("P2U_slow mismatch: params=%.6f disposal=%.6f want=%.6f", mDef.Params.P2U_slow, mDef.Disposal.P2U_slow, DefaultP2USlow)
	}
	if math.Abs(mDef.Params.FracSlow-DefaultFracSlow) > 1e-12 || math.Abs(mDef.Disposal.FracSlow-DefaultFracSlow) > 1e-12 {
		t.Fatalf("FracSlow mismatch: params=%.6f disposal=%.6f want=%.6f", mDef.Params.FracSlow, mDef.Disposal.FracSlow, DefaultFracSlow)
	}
	if math.Abs(mDef.State[StateXs]) > 1e-12 {
		t.Fatalf("initial StateXs = %.6e, want 0", mDef.State[StateXs])
	}
	d0 := mDef.Equations(0, mDef.State)
	if math.Abs(d0[StateGp]) > 1e-6 || math.Abs(mDef.ComputeIOB()) > 1e-6 {
		t.Fatalf("fasting equilibrium drift: dGp=%.6e IOB=%.6e", d0[StateGp], mDef.ComputeIOB())
	}

	// 2. 1U euglycemic clamp over 1080m: verify PeakAction ~57-58m, t95 ~224.8m,
	//    and strictly greater late (180-360m) tail disposal than FracSlow=0.
	runClamp := func(fracSlow float64) (tPeak int, t95 float64, lateAUC float64, maxXs float64) {
		m := NewStubbingtonModel(81.87, 110.0, 1.1, 360.0)
		m.Params.FracSlow = fracSlow
		m.Disposal.FracSlow = fracSlow
		gpClamp := m.State[StateGp]
		gtClamp := m.State[StateGt]

		baseUid := m.GetDiagnostics().Uid

		m.AddInsulin(1.0)
		const totalMin = 1080
		deltaUid := make([]float64, totalMin+1)
		cumAUC := make([]float64, totalMin+1)
		peakVal := -1.0
		sc := solver.NewScratchBuffer(NumStates)

		for min := 1; min <= totalMin; min++ {
			next := solver.IntegrateFast(float64(min-1), m.State, 1.0, m.EquationsInto, sc)
			copy(m.State, next)
			m.State[StateGp] = gpClamp
			m.State[StateGt] = gtClamp
			if m.State[StateXs] > maxXs {
				maxXs = m.State[StateXs]
			}
			du := m.GetDiagnostics().Uid - baseUid
			if du < 0 {
				du = 0
			}
			deltaUid[min] = du
			if du > peakVal {
				peakVal = du
				tPeak = min
			}
			cumAUC[min] = cumAUC[min-1] + 0.5*(deltaUid[min-1]+du)
			if min > 180 && min <= 360 {
				lateAUC += 0.5 * (deltaUid[min-1] + du)
			}
		}

		totalAUC := cumAUC[totalMin]
		target := 0.95 * totalAUC
		for min := 1; min <= totalMin; min++ {
			if cumAUC[min] >= target {
				prev := cumAUC[min-1]
				if cumAUC[min] > prev {
					t95 = float64(min-1) + (target-prev)/(cumAUC[min]-prev)
				} else {
					t95 = float64(min)
				}
				break
			}
		}
		return tPeak, t95, lateAUC, maxXs
	}

	tPeakST6, t95ST6, lateST6, maxXs := runClamp(DefaultFracSlow)
	tPeakFast, t95Fast, lateFast, _ := runClamp(0.0)
	t.Logf("ST6 1U clamp: tPeak=%dm t95=%.1fm lateAUC(180-360m)=%.4f maxXs=%.4f", tPeakST6, t95ST6, lateST6, maxXs)
	t.Logf("Fast-only 1U clamp: tPeak=%dm t95=%.1fm lateAUC(180-360m)=%.4f", tPeakFast, t95Fast, lateFast)

	if maxXs <= 0 {
		t.Fatalf("expected positive StateXs during 1U clamp, got %.6f", maxXs)
	}
	if tPeakST6 < 55 || tPeakST6 > 59 {
		t.Errorf("ST6 tPeak = %dm, want in [55, 59]m", tPeakST6)
	}
	if t95ST6 < 215.0 || t95ST6 > 235.0 {
		t.Errorf("ST6b t95 = %.1fm, want in [215, 235]m", t95ST6)
	}
	if lateST6 <= lateFast*1.5 {
		t.Errorf("ST6 late 180-360m AUC = %.4f, want substantially above FracSlow=0 (%.4f)", lateST6, lateFast)
	}
	if t95ST6 <= t95Fast+40.0 {
		t.Errorf("ST6 t95 (%.1fm) should extend well beyond FracSlow=0 (%.1fm)", t95ST6, t95Fast)
	}
}
