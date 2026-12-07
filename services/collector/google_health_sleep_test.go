package main

// Google Health sleep collector tests: fragmented sessions + daytime nap in
// one 24h window, stage breakdowns present/absent with duration preserved,
// idempotent re-sync through the full fetch+normalize+persist path, and the
// transport error/empty/pagination contracts. All responses come from an
// injected httptest server via the existing newGoogleHealthTestClient
// pattern — never a live provider, never credentials.

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"betadaemon/pkg/dbschema"
)

// sleepFragmentedFixture: two non-overlapping night fragments plus one
// daytime nap, all in the same 24h window. Assumed wire shape (documented
// in google_health_sleep.go): sleep.session.{startTime,endTime,externalId}.
const sleepFragmentedFixture = `{
	"dataPoints": [
		{
			"sleep": {
				"session": {
					"startTime": "2026-12-04T22:00:00-06:00",
					"endTime": "2026-12-05T01:00:00-06:00",
					"externalId": "sleep-fragment-a"
				}
			}
		},
		{
			"sleep": {
				"session": {
					"startTime": "2026-12-05T02:00:00-06:00",
					"endTime": "2026-12-05T06:30:00-06:00",
					"externalId": "sleep-fragment-b"
				}
			}
		},
		{
			"sleep": {
				"session": {
					"startTime": "2026-12-05T15:10:00-06:00",
					"endTime": "2026-12-05T15:50:00-06:00",
					"externalId": "sleep-nap-1"
				}
			}
		}
	]
}`

// TestSleepFragmentedSessionsAndNapWrittenAndResyncUnchanged covers the
// required scenario: multiple fragmented sleep sessions plus a daytime nap
// in the same 24h window are ALL written (none dropped, none merged), and a
// second sync reports every session unchanged without duplicating rows.
func TestSleepFragmentedSessionsAndNapWrittenAndResyncUnchanged(t *testing.T) {
	db := newGlookoTestDB(t)
	var gotPath, gotFilter string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotFilter = r.URL.Query().Get("filter")
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, sleepFragmentedFixture)
	}))
	defer srv.Close()

	c := newGoogleHealthTestClient(db, srv)
	since := mustGlookoTestTime(t, "2026-12-04T18:00:00Z")
	until := mustGlookoTestTime(t, "2026-12-05T22:00:00Z")

	stats, err := c.FetchAndStoreSleepSessions(since, until)
	if err != nil {
		t.Fatalf("FetchAndStoreSleepSessions returned error: %v", err)
	}

	// The request must use the sleep endpoint of the existing dataTypes
	// family, with the sleep-only 48-hour-expanded lower bound and the exact
	// original upper bound.
	if gotPath != "/users/me/dataTypes/sleep/dataPoints" {
		t.Errorf("request path = %s, want /users/me/dataTypes/sleep/dataPoints", gotPath)
	}
	wantFilter := `sleep.interval.end_time >= "2026-12-02T18:00:00Z" AND sleep.interval.end_time < "2026-12-05T22:00:00Z"`
	if gotFilter != wantFilter {
		t.Errorf("filter = %q, want %q (48h-expanded lower bound, exact upper bound)", gotFilter, wantFilter)
	}

	// First sync: all three sessions parsed and written, none dropped.
	if stats.Raw != 3 {
		t.Errorf("stats.Raw = %d, want 3", stats.Raw)
	}
	if stats.Parsed != 3 {
		t.Errorf("stats.Parsed = %d, want 3 (fragments must not be merged or dropped)", stats.Parsed)
	}
	if stats.Invalid != 0 {
		t.Errorf("stats.Invalid = %d, want 0", stats.Invalid)
	}
	if stats.Unchanged != 0 {
		t.Errorf("stats.Unchanged = %d, want 0", stats.Unchanged)
	}
	if stats.Written != 3 {
		t.Errorf("stats.Written = %d, want 3", stats.Written)
	}

	rows := snapshotSleepSessions(t, db)
	if len(rows) != 3 {
		t.Fatalf("stored row count = %d, want 3", len(rows))
	}

	// Fragment A: 2026-12-04T22:00:00-06:00 .. 2026-12-05T01:00:00-06:00
	// -> UTC 04:00Z..07:00Z, 180 elapsed minutes, nap unknown (NULL).
	a := rows[0]
	if a.StartUTC != "2026-12-05T04:00:00.000000000Z" || a.EndUTC != "2026-12-05T07:00:00.000000000Z" {
		t.Errorf("fragment A bounds = %s..%s, want canonical UTC 04:00Z..07:00Z", a.StartUTC, a.EndUTC)
	}
	if a.DurationMin != 180 {
		t.Errorf("fragment A duration_min = %v, want 180", a.DurationMin)
	}
	if a.IsNap.Valid {
		t.Errorf("fragment A is_nap = %+v, want NULL (night session, not inferable)", a.IsNap)
	}
	if !a.ExternalID.Valid || a.ExternalID.String != "sleep-fragment-a" {
		t.Errorf("fragment A external_id = %+v, want sleep-fragment-a", a.ExternalID)
	}

	// Fragment B: 08:00Z..12:30Z, 270 elapsed minutes, nap unknown.
	b := rows[1]
	if b.StartUTC != "2026-12-05T08:00:00.000000000Z" || b.EndUTC != "2026-12-05T12:30:00.000000000Z" {
		t.Errorf("fragment B bounds = %s..%s, want 08:00Z..12:30Z", b.StartUTC, b.EndUTC)
	}
	if b.DurationMin != 270 {
		t.Errorf("fragment B duration_min = %v, want 270", b.DurationMin)
	}
	if b.IsNap.Valid {
		t.Errorf("fragment B is_nap = %+v, want NULL", b.IsNap)
	}

	// Daytime nap: 21:10Z..21:50Z (15:10..15:50 CST), 40 minutes, fully
	// inside the local daytime window -> inferred is_nap = 1.
	nap := rows[2]
	if nap.StartUTC != "2026-12-05T21:10:00.000000000Z" || nap.EndUTC != "2026-12-05T21:50:00.000000000Z" {
		t.Errorf("nap bounds = %s..%s, want 21:10Z..21:50Z", nap.StartUTC, nap.EndUTC)
	}
	if nap.DurationMin != 40 {
		t.Errorf("nap duration_min = %v, want 40", nap.DurationMin)
	}
	if !nap.IsNap.Valid || nap.IsNap.Int64 != 1 {
		t.Errorf("nap is_nap = %+v, want 1 (daytime session, determinable)", nap.IsNap)
	}

	// Second sync of the same window: everything unchanged, nothing
	// duplicated, IDs and audit times stable.
	stats2, err := c.FetchAndStoreSleepSessions(since, until)
	if err != nil {
		t.Fatalf("second FetchAndStoreSleepSessions returned error: %v", err)
	}
	if stats2.Raw != 3 || stats2.Parsed != 3 || stats2.Invalid != 0 {
		t.Errorf("second sync counters = raw %d parsed %d invalid %d, want 3/3/0", stats2.Raw, stats2.Parsed, stats2.Invalid)
	}
	if stats2.Written != 0 {
		t.Errorf("second sync written = %d, want 0 (re-sync must not rewrite)", stats2.Written)
	}
	if stats2.Unchanged != 3 {
		t.Errorf("second sync unchanged = %d, want 3", stats2.Unchanged)
	}
	rows2 := snapshotSleepSessions(t, db)
	if len(rows2) != 3 {
		t.Fatalf("stored row count after re-sync = %d, want 3 (no duplicates)", len(rows2))
	}
	for i := range rows {
		if rows[i] != rows2[i] {
			t.Errorf("re-sync changed row %d:\nbefore=%+v\nafter=%+v", i, rows[i], rows2[i])
		}
	}
}

// TestSleepStageBreakdownAndDurationPreserved covers a session WITH a stage
// breakdown and a session WITHOUT stage data: duration_min (elapsed session
// interval) is preserved in both, and stage minutes are set where supplied
// and SQL NULL where absent — never invented zeros.
func TestSleepStageBreakdownAndDurationPreserved(t *testing.T) {
	db := newGlookoTestDB(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{
			"dataPoints": [
				{
					"sleep": {
						"session": {
							"startTime": "2026-12-05T22:00:00-06:00",
							"endTime": "2026-12-06T04:00:00-06:00",
							"externalId": "sleep-staged-1"
						},
						"stages": [
							{"stage": "deep", "startTime": "2026-12-05T22:00:00-06:00", "endTime": "2026-12-05T23:00:00-06:00"},
							{"stage": "light", "startTime": "2026-12-05T23:00:00-06:00", "endTime": "2026-12-06T02:00:00-06:00"},
							{"stage": "rem", "startTime": "2026-12-06T02:00:00-06:00", "endTime": "2026-12-06T03:30:00-06:00"},
							{"stage": "awake", "startTime": "2026-12-06T03:30:00-06:00", "endTime": "2026-12-06T04:00:00-06:00"}
						]
					}
				},
				{
					"sleep": {
						"session": {
							"startTime": "2026-12-06T22:30:00-06:00",
							"endTime": "2026-12-07T05:00:00-06:00",
							"externalId": "sleep-unstaged-1"
						}
					}
				}
			]
		}`)
	}))
	defer srv.Close()

	c := newGoogleHealthTestClient(db, srv)
	since := mustGlookoTestTime(t, "2026-12-06T00:00:00Z")
	until := mustGlookoTestTime(t, "2026-12-07T12:00:00Z")

	stats, err := c.FetchAndStoreSleepSessions(since, until)
	if err != nil {
		t.Fatalf("FetchAndStoreSleepSessions returned error: %v", err)
	}
	if stats.Raw != 2 || stats.Parsed != 2 || stats.Invalid != 0 || stats.Written != 2 {
		t.Errorf("stats = raw %d parsed %d invalid %d written %d, want 2/2/0/2",
			stats.Raw, stats.Parsed, stats.Invalid, stats.Written)
	}

	rows := snapshotSleepSessions(t, db)
	if len(rows) != 2 {
		t.Fatalf("stored row count = %d, want 2", len(rows))
	}

	// Staged session: 360 elapsed minutes; deep 60 / light 180 / rem 90 /
	// awake 30 (sums exactly to the elapsed interval).
	staged := rows[0]
	if staged.DurationMin != 360 {
		t.Errorf("staged duration_min = %v, want 360 (elapsed interval, preserved)", staged.DurationMin)
	}
	wantStages := map[string]struct {
		got  float64
		want float64
	}{
		"deep":  {staged.DeepMin.Float64, 60},
		"light": {staged.LightMin.Float64, 180},
		"rem":   {staged.REMMin.Float64, 90},
		"awake": {staged.AwakeMin.Float64, 30},
	}
	for name, s := range wantStages {
		switch name {
		case "deep":
			if !staged.DeepMin.Valid {
				t.Errorf("staged deep_min is NULL, want a value")
			}
		case "light":
			if !staged.LightMin.Valid {
				t.Errorf("staged light_min is NULL, want a value")
			}
		case "rem":
			if !staged.REMMin.Valid {
				t.Errorf("staged rem_min is NULL, want a value")
			}
		case "awake":
			if !staged.AwakeMin.Valid {
				t.Errorf("staged awake_min is NULL, want a value")
			}
		}
		if s.got != s.want {
			t.Errorf("staged %s_min = %v, want %v", name, s.got, s.want)
		}
	}

	// Unstaged session: 390 elapsed minutes preserved; every stage total is
	// SQL NULL (unknown), not zero.
	unstaged := rows[1]
	if unstaged.DurationMin != 390 {
		t.Errorf("unstaged duration_min = %v, want 390 (duration preserved without stage data)", unstaged.DurationMin)
	}
	if unstaged.DeepMin.Valid || unstaged.LightMin.Valid || unstaged.REMMin.Valid || unstaged.AwakeMin.Valid {
		t.Errorf("unstaged stage minutes = deep %+v light %+v rem %+v awake %+v, want all NULL",
			unstaged.DeepMin, unstaged.LightMin, unstaged.REMMin, unstaged.AwakeMin)
	}
}

// TestSleepMillisBoundsAndDurationStages proves the documented assumed-shape
// variants parse: epoch-millis session bounds (Google Fit REST spelling) and
// duration-based stage entries with the integer stage enum.
func TestSleepMillisBoundsAndDurationStages(t *testing.T) {
	db := newGlookoTestDB(t)
	start := mustGlookoTestTime(t, "2026-12-06T04:00:00Z")
	end := mustGlookoTestTime(t, "2026-12-06T10:00:00Z")
	fixture := fmt.Sprintf(`{"dataPoints": [
		{"sleep": {"session": {"startTimeMillis": %d, "endTimeMillis": %d},
			"stages": [{"stage": 5, "durationMin": "60"}, {"stage": "rem", "minutes": 90}]}}
	]}`, start.UnixMilli(), end.UnixMilli())
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, fixture)
	}))
	defer srv.Close()

	c := newGoogleHealthTestClient(db, srv)
	stats, err := c.FetchAndStoreSleepSessions(
		mustGlookoTestTime(t, "2026-12-06T00:00:00Z"),
		mustGlookoTestTime(t, "2026-12-06T12:00:00Z"))
	if err != nil {
		t.Fatalf("FetchAndStoreSleepSessions returned error: %v", err)
	}
	if stats.Raw != 1 || stats.Parsed != 1 || stats.Invalid != 0 || stats.Written != 1 {
		t.Errorf("stats = raw %d parsed %d invalid %d written %d, want 1/1/0/1",
			stats.Raw, stats.Parsed, stats.Invalid, stats.Written)
	}
	rows := snapshotSleepSessions(t, db)
	if len(rows) != 1 {
		t.Fatalf("stored row count = %d, want 1", len(rows))
	}
	if rows[0].StartUTC != dbschema.CanonicalUTC(start) || rows[0].EndUTC != dbschema.CanonicalUTC(end) {
		t.Errorf("millis bounds = %s..%s, want %s..%s",
			rows[0].StartUTC, rows[0].EndUTC, dbschema.CanonicalUTC(start), dbschema.CanonicalUTC(end))
	}
	if rows[0].DurationMin != 360 {
		t.Errorf("duration_min = %v, want 360", rows[0].DurationMin)
	}
	if !rows[0].DeepMin.Valid || rows[0].DeepMin.Float64 != 60 {
		t.Errorf("deep_min = %+v, want 60 (enum 5 -> deep)", rows[0].DeepMin)
	}
	if !rows[0].REMMin.Valid || rows[0].REMMin.Float64 != 90 {
		t.Errorf("rem_min = %+v, want 90", rows[0].REMMin)
	}
	if rows[0].LightMin.Valid || rows[0].AwakeMin.Valid {
		t.Errorf("unsupplied stages = light %+v awake %+v, want NULL/NULL", rows[0].LightMin, rows[0].AwakeMin)
	}
}

// TestSleepUnfinishedSessionDeferred proves a session whose end is after the
// frozen fetch upper bound is deferred (counted invalid), never synthesized
// or truncated.
func TestSleepUnfinishedSessionDeferred(t *testing.T) {
	db := newGlookoTestDB(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"dataPoints": [
			{"sleep": {"session": {"startTime": "2026-12-05T20:00:00Z", "endTime": "2026-12-05T23:00:00Z"}}}
		]}`)
	}))
	defer srv.Close()

	c := newGoogleHealthTestClient(db, srv)
	stats, err := c.FetchAndStoreSleepSessions(
		mustGlookoTestTime(t, "2026-12-05T18:00:00Z"),
		mustGlookoTestTime(t, "2026-12-05T22:00:00Z"))
	if err != nil {
		t.Fatalf("FetchAndStoreSleepSessions returned error: %v", err)
	}
	if stats.Raw != 1 || stats.Invalid != 1 || stats.Parsed != 0 || stats.Written != 0 {
		t.Errorf("stats = raw %d parsed %d invalid %d written %d, want 1/0/1/0 (unfinished deferred)",
			stats.Raw, stats.Parsed, stats.Invalid, stats.Written)
	}
	if rows := snapshotSleepSessions(t, db); len(rows) != 0 {
		t.Errorf("stored row count = %d, want 0 (deferred session must not be written)", len(rows))
	}
}

// TestSleepHTTPErrorPropagates mirrors the HR contract: an HTTP failure is
// an error with all-zero counters, never a successful empty result.
func TestSleepHTTPErrorPropagates(t *testing.T) {
	db := newGlookoTestDB(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		fmt.Fprint(w, `{"error": {"status": "PERMISSION_DENIED", "message": "no access"}}`)
	}))
	defer srv.Close()

	c := newGoogleHealthTestClient(db, srv)
	stats, err := c.FetchAndStoreSleepSessions(
		mustGlookoTestTime(t, "2026-12-04T16:00:00Z"),
		mustGlookoTestTime(t, "2026-12-04T16:39:00Z"))
	if err == nil {
		t.Fatal("FetchAndStoreSleepSessions returned nil error for 403")
	}
	if !strings.Contains(err.Error(), "403") {
		t.Errorf("error %q does not contain status 403", err.Error())
	}
	if !strings.Contains(err.Error(), "PERMISSION_DENIED") {
		t.Errorf("error %q does not contain response body text", err.Error())
	}
	if stats.Raw != 0 || stats.Parsed != 0 || stats.Invalid != 0 || stats.Unchanged != 0 || stats.Written != 0 {
		t.Errorf("stats on failure = %+v, want all-zero (failure is not '0 sleep sessions')", stats)
	}
}

// TestSleepEmptyResponseIsSuccess mirrors the HR contract: an empty 200
// response is a successful all-zero result.
func TestSleepEmptyResponseIsSuccess(t *testing.T) {
	db := newGlookoTestDB(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{}`)
	}))
	defer srv.Close()

	c := newGoogleHealthTestClient(db, srv)
	stats, err := c.FetchAndStoreSleepSessions(
		mustGlookoTestTime(t, "2026-12-04T16:00:00Z"),
		mustGlookoTestTime(t, "2026-12-04T16:39:00Z"))
	if err != nil {
		t.Fatalf("empty 200 {} response returned error: %v", err)
	}
	if stats.Raw != 0 || stats.Parsed != 0 || stats.Invalid != 0 || stats.Unchanged != 0 || stats.Written != 0 {
		t.Errorf("stats = %+v, want all-zero", stats)
	}
}

// TestSleepRepeatedPageTokenFails proves pagination detects a repeated page
// token and fails instead of looping forever.
func TestSleepRepeatedPageTokenFails(t *testing.T) {
	db := newGlookoTestDB(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"dataPoints": [], "nextPageToken": "tok-1"}`)
	}))
	defer srv.Close()

	c := newGoogleHealthTestClient(db, srv)
	_, err := c.FetchAndStoreSleepSessions(
		mustGlookoTestTime(t, "2026-12-04T16:00:00Z"),
		mustGlookoTestTime(t, "2026-12-04T16:39:00Z"))
	if err == nil {
		t.Fatal("repeated page token returned nil error, want pagination failure")
	}
	if !strings.Contains(err.Error(), "repeated page token") {
		t.Errorf("error %q does not mention the repeated page token", err.Error())
	}
}

// TestSleepQueryWindowExpansion proves the sleep-only 48-hour lower-bound
// expansion retains the upper bound exactly.
func TestSleepQueryWindowExpansion(t *testing.T) {
	window := TimeRange{
		Start: mustGlookoTestTime(t, "2026-12-05T06:00:00Z"),
		End:   mustGlookoTestTime(t, "2026-12-05T16:39:00Z"),
	}
	expanded := sleepQueryWindow(window)
	if want := window.Start.Add(-48 * time.Hour); !expanded.Start.Equal(want) {
		t.Errorf("expanded start = %s, want %s", expanded.Start.Format(time.RFC3339), want.Format(time.RFC3339))
	}
	if !expanded.End.Equal(window.End) {
		t.Errorf("expanded end = %s, want %s (upper bound retained exactly)",
			expanded.End.Format(time.RFC3339), window.End.Format(time.RFC3339))
	}
}

func TestGoogleHealthSleepGateDefaultOn(t *testing.T) {
	t.Setenv("GOOGLE_HEALTH_SLEEP", "")
	if err := os.Unsetenv("GOOGLE_HEALTH_SLEEP"); err != nil {
		t.Fatal(err)
	}
	if !googleHealthSleepEnabled() {
		t.Fatal("unset GOOGLE_HEALTH_SLEEP must enable collection by default")
	}
	for _, value := range []string{"", "1", "true", "false", "anything"} {
		t.Setenv("GOOGLE_HEALTH_SLEEP", value)
		if !googleHealthSleepEnabled() {
			t.Errorf("GOOGLE_HEALTH_SLEEP=%q disabled collection; only 0 should disable it", value)
		}
	}
	for _, value := range []string{"0", " 0 "} {
		t.Setenv("GOOGLE_HEALTH_SLEEP", value)
		if googleHealthSleepEnabled() {
			t.Errorf("GOOGLE_HEALTH_SLEEP=%q must disable collection", value)
		}
	}
}

func TestSleepDisabledGateSkipsAllCollectionEntrypoints(t *testing.T) {
	t.Setenv("GOOGLE_HEALTH_SLEEP", "0")
	buf := captureGoogleTestLogs(t)
	requests := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		fmt.Fprint(w, `{}`)
	}))
	defer srv.Close()
	c := newGoogleHealthTestClient(newGlookoTestDB(t), srv)
	window := TimeRange{Start: time.Now().Add(-time.Hour), End: time.Now()}
	if c.sleepCollectionEnabled() {
		t.Fatal("disabled gate must suppress bootstrap/manual branch")
	}
	pollSleepWindowFetch(c, window)
	if err := c.BackfillSleepSessions(7); err != nil {
		t.Fatal(err)
	}
	if stats, err := c.FetchAndStoreSleepSessions(window.Start, window.End); err != nil || stats != (FetchStats{}) {
		t.Fatal("disabled ingestion must be a no-op")
	}
	if _, _, err := c.FetchSleepSessions(window.Start, window.End); err != nil {
		t.Fatal(err)
	}
	if requests != 0 || buf.Len() != 0 {
		t.Fatal("disabled collection attempted a request or emitted an ingestion summary")
	}
}

func TestSleepMissingScopeSkipsNetworkButActivityStillWorks(t *testing.T) {
	t.Setenv("GOOGLE_HEALTH_SLEEP", "1")
	buf := captureGoogleTestLogs(t)
	requests := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		if strings.Contains(r.URL.Path, "/sleep/") {
			t.Error("missing scope must suppress sleep API requests")
		}
		fmt.Fprint(w, `{}`)
	}))
	defer srv.Close()
	c := newGoogleHealthTestClient(newGlookoTestDB(t), srv)
	c.sleepScopeGranted = false
	window := TimeRange{Start: time.Now().Add(-time.Hour), End: time.Now()}
	for i := 0; i < 3; i++ {
		pollSleepWindowFetch(c, window)
		if err := c.BackfillSleepSessions(7); !errors.Is(err, errGoogleSleepScopeNotGranted) {
			t.Fatal("backfill must explicitly report missing permission")
		}
		if _, err := c.FetchAndStoreSleepSessions(window.Start, window.End); !errors.Is(err, errGoogleSleepScopeNotGranted) {
			t.Fatal("direct ingestion must enforce granted sleep permission")
		}
		if _, _, err := c.FetchSleepSessions(window.Start, window.End); !errors.Is(err, errGoogleSleepScopeNotGranted) {
			t.Fatal("raw fetch must enforce granted sleep permission")
		}
	}
	if requests != 0 || buf.Len() != 0 {
		t.Fatal("permission skips must not spam fetches or fake empty-success summaries")
	}
	if _, err := c.FetchAndStoreSteps(window.Start, window.End); err != nil || requests != 1 {
		t.Fatal("missing sleep scope must not suppress the activity stream")
	}
}

// Synthetic fixture constructed from the public v4 discovery schemas fetched
// 2026-12-05, NOT a recorded user response. Tests the primary interval/type/name
// contract, overlapping auxiliary segments, official nap metadata, and paging.
func TestSleepDiscoveryShapePaginationAndResync(t *testing.T) {
	t.Setenv("GOOGLE_HEALTH_SLEEP", "")
	conn := newGlookoTestDB(t)
	requests := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		q := r.URL.Query()
		if r.URL.Path != "/users/me/dataTypes/sleep/dataPoints" || q.Get("pageSize") != "25" || q.Has("dataSourceFamily") {
			t.Error("request does not match discovery-confirmed sleep list contract")
		}
		wantFilter := `sleep.interval.end_time >= "2026-12-02T18:00:00Z" AND sleep.interval.end_time < "2026-12-06T22:00:00Z"`
		if q.Get("filter") != wantFilter {
			t.Errorf("filter = %q, want %q", q.Get("filter"), wantFilter)
		}
		w.Header().Set("Content-Type", "application/json")
		switch q.Get("pageToken") {
		case "":
			fmt.Fprint(w, `{"dataPoints":[{
				"name":"users/me/dataTypes/sleep/dataPoints/discovery-night",
				"sleep":{
					"interval":{"startTime":"2026-12-05T04:00:00Z","endTime":"2026-12-05T10:00:00Z","startUtcOffset":"-21600s","endUtcOffset":"-21600s"},
					"session":{"startTime":"2026-12-05T01:00:00Z","endTime":"2026-12-05T02:00:00Z"},
					"metadata":{"externalId":"source-local-id","processed":true,"nap":false},
					"stages":[
						{"type":"DEEP","stage":"awake","startTime":"2026-12-05T04:00:00Z","endTime":"2026-12-05T05:00:00Z"},
						{"type":"LIGHT","startTime":"2026-12-05T05:00:00Z","endTime":"2026-12-05T08:00:00Z"},
						{"type":"REM","startTime":"2026-12-05T08:00:00Z","endTime":"2026-12-05T09:30:00Z"},
						{"type":"AWAKE","startTime":"2026-12-05T09:30:00Z","endTime":"2026-12-05T09:50:00Z"},
						{"type":"RESTLESS","startTime":"2026-12-05T09:50:00Z","endTime":"2026-12-05T10:00:00Z"}
					],
					"shortAwakenings":[{"type":"AWAKE","startTime":"2026-12-05T04:30:00Z","endTime":"2026-12-05T04:31:00Z"}],
					"outOfBedSegments":[{"startTime":"2026-12-05T09:31:00Z","endTime":"2026-12-05T09:35:00Z"}]
				}
			}],"nextPageToken":"page-2"}`)
		case "page-2":
			fmt.Fprint(w, `{"dataPoints":[],"nextPageToken":"page-3"}`)
		case "page-3":
			fmt.Fprint(w, `{"dataPoints":[{"name":"users/me/dataTypes/sleep/dataPoints/discovery-nap","sleep":{
				"interval":{"startTime":"2026-12-06T15:00:00Z","endTime":"2026-12-06T15:30:00Z"},
				"metadata":{"nap":true}
			}}]}`)
		default:
			t.Error("unexpected page token")
		}
	}))
	defer srv.Close()
	c := newGoogleHealthTestClient(conn, srv)
	since := mustGlookoTestTime(t, "2026-12-04T18:00:00Z")
	until := mustGlookoTestTime(t, "2026-12-06T22:00:00Z")
	for pass := 0; pass < 2; pass++ {
		stats, err := c.FetchAndStoreSleepSessions(since, until)
		if err != nil {
			t.Fatal(err)
		}
		want := FetchStats{Raw: 2, Parsed: 2, Written: 2}
		if pass == 1 {
			want.Written, want.Unchanged = 0, 2
		}
		if stats != want {
			t.Fatalf("pass %d stats = %+v, want %+v", pass, stats, want)
		}
	}
	if requests != 6 {
		t.Fatalf("requests = %d, want 6 including empty intermediate pages", requests)
	}
	rows := snapshotSleepSessions(t, conn)
	if len(rows) != 2 {
		t.Fatalf("stored rows = %d, want 2", len(rows))
	}
	night, nap := rows[0], rows[1]
	if night.DurationMin != 360 || night.DeepMin.Float64 != 60 || night.LightMin.Float64 != 180 || night.REMMin.Float64 != 90 || night.AwakeMin.Float64 != 30 {
		t.Errorf("incorrect discovery-shape stage totals: %+v", night)
	}
	if !night.DeepMin.Valid || !night.LightMin.Valid || !night.REMMin.Valid || !night.AwakeMin.Valid {
		t.Error("discovery-shape stages were not parsed")
	}
	if night.ExternalID.String != "users/me/dataTypes/sleep/dataPoints/discovery-night" || !night.IsNap.Valid || night.IsNap.Int64 != 0 {
		t.Error("resource identity or explicit nap=false was lost")
	}
	if nap.DurationMin != 30 || !nap.IsNap.Valid || nap.IsNap.Int64 != 1 {
		t.Error("official nap metadata must take precedence over time-of-day inference")
	}
}

func TestSleepMalformedPrimaryIntervalCannotUseLegacyFallback(t *testing.T) {
	raw := json.RawMessage(`{"sleep":{
		"interval":{"startTime":"invalid","endTime":"2026-12-05T10:00:00Z"},
		"session":{"startTime":"2026-12-05T04:00:00Z","endTime":"2026-12-05T10:00:00Z"}
	}}`)
	if _, err := normalizeGoogleHealthSleepSession(raw); err == nil {
		t.Fatal("malformed primary bounds were hidden by legacy fields")
	}
}

func TestSleepCompletedAttemptLogsExactlyOneSummary(t *testing.T) {
	t.Setenv("GOOGLE_HEALTH_SLEEP", "1")
	for _, status := range []int{http.StatusOK, http.StatusForbidden} {
		t.Run(fmt.Sprint(status), func(t *testing.T) {
			buf := captureGoogleTestLogs(t)
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(status)
				fmt.Fprint(w, `{}`)
			}))
			defer srv.Close()
			c := newGoogleHealthTestClient(newGlookoTestDB(t), srv)
			_, err := c.FetchAndStoreSleepSessions(time.Now().Add(-time.Hour), time.Now())
			if (err != nil) != (status != http.StatusOK) {
				t.Fatal("HTTP result was incorrectly classified")
			}
			if strings.Count(buf.String(), "raw=0 parsed=0 invalid=0 unchanged=0 written=0") != 1 {
				t.Fatal("completed attempt must emit exactly one ingestion summary")
			}
			outcome := "outcome=ok"
			if status != http.StatusOK {
				outcome = "outcome=error"
			}
			if !strings.Contains(buf.String(), outcome) {
				t.Fatal("summary must distinguish empty success from failure")
			}
		})
	}
}
