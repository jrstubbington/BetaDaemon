package main

import (
	"database/sql"
	"math"
	"os"
	"testing"
	"time"

	_ "github.com/mattn/go-sqlite3"
)

func seedCalibrationTestDB(t *testing.T, base time.Time, includeFutureLeak bool) *sql.DB {
	t.Helper()
	setupTestDB(t)
	seedChampionParamsForSyncTest(t)

	// Readings at +0m (warm-start), +35m, +125m (excluded site_leak), +160m, +370m (>180m gap)
	readings := []struct {
		offsetMin int
		val       float64
	}{
		{0, 125.0},
		{35, 130.0},
		{125, 290.0},
		{160, 148.0},
		{370, 118.0},
	}
	for _, r := range readings {
		if err := LogBGReading(base.Add(time.Duration(r.offsetMin)*time.Minute), r.val, "fingerstick", "Manual"); err != nil {
			t.Fatalf("LogBGReading(+%dm): %v", r.offsetMin, err)
		}
	}
	if err := LogMealWithTime(base.Add(15*time.Minute), "Test Meal", 35.0, 10.0, 12.0, 2.0, 8.0, 55); err != nil {
		t.Fatalf("LogMealWithTime: %v", err)
	}
	if err := LogInsulinWithDuration(base.Add(10*time.Minute), 3.0, "rapid", 0); err != nil {
		t.Fatalf("LogInsulinWithDuration: %v", err)
	}
	if _, err := CreateExclusionWindow(base.Add(110*time.Minute), base.Add(140*time.Minute), "site_leak", "synthetic leak"); err != nil {
		t.Fatalf("CreateExclusionWindow: %v", err)
	}

	if includeFutureLeak {
		// Events well after EndUTC (+400m) must NEVER affect replay ending at +390m.
		if err := LogBGReading(base.Add(420*time.Minute), 540.0, "fingerstick", "Manual"); err != nil {
			t.Fatalf("future LogBGReading: %v", err)
		}
		if err := LogMealWithTime(base.Add(410*time.Minute), "Future Meal", 120.0, 30.0, 20.0, 0.0, 60.0, 80); err != nil {
			t.Fatalf("future LogMealWithTime: %v", err)
		}
	}
	return getDB()
}

func TestCalibrationBacktestSyntheticCausalityAndExclusions(t *testing.T) {
	base := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	endUTC := base.Add(390 * time.Minute)

	connNoFuture := seedCalibrationTestDB(t, base, false)
	res1, err := RunEnKFCalibrationBacktest(connNoFuture, CalibrationBacktestConfig{
		StartUTC:     base.Add(-30 * time.Minute),
		EndUTC:       endUTC,
		Weight:       81.87,
		SourceFilter: "fingerstick",
	})
	if err != nil {
		t.Fatalf("RunEnKFCalibrationBacktest(no future): %v", err)
	}

	if res1.WarmStartTime.IsZero() {
		t.Fatalf("expected non-zero WarmStartTime")
	}
	if res1.Overall.Count != 3 || res1.ExcludedCount != 1 {
		t.Fatalf("expected Count=3 valid + ExcludedCount=1, got Count=%d Excluded=%d (records=%d)",
			res1.Overall.Count, res1.ExcludedCount, len(res1.Records))
	}
	if math.IsNaN(res1.Overall.RMSE) || res1.Overall.MeanNIS <= 0 || res1.Overall.MeanCRPS < 0 {
		t.Errorf("invalid calibration summary stats: %+v", res1.Overall)
	}
	if res1.ByGapBucket["<=60m"].Count == 0 || res1.ByGapBucket[">180m"].Count == 0 {
		t.Errorf("expected both <=60m and >180m gap buckets populated, got %+v", res1.ByGapBucket)
	}

	// Re-run with injected post-EndUTC readings/meals: results must remain bit-identical.
	connWithFuture := seedCalibrationTestDB(t, base, true)
	res2, err := RunEnKFCalibrationBacktest(connWithFuture, CalibrationBacktestConfig{
		StartUTC:     base.Add(-30 * time.Minute),
		EndUTC:       endUTC,
		Weight:       81.87,
		SourceFilter: "fingerstick",
	})
	if err != nil {
		t.Fatalf("RunEnKFCalibrationBacktest(with future): %v", err)
	}
	if len(res1.Records) != len(res2.Records) || math.Float64bits(res1.Overall.MeanNIS) != math.Float64bits(res2.Overall.MeanNIS) {
		t.Fatalf("causality violation: future events mutated replay (NIS %.12f vs %.12f)",
			res1.Overall.MeanNIS, res2.Overall.MeanNIS)
	}
}

func TestMealReplayBacktestSyntheticComparison(t *testing.T) {
	setupTestDB(t)
	seedChampionParamsForSyncTest(t)

	t0 := time.Date(2026, 12, 2, 18, 0, 0, 0, time.UTC)
	// Recent 2.0U correction 2h before dinner + fingerstick 142 mg/dL 25m before dinner.
	if err := LogInsulinWithDuration(t0.Add(-2*time.Hour), 2.0, "rapid", 0); err != nil {
		t.Fatalf("LogInsulinWithDuration: %v", err)
	}
	if err := LogBGReading(t0.Add(-25*time.Minute), 142.0, "fingerstick", "Manual"); err != nil {
		t.Fatalf("LogBGReading: %v", err)
	}
	if err := LogMealWithTime(t0, "Slow High-Fat Soup", 30.0, 22.0, 16.0, 3.0, 4.0, 55); err != nil {
		t.Fatalf("LogMealWithTime: %v", err)
	}
	if err := LogInsulinWithDuration(t0.Add(-20*time.Minute), 4.0, "rapid", 0); err != nil {
		t.Fatalf("LogInsulinWithDuration(meal): %v", err)
	}

	res, err := RunMealReplayBacktest(getDB(), MealReplayConfig{
		StartUTC:      t0.Add(-15 * time.Minute),
		EndUTC:        t0.Add(15 * time.Minute),
		Weight:        81.87,
		MinCarbsG:     15.0,
		LookbackHours: 12,
		DeliveryMode:  "extended_wave",
	})
	if err != nil {
		t.Fatalf("RunMealReplayBacktest: %v", err)
	}
	if res.Summary.MealsReplayed != 1 || len(res.Records) != 1 {
		t.Fatalf("expected 1 replayed meal, got %d (skippedExcl=%d skippedNoBG=%d)",
			res.Summary.MealsReplayed, res.Summary.SkippedExcluded, res.Summary.SkippedNoRecentBG)
	}
	rec := res.Records[0]
	if rec.StochP10MinBG < 70.0 {
		t.Errorf("expected Stochastic CVaR-MPC + Guard to protect p10MinBG >= 70, got %.1f", rec.StochP10MinBG)
	}
	if rec.StochPreBolusMin > rec.DetPreBolusMin && rec.StochP10MinBG < rec.DetP10MinBG {
		t.Errorf("expected Stochastic CVaR-MPC to be at least as safe as Deterministic: stoch=(pb=%d, p10=%.1f) vs det=(pb=%d, p10=%.1f)",
			rec.StochPreBolusMin, rec.StochP10MinBG, rec.DetPreBolusMin, rec.DetP10MinBG)
	}
}

func TestAuditHistoricalEnKFCalibrationAndMealReplay(t *testing.T) {
	if os.Getenv("RUN_LIVE_DB_AUDIT") != "1" {
		t.Skip("set RUN_LIVE_DB_AUDIT=1 to run read-only audit against ../../data/betadaemon.db")
	}

	roConn, err := sql.Open("sqlite3", "file:../../data/betadaemon.db?mode=ro")
	if err != nil {
		t.Fatalf("open read-only live db: %v", err)
	}
	defer roConn.Close()

	// 1. Fingerstick era (Nov 29 22:00Z -> Dec 03 00:00Z)
	fsRes, err := RunEnKFCalibrationBacktest(roConn, CalibrationBacktestConfig{
		StartUTC:     time.Date(2026, 11, 29, 22, 0, 0, 0, time.UTC),
		EndUTC:       time.Date(2026, 12, 3, 0, 0, 0, 0, time.UTC),
		Weight:       81.87,
		SourceFilter: "fingerstick",
	})
	if err != nil {
		t.Fatalf("RunEnKFCalibrationBacktest(fingerstick): %v", err)
	}
	sFS := fsRes.Overall
	t.Logf("[AUDIT Fingerstick Era | n=%d excluded=%d warmStart=%s] RMSE=%.1f MAE=%.1f Bias=%+.1f | MeanNIS=%.2f MedNIS=%.2f P90NIS=%.2f NIS>4=%.0f%% | Cov[p10,p90]=%.1f%% Pred80=%.1f%% BelowP10=%.1f%% AboveP90=%.1f%% | PriorStd=%.1f TotalStd=%.1f Sharp=%.1f CRPS=%.1f Inflated=%.0f%% | HypoObs=%d DetectedP10=%d",
		sFS.Count, fsRes.ExcludedCount, fsRes.WarmStartTime.Format(time.RFC3339),
		sFS.RMSE, sFS.MAE, sFS.Bias,
		sFS.MeanNIS, sFS.MedianNIS, sFS.P90NIS, sFS.FracNISOver4*100,
		sFS.CoverageP10P90*100, sFS.CoveragePred80*100, sFS.BelowP10Rate*100, sFS.AboveP90Rate*100,
		sFS.MeanPriorStd, sFS.MeanTotalStd, sFS.MeanSharpness, sFS.MeanCRPS, sFS.InflatedRate*100,
		sFS.HypoObsCount, sFS.HypoDetectedP10Count)

	for _, lbl := range []string{"<=60m", "60-180m", ">180m"} {
		if b, ok := fsRes.ByGapBucket[lbl]; ok && b.Count > 0 {
			t.Logf("  [Gap %7s | n=%2d] RMSE=%.1f MAE=%.1f MeanNIS=%.2f Cov[p10,p90]=%.1f%% Pred80=%.1f%% PriorStd=%.1f CRPS=%.1f",
				lbl, b.Count, b.RMSE, b.MAE, b.MeanNIS, b.CoverageP10P90*100, b.CoveragePred80*100, b.MeanPriorStd, b.MeanCRPS)
		}
	}
	for _, r := range fsRes.Records {
		tag := "IN "
		if r.Excluded {
			tag = "EXC"
		} else if r.Diag.BelowP10 {
			tag = "LOW"
		} else if r.Diag.AboveP90 {
			tag = "HI "
		}
		t.Logf("  %s [%s gap=%4.0fm] obs=%5.1f prior=%5.1f [%5.1f..%5.1f] (std=%.1f tot=%.1f) innov=%+6.1f NIS=%5.2f infl=%v -> post=%5.1f ISM=%.2f",
			r.Timestamp.Format("01-02 15:04"),
			tag, r.MinutesSincePrevObs, r.Diag.ObsBG, r.Diag.PriorMean, r.Diag.PriorP10, r.Diag.PriorP90,
			r.Diag.PriorStd, r.Diag.TotalStd, r.Diag.Innovation, r.Diag.NIS, r.Diag.Inflated, r.Diag.PostMean, r.OnlineISM)
	}

	// 2. Representative 72h CGM era window (Jul 23 00:00Z -> Jul 26 00:00Z)
	cgmRes, err := RunEnKFCalibrationBacktest(roConn, CalibrationBacktestConfig{
		StartUTC:     time.Date(2026, 7, 23, 0, 0, 0, 0, time.UTC),
		EndUTC:       time.Date(2026, 7, 26, 0, 0, 0, 0, time.UTC),
		Weight:       81.87,
		SourceFilter: "cgm",
	})
	if err != nil {
		t.Fatalf("RunEnKFCalibrationBacktest(cgm): %v", err)
	}
	sCGM := cgmRes.Overall
	t.Logf("[AUDIT CGM Era 72h | n=%d excluded=%d] RMSE=%.1f MAE=%.1f Bias=%+.1f | MeanNIS=%.2f MedNIS=%.2f P90NIS=%.2f | Cov[p10,p90]=%.1f%% Pred80=%.1f%% | PriorStd=%.1f TotalStd=%.1f Sharp=%.1f CRPS=%.1f | HypoObs=%d DetectedP10=%d",
		sCGM.Count, cgmRes.ExcludedCount, sCGM.RMSE, sCGM.MAE, sCGM.Bias,
		sCGM.MeanNIS, sCGM.MedianNIS, sCGM.P90NIS,
		sCGM.CoverageP10P90*100, sCGM.CoveragePred80*100,
		sCGM.MeanPriorStd, sCGM.MeanTotalStd, sCGM.MeanSharpness, sCGM.MeanCRPS,
		sCGM.HypoObsCount, sCGM.HypoDetectedP10Count)

	// 3. Closed-loop meal replay backtest across the fingerstick era
	mealRes, err := RunMealReplayBacktest(roConn, MealReplayConfig{
		StartUTC:      time.Date(2026, 11, 29, 22, 0, 0, 0, time.UTC),
		EndUTC:        time.Date(2026, 12, 3, 0, 0, 0, 0, time.UTC),
		Weight:        81.87,
		MinCarbsG:     15.0,
		LookbackHours: 12,
		DeliveryMode:  "extended_wave",
	})
	if err != nil {
		t.Fatalf("RunMealReplayBacktest: %v", err)
	}
	ms := mealRes.Summary
	t.Logf("[AUDIT Meal Replay | replayed=%d skippedExcl=%d skippedNoBG=%d] ActualU=%.2f | Det(U=%.2f PB=%.1fm P10=%.1f <70=%d) | Stoch(U=%.2f PB=%.1fm P10=%.1f <70=%d guarded=%d)",
		ms.MealsReplayed, ms.SkippedExcluded, ms.SkippedNoRecentBG, ms.MeanActualBolusU,
		ms.MeanDetTotalU, ms.MeanDetPreBolusMin, ms.MeanDetP10MinBG, ms.DetP10Below70Count,
		ms.MeanStochTotalU, ms.MeanStochPreBolusMin, ms.MeanStochP10MinBG, ms.StochP10Below70Count, ms.GuardThrottledCount)
	for _, m := range mealRes.Records {
		t.Logf("  Meal %s %-28s (%.0fC/%.0fF/%.0fP) BG=%.0f(p10=%.0f) IOB=%.2f -> Act=%.1fU@%dm | Det=%.1fU@%dm(p10=%.1f) | Stoch=%.1fU@%dm(imm=%.1f,del=%.1f,p10=%.1f,guard=%v) | ObsMin4h=%.0f(%d)",
			m.MealTime.Format("2006-01-02 15:04"), m.MealName, m.CarbsG, m.FatG, m.ProteinG,
			m.StartMeanBG, m.StartP10BG, m.StartIOB, m.ActualBolusU, m.ActualPreBolusMin,
			m.DetTotalU, m.DetPreBolusMin, m.DetP10MinBG,
			m.StochTotalU, m.StochPreBolusMin, m.StochImmU, m.StochDelayedU, m.StochP10MinBG, m.GuardThrottled,
			m.ObservedMinPostBG, m.ObservedPostBGCount)
	}
}
