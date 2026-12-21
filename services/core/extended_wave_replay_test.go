package main

import (
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"testing"
	"time"

	"betadaemon/core/filter"
	"betadaemon/core/mpc"
)

func TestExtendedBolusReplaysSmoothlyOverDuration(t *testing.T) {
	setupTestDB(t)

	now := time.Now().UTC().Truncate(5 * time.Minute)
	waveStart := now.Add(-120 * time.Minute)

	// Anchor BG before wave start so EnKF replay begins cleanly.
	if err := LogBGReading(waveStart.Add(-15*time.Minute), 140.0, "fingerstick", "Manual"); err != nil {
		t.Fatalf("LogBGReading: %v", err)
	}
	if err := LogInsulinWithDuration(waveStart, 10.0, "extended", 120); err != nil {
		t.Fatalf("LogInsulinWithDuration: %v", err)
	}

	history := FetchExtendedHistoryFromDBAt(4, now)
	if len(history) < 24 {
		t.Fatalf("expected at least 24 history steps, got %d", len(history))
	}

	var activeWaveBuckets int
	var integratedExtendedU float64
	for _, step := range history {
		if step.ActiveInsulin > 0 {
			t.Fatalf("expected ActiveInsulin == 0 for extended-only bolus, got %.4fU at %s", step.ActiveInsulin, step.Timestamp)
		}
		if step.ExtendedInsulinUHr > 0 {
			activeWaveBuckets++
			integratedExtendedU += step.ExtendedInsulinUHr * (5.0 / 60.0)
		}
	}

	if activeWaveBuckets != 24 {
		t.Fatalf("expected 24 active 5-min wave buckets over 120m (not pruned by DeduplicateBolusesInHistory), got %d", activeWaveBuckets)
	}
	if math.Abs(integratedExtendedU-10.0) > 1e-6 {
		t.Fatalf("integrated extended insulin = %.6fU, want 10.000000U", integratedExtendedU)
	}

	// Verify EnKF PredictStep replays the extended bolus smoothly (no t=0 depot spike)
	// compared to an equivalent 10U lump bolus at the same timestamp.
	champParams := FetchChampionParameters()
	enkfWave := filter.NewEnKF(81.87, 0.75, 360.0, 140.0, champParams, false)
	var firstWaveDepot, preWaveDepot, endWaveDepot float64
	sawFirstWave := false
	for _, step := range history {
		stepTS, _ := time.Parse(time.RFC3339, step.Timestamp)
		if step.ExtendedInsulinUHr > 0 && !sawFirstWave {
			preWaveDepot = enkfWave.PosteriorMeanModel().ComputeIOB()
		}
		enkfWave.PredictStep(step, stepTS, 0)
		if step.ExtendedInsulinUHr > 0 && !sawFirstWave {
			sawFirstWave = true
			firstWaveDepot = enkfWave.PosteriorMeanModel().ComputeIOB()
		}
		endWaveDepot = enkfWave.PosteriorMeanModel().ComputeIOB()
	}

	// Build equivalent lump history with a single 10U bolus at waveStart
	lumpHistory := make([]mpc.TimeStep, len(history))
	copy(lumpHistory, history)
	firstIdx := -1
	for i := range lumpHistory {
		if lumpHistory[i].ExtendedInsulinUHr > 0 && firstIdx == -1 {
			firstIdx = i
		}
		lumpHistory[i].ExtendedInsulinUHr = 0
	}
	if firstIdx < 0 {
		t.Fatalf("failed to find first wave index")
	}
	lumpHistory[firstIdx].ActiveInsulin = 10.0

	enkfLump := filter.NewEnKF(81.87, 0.75, 360.0, 140.0, champParams, false)
	var firstLumpDepot float64
	for i, step := range lumpHistory {
		stepTS, _ := time.Parse(time.RFC3339, step.Timestamp)
		enkfLump.PredictStep(step, stepTS, 0)
		if i == firstIdx {
			firstLumpDepot = enkfLump.PosteriorMeanModel().ComputeIOB()
		}
	}

	// The test-DB history carries no basal records (BasalRateUHr=0 → pump-
	// suspension semantics), so ComputeIOB counts the full depot, including the
	// residual construction-time basal depot. Under the Arm 3a SubQ basal
	// steady-state initializer fix that depot is seeded at the true slow
	// effective transit (0.038/min) and drains slower, so the smooth-delivery
	// check must use the first-bucket increment over the pre-wave baseline.
	if firstWaveDepot-preWaveDepot >= 1.0 {
		t.Fatalf("expected first 5-min wave bucket to deliver smoothly (< 1.0U above the pre-wave baseline), got %.2fU (first=%.2fU, baseline=%.2fU)",
			firstWaveDepot-preWaveDepot, firstWaveDepot, preWaveDepot)
	}
	if firstLumpDepot <= 8.0 {
		t.Fatalf("expected lump bolus depot after first 5-min bucket > 8.0U, got %.2fU", firstLumpDepot)
	}
	if endWaveDepot <= firstWaveDepot {
		t.Fatalf("expected extended wave depot to build smoothly over 120m (first=%.2fU, end=%.2fU)", firstWaveDepot, endWaveDepot)
	}

	// Verify ComputeClinicalIOB at waveStart+10m doesn't treat all 10U as already delivered
	earlyWaveIOB := ComputeClinicalIOB([]rawBolusEvent{
		{ts: waveStart, units: 10.0, kind: "extended", durationMin: 120},
	}, waveStart.Add(10*time.Minute), 60.0, 300.0)
	if earlyWaveIOB <= 0.5 || earlyWaveIOB >= 1.2 {
		t.Fatalf("ComputeClinicalIOB 10m into 10U/120m wave = %.2fU, want ~0.83U in (0.5, 1.2)", earlyWaveIOB)
	}
}

func TestExtendedWaveBolusCRUDPersistsDurationMin(t *testing.T) {
	setupTestDB(t)
	handler := enableCORS(buildAPIMux())
	now := time.Now().UTC().Truncate(time.Minute)

	if err := LogBGReading(now.Add(-90*time.Minute), 130.0, "fingerstick", "Manual"); err != nil {
		t.Fatalf("LogBGReading: %v", err)
	}

	// POST /api/boluses with duration_min = 120
	postRec := doJSONRequest(t, handler, http.MethodPost, "/api/boluses", map[string]interface{}{
		"timestamp":    now.Add(-60 * time.Minute).Format(time.RFC3339),
		"units":        8.0,
		"type":         "extended",
		"duration_min": 120,
	})
	if postRec.Code != http.StatusCreated {
		t.Fatalf("POST /api/boluses status = %d, body = %s", postRec.Code, postRec.Body.String())
	}
	var createdResp struct {
		Status string            `json:"status"`
		ID     int               `json:"id"`
		Bolus  InsulinDoseRecord `json:"bolus"`
	}
	if err := json.Unmarshal(postRec.Body.Bytes(), &createdResp); err != nil {
		t.Fatalf("decode POST /api/boluses: %v", err)
	}
	if createdResp.Bolus.DurationMin != 120 || math.Abs(createdResp.Bolus.Units-8.0) > 1e-6 {
		t.Fatalf("created bolus = %+v, want units=8.0 duration_min=120", createdResp.Bolus)
	}

	// PUT /api/boluses/{id} updating duration_min to 180
	putRec := doJSONRequest(t, handler, http.MethodPut, fmt.Sprintf("/api/boluses/%d", createdResp.ID), map[string]interface{}{
		"duration_min": 180,
		"units":        9.0,
	})
	if putRec.Code != http.StatusOK {
		t.Fatalf("PUT /api/boluses/%d status = %d, body = %s", createdResp.ID, putRec.Code, putRec.Body.String())
	}
	got, err := GetBolusByID(createdResp.ID)
	if err != nil {
		t.Fatalf("GetBolusByID: %v", err)
	}
	if got.DurationMin != 180 || math.Abs(got.Units-9.0) > 1e-6 {
		t.Fatalf("updated bolus = %+v, want units=9.0 duration_min=180", got)
	}
}

func TestEvaluateSingleWindowDeliversExtendedWave(t *testing.T) {
	setupTestDB(t)

	start := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	makeSteps := func(n, offsetMin int, extUHr float64) []mpc.TimeStep {
		steps := make([]mpc.TimeStep, n)
		for i := 0; i < n; i++ {
			ts := start.Add(time.Duration(offsetMin+i*5) * time.Minute)
			steps[i] = mpc.TimeStep{
				Timestamp:          ts.Format(time.RFC3339),
				BGError:            180.0,
				HasBG:              true,
				BasalRateUHr:       1.0,
				TimeSinceMeal:      360.0,
				ExtendedInsulinUHr: extUHr,
			}
		}
		return steps
	}

	for _, autoBasal := range []bool{false, true} {
		cfg := struct {
			Name            string
			ModelType       string
			EnableLSTM      bool
			IsBaseline      bool
			EnableAutoBasal bool
		}{"Stubbington-Padova", "stubbington", false, false, autoBasal}

		ctxNoWave := makeSteps(24, -120, 0.0)
		evalNoWave := makeSteps(36, 0, 0.0)
		predsNoWave, _ := evaluateSingleWindow(cfg, 81.87, ctxNoWave, evalNoWave)

		evalWave := makeSteps(36, 0, 0.0)
		// 6U extended over 60 minutes (12 × 5-min steps at 6.0 U/hr)
		for i := 0; i < 12; i++ {
			evalWave[i].ExtendedInsulinUHr = 6.0
		}
		predsWave, _ := evaluateSingleWindow(cfg, 81.87, ctxNoWave, evalWave)

		endNoWave := predsNoWave[len(predsNoWave)-1]
		endWave := predsWave[len(predsWave)-1]
		drop := endNoWave - endWave
		if drop < 30.0 {
			t.Fatalf("autoBasal=%v: expected 6U/60m extended wave to lower 3h BG by >=30 mg/dL, got %.2f (noWave=%.1f, wave=%.1f)",
				autoBasal, drop, endNoWave, endWave)
		}
	}
}
