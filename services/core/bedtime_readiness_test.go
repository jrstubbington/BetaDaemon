package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func makeFlatForecast(now time.Time, startBG float64, deltaPerStep float64, steps int) []ForecastPoint {
	pts := make([]ForecastPoint, 0, steps+1)
	for i := 0; i <= steps; i++ {
		bg := startBG + deltaPerStep*float64(i)
		pts = append(pts, ForecastPoint{
			Timestamp: now.Add(time.Duration(i*5) * time.Minute).UTC().Format(time.RFC3339),
			Mean:      bg,
			Low:       bg - 12.0,
			High:      bg + 12.0,
		})
	}
	return pts
}

func ptrFloat(v float64) *float64 {
	return &v
}

func containsReason(reasons []string, substr string) bool {
	for _, r := range reasons {
		if strings.Contains(r, substr) {
			return true
		}
	}
	return false
}

func TestComputeBedtimeReadinessGreen(t *testing.T) {
	cst := time.FixedZone("CST", -6*3600)
	now := time.Date(2026, 12, 7, 22, 0, 0, 0, cst).UTC()

	res := ComputeBedtimeReadiness(BedtimeReadinessInput{
		Now:                now,
		DisplayLoc:         cst,
		Mode:               "cgm",
		CurrentBG:          ptrFloat(118.0),
		LastBGSource:       "cgm",
		MinutesSinceLastBG: 3.0,
		UncertaintyPM:      12.0,
		IOB:                0.6,
		COB:                5.0,
		Trend:              "flat",
		Forecast:           makeFlatForecast(now, 118.0, -0.3, 48), // 118 -> 103.6 over 4h
	})

	if res.Status != "green" {
		t.Fatalf("status = %q, want green (headline=%q reasons=%v)", res.Status, res.Headline, res.Reasons)
	}
	if !strings.Contains(strings.ToLower(res.Headline), "safe to sleep") {
		t.Errorf("headline = %q, want 'safe to sleep'", res.Headline)
	}
	if res.SuggestedRecheckAt != "" {
		t.Errorf("suggested_recheck_at = %q, want empty for green", res.SuggestedRecheckAt)
	}
	if res.EstimatedClearAt != "" {
		t.Errorf("estimated_clear_at = %q, want empty for green", res.EstimatedClearAt)
	}
	if len(res.Reasons) == 0 {
		t.Errorf("expected non-empty reassuring reasons for green")
	}
}

func TestComputeBedtimeReadinessAmber(t *testing.T) {
	cst := time.FixedZone("CST", -6*3600)
	now := time.Date(2026, 12, 7, 22, 0, 0, 0, cst).UTC()

	cases := []struct {
		name           string
		input          BedtimeReadinessInput
		wantStatus     string
		wantReasonSub  string
		wantNonEmptyTs bool
	}{
		{
			name: "moderate IOB",
			input: BedtimeReadinessInput{
				Now:                now,
				DisplayLoc:         cst,
				Mode:               "cgm",
				CurrentBG:          ptrFloat(135.0),
				LastBGSource:       "cgm",
				MinutesSinceLastBG: 4.0,
				UncertaintyPM:      15.0,
				IOB:                3.2,
				COB:                10.0,
				Trend:              "flat",
				Forecast:           makeFlatForecast(now, 135.0, -0.5, 48),
				NextCheck: NextCheck{
					MinutesFromNow: 35,
					SuggestedTime:  now.Add(35 * time.Minute).Format(time.RFC3339),
				},
			},
			wantStatus:     "amber",
			wantReasonSub:  "IOB 3.2U",
			wantNonEmptyTs: true,
		},
		{
			name: "remaining COB",
			input: BedtimeReadinessInput{
				Now:                now,
				DisplayLoc:         cst,
				Mode:               "cgm",
				CurrentBG:          ptrFloat(140.0),
				LastBGSource:       "cgm",
				MinutesSinceLastBG: 4.0,
				UncertaintyPM:      15.0,
				IOB:                0.5,
				COB:                35.0,
				Trend:              "rising",
				Forecast:           makeFlatForecast(now, 140.0, 0.4, 48),
			},
			wantStatus:     "amber",
			wantReasonSub:  "COB 35g",
			wantNonEmptyTs: true,
		},
		{
			name: "wide EnKF uncertainty without recent fingerstick",
			input: BedtimeReadinessInput{
				Now:                now,
				DisplayLoc:         cst,
				Mode:               "fingerstick",
				CurrentBG:          ptrFloat(128.0),
				LastBGSource:       "fingerstick",
				MinutesSinceLastBG: 75.0,
				UncertaintyPM:      34.0,
				IOB:                0.8,
				COB:                0.0,
				Trend:              "flat",
				Forecast:           makeFlatForecast(now, 128.0, 0.0, 48),
			},
			wantStatus:    "amber",
			wantReasonSub: "±34 mg/dL",
		},
		{
			name: "wide EnKF uncertainty WITH recent fingerstick stays green",
			input: BedtimeReadinessInput{
				Now:                now,
				DisplayLoc:         cst,
				Mode:               "fingerstick",
				CurrentBG:          ptrFloat(128.0),
				LastBGSource:       "fingerstick",
				MinutesSinceLastBG: 10.0,
				UncertaintyPM:      34.0,
				IOB:                0.8,
				COB:                0.0,
				Trend:              "flat",
				Forecast:           makeFlatForecast(now, 128.0, 0.0, 48),
			},
			wantStatus:    "green",
			wantReasonSub: "IOB 0.8U",
		},
		{
			name: "current BG below 95",
			input: BedtimeReadinessInput{
				Now:                now,
				DisplayLoc:         cst,
				Mode:               "cgm",
				CurrentBG:          ptrFloat(88.0),
				LastBGSource:       "cgm",
				MinutesSinceLastBG: 3.0,
				UncertaintyPM:      10.0,
				IOB:                0.3,
				COB:                0.0,
				Trend:              "flat",
				Forecast:           makeFlatForecast(now, 88.0, 0.2, 48),
			},
			wantStatus:    "amber",
			wantReasonSub: "BG 88 mg/dL",
		},
		{
			name: "current BG above 220",
			input: BedtimeReadinessInput{
				Now:                now,
				DisplayLoc:         cst,
				Mode:               "cgm",
				CurrentBG:          ptrFloat(238.0),
				LastBGSource:       "cgm",
				MinutesSinceLastBG: 3.0,
				UncertaintyPM:      14.0,
				IOB:                1.5,
				COB:                0.0,
				Trend:              "flat",
				Forecast:           makeFlatForecast(now, 238.0, -0.3, 48),
			},
			wantStatus:    "amber",
			wantReasonSub: "High BG 238 mg/dL",
		},
		{
			name: "projected 4h nadir between 75 and 80",
			input: BedtimeReadinessInput{
				Now:                now,
				DisplayLoc:         cst,
				Mode:               "cgm",
				CurrentBG:          ptrFloat(105.0),
				LastBGSource:       "cgm",
				MinutesSinceLastBG: 3.0,
				UncertaintyPM:      12.0,
				IOB:                1.0,
				COB:                0.0,
				Trend:              "flat",
				Forecast:           makeFlatForecast(now, 105.0, -0.58, 48), // 105 -> 77.16
			},
			wantStatus:     "amber",
			wantReasonSub:  "4h nadir 77 mg/dL",
			wantNonEmptyTs: true,
		},
		{
			name: "high IOB flat trend on active CGM stays amber",
			input: BedtimeReadinessInput{
				Now:                now,
				DisplayLoc:         cst,
				Mode:               "cgm",
				CurrentBG:          ptrFloat(150.0),
				LastBGSource:       "cgm",
				MinutesSinceLastBG: 3.0,
				UncertaintyPM:      12.0,
				IOB:                5.5,
				COB:                20.0,
				Trend:              "flat",
				Forecast:           makeFlatForecast(now, 150.0, -0.4, 48),
			},
			wantStatus:     "amber",
			wantReasonSub:  "IOB 5.5U",
			wantNonEmptyTs: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			res := ComputeBedtimeReadiness(tc.input)
			if res.Status != tc.wantStatus {
				t.Fatalf("status = %q, want %q (headline=%q reasons=%v)", res.Status, tc.wantStatus, res.Headline, res.Reasons)
			}
			if !containsReason(res.Reasons, tc.wantReasonSub) {
				t.Errorf("reasons %v do not contain %q", res.Reasons, tc.wantReasonSub)
			}
			if tc.wantNonEmptyTs {
				if res.SuggestedRecheckAt == "" {
					t.Errorf("expected suggested_recheck_at to be populated")
				}
				if res.EstimatedClearAt == "" {
					t.Errorf("expected estimated_clear_at to be populated")
				}
			}
		})
	}
}

func TestComputeBedtimeReadinessRedExtendedBolusCGMGap(t *testing.T) {
	cst := time.FixedZone("CST", -6*3600)
	now := time.Date(2026, 12, 7, 21, 55, 0, 0, cst).UTC()
	extStart := time.Date(2026, 12, 7, 19, 55, 0, 0, cst).UTC()
	extEnd := extStart.Add(180 * time.Minute) // 10:55 PM CST
	recheck := time.Date(2026, 12, 7, 22, 17, 0, 0, cst).UTC()

	res := ComputeBedtimeReadiness(BedtimeReadinessInput{
		Now:                now,
		DisplayLoc:         cst,
		Mode:               "fingerstick",
		CurrentBG:          ptrFloat(158.0),
		LastBGSource:       "fingerstick",
		MinutesSinceLastBG: 25.0,
		UncertaintyPM:      22.0,
		IOB:                10.0,
		COB:                138.0,
		Trend:              "rising",
		Forecast:           makeFlatForecast(now, 158.0, -0.5, 48),
		NextCheck: NextCheck{
			MinutesFromNow: 22,
			SuggestedTime:  recheck.Format(time.RFC3339),
			Urgency:        "medium",
		},
		RecentBoluses: []rawBolusEvent{
			{
				ts:          extStart,
				units:       19.2,
				kind:        "extended",
				durationMin: 180,
			},
		},
	})

	if res.Status != "red" {
		t.Fatalf("status = %q, want red", res.Status)
	}
	if !strings.Contains(res.Headline, "10:55 PM") {
		t.Errorf("headline = %q, expected extended end clock 10:55 PM", res.Headline)
	}
	if !strings.Contains(res.Headline, "10:17 PM") {
		t.Errorf("headline = %q, expected recheck clock 10:17 PM", res.Headline)
	}
	if !containsReason(res.Reasons, "Extended 19.2U") {
		t.Errorf("reasons %v missing extended bolus chip", res.Reasons)
	}
	if !containsReason(res.Reasons, "IOB 10.0U") {
		t.Errorf("reasons %v missing IOB 10.0U chip", res.Reasons)
	}
	if !containsReason(res.Reasons, "COB 138g") {
		t.Errorf("reasons %v missing COB 138g chip", res.Reasons)
	}
	if !containsReason(res.Reasons, "CGM gap") {
		t.Errorf("reasons %v missing CGM gap chip", res.Reasons)
	}
	if res.SuggestedRecheckAt != recheck.Format(time.RFC3339) {
		t.Errorf("suggested_recheck_at = %q, want %q", res.SuggestedRecheckAt, recheck.Format(time.RFC3339))
	}
	clearAt, err := time.Parse(time.RFC3339, res.EstimatedClearAt)
	if err != nil {
		t.Fatalf("invalid estimated_clear_at %q: %v", res.EstimatedClearAt, err)
	}
	if clearAt.Before(extEnd) {
		t.Errorf("estimated_clear_at %v is before extended bolus end %v", clearAt, extEnd)
	}
}

func TestComputeBedtimeReadinessRedTriggers(t *testing.T) {
	cst := time.FixedZone("CST", -6*3600)
	now := time.Date(2026, 12, 7, 22, 0, 0, 0, cst).UTC()

	// Projected 2-4h nadir < 75 mg/dL
	nadirForecast := makeFlatForecast(now, 110.0, 0.0, 48)
	nadirForecast[36].Mean = 68.0 // +3h nadir < 75
	resNadir := ComputeBedtimeReadiness(BedtimeReadinessInput{
		Now:        now,
		DisplayLoc: cst,
		Mode:       "cgm",
		CurrentBG:  ptrFloat(110.0),
		IOB:        1.0,
		COB:        0.0,
		Trend:      "flat",
		Forecast:   nadirForecast,
	})
	if resNadir.Status != "red" {
		t.Errorf("projected nadir <75 status = %q, want red", resNadir.Status)
	}

	// Current BG < 75 mg/dL
	resLowNow := ComputeBedtimeReadiness(BedtimeReadinessInput{
		Now:        now,
		DisplayLoc: cst,
		Mode:       "cgm",
		CurrentBG:  ptrFloat(71.0),
		IOB:        0.5,
		COB:        0.0,
		Trend:      "flat",
		Forecast:   makeFlatForecast(now, 71.0, 0.5, 48),
	})
	if resLowNow.Status != "red" {
		t.Errorf("current BG <75 status = %q, want red", resLowNow.Status)
	}

	// High IOB (>= 5.0U) with falling trend
	resHighFalling := ComputeBedtimeReadiness(BedtimeReadinessInput{
		Now:        now,
		DisplayLoc: cst,
		Mode:       "cgm",
		CurrentBG:  ptrFloat(145.0),
		IOB:        5.4,
		COB:        10.0,
		Trend:      "falling",
		Forecast:   makeFlatForecast(now, 145.0, -1.0, 48),
	})
	if resHighFalling.Status != "red" {
		t.Errorf("high IOB + falling status = %q, want red", resHighFalling.Status)
	}

	// High IOB + high COB (>= 60g) during CGM gap (even without extended bolus)
	resCGMGapLoad := ComputeBedtimeReadiness(BedtimeReadinessInput{
		Now:        now,
		DisplayLoc: cst,
		Mode:       "fingerstick",
		CurrentBG:  ptrFloat(160.0),
		IOB:        6.0,
		COB:        75.0,
		Trend:      "flat",
		Forecast:   makeFlatForecast(now, 160.0, -0.2, 48),
	})
	if resCGMGapLoad.Status != "red" {
		t.Errorf("high IOB + high COB in CGM gap status = %q, want red", resCGMGapLoad.Status)
	}

	// No data mode
	resNoData := ComputeBedtimeReadiness(BedtimeReadinessInput{
		Now:  now,
		Mode: "no_data",
	})
	if resNoData.Status != "red" {
		t.Errorf("no_data status = %q, want red", resNoData.Status)
	}
}

func TestCurrentStateEndpointBedtimeReadiness(t *testing.T) {
	setupTestDB(t)

	cst := time.FixedZone("CST", -6*3600)
	fixedNow := time.Date(2026, 12, 7, 21, 55, 0, 0, cst).UTC()
	origNow := nowUTC
	nowUTC = func() time.Time { return fixedNow }
	t.Cleanup(func() {
		nowUTC = origNow
		invalidateLiveSnapshotCache()
	})
	invalidateLiveSnapshotCache()

	// 1. Quiet bedtime -> green
	if err := LogBGReading(fixedNow.Add(-5*time.Minute), 118.0, "cgm", "Flat"); err != nil {
		t.Fatalf("LogBGReading: %v", err)
	}
	req := httptest.NewRequest(http.MethodGet, "/api/state/current?tz_offset=360", nil)
	rec := httptest.NewRecorder()
	handleGetCurrentState(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/state/current status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var quietResp CurrentStateResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &quietResp); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if quietResp.BedtimeReadiness == nil {
		t.Fatalf("expected bedtime_readiness in /api/state/current response")
	}
	if quietResp.BedtimeReadiness.Status != "green" {
		t.Errorf("quiet status = %q, want green (headline=%q reasons=%v)",
			quietResp.BedtimeReadiness.Status, quietResp.BedtimeReadiness.Headline, quietResp.BedtimeReadiness.Reasons)
	}

	// 2. Active 19.2U extended bolus + large meal during fingerstick CGM gap -> red
	invalidateLiveSnapshotCache()
	if err := LogMealWithTime(fixedNow.Add(-15*time.Minute), "Late Dinner", 138.0, 25.0, 35.0, 10.0, 6.0, 55); err != nil {
		t.Fatalf("LogMealWithTime: %v", err)
	}
	if err := LogInsulinWithDuration(fixedNow.Add(-120*time.Minute), 19.2, "extended", 180); err != nil {
		t.Fatalf("LogInsulinWithDuration: %v", err)
	}
	if err := LogBGReading(fixedNow.Add(-10*time.Minute), 155.0, "fingerstick", "Manual"); err != nil {
		t.Fatalf("LogBGReading fingerstick: %v", err)
	}

	reqRed := httptest.NewRequest(http.MethodGet, "/api/state/current?tz_offset=360", nil)
	recRed := httptest.NewRecorder()
	handleGetCurrentState(recRed, reqRed)
	if recRed.Code != http.StatusOK {
		t.Fatalf("GET /api/state/current red status = %d, body = %s", recRed.Code, recRed.Body.String())
	}
	var redResp CurrentStateResponse
	if err := json.Unmarshal(recRed.Body.Bytes(), &redResp); err != nil {
		t.Fatalf("decode red response: %v", err)
	}
	if redResp.BedtimeReadiness == nil {
		t.Fatalf("expected bedtime_readiness in red response")
	}
	if redResp.BedtimeReadiness.Status != "red" {
		t.Errorf("extended bolus + CGM gap status = %q, want red (headline=%q reasons=%v)",
			redResp.BedtimeReadiness.Status, redResp.BedtimeReadiness.Headline, redResp.BedtimeReadiness.Reasons)
	}
	if !strings.Contains(redResp.BedtimeReadiness.Headline, "10:55 PM") {
		t.Errorf("headline = %q, expected CST extended end time 10:55 PM", redResp.BedtimeReadiness.Headline)
	}
	if redResp.BedtimeReadiness.SuggestedRecheckAt == "" || redResp.BedtimeReadiness.EstimatedClearAt == "" {
		t.Errorf("expected both suggested_recheck_at and estimated_clear_at, got recheck=%q clear=%q",
			redResp.BedtimeReadiness.SuggestedRecheckAt, redResp.BedtimeReadiness.EstimatedClearAt)
	}
}
