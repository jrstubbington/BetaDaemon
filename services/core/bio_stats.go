package main

import (
	"fmt"
	"math"
	"time"

	"betadaemon/core/model/stubbington"
)

// BioStatBar represents one synthesized physiological state gauge derived
// from the 46-state Stubbington ODE posterior and 15-member EnKF ensemble.
type BioStatBar struct {
	ID         string   `json:"id"`
	Name       string   `json:"name"`
	Subtitle   string   `json:"subtitle"`
	Score      int      `json:"score"`
	Status     string   `json:"status"`
	Tone       string   `json:"tone"`        // "emerald", "cyan", "amber", "rose"
	HigherGood bool     `json:"higher_good"` // true only for cognitive_clarity
	Summary    string   `json:"summary"`
	Drivers    []string `json:"drivers"`
}

// BioStatSuite bundles all live metabolic stat bars computed at current time.
type BioStatSuite struct {
	ComputedAt string       `json:"computed_at"`
	Stats      []BioStatBar `json:"stats"`
}

// BioStatsInput carries posterior ODE state, fluxes, EnKF uncertainties, and context
// captured right at "now" (before the 6-hour forecast rollout mutates the ensemble).
type BioStatsInput struct {
	Now                    time.Time
	Model                  *stubbington.StubbingtonModel
	Diag                   stubbington.DiagnosticSnapshot
	EstimatedBG            float64
	UncertaintyPM          float64
	IOB                    float64
	Forecast               []ForecastPoint
	SiteAgeHours           float64 // -1 if unknown or >168h stale
	HoursSinceStimulant    float64 // -1 if no stimulant dose in last 24h
	EGPOffset              float64
	ISMRatio               float64
	MeanInnovation         float64
	SiteOcclusionSuspected bool
	HistoryTrajectory      []ForecastPoint
}

func clamp01(v float64) float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) || v <= 0 {
		return 0
	}
	if v >= 1 {
		return 1
	}
	return v
}

func scoreInt(v float64) int {
	s := int(math.Round(clamp01(v) * 100.0))
	if s < 0 {
		return 0
	}
	if s > 100 {
		return 100
	}
	return s
}

func classifyRiskTone(score int) (status, tone string) {
	switch {
	case score < 25:
		return "Low", "emerald"
	case score < 55:
		return "Moderate", "cyan"
	case score < 78:
		return "Elevated", "amber"
	default:
		return "High", "rose"
	}
}

func classifyClarityTone(score int) (status, tone string) {
	switch {
	case score >= 80:
		return "Sharp", "emerald"
	case score >= 60:
		return "Steady", "cyan"
	case score >= 38:
		return "Foggy", "amber"
	default:
		return "Impaired", "rose"
	}
}

func computeCognitiveHangover(now time.Time, history []ForecastPoint) (hangoverPen float64, hyperMinutes float64) {
	if len(history) == 0 {
		return 0, 0
	}

	const maxWindowMin = 240.0
	const tauMin = 108.0 // exponential decay time constant (~75m half-life)

	times := make([]time.Time, len(history))
	hasTimes := make([]bool, len(history))
	for i, pt := range history {
		if pt.Timestamp != "" {
			if ts, err := time.Parse(time.RFC3339, pt.Timestamp); err == nil {
				times[i] = ts
				hasTimes[i] = true
			}
		}
	}

	var weightSum, hyperArea, swingArea float64
	for i, pt := range history {
		var ageMin float64
		if hasTimes[i] {
			ageMin = now.Sub(times[i]).Minutes()
		} else {
			ageMin = float64(len(history)-1-i) * 5.0
		}
		if ageMin < 0 || ageMin > maxWindowMin {
			continue
		}

		dtMin := 5.0
		if i > 0 && hasTimes[i] && hasTimes[i-1] {
			dt := times[i].Sub(times[i-1]).Minutes()
			if dt < 1.0 {
				dt = 1.0
			} else if dt > 15.0 {
				dt = 15.0
			}
			dtMin = dt
		}

		w := math.Exp(-ageMin / tauMin)
		weightSum += w * dtMin

		if pt.Mean > 180.0 {
			ex := clamp01((pt.Mean - 180.0) / 100.0)
			hyperArea += ex * w * dtMin
			hyperMinutes += dtMin
		}

		if i > 0 {
			var prevAgeMin float64
			if hasTimes[i-1] {
				prevAgeMin = now.Sub(times[i-1]).Minutes()
			} else {
				prevAgeMin = float64(len(history)-i) * 5.0
			}
			if prevAgeMin >= 0 && prevAgeMin <= maxWindowMin {
				rate := math.Abs(pt.Mean-history[i-1].Mean) / dtMin
				sw := clamp01((rate - 0.9) / 2.0)
				swingArea += sw * w * dtMin
			}
		}
	}

	denom := math.Max(weightSum, 60.0)
	hyperHangover := clamp01((hyperArea / denom) / 0.55)
	swingHangover := clamp01((swingArea / denom) / 0.25)
	hangoverPen = clamp01(0.75*hyperHangover + 0.35*swingHangover)
	return hangoverPen, hyperMinutes
}

// ComputeBioStats transforms the live Stubbington posterior ODE state, organ fluxes,
// and 15-member EnKF spread into 6 actionable physiological stat bars (0–100).
func ComputeBioStats(in BioStatsInput) *BioStatSuite {
	if in.Model == nil || len(in.Model.State) < stubbington.NumStates {
		return &BioStatSuite{
			ComputedAt: in.Now.UTC().Format(time.RFC3339),
			Stats:      []BioStatBar{},
		}
	}

	s := in.Model.State
	bg := in.EstimatedBG
	if bg <= 0 {
		bg = in.Diag.BG
	}

	gutMassG := (s[stubbington.StateQsto1Carb] +
		s[stubbington.StateQsto1_Antrum] +
		s[stubbington.StateQsto_LipidBound] +
		s[stubbington.StateQsto2Carb] +
		s[stubbington.StateQstoLiqCarb] +
		s[stubbington.StateQstoLiq2Carb] +
		s[stubbington.StateQgutCarb] +
		s[stubbington.StateQstoFat] +
		s[stubbington.StateQgutFat] +
		s[stubbington.StateQstoProt] +
		s[stubbington.StateQgutProt]) / 1000.0
	if gutMassG < 0 {
		gutMassG = 0
	}

	tefActive := math.Max(0, s[stubbington.StateTEFActive])
	stimPlasma := math.Max(0, s[stubbington.StateSympPlasma])
	stimNorm := clamp01(stimPlasma / 12.0)
	glycogen := math.Max(0, s[stubbington.StateGlycogen])

	basalDepot, _, _ := in.Model.ComputeBasalDepotPmol()
	fastDepot := s[stubbington.StateT1] + s[stubbington.StateT2] + s[stubbington.StateT3] +
		s[stubbington.StateT4] + s[stubbington.StateT5]
	fastPoolU := math.Max(0, (fastDepot-basalDepot)/6000.0)

	ipb := in.Model.DisposalIpb
	if ipb <= 0 {
		ipb = math.Max(4.5, in.Model.Params.Ipb)
	}
	insFold := math.Max(1.0, in.Diag.I/ipb)

	dGdt := 0.0
	if len(in.Forecast) > 6 {
		dGdt = (in.Forecast[6].Mean - in.Forecast[0].Mean) / 30.0
	}
	localHour := in.Now.Local().Hour()

	// ── 1. Food Coma Index (Postprandial Somnolence) ───────────────────────
	gutLoad := clamp01(gutMassG / 90.0)
	tefLoad := clamp01(tefActive / 20.0)
	insLoad := clamp01(math.Max(0, (in.Diag.I-ipb)/ipb) / 6.0)
	fallLoad := clamp01(math.Max(0, -dGdt) / 2.0)
	comaRaw := 0.35*gutLoad + 0.25*tefLoad + 0.20*insLoad + 0.20*fallLoad
	afternoonDip := gutLoad > 0.25 && ((localHour >= 13 && localHour <= 17) ||
		(in.HoursSinceStimulant >= 8.0 && in.HoursSinceStimulant <= 14.0))
	if afternoonDip {
		comaRaw += 0.15
	}
	comaScore := scoreInt(comaRaw)
	comaStatus, comaTone := classifyRiskTone(comaScore)
	var comaSummary string
	switch {
	case comaScore >= 65 && afternoonDip:
		comaSummary = "Heavy digestive load overlapping afternoon/stimulant dip — post-meal slump likely."
	case comaScore >= 55:
		comaSummary = "Active digestion and thermic heat load driving noticeable postprandial fatigue."
	case comaScore >= 25:
		comaSummary = "Mild digestive workload; energy curve remains manageable."
	default:
		comaSummary = "Gut nearly empty and insulin load light — minimal post-meal heaviness."
	}
	foodComa := BioStatBar{
		ID:         "food_coma",
		Name:       "Food Coma Index",
		Subtitle:   "Postprandial Somnolence",
		Score:      comaScore,
		Status:     comaStatus,
		Tone:       comaTone,
		HigherGood: false,
		Summary:    comaSummary,
		Drivers: []string{
			fmt.Sprintf("Gut %.0fg", gutMassG),
			fmt.Sprintf("TEF %.1f kcal", tefActive),
			fmt.Sprintf("dG/dt %+.1f/m", dGdt),
			fmt.Sprintf("Ins %.1fx", insFold),
		},
	}

	// ── 2. Cognitive Clarity ───────────────────────────────────────────────
	hypoPen := clamp01((85.0 - bg) / 25.0)
	hyperPen := clamp01((bg - 180.0) / 100.0)
	bgPenalty := math.Max(hypoPen, hyperPen)
	swingPen := clamp01((math.Abs(dGdt) - 0.8) / 2.2)
	hangoverPen, hyperMinutes := computeCognitiveHangover(in.Now, in.HistoryTrajectory)

	focusBoost := 0.0
	crashPen := 0.0
	stimChip := "No Stim"
	if in.HoursSinceStimulant >= 1.0 && in.HoursSinceStimulant <= 9.0 && stimNorm >= 0.30 {
		focusBoost = 0.10 * stimNorm
		stimChip = fmt.Sprintf("Focus %.0f%%", stimNorm*100.0)
	} else if in.HoursSinceStimulant >= 10.0 && in.HoursSinceStimulant <= 15.0 && stimNorm < 0.25 {
		crashPen = 0.15
		stimChip = "Evening Dip"
	} else if stimPlasma > 0.2 {
		stimChip = fmt.Sprintf("Stim %.0f%%", stimNorm*100.0)
	}

	clarityRaw := 1.0 - 0.62*bgPenalty - 0.28*swingPen - 0.34*hangoverPen + focusBoost - crashPen
	clarityScore := scoreInt(clarityRaw)
	clarityStatus, clarityTone := classifyClarityTone(clarityScore)
	var claritySummary string
	switch {
	case bg < 75.0:
		claritySummary = "Low glucose neuroglycopenia impairs concentration — treat low first."
	case math.Abs(dGdt) >= 1.8:
		claritySummary = "Rapid glycemic swing causing transient fog despite current range."
	case bg > 240.0:
		claritySummary = "Sustained hyperglycemia slowing mental throughput."
	case hangoverPen >= 0.30 && bg <= 180.0:
		claritySummary = "Post-hyperglycemic recovery drag from recent high excursion — clarity rebuilding."
	case crashPen > 0:
		claritySummary = "Late-day stimulant wear-off reducing sharp focus."
	case clarityScore >= 80:
		claritySummary = "Stable glycemic rate and clear fuel delivery supporting peak focus."
	default:
		claritySummary = "Moderate cognitive bandwidth with mild metabolic drag."
	}
	clarityDrivers := []string{
		fmt.Sprintf("BG %.0f", bg),
		fmt.Sprintf("|dG/dt| %.1f/m", math.Abs(dGdt)),
		stimChip,
	}
	if hangoverPen >= 0.15 {
		if hyperMinutes >= 5.0 {
			clarityDrivers = append(clarityDrivers, fmt.Sprintf("Trail >180: %.0fm", hyperMinutes))
		} else {
			clarityDrivers = append(clarityDrivers, fmt.Sprintf("Swing Drag -%.0f", hangoverPen*34.0))
		}
	}
	cognitiveClarity := BioStatBar{
		ID:         "cognitive_clarity",
		Name:       "Cognitive Clarity",
		Subtitle:   "Mental Sharpness",
		Score:      clarityScore,
		Status:     clarityStatus,
		Tone:       clarityTone,
		HigherGood: true,
		Summary:    claritySummary,
		Drivers:    clarityDrivers,
	}

	// ── 3. Bonk Risk (Exercise / Walk Readiness) ───────────────────────────
	activeU := math.Max(in.IOB, fastPoolU)
	iobRisk := clamp01(activeU / 4.0)
	lowBGRisk := clamp01((140.0 - bg) / 75.0)
	lowGlycRisk := clamp01((600.0 - glycogen) / 450.0)
	fallRisk := clamp01(math.Max(0, -dGdt) / 1.8)
	bonkRaw := 0.42*iobRisk + 0.30*lowBGRisk + 0.16*lowGlycRisk + 0.12*fallRisk
	if activeU >= 2.0 && (bg < 150.0 || (bg < 175.0 && dGdt < -0.8)) {
		bonkRaw += 0.15
	}
	bonkScore := scoreInt(bonkRaw)
	bonkStatus, bonkTone := classifyRiskTone(bonkScore)
	glycPct := clamp01(glycogen/900.0) * 100.0
	var bonkSummary string
	switch {
	case bonkScore >= 70:
		bonkSummary = "AMPK uptake + active insulin will drop BG rapidly on a walk — bring fast carbs."
	case bonkScore >= 45:
		bonkSummary = "Noticeable fast-pool insulin on board; monitor closely if walking or training."
	case bonkScore >= 25:
		bonkSummary = "Light activity safe, keep an eye on downward trend."
	default:
		bonkSummary = "Fueled and low active bolus pressure — green light for a walk or workout."
	}
	bonkRisk := BioStatBar{
		ID:         "bonk_risk",
		Name:       "Bonk Risk",
		Subtitle:   "Walk & Exercise Risk",
		Score:      bonkScore,
		Status:     bonkStatus,
		Tone:       bonkTone,
		HigherGood: false,
		Summary:    bonkSummary,
		Drivers: []string{
			fmt.Sprintf("Fast %.2fU", fastPoolU),
			fmt.Sprintf("IOB %.2fU", in.IOB),
			fmt.Sprintf("Glyc %.0f%%", glycPct),
			fmt.Sprintf("BG %.0f", bg),
		},
	}

	// ── 4. Sleep Sabotage Score ────────────────────────────────────────────
	minLow := bg
	maxHigh := bg
	if len(in.Forecast) > 0 {
		minLow = in.Forecast[0].Low
		maxHigh = in.Forecast[0].High
		for _, pt := range in.Forecast {
			if pt.Low > 0 && pt.Low < minLow {
				minLow = pt.Low
			}
			if pt.High > maxHigh {
				maxHigh = pt.High
			}
		}
	}
	hypoCone := clamp01((85.0 - minLow) / 35.0)
	hyperCone := clamp01((maxHigh - 200.0) / 120.0)
	coneRisk := math.Max(hypoCone, 0.85*hyperCone)
	gutSleepRisk := clamp01(gutMassG / 70.0)
	tefSleepRisk := clamp01(tefActive / 15.0)
	stimSleepRisk := clamp01(stimPlasma / 6.0)
	sleepRaw := 0.35*coneRisk + 0.25*stimSleepRisk + 0.25*gutSleepRisk + 0.15*tefSleepRisk
	sleepScore := scoreInt(sleepRaw)
	sleepStatus, sleepTone := classifyRiskTone(sleepScore)
	var sleepSummary string
	switch {
	case sleepScore >= 70 && minLow < 75.0:
		sleepSummary = "Forecast cone dips toward overnight hypo — stabilize before lights out."
	case sleepScore >= 55 && gutMassG > 30.0:
		sleepSummary = "Late digestive/TEF heat load or lingering stimulant may fragment deep sleep."
	case sleepScore >= 25:
		sleepSummary = "Moderate overnight variability or mild residual digestion."
	default:
		sleepSummary = "Smooth 6h cone, calm gut, and low stimulant — clean sleep setup."
	}
	sleepSabotage := BioStatBar{
		ID:         "sleep_sabotage",
		Name:       "Sleep Sabotage",
		Subtitle:   "Bedtime Readiness",
		Score:      sleepScore,
		Status:     sleepStatus,
		Tone:       sleepTone,
		HigherGood: false,
		Summary:    sleepSummary,
		Drivers: []string{
			fmt.Sprintf("Cone %.0f–%.0f", minLow, maxHigh),
			fmt.Sprintf("Gut %.0fg", gutMassG),
			fmt.Sprintf("TEF %.1f", tefActive),
			fmt.Sprintf("Stim %.1f", stimPlasma),
		},
	}

	// ── 5. Pod Fatigue Index (Site Check Engine Light) ─────────────────────
	ismDropRisk := clamp01((0.92 - in.ISMRatio) / 0.42)
	driftRisk := clamp01(in.EGPOffset / 0.65)
	innovRisk := clamp01((in.MeanInnovation - 8.0) / 45.0)

	var podRaw float64
	siteChip := "Site Unlogged"
	if in.SiteAgeHours >= 0 && in.SiteAgeHours <= maxTrackedSiteAgeHours {
		ageRisk := clamp01((in.SiteAgeHours - 24.0) / 60.0)
		podRaw = 0.35*ageRisk + 0.25*ismDropRisk + 0.20*driftRisk + 0.20*innovRisk
		siteChip = fmt.Sprintf("Site %.0fh", in.SiteAgeHours)
	} else {
		podRaw = 0.45*ismDropRisk + 0.30*driftRisk + 0.25*innovRisk
	}
	if in.SiteOcclusionSuspected && podRaw < 0.85 {
		podRaw = 0.85
	}
	podScore := scoreInt(podRaw)
	podStatus, podTone := classifyRiskTone(podScore)
	var podSummary string
	switch {
	case in.SiteOcclusionSuspected || podScore >= 75:
		podSummary = "Rising absorption resistance and positive residuals point to a failing site/pod."
	case podScore >= 45:
		podSummary = "Early signs of cannula absorption fatigue; watch upcoming correction response."
	default:
		podSummary = "Subcutaneous insulin absorption and residuals look crisp."
	}
	podFatigue := BioStatBar{
		ID:         "pod_fatigue",
		Name:       "Pod Fatigue Index",
		Subtitle:   "Site Check-Engine",
		Score:      podScore,
		Status:     podStatus,
		Tone:       podTone,
		HigherGood: false,
		Summary:    podSummary,
		Drivers: []string{
			siteChip,
			fmt.Sprintf("Efficacy %.0f%%", clamp01(in.ISMRatio/1.5)*150.0),
			fmt.Sprintf("EGP %+.2f", in.EGPOffset),
			fmt.Sprintf("Resid %+.0f", in.MeanInnovation),
		},
	}

	// ── 6. Flux Tug-of-War (Metabolic Chaos Meter) ─────────────────────────
	collision := 2.0 * math.Min(in.Diag.Ra, in.Diag.Uid)
	throughput := in.Diag.Ra + in.Diag.Uid
	collisionNorm := clamp01(collision / 6.0)
	throughputNorm := clamp01((throughput - 1.2) / 7.5)
	spreadNorm := clamp01((in.UncertaintyPM - 5.0) / 35.0)
	chaosRaw := 0.45*collisionNorm + 0.25*throughputNorm + 0.30*spreadNorm
	chaosScore := scoreInt(chaosRaw)
	chaosStatus, chaosTone := classifyRiskTone(chaosScore)
	var chaosSummary string
	switch {
	case chaosScore >= 70:
		chaosSummary = "High-energy tug-of-war: heavy carb influx colliding with heavy insulin disposal — avoid stacking."
	case chaosScore >= 40:
		chaosSummary = "Significant opposing fluxes or ensemble spread in flight; re-check before extra boluses."
	default:
		chaosSummary = "Calm metabolic flux — gut appearance and disposal are tightly balanced."
	}
	fluxTug := BioStatBar{
		ID:         "flux_tug_of_war",
		Name:       "Flux Tug-of-War",
		Subtitle:   "Metabolic Chaos Meter",
		Score:      chaosScore,
		Status:     chaosStatus,
		Tone:       chaosTone,
		HigherGood: false,
		Summary:    chaosSummary,
		Drivers: []string{
			fmt.Sprintf("Ra %.2f", in.Diag.Ra),
			fmt.Sprintf("Uid %.2f", in.Diag.Uid),
			fmt.Sprintf("Spread ±%.0f", in.UncertaintyPM),
		},
	}

	return &BioStatSuite{
		ComputedAt: in.Now.UTC().Format(time.RFC3339),
		Stats:      []BioStatBar{foodComa, cognitiveClarity, bonkRisk, sleepSabotage, podFatigue, fluxTug},
	}
}
