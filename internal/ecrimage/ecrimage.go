// Package ecrimage reads container images through the ECR API: a manifest, or
// an index of manifests, with every blob it names. The plan of an ecr-promote
// step uses it to size what it will copy, and the executor uses it to know
// what to copy. Nothing here changes a repository.
package ecrimage

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/ecr"
	ecrtypes "github.com/aws/aws-sdk-go-v2/service/ecr/types"
)

// Media types of the manifests this package copies.
const (
	DockerManifest = "application/vnd.docker.distribution.manifest.v2+json"
	DockerIndex    = "application/vnd.docker.distribution.manifest.list.v2+json"
	OCIManifest    = "application/vnd.oci.image.manifest.v1+json"
	OCIIndex       = "application/vnd.oci.image.index.v1+json"
)

// AcceptedMediaTypes is what BatchGetImage is asked for.
var AcceptedMediaTypes = []string{DockerManifest, DockerIndex, OCIManifest, OCIIndex}

// Limits that keep a hostile or broken manifest from making a plan or a leg
// do unbounded work.
const (
	MaxManifestBytes = 4 << 20
	MaxChildren      = 64
	MaxBlobs         = 4096
)

// Reader is the reading half of the ECR client. *ecr.Client satisfies it.
type Reader interface {
	DescribeImages(ctx context.Context, in *ecr.DescribeImagesInput, opts ...func(*ecr.Options)) (*ecr.DescribeImagesOutput, error)
	BatchGetImage(ctx context.Context, in *ecr.BatchGetImageInput, opts ...func(*ecr.Options)) (*ecr.BatchGetImageOutput, error)
}

// API is the whole ECR client an ecr-promote leg needs: it reads manifests and
// layers from the source and writes layers and images to the destination.
// *ecr.Client satisfies it.
type API interface {
	Reader
	GetDownloadUrlForLayer(ctx context.Context, in *ecr.GetDownloadUrlForLayerInput, opts ...func(*ecr.Options)) (*ecr.GetDownloadUrlForLayerOutput, error)
	BatchCheckLayerAvailability(ctx context.Context, in *ecr.BatchCheckLayerAvailabilityInput, opts ...func(*ecr.Options)) (*ecr.BatchCheckLayerAvailabilityOutput, error)
	InitiateLayerUpload(ctx context.Context, in *ecr.InitiateLayerUploadInput, opts ...func(*ecr.Options)) (*ecr.InitiateLayerUploadOutput, error)
	UploadLayerPart(ctx context.Context, in *ecr.UploadLayerPartInput, opts ...func(*ecr.Options)) (*ecr.UploadLayerPartOutput, error)
	CompleteLayerUpload(ctx context.Context, in *ecr.CompleteLayerUploadInput, opts ...func(*ecr.Options)) (*ecr.CompleteLayerUploadOutput, error)
	PutImage(ctx context.Context, in *ecr.PutImageInput, opts ...func(*ecr.Options)) (*ecr.PutImageOutput, error)
}

// Repository names an ECR repository: the account that owns it (the registry
// id) and its name. The region is the client's.
type Repository struct{ Account, Name string }

// ErrImageNotFound says the repository holds no image of that digest.
var ErrImageNotFound = errors.New("image not found")

// Descriptor is one blob or manifest a manifest points at.
type Descriptor struct {
	MediaType string   `json:"mediaType"`
	Digest    string   `json:"digest"`
	Size      int64    `json:"size"`
	URLs      []string `json:"urls,omitempty"`
}

// Image is a manifest as the registry stores it, with what it points at.
type Image struct {
	Digest    string
	MediaType string
	Raw       []byte
	// Config and Layers are those of an image manifest.
	Config *Descriptor
	Layers []Descriptor
	// Children are the images of an index, each an image manifest.
	Children []Image
}

// Index says the image is a list of images (a multi-architecture image).
func (i Image) Index() bool { return i.Children != nil }

// Blobs lists the config and layers of the image and of every child, each
// digest once, in the order they are first met (children in the index's order).
func (i Image) Blobs() []Descriptor {
	var blobs []Descriptor
	seen := map[string]bool{}
	var walk func(Image)
	walk = func(image Image) {
		if image.Config != nil && !seen[image.Config.Digest] {
			seen[image.Config.Digest] = true
			blobs = append(blobs, *image.Config)
		}
		for _, layer := range image.Layers {
			if !seen[layer.Digest] {
				seen[layer.Digest] = true
				blobs = append(blobs, layer)
			}
		}
		for _, child := range image.Children {
			walk(child)
		}
	}
	walk(i)
	return blobs
}

// Size is the bytes of every distinct blob plus every manifest: what copying
// the whole image moves.
func (i Image) Size() int64 {
	var total int64
	for _, blob := range i.Blobs() {
		total += blob.Size
	}
	total += int64(len(i.Raw))
	for _, child := range i.Children {
		total += int64(len(child.Raw))
	}
	return total
}

// Digest is the digest of a manifest's bytes.
func Digest(raw []byte) string {
	sum := sha256.Sum256(raw)
	return "sha256:" + hex.EncodeToString(sum[:])
}

type wire struct {
	MediaType string       `json:"mediaType"`
	Config    *Descriptor  `json:"config"`
	Layers    []Descriptor `json:"layers"`
	Manifests []Descriptor `json:"manifests"`
}

// Parse reads a manifest. The digest is the one it was asked for: bytes that
// do not hash to it are refused, so an answer is never taken on trust.
// Children of an index are left for Load to read.
func Parse(raw []byte, mediaType, digest string) (Image, error) {
	if len(raw) > MaxManifestBytes {
		return Image{}, fmt.Errorf("manifest %s is larger than %d bytes", digest, MaxManifestBytes)
	}
	if got := Digest(raw); got != digest {
		return Image{}, fmt.Errorf("the manifest answered for %s does not hash to it (it hashes to %s)", digest, got)
	}
	var document wire
	if err := json.Unmarshal(raw, &document); err != nil {
		return Image{}, fmt.Errorf("manifest %s is not a valid manifest", digest)
	}
	if mediaType == "" {
		mediaType = document.MediaType
	}
	image := Image{Digest: digest, MediaType: mediaType, Raw: raw}
	switch mediaType {
	case DockerManifest, OCIManifest:
		if document.Config == nil || !validDigest(document.Config.Digest) || document.Config.Size < 0 {
			return Image{}, fmt.Errorf("manifest %s has no usable config", digest)
		}
		if len(document.Layers)+1 > MaxBlobs {
			return Image{}, fmt.Errorf("manifest %s has more than %d layers", digest, MaxBlobs)
		}
		image.Config = document.Config
		image.Layers = document.Layers
		for _, layer := range document.Layers {
			if !validDigest(layer.Digest) || layer.Size < 0 {
				return Image{}, fmt.Errorf("manifest %s names a layer with no usable digest or size", digest)
			}
			if len(layer.URLs) > 0 || strings.Contains(layer.MediaType, "foreign") || strings.Contains(layer.MediaType, "nondistributable") {
				return Image{}, fmt.Errorf("manifest %s has a foreign layer (%s), which lives outside the registry and cannot be copied", digest, layer.Digest)
			}
		}
		if image.Layers == nil {
			image.Layers = []Descriptor{}
		}
	case DockerIndex, OCIIndex:
		if len(document.Manifests) == 0 || len(document.Manifests) > MaxChildren {
			return Image{}, fmt.Errorf("index %s lists %d images, expected 1 to %d", digest, len(document.Manifests), MaxChildren)
		}
		for _, child := range document.Manifests {
			if !validDigest(child.Digest) {
				return Image{}, fmt.Errorf("index %s names an image with no usable digest", digest)
			}
		}
		image.Children = make([]Image, 0, len(document.Manifests))
		image.Layers = nil
		// The descriptors are kept in Children[i].Digest by Load.
		for _, child := range document.Manifests {
			image.Children = append(image.Children, Image{Digest: child.Digest, MediaType: child.MediaType})
		}
	default:
		return Image{}, fmt.Errorf("manifest %s has an unsupported media type %q (supported: Docker and OCI image manifests and indexes)", digest, mediaType)
	}
	return image, nil
}

func validDigest(digest string) bool {
	hexPart, ok := strings.CutPrefix(digest, "sha256:")
	if !ok || len(hexPart) != 64 {
		return false
	}
	_, err := hex.DecodeString(hexPart)
	return err == nil
}

// Load reads the image with the digest from the repository: its manifest and,
// for an index, the manifest of every child. It never reads a blob.
func Load(ctx context.Context, reader Reader, repository Repository, digest string) (Image, error) {
	image, err := fetchManifest(ctx, reader, repository, digest)
	if err != nil {
		return Image{}, err
	}
	for i, child := range image.Children {
		loaded, err := fetchManifest(ctx, reader, repository, child.Digest)
		if err != nil {
			return Image{}, fmt.Errorf("image %s of index %s: %w", child.Digest, digest, err)
		}
		if loaded.Index() {
			return Image{}, fmt.Errorf("index %s holds another index (%s), which is not supported", digest, child.Digest)
		}
		image.Children[i] = loaded
	}
	return image, nil
}

func fetchManifest(ctx context.Context, reader Reader, repository Repository, digest string) (Image, error) {
	out, err := reader.BatchGetImage(ctx, &ecr.BatchGetImageInput{
		RegistryId: aws.String(repository.Account), RepositoryName: aws.String(repository.Name),
		ImageIds: []ecrtypes.ImageIdentifier{{ImageDigest: aws.String(digest)}}, AcceptedMediaTypes: AcceptedMediaTypes,
	})
	if err != nil {
		return Image{}, err
	}
	if len(out.Images) == 0 {
		for _, failure := range out.Failures {
			if failure.FailureCode != ecrtypes.ImageFailureCodeImageNotFound {
				return Image{}, fmt.Errorf("ecr:BatchGetImage failed for %s: %s", digest, failure.FailureCode)
			}
		}
		return Image{}, fmt.Errorf("%w: %s", ErrImageNotFound, digest)
	}
	image := out.Images[0]
	return Parse([]byte(aws.ToString(image.ImageManifest)), aws.ToString(image.ImageManifestMediaType), digest)
}

// RepositoryReader is the part of the ECR client that reads a repository's settings.
type RepositoryReader interface {
	DescribeRepositories(ctx context.Context, in *ecr.DescribeRepositoriesInput, opts ...func(*ecr.Options)) (*ecr.DescribeRepositoriesOutput, error)
}

// TagsImmutable says whether the repository refuses to move a tag.
func TagsImmutable(ctx context.Context, reader RepositoryReader, repository Repository) (bool, error) {
	out, err := reader.DescribeRepositories(ctx, &ecr.DescribeRepositoriesInput{
		RegistryId: aws.String(repository.Account), RepositoryNames: []string{repository.Name},
	})
	if err != nil {
		return false, err
	}
	if len(out.Repositories) != 1 {
		return false, fmt.Errorf("ecr:DescribeRepositories answered %d repositories for one name", len(out.Repositories))
	}
	return out.Repositories[0].ImageTagMutability == ecrtypes.ImageTagMutabilityImmutable ||
		out.Repositories[0].ImageTagMutability == ecrtypes.ImageTagMutabilityImmutableWithExclusion, nil
}

// TagDigest returns the digest a tag names in the repository, "" when the tag
// is not there. A repository that does not exist is an error, not an absent tag.
func TagDigest(ctx context.Context, reader Reader, repository Repository, tag string) (string, error) {
	out, err := reader.DescribeImages(ctx, &ecr.DescribeImagesInput{
		RegistryId: aws.String(repository.Account), RepositoryName: aws.String(repository.Name),
		ImageIds: []ecrtypes.ImageIdentifier{{ImageTag: aws.String(tag)}},
	})
	var noImage *ecrtypes.ImageNotFoundException
	if errors.As(err, &noImage) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	digests := map[string]bool{}
	digest := ""
	for _, detail := range out.ImageDetails {
		if value := aws.ToString(detail.ImageDigest); value != "" {
			digests[value] = true
			digest = value
		}
	}
	if len(digests) > 1 {
		return "", fmt.Errorf("tag %s names %d different images", tag, len(digests))
	}
	return digest, nil
}

// HasImage says whether the repository holds the image with the digest.
func HasImage(ctx context.Context, reader Reader, repository Repository, digest string) (bool, error) {
	_, err := reader.DescribeImages(ctx, &ecr.DescribeImagesInput{
		RegistryId: aws.String(repository.Account), RepositoryName: aws.String(repository.Name),
		ImageIds: []ecrtypes.ImageIdentifier{{ImageDigest: aws.String(digest)}},
	})
	var noImage *ecrtypes.ImageNotFoundException
	if errors.As(err, &noImage) {
		return false, nil
	}
	return err == nil, err
}
