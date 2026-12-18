package terraducktel

import (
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

// summarize reads the plan of the run (its graph and the gates of its
// timeline), fills the result and logs the summary. The timeline is read
// without output (the client never asks for it), so a gate shows its status.
// An error means the counts are not known: the caller must not take zero
// changes from them.
func (l *leg) summarize(run tdt.Run) error {
	graph, err := l.cl.Graph(l.ctx, l.res.RunID)
	if err != nil {
		l.log("error", "The plan of the TerraDuckTel run could not be read: "+errText(err))
		l.sumErr = err
		return err
	}
	l.res.Add, l.res.Change, l.res.Destroy = graph.Summary.Add, graph.Summary.Change, graph.Summary.Destroy
	l.changes = nil
	for _, node := range graph.Nodes {
		if changeActions[node.Change] {
			l.changes = append(l.changes, Change{Address: node.Address, Action: node.Change})
		}
	}
	l.res.Changes = l.changes[:min(len(l.changes), storedChanges)]

	l.res.Checks = nil
	if steps, err := l.cl.Steps(l.ctx, l.res.RunID, 0); err != nil {
		l.log("warn", "The checks of the TerraDuckTel run could not be read: "+errText(err))
	} else {
		for _, step := range steps {
			if checkNames[step.Name] {
				l.res.Checks = append(l.res.Checks, Check{Name: step.Name, Status: step.Status, Detail: firstLine(step.Output)})
			}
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
