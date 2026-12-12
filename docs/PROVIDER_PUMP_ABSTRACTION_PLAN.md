# GlucoseProvider / PumpCapabilities Implementation Plan

Derived from the read-only architectural audit. Each step has a **Risk** level and a **Model tier** so work can be split between a cheap model (**C**) and a stronger model (**S**).

- **LOW** (cheap model OK): mechanical, additive, no numeric or behavior change.
- **MED** (cheap model with review, or strong model): touches shared code paths; behavior must be identical, so it is guarded by existing tests.
- **HIGH** (strong model): touches filter math, MPC decoding, physics presets, or the dual-service schema.

## Global rules (all steps)
- Phase 1 gate: `make test-core`, `make test-collector`, `make test-ui` pass **unmodified**, with identical numeric outputs. Do not edit existing test expectations.
- Do not change frozen physics defaults. Presets must be additive.
- Schema changes are additive and idempotent (`ALTER TABLE ... ADD COLUMN` helpers). They must be applied in **both** collector and core, because either may create the tables first.
- Never commit `*.db`, `.env.local`, or credentials. Do not add private hostnames to `Makefile` or `deploy/`.
- Preserve the stored `source` strings (`cgm`, `fingerstick`, `fingerstick_hi`).
- Preserve plasma vs interstitial observation semantics, EnKF hypo/staleness guards, and fasting no-action behavior.
- Run only the affected targets per step, plus `npm run lint --prefix ui` for UI changes. Report failures honestly.

---

## Phase 0: Baseline and golden capture

| # | Step | Risk | Tier | Files |
|---|---|---|---|---|
| 0.1 | Run `make test-all` and record pass/fail, including the known excluded UVA/Padova failures. | LOW | C | none |
| 0.2 | Write a **golden characterization test** that runs a synthetic replay (CGM-only, fingerstick-only and mixed) through `BuildLiveEnKFSnapshot` and records `EstMean`, `EstLow`, `EstHigh`, `LastUpdateSparse` and `LastUpdateGapMin` with tight tolerances. Use temp SQLite and injected `nowUTC`. This is the oracle for Phases 1–2. | MED | S | new `services/core/golden_provider_test.go` |
| 0.3 | Add a golden test for the optimizer: fixed inputs to `OptimizeMultiWaveCMAES` and `OptimizeBolusSplitCMAES` with a fixed seed. Record the schedules (units, durations, starts). | MED | S | new `services/core/mpc/golden_constraints_test.go` |

---

## Phase 1: Zero-behavior-change interface extraction

### 1A. New shared packages (types only)

| # | Step | Risk | Tier | Files |
|---|---|---|---|---|
| 1.1 | Create module `pkg/glucose` (`go.mod`, `types.go`) with `Kind`, `Reading`, `SensorMetadata`, `Provider`, `CensorSide`. Add to `go.work`. Add a `DefaultCGM()` / `DefaultBGM()` metadata constructor whose `NoiseSigma` reproduces `max(10, 0.09y)` (CGM) and `max(4, 0.025y)` (BGM). Unit-test the curves against the literals. | LOW | C | `pkg/glucose/*`, `go.work` |
| 1.2 | Add `NormalizeSource(s string) (Kind, CensorSide)`: `cgm`→CGM; `fingerstick`→BGM; `fingerstick_hi`→BGM/high-censored; empty→CGM (matches the DB default); unknown→CGM. Table-test it. | LOW | C | `pkg/glucose/source.go` |
| 1.3 | Create module `pkg/delivery` with `PumpProfile`, `Formulation`, `Modality`, and the helpers `SnapUnits`, `ClampExtendedDuration`. Add `DefaultProfile()` returning **exactly today's constants**: bolus step 0.1, min 0, max 30, extended 60–240 in 15-min steps, start delay 5-min steps in [0, 60], immediate window 20, site life cap 168 h, Fiasp, IOB peak 60 / DIA 300, `SupportsAutoBasal` true. Table-test that `SnapUnits` reproduces `round01U` (including `<0.05 → 0`). | LOW | C | `pkg/delivery/*`, `go.work` |
| 1.4 | Add named presets (data only, **not wired**): `Omnipod5`, `TandemTSlim`, `MDI`. Mark values as "design defaults, verify against device docs". | LOW | C | `pkg/delivery/presets.go` |
| 1.5 | Update module `go.mod` `replace`/`require` lines for `services/core` and `services/collector` to depend on the new modules. Confirm `go build ./...` under the workspace. | LOW | C | `services/*/go.mod` |

### 1B. Schema (additive)

| # | Step | Risk | Tier | Files |
|---|---|---|---|---|
| 1.6 | Add `pkg/dbschema` helper `ApplyProviderColumns(db)`: `bg_readings.source` (idempotent, matching core's definition), `provider TEXT NOT NULL DEFAULT ''`, `external_id TEXT`, and a partial unique index on `(provider, external_id) WHERE external_id IS NOT NULL`. Add `insulin_doses.formulation` and `delivery_mode` (`TEXT NOT NULL DEFAULT ''`). Add nullable `sensor_changes.provider` and `site_changes.site_kind`. Follow the pattern in `alcohol_schema.go`. Add schema tests: idempotent on a fresh DB, on a DB with the old schema, and on a collector-first and a core-first DB. | HIGH | S | `pkg/dbschema/provider_schema.go`, `schema_test.go` |
| 1.7 | Call `ApplyProviderColumns` from collector `InitDB` and core `history.go` init. A failure is logged, not fatal (do not block ingestion). Confirm existing rows read back unchanged. | MED | S | `services/collector/db.go`, `services/core/history.go` |

### 1C. Collector provider extraction

| # | Step | Risk | Tier | Files |
|---|---|---|---|---|
| 1.8 | Create `glucose.Provider` implementation `dexcomProvider` wrapping `DexcomClient`. `Fetch` returns `[]glucose.Reading` with `Source:"cgm"`, `Provider:"dexcom"`. Keep `parseDexcomDate` behavior, including the `time.Now()` fallback (**flag it, don't fix it**). | LOW | C | `services/collector/dexcom.go` |
| 1.9 | Extract the `SELECT`→`INSERT`/`UPDATE` loop into `UpsertReadings(db, []glucose.Reading)`. Keep exact semantics: match on `timestamp`, update when the value differs, same log lines. Keep the first-fetch (288/1440) and subsequent (36/180) windows and the 5-min ticker. | MED | S | `services/collector/dexcom.go`, new `glucose_store.go` |
| 1.10 | Generalize `StartDexcomPolling` into `StartGlucosePolling(p glucose.Provider)` with Dexcom as the sole caller. | LOW | C | `services/collector/main.go` |
| 1.11 | `handleIngestBG`: accept optional `source` and `provider` JSON fields. When absent, behavior is byte-identical to now (default `'cgm'`). Validate the source against `NormalizeSource`. Add an httptest test for both paths. | MED | C+review | `services/collector/main.go` |
| 1.12 | Collector unit tests with synthetic provider fixtures and temp SQLite (retroactive update, no-change no-op, insert). Never hit the real Dexcom. | LOW | C | `services/collector/*_test.go` |

### 1D. Core: replace string comparisons with the normalized kind

| # | Step | Risk | Tier | Files |
|---|---|---|---|---|
| 1.13 | Add a local helper `isBGM(source)` / `isCGM(source)` in core backed by `glucose.NormalizeSource`. Replace `b.source == "fingerstick" \|\| == "fingerstick_hi"` in `report.go` and `history.go` **one file at a time**, keeping the `fingerstick_hi` censoring branches intact. Run the report tests after each file. | MED | C+review | `services/core/report.go`, `history.go` |
| 1.14 | `fingerstick.go`: replace `last.Source == "cgm"`, `step.BGSource == ...` and the `src == "cgm"` bad-sensor check with the helpers. Keep the `mode := "fingerstick"` / `"cgm"` strings (API contract). | MED | S | `services/core/fingerstick.go` |
| 1.15 | `ObservationContext`: add optional `Meta *glucose.SensorMetadata`. In `AssimilateObservationWithContext`, derive `isFingerstick` from `Kind == BGM` (falling back to `source == "fingerstick"` when `Meta` is nil), and take `sigmaObs` from `Meta.NoiseSigma` when set, else the current literals. **No change to any math or thresholds.** Run `0.2` and the `filter` tests. | HIGH | S | `services/core/filter/enkf.go` |
| 1.16 | Keep `velocity.go` (`Mode == "fingerstick"`, 20-min rule) and the VOI `obsSigma` as-is. Add TODO comments referencing `SensorMetadata.CadenceMin`. | LOW | C | `filter/velocity.go`, `fingerstick.go` |

### 1E. Core and UI: constants behind the profile accessors

| # | Step | Risk | Tier | Files |
|---|---|---|---|---|
| 1.17 | Add an `mpc.PumpConstraints` interface and `mpc.DefaultConstraints()` that wraps `delivery.DefaultProfile()`. **Not yet used** by the optimizers. | LOW | C | `services/core/mpc/constraints.go` |
| 1.18 | Replace the three `maxTrackedSiteAgeHours` / `maxTrackedSensorAgeHours` uses with profile/sensor accessors returning 168 / 360. | LOW | C | `services/core/fingerstick.go` |
| 1.19 | Replace `ComputeClinicalIOB(…, 60, 300)` call sites with `formulation.PeakMin/DIAMin` from the default profile. **The two IOB paths must keep agreeing** (`max(rawIOB, clinicalIOB)`). | MED | C+review | `fingerstick.go` |
| 1.20 | Replace the `maxBolus := 30.0` literals (`main.go:901`, `replay_backtest.go:879`) with `constraints.MaxBolusU()`. | LOW | C | `main.go`, `replay_backtest.go` |
| 1.21 | Phase 1 gate: `make test-all`, compare with the step 0.1 baseline, and verify golden tests 0.2 and 0.3 are unchanged. | LOW | C | none |

**Phase 1 exit criteria:** zero diffs in golden outputs, no test edits, new packages unused except through defaults.

---

## Phase 2: Wire `PumpCapabilities` into MPC and the UI

| # | Step | Risk | Tier | Files |
|---|---|---|---|---|
| 2.1 | Thread `PumpConstraints` through `OptimizeBolus` (grid search), replacing `b += 0.5` and `maxBolus` with `SnapUnits` and the profile's max. Default constraints must reproduce the 0.5 U grid exactly (the grid is a search resolution, not a pump step; keep it a separate `SearchStepU`). | HIGH | S | `mpc/optimizer.go` |
| 2.2 | Thread constraints through `decodeMultiWave`: `round01U`→`SnapUnits`, `snapStep(…,15)`→`ExtendedStepMin`, the duration range 60–240 and start delay from the profile. Verify against golden 0.3. | HIGH | S | `mpc/cmaes_optimizer.go` |
| 2.3 | Same for `decodeSplitBolus` and `decodeBuckets`, including `snapStep(…,5)` pre-bolus. | HIGH | S | `mpc/cmaes_optimizer.go` |
| 2.4 | Add `AllowRapidDuringExtended` enforcement in `decodeMultiWave`. Default `true` preserves the current overlap. When false, force the immediate bolus away from the wave start window. Add tests for both. | HIGH | S | `mpc/cmaes_optimizer.go` |
| 2.5 | Optimizer selection: choose multi-wave vs split-bolus from `SupportsExtended` / `AutoModeDisablesExtended` server-side. Keep the existing request field `delivery_mode` working for back-compat. MDI gets split-bolus only with a coarse unit step. | MED | S | `services/core/main.go` |
| 2.6 | Persist the active profile: a settings entry or a new additive table, loaded at startup with a default fallback. Expose `GET /api/pump/profile` through the existing router. | MED | C+review | `services/core/main.go`, `history.go` |
| 2.7 | Insulin logging: write `formulation` and `delivery_mode` on new rows (empty means legacy). Extend the dedupe key carefully for MDI. Leave `UNIQUE(timestamp,type)` untouched in the collector until a migration plan exists. | HIGH | S | `events_crud.go`, `history.go`, collector |
| 2.8 | Formulation presets in the Stubbington model: add an additive `FormulationPreset` applied via `ApplyTuning`/constructor, setting `EnableNiacinamide`, `BaseKtr`, `FiaspKtr` and the monomer fraction for Novolog/Humalog. **Do not alter Fiasp defaults or `NumStates`/param layout** (param 16 still scales `FiaspKtr`). Add tests that Fiasp output is bit-identical. | HIGH | S | `model/stubbington/core.go`, `insulin.go` |
| 2.9 | Decouple `EnableAutoBasal` from `mode == "cgm"` in `NewEnKF`, driving it from `SupportsAutoBasal` plus the existing mode rule. Run the golden tests, and expect either identical output or a documented, reviewed delta. | HIGH | S | `filter/enkf.go`, `fingerstick.go` |
| 2.10 | Site semantics: make site tracking optional when `SiteLifeHours == 0` (MDI): no site-age input, no `HandleSiteChange`, and no occlusion text referencing a pod. Keep the `site_leak`/`occlusion` exclusion reasons. | MED | S | `fingerstick.go`, `exclusions.go` |
| 2.11 | UI: add the profile type and `fetchPumpProfile` to `api.ts` (same-origin `/api`). Drive `step` attributes, extended-section visibility and the "Omnipod Automated Mode" copy from the profile. Add colocated Vitest tests. Check at 375–412 px. | MED | C+review | `ui/src/api.ts`, `App.tsx`, `types.ts` |
| 2.12 | UI copy cleanup: generalize "check pod/cannula" strings (server-side occlusion text) using `SiteKind`. Update the regression tests that match those strings. | LOW | C | `fingerstick.go`, tests |
| 2.13 | Phase 2 gate: `make test-all`, `npm run lint --prefix ui`, golden tests, plus new tests for Omnipod, Tandem and MDI profiles. | LOW | C | none |

---

## Phase 3: Additional glucose providers (after Phase 1, parallel to Phase 2)

| # | Step | Risk | Tier | Files |
|---|---|---|---|---|
| 3.1 | Key the upsert on `(provider, timestamp)` (use `external_id` where present). This is required before a second provider is enabled, or readings can overwrite each other. | HIGH | S | `services/collector/glucose_store.go` |
| 3.2 | Nightscout provider: poll `/api/v1/entries.json` with a token from env. Use synthetic `httptest` fixtures. | MED | C+review | `services/collector/nightscout.go` |
| 3.3 | LibreLinkUp provider: login and graph endpoints, with a 1-min vs 15-min cadence caveat, wired with `SensorMetadata.CadenceMin`. Fixtures only. | MED | C+review | `services/collector/librelinkup.go` |
| 3.4 | Manual fingerstick provider: route `handleLogBG` through the same normalization. Keep the 20–600 range and the HI handling. | LOW | C | `services/core/fingerstick.go` |
| 3.5 | Make `velocity.go` and the sparse-gating thresholds (20 and 30 min) honor `CadenceMin` **only when `Meta` is set**. Add regression tests for 1-min and 5-min cadence. | HIGH | S | `filter/enkf.go`, `velocity.go` |
| 3.6 | Per-sensor `LifeHours`, `WarmupMin` and tau presets, applied only when set. Defaults must not change the biofouling constants. | HIGH | S | `model/stubbington/sensor.go`, `fingerstick.go` |

---

## Hidden gotchas checklist
- Collector `bg_readings` has no `source` column. Core adds it, so ordering matters (step 1.6/1.7).
- `handleIngestBG` mislabels any non-CGM post as `'cgm'` today (step 1.11).
- Dexcom upsert matches on `timestamp` only, which collides across providers (step 3.1).
- `parseDexcomDate` falls back to `time.Now()` on parse failure. Flag it, don't change it in Phase 1.
- `glookoPumpLocation` is hardcoded to `America/Chicago`. This is a separate bug, so file it separately.
- `EnableAutoBasal` is tied to CGM mode (step 2.9), which changes the filter output.
- Two IOB calculations are combined with `max()` (step 1.19).
- `insulin_doses.type` appears as both `rapid` and `Rapid`. Normalize at read time, not by rewriting data.
- The collector's `UNIQUE(timestamp,type)` constraint complicates MDI doses at identical timestamps.
- The Glooko basal is programmed, not delivered, and must stay separate from MDI long-acting insulin.
- The grid-search step (0.5 U) is a search resolution and must not be conflated with the pump increment.
- There are about 40 source-string comparisons in `report.go`/`history.go`. Convert them file by file with tests after each.
- Frozen physics: only additive presets.

## Suggested execution split

**Cheap model (LOW / MED-with-review):** 0.1, 1.1–1.5, 1.8, 1.10, 1.12, 1.13, 1.16–1.18, 1.20–1.21, 1.19 (reviewed), 2.6, 2.11, 2.12, 2.13, 3.2–3.4.

**Strong model (HIGH, or MED with shared state):** 0.2, 0.3, 1.6, 1.7, 1.9, 1.14, 1.15, 2.1–2.5, 2.7–2.10, 3.1, 3.5, 3.6.

Run steps in order within a phase. Do not start Phase 2 until the Phase 1 gate (1.21) is green.
