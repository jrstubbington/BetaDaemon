package stubbington

import (
	"math"
	"testing"

	"betadaemon/core/solver"
)

func TestPodAgeEfficacyFactor(t *testing.T) {
	cases := []struct {
		name string
		age  float64
		want float64
	}{
		{"negative unknown is neutral", -1.0, 1.00},
		{"zero unknown is neutral", 0.0, 1.00},
		{"day 1 (12h)", 12.0, 1.20},
		{"day 2 (36h)", 36.0, 1.20},
		{"taper start (40h)", 40.0, 1.20},
		{"mid-taper (56h)", 56.0, 1.025},
		{"day 3 (72h)", 72.0, 0.85},
		{"day 4+ clamped (96h)", 96.0, 0.85},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := PodAgeEfficacyFactor(tc.age)
			if math.Abs(got-tc.want) > 1e-9 {
				t.Errorf("PodAgeEfficacyFactor(%.1f) = %.4f, want %.4f", tc.age, got, tc.want)
			}
		})
	}
}

func TestPodAgeEfficacyBolusDropAndNoSubQDoubleCount(t *testing.T) {
	runBolusDrop := func(siteAge float64) (drop float64, dT1, dT4 float64) {
		m := NewStubbingtonModel(83.91, 110.0, 1.1, 360.0)
		if !m.Disposal.EnableSiteAgeEfficacy {
			t.Fatalf("expected default EnableSiteAgeEfficacy = true")
		}
		if m.Insulin.EnableSiteAgePenalty {
			t.Fatalf("expected legacy EnableSiteAgePenalty = false (no double-counting)")
		}
		m.SiteAgeHours = siteAge
		m.InjectBG(220.0)
		m.AddInsulin(4.0)

		d0 := m.Equations(0, m.GetStateVector())
		dT1, dT4 = d0[StateT1], d0[StateT4]

		minBG := m.GetBG()
		for step := 0; step < 300; step++ {
			next := solver.Integrate(float64(step), m.GetStateVector(), 1.0, m.Equations)
			m.SetStateVector(next)
			if g := m.GetBG(); g < minBG {
				minBG = g
			}
		}
		return 220.0 - minBG, dT1, dT4
	}

	dropDay1, t1Day1, t4Day1 := runBolusDrop(12.0)
	dropDay2, _, _ := runBolusDrop(36.0)
	dropUnknown, t1Unknown, t4Unknown := runBolusDrop(0.0)
	dropDay3, t1Day3, t4Day3 := runBolusDrop(72.0)

	// Day 1/2 (1.20x) > unknown (1.00x) > Day 3+ (0.85x)
	if !(dropDay1 > dropUnknown && dropUnknown > dropDay3) {
		t.Fatalf("expected drop order Day1 (%.1f) > Unknown (%.1f) > Day3+ (%.1f)",
			dropDay1, dropUnknown, dropDay3)
	}
	// Day 1 (12h) and Day 2 (36h) stay on the flat 1.20x plateau.
	if math.Abs(dropDay1-dropDay2) > 1.5 {
		t.Errorf("expected similar drop at 12h (%.1f) and 36h (%.1f)", dropDay1, dropDay2)
	}
	// Zero SubQ depot double-counting: T1/T4 derivatives identical across site ages.
	if math.Abs(t1Day1-t1Unknown) > 1e-12 || math.Abs(t1Day3-t1Unknown) > 1e-12 {
		t.Errorf("StateT1 derivative varied with site age: day1=%.9f unk=%.9f day3=%.9f", t1Day1, t1Unknown, t1Day3)
	}
	if math.Abs(t4Day1-t4Unknown) > 1e-12 || math.Abs(t4Day3-t4Unknown) > 1e-12 {
		t.Errorf("StateT4 derivative varied with site age: day1=%.9f unk=%.9f day3=%.9f", t4Day1, t4Unknown, t4Day3)
	}
}
