package agent

import (
	"context"
	"crypto/rand"
	"fmt"
	"strconv"
	"strings"

	"github.com/Autumn-27/artex/db"
)

// TaskPromptContext is the runtime context exposed to prompts as
// {{.TaskID}}, {{.TaskGoal}}, {{.TaskScope}}, and {{.RunID}}.
type TaskPromptContext struct {
	TaskID    string
	TaskGoal  string
	TaskScope string
	RunID     string
}

type taskPromptContextKey struct{}

func WithTaskPromptContext(ctx context.Context, tc TaskPromptContext) context.Context {
	return context.WithValue(ctx, taskPromptContextKey{}, tc)
}

func TaskPromptContextFrom(ctx context.Context) TaskPromptContext {
	tc, _ := ctx.Value(taskPromptContextKey{}).(TaskPromptContext)
	return tc
}

// NewRunID creates a unique id for one runtime run. It is intentionally not a
// secret; the run token contract (T1.6) binds a separate short-lived token.
func NewRunID() string { return "run_" + rand.Text() }

// EnsureTaskPromptContext fills missing runtime prompt variables from the task
// being executed, preserving values already attached by the caller (for example
// a trigger's task context). Scopes are authoritative task_scope rows.
func EnsureTaskPromptContext(ctx context.Context, taskID int64, goal string, scopes []db.TaskScope) context.Context {
	tc := TaskPromptContextFrom(ctx)
	if tc.TaskID == "" && taskID > 0 {
		tc.TaskID = strconv.FormatInt(taskID, 10)
	}
	if tc.TaskGoal == "" && goal != "" {
		tc.TaskGoal = goal
	}
	if tc.TaskScope == "" && len(scopes) > 0 {
		tc.TaskScope = FormatTaskScope(scopes)
	}
	if tc.RunID == "" {
		tc.RunID = NewRunID()
	}
	return WithTaskPromptContext(ctx, tc)
}

// FormatTaskScope renders task_scope rows for prompt/runtime context without
// exposing anything beyond the operator-registered authorization scope.
func FormatTaskScope(scopes []db.TaskScope) string {
	parts := make([]string, 0, len(scopes))
	for _, s := range scopes {
		var value string
		switch s.Kind {
		case "company":
			value = s.CompanyName
			if value == "" && s.CompanyID != nil {
				value = "#" + strconv.FormatInt(*s.CompanyID, 10)
			}
		case "root_domain", "subdomain":
			value = s.Domain
		case "ip", "cidr":
			value = s.Net
		case "icp", "keyword":
			value = s.Value
		default:
			value = s.Value
			if value == "" {
				value = s.Domain
			}
			if value == "" {
				value = s.Net
			}
		}
		if strings.TrimSpace(value) != "" {
			parts = append(parts, s.Kind+":"+value)
		}
	}
	return strings.Join(parts, ", ")
}

var _ = fmt.Sprintf
