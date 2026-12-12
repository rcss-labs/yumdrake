package assistantproxy

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"

	"github.com/rcss-labs/yumdrake/internal/store"
)

// TaskWeeklyDigest is the ledger task of a team's weekly digest. It is not a
// chat task: KnownTask is false for it, so no one can ask it through the chat.
const TaskWeeklyDigest = "weekly_digest"

// Outcomes of a digest call (DigestResult.Outcome).
const (
	DigestDone       = "done"        // Text is the summary
	DigestRefusal    = "refusal"     // the model refused; Text is empty
	DigestLimitUnits = "limit_units" // the answer reached MaxUnits; Text is empty
	DigestError      = "error"       // the provider failed; Error says how, in words
)

// DigestRequest is the body of POST {assistant}/v1/digest: one model call
// with no tools and no conversation. Facts is the week as plain text; Labels
// are the environment labels the facts come from, so the assistant redacts by
// their policy and the provider sees no more than the policy lets it.
type DigestRequest struct {
	RequestID      string                `json:"request_id"`
	Provider       string                `json:"provider"`
	Model          string                `json:"model"`
	ProviderConfig map[string]string     `json:"provider_config"`
	Policy         store.AssistantPolicy `json:"policy"`
	Labels         []string              `json:"labels"`
	Facts          string                `json:"facts"`
	MaxUnits       int64                 `json:"max_units"`
}

// DigestResult is the answer of POST {assistant}/v1/digest. Text has the real
// values restored; it is Slack mrkdwn that the orchestrator escapes before
// posting.
type DigestResult struct {
	Outcome  string `json:"outcome"`
	Text     string `json:"text"`
	UnitsIn  int64  `json:"units_in"`
	UnitsOut int64  `json:"units_out"`
	Error    string `json:"error"`
}

// Summariser is what the weekly digest needs of the assistant service.
// HTTPClient implements it.
type Summariser interface {
	Digest(ctx context.Context, req DigestRequest) (DigestResult, error)
}

var _ Summariser = (*HTTPClient)(nil)

// Digest asks for one summary. A status other than 200 is an error.
func (c *HTTPClient) Digest(ctx context.Context, req DigestRequest) (DigestResult, error) {
	out, err := c.callWithin(ctx, digestCallTimeout, http.MethodPost, "/v1/digest", nil, req)
	if err != nil {
		return DigestResult{}, err
	}
	var res DigestResult
	if err := json.Unmarshal(out, &res); err != nil {
		return DigestResult{}, fmt.Errorf("%w: unreadable answer", ErrUnavailable)
	}
	return res, nil
}
