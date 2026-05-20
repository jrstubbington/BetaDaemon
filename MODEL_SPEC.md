# Stubbington-Padova Model Specification

> Technical specification of the Stubbington-Padova metabolic model for insulin decision support in Type 1 Diabetes with Omnipod 5 automated insulin delivery.

## 1. Base Model: UVA/Padova Type 1 Diabetes Simulator

The Stubbington-Padova model extends the UVA/Padova T1DM simulator described in:

> Dalla Man C, Micheletto F, Lv D, Breton M, Kovatchev B, Cobelli C. *"The UVA/PADOVA Type 1 Diabetes Simulator: New Features."* J Diabetes Sci Technol. 2014;8(1):26-34. doi:10.1177/1932296813514502

The model consists of 14 coupled ordinary differential equations (ODEs) representing:

| Subsystem | States | Description |
|-----------|--------|-------------|
| Glucose kinetics | `Gp`, `Gt` | Plasma and tissue glucose mass (mg/kg) |
| Insulin kinetics | `Ip`, `Il` | Plasma and liver insulin (pmol/kg) |
| Gut absorption | `Qsto1`, `Qsto2`, `Qgut` | Stomach (solid + triturated) and intestinal glucose (mg) |
| Subcutaneous insulin | `Isc1`, `Isc2` | Two-compartment subcutaneous insulin depot (pmol/kg) |
| Insulin action | `X` | Delayed insulin signal for peripheral glucose utilization |
| Delayed insulin | `I1` | Delayed insulin signal for hepatic glucose production |
| Incretin effect | `Y` | Delayed glucose signal for endogenous glucose production |
| Rate of appearance | `Rai` | Insulin rate of appearance (integration variable) |

### State Vector

```
State[0]  = Gp   — Plasma glucose (mg/kg)
State[1]  = Gt   — Tissue glucose (mg/kg)
State[2]  = Ip   — Plasma insulin (pmol/kg)
State[3]  = Il   — Liver insulin (pmol/kg)
State[4]  = Qsto1 — Stomach solid phase (mg)
State[5]  = Qsto2 — Stomach triturated phase (mg)
State[6]  = Qgut  — Intestinal glucose (mg)
State[7]  = Isc1  — Subcutaneous insulin depot 1 (pmol/kg)
State[8]  = Isc2  — Subcutaneous insulin depot 2 (pmol/kg)
State[9]  = X     — Insulin action on glucose utilization
State[10] = I1    — Delayed insulin signal (liver)
State[11] = Y     — Incretin / glucose rate signal (liver)
State[12] = Rai   — Rate of insulin appearance
State[13] = (reserved for EGP tracking)
```

---

## 2. Parameter Comparison: Published vs Stubbington-Padova

### Fixed Parameters (Identical in Both Models)

| Symbol | Value | Unit | Description |
|--------|-------|------|-------------|
| K1 | 0.065 | 1/min | Glucose transfer rate (plasma → tissue) |
| K2 | 0.079 | 1/min | Glucose transfer rate (tissue → plasma) |
| VI | 0.05 | L/kg | Insulin distribution volume |
| M1 | 0.190 | 1/min | Hepatic insulin extraction rate |
| M2 | 0.284 | 1/min | Hepatic insulin extraction rate |
| M4 | 0.214 | 1/min | Hepatic insulin extraction rate |
| M5 | 0.0304 | min·kg/pmol | Hepatic insulin extraction parameter |
| M6 | 0.6471 | — | Hepatic extraction fraction |
| HEeq | 0.6 | — | Hepatic extraction at basal |
| Kmax | 0.0558 | 1/min | Max gastric emptying rate |
| Kmin | 0.0080 | 1/min | Min gastric emptying rate |
| Kgri | 0.0558 | 1/min | Gastric grinding rate |
| Kp1 | 2.7 | mg/kg/min | EGP at zero insulin |
| Kp2 | 0.0021 | 1/min | Liver glucose effectiveness |
| Kp3 | 0.009 | mg/kg/min per pmol/L | Hepatic insulin sensitivity |
| Kp4 | 0.0618 | mg/kg/min per pmol/L | Portal insulin effect on EGP |
| Ki | 0.0079 | 1/min | Delayed insulin action rate (liver) |
| Fcns | 1.0 | mg/kg/min | CNS glucose uptake |
| Vm0 | 2.5 | mg/kg/min | Peripheral utilization base |
| Vmx | 0.047 | mg/kg/min per pmol/L | Peripheral utilization (insulin-dependent) |
| Km0 | 225.59 | mg/dL | Michaelis-Menten glucose constant |

### Modified Parameters (Stubbington-Padova Variant)

| Symbol | Published | Stubbington | Unit | Rationale |
|--------|-----------|-------------|------|-----------|
| **VG** | 1.88 | **1.88 × p[9]** | L/kg | Now optimizer-controlled via p[9] (VG Multiplier). Effective range: 1.24–1.88 L/kg. Lower VG amplifies glucose dynamics for sharper CGM-matching peaks/valleys |
| **Kabs** | 0.057 | **0.12** | 1/min | Faster gut absorption — matches observed post-prandial glucose peaks (τ ≈ 8 min vs 18 min) |
| **F** | 0.90 | **1.0** | — | Bioavailability set to 100% base; the optimizer's Carb Bio multiplier fine-tunes downward |
| **P2U** | 0.0331 | **0.0150** | 1/min | Slower insulin action (τ ≈ 67 min vs 30 min) — better captures delayed correction bolus effects |
| **Kd** | 0.0164 | **0.30** | 1/min | Fiasp ultra-rapid insulin: 18× faster subcutaneous degradation |
| **Ka1** | 0.0018 | **0.14** | 1/min | Fiasp: 78× faster slow-phase absorption |
| **Ka2** | 0.0182 | **0.14** | 1/min | Fiasp: matched to Ka1 for symmetric absorption |

### Insulin Kinetics Rationale

The published UVA/Padova model uses parameters calibrated for regular rapid-acting insulin (Lispro/Aspart with ~15 min onset). The Stubbington-Padova variant recalibrates for **Fiasp (insulin aspart with niacinamide)**, which has:
- **~5 min onset** (vs 15 min for standard rapid-acting)
- **2× faster peak** (16-20 min vs 45-60 min)
- Faster subcutaneous clearance

---

## 3. Optimizable Parameters (System Identification)

The SystemID pipeline optimizes 9 multiplicative parameters using Nelder-Mead simplex optimization:

| Index | Name | Symbol | Range | Default | Regularization |
|-------|------|--------|-------|---------|----------------|
| p[0] | Insulin Sensitivity | IS | [0.25, 3.0] | 1.0 | L2: target=1.0, λ=1.0 |
| p[1] | Gastric Emptying Rate | GER | [0.70, 2.5] | 1.0 | L2: target=1.0, λ=1.0 |
| p[2] | Endogenous Glucose Production | EGP | [0.50, 1.5] | 1.0 | L2: target=1.0, λ=0.5 |
| p[3] | Insulin Action Speed | IAS | [0.5, 3.0] | 1.0 | L2: target=1.0, λ=1.0 |
| p[4] | Carb Bioavailability | CB | [0.8, 2.0] | 1.0 | L2: target=1.0, λ=0.5 |
| p[5] | Fasting EGP Decay | FED | [0.0, 0.2] | 0.0 | L2: target=0.0, λ=0.5 |
| p[6] | Fat Delay Multiplier | FD | [0.1, 5.0] | 1.0 | L2: target=1.0, λ=0.5 |
| p[7] | Protein Delay Multiplier | PD | [0.1, 5.0] | 1.0 | L2: target=1.0, λ=0.5 |
| p[8] | Auto-Basal Multiplier | AB | [1.0, 3.0] | 1.5 | L2: target=1.5, λ=0.5 |
| p[9] | VG Multiplier | VGM | [0.66, 1.0] | 0.90 | L2: target=0.90, λ=1.0 |
| p[10] | Glucagon Sensitivity | Kg1 | [0.001, 0.05] | 0.01 | L2: target=0.01, λ=1.0 |
| p[11] | Glucagon Rate Response | Kg2 | [0.0, 0.1] | 0.02 | L2: target=0.02, λ=1.0 |

### Parameter Application

```
Vmx_effective  = Vmx_base × IS
Kabs_effective = Kabs_base × GER
Kp1_effective  = Kp1_base × EGP  (only when EGP > 1.0)
P2U_effective  = P2U_base × IAS
F_effective    = F_base × CB
BasalRate_eff  = BasalRate_programmed × AB
VG_effective   = 1.88 × VGM  (effective range: 1.24–1.88 L/kg)
Kg1_effective  = p[10]  (direct assignment, not multiplicative)
Kg2_effective  = p[11]  (direct assignment, not multiplicative)
```

---

## 4a. Glucagon Counter-Regulatory Response (Stubbington Extension)

### Background

The Dalla Man 2014 model has no glucagon dynamics. When insulin drives BG down, there is no counter-regulatory mechanism to prevent the model from crashing to hypoglycemia. In real T1D physiology, alpha cells (which remain functional) secrete glucagon when BG drops, stimulating hepatic glucose production.

### New State Variable

**State[14]**: `SR_glucagon` — glucagon-driven hepatic glucose stimulation (mg/kg/min)

### New ODE

```
dSR/dt = Kg1 × max(0, BG_threshold - BG)
       + Kg2 × max(0, -dBG/dt)
       - Kg3 × SR
```

Where:
- `Kg1` = static response gain (depth below threshold)
- `Kg2` = rate response gain (BG drop rate)
- `Kg3` = 0.1 (fixed; glucagon clearance, t½ ≈ 7 min)
- `BG_threshold` = 120 mg/dL (fixed)

### Modified EGP Equation

```
EGP = max(EGP_min, Kp1 - Kp2·Gp - Kp3·Id - Kp4·Il + SR_glucagon)
```

Where `EGP_min = 0.5 mg/kg/min` prevents complete liver shutdown even at maximum insulin suppression.

---

## 4. Auto-Basal Multiplier

### Problem

The Omnipod 5 automated insulin delivery system adjusts basal insulin in real-time based on its own proprietary algorithm. These adjustments are:
- **Not available** through the Glooko API
- **Not available** through any public API
- Locked inside Insulet's closed ecosystem

This creates an observability gap: the model sees only the programmed basal rate, but the pump delivers 1.2–1.8× more insulin during auto-mode operation.

### Solution

The Auto-Basal Multiplier `p[8]` (denoted `AB`) scales the programmed basal rate:

```
I_basal_effective = I_basal_programmed × AB
```

Where:
- `I_basal_programmed` = the scheduled basal rate from the Omnipod 5 (available via Glooko `scheduledBasal` series)
- `AB ∈ [1.0, 3.0]` is optimized by the SystemID pipeline
- L2 regularization targets 1.5 (mild auto-mode assumption)

This allows the physics model to correctly account for the "phantom insulin" delivered by auto-mode, without requiring integration with proprietary pump APIs.

---

## 5. Optimization Methodology

### Multi-Start Nelder-Mead

The SystemID pipeline uses a multi-start strategy with 5 initial parameter configurations:

1. **Current champion** (warm start)
2. **Default multipliers** [1.0, 1.0, 1.0, 1.0, 1.0, 0.0, 1.0, 1.0, 1.5]
3. **High-sensitivity** IS=2.0, IAS=1.5
4. **Slow absorption** GER=0.85, IAS=0.8
5. **Low-sensitivity** IS=0.5, GER=1.3

### Objective Function

```
L(p) = Σ_cases [ w_i × RMSE(predicted_i, actual_i) ] + L2_penalty(p)

L2_penalty(p) = Σ_j [ λ_j × (p_j - target_j)² ]
```

Where cases are extracted from historical data:
- **Meal cases**: 2h context + 6h evaluation around meal events (weight = 1.0)
- **Fasting cases**: 2h context + 6h evaluation during fasting (weight = 0.5)

### Champion/Challenger Promotion

```
if challenger_RMSE < champion_RMSE:
    promote challenger → new champion
    save to patient_parameters (is_champion = true)
else:
    save challenger for telemetry only (is_champion = false)
```

---

## 6. Evaluation Methodology

### Cross-Validation

The leaderboard uses 5-window evaluation:
1. **Most recent window** (real-time performance)
2. **4 evenly-spaced historical windows** (stability across conditions)

Each window:
- 2h (24 steps) context for compartment charge-up
- N-hour (configurable, default 6h) open-loop evaluation
- Context EGP offset is reset to zero before evaluation to prevent burn-in bias

### Metrics

| Metric | Formula | Purpose |
|--------|---------|---------|
| MAE | `mean(|predicted - actual|)` | Average absolute error |
| RMSE | `sqrt(mean((predicted - actual)²))` | Error with outlier penalty |
| Correlation | Pearson's r | Trend agreement |
| DTW Distance | Dynamic Time Warping | Phase-shift-invariant shape matching |
| Blended Score | `-DTW_distance` | Primary ranking metric (higher = better) |

### Leaderboard Models

| Model | Type | Tuning | Purpose |
|-------|------|--------|---------|
| Hovorka | Cambridge 10-state | None | Alternative model family |
| Hovorka + LSTM | Cambridge + residual | Learned | Hybrid ML+physics |
| UVA/Padova (Dalla Man 2014) | Published 14-state | None | **Scientific baseline** |
| Stubbington-Padova | Modified 14-state | Champion params | **Primary model** |
| Stubbington-Padova + LSTM | Modified + residual | Champion + learned | Hybrid ML+physics |

---

## 7. Numerical Integration

All ODE systems are integrated using the 4th-order Runge-Kutta (RK4) method:

```
k1 = dt × f(t, y)
k2 = dt × f(t + dt/2, y + k1/2)
k3 = dt × f(t + dt/2, y + k2/2)
k4 = dt × f(t + dt, y + k3)
y_{n+1} = y_n + (k1 + 2·k2 + 2·k3 + k4) / 6
```

Integration parameters:
- **Step size**: `dt = 1.0 min` (sub-stepped 5× per CGM interval)
- **CGM interval**: 5 minutes (12 steps/hour)
- **Prediction horizon**: 360 minutes (6 hours)

---

## 8. References

1. Dalla Man C, et al. "The UVA/PADOVA Type 1 Diabetes Simulator: New Features." *J Diabetes Sci Technol.* 2014;8(1):26-34.
2. Dalla Man C, Rizza RA, Cobelli C. "Meal Simulation Model of the Glucose-Insulin System." *IEEE Trans Biomed Eng.* 2007;54(10):1740-1749.
3. Hovorka R, et al. "Nonlinear model predictive control of glucose concentration in subjects with type 1 diabetes." *Physiol Meas.* 2004;25(4):905-920.
4. Novo Nordisk. "Fiasp® (insulin aspart) Prescribing Information." 2017.
