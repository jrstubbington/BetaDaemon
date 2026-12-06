package foodlib

import (
	"encoding/json"
	"fmt"
)

// OptionalNullable decodes a JSON property that must distinguish three
// states: absent from the payload, explicitly null, or carrying a value.
// The legacy single-pointer pattern cannot tell an omitted field from an
// explicit clear, so new nullable request metadata uses this type instead.
//
// Absent properties leave the zero value untouched (Present == false).
// An explicit null sets Present with a nil Value. A value sets both.
type OptionalNullable[T any] struct {
	Present bool
	Value   *T
}

// UnmarshalJSON records presence for explicit nulls as well as values and
// delegates scalar decoding to the standard library so wrong JSON types are
// rejected instead of coerced.
func (o *OptionalNullable[T]) UnmarshalJSON(data []byte) error {
	o.Present = true
	if string(data) == "null" {
		o.Value = nil
		return nil
	}
	var v T
	if err := json.Unmarshal(data, &v); err != nil {
		return fmt.Errorf("decode optional value: %w", err)
	}
	o.Value = &v
	return nil
}

// IsNull reports whether the property was present in the payload as an
// explicit null (a request to clear the stored value).
func (o *OptionalNullable[T]) IsNull() bool {
	return o.Present && o.Value == nil
}

// HasValue reports whether the property was present with a concrete value.
func (o *OptionalNullable[T]) HasValue() bool {
	return o.Present && o.Value != nil
}
