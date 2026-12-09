package main

import (
	"encoding/json"
	"math"
	"net/http"
	"testing"
	"time"
)

func assertBucketStats(t *testing.T, label string, got ResidualBucketStats, wantN int, wantMean, wantRMSE float64, wantLow bool) {
	t.Helper()
	if got.SampleCount != wantN {
		t.Fatalf("%s: n = %d, want %d", label, got.SampleCount, wantN)
	}
	if got.LowSample != wantLow {
		t.Fatalf("%s: low_sample = %v, want %v", label, got.LowSample, wantLow)
	}
	if wantN == 0 {
		if got.MeanResidualMgDl != nil || got.RMSEMgDl != nil || got.MAEMgDl != nil {
			t.Fatalf("%s: expected nil metrics when n=0, got %+v", label, got)
		}
		return
	}
	if got.MeanResidualMgDl == nil || math.Abs(*got.MeanResidualMgDl-wantMean) > 0.15 {
		t.Fatalf("%s: mean_residual = %v, want %.1f", label, got.MeanResidualMgDl, wantMean)
	}
	if got.RMSEMgDl == nil || math.Abs(*got.RMSEMgDl-wantRMSE) > 0.15 {
		t.Fatalf("%s: rmse = %v, want %.1f", label, got.RMSEMgDl, wantRMSE)
	}
}

func TestAggregateEnKFResiduals_BucketingAndBoundaries(t *testing.T) {
	loc := time.FixedZone("UTC-6", -6*3600)
	base := time.Date(2026, 12, 5, 0, 0, 0, 0, loc).UTC() // 00:00 local = 06:00 UTC

	// Site changes:
	// - stale site change 16 days before base (only affects observations >14d later -> unattributed)
	// - active site change at base - 30h (gives 30h at base -> 24-48h; +20h -> 50h -> >48h)
	// - fresh site change at base + 24h (gives 0h..23.9h -> 0-24h)
	siteChanges := []time.Time{
		base.Add(-16 * 24 * time.Hour),
		base.Add(-30 * time.Hour),
		base.Add(24 * time.Hour),
	}

	// Boluses:
	// - 3.9U (small) at base + 1h (01:00 local) + sync duplicate +3m later (must dedup!)
	// - 4.0U (medium) at base + 7h (07:00 local)
	// - 8.0U (medium) at base + 13h (13:00 local)
	// - 8.1U (large) at base + 19h (19:00 local)
	boluses := []BolusEvent{
		{Timestamp: base.Add(1 * time.Hour), Units: 3.9},
		{Timestamp: base.Add(1*time.Hour + 3*time.Minute), Units: 3.95}, // sync dup within 5m & 0.15U
		{Timestamp: base.Add(7 * time.Hour), Units: 4.0},
		{Timestamp: base.Add(13 * time.Hour), Units: 8.0},
		{Timestamp: base.Add(19 * time.Hour), Units: 8.1},
	}

	points := []EnKFResidualPoint{
		// Pre-bolus / zero-min offset from 3.9U -> not attributed to any bolus;
		// 01:00 local -> overnight; 31h since site -> 24-48h
		{Timestamp: base.Add(1 * time.Hour), Source: "cgm", Residual: 10.0},
		// +5m from 3.9U -> small early; 01:05 local -> overnight; 31.08h -> 24-48h
		{Timestamp: base.Add(1*time.Hour + 5*time.Minute), Source: "cgm", Residual: 20.0},
		// +90m exact boundary from 3.9U -> small early; 02:30 local -> overnight; 32.5h -> 24-48h
		{Timestamp: base.Add(2*time.Hour + 30*time.Minute), Source: "cgm", Residual: -10.0},
		// +95m from 3.9U -> small mid_late; 02:35 local -> overnight; 32.58h -> 24-48h
		{Timestamp: base.Add(2*time.Hour + 35*time.Minute), Source: "fingerstick", Residual: -4.0},
		// +240m exact boundary from 3.9U -> small mid_late; 05:00 local -> overnight; 35h -> 24-48h
		{Timestamp: base.Add(5 * time.Hour), Source: "cgm", Residual: 6.0},
		// +245m from 3.9U -> unattributed to bolus; 05:05 local -> overnight; 35.08h -> 24-48h
		{Timestamp: base.Add(5*time.Hour + 5*time.Minute), Source: "cgm", Residual: 0.0},

		// +30m from 4.0U (medium early); 07:30 local -> morning; 37.5h -> 24-48h
		{Timestamp: base.Add(7*time.Hour + 30*time.Minute), Source: "cgm", Residual: 12.0},
		// +120m from 8.0U (medium mid_late); 15:00 local -> afternoon; 45h -> 24-48h
		{Timestamp: base.Add(15 * time.Hour), Source: "cgm", Residual: -12.0},

		// +60m from 8.1U (large early); 20:00 local -> evening; 50h -> >48h
		{Timestamp: base.Add(20 * time.Hour), Source: "cgm", Residual: 30.0},

		// Fresh site change at +24h: +25h = 1h site age -> 0-24h; 01:00 local -> overnight
		{Timestamp: base.Add(25 * time.Hour), Source: "fingerstick", Residual: -8.0},
		// +47h54m -> 23.9h site age -> 0-24h; 23:54 local -> evening
		{Timestamp: base.Add(47*time.Hour + 54*time.Minute), Source: "cgm", Residual: 4.0},
	}

	res := AggregateEnKFResiduals(points, boluses, siteChanges, loc, 14, base, base.Add(48*time.Hour))

	if res.TotalObservations != len(points) {
		t.Fatalf("total_observations = %d, want %d", res.TotalObservations, len(points))
	}
	if res.CGMObservations != 9 || res.FingerstickObservations != 2 {
		t.Fatalf("counts got cgm=%d fs=%d, want cgm=9 fs=2", res.CGMObservations, res.FingerstickObservations)
	}
	if res.UnattributedPodAge != 0 {
		t.Fatalf("unattributed_pod_age = %d, want 0", res.UnattributedPodAge)
	}

	// Small (<4U): early [20, -10] => n=2, mean=5.0, rmse=sqrt(250)=15.8; mid_late [-4, 6] => n=2, mean=1.0, rmse=sqrt(26)=5.1
	assertBucketStats(t, "small early", res.ByBolusSizeTiming[0].Early, 2, 5.0, 15.8, true)
	assertBucketStats(t, "small mid_late", res.ByBolusSizeTiming[0].MidLate, 2, 1.0, 5.1, true)
	// Medium (4-8U): early [12] => n=1; mid_late [-12] => n=1
	assertBucketStats(t, "medium early", res.ByBolusSizeTiming[1].Early, 1, 12.0, 12.0, true)
	assertBucketStats(t, "medium mid_late", res.ByBolusSizeTiming[1].MidLate, 1, -12.0, 12.0, true)
	// Large (>8U): early [30] => n=1; mid_late n=0 (nil)
	assertBucketStats(t, "large early", res.ByBolusSizeTiming[2].Early, 1, 30.0, 30.0, true)
	assertBucketStats(t, "large mid_late", res.ByBolusSizeTiming[2].MidLate, 0, 0, 0, true)

	// Time of day: overnight has 7 points (6 on day 1 + 1 at +25h) => low_sample=false!
	// Values: [10, 20, -10, -4, 6, 0, -8] -> sum=14, mean=2.0, sumSq=100+400+100+16+36+0+64=716 -> rmse=sqrt(716/7)=10.1
	assertBucketStats(t, "overnight", res.ByTimeOfDay[0], 7, 2.0, 10.1, false)
	assertBucketStats(t, "morning", res.ByTimeOfDay[1], 1, 12.0, 12.0, true)
	assertBucketStats(t, "afternoon", res.ByTimeOfDay[2], 1, -12.0, 12.0, true)
	assertBucketStats(t, "evening", res.ByTimeOfDay[3], 2, 17.0, 21.4, true)

	// Pod site age: 0-24h has 2 [-8, 4], 24-48h has 8, >48h has 1 [30]
	assertBucketStats(t, "site 0-24h", res.ByPodSiteAge[0], 2, -2.0, 6.3, true)
	if res.ByPodSiteAge[1].SampleCount != 8 || res.ByPodSiteAge[1].LowSample {
		t.Fatalf("site 24-48h unexpected: %+v", res.ByPodSiteAge[1])
	}
	assertBucketStats(t, "site >48h", res.ByPodSiteAge[2], 1, 30.0, 30.0, true)

	// Verify stale (>14d) / missing site change increments unattributed_pod_age.
	staleRes := AggregateEnKFResiduals(
		[]EnKFResidualPoint{{Timestamp: base, Source: "cgm", Residual: 5.0}},
		nil,
		[]time.Time{base.Add(-15 * 24 * time.Hour)},
		loc, 14, base, base.Add(24*time.Hour),
	)
	if staleRes.UnattributedPodAge != 1 || staleRes.ByPodSiteAge[2].SampleCount != 0 {
		t.Fatalf("expected stale site change to be unattributed, got %+v", staleRes)
	}
}

func TestEnKFResidualsEndpoint_EmptySparseAndPopulated(t *testing.T) {
	setupTestDB(t)
	seedChampionParamsForSyncTest(t)
	handler := enableCORS(buildAPIMux())

	// 1. Empty DB returns structured 200 JSON.
	recEmpty := doJSONRequest(t, handler, http.MethodGet, "/api/research/enkf-residuals?days=14", nil)
	if recEmpty.Code != http.StatusOK {
		t.Fatalf("empty GET /api/research/enkf-residuals status=%d body=%s", recEmpty.Code, recEmpty.Body.String())
	}
	var emptyResp EnKFResidualBreakdownResponse
	if err := json.Unmarshal(recEmpty.Body.Bytes(), &emptyResp); err != nil {
		t.Fatalf("decode empty response: %v", err)
	}
	if emptyResp.DataMode != "empty" || !emptyResp.SparseData || emptyResp.TotalObservations != 0 {
		t.Fatalf("unexpected empty response metadata: %+v", emptyResp)
	}
	if len(emptyResp.ByBolusSizeTiming) != 3 || len(emptyResp.ByTimeOfDay) != 4 || len(emptyResp.ByPodSiteAge) != 3 {
		t.Fatalf("expected canonical bucket slices even when empty")
	}
	if emptyResp.Overall.MeanResidualMgDl != nil || !emptyResp.Overall.LowSample {
		t.Fatalf("expected nil metrics and low_sample=true on empty overall, got %+v", emptyResp.Overall)
	}

	// 2. Seed fingerstick-only data including a site_leak exclusion and a fingerstick_hi reading.
	now := nowUTC().Truncate(time.Minute)
	if err := LogSiteChange(now.Add(-30*time.Hour), "Abdomen", "test"); err != nil {
		t.Fatalf("LogSiteChange: %v", err)
	}
	if err := LogInsulinWithDuration(now.Add(-6*time.Hour), 5.0, "rapid", 0); err != nil {
		t.Fatalf("LogInsulinWithDuration: %v", err)
	}
	if err := LogMealWithTime(now.Add(-5*time.Hour-45*time.Minute), "Test Lunch", 50, 10, 15, 5, 4, 55); err != nil {
		t.Fatalf("LogMealWithTime: %v", err)
	}
	// Warm-start observation (-7h), two valid out-of-sample fingersticks (-5h, -3h),
	// one excluded site_leak (-4h), and one fingerstick_hi (-2h).
	for _, pt := range []struct {
		ago time.Duration
		val float64
		src string
	}{
		{7 * time.Hour, 115.0, "fingerstick"},
		{5 * time.Hour, 148.0, "fingerstick"},
		{4 * time.Hour, 295.0, "fingerstick"},
		{3 * time.Hour, 132.0, "fingerstick"},
		{2 * time.Hour, 600.0, "fingerstick_hi"},
	} {
		if err := LogBGReading(now.Add(-pt.ago), pt.val, pt.src, "Manual"); err != nil {
			t.Fatalf("LogBGReading(%s): %v", pt.ago, err)
		}
	}
	if _, err := CreateExclusionWindow(now.Add(-4*time.Hour-10*time.Minute), now.Add(-3*time.Hour-50*time.Minute), "site_leak", "bad site"); err != nil {
		t.Fatalf("CreateExclusionWindow: %v", err)
	}

	recFS := doJSONRequest(t, handler, http.MethodGet, "/api/research/enkf-residuals?days=14", nil)
	if recFS.Code != http.StatusOK {
		t.Fatalf("fingerstick GET status=%d body=%s", recFS.Code, recFS.Body.String())
	}
	var fsResp EnKFResidualBreakdownResponse
	if err := json.Unmarshal(recFS.Body.Bytes(), &fsResp); err != nil {
		t.Fatalf("decode fingerstick response: %v", err)
	}
	if fsResp.DataMode != "fingerstick" || !fsResp.SparseData {
		t.Fatalf("expected fingerstick sparse response, got mode=%s sparse=%v", fsResp.DataMode, fsResp.SparseData)
	}
	if fsResp.TotalObservations != 2 || fsResp.FingerstickObservations != 2 || fsResp.ExcludedCount != 1 {
		t.Fatalf("expected 2 out-of-sample observations and 1 excluded, got total=%d fs=%d excl=%d",
			fsResp.TotalObservations, fsResp.FingerstickObservations, fsResp.ExcludedCount)
	}
	if fsResp.Overall.MeanResidualMgDl == nil || fsResp.Overall.RMSEMgDl == nil {
		t.Fatalf("expected populated overall stats for fingerstick observations, got %+v", fsResp.Overall)
	}
	// Medium bolus (5.0U) at -6h -> -5h reading is +60m (early), -3h reading is +180m (mid_late).
	if fsResp.ByBolusSizeTiming[1].Early.SampleCount != 1 || fsResp.ByBolusSizeTiming[1].MidLate.SampleCount != 1 {
		t.Fatalf("expected medium early=1 and mid_late=1, got early=%d mid_late=%d",
			fsResp.ByBolusSizeTiming[1].Early.SampleCount, fsResp.ByBolusSizeTiming[1].MidLate.SampleCount)
	}

	// 3. Invalid params / methods.
	recBad := doJSONRequest(t, handler, http.MethodGet, "/api/research/enkf-residuals?days=0", nil)
	if recBad.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for days=0, got %d", recBad.Code)
	}
	recPost := doJSONRequest(t, handler, http.MethodPost, "/api/research/enkf-residuals", nil)
	if recPost.Code != http.StatusMethodNotAllowed {
		t.Fatalf("expected 405 for POST, got %d", recPost.Code)
	}
}

func TestAggregateEnKFResiduals_TimeOfDayAmericaChicagoTimezone(t *testing.T) {
	origLocal := time.Local
	time.Local = time.UTC
	t.Cleanup(func() { time.Local = origLocal })
	t.Setenv("BETADAEMON_TIMEZONE", "")
	t.Setenv("TZ", "")

	// 2026-12-09 14:30 UTC == 08:30 AM America/Chicago (CST, UTC-6), which must
	// land in Morning (06:00-12:00) and never Afternoon (12:00-18:00).
	morningTS := time.Date(2026, 12, 9, 14, 30, 0, 0, time.UTC)
	windowStart := time.Date(2026, 12, 9, 0, 0, 0, 0, time.UTC)
	windowEnd := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)

	chicagoLoc, err := time.LoadLocation("America/Chicago")
	if err != nil {
		t.Fatalf("LoadLocation(America/Chicago): %v", err)
	}

	for _, tc := range []struct {
		name string
		loc  *time.Location
	}{
		{name: "nil location defaults to America/Chicago", loc: nil},
		{name: "explicit America/Chicago", loc: chicagoLoc},
	} {
		t.Run(tc.name, func(t *testing.T) {
			res := AggregateEnKFResiduals(
				[]EnKFResidualPoint{{Timestamp: morningTS, Source: "cgm", Residual: 15.0}},
				nil,
				nil,
				tc.loc,
				1,
				windowStart,
				windowEnd,
			)
			if res.ByTimeOfDay[1].Key != "morning" || res.ByTimeOfDay[1].SampleCount != 1 {
				t.Fatalf("expected Morning bucket n=1 for 14:30 UTC (08:30 CST), got %+v", res.ByTimeOfDay)
			}
			if res.ByTimeOfDay[2].Key != "afternoon" || res.ByTimeOfDay[2].SampleCount != 0 {
				t.Fatalf("expected Afternoon bucket n=0 for 14:30 UTC (08:30 CST), got %+v", res.ByTimeOfDay)
			}
		})
	}

	// Verify all four 6-hour local clock blocks in America/Chicago (CST = UTC-6):
	//   02:00 CST = 08:00 UTC Dec 9  -> Overnight
	//   08:30 CST = 14:30 UTC Dec 9  -> Morning
	//   14:30 CST = 20:30 UTC Dec 9  -> Afternoon
	//   20:00 CST = 02:00 UTC Dec 10 -> Evening
	allBlocksRes := AggregateEnKFResiduals(
		[]EnKFResidualPoint{
			{Timestamp: time.Date(2026, 12, 9, 8, 0, 0, 0, time.UTC), Source: "cgm", Residual: -5.0},
			{Timestamp: time.Date(2026, 12, 9, 14, 30, 0, 0, time.UTC), Source: "cgm", Residual: 10.0},
			{Timestamp: time.Date(2026, 12, 9, 20, 30, 0, 0, time.UTC), Source: "cgm", Residual: 20.0},
			{Timestamp: time.Date(2026, 12, 10, 2, 0, 0, 0, time.UTC), Source: "cgm", Residual: -15.0},
		},
		nil,
		nil,
		nil,
		2,
		windowStart,
		windowEnd,
	)
	for i, wantKey := range []string{"overnight", "morning", "afternoon", "evening"} {
		if allBlocksRes.ByTimeOfDay[i].Key != wantKey || allBlocksRes.ByTimeOfDay[i].SampleCount != 1 {
			t.Fatalf("bucket %d (%s): got %+v", i, wantKey, allBlocksRes.ByTimeOfDay[i])
		}
	}
}

func TestEnKFResidualsEndpoint_TimeOfDayTimezoneResolution(t *testing.T) {
	setupTestDB(t)
	seedChampionParamsForSyncTest(t)

	origLocal := time.Local
	time.Local = time.UTC
	t.Cleanup(func() { time.Local = origLocal })
	t.Setenv("BETADAEMON_TIMEZONE", "")
	t.Setenv("TZ", "")

	fixedNow := time.Date(2026, 12, 9, 16, 0, 0, 0, time.UTC)
	origNowUTC := nowUTC
	nowUTC = func() time.Time { return fixedNow }
	t.Cleanup(func() { nowUTC = origNowUTC })

	// Warm-start reading at 13:30 UTC (07:30 CST) + out-of-sample reading at 14:30 UTC (08:30 CST).
	if err := LogBGReading(time.Date(2026, 12, 9, 13, 30, 0, 0, time.UTC), 110.0, "cgm", "Flat"); err != nil {
		t.Fatalf("LogBGReading warm-start: %v", err)
	}
	if err := LogBGReading(time.Date(2026, 12, 9, 14, 30, 0, 0, time.UTC), 125.0, "cgm", "Flat"); err != nil {
		t.Fatalf("LogBGReading out-of-sample: %v", err)
	}

	handler := enableCORS(buildAPIMux())

	cases := []struct {
		name          string
		path          string
		wantMorning   int
		wantAfternoon int
	}{
		{
			name:          "default UTC host falls back to America/Chicago (08:30 CST -> Morning)",
			path:          "/api/research/enkf-residuals?days=14",
			wantMorning:   1,
			wantAfternoon: 0,
		},
		{
			name:          "explicit tz_offset=360 (UTC-6 -> Morning)",
			path:          "/api/research/enkf-residuals?days=14&tz_offset=360",
			wantMorning:   1,
			wantAfternoon: 0,
		},
		{
			name:          "explicit tz=America/Chicago (08:30 CST -> Morning)",
			path:          "/api/research/enkf-residuals?days=14&tz=America/Chicago",
			wantMorning:   1,
			wantAfternoon: 0,
		},
		{
			name:          "explicit tz=UTC (14:30 UTC -> Afternoon)",
			path:          "/api/research/enkf-residuals?days=14&tz=UTC",
			wantMorning:   0,
			wantAfternoon: 1,
		},
		{
			name:          "explicit tz_offset=0 (14:30 UTC -> Afternoon)",
			path:          "/api/research/enkf-residuals?days=14&tz_offset=0",
			wantMorning:   0,
			wantAfternoon: 1,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := doJSONRequest(t, handler, http.MethodGet, tc.path, nil)
			if rec.Code != http.StatusOK {
				t.Fatalf("GET %s status=%d body=%s", tc.path, rec.Code, rec.Body.String())
			}
			var resp EnKFResidualBreakdownResponse
			if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
				t.Fatalf("decode response: %v", err)
			}
			if resp.TotalObservations != 1 {
				t.Fatalf("TotalObservations = %d, want 1", resp.TotalObservations)
			}
			if resp.ByTimeOfDay[1].SampleCount != tc.wantMorning || resp.ByTimeOfDay[2].SampleCount != tc.wantAfternoon {
				t.Fatalf("got Morning=%d Afternoon=%d, want Morning=%d Afternoon=%d (full=%+v)",
					resp.ByTimeOfDay[1].SampleCount, resp.ByTimeOfDay[2].SampleCount,
					tc.wantMorning, tc.wantAfternoon, resp.ByTimeOfDay)
			}
		})
	}
}
