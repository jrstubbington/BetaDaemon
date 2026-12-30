package stubbington

import (
	"math"
	"testing"

	"betadaemon/core/solver"
)

func TestCapillarySaturationFactorAndConservedMass(t *testing.T) {
	ctx := &StepContext{BW: 81.87}

	// Verify exact Michaelis-Menten saturation on the terminal SC exit pool (T5 + T3)
	// against CapillarySatKmU = 16.0.
	for _, tc := range []struct {
		poolU    float64
		wantMult float64
	}{
		{0.0, 1.0},
		{8.0, 1.0 / 1.5},
		{16.0, 0.50},
		{32.0, 1.0 / 3.0},
	} {
		m := NewStubbingtonModel(ctx.BW, 110.0, 1.1, 360.0)
		m.Insulin.Kdeg = 0.0
		for _, idx := range []int{StateT1, StateT2, StateT3, StateT4, StateT5, StateTLymph, StateNia} {
			m.State[idx] = 0.0
		}
		if tc.poolU > 0 {
			m.State[StateT5] = tc.poolU * 6000.0
			_, derivs := m.Insulin.ComputeDerivatives(m.State, ctx, 0.0)
			gotRate := -derivs[StateT5] / m.State[StateT5]
			wantRate := m.Insulin.BaseKtr * tc.wantMult
			if math.Abs(gotRate-wantRate) > 1e-9 {
				t.Errorf("pool=%.1fU: got T5 exit rate %.8f, want %.8f (mult=%.4f)",
					tc.poolU, gotRate, wantRate, tc.wantMult)
			}
		} else {
			m.State[StateT5] = 1.0 // tiny test payload for ~1.0x limit
			_, derivs := m.Insulin.ComputeDerivatives(m.State, ctx, 0.0)
			gotRate := -derivs[StateT5] / m.State[StateT5]
			if math.Abs(gotRate-m.Insulin.BaseKtr) > 1e-5 {
				t.Errorf("pool~0U: expected rate ~%.8f, got %.8f", m.Insulin.BaseKtr, gotRate)
			}
		}
	}

	// Verify 100% SC mass conservation under a large 12U bolus (Kdeg = 0).
	m := NewStubbingtonModel(ctx.BW, 110.0, 1.1, 360.0)
	m.Insulin.Kdeg = 0.0
	for _, idx := range []int{StateT1, StateT2, StateT3, StateT4, StateT5, StateTLymph, StateNia} {
		m.State[idx] = 0.0
	}
	m.BasalRateUHr = 0.0
	m.EnableAutoBasal = false
	m.AddInsulin(12.0)
	const initialPmol = 72000.0

	scr := solver.NewScratchBuffer(NumStates)
	var absorbedPmol float64
	for min := 0; min < 720; min++ {
		out, _ := m.Insulin.ComputeDerivatives(m.State, ctx, 0.0)
		absorbedPmol += out.RaI * m.Params.BW
		next := solver.IntegrateFast(0, m.State, 1.0, m.EquationsInto, scr)
		copy(m.State, next)
	}
	remaining := m.State[StateT1] + m.State[StateT2] + m.State[StateT3] +
		m.State[StateT4] + m.State[StateT5] + m.State[StateTLymph]
	total := absorbedPmol + remaining
	if math.Abs(total-initialPmol) > 0.02*initialPmol {
		t.Errorf("SC mass balance drift: absorbed=%.1f + remaining=%.1f = %.1f (want %.1f)",
			absorbedPmol, remaining, total, initialPmol)
	}
	if remaining > 0.02*initialPmol {
		t.Errorf("expected >98%% of 12U bolus absorbed within 12h, remaining=%.1f pmol", remaining)
	}
}

func TestTwoStageErlangCascadeZeroInitialSlopeAndMeanTime(t *testing.T) {
	m := NewStubbingtonModel(81.87, 110.0, 1.1, 360.0)
	ctx := &StepContext{BW: m.Params.BW, WallClockHour: 12.0}
	state := make([]float64, NumStates)
	state[StateIpbAdapt] = m.Params.Ipb
	state[StateXReceptor] = 0.0
	state[StateX] = 0.0

	const stepInput = 100.0 // pmol/L above basal
	ins := InsulinOutput{I: m.Params.Ipb + stepInput}

	// At t=0+, upstream StateXReceptor must rise immediately while downstream StateX
	// has exact zero initial slope (S-curve onset dead-time).
	_, d0 := m.Disposal.ComputeDerivatives(state, ctx, ins, m.Params.Gpb*m.Params.VG, 100.0, m.Params.Gpb, m.Params.VG, m.Params.Ipb, 0.0, 0.0, 450.0)
	if d0[StateXReceptor] <= 0 {
		t.Fatalf("expected positive initial dXReceptor/dt, got %.6f", d0[StateXReceptor])
	}
	if math.Abs(d0[StateX]) > 1e-12 {
		t.Fatalf("expected zero initial dX/dt for 2-stage Erlang cascade, got %.12f", d0[StateX])
	}

	// Mean transit time of a step response = ∫_0^∞ (1 - X(t)/stepInput) dt = 1 / KReceptor ≈ 18.18 min.
	const dt = 0.1
	var meanTransit float64
	for i := 0; i < 4000; i++ { // 400 min
		_, d := m.Disposal.ComputeDerivatives(state, ctx, ins, m.Params.Gpb*m.Params.VG, 100.0, m.Params.Gpb, m.Params.VG, m.Params.Ipb, 0.0, 0.0, 450.0)
		state[StateXReceptor] += d[StateXReceptor] * dt
		state[StateX] += d[StateX] * dt
		meanTransit += (1.0 - state[StateX]/stepInput) * dt
	}
	wantMean := 1.0 / m.Disposal.KReceptor
	if math.Abs(meanTransit-wantMean) > 0.25 {
		t.Errorf("Erlang-2 mean transit time = %.3f min, want %.3f min (1/KReceptor)", meanTransit, wantMean)
	}
}

func TestH7BiphasicTailSteadyState(t *testing.T) {
	m := NewStubbingtonModel(81.87, 110.0, 1.1, 360.0)
	if math.Abs(m.Params.KLymph-0.010) > 1e-12 {
		t.Fatalf("expected default KLymph=0.010 (H7), got %.6f", m.Params.KLymph)
	}
	d := m.Equations(0, m.State)
	for _, idx := range []int{StateT1, StateT2, StateT3, StateT4, StateT5, StateTLymph} {
		if math.Abs(d[idx]) > 1e-6 {
			t.Errorf("non-zero basal steady-state derivative at state[%d]: %.9f", idx, d[idx])
		}
	}
	// Verify fSlow = DualPathwaySlowFrac (0.12) routing directly from T3 exit into TLymph.
	m.Insulin.Kdeg = 0.0
	for _, idx := range []int{StateT1, StateT2, StateT3, StateT4, StateT5, StateTLymph, StateNia} {
		m.State[idx] = 0.0
	}
	m.State[StateT3] = 6000.0
	ctx := &StepContext{BW: m.Params.BW}
	_, dPulse := m.Insulin.ComputeDerivatives(m.State, ctx, 0.0)
	exitT3 := -dPulse[StateT3]
	if exitT3 <= 0 || math.Abs(dPulse[StateTLymph]/exitT3-DualPathwaySlowFrac) > 1e-9 {
		t.Fatalf("expected fSlow=%.2f into StateTLymph, got %.9f (dTLymph=%.6f exitT3=%.6f)", DualPathwaySlowFrac, dPulse[StateTLymph]/exitT3, dPulse[StateTLymph], exitT3)
	}
}

func TestEntryPoolDepotVolumeSlowdown(t *testing.T) {
	// 1. Fasting equilibrium remains exact with entry pool (T1+T4) well below threshold.
	mEq := NewStubbingtonModel(81.87, 110.0, 1.1, 360.0)
	d0 := mEq.Equations(0, mEq.GetStateVector())
	if math.Abs(d0[StateGp]) > 1e-3 || math.Abs(mEq.ComputeIOB()) > 1e-3 {
		t.Fatalf("fasting equilibrium drift: dGp=%.6f IOB=%.6f", d0[StateGp], mEq.ComputeIOB())
	}
	if entryU := (mEq.State[StateT1] + mEq.State[StateT4]) / 6000.0; entryU >= EntryPoolDepotThreshU {
		t.Fatalf("fasting entry pool = %.3fU, expected < %.1fU", entryU, EntryPoolDepotThreshU)
	}

	runClamp := func(bolusFn func(m *StubbingtonModel, tMin int)) (pkMin int, maxEntryU float64) {
		m := NewStubbingtonModel(81.87, 110.0, 1.1, 360.0)
		m.EnableAutoBasal = false
		baseGp := m.State[StateGp]
		baseGt := m.State[StateGt]
		baseGcgm := m.State[StateGcgm]
		baseUid := m.GetDiagnostics().Uid
		sc := solver.NewScratchBuffer(NumStates)

		maxUid := -1.0
		for min := 0; min < 420; min++ {
			bolusFn(m, min)
			if e := (m.State[StateT1] + m.State[StateT4]) / 6000.0; e > maxEntryU {
				maxEntryU = e
			}
			next := solver.IntegrateFast(float64(min), m.State, 1.0, m.EquationsInto, sc)
			copy(m.State, next)
			m.AdvanceForcingClocks(1.0)
			// Euglycemic clamp: pin glucose compartments at 110 mg/dL.
			m.State[StateGp] = baseGp
			m.State[StateGt] = baseGt
			m.State[StateGcgm] = baseGcgm
			if netUid := m.GetDiagnostics().Uid - baseUid; netUid > maxUid {
				maxUid = netUid
				pkMin = min + 1
			}
		}
		return pkMin, maxEntryU
	}

	// 2. <6U single boluses stay strictly below threshold (+0m shift, bit-identical).
	pk1, entry1 := runClamp(func(m *StubbingtonModel, tMin int) {
		if tMin == 0 {
			m.AddInsulin(1.0)
		}
	})
	if entry1 >= EntryPoolDepotThreshU || pk1 != 58 {
		t.Errorf("1U clamp: pk=%dm maxEntry=%.3fU, want pk=58m and maxEntry<%.1fU", pk1, entry1, EntryPoolDepotThreshU)
	}

	pk5, entry5 := runClamp(func(m *StubbingtonModel, tMin int) {
		if tMin == 0 {
			m.AddInsulin(5.0)
		}
	})
	if entry5 >= EntryPoolDepotThreshU || pk5 != 60 {
		t.Errorf("5U clamp: pk=%dm maxEntry=%.3fU, want pk=60m and maxEntry<%.1fU", pk5, entry5, EntryPoolDepotThreshU)
	}

	// 3. Extended bolus (5U imm + 10U/60m) keeps entry pool <= 6.0U (+0m shift).
	pkExt, entryExt := runClamp(func(m *StubbingtonModel, tMin int) {
		if tMin == 0 {
			m.AddInsulin(5.0)
		}
		if tMin >= 0 && tMin < 60 {
			m.AddInsulin(10.0 / 60.0)
		}
	})
	if entryExt > EntryPoolDepotThreshU || pkExt != 91 {
		t.Errorf("Ext 5+10/60m clamp: pk=%dm maxEntry=%.3fU, want pk=91m and maxEntry<=%.1fU", pkExt, entryExt, EntryPoolDepotThreshU)
	}

	// 4. 15U single bolus engages V1_MildDepot slowdown (~+16m: 65m -> 81m).
	pk15, entry15 := runClamp(func(m *StubbingtonModel, tMin int) {
		if tMin == 0 {
			m.AddInsulin(15.0)
		}
	})
	if entry15 <= EntryPoolDepotThreshU || pk15 < 79 || pk15 > 83 {
		t.Errorf("15U clamp: pk=%dm maxEntry=%.3fU, want pk in [79,83]m (~81m) and maxEntry>%.1fU", pk15, entry15, EntryPoolDepotThreshU)
	}
	t.Logf("V1_MildDepot clamp: 1U=%dm(%.2fU) 5U=%dm(%.2fU) Ext=%dm(%.2fU) 15U=%dm(%.2fU)",
		pk1, entry1, pk5, entry5, pkExt, entryExt, pk15, entry15)
}
