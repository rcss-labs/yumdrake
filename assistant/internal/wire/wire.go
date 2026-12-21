// Package wire holds the JSON of the envelope the orchestrator sends and of the events and stored conversations
// the assistant returns. It mirrors the root module's internal/assistantproxy/types.go: the two modules share no
// code, and a golden test in the end-to-end suite keeps them in step.
package wire

// Event names, as sent in the SSE "event:" field.
const (
	EventMeta  = "meta"
	EventTool  = "tool"
	EventText  = "text"
	EventCite  = "cite"
	EventCard  = "card"
	EventRisk  = "risk"
	EventUsage = "usage"
	EventError = "error"
	EventDone  = "done"
)

// Done reasons.
const (
	DoneComplete       = "complete"
	DoneLimitToolCalls = "limit_tool_calls"
	DoneLimitRounds    = "limit_rounds"
	DoneLimitUnits     = "limit_units"
	DoneLimitTime      = "limit_time"
	DoneRefusal        = "refusal"
	DoneError          = "error"
)

// Envelope is the body of POST /v1/chat.
type Envelope struct {
	RequestID      string            `json:"request_id"`
	User           User              `json:"user"`
	ConversationID *string           `json:"conversation_id"`
	Task           string            `json:"task"`
	Message        string            `json:"message"`
	Context        PageContext       `json:"context"`
	DelegatedToken string            `json:"delegated_token"`
	Provider       string            `json:"provider"`
	Model          string            `json:"model"`
	ProviderConfig map[string]string `json:"provider_config,omitempty"`
	Policy         Policy            `json:"policy"`
	Cards          bool              `json:"cards"`
	Limits         Limits            `json:"limits"`
	// DisabledTools are the tools an administrator turned off for everyone; none of them is offered to the model.
	DisabledTools []string `json:"disabled_tools,omitempty"`
}

// User is the person the turn runs for.
type User struct {
	ID   int64  `json:"id"`
	Name string `json:"name"`
}

// PageContext says where in the web UI the question was asked.
type PageContext struct {
	Page        string `json:"page"`
	RunID       int64  `json:"run_id,omitempty"`
	JobID       int64  `json:"job_id,omitempty"`
	Environment string `json:"environment,omitempty"`
	Service     string `json:"service,omitempty"`
}

// Policy is the data policy: a default and one entry per environment label.
type Policy struct {
	Default LabelPolicy            `json:"default"`
	Labels  map[string]LabelPolicy `json:"labels"`
}

// LabelPolicy says which providers may see data of a label and whether it is redacted first.
type LabelPolicy struct {
	Send   string `json:"send"` // "bedrock_only", "any" or "none"
	Redact bool   `json:"redact"`
}

// Limits bound one turn.
type Limits struct {
	MaxUnits     int64 `json:"max_units"`
	MaxToolCalls int   `json:"max_tool_calls"`
}

// Event is one server-sent event: its name and the payload that is marshalled to JSON.
type Event struct {
	Name string
	Data any
}

// Meta opens a stream.
type Meta struct {
	// RequestID is the ledger row of the turn, the one the person rates the answer by.
	RequestID      string `json:"request_id,omitempty"`
	ConversationID string `json:"conversation_id"`
	Provider       string `json:"provider"`
	Model          string `json:"model"`
}

// ToolLine reports one tool call; Status is "ok", "denied", "policy" or "error".
type ToolLine struct {
	Name   string `json:"name"`
	Args   string `json:"args"`
	Status string `json:"status"`
}

// Text is a piece of the answer.
type Text struct {
	Delta string `json:"delta"`
}

// Cite is a citation; its fields are those of the web AssistantCitation.
type Cite struct {
	N       int    `json:"n"`
	Handle  string `json:"handle"`
	Kind    string `json:"kind"` // log, config, doc, run, audit, job
	Quote   string `json:"quote"`
	RunID   int64  `json:"run_id,omitempty"`
	LegID   int64  `json:"leg_id,omitempty"`
	Seq     int64  `json:"seq,omitempty"`
	Service string `json:"service,omitempty"`
	File    string `json:"file,omitempty"`
	Key     string `json:"key,omitempty"`
	Guide   string `json:"guide,omitempty"`
	Heading string `json:"heading,omitempty"`
	AuditID int64  `json:"audit_id,omitempty"`
	JobID   int64  `json:"job_id,omitempty"`
}

// Card proposes an action; Kind is "run", "rerun_failed" or "cancel".
type Card struct {
	Kind   string         `json:"kind"`
	RunID  *int64         `json:"run_id,omitempty"`
	JobID  *int64         `json:"job_id,omitempty"`
	Params map[string]any `json:"params"`
	Reason string         `json:"reason"`
}

// Risk is the risk read of a plan summary; Level is "low", "medium" or "high".
type Risk struct {
	Level string `json:"level"`
	Note  string `json:"note"`
}

// Usage counts tokens of one model round.
type Usage struct {
	In  int64 `json:"in"`
	Out int64 `json:"out"`
}

// ErrorEvent ends a stream that failed.
type ErrorEvent struct {
	Code     string `json:"code"`
	Message  string `json:"message"`
	Provider string `json:"provider,omitempty"`
}

// Done ends a stream.
type Done struct {
	Reason string `json:"reason"`
}

// ConversationSummary is one row of the conversation list.
type ConversationSummary struct {
	ID        string `json:"id"`
	Task      string `json:"task"`
	Title     string `json:"title"`
	UpdatedAt string `json:"updated_at"`
	// Context is where the first question was asked; the history names it ("Run #4812").
	Context PageContext `json:"context"`
}

// Conversation is a stored conversation with its messages.
type Conversation struct {
	ConversationSummary
	Context  PageContext     `json:"context"`
	Messages []StoredMessage `json:"messages"`
}

// StoredToolLine is a tool call as kept with a message.
type StoredToolLine struct {
	Name   string `json:"name"`
	Args   string `json:"args"`
	Status string `json:"status"`
}

// StoredMessage is a message as the web shows it after a reload.
type StoredMessage struct {
	Role      string           `json:"role"` // "user" or "assistant"
	Text      string           `json:"text"`
	Tools     []StoredToolLine `json:"tools"`
	Citations []Cite           `json:"citations"`
	Cards     []Card           `json:"cards"`
	Risk      *Risk            `json:"risk,omitempty"`
	// The four fields below belong to an assistant message stored since the panel redesign; older ones have none.
	RequestID string `json:"request_id,omitempty"`
	Model     string `json:"model,omitempty"`
	Units     int64  `json:"units,omitempty"`
	Seconds   int    `json:"seconds,omitempty"`
}

// TestRequest is the body of POST /v1/test.
type TestRequest struct {
	Provider string            `json:"provider"`
	Model    string            `json:"model"`
	Config   map[string]string `json:"provider_config,omitempty"`
}

// TestResult is the answer of POST /v1/test.
type TestResult struct {
	OK    bool   `json:"ok"`
	Reply string `json:"reply,omitempty"`
	Error string `json:"error,omitempty"`
}

// Info is the answer of GET /v1/info.
type Info struct {
	Version       string   `json:"version"`
	SecretsPrefix string   `json:"secrets_prefix"`
	EnvKeys       []string `json:"env_keys"`
	AllowFake     bool     `json:"allow_fake"`
}

// DigestRequest is the body of POST /v1/digest: one model call with no tools and no conversation, for a team's
// weekly digest. It mirrors the root module's assistantproxy.DigestRequest.
type DigestRequest struct {
	RequestID      string            `json:"request_id"`
	Provider       string            `json:"provider"`
	Model          string            `json:"model"`
	ProviderConfig map[string]string `json:"provider_config"`
	Policy         Policy            `json:"policy"`
	Labels         []string          `json:"labels"`
	Facts          string            `json:"facts"`
	MaxUnits       int64             `json:"max_units"`
}

// Outcomes of a digest call.
const (
	DigestDone       = "done"
	DigestRefusal    = "refusal"
	DigestLimitUnits = "limit_units"
	DigestError      = "error"
)

// DigestResult is the answer of POST /v1/digest. Text has the real values restored.
type DigestResult struct {
	Outcome  string `json:"outcome"`
	Text     string `json:"text"`
	UnitsIn  int64  `json:"units_in"`
	UnitsOut int64  `json:"units_out"`
	Error    string `json:"error"`
}

// PaletteRequest is the body of POST /v1/palette: one model call that turns a person's words into a choice of
// job, environment, inputs and versions for the run form. The model may call one tool, fill_run_form, and must;
// nothing runs. It mirrors the root module's assistantproxy.PaletteRequest.
type PaletteRequest struct {
	RequestID      string            `json:"request_id"`
	Provider       string            `json:"provider"`
	Model          string            `json:"model"`
	ProviderConfig map[string]string `json:"provider_config"`
	Policy         Policy            `json:"policy"`
	// Labels are the environment labels of the candidates, so the text is redacted by their policy.
	Labels []string `json:"labels"`
	// Text is the person's words, 1 to 300 characters.
	Text string `json:"text"`
	// Jobs are the only candidates: jobs the person may start, each with only the environments they may start it in.
	Jobs     []PaletteJob `json:"jobs"`
	MaxUnits int64        `json:"max_units"`
}

// PaletteJob is one candidate job.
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

// PaletteInput is one input a candidate job declares. Type is text, integer, boolean or choice.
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

// MaxPaletteChoices is how many ranked choices a palette answer keeps at most.
const MaxPaletteChoices = 3

// Outcomes of a palette call; the same words as a digest call.
const (
	PaletteDone       = "done"
	PaletteRefusal    = "refusal"
	PaletteLimitUnits = "limit_units"
	PaletteError      = "error"
)

// PaletteResult is the answer of POST /v1/palette. Choices are as the model gave them, best first, at most
// MaxPaletteChoices, with redacted values restored; the orchestrator validates every one of them.
type PaletteResult struct {
	Outcome  string          `json:"outcome"`
	Choices  []PaletteChoice `json:"choices"`
	UnitsIn  int64           `json:"units_in"`
	UnitsOut int64           `json:"units_out"`
	Error    string          `json:"error"`
}

// PaletteChoice is one ranked reading of the words. Confidence is the model's own, from 0 to 1.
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

// PaletteGroupChoice is a version for one group and, when not empty, the only services of it to deploy.
type PaletteGroupChoice struct {
	Group    string   `json:"group"`
	Version  string   `json:"version"`
	Services []string `json:"services"`
}

// PricesRequest is the body of POST /v1/prices: ask what the listed models of one provider cost. Prices are looked
// up from public sources only; nothing about the installation is sent. It mirrors the root module's
// assistantproxy.PricesRequest.
type PricesRequest struct {
	Provider       string            `json:"provider"`
	Models         []string          `json:"models"`
	ProviderConfig map[string]string `json:"provider_config,omitempty"`
}

// Price sources, as sent in PriceRow.Source.
const (
	PriceSourceAWS        = "aws_price_list"
	PriceSourceOpenRouter = "openrouter"
	PriceSourceNone       = "none" // the fake provider: nothing to pay
)

// Price rates, as sent in PriceRow.Rate. Only Bedrock has them.
const (
	PriceRateGlobal   = "global"
	PriceRateRegional = "regional"
)

// PriceRow is the price of one requested model, in US dollars per million tokens. When Found is false In and Out are
// 0 and Error says why, in words.
type PriceRow struct {
	Model  string  `json:"model"`
	In     float64 `json:"in"`
	Out    float64 `json:"out"`
	Source string  `json:"source"`
	Rate   string  `json:"rate"`
	Found  bool    `json:"found"`
	Error  string  `json:"error"`
}

// PricesResult is the answer of POST /v1/prices: one row per requested model, in the order asked.
type PricesResult struct {
	Prices []PriceRow `json:"prices"`
}
