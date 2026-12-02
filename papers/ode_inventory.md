# BetaDaemon executable ODE inventory

## Count, authority, and conventions

**Confirmed: 47 allocated state slots and 47 assembled RHS components, indices 0–46; not 47 active independent physiological dynamics.** The consecutive index declaration ends in [`NumStates`](../services/core/model/stubbington/states.go:123); allocation, the reported count, RHS allocation, and assembly agree in [`core.go`](../services/core/model/stubbington/core.go:142), [`NumODEStates()`](../services/core/model/stubbington/core.go:717), and [`EquationsInto()`](../services/core/model/stubbington/core.go:796). Static inspection of every indexed derivative assignment gives:

| RHS owner | Indices owned | Count |
|---|---|---:|
| Core, including sensor call | 0, 1, 30 | 3 |
| Insulin | 2–12 | 11 |
| Gut | 13–22, 35, 36, 39, 43, 44 | 15 |
| Disposal | 23–26, 31, 32, 34, 38 | 8 |
| Liver | 27, 37 | 2 |
| Endocrine | 28, 29, 33, 40–42, 45, 46 | 8 |
| **Union, no missing or multiply owned indices** | **0–46** | **47** |

The RHS is zero-initialized, then subsystem arrays are merged; branch-gated entries remain zero. **Index 26 has an identically zero derivative** in [`disposal.go`](../services/core/model/stubbington/disposal.go:247). Consequently there are **46 potentially nonconstant coordinates under constructor defaults**, including an auxiliary timer and an AMPK coordinate with no default metabolic feedback. If sympathetic dynamics are disabled, another five coordinates freeze, leaving 41 potentially nonconstant coordinates before other gates. This is a static source audit, not an executed count test or validation experiment. No states have been padded, omitted, or substituted.

Time is **minutes**, not hours: basal U/h is converted to pmol/min by multiplying by 6000/60 in [`core.go`](../services/core/model/stubbington/core.go:813); the XR timer decreases by one minute per integration minute in [`endocrine.go`](../services/core/model/stubbington/endocrine.go:218). Both RK4 implementations preserve vector order and use the supplied time unit: [`rk4.go`](../services/core/solver/rk4.go:97), [`rk4_fast.go`](../services/core/solver/rk4_fast.go:40). Actual replay uses five 1-minute steps per 5-minute interval, e.g. [`system_id_stubbington.go`](../services/core/optimizer/system_id_stubbington.go:252). Thus every derivative below has its listed state unit **per minute**. Hour-valued wall clock and site/sensor ages are external covariates, not ODE time.

States are elements of the model's slice, **not individual Go struct fields**. Each entry gives the authoritative index constant and, where present, the local RHS variable. Symbols below are suggested LaTeX notation, not an existing canonical manuscript notation. Define \([z]_+=\max(0,z)\), \(\operatorname{clip}(z;a,b)=\min(b,\max(a,z))\), and \(\mathbf1_C\) as the indicator of condition \(C\). Products with indicators below mean the corresponding branch is evaluated only when its condition is true, matching guarded code; they must not evaluate a singular inactive expression.

Parameter names, units, defaults, tuning, and hard-coded constants are tabulated below. **Units marked inferred are dimensional assignments needed by the implemented law, not independently established physiological measurements.** Shared closures A–D are part of the equations, not optional explanatory approximations. Every ODE's parameter field includes its direct parameters and the indicated closure dependency sets. Parameters in tables are pre-tuning unless stated otherwise.

## Shared algebraic closures and exact switches

### A. Insulin delivery and kinetic modifiers

Source: [`insulin.go`](../services/core/model/stubbington/insulin.go:63); discrete bolus routing: [`AddInsulin()`](../services/core/model/stubbington/core.go:728).

Let \(u\) be the continuous basal input in pmol/min and \(I=I_p/V_I\). The fixed basal reference \(I_b^*\) is the subsystem reference synchronized at initialization, **not** the adaptive state \(I_{b,a}\). With external basal \(b\) in U/h, \(u=100b\) unless auto-basal is enabled and its gain is positive. In that case \(u=100b\,m_b(G)\), where

\[
m_b(G)=\begin{cases}0&G\le50,\\(G-50)/30&50<G<80,\\1&80\le G\le180,\\\min(4,1+g_b(G-180)/110)&G>180.\end{cases}
\]

This optional controller is defined by [`effectiveBasalRate()`](../services/core/model/stubbington/core.go:546), not by endogenous insulin secretion.

Let \(N\) denote the niacinamide proxy; \(D_I=T_1+T_2+T_3+T_4+T_5+\mathbf1_{T_L>0}T_L\). Set \(r_N=0\) if \(D_I\le0\), otherwise \(r_N=\min(1,N/D_I)\), with **no lower clamp**. Using switches \(n\) for niacinamide, \(d\) for dual pathway, \(p_d\) for depot penalty, and \(e_s\) for exercise SC flow:

\[
k_0=\begin{cases}k_{tr}+r_N(k_F-k_{tr})&n,\\k_{tr}&\neg n,\end{cases}\qquad
b_s=\begin{cases}\min(0.60,0.40(a_s-48)/24)&a_s>48\,\mathrm{h},\\0&\text{otherwise},\end{cases}
\]
\[
k_f=k_0(1-b_s)\begin{cases}1+A&e_s\land A>0,\\1&\text{otherwise}.\end{cases}
\]

The fasting vascular clamp is **exactly 1**, hence applies no effect. Fractions \((f_f,f_s)=(1,0)\) without dual pathway, \((0.9,0.1)\) with dual pathway and niacinamide, and \((0.8,0.2)\) with dual pathway without niacinamide. Let \(f_m=0.30\) with niacinamide, otherwise 0. Then

\[
u_m=f_mu,\quad u_h=(1-f_m)u,\quad
f_D=\begin{cases}\operatorname{clip}((D_I-18000)/42000;0,0.25)&D_I>18000,\\0&\text{otherwise},\end{cases}
\]
\[
u_D=f_Du_h,\qquad u_H=(1-f_D)u_h,\qquad
v_D=\begin{cases}\max(0.55,[1+0.11(D_I-18000)/6000]^{-1})&p_d\land D_I>18000,\\1&\text{otherwise}.\end{cases}
\]

The continuous deep split \(f_D\) is **not guarded by the depot-penalty switch**. Despite comments about decoupling, \(k_d=k_fv_D\) and \(k_{diff}=k_fv_D\) are identical functions. Let \(k_L=\text{KLymph}\) if positive, otherwise 0.012. For site age \(a_s\) in hours,

\[
m_s=\begin{cases}\min(3,1+(a_s-24)/48)&a_s>24,\\1&\text{otherwise},\end{cases}\qquad
k_{deg}^*=k_{deg}(1-0.50H)m_s,
\]
\[
R_I=(k_{diff}T_5+f_fk_dT_3+k_LT_L)/W.
\]

For plasma clearance, \(I_{p,b}=\min(I_p,I_b^*V_I)\), \(I_{p,e}=I_p-I_{p,b}\), \(K_{I_p}=2500V_I\), \(C_b=m_4I_{p,b}\), \(C_e=m_4I_{p,e}/(1+I_{p,e}/K_{I_p})\). The local extraction proxy \(HE=\min(0.9,m_5I_l)\) is computed but **unused**; hepatic clearance uses \(m_3=m_6\) directly.

**A parameter dependency set:** patient mass \(W\), \(V_I\), \(I_b^*\), external basal/site age/activity, basal gain and controller switch, transit/degradation/lymph parameters, and SC switches; plasma equations additionally use \(m_1,m_2,m_4,m_6\). The tables give all Go mappings.

### B. Multi-stream gut fluxes and motility

Source: [`gut.go`](../services/core/model/stubbington/gut.go:223). Let \(Q_f,Q_a,Q_b,Q_l,Q_c,P_v,F_s,F_g,P_s,P_g,P_h,P_r\) denote fundus, antrum, lipid-bound carbs, liquid stomach carbs, intestinal carbs, portal glucose, stomach/gut fat, and the four protein pools. Let \(H\) be ghrelin and \(B_p\) pyloric brake strength. Then

\[
Q_s=Q_f+Q_a+Q_b+Q_l,\quad M_s=Q_s+F_s+P_s,\quad M_d=M_s+Q_c+F_g+P_g.
\]
\[
b_F=\begin{cases}c_{max}F_g/(F_g+c_{50})&F_g>100,\\0&\text{otherwise},\end{cases}\quad
b_C=\begin{cases}0.35Q_c/(Q_c+30000)&Q_c>100,\\0&\text{otherwise},\end{cases}\quad
c_i=1-\min(0.65,b_F+b_C).
\]
\[
g_G=\operatorname{clip}(1-0.40(G-100)/125;0.60,1.35),
\]
\[
c_F=\begin{cases}1-0.50(F_s/1000)/(F_s/1000+30)&F_s>0,\\1&\text{otherwise},\end{cases}\quad
c_P=\begin{cases}1-0.50P_s/\max(M_s,10)&P_s>0,\\1&\text{otherwise}.\end{cases}
\]

Set \(j\) to the positive GI gastric multiplier if present, otherwise 1. With \(c_0=\min(c_i,c_F,c_P)\), the target constraint is \(c_*=[c_0+(1-c_0)0.20H]j\), and target brake \(B_*=1-c_*\). There is **no clamp of \(B_*\)**: high GI can make it negative. Environmental circadian factor \(c_g\) is 1 unless the gut circadian switch is on and wall-clock \(h\ge0\); then

\[
c_g=1-0.20\frac{1+\cos(2\pi(h-20)/24)}2.
\]

Actual fundus and grinding fluxes are

\[
J_{fa}=0.04(1+5H)Q_f,\qquad
k_{gr}^*=k_{gr}(1+0.30H)g_Gc_gj,\qquad J_{gr}=k_{gr}^*\min(Q_a,60000).
\]

Only an upper grinding-mass cap exists. Lipid-bound release is \(J_b=k_{eF}Q_b\) **only if \(F_s>0\)**, otherwise 0 (the code evaluates \(k_{eF}F_s/F_s\) in the guarded branch). It enters the **fundus**, not directly the intestinal pool.

The Dalla Man double-tanh law is commented out. Executable emptying is

\[
k_e=[k_{min}+(k_{max}-k_{min})(1-B_p)]g_Gc_g,\qquad J_e=k_eQ_l.
\]

Thus the stated minimum is not a universal hard floor: environmental factors scale it, and brake values are not bounded. Intestinal absorption:

\[
k_a^*=k_a\begin{cases}1-f_{fib}&f_{fib}>0,\\1&\text{otherwise},\end{cases}\quad
J_{raw}=k_a^*Q_c,\quad J_{max}=18W,\quad J_a=\frac{J_{max}J_{raw}}{J_{raw}+J_{max}}.
\]

Set \(F_{bio}=F\) if positive, otherwise 0.90; \(R_a=F_{bio}J_a/W\). The extraction fraction is **fixed to 0**, giving portal arrival \(R_v=k_vP_v/W\), protein arrival \(R_P=k_{p2}P_r/W\), and effective systemic meal appearance \(R_{meal}=R_v+R_P\). The stored baseline/insulin extraction parameters have no effect.

GI modifiers from [`GIToKabsMultiplier()`](../services/core/model/stubbington/modifiers.go:159) and [`GIToGastricBoost()`](../services/core/model/stubbington/modifiers.go:193): the absorption multiplier is linearly interpolated between anchors \((15,0.20),(30,0.25),(45,0.55),(55,1),(65,1.60),(85,2.50),(100,3.50)\), constant beyond the endpoints; gastric multiplier is \(1+(GI-75)/25\) for \(GI\ge75\), otherwise \(1-0.50(75-GI)/75\), with no upper cap. They update runtime coefficients at meals, not at each RHS call. Fiber slowing is \(f_{fib}=0.35r_f/(r_f+0.3)\), \(r_f=\text{fiber grams}/\text{carb grams}\), updated only for positive fiber and carbs. New GI absorption rates are mass-weighted with existing intestinal carbs if they exceed 1 g. Unspecified GI/fiber leaves preceding coefficients in place.

**B parameter dependency set:** \(W,V_G\) through \(G=G_p/V_G\), gut gastric/absorption/fat/protein parameters, runtime GI/fiber, circadian switch and wall clock; FFA additionally uses \(I_d,I_b^*\). All thresholds and scales are tabulated.

### C. Disposal fluxes

Source: [`disposal.go`](../services/core/model/stubbington/disposal.go:172). \(X\) is the active one-step action state, \(X_s\) the slow parallel state, \(R\) receptor multiplier, \(Z\) AMPK, and \(I_{b,a}\) adaptive reference. Let

\[
C_I=[I-I_{b,a}]_+,\qquad
p_2=\min\left(0.50,k_R\begin{cases}1+0.4Z&e_I\land Z>0,\\1&\text{otherwise}\end{cases}\right).
\]

Here \(k_R\) already includes IAS tuning. The exercise-sensitivity switch \(e_I\) is **false under constructor wiring**. \(X_R\) is not used by this cascade. For slow fraction \(f_s^X\),

\[
X_{eff}=\begin{cases}(1-f_s^X)X+f_s^XX_s&f_s^X>0,\\X&\text{otherwise},\end{cases}\quad
X_{sat}=\begin{cases}K_xX_{eff}/(X_{eff}+K_x)&K_x>0\land X_{eff}>0,\\X_{eff}&\text{otherwise}.\end{cases}
\]

Disposal circadian factor \(c_I\) is 1 unless enabled and \(h\ge0\), then \(c_I=1+0.10\cos(2\pi(h-20)/24)\). Mass scales are \(s_M=(28.1/W)/0.40\) and \(s_A=0.26/0.20=1.3\); these are hard-coded body composition assumptions, not separate compartments. Randle factor:

\[
r_F=\begin{cases}1-0.35(\Phi-450)/(\Phi-450+600)&\text{MIIR enabled}\land\Phi>450,\\1&\text{otherwise}.\end{cases}
\]

Let \(v_M=v_{xM}s_MRc_Ir_F\), with \(v_{xM}\) already multiplied by ISM. Then

\[
U_{M0}=v_{M0}G_t/(150+G_t),\qquad U_{MI}=v_MX_{sat}G_t/(K_M+G_t).
\]

If \(X_{sat}<0\) **and** \(v_MX_{sat}<0\), replace the latter by

\[
U_{MI}=-D_M[1-\exp(v_MX_{sat}/D_M)]G_t/(K_M+G_t),\qquad D_M=0.5v_{M0}.
\]

This negative-action branch is normally unreachable from the default nonnegative action states. Set \(U_M=U_{M0}+U_{MI}\), and

\[
U_A=\max\{0,v_{A0}+v_{xA}s_AX_{sat}c_I[1+0.5(R-1)]\}\,G_t/(K_A+G_t),\qquad U_{ii}=f_{CNS},
\]
\[
U_E=\begin{cases}v_EAG_p/(K_E+G_p)&\text{contraction uptake enabled}\land A>0,\\0&\text{otherwise}.\end{cases}
\]

The TEF gate \(\chi_T\) is true iff \(g_T>0\), \(E_{ref}>0\), and \(E_g>0.01\) or \(E_a>0.01\). If true, \(U_T=g_T(E_a/E_{ref})G_t/(K_M+G_t)\), otherwise 0. Let

\[
q_{tox}=\begin{cases}0.15\min(1,(G-180)/120)&\text{toxicity enabled}\land G>180,\\0&\text{otherwise},\end{cases}\quad
q_{epi}=\begin{cases}0.25E_{epi}&E_{epi}>0.01,\\0&\text{otherwise}.\end{cases}
\]
\[
U_{id}=\max\{0,U_M+U_A+U_E+U_T-(q_{tox}+q_{epi})(U_M+U_A)\}.
\]

Both reductions also affect basal muscle/adipose fluxes; comments saying only insulin-dependent GLUT4 is impaired overstate selectivity. Exercise uses plasma glucose as its substrate, but **the entire \(U_{id}\), including exercise, is subtracted from the tissue ODE**. No further meal-resistance multiplier is applied. NIMGU:

\[
U_N=\begin{cases}S_G\,150(G_p-G_bV_G)/(G_p-G_bV_G+150)&S_G>0\land G_p>G_bV_G,\\0&\text{otherwise}.\end{cases}
\]

**C parameter dependency set:** \(W,V_G,G_b\), tissue Vmax/Vmx/Km, ISM, receptor rate/IAS, slow fraction, action saturation, SG, exercise and TEF coefficients, external activity/wall clock, and disposal switches. The endocrine effect is the current raw epinephrine state.

### D. Liver and endocrine output closures

Source: [`liver.go`](../services/core/model/stubbington/liver.go:162) and [`GetCurrentOutputs()`](../services/core/model/stubbington/endocrine.go:85). Use \(Y=\max(0,Y_{state})\) only when computing liver rates; \(r=I/I_b^*\) if the fixed reference is positive, otherwise 1. Current glucagon output is \(S_o=\min(S,5)\), **not a projection of the glucagon state**. Define

\[
f_Y=Y/(Y+K_Y),\quad a_g=\begin{cases}1+g_gS_o/(S_o+K_S)&S_o>0.01,\\1&\text{otherwise},\end{cases}\quad
a_n=\begin{cases}1+g_nS_o/(S_o+K_S)&S_o>0.01,\\1&\text{otherwise}.\end{cases}
\]
\[
f_{Yb}=\begin{cases}Y_b/(Y_b+K_Y)&Y_b>0\land K_Y>0,\\0.6923&\text{otherwise},\end{cases}\quad
r_n=\begin{cases}\min(1.8,1+(f_{Yb}-f_Y)/f_{Yb})&f_Y<f_{Yb},\\1&\text{otherwise}.\end{cases}
\]

The sympathetic PK gate \(\chi_S\) is true iff sympathetic modeling is enabled and either positive boost gain or positive withdrawal gain exists. The tone/boost helper additionally requires positive reference dose. With \(P_s^{drug}\) the stimulant plasma state and \(T_s\) tolerance,

\[
s=\begin{cases}\operatorname{clip}(P_s^{drug}/(0.5D_{ref});0,1.5)&\chi_S\land D_{ref}>0,\\0&\text{otherwise},\end{cases}
\]
\[
M_s^{drug}=\begin{cases}\operatorname{clip}(1+g_ss-g_w\max(0,T_s);0.35,2)&\chi_S\land D_{ref}>0,\\1&\text{otherwise}.\end{cases}
\]

Tolerance is therefore dynamic with boost enabled even when its withdrawal gain is zero. Define \(M_C=1+g_CC\). Executable incretin and vagal EGP brakes are **both 1**, so

\[
L_Y=V_Yf_Ya_g\frac{M_s^{drug}}{1+k_{YI}[I_d-I_b^*]_+},\qquad
L_N=V_Nr_na_n\frac1{1+k_{NI}[X_s]_+}.
\]

The constructor/wiring already scales \(V_Y,V_N\) by the EGP multiplier. Epinephrine addition \(L_E=1.5E_{epi}\) if \(E_{epi}>0.01\), otherwise 0. **Order matters**:

\[
L_0=L_Y+L_N+L_E,\quad L_1=\begin{cases}M_CL_0&M_C>1,\\L_0&\text{otherwise},\end{cases}\quad
L_2=\min(5,L_1+\Delta_{EGP}e^{-t/60}).
\]
\[
L=\begin{cases}\max(0,L_2-0.0007(G_p-G_bV_G)\min(1,r))&G_p>G_bV_G,\\L_2+\min(0.3,0.0007(G_bV_G-G_p))&G_p<G_bV_G,\\L_2&G_p=G_bV_G.\end{cases}
\]

There is no universal final zero clamp or final 5-unit ceiling: below-anchor relief is added after the ceiling; a negative correction can give negative EGP at/below the anchor. \(t\) is the time argument actually passed by the caller, often reset every five minutes.

For NHGU, let \(\Sigma\) be the repletion state and \(C_v=P_v/W\) if \(W>0\), otherwise 0. Define

\[
C_v^*=C_v+2\Sigma,\quad d_v=C_v^*/(C_v^*+K_v),\quad
a_I=\begin{cases}1+g_v(r-1)/r&r>1,\\1&\text{otherwise},\end{cases}
\]
\[
d_G=\begin{cases}0.2(r-1)G_{ex}/[r(G_{ex}+100)]&G>160\land r>1,\ G_{ex}=G-160,\\0&\text{otherwise},\end{cases}\quad
c_Y=\max(0,1-Y/Y_{max}).
\]
\[
N_0=V_v(d_v+d_G)a_Ic_Y,\qquad
N_v=\min\left(5,\begin{cases}N_0/(1+g_{vS}s)&g_{vS}>0\land s>0,\\N_0&\text{otherwise}\end{cases}\right).
\]

The coefficient 2 multiplying \(\Sigma\) needs units of minutes if \(\Sigma\) has the absorption-rate units implied by its ODE; the code supplies a bare constant.

FPIA is an extra plasma source, independent of the stored glycogen decrement:

\[
b_G=\begin{cases}\min(1.5,1+0.5(100-G)/30)&G<100,\\\max(0,1-(G-130)/70)&G>130,\\1&\text{otherwise},\end{cases}
\]
\[
L_F=\begin{cases}0.25\frac{R_a}{R_a+3}\frac{50}{[X_{eff}]_++50}b_G&\text{FPIA enabled}\land R_a>0.5\land b_G>0,\\0&\text{otherwise}.\end{cases}
\]

Renal excretion: \(G_R=\text{RenalThreshold}\), replaced by 200 only if exactly zero; \(k_R^{renal}=\text{RenalSlope}\), replaced by \(0.0005V_G\) only if exactly zero. Then \(E_R=k_R^{renal}(G-G_R)\) for \(G>G_R\), otherwise 0. No second renal sink is added in this model.

**D parameter dependency set:** liver rates, sensitivities, glycogen capacities, fixed basal reference, \(W,V_G,G_b\), renal parameters, FPIA switch; sympathetic and cortisol coefficients; adaptive external EGP offset/time; upstream gut/insulin/disposal states and closures. The endocrine ratio uses the synchronized model reference, falling back to the original parameter reference if nonpositive, matching [`core.go`](../services/core/model/stubbington/core.go:868).

## Complete numbered inventory, in state-vector order

All slots remain allocated irrespective of flags. “Unconditional” refers to the RHS assignment, not to the absence of flux switches. Parameter units/defaults are in the tables; numerical local constants are named explicitly here or in the relevant closure.

1. **Index 0 — [`StateGp`](../services/core/model/stubbington/states.go:40).** Local [`Gp`](../services/core/model/stubbington/core.go:802); symbol \(G_p\); plasma glucose mass, mg/kg.
   \[
   \frac{dG_p}{dt}=L+R_v+R_P+L_F-f_{CNS}-k_1^*G_p+k_2G_t-U_N-N_v-E_R.
   \]
   \(k_1^*=k_1[1-0.50(R_a-0.5)/(R_a-0.5+0.75)]\) for \(R_a>0.5\), otherwise \(k_1\). Parameters: glucose exchange/CNS and all upstream A–D flux parameters. Modifiers: MITL, portal delay, saturable absorption/disposal/NHGU, renal threshold, endocrine and optional controller. Unconditional; MITL has **no switch** here. Source: [`core.go`](../services/core/model/stubbington/core.go:849). Published counterpart: direct plasma pool with extensively replaced source/sink closures; not a novel compartment.

2. **Index 1 — [`StateGt`](../services/core/model/stubbington/states.go:41).** Local [`Gt`](../services/core/model/stubbington/core.go:803); \(G_t\); one lumped peripheral tissue glucose pool, mg/kg.
   \[
   \frac{dG_t}{dt}=k_1^*G_p-k_2G_t-U_{id}.
   \]
   Parameters: glucose exchange, C and upstream A/B/D dependencies. Modifiers: all disposal closures and MITL. Unconditional. Source: [`core.go`](../services/core/model/stubbington/core.go:864). Direct Dalla Man tissue-pool counterpart; muscle/adipose are separate algebraic fluxes, **not separate glucose ODE pools**.

3. **Index 2 — [`StateIp`](../services/core/model/stubbington/states.go:44).** Local [`Ip`](../services/core/model/stubbington/insulin.go:73); \(I_p\); systemic insulin mass, pmol/kg.
   \[
   \frac{dI_p}{dt}=-m_2I_p-C_b-C_e+m_1I_l+R_I.
   \]
   Parameters: A; \(m_1,m_2,m_4,V_I,I_b^*,K_{I_p}=2500V_I,W\). Nonlinearity: basal-plus-saturable excess clearance, unlike wholly linear clearance; SC source, no endogenous secretion. Unconditional. Source: [`insulin.go`](../services/core/model/stubbington/insulin.go:239). Direct counterpart with changed clearance/source law.

4. **Index 3 — [`StateIl`](../services/core/model/stubbington/states.go:45).** Local [`Il`](../services/core/model/stubbington/insulin.go:74); \(I_l\); hepatic insulin mass, pmol/kg.
   \[
   \frac{dI_l}{dt}=m_2I_p-(m_1+m_6)I_l.
   \]
   Parameters: \(m_1,m_2,m_6\). Unconditional; \(m_6\) functions as a rate, notwithstanding its “fraction” comment. Source: [`insulin.go`](../services/core/model/stubbington/insulin.go:266). Same repository-baseline form, principally re-parameterized; no endogenous hepatic secretion input.

5. **Index 4 — [`StateT1`](../services/core/model/stubbington/states.go:46).** Local [`T1`](../services/core/model/stubbington/insulin.go:75); \(T_1\); superficial SC hexamer injection pool, pmol.
   \[\frac{dT_1}{dt}=u_H-k_dT_1-k_{deg}^*T_1.\]
   Parameters: A transit, niacinamide, depot, site, exercise, degradation, basal input. Unconditional, formulation-dependent routing. Source: [`insulin.go`](../services/core/model/stubbington/insulin.go:226). Loose SC-depot analogue in later UVA/Padova, no direct original 2007 meal-model state.

6. **Index 5 — [`StateT2`](../services/core/model/stubbington/states.go:47).** Local [`T2`](../services/core/model/stubbington/insulin.go:76); \(T_2\); second superficial SC dissociation stage, pmol.
   \[\frac{dT_2}{dt}=k_dT_1-k_dT_2-k_{deg}^*T_2.\]
   Parameters/modifiers: A, especially \(k_d,k_{deg}^*\). Unconditional. Source: [`insulin.go`](../services/core/model/stubbington/insulin.go:227). Loose later SC absorption analogue, not a direct 2007 state.

7. **Index 6 — [`StateT3`](../services/core/model/stubbington/states.go:48).** Local [`T3`](../services/core/model/stubbington/insulin.go:77); \(T_3\); final superficial hexamer stage, pmol.
   \[\frac{dT_3}{dt}=k_dT_2-k_dT_3-k_{deg}^*T_3.\]
   Parameters/modifiers: A. Its entire \(k_dT_3\) outflow splits between direct systemic and lymphatic routes; **not** into \(T_4\). Unconditional. Source: [`insulin.go`](../services/core/model/stubbington/insulin.go:228). Extra stage relative to later two-pool UVA SC model.

8. **Index 7 — [`StateT4`](../services/core/model/stubbington/states.go:49).** Local [`T4`](../services/core/model/stubbington/insulin.go:78); \(T_4\); monomer diffusion input pool, pmol.
   \[\frac{dT_4}{dt}=u_m-k_{diff}T_4.\]
   Parameters/modifiers: A, \(f_m,k_{diff}\); no degradation term. Unconditional; when niacinamide is disabled there is no monomer input and a zero-initialized pool stays zero. Source: [`insulin.go`](../services/core/model/stubbington/insulin.go:229). Loose later SC analogue; parallel monomer topology differs from a serial five-stage chain.

9. **Index 8 — [`StateT5`](../services/core/model/stubbington/states.go:50).** Local [`T5`](../services/core/model/stubbington/insulin.go:79); \(T_5\); terminal monomer diffusion pool, pmol.
   \[\frac{dT_5}{dt}=k_{diff}T_4-k_{diff}T_5.\]
   Parameters/modifiers: A; terminal exit contributes to \(R_I\); no degradation. Unconditional, but inactive from zero without monomer input. Source: [`insulin.go`](../services/core/model/stubbington/insulin.go:230). Loose later SC absorption analogue.

10. **Index 9 — [`StateTLymph`](../services/core/model/stubbington/states.go:51).** Local [`TLymph`](../services/core/model/stubbington/insulin.go:80); \(T_L\); slow SC lymphatic/deep-tissue lumped depot, pmol.
    \[\frac{dT_L}{dt}=u_D+f_sk_dT_3-k_LT_L.\]
    Parameters/modifiers: A deep split, dual fractions, lymph rate. Unconditional: disabling dual pathway eliminates \(f_s\), **not** continuous deep input or drainage. Source: [`insulin.go`](../services/core/model/stubbington/insulin.go:231). No explicit published Dalla Man lymphatic pool; already present in repository legacy extension.

11. **Index 10 — [`StateNia`](../services/core/model/stubbington/states.go:52).** Local [`NiaSc`](../services/core/model/stubbington/insulin.go:81); \(N\); SC formulation/vasodilator proxy, **insulin-equivalent pmol**, not measured niacinamide concentration.
    \[\frac{dN}{dt}=u-k_nN.\]
    Parameters: basal input/controller A and \(k_n\). Unconditional even with niacinamide switch off; the switch only removes its absorption effect. Boluses add insulin-equivalent pmol to this state. Source: [`insulin.go`](../services/core/model/stubbington/insulin.go:87). No published counterpart; legacy repository extension exists.

12. **Index 11 — [`StateI1`](../services/core/model/stubbington/states.go:53).** Local [`I1`](../services/core/model/stubbington/insulin.go:82); \(I_1\); first hepatic insulin-delay signal, pmol/L.
    \[\frac{dI_1}{dt}=-k_i(I_1-I_p/V_I).\]
    Parameters: \(k_i,V_I\). Linear delay, unconditional. Source: [`insulin.go`](../services/core/model/stubbington/insulin.go:269). Direct counterpart, same form and default rate; essentially inherited.

13. **Index 12 — [`StateId`](../services/core/model/stubbington/states.go:54).** Local [`Id`](../services/core/model/stubbington/insulin.go:83); \(I_d\); second hepatic insulin-delay signal, pmol/L.
    \[\frac{dI_d}{dt}=-k_i(I_d-I_1).\]
    Parameters: \(k_i\). Unconditional, inherited two-stage linear delay; used by glycogenolysis suppression and FFA rather than original affine EGP alone. Source: [`insulin.go`](../services/core/model/stubbington/insulin.go:270). Direct, effectively unchanged ODE.

14. **Index 13 — [`StateQsto1Carb`](../services/core/model/stubbington/states.go:57).** Local [`Qsto1_Fundus`](../services/core/model/stubbington/gut.go:230); \(Q_f\); upper-stomach solid carbohydrate, mg.
    \[\frac{dQ_f}{dt}=J_b-J_{fa}.\]
    Parameters: B, chiefly \(k_{eF},0.04,5\) and ghrelin. Unconditional, release guard on fat. Meal input is a discrete jump, not an RHS term. Source: [`gut.go`](../services/core/model/stubbington/gut.go:386). Direct solid-stomach counterpart but new upstream transit and lipid inflow.

15. **Index 14 — [`StateQsto2Carb`](../services/core/model/stubbington/states.go:58).** Local [`Qsto2`](../services/core/model/stubbington/gut.go:231); \(Q_l\); liquid carbohydrate/pyloric pool, mg.
    \[\frac{dQ_l}{dt}=J_{gr}-k_eQ_l.\]
    Parameters/modifiers: B grinding, physical brake state, glucose, GI, circadian factors. Unconditional; sugar input jumps here. Source: [`gut.go`](../services/core/model/stubbington/gut.go:429). Direct Dalla Man liquid-pool counterpart; active emptying law is not the double-tanh law.

16. **Index 15 — [`StateQgutCarb`](../services/core/model/stubbington/states.go:59).** Local [`Qgut`](../services/core/model/stubbington/gut.go:232); \(Q_c\); intestinal carbohydrate mass, mg.
    \[\frac{dQ_c}{dt}=k_eQ_l-\frac{18W\,k_a^*Q_c}{k_a^*Q_c+18W}.\]
    Parameters/modifiers: B; saturation 18 mg/kg/min, GI/fiber-dependent absorption, upstream emptying. Unconditional. Source: [`gut.go`](../services/core/model/stubbington/gut.go:431). Direct counterpart, changed from linear absorption to saturating mass-conserving outflow.

17. **Index 16 — [`StateGPortal`](../services/core/model/stubbington/states.go:60).** Local [`GPortal`](../services/core/model/stubbington/gut.go:233); \(P_v\); meal-derived portal glucose transit mass, mg, **not full portal blood glucose**.
    \[\frac{dP_v}{dt}=R_aW-k_vP_v=F_{bio}J_a-k_vP_v.\]
    Parameters/modifiers: B absorption and \(F,k_v,W\). Unconditional. No dynamic extraction term; NHGU subtracts from systemic glucose separately. Source: [`gut.go`](../services/core/model/stubbington/gut.go:467). No explicit Dalla Man 2007 portal glucose ODE; repository legacy extension already has one.

18. **Index 17 — [`StateQstoFat`](../services/core/model/stubbington/states.go:61).** Local [`QstoFat`](../services/core/model/stubbington/gut.go:240); \(F_s\); stomach fat, mg.
    \[\frac{dF_s}{dt}=-k_{eF}F_s.\]
    Parameter: \(k_{eF}\). Unconditional linear emptying; no glucose, circadian, or pyloric brake multiplier. Source: [`gut.go`](../services/core/model/stubbington/gut.go:480). No original counterpart.

19. **Index 18 — [`StateQgutFat`](../services/core/model/stubbington/states.go:62).** Local [`QgutFat`](../services/core/model/stubbington/gut.go:241); \(F_g\); duodenal fat signal/absorption pool, mg.
    \[\frac{dF_g}{dt}=k_{eF}F_s-k_{aF}F_g.\]
    Parameters: \(k_{eF},k_{aF}\). Unconditional; outflow drives relative FFA and mass drives saturating brake, but those are downstream uses. Source: [`gut.go`](../services/core/model/stubbington/gut.go:481). No original counterpart.

20. **Index 19 — [`StateQstoProt`](../services/core/model/stubbington/states.go:63).** Local [`QstoProt`](../services/core/model/stubbington/gut.go:244); \(P_s\); stomach protein mass, mg.
    \[\frac{dP_s}{dt}=-k_{eP}P_s.\]
    Parameter: \(k_{eP}\). Unconditional linear emptying; separate input jump and gastric composition brake downstream. Source: [`gut.go`](../services/core/model/stubbington/gut.go:492). No original counterpart.

21. **Index 20 — [`StateQgutProt`](../services/core/model/stubbington/states.go:64).** Local [`QgutProt`](../services/core/model/stubbington/gut.go:245); \(P_g\); intestinal dietary protein/amino-acid mass proxy, mg.
    \[\frac{dP_g}{dt}=k_{eP}P_s-k_{aP}P_g.\]
    Parameters: \(k_{eP},k_{aP}\). Unconditional. Source: [`gut.go`](../services/core/model/stubbington/gut.go:493). No original counterpart; loose analogue of the legacy repository protein input transit pool.

22. **Index 21 — [`StatePHepatic`](../services/core/model/stubbington/states.go:65).** Local [`PHepatic`](../services/core/model/stubbington/gut.go:246); \(P_h\); hepatic protein-GNG processing **glucose-equivalent** mass, mg.
    \[\frac{dP_h}{dt}=f_{PG}k_{aP}P_g-k_{p1}P_h.\]
    Parameters: \(f_{PG},k_{aP},k_{p1}\); fixed conversion fraction, no insulin/glucagon limitation. Unconditional. Source: [`gut.go`](../services/core/model/stubbington/gut.go:496). No original counterpart; legacy repository GNG chain analogue.

23. **Index 22 — [`StatePGlucose`](../services/core/model/stubbington/states.go:66).** Local [`PGlucose`](../services/core/model/stubbington/gut.go:247); \(P_r\); protein-derived glucose release pool, mg.
    \[\frac{dP_r}{dt}=k_{p1}P_h-k_{p2}P_r.\]
    Parameters: \(k_{p1},k_{p2}\); exit \(R_P=k_{p2}P_r/W\) bypasses portal extraction. Unconditional. Source: [`gut.go`](../services/core/model/stubbington/gut.go:498). No original counterpart; already analogous to legacy repository protein release stage.

24. **Index 23 — [`StateX`](../services/core/model/stubbington/states.go:73).** Local [`XGlut4`](../services/core/model/stubbington/disposal.go:178); \(X\); effective peripheral insulin-action/GLUT4 proxy, pmol/L above adaptive baseline.
    \[\frac{dX}{dt}=-p_2X+p_2[I-I_{b,a}]_+.\]
    Parameters: \(k_R,\mathrm{IAS},V_I\), action-rate cap 0.50/min, optional AMPK boost 0.4. Unconditional; exercise sensitivity defaults off. Source: [`disposal.go`](../services/core/model/stubbington/disposal.go:235). Direct original action-state analogue; **one-step**, with rectified adaptive input rather than fixed-basal signed input.

25. **Index 24 — [`StateXs`](../services/core/model/stubbington/states.go:74).** Local [`Xs`](../services/core/model/stubbington/disposal.go:179); \(X_s\); slow insulin-action/glycogen-synthase effect proxy, pmol/L above adaptive baseline.
    \[\frac{dX_s}{dt}=\begin{cases}-p_sX_s+p_s[I-I_{b,a}]_+&p_s>0,\\0&\text{otherwise}.\end{cases}\]
    Parameters: \(p_s,V_I\); \(\tau=100\) min at default. Fraction affects downstream mixing, **not** this derivative. Source: [`disposal.go`](../services/core/model/stubbington/disposal.go:250). No second peripheral action state in original Dalla Man; loose existing legacy extension; standard first-order delay is not itself novel.

26. **Index 25 — [`StateRup`](../services/core/model/stubbington/states.go:75).** Local [`Rup`](../services/core/model/stubbington/disposal.go:180); \(R\); fasting sensitivity multiplier, dimensionless.
    \[\frac{dR}{dt}=\begin{cases}(1.5-R)/180&\text{upregulation enabled},\ R_a<0.1,\ G\le180,\\(1-R)/60&\text{enabled otherwise},\\0&\text{disabled}.\end{cases}\]
    Parameters: B through \(R_a\), \(V_G\), targets 1/1.5, times 60/180 min. Disabled freezes the current multiplier; it does not force it to 1 in downstream disposal. Source: [`disposal.go`](../services/core/model/stubbington/disposal.go:261). No original counterpart; legacy repository same relaxation law with 2.0 target and no glycemic gate.

27. **Index 26 — [`StateXReceptor`](../services/core/model/stubbington/states.go:76).** No active local receptor variable; \(X_R\); **reserved, unused** receptor/Akt proxy, nominal pmol/L above basal.
    \[\frac{dX_R}{dt}=0.\]
    Parameters: none. Always identically zero, no enabling switch. Initialized to zero; restoration of a nonzero value remains constant and does not feed the metabolic RHS, though ancillary IOB/guard/diagnostic methods read it. Source: [`disposal.go`](../services/core/model/stubbington/disposal.go:247). **No active published counterpart and no implemented extra cascade stage.** Do not replace this equation with the two-stage equation in stale comments.

28. **Index 27 — [`StateGlycogen`](../services/core/model/stubbington/states.go:79).** Local [`Glycogen`](../services/core/model/stubbington/liver.go:173); \(Y_{state}\); hepatic glycogen glucose-equivalent store, mg/kg.
    \[
    D_Y=N_v-L_Y,\qquad \frac{dY_{state}}{dt}=\begin{cases}0&Y<1\land D_Y<0,\\0&Y\ge Y_{max}\land D_Y>0,\\D_Y&\text{otherwise},\end{cases}\quad Y=\max(0,Y_{state}).
    \]
    Parameters/modifiers: D liver store, NHGU and glycogenolysis, plus upstream A–C. Unconditional but boundary-gated. The boundary clamp suppresses the derivative, **not** the separately reported production/uptake fluxes. Source: [`liver.go`](../services/core/model/stubbington/liver.go:418). No explicit depletable store in Dalla Man 2007; materially different hepatic closure.

29. **Index 28 — [`StateSRGlucagon`](../services/core/model/stubbington/states.go:82).** Local [`SRGlucagon`](../services/core/model/stubbington/endocrine.go:119); \(S\); glucagon-driven hepatic stimulation proxy, **mg/kg/min**, not glucagon hormone concentration.
    \[
    \frac{dS}{dt}=s_g(r)\{k_{g1}[G_{thr}-G]_++k_{g2}[-\dot G-0.5]_+\}+M_g-k_{g3}S,
    \]
    \(s_g=1-0.95(r-1)/(r-1+5)\) for \(r>1\), otherwise 1; \(M_g=k_{g4}Q_c/(Q_c+5000)\) only if \(Q_c>100\) and \(k_{g4}>0\), otherwise 0. \(\dot G=\dot G_p/V_G\) is the **instantaneous full plasma RHS**, computed before endocrine derivatives. Parameters: glucagon coefficients/threshold, fixed reference, \(V_I,V_G\), and A–D through \(\dot G\). Unconditional: the central glucagon-response field is not checked. Source: [`endocrine.go`](../services/core/model/stubbington/endocrine.go:127). No direct 2007 counterpart; not proof of novelty versus later glucagon-enabled UVA versions.

30. **Index 29 — [`StateEpiEffect`](../services/core/model/stubbington/states.go:83).** Local [`EpiEffect`](../services/core/model/stubbington/endocrine.go:120); \(E_{epi}\); adrenal counterregulatory effect, dimensionless (claimed 0–1, **not enforced**).
    \[
    \frac{dE_{epi}}{dt}=s_e(r)\{k_{e1}[G_{thr}-G]_++k_{e2}[-\dot G-0.5]_+\}+5k_{e1}\mathbf1_{A>0.8}\frac{A-0.8}{0.2}-k_{ed}E_{epi}.
    \]
    \(s_e=1-0.50(r-1)/r\) for \(r>1\), otherwise 1. Parameters: epinephrine coefficients, glucagon threshold, reference and instantaneous-rate dependencies as entry 29, exercise threshold/scales. Unconditional. Source: [`endocrine.go`](../services/core/model/stubbington/endocrine.go:165). No original counterpart; same basic legacy extension plus anaerobic input and faithful instantaneous slope.

31. **Index 30 — [`StateGcgm`](../services/core/model/stubbington/states.go:86).** Local [`currentSensorBG`](../services/core/model/stubbington/sensor.go:60); \(G_{CGM}\); interstitial/sensor glucose, mg/dL.
    \[
    \frac{dG_{CGM}}{dt}=\frac{G_p/V_G-G_{CGM}}{\tau_{eff}},\quad
    \tau_{eff}=\max\{1,\tau_{CGM}+\mathbf1_{a_c>168}\,10\min(1.5,(a_c-168)/72)\}.
    \]
    Parameters: \(V_G,\tau_{CGM}\); sensor age \(a_c\) in h, 168/72 h and 10 min scales. Unconditional, no biofouling flag. Source: [`sensor.go`](../services/core/model/stubbington/sensor.go:39). No original metabolic 2007 ODE; standard first-order observation filter, already in repository baseline, not intrinsically novel.

32. **Index 31 — [`StateTEFGut`](../services/core/model/stubbington/states.go:89).** Local [`tefGut`](../services/core/model/stubbington/disposal.go:374); \(E_g\); queued thermic meal energy, kcal.
    \[\frac{dE_g}{dt}=\begin{cases}-0.012E_g&\chi_T,\\0&\neg\chi_T.\end{cases}\]
    Parameters: rate 0.012/min and TEF gain/reference/threshold defining \(\chi_T\). Meal jumps provide energy. Source: [`disposal.go`](../services/core/model/stubbington/disposal.go:378). No original counterpart; promotion of legacy runtime Euler energy pool.

33. **Index 32 — [`StateTEFActive`](../services/core/model/stubbington/states.go:90).** Local [`tefActive`](../services/core/model/stubbington/disposal.go:375); \(E_a\); active thermic energy proxy, kcal.
    \[\frac{dE_a}{dt}=\begin{cases}0.012E_g-0.004E_a&\chi_T,\\0&\neg\chi_T.\end{cases}\]
    Parameters: 0.012/0.004 per min, gain/reference/threshold defining gate; active state drives \(U_T\). Source: [`disposal.go`](../services/core/model/stubbington/disposal.go:382). No original counterpart; standard transit pair, already a legacy extension outside vector.

34. **Index 33 — [`StateSympPlasma`](../services/core/model/stubbington/states.go:93).** Local [`sympPlasma`](../services/core/model/stubbington/endocrine.go:205); \(P_s^{drug}\); systemic stimulant **amount**, mg, not concentration.
    \[\frac{dP_s^{drug}}{dt}=\begin{cases}J_{IR}+J_{XR}-k_{s,e}P_s^{drug}&\chi_S,\\0&\neg\chi_S.\end{cases}\]
    \(J_{IR}=k_{s,a}D_{IR}\) only if \(D_{IR}>0.001\); \(J_{XR}=k_{s,a}D_{XR}\) only if \(\theta\le0\) and \(D_{XR}>0.001\); otherwise each is zero. Parameters: PK rates, gain/withdrawal enabling gate. Unconditional allocation; disabled freezes drug rather than eliminating it. Source: [`endocrine.go`](../services/core/model/stubbington/endocrine.go:207). No original counterpart; proper-RK4 replacement of legacy runtime PK update.

35. **Index 34 — [`StateIpbAdapt`](../services/core/model/stubbington/states.go:103).** Local [`IpbAdapt`](../services/core/model/stubbington/disposal.go:204); \(I_{b,a}\); chronic adaptive action zero-point, pmol/L.
    \[\frac{dI_{b,a}}{dt}=\frac{I_p/V_I-I_{b,a}}{1440}.\]
    Parameters: \(V_I\), local rate 1/1440 per min. Unconditional, no 200-min adaptation in executable source. Source: [`disposal.go`](../services/core/model/stubbington/disposal.go:205). No original counterpart; standard adaptive-reference filter rather than explicit receptor number kinetics.

36. **Index 35 — [`StatePyloricBrake`](../services/core/model/stubbington/states.go:104).** Local [`actualBrakeStrength`](../services/core/model/stubbington/gut.go:347); \(B_p\); inertial gastric/pyloric brake strength, dimensionless.
    \[\frac{dB_p}{dt}=\frac{1-\{c_0+(1-c_0)0.20H\}j-B_p}{12}.\]
    Parameters: B physical brake coefficients and GI, local 12-min time constant. Unconditional, no range clamp. Source: [`gut.go`](../services/core/model/stubbington/gut.go:350). No original counterpart; replaces instantaneous algebraic gastric feedback with delayed effect state.

37. **Index 36 — [`StateGhrelin`](../services/core/model/stubbington/states.go:105).** Local [`Ghrelin`](../services/core/model/stubbington/gut.go:250); \(H\); fasting/satiety motility proxy, dimensionless.
    \[
    f_{sat}=\frac{M_d}{M_d+10000},\qquad \frac{dH}{dt}=\frac{1-f_{sat}-H}{120-90f_{sat}}.
    \]
    Parameters: digesting-mass half-saturation 10000 mg, 120/90 min times, B pool definitions. Unconditional; target 0–1 only for nonnegative masses. Source: [`gut.go`](../services/core/model/stubbington/gut.go:523). No original hormone state; generic saturation/relaxation proxy.

38. **Index 37 — [`StateSigma`](../services/core/model/stubbington/states.go:106).** Local [`sigma`](../services/core/model/stubbington/liver.go:364); \(\Sigma\); hepatic repletion persistence proxy, **mg/kg/min inferred**, not dimensionless if the ODE is interpreted literally.
    \[
    R_{ex}=[R_a-0.5]_+,\qquad \frac{d\Sigma}{dt}=\begin{cases}0.5(R_{ex}-\Sigma)&R_{ex}>\Sigma,\\-\Sigma/120&\text{otherwise}.\end{cases}
    \]
    Parameters: B \(R_a\), threshold 0.5 mg/kg/min, charge 0.5/min, decay 120 min; NHGU downstream gain 2 requires min. Unconditional. Source: [`liver.go`](../services/core/model/stubbington/liver.go:363). No original counterpart; different charging law from legacy runtime repletion accumulator.

39. **Index 38 — [`StateAMPK`](../services/core/model/stubbington/states.go:107).** Local [`ampk`](../services/core/model/stubbington/disposal.go:212); \(Z\); post-exercise sensitivity effect proxy, dimensionless, not a biochemical flux with measured units.
    \[\frac{dZ}{dt}=\begin{cases}0.5(A-Z)&A>Z,\\-Z/360&\text{otherwise}.\end{cases}\]
    Parameters: activity, charge 0.5/min, decay 360 min. **Derivative unconditional, feedback optional and off by default**; contraction uptake uses current activity, not this state. Source: [`disposal.go`](../services/core/model/stubbington/disposal.go:213). No original counterpart; default state is dynamically disconnected from metabolic RHS.

40. **Index 39 — [`StatePlasmaFFA`](../services/core/model/stubbington/states.go:108).** Local [`FFA`](../services/core/model/stubbington/gut.go:253); \(\Phi\); circulating FFA/substrate-competition **relative pool units**, physical mg/dL unconfirmed.
    \[
    \frac{d\Phi}{dt}=0.015k_{aF}F_g+10\mathbf1_{I_b^*>0\land I_d<I_b^*}\frac{I_b^*-I_d}{I_b^*}+1.5H-\frac{\Phi}{300/r_d},
    \]
    \(r_d=\operatorname{clip}(I_d/I_b^*;1,15)\) if the reference is positive, otherwise 1. Parameters: fat absorption, reference, conversion 0.015 relative units/mg, lipolysis 10/1.5 relative units/min, 300-min clearance and ratio cap 15. Unconditional even when MIIR feedback is off. Source: [`gut.go`](../services/core/model/stubbington/gut.go:534). No original explicit FFA state; empirical Randle proxy, not full lipid/ketone metabolism.

41. **Index 40 — [`StateSympXRTimer`](../services/core/model/stubbington/states.go:111).** Local [`sympXRTimer`](../services/core/model/stubbington/endocrine.go:209); \(\theta\); remaining delayed-release time, min.
    \[\frac{d\theta}{dt}=\begin{cases}-1&\chi_S\land\theta>0,\\0&\text{otherwise}.\end{cases}\]
    Parameters: sympathetic gate; XR dose reset 240 min. No pharmacological elimination; auxiliary event clock, not a physiological compartment. Source: [`endocrine.go`](../services/core/model/stubbington/endocrine.go:217). No original counterpart; legacy runtime timer promotion, nonsmooth event surface.

42. **Index 41 — [`StateSympGutXR`](../services/core/model/stubbington/states.go:112).** Local [`sympGutXR`](../services/core/model/stubbington/endocrine.go:210); \(D_{XR}\); delayed-release stimulant gut depot, mg.
    \[\frac{dD_{XR}}{dt}=\begin{cases}-k_{s,a}D_{XR}&\chi_S\land\theta\le0\land D_{XR}>0.001,\\0&\text{otherwise}.\end{cases}\]
    Parameters: oral absorption rate, gate, threshold 0.001 mg, timer. Source: [`endocrine.go`](../services/core/model/stubbington/endocrine.go:219). No original counterpart; standard delayed first-order absorption.

43. **Index 42 — [`StateSympGutIR`](../services/core/model/stubbington/states.go:113).** Local [`sympGutIR`](../services/core/model/stubbington/endocrine.go:211); \(D_{IR}\); immediate-release stimulant gut depot, mg.
    \[\frac{dD_{IR}}{dt}=\begin{cases}-k_{s,a}D_{IR}&\chi_S\land D_{IR}>0.001,\\0&\text{otherwise}.\end{cases}\]
    Parameters: oral absorption rate, gate, threshold 0.001 mg. Source: [`endocrine.go`](../services/core/model/stubbington/endocrine.go:227). No original counterpart; standard oral PK stage, legacy runtime analogue.

44. **Index 43 — [`StateQsto1_Antrum`](../services/core/model/stubbington/states.go:116).** Local [`Qsto1_Antrum`](../services/core/model/stubbington/gut.go:236); \(Q_a\); lower-stomach grinding pool, mg.
    \[\frac{dQ_a}{dt}=0.04(1+5H)Q_f-k_{gr}^*\min(Q_a,60000).\]
    Parameters/modifiers: B gastric grinding/environment, fundus rate and 60-g capacity cap. Unconditional. Source: [`gut.go`](../services/core/model/stubbington/gut.go:388). Extra compartment beyond original solid/liquid stomach pair; not an independent new rate-law family.

45. **Index 44 — [`StateQsto_LipidBound`](../services/core/model/stubbington/states.go:117).** Local [`Qsto_LipidBound`](../services/core/model/stubbington/gut.go:237); \(Q_b\); fat-trapped carbohydrate mass, mg.
    \[\frac{dQ_b}{dt}=\begin{cases}-k_{eF}Q_b&F_s>0,\\0&F_s\le0.\end{cases}\]
    Parameter: fat gastric rate; discrete trapped fraction \(\min(0.4,(\text{fat g}-20)/140)\) for fat above 20 g. Release enters fundus. Source: [`gut.go`](../services/core/model/stubbington/gut.go:379). No original counterpart; fat-coupled parallel delay reservoir.

46. **Index 45 — [`StateCortisol`](../services/core/model/stubbington/states.go:120).** Local [`cortisol`](../services/core/model/stubbington/endocrine.go:255); \(C\); insulin-deficiency stress effect proxy, dimensionless, not cortisol concentration.
    \[\frac{dC}{dt}=\begin{cases}(1-r-C)/\tau_{C+}&r<1,\\-C/\tau_{C-}&r\ge1.\end{cases}\]
    Parameters: fixed insulin reference/\(V_I\), up/down times 180/60 min; downstream gain \(g_C\) in D. Unconditional; gain zero would remove feedback, not this derivative. Source: [`endocrine.go`](../services/core/model/stubbington/endocrine.go:258). No original counterpart; **no ketone, pH, or DKA diagnostic state**.

47. **Index 46 — [`StateSympTolerance`](../services/core/model/stubbington/states.go:121).** Current state read directly; \(T_s\); delayed sympathetic tone/desensitization proxy, dimensionless.
    \[\frac{dT_s}{dt}=\begin{cases}(s-T_s)/\tau_s&\chi_S,\\0&\neg\chi_S,\end{cases}\qquad \tau_s=\begin{cases}\tau_{s,par}&\tau_{s,par}>0,\\240&\text{otherwise}.\end{cases}\]
    Parameters: tolerance time \(\tau_{s,par}\) is [`SympTolTau`](../services/core/model/stubbington/endocrine.go:243), dose reference and boost/withdrawal gate, D tone clipping. Enabled by default even with zero withdrawal gain; then tolerance has no EGP feedback. Source: [`endocrine.go`](../services/core/model/stubbington/endocrine.go:242). No original counterpart; low-pass effect is standard, delayed subtractive EGP coupling is the model-specific hypothesis.

## Parameter table

### Patient, glucose, insulin, and SC parameters

Values are the constructor's defaults in [`NewStubbingtonModel()`](../services/core/model/stubbington/core.go:140). Starred basal references differ from the original flat parameter after initialization. “1” means dimensionless.

| Go name / source | Math symbol | Units | Default or effective value | Role / qualification |
|---|---|---|---|---|
| [`BW`](../services/core/model/stubbington/core.go:150) | \(W\) | kg | caller's weight | No universal patient value |
| [`VG`](../services/core/model/stubbington/core.go:151) | \(V_G\) | dL/kg | 1.88 | NOT L/kg for mg/dL conversion |
| [`VI`](../services/core/model/stubbington/core.go:152) | \(V_I\) | L/kg | 0.05 | Insulin concentration conversion |
| [`Gpb`](../services/core/model/stubbington/core.go:153) | \(G_b\) | mg/dL | caller fasting anchor | Replay helper uses 110; not universal |
| [`Ipb`](../services/core/model/stubbington/core.go:154) | original \(I_b\) | pmol/L | 4.5 | Reference floor, not final subsystem reference |
| [`DisposalIpb`](../services/core/model/stubbington/core.go:671), subsystem [`Ipb`](../services/core/model/stubbington/core.go:672) | \(I_b^*\) | pmol/L | \(\max(4.5,I_{basal})\) | Computed from basal depot/plasma equilibrium; fixed until reinit |
| [`K1`](../services/core/model/stubbington/core.go:155), [`K2`](../services/core/model/stubbington/core.go:156) | \(k_1,k_2\) | min\(^{-1}\) | 0.065, 0.079 | Exchange; MITL modifies first |
| [`M1`](../services/core/model/stubbington/core.go:159), [`M2`](../services/core/model/stubbington/core.go:160) | \(m_1,m_2\) | min\(^{-1}\) | 0.190, 0.484 | Hepatic/systemic exchange |
| [`M4`](../services/core/model/stubbington/core.go:164) | \(m_4\) | min\(^{-1}\) | 0.099 | Peripheral clearance coefficient |
| [`M5`](../services/core/model/stubbington/core.go:165) | \(m_5\) | comment: min kg/pmol | 0.0304 | Unused HE calculation; implied dimensionless HE would instead require kg/pmol |
| [`M6`](../services/core/model/stubbington/core.go:166) | \(m_6=m_3\) | min\(^{-1}\), required by RHS | 0.6471 | Comment calls it extraction fraction; actual use is clearance rate |
| [`Ki`](../services/core/model/stubbington/core.go:167) | \(k_i\) | min\(^{-1}\) | 0.0079 | Each stage \(\tau=126.58\) min, not a 20–30-min two-stage delay |
| [`BaseKtr`](../services/core/model/stubbington/core.go:263), [`FiaspKtr`](../services/core/model/stubbington/core.go:264) | \(k_{tr},k_F\) | min\(^{-1}\) | 0.073, 0.16 | Interpolation, site/exercise/depot modifiers |
| [`Kn`](../services/core/model/stubbington/core.go:265) | \(k_n\) | min\(^{-1}\) | 0.01 | Proxy clearance, half-life 69.31 min, not comment's 14 min |
| [`KLymph`](../services/core/model/stubbington/core.go:266) | \(k_L\) | min\(^{-1}\) | 0.012 | Fallback same; \(\tau=83.33\) min, half-life 57.76 min |
| [`Kdeg`](../services/core/model/stubbington/core.go:267) | \(k_{deg}\) | min\(^{-1}\) | 0.003 | Multiplied by ghrelin/site factors |
| local [`KmIp`](../services/core/model/stubbington/insulin.go:260) | \(K_{I_p}\) | pmol/kg | \(2500V_I=125\) | 2500 pmol/L excess-insulin half-saturation |
| [`BasalRateUHr`](../services/core/model/stubbington/core.go:143) | \(b\) | U/h | caller | \(u=100b\) pmol/min, 1 U = 6000 pmol |
| [`AutoBasalGain`](../services/core/model/stubbington/core.go:42) | \(g_b\) | 1 | zero initially; tuning vector 1.5 | Controller disabled unless explicitly enabled |
| [`SiteAgeHours`](../services/core/model/stubbington/states.go:143), [`ActivityLevel`](../services/core/model/stubbington/states.go:140) | \(a_s,A\) | h, 1 | zero initially | External inputs; activity bounds not enforced by Stubbington setter |
| local [`monomerFraction`](../services/core/model/stubbington/insulin.go:165), [`fFast`](../services/core/model/stubbington/insulin.go:144), [`fSlow`](../services/core/model/stubbington/insulin.go:145) | \(f_m,f_f,f_s\) | 1 | 0.30/0.90/0.10 with default flags | Switch-dependent routing, see A |
| local [`deepFraction`](../services/core/model/stubbington/insulin.go:176) | \(f_D\) | 1 | threshold 18000 pmol, scale 42000 pmol, cap 0.25 | Continuous routing; not flag-gated |
| local [`depotSpeedFactor`](../services/core/model/stubbington/insulin.go:192) | \(v_D\) | 1 | coefficient 0.11/U, floor 0.55 | Threshold 3 U |
| local [`barrierPenalty`](../services/core/model/stubbington/insulin.go:120), [`immuneResponseModifier`](../services/core/model/stubbington/insulin.go:210) | \(b_s,m_s\) | 1 | 48/24 h, 0.40, cap 0.60; 24/48 h, cap 3 | A gives exact branches |
| local [`enzymaticClamp`](../services/core/model/stubbington/insulin.go:206) | \(1-0.50H\) | 1 | coefficient 0.50 | No range clamp |
| local [`transportLimit`](../services/core/model/stubbington/core.go:853) | MITL fraction | 1 | max 0.50; threshold 0.5, half-scale 0.75 mg/kg/min | Ungated in Stubbington |

### Gut and relative FFA parameters

| Go name / source | Symbol | Units | Default | Qualification |
|---|---|---|---|---|
| [`Kmax`](../services/core/model/stubbington/core.go:170), [`Kmin`](../services/core/model/stubbington/core.go:171), [`KGri`](../services/core/model/stubbington/core.go:176) | \(k_{max},k_{min},k_{gr}\) | min\(^{-1}\) | 0.0558, 0.008, 0.0558 | Brake-only emptying; no active double-tanh |
| [`B`](../services/core/model/stubbington/core.go:177), [`C`](../services/core/model/stubbington/core.go:178) | legacy \(b,c\) | 1 | 0.80, 0.13 | **Unused** in executable gastric law |
| [`D`](../services/core/model/stubbington/gut.go:63), [`CurrentMealDose`](../services/core/model/stubbington/gut.go:117) | legacy meal dose | mg | 0 before meals | Dose tracker updated, not used by active RHS |
| [`F`](../services/core/model/stubbington/core.go:179) | \(F_{bio}\) | 1 | 0.90 | Positive value used, else 0.90; code describes enterocyte loss, constructor comment calls it hepatic |
| [`BaseKabs`](../services/core/model/stubbington/core.go:180), effective [`Kabs`](../services/core/model/stubbington/core.go:316) | base/effective \(k_a\) | min\(^{-1}\) | 0.057 | Meal GI updates effective value |
| [`KPortal`](../services/core/model/stubbington/core.go:194) | \(k_v\) | min\(^{-1}\) | 0.30 | \(\tau=3.33\) min |
| [`FBaseExtract`](../services/core/model/stubbington/core.go:192), [`FInsulinExtract`](../services/core/model/stubbington/core.go:193) | unused extraction coefficients | 1 | 0.10, 0.20 | Extraction fixed to zero |
| [`KemptFat`](../services/core/model/stubbington/core.go:183), [`KabsFat`](../services/core/model/stubbington/core.go:184) | \(k_{eF},k_{aF}\) | min\(^{-1}\) | 0.008, 0.010 | Fat emptying/absorption |
| [`KemptProt`](../services/core/model/stubbington/core.go:185), [`KabsProt`](../services/core/model/stubbington/core.go:186) | \(k_{eP},k_{aP}\) | min\(^{-1}\) | 0.015, 0.010 | Protein emptying/absorption |
| [`ProteinGNGFraction`](../services/core/model/stubbington/core.go:187) | \(f_{PG}\) | glucose-equivalent mg/protein mg | 0.25 | Not 0.50 from stale comments |
| [`KProtGNG1`](../services/core/model/stubbington/core.go:188), [`KProtGNG2`](../services/core/model/stubbington/core.go:189) | \(k_{p1},k_{p2}\) | min\(^{-1}\) | 0.005, 0.004 | Dietary GNG stages |
| [`CCKHalfSat`](../services/core/model/stubbington/core.go:190), [`CCKMaxBrake`](../services/core/model/stubbington/core.go:191) | \(c_{50},c_{max}\) | mg, 1 | 3500, 0.55 | Fat brake threshold 100 mg; combined brake cap 0.65 |
| [`GIGastricBoost`](../services/core/model/stubbington/gut.go:79), [`FiberSlowing`](../services/core/model/stubbington/gut.go:124) | \(j,f_{fib}\) | 1 | stored 0 initially | Positive GI multiplier used else 1; slowing only if positive |
| local [`baseFundusTransit`](../services/core/model/stubbington/gut.go:365) | fundus base rate | min\(^{-1}\) | 0.04 | Ghrelin gain 5; full-fast rate 0.24/min, mean 4.17 min |
| local [`activeGrindingMass`](../services/core/model/stubbington/gut.go:371) | grinding mass cap | mg | 60000 | Constant cap, not smooth saturation |
| local [`maxFluxLimit`](../services/core/model/stubbington/gut.go:443) | \(J_{max}\) | mg/min | \(18W\) | 18 mg/kg/min capacity |
| local [`glycemicMotility`](../services/core/model/stubbington/gut.go:291) | \(g_G\) | 1 | slope 0.40/125 per mg/dL; anchor 100 mg/dL | Bounds 0.60, 1.35 |
| local [`gastricFatBrake`](../services/core/model/stubbington/gut.go:299), [`gastricProteinBrake`](../services/core/model/stubbington/gut.go:309) | \(c_F,c_P\) | 1 | reduction gains 0.50, fat half-mass 30 g | Protein denominator floor 10 mg |
| local [`carbBrake`](../services/core/model/stubbington/gut.go:267) | \(b_C\) | 1 | max 0.35, half-mass 30000 mg | Threshold 100 mg |
| local [`tauBrake`](../services/core/model/stubbington/gut.go:349) | brake time | min | 12 | No parameter field |
| local [`satietyFactor`](../services/core/model/stubbington/gut.go:524), [`tauGhrelin`](../services/core/model/stubbington/gut.go:526) | \(f_{sat},\tau_H\) | 1, min | half-mass 10000 mg; 120–90\(f_{sat}\) min | Continuous Hill exponent 1, no explicit hormone concentration |
| local [`lipolysis`](../services/core/model/stubbington/gut.go:534) | relative lipolysis rate | relative units/min | deficiency gain 10, fasting gain 1.5 | Physical units unresolved |
| local [`clearanceTau`](../services/core/model/stubbington/gut.go:562) | \(\tau_\Phi\) | min | 300/ratio, ratio clipped 1–15 | Relative FFA initial value 450 |
| coefficient in [`dFFAdt`](../services/core/model/stubbington/gut.go:566) | fat-to-FFA conversion | relative units/mg | 0.015 | Empirical scaling, no concentration volume |
| [`CircadianGastricFactor()`](../services/core/model/stubbington/modifiers.go:34) | \(c_g\) | 1 | amplitude 0.20, nadir 20 h | 24-h period; factor 0.8–1 |

### Disposal, liver, endocrine, sensor, and thermic parameters

| Go name / source | Symbol | Units | Default | Qualification |
|---|---|---|---|---|
| [`VmMuscle`](../services/core/model/stubbington/core.go:231), [`VmAdipose`](../services/core/model/stubbington/core.go:238) | \(v_{M0},v_{A0}\) | mg/kg/min | 0.40, 0.08 | Basal Vmax, not fully insulin-controlled |
| [`VmxMuscle`](../services/core/model/stubbington/core.go:235), [`VmxAdipose`](../services/core/model/stubbington/core.go:239) | \(v_{xM},v_{xA}\) | mg/kg/min per pmol/L | 0.062, 0.014 | Multiply by ISM and hard-coded mass scales |
| [`KmMuscle`](../services/core/model/stubbington/core.go:236), [`KmAdipose`](../services/core/model/stubbington/core.go:240) | \(K_M,K_A\) | mg/kg | 225.59, 250 | Tissue pool units, not mg/dL |
| local [`KmGlut1`](../services/core/model/stubbington/disposal.go:332) | basal muscle half-mass | mg/kg | 150 | Distinct from muscle GLUT4 Km |
| [`Fcns`](../services/core/model/stubbington/core.go:244) | \(f_{CNS}\) | mg/kg/min | 1 | Constant, no hypoglycemic attenuation |
| [`KReceptor`](../services/core/model/stubbington/core.go:250), [`KGlut4`](../services/core/model/stubbington/core.go:252) | \(k_R\), unused \(k_G\) | min\(^{-1}\) | 0.055, 0.05 | Both IAS-scaled in wiring; **only first is used** |
| [`P2U_slow`](../services/core/model/stubbington/core.go:253), [`FracSlow`](../services/core/model/stubbington/core.go:254) | \(p_s,f_s^X\) | min\(^{-1}\), 1 | 0.010, 0.15 | Parallel delay, no slow-action boolean in this model |
| [`Kx`](../services/core/model/stubbington/core.go:255) | \(K_x\) | pmol/L | 0 | Action saturation disabled when 0 |
| [`SG`](../services/core/model/stubbington/core.go:257) | \(S_G\) | min\(^{-1}\) | 0 | NIMGU inactive by default; half-mass 150 mg/kg if enabled |
| [`VmExercise`](../services/core/model/stubbington/core.go:259), [`KmExercise`](../services/core/model/stubbington/core.go:260) | \(v_E,K_E\) | mg/kg/min, mg/kg | 2.5, 200 | Substrate is plasma, sink assigned to tissue |
| [`TEFGain`](../services/core/model/stubbington/core.go:293), [`TEFRef`](../services/core/model/stubbington/core.go:294) | \(g_T,E_{ref}\) | mg/kg/min, kcal | 0.10, 17 | No calorimetric energy conservation constraint |
| local [`tefKa`](../services/core/model/stubbington/disposal.go:379), [`tefKe`](../services/core/model/stubbington/disposal.go:380) | thermic rates | min\(^{-1}\) | 0.012, 0.004 | Gate threshold 0.01 kcal |
| local [`KAdaptDisposal`](../services/core/model/stubbington/disposal.go:205) | adaptation rate | min\(^{-1}\) | 1/1440 | 24-h time constant |
| local [`targetRup`](../services/core/model/stubbington/disposal.go:262), [`tauRup`](../services/core/model/stubbington/disposal.go:263) | receptor target/time | 1, min | 1.5/180 fasted, 1/60 otherwise | Thresholds Ra 0.1 mg/kg/min, G 180 mg/dL |
| [`StateAMPK`](../services/core/model/stubbington/disposal.go:214) coefficients | AMPK charge/decay | min\(^{-1}\), min | 0.5, 360 | Equality selects decay branch |
| [`ExerciseP2UBoostFactor()`](../services/core/model/stubbington/modifiers.go:137), [`ExerciseSCBloodFlowFactor()`](../services/core/model/stubbington/modifiers.go:115) | exercise multipliers | 1 | 1+0.4Z; 1+A | No upper clamping by helpers |
| [`CircadianInsulinSensFactor()`](../services/core/model/stubbington/modifiers.go:61) | \(c_I\) | 1 | peak 20 h, amplitude 0.10 | Actual caller differs from helper comments |
| local [`randleBrake`](../services/core/model/stubbington/disposal.go:320) | \(r_F\) | 1 | threshold 450, half-excess 600 relative FFA units, max reduction 0.35 | Muscle capacity only |
| local [`userMuscleKg`](../services/core/model/stubbington/disposal.go:299), [`userAdiposeKg`](../services/core/model/stubbington/disposal.go:300) | tissue scales | kg | 28.1; 0.26W | Reference fractions 0.40 muscle, 0.20 adipose at 70 kg |
| [`VmaxGlycogenolysis`](../services/core/model/stubbington/core.go:201), [`VmaxGNG`](../services/core/model/stubbington/core.go:209) | \(V_Y,V_N\) | mg/kg/min | 1.17, 0.433 | Both EGP-scaled; calibration comments are not independent measurements |
| [`KmGlycogen`](../services/core/model/stubbington/core.go:202) | \(K_Y\) | mg/kg | 400 | Store saturation |
| [`KGlycInsulin`](../services/core/model/stubbington/core.go:203), [`KGNGInsulin`](../services/core/model/stubbington/core.go:210) | \(k_{YI},k_{NI}\) | L/pmol | 0.02, 0.001 | Both denominators linear, **not squared Hill** |
| [`KGlycGlucagon`](../services/core/model/stubbington/core.go:205), [`KGNGGlucagon`](../services/core/model/stubbington/core.go:211) | \(g_g,g_n\) | 1 | 2.0, 0.8 | Saturating gains |
| [`KmGlucagonGlyc`](../services/core/model/stubbington/core.go:206) | \(K_S\) | mg/kg/min, inferred | 1 | Same units as stimulation proxy; threshold 0.01 |
| [`GlycogenMax`](../services/core/model/stubbington/core.go:212), [`GlycogenFasting`](../services/core/model/stubbington/core.go:213) | \(Y_{max},Y_b\) | mg/kg | 1500, 900 | Initialization not true stationary fasting glycogen |
| [`VmaxNHGU`](../services/core/model/stubbington/core.go:220), [`KmNHGUPortal`](../services/core/model/stubbington/core.go:221) | \(V_v,K_v\) | mg/kg/min, mg/kg | 1.8, 15 | NHGU rate cap 5 mg/kg/min |
| [`KNHGUInsulin`](../services/core/model/stubbington/core.go:222) | \(g_v\) | 1 | 1.0 | NHGU above-basal activation |
| [`SympNHGUInhib`](../services/core/model/stubbington/liver.go:157) | \(g_{vS}\) | 1 | 0 | Optional tuning element 19, not active by default |
| [`SympEGPGain`](../services/core/model/stubbington/liver.go:156) | unused | 1 nominal | 0 | Not used in liver RHS |
| [`RenalThreshold`](../services/core/model/stubbington/core.go:222), wired [`RenalSlope`](../services/core/model/stubbington/core.go:357) | \(G_R,k_R^{renal}\) | mg/dL; mg/kg/min per mg/dL | 200; 0.0005\(V_G\)=0.00094 | Threshold-tuning multiplier available |
| local [`kp2T1D`](../services/core/model/stubbington/liver.go:319) | hepatic glucose-effectiveness rate | min\(^{-1}\) | 0.0007 | Below-anchor relief cap 0.3 mg/kg/min |
| [`EGPOffset`](../services/core/model/stubbington/core.go:41) | \(\Delta_{EGP}\) | mg/kg/min | 0 initially | External adapted correction, local exponential time scale 60 min |
| [`StateSigma`](../services/core/model/stubbington/liver.go:370) coefficients | repletion rates | min\(^{-1}\), min | 0.5, 120 | Threshold 0.5 mg/kg/min; NHGU concentration proxy gain 2 min inferred |
| local [`liverResponse`](../services/core/model/stubbington/liver.go:452), [`insulinSuppression`](../services/core/model/stubbington/liver.go:454) | FPIA rate/gate | mg/kg/min, 1 | max 0.25; Ra half-scale 3 mg/kg/min; X half-scale 50 pmol/L | BG gate 70/100/130/200 mg/dL |
| [`Kg1`](../services/core/model/stubbington/core.go:273) | \(k_{g1}\) | dL/(kg min\(^2\)), inferred | 0.01 | Static depth stimulus into rate-valued state |
| [`Kg2`](../services/core/model/stubbington/core.go:274) | \(k_{g2}\) | dL/(kg min), inferred | 0.05 constructor; 0.02 neutral tuning | Rate stimulus; dead zone 0.5 mg/dL/min |
| [`Kg3`](../services/core/model/stubbington/core.go:275) | \(k_{g3}\) | min\(^{-1}\) | 0.10 | Clearance |
| [`Kg4`](../services/core/model/stubbington/core.go:276) | \(k_{g4}\) | mg/kg/min\(^2\), inferred | 0.05 constructor; 0 neutral tuning | Meal drive half-mass 5000 mg; threshold 100 mg |
| [`BGThresholdGlucagon`](../services/core/model/stubbington/core.go:277) | \(G_{thr}\) | mg/dL | 80 | Also epinephrine threshold |
| [`KEpi1`](../services/core/model/stubbington/core.go:279), [`KEpi2`](../services/core/model/stubbington/core.go:280) | \(k_{e1},k_{e2}\) | dL/(mg min); dL/mg, inferred | 0.005, 0.01 | Anaerobic gain 5 requires mg/dL-equivalent scaling |
| [`KEpiDecay`](../services/core/model/stubbington/core.go:281) | \(k_{ed}\) | min\(^{-1}\) | 0.015 | Effect time constant 66.67 min |
| [`KEpiEGP`](../services/core/model/stubbington/core.go:282), [`EpiIR`](../services/core/model/stubbington/core.go:283) | nominal EGP/IR coefficients | mg/kg/min, 1 | 1.5, 0.25 | Stored/wired but actual liver/disposal use **hard-coded** 1.5/0.25 |
| [`CortisolTauUp`](../services/core/model/stubbington/core.go:285), [`CortisolTauDown`](../services/core/model/stubbington/core.go:286), [`CortisolGain`](../services/core/model/stubbington/core.go:287) | \(\tau_{C+},\tau_{C-},g_C\) | min, min, 1 | 180, 60, 1 | EGP multiplication only if resulting multiplier >1 |
| [`SympKa`](../services/core/model/stubbington/core.go:388), [`SympKe`](../services/core/model/stubbington/core.go:389) | \(k_{s,a},k_{s,e}\) | min\(^{-1}\) | 0.01167, 0.00105 | 0.7002/h, 0.063/h; elimination half-life 660.14 min |
| [`SympGain`](../services/core/model/stubbington/core.go:390), [`SympWithdrawGain`](../services/core/model/stubbington/core.go:391) | \(g_s,g_w\) | 1 | 0.15, 0 | Withdrawal not active by default |
| [`SympTolTau`](../services/core/model/stubbington/core.go:392), [`SympDoseRef`](../services/core/model/stubbington/core.go:393) | \(\tau_s,D_{ref}\) | min, mg | 240, 20 | Tone denominator 0.5\(D_{ref}\), upper tone 1.5, boost bounds 0.35–2 |
| [`StateSympXRTimer`](../services/core/model/stubbington/core.go:1027) reset / absorption thresholds | XR delay / residual | min, mg | 240; 0.001 | Latest XR dose resets one common timer |
| [`TauCGM`](../services/core/model/stubbington/core.go:292), [`SensorAgeHours`](../services/core/model/stubbington/states.go:144) | \(\tau_{CGM},a_c\) | min, h | 8; age zero initially | Age thresholds 168/72 h, added lag 10 min × factor up to 1.5; lower lag 1 min |
| local [`maxImpairment`](../services/core/model/stubbington/disposal.go:404), [`epiIR`](../services/core/model/stubbington/disposal.go:418) | disposal reductions | 1 | 0.15; 0.25 | Toxicity above 180 mg/dL, scale 120; epi above 0.01 |

### Effective tuning and feature configuration

The neutral 20-element tuning vector is read from [`DefaultStubbingtonParams()`](../services/core/optimizer/map_system_id.go:77); its values are not identical to the raw constructor. Mappings are executable in [`ApplyTuning()`](../services/core/model/stubbington/core.go:1090). No live patient fitted parameter vector was loaded in this audit.

| Vector index / Go target | Neutral value | Effective mapping / units |
|---|---:|---|
| 0 — [`ISM`](../services/core/model/stubbington/core.go:1099) | 1 | Dimensionless scaling of both tissue Vmx; hepatic suppression coefficients independent |
| 1 — [`GER`](../services/core/model/stubbington/core.go:1103) | 1 | Multiplies Kmax/Kmin/KGri; not fundus rate or absorption rate |
| 2 — [`EGP`](../services/core/model/stubbington/core.go:1109) | 1 | Multiplies both liver production Vmax values at wiring |
| 3 — [`IAS`](../services/core/model/stubbington/core.go:1115) | 1 | Multiplies receptor and unused GLUT4 rates; only receptor scaling affects RHS |
| 4 — [`Bio`](../services/core/model/stubbington/core.go:1122) | 1 | Stored, **no effect** on meals or RHS |
| 5 — compatibility fasting decay | 0 | Explicitly unused; [`core.go`](../services/core/model/stubbington/core.go:1157) |
| 6 — fat delay | 1 | Multiplies effective gut fat absorption rate, not gastric emptying; [`core.go`](../services/core/model/stubbington/core.go:1166) |
| 7 — protein delay | 1 | Multiplies effective protein absorption rate; [`core.go`](../services/core/model/stubbington/core.go:1171) |
| 8 — [`AutoBasalGain`](../services/core/model/stubbington/core.go:1176) | 1.5 | No effect while auto-basal boolean is false |
| 9 — glucose volume multiplier | 1 | Multiplies VG and inversely rescales K1 against reference 1.88; [`core.go`](../services/core/model/stubbington/core.go:1127) |
| 10 — [`Kg1`](../services/core/model/stubbington/core.go:1181) | 0.01 | Direct replacement, units above |
| 11 — [`Kg2`](../services/core/model/stubbington/core.go:1186) | 0.02 | Direct replacement of constructor 0.05 |
| 12 — [`Kg4`](../services/core/model/stubbington/core.go:1191) | 0 | Direct replacement of constructor 0.05, eliminates meal glucagon drive |
| 13 — sensor lag multiplier | 1 | Multiplies subsystem TauCGM; [`core.go`](../services/core/model/stubbington/core.go:1196) |
| 14 — [`SympGain`](../services/core/model/stubbington/core.go:1201) | 0.15 | Direct sympathetic boost gain |
| 15 — compatibility Km multiplier | 1 | Explicit no-op; [`core.go`](../services/core/model/stubbington/core.go:1219) |
| 16 — [`KtrMultiplier`](../services/core/model/stubbington/core.go:1137) | 1 | Multiplies both SC base/Fiasp transit rates |
| 17 — renal threshold multiplier | 1 | Sets threshold to 200 times multiplier; [`core.go`](../services/core/model/stubbington/core.go:1144) |
| 18 — [`SympWithdrawGain`](../services/core/model/stubbington/core.go:1207) | 0 | Direct subtractive tolerance gain |
| 19 — [`SympNHGUInhib`](../services/core/model/stubbington/core.go:1212) | 0 | Direct NHGU inhibition gain |

MAP priors/bounds, not fitted values: [`map_system_id.go`](../services/core/optimizer/map_system_id.go:30) defines ISM prior 1, SD 0.40, bounds 0.35–3; GER 1/0.30/0.5–2; EGP 1/0.25/0.5–1.8; SC speed 1/0.25/0.5–1.8. Five-dimensional fit adds sympathetic gain 0.15/0.12/0–0.5; six-dimensional fit uses sympathetic gain 0.15/0.15/0–0.6 and withdrawal 0.20/0.20/0–0.8. Priors and a synthetically recoverable compact subspace do not identify all physiological constants.

| Relevant switch / source | Constructor default | Exact scope |
|---|---|---|
| [`EnableNiacinamide`](../services/core/model/stubbington/core.go:333) | true | Controls monomer routing and niacinamide acceleration; proxy ODE remains |
| [`EnableDualPathway`](../services/core/model/stubbington/core.go:334) | true | Controls T3 fast/slow split, not all deep input |
| [`EnableDepotPenalty`](../services/core/model/stubbington/core.go:342) | false | Opt-in speed penalty and bolus deep routing, not continuous deep split |
| [`EnableExerciseSCBloodFlow`](../services/core/model/stubbington/core.go:336) | true | SC transit activity multiplier |
| [`EnableDynamicGI`](../services/core/model/stubbington/core.go:325), [`EnableCircadianGastric`](../services/core/model/stubbington/core.go:325) | true, true | Meal coefficient update; gastric circadian rate factor |
| [`EnableFastingReceptorUpReg`](../services/core/model/stubbington/core.go:371) | true | R derivative only, not use of frozen R |
| [`EnableExerciseContractionUptake`](../services/core/model/stubbington/core.go:372) | true | Algebraic activity uptake |
| [`EnableExerciseInsulinSens`](../services/core/model/stubbington/disposal.go:147) | **false**, omitted by wiring | AMPK feedback only; AMPK derivative still runs |
| [`EnableCircadianInsulinSens`](../services/core/model/stubbington/core.go:373) | true | Tissue insulin-dependent capacities |
| [`EnableGlucoseToxicity`](../services/core/model/stubbington/core.go:374), [`EnableMIIR`](../services/core/model/stubbington/core.go:375) | false, true | Algebraic disposal reductions only |
| [`EnableFPIA`](../services/core/model/stubbington/core.go:353) | true | Extra plasma source |
| [`EnableMITL`](../services/core/model/stubbington/core.go:154) | true | Guards meal-induced transport limitation (`effectiveK1`) during elevated gut `Ra` in [`EquationsInto()`](../services/core/model/stubbington/core.go:912) |
| [`EnableSympathetic`](../services/core/model/stubbington/core.go:387) | true | Five PK/timer/tolerance derivatives, additionally requires positive gain |
| [`EnableAutoBasal`](../services/core/model/stubbington/core.go:43) | false | External delivery controller, not endogenous physiology |
| [`EnableGlucagonResponse`](../services/core/model/stubbington/core.go:146) | true but **unused by Stubbington RHS** | Setting false does not disable glucagon/epi |

The independent legacy [`FeatureFlags`](../services/core/model/feature_flags.go:9) belongs to the repository UVA model, **not the 47-state struct**. [`AllFeaturesEnabled()`](../services/core/model/feature_flags.go:66) actually disables slow action, hepatic uptake, toxicity, MITL, extraction, NIMGU, protein GNG, and reactive basal. Those legacy switches must not be applied to this inventory or assumed to generate equivalent Stubbington ablations. Rewiring reconstructs subsystem structs and resets their switches to the defaults above.

## Discrete inputs and initialization required to reproduce the ODEs

- Meals: [`AddMeal()`](../services/core/model/stubbington/gut.go:138) routes complex carbs \(c=\max(0,\text{carbs}-\text{sugars})\) in grams; trapped fraction \(f_b=0\) for fat \(\le20\) g, otherwise \(\min(0.4,(\text{fat}-20)/140)\). Jumps: \(Q_f\leftarrow Q_f+1000c(1-f_b)\), \(Q_b\leftarrow Q_b+1000cf_b\), \(Q_l\leftarrow Q_l+1000\text{sugars}\), \(F_s\leftarrow F_s+1000\text{fat}\), \(P_s\leftarrow P_s+1000\text{protein}\). No mass scaling by the unused bio multiplier. TEF jump \(E_g\leftarrow E_g+4(0.25)\text{protein}+4(0.075)\text{carbs}+9(0.015)\text{fat}\), kcal. Updates GI/fiber and an unused meal-dose tracker; central wrapper resets meal time and EGP offset. There is no continuous dietary input term in these RHS entries.
- Insulin bolus: [`AddInsulin()`](../services/core/model/stubbington/core.go:728) converts units to \(B_I=6000U\). With depot penalty enabled and post-injection depot \(D_{post}>18000\), bolus deep fraction \(f_{Db}=\operatorname{clip}((D_{post}-18000)/120000;0,0.35)\), otherwise 0. With niacinamide: add \(0.30B_I\) to \(T_4\), \(0.70B_I(1-f_{Db})\) to \(T_1\), \(0.70B_If_{Db}\) to \(T_L\); without it add \(B_I(1-f_{Db})\) to \(T_1\) and \(B_If_{Db}\) to \(T_L\). **Always** add \(B_I\) to \(N\). Bolus split differs from continuous basal split in both scale and cap.
- Stimulant dose: [`AddStimulantDose()`](../services/core/model/stubbington/core.go:1021) adds the entire dose to IR for an IR formulation; XR adds half each to IR/XR and resets the common timer to 240 min, even if older XR doses remain. No dose-specific delay queue.
- Initial conditions: [`InitializeFastingState()`](../services/core/model/stubbington/core.go:568) sets glucose from anchor, insulin/depot from an approximate basal equilibrium, both delay states to actual basal insulin concentration, action states to zero, receptor multiplier 1, glycogen 900 mg/kg, sensor at fasting anchor, adaptive reference to effective basal, ghrelin 1, FFA 450. Other newly allocated states start zero. Basal reference is synchronized across insulin/gut/liver and the central disposal reference; it is not updated when a new basal rate is set. Depot initialization ignores the continuous deep split/speed penalty and site-age modifiers; it is exact only in the intended fresh-site/small-depot regime. This is **not** a stationary solution of the entire coupled system.
- Assimilation/alignment methods can jump glucose/sensor states outside the ODEs; the “exact derivative preservation” claim in [`AlignToSensor()`](../services/core/model/stubbington/core.go:968) only preserves the linear exchange expression, not nonlinear tissue disposal or MITL-dependent exchange.

## UVA/Padova comparison table

**Scope and honesty.** “2007” means Dalla Man, Rizza, Cobelli, *Meal Simulation Model of the Glucose-Insulin System*, IEEE TBME 54:1740–1749; “later SC” means the T1D insulin-delivery adaptation, not a state claimed present in the original healthy/T2D meal model. Dalla Man et al. 2014, JDST 8:26–34, is a different comparison target that includes later counterregulatory developments; absence from 2007 is **not** absence from all UVA/Padova versions. The repository contains neither a checked primary-paper equation transcription nor the official UVA simulator; precise primary-paper numbering/version differences require verification by the LaTeX writer. This table is structural correspondence, not an exhaustive novelty search.

Repository baseline audit: [`NewBaselineUvaPadovaModel()`](../services/core/model/uva_padova.go:458) disables the legacy switches but initialization replaces its initial 24-slot allocation with a **16-slot** vector; the enabled legacy variant has **27 slots**, not 14. Both counts are explicit in [`InitializeFastingState()`](../services/core/model/uva_padova.go:1387) and the [`RHS return vectors`](../services/core/model/uva_padova.go:2943). Baseline includes reserved glycogen-deficit/glucagon/receptor coordinates and an ancillary CGM filter. Inherited equations include plasma/tissue glucose, liver/plasma insulin, the two insulin delays, and first-order action. Its label “unmodified” is not sufficient evidence of exact published behavior: the shared emptying law fixes a 0.13 terminal fraction, basal initialization recalculates hepatic output, the legacy two-pool branch applies a large-depot penalty unconditionally, and negative insulin action invokes an exponential disposal floor. The extended variant also mutates runtime TEF/PK/previous-BG state during RK stages. **Do not use those implementation errors or optional extensions as evidence that official UVA/Padova lacks the corresponding physiology.**

Classification: **D** direct published-state counterpart; **L** loose physiological analogue without one-to-one original state; **N** no original 2007 state. “N” does not assert that the mathematical pattern is novel. Last column identifies reuse versus structural change within this repository.

| Inventory no. / index | Suggested state | 2007 class and counterpart | Structural difference / novelty qualification | Repository counterpart |
|---|---|---|---|---|
| 1 / 0 | \(G_p\) | D: plasma glucose | Same exchange backbone; replaced dual-source EGP, delayed portal input, NHGU, FPIA, MITL and renal closures | Legacy 0; [`core assembly`](../services/core/model/uva_padova.go:2845) |
| 2 / 1 | \(G_t\) | D: tissue glucose | Same pool topology; tissue-specific algebraic disposal, not extra tissue pools | Legacy 1; same assembly |
| 3 / 2 | \(I_p\) | D: plasma insulin | Saturable excess clearance and new SC input; endogenous secretion absent | Legacy 2, linear clearance; [`insulin kinetics`](../services/core/model/uva_padova.go:1973) |
| 4 / 3 | \(I_l\) | D: liver insulin | Same implemented linear exchange/clearance form; mostly parameter change, absent secretion | Legacy 3; same kinetics |
| 5 / 4 | \(T_1\) | L: later SC depot, not 2007 ODE | First of three dissociation stages; degradation/site/depot factors | Legacy 7; modified routing |
| 6 / 5 | \(T_2\) | L: later SC transit | Extra dissociation stages vs two-pool adaptation; ordinary transit kinetics | Legacy 8 |
| 7 / 6 | \(T_3\) | L: later SC transit | Third hexamer stage exits to plasma/lymph rather than monomer chain | Legacy 17 |
| 8 / 7 | \(T_4\) | L: later SC absorption | Parallel monomer chain input, not serial T3 output | Legacy 18 had T3-fed input |
| 9 / 8 | \(T_5\) | L: later SC absorption | Terminal monomer route, first-order kinetics | Legacy 19 |
| 10 / 9 | \(T_L\) | N | Explicit deep/lymph route; ordinary compartment kinetics | Legacy 23; [`SC chain`](../services/core/model/uva_padova.go:1939) |
| 11 / 10 | \(N\) | N | Formulation proxy affects SC rate; no actual niacinamide stoichiometry | Legacy 16, same proxy pattern |
| 12 / 11 | \(I_1\) | D: first hepatic delay | Essentially unchanged ODE and default rate | Legacy 10; [`delays`](../services/core/model/uva_padova.go:2052) |
| 13 / 12 | \(I_d\) | D: second hepatic delay | Essentially unchanged ODE; changed downstream use | Legacy 11 |
| 14 / 13 | \(Q_f\) | D: solid stomach | New fundus/antrum split and lipid inflow; ordinary transit | Legacy 4 had direct grinding |
| 15 / 14 | \(Q_l\) | D: liquid stomach | Inertial brake-only rate replaces published double-tanh emptying | Legacy 5; [`gastric law`](../services/core/model/uva_padova.go:1748) |
| 16 / 15 | \(Q_c\) | D: intestinal glucose | Michaelis–Menten-type capped flux replaces linear outflow; capacity hypothesis | Legacy 6, linear absorption |
| 17 / 16 | \(P_v\) | N | Extra meal-derived portal transit; separate NHGU sink rather than dynamic extraction fraction | Legacy 24; [`portal`](../services/core/model/uva_padova.go:2738) |
| 18 / 17 | \(F_s\) | N | Separate dietary fat stomach dynamics | No legacy ODE; macros formerly algebraic modifiers |
| 19 / 18 | \(F_g\) | N | Duodenal fat determines CCK-like brake and FFA input | No legacy fat ODE |
| 20 / 19 | \(P_s\) | N | Explicit protein gastric transit | No legacy stomach protein ODE |
| 21 / 20 | \(P_g\) | N | Explicit intestinal protein transit before conversion | Loose legacy P1 at 20 |
| 22 / 21 | \(P_h\) | N | Dietary conversion chain, not generic endogenous GNG substrate balance | Loose legacy P2 at 21 |
| 23 / 22 | \(P_r\) | N | Dietary glucose release bypasses portal | Loose legacy P3 at 22; [`GNG chain`](../services/core/model/uva_padova.go:1790) |
| 24 / 23 | \(X\) | D: peripheral insulin action | Same one-step filter family; rectified adaptive reference and optional exercise | Legacy 9; [`action`](../services/core/model/uva_padova.go:2039) |
| 25 / 24 | \(X_s\) | L: delayed insulin effects | Additional parallel first-order action; not novel mathematical law | Legacy optional 26 |
| 26 / 25 | \(R\) | N | Nutrient/BG-gated receptor multiplier, empiric targets | Legacy 15, different target/gate |
| 27 / 26 | \(X_R\) | N: **inactive placeholder** | Zero RHS; no extra implemented receptor stage or novelty | No legacy stage |
| 28 / 27 | \(Y\) | N: glycogen not explicit | Depletable store, saturable production and capacity-dependent NHGU; real structural difference | Legacy index 12 deficit has zero RHS; not equivalent |
| 29 / 28 | \(S\) | N in 2007; L to later glucagon counterregulation | Stimulation-rate proxy, not plasma glucagon kinetics; later UVA versions must be considered | Legacy 14; instantaneous slope and different suppression half-scale |
| 30 / 29 | \(E_{epi}\) | N | Adrenal effect and anaerobic input, no concentration kinetics | Legacy 25; [`epi law`](../services/core/model/uva_padova.go:2894) |
| 31 / 30 | \(G_{CGM}\) | N in original metabolic model | Standard observation filter plus age-dependent lag; not metabolic novelty | Legacy/baseline 13; [`sensor`](../services/core/model/uva_padova.go:2849) |
| 32 / 31 | \(E_g\) | N | Standard thermic transit, promoted into RK vector | Runtime legacy TEFGut, not vector |
| 33 / 32 | \(E_a\) | N | Standard thermic effect stage, updated safely by RK4 | Runtime legacy TEFActive; [`Euler TEF`](../services/core/model/uva_padova.go:2541) |
| 34 / 33 | \(P_s^{drug}\) | N | Standard oral PK with EGP coupling; drug-specific hypothesis | Runtime legacy plasma; [`Euler PK`](../services/core/model/uva_padova.go:2078) |
| 35 / 34 | \(I_{b,a}\) | N | Adaptive zero-point filter; prevents persistent basal action in disposal | No legacy ODE |
| 36 / 35 | \(B_p\) | N | Explicit brake latency rather than direct instantaneous gastric modulation | Legacy algebraic brakes |
| 37 / 36 | \(H\) | N | Satiety-based relaxation proxy, no ghrelin concentration measurements | Legacy time-since-meal modifier only |
| 38 / 37 | \(\Sigma\) | N | Asymmetric peak-following memory, not explicit biochemical glycogen synthesis | Runtime legacy repletion signal, different ODE/Euler law |
| 39 / 38 | \(Z\) | N | Exercise persistence state; **no default feedback**, so not default metabolic novelty | Legacy instantaneous activity |
| 40 / 39 | \(\Phi\) | N | Empirical explicit FFA pool with delayed-insulin clearance and substrate competition | Legacy resistance proxies, no FFA ODE |
| 41 / 40 | \(\theta\) | N | Auxiliary delayed-dose clock, not physiological compartment | Runtime legacy XR timer |
| 42 / 41 | \(D_{XR}\) | N | Standard delayed drug depot; explicit gate, not distributed release | Runtime legacy XR gut |
| 43 / 42 | \(D_{IR}\) | N | Standard first-order oral depot | Runtime legacy IR gut |
| 44 / 43 | \(Q_a\) | N: extra gastric stage | Added anatomically named delay stage and finite grinding-capacity approximation | No legacy separate antrum |
| 45 / 44 | \(Q_b\) | N | Parallel fat-trapped carbohydrate reservoir, fixed fat-rate release | Legacy algebraic matrix-delay modifier |
| 46 / 45 | \(C\) | N | Insulin-deficiency effect filter, not cortisol mass balance or DKA model | No legacy cortisol ODE |
| 47 / 46 | \(T_s\) | N | Slow tone-minus-tolerance coupling; standard low-pass state, model-specific withdrawal claim | No legacy tolerance state |

Secondary baseline: [`hovorka.go`](../services/core/model/hovorka.go:142) explicitly returns ten derivatives for accessible/nonaccessible glucose, two SC insulin pools, one plasma insulin concentration, three parallel action states, and two dietary transit pools. It uses mmol, mU, L and minutes; mg/dL output conversion is 18.0182 per mmol/L. Its action states already provide separate distribution/disposal/EGP effects, so multi-time-scale insulin action and two-pool transport are **not unique** to BetaDaemon. No explicit fat/protein/FFA/glycogen/hormone/CGM/stimulant states exist in that repository Hovorka implementation. This secondary check does not replace primary-literature comparison.

## Reviewer flags and LaTeX-writer requirements

1. **State count versus model order.** State vector length is 47; one coordinate has zero dynamics. Do not describe 47 independent active physiological compartments. Timer, thermic energy, sensor, and empirical effect filters are included in the count; AMPK and tolerance have no default metabolic feedback. The molecular receptor stage is absent. A 47-entry list is mandatory, but index 26 must remain \(\dot X_R=0\).
2. **Executable source overrides stale documentation.** [`MODEL_SPEC.md`](../MODEL_SPEC.md:99) and [`ARCHITECTURE.md`](../ARCHITECTURE.md:124) advertise a two-step cascade; active source collapses it. The former's lipid-bound description says release into intestinal carbs, but code releases to fundus. Emptying is brake-only, not double-tanh. Adaptation is 1440 min, not the 200-min comment in [`states.go`](../services/core/model/stubbington/states.go:97). Receptor rate 0.055/min means 18.18-min time constant, not 5 min. Protein conversion is 0.25, not the 0.50 comments. A full-fast fundus rate is six times 0.04, not the comment's five times/10-min transit. Copy equations from this inventory/source, not header prose.
3. **Not an endogenous-insulin or ketone model.** Every insulin input is exogenous basal/bolus; there are no beta-cell secretion/C-peptide/proinsulin states. Glucagon, cortisol, ghrelin and AMPK are effect proxies, not mechanistic hormone/enzyme concentrations. **No ketone state, ketogenesis equation, acid–base dynamics, dehydration, or DKA diagnostic model exists.** Cortisol is only an insulin-deficiency stress filter. Absence of secretion differs from the original 2007 meal model but is expected for established-T1D adaptations, not a novelty claim.
4. **Unit inconsistencies and empirical scaling.** M6 is used as a rate although described as a fraction; M5/HE dimensions are inconsistent but HE is unused. Insulin output's hepatic value is mass despite a concentration comment in [`states.go`](../services/core/model/stubbington/states.go:165). FFA comments alternate mg, mg/dL and relative units: only relative units are defensible without a volume/biochemical conversion. Niacinamide is insulin-equivalent amount. Sigma's ODE compares it to mg/kg/min absorption; the bare factor 2 must be minutes to produce mg/kg NHGU drive. “Portal concentration” is mg/kg body weight, not portal blood mg/dL. Epinephrine anaerobic coefficient 5 implicitly needs a glucose-depth-equivalent unit. Publication must label assumptions rather than silently repair them.
5. **Hepatic mass bookkeeping is not closed.** Glycogen decrement is \(L_Y\) only. Epinephrine addition, cortisol amplification, FPIA extra source, EGP offset, and glucose-effectiveness adjustments do not have matching store/substrate changes. Production can continue when the glycogen derivative is blocked below 1 mg/kg. Glucose auto-inhibition reduces reported output without reducing the pre-inhibition glycogen consumption. EGP cap can reduce output while store consumption remains uncapped. NHGU is subtracted systemically, not removed in the portal ODE, so “first-pass” is an interpretation rather than explicit portal extraction. Dietary GNG conversion is separate from generic endogenous GNG with no shared substrate budget. These are reviewer questions, not proven double-counting in every trajectory.
6. **Bioavailability interpretation is unsettled.** F=0.90 is constructor-commented as hepatic first-pass but active gut code calls it enterocyte loss; NHGU additionally removes glucose. Explicit extraction fraction is zero, so the extra extraction parameters are inactive. A reviewer needs evidence that the 10% loss and NHGU do not double-count uptake under the chosen physiological interpretation. The claimed resolution of double-counting is not established by anatomy labels alone.
7. **Unused parameters, flags, and structural identifiability.** KGlut4, gastric B/C/D/meal-dose tracker, FBaseExtract/FInsulinExtract, M5/HE, liver SympEGPGain and compatibility tuning elements have no active RHS effect. KEpiEGP/EpiIR are stored but hard-coded constants are used instead. Central glucagon-response boolean does nothing in Stubbington. AMPK feedback switch is omitted by wiring. Disabled receptor/TEF/drug switches may freeze existing states rather than revert to physiological baseline. Those parameters/states cannot be identified from glucose data as advertised.
8. **Full identifiability not proven.** Direct sensor glucose observation cannot independently identify all store, nutrient, hormone and effect states. Tissue muscle/adipose capacities share the same glucose pool and insulin action; correlated gains, input errors, basal-reference choices, portal/absorption delays, EGP and sympathetic terms can trade off. The advertised two-stage ISM–IAS separation does not exist in current executable disposal. Priors, compact MAP diagnostics, and same-model synthetic recovery are insufficient evidence for full structural/practical identifiability or biological validity. Require excitation, independent measurements, profile/Fisher diagnostics on active parameters, and out-of-model tests.
9. **Non-smooth gates and numerical artifacts.** Sigma and AMPK switch to pure decay at equality: with constant positive input their target-equality point is not stationary, potentially causing step-dependent switching/chatter. XR timer's piecewise constant derivative can overshoot slightly below zero in ordinary RK4; no root localization or projection is present. TEF/drug-depot thresholds leave frozen residual energy/mass. Hard 100-mg brake thresholds, clipping, capacity gates and grinding cap are nonsmooth, not smooth-min/max. Standard RK4 order assumptions need event/step-refinement checks.
10. **Clock/offset caller inconsistency.** Core uses \(h=h_0+t/60\). Replay resets \(t\) to 0–5 with one external clock setting per interval, but [`PredictTrajectory()`](../services/core/mpc/predictor.go:72) and [`PredictTrajectoryFast()`](../services/core/mpc/predictor.go:150) pass cumulative horizon time **and** advance the external clock each minute. For Stubbington this can double-count elapsed wall-clock time. The offset's \(e^{-t/60}\) decay similarly resets within replay intervals, not globally; 60 min is an exponential time constant, **not a 60-min half-life**. The manuscript must specify the driver convention, not only the RHS.
11. **Initialization and reapplication.** Fasting glycogen 900 with zero portal input has \(\dot Y=-L_Y\ne0\); fasting receptor target differs from initialized 1; thus the whole system is not at steady state. Large basal depots/site aging can invalidate depot equilibrium initialization. ApplyTuning multiplies already modified base rates/volume and reconstructs subsystems, so repeated calls can compound parameters and reset flags/selected states. Population defaults are not a reproducible fitted patient parameter set. No live fitted values are asserted here.
12. **Exercise location and selectivity.** Exercise flux is computed from plasma substrate but removed from tissue glucose. AMPK persistence is disconnected by default. Toxicity and epi reductions include basal muscle/adipose uptake despite comments about GLUT4-only effects. Muscle/adipose do not have different action time constants; both share X/Xs. No separate muscle/adipose glucose pools exist. A reviewer can accept this as a lumped approximation, but it must be described honestly.
13. **Unbounded or incomplete physiology.** Activity setter does not clamp 0–1; high GI gives unbounded gastric boost and potentially negative pyloric brake. Epinephrine has no 0–1 clamp. No uniform positivity projection is performed by the Stubbington RHS or either RK4 solver. Constant CNS demand persists at very low glucose. Invalid/negative inputs can make rates negative or denominators singular. EGP can exceed its pre-effectiveness ceiling by below-anchor relief or be negative with a negative offset at/below anchor. Numerical safety is not equivalent to physiological validity.
14. **Single XR clock and persistent meal modifiers.** Multiple XR doses share one timer: a new XR dose delays all residual XR gut mass. GI/fiber factors can persist across meals without matching data, not decay with their associated material. The unused meal-dose tracker also adds a new dose after pools were already incremented, but does not affect active RHS. These assumptions require dose-stack and mixed-meal tests.
15. **Legacy baseline is not the official simulator.** Root docs' 14-state legacy claim conflicts with 16/27 executable vectors. The local baseline includes standard sensor lag/reserved states and non-published/ungated behavior. In extended legacy code, PK/TEF/previous-BG updates mutate state at each RK stage; epinephrine is added after plasma derivative assembly, so its newly added EGP is not incorporated into that returned plasma derivative. Do not attribute baseline defects to Dalla Man or official UVA/Padova. A fair novelty/accuracy comparison requires a version-identified reference implementation and matched inputs/tuning/observations.
16. **Publication novelty standard.** Anatomical modularization is software organization, not itself mathematical novelty. Many additions use ordinary linear transit, relaxation, Michaelis–Menten saturation, cosine modulation or empirical switches. Directly inherited glucose/insulin/delay/action structure must be acknowledged. Claims should concern specified added states, changed coupling/rate laws and validated consequences; none of this audit proves the complete model is scientifically novel or clinically safe.

## Source-read manifest and references for handoff

Read in full: [`states.go`](../services/core/model/stubbington/states.go), [`core.go`](../services/core/model/stubbington/core.go), [`gut.go`](../services/core/model/stubbington/gut.go), [`liver.go`](../services/core/model/stubbington/liver.go), [`insulin.go`](../services/core/model/stubbington/insulin.go), [`endocrine.go`](../services/core/model/stubbington/endocrine.go), [`disposal.go`](../services/core/model/stubbington/disposal.go), [`modifiers.go`](../services/core/model/stubbington/modifiers.go), [`sensor.go`](../services/core/model/stubbington/sensor.go), [`uva_padova.go`](../services/core/model/uva_padova.go), [`hovorka.go`](../services/core/model/hovorka.go), [`feature_flags.go`](../services/core/model/feature_flags.go), [`MODEL_SPEC.md`](../MODEL_SPEC.md), [`ARCHITECTURE.md`](../ARCHITECTURE.md), [`rk4.go`](../services/core/solver/rk4.go), [`rk4_fast.go`](../services/core/solver/rk4_fast.go), and [`system_id_stubbington.go`](../services/core/optimizer/system_id_stubbington.go). Additional targeted reads: [`map_system_id.go`, lines 1–110](../services/core/optimizer/map_system_id.go:1) for neutral tuning/priors; [`predictor.go`, lines 1–225](../services/core/mpc/predictor.go:1) for cumulative-time and integration conventions. Repository-wide searches confirmed derivative ownership and inactive parameter references; search snippets are not full-file reads.

Literature identifiers provided by repository, not primary articles retrieved during this audit: Dalla Man et al. 2007, IEEE TBME 54(10):1740–1749; Dalla Man et al. 2014, JDST 8(1):26–34, doi:10.1177/1932296813514502; Rothman et al. 1991, Science 254:573–576; Cherrington 1999, Diabetes 48:1198–1214; Moore et al. 2012, Adv Nutr 3:286–294; Hovorka et al. 2004, Physiol Meas 25:905–920. Source comments also cite insulin PK, exercise, gastric, counterregulation and sensor literature. The writer must verify bibliographic details, parameter provenance and exact published equation correspondence; an inline citation in source code is not independent evidence for a calibrated constant or rate law.
