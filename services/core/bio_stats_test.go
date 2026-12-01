package main

import (
	"testing"
	"time"

	"betadaemon/core/model/stubbington"
)

func barByID(suite *BioStatSuite, id string) (BioStatBar, bool) {
	if suite == nil {
		return BioStatBar{}, false
	}
	for _, b := range suite.Stats {
		if b.ID == id {
			return b, true
		}
	}
	return BioStatBar{}, false
}

func makeForecastCurve(startBG, end30mBG, minLow, maxHigh float64) []ForecastPoint {
	pts := make([]ForecastPoint, 73)
	for i := range pts {
		mean := startBG
		if i <= 6 {
			mean = startBG + (end30mBG-startBG)*float64(i)/6.0
		} else {
			mean = end30mBG
		}
		pts[i] = ForecastPoint{
			Mean: mean,
			Low:  minLow,
			High: maxHigh,
		}
	}
	return pts
}

func TestBioStatsScenariosAndBounds(t *testing.T) {
	// 1. Calm baseline: empty gut, steady BG=115, fresh pod (10h), no heavy IOB
	mCalm := stubbington.NewStubbingtonModel(81.87, 115.0, 1.1, 360.0)
	mCalm.State[stubbington.StateSympPlasma] = 8.0
	calmSuite := ComputeBioStats(BioStatsInput{
		Now:                 time.Date(2026, 11, 29, 10, 0, 0, 0, time.Local),
		Model:               mCalm,
		Diag:                mCalm.GetDiagnostics(),
		EstimatedBG:         115.0,
		UncertaintyPM:       8.0,
		IOB:                 0.2,
		Forecast:            makeForecastCurve(115.0, 114.0, 98.0, 132.0),
		SiteAgeHours:        10.0,
		HoursSinceStimulant: 3.0,
		EGPOffset:           0.0,
		ISMRatio:            1.0,
		MeanInnovation:      1.0,
	})

	expectedIDs := []string{
		"food_coma", "cognitive_clarity", "bonk_risk",
		"sleep_sabotage", "pod_fatigue", "flux_tug_of_war",
	}
	if len(calmSuite.Stats) != len(expectedIDs) {
		t.Fatalf("expected %d bio stats, got %d", len(expectedIDs), len(calmSuite.Stats))
	}
	for _, id := range expectedIDs {
		b, ok := barByID(calmSuite, id)
		if !ok {
			t.Fatalf("missing stat bar %q", id)
		}
		if b.Score < 0 || b.Score > 100 {
			t.Errorf("%s out of range [0,100]: %d", id, b.Score)
		}
	}
	clarityCalm, _ := barByID(calmSuite, "cognitive_clarity")
	comaCalm, _ := barByID(calmSuite, "food_coma")
	chaosCalm, _ := barByID(calmSuite, "flux_tug_of_war")
	if clarityCalm.Score < 85 {
		t.Errorf("expected calm BG=115 + stimulant peak to yield high CognitiveClarity (>=85), got %d", clarityCalm.Score)
	}
	if comaCalm.Score > 20 {
		t.Errorf("expected empty gut to yield low FoodComaIndex (<=20), got %d", comaCalm.Score)
	}
	if chaosCalm.Score > 25 {
		t.Errorf("expected calm state to yield low FluxTugOfWar (<=25), got %d", chaosCalm.Score)
	}

	// 2. Heavy afternoon postprandial coma + metabolic tug-of-war + rapid drop
	mMeal := stubbington.NewStubbingtonModel(81.87, 155.0, 1.1, 30.0)
	mMeal.AddMeal(110.0, 35.0, 30.0, 25.0, 4.0, 70.0)
	mMeal.AddInsulin(8.0)
	mMeal.State[stubbington.StateTEFActive] = 22.0
	mMeal.State[stubbington.StateSympPlasma] = 1.5
	diagMeal := mMeal.GetDiagnostics()
	diagMeal.Ra = 4.2
	diagMeal.Uid = 4.0
	diagMeal.I = mMeal.DisposalIpb * 6.0

	mealSuite := ComputeBioStats(BioStatsInput{
		Now:                 time.Date(2026, 11, 29, 14, 30, 0, 0, time.Local),
		Model:               mMeal,
		Diag:                diagMeal,
		EstimatedBG:         155.0,
		UncertaintyPM:       28.0,
		IOB:                 6.2,
		Forecast:            makeForecastCurve(155.0, 95.0, 72.0, 210.0), // -2.0 mg/dL/min
		SiteAgeHours:        24.0,
		HoursSinceStimulant: 9.0,
		EGPOffset:           0.05,
		ISMRatio:            0.98,
		MeanInnovation:      3.0,
	})
	comaHeavy, _ := barByID(mealSuite, "food_coma")
	chaosHeavy, _ := barByID(mealSuite, "flux_tug_of_war")
	bonkHeavy, _ := barByID(mealSuite, "bonk_risk")
	if comaHeavy.Score < 70 {
		t.Errorf("expected heavy afternoon meal + TEF + drop to yield high FoodComaIndex (>=70), got %d", comaHeavy.Score)
	}
	if chaosHeavy.Score < 70 {
		t.Errorf("expected Ra=4.2 vs Uid=4.0 + spread=28 to yield high FluxTugOfWar (>=70), got %d", chaosHeavy.Score)
	}
	if bonkHeavy.Score < 55 {
		t.Errorf("expected 6.2U active IOB + falling BG to yield elevated BonkRisk (>=55), got %d", bonkHeavy.Score)
	}

	// 3. Hypoglycemia + depleted glycogen -> impaired clarity & high bonk risk
	mHypo := stubbington.NewStubbingtonModel(81.87, 64.0, 1.1, 300.0)
	mHypo.State[stubbington.StateGlycogen] = 200.0
	mHypo.AddInsulin(3.5)
	hypoSuite := ComputeBioStats(BioStatsInput{
		Now:                 time.Date(2026, 11, 29, 23, 0, 0, 0, time.Local),
		Model:               mHypo,
		Diag:                mHypo.GetDiagnostics(),
		EstimatedBG:         64.0,
		UncertaintyPM:       12.0,
		IOB:                 3.5,
		Forecast:            makeForecastCurve(64.0, 52.0, 48.0, 105.0),
		SiteAgeHours:        74.0, // Day 3+ pod
		HoursSinceStimulant: 12.0,
		EGPOffset:           0.55,
		ISMRatio:            0.60,
		MeanInnovation:      38.0,
	})
	clarityHypo, _ := barByID(hypoSuite, "cognitive_clarity")
	bonkHypo, _ := barByID(hypoSuite, "bonk_risk")
	podFatigued, _ := barByID(hypoSuite, "pod_fatigue")
	sleepHypo, _ := barByID(hypoSuite, "sleep_sabotage")
	if clarityHypo.Score >= 50 {
		t.Errorf("expected hypoglycemia (BG=64) to degrade CognitiveClarity (<50), got %d", clarityHypo.Score)
	}
	if bonkHypo.Score < 75 {
		t.Errorf("expected low BG + low glycogen + 3.5U IOB to yield high BonkRisk (>=75), got %d", bonkHypo.Score)
	}
	if podFatigued.Score < 70 {
		t.Errorf("expected 74h pod + ISM=0.60 + EGP=0.55 + Resid=+38 to yield high PodFatigueIndex (>=70), got %d", podFatigued.Score)
	}
	if sleepHypo.Score < 30 {
		t.Errorf("expected overnight hypo cone (48 mg/dL) to raise SleepSabotage (>=30), got %d", sleepHypo.Score)
	}
}

func makeHistoryTrajectory(now time.Time, values []float64) []ForecastPoint {
	pts := make([]ForecastPoint, len(values))
	for i, v := range values {
		ts := now.Add(-time.Duration((len(values)-1-i)*5) * time.Minute)
		pts[i] = ForecastPoint{
			Timestamp: ts.Format(time.RFC3339),
			Mean:      v,
			Low:       v - 5,
			High:      v + 5,
		}
	}
	return pts
}

func TestCognitiveClarityTrailingHangover(t *testing.T) {
	now := time.Date(2026, 12, 1, 14, 0, 0, 0, time.Local)
	mBase := stubbington.NewStubbingtonModel(81.87, 115.0, 1.1, 360.0)

	// Baseline: 3.5 hours flat at 115 mg/dL (43 x 5-min points)
	flatVals := make([]float64, 43)
	for i := range flatVals {
		flatVals[i] = 115.0
	}
	baselineSuite := ComputeBioStats(BioStatsInput{
		Now:                 now,
		Model:               mBase,
		Diag:                mBase.GetDiagnostics(),
		EstimatedBG:         115.0,
		UncertaintyPM:       8.0,
		IOB:                 0.3,
		Forecast:            makeForecastCurve(115.0, 115.0, 100.0, 130.0),
		SiteAgeHours:        12.0,
		HoursSinceStimulant: -1,
		ISMRatio:            1.0,
		HistoryTrajectory:   makeHistoryTrajectory(now, flatVals),
	})
	baselineClarity, ok := barByID(baselineSuite, "cognitive_clarity")
	if !ok {
		t.Fatalf("missing cognitive_clarity in baseline suite")
	}
	if baselineClarity.Score < 90 || baselineClarity.Status != "Sharp" {
		t.Errorf("expected flat 115 mg/dL baseline to score >=90 (Sharp), got %d (%s)", baselineClarity.Score, baselineClarity.Status)
	}

	// Recovery Hangover: 3 hours (36 steps) at 250 mg/dL followed by 30-min (6 steps) ramp down to 115 mg/dL
	recoveryVals := make([]float64, 43)
	for i := 0; i < 36; i++ {
		recoveryVals[i] = 250.0
	}
	for i := 36; i < 43; i++ {
		frac := float64(i-36) / 6.0
		recoveryVals[i] = 250.0 + (115.0-250.0)*frac
	}
	recoverySuite := ComputeBioStats(BioStatsInput{
		Now:                 now,
		Model:               mBase,
		Diag:                mBase.GetDiagnostics(),
		EstimatedBG:         115.0,
		UncertaintyPM:       8.0,
		IOB:                 0.8,
		Forecast:            makeForecastCurve(115.0, 115.0, 100.0, 130.0),
		SiteAgeHours:        12.0,
		HoursSinceStimulant: -1,
		ISMRatio:            1.0,
		HistoryTrajectory:   makeHistoryTrajectory(now, recoveryVals),
	})
	recoveryClarity, ok := barByID(recoverySuite, "cognitive_clarity")
	if !ok {
		t.Fatalf("missing cognitive_clarity in recovery suite")
	}
	if recoveryClarity.Score > baselineClarity.Score-20 {
		t.Errorf("expected trailing 3h 250 mg/dL excursion recovery to depress CognitiveClarity by >=20 pts vs baseline (%d), got %d", baselineClarity.Score, recoveryClarity.Score)
	}
	if recoveryClarity.Score >= 80 || recoveryClarity.Status == "Sharp" {
		t.Errorf("expected recovery CognitiveClarity to be <80 (not Sharp), got %d (%s)", recoveryClarity.Score, recoveryClarity.Status)
	}

	// Sustained Hyperglycemia: 3 hours at 255 mg/dL, currently at 255 mg/dL
	mHyper := stubbington.NewStubbingtonModel(81.87, 255.0, 1.1, 360.0)
	hyperVals := make([]float64, 37)
	for i := range hyperVals {
		hyperVals[i] = 255.0
	}
	hyperSuite := ComputeBioStats(BioStatsInput{
		Now:                 now,
		Model:               mHyper,
		Diag:                mHyper.GetDiagnostics(),
		EstimatedBG:         255.0,
		UncertaintyPM:       10.0,
		IOB:                 1.5,
		Forecast:            makeForecastCurve(255.0, 255.0, 235.0, 275.0),
		SiteAgeHours:        12.0,
		HoursSinceStimulant: -1,
		ISMRatio:            1.0,
		HistoryTrajectory:   makeHistoryTrajectory(now, hyperVals),
	})
	hyperClarity, ok := barByID(hyperSuite, "cognitive_clarity")
	if !ok {
		t.Fatalf("missing cognitive_clarity in hyper suite")
	}
	if hyperClarity.Score >= 60 {
		t.Errorf("expected sustained 255 mg/dL hyperglycemia to yield Foggy/Impaired CognitiveClarity (<60), got %d (%s)", hyperClarity.Score, hyperClarity.Status)
	}
}
