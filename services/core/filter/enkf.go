package filter

import (
	"math"
	"sort"
	"time"

	"betadaemon/core/model/stubbington"
	"betadaemon/core/mpc"
	"betadaemon/core/solver"
	"betadaemon/pkg/glucose"
)

// MemberSpec parameterizes one deterministic sigma/stratified member of the EnKF ensemble.
type MemberSpec struct {
	ISMScale      float64
	EGPScale      float64
	CarbScale     float64
	InitEGPOffset float64
	InitBGOffset  float64
}

// DefaultEnsembleSpecs returns 15 deterministically stratified ensemble perturbations
// centered on member 0 (nominal), paired symmetrically around the mean.
func DefaultEnsembleSpecs() []MemberSpec {
	return []MemberSpec{
		{ISMScale: 1.00, EGPScale: 1.00, CarbScale: 1.00, InitEGPOffset: 0.00, InitBGOffset: 0.0},   // 0: nominal
		{ISMScale: 1.18, EGPScale: 0.88, CarbScale: 0.85, InitEGPOffset: -0.25, InitBGOffset: -6.0}, // 1: low-BG extreme
		{ISMScale: 0.82, EGPScale: 1.12, CarbScale: 1.15, InitEGPOffset: +0.25, InitBGOffset: +6.0}, // 2: high-BG extreme
		{ISMScale: 1.14, EGPScale: 0.92, CarbScale: 0.92, InitEGPOffset: -0.10, InitBGOffset: -4.0}, // 3
		{ISMScale: 0.86, EGPScale: 1.08, CarbScale: 1.08, InitEGPOffset: +0.10, InitBGOffset: +4.0}, // 4
		{ISMScale: 1.00, EGPScale: 1.00, CarbScale: 1.00, InitEGPOffset: -0.22, InitBGOffset: -2.0}, // 5: EGP down
		{ISMScale: 1.00, EGPScale: 1.00, CarbScale: 1.00, InitEGPOffset: +0.22, InitBGOffset: +2.0}, // 6: EGP up
		{ISMScale: 1.00, EGPScale: 1.00, CarbScale: 0.86, InitEGPOffset: -0.05, InitBGOffset: 0.0},  // 7: carb under
		{ISMScale: 1.00, EGPScale: 1.00, CarbScale: 1.14, InitEGPOffset: +0.05, InitBGOffset: 0.0},  // 8: carb over
		{ISMScale: 1.15, EGPScale: 1.00, CarbScale: 1.00, InitEGPOffset: 0.00, InitBGOffset: -3.0},  // 9: high ISM
		{ISMScale: 0.85, EGPScale: 1.00, CarbScale: 1.00, InitEGPOffset: 0.00, InitBGOffset: +3.0},  // 10: low ISM
		{ISMScale: 1.06, EGPScale: 0.91, CarbScale: 1.06, InitEGPOffset: -0.14, InitBGOffset: +1.5}, // 11: mixed
		{ISMScale: 0.94, EGPScale: 1.09, CarbScale: 0.94, InitEGPOffset: +0.14, InitBGOffset: -1.5}, // 12: mixed
		{ISMScale: 1.10, EGPScale: 1.06, CarbScale: 0.90, InitEGPOffset: +0.08, InitBGOffset: -5.0}, // 13: mixed
		{ISMScale: 0.90, EGPScale: 0.94, CarbScale: 1.10, InitEGPOffset: -0.08, InitBGOffset: +5.0}, // 14: mixed
	}
}

const (
	dexcomSensorFloorMgDl   = 40.0
	dexcomSensorCeilingMgDl = 400.0
	ismCOBGateHalfSatG      = 90.0   // grams COB where p=0 online ISM updates attenuate by 50% (relaxed under UVA0_F180_COB)
	ismIOBGateHalfSatU      = 0.75   // active bolus IOB (U) where online ISM updates reach 50% gain
	ismXGateHalfSatPmolL    = 15.0   // active interstitial insulin action X (pmol/L) where online ISM updates reach 50% gain
	ismCOBRelaxIOBStartU    = 1.50   // active IOB (U) above which COB-gate half-sat relaxes smoothly
	ismCOBRelaxSlopePerU    = 1.00   // +100% of ismCOBGateHalfSatG per U above ismCOBRelaxIOBStartU
	siteChangeISMGraceLen   = 72     // 6h (72 × 5m) post-site-change window with unattenuated ISM learning
	ismMinMult              = 0.50   // lower online ISM clamp relative to BaseISM
	ismMaxMult              = 1.80   // upper online ISM clamp relative to BaseISM (UVA0_F180_COB)
	ismMinStdFrac           = 0.22   // minimum online ISM spread relative to BaseISM (UVA0_F180_COB)
	ismRevertTauMin         = 1080.0 // OU mean-reversion time constant toward BaseISM in min (UVA0_F180_COB)

	// Causal 5-day rolling-ISM anchor constants (R1_Soft50): HandleSiteChange
	// soft-blends 50% toward RollingISM instead of hard-snapping to a stale
	// monthly BaseISM, preventing multi-day regime drift from being erased on
	// every pod swap.
	rollingISMTauMin         = 7200.0  // 5-day EWMA tracking slow physiological sensitivity drift
	rollingISMBasePullTauMin = 20160.0 // gentle 14-day pull toward BaseISM preventing unbounded drift
	rollingISMMinMult        = 0.65    // lower rollingISM clamp relative to BaseISM
	rollingISMMaxMult        = 1.50    // upper rollingISM clamp relative to BaseISM
	siteChangeRollingBlend   = 0.50    // R1_Soft50 blend weight on RollingISM at HandleSiteChange

	// 60-minute retroactive pure-ISM-freeze smoother constants (UVA0_F180_COB).
	// On dense CGM streams, trailing 30-min positive innovation + rising CGM inside
	// an active meal window triggers retroactive p=1 freezing of online ISM over the
	// preceding 60 minutes (12 × 5m ticks) with ZERO StateQgutCarb noise injection.
	retroMaxBufferSteps   = 12
	retroDetectorWindow   = 6
	retroMinObsInWindow   = 3
	retroInnovCenter      = 6.5
	retroInnovScale       = 2.5
	retroRiseCenter       = 8.0
	retroRiseScale        = 6.0
	retroEnterThreshold   = 0.50
	retroExitMaxInnov     = 2.0
	retroExitMaxRise      = 0.0
	retroMealGateCOBGrams = 10.0
	retroExitHighIOBU     = 4.0
	retroExitHighIOBInnov = -2.0
	egpMealRetainFactor   = 0.85
)

type retroStimDose struct {
	doseMg float64
	isXR   bool
}

type retroCheckpoint struct {
	preSnap         *EnKF
	step            mpc.TimeStep
	stepTime        time.Time
	activityLevel   float64
	hasAgeOverride  bool
	siteAge         float64
	sensorAge       float64
	hasWakeOverride bool
	hasWake         bool
	wakeMin         float64
	stimulants      []retroStimDose
	hasObs          bool
	obsBG           float64
	obsSource       string
	obsCtx          ObservationContext
	innov           float64
	p               int
}

func retroSigmoid(x float64) float64 {
	if x > 30 {
		return 1.0
	}
	if x < -30 {
		return 0.0
	}
	return 1.0 / (1.0 + math.Exp(-x))
}

// EnKF implements a deterministic Whitaker-Hamill Square-Root Ensemble Kalman Filter
// across 15 stratified StubbingtonModel members with separate BGM (plasma) and CGM
// (interstitial) observation operators.
type EnKF struct {
	Models            []*stubbington.StubbingtonModel
	Scratches         []*solver.ScratchBuffer
	Specs             []MemberSpec
	BaseISM              float64
	RecentInnovations    []float64
	AlcoholContextActive bool

	// Sparse-update gating bookkeeping (EnKF velocity safety plan §2).
	// The filter tracks time since the last accepted glucose measurement so a
	// single sparse fingerstick (or a long CGM gap) cannot rewrite slow
	// hidden parameters. Two clocks are maintained: exact wall-clock
	// observation timestamps when callers supply them, and a simulation-time
	// counter (advanced 5 min per PredictStep) as a fallback for
	// timeline-only callers. No real wall time is read inside the filter.
	lastObsTime    time.Time // wall time of last accepted BG observation (zero = none yet)
	hasPriorObs    bool      // any prior accepted BG observation (enables gap fallback)
	simMinSinceObs float64   // simulation minutes since last accepted observation (fallback clock)
	lastCGMObsTime time.Time // wall time of last accepted CGM observation (zero = none yet)
	hasCGM         bool      // any prior accepted CGM observation
	simMinSinceCGM float64   // simulation minutes since last accepted CGM observation
	// Last-update gating result, exposed for snapshot/velocity consumers.
	lastGapMin          float64
	lastGapKnown        bool
	lastSparse          bool
	lastSparseReason    string
	recentCGM               []CGMReadingPoint
	lastRecordedCGMTime     time.Time
	siteChangeISMGraceSteps int

	// 60-min retroactive pure-ISM-freeze smoother state (UVA0_F180_COB).
	// Left empty on Clone() so MPC rollouts and snapshots stay lightweight.
	mealDisturbanceActive bool
	inRetroReplay         bool
	retroBuf              []retroCheckpoint
	pendingStimulants     []retroStimDose
	hasAgeOverride        bool
	lastSiteAge           float64
	lastSensorAge         float64
	hasWakeOverride       bool
	lastHasWake           bool
	lastWakeMin           float64
	rollingISM            float64
}

// RollingISM returns the causal 5-day slow-drift EWMA of posterior MeanISM.
// Falls back to BaseISM (or 1.0 if unset) when uninitialized.
func (f *EnKF) RollingISM() float64 {
	if f == nil {
		return 1.0
	}
	if f.rollingISM <= 0 {
		if f.BaseISM > 0 {
			return f.BaseISM
		}
		return 1.0
	}
	return f.rollingISM
}

// updateRollingISM advances the causal 5-day rollingISM anchor after a
// non-sparse, non-replay observation assimilation step.
func (f *EnKF) updateRollingISM(dtMin float64) {
	if f == nil || dtMin <= 0 || f.inRetroReplay || len(f.Models) == 0 {
		return
	}
	baseISM := f.BaseISM
	if baseISM <= 0 {
		baseISM = 1.0
	}
	if f.rollingISM <= 0 {
		f.rollingISM = baseISM
	}
	alpha := 1.0 - math.Exp(-dtMin/rollingISMTauMin)
	f.rollingISM += alpha * (f.MeanISM() - f.rollingISM)
	pull := 1.0 - math.Exp(-dtMin/rollingISMBasePullTauMin)
	f.rollingISM += pull * (baseISM - f.rollingISM)
	lo, hi := rollingISMMinMult*baseISM, rollingISMMaxMult*baseISM
	if f.rollingISM < lo {
		f.rollingISM = lo
	} else if f.rollingISM > hi {
		f.rollingISM = hi
	}
}

// MealDisturbanceActive reports whether the filter is currently in meal-onset
// disturbance mode (p=1), freezing online ISM updates without injecting gut noise.
func (f *EnKF) MealDisturbanceActive() bool {
	if f == nil {
		return false
	}
	return f.mealDisturbanceActive
}

// AutoBasalEnabled reports whether the EnKF ensemble should model closed-loop
// automated basal (Stubbington EnableAutoBasal): the pump profile must support
// it (delivery.PumpProfile.SupportsAutoBasal) AND the existing mode rule must
// hold (CGM mode only; sparse fingerstick mode has no automation signal).
// With delivery.DefaultProfile() (SupportsAutoBasal true) this is exactly the
// historical `mode == "cgm"`.
func AutoBasalEnabled(supportsAutoBasal bool, mode string) bool {
	return supportsAutoBasal && mode == "cgm"
}

// NewEnKF initializes the 15-member ensemble around champParams and startBG.
func NewEnKF(weight, basalRate, initialTSM, startBG float64, champParams []float64, autoBasal bool) *EnKF {
	specs := DefaultEnsembleSpecs()
	if basalRate <= 0 {
		basalRate = 0.75
	}
	base := make([]float64, 23)
	copy(base, []float64{
		1.0, 1.0, 1.0, 1.0, 1.0, 0.0, 1.0, 1.0, 1.5, 1.0,
		0.01, 0.02, 0.0, 1.0, stubbington.DefaultSympGain, 1.0, 1.0, 1.0, 0.0, 0.0,
		stubbington.DefaultADawn, stubbington.DefaultAFotf, stubbington.DefaultAFotfIR,
	})
	for i := 0; i < len(champParams) && i < len(base); i++ {
		if i == 0 || i == 2 || i == 1 || i == 16 || i == 8 || i == 17 {
			if champParams[i] > 0 {
				base[i] = champParams[i]
			}
		} else {
			base[i] = champParams[i]
		}
	}

	models := make([]*stubbington.StubbingtonModel, len(specs))
	scratches := make([]*solver.ScratchBuffer, len(specs))

	for i, spec := range specs {
		sm := stubbington.NewStubbingtonModel(weight, 110.0, basalRate, initialTSM)
		memberTuning := make([]float64, len(base))
		copy(memberTuning, base)
		memberTuning[0] *= spec.ISMScale
		memberTuning[2] *= spec.EGPScale
		sm.ApplyTuning(memberTuning)
		sm.EnableAutoBasal = autoBasal
		initBG := startBG + spec.InitBGOffset
		if initBG < 40.0 {
			initBG = 40.0
		}
		sm.InjectBG(initBG)
		sm.SetEGPOffset(spec.InitEGPOffset)

		models[i] = sm
		scratches[i] = solver.NewScratchBuffer(stubbington.NumStates)
	}

	return &EnKF{
		Models:     models,
		Scratches:  scratches,
		Specs:      specs,
		BaseISM:    base[0],
		rollingISM: base[0],
	}
}

// SetAges sets initial cannula site and CGM sensor ages across all members.
func (f *EnKF) SetAges(siteAgeHours, sensorAgeHours float64) {
	f.hasAgeOverride = true
	f.lastSiteAge = siteAgeHours
	f.lastSensorAge = sensorAgeHours
	for _, sm := range f.Models {
		if siteAgeHours > 0 {
			sm.SiteAgeHours = siteAgeHours
		}
		if sensorAgeHours > 0 {
			sm.SensorAgeHours = sensorAgeHours
		}
	}
}

// SetTrailing72hBG seeds the causal 72-hour EWMA glucose (mg/dL) across all
// ensemble members for slow glucotoxicity. Passing <= 0 disables it.
func (f *EnKF) SetTrailing72hBG(bg float64) {
	if f == nil {
		return
	}
	for _, sm := range f.Models {
		if sm != nil {
			sm.SetTrailing72hBG(bg)
		}
	}
}

func (f *EnKF) updateTrailing72hBG(obsBG, dtMin float64) {
	if f == nil || f.inRetroReplay || obsBG <= 0 || dtMin <= 0 ||
		math.IsNaN(obsBG) || math.IsInf(obsBG, 0) {
		return
	}
	alpha := 1.0 - math.Exp(-dtMin/stubbington.SlowGlucotoxTauMin)
	for _, sm := range f.Models {
		if sm != nil && sm.Trailing72hBG > 0 {
			sm.Trailing72hBG += alpha * (obsBG - sm.Trailing72hBG)
		}
	}
}

// SetSensorLifeHours updates the biofouling wear-life horizon on each ensemble
// member without altering TauCGM. A non-positive value leaves the default untouched.
func (f *EnKF) SetSensorLifeHours(lifeHours float64) {
	if lifeHours <= 0 {
		return
	}
	for _, sm := range f.Models {
		sm.Sensor.LifeHours = lifeHours
	}
}

// SetAutoBasalConfig configures Omnipod 5 SmartAdjust parameters across all ensemble members.
func (f *EnKF) SetAutoBasalConfig(adaptiveBasalUHr, maxAutoBasalUHr, targetBG float64) {
	for _, sm := range f.Models {
		bg := sm.GetBG()
		sm.SetAutoBasalConfig(adaptiveBasalUHr, maxAutoBasalUHr, targetBG)
		if bg > 0 {
			sm.InjectBG(bg)
		}
	}
}

// SetAutoBasalUpsideCapMult sets the upside AutoBasal surge cap multiplier
// (relative to adaptive basal) across all ensemble members without affecting
// hypo suspension or below-target ramp-down.
func (f *EnKF) SetAutoBasalUpsideCapMult(capMult float64) {
	for _, sm := range f.Models {
		if sm == nil {
			continue
		}
		sm.AutoBasalUpsideCapMult = capMult
	}
}

// ResetSubcutaneousDepot zeros the subcutaneous insulin depot states (T1..T5,
// TLymph, and Nia) across all ensemble members, resets site age to 0, and
// modestly inflates ensemble covariance on glucose and plasma/hepatic insulin
// so the filter stops expecting phantom absorption from a leaked/occluded site.
func (f *EnKF) ResetSubcutaneousDepot() {
	if f == nil || len(f.Models) == 0 {
		return
	}

	for _, sm := range f.Models {
		if sm == nil || len(sm.State) <= stubbington.StateNia {
			continue
		}
		sm.State[stubbington.StateT1] = 0.0
		sm.State[stubbington.StateT2] = 0.0
		sm.State[stubbington.StateT3] = 0.0
		sm.State[stubbington.StateT4] = 0.0
		sm.State[stubbington.StateT5] = 0.0
		sm.State[stubbington.StateTLymph] = 0.0
		sm.State[stubbington.StateNia] = 0.0
		sm.SiteAgeHours = 0.0
	}

	n := len(f.Models)
	if n >= 2 {
		// Deterministic zero-mean symmetric template derived from member specs
		// so degenerate zero-spread states (e.g. Ip/Il in fingerstick mode) gain
		// physical ensemble covariance without shifting ensemble means.
		template := unitSymmetricTemplate(f.Specs, n)

		const inflateFactor = 1.35
		inflateWithFloor := func(stateIdx int, minVal, minStd, templateSign float64) {
			var mean float64
			for _, sm := range f.Models {
				mean += sm.State[stateIdx]
			}
			mean /= float64(n)

			var variance float64
			for _, sm := range f.Models {
				d := sm.State[stateIdx] - mean
				variance += d * d
			}
			std := math.Sqrt(variance / float64(n-1))

			if std > 1e-9 {
				targetStd := std * inflateFactor
				if targetStd < minStd {
					targetStd = minStd
				}
				scale := targetStd / std
				for _, sm := range f.Models {
					v := mean + scale*(sm.State[stateIdx]-mean)
					if v < minVal {
						v = minVal
					}
					sm.State[stateIdx] = v
				}
			} else if minStd > 0 {
				for i, sm := range f.Models {
					v := mean + templateSign*minStd*template[i]
					if v < minVal {
						v = minVal
					}
					sm.State[stateIdx] = v
				}
			}
		}

		vg := f.Models[0].Params.VG
		if vg <= 0 {
			vg = 1.88
		}
		var meanIp, meanIl float64
		for _, sm := range f.Models {
			meanIp += sm.State[stubbington.StateIp]
			meanIl += sm.State[stubbington.StateIl]
		}
		meanIp /= float64(n)
		meanIl /= float64(n)

		ipFloor := math.Max(0.15*meanIp, 0.5)
		ilFloor := math.Max(0.15*meanIl, 0.25)

		inflateWithFloor(stubbington.StateGp, 30.0*vg, 12.0*vg, +1.0)
		inflateWithFloor(stubbington.StateGt, 0.0, 10.0*vg, +1.0)
		inflateWithFloor(stubbington.StateGcgm, 30.0, 12.0, +1.0)
		inflateWithFloor(stubbington.StateIp, 0.0, ipFloor, -1.0)
		inflateWithFloor(stubbington.StateIl, 0.0, ilFloor, -1.0)
	}

	f.RecentInnovations = nil
	for _, sm := range f.Models {
		if sm != nil {
			sm.PrevBG = sm.GetBG()
		}
	}
}

// HandleSiteChange resets online ISM back to BaseISM with symmetric ±25% (1σ)
// ensemble stratification on routine infusion site changes so the EnSRF forgets
// the old pod's potency and adapts rapidly to the new pod under continuous CGM.
// Unlike ResetSubcutaneousDepot (site failure), it leaves subcutaneous depots
// and sparse-update gating clocks untouched.
func (f *EnKF) HandleSiteChange() {
	if f == nil || len(f.Models) == 0 {
		return
	}
	baseISM := f.BaseISM
	if baseISM <= 0 {
		baseISM = 1.0
	}
	minISM, maxISM := ismMinMult*baseISM, ismMaxMult*baseISM
	resetTarget := siteChangeRollingBlend*f.RollingISM() + (1.0-siteChangeRollingBlend)*baseISM
	const siteChangeISMTargetStd = 0.25

	n := len(f.Models)
	var specStd float64
	if n >= 2 {
		var specVar float64
		for i := 0; i < n && i < len(f.Specs); i++ {
			d := f.Specs[i].ISMScale - 1.0
			specVar += d * d
		}
		specStd = math.Sqrt(specVar / float64(n-1))
	}

	var fallbackTemplate []float64
	if specStd <= 1e-9 && n >= 2 {
		fallbackTemplate = unitSymmetricTemplate(f.Specs, n)
	}

	for i, sm := range f.Models {
		if sm == nil {
			continue
		}
		var v float64
		if specStd > 1e-9 {
			var dev float64
			if i < len(f.Specs) {
				dev = (f.Specs[i].ISMScale - 1.0) * (siteChangeISMTargetStd / specStd)
			}
			v = resetTarget * (1.0 + dev)
		} else if len(fallbackTemplate) == n {
			v = resetTarget * (1.0 + siteChangeISMTargetStd*fallbackTemplate[i])
		} else {
			v = resetTarget
		}
		if v < minISM {
			v = minISM
		} else if v > maxISM {
			v = maxISM
		}
		sm.SetOnlineISM(v)
		sm.SiteAgeHours = 0.0
	}

	f.RecentInnovations = nil
	f.siteChangeISMGraceSteps = siteChangeISMGraceLen
	// Never retroactively replay across a site-change ISM reset.
	f.retroBuf = nil
	f.mealDisturbanceActive = false
	f.pendingStimulants = nil
	f.hasAgeOverride = false
}

// AddStimulantDose injects a sympathomimetic dose into all ensemble members.
func (f *EnKF) AddStimulantDose(doseMg float64, isXR bool) {
	if !f.inRetroReplay {
		f.pendingStimulants = append(f.pendingStimulants, retroStimDose{doseMg: doseMg, isXR: isXR})
	}
	for _, sm := range f.Models {
		sm.AddStimulantDose(doseMg, isXR)
	}
}

// SetWakeMinutes sets or clears the daily wake-relative FOTF clock across all members.
func (f *EnKF) SetWakeMinutes(hasWake bool, minutesSinceWake float64) {
	f.hasWakeOverride = true
	f.lastHasWake = hasWake
	f.lastWakeMin = minutesSinceWake
	for _, sm := range f.Models {
		if hasWake {
			sm.SetMinutesSinceWake(minutesSinceWake)
		} else {
			sm.ClearWakeTime()
		}
	}
}

// AddCaffeineDoseAtOffset injects a caffeine intake (mg) logged elapsedMin minutes ago.
func (f *EnKF) AddCaffeineDoseAtOffset(elapsedMin, doseMg float64) {
	if doseMg <= 0 {
		return
	}
	for _, sm := range f.Models {
		sm.AddCaffeineDoseAtOffset(elapsedMin, doseMg)
	}
}

// AddAlcoholDoseAtOffset injects an ethanol intake (grams) logged elapsedMin minutes ago.
func (f *EnKF) AddAlcoholDoseAtOffset(elapsedMin, doseGrams float64) {
	if doseGrams <= 0 {
		return
	}
	for _, sm := range f.Models {
		sm.AddAlcoholDoseAtOffset(elapsedMin, doseGrams)
	}
}

// SetAlcoholContextActive sets whether an observational Alcohol context tag is active.
func (f *EnKF) SetAlcoholContextActive(active bool) {
	f.AlcoholContextActive = active
}

// ActiveAlcoholGrams returns the current active ethanol load (grams) across the ensemble.
func (f *EnKF) ActiveAlcoholGrams() float64 {
	if len(f.Models) == 0 || f.Models[0] == nil {
		return 0.0
	}
	return f.Models[0].ActiveAlcoholLoadGrams()
}

// IsAlcoholISMProtected reports whether onlineISM updates must stay frozen due to
// active ethanol (> 1.0 g) or an active Alcohol context tag.
func (f *EnKF) IsAlcoholISMProtected() bool {
	return f.ActiveAlcoholGrams() > stubbington.AlcoholActiveThresholdG || f.AlcoholContextActive
}

// PredictStep advances all ensemble members through one 5-minute timeline bucket
// and applies gentle anomaly inflation when ensemble spread is narrow (<30 mg/dL).
func (f *EnKF) PredictStep(step mpc.TimeStep, stepTime time.Time, activityLevel float64) {
	if activityLevel < 0 {
		activityLevel = 0
	} else if activityLevel > 1.0 {
		activityLevel = 1.0
	}
	if !f.inRetroReplay {
		p := 0
		if f.mealDisturbanceActive {
			p = 1
		}
		var stim []retroStimDose
		if len(f.pendingStimulants) > 0 {
			stim = make([]retroStimDose, len(f.pendingStimulants))
			copy(stim, f.pendingStimulants)
			f.pendingStimulants = f.pendingStimulants[:0]
		}
		f.retroBuf = append(f.retroBuf, retroCheckpoint{
			preSnap:         f.Clone(),
			step:            step,
			stepTime:        stepTime,
			activityLevel:   activityLevel,
			hasAgeOverride:  f.hasAgeOverride,
			siteAge:         f.lastSiteAge,
			sensorAge:       f.lastSensorAge,
			hasWakeOverride: f.hasWakeOverride,
			hasWake:         f.lastHasWake,
			wakeMin:         f.lastWakeMin,
			stimulants:      stim,
			p:               p,
		})
		if len(f.retroBuf) > retroMaxBufferSteps {
			f.retroBuf[0].preSnap = nil
			f.retroBuf = f.retroBuf[1:]
		}
	}
	f.AlcoholContextActive = step.AlcoholContextActive

	for idx, sm := range f.Models {
		spec := f.Specs[idx]
		// BasalRateUHr == 0.0 is a real pump suspension — pass it through.
		// Only negative (corrupt) rates are rejected.
		if step.BasalRateUHr >= 0 {
			sm.SetBasalRate(step.BasalRateUHr)
		}
		sm.OP5StateOverride = step.OP5BasalState
		sm.SetTimeSinceMeal(step.TimeSinceMeal)
		if !stepTime.IsZero() {
			localTS := stepTime
			if localTS.Location() == time.UTC {
				localTS = stepTime.Local()
			}
			sm.SetWallClockHour(float64(localTS.Hour()) + float64(localTS.Minute())/60.0)
		}
		sm.SetActivityLevel(activityLevel)
		if step.HasWakeTime {
			sm.SetMinutesSinceWake(step.MinutesSinceWake)
		} else {
			sm.ClearWakeTime()
		}

		if step.CarbsG > 0 || step.FatG > 0 || step.ProteinG > 0 {
			// Preserve and damp ensemble EGPOffset anomalies across meals instead of
			// wiping all 15 members to 0.0 simultaneously (AddMeal resets EGPOffset).
			prevEGP := sm.EGPOffset
			if step.HasMealFructoseShare {
				sm.SetNextMealFructoseShare(step.MealFructoseShare)
			}
			sm.AddMealWithViscosity(
				step.CarbsG*spec.CarbScale,
				step.SugarsG*spec.CarbScale,
				step.FatG*spec.CarbScale,
				step.ProteinG*spec.CarbScale,
				step.FiberG*spec.CarbScale,
				step.GlycemicIndex,
				step.MealViscosity,
				step.MealMatrixSource,
			)
			sm.EGPOffset = prevEGP * egpMealRetainFactor
		}
		if step.CaffeineMg > 0 {
			sm.AddCaffeineDose(step.CaffeineMg)
		}
		if step.AlcoholGrams > 0 {
			sm.AddAlcoholDose(step.AlcoholGrams)
		}
		if step.ActiveInsulin > 0 {
			sm.AddInsulin(step.ActiveInsulin)
		}

		for sub := 0.0; sub < 5.0; sub += 1.0 {
			if step.ExtendedInsulinUHr > 0 {
				sm.AddInsulin(step.ExtendedInsulinUHr / 60.0)
			}
			next := solver.IntegrateFast(sub, sm.GetStateVector(), 1.0, sm.EquationsInto, f.Scratches[idx])
			sm.SetStateVector(next)
			sm.AdvanceForcingClocks(1.0)
		}
	}

	if !f.IsAlcoholISMProtected() && !f.mealDisturbanceActive {
		f.revertOnlineISM(5.0)
	}
	f.applyProcessNoiseAndInflation()

	// Advance the simulation-time since-last-observation fallback clocks
	// (EnKF velocity safety plan §2). Exact wall-clock observation timestamps
	// take precedence when callers supply them via ObservationContext.
	f.simMinSinceObs += 5.0
	f.simMinSinceCGM += 5.0
	if f.siteChangeISMGraceSteps > 0 {
		f.siteChangeISMGraceSteps--
	}
}

// unitSymmetricTemplate returns a zero-mean, unit-std deterministic perturbation vector
// derived from member specs so covariance injection preserves ensemble means.
func unitSymmetricTemplate(specs []MemberSpec, n int) []float64 {
	template := make([]float64, n)
	var tMean float64
	for i := 0; i < n; i++ {
		if i < len(specs) {
			template[i] = specs[i].InitBGOffset
		}
		tMean += template[i]
	}
	tMean /= float64(n)
	var tVar float64
	for i := range template {
		template[i] -= tMean
		tVar += template[i] * template[i]
	}
	tStd := math.Sqrt(tVar / float64(n-1))
	if tStd > 1e-9 {
		for i := range template {
			template[i] /= tStd
		}
		return template
	}
	for i := range template {
		if i%2 == 0 {
			template[i] = 1.0
		} else {
			template[i] = -1.0
		}
	}
	return template
}

// ObservedCGMVelocity returns the 10-15 minute ordinary least-squares slope (mg/dL/min)
// of recent CGM observations held by the filter when CGM evidence is fresh and has >=3 points.
func (f *EnKF) ObservedCGMVelocity(now time.Time, meta *glucose.SensorMetadata) (float64, bool) {
	if f == nil || len(f.recentCGM) < 3 {
		return 0, false
	}
	if !now.IsZero() && !f.lastRecordedCGMTime.IsZero() {
		if now.Sub(f.lastRecordedCGMTime).Minutes() > 20.0*glucose.CadenceScaleOf(meta) {
			return 0, false
		}
	}
	slope, _, _, ok := ComputeCGMOLSSlope(f.recentCGM, meta)
	return slope, ok
}

// revertOnlineISM applies Ornstein-Uhlenbeck mean reversion (tau = 720 min) on
// the ensemble mean ISM toward BaseISM while preserving per-member spread.
func (f *EnKF) revertOnlineISM(dtMin float64) {
	if len(f.Models) == 0 || dtMin <= 0 {
		return
	}
	baseISM := f.BaseISM
	if baseISM <= 0 {
		baseISM = 1.0
	}
	minISM, maxISM := ismMinMult*baseISM, ismMaxMult*baseISM
	meanISM := f.MeanISM()
	decay := math.Exp(-dtMin / ismRevertTauMin)
	targetMean := baseISM + (meanISM-baseISM)*decay
	shift := targetMean - meanISM
	if math.Abs(shift) < 1e-9 {
		return
	}
	for _, sm := range f.Models {
		v := sm.Params.ISM + shift
		if v < minISM {
			v = minISM
		} else if v > maxISM {
			v = maxISM
		}
		sm.SetOnlineISM(v)
	}
}

// scaleGlucoseAnomalies scales ensemble plasma and sensor glucose spread by factor
// around their ensemble means while shifting tissue glucose Gt to preserve dGt/dt.
func (f *EnKF) scaleGlucoseAnomalies(scale float64) {
	n := len(f.Models)
	if n < 2 {
		return
	}
	var meanGp, meanGcgm float64
	for _, sm := range f.Models {
		meanGp += sm.State[stubbington.StateGp]
		meanGcgm += sm.State[stubbington.StateGcgm]
	}
	meanGp /= float64(n)
	meanGcgm /= float64(n)

	for _, sm := range f.Models {
		vg := sm.Params.VG
		if vg <= 0 {
			vg = 1.88
		}
		oldGp := sm.State[stubbington.StateGp]
		nextGp := meanGp + scale*(oldGp-meanGp)
		if nextGp < 30.0*vg {
			nextGp = 30.0 * vg
		}
		deltaGp := nextGp - oldGp
		sm.State[stubbington.StateGp] = nextGp

		if sm.Params.K2 > 0 {
			nextGt := sm.State[stubbington.StateGt] + deltaGp*sm.Params.K1/sm.Params.K2
			if nextGt < 0 {
				nextGt = 0
			}
			sm.State[stubbington.StateGt] = nextGt
		}

		nextGcgm := meanGcgm + scale*(sm.State[stubbington.StateGcgm]-meanGcgm)
		if nextGcgm < 30.0 {
			nextGcgm = 30.0
		}
		sm.State[stubbington.StateGcgm] = nextGcgm
	}
}

// seedGlucoseAnomalies injects symmetric zero-mean perturbations onto plasma,
// tissue, and interstitial glucose states when ensemble spread has collapsed.
func (f *EnKF) seedGlucoseAnomalies(targetStd float64) {
	n := len(f.Models)
	if n < 2 || targetStd <= 0 {
		return
	}
	template := unitSymmetricTemplate(f.Specs, n)
	for i, sm := range f.Models {
		vg := sm.Params.VG
		if vg <= 0 {
			vg = 1.88
		}
		deltaBG := targetStd * template[i]
		oldGp := sm.State[stubbington.StateGp]
		nextGp := oldGp + deltaBG*vg
		if nextGp < 30.0*vg {
			nextGp = 30.0 * vg
		}
		deltaGp := nextGp - oldGp
		sm.State[stubbington.StateGp] = nextGp
		if sm.Params.K2 > 0 {
			nextGt := sm.State[stubbington.StateGt] + deltaGp*sm.Params.K1/sm.Params.K2
			if nextGt < 0 {
				nextGt = 0
			}
			sm.State[stubbington.StateGt] = nextGt
		}
		nextGcgm := sm.State[stubbington.StateGcgm] + deltaBG
		if nextGcgm < 30.0 {
			nextGcgm = 30.0
		}
		sm.State[stubbington.StateGcgm] = nextGcgm
	}
}

// inflateGlucoseSpreadTo widens glucose ensemble standard deviation from
// currentStd up to targetStd while preserving ensemble means.
func (f *EnKF) inflateGlucoseSpreadTo(currentStd, targetStd float64) bool {
	if len(f.Models) < 2 || targetStd <= currentStd {
		return false
	}
	if currentStd > 1e-6 {
		f.scaleGlucoseAnomalies(targetStd / currentStd)
	} else {
		f.seedGlucoseAnomalies(targetStd)
	}
	return true
}

func (f *EnKF) applyProcessNoiseAndInflation() {
	n := len(f.Models)
	if n < 2 {
		return
	}
	var meanBG, meanIOB, meanCOB float64
	bgs := make([]float64, n)
	for i, sm := range f.Models {
		bgs[i] = sm.GetPlasmaBG()
		meanBG += bgs[i]
		meanIOB += sm.ComputeIOB()
		meanCOB += ComputeStubbingtonCOB(sm.State)
	}
	meanBG /= float64(n)
	meanIOB /= float64(n)
	meanCOB /= float64(n)

	var varBG float64
	for _, bg := range bgs {
		d := bg - meanBG
		varBG += d * d
	}
	stdBG := math.Sqrt(varBG / float64(n-1))
	const maxSpreadStd = 35.0
	const glucoseInflate = 1.05
	const glucoseInflateCap = 6.0

	// Structured additive process noise Q per 5-min step (scales with active IOB/COB)
	sigmaQ := 2.5 + 0.35*math.Min(meanIOB, 8.0) + 0.03*math.Min(meanCOB, 80.0)
	if sigmaQ > 5.0 {
		sigmaQ = 5.0
	}
	if stdBG < maxSpreadStd {
		inflatedStd := stdBG
		if inflatedStd < glucoseInflateCap {
			inflatedStd = math.Min(glucoseInflateCap, inflatedStd*glucoseInflate)
		}
		targetStd := math.Min(maxSpreadStd, math.Sqrt(inflatedStd*inflatedStd+sigmaQ*sigmaQ))
		if stdBG > 1e-6 {
			f.scaleGlucoseAnomalies(targetStd / stdBG)
		} else {
			f.seedGlucoseAnomalies(targetStd)
		}
	}

	// Ensure interstitial StateGcgm retains a minimum process-noise spread floor
	// (>= sigmaQ) even when TauCGM damping + dense CGM updates compress it.
	minGcgmStd := sigmaQ
	var meanGcgm float64
	for _, sm := range f.Models {
		meanGcgm += sm.State[stubbington.StateGcgm]
	}
	meanGcgm /= float64(n)
	var varGcgm float64
	for _, sm := range f.Models {
		d := sm.State[stubbington.StateGcgm] - meanGcgm
		varGcgm += d * d
	}
	stdGcgm := math.Sqrt(varGcgm / float64(n-1))
	if stdGcgm < minGcgmStd {
		if stdGcgm > 1e-6 {
			scale := minGcgmStd / stdGcgm
			for _, sm := range f.Models {
				v := meanGcgm + scale*(sm.State[stubbington.StateGcgm]-meanGcgm)
				if v < 30.0 {
					v = 30.0
				}
				sm.State[stubbington.StateGcgm] = v
			}
		} else {
			template := unitSymmetricTemplate(f.Specs, n)
			for i, sm := range f.Models {
				v := meanGcgm + minGcgmStd*template[i]
				if v < 30.0 {
					v = 30.0
				}
				sm.State[stubbington.StateGcgm] = v
			}
		}
	}

	if stdBG >= maxSpreadStd {
		return
	}

	const inflate = 1.02
	var meanEGP float64
	for _, sm := range f.Models {
		meanEGP += sm.EGPOffset
	}
	meanEGP /= float64(n)
	for _, sm := range f.Models {
		v := meanEGP + inflate*(sm.EGPOffset-meanEGP)
		if v < -1.0 {
			v = -1.0
		} else if v > 1.5 {
			v = 1.5
		}
		sm.EGPOffset = v
	}

	if !f.IsAlcoholISMProtected() && !f.mealDisturbanceActive {
		baseISM := f.BaseISM
		if baseISM <= 0 {
			baseISM = 1.0
		}
		minISM, maxISM := ismMinMult*baseISM, ismMaxMult*baseISM
		meanISM := f.MeanISM()
		for _, sm := range f.Models {
			v := meanISM + inflate*(sm.Params.ISM-meanISM)
			if v < minISM {
				v = minISM
			} else if v > maxISM {
				v = maxISM
			}
			sm.SetOnlineISM(v)
		}
	}
}

// ObservationDiagnostics records pre-update forecast statistics and post-update
// assimilation metrics for a single BG observation.
type ObservationDiagnostics struct {
	ObsBG      float64 // Measured BG (mg/dL)
	Source     string  // "fingerstick" or "cgm"
	PriorMean  float64 // Pre-update ensemble mean h(x)
	PriorStd   float64 // Pre-update ensemble std sqrt(P_yy)
	PriorP10   float64 // Pre-update 10th-percentile BG (matching Summary)
	PriorP90   float64 // Pre-update 90th-percentile BG (matching Summary)
	ObsSigma   float64 // Measurement noise std sqrt(R)
	TotalStd   float64 // Predictive innovation std sqrt(P_yy + R)
	Innovation float64 // ObsBG - PriorMean
	NIS        float64 // Normalized Innovation Squared = Innovation^2 / (P_yy + R)
	Inflated   bool    // True if NIS-adaptive glucose covariance inflation fired
	PostMean   float64 // Post-update ensemble mean h(x)
	PostStd    float64 // Post-update ensemble std
	InP10P90   bool    // PriorP10 <= ObsBG <= PriorP90
	InPred80   bool    // |Innovation| <= 1.2815515655446004 * TotalStd
	BelowP10   bool    // ObsBG < PriorP10
	AboveP90   bool    // ObsBG > PriorP90

	// Sparse-update gating diagnostics (additive; EnKF velocity safety plan §3).
	GapMin        float64 // Minutes since the previous accepted BG observation (0 when unknown/first)
	GapKnown      bool    // Whether GapMin reflects real timing evidence
	SparseGated   bool    // Hidden-state gains were frozen for this update
	SparseReason  string  // "fingerstick_only" or "long_gap" when SparseGated
	PreISM        float64 // Ensemble mean online ISM before the update
	PostISM       float64 // Ensemble mean online ISM after the update
	PreEGPOffset        float64 // Ensemble mean EGP offset before the update
	PostEGPOffset       float64 // Ensemble mean EGP offset after the update
	AlcoholISMProtected bool    // onlineISM update frozen due to active ethanol or alcohol tag
}

// ObservationContext carries exact timing and stream-mode context for one BG
// observation so the filter can gate hidden-state updates on sparse evidence
// (EnKF velocity safety plan §2). Zero values are safe: the filter falls back
// to its internal simulation-time clock and causal stream classification.
type ObservationContext struct {
	// ObsTime is the exact observation timestamp. Zero means unknown; the
	// filter then falls back to its simulation-time since-last-observation
	// counter (advanced 5 minutes per PredictStep).
	ObsTime time.Time
	// FingerstickOnly explicitly marks the caller's stream as fingerstick-only
	// (e.g. a known standalone meter stream). For fingerstick observations it
	// wins over the filter's causal stream classification.
	FingerstickOnly bool
	// Meta supplies optional sensor characteristics (Kind, NoiseFloor,
	// NoiseRel, CadenceMin). When nil, Kind is derived via
	// glucose.NormalizeSource(source) and observation noise defaults to
	// glucose.DefaultCGM() / glucose.DefaultBGM().
	Meta *glucose.SensorMetadata
}

// resolveObservationMeta normalizes a reading's stored source string and
// optional SensorMetadata into its resolved Kind, CensorSide, and effective
// SensorMetadata (falling back to glucose.DefaultBGM() / glucose.DefaultCGM()
// when Meta is nil or omits noise parameters).
func resolveObservationMeta(source string, meta *glucose.SensorMetadata) (glucose.Kind, glucose.CensorSide, glucose.SensorMetadata) {
	kind, censor := glucose.NormalizeSource(source)
	if meta == nil {
		if kind == glucose.KindBGM {
			return kind, censor, glucose.DefaultBGM()
		}
		return kind, censor, glucose.DefaultCGM()
	}
	resolvedKind := meta.Kind
	if resolvedKind == "" {
		resolvedKind = kind
	}
	resolvedMeta := *meta
	resolvedMeta.Kind = resolvedKind
	if resolvedMeta.NoiseFloor <= 0 && resolvedMeta.NoiseRel <= 0 {
		var def glucose.SensorMetadata
		if resolvedKind == glucose.KindBGM {
			def = glucose.DefaultBGM()
		} else {
			def = glucose.DefaultCGM()
		}
		resolvedMeta.NoiseFloor = def.NoiseFloor
		resolvedMeta.NoiseRel = def.NoiseRel
	}
	return resolvedKind, censor, resolvedMeta
}

// AssimilateObservation performs a deterministic Whitaker-Hamill scalar EnSRF update
// using distinct observation operators and measurement error variances for fingerstick BGM vs CGM.
func (f *EnKF) AssimilateObservation(obsBG float64, source string) {
	_ = f.AssimilateObservationWithContext(obsBG, source, ObservationContext{})
}

// AssimilateObservationWithDiagnostics performs a deterministic Whitaker-Hamill scalar EnSRF
// update and returns pre-update forecast calibration and post-update state diagnostics.
func (f *EnKF) AssimilateObservationWithDiagnostics(obsBG float64, source string) ObservationDiagnostics {
	return f.AssimilateObservationWithContext(obsBG, source, ObservationContext{})
}

// AssimilateObservationWithContext performs a deterministic Whitaker-Hamill scalar
// EnSRF update with observation timing context and returns pre-update forecast
// calibration and post-update state diagnostics. When the observation is sparse
// (fingerstick-only stream, or an inter-observation gap > 30 minutes), the
// glucose compartment still assimilates the measurement, but all hidden-state
// gains (insulin action X/Xs, gut carb pool, EGP offset, online ISM) and their
// postprocessors are frozen exactly across the update, so a single 20-40 mg/dL
// drift over a long gap cannot slash ISM or spike EGP (plan §3).
func (f *EnKF) AssimilateObservationWithContext(obsBG float64, source string, ctx ObservationContext) ObservationDiagnostics {
	diag := ObservationDiagnostics{
		ObsBG:  obsBG,
		Source: source,
	}
	if obsBG <= 0 || len(f.Models) < 2 {
		if !f.inRetroReplay && !diag.SparseGated {
		f.updateRollingISM(5.0)
	}
	return diag
	}
	n := len(f.Models)
	obsKind, _, obsMeta := resolveObservationMeta(source, ctx.Meta)
	isFingerstick := obsKind == glucose.KindBGM

	// --- Sparse-update gating (EnKF velocity safety plan §2/§3) ---
	// Compute the inter-observation gap BEFORE any gain application. Exact
	// wall-clock timestamps win; the simulation-time counter is the fallback
	// for timeline-only callers. The first observation has no measured
	// interval: the gap stays unknown rather than inventing one.
	gapMin, gapKnown := 0.0, false
	if f.hasPriorObs {
		if !f.lastObsTime.IsZero() && !ctx.ObsTime.IsZero() {
			gapMin = ctx.ObsTime.Sub(f.lastObsTime).Minutes()
			if gapMin < 0 {
				gapMin = 0
			}
			gapKnown = true
		} else {
			gapMin = f.simMinSinceObs
			gapKnown = true
		}
	}

	// Causal fingerstick-only stream classification: a fingerstick with no
	// accepted CGM evidence in the preceding 20 minutes is treated as
	// fingerstick-only; one amid an established fresh CGM stream is
	// mixed-mode and only gap-gated. An explicit caller hint wins.
	minsSinceCGM := math.Inf(1)
	if f.hasCGM {
		if !f.lastCGMObsTime.IsZero() && !ctx.ObsTime.IsZero() {
			minsSinceCGM = ctx.ObsTime.Sub(f.lastCGMObsTime).Minutes()
			if minsSinceCGM < 0 {
				minsSinceCGM = 0
			}
		} else {
			minsSinceCGM = f.simMinSinceCGM
		}
	}
	// Cadence-aware thresholds (plan step 3.5): the 20-min CGM freshness and
	// 30-min long-gap windows scale with SensorMetadata.CadenceMin (only
	// slower-than-5-min feeds widen them). ctx.Meta == nil => scale exactly 1.0.
	cadenceScale := glucose.CadenceScaleOf(ctx.Meta)
	dtSinceLastBG := f.simMinSinceCGM
	if gapKnown {
		dtSinceLastBG = gapMin
	}
	postCGMGap := !isFingerstick && dtSinceLastBG > 30.0*cadenceScale
	fingerstickOnly := isFingerstick && (ctx.FingerstickOnly || minsSinceCGM > 20.0*cadenceScale)

	sparse := fingerstickOnly || (gapKnown && gapMin > 30.0*cadenceScale)
	sparseReason := ""
	if fingerstickOnly {
		sparseReason = "fingerstick_only"
	} else if sparse {
		sparseReason = "long_gap"
	}

	// Accept the observation: reset the fallback clock and record timing
	// metadata. Excluded/rejected readings never reach this point; a depot
	// reset does not touch the observation clock.
	f.hasPriorObs = true
	f.simMinSinceObs = 0
	if !ctx.ObsTime.IsZero() {
		f.lastObsTime = ctx.ObsTime
	}
	if !isFingerstick {
		simGapCGM := f.simMinSinceCGM
		f.hasCGM = true
		f.simMinSinceCGM = 0
		pointTime := ctx.ObsTime
		if pointTime.IsZero() {
			if !f.lastRecordedCGMTime.IsZero() {
				pointTime = f.lastRecordedCGMTime.Add(time.Duration(math.Round(simGapCGM*60)) * time.Second)
			} else {
				pointTime = time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC)
			}
		}
		if !ctx.ObsTime.IsZero() {
			f.lastCGMObsTime = ctx.ObsTime
		}
		f.lastRecordedCGMTime = pointTime
		if len(f.recentCGM) > 0 && pointTime.Equal(f.recentCGM[len(f.recentCGM)-1].Time) {
			f.recentCGM[len(f.recentCGM)-1].BG = obsBG
		} else {
			f.recentCGM = append(f.recentCGM, CGMReadingPoint{Time: pointTime, BG: obsBG})
		}
		keepCutoff := pointTime.Add(-time.Duration(math.Round(45.0*cadenceScale*60)) * time.Second)
		trimmed := f.recentCGM[:0]
		for _, pt := range f.recentCGM {
			if !pt.Time.Before(keepCutoff) {
				trimmed = append(trimmed, pt)
			}
		}
		if len(trimmed) > 24 {
			trimmed = trimmed[len(trimmed)-24:]
		}
		f.recentCGM = trimmed
	}
	f.lastGapMin = gapMin
	f.lastGapKnown = gapKnown
	f.lastSparse = sparse
	f.lastSparseReason = sparseReason

	alcoholISMProtected := f.IsAlcoholISMProtected()
	diag.GapMin = gapMin
	diag.GapKnown = gapKnown
	diag.SparseGated = sparse
	diag.SparseReason = sparseReason
	diag.AlcoholISMProtected = alcoholISMProtected
	diag.PreISM = f.MeanISM()
	diag.PreEGPOffset = f.MeanEGPOffset()

	// 1. Predicted observations y_f[i] = h(x_i)
	h := make([]float64, n)
	dh := make([]float64, n)
	computeObsStats := func() (hMean, pyy float64) {
		for i, sm := range f.Models {
			if isFingerstick {
				h[i] = sm.GetPlasmaBG()
			} else {
				h[i] = sm.GetBG()
			}
			hMean += h[i]
		}
		hMean /= float64(n)
		for i := 0; i < n; i++ {
			dh[i] = h[i] - hMean
			pyy += dh[i] * dh[i]
		}
		pyy /= float64(n - 1)
		return hMean, pyy
	}
	hMean, pyy := computeObsStats()

	// Measurement noise variance R
	sigmaObs := obsMeta.NoiseSigma(obsBG)
	R := sigmaObs * sigmaObs
	S := pyy + R

	sortedH := make([]float64, n)
	for i := 0; i < n; i++ {
		v := h[i]
		if v < 30.0 {
			v = 30.0
		}
		sortedH[i] = v
	}
	sort.Float64s(sortedH)
	lowIdx := 1
	highIdx := n - 2
	if n < 4 {
		lowIdx = 0
		highIdx = n - 1
	}
	priorP10 := sortedH[lowIdx]
	priorP90 := sortedH[highIdx]

	innov := obsBG - hMean
	diag.PriorMean = hMean
	diag.PriorStd = math.Sqrt(math.Max(0.0, pyy))
	diag.PriorP10 = priorP10
	diag.PriorP90 = priorP90
	diag.ObsSigma = sigmaObs
	diag.TotalStd = math.Sqrt(math.Max(0.0, S))
	diag.Innovation = innov
	diag.InP10P90 = obsBG >= priorP10 && obsBG <= priorP90
	diag.BelowP10 = obsBG < priorP10
	diag.AboveP90 = obsBG > priorP90

	// One-sided Dexcom [40, 400] boundary censoring (parity with map_system_id.go):
	// skip measurement innovations when the ensemble mean already satisfies the
	// saturated ceiling/floor, while retaining full innovation inside (40, 400).
	if !isFingerstick && ((obsBG >= dexcomSensorCeilingMgDl && hMean >= dexcomSensorCeilingMgDl) ||
		(obsBG <= dexcomSensorFloorMgDl && hMean <= dexcomSensorFloorMgDl)) {
		diag.Innovation = 0
		diag.PostMean = hMean
		diag.PostStd = diag.PriorStd
		if !f.inRetroReplay && !diag.SparseGated {
			f.updateRollingISM(5.0)
			f.updateTrailing72hBG(obsBG, 5.0)
		}
		return diag
	}
	if S <= 1e-9 {
		diag.PostMean = hMean
		diag.PostStd = diag.PriorStd
		if !f.inRetroReplay && !diag.SparseGated {
			f.updateRollingISM(5.0)
			f.updateTrailing72hBG(obsBG, 5.0)
		}
		return diag
	}

	nis := (innov * innov) / S
	diag.NIS = nis
	diag.InPred80 = math.Abs(innov) <= 1.2815515655446004*diag.TotalStd

	// Preserve pre-inflation observation anomalies & innovation stats for parameter updates
	// (EGPOffset, ISM) so glucose-only NIS inflation does not suppress insulin-resistance learning.
	dhRaw := make([]float64, n)
	copy(dhRaw, dh)
	sRaw := S
	innovRaw := innov
	alphaRaw := 1.0 / (1.0 + math.Sqrt(R/sRaw))

	// Glucose-only covariance inflation (parameter updates keep dhRaw/sRaw/alphaRaw):
	//  1. Post-gap CGM recovery: after a >30 min CGM gap (scaled by cadence),
	//     re-inflate glucose spread around prior mean so the first live sensor
	//     reading snaps the filter instead of blending a stale open-loop drift.
	//  2. Innovation-adaptive inflation (NIS > 4.0 = >2-sigma surprise) for both
	//     fingerstick and CGM observations.
	//  3. Persistent same-sign CGM lag inflation: when 3+ consecutive CGM
	//     residuals share the same sign with |innov| > 6 mg/dL, widen glucose
	//     spread so the ensemble tracks rapid unmodeled rises/falls cleanly.
	if postCGMGap {
		priorStd := math.Sqrt(math.Max(0.0, pyy))
		targetStd := math.Min(100.0, math.Max(priorStd, 3.5*sigmaObs))
		if f.inflateGlucoseSpreadTo(priorStd, targetStd) {
			diag.Inflated = true
			hMean, pyy = computeObsStats()
			S = pyy + R
			innov = obsBG - hMean
		}
		f.RecentInnovations = nil
	} else if nis > 4.0 && pyy > 1e-9 {
		gamma := (innov*innov - R) / pyy
		maxGamma := (45.0 * 45.0) / pyy
		if gamma > maxGamma {
			gamma = maxGamma
		}
		if gamma > 1.0 {
			diag.Inflated = true
			f.scaleGlucoseAnomalies(math.Sqrt(gamma))
			hMean, pyy = computeObsStats()
			S = pyy + R
			innov = obsBG - hMean
		}
	}
	if !isFingerstick && !postCGMGap && len(f.RecentInnovations) >= 2 && math.Abs(innov) > 9.0 {
		prev1 := f.RecentInnovations[len(f.RecentInnovations)-1]
		prev2 := f.RecentInnovations[len(f.RecentInnovations)-2]
		if (innov > 0 && prev1 > 4.0 && prev2 > 4.0) || (innov < 0 && prev1 < -4.0 && prev2 < -4.0) {
			curStd := math.Sqrt(math.Max(0.0, pyy))
			targetStd := math.Min(35.0, math.Max(1.6*math.Abs(innov), 1.25*sigmaObs))
			if f.inflateGlucoseSpreadTo(curStd, targetStd) {
				diag.Inflated = true
				hMean, pyy = computeObsStats()
				S = pyy + R
				innov = obsBG - hMean
			}
		}
	}

	f.RecentInnovations = append(f.RecentInnovations, innov)
	if len(f.RecentInnovations) > 12 {
		f.RecentInnovations = f.RecentInnovations[len(f.RecentInnovations)-12:]
	}
	// Whitaker-Hamill EnSRF square-root contraction factor
	alpha := 1.0 / (1.0 + math.Sqrt(R/S))

	// Helper to update any scalar across members using specified observation stats
	updateVarWithStats := func(dhUse []float64, sUse, innovUse, alphaUse float64, get func(i int) float64, set func(i int, v float64)) {
		vals := make([]float64, n)
		var mean float64
		for i := 0; i < n; i++ {
			vals[i] = get(i)
			mean += vals[i]
		}
		mean /= float64(n)

		var psy float64
		for i := 0; i < n; i++ {
			psy += (vals[i] - mean) * dhUse[i]
		}
		psy /= float64(n - 1)

		kalman := psy / sUse
		postMean := mean + kalman*innovUse
		for i := 0; i < n; i++ {
			anom := vals[i] - mean
			set(i, postMean+anom-alphaUse*kalman*dhUse[i])
		}
	}

	updateStateIdx := func(stateIdx int, minVal float64) {
		updateVarWithStats(
			dh, S, innov, alpha,
			func(i int) float64 { return f.Models[i].State[stateIdx] },
			func(i int, v float64) {
				if v < minVal {
					v = minVal
				}
				f.Models[i].State[stateIdx] = v
			},
		)
	}

	var preMeanX float64
	for _, sm := range f.Models {
		preMeanX += sm.State[stubbington.StateX]
	}
	preMeanX /= float64(n)

	// Update augmented plant + drift state variables
	vg := f.Models[0].Params.VG
	if sparse {
		// Sparse-only coherent glucose level correction (plan §3): update
		// plasma with its existing scalar gain, then translate tissue glucose
		// by the actual plasma-mass correction times K1/K2 (mirroring the
		// glucose anomaly translation in scaleGlucoseAnomalies) so the nominal
		// plasma<->tissue exchange impulse cancels. The independent tissue
		// cross-gain is NOT applied; the sensor compartment still assimilates
		// the measurement.
		preGp := make([]float64, n)
		preGt := make([]float64, n)
		for i := range preGp {
			preGp[i] = f.Models[i].State[stubbington.StateGp]
			preGt[i] = f.Models[i].State[stubbington.StateGt]
		}
		updateStateIdx(stubbington.StateGp, 30.0*vg)
		for i, sm := range f.Models {
			deltaGp := sm.State[stubbington.StateGp] - preGp[i]
			if sm.Params.K2 > 0 {
				nextGt := preGt[i] + deltaGp*sm.Params.K1/sm.Params.K2
				if nextGt < 0 {
					nextGt = 0
				}
				sm.State[stubbington.StateGt] = nextGt
			}
		}
		updateStateIdx(stubbington.StateGcgm, 30.0)
	} else {
		updateStateIdx(stubbington.StateGp, 30.0*vg)
		updateStateIdx(stubbington.StateGt, 0.0)
		updateStateIdx(stubbington.StateGcgm, 30.0)
	}
	if isFingerstick {
		for _, sm := range f.Models {
			pbg := sm.GetPlasmaBG()
			if pbg < 30.0 {
				pbg = 30.0
			}
			sm.State[stubbington.StateGcgm] = pbg
		}
	}
	for _, sm := range f.Models {
		if sm != nil {
			sm.UpdateLatestCGMHistorySample(sm.State[stubbington.StateGcgm])
		}
	}
	if !sparse {
		// Dense update: keep the existing EnSRF arithmetic and operation
		// ordering intact, including parameter learning, ISM limits, and
		// covariance floors. Under sparse updates every hidden-state gain
		// below (insulin action X/Xs, gut carb pool, EGP offset, online ISM)
		// and every spread-floor postprocessor is skipped so a frozen
		// parameter cannot still change member-by-member (plan §3).
		updateStateIdx(stubbington.StateX, 0.0)
		updateStateIdx(stubbington.StateXs, 0.0)

		var qgutMean float64
		for _, sm := range f.Models {
			qgutMean += sm.State[stubbington.StateQgutCarb]
		}
		qgutMean /= float64(n)
		if qgutMean > 100.0 {
			updateStateIdx(stubbington.StateQgutCarb, 0.0)
		}

		updateVarWithStats(
			dhRaw, sRaw, innovRaw, alphaRaw,
			func(i int) float64 { return f.Models[i].EGPOffset },
			func(i int, v float64) {
				if v < -1.0 {
					v = -1.0
				} else if v > 1.5 {
					v = 1.5
				}
				f.Models[i].EGPOffset = v
			},
		)

		if !alcoholISMProtected && !f.mealDisturbanceActive {
			baseISM := f.BaseISM
			if baseISM <= 0 {
				baseISM = 1.0
			}
			minISM, maxISM := ismMinMult*baseISM, ismMaxMult*baseISM
			preISMMean := f.MeanISM()
			// Sign-safe Kalman update: physically, higher ISM can only lower BG,
			// so positive sample cov(ISM, h) is Monte-Carlo noise and must be
			// clamped to 0 to keep K_ISM <= 0 always (prevents backward dISM < 0
			// steps on negative CGM innovations).
			{
				vals := make([]float64, n)
				var mean float64
				for i := 0; i < n; i++ {
					vals[i] = f.Models[i].Params.ISM
					mean += vals[i]
				}
				mean /= float64(n)
				var psy float64
				for i := 0; i < n; i++ {
					psy += (vals[i] - mean) * dhRaw[i]
				}
				psy /= float64(n - 1)
				if psy > 0 {
					psy = 0
				}
				kalman := psy / sRaw
				postMean := mean + kalman*innovRaw
				for i := 0; i < n; i++ {
					anom := vals[i] - mean
					v := postMean + anom - alphaRaw*kalman*dhRaw[i]
					if v < minISM {
						v = minISM
					} else if v > maxISM {
						v = maxISM
					}
					f.Models[i].SetOnlineISM(v)
				}
			}
			// Observability-gated ISM shift cap: allow stronger adaptation when active bolus
			// insulin action (StateX >= 30) makes ISM identifiable; tighter cap near basal.
			maxISMShift := 0.20 * baseISM
			if preMeanX >= 30.0 {
				maxISMShift = 0.45 * baseISM
			}
			postISMMean := f.MeanISM()
			delta := postISMMean - preISMMean
			var sumIOB float64
			for _, sm := range f.Models {
				sumIOB += sm.ComputeIOB()
			}
			meanIOB := sumIOB / float64(n)
			// On established pods, attenuate online ISM shifts when significant active
			// COB is present so transient meal/gut mismatches do not masquerade as
			// insulin resistance shifts. Relax smoothly when active bolus IOB is
			// elevated (>1.50U) so ISM can recover and adapt upward during meal boluses.
			// Bypass during the 6h post-site-change grace window so fresh pods converge
			// rapidly even across meals.
			if f.siteChangeISMGraceSteps == 0 && ismCOBGateHalfSatG > 0 {
				var sumCOB float64
				for _, sm := range f.Models {
					sumCOB += (sm.State[stubbington.StateQsto1Carb] + sm.State[stubbington.StateQsto1_Antrum] +
						sm.State[stubbington.StateQsto2Carb] + sm.State[stubbington.StateQsto_LipidBound] +
						sm.State[stubbington.StateQstoLiqCarb] + sm.State[stubbington.StateQstoLiq2Carb] +
						sm.State[stubbington.StateQgutCarb]) / 1000.0
				}
				meanCOB := sumCOB / float64(n)
				effCOBHalfSat := ismCOBGateHalfSatG
				if meanIOB > ismCOBRelaxIOBStartU {
					effCOBHalfSat = ismCOBGateHalfSatG * (1.0 + ismCOBRelaxSlopePerU*(meanIOB-ismCOBRelaxIOBStartU))
				}
				ratio := meanCOB / effCOBHalfSat
				gate := 1.0 / (1.0 + ratio*ratio)
				adj := delta*gate - delta
				for _, sm := range f.Models {
					v := sm.Params.ISM + adj
					if v < minISM {
						v = minISM
					} else if v > maxISM {
						v = maxISM
					}
					sm.SetOnlineISM(v)
				}
				delta = f.MeanISM() - preISMMean
			}
			// Smooth low-IOB observability gate: taper online ISM updates toward zero
			// when active bolus IOB is negligible so fasting/zero-insulin carb rises
			// cannot collapse ISM (EGPOffset remains active to absorb low-IOB drift).
			if ismIOBGateHalfSatU > 0 {
				iob := math.Max(0.0, meanIOB)
				iob2 := iob * iob
				hs2 := ismIOBGateHalfSatU * ismIOBGateHalfSatU
				iobGate := iob2 / (iob2 + hs2)
				adj := delta*iobGate - delta
				for _, sm := range f.Models {
					v := sm.Params.ISM + adj
					if v < minISM {
						v = minISM
					} else if v > maxISM {
						v = maxISM
					}
					sm.SetOnlineISM(v)
				}
				delta = f.MeanISM() - preISMMean
			}
			// Smooth active-X observability gate: taper online ISM updates toward
			// zero when interstitial insulin action X is near 0 so freshly delivered
			// boluses (IOB > 0, X ≈ 0) cannot fire noisy ISM updates before X rises.
			if ismXGateHalfSatPmolL > 0 {
				xPos := math.Max(0.0, preMeanX)
				xGate := xPos / (xPos + ismXGateHalfSatPmolL)
				adj := delta*xGate - delta
				for _, sm := range f.Models {
					v := sm.Params.ISM + adj
					if v < minISM {
						v = minISM
					} else if v > maxISM {
						v = maxISM
					}
					sm.SetOnlineISM(v)
				}
				delta = f.MeanISM() - preISMMean
			}
			if math.Abs(delta) > maxISMShift {
				clampedDelta := maxISMShift
				if delta < 0 {
					clampedDelta = -maxISMShift
				}
				adj := clampedDelta - delta
				for _, sm := range f.Models {
					v := sm.Params.ISM + adj
					if v < minISM {
						v = minISM
					} else if v > maxISM {
						v = maxISM
					}
					sm.SetOnlineISM(v)
				}
			}
		}

		// Maintain minimum EGPOffset anomaly spread (>= 0.06 mg/kg/min, widened to 0.12 on >3-sigma fingerstick surprise)
		var egpMean float64
		for _, sm := range f.Models {
			egpMean += sm.EGPOffset
		}
		egpMean /= float64(n)
		var egpVar float64
		for _, sm := range f.Models {
			d := sm.EGPOffset - egpMean
			egpVar += d * d
		}
		egpStd := math.Sqrt(egpVar / float64(n-1))
		minEGPStd := 0.06
		if isFingerstick && nis > 9.0 {
			minEGPStd = 0.12
		}
		if egpStd < minEGPStd {
			if egpStd > 1e-9 {
				scale := minEGPStd / egpStd
				for _, sm := range f.Models {
					v := egpMean + (sm.EGPOffset-egpMean)*scale
					if v < -1.0 {
						v = -1.0
					} else if v > 1.5 {
						v = 1.5
					}
					sm.EGPOffset = v
				}
			} else {
				for i, sm := range f.Models {
					v := egpMean + f.Specs[i].InitEGPOffset*0.4
					if v < -1.0 {
						v = -1.0
					} else if v > 1.5 {
						v = 1.5
					}
					sm.EGPOffset = v
				}
			}
		}

		// Maintain minimum online ISM spread so ensemble can continue adapting when insulin resistance shifts
		if !alcoholISMProtected && !f.mealDisturbanceActive {
			baseISM := f.BaseISM
			if baseISM <= 0 {
				baseISM = 1.0
			}
			minISM, maxISM := ismMinMult*baseISM, ismMaxMult*baseISM
			ismMean := f.MeanISM()
			var ismVar float64
			for _, sm := range f.Models {
				d := sm.Params.ISM - ismMean
				ismVar += d * d
			}
			ismStd := math.Sqrt(ismVar / float64(n-1))
			minISMStd := ismMinStdFrac * baseISM
			if ismStd < minISMStd {
				if ismStd > 1e-9 {
					scale := minISMStd / ismStd
					for _, sm := range f.Models {
						v := ismMean + (sm.Params.ISM-ismMean)*scale
						if v < minISM {
							v = minISM
						} else if v > maxISM {
							v = maxISM
						}
						sm.SetOnlineISM(v)
					}
				} else {
					for i, sm := range f.Models {
						v := ismMean + (f.Specs[i].ISMScale-1.0)*0.5*baseISM
						if v < minISM {
							v = minISM
						} else if v > maxISM {
							v = maxISM
						}
						sm.SetOnlineISM(v)
					}
				}
			}
		}
	} // end dense (!sparse) hidden-state update

	// Keep PrevBG synchronized cleanly
	for _, sm := range f.Models {
		sm.PrevBG = sm.GetBG()
	}

	postMean, postPyy := computeObsStats()
	diag.PostMean = postMean
	diag.PostStd = math.Sqrt(math.Max(0.0, postPyy))
	diag.PostISM = f.MeanISM()
	diag.PostEGPOffset = f.MeanEGPOffset()

	// 60-min retroactive pure-ISM-freeze switching on dense CGM streams (UVA0_F180_COB).
	if !f.inRetroReplay && len(f.retroBuf) > 0 {
		tail := &f.retroBuf[len(f.retroBuf)-1]
		tail.hasObs = true
		tail.obsBG = obsBG
		tail.obsSource = source
		tail.obsCtx = ctx
		tail.innov = diag.Innovation

		if obsKind == glucose.KindCGM && !sparse && obsBG > 0 && obsBG < dexcomSensorCeilingMgDl {
			startInn := len(f.retroBuf) - retroDetectorWindow
			if startInn < 0 {
				startInn = 0
			}
			var sumInn, obsOld float64
			var cntInn int
			for j := startInn; j < len(f.retroBuf); j++ {
				cp := f.retroBuf[j]
				if cp.hasObs && cp.obsBG > 0 && cp.obsBG < dexcomSensorCeilingMgDl {
					if obsOld == 0 {
						obsOld = cp.obsBG
					}
					sumInn += cp.innov
					cntInn++
				}
			}
			if cntInn >= retroMinObsInWindow && obsOld > 0 {
				meanInn := sumInn / float64(cntInn)
				dBG30 := obsBG - obsOld
				piDist := retroSigmoid((meanInn-retroInnovCenter)/retroInnovScale) *
					retroSigmoid((dBG30-retroRiseCenter)/retroRiseScale)
				_, _, _, _, meanCOB := f.Summary("cgm")
				inMealCtx := meanCOB > retroMealGateCOBGrams
				if !f.mealDisturbanceActive && piDist >= retroEnterThreshold && inMealCtx {
					return f.replayRetroactiveMealFreeze()
				} else if f.mealDisturbanceActive {
					highIOBDrop := false
					if diag.Innovation <= retroExitHighIOBInnov {
						var sumIOB float64
						for _, sm := range f.Models {
							sumIOB += sm.ComputeIOB()
						}
						highIOBDrop = (sumIOB / float64(len(f.Models))) >= retroExitHighIOBU
					}
					if meanInn <= retroExitMaxInnov || dBG30 <= retroExitMaxRise || highIOBDrop {
						f.mealDisturbanceActive = false
					}
				}
			}
		}
	}
	if !f.inRetroReplay && !diag.SparseGated {
		f.updateRollingISM(5.0)
		f.updateTrailing72hBG(obsBG, 5.0)
	}
	return diag
}

// replayRetroactiveMealFreeze retroactively sets p=1 across the rolling 60-minute
// checkpoint buffer and deterministically replays from the oldest checkpoint with
// online ISM frozen and zero StateQgutCarb noise injection.
func (f *EnKF) replayRetroactiveMealFreeze() ObservationDiagnostics {
	for j := range f.retroBuf {
		f.retroBuf[j].p = 1
	}
	if f.retroBuf[0].preSnap == nil {
		f.mealDisturbanceActive = true
		return ObservationDiagnostics{}
	}
	f.restoreFromSnapshot(f.retroBuf[0].preSnap.Clone())
	f.inRetroReplay = true
	var lastDiag ObservationDiagnostics
	for j := range f.retroBuf {
		f.retroBuf[j].preSnap = f.Clone()
		cp := &f.retroBuf[j]
		if cp.hasAgeOverride {
			f.SetAges(cp.siteAge, cp.sensorAge)
		}
		if cp.hasWakeOverride {
			f.SetWakeMinutes(cp.hasWake, cp.wakeMin)
		}
		for _, sd := range cp.stimulants {
			f.AddStimulantDose(sd.doseMg, sd.isXR)
		}
		f.mealDisturbanceActive = (cp.p == 1)
		f.PredictStep(cp.step, cp.stepTime, cp.activityLevel)
		if cp.hasObs {
			lastDiag = f.AssimilateObservationWithContext(cp.obsBG, cp.obsSource, cp.obsCtx)
			cp.innov = lastDiag.Innovation
		}
	}
	f.inRetroReplay = false
	f.mealDisturbanceActive = true
	return lastDiag
}

func (f *EnKF) restoreFromSnapshot(snap *EnKF) {
	f.Models = snap.Models
	f.Scratches = snap.Scratches
	f.Specs = snap.Specs
	f.BaseISM = snap.BaseISM
	f.rollingISM = snap.rollingISM
	f.RecentInnovations = snap.RecentInnovations
	f.AlcoholContextActive = snap.AlcoholContextActive
	f.lastObsTime = snap.lastObsTime
	f.hasPriorObs = snap.hasPriorObs
	f.simMinSinceObs = snap.simMinSinceObs
	f.lastCGMObsTime = snap.lastCGMObsTime
	f.hasCGM = snap.hasCGM
	f.simMinSinceCGM = snap.simMinSinceCGM
	f.lastGapMin = snap.lastGapMin
	f.lastGapKnown = snap.lastGapKnown
	f.lastSparse = snap.lastSparse
	f.lastSparseReason = snap.lastSparseReason
	f.recentCGM = snap.recentCGM
	f.lastRecordedCGMTime = snap.lastRecordedCGMTime
	f.siteChangeISMGraceSteps = snap.siteChangeISMGraceSteps
	f.mealDisturbanceActive = snap.mealDisturbanceActive
	f.hasAgeOverride = snap.hasAgeOverride
	f.lastSiteAge = snap.lastSiteAge
	f.lastSensorAge = snap.lastSensorAge
	f.hasWakeOverride = snap.hasWakeOverride
	f.lastHasWake = snap.lastHasWake
	f.lastWakeMin = snap.lastWakeMin
}

// ClearOP5StateOverride clears any historical OP5 basal state override across
// all ensemble members so forward forecasts always run live SmartAdjust instead
// of staying frozen in the last historical bar's mode.
func (f *EnKF) ClearOP5StateOverride() {
	if f == nil {
		return
	}
	for _, sm := range f.Models {
		if sm != nil {
			sm.OP5StateOverride = ""
		}
	}
}

// ForecastStep integrates all ensemble members forward open-loop by minutes.
func (f *EnKF) ForecastStep(minutes int) {
	for idx, sm := range f.Models {
		sm.OP5StateOverride = ""
		sm.SetActivityLevel(0.0)
		for m := 0; m < minutes; m++ {
			next := solver.IntegrateFast(float64(m), sm.GetStateVector(), 1.0, sm.EquationsInto, f.Scratches[idx])
			sm.SetStateVector(next)
			sm.AdvanceWallClock(1.0)
			sm.DecayEGPOffset(1.0)
		}
	}
}

func stepModelWithSchedule(sm *stubbington.StubbingtonModel, scratch *solver.ScratchBuffer, minute int, carbScale float64, sched *mpc.FutureSchedule) {
	sm.OP5StateOverride = ""
	sm.SetActivityLevel(0.0)
	extraWaveUHr := 0.0
	if sched != nil && !sched.IsEmpty() {
		extraWaveUHr = sched.ApplyAtMinute(sm, minute, carbScale)
	}
	if extraWaveUHr > 0 {
		sm.AddInsulin(extraWaveUHr / 60.0)
	}
	next := solver.IntegrateFast(0.0, sm.GetStateVector(), 1.0, sm.EquationsInto, scratch)
	sm.SetStateVector(next)
	sm.AdvanceWallClock(1.0)
	sm.DecayEGPOffset(1.0)
}

// ForecastStepWithSchedule integrates all ensemble members forward from simulation minute
// startMin for `minutes`, injecting any scheduled future meals and boluses (including
// extended waves) identically across the forecast horizon.
func (f *EnKF) ForecastStepWithSchedule(startMin, minutes int, sched *mpc.FutureSchedule) {
	if sched == nil || sched.IsEmpty() {
		f.ForecastStep(minutes)
		return
	}
	for idx, sm := range f.Models {
		carbScale := f.Specs[idx].CarbScale
		for m := startMin; m < startMin+minutes; m++ {
			stepModelWithSchedule(sm, f.Scratches[idx], m, carbScale, sched)
		}
	}
}

// RolloutModelWithSchedule clones a nominal StubbingtonModel and integrates it forward
// for horizonSteps 5-minute intervals under the exact same FutureSchedule used by the EnKF.
func RolloutModelWithSchedule(m *stubbington.StubbingtonModel, horizonSteps int, sched *mpc.FutureSchedule, mode string) []float64 {
	if m == nil {
		return nil
	}
	clone := m.Clone().(*stubbington.StubbingtonModel)
	clone.OP5StateOverride = ""
	clone.SetActivityLevel(0.0)
	scratch := solver.NewScratchBuffer(stubbington.NumStates)
	modeKind, _ := glucose.NormalizeSource(mode)
	usePlasma := modeKind == glucose.KindBGM
	readBG := func() float64 {
		var bg float64
		if usePlasma {
			bg = clone.GetPlasmaBG()
		} else {
			bg = clone.GetBG()
		}
		if bg < 30.0 {
			return 30.0
		}
		return bg
	}

	out := make([]float64, 0, horizonSteps+1)
	out = append(out, readBG())
	for stepIdx := 1; stepIdx <= horizonSteps; stepIdx++ {
		startMin := (stepIdx - 1) * 5
		for min := startMin; min < startMin+5; min++ {
			stepModelWithSchedule(clone, scratch, min, 1.0, sched)
		}
		out = append(out, readBG())
	}
	return out
}

// ComputeStubbingtonCOB returns total carbohydrates on board (grams) across all 7
// carbohydrate gut compartments of the Stubbington-Padova state vector.
func ComputeStubbingtonCOB(s []float64) float64 {
	if len(s) <= stubbington.StateQsto_LipidBound {
		return 0
	}
	cobMg := s[stubbington.StateQsto1Carb] + s[stubbington.StateQsto1_Antrum] +
		s[stubbington.StateQsto_LipidBound] + s[stubbington.StateQsto2Carb] +
		s[stubbington.StateQgutCarb]
	if len(s) > stubbington.StateQstoLiq2Carb {
		cobMg += s[stubbington.StateQstoLiqCarb] + s[stubbington.StateQstoLiq2Carb]
	}
	cobG := cobMg / 1000.0
	if cobG < 0 {
		return 0
	}
	return cobG
}

// Clone creates an independent deep copy of the EnKF ensemble and its scratch buffers.
func (f *EnKF) Clone() *EnKF {
	if f == nil {
		return nil
	}
	models := make([]*stubbington.StubbingtonModel, len(f.Models))
	scratches := make([]*solver.ScratchBuffer, len(f.Models))
	for i, sm := range f.Models {
		if sm != nil {
			models[i] = sm.Clone().(*stubbington.StubbingtonModel)
		}
		scratches[i] = solver.NewScratchBuffer(stubbington.NumStates)
	}
	specs := make([]MemberSpec, len(f.Specs))
	copy(specs, f.Specs)
	innovs := make([]float64, len(f.RecentInnovations))
	copy(innovs, f.RecentInnovations)
	recentCGM := make([]CGMReadingPoint, len(f.recentCGM))
	copy(recentCGM, f.recentCGM)
	return &EnKF{
		Models:               models,
		Scratches:            scratches,
		Specs:                specs,
		BaseISM:              f.BaseISM,
		rollingISM:           f.rollingISM,
		RecentInnovations:    innovs,
		AlcoholContextActive: f.AlcoholContextActive,
		// Sparse-update gating bookkeeping (deep-copied so clones keep
		// identical gap/stream context; EnKF velocity safety plan §2).
		lastObsTime:         f.lastObsTime,
		hasPriorObs:         f.hasPriorObs,
		simMinSinceObs:      f.simMinSinceObs,
		lastCGMObsTime:      f.lastCGMObsTime,
		hasCGM:              f.hasCGM,
		simMinSinceCGM:      f.simMinSinceCGM,
		lastGapMin:          f.lastGapMin,
		lastGapKnown:        f.lastGapKnown,
		lastSparse:          f.lastSparse,
		lastSparseReason:    f.lastSparseReason,
		recentCGM:               recentCGM,
		lastRecordedCGMTime:     f.lastRecordedCGMTime,
		siteChangeISMGraceSteps: f.siteChangeISMGraceSteps,
		mealDisturbanceActive:   f.mealDisturbanceActive,
		hasAgeOverride:          f.hasAgeOverride,
		lastSiteAge:             f.lastSiteAge,
		lastSensorAge:           f.lastSensorAge,
		hasWakeOverride:         f.hasWakeOverride,
		lastHasWake:             f.lastHasWake,
		lastWakeMin:             f.lastWakeMin,
	}
}

// Summary returns ensemble mean BG, [low, high] (10th–90th percentile), IOB, and COB.
func (f *EnKF) Summary(mode string) (mean, low, high, iob, cob float64) {
	n := len(f.Models)
	if n == 0 {
		return 0, 0, 0, 0, 0
	}
	modeKind, _ := glucose.NormalizeSource(mode)
	usePlasma := modeKind == glucose.KindBGM
	bgs := make([]float64, n)
	for i, sm := range f.Models {
		var bg float64
		if usePlasma {
			bg = sm.GetPlasmaBG()
		} else {
			bg = sm.GetBG()
		}
		if bg < 30.0 {
			bg = 30.0
		}
		bgs[i] = bg
		mean += bg
		iob += sm.ComputeIOB()
		cob += ComputeStubbingtonCOB(sm.State)
	}
	mean /= float64(n)
	iob /= float64(n)
	cob /= float64(n)

	sort.Float64s(bgs)
	lowIdx := 1
	highIdx := n - 2
	if n < 4 {
		lowIdx = 0
		highIdx = n - 1
	}
	return mean, bgs[lowIdx], bgs[highIdx], iob, cob
}

// MeanEGPOffset returns the ensemble-average hepatic drift offset (mg/kg/min).
func (f *EnKF) MeanEGPOffset() float64 {
	if len(f.Models) == 0 {
		return 0
	}
	var sum float64
	for _, sm := range f.Models {
		sum += sm.EGPOffset
	}
	return sum / float64(len(f.Models))
}

// MeanISM returns the ensemble-average effective insulin sensitivity multiplier.
func (f *EnKF) MeanISM() float64 {
	if len(f.Models) == 0 {
		return 1.0
	}
	var sum float64
	for _, sm := range f.Models {
		sum += sm.Params.ISM
	}
	return sum / float64(len(f.Models))
}

// MeanRecentInnovation returns the mean pre-assimilation observation residual (obs - priorMean)
// across up to the last 12 assimilated observations.
func (f *EnKF) MeanRecentInnovation() float64 {
	if len(f.RecentInnovations) == 0 {
		return 0
	}
	var sum float64
	for _, v := range f.RecentInnovations {
		sum += v
	}
	return sum / float64(len(f.RecentInnovations))
}

// PosteriorMeanModel constructs a deterministic StubbingtonModel whose ODE state vector,
// EGPOffset, and effective online ISM equal the ensemble posterior mean across all members.
func (f *EnKF) PosteriorMeanModel() *stubbington.StubbingtonModel {
	if len(f.Models) == 0 {
		return nil
	}
	meanModel := f.Models[0].Clone().(*stubbington.StubbingtonModel)
	n := float64(len(f.Models))
	for k := range meanModel.State {
		var sum float64
		for _, sm := range f.Models {
			sum += sm.State[k]
		}
		meanModel.State[k] = sum / n
	}
	meanModel.SetEGPOffset(f.MeanEGPOffset())
	meanModel.SetOnlineISM(f.MeanISM())
	meanModel.PrevBG = meanModel.GetBG()
	var histSum [4]float64
	var histCnt [4]int
	maxCount := 0
	accumSum := 0.0
	accumN := 0
	g72Sum := 0.0
	g72N := 0
	for _, sm := range f.Models {
		if sm == nil {
			continue
		}
		if sm.Trailing72hBG > 0 {
			g72Sum += sm.Trailing72hBG
			g72N++
		}
		if sm.CGMHistoryCount > maxCount {
			maxCount = sm.CGMHistoryCount
		}
		for i := 0; i < sm.CGMHistoryCount && i < len(histSum); i++ {
			histSum[i] += sm.CGMHistory5m[i]
			histCnt[i]++
		}
		accumSum += sm.CGMHistoryAccumMn
		accumN++
	}
	if g72N > 0 {
		meanModel.Trailing72hBG = g72Sum / float64(g72N)
	}
	if maxCount > 0 {
		meanModel.CGMHistoryCount = maxCount
		for i := 0; i < maxCount; i++ {
			if histCnt[i] > 0 {
				meanModel.CGMHistory5m[i] = histSum[i] / float64(histCnt[i])
			}
		}
		if accumN > 0 {
			meanModel.CGMHistoryAccumMn = accumSum / float64(accumN)
		}
	}
	var viscSum float64
	viscN := 0
	for _, sm := range f.Models {
		if sm != nil && sm.Gut.ActiveMatrixValid {
			viscSum += sm.Gut.ActiveViscosity
			viscN++
		}
	}
	if viscN > 0 {
		meanModel.Gut.ActiveMatrixValid = true
		meanModel.Gut.ActiveViscosity = viscSum / float64(viscN)
	} else {
		meanModel.Gut.ActiveMatrixValid = false
		meanModel.Gut.ActiveViscosity = 0
	}
	return meanModel
}

// PredictBolusLowerBound evaluates a candidate BolusPlan across all EnKF ensemble members
// (accounting for per-member ISM, EGP, CarbScale, and current state posterior) over at least
// max(horizonMin, lastDeliveryMin+240) minutes so late delayed waves cannot mask a hypo nadir.
func (f *EnKF) PredictBolusLowerBound(plan mpc.BolusPlan, horizonMin int, carbs, sugars, fat, protein, fiber, gi float64) (p10MinBG float64, meanMinBG float64) {
	return f.PredictScheduleLowerBound(mpc.ScheduleFromBolusPlan(plan), horizonMin, carbs, sugars, fat, protein, fiber, gi)
}

// PredictScheduleLowerBound evaluates a general DoseSchedule across all EnKF ensemble members
// over at least max(horizonMin, schedule.LastDeliveryMin()+240) minutes and returns the
// 10th-percentile minimum predicted BG (mg/dL) along with the mean minimum BG.
func (f *EnKF) PredictScheduleLowerBound(schedule mpc.DoseSchedule, horizonMin int, carbs, sugars, fat, protein, fiber, gi float64) (p10MinBG float64, meanMinBG float64) {
	n := len(f.Models)
	if n == 0 {
		return 0, 0
	}
	evalHorizon := mpc.GuardHorizonMin(horizonMin, schedule.LastDeliveryMin())
	scratch := solver.NewScratchBuffer(stubbington.NumStates)
	minBGs := make([]float64, n)
	var sumMin float64
	for i, sm := range f.Models {
		spec := f.Specs[i]
		clone := sm.Clone()
		memberSched := schedule
		if schedule.Background != nil && !schedule.Background.IsEmpty() {
			memberSched.Background = schedule.Background.CloneWithCarbScale(spec.CarbScale)
		}
		traj := mpc.PredictScheduleFastPlasma(
			clone, memberSched, evalHorizon,
			carbs*spec.CarbScale, sugars*spec.CarbScale, fat*spec.CarbScale,
			protein*spec.CarbScale, fiber*spec.CarbScale, gi, scratch,
		)
		mMin := math.MaxFloat64
		for _, bg := range traj {
			if bg < mMin {
				mMin = bg
			}
		}
		if mMin == math.MaxFloat64 {
			mMin = sm.GetPlasmaBG()
		}
		minBGs[i] = mMin
		sumMin += mMin
	}
	sort.Float64s(minBGs)
	p10Idx := 1
	if n < 4 {
		p10Idx = 0
	}
	return minBGs[p10Idx], sumMin / float64(n)
}

// EnKFZeroBaseline stores the 0.0U baseline plasma trajectories across all EnKF
// ensemble members along with per-member hypoglycemia recovery indices.
type EnKFZeroBaseline struct {
	EvalHorizonMin int
	MemberTrajs    [][]float64
	MemberRecIdx   []int
	P10Curve       []float64
	P10StartBG     float64
	P10MinBG       float64
	P10EarlyMinBG  float64
	Recovering     bool
}

// ScheduleHypoGuardResult holds full-horizon and recovery-aware p10 safety metrics
// for a candidate DoseSchedule evaluated against an EnKFZeroBaseline.
type ScheduleHypoGuardResult struct {
	EvalHorizonMin        int
	P10MinBG              float64
	MeanMinBG             float64
	P10EarlyMinBG         float64
	P10PostRecoveryMinBG  float64
	P10PreRecoveryMaxDrop float64
}

// ComputeZeroBaseline rolls out a 0.0U schedule (retaining any Background events) across
// all EnKF ensemble members and detects whether a low/borderline trajectory is actively
// recovering without insulin.
func (f *EnKF) ComputeZeroBaseline(background *mpc.FutureSchedule, horizonMin int, carbs, sugars, fat, protein, fiber, gi float64) *EnKFZeroBaseline {
	n := len(f.Models)
	if n == 0 {
		return &EnKFZeroBaseline{}
	}
	p10Idx := 1
	if n < 4 {
		p10Idx = 0
	}
	evalHorizon := mpc.GuardHorizonMin(horizonMin, 0)
	scratch := solver.NewScratchBuffer(stubbington.NumStates)

	trajs := make([][]float64, n)
	recIdxs := make([]int, n)
	fullMins := make([]float64, n)
	earlyMins := make([]float64, n)
	minLen := math.MaxInt

	for i, sm := range f.Models {
		spec := f.Specs[i]
		clone := sm.Clone()
		zeroSched := mpc.DoseSchedule{Background: background}
		if background != nil && !background.IsEmpty() {
			zeroSched.Background = background.CloneWithCarbScale(spec.CarbScale)
		}
		traj := mpc.PredictScheduleFastPlasma(
			clone, zeroSched, evalHorizon,
			carbs*spec.CarbScale, sugars*spec.CarbScale, fat*spec.CarbScale,
			protein*spec.CarbScale, fiber*spec.CarbScale, gi, scratch,
		)
		trajs[i] = traj
		if len(traj) < minLen {
			minLen = len(traj)
		}

		fullMin := math.MaxFloat64
		earlyMin := math.MaxFloat64
		for k, bg := range traj {
			if bg < fullMin {
				fullMin = bg
			}
			if k <= 9 && bg < earlyMin {
				earlyMin = bg
			}
		}
		if fullMin == math.MaxFloat64 {
			fullMin = sm.GetPlasmaBG()
		}
		if earlyMin == math.MaxFloat64 {
			earlyMin = sm.GetPlasmaBG()
		}
		fullMins[i] = fullMin
		earlyMins[i] = earlyMin

		recIdx := -1
		if len(traj) > 0 {
			if traj[0] >= 70.0 {
				recIdx = 0
			} else {
				recScanMax := len(traj) - 1
				if recScanMax > 18 {
					recScanMax = 18
				}
				for k := 1; k <= recScanMax; k++ {
					if traj[k] < 70.0 {
						continue
					}
					sustained := true
					holdEnd := k + 3
					if holdEnd >= len(traj) {
						holdEnd = len(traj) - 1
					}
					for j := k; j <= holdEnd; j++ {
						if traj[j] < 70.0 {
							sustained = false
							break
						}
					}
					if !sustained {
						continue
					}
					maxAfter := -math.MaxFloat64
					for j := k; j <= recScanMax; j++ {
						if traj[j] > maxAfter {
							maxAfter = traj[j]
						}
					}
					if maxAfter >= 75.0 {
						recIdx = k
						break
					}
				}
			}
		}
		recIdxs[i] = recIdx
	}

	sort.Float64s(fullMins)
	sort.Float64s(earlyMins)

	if minLen == math.MaxInt || minLen < 0 {
		minLen = 0
	}
	p10Curve := make([]float64, minLen)
	col := make([]float64, n)
	for k := 0; k < minLen; k++ {
		for i := 0; i < n; i++ {
			col[i] = trajs[i][k]
		}
		sort.Float64s(col)
		p10Curve[k] = col[p10Idx]
	}

	p10Start := 0.0
	if len(p10Curve) > 0 {
		p10Start = p10Curve[0]
	}

	unrecovered := 0
	for _, r := range recIdxs {
		if r < 0 {
			unrecovered++
		}
	}

	recovering := false
	if len(p10Curve) >= 13 && unrecovered <= p10Idx {
		idx6 := 6
		idx9 := 9
		idx12 := 12
		if p10Curve[idx12] >= 75.0 &&
			p10Curve[idx12] > p10Curve[0]+5.0 &&
			(p10Curve[idx9] > p10Curve[0] || p10Curve[idx12] > p10Curve[idx6]) {
			recovering = true
		}
	}

	return &EnKFZeroBaseline{
		EvalHorizonMin: evalHorizon,
		MemberTrajs:    trajs,
		MemberRecIdx:   recIdxs,
		P10Curve:       p10Curve,
		P10StartBG:     p10Start,
		P10MinBG:       fullMins[p10Idx],
		P10EarlyMinBG:  earlyMins[p10Idx],
		Recovering:     recovering,
	}
}

// EvaluateScheduleAgainstBaseline evaluates a candidate DoseSchedule across all EnKF
// ensemble members and computes both full-horizon and post-recovery p10 lower bounds
// plus pre-recovery drop relative to the 0.0U baseline.
func (f *EnKF) EvaluateScheduleAgainstBaseline(schedule mpc.DoseSchedule, baseline *EnKFZeroBaseline, horizonMin int, carbs, sugars, fat, protein, fiber, gi float64) ScheduleHypoGuardResult {
	n := len(f.Models)
	if n == 0 {
		return ScheduleHypoGuardResult{}
	}
	p10Idx := 1
	if n < 4 {
		p10Idx = 0
	}
	evalHorizon := mpc.GuardHorizonMin(horizonMin, schedule.LastDeliveryMin())
	scratch := solver.NewScratchBuffer(stubbington.NumStates)

	fullMins := make([]float64, n)
	earlyMins := make([]float64, n)
	postRecMins := make([]float64, n)
	preDrops := make([]float64, n)
	var sumMin float64

	for i, sm := range f.Models {
		spec := f.Specs[i]
		clone := sm.Clone()
		memberSched := schedule
		if schedule.Background != nil && !schedule.Background.IsEmpty() {
			memberSched.Background = schedule.Background.CloneWithCarbScale(spec.CarbScale)
		}
		traj := mpc.PredictScheduleFastPlasma(
			clone, memberSched, evalHorizon,
			carbs*spec.CarbScale, sugars*spec.CarbScale, fat*spec.CarbScale,
			protein*spec.CarbScale, fiber*spec.CarbScale, gi, scratch,
		)

		fullMin := math.MaxFloat64
		earlyMin := math.MaxFloat64
		for k, bg := range traj {
			if bg < fullMin {
				fullMin = bg
			}
			if k <= 9 && bg < earlyMin {
				earlyMin = bg
			}
		}
		if fullMin == math.MaxFloat64 {
			fullMin = sm.GetPlasmaBG()
		}
		if earlyMin == math.MaxFloat64 {
			earlyMin = sm.GetPlasmaBG()
		}
		fullMins[i] = fullMin
		earlyMins[i] = earlyMin
		sumMin += fullMin

		recIdx := -1
		if baseline != nil && i < len(baseline.MemberRecIdx) {
			recIdx = baseline.MemberRecIdx[i]
		}
		if recIdx < 0 {
			postRecMins[i] = fullMin
			preDrops[i] = 0
		} else {
			maxDrop := 0.0
			if i < len(baseline.MemberTrajs) {
				baseTraj := baseline.MemberTrajs[i]
				for k := 0; k < recIdx && k < len(traj) && k < len(baseTraj); k++ {
					if d := baseTraj[k] - traj[k]; d > maxDrop {
						maxDrop = d
					}
				}
			}
			preDrops[i] = maxDrop

			postRecMin := math.MaxFloat64
			for k := recIdx; k < len(traj); k++ {
				if traj[k] < postRecMin {
					postRecMin = traj[k]
				}
			}
			if postRecMin == math.MaxFloat64 {
				postRecMin = fullMin
			}
			postRecMins[i] = postRecMin
		}
	}

	sort.Float64s(fullMins)
	sort.Float64s(earlyMins)
	sort.Float64s(postRecMins)
	sort.Slice(preDrops, func(i, j int) bool { return preDrops[i] > preDrops[j] })

	return ScheduleHypoGuardResult{
		EvalHorizonMin:        evalHorizon,
		P10MinBG:              fullMins[p10Idx],
		MeanMinBG:             sumMin / float64(n),
		P10EarlyMinBG:         earlyMins[p10Idx],
		P10PostRecoveryMinBG:  postRecMins[p10Idx],
		P10PreRecoveryMaxDrop: preDrops[p10Idx],
	}
}

// StratifiedMPCMembers returns a 5-member stratified subset of cloned ensemble models
// spanning p10..p90 hypoglycemia vulnerability (accounting for current plasma BG and
// online ISM) with deterministic meal-start timing jitter (+10, +5, 0, 0, -5 min across
// p10..p90) for execution-delay robustness inside CVaR-MPC.
func (f *EnKF) StratifiedMPCMembers() []mpc.EnsembleMember {
	if f == nil || len(f.Models) == 0 {
		return nil
	}
	n := len(f.Models)
	baseISM := f.BaseISM
	if baseISM <= 0 {
		baseISM = 1.0
	}

	type scoredIdx struct {
		idx   int
		score float64
	}
	scored := make([]scoredIdx, n)
	for i, sm := range f.Models {
		scored[i] = scoredIdx{
			idx:   i,
			score: sm.GetPlasmaBG() - 35.0*(sm.Params.ISM/baseISM-1.0),
		}
	}
	sort.Slice(scored, func(i, j int) bool { return scored[i].score < scored[j].score })

	var pick []int
	if n >= 5 {
		pos := []int{1, n / 4, n / 2, (3 * n) / 4, n - 2}
		pick = make([]int, len(pos))
		for k, p := range pos {
			pick[k] = scored[p].idx
		}
	} else {
		pick = make([]int, n)
		for k := 0; k < n; k++ {
			pick[k] = scored[k].idx
		}
	}

	var jitterProfile []int
	if len(pick) == 5 {
		jitterProfile = []int{10, 5, 0, 0, -5}
	}

	out := make([]mpc.EnsembleMember, len(pick))
	for k, idx := range pick {
		cScale := 1.0
		if idx < len(f.Specs) && f.Specs[idx].CarbScale > 0 {
			cScale = f.Specs[idx].CarbScale
		}
		jitterMin := 0
		if k < len(jitterProfile) {
			jitterMin = jitterProfile[k]
		}
		out[k] = mpc.EnsembleMember{
			Model:              f.Models[idx].Clone(),
			CarbScale:          cScale,
			MealDelayJitterMin: jitterMin,
		}
	}
	return out
}
