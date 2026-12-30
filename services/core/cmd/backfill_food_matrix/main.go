package main

import (
	"context"
	"database/sql"
	"flag"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"strings"
	"time"

	"betadaemon/core/foodlib"
	"betadaemon/pkg/dbschema"

	_ "github.com/mattn/go-sqlite3"
)

type options struct {
	DBPath         string
	DryRun         bool
	RateLimit      time.Duration
	Limit          int
	SkipAdhocMeals bool
	VLMURL         string
	VLMModel       string
	VLMAPIKey      string
	TimeoutSec     int
}

type summary struct {
	FoodsScanned       int
	FoodsEnriched      int
	FoodsSkippedManual int
	FoodsFailed        int
	LinksUpdated       int
	LinkedMealsUpdated int
	AdhocMealsScanned  int
	AdhocMealsUpdated  int
	AdhocCacheHits     int
	LLMCalls           int
	SkippedByLimit     int
}

type foodRowSnapshot struct {
	ID              int
	Name            string
	Brand           string
	Category        string
	PhysicalForm    string
	Source          string
	CarbsG          float64
	SugarG          float64
	FatG            float64
	SaturatedFatG   *float64
	ProteinG        float64
	FiberG          float64
	ServingWeightG  *float64
	IngredientsText string
	SolidLagMin     *float64
	MatrixCoupling  *float64
	Viscosity       *float64
	MatrixSource    string
}

func defaultDBPath() string {
	if env := strings.TrimSpace(os.Getenv("DB_PATH")); env != "" {
		return env
	}
	return dbschema.GetDBPath()
}

func isBlankOrUnnamedMeal(name string) bool {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "", "unnamed meal", "unnamed ad-hoc meal":
		return true
	default:
		return false
	}
}

func inspectColumns(conn *sql.DB, table string) (map[string]bool, error) {
	rows, err := conn.Query(fmt.Sprintf("PRAGMA table_info(%s)", table))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	cols := make(map[string]bool)
	for rows.Next() {
		var cid int
		var name, colType string
		var notNull int
		var dflt sql.NullString
		var pk int
		if err := rows.Scan(&cid, &name, &colType, &notNull, &dflt, &pk); err != nil {
			return nil, err
		}
		cols[strings.ToLower(name)] = true
	}
	return cols, rows.Err()
}

func colExpr(cols map[string]bool, col, fallbackExpr string) string {
	if cols[strings.ToLower(col)] {
		return col
	}
	return fallbackExpr + " AS " + col
}

func openSQLiteForBackfill(dbPath string, dryRun bool) (*sql.DB, error) {
	if dryRun && !strings.HasPrefix(dbPath, ":memory:") && !strings.HasPrefix(dbPath, "file:") {
		absPath, err := filepath.Abs(dbPath)
		if err != nil {
			return nil, err
		}
		if _, err := os.Stat(absPath); err != nil {
			return nil, err
		}
		dsn := fmt.Sprintf("file:%s?mode=ro&_query_only=1&_busy_timeout=5000", absPath)
		return sql.Open("sqlite3", dsn)
	}
	return sql.Open("sqlite3", dbPath)
}

func buildVLMClient(opts options) *foodlib.VLMClient {
	envClient := foodlib.NewVLMClientFromEnv()
	cfg := envClient.Config()
	if strings.TrimSpace(opts.VLMURL) != "" {
		cfg.BaseURL = strings.TrimSpace(opts.VLMURL)
	}
	if strings.TrimSpace(opts.VLMModel) != "" {
		cfg.Model = strings.TrimSpace(opts.VLMModel)
	}
	if strings.TrimSpace(opts.VLMAPIKey) != "" {
		cfg.APIKey = strings.TrimSpace(opts.VLMAPIKey)
	}
	if opts.TimeoutSec > 0 {
		cfg.Timeout = time.Duration(opts.TimeoutSec) * time.Second
	}
	return foodlib.NewVLMClient(cfg)
}

func ratePause(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return nil
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

func nullFloat64(v *float64) sql.NullFloat64 {
	if v == nil {
		return sql.NullFloat64{}
	}
	return sql.NullFloat64{Float64: *v, Valid: true}
}

func nullText(s string) sql.NullString {
	t := strings.TrimSpace(s)
	if t == "" {
		return sql.NullString{}
	}
	return sql.NullString{String: t, Valid: true}
}

func round1(v float64) float64 {
	return math.Round(v*10.0) / 10.0
}

func runBackfill(ctx context.Context, opts options, vlm *foodlib.VLMClient, out io.Writer) (*summary, error) {
	if vlm == nil {
		vlm = buildVLMClient(opts)
	}
	if out == nil {
		out = io.Discard
	}

	conn, err := openSQLiteForBackfill(opts.DBPath, opts.DryRun)
	if err != nil {
		return nil, fmt.Errorf("open db %q: %w", opts.DBPath, err)
	}
	defer conn.Close()

	if !opts.DryRun {
		_, _ = conn.Exec("PRAGMA journal_mode=WAL;")
		_, _ = conn.Exec("PRAGMA busy_timeout=5000;")
		if err := foodlib.EnsureSchema(conn); err != nil {
			return nil, fmt.Errorf("ensure foodlib schema: %w", err)
		}
		if err := foodlib.EnsureMealMatrixSchema(conn); err != nil {
			return nil, fmt.Errorf("ensure meal matrix schema: %w", err)
		}
	}

	modeLabel := "APPLY (WRITING TO DB)"
	if opts.DryRun {
		modeLabel = "DRY-RUN (READ-ONLY PREVIEW)"
	}
	fmt.Fprintf(out, "=== Food Matrix Backfill [%s] ===\n", modeLabel)
	fmt.Fprintf(out, "DB: %s | VLM: %s (%s) | rate=%s | limit=%d\n",
		opts.DBPath, vlm.Config().BaseURL, vlm.Config().Model, opts.RateLimit, opts.Limit)

	var store *foodlib.Store
	if !opts.DryRun {
		store = foodlib.NewStore(conn)
	}

	sum := &summary{}
	limitReached := func() bool {
		return opts.Limit > 0 && sum.LLMCalls >= opts.Limit
	}

	foodCols, err := inspectColumns(conn, "foods")
	if err != nil {
		return nil, err
	}

	foodsByID := make(map[int]*foodRowSnapshot)
	var foodsOrder []*foodRowSnapshot
	if len(foodCols) > 0 {
		query := fmt.Sprintf(`
			SELECT id, COALESCE(name,''), %s, COALESCE(category,''), %s, %s,
				carbs_g, %s, fat_g, %s, protein_g, %s, %s, %s,
				%s, %s, %s, %s
			FROM foods ORDER BY id ASC`,
			colExpr(foodCols, "brand", "''"),
			colExpr(foodCols, "physical_form", "'solid'"),
			colExpr(foodCols, "source", "'manual'"),
			colExpr(foodCols, "sugar_g", "0.0"),
			colExpr(foodCols, "saturated_fat_g", "NULL"),
			colExpr(foodCols, "fiber_g", "0.0"),
			colExpr(foodCols, "serving_weight_g", "NULL"),
			colExpr(foodCols, "ingredients_text", "''"),
			colExpr(foodCols, "solid_lag_min", "NULL"),
			colExpr(foodCols, "matrix_coupling", "NULL"),
			colExpr(foodCols, "viscosity", "NULL"),
			colExpr(foodCols, "matrix_source", "''"),
		)
		rows, qErr := conn.QueryContext(ctx, query)
		if qErr != nil {
			return nil, fmt.Errorf("query foods: %w", qErr)
		}
		for rows.Next() {
			var fr foodRowSnapshot
			var brand, phys, src, ing, msrc sql.NullString
			var satFat, srvWeight, lag, coup, visc sql.NullFloat64
			if scanErr := rows.Scan(
				&fr.ID, &fr.Name, &brand, &fr.Category, &phys, &src,
				&fr.CarbsG, &fr.SugarG, &fr.FatG, &satFat, &fr.ProteinG, &fr.FiberG, &srvWeight, &ing,
				&lag, &coup, &visc, &msrc,
			); scanErr != nil {
				rows.Close()
				return nil, scanErr
			}
			fr.Brand = brand.String
			fr.PhysicalForm = phys.String
			fr.Source = src.String
			fr.IngredientsText = strings.TrimSpace(ing.String)
			fr.MatrixSource = foodlib.NormalizeMatrixSource(msrc.String)
			if satFat.Valid {
				v := satFat.Float64
				fr.SaturatedFatG = &v
			}
			if srvWeight.Valid {
				v := srvWeight.Float64
				fr.ServingWeightG = &v
			}
			if lag.Valid {
				v := lag.Float64
				fr.SolidLagMin = &v
			}
			if coup.Valid {
				v := coup.Float64
				fr.MatrixCoupling = &v
			}
			if visc.Valid {
				v := visc.Float64
				fr.Viscosity = &v
			}
			foodsByID[fr.ID] = &fr
			foodsOrder = append(foodsOrder, &fr)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return nil, err
		}
		rows.Close()
	}

	// Phase 1: Enrich Food Library entries missing Food Matrix fields.
	for _, fr := range foodsOrder {
		sum.FoodsScanned++
		if fr.MatrixSource == foodlib.MatrixSourceManual {
			sum.FoodsSkippedManual++
			continue
		}
		if fr.SolidLagMin != nil && fr.MatrixCoupling != nil && fr.Viscosity != nil {
			continue
		}
		if limitReached() {
			sum.SkippedByLimit++
			continue
		}

		if err := ratePause(ctx, opts.RateLimit); err != nil {
			return sum, err
		}
		hint := foodlib.DefaultMatrixSourceForFood(fr.Source, fr.IngredientsText)
		meta, enrichErr := vlm.EnrichFoodMatrix(ctx, foodlib.FoodMatrixInput{
			Name:            fr.Name,
			Brand:           fr.Brand,
			Category:        fr.Category,
			PhysicalForm:    fr.PhysicalForm,
			CarbsG:          fr.CarbsG,
			SugarG:          fr.SugarG,
			FatG:            fr.FatG,
			SaturatedFatG:   fr.SaturatedFatG,
			ProteinG:        fr.ProteinG,
			FiberG:          fr.FiberG,
			ServingWeightG:  fr.ServingWeightG,
			IngredientsText: fr.IngredientsText,
		}, hint)
		sum.LLMCalls++
		if enrichErr != nil {
			sum.FoodsFailed++
			fmt.Fprintf(out, "[FOOD #%d ERROR] %s: %v\n", fr.ID, fr.Name, enrichErr)
			continue
		}

		if !opts.DryRun && store != nil {
			if _, updErr := store.UpdateFoodMatrix(fr.ID, *meta, true); updErr != nil {
				sum.FoodsFailed++
				fmt.Fprintf(out, "[FOOD #%d DB-ERROR] %s: %v\n", fr.ID, fr.Name, updErr)
				continue
			}
		}

		lag, coup, visc := meta.SolidLagMin, meta.MatrixCoupling, meta.Viscosity
		fr.SolidLagMin = &lag
		fr.MatrixCoupling = &coup
		fr.Viscosity = &visc
		fr.MatrixSource = meta.MatrixSource
		sum.FoodsEnriched++
		fmt.Fprintf(out, "[FOOD #%d] %-32s (%s) -> lag=%4.1fm coup=%.2f visc=%.2f | %s\n",
			fr.ID, fr.Name, meta.MatrixSource, lag, coup, visc, meta.MatrixRationale)
	}

	// Phase 2a & 2b: Backfill linked meal_food_links and weighted meals snapshots.
	linkCols, err := inspectColumns(conn, "meal_food_links")
	if err != nil {
		return sum, err
	}
	mealCols, err := inspectColumns(conn, "meals")
	if err != nil {
		return sum, err
	}

	linkedMealComponents := make(map[int][]foodlib.MealMatrixComponent)
	linkedMealIDs := make(map[int]bool)

	if len(linkCols) > 0 {
		qLinks := fmt.Sprintf(`
			SELECT id, meal_id, food_id, servings, %s, %s, %s, %s, %s
			FROM meal_food_links
			ORDER BY meal_id ASC, id ASC`,
			colExpr(linkCols, "solid_lag_min", "NULL"),
			colExpr(linkCols, "matrix_coupling", "NULL"),
			colExpr(linkCols, "viscosity", "NULL"),
			colExpr(linkCols, "ingredients_text", "''"),
			colExpr(linkCols, "matrix_source", "''"),
		)
		lRows, lErr := conn.QueryContext(ctx, qLinks)
		if lErr != nil {
			return sum, fmt.Errorf("query meal_food_links: %w", lErr)
		}
		type pendingLinkUpdate struct {
			linkID int
			food   *foodRowSnapshot
		}
		var linkUpdates []pendingLinkUpdate

		for lRows.Next() {
			var linkID, mealID, foodID int
			var servings float64
			var lag, coup, visc sql.NullFloat64
			var ing, msrc sql.NullString
			if scanErr := lRows.Scan(&linkID, &mealID, &foodID, &servings, &lag, &coup, &visc, &ing, &msrc); scanErr != nil {
				lRows.Close()
				return sum, scanErr
			}
			linkedMealIDs[mealID] = true

			var comp foodlib.MealMatrixComponent
			comp.Servings = servings
			fSnap := foodsByID[foodID]
			if fSnap != nil {
				comp.CarbsG = fSnap.CarbsG
				comp.FatG = fSnap.FatG
				comp.ProteinG = fSnap.ProteinG
				comp.PhysicalForm = fSnap.PhysicalForm
			}

			linkSource := foodlib.NormalizeMatrixSource(msrc.String)
			if lag.Valid {
				v := lag.Float64
				comp.SolidLagMin = &v
			}
			if coup.Valid {
				v := coup.Float64
				comp.MatrixCoupling = &v
			}
			if visc.Valid {
				v := visc.Float64
				comp.Viscosity = &v
			}
			if ing.Valid {
				comp.IngredientsText = strings.TrimSpace(ing.String)
			}
			comp.MatrixSource = linkSource

			needsLinkCopy := linkSource != foodlib.MatrixSourceManual &&
				fSnap != nil &&
				fSnap.SolidLagMin != nil && fSnap.MatrixCoupling != nil && fSnap.Viscosity != nil &&
				(!lag.Valid || !coup.Valid || !visc.Valid)
			if needsLinkCopy {
				comp.SolidLagMin = fSnap.SolidLagMin
				comp.MatrixCoupling = fSnap.MatrixCoupling
				comp.Viscosity = fSnap.Viscosity
				if comp.IngredientsText == "" {
					comp.IngredientsText = fSnap.IngredientsText
				}
				comp.MatrixSource = fSnap.MatrixSource
				linkUpdates = append(linkUpdates, pendingLinkUpdate{linkID: linkID, food: fSnap})
			}

			if comp.CarbsG > 0 || comp.FatG > 0 || comp.ProteinG > 0 ||
				comp.SolidLagMin != nil || comp.MatrixCoupling != nil || comp.Viscosity != nil ||
				comp.IngredientsText != "" || comp.MatrixSource != "" || comp.PhysicalForm != "" {
				linkedMealComponents[mealID] = append(linkedMealComponents[mealID], comp)
			}
		}
		if err := lRows.Err(); err != nil {
			lRows.Close()
			return sum, err
		}
		lRows.Close()

		for _, pu := range linkUpdates {
			if !opts.DryRun {
				if _, uErr := conn.ExecContext(ctx, `
					UPDATE meal_food_links
					SET solid_lag_min = ?, matrix_coupling = ?, viscosity = ?, ingredients_text = ?, matrix_source = ?
					WHERE id = ?`,
					nullFloat64(pu.food.SolidLagMin),
					nullFloat64(pu.food.MatrixCoupling),
					nullFloat64(pu.food.Viscosity),
					nullText(pu.food.IngredientsText),
					nullText(pu.food.MatrixSource),
					pu.linkID,
				); uErr != nil {
					return sum, fmt.Errorf("update meal_food_links #%d: %w", pu.linkID, uErr)
				}
			}
			sum.LinksUpdated++
		}
	}

	// Read meals table for linked snapshot updates (2b) and ad-hoc meals (2c).
	if len(mealCols) > 0 {
		qMeals := fmt.Sprintf(`
			SELECT id, %s, carbs_g, %s, fat_g, protein_g, %s, %s, %s, %s, %s, %s
			FROM meals
			ORDER BY id ASC`,
			colExpr(mealCols, "name", "''"),
			colExpr(mealCols, "sugar_g", "0.0"),
			colExpr(mealCols, "fiber_g", "0.0"),
			colExpr(mealCols, "solid_lag_min", "NULL"),
			colExpr(mealCols, "matrix_coupling", "NULL"),
			colExpr(mealCols, "viscosity", "NULL"),
			colExpr(mealCols, "ingredients_text", "''"),
			colExpr(mealCols, "matrix_source", "''"),
		)
		mRows, mErr := conn.QueryContext(ctx, qMeals)
		if mErr != nil {
			return sum, fmt.Errorf("query meals: %w", mErr)
		}
		type mealRecord struct {
			id      int
			name    string
			c, s    float64
			f, p    float64
			fib     float64
			lag     sql.NullFloat64
			coup    sql.NullFloat64
			visc    sql.NullFloat64
			ing     string
			src     string
		}
		var allMeals []mealRecord
		for mRows.Next() {
			var mr mealRecord
			var name, ing, src sql.NullString
			if scanErr := mRows.Scan(
				&mr.id, &name, &mr.c, &mr.s, &mr.f, &mr.p, &mr.fib,
				&mr.lag, &mr.coup, &mr.visc, &ing, &src,
			); scanErr != nil {
				mRows.Close()
				return sum, scanErr
			}
			mr.name = strings.TrimSpace(name.String)
			mr.ing = strings.TrimSpace(ing.String)
			mr.src = foodlib.NormalizeMatrixSource(src.String)
			allMeals = append(allMeals, mr)
		}
		if err := mRows.Err(); err != nil {
			mRows.Close()
			return sum, err
		}
		mRows.Close()

		adhocCache := make(map[string]*foodlib.FoodMatrixMetadata)

		for _, mr := range allMeals {
			if mr.src == foodlib.MatrixSourceManual {
				continue
			}
			if mr.lag.Valid && mr.coup.Valid && mr.visc.Valid {
				continue
			}

			if linkedMealIDs[mr.id] {
				comps := linkedMealComponents[mr.id]
				snap := foodlib.ComputeWeightedMealMatrixSnapshot(comps)
				if snap.Viscosity == nil || snap.MatrixSource == "" {
					continue
				}
				if !opts.DryRun {
					if _, uErr := conn.ExecContext(ctx, `
						UPDATE meals
						SET solid_lag_min = ?, matrix_coupling = ?, viscosity = ?, ingredients_text = ?, matrix_source = ?
						WHERE id = ?`,
						nullFloat64(snap.SolidLagMin),
						nullFloat64(snap.MatrixCoupling),
						nullFloat64(snap.Viscosity),
						nullText(snap.IngredientsText),
						nullText(snap.MatrixSource),
						mr.id,
					); uErr != nil {
						return sum, fmt.Errorf("update linked meal #%d: %w", mr.id, uErr)
					}
				}
				sum.LinkedMealsUpdated++
				fmt.Fprintf(out, "[MEAL-LINKED #%d] %-30s (%s) -> lag=%.1fm coup=%.2f visc=%.2f\n",
					mr.id, mr.name, snap.MatrixSource,
					floatOrZero(snap.SolidLagMin), floatOrZero(snap.MatrixCoupling), *snap.Viscosity)
				continue
			}

			if opts.SkipAdhocMeals {
				continue
			}
			// Never send blank/unnamed ad-hoc meals without ingredients to the LLM;
			// prevents synthetic fallback defaults (e.g., v=0.50, lag=25, cp=0.75).
			if isBlankOrUnnamedMeal(mr.name) && mr.ing == "" {
				continue
			}
			if mr.name == "" && mr.c <= 0 && mr.f <= 0 && mr.p <= 0 {
				continue
			}
			sum.AdhocMealsScanned++

			cacheKey := fmt.Sprintf("%s|%.1f|%.1f|%.1f|%.1f|%.1f",
				strings.ToLower(mr.name), round1(mr.c), round1(mr.s), round1(mr.f), round1(mr.p), round1(mr.fib))
			meta, cached := adhocCache[cacheKey]
			if cached {
				sum.AdhocCacheHits++
			} else {
				if limitReached() {
					sum.SkippedByLimit++
					continue
				}
				if err := ratePause(ctx, opts.RateLimit); err != nil {
					return sum, err
				}
				labelName := mr.name
				if labelName == "" {
					labelName = "Unnamed Ad-Hoc Meal"
				}
				hint := foodlib.MatrixSourceLLMNameOnly
				if mr.ing != "" {
					hint = foodlib.DefaultMatrixSourceForFood("", mr.ing)
				}
				var err error
				meta, err = vlm.EnrichFoodMatrix(ctx, foodlib.FoodMatrixInput{
					Name:            labelName,
					CarbsG:          mr.c,
					SugarG:          mr.s,
					FatG:            mr.f,
					ProteinG:        mr.p,
					FiberG:          mr.fib,
					IngredientsText: mr.ing,
				}, hint)
				sum.LLMCalls++
				if err != nil {
					fmt.Fprintf(out, "[MEAL-ADHOC #%d ERROR] %s: %v\n", mr.id, labelName, err)
					continue
				}
				adhocCache[cacheKey] = meta
			}

			if !opts.DryRun {
				if _, uErr := conn.ExecContext(ctx, `
					UPDATE meals
					SET solid_lag_min = ?, matrix_coupling = ?, viscosity = ?, matrix_source = ?
					WHERE id = ?`,
					meta.SolidLagMin, meta.MatrixCoupling, meta.Viscosity, meta.MatrixSource, mr.id,
				); uErr != nil {
					return sum, fmt.Errorf("update adhoc meal #%d: %w", mr.id, uErr)
				}
			}
			sum.AdhocMealsUpdated++
			fmt.Fprintf(out, "[MEAL-ADHOC #%d] %-30s (%s, cached=%v) -> lag=%.1fm coup=%.2f visc=%.2f\n",
				mr.id, mr.name, meta.MatrixSource, cached, meta.SolidLagMin, meta.MatrixCoupling, meta.Viscosity)
		}
	}

	fmt.Fprintf(out, "\nSummary: foods=%d/%d (manual_skip=%d, err=%d) | links=%d | linked_meals=%d | adhoc_meals=%d/%d (cache_hits=%d) | llm_calls=%d | skipped_by_limit=%d\n",
		sum.FoodsEnriched, sum.FoodsScanned, sum.FoodsSkippedManual, sum.FoodsFailed,
		sum.LinksUpdated, sum.LinkedMealsUpdated,
		sum.AdhocMealsUpdated, sum.AdhocMealsScanned, sum.AdhocCacheHits,
		sum.LLMCalls, sum.SkippedByLimit)

	return sum, nil
}

func floatOrZero(p *float64) float64 {
	if p == nil {
		return 0
	}
	return *p
}

func main() {
	opts := options{}
	var rateMs int
	flag.StringVar(&opts.DBPath, "db", defaultDBPath(), "Path to SQLite database")
	flag.BoolVar(&opts.DryRun, "dry-run", true, "Preview backfill read-only without mutating the database")
	flag.IntVar(&rateMs, "rate-ms", 500, "Milliseconds to sleep between LLM enrichment requests")
	flag.IntVar(&opts.Limit, "limit", 0, "Maximum number of LLM requests (0 = unlimited)")
	flag.BoolVar(&opts.SkipAdhocMeals, "skip-adhoc-meals", false, "Skip LLM enrichment of unlinked ad-hoc meal logs")
	flag.StringVar(&opts.VLMURL, "vlm-url", "", "Override FOODLIB_VLM_URL base endpoint")
	flag.StringVar(&opts.VLMModel, "vlm-model", "", "Override FOODLIB_VLM_MODEL model name")
	flag.StringVar(&opts.VLMAPIKey, "vlm-api-key", "", "Override FOODLIB_VLM_API_KEY")
	flag.IntVar(&opts.TimeoutSec, "timeout-sec", 20, "Per-request LLM timeout in seconds")
	flag.Parse()

	if rateMs < 0 {
		rateMs = 0
	}
	opts.RateLimit = time.Duration(rateMs) * time.Millisecond

	sum, err := runBackfill(context.Background(), opts, nil, os.Stdout)
	if err != nil {
		fmt.Fprintf(os.Stderr, "backfill_food_matrix failed: %v\n", err)
		os.Exit(1)
	}
	if sum.FoodsFailed > 0 {
		fmt.Fprintf(os.Stderr, "backfill_food_matrix completed with %d food errors\n", sum.FoodsFailed)
		os.Exit(2)
	}
}
