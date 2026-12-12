package backupcheck

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"time"
)

const (
	slackResponseLimit = 64 << 10
	slackClientTimeout = 10 * time.Second
)

type slackMessage struct {
	Text string `json:"text"`
}

// PostFailure posts text to the Slack incoming webhook at webhookURL, which
// must be an https URL. A nil client gets a 10 second timeout. Errors never
// contain webhookURL: the URL is the secret.
func PostFailure(ctx context.Context, client *http.Client, webhookURL, text string) error {
	u, err := url.Parse(webhookURL)
	if err != nil || u.Scheme != "https" || u.Host == "" {
		return errors.New("slack webhook: the URL must be https")
	}
	if client == nil {
		client = &http.Client{Timeout: slackClientTimeout}
	}

	body, err := json.Marshal(slackMessage{Text: text})
	if err != nil {
		return fmt.Errorf("slack webhook: encode message: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, webhookURL, bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("slack webhook: build request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := client.Do(req)
	if err != nil {
		var urlErr *url.Error
		if errors.As(err, &urlErr) {
			err = urlErr.Err
		}
		return fmt.Errorf("slack webhook: post failed: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, slackResponseLimit))

	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return fmt.Errorf("slack webhook: HTTP %d", resp.StatusCode)
	}
	return nil
}
