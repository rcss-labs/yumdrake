package github

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
)

// commitSHAPattern is a full commit id: 40 hex digits (SHA-1) or 64 (SHA-256).
var commitSHAPattern = regexp.MustCompile(`^([0-9a-f]{40}|[0-9a-f]{64})$`)

// ErrRefNotFound is returned (together with ErrNotFound) when the repository
// answered but has no branch or tag of that name.
var ErrRefNotFound = errors.New("github: no branch or tag of that name")

// maxBranchPages bounds ListBranches: 100 branches a page, so 5000 branches.
const maxBranchPages = 50

// ResolveRef returns the commit a branch or tag name points at. An unknown
// ref, and a repository the connection cannot see, are ErrNotFound.
func (c *Client) ResolveRef(ctx context.Context, repo, ref string) (string, error) {
	rp, err := repoPath(repo)
	if err != nil {
		return "", err
	}
	if ref == "" {
		return "", errors.New("github: ref must not be empty")
	}
	if err := validFilePath(ref); err != nil {
		return "", fmt.Errorf("github: ref %q is not allowed", ref)
	}
	auth, err := c.authorization(ctx)
	if err != nil {
		return "", err
	}
	path := rp + "/commits/" + escapeSegments(ref)
	body, status, err := c.sendAccepting(ctx, http.MethodGet, path, auth, "application/vnd.github.sha", "")
	if status == http.StatusUnprocessableEntity {
		// GitHub answers 422 "No commit found for SHA" for a ref that names nothing.
		return "", fmt.Errorf("github: GET %s: %w: %w", rp+"/commits", ErrRefNotFound, ErrNotFound)
	}
	if err != nil {
		return "", err
	}
	sha := string(body)
	if !commitSHAPattern.MatchString(sha) {
		return "", errors.New("github: commit response could not be decoded")
	}
	return sha, nil
}

// ListBranches returns the names of every branch of repo, in the order GitHub
// lists them. More than 5000 branches is an error, never a partial list.
func (c *Client) ListBranches(ctx context.Context, repo string) ([]string, error) {
	rp, err := repoPath(repo)
	if err != nil {
		return nil, err
	}
	names := []string{}
	for page := 1; page <= maxBranchPages; page++ {
		body, err := c.get(ctx, rp+"/branches?per_page=100&page="+strconv.Itoa(page), "")
		if err != nil {
			return nil, err
		}
		var batch []struct {
			Name string `json:"name"`
		}
		if err := json.Unmarshal(body, &batch); err != nil {
			return nil, errors.New("github: branches response could not be decoded")
		}
		for _, b := range batch {
			names = append(names, b.Name)
		}
		if len(batch) < 100 {
			return names, nil
		}
	}
	return nil, fmt.Errorf("github: %s has more than %d branches", repo, maxBranchPages*100)
}

// OpenArchive opens the gzipped tarball of the commit sha for streaming; the
// caller closes it. Only a full commit id is accepted, so the bytes cannot
// change between planning and running.
//
// GitHub answers the API request with a redirect to a pre-signed codeload URL;
// see openRedirected for how that hop is followed.
func (c *Client) OpenArchive(ctx context.Context, repo, sha string) (io.ReadCloser, error) {
	rp, err := repoPath(repo)
	if err != nil {
		return nil, err
	}
	if !commitSHAPattern.MatchString(sha) {
		return nil, fmt.Errorf("github: %q is not a full commit id", sha)
	}
	return c.openRedirected(ctx, rp+"/tarball/"+sha, "archive download")
}

// openRedirected sends one GET to the API and returns the body of the answer,
// following one redirect to a pre-signed address by hand. The Authorization
// header goes to the API only, and no error or log line names the signed
// address, which is a credential. The caller closes the body.
func (c *Client) openRedirected(ctx context.Context, path, downloadLabel string) (io.ReadCloser, error) {
	auth, err := c.authorization(ctx)
	if err != nil {
		return nil, err
	}
	// No overall timeout: a download can be large, and the context bounds the call.
	hc := *c.hc
	hc.Timeout = 0
	hc.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }

	label := "github: GET " + path
	resp, err := c.getStream(ctx, &hc, c.base+path, auth, label)
	if err != nil {
		return nil, err
	}
	switch resp.StatusCode {
	case http.StatusMovedPermanently, http.StatusFound, http.StatusSeeOther, http.StatusTemporaryRedirect, http.StatusPermanentRedirect:
		target, err := resp.Location()
		_ = resp.Body.Close()
		if err != nil || (target.Scheme != "http" && target.Scheme != "https") {
			return nil, errors.New(label + ": the redirect could not be followed")
		}
		download := label + " (" + downloadLabel + ")"
		resp, err = c.getStream(ctx, &hc, target.String(), "", download)
		if err != nil {
			// The transport's words name the signed host: say only that it failed.
			if ctx.Err() != nil {
				return nil, fmt.Errorf("%s: request failed: %w", download, ctx.Err())
			}
			return nil, errors.New(download + ": request failed")
		}
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		defer func() { _ = resp.Body.Close() }()
		return nil, c.statusError(label, resp)
	}
	return resp.Body, nil
}

// getStream sends one GET and returns the response unread. Errors carry the
// label only, never the URL (a signed URL is a credential).
func (c *Client) getStream(ctx context.Context, hc *http.Client, rawURL, auth, label string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, errors.New(label + ": invalid request")
	}
	req.Header.Set("User-Agent", "yumdrake")
	if auth != "" {
		req.Header.Set("Authorization", auth)
	}
	resp, err := hc.Do(req)
	if err != nil {
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err
		}
		return nil, fmt.Errorf("%s: request failed: %w", label, err)
	}
	return resp, nil
}

// statusError is the error for a response that is not a success.
func (c *Client) statusError(label string, resp *http.Response) error {
	switch {
	case resp.StatusCode == http.StatusNotFound:
		return fmt.Errorf("%s: %w", label, ErrNotFound)
	case isRateLimited(resp):
		return &RateLimitError{RetryAfter: c.retryAfter(resp)}
	}
	return fmt.Errorf("%s: unexpected status %d", label, resp.StatusCode)
}
