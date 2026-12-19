package spec

import (
	"slices"
	"time"
)

// The Lambda steps that act on the aliases and metrics of the functions of a
// service's lambda block. lambda-deploy and lambda-invoke keep their literal
// names elsewhere; these are new in round 7.
const (
	// ActionLambdaAlias points an existing alias at an existing version.
	ActionLambdaAlias = "lambda-alias"
	// ActionLambdaShift shifts an alias's traffic to a version gradually,
	// checking the new version's metrics between the steps.
	ActionLambdaShift = "lambda-shift"
	// ActionLambdaCheck is a read-only gate on the functions' CloudWatch metrics and alarms.
	ActionLambdaCheck = "lambda-check"
)

// LambdaAliasActions are the steps that move an alias and are restorable:
// lambda-deploy (with alias), lambda-alias and lambda-shift.
var LambdaAliasActions = []string{"lambda-deploy", ActionLambdaAlias, ActionLambdaShift}

// Limits of the lambda block and the new Lambda steps.
const (
	// MaxLambdaFunctions is the most functions a lambda block's functions list names.
	MaxLambdaFunctions = 20
	// MaxLambdaVersionsOutput is the longest the versions output may be: a
	// lambda block whose functions would not fit is refused (see
	// LambdaVersionsOutputLength).
	MaxLambdaVersionsOutput = MaxOutputValueLength
	// DefaultLambdaCheckWindow and MaxLambdaCheckWindow bound a lambda-check
	// window; it is whole minutes, at least one.
	DefaultLambdaCheckWindow = 5 * time.Minute
	MaxLambdaCheckWindow     = time.Hour
	// DefaultLambdaShiftInterval and MaxLambdaShiftInterval bound the wait of a
	// lambda-shift between its steps; it is whole minutes, at least one.
	DefaultLambdaShiftInterval = 5 * time.Minute
	MaxLambdaShiftInterval     = time.Hour
	// MaxLambdaShiftSteps is the most percentages a lambda-shift steps list has.
	MaxLambdaShiftSteps = 10
	// DefaultLambdaMinInvocations is min_invocations when it is not written:
	// a function with no traffic in the window fails the check.
	DefaultLambdaMinInvocations = 1
	// LambdaMetricsLag is how long lambda-shift waits after an interval before
	// it judges the interval's metrics: CloudWatch publishes Lambda's metrics a
	// minute or two after the invocations.
	LambdaMetricsLag = 2 * time.Minute
	// lambdaShiftTimeoutSlack is what the default timeout of a lambda-shift
	// leaves beyond its intervals, for the approval-free moves and the reads.
	lambdaShiftTimeoutSlack = 15 * time.Minute
	// DefaultLambdaCheckTimeout bounds a lambda-check with wait: true and no timeout.
	DefaultLambdaCheckTimeout = 15 * time.Minute
)

// LambdaStep holds the fields of the Lambda steps that are not shared with
// other actions; Step.Lambda is nil for every other step (and for a
// lambda-deploy or lambda-invoke that writes none of them). Step.Alias is the
// alias of lambda-alias and lambda-shift (required on both); Step.Qualifier is
// the alias or version lambda-check reads ("" for the whole function);
// Step.Approvers is approve: (optional on lambda-alias and lambda-shift);
// Step.Timeout bounds lambda-check's wait and the whole of a lambda-shift.
type LambdaStep struct {
	// Functions is the subset of the service's functions the step acts on, as
	// written in function: (one name) or functions: (a list); nil means every
	// function of the service. lambda-invoke takes function: only, and must
	// name one on a service with several functions.
	Functions []string `json:"functions,omitempty"`
	// To is where lambda-alias points the alias, or what lambda-shift shifts
	// its traffic to; nil on every other step.
	To *LambdaTarget `json:"to,omitempty"`
	// Steps are lambda-shift's percentages of traffic on the new version,
	// ascending, the last 100, 1 to MaxLambdaShiftSteps of them.
	Steps []int `json:"steps,omitempty"`
	// Interval is how long lambda-shift waits at each percentage before the
	// next (and checks the new version over); 0 means DefaultLambdaShiftInterval.
	Interval time.Duration `json:"interval,omitempty"`
	// Check is what lambda-check measures, or what lambda-shift checks on the
	// new version during each interval (nil on lambda-shift: no check, only
	// the intervals).
	Check *LambdaCheck `json:"check,omitempty"`
}

// LambdaTarget is the version an alias is pointed at. Exactly one field is set.
type LambdaTarget struct {
	// Version is a published version number, as text ("41").
	Version string `json:"version,omitempty"`
	// Alias is another alias of the same function: the version it points at
	// when the plan is made (it must point at one version only) is pinned.
	Alias string `json:"alias,omitempty"`
	// Step is a lambda-deploy step of the same job (lambda-shift only) that
	// the step needs: the version it published for each function in this run,
	// read when the leg starts.
	Step string `json:"step,omitempty"`
}

// LambdaCheck is the conditions of a lambda-check (or of a lambda-shift's
// check). At least one of the Max fields or Alarms is set. A nil pointer is a
// condition not written; 0 is a real bound (max_throttles: 0).
type LambdaCheck struct {
	// Window is the time lambda-check reads metrics over, ending when it
	// evaluates: whole minutes, 1m to 1h; 0 means DefaultLambdaCheckWindow.
	// Not written on a lambda-shift's check: its window is each interval.
	Window time.Duration `json:"window,omitempty"`
	// MaxErrorRate is the most errors as a percentage of invocations, 0 to 100.
	MaxErrorRate *float64 `json:"max_error_rate,omitempty"`
	// MaxThrottles is the most throttled requests in the window.
	MaxThrottles *int64 `json:"max_throttles,omitempty"`
	// MaxP99Ms is the most the 99th percentile of Duration may be, in milliseconds.
	MaxP99Ms *int64 `json:"max_p99_ms,omitempty"`
	// MaxIteratorAgeMs is the most the IteratorAge maximum may be, in milliseconds.
	MaxIteratorAgeMs *int64 `json:"max_iterator_age_ms,omitempty"`
	// Alarms are CloudWatch alarm names, in the function's region, that must
	// be OK. INSUFFICIENT_DATA is not OK unless AllowInsufficientData.
	Alarms                []string `json:"alarms,omitempty"`
	AllowInsufficientData bool     `json:"allow_insufficient_data,omitempty"`
	// MinInvocations is the fewest invocations the window must have; nil
	// means DefaultLambdaMinInvocations, 0 lets a function with no traffic pass.
	MinInvocations *int64 `json:"min_invocations,omitempty"`
	// Wait (lambda-check only) evaluates again, every minute, until the check
	// passes or the step's timeout ends; false evaluates once.
	Wait bool `json:"wait,omitempty"`
}

// EffectiveWindow is Window or its default.
func (c LambdaCheck) EffectiveWindow() time.Duration {
	if c.Window <= 0 {
		return DefaultLambdaCheckWindow
	}
	return c.Window
}

// EffectiveMinInvocations is MinInvocations or its default.
func (c LambdaCheck) EffectiveMinInvocations() int64 {
	if c.MinInvocations == nil {
		return DefaultLambdaMinInvocations
	}
	return *c.MinInvocations
}

// HasCondition says whether the check sets at least one condition (min_invocations alone is none).
func (c LambdaCheck) HasCondition() bool {
	return c.MaxErrorRate != nil || c.MaxThrottles != nil || c.MaxP99Ms != nil || c.MaxIteratorAgeMs != nil || len(c.Alarms) > 0
}

// EffectiveInterval is lambda-shift's Interval or its default.
func (s LambdaStep) EffectiveInterval() time.Duration {
	if s.Interval <= 0 {
		return DefaultLambdaShiftInterval
	}
	return s.Interval
}

// ShiftIntervalsTime is how long a lambda-shift spends in its intervals and
// their metric lag: every step but the last (100%) waits interval + LambdaMetricsLag.
func (s LambdaStep) ShiftIntervalsTime() time.Duration {
	if len(s.Steps) < 2 {
		return 0
	}
	return time.Duration(len(s.Steps)-1) * (s.EffectiveInterval() + LambdaMetricsLag)
}

// EffectiveShiftTimeout is the step's timeout (Step.Timeout, when set) or the
// default of a lambda-shift: its intervals and lags plus 15m. The timeout
// counts from the first change, after any approval.
func (s Step) EffectiveShiftTimeout() time.Duration {
	if s.Timeout > 0 {
		return s.Timeout
	}
	if s.Lambda == nil {
		return lambdaShiftTimeoutSlack
	}
	return s.Lambda.ShiftIntervalsTime() + lambdaShiftTimeoutSlack
}

// Names are the functions the block names: Functions, or the one Function.
func (b LambdaBlock) Names() []string {
	if len(b.Functions) > 0 {
		return slices.Clone(b.Functions)
	}
	if b.Function == "" {
		return nil
	}
	return []string{b.Function}
}

// Multi says the block names its functions with functions: (even a list of
// one). Plans, outputs and operation keys of such a service use the
// several-function forms; a block with function: keeps the forms it always had.
func (b LambdaBlock) Multi() bool { return len(b.Functions) > 0 }

// LockResourceOf is the name a run locks for one function of the block. Every
// step that changes a function or one of its aliases (lambda-deploy,
// lambda-alias, lambda-shift and their restores) takes it, so they take turns
// on the function; lambda-invoke and lambda-check take none.
func (b LambdaBlock) LockResourceOf(account, function string) string {
	return "lambda:" + account + ":" + b.Region + ":" + function
}

// LockResources are the locks of every function of the block.
func (b LambdaBlock) LockResources(account string) []string {
	var out []string
	for _, name := range b.Names() {
		out = append(out, b.LockResourceOf(account, name))
	}
	return out
}

// LambdaVersionsOutputLength is the length of the longest versions output a
// service with these functions can give: the JSON object of each function's
// name to its version number (at most 10 digits).
func LambdaVersionsOutputLength(functions []string) int {
	n := 2 // {}
	for i, name := range functions {
		if i > 0 {
			n++ // ,
		}
		n += len(name) + 2 + 1 + 10 + 2 // "name":"1234567890"
	}
	return n
}

// LambdaTargets are the functions a Lambda step acts on for a service with
// block: the step's subset, or every function of the block. A name of the
// subset that the block does not have is returned in missing.
func (s Step) LambdaTargets(block LambdaBlock) (functions, missing []string) {
	all := block.Names()
	if s.Lambda == nil || len(s.Lambda.Functions) == 0 {
		return all, nil
	}
	for _, name := range s.Lambda.Functions {
		if slices.Contains(all, name) {
			functions = append(functions, name)
		} else {
			missing = append(missing, name)
		}
	}
	return functions, missing
}
