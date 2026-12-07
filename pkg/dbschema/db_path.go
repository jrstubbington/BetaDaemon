package dbschema

import (
	"os"
	"path/filepath"
)

// GetDBPath resolves the shared SQLite database file path.
// BETADAEMON_DB_PATH takes precedence; otherwise it walks up from the
// working directory looking for go.work and returns <root>/data/betadaemon.db.
func GetDBPath() string {
	if env := os.Getenv("BETADAEMON_DB_PATH"); env != "" {
		return env
	}
	dir, err := os.Getwd()
	if err == nil {
		for {
			if _, err := os.Stat(filepath.Join(dir, "go.work")); err == nil {
				return filepath.Join(dir, "data", "betadaemon.db")
			}
			parent := filepath.Dir(dir)
			if parent == dir {
				break
			}
			dir = parent
		}
	}
	return "../../data/betadaemon.db"
}
