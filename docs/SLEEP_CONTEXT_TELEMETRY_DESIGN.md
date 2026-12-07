# Sleep and Daily Context Telemetry — Implementation Design

> [!NOTE]
> **Status: Implemented** — preserved as a historical design specification; source line numbers below reflect the pre-implementation checkout.

Status: design only, based on repository inspection on 2026-12-05. No application code, database, credentials, or model parameters were changed. Paths below are repository-relative; links resolve from this document. References to new files describe proposed locations, not existing implementations.

## 1. Scope and non-negotiable boundaries

Add two observational features:

1. Collect Google Health sleep sessions, including nullable stage totals, into SQLite.
2. Let a person log, view, edit, and delete daily context/confounder tags, with optional severity and notes.

**Do not modify ODE physics, EnKF, optimizer, MPC, evaluation scoring, training/calibration, or Champion 1318.** Neither feature becomes a model input, changes a forecast, changes a dose, changes case-study selection, or excludes an evaluation sample. In particular:

- Do not write to existing clinical/event/parameter tables. Preserve every existing table and row, including the Champion 1318 parameter row and its champion status.
- Do not turn an illness/context tag into an exclusion window. Existing exclusions affect clinical replay/scoring; these annotations must not.
- Do not call [`ReplayFromAffectedTimestamp()`](../services/core/events_crud.go:572), prune predictions, invalidate optimizer state, or modify the live-state fingerprint when a tag changes. The existing fingerprint explicitly enumerates clinical tables in [`queryLiveStateFingerprint()`](../services/core/fingerstick.go:393); leave it unchanged.
- Do not alter the existing inferred Sleep Sabotage score in [`bio_stats.go`](../services/core/bio_stats.go:367). Recorded sleep is a separately labeled observation, not a new driver of that score.
- Schema changes are **additive only**: create new tables/indexes and append one migration-ledger row. No destructive alterations, table replacement, legacy-data backfill, deletion-based deduplication, or downgrade/drop helper.
- Reuse the collector/core split and the existing Google Health authenticated client, limiter, window helpers, and polling loop. Do not introduce a separate OAuth implementation, database, service, or model integration.

The schema, storage, core contracts, UI, and tests below are concrete. **The external sleep transport contract is an explicit enablement blocker:** this repository contains working steps/HR contracts, but no sleep discovery document, sleep fixture, verified sleep endpoint/filter, scope, or stage-enum mapping. Do not ship guessed Google Health wire fields as facts; see §5.2 and §11.

## 2. Verified repository patterns

### 2.1 Collector authentication, transport, requests, and logging

Both services are separate main packages. Collector module is [`betadaemon/collector`](../services/collector/go.mod:1), core module is [`betadaemon/core`](../services/core/go.mod:1). They cannot import one another's main package.

| Concern | Actual code and implication |
| --- | --- |
| OAuth configuration | [`loadOAuthConfig()`](../services/collector/google_auth.go:29) searches for the credentials file in the service working directory and two levels above. Missing configuration disables Google Health gracefully. Do not read or log credentials during implementation/tests. |
| Existing scopes | [`scopeActivityFitness`](../services/collector/google_auth.go:19) is `https://www.googleapis.com/auth/googlehealth.activity_and_fitness.readonly`; [`scopeHealthMetrics`](../services/collector/google_auth.go:21) is `https://www.googleapis.com/auth/googlehealth.health_metrics_and_measurements.readonly`. No sleep-specific permission is established by this code. |
| Authorization | [`RegisterGoogleAuthRoutes()`](../services/collector/google_auth.go:59) registers connect/callback/status/disconnect. Connect requests offline access and consent. Tokens are stored under provider `google_health` in the existing OAuth table. |
| Refresh | [`GetGoogleHTTPClient()`](../services/collector/google_auth.go:146) loads the stored token, constructs the OAuth token source, explicitly requests a possibly refreshed token, saves it if the access token changed, and returns an OAuth-transport client with a 30-second timeout. Transport also auto-refreshes. Saving every subsequent transport refresh is not separately implemented; do not rewrite token handling for this feature. |
| Client | [`NewGoogleHealthClient(database *sql.DB)`](../services/collector/google_health.go:106) uses that HTTP client, the supplied DB, and a limiter of one request/second with burst ten. [`GoogleHealthClient`](../services/collector/google_health.go:96) has an injectable base URL; [`apiBase()`](../services/collector/google_health.go:122) falls back to `https://health.googleapis.com/v4`. Reuse this instance for sleep. |
| Steps request | [`FetchAndStoreSteps(since, until time.Time) (FetchStats, error)`](../services/collector/google_health.go:190): GET `/users/me/dataTypes/steps/dataPoints`, query parameter `filter` with `steps.interval.start_time >= "…" AND steps.interval.start_time < "…"`, plus `pageSize=10000` and subsequent `pageToken`. |
| HR request | [`FetchAndStoreHeartRate(since, until time.Time) (FetchStats, error)`](../services/collector/google_health.go:284): GET `/users/me/dataTypes/heart-rate/dataPoints`, filter `heart_rate.sample_time.physical_time >= "…" AND heart_rate.sample_time.physical_time < "…"`; same page parameters. |
| Request mechanics | Both format bounds as RFC3339, encode query parameters once, wait on the client limiter, GET through its authenticated HTTP client, read and close each response body, require HTTP 200, and return transport/read/status/JSON errors. See [`google_health.go`](../services/collector/google_health.go:194). |
| Decode shapes | [`stepsDataPoint`](../services/collector/google_health.go:131): nested steps → interval → startTime/endTime, with count a string. [`heartRateDataPoint`](../services/collector/google_health.go:174): heartRate → sampleTime → physicalTime; beatsPerMinute accepts a string or number via [`flexibleNumber`](../services/collector/google_health.go:150), with legacy bpm fallback. Both list envelopes contain dataPoints and nextPageToken. |
| Pagination | Existing fetchers loop over nextPageToken, but also stop on an empty page. New sleep code must honor nextPageToken even on an empty page, and reject repeated tokens, without refactoring the existing fetchers. |
| Normalization | Steps and HR truncate sample starts into five-minute UTC RFC3339 buckets; they compare the stored numeric value before a timestamp-conflict upsert. Despite its comment, HR currently overwrites a bucket with each sample, rather than computing an average. Sleep must retain full session bounds, not copy that bucketing behavior. |
| Hashing | **HR/steps do not have a payload hash.** Use the basal store as the hashing/idempotency precedent: [`basalTelemetryPayloadHash()`](../services/collector/glooko_basal_store.go:74) hashes canonical clinical content, not fetch time; [`upsertBasalTelemetryRecord()`](../services/collector/glooko_basal_store.go:136) distinguishes existing identity/content, failures, and unchanged records. Do not claim the activity poller already hashes payloads. |

The exact existing per-window HR log format is quoted from [`google_health.go`](../services/collector/google_health.go:392):

```text
[GoogleHealth] HR %s..%s: raw=%d parsed=%d invalid=%d unchanged=%d written=%d
```

Its explicitly empty response log is at [`google_health.go`](../services/collector/google_health.go:329):

```text
[GoogleHealth] HR %s..%s: status=200 raw=0 parsed=0 invalid=0 unchanged=0 written=0 (empty response body: %q)
```

The five counters are the existing [`FetchStats`](../services/collector/google_health.go:87). Steps do not emit an equivalent five-counter final line; the polling wrapper has the separate stored-step/HR-bucket message in [`pollWindowFetch()`](../services/collector/google_health_polling.go:103).

### 2.2 Existing polling and backfill windows

- [`StartGoogleHealthPolling()`](../services/collector/google_health_polling.go:24) waits three seconds for initialization, skips missing OAuth configuration, retries unauthenticated setup after one minute, creates a client each cycle, and sleeps five minutes after the cycle.
- The first authenticated activity cycle calls [`Backfill(7)`](../services/collector/google_health_polling.go:70). Its success flag is cleared only on successful steps/HR backfill.
- [`dayChunks()`](../services/collector/google_health.go:45) produces Chicago calendar-day half-open chunks, using calendar arithmetic across DST, including today's partial chunk. Exact Chicago midnight produces a zero-length final chunk.
- [`googleHealthPollLookback()`](../services/collector/google_health_polling.go:12) parses GOOGLE_HEALTH_POLL_LOOKBACK, defaulting to 15 minutes. [`pollWindow()`](../services/collector/google_health.go:72) produces the rolling interval ending exactly at the captured clock.
- Every sixth tick, [`todayWindow()`](../services/collector/google_health.go:78) catches up from Chicago midnight. Boundaries become UTC at the fetch boundary in [`pollWindowFetch()`](../services/collector/google_health_polling.go:103).
- [`Backfill()`](../services/collector/google_health.go:449) processes each day despite individual steps/HR errors, waits 500 ms between days, and returns their joined errors. Leave that activity contract unchanged.
- The existing manual backfill route on collector port 8081 is `/api/google-health/backfill`; [`handleGoogleHealthBackfill()`](../services/collector/main.go:137) currently starts a fixed seven-day activity backfill asynchronously. It does not parse a days query parameter. Its debug branch probes steps only.

### 2.3 SQLite and migration idiom

- Collector [`InitDB(filepath string) *sql.DB`](../services/collector/db.go:10) opens SQLite through mattn/go-sqlite3, enables WAL, creates legacy tables if absent, then applies the checked basal migration.
- Core [`InitDB()`](../services/core/history.go:31) opens the configured DB and calls [`configureDB()`](../services/core/history.go:47), which enables WAL and a five-second busy timeout, ensures tables, and invokes the basal migration at [`history.go`](../services/core/history.go:376). Core migration failure is logged; it must not masquerade as empty telemetry.
- Core CRUD obtains the current connection through [`getDB()`](../services/core/history.go:1155). Reconnection invokes configuration again through [`reconnectDB()`](../services/core/history.go:1103). Do not capture a permanent DB handle in HTTP route closures.
- Both [`collector/db_path.go`](../services/collector/db_path.go:8) and [`core/db_path.go`](../services/core/db_path.go:8) use BETADAEMON_DB_PATH, otherwise find the workspace file and resolve the repository data DB, with a relative fallback. Core additionally honors DB_PATH in [`main()`](../services/core/main.go:2464); collector does not. Operators must point both at the same SQLite file.
- The preferred checked additive idiom is [`ApplyBasalTelemetrySchema()`](../services/collector/basal_schema.go:248), mirrored in [`core/basal_schema.go`](../services/core/basal_schema.go:244): pinned connection, immediate transaction, rollback on failure, exact-DDL SHA-256, migration ledger, inspection of pre-existing objects, creation-if-absent, ledger insert, object verification, commit.
- The existing ledger has migration_id, checksum, and applied_at_utc_ns; its DDL is in [`collector/basal_schema.go`](../services/collector/basal_schema.go:272). **Do not edit the existing track_a_001 DDL, checksum, object list, or migration behavior.**
- Timestamp precedent is fixed-width UTC with nine fractional digits and trailing Z, provided in both packages by [`CanonicalUTC()`](../services/collector/basal_schema.go:46). This gives correctly ordered text for the new TEXT columns, unlike mixing variable-precision RFC3339 strings.
- Basal intentionally duplicates DDL between the two main modules, documented in [`collector/basal_schema.go`](../services/collector/basal_schema.go:21) and tested in [`core/basal_telemetry_test.go`](../services/core/basal_telemetry_test.go:189). Follow that pattern rather than adding a shared module.
- The Glooko coordinator keeps HTTP outside range transactions and commits persistence atomically in [`runOneBasalRange()`](../services/collector/glooko_sync.go:303). Borrow this transaction boundary, not its basal cursors, bucket materialization, or sync-state ownership.

### 2.4 Core routes, helpers, tests, and sync status

- [`buildAPIMux()`](../services/core/main.go:2057) constructs the standard HTTP mux. Resource patterns such as `/api/meals/{id}` are registered at [`main.go`](../services/core/main.go:2194); handlers switch on the method.
- [`enableCORS()`](../services/core/main.go:386) wraps the mux, allows GET/POST/PATCH/DELETE among other methods, and handles OPTIONS. New handlers need no new CORS implementation or middleware. There is no authentication middleware in this route setup; keep this deployment assumption visible.
- Reuse [`writeJSON()`](../services/core/events_crud.go:601), [`writeJSONError()`](../services/core/events_crud.go:607), and [`extractRecordID()`](../services/core/events_crud.go:611). Error JSON is an object with an error string. The existing helper uses the mux path value, with fallback extraction, and rejects nonpositive/malformed IDs.
- Existing edits accept partial pointer-valued fields, validate before DB writes, return 400 for invalid input, 404 for a missing row, 405 for unsupported methods, and a 200 mutation envelope. See [`handleMealByID()`](../services/core/events_crud.go:681). Its replay behavior is explicitly **not** appropriate for context tags.
- New query functions should take an explicit DB connection, preserve SQL NULL, and return query/scan/iteration errors, following [`ReadBasalTelemetryRange()`](../services/core/basal_telemetry.go:51), not silently replace failures with empty lists.
- [`setupTestDB()`](../services/core/fingerstick_test.go:17) opens a temporary file, calls configuration, swaps global DB/path under the mutex, and restores them during cleanup. [`doJSONRequest()`](../services/core/events_crud_test.go:14) uses a recorder and calls the supplied handler. Existing CRUD tests run through the CORS-wrapped real mux; use the same route-level setup and do not run global-DB tests in parallel.
- [`GetSyncStatus()`](../services/core/sync_status.go:88) currently reports Google Health freshness from activity timestamps and stored token expiry at [`sync_status.go`](../services/core/sync_status.go:236). This does **not** prove sleep permission, a successful sleep poll, or complete sleep coverage. Leave its health thresholds and response unchanged in this increment; do not mark sleep healthy because HR is current.

### 2.5 UI integration facts

- [`request<T>()`](../ui/src/api.ts:3) uses a hardcoded `http://localhost:8080` base, reads response text, extracts message/error on failure, handles empty success bodies, and parses JSON. Existing [`post()`](../ui/src/api.ts:26), [`patch()`](../ui/src/api.ts:42), and [`del()`](../ui/src/api.ts:50) wrappers are sufficient. New calls must accept abort signals for reads and must not convert backend failures into empty telemetry.
- API types normally live in [`types.ts`](../ui/src/types.ts). Existing observational HR fields explicitly preserve nulls in [`api.ts`](../ui/src/api.ts:62) and [`HistoricalData`](../ui/src/types.ts:277); apply the same unknown-versus-zero rule.
- Dashboard already receives notification and refresh props at [`DashboardTab.tsx`](../ui/src/components/tabs/DashboardTab.tsx:138), has an action strip immediately before Recent Activity at [`DashboardTab.tsx`](../ui/src/components/tabs/DashboardTab.tsx:858), and has a slow-changing status strip at [`DashboardTab.tsx`](../ui/src/components/tabs/DashboardTab.tsx:966). These are the preferred context-control and sleep-duration locations.
- Existing Dashboard polling is visible-document-only, abortable, with an in-flight guard and 60-second cadence at [`DashboardTab.tsx`](../ui/src/components/tabs/DashboardTab.tsx:418). Keep the new observational fetch lifecycle separate from its clinical Promise-all loader, so a sleep/tag error cannot suppress glucose/state rendering.
- **The live History view is inline in the app**, beginning at [`App.tsx`](../ui/src/App.tsx:2276), with the active event table at [`App.tsx`](../ui/src/App.tsx:2684). The standalone [`HistoryTab.tsx`](../ui/src/components/tabs/HistoryTab.tsx:72) is not imported by this app. Do not implement only in that unused component or refactor History as part of this task.
- Existing [`EventLogTable`](../ui/src/components/shared/EventLogTable.tsx:13) handles replay-affecting event types and explicitly advertises EnKF replay at [`EventLogTable.tsx`](../ui/src/components/shared/EventLogTable.tsx:132). Keep context/sleep in separate sibling panels, not in that mutation union or its edit/delete modal.
- The physiology component describes learned model multipliers at [`PhysiologyTab.tsx`](../ui/src/components/tabs/PhysiologyTab.tsx:231), while [`TrendsTab`](../ui/src/components/tabs/TrendsTab.tsx:92) displays glucose aggregates. Do not place observational tags among learned parameters or change trend scoring/aggregation. Historical sleep/context belong alongside the History event log.
- Reuse existing panel/form/table/action classes and theme variables: [`index.css`](../ui/src/index.css:442), [`index.css`](../ui/src/index.css:606), [`index.css`](../ui/src/index.css:1566), and [`index.css`](../ui/src/index.css:2691). Compact inline spacing styles are common; add only namespaced layout rules for the new panels if needed.
- The active notification function is [`showNotification()`](../ui/src/App.tsx:904), which displays success/error for four seconds. Its current renderer is inline at [`App.tsx`](../ui/src/App.tsx:3215). The standalone [`Notification.tsx`](../ui/src/components/shared/Notification.tsx:9) is not the app's current renderer. Pass the existing callback; do not introduce a notification subsystem.

### 2.6 Toolchain, builds, and deployment: verified versus unverified

| Evidence | Finding |
| --- | --- |
| [`go.work`](../go.work:1), [`collector/go.mod`](../services/collector/go.mod:3), [`core/go.mod`](../services/core/go.mod:3) | All declare Go 1.23. None pins a toolchain directive to 1.26.8. |
| [`Makefile`](../Makefile:3) | Selects a Go executable at least 1.23 on PATH or a downloaded-toolchain fallback; it does not pin 1.26.8. |
| [`scratch/dec03_diagnostic/reproduce.py`](../scratch/dec03_diagnostic/reproduce.py:26) | Explicitly selects the cached Go 1.26.8 Linux AMD64 executable and describes it as the live-service toolchain. This is repository evidence of intended/previous 1.26.8 usage, not a fresh runtime check. |
| [`services/core/Dockerfile`](../services/core/Dockerfile:27) | Go build image is 1.23-bookworm, with CGO enabled for SQLite. Container builds are not pinned to 1.26.8. |
| [`Makefile`](../Makefile:22) | Backend and collector run independently; the build target builds core and UI, not collector. The test target at line 38 tests core packages, not collector. |
| [`ui/package.json`](../ui/package.json:6) | Build runs TypeScript project build then Vite through the Node wrapper; lint runs ESLint. No UI test runner/script is configured. |
| [`docker-compose.yml`](../docker-compose.yml:9) | Defines core and ML, not collector. Core uses DB_PATH and a persistent volume. Sleep collection needs the independently deployed collector and the same DB; no compose collector integration is implied by this design. |

**Go 1.26.8 cannot honestly be confirmed as the active executable from file inspection alone.** No command execution tool was available in this inspection. Before implementation validation, explicitly select 1.26.8 and record its version; do not change module directives, Docker images, or dependencies merely to make the design claim true. This discrepancy remains in §11.

## 3. Exact proposed change map

All new Go files remain in their service's main package. New paths below do not yet exist. No protected modeling/scoring file belongs in the implementation diff.

| Workstream | Create | Modify, with narrowly bounded purpose |
| --- | --- | --- |
| Additive schema | [`collector/sleep_context_schema.go`](../services/collector/sleep_context_schema.go), [`core/sleep_context_schema.go`](../services/core/sleep_context_schema.go) | [`collector/db.go`](../services/collector/db.go:97): invoke the new migration after existing migrations. [`core/history.go`](../services/core/history.go:376): append the same invocation in configuration, including reconnects. Do not alter existing statements/readers. |
| Sleep fetch/normalization/store | [`collector/google_health_sleep.go`](../services/collector/google_health_sleep.go), [`collector/sleep_store.go`](../services/collector/sleep_store.go) | [`collector/google_health_polling.go`](../services/collector/google_health_polling.go:53): add isolated sleep calls after existing work with independent bootstrap state. [`collector/main.go`](../services/collector/main.go:160): add sleep backfill to the existing non-debug manual trigger, independently of activity errors. |
| Sleep permission, conditional | None required if an existing granted scope is verified sufficient | [`collector/google_auth.go`](../services/collector/google_auth.go:49): only if discovery confirms a missing read-only sleep permission, append the verified scope when sleep is enabled. Preserve both existing scopes and all token/client behavior. Re-consent is an operator step. |
| Core read/CRUD API | [`core/sleep_telemetry.go`](../services/core/sleep_telemetry.go), [`core/context_tags.go`](../services/core/context_tags.go), [`core/sleep_context_http.go`](../services/core/sleep_context_http.go) | [`core/main.go`](../services/core/main.go:2208): register the four new route patterns beside existing CRUD routes. No optimization/state/evaluation handler edits. |
| UI contracts and placement | [`ui/src/components/shared/ContextTagPanel.tsx`](../ui/src/components/shared/ContextTagPanel.tsx), [`ui/src/components/shared/SleepTelemetry.tsx`](../ui/src/components/shared/SleepTelemetry.tsx) | [`ui/src/api.ts`](../ui/src/api.ts), [`ui/src/types.ts`](../ui/src/types.ts): append typed wrappers/contracts. [`ui/src/App.tsx`](../ui/src/App.tsx:2684): mount History siblings and an independent telemetry refresh counter. [`DashboardTab.tsx`](../ui/src/components/tabs/DashboardTab.tsx:858): mount the compact tag panel and sleep chip. [`ui/src/index.css`](../ui/src/index.css): minimal namespaced responsive layout rules only. |
| Collector tests | [`collector/sleep_context_schema_test.go`](../services/collector/sleep_context_schema_test.go), [`collector/google_health_sleep_test.go`](../services/collector/google_health_sleep_test.go), [`collector/sleep_store_test.go`](../services/collector/sleep_store_test.go), [`collector/google_health_sleep_polling_test.go`](../services/collector/google_health_sleep_polling_test.go) | No changes required to existing steps/HR tests: their request-count and error contracts remain valid. |
| Core tests | [`core/sleep_context_schema_test.go`](../services/core/sleep_context_schema_test.go), [`core/sleep_telemetry_test.go`](../services/core/sleep_telemetry_test.go), [`core/context_tags_test.go`](../services/core/context_tags_test.go), [`core/sleep_context_http_test.go`](../services/core/sleep_context_http_test.go), [`core/sleep_context_observational_test.go`](../services/core/sleep_context_observational_test.go) | Existing CRUD/replay/evaluation tests remain unchanged and must continue to pass. |

Keep [`google_health.go`](../services/collector/google_health.go), both existing basal-schema files, [`glooko_sync.go`](../services/collector/glooko_sync.go), [`glooko_basal_store.go`](../services/collector/glooko_basal_store.go), [`sync_status.go`](../services/core/sync_status.go), [`EventLogTable.tsx`](../ui/src/components/shared/EventLogTable.tsx), [`HistoryTab.tsx`](../ui/src/components/tabs/HistoryTab.tsx), [`PhysiologyTab.tsx`](../ui/src/components/tabs/PhysiologyTab.tsx), and [`TrendsTab.tsx`](../ui/src/components/tabs/TrendsTab.tsx) unchanged. They are references/reuse points, not refactoring targets. No build/configuration file change is needed for the feature itself.

## 4. Additive storage contract

### 4.1 DDL

Put the following exact DDL into a new [`sleepContextTelemetryDDL`](../services/collector/sleep_context_schema.go:1) constant, byte-identically mirrored in [`core/sleep_context_schema.go`](../services/core/sleep_context_schema.go). Its new migration ID is `sleep_context_001`. All timestamps are TEXT written exclusively through the existing canonical UTC formatter: fixed nine fractional digits, trailing Z, no offset/local/SQLite-current-time variants.

```sql
CREATE TABLE IF NOT EXISTS sleep_sessions (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    source TEXT NOT NULL CHECK (source IN ('google_health','manual')),
    external_id TEXT,
    start_utc TEXT NOT NULL,
    end_utc TEXT NOT NULL,
    duration_min REAL NOT NULL CHECK (duration_min > 0),
    deep_min REAL CHECK (deep_min IS NULL OR deep_min >= 0),
    light_min REAL CHECK (light_min IS NULL OR light_min >= 0),
    rem_min REAL CHECK (rem_min IS NULL OR rem_min >= 0),
    awake_min REAL CHECK (awake_min IS NULL OR awake_min >= 0),
    is_nap INTEGER CHECK (is_nap IS NULL OR is_nap IN (0,1)),
    payload_hash TEXT NOT NULL CHECK (length(payload_hash) = 64),
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL,
    CHECK (end_utc > start_utc),
    UNIQUE (source, start_utc, end_utc)
);
CREATE INDEX IF NOT EXISTS idx_sleep_sessions_range
    ON sleep_sessions(start_utc, end_utc);
CREATE UNIQUE INDEX IF NOT EXISTS idx_sleep_sessions_external_id
    ON sleep_sessions(source, external_id)
    WHERE external_id IS NOT NULL;

CREATE TABLE IF NOT EXISTS context_tags (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    tag TEXT NOT NULL CHECK (tag IN
        ('illness','high_stress','poor_sleep','travel','alcohol','custom')),
    severity INTEGER CHECK (severity IS NULL OR severity IN (1,2,3)),
    start_utc TEXT NOT NULL,
    end_utc TEXT,
    notes TEXT,
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL,
    CHECK (end_utc IS NULL OR end_utc > start_utc)
);
CREATE INDEX IF NOT EXISTS idx_context_tags_range
    ON context_tags(start_utc, end_utc);
CREATE INDEX IF NOT EXISTS idx_context_tags_tag_range
    ON context_tags(tag, start_utc, end_utc);
```

The additional partial unique external-ID index protects provider-identity corrections, while retaining the required unique source/start/end key for records without an external ID. Use the full provider resource identity, scoped/namespaced if discovery requires it; do not fabricate IDs from poll time. Blank/missing provider identity becomes SQL NULL, not an empty string.

There is deliberately no unique tag/day constraint: multiple annotations and multiple kinds per day are valid. A custom tag uses notes as its description; no unrequested custom-label column is introduced. Manual sleep is a reserved source supported by storage/read contracts, **not** a new sleep-entry/write endpoint in this increment.

Time validity, fixed formatting, finite numbers, duration consistency, and combined stage-duration validation are enforced before writes. Do not use SQLite datetime conversion for new range comparisons: it would lose fractional precision. Do not add triggers connecting these tables to legacy data.

### 4.2 Migration interfaces and readiness

Define these signatures identically in each new [`sleep_context_schema.go`](../services/core/sleep_context_schema.go) file:

```go
func ApplySleepContextTelemetrySchema(conn *sql.DB) error
func SleepContextTelemetrySchemaReady(conn *sql.DB) (bool, error)
func sleepContextTelemetryChecksum() string
```

Implementation protocol:

1. Reject a nil handle. Pin one connection, apply a five-second busy timeout to that pinned connection, and begin an immediate transaction. Roll back on every failure.
2. Ensure the existing migration-ledger table exists using its unchanged schema. Read only this new migration ID; never rewrite the basal ledger row.
3. If the new row exists, verify its SHA-256 checksum and the expected tables, columns, constraints, and indexes. A mismatched/damaged schema is an error, not a successful no-op.
4. If the row is absent, inspect any pre-existing sleep/context objects. Adopt only compatible definitions; reject incompatible partial objects without repairing them destructively. Create missing compatible objects, verify both complete table definitions and index keys/uniqueness, then insert this migration's ledger row.
5. Commit only after full verification. Rerunning must preserve existing IDs, values, audit times, and all prior ledger rows. The two module DDL strings/checksums must match exactly.
6. Startup/reconnection invokes this migration outside request handlers. A failure is logged and leaves only the new feature unavailable: collector skips sleep writes; core new handlers return 503. Do not add a fatal exit that would disable existing HR/steps or clinical endpoints because this additive feature failed.
7. Readiness checks verify this migration/checksum and required objects on the supplied current handle, without writing. Do not cache readiness in an unsynchronized global or assume that an old handle's status applies after reconnect.

The new migration follows the basal idiom without adding a destructive downgrade. Operational rollback is disabling sleep collection and reverting the additive API/UI deployment; retain all new tables and rows.

## 5. Collector design

### 5.1 Concrete internal interfaces

In new [`google_health_sleep.go`](../services/collector/google_health_sleep.go), add methods/helpers on the **existing** Google Health client; do not create another client type:

```go
func (c *GoogleHealthClient) FetchSleepSessions(since, until time.Time) ([]json.RawMessage, FetchStats, error)
func normalizeGoogleHealthSleepSession(raw json.RawMessage) (NormalizedSleepSession, error)
func (c *GoogleHealthClient) FetchAndStoreSleepSessions(since, until time.Time) (FetchStats, error)
func (c *GoogleHealthClient) BackfillSleepSessions(days int) error
func googleHealthSleepEnabled() bool
func sleepQueryWindow(window TimeRange) TimeRange
func pollSleepWindowFetch(client *GoogleHealthClient, window TimeRange)
```

In new [`sleep_store.go`](../services/collector/sleep_store.go), define the provider-neutral normalized record and persistence signatures:

```go
type NormalizedSleepSession struct {
    Source     string
    ExternalID *string
    StartUTC   time.Time
    EndUTC     time.Time
    DurationMin float64
    DeepMin, LightMin, REMMin, AwakeMin *float64
    IsNap      *bool
    PayloadHash string
}

func sleepSessionPayloadHash(session NormalizedSleepSession) (string, error)
func upsertSleepSession(ctx context.Context, tx *sql.Tx, session NormalizedSleepSession, now time.Time) (written bool, err error)
func persistSleepSessions(ctx context.Context, conn *sql.DB, sessions []NormalizedSleepSession, now time.Time) (written, unchanged int, err error)
```

Raw-message fetching deliberately separates the provider wire adapter from the stable storage shape. It must finish all HTTP work before a DB transaction begins. Its stats initially populate raw only; the orchestrating fetch-and-store method owns normalization and the final five counters.

### 5.2 External wire contract: mandatory verification gate

No sleep API contract was found in the inspected collector or repository search. The existing HR code has already needed a real-payload correction for beatsPerMinute, documented by [`TestHeartRateParsesGoogleHealthV4Payload()`](../services/collector/google_health_test.go:423). Avoid repeating that failure with an assumed Android/Health Connect record shape.

Before implementing/enabling the sleep adapter, obtain authoritative Google Health v4 discovery/schema plus a redacted real SleepSession response. Verify all of:

- Exact collection path relative to the existing API base, data type identifier, required read-only permission, and whether the existing consent grants it.
- Supported interval filter fields/operators: starts-within versus overlap/end-time semantics, inclusive/exclusive boundaries, and fractional timestamp support.
- Collection envelope, next-page token, page-size maximum, and any separate detail/stage requests.
- Session start/end JSON paths, stable identity/resource name, revision behavior, nap field if any, stage interval/total fields, units, and enum values.
- Whether stages are exhaustive, partial, or omitted, and how unknown/unscored/awake/out-of-bed entries are represented.

The proposed list envelope is the existing v4 pattern below, **not a verified sleep response**:

```go
type googleHealthSleepListResponse struct {
    DataPoints []json.RawMessage `json:"dataPoints"`
    NextPageToken string `json:"nextPageToken"`
}
```

Finalize this small adapter against the verified contract in the new sleep file. Do not publish a guessed sleep endpoint, scope literal, or enum mapping; none is established by the steps/HR code. No additional probe endpoint or raw sleep-payload logging is required. Keep redacted fixtures inline in the new tests so no extra design artifact is needed.

Once verified, the request mechanics must match the existing fetchers: authenticated client/base URL/limiter, one encoded filter, identical UTC bounds on every page, validated page size, pageToken on subsequent requests, HTTP 200 checking, body close on every iteration, and propagated read/decode/status errors. Follow tokens until absent, including empty intermediate pages; detect a repeated token and fail rather than loop forever. Missing/wrong collection envelopes are errors unless the verified contract explicitly permits omission for empty results. A successful empty collection is not an HTTP failure.

### 5.3 UTC normalization, stages, duration, and hash

- Parse explicit-offset provider instants with nanosecond-capable RFC3339 parsing, normalize to UTC, and serialize using the existing canonical formatter. Never interpret timezone-less sleep strings as Chicago, and never bucket/truncate sessions into five minutes.
- Require a completed session with strictly increasing bounds and end no later than the frozen fetch upper bound. Defer unfinished records; never synthesize an end time or truncate the stored session to a poll/day boundary. A malformed/incomplete entry contributes to invalid, with a bounded diagnostic reason.
- Define duration as **elapsed session interval in minutes**, computed from end minus start. It includes recorded awake portions. Do not silently switch this meaning based on whether stages exist. Actual time asleep is not guaranteed by the required schema/provider evidence.
- Missing stages remain SQL NULL. Missing nap classification remains SQL NULL; do not infer naps from daytime, length, or fragmented sessions.
- For an explicit provider total, preserve a known numeric zero. For stage intervals, validate and sum their elapsed durations by the verified category mapping; sort, clip intervals to the parent session, reject reversed/overlapping contradictory intervals, and never double-count duplicate stage entries.
- Only set an absent category to zero when the verified stage contract is exhaustive. With partial breakdowns, unreported categories remain NULL. Unknown enum values do not become light sleep: retain a valid session with unknown stage totals and a bounded diagnostic. Malformed supplied stage values invalidate that entry rather than overwrite good stored totals with invented values.
- Every supplied total must be finite and nonnegative. Combined known stage totals must not exceed the elapsed session interval beyond a numerical tolerance of 0.000001 minute. Explicit provider duration, if present, is a validation input, not a second definition of the stored duration.
- Hash a fixed-order canonical content structure, domain-separated as sleep_v1, with SHA-256 and lowercase hex: source, nullable external identity, canonical full bounds, computed duration, four nullable stage totals, and nullable nap classification. Normalize negative zero to zero. Exclude fetch time, raw JSON ordering/whitespace, stage ordering after aggregation, local offset spelling, audit times, and the hash field itself. JSON encoding errors/nonfinite values must propagate.

### 5.4 Identity, idempotent writes, and transaction behavior

Use one transaction for a successfully fetched/normalized window's valid sessions; no network work while holding it. Invalid entries are counted and skipped. Query/constraint/write/commit failures roll back the window and return an error. Only increment written after commit; a rolled-back window reports zero committed writes and is retried by a later poll/backfill.

For each session:

1. If a stable external identity exists, look up source/external identity; also look up source/canonical bounds. If those identify two different rows, fail loudly without deleting or merging either row.
2. Update a matching provider-identity row in place, including corrected bounds, provided the required interval uniqueness remains valid. Otherwise use the source/start/end conflict key; this is also the complete fallback for missing provider identity. A row with unknown external identity may acquire the verified identity later.
3. A matching interval occupied by a **different non-null** provider identity is an explicit identity collision, not an unchanged record or permission to overwrite another provider record. The schema intentionally cannot store two same-source rows with identical bounds; see §11.
4. Compare canonical content hash. Same content means no update at all: preserve ID, created/updated times, and all values. Changed content updates that row's content/hash/updated time while retaining ID and created time.
5. Use conflict-aware insert/update, not insert-or-replace: replacement can delete a row/change its ID. Database uniqueness remains the final concurrent-writer guard. If a concurrent manual backfill causes SQLITE_BUSY or a conflict race, roll back, log the failure, and let the next cycle retry rather than report an unchanged success.

Audit timestamps use one captured UTC clock per transaction. The partial unique external-ID index allows stable-ID boundary corrections without duplicate sessions. With no stable ID, changed bounds are necessarily a new identity; this limitation must not be hidden by proximity-based deletion.

### 5.5 Polling integration, bounded overlap, and isolation

Add a default-off collector gate GOOGLE_HEALTH_SLEEP=1, evaluated by the proposed [`googleHealthSleepEnabled()`](../services/collector/google_health_sleep.go:1). Schema creation is unconditional; network collection and any additional consent scope are gated. Missing credentials retain the current graceful-disable behavior.

**Reuse the existing orchestration, not its short activity duration as a sleep completeness guarantee:**

1. Keep all existing steps/HR calls, order, flags, windows, logs, and error aggregation unchanged. Do not append sleep into the existing activity backfill's success condition.
2. In the same polling goroutine, maintain independent sleep bootstrap-pending state. After existing activity work, attempt seven Chicago days using the existing day-chunk helper; retry sleep bootstrap on its own failure without resetting or suppressing activity bootstrap. Skip zero-length midnight chunks for sleep.
3. For regular and sixth-tick catch-up work, pass the **same captured** logical rolling/today windows to the proposed sleep wrapper. Convert to UTC at its API boundary, as the current polling wrapper does.
4. Expand only the sleep request's lower bound by 48 hours through the proposed [`sleepQueryWindow()`](../services/collector/google_health_sleep.go:1); retain its upper bound exactly. This is a **new explicit sleep-only reconciliation choice**, not current activity behavior. Apply it to backfill chunks too. It catches an overnight session whose start predates Chicago midnight/15-minute rolling windows and tolerates delayed uploads. Log the actual expanded query bounds; never truncate persisted sessions back to the logical chunk.
5. Select the actual verified API filter so every session starting in that expanded range is returned; if the verified API supports overlap semantics, use them and locally validate returned records. Do not assume changing a starts-within filter alone gives unbounded interval overlap. Seven-day bootstrap plus expansion can ingest records starting before the nominal seven-day floor; that is intentional.
6. Call sleep after existing activity network work to avoid delaying this tick's HR/steps. All sleep requests share the existing client/limiter. Sleep failure is logged independently and never escapes in a way that prevents the next activity poll.
7. Add an independent sleep branch to the existing non-debug asynchronous manual backfill trigger, even if activity backfill failed. Preserve its existing response and debug-steps behavior. Do not create another HTTP server or make the core issue provider requests.

The overlap is bounded, not a proof of historical completeness: records uploaded/corrected with starts older than that horizon need manual backfill/restart. Overnight sessions are stored whole; never split one at midnight and call the pieces separate sleep sessions.

### 5.6 Exact new log and counter semantics

Use the existing HR format verbatim except for the stream label. The proposed sleep method emits once per completed attempt, using actual UTC query bounds and the existing five counters:

```text
[GoogleHealth] Sleep %s..%s: raw=%d parsed=%d invalid=%d unchanged=%d written=%d
```

On failure, also emit:

```text
[GoogleHealth] Sleep fetch error: %v
```

- raw: provider session entries encountered across pages, before normalization.
- parsed: valid normalized sessions, including those already stored.
- invalid: rejected/deferred malformed or unfinished session entries.
- unchanged: valid entries whose canonical persisted content did not change.
- written: committed inserted/updated entries, not stage rows, minute buckets, or attempted writes.

On a fully successful attempt, raw equals parsed plus invalid, and parsed equals unchanged plus written. Partial HTTP/decode/DB failures may break the second identity; an accompanying error is mandatory, and uncommitted writes are zero. Emit the all-zero success line for a verified empty result, without logging raw sleep bodies or notes. Keep existing HR, steps, and poll-summary log formats unchanged.

## 6. Core implementation interfaces and HTTP behavior

### 6.1 Records and storage functions

Define the core sleep row/response shape in new [`sleep_telemetry.go`](../services/core/sleep_telemetry.go): numeric ID; source; nullable external identity; UTC start/end; duration; nullable four stage totals and nap boolean; created/updated times. Do not expose the internal hash in public JSON. Use pointers for nullable response fields, without omitting them. Read nullable SQLite columns with nullable SQL types and explicitly convert 0/1/NULL nap values to false/true/null.

Proposed sleep signatures:

```go
func ReadSleepSessionsRange(ctx context.Context, conn *sql.DB, start, end time.Time, source string) ([]SleepSession, error)
func SummarizeSleepSessions(sessions []SleepSession, start, end time.Time) (SleepSummary, error)
func GetSleepSummary24h(ctx context.Context, conn *sql.DB, at time.Time) (SleepSummary, error)
```

Define the core context row and input in new [`context_tags.go`](../services/core/context_tags.go). A record has ID, tag, nullable integer severity, UTC start, nullable UTC end, nullable notes, and created/updated UTC timestamps. Input contains only the five editable fields. Proposed signatures:

```go
func ReadContextTagsRange(ctx context.Context, conn *sql.DB, start, end time.Time, tag string) ([]ContextTag, error)
func GetContextTagByID(ctx context.Context, conn *sql.DB, id int) (*ContextTag, error)
func CreateContextTag(ctx context.Context, conn *sql.DB, input ContextTagInput, now time.Time) (*ContextTag, error)
func PatchContextTag(ctx context.Context, conn *sql.DB, id int, fields map[string]json.RawMessage, now time.Time) (*ContextTag, error)
func DeleteContextTagByID(ctx context.Context, conn *sql.DB, id int) error
```

Patch processing uses raw-message presence to distinguish omission from explicit JSON null. Do **not** use an ordinary nullable pointer alone for patch fields: it would collapse the two states. Load/merge/validate/update the tag within one transaction; do not query another connection while that transaction is open. Missing records use the existing event-not-found sentinel and 404 mapping. Prepared arguments, not interpolated user input, supply all SQL filters/values.

### 6.2 Handlers and exact route strings

Put these handlers and shared range parser in new [`sleep_context_http.go`](../services/core/sleep_context_http.go):

```go
func handleGetSleepSessions(w http.ResponseWriter, r *http.Request)
func handleGetSleepSummary(w http.ResponseWriter, r *http.Request)
func handleContextTagsCollection(w http.ResponseWriter, r *http.Request)
func handleContextTagByID(w http.ResponseWriter, r *http.Request)
func parseSleepContextRange(r *http.Request, now time.Time) (start, end time.Time, err error)
```

Register in the existing mux, not a new router:

| Pattern | Handler | Supported methods |
| --- | --- | --- |
| `/api/sleep/sessions` | [`handleGetSleepSessions`](../services/core/sleep_context_http.go:1) | GET |
| `/api/sleep/summary` | [`handleGetSleepSummary`](../services/core/sleep_context_http.go:1) | GET |
| `/api/context_tags` | [`handleContextTagsCollection`](../services/core/sleep_context_http.go:1) | GET, POST |
| `/api/context_tags/{id}` | [`handleContextTagByID`](../services/core/sleep_context_http.go:1) | GET, PATCH, DELETE |

The existing outer CORS wrapper supplies OPTIONS. Unsupported methods return JSON 405 and an Allow header for that resource. Do not add PUT or a sleep mutation route implicitly.

Common contract rules:

- JSON uses snake_case and application/json. Error body is `{"error":"human-readable message"}` through the existing JSON helper. No raw SQL, token, private notes, or provider body in browser errors.
- Range GETs take start and end query parameters as explicit-offset RFC3339 instants, normalized to UTC. Both absent defaults to the trailing seven elapsed days ending at a single captured current UTC clock; exactly one absent is 400. Require end after start and at most 366 elapsed days. Do not silently truncate results; the bounded session/tag lists return all matching rows without pagination in v1.
- Accept an optional exact source filter for sleep, or exact tag filter for contexts. Empty means all; unsupported enum/filter values are 400. Read responses use empty arrays, never JSON null arrays.
- A session overlaps a requested half-open range when its start is before range end and its end is after range start. A context interval uses the same rule, treating a null end as open-ended. Return full stored intervals, not clipped records.
- Order sleep rows by start descending, then ID descending; order tag rows the same way. Use the fixed canonical text bounds in comparisons. Surface query, scan, iteration, and timestamp-parse errors instead of skipping corrupted records.
- POST/PATCH require one JSON object, reject unknown/read-only fields, trailing JSON, wrong types, and bodies above 16 KiB. Invalid input/ID is 400; missing resource is 404; unavailable DB/new schema or SQLITE_BUSY is 503; unexpected storage errors are 500, with sanitized details logged server-side.
- A new-feature schema failure is 503, not a 200 empty array/zero sleep value. New handlers obtain the current DB at request time and check new-feature readiness. No new global DB path or per-request schema migration.

## 7. Sleep JSON contracts and trailing-24-hour algorithm

### 7.1 Range query

Request example:

```http
GET /api/sleep/sessions?start=2026-12-04T18%3A00%3A00Z&end=2026-12-05T18%3A00%3A00Z
```

HTTP 200 response:

```json
{
  "start_utc": "2026-12-04T18:00:00.000000000Z",
  "end_utc": "2026-12-05T18:00:00.000000000Z",
  "sessions": [
    {
      "id": 17,
      "source": "google_health",
      "external_id": "verified-provider-resource-17",
      "start_utc": "2026-12-05T04:00:00.000000000Z",
      "end_utc": "2026-12-05T11:00:00.000000000Z",
      "duration_min": 420,
      "deep_min": 60,
      "light_min": 240,
      "rem_min": 90,
      "awake_min": 30,
      "is_nap": null,
      "created_at": "2026-12-05T12:00:00.000000000Z",
      "updated_at": "2026-12-05T12:00:00.000000000Z"
    }
  ]
}
```

An unstaged record has all four stage totals null, not zero. Nap false is distinct from null. The illustrated external identity is an application-contract example, not an assertion about Google Health's resource-name syntax.

### 7.2 Trailing summary

Request: `/api/sleep/summary?at=2026-12-05T18%3A00%3A00Z`. The optional at parameter is an explicit-offset RFC3339 anchor; absent uses one captured current UTC clock. It always denotes a trailing **24 elapsed hours**, not a Chicago/browser calendar day. Other range parameters are not supported on this endpoint. Summary reads all stored sources; manual is currently only a reserved source.

HTTP 200 response for three disjoint sessions:

```json
{
  "start_utc": "2026-12-04T18:00:00.000000000Z",
  "end_utc": "2026-12-05T18:00:00.000000000Z",
  "data_available": true,
  "total_duration_min": 510,
  "duration_basis": "session_intervals",
  "session_count": 3,
  "nap_count": 1,
  "unclassified_count": 0,
  "latest_end_utc": "2026-12-05T16:30:00.000000000Z",
  "overlap_deduplicated": false
}
```

Exact algorithm:

1. Query all sessions overlapping the trailing interval, including sessions starting before its lower bound.
2. Clip a working copy of each interval to the requested bounds. Do not change stored sessions, stage totals, or full-session duration.
3. Sort clipped intervals by start/end and compute their union duration in nanoseconds, then convert to fractional minutes. Include every fragment and nap, regardless of whether nap classification is known. Do not take just the most recent/main session or simply sum overlapping durations.
4. Session count is the number of overlapping stored records; nap count counts explicit true; unclassified count counts null nap classification. Counts describe records, while duration describes the union. The deduplication flag is true if the unmerged durations exceed their union.
5. Latest end is the latest clipped end within this window. Empty data returns false availability, null total duration/latest end, zero counts, and false deduplication. It does not assert that the person slept zero minutes or that collection was healthy.

Concrete acceptance fixture at 2026-12-05 18:00Z: sessions 04:00–07:00, 08:00–13:00, and a nap 16:00–16:30 produce 180 + 300 + 30 = **510 minutes**, three sessions, one nap. A session crossing the lower bound contributes only its overlapping portion. Repeated/overlapping provider/manual rows must not push the total above 1,440 minutes.

**Do not return a fabricated trailing stage breakdown.** The schema retains per-session stage totals, not stage positions. A session clipped at a 24-hour boundary cannot yield exact clipped deep/REM/awake totals from those columns; proportional allocation would invent data. Stage totals are returned only on full session records. Summary duration is elapsed recorded session time, including awake portions, not a clinical estimate of actual sleep.

## 8. Context-tag JSON contracts and semantics

### 8.1 Input validation and daily semantics

- Allowed tag values are exactly illness, high_stress, poor_sleep, travel, alcohol, custom. No arbitrary enum strings.
- Severity is null or an integer 1, 2, or 3, displayed as mild/moderate/severe. It is metadata, never a numerical model multiplier. Omitted severity on creation means unknown, not mild.
- Start is required and must be an explicit-offset RFC3339 instant. End is null/omitted for an **ongoing** annotation, otherwise strictly later than start. Future end times for today's annotation are allowed.
- Notes are null or a string up to 2,000 Unicode characters after trimming. Blank notes normalize to null. A custom tag must have nonblank descriptive notes after creation or patch merge.
- A daily UI entry sends the selected browser-local midnight and the next calendar midnight converted to UTC. This naturally gives 23/25-hour DST days; never add a fixed 24 hours or silently use the collector's Chicago timezone for a traveling user.
- Ongoing is an explicit UI option, visibly labeled. Null end does not mean an inferred calendar day or expire automatically. The schema has no timezone column, so the backend cannot reconstruct a local-day end from a UTC start; require the daily UI to send both bounds.
- Multiple tags/intervals can overlap. No automatic tag creation from measured sleep, no automatic exclusions, and no grading/scoring based on annotations.

### 8.2 GET collection and resource

Request example:

```http
GET /api/context_tags?start=2026-12-05T06%3A00%3A00Z&end=2026-12-06T06%3A00%3A00Z&tag=illness
```

HTTP 200:

```json
{
  "start_utc": "2026-12-05T06:00:00.000000000Z",
  "end_utc": "2026-12-06T06:00:00.000000000Z",
  "context_tags": [
    {
      "id": 42,
      "tag": "illness",
      "severity": 2,
      "start_utc": "2026-12-05T06:00:00.000000000Z",
      "end_utc": "2026-12-06T06:00:00.000000000Z",
      "notes": "Cold symptoms",
      "created_at": "2026-12-05T14:00:00.000000000Z",
      "updated_at": "2026-12-05T14:00:00.000000000Z"
    }
  ]
}
```

GET `/api/context_tags/42` returns that single record directly with 200, or JSON 404 if absent. Range inclusion is interval overlap, not just starts-within: an ongoing illness started yesterday must appear today. An interval ending exactly at query start is excluded; one starting exactly at query end is excluded.

### 8.3 POST

Request to `/api/context_tags`:

```json
{
  "tag": "illness",
  "severity": 2,
  "start_utc": "2026-12-05T00:00:00-06:00",
  "end_utc": "2026-12-06T00:00:00-06:00",
  "notes": "Cold symptoms"
}
```

Return 201, Location `/api/context_tags/42`, and a mutation envelope with status created, numeric ID, and context_tag containing the full canonical record shown above. Do not accept client-supplied ID/audit timestamps. Creation is not an upsert: each successful POST creates a new annotation. The UI disables duplicate submission and does not automatically retry a POST after an ambiguous network failure.

### 8.4 PATCH

Request to `/api/context_tags/42`:

```json
{
  "severity": null,
  "end_utc": null,
  "notes": "Symptoms continuing"
}
```

Return 200 with status updated, ID, and context_tag containing the full updated record. Omitted fields are unchanged; null clears nullable severity/end/notes. Null tag/start is invalid. Validate the merged start/end and custom-note requirements before writing. Preserve created time; update updated time only for a material content change. An empty or equivalent patch is a successful no-op returning the current record. Unknown keys, wrong types, and malformed JSON return 400 without a partial write.

Example mutation envelope shape, where context_tag is the complete row rather than a partial patch:

```json
{
  "status": "updated",
  "id": 42,
  "context_tag": {
    "id": 42,
    "tag": "illness",
    "severity": null,
    "start_utc": "2026-12-05T06:00:00.000000000Z",
    "end_utc": null,
    "notes": "Symptoms continuing",
    "created_at": "2026-12-05T14:00:00.000000000Z",
    "updated_at": "2026-12-05T15:00:00.000000000Z"
  }
}
```

### 8.5 DELETE

DELETE `/api/context_tags/42` returns 200 with `{"status":"deleted","id":42}`. Repeating against a missing ID returns 404, following existing CRUD behavior. This is an explicit user deletion of a new annotation only, not a destructive migration or deletion from any existing table.

No context mutation response contains replayed_from, physiological state, recommended dose, or optimizer information. Deleting illness cannot delete an independently existing illness exclusion.

## 9. UI plan

### 9.1 Types and client wrappers

Append separate sleep/context types in [`types.ts`](../ui/src/types.ts): sleep-session row, sleep-range envelope, trailing-summary response, context-tag enum/row, context-range envelope, create payload, patch payload, and mutation envelope. Mirror the JSON exactly, with explicit nullable fields and optional patch properties. Do not extend the existing replay-affecting editable-event union.

Add these signatures to [`api.ts`](../ui/src/api.ts), using its current request/post/patch/delete helpers and query-parameter encoding:

```ts
fetchSleepSessions(start: string, end: string, signal?: AbortSignal): Promise<SleepSessionsResponse>
fetchSleepSummary(at?: string, signal?: AbortSignal): Promise<SleepSummaryResponse>
fetchContextTags(start: string, end: string, signal?: AbortSignal): Promise<ContextTagsResponse>
fetchContextTag(id: number, signal?: AbortSignal): Promise<ContextTag>
createContextTag(payload: ContextTagCreatePayload): Promise<ContextTagMutationResponse>
patchContextTag(id: number, payload: ContextTagPatchPayload): Promise<ContextTagMutationResponse>
deleteContextTag(id: number): Promise<{ status: 'deleted'; id: number }>
```

Do not alter the base URL behavior in this feature. New read failures must remain distinguishable from a valid empty response and propagate aborts without toasts.

### 9.2 Compact daily control

New [`ContextTagPanel.tsx`](../ui/src/components/shared/ContextTagPanel.tsx) owns its form, separate context list, and mutation state. Its props are a compact/history variant, optional History start/end bounds, telemetry refresh key, mutation callback, and the existing success/error notification callback.

- Dashboard mounts the compact variant after the quick-action strip and before Recent Activity. Show a compact Context / Add tag control with selected local day, six allowed tags, unspecified/1/2/3 severity, notes, and Save. Expand date/time or ongoing controls on demand.
- Default is Today for the displayed browser timezone. Display that timezone and the ongoing option explicitly. A custom selection requires descriptive notes.
- Show selected-day tag chips with severity and text notes, plus edit/delete actions. Use a local editor/confirmation UI, not the clinical event modal. Render notes as text, never HTML.
- On successful mutation, refresh only observational data and notify through the app's existing callback. Preserve form values and show an inline error if saving fails. Disable Save/Delete while a mutation is pending; do not optimistically delete before success.

### 9.3 Sleep display and History

New [`SleepTelemetry.tsx`](../ui/src/components/shared/SleepTelemetry.tsx) exports a sleep-summary chip and a range-based read-only session table. Each owns its loading/error state and abortable fetches.

- Put the chip in Dashboard's existing slow-changing status strip. Label it **Sleep sessions (24h)**, format union minutes as hours/minutes, and show session count, last recorded end, and nap classification details in secondary text/details. Tooltip: elapsed recorded session intervals, including awake periods; not a measured time-asleep estimate.
- A successful empty summary shows No sleep recorded, not 0h. An endpoint/network/schema error shows Sleep unavailable with retry affordance; an older backend's missing route must not break Dashboard. Last fetched time is a UI refresh time, not provider-sync freshness.
- Poll the mounted visible Dashboard observations at the established 60-second cadence with abort/in-flight protection; never add them to the clinical Promise-all loader. Context/summary requests must fail independently. Clean up timers and stale requests on unmount/window change.
- In the **inline History branch of the app**, mount the session table and history-variant context panel as siblings after the existing event log. They use the same selected 24/48/168-hour range, capture common bounds per refresh, and remain available even when there are no glucose readings. Show complete session bounds, elapsed minutes, four nullable stage totals, source, and nap true/false/unknown. No sleep edit/delete controls.
- Add an independent telemetry-version counter/callback in the app; pass it to Dashboard/History observational components. Do not use the clinical event-mutation callback, which currently reloads clinical history/current-state inputs in [`App.tsx`](../ui/src/App.tsx:1009). Context edits must not clear results, run optimization, or request replay.
- Reuse panel, input-group, status-chip, event-log-table, and action-button styling from the existing stylesheet, but give new layouts a sleep-context prefix. Avoid copying event-log language about automatic replay. Check mobile wrapping, keyboard labels, focus management, dark/light modes, and long notes.

No telemetry-driven changes to physiology, trends, leaderboard, exclusion overlays, glucose chart domains, or scoring badges are included.

## 10. Exact test plan and validation

### 10.1 Fixtures and test isolation

- Collector can reuse [`newGlookoTestDB()`](../services/collector/glooko_test.go:178), which initializes an in-memory DB, restricts it to one connection, and closes it during cleanup. New schema migration tests instead open minimal temporary-file DBs directly so they exercise the new initializer independently of legacy startup side effects.
- Network tests reuse [`newGoogleHealthTestClient()`](../services/collector/google_health_test.go:243): mock server, injected base URL/client, permissive limiter. Never contact a live provider or load credentials.
- Core handler tests use the existing temporary-file setup and JSON recorder helper described in §2.4, with the real mux and CORS wrapper. Pure query tests use explicit temporary connections and clocks. No production DB reads/writes, server startup, autonomous trainer, or system-ID job.
- Single-connection tests must close result sets before starting other operations and must never call a DB-level query from inside a transaction; use transaction methods. Concurrent migration tests need a file DB and two separately opened handles.

### 10.2 Schema tests

In new [`collector/sleep_context_schema_test.go`](../services/collector/sleep_context_schema_test.go) and [`core/sleep_context_schema_test.go`](../services/core/sleep_context_schema_test.go), cover:

- Fresh apply and repeated apply: exact required column sets, constraints, both uniqueness rules, indexes, one new ledger row, unchanged first audit times/IDs after reapply.
- Existing-table preservation: snapshot schema definitions and all values/IDs of seeded legacy tables, basal telemetry/state/attempts and ledger rows, parameter row 1318/champion flag, and existing sleep/context rows; apply only the new migration twice and compare logically byte-for-byte. Do not compare whole SQLite file hashes because additive schema legitimately changes the file.
- Core/collector DDL parity: parse the other module's new source file as Go syntax and extract the literal DDL/migration-ID constants; compare exact bytes/hash to the local values. Each package also runs its own initializer tests, so this is not mistakenly testing the same initializer twice.
- Nil handle, checksum mismatch, incompatible pre-existing columns/indexes/constraints, and missing objects after a recorded migration must fail without modifying legacy/new rows or committing a ledger success.
- Compatible interrupted creation is adopted additively; two initializers racing on a temporary file serialize safely or return an explicit retriable busy failure, never partial success. Readiness on a fresh/replaced handle is rechecked, not inherited from another test.

### 10.3 Collector transport, normalization, persistence, and scheduling

| New test file | Required assertions |
| --- | --- |
| [`google_health_sleep_test.go`](../services/collector/google_health_sleep_test.go) | Verified real-shape fixtures with and without stage breakdowns; string/number handling only where the verified schema permits it; full-bound UTC normalization across offsets/DST; explicit zero versus null stage/nap values; no stage-order/raw-JSON hash sensitivity. Invalid timestamps, reversed bounds, unfinished records, negative/nonfinite/inconsistent stage totals, unknown stage enums, and duplicate/overlapping stages follow §5.3. |
| [`google_health_sleep_test.go`](../services/collector/google_health_sleep_test.go) | Mock server asserts the **verified** exact path/filter/page-size/token parameters and unchanged bounds across pages; full page traversal, empty intermediate/final pages, repeated-token failure, 401/403/429/500, malformed JSON, unexpected envelope, and body-read failure all have explicit outcomes. HTTP failure cannot become an empty successful result. |
| [`sleep_store_test.go`](../services/collector/sleep_store_test.go) | First sync writes N rows; identical re-sync writes zero, counts N unchanged, and preserves IDs/hash/created/updated times. Corrected stages/nap update the same row and updated time. Same external identity with corrected bounds updates rather than duplicates. Missing identity uses the required interval key. Colliding identities fail without deletion. Equivalent offsets and ordering yield the same hash; null-to-zero is a real content change. |
| [`sleep_store_test.go`](../services/collector/sleep_store_test.go) | A forced DB/commit/constraint failure rolls back all writes in the window and reports zero committed writes. Adjacent sessions and legitimate fragments survive; no proximity merge. Legacy activity/basal/parameter tables remain unchanged. |
| [`google_health_sleep_polling_test.go`](../services/collector/google_health_sleep_polling_test.go) | Gate off means no sleep HTTP calls; gate on uses the existing client/limiter. Frozen rolling/today/day chunks pass through the 48-hour sleep-only expansion and UTC boundary; exact-midnight zero-length chunks are skipped; 23/25-hour Chicago days retain existing calendar semantics. Overnight and prior-day late uploads are recovered within the stated horizon. |
| [`google_health_sleep_polling_test.go`](../services/collector/google_health_sleep_polling_test.go) | Sleep bootstrap failure retains its own retry state but does not reset successful activity bootstrap; sleep errors cannot suppress HR/steps. Existing manual non-debug trigger schedules both branches independently; debug remains steps-only. Capture the exact Sleep log format and five counter values for new/unchanged/invalid/empty/error results without payload leakage. |

Scheduling helpers may be exercised through deterministic functions/fake clocks rather than starting the endless production polling goroutine. Keep such seams local to the added sleep branch; do not change existing activity test expectations to accommodate accidental sleep requests.

### 10.4 Core sleep, tags, HTTP, and isolation

| New test file | Required assertions |
| --- | --- |
| [`sleep_telemetry_test.go`](../services/core/sleep_telemetry_test.go) | Fragmented sessions plus nap fixture gives exactly 510 minutes, three sessions, one nap in trailing 24h; all fragments count even with unknown nap classification. Partial lower/upper boundary overlap is clipped correctly; touching intervals contribute no duplicated time; overlapping sources are unioned; maximum is 1,440 minutes. |
| [`sleep_telemetry_test.go`](../services/core/sleep_telemetry_test.go) | With/without stages returns full stored nullable totals and identical interval-based duration. Boundary clipping does not prorate totals or expose invented summary stages. Empty is unavailable/null duration, not zero sleep. Subsecond precision, offset normalization, fixed 24 elapsed hours across DST, ordering, optional source filtering, and SQL/scan/iteration failures are covered. |
| [`context_tags_test.go`](../services/core/context_tags_test.go) | Create/read/patch/delete round trip for all six tag kinds; severity null/1/2/3; notes null/blank/custom validation; audit-time and stable-ID behavior; omitted patch fields versus explicit null; no-op patch; invalid merged bounds; nullable ongoing end. No partially applied updates. |
| [`context_tags_test.go`](../services/core/context_tags_test.go) | Range overlaps: interval spanning the range, ongoing illness started before the range, daily annotation, adjacent boundary exclusions, tag filter, descending stable order, and empty list. Seed explicit 23/25-hour daily UTC intervals to prove backend acceptance without assuming days are 24h. |
| [`sleep_context_http_test.go`](../services/core/sleep_context_http_test.go) | Real route strings dispatch correctly; GET list/resource, POST 201 plus Location, PATCH 200 full row, DELETE 200 and repeat 404; invalid IDs/enums/severity/notes/timestamps/ranges/unknown fields/null required fields/trailing JSON/oversize body fail without writes; unsupported methods 405 plus Allow; OPTIONS/CORS permits PATCH/DELETE. |
| [`sleep_context_http_test.go`](../services/core/sleep_context_http_test.go) | Default range and explicit summary anchor, nullable JSON fields, empty arrays/envelopes, omitted hash, 503 schema/DB/busy failures versus valid empty 200, and sanitized 500 errors. Reconnect to another temporary DB uses its schema/data, not a stale captured handle. |
| [`sleep_context_observational_test.go`](../services/core/sleep_context_observational_test.go) | Seed parameter row 1318/champion flag, legacy events, exclusions, predictions, optimizer cache/dose-history sentinels. Exercise all context mutations and sleep reads; assert all legacy rows/sentinels and the clinical live-state fingerprint remain unchanged. Context illness neither creates nor deletes exclusions. No mutation response contains replay/state fields. |

Run existing clinical/replay/HR-observational suites unchanged as regression checks. Do not update model/scoring expectations, retune parameters, or promote another champion to make a test pass.

### 10.5 UI acceptance and build checks

There is no configured UI unit-test runner in the current manifest; adding one is not a hidden prerequisite of this additive feature. Required browser acceptance checks:

- Create today's illness and custom tags, select unspecified/each severity, edit notes, clear nullable fields, switch to ongoing, delete with confirmation, and inspect History after switching tabs. A missing backend route produces an observational unavailable state, not a crashed Dashboard.
- A day chosen on spring/fall DST boundaries sends the actual two local midnights in UTC. Daily and ongoing are visibly distinct. Multiple annotations are allowed; double-click cannot submit twice while pending.
- Fragmented sleep plus nap displays 8h 30m; unknown stages/nap render as unknown, explicit zero as zero. Missing/error sleep is never 0h. Read-only sleep rows show original full bounds/stage totals.
- Mount/unmount, range changes, document hiding/resuming, and failed/aborted requests do not leak timers, show stale results, or block glucose rendering. Clinical event controls retain their existing replay behavior; context controls never invoke those hooks.
- Check phone-width wrapping, dark/light themes, keyboard operation, deletion focus return, long Unicode notes, and literal-text rendering of HTML-like notes.

Suggested implementation validation commands below are **not executed by this design task**. Run from the repository root, against disposable test DBs, after selecting/confirming Go 1.26.8; CGO and a C compiler are required for mattn SQLite.

```sh
GOTOOLCHAIN=go1.26.8 go version
GOTOOLCHAIN=go1.26.8 CGO_ENABLED=1 go test -mod=readonly -count=1 ./services/collector/...
GOTOOLCHAIN=go1.26.8 CGO_ENABLED=1 go test -mod=readonly -count=1 ./services/core/...
GOTOOLCHAIN=go1.26.8 CGO_ENABLED=1 go test -mod=readonly -race -count=1 ./services/collector ./services/core
GOTOOLCHAIN=go1.26.8 CGO_ENABLED=1 go build -mod=readonly -o /tmp/betadaemon-collector-telemetry ./services/collector
GOTOOLCHAIN=go1.26.8 CGO_ENABLED=1 go build -mod=readonly -o /tmp/betadaemon-core-telemetry ./services/core
npm --prefix ui run build
npm --prefix ui run lint
```

The existing make test target alone is insufficient because it omits collector tests. Establish any pre-existing test/lint failures before implementation; do not “fix” protected model code under this task. Do not run the backend, collector, benchmarks, migrations, or autonomous pipelines against the production DB as a validation shortcut.

## 11. Risks, assumptions, unresolved evidence, and rollout

| Issue | Decision / required follow-up |
| --- | --- |
| Unverified external sleep contract | **Enablement blocker.** Resolve exact endpoint/filter/envelope/permission/identity/stage mapping with discovery and a redacted fixture before wiring real requests. Local schema/core/UI work can proceed against the specified application contracts. No external API was queried during inspection. |
| Go 1.26.8 claim | Source declarations are 1.23; a diagnostic runner explicitly uses 1.26.8; Docker builds use 1.23. Active runtime/install was not independently checked. Select and record 1.26.8 for implementation validation; deployment toolchain pinning is a separate infrastructure decision. |
| Session time versus time asleep | Required duration is defined as elapsed session time. Stages remain nullable; exact trailing stage/asleep totals are impossible from session totals alone when clipping boundaries. The UI must not imply otherwise. A different clinical metric would require a separately reviewed contract/storage extension. |
| Delayed/corrected uploads | Sleep-only 48-hour expansion is a proposed bounded recovery policy, not a measured provider SLA. Older updates/deletions are not guaranteed to reconcile automatically. Provider deletions are not inferred from an empty page and never trigger deletion of stored sessions. |
| Provider identity and duplicates | Required source/start/end uniqueness collapses identical-bound same-source records. Different non-null identities at those bounds are explicit collisions; stable-ID bounds corrections are handled without deletion. Missing stable IDs cannot distinguish a corrected interval from a genuinely new one. Verify whether multiple apps/devices require a richer future provenance model. |
| Permissions and consent | Existing HR/steps scopes may or may not cover sleep. A refresh token cannot gain an ungranted scope; if a verified additional scope is required, request it conditionally and have the operator re-consent. A 403 is not “no sleep”. |
| Multi-account assumption | Current integration uses users/me and a single provider-token slot. Required new schema has no patient/account key. This design assumes the same existing single-user DB deployment; do not silently reuse it for multiple accounts. |
| Polling load and concurrency | Sleep adds requests and a small post-activity delay, all under the existing per-client limiter. Existing manual backfill can run concurrently with polling; the limiter is not process-global. Unique indexes, transactions, busy failure reporting, and later retries protect storage; do not expand this task into a limiter/auth overhaul. |
| Health reporting | Stored sleep/audit timestamps do not prove recent successful polling or completeness. Existing Google Health sync status is activity-based and has its own token-expiry limitations. No new healthy/coverage claims are added without durable sleep attempt/success metadata in a separately reviewed increment. |
| Daily/ongoing interpretation | Daily controls send explicit browser-calendar-day bounds; null end deliberately means ongoing. This is a product choice recorded by the design, not something inferred from a UTC timestamp. Severity and notes remain optional except custom description. |
| Security and privacy | Existing API is unauthenticated with permissive CORS and a localhost UI base. This feature inherits the current trusted-local deployment assumption; do not expose private notes externally without a separate auth/deployment review. New logs must not dump sleep bodies, tokens, or annotation text. |
| Schema mismatch/readiness | Fail only new feature operations, preserve existing tables/rows, and return/log explicit errors. Do not repair mismatches by replacing tables, rewriting ledger history, or deleting conflicts. |
| Compose coverage | Current compose does not deploy collector. Confirm the independently running collector points at the same persistent DB as core and has timezone data/OAuth consent; a core-only deployment cannot collect sleep. |

Implementation order and acceptance gates:

1. Resolve the sleep wire/permission evidence and confirm the chosen validation toolchain. Keep sleep collection disabled until verified fixtures pass.
2. Add and test the new migration in both modules, including preservation/parity/concurrency checks; leave the basal migration unchanged.
3. Add pure sleep normalization/hash/upsert and mocked transport tests, then isolated polling/manual-backfill hooks. Confirm HR/steps contracts/logs remain unchanged.
4. Add core range readers, exact summary algorithm, independent context CRUD, handlers, and real-mux tests. Prove observational isolation, including Champion 1318 preservation.
5. Append typed UI wrappers and mount the independent Dashboard/inline-History panels. Complete the explicit browser/build checks without changing clinical event hooks.
6. Deploy additive schema/API/UI with collection off. After permission and fixtures are verified, enable sleep, inspect its five-counter logs, and verify repeated fetches report unchanged rather than duplicate rows. Absence of sleep data remains distinguishable from sync failure.
7. Roll back by disabling collection/reverting the new UI/API code while retaining new tables, ledger, and all data. No destructive migration or change to Champion 1318 is part of rollout or rollback.
