package stubbington

import (
	"math"
	"testing"

	"betadaemon/core/solver"
)

func TestExtendedWaveManualModePreservesIOBAndAvoidsMITLCliff(t *testing.T) {
	m := NewStubbingtonModel(81.87, 150.0, 1.12, 360.0)
	m.EnableAutoBasal = false
	m.SetAutoBasalConfig(1.12, 6.0, 110.0)
	m.Gut.FatBrakeScale = 1.25
	m.AddMealWithViscosity(132.0, 6.0, 33.0, 45.0, 6.0, 55.0, 0.60, "llm_name_only")
	m.AddInsulin(4.0) // realistic meal pre-bolus so IOB starts positive

	const extUHr = 9.65 / 2.0 // 9.65U / 120m = 4.825 U/h
	scr := solver.NewScratchBuffer(NumStates)

	var minIOBDuring, iobEndWave, iobAfter10m float64
	var minK1MultDuring, k1MultEndWave, k1MultAfter10m float64
	var gtEndWave, gtAfter10m float64
	minIOBDuring = math.Inf(1)
	minK1MultDuring = math.Inf(1)

	for min := 0; min < 150; min++ {
		if min < 120 {
			m.AddInsulin(extUHr / 60.0)
		}
		iob := m.ComputeIOB()
		d := m.GetDiagnostics()
		k1Mult := 1.0
		if m.EnableMITL && d.Ra > 0.5 {
			k1Mult = 1.0 - MITLTransportLimit(d.Ra, m.State[StateCapillaryPerf])
		}
		if min >= 15 && min < 120 {
			if iob < minIOBDuring {
				minIOBDuring = iob
			}
			if k1Mult < minK1MultDuring {
				minK1MultDuring = k1Mult
			}
		}
		if min == 119 {
			iobEndWave = iob
			k1MultEndWave = k1Mult
			gtEndWave = m.State[StateGt]
		}
		if min == 129 {
			iobAfter10m = iob
			k1MultAfter10m = k1Mult
			gtAfter10m = m.State[StateGt]
		}
		next := solver.IntegrateFast(0.0, m.GetStateVector(), 1.0, m.EquationsInto, scr)
		m.SetStateVector(next)
	}

	if minIOBDuring <= 3.0 {
		t.Fatalf("extended wave in Manual Mode collapsed IOB to %.2fU (want > 3.0U)", minIOBDuring)
	}
	if minK1MultDuring < 0.70 {
		t.Fatalf("extended wave falsely choked MITL: min k1/K1 = %.3f (want >= 0.70)", minK1MultDuring)
	}
	if math.Abs(iobAfter10m-iobEndWave) > 1.5 {
		t.Fatalf("discontinuous IOB jump after wave ended: end=%.2fU -> +10m=%.2fU", iobEndWave, iobAfter10m)
	}
	if math.Abs(k1MultAfter10m-k1MultEndWave) > 0.08 {
		t.Fatalf("discontinuous MITL k1/K1 cliff after wave ended: end=%.3f -> +10m=%.3f", k1MultEndWave, k1MultAfter10m)
	}
	if gtAfter10m-gtEndWave > 15.0 {
		t.Fatalf("discontinuous Gt surge after wave ended: end=%.1f -> +10m=%.1f", gtEndWave, gtAfter10m)
	}
}

func TestComputeIOBAnchoredToNominalBasalAcrossSimABSwings(t *testing.T) {
	m := NewStubbingtonModel(81.87, 110.0, 1.12, 360.0)
	m.SetAutoBasalConfig(1.12, 6.0, 110.0)
	m.AddInsulin(2.0)

	iobNominal := m.ComputeIOB()
	if iobNominal <= 1.5 {
		t.Fatalf("expected ~2U nominal IOB, got %.4fU", iobNominal)
	}

	m.SetBasalRate(0.0)
	iobSuspend := m.ComputeIOB()
	if math.Abs(iobSuspend-iobNominal) > 1e-9 {
		t.Fatalf("suspend (0.00 U/h) shifted anchored IOB: got %.6fU, want %.6fU", iobSuspend, iobNominal)
	}

	m.SetBasalRate(2.26)
	iobSurge := m.ComputeIOB()
	if math.Abs(iobSurge-iobNominal) > 1e-9 {
		t.Fatalf("high basal (2.26 U/h) shifted anchored IOB: got %.6fU, want %.6fU", iobSurge, iobNominal)
	}
}
