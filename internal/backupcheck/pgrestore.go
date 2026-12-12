package backupcheck

import "context"

// PgRestore restores with the PostgreSQL pg_restore program. Its major version
// must be at least the one of the pg_dump that wrote the archive.
type PgRestore struct {
	// Path is the program to run; "" means "pg_restore" looked up in PATH.
	Path string
}

// Restore implements Restorer.
func (p PgRestore) Restore(ctx context.Context, dumpPath, targetURL string) error {
	panic("not implemented: task T2")
}
