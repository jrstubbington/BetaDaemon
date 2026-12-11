package stubbington

import (
	"math"
	"testing"

	"betadaemon/core/solver"
)

func runFormulationScenario(m *StubbingtonModel, steps int) (states [][]float64, peakIpStep int) {
	m.AddMeal(40, 5, 10, 10, 3, 55)
	m.AddInsulin(4.0)
	peak := 0.0
	for step := 1; step <= steps; step++ {
		ts := float64(step-1) * 0.1
		next := solver.Integrate(ts, m.GetStateVector(), 0.1, m.Equations)
		m.SetStateVector(next)
		if ip := m.State[StateIp]; ip > peak {
			peak = ip
			peakIpStep = step
		}
		if step%100 == 0 {
			cp := make([]float64, len(m.State))
			copy(cp, m.State)
			states = append(states, cp)
		}
	}
	return states, peakIpStep
}

// TestFiaspPresetIsBitIdenticalToDefaults proves the additive preset layer does
// not perturb the frozen Fiasp wiring: applying PresetFiasp (or applying no
// preset at all) yields bit-identical state trajectories, including with the
// param-16 KtrMultiplier scaling FiaspKtr/BaseKtr.
func TestFiaspPresetIsBitIdenticalToDefaults(t *testing.T) {
	for _, ktrMult := range []float64{1.0, 1.35} {
		tuning := neutralClinicalParams()
		if len(tuning) >= 17 {
			tuning[16] = ktrMult
		}

		ref := NewStubbingtonModel(81.87, 110.0, 1.125, 360.0)
		ref.ApplyTuning(tuning)

		got := NewStubbingtonModelWithFormulation(81.87, 110.0, 1.125, 360.0, PresetFiasp())
		got.ApplyTuning(tuning)

		if ref.Params.BaseKtr != got.Params.BaseKtr || ref.Params.FiaspKtr != got.Params.FiaspKtr {
			t.Fatalf("ktr mult %.2f: Ktr params differ: ref=(%v,%v) preset=(%v,%v)", ktrMult,
				ref.Params.BaseKtr, ref.Params.FiaspKtr, got.Params.BaseKtr, got.Params.FiaspKtr)
		}
		if !got.Insulin.EnableNiacinamide || got.Insulin.monomerFraction() != ref.Insulin.monomerFraction() {
			t.Fatalf("ktr mult %.2f: niacinamide/monomer wiring differs", ktrMult)
		}

		refStates, _ := runFormulationScenario(ref, 3000)
		gotStates, _ := runFormulationScenario(got, 3000)
		for i := range refStates {
			for j := range refStates[i] {
				if math.Float64bits(refStates[i][j]) != math.Float64bits(gotStates[i][j]) {
					t.Fatalf("ktr mult %.2f: Fiasp output not bit-identical at sample %d state %d: %v vs %v",
						ktrMult, i, j, refStates[i][j], gotStates[i][j])
				}
			}
		}
	}
}

// TestFormulationPresetSurvivesApplyTuningAndClone checks that a conventional
// analogue preset is not silently reverted to Fiasp by ApplyTuning's
// subsystem re-wiring, that Clone preserves it, and that param 16 still
// scales the preset's transit rate.
func TestFormulationPresetSurvivesApplyTuningAndClone(t *testing.T) {
	m := NewStubbingtonModelWithFormulation(81.87, 110.0, 1.125, 360.0, PresetNovolog())
	tuning := neutralClinicalParams()
	tuning[16] = 1.2
	m.ApplyTuning(tuning)
	m.ApplyTuning(tuning) // idempotent

	if m.Insulin.EnableNiacinamide {
		t.Fatal("Novolog preset must keep niacinamide disabled after ApplyTuning")
	}
	if got := m.Insulin.monomerFraction(); got != 0 {
		t.Fatalf("Novolog monomer fraction = %v, want 0", got)
	}
	if want := PresetNovolog().BaseKtr * 1.2; math.Abs(m.Params.BaseKtr-want) > 1e-15 {
		t.Fatalf("BaseKtr = %v, want preset*param16 = %v", m.Params.BaseKtr, want)
	}

	c := m.Clone().(*StubbingtonModel)
	c.ApplyTuning(tuning)
	if c.Insulin.EnableNiacinamide {
		t.Fatal("clone lost the formulation preset")
	}

	if _, ok := FormulationPresetByName("insulin-x"); ok {
		t.Fatal("unknown preset name must not resolve")
	}
}

// TestConventionalPresetsAbsorbSlowerThanFiasp is a qualitative sanity check
// (design defaults): without niacinamide, plasma insulin peaks later.
func TestConventionalPresetsAbsorbSlowerThanFiasp(t *testing.T) {
	peak := func(p FormulationPreset) int {
		m := NewStubbingtonModelWithFormulation(81.87, 110.0, 1.125, 360.0, p)
		m.ApplyTuning(neutralClinicalParams())
		m.AddInsulin(4.0)
		best, bestStep := 0.0, 0
		for step := 1; step <= 3000; step++ {
			next := solver.Integrate(float64(step-1)*0.1, m.GetStateVector(), 0.1, m.Equations)
			m.SetStateVector(next)
			m.InjectBG(110.0)
			if ip := m.State[StateIp]; ip > best {
				best, bestStep = ip, step
			}
		}
		return bestStep
	}
	fiasp := peak(PresetFiasp())
	for _, p := range []FormulationPreset{PresetNovolog(), PresetHumalog()} {
		if got := peak(p); got <= fiasp {
			t.Errorf("%s plasma-insulin peak step %d should be later than Fiasp %d", p.Name, got, fiasp)
		}
	}
}
