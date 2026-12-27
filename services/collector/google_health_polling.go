package main

import (
	"log"
	"os"
	"time"
)

// googleHealthPollLookback returns the rolling poll window duration, overridable
// via GOOGLE_HEALTH_POLL_LOOKBACK (parsed with time.ParseDuration; falls back
// to 15m on any error).
func googleHealthPollLookback() time.Duration {
	if raw := os.Getenv("GOOGLE_HEALTH_POLL_LOOKBACK"); raw != "" {
		if d, err := time.ParseDuration(raw); err == nil && d > 0 {
			return d
		}
		log.Printf("[GoogleHealth] Invalid GOOGLE_HEALTH_POLL_LOOKBACK %q — using default 15m", raw)
	}
	return 15 * time.Minute
}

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

		// Opt-in read-only diagnostic: one HR query over the last 7 days with the
		// raw status/body logged. Never run by default.
		if probe := os.Getenv("GOOGLE_HEALTH_HR_PROBE"); probe == "1" {
			if client, err := NewGoogleHealthClient(db); err == nil {
				client.RunHeartRateProbe()
			} else {
				log.Printf("[GoogleHealth] HR probe skipped: %v", err)
			}
		}

		// Opt-in read-only diagnostic: HRV & resting HR queries over the last 7
		// Chicago days using the already-granted health_metrics scope. Never run
		// by default and performs zero DB writes.
		if probe := os.Getenv("GOOGLE_HEALTH_RECOVERY_PROBE"); probe == "1" {
			if client, err := NewGoogleHealthClient(db); err == nil {
				client.RunRecoveryMetricsProbe()
			} else {
				log.Printf("[GoogleHealth] Recovery probe skipped: %v", err)
			}
		}

		loc, err := chicagoLocation()
		if err != nil {
			log.Printf("[GoogleHealth] Polling disabled — %v", err)
			return
		}

		firstFetch := true
		tick := 0
		// Sleep bootstrap state is independent of the activity bootstrap flag:
		// a failed sleep backfill retries on its own without resetting or
		// suppressing the activity bootstrap, and vice versa (design §5.5).
		// Keep it pending while disabled or awaiting consent; only a completed
		// successful sleep bootstrap clears it.
		sleepBootstrapPending := true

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

			tick++

			if firstFetch {
				// Backfill recent history on first successful connection. Only clear
				// the flag on success so a failed backfill is retried on the next poll.
				if err := client.Backfill(7); err != nil {
					log.Printf("[GoogleHealth] Backfill failed (will retry next poll): %v", err)
				} else {
					firstFetch = false
				}
			}

			if sleepBootstrapPending && client.sleepCollectionEnabled() {
				// Independent sleep bootstrap: same 7 Chicago days, own retry
				// state, never part of the activity backfill's success condition.
				if err := client.BackfillSleepSessions(7); err != nil {
					log.Printf("[GoogleHealth] Sleep backfill failed (will retry next poll): %v", err)
				} else {
					sleepBootstrapPending = false
				}
			}

			// Regular poll: rolling window over the last GOOGLE_HEALTH_POLL_LOOKBACK
			// (default 15m), ending exactly at time.Now().
			now := time.Now()
			lookback := googleHealthPollLookback()
			window := pollWindow(now, lookback)
			log.Printf("[GoogleHealth] Poll tick %d: querying rolling window %s → %s",
				tick, window.Start.Format(time.RFC3339), window.End.Format(time.RFC3339))
			pollWindowFetch(client, window)

			// Sleep runs after the existing activity network work so it never
			// delays this tick's HR/steps; failures are logged independently
			// (skipped when disabled or while waiting for sleep consent).
			pollSleepWindowFetch(client, window)

			// Every 6th tick (~30 min at the 5-min cadence), recover delayed
			// steps/HR uploads over a rolling 48h window (matching sleep's 48h
			// expansion) so watch-to-phone syncs >1 day late arrive without a
			// collector restart. Sleep keeps todayWindow because
			// FetchAndStoreSleepSessions applies its own 48h lower-bound expansion.
			if tick%6 == 0 {
				catchUpNow := time.Now()
				activityCatchUp := activityCatchUpWindow(catchUpNow)
				log.Printf("[GoogleHealth] Poll tick %d: querying 48h activity catch-up window %s → %s",
					tick, activityCatchUp.Start.Format(time.RFC3339), activityCatchUp.End.Format(time.RFC3339))
				pollCatchUpCycle(client, catchUpNow, loc)
			}

			// Poll every 5 minutes (matching the CGM poll interval)
			time.Sleep(5 * time.Minute)
		}
	}()
}

// pollWindowFetch runs the steps and HR fetchers over one window, converting
// boundaries to UTC only at the API boundary, and logs per-window stats.
func pollWindowFetch(client *GoogleHealthClient, window TimeRange) {
	since, until := window.Start.UTC(), window.End.UTC()

	stepsStats, err := client.FetchAndStoreSteps(since, until)
	if err != nil {
		log.Printf("[GoogleHealth] Steps fetch error: %v", err)
	}

	hrStats, err := client.FetchAndStoreHeartRate(since, until)
	if err != nil {
		log.Printf("[GoogleHealth] HR fetch error: %v", err)
	}

	if stepsStats.Written > 0 || hrStats.Written > 0 {
		log.Printf("[GoogleHealth] Poll: stored %d step buckets, %d HR buckets",
			stepsStats.Written, hrStats.Written)
	}
}

// pollCatchUpCycle runs the periodic 48h recovery pass for steps, HR, daily
// resting heart rate, and sleep.
func pollCatchUpCycle(client *GoogleHealthClient, catchUpNow time.Time, loc *time.Location) {
	activityCatchUp := activityCatchUpWindow(catchUpNow)
	pollWindowFetch(client, activityCatchUp)
	pollDailyRestingHeartRateFetch(client, activityCatchUp, loc)
	pollSleepWindowFetch(client, todayWindow(catchUpNow, loc))
}

// pollDailyRestingHeartRateFetch queries daily resting heart rate across the
// local dates covered by window using an exclusive next-day upper bound.
func pollDailyRestingHeartRateFetch(client *GoogleHealthClient, window TimeRange, loc *time.Location) {
	startDate := window.Start.In(loc).Format("2006-01-02")
	endDateExclusive := window.End.In(loc).AddDate(0, 0, 1).Format("2006-01-02")

	stats, err := client.FetchAndStoreDailyRestingHeartRate(startDate, endDateExclusive)
	if err != nil {
		log.Printf("[GoogleHealth] Daily RHR fetch error: %v", err)
		return
	}
	if stats.Written > 0 {
		log.Printf("[GoogleHealth] Poll: stored %d daily RHR rows", stats.Written)
	}
}
