package apispec

import (
	"fmt"
	"strings"
	"time"
)

// Types of a job input.
const (
	InputText    = "text"
	InputInteger = "integer"
	InputBoolean = "boolean"
	InputChoice  = "choice"
)

// The phases of a job's steps. Ordinary steps are PhaseRun; the other three are
// planned with the run but held back until the run has finished its ordinary steps.
const (
	PhaseRun       = "run"
	PhaseOnFailure = "on_failure"
	PhaseOnSuccess = "on_success"
	PhaseAlways    = "always"
)

// Approval says which environment labels need an approval, and how long one
// is valid (nanoseconds, like every duration in the API).
type Approval struct {
	Labels  []string      `json:"labels"`
	Expires time.Duration `json:"expires"`
}

// Environment is one environment of the inventory.
type Environment struct {
	Name string `json:"name"`
}

// Group is a named list of services; Job.Groups keeps file order.
type Group struct {
	ID       string   `json:"id"`
	Label    string   `json:"label"`
	Services []string `json:"services"`

	// NeedsVersion is added by the server when it sends a job definition: true
	// when a run must name a version for the group.
	NeedsVersion bool `json:"needs_version"`
}

// Input is one question a job asks of the person starting a run. Its value
// fills {input.<name>} in step fields and in when. Values are not secret.
type Input struct {
	Name  string `json:"name"`
	Type  string `json:"type"`
	Title string `json:"title"`
	Help  string `json:"help,omitempty"`
	// Default is the value used when none is given, as text; nil means none.
	Default  *string `json:"default,omitempty"`
	Required bool    `json:"required,omitempty"`
	// Min and Max bound an integer.
	Min *int `json:"min,omitempty"`
	Max *int `json:"max,omitempty"`
	// MaxLength is the most characters of a text value (0 only in a job
	// written before the field existed, read as MaxInputTextLength).
	MaxLength int `json:"max_length,omitempty"`
	// Pattern is a regular expression the whole text value must match.
	Pattern string   `json:"pattern,omitempty"`
	Options []string `json:"options,omitempty"`
}

// Job is the part of a job definition the CLI reads. The server sends the whole
// definition; fields not listed here are ignored when it is decoded.
type Job struct {
	ID string `json:"id"`

	Labels   []string  `json:"labels"`
	Groups   []Group   `json:"groups"`
	Approval *Approval `json:"approval"`

	SlackChannel string `json:"slack_channel"`
	// NotifyOn lists the events notify sends (see NotifyEvents); nil means all.
	NotifyOn []string `json:"notify_on,omitempty"`
	// Webhook is where the events are also sent as JSON; nil when there is none.
	Webhook *Webhook `json:"webhook,omitempty"`
	// Inputs are the questions the person starting a run answers, in file order.
	Inputs []Input `json:"inputs"`

	Steps []Step `json:"steps"`
	// OnFailure says what happens after a run of the job fails; nil for a job
	// without the block (and for a job stored before it existed).
	OnFailure *OnFailure `json:"on_failure,omitempty"`
	// OnSuccess and Always are steps that run after a run whose steps all
	// succeeded, and after every run that was not cancelled; nil for a job
	// without the block.
	OnSuccess *StepBlock `json:"on_success,omitempty"`
	Always    *StepBlock `json:"always,omitempty"`
}

// Need is a dependency of a step. Scope is "step" or "service".
type Need struct {
	Step  string `json:"step"`
	Scope string `json:"scope"`
}

// OnFailure is the job's on_failure block: ordinary steps that run once a run
// has failed, and whether Yumdrake then restores what the run changed.
type OnFailure struct {
	Steps   []Step `json:"steps"`
	Restore bool   `json:"restore"`
}

// Problem is one thing wrong with a file, positioned at a 1-based line.
// Line is 0 when the problem is about the whole file.
type Problem struct {
	File    string `json:"file"`
	Line    int    `json:"line"`
	Message string `json:"message"`
}

// Problems is a list of problems; it also implements error.
type Problems []Problem

// Step is one step of a job. The fields of the action a step uses are not
// needed: the CLI shows what the plan resolved (see StepPlan).
type Step struct {
	Name  string `json:"name"`
	Use   string `json:"use"`
	Group string `json:"group"`
	Needs []Need `json:"needs"`
	// Include says which include the step came from; nil for a step written in
	// the job file. It is kept for display only: nothing downstream reads it.
	Include *StepInclude `json:"include,omitempty"`
	// When is the text of a condition, as written: the step runs for a service
	// only when it holds in the run's environment. "" means always.
	When string `json:"when,omitempty"`
}

// StepBlock is a job block that only lists steps: on_success and always.
type StepBlock struct {
	Steps []Step `json:"steps"`
}

// StepInclude records where a step of an expanded job came from.
type StepInclude struct {
	File string `json:"file"` // the include's path as written in the job file
	As   string `json:"as"`   // the include's `as`
	Step string `json:"step"` // the step's name inside the steps file
}

// Webhook is the notify.webhook block: where run events are sent as JSON, and
// optionally the name of the stored secret that signs them.
type Webhook struct {
	URL    string `json:"url"`
	Secret string `json:"secret,omitempty"`
}

// Error renders one "file:line: message" per line.
func (p Problems) Error() string {
	lines := make([]string, len(p))
	for i, problem := range p {
		if problem.Line > 0 {
			lines[i] = fmt.Sprintf("%s:%d: %s", problem.File, problem.Line, problem.Message)
		} else {
			lines[i] = fmt.Sprintf("%s: %s", problem.File, problem.Message)
		}
	}
	return strings.Join(lines, "\n")
}

// StepsOfPhase lists the steps of one block: the ordinary steps for PhaseRun.
func (j Job) StepsOfPhase(phase string) []Step {
	switch phase {
	case PhaseRun:
		return j.Steps
	case PhaseOnFailure:
		return j.FailureSteps()
	case PhaseOnSuccess:
		if j.OnSuccess != nil {
			return j.OnSuccess.Steps
		}
	case PhaseAlways:
		if j.Always != nil {
			return j.Always.Steps
		}
	}
	return nil
}

// FailureSteps lists the steps of the on_failure block.
func (j Job) FailureSteps() []Step {
	if j.OnFailure == nil {
		return nil
	}
	return j.OnFailure.Steps
}

// RestoresOnFailure says whether the job asks for an automatic restore after a
// failed run.
func (j Job) RestoresOnFailure() bool { return j.OnFailure != nil && j.OnFailure.Restore }

// Group looks a group up by id.
func (j Job) Group(id string) (Group, bool) {
	for _, group := range j.Groups {
		if group.ID == id {
			return group, true
		}
	}
	return Group{}, false
}

// GroupNeedsVersion says whether a run must name a version for the group, as the
// server worked it out from the group's steps.
func (j Job) GroupNeedsVersion(groupID string) bool {
	group, found := j.Group(groupID)
	return found && group.NeedsVersion
}
