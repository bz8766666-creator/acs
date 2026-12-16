package db

import (
	"context"
	"errors"
	"testing"
)

func TestInstanceLockSingleOwner(t *testing.T) {
	dsn := testDSN(t)
	ctx := context.Background()
	lock1, err := AcquireInstanceLock(ctx, dsn, func(error) {})
	if err != nil {
		t.Skipf("postgres unavailable (%v) — skipping", err)
	}
	t.Cleanup(func() { _ = lock1.Close() })
	if _, err := AcquireInstanceLock(ctx, dsn, func(error) {}); !errors.Is(err, ErrInstanceLocked) {
		t.Fatalf("second instance lock = %v, want ErrInstanceLocked", err)
	}
	if err := lock1.Close(); err != nil {
		t.Fatal(err)
	}
	lock2, err := AcquireInstanceLock(ctx, dsn, func(error) {})
	if err != nil {
		t.Fatalf("re-acquire after release: %v", err)
	}
	if err := lock2.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestInfrastructureAdvisoryLockKeysAreUnique(t *testing.T) {
	keys := []struct {
		name string
		key  int64
	}{
		{"schema migration", schemaMigrationLockKey},
		{"cross-package test suite", 7337741002},
		{"company scope", companyScopeMutationLock},
		{"finding evidence", findingEvidenceLockKey},
		{"credentials", 7337741006},
		{"instance singleton", instanceLockKey},
		{"cairn import", cairnImportLockKey},
	}
	seen := map[int64]string{}
	for _, k := range keys {
		if prev, ok := seen[k.key]; ok {
			t.Errorf("advisory lock key %d is shared by %q and %q", k.key, prev, k.name)
		}
		seen[k.key] = k.name
	}
}
