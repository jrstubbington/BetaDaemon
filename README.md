<div align="center">

<img src="ui/public/logo.svg" alt="BetaDaemon Logo" width="88" />

# BetaDaemon

**Physiological Digital Twin, Square-Root EnKF State Estimator & Stochastic CVaR-MPC Decision Engine for Type 1 Diabetes**

[![Go 1.25+](https://img.shields.io/badge/Go-1.25%2B-00ADD8?style=flat-square&logo=go&logoColor=white)](services/core/go.mod)
[![React + TypeScript](https://img.shields.io/badge/UI-React%20%2B%20TypeScript-3178C6?style=flat-square&logo=react&logoColor=white)](ui/src/types.ts)
[![PyTorch + FastAPI](https://img.shields.io/badge/ML-PyTorch%20%2B%20FastAPI-EE4C2C?style=flat-square&logo=pytorch&logoColor=white)](services/ml/main.py)
[![47-State ODE](https://img.shields.io/badge/Twin-47--State%20ODE-10B981?style=flat-square)](MODEL_SPEC.md)
[![15-Member EnSRF](https://img.shields.io/badge/Estimator-15--Member%20EnSRF-06B6D4?style=flat-square)](services/core/filter/enkf.go)
[![License: AGPL v3](https://img.shields.io/badge/License-AGPL%20v3-6366F1?style=flat-square)](LICENSE)

[Why BetaDaemon?](#why-betadaemon) · [Architecture](#architecture) · [Under the Hood](#under-the-hood) · [Benchmarks](#verified-calibration--replay-benchmarks) · [Quick Start](#quick-start) · [Research](#research--documentation)

<br />

<img src="docs/assets/dashboard.png" alt="BetaDaemon Command Center — Fingerstick-Anchored EnKF Dashboard" width="100%" />
<br />
<sub><b>Command Center UI (Fingerstick-Anchored Mode):</b> Live EnKF uncertainty cone (<code>[p10, p90]</code>), <b>VOI Active Fingerstick Scheduler</b> flagging rising overnight hypo risk (<code>Next Check in 3h 0m · 4% chance &lt;75</code>), and <b>Live Metabolic Telemetry</b> driven by the 47-state ODE.</sub>

</div>

---

> [!CAUTION]
> **Medical Disclaimer:** BetaDaemon is a personal research project and educational prototype — **not** an FDA-cleared medical device. Never rely on model estimates alone for insulin dosing decisions; always confirm clinically with a blood glucose meter and consult your endocrinologist.

---

## Why BetaDaemon?

Most diabetes tools sit at one of two extremes: brittle **static pump calculators** (`ICR` / `ISF` arithmetic that ignores fat/protein/glycemic index and uncertainty) or **opaque CGM-only black boxes** that collapse completely when a sensor fails. BetaDaemon fuses **first-principles human metabolic physiology** with **Bayesian data assimilation** and **risk-averse stochastic control**—working seamlessly with live CGM streams or **CGM-free Fingerstick-Anchored Mode**.

| Capability | Standard Pump Calculators | Black-Box CGM ML | BetaDaemon |
| :--- | :---: | :---: | :--- |
| **CGM-Free Operation** | Point lookup only | Fails without 5-min CGM | **Fingerstick-Anchored EnSRF** tracks latent BG, IOB & COB between checks |
| **Mixed-Macro Physiology** | Net carbs only | Implicit correlations | **Fat/CCK pyloric brake**, 3-stage protein GNG & GI digestion dynamics |
| **Uncertainty Quantification** | None | Point forecasts | **15-member EnSRF** `[p10, p90]` cones with innovation-adaptive inflation |
| **Hypoglycemia Risk Pricing** | Linear fixed target | MSE-symmetric | **Smooth $C^1$ Kovatchev BGRI + $\text{CVaR}_{0.20}$** + meal-delay timing jitter |
| **Active Sensing** | Fixed timers | Passive | **VOI Check Scheduler** (5-pt Gauss-Hermite EVPI + Shannon info gain) |
| **Stimulant PK-PD** | Unmodeled | Unmodeled | **Biphasic XR/IR PK** with receptor tolerance ($\tau = 240\text{ min}$) & withdrawal |

---

## Architecture

```mermaid
flowchart LR
    Inputs["Data Inputs<br/>(BGM / CGM · Meals · Boluses · Meds)"] --> EnKF["15-Member Square-Root EnSRF<br/>+ 47-State Organ-Modular ODE"]
    EnKF --> VOI["VOI Active Fingerstick<br/>Scheduler (+180 min EVPI)"]
    EnKF --> MPC["Stochastic CVaR-MPC<br/>(BGRI + Meal-Delay Jitter + EnKF-Guard)"]
    EnKF --> Bio["Live Metabolic Telemetry<br/>& Occlusion Guard"]
    LSTM["13-Feature Residual LSTM<br/>(Lookback ODE Errors)"] -.-> MPC
    VOI --> UI["BetaDaemon Command Center<br/>(Go API :8080 · React UI)"]
    MPC --> UI
    Bio --> UI
```

---

## Under the Hood

### 1. 47-State Organ-Modular Physiological Twin (`services/core/model/stubbington`)
- **Multi-Stream GI Tract:** Separate solid, antrum, and lipid-bound carbohydrate compartments modulated by dietary fat/CCK pyloric braking, glycemic index, and a 3-stage protein gluconeogenesis pathway ($F = 0.90$ enterocyte bioavailability).
- **Subcutaneous Insulin Cascade:** 5-compartment Erlang transit chain modeling rapid-acting Fiasp niacinamide capillary bypass alongside a slow lymphatic tail.
- **Dual-Pathway Liver & Counter-Regulation:** Depletable glycogenolysis, Rothman reciprocity gluconeogenesis, portal NHGU, renal clearance, and calibrated T1D glucagon/epinephrine counter-regulation without artificial `~70 mg/dL` ODE floors.
- **Biphasic Stimulant PK-PD:** Dual-pulse XR/IR pharmacokinetics driving slow sympathetic receptor tolerance (`StateSympTolerance`, $\tau = 240\text{ min}$) for daytime EGP amplification and evening withdrawal suppression ($M_{\text{symp}}$).
- **Strict Plant / Sensor Separation:** Capillary fingersticks observe true plasma glucose (`GetPlasmaBG()`), cleanly separated from interstitial CGM lag (`GetBG()`).

### 2. Innovation-Adaptive Square-Root EnKF (`services/core/filter`)
- **Distinct Observation Operators:** Uses Whitaker–Hamill deterministic EnSRF updates with separate $h_{\text{BGM}}$ ($\sigma \ge 4.0\text{ mg/dL}$) and $h_{\text{CGM}}$ ($\sigma \ge 10.0\text{ mg/dL}$) operators.
- **Physiological Uncertainty Propagation:** Deterministic state-preserving process noise $Q$ scaled by active IOB and COB spreads across unmeasured intervals without corrupting plasma/interstitial rates ($dG_t/dt$).
- **NIS-Adaptive Covariance Inflation:** When a surprise fingerstick hits normalized innovation squared $\text{NIS} > 4.0$, glucose-only covariance inflation snaps posterior BG cleanly to the meter reading while using pre-inflation cross-covariances for observability-gated online `ISM` and `EGPOffset` learning.

### 3. Stochastic CVaR-MPC & Meal-Delay Robustness (`services/core/mpc`)
CMA-ES optimizes multi-wave or split boluses plus pre-bolus lead times over a **5-member hypo-stratified EnKF subset** (`p10`, `p25`, `p50`, `p75`, `p90`) with deterministic **meal-arrival timing jitter** (`+10`, `+5`, `0`, `0`, `-5 min` via clock-invariant `DoseSchedule.WithMealDelay`):

$$\mathcal{J}(\mathbf{u}) = \overline{R}_{\text{BGRI}} + 0.65 \cdot \mathrm{CVaR}_{0.20}(R_{\text{hypo}}) + 1000\,U^2 + 15\,t_{\text{pb}}^2$$

- **Smooth Asymmetric Kovatchev BGRI:** $C^1$-continuous log-risk anchored to `[90, 120] mg/dL` with steep quartic tail escalation below `70 mg/dL`.
- **Layered Safety Backstops:** Context-aware `MaxSafePreBolusForContext` (accounting for `p10`, BG slope, active IOB, reading staleness, and fat/GI), a 15-member full-ensemble plasma-BG `EnKF-Guard` (`p10 >= 70 mg/dL`), and hard lockouts when BG is `>60 min` stale or meter reads `HI`.

### 4. Value-of-Information (VOI) Active Fingerstick Scheduling (`services/core/fingerstick.go`)
`ComputeNextCheckVOI` scans the forward `+180 min` horizon to recommend *when* checking a fingerstick buys the highest clinical risk reduction:
- **EVPI over BGRI Risk:** Evaluates $\mathbb{E}[R(G_t)] - R(\mu_t)$ at each 5-minute step using **5-point Gauss-Hermite quadrature** over effective uncertainty $\sigma_{\text{eff}} = \sqrt{\sigma_{\text{ens}}^2 + \sigma_{\text{flux}}(t, \text{IOB}, \text{COB})^2}$.
- **Shannon Information Gain & Tail Hazard:** Combines bit-level entropy reduction $\frac{1}{2}\log_2(1 + \sigma_{\text{eff}}^2 / \sigma_{\text{obs}}^2)$ and $P(G_t < 75\text{ mg/dL})$ with occlusion, rapid-drop, and `p10 <= 80` triggers—alerting early under high insulin/meal leverage while coasting quietly on stable trajectories.

### 5. Multi-Stratum Bayesian MAP System ID & Residual LSTM (`services/core/optimizer`, `services/ml`)
- **4D/5D/6D MAP CMA-ES:** Identifies orthogonal personal parameters (`ISM`, `GER`, `EGP`, `KtrMultiplier`, plus optional `G_symp` & `G_withdraw` across multi-day stimulant strata) with Gauss-Newton Fisher/Laplace identifiability diagnostics.
- **13-Feature Residual LSTM:** 2-layer PyTorch LSTM (`services/ml`) trained on clamped lookback ODE residuals (`obs - pred`) and stimulant features (`symp_sigma`, `symp_tolerance`, `hours_since_dose`) with strictly leak-free Leave-One-Day-Out cross-validation (`services/ml/offline_eval.py`).

---

## Verified Calibration & Replay Benchmarks

Evaluated with BetaDaemon's strictly causal read-only replay harness ([`services/core/replay_backtest.go`](services/core/replay_backtest.go)):

| Evaluation Suite | Key Results |
| :--- | :--- |
| **72h Continuous CGM Audit** (`n = 863`, out-of-sample) | `RMSE = 34.4 mg/dL` · `MAE = 24.1` · `MeanNIS = 1.69` · `Pred80 = 71.3%` · `CRPS = 17.7` |
| **Closed-Loop Meal Replay — Deterministic CMA-ES** (`n = 8` meals $\ge 15\text{g}$ C) | Avg `3.79U @ 18.1m` pre-bolus · Mean `p10MinBG = 66.8 mg/dL` · **`7/8` violated `p10 < 70`** |
| **Closed-Loop Meal Replay — Stochastic CVaR-MPC + Delay Jitter + EnKF-Guard** (`n = 8`) | Avg `2.87U @ 8.8m` pre-bolus · Mean `p10MinBG = 75.3 mg/dL` · **`1/8` `<70`** (an unbolused `0.0U` snack) |

<div align="center">

<img src="docs/assets/case_studies.jpg" alt="12-Hour Open-Loop Mixed-Meal Case Study Fits" width="100%" />
<br />
<sub><b>12-Hour Open-Loop Mixed-Meal Case Studies (Pure ODE Trajectory vs. Actual CGM):</b> Heavy mixed meals such as <code>204g carbs + 81g fat + 10.1U</code> (<code>RMSE = 16.4 mg/dL</code> · <code>Clarke A = 100%</code> · <code>CG-EGA Benign = 100%</code>) and <code>116g carbs + 63g fat</code> (<code>RMSE = 30.2</code> · <code>Clarke A = 86%</code> · <code>Benign = 90%</code>) shown alongside harder stress-test windows (full 72h continuous CGM average: <code>RMSE = 34.4 mg/dL</code>).</sub>

</div>

> [!NOTE]
> **Validation Scope (`n = 1`):** BetaDaemon is currently calibrated and validated on a single male Type 1 Diabetes user (`n = 1`). Menstrual-cycle insulin-sensitivity modulation is not yet implemented or validated; it is planned as a future per-user learned phase prior.

---

## Quick Start

### Option 1 — Instant Anonymized Demo (`make demo`)
Starts the API server (`:8080`) using a seeded synthetic 48-hour fingerstick + meal database in `/tmp` (zero personal data required):
```bash
make demo
```
In a second terminal, launch the React/Vite Command Center:
```bash
make ui
```

### Option 2 — Full Stack via Docker Compose
Builds and runs `core` (`:8080`, REST API + bundled SPA) and `ml` (`:8000`, PyTorch Residual LSTM) sharing a persistent `/data` volume:
```bash
docker compose up --build
```

### Option 3 — Local SQLite Development & Tests
```bash
make backend             # Starts Go backend on :8080 using data/betadaemon.db
make ui                  # Starts Vite dev server
make test                # Runs go vet + curated Go core suite (excludes legacy UVA/Padova drift)
make test-all            # Runs test-core, test-collector, test-ui (Vitest + ESLint + build) & test-ml
make stimulant-benchmark # Reproduces JDST stimulant benchmark JSON & CSV artifacts
make build               # Builds Go binary and production Vite bundle
```

---

<details>
<summary><strong>Deep Dive: Repository Map, Calibration Audit & Paper Reproduction Commands</strong></summary>

### Repository Layout
```text
betadaemon/
├── services/
│   ├── core/
│   │   ├── model/stubbington/  # 47-state organ-modular ODE engine + counter-regulation
│   │   ├── filter/             # 15-member EnSRF, NIS inflation, calibration diagnostics & CRPS
│   │   ├── mpc/                # Stochastic CVaR-MPC, Kovatchev BGRI, meal-delay perturbation
│   │   ├── optimizer/          # Multi-stratum Bayesian MAP CMA-ES & Laplace diagnostics
│   │   ├── solver/             # High-speed RK4 integrator & scratch buffers
│   │   ├── foodlib/            # Food Library, USDA/OFF/VLM scanning, portions & GI scoring
│   │   ├── cmd/benchmark/      # Reproducible benchmark CLI
│   │   ├── fingerstick.go      # Fingerstick-anchored replay & VOI NextCheck scheduler
│   │   └── replay_backtest.go  # Causal read-only calibration & closed-loop meal backtester
│   ├── collector/              # Dexcom Share, Glooko & Google Health (activity/sleep) ingestion
│   └── ml/                     # 13-feature PyTorch Residual LSTM & LODO offline_eval.py
├── pkg/dbschema/               # Shared Go SQLite DB path & versioned telemetry migrations
├── ui/                         # React + TypeScript + Vite Command Center dashboard
├── deploy/docker/              # Production Dockerfiles (core, collector, ui, ml) & nginx config
├── docs/                       # Historical safety audits, feature designs & UI assets
└── papers/                     # LaTeX ODE inventory, JDST manuscript & 300-DPI figure scripts
```

### Running the Read-Only Historical Calibration & Meal Replay Audit
Inspects historical CGM calibration, sparse fingerstick `NIS` / `[p10, p90]` coverage, and counterfactual meal dosing strictly read-only (`?mode=ro`) against `data/betadaemon.db`:
```bash
cd services/core
RUN_LIVE_DB_AUDIT=1 go test -v -count=1 -run TestAuditHistoricalEnKFCalibrationAndMealReplay .
```

### Reproducing Paper Figures & Multi-Stratum 6D Benchmarks (`papers/`)
```bash
cd services/core
go run ./cmd/benchmark -stimulant-eval -export-json ../../papers/stimulant_pk_benchmark.json -export-csv ../../papers/stimulant_pk_evening_metrics.csv
cd ../..
python3 papers/generate_stimulant_figures.py
```

To run the multi-stratum 6D biphasic stimulant withdrawal + leak-free LODO Residual LSTM benchmark without overwriting frozen JDST submission artifacts in `papers/`, export to `/tmp/`:
```bash
cd services/core
go run ./cmd/benchmark -stimulant-eval -biphasic-withdrawal -nhgu-inhib 0.0 \
  -calib-dates "2026-05-22,2026-05-23,2026-05-24,2026-05-25,2026-05-26,2026-06-10" \
  -lstm-mode lodo -python-bin python3 -db ../../data/betadaemon.db \
  -export-json /tmp/stimulant_biphasic_lodo.json
```

</details>

---

## Research & Documentation

<table>
<tr>
<td width="50%" align="center">
<img src="papers/fig1_stimulant_pk_pd.png" alt="Biphasic Stimulant PK-PD Identification" />
<br />
<sub><b>Biphasic Stimulant PK-PD:</b> Receptor tolerance &amp; daytime EGP amplification vs. evening withdrawal (<code>papers/fig1_stimulant_pk_pd.png</code>).</sub>
</td>
<td width="50%" align="center">
<img src="papers/fig3_evening_trajectories.png" alt="Evening Glycemic Trajectory Predictions" />
<br />
<sub><b>Evening Trajectory Validation:</b> Model vs. held-out evening CGM trajectories (<code>papers/fig3_evening_trajectories.png</code>).</sub>
</td>
</tr>
</table>

| Document | Focus |
| :--- | :--- |
| [ARCHITECTURE.md](ARCHITECTURE.md) | Service topology, database schema, REST endpoints & Mermaid system graph |
| [MODEL_SPEC.md](MODEL_SPEC.md) | Mathematical specification of the metabolic compartments & control equations |
| [ROADMAP.md](ROADMAP.md) | Completed safety upgrades, audit scorecards & tabled future work |
| [papers/ode_inventory.md](papers/ode_inventory.md) | Full 47-state ODE variable, unit & parameter reference |
| [papers/stimulant_pk_jdst.tex](papers/stimulant_pk_jdst.tex) | JDST manuscript on multi-stratum stimulant PK-PD identification |

---

## License

Licensed under the [GNU Affero General Public License v3.0 (AGPLv3)](LICENSE).
