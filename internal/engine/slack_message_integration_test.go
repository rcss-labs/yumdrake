//go:build integration

package engine

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/rcss-labs/yumdrake/internal/manifest"
	"github.com/rcss-labs/yumdrake/internal/spec"
	"github.com/rcss-labs/yumdrake/internal/store"
)

const messageChannel = "#support"

// messageSteps is a slack-message step and a restart that needs it.
func messageSteps(text string) []spec.Step {
	return []spec.Step{
		{Name: "tell", Use: "slack-message", Group: "g", Channel: messageChannel, Text: text},
		{Name: "restart", Use: "ecs-restart", Group: "g", Needs: []spec.Need{{Step: "tell", Scope: "service"}}},
	}
}

// connectSlack stores a Slack token the way the Admin page does (the value is
// only checked for being there).
func (h *harness) connectSlack() {
	h.t.Helper()
	if _, err := h.pool.Exec(context.Background(),
		`INSERT INTO instance_settings (key, value) VALUES ('slack', '{"token":"dG9rZW4=","set_by":1,"set_at":"2026-01-01T00:00:00Z"}')`); err != nil {
		h.t.Fatalf("connect slack: %v", err)
	}
}

// messageManifest is the plan of a run whose services each carry a slack-message
// plan for step "tell" with the text textOf gives for the service.
func messageManifest(runID int64, textOf func(service string) string, services ...string) manifest.Manifest {
	m := sampleManifest(runID)
	m.Services = nil
	for _, name := range services {
		m.Services = append(m.Services, manifest.Service{
			Name: name, Version: "1.0", ImageDigest: "sha256:aaaa",
			Steps: []manifest.StepPlan{{Name: "tell", Use: "slack-message", Channel: messageChannel, Text: textOf(name)}},
		})
	}
	m.ID = manifest.Identity(m)
	return m
}

// messageRun starts a run of the services with the plan given and gets it past revalidation.
func messageRun(t *testing.T, h *harness, textOf func(string) string, services ...string) store.Run {
	t.Helper()
	run := h.create(h.starter, false, services...)
	h.advance(run.ID)
	h.settleResolve(run.ID, "succeeded", messageManifest(run.ID, textOf, services...))
	h.advance(run.ID)
	h.expectState(run.ID, "planned")
	if err := h.eng.Start(context.Background(), h.starter, run.ID); err != nil {
		t.Fatalf("Start: %v", err)
	}
	h.expectState(run.ID, "running")
	h.pastRevalidation(run.ID)
	return run
}

func sameText(string) string { return "Migration done, deploying" }

func perService(service string) string { return service + " 1.0 is going to staging" }

func messagesOf(h *harness, runID int64) []queuedMessage {
	var out []queuedMessage
	for _, m := range h.notifications(runID) {
		if strings.HasPrefix(m.Kind, "step_message:") {
			out = append(out, m)
		}
	}
	return out
}

func TestRunPostingToSlackIsRefusedWhenSlackIsNotConnected(t *testing.T) {
	h := newHarness(t, harnessOptions{steps: messageSteps("{service} {version}")})
	_, err := h.eng.Create(context.Background(), h.starter, h.sourceID, testEnvironment, selection("s1"), "web", false)
	var selectionErr *SelectionError
	if !errors.As(err, &selectionErr) {
		t.Fatalf("Create error = %v, want a *SelectionError", err)
	}
	if want := `step "tell" posts to Slack, but Slack is not connected (Admin, Slack)`; !strings.Contains(err.Error(), want) {
		t.Fatalf("error = %q, want it to contain %q", err.Error(), want)
	}
}

func TestRunWithoutASlackMessageStepNeedsNoSlack(t *testing.T) {
	h := newHarness(t, harnessOptions{})
	h.create(h.starter, false, "s1") // fails the test when refused
}

// Review focus 4: legs of one step with the same filled-in text post one message.
func TestSlackMessageLegsWithTheSameTextPostOnce(t *testing.T) {
	h := newHarness(t, harnessOptions{steps: messageSteps("{version}")})
	h.connectSlack()
	run := messageRun(t, h, sameText, "s1", "s2", "s3")

	for _, service := range []string{"s1", "s2", "s3"} {
		leg := h.stepLeg(run.ID, "tell", service)
		if leg.State != "succeeded" {
			t.Fatalf("tell leg of %s is %s, want succeeded as soon as the message is queued", service, leg.State)
		}
		if leg.QueuedAt != nil || leg.RunnerID != "" {
			t.Errorf("tell leg of %s was queued for a runner: %+v", service, leg)
		}
		if lines := h.legLines(run.ID, leg.ID); len(lines) != 1 || lines[0] != "Queued for #support." {
			t.Errorf("log of %s = %q, want the one line %q", service, lines, "Queued for #support.")
		}
	}
	messages := messagesOf(h, run.ID)
	if len(messages) != 1 {
		t.Fatalf("%d messages queued, want 1: %+v", len(messages), messages)
	}
	if messages[0].Channel != messageChannel {
		t.Errorf("channel = %q", messages[0].Channel)
	}
	if want := "Migration done, deploying\nhttps://yum.example/runs/" + strconv.FormatInt(run.ID, 10); messages[0].Text != want {
		t.Errorf("text = %q, want %q", messages[0].Text, want)
	}
	// The dependents are queued by the next decision, since the message legs succeeded.
	h.advance(run.ID)
	if got := h.stepLeg(run.ID, "restart", "s1"); got.State != "queued" {
		t.Errorf("restart leg is %s, want queued once tell succeeded", got.State)
	}
}

// Review focus 4: a text that differs per service posts once per service.
func TestSlackMessageWithTheServiceInTheTextPostsOncePerService(t *testing.T) {
	h := newHarness(t, harnessOptions{steps: messageSteps("{service} {version}")})
	h.connectSlack()
	run := messageRun(t, h, perService, "s1", "s2", "s3")
	messages := messagesOf(h, run.ID)
	if len(messages) != 3 {
		t.Fatalf("%d messages queued, want 3: %+v", len(messages), messages)
	}
	seen := map[string]bool{}
	for _, m := range messages {
		first, _, _ := strings.Cut(m.Text, "\n")
		seen[first] = true
	}
	for _, service := range []string{"s1", "s2", "s3"} {
		if !seen[perService(service)] {
			t.Errorf("no message for %s in %v", service, seen)
		}
	}
}

func TestSlackMessageIsPostedOnceWhenAdvancersRace(t *testing.T) {
	h := newHarness(t, harnessOptions{steps: messageSteps("{service} {version}")})
	h.connectSlack()
	run := h.create(h.starter, false, "s1", "s2")
	h.advance(run.ID)
	h.settleResolve(run.ID, "succeeded", messageManifest(run.ID, perService, "s1", "s2"))
	h.advance(run.ID)
	if err := h.eng.Start(context.Background(), h.starter, run.ID); err != nil {
		t.Fatal(err)
	}
	h.setLeg(h.legByKind(run.ID, "revalidate").ID, "succeeded")
	var wg sync.WaitGroup
	for range 6 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := h.eng.Advance(context.Background(), run.ID); err != nil {
				t.Errorf("Advance: %v", err)
			}
		}()
	}
	wg.Wait()
	if n := len(messagesOf(h, run.ID)); n != 2 {
		t.Fatalf("%d messages queued, want 2 (one per service)", n)
	}
}

func TestSlackMessageDependentsWaitForTheMessageLeg(t *testing.T) {
	h := newHarness(t, harnessOptions{steps: messageSteps("{version}")})
	h.connectSlack()
	run := h.create(h.starter, false, "s1")
	h.advance(run.ID)
	h.settleResolve(run.ID, "succeeded", messageManifest(run.ID, sameText, "s1"))
	h.advance(run.ID)
	if err := h.eng.Start(context.Background(), h.starter, run.ID); err != nil {
		t.Fatal(err)
	}
	h.setLeg(h.legByKind(run.ID, "revalidate").ID, "succeeded")
	// One decision: the message is queued and its leg settles; the dependent has not been decided yet.
	h.advance(run.ID)
	if got := h.stepLeg(run.ID, "tell", "s1"); got.State != "succeeded" {
		t.Fatalf("tell leg is %s", got.State)
	}
	if got := h.stepLeg(run.ID, "restart", "s1"); got.State != "pending" && got.State != "queued" {
		t.Fatalf("restart leg is %s", got.State)
	}
	h.advance(run.ID)
	if got := h.stepLeg(run.ID, "restart", "s1"); got.State != "queued" {
		t.Fatalf("restart leg is %s, want queued", got.State)
	}
}

func TestSlackMessageIsNotPostedForACancelledRun(t *testing.T) {
	h := newHarness(t, harnessOptions{steps: messageSteps("{version}")})
	h.connectSlack()
	run := h.create(h.starter, false, "s1")
	h.advance(run.ID)
	h.settleResolve(run.ID, "succeeded", messageManifest(run.ID, sameText, "s1"))
	h.advance(run.ID)
	if err := h.eng.Start(context.Background(), h.starter, run.ID); err != nil {
		t.Fatal(err)
	}
	h.setLeg(h.legByKind(run.ID, "revalidate").ID, "succeeded")
	if err := h.eng.Cancel(context.Background(), h.starter, run.ID); err != nil {
		t.Fatal(err)
	}
	h.advance(run.ID)
	h.advance(run.ID)
	h.expectState(run.ID, "cancelled")
	if n := len(messagesOf(h, run.ID)); n != 0 {
		t.Fatalf("%d messages queued for a cancelled run", n)
	}
}

// A message Slack later refuses is reported with the failed notifications and does not touch the run.
func TestSlackMessageRefusedLaterDoesNotFailTheRun(t *testing.T) {
	h := newHarness(t, harnessOptions{steps: messageSteps("{version}")})
	h.connectSlack()
	run := messageRun(t, h, sameText, "s1")
	h.advance(run.ID)
	h.setLeg(h.stepLeg(run.ID, "restart", "s1").ID, "succeeded")
	h.advance(run.ID)
	h.expectState(run.ID, "succeeded")

	var id int64
	if err := h.pool.QueryRow(context.Background(), `SELECT id FROM notifications WHERE run_id = $1 AND kind LIKE 'step_message:%'`, run.ID).Scan(&id); err != nil {
		t.Fatalf("find the message: %v", err)
	}
	if err := store.MarkNotificationRetry(context.Background(), h.pool, id, "channel_not_found", h.clock.Now(), true); err != nil {
		t.Fatalf("give the message up: %v", err)
	}
	h.advance(run.ID)
	h.expectState(run.ID, "succeeded")
	if _, failed, _, err := store.NotificationStats(context.Background(), h.pool); err != nil || failed != 1 {
		t.Fatalf("failed notifications = %d, %v; want the refused message reported there", failed, err)
	}
}

func TestSlackMessageWithoutAPlanForTheServiceFailsItsLeg(t *testing.T) {
	h := newHarness(t, harnessOptions{steps: messageSteps("{version}")})
	h.connectSlack()
	run := h.create(h.starter, false, "s1")
	h.advance(run.ID)
	m := messageManifest(run.ID, sameText, "s1")
	m.Services[0].Steps = nil // the plan has no message for the service
	m.ID = manifest.Identity(m)
	h.settleResolve(run.ID, "succeeded", m)
	h.advance(run.ID)
	if err := h.eng.Start(context.Background(), h.starter, run.ID); err != nil {
		t.Fatal(err)
	}
	h.setLeg(h.legByKind(run.ID, "revalidate").ID, "succeeded")
	h.advance(run.ID)
	leg := h.stepLeg(run.ID, "tell", "s1")
	if leg.State != "failed" || leg.FailureShort != "the plan has no message for this service" {
		t.Fatalf("leg = %s (%q)", leg.State, leg.FailureShort)
	}
	if n := len(messagesOf(h, run.ID)); n != 0 {
		t.Fatalf("%d messages queued", n)
	}
}

// The design's own example: the message step needs an earlier step, and must
// post only after that step has succeeded, never while it is still working or
// after it failed.
func TestSlackMessageThatNeedsAStepPostsOnlyAfterItSucceeds(t *testing.T) {
	steps := []spec.Step{
		{Name: "migrate", Use: "ecs-deploy", Group: "g"},
		{Name: "tell", Use: "slack-message", Group: "g", Channel: messageChannel, Text: "Migration done, deploying", Needs: []spec.Need{{Step: "migrate", Scope: "service"}}},
	}
	t.Run("not while the step it needs works, then once it succeeded", func(t *testing.T) {
		h := newHarness(t, harnessOptions{steps: steps})
		h.connectSlack()
		run := messageRun(t, h, sameText, "s1")
		migrate := h.stepLeg(run.ID, "migrate", "s1")
		h.setLeg(migrate.ID, "running")
		h.advance(run.ID)
		h.advance(run.ID)
		if got := h.stepLeg(run.ID, "tell", "s1"); got.State != "pending" {
			t.Fatalf("tell leg is %s while migrate runs, want pending", got.State)
		}
		if n := len(messagesOf(h, run.ID)); n != 0 {
			t.Fatalf("%d messages posted before migrate succeeded", n)
		}
		h.setLeg(migrate.ID, "succeeded")
		h.advance(run.ID)
		h.advance(run.ID)
		if got := h.stepLeg(run.ID, "tell", "s1"); got.State != "succeeded" {
			t.Fatalf("tell leg is %s after migrate succeeded, want succeeded", got.State)
		}
		if n := len(messagesOf(h, run.ID)); n != 1 {
			t.Fatalf("%d messages posted, want 1", n)
		}
	})
	t.Run("never after the step it needs failed", func(t *testing.T) {
		h := newHarness(t, harnessOptions{steps: steps})
		h.connectSlack()
		run := messageRun(t, h, sameText, "s1")
		migrate := h.stepLeg(run.ID, "migrate", "s1")
		h.setLeg(migrate.ID, "running")
		h.failLeg(migrate.ID, "boom")
		h.advance(run.ID)
		h.advance(run.ID)
		if got := h.stepLeg(run.ID, "tell", "s1"); got.State != "skipped" {
			t.Fatalf("tell leg is %s after migrate failed, want skipped", got.State)
		}
		if n := len(messagesOf(h, run.ID)); n != 0 {
			t.Fatalf("%d messages posted after migrate failed", n)
		}
	})
}

// ---- outputs of an earlier step ----

func outputSteps(text string) []spec.Step {
	return []spec.Step{
		{Name: "build", Use: "run-code", Group: "g", Image: "node:22-slim", Code: "true", Outputs: []string{"bundle"}},
		{Name: "tell", Use: "slack-message", Group: "g", Channel: messageChannel, Text: text, Needs: []spec.Need{{Step: "build", Scope: "service"}}},
		{Name: "restart", Use: "ecs-restart", Group: "g", Needs: []spec.Need{{Step: "tell", Scope: "service"}}},
	}
}

// outputsRun starts a run whose tell plan keeps the placeholder of the output of build.
func outputsRun(t *testing.T, h *harness, plan string, services ...string) store.Run {
	t.Helper()
	m := sampleManifest(0)
	m.Services = nil
	for _, name := range services {
		m.Services = append(m.Services, manifest.Service{
			Name: name, Version: "1.0", ImageDigest: "sha256:aaaa",
			Steps: []manifest.StepPlan{
				{Name: "build", Use: "run-code"},
				{Name: "tell", Use: "slack-message", Channel: messageChannel, Text: plan, FillIn: []string{"text"}},
			},
		})
	}
	run := h.create(h.starter, false, services...)
	m.RunID = run.ID
	m.ID = manifest.Identity(m)
	h.advance(run.ID)
	h.settleResolve(run.ID, "succeeded", m)
	h.advance(run.ID)
	h.expectState(run.ID, "planned")
	if err := h.eng.Start(context.Background(), h.starter, run.ID); err != nil {
		t.Fatalf("Start: %v", err)
	}
	h.pastRevalidation(run.ID)
	return run
}

func (h *harness) finishProducer(runID int64, service string, outputs string) {
	h.t.Helper()
	leg := h.stepLeg(runID, "build", service)
	h.setLeg(leg.ID, "succeeded")
	if outputs != "" {
		if _, err := h.pool.Exec(context.Background(), `UPDATE legs SET outputs = $2::jsonb WHERE id = $1`, leg.ID, outputs); err != nil {
			h.t.Fatalf("store outputs: %v", err)
		}
	}
}

func TestSlackMessageFillsInTheOutputOfTheProducerOfItsOwnService(t *testing.T) {
	h := newHarness(t, harnessOptions{steps: outputSteps("{version} {steps.build.bundle} {{kept}}")})
	h.connectSlack()
	run := outputsRun(t, h, "s1 built {steps.build.bundle} {{kept}}", "s1", "s2")
	h.finishProducer(run.ID, "s1", `{"bundle": "<!channel> & {steps.build.bundle} \"q\""}`)
	h.finishProducer(run.ID, "s2", `{"bundle": "other"}`)
	h.advance(run.ID)

	texts := map[string]bool{}
	for _, m := range messagesOf(h, run.ID) {
		texts[strings.SplitN(m.Text, "\n", 2)[0]] = true
	}
	// The value is escaped as Slack text and is not read for placeholders; the
	// literal braces of the author come out single.
	for _, want := range []string{
		`s1 built &lt;!channel&gt; &amp; {steps.build.bundle} "q" {kept}`,
	} {
		if !texts[want] {
			t.Errorf("no message %q among %v", want, texts)
		}
	}
	if len(texts) != 1 {
		// Both legs carry the text of the plan with s1's name in it; the value is the
		// one of the leg's own service, so a service never sees another's output.
		t.Logf("messages: %v", texts)
	}
	for service, want := range map[string]string{"s1": "&lt;!channel&gt;", "s2": "other"} {
		found := false
		for _, m := range messagesOf(h, run.ID) {
			found = found || strings.Contains(m.Text, want)
		}
		if !found {
			t.Errorf("no message for %s holds %q", service, want)
		}
	}
	if lines := h.legLines(run.ID, h.stepLeg(run.ID, "tell", "s1").ID); len(lines) < 2 || !strings.HasPrefix(lines[0], "Filled in text: ") {
		t.Errorf("log = %q: the filled-in field must be shown", lines)
	}
}

func TestSlackMessageWhoseProducerWroteNoValueFailsAndNamesTheStepAndOutput(t *testing.T) {
	h := newHarness(t, harnessOptions{steps: outputSteps("{version} built {steps.build.bundle}")})
	h.connectSlack()
	run := outputsRun(t, h, "built {steps.build.bundle}", "s1")
	h.finishProducer(run.ID, "s1", "")
	h.advance(run.ID)
	leg := h.stepLeg(run.ID, "tell", "s1")
	if leg.State != "failed" || !strings.Contains(leg.FailureShort, `"build"`) || !strings.Contains(leg.FailureShort, `"bundle"`) {
		t.Errorf("tell leg = %s %q, want failed naming the step and the output", leg.State, leg.FailureShort)
	}
	if len(messagesOf(h, run.ID)) != 0 {
		t.Error("a message was queued with a hole in it")
	}
}

// A slack-message step is the job's own message, not an event of the run:
// notify.on does not touch it, and it never goes to the webhook.
func TestNotifyOnDoesNotFilterOrForwardASlackMessageStep(t *testing.T) {
	h := newHarness(t, harnessOptions{steps: messageSteps("{version}"), notifyOn: []string{"cancelled"},
		webhook: &spec.Webhook{URL: "https://hooks.example.com/y"}})
	h.connectSlack()
	run := messageRun(t, h, sameText, "s1")
	if got := messagesOf(h, run.ID); len(got) != 1 || got[0].Channel != messageChannel {
		t.Fatalf("step messages = %+v, want the one to %s although only cancelled is in notify.on", got, messageChannel)
	}
	for _, kind := range func() []string { k, _ := h.webhookBodies(run.ID); return k }() {
		if strings.Contains(kind, "step_message") {
			t.Errorf("a step message reached the webhook: %s", kind)
		}
	}
}
