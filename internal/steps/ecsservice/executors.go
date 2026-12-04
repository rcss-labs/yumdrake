package ecsservice

import (
	"github.com/rcss-labs/yumdrake/internal/runner"
)

// NewRestart returns the "ecs-restart" executor.
func NewRestart(d Deps) runner.Executor { return newExecutor(d, true, (*leg).restart) }

// NewVerify returns the "verify" executor. It only reads: it never calls Env.Do
// and never ends unknown.
func NewVerify(d Deps) runner.Executor { return newExecutor(d, false, (*leg).verify) }

// NewShutdown returns the "ecs-shutdown" executor.
func NewShutdown(d Deps) runner.Executor { return newExecutor(d, true, (*leg).shutdown) }

// NewResume returns the "ecs-resume" executor.
func NewResume(d Deps) runner.Executor { return newExecutor(d, true, (*leg).resume) }

// NewScale returns the "ecs-scale" executor.
func NewScale(d Deps) runner.Executor { return newExecutor(d, true, (*leg).scale) }
