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
