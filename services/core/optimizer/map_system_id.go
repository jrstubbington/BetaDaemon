package optimizer

import (
	"log"
	"math"
	"sort"
	"strings"
	"sync"
	"time"

	"betadaemon/core/model/stubbington"
	"betadaemon/core/mpc"
	"betadaemon/core/solver"
	"betadaemon/pkg/dbschema"
)

// AIEstimateExclusionSteps defines the postprandial horizon (4h = 48 x 5-min steps)
// masked out of physiological calibration and ML training whenever an ai_estimate meal occurs.
const AIEstimateExclusionSteps = 48

func isAIEstimateStep(step mpc.TimeStep) bool {
	return strings.EqualFold(strings.TrimSpace(step.MealSourceConfidence), dbschema.MealSourceAIEstimate)
}

// MAPParamSpec defines the physiological bounds and Gaussian prior for a single
// identifiable patient-specific multiplier in the 4-parameter MAP subspace.
type MAPParamSpec struct {
	Index int     // Index into the 18-element Stubbington tuning vector
	Name  string  // Human-readable name
	Prior float64 // Population prior mean (theta_prior)
	Sigma float64 // Prior standard deviation (sigma)
	Min   float64 // Lower physiological bound
	Max   float64 // Upper physiological bound
}

// MAPParamSpecs defines the 4 orthogonal personal parameters tuned by SystemID:
//   - p[0]  ISM: peripheral insulin sensitivity (muscle + adipose Vmx)
//   - p[1]  GER: gastric emptying rate scaling (Kmax, Kmin, KGri)
//   - p[2]  EGP: hepatic endogenous glucose production scaling
//   - p[16] KtrMultiplier: subcutaneous insulin depot absorption speed
var MAPParamSpecs = [4]MAPParamSpec{
	{Index: 0, Name: "ISM", Prior: 1.0, Sigma: 0.20, Min: 0.15, Max: 3.00},
	{Index: 1, Name: "GER", Prior: 1.0, Sigma: 0.15, Min: 0.50, Max: 2.00},
	{Index: 2, Name: "EGP", Prior: 1.0, Sigma: 0.20, Min: 0.50, Max: 1.80},
	{Index: 16, Name: "KtrMultiplier", Prior: 1.0, Sigma: 0.25, Min: 0.50, Max: 1.80},
}

// MAPParamSpecs5D extends MAPParamSpecs with p[14] (G_symp / SympGain) for joint
// multi-stratum identifiability calibration across stimulant and non-stimulant days.
var MAPParamSpecs5D = []MAPParamSpec{
	MAPParamSpecs[0],
	MAPParamSpecs[1],
	MAPParamSpecs[2],
	MAPParamSpecs[3],
	{Index: 14, Name: "GSymp", Prior: 0.15, Sigma: 0.12, Min: 0.0, Max: 0.50},
}

// MAPParamSpecs6D extends MAPParamSpecs with p[14] (GSymp) and p[18] (GWithdraw)
// for joint multi-stratum calibration of biphasic daytime-boost / evening-withdrawal dynamics.
var MAPParamSpecs6D = []MAPParamSpec{
	MAPParamSpecs[0],
	MAPParamSpecs[1],
	MAPParamSpecs[2],
	MAPParamSpecs[3],
	{Index: 14, Name: "GSymp", Prior: 0.15, Sigma: 0.15, Min: 0.0, Max: 0.60},
	{Index: 18, Name: "GWithdraw", Prior: 0.20, Sigma: 0.20, Min: 0.0, Max: 0.80},
}

// Tier1MetabolicSpecs defines the 2D nightly metabolic MAP subspace (ISM + EGP),
// leaving structural kinetics (GER, KtrMultiplier, VG, TauCGM, IAS) frozen between
// monthly Tier 2 structural updates.
var Tier1MetabolicSpecs = [2]MAPParamSpec{
	MAPParamSpecs[0], // p[0] ISM: Prior 1.0, Sigma 0.20, [0.35, 3.00]
	MAPParamSpecs[2], // p[2] EGP: Prior 1.0, Sigma 0.20, [0.50, 1.80]
}

// Tier1MetabolicSpecs4D extends Tier1MetabolicSpecs with biphasic stimulant gains
// (GSymp, GWithdraw) when multi-stratum stimulant balance is satisfied.
var Tier1MetabolicSpecs4D = []MAPParamSpec{
	MAPParamSpecs[0],
	MAPParamSpecs[2],
	{Index: 14, Name: "GSymp", Prior: 0.15, Sigma: 0.15, Min: 0.0, Max: 0.60},
	{Index: 18, Name: "GWithdraw", Prior: 0.20, Sigma: 0.20, Min: 0.0, Max: 0.80},
}

func buildISMMAPSpec(ismPrior float64) MAPParamSpec {
	if math.IsNaN(ismPrior) || math.IsInf(ismPrior, 0) || ismPrior <= 0 {
		ismPrior = 1.0
	}
	if ismPrior < 0.20 {
		ismPrior = 0.20
	} else if ismPrior > 2.50 {
		ismPrior = 2.50
	}
	sigma := 0.20 * ismPrior
	if sigma < 0.12 {
		sigma = 0.12
	}
	return MAPParamSpec{Index: 0, Name: "ISM", Prior: ismPrior, Sigma: sigma, Min: 0.15, Max: 3.00}
}

// BuildTier1MetabolicSpecsWithISMPrior returns the 2D Tier-1 metabolic MAP
// subspace (ISM, EGP) with ISM centered at ismPrior (clamped [0.20, 2.50]) and
// lower bound 0.15 for severely insulin-resistant cohorts.
func BuildTier1MetabolicSpecsWithISMPrior(ismPrior float64) []MAPParamSpec {
	return []MAPParamSpec{
		buildISMMAPSpec(ismPrior),
		MAPParamSpecs[2], // p[2] EGP: Prior 1.0, Sigma 0.20, [0.50, 1.80]
	}
}

// BuildTier2StructuralSpecs constructs the 6-parameter monthly Tier 2 structural
// MAP subspace (VG centered on vgPriorMult, GER, KtrMultiplier, TauCGM) co-fit
// with metabolic anchor parameters (ISM, EGP) while keeping Km0 (p[15]) frozen.
func BuildTier2StructuralSpecs(vgPriorMult float64) []MAPParamSpec {
	return BuildTier2StructuralSpecsWithISMPrior(vgPriorMult, 1.0)
}

// BuildTier2StructuralSpecsWithISMPrior is BuildTier2StructuralSpecs with the
// ISM anchor centered at ismPrior (clamped [0.20, 2.50], floor 0.15).
func BuildTier2StructuralSpecsWithISMPrior(vgPriorMult, ismPrior float64) []MAPParamSpec {
	if math.IsNaN(vgPriorMult) || math.IsInf(vgPriorMult, 0) || vgPriorMult <= 0 {
		vgPriorMult = 1.0
	}
	return []MAPParamSpec{
		buildISMMAPSpec(ismPrior),
		{Index: 2, Name: "EGP", Prior: 1.0, Sigma: 0.20, Min: 0.50, Max: 1.80},
		{Index: 9, Name: "VG", Prior: vgPriorMult, Sigma: 0.08, Min: 0.80, Max: 1.20},
		{Index: 1, Name: "GER", Prior: 1.0, Sigma: 0.12, Min: 0.70, Max: 1.40},
		{Index: 16, Name: "KtrMultiplier", Prior: 1.0, Sigma: 0.15, Min: 0.70, Max: 1.35},
		{Index: 13, Name: "TauCGM", Prior: 1.0, Sigma: 0.12, Min: 0.70, Max: 1.40},
	}
}

// MAPOptimizeOptions configures the 4D CMA-ES MAP estimator.
type MAPOptimizeOptions struct {
	MaxGenerations int
	PopulationSize int
	Sigma0         float64
	Seed           int64
}

// DefaultMAPOptimizeOptions returns fast, well-regularized settings for 4D MAP search.
func DefaultMAPOptimizeOptions() MAPOptimizeOptions {
	return MAPOptimizeOptions{
		MaxGenerations: 45,
		PopulationSize: 10,
		Sigma0:         0.25,
		Seed:           42,
	}
}

// DefaultStubbingtonParams returns the calibrated 23-element neutral physics vector.
func DefaultStubbingtonParams() []float64 {
	return []float64{
		1.0,                        // 0: ISM
		1.0,                        // 1: GER
		1.0,                        // 2: EGP
		1.0,                        // 3: IAS
		1.0,                        // 4: Carb Bio (unused in AddMeal, retained for vector shape)
		0.0,                        // 5: Fasting EGP Decay
		1.0,                        // 6: Fat Delay
		1.0,                        // 7: Protein Delay
		1.5,                        // 8: Auto-Basal Gain
		1.0,                        // 9: VG Multiplier
		0.002,                      // 10: Glucagon Sensitivity (Kg1)
		0.005,                      // 11: Glucagon Rate Response (Kg2)
		0.0,                        // 12: T1D Paradoxical Glucagon (Kg4)
		1.0,                        // 13: Sensor Lag (TauCGM)
		stubbington.DefaultSympGain,// 14: Sympathetic EGP Gain
		1.0,                        // 15: Km0 (fixed at calibrated physical constant)
		1.0,                        // 16: KtrMultiplier
		1.0,                        // 17: RenalThresholdMultiplier
		0.0,                        // 18: SympWithdrawGain (biphasic evening withdrawal gain)
		0.0,                        // 19: SympNHGUInhib (sympathetic inhibition of glycogen storage)
		stubbington.DefaultADawn,   // 20: ADawn (circadian dawn EGP_glyc amplitude)
		stubbington.DefaultAFotf,   // 21: AFotf (wake-triggered FOTF EGP_glyc amplitude)
		stubbington.DefaultAFotfIR, // 22: AFotfIR (wake-triggered FOTF peripheral IR amplitude)
	}
}

// ExtractMAPParamsWithSpecs extracts active MAP parameters from a full tuning slice
// according to specs. Specs with Min == 0 preserve zero values (e.g. G_symp = 0.0).
func ExtractMAPParamsWithSpecs(full []float64, specs []MAPParamSpec) []float64 {
	active := make([]float64, len(specs))
	for k, spec := range specs {
		val := spec.Prior
		if spec.Index < len(full) {
			raw := full[spec.Index]
			if (spec.Min == 0 && raw >= 0) || (spec.Min > 0 && raw > 0) {
				val = raw
			}
		}
		if val < spec.Min {
			val = spec.Min
		} else if val > spec.Max {
			val = spec.Max
		}
		active[k] = val
	}
	return active
}

// ExtractMAPParams extracts the 4 active MAP parameters from a full tuning slice.
func ExtractMAPParams(full []float64) []float64 {
	return ExtractMAPParamsWithSpecs(full, MAPParamSpecs[:])
}

// ExpandMAPParamsWithSpecs overlays active MAP parameters onto a baseline tuning vector.
func ExpandMAPParamsWithSpecs(base []float64, active []float64, specs []MAPParamSpec) []float64 {
	out := DefaultStubbingtonParams()
	for i := 0; i < len(base) && i < len(out); i++ {
		out[i] = base[i]
	}
	for k, spec := range specs {
		if k < len(active) {
			val := active[k]
			if val < spec.Min {
				val = spec.Min
			} else if val > spec.Max {
				val = spec.Max
			}
			out[spec.Index] = val
		}
	}
	return out
}

// ExpandMAPParams overlays the 4 active MAP parameters onto a frozen baseline vector.
func ExpandMAPParams(base []float64, active4 []float64) []float64 {
	return ExpandMAPParamsWithSpecs(base, active4, MAPParamSpecs[:])
}

// ComputeMAPPenaltyWithSpecs computes the Gaussian MAP regularization penalty anchoring
// personal parameters toward their physiological priors for an arbitrary spec list.
func ComputeMAPPenaltyWithSpecs(active []float64, obsCount int, specs []MAPParamSpec) float64 {
	lambda := 3.0
	if obsCount > 0 {
		lambda = 3.0 / math.Sqrt(float64(obsCount)/36.0)
		if lambda > 3.0 {
			lambda = 3.0
		}
		if lambda < 0.50 {
			lambda = 0.50
		}
	}
	sumSq := 0.0
	for k, spec := range specs {
		if k >= len(active) {
			continue
		}
		z := (active[k] - spec.Prior) / spec.Sigma
		sumSq += z * z
	}
	return lambda * sumSq
}

// ComputeMAPPenalty computes the Gaussian MAP regularization penalty anchoring
// personal parameters toward their physiological priors, using O(1/sqrt(obsCount))
// decay with a >=0.50 floor so sparse fingersticks keep strong prior anchoring
// while dense CGM still prevents non-identifiable ISM/EGP parameter slosh.
func ComputeMAPPenalty(active4 []float64, obsCount int) float64 {
	return ComputeMAPPenaltyWithSpecs(active4, obsCount, MAPParamSpecs[:])
}

func mapBoundsWithSpecs(specs []MAPParamSpec) [][2]float64 {
	bounds := make([][2]float64, len(specs))
	for k, spec := range specs {
		bounds[k] = [2]float64{spec.Min, spec.Max}
	}
	return bounds
}

func mapBounds() [][2]float64 {
	return mapBoundsWithSpecs(MAPParamSpecs[:])
}

func hasObservation(step mpc.TimeStep, useHasBG bool) bool {
	if step.BGError <= 0 {
		return false
	}
	if useHasBG {
		return step.HasBG
	}
	return true
}

// InferAutoBasalFromHistory returns true when observations look like a live CGM feed
// (predominantly non-fingerstick with median observation interval <= 20 min).
func InferAutoBasalFromHistory(history []mpc.TimeStep) bool {
	useHasBG := false
	for _, s := range history {
		if s.HasBG {
			useHasBG = true
			break
		}
	}

	var prevIdx int = -1
	var deltas []int
	cgmCount := 0
	fsCount := 0
	for i, s := range history {
		if !hasObservation(s, useHasBG) {
			continue
		}
		if s.BGSource == "fingerstick" {
			fsCount++
		} else {
			cgmCount++
		}
		if prevIdx >= 0 {
			deltas = append(deltas, (i-prevIdx)*5)
		}
		prevIdx = i
	}
	if len(deltas) == 0 || fsCount >= cgmCount {
		return false
	}
	sort.Ints(deltas)
	medianMin := deltas[len(deltas)/2]
	return medianMin <= 20
}

func advanceMedDoseIndex(startTime time.Time, medicationDoses []MedicationDose) int {
	idx := 0
	for idx < len(medicationDoses) {
		doseTime, err := time.Parse(time.RFC3339, medicationDoses[idx].Timestamp)
		if err != nil || doseTime.Before(startTime) {
			idx++
			continue
		}
		break
	}
	return idx
}

func applyReplayStep(m *stubbington.StubbingtonModel, step mpc.TimeStep, medicationDoses []MedicationDose, medDoseIdx *int, hrGuard ...*stubbington.HRSpikeGuard) {
	if step.BasalRateUHr > 0 {
		m.SetBasalRate(step.BasalRateUHr)
	}
	m.OP5StateOverride = step.OP5BasalState
	m.SetTimeSinceMeal(step.TimeSinceMeal)

	var stepTime time.Time
	if ts, err := time.Parse(time.RFC3339, step.Timestamp); err == nil {
		stepTime = ts
		localTS := ts.Local()
		m.SetWallClockHour(float64(localTS.Hour()) + float64(localTS.Minute())/60.0)
	}
	if !stepTime.IsZero() && medDoseIdx != nil {
		for *medDoseIdx < len(medicationDoses) {
			doseTime, err := time.Parse(time.RFC3339, medicationDoses[*medDoseIdx].Timestamp)
			if err != nil {
				*medDoseIdx++
				continue
			}
			if doseTime.Before(stepTime.Add(5 * time.Minute)) {
				isXR := medicationDoses[*medDoseIdx].Medication == "adderall_xr"
				m.AddStimulantDose(medicationDoses[*medDoseIdx].DoseMg, isXR)
				*medDoseIdx++
			} else {
				break
			}
		}
	}

	var activityLevel float64
	if len(hrGuard) > 0 && hrGuard[0] != nil {
		activityLevel = hrGuard[0].EffectiveActivityLevel(step.StepRate, step.HeartRateBPM, step.RestingHRBPM)
	} else {
		activityLevel = stubbington.EffectiveActivityLevel(step.StepRate, step.HeartRateBPM, step.RestingHRBPM)
	}
	m.SetActivityLevel(activityLevel)
	if step.HasWakeTime {
		m.SetMinutesSinceWake(step.MinutesSinceWake)
	} else {
		m.ClearWakeTime()
	}

	if step.CarbsG > 0 || step.FatG > 0 || step.ProteinG > 0 {
		if step.HasMealFructoseShare {
			m.SetNextMealFructoseShare(step.MealFructoseShare)
		}
		m.AddMealWithViscosity(step.CarbsG, step.SugarsG, step.FatG, step.ProteinG, step.FiberG, step.GlycemicIndex, step.MealViscosity, step.MealMatrixSource)
	}
	if step.CaffeineMg > 0 {
		m.AddCaffeineDose(step.CaffeineMg)
	}
	if step.AlcoholGrams > 0 {
		m.AddAlcoholDose(step.AlcoholGrams)
	}
	if step.ActiveInsulin > 0 {
		m.AddInsulin(step.ActiveInsulin)
	}
}

// integrateReplayStep advances m by 5 minutes (5 × 1 min RK4), delivering any
// active extended-wave bolus (step.ExtendedInsulinUHr) via AddInsulin so
// extended boluses never pollute BasalRateUHr, ComputeBasalDepotPmol, IOB, or MITL.
func integrateReplayStep(m *stubbington.StubbingtonModel, step mpc.TimeStep, scratch *solver.ScratchBuffer, advanceClocks bool) {
	for t := 0.0; t < 5.0; t += 1.0 {
		if step.ExtendedInsulinUHr > 0 {
			m.AddInsulin(step.ExtendedInsulinUHr / 60.0)
		}
		next := solver.IntegrateFast(t, m.GetStateVector(), 1.0, m.EquationsInto, scratch)
		m.SetStateVector(next)
		if advanceClocks {
			m.AdvanceForcingClocks(1.0)
		}
	}
}

// PreseedStimulantPKState replays stimulant doses in [windowStart-48h, windowStart) through
// the sympathetic PK subsystem alone so residual plasma/gut stimulant levels are exact at span start.
func PreseedStimulantPKState(m *stubbington.StubbingtonModel, windowStart time.Time, medicationDoses []MedicationDose) int {
	if m == nil || windowStart.IsZero() || len(medicationDoses) == 0 {
		return advanceMedDoseIndex(windowStart, medicationDoses)
	}
	if !m.Endocrine.EnableSympathetic || (m.Endocrine.SympGain <= 0 && m.Endocrine.SympWithdrawGain <= 0) {
		return advanceMedDoseIndex(windowStart, medicationDoses)
	}

	lookbackStart := windowStart.Add(-48 * time.Hour)
	medIdx := 0
	hasPrior := false
	for medIdx < len(medicationDoses) {
		doseTime, err := time.Parse(time.RFC3339, medicationDoses[medIdx].Timestamp)
		if err != nil || doseTime.Before(lookbackStart) {
			medIdx++
			continue
		}
		break
	}
	for k := medIdx; k < len(medicationDoses); k++ {
		doseTime, err := time.Parse(time.RFC3339, medicationDoses[k].Timestamp)
		if err != nil {
			continue
		}
		if doseTime.Before(windowStart) {
			hasPrior = true
			break
		}
		break
	}
	if !hasPrior {
		return advanceMedDoseIndex(windowStart, medicationDoses)
	}

	pkScratch := solver.NewScratchBuffer(stubbington.NumStates)
	basal := m.BasalRateUHr
	if basal <= 0 {
		basal = 0.75
	}
	pkModel := stubbington.NewStubbingtonModel(m.Params.BW, 110.0, basal, 360.0)
	full := DefaultStubbingtonParams()
	full[14] = m.Endocrine.SympGain
	full[18] = m.Endocrine.SympWithdrawGain
	full[19] = m.Liver.SympNHGUInhib
	pkModel.ApplyTuning(full)

	loc := windowStart.Location()
	for cur := lookbackStart; cur.Before(windowStart); cur = cur.Add(5 * time.Minute) {
		curEnd := cur.Add(5 * time.Minute)
		for medIdx < len(medicationDoses) {
			doseTime, err := time.Parse(time.RFC3339, medicationDoses[medIdx].Timestamp)
			if err != nil {
				medIdx++
				continue
			}
			if !doseTime.Before(curEnd) {
				break
			}
			if !doseTime.Before(cur) {
				isXR := medicationDoses[medIdx].Medication == "adderall_xr"
				pkModel.AddStimulantDose(medicationDoses[medIdx].DoseMg, isXR)
			}
			medIdx++
		}
		localT := cur.In(loc)
		pkModel.SetWallClockHour(float64(localT.Hour()) + float64(localT.Minute())/60.0)
		for t := 0.0; t < 5.0; t += 1.0 {
			next := solver.IntegrateFast(t, pkModel.GetStateVector(), 1.0, pkModel.EquationsInto, pkScratch)
			pkModel.SetStateVector(next)
			pkModel.AdvanceForcingClocks(1.0)
		}
	}

	st := pkModel.GetStateVector()
	m.State[stubbington.StateSympPlasma] = st[stubbington.StateSympPlasma]
	m.State[stubbington.StateSympXRTimer] = st[stubbington.StateSympXRTimer]
	m.State[stubbington.StateSympGutXR] = st[stubbington.StateSympGutXR]
	m.State[stubbington.StateSympGutIR] = st[stubbington.StateSympGutIR]
	m.State[stubbington.StateSympTolerance] = st[stubbington.StateSympTolerance]
	return medIdx
}

// DerivativeLossWeight weights the 15-minute smoothed rate-of-change (dG/dt) MAE penalty
// (mg/dL per mg/dL/min) in the MAP SystemID objective so CMA-ES penalizes over-damped flat-lining.
const DerivativeLossWeight = 35.0

// CVDerivativeLossWeight aligns 3-fold out-of-sample CV promotion scoring with the
// training objective so flat mean-hugging curves cannot win purely on L2 RMSE.
const CVDerivativeLossWeight = DerivativeLossWeight

// Under-amplitude penalty constants penalize predictions whose swing standard deviation
// falls below TargetAmplitudeRatio of actual CGM variability on dynamic windows.
const (
	AmplitudeLossWeight         = 0.40
	TargetAmplitudeRatio        = 0.85
	MinAmplitudePenaltyActualSD = 15.0
)

// Robust loss constants prevent a single extreme outlier point or crash window from
// hijacking MAP System ID calibration while staying exact RMSE-equivalent for normal errors.
const (
	// MAPHuberDelta is the point-level Huber transition threshold (mg/dL).
	// sqrt(2 * meanHuber) equals exact RMSE when all |error| <= MAPHuberDelta,
	// preserving mg/dL scale for DerivativeLossWeight, AmplitudeLossWeight, and MAP priors.
	MAPHuberDelta = 40.0
	// MAPWindowLossSoftCap is the per-window composite loss (mg/dL) above which
	// C1-smooth asinh compression dampens extreme crash/artifact windows.
	MAPWindowLossSoftCap = 80.0
	// MAPWindowLossSoftScale controls the logarithmic compression rate above MAPWindowLossSoftCap.
	MAPWindowLossSoftScale = 25.0
)

// SoftCapWindowLoss applies a C1-smooth asinh cap above cap with transition width scale.
// Values at or below cap are returned unchanged (value and slope == 1 at windowLoss == cap).
func SoftCapWindowLoss(windowLoss, cap, scale float64) float64 {
	if windowLoss <= cap || cap <= 0 || scale <= 0 {
		return windowLoss
	}
	return cap + scale*math.Asinh((windowLoss-cap)/scale)
}

// ComputeAmplitudeUnderPenalty returns a positive mg/dL penalty when std(preds)/std(actuals)
// drops below TargetAmplitudeRatio on dynamic observed segments (obs >= 6, std(actuals) >= 15).
func ComputeAmplitudeUnderPenalty(preds, actuals []float64) float64 {
	n := len(preds)
	if len(actuals) < n {
		n = len(actuals)
	}
	var sumP, sumA float64
	var obs int
	for k := 0; k < n; k++ {
		if actuals[k] <= 0 || math.IsNaN(preds[k]) || math.IsInf(preds[k], 0) {
			continue
		}
		sumP += preds[k]
		sumA += actuals[k]
		obs++
	}
	if obs < 6 {
		return 0
	}
	meanP := sumP / float64(obs)
	meanA := sumA / float64(obs)
	var varP, varA float64
	for k := 0; k < n; k++ {
		if actuals[k] <= 0 || math.IsNaN(preds[k]) || math.IsInf(preds[k], 0) {
			continue
		}
		dp := preds[k] - meanP
		da := actuals[k] - meanA
		varP += dp * dp
		varA += da * da
	}
	stdA := math.Sqrt(varA / float64(obs))
	if stdA < MinAmplitudePenaltyActualSD {
		return 0
	}
	stdP := math.Sqrt(varP / float64(obs))
	ampRatio := stdP / stdA
	if ampRatio >= TargetAmplitudeRatio {
		return 0
	}
	return AmplitudeLossWeight * (TargetAmplitudeRatio - ampRatio) * stdA
}

// ComputeDerivativeMAE15m computes the mean absolute error of the 15-minute (3 x 5-min steps)
// smoothed glucose rate of change |dG/dt_pred - dG/dt_actual| (mg/dL/min) over valid observed pairs.
func ComputeDerivativeMAE15m(preds, actuals []float64) (mae float64, pairs int) {
	n := len(preds)
	if len(actuals) < n {
		n = len(actuals)
	}
	if n <= 3 {
		return 0, 0
	}
	var sumAE float64
	for k := 3; k < n; k++ {
		if actuals[k] <= 0 || actuals[k-3] <= 0 {
			continue
		}
		rPred := (preds[k] - preds[k-3]) / 15.0
		rAct := (actuals[k] - actuals[k-3]) / 15.0
		sumAE += math.Abs(rPred - rAct)
		pairs++
	}
	if pairs == 0 {
		return 0, 0
	}
	return sumAE / float64(pairs), pairs
}

const (
	// DexcomSensorFloorMgDl is the lower Dexcom CGM saturation boundary (LOW).
	DexcomSensorFloorMgDl = 40.0
	// DexcomSensorCeilingMgDl is the upper Dexcom CGM saturation boundary (HIGH).
	DexcomSensorCeilingMgDl = 400.0
	// DexcomSensorMaxDisplay is the sentinel value stored for pegged HIGH readings.
	DexcomSensorMaxDisplay = 401.0
)

// CensorDexcomPred projects a model prediction into Dexcom's [40, 400]
// one-sided observable boundary: diff == 0 when (obs >= 400 && pred >= 400)
// or (obs <= 40 && pred <= 40), while preserving full error when pred
// crosses inside (40, 400).
func CensorDexcomPred(pred, obs float64) float64 {
	if obs >= DexcomSensorCeilingMgDl && pred >= DexcomSensorCeilingMgDl {
		return obs
	}
	if obs <= DexcomSensorFloorMgDl && pred <= DexcomSensorFloorMgDl {
		return obs
	}
	return pred
}

// ComputeMAPObjectiveLoss computes the robust composite data loss
// sqrt(2 * meanHuber) + derivWeight * rateMAE15m + ampPen over observed points
// (actuals[k] > 0), while returning raw L2 rmse for reporting and historical comparison.
func ComputeMAPObjectiveLoss(preds, actuals []float64, derivWeight float64) (totalLoss, rmse, rateMAE float64, obsCount int) {
	n := len(preds)
	if len(actuals) < n {
		n = len(actuals)
	}
	var sumSE, sumHuber float64
	hasClipped := false
	for k := 0; k < n; k++ {
		if actuals[k] <= 0 {
			continue
		}
		if actuals[k] >= DexcomSensorCeilingMgDl || actuals[k] <= DexcomSensorFloorMgDl {
			hasClipped = true
		}
		scoredPred := CensorDexcomPred(preds[k], actuals[k])
		diff := scoredPred - actuals[k]
		if math.IsNaN(diff) || math.IsInf(diff, 0) {
			return math.MaxFloat64, math.MaxFloat64, 0, 0
		}
		sumSE += diff * diff
		sumHuber += huberLoss(scoredPred, actuals[k], MAPHuberDelta)
		obsCount++
	}
	if obsCount == 0 {
		return math.MaxFloat64, math.MaxFloat64, 0, 0
	}
	rmse = math.Sqrt(sumSE / float64(obsCount))
	huberRMSE := math.Sqrt(2.0 * sumHuber / float64(obsCount))
	var ampPen float64
	if derivWeight > 0 {
		derivPreds := preds[:n]
		if hasClipped {
			derivPreds = make([]float64, n)
			for k := 0; k < n; k++ {
				if actuals[k] > 0 {
					derivPreds[k] = CensorDexcomPred(preds[k], actuals[k])
				} else {
					derivPreds[k] = preds[k]
				}
			}
		}
		var pairs int
		rateMAE, pairs = ComputeDerivativeMAE15m(derivPreds, actuals[:n])
		if pairs > 0 {
			ampPen = ComputeAmplitudeUnderPenalty(derivPreds, actuals[:n])
		}
	}
	return huberRMSE + derivWeight*rateMAE + ampPen, rmse, rateMAE, obsCount
}

// AutoBasalConfig carries Omnipod 5 SmartAdjust and infusion-site age settings
// for MAP System ID replay. Zero fields fall back to StubbingtonModel defaults
// (BasalRateUHr, 6.0 U/hr, 110 mg/dL; empty SiteChanges leaves SiteAgeHours = 0).
type AutoBasalConfig struct {
	AdaptiveBasalRateUHr float64
	MaxAutoBasalRateUHr  float64
	TargetBG             float64
	SiteChanges          []time.Time
	MaxSiteAgeHours      float64
}

const defaultMaxTrackedSiteAgeHours = 168.0

// siteAgeHoursAt mirrors evaluation.go's ageHoursAt semantics: returns 0.0 when
// t is zero, changes is empty, no change occurred at or before t, or the latest
// change is older than 14 days. Caps age at maxHours (default 168h when <= 0).
func siteAgeHoursAt(changes []time.Time, t time.Time, maxHours float64) float64 {
	if t.IsZero() || len(changes) == 0 {
		return 0.0
	}
	if maxHours <= 0 {
		maxHours = defaultMaxTrackedSiteAgeHours
	}
	for i := len(changes) - 1; i >= 0; i-- {
		if !changes[i].After(t) {
			hrs := t.Sub(changes[i]).Hours()
			if hrs > 14.0*24.0 {
				return 0.0
			}
			if hrs > maxHours {
				return maxHours
			}
			return hrs
		}
	}
	return 0.0
}

func applySiteAgeAtTimestamp(m *stubbington.StubbingtonModel, ts string, cfg AutoBasalConfig) {
	if m == nil || len(cfg.SiteChanges) == 0 || ts == "" {
		return
	}
	parsed, err := time.Parse(time.RFC3339, ts)
	if err != nil {
		return
	}
	m.SiteAgeHours = siteAgeHoursAt(cfg.SiteChanges, parsed, cfg.MaxSiteAgeHours)
}

func applyAutoBasalConfig(m *stubbington.StubbingtonModel, cfg AutoBasalConfig) {
	if m == nil {
		return
	}
	m.SetAutoBasalConfig(cfg.AdaptiveBasalRateUHr, cfg.MaxAutoBasalRateUHr, cfg.TargetBG)
}

func evaluateStubbingtonSpanMetrics(weight float64, fullParams []float64, history []mpc.TimeStep, medicationDoses []MedicationDose, autoBasal bool, preseedPK bool, trackDeriv bool, outResiduals *[]float64) (sumSE float64, obsCount int, sumRateAE float64, ratePairs int) {
	return evaluateStubbingtonSpanMetricsWithConfig(weight, fullParams, history, medicationDoses, autoBasal, preseedPK, trackDeriv, outResiduals, 0, AutoBasalConfig{})
}

func evaluateStubbingtonSpanMetricsWithFatBrake(weight float64, fullParams []float64, history []mpc.TimeStep, medicationDoses []MedicationDose, autoBasal bool, preseedPK bool, trackDeriv bool, outResiduals *[]float64, fatBrakeScale float64) (sumSE float64, obsCount int, sumRateAE float64, ratePairs int) {
	return evaluateStubbingtonSpanMetricsWithConfig(weight, fullParams, history, medicationDoses, autoBasal, preseedPK, trackDeriv, outResiduals, fatBrakeScale, AutoBasalConfig{})
}

func evaluateStubbingtonSpanMetricsWithConfig(weight float64, fullParams []float64, history []mpc.TimeStep, medicationDoses []MedicationDose, autoBasal bool, preseedPK bool, trackDeriv bool, outResiduals *[]float64, fatBrakeScale float64, autoBasalCfg AutoBasalConfig) (sumSE float64, obsCount int, sumRateAE float64, ratePairs int) {
	sumSE, _, obsCount, sumRateAE, ratePairs = evaluateStubbingtonSpanMetricsRobust(weight, fullParams, history, medicationDoses, autoBasal, preseedPK, trackDeriv, outResiduals, fatBrakeScale, autoBasalCfg)
	return sumSE, obsCount, sumRateAE, ratePairs
}

func evaluateStubbingtonSpanMetricsRobust(weight float64, fullParams []float64, history []mpc.TimeStep, medicationDoses []MedicationDose, autoBasal bool, preseedPK bool, trackDeriv bool, outResiduals *[]float64, fatBrakeScale float64, autoBasalCfg AutoBasalConfig) (sumSE, sumHuber float64, obsCount int, sumRateAE float64, ratePairs int) {
	if len(history) < 2 {
		return 0, 0, 0, 0, 0
	}

	useHasBG := false
	for _, step := range history {
		if step.HasBG {
			useHasBG = true
			break
		}
	}

	startIdx := -1
	for i, step := range history {
		if hasObservation(step, useHasBG) {
			startIdx = i
			break
		}
	}
	if startIdx < 0 || startIdx >= len(history)-1 {
		return 0, 0, 0, 0, 0
	}

	basalRate := history[startIdx].BasalRateUHr
	if basalRate <= 0 {
		basalRate = 0.75
	}
	m := stubbington.NewStubbingtonModel(weight, 110.0, basalRate, history[startIdx].TimeSinceMeal)
	m.ApplyTuning(fullParams)
	if fatBrakeScale > 0 {
		m.Gut.FatBrakeScale = fatBrakeScale
	}
	m.EnableAutoBasal = autoBasal
	applyAutoBasalConfig(m, autoBasalCfg)
	applySiteAgeAtTimestamp(m, history[startIdx].Timestamp, autoBasalCfg)

	scratch := solver.NewScratchBuffer(stubbington.NumStates)
	medDoseIdx := 0
	if startTime, err := time.Parse(time.RFC3339, history[startIdx].Timestamp); err == nil {
		if preseedPK {
			medDoseIdx = PreseedStimulantPKState(m, startTime, medicationDoses)
		} else {
			medDoseIdx = advanceMedDoseIndex(startTime, medicationDoses)
		}
	}
	m.InjectBG(history[startIdx].BGError)

	stepsSinceAnchor := 0
	var segPreds, segActs []float64
	if trackDeriv {
		segPreds = make([]float64, 0, 72)
		segActs = make([]float64, 0, 72)
	}
	flushDerivSegment := func() {
		if !trackDeriv || len(segPreds) <= 3 {
			segPreds = segPreds[:0]
			segActs = segActs[:0]
			return
		}
		mae, pairs := ComputeDerivativeMAE15m(segPreds, segActs)
		if pairs > 0 {
			sumRateAE += mae * float64(pairs)
			ratePairs += pairs
		}
		segPreds = segPreds[:0]
		segActs = segActs[:0]
	}

	aiEstimateMaskSteps := 0
	for i := 0; i < startIdx; i++ {
		if isAIEstimateStep(history[i]) {
			aiEstimateMaskSteps = AIEstimateExclusionSteps
		}
		if aiEstimateMaskSteps > 0 {
			aiEstimateMaskSteps--
		}
	}

	var hrGuard stubbington.HRSpikeGuard
	for i := startIdx; i < len(history); i++ {
		step := history[i]
		if isAIEstimateStep(step) {
			aiEstimateMaskSteps = AIEstimateExclusionSteps
		}
		applyReplayStep(m, step, medicationDoses, &medDoseIdx, &hrGuard)
		applySiteAgeAtTimestamp(m, step.Timestamp, autoBasalCfg)

		if i > startIdx {
			if hasObservation(step, useHasBG) {
				if m.ActiveAlcoholLoadGrams() > stubbington.AlcoholActiveThresholdG || aiEstimateMaskSteps > 0 {
					if trackDeriv {
						segPreds = append(segPreds, 0)
						segActs = append(segActs, 0)
					}
				} else {
					var pred float64
					if step.BGSource == "fingerstick" {
						pred = m.GetPlasmaBG()
					} else {
						pred = m.GetBG()
					}
					scoredPred := pred
					if step.BGSource != "fingerstick" {
						scoredPred = CensorDexcomPred(pred, step.BGError)
					}
					diff := scoredPred - step.BGError
					if outResiduals != nil {
						*outResiduals = append(*outResiduals, diff)
					}
					sumSE += diff * diff
					sumHuber += huberLoss(scoredPred, step.BGError, MAPHuberDelta)
					obsCount++
					if trackDeriv {
						segPreds = append(segPreds, scoredPred)
						segActs = append(segActs, step.BGError)
					}

					elapsedMin := stepsSinceAnchor * 5
					if elapsedMin >= 360 || (step.BGSource == "fingerstick" && elapsedMin >= 120) {
						flushDerivSegment()
						if step.BGSource != "fingerstick" && step.BGError >= DexcomSensorCeilingMgDl {
							target := math.Max(step.BGError, DexcomSensorMaxDisplay)
							if m.GetBG() < target {
								m.InjectBGWithRate(target, 0.0)
							}
						} else if step.BGSource != "fingerstick" && step.BGError <= DexcomSensorFloorMgDl {
							if m.GetBG() > DexcomSensorFloorMgDl {
								m.InjectBGWithRate(DexcomSensorFloorMgDl, 0.0)
							}
						} else {
							m.InjectBG(step.BGError)
						}
						stepsSinceAnchor = 0
					}
				}
			} else if trackDeriv {
				segPreds = append(segPreds, 0)
				segActs = append(segActs, 0)
			}
		}

		integrateReplayStep(m, step, scratch, true)
		stepsSinceAnchor++
		if aiEstimateMaskSteps > 0 {
			aiEstimateMaskSteps--
		}
	}
	flushDerivSegment()

	return sumSE, sumHuber, obsCount, sumRateAE, ratePairs
}

func evaluateStubbingtonSpanSE(weight float64, fullParams []float64, history []mpc.TimeStep, medicationDoses []MedicationDose, autoBasal bool, preseedPK bool, outResiduals *[]float64) (float64, int) {
	sumSE, obsCount, _, _ := evaluateStubbingtonSpanMetrics(weight, fullParams, history, medicationDoses, autoBasal, preseedPK, false, outResiduals)
	return sumSE, obsCount
}

// EvaluateStubbingtonReplayLoss evaluates robust composite open-loop replay loss
// sqrt(2 * meanHuber) + derivWeight * rateMAE15m.
func EvaluateStubbingtonReplayLoss(weight float64, fullParams []float64, history []mpc.TimeStep, medicationDoses []MedicationDose, autoBasal bool, derivWeight float64) (float64, int) {
	_, sumHuber, obsCount, sumRateAE, ratePairs := evaluateStubbingtonSpanMetricsRobust(weight, fullParams, history, medicationDoses, autoBasal, true, derivWeight > 0, nil, 0, AutoBasalConfig{})
	if obsCount == 0 {
		return math.MaxFloat64, 0
	}
	huberRMSE := math.Sqrt(2.0 * sumHuber / float64(obsCount))
	if derivWeight > 0 && ratePairs > 0 {
		return huberRMSE + derivWeight*(sumRateAE/float64(ratePairs)), obsCount
	}
	return huberRMSE, obsCount
}

// EvaluateStubbingtonSpansLoss evaluates robust composite open-loop replay loss across spans
// using point-level Huber loss and per-span soft-capped window aggregation.
func EvaluateStubbingtonSpansLoss(weight float64, fullParams []float64, spans [][]mpc.TimeStep, medicationDoses []MedicationDose, autoBasal bool, derivWeight float64) (float64, int) {
	var sumCappedLoss float64
	totalObs, validSpans := 0, 0
	for _, span := range spans {
		_, sumHuber, obs, sumRateAE, pairs := evaluateStubbingtonSpanMetricsRobust(weight, fullParams, span, medicationDoses, autoBasal, true, derivWeight > 0, nil, 0, AutoBasalConfig{})
		if obs > 0 {
			spanHuberRMSE := math.Sqrt(2.0 * sumHuber / float64(obs))
			spanLoss := spanHuberRMSE
			if derivWeight > 0 && pairs > 0 {
				spanLoss += derivWeight * (sumRateAE / float64(pairs))
			}
			sumCappedLoss += SoftCapWindowLoss(spanLoss, MAPWindowLossSoftCap, MAPWindowLossSoftScale)
			validSpans++
			totalObs += obs
		}
	}
	if totalObs == 0 || validSpans == 0 {
		return math.MaxFloat64, 0
	}
	return sumCappedLoss / float64(validSpans), totalObs
}

// EvaluateStubbingtonReplayRMSE evaluates open-loop physiological replay RMSE across
// sparse fingerstick or dense CGM observations using the appropriate observation function
// (plasma BG for fingerstick, interstitial sensor BG for CGM).
func EvaluateStubbingtonReplayRMSE(weight float64, fullParams []float64, history []mpc.TimeStep, medicationDoses []MedicationDose, autoBasal bool) (float64, int) {
	sumSE, obsCount := evaluateStubbingtonSpanSE(weight, fullParams, history, medicationDoses, autoBasal, true, nil)
	if obsCount == 0 {
		return math.MaxFloat64, 0
	}
	return math.Sqrt(sumSE / float64(obsCount)), obsCount
}

// EvaluateStubbingtonSpansRMSE evaluates pooled open-loop physiological replay RMSE across
// multiple non-contiguous contiguous-within-span timelines, resetting metabolic states between
// spans and pre-seeding 48h prior stimulant PK state at the start of each span.
func EvaluateStubbingtonSpansRMSE(weight float64, fullParams []float64, spans [][]mpc.TimeStep, medicationDoses []MedicationDose, autoBasal bool) (float64, int) {
	var totalSE float64
	totalObs := 0
	for _, span := range spans {
		sumSE, obs := evaluateStubbingtonSpanSE(weight, fullParams, span, medicationDoses, autoBasal, true, nil)
		if obs > 0 {
			totalSE += sumSE
			totalObs += obs
		}
	}
	if totalObs == 0 {
		return math.MaxFloat64, 0
	}
	return math.Sqrt(totalSE / float64(totalObs)), totalObs
}

// EvaluateStubbingtonSpansResiduals collects the signed point residuals (pred - actual) across
// all spans in deterministic order for Gauss-Newton Jacobian / Fisher Information estimation.
func EvaluateStubbingtonSpansResiduals(weight float64, fullParams []float64, spans [][]mpc.TimeStep, medicationDoses []MedicationDose, autoBasal bool) []float64 {
	var residuals []float64
	for _, span := range spans {
		evaluateStubbingtonSpanSE(weight, fullParams, span, medicationDoses, autoBasal, true, &residuals)
	}
	return residuals
}

// CalibrationWindow pairs a pre-event physiological burn-in context with an open-loop evaluation slice.
type CalibrationWindow struct {
	Context []mpc.TimeStep
	Eval    []mpc.TimeStep
}

// EvaluateStubbingtonWindowsRMSE evaluates open-loop physiological prediction RMSE across
// multiple curated context+eval windows (such as pinned Case Studies) using pure ODE physics.
func EvaluateStubbingtonWindowsRMSE(weight float64, fullParams []float64, windows []CalibrationWindow, medicationDoses []MedicationDose, autoBasal bool) (float64, int) {
	return EvaluateStubbingtonWindowsRMSEWithExclusions(weight, fullParams, windows, medicationDoses, autoBasal, nil)
}

// EvaluateStubbingtonWindowsRMSEWithExclusions evaluates open-loop physiological prediction RMSE
// across multiple curated context+eval windows while skipping any eval observation overlapping exclusions.
func EvaluateStubbingtonWindowsRMSEWithExclusions(weight float64, fullParams []float64, windows []CalibrationWindow, medicationDoses []MedicationDose, autoBasal bool, exclusions []ExclusionInterval) (float64, int) {
	_, rmse, _, obsCount := EvaluateStubbingtonWindowsLossWithExclusions(weight, fullParams, windows, medicationDoses, autoBasal, exclusions, 0.0)
	return rmse, obsCount
}

// EvaluateStubbingtonWindowsLossWithExclusions evaluates open-loop physiological prediction RMSE
// plus derivWeight * 15-minute smoothed dG/dt MAE across curated context+eval windows.
func EvaluateStubbingtonWindowsLossWithExclusions(weight float64, fullParams []float64, windows []CalibrationWindow, medicationDoses []MedicationDose, autoBasal bool, exclusions []ExclusionInterval, derivWeight float64) (loss, rmse, rateMAE float64, obsCount int) {
	return evaluateStubbingtonWindowsLossWithFatBrake(weight, fullParams, windows, medicationDoses, autoBasal, exclusions, derivWeight, 0)
}

func evaluateStubbingtonWindowsLossWithFatBrake(weight float64, fullParams []float64, windows []CalibrationWindow, medicationDoses []MedicationDose, autoBasal bool, exclusions []ExclusionInterval, derivWeight float64, fatBrakeScale float64) (loss, rmse, rateMAE float64, obsCount int) {
	return evaluateStubbingtonWindowsLossWithConfig(weight, fullParams, windows, medicationDoses, autoBasal, exclusions, derivWeight, fatBrakeScale, AutoBasalConfig{})
}

func evaluateStubbingtonWindowsLossWithConfig(weight float64, fullParams []float64, windows []CalibrationWindow, medicationDoses []MedicationDose, autoBasal bool, exclusions []ExclusionInterval, derivWeight float64, fatBrakeScale float64, autoBasalCfg AutoBasalConfig) (loss, rmse, rateMAE float64, obsCount int) {
	if len(windows) == 0 {
		return math.MaxFloat64, math.MaxFloat64, 0, 0
	}

	scratch := solver.NewScratchBuffer(stubbington.NumStates)
	var sumSE, sumRateAE, sumCappedWindowLoss float64
	totalRatePairs := 0
	validWindows := 0

	for _, win := range windows {
		if len(win.Context) == 0 || len(win.Eval) == 0 {
			continue
		}

		useHasBG := detectUseHasBG(win.Context) || detectUseHasBG(win.Eval)

		startingBG := 0.0
		startIdx := 0
		for i, step := range win.Context {
			if hasObservation(step, useHasBG) {
				startingBG = step.BGError
				startIdx = i
				break
			}
		}
		if startingBG <= 0 {
			continue
		}

		basalRate := win.Context[startIdx].BasalRateUHr
		if basalRate <= 0 {
			basalRate = 0.75
		}
		m := stubbington.NewStubbingtonModel(weight, 110.0, basalRate, win.Context[startIdx].TimeSinceMeal)
		m.ApplyTuning(fullParams)
		if fatBrakeScale > 0 {
			m.Gut.FatBrakeScale = fatBrakeScale
		}
		m.EnableAutoBasal = autoBasal
		applyAutoBasalConfig(m, autoBasalCfg)
		applySiteAgeAtTimestamp(m, win.Context[startIdx].Timestamp, autoBasalCfg)
		m.InjectBG(startingBG)

		medDoseIdx := 0
		if startTime, err := time.Parse(time.RFC3339, win.Context[startIdx].Timestamp); err == nil {
			medDoseIdx = PreseedStimulantPKState(m, startTime, medicationDoses)
		}

		var recentContextBGs []float64
		var hrGuard stubbington.HRSpikeGuard
		for i := startIdx; i < len(win.Context); i++ {
			step := win.Context[i]
			applyReplayStep(m, step, medicationDoses, &medDoseIdx, &hrGuard)
			applySiteAgeAtTimestamp(m, step.Timestamp, autoBasalCfg)
			if hasObservation(step, useHasBG) {
				recentContextBGs = append(recentContextBGs, step.BGError)
				if len(recentContextBGs) > 3 {
					recentContextBGs = recentContextBGs[1:]
				}
			}
			integrateReplayStep(m, step, scratch, true)
		}

		// Anchor at context->eval boundary with one-sided Dexcom boundary handling
		// (avoid dragging a higher warmup state down to 401 or a lower state up to 40)
		// and sensor-lag rate deconvolution inside (40, 400).
		if len(recentContextBGs) > 0 {
			latestBG := recentContextBGs[len(recentContextBGs)-1]
			if latestBG >= DexcomSensorCeilingMgDl {
				target := math.Max(latestBG, DexcomSensorMaxDisplay)
				if m.GetBG() < target {
					m.InjectBGWithRate(target, 0.0)
				}
			} else if latestBG <= DexcomSensorFloorMgDl {
				if m.GetBG() > DexcomSensorFloorMgDl {
					m.InjectBGWithRate(DexcomSensorFloorMgDl, 0.0)
				}
			} else {
				rate := 0.0
				if len(recentContextBGs) == 3 {
					rate = (recentContextBGs[2] - recentContextBGs[0]) / 10.0
				} else if len(recentContextBGs) == 2 {
					rate = (recentContextBGs[1] - recentContextBGs[0]) / 5.0
				}
				m.InjectBGWithRate(latestBG, rate)
			}
		}
		m.AutoBasalUpsideCapMult = stubbington.DefaultRolloutAutoBasalCapMult

		var preds, acts []float64
		if derivWeight > 0 {
			preds = make([]float64, len(win.Eval))
			acts = make([]float64, len(win.Eval))
		}
		var wSumSE, wSumHuber float64
		wObs := 0
		for i, step := range win.Eval {
			applyReplayStep(m, step, medicationDoses, &medDoseIdx, &hrGuard)
			applySiteAgeAtTimestamp(m, step.Timestamp, autoBasalCfg)
			integrateReplayStep(m, step, scratch, true)
			pred := m.GetBG()
			if derivWeight > 0 {
				preds[i] = pred
			}
			if !hasObservation(step, useHasBG) {
				continue
			}
			if m.ActiveAlcoholLoadGrams() > stubbington.AlcoholActiveThresholdG {
				continue
			}
			if len(exclusions) > 0 {
				if ts, ok := parseStepTimestamp(step.Timestamp); ok && stepOverlapsExclusions(ts, exclusions) {
					continue
				}
			}
			scoredPred := CensorDexcomPred(pred, step.BGError)
			if derivWeight > 0 {
				preds[i] = scoredPred
				acts[i] = step.BGError
			}
			diff := scoredPred - step.BGError
			wSumSE += diff * diff
			wSumHuber += huberLoss(scoredPred, step.BGError, MAPHuberDelta)
			wObs++
		}
		if wObs == 0 {
			continue
		}
		sumSE += wSumSE
		obsCount += wObs
		wHuberRMSE := math.Sqrt(2.0 * wSumHuber / float64(wObs))
		var wRateMAE, wAmpPen float64
		if derivWeight > 0 {
			var wPairs int
			wRateMAE, wPairs = ComputeDerivativeMAE15m(preds, acts)
			if wPairs > 0 {
				wAmpPen = ComputeAmplitudeUnderPenalty(preds, acts)
				sumRateAE += wRateMAE * float64(wPairs)
				totalRatePairs += wPairs
			}
		}
		wComp := wHuberRMSE + derivWeight*wRateMAE + wAmpPen
		sumCappedWindowLoss += SoftCapWindowLoss(wComp, MAPWindowLossSoftCap, MAPWindowLossSoftScale)
		validWindows++
	}

	if obsCount == 0 || validWindows == 0 {
		return math.MaxFloat64, math.MaxFloat64, 0, 0
	}
	rmse = math.Sqrt(sumSE / float64(obsCount))
	if totalRatePairs > 0 {
		rateMAE = sumRateAE / float64(totalRatePairs)
	}
	loss = sumCappedWindowLoss / float64(validWindows)
	return loss, rmse, rateMAE, obsCount
}

func toNormalizedCoords(active []float64, specs []MAPParamSpec) []float64 {
	u := make([]float64, len(specs))
	for k, spec := range specs {
		if k < len(active) && spec.Sigma > 0 {
			u[k] = (active[k] - spec.Prior) / spec.Sigma
		}
	}
	return u
}

func fromNormalizedCoords(u []float64, specs []MAPParamSpec) []float64 {
	active := make([]float64, len(specs))
	for k, spec := range specs {
		val := spec.Prior
		if k < len(u) {
			val += spec.Sigma * u[k]
		}
		if val < spec.Min {
			val = spec.Min
		} else if val > spec.Max {
			val = spec.Max
		}
		active[k] = val
	}
	return active
}

func normalizedBounds(specs []MAPParamSpec) [][2]float64 {
	bounds := make([][2]float64, len(specs))
	for k, spec := range specs {
		bounds[k] = [2]float64{
			(spec.Min - spec.Prior) / spec.Sigma,
			(spec.Max - spec.Prior) / spec.Sigma,
		}
	}
	return bounds
}

func normalizedSigma0(sigma0 float64) float64 {
	uSigma0 := sigma0 / 0.30
	if uSigma0 < 0.35 {
		uSigma0 = 0.35
	} else if uSigma0 > 1.0 {
		uSigma0 = 1.0
	}
	return uSigma0
}

func optimizeMAPWithSpecsAndEval(baseParams []float64, specs []MAPParamSpec, opts MAPOptimizeOptions, evalFn func([]float64) (float64, int)) ([]float64, float64) {
	if opts.MaxGenerations <= 0 {
		opts = DefaultMAPOptimizeOptions()
	}

	objU := func(u []float64) float64 {
		active := fromNormalizedCoords(u, specs)
		full := ExpandMAPParamsWithSpecs(baseParams, active, specs)
		rmse, obs := evalFn(full)
		if obs == 0 || math.IsInf(rmse, 0) || math.IsNaN(rmse) {
			return math.MaxFloat64
		}
		return rmse + ComputeMAPPenaltyWithSpecs(active, obs, specs)
	}

	cmaOpts := CMAESOptions{
		MaxGenerations: opts.MaxGenerations,
		PopulationSize: opts.PopulationSize,
		Sigma0:         normalizedSigma0(opts.Sigma0),
		Bounds:         normalizedBounds(specs),
		Seed:           opts.Seed,
	}

	xStart := ExtractMAPParamsWithSpecs(baseParams, specs)
	uStart := toNormalizedCoords(xStart, specs)
	bestU, bestLoss := OptimizeCMAES(objU, uStart, cmaOpts)

	// If current base starts far from nominal priors, also run from prior mean (u = 0)
	uPrior := make([]float64, len(specs))
	dist := 0.0
	for i := range uStart {
		dist += math.Abs(uStart[i])
	}
	if dist > 0.20 {
		if opts.Seed != 0 {
			cmaOpts.Seed = opts.Seed + 1
		}
		priorU, priorLoss := OptimizeCMAES(objU, uPrior, cmaOpts)
		if priorLoss < bestLoss {
			bestLoss = priorLoss
			bestU = priorU
		}
	}

	bestActive := fromNormalizedCoords(bestU, specs)
	return ExpandMAPParamsWithSpecs(baseParams, bestActive, specs), bestLoss
}

func optimizeMAP4DWithEval(baseParams []float64, opts MAPOptimizeOptions, evalFn func([]float64) (float64, int)) ([]float64, float64) {
	return optimizeMAPWithSpecsAndEval(baseParams, MAPParamSpecs[:], opts, evalFn)
}

// OptimizeMAP4D fits the 4 orthogonal personal parameters using CMA-ES under Gaussian MAP priors.
func OptimizeMAP4D(weight float64, trainHistory []mpc.TimeStep, baseParams []float64, medicationDoses []MedicationDose, autoBasal bool, opts MAPOptimizeOptions) ([]float64, float64) {
	return OptimizeMAP4DWithConfig(weight, trainHistory, baseParams, medicationDoses, autoBasal, opts, AutoBasalConfig{})
}

// OptimizeMAP4DWithConfig is OptimizeMAP4D with explicit Omnipod 5 SmartAdjust settings.
func OptimizeMAP4DWithConfig(weight float64, trainHistory []mpc.TimeStep, baseParams []float64, medicationDoses []MedicationDose, autoBasal bool, opts MAPOptimizeOptions, autoBasalCfg AutoBasalConfig) ([]float64, float64) {
	return optimizeMAP4DWithEval(baseParams, opts, func(full []float64) (float64, int) {
		_, sumHuber, obsCount, sumRateAE, ratePairs := evaluateStubbingtonSpanMetricsRobust(weight, full, trainHistory, medicationDoses, autoBasal, true, DerivativeLossWeight > 0, nil, 0, autoBasalCfg)
		if obsCount == 0 {
			return math.MaxFloat64, 0
		}
		huberRMSE := math.Sqrt(2.0 * sumHuber / float64(obsCount))
		if DerivativeLossWeight > 0 && ratePairs > 0 {
			return huberRMSE + DerivativeLossWeight*(sumRateAE/float64(ratePairs)), obsCount
		}
		return huberRMSE, obsCount
	})
}

// EvaluateStubbingtonReplayRMSEWithConfig evaluates open-loop replay RMSE with explicit SmartAdjust settings.
func EvaluateStubbingtonReplayRMSEWithConfig(weight float64, fullParams []float64, history []mpc.TimeStep, medicationDoses []MedicationDose, autoBasal bool, autoBasalCfg AutoBasalConfig) (float64, int) {
	sumSE, obsCount, _, _ := evaluateStubbingtonSpanMetricsWithConfig(weight, fullParams, history, medicationDoses, autoBasal, true, false, nil, 0, autoBasalCfg)
	if obsCount == 0 {
		return math.MaxFloat64, 0
	}
	return math.Sqrt(sumSE / float64(obsCount)), obsCount
}

// OptimizeMAPTier1WithConfig fits the 2D Tier 1 metabolic subspace (ISM + EGP)
// using CMA-ES under Gaussian MAP priors while preserving all structural slots.
func OptimizeMAPTier1WithConfig(weight float64, trainHistory []mpc.TimeStep, baseParams []float64, medicationDoses []MedicationDose, autoBasal bool, opts MAPOptimizeOptions, autoBasalCfg AutoBasalConfig) ([]float64, float64) {
	return optimizeMAPWithSpecsAndEval(baseParams, Tier1MetabolicSpecs[:], opts, func(full []float64) (float64, int) {
		_, sumHuber, obsCount, sumRateAE, ratePairs := evaluateStubbingtonSpanMetricsRobust(weight, full, trainHistory, medicationDoses, autoBasal, true, DerivativeLossWeight > 0, nil, 0, autoBasalCfg)
		if obsCount == 0 {
			return math.MaxFloat64, 0
		}
		huberRMSE := math.Sqrt(2.0 * sumHuber / float64(obsCount))
		if DerivativeLossWeight > 0 && ratePairs > 0 {
			return huberRMSE + DerivativeLossWeight*(sumRateAE/float64(ratePairs)), obsCount
		}
		return huberRMSE, obsCount
	})
}

// OptimizeMAP4DWithFatBrake performs a read-only 4D MAP fit [ISM, GER, EGP, KtrMultiplier]
// with an explicit FatBrakeScale applied to GutSubsystem without modifying global defaults.
func OptimizeMAP4DWithFatBrake(weight float64, trainHistory []mpc.TimeStep, baseParams []float64, medicationDoses []MedicationDose, autoBasal bool, opts MAPOptimizeOptions, fatBrakeScale float64) ([]float64, float64) {
	clampedBase := ExpandMAPParams(PreserveUntunedParams(baseParams), ExtractMAPParams(baseParams))
	return optimizeMAP4DWithEval(clampedBase, opts, func(full []float64) (float64, int) {
		_, sumHuber, obsCount, sumRateAE, ratePairs := evaluateStubbingtonSpanMetricsRobust(weight, full, trainHistory, medicationDoses, autoBasal, true, DerivativeLossWeight > 0, nil, fatBrakeScale, AutoBasalConfig{})
		if obsCount == 0 {
			return math.MaxFloat64, 0
		}
		huberRMSE := math.Sqrt(2.0 * sumHuber / float64(obsCount))
		if DerivativeLossWeight > 0 && ratePairs > 0 {
			return huberRMSE + DerivativeLossWeight*(sumRateAE/float64(ratePairs)), obsCount
		}
		return huberRMSE, obsCount
	})
}

// EvaluateStubbingtonReplayRMSEWithFatBrake evaluates open-loop replay RMSE with an explicit FatBrakeScale.
func EvaluateStubbingtonReplayRMSEWithFatBrake(weight float64, fullParams []float64, history []mpc.TimeStep, medicationDoses []MedicationDose, autoBasal bool, fatBrakeScale float64) (float64, int) {
	sumSE, obsCount, _, _ := evaluateStubbingtonSpanMetricsWithFatBrake(weight, fullParams, history, medicationDoses, autoBasal, true, false, nil, fatBrakeScale)
	if obsCount == 0 {
		return math.MaxFloat64, 0
	}
	return math.Sqrt(sumSE / float64(obsCount)), obsCount
}

// OptimizeMAP4DSpans fits the 4 orthogonal personal parameters across multiple non-contiguous spans.
func OptimizeMAP4DSpans(weight float64, trainSpans [][]mpc.TimeStep, baseParams []float64, medicationDoses []MedicationDose, autoBasal bool, opts MAPOptimizeOptions) ([]float64, float64) {
	return optimizeMAPWithSpecsAndEval(baseParams, MAPParamSpecs[:], opts, func(full []float64) (float64, int) {
		return EvaluateStubbingtonSpansLoss(weight, full, trainSpans, medicationDoses, autoBasal, DerivativeLossWeight)
	})
}

// OptimizeMAP5DSpans jointly fits [ISM, GER, EGP, KtrMultiplier, GSymp] across multiple spans.
func OptimizeMAP5DSpans(weight float64, trainSpans [][]mpc.TimeStep, baseParams []float64, medicationDoses []MedicationDose, autoBasal bool, opts MAPOptimizeOptions) ([]float64, float64) {
	if opts.MaxGenerations <= 0 {
		opts = MAPOptimizeOptions{
			MaxGenerations: 60,
			PopulationSize: 12,
			Sigma0:         0.25,
			Seed:           42,
		}
	}
	return optimizeMAPWithSpecsAndEval(baseParams, MAPParamSpecs5D, opts, func(full []float64) (float64, int) {
		return EvaluateStubbingtonSpansLoss(weight, full, trainSpans, medicationDoses, autoBasal, DerivativeLossWeight)
	})
}

// OptimizeMAP6DSpans jointly fits [ISM, GER, EGP, KtrMultiplier, GSymp, GWithdraw] across multiple spans.
func OptimizeMAP6DSpans(weight float64, trainSpans [][]mpc.TimeStep, baseParams []float64, medicationDoses []MedicationDose, autoBasal bool, opts MAPOptimizeOptions) ([]float64, float64) {
	if opts.MaxGenerations <= 0 {
		opts = MAPOptimizeOptions{
			MaxGenerations: 75,
			PopulationSize: 14,
			Sigma0:         0.25,
			Seed:           42,
		}
	}
	return optimizeMAPWithSpecsAndEval(baseParams, MAPParamSpecs6D, opts, func(full []float64) (float64, int) {
		return EvaluateStubbingtonSpansLoss(weight, full, trainSpans, medicationDoses, autoBasal, DerivativeLossWeight)
	})
}

// IdentifiabilityReport summarizes Laplace posterior uncertainty and collinearity around a MAP optimum.
type IdentifiabilityReport struct {
	ParamNames        []string    `json:"param_names"`
	Values            []float64   `json:"values"`
	StdErrors         []float64   `json:"std_errors"`
	CorrMatrix        [][]float64 `json:"corr_matrix"`
	EGPGSympCorr      float64     `json:"egp_gsymp_corr"`
	EGPWithdrawCorr   float64     `json:"egp_gwithdraw_corr,omitempty"`
	GSympWithdrawCorr float64     `json:"gsymp_gwithdraw_corr,omitempty"`
	ConditionNum      float64     `json:"condition_number"`
	HessianMinEig     float64     `json:"hessian_min_eig"`
}

// symmetricEigen computes eigenvectors V and raw signed eigenvalues of a symmetric n×n matrix via Jacobi iteration.
func symmetricEigen(A [][]float64, n int) ([][]float64, []float64) {
	M := make([][]float64, n)
	for i := range M {
		M[i] = make([]float64, n)
		copy(M[i], A[i])
	}
	V := eye(n)
	maxIter := 100 * n * n
	for iter := 0; iter < maxIter; iter++ {
		p, q := 0, 1
		maxVal := 0.0
		if n > 1 {
			maxVal = math.Abs(M[0][1])
		}
		for i := 0; i < n; i++ {
			for j := i + 1; j < n; j++ {
				if math.Abs(M[i][j]) > maxVal {
					maxVal = math.Abs(M[i][j])
					p, q = i, j
				}
			}
		}
		if maxVal < 1e-15 {
			break
		}
		theta := 0.5 * math.Atan2(2.0*M[p][q], M[p][p]-M[q][q])
		c := math.Cos(theta)
		s := math.Sin(theta)
		newPP := c*c*M[p][p] + 2*s*c*M[p][q] + s*s*M[q][q]
		newQQ := s*s*M[p][p] - 2*s*c*M[p][q] + c*c*M[q][q]
		M[p][q] = 0
		M[q][p] = 0
		M[p][p] = newPP
		M[q][q] = newQQ
		for i := 0; i < n; i++ {
			if i != p && i != q {
				newIP := c*M[i][p] + s*M[i][q]
				newIQ := -s*M[i][p] + c*M[i][q]
				M[i][p] = newIP
				M[p][i] = newIP
				M[i][q] = newIQ
				M[q][i] = newIQ
			}
		}
		for i := 0; i < n; i++ {
			newVP := c*V[i][p] + s*V[i][q]
			newVQ := -s*V[i][p] + c*V[i][q]
			V[i][p] = newVP
			V[i][q] = newVQ
		}
	}
	eigs := make([]float64, n)
	for i := 0; i < n; i++ {
		eigs[i] = M[i][i]
	}
	return V, eigs
}

// ComputeMAPIdentifiability computes the Gauss-Newton / Fisher Information Hessian
// H = (1/sigma^2) * J^T * J + diag(1/Sigma_j^2) around fullParams and returns
// Laplace standard errors, parameter correlation matrix, and conditioning.
func ComputeMAPIdentifiability(fullParams []float64, specs []MAPParamSpec, residFn func([]float64) []float64) IdentifiabilityReport {
	d := len(specs)
	report := IdentifiabilityReport{
		ParamNames: make([]string, d),
		Values:     ExtractMAPParamsWithSpecs(fullParams, specs),
		StdErrors:  make([]float64, d),
		CorrMatrix: make([][]float64, d),
	}
	for i, s := range specs {
		report.ParamNames[i] = s.Name
		report.CorrMatrix[i] = make([]float64, d)
	}
	if d == 0 {
		return report
	}

	theta0 := report.Values
	r0 := residFn(ExpandMAPParamsWithSpecs(fullParams, theta0, specs))
	nObs := len(r0)
	if nObs == 0 {
		return report
	}
	var sumSq float64
	for _, v := range r0 {
		sumSq += v * v
	}
	sigma2 := sumSq / float64(nObs)
	if sigma2 < 1e-6 || math.IsNaN(sigma2) || math.IsInf(sigma2, 0) {
		sigma2 = 1e-6
	}

	// Build N x d Jacobian using first-order finite differences (central when interior)
	J := make([][]float64, d)
	for j, spec := range specs {
		hj := 0.05 * spec.Sigma
		if hj <= 0 {
			hj = 1e-3
		}
		canMinus := theta0[j]-hj >= spec.Min
		canPlus := theta0[j]+hj <= spec.Max

		col := make([]float64, nObs)
		thP := make([]float64, d)
		copy(thP, theta0)
		thM := make([]float64, d)
		copy(thM, theta0)

		if canMinus && canPlus {
			thP[j] += hj
			thM[j] -= hj
			rp := residFn(ExpandMAPParamsWithSpecs(fullParams, thP, specs))
			rm := residFn(ExpandMAPParamsWithSpecs(fullParams, thM, specs))
			if len(rp) == nObs && len(rm) == nObs {
				inv2h := 1.0 / (2.0 * hj)
				for k := 0; k < nObs; k++ {
					col[k] = (rp[k] - rm[k]) * inv2h
				}
			}
		} else if canPlus {
			thP[j] += hj
			rp := residFn(ExpandMAPParamsWithSpecs(fullParams, thP, specs))
			if len(rp) == nObs {
				invh := 1.0 / hj
				for k := 0; k < nObs; k++ {
					col[k] = (rp[k] - r0[k]) * invh
				}
			}
		} else if canMinus {
			thM[j] -= hj
			rm := residFn(ExpandMAPParamsWithSpecs(fullParams, thM, specs))
			if len(rm) == nObs {
				invh := 1.0 / hj
				for k := 0; k < nObs; k++ {
					col[k] = (r0[k] - rm[k]) * invh
				}
			}
		}
		J[j] = col
	}

	H := make([][]float64, d)
	for i := 0; i < d; i++ {
		H[i] = make([]float64, d)
	}
	invSigma2 := 1.0 / sigma2
	for i := 0; i < d; i++ {
		for j := i; j < d; j++ {
			var dot float64
			for k := 0; k < nObs; k++ {
				dot += J[i][k] * J[j][k]
			}
			val := dot * invSigma2
			if i == j && specs[i].Sigma > 0 {
				val += 1.0 / (specs[i].Sigma * specs[i].Sigma)
			}
			H[i][j] = val
			H[j][i] = val
		}
	}

	V, eigs := symmetricEigen(H, d)
	minEig := eigs[0]
	maxEig := eigs[0]
	minPosEig := math.MaxFloat64
	for _, ev := range eigs {
		if ev < minEig {
			minEig = ev
		}
		if ev > maxEig {
			maxEig = ev
		}
		if ev > 0 && ev < minPosEig {
			minPosEig = ev
		}
	}
	report.HessianMinEig = minEig
	if minPosEig == math.MaxFloat64 || minPosEig < 1e-12 {
		minPosEig = 1e-12
	}
	if maxEig > 0 {
		report.ConditionNum = maxEig / minPosEig
	}

	cov := make([][]float64, d)
	for i := 0; i < d; i++ {
		cov[i] = make([]float64, d)
		for j := 0; j < d; j++ {
			sum := 0.0
			for k := 0; k < d; k++ {
				ev := eigs[k]
				if ev < 1e-6 {
					ev = 1e-6
				}
				sum += V[i][k] * (1.0 / ev) * V[j][k]
			}
			cov[i][j] = sum
		}
	}

	for i := 0; i < d; i++ {
		v := cov[i][i]
		if v < 0 {
			v = 0
		}
		report.StdErrors[i] = math.Sqrt(v)
	}
	egpIdx, gSympIdx, gWithdrawIdx := -1, -1, -1
	for i, s := range specs {
		if s.Name == "EGP" {
			egpIdx = i
		} else if s.Name == "GSymp" {
			gSympIdx = i
		} else if s.Name == "GWithdraw" {
			gWithdrawIdx = i
		}
		for j := 0; j < d; j++ {
			denom := report.StdErrors[i] * report.StdErrors[j]
			if denom > 0 {
				c := cov[i][j] / denom
				if c > 1.0 {
					c = 1.0
				} else if c < -1.0 {
					c = -1.0
				}
				report.CorrMatrix[i][j] = c
			}
		}
	}
	if egpIdx >= 0 && gSympIdx >= 0 {
		report.EGPGSympCorr = report.CorrMatrix[egpIdx][gSympIdx]
	}
	if egpIdx >= 0 && gWithdrawIdx >= 0 {
		report.EGPWithdrawCorr = report.CorrMatrix[egpIdx][gWithdrawIdx]
	}
	if gSympIdx >= 0 && gWithdrawIdx >= 0 {
		report.GSympWithdrawCorr = report.CorrMatrix[gSympIdx][gWithdrawIdx]
	}

	return report
}

// ExclusionInterval represents a time span excluded from SystemID window fitting.
type ExclusionInterval struct {
	Start  time.Time
	End    time.Time
	Reason string
}

// CalibrationWindowBounds returns the inclusive-start, exclusive-end UTC bounds
// spanned by a CalibrationWindow's Context and Eval slices.
func CalibrationWindowBounds(win CalibrationWindow) (start, end time.Time, ok bool) {
	update := func(step mpc.TimeStep) {
		if step.Timestamp == "" {
			return
		}
		ts, err := time.Parse(time.RFC3339, step.Timestamp)
		if err != nil {
			return
		}
		ts = ts.UTC()
		if start.IsZero() || ts.Before(start) {
			start = ts
		}
		stepEnd := ts.Add(5 * time.Minute)
		if end.IsZero() || stepEnd.After(end) {
			end = stepEnd
		}
		ok = true
	}
	for _, s := range win.Context {
		update(s)
	}
	for _, s := range win.Eval {
		update(s)
	}
	return start, end, ok
}

// WindowOverlapsExclusions reports whether any step in win overlaps any ExclusionInterval.
func WindowOverlapsExclusions(win CalibrationWindow, exclusions []ExclusionInterval) bool {
	if len(exclusions) == 0 {
		return false
	}
	winStart, winEnd, ok := CalibrationWindowBounds(win)
	if !ok {
		return false
	}
	for _, ex := range exclusions {
		if ex.Start.IsZero() || ex.End.IsZero() {
			continue
		}
		exStart := ex.Start.UTC()
		exEnd := ex.End.UTC()
		if !exEnd.After(exStart) {
			continue
		}
		if winStart.Before(exEnd) && winEnd.After(exStart) {
			return true
		}
	}
	return false
}

// FilterExcludedCalibrationWindows returns windows that do not overlap any ExclusionInterval.
func FilterExcludedCalibrationWindows(windows []CalibrationWindow, exclusions []ExclusionInterval) []CalibrationWindow {
	if len(exclusions) == 0 || len(windows) == 0 {
		return windows
	}
	filtered := make([]CalibrationWindow, 0, len(windows))
	for _, win := range windows {
		if !WindowOverlapsExclusions(win, exclusions) {
			filtered = append(filtered, win)
		}
	}
	return filtered
}

// WindowHasActiveAlcohol reports whether win has active ethanol (> 1.0 g) at any step
// in its Eval slice (including carryover from doses logged in Context).
func WindowHasActiveAlcohol(win CalibrationWindow, weight float64) bool {
	var doses []stubbington.AlcoholDose
	advanceAndPrune := func(dtMin float64) {
		if len(doses) == 0 {
			return
		}
		kept := doses[:0]
		for _, d := range doses {
			d.ElapsedMin += dtMin
			if d.DoseGrams > 0 && d.ElapsedMin <= stubbington.AlcoholWindowMin {
				kept = append(kept, d)
			}
		}
		doses = kept
	}
	for _, step := range win.Context {
		if step.AlcoholGrams > 0 {
			doses = append(doses, stubbington.AlcoholDose{ElapsedMin: 0.0, DoseGrams: step.AlcoholGrams})
		}
		advanceAndPrune(5.0)
	}
	for _, step := range win.Eval {
		if step.AlcoholGrams > 0 {
			doses = append(doses, stubbington.AlcoholDose{ElapsedMin: 0.0, DoseGrams: step.AlcoholGrams})
		}
		advanceAndPrune(5.0)
		if stubbington.ActiveAlcoholLoadGrams(doses, weight) > stubbington.AlcoholActiveThresholdG {
			return true
		}
	}
	return false
}

// FilterAlcoholCalibrationWindows excludes calibration windows with active ethanol (> 1.0 g)
// in their evaluation window so one-off alcoholic drinks do not skew baseline MAP parameters.
func FilterAlcoholCalibrationWindows(windows []CalibrationWindow, weight float64) []CalibrationWindow {
	if len(windows) == 0 {
		return windows
	}
	filtered := make([]CalibrationWindow, 0, len(windows))
	for _, win := range windows {
		if !WindowHasActiveAlcohol(win, weight) {
			filtered = append(filtered, win)
		}
	}
	return filtered
}

// WindowHasAIEstimateMeal reports whether win contains an ai_estimate meal in Eval or
// within its postprandial horizon carrying over from Context.
func WindowHasAIEstimateMeal(win CalibrationWindow) bool {
	maskSteps := 0
	for _, step := range win.Context {
		if isAIEstimateStep(step) {
			maskSteps = AIEstimateExclusionSteps
		}
		if maskSteps > 0 {
			maskSteps--
		}
	}
	for _, step := range win.Eval {
		if isAIEstimateStep(step) || maskSteps > 0 {
			return true
		}
		if maskSteps > 0 {
			maskSteps--
		}
	}
	return false
}

// FilterAIEstimateCalibrationWindows excludes calibration windows overlapping ai_estimate
// meals so unweighed restaurant/photo estimates cannot corrupt ISF/ICR/EGP parameters.
func FilterAIEstimateCalibrationWindows(windows []CalibrationWindow) []CalibrationWindow {
	if len(windows) == 0 {
		return windows
	}
	filtered := make([]CalibrationWindow, 0, len(windows))
	for _, win := range windows {
		if !WindowHasAIEstimateMeal(win) {
			filtered = append(filtered, win)
		}
	}
	return filtered
}

// BuildRollingCalibrationWindows slices a continuous history timeline into
// anchored overlapping or non-overlapping CalibrationWindow segments so 5-day
// MAP calibration never accumulates 120-hour open-loop drift. Windows missing
// context observations or with fewer than 6 eval observations are skipped.
func BuildRollingCalibrationWindows(history []mpc.TimeStep, warmupSteps, evalSteps, strideSteps int) []CalibrationWindow {
	if warmupSteps <= 0 || evalSteps <= 0 || strideSteps <= 0 || len(history) < warmupSteps+evalSteps {
		return nil
	}
	useHasBG := false
	for _, s := range history {
		if s.HasBG {
			useHasBG = true
			break
		}
	}
	var windows []CalibrationWindow
	for start := 0; start+warmupSteps+evalSteps <= len(history); start += strideSteps {
		ctx := history[start : start+warmupSteps]
		ev := history[start+warmupSteps : start+warmupSteps+evalSteps]
		ctxObs := 0
		for _, s := range ctx {
			if hasObservation(s, useHasBG) {
				ctxObs++
				break
			}
		}
		if ctxObs == 0 {
			continue
		}
		evObs := 0
		for _, s := range ev {
			if hasObservation(s, useHasBG) {
				evObs++
			}
		}
		if evObs < 6 {
			continue
		}
		windows = append(windows, CalibrationWindow{
			Context: ctx,
			Eval:    ev,
		})
	}
	return windows
}

// RunMultiWindowSystemIdPipeline fits the MAP subspace across curated multi-window
// events (e.g. pinned Case Studies) using parallel 3-fold interleaved out-of-sample CV.
func RunMultiWindowSystemIdPipeline(
	weight float64,
	windows []CalibrationWindow,
	currentChampion []float64,
	medicationDoses []MedicationDose,
	exclusions ...ExclusionInterval,
) (promoted bool, bestParams []float64, champRMSE float64, chalRMSE float64) {
	return RunMultiWindowSystemIdPipelineWithConfig(weight, windows, currentChampion, medicationDoses, false, AutoBasalConfig{}, exclusions...)
}

// RunMultiWindowSystemIdPipelineForce is RunMultiWindowSystemIdPipeline but always
// returns the all-window Challenger fit as promoted=true (caller applies validity checks).
func RunMultiWindowSystemIdPipelineForce(
	weight float64,
	windows []CalibrationWindow,
	currentChampion []float64,
	medicationDoses []MedicationDose,
	exclusions ...ExclusionInterval,
) (promoted bool, bestParams []float64, champRMSE float64, chalRMSE float64) {
	return RunMultiWindowSystemIdPipelineWithConfig(weight, windows, currentChampion, medicationDoses, true, AutoBasalConfig{}, exclusions...)
}

// RunMultiWindowSystemIdPipelineWithConfig is RunMultiWindowSystemIdPipeline with
// explicit forcePromote and Omnipod 5 SmartAdjust AutoBasal settings.
func RunMultiWindowSystemIdPipelineWithConfig(
	weight float64,
	windows []CalibrationWindow,
	currentChampion []float64,
	medicationDoses []MedicationDose,
	forcePromote bool,
	autoBasalCfg AutoBasalConfig,
	exclusions ...ExclusionInterval,
) (promoted bool, bestParams []float64, champRMSE float64, chalRMSE float64) {
	promoted, bestParams, champRMSE, chalRMSE, _, _ = runMultiWindowSystemIdPipelineWithFatBrake(
		weight, windows, currentChampion, medicationDoses, 0, false, forcePromote, autoBasalCfg, exclusions...,
	)
	return promoted, bestParams, champRMSE, chalRMSE
}

// DryRunMultiWindowMAPWithFatBrake runs the multi-window MAP pipeline with an explicit
// FatBrakeScale and always returns the all-window MAP fit for inspection without mutating state.
func DryRunMultiWindowMAPWithFatBrake(
	weight float64,
	windows []CalibrationWindow,
	currentChampion []float64,
	medicationDoses []MedicationDose,
	fatBrakeScale float64,
	exclusions ...ExclusionInterval,
) (fittedParams []float64, champCVRMSE, chalCVRMSE, pooledFitRMSE, trainObj float64, wouldPromote bool) {
	wouldPromote, fittedParams, champCVRMSE, chalCVRMSE, pooledFitRMSE, trainObj = runMultiWindowSystemIdPipelineWithFatBrake(
		weight, windows, currentChampion, medicationDoses, fatBrakeScale, true, false, AutoBasalConfig{}, exclusions...,
	)
	return fittedParams, champCVRMSE, chalCVRMSE, pooledFitRMSE, trainObj, wouldPromote
}

// RunMultiWindowSystemIdPipelineWithISMPrior runs Tier-1 metabolic 3-fold CV
// MAP centered around an empirical TDI/BaseBasal ismPrior. When ismPrior ≈ 1.0,
// it delegates identically to the default Tier-1 pipeline.
func RunMultiWindowSystemIdPipelineWithISMPrior(
	weight float64,
	windows []CalibrationWindow,
	currentChampion []float64,
	medicationDoses []MedicationDose,
	ismPrior float64,
	forcePromote bool,
	autoBasalCfg AutoBasalConfig,
	exclusions ...ExclusionInterval,
) (promoted bool, bestParams []float64, champRMSE float64, chalRMSE float64) {
	if math.IsNaN(ismPrior) || math.IsInf(ismPrior, 0) || ismPrior <= 0 || math.Abs(ismPrior-1.0) <= 1e-6 {
		return RunMultiWindowSystemIdPipelineWithConfig(weight, windows, currentChampion, medicationDoses, forcePromote, autoBasalCfg, exclusions...)
	}
	specs := BuildTier1MetabolicSpecsWithISMPrior(ismPrior)
	opts := DefaultMAPOptimizeOptions()
	promoted, bestParams, champRMSE, chalRMSE, _, _ = runMultiWindowSystemIdPipelineCore(
		weight, windows, currentChampion, medicationDoses, 0, false, forcePromote, autoBasalCfg, specs, &opts, "Tier-1 2D (TDI-prior)", exclusions...,
	)
	return promoted, bestParams, champRMSE, chalRMSE
}

// RunTier2StructuralSystemIdPipelineWithConfig runs monthly 3-fold CV MAP
// calibration across BuildTier2StructuralSpecs(vgPriorMult), co-fitting
// structural parameters (VG, GER, KtrMultiplier, TauCGM) with metabolic anchors
// (ISM, EGP) while keeping Km0 (p[15]) frozen and preserving all untuned slots.
func RunTier2StructuralSystemIdPipelineWithConfig(
	weight float64,
	windows []CalibrationWindow,
	currentChampion []float64,
	medicationDoses []MedicationDose,
	vgPriorMult float64,
	forcePromote bool,
	autoBasalCfg AutoBasalConfig,
	exclusions ...ExclusionInterval,
) (promoted bool, bestParams []float64, champRMSE float64, chalRMSE float64) {
	return RunTier2StructuralSystemIdPipelineWithISMPrior(
		weight, windows, currentChampion, medicationDoses, vgPriorMult, 1.0, forcePromote, autoBasalCfg, exclusions...,
	)
}

// RunTier2StructuralSystemIdPipelineWithISMPrior runs monthly Tier-2 6D 3-fold
// CV MAP with ISM centered at ismPrior (clamped [0.20, 2.50], floor 0.15).
func RunTier2StructuralSystemIdPipelineWithISMPrior(
	weight float64,
	windows []CalibrationWindow,
	currentChampion []float64,
	medicationDoses []MedicationDose,
	vgPriorMult, ismPrior float64,
	forcePromote bool,
	autoBasalCfg AutoBasalConfig,
	exclusions ...ExclusionInterval,
) (promoted bool, bestParams []float64, champRMSE float64, chalRMSE float64) {
	specs := BuildTier2StructuralSpecsWithISMPrior(vgPriorMult, ismPrior)
	opts := MAPOptimizeOptions{
		MaxGenerations: 60,
		PopulationSize: 14,
		Sigma0:         0.20,
		Seed:           42,
	}
	promoted, bestParams, champRMSE, chalRMSE, _, _ = runMultiWindowSystemIdPipelineCore(
		weight, windows, currentChampion, medicationDoses, 0, false, forcePromote, autoBasalCfg, specs, &opts, "Tier-2 6D", exclusions...,
	)
	return promoted, bestParams, champRMSE, chalRMSE
}

func runMultiWindowSystemIdPipelineWithFatBrake(
	weight float64,
	windows []CalibrationWindow,
	currentChampion []float64,
	medicationDoses []MedicationDose,
	fatBrakeScale float64,
	dryRunForceAllWin bool,
	forcePromote bool,
	autoBasalCfg AutoBasalConfig,
	exclusions ...ExclusionInterval,
) (promoted bool, bestParams []float64, champRMSE float64, chalRMSE float64, pooledFitRMSE float64, finalObj float64) {
	return runMultiWindowSystemIdPipelineCore(
		weight, windows, currentChampion, medicationDoses, fatBrakeScale, dryRunForceAllWin, forcePromote, autoBasalCfg, nil, nil, "", exclusions...,
	)
}

func runMultiWindowSystemIdPipelineCore(
	weight float64,
	windows []CalibrationWindow,
	currentChampion []float64,
	medicationDoses []MedicationDose,
	fatBrakeScale float64,
	dryRunForceAllWin bool,
	forcePromote bool,
	autoBasalCfg AutoBasalConfig,
	specsOverride []MAPParamSpec,
	optsOverride *MAPOptimizeOptions,
	tierLabel string,
	exclusions ...ExclusionInterval,
) (promoted bool, bestParams []float64, champRMSE float64, chalRMSE float64, pooledFitRMSE float64, finalObj float64) {
	clampSpecs := Tier1MetabolicSpecs[:]
	if len(specsOverride) > 0 {
		clampSpecs = specsOverride
	}
	clampedChampion := ExpandMAPParamsWithSpecs(PreserveUntunedParams(currentChampion), ExtractMAPParamsWithSpecs(currentChampion, clampSpecs), clampSpecs)
	if len(exclusions) > 0 {
		before := len(windows)
		windows = FilterExcludedCalibrationWindows(windows, exclusions)
		if skipped := before - len(windows); skipped > 0 {
			log.Printf("[SystemID-MAP] Skipped %d calibration window(s) overlapping exclusion windows (%d remaining)", skipped, len(windows))
		}
	}
	if len(windows) > 0 {
		before := len(windows)
		windows = FilterAlcoholCalibrationWindows(windows, weight)
		if skipped := before - len(windows); skipped > 0 {
			log.Printf("[SystemID-MAP] Skipped %d calibration window(s) with active ethanol (>1.0g) (%d remaining)", skipped, len(windows))
		}
	}
	if len(windows) > 0 {
		before := len(windows)
		windows = FilterAIEstimateCalibrationWindows(windows)
		if skipped := before - len(windows); skipped > 0 {
			log.Printf("[SystemID-MAP] Skipped %d calibration window(s) containing ai_estimate meals (%d remaining)", skipped, len(windows))
		}
	}
	if len(windows) < 6 {
		return false, clampedChampion, 0, 0, 0, 0
	}

	var combinedAll []mpc.TimeStep
	for _, win := range windows {
		if len(win.Eval) > 0 {
			combinedAll = append(combinedAll, win.Eval...)
		}
	}

	stimWindows := 0
	nonStimWindows := 0
	if len(medicationDoses) > 0 {
		for _, win := range windows {
			var winStart, winEnd time.Time
			if len(win.Eval) > 0 {
				winStart, _ = time.Parse(time.RFC3339, win.Eval[0].Timestamp)
				winEnd, _ = time.Parse(time.RFC3339, win.Eval[len(win.Eval)-1].Timestamp)
				if !winEnd.IsZero() {
					winEnd = winEnd.Add(5 * time.Minute)
				}
			}
			if winStart.IsZero() || winEnd.IsZero() {
				continue
			}
			stimCutoff := winStart.Add(-24 * time.Hour)
			hasStim := false
			for _, md := range medicationDoses {
				if md.DoseMg <= 0 {
					continue
				}
				if ts, err := time.Parse(time.RFC3339, md.Timestamp); err == nil {
					if !ts.Before(stimCutoff) && ts.Before(winEnd) {
						hasStim = true
						break
					}
				}
			}
			if hasStim {
				stimWindows++
			} else {
				nonStimWindows++
			}
		}
	} else {
		nonStimWindows = len(windows)
	}

	use4DStim := len(windows) >= 18 && stimWindows >= 4 && nonStimWindows >= 4

	autoBasal := InferAutoBasalFromHistory(combinedAll)
	fitWindows := func(trainW []CalibrationWindow) ([]float64, float64) {
		evalFn := func(full []float64) (float64, int) {
			loss, _, _, obs := evaluateStubbingtonWindowsLossWithConfig(weight, full, trainW, medicationDoses, autoBasal, exclusions, DerivativeLossWeight, fatBrakeScale, autoBasalCfg)
			return loss, obs
		}
		if len(specsOverride) > 0 {
			opts := DefaultMAPOptimizeOptions()
			if optsOverride != nil {
				opts = *optsOverride
			}
			return optimizeMAPWithSpecsAndEval(clampedChampion, specsOverride, opts, evalFn)
		}
		if use4DStim {
			opts4D := MAPOptimizeOptions{
				MaxGenerations: 50,
				PopulationSize: 12,
				Sigma0:         0.25,
				Seed:           42,
			}
			fitted, obj := optimizeMAPWithSpecsAndEval(clampedChampion, Tier1MetabolicSpecs4D, opts4D, evalFn)
			if len(fitted) > 19 {
				fitted[19] = 0.0 // locked NHGU_inh = 0.0
			}
			return fitted, obj
		}
		return optimizeMAPWithSpecsAndEval(clampedChampion, Tier1MetabolicSpecs[:], DefaultMAPOptimizeOptions(), evalFn)
	}

	effectiveFB := fatBrakeScale
	if effectiveFB <= 0 {
		effectiveFB = stubbington.DefaultFatBrakeScale
	}
	if len(specsOverride) > 0 {
		label := tierLabel
		if label == "" {
			label = "Custom"
		}
		log.Printf("[SystemID-MAP] Starting %s CMA-ES 3-fold CV fit (windows=%d, autoBasal=%v, fatBrake=%.2fx; Km0 frozen)",
			label, len(windows), autoBasal, effectiveFB)
	} else if use4DStim {
		log.Printf("[SystemID-MAP] Starting Tier-1 4D (+GSymp/GWithdraw) CMA-ES 3-fold CV fit (windows=%d, stim=%d, nonStim=%d, autoBasal=%v, fatBrake=%.2fx)",
			len(windows), stimWindows, nonStimWindows, autoBasal, effectiveFB)
	} else {
		log.Printf("[SystemID-MAP] Starting Tier-1 2D CMA-ES 3-fold CV fit (windows=%d, stim=%d, nonStim=%d, autoBasal=%v, fatBrake=%.2fx; preserving structural & GSymp/GWithdraw)",
			len(windows), stimWindows, nonStimWindows, autoBasal, effectiveFB)
	}

	type cvFoldResult struct {
		champSE, chalSE         float64
		champRateAE, chalRateAE float64
		champLoss, chalLoss     float64
		evalWins                int
		champObs, chalObs       int
		champR, chalR           float64
		champRateMAE            float64
		chalRateMAE             float64
	}
	foldResults := make([]cvFoldResult, 3)
	var wg sync.WaitGroup
	champFB := fatBrakeScale
	if dryRunForceAllWin {
		champFB = 1.0
	}
	for fold := 0; fold < 3; fold++ {
		wg.Add(1)
		go func(f int) {
			defer wg.Done()
			var trainW, evalW []CalibrationWindow
			for i, win := range windows {
				if i%3 == f {
					evalW = append(evalW, win)
				} else {
					trainW = append(trainW, win)
				}
			}
			if len(trainW) < 4 || len(evalW) < 1 {
				return
			}
			foldParams, _ := fitWindows(trainW)
			cLoss, cR, cRateMAE, cObs := evaluateStubbingtonWindowsLossWithConfig(weight, clampedChampion, evalW, medicationDoses, autoBasal, exclusions, CVDerivativeLossWeight, champFB, autoBasalCfg)
			xLoss, xR, xRateMAE, xObs := evaluateStubbingtonWindowsLossWithConfig(weight, foldParams, evalW, medicationDoses, autoBasal, exclusions, CVDerivativeLossWeight, fatBrakeScale, autoBasalCfg)
			res := cvFoldResult{champObs: cObs, chalObs: xObs, champR: cR, chalR: xR, champRateMAE: cRateMAE, chalRateMAE: xRateMAE, evalWins: len(evalW)}
			if cObs > 0 && !math.IsNaN(cR) && !math.IsInf(cR, 0) && !math.IsNaN(cLoss) && !math.IsInf(cLoss, 0) {
				res.champSE = cR * cR * float64(cObs)
				res.champRateAE = cRateMAE * float64(cObs)
				res.champLoss = cLoss
			}
			if xObs > 0 && !math.IsNaN(xR) && !math.IsInf(xR, 0) && !math.IsNaN(xLoss) && !math.IsInf(xLoss, 0) {
				res.chalSE = xR * xR * float64(xObs)
				res.chalRateAE = xRateMAE * float64(xObs)
				res.chalLoss = xLoss
			}
			foldResults[f] = res
		}(fold)
	}
	wg.Wait()

	var totalChampSE, totalChalSE float64
	var totalChampRateAE, totalChalRateAE float64
	var totalChampWeightedLoss, totalChalWeightedLoss float64
	var totalChampObs, totalChalObs, totalWins int
	for f, r := range foldResults {
		if r.champObs > 0 && r.chalObs > 0 && r.evalWins > 0 {
			log.Printf("[SystemID-MAP] CV Fold %d (obs=%d): Champion RMSE=%.2f (robust=%.2f, rateMAE=%.3f) | Challenger RMSE=%.2f (robust=%.2f, rateMAE=%.3f)", f, r.chalObs, r.champR, r.champLoss, r.champRateMAE, r.chalR, r.chalLoss, r.chalRateMAE)
			totalChampSE += r.champSE
			totalChalSE += r.chalSE
			totalChampRateAE += r.champRateAE
			totalChalRateAE += r.chalRateAE
			totalChampWeightedLoss += r.champLoss * float64(r.evalWins)
			totalChalWeightedLoss += r.chalLoss * float64(r.evalWins)
			totalChampObs += r.champObs
			totalChalObs += r.chalObs
			totalWins += r.evalWins
		}
	}
	if totalChampObs == 0 || totalChalObs == 0 || totalWins == 0 {
		return false, clampedChampion, 0, 0, 0, 0
	}

	champCVRMSE := math.Sqrt(totalChampSE / float64(totalChampObs))
	chalCVRMSE := math.Sqrt(totalChalSE / float64(totalChalObs))
	champCVRateMAE := totalChampRateAE / float64(totalChampObs)
	chalCVRateMAE := totalChalRateAE / float64(totalChalObs)
	champCVScore := totalChampWeightedLoss / float64(totalWins)
	chalCVScore := totalChalWeightedLoss / float64(totalWins)

	log.Printf("[SystemID-MAP] 3-Fold Out-of-Sample CV (obs=%d): Champion RMSE=%.2f (score=%.2f, rateMAE=%.3f) | Challenger RMSE=%.2f (score=%.2f, rateMAE=%.3f)",
		totalChalObs, champCVRMSE, champCVScore, champCVRateMAE, chalCVRMSE, chalCVScore, chalCVRateMAE)

	wouldPromote := forcePromote || ShouldPromoteWithRateGuard(champCVRMSE, chalCVRMSE, champCVRateMAE, chalCVRateMAE)
	if wouldPromote || dryRunForceAllWin {
		finalParams, obj := fitWindows(windows)
		_, fitRMSE, pooledRateMAE, _ := evaluateStubbingtonWindowsLossWithConfig(weight, finalParams, windows, medicationDoses, autoBasal, exclusions, DerivativeLossWeight, fatBrakeScale, autoBasalCfg)
		if wouldPromote {
			log.Printf("[SystemID-MAP] PROMOTION! 3-Fold CV RMSE %.2f -> %.2f | All-Window Fit RMSE=%.2f RateMAE=%.3f (Train MAP=%.2f) | ISM=%.2f GER=%.2f EGP=%.2f Ktr=%.2f GSymp=%.3f GWithdraw=%.3f",
				champCVRMSE, chalCVRMSE, fitRMSE, pooledRateMAE, obj,
				finalParams[0], finalParams[1], finalParams[2], finalParams[16], finalParams[14], finalParams[18])
		}
		return wouldPromote, finalParams, champCVRMSE, chalCVRMSE, fitRMSE, obj
	}

	log.Printf("[SystemID-MAP] Champion retained.")
	return false, clampedChampion, champCVRMSE, chalCVRMSE, 0, 0
}

// EmergentClinicalRatios translates calibrated Stubbington physiology multipliers
// into practical clinical dosing rules (CF and ICR) discovered directly from ODE rollout.
type EmergentClinicalRatios struct {
	DiscoveredCF  float64 `json:"discovered_cf"`   // mg/dL drop per 1U over 5h
	DiscoveredICR float64 `json:"discovered_icr"`  // grams carb covered by 1U over 5h
	PeakActionMin int     `json:"peak_action_min"` // minutes to peak insulin-mediated glucose disposal rate (net Uid, clinical GIR timing)
	ISM           float64 `json:"ism"`
	GER           float64 `json:"ger"`
	EGP           float64 `json:"egp"`
	Ktr           float64 `json:"ktr"`
}

// DiscoverEmergentClinicalRatios computes implied CF (from 195 mg/dL + 1U vs 0U bolus)
// and ICR (binary search for dose returning 50g carb meal to 110 mg/dL over 5h) using default basal=1.0 U/hr.
func DiscoverEmergentClinicalRatios(weight float64, params []float64) EmergentClinicalRatios {
	return DiscoverEmergentClinicalRatiosWithBasal(weight, 1.0, params)
}

// DiscoverEmergentClinicalRatiosWithBasal computes implied CF and ICR using the patient's basal rate.
func DiscoverEmergentClinicalRatiosWithBasal(weight, basalRateUHr float64, params []float64) EmergentClinicalRatios {
	if weight <= 0 {
		weight = 81.87
	}
	if basalRateUHr <= 0 {
		basalRateUHr = 1.0
	}
	full := PreserveUntunedParams(params)
	active4 := ExtractMAPParams(full)
	full = ExpandMAPParams(full, active4)
	scratch := solver.NewScratchBuffer(stubbington.NumStates)

	simCF := func(bolusU float64) (endBG float64, uidTrace []float64) {
		m := stubbington.NewStubbingtonModel(weight, 110.0, basalRateUHr, 360.0)
		m.ApplyTuning(full)
		m.EnableAutoBasal = false
		// Probe below RenalThreshold (200 mg/dL) so renal excretion does not confound insulin CF.
		m.InjectBG(195.0)
		if bolusU > 0 {
			m.AddInsulin(bolusU)
		}
		uidTrace = make([]float64, 301)
		uidTrace[0] = m.GetDiagnostics().Uid
		for min := 0; min < 300; min++ {
			next := solver.IntegrateFast(float64(min), m.GetStateVector(), 1.0, m.EquationsInto, scratch)
			m.SetStateVector(next)
			m.AdvanceForcingClocks(1.0)
			uidTrace[min+1] = m.GetDiagnostics().Uid
		}
		return m.GetBG(), uidTrace
	}

	bg0, uid0 := simCF(0.0)
	bg1, uid1 := simCF(1.0)
	cf := bg0 - bg1
	if cf < 5.0 || math.IsNaN(cf) || math.IsInf(cf, 0) {
		cf = 5.0
	}
	peakMin := 60
	maxNetUid := -1.0
	for t := 1; t <= 300; t++ {
		netUid := uid1[t] - uid0[t]
		if netUid > maxNetUid {
			maxNetUid = netUid
			peakMin = t
		}
	}

	simMeal := func(doseU float64) float64 {
		m := stubbington.NewStubbingtonModel(weight, 110.0, basalRateUHr, 360.0)
		m.ApplyTuning(full)
		m.EnableAutoBasal = false
		m.InjectBG(110.0)
		m.AddMeal(50.0, 10.0, 10.0, 15.0, 4.0, 55.0)
		m.AddInsulin(doseU)
		for min := 0; min < 300; min++ {
			next := solver.IntegrateFast(float64(min), m.GetStateVector(), 1.0, m.EquationsInto, scratch)
			m.SetStateVector(next)
			m.AdvanceForcingClocks(1.0)
		}
		return m.GetBG()
	}

	lo, hi := 0.5, 35.0
	for step := 0; step < 14; step++ {
		mid := 0.5 * (lo + hi)
		endBG := simMeal(mid)
		if endBG > 110.0 {
			lo = mid
		} else {
			hi = mid
		}
	}
	bestDose := 0.5 * (lo + hi)
	icr := 50.0 / bestDose
	if icr < 1.0 || math.IsNaN(icr) || math.IsInf(icr, 0) {
		icr = 1.0
	}

	return EmergentClinicalRatios{
		DiscoveredCF:  math.Round(cf*10.0) / 10.0,
		DiscoveredICR: math.Round(icr*10.0) / 10.0,
		PeakActionMin: peakMin,
		ISM:           math.Round(active4[0]*100.0) / 100.0,
		GER:           math.Round(active4[1]*100.0) / 100.0,
		EGP:           math.Round(active4[2]*100.0) / 100.0,
		Ktr:           math.Round(active4[3]*100.0) / 100.0,
	}
}
