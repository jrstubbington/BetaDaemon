# BetaDaemon Architecture

> A real-time insulin decision support system, digital twin, and state-estimation platform for Type 1 Diabetes, powered by a 47-state organ-modular ODE model, a 15-member Square-Root EnKF, multi-stratum Bayesian MAP CMA-ES system identification, and a 13-feature causal residual LSTM.

## System Overview

```mermaid
graph TB
    subgraph External["External Data Sources"]
        DEX["Dexcom Share API"]
        GLK["Glooko API"]
    end

    subgraph Collector["Collector Service :8081"]
        DPOLL["Dexcom Poller<br/>(5 min interval)"]
        GPOLL["Glooko Poller<br/>(5 min interval)"]
        INGEST["Ingest Endpoints"]
    end

    subgraph DB["SQLite Database"]
        BG["bg_readings"]
        MEALS["meals"]
        INSULIN["insulin_doses"]
        BASAL["basal_rates"]
        MEDS["medication_doses<br/>site/sensor_changes"]
        PARAMS["patient_parameters<br/>patient_profile"]
        PREDS["predictions"]
    end

    subgraph Core["Core Service :8080"]
        API["REST API"]
        OPT["Safety-Guarded MPC Optimizer"]
        ENKF["15-Member Square-Root EnKF<br/>(BGM & CGM Operators)"]
        SYSID["SystemID Pipeline<br/>(24h cycle)"]
        PRED["Autonomous Predictor<br/>(5 min cycle)"]
        TRAIN["LSTM Trainer<br/>(24h cycle)"]
        subgraph Models["Metabolic Models"]
            STUB["47-State StubbingtonModel<br/>(Biphasic Stimulant PK)"]
            BASE["Dalla Man 2014 Baseline"]
            HOV["Hovorka (10-state)"]
        end
        subgraph Optimizer["Optimizer"]
            MAP["4D/5D/6D MAP CMA-ES<br/>+ Laplace Identifiability"]
            CHAMP["Champion/Challenger"]
        end
    end

    subgraph ML["ML Service :8000"]
        LSTM["13-Feature Residual LSTM<br/>(PyTorch HTTP + NumPy offline eval)"]
    end

    subgraph UI["React UI :5173"]
        DASH["Dashboard"]
        LB["Leaderboard"]
        FOOD["Food Database"]
    end

    DEX --> DPOLL
    GLK --> GPOLL
    DPOLL --> BG
    GPOLL --> INSULIN
    GPOLL --> BASAL
    INGEST --> BG
    INGEST --> MEALS
    INGEST --> INSULIN
    INGEST --> MEDS

    BG --> API
    MEALS --> API
    INSULIN --> API
    BASAL --> API
    MEDS --> API
    PARAMS --> API

    API --> ENKF
    ENKF --> OPT
    OPT --> Models
    Models --> |"RK4 Integration (dt=1m)"| OPT
    SYSID --> Optimizer
    Optimizer --> PARAMS
    PRED --> PREDS

    TRAIN --> ML
    ML --> API

    API --> UI
```

---

## Service Architecture

### Collector Service (`services/collector/`)

Responsible for external data ingestion and manual logging. Runs as a standalone HTTP server on `:8081`.

| File | Purpose |
|------|---------|
| `main.go` | HTTP server, ingest endpoints, DB initialization |
| `dexcom.go` | Dexcom Share API client — polls CGM readings every 5 min |
| `glooko.go` | Glooko API client — fetches `deliveredBolus` and `scheduledBasal` from Omnipod 5 via Glooko |
| `glooko_polling.go` | Background goroutine for Glooko polling loop |
| `db.go` | Database schema and migrations (`bg_readings`, `meals`, `insulin_doses`, `basal_rates`, `medication_doses`, etc.) |

---

### Core Service (`services/core/`)

Computational engine, REST API (`:8080`), state estimator, and reproducible offline benchmark CLI.

| File / Directory | Purpose |
|------------------|---------|
| `main.go` | HTTP server, API routes, EnKF/open-loop prediction orchestration, causal `lstmHistory` residual builder |
| `evaluation.go` | Multi-window model leaderboard (`Dalla Man 2014`, `Hovorka`, `StubbingtonModel`, `+ Residual LSTM`) |
| `history.go` | SQLite queries, 48-hour stimulant dosing injection, champion persistence, schema migrations |
| `trainer.go` | Autonomous 24h residual sample generator using 47-state `StubbingtonModel` + `PreseedStimulantPKState` + true lookback ODE residuals |
| `fingerstick.go` | CGM-free fingerstick-anchored replay, meter `HI` handling, and EnKF uncertainty summaries |
| `clarke.go`, `cg_ega.go`, `dtw.go` | Clarke Error Grid, CG-EGA, and Dynamic Time Warping clinical metrics |

#### Model & Estimation Packages

| Package | Purpose |
|---------|---------|
| `model/stubbington/` | 47-state organ-modular ODE system (`states.go`, `core.go`, `gut.go`, `insulin.go`, `disposal.go`, `liver.go`, `endocrine.go`, `sensor.go`, `modifiers.go`) |
| `model/` | Legacy 14-state `Dalla Man 2014` baseline (`uva_padova.go`) and 10-state `Hovorka` model (`hovorka.go`) |
| `filter/enkf.go` | 15-member deterministic Whitaker–Hamill Square-Root EnKF (`EnSRF`) with separate `h_BGM` (plasma) and `h_CGM` (interstitial) operators |
| `solver/` | 4th-order Runge-Kutta integrator (`dt = 1.0 min`, 5 sub-steps per 5-min step) and `MetabolicModel` interface |
| `mpc/optimizer.go`, `mpc/predictor.go` | Forward simulation (`TimeStep` with stimulant features `SympSigma`, `SympTolerance`, `HoursSinceDose`) & `p10 < 70 mg/dL` safety-guarded bolus optimizer |

#### Optimizer & Benchmark Packages

| Package / File | Purpose |
|----------------|---------|
| `optimizer/map_system_id.go` | 4D (`ISM`, `GER`, `EGP`, `KtrMultiplier`), 5D (`+ GSymp`), and 6D (`+ GWithdraw`) MAP CMA-ES across arbitrary non-contiguous date spans (`OptimizeMAP4DSpans` / `5DSpans` / `6DSpans`), prior-sigma coordinate normalization, and Gauss-Newton Fisher/Laplace identifiability (`ComputeMAPIdentifiability`) |
| `optimizer/map_dalla_man.go` | Span-aware 4D MAP calibration baseline for `Dalla Man 2014` |
| `optimizer/cma_es.go`, `system_id.go`, `champion.go` | Seeded CMA-ES solver, case-study extraction, and Champion/Challenger promotion logic |
| `cmd/benchmark/main.go`, `stimulant_eval.go` | Offline era benchmarks (`-stimulant-eval`, `-calib-dates`, `-joint-gsymp`, `-biphasic-withdrawal`, `-nhgu-inhib`, `-lstm-mode`, `-lstm-dataset-out`, `-lstm-preds-in`) |

---

### ML Service (`services/ml/`)

Python residual LSTM service predicting systematic 6-hour ODE residuals (`72` steps) from a causal 2-hour (`24` step) lookback window (`13` features/step).

| File | Purpose |
|------|---------|
| `features.py` | Canonical `INPUT_DIM = 13`, `OUTPUT_DIM = 72`, `TARGET_SCALE = 50.0` feature encoder |
| `model/lstm.py` | 2-layer PyTorch `ResidualLSTM` with dropout and linear 72-step head |
| `main.py` | Standard-HTTP PyTorch inference/training server on `:8000` (`/health`, `/predict`, `/train`) |
| `trainer.py` | Masked/slope-weighted residual training loop with Challenger validation election |
| `offline_eval.py` | Strictly leak-free `--mode lodo` (21-fold leave-one-day-out CV) and `--mode locked` trainer/evaluator with PyTorch + verified exact-BPTT pure-NumPy (`NumpyResidualLSTM`) fallback and `--self-test` finite-difference check |

---

### UI (`ui/`)

Vite + React + TypeScript dashboard on `:5173`:
- Real-time glucose prediction curve + EnKF `[p10, p90]` uncertainty cone
- Safety-guarded MPC bolus recommendation engine
- Model leaderboard, physiological parameter display, and food/medication logging

---

## Key Design Decisions

### Strict Plant/Sensor Separation & EnKF Observation Operators
Plasma glucose (`GetPlasmaBG()`) and interstitial CGM lag (`StateGcgm`) are decoupled so capillary fingerstick readings update the physical plant without attributing sensor lag error to hepatic or peripheral flux. In `filter/enkf.go`, `h_BGM` observes plasma glucose while `h_CGM` observes the lagged sensor state.

### Multi-Stratum MAP CMA-ES & Biphasic Stimulant Withdrawal
Single-regime calibration conflates baseline `EGP` with daytime sympathetic tone (`G_symp`). `OptimizeMAP5DSpans` / `OptimizeMAP6DSpans` calibrate jointly across non-contiguous stimulant and non-stimulant days in prior-sigma normalized coordinates alongside `StateSympTolerance` (`state[46]`), breaking collinearity while modeling biphasic daytime glycogenolytic boost and evening withdrawal.

### Leak-Free Offline Residual Evaluation
Evaluation in `cmd/benchmark/stimulant_eval.go` + `services/ml/offline_eval.py` never touches production `model.pt` weights: each LODO fold or locked calibration block trains a fresh 13-feature `ResidualLSTM` from scratch with day-grouped validation early stopping, isolating genuine out-of-sample ML signal from in-sample memorization.

### Phantom Insulin (Auto-Basal Multiplier) & Champion/Challenger
Omnipod 5 closed-loop micro-boluses are unobserved via Glooko; `AutoBasalMultiplier` scales programmed basal rates when enabled in live/baseline modes, and Champion/Challenger gates ensure parameter updates never regress held-out RMSE.
