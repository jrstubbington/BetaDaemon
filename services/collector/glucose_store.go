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

// UpsertReadings persists provider readings into bg_readings using the
// multi-provider upsert key (provider/pump plan step 3.1).
//
// Match key, in precedence order per reading:
//
//  1. ExternalID non-empty: (provider, external_id) — the provider's stable
//     identity for the entry, mirroring the partial unique index
//     idx_bg_readings_provider_external_id.
//  2. Otherwise (and as fallback when no row carries that external id, e.g.
//     an uploader replaced an entry document with a new _id): (provider,
//     timestamp) on sqlite DATETIME equality of the UTC instant, where
//     stored rows with provider '' — legacy rows written before the provider
//     column existed, plus unattributed manual ingest rows — still match.
//     A Dexcom-only database therefore keeps its exact pre-3.1 behavior
//     across the schema upgrade: retroactive smoothing keeps landing on
//     legacy rows instead of duplicating them.
//
// Two different providers writing at the same UTC instant never collide:
// each matches only its own rows (plus unattributed '' rows). Readings
// without an ExternalID store SQL NULL (not '') so the partial unique index
// never fires for providers like Dexcom that have no external identifier.
//
// The former Dexcom semantics (plan step 1.9) are otherwise preserved
// exactly:
//   - INSERT when no row matches;
//   - UPDATE the stored value (and trend) when it differs, so retroactive
//     Dexcom algorithmic smoothing lands;
//   - no-op when the value is unchanged;
//   - identical log lines (module-tagged per provider), so log consumers
//     see byte-identical output for Dexcom.
func UpsertReadings(db *sql.DB, readings []glucose.Reading) {
	if db == nil {
		return
	}
	for _, r := range readings {
		tag := "[" + providerLogTag(r.Provider) + "]"
		existingValue, byExternalID, found, err := findStoredReading(db, r)
		if err != nil {
			// Lookup failure: silently skip the row, matching the former
			// loop, which had no branch for SELECT errors.
			continue
		}
		if !found {
			// Save to local SQLite
			_, err = db.Exec("INSERT INTO bg_readings (timestamp, value_mgdl, trend, source, provider, external_id) VALUES (?, ?, ?, ?, ?, ?)",
				r.Timestamp, r.ValueMGDL, r.Trend, r.Source, r.Provider, externalIDOrNull(r.ExternalID))
			if err != nil {
				log.Printf("%s Failed to save reading: %v", tag, err)
			} else {
				log.Printf("%s Saved BG: %v mg/dL at %v", tag, r.ValueMGDL, r.Timestamp)
			}
		} else if existingValue != r.ValueMGDL {
			// Update existing to handle Dexcom retroactive algorithmic smoothing
			err = updateStoredReading(db, r, byExternalID)
			if err != nil {
				log.Printf("%s Failed to update retroactive reading: %v", tag, err)
			} else {
				log.Printf("%s Retroactively updated BG: %.1f -> %v mg/dL at %v", tag, existingValue, r.ValueMGDL, r.Timestamp)
			}
		}
	}
}

// findStoredReading locates the stored row a reading should update under
// the step-3.1 key. It returns the stored value, whether the match came
// from the (provider, external_id) key, and whether any row matched.
func findStoredReading(db *sql.DB, r glucose.Reading) (existingValue float64, byExternalID bool, found bool, err error) {
	if r.ExternalID != "" {
		err = db.QueryRow(
			"SELECT value_mgdl FROM bg_readings WHERE provider = ? AND external_id = ?",
			r.Provider, r.ExternalID).Scan(&existingValue)
		switch {
		case err == nil:
			return existingValue, true, true, nil
		case err != sql.ErrNoRows:
			return 0, false, false, err
		}
	}
	err = db.QueryRow(
		"SELECT value_mgdl FROM bg_readings WHERE timestamp = ? AND (provider = ? OR provider = '')",
		r.Timestamp, r.Provider).Scan(&existingValue)
	switch {
	case err == nil:
		return existingValue, false, true, nil
	case err == sql.ErrNoRows:
		return 0, false, false, nil
	default:
		return 0, false, false, err
	}
}

// updateStoredReading applies the retroactive value/trend update with the
// same key that matched the row. Identity columns (and the timestamp) are
// never rewritten, matching the former Dexcom UPDATE.
func updateStoredReading(db *sql.DB, r glucose.Reading, byExternalID bool) error {
	if byExternalID {
		_, err := db.Exec("UPDATE bg_readings SET value_mgdl = ?, trend = ? WHERE provider = ? AND external_id = ?",
			r.ValueMGDL, r.Trend, r.Provider, r.ExternalID)
		return err
	}
	_, err := db.Exec("UPDATE bg_readings SET value_mgdl = ?, trend = ? WHERE timestamp = ? AND (provider = ? OR provider = '')",
		r.ValueMGDL, r.Trend, r.Timestamp, r.Provider)
	return err
}

// externalIDOrNull maps an empty ExternalID to SQL NULL so the partial
// unique index on (provider, external_id) — which only covers rows WHERE
// external_id IS NOT NULL — never sees '' placeholders from providers that
// have no external identifier.
func externalIDOrNull(externalID string) any {
	if externalID == "" {
		return nil
	}
	return externalID
}
