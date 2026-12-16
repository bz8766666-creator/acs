// Command cairn-retire verifies that a T5.2 Cairn migration is complete before
// the read-only sidecar is retired (T5.3). It is read-only: it checks the
// snapshot/import records, project/task mappings, and stored evidence files,
// but never stops services or modifies configuration.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/Autumn-27/artex/config"
	"github.com/Autumn-27/artex/db"
	"github.com/Autumn-27/artex/internal/cairnimport"
)

func main() {
	os.Exit(run())
}

func run() int {
	var (
		snapshot     = flag.String("snapshot", "", "legacy Cairn snapshot SQLite file (read-only)")
		sidecarURL   = flag.String("sidecar-url", os.Getenv("CAIRN_SIDECAR_URL"), "T5.1 sidecar URL (default: $CAIRN_SIDECAR_URL)")
		sidecarToken = flag.String("sidecar-token", os.Getenv("CAIRN_SIDECAR_TOKEN"), "T5.1 sidecar token (default: $CAIRN_SIDECAR_TOKEN)")
		expectSHA    = flag.String("expect-sha256", "", "abort unless the snapshot hash matches this sha256")
		dataDir      = flag.String("data", filepath.Join(config.BaseDir(), "data"), "ARTEX data directory (for stored evidence paths)")
		strixRunsDir = flag.String("strix-runs-dir", "", "legacy Strix runs root to verify all runs were imported")
		strixDefault = flag.String("strix-default-project", "", "legacy project for runs without a .cairn-pushed-<pid>.json marker")
		allowMissing = flag.Bool("allow-missing-evidence", false, "downgrade missing/unverified evidence records to warnings")
		reportPath   = flag.String("report", "", "also write the JSON report to this file (mode 0600)")
	)
	flag.Parse()

	sidecarExplicit := false
	flag.Visit(func(f *flag.Flag) {
		if f.Name == "sidecar-url" {
			sidecarExplicit = true
		}
	})
	if strings.TrimSpace(*snapshot) != "" && !sidecarExplicit {
		*sidecarURL = ""
	}
	if strings.TrimSpace(*snapshot) != "" && strings.TrimSpace(*sidecarURL) != "" {
		log.Printf("provide either -snapshot or -sidecar-url, not both")
		return 1
	}
	if strings.TrimSpace(*snapshot) == "" && strings.TrimSpace(*sidecarURL) == "" {
		log.Printf("no source: pass -snapshot <cairn.db> or -sidecar-url <url> (or set CAIRN_SIDECAR_URL)")
		return 1
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	var src cairnimport.Source
	var err error
	if strings.TrimSpace(*snapshot) != "" {
		src, err = cairnimport.OpenSQLiteSource(ctx, *snapshot)
	} else {
		src = cairnimport.NewSidecarSource(*sidecarURL, *sidecarToken)
	}
	if err != nil {
		log.Printf("open source: %v", err)
		return 1
	}
	defer src.Close()

	info, err := src.Info(ctx)
	if err != nil {
		log.Printf("read snapshot info: %v", err)
		return 1
	}
	if strings.TrimSpace(*expectSHA) != "" && !strings.EqualFold(strings.TrimSpace(*expectSHA), info.SHA256) {
		log.Printf("snapshot sha256 mismatch: expected %s, got %s", *expectSHA, info.SHA256)
		return 1
	}

	dsn, source, err := db.DSN()
	if err != nil {
		log.Printf("database config: %v", err)
		return 1
	}
	database, err := db.OpenReadOnly(dsn)
	if err != nil {
		log.Printf("open database (%s): %v", source, err)
		return 1
	}
	defer database.Close()

	report, err := cairnimport.VerifyRetirement(ctx, src, database, cairnimport.RetireOptions{
		DataDir:              *dataDir,
		StrixRunsDir:         *strixRunsDir,
		StrixDefaultProject:  *strixDefault,
		AllowMissingEvidence: *allowMissing,
	})
	if report == nil {
		log.Printf("retirement verification failed: %v", err)
		return 1
	}
	raw, marshalErr := json.MarshalIndent(report, "", "  ")
	if marshalErr != nil {
		log.Printf("encode report: %v", marshalErr)
		return 1
	}
	fmt.Println(string(raw))
	if *reportPath != "" {
		if writeErr := os.WriteFile(*reportPath, append(raw, '\n'), 0o600); writeErr != nil {
			log.Printf("write report: %v", writeErr)
			return 1
		}
	}
	printSummary(report, err)
	if err != nil || !report.OK {
		return 1
	}
	return 0
}

func printSummary(report *cairnimport.RetireReport, runErr error) {
	log.Printf("source=%s sha256=%s import_run=%d status=%s", report.SourceKind, report.SourceHash, report.ImportRunID, report.ImportStatus)
	log.Printf("projects: %d/%d mapped; evidence: total=%d ok=%d missing=%d unverified=%d files_verified=%d files_missing=%d files_corrupt=%d",
		report.MappedProjects, report.Projects, report.Evidence.Total, report.Evidence.OK,
		report.Evidence.Missing, report.Evidence.Unverified, report.Evidence.FilesVerified,
		report.Evidence.FilesMissing, report.Evidence.FilesCorrupt)
	if report.StrixRuns > 0 || report.StrixRunsUnmapped != nil {
		log.Printf("strix runs: %d/%d mapped; artifacts=%d", report.StrixRunsMapped, report.StrixRuns, report.StrixArtifacts)
	}
	for _, w := range report.Warnings {
		log.Printf("warning: %s", w)
	}
	for _, f := range report.Failures {
		log.Printf("failure: %s", f)
	}
	if runErr != nil {
		log.Printf("fatal: %v", runErr)
	}
	if report.OK {
		log.Printf("OK: migration is complete; the read-only Cairn sidecar can be retired")
	} else {
		log.Printf("NOT READY: resolve the failures above before retiring the sidecar")
	}
}
