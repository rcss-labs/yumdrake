package assistantproxy

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"time"

	"github.com/rcss-labs/yumdrake/internal/store"
)

// TaskPaletteAsk is the ledger task of a plain-words request from the command
// palette. It is not a chat task: KnownTask is false for it, so no one can ask
// it through the chat. It uses the fast model.
const TaskPaletteAsk = "palette_ask"

// paletteCallTimeout bounds one palette call; the person is waiting for it.
const paletteCallTimeout = 45 * time.Second

// MaxPaletteChoices is how many ranked choices a palette answer has at most.
const MaxPaletteChoices = 3

// Outcomes of a palette call (PaletteResult.Outcome).
const (
	PaletteDone       = "done"        // Choices holds the model's ranked readings
	PaletteRefusal    = "refusal"     // the model refused; Choices is empty
	PaletteLimitUnits = "limit_units" // the answer reached MaxUnits; Choices is empty
	PaletteError      = "error"       // the provider failed or gave no tool call; Error says how, in words
)

// PaletteRequest is the body of POST {assistant}/v1/palette: one model call
// that must call the fill_run_form tool once. Jobs are the only candidates
// (jobs and environments the person may start); Labels are the labels of
// their environments, so the assistant redacts by their policy.
type PaletteRequest struct {
	RequestID      string                `json:"request_id"`
	Provider       string                `json:"provider"`
	Model          string                `json:"model"`
	ProviderConfig map[string]string     `json:"provider_config"`
	Policy         store.AssistantPolicy `json:"policy"`
	Labels         []string              `json:"labels"`
	Text           string                `json:"text"`
	Jobs           []PaletteJob          `json:"jobs"`
	MaxUnits       int64                 `json:"max_units"`
}

// PaletteJob is one candidate job; ID is the job's text id.
type PaletteJob struct {
	ID           string               `json:"id"`
	Title        string               `json:"title"`
	Environments []PaletteEnvironment `json:"environments"`
	Inputs       []PaletteInput       `json:"inputs"`
	Groups       []PaletteGroup       `json:"groups"`
}

// PaletteEnvironment is one environment a candidate job may be started in.
type PaletteEnvironment struct {
	Name  string `json:"name"`
	Label string `json:"label"`
}

// PaletteInput is one input a candidate job declares.
type PaletteInput struct {
	Name    string   `json:"name"`
	Title   string   `json:"title"`
	Type    string   `json:"type"`
	Options []string `json:"options,omitempty"`
	Min     *int     `json:"min,omitempty"`
	Max     *int     `json:"max,omitempty"`
}

// PaletteGroup is one service group of a candidate job.
type PaletteGroup struct {
	ID           string   `json:"id"`
	Label        string   `json:"label"`
	Services     []string `json:"services"`
	NeedsVersion bool     `json:"needs_version"`
}

// PaletteResult is the answer of POST {assistant}/v1/palette. Nothing in it
// is trusted: the orchestrator validates every choice against the candidates.
type PaletteResult struct {
	Outcome  string          `json:"outcome"`
	Choices  []PaletteChoice `json:"choices"`
	UnitsIn  int64           `json:"units_in"`
	UnitsOut int64           `json:"units_out"`
	Error    string          `json:"error"`
}

// PaletteChoice is one ranked reading; Confidence is the model's, 0 to 1.
type PaletteChoice struct {
	JobID       string               `json:"job_id"`
	Environment string               `json:"environment"`
	Inputs      []PaletteValue       `json:"inputs"`
	Selection   []PaletteGroupChoice `json:"selection"`
	Confidence  float64              `json:"confidence"`
}

// PaletteValue is one input value, as text.
type PaletteValue struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

// PaletteGroupChoice is a version for one group and, when not empty, the only
// services of it to deploy.
type PaletteGroupChoice struct {
	Group    string   `json:"group"`
	Version  string   `json:"version"`
	Services []string `json:"services"`
}

// PaletteFiller is what the command palette needs of the assistant service.
// HTTPClient implements it; the api finds it on Deps.Assistant by a type
// assertion, so the chat Client interface and its fakes are unchanged.
type PaletteFiller interface {
	Palette(ctx context.Context, req PaletteRequest) (PaletteResult, error)
}

var _ PaletteFiller = (*HTTPClient)(nil)

// Palette asks for one reading of the words. A status other than 200 is an
// error; 403 means the data policy kept a label from the provider.
func (c *HTTPClient) Palette(ctx context.Context, req PaletteRequest) (PaletteResult, error) {
	out, err := c.callWithin(ctx, paletteCallTimeout, http.MethodPost, "/v1/palette", nil, req)
	if err != nil {
		return PaletteResult{}, err
	}
	var res PaletteResult
	if err := json.Unmarshal(out, &res); err != nil {
		return PaletteResult{}, fmt.Errorf("%w: unreadable answer", ErrUnavailable)
	}
	return res, nil
}
