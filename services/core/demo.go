package main

import (
	"database/sql"
	"math"
	"os"
	"path/filepath"
	"time"

	"betadaemon/core/model/stubbington"
	"betadaemon/core/solver"

	_ "github.com/mattn/go-sqlite3"
)

// SetupDemoDatabase creates an isolated temporary SQLite database pre-populated
// with 48 hours of anonymized synthetic meals, boluses, basal rate, site change,
// and sparse fingerstick readings so anyone can explore BetaDaemon safely.
func SetupDemoDatabase() (string, error) {
	demoPath := filepath.Join(os.TempDir(), "betadaemon_demo.db")
	_ = os.Remove(demoPath)

	conn, err := sql.Open("sqlite3", demoPath)
	if err != nil {
		return "", err
	}
	defer conn.Close()
	configureDB(conn)

	const weight = 80.0
	const basal = 0.75
	now := time.Now().UTC().Truncate(5 * time.Minute)
	start := now.Add(-48 * time.Hour)

	_, _ = conn.Exec(`INSERT INTO basal_rates (timestamp, rate_u_hr) VALUES (?, ?)`,
		start.Format(time.RFC3339), basal)
	_, _ = conn.Exec(`INSERT INTO site_changes (timestamp, location, notes) VALUES (?, ?, ?)`,
		now.Add(-18*time.Hour).Format(time.RFC3339), "Abdomen", "Synthetic demo site")

	m := stubbington.NewStubbingtonModel(weight, 110.0, basal, 360.0)
	m.InjectBG(115.0)
	scratch := solver.NewScratchBuffer(stubbington.NumStates)
	tsm := 360.0

	totalSteps := 48 * 12
	for i := 0; i <= totalSteps; i++ {
		t := start.Add(time.Duration(i*5) * time.Minute)
		hour := float64(t.Hour()) + float64(t.Minute())/60.0
		todStep := i % 288

		var carbs, sugars, fat, prot, bolus float64
		var mealName string
		switch todStep {
		case 8 * 12:
			carbs, sugars, fat, prot, bolus, mealName = 48, 12, 10, 18, 4.0, "Demo Oatmeal & Eggs"
		case 13 * 12:
			carbs, sugars, fat, prot, bolus, mealName = 65, 14, 18, 28, 5.2, "Demo Chicken Rice Bowl"
		case 19 * 12:
			carbs, sugars, fat, prot, bolus, mealName = 75, 16, 22, 30, 6.0, "Demo Pasta Dinner"
		}

		if carbs > 0 {
			tsm = 0
			_, _ = conn.Exec(`INSERT INTO meals (timestamp, carbs_g, fat_g, protein_g, sugar_g, name, fiber_g, glycemic_index) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
				t.Format(time.RFC3339), carbs, fat, prot, sugars, mealName, 4.0, 55)
			m.AddMeal(carbs, sugars, fat, prot, 4.0, 55.0)
		} else {
			tsm += 5
		}
		if bolus > 0 {
			_, _ = conn.Exec(`INSERT INTO insulin_doses (timestamp, units, type) VALUES (?, ?, ?)`,
				t.Format(time.RFC3339), bolus, "deliveredBolus")
			m.AddInsulin(bolus)
		}

		// Record 6 sparse fingerstick readings per day plus a recent check 25 min ago
		isCheck := (todStep == 8*12-3 || todStep == 12*12-3 || todStep == 15*12 ||
			todStep == 18*12+6 || todStep == 21*12 || todStep == 23*12+6 || i == totalSteps-5)
		if isCheck {
			bg := math.Round(m.GetPlasmaBG())
			if bg < 50 {
				bg = 50
			}
			_, _ = conn.Exec(`INSERT INTO bg_readings (timestamp, value_mgdl, trend, source) VALUES (?, ?, ?, ?)`,
				t.Format(time.RFC3339), bg, "Manual", "fingerstick")
		}

		m.SetBasalRate(basal)
		m.SetTimeSinceMeal(tsm)
		m.SetWallClockHour(hour)
		for sub := 0.0; sub < 5.0; sub += 1.0 {
			next := solver.IntegrateFast(sub, m.GetStateVector(), 1.0, m.EquationsInto, scratch)
			m.SetStateVector(next)
			m.AdvanceForcingClocks(1.0)
		}
	}

	return demoPath, nil
}
