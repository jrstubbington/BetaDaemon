package main

// Regression tests for the MODEL COHERENCE safety gate recovery path.
//
// The 6h rolling RMSE hard-lock ("SAFETY CHECK: MODEL COHERENCE BLOCKED")
// previously dead-locked dosing even immediately after the user logged the
// fresh fingerstick the lock message asks for: stale pre-re-anchor residuals
// kept the window RMSE above 35.0 mg/dL for hours. These tests pin the fix:
//
//  1. A fresh fingerstick (<= freshFingerstickReanchorMin old) downgrades the
//     stale RMSE breach to a soft warning so dosing is restored.
//  2. Without a fresh fingerstick, the breach remains a hard lock (fresh CGM
//     ticks alone do not clear genuine model divergence).

import (
	"strings"
	"testing"
	"time"
)

func TestAssessRMSECoherenceGate(t *testing.T) {
	// Below threshold: coherent, no reason, no soft warning.
	blocked, reason, soft := assessRMSECoherence(20.0, false)
	if blocked || reason != "" || soft != "" {
		t.Fatalf("below-threshold RMSE must be coherent, got blocked=%v reason=%q soft=%q", blocked, reason, soft)
	}

	// Breach without a fresh fingerstick: hard lock with the legacy message.
	blocked, reason, soft = assessRMSECoherence(48.2, false)
	if !blocked {
		t.Fatalf("RMSE breach without fresh fingerstick must hard-lock")
	}
	if soft != "" {
		t.Fatalf("hard lock must not carry a soft warning, got %q", soft)
	}
	if !strings.Contains(reason, "exceeds the safety threshold") {
		t.Fatalf("unexpected hard-lock reason: %q", reason)
	}

	// Breach with a fresh fingerstick: downgraded to a soft warning.
	blocked, reason, soft = assessRMSECoherence(48.2, true)
	if blocked {
		t.Fatalf("fresh fingerstick must downgrade the RMSE breach instead of hard-locking, reason=%q", reason)
	}
	if reason != "" {
		t.Fatalf("downgraded breach must not report a hard-lock reason, got %q", reason)
	}
	if !strings.Contains(soft, "re-anchors the model") {
		t.Fatalf("soft warning must explain the fresh-BG re-anchor, got %q", soft)
	}
}

func TestHasFreshFingerstickWindow(t *testing.T) {
	setupTestDB(t)
	now := time.Now().UTC().Truncate(time.Second)

	// No readings at all: no fresh fingerstick.
	if hasFreshFingerstick(now, 30.0) {
		t.Fatalf("expected no fresh fingerstick on an empty bg_readings table")
	}

	// Fresh CGM ticks only: CGM never counts as a re-anchor.
	if err := LogBGReading(now.Add(-5*time.Minute), 150.0, "cgm", "Flat"); err != nil {
		t.Fatalf("LogBGReading cgm: %v", err)
	}
	if hasFreshFingerstick(now, 30.0) {
		t.Fatalf("fresh CGM tick must not count as a fresh fingerstick re-anchor")
	}

	// Fresh fingerstick alongside newer CGM: re-anchor detected even though
	// the newest reading is a CGM tick.
	if err := LogBGReading(now.Add(-10*time.Minute), 152.0, "fingerstick", "Manual"); err != nil {
		t.Fatalf("LogBGReading fingerstick: %v", err)
	}
	if err := LogBGReading(now.Add(-3*time.Minute), 151.0, "cgm", "Flat"); err != nil {
		t.Fatalf("LogBGReading newer cgm: %v", err)
	}
	if !hasFreshFingerstick(now, 30.0) {
		t.Fatalf("fresh fingerstick within the window must be detected even with newer CGM ticks")
	}

	// A "now" whose window ends before the fingerstick: no re-anchor (the
	// reading is stale relative to that window).
	if hasFreshFingerstick(now.Add(-3*time.Hour), 30.0) {
		t.Fatalf("fingerstick outside the re-anchor window must not count")
	}

	// Censored HI meter reading: never a re-anchor (it is not a numeric BG).
	if _, err := getDB().Exec(`DELETE FROM bg_readings`); err != nil {
		t.Fatalf("clear bg_readings: %v", err)
	}
	if err := LogBGReading(now.Add(-2*time.Minute), 601.0, "fingerstick_hi", "HI"); err != nil {
		t.Fatalf("LogBGReading fingerstick_hi: %v", err)
	}
	if hasFreshFingerstick(now, 30.0) {
		t.Fatalf("censored HI meter reading must not count as a fresh re-anchor")
	}
}

func TestFreshFingerstickDowngradesRMSECoherenceLock(t *testing.T) {
	setupTestDB(t)
	invalidateOptCache()
	t.Cleanup(invalidateOptCache)
	seedChampionParamsForSyncTest(t)

	now := time.Now().UTC().Truncate(5 * time.Minute)
	// Same bad-site fixture shape as TestCoherenceRMSEIgnoresExcludedTimestamps:
	// anchor reading, phantom bolus, bad-site hyperglycemia spike, then flat
	// post-change CGM. The 6h window RMSE stays above 35 mg/dL.
	if err := LogBGReading(now.Add(-5*time.Hour), 120.0, "cgm", "Flat"); err != nil {
		t.Fatalf("LogBGReading anchor: %v", err)
	}
	if err := LogInsulinWithTime(now.Add(-3*time.Hour), 6.0, "rapid"); err != nil {
		t.Fatalf("LogInsulinWithTime: %v", err)
	}
	for mins := 170; mins >= 120; mins -= 10 {
		if err := LogBGReading(now.Add(-time.Duration(mins)*time.Minute), 320.0, "cgm", "DoubleUp"); err != nil {
			t.Fatalf("LogBGReading spike: %v", err)
		}
	}
	for mins := 60; mins >= 5; mins -= 5 {
		if err := LogBGReading(now.Add(-time.Duration(mins)*time.Minute), 315.0, "cgm", "Flat"); err != nil {
			t.Fatalf("LogBGReading post-change: %v", err)
		}
	}

	optReq := OptimizeRequest{
		Weight:       81.87,
		CarbsG:       40.0,
		InfusionSite: "Abdomen",
		ModelType:    "stubbington",
		EnableLSTM:   false,
	}

	// 1. CGM-only: the stale RMSE breach remains a hard lock. Fresh CGM ticks
	//    alone must not clear genuine model divergence.
	blockedResp, err := RunOptimization(optReq)
	if err != nil {
		t.Fatalf("RunOptimization before fingerstick: %v", err)
	}
	if blockedResp.IsCoherent {
		t.Fatalf("expected IsCoherent=false on stale RMSE breach without a fresh fingerstick")
	}
	if blockedResp.CoherenceSoftWarning != "" {
		t.Fatalf("hard lock must not carry a soft warning, got %q", blockedResp.CoherenceSoftWarning)
	}

	// 2. Log the fresh fingerstick the lock message asks for. The stale 6h
	//    residuals do not disappear, but the meter reading re-anchors the
	//    model, so the breach is downgraded to a soft warning and dosing is
	//    restored instead of dead-locking the user for hours.
	if err := LogBGReading(now.Add(-10*time.Minute), 315.0, "fingerstick", "Manual"); err != nil {
		t.Fatalf("LogBGReading fresh fingerstick: %v", err)
	}
	invalidateOptCache()

	recoveredResp, err := RunOptimization(optReq)
	if err != nil {
		t.Fatalf("RunOptimization after fresh fingerstick: %v", err)
	}
	if !recoveredResp.IsCoherent {
		t.Fatalf("fresh fingerstick must downgrade the 6h RMSE breach instead of dead-locking, reason=%q", recoveredResp.CoherenceReason)
	}
	if recoveredResp.CoherenceSoftWarning == "" {
		t.Fatalf("expected a soft warning describing the downgraded RMSE breach")
	}
	// Dosing must actually be restored (non-zero plan at 315 mg/dL), not just
	// flagged coherent.
	if recoveredResp.BolusPlan.ImmediateUnits <= 0 && recoveredResp.BolusPlan.DelayedUnits <= 0 {
		t.Fatalf("expected a non-zero recommended plan after fresh-BG re-anchor, got %+v", recoveredResp.BolusPlan)
	}
}
