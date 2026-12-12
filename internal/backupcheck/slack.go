package backupcheck

import (
	"context"
	"net/http"
)

// PostFailure posts text to the Slack incoming webhook at webhookURL, which
// must be an https URL. A nil client gets a 10 second timeout. Errors never
// contain webhookURL: the URL is the secret.
func PostFailure(ctx context.Context, client *http.Client, webhookURL, text string) error {
	panic("not implemented: task T3")
}
