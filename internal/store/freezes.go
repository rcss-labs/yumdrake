package store

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"
)

// Freeze blocks runs from starting. It names an environment and either every
// job in it (Jobs empty) or only the listed job ids, and is active from
// creation until ExpiresAt or until lifted.
type Freeze struct {
	ID                   int64
	Environment          string
	Jobs                 []string // job ids; empty means every job in the environment
	Reason               string
	CreatedBy            int64
	CreatedAt, ExpiresAt time.Time
	LiftedBy             *int64
	LiftedAt             *time.Time
}

const freezeColumns = `id, environment, jobs, reason, created_by, created_at, expires_at, lifted_by, lifted_at`

func scanFreeze(r rowScanner) (Freeze, error) {
	var f Freeze
	err := r.Scan(&f.ID, &f.Environment, &f.Jobs, &f.Reason, &f.CreatedBy, &f.CreatedAt, &f.ExpiresAt, &f.LiftedBy, &f.LiftedAt)
	return f, err
}

// CreateFreeze stores a freeze. ErrInvalid unless Environment is set (checked
// here and by a CHECK constraint); a zero CreatedAt means now.
func CreateFreeze(ctx context.Context, tx DBTX, f Freeze) (Freeze, error) {
	if f.Environment == "" {
		return Freeze{}, fmt.Errorf("create freeze: %w: an environment is required", ErrInvalid)
	}
	if f.Jobs == nil {
		f.Jobs = []string{}
	}
	var created any
	if !f.CreatedAt.IsZero() {
		created = dbTime(f.CreatedAt)
	}
	row := tx.QueryRow(ctx,
		`INSERT INTO freezes (environment, jobs, reason, created_by, created_at, expires_at)
		 VALUES ($1, $2, $3, $4, coalesce($5::timestamptz, now()), $6) RETURNING `+freezeColumns,
		f.Environment, f.Jobs, f.Reason, f.CreatedBy, created, dbTime(f.ExpiresAt))
	got, err := scanFreeze(row)
	if err != nil {
		return Freeze{}, fmt.Errorf("create freeze: %w", mapError(err))
	}
	return got, nil
}

// LiftFreeze ends a freeze early. ErrNotFound when there is no such freeze or
// it is not active any more (already lifted or expired as of at).
func LiftFreeze(ctx context.Context, tx DBTX, id, by int64, at time.Time) error {
	tag, err := tx.Exec(ctx,
		`UPDATE freezes SET lifted_by = $2, lifted_at = $3
		 WHERE id = $1 AND lifted_at IS NULL AND expires_at > $3`, id, by, dbTime(at))
	if err != nil {
		return fmt.Errorf("lift freeze: %w", mapError(err))
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("lift freeze: %w", ErrNotFound)
	}
	return nil
}

// RenameJobInFreezes makes the active freezes that name the job id from follow
// it to the id to, so renaming a job in its file does not lift a freeze scoped
// to it. A freeze that already lists the new id keeps it once. It returns the
// ids of the freezes it changed.
func RenameJobInFreezes(ctx context.Context, tx DBTX, from, to string, at time.Time) ([]int64, error) {
	rows, err := tx.Query(ctx,
		`UPDATE freezes SET jobs = CASE WHEN $2 = ANY(jobs) THEN array_remove(jobs, $1) ELSE array_replace(jobs, $1, $2) END
		 WHERE $1 = ANY(jobs) AND lifted_at IS NULL AND expires_at > $3 RETURNING id`, from, to, dbTime(at))
	if err != nil {
		return nil, fmt.Errorf("rename job in freezes: %w", mapError(err))
	}
	defer rows.Close()
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("rename job in freezes: %w", err)
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// GetFreeze returns the freeze with the id, whatever its state, or ErrNotFound.
func GetFreeze(ctx context.Context, db DBTX, id int64) (Freeze, error) {
	f, err := scanFreeze(db.QueryRow(ctx, "SELECT "+freezeColumns+" FROM freezes WHERE id = $1", id))
	if err != nil {
		return Freeze{}, fmt.Errorf("get freeze: %w", mapError(err))
	}
	return f, nil
}

// ActiveFreezes returns the freezes that are neither lifted nor expired at
// now, oldest first.
func ActiveFreezes(ctx context.Context, db DBTX, now time.Time) ([]Freeze, error) {
	return queryFreezes(ctx, db,
		"SELECT "+freezeColumns+" FROM freezes WHERE lifted_at IS NULL AND expires_at > $1 ORDER BY id", dbTime(now))
}

// ListFreezes returns freezes of every state, newest first. A limit below 1
// means 50; at most 500.
func ListFreezes(ctx context.Context, db DBTX, limit int) ([]Freeze, error) {
	if limit < 1 {
		limit = 50
	}
	if limit > 500 {
		limit = 500
	}
	return queryFreezes(ctx, db, "SELECT "+freezeColumns+" FROM freezes ORDER BY id DESC LIMIT $1", limit)
}

// FreezesBetween returns the freezes that applied at some moment in
// [from, to): made before to, and ended (lifted or expired, whichever came
// first) after from. Oldest made first, then by id; at most limit (below 1
// means 50, at most 500).
func FreezesBetween(ctx context.Context, db DBTX, from, to time.Time, limit int) ([]Freeze, error) {
	if limit < 1 {
		limit = 50
	}
	if limit > 500 {
		limit = 500
	}
	return queryFreezes(ctx, db,
		"SELECT "+freezeColumns+` FROM freezes
		 WHERE created_at < $2 AND LEAST(COALESCE(lifted_at, expires_at), expires_at) > $1
		 ORDER BY created_at, id LIMIT $3`,
		dbTime(from), dbTime(to), limit)
}

func queryFreezes(ctx context.Context, db DBTX, query string, args ...any) ([]Freeze, error) {
	rows, err := db.Query(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list freezes: %w", mapError(err))
	}
	defer rows.Close()
	freezes := []Freeze{}
	for rows.Next() {
		f, err := scanFreeze(rows)
		if err != nil {
			return nil, fmt.Errorf("list freezes: %w", mapError(err))
		}
		freezes = append(freezes, f)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list freezes: %w", mapError(err))
	}
	return freezes, nil
}

// freezeNotice is what a runner is told about a freeze: enough to word it, and
// no user ids.
type freezeNotice struct {
	Environment string    `json:"environment"`
	Jobs        []string  `json:"jobs"`
	Reason      string    `json:"reason"`
	ExpiresAt   time.Time `json:"expires_at"`
}

// FreezesInput encodes the freezes in force as a leg's Input.
func FreezesInput(active []Freeze) []byte {
	notices := make([]freezeNotice, 0, len(active))
	for _, f := range active {
		jobs := f.Jobs
		if jobs == nil {
			jobs = []string{}
		}
		notices = append(notices, freezeNotice{Environment: f.Environment, Jobs: jobs, Reason: f.Reason, ExpiresAt: f.ExpiresAt})
	}
	encoded, err := json.Marshal(struct {
		Freezes []freezeNotice `json:"freezes"`
	}{notices})
	if err != nil { // plain strings and a time cannot fail to encode
		panic(fmt.Sprintf("encode freezes: %v", err))
	}
	return encoded
}

// FreezesFromInput decodes what FreezesInput wrote. An empty input, or one
// without the field, means no freeze is known. Inputs written before job
// freezes may hold label freezes; those decode without an environment, so they
// never apply.
func FreezesFromInput(input []byte) ([]Freeze, error) {
	if len(input) == 0 {
		return nil, nil
	}
	var decoded struct {
		Freezes []freezeNotice `json:"freezes"`
	}
	if err := json.Unmarshal(input, &decoded); err != nil {
		return nil, fmt.Errorf("decode freezes: %w", err)
	}
	freezes := make([]Freeze, 0, len(decoded.Freezes))
	for _, n := range decoded.Freezes {
		freezes = append(freezes, Freeze{Environment: n.Environment, Jobs: n.Jobs, Reason: n.Reason, ExpiresAt: n.ExpiresAt})
	}
	return freezes, nil
}

// freezeTimeLayout is how a freeze's end is worded.
const freezeTimeLayout = "2006-01-02 15:04 UTC"

// Covers reports whether the freeze stops the run: same environment, and every
// job or the run's job among the listed ones.
func (f Freeze) Covers(run Run) bool {
	return f.Environment != "" && f.Environment == run.Environment &&
		(len(f.Jobs) == 0 || slices.Contains(f.Jobs, run.JobID))
}

// FrozenReason words the freeze that blocks a run, or "" when none does. When
// several apply it names the one that ends last (the lowest id on a tie), as
// that is the one the run has to wait for.
func FrozenReason(run Run, active []Freeze) string {
	var blocking *Freeze
	for i := range active {
		if active[i].Covers(run) && (blocking == nil || active[i].ExpiresAt.After(blocking.ExpiresAt)) {
			blocking = &active[i]
		}
	}
	if blocking == nil {
		return ""
	}
	reason := blocking.Reason
	if len(blocking.Jobs) > 0 {
		reason += " (" + strings.Join(blocking.Jobs, ", ") + ")"
	}
	return fmt.Sprintf("%s, until %s", reason, blocking.ExpiresAt.UTC().Format(freezeTimeLayout))
}
