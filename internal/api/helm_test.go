package api

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/rcss-labs/yumdrake/internal/store"
)

func TestCheckHelmSettings(t *testing.T) {
	image := "ghcr.io/example/helm@sha256:" + strings.Repeat("a", 64)
	valid := func() store.HelmSettings {
		s := store.DefaultHelmSettings()
		s.Image, s.HelmVersion, s.DiffVersion = image, "3.16.2", "3.9.11"
		s.Clusters = []store.HelmCluster{{RunLocation: "prod-eu", Cluster: "prod-1"}, {RunLocation: "prod-eu", Cluster: "Prod_2"}}
		return s
	}
	manyClusters := func(n int) []store.HelmCluster {
		out := make([]store.HelmCluster, n)
		for i := range out {
			out[i] = store.HelmCluster{RunLocation: "loc", Cluster: "c" + strings.Repeat("x", i%50) + string(rune('a'+i%26)) + strings.Repeat("y", i/50)}
		}
		return out
	}
	const digestMessage = "image must be pinned by digest: repository@sha256:<64 hex characters>"
	for name, tc := range map[string]struct {
		change func(*store.HelmSettings)
		want   string
	}{
		"valid":                    {func(*store.HelmSettings) {}, ""},
		"defaults are valid":       {func(s *store.HelmSettings) { *s = store.DefaultHelmSettings() }, ""},
		"image without digest":     {func(s *store.HelmSettings) { s.Image = "ghcr.io/example/helm:3.16" }, digestMessage},
		"image with short digest":  {func(s *store.HelmSettings) { s.Image = "ghcr.io/example/helm@sha256:abc" }, digestMessage},
		"helm version missing":     {func(s *store.HelmSettings) { s.HelmVersion = "" }, "helm_version is required when image is set: an exact version such as 3.16.2"},
		"helm version with v":      {func(s *store.HelmSettings) { s.HelmVersion = "v3.16.2" }, "helm_version must be an exact version such as 3.16.2"},
		"helm version a range":     {func(s *store.HelmSettings) { s.HelmVersion = "3.16" }, "helm_version must be an exact version such as 3.16.2"},
		"diff version missing":     {func(s *store.HelmSettings) { s.DiffVersion = "" }, "diff_version is required when image is set: an exact version such as 3.9.11"},
		"diff version with suffix": {func(s *store.HelmSettings) { s.DiffVersion = "3.9.11-rc1" }, "diff_version must be an exact version such as 3.9.11"},
		"kubectl version exact":    {func(s *store.HelmSettings) { s.KubectlVersion = "1.31.2" }, ""},
		"kubectl version empty":    {func(s *store.HelmSettings) { s.KubectlVersion = "" }, ""},
		"kubectl version with v":   {func(s *store.HelmSettings) { s.KubectlVersion = "v1.31.2" }, "kubectl_version must be an exact version such as 1.31.2"},
		"kubectl version a range":  {func(s *store.HelmSettings) { s.KubectlVersion = "1.31" }, "kubectl_version must be an exact version such as 1.31.2"},
		"too many clusters":        {func(s *store.HelmSettings) { s.Clusters = manyClusters(101) }, "clusters may list at most 100 entries"},
		"run location upper case":  {func(s *store.HelmSettings) { s.Clusters = []store.HelmCluster{{RunLocation: "Prod", Cluster: "c"}} }, `clusters: "Prod" is not a run location name`},
		"cluster with a space":     {func(s *store.HelmSettings) { s.Clusters = []store.HelmCluster{{RunLocation: "prod", Cluster: "a b"}} }, `clusters: "a b" is not an EKS cluster name`},
		"cluster starting with -":  {func(s *store.HelmSettings) { s.Clusters = []store.HelmCluster{{RunLocation: "prod", Cluster: "-a"}} }, `clusters: "-a" is not an EKS cluster name`},
		"cluster listed twice": {func(s *store.HelmSettings) {
			s.Clusters = []store.HelmCluster{{RunLocation: "prod", Cluster: "a"}, {RunLocation: "prod", Cluster: "a"}}
		}, `clusters lists "a" for run location "prod" twice`},
		"diff timeout too short":    {func(s *store.HelmSettings) { s.DiffTimeoutSeconds = 59 }, "diff_timeout_seconds must be between 60 and 21600"},
		"diff timeout too long":     {func(s *store.HelmSettings) { s.DiffTimeoutSeconds = 21601 }, "diff_timeout_seconds must be between 60 and 21600"},
		"approval timeout too long": {func(s *store.HelmSettings) { s.ApprovalTimeoutSeconds = 604801 }, "approval_timeout_seconds must be between 300 and 604800"},
		"approval timeout short":    {func(s *store.HelmSettings) { s.ApprovalTimeoutSeconds = 299 }, "approval_timeout_seconds must be between 300 and 604800"},
		"helm timeout short":        {func(s *store.HelmSettings) { s.HelmTimeoutSeconds = 29 }, "helm_timeout_seconds must be between 30 and 21600"},
		"helm timeout long":         {func(s *store.HelmSettings) { s.HelmTimeoutSeconds = 21601 }, "helm_timeout_seconds must be between 30 and 21600"},
	} {
		s := valid()
		tc.change(&s)
		if got := checkHelmSettings(s); got != tc.want {
			t.Errorf("%s: problem = %q, want %q", name, got, tc.want)
		}
	}
}

func TestHelmRepositoryURLProblem(t *testing.T) {
	const message = "url must be https://host[/path] or oci://host[/path], without user info, query, fragment, tag or digest"
	for url, valid := range map[string]bool{
		"https://charts.example.com":                true,
		"https://charts.example.com/stable/":        true,
		"https://charts.example.com:8443/x":         true,
		"oci://registry.example.com":                true,
		"oci://registry.example.com/team/charts":    true,
		"oci://registry.example.com:5000/team":      true,
		"oci://123.dkr.ecr.eu-west-1.amazonaws.com": true,
		"":                                           false,
		"http://charts.example.com":                  false,
		"ftp://charts.example.com":                   false,
		"charts.example.com":                         false,
		"https://":                                   false,
		"https://exa_mple.com":                       false,
		"https://charts.example.com/a+b":             false,
		"https://user:pw@charts.example.com":         false,
		"https://user@charts.example.com":            false,
		"https://charts.example.com?x=1":             false,
		"https://charts.example.com/?":               false,
		"https://charts.example.com/#frag":           false,
		"https://charts.example.com/a b":             false,
		"oci://":                                     false,
		"oci://user:pw@registry.example.com/x":       false,
		"oci://registry.example.com/charts:1.0":      false,
		"oci://registry.example.com/charts@sha256:a": false,
		"oci://registry.example.com/charts/":         false,
		"oci://registry.example.com//charts":         false,
		"oci://registry.example.com/charts?x=1":      false,
		"oci://registry.example.com/charts#x":        false,
		"OCI://registry.example.com":                 false,
		"https://" + strings.Repeat("a", 510):        false,
	} {
		got := helmRepositoryURLProblem(url)
		if valid && got != "" {
			t.Errorf("%q refused: %s", url, got)
		}
		if !valid && got != message {
			t.Errorf("%q problem = %q, want %q", url, got, message)
		}
	}
}

func TestHelmRepositoryURLProblemNeverEchoesTheAddress(t *testing.T) {
	for _, raw := range []string{"https://admin:hunter2@charts.example.com", "oci://admin:hunter2@r.example.com/x"} {
		if got := helmRepositoryURLProblem(raw); strings.Contains(got, "hunter2") || strings.Contains(got, "admin") {
			t.Errorf("problem for %q repeats the address: %q", raw, got)
		}
	}
}

func TestHelmRepositoryNameProblem(t *testing.T) {
	for name, valid := range map[string]bool{
		"private": true, "a": true, "team-1": true, strings.Repeat("a", 63): true,
		"": false, "-a": false, "A": false, "a_b": false, "a b": false, strings.Repeat("a", 64): false,
	} {
		if got := helmRepositoryNameProblem(name); (got == "") != valid {
			t.Errorf("name %q: problem = %q, valid = %v", name, got, valid)
		}
	}
}

func TestHelmRepositoryCredentialProblems(t *testing.T) {
	const secret = "s3cret-value"
	for password, valid := range map[string]bool{
		secret: true, strings.Repeat("p", 4096): true,
		"": false, strings.Repeat("p", 4097): false, "a\nb": false, "a\x00b": false, "a\rb": false,
	} {
		got := helmRepositoryPasswordProblem(password)
		if (got == "") != valid {
			t.Errorf("password of %d bytes: problem = %q, valid = %v", len(password), got, valid)
		}
		if strings.Contains(got, "a\nb") || (got != "" && strings.Contains(got, secret)) {
			t.Errorf("problem repeats the password: %q", got)
		}
	}
	for username, valid := range map[string]bool{
		"": true, "robot$ci": true, strings.Repeat("u", 256): true, strings.Repeat("u", 257): false, "a\nb": false,
	} {
		if got := helmRepositoryUsernameProblem(username); (got == "") != valid {
			t.Errorf("username %q: problem = %q, valid = %v", username, got, valid)
		}
	}
}

func TestHelmPasswordHint(t *testing.T) {
	for password, want := range map[string]string{"abcdefgh1234": "1234", "12345678": "5678", "1234567": "", "abc": "", "éééé": "", "abcdéèçà": "éèçà"} {
		if got := helmPasswordHint(password); got != want {
			t.Errorf("hint(%q) = %q, want %q", password, got, want)
		}
	}
}

func TestHelmOf(t *testing.T) {
	const result = `{"helm":{"phase":"planned","summary":{"add":1,"change":0,"remove":2}}}`
	const resumed = `{"helm":{"phase":"awaiting_approval"}}`
	for name, tc := range map[string]struct{ result, resume, want string }{
		"result wins":            {result, resumed, `{"phase":"planned","summary":{"add":1,"change":0,"remove":2}}`},
		"checkpoint while runs":  {"", resumed, `{"phase":"awaiting_approval"}`},
		"fallback to checkpoint": {`{"other":1}`, resumed, `{"phase":"awaiting_approval"}`},
		"other keys never leak":  {`{"terragrunt":{"a":1},"values":"x","outputs":{"a":"b"}}`, `{"manifest":"x"}`, ""},
		"null block":             {`{"helm":null}`, "", ""},
		"garbage":                {"not json", "[1,", ""},
		"nothing":                {"", "", ""},
	} {
		got := helmOf([]byte(tc.result), []byte(tc.resume))
		if tc.want == "" {
			if got != nil {
				t.Errorf("%s: helmOf = %s, want nil", name, got)
			}
			continue
		}
		if string(got) != tc.want || !json.Valid(got) {
			t.Errorf("%s: helmOf = %s, want %s", name, got, tc.want)
		}
	}
}
