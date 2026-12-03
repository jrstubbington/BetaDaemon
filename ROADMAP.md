# BetaDaemon Roadmap

*Updated following the Dec 2 diagnostic audit (`4:45 PM` dinner bolus → `5:12 PM` at `53 mg/dL`). Priorities 1 (physiological T1D counter-regulation), 2 (calibrated EnKF process noise `Q`, innovation-adaptive `NIS` inflation, online `ISM` regularization, and plasma-BG hypo guard), 3 (uncertainty-aware Stochastic CVaR-MPC, smooth Kovatchev BGRI risk objective, state-aware pre-bolus safety & regularization, and meal-start delay robustness), the Empirical EnKF Uncertainty Calibration & Causal Replay Backtester, and Value-of-Information (VOI) Active Fingerstick Scheduling are all shipped. Priority 4 and online `GER`/`CarbScale` state augmentation remain tabled until live CGM data returns.*

---

## Priority 3 — Uncertainty-Aware Stochastic MPC & Asymmetric Risk Objective *(Completed)*

**Shipped in:** `services/core/mpc/optimizer.go`, `services/core/mpc/cmaes_optimizer.go`, `services/core/mpc/predictor.go`, `services/core/filter/enkf.go`, `services/core/main.go`

- **Stochastic / CVaR-MPC (`StratifiedMPCMembers`, `OptimizeBolus*CMAESWithContext`):** CMA-ES propagates a 5-member hypo-vulnerability stratified EnKF subset (`p10`, `p25`, `p50`, `p75`, `p90`) and minimizes `meanRisk + 0.65 * CVaR_0.20(hypoRisk) + 1000*U^2 + 15*preBolusMin^2`.
- **Meal-Start Delay Robustness (`MealDelayJitterMin`, `DoseSchedule.WithMealDelay`):** Evaluates deterministic meal-arrival timing jitter (`+10, +5, 0, 0, -5` min across `p10..p90`) inside CVaR-MPC with insulin clocks pinned to their original simulation minutes, directly pricing late-meal hypoglycemia hazard on pre-bolus schedules.
- **Smooth asymmetric Kovatchev BGRI risk (`EvaluateRiskComponents`):** $C^1$-smooth asymmetric log-risk anchored to `[90, 120]` mg/dL with steep quartic tail escalation below `70 mg/dL` and no step discontinuity.
- **State-aware pre-bolus (`MaxSafePreBolusForContext`):** Adjusts `maxPreBolus` using posterior `p10` lower bound, negative BG slope, active IOB, reading staleness (`>20m`), and high-fat / low-GI meals, while retaining the full 15-member `EnKF-Guard` as final safety backstop.

---

## Empirical EnKF Uncertainty Calibration & Replay Backtester *(Completed)*

**Shipped in:** `services/core/filter/enkf.go` (`AssimilateObservationWithDiagnostics`), `services/core/filter/calibration.go` (`SummarizeCalibration`, `GaussianCRPS`), `services/core/replay_backtest.go` (`RunEnKFCalibrationBacktest`, `RunMealReplayBacktest`), `services/core/replay_backtest_test.go`

- **Historical CGM 72h audit (`n = 863`, Jul 23–26):** `RMSE = 34.4 mg/dL`, `MAE = 24.1`, `MeanNIS = 1.69`, `Pred80 = 71.3%`, `CRPS = 17.7`.
- **Historical fingerstick-era audit (`n = 31` out-of-sample, Nov 29–Dec 2):** `RMSE = 111.9`, `MAE = 72.3`, `MeanNIS = 18.90` (`MedNIS = 8.62`), `Cov[p10, p90] = 32.3%`, `CRPS = 63.2`, `Inflated = 55%`. Spread grows monotonically with inter-check gap (`PriorStd = 13.8` at `<=60m`, `20.3` at `60–180m`, `35.8` at `>180m`), confirming the value of VOI-triggered fingersticks before long unmeasured drifts accumulate.
- **Closed-loop meal replay (`n = 8` fingerstick-era meals `>= 15g C`):** Deterministic CMA-ES averaged `3.79U @ 18.1m` pre-bolus with `7/8` violating `p10MinBG < 70` (mean `p10MinBG = 66.8`); Stochastic CVaR-MPC + Meal-Delay Jitter + EnKF-Guard averaged `2.87U @ 8.8m` pre-bolus with mean `p10MinBG = 75.3` (Dec 2 dinner `29C/21F/16P`: `2.7U @ 10m`, `p10MinBG = 72.9` vs actual `5.0U @ 30m` → `53 mg/dL`).

---

### Value-of-Information (VOI) Active Fingerstick Scheduling *(Completed)*

**Shipped in:** `services/core/fingerstick.go` (`ComputeNextCheckVOI`, `evaluateStepVOI`, `VOICheckContext`), `services/core/fingerstick_test.go`, `ui/src/types.ts`

- Computes per-step Value of Information over the +180m forward forecast cone using **5-point Gauss-Hermite quadrature** on asymmetric Kovatchev BGRI risk (`EVPI`), Shannon **information gain** (bits) combining EnKF ensemble spread with metabolic flux uncertainty (`IOB` + `COB`), and `P(BG < 75)` tail probability.
- Preserves all legacy threshold/staleness triggers and attaches optional `voi_score`, `hypo_prob_pct`, `info_gain_bits`, and `trigger_kind` telemetry while gating high-leverage insulin/meal checks, VOI hypo uncertainty, and occlusion re-checks cleanly.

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
