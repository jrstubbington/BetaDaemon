package main

import (
	"testing"
	"time"

	"betadaemon/core/mpc"
)

func TestApplyOP5BasalStatesMarksGapsManual(t *testing.T) {
	setupTestDB(t)

	// Day 1 (2026-12-19): has automated_max [02:00, 02:30] and automated [23:00, 23:30]
	// -> interior gaps (00:00Z, 12:00Z) must be "manual".
	if _, err := db.Exec(
		`INSERT INTO op5_basal_states (start_ts, end_ts, state, source) VALUES (?, ?, ?, 'glooko'), (?, ?, ?, 'glooko')`,
		"2026-12-19 02:00:00", "2026-12-19 02:30:00", "automated_max",
		"2026-12-19 23:00:00", "2026-12-19 23:30:00", "automated",
	); err != nil {
		t.Fatalf("seed op5_basal_states: %v", err)
	}
	// Day 2 (2026-12-20): no op5_basal_states rows, manual_mode_pct = 100 -> all "manual".
	if _, err := db.Exec(
		`INSERT INTO glooko_daily_insulin (day_date, basal_units, bolus_units, total_units, auto_mode_pct, manual_mode_pct)
		 VALUES ('2026-12-20', 27.0, 20.0, 47.0, 0, 100)`,
	); err != nil {
		t.Fatalf("seed glooko_daily_insulin: %v", err)
	}
	// Day 3 (2026-12-21): no rows in either table -> stays "" (SmartAdjust fallback).
	// Day 4 (2026-12-22): mixed day (54% auto / 46% manual) with zero op5_basal_states rows -> stays "".
	if _, err := db.Exec(
		`INSERT INTO glooko_daily_insulin (day_date, basal_units, bolus_units, total_units, auto_mode_pct, manual_mode_pct)
		 VALUES ('2026-12-22', 32.6, 36.2, 68.8, 54.0, 46.0)`,
	); err != nil {
		t.Fatalf("seed day4 glooko_daily_insulin: %v", err)
	}

	start := time.Date(2026, 12, 19, 0, 0, 0, 0, time.UTC)
	steps := make([]mpc.TimeStep, 4*24*12) // 4 days at 5-min resolution
	applyOP5BasalStatesToHistory(db, start, steps, start.Add(96*time.Hour))

	// Day 1 @ 02:10Z (index 26) -> automated_max
	if got := steps[26].OP5BasalState; got != "automated_max" {
		t.Errorf("day1 inside interval = %q, want automated_max", got)
	}
	// Day 1 @ 00:00Z (index 0) and 12:00Z (index 144) -> manual
	for _, idx := range []int{0, 144} {
		if got := steps[idx].OP5BasalState; got != "manual" {
			t.Errorf("day1 gap idx=%d = %q, want manual", idx, got)
		}
	}
	// Day 2 @ 00:00Z (288) and 12:00Z (432) -> manual
	for _, idx := range []int{288, 432} {
		if got := steps[idx].OP5BasalState; got != "manual" {
			t.Errorf("day2 idx=%d = %q, want manual", idx, got)
		}
	}
	// Day 3 @ 00:00Z (576) and 12:00Z (720) -> ""
	for _, idx := range []int{576, 720} {
		if got := steps[idx].OP5BasalState; got != "" {
			t.Errorf("day3 idx=%d = %q, want empty (SmartAdjust fallback)", idx, got)
		}
	}
	// Day 4 @ 00:00Z (864) and 12:00Z (1008): mixed day with zero OP5 bars must stay ""
	for _, idx := range []int{864, 1008} {
		if got := steps[idx].OP5BasalState; got != "" {
			t.Errorf("day4 mixed idx=%d = %q, want empty (must not force 100%% manual)", idx, got)
		}
	}
}

func TestApplyOP5BasalStatesUnsyncedTailVsInteriorGap(t *testing.T) {
	setupTestDB(t)

	// Dec 20 bounded interior Manual Mode gap (14:01-19:26 CST = 20:01-01:26Z)
	// bounded on both sides by synced automated rows.
	// Dec 23 synced through 06:56 CST (12:56Z); 07:25-09:20 CST (13:25-15:20Z) is
	// an unsynced tail after MAX(end_ts) and must NOT be backfilled as "manual".
	if _, err := db.Exec(
		`INSERT INTO op5_basal_states (start_ts, end_ts, state, source) VALUES
		 ('2026-12-20 19:41:00', '2026-12-20 20:01:00', 'automated', 'glooko'),
		 ('2026-12-21 01:26:00', '2026-12-21 02:11:00', 'automated', 'glooko'),
		 ('2026-12-23 11:36:00', '2026-12-23 12:56:26', 'automated_max', 'glooko')`,
	); err != nil {
		t.Fatalf("seed op5_basal_states: %v", err)
	}

	// Interior gap check on Dec 20 14:00-19:30 CST (20:00Z-01:30Z).
	s20 := time.Date(2026, 12, 20, 20, 0, 0, 0, time.UTC)
	steps20 := make([]mpc.TimeStep, 66) // 5.5h
	applyOP5BasalStatesToHistory(db, s20, steps20, s20.Add(6*time.Hour))
	if got := steps20[0].OP5BasalState; got != "automated" {
		t.Errorf("Dec 20 20:00Z = %q, want automated", got)
	}
	for _, idx := range []int{2, 24, 60} { // 20:10Z, 22:00Z, 01:00Z
		if got := steps20[idx].OP5BasalState; got != "manual" {
			t.Errorf("Dec 20 interior gap idx=%d = %q, want manual", idx, got)
		}
	}

	// Unsynced tail check on Dec 23 06:30-09:20 CST (12:30Z-15:20Z).
	s23 := time.Date(2026, 12, 23, 12, 30, 0, 0, time.UTC)
	steps23 := make([]mpc.TimeStep, 34) // 2h50m
	applyOP5BasalStatesToHistory(db, s23, steps23, s23.Add(3*time.Hour))
	if got := steps23[0].OP5BasalState; got != "automated_max" {
		t.Errorf("Dec 23 12:30Z = %q, want automated_max", got)
	}
	for _, idx := range []int{6, 12, 24, 33} { // 13:00Z (07:00 CST) .. 15:15Z (09:15 CST)
		if got := steps23[idx].OP5BasalState; got != "" {
			t.Errorf("Dec 23 unsynced tail idx=%d = %q, want empty (must not label unsynced tail manual)", idx, got)
		}
	}
}

func TestComputeRollingAdaptiveBasalTDIBoundedByProgrammed(t *testing.T) {
	setupTestDB(t)

	// Day 1 (before asOf): total_units=60.0 -> (60*0.50)/24 = 1.25 U/hr (basal_units=36.0 must NOT be used).
	if _, err := db.Exec(
		`INSERT INTO glooko_daily_insulin (day_date, basal_units, bolus_units, total_units, auto_mode_pct, manual_mode_pct)
		 VALUES ('2026-12-19', 36.0, 24.0, 60.0, 80, 20)`,
	); err != nil {
		t.Fatalf("seed day1: %v", err)
	}
	// Day 2 (before asOf): total_units=48.0 -> (48*0.50)/24 = 1.00 U/hr; avg=(60+48)/2=54 -> 1.125 U/hr.
	if _, err := db.Exec(
		`INSERT INTO glooko_daily_insulin (day_date, basal_units, bolus_units, total_units, auto_mode_pct, manual_mode_pct)
		 VALUES ('2026-12-20', 40.0, 8.0, 48.0, 50, 50)`,
	); err != nil {
		t.Fatalf("seed day2: %v", err)
	}
	// Day 3 (on/after asOf): must be excluded by strict causality (day_date < asOfDate).
	if _, err := db.Exec(
		`INSERT INTO glooko_daily_insulin (day_date, basal_units, bolus_units, total_units, auto_mode_pct, manual_mode_pct)
		 VALUES ('2026-12-21', 72.0, 10.0, 120.0, 100, 0)`,
	); err != nil {
		t.Fatalf("seed day3: %v", err)
	}

	asOf := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	got := ComputeRollingAdaptiveBasalUHrAt(db, asOf, 1.10)
	want := (54.0 * 0.50) / 24.0 // 1.125 U/hr (inside [0.88, 1.32])
	if got < want-1e-6 || got > want+1e-6 {
		t.Fatalf("ComputeRollingAdaptiveBasalUHrAt = %.4f, want %.4f", got, want)
	}

	// Verify [0.80x, 1.20x] programmed-basal clamp against extreme TDI surges/drops.
	if hi := ComputeRollingAdaptiveBasalUHrAt(db, asOf, 0.50); hi < 0.60-1e-6 || hi > 0.60+1e-6 {
		t.Errorf("expected upper clamp 1.20*0.50=0.60, got %.4f", hi)
	}
	if lo := ComputeRollingAdaptiveBasalUHrAt(db, asOf, 2.00); lo < 1.60-1e-6 || lo > 1.60+1e-6 {
		t.Errorf("expected lower clamp 0.80*2.00=1.60, got %.4f", lo)
	}
}
