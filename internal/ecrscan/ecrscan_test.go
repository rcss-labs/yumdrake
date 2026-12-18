package ecrscan_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/ecr"
	ecrtypes "github.com/aws/aws-sdk-go-v2/service/ecr/types"

	"github.com/rcss-labs/yumdrake/internal/ecrimage"
	"github.com/rcss-labs/yumdrake/internal/ecrimage/ecrfake"
	"github.com/rcss-labs/yumdrake/internal/ecrscan"
	"github.com/rcss-labs/yumdrake/internal/manifest"
)

const (
	acct   = "111111111111"
	region = "eu-central-1"
)

var repo = ecrimage.Repository{Account: acct, Name: "apps/api"}

// answer is one recorded body and the HTTP status it is served with.
type answer struct {
	file   string
	status int
}

// newClient returns a real ECR client talking to a local server that serves the
// recorded bodies of testdata: the answer is chosen by the image digest, and by
// the next token when there is one ("token-2" -> second page). It also checks
// that the SDK decodes the bodies.
func newClient(t *testing.T, byDigest map[string][]answer) (*ecr.Client, *requestLog) {
	t.Helper()
	log := &requestLog{}
	server := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var in struct {
			ImageId    struct{ ImageDigest string }
			NextToken  string
			MaxResults int
			RegistryId string
		}
		if err := json.Unmarshal(raw, &in); err != nil {
			t.Errorf("request body %q: %v", raw, err)
		}
		log.add(in.NextToken, in.MaxResults, in.RegistryId)
		answers := byDigest[in.ImageId.ImageDigest]
		index := 0
		if in.NextToken != "" {
			if _, err := fmt.Sscanf(in.NextToken, "token-%d", &index); err != nil {
				index = -1
			} else {
				index--
			}
		}
		if index < 0 || index >= len(answers) {
			t.Errorf("no recorded answer for %s token %q", in.ImageId.ImageDigest, in.NextToken)
			http.Error(rw, "{}", 500)
			return
		}
		body, err := os.ReadFile(filepath.Join("testdata", answers[index].file))
		if err != nil {
			t.Error(err)
		}
		rw.Header().Set("Content-Type", "application/x-amz-json-1.1")
		rw.WriteHeader(answers[index].status)
		_, _ = rw.Write(body)
	}))
	t.Cleanup(server.Close)
	client := ecr.New(ecr.Options{
		Region:           region,
		BaseEndpoint:     aws.String(server.URL),
		Credentials:      credentials.NewStaticCredentialsProvider("id", "secret", ""),
		RetryMaxAttempts: 1,
	})
	return client, log
}

type requestLog struct {
	mu       sync.Mutex
	tokens   []string
	max      []int
	registry []string
}

func (l *requestLog) add(token string, max int, registry string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.tokens = append(l.tokens, token)
	l.max = append(l.max, max)
	l.registry = append(l.registry, registry)
}

const digest1 = "sha256:0000000000000000000000000000000000000000000000000000000000000001"

func ok(file string) []answer { return []answer{{file, 200}} }

func read(t *testing.T, byDigest map[string][]answer) manifest.ScanPlan {
	t.Helper()
	client, _ := newClient(t, byDigest)
	got, err := ecrscan.Read(context.Background(), client, repo, digest1)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func TestReadNormalisesBasicFindings(t *testing.T) {
	client, log := newClient(t, map[string][]answer{digest1: ok("basic-complete.json")})
	got, err := ecrscan.Read(context.Background(), client, repo, digest1)
	if err != nil {
		t.Fatal(err)
	}
	want := manifest.ScanPlan{
		Status: manifest.ScanComplete,
		Counts: map[string]int{"critical": 1, "high": 1, "medium": 1},
		Findings: []manifest.ScanFinding{
			{CVE: "CVE-2024-0002", Severity: "critical", Package: "zlib", Version: "1.2.11", URI: "https://security-tracker.debian.org/tracker/CVE-2024-0002"},
			{CVE: "CVE-2024-0001", Severity: "high", Package: "openssl", Version: "1.1.1", URI: "https://security-tracker.debian.org/tracker/CVE-2024-0001"},
			{CVE: "CVE-2024-0003", Severity: "medium", Package: "curl", Version: "7.0", URI: "https://security-tracker.debian.org/tracker/CVE-2024-0003"},
		},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v\nwant %+v", got, want)
	}
	if log.max[0] != 1000 || log.registry[0] != acct {
		t.Fatalf("request: max %d registry %q", log.max[0], log.registry[0])
	}
}

func TestReadNormalisesEnhancedFindingsAndSkipsSuppressed(t *testing.T) {
	got := read(t, map[string][]answer{digest1: ok("enhanced-complete.json")})
	if got.Status != manifest.ScanComplete {
		t.Fatalf("status = %q", got.Status)
	}
	const nvd = "https://nvd.nist.gov/vuln/detail/"
	want := []manifest.ScanFinding{
		{CVE: "CVE-2024-2000", Severity: "critical", Package: "glibc", Version: "2.31", URI: nvd + "CVE-2024-2000"},
		{CVE: "CVE-2024-1000", Severity: "high", Package: "libssl", Version: "3.0.1", URI: nvd + "CVE-2024-1000"},
		{CVE: "CVE-2024-1000", Severity: "high", Package: "openssl", Version: "3.0.1", FixedVersion: "3.0.2", URI: nvd + "CVE-2024-1000"},
	}
	if !reflect.DeepEqual(got.Findings, want) {
		t.Fatalf("findings = %+v\nwant %+v", got.Findings, want)
	}
	if wantCounts := map[string]int{"critical": 1, "high": 2}; !reflect.DeepEqual(got.Counts, wantCounts) {
		t.Fatalf("counts = %v, want %v", got.Counts, wantCounts)
	}
}

func TestReadFollowsEveryPage(t *testing.T) {
	client, log := newClient(t, map[string][]answer{digest1: {{"page1.json", 200}, {"page2.json", 200}}})
	got, err := ecrscan.Read(context.Background(), client, repo, digest1)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Findings) != 2 || got.Findings[0].CVE != "CVE-2024-0100" || got.Findings[1].CVE != "CVE-2024-0200" {
		t.Fatalf("findings = %+v", got.Findings)
	}
	if !reflect.DeepEqual(log.tokens, []string{"", "token-2"}) {
		t.Fatalf("tokens = %q", log.tokens)
	}
}

func TestReadMapsStatuses(t *testing.T) {
	for _, tc := range []struct {
		name       string
		answers    []answer
		status     string
		reason     string
		noFindings bool
	}{
		{"not found", []answer{{"scan-not-found.json", 400}}, manifest.ScanPending, "", true},
		{"in progress", ok("in-progress.json"), manifest.ScanPending, "", true},
		{"failed", ok("failed.json"), manifest.ScanUnscanned, "FAILED: The scan could not be completed because of an internal error.", true},
		{"unsupported", ok("unsupported.json"), manifest.ScanUnscanned, "UNSUPPORTED_IMAGE: The operating system and/or package manager are not supported.", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := read(t, map[string][]answer{digest1: tc.answers})
			if got.Status != tc.status || got.Reason != tc.reason || len(got.Findings) != 0 {
				t.Fatalf("got status %q reason %q findings %v; want %q %q", got.Status, got.Reason, got.Findings, tc.status, tc.reason)
			}
		})
	}
}

// stubAPI answers from a function, for bodies too big to record.
type stubAPI func(*ecr.DescribeImageScanFindingsInput) (*ecr.DescribeImageScanFindingsOutput, error)

func (s stubAPI) DescribeImageScanFindings(_ context.Context, in *ecr.DescribeImageScanFindingsInput, _ ...func(*ecr.Options)) (*ecr.DescribeImageScanFindingsOutput, error) {
	return s(in)
}

func completeWith(findings ...ecrtypes.ImageScanFinding) *ecr.DescribeImageScanFindingsOutput {
	return &ecr.DescribeImageScanFindingsOutput{
		ImageScanStatus:   &ecrtypes.ImageScanStatus{Status: ecrtypes.ScanStatusComplete},
		ImageScanFindings: &ecrtypes.ImageScanFindings{Findings: findings},
	}
}

func basic(cve string, severity ecrtypes.FindingSeverity, pkg string) ecrtypes.ImageScanFinding {
	return ecrtypes.ImageScanFinding{
		Name: aws.String(cve), Severity: severity,
		Attributes: []ecrtypes.Attribute{{Key: aws.String("package_name"), Value: aws.String(pkg)}, {Key: aws.String("package_version"), Value: aws.String("1")}},
	}
}

func TestReadCutsToTheLimitAndCountsEverything(t *testing.T) {
	var findings []ecrtypes.ImageScanFinding
	for i := 0; i < 130; i++ {
		findings = append(findings, basic(fmt.Sprintf("CVE-2024-%04d", i), ecrtypes.FindingSeverityLow, "p"))
	}
	findings = append(findings,
		basic("CVE-2024-9999", ecrtypes.FindingSeverityCritical, "p"),
		basic("CVE-2024-9998", ecrtypes.FindingSeverityInformational, "p"),
		basic("CVE-2024-9997", ecrtypes.FindingSeverityUndefined, "p"),
		basic("CVE-2024-9996", ecrtypes.FindingSeverityHigh, "p"),
		basic("CVE-2024-9996", ecrtypes.FindingSeverityHigh, "p"), // same CVE, package and version: once
	)
	got, err := ecrscan.Read(context.Background(), stubAPI(func(*ecr.DescribeImageScanFindingsInput) (*ecr.DescribeImageScanFindingsOutput, error) {
		return completeWith(findings...), nil
	}), repo, digest1)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Findings) != manifest.MaxScanFindings || got.Truncated != 134-manifest.MaxScanFindings {
		t.Fatalf("kept %d truncated %d", len(got.Findings), got.Truncated)
	}
	if got.Findings[0].CVE != "CVE-2024-9999" || got.Findings[1].CVE != "CVE-2024-9996" || got.Findings[2].CVE != "CVE-2024-0000" {
		t.Fatalf("order = %v %v %v", got.Findings[0].CVE, got.Findings[1].CVE, got.Findings[2].CVE)
	}
	want := map[string]int{"critical": 1, "high": 1, "low": 130, "informational": 1, "undefined": 1}
	if !reflect.DeepEqual(got.Counts, want) {
		t.Fatalf("counts = %v, want %v", got.Counts, want)
	}
}

func TestReadSortsUnnamedSeveritiesAfterLow(t *testing.T) {
	got, err := ecrscan.Read(context.Background(), stubAPI(func(*ecr.DescribeImageScanFindingsInput) (*ecr.DescribeImageScanFindingsOutput, error) {
		return completeWith(
			basic("CVE-5", "WEIRD", "p"), basic("CVE-4", ecrtypes.FindingSeverityUndefined, "p"),
			basic("CVE-3", ecrtypes.FindingSeverityInformational, "p"), basic("CVE-2", ecrtypes.FindingSeverityLow, "p"),
			basic("CVE-1", ecrtypes.FindingSeverityMedium, "p"),
		), nil
	}), repo, digest1)
	if err != nil {
		t.Fatal(err)
	}
	var order []string
	for _, f := range got.Findings {
		order = append(order, f.CVE)
	}
	if want := []string{"CVE-1", "CVE-2", "CVE-3", "CVE-4", "CVE-5"}; !reflect.DeepEqual(order, want) {
		t.Fatalf("order = %v, want %v", order, want)
	}
}

func TestReadStopsAfterFiftyPages(t *testing.T) {
	calls := 0
	_, err := ecrscan.Read(context.Background(), stubAPI(func(*ecr.DescribeImageScanFindingsInput) (*ecr.DescribeImageScanFindingsOutput, error) {
		calls++
		out := completeWith()
		out.NextToken = aws.String("more")
		return out, nil
	}), repo, digest1)
	if err == nil || calls != 50 {
		t.Fatalf("err = %v after %d calls, want an error after 50", err, calls)
	}
}

func TestReadReturnsOtherErrorsAsTheyAre(t *testing.T) {
	boom := &ecrtypes.RepositoryNotFoundException{Message: aws.String("no repo")}
	_, err := ecrscan.Read(context.Background(), stubAPI(func(*ecr.DescribeImageScanFindingsInput) (*ecr.DescribeImageScanFindingsOutput, error) {
		return nil, boom
	}), repo, digest1)
	if !errors.Is(err, boom) {
		t.Fatalf("err = %v", err)
	}
}

func TestReadImageMergesTheImagesOfAList(t *testing.T) {
	ctx := context.Background()
	w := ecrfake.NewWorld()
	defer w.Close()
	w.AddRepository(acct, region, "apps/api", false)
	amd := ecrimage.Image{Digest: "sha256:amd"}
	arm := ecrimage.Image{Digest: "sha256:arm"}
	list := ecrimage.Image{Digest: "sha256:list", Children: []ecrimage.Image{amd, arm}}
	set := func(d string, status ecrtypes.ScanStatus, desc string, findings ...ecrtypes.ImageScanFinding) {
		out := completeWith(findings...)
		out.ImageScanStatus = &ecrtypes.ImageScanStatus{Status: status, Description: aws.String(desc)}
		w.SetScan(acct, region, "apps/api", d, out)
	}
	client := w.Client(acct, region)

	set(amd.Digest, ecrtypes.ScanStatusComplete, "", basic("CVE-1", ecrtypes.FindingSeverityHigh, "a"), basic("CVE-2", ecrtypes.FindingSeverityLow, "a"))
	set(arm.Digest, ecrtypes.ScanStatusComplete, "", basic("CVE-1", ecrtypes.FindingSeverityHigh, "a"), basic("CVE-3", ecrtypes.FindingSeverityCritical, "b"))
	got, err := ecrscan.ReadImage(ctx, client, repo, list)
	if err != nil {
		t.Fatal(err)
	}
	var cves []string
	for _, f := range got.Findings {
		cves = append(cves, f.CVE)
	}
	if got.Status != manifest.ScanComplete || !reflect.DeepEqual(cves, []string{"CVE-3", "CVE-1", "CVE-2"}) ||
		!reflect.DeepEqual(got.Counts, map[string]int{"critical": 1, "high": 1, "low": 1}) {
		t.Fatalf("complete merge = %+v", got)
	}

	// The worst status wins: pending beats complete, unscanned beats pending.
	set(arm.Digest, ecrtypes.ScanStatusInProgress, "")
	if got, _ = ecrscan.ReadImage(ctx, client, repo, list); got.Status != manifest.ScanPending {
		t.Fatalf("status = %q, want pending", got.Status)
	}
	set(amd.Digest, ecrtypes.ScanStatusFailed, "it broke")
	if got, _ = ecrscan.ReadImage(ctx, client, repo, list); got.Status != manifest.ScanUnscanned || got.Reason != "FAILED: it broke" {
		t.Fatalf("status = %q reason %q", got.Status, got.Reason)
	}

	// A single image is read as it is.
	if got, _ = ecrscan.ReadImage(ctx, client, repo, amd); got.Status != manifest.ScanUnscanned {
		t.Fatalf("single image status = %q", got.Status)
	}
}

func TestReadCutsLongDescriptions(t *testing.T) {
	out := completeWith()
	out.ImageScanStatus = &ecrtypes.ImageScanStatus{Status: ecrtypes.ScanStatusFailed, Description: aws.String(strings.Repeat("x", 500))}
	got, err := ecrscan.Read(context.Background(), stubAPI(func(*ecr.DescribeImageScanFindingsInput) (*ecr.DescribeImageScanFindingsOutput, error) {
		return out, nil
	}), repo, digest1)
	if err != nil {
		t.Fatal(err)
	}
	if want := "FAILED: " + strings.Repeat("x", 200); got.Reason != want {
		t.Fatalf("reason length %d, want %d", len(got.Reason), len(want))
	}
}

func TestJudge(t *testing.T) {
	counts := func(kv ...any) map[string]int {
		m := map[string]int{}
		for i := 0; i+1 < len(kv); i += 2 {
			m[kv[i].(string)] = kv[i+1].(int)
		}
		return m
	}
	for _, tc := range []struct {
		name    string
		gate    manifest.ScanGate
		seen    manifest.ScanPlan
		verdict string
		reason  string
	}{
		{"no thresholds passes", manifest.ScanGate{}, manifest.ScanPlan{Status: manifest.ScanComplete, Counts: counts("critical", 3)}, manifest.ScanPass, "no scan thresholds are set"},
		{"fail_on reached", manifest.ScanGate{FailOn: "critical"}, manifest.ScanPlan{Status: manifest.ScanComplete, Counts: counts("critical", 2, "low", 1)}, manifest.ScanFail, "2 critical findings, at or above fail_on (critical)"},
		{"fail_on reached by a higher severity", manifest.ScanGate{FailOn: "high"}, manifest.ScanPlan{Status: manifest.ScanComplete, Counts: counts("critical", 1, "high", 1)}, manifest.ScanFail, "2 findings, at or above fail_on (high)"},
		{"below fail_on passes", manifest.ScanGate{FailOn: "critical"}, manifest.ScanPlan{Status: manifest.ScanComplete, Counts: counts("high", 5)}, manifest.ScanPass, "no finding at or above critical"},
		{"approve_on reached", manifest.ScanGate{ApproveOn: "high"}, manifest.ScanPlan{Status: manifest.ScanComplete, Counts: counts("high", 3, "low", 9)}, manifest.ScanApprove, "3 findings at or above approve_on (high): an approval is needed"},
		{"fail_on beats approve_on", manifest.ScanGate{FailOn: "critical", ApproveOn: "high"}, manifest.ScanPlan{Status: manifest.ScanComplete, Counts: counts("critical", 1, "high", 2)}, manifest.ScanFail, "1 critical finding, at or above fail_on (critical)"},
		{"approve_on below fail_on", manifest.ScanGate{FailOn: "critical", ApproveOn: "medium"}, manifest.ScanPlan{Status: manifest.ScanComplete, Counts: counts("high", 1, "medium", 1)}, manifest.ScanApprove, "2 findings at or above approve_on (medium): an approval is needed"},
		{"nothing at either", manifest.ScanGate{FailOn: "critical", ApproveOn: "high"}, manifest.ScanPlan{Status: manifest.ScanComplete, Counts: counts("medium", 4)}, manifest.ScanPass, "no finding at or above high"},
		{"rank 0 never decides", manifest.ScanGate{FailOn: "low", ApproveOn: "low"}, manifest.ScanPlan{Status: manifest.ScanComplete, Counts: counts("informational", 4, "undefined", 2, "untriaged", 1)}, manifest.ScanPass, "no finding at or above low"},
		{"pending waits", manifest.ScanGate{FailOn: "high"}, manifest.ScanPlan{Status: manifest.ScanPending}, manifest.ScanWait, "the scan has not finished"},
		{"unscanned fails", manifest.ScanGate{FailOn: "high"}, manifest.ScanPlan{Status: manifest.ScanUnscanned, Reason: "FAILED: broke"}, manifest.ScanFail, "not scanned (FAILED: broke), and allow_unscanned is false"},
		{"unscanned allowed", manifest.ScanGate{ApproveOn: "high", AllowUnscanned: true}, manifest.ScanPlan{Status: manifest.ScanUnscanned, Reason: "FAILED: broke"}, manifest.ScanPass, "not scanned (FAILED: broke); allowed by allow_unscanned"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := ecrscan.Judge(tc.gate, tc.seen)
			if got.Verdict != tc.verdict || got.Reason != tc.reason || !reflect.DeepEqual(got.Gate, tc.gate) {
				t.Fatalf("got verdict %q reason %q gate %+v\nwant %q %q", got.Verdict, got.Reason, got.Gate, tc.verdict, tc.reason)
			}
			if got.Status != tc.seen.Status {
				t.Fatalf("status changed to %q", got.Status)
			}
		})
	}
}

func TestReadReplacesControlCharactersInDescriptions(t *testing.T) {
	out := completeWith()
	out.ImageScanStatus = &ecrtypes.ImageScanStatus{Status: ecrtypes.ScanStatusFailed, Description: aws.String("one\ntwo\x1b[31m\tthree")}
	got, err := ecrscan.Read(context.Background(), stubAPI(func(*ecr.DescribeImageScanFindingsInput) (*ecr.DescribeImageScanFindingsOutput, error) {
		return out, nil
	}), repo, digest1)
	if err != nil {
		t.Fatal(err)
	}
	if want := "FAILED: one two [31m three"; got.Reason != want {
		t.Fatalf("reason = %q, want %q", got.Reason, want)
	}
}
