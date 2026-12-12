//go:build site_ablation

package main

import (
	"database/sql"
	"fmt"
	"math"
	"runtime"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"betadaemon/core/filter"
	"betadaemon/core/mpc"
	"betadaemon/core/optimizer"

	_ "github.com/mattn/go-sqlite3"
)

type siteChangeRecord struct {
	ID       int
	TimeUTC  time.Time
	Location string
	Notes    string
}

type siteObsRecord struct {
	TimeUTC   time.Time
	SiteID    int
	Location  string
	ObsBG     float64
	PredMean  float64
	Innov     float64 // ObsBG - PredMean
	PriorStd  float64
	NormZ     float64
	OnlineISM float64
	Excluded  bool
}

type replayMetrics struct {
	N          int
	RMSE       float64
	MAE        float64
	Bias       float64 // mean(obs - pred)
	Coverage90 float64
	MeanISM    float64
}

type siteWindowData struct {
	History       []mpc.TimeStep
	Exclusions    []ExclusionWindow
	MedDoses      []MedicationDose
	SleepSessions []SleepSession
	StartUTC      time.Time
	EndUTC        time.Time
}

func loadSiteChangesFromConn(conn *sql.DB) ([]siteChangeRecord, error) {
	rows, err := conn.Query(`SELECT id, timestamp, COALESCE(location,''), COALESCE(notes,'') FROM site_changes ORDER BY datetime(timestamp) ASC, id ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []siteChangeRecord
	for rows.Next() {
		var r siteChangeRecord
		var tsStr string
		if err := rows.Scan(&r.ID, &tsStr, &r.Location, &r.Notes); err != nil {
			continue
		}
		ts, err := parseFlexibleTimestamp(tsStr)
		if err != nil {
			continue
		}
		r.TimeUTC = ts.UTC()
		if strings.TrimSpace(r.Location) == "" {
			r.Location = "Abdomen"
		}
		out = append(out, r)
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].TimeUTC.Before(out[j].TimeUTC)
	})
	return out, rows.Err()
}

func activeSiteAt(sites []siteChangeRecord, t time.Time) (int, string) {
	var found *siteChangeRecord
	for i := range sites {
		if !sites[i].TimeUTC.After(t) {
			found = &sites[i]
		} else {
			break
		}
	}
	if found == nil {
		return 0, "Unknown"
	}
	return found.ID, found.Location
}

func fetchParamsByIDOrBefore(conn *sql.DB, id int, beforeUTC string) []float64 {
	defaultParams := optimizer.DefaultStubbingtonParams()
	aDawnCol := "0.20"
	if connTableHasColumn(conn, "patient_parameters", "p_a_dawn") {
		aDawnCol = "COALESCE(p_a_dawn, 0.20)"
	}
	aFotfCol := "0.40"
	if connTableHasColumn(conn, "patient_parameters", "p_a_fotf") {
		aFotfCol = "COALESCE(p_a_fotf, 0.40)"
	}
	aFotfIRCol := "0.0"
	if connTableHasColumn(conn, "patient_parameters", "p_a_fotf_ir") {
		aFotfIRCol = "COALESCE(p_a_fotf_ir, 0.0)"
	}

	queryCols := `
		SELECT p_is, p_ger, p_egp, p_ia, p_meal, p_decay, p_fat, p_protein, p_autobasal, p_vg,
		       p_glucagon_sens, p_glucagon_rate, p_kg4, p_tau_cgm, p_symp_gain, p_km0, p_ktr_mult, p_renal_mult,
		       COALESCE(p_symp_withdraw, 0.0), COALESCE(p_symp_nhgu_inhib, 0.0),
		       ` + aDawnCol + `, ` + aFotfCol + `, ` + aFotfIRCol + `
		FROM patient_parameters `

	scanRow := func(row *sql.Row) ([]float64, error) {
		var pIS, pGER, pEGP, pIA, pMeal, pDecay, pFat, pProtein, pAutoBasal, pVG float64
		var pGlucagonSens, pGlucagonRate, pKg4, pTauCGM, pSympGain, pKm0, pKtrMult, pRenalMult float64
		var pSympWithdraw, pSympNHGUInhib, pADawn, pAFotf, pAFotfIR float64
		err := row.Scan(&pIS, &pGER, &pEGP, &pIA, &pMeal, &pDecay, &pFat, &pProtein, &pAutoBasal, &pVG,
			&pGlucagonSens, &pGlucagonRate, &pKg4, &pTauCGM, &pSympGain, &pKm0, &pKtrMult, &pRenalMult,
			&pSympWithdraw, &pSympNHGUInhib, &pADawn, &pAFotf, &pAFotfIR)
		if err != nil {
			return nil, err
		}
		return []float64{
			pIS, pGER, pEGP, pIA, pMeal, pDecay, pFat, pProtein, pAutoBasal, pVG,
			pGlucagonSens, pGlucagonRate, pKg4, pTauCGM, pSympGain, pKm0, pKtrMult, pRenalMult,
			pSympWithdraw, pSympNHGUInhib, pADawn, pAFotf, pAFotfIR,
		}, nil
	}

	if p, err := scanRow(conn.QueryRow(queryCols+`WHERE id = ?`, id)); err == nil {
		return p
	}
	if p, err := scanRow(conn.QueryRow(queryCols+`WHERE datetime(created_at) < datetime(?) ORDER BY id DESC LIMIT 1`, beforeUTC)); err == nil {
		return p
	}
	return defaultParams
}

func loadSiteWindowData(conn *sql.DB, startUTC, endUTC time.Time) siteWindowData {
	history := fetchCausalHistoryRange(conn, startUTC, endUTC)
	exclusions, _ := fetchExclusionsFromConn(conn, startUTC, endUTC.Add(5*time.Minute))
	medDoses, _ := fetchMedicationDosesFromConn(conn, startUTC.Add(-48*time.Hour), endUTC.Add(5*time.Minute))
	sleepSessions := QuerySleepSessionsForReplay(conn, startUTC, endUTC)
	return siteWindowData{
		History:       history,
		Exclusions:    exclusions,
		MedDoses:      medDoses,
		SleepSessions: sleepSessions,
		StartUTC:      startUTC,
		EndUTC:        endUTC,
	}
}

type siteReplayConfig struct {
	Params          []float64
	Weight          float64
	LocTZ           *time.Location
	Sites           []siteChangeRecord
	BioavailFn      func(siteID int, loc string) float64
	KtrFn           func(siteID int, loc string) float64
	SourceFilter    string  // "", "fingerstick", "cgm"
	ForceSparseMin  float64 // if > 0, only assimilate every >= ForceSparseMin minutes as "fingerstick"
	SkipInitialWarm bool    // true = exclude warm-start obs
}

func runSiteReplay(win siteWindowData, cfg siteReplayConfig) []siteObsRecord {
	history := win.History
	if len(history) == 0 {
		return nil
	}
	weight := cfg.Weight
	if weight <= 0 {
		weight = 81.87
	}
	locTZ := cfg.LocTZ
	if locTZ == nil {
		locTZ = time.UTC
	}

	defaultMode := "fingerstick"
	if cfg.SourceFilter == "cgm" {
		defaultMode = "cgm"
	}

	firstObsIdx := -1
	simStartIdx := -1
	for i, step := range history {
		if step.HasBG && step.BGError > 0 && firstObsIdx == -1 {
			src := normalizeBacktestBGSource(step.BGSource, defaultMode)
			if cfg.SourceFilter == "" || src == cfg.SourceFilter {
				firstObsIdx = i
			}
		}
		if simStartIdx == -1 && ((step.HasBG && step.BGError > 0) || step.ActiveInsulin > 0 || step.ExtendedInsulinUHr > 0 || step.CarbsG > 0 || step.FatG > 0 || step.ProteinG > 0) {
			simStartIdx = i
		}
	}
	if firstObsIdx == -1 {
		return nil
	}
	if simStartIdx < 0 {
		simStartIdx = firstObsIdx
	}

	simHistory := history[simStartIdx:]
	warmIdxInSim := firstObsIdx - simStartIdx

	basalRate := 1.0
	initialTSM := 360.0
	if simHistory[0].BasalRateUHr > 0 {
		basalRate = simHistory[0].BasalRateUHr
	}
	if simHistory[0].TimeSinceMeal > 0 {
		initialTSM = simHistory[0].TimeSinceMeal
	}

	startBG := history[firstObsIdx].BGError
	firstSrc := normalizeBacktestBGSource(history[firstObsIdx].BGSource, defaultMode)
	isCGMInit := firstSrc == "cgm" && cfg.ForceSparseMin <= 0
	enkf := filter.NewEnKF(weight, basalRate, initialTSM, startBG, cfg.Params, isCGMInit)

	origBaseKtr := make([]float64, len(enkf.Models))
	origFiaspKtr := make([]float64, len(enkf.Models))
	for m, sm := range enkf.Models {
		origBaseKtr[m] = sm.Insulin.BaseKtr
		origFiaspKtr[m] = sm.Insulin.FiaspKtr
	}

	if t0, err := parseFlexibleTimestamp(simHistory[0].Timestamp); err == nil {
		siteID, _ := activeSiteAt(cfg.Sites, t0.UTC())
		for _, s := range cfg.Sites {
			if s.ID == siteID {
				age := t0.UTC().Sub(s.TimeUTC).Hours()
				if age > 0 && age <= maxTrackedSiteAgeHours {
					enkf.SetAges(age, 0)
				}
				break
			}
		}
	}

	siteResetApplied := make([]bool, len(win.Exclusions))
	medIdx := 0
	var lastAssimilate time.Time
	var records []siteObsRecord

	for i, step := range simHistory {
		stepTime, _ := parseFlexibleTimestamp(step.Timestamp)
		stepTime = stepTime.UTC()

		if !stepTime.IsZero() {
			for medIdx < len(win.MedDoses) {
				doseTime, err := parseFlexibleTimestamp(win.MedDoses[medIdx].Timestamp)
				if err != nil {
					medIdx++
					continue
				}
				if doseTime.Before(stepTime.Add(5 * time.Minute)) {
					isXR := win.MedDoses[medIdx].Medication == "adderall_xr"
					enkf.AddStimulantDose(win.MedDoses[medIdx].DoseMg, isXR)
					medIdx++
				} else {
					break
				}
			}
		}

		siteID, siteLoc := activeSiteAt(cfg.Sites, stepTime)
		bio := 1.0
		if cfg.BioavailFn != nil {
			bio = cfg.BioavailFn(siteID, siteLoc)
		}
		ktr := 1.0
		if cfg.KtrFn != nil {
			ktr = cfg.KtrFn(siteID, siteLoc)
		}

		stepCopy := step
		stepCopy.ActiveInsulin *= bio
		stepCopy.ExtendedInsulinUHr *= bio
		if stepCopy.BasalRateUHr > 0 {
			stepCopy.BasalRateUHr *= bio
		}

		if !stepTime.IsZero() && len(win.SleepSessions) > 0 {
			if wakeTS := ResolveDailyWakeTimeFromSessions(win.SleepSessions, stepTime, locTZ); wakeTS != nil {
				stepCopy.HasWakeTime = true
				stepCopy.MinutesSinceWake = stepTime.Sub(*wakeTS).Minutes()
			}
		}

		for m, sm := range enkf.Models {
			sm.Insulin.BaseKtr = origBaseKtr[m] * ktr
			sm.Insulin.FiaspKtr = origFiaspKtr[m] * ktr
		}

		activityLevel := stepCopy.StepRate / 120.0
		if activityLevel > 1.0 {
			activityLevel = 1.0
		}
		enkf.PredictStep(stepCopy, stepTime.In(locTZ), activityLevel)

		if step.HasBG && step.BGError > 0 {
			src := normalizeBacktestBGSource(step.BGSource, defaultMode)
			badCGM := src == "cgm" && IsTimestampExcludedByReasons(stepTime, win.Exclusions, "bad_sensor")
			excluded := badCGM || IsTimestampExcludedByReasons(stepTime, win.Exclusions, "site_leak", "occlusion")

			if cfg.ForceSparseMin > 0 {
				if badCGM {
					continue
				}
				if !lastAssimilate.IsZero() && stepTime.Sub(lastAssimilate).Minutes() < cfg.ForceSparseMin {
					continue
				}
				diag := enkf.AssimilateObservationWithContext(step.BGError, "fingerstick", filter.ObservationContext{ObsTime: stepTime})
				lastAssimilate = stepTime
				normZ := 0.0
				if diag.TotalStd > 0 {
					normZ = diag.Innovation / diag.TotalStd
				}
				if !cfg.SkipInitialWarm || i > warmIdxInSim {
					records = append(records, siteObsRecord{
						TimeUTC:   stepTime,
						SiteID:    siteID,
						Location:  siteLoc,
						ObsBG:     step.BGError,
						PredMean:  diag.PriorMean,
						Innov:     diag.Innovation,
						PriorStd:  diag.PriorStd,
						NormZ:     normZ,
						OnlineISM: enkf.MeanISM(),
						Excluded:  excluded,
					})
				}
				continue
			}

			var diag filter.ObservationDiagnostics
			if !badCGM {
				diag = enkf.AssimilateObservationWithContext(step.BGError, src, filter.ObservationContext{ObsTime: stepTime})
			}
			normZ := 0.0
			if diag.TotalStd > 0 {
				normZ = diag.Innovation / diag.TotalStd
			}
			if (!cfg.SkipInitialWarm || i > warmIdxInSim) && (cfg.SourceFilter == "" || src == cfg.SourceFilter) && !badCGM {
				records = append(records, siteObsRecord{
					TimeUTC:   stepTime,
					SiteID:    siteID,
					Location:  siteLoc,
					ObsBG:     step.BGError,
					PredMean:  diag.PriorMean,
					Innov:     diag.Innovation,
					PriorStd:  diag.PriorStd,
					NormZ:     normZ,
					OnlineISM: enkf.MeanISM(),
					Excluded:  excluded,
				})
			}
		}

		if !stepTime.IsZero() && len(win.Exclusions) > 0 {
			bucketEnd := stepTime.Add(5 * time.Minute)
			for j, w := range win.Exclusions {
				if siteResetApplied[j] || (w.Reason != "site_leak" && w.Reason != "occlusion") {
					continue
				}
				if !w.EndTS.Before(win.StartUTC) && !w.EndTS.After(win.EndUTC) && !w.EndTS.After(bucketEnd) {
					enkf.ResetSubcutaneousDepot()
					siteResetApplied[j] = true
				}
			}
		}
	}

	return records
}

func computeMetrics(recs []siteObsRecord, filterFn func(siteObsRecord) bool) replayMetrics {
	var n int
	var sumSq, sumAbs, sumBias, sumISM float64
	var cov90 int
	for _, r := range recs {
		if r.Excluded {
			continue
		}
		if filterFn != nil && !filterFn(r) {
			continue
		}
		n++
		err := r.ObsBG - r.PredMean
		sumSq += err * err
		sumAbs += math.Abs(err)
		sumBias += err
		sumISM += r.OnlineISM
		if math.Abs(r.NormZ) <= 1.645 {
			cov90++
		}
	}
	if n == 0 {
		return replayMetrics{}
	}
	nf := float64(n)
	return replayMetrics{
		N:          n,
		RMSE:       math.Sqrt(sumSq / nf),
		MAE:        sumAbs / nf,
		Bias:       sumBias / nf,
		Coverage90: 100.0 * float64(cov90) / nf,
		MeanISM:    sumISM / nf,
	}
}

func formatMetrics(m replayMetrics) string {
	return fmt.Sprintf("n=%2d RMSE=%5.1f MAE=%5.1f Bias=%+5.1f Cov90=%5.1f%%",
		m.N, m.RMSE, m.MAE, m.Bias, m.Coverage90)
}

type gridPoint struct {
	F      float64
	Ktr    float64
	Recs   []siteObsRecord
	Metric replayMetrics
}

func evalGridParallel(points []gridPoint, evalFn func(f, ktr float64) ([]siteObsRecord, replayMetrics)) gridPoint {
	workers := runtime.NumCPU()
	if workers > len(points) {
		workers = len(points)
	}
	if workers < 1 {
		workers = 1
	}
	jobs := make(chan int, len(points))
	for i := range points {
		jobs <- i
	}
	close(jobs)

	var wg sync.WaitGroup
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for idx := range jobs {
				recs, m := evalFn(points[idx].F, points[idx].Ktr)
				points[idx].Recs = recs
				points[idx].Metric = m
			}
		}()
	}
	wg.Wait()

	best := points[0]
	for _, p := range points[1:] {
		if p.Metric.RMSE < best.Metric.RMSE {
			best = p
		}
	}
	return best
}

func TestSiteLocationAblation(t *testing.T) {
	conn, err := sql.Open("sqlite3", "file:../../data/dev.db?mode=ro")
	if err != nil {
		t.Fatalf("open dev.db: %v", err)
	}
	defer conn.Close()

	sites, err := loadSiteChangesFromConn(conn)
	if err != nil {
		t.Fatalf("load site_changes: %v", err)
	}

	locTZ, err := time.LoadLocation("America/Chicago")
	if err != nil {
		locTZ = time.FixedZone("CST", -6*3600)
	}

	prodParams := fetchChampionParamsFromConn(conn)
	preArmParams := fetchParamsByIDOrBefore(conn, 1324, "2026-12-05 20:03:43")
	t.Logf("Loaded prodParams:     p_is=%.4f p_egp=%.4f", prodParams[0], prodParams[2])
	t.Logf("Loaded preArmParams:   p_is=%.4f p_egp=%.4f", preArmParams[0], preArmParams[2])

	recentStart := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	recentEnd := time.Date(2026, 12, 9, 23, 0, 0, 0, time.UTC)
	recentWin := loadSiteWindowData(conn, recentStart, recentEnd)
	t.Logf("Recent window steps: %d (%s .. %s)", len(recentWin.History), recentStart.Format(time.RFC3339), recentEnd.Format(time.RFC3339))

	const weight = 81.87

	// ── EXP 1: Speed (k_tr) vs Bioavailability (F_site) Ablation ─────────────
	t.Log("\n=== EXP 1: SPEED (k_tr) vs BIOAVAILABILITY (F_site) ABLATION (S6-S9) ===")
	for _, pCase := range []struct {
		name   string
		params []float64
	}{
		{"preArmParams (p_is=0.855, p_egp=0.880)", preArmParams},
		{"prodParams   (p_is=1.088, p_egp=1.031)", prodParams},
	} {
		t.Logf("\n--- Parameter set: %s ---", pCase.name)

		m0Recs := runSiteReplay(recentWin, siteReplayConfig{
			Params: pCase.params, Weight: weight, LocTZ: locTZ, Sites: sites, SkipInitialWarm: true,
		})
		logModelBreakdown(t, "M0 Baseline (F=1.0, ktr=1.0)", m0Recs)

		// M1 Speed-only
		var m1Grid []gridPoint
		for k := 6; k <= 20; k++ {
			m1Grid = append(m1Grid, gridPoint{F: 1.0, Ktr: float64(k) * 0.1})
		}
		bestM1 := evalGridParallel(m1Grid, func(_, ka float64) ([]siteObsRecord, replayMetrics) {
			recs := runSiteReplay(recentWin, siteReplayConfig{
				Params: pCase.params, Weight: weight, LocTZ: locTZ, Sites: sites, SkipInitialWarm: true,
				KtrFn: func(_ int, loc string) float64 {
					if loc == "Arm" {
						return ka
					}
					return 1.0
				},
			})
			return recs, computeMetrics(recs, nil)
		})
		logModelBreakdown(t, fmt.Sprintf("M1 Speed-only (best ktr_arm=%.2f)", bestM1.Ktr), bestM1.Recs)

		// M2 Bioavailability-only
		var m2Grid []gridPoint
		for f := 70; f <= 180; f += 5 {
			m2Grid = append(m2Grid, gridPoint{F: float64(f) / 100.0, Ktr: 1.0})
		}
		bestM2 := evalGridParallel(m2Grid, func(fa, _ float64) ([]siteObsRecord, replayMetrics) {
			recs := runSiteReplay(recentWin, siteReplayConfig{
				Params: pCase.params, Weight: weight, LocTZ: locTZ, Sites: sites, SkipInitialWarm: true,
				BioavailFn: func(_ int, loc string) float64 {
					if loc == "Arm" {
						return fa
					}
					return 1.0
				},
			})
			return recs, computeMetrics(recs, nil)
		})
		logModelBreakdown(t, fmt.Sprintf("M2 Bioavail-only (best F_arm=%.2f)", bestM2.F), bestM2.Recs)

		// M3 Joint (F_arm, ktr_arm)
		var m3Grid []gridPoint
		for f := 9; f <= 17; f++ {
			for k := 0; k <= 6; k++ {
				m3Grid = append(m3Grid, gridPoint{F: float64(f) * 0.1, Ktr: 0.70 + float64(k)*0.15})
			}
		}
		bestM3 := evalGridParallel(m3Grid, func(fa, ka float64) ([]siteObsRecord, replayMetrics) {
			recs := runSiteReplay(recentWin, siteReplayConfig{
				Params: pCase.params, Weight: weight, LocTZ: locTZ, Sites: sites, SkipInitialWarm: true,
				BioavailFn: func(_ int, loc string) float64 {
					if loc == "Arm" {
						return fa
					}
					return 1.0
				},
				KtrFn: func(_ int, loc string) float64 {
					if loc == "Arm" {
						return ka
					}
					return 1.0
				},
			})
			return recs, computeMetrics(recs, nil)
		})
		logModelBreakdown(t, fmt.Sprintf("M3 Joint (best F_arm=%.2f, ktr_arm=%.2f)", bestM3.F, bestM3.Ktr), bestM3.Recs)
	}

	// ── EXP 2: Strict Out-of-Sample Validation ───────────────────────────────
	t.Log("\n=== EXP 2a: STRICT FORWARD SPLIT WITHIN S8 ARM (Fit Day 1 -> Test Days 2-3, preArmParams) ===")
	s8Day1End := time.Date(2026, 12, 7, 6, 0, 0, 0, time.UTC)
	s8End := time.Date(2026, 12, 9, 1, 23, 58, 0, time.UTC)
	isS8Day1 := func(r siteObsRecord) bool { return r.SiteID == 8 && r.TimeUTC.Before(s8Day1End) }
	isS8Days23 := func(r siteObsRecord) bool {
		return r.SiteID == 8 && !r.TimeUTC.Before(s8Day1End) && r.TimeUTC.Before(s8End)
	}

	m0Base := runSiteReplay(recentWin, siteReplayConfig{
		Params: preArmParams, Weight: weight, LocTZ: locTZ, Sites: sites, SkipInitialWarm: true,
	})
	t.Logf("  M0 Baseline          | Day1: %s | OOS Days2-3: %s",
		formatMetrics(computeMetrics(m0Base, isS8Day1)), formatMetrics(computeMetrics(m0Base, isS8Days23)))

	var d1KtrGrid []gridPoint
	for k := 6; k <= 20; k++ {
		d1KtrGrid = append(d1KtrGrid, gridPoint{F: 1.0, Ktr: float64(k) * 0.1})
	}
	bestD1Ktr := evalGridParallel(d1KtrGrid, func(_, ka float64) ([]siteObsRecord, replayMetrics) {
		recs := runSiteReplay(recentWin, siteReplayConfig{
			Params: preArmParams, Weight: weight, LocTZ: locTZ, Sites: sites, SkipInitialWarm: true,
			KtrFn: func(_ int, loc string) float64 {
				if loc == "Arm" {
					return ka
				}
				return 1.0
			},
		})
		return recs, computeMetrics(recs, isS8Day1)
	})
	t.Logf("  M1 Speed (ktr=%.2f)  | Day1: %s | OOS Days2-3: %s", bestD1Ktr.Ktr,
		formatMetrics(bestD1Ktr.Metric), formatMetrics(computeMetrics(bestD1Ktr.Recs, isS8Days23)))

	var d1BioGrid []gridPoint
	for f := 70; f <= 180; f += 5 {
		d1BioGrid = append(d1BioGrid, gridPoint{F: float64(f) / 100.0, Ktr: 1.0})
	}
	bestD1Bio := evalGridParallel(d1BioGrid, func(fa, _ float64) ([]siteObsRecord, replayMetrics) {
		recs := runSiteReplay(recentWin, siteReplayConfig{
			Params: preArmParams, Weight: weight, LocTZ: locTZ, Sites: sites, SkipInitialWarm: true,
			BioavailFn: func(_ int, loc string) float64 {
				if loc == "Arm" {
					return fa
				}
				return 1.0
			},
		})
		return recs, computeMetrics(recs, isS8Day1)
	})
	t.Logf("  M2 Bioav (F=%.2f)    | Day1: %s | OOS Days2-3: %s", bestD1Bio.F,
		formatMetrics(bestD1Bio.Metric), formatMetrics(computeMetrics(bestD1Bio.Recs, isS8Days23)))

	var d1JointGrid []gridPoint
	for f := 9; f <= 17; f++ {
		for k := 0; k <= 6; k++ {
			d1JointGrid = append(d1JointGrid, gridPoint{F: float64(f) * 0.1, Ktr: 0.70 + float64(k)*0.15})
		}
	}
	bestD1Joint := evalGridParallel(d1JointGrid, func(fa, ka float64) ([]siteObsRecord, replayMetrics) {
		recs := runSiteReplay(recentWin, siteReplayConfig{
			Params: preArmParams, Weight: weight, LocTZ: locTZ, Sites: sites, SkipInitialWarm: true,
			BioavailFn: func(_ int, loc string) float64 {
				if loc == "Arm" {
					return fa
				}
				return 1.0
			},
			KtrFn: func(_ int, loc string) float64 {
				if loc == "Arm" {
					return ka
				}
				return 1.0
			},
		})
		return recs, computeMetrics(recs, isS8Day1)
	})
	t.Logf("  M3 Joint (F=%.2f,k=%.2f) | Day1: %s | OOS Days2-3: %s", bestD1Joint.F, bestD1Joint.Ktr,
		formatMetrics(bestD1Joint.Metric), formatMetrics(computeMetrics(bestD1Joint.Recs, isS8Days23)))

	t.Log("\n=== EXP 2b: CALIBRATION-CONTAMINATION COUNTERFACTUAL ON S9 (ABDOMEN LEFT) ===")
	isS9 := func(r siteObsRecord) bool { return r.SiteID == 9 }
	s9ProdRecs := runSiteReplay(recentWin, siteReplayConfig{
		Params: prodParams, Weight: weight, LocTZ: locTZ, Sites: sites, SkipInitialWarm: true,
	})
	s9PreArmRecs := m0Base
	fAbdRatio := 1.0 / bestD1Bio.F
	s9ProdFAbdRecs := runSiteReplay(recentWin, siteReplayConfig{
		Params: prodParams, Weight: weight, LocTZ: locTZ, Sites: sites, SkipInitialWarm: true,
		BioavailFn: func(_ int, loc string) float64 {
			if loc != "Arm" {
				return fAbdRatio
			}
			return 1.0
		},
	})
	t.Logf("  1. prodParams (p_is=1.088, contaminated) F=1.00 : %s", formatMetrics(computeMetrics(s9ProdRecs, isS9)))
	t.Logf("  2. preArmParams (p_is=0.855, isolated)   F=1.00 : %s", formatMetrics(computeMetrics(s9PreArmRecs, isS9)))
	t.Logf("  3. prodParams (p_is=1.088) + F_abd=%.3f (1/%.2f): %s", fAbdRatio, bestD1Bio.F, formatMetrics(computeMetrics(s9ProdFAbdRecs, isS9)))

	// ── EXP 3: Per-Pod Bioavailability Distribution (June S1-S4 + Recent S6-S9) ──
	t.Log("\n=== EXP 3: PER-POD BIOAVAILABILITY DISTRIBUTION ===")
	var abdPods []float64
	var armPodF float64
	for _, sid := range []int{6, 7, 8, 9} {
		var podGrid []gridPoint
		for f := 60; f <= 170; f += 5 {
			podGrid = append(podGrid, gridPoint{F: float64(f) / 100.0})
		}
		targetSID := sid
		bestPod := evalGridParallel(podGrid, func(fp, _ float64) ([]siteObsRecord, replayMetrics) {
			recs := runSiteReplay(recentWin, siteReplayConfig{
				Params: preArmParams, Weight: weight, LocTZ: locTZ, Sites: sites, SkipInitialWarm: true,
				BioavailFn: func(id int, _ string) float64 {
					if id == targetSID {
						return fp
					}
					return 1.0
				},
			})
			return recs, computeMetrics(recs, func(r siteObsRecord) bool { return r.SiteID == targetSID })
		})
		loc := ""
		for _, s := range sites {
			if s.ID == sid {
				loc = s.Location
			}
		}
		baseM := computeMetrics(m0Base, func(r siteObsRecord) bool { return r.SiteID == sid })
		t.Logf("  Recent S%d (%-7s): baseRMSE=%5.1f (n=%2d, Bias=%+5.1f) -> best F_pod=%.2f (RMSE=%5.1f)",
			sid, loc, baseM.RMSE, baseM.N, baseM.Bias, bestPod.F, bestPod.Metric.RMSE)
		if loc == "Arm" {
			armPodF = bestPod.F
		} else {
			abdPods = append(abdPods, bestPod.F)
		}
	}

	juneStart := time.Date(2026, 6, 2, 3, 50, 0, 0, time.UTC)
	juneEnd := time.Date(2026, 6, 15, 3, 15, 0, 0, time.UTC)
	juneWin := loadSiteWindowData(conn, juneStart, juneEnd)
	t.Logf("  June CGM window steps: %d", len(juneWin.History))
	juneDenseRecs := runSiteReplay(juneWin, siteReplayConfig{
		Params: preArmParams, Weight: weight, LocTZ: locTZ, Sites: sites, SourceFilter: "cgm", SkipInitialWarm: true,
	})
	juneSparseBase := runSiteReplay(juneWin, siteReplayConfig{
		Params: preArmParams, Weight: weight, LocTZ: locTZ, Sites: sites, SourceFilter: "cgm", ForceSparseMin: 60.0, SkipInitialWarm: true,
	})
	for _, sid := range []int{1, 2, 3, 4} {
		targetSID := sid
		denseM := computeMetrics(juneDenseRecs, func(r siteObsRecord) bool { return r.SiteID == targetSID })
		sparseM := computeMetrics(juneSparseBase, func(r siteObsRecord) bool { return r.SiteID == targetSID })
		var podGrid []gridPoint
		for f := 60; f <= 170; f += 5 {
			podGrid = append(podGrid, gridPoint{F: float64(f) / 100.0})
		}
		bestPod := evalGridParallel(podGrid, func(fp, _ float64) ([]siteObsRecord, replayMetrics) {
			recs := runSiteReplay(juneWin, siteReplayConfig{
				Params: preArmParams, Weight: weight, LocTZ: locTZ, Sites: sites, SourceFilter: "cgm", ForceSparseMin: 60.0, SkipInitialWarm: true,
				BioavailFn: func(id int, _ string) float64 {
					if id == targetSID {
						return fp
					}
					return 1.0
				},
			})
			return recs, computeMetrics(recs, func(r siteObsRecord) bool { return r.SiteID == targetSID })
		})
		t.Logf("  June   S%d (Abdomen): denseCGM meanOnlineISM=%.3f (n=%d) | 60m-sparse baseRMSE=%5.1f (n=%2d, Bias=%+5.1f) -> best F_pod=%.2f (RMSE=%5.1f)",
			sid, denseM.MeanISM, denseM.N, sparseM.RMSE, sparseM.N, sparseM.Bias, bestPod.F, bestPod.Metric.RMSE)
		abdPods = append(abdPods, bestPod.F)
	}

	if len(abdPods) > 1 {
		var sum, sumSq float64
		for _, v := range abdPods {
			sum += v
		}
		mean := sum / float64(len(abdPods))
		for _, v := range abdPods {
			d := v - mean
			sumSq += d * d
		}
		sd := math.Sqrt(sumSq / float64(len(abdPods)-1))
		z := 0.0
		if sd > 0 {
			z = (armPodF - mean) / sd
		}
		t.Logf("  Abdomen pods F_pod (n=%d): values=%v | mean=%.3f, SD=%.3f | Arm S8 F_pod=%.2f (z=%+.2f)",
			len(abdPods), abdPods, mean, sd, armPodF, z)
	}

	// ── EXP 4: Point-by-point S9 trace ───────────────────────────────────────
	t.Log("\n=== EXP 4: POINT-BY-POINT S9 (ABDOMEN LEFT) TRACE ===")
	byTime := func(recs []siteObsRecord) map[int64]siteObsRecord {
		m := make(map[int64]siteObsRecord)
		for _, r := range recs {
			if r.SiteID == 9 {
				m[r.TimeUTC.Unix()] = r
			}
		}
		return m
	}
	mProd := byTime(s9ProdRecs)
	mPre := byTime(s9PreArmRecs)
	mFAbd := byTime(s9ProdFAbdRecs)
	for _, r := range s9ProdRecs {
		if r.SiteID != 9 {
			continue
		}
		ts := r.TimeUTC.Unix()
		rp := mProd[ts]
		ra := mPre[ts]
		rf := mFAbd[ts]
		t.Logf("  %s CST | Obs=%5.1f | prod(1.088): pred=%5.1f err=%+5.1f | preArm(0.855): pred=%5.1f err=%+5.1f | prod+F_abd(%.2f): pred=%5.1f err=%+5.1f",
			r.TimeUTC.In(locTZ).Format("01-02 15:04"), r.ObsBG,
			rp.PredMean, rp.ObsBG-rp.PredMean,
			ra.PredMean, ra.ObsBG-ra.PredMean,
			fAbdRatio, rf.PredMean, rf.ObsBG-rf.PredMean)
	}
}

func logModelBreakdown(t *testing.T, label string, recs []siteObsRecord) {
	t.Helper()
	all := computeMetrics(recs, nil)
	arm := computeMetrics(recs, func(r siteObsRecord) bool { return r.Location == "Arm" })
	abd := computeMetrics(recs, func(r siteObsRecord) bool { return r.Location != "Arm" })
	s6 := computeMetrics(recs, func(r siteObsRecord) bool { return r.SiteID == 6 })
	s7 := computeMetrics(recs, func(r siteObsRecord) bool { return r.SiteID == 7 })
	s8 := computeMetrics(recs, func(r siteObsRecord) bool { return r.SiteID == 8 })
	s9 := computeMetrics(recs, func(r siteObsRecord) bool { return r.SiteID == 9 })
	t.Logf("  %-36s | ALL: %s | ARM(S8): %s | ABD: %s",
		label, formatMetrics(all), formatMetrics(arm), formatMetrics(abd))
	t.Logf("     per-site -> S6:%s | S7:%s | S8:%s | S9:%s",
		formatMetrics(s6), formatMetrics(s7), formatMetrics(s8), formatMetrics(s9))
}
