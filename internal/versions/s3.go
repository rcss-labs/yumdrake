package versions

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	s3types "github.com/aws/aws-sdk-go-v2/service/s3/types"

	"github.com/rcss-labs/yumdrake/internal/spec"
)

// S3 is the part of the S3 client that listing versions from a bucket uses.
// *s3.Client satisfies it.
type S3 interface {
	ListObjectsV2(ctx context.Context, in *s3.ListObjectsV2Input, o ...func(*s3.Options)) (*s3.ListObjectsV2Output, error)
	HeadObject(ctx context.Context, in *s3.HeadObjectInput, o ...func(*s3.Options)) (*s3.HeadObjectOutput, error)
}

// maxVersionFolders bounds how many "folders" of a build bucket one listing
// reads, so a bucket with an enormous history cannot stall the run form.
const maxVersionFolders = 5000

// S3Layout is a versions.from template split around its {version} segment.
type S3Layout struct {
	Bucket string
	// Prefix is the key before the {version} segment, "" or ending in "/".
	Prefix string
	// Suffix is the key after the {version} segment, without a leading "/";
	// "" when {version} is the last segment (the folder alone is the version).
	Suffix string
}

// LayoutOf fills {service} into a versions.from template and splits it.
func LayoutOf(from, service string) (S3Layout, error) {
	filled, err := spec.Substitute(from, map[string]string{"service": service, "version": "{version}"})
	if err != nil {
		return S3Layout{}, err
	}
	rest, ok := strings.CutPrefix(filled, "s3://")
	bucket, key, hasKey := strings.Cut(rest, "/")
	if !ok || !hasKey || bucket == "" {
		return S3Layout{}, fmt.Errorf("versions.from %q is not s3://<bucket>/<key>", from)
	}
	segments := strings.Split(key, "/")
	for i, segment := range segments {
		if segment == "{version}" {
			layout := S3Layout{Bucket: bucket, Suffix: strings.Join(segments[i+1:], "/")}
			if i > 0 {
				layout.Prefix = strings.Join(segments[:i], "/") + "/"
			}
			return layout, nil
		}
	}
	return S3Layout{}, errors.New("versions.from has no {version} segment")
}

// ListS3 returns the versions a bucket offers: the folders under the layout's
// prefix whose name matches rule.Pattern and that hold the templated object,
// newest first by semver, at most rule.Limit of them. Only as many objects are
// looked at as it takes to fill the limit.
func ListS3(ctx context.Context, client S3, layout S3Layout, rule spec.VersionRule) ([]Version, error) {
	pattern, err := regexp.Compile(rule.Pattern)
	if err != nil {
		return nil, fmt.Errorf("version pattern %q: %w", rule.Pattern, err)
	}
	var folders []string
	input := &s3.ListObjectsV2Input{Bucket: aws.String(layout.Bucket), Prefix: aws.String(layout.Prefix), Delimiter: aws.String("/")}
	for {
		out, err := client.ListObjectsV2(ctx, input)
		if err != nil {
			return nil, fmt.Errorf("list s3://%s/%s: %w", layout.Bucket, layout.Prefix, err)
		}
		for _, common := range out.CommonPrefixes {
			name := strings.TrimSuffix(strings.TrimPrefix(aws.ToString(common.Prefix), layout.Prefix), "/")
			if name != "" && pattern.MatchString(name) {
				folders = append(folders, name)
			}
		}
		if len(folders) > maxVersionFolders {
			return nil, fmt.Errorf("more than %d matching folders in s3://%s/%s", maxVersionFolders, layout.Bucket, layout.Prefix)
		}
		if !aws.ToBool(out.IsTruncated) || out.NextContinuationToken == nil {
			break
		}
		input.ContinuationToken = out.NextContinuationToken
	}
	slices.SortFunc(folders, func(a, b string) int { return CompareSemver(b, a) })

	var found []Version
	for _, folder := range folders {
		if rule.Limit > 0 && len(found) >= rule.Limit {
			break
		}
		if layout.Suffix != "" {
			_, err := client.HeadObject(ctx, &s3.HeadObjectInput{
				Bucket: aws.String(layout.Bucket), Key: aws.String(layout.Prefix + folder + "/" + layout.Suffix),
			})
			var notFound *s3types.NotFound
			var noKey *s3types.NoSuchKey
			if errors.As(err, &notFound) || errors.As(err, &noKey) {
				continue
			}
			if err != nil {
				return nil, fmt.Errorf("head %s: %w", folder, err)
			}
		}
		found = append(found, Version{Tag: folder})
	}
	return found, nil
}
