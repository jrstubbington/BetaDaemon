package main

import (
	"encoding/json"
	"fmt"
	"log"
	"math"
	"net/http"
	"time"

	"betadaemon/core/model"
	"betadaemon/core/mpc"
	"betadaemon/core/solver"
)

var (
	lastCacheKey string
	lastResponse *OptimizeResponse
)

type OptimizeRequest struct {
	Weight        float64 `json:"weight"`
	CarbsG        float64 `json:"carbs_g"`
	SugarG        float64 `json:"sugar_g"`
	FatG          float64 `json:"fat_g"`
	ProteinG      float64 `json:"protein_g"`
	InfusionSite  string  `json:"infusion_site"`
}

type TrajectoryState struct {
	TimeMin       int     `json:"time_min"`
	IOB           float64 `json:"iob"`
	COB           float64 `json:"cob"`
	GutStomach    float64 `json:"gut_stomach"`
	GutIntestine  float64 `json:"gut_intestine"`
	Subq1         float64 `json:"subq_1"`
	Subq2         float64 `json:"subq_2"`
	PlasmaInsulin float64 `json:"plasma_insulin"`
	X1            float64 `json:"x1"`
	X2            float64 `json:"x2"`
	X3            float64 `json:"x3"`
	Q1            float64 `json:"q1"`
	Q2            float64 `json:"q2"`
}

type OptimizeResponse struct {
	BolusPlan mpc.BolusPlan     `json:"bolus_plan"`
	BgCurve   []float64         `json:"bg_curve"`
	History   []mpc.TimeStep    `json:"history"`
	States    []TrajectoryState `json:"states"`
}

func mapStateToTrajectoryState(timeMin int, state solver.BodyState, params solver.Parameters) TrajectoryState {
	// A standard pump's IOB only reflects BOLUS insulin, not the background basal.
	// Since our solver accurately tracks total physiological insulin (including basal),
	// we must subtract the steady-state basal mass to report a familiar number to the user.
	basalRateUI := params.Ke * 10.0 * params.VI * params.Weight // Assuming fasting I = 10.0 mU/L
	basalS2 := basalRateUI * params.TMaxI
	basalS1 := basalS2
	basalIOB := (basalS1 + basalS2) / 1000.0
	
	reportedIOB := ((state.S1 + state.S2) / 1000.0) - basalIOB
	if reportedIOB < 0 {
		reportedIOB = 0
	}

	return TrajectoryState{
		TimeMin:       timeMin,
		IOB:           reportedIOB,
		COB:           (state.D1 + state.D2) / 5.55,
		GutStomach:    state.D1 / 5.55,
		GutIntestine:  state.D2 / 5.55,
		Subq1:         state.S1 / 1000.0,
		Subq2:         state.S2 / 1000.0,
		PlasmaInsulin: state.I,
		X1:            state.X1,
		X2:            state.X2,
		X3:            state.X3,
		Q1:            state.Q1 / 5.55,
		Q2:            state.Q2 / 5.55,
	}
}

func enableCORS(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Access-Control-Allow-Origin", "*")
		w.Header().Set("Access-Control-Allow-Methods", "POST, GET, OPTIONS, PUT, DELETE")
		w.Header().Set("Access-Control-Allow-Headers", "Content-Type, Authorization")
		if r.Method == "OPTIONS" {
			w.WriteHeader(http.StatusOK)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func RunOptimization(req OptimizeRequest) (*OptimizeResponse, error) {
	// 1. Initialize Patient
	params := model.InitializePatient(req.Weight)

	// Nutritional labels list Sugar as a subset of Total Carbohydrates.
	// If the user only inputs Sugar, we assume Total Carbs = Sugar.
	totalCarbs := req.CarbsG
	if req.SugarG > totalCarbs {
		totalCarbs = req.SugarG
	}

	// Simple heuristic for Pizza Effect (Fat & Protein delay gastric emptying)
	// Sugar speeds it up. Minimum absorption time is ~15 mins.
	baseTMaxG := 40.0
	delay := (req.FatG * 1.5) + (req.ProteinG * 0.5)
	
	// Sugar ratio determines the speedup
	sugarRatio := 0.0
	if totalCarbs > 0 {
		sugarRatio = req.SugarG / totalCarbs
	}
	speedup := sugarRatio * 25.0 // Max speedup is 25 mins if 100% sugar
	
	params.TMaxG = baseTMaxG + delay - speedup
	if params.TMaxG < 15.0 {
		params.TMaxG = 15.0
	}

	// 2. Infusion Site Kinetics
	switch req.InfusionSite {
	case "Arm":
		params.TMaxI = 70.0
	case "Leg":
		params.TMaxI = 85.0
	default:
		// Abdomen is the baseline default
		params.TMaxI = 55.0
	}

	// 2. Fetch History and latest BG
	history := FetchHistoryFromDB()
	
	latestBG := 100.0
	if len(history) > 0 {
		latestBG = history[len(history)-1].BGError
	}

	// 3. Initial state RECONSTRUCTION
	// Instead of just starting at fasting, we replay the last 2 hours of history
	// to account for "Insulin on Board" (IOB) and "Carbs on Board" (COB).
	startingBG := 100.0
	if len(history) > 0 {
		startingBG = history[0].BGError
	}
	startingBGMmol := startingBG / 18.0182
	fastingInsulin := 10.0 // baseline
	state := model.GetFastingState(&params, startingBGMmol, fastingInsulin)

	var trajectoryStates []TrajectoryState

	// Replay history to "charge" the compartments with insulin and carbs on board
	for i, step := range history {
		if step.CarbsG > 0 {
			state.D1 += step.CarbsG * 5.55
		}
		if step.ActiveInsulin > 0 {
			state.S1 += step.ActiveInsulin * 1000.0
		}
		
		timeMin := (i - len(history)) * 5
		trajectoryStates = append(trajectoryStates, mapStateToTrajectoryState(timeMin, state, params))

		// Integrate forward by 5 minutes
		dt := 1.0
		for t := 0.0; t < 5.0; t += dt {
			state = solver.Integrate(t, state, params, dt, model.HovorkaEquations)
		}
	}

	// Force glucose compartments to match ACTUAL current BG to eliminate drift safely
	currentBGMmol := latestBG / 18.0182
	simulatedBGMmol := state.Q1 / (params.VG * params.Weight)
	if simulatedBGMmol > 0 {
		state.Q1 = currentBGMmol * (params.VG * params.Weight)
		
		// Record old EGP flux to preserve continuity
		oldEGP := params.EGP0 * params.Weight * math.Max(0.0, 1.0 - state.X3)

		// We keep X1, X2, X3 exactly as simulated from history (pure physics).
		// No artificial scaling is applied.
		
		// Set Q2 to its quasi-steady state to prevent massive K12*Q2 influx spikes
		state.Q2 = (state.X1 * state.Q1) / (params.K12 + state.X2)

		// Adjust EGP0 so that the new EGP exactly matches the old EGP at T=0,
		// preventing artificial "shoot up" spikes in the prediction.
		newX3Term := math.Max(0.001, 1.0 - state.X3)
		params.EGP0 = oldEGP / (params.Weight * newX3Term)
	} else {
		state.Q1 = currentBGMmol * (params.VG * params.Weight)
		state.Q2 = (state.X1 * state.Q1) / (params.K12 + state.X2)
	}
	
	// Add t=0 state
	trajectoryStates = append(trajectoryStates, mapStateToTrajectoryState(0, state, params))

	// 4. Run MPC Optimizer
	horizonMin := 360 // 6 hours
	maxBolus := 15.0

	bestPlan, trajectory := mpc.OptimizeBolus(state, params, history, horizonMin, maxBolus, totalCarbs)
	
	// Now re-run physics with bestPlan to get the state trajectory
	_, futureStates := mpc.PredictTrajectory(state, params, bestPlan, horizonMin, totalCarbs)

	for i, s := range futureStates {
		if i == 0 {
			continue // skip t=0 as we already added it
		}
		timeMin := i * 5
		trajectoryStates = append(trajectoryStates, mapStateToTrajectoryState(timeMin, s, params))
	}

	// Save the predicted trajectory for historical comparison
	SavePrediction(trajectory)

	resp := OptimizeResponse{
		BolusPlan: bestPlan,
		BgCurve:   trajectory,
		History:   history,
		States:    trajectoryStates,
	}
	
	return &resp, nil
}

func handleOptimize(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	var req OptimizeRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	// --- OPTIMIZATION CACHE ---
	// If the current BG and inputs are identical to the last run, return cached result.
	// Since we extracted RunOptimization, we can do cache check here or inside it.
	// We'll do it here.
	latestBG := 100.0
	history := FetchHistoryFromDB()
	if len(history) > 0 {
		latestBG = history[len(history)-1].BGError
	}
	cacheKey := fmt.Sprintf("%f-%f-%f-%f-%f-%s-%f", 
		req.Weight, req.CarbsG, req.SugarG, req.FatG, req.ProteinG, req.InfusionSite, latestBG)
	if lastResponse != nil && lastCacheKey == cacheKey {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(lastResponse)
		return
	}

	resp, err := RunOptimization(req)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	// Update cache
	lastCacheKey = cacheKey
	lastResponse = resp

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(resp)
}

type LogMealRequest struct {
	CarbsG   float64 `json:"carbs_g"`
	FatG     float64 `json:"fat_g"`
	ProteinG float64 `json:"protein_g"`
	SugarG   float64 `json:"sugar_g"`
}

func handleLogMeal(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var req LogMealRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	
	if err := LogMeal(req.CarbsG, req.FatG, req.ProteinG, req.SugarG); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	lastCacheKey = "" // Invalidate cache on new data
	w.WriteHeader(http.StatusOK)
}

type LogInsulinRequest struct {
	Units float64 `json:"units"`
	Type  string  `json:"type"`
}

func handleLogInsulin(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var req LogInsulinRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	
	if err := LogInsulin(req.Units, req.Type); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	lastCacheKey = "" // Invalidate cache on new data
	w.WriteHeader(http.StatusOK)
}

func handleGetPastPrediction(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	
	band, err := GetHistoricalForecastBand()
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	
	resp := struct {
		ForecastBand []ForecastBucket `json:"forecast_band"`
	}{
		ForecastBand: band,
	}
	
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(resp)
}

func handleGetHistory(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	
	// Default to 24 hours
	hours := 24
	
	data, err := GetHistoricalData(hours)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(data)
}

func StartAutonomousPredictor() {
	ticker := time.NewTicker(5 * time.Minute)
	for {
		<-ticker.C
		
		// Default values for autonomous prediction run
		req := OptimizeRequest{
			Weight:       83.91,
			InfusionSite: "Abdomen",
			CarbsG:       0.0,
			SugarG:       0.0,
			FatG:         0.0,
			ProteinG:     0.0,
		}
		
		log.Println("Running autonomous background prediction...")
		_, err := RunOptimization(req)
		if err != nil {
			log.Printf("Autonomous prediction error: %v", err)
		}
	}
}

func main() {
	InitDB()

	go StartAutonomousPredictor()

	mux := http.NewServeMux()
	mux.HandleFunc("/api/optimize", handleOptimize)
	mux.HandleFunc("/api/log/meal", handleLogMeal)
	mux.HandleFunc("/api/log/insulin", handleLogInsulin)
	mux.HandleFunc("/api/predictions/past", handleGetPastPrediction)
	mux.HandleFunc("/api/history", handleGetHistory)
	
	mux.HandleFunc("/health", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		w.Write([]byte("healthy"))
	})

	handler := enableCORS(mux)

	port := ":8080"
	fmt.Println("BetaDaemon Go API Server starting on port", port)
	if err := http.ListenAndServe(port, handler); err != nil {
		log.Fatal(err)
	}
}
