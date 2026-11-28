package cache

// The Valkey ACL rules of each service. Deployment files (Compose and
// Terraform) copy these strings, and a test keeps the copies equal, so change
// them here first and keep them stable.
//
// Both lists are meant for ACL SETUSER <name> on ><password> <rules...>.
// prefix is the configured key prefix (YUMDRAKE_VALKEY_KEY_PREFIX) and may be
// empty.

// OrchestratorACLRules gives the orchestrator every command except the admin
// and dangerous categories (ACL, CONFIG, FLUSHALL, SHUTDOWN, KEYS and the
// like, which the service never uses), and only on keys and channels that
// start with prefix.
func OrchestratorACLRules(prefix string) []string {
	return []string{
		"resetkeys",
		"resetchannels",
		"~" + prefix + "*",
		"&" + prefix + "*",
		"+@all",
		"-@admin",
		"-@dangerous",
	}
}

// RunnerACLRules lets the runner do nothing but wake-ups: no keys, the
// channels prefix+"wake:*" only, and the commands subscribe, unsubscribe,
// publish and ping. The client library's connect-time commands that this
// excludes (client-side caching, client info) are switched off in Open, so
// the rules need no widening.
func RunnerACLRules(prefix string) []string {
	return []string{
		"resetkeys",
		"resetchannels",
		"-@all",
		"&" + prefix + "wake:*",
		"+subscribe",
		"+unsubscribe",
		"+publish",
		"+ping",
	}
}
