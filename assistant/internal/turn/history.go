package turn

import (
	"encoding/json"
	"strings"

	"github.com/rcss-labs/yumdrake/assistant/internal/convo"
	"github.com/rcss-labs/yumdrake/assistant/internal/provider"
	"github.com/rcss-labs/yumdrake/assistant/internal/wire"
)

// storedUser is the content of a stored user message: the redacted text.
type storedUser struct {
	Text string `json:"text"`
}

// storedAssistant is the content of a stored assistant message, with placeholders and without any tool result body.
type storedAssistant struct {
	Text      string                `json:"text"`
	Tools     []wire.StoredToolLine `json:"tools"`
	Citations []wire.Cite           `json:"citations"`
	Cards     []wire.Card           `json:"cards"`
	Risk      *wire.Risk            `json:"risk"`
	// Kept since the panel redesign; an older row has none of them.
	RequestID string `json:"request_id,omitempty"`
	Model     string `json:"model,omitempty"`
	Units     int64  `json:"units,omitempty"`
	Seconds   int    `json:"seconds,omitempty"`
}

// buildHistory turns stored messages into the provider's view. A tool call of an earlier turn is one line of the
// assistant message: the model reads the evidence again if it needs it, under today's permissions.
func buildHistory(msgs []convo.Message) []provider.Message {
	var history []provider.Message
	for _, m := range msgs {
		switch m.Role {
		case "user":
			var row storedUser
			if json.Unmarshal(m.Content, &row) == nil && row.Text != "" {
				history = append(history, provider.Message{Role: provider.RoleUser, Parts: []provider.Part{{Text: row.Text}}})
			}
		case "assistant":
			var row storedAssistant
			if json.Unmarshal(m.Content, &row) != nil {
				continue
			}
			parts := []string{}
			if row.Text != "" {
				parts = append(parts, row.Text)
			}
			for _, tool := range row.Tools {
				parts = append(parts, "(earlier: "+tool.Name+" "+tool.Args+" → "+tool.Status+")")
			}
			if len(parts) > 0 {
				history = append(history, provider.Message{Role: provider.RoleAssistant, Parts: []provider.Part{{Text: strings.Join(parts, "\n")}}})
			}
		}
	}
	return history
}
