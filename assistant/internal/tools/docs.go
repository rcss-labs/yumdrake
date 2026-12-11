package tools

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/rcss-labs/yumdrake/assistant/internal/provider"
)

// maxSearchHits is the most hits search_docs returns; it is also the default when the model gives no limit.
const maxSearchHits = 8

func docTools(d Deps) []Tool {
	return []Tool{searchDocs{docs: d.Docs}, readDoc{docs: d.Docs}}
}

type searchDocs struct{ docs DocSearcher }

type searchDocsArgs struct {
	Query *string `json:"query"`
	Limit *int    `json:"limit"`
}

func (searchDocs) Def() provider.ToolDef {
	return provider.ToolDef{
		Name:        "search_docs",
		Description: "Search the Yumdrake guides and YAML reference by keyword; returns matching sections with links.",
		Schema: json.RawMessage(`{"type":"object","properties":{` +
			`"query":{"type":"string","minLength":1,"description":"Words to look for."},` +
			`"limit":{"type":"integer","minimum":1,"maximum":8,"description":"Most hits to return."}},` +
			`"required":["query"],"additionalProperties":false}`),
	}
}

func (s searchDocs) Run(ctx context.Context, args json.RawMessage) (Result, Status, error) {
	if err := ctx.Err(); err != nil {
		return Result{}, StatusError, err
	}
	var in searchDocsArgs
	if err := decodeArgs(args, &in); err != nil {
		return badArguments(err)
	}
	if in.Query == nil {
		return badArguments(fmt.Errorf("query is required"))
	}
	if strings.TrimSpace(*in.Query) == "" {
		return badArguments(fmt.Errorf("query must not be empty"))
	}
	limit := maxSearchHits
	if in.Limit != nil {
		if *in.Limit < 1 || *in.Limit > maxSearchHits {
			return badArguments(fmt.Errorf("limit must be between 1 and %d", maxSearchHits))
		}
		limit = *in.Limit
	}
	var rows []Row
	for _, hit := range s.docs.Search(*in.Query, limit) {
		rows = append(rows, Row{
			Handles: []string{DocHandle(hit.Guide, hit.HeadingID)},
			Fields: map[string]any{
				"guide":   hit.Guide,
				"heading": hit.Heading,
				"snippet": Clip(hit.Snippet, MaxDetailChars),
				"link":    hit.Link,
			},
		})
	}
	return Result{Rows: rows}, StatusOK, nil
}

type readDoc struct{ docs DocSearcher }

type readDocArgs struct {
	Guide   *string `json:"guide"`
	Heading *string `json:"heading"`
}

func (readDoc) Def() provider.ToolDef {
	return provider.ToolDef{
		Name:        "read_doc",
		Description: "Read one section of a Yumdrake guide or the YAML reference, named by guide and heading id from search_docs.",
		Schema: json.RawMessage(`{"type":"object","properties":{` +
			`"guide":{"type":"string","minLength":1,"description":"The guide name, as search_docs returns it."},` +
			`"heading":{"type":"string","minLength":1,"description":"The heading id, as search_docs returns it."}},` +
			`"required":["guide","heading"],"additionalProperties":false}`),
	}
}

func (r readDoc) Run(ctx context.Context, args json.RawMessage) (Result, Status, error) {
	if err := ctx.Err(); err != nil {
		return Result{}, StatusError, err
	}
	var in readDocArgs
	if err := decodeArgs(args, &in); err != nil {
		return badArguments(err)
	}
	if in.Guide == nil || *in.Guide == "" {
		return badArguments(fmt.Errorf("guide is required"))
	}
	if in.Heading == nil || *in.Heading == "" {
		return badArguments(fmt.Errorf("heading is required"))
	}
	section, ok := r.docs.Read(*in.Guide, *in.Heading)
	if !ok {
		return Result{Notes: []string{"no such section"}}, StatusError, nil
	}
	row := Row{
		Handles: []string{DocHandle(section.Guide, section.HeadingID)},
		Fields: map[string]any{
			"guide":   section.Guide,
			"heading": section.Heading,
			"text":    Clip(section.Text, MaxDetailChars),
			"link":    section.Link,
		},
	}
	return Result{Rows: []Row{row}}, StatusOK, nil
}

// decodeArgs decodes a tool's arguments, refusing fields the schema does not name.
func decodeArgs(args json.RawMessage, into any) error {
	decoder := json.NewDecoder(bytes.NewReader(args))
	decoder.DisallowUnknownFields()
	return decoder.Decode(into)
}

func badArguments(err error) (Result, Status, error) {
	return Result{Notes: []string{"bad arguments: " + err.Error()}}, StatusError, nil
}
