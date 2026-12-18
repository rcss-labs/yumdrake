package terraducktel

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"

	tdt "github.com/rcss-labs/yumdrake/internal/terraducktel"
)

const (
	shownChanges   = 50
	storedChanges  = 200
	maxCheckDetail = 200
)

// checkNames are the gates of TerraDuckTel's run timeline the summary shows.
var checkNames = map[string]bool{"OPA Policy Check": true, "Checkov Security Scan": true, "Cost Estimation": true}

var changeActions = map[string]bool{"create": true, "update": true, "delete": true, "replace": true}

// planStepName is the entry of the run's timeline that holds the plan's counts.
const planStepName = "Terraform Plan"

// planStepCounts reads the counts TerraDuckTel's executor stamps on the
// successful "Terraform Plan" step ({"add":n,"change":n,"destroy":n}).
func planStepCounts(steps []tdt.RunStep) (tdt.GraphSummary, bool) {
	for _, step := range steps {
		if step.Name != planStepName || step.Status != "success" || step.SummaryJSON == "" {
			continue
		}
		var counts struct {
			Add, Change, Destroy *int
		}
		if json.Unmarshal([]byte(step.SummaryJSON), &counts) != nil || counts.Add == nil || counts.Change == nil || counts.Destroy == nil {
			continue
		}
		return tdt.GraphSummary{Add: *counts.Add, Change: *counts.Change, Destroy: *counts.Destroy}, true
	}
	return tdt.GraphSummary{}, false
}

// summarize reads the plan of the run (its graph and the gates of its
// timeline), fills the result and logs the summary. The timeline is read
// without output (the client never asks for it), so a gate shows its status.
// An error means the counts are not known: the caller must not take zero
// changes from them.
func (l *leg) summarize(run tdt.Run) error {
	steps, stepsErr := l.cl.Steps(l.ctx, l.res.RunID, 0)
	if stepsErr != nil {
		l.log("warn", "The checks of the TerraDuckTel run could not be read: "+errText(stepsErr))
	}
	graph, err := l.cl.Graph(l.ctx, l.res.RunID)
	if err != nil {
		l.log("error", "The plan of the TerraDuckTel run could not be read: "+errText(err))
		l.sumErr = err
		return err
	}
	l.res.Add, l.res.Change, l.res.Destroy = graph.Summary.Add, graph.Summary.Change, graph.Summary.Destroy
	if len(graph.Nodes) == 0 && l.res.Add+l.res.Change+l.res.Destroy == 0 {
		// TerraDuckTel answers 0/0/0 for a run that wrote no plan_json, so an
		// empty graph says nothing: only the plan step can confirm the counts.
		counts, ok := planStepCounts(steps)
		if !ok {
			err := errors.New("TerraDuckTel's graph of the run is empty and its plan step has no counts, so \"no changes\" cannot be told from an unreadable plan")
			l.log("error", "The plan of the TerraDuckTel run could not be read: "+err.Error())
			l.sumErr = err
			return err
		}
		l.res.Add, l.res.Change, l.res.Destroy = counts.Add, counts.Change, counts.Destroy
	}
	l.changes = nil
	for _, node := range graph.Nodes {
		if changeActions[node.Change] {
			l.changes = append(l.changes, Change{Address: node.Address, Action: node.Change})
		}
	}
	l.res.Changes = l.changes[:min(len(l.changes), storedChanges)]

	l.res.Checks = nil
	for _, step := range steps {
		if checkNames[step.Name] {
			l.res.Checks = append(l.res.Checks, Check{Name: step.Name, Status: step.Status, Detail: firstLine(step.Output)})
		}
	}

	text := l.summaryText(run)
	l.summary = text
	for _, line := range strings.Split(text, "\n") {
		l.log("info", line)
	}
	return nil
}

func (l *leg) summaryText(run tdt.Run) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Plan: %d to add, %d to change, %d to destroy.", l.res.Add, l.res.Change, l.res.Destroy)
	for i, c := range l.changes {
		if i == shownChanges {
			fmt.Fprintf(&b, "\n  and %d more", len(l.changes)-shownChanges)
			break
		}
		fmt.Fprintf(&b, "\n  %s %s", c.Action, c.Address)
	}
	for _, c := range l.res.Checks {
		fmt.Fprintf(&b, "\n%s: %s", c.Name, c.Status)
		if c.Detail != "" {
			b.WriteString(" - " + c.Detail)
		}
	}
	if run.PolicyStatus != "" {
		fmt.Fprintf(&b, "\nPolicy status: %s", run.PolicyStatus)
	}
	fmt.Fprintf(&b, "\nTerraDuckTel run: %s", l.res.RunURL)
	return b.String()
}

// firstLine is the first line of text, at most maxCheckDetail characters.
func firstLine(text string) string {
	line, _, _ := strings.Cut(strings.TrimSpace(text), "\n")
	return truncate(strings.TrimSpace(line), maxCheckDetail)
}

func truncate(text string, n int) string {
	if utf8.RuneCountInString(text) <= n {
		return text
	}
	runes := []rune(text)
	return string(runes[:n]) + "…"
}
