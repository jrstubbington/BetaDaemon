# Meal Builder and Food Library upgrade — implementation specification

> [!NOTE]
> **Status: Implemented** — preserved as a historical design/implementation specification; source line numbers below reflect the pre-implementation checkout.

**Status:** specification only; no production implementation or migrations have been executed. Source citations refer to the inspected checkout; line numbers will move during implementation. New-file links identify planned locations, not existing declarations. All paths in links are relative to this document.

## 1. Goal, boundaries, and acceptance examples

Allow arithmetic/fractions directly in meal quantities, switching among base servings, grams, item counts, and optional named portions. Nutrition remains defined **per existing base serving**. A named portion is a multiplier of that serving, never a second nutrition basis.

### Non-negotiable guardrails

- **Do not modify ODE model physics, EnKF, optimizer algorithms, MPC, evaluation scoring, or Champion 1318**, including its parameters, selection, fixtures, or stored database record. Do not modify model/filter/optimizer/MPC/solver packages or evaluation implementations. Updating the UI's numeric meal-input preparation is allowed; changing downstream clinical calculations is not.
- **SQLite schema changes are additive only.** Preserve every existing food, meal, meal-food link, and log, including IDs, nutrition values, timestamps, and scoring provenance. No table rebuild, rename, destructive downgrade, or startup data rewrite.
- **Never use JavaScript [`eval()`](../ui/src/quantity.ts:1), [`new Function()`](../ui/src/quantity.ts:1), dynamic code generation, or a general scripting engine.** Implement the small, bounded arithmetic parser in §6.
- Do not reinterpret stored meal macros, recompute historical meals from current food metadata, or automatically add Small/Medium/Large to existing foods.

Acceptance fixture: one base serving of Dinner rolls is 6 rolls, weighs 90 g, and has 30 g carbohydrate, 3 g fat, 6 g protein, 2 g sugar, and 1 g fiber.

| Entry | Expected multiplier | Expected carbohydrate |
|---|---:|---:|
| 1/2 servings | 0.5 | 15 g |
| 16 rolls | 16 / 6, unrounded | 80 g |
| 90 + 45 g | 1.5 | 45 g |
| 2 × Large, where Large is 1.5 base servings | 3 | 90 g |
| (10 + 6) / 2 rolls | 8 / 6, unrounded | 40 g |

The count example shows a hint of “= 2.67x”; **2.67 is presentation only**, not the value sent to the backend.

## 2. Inspected architecture and integration points

| Area | Current implementation and implication |
|---|---|
| Food schema and persistence | [`FoodItem`](../services/core/foodlib/store.go:22), [`FoodUpsertRequest`](../services/core/foodlib/store.go:55), and [`EnsureSchema()`](../services/core/foodlib/store.go:128) are in the Food Library package. Existing optional request pointers preserve omitted metadata on PUT. |
| Food routes | [`Handler.RegisterRoutes()`](../services/core/foodlib/handlers.go:33) registers the collection endpoint. [`handleFoods()`](../services/core/foodlib/handlers.go:42) implements GET/POST/PUT/DELETE; GET returns an array and POST/PUT return one food, all with success status 200. There is no current individual-food GET route. |
| Core route wiring | [`buildAPIMux()`](../services/core/main.go:2057) constructs a provider-backed food store and registers its handler at [the existing call site](../services/core/main.go:2134). No new endpoint is necessary for portions. |
| DB initialization | [`main()`](../services/core/main.go:2459) calls [`InitDB()`](../services/core/history.go:31) at [startup](../services/core/main.go:2478). That calls [`configureDB()`](../services/core/history.go:47), which calls the Food Library schema initializer at [the existing schema call site](../services/core/history.go:115). DB reopening is also owned by [`reconnectDB()`](../services/core/history.go:1112), not by the API route file. |
| Migration conventions | Food Library uses column inspection and guarded ALTER statements in [`EnsureSchema()`](../services/core/foodlib/store.go:150). Separate telemetry migrations use pinned connections, immediate transactions, and a checksum ledger: [`ApplyBasalTelemetrySchema()`](../services/core/basal_schema.go:244) and [`ApplySleepContextTelemetrySchema()`](../services/core/sleep_context_schema.go:172). Extend the **existing food-specific convention**, not either telemetry ledger or its checksummed DDL. |
| Existing backfill | [`BackfillScores()`](../services/core/foodlib/backfill.go:48) and [its tests](../services/core/foodlib/backfill_test.go:173) concern food-quality metadata, with protected provenance and no timestamp bump. Startup invokes that separate backfill [after DB initialization](../services/core/main.go:2480). Serving inference must not be attached to it or change its behavior. |
| UI transport/types | Food CRUD wrappers are in [`api.ts`](../ui/src/api.ts:165), but actual food interfaces are in [`types.ts`](../ui/src/types.ts:10). Logging currently accepts an unknown payload in [`logMeal()`](../ui/src/api.ts:305). |
| Meal Builder ownership | [`App.tsx`](../ui/src/App.tsx:655) owns food data and meal components. The visible servings-only rows are [here](../ui/src/App.tsx:1963). Meal-only logging scales macros [here](../ui/src/App.tsx:1234), and simulation/optimization prepares macros independently [here](../ui/src/App.tsx:1363). |
| Execute/log path | [`OptimizeResultsPanel.tsx`](../ui/src/components/optimize/OptimizeResultsPanel.tsx:376) independently resolves meal macros, then sends numeric food links [here](../ui/src/components/optimize/OptimizeResultsPanel.tsx:492). This third path must not retain obsolete quantity math. Bolus calculation, delivery scheduling, and dose overrides remain untouched. |
| Dashboard | [`DashboardTab.tsx`](../ui/src/components/tabs/DashboardTab.tsx:860) only navigates to meal entry; it does **not** own Meal Builder state. No production change is needed there. |
| Active Food Library editor | [`FoodLibraryWorkspace.tsx`](../ui/src/components/FoodLibrary/FoodLibraryWorkspace.tsx:534) mounts [`ScanAddFoodModal.tsx`](../ui/src/components/FoodLibrary/ScanAddFoodModal.tsx:210), whose draft factories and save payload must be extended. Changing only the older modal would miss the active workflow. |
| Older editor | [`FoodLibraryModal.tsx`](../ui/src/components/modals/FoodLibraryModal.tsx:20) has its own form and raw fetch calls. It has no current importer in the inspected UI search, but is explicitly in scope and must share the serving/portion controls and preserve metadata. |
| UI tooling | [`package.json`](../ui/package.json:6) has build/dev/lint/preview scripts but **no test script, Vitest, or Jest**. Build is TypeScript project compilation followed by Vite 8. [`vite.config.ts`](../ui/vite.config.ts:6) includes PWA generation. Tests should use a separate configuration to avoid running PWA work. |

## 3. Exact implementation file inventory

These are planned implementation changes. This specification itself is the only file changed by the planning task.

### Backend production files

| Action | File | One-line purpose |
|---|---|---|
| Modify | [`services/core/foodlib/store.go`](../services/core/foodlib/store.go) | Extend food schema/structs/selects/scans; coordinate atomic parent-and-portion writes and raw-versus-effective reads. |
| Modify | [`services/core/foodlib/handlers.go`](../services/core/foodlib/handlers.go) | Return the extended food contract and map typed validation failures to existing HTTP 400 error envelopes. |
| Create | [`services/core/foodlib/portions.go`](../services/core/foodlib/portions.go) | Define portion DTOs, additive child-table/index/trigger DDL, validation, batched reads, and transactional collection reconciliation. |
| Create | [`services/core/foodlib/serving.go`](../services/core/foodlib/serving.go) | Implement pure, conservative serving-description inference and non-destructive effective metadata resolution. |
| Create | [`services/core/foodlib/optional.go`](../services/core/foodlib/optional.go) | Decode presence-aware nullable fields for the two new scalar metadata properties. |

No production edits to [`main.go`](../services/core/main.go), [`history.go`](../services/core/history.go), [`backfill.go`](../services/core/foodlib/backfill.go), either telemetry schema file, or scanner clients are required. The existing initialization and route calls reach the extended store. Scanner previews for existing foods already embed the full saved food; new scans can continue using their description and weight until saved.

### UI production and tooling files

| Action | File | One-line purpose |
|---|---|---|
| Modify | [`ui/src/types.ts`](../ui/src/types.ts) | Add food portion/request types, optional serving metadata, editable quantity rows, and resolved component display metadata. |
| Modify | [`ui/src/api.ts`](../ui/src/api.ts) | Preserve the existing routes and normalize an absent portions array to an empty array when fetching older-server foods. |
| Create | [`ui/src/quantity.ts`](../ui/src/quantity.ts) | Export the pure safe arithmetic evaluator without React, browser, or backend dependencies. |
| Create | [`ui/src/mealQuantity.ts`](../ui/src/mealQuantity.ts) | Centralize unit choices, conversion factors, multiplier resolution, macro scaling, and numeric/display formatting. |
| Create | [`ui/src/components/MealBuilder/MealQuantityInput.tsx`](../ui/src/components/MealBuilder/MealQuantityInput.tsx) | Render the controlled text quantity, unit dropdown, validation, and resolved multiplier hint. |
| Modify | [`ui/src/App.tsx`](../ui/src/App.tsx) | Own editable rows, derive validated numeric meal components/live totals, and use them for all meal input/submission paths. |
| Modify | [`ui/src/components/optimize/OptimizeResultsPanel.tsx`](../ui/src/components/optimize/OptimizeResultsPanel.tsx) | Consume resolved components and shared scaling for Save/Execute without touching scheduling or dosing logic. |
| Create | [`ui/src/components/FoodLibrary/foodServingForm.ts`](../ui/src/components/FoodLibrary/foodServingForm.ts) | Define serving/portion drafts, dirty tracking, auto/manual multiplier transitions, validation, and payload serialization. |
| Create | [`ui/src/components/FoodLibrary/FoodServingFields.tsx`](../ui/src/components/FoodLibrary/FoodServingFields.tsx) | Share optional serving weight/count/unit inputs and the collapsible named-portions editor across both modals. |
| Modify | [`ui/src/components/FoodLibrary/ScanAddFoodModal.tsx`](../ui/src/components/FoodLibrary/ScanAddFoodModal.tsx) | Integrate shared drafts/controls with manual entry, food editing, scanner review, and save payloads. |
| Modify | [`ui/src/components/modals/FoodLibraryModal.tsx`](../ui/src/components/modals/FoodLibraryModal.tsx) | Integrate the same controls and payload rules, using existing API helpers to surface non-200 save errors. |
| Modify | [`ui/src/components/FoodLibrary/FoodLibraryWorkspace.tsx`](../ui/src/components/FoodLibrary/FoodLibraryWorkspace.tsx) | Show serving-count and portion summaries in the inspector and retain the complete food when adding a meal row. |
| Modify | [`ui/src/index.css`](../ui/src/index.css) | Add responsive quantity/editor layouts, error/hint styles, and narrow-screen wrapping using existing theme variables. |
| Modify | [`ui/package.json`](../ui/package.json) | Add compatible pinned test dependencies and a non-watch test script using the existing Node wrapper. |
| Modify | [`ui/package-lock.json`](../ui/package-lock.json) | Lock the chosen test dependency versions without upgrading unrelated production dependencies. |
| Create | [`ui/vitest.config.ts`](../ui/vitest.config.ts) | Configure isolated Node utility tests and per-file DOM component tests without loading the PWA plugin. |

Keep [`DashboardTab.tsx`](../ui/src/components/tabs/DashboardTab.tsx), [`NutritionFactsCard.tsx`](../ui/src/components/FoodLibrary/NutritionFactsCard.tsx), existing scanner recognition logic, and optimizer/simulation transport contracts unchanged. The nutrition card continues showing base-serving macros. The older [`FastAddModal.tsx`](../ui/src/components/modals/FastAddModal.tsx) can retain its resolved single-serving callback; the currently rendered Fast Add is inline in [`App.tsx`](../ui/src/App.tsx:3239) and must initialize editable rows through the shared factory.

Test files and their cases are listed in §9; they are part of the implementation inventory.

## 4. Current schema and exact additive migration approach

### 4.1 Current effective foods schema

The initial table is created at [`store.go:133`](../services/core/foodlib/store.go:133); the guarded migrations at [`store.go:155`](../services/core/foodlib/store.go:155) produce the following effective schema. Physical column order can differ on old databases; queries must continue to use explicit columns.

```sql
CREATE TABLE foods (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    name TEXT NOT NULL UNIQUE,
    category TEXT NOT NULL DEFAULT 'Uncategorized',
    serving_desc TEXT NOT NULL,
    carbs_g REAL NOT NULL,
    fat_g REAL NOT NULL,
    protein_g REAL NOT NULL,
    sugar_g REAL NOT NULL,
    fiber_g REAL NOT NULL DEFAULT 0.0,
    gi_tier TEXT NOT NULL DEFAULT '',
    glycemic_index INTEGER NOT NULL DEFAULT 0,
    barcode TEXT,
    brand TEXT,
    ingredients_text TEXT,
    serving_weight_g REAL,
    gi_rationale TEXT,
    source TEXT DEFAULT 'manual',
    gi_clamped INTEGER DEFAULT 0,
    updated_at TEXT,
    nova_group INTEGER,
    nutriscore_grade TEXT,
    saturated_fat_g REAL,
    additives_count INTEGER,
    sodium_mg REAL,
    physical_form TEXT NOT NULL DEFAULT 'solid',
    nutriscore_source TEXT,
    nova_source TEXT
);
```

Important naming distinction: the database column and established response field are [`serving_desc`](../services/core/foodlib/store.go:26), **not** serving_description. The longer [`ServingDescription`](../services/core/foodlib/store.go:60) request alias and scanner preview alias remain accepted; do not rename a column or break either spelling. Nonblank short spelling continues to take precedence, as in the [current write path](../services/core/foodlib/store.go:427).

### 4.2 Migration steps

Extend [`EnsureSchema()`](../services/core/foodlib/store.go:128), keeping its nil-handle check, error propagation, and column-name inspection:

1. Append the following two entries to its existing column/DDL migration list. Both fields are nullable and have **no default**.
2. Only execute an ALTER when [`tableColumns()`](../services/core/foodlib/store.go:207) reports the column missing; do not blindly swallow migration errors.
3. Call the new [`ensurePortionsSchema()`](../services/core/foodlib/portions.go:1) before returning success; execute the child-table, index, and trigger statements below with contextual error wrapping.
4. Do not change any existing food column, backfill existing rows, or enroll this feature in either telemetry migration ledger. If application is interrupted, rerunning skips added columns and creates missing new objects.

Normative additive DDL for the [food schema initializer](../services/core/foodlib/store.go:128) and [new portions helper](../services/core/foodlib/portions.go:1):

```sql
ALTER TABLE foods ADD COLUMN serving_count REAL;
ALTER TABLE foods ADD COLUMN serving_unit TEXT;

CREATE TABLE IF NOT EXISTS food_portions (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    food_id INTEGER NOT NULL REFERENCES foods(id) ON DELETE CASCADE,
    label TEXT NOT NULL CHECK (length(trim(label)) > 0),
    multiplier REAL NOT NULL CHECK (multiplier > 0),
    weight_g REAL CHECK (weight_g IS NULL OR weight_g > 0),
    sort_order INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS idx_food_portions_food_sort
    ON food_portions(food_id, sort_order, id);

CREATE TRIGGER IF NOT EXISTS trg_foods_delete_portions
AFTER DELETE ON foods
BEGIN
    DELETE FROM food_portions WHERE food_id = OLD.id;
END;
```

The trigger is deliberate, narrowly scoped additive compatibility support, not a substitute for declaring the required cascading foreign key:

- [`configureDB()`](../services/core/history.go:47) currently sets WAL and busy timeout, not connection-wide foreign-key enforcement. SQLite enforcement is per connection; a one-time pragma on a pool would not guarantee cascading deletes.
- Globally enabling foreign keys for this feature could activate **existing** cascading relationships on [`meal_food_links`](../services/core/history.go:361), deleting historical attribution when foods are removed and changing unrelated behavior.
- Therefore **do not change the shared database's foreign-key setting or DSN**. Declare the required child FK and add the food-portions-only trigger so deletion works with enforcement both on and off, including deletions by older binaries. When FK enforcement is on, the trigger's second deletion is harmless.
- Store writes must verify that the parent food exists and that supplied portion IDs belong to it inside the same transaction. Parameterize every data value. Tests must cover FK-on referential rejection as well as FK-off cascade support.
- Do not add a cascade or a new foreign key from logs/meals to portions. Removing a portion cannot delete or alter a historical meal.

Maintain existing startup/reconnect initialization behavior through the existing [`configureDB()`](../services/core/history.go:115) call site. Migration failures continue to propagate from the food initializer and are logged by its caller; new store queries must return errors rather than fabricated successful empty portions. No separate startup backfill is introduced.

## 5. Backend data and API contract

### 5.1 Exact Go additions

Add the following fields to [`FoodItem`](../services/core/foodlib/store.go:22). Emit the new scalar keys even when unresolved, and always emit a non-null portions array.

| Go field | Go type | Exact JSON tag | Meaning |
|---|---|---|---|
| [`ServingCount`](../services/core/foodlib/store.go:22) | pointer to float64 | serving_count | Effective item count per base serving, or JSON null. |
| [`ServingUnit`](../services/core/foodlib/store.go:22) | pointer to string | serving_unit | Effective count-unit label, or JSON null. |
| [`Portions`](../services/core/foodlib/store.go:22) | slice of FoodPortion | portions | Ordered named portions; initialize to an empty slice, never nil in successful responses. |

Define [`FoodPortion`](../services/core/foodlib/portions.go:1) with these exact exported fields/tags:

| Go field | Go type | JSON tag |
|---|---|---|
| [`ID`](../services/core/foodlib/portions.go:1) | int | id |
| [`FoodID`](../services/core/foodlib/portions.go:1) | int | food_id |
| [`Label`](../services/core/foodlib/portions.go:1) | string | label |
| [`Multiplier`](../services/core/foodlib/portions.go:1) | float64 | multiplier |
| [`WeightG`](../services/core/foodlib/portions.go:1) | pointer to float64 | weight_g |
| [`SortOrder`](../services/core/foodlib/portions.go:1) | int | sort_order |

Define [`FoodPortionUpsertRequest`](../services/core/foodlib/portions.go:1) with the same field names/types/tags **except no FoodID field**. Its ID tag is optional on output; omitted/zero means a new row. On an existing row, omitted/null weight means SQL NULL, and omitted sort order means zero. The collection is a replacement document, not a per-row patch.

Extend [`FoodUpsertRequest`](../services/core/foodlib/store.go:55) with:

| Exact field | Exact Go type | JSON tag | Semantics |
|---|---|---|---|
| [`ServingCount`](../services/core/foodlib/store.go:55) | OptionalNullable[float64] | serving_count | Omitted: preserve raw stored value on PUT, NULL on POST. Null: store SQL NULL. Number: finite and greater than zero. |
| [`ServingUnit`](../services/core/foodlib/store.go:55) | OptionalNullable[string] | serving_unit | Omitted: preserve raw stored value on PUT, NULL on POST. Null or trimmed empty string: store SQL NULL. Otherwise trimmed text. |
| [`Portions`](../services/core/foodlib/store.go:55) | pointer to slice of FoodPortionUpsertRequest | portions,omitempty | Omitted or null: preserve collection on PUT; empty collection on POST. Empty array: explicitly remove all portions. Nonempty array: reconcile to exactly those rows. |

The new [`OptionalNullable[T]`](../services/core/foodlib/optional.go:1) has exported [`Present`](../services/core/foodlib/optional.go:1) bool and [`Value`](../services/core/foodlib/optional.go:1) pointer-to-T fields. Its pointer-receiver [`UnmarshalJSON()`](../services/core/foodlib/optional.go:1) sets presence for explicit null as well as values; absent properties leave the zero value untouched. Use the standard JSON decoder to reject wrong scalar types. This is necessary because the old single-pointer pattern cannot distinguish omitted from explicitly cleared values. Do **not** retrofit existing optional fields and change their semantics.

Validate new numeric fields with finite and positive checks in the Go store, not only the HTTP handler or SQL constraint. This also protects direct store callers against NaN/infinity. Trim labels/units, reject control characters, cap labels at 80 Unicode characters and units at 40, and reject duplicate case-folded trimmed labels within one submitted food. Permit arbitrary nonblank manual unit labels; built-in unit keys are distinct from labels. No SQL uniqueness constraint is needed for labels in this version. Sort order must be an integer at least zero; ties sort by ID. Limit one submitted collection to 50 rows. These limits do not rewrite old data.

Introduce [`ErrInvalidFoodInput`](../services/core/foodlib/portions.go:1), wrapping field-specific validation context. [`handleFoods()`](../services/core/foodlib/handlers.go:42) maps it to status 400 with the established error/message envelope and error code invalid_request. Keep 404 for a missing parent on PUT, 409 for duplicate food names, 500 for database failures, and 200 for successes. A cross-food, repeated, negative, or nonexistent supplied child ID is a 400, not an instruction to move a child.

### 5.2 Routes and exact JSON shapes

Use the existing collection routes from [`RegisterRoutes()`](../services/core/foodlib/handlers.go:33):

| Method/URL | Request | Response |
|---|---|---|
| GET /api/foods | No request body. | 200: array of existing food objects plus the three new fields. |
| POST /api/foods | Existing full create payload plus optional serving metadata and portions. IDs on newly created portions must be omitted/zero. | 200: canonical saved food object, generated parent/child IDs, effective inferred defaults, and ordered portions. |
| PUT /api/foods?id=42 | Existing full food-edit payload plus the new optional fields. Preserve body-ID fallback and query-ID precedence from [`parseFoodID()`](../services/core/foodlib/handlers.go:534). | 200: canonical saved food object with the same shape as POST/GET entries. |
| DELETE /api/foods?id=42 | Unchanged. | Unchanged 200; delete child portions, never meal/log records as a feature side effect. |

Example POST body; the same body is valid for PUT after adding the current portion IDs to retained/updated rows. All existing optional scanner/quality fields remain accepted unchanged.

```json
{
  "name": "Dinner rolls",
  "category": "Bread",
  "serving_desc": "6 rolls (90g)",
  "serving_weight_g": 90,
  "serving_count": 6,
  "serving_unit": "rolls",
  "carbs_g": 30,
  "fat_g": 3,
  "protein_g": 6,
  "sugar_g": 2,
  "fiber_g": 1,
  "gi_tier": "medium",
  "glycemic_index": 55,
  "portions": [
    {"label": "Small", "multiplier": 0.5, "weight_g": 45, "sort_order": 0},
    {"label": "Large", "multiplier": 1.5, "weight_g": 135, "sort_order": 1}
  ]
}
```

Corresponding response extension, merged into **all the existing food fields** rather than replacing them:

```json
{
  "id": 42,
  "serving_count": 6,
  "serving_unit": "rolls",
  "portions": [
    {"id": 101, "food_id": 42, "label": "Small", "multiplier": 0.5, "weight_g": 45, "sort_order": 0},
    {"id": 102, "food_id": 42, "label": "Large", "multiplier": 1.5, "weight_g": 135, "sort_order": 1}
  ]
}
```

An unparseable legacy food returns new fields as follows, alongside all its old fields:

```json
{"serving_count": null, "serving_unit": null, "portions": []}
```

### 5.3 Atomic persistence and reads

- Extend [`foodSelectCols`](../services/core/foodlib/store.go:257) and [`scanFoodRow()`](../services/core/foodlib/store.go:266) with nullable count/unit scan variables. The scanner returns **raw stored metadata**; it must not fill inferred values itself.
- [`AddFood()`](../services/core/foodlib/store.go:411) and [`UpdateFood()`](../services/core/foodlib/store.go:567) each use one SQL transaction for the parent write and any child reconciliation. Preserve existing GI/quality/provenance behavior unchanged. Read the raw existing food through that transaction for omitted-field preservation; do not call the public inferred GET accessor to prepare an UPDATE.
- Validate the submitted child collection before changes; check IDs against that parent's current children in the transaction. Update retained IDs in place, insert new rows, and delete old rows omitted from an explicitly provided collection. Never delete/reinsert retained children or use replace-on-conflict on foods. A failed child write rolls back parent edits and all child changes. Return the canonical food only after commit, with no nested pool call while a transaction is held.
- Expose CRUD through the food's portions collection; no separate child REST endpoints are required. Editing a label/multiplier/weight retains its ID. Removing all rows sends an empty array. Legacy PUT clients that omit portions cannot erase them.
- Hydrate portions in [`ListFoods()`](../services/core/foodlib/store.go:347), [`GetFoodByID()`](../services/core/foodlib/store.go:371), and [`FindByBarcode()`](../services/core/foodlib/store.go:389). Use a read transaction for a consistent parent/child snapshot. For a list, query parents once and children once, ordered by food ID, sort order, and ID; attach by parent ID. Avoid N+1 queries and SQLite parameter-count limits.
- **Drain, check errors, and explicitly close parent rows before querying children**, including on a pool restricted to one connection. Do not rely on a deferred close while making a nested store call. Commit/close the read transaction before returning.
- After raw scanning and child hydration, apply effective serving resolution on the response copy only. Always retain an allocated empty portions slice. Existing barcode previews embed the enriched existing-food object automatically.

### 5.4 Non-destructive serving-description inference

Create these pure helpers in [`serving.go`](../services/core/foodlib/serving.go):

- [`InferServingCountUnit(description string) (count float64, unit string, ok bool)`](../services/core/foodlib/serving.go:1).
- [`ResolveServingMetadata(description string, storedCount *float64, storedUnit *string) (count *float64, unit *string)`](../services/core/foodlib/serving.go:1).

Algorithm for [`InferServingCountUnit()`](../services/core/foodlib/serving.go:1):

1. Trim input and require a whole-string match of the following case-insensitive count/unit form. Compile the pattern once, not per row. An optional trailing parenthesized gram weight is descriptive only.

```text
(?i)^\s*([0-9]+(?:\.[0-9]+)?|\.[0-9]+)\s+([a-z]+)\s*(?:\(\s*[0-9]+(?:\.[0-9]+)?\s*g\s*\))?\s*$
```

2. Parse capture 1 with standard float conversion; require finite and greater than zero. Accept integer or decimal counts, including .5. Do not use integer rounding.
3. Match capture 2 against a conservative alias allowlist. Canonical examples: roll/rolls → rolls; slice/slices → slices; pc/pcs/piece/pieces → pc. Also support cookie(s), cracker(s), bar(s), bun(s), egg(s), tablet(s), capsule(s), package(s)/pkg, pack(s), can(s), bottle(s), apple(s), burger(s), link(s), unit(s), canonicalized to plural words except pkg and pc.
4. Reject unknown words and mass/volume terms, including g/gram(s), kg, mg, oz, lb, ml, l, cup(s), tbsp, and tsp. Manual fields can still express custom units. Never infer weight from this helper or infer counts from a bare weight.

Examples: “6 rolls”, “10 pc”, “2 slices”, “ 6 Rolls (90 g) ”, and “.5 bar” infer successfully. Empty descriptions, “100 g”, “1 cup”, “6”, “rolls”, “0 rolls”, negative counts, ranges, “about 6 rolls”, “6 small rolls”, trailing prose, and scientific notation do not. Description fractions/mixed fractions such as “1/2 bar” or “1 1/2 bars” are deliberately not guessed in v1; users can explicitly set count using inline arithmetic in the editor. This conservative metadata parser is separate from the full UI quantity evaluator.

Resolution rules for [`ResolveServingMetadata()`](../services/core/foodlib/serving.go:1):

- Both stored fields present: return copies unchanged; manual entries always win, even if the description disagrees.
- Both NULL: return inferred values on success, otherwise two nils.
- Count present/unit NULL: preserve the count and fill only the inferred unit if parsing succeeds. Never replace a manual count with the description's count.
- Unit present/count NULL: infer the count only if the manual unit and inferred unit are equivalent under the alias map; otherwise leave count unresolved. Never attach a guessed denominator to an unrelated manual unit.
- A non-NULL but invalid legacy value is not permission to overwrite it. Treat it as unavailable for UI conversion, preserve the stored value, and allow the user to correct it explicitly.

Invocation is **read-path projection only**, after raw hydration in all public food reads and the canonical read after POST/PUT. There is no inference UPDATE statement, no migration-time data parsing, and no score-backfill change. Clearing explicit metadata to NULL restores description-based defaults; it does not persist an opt-out from inference. The UI must explain this and submit only dirty scalar fields, so opening/saving an unrelated edit does not turn inferred defaults into permanent manual entries.

## 6. Safe inline expression evaluator

Create [`evaluateQuantityExpression(input: string): number | null`](../ui/src/quantity.ts:1) as a pure function. It returns a number only for a completely valid expression with a finite, strictly positive final result; all user-input failures return null and never escape as exceptions.

### Grammar and tokenization

Normative grammar for the [quantity parser](../ui/src/quantity.ts:1), with ordinary operator precedence and left associativity:

```text
expression := term (("+" | "-") term)*
term       := primary (("*" | "/") primary)*
primary    := NUMBER | "(" expression ")"
NUMBER     := DIGIT+ ("." DIGIT*)? | "." DIGIT+
```

- Tokenize the entire string left to right: decimal numbers, the four ASCII operators, and parentheses. Skip ASCII whitespace between tokens; it cannot join separated number tokens.
- Accept ordinary decimal notation, including .5 and 1.; no exponent notation, separators, locale commas, units, identifiers, member access, strings, comments, percent, powers, Unicode fraction glyphs, or implicit multiplication.
- Unary signs are outside this minimal grammar. For example, negative literals, 1--2, and +1 are rejected; subtraction of positive operands is supported.
- Literals may include zero as an operand, but the **final result must exceed zero**. Negative/zero intermediate results from subtraction are allowed when the final result is valid: 1-(2-3) is 2. Never take absolute values or clamp results.

### Evaluation algorithm and rejection rules

1. Reject empty/whitespace-only input and input longer than 256 UTF-16 code units. Limit to 128 non-EOF tokens and parenthesis nesting depth 16.
2. Tokenize without skipping any unknown character. Reject malformed decimal literals or non-finite numeric literal conversion.
3. Recursive descent uses a shared token cursor; the expression and term methods consume operator chains iteratively, while primary handles literals/parentheses. Enforce the depth cap before recursing.
4. Before division, reject an exactly zero denominator, including negative zero. Check finiteness after **every** arithmetic operation; do not accept an infinite intermediate result that later appears to cancel.
5. Require matching parentheses and end-of-input after the parsed expression. Reject missing operands/operators, adjacent numbers, and any unconsumed tokens.
6. Return null for a non-finite, zero, or negative final result. No prefix parsing, fallback to a previous quantity, or invalid-input-to-zero coercion.

Examples: 1/2 → 0.5; 2+3*4 → 14; (2+3)*4 → 20; 8/4/2 → 1. Reject 1/0, 1/(2-2), 2-2, 1-2, (), (1+2, 1 2, 2(3), 1..2, 1+, 1e3, NaN, Infinity, and script-like input. Give a helpful inline example such as “Use 1/2 or (2+1)/3”; mixed fractions require 1+1/2 rather than 1 1/2.

This helper is also suitable for positive numeric serving/portion editor fields before serialization. **Expressions themselves are never sent to SQLite or the meal API.**

## 7. Meal Builder state, unit switching, and live macros

### 7.1 Ownership and component contracts

Keep state in [`App.tsx`](../ui/src/App.tsx:655), so switching to Food Library and back does not lose a meal. Remove its duplicate local component declaration in favor of the shared types in [`types.ts`](../ui/src/types.ts:145).

Define [`MealQuantityUnit`](../ui/src/types.ts:145) as a discriminated union: a servings variant, a grams variant, a count variant, or a portion variant carrying a numeric portion ID. Dropdown values use stable internal keys: servings, grams, count, and portion:<id>. Never use the display label as identity; a portion called “g” or a manual unit called “servings” cannot collide with a built-in option. Disambiguate such display labels as “g — named portion” or “servings — count”.

Define [`MealBuilderRow`](../ui/src/types.ts:145) with a stable client-generated row ID, food ID, raw quantity-expression string, and selected unit. There is **no stored last-good multiplier**. Keep the existing resolved [`MealComponent`](../ui/src/types.ts:145) shape of foodId and numeric servings, adding only an optional displayQuantity string for generated names. The resolved shape is what the results panel consumes, not the editable draft shape.

Create [`createMealBuilderRow()`](../ui/src/mealQuantity.ts:1) for all entry points: initialize quantity to “1” and unit to base servings. Update inline Fast Add and Food Library callbacks; do not leave a setter-only, unused second meal list as the target of an active add action. Duplicate foods can have independent rows and units, keyed by row ID rather than array index or food ID.

The controlled [`MealQuantityInput`](../ui/src/components/MealBuilder/MealQuantityInput.tsx:1) receives the food, raw expression, unit, row identifier, and change callbacks. It renders:

- A text input, not a number input, with a label tied to its row and ordinary text keyboard access to /, +, -, *, and parentheses. Do not force a decimal-only mobile keyboard that prevents expression entry.
- A labeled unit dropdown and the current base-serving description for context.
- A live “= 2.67x” hint and per-row scaled macros for valid input; helpful inline validation and unavailable macros otherwise.
- Accessible invalid/described-by relationships, a polite live hint/error region, and a separate type-button remove control. Use responsive wrapping; no clipped operator input on narrow screens.

### 7.2 One conversion implementation

Export [`getMealUnitOptions(food)`](../ui/src/mealQuantity.ts:1), [`resolveServingMultiplier(food, expression, unit)`](../ui/src/mealQuantity.ts:1), and [`resolveMealComponents(rows, foods)`](../ui/src/mealQuantity.ts:1). The single-row resolver returns number-or-null; the collection resolver returns a discriminated valid result with components, or an invalid result with row-specific errors. Missing foods or portion IDs invalidate the row rather than silently disappearing from the meal.

Let q be the evaluated quantity. Each available unit has a positive finite **base-servings-per-unit factor**:

| Displayed choice | Availability | Factor | Resolved multiplier |
|---|---|---:|---:|
| servings | Always | 1 | q |
| g | Base serving weight is finite and > 0 | 1 / base serving weight | q / base serving weight |
| Food's count-unit label, e.g. rolls | Effective count is finite and > 0, and effective label is nonblank | 1 / serving count | q / serving count |
| Named portion label, ordered by sort order then ID | Saved portion multiplier is finite and > 0 | Saved portion multiplier | q × saved multiplier |

All guards live in the pure helpers as well as option rendering. A quantity that is valid syntax but produces a non-finite or nonpositive conversion factor/multiplier is invalid. Scaled macros and aggregate totals must be finite and nonnegative; **zero macros are valid**, including zero-carbohydrate foods. Weights and counts refer to the **whole base serving**, never the weight/count of one piece. Named-portion weight is descriptive; its saved multiplier is authoritative, including manual overrides.

**Unit-switch policy: preserve the physical amount.** For a valid old row, calculate its multiplier, divide by the new factor, and replace the text with that new quantity. Example: 1 serving → 90 g → 6 rolls, with unchanged macros. For a currently invalid expression, retain its text, change the unit, and keep the row invalid until fixed; do not invent a value.

Use [`formatQuantityNumber()`](../ui/src/mealQuantity.ts:1) to render programmatically converted quantities as plain decimal text without grouping or scientific notation, preserving the number's round-trip significant digits. Expand exponent notation if the standard numeric string uses it; never round conversions to the two-digit hint. If expanded text exceeds the evaluator's input limit or cannot round-trip through the evaluator, leave the selection unchanged and show a conversion error. Test round trips with a floating-point tolerance, not exact decimal-string equality. Raw user expressions stay untouched during typing and only change on an intentional unit switch.

If food metadata refreshes and a selected unit/portion disappears or loses its denominator, retain the row and show a re-selection error; never silently reinterpret 16 rolls as 16 servings. The user can select servings explicitly. Older-server foods with no new fields still support servings and, if present, grams.

### 7.3 Shared scaling and all submission paths

Export [`scaleMealComponents(components, foods)`](../ui/src/mealQuantity.ts:1). For each resolved component, scale carbohydrates, fat, protein, sugar, and fiber by its numeric servings multiplier, then sum. Keep full precision until display. Preserve the existing carbohydrate-weighted GI formula and existing GI-tier fallback **exactly**, including exclusion of foods without positive GI/carbohydrate and the final integer rounding; GI itself is not multiplied by quantity.

Derive validated components and totals on each relevant render using memoized pure helpers. Show meal totals live even when the manual macro panel is collapsed. Existing manually entered macros still apply when there are no food rows; do not combine them additively with a populated builder. Disabled manual inputs may show derived totals but must not overwrite the user's separately held manual draft.

Use the same resolved numeric components and shared scaling in all four consumers:

1. Live row/meal macro display in [`App.tsx`](../ui/src/App.tsx:1963).
2. Meal-only logging in [`handleLogSubmit()`](../ui/src/App.tsx:1214).
3. Simulation/optimization input assembly in [`handleSimulate()`](../ui/src/App.tsx:1351).
4. Save Plan and Execute & Log input assembly in [`OptimizeResultsPanel.tsx`](../ui/src/components/optimize/OptimizeResultsPanel.tsx:376), replacing its duplicate scaling loop but not dose/schedule code.

Invalid or incomplete rows disable meal logging, simulation/optimization submission, Save Plan, and Execute & Log, and each handler rechecks validity before sending. Never omit the bad row, submit a partial total, send zero as a fallback, or rely on the backend's existing invalid-servings fallback to 1. Pass a validity prop to the results panel even if invalid resolution yields no components; an empty array must not be mistaken for manual-only mode.

Any meal-row edit/add/remove or relevant food metadata refresh invalidates currently displayed optimization results in the UI before execution, including an edit that makes the row temporarily invalid. Conservatively clear those results rather than reusing an old plan with a new meal. This is UI state invalidation only: do not change optimization algorithms, server cache rules, EnKF replay, or scoring. Preserve existing post-log/execute clearing behavior at [`handlePlanExecuted()`](../ui/src/App.tsx:1021).

### 7.4 Backwards-compatible meal logging

Keep [`LogMealRequest`](../services/core/main.go:1380), [`MealFoodLink`](../services/core/history.go:1173), and [`LogMealWithFoods()`](../services/core/history.go:1909) unchanged. Continue posting already scaled aggregate macros and **base-serving multipliers** under the existing food-links field. The server must not scale submitted macros a second time. Continue supplying legacy food IDs wherever the current UI supplies them.

Example existing logging shape for 16 rolls from the fixture, showing the unrounded numeric multiplier:

```json
{
  "name": "Dinner rolls (16 rolls)",
  "carbs_g": 80,
  "fat_g": 8,
  "protein_g": 16,
  "sugar_g": 5.333333333333333,
  "fiber_g": 2.6666666666666665,
  "glycemic_index": 55,
  "food_links": [{"food_id": 42, "servings": 2.6666666666666665}],
  "food_ids": [42]
}
```

Preserve a concise quantity display without a meal schema migration: use the optional resolved displayQuantity in auto-generated meal names, such as “Dinner rolls (16 rolls)” or “Rice (1 Large)”. Prefer an explicitly entered meal name over a generated name in both logging paths. Save evaluated quantity text for display, not the raw arithmetic program. No new display field is required in the backend, no portion ID is required in meal logs, and the generated name is only a historical display snapshot. Editing/deleting foods or portions cannot recalculate historical macros or names.

## 8. Food Library form and named portions

### 8.1 Shared editor design

Use [`FoodServingFields.tsx`](../ui/src/components/FoodLibrary/FoodServingFields.tsx) in **both** [`ScanAddFoodModal.tsx`](../ui/src/components/FoodLibrary/ScanAddFoodModal.tsx:704) and [`FoodLibraryModal.tsx`](../ui/src/components/modals/FoodLibraryModal.tsx:151). It owns no global food list and does not make network requests; each modal owns its form draft and invokes shared draft functions from [`foodServingForm.ts`](../ui/src/components/FoodLibrary/foodServingForm.ts).

Provide optional Serving Weight (g), Serving Count, and Serving Unit controls. Reuse/replace the active editor's existing weight control rather than rendering it twice; add the missing weight control to the older modal so gram entry and portion auto-fill are configurable there too. Explain that macros, weight, and count describe **one base serving**. Setting 6 rolls does not divide existing macro fields by 6 or rewrite the free-text description.

Serving/portion numeric controls may use the safe arithmetic helper for fractions and ratios; serialize only numeric results. Empty optional inputs remain absent/null as appropriate, not zero. A supplied count requires a nonblank unit in the UI; partially populated legacy metadata remains readable and is not silently cleared by unrelated edits. Offer inferred values from GET as editable defaults, but track whether each scalar was actually changed/touched before serializing it. Untouched inferred defaults must remain omitted on PUT.

### 8.2 Portion draft rows and auto-fill rules

The collapsible “Named Portions — optional” section starts closed, with a saved-row count in its summary. Expanding it shows a list with Add Portion, row Label, optional Weight (g), Multiplier, Remove, and move-up/move-down controls. Small/Medium/Large are examples/placeholders, not mandatory labels or automatically persisted rows.

Define [`PortionDraft`](../ui/src/components/FoodLibrary/foodServingForm.ts:1) with stable client key, optional persisted ID, label text, weight-expression text, multiplier-expression text, and multiplierMode of auto or manual. The containing draft also tracks scalar dirty flags and whether the portion collection changed. Use immutable updates and deep-copy arrays when starting an edit; never mutate the supplied food object.

- New portion rows start in auto mode. If both portion weight and base serving weight evaluate to finite positive numbers, auto-fill multiplier as their ratio, at full precision. Changes to either weight recompute **auto-mode rows only**.
- Typing into Multiplier sets that row to manual mode, even if the entered number equals the current ratio. Future weight changes must not overwrite it. Provide “Use weight ratio” to deliberately return to auto mode when both weights are valid.
- Existing saved portions load in manual mode, preserving their stored multipliers because the schema intentionally has no persisted auto/manual-provenance flag. Do not infer mode by comparing floating-point numbers.
- Without both weights, a multiplier is required from the user. If a previously auto-derived ratio becomes unavailable, clear that auto draft's multiplier and show a validation message; do not retain a stale hidden ratio. A manual row remains usable without a weight.
- A manual multiplier may intentionally disagree with weight divided by base weight. Show an informational comparison if useful, but **do not reject or silently correct it**. Backend writes never recalculate saved multipliers from weights.
- Removing a weight stores null for that row. Removing a row removes it from the submitted replacement list. Derive sort order from visual row order when serializing. Preserve IDs of retained rows.
- An added but incomplete row is a validation error, not a row to silently discard. Validate all rows even while the section is collapsed; expand it/focus the first error when Save fails.

For scalar metadata, omitted means unchanged and null means clear as specified in §5. The pre-existing serving-weight request uses a pointer and cannot distinguish null from omission; **for a dirty weight cleared by the user, send the established numeric-zero clearing value** supported by [`UpdateFood()`](../services/core/foodlib/store.go:613). Do not change the legacy backend field's semantics as part of this feature. Untouched weights must be omitted, not sent as zero. Invalid nonblank expressions block Save.

Only include portions on PUT when the collection actually changed, reducing accidental stale whole-collection replacements; send an explicit empty array if its last row was removed. On POST, send valid rows or omit the field. Failed saves retain all draft text and show server validation errors; successful saves use the returned canonical food and existing refresh callbacks.

### 8.3 Initialization, scanner review, and inspector

Extend the active editor's [`emptyFormState()`](../ui/src/components/FoodLibrary/ScanAddFoodModal.tsx:96), [`formStateFromFood()`](../ui/src/components/FoodLibrary/ScanAddFoodModal.tsx:129), [`formStateFromPreview()`](../ui/src/components/FoodLibrary/ScanAddFoodModal.tsx:170), and [payload assembly](../ui/src/components/FoodLibrary/ScanAddFoodModal.tsx:479) through the shared serving-draft adapter. Reset drafts and dirty flags on a new editing session, Cancel, and successful create. Fresh scanner previews without new properties start with empty optional fields; after save, backend read-time inference is reflected by the canonical response. Existing-match editing uses the full saved food rather than dropping its portions in a preview conversion. No scanner prompt/API changes are required.

The older modal must hydrate and preserve new metadata when selecting Edit, reset it on Cancel/Create, and stop silently ignoring non-200 responses. Leave quality/provenance fields untouched unless already editable there; preserve the edited food's existing GI fields when constructing a typed full payload rather than replacing them with new defaults.

In [`FoodLibraryWorkspace.tsx`](../ui/src/components/FoodLibrary/FoodLibraryWorkspace.tsx:453), add a concise inspector summary such as “1 serving = 6 rolls = 90 g” and list saved portion labels/multipliers/optional weights. Omit unknown parts instead of displaying zero. Base macros in the existing nutrition card remain unchanged. Adding from the inspector creates a one-base-serving row; users choose a count/gram/portion unit inline in Meal Builder.

## 9. Verification specification

All tests below are future implementation requirements. **No test or build success is claimed by this document.** Use temporary SQLite databases and mocked HTTP for new tests; do not exercise production startup/training or change Champion 1318 to make tests pass.

### 9.1 Go tests — exact files and cases

| Action/file | Required cases |
|---|---|
| Extend [`services/core/foodlib/handlers_test.go`](../services/core/foodlib/handlers_test.go:19) | Migrate a pre-feature foods table twice; assert both new columns are nullable/no-default, child FK/delete action, index and trigger exist, and old food fields/IDs/macros/timestamps remain byte/value-equivalent. Test fresh DB and partially applied two-column migration. Exercise POST/GET/PUT portions shapes, generated IDs, ordering, explicit empty-array clear, omitted/null collection preservation, body/query ID compatibility, typed 400 validation, 404 missing parent, 409 duplicate food. |
| Create [`services/core/foodlib/portions_test.go`](../services/core/foodlib/portions_test.go) | Create/read/update/delete named portions through the store; stable IDs on updates/reordering; list and barcode hydration; empty array rather than null; optional weight clearing; default sort order; same sort-order deterministic IDs; cross-food/repeated/nonexistent child ID rejection; invalid/empty labels, duplicates, bad sort orders, row limits, zero/negative/NaN/infinite multipliers and weights; transaction rollback on validation and forced SQL failure; no parent/child partial changes. |
| Same [`portions_test.go`](../services/core/foodlib/portions_test.go) | Delete a food with multiple portions and prove other foods' portions remain. Run direct SQL deletion and store deletion with FK enforcement off and on, on controlled connections. With enforcement on, reject orphan inserts. With enforcement off, prove trigger cleanup works. Restrict an in-memory DB pool to one connection and use a timeout to catch nested-read/transaction deadlocks; use a file-backed DB for multi-connection coverage. |
| Create [`services/core/foodlib/serving_test.go`](../services/core/foodlib/serving_test.go) | Table-driven successful roll/pc/slice/alias/case/decimal/optional-weight parsing; reject mass/volume, fractions/mixed fractions, ranges, malformed/trailing prose, nonpositive and overflow counts. Cover both-null and each partially-null metadata case, incompatible manual unit, and manual values conflicting with a description. |
| Same [`serving_test.go`](../services/core/foodlib/serving_test.go) | Read via list/single/barcode/create/update response, compare raw SQL before/after reads, and prove no inferred values or timestamp changes were persisted. Legacy PUT omitting new fields must preserve manual entries and leave SQL NULLs as NULL; editing the description changes defaults only for NULL fields. Explicit clearing restores inference; an unparseable description resolves to nulls. |
| Create [`services/core/foodlib/optional_test.go`](../services/core/foodlib/optional_test.go) | Omitted versus null versus positive scalar presence; wrong JSON types; zero/negative validation; empty unit normalization; direct store caller presence semantics. |
| Create [`services/core/food_units_schema_test.go`](../services/core/food_units_schema_test.go) | Through core DB initialization, verify the new objects are installed and reconfiguration is idempotent; seed foods/meals/meal-food links/log rows before applying and verify preservation. Confirm the migration does not enable shared foreign keys or alter the existing meal-link schema; under default settings food deletion cleans portions without newly cascading historical links. Verify existing numeric meal logging still stores supplied scaled macros and the unrounded serving multiplier. |
| Retain unchanged [`services/core/foodlib/backfill_test.go`](../services/core/foodlib/backfill_test.go) and existing suites | All old food/scanner/score-backfill tests and core suites continue to pass; no changes to scoring expectations or protected clinical fixtures are permitted. |

For new in-memory test helpers, explicitly set a single-connection pool or use a named shared-memory DSN; the existing [`newTestStore()`](../services/core/foodlib/off_client_test.go:16) uses an unqualified in-memory DSN. Do not accidentally query an unrelated empty connection. Test nullable request semantics with real JSON through handlers in addition to direct Go constructors.

### 9.2 UI test runner and exact test files

Add Vitest, a DOM environment package, React Testing Library, and its user-event helper as dev dependencies in [`package.json`](../ui/package.json:18), selecting mutually compatible pinned releases for the existing React 19, TypeScript 6, and Vite 8 versions. Verify peer-dependency compatibility and commit the lockfile; do not assume Jest/Vitest already exists. Add the test script using [`run-with-node.sh`](../ui/scripts/run-with-node.sh:65) to invoke the installed Vitest entry point with the run flag. Keep the build script unchanged.

Use [`vitest.config.ts`](../ui/vitest.config.ts) with Node as the default environment, explicit test includes under source, and per-file DOM environment annotations for component tests. Import Vitest functions explicitly, rather than enabling ambient globals in the application compiler. The application config currently includes all source files at [`tsconfig.app.json:24`](../ui/tsconfig.app.json:24); tests must remain valid under its unused-symbol and module settings. No production PWA plugin is loaded by tests.

| New test file | Required cases |
|---|---|
| [`ui/src/quantity.test.ts`](../ui/src/quantity.test.ts) | Integer/decimal/.5/1., whitespace, 1/2, 1+1/2, nested parentheses, precedence, subtraction, left-associative division; zero/negative final values; zero denominator including parenthesized and negative-zero results; empty/partial/malformed strings; adjacent tokens, implicit multiplication, invalid decimal, unary signs, exponent/hex/commas/units/Unicode fractions; script-like strings cause no side effects; nonfinite intermediate results; length/token/depth boundaries; no throws. |
| [`ui/src/mealQuantity.test.ts`](../ui/src/mealQuantity.test.ts) | Servings/grams/count/portion factors, all five scaled macros, all acceptance examples, full precision behind rounded hints, absent/zero/negative/nonfinite denominators, unknown food/portion IDs, reserved-label collisions, old-server food shapes, duplicate food rows, overflow, positive-quantity underflow, carb-weighted GI parity, zero-carb GI behavior, and manual-only fallback only when there truly are no rows. |
| Same [`mealQuantity.test.ts`](../ui/src/mealQuantity.test.ts) | Switching 1 serving → 90 g → 6 rolls preserves totals within tolerance; expressions are retained until switch; invalid input does not acquire a valid fallback; exponent-expanding numeric formatter round-trips; too-long expansion fails safely; unavailable selected units remain explicit errors; resolved logging links contain base multipliers, not grams/counts or rounded hints. |
| [`ui/src/components/MealBuilder/MealQuantityInput.test.tsx`](../ui/src/components/MealBuilder/MealQuantityInput.test.tsx) | Controlled typing retains fractions/partial text; available choices and ID keys; live hint/macros, validation and accessible labeling; quantity-preserving unit switches; invalid-state callbacks; independent duplicate rows and stable focus/removal. |
| [`ui/src/components/FoodLibrary/foodServingForm.test.ts`](../ui/src/components/FoodLibrary/foodServingForm.test.ts) | Empty/food/preview draft initialization, deep-copy behavior, omitted untouched inferred scalars, explicit clears, legacy weight-zero clear, weight-ratio auto-fill, manual override across both weight changes, explicit return to auto, loss of auto denominator, saved rows default manual, arbitrary label/sort serialization, IDs preserved, last-row deletion serializes an empty array, invalid expressions/rows rejected while collapsed. |
| [`ui/src/components/FoodLibrary/FoodServingFields.test.tsx`](../ui/src/components/FoodLibrary/FoodServingFields.test.tsx) | Optional inputs, collapse without loss, add/remove/reorder, auto/manual interaction, keyboard operation, error expansion/focus, and a valid manual portion without either weight. |
| [`ui/src/components/FoodLibrary/ScanAddFoodModal.test.tsx`](../ui/src/components/FoodLibrary/ScanAddFoodModal.test.tsx) | Mocked create/edit/preview flows send correct scalar presence and portion IDs; existing-match metadata retained; failed HTTP validation preserves drafts; saving unrelated fields does not materialize inferred values or replace portions; no regressions to scoring provenance. |
| [`ui/src/components/modals/FoodLibraryModal.test.tsx`](../ui/src/components/modals/FoodLibraryModal.test.tsx) | Older editor hydrates the shared fields, creates/edits/removes portions, preserves untouched metadata, resets on Cancel, and visibly reports non-200 saves. |
| [`ui/src/App.mealBuilder.test.tsx`](../ui/src/App.mealBuilder.test.tsx) | Mock transport/charts as needed; Fast Add and library entry use the same row initialization; live totals agree with meal-only and simulation payloads; invalid rows prevent requests; food refresh invalidates missing units rather than dropping rows; changing a row clears stale results; existing manual-only logging and successful clearing remain intact. |
| [`ui/src/components/optimize/OptimizeResultsPanel.mealQuantity.test.tsx`](../ui/src/components/optimize/OptimizeResultsPanel.mealQuantity.test.tsx) | Resolved quantities produce the same macros/links for Save/Execute as meal-only logging; invalid flag prevents actions even with an empty resolved list; explicit meal names and concise generated names work; dose/schedule fields are unchanged for the same supplied plan. |

### 9.3 Required execution gates

During implementation, run the following from the indicated directories. These are verification commands, not commands executed as part of this specification-only task.

In the [core service directory](../services/core/go.mod:1), force the requested **Go 1.26.8** toolchain, verify the reported version, then run the required uncached suite:

```sh
GOTOOLCHAIN=go1.26.8 go version
GOTOOLCHAIN=go1.26.8 go test -count=1 ./...
```

The module currently declares Go 1.23 at [`go.mod:3`](../services/core/go.mod:3). Do not update that directive or production toolchains merely to execute tests with the requested version. Toolchain download, CGO, and a C compiler may be needed for the existing SQLite driver. If the specified toolchain or external fixtures are unavailable, report the exact blocker rather than silently substituting a version or weakening tests.

In the [UI directory](../ui/package.json:1), install the reviewed lockfile dependencies, run the newly introduced test script, and run the requested production build:

```sh
npm ci
npm run test
npm run build
```

The last command is equivalent to the requested workspace-root invocation [`cd ui && npm run build`](../ui/package.json:8). Use a Node version supported by the pinned Vite/Vitest releases; the [existing wrapper](../ui/scripts/run-with-node.sh:31) only checks major version in its selection logic, so do not assume every Node 20 release is sufficient.

Record command versions, exit statuses, and failures in implementation handoff evidence. Review the implementation diff to prove protected physics/filter/optimizer/MPC/evaluation code, Champion 1318, historical databases, and unrelated lockfile packages were not modified. Manually smoke-test desktop/mobile fractions, 16-roll logging, gram/count round trips, optional no-weight portions, saved manual overrides, scanner review, and both editor entry points.

## 10. Ordered implementation checklist

- [ ] Extend the food-specific additive schema initializer and prove legacy/fresh/idempotent migration plus narrowly scoped cascade behavior.
- [ ] Add presence-aware scalar decoding and conservative read-time serving inference with raw-storage preservation tests.
- [ ] Add transactional portions reconciliation and batched response hydration across food list, ID, barcode, create, and update reads.
- [ ] Expose and validate the extended collection API without changing routes, status conventions, scanner APIs, or legacy omission behavior.
- [ ] Add the pure bounded arithmetic evaluator and establish Vitest with focused parser/conversion tests.
- [ ] Implement shared quantity units, editable row state, live scaling, invalid-state gates, and stale-result UI invalidation across every meal submission path.
- [ ] Implement the shared serving/portion editor, integrate both modals and the inspector, and preserve dirty/manual/provenance semantics.
- [ ] Complete handler/store/UI integration tests and verify backwards-compatible logging, precision, and no historical-data side effects.
- [ ] Run the required Go 1.26.8 uncached suite, UI tests, and UI build; review the protected-scope diff and smoke-test the acceptance examples.

## 11. Risks and backwards-compatibility notes

1. **Description ambiguity:** conservative inference intentionally misses some foods instead of inventing a count. Unknown defaults stay null; manual count/unit entry is the escape hatch. API response values may be inferred without being persisted; clients must not blindly round-trip all effective defaults as manual writes.
2. **Clearing versus inference:** clearing new scalar metadata restores a description-derived value if one exists. A persistent “never infer” switch would need an additional explicit contract and is out of scope.
3. **SQLite FK behavior:** a declared cascade alone is insufficient under the current connection configuration. The additive portions-only trigger provides reliable cleanup without activating old meal-link cascades; tests must prevent a future “fix” that silently changes global enforcement for this upgrade.
4. **Legacy client writes:** old payloads must not erase portions, serving metadata, barcode/quality metadata, or manual overrides. Omitted fields and explicit clears are deliberately different. Existing full-edit requirements for the old scalar nutrition fields remain unchanged; this is not a general PATCH redesign.
5. **Precision and double scaling:** keep full numerical multipliers for both macros and links. Only render rounded hints/macros; do not multiply grams by count again or recompute a portion multiplier from its optional weight. Historical snapshots remain numeric and independent of future food edits.
6. **Invalid drafts/stale advice:** incomplete typing is normal, but cannot become zero/default-one or a partial meal. Gate every network action and clear stale UI results when meal inputs change; do not change the clinical algorithms themselves.
7. **Concurrent editors:** food PUT remains last-write-wins, and an explicitly changed portions array replaces that collection. Dirty-only submission reduces accidental replacement; optimistic locking/versioned edits are deferred, not implied by this plan.
8. **Existing portion auto/manual provenance:** no schema flag records it; load saved portions as manual. Explicitly returning to weight-based auto-fill is a UI action, never a database backfill.
9. **Two editor implementations:** the active scanner modal and older modal must use the same serving draft/validation code. Updating just the requested older filename does not ship the active feature.
10. **Database connection/query lifetime:** child hydration and transactions can deadlock or see an empty separate in-memory database if parent rows are not closed or pool/DSN setup is wrong. Test both one-connection and file-backed cases.
11. **Staggered deployment:** new UI tolerates absent metadata and portions from old responses and falls back to available serving/gram choices. Deploy backend first: older backends ignore new submitted properties and cannot persist the feature, so successful end-to-end portion editing is only supported once the new backend is present.
12. **Rollback:** revert application/UI code while leaving additive columns, table, index, and portions-only trigger intact. Older binaries ignore the extra fields; no automatic destructive rollback or loss of new data is acceptable.
