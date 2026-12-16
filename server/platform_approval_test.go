package server

import (
	"fmt"
	"regexp"
	"testing"
	"time"

	"github.com/Autumn-27/artex/db"
	"github.com/Autumn-27/artex/intercept"
)

func TestPlatformApprovalRuleCoversPlatformTools(t *testing.T) {
	re := regexp.MustCompile(platformToolApprovalRulePattern)
	for _, name := range platformToolKeys {
		if !re.MatchString(name) {
			t.Errorf("approval rule does not cover platform tool %q", name)
		}
	}
	for _, name := range []string{"Bash", "spawn_task", "update_finding_report", "create_task_schedule", "read_task_file"} {
		if re.MatchString(name) {
			t.Errorf("approval rule unexpectedly covers non-platform tool %q", name)
		}
	}
}

func TestSeedPlatformToolApproval(t *testing.T) {
	dsn, _, err := db.DSN()
	if err != nil {
		t.Skipf("no database config (%v) — skipping", err)
	}
	pg, err := db.Open(dsn)
	if err != nil {
		t.Skipf("postgres unavailable (%v) — skipping", err)
	}
	t.Cleanup(func() { _ = pg.Close() })

	const flag = "test_intercept_platform_tools_v1"
	ruleName := fmt.Sprintf("[test] platform approval %v", time.Now().UnixNano())
	oldTools, hadTools, err := pg.GetSetting("intercept_enabled_tools")
	if err != nil {
		t.Fatal(err)
	}
	oldFlag, hadFlag, err := pg.GetSetting(flag)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = pg.Exec(`DELETE FROM intercept_rules WHERE name=$1`, ruleName)
		_, _ = pg.Exec(`DELETE FROM settings WHERE key=$1`, flag)
		if hadFlag {
			_ = pg.SetSetting(flag, oldFlag)
		}
		if hadTools {
			_ = pg.SetSetting("intercept_enabled_tools", oldTools)
		} else {
			_, _ = pg.Exec(`DELETE FROM settings WHERE key=$1`, "intercept_enabled_tools")
		}
	})
	// A previous interrupted run may have left a test rule with a different
	// timestamp. It would otherwise outrank the rule created below.
	if _, err := pg.Exec(`DELETE FROM intercept_rules WHERE name LIKE '[test] platform approval %'`); err != nil {
		t.Fatal(err)
	}
	if _, err := pg.Exec(`DELETE FROM intercept_rules WHERE name=$1`, ruleName); err != nil {
		t.Fatal(err)
	}
	if _, err := pg.Exec(`DELETE FROM settings WHERE key=$1`, flag); err != nil {
		t.Fatal(err)
	}
	// Start with a known list so the test covers merging, not replacing, the
	// operator's configured intercept tools.
	if err := pg.SetSetting("intercept_enabled_tools", `["Bash"]`); err != nil {
		t.Fatal(err)
	}

	ic := intercept.New(pg)
	s := &Server{m: &Manager{pg: pg, interceptor: ic}}
	s.seedPlatformToolApprovalOnce(ruleName, flag)
	if _, err := pg.Exec(`UPDATE intercept_rules SET priority=200 WHERE name=$1`, ruleName); err != nil {
		t.Fatal(err)
	}
	ic.Invalidate()

	gotFlag, ok, err := pg.GetSetting(flag)
	if err != nil || !ok || gotFlag != "done" {
		t.Fatalf("seed flag = %q ok=%v err=%v", gotFlag, ok, err)
	}
	enabled, err := ic.GetEnabledTools()
	if err != nil {
		t.Fatal(err)
	}
	enabledSet := map[string]bool{}
	for _, name := range enabled {
		enabledSet[name] = true
	}
	if !enabledSet["Bash"] {
		t.Fatal("seed dropped existing enabled tool Bash")
	}
	for _, name := range platformToolKeys {
		if !enabledSet[name] {
			t.Errorf("seed did not enable platform tool %q", name)
		}
	}
	rules, err := pg.ListInterceptRules()
	if err != nil {
		t.Fatal(err)
	}
	var found *db.InterceptRule
	for i := range rules {
		if rules[i].Name == ruleName {
			found = &rules[i]
			break
		}
	}
	if found == nil {
		t.Fatal("approval rule was not seeded")
	}
	if found.Action != "ask" || found.MatchTarget != "tool_name" || found.Pattern != platformToolApprovalRulePattern ||
		!found.Enabled || !found.TimeoutEnabled || found.TimeoutSeconds != platformToolApprovalTimeoutSeconds || found.TimeoutAction != "deny" {
		t.Fatalf("approval rule = %+v", *found)
	}
	if !ic.IsToolEnabled("create_custom_tool") {
		t.Fatal("create_custom_tool not routed through intercept")
	}
	dec, matched := ic.Match("create_custom_tool", []byte(`{}`))
	if !matched || dec.Action != "ask" || dec.RuleName != ruleName || dec.TimeoutAction != "deny" {
		t.Fatalf("create_custom_tool match = %+v matched=%v", dec, matched)
	}
	// A second run must be a no-op (one-time flag).
	s.seedPlatformToolApprovalOnce(ruleName, flag)
	rules, err = pg.ListInterceptRules()
	if err != nil {
		t.Fatal(err)
	}
	count := 0
	for _, r := range rules {
		if r.Name == ruleName {
			count++
		}
	}
	if count != 1 {
		t.Fatalf("approval rule duplicated: count=%d", count)
	}
}
