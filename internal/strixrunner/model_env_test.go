package strixrunner

import (
	"reflect"
	"testing"
)

func TestScanModeModelEnv(t *testing.T) {
	t.Setenv("STRIX_LLM_QUICK", "anthropic/qwen4-35b-abliterated")
	t.Setenv("STRIX_LLM_STANDARD", "anthropic/deepseek-v4.1-flash-abliterated-fast")
	t.Setenv("STRIX_LLM_DEEP", "anthropic/deepseek-v4.1-flash-abliterated")

	tests := map[string][]string{
		"quick":    {"STRIX_LLM=anthropic/qwen4-35b-abliterated"},
		"standard": {"STRIX_LLM=anthropic/deepseek-v4.1-flash-abliterated-fast"},
		"deep":     {"STRIX_LLM=anthropic/deepseek-v4.1-flash-abliterated"},
		"other":    nil,
	}
	for mode, want := range tests {
		if got := scanModeModelEnv(mode); !reflect.DeepEqual(got, want) {
			t.Fatalf("scanModeModelEnv(%q) = %v, want %v", mode, got, want)
		}
	}
}

func TestScanModeModelEnvFallsBackWhenUnset(t *testing.T) {
	t.Setenv("STRIX_LLM_QUICK", "")
	if got := scanModeModelEnv("quick"); got != nil {
		t.Fatalf("scanModeModelEnv(quick) = %v, want nil (fallback to STRIX_LLM)", got)
	}
}
