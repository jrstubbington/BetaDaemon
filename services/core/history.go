package main

import (
	"database/sql"
	"encoding/json"
	"log"
	"math"
	"path/filepath"
	"time"

	"betadaemon/core/mpc"

	_ "github.com/mattn/go-sqlite3"
)

var db *sql.DB

func InitDB() {
	dbPath := filepath.Join("../../data", "betadaemon.db")
	var err error
	db, err = sql.Open("sqlite3", dbPath)
	if err != nil {
		log.Printf("Failed to open database: %v. Running without real history.", err)
		db = nil
		return
	}
	
	// Ensure the predictions table exists
	_, err = db.Exec(`CREATE TABLE IF NOT EXISTS predictions (
		id INTEGER PRIMARY KEY AUTOINCREMENT, 
		created_at DATETIME NOT NULL, 
		curve_json TEXT NOT NULL
	)`)
	if err != nil {
		log.Printf("Failed to initialize predictions table: %v", err)
	}
}

// FetchHistoryFromDB retrieves the last 120 minutes (24 intervals of 5 mins) of data.
// If there isn't enough data, it returns a padded/dummy history so the ML model still gets 24 steps.
func FetchHistoryFromDB() []mpc.TimeStep {
	history := make([]mpc.TimeStep, 24)
	if db == nil {
		return history // Return dummy history if DB is unavailable
	}

	now := time.Now().UTC()
	startBucket := now.Add(-120 * time.Minute)

	var lastValidBG float64 = 100.0 // Default fallback

	for i := 0; i < 24; i++ {
		bucketTime := startBucket.Add(time.Duration(i*5) * time.Minute)
		bucketEnd := bucketTime.Add(5 * time.Minute)

		var avgBg sql.NullFloat64
		_ = db.QueryRow(`SELECT AVG(value_mgdl) FROM bg_readings WHERE timestamp >= ? AND timestamp < ?`, bucketTime, bucketEnd).Scan(&avgBg)

		var sumCarbs, sumFat, sumProtein sql.NullFloat64
		_ = db.QueryRow(`SELECT SUM(carbs_g), SUM(fat_g), SUM(protein_g) FROM meals WHERE timestamp >= ? AND timestamp < ?`, bucketTime, bucketEnd).Scan(&sumCarbs, &sumFat, &sumProtein)

		var sumInsulin sql.NullFloat64
		_ = db.QueryRow(`SELECT SUM(units) FROM insulin_doses WHERE timestamp >= ? AND timestamp < ?`, bucketTime, bucketEnd).Scan(&sumInsulin)

		bg := lastValidBG
		if avgBg.Valid && avgBg.Float64 > 0 {
			bg = avgBg.Float64
			lastValidBG = bg
		}

		// Time encoding for LSTM
		hour := float64(bucketTime.Hour()) + float64(bucketTime.Minute())/60.0
		timeSin := math.Sin(2.0 * math.Pi * hour / 24.0)
		timeCos := math.Cos(2.0 * math.Pi * hour / 24.0)

		history[i] = mpc.TimeStep{
			Timestamp:     bucketTime.Format(time.RFC3339),
			BGError:       bg, // Will be diffed against model prediction in ML layer
			CarbsG:        0.0,
			FatG:          0.0,
			ProteinG:      0.0,
			ActiveInsulin: 0.0,
			TimeSin:       timeSin,
			TimeCos:       timeCos,
		}

		if sumCarbs.Valid {
			history[i].CarbsG = sumCarbs.Float64
		}
		if sumFat.Valid {
			history[i].FatG = sumFat.Float64
		}
		if sumProtein.Valid {
			history[i].ProteinG = sumProtein.Float64
		}
		if sumInsulin.Valid {
			history[i].ActiveInsulin = sumInsulin.Float64
		}
	}

	return history
}

func LogMeal(carbs, fat, protein, sugar float64) error {
	if db == nil {
		return nil
	}
	_, err := db.Exec(`INSERT INTO meals (timestamp, carbs_g, fat_g, protein_g, sugar_g) VALUES (?, ?, ?, ?, ?)`,
		time.Now().UTC(), carbs, fat, protein, sugar)
	return err
}

func LogInsulin(units float64, insulinType string) error {
	if db == nil {
		return nil
	}
	_, err := db.Exec(`INSERT INTO insulin_doses (timestamp, units, type) VALUES (?, ?, ?)`,
		time.Now().UTC(), units, insulinType)
	return err
}

func SavePrediction(curve []float64) error {
	if db == nil {
		return nil
	}
	
	curveJson, err := json.Marshal(curve)
	if err != nil {
		return err
	}
	
	_, err = db.Exec(`INSERT INTO predictions (created_at, curve_json) VALUES (?, ?)`,
		time.Now().UTC(), string(curveJson))
	return err
}

func GetPastPrediction() ([]float64, error) {
	if db == nil {
		return nil, nil
	}
	
	// Get the prediction made closest to 120 minutes ago (between 115 and 125 mins ago)
	targetTime := time.Now().UTC().Add(-120 * time.Minute)
	
	var curveJson string
	err := db.QueryRow(`
		SELECT curve_json FROM predictions 
		ORDER BY ABS(strftime('%s', created_at) - strftime('%s', ?)) ASC 
		LIMIT 1`, targetTime).Scan(&curveJson)
		
	if err != nil {
		if err == sql.ErrNoRows {
			return nil, nil
		}
		return nil, err
	}
	
	var curve []float64
	err = json.Unmarshal([]byte(curveJson), &curve)
	return curve, err
}
