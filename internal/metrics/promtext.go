package metrics

import (
	"errors"
	"io"
)

// WriteText writes families in the Prometheus text exposition format. Not
// written yet.
func WriteText(w io.Writer, families []Family) error {
	return errors.New("metrics: WriteText is not written yet")
}
