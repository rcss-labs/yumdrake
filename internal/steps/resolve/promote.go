package resolve

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/ecr"
	ecrtypes "github.com/aws/aws-sdk-go-v2/service/ecr/types"

	"github.com/rcss-labs/yumdrake/internal/awsx"
	"github.com/rcss-labs/yumdrake/internal/ecrimage"
	"github.com/rcss-labs/yumdrake/internal/manifest"
	"github.com/rcss-labs/yumdrake/internal/spec"
)

// Check names of the ecr-promote action; each is followed by " <step name>".
const (
	checkPromoteSource = "source image readable"
	checkPromoteDest   = "destination ready"
)

// DefaultPromoteMaxBytes is the largest image a plan accepts unless the runner
// is set otherwise (YUMDRAKE_PROMOTE_MAX_BYTES): 10 GiB.
const DefaultPromoteMaxBytes int64 = 10 << 30

// Outcomes of a promote the plan shows.
const (
	PromoteCopy         = "copy"
	PromoteAlreadyThere = "already there"
)

// PlanECR returns the client's ECR side as an ecrimage.Reader: the call that
// reads manifests as well as describes images. *ecr.Client satisfies it.
func (c Clients) PlanECR() (ecrimage.Reader, bool) {
	api, ok := c.ECR.(ecrimage.Reader)
	return api, ok
}

// runValue is what {run} stands for in this resolution: the run's number, or for
// a job another job starts the token that its own number replaces when it is
// created (it has none yet).
func (r *resolution) runValue() string {
	if r.childRunToken != "" {
		return r.childRunToken
	}
	return strconv.FormatInt(r.run.ID, 10)
}

// placeholderValues are the values of the placeholders of this service's steps.
func (s *serviceRun) placeholderValues() map[string]string {
	environment := spec.Environment{Name: s.r.run.Environment, Label: s.r.run.Label, AWSAccount: s.r.run.AWSAccount}
	return spec.PlaceholderValuesWithInputs(environment, s.t.name, s.t.env.Vars, s.t.version, s.r.runValue(), s.r.inputs)
}

// promotedImage plans the ecr-promote step that brings the image of this
// service (see spec.Job.PromotionsFor) and returns its plan, whose Digest is
// the image the deploy uses. problem says why it cannot be used.
func (s *serviceRun) promotedImage(ctx context.Context) (step spec.Step, plan manifest.StepPlan, problem string) {
	if ref, err := awsx.ParseECRRepository(s.t.env.ECRRepository, s.r.x.d.Options); err == nil && s.region == "" {
		s.region = ref.Region
	}
	if len(s.t.promotions) > 1 {
		names := make([]string, len(s.t.promotions))
		for i, promotion := range s.t.promotions {
			names[i] = promotion.Name
		}
		return step, plan, "more than one ecr-promote step brings the image of this service (" + strings.Join(names, ", ") + "): the deploy would not know which to use"
	}
	step = s.t.promotions[0]
	expanded, err := step.Expand(s.placeholderValues())
	if err == nil {
		if problems := expanded.CheckExpanded(); len(problems) > 0 {
			err = errors.New(strings.Join(problems, "; "))
		}
	}
	if err != nil {
		return step, plan, fmt.Sprintf("the image comes from ecr-promote step %s, whose fields do not fill in: %v", step.Name, err)
	}
	plan = s.stepPlanOf(expanded)
	s.planPromote(ctx, expanded, &plan)
	if plan.Unreadable || plan.Digest == "" {
		return step, plan, fmt.Sprintf("the image comes from ecr-promote step %s, whose plan failed (see its checks)", step.Name)
	}
	return step, plan, ""
}

// checkPromotedImage is the image check of a service whose deploy needs an
// ecr-promote step: the image is not in the service's repository yet, so what
// is checked is what the promote will bring, and its pinned digest is the one
// the deploy uses.
func (s *serviceRun) checkPromotedImage(ctx context.Context) {
	step, plan, problem := s.promotedImage(ctx)
	if problem != "" {
		s.add(&s.core, checkImageExists, "failed", problem)
		return
	}
	s.svc.ImageDigest = plan.Digest
	s.add(&s.core, checkImageExists, "passed", fmt.Sprintf("tag %s will be promoted by step %s from %s (account %s, %s): %s", s.t.version, step.Name, plan.From, plan.FromAccount, plan.FromRegion, plan.Digest))
}

// planPromote reads the image the version tag names in the source repository,
// pins its digest, and says what the run will do in the service's repository.
// Planning a step twice gives the first answer: the deploy's image check and
// the step's own plan share it.
func (s *serviceRun) planPromote(ctx context.Context, step spec.Step, plan *manifest.StepPlan) {
	if done, ok := s.promoted[step.Name]; ok {
		*plan = done
		return
	}
	defer func() {
		if s.promoted == nil {
			s.promoted = map[string]manifest.StepPlan{}
		}
		s.promoted[step.Name] = *plan
	}()
	sourceCheck, destCheck := checkPromoteSource+" "+step.Name, checkPromoteDest+" "+step.Name
	failSource := func(detail string) {
		plan.Unreadable = true
		s.add(&s.sources, sourceCheck, "failed", detail)
	}
	failDest := func(detail string) {
		plan.Unreadable = true
		s.add(&s.dest, destCheck, "failed", detail)
	}
	dest, err := awsx.ParseECRRepository(s.t.env.ECRRepository, s.r.x.d.Options)
	if err != nil {
		failDest(err.Error())
		return
	}
	if s.region == "" {
		s.region = dest.Region
	}
	version := s.t.version
	if problem := step.PromoteProblem(s.r.run.AWSAccount, s.t.env.ECRRepository); problem != "" {
		failSource(problem)
		return
	}

	if step.Tag != "" && step.Tag == version {
		failDest(fmt.Sprintf("the extra tag cannot be the version (%s): the version tag is never moved", version))
		return
	}

	// The source: which image the version tag names, and how much it is.
	sourceClients, err := s.r.clientsForAccount(ctx, plan.FromAccount, plan.FromRegion)
	if err != nil {
		failSource(ErrorDetail("sign-in", err))
		return
	}
	reader, ok := sourceClients.PlanECR()
	if !ok {
		failSource("the ECR client cannot read manifests")
		return
	}
	source := ecrimage.Repository{Account: plan.FromAccount, Name: step.From}
	where := fmt.Sprintf("account %s, region %s", plan.FromAccount, plan.FromRegion)
	digest, problem := s.tagDigest(ctx, reader, source, version, where)
	if problem != "" {
		failSource(problem)
		return
	}
	if digest == "" {
		failSource(fmt.Sprintf("no image with tag %s in repository %s (%s)", version, step.From, where))
		return
	}
	var image ecrimage.Image
	err = s.call(ctx, "ecr:BatchGetImage", step.From+"@"+digest, func(ctx context.Context) (callErr error) {
		image, callErr = ecrimage.Load(ctx, reader, source, digest)
		return callErr
	})
	switch {
	case errors.Is(err, ecrimage.ErrImageNotFound):
		failSource(fmt.Sprintf("image %s is no longer in repository %s (%s)", digest, step.From, where))
		return
	case err != nil && ErrorCode(err) != "":
		failSource(ErrorDetail("ecr:BatchGetImage", err))
		return
	case err != nil:
		failSource(err.Error())
		return
	}
	limit := s.r.x.d.PromoteMaxBytes
	if limit <= 0 {
		limit = DefaultPromoteMaxBytes
	}
	if size := image.Size(); size > limit {
		failSource(fmt.Sprintf("the image is %d bytes, more than the %d bytes YUMDRAKE_PROMOTE_MAX_BYTES allows", size, limit))
		return
	}
	plan.Digest, plan.Bytes = digest, image.Size()
	kind := "one image"
	if image.Index() {
		kind = fmt.Sprintf("a list of %d images", len(image.Children))
	}
	s.add(&s.sources, sourceCheck, "passed", fmt.Sprintf("tag %s in %s (%s) is %s, %s, %d bytes", version, step.From, where, digest, kind, plan.Bytes))

	// The destination: the version tag must not name another image.
	destClients, err := s.r.clientsFor(ctx, dest.Region)
	if err != nil {
		plan.Digest, plan.Bytes = "", 0
		failDest(ErrorDetail("sign-in", err))
		return
	}
	destReader, ok := destClients.PlanECR()
	if !ok {
		plan.Digest, plan.Bytes = "", 0
		failDest("the ECR client cannot read the repository")
		return
	}
	target := ecrimage.Repository{Account: dest.Account, Name: dest.Name}
	destWhere := fmt.Sprintf("account %s, region %s", dest.Account, dest.Region)
	present, problem := s.tagDigest(ctx, destReader, target, version, destWhere)
	if problem != "" {
		plan.Digest, plan.Bytes = "", 0
		failDest(problem)
		return
	}
	if present != "" && present != digest {
		plan.Digest, plan.Bytes = "", 0
		failDest(fmt.Sprintf("tag %s in %s already points at a different image; a version is never overwritten", version, dest.Name))
		return
	}
	s.noteTagMutability(ctx, destReader, target, step.Name)
	extraThere := step.Tag == ""
	var extraNote string
	if step.Tag != "" {
		current, problem := s.tagDigest(ctx, destReader, target, step.Tag, destWhere)
		if problem != "" {
			plan.Digest, plan.Bytes = "", 0
			failDest(problem)
			return
		}
		switch {
		case current == digest:
			extraThere = true
			extraNote = fmt.Sprintf("; tag %s already points at it", step.Tag)
		case current != "":
			plan.TagWas = current
			extraNote = fmt.Sprintf("; tag %s will move from %s", step.Tag, current)
		default:
			extraNote = fmt.Sprintf("; tag %s will be put", step.Tag)
		}
	}
	if present == digest && extraThere {
		plan.Outcome = PromoteAlreadyThere
		s.add(&s.dest, destCheck, "passed", fmt.Sprintf("already there: tag %s in %s (%s) is %s; nothing will be copied%s", version, dest.Name, destWhere, digest, extraNote))
		return
	}
	plan.Outcome = PromoteCopy
	what := fmt.Sprintf("copy: %d bytes will be copied into %s (%s) as tag %s", plan.Bytes, dest.Name, destWhere, version)
	if present == digest {
		what = fmt.Sprintf("copy: the image is in %s (%s) under tag %s already", dest.Name, destWhere, version)
	}
	s.add(&s.dest, destCheck, "passed", what+extraNote+"; nothing is removed, and a copy is not restored")
}

// noteTagMutability tells, as a check of its own, that the destination's tags
// can be moved: ECR has no conditional put, so only immutable tags make it
// impossible for another writer to take the version tag between the last read
// and the put. A repository whose settings cannot be read is said so, and the
// plan goes on.
func (s *serviceRun) noteTagMutability(ctx context.Context, reader ecrimage.Reader, repository ecrimage.Repository, stepName string) {
	describer, ok := reader.(ecrimage.RepositoryReader)
	if !ok {
		return
	}
	name := "destination tags " + stepName
	var immutable bool
	err := s.call(ctx, "ecr:DescribeRepositories", repository.Name, func(ctx context.Context) (callErr error) {
		immutable, callErr = ecrimage.TagsImmutable(ctx, describer, repository)
		return callErr
	})
	switch {
	case err != nil:
		s.add(&s.dest, name, "passed", "could not read whether the tags of "+repository.Name+" are immutable ("+ErrorDetail("ecr:DescribeRepositories", err)+"); with mutable tags another writer could move the version tag between the last read and the put")
	case !immutable:
		s.add(&s.dest, name, "passed", "the tags of "+repository.Name+" are mutable: Yumdrake never overwrites the version tag knowingly and locks it against its own runs, but ECR has no conditional put, so another writer could move it just before the put. Use immutable tags for this repository to make that impossible")
	}
}

// tagDigest returns the digest a tag names in the repository, "" when the tag
// is not there. A non-empty problem is the text of a failed check.
func (s *serviceRun) tagDigest(ctx context.Context, reader ecrimage.Reader, repository ecrimage.Repository, tag, where string) (digest, problem string) {
	var out *ecr.DescribeImagesOutput
	err := s.call(ctx, "ecr:DescribeImages", repository.Name+":"+tag, func(ctx context.Context) (callErr error) {
		out, callErr = reader.DescribeImages(ctx, &ecr.DescribeImagesInput{
			RegistryId: aws.String(repository.Account), RepositoryName: aws.String(repository.Name),
			ImageIds: []ecrtypes.ImageIdentifier{{ImageTag: aws.String(tag)}},
		})
		return callErr
	})
	var noImage *ecrtypes.ImageNotFoundException
	var noRepository *ecrtypes.RepositoryNotFoundException
	switch {
	case errors.As(err, &noImage):
		return "", ""
	case errors.As(err, &noRepository):
		return "", fmt.Sprintf("repository %s does not exist in %s", repository.Name, where)
	case err != nil:
		return "", ErrorDetail("ecr:DescribeImages", err)
	}
	digests := map[string]bool{}
	for _, detail := range out.ImageDetails {
		if value := aws.ToString(detail.ImageDigest); value != "" {
			digests[value] = true
			digest = value
		}
	}
	if len(digests) > 1 {
		return "", fmt.Sprintf("tag %s in %s names %d different images", tag, repository.Name, len(digests))
	}
	return digest, ""
}
