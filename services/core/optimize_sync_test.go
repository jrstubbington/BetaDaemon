package main

import (
	"encoding/json"
	"math"
	"net/http"
	"testing"
	"time"
)

func assertBitEqual(t *testing.T, label string, got, want float64) {
	t.Helper()
	if math.Float64bits(got) != math.Float64bits(want) {
		t.Fatalf("%s mismatch: got %.17g (bits=%016x), want %.17g (bits=%016x)",
			label, got, math.Float64bits(got), want, math.Float64bits(want))
	}
}

func seedChampionParamsForSyncTest(t *testing.T) {
	t.Helper()
	params := []float64{
		1.009, 0.762, 1.008, 1.0, 1.0,
		0.0, 1.0, 1.0, 1.5, 1.0,
		0.01, 0.02, 0.0, 1.0, 0.15,
		1.0, 0.990, 1.0, 0.0, 0.0,
	}
	if err := SaveChallengerParameters(params, 41.83, true); err != nil {
		t.Fatalf("SaveChallengerParameters: %v", err)
	}
}

func fetchDashboardStateHTTP(t *testing.T, handler http.Handler) CurrentStateResponse {
	t.Helper()
	rec := doJSONRequest(t, handler, http.MethodGet, "/api/state/current", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/state/current status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var resp CurrentStateResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode /api/state/current: %v", err)
	}
	return resp
}

func runOptimizeHTTP(t *testing.T, handler http.Handler, req OptimizeRequest) OptimizeResponse {
	t.Helper()
	rec := doJSONRequest(t, handler, http.MethodPost, "/api/optimize", req)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /api/optimize status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var resp OptimizeResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode /api/optimize: %v", err)
	}
	return resp
}

func assertOptimizeMatchesDashboardBitForBit(t *testing.T, dash CurrentStateResponse, opt OptimizeResponse, wantMode, wantParamSource string) {
	t.Helper()
	if dash.EstimatedBG == nil {
		t.Fatalf("dashboard EstimatedBG is nil (mode=%s)", dash.Mode)
	}
	if dash.Mode != wantMode {
		t.Fatalf("dashboard Mode = %q, want %q", dash.Mode, wantMode)
	}
	if opt.ModelType != "stubbington" {
		t.Fatalf("opt.ModelType = %q, want stubbington", opt.ModelType)
	}
	if opt.StartingState.ModelType != "stubbington" {
		t.Fatalf("opt.StartingState.ModelType = %q, want stubbington", opt.StartingState.ModelType)
	}
	if opt.StartingState.Mode != wantMode {
		t.Fatalf("opt.StartingState.Mode = %q, want %q", opt.StartingState.Mode, wantMode)
	}
	if opt.StartingState.ParametersSource != wantParamSource {
		t.Fatalf("opt.StartingState.ParametersSource = %q, want %q", opt.StartingState.ParametersSource, wantParamSource)
	}
	if len(opt.BgCurve) == 0 {
		t.Fatalf("opt.BgCurve is empty")
	}
	t0Idx := len(opt.History)
	if t0Idx >= len(opt.States) {
		t.Fatalf("t=0 index %d out of range for opt.States (len=%d)", t0Idx, len(opt.States))
	}
	t0State := opt.States[t0Idx]
	if t0State.TimeMin != 0 {
		t.Fatalf("opt.States[%d].TimeMin = %d, want 0", t0Idx, t0State.TimeMin)
	}

	assertBitEqual(t, "opt.BgCurve[0] vs dash.EstimatedBG", opt.BgCurve[0], *dash.EstimatedBG)
	assertBitEqual(t, "opt.StartingState.BG vs dash.EstimatedBG", opt.StartingState.BG, *dash.EstimatedBG)
	assertBitEqual(t, "opt.ClinicalRecommendation.CurrentBG vs dash.EstimatedBG", opt.ClinicalRecommendation.CurrentBG, *dash.EstimatedBG)
	assertBitEqual(t, "t0State.IOB vs dash.IOB", t0State.IOB, dash.IOB)
	assertBitEqual(t, "opt.StartingState.IOB vs dash.IOB", opt.StartingState.IOB, dash.IOB)
	assertBitEqual(t, "t0State.COB vs dash.COB", t0State.COB, dash.COB)
	assertBitEqual(t, "opt.StartingState.COB vs dash.COB", opt.StartingState.COB, dash.COB)
}

func TestLogOptimizeMatchesDashboardSnapshotBitForBit(t *testing.T) {
	t.Run("fingerstick_stacked_bolus_and_high_fat_meal", func(t *testing.T) {
		setupTestDB(t)
		invalidateOptCache()
		t.Cleanup(invalidateOptCache)

		seedChampionParamsForSyncTest(t)
		handler := enableCORS(buildAPIMux())
		now := time.Now().UTC()

		// Seed recent bolus (75m ago -> clinical IOB exceeds raw ODE depot).
		// (Age updated per the EnKF velocity safety plan: with sparse-update
		// gating the ODE depot IOB at 45m legitimately reaches ~4.11U, so the
		// clinical-floor fixture needs a more absorbed bolus to keep the
		// clinical IOB the binding term: raw ODE ~2.57U < clinical ~2.99U.)
		if err := LogInsulinWithTime(now.Add(-75*time.Minute), 5.04, "rapid"); err != nil {
			t.Fatalf("LogInsulinWithTime: %v", err)
		}
		// Seed fat+carb meal (25m ago -> populates StateQsto1_Antrum & StateQsto_LipidBound)
		if err := LogMealWithTime(now.Add(-25*time.Minute), "Peanut Butter Crackers", 50.0, 16.0, 8.0, 4.0, 2.0, 0); err != nil {
			t.Fatalf("LogMealWithTime: %v", err)
		}
		// Seed recent fingerstick reading
		if err := LogBGReading(now.Add(-5*time.Minute), 79.0, "fingerstick", "Manual"); err != nil {
			t.Fatalf("LogBGReading: %v", err)
		}

		dash := fetchDashboardStateHTTP(t, handler)
		if dash.IOB <= 1.5 {
			t.Fatalf("expected clinical IOB > 1.5U from recent 5.04U bolus, got %.2fU", dash.IOB)
		}
		if dash.COB <= 10.0 {
			t.Fatalf("expected COB > 10g from recent 50g carb meal, got %.2fg", dash.COB)
		}

		for _, mode := range []string{"extended_wave", "split_bolus"} {
			opt := runOptimizeHTTP(t, handler, OptimizeRequest{
				Weight:       81.87,
				CarbsG:       60.0,
				FatG:         15.0,
				ProteinG:     20.0,
				InfusionSite: "Abdomen",
				ModelType:    "stubbington",
				DeliveryMode: mode,
				EnableLSTM:   false,
			})

			if opt.DeliveryMode != mode {
				t.Fatalf("opt.DeliveryMode = %q, want %q", opt.DeliveryMode, mode)
			}
			if mode == "split_bolus" && len(opt.DoseSchedule.ExtendedWaves) != 0 {
				t.Fatalf("split_bolus mode must not emit ExtendedWaves, got %+v", opt.DoseSchedule.ExtendedWaves)
			}
			assertOptimizeMatchesDashboardBitForBit(t, dash, opt, "fingerstick", "champion")
			if opt.StartingState.IOB <= opt.StartingState.RawODEIOB {
				t.Fatalf("[%s] expected starting IOB (%.2fU) > raw ODE IOB (%.2fU) under clinical IOB floor",
					mode, opt.StartingState.IOB, opt.StartingState.RawODEIOB)
			}
		}
	})

	t.Run("cgm_mode", func(t *testing.T) {
		setupTestDB(t)
		invalidateOptCache()
		t.Cleanup(invalidateOptCache)

		seedChampionParamsForSyncTest(t)
		handler := enableCORS(buildAPIMux())
		now := time.Now().UTC().Truncate(5 * time.Minute)

		for i := 36; i >= 1; i-- {
			ts := now.Add(-time.Duration(i*5) * time.Minute)
			bg := 132.0
			if i <= 12 {
				bg = 148.0
			}
			if err := LogBGReading(ts, bg, "cgm", "Flat"); err != nil {
				t.Fatalf("LogBGReading cgm i=%d: %v", i, err)
			}
		}
		if err := LogMealWithTime(now.Add(-40*time.Minute), "Test Meal", 45.0, 10.0, 15.0, 8.0, 3.0, 55); err != nil {
			t.Fatalf("LogMealWithTime: %v", err)
		}
		if err := LogInsulinWithTime(now.Add(-40*time.Minute), 4.0, "rapid"); err != nil {
			t.Fatalf("LogInsulinWithTime: %v", err)
		}

		dash := fetchDashboardStateHTTP(t, handler)
		for _, mode := range []string{"extended_wave", "split_bolus"} {
			opt := runOptimizeHTTP(t, handler, OptimizeRequest{
				Weight:       81.87,
				CarbsG:       40.0,
				InfusionSite: "Abdomen",
				ModelType:    "stubbington",
				DeliveryMode: mode,
				EnableLSTM:   false,
			})
			if opt.DeliveryMode != mode {
				t.Fatalf("opt.DeliveryMode = %q, want %q", opt.DeliveryMode, mode)
			}
			assertOptimizeMatchesDashboardBitForBit(t, dash, opt, "cgm", "champion")
		}
	})

	t.Run("cold_cache_replay_parity", func(t *testing.T) {
		setupTestDB(t)
		invalidateOptCache()
		t.Cleanup(invalidateOptCache)

		seedChampionParamsForSyncTest(t)
		fixedNow := time.Now().UTC().Truncate(time.Minute)

		if err := LogInsulinWithTime(fixedNow.Add(-50*time.Minute), 5.04, "rapid"); err != nil {
			t.Fatalf("LogInsulinWithTime: %v", err)
		}
		if err := LogMealWithTime(fixedNow.Add(-30*time.Minute), "Mixed Meal", 50.0, 16.0, 8.0, 4.0, 2.0, 0); err != nil {
			t.Fatalf("LogMealWithTime: %v", err)
		}
		if err := LogBGReading(fixedNow.Add(-5*time.Minute), 82.0, "fingerstick", "Manual"); err != nil {
			t.Fatalf("LogBGReading: %v", err)
		}

		snap1, err := BuildLiveEnKFSnapshot(81.87, nil, fixedNow)
		if err != nil {
			t.Fatalf("BuildLiveEnKFSnapshot #1: %v", err)
		}
		invalidateLiveSnapshotCache()
		snap2, err := BuildLiveEnKFSnapshot(81.87, nil, fixedNow)
		if err != nil {
			t.Fatalf("BuildLiveEnKFSnapshot #2: %v", err)
		}

		assertBitEqual(t, "cold replay EstMean", snap2.EstMean, snap1.EstMean)
		assertBitEqual(t, "cold replay IOB", snap2.IOB, snap1.IOB)
		assertBitEqual(t, "cold replay COB", snap2.COB, snap1.COB)
		if len(snap1.PosteriorModel.State) != len(snap2.PosteriorModel.State) {
			t.Fatalf("state len mismatch: %d vs %d", len(snap2.PosteriorModel.State), len(snap1.PosteriorModel.State))
		}
		for idx := range snap1.PosteriorModel.State {
			assertBitEqual(t, "cold replay PosteriorModel.State", snap2.PosteriorModel.State[idx], snap1.PosteriorModel.State[idx])
		}
	})
}

func TestStaleBGAndLogBGDoNotPoisonDoseVolatility(t *testing.T) {
	setupTestDB(t)
	invalidateOptCache()
	t.Cleanup(invalidateOptCache)

	seedChampionParamsForSyncTest(t)
	handler := enableCORS(buildAPIMux())
	now := time.Now().UTC()

	// Stale BG (>60m ago) causes /api/optimize to block dosing with 0.0U and IsCoherent=false
	if err := LogBGReading(now.Add(-150*time.Minute), 160.0, "fingerstick", "Manual"); err != nil {
		t.Fatalf("LogBGReading stale: %v", err)
	}

	optReq := OptimizeRequest{
		Weight:       81.87,
		CarbsG:       60.0,
		FatG:         10.0,
		ProteinG:     15.0,
		InfusionSite: "Abdomen",
		ModelType:    "stubbington",
		EnableLSTM:   false,
	}
	staleResp := runOptimizeHTTP(t, handler, optReq)
	if staleResp.IsCoherent {
		t.Fatalf("expected IsCoherent=false for stale BG")
	}
	if staleResp.BolusPlan.ImmediateUnits != 0 || staleResp.BolusPlan.DelayedUnits != 0 {
		t.Fatalf("expected 0U dose for stale BG, got %.2f + %.2f",
			staleResp.BolusPlan.ImmediateUnits, staleResp.BolusPlan.DelayedUnits)
	}

	// Log fresh fingerstick via HTTP handler
	recBG := doJSONRequest(t, handler, http.MethodPost, "/api/log/bg", LogBGRequest{
		ValueMgDl: 145.0,
		Source:    "fingerstick",
		Trend:     "Manual",
	})
	if recBG.Code != http.StatusOK {
		t.Fatalf("POST /api/log/bg status = %d, body = %s", recBG.Code, recBG.Body.String())
	}

	// Re-run /api/optimize with identical meal: stale 0.0U lockout must NOT poison doseHistory
	freshResp := runOptimizeHTTP(t, handler, optReq)
	if !freshResp.IsCoherent {
		t.Fatalf("expected IsCoherent=true after fresh fingerstick, reason=%q", freshResp.CoherenceReason)
	}
	if freshResp.Stability.Confidence == "low" {
		t.Fatalf("stale blocked run poisoned doseHistory: confidence=%q note=%q variance=%.3f",
			freshResp.Stability.Confidence, freshResp.Stability.ConfidenceNote, freshResp.Stability.Variance)
	}
	if freshResp.Stability.Variance != 0 {
		t.Fatalf("expected Variance=0 on first coherent run after fresh BG, got %.4f", freshResp.Stability.Variance)
	}
}
