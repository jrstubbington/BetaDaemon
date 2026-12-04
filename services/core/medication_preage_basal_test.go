package main

import (
	"testing"
	"time"

	"betadaemon/core/filter"
	"betadaemon/core/model/stubbington"
)

// seedFingerstickHistory inserts dense fingerstick BG readings covering the
// last ~8 hours so BuildLiveEnKFSnapshot has an anchored replay window.
func seedFingerstickHistory(t *testing.T, now time.Time) {
	t.Helper()
	for i := 0; i <= 16; i++ {
		ts := now.Add(-time.Duration(i) * 30 * time.Minute)
		if err := LogBGReading(ts, 140.0+float64(i%3)*5.0, "fingerstick", "Manual"); err != nil {
			t.Fatalf("LogBGReading: %v", err)
		}
	}
}

// TestLiveSnapshotPreAgesHistoricalXRDose verifies that an Adderall XR dose
// logged 24-48h before the replay start is decayed through the sympathetic PK
// subsystem instead of being dumped fresh into the first replay bucket.
// A fresh injection would set StateSympXRTimer=240 and load the gut depots
// with half the dose each; after 36h all residual states must be near zero.
func TestLiveSnapshotPreAgesHistoricalXRDose(t *testing.T) {
	setupTestDB(t)
	now := time.Now().UTC()
	seedFingerstickHistory(t, now)

	if err := LogMedicationDose(now.Add(-36*time.Hour), "adderall_xr", 20.0, "morning dose"); err != nil {
		t.Fatalf("LogMedicationDose: %v", err)
	}

	snap, err := BuildLiveEnKFSnapshot(81.87, nil, now)
	if err != nil {
		t.Fatalf("BuildLiveEnKFSnapshot: %v", err)
	}
	if snap.EnKF == nil || len(snap.EnKF.Models) == 0 {
		t.Fatalf("snapshot has no EnKF ensemble")
	}
	for i, sm := range snap.EnKF.Models {
		if got := sm.State[stubbington.StateSympXRTimer]; got >= 240.0 {
			t.Errorf("member %d: 36h-old XR dose injected fresh into bucket 0 (XRTimer=%.1f, want < 240)", i, got)
		}
		if got := sm.State[stubbington.StateSympGutIR]; got > 1.0 {
			t.Errorf("member %d: undecayed IR gut depot %.3f mg (fresh 20mg XR would load ~10mg)", i, got)
		}
		if got := sm.State[stubbington.StateSympGutXR]; got > 1.0 {
			t.Errorf("member %d: undecayed XR gut depot %.3f mg (fresh 20mg XR would load ~10mg)", i, got)
		}
		// Amphetamine's long elimination half-life leaves a small residual plasma
		// tail after 36h (that is precisely what pre-aging must capture); it must
		// nonetheless be far below the ~10mg gut loading a fresh dump would create.
		if got := sm.State[stubbington.StateSympPlasma]; got > 5.0 {
			t.Errorf("member %d: residual stimulant plasma %.3f mg after 36h, want < 5 (decayed tail)", i, got)
		}
	}
}

// TestLiveSnapshotInjectsRecentDoseAtItsBucket is the positive control for the
// pre-aging fix: a dose logged inside the replay window must still be injected
// (at its own timestamp), not silently dropped.
func TestLiveSnapshotInjectsRecentDoseAtItsBucket(t *testing.T) {
	setupTestDB(t)
	now := time.Now().UTC()
	seedFingerstickHistory(t, now)

	if err := LogMedicationDose(now.Add(-30*time.Minute), "adderall_xr", 20.0, "recent dose"); err != nil {
		t.Fatalf("LogMedicationDose: %v", err)
	}

	snap, err := BuildLiveEnKFSnapshot(81.87, nil, now)
	if err != nil {
		t.Fatalf("BuildLiveEnKFSnapshot: %v", err)
	}
	if snap.EnKF == nil || len(snap.EnKF.Models) == 0 {
		t.Fatalf("snapshot has no EnKF ensemble")
	}
	for i, sm := range snap.EnKF.Models {
		if got := sm.State[stubbington.StateSympGutIR] + sm.State[stubbington.StateSympGutXR]; got < 5.0 {
			t.Errorf("member %d: recent 20mg XR dose missing from gut depots (IR+XR=%.3f mg, want > 5)", i, got)
		}
	}
}

// TestZeroBasalSuspensionPreservedEndToEnd verifies a 0.0 U/hr pump suspension
// survives the full pipeline: DB storage -> queryHistoryBucketRange -> EnKF
// PredictStep -> SetBasalRate(0.0). Negative (corrupt) rates are still rejected.
func TestZeroBasalSuspensionPreservedEndToEnd(t *testing.T) {
	setupTestDB(t)
	now := time.Now().UTC()

	exec := func(q string, args ...interface{}) {
		t.Helper()
		if _, err := db.Exec(q, args...); err != nil {
			t.Fatalf("exec %q: %v", q, err)
		}
	}
	// Historical positive basal, then a true 0.0 U/hr suspension 2h ago.
	exec(`INSERT INTO basal_rates (timestamp, rate_u_hr) VALUES (?, 1.05)`,
		now.Add(-6*time.Hour).UTC().Format("2006-01-02 15:04:05"))
	exec(`INSERT INTO basal_rates (timestamp, rate_u_hr) VALUES (?, 0.0)`,
		now.Add(-2*time.Hour).UTC().Format("2006-01-02 15:04:05"))

	lastMeal := now.Add(-8 * time.Hour)
	bucket := now.Add(-1 * time.Hour)
	step := queryHistoryBucketRange(getDB(), bucket, bucket.Add(5*time.Minute), &lastMeal)
	if step.BasalRateUHr != 0.0 {
		t.Fatalf("BasalRateUHr = %.4f, want 0.0 (suspension must not fall back to the older positive rate)", step.BasalRateUHr)
	}

	// EnKF replay must pass the suspension through to SetBasalRate(0.0)
	// instead of silently keeping the constructor's positive basal rate.
	enkf := filter.NewEnKF(81.87, 1.05, 360.0, 120.0, FetchChampionParameters(), false)
	enkf.PredictStep(step, bucket, 0)
	for i, sm := range enkf.Models {
		if sm.BasalRateUHr != 0.0 {
			t.Errorf("member %d: BasalRateUHr = %.4f after suspension step, want 0.0", i, sm.BasalRateUHr)
		}
	}

	// Negative (corrupt) rates are still rejected: a negative latest entry must
	// fall back to the oldest positive basal rate rather than poison the replay.
	exec(`INSERT INTO basal_rates (timestamp, rate_u_hr) VALUES (?, -0.5)`,
		now.Add(-45*time.Minute).UTC().Format("2006-01-02 15:04:05"))
	negBucket := now.Add(-20 * time.Minute)
	step = queryHistoryBucketRange(getDB(), negBucket, negBucket.Add(5*time.Minute), &lastMeal)
	if step.BasalRateUHr != 1.05 {
		t.Errorf("BasalRateUHr = %.4f after latest negative entry, want fallback to oldest positive rate 1.05", step.BasalRateUHr)
	}
}
