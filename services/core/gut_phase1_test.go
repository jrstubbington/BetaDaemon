package main

import (
	"math"
	"testing"
	"time"

	"betadaemon/core/model/stubbington"
	"betadaemon/core/mpc"
)

func TestSpreadMealMacrosPropagatesGI(t *testing.T) {
	// 360g total macro mass => mealDurationMin = ceil(360/22) = 17 min => steps = ceil(17/5) = 4 buckets.
	history := make([]mpc.TimeStep, 8)
	baseTime := time.Date(2026, 5, 26, 0, 0, 0, 0, time.UTC)
	for i := range history {
		history[i].Timestamp = baseTime.Add(time.Duration(i*5) * time.Minute).Format(time.RFC3339)
	}

	history[1].CarbsG = 200.0
	history[1].SugarsG = 16.0
	history[1].FatG = 80.0
	history[1].ProteinG = 60.0
	history[1].FiberG = 20.0
	history[1].GlycemicIndex = 71.0

	// Overlapping meal starting on bucket 3 (24g carbs => 2 min => 1 bucket) with GI=90.
	history[3].CarbsG = 20.0
	history[3].FatG = 2.0
	history[3].ProteinG = 2.0
	history[3].GlycemicIndex = 90.0

	spread := spreadMealMacros(history)

	// Buckets 1 and 2 receive only Meal 1 => GI must equal 71.0 on every spread chunk.
	for _, idx := range []int{1, 2, 4} {
		if math.Abs(spread[idx].GlycemicIndex-71.0) > 1e-9 {
			t.Fatalf("bucket %d: expected GI 71.0, got %.4f", idx, spread[idx].GlycemicIndex)
		}
	}

	// Bucket 3 overlaps 50g of Meal 1 (GI 71) and 20g of Meal 2 (GI 90).
	wantOverlapGI := (71.0*50.0 + 90.0*20.0) / 70.0
	if math.Abs(spread[3].GlycemicIndex-wantOverlapGI) > 1e-9 {
		t.Fatalf("bucket 3: expected carb-weighted GI %.4f, got %.4f", wantOverlapGI, spread[3].GlycemicIndex)
	}

	// Total macros must be conserved.
	var sumC, sumF, sumP float64
	for _, s := range spread {
		sumC += s.CarbsG
		sumF += s.FatG
		sumP += s.ProteinG
	}
	if math.Abs(sumC-220.0) > 1e-9 || math.Abs(sumF-82.0) > 1e-9 || math.Abs(sumP-62.0) > 1e-9 {
		t.Fatalf("macro sum mismatch: C=%.2f F=%.2f P=%.2f", sumC, sumF, sumP)
	}
}

func TestZeroCarbFatProteinMealIngestion(t *testing.T) {
	// 1. Verify predictor.go PredictTrajectory & PredictScheduleTrajectory ingest 0C / 15F / 30P.
	mPred := stubbington.NewStubbingtonModel(81.87, 110.0, 0.85, 720.0)
	mPred.SetWallClockHour(18.0)
	_, statesPred := mpc.PredictTrajectory(
		mPred,
		mpc.BolusPlan{},
		30,
		0.0, 0.0, 15.0, 30.0, 0.0, 0.0,
	)
	if len(statesPred) < 2 {
		t.Fatalf("expected >= 2 state snapshots, got %d", len(statesPred))
	}
	// At t=5m (index 1), mealDurationMin=ceil(45/22)=3m has completed; fat & protein pools must be populated.
	if statesPred[1][stubbington.StateQstoFat] <= 5000.0 {
		t.Fatalf("PredictTrajectory dropped zero-carb fat meal: StateQstoFat=%.1f mg", statesPred[1][stubbington.StateQstoFat])
	}
	if statesPred[1][stubbington.StateQstoProt] <= 10000.0 {
		t.Fatalf("PredictTrajectory dropped zero-carb protein meal: StateQstoProt=%.1f mg", statesPred[1][stubbington.StateQstoProt])
	}

	mSched := stubbington.NewStubbingtonModel(81.87, 110.0, 0.85, 720.0)
	mSched.SetWallClockHour(18.0)
	_, statesSched := mpc.PredictScheduleTrajectory(
		mSched,
		mpc.DoseSchedule{},
		30,
		0.0, 0.0, 15.0, 30.0, 0.0, 0.0,
	)
	if statesSched[1][stubbington.StateQstoFat] <= 5000.0 || statesSched[1][stubbington.StateQstoProt] <= 10000.0 {
		t.Fatalf("PredictScheduleTrajectory dropped zero-carb meal: fat=%.1f prot=%.1f",
			statesSched[1][stubbington.StateQstoFat], statesSched[1][stubbington.StateQstoProt])
	}

	// 2. Verify evaluation.go evaluateSingleWindow ingests 0C / 15F / 30P (using nil DB so test is pure in-memory).
	savedDB := db
	db = nil
	defer func() { db = savedDB }()

	buildHistory := func(withFatProtMeal bool) ([]mpc.TimeStep, []mpc.TimeStep) {
		ctx := make([]mpc.TimeStep, 12)
		eval := make([]mpc.TimeStep, 24)
		t0 := time.Date(2026, 5, 26, 22, 0, 0, 0, time.UTC)
		for i := range ctx {
			ctx[i] = mpc.TimeStep{
				Timestamp:     t0.Add(time.Duration(i*5) * time.Minute).Format(time.RFC3339),
				HasBG:         true,
				BGError:       110.0,
				BasalRateUHr:  0.85,
				TimeSinceMeal: 360.0 + float64(i*5),
			}
		}
		for i := range eval {
			eval[i] = mpc.TimeStep{
				Timestamp:     t0.Add(time.Duration((len(ctx)+i)*5) * time.Minute).Format(time.RFC3339),
				HasBG:         true,
				BGError:       110.0,
				BasalRateUHr:  0.85,
				TimeSinceMeal: 420.0 + float64(i*5),
			}
		}
		if withFatProtMeal {
			eval[0].FatG = 15.0
			eval[0].ProteinG = 30.0
		}
		// Follow with a carb meal 25 min later so the ingested fat brake modulates carb appearance.
		eval[5].CarbsG = 50.0
		eval[5].SugarsG = 10.0
		eval[5].GlycemicIndex = 75.0
		return ctx, eval
	}

	mCfg := struct {
		Name            string
		ModelType       string
		EnableLSTM      bool
		IsBaseline      bool
		EnableAutoBasal bool
	}{"Stubbington-Padova", "stubbington", false, false, false}

	ctxWith, evalWith := buildHistory(true)
	ctxWithout, evalWithout := buildHistory(false)
	predsWith, _ := evaluateSingleWindow(mCfg, 81.87, ctxWith, evalWith)
	predsWithout, _ := evaluateSingleWindow(mCfg, 81.87, ctxWithout, evalWithout)

	maxDiff := 0.0
	for i := range predsWith {
		if d := math.Abs(predsWith[i] - predsWithout[i]); d > maxDiff {
			maxDiff = d
		}
	}
	if maxDiff < 1.0 {
		t.Fatalf("expected evaluateSingleWindow to ingest 0C/15F/30P meal and alter post-meal BG curve, maxDiff=%.4f", maxDiff)
	}
}
