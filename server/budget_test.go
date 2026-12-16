package server

import (
	"testing"

	"github.com/Autumn-27/norma/llm"
)

func TestBudgetErrorIsNotRetryableOrRoutingFailure(t *testing.T) {
	err := &budgetExceededError{Scope: "task", Reason: "budget exceeded", Used: 1, Limit: 1}
	if isRetryableStreamError(err) {
		t.Fatal("budget error must not be retried at the provider layer")
	}
	if !isBudgetExceededError(err) {
		t.Fatal("budget error not recognized")
	}
	if isQuotaExhaustedError(err) {
		t.Fatal("budget error must not be classified as provider quota")
	}
	_ = llm.Usage{}
}
