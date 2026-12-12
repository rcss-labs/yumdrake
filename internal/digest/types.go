// Package digest builds and sends each team's weekly digest. A team is a Slack
// channel that jobs name in notify.slack; its runs are the runs of those jobs
// (the channel in the run's job snapshot). The digest says what shipped, what
// failed and why, the restores, the slow and flaky steps and any drift, in one
// message to the channel. The assistant writes it when the team asks for it
// and the settings, the data policy and the budget allow; otherwise a template
// does.
package digest

import (
	"sort"
	"time"
)

// Limits of what a digest lists.
const (
	// MaxItems is how many entries one section lists; the rest are counted.
	MaxItems = 10
	// MaxSteps is how many slow and how many flaky steps are listed.
	MaxSteps = 3
	// Period is the time a digest covers: the week before its due moment.
	Period = 7 * 24 * time.Hour
	// CatchUp is how late a due digest is still built (an orchestrator that was
	// down). Older due moments are skipped.
	CatchUp = 12 * time.Hour
	// MaxTextRunes bounds the message text (Slack cuts at 40,000 characters).
	MaxTextRunes = 3500
)

// Facts is what happened to one team in one period. Every list is newest first
// and complete; the renderers cut them to MaxItems. Runs are deploys and
// restores whose job snapshot names Channel in notify.slack and whose
// coalesce(finished_at, created_at) is in [From, To).
type Facts struct {
	Channel  string
	From, To time.Time
	// Shipped are deploy runs that succeeded (state succeeded).
	Shipped []RunFact
	// Failed are deploy runs that ended failed, partially_succeeded or
	// needs_reconciliation.
	Failed []RunFact
	// Restores are restore runs that ran: any final state but rejected,
	// expired and invalidated.
	Restores []RunFact
	// SlowSteps are the step health rows (Channel, 7 days to To) with the
	// highest P90Duration, at most MaxSteps; FlakySteps those with Flaky,
	// most time lost first, at most MaxSteps.
	SlowSteps, FlakySteps []StepFact
	// Drift are the revalidate legs of the team's runs that failed because the
	// targets changed since planning.
	Drift []DriftFact
	// StepLabels are the distinct labels of the runs the step health report
	// counted. Those runs may be in no list above (cancelled, still running,
	// finished after To), but their step names are in SlowSteps and FlakySteps.
	StepLabels []string
}

// RunFact is one run as the digest tells it.
type RunFact struct {
	RunID       int64
	Job         string // the job's title
	Environment string
	Label       string
	State       string
	// Versions is engine.VersionsSummary of the run ("" when it has none).
	Versions   string
	FinishedAt time.Time
	// Reason is why a failed run failed: its first failed step and that leg's
	// failure_short ("deploy api: health check timed out"), else end_reason.
	// "" for a run that did not fail.
	Reason string
}

// StepFact is one row of the step health report.
type StepFact struct {
	Use, Service   string
	Attempts       int
	FailedAttempts int
	PassedOnRetry  int
	P90            time.Duration // 0 when unknown
	TimeLost       time.Duration
}

// DriftFact is one drift Yumdrake found: a revalidate leg that failed with
// engine.RevalidateDriftReason.
type DriftFact struct {
	RunID       int64
	Job         string
	Environment string
	Label       string
	Service     string
	At          time.Time
}

// Labels returns the distinct labels of every run, drift and counted step run
// in f, sorted.
func (f Facts) Labels() []string {
	seen := map[string]bool{}
	for _, runs := range [][]RunFact{f.Shipped, f.Failed, f.Restores} {
		for _, r := range runs {
			seen[r.Label] = true
		}
	}
	for _, d := range f.Drift {
		seen[d.Label] = true
	}
	for _, label := range f.StepLabels {
		seen[label] = true
	}
	if len(seen) == 0 {
		return nil
	}
	labels := make([]string, 0, len(seen))
	for label := range seen {
		labels = append(labels, label)
	}
	sort.Strings(labels)
	return labels
}

// Empty reports whether nothing happened in the period.
func (f Facts) Empty() bool {
	return len(f.Shipped) == 0 && len(f.Failed) == 0 && len(f.Restores) == 0 &&
		len(f.SlowSteps) == 0 && len(f.FlakySteps) == 0 && len(f.Drift) == 0
}
