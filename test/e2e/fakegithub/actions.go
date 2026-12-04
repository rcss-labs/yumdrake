package fakegithub

// The rest of the endpoints the demo's feature tests need: a repository's default branch, branch lists, the
// commit sha of a ref, tarballs of a commit (git-checkout) and GitHub Actions workflow runs (github-workflow).
// A workflow run started here finishes after a short time; its conclusion is "failure" when the dispatch inputs hold
// outcome=failure (a workflow the job's author can steer) and "success" otherwise.

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"encoding/json"
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"
)

// RunDuration is how long a started workflow run stays in progress.
const RunDuration = 4 * time.Second

type workflowRun struct {
	id        int64
	repo      string
	file      string
	branch    string
	inputs    map[string]string
	createdAt time.Time
	cancelled bool
}

func (r *workflowRun) status(now time.Time) (status, conclusion string) {
	switch {
	case r.cancelled:
		return "completed", "cancelled"
	case now.Sub(r.createdAt) < RunDuration:
		return "in_progress", ""
	case r.inputs["outcome"] == "failure":
		return "completed", "failure"
	}
	return "completed", "success"
}

func (r *workflowRun) json(now time.Time, base string) map[string]any {
	status, conclusion := r.status(now)
	out := map[string]any{
		"id": r.id, "status": status, "event": "workflow_dispatch", "head_branch": r.branch,
		"created_at": r.createdAt.UTC().Format(time.RFC3339), "html_url": fmt.Sprintf("%s/%s/actions/runs/%d", base, r.repo, r.id),
		"actor": map[string]string{"login": "demo-bot"},
	}
	if conclusion != "" {
		out["conclusion"] = conclusion
	}
	return out
}

func (s *Server) registerExtra(mux *http.ServeMux) {
	mux.HandleFunc("GET /user", s.guard(func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]string{"login": "demo-bot"})
	}))
	mux.HandleFunc("GET /repos/{owner}/{name}", s.guard(s.handleRepo))
	mux.HandleFunc("GET /repos/{owner}/{name}/branches", s.guard(s.handleBranchList))
	mux.HandleFunc("GET /repos/{owner}/{name}/tarball/{sha}", s.guard(s.handleTarball))
	mux.HandleFunc("POST /repos/{owner}/{name}/actions/workflows/{file}/dispatches", s.guard(s.handleDispatch))
	mux.HandleFunc("GET /repos/{owner}/{name}/actions/workflows/{file}/runs", s.guard(s.handleRunList))
	mux.HandleFunc("GET /repos/{owner}/{name}/actions/runs/{id}", s.guard(s.handleRun))
	mux.HandleFunc("GET /repos/{owner}/{name}/actions/runs/{id}/jobs", s.guard(s.handleRunJobs))
	mux.HandleFunc("POST /repos/{owner}/{name}/actions/runs/{id}/cancel", s.guard(s.handleRunCancel))
}

// guard checks the token and the availability switch like endpoint does.
func (s *Server) guard(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+s.token {
			http.Error(w, `{"message":"Bad credentials"}`, http.StatusUnauthorized)
			return
		}
		s.mu.Lock()
		down := s.unavailable
		s.mu.Unlock()
		if down {
			http.Error(w, `{"message":"Service Unavailable"}`, http.StatusServiceUnavailable)
			return
		}
		h(w, r)
	}
}

func writeJSON(w http.ResponseWriter, status int, body any) {
	raw, _ := json.Marshal(body)
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(raw)
}

func notFound(w http.ResponseWriter) {
	writeJSON(w, http.StatusNotFound, map[string]string{"message": "Not Found"})
}

func (s *Server) knowsRepo(repo string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.heads[repo]) > 0 || len(s.commits[repo]) > 0
}

func (s *Server) handleRepo(w http.ResponseWriter, r *http.Request) {
	repo := repoOf(r)
	if !s.knowsRepo(repo) {
		notFound(w)
		return
	}
	branch := "main"
	if _, ok := s.head(repo, branch); !ok {
		s.mu.Lock()
		names := make([]string, 0, len(s.heads[repo]))
		for name := range s.heads[repo] {
			names = append(names, name)
		}
		s.mu.Unlock()
		sort.Strings(names)
		branch = names[0]
	}
	writeJSON(w, http.StatusOK, map[string]string{"default_branch": branch})
}

func (s *Server) handleBranchList(w http.ResponseWriter, r *http.Request) {
	repo := repoOf(r)
	if !s.knowsRepo(repo) {
		notFound(w)
		return
	}
	s.mu.Lock()
	names := make([]string, 0, len(s.heads[repo]))
	for name := range s.heads[repo] {
		names = append(names, name)
	}
	s.mu.Unlock()
	sort.Strings(names)
	page, _ := strconv.Atoi(r.URL.Query().Get("page"))
	if page < 1 {
		page = 1
	}
	start, end := (page-1)*100, page*100
	if start > len(names) {
		start = len(names)
	}
	if end > len(names) {
		end = len(names)
	}
	out := []map[string]any{}
	for _, name := range names[start:end] {
		out = append(out, map[string]any{"name": name, "protected": false})
	}
	writeJSON(w, http.StatusOK, out)
}

// resolve turns a branch name or a commit id into a commit id.
func (s *Server) resolve(repo, ref string) (string, bool) {
	if sha, ok := s.head(repo, ref); ok {
		return sha, true
	}
	if _, ok := s.files(repo, ref); ok {
		return ref, true
	}
	return "", false
}

// handleTarball answers with the gzipped tar of a commit, its files under one top folder as GitHub does.
func (s *Server) handleTarball(w http.ResponseWriter, r *http.Request) {
	repo := repoOf(r)
	files, ok := s.files(repo, r.PathValue("sha"))
	if !ok {
		notFound(w)
		return
	}
	var buffer bytes.Buffer
	gz := gzip.NewWriter(&buffer)
	archive := tar.NewWriter(gz)
	top := strings.ReplaceAll(repo, "/", "-") + "-" + r.PathValue("sha")
	names := make([]string, 0, len(files))
	for name := range files {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		_ = archive.WriteHeader(&tar.Header{Name: top + "/" + name, Mode: 0o644, Size: int64(len(files[name])), Typeflag: tar.TypeReg})
		_, _ = archive.Write(files[name])
	}
	_ = archive.Close()
	_ = gz.Close()
	w.Header().Set("Content-Type", "application/x-gzip")
	_, _ = w.Write(buffer.Bytes())
}

func (s *Server) handleDispatch(w http.ResponseWriter, r *http.Request) {
	repo := repoOf(r)
	var body struct {
		Ref    string            `json:"ref"`
		Inputs map[string]string `json:"inputs"`
	}
	if json.NewDecoder(r.Body).Decode(&body) != nil || !s.knowsRepo(repo) {
		notFound(w)
		return
	}
	file := r.PathValue("file")
	sha, ok := s.resolve(repo, body.Ref)
	if !ok {
		writeJSON(w, http.StatusUnprocessableEntity, map[string]string{"message": "No ref found for: " + body.Ref})
		return
	}
	if _, found := s.files(repo, sha); !found {
		notFound(w)
		return
	}
	s.mu.Lock()
	s.nextRun++
	run := &workflowRun{id: 9000 + s.nextRun, repo: repo, file: file, branch: body.Ref, inputs: body.Inputs, createdAt: time.Now()}
	if s.runs == nil {
		s.runs = map[int64]*workflowRun{}
	}
	s.runs[run.id] = run
	s.mu.Unlock()
	writeJSON(w, http.StatusOK, map[string]any{"workflow_run_id": run.id, "html_url": fmt.Sprintf("https://github.example/%s/actions/runs/%d", repo, run.id)})
}

func (s *Server) handleRunList(w http.ResponseWriter, r *http.Request) {
	now := time.Now()
	out := []map[string]any{}
	s.mu.Lock()
	for _, run := range s.runs {
		if run.repo == repoOf(r) && run.file == r.PathValue("file") {
			out = append(out, run.json(now, "https://github.example"))
		}
	}
	s.mu.Unlock()
	writeJSON(w, http.StatusOK, map[string]any{"workflow_runs": out})
}

func (s *Server) runOf(r *http.Request) *workflowRun {
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	s.mu.Lock()
	defer s.mu.Unlock()
	if run := s.runs[id]; run != nil && run.repo == repoOf(r) {
		return run
	}
	return nil
}

func (s *Server) handleRun(w http.ResponseWriter, r *http.Request) {
	run := s.runOf(r)
	if run == nil {
		notFound(w)
		return
	}
	s.mu.Lock()
	out := run.json(time.Now(), "https://github.example")
	s.mu.Unlock()
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) handleRunJobs(w http.ResponseWriter, r *http.Request) {
	run := s.runOf(r)
	if run == nil {
		notFound(w)
		return
	}
	s.mu.Lock()
	status, conclusion := run.status(time.Now())
	s.mu.Unlock()
	job := map[string]any{"name": "smoke", "status": status, "html_url": fmt.Sprintf("https://github.example/%s/actions/runs/%d/job/1", run.repo, run.id)}
	if conclusion != "" {
		job["conclusion"] = conclusion
	}
	writeJSON(w, http.StatusOK, map[string]any{"jobs": []any{job}})
}

func (s *Server) handleRunCancel(w http.ResponseWriter, r *http.Request) {
	run := s.runOf(r)
	if run == nil {
		notFound(w)
		return
	}
	s.mu.Lock()
	status, _ := run.status(time.Now())
	if status == "completed" {
		s.mu.Unlock()
		writeJSON(w, http.StatusConflict, map[string]string{"message": "Cannot cancel a workflow run that is completed."})
		return
	}
	run.cancelled = true
	s.mu.Unlock()
	writeJSON(w, http.StatusAccepted, map[string]string{})
}
