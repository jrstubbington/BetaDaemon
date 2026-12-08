package main

import (
	"encoding/json"
	"math"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"betadaemon/core/model/stubbington"
)

func TestExtractFluxRatesFastingNearZero(t *testing.T) {
	m := stubbington.NewStubbingtonModel(81.87, 1.0, 360.0, 110.0)
	m.InitializeFastingState()

	carbPull, insulinPull := ExtractFluxRatesMgDlMin(m)
	if carbPull != 0 {
		t.Errorf("fasting carbPull = %.4f, want 0", carbPull)
	}
	if insulinPull >= fluxBalancedNetThreshold {
		t.Errorf("fasting insulinPull = %.4f, want < %.2f", insulinPull, fluxBalancedNetThreshold)
	}
	if math.Abs(carbPull-insulinPull) >= fluxBalancedNetThreshold {
		t.Errorf("fasting |net| = %.4f, want < %.2f", math.Abs(carbPull-insulinPull), fluxBalancedNetThreshold)
	}
}

func TestSummarizeFluxTimelineScenarios(t *testing.T) {
	base := time.Date(2026, 12, 8, 4, 0, 0, 0, time.UTC)

	t.Run("quiet fasting balanced", func(t *testing.T) {
		pts := []FluxPoint{
			MakeFluxPoint(base.Add(-10*time.Minute), -10, 0, 0.01),
			MakeFluxPoint(base, 0, 0, 0.01),
			MakeFluxPoint(base.Add(30*time.Minute), 30, 0, 0.02),
			MakeFluxPoint(base.Add(60*time.Minute), 60, 0.03, 0.01),
		}
		sum := SummarizeFluxTimeline(pts)
		if sum.Leader != "balanced" {
			t.Errorf("leader = %q, want balanced", sum.Leader)
		}
		if sum.CrossoverAt != "" {
			t.Errorf("crossover_at = %q, want empty", sum.CrossoverAt)
		}
		if sum.PeakCarbAt != "" || sum.PeakInsulinAt != "" {
			t.Errorf("expected empty peaks for quiet state, got carb=%q insulin=%q", sum.PeakCarbAt, sum.PeakInsulinAt)
		}
	})

	t.Run("insulin leading with carb crossover", func(t *testing.T) {
		pts := []FluxPoint{
			MakeFluxPoint(base.Add(-10*time.Minute), -10, 0.0, 0.90),
			MakeFluxPoint(base, 0, 0.15, 0.85),
			MakeFluxPoint(base.Add(15*time.Minute), 15, 0.50, 0.70),
			MakeFluxPoint(base.Add(30*time.Minute), 30, 0.75, 0.72), // first net > 0 (+0.03), before decisive >= 0.10
			MakeFluxPoint(base.Add(40*time.Minute), 40, 1.10, 0.65), // decisive net = +0.45
			MakeFluxPoint(base.Add(60*time.Minute), 60, 1.35, 0.50),
		}
		sum := SummarizeFluxTimeline(pts)
		if sum.Leader != "insulin" {
			t.Errorf("leader = %q, want insulin", sum.Leader)
		}
		wantCrossover := base.Add(30 * time.Minute).Format(time.RFC3339)
		if sum.CrossoverAt != wantCrossover {
			t.Errorf("crossover_at = %q, want %q", sum.CrossoverAt, wantCrossover)
		}
		if sum.PeakCarbAt != base.Add(60*time.Minute).Format(time.RFC3339) {
			t.Errorf("peak_carb_at = %q, want +60m", sum.PeakCarbAt)
		}
		if sum.PeakInsulinAt != base.Format(time.RFC3339) {
			t.Errorf("peak_insulin_at = %q, want 0m", sum.PeakInsulinAt)
		}
	})

	t.Run("carbs leading with insulin overtaking", func(t *testing.T) {
		pts := []FluxPoint{
			MakeFluxPoint(base, 0, 1.20, 0.40),
			MakeFluxPoint(base.Add(20*time.Minute), 20, 0.65, 0.68), // first negative (-0.03)
			MakeFluxPoint(base.Add(35*time.Minute), 35, 0.40, 0.80), // decisive negative (-0.40)
		}
		sum := SummarizeFluxTimeline(pts)
		if sum.Leader != "carbs" {
			t.Errorf("leader = %q, want carbs", sum.Leader)
		}
		wantCrossover := base.Add(20 * time.Minute).Format(time.RFC3339)
		if sum.CrossoverAt != wantCrossover {
			t.Errorf("crossover_at = %q, want %q", sum.CrossoverAt, wantCrossover)
		}
	})

	t.Run("balanced now then insulin leads then carbs overtake", func(t *testing.T) {
		pts := []FluxPoint{
			MakeFluxPoint(base, 0, 0.02, 0.03),
			MakeFluxPoint(base.Add(15*time.Minute), 15, 0.05, 0.55), // insulin takes lead
			MakeFluxPoint(base.Add(45*time.Minute), 45, 0.95, 0.40), // carbs overtake
		}
		sum := SummarizeFluxTimeline(pts)
		if sum.Leader != "balanced" {
			t.Errorf("leader = %q, want balanced", sum.Leader)
		}
		wantCrossover := base.Add(45 * time.Minute).Format(time.RFC3339)
		if sum.CrossoverAt != wantCrossover {
			t.Errorf("crossover_at = %q, want %q", sum.CrossoverAt, wantCrossover)
		}
	})

	t.Run("pure decay to zero does not fabricate crossover", func(t *testing.T) {
		pts := []FluxPoint{
			MakeFluxPoint(base, 0, 0.0, 0.80),
			MakeFluxPoint(base.Add(60*time.Minute), 60, 0.0, 0.20),
			MakeFluxPoint(base.Add(180*time.Minute), 180, 0.0, 0.01),
		}
		sum := SummarizeFluxTimeline(pts)
		if sum.Leader != "insulin" {
			t.Errorf("leader = %q, want insulin", sum.Leader)
		}
		if sum.CrossoverAt != "" {
			t.Errorf("crossover_at = %q, want empty on pure decay", sum.CrossoverAt)
		}
	})

	t.Run("small noise jitter around zero does not trigger false crossover", func(t *testing.T) {
		pts := []FluxPoint{
			MakeFluxPoint(base, 0, 0.03, 0.01),
			MakeFluxPoint(base.Add(15*time.Minute), 15, 0.01, 0.04),
			MakeFluxPoint(base.Add(30*time.Minute), 30, 0.04, 0.01),
			MakeFluxPoint(base.Add(45*time.Minute), 45, 0.00, 0.03),
		}
		sum := SummarizeFluxTimeline(pts)
		if sum.Leader != "balanced" {
			t.Errorf("leader = %q, want balanced", sum.Leader)
		}
		if sum.CrossoverAt != "" {
			t.Errorf("crossover_at = %q, want empty on jitter", sum.CrossoverAt)
		}
	})
}

func fetchCurrentStateForFluxTest(t *testing.T) CurrentStateResponse {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/api/state/current?tz_offset=360", nil)
	rec := httptest.NewRecorder()
	handleGetCurrentState(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/state/current status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var resp CurrentStateResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode /api/state/current: %v", err)
	}
	return resp
}

func findFluxAtOffset(points []FluxPoint, offsetMin int) (FluxPoint, bool) {
	for _, pt := range points {
		if pt.OffsetMin == offsetMin {
			return pt, true
		}
	}
	return FluxPoint{}, false
}

func TestCurrentStateFluxTimelineQuietFasting(t *testing.T) {
	setupTestDB(t)
	fixedNow := time.Date(2026, 12, 8, 4, 0, 0, 0, time.UTC)
	origNow := nowUTC
	nowUTC = func() time.Time { return fixedNow }
	t.Cleanup(func() {
		nowUTC = origNow
		invalidateLiveSnapshotCache()
	})
	invalidateLiveSnapshotCache()

	// Seed 2 hours of flat CGM so history (-60m) and now (0m) are populated.
	for m := -120; m <= 0; m += 5 {
		if err := LogBGReading(fixedNow.Add(time.Duration(m)*time.Minute), 112.0, "cgm", "Flat"); err != nil {
			t.Fatalf("LogBGReading(%d): %v", m, err)
		}
	}

	resp := fetchCurrentStateForFluxTest(t)
	if resp.FluxSummary == nil {
		t.Fatalf("expected flux_summary in /api/state/current response")
	}
	if resp.FluxSummary.Leader != "balanced" {
		t.Errorf("quiet leader = %q, want balanced", resp.FluxSummary.Leader)
	}
	if resp.FluxSummary.CrossoverAt != "" {
		t.Errorf("quiet crossover_at = %q, want empty", resp.FluxSummary.CrossoverAt)
	}

	if len(resp.FluxTimeline) == 0 {
		t.Fatalf("expected non-empty flux_timeline")
	}
	nowPt, ok := findFluxAtOffset(resp.FluxTimeline, 0)
	if !ok {
		t.Fatalf("expected offset_min=0 in flux_timeline")
	}
	if nowPt.CarbPullMgDlMin > 0.05 || nowPt.InsulinPullMgDlMin >= fluxBalancedNetThreshold {
		t.Errorf("quiet now flux too large: %+v", nowPt)
	}
	if _, ok := findFluxAtOffset(resp.FluxTimeline, 240); !ok {
		t.Errorf("expected offset_min=+240 in flux_timeline")
	}
	if _, ok := findFluxAtOffset(resp.FluxTimeline, -60); !ok {
		t.Errorf("expected offset_min=-60 in flux_timeline")
	}
}

func TestCurrentStateFluxTimelineInsulinLeading(t *testing.T) {
	setupTestDB(t)
	fixedNow := time.Date(2026, 12, 8, 4, 0, 0, 0, time.UTC)
	origNow := nowUTC
	nowUTC = func() time.Time { return fixedNow }
	t.Cleanup(func() {
		nowUTC = origNow
		invalidateLiveSnapshotCache()
	})
	invalidateLiveSnapshotCache()

	for m := -120; m <= 0; m += 5 {
		if err := LogBGReading(fixedNow.Add(time.Duration(m)*time.Minute), 155.0, "cgm", "Flat"); err != nil {
			t.Fatalf("LogBGReading(%d): %v", m, err)
		}
	}
	if err := LogInsulinWithTime(fixedNow.Add(-30*time.Minute), 5.0, "bolus"); err != nil {
		t.Fatalf("LogInsulinWithTime: %v", err)
	}

	resp := fetchCurrentStateForFluxTest(t)
	if resp.FluxSummary == nil {
		t.Fatalf("expected flux_summary")
	}
	if resp.FluxSummary.Leader != "insulin" {
		t.Errorf("insulin-leading leader = %q, want insulin", resp.FluxSummary.Leader)
	}
	if resp.FluxSummary.PeakInsulinAt == "" {
		t.Errorf("expected peak_insulin_at to be populated")
	}
	if resp.FluxSummary.CrossoverAt != "" {
		t.Errorf("expected no crossover without meal, got %q", resp.FluxSummary.CrossoverAt)
	}
	nowPt, ok := findFluxAtOffset(resp.FluxTimeline, 0)
	if !ok {
		t.Fatalf("missing offset_min=0")
	}
	if nowPt.CarbPullMgDlMin != 0 {
		t.Errorf("expected carb_pull=0, got %.4f", nowPt.CarbPullMgDlMin)
	}
	if nowPt.InsulinPullMgDlMin < 0.25 || nowPt.NetFluxMgDlMin > -0.25 {
		t.Errorf("expected strong negative insulin pull at now, got %+v", nowPt)
	}
}

func TestCurrentStateFluxTimelineCarbSurge(t *testing.T) {
	setupTestDB(t)
	fixedNow := time.Date(2026, 12, 8, 4, 0, 0, 0, time.UTC)
	origNow := nowUTC
	nowUTC = func() time.Time { return fixedNow }
	t.Cleanup(func() {
		nowUTC = origNow
		invalidateLiveSnapshotCache()
	})
	invalidateLiveSnapshotCache()

	for m := -120; m <= 0; m += 5 {
		if err := LogBGReading(fixedNow.Add(time.Duration(m)*time.Minute), 118.0, "cgm", "Flat"); err != nil {
			t.Fatalf("LogBGReading(%d): %v", m, err)
		}
	}
	if err := LogMealWithTime(fixedNow.Add(-25*time.Minute), "Fast Carbs", 65.0, 2.0, 5.0, 35.0, 1.0, 80); err != nil {
		t.Fatalf("LogMealWithTime: %v", err)
	}

	resp := fetchCurrentStateForFluxTest(t)
	if resp.FluxSummary == nil {
		t.Fatalf("expected flux_summary")
	}
	if resp.FluxSummary.Leader != "carbs" {
		t.Errorf("carb-surge leader = %q, want carbs", resp.FluxSummary.Leader)
	}
	if resp.FluxSummary.PeakCarbAt == "" {
		t.Errorf("expected peak_carb_at to be populated")
	}
	nowPt, ok := findFluxAtOffset(resp.FluxTimeline, 0)
	if !ok {
		t.Fatalf("missing offset_min=0")
	}
	if nowPt.CarbPullMgDlMin < 0.30 || nowPt.NetFluxMgDlMin < 0.20 {
		t.Errorf("expected positive carb surge at now, got %+v", nowPt)
	}
}

func TestCurrentStateFluxTimelinePreBolusCrossover(t *testing.T) {
	setupTestDB(t)
	fixedNow := time.Date(2026, 12, 8, 4, 0, 0, 0, time.UTC)
	origNow := nowUTC
	nowUTC = func() time.Time { return fixedNow }
	t.Cleanup(func() {
		nowUTC = origNow
		invalidateLiveSnapshotCache()
	})
	invalidateLiveSnapshotCache()

	for m := -120; m <= 0; m += 5 {
		if err := LogBGReading(fixedNow.Add(time.Duration(m)*time.Minute), 130.0, "cgm", "Flat"); err != nil {
			t.Fatalf("LogBGReading(%d): %v", m, err)
		}
	}
	// Pre-bolus 3.5U 35m ago so insulin leads strongly at now, followed by a large meal at now+10m
	// so carb absorption later overtakes insulin pull and flips net flux positive.
	if err := LogInsulinWithTime(fixedNow.Add(-35*time.Minute), 3.5, "bolus"); err != nil {
		t.Fatalf("LogInsulinWithTime: %v", err)
	}
	if err := LogMealWithTime(fixedNow.Add(10*time.Minute), "Pasta Dinner", 90.0, 20.0, 25.0, 12.0, 4.0, 60); err != nil {
		t.Fatalf("LogMealWithTime: %v", err)
	}

	resp := fetchCurrentStateForFluxTest(t)
	if resp.FluxSummary == nil {
		t.Fatalf("expected flux_summary")
	}
	if resp.FluxSummary.Leader != "insulin" {
		t.Errorf("pre-bolus leader = %q, want insulin", resp.FluxSummary.Leader)
	}
	if resp.FluxSummary.CrossoverAt == "" {
		t.Errorf("expected crossover_at when meal overtakes pre-bolus insulin")
	}
	if resp.FluxSummary.PeakCarbAt == "" || resp.FluxSummary.PeakInsulinAt == "" {
		t.Errorf("expected both peak_carb_at and peak_insulin_at, got %+v", resp.FluxSummary)
	}
}
