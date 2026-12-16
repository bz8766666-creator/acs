package agent

import (
	"context"
	"strings"
	"testing"

	"github.com/Autumn-27/artex/db"
)

func TestFormatTaskScope(t *testing.T) {
	cid := int64(3)
	got := FormatTaskScope([]db.TaskScope{
		{Kind: "root_domain", Domain: "example.com"},
		{Kind: "company", CompanyID: &cid, CompanyName: "Acme"},
		{Kind: "cidr", Net: "10.0.0.0/8"},
		{Kind: "icp", Value: "京ICP备1号"},
	})
	for _, want := range []string{"root_domain:example.com", "company:Acme", "cidr:10.0.0.0/8", "icp:京ICP备1号"} {
		if !strings.Contains(got, want) {
			t.Fatalf("FormatTaskScope = %q, missing %q", got, want)
		}
	}
}

func TestEnsureTaskPromptContext(t *testing.T) {
	ctx := EnsureTaskPromptContext(context.Background(), 7, "goal", nil)
	tc := TaskPromptContextFrom(ctx)
	if tc.TaskID != "7" || tc.TaskGoal != "goal" || tc.RunID == "" {
		t.Fatalf("bad task context: %+v", tc)
	}
	// An explicitly attached context (e.g. a trigger) must not lose its values.
	ctx2 := WithTaskPromptContext(context.Background(), TaskPromptContext{TaskID: "9", TaskGoal: "g2", TaskScope: "domain:x.test", RunID: "run_fixed"})
	ctx2 = EnsureTaskPromptContext(ctx2, 7, "goal", nil)
	tc2 := TaskPromptContextFrom(ctx2)
	if tc2.TaskID != "9" || tc2.TaskGoal != "g2" || tc2.TaskScope != "domain:x.test" || tc2.RunID != "run_fixed" {
		t.Fatalf("existing task context was overwritten: %+v", tc2)
	}
}
