package tools

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"unicode/utf8"

	"github.com/rcss-labs/yumdrake/assistant/internal/provider"
	"github.com/rcss-labs/yumdrake/assistant/internal/wire"
)

// proposeTools returns propose_action, which draws a card and performs no request.
func proposeTools(Deps) []Tool { return []Tool{proposeAction{}} }

type proposeAction struct{}

type proposeArgs struct {
	Kind        string  `json:"kind"`
	RunID       *int64  `json:"run_id"`
	JobID       *int64  `json:"job_id"`
	Environment *string `json:"environment"`
	Reason      string  `json:"reason"`
}

func (proposeAction) Def() provider.ToolDef {
	return provider.ToolDef{
		Name:        "propose_action",
		Description: "Propose one action for the person to confirm: run a job, re-run the failed services of a run, or cancel a run. It executes nothing.",
		Schema: json.RawMessage(`{
  "type": "object",
  "properties": {
    "kind": {"type": "string", "enum": ["run", "rerun_failed", "cancel"]},
    "run_id": {"type": "integer"},
    "job_id": {"type": "integer"},
    "environment": {"type": "string"},
    "reason": {"type": "string", "minLength": 1, "maxLength": 300}
  },
  "required": ["kind", "reason"],
  "additionalProperties": false
}`),
	}
}

func (proposeAction) Run(_ context.Context, raw json.RawMessage) (Result, Status, error) {
	var args proposeArgs
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&args); err != nil {
		return proposeError(fmt.Sprintf("bad arguments: %v", err)), StatusError, nil
	}
	if utf8.RuneCountInString(args.Reason) < 1 || utf8.RuneCountInString(args.Reason) > 300 {
		return proposeError("reason must be 1 to 300 characters"), StatusError, nil
	}
	fields := map[string]any{"proposed": true, "kind": args.Kind, "reason": args.Reason}
	switch args.Kind {
	case "run":
		if args.JobID == nil {
			return proposeError("kind run needs job_id"), StatusError, nil
		}
		if args.Environment == nil {
			return proposeError("kind run needs environment"), StatusError, nil
		}
		fields["job_id"] = *args.JobID
		fields["environment"] = *args.Environment
	case "rerun_failed", "cancel":
		if args.RunID == nil {
			return proposeError(fmt.Sprintf("kind %s needs run_id", args.Kind)), StatusError, nil
		}
		if args.JobID != nil {
			return proposeError(fmt.Sprintf("kind %s takes run_id, not job_id", args.Kind)), StatusError, nil
		}
		fields["run_id"] = *args.RunID
	default:
		return proposeError(fmt.Sprintf("unknown kind %q", args.Kind)), StatusError, nil
	}
	return Result{Rows: []Row{{Fields: fields}}}, StatusOK, nil
}

func proposeError(note string) Result { return Result{Notes: []string{note}} }

// ProposalOf reads the card a propose_action result carries; it is false for any other result.
func ProposalOf(res Result) (wire.Card, bool) {
	if len(res.Rows) != 1 {
		return wire.Card{}, false
	}
	fields := res.Rows[0].Fields
	if proposed, _ := fields["proposed"].(bool); !proposed {
		return wire.Card{}, false
	}
	kind, _ := fields["kind"].(string)
	reason, _ := fields["reason"].(string)
	card := wire.Card{Kind: kind, Reason: reason, Params: map[string]any{}}
	switch kind {
	case "run":
		jobID, _ := fields["job_id"].(int64)
		environment, _ := fields["environment"].(string)
		card.JobID = &jobID
		card.Params["environment"] = environment
	case "rerun_failed", "cancel":
		runID, _ := fields["run_id"].(int64)
		card.RunID = &runID
	default:
		return wire.Card{}, false
	}
	return card, true
}
