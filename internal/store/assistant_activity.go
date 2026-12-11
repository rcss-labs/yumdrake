package store

import "context"

// ListAssistantActivity returns the requests f selects, newest first.
func ListAssistantActivity(ctx context.Context, db DBTX, f AssistantActivityFilter) ([]AssistantActivityRow, error) {
	return nil, errAssistantUsageTODO
}
