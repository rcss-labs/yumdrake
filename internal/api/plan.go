package api

import (
	"encoding/json"
	"fmt"
	"net/http"

	"github.com/rcss-labs/yumdrake/internal/engine"
	"github.com/rcss-labs/yumdrake/internal/manifest"
	"github.com/rcss-labs/yumdrake/internal/store"
)

// planView is the manifest as the web application reads it. Artifact keys are
// not part of it. A restore's plan also carries restore_of (the run it
// restores), each service's target_task_definition and, for a config file it
// leaves as it is, not_restored (the reason, in words). A deploy's plan has
// none of the three.
type planView struct {
	ID              string            `json:"id"`
	RunID           int64             `json:"run_id"`
	Environment     string            `json:"environment"`
	Label           string            `json:"label"`
	AWSAccount      string            `json:"aws_account"`
	InventoryCommit string            `json:"inventory_commit"`
	JobCommit       string            `json:"job_commit"`
	RestoreOf       *int64            `json:"restore_of,omitempty"`
	Services        []planServiceView `json:"services"`
	Checks          []planCheckView   `json:"checks"`
	// Children are the plans of the jobs the run's run-job steps start; always a
	// list. The plan of a job the viewer may not look into is left out.
	Children []planChildView `json:"children"`
	// RequiresMet is the run that satisfied each requires entry; always a list.
	RequiresMet []store.RequiresMet `json:"requires_met"`
	// ChangeWindow says whether change windows hold the run back and when the
	// next one opens; null for a restore.
	ChangeWindow *changeWindowStatusView `json:"change_window"`
}

type planServiceView struct {
	Name                   string           `json:"name"`
	Group                  string           `json:"group"`
	Version                string           `json:"version"`
	ImageDigest            string           `json:"image_digest"`
	ECSService             string           `json:"ecs_service"`
	ECRRepository          string           `json:"ecr_repository"`
	PreviousTaskDefinition string           `json:"previous_task_definition"`
	PreviousVersion        string           `json:"previous_version"`
	TargetTaskDefinition   string           `json:"target_task_definition,omitempty"`
	Config                 []planConfigView `json:"config"`
	// What the plan saw of a service an ecs-shutdown or ecs-resume step covers;
	// absent for every other service.
	DesiredCount *int32              `json:"desired_count,omitempty"`
	RunningCount *int32              `json:"running_count,omitempty"`
	Scaling      *planScalingView    `json:"scaling,omitempty"`
	SavedState   *planSavedStateView `json:"saved_state,omitempty"`
	// Steps is what the plan resolved for the steps of the service's group that use
	// s3-action, run-code, s3-publish, cf-invalidation or verify with a url:
	// placeholders filled in, the accounts each side uses, and what was pinned or
	// found. Absent for a service no such step covers.
	Steps []manifest.StepPlan `json:"steps,omitempty"`
}

type planScalingView struct {
	Exists    bool  `json:"exists"`
	Min       int32 `json:"min"`
	Max       int32 `json:"max"`
	Suspended bool  `json:"suspended"`
}

type planSavedStateView struct {
	Count   int32            `json:"count"`
	RunID   int64            `json:"run_id"`
	Scaling *planScalingView `json:"scaling,omitempty"`
}

func scalingView(s *manifest.ScalingInfo) *planScalingView {
	if s == nil {
		return nil
	}
	return &planScalingView{Exists: s.Exists, Min: s.Min, Max: s.Max, Suspended: s.Suspended}
}

type planConfigView struct {
	Kind            string       `json:"kind"`
	Name            string       `json:"name"`
	Source          string       `json:"source"`
	Destination     string       `json:"destination"`
	Branch          string       `json:"branch,omitempty"`
	Commit          string       `json:"commit,omitempty"`
	Fallback        bool         `json:"fallback,omitempty"`
	BranchChosen    bool         `json:"branch_chosen,omitempty"` // the person chose the branch; it does not follow the version
	SourceVersionID string       `json:"source_version_id,omitempty"`
	SHA256          string       `json:"sha256"`
	Size            int64        `json:"size"`
	PreviousExists  bool         `json:"previous_exists"`
	PreviousSHA256  string       `json:"previous_sha256,omitempty"`
	Change          string       `json:"change"`
	Keys            *planKeyDiff `json:"keys,omitempty"`
	NotRestored     string       `json:"not_restored,omitempty"` // why a restore leaves this item alone
}

type planKeyDiff struct {
	Added   []string `json:"added"`
	Removed []string `json:"removed"`
	Changed []string `json:"changed"`
	Hidden  int      `json:"hidden,omitempty"` // names left out because they look like values
}

type planCheckView struct {
	Name    string `json:"name"`
	Service string `json:"service"`
	Status  string `json:"status"`
	Detail  string `json:"detail"`
}

// getRunPlan serves the run's manifest without artifact keys. The view is
// built field by field, so a field added to the manifest later is not served
// until someone adds it here. Env-file values are never in a manifest.
func (s *server) getRunPlan(w http.ResponseWriter, r *http.Request) {
	run, ok := s.runFromPath(w, r)
	if !ok {
		return
	}
	if len(run.Manifest) == 0 {
		notFound(w, "plan")
		return
	}
	var m manifest.Manifest
	if err := json.Unmarshal(run.Manifest, &m); err != nil {
		s.internalError(w, r, fmt.Errorf("run %d has a stored manifest that does not decode: %w", run.ID, err))
		return
	}
	view := planOf(m)
	view.RequiresMet = shapeRequiresMet(run.RequiresMet)
	if len(m.Children) > 0 {
		principal, _ := PrincipalFrom(r.Context())
		tree, err := engine.DecodeTree(run.Tree)
		if err != nil {
			s.internalError(w, r, err)
			return
		}
		view.Children = planChildren(principal, run, tree, m)
	}
	view.ID = run.ManifestID // the identity the engine stored, whatever the manifest's own id field says
	window, err := s.runChangeWindow(r.Context(), run, s.Now())
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	view.ChangeWindow = window
	writeJSON(w, http.StatusOK, view)
}

// planOf builds the served view; every list is non-nil.
func planOf(m manifest.Manifest) planView {
	view := planView{
		ID: m.ID, RunID: m.RunID, Environment: m.Environment, Label: m.Label,
		AWSAccount: m.AWSAccount, InventoryCommit: m.InventoryCommit, JobCommit: m.JobCommit,
		Services: make([]planServiceView, 0, len(m.Services)),
		Checks:   make([]planCheckView, 0, len(m.Checks)),
		Children: []planChildView{},
	}
	if m.RestoreOf > 0 {
		view.RestoreOf = &m.RestoreOf
	}
	for _, s := range m.Services {
		sv := planServiceView{
			Name: s.Name, Group: s.Group, Version: s.Version, ImageDigest: s.ImageDigest,
			ECSService: s.ECSService, ECRRepository: s.ECRRepository,
			PreviousTaskDefinition: s.PreviousTaskDefinition, PreviousVersion: s.PreviousVersion,
			TargetTaskDefinition: s.TargetTaskDefinition,
			Config:               make([]planConfigView, 0, len(s.Config)),
			DesiredCount:         s.DesiredCount, RunningCount: s.RunningCount, Scaling: scalingView(s.Scaling),
			Steps: manifest.RedactedSteps(s.Steps),
		}
		if s.SavedState != nil {
			sv.SavedState = &planSavedStateView{Count: s.SavedState.Count, RunID: s.SavedState.RunID, Scaling: scalingView(s.SavedState.Scaling)}
		}
		for _, c := range s.Config {
			cv := planConfigView{
				Kind: c.Kind, Name: c.Name, Source: c.Source, Destination: c.Destination,
				Branch: c.Branch, Commit: c.Commit, Fallback: c.Fallback, BranchChosen: c.BranchChosen, SourceVersionID: c.SourceVersionID,
				SHA256: c.SHA256, Size: c.Size, PreviousExists: c.PreviousExists, PreviousSHA256: c.PreviousSHA256,
				Change: c.Change, NotRestored: c.NotRestored,
			}
			if c.Keys != nil {
				// Filter again: a manifest stored before names were filtered may list some.
				added, hiddenAdded := manifest.DisplayKeys(c.Keys.Added)
				removed, hiddenRemoved := manifest.DisplayKeys(c.Keys.Removed)
				changed, hiddenChanged := manifest.DisplayKeys(c.Keys.Changed)
				cv.Keys = &planKeyDiff{
					Added: added, Removed: removed, Changed: changed,
					Hidden: c.Keys.Hidden + hiddenAdded + hiddenRemoved + hiddenChanged,
				}
			}
			sv.Config = append(sv.Config, cv)
		}
		view.Services = append(view.Services, sv)
	}
	for _, c := range m.Checks {
		view.Checks = append(view.Checks, planCheckView{Name: c.Name, Service: c.Service, Status: c.Status, Detail: c.Detail})
	}
	return view
}
