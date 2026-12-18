package terraducktel

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	apiPrefix      = "/api/v1"
	maxBody        = 8 << 20 // largest answer read, in bytes
	maxDetail      = 300     // longest APIError.Detail, in characters
	keyPrefix      = "tdt_"
	keyMask        = "[key]"
	defaultTimeout = 30 * time.Second
)

// activeStatuses are the run statuses of a run that has not ended and is not a
// plan run waiting at "planned" forever.
const activeStatuses = "pending,running,planning,awaiting_approval,applying"

// secret holds the API key behind a pointer, so that printing a Client by
// reflection (an unexported field of a struct being formatted) shows an
// address and not the key.
type secret struct{ value string }

func (*secret) String() string   { return keyMask }
func (*secret) GoString() string { return keyMask }

// Client calls the TerraDuckTel API with one API key. It is safe for
// concurrent use. The key never leaves it: not in an error, not in a log line,
// not in the output of fmt or slog.
type Client struct {
	base string // no trailing slash, no /api/v1
	key  *secret
	hc   *http.Client
}

var _ API = (*Client)(nil)

// New returns a client for the installation at baseURL (see ValidateURL) using
// key ("tdt_…"). A nil hc gets a client with a 30 second timeout. The client
// never follows a redirect, whatever hc says: a redirect would carry the
// Authorization header to another place.
func New(baseURL, key string, hc *http.Client) (*Client, error) {
	base, err := normalizeURL(baseURL)
	if err != nil {
		return nil, err
	}
	if err := validateKey(key); err != nil {
		return nil, err
	}
	var own http.Client
	if hc == nil {
		own.Timeout = defaultTimeout
	} else {
		own = *hc // a copy: the caller's client keeps its own redirect policy
	}
	own.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &Client{base: base, key: &secret{value: key}, hc: &own}, nil
}

// KeyProblem says why New refuses key, or "" when it is acceptable. The text
// never repeats the key.
func KeyProblem(key string) string {
	if !strings.HasPrefix(key, keyPrefix) || len(key) == len(keyPrefix) {
		return `API key must start with "` + keyPrefix + `"`
	}
	for _, r := range key {
		if r <= ' ' || r == 0x7f || r > '~' {
			return "API key has a character that is not allowed"
		}
	}
	return ""
}

func validateKey(key string) error {
	if problem := KeyProblem(key); problem != "" {
		return errors.New("terraducktel: " + problem)
	}
	return nil
}

// KeyHint is the last four characters of key, to show which key is set, or ""
// when the key is too short for that to be safe.
func KeyHint(key string) string {
	if len(key) < 8 {
		return ""
	}
	return key[len(key)-4:]
}

// String, GoString, Format and LogValue show the base URL only.
func (c Client) String() string   { return "terraducktel.Client(" + c.base + ")" }
func (c Client) GoString() string { return c.String() }

// Format implements fmt.Formatter for every verb.
func (c Client) Format(f fmt.State, _ rune) { _, _ = io.WriteString(f, c.String()) }

// LogValue implements slog.LogValuer.
func (c Client) LogValue() slog.Value { return slog.StringValue(c.base) }

// RunURL is the address of the run in TerraDuckTel's web interface.
func (c *Client) RunURL(runID string) string { return c.base + "/runs/" + url.PathEscape(runID) }

func (c *Client) ServerInfo(ctx context.Context) (ServerInfo, error) {
	var out ServerInfo
	err := c.do(ctx, http.MethodGet, "/server-info", nil, nil, &out)
	return out, err
}

func (c *Client) Workspaces(ctx context.Context, tags map[string]string) ([]Workspace, error) {
	keys := make([]string, 0, len(tags))
	for k := range tags {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	q := url.Values{}
	for _, k := range keys {
		if v := tags[k]; v == "" {
			q.Add("tag", k)
		} else {
			q.Add("tag", k+"="+v)
		}
	}
	// Encode keeps the order of repeated values, so the sorted tags stay sorted.
	var out []Workspace
	err := c.do(ctx, http.MethodGet, "/workspaces", q, nil, &out)
	return out, err
}

func (c *Client) Workspace(ctx context.Context, id string) (Workspace, error) {
	var out Workspace
	err := c.do(ctx, http.MethodGet, "/workspaces/"+seg(id), nil, nil, &out)
	return out, err
}

func (c *Client) StateLock(ctx context.Context, workspaceID string) (StateLock, error) {
	var out StateLock
	err := c.do(ctx, http.MethodGet, "/workspaces/"+seg(workspaceID)+"/state-lock", nil, nil, &out)
	return out, err
}

func (c *Client) ActiveRuns(ctx context.Context, workspaceID string) ([]Run, error) {
	q := url.Values{"workspace_id": {workspaceID}, "status": {activeStatuses}}
	var out []Run
	err := c.do(ctx, http.MethodGet, "/runs", q, nil, &out)
	return out, err
}

func (c *Client) CreateRun(ctx context.Context, workspaceID string, req RunRequest) (Run, error) {
	var out Run
	err := c.do(ctx, http.MethodPost, "/workspaces/"+seg(workspaceID)+"/runs", nil, req, &out)
	return out, err
}

func (c *Client) Run(ctx context.Context, id string) (Run, error) {
	var out Run
	err := c.do(ctx, http.MethodGet, "/runs/"+seg(id), nil, nil, &out)
	return out, err
}

func (c *Client) Steps(ctx context.Context, runID string, since int) ([]RunStep, error) {
	q := url.Values{"since": {strconv.Itoa(since)}, "include_output": {"false"}}
	var out []RunStep
	err := c.do(ctx, http.MethodGet, "/runs/"+seg(runID)+"/steps", q, nil, &out)
	return out, err
}

func (c *Client) Graph(ctx context.Context, runID string) (Graph, error) {
	var out Graph
	err := c.do(ctx, http.MethodGet, "/runs/"+seg(runID)+"/graph", nil, nil, &out)
	return out, err
}

type commentBody struct {
	Comment string `json:"comment,omitempty"`
}

func (c *Client) Approve(ctx context.Context, runID, comment string) error {
	return c.do(ctx, http.MethodPost, "/runs/"+seg(runID)+"/approve", nil, commentBody{comment}, nil)
}

func (c *Client) Reject(ctx context.Context, runID, comment string) error {
	return c.do(ctx, http.MethodPost, "/runs/"+seg(runID)+"/reject", nil, commentBody{comment}, nil)
}

func (c *Client) Cancel(ctx context.Context, runID string) error {
	return c.do(ctx, http.MethodPost, "/runs/"+seg(runID)+"/cancel", nil, nil, nil)
}

func (c *Client) Drift(ctx context.Context, workspaceID string) (DriftReport, error) {
	var out DriftReport
	err := c.do(ctx, http.MethodGet, "/drift/"+seg(workspaceID), nil, nil, &out)
	return out, err
}

func seg(s string) string { return url.PathEscape(s) }

// do sends one request. path is below /api/v1 with its segments escaped; it is
// also what an APIError reports. A non-nil in is sent as JSON; a non-nil out
// receives the JSON answer.
func (c *Client) do(ctx context.Context, method, path string, query url.Values, in, out any) error {
	target := c.base + apiPrefix + path
	if len(query) > 0 {
		target += "?" + query.Encode()
	}
	var body io.Reader
	if in != nil {
		raw, err := json.Marshal(in)
		if err != nil {
			return fmt.Errorf("terraducktel: %s %s: encode request: %w", method, path, err)
		}
		body = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, target, body)
	if err != nil {
		return fmt.Errorf("terraducktel: %s %s: %s", method, path, c.redact(err.Error()))
	}
	req.Header.Set("Authorization", "Bearer "+c.key.value)
	req.Header.Set("Accept", "application/json")
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}

	resp, err := c.hc.Do(req)
	if err != nil {
		return c.transportError(method, path, err)
	}
	defer func() { _ = resp.Body.Close() }()

	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxBody+1))
	if err != nil {
		return c.transportError(method, path, err)
	}
	if len(raw) > maxBody {
		return fmt.Errorf("terraducktel: %s %s: answer is larger than %d bytes", method, path, maxBody)
	}
	if resp.StatusCode >= 300 {
		detail := "redirect not followed"
		if resp.StatusCode >= 400 {
			detail = c.detailOf(raw)
		}
		return &APIError{Method: method, Path: path, Status: resp.StatusCode, Detail: detail}
	}
	if out == nil {
		return nil
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return fmt.Errorf("terraducktel: %s %s: the answer could not be decoded: %s", method, path, c.redact(err.Error()))
	}
	return nil
}

// transportError reports a failure to get an answer. The url.Error wrapper is
// dropped, its text is redacted, and a context error stays detectable.
func (c *Client) transportError(method, path string, err error) error {
	var ue *url.Error
	if errors.As(err, &ue) {
		err = ue.Err
	}
	wrapped := &redactedError{msg: c.redact(err.Error())}
	switch {
	case errors.Is(err, context.Canceled):
		wrapped.cause = context.Canceled
	case errors.Is(err, context.DeadlineExceeded):
		wrapped.cause = context.DeadlineExceeded
	}
	return fmt.Errorf("terraducktel: %s %s: %w", method, path, wrapped)
}

// redactedError carries redacted text and, for a context error, the sentinel.
type redactedError struct {
	msg   string
	cause error
}

func (e *redactedError) Error() string { return e.msg }
func (e *redactedError) Unwrap() error { return e.cause }

func (c *Client) redact(s string) string {
	return strings.ReplaceAll(s, c.key.value, keyMask)
}

// detailOf reads the "detail" of a FastAPI error body: a string as it is, any
// other JSON as its text. A body that is not that shape is used as text.
func (c *Client) detailOf(raw []byte) string {
	text := strings.TrimSpace(string(raw))
	var envelope struct {
		Detail json.RawMessage `json:"detail"`
	}
	if json.Unmarshal(raw, &envelope) == nil && len(envelope.Detail) > 0 {
		var s string
		if json.Unmarshal(envelope.Detail, &s) == nil {
			text = s
		} else {
			text = string(envelope.Detail)
		}
	}
	text = c.redact(text) // before cutting, so a cut cannot leave half a key
	if utf8.RuneCountInString(text) > maxDetail {
		text = string([]rune(text)[:maxDetail])
	}
	return text
}
