package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"time"

	"betadaemon/core/filter"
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
	doseHistory      []DoseHistoryEntry
	doseHistoryMu    sync.Mutex
	lastDoseInputKey string // tracks macro/model inputs to reset history on change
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
	// Pure ODE (47-state, pre-LSTM-residual) glucose baseline across the horizon.
	// Only populated when LSTM residuals are merged into the hybrid forecast.
	OdeBaselineMgDl        []float64                `json:"ode_baseline_mgdl,omitempty"`
	// Maximum |hybrid - ODE| deviation (mg/dL) across the horizon (0 when no LSTM merge).
	LstmMaxAbsDelta       float64                  `json:"lstm_max_abs_delta"`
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

		totalDepot := state[stubbington.StateT1] + state[stubbington.StateT2] +
			state[stubbington.StateT3] + state[stubbington.StateT4] +
			state[stubbington.StateT5] + state[stubbington.StateTLymph]

		reportedIOB := sm.ComputeIOB()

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
		return nil, fmt.Errorf("insufficient recent history to run optimizer")
	}

	lastReading, _ := GetLatestBGReading()
	if lastReading == nil || time.Since(lastReading.Timestamp) > 24*time.Hour {
		return nil, fmt.Errorf("no blood glucose reading in the last 24 hours — log a fingerstick reading first")
	}
	minutesSinceLastBG := time.Since(lastReading.Timestamp).Minutes()
	if minutesSinceLastBG < 0 {
		minutesSinceLastBG = 0
	}

	latestBG := lastReading.ValueMgDl
	latestSource := lastReading.Source
	for i := len(fullHistory) - 1; i >= 0; i-- {
		if fullHistory[i].HasBG && fullHistory[i].BGError > 0 {
			latestBG = fullHistory[i].BGError
			if fullHistory[i].BGSource != "" {
				latestSource = fullHistory[i].BGSource
			}
			break
		}
	}

	startingBG := lastReading.ValueMgDl
	for _, step := range fullHistory {
		if step.HasBG && step.BGError > 0 {
			startingBG = step.BGError
			break
		}
	}

	basalRate := 1.0
	if len(fullHistory) > 0 {
		basalRate = fullHistory[0].BasalRateUHr
	}

	// 2. Initialize Model (Stubbington uses 15-member Square-Root EnKF; legacy models stay single-instance)
	var physModel solver.Model
	var enkf *filter.EnKF
	hasFreshCGM := (latestSource == "cgm" && minutesSinceLastBG <= 20.0)
	if req.ModelType == "uva_padova" || req.ModelType == "stubbington" || req.ModelType == "" {
		initialTimeSinceMeal := 0.0
		if len(contextHistory) > 0 {
			initialTimeSinceMeal = contextHistory[0].TimeSinceMeal
		} else {
			initialTimeSinceMeal = history[0].TimeSinceMeal
		}

		champParams := FetchChampionParameters()
		enkf = filter.NewEnKF(req.Weight, basalRate, initialTimeSinceMeal, startingBG, champParams, hasFreshCGM)

		var siteAge, sensorAge float64
		bucketTime := time.Now()
		if len(history) > 0 {
			if t, err := time.Parse(time.RFC3339, history[0].Timestamp); err == nil {
				bucketTime = t
			}
		}
		if lastSite, _ := GetLatestSiteChange(); lastSite != nil {
			if age := bucketTime.Sub(lastSite.Timestamp).Hours(); age > 0 && age <= maxTrackedSiteAgeHours {
				siteAge = age
			}
		}
		if lastSensor, _ := GetLatestSensorChange(); lastSensor != nil {
			if age := bucketTime.Sub(lastSensor.Timestamp).Hours(); age > 0 && age <= maxTrackedSensorAgeHours {
				sensorAge = age
			}
		}
		enkf.SetAges(siteAge, sensorAge)
		physModel = enkf.PosteriorMeanModel()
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
	var doseTimes []time.Time
	for _, md := range medicationDoses {
		if dt, err := time.Parse(time.RFC3339, md.Timestamp); err == nil {
			doseTimes = append(doseTimes, dt)
		}
	}
	lstmHistory := make([]mpc.TimeStep, len(history))
	copy(lstmHistory, history)

	for _, step := range contextHistory {
		var stepTime time.Time
		if ts, err := time.Parse(time.RFC3339, step.Timestamp); err == nil {
			stepTime = ts
		}
		activityLevel := step.StepRate / 120.0
		if activityLevel > 1.0 {
			activityLevel = 1.0
		}

		if enkf != nil {
			if !stepTime.IsZero() {
				for medDoseIdx < len(medicationDoses) {
					doseTime, err := time.Parse(time.RFC3339, medicationDoses[medDoseIdx].Timestamp)
					if err != nil {
						medDoseIdx++
						continue
					}
					if doseTime.Before(stepTime.Add(5 * time.Minute)) {
						isXR := medicationDoses[medDoseIdx].Medication == "adderall_xr"
						enkf.AddStimulantDose(medicationDoses[medDoseIdx].DoseMg, isXR)
						medDoseIdx++
					} else {
						break
					}
				}
			}
			enkf.PredictStep(step, stepTime, activityLevel)
			if step.HasBG && step.BGError > 0 {
				src := step.BGSource
				if src == "fingerstick_hi" {
					src = "fingerstick"
				} else if src == "" {
					src = latestSource
					if src == "fingerstick_hi" {
						src = "fingerstick"
					}
				}
				enkf.AssimilateObservation(step.BGError, src)
			}
			continue
		}

		physModel.SetBasalRate(step.BasalRateUHr)
		physModel.SetTimeSinceMeal(step.TimeSinceMeal)

		// Propagate local wall-clock hour for circadian modifiers
		if !stepTime.IsZero() {
			localTS := stepTime.Local()
			wallHour := float64(localTS.Hour()) + float64(localTS.Minute())/60.0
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

		physModel.SetActivityLevel(activityLevel)

		if step.CarbsG > 0 {
			physModel.AddMeal(step.CarbsG, step.SugarsG, step.FatG, step.ProteinG, step.FiberG, step.GlycemicIndex)
		}
		if step.ActiveInsulin > 0 {
			physModel.AddInsulin(step.ActiveInsulin)
		}

		if step.HasBG && step.BGError > 0 {
			if step.BGSource == "fingerstick" {
				physModel.InjectBG(step.BGError)
			}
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

	// Force match to actual BG at the start of evaluation window for single-model legacy paths
	if enkf == nil && len(contextHistory) > 0 && contextHistory[len(contextHistory)-1].HasBG {
		latestContextBG := contextHistory[len(contextHistory)-1].BGError
		physModel.InjectBG(latestContextBG)
	}

	// Replay evaluation history window through EnKF (or legacy single model)
	for i, step := range history {
		var stepTime time.Time
		if ts, err := time.Parse(time.RFC3339, step.Timestamp); err == nil {
			stepTime = ts
		}
		activityLevel := step.StepRate / 120.0
		if activityLevel > 1.0 {
			activityLevel = 1.0
		}

		if enkf != nil {
			if !stepTime.IsZero() {
				for medDoseIdx < len(medicationDoses) {
					doseTime, err := time.Parse(time.RFC3339, medicationDoses[medDoseIdx].Timestamp)
					if err != nil {
						medDoseIdx++
						continue
					}
					if doseTime.Before(stepTime.Add(5 * time.Minute)) {
						isXR := medicationDoses[medDoseIdx].Medication == "adderall_xr"
						enkf.AddStimulantDose(medicationDoses[medDoseIdx].DoseMg, isXR)
						medDoseIdx++
					} else {
						break
					}
				}
			}
			timeMin := (i - len(history)) * 5
			postModel := enkf.PosteriorMeanModel()
			trajectoryStates = append(trajectoryStates, mapStateToTrajectoryState(timeMin, postModel))
			obsMode := "cgm"
			if step.BGSource == "fingerstick" || step.BGSource == "fingerstick_hi" {
				obsMode = "fingerstick"
			}
			predMeanPre, _, _, _, _ := enkf.Summary(obsMode)
			if postModel != nil {
				endo := postModel.Endocrine.GetCurrentOutputs(postModel.State)
				lstmHistory[i].SympSigma = endo.SympTone
				lstmHistory[i].SympTolerance = postModel.State[stubbington.StateSympTolerance]
			}
			lstmHistory[i].HoursSinceDose = mpc.HoursSinceLastDose(stepTime, doseTimes)
			if step.HasBG && step.BGError > 0 {
				resid := step.BGError - predMeanPre
				if resid > 250.0 {
					resid = 250.0
				} else if resid < -250.0 {
					resid = -250.0
				}
				lstmHistory[i].BGError = resid
			} else {
				lstmHistory[i].BGError = 0.0
			}

			enkf.PredictStep(step, stepTime, activityLevel)
			if step.HasBG && step.BGError > 0 {
				predMean, _, _, _, _ := enkf.Summary(obsMode)
				simulatedBGs = append(simulatedBGs, predMean)
				actualBGs = append(actualBGs, step.BGError)
				src := step.BGSource
				if src == "fingerstick_hi" {
					src = "fingerstick"
				} else if src == "" {
					src = obsMode
				}
				enkf.AssimilateObservation(step.BGError, src)
			}
			continue
		}

		physModel.SetBasalRate(step.BasalRateUHr)
		physModel.SetTimeSinceMeal(step.TimeSinceMeal)

		// Propagate local wall-clock hour for circadian modifiers
		if !stepTime.IsZero() {
			localTS := stepTime.Local()
			wallHour := float64(localTS.Hour()) + float64(localTS.Minute())/60.0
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

		physModel.SetActivityLevel(activityLevel)

		if step.CarbsG > 0 {
			physModel.AddMeal(step.CarbsG, step.SugarsG, step.FatG, step.ProteinG, step.FiberG, step.GlycemicIndex)
		}
		if step.ActiveInsulin > 0 {
			physModel.AddInsulin(step.ActiveInsulin)
		}

		if step.HasBG && step.BGError > 0 {
			if step.BGSource == "fingerstick" {
				physModel.InjectBG(step.BGError)
			}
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
		if sm, ok := physModel.(*stubbington.StubbingtonModel); ok {
			endo := sm.Endocrine.GetCurrentOutputs(sm.State)
			lstmHistory[i].SympSigma = endo.SympTone
			lstmHistory[i].SympTolerance = sm.State[stubbington.StateSympTolerance]
		}
		lstmHistory[i].HoursSinceDose = mpc.HoursSinceLastDose(stepTime, doseTimes)
		if step.HasBG && step.BGError > 0 {
			resid := step.BGError - physModel.GetBG()
			if resid > 250.0 {
				resid = 250.0
			} else if resid < -250.0 {
				resid = -250.0
			}
			lstmHistory[i].BGError = resid
		} else {
			lstmHistory[i].BGError = 0.0
		}

		// Integrate forward by 5 minutes
		dt := 1.0
		for t := 0.0; t < 5.0; t += dt {
			newState := solver.Integrate(t, physModel.GetStateVector(), dt, physModel.Equations)
			physModel.SetStateVector(newState)
		}
		if step.HasBG && step.BGError > 0 {
			simulatedBGs = append(simulatedBGs, physModel.GetBG())
			actualBGs = append(actualBGs, step.BGError)
		}
	}

	if enkf != nil {
		physModel = enkf.PosteriorMeanModel()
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

	sensorFlagged := false
	if latestSource == "cgm" && minutesSinceLastBG <= 20.0 {
		// ─── Sensor Fault Detection ("Lie Detector") ─────────────────────────
		modelBG := physModel.GetBG()
		innovation := latestBG - modelBG
		sensorThreshold := math.Max(10.0, latestBG*0.09)

		if mm, ok := physModel.(solver.MetabolicModel); ok {
			if mm.GetInsulinAction() > 0.01 {
				sensorThreshold += 10.0
			}
			if mm.GetActiveFood() > 500.0 {
				sensorThreshold += 8.0
			}
			if mm.GetActivityLevelValue() > 0.3 {
				sensorThreshold += 5.0
			}
		}

		if math.Abs(innovation) > sensorThreshold && isCoherent {
			sensorFlagged = true
			if innovation < 0 {
				trendConfirmsLow := false
				if len(actualBGs) >= 4 {
					last4 := actualBGs[len(actualBGs)-4:]
					downSteps := 0
					for j := 1; j < len(last4); j++ {
						if last4[j] < last4[j-1] {
							downSteps++
						}
					}
					trendConfirmsLow = downSteps >= 2
				}

				if trendConfirmsLow || latestBG < 70 {
					log.Printf("[SensorGuard] ANOMALY (LOW): CGM=%.1f Model=%.1f Innovation=%.1f → TRUSTING CGM",
						latestBG, modelBG, innovation)
				} else {
					blendedBG := 0.7*modelBG + 0.3*latestBG
					log.Printf("[SensorGuard] ANOMALY (LOW): CGM=%.1f Model=%.1f Innovation=%.1f → Blended=%.1f",
						latestBG, modelBG, innovation, blendedBG)
					latestBG = blendedBG
				}
			} else {
				blendedBG := 0.7*modelBG + 0.3*latestBG
				log.Printf("[SensorGuard] ANOMALY (HIGH): CGM=%.1f Model=%.1f Innovation=%.1f → Blended=%.1f",
					latestBG, modelBG, innovation, blendedBG)
				latestBG = blendedBG
			}
		}

		bgRateMgDlMin := 0.0
		if len(actualBGs) >= 3 {
			bg0 := actualBGs[len(actualBGs)-3]
			bg2 := actualBGs[len(actualBGs)-1]
			bgRateMgDlMin = (bg2 - bg0) / (2.0 * 5.0)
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
	} else if enkf != nil {
		// Fingerstick / stale CGM mode: forward-propagated EnKF plasma posterior mean at t=now
		meanBG, _, _, _, _ := enkf.Summary("fingerstick")
		latestBG = meanBG
	} else {
		// Legacy fingerstick / stale CGM mode
		if sm, ok := physModel.(*stubbington.StubbingtonModel); ok {
			latestBG = sm.GetPlasmaBG()
		} else {
			latestBG = physModel.GetBG()
		}
	}

	// Add t=0 state
	trajectoryStates = append(trajectoryStates, mapStateToTrajectoryState(0, physModel))

	// 4. Run MPC Optimizer (blocked if BG is stale > 60 min and not SimulateOnly)
	horizonMin := 600
	maxBolus := 30.0

	var bestPlan mpc.BolusPlan
	var trajectory []float64
	var metrics mpc.ConfidenceMetrics

	// Pure ODE vs Hybrid LSTM overlay (populated only when LSTM residuals are merged)
	var odeBaselineMgdl []float64
	lstmMaxAbsDelta := 0.0

	if req.SimulateOnly {
		bestPlan = mpc.BolusPlan{
			ImmediateUnits: req.ManualBolus,
		}
		physModelForSim := physModel.Clone()
		trajectory, _ = mpc.PredictTrajectory(physModelForSim, bestPlan, horizonMin, totalCarbs, req.SugarG, req.FatG, req.ProteinG, req.FiberG, req.GlycemicIndex)
	} else if latestSource == "fingerstick_hi" {
		isCoherent = false
		coherenceReason = "Meter read HI (>600 mg/dL) — follow your clinical high-BG/ketone protocol and check infusion site; log a numeric BG before using MPC dosing."
		bestPlan = mpc.BolusPlan{}
		physModelForZero := physModel.Clone()
		trajectory, _ = mpc.PredictTrajectory(physModelForZero, bestPlan, horizonMin, totalCarbs, req.SugarG, req.FatG, req.ProteinG, req.FiberG, req.GlycemicIndex)
	} else if minutesSinceLastBG > 60.0 {
		isCoherent = false
		coherenceReason = fmt.Sprintf("Last BG check was %.0f min ago — log a fresh fingerstick before calculating a bolus.", minutesSinceLastBG)
		bestPlan = mpc.BolusPlan{}
		physModelForZero := physModel.Clone()
		trajectory, _ = mpc.PredictTrajectory(physModelForZero, bestPlan, horizonMin, totalCarbs, req.SugarG, req.FatG, req.ProteinG, req.FiberG, req.GlycemicIndex)
	} else {
		log.Printf("[MPC Input] BG=%.0f Carbs=%.0f Sugar=%.0f Fat=%.0f Protein=%.0f Fiber=%.0f Weight=%.1f",
			physModel.GetBG(), totalCarbs, req.SugarG, req.FatG, req.ProteinG, req.FiberG, req.Weight)
		bestPlan, trajectory, metrics = mpc.OptimizeBolus(physModel, lstmHistory, horizonMin, maxBolus, totalCarbs, req.SugarG, req.FatG, req.ProteinG, req.FiberG, req.GlycemicIndex, req.EnableLSTM)

		// Pure ODE vs Hybrid LSTM overlay: when LSTM residuals are merged into the
		// live forecast inside OptimizeBolus, capture the pre-merge 47-state ODE
		// glucose curve and the max |hybrid - ODE| deviation across the horizon.
		if req.EnableLSTM {
			odeBaseline, _ := mpc.PredictTrajectory(physModel.Clone(), bestPlan, horizonMin, totalCarbs, req.SugarG, req.FatG, req.ProteinG, req.FiberG, req.GlycemicIndex)
			if len(odeBaseline) > 0 {
				odeBaselineMgdl = odeBaseline
				lstmMaxAbsDelta = mpc.MaxAbsDelta(trajectory, odeBaseline)
				log.Printf("[MPC LSTM Overlay] ODE baseline captured (%d pts), max |hybrid-ODE| = %.1f mg/dL",
					len(odeBaseline), lstmMaxAbsDelta)
			}
		}

		// Chance-constrained EnKF hypo guard: protect 10th-percentile ensemble trajectory >= 70 mg/dL
		if enkf != nil && (bestPlan.ImmediateUnits+bestPlan.DelayedUnits) > 0 {
			p10Min, _ := enkf.PredictBolusLowerBound(bestPlan, 360, totalCarbs, req.SugarG, req.FatG, req.ProteinG, req.FiberG, req.GlycemicIndex)
			throttled := false
			for iter := 0; iter < 10 && p10Min < 70.0 && (bestPlan.ImmediateUnits+bestPlan.DelayedUnits) > 0.1; iter++ {
				bestPlan.ImmediateUnits = math.Round(bestPlan.ImmediateUnits*0.85*10) / 10
				if bestPlan.ImmediateUnits < 0.1 {
					bestPlan.ImmediateUnits = 0
				}
				bestPlan.DelayedUnits = math.Round(bestPlan.DelayedUnits*0.85*10) / 10
				if bestPlan.DelayedUnits < 0.1 {
					bestPlan.DelayedUnits = 0
				}
				throttled = true
				p10Min, _ = enkf.PredictBolusLowerBound(bestPlan, 360, totalCarbs, req.SugarG, req.FatG, req.ProteinG, req.FiberG, req.GlycemicIndex)
			}
			if throttled {
				log.Printf("[EnKF-Guard] Throttled bolus to %.1fU+%.1fU to protect 10th-percentile lower bound (p10Min=%.1f)",
					bestPlan.ImmediateUnits, bestPlan.DelayedUnits, p10Min)
				trajectory, _ = mpc.PredictTrajectory(physModel.Clone(), bestPlan, horizonMin, totalCarbs, req.SugarG, req.FatG, req.ProteinG, req.FiberG, req.GlycemicIndex)
			}
		}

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
		OdeBaselineMgDl:   odeBaselineMgdl,
		LstmMaxAbsDelta:   lstmMaxAbsDelta,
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
	latestBG := 0.0
	if lastReading, err := GetLatestBGReading(); err == nil && lastReading != nil {
		latestBG = lastReading.ValueMgDl
	}
	cacheKey := fmt.Sprintf("%f-%f-%f-%f-%f-%s-%s-%t-%f",
		req.Weight, req.CarbsG, req.SugarG, req.FatG, req.ProteinG, req.InfusionSite, req.ModelType, req.EnableLSTM, latestBG)
	doseHistoryMu.Lock()
	cached := lastResponse
	cachedKey := lastCacheKey
	doseHistoryMu.Unlock()
	if cached != nil && cachedKey == cacheKey {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(cached)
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
		doseHistoryMu.Lock()
		rawDose := resp.BolusPlan.ImmediateUnits + resp.BolusPlan.DelayedUnits

		inputKey := fmt.Sprintf("%f-%f-%f-%f-%s-%s-%t",
			req.CarbsG, req.SugarG, req.FatG, req.ProteinG, req.InfusionSite, req.ModelType, req.EnableLSTM)
		if inputKey != lastDoseInputKey {
			log.Printf("[Optimizer] Input changed (%s → %s), resetting dose history", lastDoseInputKey, inputKey)
			doseHistory = nil
			lastDoseInputKey = inputKey
		}

		now := time.Now()
		doseHistory = append(doseHistory, DoseHistoryEntry{
			Timestamp: now,
			RawDose:   resp.BolusPlan.ImmediateUnits,
			TotalDose: rawDose,
		})

		cutoff := now.Add(-15 * time.Minute)
		pruned := make([]DoseHistoryEntry, 0, len(doseHistory))
		for _, e := range doseHistory {
			if e.Timestamp.After(cutoff) {
				pruned = append(pruned, e)
			}
		}
		doseHistory = pruned

		smoothedDose := rawDose
		if len(doseHistory) > 1 {
			alpha := 2.0 / (float64(len(doseHistory)) + 1.0)
			ema := doseHistory[0].TotalDose
			for i := 1; i < len(doseHistory); i++ {
				ema = alpha*doseHistory[i].TotalDose + (1.0-alpha)*ema
			}
			smoothedDose = ema
		}

		var sumDose, sumDose2 float64
		for _, e := range doseHistory {
			sumDose += e.TotalDose
			sumDose2 += e.TotalDose * e.TotalDose
		}
		n := float64(len(doseHistory))
		meanDose := sumDose / n
		variance := (sumDose2 / n) - (meanDose * meanDose)
		if variance < 0 {
			variance = 0
		}

		confidence := "high"
		confidenceNote := ""
		isStable := true

		if variance > 0.25 && len(doseHistory) >= 2 {
			isStable = false
			confidence = "low"
			stdDev := math.Sqrt(variance)
			confidenceNote = fmt.Sprintf("Dose recommendation is volatile (σ=%.1fU over %d readings). Consider waiting for stabilization.", stdDev, len(doseHistory))
		}

		if req.EnableLSTM && confidence != "low" {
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

		if len(doseHistory) < 2 && confidence == "high" {
			recentBGStable := false
			if len(resp.History) >= 2 {
				last := resp.History[len(resp.History)-1]
				prev := resp.History[len(resp.History)-2]
				if last.HasBG && prev.HasBG && math.Abs(last.BGError-prev.BGError) <= 5.0 {
					recentBGStable = true
				}
			}

			if !recentBGStable || !resp.IsCoherent {
				confidence = "medium"
				if confidenceNote == "" {
					confidenceNote = "First reading with unstable BG — wait for 1 additional CGM tick to confirm."
				}
			}
		}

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

		maxSafe := resp.ConfidenceMetrics.MaxTotalDose
		minSafe := resp.ConfidenceMetrics.MinTotalDose
		if maxSafe > 0 && smoothedDose > maxSafe {
			smoothedDose = maxSafe
		}
		if minSafe > 0 && smoothedDose < minSafe {
			smoothedDose = minSafe
		}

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
		winLen := len(doseHistory)
		doseHistoryMu.Unlock()

		log.Printf("[Optimizer] Raw=%.1fU Smoothed=%.1fU Confidence=%s Variance=%.3f Window=%d",
			rawDose, smoothedDose, confidence, variance, winLen)
	}

	// Update cache
	doseHistoryMu.Lock()
	lastCacheKey = cacheKey
	lastResponse = resp
	doseHistoryMu.Unlock()

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(resp)
}

func invalidateOptCache() {
	doseHistoryMu.Lock()
	lastCacheKey = ""
	doseHistoryMu.Unlock()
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
	invalidateOptCache()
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
	invalidateOptCache()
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

	invalidateOptCache()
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

var calibrationMu sync.Mutex

// CalibrationResponse reports the result of automatic or on-demand 4D MAP System ID tuning.
type CalibrationResponse struct {
	Promoted       bool                             `json:"promoted"`
	IsCalibrated   bool                             `json:"is_calibrated"`
	WindowLabel    string                           `json:"window_label"`
	ChampionRMSE   float64                          `json:"champion_rmse"`
	ChallengerRMSE float64                          `json:"challenger_rmse"`
	Ratios         optimizer.EmergentClinicalRatios `json:"ratios"`
}

// RunAutoCalibration tunes the 4 orthogonal personal parameters (ISM, GER, EGP, Ktr)
// on recent CGM data (falling back to the latest historical CGM+meal era when in a sensor gap)
// and computes emergent CF and ICR from the calibrated physiological ODEs.
func RunAutoCalibration(weight float64, force bool) (*CalibrationResponse, error) {
	if weight <= 0 {
		weight = 81.87
	}
	calibrationMu.Lock()
	defer calibrationMu.Unlock()

	alreadyCalibrated := HasCalibratedChampion()
	currentChampion := FetchChampionParameters()
	history, windowLabel, isRecent, err := FetchCalibrationHistory(5)
	if err != nil {
		return nil, err
	}

	useCaseStudies := false
	var csWindows []optimizer.CalibrationWindow
	if !isRecent {
		if wins, csLabel, csErr := FetchCaseStudyCalibrationWindows(); csErr == nil && len(wins) >= 6 {
			csWindows = wins
			windowLabel = csLabel
			useCaseStudies = true
		}
	}

	if !force && alreadyCalibrated && !isRecent {
		return &CalibrationResponse{
			Promoted:     false,
			IsCalibrated: true,
			WindowLabel:  windowLabel,
			Ratios:       optimizer.DiscoverEmergentClinicalRatios(weight, currentChampion),
		}, nil
	}

	if !useCaseStudies {
		obsCount := 0
		for _, s := range history {
			if s.HasBG && s.BGError > 0 {
				obsCount++
			}
		}
		if obsCount < 24 {
			return &CalibrationResponse{
				Promoted:     false,
				IsCalibrated: alreadyCalibrated,
				WindowLabel:  windowLabel,
				Ratios:       optimizer.DiscoverEmergentClinicalRatios(weight, currentChampion),
			}, nil
		}
	}

	var rawMedDoses []MedicationDose
	if useCaseStudies && len(csWindows) > 0 {
		var earliestStart, latestEnd time.Time
		for _, w := range csWindows {
			if len(w.Context) > 0 {
				if ts, err := parseFlexibleTimestamp(w.Context[0].Timestamp); err == nil {
					if earliestStart.IsZero() || ts.Before(earliestStart) {
						earliestStart = ts
					}
				}
			}
			if len(w.Eval) > 0 {
				if ts, err := parseFlexibleTimestamp(w.Eval[len(w.Eval)-1].Timestamp); err == nil {
					endTs := ts.Add(5 * time.Minute)
					if latestEnd.IsZero() || endTs.After(latestEnd) {
						latestEnd = endTs
					}
				}
			}
		}
		if !earliestStart.IsZero() && !latestEnd.IsZero() {
			rawMedDoses, _ = GetMedicationDosesInRange(earliestStart.Add(-48*time.Hour), latestEnd)
		}
	}
	if len(rawMedDoses) == 0 {
		rawMedDoses, _ = GetRecentMedicationDoses(180 * 24)
	}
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

	isValidFit := func(params []float64, rmse float64) bool {
		if len(params) < 3 || math.IsNaN(rmse) || math.IsInf(rmse, 0) || rmse <= 0 || rmse > 65.0 {
			return false
		}
		if !(params[0] > 0.38 && params[0] < 2.95 && params[2] > 0.52 && params[2] < 1.78) {
			return false
		}
		return optimizer.ComputeCoherenceScore(params).Score >= 70
	}

	var promoted bool
	var newParams []float64
	var champRMSE, chalRMSE float64
	if useCaseStudies {
		promoted, newParams, champRMSE, chalRMSE = optimizer.RunMultiWindowSystemIdPipeline(weight, csWindows, currentChampion, medDoses)
	} else {
		promoted, newParams, champRMSE, chalRMSE = optimizer.RunSystemIdPipeline(weight, history, currentChampion, medDoses)
	}
	bootstrapped := false
	if !alreadyCalibrated && isValidFit(newParams, chalRMSE) && chalRMSE <= champRMSE {
		promoted = true
		bootstrapped = true
	} else if !alreadyCalibrated && !promoted && isValidFit(currentChampion, champRMSE) {
		newParams = currentChampion
		chalRMSE = champRMSE
		promoted = true
		bootstrapped = true
	}
	if !isValidFit(newParams, chalRMSE) {
		if promoted || bootstrapped {
			coherence := optimizer.ComputeCoherenceScore(newParams)
			log.Printf("[SystemID] Rejected invalid/low-coherence fit (%s): RMSE=%.2f Coherence=%.0f/100 ISM=%.2f EGP=%.2f",
				windowLabel, chalRMSE, coherence.Score, newParams[0], newParams[2])
		}
		promoted = false
	}

	activeParams := currentChampion
	if promoted {
		coherence := optimizer.ComputeCoherenceScore(newParams)
		log.Printf("[SystemID] Saving calibrated parameters (%s, bootstrap=%v, coherence=%.0f/100): RMSE %.2f -> %.2f",
			windowLabel, bootstrapped, coherence.Score, champRMSE, chalRMSE)
		_ = SaveChallengerParameters(newParams, chalRMSE, true)
		activeParams = newParams
	} else {
		_ = SaveChallengerParameters(newParams, chalRMSE, false)
	}

	ratios := optimizer.DiscoverEmergentClinicalRatios(weight, activeParams)
	return &CalibrationResponse{
		Promoted:       promoted,
		IsCalibrated:   HasCalibratedChampion(),
		WindowLabel:    windowLabel,
		ChampionRMSE:   champRMSE,
		ChallengerRMSE: chalRMSE,
		Ratios:         ratios,
	}, nil
}

func StartDailySystemIdPipeline() {
	// Wait 5 seconds before first run to ensure system is up
	time.Sleep(5 * time.Second)

	// Run on startup and every 24 hours.
	for {
		log.Println("[SystemID] Triggering daily parameter estimation pipeline...")
		res, err := RunAutoCalibration(81.87, false)
		if err != nil {
			log.Printf("[SystemID] Calibration skipped/error: %v", err)
		} else {
			champ := FetchChampionParameters()
			coherence := optimizer.ComputeCoherenceScore(champ)
			log.Printf("[SystemID] Window=%s Calibrated=%v Promoted=%v | CF=%.1f mg/dL/U ICR=1:%.1fg | ISM=%.2fx EGP=%.2fx GER=%.2fx Ktr=%.2fx | Coherence=%.0f/100",
				res.WindowLabel, res.IsCalibrated, res.Promoted,
				res.Ratios.DiscoveredCF, res.Ratios.DiscoveredICR,
				res.Ratios.ISM, res.Ratios.EGP, res.Ratios.GER, res.Ratios.Ktr, coherence.Score)
		}

		// Sleep 24 hours
		time.Sleep(24 * time.Hour)
	}
}

func handleGetPhysiology(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Access-Control-Allow-Origin", "*")
	w.Header().Set("Access-Control-Allow-Methods", "GET, OPTIONS")
	w.Header().Set("Access-Control-Allow-Headers", "Content-Type")
	if r.Method == http.MethodOptions {
		w.WriteHeader(http.StatusOK)
		return
	}
	if r.Method != http.MethodGet {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	params := FetchChampionParameters()
	coherence := optimizer.ComputeCoherenceScore(params)
	ratios := optimizer.DiscoverEmergentClinicalRatios(81.87, params)

	ktrMult := 1.0
	if len(params) > 16 && params[16] > 0 {
		ktrMult = params[16]
	}

	resp := struct {
		IsCalibrated          bool                      `json:"is_calibrated"`
		InsulinSensitivity    float64                   `json:"insulin_sensitivity_multiplier"`
		GastricEmptyingRate   float64                   `json:"gastric_emptying_multiplier"`
		EndogenousGlucoseProd float64                   `json:"egp_multiplier"`
		InsulinActionSpeed    float64                   `json:"insulin_action_speed_multiplier"`
		CarbBioavailability   float64                   `json:"carb_bioavailability_multiplier"`
		Km0Multiplier         float64                   `json:"km0_multiplier"`
		KtrMultiplier         float64                   `json:"ktr_multiplier"`
		DiscoveredCF          float64                   `json:"discovered_cf"`
		DiscoveredICR         float64                   `json:"discovered_icr"`
		PeakActionMin         int                       `json:"peak_action_min"`
		Coherence             optimizer.CoherenceResult `json:"coherence"`
	}{
		IsCalibrated:          HasCalibratedChampion(),
		InsulinSensitivity:    params[0],
		GastricEmptyingRate:   params[1],
		EndogenousGlucoseProd: params[2],
		KtrMultiplier:         ktrMult,
		DiscoveredCF:          ratios.DiscoveredCF,
		DiscoveredICR:         ratios.DiscoveredICR,
		PeakActionMin:         ratios.PeakActionMin,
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

func handleCalibratePhysiology(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Access-Control-Allow-Origin", "*")
	w.Header().Set("Access-Control-Allow-Methods", "POST, OPTIONS")
	w.Header().Set("Access-Control-Allow-Headers", "Content-Type")
	if r.Method == http.MethodOptions {
		w.WriteHeader(http.StatusOK)
		return
	}
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	res, err := RunAutoCalibration(81.87, true)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(res)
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
	demoFlag := flag.Bool("demo", false, "run against an anonymized synthetic demo database in /tmp")
	flag.Parse()

	if *demoFlag || os.Getenv("BETADAEMON_DEMO") == "1" {
		demoPath, err := SetupDemoDatabase()
		if err != nil {
			log.Fatalf("Failed to initialize demo database: %v", err)
		}
		dbPath = demoPath
		log.Printf("[Demo] Running BetaDaemon with anonymized synthetic database at %s", demoPath)
	}

	// DB_PATH overrides the default database location (used by Docker/compose
	// to place the SQLite file on a persistent volume).
	if p := os.Getenv("DB_PATH"); p != "" {
		dbPath = p
	}

	InitDB()

	go StartAutonomousPredictor()
	go StartDailySystemIdPipeline()

	mux := http.NewServeMux()
	mux.HandleFunc("/api/optimize", handleOptimize)
	mux.HandleFunc("/api/state/current", handleGetCurrentState)
	mux.HandleFunc("/api/physiology", handleGetPhysiology)
	mux.HandleFunc("/api/physiology/calibrate", handleCalibratePhysiology)
	mux.HandleFunc("/api/log/bg", handleLogBG)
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
	mux.HandleFunc("/api/report/endo", handleEndoReport)
	mux.HandleFunc("/api/leaderboard", handleLeaderboard)
	mux.HandleFunc("/api/casestudies", handleCaseStudies)
	mux.HandleFunc("/api/casestudies/autodetect", handleAutoDetectCaseStudies)
	mux.HandleFunc("/api/casestudies/star", handleCaseStudyStar)
	mux.HandleFunc("/api/casestudies/notes", handleCaseStudyNotes)
	mux.HandleFunc("/api/sync/status", handleSyncStatus)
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
			invalidateOptCache()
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
			invalidateOptCache()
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

	// Serve the built SPA bundle (default ./ui/dist, override with UI_DIST_PATH)
	// with an index.html fallback for client-side routes. Registered last so the
	// explicit /api/* and /health patterns take precedence. Skipped entirely
	// when no bundle exists (local dev runs `vite` separately).
	uiDist := os.Getenv("UI_DIST_PATH")
	if uiDist == "" {
		uiDist = "./ui/dist"
	}
	if _, err := os.Stat(uiDist); err == nil {
		staticFiles := http.FileServer(http.Dir(uiDist))
		mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
			requested := filepath.Join(uiDist, filepath.Clean("/"+r.URL.Path))
			if _, statErr := os.Stat(requested); statErr != nil {
				http.ServeFile(w, r, filepath.Join(uiDist, "index.html"))
				return
			}
			staticFiles.ServeHTTP(w, r)
		})
	}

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
