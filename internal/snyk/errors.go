package snyk

import (
	"errors"
	"fmt"
)

// APIError is an answer of Snyk with a status of 400 or more (a 3xx is one
// too: the client never follows a redirect). Detail is the first error's
// "detail" (REST) or "message" (v1), plain text cut to 300 characters; it
// never holds the token.
type APIError struct {
	Method string // GET or POST
	Path   string // e.g. /rest/orgs/{org_id}/projects, with ids filled in, no query
	Status int
	Detail string
}

func (e *APIError) Error() string {
	if e.Detail == "" {
		return fmt.Sprintf("snyk: %s %s: HTTP %d", e.Method, e.Path, e.Status)
	}
	return fmt.Sprintf("snyk: %s %s: HTTP %d: %s", e.Method, e.Path, e.Status, e.Detail)
}

// StatusOf returns the HTTP status of an *APIError in err's chain, or 0.
func StatusOf(err error) int {
	var apiErr *APIError
	if errors.As(err, &apiErr) {
		return apiErr.Status
	}
	return 0
}
