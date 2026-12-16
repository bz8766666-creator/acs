package traffic

import "testing"

func TestTrafficTaskScopeCheckerBlocks(t *testing.T) {
	tr := &Traffic{}
	tr.SetTaskScopeChecker(func(taskID, rawHost, scheme string) (string, string) {
		if taskID == "7" && rawHost == "example.com" {
			return "", ""
		}
		return "目标不在授权范围内", "task_scope"
	})
	src := SourceIdentity{Scope: "task", OwnerID: "7"}
	if m := tr.checkOutboundForSource("example.com", "https", src); m != nil {
		t.Fatalf("in-scope host blocked: %+v", m)
	}
	if m := tr.checkOutboundForSource("evil.example", "https", src); m == nil || m.RuleKind != "task_scope" {
		t.Fatalf("out-of-scope host not blocked: %+v", m)
	}
}

func TestGatewayTaskScopeEnforcement(t *testing.T) {
	rs := NewRemotePolicyState("", nil, nil, nil)
	rs.Apply(GatewayPolicySnapshot{
		TaskScopeEnforce: true,
		TaskScopes: map[string]TaskScopeRule{
			"7": {Domains: []string{"example.com"}, CIDRs: []string{"10.0.0.0/8"}},
		},
	})
	src := SourceIdentity{Scope: "task", OwnerID: "7"}
	if d := rs.CheckOutbound("www.example.com", "https", src); d != nil {
		t.Fatalf("in-scope gateway host blocked: %+v", d)
	}
	if d := rs.CheckOutbound("evil.com", "https", src); d == nil || d.RuleKind != "task_scope" {
		t.Fatalf("out-of-scope gateway host not blocked: %+v", d)
	}
	if d := rs.CheckOutbound("10.1.2.3", "https", src); d != nil {
		t.Fatalf("in-scope gateway CIDR blocked: %+v", d)
	}
}
