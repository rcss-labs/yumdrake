package ecrsigning_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/ecr"
	ecrtypes "github.com/aws/aws-sdk-go-v2/service/ecr/types"

	"github.com/rcss-labs/yumdrake/internal/ecrimage"
	"github.com/rcss-labs/yumdrake/internal/ecrsigning"
	"github.com/rcss-labs/yumdrake/internal/manifest"
)

const (
	account  = "111111111111"
	region   = "eu-central-1"
	digest   = "sha256:0000000000000000000000000000000000000000000000000000000000000001"
	profileP = "arn:aws:signer:eu-central-1:555566667777:/signing-profiles/release_signing"
	profileQ = "arn:aws:signer:eu-central-1:555566667777:/signing-profiles/staging_signing"
)

var repo = ecrimage.Repository{Account: account, Name: "apps/api"}

// wireRequest is the part of one DescribeImageSigningStatus call the tests check.
type wireRequest struct {
	Target         string
	ImageId        struct{ ImageDigest string }
	RegistryId     string
	RepositoryName string
}

// newClient returns a real ECR client talking to a local server that serves
// the recorded body file of testdata, with the HTTP status given, and records
// each request it gets.
func newClient(t *testing.T, file string, status int) (*ecr.Client, *[]wireRequest) {
	t.Helper()
	var mu sync.Mutex
	var requests []wireRequest
	server := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var in wireRequest
		if err := json.Unmarshal(raw, &in); err != nil {
			t.Errorf("request body %q: %v", raw, err)
		}
		in.Target = r.Header.Get("X-Amz-Target")
		mu.Lock()
		requests = append(requests, in)
		mu.Unlock()
		body, err := os.ReadFile(filepath.Join("testdata", file))
		if err != nil {
			t.Error(err)
		}
		rw.Header().Set("Content-Type", "application/x-amz-json-1.1")
		rw.WriteHeader(status)
		_, _ = rw.Write(body)
	}))
	t.Cleanup(server.Close)
	client := ecr.New(ecr.Options{
		Region:           region,
		BaseEndpoint:     aws.String(server.URL),
		Credentials:      credentials.NewStaticCredentialsProvider("id", "secret", ""),
		RetryMaxAttempts: 1,
	})
	return client, &requests
}

func TestReadSigningStatuses(t *testing.T) {
	cases := []struct {
		name       string
		file       string
		status     int
		profile    string
		wantStatus string
		wantReason string
		wantErr    bool
	}{
		{"complete", "complete.json", 200, profileP, manifest.SigningComplete, "COMPLETE", false},
		{"in progress", "in-progress.json", 200, profileP, manifest.SigningPending, "IN_PROGRESS", false},
		{"failed", "failed.json", 200, profileP, manifest.SigningFailed, "FAILED (SIGNING_FAILED): The signing profile is not active.", false},
		{"failed without details", "failed-no-details.json", 200, profileP, manifest.SigningFailed, "FAILED", false},
		{"other profile only", "other-profile.json", 200, profileP, manifest.SigningMissing, "no ECR signing record for " + profileP + "; ECR has records for " + profileQ, false},
		{"empty list", "empty.json", 200, profileP, manifest.SigningMissing, "no ECR signing record for " + profileP, false},
		{"entry without status", "no-status.json", 200, profileP, manifest.SigningMissing, "no ECR signing record for " + profileP, false},
		{"two profiles, failed one asked", "two-profiles.json", 200, profileP, manifest.SigningFailed, "FAILED (SIGNING_FAILED): The signing profile is not active.", false},
		{"two profiles, complete one asked", "two-profiles.json", 200, profileQ, manifest.SigningComplete, "COMPLETE", false},
		{"image not found", "image-not-found.json", 400, profileP, "", "", true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			client, _ := newClient(t, c.file, c.status)
			got, err := ecrsigning.Read(context.Background(), client, repo, digest, c.profile)
			if c.wantErr {
				var notFound *ecrtypes.ImageNotFoundException
				if !errors.As(err, &notFound) {
					t.Fatalf("err = %v, want ImageNotFoundException", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if got.Status != c.wantStatus || got.Reason != c.wantReason {
				t.Fatalf("got %q %q, want %q %q", got.Status, got.Reason, c.wantStatus, c.wantReason)
			}
			if got.Profile != c.profile {
				t.Fatalf("Profile = %q, want %q", got.Profile, c.profile)
			}
		})
	}
}

func TestReadSendsTheDigestAndRegistry(t *testing.T) {
	client, requests := newClient(t, "complete.json", 200)
	if _, err := ecrsigning.Read(context.Background(), client, repo, digest, profileP); err != nil {
		t.Fatal(err)
	}
	if len(*requests) != 1 {
		t.Fatalf("requests = %d, want 1", len(*requests))
	}
	got := (*requests)[0]
	if got.Target != "AmazonEC2ContainerRegistry_V20150921.DescribeImageSigningStatus" {
		t.Fatalf("X-Amz-Target = %q", got.Target)
	}
	if got.ImageId.ImageDigest != digest || got.RegistryId != account || got.RepositoryName != "apps/api" {
		t.Fatalf("request = %+v", got)
	}
}

func TestReadReturnsAWSErrorsAsTheyAre(t *testing.T) {
	client, _ := newClient(t, "image-not-found.json", 400)
	got, err := ecrsigning.Read(context.Background(), client, repo, digest, profileP)
	var notFound *ecrtypes.ImageNotFoundException
	if !errors.As(err, &notFound) {
		t.Fatalf("err = %v, want ImageNotFoundException", err)
	}
	if got.Profile != profileP {
		t.Fatalf("Profile = %q, want it set even on error", got.Profile)
	}
}

func TestReadCutsLongFailureReasons(t *testing.T) {
	client, _ := newClient(t, "failed-long.json", 200)
	got, err := ecrsigning.Read(context.Background(), client, repo, digest, profileP)
	if err != nil {
		t.Fatal(err)
	}
	const start = "FAILED (SIGNING_FAILED): The signer rejected the request"
	if got.Status != manifest.SigningFailed {
		t.Fatalf("Status = %q", got.Status)
	}
	if n := len([]rune(got.Reason)); n != 200 {
		t.Fatalf("Reason has %d characters, want 200: %q", n, got.Reason)
	}
	if !strings.HasPrefix(got.Reason, start) {
		t.Fatalf("Reason = %q, want it to start with %q", got.Reason, start)
	}
}

type stubAPI struct {
	out *ecr.DescribeImageSigningStatusOutput
}

func (s stubAPI) DescribeImageSigningStatus(context.Context, *ecr.DescribeImageSigningStatusInput, ...func(*ecr.Options)) (*ecr.DescribeImageSigningStatusOutput, error) {
	return s.out, nil
}

func TestReadReplacesControlCharactersInFailureReasons(t *testing.T) {
	out := &ecr.DescribeImageSigningStatusOutput{SigningStatuses: []ecrtypes.ImageSigningStatus{{
		SigningProfileArn: aws.String(profileP), Status: ecrtypes.SigningStatusFailed,
		FailureCode: aws.String("CODE\n"), FailureReason: aws.String("line one\nline two\x1b[31m\ttab"),
	}}}
	got, err := ecrsigning.Read(context.Background(), stubAPI{out}, repo, digest, profileP)
	if err != nil {
		t.Fatal(err)
	}
	if want := "FAILED (CODE ): line one line two [31m tab"; got.Reason != want {
		t.Fatalf("Reason = %q, want %q", got.Reason, want)
	}
}
