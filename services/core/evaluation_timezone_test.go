package main

import (
	"math"
	"testing"
	"time"

	"betadaemon/core/mpc"
)

func TestDefaultResidualLocationIgnoresUTCTZ(t *testing.T) {
	t.Setenv("BETADAEMON_TIMEZONE", "")
	t.Setenv("TZ", "UTC")

	loc := defaultResidualLocation()
	if loc.String() != "America/Chicago" {
		t.Fatalf("expected America/Chicago under TZ=UTC with BETADAEMON_TIMEZONE unset, got %s", loc.String())
	}

	t.Setenv("BETADAEMON_TIMEZONE", "America/New_York")
	locNY := defaultResidualLocation()
	if locNY.String() != "America/New_York" {
		t.Fatalf("expected BETADAEMON_TIMEZONE=America/New_York to take precedence, got %s", locNY.String())
	}
}

func TestEvaluateSingleWindowTimezoneIndependentOfTimeLocal(t *testing.T) {
	setupTestDB(t)
	origLocal := time.Local
	defer func() {
		time.Local = origLocal
	}()

	// Build a dawn/morning window (04:00-10:00 CST == 10:00-16:00 UTC) so circadian Dawn/IS
	// forcing differs sharply between UTC and America/Chicago.
	startUTC := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	makeSteps := func(offset, count int) []mpc.TimeStep {
		steps := make([]mpc.TimeStep, count)
		for i := 0; i < count; i++ {
			ts := startUTC.Add(time.Duration(offset+i) * 5 * time.Minute)
			steps[i] = mpc.TimeStep{
				Timestamp:     ts.Format(time.RFC3339),
				BGError:       120.0,
				HasBG:         true,
				BasalRateUHr:  1.1,
				TimeSinceMeal: 480.0 + float64(offset+i)*5.0,
			}
		}
		return steps
	}
	ctxSteps := makeSteps(0, 24)  // 2h warmup (04:00-06:00 CST / 10:00-12:00 UTC)
	evalSteps := makeSteps(24, 36) // 3h eval (06:00-09:00 CST / 12:00-15:00 UTC)

	mCfg := struct {
		Name            string
		ModelType       string
		EnableLSTM      bool
		IsBaseline      bool
		EnableAutoBasal bool
	}{"Stubbington-Padova", "stubbington", false, false, false}

	t.Setenv("BETADAEMON_TIMEZONE", "")
	chiLoc, err := time.LoadLocation("America/Chicago")
	if err != nil {
		t.Fatalf("load America/Chicago: %v", err)
	}

	// Evaluate with process time.Local == UTC and TZ=UTC (simulating container).
	t.Setenv("TZ", "UTC")
	time.Local = time.UTC
	predsUTC, _ := evaluateSingleWindow(mCfg, 83.91, ctxSteps, evalSteps)

	// Evaluate with process time.Local == America/Chicago.
	t.Setenv("TZ", "America/Chicago")
	time.Local = chiLoc
	predsChi, _ := evaluateSingleWindow(mCfg, 83.91, ctxSteps, evalSteps)

	if len(predsUTC) == 0 || len(predsUTC) != len(predsChi) {
		t.Fatalf("prediction length mismatch: utc=%d chi=%d", len(predsUTC), len(predsChi))
	}
	maxDiff := 0.0
	for i := range predsUTC {
		if d := math.Abs(predsUTC[i] - predsChi[i]); d > maxDiff {
			maxDiff = d
		}
	}
	if maxDiff > 1e-9 {
		t.Fatalf("evaluateSingleWindow depended on process time.Local (UTC vs America/Chicago maxDiff=%.6f mg/dL)", maxDiff)
	}
}
