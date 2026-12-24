package stubbington

import (
	"math"
	"testing"

	"betadaemon/core/solver"
)

func TestPodAgeEfficacyFactor(t *testing.T) {
	cases := []struct {
		name string
		age  float64
		want float64
	}{
		{"negative unknown is neutral", -1.0, 1.00},
		{"zero unknown is neutral", 0.0, 1.00},
		{"day 1 (12h)", 12.0, 1.20},
		{"day 2 (36h)", 36.0, 1.20},
		{"taper start (40h)", 40.0, 1.20},
		{"mid-taper (56h)", 56.0, 1.025},
		{"day 3 (72h)", 72.0, 0.85},
		{"day 4+ clamped (96h)", 96.0, 0.85},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := PodAgeEfficacyFactor(tc.age)
			if math.Abs(got-tc.want) > 1e-9 {
				t.Errorf("PodAgeEfficacyFactor(%.1f) = %.4f, want %.4f", tc.age, got, tc.want)
			}
		})
	}
}

func TestPodAgeEfficacyBolusDropAndNoSubQDoubleCount(t *testing.T) {
	runBolusDrop := func(siteAge float64) (drop float64, dT1, dT4 float64) {
		m := NewStubbingtonModel(83.91, 110.0, 1.1, 360.0)
		if !m.Disposal.EnableSiteAgeEfficacy {
			t.Fatalf("expected default EnableSiteAgeEfficacy = true")
		}
		if m.Insulin.EnableSiteAgePenalty {
			t.Fatalf("expected legacy EnableSiteAgePenalty = false (no double-counting)")
		}
		m.SiteAgeHours = siteAge
		m.InjectBG(220.0)
		m.AddInsulin(4.0)

		d0 := m.Equations(0, m.GetStateVector())
		dT1, dT4 = d0[StateT1], d0[StateT4]

		minBG := m.GetBG()
		for step := 0; step < 300; step++ {
			next := solver.Integrate(float64(step), m.GetStateVector(), 1.0, m.Equations)
			m.SetStateVector(next)
			if g := m.GetBG(); g < minBG {
				minBG = g
			}
		}
		return 220.0 - minBG, dT1, dT4
	}

	dropDay1, t1Day1, t4Day1 := runBolusDrop(12.0)
	dropDay2, _, _ := runBolusDrop(36.0)
	dropUnknown, t1Unknown, t4Unknown := runBolusDrop(0.0)
	dropDay3, t1Day3, t4Day3 := runBolusDrop(72.0)

	// Day 1/2 (1.20x) > unknown (1.00x) > Day 3+ (0.85x)
	if !(dropDay1 > dropUnknown && dropUnknown > dropDay3) {
		t.Fatalf("expected drop order Day1 (%.1f) > Unknown (%.1f) > Day3+ (%.1f)",
			dropDay1, dropUnknown, dropDay3)
	}
	// Day 1 (12h) and Day 2 (36h) stay on the flat 1.20x plateau.
	if math.Abs(dropDay1-dropDay2) > 1.5 {
		t.Errorf("expected similar drop at 12h (%.1f) and 36h (%.1f)", dropDay1, dropDay2)
	}
	// Zero SubQ depot double-counting: T1/T4 derivatives identical across site ages.
	if math.Abs(t1Day1-t1Unknown) > 1e-12 || math.Abs(t1Day3-t1Unknown) > 1e-12 {
		t.Errorf("StateT1 derivative varied with site age: day1=%.9f unk=%.9f day3=%.9f", t1Day1, t1Unknown, t1Day3)
	}
	if math.Abs(t4Day1-t4Unknown) > 1e-12 || math.Abs(t4Day3-t4Unknown) > 1e-12 {
		t.Errorf("StateT4 derivative varied with site age: day1=%.9f unk=%.9f day3=%.9f", t4Day1, t4Unknown, t4Day3)
	}
}

func TestUidAdiposeModulatedByRandleAndPodAge(t *testing.T) {
	evalAdipose := func(ffa, siteAge, xVal float64, miir bool) float64 {
		m := NewStubbingtonModel(83.91, 110.0, 1.1, 360.0)
		m.Disposal.EnableMIIR = miir
		m.State[StateX] = xVal
		m.State[StateXs] = 0
		m.State[StateRup] = 1.0
		ctx := &StepContext{
			BW:            m.Params.BW,
			WallClockHour: -1,
			SiteAgeHours:  siteAge,
		}
		insOut := InsulinOutput{I: m.Params.Ipb, Id: m.Params.Ipb}
		Gp := 110.0 * m.Params.VG
		Gt := 150.0
		out, _ := m.Disposal.ComputeDerivatives(m.State, ctx, insOut, Gp, Gt, m.Params.Gpb, m.Params.VG, m.DisposalIpb, 0, 0, ffa)
		return out.UidAdipose
	}

	// Basal (X=0): FFA and pod age must leave basal VmAdipose uptake untouched.
	basalRef := evalAdipose(450.0, 0.0, 0.0, true)
	basalHighFFA := evalAdipose(900.0, 0.0, 0.0, true)
	basalAged := evalAdipose(900.0, 72.0, 0.0, true)
	if math.Abs(basalHighFFA-basalRef) > 1e-12 || math.Abs(basalAged-basalRef) > 1e-12 {
		t.Fatalf("basal UidAdipose (X=0) should be invariant: ref=%.9f highFFA=%.9f aged=%.9f", basalRef, basalHighFFA, basalAged)
	}

	// Insulin-dependent adipose increment at elevated X=50.0:
	const xVal = 50.0
	incFasting := evalAdipose(450.0, 0.0, xVal, true) - basalRef
	incHighFFA := evalAdipose(900.0, 0.0, xVal, true) - basalRef
	incHighFFANoMIIR := evalAdipose(900.0, 0.0, xVal, false) - basalRef

	// At FFA=900 (excess=450), Hill-2 RandleBrakeFactor = 1 - 0.50*(450^2/(450^2+360^2)).
	wantRandle900 := RandleBrakeFactor(900.0)
	if math.Abs(incHighFFANoMIIR-incFasting) > 1e-12 {
		t.Fatalf("MIIR disabled must match fasting adipose increment: got %.9f want %.9f", incHighFFANoMIIR, incFasting)
	}
	if math.Abs(incHighFFA-wantRandle900*incFasting) > 1e-9 {
		t.Fatalf("expected randleBrake=%.6f on UidAdipose at FFA=900: got %.9f want %.9f", wantRandle900, incHighFFA, wantRandle900*incFasting)
	}

	// Pod-age efficacy on insulin-dependent UidAdipose: 24h=1.20x, 0h=1.00x, 72h=0.85x.
	incFresh := evalAdipose(450.0, 24.0, xVal, true) - basalRef
	incAged := evalAdipose(450.0, 72.0, xVal, true) - basalRef
	if math.Abs(incFresh-1.20*incFasting) > 1e-9 {
		t.Fatalf("expected fresh pod (24h) 1.20x on UidAdipose: got %.9f want %.9f", incFresh, 1.20*incFasting)
	}
	if math.Abs(incAged-0.85*incFasting) > 1e-9 {
		t.Fatalf("expected aged pod (72h) 0.85x on UidAdipose: got %.9f want %.9f", incAged, 0.85*incFasting)
	}

	// Combined: FFA=900 * aged 72h (0.85x).
	incCombined := evalAdipose(900.0, 72.0, xVal, true) - basalRef
	if math.Abs(incCombined-(wantRandle900*0.85)*incFasting) > 1e-9 {
		t.Fatalf("expected combined %.6f on UidAdipose: got %.9f want %.9f", wantRandle900*0.85, incCombined, (wantRandle900*0.85)*incFasting)
	}
}

func TestRandleBrakeFactorCurve(t *testing.T) {
	cases := []struct {
		ffa  float64
		want float64
	}{
		{300.0, 1.0},
		{450.0, 1.0},
		{600.0, 1.0 - 0.50*(150.0*150.0)/(150.0*150.0+360.0*360.0)},
		{700.0, 1.0 - 0.50*(250.0*250.0)/(250.0*250.0+360.0*360.0)},
		{800.0, 1.0 - 0.50*(350.0*350.0)/(350.0*350.0+360.0*360.0)},
		{1000.0, 1.0 - 0.50*(550.0*550.0)/(550.0*550.0+360.0*360.0)},
	}
	prev := 1.0
	for _, tc := range cases {
		got := RandleBrakeFactor(tc.ffa)
		if math.Abs(got-tc.want) > 1e-12 {
			t.Errorf("RandleBrakeFactor(%.0f) = %.9f, want %.9f", tc.ffa, got, tc.want)
		}
		if got > prev+1e-12 {
			t.Errorf("RandleBrakeFactor non-monotonic at %.0f: %.9f > %.9f", tc.ffa, got, prev)
		}
		prev = got
	}
	if got := RandleBrakeFactor(600.0); got < 0.92 || got > 0.93 {
		t.Errorf("expected ~0.926 at FFA=600, got %.6f", got)
	}
	if got := RandleBrakeFactor(800.0); got < 0.75 || got > 0.76 {
		t.Errorf("expected ~0.757 at FFA=800, got %.6f", got)
	}
	if got := RandleBrakeFactor(1000.0); got < 0.64 || got > 0.66 {
		t.Errorf("expected ~0.650 at FFA=1000, got %.6f", got)
	}
	if got := RandleBrakeFactor(1e9); math.Abs(got-0.50) > 1e-6 {
		t.Errorf("expected asymptote 0.50, got %.9f", got)
	}
}
