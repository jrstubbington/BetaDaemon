package main

import (
	"math"
	"testing"
	"time"
)

func TestFetchSiteChangeTimesInRangeAndReplayWiring(t *testing.T) {
	setupTestDB(t)
	conn := getDB()

	base := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	siteAtStart := base
	siteMid := base.Add(2 * time.Hour)
	siteAfter := base.Add(6 * time.Hour)

	for _, sc := range []struct {
		ts  time.Time
		loc string
	}{
		{siteAtStart, "Abdomen"},
		{siteMid, "Arm"},
		{siteAfter, "Abdomen"},
	} {
		if _, err := conn.Exec(`INSERT INTO site_changes (timestamp, location, notes) VALUES (?, ?, '')`,
			sc.ts.Format("2006-01-02 15:04:05"), sc.loc); err != nil {
			t.Fatalf("insert site_change: %v", err)
		}
	}

	// Strictly > startUTC and <= endUTC: excludes siteAtStart, includes siteMid, excludes siteAfter.
	got := fetchSiteChangeTimesInRangeFromConn(conn, base, base.Add(4*time.Hour))
	if len(got) != 1 || !got[0].Equal(siteMid) {
		t.Fatalf("fetchSiteChangeTimesInRangeFromConn = %v, want [%v]", got, siteMid)
	}

	// Seed basal, champion params (BaseISM=1.0), meal+bolus, and continuous CGM readings
	// with a routine site_change at siteMid (no site_leak exclusion).
	if _, err := conn.Exec(`INSERT INTO basal_rates (timestamp, rate_u_hr) VALUES (?, 1.0)`,
		base.Add(-1*time.Hour).Format("2006-01-02 15:04:05")); err != nil {
		t.Fatalf("insert basal_rate: %v", err)
	}
	// E3's low-IOB observability gate requires active bolus IOB for OnlineISM adaptation,
	// so seed a meal bolus alongside the 60g meal at base+25m before the site change.
	if _, err := conn.Exec(`INSERT INTO insulin_doses (timestamp, units, type, duration_min) VALUES (?, 6.0, 'rapid', 0)`,
		base.Add(25*time.Minute).Format("2006-01-02 15:04:05")); err != nil {
		t.Fatalf("insert meal bolus: %v", err)
	}
	if _, err := conn.Exec(`INSERT INTO insulin_doses (timestamp, units, type, duration_min) VALUES (?, 8.0, 'rapid', 0)`,
		siteMid.Add(-20*time.Minute).Format("2006-01-02 15:04:05")); err != nil {
		t.Fatalf("insert pre-change bolus: %v", err)
	}
	if _, err := conn.Exec(`INSERT INTO meals (timestamp, name, carbs_g, fat_g, protein_g, sugar_g, fiber_g, glycemic_index) VALUES (?, 'Meal', 60, 10, 15, 20, 3, 65)`,
		base.Add(25*time.Minute).Format("2006-01-02 15:04:05")); err != nil {
		t.Fatalf("insert meal: %v", err)
	}

	// Feed persistently low CGM readings during [base, siteMid) to pull onlineISM above BaseISM (1.0),
	// then one observation after siteMid so we can observe the reset + preserved pre-change IOB.
	for m := 0; m <= 130; m += 5 {
		ts := base.Add(time.Duration(m) * time.Minute)
		bg := 85.0
		if m == 0 {
			bg = 135.0
		}
		if _, err := conn.Exec(`INSERT INTO bg_readings (timestamp, value_mgdl, source) VALUES (?, ?, 'cgm')`,
			ts.Format("2006-01-02 15:04:05"), bg); err != nil {
			t.Fatalf("insert bg_reading: %v", err)
		}
	}

	res, err := RunEnKFCalibrationBacktest(conn, CalibrationBacktestConfig{
		StartUTC:     base,
		EndUTC:       base.Add(140 * time.Minute),
		Weight:       81.87,
		SourceFilter: "cgm",
	})
	if err != nil {
		t.Fatalf("RunEnKFCalibrationBacktest: %v", err)
	}
	if len(res.Records) < 10 {
		t.Fatalf("expected >= 10 backtest records, got %d", len(res.Records))
	}

	var preSiteRec, postSiteRec *CalibrationRecord
	for i := range res.Records {
		r := &res.Records[i]
		if r.Timestamp.Before(siteMid) {
			preSiteRec = r
		} else if postSiteRec == nil {
			postSiteRec = r
		}
	}
	if preSiteRec == nil || postSiteRec == nil {
		t.Fatalf("missing pre/post site change records (pre=%v post=%v)", preSiteRec, postSiteRec)
	}

	const baseISM = 1.0
	if math.Abs(preSiteRec.OnlineISM-baseISM) < 0.05 {
		t.Fatalf("expected pre-site-change OnlineISM to drift off BaseISM=1.0, got %.3f", preSiteRec.OnlineISM)
	}
	if math.Abs(postSiteRec.OnlineISM-baseISM) >= math.Abs(preSiteRec.OnlineISM-baseISM) {
		t.Errorf("expected post-site-change OnlineISM (%.3f) to reset closer to BaseISM=1.0 than pre-change (%.3f)",
			postSiteRec.OnlineISM, preSiteRec.OnlineISM)
	}
	if postSiteRec.IOB <= 1.0 {
		t.Errorf("expected routine site_change to preserve pre-change SC insulin IOB (>1.0U), got %.3fU", postSiteRec.IOB)
	}
}
