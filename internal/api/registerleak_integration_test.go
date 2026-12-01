//go:build integration

package api

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

// Registering names any file of any repository the connection can read, so
// the answer for a file that is not a job file must not carry its content.
func TestRegisterDoesNotEchoTheContentOfAFileThatIsNotAJobFile(t *testing.T) {
	h := newHarness(t)
	h.pushInventory("c1")
	h.setInventorySource()
	h.pushJob("j1")

	for name, content := range map[string]string{
		"pem":         "-----BEGIN RSA PRIVATE KEY-----\nMIIEsecretsecret\n-----END RSA PRIVATE KEY-----\n",
		"dotenv":      "DB_PASSWORD=hunter2secret\nAPI_KEY=abc123secret\n",
		"other-yaml":  "database:\n  password: hunter2secret\n",
		"wrong-kind":  "apiVersion: yumdrake/v1\nkind: hunter2secret\n",
		"wrong-api":   "apiVersion: hunter2secret\nkind: Job\n",
		"just-a-list": "- hunter2secret\n",
	} {
		path := "jobs/" + name + ".yaml"
		h.src.put(jobsRepo, "j1", path, []byte(content))
		code, body := h.do("POST", "/api/v1/jobs", map[string]any{"repo": jobsRepo, "branch": "main", "path": path})
		if code != http.StatusUnprocessableEntity || errorCode(t, body) != "invalid" {
			t.Errorf("%s: register = %d %v, want 422 invalid", name, code, body)
			continue
		}
		text, _ := json.Marshal(body)
		if strings.Contains(string(text), "secret") || strings.Contains(string(text), "hunter2") || strings.Contains(string(text), "abc123") {
			t.Errorf("%s: the answer carries the file's content: %s", name, text)
		}
		if !strings.Contains(string(text), "not a Yumdrake job file") {
			t.Errorf("%s: the answer does not say the file is not a job file: %s", name, text)
		}
	}
}
