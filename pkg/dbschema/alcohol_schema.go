package dbschema

import (
	"database/sql"
	"fmt"
)

// EnsureAlcoholColumns idempotently adds `alcohol_grams REAL NOT NULL DEFAULT 0.0`
// to existing `meals` and `foods` tables if those tables exist and lack the column.
func EnsureAlcoholColumns(db *sql.DB) error {
	if db == nil {
		return fmt.Errorf("nil database handle")
	}
	for _, table := range []string{"meals", "foods"} {
		exists, err := sqliteTableExists(db, table)
		if err != nil {
			return fmt.Errorf("check table %s: %w", table, err)
		}
		if !exists {
			continue
		}
		hasCol, err := sqliteTableHasColumn(db, table, "alcohol_grams")
		if err != nil {
			return fmt.Errorf("inspect %s columns: %w", table, err)
		}
		if hasCol {
			continue
		}
		if _, err := db.Exec(fmt.Sprintf(`ALTER TABLE %s ADD COLUMN alcohol_grams REAL NOT NULL DEFAULT 0.0`, table)); err != nil {
			return fmt.Errorf("add %s.alcohol_grams: %w", table, err)
		}
	}
	return nil
}

func sqliteTableExists(db *sql.DB, table string) (bool, error) {
	var count int
	if err := db.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name = ?`, table).Scan(&count); err != nil {
		return false, err
	}
	return count > 0, nil
}

func sqliteTableHasColumn(db *sql.DB, table, column string) (bool, error) {
	rows, err := db.Query(fmt.Sprintf(`PRAGMA table_info(%s)`, table))
	if err != nil {
		return false, err
	}
	defer rows.Close()
	for rows.Next() {
		var cid int
		var name, colType string
		var notNull int
		var dflt sql.NullString
		var pk int
		if err := rows.Scan(&cid, &name, &colType, &notNull, &dflt, &pk); err != nil {
			return false, err
		}
		if name == column {
			return true, nil
		}
	}
	return false, rows.Err()
}
