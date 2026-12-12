package assistantproxy

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"time"
)

const (
	jsonCallTimeout      = 10 * time.Second
	digestCallTimeout    = 3 * time.Minute
	chatHeaderTimeout    = 15 * time.Second
	maxJSONResponseBytes = 8 << 20
)

// HTTPClient is the Client that talks to the assistant service over HTTP.
// No error it returns, and nothing it logs, holds the shared key or the envelope.
type HTTPClient struct {
	base          string
	key           string
	http          *http.Client
	headerTimeout time.Duration
}

var _ Client = (*HTTPClient)(nil)

// New returns a client for the assistant at baseURL. transport may be nil.
func New(baseURL, sharedKey string, transport http.RoundTripper) (*HTTPClient, error) {
	u, err := url.Parse(baseURL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, errors.New("assistantproxy: the assistant URL must be an absolute http or https URL")
	}
	if sharedKey == "" {
		return nil, errors.New("assistantproxy: the shared key is empty")
	}
	if transport == nil {
		transport = http.DefaultTransport
	}
	return &HTTPClient{
		base: u.Scheme + "://" + u.Host + u.Path,
		key:  sharedKey,
		http: &http.Client{
			Transport:     transport,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
		headerTimeout: chatHeaderTimeout,
	}, nil
}

// do sends one request. The caller closes the response body.
func (c *HTTPClient) do(ctx context.Context, method, path string, query url.Values, body []byte) (*http.Response, error) {
	target := c.base + path
	if len(query) > 0 {
		target += "?" + query.Encode()
	}
	var rd io.Reader
	if body != nil {
		rd = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, target, rd)
	if err != nil {
		return nil, errors.New("assistantproxy: cannot build the request")
	}
	req.Header.Set("Authorization", "Bearer "+c.key)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.http.Do(req)
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil && !errors.Is(ctxErr, context.DeadlineExceeded) {
			return nil, ctxErr
		}
		return nil, fmt.Errorf("%w: the request failed", ErrUnavailable)
	}
	return resp, nil
}

// statusError maps a non-2xx status to an error carrying the status only.
func statusError(code int) error {
	switch {
	case code == http.StatusNotFound:
		return ErrNotFound
	case code >= 500:
		return fmt.Errorf("%w: status %d", ErrUnavailable, code)
	default:
		return fmt.Errorf("assistantproxy: unexpected status %d", code)
	}
}

// call runs a JSON call with the 10 s timeout and returns the 2xx body.
func (c *HTTPClient) call(ctx context.Context, method, path string, query url.Values, in any) ([]byte, error) {
	return c.callWithin(ctx, jsonCallTimeout, method, path, query, in)
}

// callWithin is call with the given timeout.
func (c *HTTPClient) callWithin(ctx context.Context, timeout time.Duration, method, path string, query url.Values, in any) ([]byte, error) {
	var body []byte
	if in != nil {
		var err error
		if body, err = json.Marshal(in); err != nil {
			return nil, errors.New("assistantproxy: cannot encode the request")
		}
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	resp, err := c.do(ctx, method, path, query, body)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return nil, statusError(resp.StatusCode)
	}
	out, err := io.ReadAll(io.LimitReader(resp.Body, maxJSONResponseBytes))
	if err != nil {
		return nil, fmt.Errorf("%w: the response was cut off", ErrUnavailable)
	}
	return out, nil
}

// Chat starts a turn. The context governs the stream's life; the response
// headers must arrive within 15 s.
func (c *HTTPClient) Chat(ctx context.Context, e Envelope) (io.ReadCloser, error) {
	body, err := json.Marshal(e)
	if err != nil {
		return nil, errors.New("assistantproxy: cannot encode the envelope")
	}
	ctx, cancel := context.WithCancel(ctx)
	timer := time.AfterFunc(c.headerTimeout, cancel)
	resp, err := c.do(ctx, http.MethodPost, "/v1/chat", nil, body)
	timedOut := !timer.Stop()
	if err != nil {
		cancel()
		if timedOut {
			return nil, fmt.Errorf("%w: no response headers in time", ErrUnavailable)
		}
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		code := resp.StatusCode
		_ = resp.Body.Close()
		cancel()
		return nil, statusError(code)
	}
	return &cancelOnClose{ReadCloser: resp.Body, cancel: cancel}, nil
}

type cancelOnClose struct {
	io.ReadCloser
	cancel context.CancelFunc
}

func (c *cancelOnClose) Close() error {
	err := c.ReadCloser.Close()
	c.cancel()
	return err
}

func userQuery(userID int64) url.Values {
	return url.Values{"user": {strconv.FormatInt(userID, 10)}}
}

// Conversations lists the person's conversations.
func (c *HTTPClient) Conversations(ctx context.Context, userID int64) (json.RawMessage, error) {
	return c.call(ctx, http.MethodGet, "/v1/conversations", userQuery(userID), nil)
}

// Conversation returns one conversation, or ErrNotFound.
func (c *HTTPClient) Conversation(ctx context.Context, userID int64, id string) (json.RawMessage, error) {
	return c.call(ctx, http.MethodGet, "/v1/conversations/"+url.PathEscape(id), userQuery(userID), nil)
}

// DeleteConversation deletes one conversation.
func (c *HTTPClient) DeleteConversation(ctx context.Context, userID int64, id string) error {
	_, err := c.call(ctx, http.MethodDelete, "/v1/conversations/"+url.PathEscape(id), userQuery(userID), nil)
	return err
}

// DeleteUserConversations deletes every conversation of the person.
func (c *HTTPClient) DeleteUserConversations(ctx context.Context, userID int64) error {
	_, err := c.call(ctx, http.MethodDelete, "/v1/users/"+strconv.FormatInt(userID, 10)+"/conversations", nil, nil)
	return err
}

// Test asks the provider for a one-line reply. The body is
// {"provider", "model", "provider_config"}.
func (c *HTTPClient) Test(ctx context.Context, provider, model string, config map[string]string) (TestResult, error) {
	in := struct {
		Provider       string            `json:"provider"`
		Model          string            `json:"model"`
		ProviderConfig map[string]string `json:"provider_config"`
	}{provider, model, config}
	out, err := c.call(ctx, http.MethodPost, "/v1/test", nil, in)
	if err != nil {
		return TestResult{}, err
	}
	var res TestResult
	if err := json.Unmarshal(out, &res); err != nil {
		return TestResult{}, fmt.Errorf("%w: unreadable answer", ErrUnavailable)
	}
	return res, nil
}

// Info returns the assistant's version and what its environment offers.
func (c *HTTPClient) Info(ctx context.Context) (Info, error) {
	out, err := c.call(ctx, http.MethodGet, "/v1/info", nil, nil)
	if err != nil {
		return Info{}, err
	}
	var info Info
	if err := json.Unmarshal(out, &info); err != nil {
		return Info{}, fmt.Errorf("%w: unreadable answer", ErrUnavailable)
	}
	return info, nil
}
