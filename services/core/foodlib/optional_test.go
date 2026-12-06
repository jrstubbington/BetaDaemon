package foodlib

import (
	"encoding/json"
	"testing"
)

func TestOptionalNullable_UnmarshalJSON(t *testing.T) {
	// Omitted properties leave the zero value untouched.
	var omitted struct {
		Count OptionalNullable[float64] `json:"serving_count"`
		Unit  OptionalNullable[string]  `json:"serving_unit"`
	}
	if err := json.Unmarshal([]byte(`{}`), &omitted); err != nil {
		t.Fatalf("unmarshal empty object: %v", err)
	}
	if omitted.Count.Present || omitted.Count.Value != nil || omitted.Unit.Present || omitted.Unit.Value != nil {
		t.Fatalf("omitted properties must stay zero: %+v %+v", omitted.Count, omitted.Unit)
	}

	// Explicit null records presence with a nil value.
	var cleared struct {
		Count OptionalNullable[float64] `json:"serving_count"`
	}
	if err := json.Unmarshal([]byte(`{"serving_count":null}`), &cleared); err != nil {
		t.Fatalf("unmarshal null: %v", err)
	}
	if !cleared.Count.Present || cleared.Count.Value != nil || !cleared.Count.IsNull() {
		t.Fatalf("explicit null must be Present with nil Value: %+v", cleared.Count)
	}

	// Values set both presence and value.
	var filled struct {
		Count OptionalNullable[float64] `json:"serving_count"`
		Unit  OptionalNullable[string]  `json:"serving_unit"`
	}
	if err := json.Unmarshal([]byte(`{"serving_count":6,"serving_unit":"rolls"}`), &filled); err != nil {
		t.Fatalf("unmarshal values: %v", err)
	}
	if !filled.Count.Present || filled.Count.Value == nil || *filled.Count.Value != 6 || !filled.Count.HasValue() {
		t.Fatalf("value must set Present and Value: %+v", filled.Count)
	}
	if !filled.Unit.Present || filled.Unit.Value == nil || *filled.Unit.Value != "rolls" {
		t.Fatalf("unit value must set Present and Value: %+v", filled.Unit)
	}

	// Zero and negative scalars decode fine; validation lives in the store.
	var zero struct {
		Count OptionalNullable[float64] `json:"serving_count"`
	}
	if err := json.Unmarshal([]byte(`{"serving_count":0}`), &zero); err != nil {
		t.Fatalf("zero must decode: %v", err)
	}
	if !zero.Count.HasValue() || *zero.Count.Value != 0 {
		t.Fatalf("zero must be a present value: %+v", zero.Count)
	}

	// Wrong scalar types are rejected by the standard decoder.
	var wrong struct {
		Count OptionalNullable[float64] `json:"serving_count"`
		Unit  OptionalNullable[string]  `json:"serving_unit"`
	}
	if err := json.Unmarshal([]byte(`{"serving_count":"six"}`), &wrong); err == nil {
		t.Fatalf("string serving_count must be rejected")
	}
	if err := json.Unmarshal([]byte(`{"serving_unit":6}`), &wrong); err == nil {
		t.Fatalf("numeric serving_unit must be rejected")
	}
}

func TestOptionalNullable_DirectConstructors(t *testing.T) {
	// Direct Go callers: the zero value means "omitted".
	var o OptionalNullable[float64]
	if o.Present || o.HasValue() || o.IsNull() {
		t.Fatalf("zero value must mean omitted: %+v", o)
	}

	// Present with a value.
	v := 2.5
	o = OptionalNullable[float64]{Present: true, Value: &v}
	if !o.Present || !o.HasValue() || o.IsNull() {
		t.Fatalf("value constructor semantics wrong: %+v", o)
	}

	// Present with nil is an explicit clear.
	o = OptionalNullable[float64]{Present: true}
	if !o.Present || o.HasValue() || !o.IsNull() {
		t.Fatalf("null constructor semantics wrong: %+v", o)
	}

	// Empty unit normalization: trimmed empty string is a clear, not an error.
	unit, err := normalizeServingUnit("   ")
	if err != nil || unit != "" {
		t.Fatalf("blank unit must normalize to empty (clear), got %q err=%v", unit, err)
	}
	if err := validateServingCount(0); err == nil {
		t.Fatalf("zero serving_count must be rejected")
	}
	if err := validateServingCount(1.5); err != nil {
		t.Fatalf("positive serving_count must pass: %v", err)
	}
}
