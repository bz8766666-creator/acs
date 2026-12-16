package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/Autumn-27/artex/internal/cairnsidecar"
)

func main() {
	if len(os.Args) < 2 {
		usage()
		os.Exit(2)
	}
	var err error
	switch os.Args[1] {
	case "export":
		err = runExport(os.Args[2:])
	case "verify":
		err = runVerify(os.Args[2:])
	case "serve":
		err = runServe()
	default:
		usage()
		os.Exit(2)
	}
	if err != nil {
		log.Fatalf("[cairn-sidecar] %v", err)
	}
}

func usage() {
	fmt.Println("usage: cairn-sidecar <export --src PATH --out PATH | verify --snapshot PATH | serve>")
}

func runExport(args []string) error {
	fs := flag.NewFlagSet("export", flag.ContinueOnError)
	src := fs.String("src", "", "live Cairn SQLite DB path")
	out := fs.String("out", "", "snapshot output path")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *src == "" || *out == "" {
		return errors.New("export requires --src and --out")
	}
	info, err := cairnsidecar.ExportSnapshot(context.Background(), *src, *out)
	if err != nil {
		return err
	}
	b, _ := json.MarshalIndent(info, "", "  ")
	fmt.Println(string(b))
	return nil
}

func runVerify(args []string) error {
	fs := flag.NewFlagSet("verify", flag.ContinueOnError)
	path := fs.String("snapshot", "", "snapshot path")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *path == "" {
		return errors.New("verify requires --snapshot")
	}
	info, err := cairnsidecar.VerifySnapshotFile(context.Background(), *path)
	if err != nil {
		return err
	}
	b, _ := json.MarshalIndent(info, "", "  ")
	fmt.Println(string(b))
	return nil
}

func runServe() error {
	cfg := cairnsidecar.Config{
		Addr:         strings.TrimSpace(os.Getenv("CAIRN_SIDECAR_ADDR")),
		Token:        strings.TrimSpace(os.Getenv("CAIRN_SIDECAR_TOKEN")),
		SnapshotPath: strings.TrimSpace(os.Getenv("CAIRN_SNAPSHOT_PATH")),
	}
	srv, err := cairnsidecar.New(cfg, cfg.SnapshotPath)
	if err != nil {
		return err
	}
	defer srv.Close()
	srv.LogStartup()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	httpSrv := &http.Server{Addr: cfg.Addr, Handler: srv.Handler(), ReadHeaderTimeout: 10 * time.Second}
	errCh := make(chan error, 1)
	go func() {
		addr := cfg.Addr
		if addr == "" {
			addr = ":8792"
		}
		log.Printf("[cairn-sidecar] listening on %s (read-only; no write API)", addr)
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
