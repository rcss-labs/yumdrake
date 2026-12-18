// Package terraducktel is a client of the TerraDuckTel API
// (https://github.com/mormor83/terraducktel): the calls the terraducktel-*
// steps, their plan-time checks and the Admin "Test connection" make.
//
// Every call goes to <base>/api/v1 with "Authorization: Bearer tdt_…". The key
// is held only inside the Client: it never appears in an error, a log line or
// anything the client returns.
package terraducktel

import (
	"context"
	"time"
)

// Run statuses, as TerraDuckTel reports them (app/models/run.py RunStatus).
// An apply run goes pending → (running) → planning → awaiting_approval →
// applying → applied; a plan run ends at planned. failed and cancelled are
// reachable from every state before applying (failed also from applying).
const (
	StatusPending          = "pending"
	StatusRunning          = "running"
	StatusPlanning         = "planning"
	StatusPlanned          = "planned"
	StatusAwaitingApproval = "awaiting_approval"
	StatusApplying         = "applying"
	StatusApplied          = "applied"
	StatusFailed           = "failed"
	StatusCancelled        = "cancelled"
)

// Run commands.
const (
	CommandPlan  = "plan"
	CommandApply = "apply"
)

// Run is GET /runs/{id} (RunResponse). Times are nil when not set.
type Run struct {
	ID          string `json:"id"`
	WorkspaceID string `json:"workspace_id"`
	TriggeredBy string `json:"triggered_by,omitempty"`
	// ReviewerID is the TerraDuckTel user that approved, when one did.
	ReviewerID   string     `json:"reviewer_id,omitempty"`
	Command      string     `json:"command"`
	Status       string     `json:"status"`
	Branch       string     `json:"branch,omitempty"`
	PlanOutput   string     `json:"plan_output,omitempty"`
	ErrorOutput  string     `json:"error_output,omitempty"`
	PolicyStatus string     `json:"policy_status,omitempty"` // not_run | passed | warned | failed
	CreatedAt    *time.Time `json:"created_at,omitempty"`
	StartedAt    *time.Time `json:"started_at,omitempty"`
	CompletedAt  *time.Time `json:"completed_at,omitempty"`
}

// Variable is one per-run variable of POST /workspaces/{id}/runs.
type Variable struct {
	Key      string `json:"key"`
	Value    string `json:"value"`
	IsSecret bool   `json:"is_secret"`
	IsHCL    bool   `json:"is_hcl"`
}

// RunRequest is the body of POST /workspaces/{id}/runs.
type RunRequest struct {
	Command   string     `json:"command"`
	Variables []Variable `json:"variables,omitempty"`
	Branch    string     `json:"branch,omitempty"`
}

// RunStep is one entry of GET /runs/{id}/steps (RunStepResponse). Known names
// include "Initialize", "Checkov Security Scan", "OPA Policy Check" and
// "Cost Estimation". Status: pending | running | success | failed | skipped.
type RunStep struct {
	ID              string `json:"id"`
	Position        int    `json:"position"`
	Name            string `json:"name"`
	Status          string `json:"status"`
	DurationSeconds *int   `json:"duration_seconds,omitempty"`
	Output          string `json:"output,omitempty"`
	SummaryJSON     string `json:"summary_json,omitempty"`
}

// GraphNode is one resource of GET /runs/{id}/graph. Change is one of
// create, update, delete, replace, no_op, read, unknown.
type GraphNode struct {
	Address  string `json:"address"`
	Type     string `json:"type"`
	Provider string `json:"provider"`
	Module   string `json:"module"`
	Change   string `json:"change"`
}

// GraphSummary counts the changes; a replace counts once in Add and once in
// Destroy.
type GraphSummary struct {
	Add     int `json:"add"`
	Change  int `json:"change"`
	Destroy int `json:"destroy"`
}

// Graph is GET /runs/{id}/graph (edges are not read).
type Graph struct {
	Nodes   []GraphNode  `json:"nodes"`
	Summary GraphSummary `json:"summary"`
}

// Workspace is one entry of GET /workspaces (WorkspaceResponse).
type Workspace struct {
	ID          string            `json:"id"`
	Name        string            `json:"name"`
	Environment string            `json:"environment"`
	Region      string            `json:"region"`
	RepoRef     string            `json:"repo_ref"`
	Kind        string            `json:"kind"`
	Tags        map[string]string `json:"tags"`
	DriftStatus string            `json:"drift_status"` // unknown | clean | drifted
}

// StateLock is GET /workspaces/{id}/state-lock.
type StateLock struct {
	Held       bool   `json:"held"`
	RunID      string `json:"run_id,omitempty"`
	AcquiredAt string `json:"acquired_at,omitempty"`
}

// DriftResource is one resource of a drift report.
type DriftResource struct {
	Address   string `json:"address"`
	Type      string `json:"type"`
	DriftType string `json:"drift_type"` // modified | untracked | deleted | mismatch
	Summary   string `json:"summary"`
}

// DriftReport is GET /drift/{workspace_id} (DriftReportDetailOut).
type DriftReport struct {
	WorkspaceID    string          `json:"workspace_id"`
	HasDrift       bool            `json:"has_drift"`
	Summary        string          `json:"summary"`
	DetectedAt     *time.Time      `json:"detected_at,omitempty"`
	ModifiedCount  int             `json:"modified_count"`
	UntrackedCount int             `json:"untracked_count"`
	DeletedCount   int             `json:"deleted_count"`
	MismatchCount  int             `json:"mismatch_count"`
	Resources      []DriftResource `json:"resources"`
}

// ServerInfo is GET /api/v1/server-info.
type ServerInfo struct {
	Version string `json:"version"`
}

// API is what Yumdrake calls on TerraDuckTel. *Client implements it; tests
// use the fake server in package terraducktel/tdtfake through a real *Client.
//
// Errors: an *APIError for an answer with a status of 400 or more, another
// error when no answer came. No error text ever holds the key.
type API interface {
	ServerInfo(ctx context.Context) (ServerInfo, error)
	// Workspaces lists the workspaces the key can see; tags (key → value) are
	// AND-ed, and an empty value matches any value of the key.
	Workspaces(ctx context.Context, tags map[string]string) ([]Workspace, error)
	Workspace(ctx context.Context, id string) (Workspace, error)
	StateLock(ctx context.Context, workspaceID string) (StateLock, error)
	// ActiveRuns lists the workspace's runs that have not ended.
	ActiveRuns(ctx context.Context, workspaceID string) ([]Run, error)
	CreateRun(ctx context.Context, workspaceID string, req RunRequest) (Run, error)
	Run(ctx context.Context, id string) (Run, error)
	// Steps reads the run's timeline from position since on, without logs.
	Steps(ctx context.Context, runID string, since int) ([]RunStep, error)
	Graph(ctx context.Context, runID string) (Graph, error)
	Approve(ctx context.Context, runID, comment string) error
	Reject(ctx context.Context, runID, comment string) error
	Cancel(ctx context.Context, runID string) error
	Drift(ctx context.Context, workspaceID string) (DriftReport, error)
	// RunURL is the address of the run in TerraDuckTel's web interface.
	RunURL(runID string) string
}
