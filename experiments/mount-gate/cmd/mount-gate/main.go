package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"

	mountgate "github.com/onno-drive/onno/experiments/mount-gate"
)

func main() {
	runFTS5 := flag.Bool("fts5", false, "run 50 MiB FTS5 trigram benchmark")
	runMount := flag.Bool("mount", false, "run 100-op virtual mount harness and driver probe")
	fts5MiB := flag.Int64("mib", 50, "target corpus size in MiB for FTS5 benchmark")
	flag.Parse()

	if !*runFTS5 && !*runMount {
		*runFTS5 = true
		*runMount = true
	}

	tmpDir, err := os.MkdirTemp("", "onno-mount-gate-*")
	if err != nil {
		fmt.Fprintf(os.Stderr, "mkdirtemp: %v\n", err)
		os.Exit(1)
	}
	defer func() { _ = os.RemoveAll(tmpDir) }()

	if *runMount {
		rep, err := mountgate.Run100OpHarness(tmpDir)
		if err != nil {
			fmt.Fprintf(os.Stderr, "mount harness failed: %v\n", err)
			os.Exit(1)
		}
		enc, _ := json.MarshalIndent(rep, "", "  ")
		fmt.Printf("=== MOUNT HARNESS ===\n%s\n", string(enc))
	}

	if *runFTS5 {
		ftsDir, err := os.MkdirTemp(tmpDir, "fts5-*")
		if err != nil {
			fmt.Fprintf(os.Stderr, "mkdirtemp fts5: %v\n", err)
			os.Exit(1)
		}
		rep, err := mountgate.RunFTS5Experiment(ftsDir, *fts5MiB*1024*1024)
		if err != nil {
			fmt.Fprintf(os.Stderr, "fts5 benchmark failed: %v\n", err)
			os.Exit(1)
		}
		enc, _ := json.MarshalIndent(rep, "", "  ")
		fmt.Printf("=== FTS5 TRIGRAM BENCHMARK ===\n%s\n", string(enc))
		if !rep.PassedRatio || !rep.PassedQueries {
			os.Exit(2)
		}
	}
}
