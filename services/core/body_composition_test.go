package main

import (
	"bytes"
	"encoding/json"
	"math"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"betadaemon/core/model/stubbington"
	"betadaemon/core/optimizer"
)

func setupPhase2TestDB(t *testing.T) {
	t.Helper()
	oldDB := db
	oldPath := dbPath
	dbPath = filepath.Join(t.TempDir(), "phase2_test.db")
	InitDB()
	if db == nil {
		t.Fatalf("InitDB left db nil")
	}
	t.Cleanup(func() {
		if db != nil {
			_ = db.Close()
		}
		db = oldDB
		dbPath = oldPath
	})
}

func TestEffectiveBodyCompositionBoerAndBodyFat(t *testing.T) {
	setupPhase2TestDB(t)
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)

	// 1. Neutral 1.0x fallback when anthropometrics & weights are unset.
	effEmpty := GetEffectiveBodyComposition(db, now)
	if effEmpty.FFMSource != "none" || effEmpty.VGPriorMult != 1.0 || math.Abs(effEmpty.VGPriorRaw-stubbington.DefaultVG) > 1e-9 {
		t.Fatalf("expected neutral 1.0x fallback, got %+v", effEmpty)
	}

	// 2. Default body fat 20% -> FFM/BW = 0.80 -> VG_prior_raw = 1.78 * 0.80 = 1.424 -> 1.0x.
	bf20 := 20.0
	if _, err := UpsertPatientAnthropometrics(db, PatientAnthropometrics{DefaultBodyFatPct: &bf20}); err != nil {
		t.Fatal(err)
	}
	eff20 := GetEffectiveBodyComposition(db, now)
	if eff20.FFMSource != "default_bf" {
		t.Fatalf("expected default_bf source, got %q", eff20.FFMSource)
	}
	if math.Abs(eff20.VGPriorRaw-1.424) > 1e-6 || math.Abs(eff20.VGPriorMult-1.0) > 1e-6 {
		t.Fatalf("expected 20%% BF -> raw=1.424 mult=1.0, got raw=%.6f mult=%.6f", eff20.VGPriorRaw, eff20.VGPriorMult)
	}

	// 3. Measured 36.6% BF -> FFM/BW = 0.634 -> 1.78 * 0.634 = 1.12852 -> ~0.7925x.
	bf366 := 36.6
	if _, err := InsertWeightMeasurement(db, WeightMeasurement{
		Timestamp:  now.Format(time.RFC3339),
		WeightKg:   85.0,
		BodyFatPct: &bf366,
		Source:     "scale",
	}); err != nil {
		t.Fatal(err)
	}
	eff366 := GetEffectiveBodyComposition(db, now)
	wantRaw := 1.78 * 0.634
	wantMult := wantRaw / stubbington.DefaultVG
	if eff366.FFMSource != "measured_bf" {
		t.Fatalf("expected measured_bf source, got %q", eff366.FFMSource)
	}
	if math.Abs(eff366.VGPriorRaw-wantRaw) > 1e-5 || math.Abs(eff366.VGPriorMult-wantMult) > 1e-5 {
		t.Fatalf("expected 36.6%% BF -> raw=%.5f mult=%.5f, got raw=%.5f mult=%.5f",
			wantRaw, wantMult, eff366.VGPriorRaw, eff366.VGPriorMult)
	}

	// 4. Lower clamp at 1.12 (very high BF 60% -> 1.78*0.40 = 0.712 -> clamped 1.12).
	bf60 := 60.0
	if _, err := InsertWeightMeasurement(db, WeightMeasurement{
		Timestamp:  now.Add(-time.Minute).Format(time.RFC3339),
		WeightKg:   85.0,
		BodyFatPct: &bf60,
		Source:     "scale",
	}); err != nil {
		t.Fatal(err)
	}
	// Replace both in-window readings via fresh DB for clean clamp checks.
	setupPhase2TestDB(t)
	if _, err := UpsertPatientAnthropometrics(db, PatientAnthropometrics{DefaultBodyFatPct: &bf60}); err != nil {
		t.Fatal(err)
	}
	if got := GetEffectiveBodyComposition(db, now).VGPriorRaw; got != 1.12 {
		t.Fatalf("expected lower clamp 1.12, got %.6f", got)
	}
	bf3 := 3.0
	if _, err := UpsertPatientAnthropometrics(db, PatientAnthropometrics{DefaultBodyFatPct: &bf3}); err != nil {
		t.Fatal(err)
	}
	if got := GetEffectiveBodyComposition(db, now).VGPriorRaw; got != 1.72 {
		t.Fatalf("expected upper clamp 1.72, got %.6f", got)
	}

	// 5. Boer male & female equations when BF% is unset.
	setupPhase2TestDB(t)
	hM := 180.0
	if _, err := UpsertPatientAnthropometrics(db, PatientAnthropometrics{HeightCm: &hM, Sex: "male"}); err != nil {
		t.Fatal(err)
	}
	if _, err := InsertWeightMeasurement(db, WeightMeasurement{
		Timestamp: now.Format(time.RFC3339),
		WeightKg:  80.0,
	}); err != nil {
		t.Fatal(err)
	}
	effMale := GetEffectiveBodyComposition(db, now)
	wantMaleFFM := 0.407*80.0 + 0.267*180.0 - 19.2
	if effMale.FFMSource != "boer" || math.Abs(effMale.FFMKg-wantMaleFFM) > 1e-6 {
		t.Fatalf("male Boer mismatch: src=%q got=%.4f want=%.4f", effMale.FFMSource, effMale.FFMKg, wantMaleFFM)
	}
	ffmFemale, ok := ComputeBoerFFM(65.0, 165.0, "female")
	wantFemaleFFM := 0.252*65.0 + 0.473*165.0 - 48.3
	if !ok || math.Abs(ffmFemale-wantFemaleFFM) > 1e-6 {
		t.Fatalf("female Boer mismatch: ok=%v got=%.4f want=%.4f", ok, ffmFemale, wantFemaleFFM)
	}

	// 6. 14-day EWMA BW_eff smoothing ignores measurements >14d old and weights recent higher.
	setupPhase2TestDB(t)
	for _, pt := range []struct {
		daysAgo float64
		wKg     float64
	}{
		{30, 120.0}, // outside 14d window — excluded from EWMA
		{12, 80.0},
		{1, 84.0},
	} {
		if _, err := InsertWeightMeasurement(db, WeightMeasurement{
			Timestamp: now.Add(-time.Duration(pt.daysAgo*24) * time.Hour).Format(time.RFC3339),
			WeightKg:  pt.wKg,
		}); err != nil {
			t.Fatal(err)
		}
	}
	effEWMA := GetEffectiveBodyComposition(db, now)
	w12 := math.Exp(-12.0 / 7.0)
	w1 := math.Exp(-1.0 / 7.0)
	wantBW := (w12*80.0 + w1*84.0) / (w12 + w1)
	if effEWMA.WeightSource != "ewma_14d" || effEWMA.WeightSamples14d != 2 || math.Abs(effEWMA.EffectiveWeightKg-wantBW) > 1e-6 {
		t.Fatalf("EWMA mismatch: src=%q n=%d got=%.6f want=%.6f",
			effEWMA.WeightSource, effEWMA.WeightSamples14d, effEWMA.EffectiveWeightKg, wantBW)
	}
}

func TestTier2CadenceGatingAndPersistence(t *testing.T) {
	now := time.Date(2026, 12, 28, 3, 0, 0, 0, time.UTC)

	// <30d post-switch data -> skip even if never run.
	if run, _ := ShouldRunTier2Structural(now, 29.5, false, time.Time{}, 0, 82.0); run {
		t.Errorf("expected skip with <30d post-switch data")
	}
	// >=30d post-switch data and no prior Tier 2 -> trigger.
	if run, _ := ShouldRunTier2Structural(now, 30.0, false, time.Time{}, 0, 82.0); !run {
		t.Errorf("expected trigger when >=30d post-switch and no prior Tier 2")
	}
	// Recent Tier 2 (<30d, <3% weight shift) -> skip.
	if run, _ := ShouldRunTier2Structural(now, 60.0, true, now.Add(-15*24*time.Hour), 82.0, 83.5); run {
		t.Errorf("expected skip when 15d elapsed and weight shift %.2f%% < 3%%", (1.5/82.0)*100)
	}
	// >=30d since last Tier 2 -> trigger.
	if run, _ := ShouldRunTier2Structural(now, 60.0, true, now.Add(-30*24*time.Hour), 82.0, 82.0); !run {
		t.Errorf("expected trigger at 30d elapsed since last Tier 2")
	}
	// >=3% BW_eff shift within 30d -> trigger.
	if run, _ := ShouldRunTier2Structural(now, 60.0, true, now.Add(-10*24*time.Hour), 80.0, 82.6); !run {
		t.Errorf("expected trigger at >=3%% BW_eff shift")
	}

	// Persistence: promoted Tier 2 row stays discoverable via GetLastTier2PromotionMeta
	// even after a subsequent Tier 1 promotion demotes is_champion=0; legacy rows remain valid champions.
	setupPhase2TestDB(t)
	base := optimizer.DefaultStubbingtonParams()
	if err := SaveChallengerParametersWithTier(base, 35.0, true, "tier2_structural", 84.5); err != nil {
		t.Fatal(err)
	}
	if err := SaveChallengerParameters(base, 34.0, true); err != nil {
		t.Fatal(err)
	}
	if !HasCalibratedChampion() {
		t.Fatalf("expected validChampionWhere to accept legacy/tier1 row")
	}
	var tierCol string
	if err := db.QueryRow(`SELECT calibration_tier FROM patient_parameters WHERE is_champion = 1`).Scan(&tierCol); err != nil {
		t.Fatal(err)
	}
	if tierCol != "tier1_metabolic" {
		t.Fatalf("expected current champion tier1_metabolic, got %q", tierCol)
	}
	ts, wKg, ok := GetLastTier2PromotionMeta(db)
	if !ok || ts.IsZero() || math.Abs(wKg-84.5) > 1e-6 {
		t.Fatalf("expected GetLastTier2PromotionMeta to survive Tier 1 promotion, got ok=%v ts=%v w=%.2f", ok, ts, wKg)
	}
	// Verify a rejected Tier 2 row does NOT overwrite the last promoted Tier 2 metadata.
	if err := SaveChallengerParametersWithTier(base, 50.0, false, "tier2_structural", 99.0); err != nil {
		t.Fatal(err)
	}
	_, wKg2, ok2 := GetLastTier2PromotionMeta(db)
	if !ok2 || math.Abs(wKg2-84.5) > 1e-6 {
		t.Fatalf("rejected Tier 2 row polluted last promoted meta: ok=%v w=%.2f", ok2, wKg2)
	}
	// Verify legacy row with default calibration_tier remains readable by FetchChampionParameters.
	_, err := db.Exec(`INSERT INTO patient_parameters (created_at, is_champion, p_is, p_ger, p_egp, model_version, eval_rmse) VALUES (?, 1, 1.05, 1.0, 0.98, 'stubbington_map_v4', 30.0)`, now)
	if err != nil {
		t.Fatal(err)
	}
	if !HasCalibratedChampion() {
		t.Fatalf("expected legacy stubbington_map_v4 row without explicit calibration_tier to remain valid")
	}
}

func TestAnthropometricsAndWeightEndpoints(t *testing.T) {
	setupPhase2TestDB(t)
	mux := buildAPIMux()

	// Invalid sex -> 400.
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPut, "/api/anthropometrics", strings.NewReader(`{"sex":"unknown"}`)))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for invalid sex, got %d", rec.Code)
	}

	// Valid PUT /api/anthropometrics.
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPut, "/api/anthropometrics", strings.NewReader(`{"height_cm":182,"sex":"male","default_body_fat_pct":20}`)))
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT /api/anthropometrics status=%d body=%s", rec.Code, rec.Body.String())
	}

	// GET /api/anthropometrics returns persisted profile and VG prior 1.0x.
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/anthropometrics", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/anthropometrics status=%d", rec.Code)
	}
	var anthroResp struct {
		Anthropometrics PatientAnthropometrics   `json:"anthropometrics"`
		Effective       EffectiveBodyComposition `json:"effective"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &anthroResp); err != nil {
		t.Fatal(err)
	}
	if anthroResp.Anthropometrics.HeightCm == nil || *anthroResp.Anthropometrics.HeightCm != 182 || anthroResp.Anthropometrics.Sex != "male" {
		t.Fatalf("unexpected anthropometrics GET: %+v", anthroResp.Anthropometrics)
	}
	if math.Abs(anthroResp.Effective.VGPriorMult-1.0) > 1e-6 {
		t.Fatalf("expected VGPriorMult=1.0, got %.6f", anthroResp.Effective.VGPriorMult)
	}

	// Invalid weight -> 400.
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/weight", strings.NewReader(`{"weight_kg":10}`)))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for out-of-range weight, got %d", rec.Code)
	}

	// Valid POST /api/weight -> 201 and GET /api/weight lists it.
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/weight", bytes.NewBufferString(`{"weight_kg":82.5,"body_fat_pct":22.0,"source":"withings"}`)))
	if rec.Code != http.StatusCreated {
		t.Fatalf("POST /api/weight status=%d body=%s", rec.Code, rec.Body.String())
	}
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/weight?days=30", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/weight status=%d", rec.Code)
	}
	var wResp struct {
		Measurements []WeightMeasurement        `json:"measurements"`
		Effective    EffectiveBodyComposition `json:"effective"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &wResp); err != nil {
		t.Fatal(err)
	}
	if len(wResp.Measurements) != 1 || wResp.Measurements[0].WeightKg != 82.5 || wResp.Measurements[0].Source != "withings" {
		t.Fatalf("unexpected GET /api/weight response: %+v", wResp.Measurements)
	}
	if wResp.Effective.FFMSource != "measured_bf" {
		t.Fatalf("expected measured_bf after weight POST, got %q", wResp.Effective.FFMSource)
	}

	// Invalid calibration tier -> 400.
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/physiology/calibrate", strings.NewReader(`{"tier":"tier99"}`)))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for invalid calibration tier, got %d", rec.Code)
	}
}
