package db

import "testing"

func TestScopeRulesAllowsHost(t *testing.T) {
	rules := ScopeRules{
		Domains:  []string{"example.com"},
		Hosts:    []string{"api.example.org"},
		CIDRs:    []string{"10.0.0.0/8"},
		HasScope: true,
	}
	cases := []struct {
		host string
		want bool
	}{
		{"example.com", true},
		{"www.example.com", true},
		{"EXAMPLE.COM.", true},
		{"api.example.org", true},
		{"x.api.example.org", false},
		{"evil.com", false},
		{"10.1.2.3", true},
		{"192.168.1.1", false},
		{"http://www.example.com:8080/path", true},
		{"", false},
	}
	for _, tc := range cases {
		if got := rules.AllowsHost(tc.host); got != tc.want {
			t.Errorf("AllowsHost(%q) = %v, want %v", tc.host, got, tc.want)
		}
	}
	if !(ScopeRules{HasScope: true}).HasScope {
		t.Fatal("HasScope lost")
	}
	if (ScopeRules{}).AllowsHost("example.com") {
		t.Fatal("empty rules must deny")
	}
}
