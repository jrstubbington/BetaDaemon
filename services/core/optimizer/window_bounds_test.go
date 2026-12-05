package optimizer

import (
	"math"
	"testing"
	"time"

	"betadaemon/core/mpc"
)

func buildFlatTimeline(start time.Time, steps int, bg float64) []mpc.TimeStep {
	timeline := make([]mpc.TimeStep, steps)
	for i := 0; i < steps; i++ {
		ts := start.Add(time.Duration(i*5) * time.Minute)
		timeline[i] = mpc.TimeStep{
			Timestamp:    ts.UTC().Format(time.RFC3339),
			BGError:      bg,
			HasBG:        true,
			BGSource:     "cgm",
			BasalRateUHr: 0.75,
		}
	}
	return timeline
}

func TestDynamicWindowBoundsLowFatLowProteinBaseline(t *testing.T) {
	t0 := time.Date(2026, 5, 25, 0, 0, 0, 0, time.UTC)
	timeline := buildFlatTimeline(t0, 300, 115.0)
	evalStartIdx := 120 // 10h in, plenty of prior & post history

	// Standard low-fat / low-protein meal at t+5m (30g C, 8g F, 10g P)
	timeline[evalStartIdx+1].CarbsG = 30.0
	timeline[evalStartIdx+1].FatG = 8.0
	timeline[evalStartIdx+1].ProteinG = 10.0
	timeline[evalStartIdx+1].ActiveInsulin = 3.0

	bounds := ComputeDynamicWindowBounds(timeline, evalStartIdx, DefaultDynamicWindowConfig())
	if bounds.Excluded {
		t.Fatalf("unexpectedly excluded: %s", bounds.ExclusionReason)
	}
	if bounds.PriorContamination {
		t.Fatalf("expected no prior contamination, got %+v", bounds)
	}
	if bounds.WarmupSteps != DefaultWarmupSteps {
		t.Errorf("WarmupSteps = %d (%.1fh), want %d (4.0h)", bounds.WarmupSteps, float64(bounds.WarmupSteps)*5.0/60.0, DefaultWarmupSteps)
	}
	// With FastingFFABaseline restored to 450 mg, a light meal's tail is the 6.0h
	// default plus at most a few steps: the post-meal FFA dip must recover past
	// 450 + 5% before the physics-decay criterion is met (the coupled fasting FFA
	// level sits slightly above the 450 anchor under the clinical-Fiasp transit).
	if bounds.TailSteps < DefaultTailSteps || bounds.TailSteps > DefaultTailSteps+6 {
		t.Errorf("TailSteps = %d (%.1fh), want [%d, %d] (6.0-6.5h)", bounds.TailSteps,
			float64(bounds.TailSteps)*5.0/60.0, DefaultTailSteps, DefaultTailSteps+6)
	}

	// Verify backward-compatible FixedWindowConfig preserves 6h/6h even on heavy meals.
	timeline[evalStartIdx+1].CarbsG = 118.0
	timeline[evalStartIdx+1].FatG = 63.0
	timeline[evalStartIdx+1].ProteinG = 41.0
	fixedBounds := ComputeDynamicWindowBounds(timeline, evalStartIdx, FixedWindowConfig())
	if fixedBounds.WarmupSteps != LegacyFixedContextSteps || fixedBounds.TailSteps != LegacyFixedEvalSteps {
		t.Errorf("FixedWindowConfig got warmup=%d tail=%d, want %d/%d",
			fixedBounds.WarmupSteps, fixedBounds.TailSteps, LegacyFixedContextSteps, LegacyFixedEvalSteps)
	}
}

func TestDynamicWindowBoundsHeavyFatAndHighProteinTail(t *testing.T) {
	t0 := time.Date(2026, 5, 25, 0, 0, 0, 0, time.UTC)
	evalStartIdx := 120

	// 1. Heavy-fat CS#43-like meal (118g C, 63g F, 41g P) spread across 4 buckets
	timelineHeavyFat := buildFlatTimeline(t0, 320, 120.0)
	for j := 0; j < 4; j++ {
		timelineHeavyFat[evalStartIdx+1+j].CarbsG = 118.0 / 4.0
		timelineHeavyFat[evalStartIdx+1+j].FatG = 63.0 / 4.0
		timelineHeavyFat[evalStartIdx+1+j].ProteinG = 41.0 / 4.0
	}
	timelineHeavyFat[evalStartIdx+1].ActiveInsulin = 8.0

	bHeavy := ComputeDynamicWindowBounds(timelineHeavyFat, evalStartIdx, DefaultDynamicWindowConfig())
	if bHeavy.Excluded {
		t.Fatalf("heavy-fat meal excluded: %s", bHeavy.ExclusionReason)
	}
	if math.Abs(bHeavy.AnchorFatG-63.0) > 1e-6 {
		t.Fatalf("AnchorFatG = %.2f, want 63.0", bHeavy.AnchorFatG)
	}
	if bHeavy.TailSteps != MaxTailSteps {
		t.Errorf("heavy-fat TailSteps = %d (%.1fh), want %d (12.0h)", bHeavy.TailSteps, float64(bHeavy.TailSteps)*5.0/60.0, MaxTailSteps)
	}

	// 2. Threshold fat meal (30g F, spread across 2 buckets) -> [10h, 12h]
	timelineThreshFat := buildFlatTimeline(t0, 320, 120.0)
	timelineThreshFat[evalStartIdx+1].CarbsG = 40.0
	timelineThreshFat[evalStartIdx+1].FatG = 15.0
	timelineThreshFat[evalStartIdx+1].ProteinG = 10.0
	timelineThreshFat[evalStartIdx+2].FatG = 15.0
	bThreshFat := ComputeDynamicWindowBounds(timelineThreshFat, evalStartIdx, DefaultDynamicWindowConfig())
	if bThreshFat.TailSteps < MinHeavyTailSteps || bThreshFat.TailSteps > MaxTailSteps {
		t.Errorf("threshold fat TailSteps = %d, want [%d, %d] (10-12h)", bThreshFat.TailSteps, MinHeavyTailSteps, MaxTailSteps)
	}

	// 3. High-protein / low-fat meal (20g C, 8g F, 35g P) -> [10h, 12h]
	timelineHighProt := buildFlatTimeline(t0, 320, 120.0)
	timelineHighProt[evalStartIdx+1].CarbsG = 20.0
	timelineHighProt[evalStartIdx+1].FatG = 8.0
	timelineHighProt[evalStartIdx+1].ProteinG = 35.0
	timelineHighProt[evalStartIdx+1].ActiveInsulin = 2.0
	bHighProt := ComputeDynamicWindowBounds(timelineHighProt, evalStartIdx, DefaultDynamicWindowConfig())
	if bHighProt.TailSteps < MinHeavyTailSteps || bHighProt.TailSteps > MaxTailSteps {
		t.Errorf("high-protein TailSteps = %d, want [%d, %d] (10-12h)", bHighProt.TailSteps, MinHeavyTailSteps, MaxTailSteps)
	}
}

func TestDynamicWindowBoundsPriorMealAndBolusWarmup(t *testing.T) {
	t0 := time.Date(2026, 5, 25, 0, 0, 0, 0, time.UTC)
	evalStartIdx := 120 // 10h

	// 1. Prior meal >= 20g carbs at -5.5h (66 steps before evalStartIdx)
	tlMeal := buildFlatTimeline(t0, 260, 120.0)
	tlMeal[evalStartIdx-66].CarbsG = 25.0
	tlMeal[evalStartIdx-66].FatG = 6.0
	tlMeal[evalStartIdx+1].CarbsG = 25.0
	tlMeal[evalStartIdx+1].FatG = 6.0
	bMeal := ComputeDynamicWindowBounds(tlMeal, evalStartIdx, DefaultDynamicWindowConfig())
	if !bMeal.PriorContamination {
		t.Fatalf("expected PriorContamination=true for 25g carb meal at -5.5h")
	}
	if bMeal.WarmupSteps < MinExtendedWarmupSteps || bMeal.WarmupSteps > MaxWarmupSteps {
		t.Errorf("WarmupSteps = %d, want [%d, %d] (6-8h)", bMeal.WarmupSteps, MinExtendedWarmupSteps, MaxWarmupSteps)
	}
	if bMeal.ContextStartIdx > evalStartIdx-66 {
		t.Errorf("ContextStartIdx=%d did not include prior meal at %d", bMeal.ContextStartIdx, evalStartIdx-66)
	}

	// 2. Prior meal >= 15g fat (0g carbs, 18g fat) at -4.5h (54 steps before evalStartIdx)
	tlFat := buildFlatTimeline(t0, 260, 120.0)
	tlFat[evalStartIdx-54].FatG = 18.0
	tlFat[evalStartIdx+1].CarbsG = 25.0
	bFat := ComputeDynamicWindowBounds(tlFat, evalStartIdx, DefaultDynamicWindowConfig())
	if !bFat.PriorContamination || bFat.WarmupSteps < MinExtendedWarmupSteps || bFat.WarmupSteps > MaxWarmupSteps {
		t.Errorf("expected extended warmup [72,96] for 18g fat at -4.5h, got %+v", bFat)
	}

	// 3. Prior bolus >= 1.0U at -7.5h (90 steps) -> hard capped at 8h (96 steps)
	tlBolus := buildFlatTimeline(t0, 260, 120.0)
	tlBolus[evalStartIdx-90].ActiveInsulin = 1.5
	tlBolus[evalStartIdx+1].CarbsG = 25.0
	bBolus := ComputeDynamicWindowBounds(tlBolus, evalStartIdx, DefaultDynamicWindowConfig())
	if !bBolus.PriorContamination {
		t.Fatalf("expected PriorContamination=true for 1.5U bolus at -7.5h")
	}
	if bBolus.WarmupSteps != MaxWarmupSteps {
		t.Errorf("WarmupSteps = %d, want hard cap %d (8h)", bBolus.WarmupSteps, MaxWarmupSteps)
	}

	// 4. Prior extended bolus summing >= 1.0U (1.5 U/hr for 60m = 1.5U) at -6h (72 steps)
	tlExt := buildFlatTimeline(t0, 260, 120.0)
	for k := 0; k < 12; k++ {
		tlExt[evalStartIdx-72+k].ExtendedInsulinUHr = 1.5
	}
	tlExt[evalStartIdx+1].CarbsG = 25.0
	bExt := ComputeDynamicWindowBounds(tlExt, evalStartIdx, DefaultDynamicWindowConfig())
	if !bExt.PriorContamination || bExt.WarmupSteps < MinExtendedWarmupSteps || bExt.WarmupSteps > MaxWarmupSteps {
		t.Errorf("expected extended warmup [72,96] for 1.5U extended wave at -6h, got %+v", bExt)
	}

	// 5. Sub-threshold snack/bolus (10g C, 5g F, 0.5U) at -5.5h -> stays at 4h default
	tlSmall := buildFlatTimeline(t0, 260, 120.0)
	tlSmall[evalStartIdx-66].CarbsG = 10.0
	tlSmall[evalStartIdx-66].FatG = 5.0
	tlSmall[evalStartIdx-66].ActiveInsulin = 0.5
	tlSmall[evalStartIdx+1].CarbsG = 25.0
	bSmall := ComputeDynamicWindowBounds(tlSmall, evalStartIdx, DefaultDynamicWindowConfig())
	if bSmall.PriorContamination {
		t.Errorf("expected no PriorContamination for sub-threshold snack, got %+v", bSmall)
	}
	if bSmall.WarmupSteps != DefaultWarmupSteps {
		t.Errorf("WarmupSteps = %d, want default %d (4h)", bSmall.WarmupSteps, DefaultWarmupSteps)
	}
}

func TestDynamicWindowBoundsExclusionTruncationAndRMSEHygiene(t *testing.T) {
	t0 := time.Date(2026, 5, 25, 0, 0, 0, 0, time.UTC)
	evalStartIdx := 120
	timeline := buildFlatTimeline(t0, 320, 110.0)
	timeline[evalStartIdx+1].CarbsG = 100.0
	timeline[evalStartIdx+1].FatG = 60.0
	timeline[evalStartIdx+1].ProteinG = 35.0
	timeline[evalStartIdx+1].ActiveInsulin = 8.0

	// Corrupt BG from T+7h onward (+300 mg/dL site leak spike) and mark excluded.
	evalStartTS, _ := time.Parse(time.RFC3339, timeline[evalStartIdx].Timestamp)
	exclStart := evalStartTS.Add(7 * time.Hour)
	exclEnd := evalStartTS.Add(15 * time.Hour)
	for i := evalStartIdx + 84; i < len(timeline); i++ {
		timeline[i].BGError = 410.0
	}
	excl := []ExclusionInterval{{Start: exclStart, End: exclEnd, Reason: "site_leak"}}

	win, bounds, ok := BuildDynamicCalibrationWindow(timeline, evalStartIdx, DefaultDynamicWindowConfig(), excl...)
	if !ok {
		t.Fatalf("expected valid truncated window, got excluded: %s", bounds.ExclusionReason)
	}
	if !bounds.TruncatedByExclusion {
		t.Errorf("expected TruncatedByExclusion=true")
	}
	if bounds.TailSteps != 84 {
		t.Errorf("TailSteps = %d (%.1fh), want 84 (7.0h)", bounds.TailSteps, float64(bounds.TailSteps)*5.0/60.0)
	}
	if WindowOverlapsExclusions(win, excl) {
		t.Errorf("truncated CalibrationWindow must not overlap exclusion interval")
	}

	rmseClean, obsClean := EvaluateStubbingtonWindowsRMSE(81.87, DefaultStubbingtonParams(), []CalibrationWindow{win}, nil, false)
	if obsClean != 84 {
		t.Errorf("expected 84 scored observations before exclusion, got %d", obsClean)
	}
	if rmseClean > 150.0 {
		t.Errorf("expected clean RMSE without +300 mg/dL exclusion leak, got %.1f", rmseClean)
	}

	// Defense-in-depth: even if an un-truncated window has an interior exclusion spike,
	// EvaluateStubbingtonWindowsRMSEWithExclusions must skip excluded timestamps.
	untrimmedWin := CalibrationWindow{
		Context: timeline[bounds.ContextStartIdx:evalStartIdx],
		Eval:    timeline[evalStartIdx : evalStartIdx+144],
	}
	rmseGuarded, obsGuarded := EvaluateStubbingtonWindowsRMSEWithExclusions(81.87, DefaultStubbingtonParams(), []CalibrationWindow{untrimmedWin}, nil, false, excl)
	if obsGuarded != 84 || math.Abs(rmseGuarded-rmseClean) > 1e-9 {
		t.Errorf("exclusion-guarded RMSE mismatch: guarded=(%.4f, %d) vs truncated=(%.4f, %d)",
			rmseGuarded, obsGuarded, rmseClean, obsClean)
	}

	// Exclusion starting too early (T+15m -> only 3 eval steps < MinEvalSteps) cleanly rejects window.
	earlyExcl := []ExclusionInterval{{
		Start:  evalStartTS.Add(15 * time.Minute),
		End:    evalStartTS.Add(4 * time.Hour),
		Reason: "occlusion",
	}}
	_, earlyBounds, earlyOK := BuildDynamicCalibrationWindow(timeline, evalStartIdx, DefaultDynamicWindowConfig(), earlyExcl...)
	if earlyOK || !earlyBounds.Excluded {
		t.Errorf("expected window with <6 valid eval steps before exclusion to be excluded, got ok=%v bounds=%+v", earlyOK, earlyBounds)
	}

	// Missing trailing CGM observations past T+8h caps tail at 8h (96 steps).
	tlMissingObs := buildFlatTimeline(t0, 320, 110.0)
	tlMissingObs[evalStartIdx+1].CarbsG = 100.0
	tlMissingObs[evalStartIdx+1].FatG = 60.0
	tlMissingObs[evalStartIdx+1].ProteinG = 35.0
	for i := evalStartIdx + 96; i < len(tlMissingObs); i++ {
		tlMissingObs[i].HasBG = false
		tlMissingObs[i].BGError = 0
	}
	bObs := ComputeDynamicWindowBounds(tlMissingObs, evalStartIdx, DefaultDynamicWindowConfig())
	if !bObs.TruncatedByObs || bObs.TailSteps != 96 {
		t.Errorf("expected TruncatedByObs=true and TailSteps=96, got TruncatedByObs=%v TailSteps=%d", bObs.TruncatedByObs, bObs.TailSteps)
	}
}
