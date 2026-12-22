package mpc

import (
	"fmt"
	"math"
	"os"
	"testing"

	"betadaemon/core/model/stubbington"
)

// Golden characterization tests for the dose-constraint behavior of the MPC
// optimizers (Phase 0, step 0.3 of docs/PROVIDER_PUMP_ABSTRACTION_PLAN.md).
//
// They pin today's hardcoded pump assumptions (0.1 U increments, 15-min
// extended-wave steps, 60-240 min durations, 5-min start/pre-bolus steps,
// 30 U cap, follow-up rules) so a PumpCapabilities refactor can be proven to be
// zero-behavior-change.
//
// Determinism: every CMA-ES call in cmaes_optimizer.go uses a fixed
// cmaes.Options.Seed (42, and 42/137 for the split restarts), and candidate
// costs are written by index, so results do not depend on goroutine
// scheduling. Tests additionally re-run one optimizer and assert bit-identical
// output so any future RNG leak fails loudly instead of flaking.
//
// To regenerate after an INTENTIONAL behavior change:
//
//	GOLDEN_CAPTURE=1 go test -run 'TestGoldenConstraints' -v ./services/core/mpc

const goldenCostTol = 1e-6

// ---------------------------------------------------------------------------
// 1. Pure decoder goldens (cheap, fully deterministic, no RNG)
// ---------------------------------------------------------------------------

func TestGoldenConstraintsDecodeMultiWave(t *testing.T) {
	cases := []struct {
		name            string
		u               []float64
		maxBolus        float64
		maxPre          int
		clampImmediate  bool
		minExtStart     int
		wantImmediate   float64
		wantExtended    float64
		wantFollowUp    float64
		wantExtDurMin   int
		wantExtStartMin int
		wantFollowMin   int
		wantPreBolus    int
		wantBreakdown   string
		wantCapPenalty  bool
	}{
		{
			name:     "mid_values_snap_to_0.1U_and_15min",
			u:        []float64{0.5, 0.123, 0.337, 0.51, 0.2, 0.4, 0.33},
			maxBolus: 30, maxPre: 30, minExtStart: 0,
			wantImmediate: 3.7, wantExtended: 10.1, wantFollowUp: 6.0,
			wantExtDurMin: 150, wantExtStartMin: 20, wantFollowMin: 195, wantPreBolus: -5,
			wantBreakdown: "Imm 3.7U @ +10m + Ext 10.1U/150m (+20m) + FU 6.0U @ +225m",
		},
		{
			name:     "clamp_immediate_forces_zero_and_min_ext_start",
			u:        []float64{0.0, 0.9, 0.2, 1.0, 0.0, 0.0, 0.0},
			maxBolus: 30, maxPre: 30, clampImmediate: true, minExtStart: ImmediateBolusWindowMin,
			wantImmediate: 0, wantExtended: 6.0, wantFollowUp: 0,
			wantExtDurMin: 240, wantExtStartMin: ImmediateBolusWindowMin, wantFollowMin: 260, wantPreBolus: -30,
			wantBreakdown: "Ext 6.0U/240m (+20m)",
		},
		{
			name:     "followup_below_1U_is_dropped",
			u:        []float64{0.5, 0.1, 0.0, 0.5, 0.03, 0.5, 0.0},
			maxBolus: 30, maxPre: 30,
			wantImmediate: 3.0, wantExtended: 0, wantFollowUp: 0,
			wantExtDurMin: 150, wantExtStartMin: 0, wantFollowMin: 150, wantPreBolus: -5,
			wantBreakdown: "Imm 3.0U @ +10m",
		},
		{
			name:     "total_over_cap_is_scaled",
			u:        []float64{0.5, 1.0, 1.0, 0.0, 1.0, 0.5, 0.0},
			maxBolus: 10, maxPre: 15,
			wantCapPenalty: true,
			wantImmediate:  3.3, wantExtended: 3.3, wantFollowUp: 3.3,
			wantExtDurMin: 60, wantExtStartMin: 0, wantFollowMin: 150, wantPreBolus: 0,
			wantBreakdown: "Imm 3.3U @ +15m + Ext 3.3U/60m + FU 3.3U @ +225m",
		},
	}

	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			sched, plan, capPenalty, breakdown := decodeMultiWave(tc.u, tc.maxBolus, tc.maxPre, tc.clampImmediate, tc.minExtStart)
			var ext ExtendedWave
			if len(sched.ExtendedWaves) > 0 {
				ext = sched.ExtendedWaves[0]
			}
			if os.Getenv("GOLDEN_CAPTURE") != "" {
				t.Logf("GOLDEN decodeMultiWave %s: ext=%+v plan=%+v cap=%.3f breakdown=%q sched=%+v",
					tc.name, ext, plan, capPenalty, breakdown, sched)
				return
			}
			if tc.wantCapPenalty != (capPenalty > 0) {
				t.Errorf("capPenalty>0 = %v, want %v (penalty %.3f)", capPenalty > 0, tc.wantCapPenalty, capPenalty)
			}
			// All delivered doses must be multiples of 0.1 U (the pinned increment).
			for _, u := range allDoses(sched) {
				if math.Abs(u*10-math.Round(u*10)) > 1e-9 {
					t.Errorf("dose %.4f U is not a 0.1 U multiple", u)
				}
			}
			if tc.wantBreakdown != "" && breakdown != tc.wantBreakdown {
				t.Errorf("breakdown = %q, want %q", breakdown, tc.wantBreakdown)
			}
			if math.Abs(plan.ImmediateUnits-tc.wantImmediate) > 1e-9 {
				t.Errorf("immediate = %.2f, want %.2f", plan.ImmediateUnits, tc.wantImmediate)
			}
			if tc.wantExtended > 0 {
				if len(sched.ExtendedWaves) != 1 {
					t.Fatalf("want 1 extended wave, got %d", len(sched.ExtendedWaves))
				}
				if math.Abs(ext.TotalUnits-tc.wantExtended) > 1e-9 {
					t.Errorf("extended = %.2f, want %.2f", ext.TotalUnits, tc.wantExtended)
				}
				if ext.DurationMin != tc.wantExtDurMin {
					t.Errorf("extended duration = %d, want %d", ext.DurationMin, tc.wantExtDurMin)
				}
				if ext.DurationMin%15 != 0 || ext.DurationMin < 60 || ext.DurationMin > 240 {
					t.Errorf("extended duration %d violates 15-min step in [60,240]", ext.DurationMin)
				}
			} else if len(sched.ExtendedWaves) != 0 {
				t.Errorf("want no extended wave, got %+v", sched.ExtendedWaves)
			}
		})
	}
}

func allDoses(s DoseSchedule) []float64 {
	var out []float64
	for _, b := range s.Boluses {
		out = append(out, b.Units)
	}
	for _, w := range s.ExtendedWaves {
		out = append(out, w.TotalUnits)
	}
	return out
}

// TestGoldenConstraintsRound01U pins the 0.1 U increment and the <0.05 U floor.
func TestGoldenConstraintsRound01U(t *testing.T) {
	for _, c := range []struct{ in, want float64 }{
		{0, 0}, {0.049, 0}, {0.05, 0.1}, {0.14, 0.1}, {0.15, 0.2}, {1.04, 1.0}, {1.06, 1.1}, {29.96, 30.0},
	} {
		if got := round01U(c.in); math.Abs(got-c.want) > 1e-12 {
			t.Errorf("round01U(%v) = %v, want %v", c.in, got, c.want)
		}
	}
}

// TestGoldenConstraintsSnapStep pins the step snapping used for extended
// durations (15), start delays and pre-bolus offsets (5), and follow-ups (15).
func TestGoldenConstraintsSnapStep(t *testing.T) {
	for _, c := range []struct {
		val, min, max, step float64
		want                int
	}{
		{100, 60, 240, 15, 105}, {107, 60, 240, 15, 105}, {108, 60, 240, 15, 105}, {112.5, 60, 240, 15, 120},
		{10, 60, 240, 15, 60}, {999, 60, 240, 15, 240}, {-47, -45, 30, 5, -45}, {13, 0, 60, 5, 15}, {2.4, 0, 60, 5, 0},
	} {
		if got := snapStep(c.val, c.min, c.max, c.step); got != c.want {
			t.Errorf("snapStep(%v,%v,%v,%v) = %d, want %d", c.val, c.min, c.max, c.step, got, c.want)
		}
	}
}

// ---------------------------------------------------------------------------
// 2. End-to-end optimizer goldens (fixed seeds)
// ---------------------------------------------------------------------------

type goldenOptResult struct {
	Breakdown  string
	TotalDose  float64
	ImmUnits   float64
	DelUnits   float64
	DelayMin   int
	PreBolus   int
	NumBoluses int
	NumWaves   int
	RawCost    float64
}

func summarizeCMAES(r CMAESBolusResult) goldenOptResult {
	return goldenOptResult{
		Breakdown:  r.Breakdown,
		TotalDose:  r.TotalDose,
		ImmUnits:   r.Plan.ImmediateUnits,
		DelUnits:   r.Plan.DelayedUnits,
		DelayMin:   r.Plan.DelayMin,
		PreBolus:   r.Plan.PreBolusMin,
		NumBoluses: len(r.Schedule.Boluses),
		NumWaves:   len(r.Schedule.ExtendedWaves),
		RawCost:    r.RawCost,
	}
}

type goldenOptScenario struct {
	name                        string
	startBG                     float64
	carbs, sugars, fat, protein float64
}

func goldenOptScenarios() []goldenOptScenario {
	return []goldenOptScenario{
		{name: "standard_mixed_dinner", startBG: 115, carbs: 75, sugars: 10, fat: 25, protein: 35},
		{name: "high_fat_high_carb", startBG: 115, carbs: 204, sugars: 20, fat: 81, protein: 56},
	}
}

func runGoldenOptimizers(sc goldenOptScenario) map[string]goldenOptResult {
	const (
		horizonMin = 600
		maxBolus   = 30.0
	)
	history := make([]TimeStep, 24)
	for i := range history {
		history[i] = TimeStep{Timestamp: "2026-12-01T12:00:00Z", BGError: sc.startBG}
	}
	model := func() *stubbington.StubbingtonModel { return tunedChampionModel(81.87, 0.75, 360.0, sc.startBG) }

	out := map[string]goldenOptResult{}

	split := OptimizeBolusSplitCMAES(model().Clone(), history, horizonMin, maxBolus, sc.carbs, sc.sugars, sc.fat, sc.protein, 5, 0, false)
	out["split_cmaes"] = summarizeCMAES(split)

	mw := OptimizeBolusMultiWaveCMAES(model().Clone(), history, horizonMin, maxBolus, sc.carbs, sc.sugars, sc.fat, sc.protein, 5, 0, false)
	out["multiwave_cmaes"] = summarizeCMAES(mw)

	plan, traj, _ := OptimizeBolus(model().Clone(), history, horizonMin, maxBolus, sc.carbs, sc.sugars, sc.fat, sc.protein, 5, 0, false)
	out["grid_search"] = goldenOptResult{
		Breakdown: fmt.Sprintf("Imm %.1f pb=%d Del %.1f @%d", plan.ImmediateUnits, plan.PreBolusMin, plan.DelayedUnits, plan.DelayMin),
		TotalDose: plan.ImmediateUnits + plan.DelayedUnits,
		ImmUnits:  plan.ImmediateUnits, DelUnits: plan.DelayedUnits, DelayMin: plan.DelayMin, PreBolus: plan.PreBolusMin,
		RawCost: EvaluateCost(traj, traj, plan.ImmediateUnits+plan.DelayedUnits),
	}
	return out
}

func TestGoldenConstraintsOptimizers(t *testing.T) {
	capture := os.Getenv("GOLDEN_CAPTURE") != ""
	for _, sc := range goldenOptScenarios() {
		sc := sc
		t.Run(sc.name, func(t *testing.T) {
			got := runGoldenOptimizers(sc)

			if capture {
				for k, v := range got {
					t.Logf("GOLDEN opt %s/%s: %#v", sc.name, k, v)
				}
				return
			}

			// Seed determinism: a second run must be bit-identical.
			again := runGoldenOptimizers(sc)
			for k, v := range got {
				if v != again[k] { // exact: any RNG/scheduling leak must fail loudly
					t.Fatalf("%s/%s non-deterministic:\n first=%#v\nsecond=%#v", sc.name, k, v, again[k])
				}
			}

			for k, g := range got {
				key := sc.name + "/" + k
				want, ok := goldenOptWant[key]
				if !ok {
					t.Errorf("no golden recorded for %s; got %#v", key, g)
					continue
				}
				assertGoldenOpt(t, key, g, want)
			}
		})
	}
}

func assertGoldenOpt(t *testing.T, key string, got, want goldenOptResult) {
	t.Helper()
	if got.Breakdown != want.Breakdown {
		t.Errorf("%s breakdown = %q, want %q", key, got.Breakdown, want.Breakdown)
	}
	if math.Abs(got.ImmUnits-want.ImmUnits) > 1e-9 || math.Abs(got.DelUnits-want.DelUnits) > 1e-9 || got.DelayMin != want.DelayMin ||
		got.PreBolus != want.PreBolus || got.NumBoluses != want.NumBoluses || got.NumWaves != want.NumWaves {
		t.Errorf("%s plan = %#v, want %#v", key, got, want)
	}
	if math.Abs(got.TotalDose-want.TotalDose) > 1e-9 {
		t.Errorf("%s total dose = %.4f, want %.4f", key, got.TotalDose, want.TotalDose)
	}
	if math.Abs(got.RawCost-want.RawCost) > goldenCostTol*math.Max(1, math.Abs(want.RawCost)) {
		t.Errorf("%s raw cost = %.9f, want %.9f", key, got.RawCost, want.RawCost)
	}
}

var goldenOptWant = map[string]goldenOptResult{
	"standard_mixed_dinner/split_cmaes":     {Breakdown: "Imm 6.8U (pb=+15m) + Del 4.6U @ +75m", TotalDose: 11.399999999999999, ImmUnits: 6.8, DelUnits: 4.6, DelayMin: 75, PreBolus: 15, NumBoluses: 2, NumWaves: 0, RawCost: 163628.8616392906},
	"standard_mixed_dinner/multiwave_cmaes": {Breakdown: "Imm 5.1U @ -15m + Ext 6.3U/105m (+5m)", TotalDose: 11.399999999999999, ImmUnits: 5.1, DelUnits: 6.3, DelayMin: 5, PreBolus: 15, NumBoluses: 1, NumWaves: 1, RawCost: 163811.10158050337},
	"standard_mixed_dinner/grid_search":     {Breakdown: "Imm 6.8 pb=14 Del 4.5 @75", TotalDose: 11.3, ImmUnits: 6.78, DelUnits: 4.5200000000000005, DelayMin: 75, PreBolus: 14, NumBoluses: 0, NumWaves: 0, RawCost: 163975.563374797},
	"high_fat_high_carb/split_cmaes":        {Breakdown: "Imm 12.3U (pb=-45m) + Del 14.5U @ +240m", TotalDose: 26.8, ImmUnits: 12.3, DelUnits: 14.5, DelayMin: 240, PreBolus: -45, NumBoluses: 2, NumWaves: 0, RawCost: 1.5585080187508892e+06},
	"high_fat_high_carb/multiwave_cmaes":    {Breakdown: "Imm 4.1U @ -20m + Ext 16.4U/225m (+50m) + FU 6.4U @ +300m", TotalDose: 26.9, ImmUnits: 4.1, DelUnits: 22.8, DelayMin: 50, PreBolus: 20, NumBoluses: 2, NumWaves: 1, RawCost: 1.3006124523883075e+06},
	"high_fat_high_carb/grid_search":        {Breakdown: "Imm 13.4 pb=-45 Del 13.4 @240", TotalDose: 26.9, ImmUnits: 13.45, DelUnits: 13.45, DelayMin: 240, PreBolus: -45, NumBoluses: 0, NumWaves: 0, RawCost: 1.5648027366679106e+06},
}
