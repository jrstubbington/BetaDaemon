package main

import (
	"log"
	"time"
)

// StartGoogleHealthPolling begins a background goroutine that syncs activity data
// from the Google Health API every 5 minutes. Gracefully skips if not configured.
func StartGoogleHealthPolling() {
	go func() {
		// Wait a moment for the DB and OAuth config to initialize
		time.Sleep(3 * time.Second)

		if oauthConfig == nil {
			log.Printf("[GoogleHealth] Polling disabled — no credentials.json found")
			return
		}

		firstFetch := true

		for {
			// Try to create a client (requires OAuth token to be stored)
			client, err := NewGoogleHealthClient(db)
			if err != nil {
				if firstFetch {
					log.Printf("[GoogleHealth] Not authenticated yet — visit /oauth/google/connect to authorize")
				}
				// Retry in 1 minute if not authenticated
				time.Sleep(1 * time.Minute)
				continue
			}

			if firstFetch {
				// Backfill 7 days of history on first successful connection
				if err := client.Backfill(90); err != nil {
					log.Printf("[GoogleHealth] Backfill failed: %v", err)
				}
				firstFetch = false
			}

			// Regular poll: fetch last 15 minutes of data
			now := time.Now().UTC()
			since := now.Add(-15 * time.Minute)

			stepsCount, err := client.FetchAndStoreSteps(since, now)
			if err != nil {
				log.Printf("[GoogleHealth] Steps fetch error: %v", err)
			}

			hrCount, err := client.FetchAndStoreHeartRate(since, now)
			if err != nil {
				log.Printf("[GoogleHealth] HR fetch error: %v", err)
			}

			if stepsCount > 0 || hrCount > 0 {
				log.Printf("[GoogleHealth] Poll: stored %d step buckets, %d HR buckets", stepsCount, hrCount)
			}

			// Poll every 5 minutes (matching the CGM poll interval)
			time.Sleep(5 * time.Minute)
		}
	}()
}
