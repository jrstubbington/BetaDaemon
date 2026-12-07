package main

// Google Health sleep session collection: fetch, normalize, and persist sleep
// sessions through the EXISTING GoogleHealthClient (authenticated client,
// injectable base URL, 1 req/s limiter) — no new HTTP stack, no separate
// OAuth implementation, no second client type.
//
// WIRE CONTRACT confirmed against Google's public v4 discovery on 2026-12-05:
// https://health.googleapis.com/$discovery/rest?version=v4
// See users.dataTypes.dataPoints.list and schemas DataPoint, Sleep,
// SessionTimeInterval, SleepStage, and SleepMetadata. This is schema evidence,
// not a claim that a consent-blocked live sleep response has been verified.
//
//   - GET /users/me/dataTypes/sleep/dataPoints, pageSize=25 (sleep maximum),
//     pageToken on subsequent pages; no explicit dataSourceFamily for sleep.
//   - Sleep-specific filtering is by END time, not session/start time:
//     `sleep.interval.end_time >= "<RFC3339>" AND sleep.interval.end_time < "<RFC3339>"`.
//   - Envelope: {"dataPoints": [...], "nextPageToken": "..."}.
//   - Primary data point: {"name":"users/.../dataTypes/sleep/dataPoints/...",
//     "sleep":{"interval":{"startTime":"...","endTime":"..."},
//     "stages":[{"type":"DEEP","startTime":"...","endTime":"..."}],
//     "metadata":{"externalId":"...","nap":false}}}.
//     The full resource name is preferred as the stable provider identity.
//   - shortAwakenings and outOfBedSegments can OVERLAP stages; do not add them
//     to stage totals, which would double-count elapsed sleep time.
//   - Legacy compatibility variants (not the primary Google Health shape):
//     bounds under sleep.session, stage category under "stage",
//     epoch-millis bounds via startTimeMillis/endTimeMillis (the Google Fit
//     REST sessions spelling); session bounds directly under "sleep" when
//     "session" is absent; "id" as an alias for "externalId"; stage
//     categories as strings ("deep", "light", "rem", "awake",
//     "awake_in_bed", "sleeping", plus common aliases) or as the Google Fit
//     sleep-segment integer enum (1 awake, 2 sleeping, 3 out-of-bed,
//     4 light, 5 deep, 6 REM); stage minutes either as an interval
//     (startTime/endTime, clipped to the parent session) or as an explicit
//     duration (durationMin/minutes).
//
// Stage category mapping into the four stored minute totals:
//   deep -> deep_min; light -> light_min; rem -> rem_min;
//   awake / restless / awake_in_bed / out_of_bed -> awake_min;
//   sleeping (generic "asleep", the least-specific category) -> light_min.
// Unknown stage enums never become light sleep: the stage is skipped with a
// bounded diagnostic and the session stays valid with unknown totals.
//
// duration_min is ALWAYS the elapsed session interval in minutes computed
// from end minus start — including recorded awake portions — and is preserved
// even when stage data is absent. Missing stages stay SQL NULL.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"betadaemon/pkg/dbschema"
)

// googleHealthSleepEnabled gates network sleep collection (default ON).
// Schema creation is unconditional; only collection is gated. The gate is
// evaluated per call so tests and operators can flip it without restart
// ordering assumptions.
func googleHealthSleepEnabled() bool {
	return strings.TrimSpace(os.Getenv("GOOGLE_HEALTH_SLEEP")) != "0"
}

var errGoogleSleepScopeNotGranted = errors.New("sleep scope not granted; reconnect at /oauth/google/connect to authorize sleep.readonly")

func (c *GoogleHealthClient) sleepCollectionEnabled() bool {
	return googleHealthSleepEnabled() && c.sleepScopeGranted
}

// sleepQueryExpansion is the sleep-only lower-bound expansion: the query
// start is moved back 48 hours (upper bound retained exactly) so overnight
// sessions that finish near the logical rolling/today window, and
// delayed uploads, are recovered. This is a new explicit sleep-only
// reconciliation choice — the activity fetchers keep their exact windows.
const sleepQueryExpansion = 48 * time.Hour

// sleepQueryWindow expands a logical window's lower bound by the sleep-only
// reconciliation horizon, retaining the upper bound exactly. Persisted
// sessions are never truncated back to the logical chunk.
func sleepQueryWindow(window TimeRange) TimeRange {
	return TimeRange{Start: window.Start.Add(-sleepQueryExpansion), End: window.End}
}

// googleHealthSleepListResponse is the discovery-confirmed v4 list envelope, mirroring
// the steps/HR pattern (dataPoints + nextPageToken). Data points are kept as
// raw messages so the provider wire adapter stays separated from the stable
// storage shape.
type googleHealthSleepListResponse struct {
	DataPoints    []json.RawMessage `json:"dataPoints"`
	NextPageToken string            `json:"nextPageToken"`
}

// googleHealthSleepSessionWire holds confirmed interval bounds plus legacy
// identity and epoch-millis compatibility fields.
type googleHealthSleepSessionWire struct {
	StartTime       string         `json:"startTime"`
	EndTime         string         `json:"endTime"`
	StartTimeMillis flexibleNumber `json:"startTimeMillis"`
	EndTimeMillis   flexibleNumber `json:"endTimeMillis"`
	ExternalID      string         `json:"externalId"`
	ID              string         `json:"id"`
}

// googleHealthSleepStageWire uses Google's type and interval fields, with
// legacy stage and explicit-duration compatibility fields.
type googleHealthSleepStageWire struct {
	Type            flexibleNumber `json:"type"`
	Stage           flexibleNumber `json:"stage"`
	StartTime       string         `json:"startTime"`
	EndTime         string         `json:"endTime"`
	StartTimeMillis flexibleNumber `json:"startTimeMillis"`
	EndTimeMillis   flexibleNumber `json:"endTimeMillis"`
	DurationMin     flexibleNumber `json:"durationMin"`
	Minutes         flexibleNumber `json:"minutes"`
}

// googleHealthSleepDataPoint prioritizes the discovery-confirmed interval,
// resource name and metadata, retaining the previous adapter's fallbacks.
type googleHealthSleepDataPoint struct {
	Name  string `json:"name"`
	Sleep struct {
		Interval *googleHealthSleepSessionWire `json:"interval"`
		Session  googleHealthSleepSessionWire  `json:"session"`
		Metadata struct {
			ExternalID string `json:"externalId"`
			Nap        *bool  `json:"nap"`
		} `json:"metadata"`
		// Direct fallbacks at the sleep level.
		StartTime       string                       `json:"startTime"`
		EndTime         string                       `json:"endTime"`
		StartTimeMillis flexibleNumber               `json:"startTimeMillis"`
		EndTimeMillis   flexibleNumber               `json:"endTimeMillis"`
		Stages          []googleHealthSleepStageWire `json:"stages"`
	} `json:"sleep"`
}

// sleepStageCategory is one of the four stored stage buckets.
type sleepStageCategory int

const (
	sleepStageDeep sleepStageCategory = iota
	sleepStageLight
	sleepStageREM
	sleepStageAwake
	sleepStageCategoryCount
)

// sleepStageCategoryOf maps an assumed stage value (string name or the Google
// Fit sleep-segment integer enum) to a stored category. ok=false means the
// enum is unknown: the stage is skipped with a bounded diagnostic and the
// session stays valid — unknown enums never become light sleep.
func sleepStageCategoryOf(stage flexibleNumber) (sleepStageCategory, bool) {
	s := strings.ToLower(strings.TrimSpace(string(stage)))
	if s == "" {
		return 0, false
	}
	// Google Fit sleep-segment integer enum (assumed mapping, documented
	// above): 1 awake, 2 sleeping, 3 out-of-bed, 4 light, 5 deep, 6 REM.
	if n, err := strconv.ParseFloat(s, 64); err == nil {
		switch n {
		case 1:
			return sleepStageAwake, true
		case 2:
			return sleepStageLight, true
		case 3:
			return sleepStageAwake, true
		case 4:
			return sleepStageLight, true
		case 5:
			return sleepStageDeep, true
		case 6:
			return sleepStageREM, true
		}
		return 0, false
	}
	switch s {
	case "deep":
		return sleepStageDeep, true
	case "light":
		return sleepStageLight, true
	case "rem":
		return sleepStageREM, true
	case "awake", "restless", "awake_in_bed", "awakeinbed", "out_of_bed", "outofbed", "out of bed":
		return sleepStageAwake, true
	case "sleeping", "sleep", "asleep":
		// Generic "asleep" is grouped into light, the least-specific asleep
		// category (documented assumption).
		return sleepStageLight, true
	}
	return 0, false
}

// parseSleepWireInstant parses one assumed instant: an explicit-offset
// RFC3339 string (nanosecond-capable) or epoch millis. Timezone-less strings
// are rejected — they are never interpreted as Chicago.
func parseSleepWireInstant(rfc3339 string, millis flexibleNumber) (time.Time, bool) {
	if s := strings.TrimSpace(rfc3339); s != "" {
		if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
			return t, true
		}
		// Same second-precision Z fallback the steps/HR fetchers accept.
		if t, err := time.Parse("2006-01-02T15:04:05Z", s); err == nil {
			return t, true
		}
		return time.Time{}, false
	}
	if raw := strings.TrimSpace(string(millis)); raw != "" {
		if ms, err := strconv.ParseFloat(raw, 64); err == nil {
			return time.UnixMilli(int64(ms)), true
		}
	}
	return time.Time{}, false
}

// sleepStageMinutes computes one stage's contribution in minutes. Interval
// stages are clipped to the parent session; a stage entirely outside the
// session contributes nothing. ok=false means the stage supplied no usable
// value (skipped with a diagnostic). A non-nil error means the supplied value
// is malformed (reversed interval, negative/nonfinite duration) and
// invalidates the whole session rather than overwriting good totals with
// invented values.
func sleepStageMinutes(stage googleHealthSleepStageWire, sessStart, sessEnd time.Time) (minutes float64, ok bool, err error) {
	hasInterval := strings.TrimSpace(stage.StartTime) != "" || strings.TrimSpace(stage.EndTime) != "" ||
		strings.TrimSpace(string(stage.StartTimeMillis)) != "" || strings.TrimSpace(string(stage.EndTimeMillis)) != ""
	if hasInterval {
		start, okStart := parseSleepWireInstant(stage.StartTime, stage.StartTimeMillis)
		end, okEnd := parseSleepWireInstant(stage.EndTime, stage.EndTimeMillis)
		if !okStart || !okEnd {
			return 0, false, fmt.Errorf("stage %q has an unparseable interval", string(stage.Stage))
		}
		if !end.After(start) {
			return 0, false, fmt.Errorf("stage %q has a reversed/empty interval", string(stage.Stage))
		}
		// Clip to the parent session; never count time outside it.
		if start.Before(sessStart) {
			start = sessStart
		}
		if end.After(sessEnd) {
			end = sessEnd
		}
		if !end.After(start) {
			// Entirely outside the session: contributes zero.
			return 0, true, nil
		}
		return end.Sub(start).Minutes(), true, nil
	}
	raw := strings.TrimSpace(string(stage.DurationMin))
	if raw == "" {
		raw = strings.TrimSpace(string(stage.Minutes))
	}
	if raw == "" {
		return 0, false, nil
	}
	v, err := strconv.ParseFloat(raw, 64)
	if err != nil {
		return 0, false, fmt.Errorf("stage %q has an unparseable duration %q", string(stage.Stage), raw)
	}
	if v < 0 || isNaN64(v) {
		return 0, false, fmt.Errorf("stage %q has a negative/nonfinite duration %q", string(stage.Stage), raw)
	}
	return v, true, nil
}

func isNaN64(v float64) bool {
	return v != v
}

// inferSleepNap classifies a session as a daytime nap when determinable:
// the whole session lies inside the local (America/Chicago) daytime window
// [10:00, 18:00) and lasts at most 4 hours. Otherwise the classification is
// unknown (SQL NULL) — never inferred false. This inference is required by
// the collector task spec (a deliberate, documented deviation from design
// doc §5.3, which prefers NULL-only).
func inferSleepNap(start, end time.Time, durationMin float64) *bool {
	loc, err := chicagoLocation()
	if err != nil {
		return nil
	}
	localStart := start.In(loc)
	localEnd := end.In(loc)
	dayStart := time.Date(localStart.Year(), localStart.Month(), localStart.Day(), 10, 0, 0, 0, loc)
	dayEnd := time.Date(localStart.Year(), localStart.Month(), localStart.Day(), 18, 0, 0, 0, loc)
	if !localStart.Before(dayStart) && localEnd.Before(dayEnd) && durationMin <= 240 {
		v := true
		return &v
	}
	return nil
}

// normalizeGoogleHealthSleepSession converts one raw provider data point into
// the provider-neutral NormalizedSleepSession: full UTC session bounds
// (never bucketed/truncated), elapsed duration in minutes, nullable stage
// totals, nullable nap classification, and the canonical payload hash.
// A malformed entry returns an error and is counted invalid by the caller.
func normalizeGoogleHealthSleepSession(raw json.RawMessage) (NormalizedSleepSession, error) {
	var dp googleHealthSleepDataPoint
	if err := json.Unmarshal(raw, &dp); err != nil {
		return NormalizedSleepSession{}, fmt.Errorf("sleep session: decode: %w", err)
	}

	sess := dp.Sleep.Session
	// Direct-at-sleep-level fallbacks when "session" is absent. Each field
	// falls back individually so a present session-level value (e.g. millis
	// bounds) is never clobbered by an absent sleep-level one.
	if strings.TrimSpace(sess.StartTime) == "" && strings.TrimSpace(dp.Sleep.StartTime) != "" {
		sess.StartTime = dp.Sleep.StartTime
	}
	if strings.TrimSpace(string(sess.StartTimeMillis)) == "" && strings.TrimSpace(string(dp.Sleep.StartTimeMillis)) != "" {
		sess.StartTimeMillis = dp.Sleep.StartTimeMillis
	}
	if strings.TrimSpace(sess.EndTime) == "" && strings.TrimSpace(dp.Sleep.EndTime) != "" {
		sess.EndTime = dp.Sleep.EndTime
	}
	if strings.TrimSpace(string(sess.EndTimeMillis)) == "" && strings.TrimSpace(string(dp.Sleep.EndTimeMillis)) != "" {
		sess.EndTimeMillis = dp.Sleep.EndTimeMillis
	}
	// A present primary interval is authoritative: malformed real API bounds
	// must not be hidden by a legacy fallback from the same record.
	if dp.Sleep.Interval != nil {
		sess = *dp.Sleep.Interval
	}

	start, okStart := parseSleepWireInstant(sess.StartTime, sess.StartTimeMillis)
	end, okEnd := parseSleepWireInstant(sess.EndTime, sess.EndTimeMillis)
	if !okStart || !okEnd {
		return NormalizedSleepSession{}, errors.New("sleep session: missing or unparseable session bounds")
	}
	start, end = start.UTC(), end.UTC()
	if !end.After(start) {
		return NormalizedSleepSession{}, errors.New("sleep session: end not strictly after start")
	}
	// duration_min is the elapsed session interval, preserved even when
	// stage data is absent.
	durationMin := end.Sub(start).Minutes()

	// Stage totals: sum elapsed minutes per category, dedupe exact duplicate
	// interval entries, clip intervals to the session, and keep unknown
	// categories NULL.
	var totals [sleepStageCategoryCount]float64
	var seen [sleepStageCategoryCount]bool
	seenIntervals := map[string]bool{}
	unknownLogged := false
	for _, stage := range dp.Sleep.Stages {
		if strings.TrimSpace(string(stage.Type)) != "" {
			stage.Stage = stage.Type
		}
		category, known := sleepStageCategoryOf(stage.Stage)
		if !known {
			if !unknownLogged {
				log.Printf("[GoogleHealth] Sleep: skipping unknown stage type %q (session totals stay unknown for that category)", string(stage.Stage))
				unknownLogged = true
			}
			continue
		}
		minutes, ok, err := sleepStageMinutes(stage, start, end)
		if err != nil {
			return NormalizedSleepSession{}, fmt.Errorf("sleep session: %v", err)
		}
		if !ok {
			continue
		}
		// Dedupe exact duplicate interval entries so the same stage reported
		// twice is never double-counted.
		intervalKey := fmt.Sprintf("%d|%s|%s|%s|%s", category,
			strings.TrimSpace(stage.StartTime), strings.TrimSpace(stage.EndTime),
			strings.TrimSpace(string(stage.StartTimeMillis)), strings.TrimSpace(string(stage.EndTimeMillis)))
		if intervalKey != fmt.Sprintf("%d||||", category) && seenIntervals[intervalKey] {
			continue
		}
		seenIntervals[intervalKey] = true
		totals[category] += minutes
		seen[category] = true
	}

	// Combined known stage totals must not exceed the elapsed session
	// interval beyond a numerical tolerance (catches double-counting).
	var knownSum float64
	for c := sleepStageCategory(0); c < sleepStageCategoryCount; c++ {
		if seen[c] {
			knownSum += totals[c]
		}
	}
	if knownSum > durationMin+0.000001 {
		return NormalizedSleepSession{}, fmt.Errorf("sleep session: combined stage totals %.6f exceed elapsed duration %.6f", knownSum, durationMin)
	}

	session := NormalizedSleepSession{
		Source:      "google_health",
		StartUTC:    start,
		EndUTC:      end,
		DurationMin: durationMin,
	}
	if id := strings.TrimSpace(dp.Name); id != "" {
		session.ExternalID = &id
	} else if id := strings.TrimSpace(dp.Sleep.Metadata.ExternalID); id != "" {
		session.ExternalID = &id
	} else if id := strings.TrimSpace(sess.ExternalID); id != "" {
		idCopy := id
		session.ExternalID = &idCopy
	} else if id := strings.TrimSpace(sess.ID); id != "" {
		idCopy := id
		session.ExternalID = &idCopy
	}
	if seen[sleepStageDeep] {
		v := totals[sleepStageDeep]
		session.DeepMin = &v
	}
	if seen[sleepStageLight] {
		v := totals[sleepStageLight]
		session.LightMin = &v
	}
	if seen[sleepStageREM] {
		v := totals[sleepStageREM]
		session.REMMin = &v
	}
	if seen[sleepStageAwake] {
		v := totals[sleepStageAwake]
		session.AwakeMin = &v
	}
	session.IsNap = dp.Sleep.Metadata.Nap
	if session.IsNap == nil {
		session.IsNap = inferSleepNap(start, end, durationMin)
	}

	hash, err := sleepSessionPayloadHash(session)
	if err != nil {
		return NormalizedSleepSession{}, err
	}
	session.PayloadHash = hash
	return session, nil
}

// FetchSleepSessions retrieves raw sleep session data points over
// [since, until) using the existing authenticated client, base URL, and
// rate limiter — the same request mechanics as the steps/HR fetchers: one
// encoded filter, identical UTC bounds on every page, pageSize, pageToken on
// subsequent requests, HTTP 200 checking, body close on every iteration, and
// propagated read/decode/status errors. Unlike the older fetchers, it honors
// nextPageToken even on an empty intermediate page and fails on a repeated
// token instead of looping forever. All HTTP work finishes before any DB
// transaction begins.
func (c *GoogleHealthClient) FetchSleepSessions(since, until time.Time) ([]json.RawMessage, FetchStats, error) {
	if !googleHealthSleepEnabled() {
		return nil, FetchStats{}, nil
	}
	if !c.sleepScopeGranted {
		return nil, FetchStats{}, errGoogleSleepScopeNotGranted
	}
	var stats FetchStats
	var raws []json.RawMessage
	pageToken := ""
	seenTokens := map[string]bool{}

	for {
		// Discovery documents a sleep-specific END-time filter.
		filterStr := fmt.Sprintf(`sleep.interval.end_time >= "%s" AND sleep.interval.end_time < "%s"`,
			since.Format(time.RFC3339), until.Format(time.RFC3339))

		query := url.Values{}
		query.Set("filter", filterStr)
		query.Set("pageSize", "25")
		if pageToken != "" {
			query.Set("pageToken", pageToken)
		}

		endpoint := fmt.Sprintf("%s/users/me/dataTypes/sleep/dataPoints?%s", c.apiBase(), query.Encode())

		_ = c.limiter.Wait(context.Background())

		resp, err := c.client.Get(endpoint)
		if err != nil {
			return raws, stats, fmt.Errorf("sleep API request failed: %v", err)
		}

		body, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		if err != nil {
			return raws, stats, fmt.Errorf("sleep API: failed reading response body (status %d): %v", resp.StatusCode, err)
		}

		if resp.StatusCode != 200 {
			return raws, stats, fmt.Errorf("sleep API returned %d: %s", resp.StatusCode, string(body))
		}

		var res googleHealthSleepListResponse
		if err := json.Unmarshal(body, &res); err != nil {
			return raws, stats, fmt.Errorf("failed to parse sleep response: %v", err)
		}

		stats.Raw += len(res.DataPoints)
		raws = append(raws, res.DataPoints...)

		if res.NextPageToken == "" {
			break
		}
		if seenTokens[res.NextPageToken] {
			return raws, stats, errors.New("sleep API returned a repeated page token; refusing to loop forever")
		}
		seenTokens[res.NextPageToken] = true
		pageToken = res.NextPageToken
	}

	return raws, stats, nil
}

// FetchAndStoreSleepSessions fetches, normalizes, and persists sleep
// sessions for the logical window [since, until). The actual query bounds
// are the sleep-only 48-hour-expanded window (see sleepQueryWindow); the
// expanded bounds are what get logged, and persisted sessions are never
// truncated back to the logical window. Emits ONE concise ingestion line in
// the exact existing HR format (only the stream label differs):
//
//	[GoogleHealth] Sleep %s..%s: raw=%d parsed=%d invalid=%d unchanged=%d written=%d
//
// Counter semantics match the HR/steps ingestion: raw = provider entries
// before normalization; parsed = valid normalized sessions (including
// already-stored ones); invalid = rejected/deferred malformed or unfinished
// entries; unchanged = persisted canonical content did not change; written =
// committed inserts/updates. On a fully successful attempt raw = parsed +
// invalid and parsed = unchanged + written.
func (c *GoogleHealthClient) FetchAndStoreSleepSessions(since, until time.Time) (stats FetchStats, retErr error) {
	if !googleHealthSleepEnabled() {
		return stats, nil
	}
	if !c.sleepScopeGranted {
		return stats, errGoogleSleepScopeNotGranted
	}
	query := sleepQueryWindow(TimeRange{Start: since, End: until})
	// Exactly one summary per completed network/storage attempt, including
	// failures. Permission/gate skips are not attempted fetches.
	defer func() {
		outcome := "ok"
		if retErr != nil {
			outcome = "error"
		}
		log.Printf("[GoogleHealth] Sleep %s..%s: raw=%d parsed=%d invalid=%d unchanged=%d written=%d outcome=%s",
			query.Start.Format(time.RFC3339), query.End.Format(time.RFC3339),
			stats.Raw, stats.Parsed, stats.Invalid, stats.Unchanged, stats.Written, outcome)
	}()

	raws, fetchStats, err := c.FetchSleepSessions(query.Start, query.End)
	stats.Raw = fetchStats.Raw
	if err != nil {
		return stats, err
	}

	invalidLogged := 0
	sessions := make([]NormalizedSleepSession, 0, len(raws))
	for _, raw := range raws {
		session, err := normalizeGoogleHealthSleepSession(raw)
		if err != nil {
			stats.Invalid++
			if invalidLogged < 3 {
				log.Printf("[GoogleHealth] Sleep invalid session: %v", err)
			}
			invalidLogged++
			continue
		}
		// Defer unfinished records: a completed session must end no later
		// than the frozen fetch upper bound. Never synthesize an end time or
		// truncate the stored session to a poll/day boundary.
		if session.EndUTC.After(query.End) {
			stats.Invalid++
			if invalidLogged < 3 {
				log.Printf("[GoogleHealth] Sleep invalid session: end %s is after the fetch upper bound %s (unfinished; deferred)",
					dbschema.CanonicalUTC(session.EndUTC), dbschema.CanonicalUTC(query.End))
			}
			invalidLogged++
			continue
		}
		stats.Parsed++
		sessions = append(sessions, session)
	}

	written, unchanged, err := persistSleepSessions(context.Background(), c.db, sessions, time.Now())
	if err != nil {
		// Uncommitted writes are zero; a later poll/backfill retries.
		return stats, fmt.Errorf("sleep persist: %w", err)
	}
	stats.Written = written
	stats.Unchanged = unchanged

	return stats, nil
}

// BackfillSleepSessions fetches and stores sleep sessions for the specified
// number of Chicago calendar days ending today, mirroring Backfill(): every
// day is processed despite individual failures, zero-length exact-midnight
// chunks are skipped, each chunk's query bounds get the sleep-only 48-hour
// expansion, and per-day errors are joined. Sleep backfill is independent of
// the activity backfill's success condition.
func (c *GoogleHealthClient) BackfillSleepSessions(days int) error {
	if !googleHealthSleepEnabled() {
		return nil
	}
	if !c.sleepScopeGranted {
		return errGoogleSleepScopeNotGranted
	}
	loc, err := chicagoLocation()
	if err != nil {
		return fmt.Errorf("[GoogleHealth] sleep backfill: %v", err)
	}

	now := time.Now()
	chunks := dayChunks(now, days, loc)

	var errs []error
	for i, chunk := range chunks {
		// Skip zero-length exact-midnight chunks for sleep.
		if !chunk.End.After(chunk.Start) {
			continue
		}
		dayNum := i + 1
		// Convert to UTC only at the API boundary.
		chunkStart, chunkEnd := chunk.Start.UTC(), chunk.End.UTC()

		log.Printf("[GoogleHealth] sleep backfill day %d/%d %s → %s",
			dayNum, len(chunks), chunk.Start.Format(time.RFC3339), chunk.End.Format(time.RFC3339))

		if _, err := c.FetchAndStoreSleepSessions(chunkStart, chunkEnd); err != nil {
			log.Printf("[GoogleHealth] Sleep backfill error for %s (day %d/%d): %v",
				chunk.Start.Format("2006-01-02"), dayNum, len(chunks), err)
			errs = append(errs, fmt.Errorf("day %s sleep: %w", chunk.Start.Format("2006-01-02"), err))
		}

		// Small delay between days to be polite to the API.
		time.Sleep(500 * time.Millisecond)
	}

	return errors.Join(errs...)
}

// pollSleepWindowFetch runs the sleep fetch over one logical polling window,
// converting boundaries to UTC at the API boundary (the 48-hour expansion
// happens inside FetchAndStoreSleepSessions). GOOGLE_HEALTH_SLEEP=0 disables it;
// a sleep failure is logged independently and never escapes in a way that
// could suppress the next activity poll.
func pollSleepWindowFetch(client *GoogleHealthClient, window TimeRange) {
	if !client.sleepCollectionEnabled() {
		return
	}
	since, until := window.Start.UTC(), window.End.UTC()
	if _, err := client.FetchAndStoreSleepSessions(since, until); err != nil {
		log.Printf("[GoogleHealth] Sleep fetch error: %v", err)
	}
}
