package tools

import "context"

type unknownLabelLookup struct{}

// NewLabelLookup returns a lookup that answers UnknownLabel for every environment; the label task implements it.
func NewLabelLookup(APIClient) LabelLookup { return unknownLabelLookup{} }

func (unknownLabelLookup) LabelOf(context.Context, string) (string, error) { return UnknownLabel, nil }

func (unknownLabelLookup) LabelOfRun(context.Context, int64) (string, error) {
	return UnknownLabel, nil
}
