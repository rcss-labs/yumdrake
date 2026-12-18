package snyk

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"
)

const (
	testToken = "SECRET-TOKEN-VALUE-1234"
	testOrg   = "0a1b2c3d-4e5f-6789-abcd-ef0123456789"
)

type seen struct {
	method, path, rawQuery, auth, accept, body string
}

type recorder struct {
	mu   sync.Mutex
	reqs []seen
}

func (r *recorder) all() []seen {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]seen(nil), r.reqs...)
}

// serve starts a plain-HTTP loopback server; handle answers each request. The
// returned client talks to it.
func serve(t *testing.T, handle func(w http.ResponseWriter, r *http.Request, n int)) (*Client, *recorder) {
	t.Helper()
	rec := &recorder{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var buf bytes.Buffer
		_, _ = buf.ReadFrom(r.Body)
		rec.mu.Lock()
		rec.reqs = append(rec.reqs, seen{r.Method, r.URL.EscapedPath(), r.URL.RawQuery, r.Header.Get("Authorization"), r.Header.Get("Accept"), buf.String()})
		n := len(rec.reqs)
		rec.mu.Unlock()
		handle(w, r, n)
	}))
	t.Cleanup(srv.Close)
	c, err := NewWithBase(srv.URL, testOrg, testToken, srv.Client())
	if err != nil {
		t.Fatal(err)
	}
	return c, rec
}

func reply(status int, body string) func(http.ResponseWriter, *http.Request, int) {
	return func(w http.ResponseWriter, _ *http.Request, _ int) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}
}

func TestNewRejectsBadInputs(t *testing.T) {
	good := "https://api.snyk.io"
	cases := []struct{ name, base, org, token string }{
		{"http remote", "http://api.snyk.io", testOrg, testToken},
		{"ftp", "ftp://api.snyk.io", testOrg, testToken},
		{"userinfo", "https://u:p@api.snyk.io", testOrg, testToken},
		{"query", "https://api.snyk.io?x=1", testOrg, testToken},
		{"fragment", "https://api.snyk.io#x", testOrg, testToken},
		{"path", "https://api.snyk.io/rest", testOrg, testToken},
		{"no host", "https://", testOrg, testToken},
		{"org empty", good, "", testToken},
		{"org not uuid", good, "not-a-uuid", testToken},
		{"token short", good, testOrg, "short"},
		{"token space", good, testOrg, "has a space in it"},
		{"token newline", good, testOrg, "line1\nline2-token"},
		{"token non ascii", good, testOrg, "tokenwith-é-char"},
		{"token long", good, testOrg, strings.Repeat("a", 513)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := NewWithBase(tc.base, tc.org, tc.token, nil)
			if err == nil {
				t.Fatal("no error")
			}
			if tc.token != "" && strings.Contains(err.Error(), tc.token) {
				t.Errorf("error echoes token: %v", err)
			}
			if strings.Contains(err.Error(), "u:p") {
				t.Errorf("error echoes userinfo: %v", err)
			}
		})
	}
	if _, err := New("mars", testOrg, testToken, nil); err == nil {
		t.Error("unknown region accepted")
	}
	for _, region := range Regions {
		if _, err := New(region, strings.ToUpper(testOrg), testToken, nil); err != nil {
			t.Errorf("region %s: %v", region, err)
		}
	}
	for _, base := range []string{"http://127.0.0.1:9", "http://localhost:9", "http://[::1]:9", "https://x.example.com/"} {
		if _, err := NewWithBase(base, testOrg, testToken, nil); err != nil {
			t.Errorf("%s: %v", base, err)
		}
	}
	if OrgIDProblem("") != "" || OrgIDProblem(testOrg) != "" || OrgIDProblem(strings.ToUpper(testOrg)) != "" {
		t.Error("OrgIDProblem: valid ids refused")
	}
	if OrgIDProblem("abc") == "" {
		t.Error("OrgIDProblem accepted abc")
	}
	if got := TokenHint("abcdefgh1234"); got != "1234" {
		t.Errorf("TokenHint = %q", got)
	}
	if got := TokenHint("abcdefgh123"); got != "" {
		t.Errorf("short TokenHint = %q", got)
	}
}

func TestNeverFollowsRedirect(t *testing.T) {
	var hits int
	var mu sync.Mutex
	other := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		mu.Lock()
		hits++
		mu.Unlock()
	}))
	defer other.Close()
	c, _ := serve(t, func(w http.ResponseWriter, r *http.Request, _ int) {
		http.Redirect(w, r, other.URL+"/steal", http.StatusFound)
	})
	_, err := c.Org(context.Background())
	if StatusOf(err) != http.StatusFound {
		t.Fatalf("err = %v, want an APIError with status 302", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if hits != 0 {
		t.Errorf("the redirect target got %d requests", hits)
	}
}

func TestNewKeepsCallersClientPolicy(t *testing.T) {
	called := false
	hc := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { called = true; return nil }}
	if _, err := NewWithBase("https://api.snyk.io", testOrg, testToken, hc); err != nil {
		t.Fatal(err)
	}
	_ = hc.CheckRedirect(nil, nil)
	if !called {
		t.Error("caller's client was changed")
	}
}

func TestErrorsNeverHoldToken(t *testing.T) {
	long := strings.Repeat("x", 290) + testToken + strings.Repeat("y", 100)
	cases := []struct{ name, body string }{
		{"rest", `{"errors":[{"detail":"bad token ` + testToken + ` here\nnext\u0007line"}]}`},
		{"v1 message", `{"message":"nope ` + testToken + `"}`},
		{"v1 error", `{"error":"nope ` + testToken + `"}`},
		{"plain", "boom " + testToken},
		{"long", `{"errors":[{"detail":"` + long + `"}]}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c, _ := serve(t, reply(401, tc.body))
			_, err := c.Org(context.Background())
			var apiErr *APIError
			if !errors.As(err, &apiErr) {
				t.Fatalf("err = %v", err)
			}
			if strings.Contains(err.Error(), testToken) || strings.Contains(apiErr.Detail, testToken) {
				t.Errorf("token in %q", err.Error())
			}
			if strings.ContainsAny(apiErr.Detail, "\n\a") {
				t.Errorf("control characters in %q", apiErr.Detail)
			}
			if n := len([]rune(apiErr.Detail)); n > 300 {
				t.Errorf("detail has %d characters", n)
			}
			if tc.name == "rest" && !strings.Contains(apiErr.Detail, "[token]") {
				t.Errorf("token not replaced by [token]: %q", apiErr.Detail)
			}
			if apiErr.Status != 401 || apiErr.Method != "GET" {
				t.Errorf("got %+v", apiErr)
			}
		})
	}

	c, _ := serve(t, reply(200, `{}`))
	var logBuf bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logBuf, nil))
	logger.Info("client", "c", c, "cv", *c)
	logger.Info("group", slog.Any("client", c))
	outputs := []string{
		fmt.Sprintf("%v", c), fmt.Sprintf("%+v", c), fmt.Sprintf("%#v", c), fmt.Sprintf("%s", c),
		fmt.Sprintf("%v", *c), fmt.Sprintf("%+v", *c), fmt.Sprintf("%#v", *c), logBuf.String(),
		fmt.Sprintf("%+v", c.token), fmt.Sprintf("%#v", c.token),
	}
	for _, out := range outputs {
		if strings.Contains(out, testToken) {
			t.Errorf("token in %q", out)
		}
	}
	if !strings.Contains(outputs[0], testOrg) || !strings.Contains(outputs[0], "http") {
		t.Errorf("Client shows no base and org: %q", outputs[0])
	}

	// A transport failure never names the token either.
	dead := httptest.NewServer(http.NotFoundHandler())
	url := dead.URL
	dead.Close()
	cc, err := NewWithBase(url, testOrg, testToken, nil)
	if err != nil {
		t.Fatal(err)
	}
	_, err = cc.Org(context.Background())
	if err == nil || strings.Contains(err.Error(), testToken) {
		t.Errorf("transport error = %v", err)
	}
}

func TestOrg(t *testing.T) {
	c, rec := serve(t, reply(200, `{"data":{"id":"`+testOrg+`","type":"org","attributes":{"name":"Acme","slug":"acme"}}}`))
	org, err := c.Org(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if org != (Org{ID: testOrg, Name: "Acme", Slug: "acme"}) {
		t.Errorf("org = %+v", org)
	}
	g := rec.all()[0]
	if g.method != "GET" || g.path != "/rest/orgs/"+testOrg || g.rawQuery != "version="+RESTVersion {
		t.Errorf("got %s %s?%s", g.method, g.path, g.rawQuery)
	}
	if g.auth != "token "+testToken {
		t.Errorf("Authorization = %q", g.auth)
	}
	if g.accept != "application/vnd.api+json" {
		t.Errorf("Accept = %q", g.accept)
	}
}

func TestRESTPaginationFollowsNext(t *testing.T) {
	for _, form := range []string{"string", "href", "absolute"} {
		t.Run(form, func(t *testing.T) {
			var base string
			c, rec := serve(t, func(w http.ResponseWriter, r *http.Request, n int) {
				w.Header().Set("Content-Type", "application/vnd.api+json")
				switch n {
				case 1:
					next := "/rest/orgs/" + testOrg + "/container_images?version=" + RESTVersion + "&starting_after=p2&limit=100"
					switch form {
					case "string":
						next = `"` + next + `"`
					case "href":
						next = `{"href":"` + next + `"}`
					case "absolute":
						next = `"` + base + next + `"`
					}
					_, _ = io.WriteString(w, `{"data":[{"id":"sha256:a","attributes":{"names":["n1"],"platform":"linux/amd64"}}],"links":{"next":`+next+`}}`)
				default:
					_, _ = io.WriteString(w, `{"data":[{"id":"sha256:b","attributes":{}}],"links":{"next":null}}`)
				}
			})
			base = c.baseStr
			got, err := c.ContainerImages(context.Background(), []string{"sha256:a", "sha256:b"})
			if err != nil {
				t.Fatal(err)
			}
			if len(got) != 2 || got[0].ID != "sha256:a" || got[1].ID != "sha256:b" || got[0].Names[0] != "n1" || got[0].Platform != "linux/amd64" {
				t.Errorf("got %+v", got)
			}
			reqs := rec.all()
			if len(reqs) != 2 || !strings.Contains(reqs[1].rawQuery, "starting_after=p2") {
				t.Fatalf("requests = %+v", reqs)
			}
			for _, r := range reqs {
				if r.auth != "token "+testToken {
					t.Errorf("Authorization = %q", r.auth)
				}
			}
		})
	}
}

func TestRESTPaginationRefusesForeignNext(t *testing.T) {
	var foreignHits int
	var mu sync.Mutex
	foreign := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		mu.Lock()
		foreignHits++
		mu.Unlock()
	}))
	defer foreign.Close()
	nexts := map[string]string{
		"other host":     foreign.URL + "/rest/orgs/x/projects",
		"scheme-less":    "//" + strings.TrimPrefix(foreign.URL, "http://") + "/rest/orgs/x/projects",
		"other path":     "/v1/org/x/projects",
		"userinfo":       "http://u:p@127.0.0.1:1/rest/x",
		"path traversal": "/other/rest/x",
	}
	for name, next := range nexts {
		t.Run(name, func(t *testing.T) {
			c, rec := serve(t, reply(200, `{"data":[],"links":{"next":"`+next+`"}}`))
			_, err := c.Projects(context.Background(), "t1", "")
			if err == nil {
				t.Fatal("foreign next link followed")
			}
			if strings.Contains(err.Error(), foreign.URL) || strings.Contains(err.Error(), testToken) {
				t.Errorf("error echoes: %v", err)
			}
			if len(rec.all()) != 1 {
				t.Errorf("requests = %d", len(rec.all()))
			}
		})
	}
	mu.Lock()
	defer mu.Unlock()
	if foreignHits != 0 {
		t.Errorf("foreign host got %d requests", foreignHits)
	}
}

func TestRESTPaginationStopsAtMaxPages(t *testing.T) {
	c, rec := serve(t, func(w http.ResponseWriter, _ *http.Request, _ int) {
		_, _ = io.WriteString(w, `{"data":[],"links":{"next":"/rest/orgs/`+testOrg+`/projects?starting_after=x"}}`)
	})
	if _, err := c.Projects(context.Background(), "t1", ""); err == nil {
		t.Fatal("endless pagination accepted")
	}
	if n := len(rec.all()); n != 50 {
		t.Errorf("requests = %d, want 50", n)
	}
}

func TestContainerImagesChunks(t *testing.T) {
	c, rec := serve(t, reply(200, `{"data":[]}`))
	ids := make([]string, 25)
	for i := range ids {
		ids[i] = fmt.Sprintf("sha256:%02d", i)
	}
	if _, err := c.ContainerImages(context.Background(), ids); err != nil {
		t.Fatal(err)
	}
	reqs := rec.all()
	if len(reqs) != 3 {
		t.Fatalf("requests = %d, want 3", len(reqs))
	}
	wantCounts := []int{10, 10, 5}
	for i, r := range reqs {
		if r.path != "/rest/orgs/"+testOrg+"/container_images" {
			t.Errorf("path = %q", r.path)
		}
		q := mustQuery(t, r.rawQuery)
		if got := len(strings.Split(q.Get("image_ids"), ",")); got != wantCounts[i] {
			t.Errorf("request %d has %d ids, want %d", i, got, wantCounts[i])
		}
		if q.Get("version") != RESTVersion || q.Get("limit") != "100" {
			t.Errorf("query = %q", r.rawQuery)
		}
	}
	rec2 := 0
	c2, rec2s := serve(t, reply(200, `{"data":[]}`))
	if got, err := c2.ContainerImages(context.Background(), nil); err != nil || got != nil {
		t.Errorf("no ids: %v %v", got, err)
	}
	if rec2 = len(rec2s.all()); rec2 != 0 {
		t.Errorf("no ids sent %d requests", rec2)
	}
}

func TestImageTargetRefsPath(t *testing.T) {
	c, rec := serve(t, reply(200, `{"data":[{"id":"1","attributes":{"target_id":"t1","target_reference":"1.2.3","platform":"linux/arm64"}}]}`))
	got, err := c.ImageTargetRefs(context.Background(), "sha256:abc")
	if err != nil {
		t.Fatal(err)
	}
	want := ImageTargetRef{TargetID: "t1", TargetReference: "1.2.3", Platform: "linux/arm64"}
	if len(got) != 1 || got[0] != want {
		t.Errorf("got %+v", got)
	}
	if p := rec.all()[0].path; p != "/rest/orgs/"+testOrg+"/container_images/sha256:abc/relationships/image_target_refs" {
		t.Errorf("path = %q", p)
	}
}

func TestProjectsFilters(t *testing.T) {
	body := `{"data":[{"id":"p1","attributes":{"name":"n","type":"deb","origin":"ecr","target_reference":"1.0","status":"active"}}]}`
	c, rec := serve(t, reply(200, body))
	got, err := c.Projects(context.Background(), "t 1", "1.0")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0] != (Project{ID: "p1", Name: "n", Type: "deb", Origin: "ecr", TargetReference: "1.0", Status: "active"}) {
		t.Errorf("got %+v", got)
	}
	q := mustQuery(t, rec.all()[0].rawQuery)
	if q.Get("target_id") != "t 1" || q.Get("target_reference") != "1.0" || q.Get("version") != RESTVersion || q.Get("limit") != "100" {
		t.Errorf("query = %v", q)
	}
	if _, err := c.Projects(context.Background(), "t1", ""); err != nil {
		t.Fatal(err)
	}
	q = mustQuery(t, rec.all()[1].rawQuery)
	if _, ok := q["target_reference"]; ok {
		t.Errorf("empty target_reference sent: %v", q)
	}
	if q.Get("target_id") != "t1" {
		t.Errorf("query = %v", q)
	}
}

func TestSnapshotsFilterAndOrder(t *testing.T) {
	snap := func(id, image, created string) string {
		return fmt.Sprintf(`{"id":%q,"imageId":%q,"imageTag":"1.0","imagePlatform":"linux/amd64","created":%q}`, id, image, created)
	}
	// Page 1 is full (100) so a second page is read; the odd one out is of another image.
	var page1 []string
	for i := 0; i < 99; i++ {
		page1 = append(page1, snap(fmt.Sprintf("s%02d", i), "sha256:want", fmt.Sprintf("2026-01-%02dT10:00:00.000Z", i%28+1)))
	}
	page1 = append(page1, snap("other", "sha256:other", "2026-12-31T00:00:00.000Z"))
	c, rec := serve(t, func(w http.ResponseWriter, r *http.Request, n int) {
		if n == 1 {
			_, _ = io.WriteString(w, `{"snapshots":[`+strings.Join(page1, ",")+`],"total":101}`)
			return
		}
		_, _ = io.WriteString(w, `{"snapshots":[`+snap("newest", "sha256:want", "2026-06-01T10:00:00.000Z")+`],"total":101}`)
	})
	got, err := c.Snapshots(context.Background(), "proj/1", "sha256:want")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 100 {
		t.Fatalf("got %d snapshots, want 100 (the other image's is dropped)", len(got))
	}
	if got[0].ID != "newest" || got[0].ImageID != "sha256:want" || got[0].ImageTag != "1.0" || got[0].ImagePlatform != "linux/amd64" {
		t.Errorf("first = %+v", got[0])
	}
	for i := 1; i < len(got); i++ {
		if got[i].Created.After(got[i-1].Created) {
			t.Fatalf("not newest first at %d", i)
		}
		if got[i].ID == "other" {
			t.Fatal("snapshot of another image kept")
		}
	}
	if !got[0].Created.Equal(time.Date(2026, 6, 1, 10, 0, 0, 0, time.UTC)) {
		t.Errorf("created = %v", got[0].Created)
	}
	reqs := rec.all()
	if len(reqs) != 2 {
		t.Fatalf("requests = %d", len(reqs))
	}
	for i, r := range reqs {
		if r.method != "POST" || r.path != "/v1/org/"+testOrg+"/project/proj%2F1/history" {
			t.Errorf("got %s %s", r.method, r.path)
		}
		q := mustQuery(t, r.rawQuery)
		if q.Get("perPage") != "100" || q.Get("page") != fmt.Sprint(i+1) {
			t.Errorf("query = %q", r.rawQuery)
		}
		if r.body != `{"filters":{"imageId":"sha256:want"}}` {
			t.Errorf("body = %q", r.body)
		}
		if r.auth != "token "+testToken || r.accept != "application/json" {
			t.Errorf("headers = %q %q", r.auth, r.accept)
		}
	}
}

func TestSnapshotsStopsAtTotal(t *testing.T) {
	var items []string
	for i := 0; i < 100; i++ {
		items = append(items, fmt.Sprintf(`{"id":"s%d","imageId":"sha256:w","created":"2026-01-01T00:00:00Z"}`, i))
	}
	c, rec := serve(t, reply(200, `{"snapshots":[`+strings.Join(items, ",")+`],"total":100}`))
	if _, err := c.Snapshots(context.Background(), "p", "sha256:w"); err != nil {
		t.Fatal(err)
	}
	if n := len(rec.all()); n != 1 {
		t.Errorf("requests = %d, want 1 (total reached)", n)
	}
}

func TestSnapshotIssuesMapping(t *testing.T) {
	body := `{"issues":[
	 {"id":"SNYK-DEBIAN12-OPENSSL-1","issueType":"vuln","pkgName":"openssl","pkgVersions":["3.0.1","3.0.2"],"isIgnored":true,"isPatched":false,
	  "issueData":{"id":"SNYK-DEBIAN12-OPENSSL-1","title":"Overflow","severity":"HIGH","url":"https://snyk.io/vuln/x","identifiers":{"CVE":["CVE-2024-1","CVE-2024-2"]}},
	  "fixInfo":{"fixedIn":["3.0.9"]}},
	 {"id":"","issueType":"license","pkgName":"gpl","pkgVersions":[],"isIgnored":false,"isPatched":true,
	  "issueData":{"id":"snyk:lic:1","title":"GPL","severity":"Medium","url":"u"}}
	]}`
	c, rec := serve(t, reply(200, body))
	got, err := c.SnapshotIssues(context.Background(), "p/1", "s 1")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("got %+v", got)
	}
	a := got[0]
	if a.ID != "SNYK-DEBIAN12-OPENSSL-1" || a.IssueType != "vuln" || a.PkgName != "openssl" || len(a.PkgVersions) != 2 || a.PkgVersions[0] != "3.0.1" ||
		a.Title != "Overflow" || a.Severity != "high" || a.URL != "https://snyk.io/vuln/x" || len(a.CVEs) != 2 || a.CVEs[1] != "CVE-2024-2" ||
		!a.Ignored || a.Patched || len(a.FixedIn) != 1 || a.FixedIn[0] != "3.0.9" {
		t.Errorf("issue 0 = %+v", a)
	}
	b := got[1]
	if b.ID != "snyk:lic:1" || b.IssueType != "license" || b.Severity != "medium" || b.Ignored || !b.Patched || len(b.CVEs) != 0 || len(b.FixedIn) != 0 {
		t.Errorf("issue 1 = %+v", b)
	}
	r := rec.all()[0]
	if r.method != "POST" || r.path != "/v1/org/"+testOrg+"/project/p%2F1/history/s%201/aggregated-issues" || r.rawQuery != "" {
		t.Errorf("got %s %s?%s", r.method, r.path, r.rawQuery)
	}
	if r.body != `{"includeDescription":false,"includeIntroducedThrough":false}` {
		t.Errorf("body = %q", r.body)
	}
}

func TestStatusOf(t *testing.T) {
	c, _ := serve(t, reply(404, `{"errors":[{"detail":"nope"}]}`))
	_, err := c.ImageTargetRefs(context.Background(), "sha256:x")
	if StatusOf(err) != 404 {
		t.Errorf("StatusOf = %d (%v)", StatusOf(err), err)
	}
	if StatusOf(errors.New("x")) != 0 {
		t.Error("StatusOf of a plain error is not 0")
	}
}

func TestOversizedAnswerRefused(t *testing.T) {
	c, _ := serve(t, func(w http.ResponseWriter, _ *http.Request, _ int) {
		_, _ = w.Write(bytes.Repeat([]byte(" "), 8<<20+10))
	})
	if _, err := c.Org(context.Background()); err == nil {
		t.Fatal("oversized answer accepted")
	}
}

func TestContextCancelStaysDetectable(t *testing.T) {
	c, _ := serve(t, reply(200, `{}`))
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := c.Org(ctx)
	if !errors.Is(err, context.Canceled) {
		t.Errorf("err = %v", err)
	}
}

func mustQuery(t *testing.T, raw string) url.Values {
	t.Helper()
	q, err := url.ParseQuery(raw)
	if err != nil {
		t.Fatal(err)
	}
	return q
}
