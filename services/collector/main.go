package main

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"strings"
	"time"

	"betadaemon/pkg/dbschema"
	"betadaemon/pkg/glucose"
)

type BGReading struct {
	Timestamp time.Time `json:"timestamp"`
	ValueMgdl float64   `json:"value_mgdl"`
	Trend     string    `json:"trend"` // e.g. "Flat", "DoubleUp", "SingleDown"
	// Source and Provider are optional (provider/pump plan step 1.11).
	// When omitted (empty), the stored row must be byte-identical to the
	// legacy ingest: source 'cgm' (the DB column default) and provider ''.
	Source   string `json:"source"`   // "cgm", "fingerstick", "fingerstick_hi"
	Provider string `json:"provider"` // e.g. "manual"; "" = legacy/unattributed
}

type InsulinDose struct {
	Timestamp time.Time `json:"timestamp"`
	Units     float64   `json:"units"`
	Type      string    `json:"type"` // e.g. "Rapid", "Basal"
	// Optional delivery metadata (provider/pump plan step 2.7). Empty means
	// legacy/unknown and is stored as ''.
	Formulation  string `json:"formulation,omitempty"`
	DeliveryMode string `json:"delivery_mode,omitempty"`
}

type Meal struct {
	Timestamp time.Time `json:"timestamp"`
	CarbsG    float64   `json:"carbs_g"`
	FatG      float64   `json:"fat_g"`
	ProteinG  float64   `json:"protein_g"`
	SugarG    float64   `json:"sugar_g"`
}

var db *sql.DB

func main() {
	// Load the repository root .env BEFORE any feature flags (e.g.
	// GLOOKO_BASAL_TELEMETRY) or credentials are read. Idempotent: later
	// godotenv calls in Authenticate are harmless no-ops.
	loadDotenv()

	// Ensure data directory exists
	err := os.MkdirAll("../../data", 0755)
	if err != nil {
		log.Fatalf("Failed to create data directory: %v", err)
	}

	dbPath := dbschema.GetDBPath()
	db = InitDB(dbPath)
	defer db.Close()

	// Start background workers. Glucose polling is provider-generic
	// (provider/pump plan step 1.10): Dexcom always runs, and the
	// additional providers from steps 3.2-3.3 (Nightscout, LibreLinkUp)
	// start only when their environment configuration is present — each
	// constructor returns nil (disabled) otherwise, never blocking
	// collection.
	StartGlucosePolling(newDexcomProvider())
	if p := newNightscoutProviderFromEnv(); p != nil {
		StartGlucosePolling(p)
	}
	if p := newLibreLinkUpProviderFromEnv(); p != nil {
		StartGlucosePolling(p)
	}
	StartGlookoPolling()
	StartGoogleHealthPolling()

	mux := http.NewServeMux()
	mux.HandleFunc("/api/ingest/bg", handleIngestBG)
	mux.HandleFunc("/api/ingest/insulin", handleIngestInsulin)
	mux.HandleFunc("/api/ingest/meal", handleIngestMeal)

	// Register Google Health OAuth2 routes
	RegisterGoogleAuthRoutes(mux)

	// Manual backfill trigger
	mux.HandleFunc("/api/google-health/backfill", handleGoogleHealthBackfill)

	port := ":8081"
	fmt.Printf("Collector Service starting on port %s\n", port)
	log.Fatal(http.ListenAndServe(port, mux))
}

func handleIngestBG(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	var req BGReading
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	// Optional source/provider (plan step 1.11): empty source normalizes to
	// the stored default 'cgm', so omitted fields are byte-identical to the
	// legacy payload. Unknown sources normalize to CGM per the
	// glucose.NormalizeSource contract (legacy rows predate the column).
	source := canonicalBGSource(req.Source)

	_, err := db.Exec("INSERT INTO bg_readings (timestamp, value_mgdl, trend, source, provider) VALUES (?, ?, ?, ?, ?)",
		req.Timestamp, req.ValueMgdl, req.Trend, source, req.Provider)
	if err != nil {
		http.Error(w, "Database error", http.StatusInternalServerError)
		return
	}

	w.WriteHeader(http.StatusCreated)
	json.NewEncoder(w).Encode(map[string]string{"status": "success"})
}

// canonicalBGSource validates an optional bg_readings.source payload field
// via glucose.NormalizeSource and returns the canonical stored source
// string. Empty input returns "cgm", matching the DB column default, so an
// omitted field produces the same stored row as before step 1.11.
func canonicalBGSource(s string) string {
	kind, censor := glucose.NormalizeSource(s)
	switch {
	case kind == glucose.KindBGM && censor == glucose.CensorHigh:
		return glucose.SourceFingerstickHI
	case kind == glucose.KindBGM:
		return glucose.SourceFingerstick
	default:
		return glucose.SourceCGM
	}
}

// StartGlucosePolling polls a glucose.Provider every 5 minutes and upserts
// its readings into bg_readings (provider/pump plan step 1.10). Dexcom is
// the sole caller today; the loop, windows, and log lines are unchanged
// from the former StartDexcomPolling: fetch immediately, then wait on the
// 5-minute ticker; first-fetch widens to 24 h (288 readings), subsequent
// fetches pull 3 h (36 readings / 180 minutes) so retroactive Dexcom
// algorithmic smoothing still lands.
func StartGlucosePolling(p glucose.Provider) {
	if p == nil {
		return
	}
	tag := providerLogTag(p.Name())
	ticker := time.NewTicker(5 * time.Minute)
	go func() {
		for {
			readings, err := p.Fetch()
			if err != nil {
				log.Printf("[%s] Error fetching: %v", tag, err)
			} else if len(readings) > 0 {
				UpsertReadings(db, readings)
			}
			<-ticker.C
		}
	}()
}

func handleIngestInsulin(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	var req InsulinDose
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	_, err := db.Exec("INSERT INTO insulin_doses (timestamp, units, type, formulation, delivery_mode) VALUES (?, ?, ?, ?, ?)",
		req.Timestamp, req.Units, req.Type, req.Formulation, req.DeliveryMode)
	if err != nil {
		msg := strings.ToLower(err.Error())
		if strings.Contains(msg, "no such column") || strings.Contains(msg, "has no column named") {
			_, err = db.Exec("INSERT INTO insulin_doses (timestamp, units, type) VALUES (?, ?, ?)",
				req.Timestamp, req.Units, req.Type)
		}
	}
	if err != nil {
		http.Error(w, "Database error", http.StatusInternalServerError)
		return
	}

	w.WriteHeader(http.StatusCreated)
	json.NewEncoder(w).Encode(map[string]string{"status": "success"})
}

func handleIngestMeal(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	var req Meal
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	_, err := db.Exec("INSERT INTO meals (timestamp, carbs_g, fat_g, protein_g, sugar_g) VALUES (?, ?, ?, ?, ?)",
		req.Timestamp, req.CarbsG, req.FatG, req.ProteinG, req.SugarG)
	if err != nil {
		http.Error(w, "Database error", http.StatusInternalServerError)
		return
	}

	w.WriteHeader(http.StatusCreated)
	json.NewEncoder(w).Encode(map[string]string{"status": "success"})
}

func handleGoogleHealthBackfill(w http.ResponseWriter, r *http.Request) {
	client, err := NewGoogleHealthClient(db)
	if err != nil {
		http.Error(w, fmt.Sprintf("Not authenticated: %v", err), http.StatusUnauthorized)
		return
	}

	// If ?debug=true, just probe the API and return raw response
	if r.URL.Query().Get("debug") == "true" {
		httpClient, _ := GetGoogleHTTPClient()
		resp, err := httpClient.Get("https://health.googleapis.com/v4/users/me/dataTypes/steps/dataPoints?pageSize=5")
		if err != nil {
			http.Error(w, fmt.Sprintf("API error: %v", err), http.StatusInternalServerError)
			return
		}
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(resp.StatusCode)
		w.Write(body)
		return
	}

	go func() {
		if err := client.Backfill(7); err != nil {
			log.Printf("[GoogleHealth] Manual backfill failed: %v", err)
		}
	}()

	// Independent sleep branch of the manual trigger: it runs even when the
	// activity backfill fails, and an activity failure never suppresses it.
	// The debug branch above remains steps-only (design §5.5).
	if client.sleepCollectionEnabled() {
		go func() {
			if err := client.BackfillSleepSessions(7); err != nil {
				log.Printf("[GoogleHealth] Manual sleep backfill failed: %v", err)
			}
		}()
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]string{"status": "backfill_started"})
}
