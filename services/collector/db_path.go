package main

import (
	"os"
	"path/filepath"
)

func getDBPath() string {
	if env := os.Getenv("BETADAEMON_DB_PATH"); env != "" {
		return env
	}
	// Attempt to find the project root by looking for go.mod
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
	// Fallback
	return "../../data/betadaemon.db"
}
