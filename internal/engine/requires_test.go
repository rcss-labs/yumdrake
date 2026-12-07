package engine

import (
	"reflect"
	"testing"
	"time"

	"github.com/rcss-labs/yumdrake/internal/spec"
	"github.com/rcss-labs/yumdrake/internal/store"
)

var requiresNow = time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)

func ago(d time.Duration) time.Time { return requiresNow.Add(-d) }

func labelEntry() spec.Requirement {
	return spec.Requirement{Job: "deploy-backends", Label: "staging", WhenLabels: []string{"prod"}, SameVersion: true, Within: 7 * 24 * time.Hour, WithinText: "7d"}
}

func good(env, service string, run int64, finished time.Duration) store.RequiredAttempt {
	return store.RequiredAttempt{Environment: env, Service: service, Version: "1.4.2", RunID: run, State: "succeeded", FinishedAt: ago(finished), LegsSucceeded: true}
}

func sv(service string) store.ServiceVersion {
	return store.ServiceVersion{Service: service, Version: "1.4.2"}
}

const stagingHeader = "This run needs deploy-backends to have succeeded in staging first (requires):"

func TestRequiresWordingOfEachReason(t *testing.T) {
	notSucceeded := good("stg-01", "worker", 812, time.Hour)
	notSucceeded.State, notSucceeded.LegsSucceeded = "partially_succeeded", false
	restored := good("stg-01", "billing", 790, time.Hour)
	restored.RestoredBy = 795
	old := good("stg-01", "web", 700, 9*24*time.Hour+time.Hour)
	failed := good("stg-01", "mail", 701, time.Hour)
	failed.State = "failed"
	jobFailed := good("stg-01", "cron", 702, time.Hour)
	jobFailed.RunJobFailed = true

	_, unmet := judgeEntry(0, labelEntry(),
		[]store.ServiceVersion{sv("api"), sv("billing"), sv("cron"), sv("mail"), sv("web"), sv("worker")},
		[]store.RequiredAttempt{notSucceeded, restored, old, failed, jobFailed}, nil, requiresNow)
	if unmet == nil {
		t.Fatal("entry is met, want unmet")
	}
	want := []string{
		"api 1.4.2: no run of deploy-backends in staging has deployed it",
		"billing 1.4.2: run #790 in stg-01 was restored by run #795",
		"cron 1.4.2: run #702 in stg-01 did not succeed for it (succeeded)",
		"mail 1.4.2: run #701 in stg-01 did not succeed for it (failed)",
		"web 1.4.2: run #700 in stg-01 succeeded 9 days ago; the limit is 7d",
		"worker 1.4.2: run #812 in stg-01 did not succeed for it (partially succeeded)",
	}
	if unmet.Header != stagingHeader || unmet.Entry != 0 || !reflect.DeepEqual(unmet.Items, want) {
		t.Errorf("unmet = %+v\nwant items %q", unmet, want)
	}
}

func TestRequiresMetListsTheRunPerService(t *testing.T) {
	met, unmet := judgeEntry(2, labelEntry(), []store.ServiceVersion{sv("worker"), sv("api")},
		[]store.RequiredAttempt{good("stg-01", "api", 812, time.Hour), good("stg-01", "worker", 810, 2*time.Hour)}, nil, requiresNow)
	if unmet != nil {
		t.Fatalf("unmet = %+v", unmet)
	}
	want := []store.RequiresMet{
		{Entry: 2, Job: "deploy-backends", Service: "api", Version: "1.4.2", RunID: 812, Environment: "stg-01", FinishedAt: ago(time.Hour)},
		{Entry: 2, Job: "deploy-backends", Service: "worker", Version: "1.4.2", RunID: 810, Environment: "stg-01", FinishedAt: ago(2 * time.Hour)},
	}
	if !reflect.DeepEqual(met, want) {
		t.Errorf("met = %+v, want %+v", met, want)
	}
}

func TestRequiresEnvironmentIsNamedInPlaceOfTheLabel(t *testing.T) {
	entry := labelEntry()
	entry.Label, entry.Environment = "", "stg-01"
	_, unmet := judgeEntry(0, entry, []store.ServiceVersion{sv("api")}, nil, nil, requiresNow)
	if unmet.Header != "This run needs deploy-backends to have succeeded in stg-01 first (requires):" ||
		!reflect.DeepEqual(unmet.Items, []string{"api 1.4.2: no run of deploy-backends in stg-01 has deployed it"}) {
		t.Errorf("unmet = %+v", unmet)
	}
}

func TestRequiresOneEnvironmentThatQualifiesIsEnough(t *testing.T) {
	bad := good("stg-01", "api", 900, time.Hour)
	bad.State = "failed"
	met, unmet := judgeEntry(0, labelEntry(), []store.ServiceVersion{sv("api")},
		[]store.RequiredAttempt{bad, good("stg-02", "api", 850, 5*time.Hour)}, nil, requiresNow)
	if unmet != nil || len(met) != 1 || met[0].RunID != 850 || met[0].Environment != "stg-02" {
		t.Errorf("met = %+v, unmet = %+v", met, unmet)
	}
}

func TestRequiresWhenNoEnvironmentQualifiesTheNewestAttemptIsTold(t *testing.T) {
	older := good("stg-01", "api", 800, 5*time.Hour)
	older.State = "failed"
	newer := good("stg-02", "api", 850, time.Hour)
	newer.RestoredBy = 860
	_, unmet := judgeEntry(0, labelEntry(), []store.ServiceVersion{sv("api")}, []store.RequiredAttempt{older, newer}, nil, requiresNow)
	if want := []string{"api 1.4.2: run #850 in stg-02 was restored by run #860"}; !reflect.DeepEqual(unmet.Items, want) {
		t.Errorf("items = %q, want %q", unmet.Items, want)
	}
}

func TestRequiresWithinBoundaryAndNoLimit(t *testing.T) {
	entry := labelEntry()
	_, unmet := judgeEntry(0, entry, []store.ServiceVersion{sv("api")}, []store.RequiredAttempt{good("stg-01", "api", 1, 7*24*time.Hour)}, nil, requiresNow)
	if unmet != nil {
		t.Errorf("a run exactly at the limit is in time: %+v", unmet)
	}
	_, unmet = judgeEntry(0, entry, []store.ServiceVersion{sv("api")}, []store.RequiredAttempt{good("stg-01", "api", 1, 7*24*time.Hour+time.Second)}, nil, requiresNow)
	if unmet == nil {
		t.Error("a run just past the limit is late")
	}
	entry.Within, entry.WithinText = 0, ""
	_, unmet = judgeEntry(0, entry, []store.ServiceVersion{sv("api")}, []store.RequiredAttempt{good("stg-01", "api", 1, 300*24*time.Hour)}, nil, requiresNow)
	if unmet != nil {
		t.Errorf("without within the version itself is the proof: %+v", unmet)
	}
}

func TestRequiresLapsedAgeInHoursAndDays(t *testing.T) {
	entry := labelEntry()
	entry.Within, entry.WithinText = time.Hour, "1h"
	_, unmet := judgeEntry(0, entry, []store.ServiceVersion{sv("api")}, []store.RequiredAttempt{good("stg-01", "api", 5, 3*time.Hour+10*time.Minute)}, nil, requiresNow)
	if want := "api 1.4.2: run #5 in stg-01 succeeded 3 hours ago; the limit is 1h"; unmet.Items[0] != want {
		t.Errorf("item = %q, want %q", unmet.Items[0], want)
	}
	_, unmet = judgeEntry(0, entry, []store.ServiceVersion{sv("api")}, []store.RequiredAttempt{good("stg-01", "api", 5, 26*time.Hour)}, nil, requiresNow)
	if want := "api 1.4.2: run #5 in stg-01 succeeded 1 day ago; the limit is 1h"; unmet.Items[0] != want {
		t.Errorf("item = %q, want %q", unmet.Items[0], want)
	}
}

func backupEntry() spec.Requirement {
	return spec.Requirement{Job: "backup-db", Label: "prod", WhenLabels: []string{"prod"}, Within: time.Hour, WithinText: "1h"}
}

func TestRequiresWithoutVersionWording(t *testing.T) {
	const head = "This run needs a run of backup-db in prod that succeeded in the last 1h (requires): "
	run := func(env string, id int64, state string, finished time.Duration, restoredBy int64) store.RequiredRun {
		return store.RequiredRun{Environment: env, RunID: id, State: state, FinishedAt: ago(finished), RestoredBy: restoredBy}
	}
	cases := []struct {
		name string
		runs []store.RequiredRun
		want string // "" means met
	}{
		{"none", nil, head + "there is none."},
		{"too old", []store.RequiredRun{run("prod-eu", 640, "succeeded", 3*time.Hour, 0)}, head + "the newest, run #640, finished 3h ago."},
		{"failed", []store.RequiredRun{run("prod-eu", 640, "failed", 10*time.Minute, 0)}, head + "the newest, run #640, ended failed 10m ago."},
		{"partly", []store.RequiredRun{run("prod-eu", 640, "partially_succeeded", 10*time.Minute, 0)}, head + "the newest, run #640, ended partially succeeded 10m ago."},
		{"restored", []store.RequiredRun{run("prod-eu", 640, "succeeded", 10*time.Minute, 650)}, head + "the newest, run #640, was restored by run #650."},
		{"old days", []store.RequiredRun{run("prod-eu", 640, "succeeded", 60*time.Hour, 0)}, head + "the newest, run #640, finished 2d ago."},
		{"in time", []store.RequiredRun{run("prod-eu", 640, "succeeded", 10*time.Minute, 0)}, ""},
		{"one of two environments", []store.RequiredRun{run("prod-eu", 640, "failed", time.Minute, 0), run("prod-us", 641, "succeeded", 20*time.Minute, 0)}, ""},
		{"newest of two is told", []store.RequiredRun{run("prod-eu", 640, "failed", time.Minute, 0), run("prod-us", 641, "succeeded", 3*time.Hour, 0)}, head + "the newest, run #640, ended failed 1m ago."},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			met, unmet := judgeEntry(1, backupEntry(), nil, nil, tc.runs, requiresNow)
			if tc.want == "" {
				if unmet != nil || len(met) != 1 || met[0].Service != "" || met[0].Job != "backup-db" || met[0].Entry != 1 {
					t.Errorf("met = %+v, unmet = %+v", met, unmet)
				}
				return
			}
			if unmet == nil || unmet.Header != tc.want || len(unmet.Items) != 0 || unmet.Entry != 1 {
				t.Errorf("unmet = %+v, want header %q", unmet, tc.want)
			}
		})
	}
}

func TestRequiresWithoutVersionNamesTheEnvironmentWhenAsked(t *testing.T) {
	entry := backupEntry()
	entry.Label, entry.Environment = "", "prod-eu"
	_, unmet := judgeEntry(0, entry, nil, nil, nil, requiresNow)
	if want := "This run needs a run of backup-db in prod-eu that succeeded in the last 1h (requires): there is none."; unmet.Header != want {
		t.Errorf("header = %q, want %q", unmet.Header, want)
	}
}

func TestRequiresSameVersionWithNothingToCheckIsMet(t *testing.T) {
	met, unmet := judgeEntry(0, labelEntry(), nil, nil, nil, requiresNow)
	if unmet != nil || len(met) != 0 {
		t.Errorf("met = %+v, unmet = %+v: services of groups without a version are not looked at", met, unmet)
	}
}

func TestAllowedByRequiresLine(t *testing.T) {
	met := []store.RequiresMet{
		{Entry: 0, Job: "deploy-backends", Service: "api", Version: "1.4.2", RunID: 812, Environment: "stg-01"},
		{Entry: 0, Job: "deploy-backends", Service: "worker", Version: "1.4.2", RunID: 812, Environment: "stg-01"},
	}
	if got, want := allowedByRequiresLine(met), "Allowed by requires: run #812 of deploy-backends in stg-01 (api 1.4.2, worker 1.4.2)."; got != want {
		t.Errorf("line = %q, want %q", got, want)
	}
	met = append(met,
		store.RequiresMet{Entry: 0, Job: "deploy-backends", Service: "web", Version: "1.4.2", RunID: 790, Environment: "stg-02"},
		store.RequiresMet{Entry: 1, Job: "backup-db", RunID: 640, Environment: "prod-eu"})
	want := "Allowed by requires: run #812 of deploy-backends in stg-01 (api 1.4.2, worker 1.4.2); run #790 of deploy-backends in stg-02 (web 1.4.2); run #640 of backup-db in prod-eu."
	if got := allowedByRequiresLine(met); got != want {
		t.Errorf("line = %q, want %q", got, want)
	}
	if got := allowedByRequiresLine(nil); got != "" {
		t.Errorf("line for none = %q", got)
	}
}

func TestRequiresEnvironmentsAreReadFromTodaysInventory(t *testing.T) {
	inv := spec.Inventory{Environments: []spec.Environment{
		{Name: "stg-01", Label: "staging"}, {Name: "prod-eu", Label: "prod"}, {Name: "stg-02", Label: "staging"}}}
	if got := requiresEnvironments(spec.Requirement{Label: "staging"}, inv); !reflect.DeepEqual(got, []string{"stg-01", "stg-02"}) {
		t.Errorf("by label = %q", got)
	}
	if got := requiresEnvironments(spec.Requirement{Environment: "stg-02"}, inv); !reflect.DeepEqual(got, []string{"stg-02"}) {
		t.Errorf("by environment = %q", got)
	}
	if got := requiresEnvironments(spec.Requirement{Environment: "gone"}, inv); len(got) != 0 {
		t.Errorf("an environment that left the inventory = %q", got)
	}
}

func TestRequiresReasonJoinsTheItemsAndKeepsAWholeSentence(t *testing.T) {
	err := &RequiresError{Unmet: []RequiresUnmet{
		{Header: stagingHeader, Items: []string{"billing 1.4.2: run #790 in stg-01 was restored by run #795", "api 1.4.2: no run of deploy-backends in staging has deployed it"}},
		{Header: "This run needs a run of backup-db in prod that succeeded in the last 1h (requires): there is none."},
	}}
	want := "No longer allowed by requires: billing 1.4.2: run #790 in stg-01 was restored by run #795; api 1.4.2: no run of deploy-backends in staging has deployed it; " +
		"This run needs a run of backup-db in prod that succeeded in the last 1h (requires): there is none."
	if got := requiresReason(err); got != want {
		t.Errorf("reason = %q, want %q", got, want)
	}
}

func TestPrefixRequiresPutsTheJobOnEveryLine(t *testing.T) {
	err := &RequiresError{Unmet: []RequiresUnmet{{Entry: 3, Header: stagingHeader, Items: []string{"api 1.4.2: no run of deploy-backends in staging has deployed it"}}}}
	got := prefixRequires(err, "job deploy-frontends (step deploy-frontends): ")
	want := []string{"job deploy-frontends (step deploy-frontends): " + stagingHeader, "job deploy-frontends (step deploy-frontends): api 1.4.2: no run of deploy-backends in staging has deployed it"}
	if !reflect.DeepEqual(got.Lines(), want) || got.Unmet[0].Entry != 3 {
		t.Errorf("lines = %q", got.Lines())
	}
	if err.Unmet[0].Header != stagingHeader {
		t.Error("the original error was changed")
	}
}
