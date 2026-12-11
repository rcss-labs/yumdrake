package tools

import "context"

type unknownLabelLookup struct{}

// NewLabelLookup returns a lookup that answers UnknownLabel for every environment; the label task implements it.
func NewLabelLookup(APIClient) LabelLookup { return unknownLabelLookup{} }

func (unknownLabelLookup) LabelOf(context.Context, string) (string, error) { return UnknownLabel, nil }
