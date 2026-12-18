package snyk

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	maxBody        = 8 << 20 // largest answer read, in bytes
	maxDetail      = 300     // longest APIError.Detail, in characters
	maxPages       = 50
	pageSize       = 100
	imageIDChunk   = 10
	tokenMask      = "[token]"
	defaultTimeout = 30 * time.Second
	minTokenLen    = 8
	maxTokenLen    = 512
	tokenHintMin   = 12
)

var orgIDPattern = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)

// secret holds the token behind a pointer, so that printing a Client by
// reflection shows an address and not the token.
type secret struct{ value string }

func (*secret) String() string   { return tokenMask }
func (*secret) GoString() string { return tokenMask }

// Client calls the Snyk API with one token. It is safe for concurrent use.
// The token never leaves it: not in an error, not in a log line, not in the
// output of fmt or slog, and never to a host other than the base.
type Client struct {
	base    *url.URL // scheme and host only
	baseStr string
	org     string
	token   *secret
	hc      *http.Client
}

var _ API = (*Client)(nil)

// New returns a client for the Snyk region (us, eu, au), organization orgID,
// using token. A nil hc gets a client with a 30 second timeout. The client
// never follows a redirect, whatever hc says.
func New(region, orgID, token string, hc *http.Client) (*Client, error) {
	base, err := BaseURL(region)
	if err != nil {
		return nil, err
	}
	return NewWithBase(base, orgID, token, hc)
}

// NewWithBase is New with an explicit base address, for tests and the fake:
// https, or http for a loopback host only; no user name, path, query or
// fragment. Messages never echo the address.
func NewWithBase(baseURL, orgID, token string, hc *http.Client) (*Client, error) {
	base, err := parseBase(baseURL)
	if err != nil {
		return nil, err
	}
	if problem := OrgIDProblem(orgID); problem != "" {
		return nil, errors.New("snyk: " + problem)
	}
	if orgID == "" {
		return nil, errors.New("snyk: organization ID is required")
	}
	if problem := TokenProblem(token); problem != "" {
		return nil, errors.New("snyk: " + problem)
	}
	var own http.Client
	if hc == nil {
		own.Timeout = defaultTimeout
	} else {
		own = *hc // a copy: the caller's client keeps its own redirect policy
	}
	own.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &Client{base: base, baseStr: base.String(), org: orgID, token: &secret{value: token}, hc: &own}, nil
}

func parseBase(raw string) (*url.URL, error) {
	if strings.Contains(raw, "#") {
		return nil, errors.New("snyk: base address must not have a fragment")
	}
	u, err := url.Parse(raw)
	if err != nil {
		return nil, errors.New("snyk: base address is not valid")
	}
	if u.Host == "" || u.Hostname() == "" {
		return nil, errors.New("snyk: base address must be absolute and name a host")
	}
	if u.User != nil {
		return nil, errors.New("snyk: base address must not contain a user name or password")
	}
	if u.RawQuery != "" || u.ForceQuery {
		return nil, errors.New("snyk: base address must not have a query")
	}
	if strings.Trim(u.Path, "/") != "" {
		return nil, errors.New("snyk: base address must not have a path")
	}
	switch u.Scheme {
	case "https":
	case "http":
		if !isLoopbackHost(u.Hostname()) {
			return nil, errors.New("snyk: base address must use https (http is allowed only for localhost)")
		}
	default:
		return nil, errors.New("snyk: base address must use https")
	}
	return &url.URL{Scheme: u.Scheme, Host: u.Host}, nil
}

func isLoopbackHost(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// OrgIDProblem says why id is not an organization ID (a UUID, any case), or
// "" when it is acceptable or empty.
func OrgIDProblem(id string) string {
	if id == "" {
		return ""
	}
	if !orgIDPattern.MatchString(id) {
		return "organization ID must be a UUID like 0a1b2c3d-0a1b-0a1b-0a1b-0a1b2c3d4e5f"
	}
	return ""
}

// TokenProblem says why New refuses token, or "" when it is acceptable. The
// text never repeats the token.
func TokenProblem(token string) string {
	if len(token) < minTokenLen || len(token) > maxTokenLen {
		return fmt.Sprintf("API token must be %d to %d characters", minTokenLen, maxTokenLen)
	}
	for i := 0; i < len(token); i++ {
		if token[i] <= ' ' || token[i] > '~' {
			return "API token has a character that is not allowed (printable ASCII without spaces only)"
		}
	}
	return ""
}

// TokenHint is the last four characters of token, to show which token is set,
// or "" when the token is too short for that to be safe.
func TokenHint(token string) string {
	if len(token) < tokenHintMin {
		return ""
	}
	return token[len(token)-4:]
}

// String, GoString, Format and LogValue show the base and the organization only.
func (c Client) String() string   { return "snyk.Client(" + c.baseStr + ", org " + c.org + ")" }
func (c Client) GoString() string { return c.String() }

// Format implements fmt.Formatter for every verb.
func (c Client) Format(f fmt.State, _ rune) { _, _ = io.WriteString(f, c.String()) }

// LogValue implements slog.LogValuer.
func (c Client) LogValue() slog.Value {
	return slog.GroupValue(slog.String("base", c.baseStr), slog.String("org", c.org))
}

func seg(s string) string { return url.PathEscape(s) }

func (c *Client) orgPath() string { return "/rest/orgs/" + seg(c.org) }

func (c *Client) restQuery(extra url.Values) url.Values {
	q := url.Values{"version": {RESTVersion}, "limit": {strconv.Itoa(pageSize)}}
	for k, v := range extra {
		q[k] = v
	}
	return q
}

// Org reads the connection's organization.
func (c *Client) Org(ctx context.Context) (Org, error) {
	var doc struct {
		Data struct {
			ID         string `json:"id"`
			Attributes struct {
				Name string `json:"name"`
				Slug string `json:"slug"`
			} `json:"attributes"`
		} `json:"data"`
	}
	q := url.Values{"version": {RESTVersion}}
	raw, err := c.send(ctx, http.MethodGet, c.orgPath(), q, nil)
	if err != nil {
		return Org{}, err
	}
	if err := c.decode(http.MethodGet, c.orgPath(), raw, &doc); err != nil {
		return Org{}, err
	}
	return Org{ID: doc.Data.ID, Name: doc.Data.Attributes.Name, Slug: doc.Data.Attributes.Slug}, nil
}

// ContainerImages looks the IDs up ten at a time.
func (c *Client) ContainerImages(ctx context.Context, imageIDs []string) ([]ContainerImage, error) {
	var out []ContainerImage
	for start := 0; start < len(imageIDs); start += imageIDChunk {
		end := min(start+imageIDChunk, len(imageIDs))
		q := c.restQuery(url.Values{"image_ids": {strings.Join(imageIDs[start:end], ",")}})
		err := c.restList(ctx, c.orgPath()+"/container_images", q, func(item json.RawMessage) error {
			var d struct {
				ID         string `json:"id"`
				Attributes struct {
					Names    []string `json:"names"`
					Platform string   `json:"platform"`
				} `json:"attributes"`
			}
			if err := json.Unmarshal(item, &d); err != nil {
				return err
			}
			out = append(out, ContainerImage{ID: d.ID, Names: d.Attributes.Names, Platform: d.Attributes.Platform})
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	return out, nil
}

func (c *Client) ImageTargetRefs(ctx context.Context, imageID string) ([]ImageTargetRef, error) {
	var out []ImageTargetRef
	path := c.orgPath() + "/container_images/" + seg(imageID) + "/relationships/image_target_refs"
	err := c.restList(ctx, path, c.restQuery(nil), func(item json.RawMessage) error {
		var d struct {
			Attributes struct {
				TargetID        string `json:"target_id"`
				TargetReference string `json:"target_reference"`
				Platform        string `json:"platform"`
			} `json:"attributes"`
		}
		if err := json.Unmarshal(item, &d); err != nil {
			return err
		}
		out = append(out, ImageTargetRef{TargetID: d.Attributes.TargetID, TargetReference: d.Attributes.TargetReference, Platform: d.Attributes.Platform})
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

func (c *Client) Projects(ctx context.Context, targetID, targetReference string) ([]Project, error) {
	extra := url.Values{}
	if targetID != "" {
		extra.Set("target_id", targetID)
	}
	if targetReference != "" {
		extra.Set("target_reference", targetReference)
	}
	var out []Project
	err := c.restList(ctx, c.orgPath()+"/projects", c.restQuery(extra), func(item json.RawMessage) error {
		var d struct {
			ID         string `json:"id"`
			Attributes struct {
				Name            string `json:"name"`
				Type            string `json:"type"`
				Origin          string `json:"origin"`
				TargetReference string `json:"target_reference"`
				Status          string `json:"status"`
			} `json:"attributes"`
		}
		if err := json.Unmarshal(item, &d); err != nil {
			return err
		}
		a := d.Attributes
		out = append(out, Project{ID: d.ID, Name: a.Name, Type: a.Type, Origin: a.Origin, TargetReference: a.TargetReference, Status: a.Status})
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

type snapshotWire struct {
	ID            string    `json:"id"`
	Created       time.Time `json:"created"`
	ImageID       string    `json:"imageId"`
	ImageTag      string    `json:"imageTag"`
	ImagePlatform string    `json:"imagePlatform"`
}

// Snapshots posts the image filter and keeps only snapshots of exactly
// imageID, newest first.
func (c *Client) Snapshots(ctx context.Context, projectID, imageID string) ([]Snapshot, error) {
	path := "/v1/org/" + seg(c.org) + "/project/" + seg(projectID) + "/history"
	body := map[string]any{"filters": map[string]string{"imageId": imageID}}
	var out []Snapshot
	seen := 0
	for page := 1; ; page++ {
		if page > maxPages {
			return nil, fmt.Errorf("snyk: POST %s: more than %d pages", path, maxPages)
		}
		q := url.Values{"perPage": {strconv.Itoa(pageSize)}, "page": {strconv.Itoa(page)}}
		raw, err := c.send(ctx, http.MethodPost, path, q, body)
		if err != nil {
			return nil, err
		}
		var doc struct {
			Snapshots []snapshotWire `json:"snapshots"`
			Total     int            `json:"total"`
		}
		if err := c.decode(http.MethodPost, path, raw, &doc); err != nil {
			return nil, err
		}
		for _, s := range doc.Snapshots {
			if s.ImageID != imageID {
				continue
			}
			out = append(out, Snapshot(s))
		}
		seen += len(doc.Snapshots)
		if len(doc.Snapshots) < pageSize || (doc.Total > 0 && seen >= doc.Total) {
			break
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Created.After(out[j].Created) })
	return out, nil
}

func (c *Client) SnapshotIssues(ctx context.Context, projectID, snapshotID string) ([]Issue, error) {
	path := "/v1/org/" + seg(c.org) + "/project/" + seg(projectID) + "/history/" + seg(snapshotID) + "/aggregated-issues"
	body := map[string]bool{"includeDescription": false, "includeIntroducedThrough": false}
	raw, err := c.send(ctx, http.MethodPost, path, nil, body)
	if err != nil {
		return nil, err
	}
	var doc struct {
		Issues []struct {
			ID          string   `json:"id"`
			IssueType   string   `json:"issueType"`
			PkgName     string   `json:"pkgName"`
			PkgVersions []string `json:"pkgVersions"`
			IsIgnored   bool     `json:"isIgnored"`
			IsPatched   bool     `json:"isPatched"`
			IssueData   struct {
				ID          string `json:"id"`
				Title       string `json:"title"`
				Severity    string `json:"severity"`
				URL         string `json:"url"`
				Identifiers struct {
					CVE []string `json:"CVE"`
				} `json:"identifiers"`
			} `json:"issueData"`
			FixInfo struct {
				FixedIn []string `json:"fixedIn"`
			} `json:"fixInfo"`
		} `json:"issues"`
	}
	if err := c.decode(http.MethodPost, path, raw, &doc); err != nil {
		return nil, err
	}
	out := make([]Issue, 0, len(doc.Issues))
	for _, i := range doc.Issues {
		id := i.ID
		if id == "" {
			id = i.IssueData.ID
		}
		out = append(out, Issue{
			ID: id, IssueType: i.IssueType, PkgName: i.PkgName, PkgVersions: i.PkgVersions,
			Title: i.IssueData.Title, Severity: strings.ToLower(i.IssueData.Severity), URL: i.IssueData.URL,
			CVEs: i.IssueData.Identifiers.CVE, Ignored: i.IsIgnored, Patched: i.IsPatched,
			FixedIn: i.FixInfo.FixedIn,
		})
	}
	return out, nil
}

// restList reads a JSON:API list and every page behind links.next, calling
// handle for each item of data.
func (c *Client) restList(ctx context.Context, path string, q url.Values, handle func(json.RawMessage) error) error {
	curPath, curQuery := path, q
	for page := 1; ; page++ {
		if page > maxPages {
			return fmt.Errorf("snyk: GET %s: more than %d pages", path, maxPages)
		}
		raw, err := c.send(ctx, http.MethodGet, curPath, curQuery, nil)
		if err != nil {
			return err
		}
		var doc struct {
			Data  []json.RawMessage `json:"data"`
			Links struct {
				Next json.RawMessage `json:"next"`
			} `json:"links"`
		}
		if err := c.decode(http.MethodGet, curPath, raw, &doc); err != nil {
			return err
		}
		for _, item := range doc.Data {
			if err := handle(item); err != nil {
				return fmt.Errorf("snyk: GET %s: the answer could not be decoded: %s", curPath, c.redact(err.Error()))
			}
		}
		next := nextLink(doc.Links.Next)
		if next == "" {
			return nil
		}
		nextURL, err := c.sameHost(next)
		if err != nil {
			return fmt.Errorf("snyk: GET %s: %w", curPath, err)
		}
		curPath, curQuery = nextURL.EscapedPath(), nextURL.Query()
	}
}

// nextLink reads links.next, a string or an object with an href.
func nextLink(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	var o struct {
		Href string `json:"href"`
	}
	if json.Unmarshal(raw, &o) == nil {
		return o.Href
	}
	return ""
}

// sameHost resolves a next link against the base and refuses one that leaves
// the base's scheme and host or the /rest/ tree: the token goes with it.
func (c *Client) sameHost(next string) (*url.URL, error) {
	u, err := url.Parse(next)
	if err != nil {
		return nil, errors.New("the next page link is not valid; not followed")
	}
	u = c.base.ResolveReference(u)
	if u.User != nil || u.Scheme != c.base.Scheme || !strings.EqualFold(u.Host, c.base.Host) || !strings.HasPrefix(u.EscapedPath(), "/rest/") {
		return nil, errors.New("the next page link points elsewhere; not followed")
	}
	return u, nil
}

// send makes one request; path is below the base with its segments escaped,
// and is what an APIError reports. A non-nil body is sent as JSON.
func (c *Client) send(ctx context.Context, method, path string, query url.Values, body any) ([]byte, error) {
	target := c.baseStr + path
	if len(query) > 0 {
		target += "?" + query.Encode()
	}
	var rd io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return nil, fmt.Errorf("snyk: %s %s: encode request: %w", method, path, err)
		}
		rd = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, target, rd)
	if err != nil {
		return nil, fmt.Errorf("snyk: %s %s: %s", method, path, c.redact(err.Error()))
	}
	req.Header.Set("Authorization", "token "+c.token.value)
	if strings.HasPrefix(path, "/rest/") {
		req.Header.Set("Accept", "application/vnd.api+json")
	} else {
		req.Header.Set("Accept", "application/json")
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.hc.Do(req)
	if err != nil {
		return nil, c.transportError(method, path, err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxBody+1))
	if err != nil {
		return nil, c.transportError(method, path, err)
	}
	if len(raw) > maxBody {
		return nil, fmt.Errorf("snyk: %s %s: answer is larger than %d bytes", method, path, maxBody)
	}
	if resp.StatusCode >= 300 {
		detail := "redirect not followed"
		if resp.StatusCode >= 400 {
			detail = c.detailOf(raw)
		}
		return nil, &APIError{Method: method, Path: path, Status: resp.StatusCode, Detail: detail}
	}
	return raw, nil
}

func (c *Client) decode(method, path string, raw []byte, out any) error {
	if err := json.Unmarshal(raw, out); err != nil {
		return fmt.Errorf("snyk: %s %s: the answer could not be decoded: %s", method, path, c.redact(err.Error()))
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
	return fmt.Errorf("snyk: %s %s: %w", method, path, wrapped)
}

// redactedError carries redacted text and, for a context error, the sentinel.
type redactedError struct {
	msg   string
	cause error
}

func (e *redactedError) Error() string { return e.msg }
func (e *redactedError) Unwrap() error { return e.cause }

func (c *Client) redact(s string) string {
	return strings.ReplaceAll(s, c.token.value, tokenMask)
}

// detailOf reads the first error of a REST body (errors[0].detail) or the
// message/error of a v1 body; any other body is used as text. Control
// characters become spaces, the token is masked, and the text is cut to 300
// characters.
func (c *Client) detailOf(raw []byte) string {
	text := strings.TrimSpace(string(raw))
	var env struct {
		Errors []struct {
			Detail string `json:"detail"`
		} `json:"errors"`
		Message string `json:"message"`
		Error   string `json:"error"`
	}
	if json.Unmarshal(raw, &env) == nil {
		switch {
		case len(env.Errors) > 0 && env.Errors[0].Detail != "":
			text = env.Errors[0].Detail
		case env.Message != "":
			text = env.Message
		case env.Error != "":
			text = env.Error
		}
	}
	text = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, text)
	text = c.redact(text) // before cutting, so a cut cannot leave half a token
	if utf8.RuneCountInString(text) > maxDetail {
		text = string([]rune(text)[:maxDetail])
	}
	return text
}
