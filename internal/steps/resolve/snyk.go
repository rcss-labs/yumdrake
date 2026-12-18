package resolve

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/rcss-labs/yumdrake/internal/awsx"
	"github.com/rcss-labs/yumdrake/internal/ecrimage"
	"github.com/rcss-labs/yumdrake/internal/manifest"
	"github.com/rcss-labs/yumdrake/internal/snyk"
	"github.com/rcss-labs/yumdrake/internal/spec"
	"github.com/rcss-labs/yumdrake/internal/store"
)

// Check names of the snyk-check step; each is followed by " <step name>". The
// scan itself is the check "snyk <step name>".
const (
	checkSnykImage = "image readable"
	checkSnykScan  = "snyk"
)

// snykClient returns the client of the Snyk connection, or the text of the
// failed check that says why there is none.
func (s *serviceRun) snykClient(ctx context.Context) (snyk.API, string) {
	const noConnection = "the scan names snyk, but no Snyk connection is set up: add it in Admin, Snyk"
	if s.r.x.d.Snyk == nil {
		return nil, noConnection
	}
	api, err := s.r.x.d.Snyk(ctx)
	switch {
	case errors.Is(err, store.ErrNotFound):
		return nil, noConnection
	case err != nil:
		return nil, "could not read the Snyk connection"
	case api == nil:
		return nil, noConnection
	}
	return api, ""
}

// snykReadProblem is the text of a failed read of Snyk's findings. A refused
// or forbidden token names the place to fix it.
func snykReadProblem(err error) string {
	switch snyk.StatusOf(err) {
	case http.StatusUnauthorized:
		return "Snyk refused the token (expired or revoked?): check the connection in Admin, Snyk"
	case http.StatusForbidden:
		return "Snyk says the token is not allowed to read this: check its permissions and the organization in Admin, Snyk"
	}
	var apiErr *snyk.APIError
	if errors.As(err, &apiErr) {
		return "could not read Snyk: " + err.Error()
	}
	return ErrorDetail("snyk:Read", err)
}

// splitSnykImage splits <account>.dkr.ecr.<region>.amazonaws.com/<repo> and a
// tag or a digest. Exactly one of tag and digest is set.
func splitSnykImage(image string, options awsx.Options) (repository awsx.ECRRepoRef, tag, digest string, err error) {
	uri := image
	if at := strings.Index(image, "@"); at >= 0 {
		uri, digest = image[:at], image[at+1:]
	} else if colon := strings.LastIndex(image, ":"); colon > strings.LastIndex(image, "/") {
		uri, tag = image[:colon], image[colon+1:]
	}
	if tag == "" && digest == "" {
		return repository, "", "", fmt.Errorf("image %q names neither a tag nor a digest", image)
	}
	repository, err = awsx.ParseECRRepository(uri, options)
	return repository, tag, digest, err
}

// planSnykCheck pins the image a snyk-check step names and judges what Snyk
// says about it against the step's gate. The image must be in ECR: the tag is
// resolved to a digest now, and Snyk's findings are matched by the image's
// config digest. A refusal by the gate fails the check but not the plan.
func (s *serviceRun) planSnykCheck(ctx context.Context, step spec.Step, plan *manifest.StepPlan) {
	imageCheck := checkSnykImage + " " + step.Name
	failImage := func(detail string) {
		plan.Unreadable = true
		s.add(&s.sources, imageCheck, "failed", detail)
	}
	if plan.Scan == nil {
		failImage("the step has no scan gate")
		return
	}
	ref, tag, digest, err := splitSnykImage(step.Image, s.r.x.d.Options)
	if err != nil {
		failImage(err.Error())
		return
	}
	reference := tag
	if digest != "" {
		reference = digest
	}
	plan.SnykCheck = &manifest.SnykCheckPlan{Account: ref.Account, Region: ref.Region, Repository: ref.Name, Reference: reference}

	clients, err := s.r.clientsForAccount(ctx, ref.Account, ref.Region)
	if err != nil {
		failImage(ErrorDetail("sign-in", err))
		return
	}
	reader, ok := clients.PlanECR()
	if !ok {
		failImage("the ECR client cannot read manifests")
		return
	}
	repository := ecrimage.Repository{Account: ref.Account, Name: ref.Name}
	where := fmt.Sprintf("account %s, region %s", ref.Account, ref.Region)
	if tag != "" {
		var problem string
		digest, problem = s.tagDigest(ctx, reader, repository, tag, where)
		if problem != "" {
			failImage(problem)
			return
		}
		if digest == "" {
			failImage(fmt.Sprintf("no image with tag %s in repository %s (%s)", tag, ref.Name, where))
			return
		}
	}
	var image ecrimage.Image
	err = s.call(ctx, "ecr:BatchGetImage", ref.Name+"@"+digest, func(ctx context.Context) (callErr error) {
		image, callErr = ecrimage.Load(ctx, reader, repository, digest)
		return callErr
	})
	switch {
	case errors.Is(err, ecrimage.ErrImageNotFound):
		failImage(fmt.Sprintf("image %s is not in repository %s (%s)", digest, ref.Name, where))
		return
	case err != nil && ErrorCode(err) != "":
		failImage(ErrorDetail("ecr:BatchGetImage", err))
		return
	case err != nil:
		failImage(err.Error())
		return
	}
	plan.Digest, plan.Bytes = digest, image.Size()
	s.add(&s.sources, imageCheck, "passed", fmt.Sprintf("%s in %s (%s) is %s", reference, ref.Name, where, digest))
	s.planScanGate(ctx, checkSnykScan+" "+step.Name, "before the step passes", plan, clients, repository, image)
}
