// Package handoff builds the bundle that "Investigate in Claude Code" gives a
// person: what is known about one run, as a self-contained Markdown prompt (for
// pasting into any assistant) and as files (for the CLI, which writes them to a
// folder and starts Claude Code with a prompt that names them).
//
// The package takes plain data and applies the environment label's assistant
// data policy to it; it reads nothing itself.
package handoff

import (
	"fmt"
	"sort"
	"strings"
	"unicode/utf8"
)

const (
	// MaxPromptChars bounds the pasted prompt. Sections are cut until it fits, the log tails first.
	MaxPromptChars = 60000
	// LogTailLines is how many of the last lines of each failed step's log are kept.
	LogTailLines = 200
	// MaxLogLegs is how many legs get a log tail.
	MaxLogLegs = 5
	// maxLogLineChars cuts one very long log line.
	maxLogLineChars = 1000
	// maxFileChars bounds one file of the CLI bundle.
	maxFileChars  = 200000
	maxLegsListed = 200
)

// WantsLog says whether a leg in this state gets the tail of its log into the bundle.
func WantsLog(state string) bool {
	return state == "failed" || state == "needs_reconciliation" || state == "running"
}

// Policy is the environment label's assistant data policy.
type Policy struct {
	// SendNone: only the state of the run is given, no text that came from the deployment.
	SendNone bool
	// Redact masks credentials, accounts, emails, hosts and addresses.
	Redact bool
}

// Run is the summary of the run; times are preformatted.
type Run struct {
	ID                                             int64
	Kind, Job, JobName, Environment, Label         string
	State, WaitReason, EndReason, RequestedBy, Via string
	JobCommit, InventoryCommit                     string
	CreatedAt, StartedAt, FinishedAt               string
}

// Step is one step of the run.
type Step struct {
	Name, Use    string
	AllowFailure bool
}

// Leg is one service of one step.
type Leg struct {
	Step, Service, Version, State string
	Try                           int
	Allowed                       bool
	FailureShort, FailureDetail   string
	// Log is the log of the leg in order; only a leg that is failed, running or
	// needs reconciliation gets its tail into the bundle.
	Log []string
}

// Service is the inventory's definition of a service, as YAML.
type Service struct{ Name, YAML string }

// Input is everything Build may use.
type Input struct {
	Run      Run
	Steps    []Step
	Legs     []Leg
	Plan     string
	JobYAML  string
	Services []Service
	// LogsDenied is set when the person lacks view_logs on the run's target.
	LogsDenied bool
	Policy     Policy
}

// File is one file of the CLI bundle.
type File struct {
	Name    string `json:"name"`
	Content string `json:"content"`
}

// Bundle is the answer. Prompt is self-contained; Files are the same facts split by topic.
type Bundle struct {
	// Headline is one line saying what happened; the CLI starts its own prompt with it.
	Headline  string
	Prompt    string
	Files     []File
	Truncated bool
}

// Build makes the bundle. It never fails: whatever may not be shown is left out and said so.
func Build(in Input) Bundle {
	if in.Policy.Redact && !in.Policy.SendNone {
		in = redacted(in)
	}
	notes := notesOf(in)
	headline := headlineOf(in.Run)

	runMD := runSection(in, notes)
	stepsMD := stepsSection(in)
	logs := logSections(in)
	var plan, job, services string
	if !in.Policy.SendNone {
		plan, job, services = in.Plan, in.JobYAML, servicesText(in.Services)
	}

	var b Bundle
	b.Headline = headline
	b.Files, b.Truncated = files(runMD, stepsMD, logs, plan, job, services)
	b.Prompt, b.Truncated = prompt(in, headline, runMD, stepsMD, logs, plan, job, services, b.Truncated)
	return b
}

func headlineOf(r Run) string {
	what := fmt.Sprintf("Run %d of job %s in %s is %s", r.ID, orDash(r.Job), orDash(r.Environment), r.State)
	return what
}

func orDash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

func notesOf(in Input) []string {
	var notes []string
	switch {
	case in.Policy.SendNone:
		notes = append(notes, fmt.Sprintf("Details are not included: the data policy of the %s label says nothing about its deployments is sent to an assistant. Only the state of the run and its steps is given.", orDash(in.Run.Label)))
	default:
		if in.LogsDenied {
			notes = append(notes, "Logs are not included: you do not hold view_logs on this run's environment.")
		}
		if in.Policy.Redact {
			notes = append(notes, "Sensitive values were replaced by placeholders (host-1, ip-2, acct-3, mail-4); the same value has the same placeholder everywhere. Credentials were removed.")
		}
	}
	return notes
}

func runSection(in Input, notes []string) string {
	r := in.Run
	var b strings.Builder
	fmt.Fprintf(&b, "- Run: %d (%s)\n- Job: %s", r.ID, orDash(r.Kind), orDash(r.Job))
	if r.JobName != "" {
		fmt.Fprintf(&b, " (%s)", r.JobName)
	}
	fmt.Fprintf(&b, "\n- Environment: %s (label %s)\n- State: %s\n", orDash(r.Environment), orDash(r.Label), r.State)
	if !in.Policy.SendNone {
		if r.WaitReason != "" {
			fmt.Fprintf(&b, "- Waiting: %s\n", r.WaitReason)
		}
		if r.EndReason != "" {
			fmt.Fprintf(&b, "- Ended because: %s\n", r.EndReason)
		}
	}
	fmt.Fprintf(&b, "- Started by: %s via %s\n- Created: %s   Started: %s   Finished: %s\n", orDash(r.RequestedBy), orDash(r.Via), orDash(r.CreatedAt), orDash(r.StartedAt), orDash(r.FinishedAt))
	if r.JobCommit != "" || r.InventoryCommit != "" {
		fmt.Fprintf(&b, "- Job commit: %s   Inventory commit: %s\n", orDash(r.JobCommit), orDash(r.InventoryCommit))
	}
	for _, n := range notes {
		fmt.Fprintf(&b, "\nNote: %s\n", n)
	}
	return b.String()
}

func stepsSection(in Input) string {
	var b strings.Builder
	for _, s := range in.Steps {
		allow := ""
		if s.AllowFailure {
			allow = ", allowed to fail"
		}
		fmt.Fprintf(&b, "- Step %s (%s%s)\n", s.Name, orDash(s.Use), allow)
	}
	legs := in.Legs
	more := 0
	if len(legs) > maxLegsListed {
		legs, more = legs[:maxLegsListed], len(legs)-maxLegsListed
	}
	for _, l := range legs {
		state := l.State
		if l.Allowed {
			state += " (allowed)"
		}
		try := ""
		if l.Try > 1 {
			try = fmt.Sprintf(", try %d", l.Try)
		}
		fmt.Fprintf(&b, "- %s / %s %s: %s%s\n", orDash(l.Step), orDash(l.Service), orDash(l.Version), state, try)
		if !in.Policy.SendNone {
			if l.FailureShort != "" {
				fmt.Fprintf(&b, "  Error: %s\n", l.FailureShort)
			}
			if l.FailureDetail != "" {
				for _, line := range strings.Split(strings.TrimRight(l.FailureDetail, "\n"), "\n") {
					fmt.Fprintf(&b, "    %s\n", line)
				}
			}
		}
	}
	if more > 0 {
		fmt.Fprintf(&b, "- ... and %d more services\n", more)
	}
	return b.String()
}

// logSection is the tail of one leg's log.
type logSection struct {
	title string
	lines []string
}

func logSections(in Input) []logSection {
	if in.Policy.SendNone || in.LogsDenied {
		return nil
	}
	var out []logSection
	for _, l := range in.Legs {
		if len(out) == MaxLogLegs {
			break
		}
		if len(l.Log) == 0 || !WantsLog(l.State) || l.Allowed {
			continue
		}
		tail := l.Log
		if len(tail) > LogTailLines {
			tail = tail[len(tail)-LogTailLines:]
		}
		cut := make([]string, len(tail))
		for i, line := range tail {
			cut[i] = cutRunes(line, maxLogLineChars, "…")
		}
		out = append(out, logSection{title: fmt.Sprintf("%s / %s (%s)", orDash(l.Step), orDash(l.Service), l.State), lines: cut})
	}
	return out
}

func (l logSection) text() string { return strings.Join(l.lines, "\n") + "\n" }

func servicesText(services []Service) string {
	var b strings.Builder
	for _, s := range services {
		fmt.Fprintf(&b, "## %s\n\n%s\n", s.Name, strings.TrimRight(s.YAML, "\n"))
	}
	return b.String()
}

// files makes the CLI bundle; the flag says a file hit its bound.
func files(runMD, stepsMD string, logs []logSection, plan, job, services string) ([]File, bool) {
	truncated := false
	add := func(out *[]File, name, content string, keepTail bool) {
		if strings.TrimSpace(content) == "" {
			return
		}
		if len(content) > maxFileChars {
			truncated = true
			if keepTail {
				content = "[earlier lines cut]\n" + tailRunes(content, maxFileChars)
			} else {
				content = cutRunes(content, maxFileChars, "") + "\n[cut]\n"
			}
		}
		*out = append(*out, File{Name: name, Content: content})
	}
	var out []File
	add(&out, "run.md", "# Run\n\n"+runMD, false)
	add(&out, "steps.md", "# Steps and services\n\n"+stepsMD, false)
	var logText strings.Builder
	for _, l := range logs {
		fmt.Fprintf(&logText, "===== %s: last %d lines =====\n%s\n", l.title, len(l.lines), l.text())
	}
	add(&out, "failed-step-log.txt", logText.String(), true)
	add(&out, "plan.txt", plan, false)
	add(&out, "job.yaml", job, false)
	add(&out, "services.md", services, false)
	return out, truncated
}

// section is a part of the prompt that may be cut when the prompt is too long.
type section struct {
	heading, body string
	// cutOrder: lower is cut first; 0 means never.
	cutOrder int
	// fromStart: cut the beginning, keeping the end (a log).
	fromStart bool
}

func prompt(in Input, headline, runMD, stepsMD string, logs []logSection, plan, job, services string, truncated bool) (string, bool) {
	intro := fmt.Sprintf("%s.\n\nYou are helping to find out why. Below is everything Yumdrake knows about the run. "+
		"Find the root cause and propose a fix. Do not change infrastructure or any deployment: no apply, deploy, restart, delete, rerun or other write; "+
		"read, search and reason only, and show me commands before I run them.\n\n", headline)
	secs := []section{{heading: "Run", body: runMD}, {heading: "Steps and services", body: stepsMD}}
	order := 1
	for _, l := range logs {
		secs = append(secs, section{heading: "Log: " + l.title, body: l.text(), cutOrder: order, fromStart: true})
		order++
	}
	extra := func(heading, body string) {
		if strings.TrimSpace(body) != "" {
			secs = append(secs, section{heading: heading, body: body, cutOrder: order})
			order++
		}
	}
	extra("Services (inventory)", services)
	extra("Job definition (YAML)", job)
	extra("Plan", plan)

	render := func() string {
		var b strings.Builder
		b.WriteString("# Investigate: " + headline + "\n\n" + intro)
		for _, s := range secs {
			b.WriteString("## " + s.heading + "\n\n" + strings.TrimRight(s.body, "\n") + "\n\n")
		}
		return b.String()
	}
	out := render()
	// Cut the sections that may be cut, lowest cutOrder first (logs, then services, job, plan), each by what is over.
	cuttable := make([]int, 0, len(secs))
	for i, s := range secs {
		if s.cutOrder > 0 {
			cuttable = append(cuttable, i)
		}
	}
	sort.Slice(cuttable, func(a, b int) bool { return secs[cuttable[a]].cutOrder < secs[cuttable[b]].cutOrder })
	for _, idx := range cuttable {
		over := utf8.RuneCountInString(out) - MaxPromptChars
		if over <= 0 {
			break
		}
		truncated = true
		s := &secs[idx]
		keep := utf8.RuneCountInString(s.body) - over - utf8.RuneCountInString(cutMarker) - 2
		switch {
		case keep <= 0:
			s.body = cutMarker + "\n"
		case s.fromStart:
			s.body = cutMarker + "\n" + tailRunes(s.body, keep)
		default:
			s.body = cutRunes(s.body, keep, "") + "\n" + cutMarker + "\n"
		}
		out = render()
	}
	if utf8.RuneCountInString(out) > MaxPromptChars { // the fixed parts alone are too long
		truncated = true
		out = cutRunes(out, MaxPromptChars-len(cutMarker)-1, "") + "\n" + cutMarker
	}
	return out, truncated
}

const cutMarker = "[cut: the rest did not fit]"

// cutRunes keeps the first max runes, ending with suffix when it cut.
func cutRunes(s string, max int, suffix string) string {
	if utf8.RuneCountInString(s) <= max {
		return s
	}
	i := 0
	for n := 0; n < max && i < len(s); n++ {
		_, size := utf8.DecodeRuneInString(s[i:])
		i += size
	}
	return s[:i] + suffix
}

// tailRunes keeps the last max runes.
func tailRunes(s string, max int) string {
	n := utf8.RuneCountInString(s)
	if n <= max {
		return s
	}
	i := 0
	for skip := n - max; skip > 0; skip-- {
		_, size := utf8.DecodeRuneInString(s[i:])
		i += size
	}
	return s[i:]
}

func redacted(in Input) Input {
	r := newRedactor()
	out := in
	out.Run.WaitReason, out.Run.EndReason = r.text(in.Run.WaitReason), r.text(in.Run.EndReason)
	out.Legs = make([]Leg, len(in.Legs))
	for i, l := range in.Legs {
		l.FailureShort, l.FailureDetail = r.text(l.FailureShort), r.text(l.FailureDetail)
		log := make([]string, len(l.Log))
		for j, line := range l.Log {
			log[j] = r.text(line)
		}
		l.Log = log
		out.Legs[i] = l
	}
	out.Plan, out.JobYAML = r.text(in.Plan), r.text(in.JobYAML)
	out.Services = make([]Service, len(in.Services))
	for i, s := range in.Services {
		out.Services[i] = Service{Name: s.Name, YAML: r.text(s.YAML)}
	}
	return out
}
