package versions

import (
	"context"
	"fmt"
	"slices"
	"sort"
	"strings"

	"github.com/rcss-labs/yumdrake/internal/spec"
)

// configBranchLimit bounds the branches listed for one env-config repository.
const configBranchLimit = 500

// RepoBranches is the branches of one env-config repository. Unavailable is a
// fixed reason (never an error message) when they could not be listed;
// Branches is never nil.
type RepoBranches struct {
	Repo        string   `json:"repo"`
	Branches    []string `json:"branches"`
	Unavailable string   `json:"unavailable"`
}

// GroupConfigBranches lists the env-config repositories of one group.
type GroupConfigBranches struct {
	Group string         `json:"group"`
	Repos []RepoBranches `json:"repos"`
}

// JobConfigBranches is the env-config branches a person can choose in each
// group of a job that has env files.
type JobConfigBranches struct {
	Groups []GroupConfigBranches `json:"groups"`
}

// ConfigBranches lists, for each group of job that takes a version and whose
// services have env files in environment envName, the branches of the
// repositories those files are read from. A repository that cannot be listed
// carries the reason and does not fail the others. It fails only for an
// unknown environment.
func (s *Service) ConfigBranches(ctx context.Context, job spec.Job, inv spec.Inventory, envName string) (JobConfigBranches, error) {
	if _, ok := inv.Environment(envName); !ok {
		return JobConfigBranches{}, fmt.Errorf("%w: %q", ErrUnknownEnvironment, envName)
	}
	out := JobConfigBranches{Groups: []GroupConfigBranches{}}
	listed := map[string]RepoBranches{} // one listing per repository, shared by the groups
	for _, group := range job.Groups {
		if !job.GroupNeedsVersion(group.ID) {
			continue
		}
		seen := map[string]bool{}
		for _, name := range group.Services {
			for _, file := range inv.Services[name].Environments[envName].EnvFiles {
				owner, rest, _ := strings.Cut(file.Source, "/")
				repoName, _, _ := strings.Cut(rest, "/")
				if owner != "" && repoName != "" {
					seen[owner+"/"+repoName] = true
				}
			}
		}
		if len(seen) == 0 {
			continue
		}
		repos := make([]string, 0, len(seen))
		for repo := range seen {
			repos = append(repos, repo)
		}
		sort.Strings(repos)
		entry := GroupConfigBranches{Group: group.ID, Repos: make([]RepoBranches, 0, len(repos))}
		for _, repo := range repos {
			if _, done := listed[repo]; !done {
				listed[repo] = s.listConfigRepo(ctx, repo)
			}
			entry.Repos = append(entry.Repos, listed[repo])
		}
		out.Groups = append(out.Groups, entry)
	}
	return out, nil
}

// listConfigRepo lists every branch of repo, newest semantic version first.
func (s *Service) listConfigRepo(ctx context.Context, repo string) RepoBranches {
	result := RepoBranches{Repo: repo, Branches: []string{}}
	if s.cfg.GitHub == nil {
		result.Unavailable = "GitHub is not set up"
		return result
	}
	key := fmt.Sprintf("%sconfig-branches:%s", s.cfg.KeyPrefix, strings.ToLower(repo))
	if cached, ok := s.cacheGet(ctx, key); ok {
		result.Branches = tagsOfVersions(cached)
		return result
	}
	owner, _, _ := strings.Cut(repo, "/")
	client, err := s.cfg.GitHub(ctx, owner)
	if err != nil {
		result.Unavailable = err.Error() // the factory's fixed messages name the owner and no credential
		return result
	}
	found, err := ListBranches(ctx, client, repo, spec.VersionRule{Pattern: ".*", Sort: "semver"})
	if err != nil {
		result.Unavailable = branchesReason(err)
		return result
	}
	found = capConfigBranches(found, configBranchLimit)
	s.cacheSet(ctx, key, found)
	result.Branches = tagsOfVersions(found)
	return result
}

// capConfigBranches cuts a branch list (versions newest first, then the other
// names) to limit entries without losing the named branches such as dev or a
// hotfix: they all stay, and only the oldest versions are dropped. The order
// of the list is kept.
func capConfigBranches(list []Version, limit int) []Version {
	if len(list) <= limit {
		return list
	}
	named := 0
	for _, v := range list {
		if _, isVersion := parseSemver(v.Tag); !isVersion {
			named++
		}
	}
	room := max(limit-named, 0)
	kept := make([]Version, 0, limit)
	for _, v := range list {
		if _, isVersion := parseSemver(v.Tag); !isVersion {
			kept = append(kept, v)
		} else if room > 0 {
			kept = append(kept, v)
			room--
		}
	}
	return kept[:min(len(kept), limit)]
}

func tagsOfVersions(list []Version) []string {
	tags := make([]string, 0, len(list))
	for _, v := range list {
		tags = append(tags, v.Tag)
	}
	return slices.Clip(tags)
}
