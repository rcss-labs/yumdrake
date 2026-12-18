package ecrfake_test

import (
	"context"
	"errors"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/ecr"
	ecrtypes "github.com/aws/aws-sdk-go-v2/service/ecr/types"

	"github.com/rcss-labs/yumdrake/internal/ecrimage/ecrfake"
)

const (
	acct   = "111111111111"
	region = "eu-central-1"
)

// The executors are tested against this fake, so it must refuse what ECR
// refuses; a lenient fake would pass an executor that real ECR rejects.
func TestFakeRefusesWhatECRRefuses(t *testing.T) {
	ctx := context.Background()
	w := ecrfake.NewWorld()
	defer w.Close()
	w.AddRepository(acct, region, "apps/api", false)
	w.AddRepository(acct, region, "locked", true)
	client := w.Client(acct, region)

	upload := func(repo string, data []byte) (id string) {
		t.Helper()
		started, err := client.InitiateLayerUpload(ctx, &ecr.InitiateLayerUploadInput{RepositoryName: aws.String(repo)})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := client.UploadLayerPart(ctx, &ecr.UploadLayerPartInput{
			RepositoryName: aws.String(repo), UploadId: started.UploadId, PartFirstByte: aws.Int64(0), PartLastByte: aws.Int64(int64(len(data)) - 1), LayerPartBlob: data,
		}); err != nil {
			t.Fatal(err)
		}
		return aws.ToString(started.UploadId)
	}
	complete := func(repo, id, digest string) error {
		_, err := client.CompleteLayerUpload(ctx, &ecr.CompleteLayerUploadInput{RepositoryName: aws.String(repo), UploadId: aws.String(id), LayerDigests: []string{digest}})
		return err
	}

	t.Run("a layer is completed only with the digest of its bytes", func(t *testing.T) {
		id := upload("apps/api", []byte("real bytes"))
		if err := complete("apps/api", id, ecrfake.Digest([]byte("other bytes"))); !ecrfake.IsCode(err, "InvalidLayerException") {
			t.Fatalf("err = %v, want InvalidLayerException", err)
		}
		if w.HasLayer(acct, region, "apps/api", ecrfake.Digest([]byte("other bytes"))) || w.HasLayer(acct, region, "apps/api", ecrfake.Digest([]byte("real bytes"))) {
			t.Error("a refused completion must store nothing")
		}
	})

	t.Run("parts must be in order, without gaps", func(t *testing.T) {
		started, _ := client.InitiateLayerUpload(ctx, &ecr.InitiateLayerUploadInput{RepositoryName: aws.String("apps/api")})
		_, err := client.UploadLayerPart(ctx, &ecr.UploadLayerPartInput{
			RepositoryName: aws.String("apps/api"), UploadId: started.UploadId, PartFirstByte: aws.Int64(4), PartLastByte: aws.Int64(7), LayerPartBlob: []byte("1234"),
		})
		if !ecrfake.IsCode(err, "InvalidLayerPartException") {
			t.Fatalf("err = %v, want InvalidLayerPartException", err)
		}
	})

	t.Run("PutImage needs its layers", func(t *testing.T) {
		manifest := ecrfake.ImageManifest("application/vnd.docker.distribution.manifest.v2+json", []byte("config"), []byte("layer"))
		_, err := client.PutImage(ctx, &ecr.PutImageInput{RepositoryName: aws.String("apps/api"), ImageManifest: aws.String(string(manifest)), ImageTag: aws.String("1.0.0")})
		if !ecrfake.IsCode(err, "LayersNotFoundException") {
			t.Fatalf("err = %v, want LayersNotFoundException", err)
		}
	})

	t.Run("PutImage needs the images of an index and checks the digest given", func(t *testing.T) {
		index := ecrfake.IndexManifest("application/vnd.docker.distribution.manifest.list.v2+json", ecrfake.ChildImage{MediaType: "application/vnd.docker.distribution.manifest.v2+json", Digest: ecrfake.Digest([]byte("x")), Size: 1})
		_, err := client.PutImage(ctx, &ecr.PutImageInput{RepositoryName: aws.String("apps/api"), ImageManifest: aws.String(string(index))})
		if !ecrfake.IsCode(err, "ReferencedImagesNotFoundException") {
			t.Fatalf("err = %v, want ReferencedImagesNotFoundException", err)
		}
		digest, manifest := w.PushImage(acct, region, "apps/api", []byte("c"), [][]byte{[]byte("l")})
		_, err = client.PutImage(ctx, &ecr.PutImageInput{RepositoryName: aws.String("apps/api"), ImageManifest: aws.String(string(manifest)), ImageDigest: aws.String(ecrfake.Digest([]byte("nope")))})
		if !ecrfake.IsCode(err, "ImageDigestDoesNotMatchException") {
			t.Fatalf("err = %v, want ImageDigestDoesNotMatchException (the manifest is %s)", err, digest)
		}
	})

	t.Run("the same manifest under the same tag already exists", func(t *testing.T) {
		_, manifest := w.PushImage(acct, region, "apps/api", []byte("c2"), [][]byte{[]byte("l2")}, "2.0.0")
		_, err := client.PutImage(ctx, &ecr.PutImageInput{RepositoryName: aws.String("apps/api"), ImageManifest: aws.String(string(manifest)), ImageTag: aws.String("2.0.0")})
		if !ecrfake.IsCode(err, "ImageAlreadyExistsException") {
			t.Fatalf("err = %v, want ImageAlreadyExistsException", err)
		}
	})

	t.Run("an immutable repository refuses to move a tag, a mutable one moves it", func(t *testing.T) {
		first, _ := w.PushImage(acct, region, "locked", []byte("c3"), [][]byte{[]byte("l3")}, "stable")
		_, second := w.PushImage(acct, region, "locked", []byte("c4"), [][]byte{[]byte("l4")})
		_, err := client.PutImage(ctx, &ecr.PutImageInput{RepositoryName: aws.String("locked"), ImageManifest: aws.String(string(second)), ImageTag: aws.String("stable")})
		if !ecrfake.IsCode(err, "ImageTagAlreadyExistsException") || w.Tag(acct, region, "locked", "stable") != first {
			t.Fatalf("err = %v, tag now %s", err, w.Tag(acct, region, "locked", "stable"))
		}
		w.PushImage(acct, region, "apps/api", []byte("c5"), [][]byte{[]byte("l5")}, "stable")
		_, fourth := w.PushImage(acct, region, "apps/api", []byte("c6"), [][]byte{[]byte("l6")})
		if _, err := client.PutImage(ctx, &ecr.PutImageInput{RepositoryName: aws.String("apps/api"), ImageManifest: aws.String(string(fourth)), ImageTag: aws.String("stable")}); err != nil {
			t.Fatalf("a mutable repository moves the tag: %v", err)
		}
	})

	t.Run("an account uses its own registry only", func(t *testing.T) {
		_, err := client.DescribeImages(ctx, &ecr.DescribeImagesInput{RegistryId: aws.String("222222222222"), RepositoryName: aws.String("apps/api")})
		if !ecrfake.IsCode(err, "AccessDeniedException") {
			t.Fatalf("err = %v", err)
		}
	})
}

func TestFakeServesScanPages(t *testing.T) {
	ctx := context.Background()
	w := ecrfake.NewWorld()
	defer w.Close()
	w.AddRepository(acct, region, "apps/api", false)
	client := w.Client(acct, region)
	digest := ecrfake.Digest([]byte("image"))
	describe := func(token *string) (*ecr.DescribeImageScanFindingsOutput, error) {
		return client.DescribeImageScanFindings(ctx, &ecr.DescribeImageScanFindingsInput{
			RegistryId: aws.String(acct), RepositoryName: aws.String("apps/api"),
			ImageId: &ecrtypes.ImageIdentifier{ImageDigest: aws.String(digest)}, NextToken: token,
		})
	}
	page := func(status ecrtypes.ScanStatus) *ecr.DescribeImageScanFindingsOutput {
		return &ecr.DescribeImageScanFindingsOutput{ImageScanStatus: &ecrtypes.ImageScanStatus{Status: status}}
	}

	if _, err := describe(nil); !ecrfake.IsCode(err, "ScanNotFoundException") {
		t.Fatalf("nothing set: err = %v, want ScanNotFoundException", err)
	}

	w.SetScan(acct, region, "apps/api", digest, page(ecrtypes.ScanStatusInProgress))
	out, err := describe(nil)
	if err != nil || out.ImageScanStatus.Status != ecrtypes.ScanStatusInProgress || out.NextToken != nil {
		t.Fatalf("pending = %+v, %v", out, err)
	}

	w.SetScan(acct, region, "apps/api", digest, page(ecrtypes.ScanStatusComplete), page(ecrtypes.ScanStatusComplete), page(ecrtypes.ScanStatusComplete))
	var tokens []string
	var token *string
	for {
		out, err = describe(token)
		if err != nil {
			t.Fatal(err)
		}
		tokens = append(tokens, aws.ToString(out.NextToken))
		if out.NextToken == nil {
			break
		}
		token = out.NextToken
	}
	if got := len(tokens); got != 3 || tokens[0] != "page-1" || tokens[1] != "page-2" || tokens[2] != "" {
		t.Fatalf("tokens = %q, want page-1, page-2, empty", tokens)
	}
	if _, err := describe(aws.String("bogus")); !ecrfake.IsCode(err, "InvalidParameterException") {
		t.Fatalf("bad token: err = %v", err)
	}

	w.SetScanError(acct, region, "apps/api", digest, &ecrtypes.LimitExceededException{})
	if _, err := describe(nil); !ecrfake.IsCode(err, "LimitExceededException") {
		t.Fatalf("set error: err = %v", err)
	}

	w.Inject(ecrfake.Fault{Op: "DescribeImageScanFindings", Times: 1, Err: errors.New("boom")})
	if _, err := describe(nil); err == nil || err.Error() != "boom" {
		t.Fatalf("injected fault: err = %v", err)
	}
	if got := w.Count("DescribeImageScanFindings"); got != 8 {
		t.Fatalf("Count = %d, want 8", got)
	}
}

func TestFakeServesSigningStatus(t *testing.T) {
	ctx := context.Background()
	w := ecrfake.NewWorld()
	defer w.Close()
	w.AddRepository(acct, region, "apps/api", false)
	client := w.Client(acct, region)
	digest := ecrfake.Digest([]byte("image"))
	describe := func() (*ecr.DescribeImageSigningStatusOutput, error) {
		return client.DescribeImageSigningStatus(ctx, &ecr.DescribeImageSigningStatusInput{
			RegistryId: aws.String(acct), RepositoryName: aws.String("apps/api"),
			ImageId: &ecrtypes.ImageIdentifier{ImageDigest: aws.String(digest)},
		})
	}

	out, err := describe()
	if err != nil || out.SigningStatuses == nil || len(out.SigningStatuses) != 0 {
		t.Fatalf("nothing set: statuses = %+v, err = %v; want an empty list", out, err)
	}

	w.SetSigning(acct, region, "apps/api", digest, &ecr.DescribeImageSigningStatusOutput{
		SigningStatuses: []ecrtypes.ImageSigningStatus{{SigningProfileArn: aws.String("arn:profile"), Status: ecrtypes.SigningStatusComplete}},
	})
	out, err = describe()
	if err != nil || len(out.SigningStatuses) != 1 || out.SigningStatuses[0].Status != ecrtypes.SigningStatusComplete {
		t.Fatalf("set = %+v, %v", out, err)
	}

	w.SetSigningError(acct, region, "apps/api", digest, &ecrtypes.ImageNotFoundException{Message: aws.String("gone")})
	if _, err := describe(); !ecrfake.IsCode(err, "ImageNotFoundException") {
		t.Fatalf("set error: err = %v, want ImageNotFoundException", err)
	}

	w.Inject(ecrfake.Fault{Op: "DescribeImageSigningStatus", Times: 1, Err: errors.New("boom")})
	if _, err := describe(); err == nil || err.Error() != "boom" {
		t.Fatalf("injected fault: err = %v", err)
	}
	if got := w.Count("DescribeImageSigningStatus"); got != 4 {
		t.Fatalf("Count = %d, want 4", got)
	}
}
