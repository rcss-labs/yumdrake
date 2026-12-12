package backupcheck

import "context"

// ValidateScratch refuses a scratch database name that is not a plain
// lowercase identifier, that is a PostgreSQL system database (postgres,
// template0, template1), or that equals the database name of serverURL or of
// any live URL. An error here means ExitUsage.
func ValidateScratch(name, serverURL string, liveURLs []string) error {
	panic("not implemented: task T4")
}

// Run creates the scratch database, restores the dump into it, checks it and
// drops it again, even when a step fails or ctx is cancelled. Every outcome is
// in the report: it has no separate error.
func Run(ctx context.Context, opts Options) Report {
	panic("not implemented: task T4")
}
