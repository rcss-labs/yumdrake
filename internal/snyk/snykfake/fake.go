// Package snykfake is a fake Snyk API for tests. It serves the endpoints
// Yumdrake reads (see package snyk), with the JSON Snyk answers, over plain
// HTTP on a loopback address (the client accepts that through NewWithBase).
package snykfake

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rcss-labs/yumdrake/internal/snyk"
)

const v1PageMax = 1000

type failRule struct {
	prefix   string
	status   int
	location string // set: answer with a redirect to it
}

// Server is a fake Snyk. Its URL is the base to give snyk.NewWithBase.
type Server struct {
	t     testing.TB
	token string
	srv   *httptest.Server

	mu         sync.Mutex
	orgID      string
	org        snyk.Org
	images     []snyk.ContainerImage
	targetRefs map[string][]snyk.ImageTargetRef // by image ID
	projects   map[string][]snyk.Project        // by target ID
	snapshots  map[string][]snyk.Snapshot       // by project ID
	issues     map[string][]snyk.Issue          // by project ID + "/" + snapshot ID
	pageSize   int
	rules      []failRule
	requests   []string
}

// New starts a fake Snyk that accepts "Authorization: token <token>" and
// serves the organization orgID. It closes when the test ends.
func New(t testing.TB, token, orgID string) *Server {
	t.Helper()
	s := &Server{
		t:          t,
		token:      token,
		orgID:      orgID,
		org:        snyk.Org{ID: orgID, Name: "Fake Org", Slug: "fake-org"},
		targetRefs: map[string][]snyk.ImageTargetRef{},
		projects:   map[string][]snyk.Project{},
		snapshots:  map[string][]snyk.Snapshot{},
		issues:     map[string][]snyk.Issue{},
	}
	s.srv = httptest.NewServer(s)
	t.Cleanup(s.srv.Close)
	return s
}

// URL is the base address of the fake.
func (s *Server) URL() string { return s.srv.URL }

// SetOrg sets the organization the org endpoint answers with.
func (s *Server) SetOrg(org snyk.Org) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.org = org
}

// SetPageSize makes the REST lists answer that many items at a time with a
// links.next. 0 (the default) answers everything at once.
func (s *Server) SetPageSize(n int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pageSize = n
}

func (s *Server) AddImage(img snyk.ContainerImage) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.images = append(s.images, img)
}

func (s *Server) AddTargetRef(imageID string, ref snyk.ImageTargetRef) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.targetRefs[imageID] = append(s.targetRefs[imageID], ref)
}

func (s *Server) AddProject(targetID string, p snyk.Project) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.projects[targetID] = append(s.projects[targetID], p)
}

func (s *Server) AddSnapshot(projectID string, snap snyk.Snapshot) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.snapshots[projectID] = append(s.snapshots[projectID], snap)
}

func (s *Server) SetIssues(projectID, snapshotID string, issues []snyk.Issue) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.issues[projectID+"/"+snapshotID] = issues
}

// FailNext answers the next request whose path starts with pathPrefix with
// status and an error body.
func (s *Server) FailNext(pathPrefix string, status int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.rules = append(s.rules, failRule{prefix: pathPrefix, status: status})
}

// RedirectNext answers the next request whose path starts with pathPrefix
// with a 302 to location.
func (s *Server) RedirectNext(pathPrefix, location string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.rules = append(s.rules, failRule{prefix: pathPrefix, status: http.StatusFound, location: location})
}

// Requests lists what the fake received, as "METHOD path" (no query), in order.
func (s *Server) Requests() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.requests...)
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	path := r.URL.Path
	s.requests = append(s.requests, r.Method+" "+path)
	rest := strings.HasPrefix(path, "/rest/")

	if r.Header.Get("Authorization") != "token "+s.token {
		s.errorBody(w, rest, http.StatusUnauthorized, "Not authorised")
		return
	}
	for i, rule := range s.rules {
		if !strings.HasPrefix(path, rule.prefix) {
			continue
		}
		s.rules = append(s.rules[:i:i], s.rules[i+1:]...)
		if rule.location != "" {
			http.Redirect(w, r, rule.location, rule.status)
			return
		}
		s.errorBody(w, rest, rule.status, "failure scripted by the test")
		return
	}

	segs := strings.Split(strings.Trim(path, "/"), "/")
	switch {
	case r.Method == http.MethodGet && len(segs) >= 3 && segs[0] == "rest" && segs[1] == "orgs":
		s.serveREST(w, r, segs[2:])
	case r.Method == http.MethodPost && len(segs) >= 5 && segs[0] == "v1" && segs[1] == "org" && segs[3] == "project":
		s.serveV1(w, r, segs)
	default:
		s.errorBody(w, rest, http.StatusNotFound, "no such endpoint")
	}
}

func (s *Server) errorBody(w http.ResponseWriter, rest bool, status int, detail string) {
	if rest {
		w.Header().Set("Content-Type", "application/vnd.api+json")
		w.WriteHeader(status)
		writeJSON(w, map[string]any{"jsonapi": map[string]string{"version": "1.0"},
			"errors": []map[string]string{{"status": strconv.Itoa(status), "detail": detail}}})
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	writeJSON(w, map[string]any{"code": status, "message": detail})
}

func writeJSON(w io.Writer, v any) { _ = json.NewEncoder(w).Encode(v) }

// serveREST routes below /rest/orgs/: parts[0] is the org ID.
func (s *Server) serveREST(w http.ResponseWriter, r *http.Request, parts []string) {
	if parts[0] != s.orgID {
		s.errorBody(w, true, http.StatusNotFound, "organization not found")
		return
	}
	w.Header().Set("Content-Type", "application/vnd.api+json")
	q := r.URL.Query()
	switch {
	case len(parts) == 1:
		writeJSON(w, map[string]any{"data": map[string]any{"id": s.org.ID, "type": "org",
			"attributes": map[string]string{"name": s.org.Name, "slug": s.org.Slug}}})
	case len(parts) == 2 && parts[1] == "container_images":
		want := map[string]bool{}
		for _, id := range strings.Split(q.Get("image_ids"), ",") {
			if id != "" {
				want[id] = true
			}
		}
		var items []any
		for _, img := range s.images {
			if len(want) > 0 && !want[img.ID] {
				continue
			}
			items = append(items, map[string]any{"id": img.ID, "type": "container_image",
				"attributes": map[string]any{"names": img.Names, "platform": img.Platform}})
		}
		s.page(w, r, items)
	case len(parts) == 5 && parts[1] == "container_images" && parts[3] == "relationships" && parts[4] == "image_target_refs":
		refs, ok := s.targetRefs[parts[2]]
		if !ok && !s.knowsImage(parts[2]) {
			s.errorBody(w, true, http.StatusNotFound, "image not found")
			return
		}
		var items []any
		for i, ref := range refs {
			items = append(items, map[string]any{"id": strconv.Itoa(i), "type": "image_target_ref",
				"attributes": map[string]string{"target_id": ref.TargetID, "target_reference": ref.TargetReference, "platform": ref.Platform}})
		}
		s.page(w, r, items)
	case len(parts) == 2 && parts[1] == "projects":
		var items []any
		for _, p := range s.projects[q.Get("target_id")] {
			if ref := q.Get("target_reference"); ref != "" && p.TargetReference != ref {
				continue
			}
			items = append(items, map[string]any{"id": p.ID, "type": "project", "attributes": map[string]string{
				"name": p.Name, "type": p.Type, "origin": p.Origin, "target_reference": p.TargetReference, "status": p.Status}})
		}
		s.page(w, r, items)
	default:
		s.errorBody(w, true, http.StatusNotFound, "no such endpoint")
	}
}

func (s *Server) knowsImage(id string) bool {
	for _, img := range s.images {
		if img.ID == id {
			return true
		}
	}
	return false
}

// page answers items, one page of them when a page size is set, with
// links.next as a path and query relative to the base.
func (s *Server) page(w http.ResponseWriter, r *http.Request, items []any) {
	start := 0
	if v := r.URL.Query().Get("starting_after"); v != "" {
		start, _ = strconv.Atoi(v)
	}
	start = min(max(start, 0), len(items))
	end := len(items)
	links := map[string]any{}
	if s.pageSize > 0 && start+s.pageSize < len(items) {
		end = start + s.pageSize
		next := r.URL.Query()
		next.Set("starting_after", strconv.Itoa(end))
		links["next"] = r.URL.Path + "?" + next.Encode()
	}
	data := items[start:end]
	if data == nil {
		data = []any{}
	}
	writeJSON(w, map[string]any{"jsonapi": map[string]string{"version": "1.0"}, "data": data, "links": links})
}

// serveV1 routes /v1/org/{org}/project/{project}/history[/{snapshot}/aggregated-issues].
func (s *Server) serveV1(w http.ResponseWriter, r *http.Request, segs []string) {
	if segs[2] != s.orgID {
		s.errorBody(w, false, http.StatusNotFound, "organization not found")
		return
	}
	project := segs[4]
	raw, _ := io.ReadAll(r.Body)
	w.Header().Set("Content-Type", "application/json")
	switch {
	case len(segs) == 6 && segs[5] == "history":
		var body struct {
			Filters struct {
				ImageID string `json:"imageId"`
			} `json:"filters"`
		}
		_ = json.Unmarshal(raw, &body)
		var matched []map[string]any
		for _, snap := range s.snapshots[project] {
			if body.Filters.ImageID != "" && snap.ImageID != body.Filters.ImageID {
				continue
			}
			matched = append(matched, map[string]any{"id": snap.ID, "created": snap.Created.UTC().Format(time.RFC3339Nano),
				"imageId": snap.ImageID, "imageTag": snap.ImageTag, "imagePlatform": snap.ImagePlatform})
		}
		perPage, page := queryInt(r.URL.Query(), "perPage", 100), queryInt(r.URL.Query(), "page", 1)
		perPage = min(max(perPage, 1), v1PageMax)
		start := min((max(page, 1)-1)*perPage, len(matched))
		end := min(start+perPage, len(matched))
		out := matched[start:end]
		if out == nil {
			out = []map[string]any{}
		}
		writeJSON(w, map[string]any{"total": len(matched), "snapshots": out})
	case len(segs) == 8 && segs[5] == "history" && segs[7] == "aggregated-issues":
		out := []map[string]any{}
		for _, is := range s.issues[project+"/"+segs[6]] {
			out = append(out, map[string]any{
				"id": is.ID, "issueType": is.IssueType, "pkgName": is.PkgName, "pkgVersions": nonNil(is.PkgVersions),
				"isIgnored": is.Ignored, "isPatched": is.Patched,
				"issueData": map[string]any{"id": is.ID, "title": is.Title, "severity": is.Severity, "url": is.URL,
					"identifiers": map[string]any{"CVE": nonNil(is.CVEs)}},
				"fixInfo": map[string]any{"fixedIn": nonNil(is.FixedIn)},
			})
		}
		writeJSON(w, map[string]any{"issues": out})
	default:
		s.errorBody(w, false, http.StatusNotFound, "no such endpoint")
	}
}

func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

func queryInt(q url.Values, key string, def int) int {
	if v, err := strconv.Atoi(q.Get(key)); err == nil {
		return v
	}
	return def
}
