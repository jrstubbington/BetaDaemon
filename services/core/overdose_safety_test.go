package main

import (
	"math"
	"testing"
	"time"

	"betadaemon/core/filter"
	"betadaemon/core/model/stubbington"
	"betadaemon/core/optimizer"
)

func TestComputeClinicalDoseHardCap(t *testing.T) {
	// Incident #175: 41g carbs, BG=165, Target=110, ICR=6.5, CF=32, IOB=3.09
	ceil175, cap175, ok := computeClinicalDoseHardCap(41.0, 165.0, 110.0, 6.5, 32.0, 3.09)
	if !ok {
		t.Fatal("expected ok=true for rec_id=175")
	}
	wantCeil175 := 41.0/6.5 + (165.0-110.0)/32.0 - 3.09
	if math.Abs(ceil175-wantCeil175) > 0.01 {
		t.Errorf("rec_id=175 ceiling = %.3f, want %.3f", ceil175, wantCeil175)
	}
	if math.Abs(cap175-wantCeil175*1.25) > 0.01 {
		t.Errorf("rec_id=175 hardCap = %.3f, want %.3f", cap175, wantCeil175*1.25)
	}

	// Incident #176: 0g carbs, BG=112, Target=110 -> hard locked to 0.0U
	_, cap176, ok := computeClinicalDoseHardCap(0.0, 112.0, 110.0, 6.5, 32.0, 4.58)
	if !ok || cap176 != 0.0 {
		t.Errorf("rec_id=176 hardCap = %.3f (ok=%v), want 0.0", cap176, ok)
	}

	// 0g carbs, BG=130 (< Target+30), IOB=0 -> capped <= 1.0U
	ceil130, cap130, ok := computeClinicalDoseHardCap(0.0, 130.0, 110.0, 6.5, 32.0, 0.0)
	if !ok || cap130 > 1.0+1e-9 || math.Abs(cap130-math.Min(ceil130*1.25, 1.0)) > 1e-9 {
		t.Errorf("0g BG=130 hardCap = %.3f (ceil=%.3f, ok=%v), want <= 1.0", cap130, ceil130, ok)
	}

	// Invalid ICR/CF returns ok=false
	if _, _, ok := computeClinicalDoseHardCap(40, 150, 110, 0, 32, 0); ok {
		t.Error("expected ok=false when ICR <= 0")
	}
}

func TestClampOptimizationISM(t *testing.T) {
	params := optimizer.DefaultStubbingtonParams()
	params[0] = 1.043

	// Low swing (like rec_id=175: 0.768 vs base 1.043 -> clamped to 0.90 * 1.043 = 0.9387)
	enkfLow := filter.NewEnKF(83.9, 1.25, 180.0, 165.0, params, true)
	for _, m := range enkfLow.Models {
		m.SetOnlineISM(0.768)
	}
	physLow := enkfLow.PosteriorMeanModel().Clone().(*stubbington.StubbingtonModel)
	orig, clamped, base, didClamp := clampOptimizationISM(physLow, enkfLow)
	if !didClamp {
		t.Fatal("expected low ISM 0.768 to be clamped")
	}
	wantLow := base * optISMMinMult
	if math.Abs(orig-0.768) > 1e-3 || math.Abs(clamped-wantLow) > 1e-4 || math.Abs(physLow.Params.ISM-wantLow) > 1e-4 || math.Abs(enkfLow.MeanISM()-wantLow) > 1e-4 {
		t.Errorf("low clamp mismatch: orig=%.4f clamped=%.4f phys=%.4f enkf=%.4f want=%.4f",
			orig, clamped, physLow.Params.ISM, enkfLow.MeanISM(), wantLow)
	}

	// High swing (1.30 vs base 1.043 -> clamped to 1.15 * 1.043 = 1.1995)
	enkfHigh := filter.NewEnKF(83.9, 1.25, 180.0, 165.0, params, true)
	for _, m := range enkfHigh.Models {
		m.SetOnlineISM(1.30)
	}
	physHigh := enkfHigh.PosteriorMeanModel().Clone().(*stubbington.StubbingtonModel)
	_, clampedH, baseH, didClampH := clampOptimizationISM(physHigh, enkfHigh)
	if !didClampH {
		t.Fatal("expected high ISM 1.30 to be clamped")
	}
	wantHigh := baseH * optISMMaxMult
	if math.Abs(clampedH-wantHigh) > 1e-4 || math.Abs(physHigh.Params.ISM-wantHigh) > 1e-4 {
		t.Errorf("high clamp mismatch: clamped=%.4f phys=%.4f want=%.4f", clampedH, physHigh.Params.ISM, wantHigh)
	}

	// In-band untouched
	enkfOk := filter.NewEnKF(83.9, 1.25, 180.0, 165.0, params, true)
	for _, m := range enkfOk.Models {
		m.SetOnlineISM(1.00)
	}
	physOk := enkfOk.PosteriorMeanModel().Clone().(*stubbington.StubbingtonModel)
	if _, _, _, didClampOk := clampOptimizationISM(physOk, enkfOk); didClampOk {
		t.Error("expected in-band ISM 1.00 not to be clamped")
	}
}

func TestEvaluatePostHypoForOptimizeTimezoneAndRescueCarbs(t *testing.T) {
	setupTestDB(t)
	conn := getDB()

	// 2026-12-23T03:07:02Z is 2026-12-22 21:07 CST (not overnight) vs 2026-12-23T04:07:02Z is 22:07 CST (overnight!)
	// Under TZ=UTC, now.Local().Hour() == 4 (<6) anyway; test 2026-12-23T01:00:00Z (19:00 CST, daytime)
	// vs 2026-12-23T04:30:00Z (22:30 CST, overnight) and specifically rec_id=176 (05:07:02Z = 23:07 CST).
	now := time.Date(2026, 12, 23, 5, 7, 2, 0, time.UTC)
	nadirTS := now.Add(-26 * time.Minute).Format("2006-01-02 15:04:05")
	recentTS := now.Add(-1 * time.Minute).Format("2006-01-02 15:04:05")
	mealTS := now.Add(-20 * time.Minute).Format("2006-01-02 15:04:05")

	if _, err := conn.Exec(`INSERT INTO bg_readings (timestamp, value_mgdl, trend, source) VALUES (?, 57.0, 'Flat', 'cgm'), (?, 115.0, 'FortyFiveUp', 'cgm')`, nadirTS, recentTS); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(`INSERT INTO meals (timestamp, name, carbs_g, fat_g, protein_g, sugar_g) VALUES (?, 'Rescue Snacks', 92.0, 27.0, 11.0, 53.0)`, mealTS); err != nil {
		t.Fatal(err)
	}

	// Incident #176: 0g entered, BG=112 (<150), 26m after 57 nadir -> MUST be Held at 0U.
	gHeld := evaluatePostHypoForOptimize(now, 112.0, 0.0, "cgm", 6.5)
	if !gHeld.Active || !gHeld.Held || gHeld.DoseScale != 0 {
		t.Fatalf("expected rec_id=176 post-hypo lockout: %+v", gHeld)
	}

	// At BG=160 (>=150) at 23:07 CST (overnight) with 92g logged rescue carbs -> attenuated at 0.50 (NOT 0.65).
	gAtt := evaluatePostHypoForOptimize(now, 160.0, 0.0, "cgm", 6.5)
	if !gAtt.Active || gAtt.Held {
		t.Fatalf("expected attenuated non-held guard at BG=160: %+v", gAtt)
	}
	if math.Abs(gAtt.AttenuationFactor-0.50) > 1e-9 {
		t.Errorf("expected overnight CST factor 0.50 at 2026-12-23T05:07:02Z (23:07 CST), got %.2f", gAtt.AttenuationFactor)
	}
	if math.Abs(gAtt.RescueCarbsDeducted-15.0) > 1e-9 {
		t.Errorf("expected 15g rescue carbs deducted from 92g logged meal, got %.2f", gAtt.RescueCarbsDeducted)
	}

	// Daytime check: 2026-12-23T18:00:00Z = 12:00 CST (daytime -> 0.65).
	dayNow := time.Date(2026, 12, 23, 18, 0, 0, 0, time.UTC)
	if _, err := conn.Exec(`INSERT INTO bg_readings (timestamp, value_mgdl, trend, source) VALUES (?, 57.0, 'Flat', 'cgm'), (?, 160.0, 'Flat', 'cgm')`,
		dayNow.Add(-120*time.Minute).Format("2006-01-02 15:04:05"),
		dayNow.Add(-2*time.Minute).Format("2006-01-02 15:04:05")); err != nil {
		t.Fatal(err)
	}
	gDay := evaluatePostHypoForOptimize(dayNow, 160.0, 0.0, "cgm", 6.5)
	if math.Abs(gDay.AttenuationFactor-0.65) > 1e-9 {
		t.Errorf("expected daytime CST factor 0.65 at 12:00 CST, got %.2f", gDay.AttenuationFactor)
	}
}
