package engine

import "context"

type assistantCardKey struct{}

// WithAssistantCard marks ctx as carrying an assistant card the API has
// verified for the caller, so the audit detail of the action names it.
func WithAssistantCard(ctx context.Context, cardID string) context.Context {
	return context.WithValue(ctx, assistantCardKey{}, cardID)
}

// withCardDetail adds "via" and "assistant_card" to detail when ctx carries a
// card, and returns detail.
func withCardDetail(ctx context.Context, detail map[string]any) map[string]any {
	if id, _ := ctx.Value(assistantCardKey{}).(string); id != "" {
		detail["via"] = "assistant"
		detail["assistant_card"] = id
	}
	return detail
}
