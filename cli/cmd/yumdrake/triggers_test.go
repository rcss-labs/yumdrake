package main

import (
	"strings"
	"testing"
)

func triggerFixture(state string) map[string]any {
	return map[string]any{
		"name": "new-backend", "on": "new-version", "group": "backends", "environment": "dev-01", "state": state,
		"off_reason": "", "pause_reason": "", "owner_name": "Noa", "fire_url": "", "poll_error": "",
		"last_firing": map[string]any{"outcome": "created", "reason": "", "detail": "version 1.4.2", "run_id": 14},
	}
}

func TestTriggersListShowsStateOwnerAndLastResult(t *testing.T) {
	h, api := apiHarness(t)
	off := triggerFixture("off")
	off["name"], off["owner_name"], off["last_firing"] = "from-pipeline", "", nil
	off["off_reason"] = "the trigger's definition changed\x1b[31m in the file"
	api.reply("GET /api/v1/jobs/{id}/triggers", 200, map[string]any{"triggers": []any{triggerFixture("active"), off}})
	code, stdout, stderr := h.run("triggers", "list", "roll-backends")
	if code != 0 {
		t.Fatalf("exit %d: %s", code, stderr)
	}
	contains(t, "table", stdout, "new-backend", "new-version", "dev-01", "active", "Noa", "created: run #14", "from-pipeline", "off (the trigger's definition changed")
	if strings.Contains(stdout, "\x1b") {
		t.Errorf("text the file's author wrote must not reach the terminal as control characters: %q", stdout)
	}
	if n := len(api.requests("GET /api/v1/jobs/roll-backends/triggers")); n != 1 {
		t.Errorf("requests = %d", n)
	}
}

func TestTriggersEnableAndDisableCallTheRoutesAndSayWhatHappened(t *testing.T) {
	h, api := apiHarness(t)
	hook := triggerFixture("active")
	hook["on"], hook["fire_url"] = "webhook", "https://yum.example/api/v1/triggers/9/fire"
	api.reply("POST /api/v1/jobs/{id}/triggers/{name}/enable", 200, hook)
	api.reply("POST /api/v1/jobs/{id}/triggers/{name}/disable", 200, triggerFixture("off"))

	code, stdout, stderr := h.run("triggers", "enable", "roll-backends", "new-backend")
	if code != 0 {
		t.Fatalf("exit %d: %s", code, stderr)
	}
	contains(t, "enable", stdout, "Switched on new-backend", "started as you", "POST https://yum.example/api/v1/triggers/9/fire")
	code, stdout, _ = h.run("triggers", "disable", "roll-backends", "new-backend")
	contains(t, "disable", stdout, "Switched off new-backend")
	if code != 0 || len(api.requests("POST /api/v1/jobs/roll-backends/triggers/new-backend/enable")) != 1 {
		t.Errorf("exit %d, enable calls %d", code, len(api.requests("POST /api/v1/jobs/roll-backends/triggers/new-backend/enable")))
	}
	if code, _, _ := h.run("triggers", "enable", "roll-backends"); code != 2 {
		t.Errorf("a missing trigger name is a usage error, exit %d", code)
	}
}
