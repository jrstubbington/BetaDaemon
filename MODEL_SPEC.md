# Stubbington-Padova Model Specification

> Technical specification of the **53-state organ-modular Stubbington-Padova metabolic model**, 15-member Square-Root EnKF (with `UVA0_F180_COB`, `FixKISM`, `R1_Soft50` rolling-`ISM` site-change anchor, and `GT2_OneSided_35` causal 72h slow glucotoxicity), multi-tier MAP CMA-ES calibration, and 13-feature causal residual LSTM in BetaDaemon.

---

## 1. Lineage & Organ-Modular Architecture

BetaDaemon extends the published UVA/Padova T1DM simulator:

> Dalla Man C, Micheletto F, Lv D, Breton M, Kovatchev B, Cobelli C. *"The UVA/PADOVA Type 1 Diabetes Simulator: New Features."* J Diabetes Sci Technol. 2014;8(1):26-34. doi:10.1177/1932296813514502

Rather than bolting patches onto a monolithic 14-state ODE vector, `services/core/model/stubbington/` decomposes metabolism into six coupled physiological subsystems totaling **`NumStates = 53` coupled ODE states** (`State[0]`..`State[52]`):
- **Glucose Core (`core.go`)**: 2-compartment plasma/tissue glucose (`Gp`, `Gt`), `H2_C3_Hep84` high-bandwidth exchange (`DefaultVG = 1.424 dL/kg`, `DefaultK12Mult = 1.65`), and IOB-aware `SimAB` (`S4_Taper_k6_f100`)
- **Insulin (`insulin.go`)**: 5-compartment Fiasp SC Erlang chain + niacinamide capillary bypass + `V1_MildDepot` (>6U) entry-pool slowdown + slow lymphatic pool + liver/plasma insulin (`Ip`, `Il`, `I1`, `Id`)
- **Gut (`gut.go`)**: 3-compartment solid/antrum/lipid-bound carb digestion, 2-stage liquid *Magenstrasse* stomach (`QstoLiqCarb`, `QstoLiq2Carb`) + 12-min dead-time FIFO, intestinal pool, portal glucose transit (`GPortal`), fat/CCK pyloric brake (`GastricFatBrakeSatG = 45g`), solid free-sugar aqueous routing (`P2b_Sug45`), and 3-stage protein gluconeogenesis
- **Disposal (`disposal.go`)**: 2-step Erlang receptor $\to$ GLUT4 insulin signaling cascade (`XReceptor`, `X`), parallel slow glycogen-synthase tail (`Xs`, `ST6b`: `P2U_slow = 0.006`, `FracSlow = 0.14`, `VmxMult = 1.038`), capped adaptive zero-point (`IpbAdaptMaxMult = 1.25`, `DefaultIpbAdaptVmxMult = 0.94`), reserved legacy slot (`Rup`), exercise `AMPK`, slow NEAT sensitivity (`NEATSens`), causal `HR2_Moderate` + `M3_HR_SustainedGuard` activity bridge, `EndoFFA` second-meal priming, Randle-cycle `PlasmaFFA`, and causal 72h slow glucotoxicity (`GT2_OneSided_35`)
- **Liver (`liver.go`)**: Dual-pathway glycogenolysis (`StateGlycogen` depletable store) + reciprocal Rothman gluconeogenesis (`CompGNGReciprocityScale = 0.35`), direct plasma-`I` sub-`Ib` disinhibition (`T2d_I50`) and hepatic suppression (`L3b_DirectI50`), catalytic fructose GK/GKRP switch (`HepaticGKAct`), portal NHGU with `Sigma` repletion persistence and `EndoFFA`-driven priming (`EF1_FFA_NHGU_50`), and renal glucose excretion
- **Endocrine & Sensor (`endocrine.go`, `sensor.go`)**: Blunted T1D glucagon (`SRGlucagon`), epinephrine (`EpiEffect`, `M4b_SlowEpi_StrongIR`: `KEpiDecay = 0.007`, `EpiIR = 0.45`), soft-gated DKA cortisol (`Cortisol`, `I/Ib < 0.40`), dual-pulse XR/IR stimulant PK with biphasic evening withdrawal tolerance (`StateSympTolerance`), and first-order interstitial CGM sensor lag (`Gcgm`, `DefaultTauCGM = 7.0 min`)

---

## 2. Complete 53-State ODE Vector (`services/core/model/stubbington/states.go`)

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
State[25] = Rup                Reserved legacy no-op slot (preserves state indices)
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
State[34] = IpbAdapt           Adaptive insulin-cascade zero-point (pmol/L; capped 1.25× Ipb)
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
State[45] = Cortisol           DKA starvation cortisol effect (dimensionless; I/Ib < 0.40)
State[46] = SympTolerance      Slow sympathetic receptor desensitization/withdrawal state

─── Liquid Magenstrasse, Hepatic GK, Perfusion, NEAT & EndoFFA ──────────────
State[47] = QstoLiqCarb        Liquid-phase stomach carb pool stage 1 (mg)
State[48] = QstoLiq2Carb       Pre-pyloric liquid-phase stomach carb pool stage 2 (mg)
State[49] = HepaticGKAct       Catalytic fructose-driven hepatic GK/GKRP switch [0, 1]
State[50] = CapillaryPerf      Microvascular capillary recruitment effector M_perf [0, 1]
State[51] = NEATSens           Slow walking/NEAT insulin sensitivity integrator [0, 1]
State[52] = EndoFFA            Endogenous insulin-suppressed lipolysis / priming [0=primed, 1=fasted]
```

*Runtime forcing field (not in ODE state vector):* `StubbingtonModel.Trailing72hBG` tracks a strictly causal 72h EWMA glucose ($\tau = 4320\text{ min}$, seeded from trailing 72h observed CGM with $\ge 12$ samples; `0` = disabled).

---

## 3. Core Physiological Equations

### Multi-Stream Gut, Two-Stage Liquid *Magenstrasse*, & Food Matrix (`gut.go`)
- Solid meals inject macro-specific pools (`Carbs`, `Fat`, `Protein`) modulated by `GlycemicIndex`, `ActiveViscosity`, and `Qsto_LipidBound`. Duodenal fat (`QgutFat`) drives `PyloricBrake` with smooth hyperbolic saturation above `GastricFatBrakeSatG = 45.0 g` (`F2_FatBrakeSat`).
- Liquid meals pass a chunk-invariant sugar/solid-cereal ratio gate (`SG2_SugarGate_Dead12_k09` + `8423759`) into the 2-stage liquid cascade (`StateQstoLiqCarb -> StateQstoLiq2Carb`) plus a 12-min transport dead-time FIFO, decoupled from solid `GER`.
- Solid/mixed meals route a viscosity- and fat-attenuated fraction (up to `45%`) of unentrained free sugars into the liquid cascade (`P2b_Sug45`).
- Fasted-stomach relief (`P2a_Light` + `E2a_DenseFasted`) relaxes pre-CCK grinding and dense-meal fundus brakes gated strictly by `Ghrelin * (1 - QgutFat/(QgutFat + 8000 mg))`.
- Circadian gastric emptying (`M2b_20_22`) holds a flat `1.00×` daytime plateau (`08:00–20:00`) with a C¹ smoothstep trough to `0.65×` (`22:00–03:30`).
- Protein traverses a 3-stage transit chain (`QstoProt -> QgutProt -> PHepatic -> PGlucose`) entering systemic circulation as `RaProtein`, bypassing portal first-pass extraction.

### SC Insulin Absorption, 2-Step Erlang Cascade, & `IpbAdapt` Cap (`insulin.go`, `disposal.go`)
- SC insulin enters a 5-stage Erlang chain with niacinamide-accelerated monomer dissociation (`StateNia`), slow lymphatic pool (`KLymph = 0.010`), capillary saturation (`CapillarySatKmU = 10.0`), and `V1_MildDepot` entry-pool slowdown for large boluses (`T1 + T4 > 6.0 U`, `alpha = 0.12`). Extended waves and `< 6U` boluses are bit-identical.
- Disposal uses a 2-stage Erlang fast cascade (`I -> XReceptor -> X`, `kStage = 2 * KReceptor`) plus a parallel slow glycogen-synthase tail (`ST6b`: `P2U_slow = 0.006`, `FracSlow = 0.14`, `DefaultSlowTailVmxMult = 1.038`).
- Adaptive zero-point `StateIpbAdapt` ($\tau = 1440\text{ min}$) is blended 50/50 with fasting `Ipb` on the fast path and capped at **`IpbAdaptMaxMult = 1.25× Ipb`** (`DefaultIpbAdaptVmxMult = 0.94`, `A3_Vmx_0.94`), preventing multi-day `IpbAdapt` wind-up and EnKF `MeanISM` tug-of-war.
- **Causal Activity Bridge (`HR2_Moderate` + `M3_HR_SustainedGuard`):** Heart rate enters metabolic activity strictly via `hrActivity = clamp((hrBPM - rHR - 15.0) / 40.0, 0.0, 1.0)` over causal resting HR clamped to `[50, 90] bpm` (fallback `68 bpm`), combined with step activity via `effActivity = max(stepActivity, 0.75 * hrActivity)`. A causal 3-sample median guard suppresses isolated HR spikes when `stepRate == 0`, and `HeartRateBPM` is zeroed during EnKF forecast rollouts.
- **Causal 72h Slow Glucotoxicity (`GT2_OneSided_35`):** One-sided peripheral muscle attenuation driven by `Trailing72hBG` ($\tau = 4320\text{ min}$):
  ```text
  SlowGlucotoxFactor(G72) = 1.0                                      if G72 <= 160 mg/dL (or disabled / 0)
                          = 1.0 - 0.35 * (G72 - 160) / (G72 - 80)    if G72 > 160 mg/dL
  ```
  Strictly neutral (`1.000×`) for normoglycemia, fasting equilibrium (`110 mg/dL`), well-controlled subjects, and all clinical guardrails.
- **Second-Meal Priming (`StateEndoFFA`):** Insulin-suppressed endogenous lipolysis scales muscle/adipose disposal (`0.82×` cold-start → `1.10×` primed) and hepatic `NHGU` (`1.0 + 0.50 * (1 - StateEndoFFA)`, `EF1_FFA_NHGU_50`).
- **Circadian & Counter-Regulatory (`disposal.go`, `endocrine.go`):** Peripheral IS peaks at `22:00` (`±10%`); epinephrine uses `M4b_SlowEpi_StrongIR` (`KEpiDecay = 0.007 min⁻¹`, `EpiIR = 0.45`). `SG = 0.0` avoids double-counting NIMGU.

### Dual-Pathway Liver & Glycogen Dynamics (`liver.go`)
Hepatic glucose balance tracks a finite depletable `Glycogen` store (`dGlycogen/dt = nhguRate - EGP_glycogenolysis`, clamped within `[0, GlycogenMax]`):

1. **Glycogenolysis:** Includes `50%` direct plasma-`I` suppression (`L3b_DirectI50`), `M_symp(t)` stimulant modulation, `m.Liver.ISM` scaling, and smooth sub-`Ib` disinhibition (`T2d_I50`: `1 + 1.5*d/(d+1)` for `I < Ipb`).
2. **Reciprocal Gluconeogenesis (Rothman 1991):** Slow transcriptional suppression by `Xs`, glucagon activation, and `0.35×` scaled reciprocity (`CompGNGReciprocityScale = 0.35`).
3. **NHGU & Catalytic Fructose GK/GKRP Switch (`StateSigma`, `StateHepaticGKAct`):** Portal glucose concentration (`GPortal / BW`) plus persistent repletion signal `2 * sigma`, fructose-driven cytosolic GK translocation (`B_125_60_f85`), and `EF1_FFA_NHGU_50` priming drive glucokinase uptake gated by remaining capacity `(1 - Glycogen / GlycogenMax)`.

### Closed-Loop `SimAB` Control Law (`core.go`)
Omnipod 5 SmartAdjust approximation (`S4_Taper_k6_f100`) computes `gEff = gPred60 - 6.0 * max(0, IOB)`, outputs exact `0.0 U/hr` when `gEff <= TargetBG - 10.0` (`100.0 mg/dL`), linearly tapers from `0.0` to `adaptive` over `[100.0, TargetBG]`, and applies IOB-damped proportional ramp above `TargetBG` capped at `DefaultRolloutAutoBasalCapMult` during forward rollouts.

### Strict Plant / Sensor Separation (`sensor.go`, `core.go`)
- `GetPlasmaBG()` returns true plasma concentration `Gp / VG` (used for capillary fingerstick BGM).
- `GetBG()` returns interstitial CGM reading `StateGcgm` (`DefaultTauCGM = 7.0 min`).

---

## 4. Parameter Vector & Multi-Tier MAP CMA-ES Identification

### 23-Element Tuning Vector (`DefaultStubbingtonParams()`)
```text
p[0]  ISM (=1.0)     p[1]  GER (=1.0)     p[2]  EGP (=1.0)     p[3]  IAS (=1.0)
p[4]  CarbBio (=1.0) p[5]  FastingEGP(=0) p[6]  FatDelay (=1)  p[7]  ProtDelay (=1)
p[8]  AutoBasal(=1.5)p[9]  VGM (=1.0)     p[10] Kg1 (=0.01)    p[11] Kg2 (=0.02)
p[12] Kg4 (=0.0)     p[13] TauCGM (=1.0)  p[14] GSymp (=0.15)  p[15] Km0 (=1.0)
p[16] KtrMult (=1.0) p[17] RenalThr (=1)  p[18] GWithdraw(=0)  p[19] SympNHGUInhib(=0)
p[20] ADawn          p[21] AFotf          p[22] AFotfIR
```

### Multi-Tier MAP Pipelines (`optimizer/map_system_id.go`)
- **Day-0 Priors:** Anthropometric `VG_prior` + EWMA `BW_eff` (`e6bfce5`) and empirical TDI / `BaseBasal`-scaled `ISM_prior` (`bada1e6`, `6f18f65` `MeanDeliveredBasal` for AID datasets like `AZT1D`).
- **Tier-1 (Metabolic) & Tier-2 (Structural 6D):** Parallel 3-fold interleaved CV MAP with prior-sigma coordinate normalization and one-sided Dexcom `[40, 400]` censoring. Promotion is gated on **CVRMSE** (`>= 1.0 mg/dL OR >= 2.0%` improvement) with a strict `rateMAE` non-regression guard (`ShouldPromoteWithRateGuard`, `6516823`), followed by patient-relative clinical pre-commit gates (`CheckClinicalPreCommitGate`, `CheckTier2StructuralPreCommitGate`).

---

## 5. State Estimation (15-Member Square-Root EnKF) & Residual LSTM

### Square-Root EnKF (`services/core/filter/enkf.go`)
A 15-member deterministic Whitaker–Hamill EnSRF stratified across `ISMScale`, `EGPScale`, `CarbScale`, `InitEGPOffset`, and `InitBGOffset`:
- Uses distinct observation models `h_BGM` (plasma BG) vs. `h_CGM` (interstitial BG) with one-sided Dexcom `[40, 400]` censoring and sparse-update gating (>30 min gap or fingerstick-only).
- **`UVA0_F180_COB` + `FixKISM` + `P3a/P3b`:** 60-min retroactive pure-`ISM`-freeze meal-disturbance smoother (`COB > 10g`), sign-safe `K_ISM <= 0` with active-`X` gating, and `180 min` `EGPOffset` decay (`0.85×` meal retain).
- **`R1_Soft50` Site-Change Anchor (`d49ee16`):** `HandleSiteChange()` soft-blends the reset `ISM` center 50% toward a causal 5-day `RollingISM` EWMA (`0.5 * RollingISM + 0.5 * BaseISM`, clamped to `[0.65×, 1.50×] BaseISM`), preserving multi-day adaptation across pod changes.
- **Causal Glucotoxicity Tracking (`GT2_OneSided_35`):** `Trailing72hBG` is seeded strictly causally from prior 72h observed CGM and updated on non-sparse, non-replay observations (`tau = 4320 min`).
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
