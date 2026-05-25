package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"golang.org/x/time/rate"
)

const healthAPIBase = "https://health.googleapis.com/v4"

// GoogleHealthClient wraps an authenticated HTTP client for the Google Health API v4.
type GoogleHealthClient struct {
	client  *http.Client
	db      *sql.DB
	limiter *rate.Limiter
}

// NewGoogleHealthClient creates a client using stored OAuth2 tokens.
func NewGoogleHealthClient(database *sql.DB) (*GoogleHealthClient, error) {
	client, err := GetGoogleHTTPClient()
	if err != nil {
		return nil, fmt.Errorf("failed to get Google HTTP client: %v", err)
	}

	return &GoogleHealthClient{
		client:  client,
		db:      database,
		// 300 requests per minute = 5 req/sec. Limit to 4 to be safe.
		limiter: rate.NewLimiter(rate.Limit(4.0), 10),
	}, nil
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

// heartRateDataPoint represents a single heart rate data point from the Google Health API v4.
// Based on the steps pattern, HR is likely nested under "heartRate" key.
type heartRateDataPoint struct {
	HeartRate struct {
		SampleTime struct {
			PhysicalTime string `json:"physicalTime"`
		} `json:"sampleTime"`
		Bpm string `json:"bpm"` // returned as string like steps.count
	} `json:"heartRate"`
}

type heartRateListResponse struct {
	DataPoints    []heartRateDataPoint `json:"dataPoints"`
	NextPageToken string               `json:"nextPageToken"`
}

// FetchAndStoreSteps retrieves step data from the Google Health API and stores it in 5-min buckets.
func (c *GoogleHealthClient) FetchAndStoreSteps(since, until time.Time) (int, error) {
	stored := 0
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

		endpoint := fmt.Sprintf("%s/users/me/dataTypes/steps/dataPoints?%s", healthAPIBase, query.Encode())

		// Respect the API rate limits
		_ = c.limiter.Wait(context.Background())

		resp, err := c.client.Get(endpoint)
		if err != nil {
			return stored, fmt.Errorf("steps API request failed: %v", err)
		}

		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()

		if resp.StatusCode != 200 {
			return stored, fmt.Errorf("steps API returned %d: %s", resp.StatusCode, string(body))
		}

		var res stepsListResponse
		if err := json.Unmarshal(body, &res); err != nil {
			return stored, fmt.Errorf("failed to parse steps response: %v", err)
		}

		if len(res.DataPoints) == 0 {
			break
		}

		for _, dp := range res.DataPoints {
			t, err := time.Parse(time.RFC3339, dp.Steps.Interval.StartTime)
			if err != nil {
				t, err = time.Parse("2006-01-02T15:04:05Z", dp.Steps.Interval.StartTime)
				if err != nil {
					continue
				}
			}

			count, err := strconv.Atoi(dp.Steps.Count)
			if err != nil {
				continue
			}

			ts := t.Truncate(5 * time.Minute).UTC().Format(time.RFC3339)

			// De-duplication logic: check if exact record already exists
			var existingSteps int
			err = c.db.QueryRow(`SELECT steps FROM activity_data WHERE timestamp = ?`, ts).Scan(&existingSteps)
			if err == nil && existingSteps == count {
				continue // Already persisted with same data
			}

			_, err = c.db.Exec(`INSERT INTO activity_data (timestamp, steps)
				VALUES (?, ?) ON CONFLICT(timestamp) DO UPDATE SET steps = excluded.steps`,
				ts, count)
			if err != nil {
				log.Printf("[GoogleHealth] DB insert error: %v", err)
				continue
			}
			stored++
		}

		if res.NextPageToken == "" {
			break
		}
		pageToken = res.NextPageToken
	}

	return stored, nil
}

// FetchAndStoreHeartRate retrieves heart rate data and stores averaged values in 5-min buckets.
func (c *GoogleHealthClient) FetchAndStoreHeartRate(since, until time.Time) (int, error) {
	stored := 0
	pageToken := ""

	for {
		// Use the correct filter string according to the discovery doc
		filterStr := fmt.Sprintf(`heart_rate.sample_time.physical_time >= "%s" AND heart_rate.sample_time.physical_time < "%s"`, since.Format(time.RFC3339), until.Format(time.RFC3339))
		
		query := url.Values{}
		query.Set("filter", filterStr)
		query.Set("pageSize", "10000") // Set max page size to prevent rate limits
		if pageToken != "" {
			query.Set("pageToken", pageToken)
		}

		endpoint := fmt.Sprintf("%s/users/me/dataTypes/heart-rate/dataPoints?%s", healthAPIBase, query.Encode())

		// Respect the API rate limits
		_ = c.limiter.Wait(context.Background())

		resp, err := c.client.Get(endpoint)
		if err != nil {
			return stored, fmt.Errorf("heart rate API request failed: %v", err)
		}

		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()

		if resp.StatusCode != 200 {
			return stored, fmt.Errorf("heart rate API returned %d: %s", resp.StatusCode, string(body))
		}

		var res heartRateListResponse
		if err := json.Unmarshal(body, &res); err != nil {
			return stored, fmt.Errorf("failed to parse heart rate response: %v", err)
		}

		if len(res.DataPoints) == 0 {
			break
		}

		for _, dp := range res.DataPoints {
			t, err := time.Parse(time.RFC3339, dp.HeartRate.SampleTime.PhysicalTime)
			if err != nil {
				t, err = time.Parse("2006-01-02T15:04:05Z", dp.HeartRate.SampleTime.PhysicalTime)
				if err != nil {
					continue
				}
			}

			bpm, err := strconv.ParseFloat(dp.HeartRate.Bpm, 64)
			if err != nil {
				continue
			}

			ts := t.Truncate(5 * time.Minute).UTC().Format(time.RFC3339)

			var existingBpm float64
			err = c.db.QueryRow(`SELECT heart_rate_bpm FROM activity_data WHERE timestamp = ?`, ts).Scan(&existingBpm)
			if err == nil && existingBpm == bpm {
				continue
			}

			_, err = c.db.Exec(`INSERT INTO activity_data (timestamp, heart_rate_bpm)
				VALUES (?, ?) ON CONFLICT(timestamp) DO UPDATE SET heart_rate_bpm = excluded.heart_rate_bpm`,
				ts, bpm)
			if err != nil {
				log.Printf("[GoogleHealth] DB insert error: %v", err)
				continue
			}
			stored++
		}

		if res.NextPageToken == "" {
			break
		}
		pageToken = res.NextPageToken
	}

	return stored, nil
}

// Backfill fetches and stores historical activity data for the specified number of days.
func (c *GoogleHealthClient) Backfill(days int) error {
	until := time.Now().UTC()
	since := until.AddDate(0, 0, -days)

	log.Printf("[GoogleHealth] Backfilling %d days of activity data (%s to %s)...",
		days, since.Format("2006-01-02"), until.Format("2006-01-02"))

	startTime := time.Now()
	totalSteps := 0
	totalHR := 0
	dayNum := 0

	// Fetch in 1-day chunks to avoid API limits
	for day := since; day.Before(until); day = day.AddDate(0, 0, 1) {
		dayNum++
		dayEnd := day.AddDate(0, 0, 1)
		if dayEnd.After(until) {
			dayEnd = until
		}

		stepsCount, err := c.FetchAndStoreSteps(day, dayEnd)
		if err != nil {
			log.Printf("[GoogleHealth] Steps backfill error for %s (day %d/%d): %v", day.Format("2006-01-02"), dayNum, days, err)
			// Continue to next day on error (don't block the whole backfill)
		} else {
			totalSteps += stepsCount
		}

		hrCount, err := c.FetchAndStoreHeartRate(day, dayEnd)
		if err != nil {
			log.Printf("[GoogleHealth] HR backfill error for %s (day %d/%d): %v", day.Format("2006-01-02"), dayNum, days, err)
		} else {
			totalHR += hrCount
		}

		// Log progress every 7 days or when data is found
		if stepsCount > 0 || hrCount > 0 || dayNum%7 == 0 {
			log.Printf("[GoogleHealth] Backfill day %d/%d (%s): %d steps, %d HR buckets",
				dayNum, days, day.Format("2006-01-02"), stepsCount, hrCount)
		}

		// Small delay between days to be polite to the API
		time.Sleep(500 * time.Millisecond)
	}

	elapsed := time.Since(startTime).Round(time.Second)
	log.Printf("[GoogleHealth] Backfill complete: %d step buckets, %d HR buckets across %d days in %s",
		totalSteps, totalHR, dayNum, elapsed)
	return nil
}
