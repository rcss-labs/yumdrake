package main

import (
	"fmt"

	"github.com/rcss-labs/yumdrake/test/awstest"
	"github.com/rcss-labs/yumdrake/test/e2e/fakegithub"
)

const (
	// demoGitHubToken is the bearer token of the fake GitHub. It is PUBLIC and opens nothing real.
	demoGitHubToken = "yumdrake-demo-fake-github-token" //nolint:gosec // token of the fake GitHub only
	demoOwner       = "demo-org"
	// demoRepo holds the inventory and the jobs; demoConfigRepo the env files of every environment.
	demoRepo       = demoOwner + "/platform"
	demoConfigRepo = demoOwner + "/config"
	// demoAppRepo has a workflow and a few files for the feature tests.
	demoAppRepo = demoOwner + "/app"
	demoBranch  = "main"
	// demoMainCommit is the head of main; the inventory is active when it is the active commit. Change it whenever
	// the sample files change: Yumdrake reads a commit once, so a demo that has already run picks up new files only
	// under a new commit id.
	demoMainCommit = "1111111111111111111111111111111111111113"
	// demoFeaturesCommit is the head of main when the features overlay adds the feature-test material (the same rule).
	demoFeaturesCommit = "1111111111111111111111111111111111111122"
)

// The env files of the config repository. The running version (the one the seeded services run and the
// destination buckets hold) has the old files; the newer versions have new ones, so a deployment shows a
// changed file and its keys. The values are made up.
var (
	configNewWebEnv = []byte("API_KEY=demo-new-key\nLOG_LEVEL=info\nNEW_FLAG=1\n")
	configNewAPIEnv = []byte("PORT=8080\nDB_PASSWORD=demo-db-password\n")
	configDevWebEnv = []byte("API_KEY=demo-dev-key\nLOG_LEVEL=debug\n")
)

// newDemoGitHub builds the fake GitHub (not listening: serve its Handler): the config repository with a branch for
// every version and one for dev. The platform repository is not served yet: its files name the distributions by
// stand-in ids until the emulator's real ones are known, and an orchestrator that is already polling would read
// (once, for that commit) the files with the stand-ins. publishPlatform adds it.
func newDemoGitHub(features bool) (*fakegithub.Server, error) {
	gh := fakegithub.NewUnstarted(demoGitHubToken)
	gh.ProtectAllBranches(true) // so a non-admin can register the demo's jobs

	files := func(web, api []byte) map[string][]byte {
		out := map[string][]byte{}
		for _, env := range demoEnvironments {
			out["envs/"+env.Name+"/web.env"] = web
			out["envs/"+env.Name+"/api.env"] = api
		}
		return out
	}
	gh.AddCommit(demoConfigRepo, "c0nf1g-dev", files(configDevWebEnv, configNewAPIEnv))
	gh.SetHead(demoConfigRepo, "dev", "c0nf1g-dev")
	gh.AddCommit(demoConfigRepo, "c0nf1g-v1", files(awstest.DestinationWebEnv, awstest.DestinationAPIEnv))
	gh.SetHead(demoConfigRepo, "v"+awstest.RunningVersion, "c0nf1g-v1")
	for i, version := range []string{awstest.NewVersion, awstest.CrashVersion} {
		sha := fmt.Sprintf("c0nf1g-v%d", i+2)
		gh.AddCommit(demoConfigRepo, sha, files(configNewWebEnv, configNewAPIEnv))
		gh.SetHead(demoConfigRepo, "v"+version, sha)
	}
	if !features {
		return gh, nil
	}
	// The repository the feature tests' git-checkout and github-workflow steps read (see platform/jobs/features).
	gh.AddCommit(demoAppRepo, "a99c0ffee000000000000000000000000000a001", map[string][]byte{
		"README.md":                   []byte("The demo app.\n"),
		"src/hello.txt":               []byte("hello from the demo app, commit one\n"),
		".github/workflows/smoke.yml": []byte("name: smoke\non:\n  workflow_dispatch:\n    inputs:\n      outcome:\n        description: success or failure\n        required: false\njobs:\n  smoke:\n    runs-on: ubuntu-latest\n    steps:\n      - run: echo smoke\n"),
	})
	gh.SetHead(demoAppRepo, "main", "a99c0ffee000000000000000000000000000a001")
	return gh, nil
}

// publishPlatform serves the sample data in dataDir as the platform repository's main branch, with the stand-in ids
// of the distributions replaced by the ones the emulator gave.
func publishPlatform(gh *fakegithub.Server, dataDir string, frontend *frontendStack, features bool) error {
	replace := map[string]string{}
	for env, id := range frontend.DistributionIDs {
		replace[distributionStandIn(env)] = id
	}
	if features {
		replace[edgeStandIn] = frontend.EdgeDistributionID
	}
	files, err := platformFiles(dataDir, replace)
	if err != nil {
		return fmt.Errorf("read the sample platform files: %w", err)
	}
	if !features {
		for path := range files {
			if featureOnly(path) {
				delete(files, path)
			}
		}
	}
	gh.AddCommit(demoRepo, demoCommit(features), files)
	gh.SetHead(demoRepo, demoBranch, demoCommit(features))
	return nil
}
