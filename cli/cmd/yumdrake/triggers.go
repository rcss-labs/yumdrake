package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"

	"github.com/rcss-labs/yumdrake/cli/internal/cli"
)

const triggersUsage = `usage: yumdrake triggers <command>

Commands:
  list JOB                  List the triggers the job's file declares and whether each is switched on.
  enable JOB TRIGGER        Switch a trigger on. You become its owner: its runs are started as you.
  disable JOB TRIGGER       Switch a trigger off.

Example:
  yumdrake triggers list roll-backends
`

const triggersListHelp = `usage: yumdrake triggers list JOB [-o json]

List the triggers of a job: name, kind, environment, whether it is on, its
owner and its last result. A trigger in the job's file does nothing until a
person switches it on.

Example:
  yumdrake triggers list roll-backends
`

const triggersEnableHelp = `usage: yumdrake triggers enable JOB TRIGGER [-o json]

Switch a trigger on, as you: you must be allowed to run the job in the
trigger's environment, and you become its owner. Its runs are requested by you
and pass every check a run you started yourself passes. Switching on starts
nothing: a new-version trigger first records the versions that exist now.

Example:
  yumdrake triggers enable roll-backends new-backend
`

const triggersDisableHelp = `usage: yumdrake triggers disable JOB TRIGGER [-o json]

Switch a trigger off. You must own it or be allowed to manage schedules there.

Example:
  yumdrake triggers disable roll-backends new-backend
`

func triggersCmd(args []string, stdout, stderr io.Writer, e env) int {
	return subcommands{"list": triggersList, "enable": triggersChange("enable"), "disable": triggersChange("disable")}.
		dispatch("triggers", triggersUsage, args, stdout, stderr, e)
}

type triggerSummary struct {
	Name        string `json:"name"`
	On          string `json:"on"`
	Group       string `json:"group"`
	Environment string `json:"environment"`
	State       string `json:"state"`
	OffReason   string `json:"off_reason"`
	PauseReason string `json:"pause_reason"`
	OwnerName   string `json:"owner_name"`
	FireURL     string `json:"fire_url"`
	PollError   string `json:"poll_error"`
	LastFiring  *struct {
		Outcome string `json:"outcome"`
		Reason  string `json:"reason"`
		Detail  string `json:"detail"`
		RunID   *int64 `json:"run_id"`
	} `json:"last_firing"`
}

func triggersList(args []string, stdout, stderr io.Writer, e env) int {
	flags := newAPIFlags("triggers list", triggersListHelp)
	positional, code, done := flags.parseArgs(args, stdout, stderr)
	if done {
		return code
	}
	if code, ok := needArgs(flags.commandFlags, positional, stderr, 1, "triggers list takes a job"); !ok {
		return code
	}
	s, err := e.openSession(flags, stdout, stderr)
	if err != nil {
		return fail(stderr, err)
	}
	job, err := s.findJob(positional[0])
	if err != nil {
		return fail(stderr, err)
	}
	var raw json.RawMessage
	if err := s.client.Do(s.ctx, http.MethodGet, "/api/v1/jobs/"+job.apiRef()+"/triggers", nil, &raw); err != nil {
		return fail(stderr, unsupportedOn404(err, "triggers"))
	}
	if s.json() {
		_ = cli.WriteJSON(stdout, raw)
		return exitOK
	}
	var out struct {
		Triggers []triggerSummary `json:"triggers"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return fail(stderr, fmt.Errorf("the server's answer could not be read: %w", err))
	}
	if len(out.Triggers) == 0 {
		s.printf("%s declares no triggers.\n", job.JobID)
		return exitOK
	}
	table := cli.NewTable(stdout)
	table.Row("TRIGGER", "KIND", "ENVIRONMENT", "STATE", "OWNER", "LAST RESULT")
	for _, t := range out.Triggers {
		table.Row(t.Name, t.On, t.Environment, stateText(t), orDash(t.OwnerName), lastResult(t))
	}
	_ = table.Flush()
	return exitOK
}

// stateText says whether a trigger is on, and why not when it is not.
func stateText(t triggerSummary) string {
	switch {
	case t.State == "paused" && t.PauseReason != "":
		return "paused (" + t.PauseReason + ")"
	case t.State == "off" && t.OffReason != "":
		return "off (" + oneLine(t.OffReason) + ")"
	}
	return t.State
}

func lastResult(t triggerSummary) string {
	switch {
	case t.PollError != "":
		return "error: " + oneLine(t.PollError)
	case t.LastFiring == nil:
		return "-"
	case t.LastFiring.RunID != nil:
		return fmt.Sprintf("%s: run #%d", t.LastFiring.Outcome, *t.LastFiring.RunID)
	}
	return t.LastFiring.Outcome + ": " + oneLine(t.LastFiring.Reason)
}

// oneLine keeps text a person may have influenced (a refusal quotes inputs) on one line of the terminal.
func oneLine(text string) string {
	return strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return ' '
		}
		return r
	}, text)
}

func triggersChange(action string) func([]string, io.Writer, io.Writer, env) int {
	help := map[string]string{"enable": triggersEnableHelp, "disable": triggersDisableHelp}[action]
	return func(args []string, stdout, stderr io.Writer, e env) int {
		flags := newAPIFlags("triggers "+action, help)
		positional, code, done := flags.parseArgs(args, stdout, stderr)
		if done {
			return code
		}
		if code, ok := needArgs(flags.commandFlags, positional, stderr, 2, "triggers "+action+" takes a job and a trigger"); !ok {
			return code
		}
		s, err := e.openSession(flags, stdout, stderr)
		if err != nil {
			return fail(stderr, err)
		}
		job, err := s.findJob(positional[0])
		if err != nil {
			return fail(stderr, err)
		}
		var raw json.RawMessage
		path := "/api/v1/jobs/" + job.apiRef() + "/triggers/" + url.PathEscape(positional[1]) + "/" + action
		if err := s.client.Do(s.ctx, http.MethodPost, path, nil, &raw); err != nil {
			return fail(stderr, unsupportedOn404(err, "triggers"))
		}
		if s.json() {
			_ = cli.WriteJSON(stdout, raw)
			return exitOK
		}
		var t triggerSummary
		_ = json.Unmarshal(raw, &t)
		if action == "enable" {
			s.printf("Switched on %s of %s. Its runs are started as you in %s.\n", t.Name, job.JobID, t.Environment)
			if t.FireURL != "" {
				s.printf("Webhook: POST %s\n", t.FireURL)
			}
			return exitOK
		}
		s.printf("Switched off %s of %s.\n", t.Name, job.JobID)
		return exitOK
	}
}
