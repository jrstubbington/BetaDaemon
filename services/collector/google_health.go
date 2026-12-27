package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"golang.org/x/time/rate"
)

const healthAPIBase = "https://health.googleapis.com/v4"

// TimeRange is a half-open time interval [Start, End).
type TimeRange struct {
	Start time.Time
	End   time.Time
}

// chicagoLocation returns the America/Chicago time zone (CST/CDT), loading it
// from the system tz database rather than using a fixed UTC-6 offset.
func chicagoLocation() (*time.Location, error) {
	loc, err := time.LoadLocation("America/Chicago")
	if err != nil {
		return nil, fmt.Errorf("failed to load America/Chicago timezone: %v", err)
	}
	return loc, nil
}

// dayChunks splits the last `days` Chicago calendar days (ending today) into
// contiguous half-open chunks [Start, End). The final chunk is today's partial
// day, ending exactly at `now`. Chunks are computed with time.AddDate so DST
// transitions yield 23h/25h days instead of drifting by a fixed 24h offset.
//
// The returned slices have exactly `days` entries whenever `now` is on a real
// calendar day (always), so the last chunk's date label is "day days/days".
func dayChunks(now time.Time, days int, loc *time.Location) []TimeRange {
	if days < 1 {
		days = 1
	}
	local := now.In(loc)
	y, m, d := local.Date()
	todayStart := time.Date(y, m, d, 0, 0, 0, 0, loc)
	start := todayStart.AddDate(0, 0, -(days - 1))

	// Count-driven loop: always emit exactly `days` contiguous half-open
	// chunks, even when `now` is exactly local midnight (in which case the
	// final chunk is zero-length [midnight, midnight) and still present, so
	// the last chunk's date label is "day days/days" = today).
	chunks := make([]TimeRange, 0, days)
	for i := 0; i < days; i++ {
		chunkStart := start.AddDate(0, 0, i)
		chunkEnd := chunkStart.AddDate(0, 0, 1)
		if chunkEnd.After(now) {
			chunkEnd = now
		}
		chunks = append(chunks, TimeRange{Start: chunkStart, End: chunkEnd})
	}
	return chunks
}

// pollWindow returns the rolling poll interval [now-lookback, now), ending
// exactly at `now`.
func pollWindow(now time.Time, lookback time.Duration) TimeRange {
	return TimeRange{Start: now.Add(-lookback), End: now}
}

// todayWindow returns [Chicago midnight today, now] so late-uploaded points
// from earlier in the local day are recovered.
func todayWindow(now time.Time, loc *time.Location) TimeRange {
	local := now.In(loc)
	y, m, d := local.Date()
	return TimeRange{Start: time.Date(y, m, d, 0, 0, 0, 0, loc), End: now}
}

// activityCatchUpLookback matches sleepQueryExpansion (48h) so delayed
// watch-to-phone HR and step uploads >1 day late recover without a restart.
const activityCatchUpLookback = 48 * time.Hour

// activityCatchUpWindow returns the rolling 48-hour lookback [now-48h, now)
// for periodic steps and heart-rate recovery.
func activityCatchUpWindow(now time.Time) TimeRange {
	return TimeRange{Start: now.Add(-activityCatchUpLookback), End: now}
}

// FetchStats describes the outcome of one fetch window: how many raw data
// points came back from the API, how many parsed, how many were malformed,
// how many were unchanged (already stored), and how many were written.
type FetchStats struct {
	Raw       int
	Parsed    int
	Invalid   int
	Unchanged int
	Written   int
}

// GoogleHealthClient wraps an authenticated HTTP client for the Google Health API v4.
type GoogleHealthClient struct {
	client  *http.Client
	db      *sql.DB
	limiter *rate.Limiter
	// baseURL is the API root; injectable so tests can point the client at an
	// httptest server. Defaults to healthAPIBase in NewGoogleHealthClient.
	baseURL string
	// Derived from the granted token scopes, never the requested scope list.
	sleepScopeGranted bool
}

// NewGoogleHealthClient creates a client using stored OAuth2 tokens.
func NewGoogleHealthClient(database *sql.DB) (*GoogleHealthClient, error) {
	client, token, err := getGoogleHTTPClientAndToken()
	if err != nil {
		return nil, fmt.Errorf("failed to get Google HTTP client: %v", err)
	}

	return &GoogleHealthClient{
		client:            client,
		db:                database,
		baseURL:           healthAPIBase,
		sleepScopeGranted: googleTokenHasScope(token, scopeSleepReadonly),
		// 60 requests per minute = 1 req/sec.
		limiter: rate.NewLimiter(rate.Limit(1), 10),
	}, nil
}

// apiBase returns the configured API root, falling back to the production const.
func (c *GoogleHealthClient) apiBase() string {
	if c.baseURL == "" {
		return healthAPIBase
	}
	return c.baseURL
}

// stepsDataPoint represents a single step count data point from the Google Health API v4.
// The actual response nests interval/count under a "steps" key.
type stepsDataPoint struct {
	Steps struct {
		Interval struct {
			StartTime string `json:"startTime"`
			EndTime   string `json:"endTime"`
		} `json:"interval"`
		Count string `json:"count"` // Note: returned as string, not int
	} `json:"steps"`
}

type stepsListResponse struct {
	DataPoints    []stepsDataPoint `json:"dataPoints"`
	NextPageToken string           `json:"nextPageToken"`
}

// flexibleNumber accepts a JSON string or number and stores its textual form.
// Google Health v4 currently sends heartRate.beatsPerMinute as a quoted
// string (e.g. "89"), but we stay defensive and also tolerate a bare JSON
// number (e.g. 89) in case the wire format changes.
type flexibleNumber string

func (f *flexibleNumber) UnmarshalJSON(b []byte) error {
	s := strings.TrimSpace(string(b))
	if s == "null" || s == `""` {
		*f = ""
		return nil
	}
	if len(s) >= 2 && s[0] == '"' && s[len(s)-1] == '"' {
		var str string
		if err := json.Unmarshal(b, &str); err != nil {
			return err
		}
		*f = flexibleNumber(strings.TrimSpace(str))
		return nil
	}
	*f = flexibleNumber(s)
	return nil
}

// heartRateDataPoint represents a single heart rate data point from the Google Health API v4.
// HR is nested under "heartRate"; the real v4 key for the value is
// "beatsPerMinute" (a quoted string). The legacy "bpm" key is kept as a
// fallback for backward compatibility.
type heartRateDataPoint struct {
	HeartRate struct {
		SampleTime struct {
			PhysicalTime string `json:"physicalTime"`
		} `json:"sampleTime"`
		BeatsPerMinute flexibleNumber `json:"beatsPerMinute"`
		Bpm            flexibleNumber `json:"bpm"` // legacy fallback key
	} `json:"heartRate"`
}

type heartRateListResponse struct {
	DataPoints    []heartRateDataPoint `json:"dataPoints"`
	NextPageToken string               `json:"nextPageToken"`
}

// FetchAndStoreSteps retrieves step data from the Google Health API and stores it in 5-min buckets.
func (c *GoogleHealthClient) FetchAndStoreSteps(since, until time.Time) (FetchStats, error) {
	stats := FetchStats{}
	pageToken := ""

	for {
		// Use the correct filter string according to the discovery doc
		filterStr := fmt.Sprintf(`steps.interval.start_time >= "%s" AND steps.interval.start_time < "%s"`, since.Format(time.RFC3339), until.Format(time.RFC3339))

		query := url.Values{}
		query.Set("filter", filterStr)
		query.Set("pageSize", "10000") // Set max page size to prevent rate limits
		if pageToken != "" {
			query.Set("pageToken", pageToken)
		}

		endpoint := fmt.Sprintf("%s/users/me/dataTypes/steps/dataPoints?%s", c.apiBase(), query.Encode())

		// Respect the API rate limits
		_ = c.limiter.Wait(context.Background())

		resp, err := c.client.Get(endpoint)
		if err != nil {
			return stats, fmt.Errorf("steps API request failed: %v", err)
		}

		body, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		if err != nil {
			return stats, fmt.Errorf("steps API: failed reading response body (status %d): %v", resp.StatusCode, err)
		}

		if resp.StatusCode != 200 {
			return stats, fmt.Errorf("steps API returned %d: %s", resp.StatusCode, string(body))
		}

		var res stepsListResponse
		if err := json.Unmarshal(body, &res); err != nil {
			return stats, fmt.Errorf("failed to parse steps response: %v", err)
		}

		stats.Raw += len(res.DataPoints)

		if len(res.DataPoints) == 0 {
			break
		}

		for _, dp := range res.DataPoints {
			t, err := time.Parse(time.RFC3339, dp.Steps.Interval.StartTime)
			if err != nil {
				t, err = time.Parse("2006-01-02T15:04:05Z", dp.Steps.Interval.StartTime)
				if err != nil {
					stats.Invalid++
					continue
				}
			}

			count, err := strconv.Atoi(dp.Steps.Count)
			if err != nil {
				stats.Invalid++
				continue
			}

			stats.Parsed++

			ts := t.Truncate(5 * time.Minute).UTC().Format(time.RFC3339)

			// De-duplication logic: check if exact record already exists
			var existingSteps int
			err = c.db.QueryRow(`SELECT steps FROM activity_data WHERE timestamp = ?`, ts).Scan(&existingSteps)
			if err == nil && existingSteps == count {
				stats.Unchanged++
				continue // Already persisted with same data
			}

			_, err = c.db.Exec(`INSERT INTO activity_data (timestamp, steps)
				VALUES (?, ?) ON CONFLICT(timestamp) DO UPDATE SET steps = excluded.steps`,
				ts, count)
			if err != nil {
				log.Printf("[GoogleHealth] DB insert error: %v", err)
				continue
			}
			stats.Written++
		}

		if res.NextPageToken == "" {
			break
		}
		pageToken = res.NextPageToken
	}

	return stats, nil
}

// FetchAndStoreHeartRate retrieves heart rate data and stores averaged values in 5-min buckets.
func (c *GoogleHealthClient) FetchAndStoreHeartRate(since, until time.Time) (FetchStats, error) {
	stats := FetchStats{}
	pageToken := ""
	invalidLogged := 0

	for {
		// Use the correct filter string according to the discovery doc
		filterStr := fmt.Sprintf(`heart_rate.sample_time.physical_time >= "%s" AND heart_rate.sample_time.physical_time < "%s"`, since.Format(time.RFC3339), until.Format(time.RFC3339))

		query := url.Values{}
		query.Set("filter", filterStr)
		query.Set("pageSize", "10000") // Set max page size to prevent rate limits
		if pageToken != "" {
			query.Set("pageToken", pageToken)
		}

		endpoint := fmt.Sprintf("%s/users/me/dataTypes/heart-rate/dataPoints?%s", c.apiBase(), query.Encode())

		// Respect the API rate limits
		_ = c.limiter.Wait(context.Background())

		resp, err := c.client.Get(endpoint)
		if err != nil {
			return stats, fmt.Errorf("heart rate API request failed: %v", err)
		}

		body, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		if err != nil {
			// Body-read failures must surface, not vanish behind a zero-count success.
			return stats, fmt.Errorf("heart rate API: failed reading response body (status %d): %v", resp.StatusCode, err)
		}

		if resp.StatusCode != 200 {
			return stats, fmt.Errorf("heart rate API returned %d: %s", resp.StatusCode, string(body))
		}

		var res heartRateListResponse
		if err := json.Unmarshal(body, &res); err != nil {
			return stats, fmt.Errorf("failed to parse heart rate response: %v", err)
		}

		if len(res.DataPoints) == 0 {
			// An empty cloud result is a *successful* result, but it must never be
			// mistaken for "0 HR buckets" after a failure: log it explicitly.
			log.Printf("[GoogleHealth] HR %s..%s: status=200 raw=0 parsed=0 invalid=0 unchanged=0 written=0 (empty response body: %q)",
				since.Format(time.RFC3339), until.Format(time.RFC3339), strings.TrimSpace(string(body)))
			break
		}

		stats.Raw += len(res.DataPoints)

		for _, dp := range res.DataPoints {
			t, err := time.Parse(time.RFC3339, dp.HeartRate.SampleTime.PhysicalTime)
			if err != nil {
				t, err = time.Parse("2006-01-02T15:04:05Z", dp.HeartRate.SampleTime.PhysicalTime)
				if err != nil {
					stats.Invalid++
					if invalidLogged < 3 {
						log.Printf("[GoogleHealth] HR invalid sample: bad timestamp %q", dp.HeartRate.SampleTime.PhysicalTime)
					}
					invalidLogged++
					continue
				}
			}

			bpmRaw := dp.HeartRate.BeatsPerMinute
			if bpmRaw == "" {
				bpmRaw = dp.HeartRate.Bpm
			}
			bpm, err := strconv.ParseFloat(string(bpmRaw), 64)
			if err != nil {
				stats.Invalid++
				if invalidLogged < 3 {
					log.Printf("[GoogleHealth] HR invalid sample: bad bpm %q (beatsPerMinute=%q bpm=%q) at %s",
						bpmRaw, dp.HeartRate.BeatsPerMinute, dp.HeartRate.Bpm, dp.HeartRate.SampleTime.PhysicalTime)
				}
				invalidLogged++
				continue
			}

			stats.Parsed++

			ts := t.Truncate(5 * time.Minute).UTC().Format(time.RFC3339)

			var existingBpm float64
			err = c.db.QueryRow(`SELECT heart_rate_bpm FROM activity_data WHERE timestamp = ?`, ts).Scan(&existingBpm)
			if err == nil && existingBpm == bpm {
				stats.Unchanged++
				continue
			}

			_, err = c.db.Exec(`INSERT INTO activity_data (timestamp, heart_rate_bpm)
				VALUES (?, ?) ON CONFLICT(timestamp) DO UPDATE SET heart_rate_bpm = excluded.heart_rate_bpm`,
				ts, bpm)
			if err != nil {
				log.Printf("[GoogleHealth] DB insert error: %v", err)
				continue
			}
			stats.Written++
		}

		if res.NextPageToken == "" {
			break
		}
		pageToken = res.NextPageToken
	}

	log.Printf("[GoogleHealth] HR %s..%s: raw=%d parsed=%d invalid=%d unchanged=%d written=%d",
		since.Format(time.RFC3339), until.Format(time.RFC3339),
		stats.Raw, stats.Parsed, stats.Invalid, stats.Unchanged, stats.Written)

	return stats, nil
}

type dailyRestingHeartRateDataPoint struct {
	DataSource struct {
		Platform    string `json:"platform"`
		Application struct {
			PackageName string `json:"packageName"`
		} `json:"application"`
	} `json:"dataSource"`
	DailyRestingHeartRate struct {
		Date struct {
			Year  int `json:"year"`
			Month int `json:"month"`
			Day   int `json:"day"`
		} `json:"date"`
		BeatsPerMinute flexibleNumber `json:"beatsPerMinute"`
		Bpm            flexibleNumber `json:"bpm"`
	} `json:"dailyRestingHeartRate"`
}

type dailyRestingHeartRateListResponse struct {
	DataPoints    []dailyRestingHeartRateDataPoint `json:"dataPoints"`
	NextPageToken string                           `json:"nextPageToken"`
}

// FetchAndStoreDailyRestingHeartRate fetches Google Health v4
// daily-resting-heart-rate records for local dates in [startDate, endDateExclusive)
// (YYYY-MM-DD, using >= and < comparators) and upserts them idempotently into
// daily_resting_heart_rate. Uses the already-granted health_metrics scope.
func (c *GoogleHealthClient) FetchAndStoreDailyRestingHeartRate(startDate, endDateExclusive string) (FetchStats, error) {
	var stats FetchStats
	pageToken := ""
	invalidLogged := 0

	for {
		filterStr := fmt.Sprintf(`daily_resting_heart_rate.date >= "%s" AND daily_resting_heart_rate.date < "%s"`,
			startDate, endDateExclusive)
		query := url.Values{}
		query.Set("filter", filterStr)
		query.Set("pageSize", "100")
		if pageToken != "" {
			query.Set("pageToken", pageToken)
		}
		endpoint := fmt.Sprintf("%s/users/me/dataTypes/daily-resting-heart-rate/dataPoints?%s", c.apiBase(), query.Encode())

		_ = c.limiter.Wait(context.Background())
		resp, err := c.client.Get(endpoint)
		if err != nil {
			return stats, fmt.Errorf("daily resting heart rate API request failed: %v", err)
		}

		body, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		if err != nil {
			return stats, fmt.Errorf("daily resting heart rate API: failed reading response body (status %d): %v", resp.StatusCode, err)
		}
		if resp.StatusCode != http.StatusOK {
			return stats, fmt.Errorf("daily resting heart rate API returned %d: %s", resp.StatusCode, string(body))
		}

		var res dailyRestingHeartRateListResponse
		if err := json.Unmarshal(body, &res); err != nil {
			return stats, fmt.Errorf("failed to parse daily resting heart rate response: %v", err)
		}

		if len(res.DataPoints) == 0 {
			log.Printf("[GoogleHealth] Daily RHR %s..%s: status=200 raw=0 parsed=0 invalid=0 unchanged=0 written=0 (empty response body: %q)",
				startDate, endDateExclusive, strings.TrimSpace(string(body)))
			break
		}

		stats.Raw += len(res.DataPoints)

		for _, dp := range res.DataPoints {
			y := dp.DailyRestingHeartRate.Date.Year
			m := dp.DailyRestingHeartRate.Date.Month
			d := dp.DailyRestingHeartRate.Date.Day
			cal := time.Date(y, time.Month(m), d, 0, 0, 0, 0, time.UTC)
			if y < 1900 || m < 1 || m > 12 || d < 1 || d > 31 ||
				cal.Year() != y || int(cal.Month()) != m || cal.Day() != d {
				stats.Invalid++
				if invalidLogged < 3 {
					log.Printf("[GoogleHealth] Daily RHR invalid sample: bad date %04d-%02d-%02d", y, m, d)
				}
				invalidLogged++
				continue
			}
			dateLocal := fmt.Sprintf("%04d-%02d-%02d", y, m, d)

			bpmRaw := dp.DailyRestingHeartRate.BeatsPerMinute
			if bpmRaw == "" {
				bpmRaw = dp.DailyRestingHeartRate.Bpm
			}
			bpm, err := strconv.ParseFloat(string(bpmRaw), 64)
			if err != nil || math.IsNaN(bpm) || math.IsInf(bpm, 0) || bpm <= 0 {
				stats.Invalid++
				if invalidLogged < 3 {
					log.Printf("[GoogleHealth] Daily RHR invalid sample: bad bpm %q at %s", bpmRaw, dateLocal)
				}
				invalidLogged++
				continue
			}

			dataSource := strings.TrimSpace(dp.DataSource.Application.PackageName)
			if dataSource == "" {
				dataSource = strings.TrimSpace(dp.DataSource.Platform)
			}

			stats.Parsed++

			var existingBpm float64
			var existingSource string
			err = c.db.QueryRow(`SELECT resting_hr_bpm, data_source FROM daily_resting_heart_rate WHERE date_local = ?`, dateLocal).
				Scan(&existingBpm, &existingSource)
			if err == nil && existingBpm == bpm && existingSource == dataSource {
				stats.Unchanged++
				continue
			}

			updatedAt := time.Now().UTC().Format(time.RFC3339)
			_, err = c.db.Exec(`INSERT INTO daily_resting_heart_rate (date_local, resting_hr_bpm, data_source, updated_at_utc)
				VALUES (?, ?, ?, ?)
				ON CONFLICT(date_local) DO UPDATE SET
					resting_hr_bpm = excluded.resting_hr_bpm,
					data_source = excluded.data_source,
					updated_at_utc = excluded.updated_at_utc`,
				dateLocal, bpm, dataSource, updatedAt)
			if err != nil {
				log.Printf("[GoogleHealth] Daily RHR DB upsert error for %s: %v", dateLocal, err)
				continue
			}
			stats.Written++
		}

		if res.NextPageToken == "" {
			break
		}
		pageToken = res.NextPageToken
	}

	log.Printf("[GoogleHealth] Daily RHR %s..%s: raw=%d parsed=%d invalid=%d unchanged=%d written=%d",
		startDate, endDateExclusive,
		stats.Raw, stats.Parsed, stats.Invalid, stats.Unchanged, stats.Written)

	return stats, nil
}

// RunHeartRateProbe performs one read-only HR query over the last 7 days and
// logs the raw HTTP status and response body (truncated to ~2KB). Opt-in via
// GOOGLE_HEALTH_HR_PROBE=1; never run by default.
func (c *GoogleHealthClient) RunHeartRateProbe() {
	loc, err := chicagoLocation()
	if err != nil {
		log.Printf("[GoogleHealth] HR probe: %v", err)
		return
	}
	now := time.Now()
	chunks := dayChunks(now, 7, loc)
	first := chunks[0]
	since, until := first.Start.UTC(), first.End.UTC()
	if len(chunks) > 0 {
		last := chunks[len(chunks)-1]
		until = last.End.UTC()
	}

	filterStr := fmt.Sprintf(`heart_rate.sample_time.physical_time >= "%s" AND heart_rate.sample_time.physical_time < "%s"`,
		since.Format(time.RFC3339), until.Format(time.RFC3339))
	query := url.Values{}
	query.Set("filter", filterStr)
	query.Set("pageSize", "10000")
	endpoint := fmt.Sprintf("%s/users/me/dataTypes/heart-rate/dataPoints?%s", c.apiBase(), query.Encode())

	_ = c.limiter.Wait(context.Background())
	resp, err := c.client.Get(endpoint)
	if err != nil {
		log.Printf("[GoogleHealth] HR probe: request failed: %v", err)
		return
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		log.Printf("[GoogleHealth] HR probe: status=%d body read error: %v", resp.StatusCode, err)
		return
	}
	const maxProbe = 2048
	bodyStr := string(body)
	if len(bodyStr) > maxProbe {
		bodyStr = bodyStr[:maxProbe] + fmt.Sprintf("... (%d bytes truncated)", len(body)-maxProbe)
	}
	log.Printf("[GoogleHealth] HR probe: filter [%s .. %s) status=%d body=%s",
		since.Format(time.RFC3339), until.Format(time.RFC3339), resp.StatusCode, bodyStr)
}

// RunRecoveryMetricsProbe performs read-only GET queries over the last 7 Chicago
// days for Google Health v4 heart-rate-variability, daily-heart-rate-variability,
// and daily-resting-heart-rate using the already-granted
// health_metrics_and_measurements.readonly scope (zero OAuth changes, zero DB
// writes). Opt-in via GOOGLE_HEALTH_RECOVERY_PROBE=1; never run by default.
func (c *GoogleHealthClient) RunRecoveryMetricsProbe() {
	loc, err := chicagoLocation()
	if err != nil {
		log.Printf("[GoogleHealth] Recovery probe: %v", err)
		return
	}
	now := time.Now()
	chunks := dayChunks(now, 7, loc)
	first, last := chunks[0], chunks[len(chunks)-1]
	sinceUTC, untilUTC := first.Start.UTC(), last.End.UTC()
	startDate := first.Start.In(loc).Format("2006-01-02")
	endDateExclusive := last.Start.In(loc).AddDate(0, 0, 1).Format("2006-01-02")

	probes := []struct {
		dataType string
		filter   string
	}{
		{
			dataType: "heart-rate-variability",
			filter: fmt.Sprintf(`heart_rate_variability.sample_time.physical_time >= "%s" AND heart_rate_variability.sample_time.physical_time < "%s"`,
				sinceUTC.Format(time.RFC3339), untilUTC.Format(time.RFC3339)),
		},
		{
			dataType: "daily-heart-rate-variability",
			filter:   fmt.Sprintf(`daily_heart_rate_variability.date >= "%s" AND daily_heart_rate_variability.date < "%s"`, startDate, endDateExclusive),
		},
		{
			dataType: "daily-resting-heart-rate",
			filter:   fmt.Sprintf(`daily_resting_heart_rate.date >= "%s" AND daily_resting_heart_rate.date < "%s"`, startDate, endDateExclusive),
		},
	}

	const maxProbe = 2048
	for _, p := range probes {
		query := url.Values{}
		query.Set("filter", p.filter)
		query.Set("pageSize", "100")
		endpoint := fmt.Sprintf("%s/users/me/dataTypes/%s/dataPoints?%s", c.apiBase(), p.dataType, query.Encode())

		_ = c.limiter.Wait(context.Background())
		resp, err := c.client.Get(endpoint)
		if err != nil {
			log.Printf("[GoogleHealth] Recovery probe (%s): request failed: %v", p.dataType, err)
			continue
		}
		body, readErr := io.ReadAll(resp.Body)
		resp.Body.Close()
		if readErr != nil {
			log.Printf("[GoogleHealth] Recovery probe (%s): status=%d body read error: %v", p.dataType, resp.StatusCode, readErr)
			continue
		}

		countStr := "unparsed"
		var env struct {
			DataPoints []json.RawMessage `json:"dataPoints"`
		}
		if err := json.Unmarshal(body, &env); err == nil {
			countStr = strconv.Itoa(len(env.DataPoints))
		}
		bodyStr := string(body)
		if len(bodyStr) > maxProbe {
			bodyStr = bodyStr[:maxProbe] + fmt.Sprintf("... (%d bytes truncated)", len(body)-maxProbe)
		}
		log.Printf("[GoogleHealth] Recovery probe (%s): filter [%s] status=%d dataPoints=%s body=%s",
			p.dataType, p.filter, resp.StatusCode, countStr, bodyStr)
	}
}

// Backfill fetches and stores historical activity data for the specified number
// of Chicago calendar days ending today (the final chunk is today's partial day,
// ending exactly at time.Now()). Returns an aggregated error if any day's steps
// or HR fetch fails; all days are still processed.
func (c *GoogleHealthClient) Backfill(days int) error {
	loc, err := chicagoLocation()
	if err != nil {
		return fmt.Errorf("[GoogleHealth] backfill: %v", err)
	}

	now := time.Now()
	chunks := dayChunks(now, days, loc)

	if len(chunks) > 0 {
		first, last := chunks[0], chunks[len(chunks)-1]
		log.Printf("[GoogleHealth] backfill %s → %s (%d Chicago days)",
			first.Start.Format(time.RFC3339), last.End.Format(time.RFC3339), len(chunks))
	}

	startTime := time.Now()
	var totalSteps, totalHR, totalRHR int
	var errs []error

	for i, chunk := range chunks {
		dayNum := i + 1
		// Convert to UTC only at the API boundary.
		chunkStart, chunkEnd := chunk.Start.UTC(), chunk.End.UTC()

		log.Printf("[GoogleHealth] backfill day %d/%d %s → %s",
			dayNum, len(chunks), chunk.Start.Format(time.RFC3339), chunk.End.Format(time.RFC3339))

		stepsStats, err := c.FetchAndStoreSteps(chunkStart, chunkEnd)
		if err != nil {
			log.Printf("[GoogleHealth] Steps backfill error for %s (day %d/%d): %v",
				chunk.Start.Format("2006-01-02"), dayNum, len(chunks), err)
			errs = append(errs, fmt.Errorf("day %s steps: %w", chunk.Start.Format("2006-01-02"), err))
		} else {
			totalSteps += stepsStats.Written
		}

		hrStats, err := c.FetchAndStoreHeartRate(chunkStart, chunkEnd)
		if err != nil {
			log.Printf("[GoogleHealth] HR backfill error for %s (day %d/%d): %v",
				chunk.Start.Format("2006-01-02"), dayNum, len(chunks), err)
			errs = append(errs, fmt.Errorf("day %s heart rate: %w", chunk.Start.Format("2006-01-02"), err))
		} else {
			totalHR += hrStats.Written
		}

		// Small delay between days to be polite to the API
		time.Sleep(500 * time.Millisecond)
	}

	if len(chunks) > 0 {
		startDate := chunks[0].Start.In(loc).Format("2006-01-02")
		endDateExclusive := chunks[len(chunks)-1].Start.In(loc).AddDate(0, 0, 1).Format("2006-01-02")
		rhrStats, err := c.FetchAndStoreDailyRestingHeartRate(startDate, endDateExclusive)
		if err != nil {
			log.Printf("[GoogleHealth] Daily RHR backfill error for %s..%s: %v", startDate, endDateExclusive, err)
			errs = append(errs, fmt.Errorf("daily resting heart rate %s..%s: %w", startDate, endDateExclusive, err))
		} else {
			totalRHR = rhrStats.Written
		}
	}

	elapsed := time.Since(startTime).Round(time.Second)
	log.Printf("[GoogleHealth] Backfill complete: %d step buckets, %d HR buckets, %d daily RHR rows across %d days in %s",
		totalSteps, totalHR, totalRHR, len(chunks), elapsed)

	return errors.Join(errs...)
}
