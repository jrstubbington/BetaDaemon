package optimizer

import (
	"math"
	"testing"
)

func TestTryStartAblationStudySingleFlight(t *testing.T) {
	ReleaseAblationStudyLock()

	ok1, snap1 := TryStartAblationStudy()
	if !ok1 || !snap1.Running {
		t.Fatalf("first TryStartAblationStudy() = (%v, running=%v), want (true, true)", ok1, snap1.Running)
	}
	ok2, snap2 := TryStartAblationStudy()
	if ok2 || !snap2.Running {
		t.Fatalf("concurrent TryStartAblationStudy() = (%v, running=%v), want (false, true)", ok2, snap2.Running)
	}
	ReleaseAblationStudyLock()
	if got := GetAblationProgress(); got.Running {
		t.Fatalf("expected Running=false after ReleaseAblationStudyLock")
	}
}

func TestRunAblationStudyWithConfigStubbington80(t *testing.T) {
	ReleaseAblationStudyLock()
	defer ReleaseAblationStudyLock()

	// Build a 24-hour synthetic timeline so extractCaseStudies yields valid meal/fasting windows.
	params := DefaultStubbingtonParams()
	history := generateSyntheticTimeline(24, params, false, 1.0, 17)

	saved := 0
	results := RunAblationStudyWithConfig(
		81.87,
		history,
		params,
		nil,
		AutoBasalConfig{AdaptiveBasalRateUHr: 1.0, MaxAutoBasalRateUHr: 6.0, TargetBG: 110.0},
		nil,
		func(r AblationStudyResult) error {
			saved++
			return nil
		},
		func(preds, actuals []float64, dtMinutes float64) (float64, float64, float64, float64, float64) {
			return 55.0, 75.0, 50.0, 60.0, 55.0
		},
	)

	const wantTotal = 80 // 1 prod + 12 singles + 66 pairs + 1 published Dalla Man 2014 ref
	if len(results) != wantTotal {
		t.Fatalf("got %d results, want %d", len(results), wantTotal)
	}
	if saved != wantTotal {
		t.Errorf("checkpointed %d results, want %d", saved, wantTotal)
	}
	if results[0].ConfigName != "All Features (Production)" {
		t.Errorf("results[0].ConfigName = %q, want All Features (Production)", results[0].ConfigName)
	}
	if results[len(results)-1].ConfigName != "Original Dalla Man 2014" {
		t.Errorf("last ConfigName = %q, want Original Dalla Man 2014", results[len(results)-1].ConfigName)
	}

	var singles, pairs int
	for _, r := range results {
		switch r.Depth {
		case 1:
			singles++
		case 2:
			pairs++
		}
		if math.IsNaN(r.RMSE) || math.IsInf(r.RMSE, 0) || r.RMSE <= 0 || r.RMSE >= 500 {
			t.Errorf("config %q produced invalid RMSE=%v", r.ConfigName, r.RMSE)
		}
		if r.CGEGAOverall != 55.0 {
			t.Errorf("config %q produced CGEGAOverall=%v, want 55.0", r.ConfigName, r.CGEGAOverall)
		}
	}
	if singles != 12 || pairs != 66 {
		t.Errorf("got singles=%d pairs=%d, want 12 and 66", singles, pairs)
	}

	prog := GetAblationProgress()
	if prog.Running {
		t.Errorf("expected Running=false on completion")
	}
	if prog.CompletedNum != wantTotal || prog.TotalConfigs != wantTotal {
		t.Errorf("progress = %d/%d, want %d/%d", prog.CompletedNum, prog.TotalConfigs, wantTotal, wantTotal)
	}
}
