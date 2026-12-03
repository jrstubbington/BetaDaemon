# BetaDaemon Roadmap

*Updated following the Dec 2 diagnostic audit (`4:45 PM` dinner bolus → `53 mg/dL` at `5:12 PM`). Priorities 1 (physiological T1D counter-regulation), 2 (calibrated EnKF process noise `Q`, innovation-adaptive `NIS` inflation, online `ISM` regularization, and plasma-BG hypo guard), and 3 (uncertainty-aware Stochastic CVaR-MPC, smooth Kovatchev BGRI risk objective, state-aware pre-bolus safety & regularization, and meal-start delay robustness) are shipped. Next up are Empirical EnKF Coverage & Replay Backtesting and Value-of-Information Active Fingerstick Scheduling; Priority 4 and online `GER`/`CarbScale` state augmentation are tabled until live CGM data returns.*

---

## Priority 3 — Uncertainty-Aware Stochastic MPC & Asymmetric Risk Objective *(Completed)*

**Shipped in:** `services/core/mpc/optimizer.go`, `services/core/mpc/cmaes_optimizer.go`, `services/core/mpc/predictor.go`, `services/core/filter/enkf.go`, `services/core/main.go`

- **Stochastic / CVaR-MPC (`StratifiedMPCMembers`, `OptimizeBolus*CMAESWithContext`):** CMA-ES propagates a 5-member hypo-vulnerability stratified EnKF subset (`p10`, `p25`, `p50`, `p75`, `p90`) and minimizes `meanRisk + 0.65 * CVaR_0.20(hypoRisk) + 1000*U^2 + 15*preBolusMin^2`.
- **Meal-Start Delay Robustness (`MealDelayJitterMin`, `DoseSchedule.WithMealDelay`):** Evaluates deterministic meal-arrival timing jitter (`+10, +5, 0, 0, -5` min across `p10..p90`) inside CVaR-MPC with insulin clocks pinned to their original simulation minutes, directly pricing late-meal hypoglycemia hazard on pre-bolus schedules.
- **Smooth asymmetric Kovatchev BGRI risk (`EvaluateRiskComponents`):** $C^1$-smooth asymmetric log-risk anchored to `[90, 120]` mg/dL with steep quartic tail escalation below `70 mg/dL` and no step discontinuity.
- **State-aware pre-bolus (`MaxSafePreBolusForContext`):** Adjusts `maxPreBolus` using posterior `p10` lower bound, negative BG slope, active IOB, reading staleness (`>20m`), and high-fat / low-GI meals, while retaining the full 15-member `EnKF-Guard` as final safety backstop.

---

## Next Up

### Empirical EnKF Uncertainty Calibration & Replay Backtester

**Target files:** `services/core/filter/`, offline replay tooling over `data/betadaemon.db` (read-only)

- Measure empirical `[p10, p90]` ensemble coverage against the nominal ~80% target and empirical Normalized Innovation Squared (`NIS`) mean against ~1.0 across historical fingerstick intervals.
- Build a read-only closed-loop replay harness over historical meals and fingersticks to quantify pre-bolus timing, `p10MinBG`, and hypo prevention before/after estimator changes.

### Value-of-Information (VOI) Active Fingerstick Scheduling

**Target files:** `services/core/fingerstick.go` (`ComputeNextCheck`), `services/core/filter/`

- Upgrade `ComputeNextCheck` so check timing responds directly to posterior ensemble spread, projected `p10` hypoglycemia hazard, and post-correction/post-meal uncertainty rather than fixed timers alone.

---

## Tabled (Until Live CGM Data Returns)

### Priority 4 — Reconcile ODE Insulin Tail with Clinical DIA

**Target files:** `services/core/model/stubbington/core.go`, `services/core/model/stubbington/insulin.go`, `services/core/model/stubbington/disposal.go`

1. **Audit ODE IOB vs. Clinical 5h DIA:**
   - In the Dec 2 `4:44 PM` replay (`2h 34m` after a `5.2U` correction bolus), `RawODEIOB` had already cleared to `0.16U` while `ClinicalIOB` (5h DIA / 60m peak) stood at `0.96U` (`EnableDepotPenalty = false`, `KLymph = 0.012`, `FracSlow = 0.15`, `p_ktr_mult = 1.107`).
   - Because the ODE optimizer sees only `RawODEIOB`, it treats 2.5h-old large boluses as nearly exhausted even while the UI displays `~1.0U` IOB.
   - Audit and recalibrate large-bolus depot slowing (`EnableDepotPenalty`), slow lymphatic fraction (`fSlow` / `KLymph`), and slow disposal pathway (`FracSlow` / `P2U_slow`) against multi-hour correction case studies to align ODE IOB tails with physiological 4–5h Fiasp PD once high-frequency CGM tails are available.

### Online GER / `CarbScale` EnKF State Augmentation

- Augmenting the EnKF state vector to infer per-meal gastric emptying rate (`GER`) and effective carbohydrate bio-availability (`CarbScale`) online is deferred until live CGM streams provide dense postprandial trajectory observability.
