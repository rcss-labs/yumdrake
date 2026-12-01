package awsx

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
)

// regionServer answers HEAD /<bucket> like S3's path-style endpoint does: the
// region in a header, with or without a redirect or a refusal.
func regionServer(t *testing.T, answers map[string]struct {
	status int
	region string
}, hits *atomic.Int32) string {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		answer, ok := answers[r.URL.Path]
		if r.Method != http.MethodHead || !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if answer.region != "" {
			w.Header().Set("X-Amz-Bucket-Region", answer.region)
		}
		w.WriteHeader(answer.status)
	}))
	t.Cleanup(server.Close)
	return server.URL
}

func useRegionEndpoint(t *testing.T, url string) {
	t.Helper()
	oldURL := regionEndpoint
	regionEndpoint = url
	clearRegionCache()
	t.Cleanup(func() { regionEndpoint = oldURL; clearRegionCache() })
}

type answer = struct {
	status int
	region string
}

func TestBucketRegionAsksThePathStyleEndpointSoDottedNamesWork(t *testing.T) {
	var hits atomic.Int32
	url := regionServer(t, map[string]answer{
		"/builds.example.com": {http.StatusMovedPermanently, "eu-west-1"},
		"/plain":              {http.StatusForbidden, "eu-central-1"},
	}, &hits)
	useRegionEndpoint(t, url)
	for bucket, want := range map[string]string{"builds.example.com": "eu-west-1", "plain": "eu-central-1"} {
		if got := BucketRegion(context.Background(), Options{}, bucket); got != want {
			t.Errorf("region of %s = %q, want %q", bucket, got, want)
		}
	}
}

func TestBucketRegionIsEmptyWhenItCannotBeFoundNotAGuess(t *testing.T) {
	var hits atomic.Int32
	useRegionEndpoint(t, regionServer(t, map[string]answer{"/no-header": {http.StatusNotFound, ""}}, &hits))
	for _, bucket := range []string{"no-header", "unknown-bucket"} {
		if got := BucketRegion(context.Background(), Options{}, bucket); got != "" {
			t.Errorf("region of %s = %q, want none", bucket, got)
		}
	}
	useRegionEndpoint(t, "http://127.0.0.1:1") // nothing listens
	if got := BucketRegion(context.Background(), Options{}, "any-bucket"); got != "" {
		t.Errorf("an unreachable endpoint gave %q", got)
	}
}

func TestBucketRegionIsCachedPerBucketAndSafeToCallConcurrently(t *testing.T) {
	var hits atomic.Int32
	useRegionEndpoint(t, regionServer(t, map[string]answer{"/cached": {http.StatusOK, "us-east-2"}, "/other": {http.StatusOK, "us-west-2"}}, &hits))
	var wg sync.WaitGroup
	for range 20 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if got := BucketRegion(context.Background(), Options{}, "cached"); got != "us-east-2" {
				t.Errorf("region = %q", got)
			}
		}()
	}
	wg.Wait()
	before := hits.Load()
	_ = BucketRegion(context.Background(), Options{}, "cached")
	if hits.Load() != before {
		t.Error("a cached bucket was asked again")
	}
	if got := BucketRegion(context.Background(), Options{}, "other"); got != "us-west-2" {
		t.Errorf("another bucket got %q", got)
	}
}

func TestBucketRegionCacheIsBounded(t *testing.T) {
	clearRegionCache()
	for i := 0; i < 3*maxCachedRegions; i++ {
		rememberRegion("bucket-"+string(rune('a'+i%26))+string(rune('a'+i/26%26))+string(rune('a'+i/676%26)), "eu-west-1")
	}
	if n := cachedRegions(); n > maxCachedRegions {
		t.Errorf("cache holds %d buckets, limit %d", n, maxCachedRegions)
	}
}

func TestEmulatorEndpointKeepsTheDefaultRegionWithoutAnyRequest(t *testing.T) {
	var hits atomic.Int32
	useRegionEndpoint(t, regionServer(t, nil, &hits))
	t.Setenv("AWS_REGION", "eu-north-1")
	if got := BucketRegion(context.Background(), Options{EndpointURL: "http://localhost:4577"}, "b"); got != "eu-north-1" || hits.Load() != 0 {
		t.Errorf("region %q, requests %d", got, hits.Load())
	}
}
