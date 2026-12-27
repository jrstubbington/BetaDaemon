package main

import (
	"database/sql"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"golang.org/x/time/rate"
)

func TestDayChunksIncludesTodayPartial(t *testing.T) {
	loc, err := chicagoLocation()
	if err != nil {
		t.Fatal(err)
	}

	// 2026-12-04T16:39:00Z == 2026-12-04T10:39:00 CST (UTC-6).
	now := mustGlookoTestTime(t, "2026-12-04T16:39:00Z")
	days := 7

	chunks := dayChunks(now, days, loc)
	if len(chunks) != 7 {
		t.Fatalf("len(chunks) = %d, want 7", len(chunks))
	}

	first := chunks[0]
	wantFirstStart := mustGlookoTestTime(t, "2026-11-28T06:00:00Z")
	if !first.Start.Equal(wantFirstStart) {
		t.Errorf("first chunk start = %s, want %s (Nov 28 00:00 CST)",
			first.Start.Format(time.RFC3339), wantFirstStart.Format(time.RFC3339))
	}

	last := chunks[len(chunks)-1]
	wantLastStart := mustGlookoTestTime(t, "2026-12-04T06:00:00Z")
	if !last.Start.Equal(wantLastStart) {
		t.Errorf("last chunk start = %s, want %s (Dec 4 00:00 CST)",
			last.Start.Format(time.RFC3339), wantLastStart.Format(time.RFC3339))
	}
	if !last.End.Equal(now) {
		t.Errorf("last chunk end = %s, want %s (now)",
			last.End.Format(time.RFC3339), now.Format(time.RFC3339))
	}

	// The walk interval 16:07–16:39Z must be fully contained in the last chunk.
	walkStart := mustGlookoTestTime(t, "2026-12-04T16:07:00Z")
	walkEnd := mustGlookoTestTime(t, "2026-12-04T16:39:00Z")
	if !last.Start.Before(walkStart) || walkEnd.After(last.End) {
		t.Errorf("walk interval %s..%s not fully contained in last chunk %s..%s",
			walkStart.Format(time.RFC3339), walkEnd.Format(time.RFC3339),
			last.Start.Format(time.RFC3339), last.End.Format(time.RFC3339))
	}

	// The final chunk must be labeled day 7/7 with today's date: 2026-12-04.
	gotDay := last.Start.In(loc)
	wantDay := time.Date(2026, time.December, 4, 0, 0, 0, 0, loc)
	if gotDay.Format("2006-01-02") != wantDay.Format("2006-01-02") {
		t.Errorf("day 7/7 date = %s, want %s",
			gotDay.Format("2006-01-02"), wantDay.Format("2006-01-02"))
	}
}

func TestDayChunksDST(t *testing.T) {
	loc, err := chicagoLocation()
	if err != nil {
		t.Fatal(err)
	}

	// Interior full-day chunks are required to observe 23h/25h durations, so
	// anchor "now" on the day *after* the transition and use days=3.
	t.Run("spring forward 2026-03-08", func(t *testing.T) {
		now := mustGlookoTestTime(t, "2026-03-09T18:39:00Z") // 13:39 CDT
		chunks := dayChunks(now, 3, loc)
		if len(chunks) != 3 {
			t.Fatalf("len(chunks) = %d, want 3", len(chunks))
		}
		for _, c := range chunks {
			lc := c.Start.In(loc)
			if lc.Hour() != 0 || lc.Minute() != 0 || lc.Second() != 0 {
				t.Errorf("chunk start %s not local midnight (hour=%d min=%d)",
					lc.Format(time.RFC3339), lc.Hour(), lc.Minute())
			}
		}
		// The transition day 2026-03-08 spans 23h under AddDate (not fixed 24h).
		transitionStart := mustGlookoTestTime(t, "2026-03-08T06:00:00Z") // 00:00 CST
		var found bool
		for _, c := range chunks {
			if c.Start.Equal(transitionStart) {
				if got := c.End.Sub(c.Start); got != 23*time.Hour {
					t.Errorf("spring-forward day duration = %v, want 23h", got)
				}
				found = true
			}
		}
		if !found {
			t.Fatal("no chunk started at 2026-03-08 local midnight")
		}
	})

	t.Run("fall back 2026-11-01", func(t *testing.T) {
		now := mustGlookoTestTime(t, "2026-11-02T18:39:00Z") // 12:39 CST
		chunks := dayChunks(now, 3, loc)
		if len(chunks) != 3 {
			t.Fatalf("len(chunks) = %d, want 3", len(chunks))
		}
		for _, c := range chunks {
			lc := c.Start.In(loc)
			if lc.Hour() != 0 || lc.Minute() != 0 || lc.Second() != 0 {
				t.Errorf("chunk start %s not local midnight (hour=%d min=%d)",
					lc.Format(time.RFC3339), lc.Hour(), lc.Minute())
			}
		}
		// The transition day 2026-11-01 spans 25h under AddDate (not fixed 24h).
		transitionStart := mustGlookoTestTime(t, "2026-11-01T05:00:00Z") // 00:00 CDT
		var found bool
		for _, c := range chunks {
			if c.Start.Equal(transitionStart) {
				if got := c.End.Sub(c.Start); got != 25*time.Hour {
					t.Errorf("fall-back day duration = %v, want 25h", got)
				}
				found = true
			}
		}
		if !found {
			t.Fatal("no chunk started at 2026-11-01 local midnight")
		}
	})
}

func TestDayChunksExactMidnight(t *testing.T) {
	loc, err := chicagoLocation()
	if err != nil {
		t.Fatal(err)
	}

	// 2026-12-04T06:00:00Z == 2026-12-04T00:00:00 CST: exactly Chicago
	// midnight. The count-driven loop must still return 7 chunks, the final
	// one zero-length [midnight, midnight) and labeled 2026-12-04 (day 7/7).
	now := mustGlookoTestTime(t, "2026-12-04T06:00:00Z")
	days := 7

	chunks := dayChunks(now, days, loc)
	if len(chunks) != 7 {
		t.Fatalf("len(chunks) = %d, want 7 (exact-midnight now must still yield today's chunk)", len(chunks))
	}

	first := chunks[0]
	wantFirstStart := mustGlookoTestTime(t, "2026-11-28T06:00:00Z")
	if !first.Start.Equal(wantFirstStart) {
		t.Errorf("first chunk start = %s, want %s (Nov 28 00:00 CST)",
			first.Start.Format(time.RFC3339), wantFirstStart.Format(time.RFC3339))
	}

	last := chunks[len(chunks)-1]
	wantLastStart := mustGlookoTestTime(t, "2026-12-04T06:00:00Z")
	if !last.Start.Equal(wantLastStart) {
		t.Errorf("last chunk start = %s, want %s (Dec 4 00:00 CST)",
			last.Start.Format(time.RFC3339), wantLastStart.Format(time.RFC3339))
	}
	if !last.End.Equal(now) {
		t.Errorf("last chunk end = %s, want %s (now)",
			last.End.Format(time.RFC3339), now.Format(time.RFC3339))
	}
	// At exact midnight the final chunk is zero-length [midnight, midnight).
	if !last.Start.Equal(last.End) {
		t.Errorf("final chunk not zero-length at exact midnight: [%s, %s)",
			last.Start.Format(time.RFC3339), last.End.Format(time.RFC3339))
	}
	// The final chunk must still be labeled day 7/7 with today's date 2026-12-04.
	gotDay := last.Start.In(loc)
	wantDay := time.Date(2026, time.December, 4, 0, 0, 0, 0, loc)
	if gotDay.Format("2006-01-02") != wantDay.Format("2006-01-02") {
		t.Errorf("day 7/7 date = %s, want %s",
			gotDay.Format("2006-01-02"), wantDay.Format("2006-01-02"))
	}
	// Chunks remain contiguous half-open even with the zero-length tail.
	for i := 1; i < len(chunks); i++ {
		prev, next := chunks[i-1], chunks[i]
		if !prev.End.Equal(next.Start) {
			t.Errorf("gap/overlap between chunk %d end %s and chunk %d start %s",
				i-1, prev.End.Format(time.RFC3339), i, next.Start.Format(time.RFC3339))
		}
	}
}

func TestDayChunksContiguousHalfOpen(t *testing.T) {
	loc, err := chicagoLocation()
	if err != nil {
		t.Fatal(err)
	}

	now := mustGlookoTestTime(t, "2026-12-04T16:39:00Z")
	chunks := dayChunks(now, 7, loc)
	if len(chunks) != 7 {
		t.Fatalf("len(chunks) = %d, want 7", len(chunks))
	}
	for i := 1; i < len(chunks); i++ {
		prev, next := chunks[i-1], chunks[i]
		if !prev.End.Equal(next.Start) {
			t.Errorf("gap/overlap between chunk %d end %s and chunk %d start %s",
				i-1, prev.End.Format(time.RFC3339), i, next.Start.Format(time.RFC3339))
		}
	}
}

func TestPollWindowEndsAtNow(t *testing.T) {
	now := mustGlookoTestTime(t, "2026-12-04T16:39:00Z")
	lookback := 15 * time.Minute
	w := pollWindow(now, lookback)
	if !w.End.Equal(now) {
		t.Errorf("end = %s, want %s", w.End.Format(time.RFC3339), now.Format(time.RFC3339))
	}
	if want := now.Add(-lookback); !w.Start.Equal(want) {
		t.Errorf("start = %s, want %s", w.Start.Format(time.RFC3339), want.Format(time.RFC3339))
	}
}

func TestTodayWindowStartsAtChicagoMidnight(t *testing.T) {
	loc, err := chicagoLocation()
	if err != nil {
		t.Fatal(err)
	}
	now := mustGlookoTestTime(t, "2026-12-04T16:39:00Z")
	w := todayWindow(now, loc)
	wantStart := mustGlookoTestTime(t, "2026-12-04T06:00:00Z") // Chicago midnight
	if !w.Start.Equal(wantStart) {
		t.Errorf("start = %s, want %s (Chicago midnight)",
			w.Start.Format(time.RFC3339), wantStart.Format(time.RFC3339))
	}
	if !w.End.Equal(now) {
		t.Errorf("end = %s, want %s (now)", w.End.Format(time.RFC3339), now.Format(time.RFC3339))
	}
	if l := w.Start.In(loc); l.Hour() != 0 || l.Minute() != 0 || l.Second() != 0 {
		t.Errorf("start not local midnight: %s", l.Format(time.RFC3339))
	}
}

// newGoogleHealthTestClient returns a client pointed at srv with a permissive
// limiter so tests don't wait on the 1 req/s production budget.
func newGoogleHealthTestClient(db *sql.DB, srv *httptest.Server) *GoogleHealthClient {
	return &GoogleHealthClient{
		client:  srv.Client(),
		db:      db,
		limiter: rate.NewLimiter(rate.Limit(1000), 1000),
		baseURL: srv.URL,
		// Fixture clients explicitly simulate a sleep-authorized grant.
		sleepScopeGranted: true,
	}
}

func TestHeartRateHTTPErrorPropagates(t *testing.T) {
	db := newGlookoTestDB(t)
	// The body deliberately does NOT contain the literal "403" so the
	// "contains 403" assertion below proves STATUS propagation, while the
	// PERMISSION_DENIED assertion proves BODY propagation.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		fmt.Fprint(w, `{"error": {"status": "PERMISSION_DENIED", "message": "no access"}}`)
	}))
	defer srv.Close()

	c := newGoogleHealthTestClient(db, srv)
	since := mustGlookoTestTime(t, "2026-12-04T16:00:00Z")
	until := mustGlookoTestTime(t, "2026-12-04T16:39:00Z")

	stats, err := c.FetchAndStoreHeartRate(since, until)
	if err == nil {
		t.Fatal("FetchAndStoreHeartRate returned nil error for 403")
	}
	if !strings.Contains(err.Error(), "403") {
		t.Errorf("error %q does not contain status 403", err.Error())
	}
	if !strings.Contains(err.Error(), "PERMISSION_DENIED") {
		t.Errorf("error %q does not contain response body text", err.Error())
	}
	// A failure must never masquerade as a successful zero.
	if stats.Raw != 0 || stats.Parsed != 0 || stats.Invalid != 0 || stats.Unchanged != 0 || stats.Written != 0 {
		t.Errorf("stats on failure = %+v, want all-zero (failure is not '0 HR buckets')", stats)
	}
}

func TestHeartRateEmptyResponseIsSuccess(t *testing.T) {
	db := newGlookoTestDB(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{}`)
	}))
	defer srv.Close()

	c := newGoogleHealthTestClient(db, srv)
	since := mustGlookoTestTime(t, "2026-12-04T16:00:00Z")
	until := mustGlookoTestTime(t, "2026-12-04T16:39:00Z")

	stats, err := c.FetchAndStoreHeartRate(since, until)
	if err != nil {
		t.Fatalf("empty 200 {} response returned error: %v", err)
	}
	// All five FetchStats counters must be zero: Raw, Parsed, Invalid,
	// Unchanged, Written.
	if stats.Raw != 0 {
		t.Errorf("stats.Raw = %d, want 0", stats.Raw)
	}
	if stats.Parsed != 0 {
		t.Errorf("stats.Parsed = %d, want 0", stats.Parsed)
	}
	if stats.Invalid != 0 {
		t.Errorf("stats.Invalid = %d, want 0", stats.Invalid)
	}
	if stats.Unchanged != 0 {
		t.Errorf("stats.Unchanged = %d, want 0", stats.Unchanged)
	}
	if stats.Written != 0 {
		t.Errorf("stats.Written = %d, want 0", stats.Written)
	}
}

func TestHeartRateMalformedPointsCounted(t *testing.T) {
	db := newGlookoTestDB(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"dataPoints": [
			{"heartRate": {"sampleTime": {"physicalTime": "2026-12-04T16:24:00Z"}, "bpm": "62"}},
			{"heartRate": {"sampleTime": {"physicalTime": "not-a-timestamp"}, "bpm": "88"}}
		]}`)
	}))
	defer srv.Close()

	c := newGoogleHealthTestClient(db, srv)
	since := mustGlookoTestTime(t, "2026-12-04T16:00:00Z")
	until := mustGlookoTestTime(t, "2026-12-04T16:39:00Z")

	stats, err := c.FetchAndStoreHeartRate(since, until)
	if err != nil {
		t.Fatalf("FetchAndStoreHeartRate returned error: %v", err)
	}
	if stats.Raw != 2 {
		t.Errorf("stats.Raw = %d, want 2", stats.Raw)
	}
	if stats.Invalid != 1 {
		t.Errorf("stats.Invalid = %d, want 1 (malformed point counted, not silently dropped)", stats.Invalid)
	}
	if stats.Parsed != 1 {
		t.Errorf("stats.Parsed = %d, want 1", stats.Parsed)
	}
	if stats.Written != 1 {
		t.Errorf("stats.Written = %d, want 1", stats.Written)
	}
}

func TestBackfillAggregatesErrors(t *testing.T) {
	db := newGlookoTestDB(t)
	var requests int
	// All endpoints fail across both chunks plus daily RHR, each with a distinct
	// status/body pair, so the joined error must carry five distinct markers
	// (proving errors.Join preserves every failure, not just the first).
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		w.Header().Set("Content-Type", "application/json")
		isHR := r.URL.Path == "/users/me/dataTypes/heart-rate/dataPoints"
		isDailyRHR := r.URL.Path == "/users/me/dataTypes/daily-resting-heart-rate/dataPoints"
		switch {
		case requests == 1:
			w.WriteHeader(http.StatusServiceUnavailable)
			fmt.Fprint(w, `{"failure": "STEPS_FAILURE_CHUNK_ONE"}`)
		case requests == 2 && isHR:
			w.WriteHeader(http.StatusInternalServerError)
			fmt.Fprint(w, `{"failure": "HEART_RATE_FAILURE_CHUNK_ONE"}`)
		case requests == 3:
			w.WriteHeader(http.StatusBadGateway)
			fmt.Fprint(w, `{"failure": "STEPS_FAILURE_CHUNK_TWO"}`)
		case requests == 4 && isHR:
			w.WriteHeader(http.StatusNotImplemented)
			fmt.Fprint(w, `{"failure": "HEART_RATE_FAILURE_CHUNK_TWO"}`)
		case requests == 5 && isDailyRHR:
			w.WriteHeader(http.StatusBadGateway)
			fmt.Fprint(w, `{"failure": "DAILY_RHR_FAILURE"}`)
		default:
			w.WriteHeader(http.StatusInternalServerError)
			fmt.Fprintf(w, `{"failure": "UNEXPECTED_REQUEST_%d_%s"}`, requests, r.URL.Path)
		}
	}))
	defer srv.Close()

	c := newGoogleHealthTestClient(db, srv)

	// Backfill(2) must return a non-nil aggregated error that carries
	// all five distinct failures while still processing every chunk
	// (2 days x steps+HR + 1 daily RHR = 5 requests).
	err := c.Backfill(2)
	if err == nil {
		t.Fatal("Backfill returned nil despite failures from all endpoints")
	}
	for _, marker := range []string{
		"STEPS_FAILURE_CHUNK_ONE",
		"HEART_RATE_FAILURE_CHUNK_ONE",
		"STEPS_FAILURE_CHUNK_TWO",
		"HEART_RATE_FAILURE_CHUNK_TWO",
		"DAILY_RHR_FAILURE",
	} {
		if !strings.Contains(err.Error(), marker) {
			t.Errorf("aggregated error %q does not contain failure marker %q (errors.Join must preserve every failure)", err.Error(), marker)
		}
	}
	if requests != 5 {
		t.Errorf("requests = %d, want 5 (steps+HR x 2 chunks + 1 daily RHR)", requests)
	}
}

func TestHeartRateProbeIsReadOnly(t *testing.T) {
	db := newGlookoTestDB(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			t.Errorf("probe method = %s, want GET", r.Method)
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"dataPoints": []}`)
	}))
	defer srv.Close()

	c := newGoogleHealthTestClient(db, srv)
	c.RunHeartRateProbe() // must not panic; logs status+body.
}

// TestHeartRateParsesGoogleHealthV4Payload feeds a realistic Google Health v4
// heart-rate response (captured by a live read-only probe) through the full
// fetch+store path. The v4 wire format uses heartRate.beatsPerMinute as a
// quoted JSON string — NOT the legacy "bpm" key the original struct expected,
// which caused every sample to fail with `bad bpm ""`.
func TestHeartRateParsesGoogleHealthV4Payload(t *testing.T) {
	db := newGlookoTestDB(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{
			"dataPoints": [
				{
					"dataSource": {
						"recordingMethod": "PASSIVELY_MEASURED",
						"device": { "formFactor": "WATCH" },
						"application": { "packageName": "coredevices.coreapp" },
						"platform": "HEALTH_CONNECT"
					},
					"heartRate": {
						"sampleTime": {
							"physicalTime": "2026-12-04T21:01:00Z",
							"utcOffset": "-21600s",
							"civilTime": {
								"date": { "year": 2026, "month": 12, "day": 4 },
								"time": { "hours": 15, "minutes": 1 }
							}
						},
						"beatsPerMinute": "89",
						"metadata": {}
					}
				},
				{
					"heartRate": {
						"sampleTime": { "physicalTime": "2026-12-04T21:06:00Z" },
						"beatsPerMinute": "92"
					}
				}
			]
		}`)
	}))
	defer srv.Close()

	c := newGoogleHealthTestClient(db, srv)
	since := mustGlookoTestTime(t, "2026-12-04T21:00:00Z")
	until := mustGlookoTestTime(t, "2026-12-04T21:39:00Z")

	stats, err := c.FetchAndStoreHeartRate(since, until)
	if err != nil {
		t.Fatalf("FetchAndStoreHeartRate returned error: %v", err)
	}
	if stats.Raw != 2 {
		t.Errorf("stats.Raw = %d, want 2", stats.Raw)
	}
	if stats.Parsed != 2 {
		t.Errorf("stats.Parsed = %d, want 2 (beatsPerMinute string key must parse)", stats.Parsed)
	}
	if stats.Invalid != 0 {
		t.Errorf("stats.Invalid = %d, want 0 (no sample should be rejected)", stats.Invalid)
	}
	if stats.Written != 2 {
		t.Errorf("stats.Written = %d, want 2", stats.Written)
	}

	// The stored 5-min buckets must hold the parsed BPM values.
	// 21:01:00Z truncates to the 21:00 bucket; 21:06:00Z to the 21:05 bucket.
	for ts, want := range map[string]float64{
		"2026-12-04T21:00:00Z": 89,
		"2026-12-04T21:05:00Z": 92,
	} {
		var got float64
		err := db.QueryRow(`SELECT heart_rate_bpm FROM activity_data WHERE timestamp = ?`, ts).Scan(&got)
		if err != nil {
			t.Errorf("no stored HR row for bucket %s: %v", ts, err)
			continue
		}
		if got != want {
			t.Errorf("stored HR for bucket %s = %v, want %v", ts, got, want)
		}
	}
}

// TestHeartRateParsesNumericBeatsPerMinute proves the flexibleNumber parser
// also accepts beatsPerMinute as a bare (unquoted) JSON number, in case the
// API ever switches from quoted strings to numbers.
func TestHeartRateParsesNumericBeatsPerMinute(t *testing.T) {
	db := newGlookoTestDB(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"dataPoints": [
			{"heartRate": {"sampleTime": {"physicalTime": "2026-12-04T21:01:00Z"}, "beatsPerMinute": 72}}
		]}`)
	}))
	defer srv.Close()

	c := newGoogleHealthTestClient(db, srv)
	since := mustGlookoTestTime(t, "2026-12-04T21:00:00Z")
	until := mustGlookoTestTime(t, "2026-12-04T21:39:00Z")

	stats, err := c.FetchAndStoreHeartRate(since, until)
	if err != nil {
		t.Fatalf("FetchAndStoreHeartRate returned error: %v", err)
	}
	if stats.Raw != 1 {
		t.Errorf("stats.Raw = %d, want 1", stats.Raw)
	}
	if stats.Parsed != 1 {
		t.Errorf("stats.Parsed = %d, want 1 (numeric beatsPerMinute must parse)", stats.Parsed)
	}
	if stats.Invalid != 0 {
		t.Errorf("stats.Invalid = %d, want 0", stats.Invalid)
	}
	if stats.Written != 1 {
		t.Errorf("stats.Written = %d, want 1", stats.Written)
	}

	var got float64
	err = db.QueryRow(`SELECT heart_rate_bpm FROM activity_data WHERE timestamp = ?`, "2026-12-04T21:00:00Z").Scan(&got)
	if err != nil {
		t.Fatalf("no stored HR row for numeric beatsPerMinute: %v", err)
	}
	if got != 72 {
		t.Errorf("stored HR = %v, want 72", got)
	}
}

// TestHeartRateParsesLegacyBpmKey proves the legacy "bpm" key still works as
// a fallback when beatsPerMinute is absent (backward compatibility).
func TestHeartRateParsesLegacyBpmKey(t *testing.T) {
	db := newGlookoTestDB(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"dataPoints": [
			{"heartRate": {"sampleTime": {"physicalTime": "2026-12-04T21:01:00Z"}, "bpm": "65"}}
		]}`)
	}))
	defer srv.Close()

	c := newGoogleHealthTestClient(db, srv)
	since := mustGlookoTestTime(t, "2026-12-04T21:00:00Z")
	until := mustGlookoTestTime(t, "2026-12-04T21:39:00Z")

	stats, err := c.FetchAndStoreHeartRate(since, until)
	if err != nil {
		t.Fatalf("FetchAndStoreHeartRate returned error: %v", err)
	}
	if stats.Raw != 1 {
		t.Errorf("stats.Raw = %d, want 1", stats.Raw)
	}
	if stats.Parsed != 1 {
		t.Errorf("stats.Parsed = %d, want 1 (legacy bpm key must still parse)", stats.Parsed)
	}
	if stats.Invalid != 0 {
		t.Errorf("stats.Invalid = %d, want 0", stats.Invalid)
	}
	if stats.Written != 1 {
		t.Errorf("stats.Written = %d, want 1", stats.Written)
	}

	var got float64
	err = db.QueryRow(`SELECT heart_rate_bpm FROM activity_data WHERE timestamp = ?`, "2026-12-04T21:00:00Z").Scan(&got)
	if err != nil {
		t.Fatalf("no stored HR row for legacy bpm key: %v", err)
	}
	if got != 65 {
		t.Errorf("stored HR = %v, want 65", got)
	}
}

func TestActivityCatchUpWindowCovers48Hours(t *testing.T) {
	now := mustGlookoTestTime(t, "2026-12-24T21:00:00Z")
	w := activityCatchUpWindow(now)
	wantStart := mustGlookoTestTime(t, "2026-12-22T21:00:00Z")
	if !w.Start.Equal(wantStart) {
		t.Errorf("start = %s, want %s (now-48h)", w.Start.Format(time.RFC3339), wantStart.Format(time.RFC3339))
	}
	if !w.End.Equal(now) {
		t.Errorf("end = %s, want %s (now)", w.End.Format(time.RFC3339), now.Format(time.RFC3339))
	}
	if got := w.End.Sub(w.Start); got != 48*time.Hour {
		t.Errorf("window duration = %v, want 48h", got)
	}
}

func TestPollWindowFetchRecoversDelayedMultiDayHRAndSteps(t *testing.T) {
	db := newGlookoTestDB(t)
	now := mustGlookoTestTime(t, "2026-12-24T21:00:00Z")
	delayed := now.Add(-36 * time.Hour).Truncate(5 * time.Minute) // 2026-12-23T09:00:00Z
	wantStart := now.Add(-48 * time.Hour).Format(time.RFC3339)
	wantEnd := now.Format(time.RFC3339)

	var seenStepsFilter, seenHRFilter string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		filter := r.URL.Query().Get("filter")
		switch r.URL.Path {
		case "/users/me/dataTypes/steps/dataPoints":
			seenStepsFilter = filter
			fmt.Fprintf(w, `{"dataPoints":[{"steps":{"interval":{"startTime":"%s","endTime":"%s"},"count":"120"}}]}`,
				delayed.Add(time.Minute).Format(time.RFC3339), delayed.Add(4*time.Minute).Format(time.RFC3339))
		case "/users/me/dataTypes/heart-rate/dataPoints":
			seenHRFilter = filter
			fmt.Fprintf(w, `{"dataPoints":[{"heartRate":{"sampleTime":{"physicalTime":"%s"},"beatsPerMinute":"74"}}]}`,
				delayed.Add(2*time.Minute).Format(time.RFC3339))
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	c := newGoogleHealthTestClient(db, srv)
	pollWindowFetch(c, activityCatchUpWindow(now))

	for name, filter := range map[string]string{"steps": seenStepsFilter, "heart-rate": seenHRFilter} {
		if !strings.Contains(filter, wantStart) || !strings.Contains(filter, wantEnd) {
			t.Errorf("%s filter %q missing 48h bounds [%s, %s)", name, filter, wantStart, wantEnd)
		}
	}

	var gotSteps int
	var gotHR float64
	if err := db.QueryRow(`SELECT steps, heart_rate_bpm FROM activity_data WHERE timestamp = ?`,
		delayed.Format(time.RFC3339)).Scan(&gotSteps, &gotHR); err != nil {
		t.Fatalf("expected delayed 36h-old row at %s to be persisted: %v", delayed.Format(time.RFC3339), err)
	}
	if gotSteps != 120 || gotHR != 74 {
		t.Errorf("got steps=%d hr=%v, want steps=120 hr=74", gotSteps, gotHR)
	}
}

func TestRecoveryMetricsProbeIsReadOnly(t *testing.T) {
	db := newGlookoTestDB(t)
	var seenPaths []string
	var seenFilters = map[string]string{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			t.Errorf("probe method = %s, want GET", r.Method)
		}
		seenPaths = append(seenPaths, r.URL.Path)
		seenFilters[r.URL.Path] = r.URL.Query().Get("filter")
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/users/me/dataTypes/heart-rate-variability/dataPoints":
			fmt.Fprint(w, `{"dataPoints":[{"name":"p1"}]}`)
		case "/users/me/dataTypes/daily-heart-rate-variability/dataPoints":
			fmt.Fprint(w, `{"dataPoints":[]}`)
		case "/users/me/dataTypes/daily-resting-heart-rate/dataPoints":
			w.WriteHeader(http.StatusNotFound)
			fmt.Fprint(w, `{"error":"not found"}`)
		default:
			t.Errorf("unexpected probe path %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	loc, err := chicagoLocation()
	if err != nil {
		t.Fatal(err)
	}
	wantEndDate := dayChunks(time.Now(), 7, loc)[6].Start.In(loc).AddDate(0, 0, 1).Format("2006-01-02")

	c := newGoogleHealthTestClient(db, srv)
	c.RunRecoveryMetricsProbe() // must not panic on populated, empty, or non-200 responses.

	wantPaths := []string{
		"/users/me/dataTypes/heart-rate-variability/dataPoints",
		"/users/me/dataTypes/daily-heart-rate-variability/dataPoints",
		"/users/me/dataTypes/daily-resting-heart-rate/dataPoints",
	}
	if len(seenPaths) != len(wantPaths) {
		t.Fatalf("probed %d endpoints (%v), want %d (%v)", len(seenPaths), seenPaths, len(wantPaths), wantPaths)
	}
	for _, p := range wantPaths {
		if seenFilters[p] == "" {
			t.Errorf("probe path %s sent empty filter", p)
		}
	}
	wantExclusive := fmt.Sprintf(`< "%s"`, wantEndDate)
	for _, p := range []string{
		"/users/me/dataTypes/daily-heart-rate-variability/dataPoints",
		"/users/me/dataTypes/daily-resting-heart-rate/dataPoints",
	} {
		f := seenFilters[p]
		if strings.Contains(f, "<=") {
			t.Errorf("probe path %s filter %q uses unsupported <= comparator", p, f)
		}
		if !strings.Contains(f, `>= "`) || !strings.Contains(f, wantExclusive) {
			t.Errorf("probe path %s filter %q missing >= / exclusive %s", p, f, wantExclusive)
		}
	}

	var actCount, sleepCount, rhrCount int
	_ = db.QueryRow(`SELECT COUNT(*) FROM activity_data`).Scan(&actCount)
	_ = db.QueryRow(`SELECT COUNT(*) FROM sleep_sessions`).Scan(&sleepCount)
	_ = db.QueryRow(`SELECT COUNT(*) FROM daily_resting_heart_rate`).Scan(&rhrCount)
	if actCount != 0 || sleepCount != 0 || rhrCount != 0 {
		t.Errorf("probe must perform zero DB writes: activity_data=%d sleep_sessions=%d daily_resting_heart_rate=%d", actCount, sleepCount, rhrCount)
	}
}

func TestDailyRestingHeartRateParsesVerifiedV4Payload(t *testing.T) {
	db := newGlookoTestDB(t)
	var seenFilter string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/users/me/dataTypes/daily-resting-heart-rate/dataPoints" {
			t.Errorf("unexpected path %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
			return
		}
		seenFilter = r.URL.Query().Get("filter")
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{
			"dataPoints": [
				{
					"dataSource": {
						"recordingMethod": "UNKNOWN",
						"device": {},
						"application": { "packageName": "com.google.android.apps.fitness" },
						"platform": "HEALTH_CONNECT"
					},
					"dailyRestingHeartRate": {
						"date": { "year": 2026, "month": 12, "day": 26 },
						"beatsPerMinute": "69"
					}
				},
				{
					"dataSource": {
						"recordingMethod": "UNKNOWN",
						"device": {},
						"application": { "packageName": "com.google.android.apps.fitness" },
						"platform": "HEALTH_CONNECT"
					},
					"dailyRestingHeartRate": {
						"date": { "year": 2026, "month": 12, "day": 25 },
						"beatsPerMinute": "75"
					}
				},
				{
					"dataSource": { "platform": "HEALTH_CONNECT" },
					"dailyRestingHeartRate": {
						"date": { "year": 2026, "month": 2, "day": 30 },
						"beatsPerMinute": "70"
					}
				}
			]
		}`)
	}))
	defer srv.Close()

	c := newGoogleHealthTestClient(db, srv)
	stats, err := c.FetchAndStoreDailyRestingHeartRate("2026-12-21", "2026-12-28")
	if err != nil {
		t.Fatalf("FetchAndStoreDailyRestingHeartRate error: %v", err)
	}
	if strings.Contains(seenFilter, "<=") || !strings.Contains(seenFilter, `>= "2026-12-21"`) || !strings.Contains(seenFilter, `< "2026-12-28"`) {
		t.Errorf("filter %q did not use exclusive [2026-12-21, 2026-12-28) bounds", seenFilter)
	}
	if stats.Raw != 3 || stats.Parsed != 2 || stats.Invalid != 1 || stats.Written != 2 || stats.Unchanged != 0 {
		t.Fatalf("stats = %+v, want raw=3 parsed=2 invalid=1 written=2 unchanged=0", stats)
	}

	type rhrRow struct {
		bpm       float64
		source    string
		updatedAt string
	}
	got := map[string]rhrRow{}
	rows, err := db.Query(`SELECT date_local, resting_hr_bpm, data_source, updated_at_utc FROM daily_resting_heart_rate`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var d string
		var r rhrRow
		if err := rows.Scan(&d, &r.bpm, &r.source, &r.updatedAt); err != nil {
			t.Fatal(err)
		}
		if _, err := time.Parse(time.RFC3339, r.updatedAt); err != nil {
			t.Errorf("updated_at_utc %q for %s is not RFC3339: %v", r.updatedAt, d, err)
		}
		got[d] = r
	}
	if len(got) != 2 {
		t.Fatalf("stored %d rows, want 2", len(got))
	}
	if got["2026-12-25"].bpm != 75 || got["2026-12-25"].source != "com.google.android.apps.fitness" {
		t.Errorf("2026-12-25 = %+v, want bpm=75 source=com.google.android.apps.fitness", got["2026-12-25"])
	}
	if got["2026-12-26"].bpm != 69 || got["2026-12-26"].source != "com.google.android.apps.fitness" {
		t.Errorf("2026-12-26 = %+v, want bpm=69 source=com.google.android.apps.fitness", got["2026-12-26"])
	}
}

func TestDailyRestingHeartRateIdempotentUpsert(t *testing.T) {
	db := newGlookoTestDB(t)
	var payload string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, payload)
	}))
	defer srv.Close()

	c := newGoogleHealthTestClient(db, srv)

	payload = `{"dataPoints":[{"dataSource":{"application":{"packageName":"com.google.android.apps.fitness"}},"dailyRestingHeartRate":{"date":{"year":2026,"month":12,"day":25},"beatsPerMinute":"75"}}]}`
	st1, err := c.FetchAndStoreDailyRestingHeartRate("2026-12-25", "2026-12-26")
	if err != nil || st1.Written != 1 || st1.Unchanged != 0 {
		t.Fatalf("call 1: stats=%+v err=%v, want written=1 unchanged=0", st1, err)
	}

	st2, err := c.FetchAndStoreDailyRestingHeartRate("2026-12-25", "2026-12-26")
	if err != nil || st2.Written != 0 || st2.Unchanged != 1 {
		t.Fatalf("call 2: stats=%+v err=%v, want written=0 unchanged=1", st2, err)
	}

	payload = `{"dataPoints":[{"dataSource":{"application":{"packageName":"com.google.android.apps.fitness"}},"dailyRestingHeartRate":{"date":{"year":2026,"month":12,"day":25},"beatsPerMinute":"72"}}]}`
	st3, err := c.FetchAndStoreDailyRestingHeartRate("2026-12-25", "2026-12-26")
	if err != nil || st3.Written != 1 || st3.Unchanged != 0 {
		t.Fatalf("call 3: stats=%+v err=%v, want written=1 unchanged=0", st3, err)
	}

	var count int
	var bpm float64
	if err := db.QueryRow(`SELECT COUNT(*), MIN(resting_hr_bpm) FROM daily_resting_heart_rate WHERE date_local = '2026-12-25'`).Scan(&count, &bpm); err != nil {
		t.Fatal(err)
	}
	if count != 1 || bpm != 72 {
		t.Fatalf("after update: count=%d bpm=%v, want count=1 bpm=72", count, bpm)
	}
}

func TestDailyRestingHeartRateBackfillAndCatchUpPersistence(t *testing.T) {
	loc, err := chicagoLocation()
	if err != nil {
		t.Fatal(err)
	}

	t.Run("Backfill", func(t *testing.T) {
		db := newGlookoTestDB(t)
		chunks := dayChunks(time.Now(), 2, loc)
		wantStart := chunks[0].Start.In(loc).Format("2006-01-02")
		wantEnd := chunks[1].Start.In(loc).AddDate(0, 0, 1).Format("2006-01-02")
		y, m, d := chunks[0].Start.In(loc).Date()

		var seenRHRFilter string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch r.URL.Path {
			case "/users/me/dataTypes/daily-resting-heart-rate/dataPoints":
				seenRHRFilter = r.URL.Query().Get("filter")
				fmt.Fprintf(w, `{"dataPoints":[{"dataSource":{"application":{"packageName":"com.google.android.apps.fitness"}},"dailyRestingHeartRate":{"date":{"year":%d,"month":%d,"day":%d},"beatsPerMinute":"68"}}]}`, y, int(m), d)
			default:
				fmt.Fprint(w, `{"dataPoints":[]}`)
			}
		}))
		defer srv.Close()

		c := newGoogleHealthTestClient(db, srv)
		if err := c.Backfill(2); err != nil {
			t.Fatalf("Backfill(2) error: %v", err)
		}
		if strings.Contains(seenRHRFilter, "<=") ||
			!strings.Contains(seenRHRFilter, fmt.Sprintf(`>= "%s"`, wantStart)) ||
			!strings.Contains(seenRHRFilter, fmt.Sprintf(`< "%s"`, wantEnd)) {
			t.Errorf("Backfill RHR filter %q missing exclusive [%s, %s)", seenRHRFilter, wantStart, wantEnd)
		}
		var bpm float64
		if err := db.QueryRow(`SELECT resting_hr_bpm FROM daily_resting_heart_rate WHERE date_local = ?`, wantStart).Scan(&bpm); err != nil {
			t.Fatalf("expected backfilled RHR row for %s: %v", wantStart, err)
		}
		if bpm != 68 {
			t.Errorf("bpm = %v, want 68", bpm)
		}
	})

	t.Run("CatchUp48h", func(t *testing.T) {
		db := newGlookoTestDB(t)
		now := mustGlookoTestTime(t, "2026-12-27T18:00:00Z") // 2026-12-27 12:00 CST
		wantStart := now.Add(-48 * time.Hour).In(loc).Format("2006-01-02")
		wantEnd := now.In(loc).AddDate(0, 0, 1).Format("2006-01-02")

		var seenRHRFilter string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch r.URL.Path {
			case "/users/me/dataTypes/steps/dataPoints":
				fmt.Fprint(w, `{"dataPoints":[{"steps":{"interval":{"startTime":"2026-12-26T12:01:00Z","endTime":"2026-12-26T12:04:00Z"},"count":"95"}}]}`)
			case "/users/me/dataTypes/heart-rate/dataPoints":
				fmt.Fprint(w, `{"dataPoints":[{"heartRate":{"sampleTime":{"physicalTime":"2026-12-26T12:02:00Z"},"beatsPerMinute":"71"}}]}`)
			case "/users/me/dataTypes/daily-resting-heart-rate/dataPoints":
				seenRHRFilter = r.URL.Query().Get("filter")
				fmt.Fprint(w, `{"dataPoints":[{"dataSource":{"application":{"packageName":"com.google.android.apps.fitness"}},"dailyRestingHeartRate":{"date":{"year":2026,"month":12,"day":26},"beatsPerMinute":"69"}}]}`)
			default:
				fmt.Fprint(w, `{"dataPoints":[]}`)
			}
		}))
		defer srv.Close()

		c := newGoogleHealthTestClient(db, srv)
		pollCatchUpCycle(c, now, loc)

		if strings.Contains(seenRHRFilter, "<=") ||
			!strings.Contains(seenRHRFilter, fmt.Sprintf(`>= "%s"`, wantStart)) ||
			!strings.Contains(seenRHRFilter, fmt.Sprintf(`< "%s"`, wantEnd)) {
			t.Errorf("CatchUp RHR filter %q missing exclusive [%s, %s)", seenRHRFilter, wantStart, wantEnd)
		}
		var steps int
		var hr, rhr float64
		if err := db.QueryRow(`SELECT steps, heart_rate_bpm FROM activity_data WHERE timestamp = '2026-12-26T12:00:00Z'`).Scan(&steps, &hr); err != nil {
			t.Fatalf("expected delayed activity row: %v", err)
		}
		if steps != 95 || hr != 71 {
			t.Errorf("activity = (%d, %v), want (95, 71)", steps, hr)
		}
		if err := db.QueryRow(`SELECT resting_hr_bpm FROM daily_resting_heart_rate WHERE date_local = '2026-12-26'`).Scan(&rhr); err != nil {
			t.Fatalf("expected delayed daily RHR row: %v", err)
		}
		if rhr != 69 {
			t.Errorf("daily RHR = %v, want 69", rhr)
		}
	})
}
