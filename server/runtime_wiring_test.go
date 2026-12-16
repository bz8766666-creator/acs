package server

import "testing"

func TestValidateRuntimeName(t *testing.T) {
	if got, err := ValidateRuntimeName(""); err != nil || got != "native" {
		t.Fatalf("empty runtime = %q, err=%v", got, err)
	}
	if got, err := ValidateRuntimeName("NATIVE"); err != nil || got != "native" {
		t.Fatalf("native runtime = %q, err=%v", got, err)
	}
	if got, err := ValidateRuntimeName("claudecode"); err != nil || got != "claudecode" {
		t.Fatalf("claudecode should be storable (run fails explicitly): %q, err=%v", got, err)
	}
	if _, err := ValidateRuntimeName("bogus"); err == nil {
		t.Fatal("bogus runtime should be rejected")
	}
}

func TestGlobalPromptVarsIncludeRuntimeContext(t *testing.T) {
	seen := map[string]bool{}
	for _, v := range globalPromptVars {
		seen[v.Name] = true
	}
	for _, name := range []string{"TaskID", "TaskGoal", "TaskScope", "RunID"} {
		if !seen[name] {
			t.Fatalf("global prompt vars missing %s", name)
		}
	}
}
