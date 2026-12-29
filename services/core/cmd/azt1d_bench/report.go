package main

import (
	"encoding/csv"
	"fmt"
	"math"
	"os"
	"strings"
)

func fmtNum(v float64, prec int) string {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return "NA"
	}
	return fmt.Sprintf("%.*f", prec, v)
}

func fmtSigned(v float64, prec int) string {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return "NA"
	}
	return fmt.Sprintf("%+.*f", prec, v)
}

func fmtPct(v float64) string {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return "NA"
	}
	return fmt.Sprintf("%.1f%%", v)
}

func paramAt(p []float64, idx int, def float64) float64 {
	if idx < len(p) {
		return p[idx]
	}
	return def
}

func mapStatusLabel(cal CalibrationOutcome) string {
	switch {
	case cal.Tier2GatePassed:
		return "promoted_tier2"
	case cal.Tier1GatePassed && cal.Tier2Promoted && !cal.Tier2GatePassed:
		return "promoted_tier1(t2_gated)"
	case cal.Tier1GatePassed:
		return "promoted_tier1"
	case cal.Tier1Promoted && !cal.Tier1GatePassed:
		return "gated_tier1"
	case cal.Tier2Promoted && !cal.Tier2GatePassed:
		return "gated_tier2"
	default:
		return "held_day0"
	}
}

// WriteCSVLeaderboard emits the complete per-subject AZT1D benchmark table as CSV.
func WriteCSVLeaderboard(path string, results []SubjectResult) error {
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	defer f.Close()
	w := csv.NewWriter(f)
	header := []string{
		"subject_id", "status", "error",
		"weight_kg", "ffm_source", "vg_prior_mult", "base_basal_u_hr",
		"train_tdi_u_day", "ism_prior", "ism_prior_source",
		"bg_readings", "meals", "ai_est_meals", "boluses",
		"train_steps", "test_steps", "train_wins", "holdout_wins",
		"arm_a_open_rmse", "arm_b_open_rmse", "arm_c_open_rmse",
		"delta_c_minus_a_open_rmse", "delta_c_minus_b_open_rmse",
		"arm_a_open_bias", "arm_b_open_bias", "arm_c_open_bias",
		"arm_a_clarke_a", "arm_b_clarke_a", "arm_c_clarke_a",
		"arm_a_cg_ega", "arm_b_cg_ega", "arm_c_cg_ega",
		"arm_a_1h_rmse", "arm_b_1h_rmse", "arm_c_1h_rmse",
		"arm_a_2h_rmse", "arm_b_2h_rmse", "arm_c_2h_rmse",
		"arm_b_2h_cg_ega", "arm_c_2h_cg_ega",
		"arm_b_2h_hcg", "arm_c_2h_hcg",
		"arm_b_mean_ism", "arm_c_mean_ism",
		"map_status", "ism", "egp", "ger", "ktr", "vg",
		"tier1_gate_reason", "tier2_gate_reason", "duration_sec",
	}
	if err := w.Write(header); err != nil {
		return err
	}
	for _, r := range results {
		status := "ok"
		if r.Err != "" {
			status = "error"
		}
		dCA := r.ArmC.OpenLoop.RMSE - r.ArmA.OpenLoop.RMSE
		dCB := r.ArmC.OpenLoop.RMSE - r.ArmB.OpenLoop.RMSE
		row := []string{
			r.SubjectID, status, r.Err,
			fmtNum(r.BodyComp.EffectiveWeightKg, 2), r.BodyComp.FFMSource, fmtNum(r.BodyComp.VGPriorMult, 4), fmtNum(r.BaseBasal, 3),
			fmtNum(r.TrainTDI, 2), fmtNum(r.ISMPrior, 4), r.ISMPriorSource,
			fmt.Sprintf("%d", r.Stats.BGReadings), fmt.Sprintf("%d", r.Stats.Meals), fmt.Sprintf("%d", r.Stats.AIEstMeals), fmt.Sprintf("%d", r.Stats.Boluses),
			fmt.Sprintf("%d", r.TrainSteps), fmt.Sprintf("%d", r.TestSteps), fmt.Sprintf("%d", r.TrainWins), fmt.Sprintf("%d", r.HoldoutWins),
			fmtNum(r.ArmA.OpenLoop.RMSE, 3), fmtNum(r.ArmB.OpenLoop.RMSE, 3), fmtNum(r.ArmC.OpenLoop.RMSE, 3),
			fmtNum(dCA, 3), fmtNum(dCB, 3),
			fmtNum(r.ArmA.OpenLoop.Bias, 3), fmtNum(r.ArmB.OpenLoop.Bias, 3), fmtNum(r.ArmC.OpenLoop.Bias, 3),
			fmtNum(r.ArmA.OpenLoop.ClarkeA, 2), fmtNum(r.ArmB.OpenLoop.ClarkeA, 2), fmtNum(r.ArmC.OpenLoop.ClarkeA, 2),
			fmtNum(r.ArmA.OpenLoop.CGEGAAcc, 2), fmtNum(r.ArmB.OpenLoop.CGEGAAcc, 2), fmtNum(r.ArmC.OpenLoop.CGEGAAcc, 2),
			fmtNum(r.ArmA.EnKF1h.RMSE, 3), fmtNum(r.ArmB.EnKF1h.RMSE, 3), fmtNum(r.ArmC.EnKF1h.RMSE, 3),
			fmtNum(r.ArmA.EnKF2h.RMSE, 3), fmtNum(r.ArmB.EnKF2h.RMSE, 3), fmtNum(r.ArmC.EnKF2h.RMSE, 3),
			fmtNum(r.ArmB.EnKF2h.CGEGAAcc, 2), fmtNum(r.ArmC.EnKF2h.CGEGAAcc, 2),
			fmtNum(r.ArmB.EnKF2h.HypoAcc, 2), fmtNum(r.ArmC.EnKF2h.HypoAcc, 2),
			fmtNum(r.ArmB.MeanISM, 4), fmtNum(r.ArmC.MeanISM, 4),
			mapStatusLabel(r.Cal),
			fmtNum(paramAt(r.Cal.Params, 0, 1.0), 4),
			fmtNum(paramAt(r.Cal.Params, 2, 1.0), 4),
			fmtNum(paramAt(r.Cal.Params, 1, 1.0), 4),
			fmtNum(paramAt(r.Cal.Params, 16, 1.0), 4),
			fmtNum(paramAt(r.Cal.Params, 9, 1.0), 4),
			r.Cal.Tier1GateReason, r.Cal.Tier2GateReason,
			fmtNum(r.DurationSec, 2),
		}
		if err := w.Write(row); err != nil {
			return err
		}
	}
	w.Flush()
	return w.Error()
}

// WriteMarkdownLeaderboard writes the cohort summary, learned multiplier
// distributions, and per-subject leaderboard to a clean Markdown report.
func WriteMarkdownLeaderboard(path string, cfg BenchConfig, results []SubjectResult) error {
	var b strings.Builder
	var okResults []SubjectResult
	for _, r := range results {
		if r.Err == "" {
			okResults = append(okResults, r)
		}
	}

	b.WriteString("# AZT1D Multi-Cohort Benchmark Leaderboard\n\n")
	fmt.Fprintf(&b, "- **Subjects evaluated:** `%d` / `%d` (`train_frac = %.2f`, `tier2 = %v`, `auto_basal = %v`, `smoke = %v`)\n",
		len(okResults), len(results), cfg.TrainFrac, cfg.EnableTier2, cfg.AutoBasal, cfg.Smoke)
	b.WriteString("- **Arms:**\n")
	b.WriteString("  - **Arm A:** Stock UVA/Padova baseline (`1.00×`; 1h/2h columns are open-loop rolling reference)\n")
	b.WriteString("  - **Arm B:** Stubbington-Padova v1.0 (`2b85f7b`) Day-0 (`VG_prior` + `BW_eff` + TDI-scaled `ISM_prior`, Live EnKF)\n")
	b.WriteString("  - **Arm C:** Stubbington-Padova v1.0 (`2b85f7b`) + Automated Tier-1 / Tier-2 MAP (TDI-centered `ISM_prior`, patient-relative gates, Tier-1 fallback, Live EnKF)\n\n")

	// Collect summary arrays
	var (
		aOpen, bOpen, cOpen       []float64
		a1h, b1h, c1h             []float64
		a2h, b2h, c2h             []float64
		bCG, cCG, bCG2, cCG2      []float64
		pISM, pEGP, pGER, pKtr, pVG []float64
		winCA, winCB              int
		t1Promo, t2Promo, gated   int
		heldDay0                  int
	)
	for _, r := range okResults {
		aOpen = append(aOpen, r.ArmA.OpenLoop.RMSE)
		bOpen = append(bOpen, r.ArmB.OpenLoop.RMSE)
		cOpen = append(cOpen, r.ArmC.OpenLoop.RMSE)
		a1h = append(a1h, r.ArmA.EnKF1h.RMSE)
		b1h = append(b1h, r.ArmB.EnKF1h.RMSE)
		c1h = append(c1h, r.ArmC.EnKF1h.RMSE)
		a2h = append(a2h, r.ArmA.EnKF2h.RMSE)
		b2h = append(b2h, r.ArmB.EnKF2h.RMSE)
		c2h = append(c2h, r.ArmC.EnKF2h.RMSE)
		bCG = append(bCG, r.ArmB.OpenLoop.CGEGAAcc)
		cCG = append(cCG, r.ArmC.OpenLoop.CGEGAAcc)
		bCG2 = append(bCG2, r.ArmB.EnKF2h.CGEGAAcc)
		cCG2 = append(cCG2, r.ArmC.EnKF2h.CGEGAAcc)
		pISM = append(pISM, paramAt(r.Cal.Params, 0, 1.0))
		pEGP = append(pEGP, paramAt(r.Cal.Params, 2, 1.0))
		pGER = append(pGER, paramAt(r.Cal.Params, 1, 1.0))
		pKtr = append(pKtr, paramAt(r.Cal.Params, 16, 1.0))
		pVG = append(pVG, paramAt(r.Cal.Params, 9, 1.0))
		if !math.IsNaN(r.ArmC.OpenLoop.RMSE) && !math.IsNaN(r.ArmA.OpenLoop.RMSE) && r.ArmC.OpenLoop.RMSE < r.ArmA.OpenLoop.RMSE {
			winCA++
		}
		if !math.IsNaN(r.ArmC.OpenLoop.RMSE) && !math.IsNaN(r.ArmB.OpenLoop.RMSE) && r.ArmC.OpenLoop.RMSE < r.ArmB.OpenLoop.RMSE {
			winCB++
		}
		switch {
		case r.Cal.Tier2GatePassed:
			t2Promo++
		case r.Cal.Tier1GatePassed:
			t1Promo++
		case r.Cal.Tier1Promoted || r.Cal.Tier2Promoted:
			gated++
		default:
			heldDay0++
		}
	}

	b.WriteString("## Cohort Summary\n\n")
	b.WriteString("| Metric | N | Mean | Median | IQR | P90 | Min | Max |\n")
	b.WriteString("|:---|---:|---:|---:|---:|---:|---:|---:|\n")
	writeStatRow := func(label string, vals []float64, prec int) {
		s := ComputeCohortStats(vals)
		fmt.Fprintf(&b, "| %s | %d | %s | %s | %s | %s | %s | %s |\n",
			label, s.N, fmtNum(s.Mean, prec), fmtNum(s.Median, prec), fmtNum(s.IQR, prec),
			fmtNum(s.P90, prec), fmtNum(s.Min, prec), fmtNum(s.Max, prec))
	}
	writeStatRow("Arm A Open-Loop RMSE (mg/dL)", aOpen, 1)
	writeStatRow("Arm B Open-Loop RMSE (mg/dL)", bOpen, 1)
	writeStatRow("Arm C Open-Loop RMSE (mg/dL)", cOpen, 1)
	writeStatRow("Arm A Rolling 1h RMSE (mg/dL)", a1h, 1)
	writeStatRow("Arm B EnKF 1h RMSE (mg/dL)", b1h, 1)
	writeStatRow("Arm C EnKF 1h RMSE (mg/dL)", c1h, 1)
	writeStatRow("Arm A Rolling 2h RMSE (mg/dL)", a2h, 1)
	writeStatRow("Arm B EnKF 2h RMSE (mg/dL)", b2h, 1)
	writeStatRow("Arm C EnKF 2h RMSE (mg/dL)", c2h, 1)
	writeStatRow("Arm B Open-Loop CG-EGA (%)", bCG, 1)
	writeStatRow("Arm C Open-Loop CG-EGA (%)", cCG, 1)
	writeStatRow("Arm B EnKF 2h CG-EGA (%)", bCG2, 1)
	writeStatRow("Arm C EnKF 2h CG-EGA (%)", cCG2, 1)

	b.WriteString("\n### Win Rates & MAP Promotion Outcomes\n\n")
	if len(okResults) > 0 {
		fmt.Fprintf(&b, "- **Arm C vs. Arm A (Open-Loop RMSE):** `%d / %d` (`%.1f%%`)\n", winCA, len(okResults), 100.0*float64(winCA)/float64(len(okResults)))
		fmt.Fprintf(&b, "- **Arm C vs. Arm B (Open-Loop RMSE):** `%d / %d` (`%.1f%%`)\n", winCB, len(okResults), 100.0*float64(winCB)/float64(len(okResults)))
	}
	fmt.Fprintf(&b, "- **MAP Status:** Tier-2 promoted `%d`, Tier-1 promoted `%d`, pre-commit gated `%d`, held Day-0 `%d`\n\n",
		t2Promo, t1Promo, gated, heldDay0)

	b.WriteString("## Learned Multiplier Distribution (Arm C)\n\n")
	b.WriteString("| Multiplier | N | Mean | Median | IQR | P90 | Min | Max |\n")
	b.WriteString("|:---|---:|---:|---:|---:|---:|---:|---:|\n")
	writeStatRow("ISM (`p[0]`)", pISM, 3)
	writeStatRow("EGP (`p[2]`)", pEGP, 3)
	writeStatRow("GER (`p[1]`)", pGER, 3)
	writeStatRow("Ktr (`p[16]`)", pKtr, 3)
	writeStatRow("VG (`p[9]`)", pVG, 3)

	b.WriteString("\n## Per-Subject Leaderboard\n\n")
	b.WriteString("| Subject | Win (T/H) | TDI / ISM₀ | Arm A Open | Arm B Open | Arm C Open | Δ(C−A) | Open CG-EGA (A/B/C) | EnKF 1h/2h (B → C) | 2h HCG (B/C) | MeanISM (C) | MAP Status | ISM / EGP / GER / Ktr / VG |\n")
	b.WriteString("|:---|:---:|:---:|---:|---:|---:|---:|:---:|:---:|:---:|---:|:---|:---:|\n")
	for _, r := range results {
		if r.Err != "" {
			fmt.Fprintf(&b, "| %s | — | — | ERR | ERR | ERR | — | — | — | — | — | error: %s | — |\n", r.SubjectID, r.Err)
			continue
		}
		dCA := r.ArmC.OpenLoop.RMSE - r.ArmA.OpenLoop.RMSE
		fmt.Fprintf(&b, "| %s | %d/%d | %s / %s | %s | %s | %s | %s | %s / %s / %s | %s/%s → %s/%s | %s / %s | %s | %s | %.2f / %.2f / %.2f / %.2f / %.2f |\n",
			r.SubjectID, r.TrainWins, r.HoldoutWins,
			fmtNum(r.TrainTDI, 1), fmtNum(r.ISMPrior, 2),
			fmtNum(r.ArmA.OpenLoop.RMSE, 1),
			fmtNum(r.ArmB.OpenLoop.RMSE, 1),
			fmtNum(r.ArmC.OpenLoop.RMSE, 1),
			fmtSigned(dCA, 1),
			fmtPct(r.ArmA.OpenLoop.CGEGAAcc), fmtPct(r.ArmB.OpenLoop.CGEGAAcc), fmtPct(r.ArmC.OpenLoop.CGEGAAcc),
			fmtNum(r.ArmB.EnKF1h.RMSE, 1), fmtNum(r.ArmB.EnKF2h.RMSE, 1),
			fmtNum(r.ArmC.EnKF1h.RMSE, 1), fmtNum(r.ArmC.EnKF2h.RMSE, 1),
			fmtPct(r.ArmB.EnKF2h.HypoAcc), fmtPct(r.ArmC.EnKF2h.HypoAcc),
			fmtNum(r.ArmC.MeanISM, 3),
			mapStatusLabel(r.Cal),
			paramAt(r.Cal.Params, 0, 1.0),
			paramAt(r.Cal.Params, 2, 1.0),
			paramAt(r.Cal.Params, 1, 1.0),
			paramAt(r.Cal.Params, 16, 1.0),
			paramAt(r.Cal.Params, 9, 1.0),
		)
	}
	return os.WriteFile(path, []byte(b.String()), 0o644)
}
