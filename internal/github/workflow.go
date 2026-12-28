package github

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"

	"go.yaml.in/yaml/v3"
)

// This file is what the github-workflow step needs of GitHub Actions: look at
// a workflow, start it once, find the run that start made, follow it, and ask
// for it to be cancelled.

// ErrDispatchUnanswered is the cause of an error from StartWorkflow when the
// start request got no answer that says whether the workflow was started: the
// connection broke, the request timed out or GitHub answered with a server
// error. The workflow may be running. Check it with IsDispatchUnanswered.
var ErrDispatchUnanswered = errors.New("github: the request to start the workflow got no answer")

// ErrRunNotCancellable is returned by CancelWorkflowRun for a run that is
// already finished (GitHub answers 409).
var ErrRunNotCancellable = errors.New("github: the workflow run cannot be cancelled")

// ErrProbeStartedRun is returned by CanStartWorkflows when GitHub accepted the
// request to start the workflow on a branch that cannot exist: a run was
// started by the check itself.
var ErrProbeStartedRun = errors.New("github: the permission check started a run of the workflow")

// IsDispatchUnanswered says whether the start request may have started the
// workflow although no answer said so.
func IsDispatchUnanswered(err error) bool { return errors.Is(err, ErrDispatchUnanswered) }

// DispatchRejectedError is GitHub's answer that it did not start the workflow:
// a 4xx status. Message is GitHub's own text, shortened.
type DispatchRejectedError struct {
	Status  int
	Message string
	path    string
}

func (e *DispatchRejectedError) Error() string {
	text := fmt.Sprintf("github: POST %s: refused with status %d", e.path, e.Status)
	if e.Message != "" {
		text += ": " + e.Message
	}
	return text
}

// Unwrap makes a 404 match ErrNotFound.
func (e *DispatchRejectedError) Unwrap() error {
	if e.Status == http.StatusNotFound {
		return ErrNotFound
	}
	return nil
}

// StartedRun is what GitHub says about a start request it accepted.
type StartedRun struct {
	// RunID is the id of the run the request created; 0 when GitHub did not
	// say (API versions before 2026-03-10 answer 204 with no body).
	RunID   int64
	HTMLURL string
}

// WorkflowRun is one run of a workflow.
type WorkflowRun struct {
	ID         int64
	Status     string // queued, in_progress, completed, ...
	Conclusion string // success, failure, cancelled, skipped, timed_out, neutral, ... ("" until completed)
	HTMLURL    string
	Event      string
	HeadBranch string
	CreatedAt  time.Time
	ActorLogin string
}

// WorkflowJob is one job of a run.
type WorkflowJob struct {
	ID         int64
	Name       string
	Status     string
	Conclusion string
	HTMLURL    string
	Steps      []WorkflowJobStep
}

// WorkflowJobStep is one step of a job.
type WorkflowJobStep struct {
	Number      int
	Name        string
	Status      string
	Conclusion  string
	StartedAt   time.Time
	CompletedAt time.Time
}

var workflowFilePattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,254}\.ya?ml$`)

func validWorkflowFile(file string) error {
	if !workflowFilePattern.MatchString(file) {
		return fmt.Errorf("github: workflow %q must be a file name such as smoke.yml", file)
	}
	return nil
}

// workflowPath is "/repos/o/r/actions/workflows/<file>".
func workflowPath(repo, file string) (string, error) {
	rp, err := repoPath(repo)
	if err != nil {
		return "", err
	}
	if err := validWorkflowFile(file); err != nil {
		return "", err
	}
	return rp + "/actions/workflows/" + url.PathEscape(file), nil
}

func runPath(repo string, runID int64) (string, error) {
	rp, err := repoPath(repo)
	if err != nil {
		return "", err
	}
	if runID <= 0 {
		return "", errors.New("github: run id must be positive")
	}
	return rp + "/actions/runs/" + strconv.FormatInt(runID, 10), nil
}

// DefaultBranch returns the name of the repository's default branch.
func (c *Client) DefaultBranch(ctx context.Context, repo string) (string, error) {
	rp, err := repoPath(repo)
	if err != nil {
		return "", err
	}
	body, err := c.get(ctx, rp, "")
	if err != nil {
		return "", err
	}
	var resp struct {
		DefaultBranch string `json:"default_branch"`
	}
	if err := json.Unmarshal(body, &resp); err != nil || resp.DefaultBranch == "" {
		return "", errors.New("github: repository response could not be decoded")
	}
	return resp.DefaultBranch, nil
}

// ReadWorkflowFile returns the text of .github/workflows/<file> at ref, a
// branch, tag or commit. A workflow that is not there is ErrNotFound.
func (c *Client) ReadWorkflowFile(ctx context.Context, repo, ref, file string) ([]byte, error) {
	if err := validWorkflowFile(file); err != nil {
		return nil, err
	}
	return c.ReadFile(ctx, repo, ref, ".github/workflows/"+file)
}

// WorkflowCanBeStartedByHand says whether the workflow file lists the
// workflow_dispatch trigger under on, as a word, a list or a mapping.
func WorkflowCanBeStartedByHand(content []byte) (bool, error) {
	var doc yaml.Node
	if err := yaml.Unmarshal(content, &doc); err != nil {
		return false, errors.New("github: the workflow file is not valid YAML")
	}
	if len(doc.Content) == 0 || doc.Content[0].Kind != yaml.MappingNode {
		return false, nil
	}
	top := doc.Content[0]
	for i := 0; i+1 < len(top.Content); i += 2 {
		// YAML 1.1 reads an unquoted on as true; GitHub accepts it either way.
		if key := top.Content[i]; key.Value != "on" && key.Value != "true" {
			continue
		}
		trigger := top.Content[i+1]
		switch trigger.Kind {
		case yaml.ScalarNode:
			return trigger.Value == "workflow_dispatch", nil
		case yaml.SequenceNode:
			for _, item := range trigger.Content {
				if item.Kind == yaml.ScalarNode && item.Value == "workflow_dispatch" {
					return true, nil
				}
			}
		case yaml.MappingNode:
			for j := 0; j+1 < len(trigger.Content); j += 2 {
				if trigger.Content[j].Value == "workflow_dispatch" {
					return true, nil
				}
			}
		}
		return false, nil
	}
	return false, nil
}

// StartWorkflow asks GitHub to start the workflow file on ref with inputs. It
// sends the request once and never again: the caller decides what a request
// without an answer means (see IsDispatchUnanswered). An error that is not
// unanswered means GitHub did not start anything. The inputs go into the body
// as data; nothing in them reaches the address.
func (c *Client) StartWorkflow(ctx context.Context, repo, file, ref string, inputs map[string]string) (StartedRun, error) {
	path, err := workflowPath(repo, file)
	if err != nil {
		return StartedRun{}, err
	}
	if ref == "" {
		return StartedRun{}, errors.New("github: ref must not be empty")
	}
	payload := map[string]any{"ref": ref}
	if len(inputs) > 0 {
		payload["inputs"] = inputs
	}
	status, body, err := c.dispatch(ctx, path+"/dispatches", payload)
	if err != nil {
		return StartedRun{}, err
	}
	run := StartedRun{}
	if status == http.StatusOK {
		var resp struct {
			RunID   int64  `json:"workflow_run_id"`
			HTMLURL string `json:"html_url"`
		}
		// An answer that says "started" is not undone by text we cannot read.
		if json.Unmarshal(body, &resp) == nil && resp.RunID > 0 {
			run = StartedRun{RunID: resp.RunID, HTMLURL: resp.HTMLURL}
		}
	}
	return run, nil
}

// dispatchAPIVersion is the GitHub API version of a start request. From this
// version on the answer names the run; without the header GitHub uses an older
// version, whose answer is 204 with no body, and no run could be followed.
const dispatchAPIVersion = "2026-03-10"

// permissionProbePrefix starts the name of the branch CanStartWorkflows asks
// for; a branch with it does not exist.
const permissionProbePrefix = "yumdrake-permission-check-"

// CanStartWorkflows says whether the connection may start workflows in repo
// (Actions read and write). A GitHub App's installation token states its
// permissions, so they are read from there and nothing is sent. A token does
// not, so for it GitHub is asked to start the workflow on a branch that does
// not exist: with the permission the answer is 422 (no such ref) and nothing
// starts, without it 403 or 404. An accepting answer means a run was started:
// ErrProbeStartedRun.
func (c *Client) CanStartWorkflows(ctx context.Context, repo, file string) (bool, error) {
	path, err := workflowPath(repo, file)
	if err != nil {
		return false, err
	}
	if c.creds.Method == "app" {
		if _, err := c.authorization(ctx); err != nil {
			return false, err
		}
		c.appTokenMu.Lock()
		defer c.appTokenMu.Unlock()
		return c.appPermissions["actions"] == "write", nil
	}
	probe := permissionProbePrefix + strconv.FormatInt(c.now().UnixNano(), 36)
	_, _, err = c.dispatch(ctx, path+"/dispatches", map[string]any{"ref": probe})
	var rejected *DispatchRejectedError
	switch {
	case err == nil:
		return false, fmt.Errorf("%w (branch %s)", ErrProbeStartedRun, probe)
	case errors.As(err, &rejected) && rejected.Status == http.StatusUnprocessableEntity:
		return true, nil
	case errors.As(err, &rejected) && (rejected.Status == http.StatusForbidden || rejected.Status == http.StatusNotFound):
		return false, nil
	}
	return false, err
}

// dispatch POSTs payload once. It returns an error wrapping
// ErrDispatchUnanswered when the request may have been acted on without an
// answer that says so, a *DispatchRejectedError (or *RateLimitError) when
// GitHub answered that it did not, and the status and body of a 2xx answer.
// Errors carry the method, path, status and GitHub's message, never headers.
func (c *Client) dispatch(ctx context.Context, path string, payload any) (int, []byte, error) {
	raw, err := json.Marshal(payload)
	if err != nil {
		return 0, nil, errors.New("github: request body could not be encoded")
	}
	auth, err := c.authorization(ctx)
	if err != nil {
		return 0, nil, err // nothing was sent
	}
	label := "github: POST " + path
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.base+path, bytes.NewReader(raw))
	if err != nil {
		return 0, nil, errors.New(label + ": invalid request")
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "yumdrake")
	req.Header.Set("X-GitHub-Api-Version", dispatchAPIVersion)
	req.Header.Set("Authorization", auth)

	resp, err := c.hc.Do(req)
	if err != nil {
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err
		}
		return 0, nil, fmt.Errorf("%s: request failed: %w: %w", label, err, ErrDispatchUnanswered)
	}
	defer func() { _ = resp.Body.Close() }()
	body, readErr := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	switch {
	case resp.StatusCode >= 200 && resp.StatusCode < 300:
		if readErr != nil {
			body = nil
		}
		return resp.StatusCode, body, nil
	case isRateLimited(resp):
		return resp.StatusCode, nil, &RateLimitError{RetryAfter: c.retryAfter(resp)}
	case resp.StatusCode >= 400 && resp.StatusCode < 500 && resp.StatusCode != http.StatusRequestTimeout:
		var detail struct {
			Message string `json:"message"`
		}
		_ = json.Unmarshal(body, &detail)
		return resp.StatusCode, nil, &DispatchRejectedError{Status: resp.StatusCode, Message: shorten(detail.Message, 300), path: path}
	}
	return resp.StatusCode, nil, fmt.Errorf("%s: unexpected status %d: %w", label, resp.StatusCode, ErrDispatchUnanswered)
}

// shorten drops control characters and cuts text to max characters.
func shorten(text string, max int) string {
	text = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, text)
	if runes := []rune(text); len(runes) > max {
		return string(runes[:max]) + "..."
	}
	return text
}

// ActorLogin is the login runs started with this connection show as their
// actor: the user of a token, "<slug>[bot]" for a GitHub App.
func (c *Client) ActorLogin(ctx context.Context) (string, error) {
	if c.creds.Method == "token" {
		body, err := c.get(ctx, "/user", "")
		if err != nil {
			return "", err
		}
		var resp struct {
			Login string `json:"login"`
		}
		if json.Unmarshal(body, &resp) != nil || resp.Login == "" {
			return "", errors.New("github: user response could not be decoded")
		}
		return resp.Login, nil
	}
	jwt, err := signAppJWT(c.key, c.creds.AppID, c.now())
	if err != nil {
		return "", err
	}
	body, _, err := c.send(ctx, http.MethodGet, "/app", "Bearer "+jwt, "")
	if err != nil {
		return "", err
	}
	var resp struct {
		Slug string `json:"slug"`
	}
	if json.Unmarshal(body, &resp) != nil || resp.Slug == "" {
		return "", errors.New("github: app response could not be decoded")
	}
	return resp.Slug + "[bot]", nil
}

type runJSON struct {
	ID         int64     `json:"id"`
	Status     string    `json:"status"`
	Conclusion string    `json:"conclusion"`
	HTMLURL    string    `json:"html_url"`
	Event      string    `json:"event"`
	HeadBranch string    `json:"head_branch"`
	CreatedAt  time.Time `json:"created_at"`
	Actor      struct {
		Login string `json:"login"`
	} `json:"actor"`
}

func (r runJSON) run() WorkflowRun {
	return WorkflowRun{ID: r.ID, Status: r.Status, Conclusion: r.Conclusion, HTMLURL: r.HTMLURL, Event: r.Event,
		HeadBranch: r.HeadBranch, CreatedAt: r.CreatedAt, ActorLogin: r.Actor.Login}
}

// branchOf is the short name of a ref given as a branch or tag name or as refs/heads/x.
func branchOf(ref string) string {
	ref = strings.TrimPrefix(ref, "refs/heads/")
	return strings.TrimPrefix(ref, "refs/tags/")
}

// FindWorkflowRuns lists the newest runs of the workflow that were started by
// hand (event workflow_dispatch) on ref by actor and created at or after
// since, newest first. GitHub filters the list, and the answer is filtered
// again here, so a run of another event, branch, person or time never counts.
func (c *Client) FindWorkflowRuns(ctx context.Context, repo, file, ref, actor string, since time.Time) ([]WorkflowRun, error) {
	path, err := workflowPath(repo, file)
	if err != nil {
		return nil, err
	}
	branch := branchOf(ref)
	query := url.Values{"event": {"workflow_dispatch"}, "branch": {branch}, "actor": {actor}, "per_page": {"100"}}
	body, err := c.get(ctx, path+"/runs?"+query.Encode(), "")
	if err != nil {
		return nil, err
	}
	var resp struct {
		Runs []runJSON `json:"workflow_runs"`
	}
	if err := json.Unmarshal(body, &resp); err != nil {
		return nil, errors.New("github: workflow runs response could not be decoded")
	}
	var runs []WorkflowRun
	for _, item := range resp.Runs {
		if item.ID <= 0 || item.Event != "workflow_dispatch" || item.HeadBranch != branch ||
			!strings.EqualFold(item.Actor.Login, actor) || item.CreatedAt.Before(since) {
			continue
		}
		runs = append(runs, item.run())
	}
	return runs, nil
}

// GetWorkflowRun reads one run.
func (c *Client) GetWorkflowRun(ctx context.Context, repo string, runID int64) (WorkflowRun, error) {
	path, err := runPath(repo, runID)
	if err != nil {
		return WorkflowRun{}, err
	}
	body, err := c.get(ctx, path, "")
	if err != nil {
		return WorkflowRun{}, err
	}
	var item runJSON
	if err := json.Unmarshal(body, &item); err != nil || item.ID != runID {
		return WorkflowRun{}, errors.New("github: workflow run response could not be decoded")
	}
	return item.run(), nil
}

// maxJobPages bounds WorkflowRunJobs: 100 jobs a page.
const maxJobPages = 20

// WorkflowRunJobs lists the jobs of a run.
func (c *Client) WorkflowRunJobs(ctx context.Context, repo string, runID int64) ([]WorkflowJob, error) {
	path, err := runPath(repo, runID)
	if err != nil {
		return nil, err
	}
	var jobs []WorkflowJob
	for page := 1; page <= maxJobPages; page++ {
		body, err := c.get(ctx, path+"/jobs?per_page=100&page="+strconv.Itoa(page), "")
		if err != nil {
			return nil, err
		}
		var resp struct {
			Jobs []struct {
				ID         int64  `json:"id"`
				Name       string `json:"name"`
				Status     string `json:"status"`
				Conclusion string `json:"conclusion"`
				HTMLURL    string `json:"html_url"`
				Steps      []struct {
					Number      int       `json:"number"`
					Name        string    `json:"name"`
					Status      string    `json:"status"`
					Conclusion  string    `json:"conclusion"`
					StartedAt   time.Time `json:"started_at"`
					CompletedAt time.Time `json:"completed_at"`
				} `json:"steps"`
			} `json:"jobs"`
		}
		if err := json.Unmarshal(body, &resp); err != nil {
			return nil, errors.New("github: jobs response could not be decoded")
		}
		for _, job := range resp.Jobs {
			item := WorkflowJob{ID: job.ID, Name: job.Name, Status: job.Status, Conclusion: job.Conclusion, HTMLURL: job.HTMLURL}
			for _, step := range job.Steps {
				item.Steps = append(item.Steps, WorkflowJobStep{Number: step.Number, Name: step.Name, Status: step.Status,
					Conclusion: step.Conclusion, StartedAt: step.StartedAt, CompletedAt: step.CompletedAt})
			}
			jobs = append(jobs, item)
		}
		if len(resp.Jobs) < 100 {
			break
		}
	}
	return jobs, nil
}

// CancelWorkflowRun asks GitHub to cancel a run. A run that has finished is
// ErrRunNotCancellable.
func (c *Client) CancelWorkflowRun(ctx context.Context, repo string, runID int64) error {
	path, err := runPath(repo, runID)
	if err != nil {
		return err
	}
	auth, err := c.authorization(ctx)
	if err != nil {
		return err
	}
	_, status, err := c.send(ctx, http.MethodPost, path+"/cancel", auth, "")
	if status == http.StatusConflict {
		return fmt.Errorf("github: POST %s/cancel: %w", path, ErrRunNotCancellable)
	}
	return err
}

// OpenWorkflowStepLog opens the plain text log of one step of a job for
// streaming; the caller closes it. GitHub has the log once the step is
// completed, even while the job runs; before that, and for a step that never
// ran, the answer is ErrNotFound. The text is GitHub's own: it can hold
// anything the workflow printed, so the caller bounds how much it reads.
//
// GitHub answers with a redirect to a signed address on another host. That
// hop is followed without the Authorization header, and no error names it.
func (c *Client) OpenWorkflowStepLog(ctx context.Context, repo string, jobID int64, step int) (io.ReadCloser, error) {
	rp, err := repoPath(repo)
	if err != nil {
		return nil, err
	}
	if jobID <= 0 || step <= 0 {
		return nil, errors.New("github: job id and step number must be positive")
	}
	path := rp + "/actions/jobs/" + strconv.FormatInt(jobID, 10) + "/steps/" + strconv.Itoa(step) + "/logs"
	return c.openRedirected(ctx, path, "log download")
}
