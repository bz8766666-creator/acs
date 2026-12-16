package agent

import (
	"context"
	"iter"

	"github.com/Autumn-27/norma/llm"
)

// BudgetCheck is the optional global budget gate for conversational providers
// (ChatAgent/trigger paths that do not go through the task LLM runtime). The
// server wires it to pause a task and return a hard budget error.
var BudgetCheck func(ctx context.Context) error

type budgetGuardProvider struct {
	inner llm.Provider
	check func(context.Context) error
}

func withBudgetGuard(prov llm.Provider) llm.Provider {
	if prov == nil || BudgetCheck == nil {
		return prov
	}
	return &budgetGuardProvider{inner: prov, check: BudgetCheck}
}

func (p *budgetGuardProvider) Stream(ctx context.Context, req llm.CompletionRequest) iter.Seq2[llm.StreamEvent, error] {
	return func(yield func(llm.StreamEvent, error) bool) {
		if err := p.check(ctx); err != nil {
			yield(llm.StreamEvent{}, err)
			return
		}
		for ev, err := range p.inner.Stream(ctx, req) {
			if err != nil {
				yield(ev, err)
				return
			}
			if !yield(ev, nil) {
				return
			}
		}
		// The post-call check may pause the task; the next provider call stops.
		_ = p.check(ctx)
	}
}

func (p *budgetGuardProvider) Complete(ctx context.Context, req llm.CompletionRequest) (llm.Message, string, llm.Usage, error) {
	if err := p.check(ctx); err != nil {
		return llm.Message{}, "", llm.Usage{}, err
	}
	msg, stop, usage, err := p.inner.Complete(ctx, req)
	if err == nil {
		_ = p.check(ctx)
	}
	return msg, stop, usage, err
}
