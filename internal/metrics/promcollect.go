package metrics

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// CollectProm reads the families of PromCatalog from the database. Not
// written yet.
func CollectProm(ctx context.Context, pool *pgxpool.Pool, now time.Time, version string) ([]Family, error) {
	return nil, errors.New("metrics: CollectProm is not written yet")
}
