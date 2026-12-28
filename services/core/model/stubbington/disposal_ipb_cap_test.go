package stubbington

import (
	"math"
	"testing"
)

func TestIpbAdaptCeilingAntiWindupAndFastingInvariance(t *testing.T) {
	// 1. Fasting equilibrium at I == ipb stays exact with zero IpbAdapt drift.
	mFast := NewStubbingtonModel(83.90, 110.0, 1.1, 360.0)
	dFast := mFast.Equations(0, mFast.GetStateVector())
	if math.Abs(dFast[StateGp]) > 1e-3 || math.Abs(mFast.ComputeIOB()) > 1e-3 {
		t.Fatalf("fasting equilibrium drift: dGp=%.6f IOB=%.6f", dFast[StateGp], mFast.ComputeIOB())
	}
	if math.Abs(dFast[StateIpbAdapt]) > 1e-9 {
		t.Fatalf("expected dIpbAdapt/dt == 0 at fasting equilibrium, got %.9f", dFast[StateIpbAdapt])
	}

	// 2. Anti-windup derivative stops rising at maxAdapt = IpbAdaptMaxMult * ipb
	//    and clamps pre-seeded oversized StateIpbAdapt on fast/slow inputs.
	ipb := mFast.DisposalIpb
	maxAdapt := IpbAdaptMaxMult * ipb
	ctx := &StepContext{BW: mFast.Params.BW, WallClockHour: 12.0, TimeSinceMeal: 60.0}

	state := append([]float64(nil), mFast.State...)
	state[StateIpbAdapt] = maxAdapt
	highIns := InsulinOutput{I: 4.0 * ipb, Id: 4.0 * ipb}
	_, dispD := mFast.Disposal.ComputeDerivatives(state, ctx, highIns, mFast.State[StateGp], mFast.State[StateGt], mFast.Params.Gpb, mFast.Params.VG, ipb, 0, 0, 400.0)
	if dispD[StateIpbAdapt] != 0.0 {
		t.Fatalf("expected anti-windup dIpbAdapt/dt == 0 at cap %.3f, got %.6f", maxAdapt, dispD[StateIpbAdapt])
	}

	// Effective fast/slow zero points must match capped maxAdapt even if state exceeded it.
	stateOver := append([]float64(nil), mFast.State...)
	stateOver[StateIpbAdapt] = 2.40 * ipb
	_, dOver := mFast.Disposal.ComputeDerivatives(stateOver, ctx, highIns, mFast.State[StateGp], mFast.State[StateGt], mFast.Params.Gpb, mFast.Params.VG, ipb, 0, 0, 400.0)
	if math.Abs(dOver[StateXReceptor]-dispD[StateXReceptor]) > 1e-12 || math.Abs(dOver[StateXs]-dispD[StateXs]) > 1e-12 {
		t.Fatalf("oversized StateIpbAdapt was not clamped: dXRec %.9f vs %.9f, dXs %.9f vs %.9f",
			dOver[StateXReceptor], dispD[StateXReceptor], dOver[StateXs], dispD[StateXs])
	}

	// 3. Prolonged 48h high insulin (repeated 8U boluses every 2h) stays <= maxAdapt
	//    and relaxes cleanly back downward once insulin returns to basal.
	mHigh := NewStubbingtonModel(83.90, 110.0, 1.1, 360.0)
	for hr := 0; hr < 48; hr++ {
		if hr%2 == 0 {
			mHigh.AddInsulin(8.0)
		}
		runSteps(mHigh, 60)
		mHigh.InjectBG(160.0)
		if mHigh.State[StateIpbAdapt] > maxAdapt+0.25 {
			t.Fatalf("hour %d: StateIpbAdapt %.4f exceeded cap %.4f (%.3fx)",
				hr, mHigh.State[StateIpbAdapt], maxAdapt, mHigh.State[StateIpbAdapt]/ipb)
		}
	}
	if mHigh.State[StateIpbAdapt] < 0.99*maxAdapt {
		t.Fatalf("expected StateIpbAdapt to approach ceiling after 48h high insulin, got %.4f vs %.4f",
			mHigh.State[StateIpbAdapt], maxAdapt)
	}
	atPeak := mHigh.State[StateIpbAdapt]
	runSteps(mHigh, 120)
	if mHigh.State[StateIpbAdapt] >= atPeak {
		t.Fatalf("expected StateIpbAdapt to relax downward after high insulin stops: %.4f >= %.4f",
			mHigh.State[StateIpbAdapt], atPeak)
	}

	// 4. Dead Rup path is strictly inert: zero derivative and zero effect on Uid.
	stateRup1 := append([]float64(nil), mFast.State...)
	stateRup1[StateRup] = 1.0
	stateRup1[StateX] = 80.0
	stateRup2 := append([]float64(nil), stateRup1...)
	stateRup2[StateRup] = 1.5
	out1, d1 := mFast.Disposal.ComputeDerivatives(stateRup1, ctx, highIns, mFast.State[StateGp], mFast.State[StateGt], mFast.Params.Gpb, mFast.Params.VG, ipb, 0, 0, 400.0)
	out2, d2 := mFast.Disposal.ComputeDerivatives(stateRup2, ctx, highIns, mFast.State[StateGp], mFast.State[StateGt], mFast.Params.Gpb, mFast.Params.VG, ipb, 0, 0, 400.0)
	if d1[StateRup] != 0.0 || d2[StateRup] != 0.0 {
		t.Fatalf("expected reserved StateRup derivative == 0, got %.9f / %.9f", d1[StateRup], d2[StateRup])
	}
	if math.Abs(out1.Uid-out2.Uid) > 1e-12 {
		t.Fatalf("expected StateRup to have zero effect on Uid, got %.9f vs %.9f", out1.Uid, out2.Uid)
	}
}
