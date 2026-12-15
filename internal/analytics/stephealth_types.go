package analytics

import "time"

// StepHealthFilter scopes the step health report. Label, Environment and
// Channel are "" for any; Channel is the Slack channel the job names in
// notify.slack (the team), read from the run's job snapshot. Days is 7, 14 or
// 30 and, as on the overview, means that many whole UTC days ending today (to
// now).
type StepHealthFilter struct {
	Label, Environment, Channel string
	Days                        int
}

// StepHealth is the step health report: one row per step type (use) and
// service, sorted by time lost, most first.
type StepHealth struct {
	From, To time.Time
	Rows     []StepHealthRow
}

// StepHealthRow is how one step type did for one service in the period.
// Service is "" for a step that is not run per service.
//
// An attempt is one try of a leg: a leg on try 3 made 3 attempts. Retried
// counts the retries of the same thing: each later try of a retried step, and
// each failed leg whose next attempt (the next finished leg of the same step
// name, use and service in a later run of the same job and environment) had no
// change. PassedOnRetry counts the retries that passed. Flaky is
// PassedOnRetry > 0: it failed, then passed with nothing changed.
type StepHealthRow struct {
	Use, Service   string
	Attempts       int
	FailedAttempts int
	FailureRate    float64 // FailedAttempts / Attempts; a row always has an attempt
	Retried        int
	PassedOnRetry  int
	// PassOnRetryRate is PassedOnRetry / Retried; nil when nothing was retried.
	PassOnRetryRate *float64
	// MedianDuration and P90Duration are over the legs' last tries; nil when
	// no leg has both a start and an end.
	MedianDuration, P90Duration *time.Duration
	TimeLost                    time.Duration
	Flaky                       bool
}

// FailingRunsFilter picks the recent failing runs of one row of the report.
// Limit is 1..50.
type FailingRunsFilter struct {
	StepHealthFilter
	Use, Service string
	Limit        int
}

// RetryOutcome is what happened after a failure of a FailingRun.
type RetryOutcome string

const (
	// RetryNone: the failure was not retried (yet).
	RetryNone RetryOutcome = ""
	// RetryPassedInRun: a later try of the same leg passed.
	RetryPassedInRun RetryOutcome = "passed_in_run"
	// RetryPassed: the next attempt, in RetryRunID, passed with no change.
	RetryPassed RetryOutcome = "passed"
	// RetryFailedAgain: the next attempt, in RetryRunID, had no change and failed.
	RetryFailedAgain RetryOutcome = "failed_again"
	// RetryChanged: the next attempt, in RetryRunID, had a change (job or
	// inventory commit, inputs or version), so it is not a retry of the same thing.
	RetryChanged RetryOutcome = "changed"
)

// FailingRun is a run in which the step failed at least once: its leg ended
// failed, or it passed on a later try. FailureShort is "" for a leg that
// passed on a later try (a new try clears the failure).
type FailingRun struct {
	RunID                   int64
	Job, Environment, Label string
	Step                    string // the step's name in the job
	Try                     int
	State                   string // the leg's final state: "failed" or "succeeded"
	FailureShort            string
	At                      time.Time // when the leg finished
	Retry                   RetryOutcome
	RetryRunID              *int64 // set for RetryPassed, RetryFailedAgain and RetryChanged
}

// StepStats are the figures of a group of counted legs, with the definitions
// of StepHealthRow: attempts, retried, passed on retry, flaky and time lost.
type StepStats struct {
	Attempts       int
	FailedAttempts int
	FailureRate    float64
	Retried        int
	PassedOnRetry  int
	// PassOnRetryRate is PassedOnRetry / Retried; nil when nothing was retried.
	PassOnRetryRate *float64
	// MedianDuration and P90Duration are over the legs' last tries, taken
	// across the whole group (not combined from smaller groups); nil when no
	// leg has both a start and an end.
	MedianDuration, P90Duration *time.Duration
	TimeLost                    time.Duration
	Flaky                       bool
}

// DayCount is the failed attempts of one UTC day. PassedOnRetry are those
// whose step later passed on a retry (in the run, or in the next run with
// nothing changed); Failed are the rest. The day is the one the leg finished.
type DayCount struct {
	Date                  time.Time // midnight UTC
	Failed, PassedOnRetry int
}

// StepTypeRow is how one step type did for all its services and jobs.
// Services counts the distinct services (0 when the step is not run per
// service) and Jobs the distinct jobs that ran it. Daily has one entry per day
// of the period, oldest first.
type StepTypeRow struct {
	StepStats
	Use            string
	Services, Jobs int
	Daily          []DayCount
}

// StepTypes is the step health report with one row per step type, sorted by
// time lost, most first. Daily sums the rows' days.
type StepTypes struct {
	From, To time.Time
	Types    []StepTypeRow
	Daily    []DayCount
}

// BreakdownBy picks what a step type is broken down by.
type BreakdownBy string

const (
	ByService BreakdownBy = "service"
	ByJob     BreakdownBy = "job"
)

// StepBreakdownFilter scopes the breakdown of one step type.
type StepBreakdownFilter struct {
	StepHealthFilter
	Use string
	By  BreakdownBy
}

// StepGroupRow is how a step type did for one service (Name "" for a step not
// run per service) or one job. LastFailure is when the newest leg with a
// failed attempt finished; nil when it never failed.
type StepGroupRow struct {
	StepStats
	Name        string
	LastFailure *time.Time
}

// StepBreakdown is one step type split by service or by job, sorted by time
// lost, most first. Summary is the step type as a whole; it has no attempts
// when the step type did not run in the period.
type StepBreakdown struct {
	From, To time.Time
	Use      string
	By       BreakdownBy
	Summary  StepTypeRow
	Groups   []StepGroupRow
}

// StepRunsFilter picks the runs of one step type for one service (By
// ByService, Name "" for a step not run per service) or one job. Limit is
// 1..MaxStepRuns.
type StepRunsFilter struct {
	StepHealthFilter
	Use   string
	By    BreakdownBy
	Name  string
	Limit int
}

// RunOutcome is how a step did in a run: Passed on its first try, PassedOnRetry
// on a later try of the same leg, or Failed (the leg ended failed).
type RunOutcome string

const (
	OutcomePassed        RunOutcome = "passed" //nolint:gosec // G101: an outcome name, not a credential
	OutcomePassedOnRetry RunOutcome = "passed_on_retry"
	OutcomeFailed        RunOutcome = "failed"
)

// StepRun is one run of a step type for one service. FailureShort is "" unless
// the leg failed. Retry and RetryRunID are what FailingRun has, for a failed
// leg; RetryPassedInRun for a leg that passed on a later try.
type StepRun struct {
	RunID                   int64
	Job, Environment, Label string
	Step, Service           string
	Try                     int
	State                   string
	Outcome                 RunOutcome
	FailureShort            string
	At                      time.Time
	Duration                *time.Duration // the last try; nil without a start and an end
	Retry                   RetryOutcome
	RetryRunID              *int64
}

// StepRunsSummary counts every run of the selection, not only the Limit listed.
type StepRunsSummary struct {
	Runs, Failed, PassedOnRetry int
	// Flaky has the definition of StepHealthRow.Flaky: a try passed on a retry
	// in the run, or a failure was followed by a pass with nothing changed.
	Flaky                       bool
	MedianDuration, P90Duration *time.Duration
}

// StepRuns are the runs of one step type for one service or job, newest first.
type StepRuns struct {
	Summary StepRunsSummary
	Runs    []StepRun
}

// MaxStepRuns is the most runs LoadStepRuns lists.
const MaxStepRuns = 500
