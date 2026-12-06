package foodlib

import (
	"math"
	"regexp"
	"strconv"
	"strings"
)

// servingCountUnitRe matches a whole serving description of the form
// "<count> <unit>" with an optional descriptive parenthesized gram weight,
// e.g. "6 rolls", "10 pc", "2 slices", " 6 Rolls (90 g) ", ".5 bar".
// It is compiled once; per-row compilation would be wasteful.
var servingCountUnitRe = regexp.MustCompile(
	`(?i)^\s*([0-9]+(?:\.[0-9]+)?|\.[0-9]+)\s+([a-z]+)\s*(?:\(\s*[0-9]+(?:\.[0-9]+)?\s*g\s*\))?\s*$`)

// servingUnitAliases maps a conservative allowlist of count-unit words to
// their canonical label. Singular forms canonicalize to the plural except
// the deliberately irregular "pc" and "pkg". Mass/volume terms (g, oz, cup,
// ...) are intentionally absent: a bare weight is never a count.
var servingUnitAliases = map[string]string{
	"roll": "rolls", "rolls": "rolls",
	"slice": "slices", "slices": "slices",
	"pc": "pc", "pcs": "pc", "piece": "pc", "pieces": "pc",
	"cookie": "cookies", "cookies": "cookies",
	"cracker": "crackers", "crackers": "crackers",
	"bar": "bars", "bars": "bars",
	"bun": "buns", "buns": "buns",
	"egg": "eggs", "eggs": "eggs",
	"tablet": "tablets", "tablets": "tablets",
	"capsule": "capsules", "capsules": "capsules",
	"package": "pkg", "packages": "pkg", "pkg": "pkg",
	"pack": "packs", "packs": "packs",
	"can": "cans", "cans": "cans",
	"bottle": "bottles", "bottles": "bottles",
	"apple": "apples", "apples": "apples",
	"burger": "burgers", "burgers": "burgers",
	"link": "links", "links": "links",
	"unit": "units", "units": "units",
}

// canonicalServingUnit returns the canonical alias for a unit word, or "" when
// the word is not in the conservative allowlist.
func canonicalServingUnit(word string) string {
	return servingUnitAliases[strings.ToLower(strings.TrimSpace(word))]
}

// InferServingCountUnit infers an item count and count-unit label from a
// serving description such as "6 rolls" or "10 pc (30g)". It is deliberately
// conservative: unknown words, mass/volume terms, fractions, ranges, prose,
// and nonpositive counts all fail (ok == false) rather than guessing.
// The helper is pure and never writes to the database.
func InferServingCountUnit(description string) (count float64, unit string, ok bool) {
	m := servingCountUnitRe.FindStringSubmatch(description)
	if m == nil {
		return 0, "", false
	}
	parsed, err := parsePositiveFloat(m[1])
	if err != nil {
		return 0, "", false
	}
	canonical := canonicalServingUnit(m[2])
	if canonical == "" {
		return 0, "", false
	}
	return parsed, canonical, true
}

// ResolveServingMetadata projects effective serving metadata for API reads.
// Explicit stored values always win; inference from the description only
// fills NULL fields and is never persisted. Manual entries are preserved
// verbatim even when they disagree with the description, and invalid legacy
// values are passed through untouched rather than overwritten.
func ResolveServingMetadata(description string, storedCount *float64, storedUnit *string) (count *float64, unit *string) {
	switch {
	case storedCount != nil && storedUnit != nil:
		// Both manual fields present: manual entries always win.
		return storedCount, storedUnit

	case storedCount != nil:
		// Manual count preserved; fill only the inferred unit when parseable.
		inferredCount, inferredUnit, ok := InferServingCountUnit(description)
		_ = inferredCount
		if !ok {
			return storedCount, nil
		}
		return storedCount, &inferredUnit

	case storedUnit != nil:
		// Manual unit preserved; attach an inferred count only when the
		// description's unit is equivalent under the alias map.
		inferredCount, inferredUnit, ok := InferServingCountUnit(description)
		if !ok || canonicalServingUnit(*storedUnit) == "" ||
			canonicalServingUnit(*storedUnit) != canonicalServingUnit(inferredUnit) {
			return nil, storedUnit
		}
		return &inferredCount, storedUnit

	default:
		// Both NULL: pure description-based defaults, or nothing.
		inferredCount, inferredUnit, ok := InferServingCountUnit(description)
		if !ok {
			return nil, nil
		}
		return &inferredCount, &inferredUnit
	}
}

// parsePositiveFloat parses a decimal count and requires a finite value > 0.
func parsePositiveFloat(raw string) (float64, error) {
	v, err := strconv.ParseFloat(raw, 64)
	if err != nil {
		return 0, err
	}
	if math.IsNaN(v) || math.IsInf(v, 0) || v <= 0 {
		return 0, strconv.ErrSyntax
	}
	return v, nil
}
