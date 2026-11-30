package awsx

import (
	"context"
	"net/http"
	"os"
	"time"
)

// DefaultRegion is the region Yumdrake uses for S3 when it cannot learn a
// bucket's own: AWS_REGION, AWS_DEFAULT_REGION, else us-east-1.
func DefaultRegion() string {
	for _, name := range []string{"AWS_REGION", "AWS_DEFAULT_REGION"} {
		if value := os.Getenv(name); value != "" {
			return value
		}
	}
	return "us-east-1"
}

// BucketRegion learns the region a bucket lives in. S3 answers an anonymous
// HEAD of the bucket with its region in a header, whoever is asking and
// whether or not the request is allowed, so no credential is needed. With an
// emulator endpoint, or when the answer is unusable, it returns DefaultRegion.
func BucketRegion(ctx context.Context, o Options, bucket string) string {
	if o.EndpointURL != "" {
		return DefaultRegion()
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodHead, "https://"+bucket+".s3.amazonaws.com/", nil)
	if err != nil {
		return DefaultRegion()
	}
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	response, err := client.Do(request)
	if err != nil {
		return DefaultRegion()
	}
	defer func() { _ = response.Body.Close() }()
	if region := response.Header.Get("X-Amz-Bucket-Region"); region != "" {
		return region
	}
	return DefaultRegion()
}
