package github

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

const testSHA = "0123456789abcdef0123456789abcdef01234567"

func TestResolveRefAsksForTheCommitSHA(t *testing.T) {
	c := newTokenClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.EscapedPath() != "/repos/o/r/commits/release/1.2" {
			t.Errorf("path = %s", r.URL.EscapedPath())
		}
		if got := r.Header.Get("Accept"); got != "application/vnd.github.sha" {
			t.Errorf("Accept = %q", got)
		}
		_, _ = fmt.Fprint(w, testSHA)
	}))
	sha, err := c.ResolveRef(context.Background(), "o/r", "release/1.2")
	if err != nil || sha != testSHA {
		t.Fatalf("sha=%q err=%v", sha, err)
	}
}

func TestResolveRefTellsAMissingRefFromAMissingRepository(t *testing.T) {
	// GitHub answers 422 for a ref that names no commit, 404 for a repository
	// that does not exist or that the connection cannot see.
	for status, wantRef := range map[int]bool{http.StatusNotFound: false, http.StatusUnprocessableEntity: true} {
		c := newTokenClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Error(w, "no", status)
		}))
		_, err := c.ResolveRef(context.Background(), "o/r", "nope")
		if !errors.Is(err, ErrNotFound) {
			t.Errorf("status %d: err = %v, want ErrNotFound", status, err)
		}
		if errors.Is(err, ErrRefNotFound) != wantRef {
			t.Errorf("status %d: errors.Is(ErrRefNotFound) = %v, want %v", status, !wantRef, wantRef)
		}
	}
}

func TestResolveRefRefusesAnAnswerThatIsNotACommitSHA(t *testing.T) {
	c := newTokenClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = fmt.Fprint(w, "<html>not a sha</html>")
	}))
	if _, err := c.ResolveRef(context.Background(), "o/r", "main"); err == nil {
		t.Fatal("want an error")
	}
}

func TestResolveRefRefusesDotSegmentsWithoutARequest(t *testing.T) {
	c := newTokenClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("unexpected request %s", r.URL)
	}))
	for _, ref := range []string{"", "../x", "a/../b"} {
		if _, err := c.ResolveRef(context.Background(), "o/r", ref); err == nil {
			t.Errorf("ref %q: want an error", ref)
		}
	}
}

func TestListBranchesPaginates(t *testing.T) {
	var pages []string
	c := newTokenClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/repos/o/r/branches" || r.URL.Query().Get("per_page") != "100" {
			t.Errorf("url = %s", r.URL)
		}
		page := r.URL.Query().Get("page")
		pages = append(pages, page)
		switch page {
		case "1":
			names := make([]string, 100)
			for i := range names {
				names[i] = fmt.Sprintf(`{"name":"b%03d"}`, i)
			}
			_, _ = fmt.Fprintf(w, "[%s]", strings.Join(names, ","))
		case "2":
			_, _ = fmt.Fprint(w, `[{"name":"release/1.0"},{"name":"dev"}]`)
		default:
			t.Errorf("page %s should not be asked for", page)
		}
	}))
	got, err := c.ListBranches(context.Background(), "o/r")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 102 || got[0] != "b000" || got[100] != "release/1.0" || got[101] != "dev" {
		t.Fatalf("got %d names", len(got))
	}
	if strings.Join(pages, ",") != "1,2" {
		t.Errorf("pages asked for: %v", pages)
	}
}

func TestListBranchesNotFound(t *testing.T) {
	c := newTokenClient(t, http.NotFoundHandler())
	if _, err := c.ListBranches(context.Background(), "o/r"); !errors.Is(err, ErrNotFound) {
		t.Errorf("err = %v", err)
	}
}

func TestOpenArchiveStreamsTheTarballFromTheRedirect(t *testing.T) {
	var codeloadAuth string
	codeload := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		codeloadAuth = r.Header.Get("Authorization")
		if r.URL.Path != "/signed/archive" || r.URL.Query().Get("token") != "presigned" {
			t.Errorf("codeload url = %s", r.URL)
		}
		_, _ = fmt.Fprint(w, "archive-bytes")
	}))
	defer codeload.Close()
	var apiAuth string
	c := newTokenClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		apiAuth = r.Header.Get("Authorization")
		if r.URL.Path != "/repos/o/r/tarball/"+testSHA {
			t.Errorf("api path = %s", r.URL.Path)
		}
		http.Redirect(w, r, codeload.URL+"/signed/archive?token=presigned", http.StatusFound)
	}))
	body, err := c.OpenArchive(context.Background(), "o/r", testSHA)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = body.Close() }()
	data, _ := io.ReadAll(body)
	if string(data) != "archive-bytes" {
		t.Errorf("body = %q", data)
	}
	if apiAuth != "Bearer "+testToken {
		t.Errorf("api Authorization = %q", apiAuth)
	}
	// Both servers are 127.0.0.1, which Go's own redirect rule would forward the
	// header to (it ignores the port): the client must never send it on.
	if codeloadAuth != "" {
		t.Errorf("the token was sent to the redirect target: %q", codeloadAuth)
	}
}

func TestOpenArchiveAnswerWithoutARedirectIsTheArchive(t *testing.T) {
	c := newTokenClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = fmt.Fprint(w, "direct")
	}))
	body, err := c.OpenArchive(context.Background(), "o/r", testSHA)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = body.Close() }()
	if data, _ := io.ReadAll(body); string(data) != "direct" {
		t.Errorf("body = %q", data)
	}
}

func TestOpenArchiveErrors(t *testing.T) {
	notFound := newTokenClient(t, http.NotFoundHandler())
	if _, err := notFound.OpenArchive(context.Background(), "o/r", testSHA); !errors.Is(err, ErrNotFound) {
		t.Errorf("404: %v", err)
	}
	limited := newTokenClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Retry-After", "30")
		w.WriteHeader(http.StatusTooManyRequests)
	}))
	var rl *RateLimitError
	if _, err := limited.OpenArchive(context.Background(), "o/r", testSHA); !errors.As(err, &rl) {
		t.Errorf("429: %v", err)
	}
	failing := newTokenClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadGateway)
	}))
	if _, err := failing.OpenArchive(context.Background(), "o/r", testSHA); err == nil || strings.Contains(err.Error(), testToken) {
		t.Errorf("502: %v", err)
	}
	// Only a commit SHA is fetched: a branch name would move between plan and run.
	if _, err := failing.OpenArchive(context.Background(), "o/r", "main"); err == nil {
		t.Error("a ref that is not a commit SHA must be refused")
	}
}

func TestOpenArchiveRedirectFailureIsReportedWithoutTheURL(t *testing.T) {
	codeload := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "denied", http.StatusForbidden)
	}))
	defer codeload.Close()
	c := newTokenClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, codeload.URL+"/signed?token=secretsigned", http.StatusFound)
	}))
	_, err := c.OpenArchive(context.Background(), "o/r", testSHA)
	if err == nil || strings.Contains(err.Error(), "secretsigned") {
		t.Fatalf("err = %v", err)
	}
}
