package server

import (
	"context"
	"log"
	"strconv"
	"time"

	"github.com/Autumn-27/artex/intercept"
)

// checkTargetScope is the authoritative task-scope check used by agent guards.
func (s *Server) checkTargetScope(ctx context.Context, taskID int64, host string) (bool, string) {
	if s == nil || s.m == nil || s.m.pg == nil {
		return false, "授权范围服务不可用，已拒绝目标访问"
	}
	allowed, reason, err := s.m.pg.TaskScopeAllowsHost(ctx, taskID, host)
	if err != nil {
		log.Printf("[scope] task=%d host=%q check failed: %v", taskID, host, err)
		return false, "任务授权范围校验失败，已拒绝目标访问"
	}
	return allowed, reason
}

// taskScopeEgress is the callback installed on the recording proxy/gateway.
func (s *Server) taskScopeEgress(taskIDText, rawHost, _ string) (string, string) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	taskID, err := strconv.ParseInt(taskIDText, 10, 64)
	if err != nil || taskID <= 0 {
		return "任务授权范围标识无效，已拒绝目标访问", "task_scope"
	}
	allowed, reason := s.checkTargetScope(ctx, taskID, rawHost)
	if !allowed {
		if reason == "" {
			reason = "目标不在当前任务的授权测试范围（task_scope）内"
		}
		return reason, "task_scope"
	}
	return "", ""
}

// targetScopeCheckerForTask returns the guard callback used by task-bound agents.
// The task ID always comes from intercept.WithTaskContext in the run context.
func (s *Server) targetScopeCheckerForTask() func(context.Context, int64, string) (bool, string) {
	return s.checkTargetScope
}

var _ = intercept.TaskIDFromContext
