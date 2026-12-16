package db

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"embed"
	"encoding/hex"
	"fmt"
	"io/fs"
	"regexp"
	"sort"
	"strings"
	"time"
)

//go:embed migrations/*.sql
var migrationFS embed.FS

const createSchemaMigrationsSQL = `
CREATE TABLE IF NOT EXISTS schema_migrations (
    version    TEXT PRIMARY KEY,
    name       TEXT NOT NULL,
    checksum   TEXT NOT NULL,
    applied_at TIMESTAMPTZ NOT NULL DEFAULT now()
)`

var migrationNameRE = regexp.MustCompile(`^[0-9]{4}_[a-z0-9_]+$`)

type migrationFile struct {
	Version  string
	Name     string
	SQL      string
	Checksum string
}

// MigrationPlanEntry describes one migration for the read-only dry-run command.
type MigrationPlanEntry struct {
	Version       string `json:"version"`
	Name          string `json:"name"`
	Checksum      string `json:"checksum"`
	Applied       bool   `json:"applied"`
	ChecksumMatch bool   `json:"checksum_match"`
}

// loadMigrations reads the embedded migration files in lexical order. Versions
// are immutable: once applied, the checksum is persisted and any later change
// is rejected at startup.
func loadMigrations() ([]migrationFile, error) {
	entries, err := fs.ReadDir(migrationFS, "migrations")
	if err != nil {
		return nil, fmt.Errorf("read embedded migrations: %w", err)
	}
	var out []migrationFile
	seen := map[string]bool{}
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".sql") {
			continue
		}
		version := strings.TrimSuffix(entry.Name(), ".sql")
		if !migrationNameRE.MatchString(version) {
			return nil, fmt.Errorf("invalid migration filename %q (want NNNN_lower_snake.sql)", entry.Name())
		}
		if seen[version] {
			return nil, fmt.Errorf("duplicate migration version %s", version)
		}
		seen[version] = true
		raw, err := migrationFS.ReadFile("migrations/" + entry.Name())
		if err != nil {
			return nil, err
		}
		sum := sha256.Sum256(raw)
		out = append(out, migrationFile{
			Version:  version,
			Name:     entry.Name(),
			SQL:      string(raw),
			Checksum: hex.EncodeToString(sum[:]),
		})
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("no embedded database migrations found")
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Version < out[j].Version })
	return out, nil
}

// applyMigrations runs all pending embedded migrations on the supplied
// connection (which already holds the schema migration advisory lock).
func applyMigrations(ctx context.Context, conn *sql.Conn, migrations []migrationFile, sleep func(time.Duration)) error {
	if _, err := conn.ExecContext(ctx, createSchemaMigrationsSQL); err != nil {
		return fmt.Errorf("create schema_migrations: %w", err)
	}
	rows, err := conn.QueryContext(ctx, `SELECT version, checksum FROM schema_migrations`)
	if err != nil {
		return fmt.Errorf("read schema_migrations: %w", err)
	}
	applied := map[string]string{}
	for rows.Next() {
		var version, checksum string
		if err := rows.Scan(&version, &checksum); err != nil {
			rows.Close()
			return err
		}
		applied[version] = checksum
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	rows.Close()
	for _, m := range migrations {
		if checksum, ok := applied[m.Version]; ok {
			if checksum != m.Checksum {
				return fmt.Errorf("migration %s checksum mismatch: applied %s, current %s (applied migrations are immutable)", m.Version, checksum, m.Checksum)
			}
			continue
		}
		if err := applyOneMigrationWithRetry(ctx, conn, m, sleep); err != nil {
			return fmt.Errorf("migration %s (%s): %w", m.Version, m.Name, err)
		}
	}
	return nil
}

func applyOneMigrationWithRetry(ctx context.Context, conn *sql.Conn, m migrationFile, sleep func(time.Duration)) error {
	for attempt := 0; ; attempt++ {
		tx, err := conn.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		_, execErr := tx.ExecContext(ctx, m.SQL)
		if execErr == nil {
			_, execErr = tx.ExecContext(ctx,
				`INSERT INTO schema_migrations(version, name, checksum) VALUES ($1, $2, $3)`,
				m.Version, m.Name, m.Checksum)
		}
		if execErr == nil {
			if commitErr := tx.Commit(); commitErr != nil {
				if isPostgresDeadlock(commitErr) && attempt < len(schemaDeadlockRetryDelays) {
					sleep(schemaDeadlockRetryDelays[attempt])
					continue
				}
				return commitErr
			}
			return nil
		}
		_ = tx.Rollback()
		if isPostgresDeadlock(execErr) && attempt < len(schemaDeadlockRetryDelays) {
			sleep(schemaDeadlockRetryDelays[attempt])
			continue
		}
		return execErr
	}
}

// PlanMigrations reports which embedded migrations are applied, pending, or have
// a checksum mismatch. It performs no DDL/DML and is intended for the
// -migrate-dry-run CLI flag.
func PlanMigrations(ctx context.Context, dsn string) ([]MigrationPlanEntry, error) {
	migrations, err := loadMigrations()
	if err != nil {
		return nil, err
	}
	sqlDB, err := sql.Open("pgx", dsn)
	if err != nil {
		return nil, err
	}
	defer sqlDB.Close()
	if err := sqlDB.PingContext(ctx); err != nil {
		return nil, fmt.Errorf("ping postgres: %w", err)
	}
	var exists bool
	if err := sqlDB.QueryRowContext(ctx, `SELECT to_regclass('schema_migrations') IS NOT NULL`).Scan(&exists); err != nil {
		return nil, err
	}
	applied := map[string]string{}
	if exists {
		rows, err := sqlDB.QueryContext(ctx, `SELECT version, checksum FROM schema_migrations`)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var version, checksum string
			if err := rows.Scan(&version, &checksum); err != nil {
				rows.Close()
				return nil, err
			}
			applied[version] = checksum
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return nil, err
		}
		rows.Close()
	}
	out := make([]MigrationPlanEntry, 0, len(migrations))
	for _, m := range migrations {
		entry := MigrationPlanEntry{Version: m.Version, Name: m.Name, Checksum: m.Checksum}
		if checksum, ok := applied[m.Version]; ok {
			entry.Applied = true
			entry.ChecksumMatch = checksum == m.Checksum
		}
		out = append(out, entry)
	}
	return out, nil
}
