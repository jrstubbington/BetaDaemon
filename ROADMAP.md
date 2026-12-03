# BetaDaemon Roadmap

*Updated following the Dec 2 diagnostic audit (`4:45 PM` dinner bolus → `53 mg/dL` at `5:12 PM`). Priorities 1 (physiological T1D counter-regulation), 2 (calibrated EnKF process noise `Q`, innovation-adaptive `NIS` inflation, online `ISM` regularization, and plasma-BG hypo guard), and 3 (uncertainty-aware Stochastic CVaR-MPC, smooth Kovatchev BGRI risk objective, and state-aware pre-bolus safety & regularization) are shipped; Priority 4 below is queued next.*

---

## Priority 3 — Uncertainty-Aware Stochastic MPC & Asymmetric Risk Objective *(Completed)*

**Shipped in:** `services/core/mpc/optimizer.go`, `services/core/mpc/cmaes_optimizer.go`, `services/core/filter/enkf.go`, `services/core/main.go`

- **Stochastic / CVaR-MPC (`StratifiedMPCMembers`, `OptimizeBolus*CMAESWithContext`):** CMA-ES propagates a 5-member hypo-vulnerability stratified EnKF subset (`p10`, `p25`, `p50`, `p75`, `p90`) and minimizes `meanRisk + 0.65 * CVaR_0.20(hypoRisk) + 1000*U^2 + 15*preBolusMin^2`.
- **Smooth asymmetric Kovatchev BGRI risk (`EvaluateRiskComponents`):** $C^1$-smooth asymmetric log-risk anchored to `[90, 120]` mg/dL with steep quartic tail escalation below `70 mg/dL` and no step discontinuity.
- **State-aware pre-bolus (`MaxSafePreBolusForContext`):** Adjusts `maxPreBolus` using posterior `p10` lower bound, negative BG slope, active IOB, reading staleness (`>20m`), and high-fat / low-GI meals, while retaining the full 15-member `EnKF-Guard` as final safety backstop.

---

## Priority 4 — Reconcile ODE Insulin Tail with Clinical DIA

**Target files:** `services/core/model/stubbington/core.go`, `services/core/model/stubbington/insulin.go`, `services/core/model/stubbington/disposal.go`

1. **Audit ODE IOB vs. Clinical 5h DIA:**
   - In the Dec 2 `4:44 PM` replay (`2h 34m` after a `5.2U` correction bolus), `RawODEIOB` had already cleared to `0.16U` while `ClinicalIOB` (5h DIA / 60m peak) stood at `0.96U` (`EnableDepotPenalty = false`, `KLymph = 0.012`, `FracSlow = 0.15`, `p_ktr_mult = 1.107`).
   - Because the ODE optimizer sees only `RawODEIOB`, it treats 2.5h-old large boluses as nearly exhausted even while the UI displays `~1.0U` IOB.
   - Audit and recalibrate large-bolus depot slowing (`EnableDepotPenalty`), slow lymphatic fraction (`fSlow` / `KLymph`), and slow disposal pathway (`FracSlow` / `P2U_slow`) against multi-hour correction case studies to align ODE IOB tails with physiological 4–5h Fiasp PD.
