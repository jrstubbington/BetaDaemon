package stubbington

import (
	"math"
	"testing"
)

func TestEndoFFAFastingEquilibriumInvariance(t *testing.T) {
	m := NewStubbingtonModel(81.87, 110.0, 1.1, 360.0)
	if !m.Disposal.EnableEndoFFAPriming {
		t.Fatalf("expected default EnableEndoFFAPriming = true")
	}
	if m.State[StateEndoFFA] != 1.0 {
		t.Fatalf("expected fasting StateEndoFFA = 1.0, got %.6f", m.State[StateEndoFFA])
	}

	d0 := m.Equations(0, m.GetStateVector())
	if d0[StateEndoFFA] != 0.0 {
		t.Fatalf("expected d(StateEndoFFA)/dt == 0 at fasting steady state, got %.12f", d0[StateEndoFFA])
	}
	mOff := m.Clone().(*StubbingtonModel)
	mOff.Disposal.EnableEndoFFAPriming = false
	dOff := mOff.Equations(0, mOff.GetStateVector())
	if d0[StateGp] != dOff[StateGp] {
		t.Fatalf("expected fasting dGp/dt identical with EnableEndoFFAPriming on/off: on=%.12f off=%.12f", d0[StateGp], dOff[StateGp])
	}
	if math.Abs(d0[StateGp]) >= 1e-3 {
		t.Fatalf("expected |dGp/dt| < 1e-3 at fasting steady state, got %.9f", d0[StateGp])
	}

	// Verify 6h fasting BG drift matches priming-off identically and StateEndoFFA remains 1.0.
	stepModel(m, 360)
	stepModel(mOff, 360)
	if math.Abs(m.GetBG()-mOff.GetBG()) >= 1e-6 {
		t.Fatalf("6h fasting BG differed with EnableEndoFFAPriming on/off: on=%.6f off=%.6f", m.GetBG(), mOff.GetBG())
	}
	if math.Abs(m.GetBG()-110.0) >= 4.0 {
		t.Fatalf("6h fasting BG drifted to %.3f mg/dL, want |BG - 110| < 4.0", m.GetBG())
	}
	if math.Abs(m.State[StateEndoFFA]-1.0) > 1e-6 {
		t.Fatalf("6h fasting StateEndoFFA drifted to %.9f, want 1.0", m.State[StateEndoFFA])
	}
}

func TestEndoFFAMonotonicSuppressionAndSlowRecovery(t *testing.T) {
	// 1. Sustained elevated I > Ipb drives monotonic suppression toward 0.
	m := NewStubbingtonModel(81.87, 110.0, 1.1, 360.0)
	m.SetDawnAndFOTF(0, 0)
	m.InjectBG(160.0)
	const elevI = 180.0 // pmol/L well above basal (~60 pmol/L)

	prev := m.State[StateEndoFFA]
	for min := 0; min < 120; min++ {
		m.State[StateIp] = elevI * m.Insulin.VI
		stepModel(m, 1)
		cur := m.State[StateEndoFFA]
		if cur < 0.0 || cur > 1.0 {
			t.Fatalf("minute %d: StateEndoFFA out of [0,1]: %.6f", min+1, cur)
		}
		if cur > prev+1e-9 {
			t.Fatalf("minute %d: StateEndoFFA rose unexpectedly under elevated I: prev=%.6f cur=%.6f", min+1, prev, cur)
		}
		prev = cur
	}
	// After tauDown=120m at high I (supp ~ 0.94), StateEndoFFA should have fallen substantially.
	if prev >= 0.50 || prev <= 0.25 {
		t.Fatalf("after 120m sustained high I: StateEndoFFA = %.4f, want in (0.25, 0.50)", prev)
	}

	// 2. Slow recovery back toward 1.0 with tauUp = 240 min from 0.20 at fasting I == Ipb.
	mRec := NewStubbingtonModel(81.87, 110.0, 1.1, 360.0)
	mRec.SetDawnAndFOTF(0, 0)
	mRec.State[StateEndoFFA] = 0.20
	stepModel(mRec, int(EndoFFATauUpMin))
	want := 1.0 - 0.80*math.Exp(-1.0)
	got := mRec.State[StateEndoFFA]
	if math.Abs(got-want) > 1e-3 {
		t.Fatalf("after tauUp=%.0fm recovery: StateEndoFFA = %.6f, want %.6f (tol 1e-3)",
			EndoFFATauUpMin, got, want)
	}
}

func TestEndoFFASecondBolusPrimingLift(t *testing.T) {
	// Helper: run a 4.0U correction bolus from BG=220 mg/dL starting at a given StateEndoFFA.
	runCorrection := func(initEndoFFA float64) (drop, peakUid float64) {
		m := NewStubbingtonModel(81.87, 110.0, 1.1, 360.0)
		m.SetDawnAndFOTF(0, 0)
		m.State[StateEndoFFA] = initEndoFFA
		m.InjectBG(220.0)
		m.AddInsulin(4.0)

		minBG := m.GetBG()
		for min := 0; min < 240; min++ {
			stepModel(m, 1)
			if g := m.GetBG(); g < minBG {
				minBG = g
			}
			if uid := m.GetDiagnostics().Uid; uid > peakUid {
				peakUid = uid
			}
		}
		return 220.0 - minBG, peakUid
	}

	// Simulate realistic 3h priming exposure: 6.0U bolus + matching meal, step 180 min.
	mPrime := NewStubbingtonModel(81.87, 110.0, 1.1, 360.0)
	mPrime.SetDawnAndFOTF(0, 0)
	mPrime.AddMeal(60.0, 20.0, 10.0, 15.0, 3.0, 65.0)
	mPrime.AddInsulin(6.0)
	stepModel(mPrime, 180)
	primedEndoFFA := mPrime.State[StateEndoFFA]
	if primedEndoFFA >= 0.70 {
		t.Fatalf("expected StateEndoFFA < 0.70 at 3h after 6U bolus+meal, got %.4f", primedEndoFFA)
	}

	coldDrop, coldPeakUid := runCorrection(1.0)
	primedDrop, primedPeakUid := runCorrection(primedEndoFFA)

	t.Logf("primedEndoFFA(3h)=%.4f | cold: drop=%.2f mg/dL peakUid=%.4f | primed: drop=%.2f mg/dL peakUid=%.4f",
		primedEndoFFA, coldDrop, coldPeakUid, primedDrop, primedPeakUid)

	if primedDrop <= coldDrop+5.0 {
		t.Fatalf("expected measurable extra BG drop (>5 mg/dL) on primed bolus: cold=%.2f primed=%.2f", coldDrop, primedDrop)
	}
	if primedPeakUid <= coldPeakUid*1.05 {
		t.Fatalf("expected higher peak Uid (>5%%) on primed bolus: cold=%.4f primed=%.4f", coldPeakUid, primedPeakUid)
	}

	// Realistic end-to-end 2-bolus sequence vs. matched-history unprimed control
	// (identical meal/Id carryover, StateEndoFFA reset to 1.0 before the 2nd bolus).
	mSeq := NewStubbingtonModel(81.87, 110.0, 1.1, 360.0)
	mSeq.SetDawnAndFOTF(0, 0)
	mSeq.AddMeal(60.0, 20.0, 10.0, 15.0, 3.0, 65.0)
	mSeq.AddInsulin(6.0)
	stepModel(mSeq, 180)
	if mSeq.State[StateEndoFFA] >= 0.70 {
		t.Fatalf("sequence StateEndoFFA(180m) = %.4f, want < 0.70", mSeq.State[StateEndoFFA])
	}
	mSeqCold := mSeq.Clone().(*StubbingtonModel)
	mSeqCold.State[StateEndoFFA] = 1.0

	runSeq := func(m *StubbingtonModel) float64 {
		m.InjectBG(220.0)
		bgBefore := m.GetBG()
		m.AddInsulin(4.0)
		minBG := bgBefore
		for min := 0; min < 180; min++ {
			stepModel(m, 1)
			if g := m.GetBG(); g < minBG {
				minBG = g
			}
		}
		return bgBefore - minBG
	}
	seqPrimedDrop := runSeq(mSeq)
	seqUnprimedDrop := runSeq(mSeqCold)
	if seqPrimedDrop <= seqUnprimedDrop+3.0 {
		t.Fatalf("expected 2-bolus sequence primed drop (%.2f) > matched unprimed drop (%.2f) + 3.0", seqPrimedDrop, seqUnprimedDrop)
	}
}
