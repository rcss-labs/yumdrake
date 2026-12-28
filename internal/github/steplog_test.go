package github

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestWorkflowRunJobsReadsIdsAndSteps(t *testing.T) {
	c := newTokenClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = fmt.Fprint(w, `{"total_count":1,"jobs":[{"id":4242,"name":"restore","status":"in_progress","conclusion":null,
"html_url":"https://example/jobs/4242","started_at":"2026-12-28T12:00:00Z","completed_at":null,
"steps":[{"number":1,"name":"Set up job","status":"completed","conclusion":"success","started_at":"2026-12-28T12:00:01Z","completed_at":"2026-12-28T12:00:03Z"},
{"number":3,"name":"Build","status":"in_progress","conclusion":null,"started_at":"2026-12-28T12:00:04Z","completed_at":null}]}]}`)
	}))
	jobs, err := c.WorkflowRunJobs(context.Background(), "o/r", 99)
	if err != nil || len(jobs) != 1 {
		t.Fatalf("jobs = %+v, err = %v", jobs, err)
	}
	job := jobs[0]
	if job.ID != 4242 || job.Name != "restore" || job.HTMLURL != "https://example/jobs/4242" || len(job.Steps) != 2 {
		t.Fatalf("job = %+v", job)
	}
	first, second := job.Steps[0], job.Steps[1]
	if first.Number != 1 || first.Name != "Set up job" || first.Conclusion != "success" ||
		first.CompletedAt.Sub(first.StartedAt) != 2*time.Second {
		t.Errorf("first step = %+v", first)
	}
	if second.Number != 3 || second.Status != "in_progress" || !second.CompletedAt.IsZero() {
		t.Errorf("second step = %+v", second)
	}
}

func TestOpenWorkflowStepLogFollowsTheRedirectWithoutTheCredential(t *testing.T) {
	// The API answers on 127.0.0.1; the log is on "localhost": another host.
	// The second case uses the same host name, which Go's own redirect rule
	// would forward the header to.
	for name, host := range map[string]string{"other host": "localhost", "same host": "127.0.0.1"} {
		t.Run(name, func(t *testing.T) {
			var storageAuth string
			storage := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				storageAuth = r.Header.Get("Authorization")
				if r.URL.Path != "/signed/log" || r.URL.Query().Get("sig") != "presigned" {
					t.Errorf("storage url = %s", r.URL)
				}
				_, _ = fmt.Fprint(w, "line one\nline two\n")
			}))
			defer storage.Close()
			target := strings.Replace(storage.URL, "127.0.0.1", host, 1)
			var apiAuth string
			c := newTokenClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				apiAuth = r.Header.Get("Authorization")
				if r.URL.Path != "/repos/o/r/actions/jobs/4242/steps/3/logs" {
					t.Errorf("api path = %s", r.URL.Path)
				}
				http.Redirect(w, r, target+"/signed/log?sig=presigned", http.StatusFound)
			}))
			body, err := c.OpenWorkflowStepLog(context.Background(), "o/r", 4242, 3)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = body.Close() }()
			data, _ := io.ReadAll(body)
			if string(data) != "line one\nline two\n" {
				t.Errorf("body = %q", data)
			}
			if apiAuth != "Bearer "+testToken {
				t.Errorf("api Authorization = %q", apiAuth)
			}
			if storageAuth != "" {
				t.Errorf("the credential was sent to the log's host: %q", storageAuth)
			}
		})
	}
}

func TestOpenWorkflowStepLogErrorsNeverShowTheSignedAddress(t *testing.T) {
	storage := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "denied", http.StatusForbidden)
	}))
	defer storage.Close()
	c := newTokenClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, storage.URL+"/signed?sig=secretsigned", http.StatusFound)
	}))
	_, err := c.OpenWorkflowStepLog(context.Background(), "o/r", 4242, 3)
	if err == nil || strings.Contains(err.Error(), "secretsigned") || strings.Contains(err.Error(), storage.URL) || !strings.Contains(err.Error(), "403") {
		t.Fatalf("err = %v", err)
	}
	// A storage host that cannot be reached: the transport error names the address.
	gone := httptest.NewServer(http.NotFoundHandler())
	goneURL := gone.URL
	goneHost := strings.TrimPrefix(goneURL, "http://")
	gone.Close()
	c = newTokenClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, goneURL+"/signed?sig=secretsigned", http.StatusFound)
	}))
	if _, err := c.OpenWorkflowStepLog(context.Background(), "o/r", 4242, 3); err == nil || strings.Contains(err.Error(), "secretsigned") || strings.Contains(err.Error(), goneHost) {
		t.Fatalf("unreachable storage: err = %v", err)
	}
}

func TestOpenWorkflowStepLogStatuses(t *testing.T) {
	notFound := newTokenClient(t, http.NotFoundHandler())
	if _, err := notFound.OpenWorkflowStepLog(context.Background(), "o/r", 4242, 3); !errors.Is(err, ErrNotFound) {
		t.Errorf("404: %v", err)
	}
	limited := newTokenClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Retry-After", "30")
		w.WriteHeader(http.StatusTooManyRequests)
	}))
	var rl *RateLimitError
	if _, err := limited.OpenWorkflowStepLog(context.Background(), "o/r", 4242, 3); !errors.As(err, &rl) || rl.RetryAfter != 30*time.Second {
		t.Errorf("429: %v", err)
	}
	if _, err := notFound.OpenWorkflowStepLog(context.Background(), "o/r", 0, 3); err == nil {
		t.Error("a job id that is not positive must be refused")
	}
	if _, err := notFound.OpenWorkflowStepLog(context.Background(), "o/r", 4242, 0); err == nil {
		t.Error("a step number that is not positive must be refused")
	}
}
