package main

import (
	"database/sql"
	"log"
	"strings"

	"betadaemon/pkg/glucose"
)

// providerLogTag renders a provider name for log prefixes, preserving the
// historical capitalization ("dexcom" -> "Dexcom") while empty stays empty.
func providerLogTag(provider string) string {
	if provider == "" {
		return ""
	}
	return strings.ToUpper(provider[:1]) + provider[1:]
}

// UpsertReadings persists provider readings into bg_readings, preserving the
// exact SELECT -> INSERT/UPDATE semantics of the former Dexcom polling loop
// (provider/pump plan step 1.9):
//
//   - match rows on timestamp (sqlite DATETIME equality on the UTC instant);
//   - INSERT when no row exists;
//   - UPDATE the stored value (and trend) when it differs, so retroactive
//     Dexcom algorithmic smoothing lands;
//   - no-op when the value is unchanged;
//   - identical log lines (module-tagged per provider), so log consumers
//     see byte-identical output for Dexcom.
//
// Readings carry their own Source ("cgm") and Provider ("dexcom") columns.
// TODO(provider/pump plan step 3.1): the match key is timestamp only, which
// collides across providers; re-key on (provider, timestamp) before a second
// provider is enabled.
func UpsertReadings(db *sql.DB, readings []glucose.Reading) {
	if db == nil {
		return
	}
	for _, r := range readings {
		tag := "[" + providerLogTag(r.Provider) + "]"
		var existingValue float64
		err := db.QueryRow("SELECT value_mgdl FROM bg_readings WHERE timestamp = ?", r.Timestamp).Scan(&existingValue)
		if err == sql.ErrNoRows {
			// Save to local SQLite
			_, err = db.Exec("INSERT INTO bg_readings (timestamp, value_mgdl, trend, source, provider) VALUES (?, ?, ?, ?, ?)",
				r.Timestamp, r.ValueMGDL, r.Trend, r.Source, r.Provider)
			if err != nil {
				log.Printf("%s Failed to save reading: %v", tag, err)
			} else {
				log.Printf("%s Saved BG: %v mg/dL at %v", tag, r.ValueMGDL, r.Timestamp)
			}
		} else if err == nil && existingValue != r.ValueMGDL {
			// Update existing to handle Dexcom retroactive algorithmic smoothing
			_, err = db.Exec("UPDATE bg_readings SET value_mgdl = ?, trend = ? WHERE timestamp = ?",
				r.ValueMGDL, r.Trend, r.Timestamp)
			if err != nil {
				log.Printf("%s Failed to update retroactive reading: %v", tag, err)
			} else {
				log.Printf("%s Retroactively updated BG: %.1f -> %v mg/dL at %v", tag, existingValue, r.ValueMGDL, r.Timestamp)
			}
		}
	}
}
