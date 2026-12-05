package foodlib

import (
	"fmt"
)

// BackfillScoreDiff describes one field change applied by BackfillScores.
type BackfillScoreDiff struct {
	ID       int    `json:"id"`
	Name     string `json:"name"`
	Field    string `json:"field"` // physical_form | nutriscore_grade | nova_group
	OldValue string `json:"old_value"`
	NewValue string `json:"new_value"`
}

// BackfillScoresResult summarizes an idempotent score backfill run.
type BackfillScoresResult struct {
	TotalScanned         int                 `json:"total_scanned"`
	UpdatedCount         int                 `json:"updated_count"`
	PhysicalFormsUpdated int                 `json:"physical_forms_updated"`
	NutriScoresComputed  int                 `json:"nutriscores_computed"`
	NovaGroupsComputed   int                 `json:"nova_groups_computed"`
	ProtectedCount       int                 `json:"protected_count"`
	Diffs                []BackfillScoreDiff `json:"diffs"`
}

// BackfillScores idempotently populates missing physical_form, nutriscore_grade,
// and nova_group values on the foods table with explicit provenance
// (nutriscore_source='computed', nova_source='computed_ingredients').
//
// Safety rules (all enforced by the pure apply*Fallback helpers):
//   - VALID, non-empty Open Food Facts values ('off') and user-edited values
//     ('manual') are NEVER overwritten with computed fallbacks.
//   - Blank, "unknown", or zero scores are treated as MISSING and are scored
//     even when the row carries 'manual'/'off' provenance or the food is a
//     Manual Entry item — a blank score is missing, not protected.
//   - Existing valid grades/groups (including legacy rows with no recorded
//     source) are never overwritten.
//   - physical_form is only reclassified for legacy rows still carrying the
//     migration default 'solid' that have never been touched by scoring
//     provenance, so beverages created before the migration are scored in the
//     beverage category. Once a row carries any score provenance (or a
//     user-supplied form), its physical form is left alone.
//   - updated_at is intentionally NOT bumped: this is a metadata backfill,
//     not a user edit.
//
// Running it twice produces zero changes on the second run.
func (s *Store) BackfillScores() (*BackfillScoresResult, error) {
	foods, err := s.ListFoods()
	if err != nil {
		return nil, err
	}

	res := &BackfillScoresResult{Diffs: make([]BackfillScoreDiff, 0)}

	for _, f := range foods {
		res.TotalScanned++

		// A row counts as protected only when a VALID, non-empty score is
		// owned by OFF or the user. Blank/"unknown"/zero scores — even with
		// 'manual' provenance, even on Manual Entry foods — are missing and
		// get scored below.
		nutriProtected := !isMissingNutriScore(f.NutriscoreGrade) &&
			(f.NutriscoreSource == NutriScoreSourceOff || f.NutriscoreSource == NutriScoreSourceManual)
		novaProtected := !isMissingNovaGroup(f.NovaGroup) &&
			(f.NovaSource == NovaSourceOff || f.NovaSource == NovaSourceManual)
		if nutriProtected || novaProtected {
			res.ProtectedCount++
		}

		// --- physical form ---
		currentForm := NormalizePhysicalForm(f.PhysicalForm)
		newForm := currentForm
		if currentForm == "" {
			// Defensive: normalize an invalid/empty stored value.
			newForm = ClassifyPhysicalForm(f.Name, f.Category)
		} else if currentForm == PhysicalFormSolid && f.NutriscoreSource == "" && f.NovaSource == "" {
			// Legacy row still on the migration default: reclassify once so
			// pre-migration beverages are scored in the beverage category.
			if classified := ClassifyPhysicalForm(f.Name, f.Category); classified != PhysicalFormSolid {
				newForm = classified
			}
		}

		// --- Nutri-Score (computed fallback, provenance-aware) ---
		computeNutri := func() string {
			input, ok := BuildNutriScoreInput(f.ServingWeightG, f.CarbsG, f.FatG, f.ProteinG, f.SugarG, f.FiberG, f.SaturatedFatG, f.SodiumMg, newForm)
			if !ok {
				return ""
			}
			return ComputeNutriScore(input)
		}
		grade, gradeSrc := applyNutriScoreFallback(f.NutriscoreGrade, f.NutriscoreSource, computeNutri)

		// --- NOVA (computed fallback from ingredients, provenance-aware) ---
		nova, novaSrc := applyNovaFallback(f.NovaGroup, f.NovaSource, func() *int {
			return ComputeNOVAGroupFromIngredients(f.IngredientsText)
		})

		// --- persist only what actually changed ---
		changed := false
		if newForm != currentForm {
			changed = true
			res.PhysicalFormsUpdated++
			res.Diffs = append(res.Diffs, BackfillScoreDiff{
				ID: f.ID, Name: f.Name, Field: "physical_form",
				OldValue: f.PhysicalForm, NewValue: newForm,
			})
		}
		if grade != f.NutriscoreGrade {
			changed = true
			res.NutriScoresComputed++
			res.Diffs = append(res.Diffs, BackfillScoreDiff{
				ID: f.ID, Name: f.Name, Field: "nutriscore_grade",
				OldValue: f.NutriscoreGrade, NewValue: grade,
			})
		}
		if !intPtrEqual(nova, f.NovaGroup) {
			changed = true
			res.NovaGroupsComputed++
			res.Diffs = append(res.Diffs, BackfillScoreDiff{
				ID: f.ID, Name: f.Name, Field: "nova_group",
				OldValue: intPtrString(f.NovaGroup), NewValue: intPtrString(nova),
			})
		}

		if changed {
			res.UpdatedCount++
			if err := s.updateFoodScoreFields(f.ID, newForm, grade, gradeSrc, nova, novaSrc); err != nil {
				return nil, fmt.Errorf("backfill food %d (%s): %w", f.ID, f.Name, err)
			}
		}
	}

	return res, nil
}

// updateFoodScoreFields persists resolved scoring fields for one food row.
// It deliberately does not touch updated_at (metadata backfill, not a user edit).
func (s *Store) updateFoodScoreFields(id int, physicalForm, nutriscoreGrade, nutriscoreSource string, novaGroup *int, novaSource string) error {
	conn, err := s.db()
	if err != nil {
		return err
	}
	if physicalForm == "" {
		physicalForm = PhysicalFormSolid
	}
	res, err := conn.Exec(`
		UPDATE foods SET
			physical_form = ?,
			nutriscore_grade = ?,
			nutriscore_source = ?,
			nova_group = ?,
			nova_source = ?
		WHERE id = ?`,
		physicalForm,
		nullStr(nutriscoreGrade),
		nullStr(nutriscoreSource),
		nullInt(novaGroup),
		nullStr(novaSource),
		id,
	)
	if err != nil {
		return err
	}
	if affected, err := res.RowsAffected(); err == nil && affected == 0 {
		return ErrFoodNotFound
	}
	return nil
}
