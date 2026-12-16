-- T6.1: align persisted defaults with the documented runtime defaults.
-- The runtime already clamped planner heartbeats to MinPlanHeartbeatSeconds
-- (600s); persist that same floor so old rows and hand-seeded data no longer
-- disagree with tasks created through the API.
ALTER TABLE tasks ALTER COLUMN plan_heartbeat_seconds SET DEFAULT 600;
UPDATE tasks SET plan_heartbeat_seconds = 600 WHERE plan_heartbeat_seconds < 600;

-- agent run_seconds has been 1200 since the baseline migration; keep the column
-- default explicit while db/config.go and the server fallback use the same value.
ALTER TABLE agents ALTER COLUMN run_seconds SET DEFAULT 1200;
