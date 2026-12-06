package main

import (
	"math"
	"testing"
	"time"

	"betadaemon/core/filter"
)

// TestSparseGapMealScenarioNoPhantomVelocity reproduces the reported incident
// fixture end-to-end (EnKF velocity safety plan R2): a 131 mg/dL fingerstick
// at t=0, a 2h20m gap with no CGM, a 143 mg/dL fingerstick at t=140m, and one
// minute later an 83.7 g carb / 18.9 g fat meal (ICR 1:9, CF 29, Target 110).
//
// It asserts:
//  1. Post-update dG/dt shows no fake +2 mg/dL/min spike (the sparse pair is
//     never differenced; the shared selector returns the post-update ODE
//     derivative).
//  2. ISM / EGP are not drastically rewritten by the single fingerstick jump.
//  3. The uncapped recommended bolus is reasonable — not inflated to ~16.6 U by
//     phantom velocity / ISM poisoning.
func TestSparseGapMealScenarioNoPhantomVelocity(t *testing.T) {
	setupTestDB(t)
	invalidateOptCache()
	t.Cleanup(invalidateOptCache)
	seedChampionParamsForSyncTest(t)

	// Decision time = t+141m (one minute after the second fingerstick).
	fixedNow := time.Date(2026, 12, 5, 12, 1, 0, 0, time.UTC)
	origNowUTC := nowUTC
	nowUTC = func() time.Time { return fixedNow }
	t.Cleanup(func() { nowUTC = origNowUTC })

	// Explicit basal (plan R1.1: 1.05 U/hr is the existing test convention) so
	// the replay and forecast run on real basal insulin instead of the test
	// DB's implicit 0 U/hr pump-suspension, which would inflate the model's
	// no-bolus forecast and the recommended dose independent of any bug.
	if _, err := db.Exec(`INSERT INTO basal_rates (timestamp, rate_u_hr) VALUES (?, ?)`,
		fixedNow.Add(-9*time.Hour).Format("2006-01-02 15:04:05"), 1.05); err != nil {
		t.Fatalf("seed basal: %v", err)
	}

	if err := LogBGReading(fixedNow.Add(-141*time.Minute), 131.0, "fingerstick", "Manual"); err != nil {
		t.Fatalf("LogBGReading 131: %v", err)
	}
	if err := LogBGReading(fixedNow.Add(-1*time.Minute), 143.0, "fingerstick", "Manual"); err != nil {
		t.Fatalf("LogBGReading 143: %v", err)
	}

	// Clinical settings: ICR 1:9, CF 29, Target 110.
	for _, kv := range []struct {
		key   string
		value float64
	}{{"icr", 9.0}, {"cf", 29.0}, {"target_bg", 110.0}} {
		if _, err := db.Exec(`INSERT OR REPLACE INTO user_settings (key, value) VALUES (?, ?)`, kv.key, kv.value); err != nil {
			t.Fatalf("set user setting %s: %v", kv.key, err)
		}
	}

	snap, err := BuildLiveEnKFSnapshot(81.87, nil, fixedNow)
	if err != nil {
		t.Fatalf("BuildLiveEnKFSnapshot: %v", err)
	}
	if snap.Mode != "fingerstick" {
		t.Fatalf("snapshot mode = %q, want fingerstick", snap.Mode)
	}
	if snap.LastAcceptedBG == nil || snap.PrevAcceptedBG == nil {
		t.Fatalf("expected two accepted BG observations in velocity evidence")
	}

	// --- 1. Post-update dG/dt: no fake +2 mg/dL/min spike. ---
	if !snap.LastUpdateSparse {
		t.Fatalf("expected the 143 mg/dL fingerstick (140-min gap) to be sparse-gated, got gap=%.1fmin known=%v",
			snap.LastUpdateGapMin, snap.LastUpdateGapKnown)
	}
	if !snap.LastUpdateGapKnown || snap.LastUpdateGapMin <= 30.0 {
		t.Errorf("assimilation gap = %.1f min (known=%v), want > 30", snap.LastUpdateGapMin, snap.LastUpdateGapKnown)
	}
	post := snap.PosteriorModel
	odeRate, ok := filter.PosteriorPlasmaSlopeMgDlMin(post)
	if !ok {
		t.Fatalf("posterior ODE derivative unavailable")
	}
	if math.Abs(odeRate) >= 0.5 {
		t.Errorf("post-update ODE dG/dt = %.3f mg/dL/min, want |rate| < 0.5 in this quiet fixture (incident spike was ~+2)", odeRate)
	}

	vel := filter.SelectBGSlope(filter.BGSlopeEvidence{
		Mode:         snap.Mode,
		SparseUpdate: snap.LastUpdateSparse,
		PrevBG:       snap.PrevAcceptedBG.ValueMgDl,
		PrevTime:     snap.PrevAcceptedBG.Time,
		LatestBG:     snap.LastAcceptedBG.ValueMgDl,
		LatestTime:   snap.LastAcceptedBG.Time,
		LatestAgeMin: snap.MinutesSinceLastBG,
		Posterior:    post,
	})
	if vel.Source != filter.VelocitySourcePostUpdateODE {
		t.Errorf("velocity source = %q, want %q for a sparse fingerstick re-anchor (never difference the 140-min pair)",
			vel.Source, filter.VelocitySourcePostUpdateODE)
	}
	if math.Abs(vel.MgDlMin-odeRate) > 1e-9 {
		t.Errorf("selected velocity %.4f != post-update ODE derivative %.4f", vel.MgDlMin, odeRate)
	}
	// The fabricated incident slopes ((143-131)/5 = +2.4, /15 = +0.8) must
	// both be rejected by this bound.
	if vel.MgDlMin > 0.8 {
		t.Errorf("selected velocity %.3f mg/dL/min is consistent with the fabricated pair-difference spike", vel.MgDlMin)
	}

	// --- 2. ISM / EGP not drastically rewritten by the single jump. ---
	ismRatio := snap.EnKF.MeanISM() / snap.EnKF.BaseISM
	if ismRatio < 0.80 || ismRatio > 1.20 {
		t.Errorf("online ISM ratio = %.3f after a single sparse fingerstick, want within [0.80, 1.20] of base (no ISM slash)", ismRatio)
	}
	if math.Abs(snap.EnKF.MeanEGPOffset()) > 0.35 {
		t.Errorf("mean EGP offset = %.3f after a single sparse fingerstick, want |EGP| <= 0.35 (no EGP spike)", snap.EnKF.MeanEGPOffset())
	}

	// --- 3. Uncapped recommended bolus is reasonable (not ~16.6 U). ---
	resp, err := RunOptimization(OptimizeRequest{
		Weight:       81.87,
		CarbsG:       83.7,
		FatG:         18.9,
		InfusionSite: "Abdomen",
		ModelType:    "stubbington",
		EnableLSTM:   false,
	})
	if err != nil {
		t.Fatalf("RunOptimization: %v", err)
	}
	if !resp.IsCoherent {
		t.Fatalf("expected IsCoherent=true (reason=%q)", resp.CoherenceReason)
	}
	total := resp.DoseSchedule.TotalUnits()
	if total < 4.0 || total > 14.0 {
		t.Errorf("uncapped recommended bolus = %.1fU, want plausible band [4, 14]U (phantom velocity/ISM poisoning produced ~16.6U; ICR reference is ~10.4U)",
			total)
	}

	// Additive reference metadata must be populated and self-consistent:
	// ref_bolus_u = max(0, carbs/ICR + (bg - target)/CF - active_IOB).
	if resp.RefBolusU == nil || resp.DeltaFromRefU == nil {
		t.Fatalf("expected ref_bolus_u/delta_from_ref_u populated for a coherent run, got %v/%v", resp.RefBolusU, resp.DeltaFromRefU)
	}
	expRef := 83.7/9.0 + (resp.StartingState.BG-110.0)/29.0 - resp.StartingState.IOB
	if expRef < 0 {
		expRef = 0
	}
	if math.Abs(*resp.RefBolusU-expRef) > 0.02 {
		t.Errorf("ref_bolus_u = %.3f, want %.3f (83.7/9 + (BG-110)/29 - IOB)", *resp.RefBolusU, expRef)
	}
	if math.Abs(*resp.DeltaFromRefU-(total-expRef)) > 0.02 {
		t.Errorf("delta_from_ref_u = %.3f, want %.3f (total %.2f - ref %.2f)", *resp.DeltaFromRefU, total-expRef, total, expRef)
	}
}

// TestDenseCGMLiveSnapshotNotSparseGated proves the sparse gating does not
// activate for a normal continuous 5-minute CGM cadence on the live snapshot
// path, and that the shared selector then uses measured-pair trend evidence.
func TestDenseCGMLiveSnapshotNotSparseGated(t *testing.T) {
	setupTestDB(t)
	invalidateOptCache()
	t.Cleanup(invalidateOptCache)
	seedChampionParamsForSyncTest(t)

	fixedNow := time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)
	origNowUTC := nowUTC
	nowUTC = func() time.Time { return fixedNow }
	t.Cleanup(func() { nowUTC = origNowUTC })

	// 12 CGM readings at exact 5-minute cadence, rising 2 mg/dL per step.
	for i := 12; i >= 1; i-- {
		bg := 140.0 + float64(12-i)*2.0
		if err := LogBGReading(fixedNow.Add(-time.Duration(i)*5*time.Minute), bg, "cgm", "Dexcom"); err != nil {
			t.Fatalf("LogBGReading cgm: %v", err)
		}
	}

	snap, err := BuildLiveEnKFSnapshot(81.87, nil, fixedNow)
	if err != nil {
		t.Fatalf("BuildLiveEnKFSnapshot: %v", err)
	}
	if snap.Mode != "cgm" {
		t.Fatalf("snapshot mode = %q, want cgm", snap.Mode)
	}
	if snap.LastUpdateSparse {
		t.Errorf("sparse gating activated on a dense 5-min CGM stream (gap=%.1fmin)", snap.LastUpdateGapMin)
	}
	if !snap.LastUpdateGapKnown || snap.LastUpdateGapMin <= 0 || snap.LastUpdateGapMin > 10 {
		t.Errorf("dense CGM assimilation gap = %.1f min (known=%v), want ~5", snap.LastUpdateGapMin, snap.LastUpdateGapKnown)
	}

	vel := filter.SelectBGSlope(filter.BGSlopeEvidence{
		Mode:         snap.Mode,
		SparseUpdate: snap.LastUpdateSparse,
		PrevBG:       snap.PrevAcceptedBG.ValueMgDl,
		PrevTime:     snap.PrevAcceptedBG.Time,
		LatestBG:     snap.LastAcceptedBG.ValueMgDl,
		LatestTime:   snap.LastAcceptedBG.Time,
		LatestIsCGM:  snap.LastAcceptedBG.Source == "cgm" && snap.PrevAcceptedBG.Source == "cgm",
		LatestAgeMin: snap.MinutesSinceLastBG,
		Posterior:    snap.PosteriorModel,
	})
	if vel.Source != filter.VelocitySourceMeasuredPair {
		t.Errorf("dense CGM velocity source = %q, want %q", vel.Source, filter.VelocitySourceMeasuredPair)
	}
	if math.Abs(vel.MgDlMin-0.4) > 0.05 {
		t.Errorf("dense CGM measured velocity = %.3f mg/dL/min, want ~0.4 (2 mg/dL per 5 min)", vel.MgDlMin)
	}
}

// TestComputeICRReferenceBolus exercises the pure IOB-adjusted reference
// helper across the incident's ICR/CF settings and its guardrails. The
// reference is display-only metadata and never caps the model recommendation.
func TestComputeICRReferenceBolus(t *testing.T) {
	// Incident settings: 83.7 g carbs, BG 143, target 110, ICR 9, CF 29, no IOB.
	ref, ok := computeICRReferenceBolus(83.7, 143.0, 110.0, 9.0, 29.0, 0.0)
	if !ok {
		t.Fatalf("expected reference available for valid inputs")
	}
	wantRef := 83.7/9.0 + (143.0-110.0)/29.0
	if math.Abs(ref-wantRef) > 1e-9 {
		t.Errorf("ref(ICR 9, CF 29) = %.4f, want %.4f", ref, wantRef)
	}

	// Alternate settings: ICR 10, CF 40.
	ref2, ok := computeICRReferenceBolus(83.7, 143.0, 110.0, 10.0, 40.0, 0.0)
	if !ok {
		t.Fatalf("expected reference available for valid inputs")
	}
	wantRef2 := 83.7/10.0 + (143.0-110.0)/40.0
	if math.Abs(ref2-wantRef2) > 1e-9 {
		t.Errorf("ref(ICR 10, CF 40) = %.4f, want %.4f", ref2, wantRef2)
	}

	// Active IOB is subtracted and the reference floors at zero.
	ref3, ok := computeICRReferenceBolus(30.0, 120.0, 110.0, 10.0, 40.0, 5.0)
	if !ok || ref3 != 0.0 {
		t.Errorf("ref with heavy IOB = %.4f (ok=%v), want exactly 0", ref3, ok)
	}

	// Below-target BG reduces the reference via the signed correction term.
	ref4, ok := computeICRReferenceBolus(30.0, 90.0, 110.0, 10.0, 40.0, 0.0)
	if !ok || math.Abs(ref4-(3.0-0.5)) > 1e-9 {
		t.Errorf("ref below target = %.4f (ok=%v), want 2.5", ref4, ok)
	}

	// Invalid settings / inputs report unavailable rather than a false zero.
	if _, ok := computeICRReferenceBolus(83.7, 143.0, 110.0, 0.0, 40.0, 0.0); ok {
		t.Errorf("expected unavailable for ICR=0")
	}
	if _, ok := computeICRReferenceBolus(83.7, 143.0, 110.0, 9.0, 0.0, 0.0); ok {
		t.Errorf("expected unavailable for CF=0")
	}
	if _, ok := computeICRReferenceBolus(83.7, 0.0, 110.0, 9.0, 29.0, 0.0); ok {
		t.Errorf("expected unavailable for BG=0")
	}
}

// TestOptimizeHTTPReferenceDeltaRefreshedAfterSmoothing verifies the
// finalization trap from the plan (§5): delta_from_ref_u must be recomputed
// from the FINAL post-smoothing schedule, never from the raw solver total.
// Two calculations with different posterior doses force the EMA dose-smoothing
// path to rescale the schedule between the raw result and the response.
func TestOptimizeHTTPReferenceDeltaRefreshedAfterSmoothing(t *testing.T) {
	setupTestDB(t)
	invalidateOptCache()
	t.Cleanup(invalidateOptCache)
	seedChampionParamsForSyncTest(t)

	fixedNow := time.Date(2026, 12, 5, 12, 1, 0, 0, time.UTC)
	origNowUTC := nowUTC
	nowUTC = func() time.Time { return fixedNow }
	t.Cleanup(func() { nowUTC = origNowUTC })

	if _, err := db.Exec(`INSERT INTO basal_rates (timestamp, rate_u_hr) VALUES (?, ?)`,
		fixedNow.Add(-9*time.Hour).Format("2006-01-02 15:04:05"), 1.05); err != nil {
		t.Fatalf("seed basal: %v", err)
	}
	if err := LogBGReading(fixedNow.Add(-141*time.Minute), 131.0, "fingerstick", "Manual"); err != nil {
		t.Fatalf("LogBGReading 131: %v", err)
	}
	if err := LogBGReading(fixedNow.Add(-1*time.Minute), 143.0, "fingerstick", "Manual"); err != nil {
		t.Fatalf("LogBGReading 143: %v", err)
	}
	for _, kv := range []struct {
		key   string
		value float64
	}{{"icr", 9.0}, {"cf", 29.0}, {"target_bg", 110.0}} {
		if _, err := db.Exec(`INSERT OR REPLACE INTO user_settings (key, value) VALUES (?, ?)`, kv.key, kv.value); err != nil {
			t.Fatalf("set user setting %s: %v", kv.key, err)
		}
	}

	handler := enableCORS(buildAPIMux())
	req := OptimizeRequest{
		Weight:       81.87,
		CarbsG:       83.7,
		FatG:         18.9,
		InfusionSite: "Abdomen",
		ModelType:    "stubbington",
		EnableLSTM:   false,
	}

	resp1 := runOptimizeHTTP(t, handler, req)
	if resp1.RefBolusU == nil || resp1.DeltaFromRefU == nil {
		t.Fatalf("first response missing reference fields: %v/%v", resp1.RefBolusU, resp1.DeltaFromRefU)
	}

	// Log a fresh, higher fingerstick: the DB fingerprint changes (cache
	// miss), the posterior dose changes, and doseHistory now holds two entries
	// so the EMA smoothing path can rescale the returned schedule.
	if err := LogBGReading(fixedNow, 160.0, "fingerstick", "Manual"); err != nil {
		t.Fatalf("LogBGReading 160: %v", err)
	}
	resp2 := runOptimizeHTTP(t, handler, req)
	if resp2.RefBolusU == nil || resp2.DeltaFromRefU == nil {
		t.Fatalf("second response missing reference fields: %v/%v", resp2.RefBolusU, resp2.DeltaFromRefU)
	}

	finalTotal := resp2.DoseSchedule.TotalUnits()
	if finalTotal == 0 {
		finalTotal = resp2.BolusPlan.ImmediateUnits + resp2.BolusPlan.DelayedUnits
	}
	if math.Abs(*resp2.DeltaFromRefU-(finalTotal-*resp2.RefBolusU)) > 1e-9 {
		t.Errorf("delta_from_ref_u = %.4f is stale: want final schedule total (%.4f) - ref (%.4f) = %.4f",
			*resp2.DeltaFromRefU, finalTotal, *resp2.RefBolusU, finalTotal-*resp2.RefBolusU)
	}
}
