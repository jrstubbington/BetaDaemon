package stubbington

import (
	"math"
	"testing"

	"betadaemon/core/solver"
)

func TestMITLTransportLimit(t *testing.T) {
	// Ra <= 0.5 always yields zero transport limitation regardless of IOB.
	for _, ra := range []float64{-1.0, 0.0, 0.49, 0.5} {
		for _, iob := range []float64{0.0, 1.0, 4.0, 10.0} {
			if got := MITLTransportLimit(ra, iob); got != 0.0 {
				t.Errorf("MITLTransportLimit(%.2f, %.2f) = %.6f, want 0.0", ra, iob, got)
			}
		}
	}

	const ra = 4.0
	base := MITLTransportLimit(ra, 0.0)
	if base <= 0 {
		t.Fatalf("expected positive MITL limit at Ra=%.1f, got %.6f", ra, base)
	}

	// Negative IOB behaves like 0U (no amplification beyond full limit).
	if got := MITLTransportLimit(ra, -2.0); math.Abs(got-base) > 1e-12 {
		t.Errorf("negative IOB changed limit: got %.9f, want %.9f", got, base)
	}

	// Low IOB (0U, 1U) retains >= 88% of full limit.
	lim1 := MITLTransportLimit(ra, 1.0)
	if frac := lim1 / base; frac < 0.88 {
		t.Errorf("at IOB=1U, retained %.3f of full limit, want >= 0.88", frac)
	}

	// Half-saturation point (4.0U) yields exactly 50% of the IOB=0 limit.
	limHalf := MITLTransportLimit(ra, MITLIOBHalfSatUnits)
	if math.Abs(limHalf/base-0.5) > 1e-12 {
		t.Errorf("at IOB=%.1fU, ratio = %.9f, want 0.5", MITLIOBHalfSatUnits, limHalf/base)
	}

	// Large boluses attenuate strongly (<= 14% at 10U, <= 7% at 15U).
	lim10 := MITLTransportLimit(ra, 10.0)
	if frac := lim10 / base; frac > 0.14 {
		t.Errorf("at IOB=10U, retained %.3f of full limit, want <= 0.14", frac)
	}
	lim15 := MITLTransportLimit(ra, 15.0)
	if frac := lim15 / base; frac > 0.07 {
		t.Errorf("at IOB=15U, retained %.3f of full limit, want <= 0.07", frac)
	}
}

func TestMITLIOBAttenuationIntegration(t *testing.T) {
	setupMealModel := func(bolusU float64) *StubbingtonModel {
		m := NewStubbingtonModel(83.91, 110.0, 1.1, 360.0)
		m.EnableMITL = true
		m.EnableAutoBasal = false
		m.InjectBG(200.0)
		m.AddMeal(75.0, 20.0, 25.0, 35.0, 4.0, 65.0)
		if bolusU > 0 {
			m.AddInsulin(bolusU)
		}
		return m
	}

	// Step forward to reach an active mixed-meal appearance rate (Ra > 2.0).
	measureMITLAtPeak := func(m *StubbingtonModel) (ra, iob, effLimit, fullLimit float64) {
		for step := 0; step < 60; step++ {
			next := solver.Integrate(float64(step), m.GetStateVector(), 1.0, m.Equations)
			m.SetStateVector(next)
			m.CurrentTimeSinceMeal += 1.0

			s := m.GetStateVector()
			G := s[StateGp] / m.Params.VG
			ctx := &StepContext{
				T:                0,
				TimeSinceMeal:    m.CurrentTimeSinceMeal,
				WallClockHour:    m.WallClockHour,
				ActivityLevel:    clampActivityLevel(m.ActivityLevel),
				BW:               m.Params.BW,
				BasalInsulinRate: m.BasalRateUHr * 6000.0 / 60.0,
				SiteAgeHours:     m.SiteAgeHours,
				SensorAgeHours:   m.SensorAgeHours,
			}
			insOut, _ := m.Insulin.ComputeDerivatives(s, ctx, ctx.BasalInsulinRate)
			gutOut, _ := m.Gut.ComputeDerivatives(s, ctx, insOut.Id, G)
			if gutOut.Ra > 2.0 {
				ra = gutOut.Ra
				iob = m.computeIOBFromState(s)
				m.EnableMITL = true
				dOn := m.Equations(0, s)
				m.EnableMITL = false
				dOff := m.Equations(0, s)
				m.EnableMITL = true
				effLimit = (dOff[StateGt] - dOn[StateGt]) / (m.Params.K1 * s[StateGp])
				fullLimit = MITLTransportLimit(ra, 0.0)
				return ra, iob, effLimit, fullLimit
			}
		}
		t.Fatalf("failed to reach Ra > 2.0 within 60 minutes")
		return 0, 0, 0, 0
	}

	// Unbolused meal (IOB ~ 0) retains full MITL behavior.
	mUnbolused := setupMealModel(0.0)
	ra0, iob0, eff0, full0 := measureMITLAtPeak(mUnbolused)
	if iob0 > 0.1 {
		t.Fatalf("expected near-zero IOB on unbolused meal, got %.3f", iob0)
	}
	if math.Abs(eff0-full0) > 1e-4 {
		t.Errorf("unbolused meal (Ra=%.2f, IOB=%.2f) effLimit=%.5f, want full=%.5f", ra0, iob0, eff0, full0)
	}

	// Large bolus (10U) strongly attenuates MITL compared to IOB=0 reference.
	mBolused := setupMealModel(10.0)
	ra10, iob10, eff10, full10 := measureMITLAtPeak(mBolused)
	want10 := MITLTransportLimit(ra10, iob10)
	if math.Abs(eff10-want10) > 1e-5 {
		t.Errorf("bolused meal (Ra=%.2f, IOB=%.2f) effLimit=%.5f, want %.5f", ra10, iob10, eff10, want10)
	}
	if eff10 >= 0.25*full10 {
		t.Errorf("expected 10U bolus to strongly attenuate MITL (eff=%.5f, full=%.5f)", eff10, full10)
	}

	// Dynamic rollout comparison: IOB-attenuated MITL vs. unattenuated (IOB=0-clamped) MITL.
	runRollout := func(attenuate bool) (minBG, gtGpAt60 float64) {
		m := setupMealModel(10.0)
		minBG = m.GetBG()
		eq := func(t float64, s []float64) []float64 {
			if attenuate {
				m.EnableMITL = true
				return m.Equations(t, s)
			}
			m.EnableMITL = false
			d := m.Equations(t, s)
			m.EnableMITL = true

			G := s[StateGp] / m.Params.VG
			ctx := &StepContext{
				T:                t,
				TimeSinceMeal:    m.CurrentTimeSinceMeal,
				WallClockHour:    m.WallClockHour,
				ActivityLevel:    clampActivityLevel(m.ActivityLevel),
				BW:               m.Params.BW,
				BasalInsulinRate: m.BasalRateUHr * 6000.0 / 60.0,
				SiteAgeHours:     m.SiteAgeHours,
				SensorAgeHours:   m.SensorAgeHours,
			}
			insOut, _ := m.Insulin.ComputeDerivatives(s, ctx, ctx.BasalInsulinRate)
			gutOut, _ := m.Gut.ComputeDerivatives(s, ctx, insOut.Id, G)
			limit := MITLTransportLimit(gutOut.Ra, 0.0)
			delta := m.Params.K1 * limit * s[StateGp]
			d[StateGp] += delta
			d[StateGt] -= delta
			return d
		}
		for step := 0; step < 300; step++ {
			next := solver.Integrate(float64(step), m.GetStateVector(), 1.0, eq)
			m.SetStateVector(next)
			m.CurrentTimeSinceMeal += 1.0
			if g := m.GetBG(); g < minBG {
				minBG = g
			}
			if step == 60 {
				s := m.GetStateVector()
				gtGpAt60 = s[StateGt] / s[StateGp]
			}
		}
		return minBG, gtGpAt60
	}

	minAtten, ratioAtten := runRollout(true)
	minFixed, ratioFixed := runRollout(false)
	t.Logf("rollout: minBG atten=%.2f fixed=%.2f | Gt/Gp@60m atten=%.4f fixed=%.4f", minAtten, minFixed, ratioAtten, ratioFixed)
	if minAtten >= minFixed {
		t.Errorf("expected IOB-attenuated MITL to reach deeper nadir: atten=%.2f, fixed=%.2f", minAtten, minFixed)
	}
	if ratioAtten <= ratioFixed {
		t.Errorf("expected IOB-attenuated MITL to have higher Gt/Gp at 60m: atten=%.4f, fixed=%.4f", ratioAtten, ratioFixed)
	}
}
