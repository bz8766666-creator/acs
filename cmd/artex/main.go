// Command artex runs the ARTEX backend: PostgreSQL-backed dual graph stores,
// the event-driven exploration engine, and the JSON HTTP API consumed by the
// shadcn/ui frontend.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/Autumn-27/artex/agent"
	"github.com/Autumn-27/artex/config"
	"github.com/Autumn-27/artex/db"
	"github.com/Autumn-27/artex/internal/builtinskills"
	"github.com/Autumn-27/artex/internal/dockerproxy"
	"github.com/Autumn-27/artex/internal/secretbox"
	"github.com/Autumn-27/artex/internal/toolguard"
	"github.com/Autumn-27/artex/selfupdate"
	"github.com/Autumn-27/artex/server"
)

// version is the build version, injected at release time via
// -ldflags "-X main.version=<tag>". Defaults to "dev" for local builds.
var version = "dev"

const banner = `
    _    ____ _____ _______  __
   / \  |  _ \_   _| ____\ \/ /
  / _ \ | |_) || | |  _|  \  /
 / ___ \|  _ < | | | |___ /  \
/_/   \_\_| \_\|_| |_____/_/\_\
`

// printBanner writes the startup banner + version/runtime info to stdout.
func printBanner(addr string) {
	fmt.Print(banner)
	fmt.Println("  AI 自主渗透测试系统")
	fmt.Printf("  版本 %s  ·  %s/%s  ·  %s  ·  监听 %s\n\n",
		version, runtime.GOOS, runtime.GOARCH, runtime.Version(), addr)
}

// main only maps run's result onto the process exit code. The exit code is part
// of the update protocol — the supervising start script reads it to decide
// whether to relaunch us (see selfupdate.ExitRestart) — so the body has to live
// in a function that can *return* rather than os.Exit past its own defers.
func main() {
	if code, handled := toolguard.BackgroundHelper(os.Args[1:]); handled {
		os.Exit(code)
	}
	if code, handled := dockerproxy.HandleCLI(os.Args[1:]); handled {
		os.Exit(code)
	}
	os.Exit(run())
}

func run() int {
	var (
		addr          = flag.String("addr", ":8787", "HTTP listen address")
		dataDir       = flag.String("data", filepath.Join(config.BaseDir(), "data"), "local data directory (traffic SQLite index, files, archives; default: data/ next to the executable)")
		proxy         = flag.String("proxy", "127.0.0.1:8788", "traffic recording proxy address (empty to disable)")
		migrateDryRun = flag.Bool("migrate-dry-run", false, "print pending database migrations without applying them and exit")
	)
	flag.Parse()

	if *migrateDryRun {
		dsn, source, err := db.DSN()
		if err != nil {
			log.Printf("[migrate] %v", err)
			return 1
		}
		plan, err := db.PlanMigrations(context.Background(), dsn)
		if err != nil {
			log.Printf("[migrate] dry-run failed: %v", err)
			return 1
		}
		fmt.Printf("database source: %s\n", source)
		bad := false
		for _, p := range plan {
			status := "pending"
			switch {
			case p.Applied && p.ChecksumMatch:
				status = "applied"
			case p.Applied && !p.ChecksumMatch:
				status = "CHECKSUM MISMATCH"
				bad = true
			}
			fmt.Printf("%-7s %-32s %s\n", status, p.Version, p.Name)
		}
		if bad {
			return 1
		}
		return 0
	}

	// hand the build version to the server package so GET /api/health can report it
	// to the frontend top bar.
	server.BuildVersion = version

	printBanner(*addr)

	// capture backend logs into the in-memory sink (still to stderr) so the /logs
	// page can show a live log stream. Do this first, to catch startup logs too.
	server.StartLogCapture()

	// Self-update bootstrap: swap in a staged binary, or count a post-swap boot
	// attempt and roll back if the new build keeps dying. Must run before we open
	// the stores or bind a port — this may end with "exit and let the start script
	// relaunch me", and there is no point paying for either first.
	action, upState := selfupdate.Bootstrap()
	server.SetBootUpdateState(upState)
	if action == selfupdate.Restart {
		return selfupdate.ExitRestart
	}

	// surface which config file the binary reads (absolute, so `go run`'s relative
	// "config.json" — resolved against the CWD — is unambiguous).
	cfgPath := config.Path()
	if abs, e := filepath.Abs(cfgPath); e == nil {
		cfgPath = abs
	}
	if _, e := os.Stat(cfgPath); e == nil {
		log.Printf("[config] 配置文件: %s", cfgPath)
	} else {
		log.Printf("[config] 配置文件: %s (不存在 — 将仅尝试环境变量 ARTEX_PG_DSN)", cfgPath)
	}

	// Deployment is deliberately single-instance: Engine, scheduler, worker pools
	// and trigger watermarks live in this process. Take the PostgreSQL instance
	// lock before any startup mutation so a second replica beside the same
	// database refuses to start instead of duplicating planning/LLM work.
	sigCtx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	ctx, shutdown := shutdownContext(sigCtx)
	defer shutdown(agent.AbortShutdown)

	dsn, _, err := db.DSN()
	if err != nil {
		log.Printf("[instance] resolve database config: %v", err)
		return 1
	}
	var instanceLockLost atomic.Bool
	instanceLock, err := db.AcquireInstanceLock(ctx, dsn, func(lockErr error) {
		if instanceLockLost.CompareAndSwap(false, true) {
			log.Printf("[instance] lost singleton lock: %v; shutting down", lockErr)
			shutdown(agent.AbortShutdown)
		}
	})
	if err != nil {
		if errors.Is(err, db.ErrInstanceLocked) {
			log.Printf("[instance] refuse to start: %v (ARTEX deployment is single-instance; run one replica per database)", err)
		} else {
			log.Printf("[instance] acquire singleton lock: %v", err)
		}
		return 1
	}
	defer instanceLock.Close()
	log.Printf("[instance] singleton lock acquired (pid=%d); single-instance deployment enforced", os.Getpid())

	// 页面「恢复备份」暂存的数据必须在任何组件打开数据目录与数据库之前装好。
	skillDir := config.SkillDir()
	if abs, err := filepath.Abs(skillDir); err == nil {
		skillDir = abs
	}
	restoreResult, err := server.ApplyPendingRestore(*dataDir, skillDir)
	if err != nil {
		log.Printf("[backup] 恢复文件替换未完成，终止本次启动等待重试：%v", err)
		return 1
	}
	server.SetBootRestoreResult(restoreResult)

	// Credential-at-rest key: kept in the same dedicated key directory as the
	// JWT key, outside the browsable data directory and outside backup packages.
	keyDir := config.BaseDir()
	if v := strings.TrimSpace(os.Getenv("ARTEX_KEY_DIR")); v != "" {
		keyDir = v
	}
	secretKey, err := secretbox.LoadOrCreateKey(filepath.Join(keyDir, "secrets.key"))
	if err != nil {
		log.Fatalf("[secrets] load key: %v", err)
	}
	if err := secretbox.SetKey(secretKey); err != nil {
		log.Fatalf("[secrets] install key: %v", err)
	}

	mgr, err := server.NewManager(*dataDir, *proxy)
	if err != nil {
		log.Fatalf("open stores: %v", err)
	}
	defer mgr.Close()
	if pg := mgr.PG(); pg != nil {
		if err := pg.EncryptLegacySecrets(); err != nil {
			log.Fatalf("encrypt legacy secrets: %v", err)
		}
	}

	// Surviving this long means a freshly swapped-in build actually works, so drop
	// the upgrade marker and stop counting attempts. Until it fires, every boot
	// increments the count and a build that keeps dying gets rolled back.
	settle := time.AfterFunc(selfupdate.SettleDelay, selfupdate.Settle)
	defer settle.Stop()
	if selfupdate.SignedUpdates() {
		log.Printf("[update] 自更新签名校验已启用（Ed25519）")
	} else {
		log.Printf("[update] 自更新仅校验 SHA256SUMS（未固定更新公钥）")
	}

	log.Printf("[config] skill 目录: %s", skillDir)
	skillSync, syncErr := builtinskills.Sync(skillDir, filepath.Join(*dataDir, "builtin-skills.json"), version)
	if skillSync != nil {
		log.Printf("[skills] 内置技能同步: installed=%d updated=%d up_to_date=%d preserved=%d",
			len(skillSync.Installed), len(skillSync.Updated), len(skillSync.UpToDate), len(skillSync.Preserved))
		for _, warning := range skillSync.Warnings {
			log.Printf("[skills] %s", warning)
		}
	}
	if syncErr != nil {
		log.Printf("[skills] 内置技能同步未完成（保留现有文件继续启动）: %v", syncErr)
	}
	log.Printf("[config] 工具资源限制: %s", toolguard.FromEnv().Summary())
	srv := server.New(ctx, mgr, skillDir, *dataDir, config.BaseDir())
	defer srv.Close()
	httpSrv := &http.Server{
		Addr:              *addr,
		Handler:           srv.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
	}

	go func() {
		log.Printf("ARTEX %s backend listening on %s (data=%s, workers=%d)", version, *addr, *dataDir, mgr.Workers())
		if err := httpSrv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			log.Fatalf("serve: %v", err)
		}
	}()

	// Two ways out: a signal (normal stop → exit 0, the start script stops looping)
	// or a staged update / rollback (→ exit 75, the script relaunches us and the
	// bootstrap above installs the new build).
	code := 0
	select {
	case <-ctx.Done():
	case <-server.RestartRequested():
		code = selfupdate.ExitRestart
		shutdown(agent.AbortShutdown)
	}
	if code == 0 && instanceLockLost.Load() {
		code = 1
	}

	log.Println("shutting down...")
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = httpSrv.Shutdown(shutdownCtx)
	return code
}

// shutdownContext deliberately does not derive from signalCtx. If it did, the
// parent's plain context.Canceled could win the race before AbortShutdown was
// attached to the child, losing the diagnostic cause in every running Agent.
func shutdownContext(signalCtx context.Context) (context.Context, context.CancelCauseFunc) {
	ctx, shutdown := context.WithCancelCause(context.Background())
	go func() {
		select {
		case <-signalCtx.Done():
			shutdown(agent.AbortShutdown)
		case <-ctx.Done():
		}
	}()
	return ctx, shutdown
}
