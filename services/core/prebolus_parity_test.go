package main

import (
	"encoding/json"
	"math"
	"net/http"
	"testing"
	"time"

	"betadaemon/core/mpc"
)

func TestPreBolusParityAcrossTicks(t *testing.T) {
	setupTestDB(t)
	invalidateOptCache()
	t.Cleanup(invalidateOptCache)

	seedChampionParamsForSyncTest(t)

	// Mid-5-minute bucket timestamp (e.g. 18:36 UTC) matching real pre-bolus execution.
	t0 := time.Date(2026, 12, 1, 18, 36, 0, 0, time.UTC)

	if err := LogBGReading(t0.Add(-1*time.Minute), 122.0, "fingerstick", "Manual"); err != nil {
		t.Fatalf("LogBGReading: %v", err)
	}

	// Capture pre-execute Log & Optimize Pure ODE reference for Imm 5.5U (pb=+20m) + 46C/18F/12P.
	preSnap, err := BuildLiveEnKFSnapshot(81.87, nil, t0)
	if err != nil {
		t.Fatalf("BuildLiveEnKFSnapshot(t0): %v", err)
	}
	plan := mpc.BolusPlan{ImmediateUnits: 5.5, PreBolusMin: 20}
	preOptCurve, _ := mpc.PredictScheduleTrajectory(
		preSnap.PosteriorModel.Clone(),
		mpc.ScheduleFromBolusPlan(plan),
		360, 46.0, 0.0, 18.0, 12.0, 0.0, 0.0,
	)
	if len(preOptCurve) < 37 {
		t.Fatalf("expected preOptCurve >= 37 points, got %d", len(preOptCurve))
	}

	// Simulate Execute & Log at t0: 5.5U rapid bolus at t0, meal scheduled at t0 + 20m.
	if err := LogInsulinWithDuration(t0, 5.5, "rapid", 0); err != nil {
		t.Fatalf("LogInsulinWithDuration: %v", err)
	}
	if err := LogMealWithTime(t0.Add(20*time.Minute), "Pre-bolus Meal", 46.0, 18.0, 12.0, 0.0, 0.0, 0); err != nil {
		t.Fatalf("LogMealWithTime: %v", err)
	}
	invalidateOptCache()

	ticks := []struct {
		name          string
		at            time.Time
		wantUpCarbs   float64
		wantNextMeal  int
		wantCobActive bool
	}{
		{"t0", t0, 46.0, 20, false},
		{"t0+3m", t0.Add(3 * time.Minute), 46.0, 17, false},
		{"t0+10m", t0.Add(10 * time.Minute), 46.0, 10, false},
		{"t0+25m", t0.Add(25 * time.Minute), 0.0, 0, true},
	}

	for _, tc := range ticks {
		state, err := ComputeCurrentStateAt(81.87, nil, tc.at)
		if err != nil {
			t.Fatalf("[%s] ComputeCurrentStateAt: %v", tc.name, err)
		}

		if math.Abs(state.UpcomingCarbsG-tc.wantUpCarbs) > 0.1 {
			t.Errorf("[%s] UpcomingCarbsG = %.1f, want %.1f", tc.name, state.UpcomingCarbsG, tc.wantUpCarbs)
		}
		if state.NextMealInMin != tc.wantNextMeal {
			t.Errorf("[%s] NextMealInMin = %d, want %d", tc.name, state.NextMealInMin, tc.wantNextMeal)
		}
		if tc.wantCobActive {
			if state.COB <= 10.0 {
				t.Errorf("[%s] expected active COB > 10g after meal time, got %.2fg", tc.name, state.COB)
			}
		} else if state.COB >= 1.0 {
			t.Errorf("[%s] expected COB < 1g prior to scheduled meal, got %.2fg", tc.name, state.COB)
		}

		if len(state.Forecast) < 37 || len(state.PureODEForecast) < 37 {
			t.Fatalf("[%s] insufficient forecast len (%d / %d)", tc.name, len(state.Forecast), len(state.PureODEForecast))
		}

		var peakMean, minMean4h, maxAbsDiff4h float64
		minMean4h = math.MaxFloat64
		for i := 0; i <= 48 && i < len(state.Forecast) && i < len(state.PureODEForecast); i++ {
			mean := state.Forecast[i].Mean
			ode := state.PureODEForecast[i]
			if mean > peakMean {
				peakMean = mean
			}
			if mean < minMean4h {
				minMean4h = mean
			}
			if d := math.Abs(mean - ode); d > maxAbsDiff4h {
				maxAbsDiff4h = d
			}
		}

		// Meal must drive a post-prandial rise rather than a phantom crash to ~60 mg/dL.
		if peakMean < 130.0 {
			t.Errorf("[%s] expected post-prandial peak >= 130 mg/dL (scheduled meal injected), got %.1f", tc.name, peakMean)
		}
		if minMean4h < 70.0 {
			t.Errorf("[%s] EnKF forecast crashed to %.1f mg/dL (<70); scheduled meal likely missing", tc.name, minMean4h)
		}
		if maxAbsDiff4h > 20.0 {
			t.Errorf("[%s] max |EnKF Mean - Pure ODE| over 4h = %.1f mg/dL (want <= 20.0)", tc.name, maxAbsDiff4h)
		}

		// Compare at fixed wall-clock T0+70m (index 14 at t0; shifted backward at t0+3m, t0+10m, t0+25m).
		elapsedSteps := int(math.Round(tc.at.Sub(t0).Minutes() / 5.0))
		idx70 := 14 - elapsedSteps
		if idx70 >= 0 && idx70 < len(state.Forecast) {
			gotMean70 := state.Forecast[idx70].Mean
			gotODE70 := state.PureODEForecast[idx70]
			ref70 := preOptCurve[14]
			if math.Abs(gotMean70-ref70) > 22.0 {
				t.Errorf("[%s] EnKF at T0+70m = %.1f vs pre-execute Optimize %.1f (diff > 22)", tc.name, gotMean70, ref70)
			}
			if math.Abs(gotODE70-ref70) > 22.0 {
				t.Errorf("[%s] Pure ODE at T0+70m = %.1f vs pre-execute Optimize %.1f (diff > 22)", tc.name, gotODE70, ref70)
			}
		}
	}

	// Verify RunOptimization also accounts for already-logged future-scheduled meals without flipping.
	t.Run("RunOptimization_accounts_for_future_meal", func(t *testing.T) {
		setupTestDB(t)
		invalidateOptCache()
		t.Cleanup(invalidateOptCache)
		seedChampionParamsForSyncTest(t)

		fixedNow := time.Date(2026, 12, 1, 18, 39, 0, 0, time.UTC)
		origNowUTC := nowUTC
		nowUTC = func() time.Time { return fixedNow }
		t.Cleanup(func() { nowUTC = origNowUTC })

		now := fixedNow
		if err := LogBGReading(now.Add(-2*time.Minute), 122.0, "fingerstick", "Manual"); err != nil {
			t.Fatalf("LogBGReading: %v", err)
		}
		if err := LogInsulinWithDuration(now.Add(-3*time.Minute), 5.5, "rapid", 0); err != nil {
			t.Fatalf("LogInsulinWithDuration: %v", err)
		}
		if err := LogMealWithTime(now.Add(17*time.Minute), "Pending Meal", 46.0, 18.0, 12.0, 0.0, 0.0, 0); err != nil {
			t.Fatalf("LogMealWithTime: %v", err)
		}

		resp, err := RunOptimization(OptimizeRequest{
			Weight:       81.87,
			ModelType:    "stubbington",
			DeliveryMode: "split_bolus",
			SimulateOnly: true,
			ManualBolus:  0,
			EnableLSTM:   false,
		})
		if err != nil {
			t.Fatalf("RunOptimization: %v", err)
		}
		if len(resp.BgCurve) <= 24 {
			t.Fatalf("unexpected BgCurve len %d", len(resp.BgCurve))
		}
		var peak, min2h float64
		min2h = math.MaxFloat64
		for i := 0; i <= 24; i++ {
			if resp.BgCurve[i] > peak {
				peak = resp.BgCurve[i]
			}
			if resp.BgCurve[i] < min2h {
				min2h = resp.BgCurve[i]
			}
		}
		// Starting BG is 122 mg/dL with 5.5U pre-bolused 20m ahead of an 18g F meal;
		// without the +17m meal BG crashes < 70, whereas with the meal 2h peak reaches ~129 mg/dL.
		if peak < 126.0 || min2h < 70.0 {
			t.Fatalf("RunOptimization missed scheduled +17m meal: peak=%.1f min2h=%.1f", peak, min2h)
		}
	})
}

func TestExecutePlanSplitDelayAndExtendedWaveFutureForecast(t *testing.T) {
	setupTestDB(t)
	invalidateOptCache()
	t.Cleanup(invalidateOptCache)
	seedChampionParamsForSyncTest(t)

	handler := enableCORS(buildAPIMux())
	now := time.Now().UTC().Truncate(time.Second)
	if err := LogBGReading(now.Add(-2*time.Minute), 185.0, "fingerstick", "Manual"); err != nil {
		t.Fatalf("LogBGReading: %v", err)
	}

	// Execute a 4D Split plan with PreBolusMin=20, Imm=4.0U, Delayed=3.0U @ DelayMin=60.
	// DelayMin is measured from t=0 (now), NOT mealTime (now+20m).
	rec := doJSONRequest(t, handler, http.MethodPost, "/api/log/execute", ExecutePlanRequest{
		Name:           "Split Pre-Bolus",
		CarbsG:         40,
		FatG:           20,
		ProteinG:       15,
		DeliveryMode:   "split_bolus",
		ImmediateUnits: 4.0,
		DelayedUnits:   3.0,
		PreBolusMin:    20,
		DelayMin:       60,
		LogbookEntry: RecommendationLogEntry{
			StartingBG:   185.0,
			ModelName:    "Stubbington-Padova",
			MealCarbsG:   40,
			MealFatG:     20,
			MealProteinG: 15,
		},
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /api/log/execute status = %d, body = %s", rec.Code, rec.Body.String())
	}

	// Inspect logged timestamps directly in SQLite.
	rows, err := getDB().Query(`SELECT timestamp FROM insulin_doses ORDER BY datetime(timestamp) ASC`)
	if err != nil {
		t.Fatalf("query insulin_doses: %v", err)
	}
	var timestamps []time.Time
	for rows.Next() {
		var tsStr string
		if scanErr := rows.Scan(&tsStr); scanErr != nil {
			rows.Close()
			t.Fatalf("scan insulin timestamp: %v", scanErr)
		}
		ts, parseErr := parseFlexibleTimestamp(tsStr)
		if parseErr != nil {
			rows.Close()
			t.Fatalf("parse insulin timestamp %q: %v", tsStr, parseErr)
		}
		timestamps = append(timestamps, ts.UTC())
	}
	rows.Close()
	if len(timestamps) != 2 {
		t.Fatalf("expected 2 logged boluses (immediate + delayed), got %d", len(timestamps))
	}
	gapMin := timestamps[1].Sub(timestamps[0]).Minutes()
	if math.Abs(gapMin-60.0) > 1.5 {
		t.Fatalf("expected delayed split bolus ~60m after immediate bolus, got %.1fm gap", gapMin)
	}

	// Verify /api/state/current surfaces UpcomingCarbsG and UpcomingBolusU and projects cleanly.
	stateRec := doJSONRequest(t, handler, http.MethodGet, "/api/state/current", nil)
	if stateRec.Code != http.StatusOK {
		t.Fatalf("GET /api/state/current status = %d, body = %s", stateRec.Code, stateRec.Body.String())
	}
	var resp CurrentStateResponse
	if err := json.Unmarshal(stateRec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode state: %v", err)
	}
	if math.Abs(resp.UpcomingCarbsG-40.0) > 0.1 {
		t.Errorf("UpcomingCarbsG = %.1f, want 40.0", resp.UpcomingCarbsG)
	}
	if math.Abs(resp.UpcomingBolusU-3.0) > 0.1 {
		t.Errorf("UpcomingBolusU = %.2f, want 3.0", resp.UpcomingBolusU)
	}

	// Verify future/in-progress extended square waves are injected into EnKF and Pure ODE forecasts.
	setupTestDB(t)
	invalidateOptCache()
	seedChampionParamsForSyncTest(t)

	evalAt := time.Date(2026, 12, 1, 19, 0, 0, 0, time.UTC)
	if err := LogBGReading(evalAt.Add(-2*time.Minute), 160.0, "fingerstick", "Manual"); err != nil {
		t.Fatalf("LogBGReading wave: %v", err)
	}
	baseState, err := ComputeCurrentStateAt(81.87, nil, evalAt)
	if err != nil {
		t.Fatalf("base ComputeCurrentStateAt: %v", err)
	}

	// Add an extended square wave starting now+10m (12U over 90m).
	if err := LogInsulinWithDuration(evalAt.Add(10*time.Minute), 12.0, "extended", 90); err != nil {
		t.Fatalf("LogInsulinWithDuration wave: %v", err)
	}
	invalidateOptCache()
	waveState, err := ComputeCurrentStateAt(81.87, nil, evalAt)
	if err != nil {
		t.Fatalf("wave ComputeCurrentStateAt: %v", err)
	}
	if math.Abs(waveState.UpcomingBolusU-12.0) > 0.1 {
		t.Errorf("wave UpcomingBolusU = %.2f, want 12.0", waveState.UpcomingBolusU)
	}
	if waveState.NextBolusInMin != 10 {
		t.Errorf("wave NextBolusInMin = %d, want 10", waveState.NextBolusInMin)
	}
	if waveState.Forecast[36].Mean >= baseState.Forecast[36].Mean-15.0 {
		t.Errorf("expected future extended wave to lower +180m EnKF forecast significantly (wave=%.1f, base=%.1f)",
			waveState.Forecast[36].Mean, baseState.Forecast[36].Mean)
	}
	if waveState.PureODEForecast[36] >= baseState.PureODEForecast[36]-15.0 {
		t.Errorf("expected future extended wave to lower +180m Pure ODE forecast significantly (wave=%.1f, base=%.1f)",
			waveState.PureODEForecast[36], baseState.PureODEForecast[36])
	}
}

func TestSpreadMealMacrosConservesMassAtTrailingEdge(t *testing.T) {
	// Meal with 293g total macro mass => mealDurationMin=14 => nominal steps=3.
	const (
		carbs   = 161.0
		fat     = 71.0
		protein = 45.0
		sugars  = 18.0
		fiber   = 16.0
		gi      = 55.0
	)

	makeHistory := func(mealIdx int) []mpc.TimeStep {
		h := make([]mpc.TimeStep, 6)
		base := time.Date(2026, 12, 8, 18, 25, 0, 0, time.UTC)
		for i := range h {
			h[i].Timestamp = base.Add(time.Duration(i*5) * time.Minute).Format(time.RFC3339)
		}
		h[mealIdx].CarbsG = carbs
		h[mealIdx].FatG = fat
		h[mealIdx].ProteinG = protein
		h[mealIdx].SugarsG = sugars
		h[mealIdx].FiberG = fiber
		h[mealIdx].GlycemicIndex = gi
		return h
	}

	assertMassConserved := func(t *testing.T, label string, spread []mpc.TimeStep) {
		t.Helper()
		var sumC, sumF, sumP, sumS, sumFib float64
		for _, s := range spread {
			sumC += s.CarbsG
			sumF += s.FatG
			sumP += s.ProteinG
			sumS += s.SugarsG
			sumFib += s.FiberG
		}
		if math.Abs(sumC-carbs) > 1e-9 || math.Abs(sumF-fat) > 1e-9 ||
			math.Abs(sumP-protein) > 1e-9 || math.Abs(sumS-sugars) > 1e-9 ||
			math.Abs(sumFib-fiber) > 1e-9 {
			t.Fatalf("[%s] macro mass not conserved: C=%.6f F=%.6f P=%.6f S=%.6f Fib=%.6f",
				label, sumC, sumF, sumP, sumS, sumFib)
		}
	}

	// Case 1: final bucket (i = len-1, availSteps = 1) gets 100% of every macro and preserves GI.
	spreadLast := spreadMealMacros(makeHistory(5))
	assertMassConserved(t, "final_bucket", spreadLast)
	if math.Abs(spreadLast[5].CarbsG-carbs) > 1e-9 || math.Abs(spreadLast[5].FatG-fat) > 1e-9 {
		t.Fatalf("final_bucket: expected full meal in bucket 5, got C=%.4f F=%.4f", spreadLast[5].CarbsG, spreadLast[5].FatG)
	}
	if math.Abs(spreadLast[5].GlycemicIndex-gi) > 1e-9 {
		t.Fatalf("final_bucket: expected GI %.1f, got %.4f", gi, spreadLast[5].GlycemicIndex)
	}

	// Case 2: second-to-last bucket (i = len-2, availSteps = 2) splits 50/50 across buckets 4 and 5.
	spreadPenult := spreadMealMacros(makeHistory(4))
	assertMassConserved(t, "penultimate_bucket", spreadPenult)
	for _, idx := range []int{4, 5} {
		if math.Abs(spreadPenult[idx].CarbsG-carbs/2.0) > 1e-9 || math.Abs(spreadPenult[idx].FatG-fat/2.0) > 1e-9 {
			t.Fatalf("penultimate_bucket idx %d: expected 50%% share (C=%.4f F=%.4f), got C=%.4f F=%.4f",
				idx, carbs/2.0, fat/2.0, spreadPenult[idx].CarbsG, spreadPenult[idx].FatG)
		}
		if math.Abs(spreadPenult[idx].GlycemicIndex-gi) > 1e-9 {
			t.Fatalf("penultimate_bucket idx %d: expected GI %.1f, got %.4f", idx, gi, spreadPenult[idx].GlycemicIndex)
		}
	}

	// Case 3: interior bucket (i = 1, availSteps = 5 >= 3) still spreads across 3 buckets (1, 2, 3).
	spreadMid := spreadMealMacros(makeHistory(1))
	assertMassConserved(t, "interior_bucket", spreadMid)
	for _, idx := range []int{1, 2, 3} {
		if math.Abs(spreadMid[idx].CarbsG-carbs/3.0) > 1e-9 || math.Abs(spreadMid[idx].FatG-fat/3.0) > 1e-9 {
			t.Fatalf("interior_bucket idx %d: expected 1/3 share (C=%.4f F=%.4f), got C=%.4f F=%.4f",
				idx, carbs/3.0, fat/3.0, spreadMid[idx].CarbsG, spreadMid[idx].FatG)
		}
		if math.Abs(spreadMid[idx].GlycemicIndex-gi) > 1e-9 {
			t.Fatalf("interior_bucket idx %d: expected GI %.1f, got %.4f", idx, gi, spreadMid[idx].GlycemicIndex)
		}
	}
	if spreadMid[4].CarbsG != 0 || spreadMid[5].CarbsG != 0 {
		t.Fatalf("interior_bucket: expected buckets 4-5 empty, got C=%.4f/%.4f", spreadMid[4].CarbsG, spreadMid[5].CarbsG)
	}
}

func TestLargeRecentMealParityWithFutureBoluses(t *testing.T) {
	setupTestDB(t)
	invalidateOptCache()
	t.Cleanup(invalidateOptCache)
	seedChampionParamsForSyncTest(t)

	evalAt := time.Date(2026, 12, 8, 18, 52, 0, 0, time.UTC)

	// Reproduce Dec 8 sequence:
	// -26m: 63 mg/dL fingerstick
	// -24m: Fruit Snacks (17g C, 0g F, 0g P, 10g Sugars, 0g Fib, GI 90)
	// -3m: 65 mg/dL fingerstick
	// -2m: Taco Bell (161g C, 71g F, 45g P, 10g Sugars, 16g Fib, GI 55)
	// +18m: 15.9U extended wave over 105m
	// +223m: 5.0U rapid follow-up bolus
	if err := LogBGReading(evalAt.Add(-26*time.Minute), 63.0, "fingerstick", "Manual"); err != nil {
		t.Fatalf("LogBGReading(-26m): %v", err)
	}
	if err := LogMealWithTime(evalAt.Add(-24*time.Minute), "Fruit Snacks", 17.0, 0.0, 0.0, 10.0, 0.0, 90); err != nil {
		t.Fatalf("LogMealWithTime(-24m): %v", err)
	}
	if err := LogBGReading(evalAt.Add(-3*time.Minute), 65.0, "fingerstick", "Manual"); err != nil {
		t.Fatalf("LogBGReading(-3m): %v", err)
	}
	if err := LogMealWithTime(evalAt.Add(-2*time.Minute), "Taco Bell", 161.0, 71.0, 45.0, 10.0, 16.0, 55); err != nil {
		t.Fatalf("LogMealWithTime(-2m): %v", err)
	}
	if err := LogInsulinWithDuration(evalAt.Add(18*time.Minute), 15.9, "extended", 105); err != nil {
		t.Fatalf("LogInsulinWithDuration(+18m wave): %v", err)
	}
	if err := LogInsulinWithDuration(evalAt.Add(223*time.Minute), 5.0, "rapid", 0); err != nil {
		t.Fatalf("LogInsulinWithDuration(+223m rapid): %v", err)
	}
	invalidateOptCache()

	stateNow, err := ComputeCurrentStateAt(81.87, nil, evalAt)
	if err != nil {
		t.Fatalf("ComputeCurrentStateAt(evalAt): %v", err)
	}
	if len(stateNow.Forecast) < 73 || len(stateNow.PureODEForecast) < 73 {
		t.Fatalf("expected >= 73 forecast steps at evalAt, got %d / %d", len(stateNow.Forecast), len(stateNow.PureODEForecast))
	}

	invalidateOptCache()
	stateLater, err := ComputeCurrentStateAt(81.87, nil, evalAt.Add(15*time.Minute))
	if err != nil {
		t.Fatalf("ComputeCurrentStateAt(evalAt+15m): %v", err)
	}
	if len(stateLater.Forecast) < 73 || len(stateLater.PureODEForecast) < 73 {
		t.Fatalf("expected >= 73 forecast steps at evalAt+15m, got %d / %d", len(stateLater.Forecast), len(stateLater.PureODEForecast))
	}

	summarize := func(fc []ForecastPoint, ode []float64) (enkfMin, enkfPeak, enkfEnd, odeMin, odePeak, odeEnd float64) {
		enkfMin, odeMin = math.MaxFloat64, math.MaxFloat64
		for i := range fc {
			m := fc[i].Mean
			if m < enkfMin {
				enkfMin = m
			}
			if m > enkfPeak {
				enkfPeak = m
			}
			enkfEnd = m
			o := ode[i]
			if o < odeMin {
				odeMin = o
			}
			if o > odePeak {
				odePeak = o
			}
			odeEnd = o
		}
		return
	}

	enkfMin, enkfPeak, enkfEnd, odeMin, odePeak, odeEnd := summarize(stateNow.Forecast, stateNow.PureODEForecast)
	laterMin, laterPeak, laterEnd, laterODEMin, laterODEPeak, laterODEEnd := summarize(stateLater.Forecast, stateLater.PureODEForecast)

	// Overlapping wall-clock comparisons: evalAt+180m (idx 36 vs 33) and evalAt+300m (idx 60 vs 57).
	diff180EnKF := math.Abs(stateNow.Forecast[36].Mean - stateLater.Forecast[33].Mean)
	diff300EnKF := math.Abs(stateNow.Forecast[60].Mean - stateLater.Forecast[57].Mean)
	diff180ODE := math.Abs(stateNow.PureODEForecast[36] - stateLater.PureODEForecast[33])
	diff300ODE := math.Abs(stateNow.PureODEForecast[60] - stateLater.PureODEForecast[57])

	t.Logf("evalAt COB=%.1fg | EnKF min/peak/end=%.1f/%.1f/%.1f | PureODE min/peak/end=%.1f/%.1f/%.1f",
		stateNow.COB, enkfMin, enkfPeak, enkfEnd, odeMin, odePeak, odeEnd)
	t.Logf("evalAt+15m COB=%.1fg | EnKF min/peak/end=%.1f/%.1f/%.1f | PureODE min/peak/end=%.1f/%.1f/%.1f",
		stateLater.COB, laterMin, laterPeak, laterEnd, laterODEMin, laterODEPeak, laterODEEnd)
	t.Logf("overlap |diff| +180m: EnKF=%.1f ODE=%.1f | +300m: EnKF=%.1f ODE=%.1f",
		diff180EnKF, diff180ODE, diff300EnKF, diff300ODE)

	if stateNow.COB < 145.0 {
		t.Errorf("COB = %.1fg, want >= 145.0g (trailing-bucket meal mass must be conserved)", stateNow.COB)
	}
	// Starting BG is ~65 mg/dL right after the -3m 65 mg/dL fingerstick; forecast must rise
	// toward ~195 mg/dL and land near ~150 mg/dL without plunging below 60 mg/dL toward the 30 mg/dL floor.
	if enkfMin < 60.0 || enkfPeak < 180.0 || enkfEnd < 130.0 {
		t.Errorf("EnKF forecast min/peak/end = %.1f/%.1f/%.1f mg/dL, want >= 60.0 / >= 180.0 / >= 130.0",
			enkfMin, enkfPeak, enkfEnd)
	}
	if odeMin < 60.0 || odePeak < 180.0 || odeEnd < 130.0 {
		t.Errorf("PureODE forecast min/peak/end = %.1f/%.1f/%.1f mg/dL, want >= 60.0 / >= 180.0 / >= 130.0",
			odeMin, odePeak, odeEnd)
	}
	if diff180EnKF > 25.0 || diff300EnKF > 25.0 {
		t.Errorf("EnKF forecast diverged from +15m rollout: +180m diff=%.1f, +300m diff=%.1f (want <= 25.0)", diff180EnKF, diff300EnKF)
	}
	if diff180ODE > 25.0 || diff300ODE > 25.0 {
		t.Errorf("PureODE forecast diverged from +15m rollout: +180m diff=%.1f, +300m diff=%.1f (want <= 25.0)", diff180ODE, diff300ODE)
	}
}
