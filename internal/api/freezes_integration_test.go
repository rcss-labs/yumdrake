//go:build integration

package api

import (
	"context"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/rcss-labs/yumdrake/internal/store"
)

func expiryIn(d time.Duration) string { return time.Now().UTC().Add(d).Format(time.RFC3339) }

func (h *harness) createFreeze(body map[string]any) map[string]any {
	h.t.Helper()
	return h.mustDo("POST", "/api/v1/admin/freezes", body, http.StatusCreated)
}

// freezeWorld gives the harness an active inventory (environments dev-02,
// prod-01, ...) and one registered job, deploy-backend.
func (h *harness) freezeWorld() {
	h.t.Helper()
	h.pushInventory("c1")
	h.setInventorySource()
	h.pushJob("j1")
	h.registerJob()
}

func TestCreateFreezeReturnsTheFreezeAndAudits(t *testing.T) {
	h := newHarness(t)
	h.freezeWorld()
	created := h.createFreeze(map[string]any{"environment": "dev-02", "jobs": []string{"deploy-backend"}, "reason": "quarter-end", "expires_at": expiryIn(48 * time.Hour)})
	for _, key := range []string{"id", "environment", "jobs", "reason", "created_by", "created_by_name", "created_at", "expires_at", "ended_at", "ended_by_name", "active"} {
		if _, ok := created[key]; !ok {
			t.Errorf("freeze response lacks %q: %v", key, created)
		}
	}
	if len(created) != 11 {
		t.Errorf("freeze response has %d keys, want exactly the 11 the web app reads: %v", len(created), created)
	}
	if _, ok := created["label"]; ok {
		t.Errorf("freeze response still has a label: %v", created)
	}
	if jobs, _ := created["jobs"].([]any); created["environment"] != "dev-02" || len(jobs) != 1 || jobs[0] != "deploy-backend" || created["reason"] != "quarter-end" || created["active"] != true {
		t.Errorf("unexpected freeze %v", created)
	}
	if created["ended_at"] != nil || created["ended_by_name"] != "" {
		t.Errorf("a new freeze has ended: %v", created)
	}
	if got := int64(created["created_by"].(float64)); got != h.admin.ID {
		t.Errorf("created_by = %d, want %d", got, h.admin.ID)
	}
	if created["created_by_name"] != h.admin.Name {
		t.Errorf("created_by_name = %v, want %q", created["created_by_name"], h.admin.Name)
	}
	if !slices.Contains(h.auditActions(), "freeze.create") {
		t.Errorf("no freeze.create audit entry: %v", h.auditActions())
	}
}

func TestCreateFreezeWithoutJobsMeansAllJobs(t *testing.T) {
	h := newHarness(t)
	h.freezeWorld()
	for name, body := range map[string]map[string]any{
		"empty list": {"environment": "dev-02", "jobs": []string{}, "reason": "hold", "expires_at": expiryIn(time.Hour)},
		"no jobs":    {"environment": "dev-03", "reason": "hold", "expires_at": expiryIn(time.Hour)},
		"duplicates": {"environment": "prod-01", "jobs": []string{"deploy-backend", "deploy-backend"}, "reason": "hold", "expires_at": expiryIn(time.Hour)},
	} {
		created := h.createFreeze(body)
		jobs, isList := created["jobs"].([]any)
		want := 0
		if name == "duplicates" {
			want = 1
		}
		if !isList || len(jobs) != want {
			t.Errorf("%s: jobs = %v, want a list of %d (never null)", name, created["jobs"], want)
		}
	}
}

func TestCreateFreezeValidation(t *testing.T) {
	h := newHarness(t)
	h.freezeWorld()
	valid := func() map[string]any {
		return map[string]any{"environment": "dev-02", "jobs": []string{"deploy-backend"}, "reason": "hold", "expires_at": expiryIn(time.Hour)}
	}
	cases := map[string]struct {
		mutate  func(m map[string]any)
		message string // a part of the error message, "" for any
	}{
		"no reason":           {func(m map[string]any) { delete(m, "reason") }, ""},
		"blank reason":        {func(m map[string]any) { m["reason"] = "   " }, ""},
		"no environment":      {func(m map[string]any) { delete(m, "environment") }, "environment"},
		"label is gone":       {func(m map[string]any) { m["label"] = "dev" }, ""},
		"expiry in the past":  {func(m map[string]any) { m["expires_at"] = expiryIn(-time.Minute) }, ""},
		"expiry beyond 30d":   {func(m map[string]any) { m["expires_at"] = expiryIn(31 * 24 * time.Hour) }, ""},
		"no expiry":           {func(m map[string]any) { delete(m, "expires_at") }, ""},
		"expiry not a time":   {func(m map[string]any) { m["expires_at"] = "tomorrow" }, ""},
		"bad environment":     {func(m map[string]any) { m["environment"] = "Not An Environment" }, ""},
		"unknown environment": {func(m map[string]any) { m["environment"] = "nowhere-9" }, `"nowhere-9"`},
		"unknown job":         {func(m map[string]any) { m["jobs"] = []string{"deploy-backend", "no-such-job"} }, `"no-such-job"`},
		"blank job id":        {func(m map[string]any) { m["jobs"] = []string{""} }, "job ids must not be empty"},
		"whitespace job id":   {func(m map[string]any) { m["jobs"] = []string{"  "} }, "job ids must not be empty"},
	}
	for name, c := range cases {
		body := valid()
		c.mutate(body)
		code, got := h.do("POST", "/api/v1/admin/freezes", body)
		if code != http.StatusBadRequest || errorCode(t, got) != "invalid" {
			t.Errorf("%s: got %d %v, want 400 invalid", name, code, got)
		}
		if !strings.Contains(errorMessage(got), c.message) {
			t.Errorf("%s: message %q lacks %q", name, errorMessage(got), c.message)
		}
	}
	if slices.Contains(h.auditActions(), "freeze.create") {
		t.Errorf("a refused freeze was audited")
	}
	if list := h.mustDo("GET", "/api/v1/freezes", nil, http.StatusOK); len(list["active"].([]any)) != 0 || len(list["ended"].([]any)) != 0 {
		t.Errorf("a refused freeze was stored: %v", list)
	}
	// Just inside the cap is accepted.
	body := valid()
	body["expires_at"] = expiryIn(30*24*time.Hour - time.Minute)
	h.createFreeze(body)
}

func TestCreateFreezeWithoutAnActiveInventoryIsRefused(t *testing.T) {
	h := newHarness(t)
	code, got := h.do("POST", "/api/v1/admin/freezes", map[string]any{"environment": "dev-02", "reason": "hold", "expires_at": expiryIn(time.Hour)})
	if code != http.StatusBadRequest || errorCode(t, got) != "invalid" {
		t.Errorf("got %d %v, want 400 invalid", code, got)
	}
}

func TestLiftFreezeEndsItAndAudits(t *testing.T) {
	h := newHarness(t)
	h.freezeWorld()
	created := h.createFreeze(map[string]any{"environment": "dev-02", "reason": "hold", "expires_at": expiryIn(time.Hour)})
	path := "/api/v1/admin/freezes/" + strconv.FormatInt(int64(created["id"].(float64)), 10)

	h.mustDo("DELETE", path, nil, http.StatusNoContent)
	if !slices.Contains(h.auditActions(), "freeze.lift") {
		t.Errorf("no freeze.lift audit entry: %v", h.auditActions())
	}
	// A second lift finds nothing active.
	code, got := h.do("DELETE", path, nil)
	if code != http.StatusNotFound || errorCode(t, got) != "not_found" {
		t.Errorf("second lift = %d %v, want 404 not_found", code, got)
	}
	code, _ = h.do("DELETE", "/api/v1/admin/freezes/999999", nil)
	if code != http.StatusNotFound {
		t.Errorf("lift of an unknown freeze = %d, want 404", code)
	}
}

func TestListFreezesSplitsActiveAndRecent(t *testing.T) {
	h := newHarness(t)
	empty := h.mustDo("GET", "/api/v1/freezes", nil, http.StatusOK)
	for _, key := range []string{"active", "ended"} {
		if list, ok := empty[key].([]any); !ok || len(list) != 0 {
			t.Errorf("empty %s = %v, want []", key, empty[key])
		}
	}

	h.freezeWorld()
	keep := h.createFreeze(map[string]any{"environment": "dev-02", "reason": "stays", "expires_at": expiryIn(time.Hour)})
	lifted := h.createFreeze(map[string]any{"environment": "dev-02", "jobs": []string{"deploy-backend"}, "reason": "lifted", "expires_at": expiryIn(time.Hour)})
	h.mustDo("DELETE", "/api/v1/admin/freezes/"+strconv.FormatInt(int64(lifted["id"].(float64)), 10), nil, http.StatusNoContent)

	got := h.mustDo("GET", "/api/v1/freezes", nil, http.StatusOK)
	active, ended := got["active"].([]any), got["ended"].([]any)
	if len(active) != 1 || active[0].(map[string]any)["id"] != keep["id"] || active[0].(map[string]any)["active"] != true {
		t.Errorf("active = %v, want only the freeze that stays", active)
	}
	if len(ended) != 1 || ended[0].(map[string]any)["id"] != lifted["id"] || ended[0].(map[string]any)["active"] != false {
		t.Errorf("ended = %v, want only the lifted freeze", ended)
	}
	if ended[0].(map[string]any)["ended_at"] == nil || ended[0].(map[string]any)["ended_by_name"] != h.admin.Name {
		t.Errorf("a lifted freeze lacks ended_at or names its lifter: %v", ended[0])
	}
	for _, entry := range append(active, ended...) {
		freeze := entry.(map[string]any)
		if _, hasLabel := freeze["label"]; hasLabel {
			t.Errorf("a listed freeze has a label: %v", freeze)
		}
		if _, isList := freeze["jobs"].([]any); !isList {
			t.Errorf("a listed freeze has jobs %v, want a list", freeze["jobs"])
		}
	}
	if jobs := ended[0].(map[string]any)["jobs"].([]any); len(jobs) != 1 || jobs[0] != "deploy-backend" {
		t.Errorf("the lifted freeze lists jobs %v, want deploy-backend", jobs)
	}
	if _, present := got["recent"]; present {
		t.Errorf("the list still has a recent key: %v", got)
	}
}

// Review Focus 5 (API side): an ended freeze stays listed after its environment
// left the inventory, and the list does not depend on the inventory at all.
func TestListFreezesKeepsFreezesOfEnvironmentsThatLeftTheInventory(t *testing.T) {
	h := newHarness(t)
	now := time.Now().UTC()
	f, err := store.CreateFreeze(context.Background(), h.pool, store.Freeze{
		Environment: "retired-env", Jobs: []string{"retired-job"}, Reason: "old hold",
		CreatedBy: h.admin.ID, CreatedAt: now.Add(-2 * time.Hour), ExpiresAt: now.Add(-time.Hour),
	})
	if err != nil {
		t.Fatalf("CreateFreeze: %v", err)
	}
	got := h.mustDo("GET", "/api/v1/freezes", nil, http.StatusOK)
	ended, _ := got["ended"].([]any)
	if len(ended) != 1 || int64(ended[0].(map[string]any)["id"].(float64)) != f.ID || ended[0].(map[string]any)["environment"] != "retired-env" {
		t.Errorf("ended = %v, want the freeze of the retired environment", ended)
	}
}

// grantScoped gives the user a group with one grant limited to a label or an
// environment (leave the other empty).
func (h *harness) grantScoped(userID int64, action, label, environment string) {
	h.t.Helper()
	ctx := context.Background()
	group, err := store.CreateGroup(ctx, h.pool, "g-"+uniqueEmail(h.t, action), false)
	if err != nil {
		h.t.Fatalf("CreateGroup: %v", err)
	}
	if err := store.SetManualMembership(ctx, h.pool, userID, group.ID, true); err != nil {
		h.t.Fatalf("SetManualMembership: %v", err)
	}
	if _, err := store.CreateGrant(ctx, h.pool, store.Grant{GroupID: group.ID, Action: action, Label: label, Environment: environment}); err != nil {
		h.t.Fatalf("CreateGrant: %v", err)
	}
}

func TestFreezeRoutesNeedTheFreezeActionsToWrite(t *testing.T) {
	h := newHarness(t)
	user := h.newUser("viewer")
	token, _ := h.newToken(user.ID)
	body := map[string]any{"environment": "dev-02", "reason": "hold", "expires_at": expiryIn(time.Hour)}
	h.expect(h.send(sent{method: "POST", path: "/api/v1/admin/freezes", bearer: token, body: body}), http.StatusForbidden, "forbidden")
	h.expect(h.send(sent{method: "DELETE", path: "/api/v1/admin/freezes/1", bearer: token}), http.StatusForbidden, "forbidden")
	// Anyone who may view can list them.
	h.expect(h.send(sent{method: "GET", path: "/api/v1/freezes", bearer: token}), http.StatusOK, "")
	if slices.Contains(h.auditActions(), "freeze.create") {
		t.Errorf("a refused request was audited")
	}
}

func TestManageAccessAloneCannotFreezeOrLift(t *testing.T) {
	h := newHarness(t)
	h.freezeWorld()
	created := h.createFreeze(map[string]any{"environment": "dev-02", "reason": "hold", "expires_at": expiryIn(time.Hour)})
	user := h.newUser("access-manager")
	h.grant(user.ID, "manage_access")
	token, _ := h.newToken(user.ID)
	body := map[string]any{"environment": "dev-02", "reason": "hold", "expires_at": expiryIn(time.Hour)}
	h.expect(h.send(sent{method: "POST", path: "/api/v1/admin/freezes", bearer: token, body: body}), http.StatusForbidden, "forbidden")
	path := "/api/v1/admin/freezes/" + strconv.FormatInt(int64(created["id"].(float64)), 10)
	h.expect(h.send(sent{method: "DELETE", path: path, bearer: token}), http.StatusForbidden, "forbidden")
}

func TestFreezeIsLimitedToTheGrantedScope(t *testing.T) {
	h := newHarness(t)
	h.freezeWorld()
	byLabel := h.newUser("freeze-dev-label")
	h.grantScoped(byLabel.ID, "freeze", "dev", "")
	labelToken, _ := h.newToken(byLabel.ID)
	byEnv := h.newUser("freeze-dev-env")
	h.grantScoped(byEnv.ID, "freeze", "", "dev-02")
	envToken, _ := h.newToken(byEnv.ID)

	for name, token := range map[string]string{"label": labelToken, "environment": envToken} {
		dev := map[string]any{"environment": "dev-02", "reason": "hold " + name, "expires_at": expiryIn(time.Hour)}
		h.expect(h.send(sent{method: "POST", path: "/api/v1/admin/freezes", bearer: token, body: dev}), http.StatusCreated, "")
		prod := map[string]any{"environment": "prod-01", "reason": "hold " + name, "expires_at": expiryIn(time.Hour)}
		h.expect(h.send(sent{method: "POST", path: "/api/v1/admin/freezes", bearer: token, body: prod}), http.StatusForbidden, "forbidden")
		// The permission is checked before the job ids, so a refused caller learns nothing about jobs.
		prod["jobs"] = []string{"no-such-job"}
		h.expect(h.send(sent{method: "POST", path: "/api/v1/admin/freezes", bearer: token, body: prod}), http.StatusForbidden, "forbidden")
	}
	// freeze does not carry lift_freeze.
	created := h.createFreeze(map[string]any{"environment": "dev-02", "reason": "x", "expires_at": expiryIn(time.Hour)})
	path := "/api/v1/admin/freezes/" + strconv.FormatInt(int64(created["id"].(float64)), 10)
	h.expect(h.send(sent{method: "DELETE", path: path, bearer: labelToken}), http.StatusForbidden, "forbidden")
}

func TestLiftFreezeIsLimitedToTheGrantedScope(t *testing.T) {
	h := newHarness(t)
	h.freezeWorld()
	devFreeze := h.createFreeze(map[string]any{"environment": "dev-02", "reason": "d", "expires_at": expiryIn(time.Hour)})
	prodFreeze := h.createFreeze(map[string]any{"environment": "prod-01", "reason": "p", "expires_at": expiryIn(time.Hour)})
	path := func(f map[string]any) string {
		return "/api/v1/admin/freezes/" + strconv.FormatInt(int64(f["id"].(float64)), 10)
	}
	user := h.newUser("lift-dev")
	h.grantScoped(user.ID, "lift_freeze", "dev", "")
	token, _ := h.newToken(user.ID)
	h.expect(h.send(sent{method: "DELETE", path: path(prodFreeze), bearer: token}), http.StatusForbidden, "forbidden")
	h.expect(h.send(sent{method: "DELETE", path: path(devFreeze), bearer: token}), http.StatusNoContent, "")
}

func TestLiftFreezeOfAnEnvironmentThatLeftTheInventoryNeedsAnUnlabelledMatch(t *testing.T) {
	h := newHarness(t)
	now := time.Now().UTC()
	f, err := store.CreateFreeze(context.Background(), h.pool, store.Freeze{
		Environment: "retired-env", Reason: "old hold", CreatedBy: h.admin.ID, CreatedAt: now, ExpiresAt: now.Add(time.Hour),
	})
	if err != nil {
		t.Fatalf("CreateFreeze: %v", err)
	}
	path := "/api/v1/admin/freezes/" + strconv.FormatInt(f.ID, 10)
	labelled := h.newUser("lift-label")
	h.grantScoped(labelled.ID, "lift_freeze", "dev", "")
	labelledToken, _ := h.newToken(labelled.ID)
	h.expect(h.send(sent{method: "DELETE", path: path, bearer: labelledToken}), http.StatusForbidden, "forbidden")
	named := h.newUser("lift-named")
	h.grantScoped(named.ID, "lift_freeze", "", "retired-env")
	namedToken, _ := h.newToken(named.ID)
	h.expect(h.send(sent{method: "DELETE", path: path, bearer: namedToken}), http.StatusNoContent, "")
}

func TestFolderScopedFreezeGrantIsRefused(t *testing.T) {
	h := newHarness(t)
	folder, err := store.CreateFolder(context.Background(), h.pool, "Backend")
	if err != nil {
		t.Fatalf("CreateFolder: %v", err)
	}
	group, err := store.CreateGroup(context.Background(), h.pool, "freezers", false)
	if err != nil {
		t.Fatalf("CreateGroup: %v", err)
	}
	for _, action := range []string{"freeze", "lift_freeze"} {
		body := map[string]any{"group_id": group.ID, "action": action, "folder_id": folder.ID}
		h.expect(h.send(sent{method: "POST", path: "/api/v1/admin/grants", bearer: h.adminToken, body: body}), http.StatusBadRequest, "invalid")
		ok := map[string]any{"group_id": group.ID, "action": action, "label": "dev"}
		h.expect(h.send(sent{method: "POST", path: "/api/v1/admin/grants", bearer: h.adminToken, body: ok}), http.StatusCreated, "")
	}
}

const devOnlyJob = `apiVersion: yumdrake/v1
kind: Job
job: dev-only
title: "Dev only"
folder: Backend

environment:
  labels: [dev]

groups:
  backends:
    label: Backend services
    services: [backend-api]

steps:
  - name: roll-backends
    use: ecs-deploy
    group: backends
`

func TestCreateFreezeRefusesJobsThatCannotRunInTheEnvironment(t *testing.T) {
	h := newHarness(t)
	h.freezeWorld()
	h.src.put(jobsRepo, "j1", "jobs/dev-only.yaml", []byte(devOnlyJob))
	h.registerJobAt("jobs/dev-only.yaml")
	h.src.put(jobsRepo, "j1", "jobs/never-good.yaml", []byte("apiVersion: yumdrake/v1\nkind: Job\njob: never-good\nbogus: true\n"))
	h.registerJobAt("jobs/never-good.yaml")

	body := func(env string, jobs ...string) map[string]any {
		return map[string]any{"environment": env, "jobs": jobs, "reason": "hold", "expires_at": expiryIn(time.Hour)}
	}
	code, got := h.do("POST", "/api/v1/admin/freezes", body("prod-01", "deploy-backend", "dev-only"))
	if want := `job "dev-only" cannot run in environment "prod-01" (label "prod")`; code != http.StatusBadRequest || errorCode(t, got) != "invalid" || errorMessage(got) != want {
		t.Errorf("job outside the label: got %d %v, want 400 %q", code, got, want)
	}
	// A registered job that never had a good definition cannot run anywhere.
	if code, got := h.do("POST", "/api/v1/admin/freezes", body("dev-02", "never-good")); code != http.StatusBadRequest {
		t.Errorf("never-good job: got %d %v, want 400", code, got)
	}
	if list := h.mustDo("GET", "/api/v1/freezes", nil, http.StatusOK); len(list["active"].([]any)) != 0 {
		t.Errorf("a refused freeze was stored: %v", list)
	}
	h.createFreeze(body("dev-02", "deploy-backend", "dev-only"))
}

func TestListJobsCarriesTheLabelsOfTheLastGoodDefinition(t *testing.T) {
	h := newHarness(t)
	h.freezeWorld()
	h.src.put(jobsRepo, "j1", "jobs/never-good.yaml", []byte("apiVersion: yumdrake/v1\nkind: Job\njob: never-good\nbogus: true\n"))
	h.registerJobAt("jobs/never-good.yaml")

	got := h.mustDo("GET", "/api/v1/jobs", nil, http.StatusOK)
	jobs, _ := got["jobs"].([]any)
	if len(jobs) != 2 {
		t.Fatalf("jobs = %v, want 2", got)
	}
	for _, item := range jobs {
		job := item.(map[string]any)
		labels, isList := job["labels"].([]any)
		if !isList {
			t.Fatalf("job %v: labels = %#v, want a list (never null)", job["job_id"], job["labels"])
		}
		if job["job_id"] == "deploy-backend" && (len(labels) != 3 || labels[0] != "dev" || labels[1] != "preprod" || labels[2] != "prod") {
			t.Errorf("deploy-backend labels = %v, want [dev preprod prod]", labels)
		}
		if job["job_id"] != "deploy-backend" && len(labels) != 0 {
			t.Errorf("never-good job labels = %v, want []", labels)
		}
	}
}
