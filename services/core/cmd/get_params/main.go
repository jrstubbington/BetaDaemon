package main

import (
	"database/sql"
	"fmt"
	"log"

	_ "github.com/mattn/go-sqlite3"
)

func main() {
	db, err := sql.Open("sqlite3", "../../data/betadaemon.db")
	if err != nil {
		log.Fatal(err)
	}
	defer db.Close()

	var (
		id        int
		pIS       float64
		pGER      float64
		pEGP      float64
		pIA       float64
		pKM0      float64
		pVG       float64
		sympGain  float64
		createdAt string
	)

	err = db.QueryRow(`
		SELECT id, p_is, p_ger, p_egp, p_ia, p_km0, p_vg, p_symp_gain, created_at 
		FROM patient_parameters WHERE is_champion = 1 ORDER BY created_at DESC LIMIT 1
	`).Scan(
		&id, &pIS, &pGER, &pEGP, &pIA, &pKM0, &pVG, &sympGain, &createdAt,
	)
	if err != nil {
		log.Fatal(err)
	}

	fmt.Printf("Champion %d at %s:\n", id, createdAt)
	fmt.Printf("pIS (Insulin Sens): %.3f\n", pIS)
	fmt.Printf("pGER (Emptying):    %.3f\n", pGER)
	fmt.Printf("pEGP (Liver):       %.3f\n", pEGP)
	fmt.Printf("pIA (Ins Action):   %.3f\n", pIA)
	fmt.Printf("pKM0 (Clearance):   %.3f\n", pKM0)
	fmt.Printf("pVG (Vol Dist):     %.3f\n", pVG)
	fmt.Printf("Symp Gain:          %.3f\n", sympGain)
}
