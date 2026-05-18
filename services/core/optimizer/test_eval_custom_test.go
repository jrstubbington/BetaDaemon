package optimizer

import (
	"log"
	"testing"
	"betadaemon/core"
)

func TestEvaluateSystemIdRealData(t *testing.T) {
	db, err := core.InitDB("../betadaemon.db")
	if err != nil { log.Fatal(err) }
	defer db.Close()
	
	fullHistory := core.FetchRecentHistoryFromDB(8064)
	
	evalSteps := int(float64(len(fullHistory)) * 0.2)
	totalSteps := len(fullHistory)
	trainHistory := fullHistory[:totalSteps-evalSteps]

	currentChampion := core.GetCurrentChampionParameters()
	weight := core.GetPatientWeight()

	score1 := EvaluateSystemId(weight, currentChampion, trainHistory)
	
	baselineFast := []float64{currentChampion[0], currentChampion[1], currentChampion[2], 2.5}
	score2 := EvaluateSystemId(weight, baselineFast, trainHistory)

	log.Printf("Train Score Champ: %f", score1)
	log.Printf("Train Score Fast: %f", score2)
}
