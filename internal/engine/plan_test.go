package engine

import (
	"encoding/json"
	"fmt"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/rcss-labs/yumdrake/internal/spec"
)

const testAccount = "123456789012"

func ecsARN(name string) string {
	return fmt.Sprintf("arn:aws:ecs:eu-west-1:%s:service/cluster/%s", testAccount, name)
}

// fixture: group "api" has 4 services, group "workers" has 3; each group has 2 steps.
// "migrate" (api) is needed by "deploy-api"; "deploy-workers" needs "deploy-api".
func fixture() (spec.Job, spec.Inventory) {
	inv := spec.Inventory{
		Environments: []spec.Environment{
			{Name: "staging", Label: "nonprod", AWSAccount: testAccount},
			{Name: "prod", Label: "prod", AWSAccount: testAccount},
		},
		Services: map[string]spec.Service{},
	}
	add := func(name string, envs ...string) {
		service := spec.Service{Name: name, Environments: map[string]spec.ServiceEnv{}}
		for _, env := range envs {
			service.Environments[env] = spec.ServiceEnv{
				ECSService: ecsARN(name + "-" + env),
				EnvFiles:   []spec.EnvFile{{Name: "env", Destination: "s3://cfg/" + env + "/" + name + ".env"}},
				Tomls:      []spec.Toml{{Name: "app", Destination: "s3://cfg/" + env + "/" + name + ".toml"}},
			}
		}
		inv.Services[name] = service
	}
	for _, name := range []string{"a1", "a2", "a3", "a4", "w1", "w2", "w3"} {
		add(name, "staging", "prod")
	}
	add("a5", "prod") // listed in group api but absent from staging

	job := spec.Job{
		ID:     "release",
		Labels: []string{"nonprod"},
		Groups: []spec.Group{
			{ID: "api", Services: []string{"a1", "a2", "a3", "a4", "a5"}},
			{ID: "workers", Services: []string{"w1", "w2", "w3"}},
		},
		Steps: []spec.Step{
			{Name: "migrate", Use: "copy-config", Group: "api"},
			{Name: "deploy-api", Use: "ecs-deploy", Group: "api", MaxParallel: 2, Needs: []spec.Need{{Step: "migrate", Scope: "service"}}},
			{Name: "config-workers", Use: "copy-config", Group: "workers"},
			{Name: "deploy-workers", Use: "ecs-deploy", Group: "workers",
				Needs: []spec.Need{{Step: "deploy-api", Scope: "step"}, {Step: "config-workers", Scope: "service"}}},
		},
	}
	return job, inv
}

func fullSelection() Selection {
	return Selection{
		"api":     {Version: "1.0.0", Services: map[string]string{"a1": "", "a2": "", "a3": "", "a4": ""}},
		"workers": {Version: "2.0.0", Services: map[string]string{"w1": "", "w2": "", "w3": ""}},
	}
}

func problemMessages(problems spec.Problems) string {
	messages := make([]string, len(problems))
	for i, p := range problems {
		messages[i] = p.Message
	}
	return strings.Join(messages, "\n")
}

func TestBuildFullSelection(t *testing.T) {
	job, inv := fixture()
	built, problems := Build(job, inv, "staging", fullSelection())
	if len(problems) != 0 {
		t.Fatalf("unexpected problems: %v", problems)
	}
	if len(built.Steps) != 4 {
		t.Fatalf("steps = %d, want 4", len(built.Steps))
	}
	if len(built.Legs) != 15 {
		t.Fatalf("legs = %d, want 14 step legs + 1 resolve leg", len(built.Legs))
	}

	resolve := built.Legs[0]
	if resolve.Kind != "resolve" || resolve.State != "queued" || resolve.StepID != nil {
		t.Errorf("first leg = %+v, want a queued resolve leg without a step", resolve)
	}

	perService := map[string]int{}
	for _, leg := range built.Legs[1:] {
		if leg.Kind != "step" || leg.State != "pending" || leg.StepID == nil {
			t.Fatalf("leg = %+v, want a pending step leg with a step index", leg)
		}
		step := built.Steps[*leg.StepID]
		wantVersion := "1.0.0"
		if step.GroupID == "workers" {
			wantVersion = "2.0.0"
		}
		if leg.Version != wantVersion {
			t.Errorf("leg %s/%s version = %q, want %q", step.Name, leg.Service, leg.Version, wantVersion)
		}
		if (step.GroupID == "api") != strings.HasPrefix(leg.Service, "a") {
			t.Errorf("leg of step %s (group %s) has service %s", step.Name, step.GroupID, leg.Service)
		}
		perService[step.Name]++
	}
	want := map[string]int{"migrate": 4, "deploy-api": 4, "config-workers": 3, "deploy-workers": 3}
	for name, count := range want {
		if perService[name] != count {
			t.Errorf("step %s has %d legs, want %d", name, perService[name], count)
		}
	}

	for i, step := range built.Steps {
		if step.Position != i {
			t.Errorf("step %s position = %d, want %d", step.Name, step.Position, i)
		}
	}
	if built.Steps[1].MaxParallel != 2 || built.Steps[1].Use != "ecs-deploy" {
		t.Errorf("step copy = %+v", built.Steps[1])
	}
	var needs []spec.Need
	if err := json.Unmarshal(built.Steps[3].Needs, &needs); err != nil || len(needs) != 2 {
		t.Fatalf("deploy-workers needs = %s (%v), want 2 entries", built.Steps[3].Needs, err)
	}

	// 7 ECS ARNs, plus an env file and a toml destination per service.
	var wantResources []string
	for _, name := range []string{"a1", "a2", "a3", "a4", "w1", "w2", "w3"} {
		wantResources = append(wantResources,
			ecsARN(name+"-staging"),
			"s3://cfg/staging/"+name+".env",
			"s3://cfg/staging/"+name+".toml")
	}
	sort.Strings(wantResources)
	if !slices.Equal(built.Resources, wantResources) {
		t.Errorf("resources = %v, want %v", built.Resources, wantResources)
	}
}

func TestBuildPerServiceVersionOverride(t *testing.T) {
	job, inv := fixture()
	sel := fullSelection()
	sel["api"].Services["a2"] = "1.5.0"
	built, problems := Build(job, inv, "staging", sel)
	if len(problems) != 0 {
		t.Fatalf("unexpected problems: %v", problems)
	}
	for _, leg := range built.Legs[1:] {
		want := "1.0.0"
		switch {
		case leg.Service == "a2":
			want = "1.5.0"
		case strings.HasPrefix(leg.Service, "w"):
			want = "2.0.0"
		}
		if leg.Version != want {
			t.Errorf("service %s version = %q, want %q", leg.Service, leg.Version, want)
		}
	}
}

func TestBuildPartialSelectionDropsEmptyStepsAndTheirNeeds(t *testing.T) {
	job, inv := fixture()
	sel := Selection{"workers": {Version: "2.0.0", Services: map[string]string{"w2": ""}}}
	built, problems := Build(job, inv, "staging", sel)
	if len(problems) != 0 {
		t.Fatalf("unexpected problems: %v", problems)
	}
	if len(built.Steps) != 2 || built.Steps[0].Name != "config-workers" || built.Steps[1].Name != "deploy-workers" {
		t.Fatalf("steps = %+v, want only the workers steps", built.Steps)
	}
	if len(built.Legs) != 3 {
		t.Fatalf("legs = %d, want resolve + 2 step legs", len(built.Legs))
	}
	var needs []spec.Need
	if err := json.Unmarshal(built.Steps[1].Needs, &needs); err != nil {
		t.Fatal(err)
	}
	if len(needs) != 1 || needs[0].Step != "config-workers" {
		t.Errorf("deploy-workers needs = %+v, want only config-workers (deploy-api was dropped)", needs)
	}
	if string(built.Steps[0].Needs) != "[]" {
		t.Errorf("step with no needs = %s, want []", built.Steps[0].Needs)
	}
	for _, leg := range built.Legs[1:] {
		if leg.Service != "w2" || *leg.StepID > 1 {
			t.Errorf("unexpected leg %+v", leg)
		}
	}
	wantResources := []string{ecsARN("w2-staging"), "s3://cfg/staging/w2.env", "s3://cfg/staging/w2.toml"}
	if !slices.Equal(built.Resources, wantResources) {
		t.Errorf("resources = %v, want %v", built.Resources, wantResources)
	}
}

// A selected service missing from the environment is reported as a problem, not skipped.
func TestBuildSkipsServiceNotInEnvironmentAsProblem(t *testing.T) {
	job, inv := fixture()
	sel := Selection{"api": {Version: "1.0.0", Services: map[string]string{"a1": "", "a5": ""}}}
	_, problems := Build(job, inv, "staging", sel)
	if len(problems) != 1 || !strings.Contains(problems[0].Message, "a5") || !strings.Contains(problems[0].Message, "staging") {
		t.Fatalf("problems = %v, want one problem naming a5 and staging", problems)
	}
}

func TestBuildRejections(t *testing.T) {
	tests := []struct {
		name string
		env  string
		sel  func() Selection
		want string
	}{
		{"unknown environment", "nowhere", fullSelection, `environment "nowhere"`},
		{"label not permitted by the job", "prod", fullSelection, `label "prod"`},
		{"unknown group", "staging", func() Selection {
			return Selection{"ghosts": {Version: "1", Services: map[string]string{"a1": ""}}}
		}, `group "ghosts"`},
		{"service not in group", "staging", func() Selection {
			return Selection{"api": {Version: "1", Services: map[string]string{"w1": ""}}}
		}, `service "w1" is not in group "api"`},
		{"nothing selected", "staging", func() Selection { return Selection{} }, "no service is selected"},
		{"group selected without services", "staging", func() Selection {
			return Selection{"api": {Version: "1"}}
		}, "no service is selected"},
		{"empty version", "staging", func() Selection {
			return Selection{"api": {Services: map[string]string{"a1": ""}}}
		}, `service "a1" has no version`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			job, inv := fixture()
			built, problems := Build(job, inv, tt.env, tt.sel())
			if len(problems) == 0 {
				t.Fatalf("no problems, want one containing %q", tt.want)
			}
			if !strings.Contains(problemMessages(problems), tt.want) {
				t.Errorf("problems = %q, want one containing %q", problemMessages(problems), tt.want)
			}
			if len(built.Legs) != 0 || len(built.Steps) != 0 {
				t.Errorf("a rejected selection returned a plan: %+v", built)
			}
		})
	}
}

func TestBuildLockResourcesAreUnique(t *testing.T) {
	job, inv := fixture()
	// Two selected services share an ECS service and an env file destination.
	shared := inv.Services["w1"].Environments["staging"]
	w2 := inv.Services["w2"]
	w2.Environments = map[string]spec.ServiceEnv{"staging": shared}
	inv.Services["w2"] = w2

	sel := Selection{"workers": {Version: "2.0.0", Services: map[string]string{"w1": "", "w2": ""}}}
	built, problems := Build(job, inv, "staging", sel)
	if len(problems) != 0 {
		t.Fatalf("unexpected problems: %v", problems)
	}
	want := []string{ecsARN("w1-staging"), "s3://cfg/staging/w1.env", "s3://cfg/staging/w1.toml"}
	if !slices.Equal(built.Resources, want) {
		t.Errorf("resources = %v, want each shared resource once: %v", built.Resources, want)
	}
}

// mixedFixture adds a version-less group "ops" (restart, then verify) to the
// deploy job of fixture.
func mixedFixture() (spec.Job, spec.Inventory) {
	job, inv := fixture()
	for _, name := range []string{"o1", "o2"} {
		inv.Services[name] = spec.Service{Name: name, Environments: map[string]spec.ServiceEnv{
			"staging": {ECSService: ecsARN(name + "-staging")},
		}}
	}
	job.Groups = append(job.Groups, spec.Group{ID: "ops", Services: []string{"o1", "o2"}})
	job.Steps = append(job.Steps,
		spec.Step{Name: "restart-ops", Use: "ecs-restart", Group: "ops"},
		spec.Step{Name: "check-ops", Use: "verify", Group: "ops", Needs: []spec.Need{{Step: "restart-ops", Scope: "service"}}},
	)
	return job, inv
}

func TestBuildVersionlessGroupHasLegsWithoutVersion(t *testing.T) {
	job, inv := mixedFixture()
	built, problems := Build(job, inv, "staging", Selection{"ops": {Services: map[string]string{"o1": "", "o2": ""}}})
	if len(problems) != 0 {
		t.Fatalf("unexpected problems: %v", problems)
	}
	if len(built.Steps) != 2 || len(built.Legs) != 1+4 {
		t.Fatalf("steps = %d, legs = %d, want 2 steps and 1 resolve + 4 step legs", len(built.Steps), len(built.Legs))
	}
	for _, leg := range built.Legs[1:] {
		if leg.Version != "" || leg.Kind != "step" {
			t.Errorf("leg = %+v, want a step leg without a version", leg)
		}
	}
	if !slices.Contains(built.Resources, ecsARN("o1-staging")) {
		t.Errorf("resources = %v, want the ECS service locked", built.Resources)
	}
}

func TestBuildMixedJobRequiresVersionOnlyForDeployGroup(t *testing.T) {
	job, inv := mixedFixture()
	sel := Selection{
		"workers": {Version: "2.0.0", Services: map[string]string{"w1": ""}},
		"ops":     {Services: map[string]string{"o1": ""}},
	}
	built, problems := Build(job, inv, "staging", sel)
	if len(problems) != 0 {
		t.Fatalf("unexpected problems: %v", problems)
	}
	versions := map[string]string{}
	for _, leg := range built.Legs[1:] {
		versions[leg.Service] = leg.Version
	}
	if versions["w1"] != "2.0.0" || versions["o1"] != "" {
		t.Errorf("versions = %v", versions)
	}

	sel["workers"] = GroupSelection{Services: map[string]string{"w1": ""}}
	if _, problems := Build(job, inv, "staging", sel); !strings.Contains(problemMessages(problems), `service "w1" has no version`) {
		t.Errorf("problems = %v, want the deploy group to still need a version", problems)
	}
}

func TestBuildGroupWithCopyConfigAndRestartStillNeedsVersion(t *testing.T) {
	job, inv := fixture()
	job.Steps = append(job.Steps, spec.Step{Name: "restart-api", Use: "ecs-restart", Group: "api"})
	_, problems := Build(job, inv, "staging", Selection{"api": {Services: map[string]string{"a1": ""}}})
	if !strings.Contains(problemMessages(problems), `service "a1" has no version`) {
		t.Errorf("problems = %v", problems)
	}
}

func TestBuildRejectsVersionForVersionlessGroup(t *testing.T) {
	job, inv := mixedFixture()
	for name, sel := range map[string]Selection{
		"group version":   {"ops": {Version: "1.0.0", Services: map[string]string{"o1": ""}}},
		"service version": {"ops": {Services: map[string]string{"o1": "1.0.0"}}},
	} {
		_, problems := Build(job, inv, "staging", sel)
		want := `group "ops" takes no version: none of its steps deploys a version`
		if !strings.Contains(problemMessages(problems), want) {
			t.Errorf("%s: problems = %v, want %q", name, problems, want)
		}
	}
}

func TestBuildRerunSelectionWithEmptyVersions(t *testing.T) {
	job, inv := mixedFixture()
	// A re-run feeds back the versions of the failed legs: "" for every service of a version-less group.
	sel := Selection{"ops": {Services: map[string]string{"o2": ""}}}
	built, problems := Build(job, inv, "staging", sel)
	if len(problems) != 0 {
		t.Fatalf("unexpected problems: %v", problems)
	}
	if len(built.Legs) != 1+2 {
		t.Errorf("legs = %d, want a resolve leg and one leg per step of o2", len(built.Legs))
	}
}

// frontendFixture: one service without ECS fields, with vars, in a job that
// reads a build bundle, builds, publishes and deletes.
func frontendFixture() (spec.Job, spec.Inventory) {
	inv := spec.Inventory{
		Environments: []spec.Environment{{Name: "staging", Label: "nonprod", AWSAccount: testAccount}},
		Services: map[string]spec.Service{"site": {Name: "site", Environments: map[string]spec.ServiceEnv{
			"staging": {
				Vars:  map[string]string{"bucket": "site-staging"},
				Tomls: []spec.Toml{{Name: "app", Source: "s3://cfg/app.toml", Destination: "s3://cfg/staging/site.toml", SourceAccount: "222222222222"}},
			},
		}}},
	}
	job := spec.Job{
		ID: "site", Labels: []string{"nonprod"},
		Groups: []spec.Group{{ID: "site", Services: []string{"site"}}},
		Steps: []spec.Step{
			{Name: "pull", Use: "s3-action", Do: "get", Group: "site", From: "s3://builds/{version}/site.zip", FromAccount: "333333333333", To: "in"},
			{Name: "publish", Use: "s3-publish", Group: "site", From: "in", To: "s3://{bucket}/live/", ToAccount: "444444444444", Needs: []spec.Need{{Step: "pull", Scope: "step"}}},
			{Name: "clean", Use: "s3-action", Do: "delete", Group: "site", Target: "s3://{bucket}/old/", Needs: []spec.Need{{Step: "publish", Scope: "step"}}},
		},
	}
	return job, inv
}

func TestBuildNonECSServiceLocksItsWritesAndNamesTheAccountsItNeeds(t *testing.T) {
	job, inv := frontendFixture()
	built, problems := Build(job, inv, "staging", Selection{"site": {Version: "1.2.3", Services: map[string]string{"site": ""}}})
	if len(problems) > 0 {
		t.Fatalf("problems: %v", problems)
	}
	want := []string{"s3://cfg/staging/site.toml", "s3://site-staging/live/", "s3://site-staging/old/"}
	if !slices.Equal(built.Resources, want) {
		t.Errorf("resources = %v, want %v", built.Resources, want)
	}
	for _, account := range []string{"222222222222", "333333333333", "444444444444"} {
		if built.Accounts[account] == "" {
			t.Errorf("account %s is not listed as needed: %v", account, built.Accounts)
		}
	}
	if _, own := built.Accounts[testAccount]; own {
		t.Errorf("the environment's own account is checked on its own: %v", built.Accounts)
	}
}

func TestBuildRefusesWriteTargetsWhereOneLiesInsideTheOther(t *testing.T) {
	job, inv := frontendFixture()
	// A publish into live/ would delete or overwrite what a put wrote below it,
	// and the locks, which compare whole strings, would not see the clash.
	job.Steps = append(job.Steps, spec.Step{Name: "note", Use: "s3-action", Do: "put", Group: "site", From: "in", To: "s3://{bucket}/live/notes/readme.txt", ToAccount: "444444444444"})
	_, problems := Build(job, inv, "staging", Selection{"site": {Version: "1.2.3", Services: map[string]string{"site": ""}}})
	if len(problems) != 1 || !strings.Contains(problems[0].Message, "s3://site-staging/live/") || !strings.Contains(problems[0].Message, "s3://site-staging/live/notes/readme.txt") {
		t.Errorf("problems = %v, want one that names both locations", problems)
	}
	// Side by side is fine.
	job.Steps[len(job.Steps)-1].To = "s3://{bucket}/livenotes/readme.txt"
	if _, problems := Build(job, inv, "staging", Selection{"site": {Version: "1.2.3", Services: map[string]string{"site": ""}}}); len(problems) > 0 {
		t.Errorf("problems = %v", problems)
	}
}

func TestBuildRefusesTwoWritersOfTheSameLocation(t *testing.T) {
	job, inv := frontendFixture()
	selection := Selection{"site": {Version: "1.2.3", Services: map[string]string{"site": ""}}}
	// A second step publishing to the same prefix would undo the first.
	job.Steps = append(job.Steps, spec.Step{Name: "again", Use: "s3-publish", Group: "site", From: "in", To: "s3://{bucket}/live/", ToAccount: "444444444444", Needs: []spec.Need{{Step: "pull", Scope: "step"}}})
	_, problems := Build(job, inv, "staging", selection)
	if len(problems) != 1 || !strings.Contains(problems[0].Message, "the run writes to s3://site-staging/live/ more than once (steps again, publish)") {
		t.Errorf("problems = %v, want one naming the location and both steps", problems)
	}
}

func TestBuildRefusesTwoServicesWritingTheSameLocation(t *testing.T) {
	job, inv := frontendFixture()
	inv.Services["site2"] = inv.Services["site"]
	job.Groups[0].Services = []string{"site", "site2"}
	_, problems := Build(job, inv, "staging", Selection{"site": {Version: "1.2.3", Services: map[string]string{"site": "", "site2": ""}}})
	if len(problems) == 0 || !strings.Contains(problemMessages(problems), "more than once") {
		t.Errorf("problems = %v, want a location written more than once", problems)
	}
}

func TestBuildVersionlessNonECSServiceNeedsNoVersion(t *testing.T) {
	job, inv := frontendFixture()
	job.Steps[0].From = "s3://builds/fixed/site.zip"
	built, problems := Build(job, inv, "staging", Selection{"site": {Services: map[string]string{"site": ""}}})
	if len(problems) > 0 {
		t.Fatalf("problems: %v", problems)
	}
	if len(built.Legs) != 1+3 {
		t.Errorf("legs = %d", len(built.Legs))
	}
}

func taggedFixture() (spec.Job, spec.Inventory) {
	inv := spec.Inventory{
		Environments: []spec.Environment{{Name: "dev", Label: "nonprod", AWSAccount: testAccount}},
		Services:     map[string]spec.Service{},
	}
	inv.Services["jump"] = spec.Service{Name: "jump", Environments: map[string]spec.ServiceEnv{"dev": {
		EC2: &spec.TagSelector{Region: "eu-central-1", Tags: map[string]string{"Role": "jump"}},
		ASG: &spec.TagSelector{Region: "eu-central-1", Tags: map[string]string{"Role": "workers"}},
	}}}
	inv.Services["api"] = spec.Service{Name: "api", Environments: map[string]spec.ServiceEnv{"dev": {ECSService: ecsARN("api-dev")}}}
	job := spec.Job{
		ID: "nightly", Labels: []string{"nonprod"},
		Groups: []spec.Group{{ID: "stack", Services: []string{"jump", "api"}}},
		Steps: []spec.Step{
			{Name: "stop-box", Use: "ec2-action", Do: "stop", Group: "stack"},
			{Name: "sleep", Use: "asg-action", Do: "stop", Group: "stack"},
			{Name: "restart", Use: "ecs-restart", Group: "stack", Needs: []spec.Need{{Step: "stop-box", Scope: "service"}}},
		},
	}
	return job, inv
}

func TestBuildTaggedActionsGetLegsOnlyForServicesWithTheBlockAndLockTheSelectors(t *testing.T) {
	job, inv := taggedFixture()
	built, problems := Build(job, inv, "dev", Selection{"stack": {Services: map[string]string{"jump": "", "api": ""}}})
	if len(problems) != 0 {
		t.Fatalf("problems: %v", problems)
	}
	legs := map[string][]string{}
	for _, leg := range built.Legs[1:] {
		step := built.Steps[*leg.StepID]
		legs[step.Name] = append(legs[step.Name], leg.Service)
	}
	if !slices.Equal(legs["stop-box"], []string{"jump"}) || !slices.Equal(legs["sleep"], []string{"jump"}) {
		t.Errorf("legs of the tagged steps = %v", legs)
	}
	// Review focus 5: the dependent step still has a leg for the service that has no stop-box leg.
	if !slices.Equal(legs["restart"], []string{"jump", "api"}) {
		t.Errorf("legs of restart = %v, want both services", legs["restart"])
	}
	wantLocks := []string{
		"asg:" + testAccount + ":eu-central-1:Role=workers",
		"ec2:" + testAccount + ":eu-central-1:Role=jump",
		ecsARN("api-dev"),
	}
	for _, lock := range wantLocks {
		if !slices.Contains(built.Resources, lock) {
			t.Errorf("resources %v lack %q", built.Resources, lock)
		}
	}
	if len(built.Resources) != 3 {
		t.Errorf("resources = %v", built.Resources)
	}
}

func TestBuildDropsATaggedStepWhenNoSelectedServiceHasTheBlock(t *testing.T) {
	job, inv := taggedFixture()
	built, problems := Build(job, inv, "dev", Selection{"stack": {Services: map[string]string{"api": ""}}})
	if len(problems) != 0 {
		t.Fatalf("problems: %v", problems)
	}
	if len(built.Steps) != 1 || built.Steps[0].Name != "restart" {
		t.Fatalf("steps = %+v, want only restart", built.Steps)
	}
	if string(built.Steps[0].Needs) != "[]" {
		t.Errorf("needs on the dropped step were kept: %s", built.Steps[0].Needs)
	}
	for _, lock := range built.Resources {
		if strings.HasPrefix(lock, "ec2:") || strings.HasPrefix(lock, "asg:") || strings.HasPrefix(lock, "rds:") {
			t.Errorf("unexpected lock %q", lock)
		}
	}
}

func rdsFixture(do string) (spec.Job, spec.Inventory) {
	inv := spec.Inventory{
		Environments: []spec.Environment{{Name: "dev", Label: "nonprod", AWSAccount: testAccount}},
		Services:     map[string]spec.Service{},
	}
	inv.Services["db"] = spec.Service{Name: "db", Environments: map[string]spec.ServiceEnv{"dev": {
		RDS: &spec.TagSelector{Region: "eu-central-1", Tags: map[string]string{"Role": "db"}},
	}}}
	inv.Services["api"] = spec.Service{Name: "api", Environments: map[string]spec.ServiceEnv{"dev": {ECSService: ecsARN("api-dev")}}}
	job := spec.Job{
		ID: "nightly", Labels: []string{"nonprod"},
		Groups: []spec.Group{{ID: "stack", Services: []string{"db", "api"}}},
		Steps:  []spec.Step{{Name: "db-step", Use: "rds-action", Do: do, Group: "stack"}},
	}
	return job, inv
}

func TestRDSActionLocksTheSelector(t *testing.T) {
	for _, do := range []string{"stop", "start", "reboot", "snapshot"} {
		t.Run(do, func(t *testing.T) {
			job, inv := rdsFixture(do)
			built, problems := Build(job, inv, "dev", Selection{"stack": {Services: map[string]string{"db": "", "api": ""}}})
			if len(problems) != 0 {
				t.Fatalf("problems: %v", problems)
			}
			want := "rds:" + testAccount + ":eu-central-1:Role=db"
			if !slices.Contains(built.Resources, want) {
				t.Errorf("resources %v lack %q", built.Resources, want)
			}
			for _, lock := range built.Resources {
				if strings.HasPrefix(lock, "rds:") && lock != want {
					t.Errorf("unexpected rds lock %q", lock)
				}
			}
		})
	}
}

func TestRDSActionTakesNoLockForAGroupWithoutTheBlock(t *testing.T) {
	job, inv := rdsFixture("stop")
	built, problems := Build(job, inv, "dev", Selection{"stack": {Services: map[string]string{"api": ""}}})
	if len(problems) != 0 {
		t.Fatalf("problems: %v", problems)
	}
	for _, lock := range built.Resources {
		if strings.HasPrefix(lock, "rds:") {
			t.Errorf("unexpected rds lock %q", lock)
		}
	}
}

func lambdaFixture() (spec.Job, spec.Inventory) {
	inv := spec.Inventory{
		Environments: []spec.Environment{{Name: "dev", Label: "nonprod", AWSAccount: testAccount}},
		Services:     map[string]spec.Service{},
	}
	inv.Services["orders"] = spec.Service{Name: "orders", Environments: map[string]spec.ServiceEnv{"dev": {
		Lambda: &spec.LambdaBlock{Function: "orders-handler-dev", Region: "eu-central-1"},
	}}}
	inv.Services["api"] = spec.Service{Name: "api", Environments: map[string]spec.ServiceEnv{"dev": {ECSService: ecsARN("api-dev")}}}
	job := spec.Job{
		ID: "fns", Labels: []string{"nonprod"},
		Groups: []spec.Group{{ID: "stack", Services: []string{"orders", "api"}}},
		Steps: []spec.Step{
			{Name: "deploy-fn", Use: "lambda-deploy", Group: "stack", From: "s3://builds/orders.zip"},
			{Name: "warm", Use: "lambda-invoke", Group: "stack", Needs: []spec.Need{{Step: "deploy-fn", Scope: "service"}}},
			{Name: "restart", Use: "ecs-restart", Group: "stack"},
		},
	}
	return job, inv
}

func TestBuildLambdaStepsGetLegsOnlyForServicesWithTheBlockAndADeployLocksTheFunction(t *testing.T) {
	job, inv := lambdaFixture()
	built, problems := Build(job, inv, "dev", Selection{"stack": {Services: map[string]string{"orders": "", "api": ""}}})
	if len(problems) != 0 {
		t.Fatalf("problems: %v", problems)
	}
	legs := map[string][]string{}
	for _, leg := range built.Legs[1:] {
		step := built.Steps[*leg.StepID]
		legs[step.Name] = append(legs[step.Name], leg.Service)
	}
	if !slices.Equal(legs["deploy-fn"], []string{"orders"}) || !slices.Equal(legs["warm"], []string{"orders"}) {
		t.Errorf("legs of the lambda steps = %v", legs)
	}
	lock := "lambda:" + testAccount + ":eu-central-1:orders-handler-dev"
	if !slices.Contains(built.Resources, lock) {
		t.Errorf("resources %v lack %q", built.Resources, lock)
	}
	if len(built.Resources) != 2 { // the function and the ECS service
		t.Errorf("resources = %v", built.Resources)
	}
}

func TestBuildAnInvokeAloneLocksNothing(t *testing.T) {
	job, inv := lambdaFixture()
	job.Steps = []spec.Step{{Name: "warm", Use: "lambda-invoke", Group: "stack"}}
	built, problems := Build(job, inv, "dev", Selection{"stack": {Services: map[string]string{"orders": ""}}})
	if len(problems) != 0 {
		t.Fatalf("problems: %v", problems)
	}
	for _, lock := range built.Resources {
		if strings.HasPrefix(lock, "lambda:") {
			t.Errorf("an invoke changes nothing Yumdrake knows of, but locked %q", lock)
		}
	}
}

// A step that runs only for services with its block is not worked out for the
// others: a var only the service with the block has must not fail the build.
func TestBuildDoesNotFillInAStepForAServiceItDoesNotRunFor(t *testing.T) {
	job, inv := lambdaFixture()
	orders := inv.Services["orders"].Environments["dev"]
	orders.Vars = map[string]string{"mode": "warm"}
	inv.Services["orders"] = spec.Service{Name: "orders", Environments: map[string]spec.ServiceEnv{"dev": orders}}
	job.Steps = []spec.Step{{Name: "warm", Use: "lambda-invoke", Group: "stack", Payload: `{"mode": "{mode}"}`}}
	_, problems := Build(job, inv, "dev", Selection{"stack": {Services: map[string]string{"orders": "", "api": ""}}})
	if len(problems) != 0 {
		t.Fatalf("problems: %v", problems)
	}
}

// A when that is false for every service leaves the Lambda steps without legs
// and the function unlocked: a skipped deploy changes nothing.
func TestBuildLambdaStepsWhoseWhenIsFalseGetNoLegAndNoLock(t *testing.T) {
	job, inv := lambdaFixture()
	job.Steps = []spec.Step{
		{Name: "deploy-fn", Use: "lambda-deploy", Group: "stack", From: "s3://builds/orders.zip", When: `{label} == "prod"`},
		{Name: "warm", Use: "lambda-invoke", Group: "stack", When: `{label} == "prod"`},
		{Name: "restart", Use: "ecs-restart", Group: "stack"},
	}
	built, problems := Build(job, inv, "dev", Selection{"stack": {Services: map[string]string{"orders": "", "api": ""}}})
	if len(problems) != 0 {
		t.Fatalf("problems: %v", problems)
	}
	for _, leg := range built.Legs[1:] {
		if name := built.Steps[*leg.StepID].Name; name != "restart" {
			t.Errorf("a skipped Lambda step %q has a leg for %s", name, leg.Service)
		}
	}
	for _, lock := range built.Resources {
		if strings.HasPrefix(lock, "lambda:") {
			t.Errorf("a skipped deploy locked %q", lock)
		}
	}
	if len(built.Skipped) != 2 {
		t.Errorf("skipped = %+v, want the two Lambda steps", built.Skipped)
	}
}

// A cf-origin step locks the distribution it changes, once however many steps
// and services name it, and a step a when skips locks nothing.
func TestBuildACFOriginStepLocksItsDistributionOnce(t *testing.T) {
	inv := spec.Inventory{
		Environments: []spec.Environment{{Name: "dev", Label: "nonprod", AWSAccount: testAccount}},
		Services: map[string]spec.Service{
			"site": {Name: "site", Environments: map[string]spec.ServiceEnv{"dev": {Vars: map[string]string{"dist": "E1", "beh": "/app/*", "beh2": "default"}}}},
			"docs": {Name: "docs", Environments: map[string]spec.ServiceEnv{"dev": {Vars: map[string]string{"dist": "E1", "beh": "/docs/*", "beh2": "/other/*"}}}},
		},
	}
	distribution := "arn:aws:cloudfront::" + testAccount + ":distribution/{dist}"
	job := spec.Job{
		ID: "cut", Labels: []string{"nonprod"},
		Groups: []spec.Group{{ID: "fe", Services: []string{"site", "docs"}}},
		Steps: []spec.Step{
			{Name: "app", Use: "cf-origin", Group: "fe", Distribution: distribution, Behaviour: "{beh}", Origin: "green"},
			{Name: "default", Use: "cf-origin", Group: "fe", Distribution: distribution, Behaviour: "{beh2}", Origin: "green",
				Needs: []spec.Need{{Step: "app", Scope: "step"}}},
			{Name: "skipped", Use: "cf-origin", Group: "fe", Distribution: "arn:aws:cloudfront::" + testAccount + ":distribution/E9", Behaviour: "default", Origin: "x", When: `{label} == "prod"`},
		},
	}
	// Two services on one distribution run side by side unless the step says max_parallel: 1.
	sel := Selection{"fe": {Services: map[string]string{"site": "", "docs": ""}}}
	_, problems := Build(job, inv, "dev", sel)
	for _, step := range []string{"app", "default"} {
		want := `services "docs" and "site" use the same distribution in step "` + step + `": set max_parallel: 1 or batch size 1 so they switch one after the other`
		if !strings.Contains(problems.Error(), want) {
			t.Errorf("problems = %v, want %q", problems, want)
		}
	}
	job.Steps[0].MaxParallel, job.Steps[1].MaxParallel = 1, 1
	built, problems := Build(job, inv, "dev", sel)
	if len(problems) != 0 {
		t.Fatalf("problems: %v", problems)
	}
	if want := []string{"cloudfront:" + testAccount + ":E1"}; !slices.Equal(built.Resources, want) {
		t.Errorf("resources = %v, want %v", built.Resources, want)
	}
}

// Two services of one step that name the same distribution and the same
// behaviour would switch it twice; refused whatever max_parallel says.
func TestBuildRefusesTwoServicesSwitchingOneBehaviourOfOneDistribution(t *testing.T) {
	inv := spec.Inventory{
		Environments: []spec.Environment{{Name: "dev", Label: "nonprod", AWSAccount: testAccount}},
		Services: map[string]spec.Service{
			"site": {Name: "site", Environments: map[string]spec.ServiceEnv{"dev": {Vars: map[string]string{"dist": "E1"}}}},
			"docs": {Name: "docs", Environments: map[string]spec.ServiceEnv{"dev": {Vars: map[string]string{"dist": "E1"}}}},
		},
	}
	job := spec.Job{
		ID: "cut", Labels: []string{"nonprod"},
		Groups: []spec.Group{{ID: "fe", Services: []string{"site", "docs"}}},
		Steps: []spec.Step{{Name: "switch", Use: "cf-origin", Group: "fe", MaxParallel: 1,
			Distribution: "arn:aws:cloudfront::" + testAccount + ":distribution/{dist}", Behaviour: "/app/*", Origin: "green"}},
	}
	_, problems := Build(job, inv, "dev", Selection{"fe": {Services: map[string]string{"site": "", "docs": ""}}})
	want := `services "docs" and "site" both switch behaviour "/app/*" of distribution arn:aws:cloudfront::` + testAccount + `:distribution/E1 in step "switch": one behaviour can be switched by one service only`
	if !strings.Contains(problems.Error(), want) {
		t.Errorf("problems = %v, want %q", problems, want)
	}
}

// A github-workflow step gets one leg for each service of its group, takes no
// lock, and a version is asked for only when a field writes {version}.
func TestBuildGitHubWorkflowStepGetsALegForEachServiceAndNoLock(t *testing.T) {
	job, inv := lambdaFixture()
	job.Steps = []spec.Step{
		{Name: "e2e", Use: "github-workflow", Group: "stack", Repo: "example-org/e2e", Workflow: "smoke.yml", Ref: "main"},
	}
	built, problems := Build(job, inv, "dev", Selection{"stack": {Services: map[string]string{"orders": "", "api": ""}}})
	if len(problems) != 0 {
		t.Fatalf("problems: %v", problems)
	}
	services := map[string]bool{}
	for _, leg := range built.Legs[1:] {
		if built.Steps[*leg.StepID].Name == "e2e" {
			services[leg.Service] = true
		}
	}
	if len(services) != 2 || !services["orders"] || !services["api"] {
		t.Errorf("legs of the step = %v, want one for each service", services)
	}
	for _, lock := range built.Resources {
		if !strings.HasPrefix(lock, "arn:aws:ecs:") { // the api service is locked as a service of the run
			t.Errorf("the step took the lock %q", lock)
		}
	}
}

// A route53-record step locks the record it changes, named by the account the
// zone is in: the zone_account when set, else the environment's account.
func TestBuildLocksTheRecordOfARoute53RecordStep(t *testing.T) {
	inv := spec.Inventory{
		Environments: []spec.Environment{{Name: "dev", Label: "nonprod", AWSAccount: testAccount}},
		Services: map[string]spec.Service{
			"site": {Name: "site", Environments: map[string]spec.ServiceEnv{"dev": {}}},
		},
	}
	step := spec.Step{Name: "shift-dns", Use: "route53-record", Group: "fe",
		Zone: "Z123", Record: "WWW.Example.com.", Weights: map[string]string{"blue": "1"}}
	job := spec.Job{
		ID: "cut", Labels: []string{"nonprod"},
		Groups: []spec.Group{{ID: "fe", Services: []string{"site"}}},
		Steps:  []spec.Step{step},
	}
	sel := Selection{"fe": {Services: map[string]string{"site": ""}}}

	built, problems := Build(job, inv, "dev", sel)
	if len(problems) != 0 {
		t.Fatalf("problems: %v", problems)
	}
	if want := "route53:" + testAccount + ":Z123:www.example.com:A"; !slices.Contains(built.Resources, want) {
		t.Errorf("resources = %v, want %q", built.Resources, want)
	}

	job.Steps[0].ZoneAccount = "222222222222"
	built, problems = Build(job, inv, "dev", sel)
	if len(problems) != 0 {
		t.Fatalf("problems: %v", problems)
	}
	if want := "route53:222222222222:Z123:www.example.com:A"; !slices.Contains(built.Resources, want) {
		t.Errorf("resources = %v, want %q", built.Resources, want)
	}
}

// Two services of one route53-record step that change the same record would
// write it twice; refused whatever max_parallel says.
func TestBuildRefusesTwoServicesChangingOneRecord(t *testing.T) {
	inv := spec.Inventory{
		Environments: []spec.Environment{{Name: "dev", Label: "nonprod", AWSAccount: testAccount}},
		Services: map[string]spec.Service{
			"site": {Name: "site", Environments: map[string]spec.ServiceEnv{"dev": {}}},
			"docs": {Name: "docs", Environments: map[string]spec.ServiceEnv{"dev": {}}},
		},
	}
	sel := Selection{"fe": {Services: map[string]string{"site": "", "docs": ""}}}
	for _, maxParallel := range []int{0, 1, 2} {
		job := spec.Job{
			ID: "cut", Labels: []string{"nonprod"},
			Groups: []spec.Group{{ID: "fe", Services: []string{"site", "docs"}}},
			Steps: []spec.Step{{Name: "shift-dns", Use: "route53-record", Group: "fe", MaxParallel: maxParallel,
				Zone: "Z123", Record: "www.example.com", Weights: map[string]string{"blue": "1"}}},
		}
		_, problems := Build(job, inv, "dev", sel)
		want := `services "docs" and "site" change the same record in step "shift-dns"`
		if !strings.Contains(problems.Error(), want) {
			t.Errorf("max_parallel %d: problems = %v, want %q", maxParallel, problems, want)
		}
	}
}

func TestBuildRejectsAConfigBranchOnAGroupThatTakesNoVersion(t *testing.T) {
	job, inv := mixedFixture()
	_, problems := Build(job, inv, "staging", Selection{"ops": {ConfigBranch: "hotfix", Services: map[string]string{"o1": ""}}})
	want := `group "ops" takes no version: its config branch cannot be chosen`
	if !strings.Contains(problemMessages(problems), want) {
		t.Errorf("problems = %v, want %q", problems, want)
	}
}

func TestBuildRejectsAConfigBranchWhenNoSelectedServiceReadsEnvFiles(t *testing.T) {
	job, inv := fixture()
	for _, name := range []string{"a1", "a2"} {
		serviceEnv := inv.Services[name].Environments["staging"]
		serviceEnv.EnvFiles = nil
		inv.Services[name].Environments["staging"] = serviceEnv
	}
	sel := func(services ...string) Selection {
		chosen := map[string]string{}
		for _, name := range services {
			chosen[name] = ""
		}
		return Selection{"api": {Version: "1.0.0", ConfigBranch: "release/2.1", Services: chosen}}
	}
	_, problems := Build(job, inv, "staging", sel("a1", "a2"))
	want := `group "api" reads no env files in environment "staging", so config_branch has nothing to choose`
	if !strings.Contains(problemMessages(problems), want) {
		t.Errorf("problems = %v, want %q", problems, want)
	}
	// One selected service with an env file is enough.
	if _, problems := Build(job, inv, "staging", sel("a1", "a3")); len(problems) != 0 {
		t.Errorf("unexpected problems: %v", problems)
	}
}

func TestBuildAcceptsAConfigBranchOnAGroupThatTakesAVersion(t *testing.T) {
	job, inv := fixture()
	_, problems := Build(job, inv, "staging", Selection{"api": {Version: "1.0.0", ConfigBranch: "release/2.1", Services: map[string]string{"a1": ""}}})
	if len(problems) != 0 {
		t.Fatalf("unexpected problems: %v", problems)
	}
}

func TestBuildRejectsAnInvalidConfigBranchName(t *testing.T) {
	job, inv := fixture()
	for _, name := range []string{"has space", "a..b", "-lead", "/lead", "trail/", "end.lock", "a@{b", "a~b", "a^b", "a:b", "a?b", "a*b", "a[b", "a\\b", "tab\tb", "x//y", "@", "ends."} {
		_, problems := Build(job, inv, "staging", Selection{"api": {Version: "1.0.0", ConfigBranch: name, Services: map[string]string{"a1": ""}}})
		if !strings.Contains(problemMessages(problems), "config branch") {
			t.Errorf("config branch %q: problems = %v, want a config branch problem", name, problems)
		}
	}
}

func TestSelectionFromJSONKeepsTheConfigBranch(t *testing.T) {
	sel, err := SelectionFromJSON([]byte(`{"api":{"version":"1.0.0","config_branch":"hotfix","services":{"a1":""}}}`))
	if err != nil {
		t.Fatal(err)
	}
	if got := sel["api"]; got.ConfigBranch != "hotfix" || got.Version != "1.0.0" {
		t.Errorf("selection = %+v, want version 1.0.0 and config branch hotfix", got)
	}
}
