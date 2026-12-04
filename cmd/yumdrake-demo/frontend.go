package main

import (
	"archive/zip"
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/rcss-labs/yumdrake/test/awstest"
)

// The demo's frontend: a service "site" (platform/services/site.yaml) that is not an ECS service. Builds of a small
// static page sit in one bucket, one zip per version; an environment's page text comes from a TOML file next to
// them; the page is built in a one-off task (run-code), published to the environment's site bucket and its
// CloudFront distribution is invalidated. Names carry the stack's suffix, so with the demo's "demo" they are the
// ones platform/services/site.yaml and compose.demo.yaml write out.

// siteVersions are the builds the demo offers, oldest first.
var siteVersions = []string{"2.0.0", "2.1.0", "2.2.0"}

// siteBanners is the text each environment's page shows.
var siteBanners = map[string]string{
	"dev":  "Welcome from the dev site",
	"qa":   "Welcome from the QA site",
	"prod": "Welcome from the production site",
}

// siteAccents is the colour of each environment's page.
var siteAccents = map[string]string{"dev": "#1b7f5c", "qa": "#b45f06", "prod": "#a61e4d"}

// platformStack names what a run-code step and the run workspace need, in Yumdrake's own account.
type platformStack struct {
	Bucket, Cluster, LogGroup string
}

func platformNames(suffix string) platformStack {
	return platformStack{Bucket: "yd-ws-" + suffix, Cluster: "yd-run-" + suffix, LogGroup: "/yd/run-" + suffix}
}

func buildBucketName(suffix string) string { return "yd-build-" + suffix }

func siteBucketName(suffix, env string) string { return "yd-site-" + suffix + "-" + env }

func distributionComment(suffix, env string) string { return "yd-site-" + suffix + "-" + env }

// frontendStack is what seedFrontend created that the platform files must name.
type frontendStack struct {
	// DistributionIDs maps an environment's name to the id the emulator gave its distribution.
	DistributionIDs map[string]string
	// EdgeDistributionID is the id of the feature tests' distribution with two origins (see features.go).
	EdgeDistributionID string
	// Subnet and SecurityGroup are the ones of the platform account's default VPC, which the runner's run-code
	// steps start their one-off task in. The emulator generates their ids, so the runner is told them after seeding.
	Subnet, SecurityGroup string
}

// seedFrontend seeds the frontend's resources and returns the distribution ids. It is idempotent.
func seedFrontend(w *awstest.World, opts awstest.StackOptions) *frontendStack {
	stack := &frontendStack{DistributionIDs: map[string]string{}}
	platform := w.Account(opts.PlatformAccount)
	names := platformNames(opts.Suffix)
	platform.EnsureBucket(names.Bucket, false)
	platform.EnsureCluster(awstest.Region, names.Cluster)
	platform.EnsureLogGroup(awstest.Region, names.LogGroup)
	stack.Subnet, stack.SecurityGroup = platform.Subnet(awstest.Region), platform.SecurityGroup(awstest.Region)

	// The builds are in the first environment's account; the other accounts read them (versions.account, from_account).
	builds := w.Account(opts.Environments[0].Account)
	builds.EnsureBucket(buildBucketName(opts.Suffix), false)
	for _, version := range siteVersions {
		builds.EnsureObject(buildBucketName(opts.Suffix), "site/"+version+"/site.zip", siteArchive(version))
	}
	for _, env := range opts.Environments {
		builds.EnsureObject(buildBucketName(opts.Suffix), "config/"+env.Name+"/site.toml", []byte(siteConfig(env.Name)))
		account := w.Account(env.Account)
		account.EnsureBucket(siteBucketName(opts.Suffix, env.Name), false)
		stack.DistributionIDs[env.Name] = account.EnsureDistribution(distributionComment(opts.Suffix, env.Name))
	}
	return stack
}

// siteConfig is the config file of one environment.
func siteConfig(env string) string {
	return fmt.Sprintf("banner = %q\naccent = %q\n", siteBanners[env], siteAccents[env])
}

// siteArchive builds the zip of one version: a page template with the markers the build step fills in, and the
// assets. The text of the page differs per version, so a published page shows which build it came from.
func siteArchive(version string) []byte {
	files := []struct{ name, body string }{
		{"index.html.tmpl", `<!doctype html>
<html lang="en">
<head>
<meta charset="utf-8">
<title>Yumdrake demo site</title>
<link rel="stylesheet" href="assets/app.css">
</head>
<body style="border-top: 8px solid __ACCENT__">
<h1>Yumdrake demo site</h1>
<p id="banner">__BANNER__</p>
<p>Version <strong id="version">__VERSION__</strong> in <strong id="env">__ENV__</strong>.</p>
<p>` + releaseNote(version) + `</p>
<script src="assets/app.js"></script>
</body>
</html>
`},
		{"assets/app.css", "body { font-family: sans-serif; margin: 2rem; }\nh1 { font-size: 1.6rem; }\n"},
		{"assets/app.js", "document.title = document.title + ' (' + document.getElementById('env').textContent + ')';\n"},
	}
	var buffer bytes.Buffer
	archive := zip.NewWriter(&buffer)
	for _, file := range files {
		entry, err := archive.Create(file.name)
		if err != nil {
			panic(err) // writing to a buffer does not fail
		}
		_, _ = entry.Write([]byte(file.body))
	}
	if err := archive.Close(); err != nil {
		panic(err)
	}
	return buffer.Bytes()
}

func releaseNote(version string) string {
	switch version {
	case "2.0.0":
		return "First release of the demo site."
	case "2.1.0":
		return "Release 2.1.0 adds a coloured top border."
	default:
		return "Release " + version + " is the newest build."
	}
}

// platformFiles reads the sample platform directory the way the fake GitHub does, with every key of replace
// swapped for its value in the files that hold it (the demo's distribution ids are chosen by the emulator, so the
// files carry stand-ins).
func platformFiles(dir string, replace map[string]string) (map[string][]byte, error) {
	files := map[string][]byte{}
	err := filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		body, err := os.ReadFile(path) //nolint:gosec // the demo's own sample directory
		if err != nil {
			return err
		}
		for from, to := range replace {
			body = []byte(strings.ReplaceAll(string(body), from, to))
		}
		rel, err := filepath.Rel(dir, path)
		if err != nil {
			return err
		}
		files[filepath.ToSlash(rel)] = body
		return nil
	})
	return files, err
}

// runCodeSettings is the file the runner reads at start (compose.demo.yaml): the settings of run-code that name
// what the emulator generated. One KEY=value per line, the shell's own syntax.
func runCodeSettings(stack *frontendStack) string {
	return "YUMDRAKE_RUN_CODE_SUBNETS=" + stack.Subnet + "\nYUMDRAKE_RUN_CODE_SECURITY_GROUPS=" + stack.SecurityGroup + "\n"
}

var (
	subnetIDPattern        = regexp.MustCompile(`^subnet-[A-Za-z0-9-]+$`)
	securityGroupIDPattern = regexp.MustCompile(`^sg-[A-Za-z0-9-]+$`)
)

// writeRunCodeSettings writes runCodeSettings to path, whole or not at all, so a runner never reads half of it.
func writeRunCodeSettings(path string, stack *frontendStack) error {
	// The runner's shell sources the file, so only plain ids may reach it.
	if !subnetIDPattern.MatchString(stack.Subnet) {
		return fmt.Errorf("the local AWS gave the run-code subnet %q, which is not a subnet id", stack.Subnet)
	}
	if !securityGroupIDPattern.MatchString(stack.SecurityGroup) {
		return fmt.Errorf("the local AWS gave the run-code security group %q, which is not a security group id", stack.SecurityGroup)
	}
	temporary := path + ".tmp"
	if err := os.WriteFile(temporary, []byte(runCodeSettings(stack)), 0o644); err != nil { //nolint:gosec // public demo ids, read by the runner's user
		return err
	}
	return os.Rename(temporary, path)
}

// distributionStandIn is the id the sample service file writes for an environment's distribution until the
// emulator's real one is known.
func distributionStandIn(env string) string { return "EDEMO" + strings.ToUpper(env) + "SITE" }
