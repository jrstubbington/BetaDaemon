package main

import (
	"log"

	"betadaemon/core/foodlib"
)

// Food Library score calculators.
//
// The canonical pure implementations live in betadaemon/core/foodlib
// (foodlib/scoring.go) so the store create/update paths and the HTTP handlers
// — which live in the foodlib package — can call them directly (package main
// cannot be imported by foodlib without an import cycle). The functions below
// are thin, pure delegates exposing the same calculators to the main package,
// where the startup backfill wiring lives.

// NutriScoreInput is an alias for the per-100g/100ml Nutri-Score input.
type NutriScoreInput = foodlib.NutriScoreInput

// ComputeNutriScore returns the lowercase Nutri-Score grade ("a"-"e") computed
// from per-100g/100ml inputs under the updated 2025/2026 rules, or "" when the
// serving weight is missing or <= 0. Pure and deterministic.
func ComputeNutriScore(input NutriScoreInput) string {
	return foodlib.ComputeNutriScore(input)
}

// ComputeNOVAGroup returns the NOVA group (1-4) derived deterministically from
// the ingredient list, or nil when the ingredients string is empty/whitespace.
func ComputeNOVAGroup(ingredients string) *int {
	return foodlib.ComputeNOVAGroupFromIngredients(ingredients)
}

// ClassifyPhysicalForm deterministically classifies a food item as "liquid",
// "semi_solid", or "solid" from its name and category.
func ClassifyPhysicalForm(name, category string) string {
	return foodlib.ClassifyPhysicalForm(name, category)
}

// backfillFoodScoresOnStartup runs the idempotent Food Library score backfill
// (missing physical_form / Nutri-Score / NOVA with explicit provenance) once
// at server startup. Valid Open Food Facts ('off') and user-edited ('manual')
// values are never overwritten; blank/"unknown"/zero scores are treated as
// missing and scored (with 'computed'/'computed_ingredients' provenance)
// even on Manual Entry foods. A second run produces zero changes.
func backfillFoodScoresOnStartup(store *foodlib.Store) {
	if store == nil {
		return
	}
	res, err := store.BackfillScores()
	if err != nil {
		log.Printf("[FoodLib] score backfill failed: %v", err)
		return
	}
	log.Printf("[FoodLib] score backfill complete: scanned=%d updated=%d (physical_form=%d nutriscore=%d nova=%d protected=%d)",
		res.TotalScanned, res.UpdatedCount, res.PhysicalFormsUpdated, res.NutriScoresComputed, res.NovaGroupsComputed, res.ProtectedCount)
}
