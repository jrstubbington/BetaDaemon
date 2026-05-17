package main

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"time"
)

type BGReading struct {
	Timestamp time.Time `json:"timestamp"`
	ValueMgdl float64   `json:"value_mgdl"`
	Trend     string    `json:"trend"` // e.g. "Flat", "DoubleUp", "SingleDown"
}

type InsulinDose struct {
	Timestamp time.Time `json:"timestamp"`
	Units     float64   `json:"units"`
	Type      string    `json:"type"` // e.g. "Rapid", "Basal"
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
	// Ensure data directory exists
	err := os.MkdirAll("../../data", 0755)
	if err != nil {
		log.Fatalf("Failed to create data directory: %v", err)
	}

	dbPath := filepath.Join("../../data", "betadaemon.db")
	db = InitDB(dbPath)
	defer db.Close()

	// Start background worker
	StartDexcomPolling()
	StartGlookoPolling()

	http.HandleFunc("/api/ingest/bg", handleIngestBG)
	http.HandleFunc("/api/ingest/insulin", handleIngestInsulin)
	http.HandleFunc("/api/ingest/meal", handleIngestMeal)

	port := ":8081"
	fmt.Printf("Collector Service starting on port %s\n", port)
	log.Fatal(http.ListenAndServe(port, nil))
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

	_, err := db.Exec("INSERT INTO bg_readings (timestamp, value_mgdl, trend) VALUES (?, ?, ?)",
		req.Timestamp, req.ValueMgdl, req.Trend)
	if err != nil {
		http.Error(w, "Database error", http.StatusInternalServerError)
		return
	}

	w.WriteHeader(http.StatusCreated)
	json.NewEncoder(w).Encode(map[string]string{"status": "success"})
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

	_, err := db.Exec("INSERT INTO insulin_doses (timestamp, units, type) VALUES (?, ?, ?)",
		req.Timestamp, req.Units, req.Type)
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
