package main

import (
	"bytes"
	"encoding/json"
	"log"
	"math"
	"net/http"
	"sort"
	"strings"
	"time"

	"betadaemon/core/filter"
	"betadaemon/core/model/stubbington"
	"betadaemon/core/mpc"
	"betadaemon/core/optimizer"
	"betadaemon/core/solver"
	"betadaemon/pkg/dbschema"
	"betadaemon/pkg/glucose"
)

// TrainSample represents a training sample to send to ML service
type TrainSample struct {
	History         []mpc.TimeStep `json:"history"`
	TargetResiduals []float64      `json:"target_residuals"`
}

type TrainRequest struct {
	Samples []TrainSample `json:"samples"`
}

// TrainerEnKFConfig configures continuous EnKF parity for residual LSTM sample generation.
type TrainerEnKFConfig struct {
	EnableAutoBasal      bool
	AdaptiveBasalRateUHr float64
	MaxAutoBasalRateUHr  float64
	TargetBG             float64
	SiteChanges          []time.Time
	SensorChanges        []time.Time
	SiteLifeHours        float64
	Exclusions           []ExclusionWindow
	SleepSessions        []SleepSession
	MinWarmupSteps       int // 0 => 96 (8h) when len(history) >= 168, else 24 (2h)
}

func defaultTrainerEnKFConfig(history []mpc.TimeStep) TrainerEnKFConfig {
	conn := getDB()
	pumpProfile := getActivePumpProfile()
	cfg := TrainerEnKFConfig{
		EnableAutoBasal: filter.AutoBasalEnabled(pumpProfile.SupportsAutoBasal, "cgm"),
		SiteLifeHours:   pumpProfile.SiteLifeHours,
	}
	if conn == nil {
		cfg.EnableAutoBasal = true
		return cfg
	}
	uSettings := getUserSettingsFromConn(conn)
	cfg.MaxAutoBasalRateUHr = uSettings.MaxAutoBasalRate
	cfg.TargetBG = uSettings.TargetBG
	basalRate := GetCurrentBasalRateUHr()
	if len(history) > 0 && history[0].BasalRateUHr > 0 {
		basalRate = history[0].BasalRateUHr
	}
	cfg.AdaptiveBasalRateUHr = ComputeRollingAdaptiveBasalUHr(conn, basalRate)
	cfg.Exclusions, _ = GetExclusionWindows(nil, nil)

	if len(history) > 0 {
		startTS, errStart := parseFlexibleTimestamp(history[0].Timestamp)
		endTS, errEnd := parseFlexibleTimestamp(history[len(history)-1].Timestamp)
		if errEnd == nil {
			endTS = endTS.Add(5 * time.Minute)
			if siteTrackingEnabled(pumpProfile) {
				cfg.SiteChanges, _ = GetSiteChangeTimesUpTo(endTS)
			}
			cfg.SensorChanges, _ = GetSensorChangeTimesUpTo(endTS)
			if errStart == nil {
				cfg.SleepSessions = QuerySleepSessionsForReplay(conn, startTS, endTS)
			}
		}
	}
	return cfg
}

func clampTrainerResidual(v float64) float64 {
	if v > 250.0 {
		return 250.0
	}
	if v < -250.0 {
		return -250.0
	}
	return v
}

func loadTrainerMedDoses(hours int) ([]optimizer.MedicationDose, []time.Time) {
	rawDoses, err := GetRecentMedicationDoses(hours)
	if err != nil || len(rawDoses) == 0 {
		return nil, nil
	}
	optMeds := make([]optimizer.MedicationDose, 0, len(rawDoses))
	doseTimes := make([]time.Time, 0, len(rawDoses))
	for _, d := range rawDoses {
		optMeds = append(optMeds, optimizer.MedicationDose{
			ID:         d.ID,
			Timestamp:  d.Timestamp,
			Medication: d.Medication,
			DoseMg:     d.DoseMg,
			Notes:      d.Notes,
		})
		if dt, err := time.Parse(time.RFC3339, d.Timestamp); err == nil {
			doseTimes = append(doseTimes, dt)
		}
	}
	sort.Slice(doseTimes, func(i, j int) bool { return doseTimes[i].Before(doseTimes[j]) })
	return optMeds, doseTimes
}

func loadTrainerWeight() float64 {
	return GetPatientWeightKg()
}

func applyTrainerStimulantDoses(sm *stubbington.StubbingtonModel, stepTime time.Time, optMeds []optimizer.MedicationDose, medIdx *int) {
	if stepTime.IsZero() || medIdx == nil {
		return
	}
	bucketEnd := stepTime.Add(5 * time.Minute)
	for *medIdx < len(optMeds) {
		doseTime, err := time.Parse(time.RFC3339, optMeds[*medIdx].Timestamp)
		if err != nil {
			*medIdx++
			continue
		}
		if doseTime.Before(bucketEnd) {
			isXR := optMeds[*medIdx].Medication == "adderall_xr"
			sm.AddStimulantDose(optMeds[*medIdx].DoseMg, isXR)
			*medIdx++
		} else {
			break
		}
	}
}

func StartAutonomousTrainer() {
	go func() {
		// Wait a bit before first run
		time.Sleep(30 * time.Second)

		for {
			log.Println("[Trainer] Starting autonomous 47-state Stubbington-Padova residual training cycle...")

			// Rolling 28-day window (8064 x 5-min steps) matching recent physiology/regime
			history := FetchExtendedHistoryFromDB(28 * 24)

			if len(history) < 96 {
				log.Println("[Trainer] Not enough history to train ML model.")
			} else {
				weight := loadTrainerWeight()
				champParams := FetchChampionParameters()
				optMeds, doseTimes := loadTrainerMedDoses(28*24 + 48)
				cfg := defaultTrainerEnKFConfig(history)
				samples := BuildResidualTrainingSamplesWithConfig(history, weight, champParams, optMeds, doseTimes, cfg)

				if len(samples) > 0 {
					log.Printf("[Trainer] Sending %d 47-state EnKF residual samples to ML service...", len(samples))

					reqBody, _ := json.Marshal(TrainRequest{Samples: samples})
					resp, err := http.Post("http://127.0.0.1:8000/train", "application/json", bytes.NewBuffer(reqBody))
					if err != nil {
						log.Printf("[Trainer] Failed to send training data: %v", err)
					} else {
						resp.Body.Close()
						log.Printf("[Trainer] Successfully sent training data. Status: %s", resp.Status)
					}
				} else {
					log.Println("[Trainer] No valid training samples found in the last 28d.")
				}
			}

			// Run once every 24 hours
			time.Sleep(24 * time.Hour)
		}
	}()
}

// BuildResidualTrainingSamples builds 96-step (24 context + 72 target) residual training
// samples using continuous causal EnKF parity (8h+ burn-in, EnableAutoBasal, SiteAgeHours,
// SensorAgeHours) while excluding any window contaminated by an ai_estimate meal or its 4h horizon.
func BuildResidualTrainingSamples(history []mpc.TimeStep, weight float64, champParams []float64, optMeds []optimizer.MedicationDose, doseTimes []time.Time) []TrainSample {
	return BuildResidualTrainingSamplesWithConfig(history, weight, champParams, optMeds, doseTimes, defaultTrainerEnKFConfig(history))
}

// BuildResidualTrainingSamplesWithConfig runs a single continuous causal EnKF pass across
// history with explicit AutoBasal/site/sensor/exclusion configuration and emits 24-step context
// + 72-step forward rollout residual samples every 15 minutes (stride 3) after burn-in.
func BuildResidualTrainingSamplesWithConfig(history []mpc.TimeStep, weight float64, champParams []float64, optMeds []optimizer.MedicationDose, doseTimes []time.Time, cfg TrainerEnKFConfig) []TrainSample {
	if len(history) < 96 {
		return nil
	}

	minWarmup := cfg.MinWarmupSteps
	if minWarmup <= 0 {
		if len(history) >= 168 {
			minWarmup = 96 // 8h EnKF burn-in parity for >= 14h histories
		} else {
			minWarmup = 24 // 2h fallback for short synthetic unit-test histories
		}
	}
	if minWarmup < 24 {
		minWarmup = 24
	}
	burnInEnd := minWarmup - 1

	aiContaminated := make([]bool, len(history))
	for j, step := range history {
		if strings.EqualFold(strings.TrimSpace(step.MealSourceConfidence), dbschema.MealSourceAIEstimate) {
			end := j + optimizer.AIEstimateExclusionSteps
			if end > len(history) {
				end = len(history)
			}
			for k := j; k < end; k++ {
				aiContaminated[k] = true
			}
		}
	}

	useHasBG := hasExplicitBGFlags(history)
	startBG := 110.0
	for _, s := range history {
		if o := stepObservedBG(s, useHasBG); o > 0 {
			startBG = o
			break
		}
	}
	basal0 := history[0].BasalRateUHr
	if basal0 <= 0 {
		basal0 = 0.75
	}

	localLoc := time.Local
	var startTime time.Time
	if ts, err := time.Parse(time.RFC3339, history[0].Timestamp); err == nil {
		startTime = ts
	}

	siteLife := cfg.SiteLifeHours
	if siteLife <= 0 && len(cfg.SiteChanges) > 0 {
		siteLife = maxTrackedSiteAgeHours
	}

	enkf := filter.NewEnKF(weight, basal0, history[0].TimeSinceMeal, startBG, champParams, cfg.EnableAutoBasal)
	enkf.SetAutoBasalConfig(cfg.AdaptiveBasalRateUHr, cfg.MaxAutoBasalRateUHr, cfg.TargetBG)
	if !startTime.IsZero() {
		enkf.SetAges(
			ageHoursAt(cfg.SiteChanges, startTime, siteLife),
			ageHoursAt(cfg.SensorChanges, startTime, maxTrackedSensorAgeHours),
		)
		enkf.SetTrailing72hBG(QueryTrailingMeanBG(getDB(), startTime, 72*time.Hour, 12))
		if len(optMeds) > 0 {
			for _, m := range enkf.Models {
				optimizer.PreseedStimulantPKState(m, startTime, optMeds)
			}
		}
		if conn := getDB(); conn != nil {
			priorCaff := QueryCaffeineDosesInRange(conn, startTime.Add(-time.Duration(stubbington.CaffeineWindowMin)*time.Minute), startTime)
			for _, cd := range priorCaff {
				if el := startTime.Sub(cd.ts).Minutes(); el >= 0 && el <= stubbington.CaffeineWindowMin {
					enkf.AddCaffeineDoseAtOffset(el, cd.mg)
				}
			}
			priorAlc := QueryAlcoholDosesInRange(conn, startTime.Add(-time.Duration(stubbington.AlcoholWindowMin)*time.Minute), startTime)
			for _, ad := range priorAlc {
				if el := startTime.Sub(ad.ts).Minutes(); el >= 0 && el <= stubbington.AlcoholWindowMin {
					enkf.AddAlcoholDoseAtOffset(el, ad.grams)
				}
			}
		}
	}

	medIdx := 0
	if !startTime.IsZero() {
		for medIdx < len(optMeds) {
			dt, err := time.Parse(time.RFC3339, optMeds[medIdx].Timestamp)
			if err != nil || dt.Before(startTime) {
				medIdx++
				continue
			}
			break
		}
	}
	siteChangeIdx := 0
	if !startTime.IsZero() {
		for siteChangeIdx < len(cfg.SiteChanges) && cfg.SiteChanges[siteChangeIdx].Before(startTime) {
			siteChangeIdx++
		}
	}

	lstmSeq := make([]mpc.TimeStep, len(history))
	scratch := solver.NewScratchBuffer(stubbington.NumStates)
	var samples []TrainSample
	var hrGuard stubbington.HRSpikeGuard

	for i, step := range history {
		var stepTime time.Time
		if ts, err := time.Parse(time.RFC3339, step.Timestamp); err == nil {
			stepTime = ts
		}
		if !stepTime.IsZero() {
			bucketEnd := stepTime.Add(5 * time.Minute)
			for medIdx < len(optMeds) {
				dt, err := time.Parse(time.RFC3339, optMeds[medIdx].Timestamp)
				if err != nil || dt.Before(stepTime) {
					medIdx++
					continue
				}
				if dt.Before(bucketEnd) {
					enkf.AddStimulantDose(optMeds[medIdx].DoseMg, optMeds[medIdx].Medication == "adderall_xr")
					medIdx++
				} else {
					break
				}
			}
		}

		postPre := enkf.PosteriorMeanModel()
		predPre, _, _, _, _ := enkf.Summary("cgm")
		lstmStep := step
		if postPre != nil {
			endo := postPre.Endocrine.GetCurrentOutputs(postPre.State)
			lstmStep.SympSigma = endo.SympTone
			lstmStep.SympTolerance = postPre.State[stubbington.StateSympTolerance]
		}
		lstmStep.HoursSinceDose = mpc.HoursSinceLastDose(stepTime, doseTimes)
		obs := stepObservedBG(step, useHasBG)
		if obs > 0 {
			lstmStep.BGError = clampTrainerResidual(obs - predPre)
		} else {
			lstmStep.BGError = 0.0
		}
		lstmSeq[i] = lstmStep

		act := hrGuard.EffectiveActivityLevel(step.StepRate, step.HeartRateBPM, step.RestingHRBPM)
		stepForFilter := step
		if !stepTime.IsZero() && len(cfg.SleepSessions) > 0 && !stepForFilter.HasWakeTime {
			if wakeTS := ResolveDailyWakeTimeFromSessions(cfg.SleepSessions, stepTime, localLoc); wakeTS != nil {
				stepForFilter.HasWakeTime = true
				stepForFilter.MinutesSinceWake = stepTime.Sub(*wakeTS).Minutes()
			}
		}
		enkf.PredictStep(stepForFilter, stepTime.In(localLoc), act)

		if obs > 0 {
			src := glucose.SourceCGM
			if isBGM(step.BGSource) {
				src = glucose.SourceFingerstick
			}
			if !(isCGM(src) && IsTimestampExcludedByReasons(stepTime, cfg.Exclusions, "bad_sensor")) {
				enkf.AssimilateObservationWithContext(obs, src, filter.ObservationContext{
					ObsTime: stepTime,
					Meta:    sensorMetaFor(src, ActiveDevicesAt(stepTime)),
				})
			}
		}
		if !stepTime.IsZero() && siteChangeIdx < len(cfg.SiteChanges) {
			advanceSiteChangesUpTo(enkf, cfg.SiteChanges, &siteChangeIdx, stepTime.Add(5*time.Minute))
		}
		if !stepTime.IsZero() {
			sAge := ageHoursAt(cfg.SiteChanges, stepTime, siteLife)
			snAge := ageHoursAt(cfg.SensorChanges, stepTime, maxTrackedSensorAgeHours)
			if sAge > 0 || snAge > 0 {
				enkf.SetAges(sAge, snAge)
			}
		}

		// Emit 24-step context + 72-step forward rollout every 15 min (stride 3) after burn-in.
		if i < burnInEnd || i+72 >= len(history) || (i-burnInEnd)%3 != 0 {
			continue
		}
		windowClean := true
		for k := i - 23; k <= i+72; k++ {
			if aiContaminated[k] {
				windowClean = false
				break
			}
		}
		if !windowClean {
			continue
		}

		sm := enkf.PosteriorMeanModel()
		if sm == nil {
			continue
		}
		sm.AutoBasalUpsideCapMult = stubbington.DefaultRolloutAutoBasalCapMult
		rollMedIdx := medIdx
		targetResiduals := make([]float64, 0, 72)
		for k := i + 1; k <= i+72; k++ {
			tStep := history[k]
			// BasalRateUHr == 0.0 is a real pump suspension — pass it through.
			if tStep.BasalRateUHr >= 0 {
				sm.SetBasalRate(tStep.BasalRateUHr)
			}
			sm.OP5StateOverride = tStep.OP5BasalState
			sm.SetTimeSinceMeal(tStep.TimeSinceMeal)

			var tStepTime time.Time
			if ts, err := time.Parse(time.RFC3339, tStep.Timestamp); err == nil {
				tStepTime = ts
				localTS := ts.In(localLoc)
				sm.SetWallClockHour(float64(localTS.Hour()) + float64(localTS.Minute())/60.0)
				sm.SiteAgeHours = ageHoursAt(cfg.SiteChanges, ts, siteLife)
				sm.SensorAgeHours = ageHoursAt(cfg.SensorChanges, ts, maxTrackedSensorAgeHours)
			}
			applyTrainerStimulantDoses(sm, tStepTime, optMeds, &rollMedIdx)

			tAct := stubbington.EffectiveActivityLevel(tStep.StepRate, 0, tStep.RestingHRBPM)
			sm.SetActivityLevel(tAct)
			if tStep.HasWakeTime {
				sm.SetMinutesSinceWake(tStep.MinutesSinceWake)
			} else if !tStepTime.IsZero() && len(cfg.SleepSessions) > 0 {
				if wakeTS := ResolveDailyWakeTimeFromSessions(cfg.SleepSessions, tStepTime, localLoc); wakeTS != nil {
					sm.SetMinutesSinceWake(tStepTime.Sub(*wakeTS).Minutes())
				} else {
					sm.ClearWakeTime()
				}
			} else {
				sm.ClearWakeTime()
			}

			if tStep.CarbsG > 0 || tStep.FatG > 0 || tStep.ProteinG > 0 {
				if tStep.HasMealFructoseShare {
					sm.SetNextMealFructoseShare(tStep.MealFructoseShare)
				}
				sm.AddMealWithViscosity(tStep.CarbsG, tStep.SugarsG, tStep.FatG, tStep.ProteinG, tStep.FiberG, tStep.GlycemicIndex, tStep.MealViscosity, tStep.MealMatrixSource)
			}
			if tStep.CaffeineMg > 0 {
				sm.AddCaffeineDose(tStep.CaffeineMg)
			}
			if tStep.AlcoholGrams > 0 {
				sm.AddAlcoholDose(tStep.AlcoholGrams)
			}
			if tStep.ActiveInsulin > 0 {
				sm.AddInsulin(tStep.ActiveInsulin)
			}

			integrateStubbingtonStepFast(sm, tStep, scratch)

			predicted := sm.GetBG()
			actual := stepObservedBG(tStep, useHasBG)
			if actual <= 0 || math.IsNaN(predicted) || math.IsInf(predicted, 0) {
				targetResiduals = nil
				break
			}
			targetResiduals = append(targetResiduals, clampTrainerResidual(actual-predicted))
		}

		if targetResiduals != nil && len(targetResiduals) == 72 {
			ctxCopy := make([]mpc.TimeStep, 24)
			copy(ctxCopy, lstmSeq[i-23:i+1])
			samples = append(samples, TrainSample{
				History:         ctxCopy,
				TargetResiduals: targetResiduals,
			})
		}
	}

	return samples
}

// integrateStubbingtonStepFast advances sm by 5 minutes (5 × 1 min RK4), delivering any
// active extended-wave bolus (step.ExtendedInsulinUHr) via AddInsulin so extended
// boluses never pollute BasalRateUHr, ComputeBasalDepotPmol, IOB, or MITL.
func integrateStubbingtonStepFast(sm *stubbington.StubbingtonModel, step mpc.TimeStep, scratch *solver.ScratchBuffer) {
	for t := 0.0; t < 5.0; t += 1.0 {
		if step.ExtendedInsulinUHr > 0 {
			sm.AddInsulin(step.ExtendedInsulinUHr / 60.0)
		}
		next := solver.IntegrateFast(t, sm.GetStateVector(), 1.0, sm.EquationsInto, scratch)
		sm.SetStateVector(next)
		sm.AdvanceForcingClocks(1.0)
		sm.DecayEGPOffset(1.0)
	}
}
