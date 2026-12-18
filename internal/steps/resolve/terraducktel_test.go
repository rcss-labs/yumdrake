package resolve_test

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/rcss-labs/yumdrake/internal/manifest"
	"github.com/rcss-labs/yumdrake/internal/spec"
	"github.com/rcss-labs/yumdrake/internal/steps/resolve"
	"github.com/rcss-labs/yumdrake/internal/store"
	"github.com/rcss-labs/yumdrake/internal/terraducktel"
)

// fakeTDT is an in-package TerraDuckTelPlanner; the zero value knows nothing.
type fakeTDT struct {
	workspaces    []terraducktel.Workspace
	listErr       error
	workspaceErr  error
	lock          terraducktel.StateLock
	lockErr       error
	tagsAsked     map[string]string
	lockCalls     int
	workspaceByID map[string]terraducktel.Workspace
}

func (f *fakeTDT) Workspaces(_ context.Context, tags map[string]string) ([]terraducktel.Workspace, error) {
	f.tagsAsked = tags
	return f.workspaces, f.listErr
}

func (f *fakeTDT) Workspace(_ context.Context, id string) (terraducktel.Workspace, error) {
	if f.workspaceErr != nil {
		return terraducktel.Workspace{}, f.workspaceErr
	}
	if w, ok := f.workspaceByID[id]; ok {
		return w, nil
	}
	for _, w := range f.workspaces {
		if w.ID == id {
			return w, nil
		}
	}
	return terraducktel.Workspace{}, &terraducktel.APIError{Status: 404}
}

func (f *fakeTDT) StateLock(context.Context, string) (terraducktel.StateLock, error) {
	f.lockCalls++
	return f.lock, f.lockErr
}

func (f *fakeTDT) Drift(context.Context, string) (terraducktel.DriftReport, error) {
	return terraducktel.DriftReport{}, errors.New("the plan does not read the drift report")
}

var mainConnection = store.TerraDuckTelConnection{
	Name: "main", URL: "https://tdt.example.com", AllowedLabels: []string{"prod", "dev"},
	PlanTimeout: 10 * 60e9, ApprovalTimeout: 3600e9, ApplyTimeout: 1800e9,
}

func tdtStep(use string, block spec.TerraDuckTelStep) spec.Step {
	return spec.Step{Name: "infra", Use: use, Group: "site", TerraDuckTel: &block}
}

func byName(name string) spec.TerraDuckTelStep {
	return spec.TerraDuckTelStep{Connection: "main", Workspace: spec.TerraDuckTelWorkspace{Name: name}}
}

var networkWorkspace = terraducktel.Workspace{ID: "ws-1", Name: "network", Kind: "terraform", DriftStatus: "drifted", Tags: map[string]string{"team": "net"}}

// tdtPlan plans one terraducktel step against the fake and returns the manifest.
func tdtPlan(t *testing.T, step spec.Step, planner *fakeTDT, connectionErr error) (manifest.Manifest, manifest.StepPlan) {
	t.Helper()
	h, task := newFrontendHarness(t, []spec.Step{step})
	h.deps.TerraDuckTel = func(_ context.Context, name string) (resolve.TerraDuckTelPlanner, store.TerraDuckTelConnection, error) {
		if connectionErr != nil {
			return nil, store.TerraDuckTelConnection{}, connectionErr
		}
		if name != mainConnection.Name {
			return nil, store.TerraDuckTelConnection{}, store.ErrNotFound
		}
		return planner, mainConnection, nil
	}
	_, m := h.run(t, task)
	return m, planOf(t, m)
}

func TestATerraDuckTelPlanRecordsWhatItResolved(t *testing.T) {
	planner := &fakeTDT{workspaces: []terraducktel.Workspace{networkWorkspace, {ID: "ws-2", Name: "network-old"}}}
	block := byName("network")
	block.Branch = "main"
	block.Variables = map[string]string{"size": "small"}
	block.AllowDestroy = true
	step := tdtStep(spec.UseTerraDuckTelApply, block)
	step.Approvers = &spec.Approvers{Groups: []string{"ops"}, Users: []string{"ann"}}
	m, plan := tdtPlan(t, step, planner, nil)

	got := plan.TerraDuckTel
	if got == nil || plan.Unreadable {
		t.Fatalf("plan = %+v, want a terraducktel plan", plan)
	}
	want := manifest.TerraDuckTelPlan{
		Connection: "main", ConnectionURL: "https://tdt.example.com", WorkspaceID: "ws-1", WorkspaceName: "network",
		Branch: "main", Variables: map[string]string{"size": "small"}, AllowDestroy: true,
		ApproverGroups: []string{"ops"}, ApproverUsers: []string{"ann"},
		PlanTimeout: mainConnection.PlanTimeout, ApprovalTimeout: mainConnection.ApprovalTimeout, ApplyTimeout: mainConnection.ApplyTimeout,
		DriftStatus: "drifted",
	}
	if !reflect.DeepEqual(*got, want) {
		t.Errorf("terraducktel plan = %+v, want %+v", *got, want)
	}
	if c, ok := check(m, "site", "terraducktel workspace infra"); !ok || c.Status != "passed" {
		t.Errorf("workspace check = %+v (found %v), want passed", c, ok)
	}
	if _, ok := check(m, "site", "terraducktel state lock infra"); ok {
		t.Error("a free state lock must add no warning")
	}
}

func TestATerraDuckTelPlanFindsAWorkspaceByTags(t *testing.T) {
	planner := &fakeTDT{workspaces: []terraducktel.Workspace{networkWorkspace}}
	block := spec.TerraDuckTelStep{Connection: "main", Workspace: spec.TerraDuckTelWorkspace{Tags: map[string]string{"team": "net"}}}
	_, plan := tdtPlan(t, tdtStep(spec.UseTerraDuckTelPlan, block), planner, nil)
	if plan.TerraDuckTel == nil || plan.TerraDuckTel.WorkspaceID != "ws-1" {
		t.Fatalf("plan = %+v, want workspace ws-1", plan)
	}
	if !reflect.DeepEqual(planner.tagsAsked, map[string]string{"team": "net"}) {
		t.Errorf("tags asked = %v", planner.tagsAsked)
	}
}

func TestATerraDuckTelPlanWarnsOfAHeldLockWithoutFailing(t *testing.T) {
	planner := &fakeTDT{workspaces: []terraducktel.Workspace{networkWorkspace}, lock: terraducktel.StateLock{Held: true, RunID: "run-9"}}
	m, plan := tdtPlan(t, tdtStep(spec.UseTerraDuckTelApply, byName("network")), planner, nil)
	if plan.Unreadable || plan.TerraDuckTel == nil || !plan.TerraDuckTel.LockHeld || plan.TerraDuckTel.LockRunID != "run-9" {
		t.Fatalf("plan = %+v, want a readable plan with the lock recorded", plan)
	}
	c, ok := check(m, "site", "terraducktel state lock infra")
	if !ok || c.Status != "warning" || !strings.Contains(c.Detail, "run-9") {
		t.Errorf("lock check = %+v (found %v), want a warning naming run-9", c, ok)
	}
}

func TestADriftPlanDoesNotReadTheStateLock(t *testing.T) {
	planner := &fakeTDT{workspaces: []terraducktel.Workspace{networkWorkspace}, lock: terraducktel.StateLock{Held: true, RunID: "run-9"}}
	_, plan := tdtPlan(t, tdtStep(spec.UseTerraDuckTelDrift, byName("network")), planner, nil)
	if plan.TerraDuckTel == nil || plan.TerraDuckTel.LockHeld || planner.lockCalls != 0 {
		t.Errorf("plan = %+v, lock calls = %d, want no lock read for a drift step", plan.TerraDuckTel, planner.lockCalls)
	}
	if plan.TerraDuckTel != nil && plan.TerraDuckTel.DriftStatus != "drifted" {
		t.Errorf("drift status = %q", plan.TerraDuckTel.DriftStatus)
	}
}

func TestATerraDuckTelPlanFailsWithAClearMessage(t *testing.T) {
	two := []terraducktel.Workspace{{ID: "ws-1", Name: "network"}, {ID: "ws-2", Name: "network"}}
	tests := []struct {
		name          string
		planner       *fakeTDT
		connectionErr error
		block         spec.TerraDuckTelStep
		want          string
	}{
		{"no such connection", &fakeTDT{}, nil, spec.TerraDuckTelStep{Connection: "other", Workspace: spec.TerraDuckTelWorkspace{Name: "network"}}, `no TerraDuckTel connection named "other": add it in Admin, TerraDuckTel`},
		{"connection unreadable", &fakeTDT{}, errors.New("db down"), byName("network"), `could not read the TerraDuckTel connection "main"`},
		{"no workspace by name", &fakeTDT{workspaces: []terraducktel.Workspace{{ID: "ws-3", Name: "other"}}}, nil, byName("network"), "no workspace named network that the key can see"},
		{"a longer name is not a match", &fakeTDT{workspaces: []terraducktel.Workspace{{ID: "ws-3", Name: "network-old"}}}, nil, byName("network"), "no workspace named network that the key can see"},
		{"two by name", &fakeTDT{workspaces: two}, nil, byName("network"), "network (ws-1), network (ws-2)"},
		{"no workspace by tags", &fakeTDT{}, nil, spec.TerraDuckTelStep{Connection: "main", Workspace: spec.TerraDuckTelWorkspace{Tags: map[string]string{"a": "1", "b": "2"}}}, "no workspace tagged a=1,b=2 that the key can see"},
		{"two by tags", &fakeTDT{workspaces: two}, nil, spec.TerraDuckTelStep{Connection: "main", Workspace: spec.TerraDuckTelWorkspace{Tags: map[string]string{"a": "1"}}}, "2 workspaces tagged a=1"},
		{"key refused on list", &fakeTDT{listErr: &terraducktel.APIError{Status: 401}}, nil, byName("network"), "the TerraDuckTel key of connection main was refused (expired or revoked?)"},
		{"network error on list", &fakeTDT{listErr: errors.New("connection refused")}, nil, byName("network"), "could not list the workspaces of connection main: connection refused"},
		{"workspace of another kind", &fakeTDT{workspaces: []terraducktel.Workspace{{ID: "ws-4", Name: "network", Kind: "pulumi"}}}, nil, byName("network"), "workspace network is a pulumi workspace: terraducktel steps run Terraform workspaces only"},
		{"key forbidden on list", &fakeTDT{listErr: &terraducktel.APIError{Status: 403}}, nil, byName("network"), "the key of connection main is not allowed this: check the key's tier and workspace allowlist"},
		{"key forbidden on lock", &fakeTDT{workspaces: []terraducktel.Workspace{networkWorkspace}, lockErr: &terraducktel.APIError{Status: 403}}, nil, byName("network"), "the key of connection main is not allowed this: check the key's tier and workspace allowlist"},
		{"key cannot see workspace", &fakeTDT{workspaces: []terraducktel.Workspace{networkWorkspace}, workspaceErr: &terraducktel.APIError{Status: 403}}, nil, byName("network"), "the key cannot see workspace network: add it to the key's allowlist"},
		{"key refused on read", &fakeTDT{workspaces: []terraducktel.Workspace{networkWorkspace}, workspaceErr: &terraducktel.APIError{Status: 401}}, nil, byName("network"), "was refused (expired or revoked?)"},
		{"server error on read", &fakeTDT{workspaces: []terraducktel.Workspace{networkWorkspace}, workspaceErr: &terraducktel.APIError{Status: 500}}, nil, byName("network"), "could not read workspace network"},
		{"lock unreadable", &fakeTDT{workspaces: []terraducktel.Workspace{networkWorkspace}, lockErr: errors.New("timeout")}, nil, byName("network"), "could not read the state lock of workspace network: timeout"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			m, plan := tdtPlan(t, tdtStep(spec.UseTerraDuckTelApply, tc.block), tc.planner, tc.connectionErr)
			c, ok := check(m, "site", "terraducktel workspace infra")
			if !ok || c.Status != "failed" || !strings.Contains(c.Detail, tc.want) {
				t.Errorf("check = %+v (found %v), want a failure containing %q", c, ok, tc.want)
			}
			if !plan.Unreadable {
				t.Error("a failed check must leave the plan unreadable")
			}
		})
	}
}

func TestATerraDuckTelPlanRefusesALabelTheConnectionDoesNotAllow(t *testing.T) {
	h, task := newFrontendHarness(t, []spec.Step{tdtStep(spec.UseTerraDuckTelApply, byName("network"))})
	h.deps.TerraDuckTel = func(context.Context, string) (resolve.TerraDuckTelPlanner, store.TerraDuckTelConnection, error) {
		connection := mainConnection
		connection.AllowedLabels = []string{"dev"}
		return &fakeTDT{workspaces: []terraducktel.Workspace{networkWorkspace}}, connection, nil
	}
	_, m := h.run(t, task)
	c, _ := check(m, "site", "terraducktel workspace infra")
	if c.Status != "failed" || !strings.Contains(c.Detail, "connection main does not allow environment label prod: add it in Admin, TerraDuckTel") {
		t.Errorf("check = %+v", c)
	}
}

func TestATerraDuckTelPlanWithoutAClientFails(t *testing.T) {
	h, task := newFrontendHarness(t, []spec.Step{tdtStep(spec.UseTerraDuckTelPlan, byName("network"))})
	_, m := h.run(t, task)
	c, _ := check(m, "site", "terraducktel workspace infra")
	if c.Status != "failed" || !strings.Contains(c.Detail, "cannot check TerraDuckTel") {
		t.Errorf("check = %+v", c)
	}
}

func TestATerraDuckTelPlanPinsItsSecretVariablesLikeRunCode(t *testing.T) {
	const arn = "arn:aws:secretsmanager:eu-west-1:123456789012:secret:yumdrake-jobs/db_password-AbC123"
	tests := []struct {
		name  string
		known map[string]string
		want  string // "" means pinned
	}{
		{"pinned", map[string]string{"db_password": arn}, ""},
		{"not defined", map[string]string{}, `secret "db_password" is not defined in Admin, Secrets`},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			block := byName("network")
			block.SecretVariables = map[string]string{"TF_VAR_db_password": "db_password"}
			h, task := newFrontendHarness(t, []spec.Step{tdtStep(spec.UseTerraDuckTelPlan, block)})
			withSecrets(h, tc.known)
			planner := &fakeTDT{workspaces: []terraducktel.Workspace{networkWorkspace}}
			h.deps.TerraDuckTel = func(context.Context, string) (resolve.TerraDuckTelPlanner, store.TerraDuckTelConnection, error) {
				return planner, mainConnection, nil
			}
			_, m := h.run(t, task)
			plan := planOf(t, m)
			c, _ := check(m, "site", "secrets defined infra")
			if tc.want == "" {
				want := []manifest.PlannedSecret{{Env: "TF_VAR_db_password", Name: "db_password", ARN: arn}}
				if plan.Unreadable || plan.TerraDuckTel == nil || !reflect.DeepEqual(plan.TerraDuckTel.SecretVariables, want) {
					t.Errorf("plan = %+v, want secrets %+v", plan, want)
				}
				if strings.Contains(c.Detail, "AbC123") {
					t.Errorf("check shows the ARN: %q", c.Detail)
				}
				return
			}
			if !plan.Unreadable || c.Status != "failed" || !strings.Contains(c.Detail, tc.want) {
				t.Errorf("plan unreadable = %v, check = %+v, want failure %q", plan.Unreadable, c, tc.want)
			}
		})
	}
}
