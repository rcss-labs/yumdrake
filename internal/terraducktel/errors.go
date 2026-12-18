package terraducktel

import (
	"errors"
	"fmt"
)

// APIError is an answer of TerraDuckTel with a status of 400 or more. Detail is
// the "detail" text of the answer, cut to 300 characters; it never holds the key.
type APIError struct {
	Method string // GET, POST, ...
	Path   string // the path below /api/v1, e.g. /runs/{id}/approve, with ids filled in
	Status int
	Detail string
}

func (e *APIError) Error() string {
	if e.Detail == "" {
		return fmt.Sprintf("terraducktel: %s %s: HTTP %d", e.Method, e.Path, e.Status)
	}
	return fmt.Sprintf("terraducktel: %s %s: HTTP %d: %s", e.Method, e.Path, e.Status, e.Detail)
}

// StatusOf returns the HTTP status of an *APIError in err's chain, or 0.
func StatusOf(err error) int {
	var apiErr *APIError
	if errors.As(err, &apiErr) {
		return apiErr.Status
	}
	return 0
}
