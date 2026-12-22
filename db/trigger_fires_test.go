package db

import (
	"testing"
)

func TestTriggerFireOutboxIsIdempotent(t *testing.T) {
	d, err := Open(testDSN(t))
	if err != nil {
		t.Skipf("postgres unavailable (%v)", err)
	}
	defer d.Close()
	ctx := t.Context()
	dedupe := "test-trigger-fire-" + t.Name()
	before, err := d.Query(`SELECT count(*) FROM trigger_fires WHERE dedupe_key=$1`, dedupe)
	if err != nil {
		t.Fatal(err)
	}
	var prior int
	if before.Next() {
		_ = before.Scan(&prior)
	}
	before.Close()
	if prior != 0 {
		t.Fatalf("test dedupe key already exists: %q (%d rows)", dedupe, prior)
	}

	f := &TriggerFire{TriggerID: 900001, AgentKey: "worker", Title: "test fire",
		Message: "hello", TaskID: 0, TaskDesc: "", TaskGoal: "", DedupeKey: dedupe}
	if err := d.InsertTriggerFire(ctx, f); err != nil {
		t.Fatal(err)
	}
	if err := d.InsertTriggerFire(ctx, f); err != nil {
		t.Fatalf("duplicate insert must be a no-op: %v", err)
	}
	claims, err := d.ClaimTriggerFires(ctx, 1000)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, c := range claims {
		if c.DedupeKey != dedupe {
			continue
		}
		found = true
		if c.Attempts != 1 || c.Status != "launching" {
			t.Fatalf("claim = attempts %d status %q", c.Attempts, c.Status)
		}
		c1, created, err := d.CreateConversationForTriggerFire("worker", "test fire", c.ID)
		if err != nil || !created || c1 == nil {
			t.Fatalf("first conversation create: conv=%v created=%v err=%v", c1, created, err)
		}
		if _, again, err := d.CreateConversationForTriggerFire("worker", "test fire", c.ID); err != nil || again {
			t.Fatalf("second conversation create must be idempotent: created=%v err=%v", again, err)
		}
		if err := d.SetTriggerFireStatus(ctx, c.ID, "done", ""); err != nil {
			t.Fatal(err)
		}
		_, _ = d.Exec(`DELETE FROM conversations WHERE id=$1`, c1.ID)
	}
	if !found {
		t.Fatalf("durable fire %q was not claimed", dedupe)
	}
	if _, err := d.Exec(`DELETE FROM trigger_fires WHERE dedupe_key=$1`, dedupe); err != nil {
		t.Fatal(err)
	}
}
