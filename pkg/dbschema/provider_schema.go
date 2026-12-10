package dbschema

import (
	"database/sql"
	"fmt"
)

type providerColumnSpec struct {
	table      string
	column     string
	definition string
}

var providerColumnSpecs = []providerColumnSpec{
	{table: "bg_readings", column: "source", definition: "TEXT NOT NULL DEFAULT 'cgm'"},
	{table: "bg_readings", column: "provider", definition: "TEXT NOT NULL DEFAULT ''"},
	{table: "bg_readings", column: "external_id", definition: "TEXT"},
	{table: "insulin_doses", column: "formulation", definition: "TEXT NOT NULL DEFAULT ''"},
	{table: "insulin_doses", column: "delivery_mode", definition: "TEXT NOT NULL DEFAULT ''"},
	{table: "sensor_changes", column: "provider", definition: "TEXT"},
	{table: "site_changes", column: "site_kind", definition: "TEXT"},
}

const bgReadingsProviderExternalIDIndexSQL = `CREATE UNIQUE INDEX IF NOT EXISTS idx_bg_readings_provider_external_id
ON bg_readings(provider, external_id)
WHERE external_id IS NOT NULL`

// ApplyProviderColumns idempotently adds additive glucose-provider and
// insulin-delivery metadata columns to existing tables, plus the partial
// unique index on bg_readings(provider, external_id) WHERE external_id IS NOT NULL.
// Missing tables are skipped so either collector or core may initialize first.
func ApplyProviderColumns(db *sql.DB) error {
	if db == nil {
		return fmt.Errorf("nil database handle")
	}

	tableExists := make(map[string]bool, 4)
	for _, spec := range providerColumnSpecs {
		exists, known := tableExists[spec.table]
		if !known {
			var err error
			exists, err = sqliteTableExists(db, spec.table)
			if err != nil {
				return fmt.Errorf("check table %s: %w", spec.table, err)
			}
			tableExists[spec.table] = exists
		}
		if !exists {
			continue
		}

		hasCol, err := sqliteTableHasColumn(db, spec.table, spec.column)
		if err != nil {
			return fmt.Errorf("inspect %s columns: %w", spec.table, err)
		}
		if hasCol {
			continue
		}

		if _, err := db.Exec(fmt.Sprintf(`ALTER TABLE %s ADD COLUMN %s %s`, spec.table, spec.column, spec.definition)); err != nil {
			// Guard against concurrent startup between collector and core adding
			// the same column between PRAGMA table_info and ALTER TABLE.
			if existsNow, checkErr := sqliteTableHasColumn(db, spec.table, spec.column); checkErr == nil && existsNow {
				continue
			}
			return fmt.Errorf("add %s.%s: %w", spec.table, spec.column, err)
		}
	}

	if tableExists["bg_readings"] {
		if _, err := db.Exec(bgReadingsProviderExternalIDIndexSQL); err != nil {
			return fmt.Errorf("create index idx_bg_readings_provider_external_id: %w", err)
		}
	}

	return nil
}
