package main

import (
	"context"
	"log"
	"strings"
	"time"
)

// StartGlookoPolling runs the legacy 24h fetch loop and, when the Track A
// feature flag is enabled, the bounded resumable basal telemetry coordinator in
// the SAME process/goroutine group (TRACK_A_PLAN.md §6 A2 compatibility mode).
//
//   - The legacy FetchInsulinData poll keeps running unchanged (including its
//     ±150s proximity writer into basal_rates) so frozen numerical consumers
//     keep their inputs. Retiring it is a separate cutover decision.
//   - The new telemetry cycle writes ONLY to the additive Track A tables and
//     never substitutes into model/evaluation inputs (shadow collection).
//   - Failures of either destination are logged independently; neither
//     suppresses the other.
//   - No delivered-basal stream is scheduled anywhere: delivered capability
//     is unverified for this integration (see TRACK_A_PLAN.md §1).
func StartGlookoPolling() {
	go func() {
		client := NewGlookoClient()

		telemetryOn := basalTelemetryEnabled()
		if telemetryOn {
			cfg := DefaultBasalSyncConfig()
			if err := cfg.Validate(); err != nil {
				log.Printf("[GlookoBasal] disabling telemetry cycle: invalid config: %v", err)
				telemetryOn = false
			} else {
				log.Printf("[GlookoBasal] shadow telemetry enabled: poll=%s overlap=%s maxSpan=%s maxRanges=%d bootstrapLookback=%s safetyDelay=%s reconcileHorizon=%s maxCarry=%s",
					cfg.PollInterval, cfg.Overlap, cfg.MaxRequestSpan, cfg.MaxCatchupRanges,
					cfg.BootstrapLookback, cfg.SafetyDelay, cfg.ReconcileHorizon, cfg.MaxCarry)
			}
		}

		for {
			if client.PatientID == "" {
				err := client.Authenticate()
				if err != nil {
					log.Printf("[Glooko] Auth error: %v", err)
				} else {
					log.Printf("[Glooko] Authenticated successfully. Patient ID: %s", client.PatientID)
				}
			}

			if client.PatientID != "" {
				// Legacy compatibility destination: unchanged behavior.
				if err := client.FetchInsulinData(db); err != nil {
					log.Printf("[Glooko] Fetch error: %v", err)
					// Force re-auth on next loop if unauthorized
					if strings.Contains(err.Error(), "status: 401") || strings.Contains(err.Error(), "unauthorized") {
						client.PatientID = ""
					}
				}

				// Track A telemetry destination (same process, separate storage,
				// independent failure visibility).
				if telemetryOn && db != nil {
					runBasalTelemetryCycle(client)
				}

				// Omnipod 5 Automated Mode state blocks & daily insulin totals (non-fatal).
				if db != nil && client.PatientID != "" {
					nowUTC := time.Now().UTC()
					if err := client.FetchOP5AutoBasalData(db, nowUTC.Add(-48*time.Hour), nowUTC); err != nil {
						log.Printf("[GlookoOP5] Fetch error: %v", err)
					}
				}
			}

			time.Sleep(5 * time.Minute)
		}
	}()
}

// runBasalTelemetryCycle advances bounded basal-only ranges, then the daily
// reconciliation sweep when due. No cursor advances on auth/fetch/DB failure;
// the exact pending interval is retried on the next cycle.
func runBasalTelemetryCycle(client *GlookoClient) {
	cfg := DefaultBasalSyncConfig()
	ctx := context.Background()
	sk := basalStreamKey(client.PatientID)
	clock := func() time.Time { return time.Now().UTC() }

	fetcher := BasalRangeFetcher(client.FetchBasalTelemetryRange)

	results := RunBasalTelemetryCycle(ctx, db, client, fetcher, cfg, clock, sk, client.PatientID)
	for _, r := range results {
		if r.Err != nil {
			log.Printf("[GlookoBasal] stream=%s mode=%s range=[%s,%s) attempt=%s failed: %v",
				r.Stream.Stream, r.Mode, r.Start.UTC(), r.End.UTC(), r.AttemptID, r.Err)
		}
	}

	if ShouldRunBasalReconcile(db, sk, cfg, clock()) {
		for _, r := range RunBasalReconcileSweep(ctx, db, client, fetcher, cfg, clock, sk, client.PatientID, 2) {
			if r.Err != nil {
				log.Printf("[GlookoBasal] reconcile stream=%s range=[%s,%s) failed: %v",
					r.Stream.Stream, r.Start.UTC(), r.End.UTC(), r.Err)
			}
		}
	}
}
