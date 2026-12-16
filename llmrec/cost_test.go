package llmrec

import (
	"context"
	"math"
	"testing"

	"github.com/Autumn-27/norma/llm"
)

func TestUsageCost(t *testing.T) {
	// input=1000 incl. 400 cached, output=500; prices per 1M.
	usd, source := usageCost(llm.Usage{InputTokens: 1000, OutputTokens: 500, CacheReadTokens: 400}, 3, 15, 0.3)
	want := (600*3 + 400*0.3 + 500*15) / 1_000_000.0
	if source != "config" || math.Abs(usd-want) > 1e-12 {
		t.Fatalf("usd=%v source=%q want=%v", usd, source, want)
	}
	if usd, source := usageCost(llm.Usage{InputTokens: 1000}, 0, 0, 0); usd != 0 || source != "none" {
		t.Fatalf("unpriced: usd=%v source=%q", usd, source)
	}
	// No cached discount configured falls back to input price.
	usd, _ = usageCost(llm.Usage{InputTokens: 1000, CacheReadTokens: 400}, 2, 0, 0)
	if math.Abs(usd-0.002) > 1e-12 {
		t.Fatalf("cached fallback usd=%v", usd)
	}
}

func TestUsageAttributionContext(t *testing.T) {
	ctx := WithTaskID(context.Background(), "7")
	ctx = WithRunID(ctx, "run_x")
	ctx = WithIntentID(ctx, 42)
	ctx = WithAgentKey(ctx, "worker")
	ctx = WithEngine(ctx, "native")
	if TaskIDFrom(ctx) != "7" || RunIDFrom(ctx) != "run_x" || IntentIDFrom(ctx) != 42 || AgentKeyFrom(ctx) != "worker" || EngineFrom(ctx) != "native" {
		t.Fatalf("attribution context not preserved")
	}
}
