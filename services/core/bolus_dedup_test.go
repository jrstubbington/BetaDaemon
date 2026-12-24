package main

import (
	"math"
	"testing"
	"time"

	"betadaemon/pkg/delivery"
)

func TestCrossSourceBolusDeduplication(t *testing.T) {
	setupTestDB(t)
	conn := getDB()
	base := time.Date(2026, 12, 20, 20, 14, 0, 0, time.UTC)

	t.Run("near-simultaneous Glooko manual wins over App rapid", func(t *testing.T) {
		rows := []bolusRow{
			{ts: base.Add(54 * time.Second), units: 3.20, bolusType: "manual"},
			{ts: base.Add(57 * time.Second), units: 2.70, bolusType: "rapid"},
		}
		got := deduplicateBolusRows(rows)
		if len(got) != 1 || math.Abs(got[0].units-3.20) > 1e-6 || got[0].bolusType != "manual" {
			t.Fatalf("got %+v, want single 3.20U manual row", got)
		}
	})

	t.Run("App rapid earlier than Glooko manual is replaced by Glooko", func(t *testing.T) {
		rows := []bolusRow{
			{ts: base.Add(10 * time.Second), units: 18.40, bolusType: "rapid"},
			{ts: base.Add(33 * time.Second), units: 17.90, bolusType: "manual"},
		}
		got := deduplicateBolusRows(rows)
		if len(got) != 1 || math.Abs(got[0].units-17.90) > 1e-6 || got[0].bolusType != "manual" {
			t.Fatalf("got %+v, want single 17.90U manual row", got)
		}
	})

	t.Run("cross-source clock-skew duplicate across 5-min buckets in FetchHistoryIntervals", func(t *testing.T) {
		t0 := time.Date(2026, 5, 27, 3, 0, 0, 0, time.UTC)
		if _, err := conn.Exec(`INSERT INTO insulin_doses (timestamp, units, type) VALUES (?, 3.20, 'deliveredBolus'), (?, 3.20, 'rapid')`,
			t0.Add(11*time.Second).Format("2006-01-02 15:04:05"),
			t0.Add(9*time.Minute+54*time.Second).Format("2006-01-02 15:04:05")); err != nil {
			t.Fatal(err)
		}
		hist := FetchHistoryIntervals(t0, 6)
		var total float64
		for _, s := range hist {
			total += s.ActiveInsulin
		}
		if math.Abs(total-3.20) > 1e-6 {
			t.Fatalf("FetchHistoryIntervals total insulin = %.2fU, want 3.20U (cross-bucket dup collapsed)", total)
		}
		// Glooko row sits in bucket 0 (03:00-03:05).
		if math.Abs(hist[0].ActiveInsulin-3.20) > 1e-6 {
			t.Fatalf("bucket 0 = %.2fU, want 3.20U", hist[0].ActiveInsulin)
		}
	})

	t.Run("two legitimate App rapid boluses 1 min apart are both preserved", func(t *testing.T) {
		rows := []bolusRow{
			{ts: base, units: 3.00, bolusType: "rapid"},
			{ts: base.Add(time.Minute), units: 2.00, bolusType: "rapid"},
		}
		got := deduplicateBolusRows(rows)
		if len(got) != 2 || math.Abs((got[0].units+got[1].units)-5.00) > 1e-6 {
			t.Fatalf("got %+v, want both rapid boluses summing to 5.00U", got)
		}
	})

	t.Run("two MDI boluses within 2 min are both preserved", func(t *testing.T) {
		rows := []bolusRow{
			{ts: base, units: 4.00, bolusType: "rapid", deliveryMode: string(delivery.ModalityMDI)},
			{ts: base.Add(30 * time.Second), units: 4.00, bolusType: "manual", deliveryMode: string(delivery.ModalityMDI)},
		}
		got := deduplicateBolusRows(rows)
		if len(got) != 2 || math.Abs((got[0].units+got[1].units)-8.00) > 1e-6 {
			t.Fatalf("got %+v, want both MDI boluses summing to 8.00U", got)
		}
	})

	t.Run("Dec 20 blank Glooko manual does not overwrite decision-backed patch_pump bolus", func(t *testing.T) {
		// Exact Dec 20 collision: id=3088 (14:14:54, 3.20U manual, blank) vs
		// id=3077 (14:14:57, 2.70U rapid, patch_pump, decision_id=165).
		rows := []bolusRow{
			{ts: base.Add(54 * time.Second), units: 3.20, bolusType: "manual"},
			{ts: base.Add(57 * time.Second), units: 2.70, bolusType: "rapid", deliveryMode: string(delivery.ModalityPatchPump), decisionID: 165},
		}
		got := deduplicateBolusRows(rows)
		if len(got) != 1 || math.Abs(got[0].units-2.70) > 1e-6 || got[0].decisionID != 165 {
			t.Fatalf("blank-first got %+v, want single 2.70U decision-backed patch_pump row", got)
		}

		// Reverse timestamp order: decision-backed patch_pump row arrives first.
		rowsRev := []bolusRow{
			{ts: base.Add(54 * time.Second), units: 2.70, bolusType: "rapid", deliveryMode: string(delivery.ModalityPatchPump), decisionID: 165},
			{ts: base.Add(57 * time.Second), units: 3.20, bolusType: "manual"},
		}
		gotRev := deduplicateBolusRows(rowsRev)
		if len(gotRev) != 1 || math.Abs(gotRev[0].units-2.70) > 1e-6 || gotRev[0].decisionID != 165 {
			t.Fatalf("app-first got %+v, want single 2.70U decision-backed patch_pump row", gotRev)
		}

		// End-to-end via SQLite + FetchHistoryIntervals.
		t0 := time.Date(2026, 12, 20, 20, 10, 0, 0, time.UTC)
		if _, err := conn.Exec(
			`INSERT INTO insulin_doses (timestamp, units, type, delivery_mode, decision_id) VALUES (?, 3.20, 'manual', '', NULL), (?, 2.70, 'rapid', 'patch_pump', 165)`,
			t0.Add(4*time.Minute+54*time.Second).Format("2006-01-02 15:04:05"),
			t0.Add(4*time.Minute+57*time.Second).Format("2006-01-02 15:04:05"),
		); err != nil {
			t.Fatal(err)
		}
		hist := FetchHistoryIntervals(t0, 3)
		var total float64
		for _, s := range hist {
			total += s.ActiveInsulin
		}
		if math.Abs(total-2.70) > 1e-6 {
			t.Fatalf("FetchHistoryIntervals total insulin = %.2fU, want 2.70U (decision-backed patch_pump preserved)", total)
		}
	})
}
