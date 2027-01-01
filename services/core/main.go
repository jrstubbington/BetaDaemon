package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
	_ "time/tzdata"

	"betadaemon/core/filter"
	"betadaemon/core/foodlib"
	"betadaemon/core/model"
	"betadaemon/core/model/stubbington"
	"betadaemon/core/mpc"
	"betadaemon/core/optimizer"
	"betadaemon/core/solver"
	"betadaemon/pkg/dbschema"
	"betadaemon/pkg/delivery"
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
	Weight        float64 `json:"weight"`
	CarbsG        float64 `json:"carbs_g"`
	SugarG        float64 `json:"sugar_g"`
	FatG          float64 `json:"fat_g"`
	ProteinG      float64 `json:"protein_g"`
	FiberG        float64 `json:"fiber_g"`
	GlycemicIndex float64 `json:"glycemic_index"`
	Viscosity     float64 `json:"viscosity,omitempty"`
	MatrixSource  string  `json:"matrix_source,omitempty"`
	CaffeineMg    float64 `json:"caffeine_mg"`
	AlcoholGrams  float64 `json:"alcohol_grams"`
	InfusionSite  string  `json:"infusion_site"`
	ModelType     string  `json:"model_type"`
	DeliveryMode  string  `json:"delivery_mode"`
	EnableLSTM    bool    `json:"enable_lstm"`
	SimulateOnly  bool    `json:"simulate_only"`
	ManualBolus   float64 `json:"manual_bolus"`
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
	Timestamp time.Time
	RawDose   float64 // Raw MPC immediate bolus (before smoothing)
	TotalDose float64 // Raw MPC total dose (immediate + delayed)
}

// StabilityAssessment provides anti-jitter safety metadata for the UI.
type StabilityAssessment struct {
	RawDose        float64 `json:"raw_dose"`        // Unsmoothed MPC output (for transparency)
	SmoothedDose   float64 `json:"smoothed_dose"`   // EMA-smoothed recommendation
	Confidence     string  `json:"confidence"`      // "high", "medium", "low"
	ConfidenceNote string  `json:"confidence_note"` // Human-readable explanation
	Variance       float64 `json:"variance"`        // Dose variance over window (U²)
	IsStable       bool    `json:"is_stable"`       // True if variance < threshold
	SensorAnomaly  bool    `json:"sensor_anomaly"`  // True if CGM reading was flagged as noise
}

// ClinicalRecommendation provides a parallel dose calculation based on the user's
// known insulin-to-carb ratio (ICR) and correction factor (CF). This serves as a
// sanity check while the physics model calibrates with more data.
type ClinicalRecommendation struct {
	CarbDose       float64 `json:"carb_dose"`       // Carbs / ICR
	CorrectionDose float64 `json:"correction_dose"` // (BG - Target) / CF, floored at 0
	TotalDose      float64 `json:"total_dose"`      // CarbDose + CorrectionDose
	ICR            float64 `json:"icr"`             // User's ICR setting
	CF             float64 `json:"cf"`              // User's CF setting
	TargetBG       float64 `json:"target_bg"`       // User's target BG
	CurrentBG      float64 `json:"current_bg"`      // BG used for correction calc
}

// StartingStateSnapshot records the exact initial physiological snapshot used by /api/optimize
// so the UI and sync guard tests can verify parity with /api/state/current.
type StartingStateSnapshot struct {
	Mode             string  `json:"mode"`
	BG               float64 `json:"bg"`
	IOB              float64 `json:"iob"`
	COB              float64 `json:"cob"`
	RawODEIOB        float64 `json:"raw_ode_iob"`
	ModelType        string  `json:"model_type"`
	ParametersSource string  `json:"parameters_source"`
}

type OptimizeResponse struct {
	ModelType         string                `json:"model_type"`
	DeliveryMode      string                `json:"delivery_mode"`
	StartingState     StartingStateSnapshot `json:"starting_state"`
	BolusPlan         mpc.BolusPlan         `json:"bolus_plan"`
	DoseSchedule      mpc.DoseSchedule      `json:"dose_schedule"`
	ScheduleBreakdown string                `json:"schedule_breakdown,omitempty"`
	BgCurve           []float64             `json:"bg_curve"`
	History           []mpc.TimeStep        `json:"history"`
	States            []TrajectoryState     `json:"states"`
	ConfidenceMetrics mpc.ConfidenceMetrics `json:"confidence_metrics"`
	IsCoherent        bool                  `json:"is_coherent"`
	CoherenceReason   string                `json:"coherence_reason"`
	// CoherenceSoftWarning is set when a 6h RMSE breach was downgraded because a
	// fresh fingerstick re-anchors the model. Dosing stays available; the UI
	// surfaces this as a non-blocking advisory. Empty when hard-locked.
	CoherenceSoftWarning   string                 `json:"coherence_soft_warning,omitempty"`
	Stability              StabilityAssessment    `json:"stability"`
	ClinicalRecommendation ClinicalRecommendation `json:"clinical_recommendation"`
	// Pure ODE (47-state, pre-LSTM-residual) glucose baseline across the horizon.
	// Only populated when LSTM residuals are merged into the hybrid forecast.
	OdeBaselineMgDl []float64 `json:"ode_baseline_mgdl,omitempty"`
	// Maximum |hybrid - ODE| deviation (mg/dL) across the horizon (0 when no LSTM merge).
	LstmMaxAbsDelta float64 `json:"lstm_max_abs_delta"`
	// IOB-adjusted ICR/CF reference bolus for a display-only comparison:
	// max(0, carbs/ICR + (bg - target)/CF - active_IOB). Nil when unavailable
	// (manual simulation, blocked/HI/stale runs, or invalid settings). This
	// is metadata only — it never constrains or caps the model recommendation.
	RefBolusU *float64 `json:"ref_bolus_u,omitempty"`
	// Signed difference (U) between the final recommended schedule total and
	// ref_bolus_u. Recomputed after HTTP dose smoothing so it always matches
	// the returned schedule.
	DeltaFromRefU *float64 `json:"delta_from_ref_u,omitempty"`
	// Simulated 100%-upfront clinical baseline trajectory from the same starting state.
	ClinicalCounterfactual *ClinicalCounterfactual `json:"clinical_counterfactual,omitempty"`
	SensorAnomaly          bool                    `json:"-"` // Internal flag, surfaced via Stability
	// PostHypoGuard is set only when a reading <70 mg/dL occurred in the last
	// 180 min (rescue-carb attenuation / BG floor). Omitted otherwise.
	PostHypoGuard *mpc.PostHypoGuard `json:"post_hypo_guard,omitempty"`
	// PlanFeasibility is set when a recommended plan on a substantial meal at
	// normal glucose collapses to 0.0U or diverges severely from clinical ICR.
	PlanFeasibility *mpc.PlanFeasibility `json:"plan_feasibility,omitempty"`
}

// coherenceRMSEThreshold is the 6-hour rolling RMSE (mg/dL) above which the
// model is considered incoherent for MPC dosing.
const coherenceRMSEThreshold = 35.0

// freshFingerstickReanchorMin is the recency window (minutes) within which a
// logged fingerstick re-anchors the coherence gate. The hard-lock message
// promises "Log a new fingerstick or wait for CGM data", so a fresh
// calibration-grade meter reading must actually restore usability: the stale
// 6h RMSE breach is downgraded to a soft warning instead of dead-locking the
// user for the rest of the residual window.
const freshFingerstickReanchorMin = 30.0

// assessRMSECoherence classifies a 6h rolling RMSE value for the coherence
// gate. A breach stays a hard lock unless a fresh (<= freshFingerstickReanchorMin
// minutes old) non-censored fingerstick is on file, in which case the model is
// re-anchored to that reading and the breach is downgraded to a soft warning
// that keeps dosing available.
func assessRMSECoherence(rmse float64, freshFingerstick bool) (blocked bool, reason, softWarning string) {
	if rmse <= coherenceRMSEThreshold {
		return false, "", ""
	}
	if freshFingerstick {
		return false, "", fmt.Sprintf(
			"Model RMSE over the past 6 hours (%.1f mg/dL) exceeds the safety threshold of %.1f mg/dL, but a fresh fingerstick within the last %.0f minutes re-anchors the model. Dosing stays available — verify the reading before delivering.",
			rmse, coherenceRMSEThreshold, freshFingerstickReanchorMin)
	}
	return true, fmt.Sprintf(
		"Model RMSE over the past 6 hours (%.1f mg/dL) exceeds the safety threshold of %.1f mg/dL.",
		rmse, coherenceRMSEThreshold), ""
}

func resolveDeliveryMode(requested string, sensorMode string) string {
	switch strings.ToLower(strings.TrimSpace(requested)) {
	case "extended_wave":
		return "extended_wave"
	case "split_bolus":
		return "split_bolus"
	default:
		if sensorMode == "fingerstick" {
			return "extended_wave"
		}
		return "split_bolus"
	}
}

func summarizeScheduleToBolusPlan(sched mpc.DoseSchedule, mode string) mpc.BolusPlan {
	mealStart := sched.EffectiveMealStartMin()
	var immU, extU, followU float64
	var preBolusMin, extStartSim, followMin int

	if mode == "split_bolus" && len(sched.ExtendedWaves) == 0 {
		var active []mpc.DiscreteBolus
		for _, b := range sched.Boluses {
			if b.Units > 0 {
				active = append(active, b)
			}
		}
		if len(active) == 1 {
			simMin := active[0].AtMin + mealStart
			if simMin >= mpc.ImmediateBolusWindowMin {
				followU = active[0].Units
				followMin = simMin
			} else {
				immU = active[0].Units
				preBolusMin = -active[0].AtMin
			}
		} else {
			for i, b := range active {
				if i == 0 && b.AtMin <= 45 {
					immU += b.Units
					preBolusMin = -b.AtMin
				} else {
					followU += b.Units
					followMin = b.AtMin + mealStart
				}
			}
		}
		return mpc.BolusPlan{
			ImmediateUnits: math.Round(immU*10) / 10,
			DelayedUnits:   math.Round(followU*10) / 10,
			DelayMin:       followMin,
			PreBolusMin:    preBolusMin,
		}
	}

	for _, b := range sched.Boluses {
		if b.Units <= 0 {
			continue
		}
		if b.AtMin <= 45 {
			immU += b.Units
			preBolusMin = -b.AtMin
		} else {
			followU += b.Units
			followMin = b.AtMin
		}
	}
	for _, w := range sched.ExtendedWaves {
		if w.TotalUnits <= 0 || w.DurationMin <= 0 {
			continue
		}
		extU += w.TotalUnits
		extStartSim = w.StartMin + mealStart
	}
	delayMin := 0
	if extU > 0 {
		delayMin = extStartSim
	} else if followU > 0 {
		delayMin = followMin
	}
	if immU == 0 {
		preBolusMin = 0
	}
	return mpc.BolusPlan{
		ImmediateUnits: math.Round(immU*10) / 10,
		DelayedUnits:   math.Round((extU+followU)*10) / 10,
		DelayMin:       delayMin,
		PreBolusMin:    preBolusMin,
	}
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

		// Convert plasma insulin mass (pmol/kg) to mU/L (Ip/VI = pmol/L; 1 mU/L ≈ 6 pmol/L).
		plasmaInsulinMUl := state[stubbington.StateIp]
		if sm.Params.VI > 0 {
			plasmaInsulinMUl = (state[stubbington.StateIp] / sm.Params.VI) / 6.0
		}

		// Hepatic glycogenolysis suppression [0..1] for the EGP Sup. bar.
		egpSupp := 0.0
		idExcess := state[stubbington.StateId] - sm.Liver.Ipb
		if idExcess > 0 && sm.Liver.KGlycInsulin > 0 {
			egpSupp = 1.0 - 1.0/(1.0+sm.Liver.KGlycInsulin*idExcess)
		}

		totalCOB := filter.ComputeStubbingtonCOB(state)

		return TrajectoryState{
			TimeMin:       timeMin,
			IOB:           reportedIOB,
			COB:           totalCOB,
			GutStomach:    (state[stubbington.StateQsto1Carb] + state[stubbington.StateQsto1_Antrum] + state[stubbington.StateQsto_LipidBound] + state[stubbington.StateQsto2Carb] + state[stubbington.StateQstoLiqCarb] + state[stubbington.StateQstoLiq2Carb]) / 1000.0,
			GutIntestine:  state[stubbington.StateQgutCarb] / 1000.0,
			Subq1:         state[stubbington.StateT1] / 6000.0,
			Subq2:         totalDepot / 6000.0,
			PlasmaInsulin: plasmaInsulinMUl,
			X1:            state[stubbington.StateXReceptor],
			X2:            state[stubbington.StateX],
			X3:            egpSupp,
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
		w.Header().Set("Access-Control-Allow-Methods", "POST, GET, OPTIONS, PUT, PATCH, DELETE")
		w.Header().Set("Access-Control-Allow-Headers", "Content-Type, Authorization")
		if r.Method == "OPTIONS" {
			w.WriteHeader(http.StatusOK)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func RunOptimization(req OptimizeRequest) (*OptimizeResponse, error) {
	if req.Weight <= 0 {
		req.Weight = GetPatientWeightKg()
	}

	isStubbingtonEnKF := req.ModelType == "uva_padova" || req.ModelType == "stubbington" || req.ModelType == ""
	effectiveModelType := req.ModelType
	if isStubbingtonEnKF {
		effectiveModelType = "stubbington"
	} else if effectiveModelType == "" {
		effectiveModelType = "hovorka"
	}

	totalCarbs := req.CarbsG
	if req.SugarG > totalCarbs {
		totalCarbs = req.SugarG
	}

	var (
		physModel          solver.Model
		enkf               *filter.EnKF
		history            []mpc.TimeStep
		lstmHistory        []mpc.TimeStep
		simulatedBGs       []float64
		actualBGs          []float64
		residualTimestamps []time.Time
		trajectoryStates   []TrajectoryState
		latestBG           float64
		latestSource       string
		minutesSinceLastBG float64
		snapNow            = nowUTC()
		recentBoluses      []rawBolusEvent
		startMode          = "legacy"
		startIOB           float64
		startCOB           float64
		rawODEIOB          float64
		paramSrc           = "default"
		rawCGMBG           float64
		histCoveredUntil   time.Time
		estLowBG           float64
		// Velocity-safety evidence copied from the live snapshot (plan §4).
		lastAcceptedBG   *AcceptedBGReading
		prevAcceptedBG   *AcceptedBGReading
		lastUpdateGapMin float64
		lastUpdateSparse bool
	)

	if isStubbingtonEnKF {
		snap, err := GetOrBuildLiveEnKFSnapshot(req.Weight, nil)
		if err != nil {
			return nil, err
		}
		if snap.Mode == "no_data" || snap.LastReading == nil {
			return nil, fmt.Errorf("no blood glucose reading in the last 24 hours — log a fingerstick reading first")
		}
		if len(snap.EvalHistory) == 0 {
			return nil, fmt.Errorf("insufficient recent history to run optimizer")
		}

		enkf = snap.EnKF.Clone()
		physModel = snap.PosteriorModel.Clone()
		if origISM, clampedISM, baseISM, didClamp := clampOptimizationISM(physModel, enkf); didClamp {
			log.Printf("[MPC ISM-Clamp] Clamped live EnKF ISM %.3f -> %.3f (base %.3f, band [%.2fx, %.2fx])",
				origISM, clampedISM, baseISM, optISMMinMult, optISMMaxMult)
		}
		history = snap.EvalHistory
		lstmHistory = snap.LstmHistory
		simulatedBGs = snap.SimulatedBGs
		actualBGs = snap.ActualBGs
		residualTimestamps = snap.ResidualTimestamps
		trajectoryStates = append(trajectoryStates, snap.EvalStates...)
		latestBG = snap.EstMean
		latestSource = snap.LastReading.Source
		rawCGMBG = snap.LastReading.ValueMgDl
		minutesSinceLastBG = snap.MinutesSinceLastBG
		snapNow = snap.Now
		histCoveredUntil = snap.HistoryCoveredUntil
		recentBoluses = snap.RecentBoluses
		startMode = snap.Mode
		startIOB = snap.IOB
		startCOB = snap.COB
		rawODEIOB = snap.RawIOB
		estLowBG = snap.EstLow
		lastAcceptedBG = snap.LastAcceptedBG
		prevAcceptedBG = snap.PrevAcceptedBG
		lastUpdateGapMin = snap.LastUpdateGapMin
		lastUpdateSparse = snap.LastUpdateSparse
		if snap.HasCalibratedChampion {
			paramSrc = "champion"
		}
	} else {
		// Legacy single-model paths (uva_padova_legacy, uva_padova_baseline, hovorka)
		fullHistory := FetchExtendedHistoryFromDB(8)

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
		minutesSinceLastBG = time.Since(lastReading.Timestamp).Minutes()
		if minutesSinceLastBG < 0 {
			minutesSinceLastBG = 0
		}

		latestBG = lastReading.ValueMgDl
		latestSource = lastReading.Source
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

		initialTimeSinceMeal := 0.0
		if len(contextHistory) > 0 {
			initialTimeSinceMeal = contextHistory[0].TimeSinceMeal
		} else {
			initialTimeSinceMeal = history[0].TimeSinceMeal
		}

		if req.ModelType == "uva_padova_legacy" {
			trueFastingAnchor := 110.0
			uvaModel := model.NewUvaPadovaModel(req.Weight, trueFastingAnchor, basalRate, initialTimeSinceMeal)
			champParams := FetchChampionParameters()
			uvaModel.ApplyTuning(champParams)
			if HasCalibratedChampion() {
				paramSrc = "champion"
			}
			uvaModel.InjectBG(startingBG)
			physModel = uvaModel
		} else if req.ModelType == "uva_padova_baseline" {
			trueFastingAnchor := 110.0
			baselineModel := model.NewBaselineUvaPadovaModel(req.Weight, trueFastingAnchor, basalRate, initialTimeSinceMeal)
			baselineModel.InjectBG(startingBG)
			physModel = baselineModel
		} else {
			trueFastingAnchor := 110.0
			physModel = model.NewHovorkaModel(req.Weight, trueFastingAnchor/18.0182, 10.0)
			physModel.InjectBG(startingBG)
			hModel := physModel.(*model.HovorkaModel)
			switch req.InfusionSite {
			case "Arm":
				hModel.Params.TMaxI = 70.0
			case "Leg":
				hModel.Params.TMaxI = 85.0
			default:
				hModel.Params.TMaxI = 55.0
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

		var recentBGs []float64
		medicationDoses, _ := GetRecentMedicationDoses(48)
		medDoseIdx := 0
		var doseTimes []time.Time
		for _, md := range medicationDoses {
			if dt, err := time.Parse(time.RFC3339, md.Timestamp); err == nil {
				doseTimes = append(doseTimes, dt)
			}
		}
		lstmHistory = make([]mpc.TimeStep, len(history))
		copy(lstmHistory, history)
		var hrGuard stubbington.HRSpikeGuard

		for _, step := range contextHistory {
			var stepTime time.Time
			if ts, err := time.Parse(time.RFC3339, step.Timestamp); err == nil {
				stepTime = ts
			}
			activityLevel := hrGuard.EffectiveActivityLevel(step.StepRate, step.HeartRateBPM, step.RestingHRBPM)

			physModel.SetBasalRate(step.BasalRateUHr)
			if sm, ok := physModel.(*stubbington.StubbingtonModel); ok {
				sm.OP5StateOverride = step.OP5BasalState
			}
			physModel.SetTimeSinceMeal(step.TimeSinceMeal)
			if !stepTime.IsZero() {
				localTS := stepTime.In(defaultResidualLocation())
				wallHour := float64(localTS.Hour()) + float64(localTS.Minute())/60.0
				physModel.SetWallClockHour(wallHour)
			}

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

			if step.CarbsG > 0 || step.FatG > 0 || step.ProteinG > 0 {
				if sm, ok := physModel.(*stubbington.StubbingtonModel); ok {
					if step.HasMealFructoseShare {
						sm.SetNextMealFructoseShare(step.MealFructoseShare)
					}
					sm.AddMealWithViscosity(step.CarbsG, step.SugarsG, step.FatG, step.ProteinG, step.FiberG, step.GlycemicIndex, step.MealViscosity, step.MealMatrixSource)
				} else {
					physModel.AddMeal(step.CarbsG, step.SugarsG, step.FatG, step.ProteinG, step.FiberG, step.GlycemicIndex)
				}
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

			integrateStepWithExtendedWave(physModel, step)
		}

		if len(contextHistory) > 0 && contextHistory[len(contextHistory)-1].HasBG {
			latestContextBG := contextHistory[len(contextHistory)-1].BGError
			physModel.InjectBG(latestContextBG)
		}

		for i, step := range history {
			var stepTime time.Time
			if ts, err := time.Parse(time.RFC3339, step.Timestamp); err == nil {
				stepTime = ts
			}
			activityLevel := hrGuard.EffectiveActivityLevel(step.StepRate, step.HeartRateBPM, step.RestingHRBPM)

			physModel.SetBasalRate(step.BasalRateUHr)
			if sm, ok := physModel.(*stubbington.StubbingtonModel); ok {
				sm.OP5StateOverride = step.OP5BasalState
			}
			physModel.SetTimeSinceMeal(step.TimeSinceMeal)
			if !stepTime.IsZero() {
				localTS := stepTime.In(defaultResidualLocation())
				wallHour := float64(localTS.Hour()) + float64(localTS.Minute())/60.0
				physModel.SetWallClockHour(wallHour)
			}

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

			if step.CarbsG > 0 || step.FatG > 0 || step.ProteinG > 0 {
				if sm, ok := physModel.(*stubbington.StubbingtonModel); ok {
					if step.HasMealFructoseShare {
						sm.SetNextMealFructoseShare(step.MealFructoseShare)
					}
					sm.AddMealWithViscosity(step.CarbsG, step.SugarsG, step.FatG, step.ProteinG, step.FiberG, step.GlycemicIndex, step.MealViscosity, step.MealMatrixSource)
				} else {
					physModel.AddMeal(step.CarbsG, step.SugarsG, step.FatG, step.ProteinG, step.FiberG, step.GlycemicIndex)
				}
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

			integrateStepWithExtendedWave(physModel, step)
			if step.HasBG && step.BGError > 0 {
				simulatedBGs = append(simulatedBGs, physModel.GetBG())
				actualBGs = append(actualBGs, step.BGError)
				residualTimestamps = append(residualTimestamps, stepTime)
			}
		}
	}

	// Calculate RMSE to determine if model is coherent (ignoring excluded timestamps)
	coherenceExcl, _ := GetExclusionWindowsInRange(snapNow.Add(-6*time.Hour), snapNow.Add(5*time.Minute))
	rmse, _ := ComputeCoherenceRMSE(simulatedBGs, actualBGs, residualTimestamps, coherenceExcl)

	// A fresh fingerstick re-anchors the model, so a stale 6h RMSE breach is
	// downgraded to a soft warning instead of hard-locking dosing.
	rmseBlocked, rmseReason, coherenceSoftWarning := assessRMSECoherence(rmse, hasFreshFingerstick(snapNow, freshFingerstickReanchorMin))
	isCoherent := !rmseBlocked
	coherenceReason := rmseReason

	sensorFlagged := false
	if isStubbingtonEnKF {
		if startMode == "cgm" && rawCGMBG > 0 {
			innovation := rawCGMBG - latestBG
			sensorThreshold := math.Max(10.0, rawCGMBG*0.09)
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
			}
		}
	} else if latestSource != "" && isCGM(latestSource) && minutesSinceLastBG <= cgmFreshnessMin() {
		// Legacy Sensor Fault Detection ("Lie Detector")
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
	} else {
		if sm, ok := physModel.(*stubbington.StubbingtonModel); ok {
			latestBG = sm.GetPlasmaBG()
		} else {
			latestBG = physModel.GetBG()
		}
	}

	// Add t=0 state matching the exact live snapshot (IOB, COB, BG)
	t0State := mapStateToTrajectoryState(0, physModel)
	if isStubbingtonEnKF {
		t0State.IOB = startIOB
		t0State.COB = startCOB
	} else {
		startIOB = t0State.IOB
		startCOB = t0State.COB
		rawODEIOB = t0State.IOB
	}
	trajectoryStates = append(trajectoryStates, t0State)

	// 4. Run MPC Optimizer (blocked if BG is stale > 60 min and not SimulateOnly)
	horizonMin := 600
	// Pump capabilities from the default profile (provider/pump plan steps 1.20, 2.1-2.4);
	// DefaultConstraints().MaxBolusU() == 30.0, byte-identical to the old literal.
	// Step 2.5/2.6: constraints and optimizer family now come from the persisted
	// active profile (DefaultProfile() when none is stored => identical output).
	activeProfile := getActivePumpProfile()
	pumpConstraints := mpc.NewPumpConstraints(activeProfile)
	maxBolus := pumpConstraints.MaxBolusU()
	// delivery_mode in the request is still honoured for back-compat, but the
	// profile can veto extended waves when it truly lacks extended support
	// (MDI). An explicit extended_wave request on an auto-mode pump (e.g.
	// Omnipod 5) is honored: the user switches the pod to Manual Mode.
	effectiveDeliveryMode := resolveDeliveryModeForProfile(req.DeliveryMode, startMode, activeProfile)

	// An explicit extended-wave selection on a profile whose automated mode
	// disables extended boluses (Omnipod 5) signals the user switches the
	// pump to Manual Mode for the extended wave window and resumes Automated
	// Mode once the wave completes. Setting ManualDuringExtendedWaves
	// suspends AutoBasal only while an extended wave is actively delivering
	// instead of disabling it for the entire 10-hour rollout.
	manualModeOverride := effectiveDeliveryMode == "extended_wave" && activeProfile.AutoModeDisablesExtended
	if manualModeOverride {
		if sm, ok := physModel.(*stubbington.StubbingtonModel); ok {
			sm.ManualDuringExtendedWaves = true
		}
		if enkf != nil {
			for _, m := range enkf.Models {
				if m != nil {
					m.ManualDuringExtendedWaves = true
				}
			}
		}
	}
	// Auto-basal gates extended waves inside the optimizers
	// (PumpConstraints.ExtendedAllowed); a Manual Mode override must not.
	autoBasalGating := autoBasalActive(activeProfile, startMode) && !manualModeOverride
	if sm, ok := physModel.(*stubbington.StubbingtonModel); ok {
		sm.AutoBasalUpsideCapMult = stubbington.DefaultRolloutAutoBasalCapMult
		sm.OP5StateOverride = ""
		sm.SetPendingMealViscosity(req.Viscosity, req.MatrixSource)
	}
	if enkf != nil {
		enkf.SetAutoBasalUpsideCapMult(stubbington.DefaultRolloutAutoBasalCapMult)
		enkf.ClearOP5StateOverride()
		for _, m := range enkf.Models {
			if m != nil {
				m.SetPendingMealViscosity(req.Viscosity, req.MatrixSource)
			}
		}
	}

	var bestPlan mpc.BolusPlan
	var bestSchedule mpc.DoseSchedule
	var scheduleBreakdown string
	var trajectory []float64
	var metrics mpc.ConfidenceMetrics
	var postHypoGuard *mpc.PostHypoGuard
	var bgSlopeMgDlMin float64
	userSettings := GetUserSettings()

	// Fingerstick-mode forecasts sample plasma BG (GetPlasmaBG), matching the
	// dashboard forecast path (EnKF Summary("fingerstick") reports plasma) and
	// the CMAES cost rollouts (OptimizationContext.UsePlasmaBG). CGM mode keeps
	// lagged interstitial sampling (GetBG).
	predictOptimizeTrajectory := func(m solver.Model, sched mpc.DoseSchedule) []float64 {
		if startMode == "fingerstick" {
			traj, _ := mpc.PredictScheduleTrajectoryPlasma(m, sched, horizonMin, totalCarbs, req.SugarG, req.FatG, req.ProteinG, req.FiberG, req.GlycemicIndex)
			return traj
		}
		traj, _ := mpc.PredictScheduleTrajectory(m, sched, horizonMin, totalCarbs, req.SugarG, req.FatG, req.ProteinG, req.FiberG, req.GlycemicIndex)
		return traj
	}

	// Pure ODE vs Hybrid LSTM overlay (populated only when LSTM residuals are merged)
	var odeBaselineMgdl []float64
	lstmMaxAbsDelta := 0.0

	var bgSched *mpc.FutureSchedule
	if isStubbingtonEnKF {
		bgSched, _ = QueryFutureSchedule(getDB(), histCoveredUntil, snapNow, horizonMin)
	}

	preCandidateModel := physModel.Clone()
	if req.CaffeineMg > 0 && isStubbingtonEnKF {
		if sm, ok := physModel.(*stubbington.StubbingtonModel); ok {
			sm.AddCaffeineDose(req.CaffeineMg)
		}
		if enkf != nil {
			enkf.AddCaffeineDoseAtOffset(0.0, req.CaffeineMg)
		}
	}
	if req.AlcoholGrams > 0 && isStubbingtonEnKF {
		if sm, ok := physModel.(*stubbington.StubbingtonModel); ok {
			sm.AddAlcoholDose(req.AlcoholGrams)
		}
		if enkf != nil {
			enkf.AddAlcoholDoseAtOffset(0.0, req.AlcoholGrams)
		}
	}

	if req.SimulateOnly {
		bestPlan = mpc.BolusPlan{
			ImmediateUnits: req.ManualBolus,
		}
		bestSchedule = mpc.ScheduleFromBolusPlan(bestPlan)
		bestSchedule.Background = bgSched
		scheduleBreakdown = fmt.Sprintf("Manual %.1fU", req.ManualBolus)
		physModelForSim := physModel.Clone()
		trajectory = predictOptimizeTrajectory(physModelForSim, bestSchedule)
	} else if isCensoredHigh(latestSource) {
		isCoherent = false
		coherenceReason = "Meter read HI (>600 mg/dL) — follow your clinical high-BG/ketone protocol and check infusion site; log a numeric BG before using MPC dosing."
		bestPlan = mpc.BolusPlan{}
		bestSchedule = mpc.DoseSchedule{Background: bgSched}
		scheduleBreakdown = "0.0U (HI Safety Lockout)"
		physModelForZero := physModel.Clone()
		trajectory = predictOptimizeTrajectory(physModelForZero, bestSchedule)
	} else if minutesSinceLastBG > 60.0 {
		isCoherent = false
		coherenceReason = fmt.Sprintf("Last BG check was %.0f min ago — log a fresh fingerstick before calculating a bolus.", minutesSinceLastBG)
		bestPlan = mpc.BolusPlan{}
		bestSchedule = mpc.DoseSchedule{Background: bgSched}
		scheduleBreakdown = "0.0U (Stale BG Lockout)"
		physModelForZero := physModel.Clone()
		trajectory = predictOptimizeTrajectory(physModelForZero, bestSchedule)
	} else {
		log.Printf("[MPC Input] Mode=%s BG=%.0f Carbs=%.0f Sugar=%.0f Fat=%.0f Protein=%.0f Fiber=%.0f Weight=%.1f",
			effectiveDeliveryMode, physModel.GetBG(), totalCarbs, req.SugarG, req.FatG, req.ProteinG, req.FiberG, req.Weight)

		var optCtx *mpc.OptimizationContext
		if isStubbingtonEnKF && enkf != nil {
			// Shared dG/dt source selector (EnKF velocity safety plan §4):
			// dG/dt is never computed by differencing a pre-update predicted
			// glucose against a post-update assimilated glucose. Sparse /
			// fingerstick-only re-anchors use the post-update ODE derivative;
			// dense CGM uses a <=20-min same-stream measured pair.
			velSource := filter.VelocitySourceUnavailable
			if sm, ok := physModel.(*stubbington.StubbingtonModel); ok {
				ev := filter.BGSlopeEvidence{
					Mode:         startMode,
					SparseUpdate: lastUpdateSparse,
					LatestAgeMin: minutesSinceLastBG,
					Posterior:    sm,
					Meta:         defaultSensorMeta("cgm"),
				}
				if prevAcceptedBG != nil {
					ev.PrevBG = prevAcceptedBG.ValueMgDl
					ev.PrevTime = prevAcceptedBG.Time
				}
				if lastAcceptedBG != nil {
					ev.LatestBG = lastAcceptedBG.ValueMgDl
					ev.LatestTime = lastAcceptedBG.Time
					ev.LatestIsCGM = isCGM(lastAcceptedBG.Source) &&
						prevAcceptedBG != nil && isCGM(prevAcceptedBG.Source)
				}
				vel := filter.SelectBGSlope(ev)
				bgSlopeMgDlMin = vel.MgDlMin
				velSource = vel.Source
			}
			log.Printf("[MPC Velocity] source=%s slope=%.3f mg/dL/min (lastUpdateSparse=%v lastGap=%.0fmin)",
				velSource, bgSlopeMgDlMin, lastUpdateSparse, lastUpdateGapMin)
			optCtx = &mpc.OptimizationContext{
				Ensemble:           enkf.StratifiedMPCMembers(),
				EstLowBG:           estLowBG,
				ActiveIOB:          startIOB,
				BGSlopeMgDlMin:     bgSlopeMgDlMin,
				MinutesSinceLastBG: minutesSinceLastBG,
				UsePlasmaBG:        startMode == "fingerstick",
				CVaRLambda:         0.65,
				Constraints:        &pumpConstraints,
				AutoBasalActive:    autoBasalGating,
				ClinicalICR:        userSettings.ICR,
				ClinicalCF:         userSettings.CF,
				TargetBG:           userSettings.TargetBG,
			}
		}

		// Non-stochastic path: no EnKF context, but a non-default profile must
		// still reach the optimizers (e.g. MDI's coarse unit step). The default
		// profile keeps the nil context so behavior stays bit-identical.
		if optCtx == nil && activeProfile != delivery.DefaultProfile() {
			optCtx = &mpc.OptimizationContext{
				Constraints:     &pumpConstraints,
				AutoBasalActive: autoBasalGating,
			}
		}

		var cmaesRes mpc.CMAESBolusResult
		if effectiveDeliveryMode == "extended_wave" {
			cmaesRes = mpc.OptimizeBolusMultiWaveCMAESWithContext(physModel, lstmHistory, horizonMin, maxBolus, totalCarbs, req.SugarG, req.FatG, req.ProteinG, req.FiberG, req.GlycemicIndex, req.EnableLSTM, bgSched, optCtx)
		} else {
			cmaesRes = mpc.OptimizeBolusSplitCMAESWithContext(physModel, lstmHistory, horizonMin, maxBolus, totalCarbs, req.SugarG, req.FatG, req.ProteinG, req.FiberG, req.GlycemicIndex, req.EnableLSTM, bgSched, optCtx)
		}
		bestSchedule = cmaesRes.Schedule
		bestPlan = cmaesRes.Plan
		trajectory = cmaesRes.Trajectory
		metrics = cmaesRes.Metrics
		scheduleBreakdown = cmaesRes.Breakdown

		if req.EnableLSTM {
			odeBaseline := predictOptimizeTrajectory(physModel.Clone(), bestSchedule)
			if len(odeBaseline) > 0 {
				odeBaselineMgdl = odeBaseline
				lstmMaxAbsDelta = mpc.MaxAbsDelta(trajectory, odeBaseline)
				log.Printf("[MPC LSTM Overlay] ODE baseline captured (%d pts), max |hybrid-ODE| = %.1f mg/dL",
					len(odeBaseline), lstmMaxAbsDelta)
			}
		}

		// Chance-constrained EnKF hypo guard: protect 10th-percentile ensemble trajectory >= 70 mg/dL
		// across the full optimization horizon (and at least 240 min after final bolus/wave delivery).
		// When starting BG is low/recovering before a significant meal (>=15g carbs) and the 0.0U
		// baseline recovers cleanly, decouple immediate vs. delayed gating: clamp immediate insulin
		// strictly while allowing the delayed split/wave so long as it causes no pre-recovery drop
		// and preserves the post-recovery >= 70 mg/dL floor.
		if enkf != nil && bestSchedule.TotalUnits() > 0 {
			guardHorizon := mpc.GuardHorizonMin(horizonMin, bestSchedule.LastDeliveryMin())
			zeroBaseline := enkf.ComputeZeroBaseline(
				bgSched, guardHorizon,
				totalCarbs, req.SugarG, req.FatG, req.ProteinG, req.FiberG, req.GlycemicIndex,
			)

			plasmaStartBG := latestBG
			if sm, ok := physModel.(*stubbington.StubbingtonModel); ok {
				plasmaStartBG = sm.GetPlasmaBG()
			}
			guardStartBG := math.Min(latestBG, plasmaStartBG)
			guardrails := mpc.ResolveMealSplitGuardrails(totalCarbs, req.FatG, req.ProteinG, guardStartBG, optCtx)
			canDecoupleDelayed := totalCarbs >= 15.0 && zeroBaseline.Recovering && !guardrails.EnforceLowFat
			immediateHypoRisk := guardStartBG < 80.0 || zeroBaseline.P10StartBG < 80.0 || zeroBaseline.P10EarlyMinBG < 75.0

			throttled := false
			var guardDetail string
			if canDecoupleDelayed {
				if immediateHypoRisk && bestSchedule.ImmediateUnits() > 0 {
					bestSchedule.ClampImmediateToZero()
					throttled = true
				}
				guardHorizon = mpc.GuardHorizonMin(horizonMin, bestSchedule.LastDeliveryMin())
				eval := enkf.EvaluateScheduleAgainstBaseline(
					bestSchedule, zeroBaseline, guardHorizon,
					totalCarbs, req.SugarG, req.FatG, req.ProteinG, req.FiberG, req.GlycemicIndex,
				)

				for iter := 0; iter < 10 && bestSchedule.ImmediateUnits() > 0 && (eval.P10EarlyMinBG < 75.0 || eval.P10PreRecoveryMaxDrop > 0.5); iter++ {
					if bestSchedule.ImmediateUnits() <= 0.2 || iter == 9 {
						bestSchedule.ClampImmediateToZero()
					} else {
						bestSchedule.ScaleImmediate(0.7)
					}
					throttled = true
					guardHorizon = mpc.GuardHorizonMin(horizonMin, bestSchedule.LastDeliveryMin())
					eval = enkf.EvaluateScheduleAgainstBaseline(
						bestSchedule, zeroBaseline, guardHorizon,
						totalCarbs, req.SugarG, req.FatG, req.ProteinG, req.FiberG, req.GlycemicIndex,
					)
				}

				for iter := 0; iter < 10 && (eval.P10PostRecoveryMinBG < 70.0 || eval.P10PreRecoveryMaxDrop > 0.5) && bestSchedule.TotalUnits() > 0.1; iter++ {
					if bestSchedule.ImmediateUnits() > 0 && (eval.P10EarlyMinBG < 75.0 || eval.P10PreRecoveryMaxDrop > 0.5) {
						if bestSchedule.ImmediateUnits() <= 0.2 {
							bestSchedule.ClampImmediateToZero()
						} else {
							bestSchedule.ScaleImmediate(0.7)
						}
					} else if bestSchedule.ImmediateUnits() > 0 {
						bestSchedule.Scale(0.85)
					} else {
						bestSchedule.ScaleDelayed(0.85)
					}
					throttled = true
					guardHorizon = mpc.GuardHorizonMin(horizonMin, bestSchedule.LastDeliveryMin())
					eval = enkf.EvaluateScheduleAgainstBaseline(
						bestSchedule, zeroBaseline, guardHorizon,
						totalCarbs, req.SugarG, req.FatG, req.ProteinG, req.FiberG, req.GlycemicIndex,
					)
				}

				if (eval.P10PostRecoveryMinBG < 70.0 || eval.P10PreRecoveryMaxDrop > 0.5) && bestSchedule.TotalUnits() > 0 {
					bestSchedule.Scale(0)
					throttled = true
				}
				guardDetail = fmt.Sprintf("postRecP10=%.1f preDrop=%.1f p10Start=%.1f",
					eval.P10PostRecoveryMinBG, eval.P10PreRecoveryMaxDrop, zeroBaseline.P10StartBG)
			} else {
				eval := enkf.EvaluateScheduleAgainstBaseline(
					bestSchedule, zeroBaseline, guardHorizon,
					totalCarbs, req.SugarG, req.FatG, req.ProteinG, req.FiberG, req.GlycemicIndex,
				)
				p10Min := eval.P10MinBG
				for iter := 0; iter < 10 && p10Min < 70.0 && bestSchedule.TotalUnits() > 0.1; iter++ {
					bestSchedule.Scale(0.85)
					throttled = true
					guardHorizon = mpc.GuardHorizonMin(horizonMin, bestSchedule.LastDeliveryMin())
					p10Min, _ = enkf.PredictScheduleLowerBound(bestSchedule, guardHorizon, totalCarbs, req.SugarG, req.FatG, req.ProteinG, req.FiberG, req.GlycemicIndex)
				}
				if p10Min < 70.0 && zeroBaseline.P10MinBG < 70.0 && bestSchedule.TotalUnits() > 0 {
					bestSchedule.Scale(0)
					throttled = true
				}
				guardDetail = fmt.Sprintf("p10Min=%.1f", p10Min)
			}

			if throttled && guardrails.EnforceLowFat && bestSchedule.TotalUnits() > 0 {
				mpc.EnforceLowFatScheduleGuardrails(&bestSchedule, guardrails, pumpConstraints)
			}

			if throttled {
				bestPlan = summarizeScheduleToBolusPlan(bestSchedule, effectiveDeliveryMode)
				throttledTotal := bestSchedule.TotalUnits()
				scheduleBreakdown = fmt.Sprintf("Guarded %.1fU (Imm %.1fU + Del/Ext %.1fU)", throttledTotal, bestPlan.ImmediateUnits, bestPlan.DelayedUnits)
				if metrics.MaxTotalDose > throttledTotal {
					metrics.MaxTotalDose = throttledTotal
				}
				if metrics.MinTotalDose > throttledTotal {
					metrics.MinTotalDose = throttledTotal
				}
				if metrics.MaxImmediateDose > bestPlan.ImmediateUnits {
					metrics.MaxImmediateDose = bestPlan.ImmediateUnits
				}
				if metrics.MinImmediateDose > bestPlan.ImmediateUnits {
					metrics.MinImmediateDose = bestPlan.ImmediateUnits
				}
				if metrics.MaxDelayedDose > bestPlan.DelayedUnits {
					metrics.MaxDelayedDose = bestPlan.DelayedUnits
				}
				if metrics.MinDelayedDose > bestPlan.DelayedUnits {
					metrics.MinDelayedDose = bestPlan.DelayedUnits
				}
				log.Printf("[EnKF-Guard] Throttled %s schedule to %.1fU (Imm=%.1fU Del/Ext=%.1fU) to protect p10 lower bound (%s)",
					effectiveDeliveryMode, throttledTotal, bestPlan.ImmediateUnits, bestPlan.DelayedUnits, guardDetail)
				physTraj := predictOptimizeTrajectory(physModel.Clone(), bestSchedule)
				if req.EnableLSTM {
					odeBaselineMgdl = physTraj
					lstmCtx := lstmHistory
					if len(lstmCtx) > 24 {
						lstmCtx = lstmCtx[len(lstmCtx)-24:]
					}
					residuals := mpc.FetchResiduals(lstmCtx, horizonMin/5)
					trajectory = mpc.MergePredictions(physTraj, residuals)
					lstmMaxAbsDelta = mpc.MaxAbsDelta(trajectory, odeBaselineMgdl)
				} else {
					trajectory = physTraj
				}
			}
		}

		// Post-hypo rescue-carb attenuation (inactive => no change at all).
		if g := evaluatePostHypoForOptimize(snapNow, latestBG, totalCarbs, latestSource, GetUserSettings().ICR); g.Active {
			gc := g
			postHypoGuard = &gc
			if bestSchedule.TotalUnits() > 0 {
				var scale float64
				if g.Held {
					scale = 0
				} else {
					scale = g.DoseScale
					if g.DoseCapU > 0 && bestSchedule.TotalUnits()*scale > g.DoseCapU {
						scale = g.DoseCapU / bestSchedule.TotalUnits()
					}
				}
				bestSchedule.Scale(scale)
				bestPlan = summarizeScheduleToBolusPlan(bestSchedule, effectiveDeliveryMode)
				guardedTotal := bestSchedule.TotalUnits()
				scheduleBreakdown = fmt.Sprintf("Post-hypo guarded %.1fU (Imm %.1fU + Del/Ext %.1fU)", guardedTotal, bestPlan.ImmediateUnits, bestPlan.DelayedUnits)
				metrics.MaxTotalDose = math.Min(metrics.MaxTotalDose, guardedTotal)
				metrics.MinTotalDose = math.Min(metrics.MinTotalDose, guardedTotal)
				metrics.MaxImmediateDose = math.Min(metrics.MaxImmediateDose, bestPlan.ImmediateUnits)
				metrics.MinImmediateDose = math.Min(metrics.MinImmediateDose, bestPlan.ImmediateUnits)
				metrics.MaxDelayedDose = math.Min(metrics.MaxDelayedDose, bestPlan.DelayedUnits)
				metrics.MinDelayedDose = math.Min(metrics.MinDelayedDose, bestPlan.DelayedUnits)
				physTraj := predictOptimizeTrajectory(physModel.Clone(), bestSchedule)
				if req.EnableLSTM {
					odeBaselineMgdl = physTraj
					lstmCtx := lstmHistory
					if len(lstmCtx) > 24 {
						lstmCtx = lstmCtx[len(lstmCtx)-24:]
					}
					trajectory = mpc.MergePredictions(physTraj, mpc.FetchResiduals(lstmCtx, horizonMin/5))
					lstmMaxAbsDelta = mpc.MaxAbsDelta(trajectory, odeBaselineMgdl)
				} else {
					trajectory = physTraj
				}
			}
			log.Printf("[PostHypo] %s", g.Reason)
		}

		// Hard clinical ICR/CF dose sanity cap (safety ceiling on MPC recommendations).
		if isCoherent && bestSchedule.TotalUnits() > 0 {
			if ceilingU, hardCapU, ok := computeClinicalDoseHardCap(totalCarbs, latestBG, userSettings.TargetBG, userSettings.ICR, userSettings.CF, startIOB); ok && bestSchedule.TotalUnits() > hardCapU+1e-6 {
				preCapU := bestSchedule.TotalUnits()
				if hardCapU <= 0 {
					bestSchedule.Scale(0)
				} else {
					bestSchedule.Scale(hardCapU / preCapU)
					if step := pumpConstraints.BolusStepU(); step > 0 {
						snapScheduleDownToStep(&bestSchedule, step)
					}
				}
				bestPlan = summarizeScheduleToBolusPlan(bestSchedule, effectiveDeliveryMode)
				cappedTotal := bestSchedule.TotalUnits()
				scheduleBreakdown = fmt.Sprintf("Clinical-cap guarded %.1fU (was %.1fU; Imm %.1fU + Del/Ext %.1fU)", cappedTotal, preCapU, bestPlan.ImmediateUnits, bestPlan.DelayedUnits)
				warnMsg := fmt.Sprintf("MPC dose clamped from %.1fU to %.1fU (clinical ICR/CF ceiling %.1fU)", preCapU, cappedTotal, ceilingU)
				if coherenceSoftWarning != "" {
					coherenceSoftWarning += " | " + warnMsg
				} else {
					coherenceSoftWarning = warnMsg
				}
				metrics.MaxTotalDose = math.Min(metrics.MaxTotalDose, cappedTotal)
				metrics.MinTotalDose = math.Min(metrics.MinTotalDose, cappedTotal)
				metrics.MaxImmediateDose = math.Min(metrics.MaxImmediateDose, bestPlan.ImmediateUnits)
				metrics.MinImmediateDose = math.Min(metrics.MinImmediateDose, bestPlan.ImmediateUnits)
				metrics.MaxDelayedDose = math.Min(metrics.MaxDelayedDose, bestPlan.DelayedUnits)
				metrics.MinDelayedDose = math.Min(metrics.MinDelayedDose, bestPlan.DelayedUnits)
				physTraj := predictOptimizeTrajectory(physModel.Clone(), bestSchedule)
				if req.EnableLSTM {
					odeBaselineMgdl = physTraj
					lstmCtx := lstmHistory
					if len(lstmCtx) > 24 {
						lstmCtx = lstmCtx[len(lstmCtx)-24:]
					}
					trajectory = mpc.MergePredictions(physTraj, mpc.FetchResiduals(lstmCtx, horizonMin/5))
					lstmMaxAbsDelta = mpc.MaxAbsDelta(trajectory, odeBaselineMgdl)
				} else {
					trajectory = physTraj
				}
				log.Printf("[ClinicalCap] %s", warnMsg)
			}
		}

		if totalCarbs <= 0 && startCOB+bgSched.TotalScheduledCarbsG() <= mpc.FastingCOBThresholdG {
			metrics.MinTotalDose = 0
			metrics.MinImmediateDose = 0
			metrics.MinDelayedDose = 0
		}

		log.Printf("[MPC Result] (%s) Total=%.1fU [%s] Immediate=%.1fU Delayed=%.1fU PreBolus=%dmin Delay=%dmin",
			effectiveDeliveryMode, bestSchedule.TotalUnits(), scheduleBreakdown, bestPlan.ImmediateUnits, bestPlan.DelayedUnits, bestPlan.PreBolusMin, bestPlan.DelayMin)
	}

	// Now re-run physics with bestSchedule to get the state trajectory
	physModelCopy := physModel.Clone()
	_, futureStates := mpc.PredictScheduleTrajectory(physModelCopy, bestSchedule, horizonMin, totalCarbs, req.SugarG, req.FatG, req.ProteinG, req.FiberG, req.GlycemicIndex)

	var futureBoluses []rawBolusEvent
	if isStubbingtonEnKF {
		futureBoluses = append(futureBoluses, recentBoluses...)
		mealStartMin := bestSchedule.EffectiveMealStartMin()
		for _, b := range bestSchedule.Boluses {
			if b.Units <= 0 {
				continue
			}
			simMin := b.AtMin + mealStartMin
			if simMin < 0 {
				simMin = 0
			}
			futureBoluses = append(futureBoluses, rawBolusEvent{
				ts:    snapNow.Add(time.Duration(simMin) * time.Minute),
				units: b.Units,
				kind:  "rapid",
			})
		}
		for _, w := range bestSchedule.ExtendedWaves {
			if w.TotalUnits <= 0 || w.DurationMin <= 0 {
				continue
			}
			simMin := w.StartMin + mealStartMin
			if simMin < 0 {
				simMin = 0
			}
			futureBoluses = append(futureBoluses, rawBolusEvent{
				ts:          snapNow.Add(time.Duration(simMin) * time.Minute),
				units:       w.TotalUnits,
				kind:        "extended",
				durationMin: w.DurationMin,
			})
		}
	}

	for i, s := range futureStates {
		if i == 0 {
			continue // skip t=0 as we already added it
		}
		timeMin := i * 5
		tempClone := physModel.Clone()
		tempClone.SetStateVector(s)
		st := mapStateToTrajectoryState(timeMin, tempClone)
		if isStubbingtonEnKF && len(futureBoluses) > 0 {
			futureTS := snapNow.Add(time.Duration(timeMin) * time.Minute)
			if clinIOB := ComputeClinicalIOB(futureBoluses, futureTS, getActivePumpProfile().Formulation.PeakMin, getActivePumpProfile().Formulation.DIAMin); clinIOB > st.IOB {
				st.IOB = clinIOB
			}
		}
		trajectoryStates = append(trajectoryStates, st)
	}

	// Save a RAW prediction (no MPC corrections, pre-candidate forcing) for the dashboard.
	rawSchedule := mpc.DoseSchedule{Background: bgSched}
	rawModelCopy := preCandidateModel.Clone()
	rawTrajectory := predictOptimizeTrajectory(rawModelCopy, rawSchedule)
	SavePrediction(rawTrajectory)

	// Compute clinical recommendation from user's known ICR/CF ratios
	carbDose := 0.0
	if userSettings.ICR > 0 {
		carbDose = totalCarbs / userSettings.ICR
	}
	correctionDose := 0.0
	if userSettings.CF > 0 && latestBG > userSettings.TargetBG {
		correctionDose = (latestBG - userSettings.TargetBG) / userSettings.CF
	}
	clinicalTotal := carbDose + correctionDose
	carbDose = math.Round(carbDose*10) / 10
	correctionDose = math.Round(correctionDose*10) / 10
	clinicalTotal = math.Round(clinicalTotal*10) / 10

	// IOB-adjusted ICR reference (display-only metadata; never a dose limit).
	// Omitted for manual simulations and blocked/HI/stale runs so a lockout is
	// not presented as a negative model adjustment (plan §5).
	var refBolusU, deltaFromRefU *float64
	var planFeasibility *mpc.PlanFeasibility
	if !req.SimulateOnly && isCoherent {
		if ref, ok := computeICRReferenceBolus(totalCarbs, latestBG, userSettings.TargetBG, userSettings.ICR, userSettings.CF, startIOB); ok {
			r := ref
			refBolusU = &r
			recTotal := finalRecommendedTotalU(bestSchedule, bestPlan)
			d := recTotal - ref
			deltaFromRefU = &d
			feas := mpc.EvaluatePlanFeasibility(mpc.PlanFeasibilityInput{
				CarbsG:            totalCarbs,
				StartBG:           latestBG,
				BGSlopeMgDlMin:    bgSlopeMgDlMin,
				RecommendedTotalU: recTotal,
				SafeMinTotalU:     metrics.MinTotalDose,
				SafeMaxTotalU:     metrics.MaxTotalDose,
				ClinicalRefU:      ref,
				PostHypoActive:    postHypoGuard != nil && postHypoGuard.Active,
			})
			if feas.Infeasible || feas.ModelMismatch {
				planFeasibility = &feas
				scheduleBreakdown = "INFEASIBLE / MODEL MISMATCH: " + scheduleBreakdown
				log.Printf("[Feasibility-Guard] code=%s rec=%.1fU ref=%.1fU (safe %.1f-%.1fU) reason=%s",
					feas.Code, recTotal, ref, metrics.MinTotalDose, metrics.MaxTotalDose, feas.Reason)
			}
		}
	}

	var clinicalCF *ClinicalCounterfactual
	if isCoherent {
		clinicalCF = runClinicalCounterfactual(
			physModel, startMode, horizonMin, bgSched,
			totalCarbs, req.SugarG, req.FatG, req.ProteinG, req.FiberG, req.GlycemicIndex,
			latestBG, startIOB, userSettings,
		)
	}

	resp := OptimizeResponse{
		ModelType:    effectiveModelType,
		DeliveryMode: effectiveDeliveryMode,
		StartingState: StartingStateSnapshot{
			Mode:             startMode,
			BG:               latestBG,
			IOB:              startIOB,
			COB:              startCOB,
			RawODEIOB:        rawODEIOB,
			ModelType:        effectiveModelType,
			ParametersSource: paramSrc,
		},
		BolusPlan:            bestPlan,
		DoseSchedule:         bestSchedule,
		ScheduleBreakdown:    scheduleBreakdown,
		BgCurve:              trajectory,
		History:              history,
		States:               trajectoryStates,
		ConfidenceMetrics:    metrics,
		IsCoherent:           isCoherent,
		CoherenceReason:      coherenceReason,
		CoherenceSoftWarning: coherenceSoftWarning,
		OdeBaselineMgDl:      odeBaselineMgdl,
		LstmMaxAbsDelta:      lstmMaxAbsDelta,
		SensorAnomaly:        sensorFlagged,
		ClinicalRecommendation: ClinicalRecommendation{
			CarbDose:       carbDose,
			CorrectionDose: correctionDose,
			TotalDose:      clinicalTotal,
			ICR:            userSettings.ICR,
			CF:             userSettings.CF,
			TargetBG:       userSettings.TargetBG,
			CurrentBG:      latestBG,
		},
		RefBolusU:              refBolusU,
		DeltaFromRefU:          deltaFromRefU,
		ClinicalCounterfactual: clinicalCF,
		PostHypoGuard:          postHypoGuard,
		PlanFeasibility:        planFeasibility,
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
	if req.Weight <= 0 {
		req.Weight = GetPatientWeightKg()
	}

	// --- OPTIMIZATION CACHE ---
	// Return cached result only when all inputs, clinical settings, and DB telemetry match.
	settings := GetUserSettings()
	fp := queryLiveStateFingerprint(getDB(), req.Weight, nowUTC())
	cacheKey := fmt.Sprintf("%.4f-%.4f-%.4f-%.4f-%.4f-%.4f-%.4f-%.4f-%.4f-%.4f-%s-%s-%s-%s-%t-%t-%.4f-%.2f-%.2f-%.2f-%s",
		req.Weight, req.CarbsG, req.SugarG, req.FatG, req.ProteinG, req.FiberG, req.GlycemicIndex, req.Viscosity, req.CaffeineMg, req.AlcoholGrams,
		req.MatrixSource, req.InfusionSite, req.ModelType, req.DeliveryMode, req.EnableLSTM, req.SimulateOnly, req.ManualBolus,
		settings.ICR, settings.CF, settings.TargetBG, fp)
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
	// Skip smoothing for manual simulation mode or blocked/incoherent runs so stale-BG 0.0U
	// safety lockouts never poison doseHistory and trigger false volatility alarms.
	if !req.SimulateOnly {
		if !resp.IsCoherent || (resp.PlanFeasibility != nil && (resp.PlanFeasibility.Infeasible || resp.PlanFeasibility.ModelMismatch)) {
			rawDose := finalRecommendedTotalU(resp.DoseSchedule, resp.BolusPlan)
			note := resp.CoherenceReason
			if resp.PlanFeasibility != nil && resp.PlanFeasibility.Reason != "" {
				note = resp.PlanFeasibility.Reason
			}
			resp.Stability = StabilityAssessment{
				RawDose:        rawDose,
				SmoothedDose:   rawDose,
				Confidence:     "low",
				ConfidenceNote: note,
				Variance:       0,
				IsStable:       false,
				SensorAnomaly:  resp.SensorAnomaly,
			}
		} else {
			doseHistoryMu.Lock()
			rawDose := resp.DoseSchedule.TotalUnits()
			if rawDose == 0 {
				rawDose = resp.BolusPlan.ImmediateUnits + resp.BolusPlan.DelayedUnits
			}

			inputKey := fmt.Sprintf("%.4f-%.4f-%.4f-%.4f-%.4f-%.4f-%.4f-%.4f-%.4f-%s-%s-%s-%t",
				req.Weight, req.CarbsG, req.SugarG, req.FatG, req.ProteinG, req.FiberG, req.GlycemicIndex, req.CaffeineMg, req.AlcoholGrams,
				req.InfusionSite, req.ModelType, req.DeliveryMode, req.EnableLSTM)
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
				if resp.StartingState.Mode == "cgm" {
					confidenceNote = fmt.Sprintf("Dose recommendation is volatile (σ=%.1fU over %d readings). Wait for 1–2 CGM ticks to confirm stabilization.", stdDev, len(doseHistory))
				} else {
					confidenceNote = fmt.Sprintf("Dose recommendation is volatile (σ=%.1fU over %d calculations). Take a fresh fingerstick check and inspect your infusion site before dosing.", stdDev, len(doseHistory))
				}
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

				if !recentBGStable {
					confidence = "medium"
					if confidenceNote == "" {
						if resp.StartingState.Mode == "cgm" {
							confidenceNote = "First reading with unstable BG — wait for 1 additional CGM tick to confirm."
						} else {
							confidenceNote = "First calculation with shifting BG — confirm with a fresh fingerstick check before dosing."
						}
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
			if req.CarbsG <= 0 && req.SugarG <= 0 && resp.StartingState.COB <= mpc.FastingCOBThresholdG {
				minSafe = 0
			}
			if rawDose == 0 && maxSafe == 0 {
				smoothedDose = 0
			} else {
				if maxSafe > 0 && smoothedDose > maxSafe {
					smoothedDose = maxSafe
				}
				if minSafe > 0 && smoothedDose < minSafe {
					smoothedDose = minSafe
				}
			}

			if rawDose > 0 {
				scale := smoothedDose / rawDose
				if math.Abs(scale-1.0) > 1e-6 {
					resp.BolusPlan.ImmediateUnits = math.Round(resp.BolusPlan.ImmediateUnits*scale*10) / 10
					resp.BolusPlan.DelayedUnits = math.Round(resp.BolusPlan.DelayedUnits*scale*10) / 10
					resp.DoseSchedule.Scale(scale)
				}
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
	}

	// Recompute the reference delta from the FINAL (post-smoothing) schedule
	// so the comparison never goes stale after HTTP dose smoothing (plan §5).
	// RefBolusU itself is unchanged; only the recommended total moved.
	if resp.RefBolusU != nil {
		d := finalRecommendedTotalU(resp.DoseSchedule, resp.BolusPlan) - *resp.RefBolusU
		resp.DeltaFromRefU = &d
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
	lastResponse = nil
	doseHistory = nil
	doseHistoryMu.Unlock()
	invalidateLiveSnapshotCache()
}

func buildDirectMealMatrixOverride(lag, coup, visc *float64, src string) *foodlib.FoodMatrixSnapshot {
	if lag == nil && coup == nil && visc == nil {
		return nil
	}
	return &foodlib.FoodMatrixSnapshot{
		SolidLagMin:    lag,
		MatrixCoupling: coup,
		Viscosity:      visc,
		MatrixSource:   src,
	}
}

type LogMealRequest struct {
	Name             string         `json:"name"`
	CarbsG           float64        `json:"carbs_g"`
	FatG             float64        `json:"fat_g"`
	ProteinG         float64        `json:"protein_g"`
	SugarG           float64        `json:"sugar_g"`
	FiberG           float64        `json:"fiber_g"`
	GlycemicIndex    int            `json:"glycemic_index"`
	CaffeineMg       float64        `json:"caffeine_mg"`
	AlcoholGrams     float64        `json:"alcohol_grams"`
	SolidLagMin      *float64       `json:"solid_lag_min,omitempty"`
	MatrixCoupling   *float64       `json:"matrix_coupling,omitempty"`
	Viscosity        *float64       `json:"viscosity,omitempty"`
	MatrixSource     string         `json:"matrix_source,omitempty"`
	SourceConfidence string         `json:"source_confidence,omitempty"`
	FoodLinks        []MealFoodLink `json:"food_links,omitempty"`
	FoodIDs          []int          `json:"food_ids,omitempty"`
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

	caffeineMg := req.CaffeineMg
	if caffeineMg < 0 || math.IsNaN(caffeineMg) || math.IsInf(caffeineMg, 0) {
		caffeineMg = 0
	}
	alcoholGrams := req.AlcoholGrams
	if alcoholGrams < 0 || math.IsNaN(alcoholGrams) || math.IsInf(alcoholGrams, 0) {
		alcoholGrams = 0
	}
	if !dbschema.IsValidMealSourceConfidence(req.SourceConfidence) {
		http.Error(w, "invalid source_confidence: must be verified_weighed, chain_menu_api, or ai_estimate", http.StatusBadRequest)
		return
	}
	sourceConfidence := dbschema.NormalizeMealSourceConfidence(req.SourceConfidence)
	links := normalizeMealFoodLinks(req.FoodLinks, req.FoodIDs)
	matrixOverride := buildDirectMealMatrixOverride(req.SolidLagMin, req.MatrixCoupling, req.Viscosity, req.MatrixSource)
	if _, err := LogMealWithFoodsForcingConfidenceAndMatrix(time.Now().UTC(), req.Name, req.CarbsG, req.FatG, req.ProteinG, req.SugarG, req.FiberG, req.GlycemicIndex, caffeineMg, alcoholGrams, sourceConfidence, links, matrixOverride); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	invalidateOptCache()
	w.WriteHeader(http.StatusOK)
}

type LogInsulinRequest struct {
	Units        float64 `json:"units"`
	Type         string  `json:"type"`
	DurationMin  int     `json:"duration_min"`
	Timestamp    string  `json:"timestamp,omitempty"`
	Formulation  string  `json:"formulation,omitempty"`
	DeliveryMode string  `json:"delivery_mode,omitempty"`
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
	if req.DurationMin < 0 || req.DurationMin > 480 {
		http.Error(w, "duration_min must be between 0 and 480", http.StatusBadRequest)
		return
	}
	ts := time.Now().UTC()
	if strings.TrimSpace(req.Timestamp) != "" {
		parsed, parseErr := parseFlexibleTimestamp(req.Timestamp)
		if parseErr != nil {
			http.Error(w, "invalid timestamp: "+parseErr.Error(), http.StatusBadRequest)
			return
		}
		ts = parsed.UTC()
	}
	insType := strings.TrimSpace(req.Type)
	if insType == "" {
		if req.DurationMin > 0 {
			insType = "extended"
		} else {
			insType = "rapid"
		}
	}

	if _, err := LogInsulinWithMetadataID(ts, req.Units, insType, req.DurationMin, req.Formulation, req.DeliveryMode); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	invalidateOptCache()
	w.WriteHeader(http.StatusOK)
}

type ExecutePlanRequest struct {
	Name                string                 `json:"name"`
	CarbsG              float64                `json:"carbs_g"`
	FatG                float64                `json:"fat_g"`
	ProteinG            float64                `json:"protein_g"`
	SugarG              float64                `json:"sugar_g"`
	FiberG              float64                `json:"fiber_g"`
	GlycemicIndex       int                    `json:"glycemic_index"`
	CaffeineMg          float64                `json:"caffeine_mg"`
	AlcoholGrams        float64                `json:"alcohol_grams"`
	SolidLagMin         *float64               `json:"solid_lag_min,omitempty"`
	MatrixCoupling      *float64               `json:"matrix_coupling,omitempty"`
	Viscosity           *float64               `json:"viscosity,omitempty"`
	MatrixSource        string                 `json:"matrix_source,omitempty"`
	SourceConfidence    string                 `json:"source_confidence,omitempty"`
	DeliveryMode        string                 `json:"delivery_mode"`
	ImmediateUnits      float64                `json:"immediate_units"`
	DelayedUnits        float64                `json:"delayed_units"`
	ExtendedUnits       float64                `json:"extended_units"`
	ExtendedDurationMin int                    `json:"extended_duration_min"`
	ExtendedStartMin    int                    `json:"extended_start_min"`
	FollowUpUnits       float64                `json:"follow_up_units"`
	FollowUpMin         int                    `json:"follow_up_min"`
	PreBolusMin         int                    `json:"prebolus_min"`
	DelayMin            int                    `json:"delay_min"`
	FoodLinks           []MealFoodLink         `json:"food_links,omitempty"`
	FoodIDs             []int                  `json:"food_ids,omitempty"`
	LogbookEntry        RecommendationLogEntry `json:"logbook_entry"`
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
	if !dbschema.IsValidMealSourceConfidence(req.SourceConfidence) {
		http.Error(w, "invalid source_confidence: must be verified_weighed, chain_menu_api, or ai_estimate", http.StatusBadRequest)
		return
	}
	sourceConfidence := dbschema.NormalizeMealSourceConfidence(req.SourceConfidence)

	now := nowUTC().UTC()
	var mealTime, immTime time.Time
	if req.PreBolusMin >= 0 {
		immTime = now
		mealTime = now.Add(time.Duration(req.PreBolusMin) * time.Minute)
	} else {
		mealTime = now
		immTime = now.Add(time.Duration(-req.PreBolusMin) * time.Minute)
	}

	var linkedDoseIDs []int64
	var pendingAlerts []bolusAlert // future-dated doses that get a push reminder

	// 1. Immediate Bolus
	if req.ImmediateUnits > 0 {
		doseID, err := LogInsulinWithDurationID(immTime, req.ImmediateUnits, "rapid", 0)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		linkedDoseIDs = append(linkedDoseIDs, doseID)
	}

	// 2. Meal / Drink
	caffeineMg := req.CaffeineMg
	if caffeineMg < 0 || math.IsNaN(caffeineMg) || math.IsInf(caffeineMg, 0) {
		caffeineMg = 0
	}
	alcoholGrams := req.AlcoholGrams
	if alcoholGrams < 0 || math.IsNaN(alcoholGrams) || math.IsInf(alcoholGrams, 0) {
		alcoholGrams = 0
	}
	if req.CarbsG > 0 || req.FatG > 0 || req.ProteinG > 0 || caffeineMg > 0 || alcoholGrams > 0 {
		links := normalizeMealFoodLinks(req.FoodLinks, req.FoodIDs)
		matrixOverride := buildDirectMealMatrixOverride(req.SolidLagMin, req.MatrixCoupling, req.Viscosity, req.MatrixSource)
		if _, err := LogMealWithFoodsForcingConfidenceAndMatrix(mealTime, req.Name, req.CarbsG, req.FatG, req.ProteinG, req.SugarG, req.FiberG, req.GlycemicIndex, caffeineMg, alcoholGrams, sourceConfidence, links, matrixOverride); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
	}

	// 3. Extended Square Wave (Manual Mode)
	if req.ExtendedUnits > 0 && req.ExtendedDurationMin > 0 {
		extOffset := req.ExtendedStartMin
		if extOffset < 0 {
			extOffset = 0
		}
		extTime := now.Add(time.Duration(extOffset) * time.Minute)
		doseID, err := LogInsulinWithDurationID(extTime, req.ExtendedUnits, "extended", req.ExtendedDurationMin)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		linkedDoseIDs = append(linkedDoseIDs, doseID)
		pendingAlerts = append(pendingAlerts, bolusAlert{BolusEventID: doseID, AlertType: alertTypeExtendedStart, DueAt: extTime, DoseU: req.ExtendedUnits})
	}

	// 4. Optional Follow-Up Bolus (relative to meal start)
	if req.FollowUpUnits > 0 {
		fuOffset := req.FollowUpMin
		if fuOffset < 0 {
			fuOffset = 0
		}
		followTime := mealTime.Add(time.Duration(fuOffset) * time.Minute)
		doseID, err := LogInsulinWithDurationID(followTime, req.FollowUpUnits, "rapid", 0)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		linkedDoseIDs = append(linkedDoseIDs, doseID)
		pendingAlerts = append(pendingAlerts, bolusAlert{BolusEventID: doseID, AlertType: alertTypeFollowup, DueAt: followTime, DoseU: req.FollowUpUnits})
	}

	// 5. Legacy / Auto-Safe Split Delayed Bolus (DelayMin is measured from simulation t=0 / now)
	if req.DelayedUnits > 0 && req.ExtendedUnits == 0 && req.FollowUpUnits == 0 {
		delayOffset := req.DelayMin
		if delayOffset < 0 {
			delayOffset = 0
		}
		delayedTime := now.Add(time.Duration(delayOffset) * time.Minute)
		doseID, err := LogInsulinWithDurationID(delayedTime, req.DelayedUnits, "rapid", 0)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		linkedDoseIDs = append(linkedDoseIDs, doseID)
		pendingAlerts = append(pendingAlerts, bolusAlert{BolusEventID: doseID, AlertType: alertTypeFollowup, DueAt: delayedTime, DoseU: req.DelayedUnits})
	}

	// 4. Save to Logbook
	id, err := SaveRecommendationLog(req.LogbookEntry)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	if err := LinkInsulinDosesToDecision(linkedDoseIDs, id); err != nil {
		log.Printf("[ExecutePlan] Warning: failed to link insulin_doses %v to decision %d: %v", linkedDoseIDs, id, err)
	}
	for _, a := range pendingAlerts {
		a.PlanID = id
		scheduleAlertBestEffort(a)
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
			Weight:       GetPatientWeightKg(),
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
	Tier           string                           `json:"tier,omitempty"`
	WindowLabel    string                           `json:"window_label"`
	ChampionRMSE   float64                          `json:"champion_rmse"`
	ChallengerRMSE float64                          `json:"challenger_rmse"`
	Ratios         optimizer.EmergentClinicalRatios `json:"ratios"`
	// RejectionReason is set when a Challenger was evaluated but not promoted.
	RejectionReason string `json:"rejection_reason,omitempty"`
	// Status is a human-readable summary, e.g. "Kept Champion (RMSE X vs. Challenger Y — rejected: <reason>)".
	Status string `json:"status,omitempty"`
}

// challengerRejectionReason returns "" when params/rmse are acceptable, else the blocking rule.
// Hard physiological bounds always apply; coherence and the absolute-RMSE cap are
// skipped when force is set. The absolute cap applies only to bootstrap fits
// (relativeToChampion=false); an improving Challenger is judged against the Champion.
func challengerRejectionReason(params []float64, rmse float64, force, relativeToChampion bool) string {
	return challengerRejectionReasonWithClinical(params, rmse, force, relativeToChampion, 0, 0, UserSettings{})
}

// challengerRejectionReasonWithClinical extends challengerRejectionReason with
// auto-promotion multiplier and clinical CF/ICR divergence guardrails when force is false.
func challengerRejectionReasonWithClinical(params []float64, rmse float64, force, relativeToChampion bool, weight, basalRate float64, settings UserSettings) string {
	if len(params) < 3 {
		return "incomplete parameter vector"
	}
	if math.IsNaN(rmse) || math.IsInf(rmse, 0) || rmse <= 0 {
		return "Challenger RMSE is not a valid positive number"
	}
	if !(params[0] > 0.38 && params[0] < 2.95) {
		return fmt.Sprintf("sensitivity %.2fx outside physiological bounds (0.38-2.95x)", params[0])
	}
	if !(params[2] > 0.52 && params[2] < 1.78) {
		return fmt.Sprintf("EGP %.2fx outside physiological bounds (0.52-1.78x)", params[2])
	}
	if force {
		return ""
	}
	if !relativeToChampion && rmse > 65.0 {
		return fmt.Sprintf("Challenger RMSE %.1f exceeds absolute cap 65.0", rmse)
	}
	if c := optimizer.ComputeCoherenceScore(params).Score; c < 70 {
		return fmt.Sprintf("coherence score %.0f/100 below required 70", c)
	}
	if reason := optimizer.CheckAutoPromotionGuardrail(params, weight, basalRate, settings.ICR, settings.CF); reason != "" {
		return reason
	}
	return ""
}

func formatCalibrationStatus(promoted bool, champRMSE, chalRMSE float64, reason string) string {
	if promoted {
		return fmt.Sprintf("Promoted Challenger (RMSE %.1f -> %.1f)", champRMSE, chalRMSE)
	}
	if reason == "" {
		return fmt.Sprintf("Kept Champion (RMSE %.1f vs. Challenger %.1f)", champRMSE, chalRMSE)
	}
	return fmt.Sprintf("Kept Champion (RMSE %.1f vs. Challenger %.1f — rejected: %s)", champRMSE, chalRMSE, reason)
}

// RunAutoCalibration tunes the 4 orthogonal personal parameters (ISM, GER, EGP, Ktr)
// on recent CGM data (falling back to the latest historical CGM+meal era when in a sensor gap)
// and computes emergent CF and ICR from the calibrated physiological ODEs.
func RunAutoCalibration(weight float64, force bool) (*CalibrationResponse, error) {
	return RunAutoCalibrationOpts(weight, force, false)
}

// RunAutoCalibrationOpts is RunAutoCalibration with an optional forcePromote that replaces
// the Champion with the fitted Challenger (physiological bounds still enforced).
func RunAutoCalibrationOpts(weight float64, force bool, forcePromote bool) (*CalibrationResponse, error) {
	if weight <= 0 {
		weight = GetEffectiveBodyComposition(getDB(), time.Now().UTC()).EffectiveWeightKg
	}
	calibrationMu.Lock()
	defer calibrationMu.Unlock()

	alreadyCalibrated := HasCalibratedChampion()
	currentChampion := FetchChampionParameters()
	history, windowLabel, isRecent, err := FetchCalibrationHistory(14)
	if err != nil {
		return nil, err
	}
	// Never fit across a pump / insulin / CGM-sensor switch: keep only data
	// recorded since the most recent switch (no-op when none has occurred).
	deviceTL := getDeviceTimeline()
	history = filterHistoryToDeviceEpoch(history, deviceTL, time.Now())

	exclusions, _ := GetExclusionWindows(nil, nil)
	optExclusions := toOptimizerExclusions(exclusions)

	useCaseStudies := false
	var csWindows []optimizer.CalibrationWindow
	if !isRecent {
		winCfg := optimizer.DefaultDynamicWindowConfig()
		winCfg.WeightKg = weight
		winCfg.ModelParams = currentChampion
		if wins, csLabel, csErr := FetchCaseStudyCalibrationWindowsWithConfig(winCfg, optExclusions...); csErr == nil {
			wins = filterWindowsToDeviceEpoch(wins, deviceTL, time.Now())
			if len(wins) >= 6 {
				csWindows = wins
				windowLabel = csLabel
				useCaseStudies = true
			}
		}
	}

	if !force && alreadyCalibrated && !isRecent {
		return &CalibrationResponse{
			Promoted:     false,
			IsCalibrated: true,
			WindowLabel:  windowLabel,
			Ratios:       optimizer.DiscoverEmergentClinicalRatiosWithBasal(weight, GetCurrentBasalRateUHr(), currentChampion),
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
				Ratios:       optimizer.DiscoverEmergentClinicalRatiosWithBasal(weight, GetCurrentBasalRateUHr(), currentChampion),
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

	uSettings := GetUserSettings()
	basalRate := GetCurrentBasalRateUHr()
	isValidFit := func(params []float64, rmse float64) bool {
		return challengerRejectionReasonWithClinical(params, rmse, false, false, weight, basalRate, uSettings) == ""
	}

	autoBasalCfg := optimizer.AutoBasalConfig{
		AdaptiveBasalRateUHr: ComputeRollingAdaptiveBasalUHr(getDB(), basalRate),
		MaxAutoBasalRateUHr:  uSettings.MaxAutoBasalRate,
		TargetBG:             uSettings.TargetBG,
	}
	pumpProfile := getActivePumpProfile()
	if siteTrackingEnabled(pumpProfile) {
		siteEnd := time.Now().Add(24 * time.Hour)
		if useCaseStudies {
			for _, w := range csWindows {
				if len(w.Eval) > 0 {
					if ts, err := parseFlexibleTimestamp(w.Eval[len(w.Eval)-1].Timestamp); err == nil && ts.After(siteEnd) {
						siteEnd = ts
					}
				}
			}
		} else if len(history) > 0 {
			if ts, err := parseFlexibleTimestamp(history[len(history)-1].Timestamp); err == nil && ts.After(siteEnd) {
				siteEnd = ts
			}
		}
		calSiteChanges, _ := GetSiteChangeTimesUpTo(siteEnd)
		autoBasalCfg.SiteChanges = calSiteChanges
		autoBasalCfg.MaxSiteAgeHours = pumpProfile.SiteLifeHours
	}

	var promoted bool
	var newParams []float64
	var champRMSE, chalRMSE float64
	if useCaseStudies {
		promoted, newParams, champRMSE, chalRMSE = optimizer.RunMultiWindowSystemIdPipelineWithConfig(weight, csWindows, currentChampion, medDoses, forcePromote, autoBasalCfg, optExclusions...)
	} else {
		filteredHistory := history
		if len(exclusions) > 0 && len(history) > 0 {
			filteredHistory = make([]mpc.TimeStep, len(history))
			copy(filteredHistory, history)
			for i := range filteredHistory {
				if ts, err := parseFlexibleTimestamp(filteredHistory[i].Timestamp); err == nil {
					if IsTimestampExcluded(ts, exclusions) {
						filteredHistory[i].HasBG = false
					}
				}
			}
		}
		rollingWins := optimizer.BuildRollingCalibrationWindows(filteredHistory, 36, 72, 72)
		if len(rollingWins) >= 6 {
			log.Printf("[SystemID-MAP] Using %d anchored rolling 3h+6h windows from %s (avoids 120h open-loop drift)", len(rollingWins), windowLabel)
			promoted, newParams, champRMSE, chalRMSE = optimizer.RunMultiWindowSystemIdPipelineWithConfig(weight, rollingWins, currentChampion, medDoses, forcePromote, autoBasalCfg, optExclusions...)
		} else {
			promoted, newParams, champRMSE, chalRMSE = optimizer.RunSystemIdPipelineWithConfig(weight, filteredHistory, currentChampion, medDoses, forcePromote, autoBasalCfg)
		}
	}
	bootstrapped := false
	if !alreadyCalibrated && isValidFit(newParams, chalRMSE) && chalRMSE <= champRMSE {
		promoted = true
		bootstrapped = true
	}
	if promoted && alreadyCalibrated && !forcePromote {
		newParams = optimizer.ApplyCommitDamping(currentChampion, newParams, optimizer.CommitDampingAlpha, optimizer.Tier1MetabolicSpecs4D)
	}
	rejection := ""
	if promoted && !bootstrapped {
		rejection = challengerRejectionReasonWithClinical(newParams, chalRMSE, forcePromote, true, weight, basalRate, uSettings)
	} else if promoted && bootstrapped {
		rejection = challengerRejectionReasonWithClinical(newParams, chalRMSE, forcePromote, false, weight, basalRate, uSettings)
	} else if chalRMSE > 0 && champRMSE > 0 {
		rejection = optimizer.PromotionShortfallReason(champRMSE, chalRMSE)
		if chalRMSE >= champRMSE {
			rejection = fmt.Sprintf("Challenger RMSE %.2f did not beat Champion %.2f", chalRMSE, champRMSE)
		}
	} else {
		rejection = "insufficient evaluation data for a Champion/Challenger comparison"
	}
	if promoted && rejection != "" {
		log.Printf("[SystemID] Rejected Challenger (%s): %s (RMSE=%.2f)", windowLabel, rejection, chalRMSE)
		promoted = false
	} else if promoted {
		rejection = ""
	}
	if !alreadyCalibrated && !promoted && isValidFit(currentChampion, champRMSE) {
		log.Printf("[SystemID] Bootstrapping with valid baseline Champion (%s, RMSE=%.2f) after Challenger rejection (%s)", windowLabel, champRMSE, rejection)
		newParams = currentChampion
		chalRMSE = champRMSE
		promoted = true
		bootstrapped = true
		rejection = ""
	}

	activeParams := currentChampion
	if promoted {
		coherence := optimizer.ComputeCoherenceScore(newParams)
		log.Printf("[SystemID] Saving calibrated parameters (%s, bootstrap=%v, coherence=%.0f/100): RMSE %.2f -> %.2f",
			windowLabel, bootstrapped, coherence.Score, champRMSE, chalRMSE)
		_ = SaveChallengerParametersWithTier(newParams, chalRMSE, true, "tier1_metabolic", weight)
		activeParams = newParams
		invalidateOptCache()
	} else {
		_ = SaveChallengerParametersWithTier(newParams, chalRMSE, false, "tier1_metabolic", weight)
	}

	if math.IsNaN(champRMSE) || math.IsInf(champRMSE, 0) {
		champRMSE = 0
	}
	if math.IsNaN(chalRMSE) || math.IsInf(chalRMSE, 0) {
		chalRMSE = 0
	}

	ratios := optimizer.DiscoverEmergentClinicalRatiosWithBasal(weight, GetCurrentBasalRateUHr(), activeParams)
	return &CalibrationResponse{
		Promoted:        promoted,
		IsCalibrated:    HasCalibratedChampion(),
		Tier:            "tier1_metabolic",
		WindowLabel:     windowLabel,
		ChampionRMSE:    champRMSE,
		ChallengerRMSE:  chalRMSE,
		Ratios:          ratios,
		RejectionReason: rejection,
		Status:          formatCalibrationStatus(promoted, champRMSE, chalRMSE, rejection),
	}, nil
}

// ShouldRunTier2Structural decides whether monthly Tier 2 structural calibration
// should execute automatically after the nightly Tier 1 run.
func ShouldRunTier2Structural(now time.Time, postSwitchDataDays float64, hasLastTier2 bool, lastTier2At time.Time, lastTier2WeightKg, currentWeightKg float64) (bool, string) {
	if postSwitchDataDays < 30.0 {
		return false, fmt.Sprintf("only %.1fd of post-switch data (<30d required)", postSwitchDataDays)
	}
	if !hasLastTier2 {
		return true, "no prior tier2_structural promotion recorded"
	}
	daysSince := now.Sub(lastTier2At).Hours() / 24.0
	if daysSince >= 30.0 {
		return true, fmt.Sprintf("%.1fd elapsed since last tier2_structural promotion (>=30d)", daysSince)
	}
	if lastTier2WeightKg > 0 && currentWeightKg > 0 {
		relShift := math.Abs(currentWeightKg-lastTier2WeightKg) / lastTier2WeightKg
		if relShift >= 0.03 {
			return true, fmt.Sprintf("BW_eff shifted %.1f%% since last tier2_structural run (>=3%%)", relShift*100.0)
		}
	}
	return false, fmt.Sprintf("%.1fd since last tier2_structural promotion (<30d, weight shift <3%%)", daysSince)
}

// RunTier2StructuralCalibration executes the monthly 6D structural MAP fit
// (VG centered on anthropometric VGPriorMult, GER, KtrMultiplier, TauCGM co-fit
// with ISM/EGP) with CommitDampingAlpha and full structural pre-commit gating.
func RunTier2StructuralCalibration(weight float64, forcePromote bool) (*CalibrationResponse, error) {
	now := time.Now().UTC()
	bodyComp := GetEffectiveBodyComposition(getDB(), now)
	if weight <= 0 {
		weight = bodyComp.EffectiveWeightKg
	}
	calibrationMu.Lock()
	defer calibrationMu.Unlock()

	alreadyCalibrated := HasCalibratedChampion()
	currentChampion := FetchChampionParameters()
	_, windows, windowLabel, _, err := FetchStructuralCalibrationHistory(45)
	if err != nil {
		return nil, err
	}
	if len(windows) < 6 {
		return &CalibrationResponse{
			Promoted:        false,
			IsCalibrated:    alreadyCalibrated,
			Tier:            "tier2_structural",
			WindowLabel:     windowLabel,
			Ratios:          optimizer.DiscoverEmergentClinicalRatiosWithBasal(weight, GetCurrentBasalRateUHr(), currentChampion),
			RejectionReason: fmt.Sprintf("insufficient clean structural windows (%d < 6)", len(windows)),
			Status:          fmt.Sprintf("Kept Champion (insufficient clean structural windows: %d < 6)", len(windows)),
		}, nil
	}

	var rawMedDoses []MedicationDose
	rawMedDoses, _ = GetRecentMedicationDoses(180 * 24)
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

	exclusions, _ := GetExclusionWindows(nil, nil)
	optExclusions := toOptimizerExclusions(exclusions)
	uSettings := GetUserSettings()
	basalRate := GetCurrentBasalRateUHr()
	autoBasalCfg := optimizer.AutoBasalConfig{
		AdaptiveBasalRateUHr: ComputeRollingAdaptiveBasalUHr(getDB(), basalRate),
		MaxAutoBasalRateUHr:  uSettings.MaxAutoBasalRate,
		TargetBG:             uSettings.TargetBG,
	}
	pumpProfile := getActivePumpProfile()
	if siteTrackingEnabled(pumpProfile) {
		calSiteChanges, _ := GetSiteChangeTimesUpTo(now.Add(24 * time.Hour))
		autoBasalCfg.SiteChanges = calSiteChanges
		autoBasalCfg.MaxSiteAgeHours = pumpProfile.SiteLifeHours
	}

	specs := optimizer.BuildTier2StructuralSpecs(bodyComp.VGPriorMult)
	promoted, newParams, champRMSE, chalRMSE := optimizer.RunTier2StructuralSystemIdPipelineWithConfig(
		weight, windows, currentChampion, medDoses, bodyComp.VGPriorMult, forcePromote, autoBasalCfg, optExclusions...,
	)

	if promoted && alreadyCalibrated && !forcePromote {
		newParams = optimizer.ApplyCommitDamping(currentChampion, newParams, optimizer.CommitDampingAlpha, specs)
	}

	rejection := ""
	if promoted {
		rejection = challengerRejectionReasonWithClinical(newParams, chalRMSE, forcePromote, alreadyCalibrated, weight, basalRate, uSettings)
		if rejection == "" && !forcePromote {
			rejection = optimizer.CheckTier2StructuralPreCommitGate(newParams, weight, basalRate)
		}
	} else if chalRMSE > 0 && champRMSE > 0 {
		rejection = optimizer.PromotionShortfallReason(champRMSE, chalRMSE)
		if chalRMSE >= champRMSE {
			rejection = fmt.Sprintf("Challenger RMSE %.2f did not beat Champion %.2f", chalRMSE, champRMSE)
		}
	} else {
		rejection = "insufficient evaluation data for a Tier 2 Champion/Challenger comparison"
	}

	if promoted && rejection != "" {
		log.Printf("[SystemID-Tier2] Rejected structural Challenger (%s): %s (RMSE=%.2f)", windowLabel, rejection, chalRMSE)
		promoted = false
	} else if promoted {
		rejection = ""
	}

	activeParams := currentChampion
	if promoted {
		coherence := optimizer.ComputeCoherenceScore(newParams)
		log.Printf("[SystemID-Tier2] Saving promoted structural parameters (%s, VGprior=%.3fx, BW=%.1fkg, coherence=%.0f/100): RMSE %.2f -> %.2f",
			windowLabel, bodyComp.VGPriorMult, weight, coherence.Score, champRMSE, chalRMSE)
		_ = SaveChallengerParametersWithTier(newParams, chalRMSE, true, "tier2_structural", weight)
		activeParams = newParams
		invalidateOptCache()
	} else {
		_ = SaveChallengerParametersWithTier(newParams, chalRMSE, false, "tier2_structural", weight)
	}

	if math.IsNaN(champRMSE) || math.IsInf(champRMSE, 0) {
		champRMSE = 0
	}
	if math.IsNaN(chalRMSE) || math.IsInf(chalRMSE, 0) {
		chalRMSE = 0
	}

	return &CalibrationResponse{
		Promoted:        promoted,
		IsCalibrated:    HasCalibratedChampion(),
		Tier:            "tier2_structural",
		WindowLabel:     windowLabel,
		ChampionRMSE:    champRMSE,
		ChallengerRMSE:  chalRMSE,
		Ratios:          optimizer.DiscoverEmergentClinicalRatiosWithBasal(weight, GetCurrentBasalRateUHr(), activeParams),
		RejectionReason: rejection,
		Status:          formatCalibrationStatus(promoted, champRMSE, chalRMSE, rejection),
	}, nil
}

func durationUntilNextLocalHour(now time.Time, hour int) time.Duration {
	next := time.Date(now.Year(), now.Month(), now.Day(), hour, 0, 0, 0, now.Location())
	if !next.After(now) {
		next = next.AddDate(0, 0, 1)
	}
	d := next.Sub(now)
	if d <= 0 {
		return time.Minute
	}
	return d
}

func runAndLogDailyCalibration() {
	log.Println("[SystemID] Triggering daily parameter estimation pipeline...")
	now := time.Now().UTC()
	bodyComp := GetEffectiveBodyComposition(getDB(), now)
	res, err := RunAutoCalibration(bodyComp.EffectiveWeightKg, false)
	if err != nil {
		log.Printf("[SystemID] Calibration skipped/error: %v", err)
		return
	}
	champ := FetchChampionParameters()
	coherence := optimizer.ComputeCoherenceScore(champ)
	log.Printf("[SystemID] Window=%s Calibrated=%v Promoted=%v | CF=%.1f mg/dL/U ICR=1:%.1fg | ISM=%.2fx EGP=%.2fx GER=%.2fx Ktr=%.2fx | Coherence=%.0f/100",
		res.WindowLabel, res.IsCalibrated, res.Promoted,
		res.Ratios.DiscoveredCF, res.Ratios.DiscoveredICR,
		res.Ratios.ISM, res.Ratios.EGP, res.Ratios.GER, res.Ratios.Ktr, coherence.Score)

	// Dual-cadence check: trigger monthly Tier 2 structural calibration when due.
	_, _, _, postSwitchDays, histErr := FetchStructuralCalibrationHistory(45)
	if histErr != nil {
		log.Printf("[SystemID-Tier2] Structural history check skipped: %v", histErr)
		return
	}
	lastT2At, lastT2Weight, hasLastT2 := GetLastTier2PromotionMeta(getDB())
	shouldRun, reason := ShouldRunTier2Structural(now, postSwitchDays, hasLastT2, lastT2At, lastT2Weight, bodyComp.EffectiveWeightKg)
	if !shouldRun {
		log.Printf("[SystemID-Tier2] Skipped: %s", reason)
		return
	}
	log.Printf("[SystemID-Tier2] Triggering monthly structural calibration: %s (VGprior=%.3fx)", reason, bodyComp.VGPriorMult)
	t2Res, t2Err := RunTier2StructuralCalibration(bodyComp.EffectiveWeightKg, false)
	if t2Err != nil {
		log.Printf("[SystemID-Tier2] Calibration error: %v", t2Err)
		return
	}
	log.Printf("[SystemID-Tier2] Window=%s Promoted=%v Status=%s", t2Res.WindowLabel, t2Res.Promoted, t2Res.Status)
}

func StartDailySystemIdPipeline() {
	// Wait 5 seconds before first check to ensure system is up
	time.Sleep(5 * time.Second)

	// Cold-start bootstrap only when no valid champion exists yet.
	if !HasCalibratedChampion() {
		runAndLogDailyCalibration()
	}

	// Anchor nightly Tier 1 runs to local 03:00 (no drift from container startup).
	for {
		sleepFor := durationUntilNextLocalHour(time.Now(), 3)
		log.Printf("[SystemID] Next nightly Tier 1 calibration scheduled in %s", sleepFor.Round(time.Minute))
		time.Sleep(sleepFor)
		runAndLogDailyCalibration()
	}
}

type physiologyAPIResponse struct {
	IsCalibrated          bool                      `json:"is_calibrated"`
	InsulinSensitivity    float64                   `json:"insulin_sensitivity_multiplier"`
	GastricEmptyingRate   float64                   `json:"gastric_emptying_multiplier"`
	EndogenousGlucoseProd float64                   `json:"egp_multiplier"`
	InsulinActionSpeed    float64                   `json:"insulin_action_speed_multiplier"`
	CarbBioavailability   float64                   `json:"carb_bioavailability_multiplier"`
	Km0Multiplier         float64                   `json:"km0_multiplier"`
	KtrMultiplier         float64                   `json:"ktr_multiplier"`
	ADawn                 float64                   `json:"a_dawn"`
	AFotf                 float64                   `json:"a_fotf"`
	DiscoveredCF          float64                   `json:"discovered_cf"`
	DiscoveredICR         float64                   `json:"discovered_icr"`
	PeakActionMin         int                       `json:"peak_action_min"`
	Coherence             optimizer.CoherenceResult `json:"coherence"`
}

func buildPhysiologyResponse() physiologyAPIResponse {
	params := FetchChampionParameters()
	coherence := optimizer.ComputeCoherenceScore(params)
	ratios := optimizer.DiscoverEmergentClinicalRatiosWithBasal(GetPatientWeightKg(), GetCurrentBasalRateUHr(), params)

	ktrMult := 1.0
	if len(params) > 16 && params[16] > 0 {
		ktrMult = params[16]
	}
	aDawn := stubbington.DefaultADawn
	if len(params) > 20 {
		aDawn = stubbington.ClampADawn(params[20])
	}
	aFotf := stubbington.DefaultAFotf
	if len(params) > 21 {
		aFotf = stubbington.ClampAFotf(params[21])
	}

	resp := physiologyAPIResponse{
		IsCalibrated:          HasCalibratedChampion(),
		InsulinSensitivity:    params[0],
		GastricEmptyingRate:   params[1],
		EndogenousGlucoseProd: params[2],
		KtrMultiplier:         ktrMult,
		ADawn:                 aDawn,
		AFotf:                 aFotf,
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

	return resp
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

	resp := buildPhysiologyResponse()
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(resp)
}

func handleResetPhysiology(w http.ResponseWriter, r *http.Request) {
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

	calibrationMu.Lock()
	defer calibrationMu.Unlock()

	if err := ResetChampionToBaseline(); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	invalidateOptCache()

	resp := buildPhysiologyResponse()
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(resp)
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

	var body struct {
		Tier         string `json:"tier"`
		ForcePromote bool   `json:"force_promote"`
	}
	if r.Body != nil {
		_ = json.NewDecoder(r.Body).Decode(&body) // empty/absent body => defaults
	}
	tier := strings.ToLower(strings.TrimSpace(body.Tier))
	if tier == "" {
		tier = "tier1"
	}
	var (
		res *CalibrationResponse
		err error
	)
	switch tier {
	case "tier1", "tier1_metabolic":
		res, err = RunAutoCalibrationOpts(0, true, body.ForcePromote)
	case "tier2", "tier2_structural":
		res, err = RunTier2StructuralCalibration(0, body.ForcePromote)
	default:
		http.Error(w, fmt.Sprintf("invalid tier %q (must be \"tier1\" or \"tier2\")", body.Tier), http.StatusBadRequest)
		return
	}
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
	invalidateOptCache()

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

func buildAPIMux() *http.ServeMux {
	mux := http.NewServeMux()
	mux.HandleFunc("/api/optimize", handleOptimize)
	mux.HandleFunc("/api/pump/profile", handleGetPumpProfile)
	mux.HandleFunc("/api/devices/profile", handleDevicesProfile)
	mux.HandleFunc("/api/devices/history", handleDevicesHistory)
	mux.HandleFunc("/api/push/vapid-public-key", handlePushVAPIDPublicKey)
	mux.HandleFunc("/api/push/subscribe", handlePushSubscribe)
	mux.HandleFunc("/api/push/test", handlePushTest)
	mux.HandleFunc("/api/push/preferences", handlePushPreferences)
	mux.HandleFunc("/api/state/current", handleGetCurrentState)
	mux.HandleFunc("/api/physiology", handleGetPhysiology)
	mux.HandleFunc("/api/physiology/calibrate", handleCalibratePhysiology)
	mux.HandleFunc("/api/physiology/reset", handleResetPhysiology)
	mux.HandleFunc("/api/anthropometrics", handleAnthropometrics)
	mux.HandleFunc("/api/weight", handleWeight)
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
			invalidateOptCache()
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
	mux.HandleFunc("/api/casestudies/quality", handleCaseStudyQuality)
	mux.HandleFunc("/api/sync/status", handleSyncStatus)
	mux.HandleFunc("/api/settings", handleSettings)
	foodStore := foodlib.NewStoreWithProvider(getDB)
	offClient := foodlib.NewOFFClientFromEnv(foodStore)
	usdaClient := foodlib.NewUSDAClientFromEnv(foodStore)
	foodHandler := foodlib.NewHandler(
		foodStore,
		offClient,
		foodlib.NewVLMClientFromEnv(),
	).WithUSDA(usdaClient).WithMealEstimator(foodlib.NewMealEstimatorFromEnv(foodStore, usdaClient, offClient))
	foodHandler.RegisterRoutes(mux)

	mux.HandleFunc("/api/meals", func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet:
			meals, err := GetMeals()
			if err != nil {
				writeJSONError(w, http.StatusInternalServerError, err.Error())
				return
			}
			if meals == nil {
				meals = []Meal{}
			}
			writeJSON(w, http.StatusOK, meals)
		case http.MethodPut, http.MethodPatch:
			var req UpdateMealRequest
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				writeJSONError(w, http.StatusBadRequest, err.Error())
				return
			}
			id := req.ID
			if id <= 0 {
				if parsed, idErr := extractRecordID(r, "/api/meals"); idErr == nil {
					id = parsed
				}
			}
			if id <= 0 {
				writeJSONError(w, http.StatusBadRequest, "id must be a positive integer")
				return
			}
			updateMealAndReplay(w, id, req)
		case http.MethodDelete:
			id := 0
			if r.Body != nil {
				var req struct {
					ID int `json:"id"`
				}
				_ = json.NewDecoder(r.Body).Decode(&req)
				id = req.ID
			}
			if id <= 0 {
				if parsed, idErr := extractRecordID(r, "/api/meals"); idErr == nil {
					id = parsed
				}
			}
			if id <= 0 {
				writeJSONError(w, http.StatusBadRequest, "id must be a positive integer")
				return
			}
			deleteMealAndReplay(w, id)
		default:
			writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		}
	})
	mux.HandleFunc("/api/meals/{id}", handleMealByID)
	mux.HandleFunc("/api/boluses", handleBolusesCollection)
	mux.HandleFunc("/api/boluses/{id}", handleBolusByID)
	mux.HandleFunc("/api/insulin", handleBolusesCollection)
	mux.HandleFunc("/api/insulin/{id}", handleBolusByID)
	mux.HandleFunc("/api/fingersticks", handleFingersticksCollection)
	mux.HandleFunc("/api/fingersticks/{id}", handleFingerstickByID)
	mux.HandleFunc("/api/bg/{id}", handleFingerstickByID)
	mux.HandleFunc("/api/site_changes", handleSiteChangesCollection)
	mux.HandleFunc("/api/site_changes/{id}", handleSiteChangeByID)
	mux.HandleFunc("/api/sensor_changes", handleSensorChangesCollection)
	mux.HandleFunc("/api/sensor_changes/{id}", handleSensorChangeByID)
	mux.HandleFunc("/api/exclusions", handleExclusionsCollection)
	mux.HandleFunc("/api/exclusions/{id}", handleExclusionByID)
	mux.HandleFunc("/api/insights/food-correlations", handleFoodCorrelations)
	mux.HandleFunc("/api/research/enkf-residuals", handleEnKFResiduals)
	mux.HandleFunc("/api/research/counterfactual", handleResearchCounterfactual)
	mux.HandleFunc("/api/research/ml-status", handleResearchMLStatus)

	// Sleep + daily-context telemetry (observational only; design doc §6.2).
	// These routes never trigger EnKF replay, optimizer invalidation, or any
	// clinical state change.
	mux.HandleFunc("/api/sleep/sessions", handleGetSleepSessions)
	mux.HandleFunc("/api/sleep/summary", handleGetSleepSummary)
	mux.HandleFunc("/api/context_tags", handleContextTagsCollection)
	mux.HandleFunc("/api/context_tags/{id}", handleContextTagByID)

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

	// BG range query for logbook prediction overlay (CGM + fingersticks)
	mux.HandleFunc("/api/cgm", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		startStr := r.URL.Query().Get("start")
		durationMin := 360 // default 6 hours
		if d := r.URL.Query().Get("duration"); d != "" {
			if v, err := strconv.Atoi(d); err == nil && v > 0 && v <= 720 {
				durationMin = v
			}
		}
		startTime, err := parseFlexibleTimestamp(startStr)
		if err != nil {
			http.Error(w, "invalid start param", http.StatusBadRequest)
			return
		}
		endTime := startTime.Add(time.Duration(durationMin) * time.Minute)
		startBound := startTime.UTC().Format("2006-01-02 15:04:05")
		endBound := endTime.UTC().Format("2006-01-02 15:04:05")
		rows, err := db.Query(`SELECT timestamp, value_mgdl, COALESCE(source, 'cgm')
			FROM bg_readings
			WHERE datetime(timestamp) >= datetime(?) AND datetime(timestamp) <= datetime(?)
			ORDER BY datetime(timestamp) ASC`, startBound, endBound)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		defer rows.Close()
		type Point struct {
			MinOffset float64 `json:"min"`
			Value     float64 `json:"value"`
			Source    string  `json:"source"`
			Timestamp string  `json:"timestamp"`
		}
		var points []Point
		for rows.Next() {
			var tsStr, source string
			var val float64
			if err := rows.Scan(&tsStr, &val, &source); err == nil {
				ts, parseErr := parseFlexibleTimestamp(tsStr)
				if parseErr != nil {
					continue
				}
				offset := ts.Sub(startTime).Minutes()
				if offset < -0.01 || offset > float64(durationMin)+0.01 {
					continue
				}
				points = append(points, Point{
					MinOffset: math.Round(offset*10.0) / 10.0,
					Value:     val,
					Source:    source,
					Timestamp: ts.UTC().Format(time.RFC3339),
				})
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

		started, progress := optimizer.TryStartAblationStudy()
		if !started {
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
		var completedConfigs map[string]bool
		if fresh {
			ClearAblationResults()
		} else {
			completedConfigs = FetchCompletedAblationConfigs("default")
			// Auto-clear stale legacy UVA/Padova rows so they never mix with Stubbington results.
			if completedConfigs["Stubbington-Padova (New Physics)"] || completedConfigs["Baseline Dalla Man"] {
				log.Printf("[Ablation] Detected legacy UVA/Padova rows; clearing before running Stubbington ablation.")
				ClearAblationResults()
				completedConfigs = nil
			}
		}
		resumingFrom := len(completedConfigs)

		// Launch ablation study in background goroutine (single-flight slot already held).
		go func() {
			defer optimizer.ReleaseAblationStudyLock()
			weight := GetPatientWeightKg() // Configured weight (defaults to 81.87 kg)
			history := FetchExtendedHistoryFromDB(28 * 24)
			productionParams := FetchChampionParameters()
			uSettings := GetUserSettings()
			autoBasalCfg := optimizer.AutoBasalConfig{
				AdaptiveBasalRateUHr: ComputeRollingAdaptiveBasalUHr(getDB(), GetCurrentBasalRateUHr()),
				MaxAutoBasalRateUHr:  uSettings.MaxAutoBasalRate,
				TargetBG:             uSettings.TargetBG,
			}
			pumpProfile := getActivePumpProfile()
			if siteTrackingEnabled(pumpProfile) {
				siteEnd := time.Now().Add(24 * time.Hour)
				if len(history) > 0 {
					if ts, err := parseFlexibleTimestamp(history[len(history)-1].Timestamp); err == nil && ts.After(siteEnd) {
						siteEnd = ts
					}
				}
				ablationSiteChanges, _ := GetSiteChangeTimesUpTo(siteEnd)
				autoBasalCfg.SiteChanges = ablationSiteChanges
				autoBasalCfg.MaxSiteAgeHours = pumpProfile.SiteLifeHours
			}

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

			optimizer.RunAblationStudyWithConfig(weight, history, productionParams, medDoses, autoBasalCfg, completedConfigs, saveFunc, cgegaFunc)

			log.Printf("[Ablation] Study pipeline finished.")
		}()

		if fresh {
			json.NewEncoder(w).Encode(map[string]string{"status": "started_fresh"})
		} else {
			json.NewEncoder(w).Encode(map[string]interface{}{
				"status":        "started",
				"resuming_from": resumingFrom,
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

	return mux
}

func main() {
	time.Local = defaultResidualLocation()
	log.Printf("Active patient timezone: %s", time.Local.String())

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

	// Food Library score backfill: idempotently populate missing physical_form /
	// Nutri-Score / NOVA values with explicit provenance. Never touches official
	// Open Food Facts ('off') or user-edited ('manual') scores.
	backfillFoodScoresOnStartup(foodlib.NewStoreWithProvider(getDB))

	initPush()
	StartPushDispatcher(context.Background())

	go StartAutonomousPredictor()
	go StartDailySystemIdPipeline()

	mux := buildAPIMux()
	handler := enableCORS(mux)

	port := ":8080"
	fmt.Println("BetaDaemon Go API Server starting on port", port)

	StartAutonomousTrainer()

	if err := http.ListenAndServe(port, handler); err != nil {
		log.Fatal(err)
	}
}

func handleSettings(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Access-Control-Allow-Origin", "*")
	w.Header().Set("Access-Control-Allow-Methods", "GET, PUT, POST, OPTIONS")
	w.Header().Set("Access-Control-Allow-Headers", "Content-Type")

	switch r.Method {
	case http.MethodOptions:
		w.WriteHeader(http.StatusOK)
	case http.MethodGet:
		writeJSON(w, http.StatusOK, GetUserSettings())
	case http.MethodPut, http.MethodPost:
		var settings UserSettings
		if err := json.NewDecoder(r.Body).Decode(&settings); err != nil {
			writeJSONError(w, http.StatusBadRequest, "invalid settings payload: "+err.Error())
			return
		}
		if err := validateUserSettings(settings); err != nil {
			writeJSONError(w, http.StatusBadRequest, err.Error())
			return
		}
		if err := SaveUserSettings(settings); err != nil {
			writeJSONError(w, http.StatusInternalServerError, err.Error())
			return
		}
		invalidateOptCache()
		writeJSON(w, http.StatusOK, GetUserSettings())
	default:
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

func validateUserSettings(s UserSettings) error {
	if math.IsNaN(s.ICR) || math.IsInf(s.ICR, 0) || s.ICR < 1 || s.ICR > 100 {
		return fmt.Errorf("icr must be between 1 and 100 g/U")
	}
	if math.IsNaN(s.CF) || math.IsInf(s.CF, 0) || s.CF < 1 || s.CF > 400 {
		return fmt.Errorf("cf must be between 1 and 400 mg/dL/U")
	}
	if math.IsNaN(s.TargetBG) || math.IsInf(s.TargetBG, 0) || s.TargetBG < 70 || s.TargetBG > 180 {
		return fmt.Errorf("target_bg must be between 70 and 180 mg/dL")
	}
	if s.MaxAutoBasalRate != 0 {
		if math.IsNaN(s.MaxAutoBasalRate) || math.IsInf(s.MaxAutoBasalRate, 0) || s.MaxAutoBasalRate < 0.5 || s.MaxAutoBasalRate > 15.0 {
			return fmt.Errorf("max_auto_basal_rate must be between 0.5 and 15.0 U/hr")
		}
	}
	if s.BodyWeightKg != 0 {
		if math.IsNaN(s.BodyWeightKg) || math.IsInf(s.BodyWeightKg, 0) || s.BodyWeightKg < 30.0 || s.BodyWeightKg > 250.0 {
			return fmt.Errorf("body_weight_kg must be between 30 and 250 kg")
		}
	}
	return nil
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
		Timestamp            string  `json:"timestamp"`
		Location             string  `json:"location"`
		Notes                string  `json:"notes"`
		PreviousSiteFailed   bool    `json:"previous_site_failed"`
		FailureLookbackHours float64 `json:"failure_lookback_hours"`
	}

	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	if req.PreviousSiteFailed {
		if math.IsNaN(req.FailureLookbackHours) || math.IsInf(req.FailureLookbackHours, 0) || req.FailureLookbackHours < 0 {
			http.Error(w, "failure_lookback_hours must be >= 0", http.StatusBadRequest)
			return
		}
		if req.FailureLookbackHours == 0 {
			req.FailureLookbackHours = 8.0
		}
	}

	ts := nowUTC()
	if strings.TrimSpace(req.Timestamp) != "" {
		parsed, err := parseFlexibleTimestamp(req.Timestamp)
		if err != nil {
			http.Error(w, "Invalid timestamp: "+err.Error(), http.StatusBadRequest)
			return
		}
		ts = parsed
	}

	err := LogSiteChange(ts, req.Location, req.Notes)
	if err != nil {
		http.Error(w, "Failed to log site change", http.StatusInternalServerError)
		return
	}

	var createdExcl *ExclusionWindow
	if req.PreviousSiteFailed {
		startTS := ts.Add(-time.Duration(req.FailureLookbackHours * float64(time.Hour)))
		exclNotes := strings.TrimSpace(req.Notes)
		if loc := strings.TrimSpace(req.Location); loc != "" {
			if exclNotes != "" {
				exclNotes = fmt.Sprintf("Previous site failed before change to %s: %s", loc, exclNotes)
			} else {
				exclNotes = fmt.Sprintf("Previous site failed before change to %s", loc)
			}
		} else if exclNotes == "" {
			exclNotes = "Previous site failed"
		}
		created, exclErr := CreateExclusionWindow(startTS, ts, "site_leak", exclNotes)
		if exclErr != nil {
			http.Error(w, "Site change logged, but failed to record exclusion window: "+exclErr.Error(), http.StatusInternalServerError)
			return
		}
		createdExcl = created
		invalidateOptCache()
		_, _ = ReplayFromAffectedTimestamp(startTS)
	} else {
		invalidateOptCache()
	}

	resp := map[string]interface{}{"status": "ok"}
	if createdExcl != nil {
		resp["exclusion_window"] = createdExcl
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_ = json.NewEncoder(w).Encode(resp)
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
		Timestamp string `json:"timestamp"`
		Location  string `json:"location"`
		Notes     string `json:"notes"`
	}

	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	ts := time.Now().UTC()
	if strings.TrimSpace(req.Timestamp) != "" {
		parsed, err := parseFlexibleTimestamp(req.Timestamp)
		if err != nil {
			http.Error(w, "Invalid timestamp: "+err.Error(), http.StatusBadRequest)
			return
		}
		ts = parsed
	}

	err := LogSensorChange(ts, req.Location, req.Notes)
	if err != nil {
		http.Error(w, "Failed to log sensor change", http.StatusInternalServerError)
		return
	}
	invalidateOptCache()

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

// evaluatePostHypoForOptimize loads the last 180 min of bg_readings and runs the
// pure mpc.EvaluatePostHypo guard. Returns an inactive guard on any DB problem.
const (
	optISMMinMult              = 0.90
	optISMMaxMult              = 1.15
	clinicalDoseHardCapMult    = 1.25
	clinicalZeroCarbLockBandBG = 10.0
	clinicalZeroCarbCapBandBG  = 30.0
	clinicalZeroCarbSmallCapU  = 1.0
)

// clampOptimizationISM bounds the live EnKF ISM fed into dosing optimization
// to [0.90, 1.15] * BaseISM so transient single-meal swings cannot inflate boluses.
func clampOptimizationISM(physModel solver.Model, enkf *filter.EnKF) (origISM, clampedISM, baseISM float64, clamped bool) {
	if enkf == nil || enkf.BaseISM <= 0 {
		return 0, 0, 0, false
	}
	baseISM = enkf.BaseISM
	minISM := baseISM * optISMMinMult
	maxISM := baseISM * optISMMaxMult
	origISM = enkf.MeanISM()
	clampedISM = origISM
	if origISM < minISM {
		clampedISM = minISM
		clamped = true
	} else if origISM > maxISM {
		clampedISM = maxISM
		clamped = true
	}
	for _, m := range enkf.Models {
		if m == nil {
			continue
		}
		if m.Params.ISM < minISM {
			m.SetOnlineISM(minISM)
		} else if m.Params.ISM > maxISM {
			m.SetOnlineISM(maxISM)
		}
	}
	if clamped {
		if sm, ok := physModel.(*stubbington.StubbingtonModel); ok {
			sm.SetOnlineISM(clampedISM)
		}
	}
	return origISM, clampedISM, baseISM, clamped
}

// snapScheduleDownToStep floors each discrete bolus and extended wave to the
// device's bolus increment so safety scaling never produces undeliverable doses
// or rounds upward past the hard cap.
func snapScheduleDownToStep(sched *mpc.DoseSchedule, step float64) {
	if sched == nil || step <= 0 {
		return
	}
	for i := range sched.Boluses {
		if sched.Boluses[i].Units > 0 {
			sched.Boluses[i].Units = math.Floor((sched.Boluses[i].Units+1e-9)/step) * step
		}
	}
	for i := range sched.ExtendedWaves {
		if sched.ExtendedWaves[i].TotalUnits > 0 {
			sched.ExtendedWaves[i].TotalUnits = math.Floor((sched.ExtendedWaves[i].TotalUnits+1e-9)/step) * step
		}
	}
}

// computeClinicalDoseHardCap returns the IOB-adjusted clinical ICR/CF reference
// ceiling and a hard safety upper bound for MPC recommendations.
func computeClinicalDoseHardCap(carbsG, currentBG, targetBG, icr, cf, iob float64) (ceilingU, hardCapU float64, ok bool) {
	if icr <= 0 || cf <= 0 || math.IsNaN(currentBG) || math.IsInf(currentBG, 0) {
		return 0, 0, false
	}
	if targetBG <= 0 {
		targetBG = 110.0
	}
	ceilingU = math.Max(0, carbsG/icr+math.Max(0, (currentBG-targetBG)/cf)-math.Max(0, iob))
	hardCapU = ceilingU * clinicalDoseHardCapMult
	if carbsG <= 0 {
		if currentBG <= targetBG+clinicalZeroCarbLockBandBG {
			hardCapU = 0.0
		} else if currentBG < targetBG+clinicalZeroCarbCapBandBG {
			hardCapU = math.Min(hardCapU, clinicalZeroCarbSmallCapU)
		}
	}
	return ceilingU, hardCapU, true
}

func evaluatePostHypoForOptimize(now time.Time, currentBG, carbsG float64, _ string, icr float64) mpc.PostHypoGuard {
	inactive := mpc.PostHypoGuard{DoseScale: 1}
	conn := getDB()
	if conn == nil {
		return inactive
	}
	since := now.Add(-time.Duration(mpc.PostHypoWindowMin) * time.Minute).UTC().Format("2006-01-02 15:04:05")
	rows, err := conn.Query(`SELECT timestamp, value_mgdl, COALESCE(NULLIF(source,''), 'cgm')
		FROM bg_readings WHERE value_mgdl > 0 AND datetime(timestamp) >= datetime(?)`, since)
	if err != nil {
		return inactive
	}
	defer rows.Close()
	var readings []mpc.HypoReading
	var lastHypoTime time.Time
	hasCGM := false
	for rows.Next() {
		var ts, src string
		var v float64
		if rows.Scan(&ts, &v, &src) != nil {
			continue
		}
		t, perr := parseFlexibleTimestamp(ts)
		if perr != nil {
			continue
		}
		readings = append(readings, mpc.HypoReading{Time: t, Value: v})
		age := now.Sub(t).Minutes()
		if age >= 0 && age <= mpc.PostHypoWindowMin && v < mpc.PostHypoModerateBG && t.After(lastHypoTime) {
			lastHypoTime = t
		}
		if isCGM(src) && age >= 0 && age <= 20.0 {
			hasCGM = true
		}
	}
	var recentLoggedCarbsG float64
	if !lastHypoTime.IsZero() {
		mealSince := lastHypoTime
		minSince := now.Add(-time.Duration(mpc.PostHypoRecoveryLockoutMin) * time.Minute)
		if mealSince.Before(minSince) {
			mealSince = minSince
		}
		_ = conn.QueryRow(`SELECT COALESCE(SUM(carbs_g), 0) FROM meals WHERE carbs_g > 0 AND datetime(timestamp) >= datetime(?) AND datetime(timestamp) <= datetime(?)`,
			mealSince.UTC().Format("2006-01-02 15:04:05"),
			now.UTC().Format("2006-01-02 15:04:05")).Scan(&recentLoggedCarbsG)
	}
	h := now.In(defaultResidualLocation()).Hour()
	overnight := h >= 22 || h < 6
	return mpc.EvaluatePostHypoWithContext(readings, now, currentBG, carbsG, recentLoggedCarbsG, icr, hasCGM, overnight)
}
