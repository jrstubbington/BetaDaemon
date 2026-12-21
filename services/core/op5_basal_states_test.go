package main

import (
	"testing"
	"time"

	"betadaemon/core/mpc"
)

func TestApplyOP5BasalStatesMarksGapsManual(t *testing.T) {
	setupTestDB(t)

	// Day 1 (2026-12-19): has one 30-min automated_max interval -> gaps must be "manual".
	if _, err := db.Exec(
		`INSERT INTO op5_basal_states (start_ts, end_ts, state, source) VALUES (?, ?, ?, 'glooko')`,
		"2026-12-19 02:00:00", "2026-12-19 02:30:00", "automated_max",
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

	start := time.Date(2026, 12, 19, 0, 0, 0, 0, time.UTC)
	steps := make([]mpc.TimeStep, 3*24*12) // 3 days at 5-min resolution
	applyOP5BasalStatesToHistory(db, start, steps, start.Add(72*time.Hour))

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
}
