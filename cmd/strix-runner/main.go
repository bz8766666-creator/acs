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

	"github.com/Autumn-27/artex/internal/strixproxy"
	"github.com/Autumn-27/artex/internal/strixrunner"
)

func main() {
	if len(os.Args) > 1 && os.Args[1] == "proxy" {
		os.Exit(strixproxy.Run())
	}
	if err := runRunner(); err != nil {
		log.Fatalf("[strix-runner] %v", err)
	}
}

func runRunner() error {
	versionFile := strings.TrimSpace(os.Getenv("STRIX_RUNNER_VERSION_FILE"))
	if versionFile == "" {
		versionFile = "/etc/strix/versions.json"
	}
	manifest, err := strixrunner.LoadManifest(versionFile)
	if err != nil {
		return err
	}
	cfg := strixrunner.Config{
		Addr:            os.Getenv("STRIX_RUNNER_ADDR"),
		Token:           os.Getenv("STRIX_RUNNER_TOKEN"),
		JobRoot:         os.Getenv("STRIX_JOB_ROOT"),
		HostJobRoot:     os.Getenv("STRIX_HOST_JOB_ROOT"),
		VersionFile:     versionFile,
		DockerHost:      os.Getenv("STRIX_DOCKER_HOST"),
		DockerToken:     os.Getenv("STRIX_DOCKER_PROXY_TOKEN"),
		SandboxNetwork:  os.Getenv("STRIX_SANDBOX_NETWORK"),
		KaliImage:       os.Getenv("STRIX_KALI_IMAGE"),
		StrixCLI:        os.Getenv("STRIX_CLI"),
		DockerLocalAddr: os.Getenv("STRIX_DOCKER_LOCAL_ADDR"),
	}
	if raw := strings.TrimSpace(os.Getenv("STRIX_SCAN_TIMEOUT")); raw != "" {
		timeout, err := time.ParseDuration(raw)
		if err != nil {
			return err
		}
		cfg.ScanTimeout = timeout
	}
	if raw := strings.TrimSpace(os.Getenv("STRIX_JOB_TTL")); raw != "" {
		ttl, err := time.ParseDuration(raw)
		if err != nil {
			return err
		}
		cfg.JobTTL = ttl
	}
	srv, err := strixrunner.New(cfg, manifest)
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	go srv.RunCleanup(ctx)
	if err := srv.StartDockerAuthProxy(ctx); err != nil {
		log.Printf("[strix-runner] docker auth proxy disabled: %v", err)
	}
	httpSrv := &http.Server{Addr: cfg.Addr, Handler: srv.Handler(), ReadHeaderTimeout: 10 * time.Second}
	errCh := make(chan error, 1)
	go func() {
		log.Printf("[strix-runner] listening on %s, job_root=%s, strix_commit=%s", cfg.Addr, cfg.JobRoot, manifest.StrixCommit)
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
