package main

import (
	"bytes"
	"database/sql"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	_ "github.com/mattn/go-sqlite3"
)

func createTestPatientParamsDB(t *testing.T, withInitialChampion bool) string {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "test.db")
	db, err := sql.Open("sqlite3", dbPath)
	if err != nil {
		t.Fatalf("open temp sqlite: %v", err)
	}
	defer db.Close()

	_, err = db.Exec(`CREATE TABLE patient_parameters (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		created_at DATETIME NOT NULL,
		is_champion BOOLEAN NOT NULL DEFAULT 0,
		p_is REAL NOT NULL DEFAULT 1.0,
		p_ger REAL NOT NULL DEFAULT 1.0,
		p_egp REAL NOT NULL DEFAULT 1.0,
		p_ia REAL NOT NULL DEFAULT 1.0,
		p_meal REAL NOT NULL DEFAULT 1.0,
		p_decay REAL NOT NULL DEFAULT 0.0,
		p_fat REAL NOT NULL DEFAULT 1.0,
		p_protein REAL NOT NULL DEFAULT 1.0,
		p_autobasal REAL NOT NULL DEFAULT 1.5,
		p_vg REAL NOT NULL DEFAULT 0.90,
		p_glucagon_sens REAL NOT NULL DEFAULT 0.01,
		p_glucagon_rate REAL NOT NULL DEFAULT 0.02,
		p_kg4 REAL NOT NULL DEFAULT 0.02,
		p_tau_cgm REAL NOT NULL DEFAULT 1.0,
		p_symp_gain REAL NOT NULL DEFAULT 0.15,
		p_km0 REAL NOT NULL DEFAULT 1.0,
		p_ktr_mult REAL NOT NULL DEFAULT 1.0,
		p_renal_mult REAL NOT NULL DEFAULT 1.0,
		p_symp_withdraw REAL NOT NULL DEFAULT 0.0,
		p_symp_nhgu_inhib REAL NOT NULL DEFAULT 0.0,
		model_version TEXT DEFAULT 'legacy',
		eval_rmse REAL NOT NULL DEFAULT 0.0
	)`)
	if err != nil {
		t.Fatalf("create table: %v", err)
	}

	if withInitialChampion {
		_, err = db.Exec(`
			INSERT INTO patient_parameters (
				created_at, is_champion, p_is, p_ger, p_egp, p_ia,
				p_meal, p_decay, p_fat, p_protein,
				p_autobasal, p_vg, p_glucagon_sens, p_glucagon_rate,
				p_kg4, p_tau_cgm, p_symp_gain, p_km0,
				p_ktr_mult, p_renal_mult, p_symp_withdraw, p_symp_nhgu_inhib,
				model_version, eval_rmse
			) VALUES (?, 1, 0.8547, 1.1338, 1.0412, 1.0, 1.0, 1.0, 1.0, 1.0, 1.5, 1.0, 0.002, 0.005, 0.0, 1.0, 0.152371, 1.0, 1.0, 1.0, 0.199715, 0.0, 'stubbington_map_v4', 69.44)
		`, time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC))
		if err != nil {
			t.Fatalf("insert initial champion: %v", err)
		}
	}
	return dbPath
}

func TestSeedChampionDryRunAndApplyAndRevert(t *testing.T) {
	dbPath := createTestPatientParamsDB(t, true)
	beforeStat, err := os.Stat(dbPath)
	if err != nil {
		t.Fatalf("stat db: %v", err)
	}

	// 1. Default dry-run must NOT mutate the DB at all.
	var dryOut bytes.Buffer
	err = runSeed(seedOptions{
		DBPath:   dbPath,
		Apply:    false,
		EvalRMSE: DefaultEvalRMSE,
		Now:      time.Date(2026, 12, 8, 17, 0, 0, 0, time.UTC),
	}, &dryOut)
	if err != nil {
		t.Fatalf("dry-run failed: %v", err)
	}
	if !strings.Contains(dryOut.String(), "DRY RUN") || !strings.Contains(dryOut.String(), "GSymp=0.3000") {
		t.Fatalf("unexpected dry-run output:\n%s", dryOut.String())
	}

	afterDryStat, err := os.Stat(dbPath)
	if err != nil {
		t.Fatalf("post-dry-run stat: %v", err)
	}
	if afterDryStat.Size() != beforeStat.Size() || !afterDryStat.ModTime().Equal(beforeStat.ModTime()) {
		t.Fatalf("dry-run modified DB file")
	}

	// 2. Apply inserts new champion, demotes prior champion, preserves GSymp & GWithdraw, and satisfies validChampionWhere.
	var applyOut bytes.Buffer
	err = runSeed(seedOptions{
		DBPath:   dbPath,
		Apply:    true,
		EvalRMSE: DefaultEvalRMSE,
		Now:      time.Date(2026, 12, 8, 17, 5, 0, 0, time.UTC),
	}, &applyOut)
	if err != nil {
		t.Fatalf("apply failed: %v", err)
	}
	if !strings.Contains(applyOut.String(), "APPLIED:") || !strings.Contains(applyOut.String(), "-revert-id 1") {
		t.Fatalf("unexpected apply output:\n%s", applyOut.String())
	}

	db, err := sql.Open("sqlite3", dbPath)
	if err != nil {
		t.Fatalf("reopen db: %v", err)
	}
	defer db.Close()

	var totalRows, activeCount, validCount int
	if err := db.QueryRow(`SELECT COUNT(*) FROM patient_parameters`).Scan(&totalRows); err != nil {
		t.Fatalf("count rows: %v", err)
	}
	if totalRows != 2 {
		t.Fatalf("expected 2 rows after seed, got %d", totalRows)
	}
	if err := db.QueryRow(`SELECT COUNT(*) FROM patient_parameters WHERE is_champion = 1`).Scan(&activeCount); err != nil {
		t.Fatalf("count active: %v", err)
	}
	if activeCount != 1 {
		t.Fatalf("expected 1 active champion, got %d", activeCount)
	}
	if err := db.QueryRow(`
		SELECT COUNT(*) FROM patient_parameters
		WHERE is_champion = 1 AND model_version = 'stubbington_map_v4'
		  AND eval_rmse > 0 AND eval_rmse <= 250.0
		  AND p_is > 0.38 AND p_is < 2.95 AND p_egp > 0.52 AND p_egp < 1.78
	`).Scan(&validCount); err != nil {
		t.Fatalf("validChampionWhere check: %v", err)
	}
	if validCount != 1 {
		t.Fatalf("seeded champion does not satisfy validChampionWhere")
	}

	var id int64
	var ism, ger, egp, ias, ktr, symp, withdraw, aDawn, aFotf, aFotfIR, rmse float64
	if err := db.QueryRow(`
		SELECT id, p_is, p_ger, p_egp, p_ia, p_ktr_mult, p_symp_gain, p_symp_withdraw,
		       p_a_dawn, p_a_fotf, p_a_fotf_ir, eval_rmse
		FROM patient_parameters WHERE is_champion = 1
	`).Scan(&id, &ism, &ger, &egp, &ias, &ktr, &symp, &withdraw, &aDawn, &aFotf, &aFotfIR, &rmse); err != nil {
		t.Fatalf("fetch new champion: %v", err)
	}
	if id != 2 {
		t.Fatalf("expected new champion id=2, got %d", id)
	}
	if math.Abs(ism-SeedISM) > 1e-6 || math.Abs(ger-SeedGER) > 1e-6 || math.Abs(egp-SeedEGP) > 1e-6 ||
		math.Abs(ias-SeedIAS) > 1e-6 || math.Abs(ktr-SeedKtrMult) > 1e-6 || math.Abs(rmse-DefaultEvalRMSE) > 1e-6 {
		t.Fatalf("unexpected seeded values: ism=%.4f ger=%.4f egp=%.4f ias=%.4f ktr=%.4f rmse=%.2f",
			ism, ger, egp, ias, ktr, rmse)
	}
	if math.Abs(symp-SeedSympGain) > 1e-6 || math.Abs(withdraw-0.199715) > 1e-6 ||
		math.Abs(aDawn-SeedADawn) > 1e-6 || math.Abs(aFotf-SeedAFotf) > 1e-6 || math.Abs(aFotfIR-SeedAFotfIR) > 1e-6 {
		t.Fatalf("expected GSymp=%.4f GWithdraw=0.199715 ADawn=%.2f AFotf=%.2f AFotfIR=%.2f, got %.6f / %.6f / %.2f / %.2f / %.2f",
			SeedSympGain, SeedADawn, SeedAFotf, SeedAFotfIR, symp, withdraw, aDawn, aFotf, aFotfIR)
	}

	// 3. Revert restores id=1 as sole champion.
	var revertOut bytes.Buffer
	if err := runSeed(seedOptions{
		DBPath:   dbPath,
		Apply:    true,
		RevertID: 1,
	}, &revertOut); err != nil {
		t.Fatalf("revert failed: %v", err)
	}
	var revertedID int64
	if err := db.QueryRow(`SELECT id FROM patient_parameters WHERE is_champion = 1`).Scan(&revertedID); err != nil {
		t.Fatalf("query reverted champion: %v", err)
	}
	if revertedID != 1 {
		t.Fatalf("expected reverted champion id=1, got %d", revertedID)
	}
}

func TestSeedChampionRejectsInvalidEvalRMSEAndEmptyFallback(t *testing.T) {
	dbPath := createTestPatientParamsDB(t, false)
	var out bytes.Buffer
	if err := runSeed(seedOptions{DBPath: dbPath, Apply: true, EvalRMSE: 0}, &out); err == nil {
		t.Fatalf("expected error for eval-rmse=0")
	}
	if err := runSeed(seedOptions{DBPath: dbPath, Apply: true, EvalRMSE: 260.0}, &out); err == nil {
		t.Fatalf("expected error for eval-rmse=260.0")
	}

	// Applying to an empty table falls back to GSymp=0.1524 / GWithdraw=0.1997 cleanly.
	if err := runSeed(seedOptions{DBPath: dbPath, Apply: true, EvalRMSE: DefaultEvalRMSE}, &out); err != nil {
		t.Fatalf("apply on empty table failed: %v", err)
	}
	db, err := sql.Open("sqlite3", dbPath)
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer db.Close()
	var symp, withdraw float64
	if err := db.QueryRow(`SELECT p_symp_gain, p_symp_withdraw FROM patient_parameters WHERE is_champion = 1`).Scan(&symp, &withdraw); err != nil {
		t.Fatalf("query empty fallback row: %v", err)
	}
	if math.Abs(symp-FallbackSympGain) > 1e-6 || math.Abs(withdraw-FallbackSympWithdraw) > 1e-6 {
		t.Fatalf("expected fallback GSymp=%.4f GWithdraw=%.4f, got %.4f / %.4f", FallbackSympGain, FallbackSympWithdraw, symp, withdraw)
	}
}
