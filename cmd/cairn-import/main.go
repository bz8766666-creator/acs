// Command cairn-import migrates a read-only legacy Cairn snapshot into ARTEX
// (T5.2). It reads either the snapshot SQLite file or the T5.1 sidecar, reports
// what it would do with --dry-run, and applies project-by-project atomically.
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
		evidenceRoot = flag.String("evidence-root", "", "legacy runs root used to resolve finding evidence_ref")
		dataDir      = flag.String("data", filepath.Join(config.BaseDir(), "data"), "ARTEX data directory (for relative evidence paths)")
		evidenceDir  = flag.String("evidence-dir", "", "evidence copy destination (default: <data>/cairn-import/evidence; '-' disables copy)")
		strixRunsDir = flag.String("strix-runs-dir", "", "legacy Strix runs root (directories containing run.json)")
		strixDefault = flag.String("strix-default-project", "", "legacy project for runs without a .cairn-pushed-<pid>.json marker")
		dryRun       = flag.Bool("dry-run", false, "read and validate without writing to ARTEX or copying evidence")
		reportPath   = flag.String("report", "", "also write the JSON report to this file (mode 0600)")
		failMissing  = flag.Bool("fail-on-missing-evidence", false, "exit 2 when a finding evidence_ref cannot be found")
		maxEvidence  = flag.Int64("max-evidence-bytes", 256<<20, "maximum size of one copied evidence/artifact file")
	)
	flag.Parse()

	// -sidecar-url defaults to CAIRN_SIDECAR_URL (which docker-compose sets).
	// An explicit -snapshot must not conflict with that inherited default; only
	// a user-supplied -sidecar-url counts as "both".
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
	dataAbs, err := filepath.Abs(*dataDir)
	if err != nil {
		log.Printf("data dir: %v", err)
		return 1
	}
	evDir := strings.TrimSpace(*evidenceDir)
	if evDir == "" {
		evDir = filepath.Join(dataAbs, "cairn-import", "evidence")
	}
	if evDir == "-" {
		evDir = ""
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	var src cairnimport.Source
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

	var database *db.DB
	if !*dryRun {
		dsn, source, err := db.DSN()
		if err != nil {
			log.Printf("database config: %v", err)
			return 1
		}
		database, err = db.Open(dsn)
		if err != nil {
			log.Printf("open database (%s): %v", source, err)
			return 1
		}
		defer database.Close()
	}

	importer, err := cairnimport.New(database, src, cairnimport.Options{
		DryRun:              *dryRun,
		ExpectSHA256:        *expectSHA,
		EvidenceRoot:        *evidenceRoot,
		EvidenceDir:         evDir,
		DataDir:             dataAbs,
		StrixRunsDir:        *strixRunsDir,
		StrixDefaultProject: *strixDefault,
		MaxEvidenceBytes:    *maxEvidence,
	})
	if err != nil {
		log.Printf("init importer: %v", err)
		return 1
	}
	report, runErr := importer.Run(ctx)
	if report == nil {
		log.Printf("import failed: %v", runErr)
		return 1
	}
	raw, err := json.MarshalIndent(report, "", "  ")
	if err != nil {
		log.Printf("encode report: %v", err)
		return 1
	}
	fmt.Println(string(raw))
	if *reportPath != "" {
		if err := os.WriteFile(*reportPath, append(raw, '\n'), 0o600); err != nil {
			log.Printf("write report: %v", err)
			return 1
		}
	}
	printSummary(report, runErr)
	if runErr != nil {
		return 1
	}
	if len(report.Errors) > 0 {
		return 1
	}
	if *failMissing && report.Evidence.Missing > 0 {
		return 2
	}
	return 0
}

func printSummary(report *cairnimport.Report, runErr error) {
	log.Printf("mode=%s source=%s sha256=%s", report.Mode, report.SourceKind, report.SourceHash)
	for _, name := range report.SortedCounterNames() {
		c := report.Counts[name]
		if c.Read == 0 && c.Written == 0 && c.Reused == 0 && c.Skipped == 0 && c.Failed == 0 {
			continue
		}
		log.Printf("  %-16s read=%d written=%d reused=%d skipped=%d failed=%d",
			name, c.Read, c.Written, c.Reused, c.Skipped, c.Failed)
	}
	log.Printf("evidence: refs=%d copied=%d existing=%d missing=%d unverified=%d bytes=%d",
		report.Evidence.Refs, report.Evidence.Copied, report.Evidence.Existing,
		report.Evidence.Missing, report.Evidence.Unverified, report.Evidence.Bytes)
	for _, w := range report.Warnings {
		log.Printf("warning: %s", w)
	}
	for _, e := range report.Errors {
		log.Printf("error: %s", e)
	}
	if runErr != nil {
		log.Printf("fatal: %v", runErr)
	}
}
