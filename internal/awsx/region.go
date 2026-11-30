package awsx

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"os"
	"sync"
	"time"
)

// DefaultRegion is the region Yumdrake uses for S3 with an emulator endpoint:
// AWS_REGION, AWS_DEFAULT_REGION, else us-east-1.
func DefaultRegion() string {
	for _, name := range []string{"AWS_REGION", "AWS_DEFAULT_REGION"} {
		if value := os.Getenv(name); value != "" {
			return value
		}
	}
	return "us-east-1"
}

// regionEndpoint is the path-style S3 endpoint the region lookup asks. The
// virtual-hosted URL of a bucket whose name has dots fails TLS, so the bucket
// goes into the path. Tests point it at a local server.
var regionEndpoint = "https://s3.amazonaws.com"

// maxCachedRegions bounds the per-process cache of bucket regions.
const maxCachedRegions = 1024

var (
	regionMu    sync.Mutex
	regionCache = map[string]string{}
)

func clearRegionCache() {
	regionMu.Lock()
	defer regionMu.Unlock()
	regionCache = map[string]string{}
}

func cachedRegions() int {
	regionMu.Lock()
	defer regionMu.Unlock()
	return len(regionCache)
}

func rememberRegion(bucket, region string) {
	regionMu.Lock()
	defer regionMu.Unlock()
	if len(regionCache) >= maxCachedRegions {
		regionCache = map[string]string{} // a bounded cache that starts over is enough here
	}
	regionCache[bucket] = region
}

// BucketRegion learns the region a bucket lives in. S3 answers an anonymous
// HEAD of the bucket with its region in a header, whoever is asking and
// whether or not the request is allowed, so no credential is needed. The
// answer is kept for the life of the process. With an emulator endpoint it is
// DefaultRegion. When the region cannot be found it is "": no caller may guess
// one, and each reports "could not find the region of bucket <name>".
func BucketRegion(ctx context.Context, o Options, bucket string) string {
	if o.EndpointURL != "" {
		return DefaultRegion()
	}
	regionMu.Lock()
	region, known := regionCache[bucket]
	regionMu.Unlock()
	if known {
		return region
	}
	region, err := lookupBucketRegion(ctx, regionEndpoint, bucket)
	if err != nil {
		return ""
	}
	rememberRegion(bucket, region)
	return region
}

// lookupBucketRegion sends the anonymous HEAD to baseURL/<bucket>.
func lookupBucketRegion(ctx context.Context, baseURL, bucket string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodHead, baseURL+"/"+url.PathEscape(bucket), nil)
	if err != nil {
		return "", err
	}
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	response, err := client.Do(request)
	if err != nil {
		return "", err
	}
	defer func() { _ = response.Body.Close() }()
	if region := response.Header.Get("X-Amz-Bucket-Region"); region != "" {
		return region, nil
	}
	return "", errors.New("the answer names no region")
}
