package main

import (
	"encoding/json"
	"fmt"
	"log"
	"math"
	"net/http"
	"strconv"
	"time"

	"betadaemon/core/model"
	"betadaemon/core/model/stubbington"
	"betadaemon/core/mpc"
	"betadaemon/core/optimizer"
	"betadaemon/core/solver"
)

var (
	lastCacheKey string
	lastResponse *OptimizeResponse

	// --- Dose Smoothing State ---
	// Tracks recent raw MPC recommendations to apply EMA smoothing and detect jitter.
	// Without this, single-tick BG noise can swing the recommendation by >1U between
	// consecutive 5-minute CGM readings ("bang-bang control"), which is dangerous.
	doseHistory     []DoseHistoryEntry
	doseHistoryLock = &struct{}{} // simple mutex placeholder — single-goroutine server
	lastDoseInputKey string       // tracks macro/model inputs to reset history on change
)

type OptimizeRequest struct {
	Weight         float64 `json:"weight"`
	CarbsG         float64 `json:"carbs_g"`
	SugarG         float64 `json:"sugar_g"`
	FatG           float64 `json:"fat_g"`
	ProteinG       float64 `json:"protein_g"`
	FiberG         float64 `json:"fiber_g"`
	GlycemicIndex  float64 `json:"glycemic_index"`
	InfusionSite   string  `json:"infusion_site"`
	ModelType      string  `json:"model_type"`
	EnableLSTM     bool    `json:"enable_lstm"`
	SimulateOnly   bool    `json:"simulate_only"`
	ManualBolus    float64 `json:"manual_bolus"`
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

// DoseHistoryEntry records a single raw MPC output for temporal smoothing.
type DoseHistoryEntry struct {
	Timestamp  time.Time
	RawDose    float64 // Raw MPC immediate bolus (before smoothing)
	TotalDose  float64 // Raw MPC total dose (immediate + delayed)
}

// StabilityAssessment provides anti-jitter safety metadata for the UI.
type StabilityAssessment struct {
	RawDose        float64 `json:"raw_dose"`         // Unsmoothed MPC output (for transparency)
	SmoothedDose   float64 `json:"smoothed_dose"`    // EMA-smoothed recommendation
	Confidence     string  `json:"confidence"`       // "high", "medium", "low"
	ConfidenceNote string  `json:"confidence_note"` // Human-readable explanation
	Variance       float64 `json:"variance"`         // Dose variance over window (U²)
	IsStable       bool    `json:"is_stable"`        // True if variance < threshold
	SensorAnomaly  bool    `json:"sensor_anomaly"`   // True if CGM reading was flagged as noise
}

// ClinicalRecommendation provides a parallel dose calculation based on the user's
// known insulin-to-carb ratio (ICR) and correction factor (CF). This serves as a
// sanity check while the physics model calibrates with more data.
type ClinicalRecommendation struct {
	CarbDose       float64 `json:"carb_dose"`       // Carbs / ICR
	CorrectionDose float64 `json:"correction_dose"` // (BG - Target) / CF, floored at 0
	TotalDose      float64 `json:"total_dose"`       // CarbDose + CorrectionDose
	ICR            float64 `json:"icr"`              // User's ICR setting
	CF             float64 `json:"cf"`               // User's CF setting
	TargetBG       float64 `json:"target_bg"`        // User's target BG
	CurrentBG      float64 `json:"current_bg"`       // BG used for correction calc
}

type OptimizeResponse struct {
	BolusPlan              mpc.BolusPlan            `json:"bolus_plan"`
	BgCurve                []float64                `json:"bg_curve"`
	History                []mpc.TimeStep           `json:"history"`
	States                 []TrajectoryState        `json:"states"`
	ConfidenceMetrics      mpc.ConfidenceMetrics    `json:"confidence_metrics"`
	IsCoherent             bool                     `json:"is_coherent"`
	CoherenceReason        string                   `json:"coherence_reason"`
	Stability              StabilityAssessment      `json:"stability"`
	ClinicalRecommendation ClinicalRecommendation   `json:"clinical_recommendation"`
	SensorAnomaly          bool                     `json:"-"` // Internal flag, surfaced via Stability
}

func mapStateToTrajectoryState(timeMin int, m solver.Model) TrajectoryState {
	state := m.GetStateVector()

	switch typedModel := m.(type) {
	case *model.HovorkaModel:
		params := typedModel.Params
		// Baseline basal states (approx)
		basalInsulin := 10.0
		rateUI := params.Ke * basalInsulin * params.VI * params.Weight
		basalS2 := rateUI * params.TMaxI
		basalS1 := basalS2
		basalIOB := (basalS1 + basalS2) / 1000.0

		reportedIOB := ((state[2] + state[3]) / 1000.0) - basalIOB
		if reportedIOB < 0 {
			reportedIOB = 0
		}

		return TrajectoryState{
			TimeMin:       timeMin,
			IOB:           reportedIOB,
			COB:           (state[8] + state[9]) / 5.55,
			GutStomach:    state[8] / 5.55,
			GutIntestine:  state[9] / 5.55,
			Subq1:         state[2] / 1000.0,
			Subq2:         state[3] / 1000.0,
			PlasmaInsulin: state[4],
			X1:            state[5],
			X2:            state[6],
			X3:            state[7],
			Q1:            state[0] / 5.55,
			Q2:            state[1] / 5.55,
		}
	case *model.UvaPadovaModel:
		uva := typedModel
		
		// The baseline subcutaneous insulin pool is determined by the continuous basal rate.
		// We calculate the exact steady state mass to subtract it from total IOB.
		I_in := uva.Params.InitBasalRatePmolMin

		var totalDepot float64
		var basalIOB float64
		if uva.EnableGlucagonResponse && len(state) >= 24 {
			// Transit chain: 5 compartments (state[7,8,17,18,19]) + lymphatic (state[23])
			totalDepot = state[7] + state[8] + state[17] + state[18] + state[19] + state[23]

			// CRITICAL: The transit rate at steady state is NOT baseKtr (0.073).
			// Continuous basal delivery adds niacinamide alongside insulin (AddInsulin
			// loads State[16]). The niacinamide ODE: dNia/dt = InsulinRate - Kn*Nia
			// reaches steady state at Nia_ss = InsulinRate/Kn. This non-zero Nia_ss
			// shifts kFast above baseKtr via the niaMix interpolation:
			//   niaMix = Nia_ss / (Nia_ss + 2000)
			//   kFast = baseKtr + niaMix * (fiaspKtr - baseKtr)
			//
			// Additionally, the transit chain is TWO-PHASE:
			//   Phase 1 (T1→T2→T3): rate = kFast (niacinamide-modulated)
			//   Phase 2 (T4→T5):    rate = kCap = 0.25 (fixed capillary crossing)
			// At steady state: T1=T2=T3 = I_in/kFast, T4=T5 = I_in/kCap
			baseKtr := 0.073
			fiaspKtr := 0.20
			kCap := 0.25
			Kn := uva.Params.Kn
			if Kn <= 0 {
				Kn = 0.05
			}
			niaSS := I_in / Kn                             // Steady-state niacinamide from continuous basal
			niaMix := niaSS / (niaSS + 2000.0)             // Same formula as Equations()
			kFastSS := baseKtr + niaMix*(fiaspKtr-baseKtr) // Actual transit rate at basal SS

			// T1=T2=T3 at kFast, T4=T5 at kCap, T_lymph at kLymph
			// Lymphatic receives fSlow=0.20 of T3's outflow at steady state
			kLymph := 0.012
			fSlow := 0.20
			lymphSS := fSlow * I_in / kLymph // SS lymphatic pool from basal drip
			basalIOB = (3*(I_in/kFastSS) + 2*(I_in/kCap) + lymphSS) / 6000.0
		} else {
			// Legacy 2-compartment
			totalDepot = state[7] + state[8]
			basalIsc1 := I_in / (uva.Params.Ka1 + uva.Params.Kd)
			basalIsc2 := (uva.Params.Kd / uva.Params.Ka2) * basalIsc1
			basalIOB = (basalIsc1 + basalIsc2) / 6000.0
		}

		// IOB = subcutaneous depot above basal + plasma/liver insulin above basal + action chain above zero
		// The subcutaneous depot only tracks insulin at the injection site. Once it clears
		// into plasma (Ip, Il) and the action chain (X, I1, Id), it's still actively working
		// for 2-4 hours. Without counting these compartments, IOB reads 0.00U within
		// 30-60 minutes of a Fiasp bolus despite significant ongoing insulin action.
		subcutaneousIOB := (totalDepot / 6000.0) - basalIOB
		if subcutaneousIOB < 0 {
			subcutaneousIOB = 0
		}

		// Plasma + liver insulin above basal steady state
		Ip_ss := uva.Params.Ipb * uva.Params.VI
		Il_ss := Ip_ss * uva.Params.M2 / (uva.Params.M1 + uva.Params.M6)
		plasmaExcess := (state[2] - Ip_ss) + (state[3] - Il_ss) // Ip + Il above SS
		if plasmaExcess < 0 {
			plasmaExcess = 0
		}
		plasmaIOB := plasmaExcess / 6000.0

		// Insulin action chain (X, I1, Id) — these are in concentration units (pmol/L).
		// At steady state X=0, I1=Ipb, Id=Ipb. Excess above SS drives glucose lowering.
		actionExcess := state[9] + (state[10] - uva.Params.Ipb) + (state[11] - uva.Params.Ipb)
		if actionExcess < 0 {
			actionExcess = 0
		}
		// Scale action chain contribution: these are concentrations (pmol/L),
		// convert to equivalent units using VI * BW for rough equivalence
		actionIOB := actionExcess * uva.Params.VI / 6000.0

		reportedIOB := subcutaneousIOB + plasmaIOB + actionIOB

		return TrajectoryState{
			TimeMin:       timeMin,
			IOB:           reportedIOB,
			COB:           (state[4] + state[5] + state[6]) / 1000.0,
			GutStomach:    state[4] / 1000.0,
			GutIntestine:  state[6] / 1000.0,
			Subq1:         state[7] / 6000.0,
			Subq2:         totalDepot / 6000.0, // Total depot in U
			PlasmaInsulin: state[2],
			X1:            state[9],
			X2:            0,
			X3:            0,
			Q1:            state[0] / 18.0182, // roughly scale Gp to mmol for display
			Q2:            state[1] / 18.0182,
		}
	case *stubbington.StubbingtonModel:
		sm := typedModel

		// Total SC insulin depot (T1-T5 + lymphatic)
		totalDepot := state[stubbington.StateT1] + state[stubbington.StateT2] +
			state[stubbington.StateT3] + state[stubbington.StateT4] +
			state[stubbington.StateT5] + state[stubbington.StateTLymph]

		// Steady-state basal depot calculation (same niacinamide-aware formula)
		I_in := sm.BasalRateUHr * 6000.0 / 60.0 // Convert U/hr → pmol/min
		Kn := sm.Params.Kn
		if Kn <= 0 {
			Kn = 0.05
		}
		niaSS := I_in / Kn
		niaMix := niaSS / (niaSS + 2000.0)
		kFastSS := sm.Params.BaseKtr + niaMix*(sm.Params.FiaspKtr-sm.Params.BaseKtr)
		kCap := 0.25
		kLymph := 0.012
		fSlow := 0.20
		lymphSS := fSlow * I_in / kLymph
		basalIOB := (3*(I_in/kFastSS) + 2*(I_in/kCap) + lymphSS) / 6000.0

		subcutaneousIOB := (totalDepot / 6000.0) - basalIOB
		if subcutaneousIOB < 0 {
			subcutaneousIOB = 0
		}

		// Plasma insulin above basal
		Ip_ss := sm.Params.Ipb * sm.Params.VI
		Il_ss := Ip_ss * sm.Params.M2 / (sm.Params.M1 + sm.Params.M6)
		plasmaExcess := (state[stubbington.StateIp] - Ip_ss) + (state[stubbington.StateIl] - Il_ss)
		if plasmaExcess < 0 {
			plasmaExcess = 0
		}
		plasmaIOB := plasmaExcess / 6000.0

		// Insulin action chain above steady state
		actionExcess := state[stubbington.StateX] + state[stubbington.StateXReceptor] +
			(state[stubbington.StateI1] - sm.Params.Ipb) + (state[stubbington.StateId] - sm.Params.Ipb)
		if actionExcess < 0 {
			actionExcess = 0
		}
		actionIOB := actionExcess * sm.Params.VI / 6000.0

		reportedIOB := subcutaneousIOB + plasmaIOB + actionIOB

		// COB: all gut macronutrient pools
		totalCOBmg := state[stubbington.StateQsto1Carb] + state[stubbington.StateQsto2Carb] +
			state[stubbington.StateQgutCarb] + state[stubbington.StateQstoFat] +
			state[stubbington.StateQgutFat] + state[stubbington.StateQstoProt]

		return TrajectoryState{
			TimeMin:       timeMin,
			IOB:           reportedIOB,
			COB:           totalCOBmg / 1000.0,
			GutStomach:    (state[stubbington.StateQsto1Carb] + state[stubbington.StateQsto2Carb]) / 1000.0,
			GutIntestine:  state[stubbington.StateQgutCarb] / 1000.0,
			Subq1:         state[stubbington.StateT1] / 6000.0,
			Subq2:         totalDepot / 6000.0,
			PlasmaInsulin: state[stubbington.StateIp],
			X1:            state[stubbington.StateXReceptor],
			X2:            state[stubbington.StateX],
			X3:            0,
			Q1:            state[stubbington.StateGp] / 18.0182,
			Q2:            state[stubbington.StateGt] / 18.0182,
		}
	default:
		return TrajectoryState{}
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
	// 1. Fetch History and latest BG
	// We use 8 hours of history: 2 hours to charge up the compartments, and 6 hours to evaluate the coherency of the base physics model.
	fullHistory := FetchExtendedHistoryFromDB(8)

	var history []mpc.TimeStep
	var contextHistory []mpc.TimeStep

	if len(fullHistory) >= 24 {
		contextHistory = fullHistory[:24] // First 2 hours
		history = fullHistory[24:]        // The remaining 6 hours
	} else {
		history = fullHistory
	}

	if len(history) == 0 {
		return nil, fmt.Errorf("insufficient recent CGM history to run optimizer")
	}

	latestBG := 100.0
	if len(history) > 0 {
		latestBG = history[len(history)-1].BGError
	}

	startingBG := 100.0
	if len(contextHistory) > 0 {
		startingBG = contextHistory[0].BGError
	} else if len(history) > 0 {
		startingBG = history[0].BGError
	}

	basalRate := 1.0
	if len(fullHistory) > 0 {
		basalRate = fullHistory[0].BasalRateUHr
	}

	// 2. Initialize Model
	var physModel solver.Model
	if req.ModelType == "uva_padova" || req.ModelType == "stubbington" || req.ModelType == "" {
		initialTimeSinceMeal := 0.0
		if len(contextHistory) > 0 {
			initialTimeSinceMeal = contextHistory[0].TimeSinceMeal
		} else {
			initialTimeSinceMeal = history[0].TimeSinceMeal
		}

		trueFastingAnchor := 110.0
		stubModel := stubbington.NewStubbingtonModel(req.Weight, trueFastingAnchor, basalRate, initialTimeSinceMeal)
		
		lastSite, _ := GetLatestSiteChange()
		if lastSite != nil {
			// Time from site change until the start of this simulation bucket
			bucketTime := time.Now()
			if len(history) > 0 {
				if t, err := time.Parse(time.RFC3339, history[0].Timestamp); err == nil {
					bucketTime = t
				}
			}
			stubModel.SiteAgeHours = bucketTime.Sub(lastSite.Timestamp).Hours()
			if stubModel.SiteAgeHours < 0 {
				stubModel.SiteAgeHours = 0
			}
		}

		lastSensor, _ := GetLatestSensorChange()
		if lastSensor != nil {
			bucketTime := time.Now()
			if len(history) > 0 {
				if t, err := time.Parse(time.RFC3339, history[0].Timestamp); err == nil {
					bucketTime = t
				}
			}
			stubModel.SensorAgeHours = bucketTime.Sub(lastSensor.Timestamp).Hours()
			if stubModel.SensorAgeHours < 0 {
				stubModel.SensorAgeHours = 0
			}
		}

		champParams := FetchChampionParameters()
		stubModel.ApplyTuning(champParams)

		// Gently inject the actual starting Dexcom reading
		stubModel.InjectBG(startingBG)

		physModel = stubModel
	} else if req.ModelType == "uva_padova_legacy" {
		initialTimeSinceMeal := 0.0
		if len(contextHistory) > 0 {
			initialTimeSinceMeal = contextHistory[0].TimeSinceMeal
		} else {
			initialTimeSinceMeal = history[0].TimeSinceMeal
		}

		trueFastingAnchor := 110.0
		uvaModel := model.NewUvaPadovaModel(req.Weight, trueFastingAnchor, basalRate, initialTimeSinceMeal)
		champParams := FetchChampionParameters()
		uvaModel.ApplyTuning(champParams)
		uvaModel.InjectBG(startingBG)

		physModel = uvaModel
	} else if req.ModelType == "uva_padova_baseline" {
		initialTimeSinceMeal := 0.0
		if len(contextHistory) > 0 {
			initialTimeSinceMeal = contextHistory[0].TimeSinceMeal
		} else {
			initialTimeSinceMeal = history[0].TimeSinceMeal
		}

		trueFastingAnchor := 110.0
		baselineModel := model.NewBaselineUvaPadovaModel(req.Weight, trueFastingAnchor, basalRate, initialTimeSinceMeal)
		baselineModel.InjectBG(startingBG)

		physModel = baselineModel
	} else {
		trueFastingAnchor := 110.0
		physModel = model.NewHovorkaModel(req.Weight, trueFastingAnchor/18.0182, 10.0)
		physModel.InjectBG(startingBG)
		hModel := physModel.(*model.HovorkaModel)
		// Modify TMaxI based on infusion site
		switch req.InfusionSite {
		case "Arm":
			hModel.Params.TMaxI = 70.0
		case "Leg":
			hModel.Params.TMaxI = 85.0
		default:
			hModel.Params.TMaxI = 55.0
		}
		// Adjust TMaxG based on macronutrients
		totalCarbs := req.CarbsG
		if req.SugarG > totalCarbs {
			totalCarbs = req.SugarG
		}
		delay := (req.FatG * 1.5) + (req.ProteinG * 0.5)
		sugarRatio := 0.0
		if totalCarbs > 0 {
			sugarRatio = req.SugarG / totalCarbs
		}
		speedup := sugarRatio * 25.0
		hModel.Params.TMaxG = 40.0 + delay - speedup
		if hModel.Params.TMaxG < 15.0 {
			hModel.Params.TMaxG = 15.0
		}
	}

	totalCarbs := req.CarbsG
	if req.SugarG > totalCarbs {
		totalCarbs = req.SugarG
	}

	var trajectoryStates []TrajectoryState

	var simulatedBGs []float64
	var actualBGs []float64

	// Charge compartments using context history
	var recentBGs []float64

	// Load medication doses for sympathetic drive PK initialization
	// We need 24+ hours to capture yesterday's dose still decaying (t½ ≈ 11hr)
	medicationDoses, _ := GetRecentMedicationDoses(48)
	medDoseIdx := 0

	for _, step := range contextHistory {
		physModel.SetBasalRate(step.BasalRateUHr)
		physModel.SetTimeSinceMeal(step.TimeSinceMeal)

		// Propagate wall-clock hour for circadian modifiers
		var stepTime time.Time
		if ts, err := time.Parse(time.RFC3339, step.Timestamp); err == nil {
			stepTime = ts
			wallHour := float64(ts.Hour()) + float64(ts.Minute())/60.0
			physModel.SetWallClockHour(wallHour)
		}

		// Inject medication doses that fall within this 5-minute timestep
		if mm, ok := physModel.(solver.MetabolicModel); ok && !stepTime.IsZero() {
			for medDoseIdx < len(medicationDoses) {
				doseTime, err := time.Parse(time.RFC3339, medicationDoses[medDoseIdx].Timestamp)
				if err != nil {
					medDoseIdx++
					continue
				}
				if doseTime.Before(stepTime.Add(5 * time.Minute)) {
					isXR := medicationDoses[medDoseIdx].Medication == "adderall_xr"
					mm.AddStimulantDose(medicationDoses[medDoseIdx].DoseMg, isXR)
					log.Printf("[Replay] Injected %.0fmg %s at step %s (dose logged at %s)",
						medicationDoses[medDoseIdx].DoseMg, medicationDoses[medDoseIdx].Medication,
						stepTime.Format("15:04"), doseTime.Format("15:04"))
					medDoseIdx++
				} else {
					break
				}
			}
		}

		// Propagate exercise intensity from step count
		activityLevel := step.StepRate / 120.0
		if activityLevel > 1.0 {
			activityLevel = 1.0
		}
		physModel.SetActivityLevel(activityLevel)

		if step.CarbsG > 0 {
			physModel.AddMeal(step.CarbsG, step.SugarsG, step.FatG, step.ProteinG, step.FiberG, step.GlycemicIndex)
		}
		if step.ActiveInsulin > 0 {
			physModel.AddInsulin(step.ActiveInsulin)
		}

		// Train Liver (Kalman Filter), no teleportation
		if step.BGError > 0 {
			recentBGs = append(recentBGs, step.BGError)
			if len(recentBGs) > 6 {
				recentBGs = recentBGs[1:]
			}
			if mm, ok := physModel.(solver.MetabolicModel); ok {
				mm.AdaptEGPFromBGs(recentBGs, step.TimeSinceMeal)
			}
		}

		dt := 1.0
		for t := 0.0; t < 5.0; t += dt {
			newState := solver.Integrate(t, physModel.GetStateVector(), dt, physModel.Equations)
			physModel.SetStateVector(newState)
		}
	}

	// Force match to actual BG at the start of evaluation window
	if len(contextHistory) > 0 {
		latestContextBG := contextHistory[len(contextHistory)-1].BGError
		physModel.InjectBG(latestContextBG)
	}

	// Replay history to evaluate the 6-hour window and record states for UI.
	// CRITICAL: Unlike the Ranks page (which free-runs to measure prediction accuracy),
	// the optimizer CONTINUES Kalman-like EGP corrections through the evaluation window.
	// The Ranks page tests "how good is the model over 6h without feedback?"
	// The optimizer needs "what is the best possible state estimate RIGHT NOW?"
	//
	// Without this, the model drifts 20-30 mg/dL over 6 hours of free-running,
	// causing the sensor guard to flag anomalies and the MPC to start from a
	// completely wrong internal state (wrong insulin compartments, wrong gut state,
	// wrong liver production rate).
	for i, step := range history {
		physModel.SetBasalRate(step.BasalRateUHr)
		physModel.SetTimeSinceMeal(step.TimeSinceMeal)

		// Propagate wall-clock hour for circadian modifiers
		var stepTime time.Time
		if ts, err := time.Parse(time.RFC3339, step.Timestamp); err == nil {
			stepTime = ts
			wallHour := float64(ts.Hour()) + float64(ts.Minute())/60.0
			physModel.SetWallClockHour(wallHour)
		}

		// Inject medication doses that fall within this evaluation timestep
		if mm, ok := physModel.(solver.MetabolicModel); ok && !stepTime.IsZero() {
			for medDoseIdx < len(medicationDoses) {
				doseTime, err := time.Parse(time.RFC3339, medicationDoses[medDoseIdx].Timestamp)
				if err != nil {
					medDoseIdx++
					continue
				}
				if doseTime.Before(stepTime.Add(5 * time.Minute)) {
					isXR := medicationDoses[medDoseIdx].Medication == "adderall_xr"
					mm.AddStimulantDose(medicationDoses[medDoseIdx].DoseMg, isXR)
					medDoseIdx++
				} else {
					break
				}
			}
		}

		// Propagate exercise intensity from step count
		activityLevel := step.StepRate / 120.0
		if activityLevel > 1.0 {
			activityLevel = 1.0
		}
		physModel.SetActivityLevel(activityLevel)

		if step.CarbsG > 0 {
			physModel.AddMeal(step.CarbsG, step.SugarsG, step.FatG, step.ProteinG, step.FiberG, step.GlycemicIndex)
		}
		if step.ActiveInsulin > 0 {
			physModel.AddInsulin(step.ActiveInsulin)
		}

		// Kalman-like correction: continuously adapt EGP to track reality
		// This keeps the model's liver production aligned with CGM trends
		if step.BGError > 0 {
			recentBGs = append(recentBGs, step.BGError)
			if len(recentBGs) > 6 {
				recentBGs = recentBGs[1:]
			}
			if mm, ok := physModel.(solver.MetabolicModel); ok {
				mm.AdaptEGPFromBGs(recentBGs, step.TimeSinceMeal)
			}
		}

		timeMin := (i - len(history)) * 5
		trajectoryStates = append(trajectoryStates, mapStateToTrajectoryState(timeMin, physModel))

		// Integrate forward by 5 minutes
		dt := 1.0
		for t := 0.0; t < 5.0; t += dt {
			newState := solver.Integrate(t, physModel.GetStateVector(), dt, physModel.Equations)
			physModel.SetStateVector(newState)
		}
		simulatedBGs = append(simulatedBGs, physModel.GetBG())
		actualBGs = append(actualBGs, step.BGError)
	}

	// Calculate RMSE to determine if model is coherent
	var sumSE float64
	for i := range simulatedBGs {
		err := simulatedBGs[i] - actualBGs[i]
		sumSE += err * err
	}
	rmse := 0.0
	if len(simulatedBGs) > 0 {
		rmse = math.Sqrt(sumSE / float64(len(simulatedBGs)))
	}

	isCoherent := true
	coherenceReason := ""
	if rmse > 35.0 {
		isCoherent = false
		coherenceReason = fmt.Sprintf("Model RMSE over the past 6 hours (%.1f mg/dL) exceeds the safety threshold of 35.0 mg/dL.", rmse)
	}
	// ─── Sensor Fault Detection ("Lie Detector") ───────────────────────────────
	// Use the physics model as a rigid physiological anchor to detect CGM noise,
	// compression lows, and sensor artifacts that would corrupt MPC optimization.
	//
	// The "Innovation" = CGM_reading - Model_prediction. If this exceeds what is
	// physiologically possible given the current insulin/food/exercise state, the
	// reading is flagged as a sensor anomaly and blended with the model's prediction.
	//
	// Ref: Kovatchev et al. 2006 (Innovation sequence in glucose estimation)
	modelBG := physModel.GetBG()
	innovation := latestBG - modelBG

	// Dynamic threshold based on current metabolic state
	// Base: Dexcom G6 MARD ~9%, plus sensor noise floor of ~8 mg/dL
	// At higher BGs, the absolute error allowed must be larger.
	sensorThreshold := math.Max(10.0, latestBG*0.09)
	sensorFlagged := false

	if mm, ok := physModel.(solver.MetabolicModel); ok {
		// Insulin action: when insulin is actively pulling BG down,
		// rapid changes are physiologically plausible → widen threshold
		insulinAction := mm.GetInsulinAction()
		if insulinAction > 0.01 {
			sensorThreshold += 10.0
		}

		// Active digestion: absorption spikes can cause rapid BG changes → widen threshold
		activeFood := mm.GetActiveFood()
		if activeFood > 500.0 {
			sensorThreshold += 8.0
		}

		// Exercise: muscle uptake can cause rapid BG drops that are real, not sensor noise
		if mm.GetActivityLevelValue() > 0.3 {
			sensorThreshold += 5.0
		}
	}

	if math.Abs(innovation) > sensorThreshold && isCoherent {
		// Only reject if the model itself is coherent (RMSE < 35).
		// If the model is incoherent, we can't trust it as a sensor validator.
		sensorFlagged = true

		// TREND-AWARE SENSOR GUARD
		// The original SensorGuard blended CGM readings toward the model regardless
		// of direction. This masked real hypos (blending 57→94) when the model was wrong.
		//
		// The fix: check the TREND in recent CGM history to distinguish:
		//   - Compression low: sudden single-point dip with no prior downtrend → blend
		//   - Real hypoglycemia: consistent multi-point downtrend → trust CGM
		//
		// For HIGH anomalies (CGM > model), always blend (false highs cause over-dosing).
		if innovation < 0 {
			// CGM reads LOWER than model — is this a compression low or a real drop?
			// Check if the last 4 CGM readings show a consistent downtrend.
			trendConfirmsLow := false
			if len(actualBGs) >= 4 {
				last4 := actualBGs[len(actualBGs)-4:]
				downSteps := 0
				for j := 1; j < len(last4); j++ {
					if last4[j] < last4[j-1] {
						downSteps++
					}
				}
				// 3 out of 3 transitions are downward → strong downtrend
				// 2 out of 3 → moderate trend (still trust CGM if BG is dangerously low)
				trendConfirmsLow = downSteps >= 2
			}

			if trendConfirmsLow || latestBG < 70 {
				// Trend supports the low, or BG is dangerously low regardless.
				// At <70 mg/dL, the safe action is ALWAYS to trust the CGM —
				// even if it IS a compression low, recommending insulin would be lethal.
				log.Printf("[SensorGuard] ANOMALY (LOW): CGM=%.1f Model=%.1f Innovation=%.1f → TRUSTING CGM (trend confirms: %v, BG<70: %v)",
					latestBG, modelBG, innovation, trendConfirmsLow, latestBG < 70)
				// latestBG stays as raw CGM
			} else {
				// Single-point dip with no supporting trend → probable compression low
				blendedBG := 0.7*modelBG + 0.3*latestBG
				log.Printf("[SensorGuard] ANOMALY (LOW): CGM=%.1f Model=%.1f Innovation=%.1f → Blended=%.1f (no downtrend, probable compression)",
					latestBG, modelBG, innovation, blendedBG)
				latestBG = blendedBG
			}
		} else {
			// CGM reads HIGHER than model → blend to prevent over-dosing from false highs
			blendedBG := 0.7*modelBG + 0.3*latestBG
			log.Printf("[SensorGuard] ANOMALY (HIGH): CGM=%.1f Model=%.1f Innovation=%.1f (threshold=±%.1f) → Blended=%.1f",
				latestBG, modelBG, innovation, sensorThreshold, blendedBG)
			latestBG = blendedBG
		}
	} else {
		log.Printf("[SensorGuard] OK: CGM=%.1f Model=%.1f Innovation=%.1f (threshold=±%.1f)",
			latestBG, modelBG, innovation, sensorThreshold)
	}
	_ = sensorFlagged // Will be surfaced to the UI in stability assessment

	// Force glucose compartments to match (validated) current BG to eliminate drift safely.
	// Compute the observed BG rate of change from the last 3 CGM readings (~15 min)
	// so the prediction inherits the slope rather than starting flat.
	bgRateMgDlMin := 0.0
	if len(actualBGs) >= 3 {
		// Linear regression over the last 3 points (15 minutes at 5-min intervals)
		// to get a robust rate estimate that smooths out single-point noise.
		// Least-squares slope for 3 equally-spaced points: (bg2 - bg0) / (2 * dt)
		bg0 := actualBGs[len(actualBGs)-3] // t-10min
		bg2 := actualBGs[len(actualBGs)-1] // t-0min (latest)
		bgRateMgDlMin = (bg2 - bg0) / (2.0 * 5.0) // mg/dL per minute
	} else if len(actualBGs) >= 2 {
		bg0 := actualBGs[len(actualBGs)-2]
		bg1 := actualBGs[len(actualBGs)-1]
		bgRateMgDlMin = (bg1 - bg0) / 5.0
	}
	if mm, ok := physModel.(solver.MetabolicModel); ok {
		mm.InjectBGWithRate(latestBG, bgRateMgDlMin)
	} else {
		physModel.InjectBG(latestBG)
	}

	// NOTE: We intentionally do NOT reset EGPOffset here, unlike evaluation.go.
	// The evaluation page resets EGPOffset to benchmark pure physics prediction accuracy.
	// The optimizer must KEEP the Kalman-adapted offset because it represents the best
	// estimate of the user's current liver glucose production rate. If the Kalman filter
	// learned EGPOffset = -3.0 (meaning real EGP is lower than the model's baseline Kp1),
	// resetting to 0 would make the model predict BG rising 60+ mg/dL higher than reality,
	// triggering dangerously large correction boluses (e.g., 9.4U at 160 mg/dL).
	// The optimizer needs the BEST forecast, not the most unbiased one.

	// Add t=0 state
	trajectoryStates = append(trajectoryStates, mapStateToTrajectoryState(0, physModel))

	// 4. Run MPC Optimizer
	horizonMin := 600 // 10 hours - long enough to fully resolve high-fat meals and late insulin
	maxBolus := 30.0

	var bestPlan mpc.BolusPlan
	var trajectory []float64
	var metrics mpc.ConfidenceMetrics

	if req.SimulateOnly {
		bestPlan = mpc.BolusPlan{
			ImmediateUnits: req.ManualBolus,
		}
		physModelForSim := physModel.Clone()
		trajectory, _ = mpc.PredictTrajectory(physModelForSim, bestPlan, horizonMin, totalCarbs, req.SugarG, req.FatG, req.ProteinG, req.FiberG, req.GlycemicIndex)
		// No confidence metrics for manual simulation
	} else {
		log.Printf("[MPC Input] BG=%.0f Carbs=%.0f Sugar=%.0f Fat=%.0f Protein=%.0f Fiber=%.0f Weight=%.1f",
			physModel.GetBG(), totalCarbs, req.SugarG, req.FatG, req.ProteinG, req.FiberG, req.Weight)
		bestPlan, trajectory, metrics = mpc.OptimizeBolus(physModel, history, horizonMin, maxBolus, totalCarbs, req.SugarG, req.FatG, req.ProteinG, req.FiberG, req.GlycemicIndex, req.EnableLSTM)
		log.Printf("[MPC Result] Immediate=%.1fU Delayed=%.1fU PreBolus=%dmin Delay=%dmin",
			bestPlan.ImmediateUnits, bestPlan.DelayedUnits, bestPlan.PreBolusMin, bestPlan.DelayMin)
	}

	// Now re-run physics with bestPlan to get the state trajectory
	physModelCopy := physModel.Clone()
	_, futureStates := mpc.PredictTrajectory(physModelCopy, bestPlan, horizonMin, totalCarbs, req.SugarG, req.FatG, req.ProteinG, req.FiberG, req.GlycemicIndex)

	for i, s := range futureStates {
		if i == 0 {
			continue // skip t=0 as we already added it
		}
		timeMin := i * 5
		tempClone := physModel.Clone()
		tempClone.SetStateVector(s)
		trajectoryStates = append(trajectoryStates, mapStateToTrajectoryState(timeMin, tempClone))
	}

	// Save a RAW prediction (no MPC corrections) for the dashboard.
	// The dashboard should show "what will happen given everything currently in
	// the system" — not what WOULD happen if we applied a planned correction.
	// Only the optimizer UI should show the MPC-corrected trajectory.
	rawPlan := mpc.BolusPlan{} // Zero bolus = pure physics forward projection
	rawModelCopy := physModel.Clone()
	rawTrajectory, _ := mpc.PredictTrajectory(rawModelCopy, rawPlan, horizonMin, totalCarbs, req.SugarG, req.FatG, req.ProteinG, req.FiberG, req.GlycemicIndex)
	SavePrediction(rawTrajectory)

	// Compute clinical recommendation from user's known ICR/CF ratios
	userSettings := GetUserSettings()
	carbDose := 0.0
	if userSettings.ICR > 0 {
		carbDose = totalCarbs / userSettings.ICR
	}
	correctionDose := 0.0
	if userSettings.CF > 0 && latestBG > userSettings.TargetBG {
		correctionDose = (latestBG - userSettings.TargetBG) / userSettings.CF
	}
	clinicalTotal := carbDose + correctionDose
	// Round to nearest 0.1
	carbDose = math.Round(carbDose*10) / 10
	correctionDose = math.Round(correctionDose*10) / 10
	clinicalTotal = math.Round(clinicalTotal*10) / 10

	resp := OptimizeResponse{
		BolusPlan:         bestPlan,
		BgCurve:           trajectory,
		History:           history,
		States:            trajectoryStates,
		ConfidenceMetrics: metrics,
		IsCoherent:        isCoherent,
		CoherenceReason:   coherenceReason,
		SensorAnomaly:     sensorFlagged,
		ClinicalRecommendation: ClinicalRecommendation{
			CarbDose:       carbDose,
			CorrectionDose: correctionDose,
			TotalDose:      clinicalTotal,
			ICR:            userSettings.ICR,
			CF:             userSettings.CF,
			TargetBG:       userSettings.TargetBG,
			CurrentBG:      latestBG,
		},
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
	cacheKey := fmt.Sprintf("%f-%f-%f-%f-%f-%s-%s-%t-%f",
		req.Weight, req.CarbsG, req.SugarG, req.FatG, req.ProteinG, req.InfusionSite, req.ModelType, req.EnableLSTM, latestBG)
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

	// --- Dose Smoothing & Confidence Assessment ---
	// Skip smoothing for manual simulation mode (user is exploring "what-if" scenarios)
	if !req.SimulateOnly {
		rawDose := resp.BolusPlan.ImmediateUnits + resp.BolusPlan.DelayedUnits

		// 0. Reset dose history if the optimization INPUTS changed.
		// Food boluses and corrections are fundamentally different problems —
		// averaging a 10U food bolus with a 0.8U correction produces nonsense.
		inputKey := fmt.Sprintf("%f-%f-%f-%f-%s-%s-%t",
			req.CarbsG, req.SugarG, req.FatG, req.ProteinG, req.InfusionSite, req.ModelType, req.EnableLSTM)
		if inputKey != lastDoseInputKey {
			log.Printf("[Optimizer] Input changed (%s → %s), resetting dose history", lastDoseInputKey, inputKey)
			doseHistory = nil
			lastDoseInputKey = inputKey
		}

		// 1. Record this raw MPC output
		now := time.Now()
		doseHistory = append(doseHistory, DoseHistoryEntry{
			Timestamp: now,
			RawDose:   resp.BolusPlan.ImmediateUnits,
			TotalDose: rawDose,
		})

		// Prune entries older than 15 minutes
		cutoff := now.Add(-15 * time.Minute)
		pruned := make([]DoseHistoryEntry, 0, len(doseHistory))
		for _, e := range doseHistory {
			if e.Timestamp.After(cutoff) {
				pruned = append(pruned, e)
			}
		}
		doseHistory = pruned

		// 2. Apply Exponential Moving Average (EMA) smoothing
		//    Alpha = 2/(N+1) where N = number of samples in window.
		//    With 3 samples (15 min at 5-min ticks): alpha = 0.50
		//    With 1 sample (first tick): use raw dose directly
		smoothedDose := rawDose
		if len(doseHistory) > 1 {
			alpha := 2.0 / (float64(len(doseHistory)) + 1.0)
			// Start EMA from the oldest entry, roll forward
			ema := doseHistory[0].TotalDose
			for i := 1; i < len(doseHistory); i++ {
				ema = alpha*doseHistory[i].TotalDose + (1.0-alpha)*ema
			}
			smoothedDose = ema
		}

		// 3. Calculate variance over the window
		var sumDose, sumDose2 float64
		for _, e := range doseHistory {
			sumDose += e.TotalDose
			sumDose2 += e.TotalDose * e.TotalDose
		}
		n := float64(len(doseHistory))
		meanDose := sumDose / n
		variance := (sumDose2 / n) - (meanDose * meanDose)
		if variance < 0 {
			variance = 0 // floating-point guard
		}

		// 4. Assess confidence
		confidence := "high"
		confidenceNote := ""
		isStable := true

		// Check temporal variance (jitter detection)
		// Variance > 0.25 U² means std dev > 0.5U — significant oscillation
		if variance > 0.25 && len(doseHistory) >= 2 {
			isStable = false
			confidence = "low"
			stdDev := math.Sqrt(variance)
			confidenceNote = fmt.Sprintf("Dose recommendation is volatile (σ=%.1fU over %d readings). Consider waiting for stabilization.", stdDev, len(doseHistory))
		}

		// Check physics vs LSTM divergence (if LSTM is enabled)
		if req.EnableLSTM && confidence != "low" {
			// Run physics-only to compare
			physicsReq := req
			physicsReq.EnableLSTM = false
			physicsResp, physErr := RunOptimization(physicsReq)
			if physErr == nil {
				physicsDose := physicsResp.BolusPlan.ImmediateUnits + physicsResp.BolusPlan.DelayedUnits
				delta := math.Abs(rawDose - physicsDose)
				if delta > 0.5 {
					confidence = "low"
					confidenceNote = fmt.Sprintf("Physics model (%.1fU) and LSTM model (%.1fU) disagree by %.1fU. Consider using physics-only or waiting.", physicsDose, rawDose, delta)
				} else if delta > 0.2 {
					if confidence == "high" {
						confidence = "medium"
					}
					confidenceNote = fmt.Sprintf("Minor model disagreement (Δ%.1fU). Recommendation is likely safe.", delta)
				}
			}
		}

		// Check if we have enough history for a confident recommendation
		// Instead of blindly requiring 2+ ticks (which forces a 5-10 min wait),
		// use the model's own stability as evidence. If the last 2 CGM readings
		// are within ±5 mg/dL and the model is coherent, the physics engine
		// already validates the BG trajectory — a single MPC result is trustworthy.
		if len(doseHistory) < 2 && confidence == "high" {
			recentBGStable := false
			if len(resp.History) >= 2 {
				last := resp.History[len(resp.History)-1].BGError
				prev := resp.History[len(resp.History)-2].BGError
				if math.Abs(last-prev) <= 5.0 {
					recentBGStable = true
				}
			}

			if !recentBGStable || !resp.IsCoherent {
				// BG is changing rapidly or model is incoherent — not safe to trust single tick
				confidence = "medium"
				if confidenceNote == "" {
					confidenceNote = "First reading with unstable BG — wait for 1 additional CGM tick to confirm."
				}
			}
			// If BG is stable and model is coherent, keep "high" — no wait needed
		}

		// Check for sensor anomaly (from physics-based fault detection)
		if resp.SensorAnomaly {
			if confidence == "high" {
				confidence = "medium"
			}
			sensorNote := "⚡ Sensor anomaly detected — CGM reading was blended with physics model prediction."
			if confidenceNote != "" {
				confidenceNote = sensorNote + " " + confidenceNote
			} else {
				confidenceNote = sensorNote
			}
		}

		// 5. Clamp smoothed dose to the confidence metric range
		// The EMA can smooth WITHIN the safe zone but must never push beyond what
		// the current MPC evaluation considers safe. Without this, stale history
		// (e.g., a 9.4U from a broken build) can poison the output for 15 minutes.
		maxSafe := resp.ConfidenceMetrics.MaxTotalDose
		minSafe := resp.ConfidenceMetrics.MinTotalDose
		if maxSafe > 0 && smoothedDose > maxSafe {
			log.Printf("[Optimizer] Clamping smoothed dose %.1fU → %.1fU (confidence ceiling)", smoothedDose, maxSafe)
			smoothedDose = maxSafe
		}
		if minSafe > 0 && smoothedDose < minSafe {
			log.Printf("[Optimizer] Clamping smoothed dose %.1fU → %.1fU (confidence floor)", smoothedDose, minSafe)
			smoothedDose = minSafe
		}

		// Apply smoothed dose back to the plan
		// Preserve the original split ratio but scale to the smoothed total
		if rawDose > 0 {
			scale := smoothedDose / rawDose
			resp.BolusPlan.ImmediateUnits *= scale
			resp.BolusPlan.DelayedUnits *= scale
		}

		resp.Stability = StabilityAssessment{
			RawDose:        rawDose,
			SmoothedDose:   smoothedDose,
			Confidence:     confidence,
			ConfidenceNote: confidenceNote,
			Variance:       variance,
			IsStable:       isStable,
			SensorAnomaly:  resp.SensorAnomaly,
		}

		log.Printf("[Optimizer] Raw=%.1fU Smoothed=%.1fU Confidence=%s Variance=%.3f Window=%d",
			rawDose, smoothedDose, confidence, variance, len(doseHistory))
	}

	// Update cache
	lastCacheKey = cacheKey
	lastResponse = resp

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(resp)
}

type LogMealRequest struct {
	Name          string  `json:"name"`
	CarbsG        float64 `json:"carbs_g"`
	FatG          float64 `json:"fat_g"`
	ProteinG      float64 `json:"protein_g"`
	SugarG        float64 `json:"sugar_g"`
	FiberG        float64 `json:"fiber_g"`
	GlycemicIndex int     `json:"glycemic_index"`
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

	if err := LogMeal(req.Name, req.CarbsG, req.FatG, req.ProteinG, req.SugarG, req.FiberG, req.GlycemicIndex); err != nil {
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

type ExecutePlanRequest struct {
	Name           string  `json:"name"`
	CarbsG         float64 `json:"carbs_g"`
	FatG           float64 `json:"fat_g"`
	ProteinG       float64 `json:"protein_g"`
	SugarG         float64 `json:"sugar_g"`
	FiberG         float64 `json:"fiber_g"`
	GlycemicIndex  int     `json:"glycemic_index"`
	ImmediateUnits float64 `json:"immediate_units"`
	DelayedUnits   float64 `json:"delayed_units"`
	PreBolusMin    int     `json:"prebolus_min"`
	DelayMin       int     `json:"delay_min"`
	LogbookEntry   RecommendationLogEntry `json:"logbook_entry"`
}

func handleExecutePlan(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var req ExecutePlanRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	now := time.Now().UTC()

	// 1. Immediate Bolus
	if req.ImmediateUnits > 0 {
		if err := LogInsulinWithTime(now, req.ImmediateUnits, "rapid"); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
	}

	// 2. Meal
	mealTime := now.Add(time.Duration(req.PreBolusMin) * time.Minute)
	if req.CarbsG > 0 || req.FatG > 0 || req.ProteinG > 0 {
		if err := LogMealWithTime(mealTime, req.Name, req.CarbsG, req.FatG, req.ProteinG, req.SugarG, req.FiberG, req.GlycemicIndex); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
	}

	// 3. Delayed Bolus
	if req.DelayedUnits > 0 {
		delayedTime := mealTime.Add(time.Duration(req.DelayMin) * time.Minute)
		if err := LogInsulinWithTime(delayedTime, req.DelayedUnits, "rapid"); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
	}

	// 4. Save to Logbook
	id, err := SaveRecommendationLog(req.LogbookEntry)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	lastCacheKey = "" // Invalidate cache on new data
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]int64{"logbook_id": id})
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

func handleGetLatestPrediction(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	resp, err := GetLatestPrediction()
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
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
	hoursStr := r.URL.Query().Get("hours")
	if hoursStr != "" {
		if h, err := strconv.Atoi(hoursStr); err == nil && h > 0 {
			hours = h
		}
	}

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
			Weight:       81.87,
			InfusionSite: "Abdomen",
			CarbsG:       0.0,
			SugarG:       0.0,
			FatG:         0.0,
			ProteinG:     0.0,
			ModelType:    "stubbington",
			EnableLSTM:   false,
		}

		log.Println("Running autonomous background prediction...")
		_, err := RunOptimization(req)
		if err != nil {
			log.Printf("Autonomous prediction error: %v", err)
		}
	}
}

func StartDailySystemIdPipeline() {
	// Wait 5 seconds before first run to ensure system is up
	time.Sleep(5 * time.Second)

	// We'll run it immediately on startup, and then every 24 hours.
	for {
		log.Println("[SystemID] Triggering daily parameter estimation pipeline...")
		weight := 81.87 // Default weight for now

		// 28 days of history (4 weeks) for broad parameter estimation
		history := FetchExtendedHistoryFromDB(28 * 24)
		currentChampion := FetchChampionParameters()

		// Fetch medication doses spanning the training window + 48hr PK tail
		// so the SystemID can properly model Adderall-driven EGP boosts
		// instead of compensating with extreme IS/IA values.
		rawMedDoses, _ := GetRecentMedicationDoses(28*24 + 48)
		var medDoses []optimizer.MedicationDose
		for _, d := range rawMedDoses {
			medDoses = append(medDoses, optimizer.MedicationDose{
				ID:         d.ID,
				Timestamp:  d.Timestamp,
				Medication: d.Medication,
				DoseMg:     d.DoseMg,
				Notes:      d.Notes,
			})
		}

		promoted, newParams, champRMSE, chalRMSE := optimizer.RunSystemIdPipeline(weight, history, currentChampion, medDoses)

		if promoted {
			log.Printf("[SystemID] Saving new challenger parameters! RMSE improved from %.2f to %.2f", champRMSE, chalRMSE)
			_ = SaveChallengerParameters(newParams, chalRMSE, true)
		} else {
			// Save challenger for telemetry/history but don't promote
			_ = SaveChallengerParameters(newParams, chalRMSE, false)
		}

		// Sleep 24 hours
		time.Sleep(24 * time.Hour)
	}
}

func handleGetPhysiology(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	params := FetchChampionParameters()

	// Compute coherence score against clinical norms
	coherence := optimizer.ComputeCoherenceScore(params)

	resp := struct {
		InsulinSensitivity    float64                  `json:"insulin_sensitivity_multiplier"`
		GastricEmptyingRate   float64                  `json:"gastric_emptying_multiplier"`
		EndogenousGlucoseProd float64                  `json:"egp_multiplier"`
		InsulinActionSpeed    float64                  `json:"insulin_action_speed_multiplier"`
		CarbBioavailability   float64                  `json:"carb_bioavailability_multiplier"`
		Km0Multiplier         float64                  `json:"km0_multiplier"`
		Coherence             optimizer.CoherenceResult `json:"coherence"`
	}{
		InsulinSensitivity:    params[0],
		GastricEmptyingRate:   params[1],
		EndogenousGlucoseProd: params[2],
		Coherence:             coherence,
	}

	if len(params) > 3 {
		resp.InsulinActionSpeed = params[3]
	} else {
		resp.InsulinActionSpeed = 1.0
	}

	if len(params) > 4 {
		resp.CarbBioavailability = params[4]
	} else {
		resp.CarbBioavailability = 1.0
	}

	if len(params) > 15 {
		resp.Km0Multiplier = params[15]
	} else {
		resp.Km0Multiplier = 1.0 // GDE fixed — molecular constant
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(resp)
}

func handleGetTrends(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	days := 7
	if d := r.URL.Query().Get("days"); d != "" {
		if parsed, err := strconv.Atoi(d); err == nil && parsed > 0 && parsed <= 30 {
			days = parsed
		}
	}

	data, err := GetTrendOverlayData(days)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(data)
}

func handleLogMedication(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	var req struct {
		Medication string  `json:"medication"`
		DoseMg     float64 `json:"dose_mg"`
		Notes      string  `json:"notes"`
		Timestamp  string  `json:"timestamp"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "Invalid request body", http.StatusBadRequest)
		return
	}

	if req.Medication == "" {
		req.Medication = "adderall_xr"
	}
	if req.DoseMg <= 0 {
		req.DoseMg = 20.0
	}

	ts := time.Now()
	if req.Timestamp != "" {
		parsed, err := time.Parse(time.RFC3339, req.Timestamp)
		if err == nil {
			ts = parsed
		}
	}

	if err := LogMedicationDose(ts, req.Medication, req.DoseMg, req.Notes); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]interface{}{
		"status":     "ok",
		"medication": req.Medication,
		"dose_mg":    req.DoseMg,
	})
}

func handleGetMedications(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	hours := 48
	if h := r.URL.Query().Get("hours"); h != "" {
		if parsed, err := strconv.Atoi(h); err == nil && parsed > 0 && parsed <= 720 {
			hours = parsed
		}
	}

	doses, err := GetRecentMedicationDoses(hours)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	if doses == nil {
		doses = []MedicationDose{}
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(doses)
}

func main() {
	InitDB()

	go StartAutonomousPredictor()
	go StartDailySystemIdPipeline()

	mux := http.NewServeMux()
	mux.HandleFunc("/api/optimize", handleOptimize)
	mux.HandleFunc("/api/physiology", handleGetPhysiology)
	mux.HandleFunc("/api/log/meal", handleLogMeal)
	mux.HandleFunc("/api/log/insulin", handleLogInsulin)
	mux.HandleFunc("/api/log/site_change", handleLogSiteChange)
	mux.HandleFunc("/api/site_change/latest", handleGetLatestSiteChange)
	mux.HandleFunc("/api/log/sensor_change", handleLogSensorChange)
	mux.HandleFunc("/api/sensor_change/latest", handleGetLatestSensorChange)
	mux.HandleFunc("/api/log/execute", handleExecutePlan)
	mux.HandleFunc("/api/log/medication", handleLogMedication)
	mux.HandleFunc("/api/medications", func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case "GET":
			handleGetMedications(w, r)
		case "DELETE":
			idStr := r.URL.Query().Get("id")
			if idStr == "" {
				http.Error(w, "missing id param", http.StatusBadRequest)
				return
			}
			id := 0
			fmt.Sscanf(idStr, "%d", &id)
			if err := DeleteMedicationDose(id); err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			json.NewEncoder(w).Encode(map[string]string{"status": "deleted"})
		default:
			http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		}
	})
	mux.HandleFunc("/api/predictions/past", handleGetPastPrediction)
	mux.HandleFunc("/api/predictions/latest", handleGetLatestPrediction)
	mux.HandleFunc("/api/history", handleGetHistory)
	mux.HandleFunc("/api/trends", handleGetTrends)
	mux.HandleFunc("/api/leaderboard", handleLeaderboard)
	mux.HandleFunc("/api/casestudies", handleCaseStudies)
	mux.HandleFunc("/api/casestudies/autodetect", handleAutoDetectCaseStudies)
	mux.HandleFunc("/api/casestudies/star", handleCaseStudyStar)
	mux.HandleFunc("/api/casestudies/notes", handleCaseStudyNotes)
	mux.HandleFunc("/api/settings", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Access-Control-Allow-Origin", "*")
		w.Header().Set("Access-Control-Allow-Methods", "GET, PUT, OPTIONS")
		w.Header().Set("Access-Control-Allow-Headers", "Content-Type")
		switch r.Method {
		case "GET":
			settings := GetUserSettings()
			w.Header().Set("Content-Type", "application/json")
			json.NewEncoder(w).Encode(settings)
		case "PUT":
			var settings UserSettings
			if err := json.NewDecoder(r.Body).Decode(&settings); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			if err := SaveUserSettings(settings); err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			json.NewEncoder(w).Encode(settings)
		case "OPTIONS":
			w.WriteHeader(http.StatusOK)
		default:
			http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		}
	})
	mux.HandleFunc("/api/foods", func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case "GET":
			handleGetFoods(w, r)
		case "POST":
			handleAddFood(w, r)
		case "PUT":
			handleEditFood(w, r)
		case "DELETE":
			handleDeleteFood(w, r)
		case "OPTIONS":
			w.Header().Set("Access-Control-Allow-Origin", "*")
			w.Header().Set("Access-Control-Allow-Methods", "GET, POST, PUT, DELETE, OPTIONS")
			w.Header().Set("Access-Control-Allow-Headers", "Content-Type")
			w.WriteHeader(http.StatusOK)
		default:
			http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		}
	})

	mux.HandleFunc("/api/meals", func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet:
			meals, err := GetMeals()
			if err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			json.NewEncoder(w).Encode(meals)
		case http.MethodPut:
			var m Meal
			if err := json.NewDecoder(r.Body).Decode(&m); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			if err := UpdateMeal(m.ID, m.Timestamp, m.Name, m.CarbsG, m.FatG, m.ProteinG, m.SugarG, m.FiberG); err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
			lastCacheKey = "" // Invalidate cache
			w.WriteHeader(http.StatusOK)
		case http.MethodDelete:
			var req struct {
				ID int `json:"id"`
			}
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			if err := DeleteMeal(req.ID); err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
			lastCacheKey = "" // Invalidate cache
			w.WriteHeader(http.StatusOK)
		default:
			http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		}
	})

	// Recommendation Logbook API
	mux.HandleFunc("/api/logbook", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.Method {
		case "GET":
			entries := FetchRecommendationLog(50)
			if entries == nil {
				entries = []RecommendationLogEntry{}
			}
			json.NewEncoder(w).Encode(entries)
		case "POST":
			var entry RecommendationLogEntry
			if err := json.NewDecoder(r.Body).Decode(&entry); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			id, err := SaveRecommendationLog(entry)
			if err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
			json.NewEncoder(w).Encode(map[string]int64{"id": id})
		case "PUT":
			var req struct {
				ID           int      `json:"id"`
				ActualDose   *float64 `json:"actual_dose"`
				UserNotes    *string  `json:"user_notes"`
				Outcome2hrBG *float64 `json:"outcome_2hr_bg"`
				OutcomeNotes *string  `json:"outcome_notes"`
				UserAction   *string  `json:"user_action"`
			}
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			if err := UpdateRecommendationLog(req.ID, req.ActualDose, req.UserNotes, req.Outcome2hrBG, req.OutcomeNotes, req.UserAction); err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
			json.NewEncoder(w).Encode(map[string]string{"status": "updated"})
		default:
			http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		}
	})

	// CGM range query for logbook prediction overlay
	mux.HandleFunc("/api/cgm", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		startStr := r.URL.Query().Get("start")
		durationMin := 360 // default 6 hours
		if d := r.URL.Query().Get("duration"); d != "" {
			if v, err := strconv.Atoi(d); err == nil && v > 0 && v <= 720 {
				durationMin = v
			}
		}
		startTime, err := time.Parse("2006-01-02 15:04:05", startStr)
		if err != nil {
			startTime, err = time.Parse(time.RFC3339, startStr)
			if err != nil {
				http.Error(w, "invalid start param", http.StatusBadRequest)
				return
			}
		}
		endTime := startTime.Add(time.Duration(durationMin) * time.Minute)
		rows, err := db.Query(`SELECT timestamp, value_mgdl FROM bg_readings WHERE timestamp >= ? AND timestamp <= ? ORDER BY timestamp ASC`, startTime, endTime)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		defer rows.Close()
		type Point struct {
			MinOffset float64 `json:"min"`
			Value     float64 `json:"value"`
		}
		var points []Point
		for rows.Next() {
			var ts time.Time
			var val float64
			if err := rows.Scan(&ts, &val); err == nil {
				offset := ts.Sub(startTime).Minutes()
				points = append(points, Point{MinOffset: offset, Value: val})
			}
		}
		if points == nil {
			points = []Point{}
		}
		json.NewEncoder(w).Encode(points)
	})

	// Ablation Study API
	mux.HandleFunc("/api/ablation/run", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method != http.MethodPost {
			http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
			return
		}

		progress := optimizer.GetAblationProgress()
		if progress.Running {
			json.NewEncoder(w).Encode(map[string]interface{}{
				"status":  "already_running",
				"current": progress.CurrentConfig,
				"done":    progress.CompletedNum,
				"total":   progress.TotalConfigs,
			})
			return
		}

		// Check for ?fresh=true to force a full restart
		fresh := r.URL.Query().Get("fresh") == "true"

		// Launch ablation study in background goroutine
		go func() {
			weight := 81.87 // Default weight
			history := FetchExtendedHistoryFromDB(28 * 24)
			productionParams := FetchChampionParameters()

			rawMedDoses, _ := GetRecentMedicationDoses(28*24 + 48)
			var medDoses []optimizer.MedicationDose
			for _, d := range rawMedDoses {
				medDoses = append(medDoses, optimizer.MedicationDose{
					ID:         d.ID,
					Timestamp:  d.Timestamp,
					Medication: d.Medication,
					DoseMg:     d.DoseMg,
					Notes:      d.Notes,
				})
			}

			// Resumability: fetch configs already completed in the DB
			var completedConfigs map[string]bool
			if fresh {
				ClearAblationResults()
				completedConfigs = nil
			} else {
				completedConfigs = FetchCompletedAblationConfigs("default")
			}

			// SaveFunc callback: checkpoint each result immediately to DB
			saveFunc := func(result optimizer.AblationStudyResult) error {
				return SaveAblationResult(AblationResult{
					StudyID:      "default",
					ConfigName:   result.ConfigName,
					Description:  result.Description,
					ExtRef:       result.ExtRef,
					EvalRMSE:     result.RMSE,
					Params:       result.LearnedParams,
					Divergence:   result.Divergence,
					Predictions:  result.Predictions,
					Actuals:      result.Actuals,
					CGEGAOverall: result.CGEGAOverall,
					CGEGABenign:  result.CGEGABenign,
					CGEGAHypo:    result.CGEGAHypo,
					CGEGAEu:      result.CGEGAEu,
					CGEGAHyper:   result.CGEGAHyper,
				})
			}

			// CG-EGA callback: bridges optimizer package → main package CGEGA()
			cgegaFunc := func(predictions, actuals []float64, dtMinutes float64) (overall, benign, hypo, eu, hyper float64) {
				scores := CGEGA(predictions, actuals, dtMinutes)
				return scores.OverallAccurate, scores.OverallBenign, scores.HypoAccurate, scores.EuAccurate, scores.HyperAccurate
			}

			optimizer.RunAblationStudy(weight, history, productionParams, medDoses, completedConfigs, saveFunc, cgegaFunc)

			log.Printf("[Ablation] Study pipeline finished.")
		}()

		if fresh {
			json.NewEncoder(w).Encode(map[string]string{"status": "started_fresh"})
		} else {
			completed := FetchCompletedAblationConfigs("default")
			json.NewEncoder(w).Encode(map[string]interface{}{
				"status":           "started",
				"resuming_from":    len(completed),
			})
		}
	})

	mux.HandleFunc("/api/ablation/progress", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method != http.MethodGet {
			http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
			return
		}
		json.NewEncoder(w).Encode(optimizer.GetAblationProgress())
	})

	mux.HandleFunc("/api/ablation/results", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.Method {
		case http.MethodGet:
			results, err := FetchAllAblationResults()
			if err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
			if results == nil {
				results = []AblationResult{}
			}
			json.NewEncoder(w).Encode(results)
		case http.MethodDelete:
			if err := ClearAblationResults(); err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
			json.NewEncoder(w).Encode(map[string]string{"status": "cleared"})
		default:
			http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		}
	})

	mux.HandleFunc("/health", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		w.Write([]byte("healthy"))
	})

	handler := enableCORS(mux)

	port := ":8080"
	fmt.Println("BetaDaemon Go API Server starting on port", port)

	StartAutonomousTrainer()

	if err := http.ListenAndServe(port, handler); err != nil {
		log.Fatal(err)
	}
}

func handleGetFoods(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Access-Control-Allow-Origin", "*")
	if r.Method == "OPTIONS" {
		return
	}

	foods, err := FetchFoods()
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(foods)
}

func handleAddFood(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Access-Control-Allow-Origin", "*")
	if r.Method == "OPTIONS" {
		return
	}

	var req FoodItem
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "Invalid request", http.StatusBadRequest)
		return
	}

	if err := AddFood(req); err != nil {
		log.Printf("[API] Failed to add food: %v", err)
		http.Error(w, "Failed to add food", http.StatusInternalServerError)
		return
	}
	w.WriteHeader(http.StatusOK)
}

func handleDeleteFood(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Access-Control-Allow-Origin", "*")
	w.Header().Set("Access-Control-Allow-Methods", "DELETE, OPTIONS")
	if r.Method == "OPTIONS" {
		return
	}

	idStr := r.URL.Query().Get("id")
	if idStr == "" {
		http.Error(w, "Missing ID", http.StatusBadRequest)
		return
	}
	id, err := strconv.Atoi(idStr)
	if err != nil {
		http.Error(w, "Invalid ID", http.StatusBadRequest)
		return
	}

	if err := DeleteFood(id); err != nil {
		http.Error(w, "Failed to delete food", http.StatusInternalServerError)
		return
	}
	w.WriteHeader(http.StatusOK)
}

func handleEditFood(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Access-Control-Allow-Origin", "*")
	w.Header().Set("Access-Control-Allow-Methods", "PUT, OPTIONS")
	if r.Method == "OPTIONS" {
		return
	}

	idStr := r.URL.Query().Get("id")
	if idStr == "" {
		http.Error(w, "Missing ID", http.StatusBadRequest)
		return
	}
	id, err := strconv.Atoi(idStr)
	if err != nil {
		http.Error(w, "Invalid ID", http.StatusBadRequest)
		return
	}

	var req FoodItem
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "Invalid request", http.StatusBadRequest)
		return
	}

	if err := EditFood(id, req); err != nil {
		log.Printf("[API] Failed to edit food: %v", err)
		http.Error(w, "Failed to edit food", http.StatusInternalServerError)
		return
	}
	w.WriteHeader(http.StatusOK)
}

func handleLogSiteChange(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Access-Control-Allow-Origin", "*")
	w.Header().Set("Access-Control-Allow-Methods", "POST, OPTIONS")
	w.Header().Set("Access-Control-Allow-Headers", "Content-Type")

	if r.Method == "OPTIONS" {
		return
	}
	if r.Method != "POST" {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	var req struct {
		Location string `json:"location"`
		Notes    string `json:"notes"`
	}

	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	// Always logs as "now" since site changes are usually logged right away.
	err := LogSiteChange(time.Now(), req.Location, req.Notes)
	if err != nil {
		http.Error(w, "Failed to log site change", http.StatusInternalServerError)
		return
	}

	w.WriteHeader(http.StatusOK)
}

func handleGetLatestSiteChange(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Access-Control-Allow-Origin", "*")
	w.Header().Set("Access-Control-Allow-Methods", "GET, OPTIONS")
	if r.Method == "OPTIONS" {
		return
	}

	rec, err := GetLatestSiteChange()
	if err != nil {
		http.Error(w, "Failed to fetch latest site change", http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	if rec == nil {
		json.NewEncoder(w).Encode(map[string]interface{}{})
		return
	}
	
	json.NewEncoder(w).Encode(rec)
}

func handleLogSensorChange(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Access-Control-Allow-Origin", "*")
	w.Header().Set("Access-Control-Allow-Methods", "POST, OPTIONS")
	w.Header().Set("Access-Control-Allow-Headers", "Content-Type")

	if r.Method == "OPTIONS" {
		return
	}
	if r.Method != "POST" {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	var req struct {
		Location string `json:"location"`
		Notes    string `json:"notes"`
	}

	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	// Always logs as "now" since sensor changes are usually logged right away.
	err := LogSensorChange(time.Now(), req.Location, req.Notes)
	if err != nil {
		http.Error(w, "Failed to log sensor change", http.StatusInternalServerError)
		return
	}

	w.WriteHeader(http.StatusOK)
}

func handleGetLatestSensorChange(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Access-Control-Allow-Origin", "*")
	w.Header().Set("Access-Control-Allow-Methods", "GET, OPTIONS")
	if r.Method == "OPTIONS" {
		return
	}

	rec, err := GetLatestSensorChange()
	if err != nil {
		http.Error(w, "Failed to fetch latest sensor change", http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	if rec == nil {
		json.NewEncoder(w).Encode(map[string]interface{}{})
		return
	}
	
	json.NewEncoder(w).Encode(rec)
}
