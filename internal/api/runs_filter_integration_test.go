//go:build integration

package api

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
)

func TestRunListQueryParameters(t *testing.T) {
	f := newRunFixture(t)
	a := f.newRun(f.jobID, devEnvironment, "s1")
	b := f.newRun(f.jobID, prodEnvironment, "s1", "s2")
	c := f.newRun(f.jobID, prodEnvironment, "s2")
	f.exec(`UPDATE runs SET created_at = now() - interval '10 days' WHERE id = $1`, a)
	f.exec(`UPDATE runs SET created_at = now() - interval '2 days' WHERE id = $1`, b)
	f.exec(`UPDATE runs SET created_at = now() - interval '1 hour' WHERE id = $1`, c)

	ids := func(query string) []int64 {
		t.Helper()
		code, got := f.get(f.adminToken, "/api/v1/runs"+query)
		if code != http.StatusOK {
			t.Fatalf("GET /runs%s = %d %v", query, code, got)
		}
		out := []int64{}
		for _, r := range got["runs"].([]any) {
			out = append(out, int64(r.(map[string]any)["id"].(float64)))
		}
		return out
	}
	if got := ids("?label=prod&service=s2&since=1d"); fmt.Sprint(got) != fmt.Sprint([]int64{c}) {
		t.Errorf("combined filters = %v, want [%d]", got, c)
	}
	if got := ids("?label=prod"); fmt.Sprint(got) != fmt.Sprint([]int64{c, b}) {
		t.Errorf("label = %v, want [%d %d]", got, c, b)
	}
	for _, bad := range []string{"?since=bogus", "?label=Bad%20Label!", "?service=" + strings.Repeat("x", 201)} {
		if code, _ := f.get(f.adminToken, "/api/v1/runs"+bad); code != http.StatusBadRequest {
			t.Errorf("GET /runs%s = %d, want 400", bad, code)
		}
	}
	_, got := f.get(f.adminToken, "/api/v1/runs")
	if list, _ := got["runs"].([]any); len(list) != 3 {
		t.Errorf("no parameters: runs = %d, want 3", len(list))
	}
}
