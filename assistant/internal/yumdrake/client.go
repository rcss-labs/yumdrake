// Package yumdrake reads Yumdrake's HTTP API with the delegated token. It only ever sends GET.
package yumdrake

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/rcss-labs/yumdrake/assistant/internal/tools"
)

const (
	apiPrefix      = "/api/v1/"
	maxAnswerBytes = 4 << 20
	requestTimeout = 20 * time.Second
)

// Client reads the orchestrator's /api/v1 with a bearer token.
type Client struct {
	baseURL   string
	token     string
	userAgent string
	http      *http.Client
}

var _ tools.APIClient = (*Client)(nil)

// New returns a client for the API at baseURL. A nil transport uses the default one.
func New(baseURL, token, userAgent string, transport http.RoundTripper) (*Client, error) {
	parsed, err := url.Parse(baseURL)
	if err != nil {
		return nil, fmt.Errorf("base URL: %w", err)
	}
	if (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
		return nil, errors.New("base URL must be an absolute http or https URL")
	}
	httpClient := &http.Client{
		Timeout:   requestTimeout,
		Transport: transport,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	return &Client{
		baseURL:   strings.TrimSuffix(baseURL, "/"),
		token:     token,
		userAgent: userAgent,
		http:      httpClient,
	}, nil
}

// Get reads path (which must start with /api/v1/) with query and decodes the answer into into.
func (c *Client) Get(ctx context.Context, path string, query url.Values, into any) error {
	if err := checkPath(path); err != nil {
		return err
	}
	target := c.baseURL + path
	if len(query) > 0 {
		target += "?" + query.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return fmt.Errorf("build request for %s: %w", path, err)
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", c.userAgent)

	resp, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("call %s: %w", path, err)
	}
	defer func() { _ = resp.Body.Close() }()

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxAnswerBytes+1))
	if err != nil {
		return fmt.Errorf("read answer to %s: %w", path, err)
	}
	if len(body) > maxAnswerBytes {
		return fmt.Errorf("answer to %s: answer too large", path)
	}
	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		return fmt.Errorf("answer to %s: unexpected redirect (status %d)", path, resp.StatusCode)
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return apiErrorFrom(resp.StatusCode, body)
	}
	if err := json.Unmarshal(body, into); err != nil {
		return fmt.Errorf("decode answer to %s: %w", path, err)
	}
	return nil
}

func checkPath(path string) error {
	switch {
	case !strings.HasPrefix(path, apiPrefix):
		return fmt.Errorf("path %q must start with %s", path, apiPrefix)
	case strings.Contains(path, ".."), strings.Contains(path, "//"),
		strings.Contains(path, "?"), strings.Contains(path, "#"), strings.Contains(path, "://"):
		return fmt.Errorf("path %q is not a plain API path", path)
	}
	return nil
}

type errorEnvelope struct {
	Error struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
}

func apiErrorFrom(status int, body []byte) *tools.APIError {
	var envelope errorEnvelope
	if err := json.Unmarshal(body, &envelope); err == nil && envelope.Error.Code != "" {
		return &tools.APIError{Status: status, Code: envelope.Error.Code, Message: envelope.Error.Message}
	}
	return &tools.APIError{Status: status, Code: fmt.Sprintf("http_%d", status)}
}
