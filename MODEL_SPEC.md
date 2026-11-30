# Stubbington-Padova Model Specification

> Technical specification of the **47-state organ-modular Stubbington-Padova metabolic model**, 15-member Square-Root EnKF, multi-stratum MAP CMA-ES calibration, and 13-feature causal residual LSTM in BetaDaemon.

---

## 1. Lineage & Organ-Modular Architecture

BetaDaemon extends the published UVA/Padova T1DM simulator:

> Dalla Man C, Micheletto F, Lv D, Breton M, Kovatchev B, Cobelli C. *"The UVA/PADOVA Type 1 Diabetes Simulator: New Features."* J Diabetes Sci Technol. 2014;8(1):26-34. doi:10.1177/1932296813514502

Rather than bolting patches onto a monolithic 14-state ODE vector, `services/core/model/stubbington/` decomposes metabolism into six coupled physiological subsystems totaling **`NumStates = 47` coupled ODE states** (`State[0]`..`State[46]`):
- **Glucose Core (`core.go`)**: 2-compartment plasma/tissue glucose (`Gp`, `Gt`)
- **Insulin (`insulin.go`)**: 5-compartment Fiasp SC Erlang chain + niacinamide capillary bypass + slow lymphatic pool + liver/plasma insulin (`Ip`, `Il`, `I1`, `Id`)
- **Gut (`gut.go`)**: 3-compartment solid/antrum/lipid-bound carb digestion, intestinal pool, portal glucose transit (`GPortal`), fat/CCK pyloric brake, and 3-stage protein gluconeogenesis
- **Disposal (`disposal.go`)**: 2-step receptor $\to$ GLUT4 insulin signaling cascade (`XReceptor`, `X`), slow glycogen-synthase tail (`Xs`), adaptive zero-point (`IpbAdapt`), fasting receptor upregulation (`Rup`), exercise `AMPK`, Randle-cycle `PlasmaFFA`, and tissue-specific uptake
- **Liver (`liver.go`)**: Dual-pathway glycogenolysis (`StateGlycogen` depletable store) + reciprocal Rothman gluconeogenesis, portal NHGU with `Sigma` repletion persistence, and renal glucose excretion
- **Endocrine & Sensor (`endocrine.go`, `sensor.go`)**: Blunted T1D glucagon (`SRGlucagon`), epinephrine (`EpiEffect`), DKA cortisol (`Cortisol`), dual-pulse XR/IR stimulant PK with biphasic evening withdrawal tolerance (`StateSympTolerance`), and first-order interstitial CGM sensor lag (`Gcgm`)

---

## 2. Complete 47-State ODE Vector (`services/core/model/stubbington/states.go`)

```text
─── Core Glucose Pools ──────────────────────────────────────────────────────
State[0]  = Gp                 Plasma glucose mass (mg/kg)
State[1]  = Gt                 Tissue glucose mass (mg/kg)

─── Insulin Subsystem ───────────────────────────────────────────────────────
State[2]  = Ip                 Plasma insulin (pmol/kg)
State[3]  = Il                 Hepatic insulin (pmol/kg)
State[4]  = T1                 SC transit compartment 1 — injection site (pmol)
State[5]  = T2                 SC transit compartment 2 (pmol)
State[6]  = T3                 SC transit compartment 3 (pmol)
State[7]  = T4                 SC transit compartment 4 (pmol)
State[8]  = T5                 SC transit compartment 5 — exits to plasma (pmol)
State[9]  = TLymph             Slow lymphatic drainage pool (pmol)
State[10] = Nia                Niacinamide (vasodilator) SC concentration (pmol)
State[11] = I1                 Delayed hepatic insulin signal 1 (pmol/L)
State[12] = Id                 Delayed hepatic insulin signal 2 (pmol/L)

─── Gut Subsystem (Multi-Stream Digestion) ──────────────────────────────────
State[13] = Qsto1Carb          Upper-stomach solid carbohydrate (mg)
State[14] = Qsto2Carb          Liquid carbohydrate awaiting pyloric emptying (mg)
State[15] = QgutCarb           Intestinal carbohydrate absorption pool (mg)
State[16] = GPortal            Portal vein glucose mass (mg)
State[17] = QstoFat            Stomach fat (mg)
State[18] = QgutFat            Duodenal fat — drives CCK brake signal (mg)
State[19] = QstoProt           Stomach protein (mg)
State[20] = QgutProt           Intestinal amino acid pool (mg)
State[21] = PHepatic           Hepatic GNG amino-acid processing pool (mg)
State[22] = PGlucose           Gluconeogenic glucose release pool (mg)

─── Disposal Subsystem ──────────────────────────────────────────────────────
State[23] = X                  GLUT4 translocation effector (pmol/L above basal)
State[24] = Xs                 Slow insulin action — glycogen synthase (pmol/L above basal)
State[25] = Rup                Fasting receptor up-regulation multiplier (dimensionless)
State[26] = XReceptor          Upstream insulin receptor/Akt activation (pmol/L above basal)

─── Liver Subsystem ─────────────────────────────────────────────────────────
State[27] = Glycogen           Depletable hepatic glycogen store (mg/kg)

─── Endocrine & Sensor Subsystems ───────────────────────────────────────────
State[28] = SRGlucagon         Glucagon-driven hepatic stimulation (mg/kg/min)
State[29] = EpiEffect          Epinephrine effect compartment (dimensionless, 0–1)
State[30] = Gcgm               Interstitial CGM sensor glucose (mg/dL)

─── TEF & Sympathetic PK ────────────────────────────────────────────────────
State[31] = TEFGut             Thermic energy in gut (kcal)
State[32] = TEFActive          Thermic energy actively metabolized (kcal)
State[33] = SympPlasma         Stimulant plasma concentration (mg)

─── Adaptive Metabolic & Motility States ────────────────────────────────────
State[34] = IpbAdapt           Adaptive insulin-cascade zero-point (pmol/L)
State[35] = PyloricBrake       Inertial pyloric sphincter brake (0=open, 1=closed)
State[36] = Ghrelin            Fasting motility accelerator (dimensionless, 0–1)
State[37] = Sigma              Glycogen repletion signal (NHGU post-meal persistence)
State[38] = AMPK               Exercise AMPK flux (sustains post-exercise sensitivity)
State[39] = PlasmaFFA          Plasma free fatty acids (Randle-cycle modulation)

─── RK4-Safe Stimulant Absorption & Biphasic Gut / Stress ODEs ──────────────
State[40] = SympXRTimer        Extended-release secondary pulse delay timer (min)
State[41] = SympGutXR          XR delayed-release gut absorption depot (mg)
State[42] = SympGutIR          Immediate-release gut absorption depot (mg)
State[43] = Qsto1_Antrum       Lower-stomach carbohydrate grinding zone (mg)
State[44] = Qsto_LipidBound    Lipid-trapped carbohydrate awaiting emulsification (mg)
State[45] = Cortisol           DKA starvation cortisol effect (dimensionless)
State[46] = SympTolerance      Slow sympathetic receptor desensitization/withdrawal state
```

---

## 3. Core Physiological Equations

### Multi-Stream Gut & Lipid-Bound Emptying (`gut.go`)
Meals inject macro-specific pools (`Carbs`, `Fat`, `Protein`) scaled by carb glycemic index and total gastric mass modulation. `Qsto_LipidBound` delays fat-entrapped carbohydrates before release into intestinal `QgutCarb`, while duodenal fat (`QgutFat`) drives `PyloricBrake`. Protein traverses a 3-stage transit chain (`QstoProt -> QgutProt -> PHepatic -> PGlucose`) entering systemic circulation as `RaProtein`, bypassing portal first-pass extraction.

### 2-Step Insulin Cascade & Fiasp Absorption (`insulin.go`, `disposal.go`)
- SC insulin enters a 5-stage Erlang chain (`BaseKtr = 0.073`, `FiaspKtr = 0.16`, `Kn = 0.01`, `KLymph = 0.012`, `Kdeg = 0.003`), optionally accelerated by co-formulated niacinamide (`StateNia`), with 35% slow action routed to `StateXs` (`P2U_slow = 0.010`, `tau ≈ 100 min`).
- Plasma insulin above the slow adaptive zero-point `IpbAdapt` (`I - IpbAdapt`) drives two-step convolution `I -> XReceptor -> X`, mitigating rapid-bolus degeneracy and separating disposal speed (`KtrMultiplier`) from insulin sensitivity (`ISM`).
- `SG = 0.0` avoids double-counting NIMGU already accounted for by CNS uptake (`Fcns`), basal GLUT1 muscle/adipose uptake, and hepatic glucose effectiveness (`kp2T1D = 0.0007 min⁻¹`).

### Dual-Pathway Liver & Glycogen Dynamics (`liver.go`)
Hepatic glucose balance tracks a finite depletable `Glycogen` store (`dGlycogen/dt = nhguRate - EGP_glycogenolysis`, clamped within `[0, GlycogenMax]`):

1. **Glycogenolysis:**
   ```text
   EGP_glycogenolysis = VmaxGlycogenolysis
                      * (Glycogen / (Glycogen + KmGlycogen))
                      * glucagonGlycFactor
                      * (1 / (1 + KGlycInsulin * max(0, Id - Ipb)))
                      * SympEGPBoost
                      * gutEGPBrake
   ```
2. **Reciprocal Gluconeogenesis (Rothman 1991):** Slow transcriptional suppression by `Xs` (`1 / (1 + KGNGInsulin * max(0, Xs))`), glucagon activation, and reciprocal upregulation when `Glycogen` drops below `GlycogenFasting`.
3. **NHGU & Repletion Persistence (`StateSigma`):** Portal glucose concentration (`GPortal / BW`) plus persistent repletion signal `2 * sigma` drives glucokinase uptake gated by remaining capacity `(1 - Glycogen / GlycogenMax)`:
   ```text
   if SympNHGUInhib > 0 && SympTone > 0:
       nhguRate = nhguRate / (1.0 + SympNHGUInhib * SympTone)
   ```
   Locked ablation (`cmd/benchmark -biphasic-withdrawal -nhgu-inhib`) established **`SympNHGUInhib = 0.0`** as optimal.

### Stimulant PK & 47th-State Biphasic Sympathetic Withdrawal (`endocrine.go`)
Each Adderall dose (`DoseMg`) splits 50/50 when `IsXR = true` into `StateSympGutIR` and delayed `StateSympGutXR` (`StateSympXRTimer = 240 min`), absorbing at `SympKa = 0.01167 min⁻¹` into `StateSympPlasma` and clearing at `SympKe = 0.00105 min⁻¹` (`t½ ≈ 11 h`). Normalized daytime sympathetic tone $\sigma(t)$ and slow receptor desensitization $T_{\text{symp}}(t)$ (`StateSympTolerance`, `SympTolTau = 240 min`) produce biphasic daytime boost + evening withdrawal:

```text
sigma(t)            = clamp(StateSympPlasma / (0.5 * SympDoseRef), 0.0, 1.5)
d(SympTolerance)/dt = (sigma(t) - SympTolerance) / 240.0
M_symp(t)           = clamp(1.0 + SympGain * sigma(t) - SympWithdrawGain * SympTolerance, 0.35, 2.00)
```

`SympEGPBoost = M_symp(t)` multiplies `EGP_glycogenolysis`: daytime elevation of $\sigma(t) > T_{\text{symp}}(t)$ modestly raises hepatic glycogenolysis during peak PK, whereas in the evening (18:00–24:00) $\sigma(t)$ decays faster than slow tolerance $T_{\text{symp}}(t)$, permitting $M_{\text{symp}}(t) < 1.0$.

### Strict Plant / Sensor Separation (`sensor.go`, `core.go`)
- `GetPlasmaBG()` returns true plasma concentration `Gp / VG` (used for capillary fingerstick BGM).
- `GetBG()` returns interstitial CGM reading `StateGcgm` (`TauCGM = 15.0 min`).

---

## 4. Parameter Vector & Multi-Stratum MAP CMA-ES Identification

### 20-Element Tuning Vector (`DefaultStubbingtonParams()`)
```text
p[0]  ISM (=1.0)     p[1]  GER (=1.0)     p[2]  EGP (=1.0)     p[3]  IAS (=1.0)
p[4]  CarbBio (=1.0) p[5]  FastingEGP(=0) p[6]  FatDelay (=1)  p[7]  ProtDelay (=1)
p[8]  AutoBasal(=1.5)p[9]  VGM (=1.0)     p[10] Kg1 (=0.01)    p[11] Kg2 (=0.02)
p[12] Kg4 (=0.0)     p[13] TauCGM (=1.0)  p[14] GSymp (=0.15)  p[15] Km0 (=1.0)
p[16] KtrMult (=1.0) p[17] RenalThr (=1)  p[18] GWithdraw(=0)  p[19] SympNHGUInhib(=0)
```

### Active MAP Subspaces (`optimizer/map_system_id.go`)
Population nuisance constants are frozen while CMA-ES optimizes compact orthogonal personal multipliers in **prior-sigma normalized coordinates** ($u_j = (\theta_j - \mu_j)/\sigma_j$) over arbitrary non-contiguous date spans (`OptimizeMAP4DSpans`, `OptimizeMAP5DSpans`, `OptimizeMAP6DSpans`), minimizing SSE-weighted prediction error plus Gaussian MAP priors:

| Mode | Active Params (`Index`) | Prior ($\mu$) | Prior $\sigma$ | Bounds | Purpose |
|------|-------------------------|---------------|----------------|--------|---------|
| **4D Baseline** | `ISM (p[0])`, `GER (p[1])`, `EGP (p[2])`, `KtrMultiplier (p[16])` | `[1.0, 1.0, 1.0, 1.0]` | `[0.40, 0.30, 0.25, 0.25]` | `[0.35–3.00]`, `[0.50–2.00]`, `[0.50–1.80]`, `[0.50–1.80]` | Core personal metabolic ID |
| **5D Joint** | Above + `GSymp (p[14])` | `0.15` | `0.12` | `[0.00, 0.50]` | Multi-stratum daytime PK coupling |
| **6D Biphasic** | 4D + `GSymp (p[14])` + `GWithdraw (p[18])` | `0.15`, `0.20` | `0.15`, `0.20` | `[0.00, 0.60]`, `[0.00, 0.80]` | Joint daytime boost + evening withdrawal |

Gauss-Newton Fisher/Laplace diagnostics (`ComputeMAPIdentifiability`) report marginal posterior standard deviations $\pm\sigma_{\text{post}}$, parameter correlation matrices (`corr(EGP, G_symp)`), condition number, and minimum Hessian eigenvalue via central finite-difference Jacobians.

---

## 5. State Estimation (15-Member Square-Root EnKF) & Residual LSTM

### Square-Root EnKF (`services/core/filter/enkf.go`)
A 15-member deterministic Whitaker–Hamill EnSRF stratified across `ISMScale`, `EGPScale`, `CarbScale`, `InitEGPOffset`, and `InitBGOffset`:
- Uses distinct observation models `h_BGM` (plasma BG) vs. `h_CGM` (interstitial BG).
- Exposes `[mean, p10, p90]` uncertainty cones; MPC bolus optimization throttles recommendations whenever ensemble `p10 < 70 mg/dL`.

### 13-Feature Causal Residual LSTM (`services/ml/features.py`)
Predicts 6-hour open-loop StubbingtonModel residuals (`OUTPUT_DIM = 72`, `TARGET_SCALE = 50.0`) from a 24-step (2-hour) lookback sequence:

| Feature | Scaling / Clamping | Notes |
|---------|--------------------|-------|
| `bg_error` | `clamp(obs - ode_pred, -250, 250) / 50.0` | True causal lookback ODE residual (`0` when unobserved) |
| `carbs_g`, `fat_g`, `protein_g`, `sugars_g`, `fiber_g` | `/50`, `/20`, `/25`, `/25`, `/10` | Per-5-min macronutrient inputs |
| `active_insulin` | `/5.0` | Bolus insulin delivered |
| `time_sin`, `time_cos` | unit circle (`24h`) | Circadian clock encoding |
| `time_since_meal` | `clamp(tsm, 0, 720) / 360.0` | Prandial phase |
| `symp_sigma` | unscaled `[0.0, 1.5]` | Normalized stimulant sympathetic tone $\sigma(t)$ |
| `symp_tolerance` | unscaled | Slow tolerance state `StateSympTolerance` |
| `hours_since_dose` | `clamp(hours, 0, 48, default=48) / 24.0` | Causal elapsed hours since last stimulant dose |

Online training (`trainer.py`) uses MSE + `5.0 ×` slope MSE; offline leak-free evaluation (`offline_eval.py`, LODO CV or locked calibration dates) uses masked SmoothL1 (`beta = 1.0`, normalized by `TARGET_SCALE = 50.0`) + `5.0 ×` masked slope MSE, AdamW, cosine annealing, and day-grouped validation early stopping.

---

## 6. Numerical Integration & References

- **Integrator**: Fixed-step 4th-order Runge-Kutta (`solver/rk4.go`), `dt = 1.0 min` (5 sub-steps per 5-min CGM/control step), prediction horizon `360 min` (`72` steps).

### References
1. Dalla Man C, et al. "The UVA/PADOVA Type 1 Diabetes Simulator: New Features." *J Diabetes Sci Technol.* 2014;8(1):26-34.
2. Dalla Man C, Rizza RA, Cobelli C. "Meal Simulation Model of the Glucose-Insulin System." *IEEE Trans Biomed Eng.* 2007;54(10):1740-1749.
3. Rothman DL, et al. "Quantitation of hepatic glycogenolysis and gluconeogenesis in fasting humans with ¹³C NMR." *Science.* 1991;254(5031):573-576.
4. Cherrington AD. "Banting Lecture 1997: Control of glucose uptake and release by the liver in vivo." *Diabetes.* 1999;48(5):1198-1214.
5. Moore MC, et al. "Regulation of hepatic glucose uptake and storage in vivo." *Adv Nutr.* 2012;3(3):286-294.
6. Cryer PE. "Hypoglycaemia: the limiting factor in the management of IDDM." *Diabetologia.* 2002;45(7):937-948.
7. Whitaker JS, Hamill TM. "Ensemble data assimilation without perturbed observations." *Mon Weather Rev.* 2002;130(7):1913-1924.
8. Hovorka R, et al. "Nonlinear model predictive control of glucose concentration in subjects with type 1 diabetes." *Physiol Meas.* 2004;25(4):905-920.
