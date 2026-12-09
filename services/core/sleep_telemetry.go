package main

// Core sleep telemetry: strict range readers and the trailing-24h summary
// (design doc §6.1/§7).
//
// GUARDRAILS (docs/SLEEP_CONTEXT_TELEMETRY_DESIGN.md §1/§7):
//   - Observational only: nothing in this file feeds the model, EnKF,
//     optimizer, MPC, evaluation scoring, or the inferred Sleep Sabotage
//     score in bio_stats.go.
//   - Nullable stage totals and nap classification stay SQL NULL in storage
//     and null in JSON; an explicit zero/false is preserved as zero/false.
//     Unknown is never coerced to zero.
//   - The internal payload_hash column is never exposed in public JSON.
//   - Summary duration is the UNION of clipped session intervals (elapsed
//     recorded session time, including awake portions), so overlapping or
//     fragmented rows are never double-counted. It is not a measured
//     time-asleep estimate, and no fabricated trailing stage breakdown exists.
//   - Range comparisons use the fixed canonical text bounds (nine fractional
//     digits, trailing Z), never SQLite datetime() conversion, which would
//     lose fractional precision.

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sort"
	"time"

	"betadaemon/pkg/dbschema"
)

// sleepContextCanonicalLayout matches CanonicalUTC output exactly.
const sleepContextCanonicalLayout = "2006-01-02T15:04:05.000000000Z07:00"

// parseCanonicalUTC parses a CanonicalUTC timestamp. Corrupted stored bounds
// surface as errors; they are never silently skipped.
func parseCanonicalUTC(s string) (time.Time, error) {
	t, err := time.Parse(sleepContextCanonicalLayout, s)
	if err != nil {
		return time.Time{}, fmt.Errorf("parse canonical UTC timestamp %q: %w", s, err)
	}
	return t.UTC(), nil
}

// SleepSession is one stored sleep_sessions row. Nullable columns are
// pointers so SQL NULL (unknown) stays distinct from an explicit zero/false,
// and they are serialized as null rather than omitted. Timestamps are the
// stored canonical fixed-width UTC strings.
type SleepSession struct {
	ID          int      `json:"id"`
	Source      string   `json:"source"`
	ExternalID  *string  `json:"external_id"`
	StartUTC    string   `json:"start_utc"`
	EndUTC      string   `json:"end_utc"`
	DurationMin float64  `json:"duration_min"`
	DeepMin     *float64 `json:"deep_min"`
	LightMin    *float64 `json:"light_min"`
	REMMin      *float64 `json:"rem_min"`
	AwakeMin    *float64 `json:"awake_min"`
	IsNap       *bool    `json:"is_nap"`
	CreatedAt   string   `json:"created_at"`
	UpdatedAt   string   `json:"updated_at"`
}

// scanSleepSession reads one row preserving SQL NULLs.
func scanSleepSession(scanner interface{ Scan(...interface{}) error }) (SleepSession, error) {
	var s SleepSession
	var externalID sql.NullString
	var deep, light, rem, awake sql.NullFloat64
	var isNap sql.NullInt64
	err := scanner.Scan(
		&s.ID, &s.Source, &externalID, &s.StartUTC, &s.EndUTC, &s.DurationMin,
		&deep, &light, &rem, &awake, &isNap,
		&s.CreatedAt, &s.UpdatedAt,
	)
	if err != nil {
		return SleepSession{}, err
	}
	if externalID.Valid {
		v := externalID.String
		s.ExternalID = &v
	}
	if deep.Valid {
		v := deep.Float64
		s.DeepMin = &v
	}
	if light.Valid {
		v := light.Float64
		s.LightMin = &v
	}
	if rem.Valid {
		v := rem.Float64
		s.REMMin = &v
	}
	if awake.Valid {
		v := awake.Float64
		s.AwakeMin = &v
	}
	if isNap.Valid {
		v := isNap.Int64 == 1 // 0/1/NULL -> false/true/null
		s.IsNap = &v
	}
	return s, nil
}

const sleepSessionColumns = `id, source, external_id, start_utc, end_utc, duration_min,
	deep_min, light_min, rem_min, awake_min, is_nap, created_at, updated_at`

// ReadSleepSessionsRange returns stored sessions overlapping the half-open
// range [start, end): a session overlaps when its start is before the range
// end and its end is after the range start. Full stored intervals are
// returned, never clipped records. An empty source filter means all sources.
// Rows are ordered by start_utc descending, then id descending. Query, scan,
// and iteration errors are returned, never collapsed into an empty list.
func ReadSleepSessionsRange(ctx context.Context, conn *sql.DB, start, end time.Time, source string) ([]SleepSession, error) {
	if conn == nil {
		return nil, errors.New("sleep telemetry: no database connection")
	}
	if !end.After(start) {
		return nil, errors.New("sleep telemetry: end must be after start")
	}
	if source != "" && source != "google_health" && source != "manual" {
		return nil, fmt.Errorf("sleep telemetry: unsupported source filter %q", source)
	}

	query := `SELECT ` + sleepSessionColumns + ` FROM sleep_sessions
		WHERE start_utc < ? AND end_utc > ?`
	args := []interface{}{dbschema.CanonicalUTC(end), dbschema.CanonicalUTC(start)}
	if source != "" {
		query += ` AND source = ?`
		args = append(args, source)
	}
	query += ` ORDER BY start_utc DESC, id DESC`

	rows, err := conn.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("sleep sessions range query: %w", err)
	}
	defer rows.Close()

	var out []SleepSession
	for rows.Next() {
		s, err := scanSleepSession(rows)
		if err != nil {
			return nil, fmt.Errorf("sleep sessions scan: %w", err)
		}
		out = append(out, s)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("sleep sessions iteration: %w", err)
	}
	return out, nil
}

// SleepSummary is the trailing-window sleep summary contract (design §7.2),
// plus the convenience total_min and per-session breakdown. Empty data
// returns data_available=false with null totals and zero counts; it never
// asserts the person slept zero minutes or that collection was healthy.
type SleepSummary struct {
	StartUTC            string         `json:"start_utc"`
	EndUTC              string         `json:"end_utc"`
	DataAvailable       bool           `json:"data_available"`
	TotalDurationMin    *float64       `json:"total_duration_min"`
	TotalMin            *float64       `json:"total_min"`
	DurationBasis       string         `json:"duration_basis"`
	SessionCount        int            `json:"session_count"`
	NapCount            int            `json:"nap_count"`
	UnclassifiedCount   int            `json:"unclassified_count"`
	LatestEndUTC        *string        `json:"latest_end_utc"`
	OverlapDeduplicated bool           `json:"overlap_deduplicated"`
	Sessions            []SleepSession `json:"sessions"`
}

// SummarizeSleepSessions computes the overlap-deduplicated summary for the
// half-open window [start, end) from the supplied overlapping sessions:
//
//  1. Working copies of each interval are clipped to the window bounds;
//     stored sessions, stage totals, and full-session durations are not
//     modified.
//  2. Clipped intervals are sorted and their UNION duration is computed in
//     nanoseconds, then converted to fractional minutes. Every fragment and
//     nap counts, regardless of nap classification; overlapping rows are
//     never double-counted.
//  3. session_count counts overlapping stored records; nap_count counts
//     explicit true; unclassified_count counts null nap classification.
//     overlap_deduplicated is true when the unmerged clipped durations
//     exceed their union.
func SummarizeSleepSessions(sessions []SleepSession, start, end time.Time) (SleepSummary, error) {
	summary := SleepSummary{
		StartUTC:      dbschema.CanonicalUTC(start),
		EndUTC:        dbschema.CanonicalUTC(end),
		DurationBasis: "session_intervals",
		Sessions:      []SleepSession{},
	}
	if !end.After(start) {
		return summary, errors.New("sleep summary: end must be after start")
	}
	if len(sessions) == 0 {
		return summary, nil
	}

	winStartNs := start.UTC().UnixNano()
	winEndNs := end.UTC().UnixNano()

	type clippedInterval struct {
		start, end int64 // nanoseconds, clipped to the window
	}
	var intervals []clippedInterval
	var unmergedNs int64
	latestClippedEndNs := int64(-1)
	var overlapping []SleepSession

	for _, s := range sessions {
		sessStart, err := parseCanonicalUTC(s.StartUTC)
		if err != nil {
			return summary, err
		}
		sessEnd, err := parseCanonicalUTC(s.EndUTC)
		if err != nil {
			return summary, err
		}
		lo, hi := sessStart.UnixNano(), sessEnd.UnixNano()
		if lo < winStartNs {
			lo = winStartNs
		}
		if hi > winEndNs {
			hi = winEndNs
		}
		if hi <= lo {
			continue // does not actually overlap the half-open window
		}
		intervals = append(intervals, clippedInterval{lo, hi})
		unmergedNs += hi - lo
		if hi > latestClippedEndNs {
			latestClippedEndNs = hi
		}
		overlapping = append(overlapping, s)

		summary.SessionCount++
		if s.IsNap != nil {
			if *s.IsNap {
				summary.NapCount++
			}
		} else {
			summary.UnclassifiedCount++
		}
	}

	if len(intervals) == 0 {
		return summary, nil
	}

	sort.Slice(intervals, func(i, j int) bool {
		if intervals[i].start != intervals[j].start {
			return intervals[i].start < intervals[j].start
		}
		return intervals[i].end < intervals[j].end
	})

	unionNs := int64(0)
	curStart, curEnd := intervals[0].start, intervals[0].end
	for _, iv := range intervals[1:] {
		if iv.start > curEnd {
			unionNs += curEnd - curStart
			curStart, curEnd = iv.start, iv.end
		} else if iv.end > curEnd {
			curEnd = iv.end
		}
	}
	unionNs += curEnd - curStart

	totalMin := float64(unionNs) / 60e9 // nanoseconds -> minutes
	summary.DataAvailable = true
	summary.TotalDurationMin = &totalMin
	summary.TotalMin = &totalMin
	summary.OverlapDeduplicated = unmergedNs > unionNs
	latestEnd := time.Unix(0, latestClippedEndNs).UTC()
	latestEndStr := dbschema.CanonicalUTC(latestEnd)
	summary.LatestEndUTC = &latestEndStr
	summary.Sessions = overlapping
	return summary, nil
}

// GetSleepSummary24h reads all stored sources overlapping the trailing 24
// elapsed hours ending at `at` and summarizes them. The anchor denotes a
// fixed 24 elapsed hours, not a calendar day.
func GetSleepSummary24h(ctx context.Context, conn *sql.DB, at time.Time) (SleepSummary, error) {
	if conn == nil {
		return SleepSummary{}, errors.New("sleep summary: no database connection")
	}
	end := at.UTC()
	start := end.Add(-24 * time.Hour)
	sessions, err := ReadSleepSessionsRange(ctx, conn, start, end, "")
	if err != nil {
		return SleepSummary{}, err
	}
	return SummarizeSleepSessions(sessions, start, end)
}

// ResolveDailyWakeTimeFromSessions determines the causal morning wake timestamp
// for the local calendar day of `at` from stored sleep_sessions. It merges
// fragments within a 90-minute gap, excludes standalone daytime naps (all spans
// marked is_nap == true and starting in [10:00, 20:00) local time), and
// selects the qualifying episode ending in [03:00, min(14:00, at)] local time
// whose total merged sleep duration is >= 60 minutes. When loc is nil it falls
// back to defaultResidualLocation() so UTC containers preserve local wake times.
// Returns nil when the user is still asleep or no qualifying wake event exists.
func ResolveDailyWakeTimeFromSessions(sessions []SleepSession, at time.Time, loc *time.Location) *time.Time {
	if at.IsZero() || len(sessions) == 0 {
		return nil
	}
	if loc == nil {
		loc = defaultResidualLocation()
	}
	atUTC := at.UTC()
	localAt := atUTC.In(loc)
	dayStart := time.Date(localAt.Year(), localAt.Month(), localAt.Day(), 0, 0, 0, 0, loc)
	wakeMin := dayStart.Add(3 * time.Hour).UTC()
	wakeMax := dayStart.Add(14 * time.Hour).UTC()
	if atUTC.Before(wakeMin) {
		return nil
	}
	if atUTC.Before(wakeMax) {
		wakeMax = atUTC
	}

	type sleepSpan struct {
		start time.Time
		end   time.Time
		isNap bool
	}
	spans := make([]sleepSpan, 0, len(sessions))
	for _, s := range sessions {
		st, err := parseCanonicalUTC(s.StartUTC)
		if err != nil {
			continue
		}
		en, err := parseCanonicalUTC(s.EndUTC)
		if err != nil || !en.After(st) {
			continue
		}
		isNap := s.IsNap != nil && *s.IsNap
		localStartHour := st.In(loc).Hour()
		isStandaloneDaytimeNap := isNap && localStartHour >= 10 && localStartHour < 20
		// Strict causality: only sessions that have concluded by `at` can define a
		// wake event; if a non-daytime-nap session is currently in progress, return nil.
		if en.After(atUTC) {
			if !st.After(atUTC) && !isStandaloneDaytimeNap {
				return nil
			}
			continue
		}
		spans = append(spans, sleepSpan{start: st, end: en, isNap: isNap})
	}
	if len(spans) == 0 {
		return nil
	}

	sort.Slice(spans, func(i, j int) bool {
		if !spans[i].start.Equal(spans[j].start) {
			return spans[i].start.Before(spans[j].start)
		}
		return spans[i].end.Before(spans[j].end)
	})

	const maxGap = 90 * time.Minute
	const minSleepDur = 60 * time.Minute

	type sleepEpisode struct {
		start  time.Time
		end    time.Time
		allNap bool
	}
	episodes := []sleepEpisode{{start: spans[0].start, end: spans[0].end, allNap: spans[0].isNap}}
	for _, sp := range spans[1:] {
		last := &episodes[len(episodes)-1]
		if !sp.start.After(last.end.Add(maxGap)) {
			if sp.end.After(last.end) {
				last.end = sp.end
			}
			last.allNap = last.allNap && sp.isNap
		} else {
			episodes = append(episodes, sleepEpisode{start: sp.start, end: sp.end, allNap: sp.isNap})
		}
	}

	var bestWake *time.Time
	for _, ep := range episodes {
		if ep.end.Sub(ep.start) < minSleepDur {
			continue
		}
		// Ignore standalone daytime naps; overnight/early-morning fragments marked
		// is_nap=1 by Fitbit/Google Health (<3h chunks) remain eligible.
		startHour := ep.start.In(loc).Hour()
		if ep.allNap && startHour >= 10 && startHour < 20 {
			continue
		}
		if ep.end.Before(wakeMin) || ep.end.After(wakeMax) {
			continue
		}
		if bestWake == nil || ep.end.After(*bestWake) {
			w := ep.end.UTC()
			bestWake = &w
		}
	}
	return bestWake
}

// QuerySleepSessionsForReplay reads stored sleep sessions overlapping [start-24h, end)
// for causal wake-time resolution during EnKF replay, returning nil gracefully if the
// database or sleep_sessions table is unavailable.
func QuerySleepSessionsForReplay(conn *sql.DB, start, end time.Time) []SleepSession {
	if conn == nil || !end.After(start) {
		return nil
	}
	sessions, err := ReadSleepSessionsRange(context.Background(), conn, start.Add(-24*time.Hour), end, "")
	if err != nil {
		return nil
	}
	return sessions
}
