package db

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
)

// The Engine, scheduler, worker pools and trigger watermarks are process-local
// (see docs/ARCHITECTURE.md "单实例"). A PostgreSQL session lock makes that
// deployment boundary explicit: a second ARTEX process against the same
// database refuses to start instead of silently duplicating planner rounds,
// trigger fires and LLM spend. This is a single-instance guard, not HA leader
// election.
const (
	instanceLockKey       int64 = 7337741012
	instanceLockHeartbeat       = 5 * time.Second
)

// ErrInstanceLocked means another ARTEX process already owns the instance lock
// for this database.
var ErrInstanceLocked = errors.New("another ARTEX instance is already running")

// InstanceLock is a held session-level PostgreSQL advisory lock. The dedicated
// connection is kept open for the lifetime of the process; Close releases it.
type InstanceLock struct {
	conn   *pgx.Conn
	key    int64
	cancel context.CancelFunc
	done   chan struct{}
	once   sync.Once
}

// AcquireInstanceLock connects to PostgreSQL, takes the singleton advisory lock,
// and starts a watchdog. onLost is invoked if the lock connection fails (for
// example because PostgreSQL restarted); the caller should then shut the process
// down so it cannot keep running beside a new instance that acquired the lock.
//
// onLost must not call Close on the returned lock synchronously.
func AcquireInstanceLock(ctx context.Context, dsn string, onLost func(error)) (*InstanceLock, error) {
	if onLost == nil {
		return nil, errors.New("instance lock requires an onLost callback")
	}
	cfg, err := pgx.ParseConfig(dsn)
	if err != nil {
		return nil, fmt.Errorf("parse postgres dsn: %w", err)
	}
	conn, err := pgx.ConnectConfig(ctx, cfg)
	if err != nil {
		return nil, fmt.Errorf("connect for instance lock: %w", err)
	}
	var got bool
	if err := conn.QueryRow(ctx, `SELECT pg_try_advisory_lock($1)`, instanceLockKey).Scan(&got); err != nil {
		_ = conn.Close(context.Background())
		return nil, fmt.Errorf("acquire instance lock: %w", err)
	}
	if !got {
		_ = conn.Close(context.Background())
		return nil, ErrInstanceLocked
	}
	watchdogCtx, cancel := context.WithCancel(context.Background())
	lock := &InstanceLock{conn: conn, key: instanceLockKey, cancel: cancel, done: make(chan struct{})}
	go lock.watch(watchdogCtx, onLost)
	return lock, nil
}

func (l *InstanceLock) watch(ctx context.Context, onLost func(error)) {
	defer close(l.done)
	ticker := time.NewTicker(instanceLockHeartbeat)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			pingCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
			err := l.conn.Ping(pingCtx)
			cancel()
			if err == nil {
				continue
			}
			// A canceled watchdog context means Close is running; that is not
			// lock loss and must not trigger the shutdown callback.
			if ctx.Err() != nil {
				return
			}
			onLost(fmt.Errorf("instance lock connection lost: %w", err))
			return
		}
	}
}

// Close releases the advisory lock and closes the dedicated connection. It is
// safe to call more than once.
func (l *InstanceLock) Close() error {
	if l == nil {
		return nil
	}
	var closeErr error
	l.once.Do(func() {
		l.cancel()
		<-l.done
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if _, err := l.conn.Exec(ctx, `SELECT pg_advisory_unlock($1)`, l.key); err != nil {
			closeErr = fmt.Errorf("release instance lock: %w", err)
		}
		if err := l.conn.Close(ctx); err != nil && closeErr == nil {
			closeErr = fmt.Errorf("close instance lock connection: %w", err)
		}
	})
	return closeErr
}
