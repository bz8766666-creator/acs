package main

import (
	"context"
	"errors"
	"log"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/Autumn-27/artex/internal/clauderunner"
)

func main() {
	if err := run(); err != nil {
		log.Fatalf("[claude-runner] %v", err)
	}
}

func run() error {
	versionFile := strings.TrimSpace(os.Getenv("CLAUDE_RUNNER_VERSION_FILE"))
	if versionFile == "" {
		versionFile = "/etc/claude/versions.json"
	}
	manifest, err := clauderunner.LoadManifest(versionFile)
	if err != nil {
		return err
	}
	cfg := clauderunner.Config{
		Addr:        os.Getenv("CLAUDE_RUNNER_ADDR"),
		Token:       os.Getenv("CLAUDE_RUNNER_TOKEN"),
		JobRoot:     os.Getenv("CLAUDE_JOB_ROOT"),
		VersionFile: versionFile,
		ClaudeCLI:   os.Getenv("CLAUDE_CLI"),
	}
	if raw := strings.TrimSpace(os.Getenv("CLAUDE_RUNNER_JOB_TTL")); raw != "" {
		ttl, err := time.ParseDuration(raw)
		if err != nil {
			return err
		}
		cfg.JobTTL = ttl
	}
	if raw := strings.TrimSpace(os.Getenv("CLAUDE_RUN_TIMEOUT")); raw != "" {
		timeout, err := time.ParseDuration(raw)
		if err != nil {
			return err
		}
		cfg.RunTimeout = timeout
	}
	if err := clauderunner.VerifyCLI(cfg.ClaudeCLI, manifest.ClaudeCLIVersion); err != nil {
		return err
	}
	srv, err := clauderunner.New(cfg, manifest)
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	go srv.RunCleanup(ctx)
	httpSrv := &http.Server{Addr: cfg.Addr, Handler: srv.Handler(), ReadHeaderTimeout: 10 * time.Second}
	errCh := make(chan error, 1)
	go func() {
		log.Printf("[claude-runner] listening on %s, job_root=%s, claude_cli=%s, cli_version=%s", cfg.Addr, cfg.JobRoot, cfg.ClaudeCLI, manifest.ClaudeCLIVersion)
		if err := httpSrv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
	}()
	select {
	case err := <-errCh:
		return err
	case <-ctx.Done():
		c, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = httpSrv.Shutdown(c)
		return nil
	}
}
