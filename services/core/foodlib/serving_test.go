package foodlib

import (
	"testing"
)

func TestInferServingCountUnit(t *testing.T) {
	positives := []struct {
		in        string
		wantCount float64
		wantUnit  string
	}{
		{"6 rolls", 6, "rolls"},
		{"10 pc", 10, "pc"},
		{"2 slices", 2, "slices"},
		{" 6 Rolls (90 g) ", 6, "rolls"},
		{"6 rolls (90g)", 6, "rolls"},
		{".5 bar", 0.5, "bars"},
		{"1 cookie", 1, "cookies"},
		{"3 PCS", 3, "pc"},
		{"2 pkg", 2, "pkg"},
		{"1.5 eggs", 1.5, "eggs"},
		{"4 units", 4, "units"},
		{"1 piece", 1, "pc"},
		{"2 packages (100g)", 2, "pkg"},
		{"8 crackers", 8, "crackers"},
		{"2 tablets", 2, "tablets"},
		{"1 capsule", 1, "capsules"},
		{"12 buns", 12, "buns"},
		{"1 apple", 1, "apples"},
		{"2 burgers", 2, "burgers"},
		{"3 links", 3, "links"},
		{"1 can (330ml)", 0, ""}, // ml weight suffix is not grams: must fail
	}
	for _, tc := range positives {
		count, unit, ok := InferServingCountUnit(tc.in)
		if tc.wantUnit == "" {
			if ok {
				t.Fatalf("InferServingCountUnit(%q) should fail, got count=%v unit=%q", tc.in, count, unit)
			}
			continue
		}
		if !ok {
			t.Fatalf("InferServingCountUnit(%q) should succeed", tc.in)
		}
		if count != tc.wantCount || unit != tc.wantUnit {
			t.Fatalf("InferServingCountUnit(%q) = (%v, %q), want (%v, %q)", tc.in, count, unit, tc.wantCount, tc.wantUnit)
		}
	}

	negatives := []string{
		"",
		"   ",
		"100 g",
		"100 grams",
		"1 cup",
		"6",
		"rolls",
		"0 rolls",
		"0.0 rolls",
		"-2 rolls",
		"about 6 rolls",
		"6 small rolls",
		"1/2 bar",
		"1 1/2 bars",
		"6-8 rolls",
		"1e3 rolls",
		"6 rolls extra",
		"6 rolls and then some",
		"2 tbsp",
		"8 oz",
		"1 l",
		"250 ml",
		"6 rolls (90",
		"6 rolls 90g",
		"one roll",
		"6 rolls, fresh",
	}
	for _, in := range negatives {
		if _, _, ok := InferServingCountUnit(in); ok {
			t.Fatalf("InferServingCountUnit(%q) must reject", in)
		}
	}
}

func TestResolveServingMetadata(t *testing.T) {
	eight := 8.0
	zero := 0.0
	rolls := "rolls"
	buns := "buns"
	rollSingular := "Roll"
	biscuits := "biscuits"

	// Both stored: manual entries always win, even against the description.
	c, u := ResolveServingMetadata("6 rolls", &eight, &buns)
	if c == nil || *c != 8 || u == nil || *u != "buns" {
		t.Fatalf("manual values must be preserved: %v %v", c, u)
	}

	// Both NULL: description-based defaults.
	c, u = ResolveServingMetadata("6 rolls", nil, nil)
	if c == nil || *c != 6 || u == nil || *u != "rolls" {
		t.Fatalf("expected inferred 6/rolls, got %v %v", c, u)
	}

	// Both NULL, unparseable description: two nils.
	c, u = ResolveServingMetadata("1 cup", nil, nil)
	if c != nil || u != nil {
		t.Fatalf("expected nils for unparseable description, got %v %v", c, u)
	}

	// Count present, unit NULL: preserve count, fill inferred unit only.
	c, u = ResolveServingMetadata("6 rolls", &eight, nil)
	if c == nil || *c != 8 || u == nil || *u != "rolls" {
		t.Fatalf("expected 8/rolls, got %v %v", c, u)
	}

	// Count present, unit NULL, unparseable: unit stays unresolved.
	c, u = ResolveServingMetadata("1 cup", &eight, nil)
	if c == nil || *c != 8 || u != nil {
		t.Fatalf("expected 8/nil, got %v %v", c, u)
	}

	// Unit present, count NULL, equivalent unit: count inferred, unit kept.
	c, u = ResolveServingMetadata("6 rolls", nil, &rolls)
	if c == nil || *c != 6 || u == nil || *u != "rolls" {
		t.Fatalf("expected 6/rolls, got %v %v", c, u)
	}

	// Singular manual unit is equivalent under the alias map.
	c, u = ResolveServingMetadata("6 rolls", nil, &rollSingular)
	if c == nil || *c != 6 || u == nil || *u != "Roll" {
		t.Fatalf("expected 6/Roll, got %v %v", c, u)
	}

	// Unit present, count NULL, incompatible unit: never guess a denominator.
	c, u = ResolveServingMetadata("6 rolls", nil, &buns)
	if c != nil || u == nil || *u != "buns" {
		t.Fatalf("expected nil/buns, got %v %v", c, u)
	}

	// Unit present but not in the alias map at all.
	c, u = ResolveServingMetadata("6 rolls", nil, &biscuits)
	if c != nil || u == nil || *u != "biscuits" {
		t.Fatalf("expected nil/biscuits, got %v %v", c, u)
	}

	// Invalid legacy count is preserved, never overwritten by inference.
	c, u = ResolveServingMetadata("6 rolls", &zero, nil)
	if c == nil || *c != 0 || u == nil || *u != "rolls" {
		t.Fatalf("invalid legacy count must be preserved: %v %v", c, u)
	}
}

// TestServingMetadata_ReadPathProjection proves inference is a read-only
// projection: reads never persist inferred values, manual entries survive
// legacy edits, and explicit clears restore description-based defaults.
func TestServingMetadata_ReadPathProjection(t *testing.T) {
	store, db := newSingleConnTestStore(t)

	created, err := store.AddFood(fullRollsRequest())
	if err != nil {
		t.Fatalf("AddFood: %v", err)
	}

	// Read returns inferred defaults for NULL fields...
	f, err := store.GetFoodByID(created.ID)
	if err != nil {
		t.Fatalf("GetFoodByID: %v", err)
	}
	if f.ServingCount == nil || *f.ServingCount != 6 || f.ServingUnit == nil || *f.ServingUnit != "rolls" {
		t.Fatalf("expected inferred 6/rolls, got %v %v", f.ServingCount, f.ServingUnit)
	}
	// ...but the raw columns stay NULL.
	rc, ru := rawServingMetadata(t, db, created.ID)
	if rc.Valid || ru.Valid {
		t.Fatalf("inference must not persist: count=%v unit=%v", rc, ru)
	}

	// Repeated reads (list, single, barcode) still never persist.
	_, _ = store.ListFoods()
	_, _ = store.GetFoodByID(created.ID)
	rc, ru = rawServingMetadata(t, db, created.ID)
	if rc.Valid || ru.Valid {
		t.Fatalf("repeated reads must not persist inference: count=%v unit=%v", rc, ru)
	}

	// Explicit manual entries are stored and returned verbatim.
	manual := fullRollsRequest()
	manual.ServingCount = OptionalNullable[float64]{Present: true, Value: ptrFloat(8)}
	manual.ServingUnit = OptionalNullable[string]{Present: true, Value: strPtr("buns")}
	if _, err := store.UpdateFood(created.ID, manual); err != nil {
		t.Fatalf("manual UpdateFood: %v", err)
	}
	f, err = store.GetFoodByID(created.ID)
	if err != nil {
		t.Fatalf("GetFoodByID after manual: %v", err)
	}
	if f.ServingCount == nil || *f.ServingCount != 8 || f.ServingUnit == nil || *f.ServingUnit != "buns" {
		t.Fatalf("manual entries must win over description: %v %v", f.ServingCount, f.ServingUnit)
	}
	rc, ru = rawServingMetadata(t, db, created.ID)
	if !rc.Valid || rc.Float64 != 8 || !ru.Valid || ru.String != "buns" {
		t.Fatalf("manual entries must be stored: count=%v unit=%v", rc, ru)
	}

	// Legacy PUT omitting the new fields preserves manual entries.
	legacy := fullRollsRequest()
	legacy.CarbsG = 33
	if _, err := store.UpdateFood(created.ID, legacy); err != nil {
		t.Fatalf("legacy UpdateFood: %v", err)
	}
	rc, ru = rawServingMetadata(t, db, created.ID)
	if !rc.Valid || rc.Float64 != 8 || !ru.Valid || ru.String != "buns" {
		t.Fatalf("legacy PUT must preserve manual entries: count=%v unit=%v", rc, ru)
	}

	// Explicit null clears the stored value; reads then re-infer.
	clear := fullRollsRequest()
	clear.ServingCount = OptionalNullable[float64]{Present: true}
	clear.ServingUnit = OptionalNullable[string]{Present: true}
	if _, err := store.UpdateFood(created.ID, clear); err != nil {
		t.Fatalf("clear UpdateFood: %v", err)
	}
	rc, ru = rawServingMetadata(t, db, created.ID)
	if rc.Valid || ru.Valid {
		t.Fatalf("explicit null must clear stored metadata: count=%v unit=%v", rc, ru)
	}
	f, err = store.GetFoodByID(created.ID)
	if err != nil {
		t.Fatalf("GetFoodByID after clear: %v", err)
	}
	if f.ServingCount == nil || *f.ServingCount != 6 || f.ServingUnit == nil || *f.ServingUnit != "rolls" {
		t.Fatalf("clearing must restore description-based defaults: %v %v", f.ServingCount, f.ServingUnit)
	}

	// Editing the description changes defaults only for NULL fields.
	newDesc := fullRollsRequest()
	newDesc.ServingDesc = "10 pc"
	if _, err := store.UpdateFood(created.ID, newDesc); err != nil {
		t.Fatalf("description UpdateFood: %v", err)
	}
	f, err = store.GetFoodByID(created.ID)
	if err != nil {
		t.Fatalf("GetFoodByID after description edit: %v", err)
	}
	if f.ServingCount == nil || *f.ServingCount != 10 || f.ServingUnit == nil || *f.ServingUnit != "pc" {
		t.Fatalf("description edit must refresh inferred defaults: %v %v", f.ServingCount, f.ServingUnit)
	}

	// An unparseable description resolves to nulls.
	odd := fullRollsRequest()
	odd.Name = "Mystery food"
	odd.ServingDesc = "about a handful"
	oddFood, err := store.AddFood(odd)
	if err != nil {
		t.Fatalf("AddFood odd: %v", err)
	}
	f, err = store.GetFoodByID(oddFood.ID)
	if err != nil {
		t.Fatalf("GetFoodByID odd: %v", err)
	}
	if f.ServingCount != nil || f.ServingUnit != nil {
		t.Fatalf("unparseable description must resolve to nulls: %v %v", f.ServingCount, f.ServingUnit)
	}
}
