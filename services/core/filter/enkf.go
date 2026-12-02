package filter

import (
	"math"
	"sort"
	"time"

	"betadaemon/core/model/stubbington"
	"betadaemon/core/mpc"
	"betadaemon/core/solver"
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

// EnKF implements a deterministic Whitaker-Hamill Square-Root Ensemble Kalman Filter
// across 15 stratified StubbingtonModel members with separate BGM (plasma) and CGM
// (interstitial) observation operators.
type EnKF struct {
	Models            []*stubbington.StubbingtonModel
	Scratches         []*solver.ScratchBuffer
	Specs             []MemberSpec
	BaseISM           float64
	RecentInnovations []float64
}

// NewEnKF initializes the 15-member ensemble around champParams and startBG.
func NewEnKF(weight, basalRate, initialTSM, startBG float64, champParams []float64, autoBasal bool) *EnKF {
	specs := DefaultEnsembleSpecs()
	if basalRate <= 0 {
		basalRate = 0.75
	}
	base := make([]float64, 20)
	copy(base, []float64{1.0, 1.0, 1.0, 1.0, 1.0, 0.0, 1.0, 1.0, 1.5, 1.0, 0.01, 0.02, 0.0, 1.0, 0.15, 1.0, 1.0, 1.0, 0.0, 0.0})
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
		Models:    models,
		Scratches: scratches,
		Specs:     specs,
		BaseISM:   base[0],
	}
}

// SetAges sets initial cannula site and CGM sensor ages across all members.
func (f *EnKF) SetAges(siteAgeHours, sensorAgeHours float64) {
	for _, sm := range f.Models {
		if siteAgeHours > 0 {
			sm.SiteAgeHours = siteAgeHours
		}
		if sensorAgeHours > 0 {
			sm.SensorAgeHours = sensorAgeHours
		}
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
		template := make([]float64, n)
		var tMean float64
		for i := range f.Models {
			if i < len(f.Specs) {
				template[i] = f.Specs[i].InitBGOffset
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
		} else {
			for i := range template {
				if i%2 == 0 {
					template[i] = 1.0
				} else {
					template[i] = -1.0
				}
			}
		}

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

// AddStimulantDose injects a sympathomimetic dose into all ensemble members.
func (f *EnKF) AddStimulantDose(doseMg float64, isXR bool) {
	for _, sm := range f.Models {
		sm.AddStimulantDose(doseMg, isXR)
	}
}

// PredictStep advances all ensemble members through one 5-minute timeline bucket
// and applies gentle anomaly inflation when ensemble spread is narrow (<30 mg/dL).
func (f *EnKF) PredictStep(step mpc.TimeStep, stepTime time.Time, activityLevel float64) {
	if activityLevel < 0 {
		activityLevel = 0
	} else if activityLevel > 1.0 {
		activityLevel = 1.0
	}

	for idx, sm := range f.Models {
		spec := f.Specs[idx]
		if step.BasalRateUHr > 0 {
			sm.SetBasalRate(step.BasalRateUHr)
		}
		sm.SetTimeSinceMeal(step.TimeSinceMeal)
		if !stepTime.IsZero() {
			localTS := stepTime.Local()
			sm.SetWallClockHour(float64(localTS.Hour()) + float64(localTS.Minute())/60.0)
		}
		sm.SetActivityLevel(activityLevel)

		if step.CarbsG > 0 || step.FatG > 0 || step.ProteinG > 0 {
			sm.AddMeal(
				step.CarbsG*spec.CarbScale,
				step.SugarsG*spec.CarbScale,
				step.FatG*spec.CarbScale,
				step.ProteinG*spec.CarbScale,
				step.FiberG*spec.CarbScale,
				step.GlycemicIndex,
			)
		}
		if step.ActiveInsulin > 0 {
			sm.AddInsulin(step.ActiveInsulin)
		}

		baseBasalUHr := sm.BasalRateUHr
		useBasalWave := step.ExtendedInsulinUHr > 0 && !sm.EnableAutoBasal
		if useBasalWave {
			sm.SetBasalRate(baseBasalUHr + step.ExtendedInsulinUHr)
		}

		for sub := 0.0; sub < 5.0; sub += 1.0 {
			if step.ExtendedInsulinUHr > 0 && !useBasalWave {
				sm.AddInsulin(step.ExtendedInsulinUHr / 60.0)
			}
			next := solver.IntegrateFast(sub, sm.GetStateVector(), 1.0, sm.EquationsInto, f.Scratches[idx])
			sm.SetStateVector(next)
		}

		if useBasalWave {
			sm.SetBasalRate(baseBasalUHr)
		}
	}

	f.applyGentleInflation()
}

func (f *EnKF) applyGentleInflation() {
	n := len(f.Models)
	if n < 2 {
		return
	}
	var meanBG float64
	bgs := make([]float64, n)
	for i, sm := range f.Models {
		bgs[i] = sm.GetPlasmaBG()
		meanBG += bgs[i]
	}
	meanBG /= float64(n)

	var varBG float64
	for _, bg := range bgs {
		d := bg - meanBG
		varBG += d * d
	}
	stdBG := math.Sqrt(varBG / float64(n-1))
	if stdBG >= 30.0 {
		return
	}

	const inflate = 1.02
	inflateState := func(idx int, minVal float64) {
		var mean float64
		for _, sm := range f.Models {
			mean += sm.State[idx]
		}
		mean /= float64(n)
		for _, sm := range f.Models {
			v := mean + inflate*(sm.State[idx]-mean)
			if v < minVal {
				v = minVal
			}
			sm.State[idx] = v
		}
	}

	inflateState(stubbington.StateGp, 30.0*f.Models[0].Params.VG)
	inflateState(stubbington.StateGt, 0.0)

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

	baseISM := f.BaseISM
	if baseISM <= 0 {
		baseISM = 1.0
	}
	minISM, maxISM := 0.50*baseISM, 1.60*baseISM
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

// AssimilateObservation performs a deterministic Whitaker-Hamill scalar EnSRF update
// using distinct observation operators and measurement error variances for fingerstick BGM vs CGM.
func (f *EnKF) AssimilateObservation(obsBG float64, source string) {
	if obsBG <= 0 || len(f.Models) < 2 {
		return
	}
	n := len(f.Models)
	isFingerstick := source == "fingerstick"

	// 1. Predicted observations y_f[i] = h(x_i)
	h := make([]float64, n)
	var hMean float64
	for i, sm := range f.Models {
		if isFingerstick {
			h[i] = sm.GetPlasmaBG()
		} else {
			h[i] = sm.GetBG()
		}
		hMean += h[i]
	}
	hMean /= float64(n)

	dh := make([]float64, n)
	var pyy float64
	for i := 0; i < n; i++ {
		dh[i] = h[i] - hMean
		pyy += dh[i] * dh[i]
	}
	pyy /= float64(n - 1)

	// Measurement noise variance R
	var sigmaObs float64
	if isFingerstick {
		sigmaObs = math.Max(4.0, 0.025*obsBG)
	} else {
		sigmaObs = math.Max(10.0, 0.09*obsBG)
	}
	R := sigmaObs * sigmaObs
	S := pyy + R
	if S <= 1e-9 {
		return
	}

	innov := obsBG - hMean
	f.RecentInnovations = append(f.RecentInnovations, innov)
	if len(f.RecentInnovations) > 12 {
		f.RecentInnovations = f.RecentInnovations[len(f.RecentInnovations)-12:]
	}
	// Whitaker-Hamill EnSRF square-root contraction factor
	alpha := 1.0 / (1.0 + math.Sqrt(R/S))

	// Helper to update any scalar across members
	updateVar := func(get func(i int) float64, set func(i int, v float64)) {
		vals := make([]float64, n)
		var mean float64
		for i := 0; i < n; i++ {
			vals[i] = get(i)
			mean += vals[i]
		}
		mean /= float64(n)

		var psy float64
		for i := 0; i < n; i++ {
			psy += (vals[i] - mean) * dh[i]
		}
		psy /= float64(n - 1)

		kalman := psy / S
		postMean := mean + kalman*innov
		for i := 0; i < n; i++ {
			anom := vals[i] - mean
			set(i, postMean+anom-alpha*kalman*dh[i])
		}
	}

	updateStateIdx := func(stateIdx int, minVal float64) {
		updateVar(
			func(i int) float64 { return f.Models[i].State[stateIdx] },
			func(i int, v float64) {
				if v < minVal {
					v = minVal
				}
				f.Models[i].State[stateIdx] = v
			},
		)
	}

	// Update augmented plant + drift state variables
	vg := f.Models[0].Params.VG
	updateStateIdx(stubbington.StateGp, 30.0*vg)
	updateStateIdx(stubbington.StateGt, 0.0)
	updateStateIdx(stubbington.StateGcgm, 30.0)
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

	updateVar(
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

	baseISM := f.BaseISM
	if baseISM <= 0 {
		baseISM = 1.0
	}
	minISM, maxISM := 0.50*baseISM, 1.60*baseISM
	updateVar(
		func(i int) float64 { return f.Models[i].Params.ISM },
		func(i int, v float64) {
			if v < minISM {
				v = minISM
			} else if v > maxISM {
				v = maxISM
			}
			f.Models[i].SetOnlineISM(v)
		},
	)

	// Maintain minimum EGPOffset anomaly spread (>= 0.06 mg/kg/min) while keeping mean exact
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
	const minEGPStd = 0.06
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
	ismMean := f.MeanISM()
	var ismVar float64
	for _, sm := range f.Models {
		d := sm.Params.ISM - ismMean
		ismVar += d * d
	}
	ismStd := math.Sqrt(ismVar / float64(n-1))
	minISMStd := 0.12 * baseISM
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

	// Keep PrevBG synchronized cleanly
	for _, sm := range f.Models {
		sm.PrevBG = sm.GetBG()
	}
}

// ForecastStep integrates all ensemble members forward open-loop by minutes.
func (f *EnKF) ForecastStep(minutes int) {
	for idx, sm := range f.Models {
		for m := 0; m < minutes; m++ {
			next := solver.IntegrateFast(float64(m), sm.GetStateVector(), 1.0, sm.EquationsInto, f.Scratches[idx])
			sm.SetStateVector(next)
			sm.AdvanceWallClock(1.0)
		}
	}
}

func stepModelWithSchedule(sm *stubbington.StubbingtonModel, scratch *solver.ScratchBuffer, minute int, carbScale float64, sched *mpc.FutureSchedule) {
	extraWaveUHr := 0.0
	if sched != nil && !sched.IsEmpty() {
		extraWaveUHr = sched.ApplyAtMinute(sm, minute, carbScale)
	}
	baseBasalUHr := sm.BasalRateUHr
	useBasalWave := extraWaveUHr > 0 && !sm.EnableAutoBasal
	if useBasalWave {
		sm.SetBasalRate(baseBasalUHr + extraWaveUHr)
	} else if extraWaveUHr > 0 {
		sm.AddInsulin(extraWaveUHr / 60.0)
	}
	next := solver.IntegrateFast(0.0, sm.GetStateVector(), 1.0, sm.EquationsInto, scratch)
	sm.SetStateVector(next)
	sm.AdvanceWallClock(1.0)
	if useBasalWave {
		sm.SetBasalRate(baseBasalUHr)
	}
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
	scratch := solver.NewScratchBuffer(stubbington.NumStates)
	readBG := func() float64 {
		var bg float64
		if mode == "fingerstick" {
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

// ComputeStubbingtonCOB returns total carbohydrates on board (grams) across all 5
// carbohydrate gut compartments of the Stubbington-Padova state vector.
func ComputeStubbingtonCOB(s []float64) float64 {
	if len(s) <= stubbington.StateQsto_LipidBound {
		return 0
	}
	cobG := (s[stubbington.StateQsto1Carb] + s[stubbington.StateQsto1_Antrum] +
		s[stubbington.StateQsto_LipidBound] + s[stubbington.StateQsto2Carb] +
		s[stubbington.StateQgutCarb]) / 1000.0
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
	return &EnKF{
		Models:            models,
		Scratches:         scratches,
		Specs:             specs,
		BaseISM:           f.BaseISM,
		RecentInnovations: innovs,
	}
}

// Summary returns ensemble mean BG, [low, high] (10th–90th percentile), IOB, and COB.
func (f *EnKF) Summary(mode string) (mean, low, high, iob, cob float64) {
	n := len(f.Models)
	if n == 0 {
		return 0, 0, 0, 0, 0
	}
	bgs := make([]float64, n)
	for i, sm := range f.Models {
		var bg float64
		if mode == "fingerstick" {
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
		traj := mpc.PredictScheduleFast(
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
			mMin = sm.GetBG()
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
