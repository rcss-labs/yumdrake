package digest

import (
	"context"
	"errors"
	"time"

	"github.com/rcss-labs/yumdrake/internal/store"
)

// LoadFacts reads what happened to the team of channel in [from, to).
func LoadFacts(ctx context.Context, db store.DBTX, channel string, from, to time.Time) (Facts, error) {
	return Facts{}, errors.New("digest: LoadFacts not implemented")
}
