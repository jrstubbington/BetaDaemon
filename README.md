# BetaDaemon

**BetaDaemon** is an open-source physiological digital twin, state estimator, and Model Predictive Control (MPC) decision-support engine for Type 1 Diabetes (T1D), written in Go and React. It works seamlessly with both continuous glucose monitoring (CGM) feeds and **CGM-free Fingerstick-Anchored Mode**.

> **Medical Disclaimer:** BetaDaemon is a personal research project and educational prototype, **not** an FDA-cleared medical device. Never rely on model estimates alone for insulin dosing decisions; always confirm clinically with a blood glucose meter and consult your endocrinologist.

---

## Core Capabilities

- **46-State Organ-Modular Physiological ODE Engine (`services/core/model/stubbington`):**
  - Multi-stream gastrointestinal model (separate carb, fat/CCK pyloric brake, and 3-stage protein gluconeogenesis streams with enterocyte bioavailability $F = 0.90$).
  - 5-compartment subcutaneous insulin Erlang transit chain with Fiasp niacinamide capillary bypass and lymphatic tail.
  - Dual-pathway liver (glycogenolysis, Rothman reciprocity gluconeogenesis, portal NHGU, and renal excretion).
  - Strict one-way plant/sensor separation so capillary fingersticks read true plasma glucose (`GetPlasmaBG()`).
- **15-Member Square-Root EnKF (`services/core/filter/enkf.go`):**
  - Deterministic Whitaker–Hamill EnSRF with distinct observation operators and noise models for fingerstick BGM ($h_{\mathrm{BGM}}$, plasma) vs. CGM ($h_{\mathrm{CGM}}$, interstitial lag).
  - Assimilates sparse checks into latent metabolic state (`EGPOffset`, residual gut carbs, insulin cascade), exposes 6-hour `[low, high]` uncertainty cones, detects suspected infusion-site occlusions, and supports meter `HI` (`>600 mg/dL`) safety lockouts.
- **4-Parameter Bayesian MAP System Identification (`services/core/optimizer`):**
  - Freezes population constants and identifies only 4 orthogonal personal multipliers (`ISM`, `GER`, `EGP`, `KtrMultiplier`) via seeded CMA-ES with $O(1/N)$ Gaussian priors and walk-forward validation.
- **Safety-Guarded MPC Bolus Optimizer (`services/core/mpc` & `services/core/main.go`):**
  - Throttles bolus recommendations whenever the EnKF 10th-percentile lower bound drops below `70 mg/dL`, and locks out dosing if the last BG reading is `>60 min` stale or meter `HI`.

---

## Quick Start

### 1. Try Immediately with Anonymized Demo Data (`make demo`)
Starts the API server (`:8080`) using a seeded synthetic 48-hour fingerstick + meal database in `/tmp` (no personal data required):
```bash
make demo
```
In a second terminal, start the React/Vite dashboard:
```bash
make ui
```

### 2. Run Against Your Local SQLite Database
```bash
make backend   # Starts Go backend on :8080 (uses data/betadaemon.db)
make ui        # Starts UI dev server (automatically finds Node >= 20)
```

### 3. Build, Test, & Reproducible Paper Benchmarks
```bash
make test                # Runs Go unit tests across model, optimizer, filter, core, mpc
make stimulant-benchmark # Reproduces locked Extension 29 evening benchmark JSON & CSV
make build               # Builds Go binary and production Vite bundle
```

---

## Reproducing Paper Figures & Manuscript (`papers/`)
```bash
cd services/core
go run ./cmd/benchmark -stimulant-eval -export-json ../../papers/stimulant_pk_benchmark.json -export-csv ../../papers/stimulant_pk_evening_metrics.csv
cd ../..
python3 papers/generate_stimulant_figures.py
```
This exports structured benchmark metrics to `papers/stimulant_pk_benchmark.json` and `papers/stimulant_pk_evening_metrics.csv`, and regenerates the 300-DPI PNG and vector SVG figures referenced by [papers/stimulant_pk_jdst.tex](papers/stimulant_pk_jdst.tex).

---

## License

Licensed under the [GNU Affero General Public License v3.0 (AGPLv3)](LICENSE).
