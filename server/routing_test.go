package server

import (
	"testing"

	"github.com/Autumn-27/artex/db"
)

func TestRoutingCriticalPrecedence(t *testing.T) {
	policy := &db.LLMRoutingPolicy{CriticalPriority: 9, CriticalFailures: 3}
	if ok, _ := routingCritical(policy, &db.Node{Priority: 5}, nil); ok {
		t.Fatal("ordinary intent marked critical")
	}
	if ok, reason := routingCritical(policy, &db.Node{Priority: 9}, nil); !ok || reason != "operator_priority" {
		t.Fatalf("operator priority: ok=%v reason=%q", ok, reason)
	}
	if ok, reason := routingCritical(policy, &db.Node{Priority: 5, Payload: []byte(`{"critical":true}`)}, nil); !ok || reason != "operator_explicit" {
		t.Fatalf("operator explicit: ok=%v reason=%q", ok, reason)
	}
	if ok, reason := routingCritical(policy, &db.Node{Priority: 5, Payload: []byte(`{"blocked_dependency":true}`)}, nil); !ok || reason != "blocked_dependency" {
		t.Fatalf("blocked dependency: ok=%v reason=%q", ok, reason)
	}
	if ok, reason := routingCritical(policy, &db.Node{Priority: 1}, &db.LLMRoutingState{ConsecutiveFailures: 3}); !ok || reason != "repeated_failure" {
		t.Fatalf("repeated failure: ok=%v reason=%q", ok, reason)
	}
}
