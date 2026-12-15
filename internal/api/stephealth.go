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
		{"GET /api/v1/analytics/step-health/types", auth.View, s.getStepTypes},
		{"GET /api/v1/analytics/step-health/breakdown", auth.View, s.getStepBreakdown},
		{"GET /api/v1/analytics/step-health/runs", auth.View, s.getStepRuns},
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

// stepStatsFields are the figures shared by the rows of the drill-down responses.
type stepStatsFields struct {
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

func statsFields(st analytics.StepStats) stepStatsFields {
	return stepStatsFields{
		Attempts: st.Attempts, FailedAttempts: st.FailedAttempts, FailureRate: st.FailureRate,
		Retried: st.Retried, PassedOnRetry: st.PassedOnRetry, PassOnRetryRate: st.PassOnRetryRate,
		MedianSeconds: roundedSeconds(st.MedianDuration), P90Seconds: roundedSeconds(st.P90Duration),
		TimeLostSeconds: int64(math.Round(st.TimeLost.Seconds())), Flaky: st.Flaky,
	}
}

// stepDay is the failed attempts of one UTC day; Date is YYYY-MM-DD.
type stepDay struct {
	Date          string `json:"date"`
	Failed        int    `json:"failed"`
	PassedOnRetry int    `json:"passed_on_retry"`
}

func stepDays(days []analytics.DayCount) []stepDay {
	out := make([]stepDay, 0, len(days))
	for _, d := range days {
		out = append(out, stepDay{Date: d.Date.Format("2006-01-02"), Failed: d.Failed, PassedOnRetry: d.PassedOnRetry})
	}
	return out
}

type stepTypeRow struct {
	stepStatsFields
	Use      string    `json:"use"`
	Services int       `json:"services"`
	Jobs     int       `json:"jobs"`
	Daily    []stepDay `json:"daily"`
}

func typeRowResponse(r analytics.StepTypeRow) stepTypeRow {
	return stepTypeRow{stepStatsFields: statsFields(r.StepStats), Use: r.Use, Services: r.Services, Jobs: r.Jobs, Daily: stepDays(r.Daily)}
}

type stepTypesResponse struct {
	From  time.Time     `json:"from"`
	To    time.Time     `json:"to"`
	Types []stepTypeRow `json:"types"`
	Daily []stepDay     `json:"daily"`
}

// getStepTypes answers GET /api/v1/analytics/step-health/types?days=&label=&environment=
// with one row per step type and the failed attempts of each day.
func (s *server) getStepTypes(w http.ResponseWriter, r *http.Request) {
	principal, ok := s.principal(w, r)
	if !ok {
		return
	}
	filter, ok := s.stepHealthScope(w, r)
	if !ok {
		return
	}
	report, err := analytics.LoadStepTypes(r.Context(), s.Pool, principal, filter, s.Now())
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	out := stepTypesResponse{From: report.From, To: report.To, Types: []stepTypeRow{}, Daily: stepDays(report.Daily)}
	for _, row := range report.Types {
		out.Types = append(out.Types, typeRowResponse(row))
	}
	writeJSON(w, http.StatusOK, out)
}

type stepGroupRow struct {
	stepStatsFields
	Name          string     `json:"name"`
	LastFailureAt *time.Time `json:"last_failure_at"`
}

type stepBreakdownResponse struct {
	From    time.Time      `json:"from"`
	To      time.Time      `json:"to"`
	Use     string         `json:"use"`
	By      string         `json:"by"`
	Summary stepTypeRow    `json:"summary"`
	Groups  []stepGroupRow `json:"groups"`
}

// stepUse reads the use parameter of the breakdown and runs routes.
func stepUse(w http.ResponseWriter, r *http.Request) (string, bool) {
	use := r.URL.Query().Get("use")
	if use == "" {
		invalid(w, "use is required")
		return "", false
	}
	return use, true
}

// getStepBreakdown answers GET /api/v1/analytics/step-health/breakdown?use=&by=service|job
// with one step type split by service or by job, and the step type as a whole.
func (s *server) getStepBreakdown(w http.ResponseWriter, r *http.Request) {
	principal, ok := s.principal(w, r)
	if !ok {
		return
	}
	filter, ok := s.stepHealthScope(w, r)
	if !ok {
		return
	}
	use, ok := stepUse(w, r)
	if !ok {
		return
	}
	by := analytics.BreakdownBy(r.URL.Query().Get("by"))
	if by != analytics.ByService && by != analytics.ByJob {
		invalid(w, "by must be service or job")
		return
	}
	report, err := analytics.LoadStepBreakdown(r.Context(), s.Pool, principal, analytics.StepBreakdownFilter{StepHealthFilter: filter, Use: use, By: by}, s.Now())
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	out := stepBreakdownResponse{From: report.From, To: report.To, Use: report.Use, By: string(report.By), Summary: typeRowResponse(report.Summary), Groups: []stepGroupRow{}}
	for _, g := range report.Groups {
		out.Groups = append(out.Groups, stepGroupRow{stepStatsFields: statsFields(g.StepStats), Name: g.Name, LastFailureAt: g.LastFailure})
	}
	writeJSON(w, http.StatusOK, out)
}

type stepRunRow struct {
	RunID           int64     `json:"run_id"`
	Job             string    `json:"job"`
	Environment     string    `json:"environment"`
	Label           string    `json:"label"`
	Step            string    `json:"step"`
	Service         string    `json:"service"`
	Try             int       `json:"try"`
	State           string    `json:"state"`
	Outcome         string    `json:"outcome"`
	Failure         string    `json:"failure"`
	At              time.Time `json:"at"`
	DurationSeconds *int64    `json:"duration_seconds"`
	Retry           string    `json:"retry"`
	RetryRunID      *int64    `json:"retry_run_id"`
}

type stepRunsSummary struct {
	Runs          int    `json:"runs"`
	Failed        int    `json:"failed"`
	PassedOnRetry int    `json:"passed_on_retry"`
	Flaky         bool   `json:"flaky"`
	MedianSeconds *int64 `json:"median_seconds"`
	P90Seconds    *int64 `json:"p90_seconds"`
}

type stepRunsResponse struct {
	Summary stepRunsSummary `json:"summary"`
	Runs    []stepRunRow    `json:"runs"`
}

// getStepRuns answers GET /api/v1/analytics/step-health/runs?use=&service=|job=&limit=
// with the newest runs of that step type for one service (service= with no
// value is the step that is not run per service) or one job, passing or not,
// and the summary of all of them in the period.
func (s *server) getStepRuns(w http.ResponseWriter, r *http.Request) {
	principal, ok := s.principal(w, r)
	if !ok {
		return
	}
	filter, ok := s.stepHealthScope(w, r)
	if !ok {
		return
	}
	use, ok := stepUse(w, r)
	if !ok {
		return
	}
	query := r.URL.Query()
	job := query.Get("job")
	by, name := analytics.ByService, query.Get("service")
	switch {
	case query.Has("service") && job != "":
		invalid(w, "give service or job, not both")
		return
	case job != "":
		by, name = analytics.ByJob, job
	case !query.Has("service"):
		invalid(w, "service or job is required")
		return
	}
	limit := 100
	if query.Has("limit") {
		n, err := strconv.Atoi(query.Get("limit"))
		if err != nil || n < 1 || n > analytics.MaxStepRuns {
			invalid(w, "limit must be between 1 and "+strconv.Itoa(analytics.MaxStepRuns))
			return
		}
		limit = n
	}
	report, err := analytics.LoadStepRuns(r.Context(), s.Pool, principal, analytics.StepRunsFilter{
		StepHealthFilter: filter, Use: use, By: by, Name: name, Limit: limit,
	}, s.Now())
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	sum := report.Summary
	out := stepRunsResponse{
		Summary: stepRunsSummary{Runs: sum.Runs, Failed: sum.Failed, PassedOnRetry: sum.PassedOnRetry, Flaky: sum.Flaky,
			MedianSeconds: roundedSeconds(sum.MedianDuration), P90Seconds: roundedSeconds(sum.P90Duration)},
		Runs: []stepRunRow{},
	}
	for _, run := range report.Runs {
		out.Runs = append(out.Runs, stepRunRow{
			RunID: run.RunID, Job: run.Job, Environment: run.Environment, Label: run.Label, Step: run.Step, Service: run.Service,
			Try: run.Try, State: run.State, Outcome: string(run.Outcome), Failure: run.FailureShort, At: run.At,
			DurationSeconds: roundedSeconds(run.Duration), Retry: string(run.Retry), RetryRunID: run.RetryRunID,
		})
	}
	writeJSON(w, http.StatusOK, out)
}
