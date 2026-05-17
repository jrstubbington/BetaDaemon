package main

import (
	"log"
	"strings"
	"time"
)

func StartGlookoPolling() {
	go func() {
		client := NewGlookoClient()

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
				err := client.FetchInsulinData(db)
				if err != nil {
					log.Printf("[Glooko] Fetch error: %v", err)
					// Force re-auth on next loop if unauthorized
					if strings.Contains(err.Error(), "status: 401") || strings.Contains(err.Error(), "unauthorized") {
						client.PatientID = ""
					}
				}
			}

			// Poll every 5 minutes to get the latest micro-boluses and basal updates
			time.Sleep(5 * time.Minute)
		}
	}()
}
