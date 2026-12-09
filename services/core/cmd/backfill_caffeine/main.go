// Package main provides a dry-run-by-default CLI to backfill inferred caffeine_mg
// values onto existing foods and recent meal logs where caffeine_mg is currently 0.
package main

import (
	"database/sql"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"betadaemon/core/foodlib"
	"betadaemon/pkg/dbschema"

	_ "github.com/mattn/go-sqlite3"
)

type cliOptions struct {
	DBPath string
	DryRun bool
	Days   int
}

type backfillReport struct {
	FoodsScanned int
	FoodsUpdated int
	MealsScanned int
	MealsUpdated int
}

func defaultDBPath() string {
	if env := strings.TrimSpace(os.Getenv("BETADAEMON_DB_PATH")); env != "" {
		return env
	}
	if env := strings.TrimSpace(os.Getenv("DB_PATH")); env != "" {
		return env
	}
	return dbschema.GetDBPath()
}

func hasColumn(conn *sql.DB, table, column string) (bool, error) {
	rows, err := conn.Query(`PRAGMA table_info(` + table + `)`)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	for rows.Next() {
		var cid int
		var name, colType string
		var notNull int
		var dflt sql.NullString
		var pk int
		if err := rows.Scan(&cid, &name, &colType, &notNull, &dflt, &pk); err != nil {
			return false, err
		}
		if strings.EqualFold(name, column) {
			return true, nil
		}
	}
	return false, rows.Err()
}

func run(opts cliOptions, out io.Writer) (backfillReport, error) {
	var rep backfillReport
	if opts.DBPath == "" {
		opts.DBPath = defaultDBPath()
	}

	dsn := opts.DBPath
	if opts.DryRun {
		dsn = fmt.Sprintf("file:%s?mode=ro&_query_only=1", opts.DBPath)
	} else {
		dsn = fmt.Sprintf("file:%s?_busy_timeout=5000", opts.DBPath)
	}
	conn, err := sql.Open("sqlite3", dsn)
	if err != nil {
		return rep, fmt.Errorf("open db %s: %w", opts.DBPath, err)
	}
	defer conn.Close()

	foodsHasCaff, err := hasColumn(conn, "foods", "caffeine_mg")
	if err != nil {
		return rep, fmt.Errorf("inspect foods schema: %w", err)
	}
	mealsHasCaff, err := hasColumn(conn, "meals", "caffeine_mg")
	if err != nil {
		return rep, fmt.Errorf("inspect meals schema: %w", err)
	}

	if !opts.DryRun {
		if !foodsHasCaff {
			if _, err := conn.Exec(`ALTER TABLE foods ADD COLUMN caffeine_mg REAL NOT NULL DEFAULT 0.0`); err != nil {
				return rep, fmt.Errorf("add foods.caffeine_mg: %w", err)
			}
			foodsHasCaff = true
		}
		if !mealsHasCaff {
			if _, err := conn.Exec(`ALTER TABLE meals ADD COLUMN caffeine_mg REAL NOT NULL DEFAULT 0.0`); err != nil {
				return rep, fmt.Errorf("add meals.caffeine_mg: %w", err)
			}
			mealsHasCaff = true
		}
	}

	type updateItem struct {
		id         int64
		label      string
		caffeineMg float64
	}

	// 1. Foods with caffeine_mg == 0 that match InferDefaultCaffeineMg.
	foodSelectCaff := "0.0"
	if foodsHasCaff {
		foodSelectCaff = "COALESCE(caffeine_mg, 0.0)"
	}
	rows, err := conn.Query(`SELECT id, name, ` + foodSelectCaff + ` FROM foods ORDER BY id ASC`)
	if err != nil {
		return rep, fmt.Errorf("query foods: %w", err)
	}
	var foodUpdates []updateItem
	inferredFoodCaff := make(map[int64]float64)
	for rows.Next() {
		var id int64
		var name string
		var cur float64
		if err := rows.Scan(&id, &name, &cur); err != nil {
			rows.Close()
			return rep, err
		}
		rep.FoodsScanned++
		if cur > 0 {
			inferredFoodCaff[id] = cur
			continue
		}
		if inf := foodlib.InferDefaultCaffeineMg(name); inf > 0 {
			foodUpdates = append(foodUpdates, updateItem{id: id, label: name, caffeineMg: inf})
			inferredFoodCaff[id] = inf
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return rep, err
	}

	// Preload linked meal -> summed food caffeine (when meal_food_links exists).
	linkedMealCaff := make(map[int64]float64)
	hasLinks, _ := hasColumn(conn, "meal_food_links", "food_id")
	if hasLinks {
		lRows, lErr := conn.Query(`SELECT meal_id, food_id, COALESCE(servings, 1.0) FROM meal_food_links`)
		if lErr == nil {
			for lRows.Next() {
				var mealID, foodID int64
				var servings float64
				if lRows.Scan(&mealID, &foodID, &servings) == nil && servings > 0 {
					if c := inferredFoodCaff[foodID]; c > 0 {
						linkedMealCaff[mealID] += c * servings
					}
				}
			}
			lRows.Close()
		}
	}

	// 2. Recent meals with caffeine_mg == 0.
	mealSelectCaff := "0.0"
	if mealsHasCaff {
		mealSelectCaff = "COALESCE(caffeine_mg, 0.0)"
	}
	mealQuery := `SELECT id, timestamp, COALESCE(name, ''), ` + mealSelectCaff + ` FROM meals`
	var mealArgs []interface{}
	if opts.Days > 0 {
		cutoff := time.Now().UTC().AddDate(0, 0, -opts.Days).Format("2006-01-02 15:04:05")
		mealQuery += ` WHERE datetime(timestamp) >= datetime(?)`
		mealArgs = append(mealArgs, cutoff)
	}
	mealQuery += ` ORDER BY datetime(timestamp) ASC`

	mRows, err := conn.Query(mealQuery, mealArgs...)
	if err != nil {
		return rep, fmt.Errorf("query meals: %w", err)
	}
	var mealUpdates []updateItem
	for mRows.Next() {
		var id int64
		var ts, name string
		var cur float64
		if err := mRows.Scan(&id, &ts, &name, &cur); err != nil {
			mRows.Close()
			return rep, err
		}
		rep.MealsScanned++
		if cur > 0 {
			continue
		}
		inf := linkedMealCaff[id]
		if inf <= 0 {
			inf = foodlib.InferDefaultCaffeineMg(name)
		}
		if inf > 0 {
			mealUpdates = append(mealUpdates, updateItem{
				id:         id,
				label:      fmt.Sprintf("%s @ %s", name, ts),
				caffeineMg: inf,
			})
		}
	}
	mRows.Close()
	if err := mRows.Err(); err != nil {
		return rep, err
	}

	modeTag := "DRY-RUN"
	if !opts.DryRun {
		modeTag = "APPLIED"
		tx, err := conn.Begin()
		if err != nil {
			return rep, fmt.Errorf("begin tx: %w", err)
		}
		for _, fu := range foodUpdates {
			if _, err := tx.Exec(`UPDATE foods SET caffeine_mg = ? WHERE id = ? AND caffeine_mg <= 0`, fu.caffeineMg, fu.id); err != nil {
				_ = tx.Rollback()
				return rep, fmt.Errorf("update food %d: %w", fu.id, err)
			}
		}
		for _, mu := range mealUpdates {
			if _, err := tx.Exec(`UPDATE meals SET caffeine_mg = ? WHERE id = ? AND caffeine_mg <= 0`, mu.caffeineMg, mu.id); err != nil {
				_ = tx.Rollback()
				return rep, fmt.Errorf("update meal %d: %w", mu.id, err)
			}
		}
		if err := tx.Commit(); err != nil {
			return rep, fmt.Errorf("commit tx: %w", err)
		}
	}

	rep.FoodsUpdated = len(foodUpdates)
	rep.MealsUpdated = len(mealUpdates)

	fmt.Fprintf(out, "[%s] DB=%s (meal lookback days=%d)\n", modeTag, opts.DBPath, opts.Days)
	fmt.Fprintf(out, "  Foods: %d scanned, %d to backfill:\n", rep.FoodsScanned, rep.FoodsUpdated)
	for _, fu := range foodUpdates {
		fmt.Fprintf(out, "    - food#%d %-36q -> %.1f mg\n", fu.id, fu.label, fu.caffeineMg)
	}
	fmt.Fprintf(out, "  Meals: %d scanned, %d to backfill:\n", rep.MealsScanned, rep.MealsUpdated)
	for _, mu := range mealUpdates {
		fmt.Fprintf(out, "    - meal#%d %s -> %.1f mg\n", mu.id, mu.label, mu.caffeineMg)
	}
	return rep, nil
}

func main() {
	opts := cliOptions{}
	flag.StringVar(&opts.DBPath, "db", defaultDBPath(), "Path to SQLite DB")
	flag.BoolVar(&opts.DryRun, "dry-run", true, "Inspect proposed caffeine_mg updates without modifying the DB")
	flag.IntVar(&opts.Days, "days", 30, "Lookback window in days for recent meals (0 = all meals)")
	flag.Parse()

	if _, err := run(opts, os.Stdout); err != nil {
		fmt.Fprintf(os.Stderr, "backfill_caffeine: %v\n", err)
		os.Exit(1)
	}
}
