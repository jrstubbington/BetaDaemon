package stubbington

import (
	"math"
	"testing"

	"betadaemon/core/solver"
)

func TestBandwidthS3FastingEquilibriumDefaultAndCustomVG(t *testing.T) {
	neutral := []float64{1.0, 1.0, 1.0, 1.0, 1.0, 1.0, 1.0, 1.0, 1.5, 1.0}
	for _, tc := range []struct {
		name string
		vg   float64
	}{
		{"default_1.424", DefaultVG},
		{"custom_1.35", 1.35},
		{"custom_1.70", 1.70},
		{"custom_1.88", 1.88},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := NewStubbingtonModel(81.87, 110.0, 1.1, 360.0)
			p := append([]float64(nil), neutral...)
			p[9] = tc.vg / DefaultVG
			m.ApplyTuning(p)
			if math.Abs(m.Params.VG-tc.vg) > 1e-9 {
				t.Fatalf("VG = %.9f, want %.9f", m.Params.VG, tc.vg)
			}
			if got, want := m.Params.K1*m.Params.VG, 0.065*1.88*DefaultK12Mult; math.Abs(got-want) > 1e-9 {
				t.Fatalf("K1*VG = %.9f, want %.9f", got, want)
			}
			d := m.Equations(0, m.GetStateVector())
			if math.Abs(d[StateGp]) > 1e-3 {
				t.Fatalf("dGp/dt = %.6f exceeds 1e-3", d[StateGp])
			}
			if math.Abs(d[StateTLymph]) > 1e-3 {
				t.Fatalf("dTLymph/dt = %.6f exceeds 1e-3", d[StateTLymph])
			}
			if math.Abs(m.ComputeIOB()) > 1e-3 {
				t.Fatalf("IOB = %.6f exceeds 1e-3", m.ComputeIOB())
			}
		})
	}
}

func TestBandwidthS3LoweredKm0DisposalRatio(t *testing.T) {
	m := NewStubbingtonModel(83.91, 110.0, 1.1, 360.0)
	m.State[StateX] = 100.0
	m.State[StateXs] = 100.0
	m.State[StatePlasmaFFA] = 300.0
	m.SiteAgeHours = 0
	m.Disposal.EnableCircadianInsulinSens = false
	m.Disposal.EnableEndoFFAPriming = false
	m.ClearWakeTime()

	ctx := &StepContext{BW: m.Params.BW, WallClockHour: 12.0}
	ins := InsulinOutput{I: m.Params.Ipb + 100.0}
	gtOf := func(bg float64) float64 {
		return bg * m.Params.VG * (m.Params.K1 / m.Params.K2)
	}
	evalUid := func(bg float64) (muscleIns, adiposeIns float64) {
		gt := gtOf(bg)
		gp := bg * m.Params.VG
		out, _ := m.Disposal.ComputeDerivatives(m.State, ctx, ins, gp, gt, m.Params.Gpb, m.Params.VG, m.DisposalIpb, 0, 0, 300.0)
		muscleBasal := m.Disposal.VmMuscle * gt / (150.0 + gt)
		adipBasal := m.Disposal.VmAdipose * gt / (m.Disposal.KmAdipose + gt)
		return out.UidMuscle - muscleBasal, out.UidAdipose - adipBasal
	}

	gt70, gt110, gt180 := gtOf(70.0), gtOf(110.0), gtOf(180.0)
	m70, a70 := evalUid(70.0)
	m180, a180 := evalUid(180.0)
	gotRatioMuscle := m70 / m180
	unscaledRatioMuscle := (gt70 / (m.Disposal.KmMuscle + gt70)) / (gt180 / (m.Disposal.KmMuscle + gt180))
	if gotRatioMuscle <= unscaledRatioMuscle {
		t.Fatalf("muscle Uid(70)/Uid(180) = %.4f, want > unscaled %.4f", gotRatioMuscle, unscaledRatioMuscle)
	}

	// Adipose Km scaling matched at BG=110: verify Uid(70)/Uid(180) steepened vs unscaled.
	effKmAdip := m.Disposal.KmAdipose * KmAdiposeScale
	adipMatch := (effKmAdip + kmMuscleRefGt110) / (m.Disposal.KmAdipose + kmMuscleRefGt110)
	if math.Abs(adipMatch*gt110/(effKmAdip+gt110)-gt110/(m.Disposal.KmAdipose+gt110)) > 1e-12 {
		t.Fatalf("adipose matching broken at BG=110")
	}
	gotRatioAdip := a70 / a180
	unscaledRatioAdip := (gt70 / (m.Disposal.KmAdipose + gt70)) / (gt180 / (m.Disposal.KmAdipose + gt180))
	if gotRatioAdip <= unscaledRatioAdip {
		t.Fatalf("adipose Uid(70)/Uid(180) = %.4f, want > unscaled %.4f", gotRatioAdip, unscaledRatioAdip)
	}
}

func TestBandwidthS3ReducedLargeBolusDamping(t *testing.T) {
	if CapillarySatKmU != 16.0 || CapillarySatKmPmol != 96000.0 {
		t.Fatalf("CapillarySatKmU=%.1f Pmol=%.1f, want 16.0/96000.0", CapillarySatKmU, CapillarySatKmPmol)
	}
	if math.Abs(DualPathwaySlowFrac-0.06) > 1e-12 || math.Abs(DualPathwayFastFrac-0.94) > 1e-12 {
		t.Fatalf("dual pathway fracs = (%.2f, %.2f), want (0.94, 0.06)", DualPathwayFastFrac, DualPathwaySlowFrac)
	}
	if math.Abs(DeepDepotMaxFrac-0.125) > 1e-12 || math.Abs(DeepDepotSpanPmol-84000.0) > 1e-12 {
		t.Fatalf("deep depot params = (span=%.0f, max=%.3f), want (84000, 0.125)", DeepDepotSpanPmol, DeepDepotMaxFrac)
	}

	// At 12U in T5, capSat = 1 / (1 + 12/16) = 16/28 ≈ 0.5714 (vs 1/(1+12/10) ≈ 0.4545 before).
	m := NewStubbingtonModel(81.87, 110.0, 1.1, 360.0)
	m.Insulin.Kdeg = 0.0
	for _, idx := range []int{StateT1, StateT2, StateT3, StateT4, StateT5, StateTLymph, StateNia} {
		m.State[idx] = 0.0
	}
	m.State[StateT5] = 12.0 * 6000.0
	ctx := &StepContext{BW: m.Params.BW}
	_, d := m.Insulin.ComputeDerivatives(m.State, ctx, 0.0)
	gotRate := -d[StateT5] / m.State[StateT5]
	wantRate := m.Insulin.BaseKtr * (1.0 / (1.0 + 12.0/16.0))
	if math.Abs(gotRate-wantRate) > 1e-9 {
		t.Fatalf("12U T5 exit rate = %.8f, want %.8f", gotRate, wantRate)
	}

	// Under a 14U depot total, incoming hexamer deepFraction must cap at exactly 0.125 (not 0.25).
	m.State[StateT5] = 14.0 * 6000.0
	m.State[StateT1] = 0.0
	m.State[StateTLymph] = 0.0
	const bolusPmolPerMin = 6000.0
	_, d2 := m.Insulin.ComputeDerivatives(m.State, ctx, bolusPmolPerMin)
	hexRate := bolusPmolPerMin * (1.0 - m.Insulin.monomerFraction())
	wantTLymphIn := hexRate * DeepDepotMaxFrac
	if math.Abs(d2[StateTLymph]-wantTLymphIn) > 1e-6 {
		t.Fatalf("dTLymph/dt = %.6f, want %.6f (max deepFrac=0.125)", d2[StateTLymph], wantTLymphIn)
	}
}

func TestBandwidthS3EighteenHourCarbMassConservation(t *testing.T) {
	cases := []struct {
		name                             string
		carbs, sugar, fat, protein, visc float64
	}{
		{"mixed_100C_30S_40F_30P", 100.0, 30.0, 40.0, 30.0, 0.55},
		{"liquid_100C_50S_0F_0P", 100.0, 50.0, 0.0, 0.0, 0.12},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			m := NewStubbingtonModel(81.87, 110.0, 1.1, 360.0)
			m.SetWallClockHour(12.0)
			m.AddMealWithViscosity(tc.carbs, tc.sugar, tc.fat, tc.protein, 0.0, 65.0, tc.visc, "test")

			scr := solver.NewScratchBuffer(NumStates)
			ctx := &StepContext{BW: m.Params.BW, WallClockHour: 12.0}
			absorbedG := 0.0
			for min := 0; min < 18*60; min++ {
				out, _ := m.Gut.ComputeDerivatives(m.State, ctx, m.Params.Ipb, m.GetBG())
				absorbedG += out.Ra * m.Params.BW / 1000.0
				next := solver.IntegrateFast(0, m.State, 1.0, m.EquationsInto, scr)
				copy(m.State, next)
				m.AdvanceForcingClocks(1.0)
			}
			sv := m.State
			remMg := sv[StateQsto1Carb] + sv[StateQsto1_Antrum] + sv[StateQsto_LipidBound] +
				sv[StateQsto2Carb] + sv[StateQstoLiqCarb] + sv[StateQstoLiq2Carb] + sv[StateQgutCarb]
			// Account for F = 0.90 bioavailability: total = absorbedG + 0.90 * remG.
			totalG := absorbedG + m.Gut.F*(remMg/1000.0)
			wantG := m.Gut.F * tc.carbs
			if math.Abs(totalG-wantG) > 0.25 {
				t.Fatalf("18h carb mass balance = %.4fg (absorbed=%.4fg, rem=%.4fg), want %.4fg",
					totalG, absorbedG, remMg/1000.0, wantG)
			}
		})
	}
}

func TestH2C3Hep84K12ExchangeCoupling(t *testing.T) {
	m := NewStubbingtonModel(81.87, 110.0, 1.1, 360.0)
	if math.Abs(DefaultVG-1.424) > 1e-12 {
		t.Fatalf("DefaultVG = %.6f, want 1.424", DefaultVG)
	}
	wantRatio := (0.065 * 1.88 / DefaultVG) / 0.079
	if gotRatio := m.Params.K1 / m.Params.K2; math.Abs(gotRatio-wantRatio) > 1e-9 {
		t.Fatalf("K1/K2 = %.9f, want %.9f (ratio must stay invariant under K12 co-scaling)", gotRatio, wantRatio)
	}
	if math.Abs(m.Params.K2-0.079*DefaultK12Mult) > 1e-12 {
		t.Fatalf("K2 = %.9f, want %.9f", m.Params.K2, 0.079*DefaultK12Mult)
	}

	neutral := []float64{1.0, 1.0, 1.0, 1.0, 1.0, 1.0, 1.0, 1.0, 1.5, 1.60 / DefaultVG}
	m.ApplyTuning(neutral)
	if got, want := m.Params.K1*m.Params.VG, DefaultK1*DefaultVG; math.Abs(got-want) > 1e-9 {
		t.Fatalf("ApplyTuning custom VG K1*VG = %.9f, want %.9f", got, want)
	}
	d := m.Equations(0, m.GetStateVector())
	if math.Abs(d[StateGp]) > 1e-3 || math.Abs(m.ComputeIOB()) > 1e-3 {
		t.Fatalf("ApplyTuning custom VG equilibrium drift: dGp=%.6f IOB=%.6f", d[StateGp], m.ComputeIOB())
	}
}

func TestH2C3Hep84HepaticSensAttenuation(t *testing.T) {
	m := NewStubbingtonModel(81.87, 110.0, 1.1, 360.0)
	if math.Abs(m.Liver.KGlycInsulin-0.02*DefaultHepSens) > 1e-12 {
		t.Fatalf("KGlycInsulin = %.9f, want %.9f", m.Liver.KGlycInsulin, 0.02*DefaultHepSens)
	}
	if math.Abs(m.Liver.KGNGInsulin-0.001*DefaultHepSens) > 1e-12 {
		t.Fatalf("KGNGInsulin = %.9f, want %.9f", m.Liver.KGNGInsulin, 0.001*DefaultHepSens)
	}
	if math.Abs(m.Liver.KNHGUInsulin-DefaultHepSens) > 1e-12 {
		t.Fatalf("KNHGUInsulin = %.9f, want %.9f", m.Liver.KNHGUInsulin, DefaultHepSens)
	}

	// Exact fasting equilibrium invariant at I == Id == Ipb.
	d := m.Equations(0, m.GetStateVector())
	if math.Abs(d[StateGp]) > 1e-3 || math.Abs(d[StateTLymph]) > 1e-3 || math.Abs(m.ComputeIOB()) > 1e-3 {
		t.Fatalf("fasting equilibrium drift: dGp=%.6f dTLymph=%.6f IOB=%.6f", d[StateGp], d[StateTLymph], m.ComputeIOB())
	}

	// Under elevated insulin (I = Id = Ipb + 120 pmol/L), hepSens = 0.84 produces
	// less EGP glycogenolysis suppression (higher EGP) than hepSens = 1.00.
	ctx := &StepContext{BW: m.Params.BW, WallClockHour: 12.0}
	ins := InsulinOutput{I: m.Liver.Ipb + 120.0, Id: m.Liver.Ipb + 120.0}
	out84, _ := m.Liver.ComputeDerivatives(m.State, ctx, ins, EndocrineOutput{}, GutOutput{}, m.State[StateGp], m.State[StateGt], 0, 0, 0)
	mRef := m.Clone().(*StubbingtonModel)
	mRef.Liver.KGlycInsulin = 0.02
	mRef.Liver.KGNGInsulin = 0.001
	mRef.Liver.KNHGUInsulin = 1.0
	out100, _ := mRef.Liver.ComputeDerivatives(mRef.State, ctx, ins, EndocrineOutput{}, GutOutput{}, mRef.State[StateGp], mRef.State[StateGt], 0, 0, 0)
	if out84.EGP <= out100.EGP {
		t.Fatalf("expected attenuated hepSens=%.2f to yield higher post-bolus EGP than 1.00: %.6f <= %.6f",
			DefaultHepSens, out84.EGP, out100.EGP)
	}
}
