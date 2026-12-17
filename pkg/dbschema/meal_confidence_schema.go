package dbschema

import (
	"database/sql"
	"fmt"
	"strings"
)

const (
	// MealSourceVerifiedWeighed indicates manually entered, weighed, or Food Library verified meals.
	MealSourceVerifiedWeighed = "verified_weighed"
	// MealSourceChainMenuAPI indicates nutrition sourced from a chain restaurant menu API.
	MealSourceChainMenuAPI = "chain_menu_api"
	// MealSourceAIEstimate indicates an AI quick-estimate from text and/or plate photo.
	MealSourceAIEstimate = "ai_estimate"
)

// NormalizeMealSourceConfidence trims, lowercases, and normalizes a meal source_confidence value,
// defaulting empty or unknown values to verified_weighed for backward compatibility.
func NormalizeMealSourceConfidence(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case MealSourceChainMenuAPI:
		return MealSourceChainMenuAPI
	case MealSourceAIEstimate:
		return MealSourceAIEstimate
	case MealSourceVerifiedWeighed:
		return MealSourceVerifiedWeighed
	default:
		return MealSourceVerifiedWeighed
	}
}

// IsValidMealSourceConfidence reports whether raw is empty (omitted) or one of the
// canonical source_confidence enum values.
func IsValidMealSourceConfidence(raw string) bool {
	trimmed := strings.ToLower(strings.TrimSpace(raw))
	switch trimmed {
	case "", MealSourceVerifiedWeighed, MealSourceChainMenuAPI, MealSourceAIEstimate:
		return true
	default:
		return false
	}
}

// EnsureMealSourceConfidenceColumn idempotently adds
// `source_confidence TEXT NOT NULL DEFAULT 'verified_weighed'` to an existing `meals` table.
func EnsureMealSourceConfidenceColumn(db *sql.DB) error {
	if db == nil {
		return fmt.Errorf("nil database handle")
	}
	exists, err := sqliteTableExists(db, "meals")
	if err != nil {
		return fmt.Errorf("check table meals: %w", err)
	}
	if !exists {
		return nil
	}
	hasCol, err := sqliteTableHasColumn(db, "meals", "source_confidence")
	if err != nil {
		return fmt.Errorf("inspect meals columns: %w", err)
	}
	if hasCol {
		return nil
	}
	if _, err := db.Exec(`ALTER TABLE meals ADD COLUMN source_confidence TEXT NOT NULL DEFAULT 'verified_weighed'`); err != nil {
		return fmt.Errorf("add meals.source_confidence: %w", err)
	}
	return nil
}
