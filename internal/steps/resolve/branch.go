package resolve

// BranchFor returns the env-file branch of a version: the version exactly as
// chosen ("dev" reads dev, "v2.213.0" reads v2.213.0, "1.4.2" reads 1.4.2).
// Nothing is added, since tags with and without a leading v are both common.
func BranchFor(version string) string {
	return version
}

// fallbackBranch is the branch an environment with the config fallback on
// reads when the version has no branch of its own.
const fallbackBranch = "dev"

// ChooseBranch applies the env-file branch rule. versionBranchExists says
// whether BranchFor(version) exists in the config repository; label is the
// environment's config_fallback setting (spec.Environment.UsesConfigFallback).
//
//   - The version branch exists: ok, fallback false and branch "" (the caller
//     keeps BranchFor(version); this function does not know the version).
//   - It is missing and the environment's config fallback is on: branch
//     "dev", fallback true, ok.
//   - It is missing and the config fallback is off: ok is false.
func ChooseBranch(versionBranchExists bool, configFallback bool) (branch string, fallback bool, ok bool) {
	switch {
	case versionBranchExists:
		return "", false, true
	case configFallback:
		return fallbackBranch, true, true
	default:
		return "", false, false
	}
}
