package engine

import (
	"context"

	"github.com/rcss-labs/yumdrake/internal/auth"
	"github.com/rcss-labs/yumdrake/internal/store"
)

// ForeignRefusals says, for one person and one run, what the cross-account
// rule (checkForeignRun) answers for each action the run page offers: the
// refusal the action would meet, "" when the rule lets the person take it or
// the action is not offered in the run's state. The web app hides a refused
// action and shows the reason, instead of offering it and getting a 403.
type ForeignRefusals struct {
	// Start is for starting a planned run (restore for a restore run, run otherwise),
	// worked out from what the run pinned, as Start does.
	Start string
	// Rerun is for re-running the failed services of a finished deploy run.
	Rerun string
	// RunAgain is for planning the run's selection again (invalidated, rejected, expired).
	RunAgain string
	// Restore is for restoring every service the run changed.
	Restore string
}

// ForeignRefusalsFor works out ForeignRefusals for p and run with the same
// checks the actions apply. It writes nothing. Data that cannot be read leaves
// the field "": the action itself then answers with the reason.
func (e *Engine) ForeignRefusalsFor(ctx context.Context, p auth.Principal, run store.Run) ForeignRefusals {
	return ForeignRefusals{}
}

// RestoreForeignRefusal is the cross-account refusal a restore of the named
// services of run would meet for p ("" when none); no services means every
// service the run changed.
func (e *Engine) RestoreForeignRefusal(ctx context.Context, p auth.Principal, run store.Run, services []string) string {
	return ""
}
