package main

import (
	"database/sql"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"betadaemon/pkg/dbschema"

	_ "github.com/mattn/go-sqlite3"
)

const (
	// Validated Recent-FS MAP @1.50x champion parameters with neutral Fiasp KtrMult=1.00.
	SeedISM          = 1.0881
	SeedGER          = 1.0125
	SeedEGP          = 1.0308
	SeedIAS          = 1.0000
	SeedKtrMult      = 1.0000
	DefaultEvalRMSE  = 51.43
	SeedModelVersion = "stubbington_map_v4"

	// Fallback non-MAP physiological defaults used only if patient_parameters is empty.
	FallbackMeal          = 1.0
	FallbackDecay         = 1.0
	FallbackFat           = 1.0
	FallbackProtein       = 1.0
	FallbackAutoBasal     = 1.5
	FallbackVG            = 1.0
	FallbackGlucagonSens  = 0.002
	FallbackGlucagonRate  = 0.005
	FallbackKg4           = 0.0
	FallbackTauCGM        = 1.0
	FallbackSympGain      = 0.30
	SeedSympGain          = 0.30
	SeedADawn             = 0.20
	SeedAFotf             = 0.40
	SeedAFotfIR           = 0.00
	FallbackKm0           = 1.0
	FallbackRenalMult     = 1.0
	FallbackSympWithdraw  = 0.1997
	FallbackSympNHGUInhib = 0.0
)

type paramRow struct {
	ID            int64
	CreatedAt     string
	IsChampion    bool
	PIS           float64
	PGER          float64
	PEGP          float64
	PIA           float64
	PMeal         float64
	PDecay        float64
	PFat          float64
	PProtein      float64
	PAutoBasal    float64
	PVG           float64
	PGlucagonSens float64
	PGlucagonRate float64
	PKg4          float64
	PTauCGM       float64
	PSympGain     float64
	PKm0          float64
	PKtrMult      float64
	PRenalMult    float64
	PSympWithdraw float64
	PSympNHGU     float64
	PADawn        float64
	PAFotf        float64
	PAFotfIR      float64
	ModelVersion  string
	EvalRMSE      float64
}

type seedOptions struct {
	DBPath   string
	Apply    bool
	EvalRMSE float64
	RevertID int64
	Now      time.Time
}

func defaultDBPath() string {
	if env := strings.TrimSpace(os.Getenv("DB_PATH")); env != "" {
		return env
	}
	return dbschema.GetDBPath()
}

func baseFallbackRow() paramRow {
	return paramRow{
		PIS:           SeedISM,
		PGER:          SeedGER,
		PEGP:          SeedEGP,
		PIA:           SeedIAS,
		PMeal:         FallbackMeal,
		PDecay:        FallbackDecay,
		PFat:          FallbackFat,
		PProtein:      FallbackProtein,
		PAutoBasal:    FallbackAutoBasal,
		PVG:           FallbackVG,
		PGlucagonSens: FallbackGlucagonSens,
		PGlucagonRate: FallbackGlucagonRate,
		PKg4:          FallbackKg4,
		PTauCGM:       FallbackTauCGM,
		PSympGain:     FallbackSympGain,
		PKm0:          FallbackKm0,
		PKtrMult:      SeedKtrMult,
		PRenalMult:    FallbackRenalMult,
		PSympWithdraw: FallbackSympWithdraw,
		PSympNHGU:     FallbackSympNHGUInhib,
		PADawn:        SeedADawn,
		PAFotf:        SeedAFotf,
		PAFotfIR:      SeedAFotfIR,
		ModelVersion:  SeedModelVersion,
		EvalRMSE:      DefaultEvalRMSE,
	}
}

const selectColumns = `
	id,
	CAST(created_at AS TEXT),
	COALESCE(is_champion, 0),
	COALESCE(p_is, 1.0),
	COALESCE(p_ger, 1.0),
	COALESCE(p_egp, 1.0),
	COALESCE(p_ia, 1.0),
	COALESCE(p_meal, 1.0),
	COALESCE(p_decay, 1.0),
	COALESCE(p_fat, 1.0),
	COALESCE(p_protein, 1.0),
	COALESCE(p_autobasal, 1.5),
	COALESCE(p_vg, 1.0),
	COALESCE(p_glucagon_sens, 0.002),
	COALESCE(p_glucagon_rate, 0.005),
	COALESCE(p_kg4, 0.0),
	COALESCE(p_tau_cgm, 1.0),
	COALESCE(p_symp_gain, 0.1524),
	COALESCE(p_km0, 1.0),
	COALESCE(p_ktr_mult, 1.0),
	COALESCE(p_renal_mult, 1.0),
	COALESCE(p_symp_withdraw, 0.1997),
	COALESCE(p_symp_nhgu_inhib, 0.0),
	COALESCE(model_version, 'legacy'),
	COALESCE(eval_rmse, 0.0)
`

func scanParamRow(row *sql.Row) (*paramRow, error) {
	var r paramRow
	var champInt int
	err := row.Scan(
		&r.ID, &r.CreatedAt, &champInt,
		&r.PIS, &r.PGER, &r.PEGP, &r.PIA,
		&r.PMeal, &r.PDecay, &r.PFat, &r.PProtein,
		&r.PAutoBasal, &r.PVG, &r.PGlucagonSens, &r.PGlucagonRate,
		&r.PKg4, &r.PTauCGM, &r.PSympGain, &r.PKm0,
		&r.PKtrMult, &r.PRenalMult, &r.PSympWithdraw, &r.PSympNHGU,
		&r.ModelVersion, &r.EvalRMSE,
	)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	r.IsChampion = champInt != 0
	return &r, nil
}

func scanParamRowWithForcing(conn *sql.DB, query string, args ...interface{}) (*paramRow, error) {
	hasDawn := hasParamColumn(conn, "p_a_dawn")
	hasFotf := hasParamColumn(conn, "p_a_fotf")
	hasFotfIR := hasParamColumn(conn, "p_a_fotf_ir")

	r, err := scanParamRow(conn.QueryRow(query, args...))
	if err != nil || r == nil {
		return r, err
	}
	r.PADawn = SeedADawn
	r.PAFotf = SeedAFotf
	r.PAFotfIR = SeedAFotfIR
	var dCol, fCol, irCol = "0.20", "0.40", "0.0"
	if hasDawn {
		dCol = "COALESCE(p_a_dawn, 0.20)"
	}
	if hasFotf {
		fCol = "COALESCE(p_a_fotf, 0.40)"
	}
	if hasFotfIR {
		irCol = "COALESCE(p_a_fotf_ir, 0.0)"
	}
	_ = conn.QueryRow(`SELECT `+dCol+`, `+fCol+`, `+irCol+` FROM patient_parameters WHERE id = ?`, r.ID).
		Scan(&r.PADawn, &r.PAFotf, &r.PAFotfIR)
	return r, nil
}

func hasParamColumn(conn *sql.DB, column string) bool {
	rows, err := conn.Query(`PRAGMA table_info(patient_parameters)`)
	if err != nil {
		return false
	}
	defer rows.Close()
	for rows.Next() {
		var cid int
		var name, colType string
		var notNull int
		var dflt sql.NullString
		var pk int
		if rows.Scan(&cid, &name, &colType, &notNull, &dflt, &pk) == nil && strings.EqualFold(name, column) {
			return true
		}
	}
	return false
}

func openTargetDB(absPath string, apply bool) (*sql.DB, error) {
	info, err := os.Stat(absPath)
	if err != nil {
		return nil, fmt.Errorf("target DB %q not accessible: %w", absPath, err)
	}
	if info.IsDir() {
		return nil, fmt.Errorf("target DB %q is a directory", absPath)
	}
	var dsn string
	if apply {
		dsn = fmt.Sprintf("file:%s?_busy_timeout=5000&_journal_mode=WAL", absPath)
	} else {
		dsn = fmt.Sprintf("file:%s?mode=ro&_query_only=1", absPath)
	}
	return sql.Open("sqlite3", dsn)
}

func formatRowSummary(label string, r *paramRow) string {
	if r == nil {
		return fmt.Sprintf("%s: <none>", label)
	}
	return fmt.Sprintf(
		"%s (id=%d, version=%s, rmse=%.2f): ISM=%.4f GER=%.4f EGP=%.4f IAS=%.4f KtrMult=%.4f GSymp=%.4f GWithdraw=%.4f ADawn=%.2f AFotf=%.2f AFotfIR=%.2f",
		label, r.ID, r.ModelVersion, r.EvalRMSE,
		r.PIS, r.PGER, r.PEGP, r.PIA, r.PKtrMult, r.PSympGain, r.PSympWithdraw, r.PADawn, r.PAFotf, r.PAFotfIR,
	)
}

func runSeed(opts seedOptions, out io.Writer) error {
	if strings.TrimSpace(opts.DBPath) == "" {
		return fmt.Errorf("db path must not be empty")
	}
	absPath, err := filepath.Abs(opts.DBPath)
	if err != nil {
		return fmt.Errorf("resolve db path: %w", err)
	}
	if opts.RevertID <= 0 {
		if opts.EvalRMSE <= 0 || opts.EvalRMSE > 250.0 {
			return fmt.Errorf("eval-rmse %.4f violates validChampionWhere (must be > 0 and <= 250.0)", opts.EvalRMSE)
		}
	}

	db, err := openTargetDB(absPath, opts.Apply)
	if err != nil {
		return err
	}
	defer db.Close()

	currentChamp, err := scanParamRowWithForcing(db, `SELECT `+selectColumns+` FROM patient_parameters WHERE is_champion = 1 ORDER BY id DESC LIMIT 1`)
	if err != nil {
		return fmt.Errorf("query active champion: %w", err)
	}

	if opts.RevertID > 0 {
		target, qErr := scanParamRowWithForcing(db, `SELECT `+selectColumns+` FROM patient_parameters WHERE id = ?`, opts.RevertID)
		if qErr != nil {
			return fmt.Errorf("query revert target id=%d: %w", opts.RevertID, qErr)
		}
		if target == nil {
			return fmt.Errorf("patient_parameters row id=%d not found", opts.RevertID)
		}
		fmt.Fprintf(out, "Target DB: %s\n", absPath)
		fmt.Fprintln(out, formatRowSummary("Current Champion", currentChamp))
		fmt.Fprintln(out, formatRowSummary("Revert Target   ", target))
		if !opts.Apply {
			fmt.Fprintln(out, "DRY RUN: no changes written. Re-run with --apply to promote revert target.")
			return nil
		}
		tx, txErr := db.Begin()
		if txErr != nil {
			return fmt.Errorf("begin tx: %w", txErr)
		}
		defer tx.Rollback()
		if _, err := tx.Exec(`UPDATE patient_parameters SET is_champion = 0 WHERE is_champion = 1`); err != nil {
			return fmt.Errorf("demote active champions: %w", err)
		}
		if _, err := tx.Exec(`UPDATE patient_parameters SET is_champion = 1 WHERE id = ?`, opts.RevertID); err != nil {
			return fmt.Errorf("promote revert target id=%d: %w", opts.RevertID, err)
		}
		if err := tx.Commit(); err != nil {
			return fmt.Errorf("commit tx: %w", err)
		}
		fmt.Fprintf(out, "APPLIED: restored id=%d as sole champion.\n", opts.RevertID)
		return nil
	}

	latestRow, err := scanParamRowWithForcing(db, `SELECT `+selectColumns+` FROM patient_parameters ORDER BY id DESC LIMIT 1`)
	if err != nil {
		return fmt.Errorf("query latest patient_parameters row: %w", err)
	}

	next := baseFallbackRow()
	if latestRow != nil {
		next = *latestRow
	}
	now := opts.Now
	if now.IsZero() {
		now = time.Now().UTC()
	}
	next.ID = 0
	next.IsChampion = true
	next.PIS = SeedISM
	next.PGER = SeedGER
	next.PEGP = SeedEGP
	next.PIA = SeedIAS
	next.PKtrMult = SeedKtrMult
	next.PSympGain = SeedSympGain
	next.PADawn = SeedADawn
	next.PAFotf = SeedAFotf
	next.PAFotfIR = SeedAFotfIR
	next.ModelVersion = SeedModelVersion
	next.EvalRMSE = opts.EvalRMSE

	fmt.Fprintf(out, "Target DB: %s\n", absPath)
	fmt.Fprintln(out, formatRowSummary("Current Champion", currentChamp))
	if latestRow != nil && (currentChamp == nil || latestRow.ID != currentChamp.ID) {
		fmt.Fprintln(out, formatRowSummary("Latest Row (src)", latestRow))
	}
	fmt.Fprintln(out, formatRowSummary("Seeded Champion ", &next))

	if !opts.Apply {
		fmt.Fprintln(out, "DRY RUN: no changes written. Re-run with --apply to commit new champion.")
		return nil
	}

	tx, err := db.Begin()
	if err != nil {
		return fmt.Errorf("begin tx: %w", err)
	}
	defer tx.Rollback()

	if _, err := tx.Exec(`UPDATE patient_parameters SET is_champion = 0 WHERE is_champion = 1`); err != nil {
		return fmt.Errorf("demote active champions: %w", err)
	}

	if !hasParamColumn(db, "p_a_dawn") {
		if _, err := tx.Exec(`ALTER TABLE patient_parameters ADD COLUMN p_a_dawn REAL NOT NULL DEFAULT 0.20`); err != nil {
			return fmt.Errorf("add p_a_dawn column: %w", err)
		}
	}
	if !hasParamColumn(db, "p_a_fotf") {
		if _, err := tx.Exec(`ALTER TABLE patient_parameters ADD COLUMN p_a_fotf REAL NOT NULL DEFAULT 0.40`); err != nil {
			return fmt.Errorf("add p_a_fotf column: %w", err)
		}
	}
	if !hasParamColumn(db, "p_a_fotf_ir") {
		if _, err := tx.Exec(`ALTER TABLE patient_parameters ADD COLUMN p_a_fotf_ir REAL NOT NULL DEFAULT 0.0`); err != nil {
			return fmt.Errorf("add p_a_fotf_ir column: %w", err)
		}
	}

	res, err := tx.Exec(`
		INSERT INTO patient_parameters (
			created_at, is_champion, p_is, p_ger, p_egp, p_ia,
			p_meal, p_decay, p_fat, p_protein,
			p_autobasal, p_vg, p_glucagon_sens, p_glucagon_rate,
			p_kg4, p_tau_cgm, p_symp_gain, p_km0,
			p_ktr_mult, p_renal_mult, p_symp_withdraw, p_symp_nhgu_inhib,
			p_a_dawn, p_a_fotf, p_a_fotf_ir,
			model_version, eval_rmse
		) VALUES (?, 1, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	`,
		now.UTC(), next.PIS, next.PGER, next.PEGP, next.PIA,
		next.PMeal, next.PDecay, next.PFat, next.PProtein,
		next.PAutoBasal, next.PVG, next.PGlucagonSens, next.PGlucagonRate,
		next.PKg4, next.PTauCGM, next.PSympGain, next.PKm0,
		next.PKtrMult, next.PRenalMult, next.PSympWithdraw, next.PSympNHGU,
		next.PADawn, next.PAFotf, next.PAFotfIR,
		next.ModelVersion, next.EvalRMSE,
	)
	if err != nil {
		return fmt.Errorf("insert seeded champion: %w", err)
	}
	insertedID, _ := res.LastInsertId()

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit tx: %w", err)
	}

	fmt.Fprintf(out, "APPLIED: inserted new champion row id=%d.\n", insertedID)
	if currentChamp != nil && currentChamp.ID > 0 {
		fmt.Fprintf(out, "Rollback command: seed_champion -db %s -revert-id %d --apply\n", absPath, currentChamp.ID)
	}
	return nil
}

func main() {
	dbPath := flag.String("db", defaultDBPath(), "Path to target BetaDaemon SQLite database")
	apply := flag.Bool("apply", false, "Apply mutation to DB (default false = read-only dry-run)")
	evalRMSE := flag.Float64("eval-rmse", DefaultEvalRMSE, "Validation RMSE recorded on seeded champion (0 < rmse <= 65.0)")
	revertID := flag.Int64("revert-id", 0, "Optional patient_parameters.id to restore as sole active champion")
	flag.Parse()

	opts := seedOptions{
		DBPath:   *dbPath,
		Apply:    *apply,
		EvalRMSE: *evalRMSE,
		RevertID: *revertID,
		Now:      time.Now().UTC(),
	}
	if err := runSeed(opts, os.Stdout); err != nil {
		fmt.Fprintf(os.Stderr, "seed_champion error: %v\n", err)
		os.Exit(1)
	}
}
