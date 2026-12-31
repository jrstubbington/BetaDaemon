package main

import (
	"encoding/json"
	"math"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestHandleGetCaseStudiesCausalISMAndNoFutureLeakage(t *testing.T) {
	conn := setupTestSyncCoherenceDB(t)
	defer conn.Close()
	dbMu.Lock()
	oldDB := db
	db = conn
	dbMu.Unlock()
	t.Cleanup(func() {
		dbMu.Lock()
		db = oldDB
		dbMu.Unlock()
	})

	if _, err := conn.Exec(`INSERT OR REPLACE INTO user_settings (key, value) VALUES ('icr', 10.0), ('cf', 40.0), ('target_bg', 110.0)`); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(`INSERT INTO basal_rates (timestamp, rate_u_hr) VALUES ('2026-01-01 00:00:00', 1.1)`); err != nil {
		t.Fatal(err)
	}

	localNow := time.Now().Local()
	day := time.Date(localNow.Year(), localNow.Month(), localNow.Day()-2, 0, 0, 0, 0, localNow.Location())
	priorMeal := day.Add(-10 * time.Hour)
	eventTime := day.Add(12 * time.Hour)
	evalStart := eventTime.UTC().Add(-5 * time.Minute).Truncate(5 * time.Minute)

	// Seed a clear pre-t0 insulin-sensitivity shift: BG drops rapidly after a prior meal+bolus.
	seedCGMBetween(t, conn, day.Add(-36*time.Hour), day.Add(24*time.Hour), func(ts time.Time) float64 {
		dp := ts.Sub(priorMeal).Minutes()
		if dp >= 0 && dp <= 240 {
			return math.Max(68.0, 165.0-0.40*dp)
		}
		de := ts.Sub(eventTime).Minutes()
		if de >= 0 && de <= 180 {
			return 115.0 + 45.0*math.Sin(math.Pi*de/180.0)
		}
		return 112.0
	})
	if _, err := conn.Exec(`INSERT INTO meals (timestamp, carbs_g, fat_g, protein_g, name) VALUES (?, 50, 8, 12, 'Prior Meal')`,
		priorMeal.UTC().Format(time.RFC3339)); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(`INSERT INTO insulin_doses (timestamp, units, type) VALUES (?, 6.0, 'rapid')`,
		priorMeal.UTC().Format(time.RFC3339)); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(`INSERT INTO meals (timestamp, carbs_g, fat_g, protein_g, name) VALUES (?, 55, 10, 15, 'Target Meal')`,
		eventTime.UTC().Format(time.RFC3339)); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(`INSERT INTO insulin_doses (timestamp, units, type) VALUES (?, 5.5, 'rapid')`,
		eventTime.UTC().Format(time.RFC3339)); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(`INSERT INTO case_studies (created_at, event_timestamp, event_type, label, carbs_g, insulin_u, starting_bg) VALUES (?, ?, 'meal', 'Target Meal', 55, 5.5, 115)`,
		time.Now().UTC().Format(time.RFC3339), eventTime.UTC().Format(time.RFC3339)); err != nil {
		t.Fatal(err)
	}

	champ := FetchChampionParameters()
	getResp := func(query string) CaseStudyResponse {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, "/api/casestudies"+query, nil)
		rec := httptest.NewRecorder()
		handleGetCaseStudies(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET /api/casestudies%s status=%d body=%s", query, rec.Code, rec.Body.String())
		}
		var resp CaseStudyResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatalf("decode response: %v", err)
		}
		if len(resp.Windows) != 1 {
			t.Fatalf("expected 1 window, got %d", len(resp.Windows))
		}
		return resp
	}

	// 1. Default static champion mode (causal_ism=false).
	staticResp := getResp("?auto_basal=true&causal_ism=false")
	if staticResp.CausalISM {
		t.Fatalf("expected CausalISM=false for causal_ism=false")
	}
	if math.Abs(staticResp.Windows[0].AppliedISM-champ[0]) > 1e-12 {
		t.Fatalf("static AppliedISM=%.9f, want champ[0]=%.9f", staticResp.Windows[0].AppliedISM, champ[0])
	}

	// 2. Causal mode (causal_ism=true).
	causalResp := getResp("?auto_basal=true&causal_ism=true")
	if !causalResp.CausalISM {
		t.Fatalf("expected CausalISM=true for causal_ism=true")
	}
	firstISM := causalResp.Windows[0].AppliedISM
	if math.IsNaN(firstISM) || math.IsInf(firstISM, 0) || firstISM <= 0 {
		t.Fatalf("invalid causal AppliedISM=%v", firstISM)
	}
	if math.Abs(firstISM-champ[0]) < 1e-4 {
		t.Fatalf("expected causal AppliedISM to adapt away from static champ[0]=%.6f, got %.6f", champ[0], firstISM)
	}

	// 3. Strict zero-future-leakage invariance: spike all BG readings strictly AFTER evalStartTime.
	if _, err := conn.Exec(`UPDATE bg_readings SET value_mgdl = value_mgdl + 150.0 WHERE timestamp > ?`, evalStart.Format(time.RFC3339)); err != nil {
		t.Fatal(err)
	}
	mutatedResp := getResp("?auto_basal=true&causal_ism=true")
	secondISM := mutatedResp.Windows[0].AppliedISM
	if math.Abs(secondISM-firstISM) > 1e-12 {
		t.Fatalf("future leakage detected: AppliedISM changed from %.12f to %.12f after post-t0 BG mutation", firstISM, secondISM)
	}
}
