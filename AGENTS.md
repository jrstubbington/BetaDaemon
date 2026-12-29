# BetaDaemon Agent Guide

## Architecture & Stack Overview
- Personal glucose prediction, insulin optimization, and meal logging; a research prototype, not a cleared medical device.
- **Core:** Go HTTP API on :8080; orchestrates state estimation, forecasts, bolus optimization, calibration, and residual training.
- **Collector:** Go ingestion server/workers on :8081; syncs Dexcom CGM, Glooko boluses/programmed basal, and Google Health activity/sleep.
- **Persistence:** Core and collector share SQLite directly, not via inter-service API calls; both initialize schemas and enable WAL.
- **Metabolic engine:** Hovorka and UVA/Padova baselines plus organ-modular Stubbington ODEs, integrated with RK4; Stubbington powers the live EnKF path.
- **MPC:** The predictor simulates meal/insulin schedules; grid-search and CMA-ES optimizers select dose/timing using asymmetric glucose risk and safety guards.
- **Uncertainty:** EnKF posterior ensembles feed stochastic CVaR-MPC; fasting logic retains a zero-dose baseline instead of forcing insulin.
- **ML:** Python/PyTorch residual LSTM served via FastAPI/uvicorn in containers (with a stdlib HTTP fallback on :8000); optional learned corrections augment, rather than replace, ODE forecasts.
- **UI:** React 19 + TypeScript + Vite installable PWA; shared [`api.ts`](ui/src/api.ts) defaults to same-origin /api requests.
- Vite proxies /api to core locally; nginx preserves that prefix in deployment. Compose runs core with a bundled SPA plus ML; CI also builds separate collector/UI images.
- See [`ARCHITECTURE.md`](ARCHITECTURE.md), [`MODEL_SPEC.md`](MODEL_SPEC.md), and [`ROADMAP.md`](ROADMAP.md); implementation and build scripts take precedence over stale summaries.

## Build, Run & Test Commands
Run from the repository root; choose commands individually and use separate terminals for servers.
Use a Go toolchain compatible with the Go 1.25 workspace and a C compiler for SQLite; CI uses Node 22 and pins Go tests to 1.26.8.
Commands are defined in [`Makefile`](Makefile) and [`package.json`](ui/package.json).

```sh
npm ci --prefix ui                 # Install locked UI dependencies
make backend                       # Core API :8080
make ui                            # Vite frontend :5173
make collector                     # Ingestion workers/API :8081
make demo                          # Core with synthetic temporary data
make build                         # Core binary + TypeScript/Vite production build
npm run lint --prefix ui            # ESLint
make test-core                     # go vet + curated core suite
make test-collector                # go vet + all collector packages
make test-ui                       # Vitest + ESLint + production build
make test-ml                       # ML offline_eval --self-test + service unit tests
make test-all                      # All four verification targets
```

- Core test targets deliberately exclude the parent model package's known UVA/Padova expectation failures; Stubbington tests remain included. Do not change frozen physics just to green those exclusions.
- Pull a consistent production snapshot and run the backend on its **local copy** (the backend may migrate/write that copy):
```sh
make pull-prod-db
BETADAEMON_DB_PATH="$PWD/data/dev.db" make backend
```
- Existing shorthand below is **service-relative**, not the root snapshot path: the backend recipe enters the core directory. Prefer the absolute-path form above.
```sh
BETADAEMON_DB_PATH=data/dev.db make backend
```
- Snapshot pulls use generic kubectl defaults; machine-specific overrides belong in gitignored [`.env.local`](.env.local), using make assignment syntax without shell export statements.
- Collector credentials come from environment/root dotenv; Google OAuth uses a credentials file. Never use real accounts or live sync as a unit-test prerequisite.

## Codebase Conventions & Invariants
- **Mobile first:** Optimize and check thumb-friendly workflows at 375–412px before desktop; minimize taps and form friction.
- **Data integrity:** Macro/GI inputs drive dosing predictions; keep units, serving conversions, and math transparent and verifiable.
- **API routing:** Reuse [`api.ts`](ui/src/api.ts) and its shared base; keep frontend calls same-origin /api and preserve the prefix through proxies. Never embed a backend host in components.
- **DB paths:** Both services honor BETADAEMON_DB_PATH and otherwise locate root-local SQLite through the workspace; core's DB_PATH environment override takes precedence at startup. Prefer absolute overrides.
- **Migrations:** Follow existing additive, idempotent startup schema helpers in both services; keep shared tables compatible whether core or collector initializes first. Preserve WAL and existing lock handling.
- **Data semantics:** Unknown/null is not zero; programmed/derived basal is not verified delivered insulin. Heart rate enters metabolic activity strictly through the causal `HR2_Moderate` bridge (`deadband = 15 bpm`, `scale = 40 bpm`, `weight = 0.75`, `max(stepActivity, 0.75 * hrActivity)` over causal resting HR clamped to `[50, 90] bpm`, fallback `68 bpm`), with missing/stale HR defaulting to `0` (never forward-filled across gaps) and zeroed during EnKF forecast rollouts so only historical filtering charges `StateAMPK`/`StateNEATSens`. Sleep and context overlays remain observational, not new dosing inputs.
- **Safety:** Preserve plasma-versus-interstitial observation semantics, EnKF hypo/staleness guards, schedule clocks, and fasting no-action behavior when changing prediction/control paths.
- **Go testing:** Add colocated standard-library tests, table cases, numerical tolerances, and HTTP test servers; use synthetic fixtures, temporary SQLite, and injected clocks where relevant.
- **UI testing:** Add colocated Vitest regressions for changed behavior and nutrition math; preserve full calculation precision behind rounded displays and optional-field compatibility.
- **Checks:** Run the affected verification targets and UI lint for UI changes; the UI build includes TypeScript checking. Respect existing React Hooks/Refresh ESLint rules; report failures honestly.
- **PWA:** Installability uses the static manifest/icons; the only service worker is a static push-only [`sw.js`](ui/public/sw.js) with no `fetch` handler and zero caching, so [`/version.json`](ui/public/version.json) and `/api/*` responses are never cached and update checks always hit the network.
- **Nginx caching:** Preserve [`nginx.conf`](deploy/docker/nginx.conf) policies exactly:
  - [`index.html`](ui/index.html) and SPA fallback must both use [`Cache-Control "no-cache" always`](deploy/docker/nginx.conf).
  - Content-hashed /assets/ bundles stay public, max-age=31536000, immutable.
  - [`manifest.webmanifest`](ui/public/manifest.webmanifest) must revalidate; never mark it immutable.
  - Never expose dotfiles or JUnit/test artifacts through static serving.
- **Container tooling:** Keep the Alpine sqlite package in [`core.Dockerfile`](deploy/docker/core.Dockerfile) for safe online WAL [`.backup`](Makefile) snapshots; never copy a live database file without WAL coordination.

## Hard Boundaries
- Never commit personal health data: [`data/dev.db`](data/dev.db), [`*.db`](.gitignore), [`*.db-wal`](.gitignore), [`*.db-shm`](.gitignore), or local overrides [`.env.local`](.env.local); keep them gitignored.
- Never commit real credentials, OAuth tokens, or populated secrets; [`secret.example.yaml`](deploy/secret.example.yaml) is a placeholder template, not a secrets store.
- Keep [`Makefile`](Makefile) and [`deploy/`](deploy/) generic: zero hardcoded private hostnames, LAN IPs, cluster names, kube contexts, or personal URLs in scripts, manifests, or docs.
- Production SQLite flows strictly **Prod → Local**. Never push local databases to production or add reverse-sync/upload workflows; snapshot tooling must not modify the production database.
