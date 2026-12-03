package versions

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/rcss-labs/yumdrake/internal/github"
	"github.com/rcss-labs/yumdrake/internal/spec"
)

// Branches is the part of the GitHub client that listing versions from a
// repository uses. *github.Client satisfies it.
type Branches interface {
	ListBranches(ctx context.Context, repo string) ([]string, error)
}

// ListBranches returns the versions a GitHub repository offers: its branch
// names that match rule.Pattern. Names that read as semantic versions come
// first, newest first; the others follow, ordered by name. At most rule.Limit
// are returned. Sorting by push time is refused: a branch list has none.
func ListBranches(ctx context.Context, client Branches, repo string, rule spec.VersionRule) ([]Version, error) {
	if rule.Sort == "pushed" {
		return nil, errors.New("versions.sort: pushed cannot be used with a GitHub repository")
	}
	pattern, err := regexp.Compile(rule.Pattern)
	if err != nil {
		return nil, fmt.Errorf("version pattern %q: %w", rule.Pattern, err)
	}
	names, err := client.ListBranches(ctx, repo)
	if err != nil {
		return nil, err
	}
	found := []Version{}
	for _, name := range names {
		if pattern.MatchString(name) {
			found = append(found, Version{Tag: name})
		}
	}
	slices.SortFunc(found, func(a, b Version) int {
		return cmp.Or(CompareSemver(b.Tag, a.Tag), strings.Compare(a.Tag, b.Tag))
	})
	if rule.Limit > 0 && len(found) > rule.Limit {
		found = found[:rule.Limit]
	}
	return found, nil
}

// branchesReason is what the version list shows for a repository that could
// not be listed: a fixed text, never the error's own message.
func branchesReason(err error) string {
	var limited *github.RateLimitError
	switch {
	case errors.Is(err, github.ErrNotFound):
		return "repository not found, or the GitHub connection cannot read it"
	case errors.As(err, &limited):
		return "GitHub rate limit reached"
	case errors.Is(err, context.DeadlineExceeded):
		return "Timeout"
	default:
		return "RequestFailed"
	}
}

// listFromBranches lists the versions of a service whose versions.from is
// github://owner/repo, through the GitHub connection of the owner.
func (s *Service) listFromBranches(ctx context.Context, service spec.Service, repo string) listing {
	if s.cfg.GitHub == nil {
		return listing{reason: "GitHub is not set up"}
	}
	key := branchesCacheKey(s.cfg.KeyPrefix, repo, service.Versions)
	if cached, ok := s.cacheGet(ctx, key); ok {
		return listing{versions: cached}
	}
	owner, _, _ := strings.Cut(repo, "/")
	client, err := s.cfg.GitHub(ctx, owner)
	if err != nil {
		// The factory's errors are fixed messages that name the owner and no credential.
		return listing{reason: err.Error()}
	}
	found, err := ListBranches(ctx, client, repo, service.Versions)
	if err != nil {
		return listing{reason: branchesReason(err)}
	}
	s.cacheSet(ctx, key, found)
	return listing{versions: found}
}

func branchesCacheKey(prefix, repo string, rule spec.VersionRule) string {
	return fmt.Sprintf("%sversions-github:%s:%s", prefix, strings.ToLower(repo), ruleHash(rule))
}
