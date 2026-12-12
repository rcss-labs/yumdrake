package notify

import (
	"context"
	"crypto/tls"
	"time"

	"github.com/rcss-labs/yumdrake/internal/safenet"
)

// GrafanaSink creates a Grafana annotation for each marker, through the
// Grafana HTTP API (POST <url>/api/annotations) with a service account token.
// The Grafana address is written by people, so it is called by the rules of a
// webhook: the address is checked again, the name is resolved by Network when
// the connection is made, private networks only by the operator's allow list,
// never through the environment's proxy, and redirects are not followed.
type GrafanaSink struct {
	// Secret reads the value of a stored secret by its name (NewSecretSource); nil means none can be read.
	Secret func(ctx context.Context, name string) (string, error)
	// Network holds the address rules; the zero value is the production rules.
	// RefusePrivate is always set when the call is made.
	Network safenet.Network
	// Timeout bounds the secret read and the call, each; 0 means 10 seconds.
	Timeout time.Duration

	tlsConfig *tls.Config // tests only: the certificates they trust
}

// Send creates the annotation of row. It returns nil when Grafana answers 2xx,
// and a *MarkerError otherwise. The token travels only in the Authorization
// header and never appears in an error.
func (s GrafanaSink) Send(ctx context.Context, row MarkerRow) error {
	return &MarkerError{Code: "not implemented", Permanent: true}
}
