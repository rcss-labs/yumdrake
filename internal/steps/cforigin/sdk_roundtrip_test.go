package cforigin

import (
	"bytes"
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"sort"
	"strings"
	"sync"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"

	"github.com/rcss-labs/yumdrake/internal/manifest"
)

// node is an XML element with its children, for comparing two documents as trees.
type node struct {
	name     string
	text     string
	children []*node
}

func parseTree(t *testing.T, raw []byte) *node {
	t.Helper()
	dec := xml.NewDecoder(bytes.NewReader(raw))
	root := &node{}
	stack := []*node{root}
	for {
		tok, err := dec.Token()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatalf("parse xml: %v", err)
		}
		switch tok := tok.(type) {
		case xml.StartElement:
			n := &node{name: tok.Name.Local}
			top := stack[len(stack)-1]
			top.children = append(top.children, n)
			stack = append(stack, n)
		case xml.EndElement:
			stack = stack[:len(stack)-1]
		case xml.CharData:
			stack[len(stack)-1].text += string(tok)
		}
	}
	return root.children[0]
}

// canonical renders the tree with the children of every element in name order,
// except inside "Items", where the order of the repeated items is the data (the
// order of origins, behaviours and members matters to CloudFront). Whitespace
// around text is not data.
func (n *node) canonical(sb *strings.Builder, ignoreTarget string) {
	text := strings.TrimSpace(n.text)
	if n.name == "TargetOriginId" && ignoreTarget != "" {
		text = ignoreTarget
	}
	fmt.Fprintf(sb, "<%s>%s", n.name, text)
	kids := append([]*node(nil), n.children...)
	if n.name != "Items" {
		sort.SliceStable(kids, func(i, j int) bool { return kids[i].name < kids[j].name })
	}
	for _, k := range kids {
		k.canonical(sb, ignoreTarget)
	}
	fmt.Fprintf(sb, "</%s>", n.name)
}

// paths lists every element path with its text, to say which ones differ.
func (n *node) paths(prefix string, out map[string]string) {
	here := prefix + "/" + n.name
	if len(n.children) == 0 {
		out[here] += strings.TrimSpace(n.text) + "|"
	}
	for i, k := range n.children {
		if n.name == "Items" {
			k.paths(fmt.Sprintf("%s[%d]", here, i), out)
		} else {
			k.paths(here, out)
		}
	}
}

// cloudFrontServer answers like CloudFront with the configuration in testdata and
// records what an update sends.
type cloudFrontServer struct {
	*httptest.Server
	mu           sync.Mutex
	config       []byte
	etag         string
	updatedBody  []byte
	updatedMatch string
	updates      int
}

func newCloudFrontServer(t *testing.T, config []byte) *cloudFrontServer {
	t.Helper()
	s := &cloudFrontServer{config: config, etag: "ETAG-1"}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		defer s.mu.Unlock()
		switch {
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/distribution/E1/config"):
			w.Header().Set("ETag", s.etag)
			w.Header().Set("Content-Type", "text/xml")
			_, _ = w.Write(s.config)
		case r.Method == http.MethodPut && strings.HasSuffix(r.URL.Path, "/distribution/E1/config"):
			body, _ := io.ReadAll(r.Body)
			s.updatedBody, s.updatedMatch = body, r.Header.Get("If-Match")
			s.updates++
			s.etag = "ETAG-2"
			w.Header().Set("ETag", s.etag)
			w.Header().Set("Content-Type", "text/xml")
			_, _ = io.WriteString(w, distributionXML("InProgress"))
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/distribution/E1"):
			w.Header().Set("ETag", s.etag)
			w.Header().Set("Content-Type", "text/xml")
			_, _ = io.WriteString(w, distributionXML("Deployed"))
		default:
			http.Error(w, "unexpected "+r.Method+" "+r.URL.Path, http.StatusNotFound)
		}
	}))
	t.Cleanup(s.Close)
	return s
}

func distributionXML(status string) string {
	return `<?xml version="1.0" encoding="UTF-8"?><Distribution xmlns="http://cloudfront.amazonaws.com/doc/2020-05-31/"><Id>E1</Id>` +
		`<ARN>arn:aws:cloudfront::` + cfAccount + `:distribution/E1</ARN><Status>` + status + `</Status>` +
		`<LastModifiedTime>2024-05-01T10:00:00Z</LastModifiedTime><InProgressInvalidationBatches>0</InProgressInvalidationBatches>` +
		`<DomainName>d111.cloudfront.net</DomainName></Distribution>`
}

func sdkFixture(t *testing.T, server *cloudFrontServer) *fixture {
	t.Helper()
	f := newFixture(t)
	f.plan = manifest.StepPlan{Name: "switch", Use: "cf-origin", Distribution: distribution, CFOrigin: &manifest.PlannedOrigin{
		Behaviour: "/app/*", Now: "blue", Target: "green", ETag: "ETAG-1",
	}}
	f.adjust = func(d *Deps) {
		d.API = nil // the real SDK client
		d.Options.EndpointURL = server.URL
		d.AWS = func(_ context.Context, account, region, _ string) (aws.Config, error) {
			return aws.Config{AppID: account, Region: region, Credentials: aws.AnonymousCredentials{}, RetryMaxAttempts: 1}, nil
		}
	}
	return f
}

// The real SDK client reads a realistic configuration and sends it back: only
// the target origin of the one behaviour may differ, and the version rides in If-Match.
func TestTheRealSDKRoundTripSendsBackTheConfigurationWithOnlyTheTargetChanged(t *testing.T) {
	read, err := os.ReadFile("testdata/distribution-config.xml")
	if err != nil {
		t.Fatal(err)
	}
	server := newCloudFrontServer(t, read)
	f := sdkFixture(t, server)
	f.want(f.run(1), "succeeded")
	if server.updates != 1 {
		t.Fatalf("updates = %d", server.updates)
	}
	if server.updatedMatch != "ETAG-1" {
		t.Errorf("If-Match = %q, want the pinned version", server.updatedMatch)
	}
	want, got := map[string]string{}, map[string]string{}
	parseTree(t, read).paths("", want)
	parseTree(t, server.updatedBody).paths("", got)
	differing := map[string][2]string{}
	for p, v := range want {
		if got[p] != v {
			differing[p] = [2]string{v, got[p]}
		}
	}
	for p, v := range got {
		if _, ok := want[p]; !ok {
			differing[p] = [2]string{"", v}
		}
	}
	const target = "/DistributionConfig/CacheBehaviors/Items[0]/CacheBehavior/TargetOriginId"
	if len(differing) != 1 || differing[target] != [2]string{"blue|", "green|"} {
		t.Errorf("the update differs from the configuration read in %v, want only %s", differing, target)
	}
	// The same trees, children in name order except inside lists: nothing lost, nothing added.
	var a, b strings.Builder
	parseTree(t, read).canonical(&a, "x")
	parseTree(t, server.updatedBody).canonical(&b, "x")
	if a.String() != b.String() {
		t.Errorf("trees differ apart from the target ids:\nread %s\nsent %s", a.String(), b.String())
	}
}

// A setting this SDK does not know cannot be sent back: the leg refuses before
// any update is sent, and says which element.
func TestASettingTheSDKDoesNotKnowStopsTheUpdateBeforeItIsSent(t *testing.T) {
	read, err := os.ReadFile("testdata/distribution-config.xml")
	if err != nil {
		t.Fatal(err)
	}
	future := strings.Replace(string(read), "<SmoothStreaming>false</SmoothStreaming>\n    <Compress>true</Compress>",
		"<SmoothStreaming>false</SmoothStreaming>\n    <FutureCachingMode><Enabled>true</Enabled></FutureCachingMode>\n    <Compress>true</Compress>", 1)
	if future == string(read) {
		t.Fatal("the test configuration was not changed")
	}
	server := newCloudFrontServer(t, []byte(future))
	f := sdkFixture(t, server)
	out := f.run(1)
	f.want(out, "failed")
	if want := "the distribution uses a setting this version cannot send back unchanged: DefaultCacheBehavior/FutureCachingMode/Enabled"; out.FailureShort != want {
		t.Errorf("failure = %q, want %q", out.FailureShort, want)
	}
	if server.updates != 0 {
		t.Errorf("updates = %d, want none", server.updates)
	}
}
