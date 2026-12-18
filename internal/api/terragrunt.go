package api

import (
	"context"
	"fmt"
	"net/http"
	"regexp"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/rcss-labs/yumdrake/internal/audit"
	"github.com/rcss-labs/yumdrake/internal/auth"
	"github.com/rcss-labs/yumdrake/internal/store"
)

const (
	maxTerragruntImageLength = 512
	maxTerragruntImages      = 20
	maxRunLocations          = 20
)

var (
	digestImagePattern = regexp.MustCompile(`^[a-z0-9][a-z0-9._/:-]*@sha256:[0-9a-f]{64}$`)
	runLocationPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)
	messageImageDigest = "image must be pinned by digest: repository@sha256:<64 hex characters>"
)

func (s *server) terragruntRoutes() []routeDef {
	return []routeDef{
		{"GET /api/v1/settings/terragrunt", auth.ManageConnections, s.getTerragrunt},
		{"PUT /api/v1/settings/terragrunt", auth.ManageConnections, s.putTerragrunt},
	}
}

func (s *server) getTerragrunt(w http.ResponseWriter, r *http.Request) {
	settings, err := store.LoadTerragruntSettings(r.Context(), s.Pool)
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, settings)
}

// validDigestImage says whether image is repository@sha256:<64 hex>, at most 512 characters.
func validDigestImage(image string) bool {
	return len(image) <= maxTerragruntImageLength && digestImagePattern.MatchString(image)
}

// checkTerragruntSettings returns what is wrong with trimmed settings, or "" when
// they may be stored.
func checkTerragruntSettings(s store.TerragruntSettings) string {
	if s.Image != "" && !validDigestImage(s.Image) {
		return messageImageDigest
	}
	if len(s.OtherImages) > maxTerragruntImages {
		return fmt.Sprintf("other_images may list at most %d images", maxTerragruntImages)
	}
	if len(s.OtherImages) > 0 && s.Image == "" {
		return "set image before other_images"
	}
	seen := map[string]bool{}
	for _, other := range s.OtherImages {
		switch {
		case !validDigestImage(other):
			return fmt.Sprintf("other_images: %q must be pinned by digest", other)
		case seen[other]:
			return fmt.Sprintf("other_images lists %q twice", other)
		case other == s.Image:
			return fmt.Sprintf("other_images lists the default image %q", other)
		}
		seen[other] = true
	}
	if len(s.RunLocations) > maxRunLocations {
		return fmt.Sprintf("run_locations may list at most %d names", maxRunLocations)
	}
	seen = map[string]bool{}
	for _, location := range s.RunLocations {
		switch {
		case !runLocationPattern.MatchString(location):
			return fmt.Sprintf("run_locations: %q is not a run location name", location)
		case seen[location]:
			return fmt.Sprintf("run_locations lists %q twice", location)
		}
		seen[location] = true
	}
	switch {
	case s.PlanTimeoutSeconds < 60 || s.PlanTimeoutSeconds > 21600:
		return "plan_timeout_seconds must be between 60 and 21600"
	case s.ApprovalTimeoutSeconds < 300 || s.ApprovalTimeoutSeconds > 604800:
		return "approval_timeout_seconds must be between 300 and 604800"
	case s.ApplyTimeoutSeconds < 60 || s.ApplyTimeoutSeconds > 21600:
		return "apply_timeout_seconds must be between 60 and 21600"
	case s.MaxParallelism < 1 || s.MaxParallelism > 64:
		return "max_parallelism must be between 1 and 64"
	case s.PlanRetention != store.RetentionRun && s.PlanRetention != store.RetentionLeg:
		return "plan_retention must be run or leg"
	}
	return ""
}

func trimTerragruntSettings(s *store.TerragruntSettings) {
	s.Image = strings.TrimSpace(s.Image)
	for i, other := range s.OtherImages {
		s.OtherImages[i] = strings.TrimSpace(other)
	}
	for i, location := range s.RunLocations {
		s.RunLocations[i] = strings.TrimSpace(location)
	}
	s.PlanRetention = strings.TrimSpace(s.PlanRetention)
}

func (s *server) putTerragrunt(w http.ResponseWriter, r *http.Request) {
	var req store.TerragruntSettings
	if !decodeBody(w, r, &req) {
		return
	}
	trimTerragruntSettings(&req)
	if problem := checkTerragruntSettings(req); problem != "" {
		invalid(w, problem)
		return
	}
	principal, _ := PrincipalFrom(r.Context())
	err := s.auditedWrite(r, func(ctx context.Context, tx pgx.Tx) (audit.Event, error) {
		if err := store.SaveTerragruntSettings(ctx, tx, req, principal.Name); err != nil {
			return audit.Event{}, err
		}
		return audit.Event{
			Action: "settings.terragrunt.update", TargetType: "settings", TargetID: "terragrunt",
			Detail: map[string]any{
				"image": req.Image, "other_images": req.OtherImages, "run_locations": req.RunLocations,
				"plan_timeout_seconds": req.PlanTimeoutSeconds, "approval_timeout_seconds": req.ApprovalTimeoutSeconds,
				"apply_timeout_seconds": req.ApplyTimeoutSeconds, "max_parallelism": req.MaxParallelism,
				"plan_retention": req.PlanRetention,
			},
		}, nil
	})
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	s.getTerragrunt(w, r)
}
