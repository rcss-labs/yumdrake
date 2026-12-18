package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"

	"github.com/rcss-labs/yumdrake/cli/internal/cli"
)

const approvalsUsage = `usage: yumdrake approvals <command>

Commands:
  list
  approve RUN [--comment TEXT] [--yes]
  reject RUN [--comment TEXT]
  approve-step ID [--comment TEXT]
  reject-step ID [--comment TEXT]

Example:
  yumdrake approvals list
`

const approvalsListHelp = `usage: yumdrake approvals list [-o json]

List the runs that wait for approval, who asked, when the request expires, and
whether you may approve each one. Approvals a running job asks for between its
steps follow in a second table; decide them with approve-step and reject-step.

Example:
  yumdrake approvals list
`

func approvalsCmd(args []string, stdout, stderr io.Writer, e env) int {
	return approvalsCommands().dispatch("approvals", approvalsUsage, args, stdout, stderr, e)
}

func approvalsCommands() subcommands {
	return subcommands{"list": approvalsList, "approve": approvalsApprove, "reject": approvalsReject,
		"approve-step": approvalsApproveStep, "reject-step": approvalsRejectStep}
}

func approvalsList(args []string, stdout, stderr io.Writer, e env) int {
	flags := newAPIFlags("approvals list", approvalsListHelp)
	positional, code, done := flags.parseArgs(args, stdout, stderr)
	if done {
		return code
	}
	if code, ok := needArgs(flags.commandFlags, positional, stderr, 0, "approvals list takes no arguments"); !ok {
		return code
	}
	s, err := e.openSession(flags, stdout, stderr)
	if err != nil {
		return fail(stderr, err)
	}
	var raw json.RawMessage
	if err := s.client.Do(s.ctx, http.MethodGet, "/api/v1/approvals", nil, &raw); err != nil {
		return fail(stderr, unsupportedOn404(err, "approvals"))
	}
	// A server from before mid-run approvals answers 404: it has none to show.
	var stepRaw json.RawMessage
	if err := s.client.Do(s.ctx, http.MethodGet, "/api/v1/step-approvals", nil, &stepRaw); err != nil {
		var apiErr *cli.ExitError
		if !errors.As(err, &apiErr) || apiErr.Status != http.StatusNotFound {
			return fail(stderr, err)
		}
		stepRaw = nil
	}
	if s.json() {
		_ = cli.WriteJSON(stdout, withStepApprovals(raw, stepRaw))
		return exitOK
	}
	var out struct {
		Approvals []approvalItem `json:"approvals"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return fail(stderr, &cli.ExitError{Code: cli.ExitServer, Message: "the server's answer was not understood"})
	}
	var steps struct {
		StepApprovals []stepApprovalItem `json:"step_approvals"`
	}
	if stepRaw != nil {
		if err := json.Unmarshal(stepRaw, &steps); err != nil {
			return fail(stderr, &cli.ExitError{Code: cli.ExitServer, Message: "the server's answer was not understood"})
		}
	}
	if len(out.Approvals) == 0 && len(steps.StepApprovals) == 0 {
		s.printf("No runs are waiting for approval.\n")
		return exitOK
	}
	if len(out.Approvals) > 0 {
		printRunApprovals(s, stdout, out.Approvals)
	}
	if len(steps.StepApprovals) > 0 {
		if len(out.Approvals) > 0 {
			s.printf("\n")
		}
		table := cli.NewTable(stdout)
		table.Row("STEP APPROVAL", "RUN", "JOB", "ENV", "STEP", "TITLE", "NEEDS", "EXPIRES", "YOU CAN APPROVE")
		for _, a := range steps.StepApprovals {
			can := "yes"
			if !a.MayDecide {
				can = "no: " + orDash(a.Reason)
			}
			table.Row(itoa(a.ID), itoa(a.RunID), a.Job, a.Environment, a.Step, orDash(a.Title), "needs "+strconv.Itoa(a.Required), formatTimePtr(a.ExpiresAt), can)
		}
		_ = table.Flush()
	}
	return exitOK
}

// withStepApprovals adds the "step_approvals" list to the approvals answer, so
// -o json shows both kinds; with no step list (an older server) it is the answer unchanged.
func withStepApprovals(approvals, steps json.RawMessage) json.RawMessage {
	if steps == nil {
		return approvals
	}
	var merged map[string]json.RawMessage
	if err := json.Unmarshal(approvals, &merged); err != nil {
		return approvals
	}
	var list struct {
		StepApprovals json.RawMessage `json:"step_approvals"`
	}
	if err := json.Unmarshal(steps, &list); err != nil || list.StepApprovals == nil {
		return approvals
	}
	merged["step_approvals"] = list.StepApprovals
	out, err := json.Marshal(merged)
	if err != nil {
		return approvals
	}
	return out
}

// printRunApprovals prints the runs that wait for approval, then their reasons and inputs.
func printRunApprovals(s *session, stdout io.Writer, approvals []approvalItem) {
	table := cli.NewTable(stdout)
	table.Row("RUN", "JOB", "ENV", "ASKED BY", "EXPIRES", "YOU CAN APPROVE")
	for _, a := range approvals {
		can := "yes"
		if !a.CanApprove {
			can = "no: " + orDash(a.Reason)
		}
		table.Row(itoa(a.RunID), a.JobID, a.Environment, orDash(a.RequestedByName), formatTimePtr(a.ExpiresAt), can)
	}
	_ = table.Flush()
	for _, a := range approvals {
		for _, why := range a.ForeignReasons {
			s.printf("Run %d %s\n", a.RunID, why)
		}
		for _, input := range a.Inputs {
			s.printf("Run %d input %s: %s\n", a.RunID, input.Title, input.Value)
		}
	}
}

const approvalsApproveHelp = `usage: yumdrake approvals approve RUN [--comment TEXT] [--yes] [-o json]

Show the plan of a run that waits for approval, ask, and approve exactly that
plan: the server refuses with "The plan changed" if the run was planned again
since you looked. Without a terminal --yes is required.

Example:
  yumdrake approvals approve 20 --comment "checked the config changes"
`

const approvalsRejectHelp = `usage: yumdrake approvals reject RUN [--comment TEXT] [-o json]

Reject a run that waits for approval.

Example:
  yumdrake approvals reject 20 --comment "not before the release freeze ends"
`

func approvalsApprove(args []string, stdout, stderr io.Writer, e env) int {
	flags := newAPIFlags("approvals approve", approvalsApproveHelp)
	var comment string
	var yes bool
	flags.StringVar(&comment, "comment", "", "a note recorded with the decision")
	flags.BoolVar(&yes, "yes", false, "do not ask")
	positional, code, done := flags.parseArgs(args, stdout, stderr)
	if done {
		return code
	}
	if code, ok := needArgs(flags.commandFlags, positional, stderr, 1, "approvals approve needs one RUN"); !ok {
		return code
	}
	id, err := parseRunID(positional[0])
	if err != nil {
		return fail(stderr, err)
	}
	s, err := e.openSession(flags, stdout, stderr)
	if err != nil {
		return fail(stderr, err)
	}
	stop := s.catchInterrupt()
	defer stop()
	_, run, err := s.getRun(id)
	if err != nil {
		return fail(stderr, err)
	}
	if run.State != "waiting_approval" {
		return fail(stderr, usageError("run %d is %s, not waiting for approval", id, run.State))
	}
	p := &planned{run: run}
	if err := s.client.Do(s.ctx, http.MethodGet, fmt.Sprintf("/api/v1/runs/%d/plan", id), nil, &p.planRaw); err != nil {
		return fail(stderr, err)
	}
	p.plan = &manifest{}
	if err := json.Unmarshal(p.planRaw, p.plan); err != nil {
		return fail(stderr, &cli.ExitError{Code: cli.ExitServer, Message: "the server's plan was not understood"})
	}
	s.printPlan(p)
	s.textf("Plan id: %s\n", p.plan.ID)
	if !yes {
		if !e.StdinIsTerminal {
			return fail(stderr, usageError("there is no terminal to ask on: review the plan above, then pass --yes to approve it"))
		}
		ok, err := s.confirm("Approve this plan?")
		if err != nil {
			return s.interrupted()
		}
		if !ok {
			s.progressf("Not approved.\n")
			return cli.ExitFailed
		}
	}
	body := map[string]string{"manifest_id": p.plan.ID}
	if comment != "" {
		body["comment"] = comment
	}
	var raw json.RawMessage
	if err := s.client.Do(s.ctx, http.MethodPost, fmt.Sprintf("/api/v1/runs/%d/approve", id), body, &raw); err != nil {
		var apiErr *cli.ExitError
		if errors.As(err, &apiErr) && apiErr.Status == http.StatusConflict {
			s.progressf("Nothing was approved. Review the run again with: yumdrake approvals approve %d\n", id)
		}
		return fail(stderr, err)
	}
	if s.json() {
		_ = cli.WriteJSON(stdout, raw)
		return exitOK
	}
	s.printf("Approved run %d. Follow it: yumdrake runs watch %d\n", id, id)
	return exitOK
}

func approvalsReject(args []string, stdout, stderr io.Writer, e env) int {
	flags := newAPIFlags("approvals reject", approvalsRejectHelp)
	var comment string
	flags.StringVar(&comment, "comment", "", "a note recorded with the decision")
	positional, code, done := flags.parseArgs(args, stdout, stderr)
	if done {
		return code
	}
	if code, ok := needArgs(flags.commandFlags, positional, stderr, 1, "approvals reject needs one RUN"); !ok {
		return code
	}
	id, err := parseRunID(positional[0])
	if err != nil {
		return fail(stderr, err)
	}
	s, err := e.openSession(flags, stdout, stderr)
	if err != nil {
		return fail(stderr, err)
	}
	body := map[string]string{}
	if comment != "" {
		body["comment"] = comment
	}
	var raw json.RawMessage
	if err := s.client.Do(s.ctx, http.MethodPost, fmt.Sprintf("/api/v1/runs/%d/reject", id), body, &raw); err != nil {
		return fail(stderr, err)
	}
	if s.json() {
		_ = cli.WriteJSON(stdout, raw)
		return exitOK
	}
	s.printf("Rejected run %d.\n", id)
	return exitOK
}

const approvalsApproveStepHelp = `usage: yumdrake approvals approve-step ID [--comment TEXT] [-o json]

Approve a mid-run approval: one a running job asked for between its steps. ID
is the number in the first column of "yumdrake approvals list". You need the
approve permission, must be named by the request, and must not have started
the run.

Example:
  yumdrake approvals approve-step 7 --comment "plan checked"
`

const approvalsRejectStepHelp = `usage: yumdrake approvals reject-step ID [--comment TEXT] [-o json]

Reject a mid-run approval: the run stops at that step. ID is the number in the
first column of "yumdrake approvals list".

Example:
  yumdrake approvals reject-step 7 --comment "wrong plan"
`

func approvalsApproveStep(args []string, stdout, stderr io.Writer, e env) int {
	return decideStepApproval("approve", approvalsApproveStepHelp, "Approved", args, stdout, stderr, e)
}

func approvalsRejectStep(args []string, stdout, stderr io.Writer, e env) int {
	return decideStepApproval("reject", approvalsRejectStepHelp, "Rejected", args, stdout, stderr, e)
}

// decideStepApproval posts one decision on a mid-run approval; action is the
// route's last word and past the verb the command prints.
func decideStepApproval(action, help, past string, args []string, stdout, stderr io.Writer, e env) int {
	name := "approvals " + action + "-step"
	flags := newAPIFlags(name, help)
	var comment string
	flags.StringVar(&comment, "comment", "", "a note recorded with the decision")
	positional, code, done := flags.parseArgs(args, stdout, stderr)
	if done {
		return code
	}
	if code, ok := needArgs(flags.commandFlags, positional, stderr, 1, name+" needs one ID"); !ok {
		return code
	}
	id, err := strconv.ParseInt(positional[0], 10, 64)
	if err != nil || id <= 0 {
		return fail(stderr, usageError("%q is not an approval number", positional[0]))
	}
	s, err := e.openSession(flags, stdout, stderr)
	if err != nil {
		return fail(stderr, err)
	}
	body := map[string]string{}
	if comment != "" {
		body["comment"] = comment
	}
	var raw json.RawMessage
	if err := s.client.Do(s.ctx, http.MethodPost, fmt.Sprintf("/api/v1/step-approvals/%d/%s", id, action), body, &raw); err != nil {
		return fail(stderr, unsupportedOn404Step(err, id))
	}
	if s.json() {
		_ = cli.WriteJSON(stdout, json.RawMessage(`{"id":`+itoa(id)+`,"decision":"`+strings.ToLower(past)+`"}`))
		return exitOK
	}
	s.printf("%s approval %d.\n", past, id)
	return exitOK
}

// unsupportedOn404Step words a 404: the approval is unknown (or the server is older).
func unsupportedOn404Step(err error, id int64) error {
	var apiErr *cli.ExitError
	if errors.As(err, &apiErr) && apiErr.Status == http.StatusNotFound {
		return usageError("there is no approval %d (see: yumdrake approvals list)", id)
	}
	return err
}
