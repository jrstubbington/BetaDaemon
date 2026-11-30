package main

import (
	"encoding/json"
	"math"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestEndoReportAGPKPIsAndCensoredHigh(t *testing.T) {
	setupTestDB(t)

	// Anchor around 2026-11-29 12:00 UTC with known distribution:
	// 10 readings: 1x 50 (<54), 1x 65 (54-69), 5x 120 (70-180), 2x 210 (181-250), 1x fingerstick_hi (600, >250)
	base := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	readings := []struct {
		offsetMin int
		val       float64
		src       string
	}{
		{-180, 50.0, "cgm"},
		{-150, 65.0, "cgm"},
		{-120, 120.0, "cgm"},
		{-115, 120.0, "cgm"},
		{-110, 120.0, "cgm"},
		{-105, 120.0, "cgm"},
		{-100, 120.0, "cgm"},
		{-60, 210.0, "cgm"},
		{-30, 210.0, "fingerstick"},
		{-10, 600.0, "fingerstick_hi"},
	}
	for _, r := range readings {
		if err := LogBGReading(base.Add(time.Duration(r.offsetMin)*time.Minute), r.val, r.src, "Manual"); err != nil {
			t.Fatalf("LogBGReading: %v", err)
		}
	}

	// Basal rate 1.0 U/hr = 24 U/day across the window
	if _, err := db.Exec(`INSERT INTO basal_rates (timestamp, rate_u_hr) VALUES (?, ?)`,
		base.Add(-48*time.Hour).Format("2006-01-02 15:04:05"), 1.0); err != nil {
		t.Fatalf("insert basal: %v", err)
	}

	report, err := BuildEndoReport(14, "2026-11-28", "2026-11-29", 0, base.Add(time.Hour))
	if err != nil {
		t.Fatalf("BuildEndoReport: %v", err)
	}

	k := report.KPIs
	if k.TotalReadings != 10 || k.CGMReadings != 8 || k.FingerstickReadings != 2 || k.HICount != 1 {
		t.Fatalf("unexpected reading counts: %+v", k)
	}
	if k.TBRVeryLowPct != 10.0 || k.TBRLowPct != 10.0 || k.TBRTotalPct != 20.0 {
		t.Errorf("unexpected TBR breakdown: very_low=%.1f low=%.1f total=%.1f", k.TBRVeryLowPct, k.TBRLowPct, k.TBRTotalPct)
	}
	if k.TIRPct != 50.0 {
		t.Errorf("TIRPct = %.1f, want 50.0", k.TIRPct)
	}
	if k.TARHighPct != 20.0 || k.TARVeryHighPct != 10.0 || k.TARTotalPct != 30.0 {
		t.Errorf("unexpected TAR breakdown: high=%.1f very_high=%.1f total=%.1f", k.TARHighPct, k.TARVeryHighPct, k.TARTotalPct)
	}
	// Numeric mean excludes fingerstick_hi: (50 + 65 + 5*120 + 2*210) / 9 = 1135 / 9 = 126.1
	if math.Abs(k.MeanBG-126.1) > 0.2 {
		t.Errorf("MeanBG = %.1f, want 126.1 (excluding censored >600 from mean)", k.MeanBG)
	}
	expectedGMI := 3.31 + 0.02392*126.111
	if math.Abs(k.GMI-expectedGMI) > 0.05 {
		t.Errorf("GMI = %.2f, want ~%.2f", k.GMI, expectedGMI)
	}
	if k.AvgDailyBasalU != 24.0 {
		t.Errorf("AvgDailyBasalU = %.2f, want 24.00", k.AvgDailyBasalU)
	}
	if report.Period.DataMode != "hybrid" {
		t.Errorf("DataMode = %q, want hybrid", report.Period.DataMode)
	}
}

func TestEndoReportFingerstickDailyLogDedupAndTimezone(t *testing.T) {
	setupTestDB(t)

	// Log at 2026-11-30 02:30 UTC == 2026-11-29 20:30 in CST (tz_offset=360)
	ts := time.Date(2026, 11, 30, 2, 30, 0, 0, time.UTC)
	if err := LogBGReading(ts, 178.0, "fingerstick", "Manual"); err != nil {
		t.Fatalf("LogBGReading: %v", err)
	}
	if _, err := db.Exec(`INSERT INTO meals (timestamp, name, carbs_g, protein_g, fat_g) VALUES (?, ?, ?, ?, ?)`,
		ts.Add(-15*time.Minute).Format(time.RFC3339), "Dinner Bowl", 52.0, 30.0, 14.0); err != nil {
		t.Fatalf("insert meal: %v", err)
	}
	// Duplicate Glooko/manual bolus within 2 min (same units) + basal row (should be ignored from bolus list)
	if _, err := db.Exec(`INSERT INTO insulin_doses (timestamp, units, type) VALUES (?, ?, ?), (?, ?, ?), (?, ?, ?)`,
		ts.Add(-10*time.Minute).Format(time.RFC3339), 6.2, "rapid",
		ts.Add(-8*time.Minute).Format(time.RFC3339), 6.2, "deliveredBolus",
		ts.Add(-5*time.Minute).Format(time.RFC3339), 1.0, "basal",
	); err != nil {
		t.Fatalf("insert boluses: %v", err)
	}

	report, err := BuildEndoReport(7, "", "", 360, ts.Add(30*time.Minute))
	if err != nil {
		t.Fatalf("BuildEndoReport: %v", err)
	}
	if report.Period.DataMode != "fingerstick" {
		t.Errorf("DataMode = %q, want fingerstick", report.Period.DataMode)
	}
	if len(report.DailyLog) != 1 {
		t.Fatalf("expected 1 local day in DailyLog, got %d", len(report.DailyLog))
	}
	day := report.DailyLog[0]
	if day.Date != "2026-11-29" {
		t.Errorf("local Date = %q, want 2026-11-29 in CST (tz_offset=360)", day.Date)
	}
	if day.BolusCount != 1 || math.Abs(day.TotalBolusU-6.2) > 0.01 {
		t.Errorf("expected 1 deduplicated bolus of 6.2U, got count=%d total=%.2fU", day.BolusCount, day.TotalBolusU)
	}
	if day.MealCount != 1 || day.TotalCarbsG != 52.0 || day.Meals[0].Name != "Dinner Bowl" {
		t.Errorf("unexpected daily meal summary: %+v", day)
	}
	if len(day.Fingersticks) != 1 || day.Fingersticks[0].Time != "08:30 PM" {
		t.Errorf("unexpected fingerstick entry in CST: %+v", day.Fingersticks)
	}
	if report.KPIs.CVReliable || report.KPIs.GMIReliable {
		t.Errorf("expected CVReliable=false and GMIReliable=false for 1 reading, got cv=%v gmi=%v",
			report.KPIs.CVReliable, report.KPIs.GMIReliable)
	}
	if len(report.FingerstickPoints) != 1 || report.FingerstickPoints[0].MinuteOfDay != 20*60+30 {
		t.Errorf("expected 1 FingerstickPoint at minute 1230 (20:30), got %+v", report.FingerstickPoints)
	}
	var foundBaseline bool
	for _, ins := range report.Insights {
		if ins.ID == "model_physiology" && ins.Metric == "Baseline (1.0x)" {
			foundBaseline = true
		}
	}
	if !foundBaseline {
		t.Errorf("expected uncalibrated baseline model insight, got %+v", report.Insights)
	}
}

func TestEndoReportSiteWearAndDriftInsights(t *testing.T) {
	setupTestDB(t)

	siteTime := time.Date(2026, 11, 20, 12, 0, 0, 0, time.UTC)
	if err := LogSiteChange(siteTime, "Abdomen", "Pod 1"); err != nil {
		t.Fatalf("LogSiteChange: %v", err)
	}

	// Hours 10-34 (fresh site): 6 readings around 125 mg/dL in morning
	for i := 0; i < 6; i++ {
		if err := LogBGReading(siteTime.Add(time.Duration(10+i*2)*time.Hour), 125.0, "cgm", ""); err != nil {
			t.Fatalf("LogBGReading fresh: %v", err)
		}
	}
	// Late site (>48h) plus 4 consecutive evenings of 5-minute CGM readings rising +10 mg/dL/hr (18:00 -> 22:00: 180 -> 220)
	for d := 0; d < 4; d++ {
		eveningStart := time.Date(2026, 11, 22+d, 18, 0, 0, 0, time.UTC)
		for step := 0; step <= 48; step++ {
			ts := eveningStart.Add(time.Duration(step*5) * time.Minute)
			val := 180.0 + (float64(step)*5.0/60.0)*10.0
			if err := LogBGReading(ts, val, "cgm", ""); err != nil {
				t.Fatalf("LogBGReading evening d=%d step=%d: %v", d, step, err)
			}
		}
	}

	report, err := BuildEndoReport(14, "2026-11-19", "2026-11-26", 0, time.Date(2026, 11, 26, 12, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatalf("BuildEndoReport: %v", err)
	}
	if report.KPIs.CGMActivePct <= 0 {
		t.Errorf("expected positive CGMActivePct, got %.1f", report.KPIs.CGMActivePct)
	}

	var foundSiteWarn, foundDrift bool
	for _, ins := range report.Insights {
		if ins.ID == "site_wear" && ins.Severity == "warning" {
			foundSiteWarn = true
		}
		if ins.ID == "tod_pattern" && ins.Severity == "warning" && ins.Metric == "+10 mg/dL/hr" {
			foundDrift = true
		}
	}
	if !foundSiteWarn {
		t.Errorf("expected late pod wear warning insight (>48h elevation), got insights=%+v", report.Insights)
	}
	if !foundDrift {
		t.Errorf("expected time-of-day upward drift +10 mg/dL/hr insight, got insights=%+v", report.Insights)
	}
}

func TestEndoReportHalfUpRoundingAndPrintCopy(t *testing.T) {
	setupTestDB(t)

	now := time.Date(2026, 11, 29, 23, 0, 0, 0, time.UTC)
	if err := LogSiteChange(now.Add(-168*24*time.Hour), "Abdomen", "Old pod"); err != nil {
		t.Fatalf("LogSiteChange: %v", err)
	}
	if err := LogBGReading(now.Add(-90*time.Minute), 400.0, "fingerstick", "Manual"); err != nil {
		t.Fatalf("LogBGReading 400: %v", err)
	}
	if err := LogBGReading(now.Add(-20*time.Minute), 393.0, "fingerstick", "Manual"); err != nil {
		t.Fatalf("LogBGReading 393: %v", err)
	}

	report, err := BuildEndoReport(14, "", "", 0, now)
	if err != nil {
		t.Fatalf("BuildEndoReport: %v", err)
	}

	var foundTargetsMean397, foundPrintSite bool
	for _, ins := range report.Insights {
		if ins.ID == "clinical_targets" && ins.Summary != "" {
			if containsAll(ins.Summary, "Mean 397 mg/dL") {
				foundTargetsMean397 = true
			}
		}
		if ins.ID == "site_wear" && ins.PrintTitle == "Infusion Site Changes Not Logged" && ins.PrintSummary != "" {
			foundPrintSite = true
		}
	}
	if !foundTargetsMean397 {
		t.Errorf("expected Mean 397 mg/dL (half-away-from-zero from 396.5), got insights=%+v", report.Insights)
	}
	if !foundPrintSite {
		t.Errorf("expected neutral PrintTitle/PrintSummary on stale site insight, got insights=%+v", report.Insights)
	}
}

func containsAll(haystack string, subs ...string) bool {
	for _, s := range subs {
		if len(s) == 0 {
			continue
		}
		found := false
		for i := 0; i+len(s) <= len(haystack); i++ {
			if haystack[i:i+len(s)] == s {
				found = true
				break
			}
		}
		if !found {
			return false
		}
	}
	return true
}

func TestEndoReportEmptyWindowHTTP(t *testing.T) {
	setupTestDB(t)

	req := httptest.NewRequest(http.MethodGet, "/api/report/endo?days=14&tz_offset=360", nil)
	rec := httptest.NewRecorder()
	handleEndoReport(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("HTTP status = %d, want 200 (%s)", rec.Code, rec.Body.String())
	}
	var resp EndoReportResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("JSON unmarshal failed: %v", err)
	}
	if resp.Period.DataMode != "empty" {
		t.Errorf("DataMode = %q, want empty", resp.Period.DataMode)
	}
	if len(resp.AGPHourly) != 24 {
		t.Errorf("len(AGPHourly) = %d, want 24", len(resp.AGPHourly))
	}
}

func TestEndoReportEstimatedContinuousTIR(t *testing.T) {
	setupTestDB(t)

	// Two fingerstick checks 4h apart (within the 8h gap cap) with basal insulin holding steady
	base := time.Date(2026, 11, 29, 10, 0, 0, 0, time.UTC)
	if err := LogBGReading(base, 125.0, "fingerstick", "Manual"); err != nil {
		t.Fatalf("LogBGReading 1: %v", err)
	}
	if err := LogBGReading(base.Add(4*time.Hour), 118.0, "fingerstick", "Manual"); err != nil {
		t.Fatalf("LogBGReading 2: %v", err)
	}
	if _, err := db.Exec(`INSERT INTO basal_rates (timestamp, rate_u_hr) VALUES (?, ?)`,
		base.Add(-24*time.Hour).Format("2006-01-02 15:04:05"), 1.0); err != nil {
		t.Fatalf("insert basal: %v", err)
	}

	report, err := BuildEndoReport(14, "2026-11-28", "2026-11-29", 0, base.Add(5*time.Hour))
	if err != nil {
		t.Fatalf("BuildEndoReport: %v", err)
	}
	if report.Period.DataMode != "fingerstick" {
		t.Fatalf("DataMode = %q, want fingerstick", report.Period.DataMode)
	}
	if report.KPIs.TIRPct != 100.0 {
		t.Errorf("raw KPIs.TIRPct = %.1f, want 100.0", report.KPIs.TIRPct)
	}
	if report.EstimatedTIR == nil || !report.EstimatedTIR.Available {
		t.Fatalf("expected EstimatedTIR to be available, got %+v", report.EstimatedTIR)
	}
	est := report.EstimatedTIR
	if est.MaxGapHours != 8.0 || est.SpanCount != 1 {
		t.Errorf("unexpected MaxGapHours/SpanCount: %+v", est)
	}
	if est.CoveredHours < 3.8 || est.CoveredHours > 4.2 {
		t.Errorf("CoveredHours = %.1f, want ~4.1", est.CoveredHours)
	}
	bandSum := est.TBRVeryLowPct + est.TBRLowPct + est.TIRPct + est.TARHighPct + est.TARVeryHighPct
	if math.Abs(bandSum-100.0) > 0.5 {
		t.Errorf("EstimatedTIR bands sum = %.1f, want ~100.0", bandSum)
	}
	if len(report.EstimatedAGPHourly) != 24 {
		t.Errorf("len(EstimatedAGPHourly) = %d, want 24", len(report.EstimatedAGPHourly))
	}
}

func TestEndoReportEstimatedTIRGapCap(t *testing.T) {
	setupTestDB(t)

	// Two fingerstick checks 12h apart (> 8h cap) must NOT be bridged
	base := time.Date(2026, 11, 29, 6, 0, 0, 0, time.UTC)
	if err := LogBGReading(base, 130.0, "fingerstick", "Manual"); err != nil {
		t.Fatalf("LogBGReading 1: %v", err)
	}
	if err := LogBGReading(base.Add(12*time.Hour), 140.0, "fingerstick", "Manual"); err != nil {
		t.Fatalf("LogBGReading 2: %v", err)
	}

	report, err := BuildEndoReport(14, "2026-11-28", "2026-11-29", 0, base.Add(13*time.Hour))
	if err != nil {
		t.Fatalf("BuildEndoReport: %v", err)
	}
	if report.EstimatedTIR != nil && report.EstimatedTIR.Available {
		t.Errorf("expected 12h gap not to be bridged, got %+v", report.EstimatedTIR)
	}
}
