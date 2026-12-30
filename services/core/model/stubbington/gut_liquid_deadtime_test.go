package stubbington

import (
	"math"
	"testing"

	"betadaemon/core/solver"
)

func totalCarbCOB(sv []float64) float64 {
	return (sv[StateQsto1Carb] + sv[StateQsto1_Antrum] + sv[StateQsto_LipidBound] +
		sv[StateQsto2Carb] + sv[StateQstoLiqCarb] + sv[StateQstoLiq2Carb] + sv[StateQgutCarb]) / 1000.0
}

func TestLiquidSugarGateRoutingAndMassConservation(t *testing.T) {
	cases := []struct {
		name                         string
		c, s, f, p, fib              float64
		visc                         float64
		src                          string
		expectPureLiq                bool
		minSolidG                    float64
	}{
		{"#103_aloha_smoothie_full", 89.0, 69.0, 0.0, 8.0, 4.0, 0.20, "llm_off", true, 0.0},
		{"#103_aloha_smoothie_chunk50", 44.5, 34.5, 0.0, 4.0, 2.0, 0.20, "llm_off", true, 0.0},
		{"#307_honey_berry_smoothie_full", 96.0, 65.0, 16.5, 9.0, 11.0, 0.15, "llm_name_only", true, 0.0},
		{"#307_honey_berry_smoothie_chunk50", 48.0, 32.5, 8.25, 4.5, 5.5, 0.15, "llm_name_only", true, 0.0},
		{"#64_old_fashioned_full", 10.0, 10.0, 0.0, 0.0, 0.0, 0.00, "", true, 0.0},
		{"17g_rescue_carbs_full", 17.0, 17.0, 0.0, 0.0, 0.0, 0.12, "llm_off", true, 0.0},
		{"#85_mini_cheddar_crackers_full", 73.2, 12.2, 32.5, 12.2, 4.1, 0.20, "llm_scan", false, 60.0},
		{"#85_mini_cheddar_crackers_chunk50", 36.6, 6.1, 16.25, 6.1, 2.05, 0.20, "llm_scan", false, 30.0},
		{"#86_cool_ranch_doritos_full", 64.3, 3.6, 25.0, 7.1, 3.6, 0.20, "llm_off", false, 60.0},
		{"#86_cool_ranch_doritos_chunk50", 32.15, 1.8, 12.5, 3.55, 1.8, 0.20, "llm_off", false, 30.0},
		{"coffee_with_milk_full", 4.8, 4.8, 2.0, 3.3, 0.0, 0.15, "llm_name_only", true, 0.0},
		{"#125_crunch_berries_milk_full", 83.0, 49.0, 10.25, 14.0, 2.0, 0.05, "llm_off", false, 60.0},
		{"#128_crunch_berries_milk_full", 84.3, 50.3, 10.79, 14.87, 2.0, 0.05, "llm_off", false, 60.0},
		{"#128_crunch_berries_milk_chunk50", 42.15, 25.15, 5.395, 7.435, 1.0, 0.05, "llm_off", false, 30.0},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			m := NewStubbingtonModel(81.87, 110.0, 1.1, 360.0)
			m.EnableAutoBasal = false
			m.AddMealWithViscosity(tc.c, tc.s, tc.f, tc.p, tc.fib, 75.0, tc.visc, tc.src)

			qLiq := (m.State[StateQstoLiqCarb] + m.State[StateQstoLiq2Carb]) / 1000.0
			qSolid := (m.State[StateQsto1Carb] + m.State[StateQsto_LipidBound]) / 1000.0
			tot := totalCarbCOB(m.State)

			if math.Abs(tot-tc.c) > 1e-6 {
				t.Fatalf("carb mass mismatch: got %.4fg want %.4fg", tot, tc.c)
			}
			if tc.expectPureLiq {
				if math.Abs(qLiq-tc.c) > 1e-6 || qSolid > 1e-6 {
					t.Fatalf("expected 100%% pure-liquid routing (QstoLiq=%.2fg, QstoSolid=0g), got QstoLiq=%.2fg QstoSolid=%.2fg",
						tc.c, qLiq, qSolid)
				}
				if m.State[StateQstoLiq2Carb] != 0.0 {
					t.Fatalf("expected zero instant jump into StateQstoLiq2Carb, got %.4f mg", m.State[StateQstoLiq2Carb])
				}
			} else {
				if qSolid <= tc.minSolidG {
					t.Fatalf("expected solid + P2b_Sug45 routing (QstoSolid > %.1fg), got QstoSolid=%.2fg QstoLiq=%.2fg",
						tc.minSolidG, qSolid, qLiq)
				}
				if qLiq <= 0.0 || qLiq >= tc.s {
					t.Fatalf("expected partial aqueous sugar in QstoLiq (0 < %.2fg < %.2fg)", qLiq, tc.s)
				}
			}
		})
	}
}

func TestLiquidDeadTime18hMassConservationAndZeroLeakage(t *testing.T) {
	run := func(name string, carbs, sugar, visc float64, checkDeadTime bool) {
		t.Run(name, func(t *testing.T) {
			m := NewStubbingtonModel(81.87, 110.0, 1.1, 360.0)
			m.EnableAutoBasal = false
			m.AddMealWithViscosity(carbs, sugar, 0.0, 0.0, 0.0, 75.0, visc, "llm_off")

			sc := solver.NewScratchBuffer(NumStates)
			const dt = 0.1
			const steps = 10800 // 18h
			cob0 := totalCarbCOB(m.State)
			if math.Abs(cob0-carbs) > 1e-6 {
				t.Fatalf("t=0 COB mismatch: got %.6fg want %.6fg", cob0, carbs)
			}

			intRa := 0.0
			prevRa := m.GetDiagnostics().Ra * m.Params.BW / 1000.0
			maxRaInDead := 0.0
			cobMid := 0.0
			raAt15 := 0.0
			for i := 1; i <= steps; i++ {
				m.StepFast(0, dt, sc)
				curT := float64(i) * dt
				ra := m.GetDiagnostics().Ra * m.Params.BW / 1000.0
				intRa += 0.5 * (prevRa + ra) * dt
				prevRa = ra
				if checkDeadTime && curT <= 11.9+1e-9 && ra > maxRaInDead {
					maxRaInDead = ra
				}
				if checkDeadTime && math.Abs(curT-6.0) < dt*0.5 {
					cobMid = totalCarbCOB(m.State)
				}
				if checkDeadTime && math.Abs(curT-15.0) < dt*0.5 {
					raAt15 = ra
				}
			}
			rem := totalCarbCOB(m.State)
			if math.Abs(intRa-90.0) > 0.005 || rem > 0.005 {
				t.Fatalf("18h mass conservation failed: intRa=%.6fg (want 90.000±0.005g) rem=%.6fg", intRa, rem)
			}
			if checkDeadTime {
				if maxRaInDead > 1e-9 {
					t.Fatalf("expected zero Ra leakage during 12m dead-time (t<=11.9m), got maxRa=%.6e g/min", maxRaInDead)
				}
				if math.Abs(cobMid-carbs) > 1e-6 {
					t.Fatalf("expected COB mirrored at t=6.0m == %.3fg, got %.6fg", carbs, cobMid)
				}
				if raAt15 <= 0.1 {
					t.Fatalf("expected prompt Ra appearance after 12m dead-time (t=15.0m), got %.6f g/min", raAt15)
				}
			}
		})
	}

	run("liquid_100g", 100.0, 100.0, 0.12, true)
	run("solid_100g", 100.0, 0.0, 0.60, false)
}

func TestLiquidDeadTimeCloneIndependence(t *testing.T) {
	m1 := NewStubbingtonModel(81.87, 110.0, 1.1, 360.0)
	m1.AddMealWithViscosity(30.0, 30.0, 0.0, 0.0, 0.0, 75.0, 0.12, "llm_off")

	origBuf := m1.Gut.LiqDeadBuf
	origHead := m1.Gut.LiqDeadHead
	origFrac := m1.Gut.LiqDeadFrac
	origLiq1 := m1.State[StateQstoLiqCarb]

	m2 := m1.Clone().(*StubbingtonModel)
	m2.AddMealWithViscosity(20.0, 20.0, 0.0, 0.0, 0.0, 75.0, 0.12, "llm_off")
	sc := solver.NewScratchBuffer(NumStates)
	for i := 0; i < 20; i++ {
		m2.StepFast(0, 1.0, sc)
	}

	if m1.Gut.LiqDeadBuf != origBuf {
		t.Fatalf("clone mutation aliased m1.Gut.LiqDeadBuf: got %v want %v", m1.Gut.LiqDeadBuf, origBuf)
	}
	if m1.Gut.LiqDeadHead != origHead || m1.Gut.LiqDeadFrac != origFrac {
		t.Fatalf("clone mutation altered m1 FIFO cursors: head=%d/%d frac=%g/%g",
			m1.Gut.LiqDeadHead, origHead, m1.Gut.LiqDeadFrac, origFrac)
	}
	if m1.State[StateQstoLiqCarb] != origLiq1 {
		t.Fatalf("clone mutation altered m1.State[StateQstoLiqCarb]: got %.2f want %.2f",
			m1.State[StateQstoLiqCarb], origLiq1)
	}
}

func TestLiquidDeadTimeFastingResetAndStandardStepping(t *testing.T) {
	m := NewStubbingtonModel(81.87, 110.0, 1.1, 360.0)
	m.AddMealWithViscosity(25.0, 25.0, 0.0, 0.0, 0.0, 75.0, 0.12, "llm_off")
	m.State[StateQstoLiqCarb] = 0
	m.InitializeFastingState()

	for i, v := range m.Gut.LiqDeadBuf {
		if v != 0 {
			t.Fatalf("expected InitializeFastingState to zero LiqDeadBuf[%d], got %.4f", i, v)
		}
	}
	if m.Gut.LiqDeadHead != 0 || m.Gut.LiqDeadFrac != 0 {
		t.Fatalf("expected FIFO cursors reset to 0, got head=%d frac=%g", m.Gut.LiqDeadHead, m.Gut.LiqDeadFrac)
	}

	// Ensure no phantom carbs pop after stepping past the 12m window.
	for i := 0; i < 20; i++ {
		m.Step(0, 1.0)
	}
	if m.State[StateQstoLiq2Carb] != 0 || m.State[StateQgutCarb] != 0 {
		t.Fatalf("phantom carbs popped after fasting reset: liq2=%.4f qgut=%.4f",
			m.State[StateQstoLiq2Carb], m.State[StateQgutCarb])
	}

	// Verify Step() drains FIFO without manual AdvanceForcingClocks calls.
	m.AddMealWithViscosity(17.0, 17.0, 0.0, 0.0, 0.0, 75.0, 0.12, "llm_off")
	for i := 0; i < 11; i++ {
		m.Step(0, 1.0)
	}
	if m.State[StateQstoLiq2Carb] != 0 {
		t.Fatalf("expected zero Liq2 mass at t=11m, got %.4f mg", m.State[StateQstoLiq2Carb])
	}
	m.Step(0, 1.0)
	if math.Abs(m.State[StateQstoLiq2Carb]-17000.0) > 1e-6 || m.State[StateQstoLiqCarb] != 0 {
		t.Fatalf("expected full 17g drained into Liq2 at t=12m: liq1=%.2f liq2=%.2f",
			m.State[StateQstoLiqCarb], m.State[StateQstoLiq2Carb])
	}
}
