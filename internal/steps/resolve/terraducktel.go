package resolve

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"sort"
	"strings"

	"github.com/rcss-labs/yumdrake/internal/manifest"
	"github.com/rcss-labs/yumdrake/internal/spec"
	"github.com/rcss-labs/yumdrake/internal/store"
	"github.com/rcss-labs/yumdrake/internal/terraducktel"
)

// Check names of the terraducktel-* steps; each is followed by " <step name>".
const (
	checkTerraDuckTel     = "terraducktel workspace"
	checkTerraDuckTelLock = "terraducktel state lock"
)

// TerraDuckTelPlanner is the part of the TerraDuckTel client a terraducktel-*
// step's plan uses. *terraducktel.Client satisfies it.
type TerraDuckTelPlanner interface {
	Workspaces(ctx context.Context, tags map[string]string) ([]terraducktel.Workspace, error)
	Workspace(ctx context.Context, id string) (terraducktel.Workspace, error)
	StateLock(ctx context.Context, id string) (terraducktel.StateLock, error)
	Drift(ctx context.Context, id string) (terraducktel.DriftReport, error)
}

// planTerraDuckTel checks a terraducktel-* step against its TerraDuckTel
// connection: the connection exists and allows the run's environment label,
// the workspace resolves to exactly one the key can see, and the secret
// variables are defined. A held state lock is a warning, not a failure: it can
// clear before the leg runs, and the leg's own active-run check refuses for
// real. Everything the plan saw is recorded in plan.TerraDuckTel.
func (s *serviceRun) planTerraDuckTel(ctx context.Context, step spec.Step, plan *manifest.StepPlan) {
	name := checkTerraDuckTel + " " + step.Name
	fail := func(detail string) {
		plan.Unreadable = true
		s.add(&s.sources, name, "failed", detail)
	}
	if step.TerraDuckTel == nil {
		fail("the step has no terraducktel settings")
		return
	}
	block := step.TerraDuckTel
	if s.r.x.d.TerraDuckTel == nil {
		fail("this runner cannot check TerraDuckTel")
		return
	}
	planner, connection, err := s.r.x.d.TerraDuckTel(ctx, block.Connection)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			fail(fmt.Sprintf("no TerraDuckTel connection named %q: add it in Admin, TerraDuckTel", block.Connection))
		} else {
			fail(fmt.Sprintf("could not read the TerraDuckTel connection %q", block.Connection))
		}
		return
	}
	label := s.r.run.Label
	if !slices.Contains(connection.AllowedLabels, label) {
		fail(fmt.Sprintf("connection %s does not allow environment label %s: add it in Admin, TerraDuckTel", connection.Name, label))
		return
	}
	failure := func(err error, what string) {
		switch terraducktel.StatusOf(err) {
		case http.StatusUnauthorized:
			fail(fmt.Sprintf("the TerraDuckTel key of connection %s was refused (expired or revoked?)", connection.Name))
		case http.StatusForbidden:
			fail(fmt.Sprintf("the key of connection %s is not allowed this: check the key's tier and workspace allowlist", connection.Name))
		default:
			fail(fmt.Sprintf("could not %s: %s", what, err))
		}
	}

	workspace, ok := s.terraDuckTelWorkspace(ctx, planner, connection.Name, block.Workspace, fail, failure)
	if !ok {
		return
	}
	// The listing may carry less than the workspace itself; read it by id, which
	// is also where a key that cannot see the workspace is told so.
	var detailed terraducktel.Workspace
	err = s.call(ctx, "terraducktel:Workspace", workspace.ID, func(ctx context.Context) (callErr error) {
		detailed, callErr = planner.Workspace(ctx, workspace.ID)
		return callErr
	})
	switch {
	case terraducktel.StatusOf(err) == http.StatusForbidden:
		fail(fmt.Sprintf("the key cannot see workspace %s: add it to the key's allowlist", workspace.Name))
		return
	case err != nil:
		failure(err, "read workspace "+workspace.Name)
		return
	}

	if detailed.Kind != "terraform" {
		fail(fmt.Sprintf("workspace %s is a %s workspace: terraducktel steps run Terraform workspaces only", detailed.Name, detailed.Kind))
		return
	}

	tdt := &manifest.TerraDuckTelPlan{
		Connection:      connection.Name,
		ConnectionURL:   connection.URL,
		WorkspaceID:     detailed.ID,
		WorkspaceName:   detailed.Name,
		Branch:          block.Branch,
		Variables:       block.Variables,
		AllowDestroy:    block.AllowDestroy,
		Expect:          block.Expect,
		FailOn:          block.FailOn,
		MaxAge:          block.MaxAge,
		PlanTimeout:     connection.PlanTimeout,
		ApprovalTimeout: connection.ApprovalTimeout,
		ApplyTimeout:    connection.ApplyTimeout,
		DriftStatus:     detailed.DriftStatus,
	}
	if step.Approvers != nil {
		tdt.ApproverGroups, tdt.ApproverUsers = step.Approvers.Groups, step.Approvers.Users
	}
	plan.TerraDuckTel = tdt

	if step.Use != spec.UseTerraDuckTelDrift {
		var lock terraducktel.StateLock
		err = s.call(ctx, "terraducktel:StateLock", detailed.ID, func(ctx context.Context) (callErr error) {
			lock, callErr = planner.StateLock(ctx, detailed.ID)
			return callErr
		})
		switch {
		case err != nil:
			failure(err, "read the state lock of workspace "+detailed.Name)
			return
		case lock.Held:
			tdt.LockHeld, tdt.LockRunID = true, lock.RunID
			by := ""
			if lock.RunID != "" {
				by = " by TerraDuckTel run " + lock.RunID
			}
			s.add(&s.sources, checkTerraDuckTelLock+" "+step.Name, "warning", "the state of workspace "+detailed.Name+" is locked"+by+"; the lock may clear before the step runs, which refuses if a run is still active")
		}
	}

	s.add(&s.sources, name, "passed", fmt.Sprintf("workspace %s (%s) on connection %s", detailed.Name, detailed.ID, connection.Name))

	if len(block.SecretVariables) > 0 {
		// Pinned exactly as run-code's secrets: planSecrets reads a step's Secrets
		// (variable name → secret name) and writes the check and the pins.
		asSecrets := spec.Step{Name: step.Name, Secrets: block.SecretVariables}
		var pinned manifest.StepPlan
		s.planSecrets(ctx, asSecrets, &pinned)
		if pinned.Unreadable {
			plan.Unreadable = true
			return
		}
		tdt.SecretVariables = pinned.Secrets
	}
}

// terraDuckTelWorkspace resolves the step's workspace to exactly one the key can see.
func (s *serviceRun) terraDuckTelWorkspace(ctx context.Context, planner TerraDuckTelPlanner, connection string, ref spec.TerraDuckTelWorkspace, fail func(string), failure func(error, string)) (terraducktel.Workspace, bool) {
	var found []terraducktel.Workspace
	var described string
	var tags map[string]string
	if ref.Name != "" {
		described = fmt.Sprintf("named %s", ref.Name)
	} else {
		tags = ref.Tags
		described = "tagged " + tagList(ref.Tags)
	}
	err := s.call(ctx, "terraducktel:Workspaces", described, func(ctx context.Context) (callErr error) {
		found, callErr = planner.Workspaces(ctx, tags)
		return callErr
	})
	if err != nil {
		failure(err, "list the workspaces of connection "+connection)
		return terraducktel.Workspace{}, false
	}
	if ref.Name != "" {
		var exact []terraducktel.Workspace
		for _, w := range found {
			if w.Name == ref.Name {
				exact = append(exact, w)
			}
		}
		found = exact
	}
	switch len(found) {
	case 1:
		return found[0], true
	case 0:
		fail(fmt.Sprintf("no workspace %s that the key can see", described))
	default:
		names := make([]string, len(found))
		for i, w := range found {
			names[i] = fmt.Sprintf("%s (%s)", w.Name, w.ID)
		}
		sort.Strings(names)
		fail(fmt.Sprintf("%d workspaces %s, the step must name exactly one: %s", len(found), described, strings.Join(names, ", ")))
	}
	return terraducktel.Workspace{}, false
}

func tagList(tags map[string]string) string {
	pairs := make([]string, 0, len(tags))
	for _, k := range sortedKeys(tags) {
		pairs = append(pairs, k+"="+tags[k])
	}
	return strings.Join(pairs, ",")
}
