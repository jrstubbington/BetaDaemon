package main

import (
	"database/sql"
	"fmt"
	"math"
	"os"
	"sort"
	"sync"
	"testing"
	"time"

	"betadaemon/core/model/stubbington"
	"betadaemon/core/mpc"
	"betadaemon/core/optimizer"
	"betadaemon/core/optimizer/cmaes"
	"betadaemon/core/solver"
)

type ablationCaseWindow struct {
	CSID         int
	Label        string
	Timestamp    string
	CarbsG       float64
	FatG         float64
	ProteinG     float64
	SugarsG      float64
	GI           float64
	WarmupHours  float64
	TailHours    float64
	Window       optimizer.CalibrationWindow
	Bounds       optimizer.DynamicWindowBounds
	IsHoldout    bool
}

type ablationWindowResult struct {
	CSID      int
	Label     string
	ObsCount  int
	RMSE      float64
	ClarkeA   float64
	CGEGAAcc  float64
	RateZoneD float64
	PeakErr   float64
	ValleyErr float64
	AmpErr    float64
	PeakBias  float64
	ValBias   float64
	SwingBias float64
	RateMAE15 float64
	Preds     []float64
	Acts      []float64
}

type ablationArmResult struct {
	Name          string
	Params        []float64
	PooledRMSE    float64
	TrainRMSE     float64
	HoldoutRMSE   float64
	ClarkeZoneA   float64
	CGEGAAcc      float64
	RateZoneD     float64
	MeanAmpErr    float64
	MeanPeakErr   float64
	MeanValleyErr float64
	MeanSwingBias float64
	MeanPeakBias  float64
	MeanValBias   float64
	RateMAE15     float64
	TotalObs      int
	TotalRatePts  int
	PerWindow     []ablationWindowResult
}

type mealBypassConfig struct {
	Mode  string // "", "sugars_duodenum", "gi_duodenum"
	Alpha float64
}

type modelConfigHook func(m *stubbington.StubbingtonModel)

func stepTimeInExclusions(rawTS string, exclusions []optimizer.ExclusionInterval) bool {
	if len(exclusions) == 0 || rawTS == "" {
		return false
	}
	ts, err := parseFlexibleTimestamp(rawTS)
	if err != nil || ts.IsZero() {
		return false
	}
	stepStart := ts.UTC()
	stepEnd := stepStart.Add(5 * time.Minute)
	for _, ex := range exclusions {
		if ex.Start.IsZero() || ex.End.IsZero() {
			continue
		}
		exStart := ex.Start.UTC()
		exEnd := ex.End.UTC()
		if !exEnd.After(exStart) {
			continue
		}
		if stepStart.Before(exEnd) && stepEnd.After(exStart) {
			return true
		}
	}
	return false
}

func computeMealBypassMg(step mpc.TimeStep, cfg mealBypassConfig) float64 {
	if cfg.Alpha <= 0 || step.CarbsG <= 0 {
		return 0.0
	}
	switch cfg.Mode {
	case "sugars_duodenum":
		if step.SugarsG <= 0 {
			return 0.0
		}
		bypassG := cfg.Alpha * step.SugarsG
		if bypassG > step.CarbsG {
			bypassG = step.CarbsG
		}
		return bypassG * 1000.0
	case "gi_duodenum":
		giFrac := 0.0
		if step.GlycemicIndex > 55.0 {
			giFrac = (step.GlycemicIndex - 55.0) / 45.0
			if giFrac > 1.0 {
				giFrac = 1.0
			}
		}
		fastCarbsG := math.Max(step.SugarsG, step.CarbsG*giFrac)
		if fastCarbsG <= 0 {
			return 0.0
		}
		bypassG := cfg.Alpha * fastCarbsG
		if bypassG > step.CarbsG {
			bypassG = step.CarbsG
		}
		return bypassG * 1000.0
	default:
		return 0.0
	}
}

func applyDuodenalCarbBypass(m *stubbington.StubbingtonModel, bypassMg float64) {
	if bypassMg <= 0 || m.State[stubbington.StateQstoFat] < 5000.0 {
		return
	}
	remaining := bypassMg
	pools := []int{
		stubbington.StateQsto2Carb,
		stubbington.StateQsto1Carb,
		stubbington.StateQsto_LipidBound,
	}
	transferred := 0.0
	for _, idx := range pools {
		if remaining <= 0 {
			break
		}
		avail := m.State[idx]
		if avail <= 0 {
			continue
		}
		take := math.Min(avail, remaining)
		m.State[idx] -= take
		transferred += take
		remaining -= take
	}
	m.State[stubbington.StateQgutCarb] += transferred
}

func simulateAblationWindow(
	weight float64,
	params []float64,
	win optimizer.CalibrationWindow,
	medDoses []optimizer.MedicationDose,
	exclusions []optimizer.ExclusionInterval,
	autoBasal bool,
	bypassCfg mealBypassConfig,
	hook modelConfigHook,
	scratch *solver.ScratchBuffer,
) (preds, acts []float64) {
	ctx := win.Context
	eval := win.Eval
	if len(ctx) == 0 || len(eval) == 0 {
		return nil, nil
	}

	useHasBG := false
	for _, s := range ctx {
		if s.HasBG {
			useHasBG = true
			break
		}
	}
	if !useHasBG {
		for _, s := range eval {
			if s.HasBG {
				useHasBG = true
				break
			}
		}
	}

	hasObs := func(s mpc.TimeStep) bool {
		if s.BGError <= 0 {
			return false
		}
		if useHasBG {
			return s.HasBG
		}
		return true
	}

	startingBG := 110.0
	startIdx := 0
	for i, step := range ctx {
		if hasObs(step) {
			startingBG = step.BGError
			startIdx = i
			break
		}
	}

	basal := ctx[startIdx].BasalRateUHr
	if basal <= 0 {
		basal = 0.75
	}
	m := stubbington.NewStubbingtonModel(weight, 110.0, basal, ctx[startIdx].TimeSinceMeal)
	m.ApplyTuning(params)
	m.EnableAutoBasal = autoBasal
	if hook != nil {
		hook(m)
	}
	m.InjectBG(startingBG)

	if scratch == nil {
		scratch = solver.NewScratchBuffer(stubbington.NumStates)
	}

	var recentBGs []float64
	medIdx := 0
	if startTS, err := time.Parse(time.RFC3339, ctx[startIdx].Timestamp); err == nil {
		medIdx = optimizer.PreseedStimulantPKState(m, startTS, medDoses)
	}

	applyStep := func(step mpc.TimeStep) {
		if step.BasalRateUHr > 0 {
			m.SetBasalRate(step.BasalRateUHr)
		}
		m.SetTimeSinceMeal(step.TimeSinceMeal)
		if ts, err := time.Parse(time.RFC3339, step.Timestamp); err == nil {
			loc := ts.Local()
			m.SetWallClockHour(float64(loc.Hour()) + float64(loc.Minute())/60.0)
			for medIdx < len(medDoses) {
				dt, derr := time.Parse(time.RFC3339, medDoses[medIdx].Timestamp)
				if derr != nil {
					medIdx++
					continue
				}
				if dt.Before(ts.Add(5 * time.Minute)) {
					m.AddStimulantDose(medDoses[medIdx].DoseMg, medDoses[medIdx].Medication == "adderall_xr")
					medIdx++
				} else {
					break
				}
			}
		}
		act := step.StepRate / 120.0
		if act > 1.0 {
			act = 1.0
		}
		m.SetActivityLevel(act)
		if step.CarbsG > 0 || step.FatG > 0 || step.ProteinG > 0 {
			m.AddMeal(step.CarbsG, step.SugarsG, step.FatG, step.ProteinG, step.FiberG, step.GlycemicIndex)
			if bypassMg := computeMealBypassMg(step, bypassCfg); bypassMg > 0 {
				applyDuodenalCarbBypass(m, bypassMg)
			}
		}
		if step.ActiveInsulin > 0 {
			m.AddInsulin(step.ActiveInsulin)
		}
	}

	for i := startIdx; i < len(ctx); i++ {
		applyStep(ctx[i])
		if hasObs(ctx[i]) {
			recentBGs = append(recentBGs, ctx[i].BGError)
			if len(recentBGs) > 3 {
				recentBGs = recentBGs[1:]
			}
		}
		for t := 0.0; t < 5.0; t += 1.0 {
			next := solver.IntegrateFast(t, m.GetStateVector(), 1.0, m.EquationsInto, scratch)
			m.SetStateVector(next)
		}
	}

	if len(recentBGs) > 0 {
		latest := recentBGs[len(recentBGs)-1]
		rate := 0.0
		if len(recentBGs) == 3 {
			rate = (recentBGs[2] - recentBGs[0]) / 10.0
		} else if len(recentBGs) == 2 {
			rate = (recentBGs[1] - recentBGs[0]) / 5.0
		}
		m.InjectBGWithRate(latest, rate)
	}

	preds = make([]float64, len(eval))
	acts = make([]float64, len(eval))
	for i, step := range eval {
		applyStep(step)
		for t := 0.0; t < 5.0; t += 1.0 {
			next := solver.IntegrateFast(t, m.GetStateVector(), 1.0, m.EquationsInto, scratch)
			m.SetStateVector(next)
		}
		preds[i] = m.GetBG()
		if hasObs(step) && !stepTimeInExclusions(step.Timestamp, exclusions) {
			acts[i] = step.BGError
		}
	}
	return preds, acts
}

func evaluateArm(
	name string,
	weight float64,
	cases []ablationCaseWindow,
	params []float64,
	medDoses []optimizer.MedicationDose,
	exclusions []optimizer.ExclusionInterval,
	autoBasal bool,
	bypassCfg mealBypassConfig,
	hook modelConfigHook,
) ablationArmResult {
	res := ablationArmResult{
		Name:      name,
		Params:    append([]float64(nil), params...),
		PerWindow: make([]ablationWindowResult, len(cases)),
	}

	var wg sync.WaitGroup
	for i := range cases {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			cw := cases[idx]
			scratch := solver.NewScratchBuffer(stubbington.NumStates)
			preds, acts := simulateAblationWindow(weight, params, cw.Window, medDoses, exclusions, autoBasal, bypassCfg, hook, scratch)

			wr := ablationWindowResult{
				CSID:  cw.CSID,
				Label: cw.Label,
				Preds: preds,
				Acts:  acts,
			}

			var sumSE float64
			minP, maxP := math.MaxFloat64, -math.MaxFloat64
			minA, maxA := math.MaxFloat64, -math.MaxFloat64
			zoneACount := 0
			for k := range preds {
				if acts[k] <= 0 {
					continue
				}
				wr.ObsCount++
				diff := preds[k] - acts[k]
				sumSE += diff * diff
				if ClarkeZone(preds[k], acts[k]) == "A" {
					zoneACount++
				}
				if preds[k] < minP {
					minP = preds[k]
				}
				if preds[k] > maxP {
					maxP = preds[k]
				}
				if acts[k] < minA {
					minA = acts[k]
				}
				if acts[k] > maxA {
					maxA = acts[k]
				}
			}

			if wr.ObsCount > 0 {
				wr.RMSE = math.Sqrt(sumSE / float64(wr.ObsCount))
				wr.ClarkeA = float64(zoneACount) / float64(wr.ObsCount) * 100.0
				wr.PeakBias = maxP - maxA
				wr.ValBias = minP - minA
				wr.PeakErr = math.Abs(wr.PeakBias)
				wr.ValleyErr = math.Abs(wr.ValBias)
				wr.AmpErr = 0.5 * (wr.PeakErr + wr.ValleyErr)
				wr.SwingBias = (maxP - minP) - (maxA - minA)
			}

			cg := CGEGA(preds, acts, 5.0)
			wr.CGEGAAcc = cg.OverallAccurate
			ratePts := cg.RateZoneA + cg.RateZoneB + cg.RateZoneC + cg.RateZoneD + cg.RateZoneE
			if ratePts > 0 {
				wr.RateZoneD = float64(cg.RateZoneD) / float64(ratePts) * 100.0
			}

			var sumRateAE float64
			ratePairs := 0
			for k := 3; k < len(preds); k++ {
				if acts[k] > 0 && acts[k-3] > 0 {
					rPred := (preds[k] - preds[k-3]) / 15.0
					rAct := (acts[k] - acts[k-3]) / 15.0
					sumRateAE += math.Abs(rPred - rAct)
					ratePairs++
				}
			}
			if ratePairs > 0 {
				wr.RateMAE15 = sumRateAE / float64(ratePairs)
			}

			res.PerWindow[idx] = wr
		}(i)
	}
	wg.Wait()

	var totalSE, trainSE, holdSE float64
	var trainObs, holdObs int
	var totalZoneA, totalRatePts int
	var sumCGEGAAccWeighted, sumRateDWeighted float64
	var sumRateAE float64
	var totalRatePairs int
	var sumAmpErr, sumPeakErr, sumValErr, sumSwingBias, sumPeakBias, sumValBias float64
	validWins := 0

	for idx, wr := range res.PerWindow {
		if wr.ObsCount == 0 {
			continue
		}
		validWins++
		se := wr.RMSE * wr.RMSE * float64(wr.ObsCount)
		totalSE += se
		res.TotalObs += wr.ObsCount
		if cases[idx].IsHoldout {
			holdSE += se
			holdObs += wr.ObsCount
		} else {
			trainSE += se
			trainObs += wr.ObsCount
		}

		for k := range wr.Preds {
			if wr.Acts[k] > 0 && ClarkeZone(wr.Preds[k], wr.Acts[k]) == "A" {
				totalZoneA++
			}
		}

		cg := CGEGA(wr.Preds, wr.Acts, 5.0)
		ratePts := cg.RateZoneA + cg.RateZoneB + cg.RateZoneC + cg.RateZoneD + cg.RateZoneE
		if ratePts > 0 {
			totalRatePts += ratePts
			sumCGEGAAccWeighted += cg.OverallAccurate * float64(ratePts)
			sumRateDWeighted += float64(cg.RateZoneD) * 100.0
		}

		for k := 3; k < len(wr.Preds); k++ {
			if wr.Acts[k] > 0 && wr.Acts[k-3] > 0 {
				rPred := (wr.Preds[k] - wr.Preds[k-3]) / 15.0
				rAct := (wr.Acts[k] - wr.Acts[k-3]) / 15.0
				sumRateAE += math.Abs(rPred - rAct)
				totalRatePairs++
			}
		}

		sumAmpErr += wr.AmpErr
		sumPeakErr += wr.PeakErr
		sumValErr += wr.ValleyErr
		sumSwingBias += wr.SwingBias
		sumPeakBias += wr.PeakBias
		sumValBias += wr.ValBias
	}

	if res.TotalObs > 0 {
		res.PooledRMSE = math.Sqrt(totalSE / float64(res.TotalObs))
		res.ClarkeZoneA = float64(totalZoneA) / float64(res.TotalObs) * 100.0
	}
	if trainObs > 0 {
		res.TrainRMSE = math.Sqrt(trainSE / float64(trainObs))
	}
	if holdObs > 0 {
		res.HoldoutRMSE = math.Sqrt(holdSE / float64(holdObs))
	}
	if totalRatePts > 0 {
		res.TotalRatePts = totalRatePts
		res.CGEGAAcc = sumCGEGAAccWeighted / float64(totalRatePts)
		res.RateZoneD = sumRateDWeighted / float64(totalRatePts)
	}
	if totalRatePairs > 0 {
		res.RateMAE15 = sumRateAE / float64(totalRatePairs)
	}
	if validWins > 0 {
		n := float64(validWins)
		res.MeanAmpErr = sumAmpErr / n
		res.MeanPeakErr = sumPeakErr / n
		res.MeanValleyErr = sumValErr / n
		res.MeanSwingBias = sumSwingBias / n
		res.MeanPeakBias = sumPeakBias / n
		res.MeanValBias = sumValBias / n
	}
	return res
}

func evalObjectiveOnWindows(
	weight float64,
	fullParams []float64,
	windows []ablationCaseWindow,
	medDoses []optimizer.MedicationDose,
	exclusions []optimizer.ExclusionInterval,
	autoBasal bool,
	derivWeight float64,
) (loss float64, obsCount int) {
	var sumSE, sumRateAE float64
	var ratePairs int
	scratch := solver.NewScratchBuffer(stubbington.NumStates)
	for _, cw := range windows {
		preds, acts := simulateAblationWindow(weight, fullParams, cw.Window, medDoses, exclusions, autoBasal, mealBypassConfig{}, nil, scratch)
		for k := range preds {
			if acts[k] <= 0 {
				continue
			}
			d := preds[k] - acts[k]
			if math.IsNaN(d) || math.IsInf(d, 0) {
				return math.MaxFloat64, 0
			}
			sumSE += d * d
			obsCount++
		}
		if derivWeight > 0 {
			for k := 3; k < len(preds); k++ {
				if acts[k] > 0 && acts[k-3] > 0 {
					rPred := (preds[k] - preds[k-3]) / 15.0
					rAct := (acts[k] - acts[k-3]) / 15.0
					sumRateAE += math.Abs(rPred - rAct)
					ratePairs++
				}
			}
		}
	}
	if obsCount == 0 {
		return math.MaxFloat64, 0
	}
	rmse := math.Sqrt(sumSE / float64(obsCount))
	rateMAE := 0.0
	if ratePairs > 0 {
		rateMAE = sumRateAE / float64(ratePairs)
	}
	return rmse + derivWeight*rateMAE, obsCount
}

func fitMAPBatch(
	baseParams []float64,
	specs []optimizer.MAPParamSpec,
	weight float64,
	trainWindows []ablationCaseWindow,
	medDoses []optimizer.MedicationDose,
	exclusions []optimizer.ExclusionInterval,
	autoBasal bool,
	derivWeight float64,
) ([]float64, float64) {
	d := len(specs)
	bounds := make([][2]float64, d)
	for k, s := range specs {
		bounds[k] = [2]float64{(s.Min - s.Prior) / s.Sigma, (s.Max - s.Prior) / s.Sigma}
	}

	fromU := func(u []float64) []float64 {
		active := make([]float64, d)
		for k, s := range specs {
			v := s.Prior
			if k < len(u) {
				v += s.Sigma * u[k]
			}
			if v < s.Min {
				v = s.Min
			} else if v > s.Max {
				v = s.Max
			}
			active[k] = v
		}
		return active
	}

	batchEval := func(candidates [][]float64) []float64 {
		costs := make([]float64, len(candidates))
		var wg sync.WaitGroup
		for i, u := range candidates {
			wg.Add(1)
			go func(idx int, uVec []float64) {
				defer wg.Done()
				active := fromU(uVec)
				full := optimizer.ExpandMAPParamsWithSpecs(baseParams, active, specs)
				dataLoss, obs := evalObjectiveOnWindows(weight, full, trainWindows, medDoses, exclusions, autoBasal, derivWeight)
				if obs == 0 || math.IsInf(dataLoss, 0) || math.IsNaN(dataLoss) {
					costs[idx] = math.MaxFloat64
					return
				}
				costs[idx] = dataLoss + optimizer.ComputeMAPPenaltyWithSpecs(active, obs, specs)
			}(i, u)
		}
		wg.Wait()
		return costs
	}

	uSigma0 := 0.25 / 0.30
	if uSigma0 < 0.35 {
		uSigma0 = 0.35
	} else if uSigma0 > 1.0 {
		uSigma0 = 1.0
	}

	xStart := optimizer.ExtractMAPParamsWithSpecs(baseParams, specs)
	uStart := make([]float64, d)
	dist := 0.0
	for k, s := range specs {
		uStart[k] = (xStart[k] - s.Prior) / s.Sigma
		dist += math.Abs(uStart[k])
	}

	opts := cmaes.Options{
		MaxGenerations: 45,
		PopulationSize: 12,
		Sigma0:         uSigma0,
		Bounds:         bounds,
		Seed:           42,
	}
	bestU, bestLoss := cmaes.OptimizeBatch(batchEval, uStart, opts)

	if dist > 0.20 {
		opts.Seed = 43
		uPrior := make([]float64, d)
		priorU, priorLoss := cmaes.OptimizeBatch(batchEval, uPrior, opts)
		if priorLoss < bestLoss {
			bestLoss = priorLoss
			bestU = priorU
		}
	}

	bestActive := fromU(bestU)
	return optimizer.ExpandMAPParamsWithSpecs(baseParams, bestActive, specs), bestLoss
}

type loadedAblationData struct {
	Weight         float64
	ChampionParams []float64
	CoherentCases  []ablationCaseWindow
	TrainCases     []ablationCaseWindow
	HoldoutCases   []ablationCaseWindow
	MedDoses       []optimizer.MedicationDose
	Exclusions     []optimizer.ExclusionInterval
}

func loadAblationBenchmark(t *testing.T) (*loadedAblationData, func()) {
	t.Helper()
	const dbPath = "../../data/betadaemon.db"
	if _, err := os.Stat(dbPath); err != nil {
		t.Skipf("skipping ablation benchmark: %s not found (%v)", dbPath, err)
	}
	roConn, err := sql.Open("sqlite3", fmt.Sprintf("file:%s?mode=ro", dbPath))
	if err != nil {
		t.Skipf("unable to open %s read-only: %v", dbPath, err)
	}

	oldDB := db
	db = roConn
	cleanup := func() {
		db = oldDB
		roConn.Close()
	}

	pinned := FetchCaseStudies()
	if len(pinned) == 0 {
		cleanup()
		t.Skip("no pinned case studies")
	}

	weight := 81.87
	params := FetchChampionParameters()
	clinicalICR := GetUserSettings().ICR
	exclusions, _ := GetExclusionWindows(nil, nil)
	optExclusions := toOptimizerExclusions(exclusions)

	type csEntry struct {
		cs     PinnedCaseStudy
		evTime time.Time
	}
	var entries []csEntry
	for i := len(pinned) - 1; i >= 0; i-- {
		ts, parseErr := parseFlexibleTimestamp(pinned[i].EventTimestamp)
		if parseErr != nil {
			continue
		}
		entries = append(entries, csEntry{cs: pinned[i], evTime: ts.UTC()})
	}
	sort.Slice(entries, func(i, j int) bool {
		return entries[i].evTime.Before(entries[j].evTime)
	})

	minTime, maxTime := entries[0].evTime, entries[0].evTime
	for _, e := range entries {
		if e.evTime.Before(minTime) {
			minTime = e.evTime
		}
		if e.evTime.After(maxTime) {
			maxTime = e.evTime
		}
	}

	spanStart := minTime.Add(-time.Duration(optimizer.MaxWarmupSteps)*5*time.Minute - 10*time.Minute).Truncate(5 * time.Minute)
	spanEnd := maxTime.Add(time.Duration(optimizer.MaxTailSteps)*5*time.Minute + 10*time.Minute).Truncate(5 * time.Minute)
	numSteps := int(math.Ceil(spanEnd.Sub(spanStart).Minutes() / 5.0))
	spanHistory := spreadMealMacros(FetchHistoryIntervals(spanStart, numSteps))

	rawMeds, _ := GetMedicationDosesInRange(spanStart.Add(-48*time.Hour), spanEnd)
	medDoses := make([]optimizer.MedicationDose, 0, len(rawMeds))
	for _, md := range rawMeds {
		medDoses = append(medDoses, optimizer.MedicationDose{
			ID: md.ID, Timestamp: md.Timestamp, Medication: md.Medication, DoseMg: md.DoseMg, Notes: md.Notes,
		})
	}

	dynCfg := optimizer.DefaultDynamicWindowConfig()
	dynCfg.WeightKg = weight
	dynCfg.ModelParams = params
	dynCfg.AutoBasal = true

	var coherent, train, holdout []ablationCaseWindow
	for _, e := range entries {
		okCoher, reason, _, _ := CheckDayDataCoherence(e.evTime, clinicalICR)
		evalStartTime := e.evTime.Add(-5 * time.Minute).Truncate(5 * time.Minute)
		evalStartIdx := int(math.Round(evalStartTime.Sub(spanStart).Minutes() / 5.0))
		if evalStartIdx < optimizer.MaxWarmupSteps || evalStartIdx+optimizer.MaxTailSteps > len(spanHistory) {
			t.Logf("CS#%-2d skipped out-of-span", e.cs.ID)
			continue
		}
		dynWin, bounds, ok := optimizer.BuildDynamicCalibrationWindow(spanHistory, evalStartIdx, dynCfg, optExclusions...)
		if !okCoher || !ok {
			t.Logf("Excluded CS#%-2d (%s): coherent=%v (%s) dynOK=%v", e.cs.ID, e.cs.Label, okCoher, reason, ok)
			continue
		}

		// Sum anchor meal macros (including sugars/GI) around anchor
		var sugarsG, giWeighted, giCarbs float64
		aStart := evalStartIdx - 2
		if aStart < 0 {
			aStart = 0
		}
		aEnd := evalStartIdx + 9
		if aEnd > len(spanHistory) {
			aEnd = len(spanHistory)
		}
		for k := aStart; k < aEnd; k++ {
			sugarsG += spanHistory[k].SugarsG
			if spanHistory[k].GlycemicIndex > 0 && spanHistory[k].CarbsG > 0 {
				giWeighted += spanHistory[k].GlycemicIndex * spanHistory[k].CarbsG
				giCarbs += spanHistory[k].CarbsG
			}
		}
		meanGI := 0.0
		if giCarbs > 0 {
			meanGI = giWeighted / giCarbs
		}

		idx := len(coherent)
		isHold := (idx%3 == 1)
		cw := ablationCaseWindow{
			CSID:        e.cs.ID,
			Label:       e.cs.Label,
			Timestamp:   e.evTime.Format("2006-01-02 15:04"),
			CarbsG:      bounds.AnchorCarbsG,
			FatG:        bounds.AnchorFatG,
			ProteinG:    bounds.AnchorProteinG,
			SugarsG:     sugarsG,
			GI:          meanGI,
			WarmupHours: float64(bounds.WarmupSteps) * 5.0 / 60.0,
			TailHours:   float64(bounds.TailSteps) * 5.0 / 60.0,
			Window:      dynWin,
			Bounds:      bounds,
			IsHoldout:   isHold,
		}
		coherent = append(coherent, cw)
		if isHold {
			holdout = append(holdout, cw)
		} else {
			train = append(train, cw)
		}
	}

	return &loadedAblationData{
		Weight:         weight,
		ChampionParams: params,
		CoherentCases:  coherent,
		TrainCases:     train,
		HoldoutCases:   holdout,
		MedDoses:       medDoses,
		Exclusions:     optExclusions,
	}, cleanup
}

func logChampionAudit(t *testing.T, params []float64, obsCount int) {
	t.Helper()
	t.Logf("=== STEP 1: READ-ONLY AUDIT OF ACTIVE CHAMPION TIME CONSTANTS (obs=%d) ===", obsCount)
	for _, spec := range optimizer.MAPParamSpecs {
		val := params[spec.Index]
		z := (val - spec.Prior) / spec.Sigma
		fracRange := (val - spec.Min) / (spec.Max - spec.Min) * 100.0
		t.Logf("  MAP %-14s (p[%2d]): val=%6.4f | prior=%4.2f ± %4.2f (z=%+5.2fσ) | bounds=[%4.2f, %4.2f] (%4.1f%% of range)",
			spec.Name, spec.Index, val, spec.Prior, spec.Sigma, z, spec.Min, spec.Max, fracRange)
	}
	ref := stubbington.NewStubbingtonModel(81.87, 110.0, 0.75, 360.0)
	tuned := stubbington.NewStubbingtonModel(81.87, 110.0, 0.75, 360.0)
	tuned.ApplyTuning(params)

	t.Logf("  Frozen time constants & effective champion kinetics:")
	t.Logf("    p[3]  IAS           = %.4f (FROZEN; KReceptor=%.4f /min [τ=%.1fm], KGlut4=%.4f /min, P2U_slow=%.4f /min FracSlow=%.2f)",
		params[3], tuned.Disposal.KReceptor, 1.0/tuned.Disposal.KReceptor, tuned.Disposal.KGlut4, tuned.Disposal.P2U_slow, tuned.Disposal.FracSlow)
	t.Logf("    p[16] KtrMultiplier = %.4f (BaseKtr: %.4f->%.4f /min, FiaspKtr: %.4f->%.4f /min, KLymph=%.4f /min)",
		params[16], ref.Params.BaseKtr, tuned.Insulin.BaseKtr, ref.Params.FiaspKtr, tuned.Insulin.FiaspKtr, tuned.Insulin.KLymph)
	t.Logf("    p[1]  GER           = %.4f (Kmax: %.4f->%.4f, Kmin: %.4f->%.4f, KGri: %.4f->%.4f, KemptFat: %.4f->%.4f, KemptProt: %.4f->%.4f)",
		params[1], ref.Params.Kmax, tuned.Gut.Kmax, ref.Params.Kmin, tuned.Gut.Kmin, ref.Params.KGri, tuned.Gut.KGri,
		ref.Params.KemptFat, tuned.Gut.KemptFat, ref.Params.KemptProt, tuned.Gut.KemptProt)
	t.Logf("    Gut BaseKabs        = %.4f /min [τ=%.1fm] (FROZEN, GI-only modulation, not scaled by GER)",
		tuned.Gut.BaseKabs, 1.0/tuned.Gut.BaseKabs)
	t.Logf("    p[13] TauCGM        = %.4f (%.1f min, FROZEN)", params[13], tuned.Sensor.TauCGM)
}

func logArmSummaryTable(t *testing.T, arms []ablationArmResult) {
	t.Helper()
	t.Logf("=== SIDE-BY-SIDE ABLATION COMPARISON (12 Coherent Case Studies, Dynamic Bounds, autoBasal=true) ===")
	t.Logf("%-28s | %7s | %7s | %7s | %7s | %6s | %8s | %9s | %7s | %s",
		"Arm", "PoolRMSE", "HoldRMSE", "ClarkeA%", "CGEGA%", "RateD%", "AmpErr", "SwingBias", "dG/dtMAE", "MAP Params [ISM,GER,EGP,Ktr,IAS]")
	for _, a := range arms {
		t.Logf("%-28s | %7.2f | %7.2f | %6.2f%% | %6.2f%% | %5.2f%% | %8.2f | %+9.2f | %7.3f | [%.2f, %.2f, %.2f, %.2f, %.2f]",
			a.Name, a.PooledRMSE, a.HoldoutRMSE, a.ClarkeZoneA, a.CGEGAAcc, a.RateZoneD,
			a.MeanAmpErr, a.MeanSwingBias, a.RateMAE15,
			a.Params[0], a.Params[1], a.Params[2], a.Params[16], a.Params[3])
	}
}

func logTopDeltas(t *testing.T, base, other ablationArmResult, cases []ablationCaseWindow) {
	t.Helper()
	type deltaRow struct {
		csid     int
		label    string
		baseRMSE float64
		newRMSE  float64
		dRMSE    float64
		dAmp     float64
		dCGEGA   float64
	}
	var rows []deltaRow
	for i := range cases {
		bw := base.PerWindow[i]
		nw := other.PerWindow[i]
		rows = append(rows, deltaRow{
			csid:     cases[i].CSID,
			label:    cases[i].Label,
			baseRMSE: bw.RMSE,
			newRMSE:  nw.RMSE,
			dRMSE:    nw.RMSE - bw.RMSE,
			dAmp:     nw.AmpErr - bw.AmpErr,
			dCGEGA:   nw.CGEGAAcc - bw.CGEGAAcc,
		})
	}
	sort.Slice(rows, func(i, j int) bool { return rows[i].dRMSE < rows[j].dRMSE })
	t.Logf("  -- Top Improvements / Regressions for [%s] vs [%s] --", other.Name, base.Name)
	for i := 0; i < 3 && i < len(rows); i++ {
		r := rows[i]
		t.Logf("    BEST #%d: CS#%-2d (%-28s) RMSE %5.1f -> %5.1f (%+5.1f) | AmpErr %+5.1f | CGEGA %+5.1f%%",
			i+1, r.csid, r.label, r.baseRMSE, r.newRMSE, r.dRMSE, r.dAmp, r.dCGEGA)
	}
	for i := len(rows) - 1; i >= len(rows)-3 && i >= 0; i-- {
		r := rows[i]
		t.Logf("    WORST  : CS#%-2d (%-28s) RMSE %5.1f -> %5.1f (%+5.1f) | AmpErr %+5.1f | CGEGA %+5.1f%%",
			r.csid, r.label, r.baseRMSE, r.newRMSE, r.dRMSE, r.dAmp, r.dCGEGA)
	}
}

func logTrajectorySlices(t *testing.T, csID int, cases []ablationCaseWindow, arms ...ablationArmResult) {
	t.Helper()
	idx := -1
	for i, cw := range cases {
		if cw.CSID == csID {
			idx = i
			break
		}
	}
	if idx < 0 {
		return
	}
	cw := cases[idx]
	t.Logf("=== TRAJECTORY SLICES: CS#%d (%s | C=%.0fg Sug=%.0fg F=%.0fg P=%.0fg GI=%.0f) ===",
		cw.CSID, cw.Label, cw.CarbsG, cw.SugarsG, cw.FatG, cw.ProteinG, cw.GI)
	// steps: 5m per step, T+30m = idx 5, T+60m = idx 11, ...
	steps := []int{5, 11, 17, 23, 35, 47, 71, 95, 119, 143}
	for _, k := range steps {
		if k >= len(arms[0].PerWindow[idx].Acts) {
			continue
		}
		act := arms[0].PerWindow[idx].Acts[k]
		line := fmt.Sprintf("  T+%3dm: Actual=%5.1f", (k+1)*5, act)
		for _, a := range arms {
			line += fmt.Sprintf(" | %-18s=%5.1f", a.Name, a.PerWindow[idx].Preds[k])
		}
		t.Logf("%s", line)
	}
}

func TestDampingAblationComparison(t *testing.T) {
	if os.Getenv("RUN_DAMPING_ABLATION") != "1" {
		t.Skip("skipping damping ablation study (set RUN_DAMPING_ABLATION=1 to run)")
	}

	data, cleanup := loadAblationBenchmark(t)
	defer cleanup()

	baseline := evaluateArm("Baseline (Champ #1307)", data.Weight, data.CoherentCases, data.ChampionParams, data.MedDoses, data.Exclusions, true, mealBypassConfig{}, nil)
	logChampionAudit(t, data.ChampionParams, baseline.TotalObs)

	// Sanity check autoBasal=true vs autoBasal=false on Baseline
	baselineNoAB := evaluateArm("Baseline (autoBasal=false)", data.Weight, data.CoherentCases, data.ChampionParams, data.MedDoses, data.Exclusions, false, mealBypassConfig{}, nil)
	t.Logf("=== BASELINE PER-CASE SANITY CHECK (autoBasal=true vs autoBasal=false) ===")
	t.Logf("  Pooled: autoBasal=true RMSE=%.2f | autoBasal=false RMSE=%.2f", baseline.PooledRMSE, baselineNoAB.PooledRMSE)
	for i, cw := range data.CoherentCases {
		split := "TRAIN"
		if cw.IsHoldout {
			split = "HOLD "
		}
		t.Logf("  CS#%-2d [%s] %-30s | W=%.1fh T=%.1fh | Sug=%.0fg GI=%.0f | AB=true RMSE=%5.1f AmpErr=%4.1f Swing=%+5.1f | AB=false RMSE=%5.1f",
			cw.CSID, split, cw.Label, cw.WarmupHours, cw.TailHours, cw.SugarsG, cw.GI,
			baseline.PerWindow[i].RMSE, baseline.PerWindow[i].AmpErr, baseline.PerWindow[i].SwingBias,
			baselineNoAB.PerWindow[i].RMSE)
	}

	// Control: Pure-RMSE Refit with current 4D MAPParamSpecs
	refitParams, _ := fitMAPBatch(data.ChampionParams, optimizer.MAPParamSpecs[:], data.Weight, data.TrainCases, data.MedDoses, data.Exclusions, true, 0.0)
	ctrlRefit := evaluateArm("Control (4D Pure-RMSE)", data.Weight, data.CoherentCases, refitParams, data.MedDoses, data.Exclusions, true, mealBypassConfig{}, nil)

	// Lever A: Derivative (dG/dt) Loss Term in SystemID
	var leverAArms []ablationArmResult
	for _, w := range []float64{10.0, 20.0, 35.0} {
		pA, _ := fitMAPBatch(data.ChampionParams, optimizer.MAPParamSpecs[:], data.Weight, data.TrainCases, data.MedDoses, data.Exclusions, true, w)
		armA := evaluateArm(fmt.Sprintf("Lever A (dG/dt w=%.0f)", w), data.Weight, data.CoherentCases, pA, data.MedDoses, data.Exclusions, true, mealBypassConfig{}, nil)
		leverAArms = append(leverAArms, armA)
	}

	// Lever B: Relaxing Over-Damped Time-Constant Bounds/Priors (Pure RMSE)
	specsB1 := []optimizer.MAPParamSpec{
		{Index: 0, Name: "ISM", Prior: 1.0, Sigma: 0.40, Min: 0.35, Max: 3.00},
		{Index: 1, Name: "GER", Prior: 1.0, Sigma: 0.80, Min: 0.50, Max: 3.00},
		{Index: 2, Name: "EGP", Prior: 1.0, Sigma: 0.25, Min: 0.50, Max: 1.80},
		{Index: 16, Name: "KtrMultiplier", Prior: 1.0, Sigma: 0.65, Min: 0.50, Max: 2.50},
	}
	pB1, _ := fitMAPBatch(data.ChampionParams, specsB1, data.Weight, data.TrainCases, data.MedDoses, data.Exclusions, true, 0.0)
	armB1 := evaluateArm("Lever B1 (Relaxed 4D)", data.Weight, data.CoherentCases, pB1, data.MedDoses, data.Exclusions, true, mealBypassConfig{}, nil)

	specsB2 := append(append([]optimizer.MAPParamSpec(nil), specsB1...),
		optimizer.MAPParamSpec{Index: 3, Name: "IAS", Prior: 1.0, Sigma: 0.60, Min: 0.50, Max: 2.50},
	)
	pB2, _ := fitMAPBatch(data.ChampionParams, specsB2, data.Weight, data.TrainCases, data.MedDoses, data.Exclusions, true, 0.0)
	armB2 := evaluateArm("Lever B2 (Relaxed 5D+IAS)", data.Weight, data.CoherentCases, pB2, data.MedDoses, data.Exclusions, true, mealBypassConfig{}, nil)

	// Lever C1: Zero-state duodenal fast-carb bypass in test harness
	var leverCArms []ablationArmResult
	for _, alpha := range []float64{0.50, 1.00} {
		arm := evaluateArm(fmt.Sprintf("Lever C1a (Sugars %.0f%%)", alpha*100), data.Weight, data.CoherentCases, data.ChampionParams, data.MedDoses, data.Exclusions, true, mealBypassConfig{Mode: "sugars_duodenum", Alpha: alpha}, nil)
		leverCArms = append(leverCArms, arm)
	}
	for _, alpha := range []float64{0.25, 0.40, 0.60} {
		arm := evaluateArm(fmt.Sprintf("Lever C1b (GI+Sug %.0f%%)", alpha*100), data.Weight, data.CoherentCases, data.ChampionParams, data.MedDoses, data.Exclusions, true, mealBypassConfig{Mode: "gi_duodenum", Alpha: alpha}, nil)
		leverCArms = append(leverCArms, arm)
	}

	// Best C1 + autoBasal=false check & Best C1 + B2 check
	bestC1 := leverCArms[0]
	for _, c := range leverCArms[1:] {
		if c.PooledRMSE < bestC1.PooledRMSE {
			bestC1 = c
		}
	}
	bestC1Cfg := mealBypassConfig{Mode: "sugars_duodenum", Alpha: 1.0}
	for _, cfg := range []mealBypassConfig{
		{Mode: "sugars_duodenum", Alpha: 0.50},
		{Mode: "sugars_duodenum", Alpha: 1.00},
		{Mode: "gi_duodenum", Alpha: 0.25},
		{Mode: "gi_duodenum", Alpha: 0.40},
		{Mode: "gi_duodenum", Alpha: 0.60},
	} {
		lbl := ""
		if cfg.Mode == "sugars_duodenum" {
			lbl = fmt.Sprintf("Lever C1a (Sugars %.0f%%)", cfg.Alpha*100)
		} else {
			lbl = fmt.Sprintf("Lever C1b (GI+Sug %.0f%%)", cfg.Alpha*100)
		}
		if lbl == bestC1.Name {
			bestC1Cfg = cfg
			break
		}
	}
	bestC1NoAB := evaluateArm("Best C1 (autoBasal=false)", data.Weight, data.CoherentCases, data.ChampionParams, data.MedDoses, data.Exclusions, false, bestC1Cfg, nil)
	comboB2C1 := evaluateArm("Combo B2 + Best C1", data.Weight, data.CoherentCases, pB2, data.MedDoses, data.Exclusions, true, bestC1Cfg, nil)

	allArms := []ablationArmResult{baseline, ctrlRefit}
	allArms = append(allArms, leverAArms...)
	allArms = append(allArms, armB1, armB2)
	allArms = append(allArms, leverCArms...)
	allArms = append(allArms, comboB2C1)
	logArmSummaryTable(t, allArms)

	t.Logf("  autoBasal=false check for Best C1: Baseline RMSE=%.2f -> %s RMSE=%.2f (AmpErr %.2f -> %.2f)",
		baselineNoAB.PooledRMSE, bestC1NoAB.Name, bestC1NoAB.PooledRMSE, baselineNoAB.MeanAmpErr, bestC1NoAB.MeanAmpErr)

	logTopDeltas(t, baseline, ctrlRefit, data.CoherentCases)
	for _, a := range leverAArms {
		logTopDeltas(t, baseline, a, data.CoherentCases)
	}
	logTopDeltas(t, baseline, armB1, data.CoherentCases)
	logTopDeltas(t, baseline, armB2, data.CoherentCases)
	logTopDeltas(t, baseline, bestC1, data.CoherentCases)
	logTopDeltas(t, baseline, comboB2C1, data.CoherentCases)

	logTrajectorySlices(t, 46, data.CoherentCases, baseline, ctrlRefit, armB2, bestC1)
	logTrajectorySlices(t, 43, data.CoherentCases, baseline, ctrlRefit, armB2, bestC1)
}

func TestPromoteFreshCaseStudyCalibration(t *testing.T) {
	if os.Getenv("RUN_FRESH_CALIBRATION") != "1" {
		t.Skip("skipping live DB calibration promotion (set RUN_FRESH_CALIBRATION=1 to run)")
	}
	const dbPath = "../../data/betadaemon.db"
	if _, err := os.Stat(dbPath); err != nil {
		t.Fatalf("%s not found: %v", dbPath, err)
	}
	rwConn, err := sql.Open("sqlite3", dbPath)
	if err != nil {
		t.Fatalf("unable to open %s read-write: %v", dbPath, err)
	}
	oldDB := db
	db = rwConn
	defer func() {
		db = oldDB
		rwConn.Close()
	}()

	weight := 81.87
	currentChampion := FetchChampionParameters()
	exclusions, _ := GetExclusionWindows(nil, nil)
	optExclusions := toOptimizerExclusions(exclusions)

	winCfg := optimizer.DefaultDynamicWindowConfig()
	winCfg.WeightKg = weight
	winCfg.ModelParams = currentChampion
	winCfg.AutoBasal = true

	csWindows, windowLabel, err := FetchCaseStudyCalibrationWindowsWithConfig(winCfg, optExclusions...)
	if err != nil {
		t.Fatalf("FetchCaseStudyCalibrationWindowsWithConfig failed: %v", err)
	}
	t.Logf("Loaded %d coherent dynamic-bound windows (%s)", len(csWindows), windowLabel)
	if len(csWindows) != 12 {
		t.Fatalf("expected 12 coherent case study windows, got %d", len(csWindows))
	}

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
	var rawMedDoses []MedicationDose
	if !earliestStart.IsZero() && !latestEnd.IsZero() {
		rawMedDoses, _ = GetMedicationDosesInRange(earliestStart.Add(-48*time.Hour), latestEnd)
	}
	medDoses := make([]optimizer.MedicationDose, 0, len(rawMedDoses))
	for _, d := range rawMedDoses {
		medDoses = append(medDoses, optimizer.MedicationDose{
			ID: d.ID, Timestamp: d.Timestamp, Medication: d.Medication, DoseMg: d.DoseMg, Notes: d.Notes,
		})
	}

	promoted, newParams, champCVRMSE, chalCVRMSE := optimizer.RunMultiWindowSystemIdPipeline(weight, csWindows, currentChampion, medDoses, optExclusions...)

	var combinedEval []mpc.TimeStep
	for _, w := range csWindows {
		combinedEval = append(combinedEval, w.Eval...)
	}
	autoBasal := optimizer.InferAutoBasalFromHistory(combinedEval)

	champPoolLoss, champPoolRMSE, champPoolRateMAE, champPoolObs := optimizer.EvaluateStubbingtonWindowsLossWithExclusions(
		weight, currentChampion, csWindows, medDoses, autoBasal, optExclusions, optimizer.DerivativeLossWeight,
	)
	chalPoolLoss, chalPoolRMSE, chalPoolRateMAE, _ := optimizer.EvaluateStubbingtonWindowsLossWithExclusions(
		weight, newParams, csWindows, medDoses, autoBasal, optExclusions, optimizer.DerivativeLossWeight,
	)

	coherence := optimizer.ComputeCoherenceScore(newParams)
	isValidFit := len(newParams) >= 3 &&
		!math.IsNaN(chalCVRMSE) && !math.IsInf(chalCVRMSE, 0) && chalCVRMSE > 0 && chalCVRMSE <= 65.0 &&
		newParams[0] > 0.38 && newParams[0] < 2.95 && newParams[2] > 0.52 && newParams[2] < 1.78 &&
		coherence.Score >= 70

	t.Logf("Fresh Calibration Result: promoted=%v validFit=%v autoBasal=%v coherence=%.0f/100", promoted, isValidFit, autoBasal, coherence.Score)
	t.Logf("  Old Champion params: ISM=%.4f GER=%.4f EGP=%.4f Ktr=%.4f GSymp=%.4f GWithdraw=%.4f",
		currentChampion[0], currentChampion[1], currentChampion[2], currentChampion[16], currentChampion[14], currentChampion[18])
	t.Logf("  New Champion params: ISM=%.4f GER=%.4f EGP=%.4f Ktr=%.4f GSymp=%.4f GWithdraw=%.4f",
		newParams[0], newParams[1], newParams[2], newParams[16], newParams[14], newParams[18])
	t.Logf("  3-Fold Holdout CV (n=%d): Champion RMSE=%.2f -> Challenger RMSE=%.2f",
		champPoolObs, champCVRMSE, chalCVRMSE)
	t.Logf("  All-12 Pooled Fit (n=%d): Champion RMSE=%.2f (Loss=%.2f, RateMAE=%.3f) -> Candidate RMSE=%.2f (Loss=%.2f, RateMAE=%.3f)",
		champPoolObs, champPoolRMSE, champPoolLoss, champPoolRateMAE, chalPoolRMSE, chalPoolLoss, chalPoolRateMAE)

	if promoted && isValidFit {
		if err := SaveChallengerParameters(newParams, chalCVRMSE, true); err != nil {
			t.Fatalf("SaveChallengerParameters failed: %v", err)
		}
		t.Logf("Promoted new champion to data/betadaemon.db (eval_rmse=%.2f).", chalCVRMSE)
	} else {
		t.Logf("NOT promoted (promoted=%v, isValidFit=%v) — data/betadaemon.db left untouched.", promoted, isValidFit)
	}
}

func TestThreeFoldCVGateCheck(t *testing.T) {
	if os.Getenv("RUN_CV_CHECK") != "1" {
		t.Skip("skipping 3-fold CV check (set RUN_CV_CHECK=1 to run)")
	}
	data, cleanup := loadAblationBenchmark(t)
	defer cleanup()

	champ := data.ChampionParams
	var allWins []optimizer.CalibrationWindow
	for _, cw := range data.CoherentCases {
		allWins = append(allWins, cw.Window)
	}

	type foldRes struct {
		fold      int
		champRMSE float64
		chalRMSE  float64
		obs       int
		params    []float64
	}
	results := make([]foldRes, 3)
	var wg sync.WaitGroup
	for f := 0; f < 3; f++ {
		wg.Add(1)
		go func(fold int) {
			defer wg.Done()
			var trainW []ablationCaseWindow
			var evalW []optimizer.CalibrationWindow
			for i, cw := range data.CoherentCases {
				if i%3 == fold {
					evalW = append(evalW, cw.Window)
				} else {
					trainW = append(trainW, cw)
				}
			}
			fitted, _ := fitMAPBatch(champ, optimizer.MAPParamSpecs6D, data.Weight, trainW, data.MedDoses, data.Exclusions, true, optimizer.DerivativeLossWeight)
			if len(fitted) > 19 {
				fitted[19] = 0.0
			}
			cRMSE, obs := optimizer.EvaluateStubbingtonWindowsRMSEWithExclusions(data.Weight, champ, evalW, data.MedDoses, true, data.Exclusions)
			xRMSE, _ := optimizer.EvaluateStubbingtonWindowsRMSEWithExclusions(data.Weight, fitted, evalW, data.MedDoses, true, data.Exclusions)
			results[fold] = foldRes{fold: fold, champRMSE: cRMSE, chalRMSE: xRMSE, obs: obs, params: fitted}
		}(f)
	}
	wg.Wait()

	var champSE, chalSE float64
	totalObs := 0
	for _, r := range results {
		champSE += r.champRMSE * r.champRMSE * float64(r.obs)
		chalSE += r.chalRMSE * r.chalRMSE * float64(r.obs)
		totalObs += r.obs
		t.Logf("  Fold %d (obs=%3d): Champ RMSE=%.2f | Chal RMSE=%.2f | Params=[ISM=%.2f GER=%.2f EGP=%.2f Ktr=%.2f GSymp=%.3f GWith=%.3f]",
			r.fold, r.obs, r.champRMSE, r.chalRMSE, r.params[0], r.params[1], r.params[2], r.params[16], r.params[14], r.params[18])
	}
	champCV := math.Sqrt(champSE / float64(totalObs))
	chalCV := math.Sqrt(chalSE / float64(totalObs))
	passes := chalCV < champCV*0.98 && (champCV-chalCV) > 1.0
	t.Logf("  3-Fold Out-of-Sample CV (obs=%d): Champion=%.2f | Challenger=%.2f | Delta=%+.2f | PassGate=%v",
		totalObs, champCV, chalCV, chalCV-champCV, passes)
	_ = allWins
}
