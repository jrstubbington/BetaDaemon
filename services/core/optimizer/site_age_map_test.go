package optimizer

import (
	"math"
	"testing"
	"time"

	"betadaemon/core/model/stubbington"
	"betadaemon/core/mpc"
	"betadaemon/core/solver"
)

func TestSiteAgeHoursAtParity(t *testing.T) {
	base := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	changes := []time.Time{
		base,
		base.Add(48 * time.Hour),
	}

	cases := []struct {
		name     string
		changes  []time.Time
		t        time.Time
		maxHours float64
		want     float64
	}{
		{"empty history returns 0", nil, base.Add(12 * time.Hour), 72.0, 0.0},
		{"zero timestamp returns 0", changes, time.Time{}, 72.0, 0.0},
		{"before first change returns 0", changes, base.Add(-1 * time.Hour), 72.0, 0.0},
		{"exact change time returns 0", changes, base, 72.0, 0.0},
		{"day 1 (12h) returns 12", changes, base.Add(12 * time.Hour), 72.0, 12.0},
		{"mid-sequence swap resets age", changes, base.Add(54 * time.Hour), 72.0, 6.0},
		{"caps at MaxSiteAgeHours", []time.Time{base}, base.Add(96 * time.Hour), 72.0, 72.0},
		{"default cap 168h when maxHours <= 0", []time.Time{base}, base.Add(200 * time.Hour), 0.0, 168.0},
		{"stale > 14d returns 0", []time.Time{base}, base.Add(15 * 24 * time.Hour), 168.0, 0.0},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := siteAgeHoursAt(tc.changes, tc.t, tc.maxHours)
			if math.Abs(got-tc.want) > 1e-9 {
				t.Errorf("siteAgeHoursAt = %.4f, want %.4f", got, tc.want)
			}
		})
	}
}

func buildSiteAgeCorrectionWindow(t *testing.T, start time.Time, weight, basal, bolusU float64, siteChanges []time.Time) CalibrationWindow {
	t.Helper()
	const (
		ctxSteps  = 6  // 30 min context
		evalSteps = 36 // 3 h eval
		startBG   = 220.0
	)
	fullParams := DefaultStubbingtonParams()
	m := stubbington.NewStubbingtonModel(weight, 110.0, basal, 360.0)
	m.ApplyTuning(fullParams)
	m.EnableAutoBasal = false
	m.InjectBG(startBG)
	scratch := solver.NewScratchBuffer(stubbington.NumStates)

	makeStep := func(idx int, bolus float64) mpc.TimeStep {
		ts := start.Add(time.Duration(idx*5) * time.Minute)
		return mpc.TimeStep{
			Timestamp:     ts.UTC().Format(time.RFC3339),
			HasBG:         true,
			BGSource:      "cgm",
			BasalRateUHr:  basal,
			TimeSinceMeal: 360.0 + float64(idx*5),
			ActiveInsulin: bolus,
		}
	}

	ctx := make([]mpc.TimeStep, ctxSteps)
	for i := 0; i < ctxSteps; i++ {
		step := makeStep(i, 0.0)
		m.SiteAgeHours = siteAgeHoursAt(siteChanges, start.Add(time.Duration(i*5)*time.Minute), 168.0)
		applyReplayStep(m, step, nil, nil)
		if i == 0 {
			step.BGError = m.GetBG()
		}
		integrateReplayStep(m, step, scratch, true)
		if i > 0 {
			step.BGError = m.GetBG()
		}
		ctx[i] = step
	}

	ev := make([]mpc.TimeStep, evalSteps)
	for i := 0; i < evalSteps; i++ {
		bolus := 0.0
		if i == 0 {
			bolus = bolusU
		}
		step := makeStep(ctxSteps+i, bolus)
		m.SiteAgeHours = siteAgeHoursAt(siteChanges, start.Add(time.Duration((ctxSteps+i)*5)*time.Minute), 168.0)
		applyReplayStep(m, step, nil, nil)
		integrateReplayStep(m, step, scratch, true)
		step.BGError = m.GetBG()
		ev[i] = step
	}

	return CalibrationWindow{Context: ctx, Eval: ev}
}

func TestMAPCalibrationPopulatesSiteAgeHours(t *testing.T) {
	const (
		weight = 83.91
		basal  = 1.1
		bolusU = 4.0
	)
	start := time.Date(2026, 12, 20, 14, 0, 0, 0, time.UTC)
	fullParams := DefaultStubbingtonParams()

	// Ground truth CGM generated with a Day 1 (12h-old) pod -> 1.20x efficacy.
	freshSites := []time.Time{start.Add(-12 * time.Hour)}
	oldSites := []time.Time{start.Add(-72 * time.Hour)}
	win := buildSiteAgeCorrectionWindow(t, start, weight, basal, bolusU, freshSites)

	// 1. Multi-window evaluation path (evaluateStubbingtonWindowsLossWithConfig).
	_, rmseFresh, _, obsFresh := evaluateStubbingtonWindowsLossWithConfig(
		weight, fullParams, []CalibrationWindow{win}, nil, false, nil, 0, 0,
		AutoBasalConfig{SiteChanges: freshSites, MaxSiteAgeHours: 168.0},
	)
	_, rmseNeutral, _, obsNeutral := evaluateStubbingtonWindowsLossWithConfig(
		weight, fullParams, []CalibrationWindow{win}, nil, false, nil, 0, 0,
		AutoBasalConfig{},
	)
	_, rmseOld, _, obsOld := evaluateStubbingtonWindowsLossWithConfig(
		weight, fullParams, []CalibrationWindow{win}, nil, false, nil, 0, 0,
		AutoBasalConfig{SiteChanges: oldSites, MaxSiteAgeHours: 168.0},
	)

	if obsFresh == 0 || obsNeutral == 0 || obsOld == 0 {
		t.Fatalf("expected non-zero observations: fresh=%d neutral=%d old=%d", obsFresh, obsNeutral, obsOld)
	}
	if rmseFresh > 0.5 {
		t.Errorf("fresh-pod matched window RMSE = %.3f, want <= 0.5", rmseFresh)
	}
	if !(rmseFresh < rmseNeutral && rmseNeutral < rmseOld) {
		t.Errorf("expected window RMSE ordering fresh (%.2f) < neutral (%.2f) < old (%.2f)",
			rmseFresh, rmseNeutral, rmseOld)
	}
	if rmseNeutral-rmseFresh < 3.0 {
		t.Errorf("expected meaningful separation between fresh (%.2f) and neutral (%.2f) RMSE", rmseFresh, rmseNeutral)
	}

	// 2. Span evaluation path (evaluateStubbingtonSpanMetricsRobust measures pred before integrateReplayStep).
	span := make([]mpc.TimeStep, len(win.Context)+len(win.Eval))
	{
		sm := stubbington.NewStubbingtonModel(weight, 110.0, basal, 360.0)
		sm.ApplyTuning(fullParams)
		sm.EnableAutoBasal = false
		sm.InjectBG(220.0)
		sc := solver.NewScratchBuffer(stubbington.NumStates)
		for i := range span {
			ts := start.Add(time.Duration(i*5) * time.Minute)
			bolus := 0.0
			if i == len(win.Context) {
				bolus = bolusU
			}
			step := mpc.TimeStep{
				Timestamp:     ts.UTC().Format(time.RFC3339),
				HasBG:         true,
				BGSource:      "cgm",
				BasalRateUHr:  basal,
				TimeSinceMeal: 360.0 + float64(i*5),
				ActiveInsulin: bolus,
			}
			sm.SiteAgeHours = siteAgeHoursAt(freshSites, ts, 168.0)
			applyReplayStep(sm, step, nil, nil)
			step.BGError = sm.GetBG()
			integrateReplayStep(sm, step, sc, true)
			span[i] = step
		}
	}
	spanSEFresh, _, spanObsFresh, _, _ := evaluateStubbingtonSpanMetricsRobust(
		weight, fullParams, span, nil, false, false, false, nil, 0,
		AutoBasalConfig{SiteChanges: freshSites, MaxSiteAgeHours: 168.0},
	)
	spanSENeutral, _, spanObsNeutral, _, _ := evaluateStubbingtonSpanMetricsRobust(
		weight, fullParams, span, nil, false, false, false, nil, 0,
		AutoBasalConfig{},
	)
	spanSEOld, _, spanObsOld, _, _ := evaluateStubbingtonSpanMetricsRobust(
		weight, fullParams, span, nil, false, false, false, nil, 0,
		AutoBasalConfig{SiteChanges: oldSites, MaxSiteAgeHours: 168.0},
	)
	spanRMSEFresh := math.Sqrt(spanSEFresh / float64(spanObsFresh))
	spanRMSENeutral := math.Sqrt(spanSENeutral / float64(spanObsNeutral))
	spanRMSEOld := math.Sqrt(spanSEOld / float64(spanObsOld))

	if spanRMSEFresh > 0.5 {
		t.Errorf("fresh-pod matched span RMSE = %.3f, want <= 0.5", spanRMSEFresh)
	}
	if !(spanRMSEFresh < spanRMSENeutral && spanRMSENeutral < spanRMSEOld) {
		t.Errorf("expected span RMSE ordering fresh (%.2f) < neutral (%.2f) < old (%.2f)",
			spanRMSEFresh, spanRMSENeutral, spanRMSEOld)
	}

	// 3. Mid-window pod swap resets SiteAgeHours cleanly during replay.
	swapSites := []time.Time{start.Add(-72 * time.Hour), start.Add(45 * time.Minute)}
	swapWin := buildSiteAgeCorrectionWindow(t, start, weight, basal, bolusU, swapSites)
	_, rmseSwapMatched, _, _ := evaluateStubbingtonWindowsLossWithConfig(
		weight, fullParams, []CalibrationWindow{swapWin}, nil, false, nil, 0, 0,
		AutoBasalConfig{SiteChanges: swapSites, MaxSiteAgeHours: 168.0},
	)
	_, rmseNoSwap, _, _ := evaluateStubbingtonWindowsLossWithConfig(
		weight, fullParams, []CalibrationWindow{swapWin}, nil, false, nil, 0, 0,
		AutoBasalConfig{SiteChanges: oldSites, MaxSiteAgeHours: 168.0},
	)
	if rmseSwapMatched > 0.5 {
		t.Errorf("mid-window swap matched RMSE = %.3f, want <= 0.5", rmseSwapMatched)
	}
	if rmseNoSwap-rmseSwapMatched < 3.0 {
		t.Errorf("expected mid-window swap (%.2f) to separate cleanly from no-swap old pod (%.2f)",
			rmseSwapMatched, rmseNoSwap)
	}
}
