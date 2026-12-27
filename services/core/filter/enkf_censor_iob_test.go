package filter

import (
	"math"
	"testing"
	"time"

	"betadaemon/core/model/stubbington"
	"betadaemon/core/mpc"
)

func TestEnKFDexcomBoundaryCensoring(t *testing.T) {
	t0 := time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)
	obsTime := t0.Add(5 * time.Minute)

	makeFilter := func(bg float64) *EnKF {
		params := make([]float64, len(sparseUpdateTestParams))
		copy(params, sparseUpdateTestParams)
		params[0] = 1.0
		f := NewEnKF(75.0, 1.0, 240.0, bg, params, false)
		step := mpc.TimeStep{Timestamp: t0.Format(time.RFC3339), BasalRateUHr: 1.0, TimeSinceMeal: 240.0}
		f.PredictStep(step, t0, 0.0)
		f.AssimilateObservationWithContext(bg, "cgm", ObservationContext{ObsTime: t0})
		for i, sm := range f.Models {
			dev := f.Specs[i].ISMScale - 1.0
			sm.InjectBG(bg + dev*15.0)
		}
		return f
	}

	t.Run("ceiling_skip_when_both_at_or_above_400", func(t *testing.T) {
		f := makeFilter(420.0)
		preBG := f.PosteriorMeanModel().GetBG()
		preISM := f.MeanISM()
		preEGP := f.MeanEGPOffset()
		diag := f.AssimilateObservationWithContext(401.0, "cgm", ObservationContext{ObsTime: obsTime})
		if diag.Innovation != 0 {
			t.Fatalf("expected zero censored innovation, got %.4f", diag.Innovation)
		}
		if f.PosteriorMeanModel().GetBG() != preBG || f.MeanISM() != preISM || f.MeanEGPOffset() != preEGP {
			t.Fatalf("expected state/ISM/EGP unchanged on right-censored ceiling reading")
		}
	})

	t.Run("floor_skip_when_both_at_or_below_40", func(t *testing.T) {
		f := makeFilter(35.0)
		preBG := f.PosteriorMeanModel().GetBG()
		preISM := f.MeanISM()
		preEGP := f.MeanEGPOffset()
		diag := f.AssimilateObservationWithContext(40.0, "cgm", ObservationContext{ObsTime: obsTime})
		if diag.Innovation != 0 {
			t.Fatalf("expected zero censored innovation, got %.4f", diag.Innovation)
		}
		if f.PosteriorMeanModel().GetBG() != preBG || f.MeanISM() != preISM || f.MeanEGPOffset() != preEGP {
			t.Fatalf("expected state/ISM/EGP unchanged on left-censored floor reading")
		}
	})

	t.Run("interior_predictions_retain_full_innovation", func(t *testing.T) {
		fHi := makeFilter(360.0)
		preHi := fHi.PosteriorMeanModel().GetBG()
		dHi := fHi.AssimilateObservationWithContext(401.0, "cgm", ObservationContext{ObsTime: obsTime})
		if dHi.Innovation <= 30.0 || fHi.PosteriorMeanModel().GetBG() <= preHi {
			t.Fatalf("expected positive innovation and upward pull below ceiling, got innov=%.2f pre=%.2f post=%.2f",
				dHi.Innovation, preHi, fHi.PosteriorMeanModel().GetBG())
		}

		fLo := makeFilter(75.0)
		preLo := fLo.PosteriorMeanModel().GetBG()
		dLo := fLo.AssimilateObservationWithContext(40.0, "cgm", ObservationContext{ObsTime: obsTime})
		if dLo.Innovation >= -30.0 || fLo.PosteriorMeanModel().GetBG() >= preLo {
			t.Fatalf("expected negative innovation and downward pull above floor, got innov=%.2f pre=%.2f post=%.2f",
				dLo.Innovation, preLo, fLo.PosteriorMeanModel().GetBG())
		}
	})
}

func TestEnKFLowIOBGateSuppressesISMDriftWhilePreservingEGP(t *testing.T) {
	t0 := time.Date(2026, 12, 23, 16, 0, 0, 0, time.UTC)
	obsTime := t0.Add(5 * time.Minute)

	makeWithIOB := func(bolusU float64) *EnKF {
		params := make([]float64, len(sparseUpdateTestParams))
		copy(params, sparseUpdateTestParams)
		params[0] = 1.0
		f := NewEnKF(75.0, 1.0, 240.0, 120.0, params, false)
		step := mpc.TimeStep{Timestamp: t0.Format(time.RFC3339), BasalRateUHr: 1.0, TimeSinceMeal: 240.0}
		f.PredictStep(step, t0, 0.0)
		obs0 := f.PosteriorMeanModel().GetBG()
		f.AssimilateObservationWithContext(obs0, "cgm", ObservationContext{ObsTime: t0})
		if bolusU > 0 {
			for _, sm := range f.Models {
				sm.AddInsulin(bolusU)
				sm.State[stubbington.StateX] = 60.0
			}
		}
		setConvergedOldPodISM(f, 1.0, 0.15)
		return f
	}

	lowIOB := makeWithIOB(0.1)
	highIOB := makeWithIOB(3.0)
	preEGPLow := lowIOB.MeanEGPOffset()

	dISMLow := applyTestInnovation(lowIOB, obsTime, -15.0)
	dISMHigh := applyTestInnovation(highIOB, obsTime, -15.0)
	dEGPLow := lowIOB.MeanEGPOffset() - preEGPLow

	if math.Abs(dISMHigh) < 1e-4 {
		t.Fatalf("expected non-zero ISM shift at IOB=3.0U, got %.6f", dISMHigh)
	}
	if math.Abs(dISMLow) >= 0.05*math.Abs(dISMHigh) {
		t.Fatalf("expected low-IOB (0.1U) ISM shift <5%% of high-IOB shift: low=%.6f high=%.6f", dISMLow, dISMHigh)
	}
	if math.Abs(dEGPLow) < 1e-4 {
		t.Fatalf("expected EGPOffset to remain active at low IOB, got dEGP=%.6f", dEGPLow)
	}
}

func TestEnKFHighIOBRelaxesCOBGateForUpwardAdaptation(t *testing.T) {
	t0 := time.Date(2026, 12, 23, 18, 0, 0, 0, time.UTC)

	runAtIOB := func(bolusU float64) float64 {
		f := newCOBGateTestEnsemble(t, 180.0, t0)
		if bolusU > 1.5 {
			for _, sm := range f.Models {
				sm.AddInsulin(bolusU - 1.5)
			}
		}
		setConvergedOldPodISM(f, 0.85, 0.20)
		pre := f.MeanISM()
		// 3 persistent negative innovations with active BG-ISM cross-covariance.
		for k := 1; k <= 3; k++ {
			for i, sm := range f.Models {
				dev := f.Specs[i].ISMScale - 1.0
				sm.State[stubbington.StateGcgm] += -dev * 30.0
				sm.State[stubbington.StateGp] += -dev * 30.0 * sm.Params.VG
			}
			obs := f.PosteriorMeanModel().GetBG() - 15.0
			f.AssimilateObservationWithContext(obs, "cgm", ObservationContext{ObsTime: t0.Add(time.Duration(k*5) * time.Minute)})
		}
		return f.MeanISM() - pre
	}

	dMod := runAtIOB(1.5)
	dHigh := runAtIOB(4.0)
	if dHigh <= 0 || dHigh <= 1.8*dMod {
		t.Fatalf("expected high-IOB (4.0U) COBGate relaxation to boost upward ISM shift vs 1.5U: dMod=%.5f dHigh=%.5f", dMod, dHigh)
	}
}

func TestEnKFH4aSpreadFloorAndSlowMeanReversion(t *testing.T) {
	t0 := time.Date(2026, 12, 23, 18, 0, 0, 0, time.UTC)
	params := make([]float64, len(sparseUpdateTestParams))
	copy(params, sparseUpdateTestParams)
	params[0] = 1.0
	f := NewEnKF(75.0, 1.0, 240.0, 120.0, params, false)
	step := mpc.TimeStep{Timestamp: t0.Format(time.RFC3339), BasalRateUHr: 1.0, TimeSinceMeal: 240.0}
	f.PredictStep(step, t0, 0.0)
	obs0 := f.PosteriorMeanModel().GetBG()
	f.AssimilateObservationWithContext(obs0, "cgm", ObservationContext{ObsTime: t0})

	// Narrow ISM spread below 0.22*BaseISM and run a dense CGM update; floor must restore >= 0.22.
	setConvergedOldPodISM(f, 1.0, 0.05)
	f.AssimilateObservationWithContext(obs0+2.0, "cgm", ObservationContext{ObsTime: t0.Add(5 * time.Minute)})
	mean := f.MeanISM()
	var sumSq float64
	for _, sm := range f.Models {
		d := sm.Params.ISM - mean
		sumSq += d * d
	}
	gotStd := math.Sqrt(sumSq / float64(len(f.Models)-1))
	if gotStd < 0.22*f.BaseISM-1e-6 {
		t.Fatalf("expected post-assimilation StdISM >= 0.22*BaseISM (%.4f), got %.4f", 0.22*f.BaseISM, gotStd)
	}

	// Verify OU mean reversion uses tau = 1080.0 min (UVA0_F180_COB).
	setConvergedOldPodISM(f, 1.30, 0.22)
	f.revertOnlineISM(60.0)
	wantMean := 1.0 + 0.30*math.Exp(-60.0/1080.0)
	if math.Abs(f.MeanISM()-wantMean) > 1e-4 {
		t.Fatalf("revertOnlineISM(60m) mean = %.6f, want %.6f (tau=1080m)", f.MeanISM(), wantMean)
	}
}

func TestEnKFSignSafeKISMAndActiveXGate(t *testing.T) {
	t0 := time.Date(2026, 12, 23, 18, 0, 0, 0, time.UTC)
	obsTime := t0.Add(5 * time.Minute)

	makeEnsemble := func(bolusU, stateX float64, posSpuriousCov bool) *EnKF {
		params := make([]float64, len(sparseUpdateTestParams))
		copy(params, sparseUpdateTestParams)
		params[0] = 1.0
		f := NewEnKF(75.0, 1.0, 240.0, 150.0, params, false)
		step := mpc.TimeStep{Timestamp: t0.Format(time.RFC3339), BasalRateUHr: 1.0, TimeSinceMeal: 240.0}
		f.PredictStep(step, t0, 0.0)
		obs0 := f.PosteriorMeanModel().GetBG()
		f.AssimilateObservationWithContext(obs0, "cgm", ObservationContext{ObsTime: t0})
		for _, sm := range f.Models {
			sm.AddInsulin(bolusU)
			sm.State[stubbington.StateX] = stateX
		}
		setConvergedOldPodISM(f, 1.0, 0.22)
		sign := -1.0 // physical: higher ISM -> lower BG
		if posSpuriousCov {
			sign = 1.0 // spurious positive cov(ISM, h)
		}
		for i, sm := range f.Models {
			dev := f.Specs[i].ISMScale - 1.0
			sm.State[stubbington.StateGcgm] = 150.0 + sign*dev*30.0
			sm.State[stubbington.StateGp] = (150.0 + sign*dev*30.0) * sm.Params.VG
		}
		return f
	}

	t.Run("fresh_large_bolus_x_zero_blocks_backward_step", func(t *testing.T) {
		f := makeEnsemble(5.0, 0.0, true)
		pre := f.MeanISM()
		obs := f.PosteriorMeanModel().GetBG() - 30.0
		diag := f.AssimilateObservationWithContext(obs, "cgm", ObservationContext{ObsTime: obsTime})
		if diag.PostISM != pre || f.MeanISM() != pre {
			t.Fatalf("expected dISM == 0 when IOB>=5U and X==0 with spurious cov>0, got pre=%.6f post=%.6f", pre, f.MeanISM())
		}
	})

	t.Run("active_x_with_spurious_positive_cov_clamps_kism_to_zero", func(t *testing.T) {
		f := makeEnsemble(5.0, 60.0, true)
		pre := f.MeanISM()
		obs := f.PosteriorMeanModel().GetBG() - 30.0
		diag := f.AssimilateObservationWithContext(obs, "cgm", ObservationContext{ObsTime: obsTime})
		if diag.PostISM != pre || f.MeanISM() != pre {
			t.Fatalf("expected K_ISM clamped to 0 on spurious positive cov(ISM,h), got pre=%.6f post=%.6f", pre, f.MeanISM())
		}
	})

	t.Run("active_x_with_physical_negative_cov_adapts_monotonically", func(t *testing.T) {
		fMid := makeEnsemble(5.0, 15.0, false)
		fHi := makeEnsemble(5.0, 60.0, false)
		preMid, preHi := fMid.MeanISM(), fHi.MeanISM()
		dMid := fMid.AssimilateObservationWithContext(fMid.PosteriorMeanModel().GetBG()-20.0, "cgm", ObservationContext{ObsTime: obsTime}).PostISM - preMid
		dHi := fHi.AssimilateObservationWithContext(fHi.PosteriorMeanModel().GetBG()-20.0, "cgm", ObservationContext{ObsTime: obsTime}).PostISM - preHi
		if dMid <= 1e-4 || dHi <= 1e-4 {
			t.Fatalf("expected positive upward ISM shifts on negative innovation with active X, got dMid=%.6f dHi=%.6f", dMid, dHi)
		}
		if dHi <= dMid {
			t.Fatalf("expected X=60 gate (0.80) > X=15 gate (0.50): dHi=%.6f <= dMid=%.6f", dHi, dMid)
		}
		// Ratio should closely match (60/75) / (15/30) = 1.60.
		gotRatio := dHi / dMid
		if math.Abs(gotRatio-1.60) > 0.15 {
			t.Fatalf("expected X=60 / X=15 shift ratio ~1.60, got %.3f (dHi=%.5f dMid=%.5f)", gotRatio, dHi, dMid)
		}
	})
}
