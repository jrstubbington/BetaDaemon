package main

// Active pump profile (provider/pump abstraction plan steps 2.5-2.7, 2.9-2.10).
//
// The active delivery.PumpProfile is persisted in the additive, idempotent
// pump_profile table (single row, id = 1) and loaded at startup. When no row
// exists, or it cannot be read or decoded, delivery.DefaultProfile() is used,
// which reproduces today's dosing constants exactly.

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"strings"
	"sync"

	"betadaemon/pkg/delivery"
)

const pumpProfileSchema = `CREATE TABLE IF NOT EXISTS pump_profile (
	id INTEGER PRIMARY KEY CHECK (id = 1),
	profile_json TEXT NOT NULL,
	updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
)`

var (
	activePumpProfileMu sync.RWMutex
	activePumpProfile   = delivery.DefaultProfile()
)

// getActivePumpProfile returns the active pump profile (never the zero value).
func getActivePumpProfile() delivery.PumpProfile {
	activePumpProfileMu.RLock()
	defer activePumpProfileMu.RUnlock()
	return activePumpProfile
}

// setActivePumpProfileInMemory swaps the in-memory profile without persisting.
func setActivePumpProfileInMemory(p delivery.PumpProfile) {
	activePumpProfileMu.Lock()
	activePumpProfile = p
	activePumpProfileMu.Unlock()
}

// ensurePumpProfileSchema creates the pump_profile table (idempotent).
func ensurePumpProfileSchema(conn *sql.DB) error {
	if conn == nil {
		return fmt.Errorf("database unavailable")
	}
	_, err := conn.Exec(pumpProfileSchema)
	return err
}

// loadPumpProfileFromConn reads the persisted profile. ok is false when no
// usable row exists (caller falls back to delivery.DefaultProfile()).
func loadPumpProfileFromConn(conn *sql.DB) (delivery.PumpProfile, bool) {
	if conn == nil {
		return delivery.DefaultProfile(), false
	}
	var raw string
	if err := conn.QueryRow(`SELECT profile_json FROM pump_profile WHERE id = 1`).Scan(&raw); err != nil {
		if err != sql.ErrNoRows {
			log.Printf("[PumpProfile] load failed, using default profile: %v", err)
		}
		return delivery.DefaultProfile(), false
	}
	var p delivery.PumpProfile
	if err := json.Unmarshal([]byte(raw), &p); err != nil {
		log.Printf("[PumpProfile] stored profile is corrupt, using default profile: %v", err)
		return delivery.DefaultProfile(), false
	}
	if p == (delivery.PumpProfile{}) {
		return delivery.DefaultProfile(), false
	}
	return p, true
}

// LoadActivePumpProfile loads the persisted profile into memory at startup,
// falling back to delivery.DefaultProfile().
func LoadActivePumpProfile(conn *sql.DB) delivery.PumpProfile {
	if err := ensurePumpProfileSchema(conn); err != nil {
		log.Printf("[PumpProfile] schema init failed, using default profile: %v", err)
	}
	p, _ := loadPumpProfileFromConn(conn)
	setActivePumpProfileInMemory(p)
	return p
}

// SaveActivePumpProfile persists p and makes it the active profile.
func SaveActivePumpProfile(conn *sql.DB, p delivery.PumpProfile) error {
	if p == (delivery.PumpProfile{}) {
		return fmt.Errorf("pump profile must not be empty")
	}
	if err := ensurePumpProfileSchema(conn); err != nil {
		return err
	}
	raw, err := json.Marshal(p)
	if err != nil {
		return err
	}
	if _, err := conn.Exec(`INSERT INTO pump_profile (id, profile_json, updated_at) VALUES (1, ?, CURRENT_TIMESTAMP)
		ON CONFLICT(id) DO UPDATE SET profile_json = excluded.profile_json, updated_at = CURRENT_TIMESTAMP`, string(raw)); err != nil {
		return err
	}
	setActivePumpProfileInMemory(p)
	invalidateOptCache()
	return nil
}

// handleGetPumpProfile serves GET /api/pump/profile.
func handleGetPumpProfile(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(getActivePumpProfile())
}

// siteTrackingEnabled reports whether the profile tracks infusion-site age
// (SiteLifeHours == 0 means MDI: no site tracking).
func siteTrackingEnabled(p delivery.PumpProfile) bool {
	return p.SiteLifeHours > 0
}

// resolveDeliveryModeForProfile selects the optimizer family server-side.
//
// Rules, applied after the legacy request/sensor-mode choice (kept for
// backwards compatibility with the delivery_mode request field):
//   - profiles without extended boluses (MDI) always use "split_bolus";
//   - an explicit "extended_wave" request is honored for every profile that
//     supports extended boluses. The app cannot know the pump's current
//     mode, and the user may switch out of automated mode for a heavy meal
//     (e.g. Omnipod 5 Manual Mode), so AutoModeDisablesExtended is device
//     metadata for UI copy — never a veto of an explicit request.
//
// DefaultProfile() (extended supported, auto mode does not disable it)
// reproduces resolveDeliveryMode exactly.
func resolveDeliveryModeForProfile(requested, sensorMode string, p delivery.PumpProfile) string {
	mode := resolveDeliveryMode(requested, sensorMode)
	if mode != "extended_wave" {
		return mode
	}
	if !p.SupportsExtended {
		return "split_bolus"
	}
	return mode
}

// autoBasalActive mirrors the EnKF rule: automated basal applies only with a
// profile that supports it and in CGM mode.
func autoBasalActive(p delivery.PumpProfile, sensorMode string) bool {
	return p.SupportsAutoBasal && strings.EqualFold(sensorMode, "cgm")
}

// occlusionCheckHint returns the profile-appropriate "what to inspect" phrase
// for occlusion text (provider/pump plan step 2.12). Patch pumps (including
// the default profile and Omnipod 5) inspect the pod; tube pumps (e.g.
// Tandem t:slim) inspect the infusion set/cannula instead. MDI (no site
// tracking) refers to injection technique and the pen.
func occlusionCheckHint(p delivery.PumpProfile) string {
	if !siteTrackingEnabled(p) {
		return "pen, needle and injection sites"
	}
	if p.Modality == delivery.ModalityTubePump {
		return "infusion set/cannula"
	}
	return "pod"
}

// fingerstickSiteNoun returns the "where to check" noun for fingerstick
// guidance copy (plan step 2.12): pump profiles keep the historical
// "infusion site" wording byte-for-byte (the default profile reproduces the
// pre-2.12 strings exactly), while MDI has no infusion site and refers to
// injection sites instead.
func fingerstickSiteNoun(p delivery.PumpProfile) string {
	if siteTrackingEnabled(p) {
		return "infusion site"
	}
	return "injection sites"
}

// occlusionSitePhrase returns the profile-appropriate "what to inspect"
// phrase for the meter-HI occlusion reason (plan step 2.12). Patch pumps
// (including the default profile) keep the historical "infusion site/pod"
// wording byte-for-byte; tube pumps inspect the infusion set/cannula. MDI
// (SiteLifeHours == 0) has no delivery site: the empty phrase tells the
// caller to use pen/injection wording instead.
func occlusionSitePhrase(p delivery.PumpProfile) string {
	if !siteTrackingEnabled(p) {
		return ""
	}
	if p.Modality == delivery.ModalityTubePump {
		return "infusion set/cannula"
	}
	return "infusion site/pod"
}
