package main

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// assistantReady is what assistant.spec.ts needs: the people (all with the administrator's password, so the browser
// test's secret guard covers them), the seeded runs and the shared key to prove it never reaches the browser.
type assistantReady struct {
	AskerEmail      string `json:"asker_email"`
	BudgetEmail     string `json:"budget_email"`
	ReaderEmail     string `json:"reader_email"`
	FailedRunID     int64  `json:"failed_run_id"`
	ApprovalRunID   int64  `json:"approval_run_id"`
	SharedKey       string `json:"shared_key"`
	FailedLogHandle string `json:"-"`
}

const (
	assistantAskerEmail  = "asker@web-e2e.example.test"
	assistantBudgetEmail = "budget@web-e2e.example.test"
	assistantReaderEmail = "reader@web-e2e.example.test"
	failedLogMarker      = "target group reports unhealthy"
)

// assistantStack is the address and key of the assistant service, chosen before the orchestrator starts because the
// orchestrator is told both.
type assistantStack struct {
	addr, sharedKey string
}

func newAssistantStack() (*assistantStack, error) {
	addr, err := freeAddr()
	if err != nil {
		return nil, fmt.Errorf("find a free port: %w", err)
	}
	raw, err := randomHex(32)
	if err != nil {
		return nil, err
	}
	return &assistantStack{addr: addr, sharedKey: raw}, nil
}

// orchestratorEnv tells the orchestrator where the assistant is and lets it accept the fake provider.
func (a *assistantStack) orchestratorEnv() []string {
	return []string{
		"YUMDRAKE_ASSISTANT_URL=http://" + a.addr,
		"YUMDRAKE_ASSISTANT_SHARED_KEY=" + a.sharedKey,
		"YUMDRAKE_ASSISTANT_ALLOW_FAKE=true",
	}
}

type runView struct {
	ID    int64  `json:"id"`
	State string `json:"state"`
}

// seed creates the people and the two runs, writes the fake provider's scripts with the runs' ids filled in, starts
// the assistant and turns it on. The assistant starts last because its scripts name the runs, and it needs the
// schema the orchestrator's migration made.
func (a *assistantStack) seed(ctx context.Context, cleanup *cleaner, api *caller, orchestratorEnv []string, base string, jobID int64, password, binary, scriptsTemplate string) (*assistantReady, error) {
	out := &assistantReady{AskerEmail: assistantAskerEmail, BudgetEmail: assistantBudgetEmail, ReaderEmail: assistantReaderEmail, SharedKey: a.sharedKey}

	if err := seedAssistantPeople(api, password); err != nil {
		return nil, err
	}

	failed, err := startSeedRun(api, jobID, "hetzner-01", "1.0.0-fail")
	if err != nil {
		return nil, err
	}
	out.FailedRunID = failed
	approval, err := startSeedRun(api, jobID, "prod-01", "1.0.0")
	if err != nil {
		return nil, err
	}
	out.ApprovalRunID = approval
	// Resolving the versions takes a while here: the AWS address is one nothing listens on.
	if err := waitUntilWithin(ctx, "the seeded runs to fail and to wait for approval", 4*time.Minute, func() (bool, error) {
		var f, p runView
		if err := api.call(http.MethodGet, fmt.Sprintf("/api/v1/runs/%d", failed), nil, &f); err != nil {
			return false, err
		}
		if err := api.call(http.MethodGet, fmt.Sprintf("/api/v1/runs/%d", approval), nil, &p); err != nil {
			return false, err
		}
		// A failing roll after a copied configuration ends partially succeeded; the page offers Explain failure for both.
		return (f.State == "failed" || f.State == "partially_succeeded") && p.State == "waiting_approval", nil
	}); err != nil {
		return nil, err
	}
	var log struct {
		Lines []struct {
			LegID int64  `json:"leg_id"`
			Seq   int64  `json:"seq"`
			Text  string `json:"text"`
		} `json:"lines"`
	}
	if err := api.call(http.MethodGet, fmt.Sprintf("/api/v1/runs/%d/log?q=unhealthy", failed), nil, &log); err != nil {
		return nil, err
	}
	for _, line := range log.Lines {
		if strings.Contains(line.Text, failedLogMarker) {
			out.FailedLogHandle = fmt.Sprintf("log:%d:%d:%d", failed, line.LegID, line.Seq)
			break
		}
	}
	if out.FailedLogHandle == "" {
		return nil, fmt.Errorf("the failed run has no log line containing %q", failedLogMarker)
	}

	scriptsPath, err := writeAssistantScripts(cleanup, scriptsTemplate, out)
	if err != nil {
		return nil, err
	}
	if err := a.start(ctx, cleanup, orchestratorEnv, base, binary, scriptsPath); err != nil {
		return nil, err
	}
	if err := api.call(http.MethodPut, "/api/v1/admin/assistant", fakeAssistantSettings(), nil); err != nil {
		return nil, err
	}
	return out, nil
}

func startSeedRun(api *caller, jobID int64, environment, version string) (int64, error) {
	var run runView
	body := map[string]any{
		"environment": environment,
		"selection":   map[string]any{"backends": map[string]any{"version": version, "services": map[string]string{"backend-api": ""}}},
		"start":       true,
	}
	if err := api.call(http.MethodPost, fmt.Sprintf("/api/v1/jobs/%d/runs", jobID), body, &run); err != nil {
		return 0, err
	}
	return run.ID, nil
}

// seedAssistantPeople adds three people besides the administrator: two who may use the assistant in dev and prod (one
// asks, one has the budget test to himself) and one who may only read logs. All share the administrator's password.
func seedAssistantPeople(api *caller, password string) error {
	groups := []struct {
		name   string
		grants [][2]string
		emails []string
		names  []string
	}{
		{"Assistant users", [][2]string{{"use_assistant", "dev"}, {"use_assistant", "prod"}, {"view_logs", "dev"}, {"view_logs", "prod"}, {"run", "dev"}, {"approve", "prod"}},
			[]string{assistantAskerEmail, assistantBudgetEmail}, []string{"Asa Asker", "Bea Budget"}},
		{"Log readers", [][2]string{{"view_logs", "dev"}},
			[]string{assistantReaderEmail}, []string{"Rae Reader"}},
	}
	for _, g := range groups {
		var group struct {
			ID int64 `json:"id"`
		}
		if err := api.call(http.MethodPost, "/api/v1/admin/groups", map[string]any{"name": g.name}, &group); err != nil {
			return err
		}
		for _, grant := range g.grants {
			if err := api.call(http.MethodPost, "/api/v1/admin/grants", map[string]any{"group_id": group.ID, "action": grant[0], "label": grant[1]}, nil); err != nil {
				return err
			}
		}
		for i, email := range g.emails {
			var user struct {
				ID int64 `json:"id"`
			}
			if err := api.call(http.MethodPost, "/api/v1/admin/users", map[string]any{"email": email, "name": g.names[i], "source": "local", "password": password}, &user); err != nil {
				return err
			}
			if err := api.call(http.MethodPatch, fmt.Sprintf("/api/v1/admin/users/%d", user.ID), map[string]any{"group_ids": []int64{group.ID}}, nil); err != nil {
				return err
			}
		}
	}
	return nil
}

// fakeAssistantSettings turns the assistant on with the fake provider, the suggest level (cards) and a policy that
// lets any label's data go to it.
func fakeAssistantSettings() map[string]any {
	return map[string]any{
		"enabled":   true,
		"level":     "suggest",
		"provider":  "fake",
		"providers": map[string]any{"bedrock": map[string]string{"region": "eu-west-1"}, "anthropic": map[string]string{"key_secret": ""}, "openai": map[string]string{"key_secret": ""}, "gemini": map[string]string{"key_secret": ""}},
		"models":    map[string]string{"fast": "fake-fast", "deep": "fake-deep"},
		"prices":    map[string]any{"fast": map[string]float64{"in": 0, "out": 0}, "deep": map[string]float64{"in": 0, "out": 0}},
		"policy":    map[string]any{"default": map[string]any{"send": "any", "redact": false}, "labels": map[string]any{}},
		"budget":    map[string]any{"monthly_usd": 0, "daily_units": 400000, "turn_units": 60000},
	}
}

// writeAssistantScripts fills the template's placeholders: "__FAILED_RUN_ID__" and "__APPROVAL_RUN_ID__" (quotes
// included) become numbers, and __FAILED_LOG_HANDLE__ becomes the handle of the line the failed run's answer cites.
func writeAssistantScripts(cleanup *cleaner, template string, ready *assistantReady) (string, error) {
	raw, err := os.ReadFile(template) //nolint:gosec // an operator-given flag
	if err != nil {
		return "", fmt.Errorf("read the assistant scripts: %w", err)
	}
	text := strings.NewReplacer(
		`"__FAILED_RUN_ID__"`, fmt.Sprint(ready.FailedRunID),
		`"__APPROVAL_RUN_ID__"`, fmt.Sprint(ready.ApprovalRunID),
		"__FAILED_LOG_HANDLE__", ready.FailedLogHandle,
	).Replace(string(raw))
	dir, err := os.MkdirTemp("", "webstack-assistant-")
	if err != nil {
		return "", fmt.Errorf("make the scripts directory: %w", err)
	}
	cleanup.add(func() { _ = os.RemoveAll(dir) })
	path := filepath.Join(dir, "scripts.json")
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil { //nolint:gosec // inside the directory made above
		return "", fmt.Errorf("write the assistant scripts: %w", err)
	}
	return path, nil
}

// start migrates the assistant's schema, then runs the service and waits for it.
func (a *assistantStack) start(ctx context.Context, cleanup *cleaner, orchestratorEnv []string, base, binary, scriptsPath string) error {
	databaseURL := ""
	for _, entry := range orchestratorEnv {
		if value, ok := strings.CutPrefix(entry, "YUMDRAKE_DATABASE_URL="); ok {
			databaseURL = value
		}
	}
	env := append(withoutYumdrakeVariables(os.Environ()),
		"YUMDRAKE_ASSISTANT_HTTP_ADDR="+a.addr,
		// The test database user owns the schema; the production role is a separate login the Compose stack makes.
		"YUMDRAKE_ASSISTANT_DATABASE_URL="+databaseURL,
		"YUMDRAKE_ORCHESTRATOR_URL="+base,
		"YUMDRAKE_ASSISTANT_SHARED_KEY="+a.sharedKey,
		"YUMDRAKE_ASSISTANT_ALLOW_FAKE=true",
		"YUMDRAKE_ASSISTANT_FAKE_SCRIPTS="+scriptsPath,
		"YUMDRAKE_LOG_LEVEL=warn",
		// The fake provider needs no AWS; keep the SDK from looking for credentials on the network.
		"AWS_REGION=eu-west-1", "AWS_ACCESS_KEY_ID=web-e2e", "AWS_SECRET_ACCESS_KEY=web-e2e", "AWS_EC2_METADATA_DISABLED=true",
		"YUMDRAKE_AWS_ENDPOINT_URL=http://127.0.0.1:9",
	)
	migrate := exec.CommandContext(ctx, binary, "migrate") //nolint:gosec // an operator-given flag
	migrate.Env = env
	migrate.Stdout, migrate.Stderr = os.Stderr, os.Stderr
	if err := migrate.Run(); err != nil {
		return fmt.Errorf("assistant migrate: %w", err)
	}
	svc := exec.Command(binary, "serve") //nolint:gosec // an operator-given flag
	svc.Env = env
	svc.Stdout, svc.Stderr = os.Stderr, os.Stderr
	if err := svc.Start(); err != nil {
		return fmt.Errorf("start %s: %w", binary, err)
	}
	exited := make(chan error, 1)
	go func() { exited <- svc.Wait() }()
	cleanup.add(func() { stopChild("assistant", svc, exited) })
	return waitReady(ctx, "the assistant", "http://"+a.addr+"/healthz", exited)
}
