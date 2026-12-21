package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"time"

	"go.yaml.in/yaml/v3"

	"github.com/rcss-labs/yumdrake/internal/assistantproxy"
	"github.com/rcss-labs/yumdrake/internal/auth"
	"github.com/rcss-labs/yumdrake/internal/handoff"
	"github.com/rcss-labs/yumdrake/internal/logs"
	"github.com/rcss-labs/yumdrake/internal/manifest"
	"github.com/rcss-labs/yumdrake/internal/spec"
	"github.com/rcss-labs/yumdrake/internal/store"
)

const (
	// handoffLogPages bounds how far into a step's log the tail is looked for.
	handoffLogPages = 30
	handoffServices = 5
)

type handoffView struct {
	Headline  string         `json:"headline"`
	Prompt    string         `json:"prompt"`
	Files     []handoff.File `json:"files"`
	Truncated bool           `json:"truncated"`
}

// getRunHandoff serves GET /api/v1/runs/{id}/handoff: what is known about the
// run, as a prompt to paste and as files for the CLI (see package handoff).
// Like the run itself it needs view; the log needs view_logs on the run's
// target (without it the logs are left out and the bundle says so); the job
// definition and the services are left out without view_inventory; the data
// policy of the run's label decides what else is sent (send none: states only;
// redact: values masked).
func (s *server) getRunHandoff(w http.ResponseWriter, r *http.Request) {
	run, ok := s.runFromPath(w, r)
	if !ok {
		return
	}
	principal, ok := s.principal(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	settings, err := store.LoadAssistantSettings(ctx, s.Pool)
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	if !assistantFeatureAllowed(w, settings, assistantproxy.TaskClaudeHandoff) {
		return
	}
	label := assistantproxy.PolicyFor(settings.Policy, run.Label)
	in := handoff.Input{
		Policy:     handoff.Policy{SendNone: label.Send == store.SendNone, Redact: label.Redact},
		LogsDenied: !principal.Can(auth.ViewLogs, targetOfRun(run)),
	}
	detail, err := s.buildDetail(ctx, run)
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	in.Run = handoffRun(detail)
	in.Steps = make([]handoff.Step, 0, len(detail.Steps))
	for _, st := range detail.Steps {
		in.Steps = append(in.Steps, handoff.Step{Name: st.Name, Use: st.Use, AllowFailure: st.AllowFailure})
	}
	in.Legs = make([]handoff.Leg, 0, len(detail.Legs))
	for _, l := range detail.Legs {
		step := l.Step
		if l.Kind == "resolve" {
			step = "(plan)"
		}
		in.Legs = append(in.Legs, handoff.Leg{Step: step, Service: l.Service, Version: l.Version, State: l.State, Try: l.Try,
			Allowed: l.Allowed, FailureShort: l.FailureShort, FailureDetail: l.FailureDetail})
	}
	if !in.Policy.SendNone {
		if !in.LogsDenied {
			if err := s.fillHandoffLogs(ctx, run.ID, detail.Legs, in.Legs); err != nil {
				s.internalError(w, r, err)
				return
			}
		}
		in.Plan = handoffPlan(run)
		if principal.Can(auth.ViewInventory, auth.Target{}) {
			in.JobYAML = asYAML(run.JobSnapshot)
			in.Services = s.handoffServices(ctx, run, detail.Summary.Failures)
		}
	}
	bundle := handoff.Build(in)
	files := bundle.Files
	if files == nil {
		files = []handoff.File{}
	}
	writeJSON(w, http.StatusOK, handoffView{Headline: bundle.Headline, Prompt: bundle.Prompt, Files: files, Truncated: bundle.Truncated})
}

func handoffRun(d runDetailView) handoff.Run {
	at := func(t *time.Time) string {
		if t == nil {
			return ""
		}
		return t.UTC().Format(time.RFC3339)
	}
	return handoff.Run{
		ID: d.ID, Kind: d.Kind, Job: d.JobID, JobName: d.JobName, Environment: d.Environment, Label: d.Label,
		State: d.State, WaitReason: d.WaitReason, EndReason: d.EndReason, RequestedBy: d.RequestedByName, Via: d.Via,
		JobCommit: d.JobCommit, InventoryCommit: d.InventoryCommit,
		CreatedAt: d.CreatedAt.UTC().Format(time.RFC3339), StartedAt: at(d.StartedAt), FinishedAt: at(d.FinishedAt),
	}
}

// fillHandoffLogs reads the log of the first legs that will get a tail
// (failed, running or needing reconciliation) and keeps their last lines.
func (s *server) fillHandoffLogs(ctx context.Context, runID int64, views []legView, legs []handoff.Leg) error {
	wanted := 0
	for i, l := range views {
		if wanted == handoff.MaxLogLegs {
			break
		}
		if l.Allowed || l.StepID == nil || !handoff.WantsLog(l.State) {
			continue
		}
		wanted++
		tail, err := s.legLogTail(ctx, runID, l)
		if err != nil {
			return err
		}
		legs[i].Log = tail
	}
	return nil
}

func (s *server) legLogTail(ctx context.Context, runID int64, leg legView) ([]string, error) {
	filter := logs.Filter{StepID: leg.StepID, Service: leg.Service}
	var tail []string
	cursor := logs.Cursor("")
	for range handoffLogPages {
		page, err := s.Logs.Read(ctx, runID, filter, cursor, maxLogLimit)
		if err != nil {
			return nil, err
		}
		for _, line := range page.Lines {
			if line.LegID != leg.ID {
				continue
			}
			tail = append(tail, line.Text)
			if len(tail) > 2*handoff.LogTailLines { // keep memory bounded; the builder takes the last lines
				tail = append([]string(nil), tail[len(tail)-handoff.LogTailLines:]...)
			}
		}
		if len(page.Lines) == 0 || page.Next == cursor {
			break
		}
		cursor = page.Next
	}
	return tail, nil
}

// asYAML shows stored JSON as YAML, the way a job or an inventory is written; the JSON is used when it does not convert.
func asYAML(raw []byte) string {
	if len(raw) == 0 {
		return ""
	}
	var generic any
	if err := json.Unmarshal(raw, &generic); err != nil {
		return string(raw)
	}
	out, err := yaml.Marshal(generic)
	if err != nil {
		return string(raw)
	}
	return string(out)
}

// handoffServices are the inventory entries of the services that failed, else of the first services of the plan.
func (s *server) handoffServices(ctx context.Context, run store.Run, failures []failureView) []handoff.Service {
	if run.InventorySnapshotID == 0 {
		return nil
	}
	snapshot, err := store.SnapshotByID(ctx, s.Pool, run.InventorySnapshotID)
	if err != nil {
		if !errors.Is(err, store.ErrNotFound) {
			s.Log.Warn("handoff: read inventory snapshot", "run", run.ID, "error", err)
		}
		return nil
	}
	var inventory spec.Inventory
	if json.Unmarshal(snapshot.Inventory, &inventory) != nil {
		return nil
	}
	var names []string
	seen := map[string]bool{}
	add := func(name string) {
		if name != "" && !seen[name] {
			seen[name] = true
			names = append(names, name)
		}
	}
	for _, f := range failures {
		add(f.Service)
	}
	if len(names) == 0 && len(run.Manifest) > 0 {
		var m manifest.Manifest
		if json.Unmarshal(run.Manifest, &m) == nil {
			for _, svc := range m.Services {
				add(svc.Name)
			}
		}
	}
	sort.Strings(names)
	var out []handoff.Service
	for _, name := range names {
		entry, found := inventory.Services[name]
		if !found || len(out) == handoffServices {
			continue
		}
		raw, err := json.Marshal(entry)
		if err != nil {
			continue
		}
		out = append(out, handoff.Service{Name: name, YAML: asYAML(raw)})
	}
	return out
}

// handoffPlan writes the plan of the run in words: what each service goes from and to, its config changes and the checks.
func handoffPlan(run store.Run) string {
	if len(run.Manifest) == 0 {
		return ""
	}
	var m manifest.Manifest
	if json.Unmarshal(run.Manifest, &m) != nil {
		return ""
	}
	view := planOf(m)
	var b strings.Builder
	for _, svc := range view.Services {
		fmt.Fprintf(&b, "service %s (group %s): %s -> %s", svc.Name, svc.Group, orNone(svc.PreviousVersion), orNone(svc.Version))
		if svc.ImageDigest != "" {
			fmt.Fprintf(&b, ", image %s", svc.ImageDigest)
		}
		if svc.ECSService != "" {
			fmt.Fprintf(&b, ", ECS service %s", svc.ECSService)
		}
		b.WriteString("\n")
		for _, c := range svc.Config {
			fmt.Fprintf(&b, "  config %s %s: %s -> %s\n", c.Kind, c.Name, c.Change, c.Destination)
		}
	}
	for _, c := range view.Checks {
		fmt.Fprintf(&b, "check %s", c.Name)
		if c.Service != "" {
			fmt.Fprintf(&b, " (%s)", c.Service)
		}
		fmt.Fprintf(&b, ": %s", c.Status)
		if c.Detail != "" {
			fmt.Fprintf(&b, " - %s", c.Detail)
		}
		b.WriteString("\n")
	}
	return b.String()
}

func orNone(s string) string {
	if s == "" {
		return "(none)"
	}
	return s
}
