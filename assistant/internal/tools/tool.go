// Package tools holds the assistant's read-only tools, their result shaping and the citation handles.
package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"strconv"
	"strings"

	"github.com/rcss-labs/yumdrake/assistant/internal/provider"
	"github.com/rcss-labs/yumdrake/assistant/internal/wire"
)

// Result is what a tool hands back, before redaction.
type Result struct {
	Rows   []Row
	Hidden []Hidden
	Notes  []string
}

// Row is one item of a result, labelled with the environment label whose policy governs it.
type Row struct {
	Label   string
	Handles []string
	Fields  map[string]any
}

// Hidden counts rows left out because of the data policy.
type Hidden struct {
	Label  string
	Count  int
	Reason string
}

// UnknownLabel marks an environment whose label could not be resolved: the default (strictest) policy governs it.
const UnknownLabel = "\x00unknown"

// Status is the outcome of one tool call.
type Status string

// Statuses.
const (
	StatusOK     Status = "ok"
	StatusDenied Status = "denied"
	StatusPolicy Status = "policy"
	StatusError  Status = "error"
)

// Tool is one read the model may ask for.
type Tool interface {
	Def() provider.ToolDef
	// Run answers a 403 with StatusDenied or StatusPolicy and a Note, never with an error.
	Run(ctx context.Context, args json.RawMessage) (Result, Status, error)
}

// APIClient reads the orchestrator's API with the delegated token. Errors are *APIError.
type APIClient interface {
	Get(ctx context.Context, path string, query url.Values, into any) error
}

// APIError is a non-2xx answer of the orchestrator.
type APIError struct {
	Status  int
	Code    string
	Message string
}

func (e *APIError) Error() string {
	return fmt.Sprintf("api status %d %s: %s", e.Status, e.Code, e.Message)
}

// DocHit is one search result in the embedded guides.
type DocHit struct {
	Guide     string
	Heading   string
	HeadingID string
	Snippet   string
	Link      string // web link to the guide's section
	Score     int    // higher is a better match
}

// DocSection is one heading of a guide with its text.
type DocSection struct {
	Guide     string
	Heading   string
	HeadingID string
	Text      string
	Link      string // web link to the guide's section
}

// DocSearcher searches and reads the embedded guides.
type DocSearcher interface {
	Search(query string, limit int) []DocHit
	Read(guide, heading string) (DocSection, bool)
}

// LabelLookup resolves the label of an environment; it answers UnknownLabel when it is not found.
type LabelLookup interface {
	LabelOf(ctx context.Context, environment string) (label string, err error)
	LabelOfRun(ctx context.Context, runID int64) (label string, err error) // the label of the run's environment
}

// Deps is what the tools are built from.
type Deps struct {
	API     APIClient
	Docs    DocSearcher
	Labels  LabelLookup
	WebBase string
}

// Citation handles:
//
//	log:<run>:<leg>:<seq>   cfg:<run>:<service>:<file>:<key>   doc:<guide>#<heading-id>   run:<id>   audit:<id>   job:<id>

// LogHandle names one log line.
func LogHandle(run, leg, seq int64) string {
	return "log:" + strconv.FormatInt(run, 10) + ":" + strconv.FormatInt(leg, 10) + ":" + strconv.FormatInt(seq, 10)
}

// ConfigHandle names one configuration key of a run's service.
func ConfigHandle(run int64, service, file, key string) string {
	return "cfg:" + strconv.FormatInt(run, 10) + ":" + service + ":" + file + ":" + key
}

// DocHandle names one heading of a guide.
func DocHandle(guide, headingID string) string { return "doc:" + guide + "#" + headingID }

// RunHandle names a run.
func RunHandle(id int64) string { return "run:" + strconv.FormatInt(id, 10) }

// AuditHandle names an audit entry.
func AuditHandle(id int64) string { return "audit:" + strconv.FormatInt(id, 10) }

// JobHandle names a job.
func JobHandle(id int64) string { return "job:" + strconv.FormatInt(id, 10) }

// ParseHandle turns a handle into a citation with its identifying fields set (not n or quote).
func ParseHandle(h string) (wire.Cite, bool) {
	kind, rest, found := strings.Cut(h, ":")
	if !found {
		return wire.Cite{}, false
	}
	cite := wire.Cite{Handle: h}
	switch kind {
	case "log":
		parts := strings.Split(rest, ":")
		if len(parts) != 3 {
			return wire.Cite{}, false
		}
		numbers, ok := parseInts(parts)
		if !ok {
			return wire.Cite{}, false
		}
		cite.Kind, cite.RunID, cite.LegID, cite.Seq = "log", numbers[0], numbers[1], numbers[2]
	case "cfg":
		parts := strings.SplitN(rest, ":", 4) // the key is last, so it may itself contain a colon
		if len(parts) != 4 || parts[1] == "" || parts[2] == "" || parts[3] == "" {
			return wire.Cite{}, false
		}
		run, ok := parseInts(parts[:1])
		if !ok {
			return wire.Cite{}, false
		}
		cite.Kind, cite.RunID, cite.Service, cite.File, cite.Key = "config", run[0], parts[1], parts[2], parts[3]
	case "doc":
		guide, heading, ok := strings.Cut(rest, "#")
		if !ok || guide == "" || heading == "" {
			return wire.Cite{}, false
		}
		cite.Kind, cite.Guide, cite.Heading = "doc", guide, heading
	case "run", "audit", "job":
		id, ok := parseInts([]string{rest})
		if !ok {
			return wire.Cite{}, false
		}
		cite.Kind = kind
		switch kind {
		case "run":
			cite.RunID = id[0]
		case "audit":
			cite.AuditID = id[0]
		default:
			cite.JobID = id[0]
		}
	default:
		return wire.Cite{}, false
	}
	return cite, true
}

func parseInts(parts []string) ([]int64, bool) {
	numbers := make([]int64, len(parts))
	for i, part := range parts {
		n, err := strconv.ParseInt(part, 10, 64)
		if err != nil || n < 0 {
			return nil, false
		}
		numbers[i] = n
	}
	return numbers, true
}
