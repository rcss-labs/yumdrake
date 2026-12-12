package api

import (
	"math"
	"net/http"
	"strconv"
	"time"

	"github.com/rcss-labs/yumdrake/internal/analytics"
	"github.com/rcss-labs/yumdrake/internal/auth"
)

func (s *server) stepHealthRoutes() []routeDef {
	return []routeDef{
		{"GET /api/v1/analytics/step-health", auth.View, s.getStepHealth},
		{"GET /api/v1/analytics/step-health/failures", auth.View, s.getStepFailingRuns},
	}
}

type stepHealthResponse struct {
	From  time.Time       `json:"from"`
	To    time.Time       `json:"to"`
	Steps []stepHealthRow `json:"steps"`
}

type stepHealthRow struct {
	Use             string   `json:"use"`
	Service         string   `json:"service"`
	Attempts        int      `json:"attempts"`
	FailedAttempts  int      `json:"failed_attempts"`
	FailureRate     float64  `json:"failure_rate"`
	Retried         int      `json:"retried"`
	PassedOnRetry   int      `json:"passed_on_retry"`
	PassOnRetryRate *float64 `json:"pass_on_retry_rate"`
	MedianSeconds   *int64   `json:"median_seconds"`
	P90Seconds      *int64   `json:"p90_seconds"`
	TimeLostSeconds int64    `json:"time_lost_seconds"`
	Flaky           bool     `json:"flaky"`
}

type failingRunsResponse struct {
	Runs []failingRunRow `json:"runs"`
}

type failingRunRow struct {
	RunID       int64     `json:"run_id"`
	Job         string    `json:"job"`
	Environment string    `json:"environment"`
	Label       string    `json:"label"`
	Step        string    `json:"step"`
	Try         int       `json:"try"`
	State       string    `json:"state"`
	Failure     string    `json:"failure"`
	At          time.Time `json:"at"`
	Retry       string    `json:"retry"`
	RetryRunID  *int64    `json:"retry_run_id"`
}

// stepHealthScope reads the days, label and environment query parameters of
// the step health routes. It writes the error response and reports false when
// they are not valid.
func (s *server) stepHealthScope(w http.ResponseWriter, r *http.Request) (analytics.StepHealthFilter, bool) {
	query := r.URL.Query()
	days := defaultOverviewDays
	if query.Has("days") {
		n, err := strconv.Atoi(query.Get("days"))
		if err != nil || (n != 7 && n != 14 && n != 30) {
			invalid(w, "days must be 7, 14 or 30")
			return analytics.StepHealthFilter{}, false
		}
		days = n
	}
	filter := analytics.StepHealthFilter{Label: query.Get("label"), Environment: query.Get("environment"), Days: days}
	if filter.Label == "" && filter.Environment == "" {
		return filter, true
	}
	_, inventory, _, active, err := s.inventoryView(r.Context())
	if err != nil {
		s.internalError(w, r, err)
		return analytics.StepHealthFilter{}, false
	}
	if filter.Label != "" {
		known := false
		if active {
			for _, environment := range inventory.Environments {
				known = known || environment.Label == filter.Label
			}
		}
		if !known {
			invalid(w, "unknown label")
			return analytics.StepHealthFilter{}, false
		}
	}
	if filter.Environment != "" {
		found := false
		var label string
		if active {
			for _, environment := range inventory.Environments {
				if environment.Name == filter.Environment {
					found, label = true, environment.Label
				}
			}
		}
		if !found {
			invalid(w, "unknown environment")
			return analytics.StepHealthFilter{}, false
		}
		if filter.Label != "" && label != filter.Label {
			invalid(w, "environment is not in that label")
			return analytics.StepHealthFilter{}, false
		}
	}
	return filter, true
}

// getStepHealth answers GET /api/v1/analytics/step-health?days=&label=&environment=.
func (s *server) getStepHealth(w http.ResponseWriter, r *http.Request) {
	principal, ok := s.principal(w, r)
	if !ok {
		return
	}
	filter, ok := s.stepHealthScope(w, r)
	if !ok {
		return
	}
	report, err := analytics.LoadStepHealth(r.Context(), s.Pool, principal, filter, s.Now())
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	out := stepHealthResponse{From: report.From, To: report.To, Steps: []stepHealthRow{}}
	for _, row := range report.Rows {
		out.Steps = append(out.Steps, stepHealthRow{
			Use: row.Use, Service: row.Service,
			Attempts: row.Attempts, FailedAttempts: row.FailedAttempts, FailureRate: row.FailureRate,
			Retried: row.Retried, PassedOnRetry: row.PassedOnRetry, PassOnRetryRate: row.PassOnRetryRate,
			MedianSeconds: roundedSeconds(row.MedianDuration), P90Seconds: roundedSeconds(row.P90Duration),
			TimeLostSeconds: int64(math.Round(row.TimeLost.Seconds())), Flaky: row.Flaky,
		})
	}
	writeJSON(w, http.StatusOK, out)
}

// getStepFailingRuns answers GET /api/v1/analytics/step-health/failures?use=&service=&limit=
// with the newest runs in which that step failed, within the same days, label and environment.
func (s *server) getStepFailingRuns(w http.ResponseWriter, r *http.Request) {
	principal, ok := s.principal(w, r)
	if !ok {
		return
	}
	filter, ok := s.stepHealthScope(w, r)
	if !ok {
		return
	}
	query := r.URL.Query()
	use := query.Get("use")
	if use == "" {
		invalid(w, "use is required")
		return
	}
	limit := 20
	if query.Has("limit") {
		n, err := strconv.Atoi(query.Get("limit"))
		if err != nil || n < 1 || n > 50 {
			invalid(w, "limit must be between 1 and 50")
			return
		}
		limit = n
	}
	runs, err := analytics.LoadFailingRuns(r.Context(), s.Pool, principal, analytics.FailingRunsFilter{
		StepHealthFilter: filter, Use: use, Service: query.Get("service"), Limit: limit,
	}, s.Now())
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	out := failingRunsResponse{Runs: []failingRunRow{}}
	for _, run := range runs {
		out.Runs = append(out.Runs, failingRunRow{
			RunID: run.RunID, Job: run.Job, Environment: run.Environment, Label: run.Label,
			Step: run.Step, Try: run.Try, State: run.State, Failure: run.FailureShort,
			At: run.At, Retry: string(run.Retry), RetryRunID: run.RetryRunID,
		})
	}
	writeJSON(w, http.StatusOK, out)
}
