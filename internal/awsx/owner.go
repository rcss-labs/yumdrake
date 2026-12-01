package awsx

import (
	"context"
	"reflect"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/smithy-go/middleware"
)

const bucketOwnerMiddlewareID = "YumdrakeBucketOwner"

// BindBucketOwner returns cfg with a middleware that stamps account as the
// expected bucket owner on every S3 request made by a client built from it:
// ExpectedBucketOwner on every operation that has the field and, for a copy,
// ExpectedSourceBucketOwner too (a copy by this client reads a bucket of the
// same account). A bucket owned by another account then answers 403, so a
// credential of account A can never read or change a bucket of account C
// that a bucket policy happens to let A reach, and the permission, approval
// and freeze checks made for A are never applied to C's data.
//
// It is attached to the configuration, not to call sites, so a call added
// later is bound too; the value is forced, so a call cannot widen it. Other
// services have no such field and are untouched. An empty account binds
// nothing.
//
// Use it only for the configurations of connected accounts. Clients for
// Yumdrake's own buckets (the workspace, the artifact store, the log archive)
// are built from the service's own identity and stay unbound.
func BindBucketOwner(cfg aws.Config, account string) aws.Config {
	if account == "" {
		return cfg
	}
	cfg.APIOptions = append(cfg.APIOptions[:len(cfg.APIOptions):len(cfg.APIOptions)], func(stack *middleware.Stack) error {
		return stack.Initialize.Add(bucketOwner{account: account}, middleware.After)
	})
	return cfg
}

// BucketOwnerOf returns the account cfg is bound to by BindBucketOwner, or ""
// for a configuration that is not bound. Test doubles of S3 use it to answer
// 403 the way S3 does for a bucket of another account.
func BucketOwnerOf(cfg aws.Config) string {
	stack := middleware.NewStack("owner", nopRequest)
	for _, option := range cfg.APIOptions {
		if option == nil {
			continue
		}
		if err := option(stack); err != nil {
			continue
		}
	}
	if m, ok := stack.Initialize.Get(bucketOwnerMiddlewareID); ok {
		return m.(bucketOwner).account
	}
	return ""
}

type bucketOwner struct{ account string }

func (bucketOwner) ID() string { return bucketOwnerMiddlewareID }

func (b bucketOwner) HandleInitialize(ctx context.Context, in middleware.InitializeInput, next middleware.InitializeHandler) (middleware.InitializeOutput, middleware.Metadata, error) {
	if params := reflect.ValueOf(in.Parameters); params.Kind() == reflect.Pointer && !params.IsNil() && params.Elem().Kind() == reflect.Struct {
		for _, field := range [...]string{"ExpectedBucketOwner", "ExpectedSourceBucketOwner"} {
			if f := params.Elem().FieldByName(field); f.IsValid() && f.CanSet() && f.Type() == reflect.TypeOf((*string)(nil)) {
				f.Set(reflect.ValueOf(aws.String(b.account)))
			}
		}
	}
	return next.HandleInitialize(ctx, in)
}

func nopRequest() interface{} { return nil }
