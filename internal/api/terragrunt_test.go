package api

import (
	"strings"
	"testing"

	"github.com/rcss-labs/yumdrake/internal/store"
)

func TestCheckTerragruntSettings(t *testing.T) {
	digest := "@sha256:" + strings.Repeat("a", 64)
	image := "ghcr.io/example/terragrunt" + digest
	other := "ghcr.io/example/tofu" + digest
	valid := func() store.TerragruntSettings {
		s := store.DefaultTerragruntSettings()
		s.Image = image
		s.OtherImages = []string{other}
		s.RunLocations = []string{"prod-eu", "staging"}
		return s
	}
	for name, tc := range map[string]struct {
		change func(*store.TerragruntSettings)
		want   string // "" for valid
	}{
		"valid":                     {func(*store.TerragruntSettings) {}, ""},
		"unset image is valid":      {func(s *store.TerragruntSettings) { s.Image = ""; s.OtherImages = nil }, ""},
		"image without a digest":    {func(s *store.TerragruntSettings) { s.Image = "ghcr.io/example/terragrunt:1.0" }, "image must be pinned by digest: repository@sha256:<64 hex characters>"},
		"image with a short digest": {func(s *store.TerragruntSettings) { s.Image = "ghcr.io/example/terragrunt@sha256:abc" }, "image must be pinned by digest: repository@sha256:<64 hex characters>"},
		"image with upper-case hex": {func(s *store.TerragruntSettings) {
			s.Image = "ghcr.io/example/terragrunt@sha256:" + strings.Repeat("A", 64)
		}, "image must be pinned by digest: repository@sha256:<64 hex characters>"},
		"image over 512 characters":    {func(s *store.TerragruntSettings) { s.Image = strings.Repeat("a", 490) + digest }, "image must be pinned by digest: repository@sha256:<64 hex characters>"},
		"too many other images":        {func(s *store.TerragruntSettings) { s.OtherImages = manyImages(21) }, "other_images may list at most 20 images"},
		"other image without digest":   {func(s *store.TerragruntSettings) { s.OtherImages = []string{"ghcr.io/example/tofu:1"} }, `other_images: "ghcr.io/example/tofu:1" must be pinned by digest`},
		"other images twice":           {func(s *store.TerragruntSettings) { s.OtherImages = []string{other, other} }, `other_images lists "` + other + `" twice`},
		"other image is the default":   {func(s *store.TerragruntSettings) { s.OtherImages = []string{image} }, `other_images lists the default image "` + image + `"`},
		"other images without image":   {func(s *store.TerragruntSettings) { s.Image = "" }, "set image before other_images"},
		"run location with upper case": {func(s *store.TerragruntSettings) { s.RunLocations = []string{"Prod"} }, `run_locations: "Prod" is not a run location name`},
		"run location with underscore": {func(s *store.TerragruntSettings) { s.RunLocations = []string{"prod_eu"} }, `run_locations: "prod_eu" is not a run location name`},
		"run locations twice":          {func(s *store.TerragruntSettings) { s.RunLocations = []string{"prod-eu", "prod-eu"} }, `run_locations lists "prod-eu" twice`},
		"too many run locations":       {func(s *store.TerragruntSettings) { s.RunLocations = manyNames(21) }, "run_locations may list at most 20 names"},
		"plan timeout too short":       {func(s *store.TerragruntSettings) { s.PlanTimeoutSeconds = 59 }, "plan_timeout_seconds must be between 60 and 21600"},
		"approval timeout too long":    {func(s *store.TerragruntSettings) { s.ApprovalTimeoutSeconds = 604801 }, "approval_timeout_seconds must be between 300 and 604800"},
		"apply timeout too long":       {func(s *store.TerragruntSettings) { s.ApplyTimeoutSeconds = 21601 }, "apply_timeout_seconds must be between 60 and 21600"},
		"parallelism zero":             {func(s *store.TerragruntSettings) { s.MaxParallelism = 0 }, "max_parallelism must be between 1 and 64"},
		"parallelism over 64":          {func(s *store.TerragruntSettings) { s.MaxParallelism = 65 }, "max_parallelism must be between 1 and 64"},
		"retention unknown":            {func(s *store.TerragruntSettings) { s.PlanRetention = "week" }, "plan_retention must be run or leg"},
	} {
		s := valid()
		tc.change(&s)
		if got := checkTerragruntSettings(s); got != tc.want {
			t.Errorf("%s: problem = %q, want %q", name, got, tc.want)
		}
	}
}

func manyImages(n int) []string {
	out := make([]string, n)
	for i := range out {
		out[i] = "ghcr.io/example/image" + string(rune('a'+i)) + "@sha256:" + strings.Repeat("b", 64)
	}
	return out
}

func manyNames(n int) []string {
	out := make([]string, n)
	for i := range out {
		out[i] = "loc-" + string(rune('a'+i))
	}
	return out
}
