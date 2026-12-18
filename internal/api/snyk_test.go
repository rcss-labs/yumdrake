package api

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/rcss-labs/yumdrake/internal/snyk"
)

func TestSnykProbeFailureCodes(t *testing.T) {
	t.Parallel()
	const token = "snyk-secret-token-0123"
	apiError := func(status int) error {
		return fmt.Errorf("probe: %w", &snyk.APIError{Method: "GET", Path: "/rest/orgs/x", Status: status, Detail: "echo " + token})
	}
	for name, tc := range map[string]struct {
		err  error
		code string
	}{
		"401":       {apiError(401), "unauthorized"},
		"403":       {apiError(403), "forbidden"},
		"404":       {apiError(404), "not_found"},
		"500":       {apiError(500), "error"},
		"transport": {errors.New("dial tcp: refused " + token), "unreachable"},
		"timeout":   {context.DeadlineExceeded, "unreachable"},
	} {
		got := snykProbeFailure(tc.err)
		if got.OK || got.ErrorCode != tc.code || got.Message == "" || got.OrgName != "" {
			t.Errorf("%s: = %+v; want error_code %q with a message", name, got, tc.code)
		}
		if strings.Contains(got.Message, token) {
			t.Errorf("%s: the message holds the token", name)
		}
	}
}

func TestSnykRegionIsAcceptedInAnyCase(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]string{"us": "us", "EU": "eu", " Au ": "au"} {
		if got, ok := snykRegion(in); !ok || got != want {
			t.Errorf("snykRegion(%q) = %q, %v; want %q", in, got, ok, want)
		}
	}
	for _, in := range []string{"", "mars", "global"} {
		if _, ok := snykRegion(in); ok {
			t.Errorf("snykRegion(%q) was accepted", in)
		}
	}
}
