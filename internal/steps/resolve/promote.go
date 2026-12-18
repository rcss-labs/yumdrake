package resolve

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/ecr"
	ecrtypes "github.com/aws/aws-sdk-go-v2/service/ecr/types"

	"github.com/rcss-labs/yumdrake/internal/awsx"
	"github.com/rcss-labs/yumdrake/internal/ecrimage"
	"github.com/rcss-labs/yumdrake/internal/ecrscan"
	"github.com/rcss-labs/yumdrake/internal/ecrsigning"
	"github.com/rcss-labs/yumdrake/internal/manifest"
	"github.com/rcss-labs/yumdrake/internal/scangate"
	"github.com/rcss-labs/yumdrake/internal/snykscan"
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

	// The extra regions are checked once the primary's checks pass; the scan is
	// read either way, so one run shows every reason it cannot go on.
	if s.planPromoteDestination(ctx, step, plan, digest, dest, destCheck) {
		for i := range plan.Regions {
			if !s.planPromoteRegion(ctx, step, plan, digest, dest, &plan.Regions[i]) {
				break
			}
		}
	}
	s.planPromoteSigning(ctx, step, plan, sourceClients, source, digest)
	s.planPromoteScan(ctx, step, plan, sourceClients, source, image)
}

// planPromoteDestination checks the primary destination: the version tag must
// not name another image. It reports whether the checks passed; a failure
// clears the digest and bytes and marks the plan unreadable.
func (s *serviceRun) planPromoteDestination(ctx context.Context, step spec.Step, plan *manifest.StepPlan, digest string, dest awsx.ECRRepoRef, destCheck string) (passed bool) {
	version := s.t.version
	failDest := func(detail string) {
		plan.Digest, plan.Bytes = "", 0
		plan.Unreadable = true
		s.add(&s.dest, destCheck, "failed", detail)
	}
	destClients, err := s.r.clientsFor(ctx, dest.Region)
	if err != nil {
		failDest(ErrorDetail("sign-in", err))
		return false
	}
	destReader, ok := destClients.PlanECR()
	if !ok {
		failDest("the ECR client cannot read the repository")
		return false
	}
	target := ecrimage.Repository{Account: dest.Account, Name: dest.Name}
	destWhere := fmt.Sprintf("account %s, region %s", dest.Account, dest.Region)
	present, problem := s.tagDigest(ctx, destReader, target, version, destWhere)
	if problem != "" {
		failDest(problem)
		return false
	}
	if present != "" && present != digest {
		failDest(fmt.Sprintf("tag %s in %s already points at a different image; a version is never overwritten", version, dest.Name))
		return false
	}
	s.noteTagMutability(ctx, destReader, target, step.Name)
	extraThere := step.Tag == ""
	var extraNote string
	if step.Tag != "" {
		current, problem := s.tagDigest(ctx, destReader, target, step.Tag, destWhere)
		if problem != "" {
			failDest(problem)
			return false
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
		return true
	}
	plan.Outcome = PromoteCopy
	what := fmt.Sprintf("copy: %d bytes will be copied into %s (%s) as tag %s", plan.Bytes, dest.Name, destWhere, version)
	if present == digest {
		what = fmt.Sprintf("copy: the image is in %s (%s) under tag %s already", dest.Name, destWhere, version)
	}
	s.add(&s.dest, destCheck, "passed", what+extraNote+"; nothing is removed, and a copy is not restored")
	return true
}

// missingRepository is the problem of a repository that is not there.
func missingRepository(name, where string) string {
	return fmt.Sprintf("repository %s does not exist in %s", name, where)
}

// planPromoteRegion checks one extra region the way the primary is checked: the
// version tag must not name another image there, and the extra tag is said
// where it moves from. It sets the region's Outcome and TagWas, and reports
// whether the checks passed; a failure clears the digest and bytes and marks
// the plan unreadable. The repository must exist: ecr-promote creates none.
func (s *serviceRun) planPromoteRegion(ctx context.Context, step spec.Step, plan *manifest.StepPlan, digest string, dest awsx.ECRRepoRef, region *manifest.PromoteRegion) (passed bool) {
	version := s.t.version
	destCheck := checkPromoteDest + " " + step.Name + " " + region.Region
	fail := func(detail string) bool {
		plan.Digest, plan.Bytes = "", 0
		plan.Unreadable = true
		s.add(&s.dest, destCheck, "failed", detail)
		return false
	}
	clients, err := s.r.clientsFor(ctx, region.Region)
	if err != nil {
		return fail(ErrorDetail("sign-in", err))
	}
	reader, ok := clients.PlanECR()
	if !ok {
		return fail("the ECR client cannot read the repository")
	}
	target := ecrimage.Repository{Account: dest.Account, Name: dest.Name}
	where := fmt.Sprintf("account %s, region %s", dest.Account, region.Region)
	present, problem := s.tagDigest(ctx, reader, target, version, where)
	if problem == missingRepository(dest.Name, where) {
		problem += ": create it, ecr-promote does not"
	}
	if problem != "" {
		return fail(problem)
	}
	if present != "" && present != digest {
		return fail(fmt.Sprintf("tag %s in %s already points at a different image (%s); a version is never overwritten", version, dest.Name, where))
	}
	s.noteTagMutability(ctx, reader, target, step.Name+" "+region.Region)
	extraThere := step.Tag == ""
	var extraNote string
	if step.Tag != "" {
		current, problem := s.tagDigest(ctx, reader, target, step.Tag, where)
		if problem != "" {
			return fail(problem)
		}
		switch {
		case current == digest:
			extraThere = true
			extraNote = fmt.Sprintf("; tag %s already points at it", step.Tag)
		case current != "":
			region.TagWas = current
			extraNote = fmt.Sprintf("; tag %s will move from %s", step.Tag, current)
		default:
			extraNote = fmt.Sprintf("; tag %s will be put", step.Tag)
		}
	}
	if present == digest && extraThere {
		region.Outcome = PromoteAlreadyThere
		s.add(&s.dest, destCheck, "passed", fmt.Sprintf("already there: tag %s in %s (%s) is %s; nothing will be copied%s", version, dest.Name, where, digest, extraNote))
		return true
	}
	region.Outcome = PromoteCopy
	what := fmt.Sprintf("copy: %d bytes will be copied into %s (%s) as tag %s", plan.Bytes, dest.Name, where, version)
	if present == digest {
		what = fmt.Sprintf("copy: the image is in %s (%s) under tag %s already", dest.Name, where, version)
	}
	s.add(&s.dest, destCheck, "passed", what+extraNote+"; nothing is removed, and a copy is not restored")
	return true
}

// planPromoteSigning reads ECR's managed-signing record of the pinned source
// digest for the step's profile, as one check. It is not a verification: it
// says what ECR's own signing did.
func (s *serviceRun) planPromoteSigning(ctx context.Context, step spec.Step, plan *manifest.StepPlan, sourceClients Clients, source ecrimage.Repository, digest string) {
	if plan.Signing == nil {
		return
	}
	name := "signature " + step.Name
	api, ok := sourceClients.ECR.(ecrsigning.API)
	if !ok {
		s.add(&s.sources, name, "failed", "the ECR client cannot read signing records")
		return
	}
	var seen manifest.SigningPlan
	err := s.call(ctx, "ecr:DescribeImageSigningStatus", source.Name+"@"+digest, func(ctx context.Context) (callErr error) {
		seen, callErr = ecrsigning.Read(ctx, api, source, digest, plan.Signing.Profile)
		return callErr
	})
	if err != nil {
		s.add(&s.sources, name, "failed", ErrorDetail("ecr:DescribeImageSigningStatus", err))
		return
	}
	plan.Signing.Status, plan.Signing.Reason = seen.Status, seen.Reason
	switch seen.Status {
	case manifest.SigningComplete:
		s.add(&s.sources, name, "passed", fmt.Sprintf("signed by %s (ECR managed signing record COMPLETE)", plan.Signing.Profile))
	case manifest.SigningPending:
		s.add(&s.sources, name, "passed", fmt.Sprintf("ECR is still signing %s; the leg waits up to %s", digest, plan.Signing.Wait))
	default:
		s.add(&s.sources, name, "failed", seen.Reason)
	}
}

// signingPlanOf pins a step's signed_by in a plan; Wait defaults.
func signingPlanOf(signedBy *spec.SignedBy) *manifest.SigningPlan {
	if signedBy == nil {
		return nil
	}
	wait := signedBy.Wait
	if wait == 0 {
		wait = spec.DefaultSigningWait
	}
	return &manifest.SigningPlan{Profile: signedBy.Profile, Wait: wait}
}

// planPromoteScan reads the findings of the pinned source image and judges
// them against the step's gate, as one check. A refusal by the gate fails the
// check but not the plan: the plan is readable, the gate says no.
func (s *serviceRun) planPromoteScan(ctx context.Context, step spec.Step, plan *manifest.StepPlan, sourceClients Clients, source ecrimage.Repository, image ecrimage.Image) {
	if plan.Scan == nil {
		return
	}
	s.planScanGate(ctx, "scan "+step.Name, "before the copy", plan, sourceClients, source, image)
}

// planScanGate reads the findings of the image from every source the plan's
// gate names, merges them, judges them against the gate and records the
// verdict in plan.Scan, all as one check called name. before says what the
// approval comes before ("before the copy"). A gate that names a source that
// cannot be read here (no Snyk connection) fails the check and makes the plan
// unreadable; a refusal by the gate fails the check only.
func (s *serviceRun) planScanGate(ctx context.Context, name, before string, plan *manifest.StepPlan, clients Clients, source ecrimage.Repository, image ecrimage.Image) {
	gate := plan.Scan.Gate
	sources := gate.SourcesOrDefault()
	var readers scangate.Readers
	// failedSource and failure are the raw error of the source that failed, so
	// its text is the one a single-source gate always had.
	var failedSource string
	var failure error
	if slices.Contains(sources, manifest.ScanSourceECR) {
		api, ok := clients.ECR.(ecrscan.API)
		if !ok {
			s.add(&s.sources, name, "failed", "the ECR client cannot read scan findings")
			return
		}
		readers.ECR = func(ctx context.Context, image ecrimage.Image) (manifest.ScanPlan, error) {
			read, err := ecrscan.ReadImage(ctx, api, source, image)
			if err != nil {
				failedSource, failure = manifest.ScanSourceECR, err
			}
			return read, err
		}
	}
	if slices.Contains(sources, manifest.ScanSourceSnyk) {
		api, problem := s.snykClient(ctx)
		if problem != "" {
			plan.Unreadable = true
			s.add(&s.sources, name, "failed", problem)
			return
		}
		readers.Snyk = func(ctx context.Context, image ecrimage.Image) (manifest.ScanPlan, error) {
			read, err := snykscan.Read(ctx, api, image)
			if err != nil {
				failedSource, failure = manifest.ScanSourceSnyk, err
			}
			return read, err
		}
	}
	operation := "scan:Read"
	if len(sources) == 1 && sources[0] == manifest.ScanSourceECR {
		operation = "ecr:DescribeImageScanFindings"
	}
	var seen manifest.ScanPlan
	err := s.call(ctx, operation, source.Name+"@"+image.Digest, func(ctx context.Context) (callErr error) {
		seen, callErr = scangate.Read(ctx, gate, readers, image)
		return callErr
	})
	if err != nil {
		if failedSource == manifest.ScanSourceSnyk {
			s.add(&s.sources, name, "failed", snykReadProblem(failure))
		} else if failure != nil {
			s.add(&s.sources, name, "failed", ErrorDetail("ecr:DescribeImageScanFindings", failure))
		} else {
			s.add(&s.sources, name, "failed", ErrorDetail(operation, err))
		}
		return
	}
	*plan.Scan = ecrscan.Judge(gate, seen)
	scan := *plan.Scan
	named := ""
	if len(sources) > 1 {
		named = "; sources: " + strings.Join(sources, ", ")
	}
	switch scan.Verdict {
	case manifest.ScanFail:
		s.add(&s.sources, name, "failed", scan.Reason)
	case manifest.ScanApprove:
		s.add(&s.sources, name, "passed", fmt.Sprintf("%s; %s, %s will be asked to approve (%s)", scan.Reason, before, approversPhrase(scan.Gate), approvalsPhrase(scan.Gate.Required)))
	case manifest.ScanWait:
		s.add(&s.sources, name, "passed", fmt.Sprintf("the scan of %s has not finished; the leg waits up to %s for it%s", image.Digest, scan.Gate.Wait, named))
	default:
		s.add(&s.sources, name, "passed", scan.Reason+countsPhrase(scan.Counts)+named)
	}
}

func approversPhrase(gate manifest.ScanGate) string {
	var who []string
	if gate.Approve != nil {
		for _, group := range gate.Approve.Groups {
			who = append(who, "group "+group)
		}
		who = append(who, gate.Approve.Users...)
	}
	return strings.Join(who, ", ")
}

func approvalsPhrase(required int) string {
	if required <= 1 {
		return "1 approval"
	}
	return fmt.Sprintf("%d approvals", required)
}

// countsPhrase lists the findings by severity, most severe first, as "; found
// 2 high, 1 low", or "" when there are none.
func countsPhrase(counts map[string]int) string {
	var parts []string
	for _, severity := range []string{"critical", "high", "medium", "low", "informational", "undefined", "untriaged"} {
		if n := counts[severity]; n > 0 {
			parts = append(parts, fmt.Sprintf("%d %s", n, severity))
		}
	}
	if len(parts) == 0 {
		return ""
	}
	return "; found " + strings.Join(parts, ", ")
}

// scanPlanOf pins a step's scan gate in a plan: Wait defaults, the approvers
// are copied.
func scanPlanOf(gate *spec.ScanGate) *manifest.ScanPlan {
	if gate == nil {
		return nil
	}
	pinned := manifest.ScanGate{
		FailOn: gate.FailOn, ApproveOn: gate.ApproveOn, Required: gate.Required,
		Wait: gate.Wait, AllowUnscanned: gate.AllowUnscanned, Sources: slices.Clone(gate.Sources),
	}
	if pinned.Wait == 0 {
		pinned.Wait = spec.DefaultScanWait
	}
	if gate.Approve != nil {
		pinned.Approve = &manifest.ScanApprover{Groups: gate.Approve.Groups, Users: gate.Approve.Users}
	}
	return &manifest.ScanPlan{Gate: pinned}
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
		return "", missingRepository(repository.Name, where)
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
