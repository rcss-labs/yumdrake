package engine

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/rcss-labs/yumdrake/internal/store"
)

func TestIsTransientSaysWhichDatabaseFailuresAreWorthTryingAgain(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want bool
	}{
		{"deadlock (class 40)", &pgconn.PgError{Code: "40P01"}, true},
		{"serialization failure (class 40)", &pgconn.PgError{Code: "40001"}, true},
		{"lost connection (class 08)", &pgconn.PgError{Code: "08006"}, true},
		{"shutdown (class 57)", &pgconn.PgError{Code: "57P01"}, true},
		{"lock not available", &pgconn.PgError{Code: "55P03"}, true},
		{"wrapped deadlock", fmt.Errorf("record: %w", &pgconn.PgError{Code: "40P01"}), true},
		{"unique violation (class 23)", &pgconn.PgError{Code: "23505"}, false},
		{"check violation (class 23)", &pgconn.PgError{Code: "23514"}, false},
		{"canceled", context.Canceled, true},
		{"deadline exceeded", context.DeadlineExceeded, true},
		{"a plain error", errors.New("decode job"), false},
	}
	for _, c := range cases {
		if got := isTransient(c.err); got != c.want {
			t.Errorf("%s: isTransient = %v, want %v", c.name, got, c.want)
		}
	}
}

// refusingDB is a database that cannot start a transaction, counting the tries.
type refusingDB struct {
	store.DBTX
	begins int
}

func (d *refusingDB) Begin(context.Context) (pgx.Tx, error) {
	d.begins++
	return nil, errors.New("the database refuses connections")
}

// When the sweep cannot even begin a transaction or claim a row, nothing was
// claimed to skip, so it stops instead of asking again up to 50 times.
func TestASweepTheDatabaseRefusesIsAttemptedOnce(t *testing.T) {
	db := &refusingDB{}
	e := New(Deps{DB: db})
	if err := e.FireDueSchedules(context.Background()); err == nil {
		t.Fatalf("FireDueSchedules = nil, want the database's error")
	}
	if db.begins != 1 {
		t.Errorf("the sweep began %d transactions, want 1", db.begins)
	}
}
