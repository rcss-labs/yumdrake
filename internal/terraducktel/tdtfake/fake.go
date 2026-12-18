// Package tdtfake is a fake TerraDuckTel API for tests. It serves the
// endpoints Yumdrake calls, with the JSON of the terraducktel contract types,
// and moves runs through their states as a test script says.
package tdtfake

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rcss-labs/yumdrake/internal/terraducktel"
)

// Script shapes the next run that POST /workspaces/{id}/runs creates. A state
// lasts for its poll count of reads after the read that enters it; the read
// after those moves the run on. PlanEnd defaults to awaiting_approval for an
// apply run and to planned for a plan run; ApplyEnd defaults to applied.
// ApproveOutsideAfter > 0 moves a run waiting for approval on to applying,
// with OutsideReviewer as its reviewer, after that many reads.
type Script struct {
	PlanPolls           int
	PlanEnd             string
	Graph               terraducktel.Graph
	Steps               []terraducktel.RunStep
	ErrorOutput         string
	ApplyPolls          int
	ApplyEnd            string
	ApproveOutsideAfter int
	OutsideReviewer     string
}

// Call is one request the server received.
type Call struct {
	Method        string
	Path          string
	Query         string
	Body          string
	Authorization string
}

// Server is a fake TerraDuckTel. Its URL is the base to give the client.
type Server struct {
	URL string

	t   testing.TB
	key string
	srv *httptest.Server
	mux *http.ServeMux

	mu             sync.Mutex
	version        string
	workspaces     map[string]terraducktel.Workspace
	workspaceOrder []string
	visible        map[string]bool // nil means every workspace is visible
	locks          map[string]terraducktel.StateLock
	drift          map[string]terraducktel.DriftReport
	queue          []Script
	runs           map[string]*runState
	runOrder       []string
	runCount       int
	hold           bool
	calls          []Call
}

type runState struct {
	run      terraducktel.Run
	scripted bool
	script   Script
	reads    int
}

// New starts a fake TerraDuckTel that accepts the bearer key and closes when
// the test ends.
func New(t testing.TB, key string) *Server {
	t.Helper()
	s := &Server{
		t:          t,
		key:        key,
		version:    "fake",
		workspaces: map[string]terraducktel.Workspace{},
		locks:      map[string]terraducktel.StateLock{},
		drift:      map[string]terraducktel.DriftReport{},
		runs:       map[string]*runState{},
	}
	s.mux = http.NewServeMux()
	s.mux.HandleFunc("GET /api/v1/server-info", s.serverInfo)
	s.mux.HandleFunc("GET /api/v1/workspaces", s.listWorkspaces)
	s.mux.HandleFunc("GET /api/v1/workspaces/{id}", s.getWorkspace)
	s.mux.HandleFunc("GET /api/v1/workspaces/{id}/state-lock", s.getStateLock)
	s.mux.HandleFunc("POST /api/v1/workspaces/{id}/runs", s.createRun)
	s.mux.HandleFunc("GET /api/v1/drift/{id}", s.getDrift)
	s.mux.HandleFunc("GET /api/v1/runs", s.listRuns)
	s.mux.HandleFunc("GET /api/v1/runs/{id}", s.getRun)
	s.mux.HandleFunc("GET /api/v1/runs/{id}/steps", s.getSteps)
	s.mux.HandleFunc("GET /api/v1/runs/{id}/graph", s.getGraph)
	s.mux.HandleFunc("POST /api/v1/runs/{id}/approve", s.approve)
	s.mux.HandleFunc("POST /api/v1/runs/{id}/reject", s.reject)
	s.mux.HandleFunc("POST /api/v1/runs/{id}/cancel", s.cancel)

	s.srv = httptest.NewServer(s)
	s.URL = s.srv.URL
	t.Cleanup(s.srv.Close)
	return s
}

// ServeHTTP records the request, checks the bearer key on /api/v1 paths other
// than server-info, and routes the request.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	r.Body = io.NopCloser(bytes.NewReader(body))
	authorization := r.Header.Get("Authorization")

	s.mu.Lock()
	s.calls = append(s.calls, Call{
		Method:        r.Method,
		Path:          r.URL.Path,
		Query:         r.URL.RawQuery,
		Body:          string(body),
		Authorization: authorization,
	})
	s.mu.Unlock()

	needsKey := strings.HasPrefix(r.URL.Path, "/api/v1/") && r.URL.Path != "/api/v1/server-info"
	if needsKey && authorization != "Bearer "+s.key {
		writeError(w, http.StatusUnauthorized, "invalid api key")
		return
	}
	s.mux.ServeHTTP(w, r)
}

// AddWorkspace adds a workspace that the API serves. A nil tag map is read as
// empty.
func (s *Server) AddWorkspace(ws terraducktel.Workspace) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, exists := s.workspaces[ws.ID]; !exists {
		s.workspaceOrder = append(s.workspaceOrder, ws.ID)
	}
	if ws.Tags == nil {
		ws.Tags = map[string]string{}
	}
	s.workspaces[ws.ID] = ws
}

// SetVisible limits the workspaces the key can see to ids; the others answer
// 403. With no ids, none is visible. Without a call, every workspace is visible.
func (s *Server) SetVisible(ids ...string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.visible = make(map[string]bool, len(ids))
	for _, id := range ids {
		s.visible[id] = true
	}
}

// SetStateLock sets the state lock that GET /workspaces/{id}/state-lock reports.
func (s *Server) SetStateLock(wsID string, l terraducktel.StateLock) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.locks[wsID] = l
}

// SetDrift sets the drift report of a workspace. Without one, the drift
// endpoint answers 404.
func (s *Server) SetDrift(wsID string, r terraducktel.DriftReport) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.drift[wsID] = r
}

// SetVersion sets the version that server-info reports.
func (s *Server) SetVersion(v string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.version = v
}

// NextRun queues the script for the next run that is created. Runs without a
// queued script get a zero Script.
func (s *Server) NextRun(sc Script) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.queue = append(s.queue, sc)
}

// AddRun adds a run that already exists. The state machine does not move it.
func (s *Server) AddRun(r terraducktel.Run) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, exists := s.runs[r.ID]; !exists {
		s.runOrder = append(s.runOrder, r.ID)
	}
	s.runs[r.ID] = &runState{run: r}
}

// Run returns a run as it is now, without advancing it. An unknown id fails
// the test and returns the zero Run.
func (s *Server) Run(id string) terraducktel.Run {
	s.mu.Lock()
	defer s.mu.Unlock()
	rs, ok := s.runs[id]
	if !ok {
		s.t.Errorf("tdtfake: no run %q", id)
		return terraducktel.Run{}
	}
	return rs.run
}

// Calls returns the requests received so far, in order.
func (s *Server) Calls() []Call {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]Call(nil), s.calls...)
}

// Hold stops runs from advancing on reads while on. Approve, reject and cancel
// still act.
func (s *Server) Hold(on bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.hold = on
}

func (s *Server) serverInfo(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	writeJSON(w, http.StatusOK, map[string]any{
		"version":            s.version,
		"four_eyes":          false,
		"four_eyes_branches": []string{},
	})
}

func (s *Server) listWorkspaces(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := []terraducktel.Workspace{}
	tags := r.URL.Query()["tag"]
	for _, id := range s.workspaceOrder {
		ws := s.workspaces[id]
		if !s.workspaceVisibleLocked(id) || !matchesTags(ws, tags) {
			continue
		}
		out = append(out, ws)
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) getWorkspace(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	id := r.PathValue("id")
	if !s.checkWorkspaceLocked(w, id) {
		return
	}
	writeJSON(w, http.StatusOK, s.workspaces[id])
}

func (s *Server) getStateLock(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	id := r.PathValue("id")
	if !s.checkWorkspaceLocked(w, id) {
		return
	}
	writeJSON(w, http.StatusOK, s.locks[id])
}

func (s *Server) getDrift(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	id := r.PathValue("id")
	if !s.workspaceVisibleLocked(id) {
		writeError(w, http.StatusForbidden, "workspace not visible to this key")
		return
	}
	report, ok := s.drift[id]
	if !ok {
		writeError(w, http.StatusNotFound, "not found")
		return
	}
	writeJSON(w, http.StatusOK, report)
}

func (s *Server) createRun(w http.ResponseWriter, r *http.Request) {
	wsID := r.PathValue("id")
	var req terraducktel.RunRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.checkWorkspaceLocked(w, wsID) {
		return
	}
	s.runCount++
	id := "run-" + strconv.Itoa(s.runCount)
	var sc Script
	if len(s.queue) > 0 {
		sc = s.queue[0]
		s.queue = s.queue[1:]
	}
	now := time.Now().UTC()
	run := terraducktel.Run{
		ID:          id,
		WorkspaceID: wsID,
		Command:     req.Command,
		Branch:      req.Branch,
		Status:      terraducktel.StatusPending,
		CreatedAt:   &now,
	}
	s.runs[id] = &runState{run: run, scripted: true, script: sc}
	s.runOrder = append(s.runOrder, id)
	writeJSON(w, http.StatusCreated, run)
}

func (s *Server) listRuns(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	query := r.URL.Query()
	workspaceFilter := query.Get("workspace_id")
	statusFilter := map[string]bool{}
	for _, st := range strings.Split(query.Get("status"), ",") {
		if st = strings.TrimSpace(st); st != "" {
			statusFilter[st] = true
		}
	}
	out := []terraducktel.Run{}
	for _, id := range s.runOrder {
		rs := s.runs[id]
		if !s.workspaceVisibleLocked(rs.run.WorkspaceID) {
			continue
		}
		if workspaceFilter != "" && rs.run.WorkspaceID != workspaceFilter {
			continue
		}
		if len(statusFilter) > 0 && !statusFilter[rs.run.Status] {
			continue
		}
		out = append(out, rs.run)
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) getRun(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	rs, ok := s.runLocked(w, r.PathValue("id"))
	if !ok {
		return
	}
	if !s.hold {
		advance(rs, time.Now().UTC())
	}
	writeJSON(w, http.StatusOK, rs.run)
}

func (s *Server) getSteps(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	rs, ok := s.runLocked(w, r.PathValue("id"))
	if !ok {
		return
	}
	since := 0
	if raw := r.URL.Query().Get("since"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil {
			writeError(w, http.StatusBadRequest, "invalid since")
			return
		}
		since = n
	}
	includeOutput := r.URL.Query().Get("include_output") != "false"
	out := []terraducktel.RunStep{}
	for _, step := range rs.script.Steps {
		if step.Position < since {
			continue
		}
		if !includeOutput {
			step.Output = ""
		}
		out = append(out, step)
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) getGraph(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	rs, ok := s.runLocked(w, r.PathValue("id"))
	if !ok {
		return
	}
	graph := terraducktel.Graph{Nodes: []terraducktel.GraphNode{}}
	if planEnded(rs.run.Status) {
		graph.Nodes = append(graph.Nodes, rs.script.Graph.Nodes...)
		graph.Summary = rs.script.Graph.Summary
	}
	writeJSON(w, http.StatusOK, graph)
}

func (s *Server) approve(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	id := r.PathValue("id")
	rs, ok := s.runLocked(w, id)
	if !ok {
		return
	}
	if rs.run.Status != terraducktel.StatusAwaitingApproval {
		writeError(w, http.StatusConflict, "run is not awaiting approval")
		return
	}
	enter(rs, terraducktel.StatusApplying, time.Now().UTC())
	writeJSON(w, http.StatusOK, map[string]string{
		"status":     "approved",
		"run_id":     id,
		"new_status": terraducktel.StatusApplying,
	})
}

func (s *Server) reject(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	id := r.PathValue("id")
	rs, ok := s.runLocked(w, id)
	if !ok {
		return
	}
	if rs.run.Status != terraducktel.StatusAwaitingApproval {
		writeError(w, http.StatusConflict, "run is not awaiting approval")
		return
	}
	enter(rs, terraducktel.StatusCancelled, time.Now().UTC())
	writeJSON(w, http.StatusOK, map[string]string{
		"status":     "rejected",
		"run_id":     id,
		"new_status": terraducktel.StatusCancelled,
	})
}

func (s *Server) cancel(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	id := r.PathValue("id")
	rs, ok := s.runLocked(w, id)
	if !ok {
		return
	}
	switch rs.run.Status {
	case terraducktel.StatusPending, terraducktel.StatusRunning, terraducktel.StatusPlanning,
		terraducktel.StatusPlanned, terraducktel.StatusAwaitingApproval:
	default:
		writeError(w, http.StatusConflict, "run cannot be cancelled")
		return
	}
	enter(rs, terraducktel.StatusCancelled, time.Now().UTC())
	writeJSON(w, http.StatusOK, map[string]string{
		"status":     "cancelled",
		"run_id":     id,
		"new_status": terraducktel.StatusCancelled,
	})
}

// workspaceVisibleLocked reports whether the key can see the workspace. The
// caller holds s.mu.
func (s *Server) workspaceVisibleLocked(id string) bool {
	return s.visible == nil || s.visible[id]
}

// checkWorkspaceLocked answers 404 for an unknown workspace and 403 for one the
// key cannot see, and reports whether the request may go on.
func (s *Server) checkWorkspaceLocked(w http.ResponseWriter, id string) bool {
	if _, ok := s.workspaces[id]; !ok {
		writeError(w, http.StatusNotFound, "not found")
		return false
	}
	if !s.workspaceVisibleLocked(id) {
		writeError(w, http.StatusForbidden, "workspace not visible to this key")
		return false
	}
	return true
}

// runLocked finds a run, answering 404 when there is none and 403 when its
// workspace is not visible. The caller holds s.mu.
func (s *Server) runLocked(w http.ResponseWriter, id string) (*runState, bool) {
	rs, ok := s.runs[id]
	if !ok {
		writeError(w, http.StatusNotFound, "not found")
		return nil, false
	}
	if !s.workspaceVisibleLocked(rs.run.WorkspaceID) {
		writeError(w, http.StatusForbidden, "workspace not visible to this key")
		return nil, false
	}
	return rs, true
}

// advance moves a scripted run by one read.
func advance(rs *runState, now time.Time) {
	if !rs.scripted {
		return
	}
	sc := rs.script
	switch rs.run.Status {
	case terraducktel.StatusPending:
		enter(rs, terraducktel.StatusPlanning, now)
	case terraducktel.StatusPlanning:
		if passReads(rs, sc.PlanPolls) {
			enter(rs, planEnd(rs), now)
		}
	case terraducktel.StatusAwaitingApproval:
		if sc.ApproveOutsideAfter > 0 && passReads(rs, sc.ApproveOutsideAfter) {
			rs.run.ReviewerID = sc.OutsideReviewer
			enter(rs, terraducktel.StatusApplying, now)
		}
	case terraducktel.StatusApplying:
		if passReads(rs, sc.ApplyPolls) {
			enter(rs, applyEnd(rs), now)
		}
	}
}

// passReads counts a read in the current state. It reports true once the state
// has lasted n reads, which is the read that moves the run on.
func passReads(rs *runState, n int) bool {
	if rs.reads >= n {
		return true
	}
	rs.reads++
	return false
}

func enter(rs *runState, status string, now time.Time) {
	rs.run.Status = status
	rs.reads = 0
	switch status {
	case terraducktel.StatusPlanning:
		rs.run.StartedAt = &now
	case terraducktel.StatusPlanned, terraducktel.StatusApplied, terraducktel.StatusFailed, terraducktel.StatusCancelled:
		rs.run.CompletedAt = &now
	}
	if status == terraducktel.StatusFailed {
		rs.run.ErrorOutput = rs.script.ErrorOutput
	}
}

func planEnd(rs *runState) string {
	if rs.script.PlanEnd != "" {
		return rs.script.PlanEnd
	}
	if rs.run.Command == terraducktel.CommandPlan {
		return terraducktel.StatusPlanned
	}
	return terraducktel.StatusAwaitingApproval
}

func applyEnd(rs *runState) string {
	if rs.script.ApplyEnd != "" {
		return rs.script.ApplyEnd
	}
	return terraducktel.StatusApplied
}

func planEnded(status string) bool {
	switch status {
	case terraducktel.StatusPending, terraducktel.StatusRunning, terraducktel.StatusPlanning:
		return false
	}
	return true
}

// matchesTags checks a workspace against tag=k=v filters, all of which must
// hold. A bare key, or an empty value, matches any value of the key.
func matchesTags(ws terraducktel.Workspace, filters []string) bool {
	for _, f := range filters {
		key, want, hasValue := strings.Cut(f, "=")
		got, present := ws.Tags[key]
		if !present {
			return false
		}
		if hasValue && want != "" && got != want {
			return false
		}
	}
	return true
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, status int, detail string) {
	writeJSON(w, status, map[string]string{"detail": detail})
}
