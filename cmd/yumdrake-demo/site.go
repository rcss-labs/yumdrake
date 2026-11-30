package main

import (
	"context"
	"errors"
	"io"
	"net/http"
	"path"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	s3types "github.com/aws/aws-sdk-go-v2/service/s3/types"

	"github.com/rcss-labs/yumdrake/internal/awsx"
	"github.com/rcss-labs/yumdrake/test/awstest"
)

// siteHandler serves the published demo site, as a CloudFront domain would serve its origin: GET
// /site/<environment>/<file> returns the object at <environment>/site/<file> in that environment's site bucket.
// The local AWS keeps one account's buckets from anonymous readers, so a person's browser (or the job's verify step)
// cannot read the bucket itself; this handler reads it with the account's key. It reads only the site buckets and
// only the environments of demoEnvironments, and it has no way to write.
func siteHandler(endpoint string, opts awstest.StackOptions) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		env := r.PathValue("env")
		file := strings.TrimPrefix(path.Clean("/"+r.PathValue("file")), "/")
		if file == "" {
			file = "index.html"
		}
		var account string
		for _, candidate := range opts.Environments {
			if candidate.Name == env {
				account = candidate.Account
			}
		}
		if account == "" {
			http.NotFound(w, r)
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
		defer cancel()
		cfg, err := awsx.Config(ctx, awstest.Region, credentials.NewStaticCredentialsProvider(account, awsAccountSecret, ""), awsx.Options{EndpointURL: endpoint})
		if err != nil {
			http.Error(w, "the site is not available", http.StatusBadGateway)
			return
		}
		object, err := s3.NewFromConfig(cfg, func(o *s3.Options) { o.UsePathStyle = true }).GetObject(ctx, &s3.GetObjectInput{
			Bucket: aws.String(siteBucketName(opts.Suffix, env)), Key: aws.String(env + "/site/" + file),
		})
		if err != nil {
			var missing *s3types.NoSuchKey
			if errors.As(err, &missing) {
				http.NotFound(w, r)
				return
			}
			http.Error(w, "the site is not available", http.StatusBadGateway)
			return
		}
		defer func() { _ = object.Body.Close() }()
		if object.ContentType != nil {
			w.Header().Set("Content-Type", *object.ContentType)
		}
		w.Header().Set("Cache-Control", "no-store")
		_, _ = io.Copy(w, io.LimitReader(object.Body, 8<<20))
	})
}
