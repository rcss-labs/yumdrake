// Package ecrfake is an in-memory ECR for tests: several registries (an
// account and a region each), repositories with layers and images, and a small
// HTTP server that hands out layer downloads like ECR's presigned links do.
//
// It is as strict as ECR is where an executor can go wrong, because a lenient
// fake hides defects: a layer upload completes only when the digest given is
// the digest of the bytes uploaded, in order and without gaps; PutImage fails
// when a layer or a listed image is missing, when the digest given is not the
// manifest's, and answers "already exists" for the same manifest under the same
// tag; a repository with immutable tags refuses to move a tag.
package ecrfake

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/ecr"
	ecrtypes "github.com/aws/aws-sdk-go-v2/service/ecr/types"
	"github.com/aws/smithy-go"
)

// DefaultPartSize is the part size InitiateLayerUpload answers with unless a
// test sets World.PartSize (a small one makes a layer span several parts).
const DefaultPartSize = 20 << 20

// World holds every registry.
type World struct {
	// PartSize is the part size InitiateLayerUpload answers with.
	PartSize int64
	// LinkLife, when above 0, is how many requests a download link answers
	// before it expires and every request through it gets 403, as a presigned
	// link does when its time is up. 0 means links never expire.
	LinkLife int

	mu      sync.Mutex
	repos   map[string]*repository // by account/region/name
	faults  []*Fault
	calls   []string
	uploads int
	server  *httptest.Server
	// BlobHook, when set, decides how one download request is answered; the
	// request number counts requests for the same layer. nil means serve it.
	BlobHook func(digest string, request int) BlobFault
	requests map[string]int
	scans    map[string]scanAnswer // by account/region/name/digest
	signings map[string]signingAnswer
	links    int            // links handed out
	linkUses map[string]int // requests answered per link
}

// BlobFault says how a layer download misbehaves.
type BlobFault struct {
	// Status, when not 0, is answered instead of the bytes.
	Status int
	// Short sends only that many bytes of the range, then drops the
	// connection (the length promised is the full range's).
	Short int
	// Corrupt flips a byte of the answer, keeping its length.
	Corrupt bool
	// IgnoreRange answers 200 with the whole layer, as a server that does not
	// support ranges would.
	IgnoreRange bool
}

// Fault makes the next Times calls of Op fail with Err. AfterApply lets the
// call take effect first (an answer that never arrived).
type Fault struct {
	Op         string
	Times      int
	Err        error
	AfterApply bool
	// MoveTag and MoveTo make a PutImage that takes effect leave the tag MoveTag
	// naming the image MoveTo: someone else moved it right after the put.
	MoveTag, MoveTo string
}

type repository struct {
	account, region, name string
	immutable             bool
	blobs                 map[string][]byte
	images                map[string]storedImage // by digest
	tags                  map[string]string      // tag -> digest
	uploads               map[string]*upload
}

// scanAnswer is what DescribeImageScanFindings answers for one image digest.
type scanAnswer struct {
	pages []*ecr.DescribeImageScanFindingsOutput
	err   error
}

// signingAnswer is what DescribeImageSigningStatus answers for one image digest.
type signingAnswer struct {
	out *ecr.DescribeImageSigningStatusOutput
	err error
}

type storedImage struct {
	raw       []byte
	mediaType string
	pushed    time.Time
}

type upload struct {
	data []byte
}

// NewWorld returns an empty world.
func NewWorld() *World {
	return &World{PartSize: DefaultPartSize, repos: map[string]*repository{}, requests: map[string]int{}, linkUses: map[string]int{}}
}

// Close stops the download server.
func (w *World) Close() {
	if w.server != nil {
		w.server.Close()
	}
}

func key(account, region, name string) string { return account + "/" + region + "/" + name }

// AddRepository creates a repository.
func (w *World) AddRepository(account, region, name string, immutable bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.repos[key(account, region, name)] = &repository{
		account: account, region: region, name: name, immutable: immutable,
		blobs: map[string][]byte{}, images: map[string]storedImage{}, tags: map[string]string{}, uploads: map[string]*upload{},
	}
}

// RemoveRepository deletes a repository with everything in it.
func (w *World) RemoveRepository(account, region, name string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	delete(w.repos, key(account, region, name))
}

// Inject adds a fault.
func (w *World) Inject(f Fault) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.faults = append(w.faults, &f)
}

// Calls lists the API calls made so far, in order, as "Op account/region/repo".
func (w *World) Calls() []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return append([]string(nil), w.calls...)
}

// Count counts the calls of op made so far.
func (w *World) Count(op string) int {
	n := 0
	for _, call := range w.Calls() {
		if strings.HasPrefix(call, op+" ") {
			n++
		}
	}
	return n
}

// Digest is the digest of bytes, as a manifest or layer is named.
func Digest(data []byte) string {
	sum := sha256.Sum256(data)
	return "sha256:" + hex.EncodeToString(sum[:])
}

// PutLayer stores a layer directly, as if it had been pushed.
func (w *World) PutLayer(account, region, name string, data []byte) string {
	w.mu.Lock()
	defer w.mu.Unlock()
	repo := w.repos[key(account, region, name)]
	digest := Digest(data)
	repo.blobs[digest] = append([]byte(nil), data...)
	return digest
}

// PutManifest stores an image manifest or index directly, as if it had been
// pushed, under tags. Layers it names must be stored already.
func (w *World) PutManifest(account, region, name, mediaType string, raw []byte, tags ...string) string {
	w.mu.Lock()
	defer w.mu.Unlock()
	repo := w.repos[key(account, region, name)]
	digest := Digest(raw)
	repo.images[digest] = storedImage{raw: append([]byte(nil), raw...), mediaType: mediaType, pushed: time.Now()}
	for _, tag := range tags {
		repo.tags[tag] = digest
	}
	return digest
}

// Tag reports the digest a tag points at, "" if none.
func (w *World) Tag(account, region, name, tag string) string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.repos[key(account, region, name)].tags[tag]
}

// HasLayer says whether the repository holds the layer.
func (w *World) HasLayer(account, region, name, digest string) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	_, ok := w.repos[key(account, region, name)].blobs[digest]
	return ok
}

// HasImage says whether the repository holds the manifest.
func (w *World) HasImage(account, region, name, digest string) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	_, ok := w.repos[key(account, region, name)].images[digest]
	return ok
}

// Layers lists the layer digests the repository holds, sorted.
func (w *World) Layers(account, region, name string) []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	var digests []string
	for digest := range w.repos[key(account, region, name)].blobs {
		digests = append(digests, digest)
	}
	sort.Strings(digests)
	return digests
}

// Client is the ECR client of one account in one region.
type Client struct {
	w               *World
	account, region string
}

// Client returns the client that signs in to account in region.
func (w *World) Client(account, region string) *Client {
	return &Client{w: w, account: account, region: region}
}

func apiError(code, message string) error {
	return &smithy.GenericAPIError{Code: code, Message: message, Fault: smithy.FaultClient}
}

// begin records a call and finds the repository the account may use.
func (c *Client) begin(op string, registry *string, name *string) (*repository, *Fault, error) {
	c.w.mu.Lock()
	defer c.w.mu.Unlock()
	c.w.calls = append(c.w.calls, fmt.Sprintf("%s %s/%s/%s", op, c.account, c.region, aws.ToString(name)))
	var fault *Fault
	for _, f := range c.w.faults {
		if f.Op == op && f.Times > 0 {
			f.Times--
			fault = f
			break
		}
	}
	if fault != nil && !fault.AfterApply {
		return nil, nil, fault.Err
	}
	if registry != nil && *registry != c.account {
		return nil, nil, apiError("AccessDeniedException", "the account may use its own registry only")
	}
	repo, ok := c.w.repos[key(c.account, c.region, aws.ToString(name))]
	if !ok {
		return nil, nil, &ecrtypes.RepositoryNotFoundException{Message: aws.String("repository does not exist")}
	}
	return repo, fault, nil
}

// finish returns the error of a fault that lets the call take effect first.
func finish(fault *Fault, err error) error {
	if err == nil && fault != nil && fault.AfterApply {
		return fault.Err
	}
	return err
}

func (r *repository) find(id ecrtypes.ImageIdentifier) (string, bool) {
	switch {
	case id.ImageDigest != nil:
		_, ok := r.images[*id.ImageDigest]
		return *id.ImageDigest, ok
	case id.ImageTag != nil:
		digest, ok := r.tags[*id.ImageTag]
		return digest, ok
	}
	return "", false
}

func (r *repository) tagsOf(digest string) []string {
	var tags []string
	for tag, d := range r.tags {
		if d == digest {
			tags = append(tags, tag)
		}
	}
	sort.Strings(tags)
	return tags
}

// DescribeImages answers for the images asked for, or all of them.
func (c *Client) DescribeImages(_ context.Context, in *ecr.DescribeImagesInput, _ ...func(*ecr.Options)) (*ecr.DescribeImagesOutput, error) {
	repo, fault, err := c.begin("DescribeImages", in.RegistryId, in.RepositoryName)
	if err != nil {
		return nil, err
	}
	c.w.mu.Lock()
	defer c.w.mu.Unlock()
	detail := func(digest string) ecrtypes.ImageDetail {
		image := repo.images[digest]
		return ecrtypes.ImageDetail{
			ImageDigest: aws.String(digest), ImageTags: repo.tagsOf(digest), ImageSizeInBytes: aws.Int64(int64(len(image.raw))),
			ImageManifestMediaType: aws.String(image.mediaType), RegistryId: aws.String(repo.account), RepositoryName: aws.String(repo.name),
			ImagePushedAt: aws.Time(image.pushed),
		}
	}
	out := &ecr.DescribeImagesOutput{}
	if len(in.ImageIds) == 0 {
		for digest := range repo.images {
			out.ImageDetails = append(out.ImageDetails, detail(digest))
		}
		return out, finish(fault, nil)
	}
	for _, id := range in.ImageIds {
		digest, ok := repo.find(id)
		if !ok {
			return nil, &ecrtypes.ImageNotFoundException{Message: aws.String("the image does not exist")}
		}
		out.ImageDetails = append(out.ImageDetails, detail(digest))
	}
	return out, finish(fault, nil)
}

// BatchGetImage answers with the manifests asked for; those it does not have
// come back as failures, as ECR answers.
func (c *Client) BatchGetImage(_ context.Context, in *ecr.BatchGetImageInput, _ ...func(*ecr.Options)) (*ecr.BatchGetImageOutput, error) {
	repo, fault, err := c.begin("BatchGetImage", in.RegistryId, in.RepositoryName)
	if err != nil {
		return nil, err
	}
	c.w.mu.Lock()
	defer c.w.mu.Unlock()
	out := &ecr.BatchGetImageOutput{}
	for _, id := range in.ImageIds {
		id := id
		digest, ok := repo.find(id)
		if !ok {
			out.Failures = append(out.Failures, ecrtypes.ImageFailure{ImageId: &id, FailureCode: ecrtypes.ImageFailureCodeImageNotFound})
			continue
		}
		image := repo.images[digest]
		out.Images = append(out.Images, ecrtypes.Image{
			ImageId: &ecrtypes.ImageIdentifier{ImageDigest: aws.String(digest), ImageTag: id.ImageTag}, ImageManifest: aws.String(string(image.raw)),
			ImageManifestMediaType: aws.String(image.mediaType), RegistryId: aws.String(repo.account), RepositoryName: aws.String(repo.name),
		})
	}
	return out, finish(fault, nil)
}

// DescribeRepositories answers with the repository's tag mutability.
func (c *Client) DescribeRepositories(_ context.Context, in *ecr.DescribeRepositoriesInput, _ ...func(*ecr.Options)) (*ecr.DescribeRepositoriesOutput, error) {
	var name *string
	if len(in.RepositoryNames) == 1 {
		name = aws.String(in.RepositoryNames[0])
	}
	repo, fault, err := c.begin("DescribeRepositories", in.RegistryId, name)
	if err != nil {
		return nil, err
	}
	c.w.mu.Lock()
	defer c.w.mu.Unlock()
	mutability := ecrtypes.ImageTagMutabilityMutable
	if repo.immutable {
		mutability = ecrtypes.ImageTagMutabilityImmutable
	}
	return &ecr.DescribeRepositoriesOutput{Repositories: []ecrtypes.Repository{{
		RepositoryName: aws.String(repo.name), RegistryId: aws.String(repo.account), ImageTagMutability: mutability,
	}}}, finish(fault, nil)
}

// GetDownloadUrlForLayer answers with a link to the fake's own server.
func (c *Client) GetDownloadUrlForLayer(_ context.Context, in *ecr.GetDownloadUrlForLayerInput, _ ...func(*ecr.Options)) (*ecr.GetDownloadUrlForLayerOutput, error) {
	repo, fault, err := c.begin("GetDownloadUrlForLayer", in.RegistryId, in.RepositoryName)
	if err != nil {
		return nil, err
	}
	c.w.mu.Lock()
	defer c.w.mu.Unlock()
	digest := aws.ToString(in.LayerDigest)
	if _, ok := repo.blobs[digest]; !ok {
		return nil, &ecrtypes.LayersNotFoundException{Message: aws.String("the layer does not exist")}
	}
	c.w.startServerLocked()
	c.w.links++
	// The query is a stand-in for the signature of a presigned link: it must never be logged.
	link := fmt.Sprintf("%s/%s/%s/%s/%s?X-Amz-Signature=sig%d", c.w.server.URL, repo.account, repo.region, repo.name, digest, c.w.links)
	return &ecr.GetDownloadUrlForLayerOutput{DownloadUrl: aws.String(link), LayerDigest: aws.String(digest)}, finish(fault, nil)
}

// BatchCheckLayerAvailability says which of the layers the repository holds.
func (c *Client) BatchCheckLayerAvailability(_ context.Context, in *ecr.BatchCheckLayerAvailabilityInput, _ ...func(*ecr.Options)) (*ecr.BatchCheckLayerAvailabilityOutput, error) {
	repo, fault, err := c.begin("BatchCheckLayerAvailability", in.RegistryId, in.RepositoryName)
	if err != nil {
		return nil, err
	}
	c.w.mu.Lock()
	defer c.w.mu.Unlock()
	out := &ecr.BatchCheckLayerAvailabilityOutput{}
	for _, digest := range in.LayerDigests {
		if !strings.HasPrefix(digest, "sha256:") || len(digest) != 71 {
			out.Failures = append(out.Failures, ecrtypes.LayerFailure{LayerDigest: aws.String(digest), FailureCode: ecrtypes.LayerFailureCodeInvalidLayerDigest})
			continue
		}
		layer := ecrtypes.Layer{LayerDigest: aws.String(digest), LayerAvailability: ecrtypes.LayerAvailabilityUnavailable}
		if data, ok := repo.blobs[digest]; ok {
			layer.LayerAvailability = ecrtypes.LayerAvailabilityAvailable
			layer.LayerSize = aws.Int64(int64(len(data)))
		}
		out.Layers = append(out.Layers, layer)
	}
	return out, finish(fault, nil)
}

// InitiateLayerUpload starts an upload.
func (c *Client) InitiateLayerUpload(_ context.Context, in *ecr.InitiateLayerUploadInput, _ ...func(*ecr.Options)) (*ecr.InitiateLayerUploadOutput, error) {
	repo, fault, err := c.begin("InitiateLayerUpload", in.RegistryId, in.RepositoryName)
	if err != nil {
		return nil, err
	}
	c.w.mu.Lock()
	defer c.w.mu.Unlock()
	c.w.uploads++
	id := "upload-" + strconv.Itoa(c.w.uploads)
	repo.uploads[id] = &upload{}
	return &ecr.InitiateLayerUploadOutput{UploadId: aws.String(id), PartSize: aws.Int64(c.w.PartSize)}, finish(fault, nil)
}

// UploadLayerPart adds the next part. A part must start where the last ended
// and be as long as its byte range says, and no longer than the part size.
func (c *Client) UploadLayerPart(_ context.Context, in *ecr.UploadLayerPartInput, _ ...func(*ecr.Options)) (*ecr.UploadLayerPartOutput, error) {
	repo, fault, err := c.begin("UploadLayerPart", in.RegistryId, in.RepositoryName)
	if err != nil {
		return nil, err
	}
	c.w.mu.Lock()
	defer c.w.mu.Unlock()
	up, ok := repo.uploads[aws.ToString(in.UploadId)]
	if !ok {
		return nil, &ecrtypes.UploadNotFoundException{Message: aws.String("no such upload")}
	}
	first, last := aws.ToInt64(in.PartFirstByte), aws.ToInt64(in.PartLastByte)
	switch {
	case first != int64(len(up.data)):
		return nil, &ecrtypes.InvalidLayerPartException{
			Message: aws.String("the part does not start where the last one ended"), LastValidByteReceived: aws.Int64(int64(len(up.data)) - 1),
		}
	case last < first || last-first+1 != int64(len(in.LayerPartBlob)):
		return nil, &ecrtypes.InvalidLayerPartException{Message: aws.String("the byte range does not match the part"), LastValidByteReceived: aws.Int64(int64(len(up.data)) - 1)}
	case int64(len(in.LayerPartBlob)) > c.w.PartSize:
		return nil, apiError("InvalidParameterException", "the part is larger than the part size")
	}
	up.data = append(up.data, in.LayerPartBlob...)
	return &ecr.UploadLayerPartOutput{
		UploadId: in.UploadId, LastByteReceived: aws.Int64(int64(len(up.data)) - 1), RepositoryName: in.RepositoryName, RegistryId: aws.String(repo.account),
	}, finish(fault, nil)
}

// CompleteLayerUpload stores the layer when the digest is that of the bytes.
func (c *Client) CompleteLayerUpload(_ context.Context, in *ecr.CompleteLayerUploadInput, _ ...func(*ecr.Options)) (*ecr.CompleteLayerUploadOutput, error) {
	repo, fault, err := c.begin("CompleteLayerUpload", in.RegistryId, in.RepositoryName)
	if err != nil {
		return nil, err
	}
	c.w.mu.Lock()
	defer c.w.mu.Unlock()
	up, ok := repo.uploads[aws.ToString(in.UploadId)]
	if !ok {
		return nil, &ecrtypes.UploadNotFoundException{Message: aws.String("no such upload")}
	}
	if len(in.LayerDigests) != 1 {
		return nil, apiError("InvalidParameterException", "exactly one layer digest is expected")
	}
	digest := in.LayerDigests[0]
	switch {
	case len(up.data) == 0:
		return nil, &ecrtypes.EmptyUploadException{Message: aws.String("nothing was uploaded")}
	case Digest(up.data) != digest:
		return nil, &ecrtypes.InvalidLayerException{Message: aws.String("the digest does not match the uploaded bytes")}
	}
	if _, exists := repo.blobs[digest]; exists {
		delete(repo.uploads, aws.ToString(in.UploadId))
		return nil, &ecrtypes.LayerAlreadyExistsException{Message: aws.String("the layer already exists")}
	}
	repo.blobs[digest] = up.data
	delete(repo.uploads, aws.ToString(in.UploadId))
	return &ecr.CompleteLayerUploadOutput{
		LayerDigest: aws.String(digest), UploadId: in.UploadId, RepositoryName: in.RepositoryName, RegistryId: aws.String(repo.account),
	}, finish(fault, nil)
}

type manifestShape struct {
	MediaType string `json:"mediaType"`
	Config    *struct {
		Digest string `json:"digest"`
	} `json:"config"`
	Layers []struct {
		Digest string `json:"digest"`
	} `json:"layers"`
	Manifests []struct {
		Digest string `json:"digest"`
	} `json:"manifests"`
}

// PutImage stores a manifest. Every layer, and every image of an index, must be
// there already.
func (c *Client) PutImage(_ context.Context, in *ecr.PutImageInput, _ ...func(*ecr.Options)) (*ecr.PutImageOutput, error) {
	repo, fault, err := c.begin("PutImage", in.RegistryId, in.RepositoryName)
	if err != nil {
		return nil, err
	}
	c.w.mu.Lock()
	defer c.w.mu.Unlock()
	raw := []byte(aws.ToString(in.ImageManifest))
	digest := Digest(raw)
	if in.ImageDigest != nil && *in.ImageDigest != digest {
		return nil, &ecrtypes.ImageDigestDoesNotMatchException{Message: aws.String("the digest is not that of the manifest")}
	}
	var shape manifestShape
	if json.Unmarshal(raw, &shape) != nil {
		return nil, apiError("InvalidParameterException", "the manifest is not valid JSON")
	}
	mediaType := aws.ToString(in.ImageManifestMediaType)
	if mediaType == "" {
		mediaType = shape.MediaType
	}
	var missing []ecrtypes.ImageIdentifier
	if shape.Config != nil {
		for _, blob := range append([]string{shape.Config.Digest}, layerDigests(shape)...) {
			if _, ok := repo.blobs[blob]; !ok {
				missing = append(missing, ecrtypes.ImageIdentifier{ImageDigest: aws.String(blob)})
			}
		}
		if len(missing) > 0 {
			return nil, &ecrtypes.LayersNotFoundException{Message: aws.String(fmt.Sprintf("%d layers of the manifest are not in the repository", len(missing)))}
		}
	}
	for _, child := range shape.Manifests {
		if _, ok := repo.images[child.Digest]; !ok {
			return nil, &ecrtypes.ReferencedImagesNotFoundException{Message: aws.String("an image of the index is not in the repository")}
		}
	}
	tag := aws.ToString(in.ImageTag)
	if tag == "" {
		if _, exists := repo.images[digest]; exists {
			return nil, &ecrtypes.ImageAlreadyExistsException{Message: aws.String("the image already exists")}
		}
	} else if current, tagged := repo.tags[tag]; tagged {
		switch {
		case current == digest:
			return nil, &ecrtypes.ImageAlreadyExistsException{Message: aws.String("the image already exists with that tag")}
		case repo.immutable:
			return nil, &ecrtypes.ImageTagAlreadyExistsException{Message: aws.String("the tag is immutable and already points at another image")}
		}
	}
	if _, exists := repo.images[digest]; !exists {
		repo.images[digest] = storedImage{raw: raw, mediaType: mediaType, pushed: time.Now()}
	}
	if tag != "" {
		repo.tags[tag] = digest
	}
	if fault != nil && fault.MoveTag != "" {
		repo.tags[fault.MoveTag] = fault.MoveTo
	}
	return &ecr.PutImageOutput{Image: &ecrtypes.Image{
		ImageId:       &ecrtypes.ImageIdentifier{ImageDigest: aws.String(digest), ImageTag: in.ImageTag},
		ImageManifest: in.ImageManifest, RegistryId: aws.String(repo.account), RepositoryName: in.RepositoryName,
	}}, finish(fault, nil)
}

func layerDigests(shape manifestShape) []string {
	var digests []string
	for _, layer := range shape.Layers {
		digests = append(digests, layer.Digest)
	}
	return digests
}

func (w *World) startServerLocked() {
	if w.server != nil {
		return
	}
	w.server = httptest.NewTLSServer(http.HandlerFunc(w.serveBlob))
}

// serveBlob answers /<account>/<region>/<repository>/<digest> with the layer,
// honouring a Range header like S3 does.
func (w *World) serveBlob(rw http.ResponseWriter, r *http.Request) {
	trimmed := strings.TrimPrefix(r.URL.Path, "/")
	i := strings.LastIndex(trimmed, "/")
	if i < 0 {
		http.NotFound(rw, r)
		return
	}
	digest, rest := trimmed[i+1:], trimmed[:i]
	parts := strings.SplitN(rest, "/", 3)
	if len(parts) != 3 {
		http.NotFound(rw, r)
		return
	}
	w.mu.Lock()
	repo := w.repos[key(parts[0], parts[1], parts[2])]
	var data []byte
	if repo != nil {
		data = repo.blobs[digest]
	}
	w.requests[digest]++
	request := w.requests[digest]
	signature := r.URL.Query().Get("X-Amz-Signature")
	w.linkUses[signature]++
	expired := w.LinkLife > 0 && w.linkUses[signature] > w.LinkLife
	hook := w.BlobHook
	w.mu.Unlock()
	if data == nil {
		http.NotFound(rw, r)
		return
	}
	if expired {
		rw.WriteHeader(http.StatusForbidden)
		return
	}
	var fault BlobFault
	if hook != nil {
		fault = hook(digest, request)
	}
	if fault.Status != 0 {
		rw.WriteHeader(fault.Status)
		return
	}
	body, status := data, http.StatusOK
	header := r.Header.Get("Range")
	if header != "" && !fault.IgnoreRange {
		var first, last int64
		if _, err := fmt.Sscanf(header, "bytes=%d-%d", &first, &last); err != nil || first < 0 || first >= int64(len(data)) {
			rw.WriteHeader(http.StatusRequestedRangeNotSatisfiable)
			return
		}
		last = min(last, int64(len(data))-1)
		body, status = data[first:last+1], http.StatusPartialContent
		rw.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", first, last, len(data)))
	}
	body = append([]byte(nil), body...)
	if fault.Corrupt && len(body) > 0 {
		body[len(body)/2] ^= 0xff
	}
	rw.Header().Set("Content-Length", strconv.Itoa(len(body)))
	rw.WriteHeader(status)
	if fault.Short > 0 && fault.Short < len(body) {
		// Fewer bytes than promised: the server drops the connection.
		_, _ = rw.Write(body[:fault.Short])
		return
	}
	_, _ = bytes.NewReader(body).WriteTo(rw)
}

// IsCode reports whether err is an ECR error of the code.
func IsCode(err error, code string) bool {
	var api smithy.APIError
	return errors.As(err, &api) && api.ErrorCode() == code
}

// ImageManifest builds the manifest of an image whose config and layers hold
// the given bytes (they are not stored by this call).
func ImageManifest(mediaType string, config []byte, layers ...[]byte) []byte {
	descriptors := make([]string, len(layers))
	for i, layer := range layers {
		descriptors[i] = fmt.Sprintf(`{"mediaType":"application/vnd.docker.image.rootfs.diff.tar.gzip","size":%d,"digest":%q}`, len(layer), Digest(layer))
	}
	return []byte(fmt.Sprintf(`{"schemaVersion":2,"mediaType":%q,"config":{"mediaType":"application/vnd.docker.container.image.v1+json","size":%d,"digest":%q},"layers":[%s]}`,
		mediaType, len(config), Digest(config), strings.Join(descriptors, ",")))
}

// IndexManifest builds the manifest of an index of images.
func IndexManifest(mediaType string, children ...ChildImage) []byte {
	entries := make([]string, len(children))
	for i, child := range children {
		entries[i] = fmt.Sprintf(`{"mediaType":%q,"size":%d,"digest":%q}`, child.MediaType, child.Size, child.Digest)
	}
	return []byte(fmt.Sprintf(`{"schemaVersion":2,"mediaType":%q,"manifests":[%s]}`, mediaType, strings.Join(entries, ",")))
}

// ChildImage is one image of an index.
type ChildImage struct {
	MediaType, Digest string
	Size              int64
}

// PushImage stores an image: its config and layers, and its manifest under tags.
func (w *World) PushImage(account, region, name string, config []byte, layers [][]byte, tags ...string) (digest string, manifest []byte) {
	w.PutLayer(account, region, name, config)
	for _, layer := range layers {
		w.PutLayer(account, region, name, layer)
	}
	manifest = ImageManifest("application/vnd.docker.distribution.manifest.v2+json", config, layers...)
	return w.PutManifest(account, region, name, "application/vnd.docker.distribution.manifest.v2+json", manifest, tags...), manifest
}

// PushIndex stores an index of images that are stored already, under tags.
func (w *World) PushIndex(account, region, name string, children []ChildImage, tags ...string) (digest string, manifest []byte) {
	manifest = IndexManifest("application/vnd.docker.distribution.manifest.list.v2+json", children...)
	return w.PutManifest(account, region, name, "application/vnd.docker.distribution.manifest.list.v2+json", manifest, tags...), manifest
}

// HTTPClient is a client that trusts the download server of the world, which
// speaks https as ECR's links do.
func (w *World) HTTPClient() *http.Client {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.startServerLocked()
	return w.server.Client()
}

// BlobRequests is how many download requests the layer has had.
func (w *World) BlobRequests(digest string) int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.requests[digest]
}

func scanKey(account, region, name, digest string) string {
	return key(account, region, name) + "@" + digest
}

// SetScan sets the pages DescribeImageScanFindings answers for an image digest
// (page i is served for NextToken "page-i"; NextToken is set on all but the
// last). It replaces any earlier answer, so a test can move a scan from
// pending to complete between polls. With no pages the answer is cleared.
func (w *World) SetScan(account, region, repo, digest string, pages ...*ecr.DescribeImageScanFindingsOutput) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.scans == nil {
		w.scans = map[string]scanAnswer{}
	}
	if len(pages) == 0 {
		delete(w.scans, scanKey(account, region, repo, digest))
		return
	}
	w.scans[scanKey(account, region, repo, digest)] = scanAnswer{pages: pages}
}

// SetScanError makes DescribeImageScanFindings of the digest fail with err
// (nil clears it), replacing any earlier answer.
func (w *World) SetScanError(account, region, repo, digest string, err error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.scans == nil {
		w.scans = map[string]scanAnswer{}
	}
	if err == nil {
		delete(w.scans, scanKey(account, region, repo, digest))
		return
	}
	w.scans[scanKey(account, region, repo, digest)] = scanAnswer{err: err}
}

// DescribeImageScanFindings answers what SetScan or SetScanError set for the
// digest, and ScanNotFoundException when nothing was set.
func (c *Client) DescribeImageScanFindings(_ context.Context, in *ecr.DescribeImageScanFindingsInput, _ ...func(*ecr.Options)) (*ecr.DescribeImageScanFindingsOutput, error) {
	_, fault, err := c.begin("DescribeImageScanFindings", in.RegistryId, in.RepositoryName)
	if err != nil {
		return nil, err
	}
	c.w.mu.Lock()
	defer c.w.mu.Unlock()
	digest := ""
	if in.ImageId != nil {
		digest = aws.ToString(in.ImageId.ImageDigest)
	}
	answer, ok := c.w.scans[scanKey(c.account, c.region, aws.ToString(in.RepositoryName), digest)]
	if !ok {
		return nil, finish(fault, &ecrtypes.ScanNotFoundException{Message: aws.String("image scan does not exist for the image")})
	}
	if answer.err != nil {
		return nil, finish(fault, answer.err)
	}
	index := 0
	if token := aws.ToString(in.NextToken); token != "" {
		n, convErr := strconv.Atoi(strings.TrimPrefix(token, "page-"))
		if !strings.HasPrefix(token, "page-") || convErr != nil || n < 0 || n >= len(answer.pages) {
			return nil, finish(fault, apiError("InvalidParameterException", "the next token is not valid"))
		}
		index = n
	}
	page := *answer.pages[index]
	page.NextToken = nil
	if index < len(answer.pages)-1 {
		page.NextToken = aws.String("page-" + strconv.Itoa(index+1))
	}
	return &page, finish(fault, nil)
}

// SetSigning sets what DescribeImageSigningStatus answers for an image digest.
// It replaces any earlier answer; nil clears it, and the digest then answers an
// empty list.
func (w *World) SetSigning(account, region, repo, digest string, out *ecr.DescribeImageSigningStatusOutput) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.signings == nil {
		w.signings = map[string]signingAnswer{}
	}
	if out == nil {
		delete(w.signings, scanKey(account, region, repo, digest))
		return
	}
	w.signings[scanKey(account, region, repo, digest)] = signingAnswer{out: out}
}

// SetSigningError makes DescribeImageSigningStatus of the digest fail with err
// (nil clears it), replacing any earlier answer.
func (w *World) SetSigningError(account, region, repo, digest string, err error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.signings == nil {
		w.signings = map[string]signingAnswer{}
	}
	if err == nil {
		delete(w.signings, scanKey(account, region, repo, digest))
		return
	}
	w.signings[scanKey(account, region, repo, digest)] = signingAnswer{err: err}
}

// DescribeImageSigningStatus answers what SetSigning or SetSigningError set for
// the digest, and an empty SigningStatuses list when nothing was set.
func (c *Client) DescribeImageSigningStatus(_ context.Context, in *ecr.DescribeImageSigningStatusInput, _ ...func(*ecr.Options)) (*ecr.DescribeImageSigningStatusOutput, error) {
	_, fault, err := c.begin("DescribeImageSigningStatus", in.RegistryId, in.RepositoryName)
	if err != nil {
		return nil, err
	}
	c.w.mu.Lock()
	defer c.w.mu.Unlock()
	digest := ""
	if in.ImageId != nil {
		digest = aws.ToString(in.ImageId.ImageDigest)
	}
	answer, ok := c.w.signings[scanKey(c.account, c.region, aws.ToString(in.RepositoryName), digest)]
	if !ok {
		return &ecr.DescribeImageSigningStatusOutput{SigningStatuses: []ecrtypes.ImageSigningStatus{}}, finish(fault, nil)
	}
	if answer.err != nil {
		return nil, finish(fault, answer.err)
	}
	out := *answer.out
	return &out, finish(fault, nil)
}
