package main

import (
	"encoding/json"
	"math"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"betadaemon/core/mpc"
)

func TestEvaluateSingleWindowWithFluxesPopulatesFiniteSeries(t *testing.T) {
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

	t0 := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	makeStep := func(i int, bg, carbs, sugars, fat, protein, bolus float64) mpc.TimeStep {
		return mpc.TimeStep{
			Timestamp:     t0.Add(time.Duration(i*5) * time.Minute).Format(time.RFC3339),
			BGError:       bg,
			HasBG:         true,
			BasalRateUHr:  1.1,
			CarbsG:        carbs,
			SugarsG:       sugars,
			FatG:          fat,
			ProteinG:      protein,
			GlycemicIndex: 65,
			ActiveInsulin: bolus,
			TimeSinceMeal: 240,
		}
	}

	ctx := make([]mpc.TimeStep, 12)
	for i := range ctx {
		ctx[i] = makeStep(i-12, 110.0, 0, 0, 0, 0, 0)
	}
	eval := make([]mpc.TimeStep, 24)
	for i := range eval {
		if i == 1 {
			eval[i] = makeStep(i, 112.0, 60, 20, 12, 15, 6.0)
		} else {
			eval[i] = makeStep(i, 125.0, 0, 0, 0, 0, 0)
		}
	}

	mCfg := struct {
		Name            string
		ModelType       string
		EnableLSTM      bool
		IsBaseline      bool
		EnableAutoBasal bool
	}{
		Name:            "Stubbington-Padova",
		ModelType:       "stubbington",
		EnableAutoBasal: true,
	}

	predsRef, actsRef := evaluateSingleWindow(mCfg, 81.87, ctx, eval)
	preds, acts, fluxes := evaluateSingleWindowWithFluxes(mCfg, 81.87, ctx, eval)

	if len(preds) != len(predsRef) || len(acts) != len(actsRef) {
		t.Fatalf("backward-compat length mismatch: preds %d vs %d, acts %d vs %d", len(preds), len(predsRef), len(acts), len(actsRef))
	}
	for i := range preds {
		if preds[i] != predsRef[i] || acts[i] != actsRef[i] {
			t.Fatalf("step %d mismatch: pred=%.6f/%.6f act=%.6f/%.6f", i, preds[i], predsRef[i], acts[i], actsRef[i])
		}
	}

	wantLen := len(ctx) + len(eval)
	if len(fluxes) != wantLen {
		t.Fatalf("len(fluxes) = %d, want %d", len(fluxes), wantLen)
	}
	if fluxes[0].StepIndex != -len(ctx) || fluxes[len(fluxes)-1].StepIndex != len(eval)-1 {
		t.Fatalf("stepIndex bounds = [%d, %d], want [%d, %d]", fluxes[0].StepIndex, fluxes[len(fluxes)-1].StepIndex, -len(ctx), len(eval)-1)
	}

	maxRa := math.Inf(-1)
	minDisp := math.Inf(1)
	for i, fx := range fluxes {
		if fx.StepIndex != i-len(ctx) {
			t.Fatalf("fluxes[%d].StepIndex = %d, want %d", i, fx.StepIndex, i-len(ctx))
		}
		if math.IsNaN(fx.Ra) || math.IsInf(fx.Ra, 0) ||
			math.IsNaN(fx.Disposal) || math.IsInf(fx.Disposal, 0) ||
			math.IsNaN(fx.NetEGP) || math.IsInf(fx.NetEGP, 0) {
			t.Fatalf("non-finite flux at step %d: %+v", fx.StepIndex, fx)
		}
		if fx.Ra > maxRa {
			maxRa = fx.Ra
		}
		if fx.Disposal < minDisp {
			minDisp = fx.Disposal
		}
	}
	if maxRa <= 0.5 {
		t.Fatalf("expected post-meal Ra peak > 0.5 mg/dL/min, got %.3f", maxRa)
	}
	if minDisp <= 0.0 {
		t.Fatalf("expected strictly positive glucose disposal, got min %.3f", minDisp)
	}
}

func TestHandleGetCaseStudiesSerializesFluxes(t *testing.T) {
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
	mealTime := day.Add(12 * time.Hour)

	seedCGMBetween(t, conn, day.Add(-8*time.Hour), day.Add(24*time.Hour), func(ts time.Time) float64 {
		dt := ts.Sub(mealTime).Minutes()
		if dt >= 0 && dt <= 180 {
			return 115.0 + 40.0*math.Sin(math.Pi*dt/180.0)
		}
		return 112.0
	})
	if _, err := conn.Exec(`INSERT INTO meals (timestamp, carbs_g, fat_g, protein_g, name) VALUES (?, 55, 12, 18, 'Flux Test Meal')`,
		mealTime.UTC().Format(time.RFC3339)); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(`INSERT INTO insulin_doses (timestamp, units, type) VALUES (?, 5.5, 'rapid')`,
		mealTime.UTC().Format(time.RFC3339)); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(`INSERT INTO case_studies (created_at, event_timestamp, event_type, label, carbs_g, insulin_u, starting_bg) VALUES (?, ?, 'meal', 'Flux Test Meal', 55, 5.5, 115)`,
		time.Now().UTC().Format(time.RFC3339), mealTime.UTC().Format(time.RFC3339)); err != nil {
		t.Fatal(err)
	}

	req := httptest.NewRequest(http.MethodGet, "/api/casestudies?auto_basal=true", nil)
	rec := httptest.NewRecorder()
	handleGetCaseStudies(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/casestudies status=%d body=%s", rec.Code, rec.Body.String())
	}

	var resp CaseStudyResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if len(resp.Windows) == 0 {
		t.Fatal("expected at least 1 case study window")
	}
	w := resp.Windows[0]
	if w.FluxUnits != CaseStudyFluxUnits {
		t.Fatalf("fluxUnits = %q, want %q", w.FluxUnits, CaseStudyFluxUnits)
	}
	if len(w.Fluxes) != len(w.ContextBGs)+len(w.ActualBGs) {
		t.Fatalf("len(fluxes) = %d, want %d (ctx=%d + eval=%d)", len(w.Fluxes), len(w.ContextBGs)+len(w.ActualBGs), len(w.ContextBGs), len(w.ActualBGs))
	}
	if len(w.Predictions) == 0 || len(w.ActualBGs) == 0 || math.IsNaN(w.RMSE) {
		t.Fatalf("existing trajectory fields broken: pred=%d act=%d rmse=%v", len(w.Predictions), len(w.ActualBGs), w.RMSE)
	}
	for i, fx := range w.Fluxes {
		if math.IsNaN(fx.Ra) || math.IsInf(fx.Ra, 0) ||
			math.IsNaN(fx.Disposal) || math.IsInf(fx.Disposal, 0) ||
			math.IsNaN(fx.NetEGP) || math.IsInf(fx.NetEGP, 0) {
			t.Fatalf("non-finite serialized flux at %d: %+v", i, fx)
		}
	}
}
