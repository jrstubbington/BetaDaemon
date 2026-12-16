package main

import (
	"database/sql"
	"math"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"betadaemon/core/filter"
	"betadaemon/core/mpc"

	_ "github.com/mattn/go-sqlite3"
)

func setupTestDB(t *testing.T) {
	t.Helper()
	tmpPath := filepath.Join(t.TempDir(), "test.db")
	conn, err := sql.Open("sqlite3", tmpPath)
	if err != nil {
		t.Fatalf("open test db: %v", err)
	}
	configureDB(conn)

	dbMu.Lock()
	oldDB := db
	oldPath := dbPath
	db = conn
	dbPath = tmpPath
	dbMu.Unlock()

	t.Cleanup(func() {
		dbMu.Lock()
		db = oldDB
		dbPath = oldPath
		dbMu.Unlock()
		conn.Close()
	})
}

func TestFingerstickNoDataMode(t *testing.T) {
	setupTestDB(t)

	state, err := ComputeCurrentState(81.87)
	if err != nil {
		t.Fatalf("ComputeCurrentState error: %v", err)
	}
	if state.Mode != "no_data" {
		t.Errorf("empty DB mode = %q, want no_data", state.Mode)
	}
	if !state.NeedsFingerstick {
		t.Errorf("expected NeedsFingerstick=true on empty DB")
	}
	if state.EstimatedBG != nil || state.LastBG != nil {
		t.Errorf("expected nil EstimatedBG/LastBG on empty DB (no fake 100.0), got est=%v last=%v", state.EstimatedBG, state.LastBG)
	}

	// FetchHistoryIntervals must NOT fabricate 100.0 mg/dL
	hist := FetchHistoryIntervals(time.Now().UTC().Add(-2*time.Hour), 24)
	for i, step := range hist {
		if step.HasBG || step.BGError != 0.0 {
			t.Fatalf("step %d fabricated BG: HasBG=%v BGError=%.1f", i, step.HasBG, step.BGError)
		}
	}
}

func TestFingerstickAnchoredPropagationAndCone(t *testing.T) {
	setupTestDB(t)

	now := time.Now().UTC()
	if err := LogBGReading(now.Add(-30*time.Minute), 165.0, "fingerstick", "Manual"); err != nil {
		t.Fatalf("LogBGReading: %v", err)
	}

	state, err := ComputeCurrentState(81.87)
	if err != nil {
		t.Fatalf("ComputeCurrentState: %v", err)
	}
	if state.Mode != "fingerstick" {
		t.Errorf("mode = %q, want fingerstick", state.Mode)
	}
	if state.LastBG == nil || *state.LastBG != 165.0 {
		t.Errorf("LastBG = %v, want 165.0", state.LastBG)
	}
	if state.EstimatedBG == nil || *state.EstimatedBG <= 30.0 {
		t.Errorf("invalid EstimatedBG: %v", state.EstimatedBG)
	}
	if len(state.Forecast) != 73 {
		t.Fatalf("len(Forecast) = %d, want 73 (0..360m)", len(state.Forecast))
	}
	if len(state.HistoryTrajectory) == 0 {
		t.Fatalf("expected non-empty HistoryTrajectory connecting past 6h into Forecast[0]")
	}
	lastHist := state.HistoryTrajectory[len(state.HistoryTrajectory)-1]
	if lastHist.Timestamp != state.Forecast[0].Timestamp || math.Abs(lastHist.Mean-state.Forecast[0].Mean) > 0.1 {
		t.Errorf("HistoryTrajectory end (%s, %.1f) does not connect seamlessly to Forecast[0] (%s, %.1f)",
			lastHist.Timestamp, lastHist.Mean, state.Forecast[0].Timestamp, state.Forecast[0].Mean)
	}

	spread0 := state.Forecast[0].High - state.Forecast[0].Low
	spreadEnd := state.Forecast[71].High - state.Forecast[71].Low
	if spreadEnd <= spread0 {
		t.Errorf("expected uncertainty cone to widen over 6h: spread0=%.2f, spreadEnd=%.2f", spread0, spreadEnd)
	}
}

func TestFingerstickStaleBGGuard(t *testing.T) {
	setupTestDB(t)

	now := time.Now().UTC()
	if err := LogBGReading(now.Add(-150*time.Minute), 240.0, "fingerstick", "Manual"); err != nil {
		t.Fatalf("LogBGReading: %v", err)
	}

	state, err := ComputeCurrentState(81.87)
	if err != nil {
		t.Fatalf("ComputeCurrentState: %v", err)
	}
	if !state.NeedsFingerstick {
		t.Errorf("expected NeedsFingerstick=true when last BG was 150m ago")
	}

	resp, err := RunOptimization(OptimizeRequest{
		Weight:       81.87,
		CarbsG:       60.0,
		InfusionSite: "Abdomen",
		ModelType:    "stubbington",
	})
	if err != nil {
		t.Fatalf("RunOptimization: %v", err)
	}
	if resp.IsCoherent {
		t.Errorf("expected IsCoherent=false when BG is >60 min stale")
	}
	if resp.BolusPlan.ImmediateUnits != 0 || resp.BolusPlan.DelayedUnits != 0 {
		t.Errorf("expected zero bolus when BG is stale, got %.2f + %.2f",
			resp.BolusPlan.ImmediateUnits, resp.BolusPlan.DelayedUnits)
	}
}

func TestEnKFObservationNarrowingAndDriftLearning(t *testing.T) {
	baseParams := []float64{1.0, 1.0, 1.0, 1.0, 1.0, 0.0, 1.0, 1.0, 1.5, 1.0, 0.01, 0.02, 0.0, 1.0, 0.15, 1.0, 1.0, 1.0}
	enkf := filter.NewEnKF(81.87, 0.75, 360.0, 140.0, baseParams, false)

	// Step forward 1 hour to build ensemble covariance
	t0 := time.Date(2026, 6, 1, 8, 0, 0, 0, time.UTC)
	for step := 0; step < 12; step++ {
		enkf.PredictStep(mpc.TimeStep{
			BasalRateUHr:  0.75,
			TimeSinceMeal: 360.0,
		}, t0.Add(time.Duration(step*5)*time.Minute), 0)
	}

	preMean, preLow, preHigh, _, _ := enkf.Summary("fingerstick")
	preSpread := preHigh - preLow

	// Repeatedly observe BG 40 mg/dL higher than prior mean across checks.
	// (Source updated per the EnKF velocity safety plan risk #4: repeated
	// fingerstick-only checks are now hidden-state gated, so hidden EGP drift
	// learning is exercised with a dense CGM stream at 15-minute cadence.)
	targetObs := preMean + 40.0
	enkf.AssimilateObservation(targetObs, "fingerstick")
	_, postLow, postHigh, _, _ := enkf.Summary("fingerstick")
	postSpread := postHigh - postLow
	if postSpread >= preSpread {
		t.Errorf("expected EnKF spread to narrow after fingerstick assimilation: pre=%.2f, post=%.2f", preSpread, postSpread)
	}

	for repeat := 0; repeat < 10; repeat++ {
		for s := 0; s < 3; s++ {
			enkf.PredictStep(mpc.TimeStep{BasalRateUHr: 0.75, TimeSinceMeal: 360.0}, t0.Add(time.Hour), 0)
		}
		enkf.AssimilateObservation(targetObs, "cgm")
	}
	if egpOff := enkf.MeanEGPOffset(); egpOff <= 0.05 {
		t.Errorf("expected EnKF to learn positive hidden EGP drift after repeated high BG checks, got %.4f", egpOff)
	}

	// Verify tighter pull for fingerstick (R_BGM) vs CGM (R_CGM) from identical prior
	fBGM := filter.NewEnKF(81.87, 0.75, 360.0, 140.0, baseParams, false)
	fCGM := filter.NewEnKF(81.87, 0.75, 360.0, 140.0, baseParams, false)
	for step := 0; step < 12; step++ {
		ts := t0.Add(time.Duration(step*5) * time.Minute)
		fBGM.PredictStep(mpc.TimeStep{BasalRateUHr: 0.75, TimeSinceMeal: 360.0}, ts, 0)
		fCGM.PredictStep(mpc.TimeStep{BasalRateUHr: 0.75, TimeSinceMeal: 360.0}, ts, 0)
	}
	obs := 200.0
	fBGM.AssimilateObservation(obs, "fingerstick")
	fCGM.AssimilateObservation(obs, "cgm")
	mBGM, _, _, _, _ := fBGM.Summary("fingerstick")
	mCGM, _, _, _, _ := fCGM.Summary("cgm")
	if math.Abs(obs-mBGM) >= math.Abs(obs-mCGM) {
		t.Errorf("expected fingerstick (h_BGM, smaller R) to pull closer to %.0f than cgm (h_CGM): mBGM=%.1f mCGM=%.1f",
			obs, mBGM, mCGM)
	}
}

func TestRunOptimizationWithEnKFAndBolusGuard(t *testing.T) {
	setupTestDB(t)

	now := time.Now().UTC()
	if err := LogBGReading(now.Add(-15*time.Minute), 135.0, "fingerstick", "Manual"); err != nil {
		t.Fatalf("LogBGReading: %v", err)
	}

	resp, err := RunOptimization(OptimizeRequest{
		Weight:       81.87,
		CarbsG:       45.0,
		InfusionSite: "Abdomen",
		ModelType:    "stubbington",
	})
	if err != nil {
		t.Fatalf("RunOptimization: %v", err)
	}
	if !resp.IsCoherent {
		t.Errorf("expected IsCoherent=true for fresh fingerstick (reason=%q)", resp.CoherenceReason)
	}
	if len(resp.BgCurve) == 0 {
		t.Fatalf("expected non-empty predicted BgCurve")
	}
	minTraj := resp.BgCurve[0]
	for _, bg := range resp.BgCurve {
		if bg < minTraj {
			minTraj = bg
		}
	}
	if minTraj < 50.0 {
		t.Errorf("expected trajectory under guarded bolus to stay safe (>=50 mg/dL), got min=%.1f", minTraj)
	}
}

func TestCensoredHighAndSiteOcclusionGuard(t *testing.T) {
	setupTestDB(t)

	now := time.Now().UTC()
	if err := LogBGReading(now.Add(-5*time.Minute), 600.0, "fingerstick_hi", "HI"); err != nil {
		t.Fatalf("LogBGReading: %v", err)
	}

	state, err := ComputeCurrentState(81.87)
	if err != nil {
		t.Fatalf("ComputeCurrentState: %v", err)
	}
	if !state.NeedsFingerstick {
		t.Errorf("expected NeedsFingerstick=true for censored meter HI reading")
	}
	if !state.SiteOcclusionSuspected || state.OcclusionReason == "" {
		t.Errorf("expected SiteOcclusionSuspected=true with reason, got %v (%q)",
			state.SiteOcclusionSuspected, state.OcclusionReason)
	}

	resp, err := RunOptimization(OptimizeRequest{
		Weight:       81.87,
		CarbsG:       40.0,
		InfusionSite: "Abdomen",
		ModelType:    "stubbington",
	})
	if err != nil {
		t.Fatalf("RunOptimization: %v", err)
	}
	if resp.IsCoherent {
		t.Errorf("expected IsCoherent=false when meter HI is active")
	}
	if resp.BolusPlan.ImmediateUnits != 0 || resp.BolusPlan.DelayedUnits != 0 {
		t.Errorf("expected zero bolus when meter HI is logged, got %.2f + %.2f",
			resp.BolusPlan.ImmediateUnits, resp.BolusPlan.DelayedUnits)
	}
}

func TestIOBPreservedWithStaleSiteChange(t *testing.T) {
	setupTestDB(t)

	now := time.Now().UTC()
	if _, err := db.Exec(`INSERT INTO insulin_doses (timestamp, units, type) VALUES (?, ?, ?)`,
		now.Add(-90*time.Minute).Format("2006-01-02 15:04:05"), 8.4, "rapid"); err != nil {
		t.Fatalf("insert 8.4U bolus: %v", err)
	}
	if _, err := db.Exec(`INSERT INTO insulin_doses (timestamp, units, type) VALUES (?, ?, ?)`,
		now.Add(-25*time.Minute).Format("2006-01-02 15:04:05"), 4.65, "rapid"); err != nil {
		t.Fatalf("insert 4.65U bolus: %v", err)
	}
	if err := LogBGReading(now.Add(-15*time.Minute), 390.0, "fingerstick", "Manual"); err != nil {
		t.Fatalf("LogBGReading: %v", err)
	}

	freshState, err := ComputeCurrentState(80.0)
	if err != nil {
		t.Fatalf("ComputeCurrentState fresh: %v", err)
	}

	if err := LogSiteChange(now.Add(-168*24*time.Hour), "Abdomen", "stale site log"); err != nil {
		t.Fatalf("LogSiteChange: %v", err)
	}
	staleState, err := ComputeCurrentState(80.0)
	if err != nil {
		t.Fatalf("ComputeCurrentState stale: %v", err)
	}

	if freshState.IOB <= 0.5 || staleState.IOB <= 0.5 {
		t.Fatalf("expected non-trivial IOB > 0.5U after recent boluses, got fresh=%.2fU stale=%.2fU",
			freshState.IOB, staleState.IOB)
	}
	if math.Abs(staleState.IOB-freshState.IOB) >= 0.05 {
		t.Errorf("168d stale site log altered IOB: fresh=%.2fU vs stale=%.2fU", freshState.IOB, staleState.IOB)
	}
}

func TestEnKFOnlineISMAdaptation(t *testing.T) {
	baseParams := []float64{1.0, 1.0, 1.0, 1.0, 1.0, 0.0, 1.0, 1.0, 1.5, 1.0, 0.01, 0.02, 0.0, 1.0, 0.15, 1.0, 1.0, 1.0}
	enkf := filter.NewEnKF(80.0, 1.0, 360.0, 395.0, baseParams, false)

	t0 := time.Date(2026, 11, 29, 22, 40, 0, 0, time.UTC)
	// (Cadence/source updated per the EnKF velocity safety plan risk #4: the
	// original 35-min-apart fingerstick checks are now hidden-state gated, so
	// this dense-path ISM learning expectation is exercised with a dense
	// 5-minute CGM stream after the 8U bolus.)
	for step := 0; step < 15; step++ { // 75 minutes after 8U bolus
		bolus := 0.0
		if step == 0 {
			bolus = 8.0
		}
		enkf.PredictStep(mpc.TimeStep{
			BasalRateUHr:  1.0,
			ActiveInsulin: bolus,
			TimeSinceMeal: 360.0,
		}, t0.Add(time.Duration(step*5)*time.Minute), 0)
		if step >= 7 {
			enkf.AssimilateObservation(395.0, "cgm")
		}
	}

	if meanISM := enkf.MeanISM(); meanISM >= 0.85*enkf.BaseISM {
		t.Errorf("expected online EnKF ISM to adapt down (<0.85) when 8U bolus failed to drop 395 mg/dL BG, got %.3f", meanISM)
	}
}

func TestEnKFLearnsResistanceAndFlagsEmpiricalOcclusion(t *testing.T) {
	setupTestDB(t)

	now := time.Now().UTC()
	firstBGTime := now.Add(-130 * time.Minute)
	if err := LogBGReading(firstBGTime, 400.0, "fingerstick", "Manual"); err != nil {
		t.Fatalf("LogBGReading 400: %v", err)
	}
	if _, err := db.Exec(`INSERT INTO insulin_doses (timestamp, units, type) VALUES (?, ?, ?)`,
		firstBGTime.Format("2006-01-02 15:04:05"), 8.4, "rapid"); err != nil {
		t.Fatalf("insert 8.4U bolus: %v", err)
	}
	// (Cadence/source updated per the EnKF velocity safety plan risk #4: the
	// original single 70-min-gap fingerstick no longer slashes ISM, so the
	// refractory-high evidence is delivered as a dense mixed CGM+fingerstick
	// stream — 30-min gaps — which legitimately adapts ISM while the
	// empirical occlusion warning itself remains raw-BG/bolus based.)
	if err := LogBGReading(now.Add(-100*time.Minute), 396.0, "cgm", "Dexcom"); err != nil {
		t.Fatalf("LogBGReading 396: %v", err)
	}
	if err := LogBGReading(now.Add(-70*time.Minute), 394.0, "cgm", "Dexcom"); err != nil {
		t.Fatalf("LogBGReading 394: %v", err)
	}
	if err := LogBGReading(now.Add(-60*time.Minute), 393.0, "fingerstick", "Manual"); err != nil {
		t.Fatalf("LogBGReading 393: %v", err)
	}
	if _, err := db.Exec(`INSERT INTO insulin_doses (timestamp, units, type) VALUES (?, ?, ?)`,
		now.Add(-45*time.Minute).Format("2006-01-02 15:04:05"), 4.65, "rapid"); err != nil {
		t.Fatalf("insert 4.65U bolus: %v", err)
	}

	state, err := ComputeCurrentState(80.0)
	if err != nil {
		t.Fatalf("ComputeCurrentState: %v", err)
	}
	if len(state.HistoryTrajectory) < 2 {
		t.Fatalf("expected non-empty HistoryTrajectory, got %d points", len(state.HistoryTrajectory))
	}
	firstPtTime, err := time.Parse(time.RFC3339, state.HistoryTrajectory[0].Timestamp)
	if err != nil {
		t.Fatalf("parse HistoryTrajectory[0].Timestamp: %v", err)
	}
	if math.Abs(firstPtTime.Sub(firstBGTime).Minutes()) > 10.0 {
		t.Errorf("HistoryTrajectory should start near first real reading (-130m), got %s (diff=%.1fm)",
			firstPtTime.Format(time.RFC3339), firstPtTime.Sub(firstBGTime).Minutes())
	}
	if !state.SiteOcclusionSuspected || state.OcclusionReason == "" {
		t.Errorf("expected SiteOcclusionSuspected=true when 8.4U yielded 400->393, got %v (%q)",
			state.SiteOcclusionSuspected, state.OcclusionReason)
	}
	if state.EstimatedBG == nil || *state.EstimatedBG <= 260.0 {
		t.Errorf("expected EstimatedBG > 260 after resistance adaptation, got %v", state.EstimatedBG)
	}
	lastHist := state.HistoryTrajectory[len(state.HistoryTrajectory)-1]
	if lastHist.Timestamp != state.Forecast[0].Timestamp || math.Abs(lastHist.Mean-state.Forecast[0].Mean) > 0.1 {
		t.Errorf("HistoryTrajectory end does not connect cleanly to Forecast[0]")
	}
}

func TestClinicalExponentialIOBAndStackedFastDrop(t *testing.T) {
	now := time.Now().UTC()
	boluses := []rawBolusEvent{
		{ts: now.Add(-147 * time.Minute), units: 8.4, kind: "rapid"},
		{ts: now.Add(-64 * time.Minute), units: 4.65, kind: "rapid"},
	}
	iob := ComputeClinicalIOB(boluses, now, 60.0, 300.0)
	if iob < 4.5 || iob > 6.5 {
		t.Errorf("ComputeClinicalIOB(8.4U @ -147m, 4.65U @ -64m) = %.2fU, want in [4.5, 6.5]", iob)
	}
	if expired := ComputeClinicalIOB(boluses, now.Add(300*time.Minute), 60.0, 300.0); expired > 0.01 {
		t.Errorf("expected 0.0U IOB after DIA+300m, got %.3fU", expired)
	}

	setupTestDB(t)
	if err := LogBGReading(now.Add(-147*time.Minute), 400.0, "fingerstick", "Manual"); err != nil {
		t.Fatalf("LogBGReading 400: %v", err)
	}
	if _, err := db.Exec(`INSERT INTO insulin_doses (timestamp, units, type) VALUES (?, ?, ?)`,
		now.Add(-147*time.Minute).Format("2006-01-02 15:04:05"), 8.4, "rapid"); err != nil {
		t.Fatalf("insert 8.4U: %v", err)
	}
	if err := LogBGReading(now.Add(-75*time.Minute), 393.0, "fingerstick", "Manual"); err != nil {
		t.Fatalf("LogBGReading 393: %v", err)
	}
	if _, err := db.Exec(`INSERT INTO insulin_doses (timestamp, units, type) VALUES (?, ?, ?)`,
		now.Add(-64*time.Minute).Format("2006-01-02 15:04:05"), 4.65, "rapid"); err != nil {
		t.Fatalf("insert 4.65U: %v", err)
	}
	if err := LogBGReading(now.Add(-1*time.Minute), 198.0, "fingerstick", "Manual"); err != nil {
		t.Fatalf("LogBGReading 198: %v", err)
	}

	state, err := ComputeCurrentState(80.0)
	if err != nil {
		t.Fatalf("ComputeCurrentState: %v", err)
	}
	if state.IOB < 4.5 {
		t.Errorf("expected state.IOB >= 4.5U with stacked boluses, got %.2fU", state.IOB)
	}
	if !state.NeedsFingerstick || state.FingerstickReason == "" {
		t.Errorf("expected stacked-insulin / falling fast safety warning, got NeedsFingerstick=%v reason=%q",
			state.NeedsFingerstick, state.FingerstickReason)
	}
}

func TestAutoCalibrationBootstrapsFromHistoricalCGM(t *testing.T) {
	setupTestDB(t)

	// Seed 3 days of historical CGM + meal + bolus data 90 days ago
	histStart := time.Now().UTC().Add(-90 * 24 * time.Hour).Truncate(5 * time.Minute)
	if _, err := db.Exec(`INSERT INTO basal_rates (timestamp, rate_u_hr) VALUES (?, ?)`,
		histStart.Add(-1*time.Hour).Format("2006-01-02 15:04:05"), 1.0); err != nil {
		t.Fatalf("insert basal: %v", err)
	}

	steps := 3 * 288
	for i := 0; i < steps; i++ {
		ts := histStart.Add(time.Duration(i*5) * time.Minute)
		minOfDay := (i * 5) % 1440
		bg := 135.0
		if minOfDay == 480 || minOfDay == 780 {
			if _, err := db.Exec(`INSERT INTO meals (timestamp, name, carbs_g, protein_g, fat_g) VALUES (?, ?, ?, ?, ?)`,
				ts.Format("2006-01-02 15:04:05"), "Meal", 45.0, 20.0, 10.0); err != nil {
				t.Fatalf("insert meal: %v", err)
			}
			if _, err := db.Exec(`INSERT INTO insulin_doses (timestamp, units, type) VALUES (?, ?, ?)`,
				ts.Format("2006-01-02 15:04:05"), 3.0, "rapid"); err != nil {
				t.Fatalf("insert bolus: %v", err)
			}
		}
		// Arm 3a clinical Fiasp timing: insulin action extends further past each
		// meal, so both post-meal elevation windows are 4h (was 3h breakfast-only)
		// to stay consistent with the slower kinetics — otherwise the MAP fit
		// compensates with extreme GER/ISM and lands just under the coherence-70
		// promotion gate.
		if (minOfDay > 480 && minOfDay < 720) || (minOfDay > 780 && minOfDay < 1020) {
			bg = 155.0
		}
		if err := LogBGReading(ts, bg, "cgm", "Flat"); err != nil {
			t.Fatalf("LogBGReading cgm step=%d: %v", i, err)
		}
	}

	// Only 1 recent fingerstick today -> recent window lacks dense CGM
	if err := LogBGReading(time.Now().UTC().Add(-15*time.Minute), 160.0, "fingerstick", "Manual"); err != nil {
		t.Fatalf("LogBGReading recent: %v", err)
	}

	res, err := RunAutoCalibration(81.87, false)
	if err != nil {
		t.Fatalf("RunAutoCalibration: %v", err)
	}
	if !res.IsCalibrated || !HasCalibratedChampion() {
		t.Errorf("expected IsCalibrated=true and HasCalibratedChampion=true, got res=%+v", res)
	}
	if !strings.HasPrefix(res.WindowLabel, "Historical CGM") {
		t.Errorf("expected WindowLabel starting with 'Historical CGM', got %q", res.WindowLabel)
	}
	if res.Ratios.DiscoveredCF <= 5.0 || res.Ratios.DiscoveredICR <= 2.0 {
		t.Errorf("expected valid discovered CF/ICR, got %+v", res.Ratios)
	}
}

func TestAutoCalibrationSkipsUnloggedMealWindowAndBadChampions(t *testing.T) {
	setupTestDB(t)

	// Insert a polluted/rail-pinned champion row (ISM=0.35, EGP=1.80, RMSE=100.6)
	if err := SaveChallengerParameters([]float64{0.35, 0.64, 1.80, 1.0, 1.0, 0, 1, 1, 1.5, 1, 0.01, 0.02, 0, 1, 0.15, 1, 0.79, 1}, 100.64, true); err != nil {
		t.Fatalf("SaveChallengerParameters polluted: %v", err)
	}
	if HasCalibratedChampion() {
		t.Fatalf("expected HasCalibratedChampion=false for boundary-pinned RMSE=100.64 champion")
	}

	now := time.Now().UTC()
	// 1. Clean 5-day CGM + well-logged meals window 90 days ago (20 meals, 15 boluses)
	cleanStart := now.Add(-90 * 24 * time.Hour).Truncate(5 * time.Minute)
	for day := 0; day < 5; day++ {
		for s := 0; s < 288; s++ {
			ts := cleanStart.Add(time.Duration(day*288+s) * 5 * time.Minute)
			_ = LogBGReading(ts, 130.0, "cgm", "Flat")
			if s == 96 || s == 144 || s == 204 || s == 240 {
				_, _ = db.Exec(`INSERT INTO meals (timestamp, name, carbs_g, protein_g, fat_g) VALUES (?, ?, ?, ?, ?)`,
					ts.Format("2006-01-02 15:04:05"), "Clean Meal", 45.0, 20.0, 10.0)
			}
			if s == 96 || s == 144 || s == 204 {
				_, _ = db.Exec(`INSERT INTO insulin_doses (timestamp, units, type) VALUES (?, ?, ?)`,
					ts.Format("2006-01-02 15:04:05"), 4.0, "rapid")
			}
		}
	}

	// 2. Newer patchy 5-day CGM window 30 days ago (10 meals concentrated on only 2 days, 0 meals on the other 3 days)
	badStart := now.Add(-30 * 24 * time.Hour).Truncate(5 * time.Minute)
	for day := 0; day < 5; day++ {
		for s := 0; s < 288; s++ {
			ts := badStart.Add(time.Duration(day*288+s) * 5 * time.Minute)
			_ = LogBGReading(ts, 235.0, "cgm", "Flat")
			if s == 96 || s == 144 || s == 204 {
				_, _ = db.Exec(`INSERT INTO insulin_doses (timestamp, units, type) VALUES (?, ?, ?)`,
					ts.Format("2006-01-02 15:04:05"), 4.0, "rapid")
			}
			if (day == 2 || day == 3) && (s == 72 || s == 108 || s == 144 || s == 180 || s == 216) {
				_, _ = db.Exec(`INSERT INTO meals (timestamp, name, carbs_g, protein_g, fat_g) VALUES (?, ?, ?, ?, ?)`,
					ts.Format("2006-01-02 15:04:05"), "Patchy Meal", 50.0, 15.0, 10.0)
			}
		}
	}

	hist, label, _, err := FetchCalibrationHistory(5)
	if err != nil {
		t.Fatalf("FetchCalibrationHistory: %v", err)
	}
	expectedCleanDate := cleanStart.Format("2006-01-02")
	if strings.Contains(label, badStart.Format("2006-01-02")) {
		t.Errorf("FetchCalibrationHistory selected patchy window %q instead of consistent clean window (~%s)",
			label, expectedCleanDate)
	}
	if _, mealCount, _ := windowQuality(hist); mealCount < 15 {
		t.Errorf("expected selected calibration window to contain >=15 meals from consistent 5d log (got %d in %q)", mealCount, label)
	}
}

// flatForecast builds a forecast with a constant p50 (mean) value and a
// fixed, narrow p10–p90 spread that triggers none of the first three rules
// (no hypo floor, no rapid drop, no widening cone).
func flatForecast(steps int, mean float64) []ForecastPoint {
	fp := make([]ForecastPoint, steps+1)
	for i := range fp {
		fp[i] = ForecastPoint{
			Timestamp: time.Now().UTC().Add(time.Duration(i*5) * time.Minute).Format(time.RFC3339),
			Mean:      mean,
			Low:       mean - 10.0,
			High:      mean + 10.0,
		}
	}
	return fp
}

func TestNextCheckCoastingFallbackAnchoredToLastCheck(t *testing.T) {
	now := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)

	// Last check 100 min ago → 80 min remaining of the 180-min window.
	last := now.Add(-100 * time.Minute)
	nc := ComputeNextCheck(now, flatForecast(36, 140.0), &last)
	if nc.MinutesFromNow != 80 {
		t.Errorf("coasting fallback with last check 100m ago: minutes_from_now = %d, want 80", nc.MinutesFromNow)
	}
	if nc.Reason != "Stable trajectory — coasting" || nc.Urgency != "low" {
		t.Errorf("coasting fallback reason/urgency = %q/%q, want %q/%q", nc.Reason, nc.Urgency, "Stable trajectory — coasting", "low")
	}
	wantTime := now.Add(80 * time.Minute).Format(time.RFC3339)
	if nc.SuggestedTime != wantTime {
		t.Errorf("coasting fallback suggested_time = %q, want %q", nc.SuggestedTime, wantTime)
	}

	// Last check 200 min ago → clamped to 0 ("Check now" on the frontend).
	last = now.Add(-200 * time.Minute)
	nc = ComputeNextCheck(now, flatForecast(36, 140.0), &last)
	if nc.MinutesFromNow != 0 {
		t.Errorf("coasting fallback with last check 200m ago: minutes_from_now = %d, want 0", nc.MinutesFromNow)
	}
	if nc.Reason != "Stable trajectory — coasting" || nc.Urgency != "low" {
		t.Errorf("coasting fallback reason/urgency = %q/%q, want %q/%q", nc.Reason, nc.Urgency, "Stable trajectory — coasting", "low")
	}

	// No last check known → plain 180-min fallback.
	nc = ComputeNextCheck(now, flatForecast(36, 140.0), nil)
	if nc.MinutesFromNow != 180 {
		t.Errorf("coasting fallback with unknown last check: minutes_from_now = %d, want 180", nc.MinutesFromNow)
	}
}

func TestNextCheckDescendingSafelyCoasting(t *testing.T) {
	now := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	last := now.Add(-100 * time.Minute)

	// Gentle descent: ~1.6 mg/dL per 5-min step → 15-min slope
	// (148.0-160.0)/15 ≈ -0.32 mg/dL/min (< -0.3), while p10 stays
	// safely above the 80 mg/dL hypo floor and no scan rule fires.
	descending := make([]ForecastPoint, 37)
	for i := range descending {
		mean := 160.0 - float64(i)*1.6
		descending[i] = ForecastPoint{
			Timestamp: now.Add(time.Duration(i*5) * time.Minute).Format(time.RFC3339),
			Mean:      mean,
			Low:       mean - 10.0,
			High:      mean + 10.0,
		}
	}
	nc := ComputeNextCheck(now, descending, &last)
	if nc.Reason != "Descending safely — coasting" {
		t.Errorf("descending slope < -0.3 coasting reason = %q, want %q", nc.Reason, "Descending safely — coasting")
	}
	if nc.Urgency != "low" {
		t.Errorf("descending coasting urgency = %q, want low", nc.Urgency)
	}
	if nc.MinutesFromNow != 80 {
		t.Errorf("descending coasting minutes_from_now = %d, want 80 (anchored to last check)", nc.MinutesFromNow)
	}

	// Flat trajectory in the coasting fallback keeps the stable copy.
	nc = ComputeNextCheck(now, flatForecast(36, 140.0), &last)
	if nc.Reason != "Stable trajectory — coasting" {
		t.Errorf("flat coasting reason = %q, want %q", nc.Reason, "Stable trajectory — coasting")
	}

	// Positive 15-min slope in the coasting fallback also keeps the stable copy.
	rising := make([]ForecastPoint, 37)
	for i := range rising {
		mean := 140.0 + float64(i)*0.5
		rising[i] = ForecastPoint{
			Timestamp: now.Add(time.Duration(i*5) * time.Minute).Format(time.RFC3339),
			Mean:      mean,
			Low:       mean - 10.0,
			High:      mean + 10.0,
		}
	}
	nc = ComputeNextCheck(now, rising, &last)
	if nc.Reason != "Stable trajectory — coasting" {
		t.Errorf("positive-slope coasting reason = %q, want %q", nc.Reason, "Stable trajectory — coasting")
	}
}

func TestNextCheckHyperglycemiaTrigger(t *testing.T) {
	now := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)

	// p50 already >= 220 now (t == 0) with last check 60+ min ago fires
	// immediately: minutes_from_now = 0 and suggested_time = now, NOT a
	// clamped 15-minute horizon (which would slide forward on re-checks).
	last := now.Add(-60 * time.Minute)
	fc := flatForecast(36, 230.0)
	nc := ComputeNextCheck(now, fc, &last)
	if nc.Reason != "Elevated / rising — verify before correcting" {
		t.Errorf("p50=230 trigger reason = %q, want %q", nc.Reason, "Elevated / rising — verify before correcting")
	}
	if nc.Urgency != "medium" {
		t.Errorf("p50=230 trigger urgency = %q, want medium", nc.Urgency)
	}
	if nc.MinutesFromNow != 0 {
		t.Errorf("p50=230 at t=0 should fire immediately (0 min), got %d", nc.MinutesFromNow)
	}
	if want := now.Format(time.RFC3339); nc.SuggestedTime != want {
		t.Errorf("p50=230 at t=0 suggested_time = %q, want %q (now)", nc.SuggestedTime, want)
	}

	// p50 crossing 220 at t > 0 (here t=1, i.e. +5 min) still clamps the
	// suggested horizon to a minimum of 15 minutes.
	crossing := flatForecast(36, 210.0)
	for i := range crossing {
		if i == 0 {
			continue
		}
		crossing[i].Mean = 220.0
		crossing[i].Low = 210.0
		crossing[i].High = 230.0
	}
	nc = ComputeNextCheck(now, crossing, &last)
	if nc.Reason != "Elevated / rising — verify before correcting" || nc.Urgency != "medium" {
		t.Errorf("p50=210→220 crossing trigger = %q/%q, want elevated/rising medium", nc.Reason, nc.Urgency)
	}
	if nc.MinutesFromNow != 15 {
		t.Errorf("p50=220 at t=1 (5 min) should clamp to 15, got %d", nc.MinutesFromNow)
	}
	if want := now.Add(15 * time.Minute).Format(time.RFC3339); nc.SuggestedTime != want {
		t.Errorf("p50=220 at t=1 suggested_time = %q, want %q", nc.SuggestedTime, want)
	}

	// p50 in [200, 220) with a positive 15-min slope also fires.
	rising := flatForecast(36, 205.0)
	for i := 1; i < len(rising); i++ {
		rising[i].Mean = 205.0 + float64(i)*2.0
		rising[i].Low = rising[i].Mean - 10.0
		rising[i].High = rising[i].Mean + 10.0
	}
	nc = ComputeNextCheck(now, rising, &last)
	if nc.Reason != "Elevated / rising — verify before correcting" || nc.Urgency != "medium" {
		t.Errorf("rising p50=205–207 trigger = %q/%q, want elevated/rising medium", nc.Reason, nc.Urgency)
	}

	// p50 in [200, 220) but flat (no positive slope) must NOT fire; falls
	// back to the last-check-anchored coasting window (60 min remaining).
	flatHigh := flatForecast(36, 205.0)
	nc = ComputeNextCheck(now, flatHigh, &last)
	if nc.Reason != "Stable trajectory — coasting" || nc.Urgency != "low" {
		t.Errorf("flat p50=205 should coast, got %q/%q", nc.Reason, nc.Urgency)
	}

	// Same elevated trajectory, but last check only 30 min ago → gated off.
	fresh := now.Add(-30 * time.Minute)
	nc = ComputeNextCheck(now, fc, &fresh)
	if nc.Reason == "Elevated / rising — verify before correcting" {
		t.Errorf("p50=230 with fresh 30m check should be gated off, got %q (%d min)", nc.Reason, nc.MinutesFromNow)
	}
	if nc.MinutesFromNow != 150 { // coasting anchored to a 30m-old check
		t.Errorf("fresh-check coasting fallback minutes = %d, want 150", nc.MinutesFromNow)
	}
}

func TestNextCheckVOIActiveFluxAndHypoRisk(t *testing.T) {
	now := time.Date(2026, 12, 2, 22, 45, 0, 0, time.UTC)

	// 1. Calm fasting state with recent check -> coasts patiently with low VOI.
	lastCalm := now.Add(-40 * time.Minute)
	calmNC := ComputeNextCheckVOI(now, flatForecast(36, 140.0), &lastCalm, &VOICheckContext{
		IOB: 0.0, COB: 0.0,
	})
	if calmNC.MinutesFromNow != 140 || calmNC.Urgency != "low" || calmNC.TriggerKind != "coasting" {
		t.Errorf("calm fasting expected 140m low coasting, got %+v", calmNC)
	}
	if calmNC.VOIScore <= 0 || calmNC.InfoGainBits <= 0 {
		t.Errorf("expected positive VOI metadata on coasting response, got %+v", calmNC)
	}

	// 2. Borderline uncertain low (Mean=102, Low=82 > 80 so legacy rule 1 does not trigger),
	// with 2.5U IOB -> VOI Gauss-Hermite hypo EVPI triggers early active check.
	borderlineFC := make([]ForecastPoint, 37)
	for i := range borderlineFC {
		mean := 102.0 - float64(i)*0.4
		borderlineFC[i] = ForecastPoint{
			Timestamp: now.Add(time.Duration(i*5) * time.Minute).Format(time.RFC3339),
			Mean:      mean,
			Low:       mean - 20.0, // p10 = 82 at t=0
			High:      mean + 20.0,
		}
	}
	lastRecent := now.Add(-20 * time.Minute)
	hypoVOI := ComputeNextCheckVOI(now, borderlineFC, &lastRecent, &VOICheckContext{IOB: 2.5})
	if hypoVOI.TriggerKind != "voi_hypo" && hypoVOI.TriggerKind != "hypo_floor" {
		t.Errorf("expected voi_hypo/hypo_floor on borderline uncertain low, got %+v", hypoVOI)
	}
	if hypoVOI.MinutesFromNow > 30 || hypoVOI.HypoProbPct < 5.0 || hypoVOI.VOIScore <= 25.0 {
		t.Errorf("expected early high-VOI check on borderline low, got %+v", hypoVOI)
	}

	// 3. Dec 2 4:45 PM-like high active bolus + upcoming meal: Mean falls 144 -> 115
	// while p10 stays > 80, last check 32m ago -> schedules early peak-insulin check
	// instead of 148m blind coasting.
	activeFC := make([]ForecastPoint, 37)
	for i := range activeFC {
		mean := 144.0 - float64(i)*0.8
		if mean < 115.0 {
			mean = 115.0
		}
		activeFC[i] = ForecastPoint{
			Timestamp: now.Add(time.Duration(i*5) * time.Minute).Format(time.RFC3339),
			Mean:      mean,
			Low:       mean - 14.0,
			High:      mean + 14.0,
		}
	}
	last32 := now.Add(-32 * time.Minute)
	activeNC := ComputeNextCheckVOI(now, activeFC, &last32, &VOICheckContext{
		IOB:            5.0,
		UpcomingCarbsG: 29.0,
		NextMealInMin:  30,
	})
	if activeNC.TriggerKind != "voi_high_leverage" && activeNC.TriggerKind != "voi_hypo" {
		t.Errorf("expected voi_high_leverage or voi_hypo under 5U IOB, got %+v", activeNC)
	}
	if activeNC.MinutesFromNow > 45 || activeNC.Urgency == "low" {
		t.Errorf("expected check within <=45m with medium/high urgency under 5U IOB, got %+v", activeNC)
	}

	// 4. Fresh verified high (230 +/- 8, 25m ago, 0 IOB) is respected and does not nag.
	freshHigh := now.Add(-25 * time.Minute)
	highNC := ComputeNextCheckVOI(now, flatForecast(36, 230.0), &freshHigh, &VOICheckContext{IOB: 0.0})
	if highNC.TriggerKind != "coasting" || highNC.MinutesFromNow != 155 {
		t.Errorf("fresh high 25m ago should coast at 155m, got %+v", highNC)
	}

	// 5. Site occlusion alert escalates cleanly based on elapsed time since last check.
	last35 := now.Add(-35 * time.Minute)
	occNow := ComputeNextCheckVOI(now, flatForecast(36, 180.0), &last35, &VOICheckContext{SiteOcclusionAlert: true})
	if occNow.TriggerKind != "voi_occlusion" || occNow.MinutesFromNow != 0 || occNow.Urgency != "high" {
		t.Errorf("expected immediate voi_occlusion when >=30m old, got %+v", occNow)
	}
	last10 := now.Add(-10 * time.Minute)
	occSoon := ComputeNextCheckVOI(now, flatForecast(36, 180.0), &last10, &VOICheckContext{SiteOcclusionAlert: true})
	if occSoon.TriggerKind != "voi_occlusion" || occSoon.MinutesFromNow != 20 || occSoon.Urgency != "high" {
		t.Errorf("expected voi_occlusion at +20m when 10m old, got %+v", occSoon)
	}
}

func TestComputeCurrentStatePopulatesVOIFields(t *testing.T) {
	setupTestDB(t)
	seedChampionParamsForSyncTest(t)

	now := time.Date(2026, 12, 2, 18, 0, 0, 0, time.UTC)
	origNowUTC := nowUTC
	nowUTC = func() time.Time { return now }
	t.Cleanup(func() { nowUTC = origNowUTC })

	if err := LogBGReading(now.Add(-35*time.Minute), 145.0, "fingerstick", "Manual"); err != nil {
		t.Fatalf("LogBGReading: %v", err)
	}
	if err := LogInsulinWithDuration(now.Add(-20*time.Minute), 4.0, "rapid", 0); err != nil {
		t.Fatalf("LogInsulinWithDuration: %v", err)
	}
	invalidateOptCache()

	state, err := ComputeCurrentStateAt(81.87, nil, now)
	if err != nil {
		t.Fatalf("ComputeCurrentStateAt: %v", err)
	}
	if state.NextCheck.TriggerKind == "" || state.NextCheck.VOIScore <= 0 || state.NextCheck.InfoGainBits <= 0 {
		t.Errorf("expected populated VOI telemetry in CurrentStateResponse.NextCheck, got %+v", state.NextCheck)
	}
	if state.NextCheck.MinutesFromNow >= 100 {
		t.Errorf("expected active 4.0U IOB to pull next check well inside 100m, got %+v", state.NextCheck)
	}
}

func TestNextCheckGatedOnCGMFreshness(t *testing.T) {
	now := time.Date(2026, 12, 16, 14, 0, 0, 0, time.UTC)

	// 1. Direct ComputeNextCheckVOI gating: CGMActive=true suppresses manual prompts;
	// CGMActive=false preserves VOI scheduling.
	lastCheck := now.Add(-150 * time.Minute)
	activeNC := ComputeNextCheckVOI(now, flatForecast(36, 140.0), &lastCheck, &VOICheckContext{
		IOB:                 3.0,
		CGMActive:           true,
		MinutesSinceLastCGM: 6.0,
	})
	if activeNC.TriggerKind != "cgm_active" || activeNC.SuggestedTime != "" || activeNC.MinutesFromNow != 0 {
		t.Errorf("CGMActive=true NextCheck = %+v, want trigger_kind=cgm_active, empty suggested_time, minutes=0", activeNC)
	}

	staleNC := ComputeNextCheckVOI(now, flatForecast(36, 140.0), &lastCheck, &VOICheckContext{
		IOB:                 0.0,
		CGMActive:           false,
		MinutesSinceLastCGM: 20.0,
	})
	if staleNC.TriggerKind == "cgm_active" || staleNC.SuggestedTime == "" {
		t.Errorf("CGMActive=false NextCheck = %+v, want manual fallback with suggested_time", staleNC)
	}

	// 2. End-to-end ComputeCurrentStateAt cases.
	t.Run("fresh_cgm_6m_day1_sensor_suppresses_next_check", func(t *testing.T) {
		setupTestDB(t)
		seedChampionParamsForSyncTest(t)
		origNowUTC := nowUTC
		nowUTC = func() time.Time { return now }
		t.Cleanup(func() { nowUTC = origNowUTC })

		if _, err := db.Exec(`INSERT INTO sensor_changes (timestamp, location, notes) VALUES (?, ?, ?)`,
			now.Add(-144*time.Minute).Format("2006-01-02 15:04:05"), "Abdomen", "G7"); err != nil {
			t.Fatalf("seed sensor change: %v", err)
		}
		if err := LogBGReading(now.Add(-6*time.Minute), 165.0, "cgm", "Flat"); err != nil {
			t.Fatalf("LogBGReading cgm: %v", err)
		}
		invalidateOptCache()

		state, err := ComputeCurrentStateAt(81.87, nil, now)
		if err != nil {
			t.Fatalf("ComputeCurrentStateAt: %v", err)
		}
		if !state.CGMActive {
			t.Fatalf("expected CGMActive=true for 6m-old CGM, got false")
		}
		if state.MinutesSinceLastCGM == nil || math.Abs(*state.MinutesSinceLastCGM-6.0) > 1e-6 {
			t.Errorf("MinutesSinceLastCGM = %v, want 6.0", state.MinutesSinceLastCGM)
		}
		if state.NextCheck.TriggerKind != "cgm_active" || state.NextCheck.SuggestedTime != "" {
			t.Errorf("expected NextCheck suppressed to cgm_active, got %+v", state.NextCheck)
		}
	})

	t.Run("fresh_cgm_with_newer_fingerstick_keeps_cgm_active", func(t *testing.T) {
		setupTestDB(t)
		seedChampionParamsForSyncTest(t)
		origNowUTC := nowUTC
		nowUTC = func() time.Time { return now }
		t.Cleanup(func() { nowUTC = origNowUTC })

		if err := LogBGReading(now.Add(-5*time.Minute), 162.0, "cgm", "Flat"); err != nil {
			t.Fatalf("LogBGReading cgm: %v", err)
		}
		if err := LogBGReading(now.Add(-1*time.Minute), 168.0, "fingerstick", "Manual"); err != nil {
			t.Fatalf("LogBGReading fingerstick: %v", err)
		}
		invalidateOptCache()

		state, err := ComputeCurrentStateAt(81.87, nil, now)
		if err != nil {
			t.Fatalf("ComputeCurrentStateAt: %v", err)
		}
		if !state.CGMActive {
			t.Fatalf("expected CGMActive=true when 5m-old CGM exists alongside 1m-old fingerstick")
		}
		if state.NextCheck.TriggerKind != "cgm_active" || state.NextCheck.SuggestedTime != "" {
			t.Errorf("expected NextCheck suppressed to cgm_active, got %+v", state.NextCheck)
		}
	})

	t.Run("stale_cgm_at_20m_and_30m_falls_back_to_manual_next_check", func(t *testing.T) {
		for _, ageMin := range []int{20, 30} {
			setupTestDB(t)
			seedChampionParamsForSyncTest(t)
			origNowUTC := nowUTC
			nowUTC = func() time.Time { return now }
			t.Cleanup(func() { nowUTC = origNowUTC })

			if err := LogBGReading(now.Add(-time.Duration(ageMin)*time.Minute), 150.0, "cgm", "Flat"); err != nil {
				t.Fatalf("LogBGReading cgm (%dm): %v", ageMin, err)
			}
			invalidateOptCache()

			state, err := ComputeCurrentStateAt(81.87, nil, now)
			if err != nil {
				t.Fatalf("ComputeCurrentStateAt (%dm): %v", ageMin, err)
			}
			if state.CGMActive {
				t.Errorf("age=%dm: expected CGMActive=false when CGM >= 20m old", ageMin)
			}
			if state.NextCheck.TriggerKind == "cgm_active" || state.NextCheck.SuggestedTime == "" {
				t.Errorf("age=%dm: expected manual NextCheck fallback, got %+v", ageMin, state.NextCheck)
			}
		}
	})

	t.Run("fingerstick_only_without_cgm_preserves_manual_next_check", func(t *testing.T) {
		setupTestDB(t)
		seedChampionParamsForSyncTest(t)
		origNowUTC := nowUTC
		nowUTC = func() time.Time { return now }
		t.Cleanup(func() { nowUTC = origNowUTC })

		if err := LogBGReading(now.Add(-5*time.Minute), 150.0, "fingerstick", "Manual"); err != nil {
			t.Fatalf("LogBGReading fingerstick: %v", err)
		}
		invalidateOptCache()

		state, err := ComputeCurrentStateAt(81.87, nil, now)
		if err != nil {
			t.Fatalf("ComputeCurrentStateAt: %v", err)
		}
		if state.CGMActive {
			t.Errorf("expected CGMActive=false in fingerstick-only state")
		}
		if state.NextCheck.TriggerKind == "cgm_active" || state.NextCheck.SuggestedTime == "" {
			t.Errorf("expected manual NextCheck in fingerstick-only state, got %+v", state.NextCheck)
		}
	})
}
