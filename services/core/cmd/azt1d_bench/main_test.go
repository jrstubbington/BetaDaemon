package main

import (
	"encoding/csv"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"betadaemon/core/model/stubbington"
	"betadaemon/core/mpc"
	"betadaemon/core/solver"
	"betadaemon/pkg/dbschema"
)

func writeSyntheticAZT1DSubjectCSV(t *testing.T, path string, weightKg, basalUHr, ismTrue float64, days int, includeAIEst bool) {
	t.Helper()
	m := stubbington.NewStubbingtonModel(weightKg, 110.0, basalUHr, 360.0)
	m.EnableAutoBasal = false
	m.Params.ISM = ismTrue
	m.ApplyTuning([]float64{ismTrue, 1.0, 1.0})
	sc := solver.NewScratchBuffer(stubbington.NumStates)

	f, err := os.Create(path)
	if err != nil {
		t.Fatalf("create %s: %v", path, err)
	}
	defer f.Close()

	w := csv.NewWriter(f)
	_ = w.Write([]string{
		"EventDateTime", "CGM", "Basal", "TotalBolusInsulinDelivered", "CarbSize", "DeviceMode", "source_confidence",
	})

	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	totalSteps := days * 288
	for i := 0; i < totalSteps; i++ {
		ts := start.Add(time.Duration(i*5) * time.Minute)
		hour := float64(ts.Hour()) + float64(ts.Minute())/60.0
		m.SetWallClockHour(hour)
		m.SetBasalRate(basalUHr)

		carbs := 0.0
		bolus := 0.0
		conf := ""
		// Three clean meals per day (08:00, 13:00, 19:00) plus a day-1 ai_estimate snack.
		if ts.Minute() == 0 && (ts.Hour() == 8 || ts.Hour() == 13 || ts.Hour() == 19) {
			carbs = 50.0
			bolus = 5.0
			m.AddMeal(carbs, carbs*0.4, 12.0, 18.0, 4.0, 60.0)
			m.AddInsulin(bolus)
		} else if includeAIEst && i == 120 {
			carbs = 30.0
			bolus = 2.0
			conf = dbschema.MealSourceAIEstimate
			m.AddMeal(carbs, 10.0, 8.0, 10.0, 2.0, 65.0)
			m.AddInsulin(bolus)
		}

		for k := 0; k < 5; k++ {
			next := solver.IntegrateFast(0, m.State, 1.0, m.EquationsInto, sc)
			copy(m.State, next)
			m.AdvanceForcingClocks(1.0)
		}

		cgm := m.GetBG()
		if cgm < 40.0 {
			cgm = 40.0
		} else if cgm > 400.0 {
			cgm = 400.0
		}
		carbStr, bolusStr := "", ""
		if carbs > 0 {
			carbStr = fmt.Sprintf("%.1f", carbs)
		}
		if bolus > 0 {
			bolusStr = fmt.Sprintf("%.2f", bolus)
		}
		_ = w.Write([]string{
			ts.Format("2006-01-02 15:04:05"),
			fmt.Sprintf("%.1f", cgm),
			fmt.Sprintf("%.2f", basalUHr),
			bolusStr,
			carbStr,
			"regular",
			conf,
		})
	}
	w.Flush()
	if err := w.Error(); err != nil {
		t.Fatalf("flush %s: %v", path, err)
	}
}

func TestAZT1DIngestionAndPerPatientIsolation(t *testing.T) {
	dataDir := t.TempDir()
	tmpDBDir := t.TempDir()

	// Write demographics CSV with mixed height/sex units.
	demoPath := filepath.Join(dataDir, "demographics.csv")
	if err := os.WriteFile(demoPath, []byte(
		"subject_id,weight_kg,height_cm,sex\n"+
			"Subject 1,80.0,180.0,male\n"+
			"Subject 2,65.0,165.0,female\n",
	), 0o644); err != nil {
		t.Fatal(err)
	}
	writeSyntheticAZT1DSubjectCSV(t, filepath.Join(dataDir, "Subject 1.csv"), 80.0, 1.0, 1.0, 2, true)
	writeSyntheticAZT1DSubjectCSV(t, filepath.Join(dataDir, "Subject 2.csv"), 65.0, 0.8, 1.15, 2, false)

	sources, err := DiscoverSubjects(dataDir)
	if err != nil {
		t.Fatalf("DiscoverSubjects: %v", err)
	}
	if len(sources) != 2 {
		t.Fatalf("expected 2 subjects, got %d", len(sources))
	}
	demos, err := LoadDemographics(dataDir)
	if err != nil {
		t.Fatalf("LoadDemographics: %v", err)
	}

	db1, p1, err := OpenIsolatedSubjectDB(tmpDBDir, sources[0].SubjectID)
	if err != nil {
		t.Fatal(err)
	}
	defer db1.Close()
	db2, p2, err := OpenIsolatedSubjectDB(tmpDBDir, sources[1].SubjectID)
	if err != nil {
		t.Fatal(err)
	}
	defer db2.Close()
	if p1 == p2 {
		t.Fatalf("expected distinct isolated DB files, got same %q", p1)
	}

	d1 := demos[canonicalSubjectKey(sources[0].SubjectID)]
	d2 := demos[canonicalSubjectKey(sources[1].SubjectID)]
	s1, err := IngestSubjectToDB(db1, sources[0], &d1)
	if err != nil {
		t.Fatalf("ingest S1: %v", err)
	}
	s2, err := IngestSubjectToDB(db2, sources[1], &d2)
	if err != nil {
		t.Fatalf("ingest S2: %v", err)
	}
	if s1.BGReadings != 576 || s2.BGReadings != 576 {
		t.Fatalf("unexpected BG counts: S1=%d S2=%d", s1.BGReadings, s2.BGReadings)
	}
	if s1.AIEstMeals != 1 || s2.AIEstMeals != 0 {
		t.Fatalf("ai_estimate isolation failed: S1=%d S2=%d", s1.AIEstMeals, s2.AIEstMeals)
	}

	bc1 := ComputeEffectiveBodyComposition(db1, s1.EndTime)
	bc2 := ComputeEffectiveBodyComposition(db2, s2.EndTime)
	if math.Abs(bc1.EffectiveWeightKg-80.0) > 1e-6 || math.Abs(bc2.EffectiveWeightKg-65.0) > 1e-6 {
		t.Fatalf("weight isolation failed: bc1=%.2f bc2=%.2f", bc1.EffectiveWeightKg, bc2.EffectiveWeightKg)
	}
	if bc1.FFMSource != "boer" || bc2.FFMSource != "boer" {
		t.Fatalf("expected Boer FFM source, got %q / %q", bc1.FFMSource, bc2.FFMSource)
	}
	if bc1.VGPriorMult <= 0.75 || bc1.VGPriorMult >= 1.35 || bc1.VGPriorMult == bc2.VGPriorMult {
		t.Fatalf("unexpected VG priors: S1=%.4f S2=%.4f", bc1.VGPriorMult, bc2.VGPriorMult)
	}

	// Verify DB row isolation for ai_estimate.
	var ai1, ai2 int
	_ = db1.QueryRow(`SELECT COUNT(*) FROM meals WHERE source_confidence = 'ai_estimate'`).Scan(&ai1)
	_ = db2.QueryRow(`SELECT COUNT(*) FROM meals WHERE source_confidence = 'ai_estimate'`).Scan(&ai2)
	if ai1 != 1 || ai2 != 0 {
		t.Fatalf("SQLite meals isolation failed: ai1=%d ai2=%d", ai1, ai2)
	}
}

func TestChronologicalSplitIsolationAndCleanWindowFilter(t *testing.T) {
	dataDir := t.TempDir()
	tmpDBDir := t.TempDir()
	csvPath := filepath.Join(dataDir, "Subject 1.csv")
	writeSyntheticAZT1DSubjectCSV(t, csvPath, 80.0, 1.0, 1.0, 4, true)

	db, _, err := OpenIsolatedSubjectDB(tmpDBDir, "Subject 1")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := IngestSubjectToDB(db, SubjectSource{SubjectID: "Subject 1", FilePath: csvPath, FilterCol: -1}, nil); err != nil {
		t.Fatal(err)
	}
	steps, _, err := LoadTimelineFromDB(db)
	if err != nil {
		t.Fatal(err)
	}
	train, test, splitTime, err := SplitTimeline(steps, 0.65)
	if err != nil {
		t.Fatal(err)
	}
	maxTrain, err := parseFlexibleTime(train[len(train)-1].Timestamp)
	if err != nil {
		t.Fatal(err)
	}
	minTest, err := parseFlexibleTime(test[0].Timestamp)
	if err != nil {
		t.Fatal(err)
	}
	if !maxTrain.Before(minTest) {
		t.Fatalf("chronological split leaked: maxTrain=%s >= minTest=%s", maxTrain, minTest)
	}
	if !minTest.Equal(splitTime) {
		t.Fatalf("splitTime mismatch: %s != %s", splitTime, minTest)
	}

	trainWins := BuildCleanTrainWindows(train, 80.0)
	if len(trainWins) == 0 {
		t.Fatalf("expected non-empty clean train windows")
	}
	for i, w := range trainWins {
		for _, s := range w.Eval {
			if s.MealSourceConfidence == dbschema.MealSourceAIEstimate {
				t.Fatalf("train window %d leaked ai_estimate meal at %s", i, s.Timestamp)
			}
			ts, _ := parseFlexibleTime(s.Timestamp)
			if !ts.Before(splitTime) {
				t.Fatalf("train window %d crossed splitTime %s at %s", i, splitTime, ts)
			}
		}
	}

	holdoutWins := BuildHoldoutEventWindows(test, 80.0)
	if len(holdoutWins) == 0 {
		t.Fatalf("expected non-empty holdout event windows")
	}
	for i, w := range holdoutWins {
		ctxStart, _ := parseFlexibleTime(w.Context[0].Timestamp)
		if ctxStart.Before(splitTime) {
			t.Fatalf("holdout window %d context leaked before splitTime: %s < %s", i, ctxStart, splitTime)
		}
	}
}

func TestSmokeBenchmarkEndToEndAndReports(t *testing.T) {
	dataDir := t.TempDir()
	outDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dataDir, "demographics.csv"), []byte(
		"subject_id,weight_kg,height_cm,sex\n"+
			"Subject 1,80.0,178.0,male\n"+
			"Subject 2,70.0,168.0,female\n"+
			"Subject 3,90.0,185.0,male\n",
	), 0o644); err != nil {
		t.Fatal(err)
	}
	writeSyntheticAZT1DSubjectCSV(t, filepath.Join(dataDir, "Subject 1.csv"), 80.0, 1.0, 1.05, 4, false)
	writeSyntheticAZT1DSubjectCSV(t, filepath.Join(dataDir, "Subject 2.csv"), 70.0, 0.9, 0.95, 4, false)
	writeSyntheticAZT1DSubjectCSV(t, filepath.Join(dataDir, "Subject 3.csv"), 90.0, 1.2, 1.00, 4, false)

	results, err := RunBenchmark(BenchConfig{
		DataDir:     dataDir,
		OutDir:      outDir,
		Smoke:       true,
		SmokeN:      2,
		TrainFrac:   0.60,
		Workers:     2,
		EnableTier2: false, // keep unit test fast while exercising real Tier-1 MAP + pre-commit gate
		AutoBasal:   false,
		KeepDBs:     false,
	})
	if err != nil {
		t.Fatalf("RunBenchmark smoke: %v", err)
	}
	if len(results) != 2 {
		t.Fatalf("expected 2 smoke subjects, got %d", len(results))
	}
	for _, r := range results {
		if r.Err != "" {
			t.Fatalf("subject %s failed: %s", r.SubjectID, r.Err)
		}
		if math.IsNaN(r.ArmA.OpenLoop.RMSE) || math.IsNaN(r.ArmB.OpenLoop.RMSE) || math.IsNaN(r.ArmC.OpenLoop.RMSE) {
			t.Fatalf("subject %s produced NaN open-loop RMSE: A=%v B=%v C=%v",
				r.SubjectID, r.ArmA.OpenLoop.RMSE, r.ArmB.OpenLoop.RMSE, r.ArmC.OpenLoop.RMSE)
		}
		if math.IsNaN(r.ArmB.EnKF2h.RMSE) || math.IsNaN(r.ArmC.EnKF2h.RMSE) {
			t.Fatalf("subject %s produced NaN EnKF 2h RMSE: B=%v C=%v",
				r.SubjectID, r.ArmB.EnKF2h.RMSE, r.ArmC.EnKF2h.RMSE)
		}
	}

	csvRaw, err := os.ReadFile(filepath.Join(outDir, "leaderboard.csv"))
	if err != nil {
		t.Fatalf("read leaderboard.csv: %v", err)
	}
	csvLines := strings.Split(strings.TrimSpace(string(csvRaw)), "\n")
	if len(csvLines) != 3 { // header + 2 smoke subjects
		t.Fatalf("expected 3 CSV lines, got %d:\n%s", len(csvLines), string(csvRaw))
	}

	mdRaw, err := os.ReadFile(filepath.Join(outDir, "leaderboard.md"))
	if err != nil {
		t.Fatalf("read leaderboard.md: %v", err)
	}
	md := string(mdRaw)
	for _, want := range []string{"## Cohort Summary", "## Learned Multiplier Distribution", "## Per-Subject Leaderboard", "Subject 1", "Subject 2"} {
		if !strings.Contains(md, want) {
			t.Errorf("leaderboard.md missing section/entry %q", want)
		}
	}
}

func TestIngestSubject14HeaderVariant(t *testing.T) {
	dir := t.TempDir()
	csvPath := filepath.Join(dir, "Subject 14.csv")
	content := strings.Join([]string{
		"EventDateTime,Basal,BolusType,CarbSize,CorrectionDelivered,FoodDelivered,Readings (CGM / BGM),TotalBolusInsulinDelivered,DeviceMode",
		"2024-01-13 00:03:00,,,,,,128,,",
		"2024-01-13 00:08:00,,,,,,135,,",
		"2024-01-13 00:13:00,0.350,Standard,45.0,0.0,4.5,142,4.5,regular",
		"2024-01-13 00:18:00,0.350,,,,,150,,sleep",
	}, "\n") + "\n"
	if err := os.WriteFile(csvPath, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	db, _, err := OpenIsolatedSubjectDB(t.TempDir(), "Subject 14")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	stats, err := IngestSubjectToDB(db, SubjectSource{SubjectID: "Subject 14", FilePath: csvPath, FilterCol: -1}, nil)
	if err != nil {
		t.Fatalf("IngestSubjectToDB failed on Subject 14 header: %v", err)
	}
	if stats.BGReadings != 4 || stats.Meals != 1 || stats.Boluses != 1 {
		t.Fatalf("unexpected Subject 14 ingest counts: %+v", stats)
	}
	steps, _, err := LoadTimelineFromDB(db)
	if err == nil {
		// Short 4-row fixture (< 24 buckets) is expected to fail timeline length, not missing bg_readings.
		_ = steps
	} else if strings.Contains(err.Error(), "no bg_readings") {
		t.Fatalf("LoadTimelineFromDB still reported no bg_readings: %v", err)
	}
}

func TestComputeDay0ISMPriorScaling(t *testing.T) {
	makeTrain := func(basalUHr, bolusPerDay float64, days int) []mpc.TimeStep {
		n := days * 288
		out := make([]mpc.TimeStep, n)
		for i := range out {
			out[i].BasalRateUHr = basalUHr
			rem := bolusPerDay
			slot := i % 288
			if slot == 0 && rem > 0 {
				if rem > 39.5 {
					rem = 39.5
				}
				out[i].ActiveInsulin = rem
			} else if bolusPerDay > 39.5 && (slot == 72 || slot == 144 || slot == 216) {
				used := 39.5 * float64(slot/72)
				left := bolusPerDay - used
				if left > 0 {
					if left > 39.5 {
						left = 39.5
					}
					out[i].ActiveInsulin = left
				}
			}
		}
		return out
	}

	// Reference patient (TDI = 55 U/day) -> exact 1.00.
	pRef, tdiRef, srcRef := ComputeDay0ISMPrior(makeTrain(1.25, 25.0, 5), 1.25)
	if srcRef != "tdi" || math.Abs(tdiRef-55.0) > 1e-6 || math.Abs(pRef-1.0) > 1e-6 {
		t.Fatalf("reference TDI prior mismatch: p=%.4f tdi=%.2f src=%s", pRef, tdiRef, srcRef)
	}
	// Resistant patient (TDI ~207.7 U/day, matching Subject 1) -> ~0.42 in [0.20, 0.55].
	pRes, tdiRes, _ := ComputeDay0ISMPrior(makeTrain(2.07, 158.0, 5), 2.07)
	if math.Abs(tdiRes-207.68) > 0.5 || pRes < 0.20 || pRes > 0.55 {
		t.Fatalf("expected resistant TDI prior in [0.20, 0.55] at TDI~208, got p=%.4f tdi=%.2f", pRes, tdiRes)
	}
	// Sensitive patient (TDI ~22.6 U/day, like Subject 19) -> gentle upside scaling in (1.20, 1.40].
	pSen, _, _ := ComputeDay0ISMPrior(makeTrain(0.275, 16.0, 5), 0.275)
	if pSen <= 1.20 || pSen > 1.40 {
		t.Fatalf("expected sensitive TDI prior in (1.20, 1.40], got %.4f", pSen)
	}
	// Sparse fallback uses BaseBasal.
	pFB, _, srcFB := ComputeDay0ISMPrior(makeTrain(0.0, 0.0, 0), 2.40)
	if srcFB != "base_basal" || pFB >= 0.90 {
		t.Fatalf("expected base_basal fallback <0.90 for 2.40 U/hr, got p=%.4f src=%s", pFB, srcFB)
	}
}

func TestMeanDeliveredBasalAnchoring(t *testing.T) {
	// 1. Control-IQ-style elevated basal trace: scheduled median BaseB = 0.49,
	// elevated surges + ~0.8% zero-basal suspends yielding MeanB ≈ 0.68.
	// Using 1000 buckets: 8 at 0.0, 692 at 0.49, 300 at 1.1364 -> mean = 0.6800.
	var ciq []mpc.TimeStep
	for i := 0; i < 8; i++ {
		ciq = append(ciq, mpc.TimeStep{BasalRateUHr: 0.0})
	}
	for i := 0; i < 692; i++ {
		ciq = append(ciq, mpc.TimeStep{BasalRateUHr: 0.49})
	}
	for i := 0; i < 300; i++ {
		ciq = append(ciq, mpc.TimeStep{BasalRateUHr: 1.1364})
	}
	totalU := 0.0
	for _, s := range ciq {
		totalU += s.BasalRateUHr * (5.0 / 60.0)
	}
	wantMean := totalU / (float64(len(ciq)) * (5.0 / 60.0))
	if med := MedianPositiveBasal(ciq); math.Abs(med-0.49) > 1e-9 {
		t.Fatalf("MedianPositiveBasal(ciq) = %.4f, want 0.49", med)
	}
	if got := MeanDeliveredBasal(ciq); math.Abs(got-wantMean) > 1e-9 || math.Abs(got-0.68) > 1e-3 {
		t.Fatalf("MeanDeliveredBasal(ciq) = %.6f, want %.6f (~0.68)", got, wantMean)
	}

	// 2. Standard flat basal profile stays identical to MedianPositiveBasal.
	flat := make([]mpc.TimeStep, 288)
	for i := range flat {
		flat[i].BasalRateUHr = 1.15
	}
	if got, med := MeanDeliveredBasal(flat), MedianPositiveBasal(flat); math.Abs(got-1.15) > 1e-12 || math.Abs(got-med) > 1e-12 {
		t.Fatalf("flat profile: mean=%.15f med=%.15f, want both 1.15", got, med)
	}

	// 3. Heavy suspend trace (25% at 0.0, 75% at 1.0) equals 0.75 (does not drop zeros).
	var susp []mpc.TimeStep
	for i := 0; i < 25; i++ {
		susp = append(susp, mpc.TimeStep{BasalRateUHr: 0.0})
	}
	for i := 0; i < 75; i++ {
		susp = append(susp, mpc.TimeStep{BasalRateUHr: 1.0})
	}
	if got := MeanDeliveredBasal(susp); math.Abs(got-0.75) > 1e-9 {
		t.Fatalf("heavy suspend: MeanDeliveredBasal = %.6f, want 0.75", got)
	}

	// 4. Fallback, outlier filtering, and clamp bounds.
	if got := MeanDeliveredBasal(nil); got != 1.0 {
		t.Fatalf("nil slice: got %.4f, want 1.0", got)
	}
	if got := MeanDeliveredBasal([]mpc.TimeStep{{BasalRateUHr: 0}, {BasalRateUHr: 0}}); got != 1.0 {
		t.Fatalf("all-zero slice: got %.4f, want 1.0", got)
	}
	outliers := []mpc.TimeStep{
		{BasalRateUHr: 1.2}, {BasalRateUHr: 15.0}, {BasalRateUHr: -2.0},
		{BasalRateUHr: math.NaN()}, {BasalRateUHr: math.Inf(1)},
	}
	if got := MeanDeliveredBasal(outliers); math.Abs(got-1.2) > 1e-9 {
		t.Fatalf("outlier filtering: got %.4f, want 1.2", got)
	}
	if got := MeanDeliveredBasal([]mpc.TimeStep{{BasalRateUHr: 0.05}}); got != 0.25 {
		t.Fatalf("lower clamp: got %.4f, want 0.25", got)
	}
	if got := MeanDeliveredBasal([]mpc.TimeStep{{BasalRateUHr: 8.5}}); got != 4.0 {
		t.Fatalf("upper clamp: got %.4f, want 4.0", got)
	}
}
