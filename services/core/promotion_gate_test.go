package main

import (
	"encoding/json"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"betadaemon/core/optimizer"
)

func TestShouldPromoteChallenger(t *testing.T) {
	cases := []struct {
		name       string
		champ, chal float64
		want       bool
	}{
		{"reported 35.8 vs 32.7", 35.8, 32.7, true},
		{"reported 94.5 vs 89.6", 94.5, 89.6, true},
		{"2% relative", 100, 98, true},
		{"1.0 mg/dL absolute", 100, 99, true},
		{"too small", 100, 99.5, false},
		{"worse", 30, 31, false},
		{"nan", 30, 0, false},
	}
	for _, c := range cases {
		if got := optimizer.ShouldPromote(c.champ, c.chal); got != c.want {
			t.Errorf("%s: ShouldPromote(%v,%v)=%v want %v", c.name, c.champ, c.chal, got, c.want)
		}
	}
}

func TestChallengerRejectionReason(t *testing.T) {
	// Stale-pre-fix-like champion params are coherent enough to evaluate; use defaults.
	good := optimizer.DefaultStubbingtonParams()
	if r := challengerRejectionReason(good, 32.7, false, true); strings.Contains(r, "bounds") {
		t.Errorf("default params should be in bounds, got %q", r)
	}
	// Absolute cap must not block an improving Challenger (94.5 -> 89.6).
	if r := challengerRejectionReason(good, 89.6, false, true); strings.Contains(r, "cap") {
		t.Errorf("absolute cap applied to relative comparison: %q", r)
	}
	if r := challengerRejectionReason(good, 89.6, false, false); !strings.Contains(r, "cap") {
		t.Errorf("bootstrap should keep absolute cap, got %q", r)
	}
	bad := append([]float64{}, good...)
	bad[0] = 3.5
	if r := challengerRejectionReason(bad, 30, true, true); !strings.Contains(r, "sensitivity") {
		t.Errorf("force must still enforce bounds, got %q", r)
	}
}

func TestFormatCalibrationStatus(t *testing.T) {
	got := formatCalibrationStatus(false, 35.8, 32.7, "coherence score 60/100 below required 70")
	want := "Kept Champion (RMSE 35.8 vs. Challenger 32.7 — rejected: coherence score 60/100 below required 70)"
	if got != want {
		t.Errorf("got %q want %q", got, want)
	}
	if s := formatCalibrationStatus(true, 35.8, 32.7, ""); !strings.HasPrefix(s, "Promoted") {
		t.Errorf("unexpected %q", s)
	}
}

func TestPromotedHighRMSEChampionPersistsAndIsCalibrated(t *testing.T) {
	setupTestDB(t)

	params := optimizer.DefaultStubbingtonParams()
	params[0] = 1.35  // ISM
	params[1] = 1.15  // GER
	params[2] = 0.92  // EGP
	params[16] = 0.88 // Ktr

	if err := SaveChallengerParameters(params, 76.36, true); err != nil {
		t.Fatalf("SaveChallengerParameters: %v", err)
	}
	if !HasCalibratedChampion() {
		t.Fatalf("expected HasCalibratedChampion() == true for promoted RMSE=76.36 champion")
	}
	got := FetchChampionParameters()
	for _, tc := range []struct {
		idx  int
		name string
		want float64
	}{
		{0, "ISM", 1.35},
		{1, "GER", 1.15},
		{2, "EGP", 0.92},
		{16, "Ktr", 0.88},
	} {
		if math.Abs(got[tc.idx]-tc.want) > 1e-9 {
			t.Errorf("%s = %.4f, want %.4f (must not fall back to Population Baseline 1.0)", tc.name, got[tc.idx], tc.want)
		}
	}
}

func TestBodyWeightPersistsInUserSettingsAndValidates(t *testing.T) {
	setupTestDB(t)

	// Default falls back to 81.87 kg.
	if got := GetPatientWeightKg(); math.Abs(got-81.87) > 1e-6 {
		t.Fatalf("default GetPatientWeightKg() = %.2f, want 81.87", got)
	}

	s := UserSettings{
		ICR:              6.5,
		CF:               32.0,
		TargetBG:         110.0,
		MaxAutoBasalRate: 6.0,
		BodyWeightKg:     74.5,
	}
	if err := validateUserSettings(s); err != nil {
		t.Fatalf("validateUserSettings rejected valid weight: %v", err)
	}
	if err := SaveUserSettings(s); err != nil {
		t.Fatalf("SaveUserSettings: %v", err)
	}
	if got := GetPatientWeightKg(); math.Abs(got-74.5) > 1e-6 {
		t.Fatalf("GetPatientWeightKg() = %.2f, want 74.5", got)
	}
	if loaded := GetUserSettings(); math.Abs(loaded.BodyWeightKg-74.5) > 1e-6 {
		t.Fatalf("GetUserSettings().BodyWeightKg = %.2f, want 74.5", loaded.BodyWeightKg)
	}

	// Out-of-bounds body_weight_kg must be rejected.
	for _, badW := range []float64{29.9, 250.1, math.NaN(), math.Inf(1)} {
		bad := s
		bad.BodyWeightKg = badW
		if err := validateUserSettings(bad); err == nil {
			t.Errorf("expected validateUserSettings error for body_weight_kg=%v", badW)
		}
	}

	// Omitting body_weight_kg (0) in SaveUserSettings preserves existing value.
	omitted := UserSettings{ICR: 7.0, CF: 30.0, TargetBG: 110.0, MaxAutoBasalRate: 6.0}
	if err := SaveUserSettings(omitted); err != nil {
		t.Fatalf("SaveUserSettings(omitted): %v", err)
	}
	if got := GetPatientWeightKg(); math.Abs(got-74.5) > 1e-6 {
		t.Fatalf("omitted body_weight_kg overwrote saved value: got %.2f, want 74.5", got)
	}
}

func TestAutoPromotionGuardrailRejectsRunawayChampionUnlessForced(t *testing.T) {
	settings := UserSettings{ICR: 6.5, CF: 32.0, TargetBG: 110.0, MaxAutoBasalRate: 6.0, BodyWeightKg: 81.87}

	// Row 1365-like runaway parameters: ISM=1.814, GER=1.316, EGP=0.765.
	runaway := optimizer.DefaultStubbingtonParams()
	runaway[0] = 1.814
	runaway[1] = 1.316
	runaway[2] = 0.765
	runaway[16] = 1.033

	if r := challengerRejectionReasonWithClinical(runaway, 84.96, false, true, 81.87, 1.0, settings); r == "" {
		t.Fatalf("expected auto-promotion to reject runaway ISM=1.814x")
	} else if !strings.Contains(r, "ISM") {
		t.Errorf("expected rejection reason to mention ISM, got %q", r)
	}
	// Explicit force_promote bypasses the auto-promotion guardrail (hard physiological bounds still hold).
	if r := challengerRejectionReasonWithClinical(runaway, 84.96, true, true, 81.87, 1.0, settings); r != "" {
		t.Errorf("expected force_promote to allow ISM=1.814x inside hard bounds, got %q", r)
	}

	// Clinical CF/ICR divergence check rejects extreme ratio mismatch even when ISM is in [0.65, 1.45].
	inRange := optimizer.DefaultStubbingtonParams()
	inRange[0] = 1.15
	inRange[1] = 1.05
	inRange[2] = 0.95
	tightMismatch := UserSettings{ICR: 2.0, CF: 10.0, TargetBG: 110.0}
	if r := challengerRejectionReasonWithClinical(inRange, 50.0, false, true, 81.87, 1.0, tightMismatch); r == "" {
		t.Errorf("expected clinical CF/ICR divergence guardrail to reject extreme mismatch")
	}

	// Well-aligned parameters within guardrail pass cleanly.
	if r := challengerRejectionReasonWithClinical(inRange, 50.0, false, true, 81.87, 1.0, settings); r != "" {
		t.Errorf("expected aligned parameters to pass guardrail, got %q", r)
	}
}

func TestResetChampionToBaselineAndEndpoint(t *testing.T) {
	setupTestDB(t)

	bad := optimizer.DefaultStubbingtonParams()
	bad[0] = 0.75
	bad[1] = 0.50
	bad[2] = 1.23
	bad[16] = 1.12
	if err := SaveChallengerParameters(bad, 96.1, true); err != nil {
		t.Fatalf("SaveChallengerParameters: %v", err)
	}
	if !HasCalibratedChampion() {
		t.Fatalf("expected HasCalibratedChampion() == true before reset")
	}

	mux := buildAPIMux()
	req := httptest.NewRequest(http.MethodPost, "/api/physiology/reset", nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /api/physiology/reset status = %d, want 200 (body=%s)", rec.Code, rec.Body.String())
	}

	var resp physiologyAPIResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("unmarshal response: %v", err)
	}
	if resp.IsCalibrated {
		t.Errorf("expected is_calibrated=false after reset")
	}
	if resp.InsulinSensitivity != 1.0 || resp.GastricEmptyingRate != 1.0 || resp.EndogenousGlucoseProd != 1.0 || resp.KtrMultiplier != 1.0 {
		t.Errorf("expected neutral 1.0x multipliers after reset, got ISM=%.2f GER=%.2f EGP=%.2f Ktr=%.2f",
			resp.InsulinSensitivity, resp.GastricEmptyingRate, resp.EndogenousGlucoseProd, resp.KtrMultiplier)
	}
	if HasCalibratedChampion() {
		t.Errorf("expected HasCalibratedChampion() == false after reset")
	}
	got := FetchChampionParameters()
	if got[0] != 1.0 || got[1] != 1.0 || got[2] != 1.0 || got[16] != 1.0 {
		t.Errorf("expected FetchChampionParameters() neutral 1.0x after reset, got [%.2f %.2f %.2f %.2f]", got[0], got[1], got[2], got[16])
	}

	var totalRows, activeRows int
	if err := db.QueryRow(`SELECT COUNT(*), COALESCE(SUM(CASE WHEN is_champion = 1 THEN 1 ELSE 0 END), 0) FROM patient_parameters`).Scan(&totalRows, &activeRows); err != nil {
		t.Fatalf("query patient_parameters: %v", err)
	}
	if totalRows != 1 || activeRows != 0 {
		t.Errorf("expected historical row preserved with is_champion=0 (total=1, active=0), got total=%d active=%d", totalRows, activeRows)
	}
}

func TestDurationUntilNextLocalHour(t *testing.T) {
	loc := time.FixedZone("CST", -6*3600)
	before := time.Date(2026, 12, 28, 1, 15, 0, 0, loc)
	if got, want := durationUntilNextLocalHour(before, 3), 105*time.Minute; got != want {
		t.Errorf("before 03:00: got %v, want %v", got, want)
	}
	exact := time.Date(2026, 12, 28, 3, 0, 0, 0, loc)
	if got, want := durationUntilNextLocalHour(exact, 3), 24*time.Hour; got != want {
		t.Errorf("at 03:00: got %v, want %v", got, want)
	}
	after := time.Date(2026, 12, 28, 12, 30, 0, 0, loc)
	if got, want := durationUntilNextLocalHour(after, 3), 14*time.Hour+30*time.Minute; got != want {
		t.Errorf("after 03:00: got %v, want %v", got, want)
	}
}

func TestSaveChallengerParametersDefaultsPVGToOne(t *testing.T) {
	setupTestDB(t)
	short := []float64{1.0, 1.0, 1.0} // len <= 9: p_vg omitted
	if err := SaveChallengerParameters(short, 40.0, true); err != nil {
		t.Fatalf("SaveChallengerParameters: %v", err)
	}
	var pVG float64
	if err := db.QueryRow(`SELECT p_vg FROM patient_parameters ORDER BY id DESC LIMIT 1`).Scan(&pVG); err != nil {
		t.Fatalf("query p_vg: %v", err)
	}
	if math.Abs(pVG-1.0) > 1e-12 {
		t.Fatalf("default saved p_vg = %.6f, want 1.0 (not stale 0.90)", pVG)
	}
}
