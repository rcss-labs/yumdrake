package helm

import (
	"time"

	"github.com/rcss-labs/yumdrake/internal/runner"
	"github.com/rcss-labs/yumdrake/internal/spec"
	"github.com/rcss-labs/yumdrake/internal/steps/taskleg"
)

// NewDiff returns the "helm-diff" executor.
func NewDiff(d Deps) runner.Executor { return newExecutor(d, spec.ActionHelmDiff) }

// NewUpgrade returns the "helm-upgrade" executor.
func NewUpgrade(d Deps) runner.Executor { return newExecutor(d, spec.ActionHelmUpgrade) }

// NewRollback returns the "helm-rollback" executor.
func NewRollback(d Deps) runner.Executor { return newExecutor(d, spec.ActionHelmRollback) }

// NewUninstall returns the "helm-uninstall" executor.
func NewUninstall(d Deps) runner.Executor { return newExecutor(d, spec.ActionHelmUninstall) }

func newExecutor(d Deps, kind string) *executor {
	if d.Clock == nil {
		d.Clock = taskleg.RealClock()
	}
	if d.PollEvery <= 0 {
		d.PollEvery = 5 * time.Second
	}
	return &executor{d: d, kind: kind, tk: realToolkit()}
}

// toolkit is the set of functions the leg calls to make the task scripts and
// to read what the tasks keep. The executor holds it, so tests swap it for
// their own without any shared state.
type toolkit struct {
	diffScript             func(ScriptInput) (string, error)
	upgradeScript          func(ScriptInput, Meta) (string, error)
	rollbackInspectScript  func(ScriptInput) (string, error)
	rollbackScript         func(ScriptInput, Meta) (string, error)
	uninstallInspectScript func(ScriptInput) (string, error)
	uninstallScript        func(ScriptInput, Meta) (string, error)
	parseChanges           func([]byte) (Summary, error)
	parseMeta              func([]byte) (Meta, error)
	parseResult            func([]byte) (int, error)
}

func realToolkit() toolkit {
	return toolkit{
		diffScript: DiffScript, upgradeScript: UpgradeScript,
		rollbackInspectScript: RollbackInspectScript, rollbackScript: RollbackScript,
		uninstallInspectScript: UninstallInspectScript, uninstallScript: UninstallScript,
		parseChanges: ParseChanges, parseMeta: ParseMeta, parseResult: ParseResult,
	}
}

type executor struct {
	d    Deps
	kind string
	tk   toolkit
}
