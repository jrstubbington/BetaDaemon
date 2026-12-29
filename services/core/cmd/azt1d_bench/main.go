package main

import (
	"flag"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

// BenchConfig configures the headless AZT1D multi-cohort benchmark run.
type BenchConfig struct {
	DataDir     string
	OutDir      string
	Smoke       bool
	SmokeN      int
	MaxSubjects int
	Subjects    string
	TrainFrac   float64
	Workers     int
	EnableTier2 bool
	AutoBasal   bool
	KeepDBs     bool
}

func osRemoveQuiet(path string) error {
	err := os.Remove(path)
	if os.IsNotExist(err) {
		return nil
	}
	return err
}

// RunBenchmark discovers subjects, runs isolated 3-arm evaluations across a
// bounded worker pool, and writes CSV + Markdown leaderboards to cfg.OutDir.
func RunBenchmark(cfg BenchConfig) ([]SubjectResult, error) {
	if cfg.DataDir == "" {
		return nil, fmt.Errorf("--data-dir is required")
	}
	if cfg.OutDir == "" {
		cfg.OutDir = "./azt1d_bench_out"
	}
	if cfg.TrainFrac <= 0 {
		cfg.TrainFrac = 0.65
	}
	if cfg.Workers <= 0 {
		cfg.Workers = 2
	}
	if cfg.SmokeN <= 0 {
		cfg.SmokeN = 2
	}

	sources, err := DiscoverSubjects(cfg.DataDir)
	if err != nil {
		return nil, err
	}
	demographics, err := LoadDemographics(cfg.DataDir)
	if err != nil {
		log.Printf("[azt1d-bench] warning: demographics load skipped: %v", err)
		demographics = map[string]SubjectDemographics{}
	}

	if strings.TrimSpace(cfg.Subjects) != "" {
		want := make(map[string]bool)
		for _, tok := range strings.Split(cfg.Subjects, ",") {
			if k := strings.TrimSpace(tok); k != "" {
				want[canonicalSubjectKey(k)] = true
			}
		}
		var filtered []SubjectSource
		for _, s := range sources {
			if want[canonicalSubjectKey(s.SubjectID)] {
				filtered = append(filtered, s)
			}
		}
		if len(filtered) == 0 {
			return nil, fmt.Errorf("no subjects matched --subjects=%q", cfg.Subjects)
		}
		sources = filtered
	} else if cfg.Smoke && len(sources) > cfg.SmokeN {
		sources = sources[:cfg.SmokeN]
	} else if cfg.MaxSubjects > 0 && len(sources) > cfg.MaxSubjects {
		sources = sources[:cfg.MaxSubjects]
	}

	if err := os.MkdirAll(cfg.OutDir, 0o755); err != nil {
		return nil, fmt.Errorf("create out-dir: %w", err)
	}
	tmpDBDir, err := os.MkdirTemp("", "azt1d_bench_dbs_*")
	if err != nil {
		return nil, fmt.Errorf("create temp db dir: %w", err)
	}
	if !cfg.KeepDBs {
		defer func() { _ = os.RemoveAll(tmpDBDir) }()
	}

	results := make([]SubjectResult, len(sources))
	jobs := make(chan int, len(sources))
	for i := range sources {
		jobs <- i
	}
	close(jobs)

	workers := cfg.Workers
	if workers > len(sources) {
		workers = len(sources)
	}
	var wg sync.WaitGroup
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for idx := range jobs {
				src := sources[idx]
				var demoPtr *SubjectDemographics
				if d, ok := demographics[canonicalSubjectKey(src.SubjectID)]; ok {
					dc := d
					demoPtr = &dc
				}
				log.Printf("[azt1d-bench] [%d/%d] starting %s (%s)", idx+1, len(sources), src.SubjectID, filepath.Base(src.FilePath))
				r := RunSubjectBenchmark(src, demoPtr, tmpDBDir, cfg)
				results[idx] = r
				if r.Err != "" {
					log.Printf("[azt1d-bench] [%d/%d] %s FAILED: %s (%.1fs)", idx+1, len(sources), r.SubjectID, r.Err, r.DurationSec)
				} else {
					log.Printf("[azt1d-bench] [%d/%d] %s DONE: A=%.1f B=%.1f C=%.1f (EnKF2h B=%.1f C=%.1f) [%s] (%.1fs)",
						idx+1, len(sources), r.SubjectID,
						r.ArmA.OpenLoop.RMSE, r.ArmB.OpenLoop.RMSE, r.ArmC.OpenLoop.RMSE,
						r.ArmB.EnKF2h.RMSE, r.ArmC.EnKF2h.RMSE,
						mapStatusLabel(r.Cal), r.DurationSec)
				}
			}
		}()
	}
	wg.Wait()

	csvPath := filepath.Join(cfg.OutDir, "leaderboard.csv")
	mdPath := filepath.Join(cfg.OutDir, "leaderboard.md")
	if err := WriteCSVLeaderboard(csvPath, results); err != nil {
		return results, fmt.Errorf("write CSV leaderboard: %w", err)
	}
	if err := WriteMarkdownLeaderboard(mdPath, cfg, results); err != nil {
		return results, fmt.Errorf("write Markdown leaderboard: %w", err)
	}
	log.Printf("[azt1d-bench] wrote %s and %s", csvPath, mdPath)
	return results, nil
}

func main() {
	var cfg BenchConfig
	flag.StringVar(&cfg.DataDir, "data-dir", "", "Path to AZT1D dataset directory containing subject CSV files")
	flag.StringVar(&cfg.OutDir, "out-dir", "./azt1d_bench_out", "Output directory for leaderboard.csv and leaderboard.md")
	flag.BoolVar(&cfg.Smoke, "smoke", false, "Run fast smoke benchmark on the first --smoke-n subjects")
	flag.IntVar(&cfg.SmokeN, "smoke-n", 2, "Number of subjects to run when --smoke is set")
	flag.IntVar(&cfg.MaxSubjects, "max-subjects", 0, "Optional cap on number of subjects (0 = all)")
	flag.StringVar(&cfg.Subjects, "subjects", "", "Optional comma-separated subject filter (e.g. \"Subject 1,Subject 2,Subject 14\")")
	flag.Float64Var(&cfg.TrainFrac, "train-frac", 0.65, "Chronological training split fraction (0.1 < f < 0.9)")
	flag.IntVar(&cfg.Workers, "workers", 2, "Number of parallel subject worker goroutines")
	flag.BoolVar(&cfg.EnableTier2, "tier2", true, "Run monthly Tier-2 6D structural MAP after Tier-1 on Arm C")
	flag.BoolVar(&cfg.AutoBasal, "auto-basal", false, "Enable SmartAdjust AutoBasal simulation during rollouts/EnKF")
	flag.BoolVar(&cfg.KeepDBs, "keep-dbs", false, "Retain temporary per-subject SQLite databases after completion")
	flag.Parse()

	if cfg.DataDir == "" {
		fmt.Fprintln(os.Stderr, "error: --data-dir is required")
		flag.Usage()
		os.Exit(2)
	}
	if _, err := RunBenchmark(cfg); err != nil {
		log.Fatalf("[azt1d-bench] %v", err)
	}
}
