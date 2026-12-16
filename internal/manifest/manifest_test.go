package manifest

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"
)

func sampleManifest() Manifest {
	return Manifest{
		RunID:           7,
		Environment:     "prod",
		Label:           "Production",
		AWSAccount:      "123456789012",
		InventoryCommit: "inv111",
		JobCommit:       "job222",
		Services: []Service{
			{
				Name: "web", Group: "g1", Version: "1.2.3", ImageDigest: "sha256:aaa",
				ECSService: "arn:aws:ecs:eu-west-1:123456789012:service/c/web", ECRRepository: "web",
				PreviousTaskDefinition: "arn:aws:ecs:eu-west-1:123456789012:task-definition/web:4",
				Config: []ConfigItem{
					{Kind: "env", Name: "app", Destination: "s3://b/app.env", SHA256: "e1", ArtifactKey: "art/e1", PreviousArtifactKey: "art/e0", Change: "changed"},
					{Kind: "toml", Name: "cfg", Destination: "s3://b/cfg.toml", SHA256: "t1", ArtifactKey: "art/t1"},
				},
			},
			{
				Name: "api", Group: "g1", Version: "2.0.0", ImageDigest: "sha256:bbb",
				ECSService:             "arn:aws:ecs:eu-west-1:123456789012:service/c/api",
				PreviousTaskDefinition: "arn:aws:ecs:eu-west-1:123456789012:task-definition/api:9",
			},
		},
		Checks: []Check{
			{Name: "digest", Service: "web", Status: "passed"},
			{Name: "tags", Service: "api", Status: "failed", Detail: "missing"},
			{Name: "kms", Service: "api", Status: "not_verified"},
		},
	}
}

func TestIdentityStableAcrossOrderingAndRuns(t *testing.T) {
	a := sampleManifest()
	b := sampleManifest()
	b.Services[0], b.Services[1] = b.Services[1], b.Services[0]

	first := Identity(a)
	if len(first) != 64 {
		t.Fatalf("identity %q is not a sha256 hex string", first)
	}
	for i := 0; i < 5; i++ {
		if got := Identity(a); got != first {
			t.Fatalf("run %d: identity changed: %s != %s", i, got, first)
		}
	}
	if got := Identity(b); got != first {
		t.Fatalf("service order changed identity: %s != %s", got, first)
	}
	if a.Services[0].Name != "web" {
		t.Fatal("Identity must not reorder the caller's services")
	}
}

func TestIdentityChangesWithDigestCommitOrChecksum(t *testing.T) {
	base := Identity(sampleManifest())
	cases := map[string]func(m *Manifest){
		"image digest":       func(m *Manifest) { m.Services[0].ImageDigest = "sha256:zzz" },
		"version":            func(m *Manifest) { m.Services[0].Version = "9.9.9" },
		"inventory commit":   func(m *Manifest) { m.InventoryCommit = "other" },
		"job commit":         func(m *Manifest) { m.JobCommit = "other" },
		"environment":        func(m *Manifest) { m.Environment = "stage" },
		"account":            func(m *Manifest) { m.AWSAccount = "999999999999" },
		"ecs service":        func(m *Manifest) { m.Services[1].ECSService = "other" },
		"previous task def":  func(m *Manifest) { m.Services[1].PreviousTaskDefinition = "other:1" },
		"config checksum":    func(m *Manifest) { m.Services[0].Config[0].SHA256 = "changed" },
		"config destination": func(m *Manifest) { m.Services[0].Config[1].Destination = "s3://b/x.toml" },
		"config name":        func(m *Manifest) { m.Services[0].Config[1].Name = "other" },
		"config kind":        func(m *Manifest) { m.Services[0].Config[1].Kind = "env" },
		"service name":       func(m *Manifest) { m.Services[1].Name = "zzz" },
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			m := sampleManifest()
			mutate(&m)
			if Identity(m) == base {
				t.Fatalf("changing %s did not change the identity", name)
			}
		})
	}
}

func TestRedactedDropsArtifactKeys(t *testing.T) {
	m := sampleManifest()
	r := m.Redacted()
	raw, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{"art/e1", "art/e0", "art/t1"} {
		if strings.Contains(string(raw), secret) {
			t.Fatalf("redacted manifest still contains %q", secret)
		}
	}
	if r.Services[0].Config[0].SHA256 != "e1" || r.Services[0].Config[0].Name != "app" {
		t.Fatal("redaction removed fields other than artifact keys")
	}
	if m.Services[0].Config[0].ArtifactKey != "art/e1" || m.Services[0].Config[0].PreviousArtifactKey != "art/e0" {
		t.Fatal("Redacted mutated the original manifest")
	}
}

func TestFailed(t *testing.T) {
	failed := sampleManifest().Failed()
	if len(failed) != 1 || failed[0].Name != "tags" {
		t.Fatalf("Failed() = %+v, want only the failed check", failed)
	}
}

// Pinned before the restore fields existed: a deploy manifest's identity must not move.
const deployIdentityBeforeRestoreFields = "99d475132efe5bbd64bb3ae2e28d02a9c66c909ea0390738ba71f73b3dc6148a"

func TestIdentityChangesWhenAnApprovedFieldChanges(t *testing.T) {
	const task3 = "arn:aws:ecs:eu-west-1:123456789012:task-definition/web:3"
	const task2 = "arn:aws:ecs:eu-west-1:123456789012:task-definition/web:2"
	withTarget := func(task string) Manifest {
		m := sampleManifest()
		m.Services[0].TargetTaskDefinition = task
		return m
	}
	withDeployStrategy := func(strategy string) Manifest {
		m := sampleManifest()
		m.Services[0].DeployStrategy = strategy
		return m
	}
	withNotRestored := sampleManifest()
	withNotRestored.Services[0].Config[0].NotRestored = "file changed since the source run"
	allowFailure := func(allow bool) Manifest {
		step := StepPlan{Name: "warm", Use: "verify", URL: "https://x.example.com/", AllowFailure: allow}
		return Manifest{Environment: "dev", AWSAccount: "1", Services: []Service{{Name: "site", Steps: []StepPlan{step}}}}
	}
	httpStep := func(mutate func(*StepPlan)) Manifest {
		step := StepPlan{Name: "notify", Use: "http-request", Method: "POST", URL: "https://status.example.com/hook", Headers: map[string]string{"X-Env": "dev"}, Body: `{"ok":true}`, ExpectStatus: 200}
		mutate(&step)
		return Manifest{RunID: 1, Environment: "dev", Services: []Service{{Name: "api", Steps: []StepPlan{step}}}}
	}
	cases := []struct {
		name          string
		before, after Manifest
	}{
		{"target task definition set", sampleManifest(), withTarget(task3)},
		{"target task definition set to another version", sampleManifest(), withTarget(task2)},
		{"target task definition changed between versions", withTarget(task3), withTarget(task2)},
		{"deploy strategy set", sampleManifest(), withDeployStrategy("blue-green")},
		{"not_restored set", sampleManifest(), withNotRestored},
		{"allow failure of a step", allowFailure(false), allowFailure(true)},
		{"HTTP method", httpStep(func(*StepPlan) {}), httpStep(func(s *StepPlan) { s.Method = "PUT" })},
		{"HTTP header value", httpStep(func(*StepPlan) {}), httpStep(func(s *StepPlan) { s.Headers = map[string]string{"X-Env": "prod"} })},
		{"HTTP extra header", httpStep(func(*StepPlan) {}), httpStep(func(s *StepPlan) { s.Headers = map[string]string{"X-Env": "dev", "X-A": "b"} })},
		{"HTTP body", httpStep(func(*StepPlan) {}), httpStep(func(s *StepPlan) { s.Body = `{"ok":false}` })},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if Identity(tc.before) == Identity(tc.after) {
				t.Errorf("%s did not change the identity: an approver approves what is sent", tc.name)
			}
		})
	}
}

func TestRestoreFieldsRoundTripJSON(t *testing.T) {
	restore := sampleManifest()
	restore.RestoreOf = 5
	restore.Services[0].TargetTaskDefinition = "arn:aws:ecs:eu-west-1:123456789012:task-definition/web:3"
	restore.Services[0].Config[0].NotRestored = "file changed since the source run"

	raw, err := json.Marshal(restore)
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{`"restore_of":`, `"target_task_definition":`, `"not_restored":`} {
		if !strings.Contains(string(raw), key) {
			t.Fatalf("marshaled restore manifest lacks %s: %s", key, raw)
		}
	}
	var back Manifest
	if err := json.Unmarshal(raw, &back); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(back, restore) {
		t.Fatalf("round trip changed the manifest:\n got %+v\nwant %+v", back, restore)
	}

	deploy, err := json.Marshal(sampleManifest())
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"restore_of", "target_task_definition", "not_restored"} {
		if strings.Contains(string(deploy), key) {
			t.Fatalf("deploy manifest JSON contains %s: %s", key, deploy)
		}
	}
}

// A manifest stored before KeyDiff.Hidden existed keeps its identity, and
// encoding it again adds no hidden field.
func TestManifestIdentityUnchangedForExistingManifests(t *testing.T) {
	stored := sampleManifest()
	stored.Services[0].Config[0].Keys = &KeyDiff{Added: []string{"A"}, Removed: []string{}, Changed: []string{}}
	raw, err := json.Marshal(stored)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "hidden") {
		t.Fatalf("a zero Hidden must not be encoded: %s", raw)
	}
	var decoded Manifest
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatal(err)
	}
	if got := Identity(decoded); got != deployIdentityBeforeRestoreFields {
		t.Fatalf("identity of a stored manifest moved: got %s, want %s", got, deployIdentityBeforeRestoreFields)
	}
	decoded.Services[0].Config[0].Keys.Hidden = 3
	if got := Identity(decoded); got != deployIdentityBeforeRestoreFields {
		t.Fatalf("hidden count changed the identity: %s", got)
	}
}

func TestIdentityIncludesResolvedStepsOnlyWhenThereAreAny(t *testing.T) {
	base := Manifest{Environment: "dev", AWSAccount: "111111111111", Services: []Service{{Name: "site"}}}
	plain := Identity(base)

	withSteps := base
	withSteps.Services = []Service{{Name: "site", Steps: []StepPlan{{
		Name: "pull", Use: "s3-action", Do: "get", From: "s3://b/k", FromAccount: "111111111111", To: "in",
		Source: &PinnedSource{Count: 1, TotalSize: 5, Objects: []PinnedObject{{Key: "k", ETag: "e1", Size: 5}}},
	}}}}
	if Identity(withSteps) == plain {
		t.Fatal("the resolved steps are what an approver approves: they must change the identity")
	}

	changed := withSteps
	changed.Services = []Service{{Name: "site", Steps: []StepPlan{withSteps.Services[0].Steps[0]}}}
	changed.Services[0].Steps[0].Source = &PinnedSource{Count: 1, TotalSize: 5, Objects: []PinnedObject{{Key: "k", ETag: "e2", Size: 5}}}
	if Identity(changed) == Identity(withSteps) {
		t.Error("a pinned object that changed must change the identity")
	}

	empty := base
	empty.Services = []Service{{Name: "site", Steps: []StepPlan{}}}
	if Identity(empty) != plain {
		t.Error("an empty list of steps must not change the identity of an existing plan")
	}
}

func taggedManifest(mutate func(*StepPlan)) Manifest {
	min, max, desired := int32(1), int32(4), int32(2)
	step := StepPlan{
		Name: "stop-box", Use: "ec2-action", Do: "stop", Region: "eu-central-1", Tags: map[string]string{"Role": "jump"},
		Instances: []PinnedInstance{{ID: "i-1", Name: "jump-1", State: "running"}},
		Groups: []PinnedGroup{{Name: "workers", Min: 1, Max: 4, Desired: 2,
			Recorded: &GroupSizes{Min: &min, Max: &max, Desired: &desired}, Refreshing: true}},
		Set: &GroupSizes{Min: &min}, Count: 2,
	}
	mutate(&step)
	return Manifest{Environment: "dev", AWSAccount: "1", Services: []Service{{Name: "jump", Steps: []StepPlan{step}}}}
}

// Live state a plan saw (instances, group sizes, what SSM reported) and the
// log groups a task definition supplied are re-read when the leg starts, so they
// are not part of the identity; the fields an approver approves are.
func TestIdentityFollowsOnlyWhatIsApproved(t *testing.T) {
	base := taggedManifest(func(*StepPlan) {})
	sampleChanged := sampleManifest()
	sampleChanged.RunID = 99
	sampleChanged.Label = "renamed"
	sampleChanged.Checks = nil
	sampleChanged.Services[0].Config[0].ArtifactKey = "different"
	sampleChanged.Services[0].Config[0].PreviousArtifactKey = ""
	sampleChanged.Services[0].Config[0].Change = "new"
	sampleChanged.Services[0].Config[0].Keys = &KeyDiff{Added: []string{"A"}}
	sampleChanged.Services[0].PreviousVersion = "0.0.1"
	sampleChanged.ID = "something"
	a, b := LogGroup{Group: "/ecs/api", Region: "eu-west-1"}, LogGroup{Group: "/ecs/other", Region: "eu-west-1"}

	cases := []struct {
		name          string
		before, after Manifest
		same          bool
	}{
		{"checks, run, label, artifact keys and other ignored fields", sampleManifest(), sampleChanged, true},
		{"instance state", base, taggedManifest(func(s *StepPlan) { s.Instances[0].State = "stopped" }), true},
		{"instance name", base, taggedManifest(func(s *StepPlan) { s.Instances[0].Name = "renamed" }), true},
		{"group sizes", base, taggedManifest(func(s *StepPlan) { s.Groups[0].Min, s.Groups[0].Max, s.Groups[0].Desired = 0, 9, 9 }), true},
		{"recorded group sizes", base, taggedManifest(func(s *StepPlan) { s.Groups[0].Recorded = nil }), true},
		{"refreshing", base, taggedManifest(func(s *StepPlan) { s.Groups[0].Refreshing = false }), true},
		{"platform and ping status", base, taggedManifest(func(s *StepPlan) {
			s.Instances[0].Platform = "Linux"
			s.Instances[0].PingStatus = "Online"
		}), true},
		{"log group seen in a task definition", logCheckManifest(true, a), logCheckManifest(true, b), true},
		{"instance id", base, taggedManifest(func(s *StepPlan) { s.Instances[0].ID = "i-2" }), false},
		{"group name", base, taggedManifest(func(s *StepPlan) { s.Groups[0].Name = "other" }), false},
		{"set", base, taggedManifest(func(s *StepPlan) { v := int32(3); s.Set = &GroupSizes{Min: &v} }), false},
		{"count", base, taggedManifest(func(s *StepPlan) { s.Count = 3 }), false},
		{"do", base, taggedManifest(func(s *StepPlan) { s.Do = "start" }), false},
		{"region", base, taggedManifest(func(s *StepPlan) { s.Region = "eu-west-1" }), false},
		{"tags", base, taggedManifest(func(s *StepPlan) { s.Tags = map[string]string{"Role": "other"} }), false},
		{"pinned log group of a logs block", logCheckManifest(false, a), logCheckManifest(false, b), false},
		{"where the log groups come from", logCheckManifest(true, a), logCheckManifest(false, a), false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if same := Identity(tc.before) == Identity(tc.after); same != tc.same {
				t.Errorf("identities equal = %v, want %v", same, tc.same)
			}
		})
	}
}

func TestIdentityKeepsShellEnvConcurrencyTimeout(t *testing.T) {
	base := Identity(taggedManifest(func(s *StepPlan) { s.Use = "ssm-command" }))
	different := map[string]func(*StepPlan){
		"shell":           func(s *StepPlan) { s.Shell = "uptime" },
		"env":             func(s *StepPlan) { s.Env = map[string]string{"A": "1"} },
		"max concurrency": func(s *StepPlan) { s.MaxConcurrency = 2 },
		"command timeout": func(s *StepPlan) { s.CommandTimeout = 5 * time.Minute },
	}
	for name, mutate := range different {
		got := Identity(taggedManifest(func(s *StepPlan) { s.Use = "ssm-command"; mutate(s) }))
		if got == base {
			t.Errorf("%s did not change the identity", name)
		}
	}
}

func TestIdentityDoesNotChangeTheManifestItWasGiven(t *testing.T) {
	m := taggedManifest(func(*StepPlan) {})
	Identity(m)
	if m.Services[0].Steps[0].Instances[0].State != "running" || m.Services[0].Steps[0].Groups[0].Desired != 2 || !m.Services[0].Steps[0].Groups[0].Refreshing {
		t.Error("Identity changed the plan it hashed")
	}
}

func logCheckManifest(fromTaskDefinition bool, groups ...LogGroup) Manifest {
	step := StepPlan{Name: "watch", Use: "log-check", Pattern: "ERROR", MaxMatches: 5, Watch: 5 * time.Minute, LogGroups: groups, LogsFromTaskDefinition: fromTaskDefinition}
	return Manifest{Environment: "dev", AWSAccount: "1", Services: []Service{{Name: "api", Steps: []StepPlan{step}}}}
}

func TestWorkflowStepIdentityFollowsWhatIsSent(t *testing.T) {
	build := func(mutate func(*StepPlan)) Manifest {
		step := StepPlan{Name: "e2e", Use: "github-workflow", Repo: "example-org/e2e", Workflow: "smoke.yml", Ref: "main", Inputs: map[string]string{"env": "dev-1"}}
		mutate(&step)
		return Manifest{RunID: 1, Environment: "dev", Services: []Service{{Name: "api", Steps: []StepPlan{step}}}}
	}
	base := Identity(build(func(*StepPlan) {}))
	for name, mutate := range map[string]func(*StepPlan){
		"repo":     func(s *StepPlan) { s.Repo = "example-org/other" },
		"workflow": func(s *StepPlan) { s.Workflow = "full.yml" },
		"ref":      func(s *StepPlan) { s.Ref = "trunk" },
		"input":    func(s *StepPlan) { s.Inputs = map[string]string{"env": "prod-1"} },
		"extra":    func(s *StepPlan) { s.Inputs = map[string]string{"env": "dev-1", "x": "y"} },
	} {
		if Identity(build(mutate)) == base {
			t.Errorf("%s did not change the identity: an approver approves what is sent", name)
		}
	}
}

func TestAnEntrypointReachesTheAPIAndTheIdentity(t *testing.T) {
	plain := Manifest{Services: []Service{{Name: "web", Steps: []StepPlan{{Name: "migrate", Use: "ecs-run-task", Command: []string{"run"}}}}}}
	changed := Manifest{Services: []Service{{Name: "web", Steps: []StepPlan{{Name: "migrate", Use: "ecs-run-task", Command: []string{"run"}, Entrypoint: []string{"poetry"}}}}}}
	raw, err := json.Marshal(changed.Services[0].Steps[0])
	if err != nil || !strings.Contains(string(raw), `"entrypoint":["poetry"]`) {
		t.Errorf("json = %s, %v", raw, err)
	}
	if raw, _ := json.Marshal(plain.Services[0].Steps[0]); strings.Contains(string(raw), "entrypoint") {
		t.Errorf("a step without entrypoint carries one: %s", raw)
	}
	if Identity(plain) == Identity(changed) {
		t.Error("an entrypoint does not change the identity an approver approves")
	}
}

func databaseManifest(mutate func(*StepPlan)) Manifest {
	step := StepPlan{
		Name: "stop-databases", Use: "rds-action", Do: "stop", Region: "eu-central-1", Tags: map[string]string{"Role": "orders-db"},
		Databases: []PinnedDatabase{{
			ID: "orders", Kind: DatabaseCluster, Engine: "aurora-postgresql", EngineMode: "provisioned", State: "available",
			Members: []string{"orders-1", "orders-2"}, ReadReplica: true, Snapshot: "yumdrake-7-orders", Snapshots: 3,
		}},
		LeftOut: []LeftOutMember{{ID: "orders-1", Cluster: "orders"}},
	}
	mutate(&step)
	return Manifest{Environment: "dev", AWSAccount: "1", Services: []Service{{Name: "orders", Steps: []StepPlan{step}}}}
}

func TestOnlyTheIdAndKindOfAPinnedDatabaseArePartOfTheIdentity(t *testing.T) {
	base := Identity(databaseManifest(func(*StepPlan) {}))
	same := map[string]func(*StepPlan){
		"engine":       func(s *StepPlan) { s.Databases[0].Engine = "aurora-mysql" },
		"engine mode":  func(s *StepPlan) { s.Databases[0].EngineMode = "serverless" },
		"state":        func(s *StepPlan) { s.Databases[0].State = "stopped" },
		"members":      func(s *StepPlan) { s.Databases[0].Members = nil },
		"read replica": func(s *StepPlan) { s.Databases[0].ReadReplica = false },
		"snapshot":     func(s *StepPlan) { s.Databases[0].Snapshot = "" },
		"snapshots":    func(s *StepPlan) { s.Databases[0].Snapshots = 0 },
		"left out":     func(s *StepPlan) { s.LeftOut = nil },
	}
	for name, mutate := range same {
		if got := Identity(databaseManifest(mutate)); got != base {
			t.Errorf("%s changed the identity", name)
		}
	}
	different := map[string]func(*StepPlan){
		"id":     func(s *StepPlan) { s.Databases[0].ID = "billing" },
		"kind":   func(s *StepPlan) { s.Databases[0].Kind = DatabaseInstance },
		"added":  func(s *StepPlan) { s.Databases = append(s.Databases, PinnedDatabase{ID: "x", Kind: DatabaseInstance}) },
		"do":     func(s *StepPlan) { s.Do = "start" },
		"region": func(s *StepPlan) { s.Region = "eu-west-1" },
		"tags":   func(s *StepPlan) { s.Tags = map[string]string{"Role": "other"} },
	}
	for name, mutate := range different {
		if got := Identity(databaseManifest(mutate)); got == base {
			t.Errorf("%s did not change the identity", name)
		}
	}
}

func TestStepPlanOfFindsAStepOfAService(t *testing.T) {
	m := databaseManifest(func(*StepPlan) {})
	data, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	got, ok := StepPlanOf(data, "orders", "stop-databases")
	if !ok || got.Use != "rds-action" || got.Do != "stop" || len(got.Databases) != 1 || got.Databases[0].Kind != DatabaseCluster || len(got.LeftOut) != 1 {
		t.Fatalf("StepPlanOf = %+v, %v", got, ok)
	}
	for _, miss := range [][2]string{{"orders", "nope"}, {"other", "stop-databases"}} {
		if _, ok := StepPlanOf(data, miss[0], miss[1]); ok {
			t.Errorf("StepPlanOf(%q, %q) found a step", miss[0], miss[1])
		}
	}
	if _, ok := StepPlanOf([]byte("not json"), "orders", "stop-databases"); ok {
		t.Error("StepPlanOf accepted text that is not JSON")
	}
}

func TestIdentityChangesWithTheBatchOfAStepButNotWithoutOne(t *testing.T) {
	step := StepPlan{Name: "deploy", Use: "ecs-deploy"}
	manifestOf := func(s StepPlan) Manifest {
		return Manifest{Environment: "dev", AWSAccount: "1", Services: []Service{{Name: "site", Steps: []StepPlan{s}}}}
	}
	raw, err := json.Marshal(step)
	if err != nil || strings.Contains(string(raw), "batch") {
		t.Fatalf("a step without batch carries one (old manifests keep their id): %s, %v", raw, err)
	}
	base := Identity(manifestOf(step))
	for name, batch := range map[string]*PlannedBatch{
		"size": {Size: 2},
		"wait": {Size: 2, Wait: time.Minute},
	} {
		batched := step
		batched.Batch = batch
		if Identity(manifestOf(batched)) == base {
			t.Errorf("%s: how a step rolls out is what an approver approves: it must change the identity", name)
		}
	}
	two, three := step, step
	two.Batch, three.Batch = &PlannedBatch{Size: 2}, &PlannedBatch{Size: 3}
	if Identity(manifestOf(two)) == Identity(manifestOf(three)) {
		t.Error("a different batch size has the same identity")
	}
}

// An approval binds the config branch only when the user chose it: the branch
// of an unchosen file follows the version and is already pinned by the
// checksum, so a plan made before the override existed keeps its identity.
func TestIdentityBindsTheConfigBranchOnlyWhenChosen(t *testing.T) {
	base := sampleManifest()
	base.Services[0].Config[0].Branch = "1.2.3"
	derived := Identity(base)
	if derived != Identity(sampleManifest()) {
		t.Fatal("the derived branch of a file must not change the identity")
	}

	chosen := sampleManifest()
	chosen.Services[0].Config[0].Branch, chosen.Services[0].Config[0].BranchChosen = "hotfix", true
	other := sampleManifest()
	other.Services[0].Config[0].Branch, other.Services[0].Config[0].BranchChosen = "release", true
	if Identity(chosen) == derived {
		t.Error("a chosen branch must change the identity")
	}
	if Identity(chosen) == Identity(other) {
		t.Error("two plans that differ only in the chosen branch must have different identities")
	}
}
