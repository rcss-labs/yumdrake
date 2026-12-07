//go:build integration

package api

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"

	"github.com/rcss-labs/yumdrake/internal/versions"
)

// A job without requires answers requires_notes as an empty list, never null,
// and no version carries a requires verdict.
func TestVersionsEndpointRequiresNotesEmptyWithoutRequires(t *testing.T) {
	h := newHarness(t)
	h.rebuild(func(d *Deps) {
		d.Versions = versions.New(versions.Config{
			Discovery: anyAccount{},
			NewClient: func(aws.Config) versions.ECR {
				return repoImages{"backend-api": {"1.4.1", "1.4.2"}, "orders": {"1.4.2"}}
			},
		})
	})
	h.pushInventory("c1")
	h.pushJob("j1")
	h.setInventorySource()
	created := h.registerJob()
	path := "/api/v1/jobs/" + itoa(int64(created["id"].(float64))) + "/versions?environment=prod-01"

	for call := 1; call <= 2; call++ {
		code, raw := h.doRaw("GET", path, h.adminToken, nil)
		if code != http.StatusOK {
			t.Fatalf("call %d: GET versions = %d: %s", call, code, raw)
		}
		var body map[string]json.RawMessage
		if err := json.Unmarshal(raw, &body); err != nil {
			t.Fatal(err)
		}
		if string(body["requires_notes"]) != "[]" {
			t.Errorf("call %d: requires_notes = %s, want []", call, body["requires_notes"])
		}
		if strings.Contains(string(raw), `"requires"`) {
			t.Errorf("call %d: a version carries a requires verdict without requires entries: %s", call, raw)
		}
	}
}
