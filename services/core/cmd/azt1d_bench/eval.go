package main

import (
	"fmt"
	"math"
	"time"

	"betadaemon/core/filter"
	"betadaemon/core/model"
	"betadaemon/core/model/stubbington"
	"betadaemon/core/mpc"
	"betadaemon/core/optimizer"
	"betadaemon/core/solver"
)

// ArmResult stores open-loop and rolling/live-EnKF holdout metrics for one arm.
type ArmResult struct {
	OpenLoop EvalMetrics
	EnKF1h   EvalMetrics
	EnKF2h   EvalMetrics
	MeanISM  float64
}

// CalibrationOutcome summarizes Arm C's automated Tier-1 / Tier-2 MAP run.
type CalibrationOutcome struct {
	Tier1Promoted   bool
	Tier1GatePassed bool
	Tier1GateReason string
	Tier1ChampCV    float64
	Tier1ChalCV     float64

	Tier2Attempted  bool
	Tier2Promoted   bool
	Tier2GatePassed bool
	Tier2GateReason string
	Tier2ChampCV    float64
	Tier2ChalCV     float64

	FinalTier   string
	AnyPromoted bool
	Params      []float64
}

// SubjectResult holds complete benchmark results for one isolated AZT1D subject.
type SubjectResult struct {
	SubjectID      string
	Stats          IngestStats
	BodyComp       EffectiveBodyComposition
	BaseBasal      float64
	TrainTDI       float64
	ISMPrior       float64
	ISMPriorSource string
	TrainSteps     int
	TestSteps      int
	SplitTime      time.Time
	TrainWins      int
	HoldoutWins    int

	ArmA ArmResult
	ArmB ArmResult
	ArmC ArmResult
	Cal  CalibrationOutcome

	DurationSec float64
	Err         string
}

func observedSlope15m(ctx []mpc.TimeStep, anchorBG float64) float64 {
	if len(ctx) < 3 || anchorBG <= 0 {
		return 0.0
	}
	for back := 3; back >= 1; back-- {
		s := ctx[len(ctx)-back]
		if s.HasBG && s.BGError > 0 {
			dt := float64(back * stepMinutes)
			slope := (anchorBG - s.BGError) / dt
			if slope > 4.0 {
				return 4.0
			}
			if slope < -4.0 {
				return -4.0
			}
			return slope
		}
	}
	return 0.0
}

func wallHourFromStep(s mpc.TimeStep) float64 {
	t, err := parseFlexibleTime(s.Timestamp)
	if err != nil {
		return -1.0
	}
	return float64(t.Hour()) + float64(t.Minute())/60.0
}

func integrateUVAStep(m *model.UvaPadovaModel, st mpc.TimeStep, sc *solver.ScratchBuffer) {
	perMin := st.ExtendedInsulinUHr / 60.0
	for k := 0; k < stepMinutes; k++ {
		if perMin > 0 {
			m.AddInsulin(perMin)
		}
		next := solver.IntegrateFast(0, m.State, 1.0, m.EquationsInto, sc)
		copy(m.State, next)
		m.AdvanceWallClock(1.0)
	}
}

func integrateStubbingtonStep(m *stubbington.StubbingtonModel, st mpc.TimeStep, sc *solver.ScratchBuffer) {
	perMin := st.ExtendedInsulinUHr / 60.0
	for k := 0; k < stepMinutes; k++ {
		if perMin > 0 {
			m.AddInsulin(perMin)
		}
		next := solver.IntegrateFast(0, m.State, 1.0, m.EquationsInto, sc)
		copy(m.State, next)
		m.AdvanceForcingClocks(1.0)
	}
}

func applyUVAStepInputs(m *model.UvaPadovaModel, st mpc.TimeStep) {
	if wh := wallHourFromStep(st); wh >= 0 {
		m.SetWallClockHour(wh)
	}
	m.SetTimeSinceMeal(st.TimeSinceMeal)
	m.SetBasalRate(st.BasalRateUHr)
	m.SetActivityLevel(stubbington.EffectiveActivityLevel(st.StepRate, st.HeartRateBPM, st.RestingHRBPM))
	if st.CarbsG > 0 || st.FatG > 0 || st.ProteinG > 0 {
		m.AddMeal(st.CarbsG, st.SugarsG, st.FatG, st.ProteinG, st.FiberG, st.GlycemicIndex)
	}
	if st.ActiveInsulin > 0 {
		m.AddInsulin(st.ActiveInsulin)
	}
}

func applyStubbingtonStepInputs(m *stubbington.StubbingtonModel, st mpc.TimeStep, hrGuard ...*stubbington.HRSpikeGuard) {
	if wh := wallHourFromStep(st); wh >= 0 {
		m.SetWallClockHour(wh)
	}
	m.SetTimeSinceMeal(st.TimeSinceMeal)
	m.SetBasalRate(st.BasalRateUHr)
	if len(hrGuard) > 0 && hrGuard[0] != nil {
		m.SetActivityLevel(hrGuard[0].EffectiveActivityLevel(st.StepRate, st.HeartRateBPM, st.RestingHRBPM))
	} else {
		m.SetActivityLevel(stubbington.EffectiveActivityLevel(st.StepRate, st.HeartRateBPM, st.RestingHRBPM))
	}
	if st.CarbsG > 0 || st.FatG > 0 || st.ProteinG > 0 {
		m.AddMealWithViscosity(st.CarbsG, st.SugarsG, st.FatG, st.ProteinG, st.FiberG, st.GlycemicIndex, st.MealViscosity, st.MealMatrixSource)
	}
	if st.ActiveInsulin > 0 {
		m.AddInsulin(st.ActiveInsulin)
	}
}

// EvalOpenLoopUVA evaluates stock UVA/Padova (neutral 1.00x) on holdout event windows.
func EvalOpenLoopUVA(weightKg, baseBasal float64, windows []optimizer.CalibrationWindow) EvalMetrics {
	var predSeries, actSeries [][]float64
	for _, w := range windows {
		if len(w.Context) == 0 || len(w.Eval) == 0 {
			continue
		}
		m := model.NewUvaPadovaModel(weightKg, defaultTargetBG, baseBasal, 360.0)
		m.Features.ReactiveBasal = false
		sc := solver.NewScratchBuffer(len(m.State))
		if w.Context[0].HasBG && w.Context[0].BGError > 0 {
			m.InjectBG(w.Context[0].BGError)
		}
		for _, st := range w.Context {
			applyUVAStepInputs(m, st)
			integrateUVAStep(m, st, sc)
		}
		if w.Eval[0].HasBG && w.Eval[0].BGError > 0 {
			m.InjectBGWithRate(w.Eval[0].BGError, observedSlope15m(w.Context, w.Eval[0].BGError))
		}
		preds := make([]float64, len(w.Eval))
		acts := make([]float64, len(w.Eval))
		for i, st := range w.Eval {
			applyUVAStepInputs(m, st)
			integrateUVAStep(m, st, sc)
			preds[i] = m.GetBG()
			if st.HasBG && st.BGError > 0 {
				acts[i] = st.BGError
			}
		}
		predSeries = append(predSeries, preds)
		actSeries = append(actSeries, acts)
	}
	return ComputeMetrics(predSeries, actSeries, float64(stepMinutes))
}

// EvalRolling1h2hUVA evaluates stock UVA/Padova on hourly rolling 1h/2h origins
// inside the holdout split (open-loop reference since EnKF is Stubbington-specific).
func EvalRolling1h2hUVA(weightKg, baseBasal float64, test []mpc.TimeStep) (m1h, m2h EvalMetrics) {
	const burnIn = 72 // 6h causal warmup strictly inside test
	var p1, a1, p2, a2 [][]float64
	for orig := burnIn; orig+12 < len(test); orig += 12 {
		if !test[orig].HasBG || test[orig].BGError <= 0 {
			continue
		}
		ctxStart := orig - 36
		if ctxStart < 0 {
			ctxStart = 0
		}
		ctx := test[ctxStart:orig]
		m := model.NewUvaPadovaModel(weightKg, defaultTargetBG, baseBasal, 360.0)
		m.Features.ReactiveBasal = false
		sc := solver.NewScratchBuffer(len(m.State))
		if len(ctx) > 0 && ctx[0].HasBG && ctx[0].BGError > 0 {
			m.InjectBG(ctx[0].BGError)
		}
		for _, st := range ctx {
			applyUVAStepInputs(m, st)
			integrateUVAStep(m, st, sc)
		}
		m.InjectBGWithRate(test[orig].BGError, observedSlope15m(ctx, test[orig].BGError))

		horizon := 24
		if orig+1+horizon > len(test) {
			horizon = len(test) - (orig + 1)
		}
		if horizon < 12 {
			continue
		}
		preds := make([]float64, horizon)
		acts := make([]float64, horizon)
		for k := 0; k < horizon; k++ {
			st := test[orig+1+k]
			applyUVAStepInputs(m, st)
			integrateUVAStep(m, st, sc)
			preds[k] = m.GetBG()
			if st.HasBG && st.BGError > 0 {
				acts[k] = st.BGError
			}
		}
		obs1 := 0
		for k := 0; k < 12; k++ {
			if acts[k] > 0 {
				obs1++
			}
		}
		if obs1 >= 6 {
			p1 = append(p1, preds[:12])
			a1 = append(a1, acts[:12])
		}
		if horizon >= 24 {
			obs2 := 0
			for k := 0; k < 24; k++ {
				if acts[k] > 0 {
					obs2++
				}
			}
			if obs2 >= 12 {
				p2 = append(p2, preds[:24])
				a2 = append(a2, acts[:24])
			}
		}
	}
	return ComputeMetrics(p1, a1, float64(stepMinutes)), ComputeMetrics(p2, a2, float64(stepMinutes))
}

// computeCausalTrailing72hBG computes the strictly causal trailing 72h mean BG
// (864 prior 5-minute steps, excluding index i) for each step index and timestamp.
// Values are 0 when fewer than 12 valid readings precede index i.
func computeCausalTrailing72hBG(steps []mpc.TimeStep) (map[string]float64, []float64) {
	const (
		winSteps   = 864 // 72h * 12 steps/hr
		minSamples = 12
	)
	byTS := make(map[string]float64, len(steps))
	byIdx := make([]float64, len(steps))
	var sum float64
	var cnt int
	for i := range steps {
		if cnt >= minSamples && sum > 0 {
			avg := sum / float64(cnt)
			byIdx[i] = avg
			byTS[steps[i].Timestamp] = avg
		}
		if steps[i].HasBG && steps[i].BGError > 0 {
			sum += steps[i].BGError
			cnt++
		}
		if i >= winSteps {
			old := steps[i-winSteps]
			if old.HasBG && old.BGError > 0 {
				sum -= old.BGError
				cnt--
			}
		}
	}
	return byTS, byIdx
}

// EvalOpenLoopStubbington evaluates Stubbington-Padova on holdout event windows.
func EvalOpenLoopStubbington(weightKg, baseBasal float64, params []float64, windows []optimizer.CalibrationWindow, autoBasal bool, trailing72hByTS map[string]float64) EvalMetrics {
	full := optimizer.PreserveUntunedParams(params)
	var predSeries, actSeries [][]float64
	sc := solver.NewScratchBuffer(stubbington.NumStates)
	for _, w := range windows {
		if len(w.Context) == 0 || len(w.Eval) == 0 {
			continue
		}
		m := stubbington.NewStubbingtonModel(weightKg, defaultTargetBG, baseBasal, 360.0)
		m.ApplyTuning(full)
		m.EnableAutoBasal = autoBasal
		m.AutoBasalGain = 1.5
		m.AutoBasalUpsideCapMult = stubbington.DefaultRolloutAutoBasalCapMult
		if trailing72hByTS != nil {
			m.SetTrailing72hBG(trailing72hByTS[w.Context[0].Timestamp])
		}
		if w.Context[0].HasBG && w.Context[0].BGError > 0 {
			m.InjectBG(w.Context[0].BGError)
		}
		var hrGuard stubbington.HRSpikeGuard
		for _, st := range w.Context {
			applyStubbingtonStepInputs(m, st, &hrGuard)
			integrateStubbingtonStep(m, st, sc)
		}
		if w.Eval[0].HasBG && w.Eval[0].BGError > 0 {
			m.InjectBGWithRate(w.Eval[0].BGError, observedSlope15m(w.Context, w.Eval[0].BGError))
		}
		preds := make([]float64, len(w.Eval))
		acts := make([]float64, len(w.Eval))
		for i, st := range w.Eval {
			applyStubbingtonStepInputs(m, st, &hrGuard)
			integrateStubbingtonStep(m, st, sc)
			preds[i] = m.GetBG()
			if st.HasBG && st.BGError > 0 {
				acts[i] = st.BGError
			}
		}
		predSeries = append(predSeries, preds)
		actSeries = append(actSeries, acts)
	}
	return ComputeMetrics(predSeries, actSeries, float64(stepMinutes))
}

// EvalLiveEnKFStubbington runs the live 5-min EnKF across the holdout split
// and scores hourly 1h / 2h posterior-mean rollouts after a 6h burn-in.
func EvalLiveEnKFStubbington(weightKg, baseBasal float64, params []float64, test []mpc.TimeStep, autoBasal bool, initTrailing72hBG float64) (m1h, m2h EvalMetrics, meanISM float64) {
	if len(test) < 84 {
		return ComputeMetrics(nil, nil, float64(stepMinutes)), ComputeMetrics(nil, nil, float64(stepMinutes)), math.NaN()
	}
	startBG := defaultTargetBG
	for _, s := range test {
		if s.HasBG && s.BGError > 0 {
			startBG = s.BGError
			break
		}
	}
	full := optimizer.PreserveUntunedParams(params)
	enkf := filter.NewEnKF(weightKg, baseBasal, 360.0, startBG, full, autoBasal)
	enkf.SetAutoBasalUpsideCapMult(stubbington.DefaultRolloutAutoBasalCapMult)
	if initTrailing72hBG > 0 {
		enkf.SetTrailing72hBG(initTrailing72hBG)
	} else {
		enkf.SetTrailing72hBG(startBG)
	}
	sc := solver.NewScratchBuffer(stubbington.NumStates)

	const burnIn = 72 // 6h EnKF warmup inside test
	var (
		p1, a1, p2, a2 [][]float64
		ismSum         float64
		ismN           int
	)
	rollout := func(base *stubbington.StubbingtonModel, startIdx, horizon int) (preds, acts []float64, obs int) {
		sm := base.Clone().(*stubbington.StubbingtonModel)
		sm.EnableAutoBasal = autoBasal
		sm.AutoBasalUpsideCapMult = stubbington.DefaultRolloutAutoBasalCapMult
		sm.OP5StateOverride = ""
		preds = make([]float64, 0, horizon)
		acts = make([]float64, 0, horizon)
		for k := 0; k < horizon && startIdx+1+k < len(test); k++ {
			st := test[startIdx+1+k]
			applyStubbingtonStepInputs(sm, st)
			integrateStubbingtonStep(sm, st, sc)
			preds = append(preds, sm.GetBG())
			if st.HasBG && st.BGError > 0 {
				acts = append(acts, st.BGError)
				obs++
			} else {
				acts = append(acts, 0)
			}
		}
		return preds, acts, obs
	}

	var hrGuard stubbington.HRSpikeGuard
	for idx, st := range test {
		ts, err := parseFlexibleTime(st.Timestamp)
		if err != nil {
			continue
		}
		enkf.PredictStep(st, ts, hrGuard.EffectiveActivityLevel(st.StepRate, st.HeartRateBPM, st.RestingHRBPM))
		if st.HasBG && st.BGError > 0 {
			enkf.AssimilateObservationWithContext(st.BGError, "cgm", filter.ObservationContext{
				ObsTime: ts.Add(stepMinutes * time.Minute),
			})
		}
		if idx < burnIn {
			continue
		}
		ismSum += enkf.MeanISM()
		ismN++
		if (idx-burnIn)%12 != 0 {
			continue
		}
		pm := enkf.PosteriorMeanModel()
		if len(test)-idx-1 >= 12 {
			pr, ac, obs := rollout(pm, idx, 12)
			if obs >= 6 {
				p1 = append(p1, pr)
				a1 = append(a1, ac)
			}
		}
		if len(test)-idx-1 >= 24 {
			pr, ac, obs := rollout(pm, idx, 24)
			if obs >= 12 {
				p2 = append(p2, pr)
				a2 = append(a2, ac)
			}
		}
	}
	if ismN > 0 {
		meanISM = ismSum / float64(ismN)
	} else {
		meanISM = math.NaN()
	}
	return ComputeMetrics(p1, a1, float64(stepMinutes)), ComputeMetrics(p2, a2, float64(stepMinutes)), meanISM
}

// CalibrateArmC runs the real Tier-1 (and optional Tier-2) 3-fold CV MAP
// pipelines with strict pre-commit clinical safety gates on the training split.
func CalibrateArmC(
	weightKg, baseBasal, vgPriorMult, ismPrior float64,
	trainWins []optimizer.CalibrationWindow,
	enableTier2 bool,
	autoBasal bool,
) CalibrationOutcome {
	if ismPrior <= 0 || math.IsNaN(ismPrior) || math.IsInf(ismPrior, 0) {
		ismPrior = 1.0
	}
	day0 := optimizer.DefaultStubbingtonParams()
	day0[0] = ismPrior
	day0[9] = vgPriorMult
	out := CalibrationOutcome{
		FinalTier: "day0_prior",
		Params:    append([]float64(nil), day0...),
	}
	if len(trainWins) < 3 {
		out.Tier1GateReason = fmt.Sprintf("skipped: only %d clean train windows (< 3)", len(trainWins))
		return out
	}
	autoBasalCfg := optimizer.AutoBasalConfig{
		AdaptiveBasalRateUHr: baseBasal,
		TargetBG:             defaultTargetBG,
	}
	_ = autoBasal

	// Tier 1: Metabolic 3-fold CV MAP centered at TDI/BaseBasal ismPrior.
	t1Promoted, t1Cand, t1ChampCV, t1ChalCV := optimizer.RunMultiWindowSystemIdPipelineWithISMPrior(
		weightKg, trainWins, day0, nil, ismPrior, false, autoBasalCfg,
	)
	out.Tier1Promoted = t1Promoted
	out.Tier1ChampCV = t1ChampCV
	out.Tier1ChalCV = t1ChalCV
	if t1Promoted && len(t1Cand) > 0 {
		reason := optimizer.CheckClinicalPreCommitGate(t1Cand, weightKg, baseBasal)
		if reason == "" {
			out.Tier1GatePassed = true
			out.AnyPromoted = true
			out.FinalTier = "tier1_metabolic"
			out.Params = optimizer.PreserveUntunedParams(t1Cand)
		} else {
			out.Tier1GateReason = reason
		}
	}

	// Tier 2: Structural 6D 3-fold CV MAP (VG, GER, KtrMultiplier, TauCGM + ISM, EGP).
	// If Tier-2 fails CV or its pre-commit gate, out.Params stays at the passing Tier-1
	// MAP fit (falling back to Day-0 only if Tier-1 did not pass).
	if enableTier2 && len(trainWins) >= 6 {
		out.Tier2Attempted = true
		t2Promoted, t2Cand, t2ChampCV, t2ChalCV := optimizer.RunTier2StructuralSystemIdPipelineWithISMPrior(
			weightKg, trainWins, out.Params, nil, vgPriorMult, ismPrior, false, autoBasalCfg,
		)
		out.Tier2Promoted = t2Promoted
		out.Tier2ChampCV = t2ChampCV
		out.Tier2ChalCV = t2ChalCV
		if t2Promoted && len(t2Cand) > 0 {
			reason := optimizer.CheckTier2StructuralPreCommitGate(t2Cand, weightKg, baseBasal)
			if reason == "" {
				out.Tier2GatePassed = true
				out.AnyPromoted = true
				out.FinalTier = "tier2_structural"
				out.Params = optimizer.PreserveUntunedParams(t2Cand)
			} else {
				out.Tier2GateReason = reason
			}
		} else if t2ChampCV > 0 && t2ChalCV > 0 {
			out.Tier2GateReason = fmt.Sprintf("cv_no_improve(champ=%.2f,chal=%.2f)", t2ChampCV, t2ChalCV)
		}
	}
	return out
}

// RunSubjectBenchmark executes ingestion, strict chronological splitting,
// and all 3 arms for a single subject inside its own isolated SQLite database.
func RunSubjectBenchmark(src SubjectSource, demo *SubjectDemographics, tmpDir string, cfg BenchConfig) (res SubjectResult) {
	t0 := time.Now()
	res = SubjectResult{SubjectID: src.SubjectID}
	defer func() {
		res.DurationSec = time.Since(t0).Seconds()
	}()

	db, dbPath, err := OpenIsolatedSubjectDB(tmpDir, src.SubjectID)
	if err != nil {
		res.Err = err.Error()
		return res
	}
	defer func() {
		_ = db.Close()
		if !cfg.KeepDBs {
			for _, suffix := range []string{"", "-wal", "-shm"} {
				_ = osRemoveQuiet(dbPath + suffix)
			}
		}
	}()

	stats, err := IngestSubjectToDB(db, src, demo)
	if err != nil {
		res.Err = fmt.Sprintf("ingest: %v", err)
		return res
	}
	res.Stats = stats

	steps, _, err := LoadTimelineFromDB(db)
	if err != nil {
		res.Err = fmt.Sprintf("timeline: %v", err)
		return res
	}
	train, test, splitTime, err := SplitTimeline(steps, cfg.TrainFrac)
	if err != nil {
		res.Err = fmt.Sprintf("split: %v", err)
		return res
	}
	res.TrainSteps = len(train)
	res.TestSteps = len(test)
	res.SplitTime = splitTime

	// Anchor fasting basal, TDI-scaled Day-0 ISM prior, and body composition strictly on train.
	res.BaseBasal = MeanDeliveredBasal(train)
	res.ISMPrior, res.TrainTDI, res.ISMPriorSource = ComputeDay0ISMPrior(train, res.BaseBasal)
	res.BodyComp = ComputeEffectiveBodyComposition(db, splitTime)
	bw := res.BodyComp.EffectiveWeightKg

	trainWins := BuildCleanTrainWindows(train, bw)
	holdoutWins := BuildHoldoutEventWindows(test, bw)
	res.TrainWins = len(trainWins)
	res.HoldoutWins = len(holdoutWins)

	if len(holdoutWins) == 0 {
		res.Err = "zero clean holdout event windows"
		return res
	}

	// Arm A: Stock UVA/Padova Baseline (neutral 1.00x).
	res.ArmA.OpenLoop = EvalOpenLoopUVA(bw, res.BaseBasal, holdoutWins)
	res.ArmA.EnKF1h, res.ArmA.EnKF2h = EvalRolling1h2hUVA(bw, res.BaseBasal, test)
	res.ArmA.MeanISM = math.NaN()

	bg72ByTS, bg72ByIdx := computeCausalTrailing72hBG(steps)
	initBG72 := 0.0
	if len(train) < len(bg72ByIdx) {
		initBG72 = bg72ByIdx[len(train)]
	}

	// Arm B: Stubbington-Padova v1.0 Day-0 (VG_prior + BW_eff + TDI-scaled ISM_prior).
	day0Params := optimizer.DefaultStubbingtonParams()
	day0Params[0] = res.ISMPrior
	day0Params[9] = res.BodyComp.VGPriorMult
	res.ArmB.OpenLoop = EvalOpenLoopStubbington(bw, res.BaseBasal, day0Params, holdoutWins, cfg.AutoBasal, bg72ByTS)
	res.ArmB.EnKF1h, res.ArmB.EnKF2h, res.ArmB.MeanISM = EvalLiveEnKFStubbington(bw, res.BaseBasal, day0Params, test, cfg.AutoBasal, initBG72)

	// Arm C: Stubbington-Padova v1.0 + Automated Tier-1 / Tier-2 MAP (fit on train only).
	res.Cal = CalibrateArmC(bw, res.BaseBasal, res.BodyComp.VGPriorMult, res.ISMPrior, trainWins, cfg.EnableTier2, cfg.AutoBasal)
	_ = SaveChampionToDB(db, res.Cal.Params, res.Cal.Tier1ChalCV, res.Cal.FinalTier, res.Cal.AnyPromoted, bw)
	res.ArmC.OpenLoop = EvalOpenLoopStubbington(bw, res.BaseBasal, res.Cal.Params, holdoutWins, cfg.AutoBasal, bg72ByTS)
	res.ArmC.EnKF1h, res.ArmC.EnKF2h, res.ArmC.MeanISM = EvalLiveEnKFStubbington(bw, res.BaseBasal, res.Cal.Params, test, cfg.AutoBasal, initBG72)
	return res
}
