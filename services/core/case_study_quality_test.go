package main

import (
	"bytes"
	"database/sql"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	_ "github.com/mattn/go-sqlite3"

	"betadaemon/core/mpc"
	"betadaemon/pkg/dbschema"
)

func TestClassifyCaseStudyDataQuality(t *testing.T) {
	makeSteps := func(n, op5Count int) []mpc.TimeStep {
		steps := make([]mpc.TimeStep, n)
		for i := range steps {
			if i < op5Count {
				steps[i].OP5BasalState = "automated"
			}
		}
		return steps
	}

	t.Run("verified_full_op5", func(t *testing.T) {
		q, r, pct := classifyCaseStudyDataQuality(nil, makeSteps(10, 10), false, "", false, "", "", true)
		if q != "verified" || r != "" || pct != 100.0 {
			t.Fatalf("got (%q, %q, %.1f), want (verified, '', 100.0)", q, r, pct)
		}
	})

	t.Run("verified_at_50pct_op5", func(t *testing.T) {
		q, _, pct := classifyCaseStudyDataQuality(nil, makeSteps(10, 5), false, "", false, "", "", true)
		if q != "verified" || pct != 50.0 {
			t.Fatalf("got (%q, %.1f), want (verified, 50.0)", q, pct)
		}
	})

	t.Run("no_op5_telemetry_below_50pct", func(t *testing.T) {
		q, r, pct := classifyCaseStudyDataQuality(nil, makeSteps(10, 4), false, "", false, "", "", true)
		if q != "no_op5_telemetry" || r == "" || pct != 40.0 {
			t.Fatalf("got (%q, %q, %.1f), want (no_op5_telemetry, non-empty, 40.0)", q, r, pct)
		}
	})

	t.Run("no_op5_not_flagged_when_not_expected", func(t *testing.T) {
		q, _, pct := classifyCaseStudyDataQuality(nil, makeSteps(10, 0), false, "", false, "", "", false)
		if q != "verified" || pct != 0.0 {
			t.Fatalf("got (%q, %.1f), want (verified, 0.0)", q, pct)
		}
	})

	t.Run("ai_estimate_flagged", func(t *testing.T) {
		steps := makeSteps(10, 10)
		steps[2].MealSourceConfidence = dbschema.MealSourceAIEstimate
		q, _, _ := classifyCaseStudyDataQuality(nil, steps, false, "", false, "", "", true)
		if q != "ai_estimate" {
			t.Fatalf("got %q, want ai_estimate", q)
		}
	})

	t.Run("ai_estimate_in_prior_3h_context_flagged", func(t *testing.T) {
		ctx := makeSteps(48, 48)
		ctx[len(ctx)-16].MealSourceConfidence = dbschema.MealSourceAIEstimate // 80 min prior
		q, r, _ := classifyCaseStudyDataQuality(ctx, makeSteps(10, 10), false, "", false, "", "", true)
		if q != "ai_estimate" || r != "Active AI-estimated meal in prior 3h window" {
			t.Fatalf("got (%q, %q), want (ai_estimate, 'Active AI-estimated meal in prior 3h window')", q, r)
		}
	})

	t.Run("ai_estimate_older_than_3h_context_ignored", func(t *testing.T) {
		ctx := makeSteps(48, 48)
		ctx[len(ctx)-37].MealSourceConfidence = dbschema.MealSourceAIEstimate // >3h prior
		q, r, _ := classifyCaseStudyDataQuality(ctx, makeSteps(10, 10), false, "", false, "", "", true)
		if q != "verified" || r != "" {
			t.Fatalf("got (%q, %q), want (verified, '')", q, r)
		}
	})

	t.Run("ethanol_flagged_above_threshold", func(t *testing.T) {
		steps := makeSteps(10, 10)
		steps[1].AlcoholGrams = 14.0
		q, _, _ := classifyCaseStudyDataQuality(nil, steps, false, "", false, "", "", true)
		if q != "ethanol" {
			t.Fatalf("got %q, want ethanol", q)
		}
	})

	t.Run("ethanol_in_prior_3h_context_flagged", func(t *testing.T) {
		ctx := makeSteps(48, 48)
		ctx[len(ctx)-20].AlcoholGrams = 14.0 // 100 min prior
		q, r, _ := classifyCaseStudyDataQuality(ctx, makeSteps(10, 10), false, "", false, "", "", true)
		if q != "ethanol" || r != "Active alcohol (>1g) in prior 3h window" {
			t.Fatalf("got (%q, %q), want (ethanol, 'Active alcohol (>1g) in prior 3h window')", q, r)
		}
	})

	t.Run("ethanol_older_than_3h_context_ignored", func(t *testing.T) {
		ctx := makeSteps(48, 48)
		ctx[len(ctx)-37].AlcoholGrams = 14.0 // >3h prior
		q, r, _ := classifyCaseStudyDataQuality(ctx, makeSteps(10, 10), false, "", false, "", "", true)
		if q != "verified" || r != "" {
			t.Fatalf("got (%q, %q), want (verified, '')", q, r)
		}
	})

	t.Run("incoherent_maps_to_incomplete_log", func(t *testing.T) {
		q, r, _ := classifyCaseStudyDataQuality(nil, makeSteps(10, 10), false, "", true, "missing bolus", "", true)
		if q != "incomplete_log" || r != "missing bolus" {
			t.Fatalf("got (%q, %q), want (incomplete_log, 'missing bolus')", q, r)
		}
	})

	t.Run("bounds_excluded_maps_to_data_anomaly", func(t *testing.T) {
		q, r, _ := classifyCaseStudyDataQuality(nil, makeSteps(10, 10), true, "exclusion overlaps warmup", false, "", "", true)
		if q != "data_anomaly" || r != "exclusion overlaps warmup" {
			t.Fatalf("got (%q, %q), want (data_anomaly, 'exclusion overlaps warmup')", q, r)
		}
	})

	t.Run("user_overrides_take_precedence", func(t *testing.T) {
		steps := makeSteps(10, 10)
		steps[0].AlcoholGrams = 14.0
		q1, _, _ := classifyCaseStudyDataQuality(nil, steps, false, "", false, "", "incomplete_log", true)
		if q1 != "incomplete_log" {
			t.Fatalf("incomplete_log override got %q", q1)
		}
		q2, _, _ := classifyCaseStudyDataQuality(nil, makeSteps(10, 10), false, "", false, "", "data_anomaly", true)
		if q2 != "data_anomaly" {
			t.Fatalf("data_anomaly override got %q", q2)
		}
	})
}

func TestNormalizeAndHandleCaseStudyQuality(t *testing.T) {
	for _, tc := range []struct {
		in      string
		want    string
		wantErr bool
	}{
		{"", "", false},
		{"  ", "", false},
		{"incomplete_log", "incomplete_log", false},
		{" DATA_ANOMALY ", "data_anomaly", false},
		{"verified", "", true},
		{"bogus", "", true},
	} {
		got, err := NormalizeCaseStudyQualityOverride(tc.in)
		if (err != nil) != tc.wantErr || got != tc.want {
			t.Errorf("NormalizeCaseStudyQualityOverride(%q) = (%q, %v), want (%q, err=%v)", tc.in, got, err, tc.want, tc.wantErr)
		}
	}

	tmpDB := filepath.Join(t.TempDir(), "quality.db")
	conn, err := sql.Open("sqlite3", tmpDB)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	oldDB := db
	db = conn
	defer func() { db = oldDB }()

	_, err = conn.Exec(`CREATE TABLE case_studies (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		created_at TEXT NOT NULL,
		event_timestamp TEXT NOT NULL,
		event_type TEXT NOT NULL,
		label TEXT NOT NULL,
		starred INTEGER DEFAULT 0,
		notes TEXT DEFAULT '',
		carbs_g REAL DEFAULT 0,
		insulin_u REAL DEFAULT 0,
		starting_bg REAL DEFAULT 0,
		data_quality_override TEXT DEFAULT ''
	)`)
	if err != nil {
		t.Fatal(err)
	}
	id, err := SaveCaseStudy("2026-12-21T19:54:00Z", "meal", "Pizza", 132, 9.6, 120)
	if err != nil {
		t.Fatal(err)
	}

	// Wrong HTTP method -> 405
	reqGet := httptest.NewRequest(http.MethodGet, "/api/casestudies/quality", nil)
	recGet := httptest.NewRecorder()
	handleCaseStudyQuality(recGet, reqGet)
	if recGet.Code != http.StatusMethodNotAllowed {
		t.Fatalf("GET status = %d, want 405", recGet.Code)
	}

	// Invalid override -> 400
	reqBad := httptest.NewRequest(http.MethodPut, "/api/casestudies/quality", bytes.NewBufferString(`{"id":1,"data_quality_override":"nope"}`))
	recBad := httptest.NewRecorder()
	handleCaseStudyQuality(recBad, reqBad)
	if recBad.Code != http.StatusBadRequest {
		t.Fatalf("invalid PUT status = %d, want 400", recBad.Code)
	}

	// Valid override -> 200 and persisted
	body := bytes.NewBufferString(`{"id":1,"data_quality_override":"incomplete_log"}`)
	reqOK := httptest.NewRequest(http.MethodPut, "/api/casestudies/quality", body)
	recOK := httptest.NewRecorder()
	handleCaseStudyQuality(recOK, reqOK)
	if recOK.Code != http.StatusOK {
		t.Fatalf("valid PUT status = %d, want 200", recOK.Code)
	}
	studies := FetchCaseStudies()
	if len(studies) != 1 || studies[0].ID != int(id) || studies[0].DataQualityOverride != "incomplete_log" {
		t.Fatalf("unexpected persisted case study: %+v", studies)
	}
}
