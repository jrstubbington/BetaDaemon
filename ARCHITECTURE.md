# BetaDaemon Architecture

> A real-time insulin decision support system for Type 1 Diabetes, powered by physiological ODE models and adaptive system identification.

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
        PARAMS["patient_parameters"]
        PREDS["predictions"]
    end

    subgraph Core["Core Service :8080"]
        API["REST API"]
        OPT["MPC Optimizer"]
        SYSID["SystemID Pipeline<br/>(24h cycle)"]
        PRED["Autonomous Predictor<br/>(5 min cycle)"]
        TRAIN["LSTM Trainer<br/>(24h cycle)"]
        subgraph Models["Metabolic Models"]
            HOV["Hovorka"]
            UVA["Stubbington-Padova"]
            BASE["UVA/Padova Baseline<br/>(Dalla Man 2014)"]
        end
        subgraph Optimizer["Optimizer"]
            NM["Nelder-Mead"]
            CHAMP["Champion/Challenger"]
        end
    end

    subgraph ML["ML Service :8000"]
        LSTM["LSTM Residual Model"]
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

    BG --> API
    MEALS --> API
    INSULIN --> API
    BASAL --> API
    PARAMS --> API

    API --> OPT
    OPT --> Models
    Models --> |"RK4 Integration"| OPT
    SYSID --> Optimizer
    Optimizer --> PARAMS
    PRED --> PREDS

    TRAIN --> ML
    ML --> API

    API --> UI
```

## Service Architecture

### Collector Service (`services/collector/`)

Responsible for all external data ingestion. Runs as a standalone HTTP server on `:8081`.

| File | Purpose |
|------|---------|
| `main.go` | HTTP server, ingest endpoints, DB initialization |
| `dexcom.go` | Dexcom Share API client — authenticates and polls CGM readings every 5 min |
| `glooko.go` | Glooko API client — fetches `deliveredBolus` and `scheduledBasal` from Omnipod 5 via Glooko dashboard |
| `glooko_polling.go` | Background goroutine for Glooko polling loop |
| `db.go` | Database schema and initialization |

**Data flow:**
1. **Dexcom**: `Authenticate()` → `FetchLatestBG()` → `INSERT INTO bg_readings`
2. **Glooko**: `Authenticate()` → `FetchInsulinData()` → `INSERT INTO insulin_doses` + `INSERT INTO basal_rates`

> **Note on Omnipod 5 data**: Glooko only exposes `scheduledBasal` (the programmed rate) and `deliveredBolus` (manual boluses). Auto-mode corrections, adaptive basal adjustments, and micro-boluses are NOT available through the Glooko API — Insulet keeps this data in their closed ecosystem. The `AutoBasalMultiplier` parameter in the physics model compensates for this observability gap.

---

### Core Service (`services/core/`)

The computational engine. Runs on `:8080`.

| File | Purpose |
|------|---------|
| `main.go` | HTTP server, API routes, MPC optimization orchestrator, autonomous prediction loop |
| `evaluation.go` | Model leaderboard — 5-window cross-validation comparing Hovorka, baseline UVA/Padova, and Stubbington-Padova |
| `history.go` | Database queries, champion parameter persistence, schema migrations |
| `trainer.go` | Autonomous LSTM training — generates physics residual samples for ML service |
| `dtw.go` | Dynamic Time Warping for phase-shifted model comparison |

#### Model Packages

| Package | Purpose |
|---------|---------|
| `model/uva_padova.go` | 14-state ODE system — Stubbington-Padova variant and Dalla Man 2014 baseline |
| `model/hovorka.go` | 10-state ODE system — Cambridge Hovorka model |
| `solver/rk4.go` | 4th-order Runge-Kutta integrator |
| `mpc/optimizer.go` | Model Predictive Control — grid search over 6-hour insulin horizon |
| `mpc/predictor.go` | Forward trajectory simulation for a given bolus plan |

#### Optimizer Packages

| Package | Purpose |
|---------|---------|
| `optimizer/system_id.go` | Case study extraction, objective function, parameter bounds & regularization |
| `optimizer/champion.go` | Multi-start Nelder-Mead pipeline, champion/challenger promotion logic |
| `optimizer/nelder_mead.go` | Nelder-Mead simplex optimizer implementation |
| `optimizer/dtw.go` | DTW variant used in objective function for shape-aware optimization |

---

### ML Service (`services/ml/`)

Python LSTM service for learning systematic physics-model residuals.

- Receives training samples: `{context_history, target_residuals}`
- Returns residual corrections applied additively to physics predictions
- Trained every 24 hours on 28-day rolling history

---

### UI (`ui/`)

Vite + React + TypeScript dashboard.

- Real-time glucose prediction curve with historical overlay
- MPC bolus recommendation engine
- Model leaderboard with 5-model comparison
- Food database with macronutrient tracking
- Physiological parameter display

---

## Data Pipeline

```mermaid
sequenceDiagram
    participant D as Dexcom Share
    participant G as Glooko
    participant C as Collector
    participant DB as SQLite
    participant S as Core Service
    participant U as UI

    loop Every 5 minutes
        D->>C: Latest CGM reading
        C->>DB: INSERT bg_readings
        G->>C: deliveredBolus + scheduledBasal
        C->>DB: INSERT insulin_doses + basal_rates
    end

    loop Every 5 minutes
        S->>DB: Fetch 8h history
        S->>S: Run physics model (context → eval → predict)
        S->>DB: Save prediction trajectory
    end

    U->>S: GET /api/optimize (with meal data)
    S->>DB: Fetch history + champion params
    S->>S: Charge compartments → MPC grid search
    S->>U: BolusPlan + BG curve + confidence metrics

    loop Every 24 hours
        S->>DB: Fetch 28-day history
        S->>S: SystemID: multi-start Nelder-Mead
        S->>DB: Save champion/challenger params
    end
```

## Key Design Decisions

### Physics over Assimilation
The system prioritizes **learning the correct physics** over data assimilation (nudging the model to match reality). During evaluation and prediction, the model runs in pure open-loop mode — no BG corrections are applied. This forces the optimizer to find parameters that produce accurate predictions from first principles.

### Phantom Insulin (Auto-Basal Multiplier)
The Omnipod 5 pump delivers insulin adjustments that are invisible to external APIs. Rather than forcing integration with proprietary pump APIs, the system learns a multiplicative scaling factor `p_autobasal ∈ [1.0, 3.0]` that represents the ratio of actual-to-programmed insulin delivery. This is physiologically motivated: the pump's auto-mode typically delivers 1.2–1.8× the programmed basal rate.

### Champion/Challenger Pattern
New parameter estimates never immediately replace the current model. The SystemID pipeline evaluates both the existing champion and the new challenger on the same held-out data. Promotion only occurs when the challenger demonstrates strictly lower RMSE, preventing regression.
