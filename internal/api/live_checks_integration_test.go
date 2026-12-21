//go:build integration

package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"

	"github.com/rcss-labs/yumdrake/internal/livecheck"
	"github.com/rcss-labs/yumdrake/internal/store"
)

// fakeLive answers every live read with a fixed result and records the targets.
type fakeLive struct {
	targets []livecheck.Target
	queries []livecheck.LogQuery
}

func (f *fakeLive) Health(_ context.Context, t livecheck.Target) (livecheck.Health, error) {
	f.targets = append(f.targets, t)
	return livecheck.Health{ECS: &livecheck.ECSHealth{Status: "ACTIVE", Desired: 2, Running: 2, RolledBack: true,
		Deployments: []livecheck.Deployment{}, Events: []livecheck.Event{}}, Lambda: []livecheck.LambdaHealth{}}, nil
}

func (f *fakeLive) StoppedTasks(_ context.Context, t livecheck.Target) (livecheck.StoppedTasks, error) {
	f.targets = append(f.targets, t)
	exit := int32(137)
	return livecheck.StoppedTasks{Tasks: []livecheck.StoppedTask{{ID: "abc", StopCode: "EssentialContainerExited",
		Containers: []livecheck.StoppedContainer{{Name: "app", ExitCode: &exit}}}}}, nil
}

func (f *fakeLive) Logs(_ context.Context, t livecheck.Target, q livecheck.LogQuery) (livecheck.LogResult, error) {
	f.targets = append(f.targets, t)
	f.queries = append(f.queries, q)
	if q.Minutes > livecheck.MaxMinutes {
		return livecheck.LogResult{}, fmt.Errorf("%w: minutes", livecheck.ErrBadQuery)
	}
	return livecheck.LogResult{Groups: []string{"/ecs/s1"}, Lines: []livecheck.LogLine{{At: time.Unix(1, 0).UTC(), Message: "boom"}}}, nil
}

// withLive installs a fake reader and turns the live_aws category on (it is off by default).
func (f *runFixture) withLive() *fakeLive {
	f.t.Helper()
	f.setLiveCategory(true)
	live := &fakeLive{}
	f.rebuild(func(d *Deps) { d.LiveChecks = live })
	f.deps.LiveChecks = live
	return live
}

func livePath(service, kind string, query url.Values) string {
	path := "/api/v1/services/" + service + "/live/" + kind
	if len(query) > 0 {
		path += "?" + query.Encode()
	}
	return path
}

func envQuery(env string) url.Values { return url.Values{"environment": {env}} }

func TestLiveChecksAnswerAPersonAndPassTheServiceEnvironment(t *testing.T) {
	f := newRunFixture(t)
	live := f.withLive()

	for kind, want := range map[string]string{"health": "rolled_back", "stopped-tasks": "tasks", "logs": "lines"} {
		code, raw := f.doRaw("GET", livePath("s1", kind, envQuery(prodEnvironment)), f.adminToken, nil)
		if code != http.StatusOK {
			t.Fatalf("GET live/%s = %d: %s", kind, code, raw)
		}
		var body map[string]any
		if err := json.Unmarshal(raw, &body); err != nil {
			t.Fatalf("decode: %v", err)
		}
		if body["service"] != "s1" || body["environment"] != prodEnvironment || body["label"] != "prod" {
			t.Errorf("live/%s identifies %v/%v/%v, want s1, %s, prod", kind, body["service"], body["environment"], body["label"], prodEnvironment)
		}
		if !strings.Contains(string(raw), want) {
			t.Errorf("live/%s body has no %q: %s", kind, want, raw)
		}
	}
	if len(live.targets) != 3 || live.targets[0].Service != "s1" || live.targets[0].Account != "444455556666" || live.targets[0].Env.ECSService == "" {
		t.Errorf("targets = %+v, want s1 in the prod account with its ECS service", live.targets)
	}
}

func TestLiveChecksRefuseBadRequests(t *testing.T) {
	f := newRunFixture(t)
	live := f.withLive()
	get := func(path string) int {
		code, _ := f.doRaw("GET", path, f.adminToken, nil)
		return code
	}
	if code := get(livePath("s1", "health", nil)); code != http.StatusBadRequest {
		t.Errorf("no environment = %d, want 400", code)
	}
	if code := get(livePath("nope", "health", envQuery(prodEnvironment))); code != http.StatusNotFound {
		t.Errorf("unknown service = %d, want 404", code)
	}
	if code := get(livePath("s1", "health", envQuery("nowhere"))); code != http.StatusNotFound {
		t.Errorf("unknown environment = %d, want 404", code)
	}
	for _, q := range []url.Values{
		{"environment": {prodEnvironment}, "minutes": {"abc"}},
		{"environment": {prodEnvironment}, "minutes": {"61"}},
		{"environment": {prodEnvironment}, "limit": {"101"}},
		{"environment": {prodEnvironment}, "errors_only": {"maybe"}},
	} {
		if code := get(livePath("s1", "logs", q)); code != http.StatusBadRequest {
			t.Errorf("logs %v = %d, want 400", q, code)
		}
	}
	okQuery := url.Values{"environment": {prodEnvironment}, "minutes": {"30"}, "limit": {"10"}, "errors_only": {"true"}, "q": {"db"}}
	if code, raw := f.doRaw("GET", livePath("s1", "logs", okQuery), f.adminToken, nil); code != http.StatusOK {
		t.Fatalf("logs with every parameter = %d: %s", code, raw)
	}
	last := live.queries[len(live.queries)-1]
	if last.Minutes != 30 || last.Lines != 10 || !last.ErrorsOnly || last.Match != "db" {
		t.Errorf("log query = %+v, want minutes 30, lines 10, errors only, match db", last)
	}
	if code, _ := f.doRaw("GET", livePath("s1", "health", envQuery(prodEnvironment)), "", nil); code != http.StatusUnauthorized {
		t.Errorf("without a token = %d, want 401", code)
	}
}

type uncachedOnlyDiscovery struct{}

func (uncachedOnlyDiscovery) ForUncached(context.Context, string, string, string) (aws.Config, error) {
	return aws.Config{}, errors.New("not used")
}

func TestLiveChecksAreUnavailableWithoutAReader(t *testing.T) {
	f := newRunFixture(t)
	// A discovery that cannot build the read-only credentials of an account leaves no reader.
	f.rebuild(func(d *Deps) { d.LiveChecks = nil; d.Discovery = uncachedOnlyDiscovery{} })
	if code, raw := f.doRaw("GET", livePath("s1", "health", envQuery(prodEnvironment)), f.adminToken, nil); code != http.StatusServiceUnavailable {
		t.Errorf("no reader = %d, want 503: %s", code, raw)
	}
}

func TestLiveLogsNeedViewLogsOnTheEnvironment(t *testing.T) {
	f := newRunFixture(t)
	f.withLive()
	userID, _ := f.person("live-dev-logs", store.Grant{Action: "view_logs", Label: "dev"})
	token, _ := f.newToken(userID)
	if code, _ := f.doRaw("GET", livePath("s1", "logs", envQuery(devEnvironment)), token, nil); code != http.StatusOK {
		t.Errorf("view_logs on dev, dev logs = %d, want 200", code)
	}
	if code, _ := f.doRaw("GET", livePath("s1", "logs", envQuery(prodEnvironment)), token, nil); code != http.StatusForbidden {
		t.Errorf("view_logs on dev, prod logs = %d, want 403", code)
	}
	if code, _ := f.doRaw("GET", livePath("s1", "health", envQuery(prodEnvironment)), token, nil); code != http.StatusOK {
		t.Errorf("health only needs a viewer: prod health = %d, want 200", code)
	}
}

func TestAssistantLiveChecksNeedUseAssistantOnTheEnvironment(t *testing.T) {
	f := newRunFixture(t)
	live := f.withLive()
	devOnly, _ := f.person("live-assist-dev", store.Grant{Action: "use_assistant", Label: "dev"}, store.Grant{Action: "view_logs"})
	token, _ := f.assistantTokenFor(devOnly, store.ProviderBedrock)

	for _, kind := range []string{"health", "stopped-tasks", "logs"} {
		if code, body := f.status(token, "GET", livePath("s1", kind, envQuery(devEnvironment))); code != http.StatusOK {
			t.Errorf("live/%s on dev = %d %v, want 200", kind, code, body)
		}
		if code, body := f.status(token, "GET", livePath("s1", kind, envQuery(prodEnvironment))); code != http.StatusForbidden {
			t.Errorf("live/%s on prod without use_assistant there = %d %v, want 403", kind, code, body)
		}
	}
	reads := len(live.targets)
	if reads != 3 {
		t.Errorf("the reader was called %d times, want 3 (refused reads never reach it)", reads)
	}
}

func TestAssistantLiveLogsNeedViewLogsToo(t *testing.T) {
	f := newRunFixture(t)
	live := f.withLive()
	person, _ := f.person("live-assist-nologs", store.Grant{Action: "use_assistant"})
	token, _ := f.assistantTokenFor(person, store.ProviderBedrock)
	if code, _ := f.status(token, "GET", livePath("s1", "health", envQuery(prodEnvironment))); code != http.StatusOK {
		t.Errorf("health with use_assistant = %d, want 200", code)
	}
	if code, _ := f.status(token, "GET", livePath("s1", "logs", envQuery(prodEnvironment))); code != http.StatusForbidden {
		t.Errorf("logs without view_logs = %d, want 403", code)
	}
	if len(live.queries) != 0 {
		t.Errorf("logs were read %d times for a person who may not view them", len(live.queries))
	}
	if got := len(f.assistantReads()); got != 1 {
		t.Errorf("assistant.read entries = %d, want 1 (only the health read)", got)
	}
}

func TestAssistantLiveChecksFollowTheDataPolicy(t *testing.T) {
	f := newRunFixture(t)
	f.setPolicy(store.SendBedrockOnly, store.SendAny) // saves the defaults, so install the reader after it
	live := f.withLive()
	openai, _ := f.assistantTokenFor(f.admin.ID, store.ProviderOpenAI)
	for _, kind := range []string{"health", "stopped-tasks", "logs"} {
		code, body := f.status(openai, "GET", livePath("s1", kind, envQuery(prodEnvironment)))
		if code != http.StatusForbidden || errorCode(t, body) != "data_policy" {
			t.Errorf("live/%s on prod via openai = %d %v, want 403 data_policy", kind, code, body)
		}
		if code, _ := f.status(openai, "GET", livePath("s1", kind, envQuery(devEnvironment))); code != http.StatusOK {
			t.Errorf("live/%s on dev via openai (send any) = %d, want 200", kind, code)
		}
	}
	bedrock, _ := f.assistantTokenFor(f.admin.ID, store.ProviderBedrock)
	if code, _ := f.status(bedrock, "GET", livePath("s1", "health", envQuery(prodEnvironment))); code != http.StatusOK {
		t.Errorf("prod health via bedrock = %d, want 200", code)
	}
	if len(live.targets) != 4 {
		t.Errorf("reader calls = %d, want 4 (3 dev, 1 prod via bedrock)", len(live.targets))
	}
}

func TestAssistantLiveReadsAreAudited(t *testing.T) {
	f := newRunFixture(t)
	f.withLive()
	token, requestID := f.assistantTokenFor(f.admin.ID, store.ProviderBedrock)
	if code, _ := f.status(token, "GET", livePath("s2", "stopped-tasks", envQuery(prodEnvironment))); code != http.StatusOK {
		t.Fatalf("read = %d, want 200", code)
	}
	entries := f.assistantReads()
	if len(entries) != 1 {
		t.Fatalf("assistant.read entries = %d, want 1", len(entries))
	}
	e := entries[0]
	var detail map[string]any
	_ = json.Unmarshal(e.Detail, &detail)
	if e.TargetType != "service" || e.TargetID != "s2" || detail["environment"] != prodEnvironment ||
		detail["route"] != "GET /api/v1/services/{name}/live/stopped-tasks" || detail["request"] != requestID {
		t.Errorf("entry = %s %s %v", e.TargetType, e.TargetID, detail)
	}
}

func (f *runFixture) setLiveCategory(on bool) {
	f.t.Helper()
	ctx := context.Background()
	settings, err := store.LoadAssistantSettings(ctx, f.pool)
	if err != nil {
		f.t.Fatalf("LoadAssistantSettings: %v", err)
	}
	settings.Features.CategoriesOff = []string{}
	if !on {
		settings.Features.CategoriesOff = []string{"live_aws"}
	}
	if err := store.SaveAssistantSettings(ctx, f.pool, settings); err != nil {
		f.t.Fatalf("SaveAssistantSettings: %v", err)
	}
}

func TestAssistantLiveReadsAreRefusedWhileTheirToolIsOff(t *testing.T) {
	f := newRunFixture(t)
	live := f.withLive()
	token, _ := f.assistantTokenFor(f.admin.ID, store.ProviderBedrock)
	routes := map[string]string{"health": "get_service_health", "stopped-tasks": "get_stopped_tasks", "logs": "tail_service_logs"}

	// Off by default: the category, then one tool alone.
	f.setLiveCategory(false)
	for kind := range routes {
		code, body := f.status(token, "GET", livePath("s1", kind, envQuery(prodEnvironment)))
		if code != http.StatusForbidden || errorCode(t, body) != "assistant_feature_off" {
			t.Errorf("live/%s with the category off = %d %v, want 403 assistant_feature_off", kind, code, body)
		}
	}
	for kind, tool := range routes {
		f.setLiveCategory(true)
		settings, _ := store.LoadAssistantSettings(context.Background(), f.pool)
		settings.Features.ToolsOff = []string{tool}
		if err := store.SaveAssistantSettings(context.Background(), f.pool, settings); err != nil {
			t.Fatalf("SaveAssistantSettings: %v", err)
		}
		for other := range routes {
			code, body := f.status(token, "GET", livePath("s1", other, envQuery(prodEnvironment)))
			if other == kind && (code != http.StatusForbidden || errorCode(t, body) != "assistant_feature_off") {
				t.Errorf("live/%s with %s off = %d %v, want 403 assistant_feature_off", other, tool, code, body)
			}
			if other != kind && code != http.StatusOK {
				t.Errorf("live/%s with only %s off = %d, want 200", other, tool, code)
			}
		}
	}
	if len(live.targets) != 6 {
		t.Errorf("reader calls = %d, want 6 (refused reads never reach it)", len(live.targets))
	}
	if got := len(f.assistantReads()); got != 6 {
		t.Errorf("assistant.read entries = %d, want 6 (refused reads write none)", got)
	}
}

func TestPeopleReachLiveReadsWhateverTheAssistantSwitchSays(t *testing.T) {
	f := newRunFixture(t)
	f.withLive()
	f.setLiveCategory(false)
	if code, _ := f.doRaw("GET", livePath("s1", "health", envQuery(prodEnvironment)), f.adminToken, nil); code != http.StatusOK {
		t.Errorf("a person's live read with the assistant category off = %d, want 200", code)
	}
}
