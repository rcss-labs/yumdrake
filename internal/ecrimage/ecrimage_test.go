package ecrimage

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/ecr"
	ecrtypes "github.com/aws/aws-sdk-go-v2/service/ecr/types"
)

func sum(data string) string {
	h := sha256.Sum256([]byte(data))
	return "sha256:" + hex.EncodeToString(h[:])
}

func imageManifest(mediaType string, config string, layers ...string) string {
	var descriptors []string
	for _, layer := range layers {
		descriptors = append(descriptors, fmt.Sprintf(`{"mediaType":"application/vnd.docker.image.rootfs.diff.tar.gzip","size":%d,"digest":%q}`, len(layer), sum(layer)))
	}
	return fmt.Sprintf(`{"schemaVersion":2,"mediaType":%q,"config":{"mediaType":"application/vnd.docker.container.image.v1+json","size":%d,"digest":%q},"layers":[%s]}`,
		mediaType, len(config), sum(config), strings.Join(descriptors, ","))
}

type readerFake struct {
	manifests map[string]string // digest -> manifest
	types     map[string]string
}

func (r readerFake) DescribeImages(context.Context, *ecr.DescribeImagesInput, ...func(*ecr.Options)) (*ecr.DescribeImagesOutput, error) {
	return nil, errors.New("not used")
}

func (r readerFake) BatchGetImage(_ context.Context, in *ecr.BatchGetImageInput, _ ...func(*ecr.Options)) (*ecr.BatchGetImageOutput, error) {
	out := &ecr.BatchGetImageOutput{}
	for _, id := range in.ImageIds {
		raw, ok := r.manifests[aws.ToString(id.ImageDigest)]
		if !ok {
			out.Failures = append(out.Failures, ecrtypes.ImageFailure{ImageId: &id, FailureCode: ecrtypes.ImageFailureCodeImageNotFound})
			continue
		}
		out.Images = append(out.Images, ecrtypes.Image{
			ImageId: &id, ImageManifest: aws.String(raw), ImageManifestMediaType: aws.String(r.types[aws.ToString(id.ImageDigest)]),
		})
	}
	return out, nil
}

func TestLoadSingleImageSumsItsBlobsOnce(t *testing.T) {
	manifest := imageManifest(DockerManifest, "config-bytes", "layer-one", "layer-two", "layer-one")
	digest := sum(manifest)
	r := readerFake{manifests: map[string]string{digest: manifest}, types: map[string]string{digest: DockerManifest}}
	image, err := Load(context.Background(), r, Repository{Account: "111111111111", Name: "apps/api"}, digest)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if image.Index() || len(image.Blobs()) != 3 {
		t.Fatalf("blobs = %v, want config, layer-one and layer-two once each", image.Blobs())
	}
	want := int64(len("config-bytes") + len("layer-one") + len("layer-two") + len(manifest))
	if image.Size() != want {
		t.Errorf("size = %d, want %d", image.Size(), want)
	}
}

func TestLoadIndexReadsEveryChild(t *testing.T) {
	arm := imageManifest(OCIManifest, "arm-config", "shared", "arm-layer")
	amd := imageManifest(OCIManifest, "amd-config", "shared", "amd-layer")
	index := fmt.Sprintf(`{"schemaVersion":2,"mediaType":%q,"manifests":[{"mediaType":%q,"size":%d,"digest":%q},{"mediaType":%q,"size":%d,"digest":%q}]}`,
		OCIIndex, OCIManifest, len(arm), sum(arm), OCIManifest, len(amd), sum(amd))
	r := readerFake{
		manifests: map[string]string{sum(index): index, sum(arm): arm, sum(amd): amd},
		types:     map[string]string{sum(index): OCIIndex, sum(arm): OCIManifest, sum(amd): OCIManifest},
	}
	image, err := Load(context.Background(), r, Repository{Account: "111111111111", Name: "apps/api"}, sum(index))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if !image.Index() || len(image.Children) != 2 {
		t.Fatalf("children = %d", len(image.Children))
	}
	if got := len(image.Blobs()); got != 5 { // 2 configs, 2 own layers, 1 shared layer
		t.Errorf("blobs = %d, want 5: the shared layer counts once", got)
	}
}

func TestLoadRefusesWhatItCannotCopyOrTrust(t *testing.T) {
	good := imageManifest(DockerManifest, "c", "l")
	foreign := strings.Replace(good, `"mediaType":"application/vnd.docker.image.rootfs.diff.tar.gzip"`, `"mediaType":"application/vnd.docker.image.rootfs.foreign.diff.tar.gzip"`, 1)
	nondistributable := strings.Replace(good, `"mediaType":"application/vnd.docker.image.rootfs.diff.tar.gzip"`, `"mediaType":"application/vnd.oci.image.layer.nondistributable.v1.tar+gzip"`, 1)
	cases := map[string]struct {
		manifest, answered, mediaType, fragment string
	}{
		"answer that is not the digest asked for": {good, sum(good), DockerManifest, "does not hash to"},
		"foreign layer":                         {foreign, sum(foreign), DockerManifest, "foreign layer"},
		"non-distributable layer without a URL": {nondistributable, sum(nondistributable), DockerManifest, "foreign layer"},
		"old schema":                            {`{"schemaVersion":1}`, sum(`{"schemaVersion":1}`), "application/vnd.docker.distribution.manifest.v1+prettyjws", "unsupported"},
		"not json":                              {"nope", sum("nope"), DockerManifest, "not a valid manifest"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			asked := tc.answered
			stored := tc.manifest
			if name == "answer that is not the digest asked for" {
				asked = sum("something else")
			}
			r := readerFake{manifests: map[string]string{asked: stored}, types: map[string]string{asked: tc.mediaType}}
			_, err := Load(context.Background(), r, Repository{Account: "111111111111", Name: "apps/api"}, asked)
			if err == nil || !strings.Contains(err.Error(), tc.fragment) {
				t.Fatalf("err = %v, want one containing %q", err, tc.fragment)
			}
		})
	}
}

func TestLoadMissingImageIsTyped(t *testing.T) {
	_, err := Load(context.Background(), readerFake{}, Repository{Account: "111111111111", Name: "apps/api"}, sum("x"))
	if !errors.Is(err, ErrImageNotFound) {
		t.Fatalf("err = %v, want ErrImageNotFound", err)
	}
}
