package ssmcommand

import (
	"context"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/ssm"
	ssmtypes "github.com/aws/aws-sdk-go-v2/service/ssm/types"

	"github.com/rcss-labs/yumdrake/internal/steps/resolve"
)

// Bounds on what is copied from the instances' output into the run log.
const (
	maxLinesPerStream = 50
	maxLineBytes      = 1000
	maxLogLines       = 2000
	maxLogBytes       = 256 << 10
)

// detail is what GetCommandInvocation says of one instance.
type detail struct {
	read   bool
	exit   int32 // -1: the instance did not run the command
	stdout string
	stderr string
	// code is the AWS error code of a read that failed.
	code string
}

// ran says an invocation ended after the instance started it.
func ran(status ssmtypes.CommandInvocationStatus) bool {
	switch status {
	case ssmtypes.CommandInvocationStatusSuccess, ssmtypes.CommandInvocationStatusFailed,
		ssmtypes.CommandInvocationStatusTimedOut, ssmtypes.CommandInvocationStatusCancelled:
		return true
	}
	return false
}

// fetch reads the exit code and output of every instance whose invocation ended.
func (l *leg) fetch(snap *snapshot) map[string]detail {
	details := map[string]detail{}
	for _, id := range l.ids {
		inv, listed := snap.invocations[id]
		if !listed || !ran(inv.Status) {
			continue
		}
		var out *ssm.GetCommandInvocationOutput
		err := resolve.Retry(l.ctx, 4, 0, func(ctx context.Context) (err error) {
			out, err = l.cl.SSM.GetCommandInvocation(ctx, &ssm.GetCommandInvocationInput{CommandId: aws.String(l.commandID), InstanceId: aws.String(id)})
			return err
		})
		if err != nil {
			details[id] = detail{exit: -1, code: codeOf(err)}
			continue
		}
		details[id] = detail{read: true, exit: out.ResponseCode, stdout: aws.ToString(out.StandardOutputContent), stderr: aws.ToString(out.StandardErrorContent)}
	}
	return details
}

// logOutputs writes, per instance, a header and the tail of its stdout, then
// stderr, to the run log: masked first, then cut. The leg's log is bounded; an
// instance that does not fit is left out with the rest.
func (l *leg) logOutputs(entries []InstanceResult, details map[string]detail) {
	type block struct {
		level string
		text  string
	}
	lines, bytes := 0, 0
	for i, entry := range entries {
		if entry.Status == statusNotStarted || entry.Status == "Unknown" {
			continue
		}
		d := details[entry.ID]
		header := entry.ID
		if entry.Name != "" {
			header += " (" + entry.Name + ")"
		}
		header += ": " + entry.Status
		if entry.ExitCode != nil {
			header += fmt.Sprintf(", exit %d", *entry.ExitCode)
		}
		level := "info"
		if entry.Status != string(ssmtypes.CommandInvocationStatusSuccess) {
			level = "error"
		}
		blocks := []block{{level, header}}
		switch {
		case d.code != "":
			blocks = append(blocks, block{"warn", fmt.Sprintf("output of %s could not be read (%s)", entry.ID, d.code)})
		case l.maskErr != nil:
			blocks = append(blocks, block{"warn", "output not shown: the run's secrets could not be read to mask it"})
		case d.read:
			for _, line := range l.tail(d.stdout) {
				blocks = append(blocks, block{"info", line})
			}
			for _, line := range l.tail(d.stderr) {
				blocks = append(blocks, block{"warn", line})
			}
		}
		size := 0
		for _, b := range blocks {
			size += len(b.text)
		}
		if lines+len(blocks) > maxLogLines || bytes+size > maxLogBytes {
			left := 0
			for _, rest := range entries[i:] {
				if rest.Status != statusNotStarted && rest.Status != "Unknown" {
					left++
				}
			}
			l.env.Log("warn", fmt.Sprintf("output of %d more instances is left out; see command %s in Systems Manager", left, l.commandID))
			return
		}
		lines, bytes = lines+len(blocks), bytes+size
		for _, b := range blocks {
			l.env.Log(b.level, b.text)
		}
	}
}

// tail is the last lines of one stream: the run's secrets masked, control
// characters removed, then each line cut. Masking comes first so a secret that
// holds a control character is still found, and before the cut so a secret
// is never left half shown, and works on the whole text so a secret over several
// lines is found.
func (l *leg) tail(text string) []string {
	if l.mask != nil {
		text = l.mask(text)
	}
	text = plainText(text)
	text = strings.TrimRight(text, "\n")
	if text == "" {
		return nil
	}
	lines := strings.Split(text, "\n")
	if len(lines) > maxLinesPerStream {
		lines = lines[len(lines)-maxLinesPerStream:]
	}
	for i, line := range lines {
		lines[i] = cutLine(line)
	}
	return lines
}

// plainText drops what could move an operator's cursor, rewrite the screen or
// reach the clipboard: control characters other than tab and newline (ESC, CR,
// BEL and the C1 range start escape and OSC sequences), and bytes that are not
// valid UTF-8.
func plainText(text string) string {
	var b strings.Builder
	for i, r := range text {
		if r == utf8.RuneError {
			if _, size := utf8.DecodeRuneInString(text[i:]); size == 1 {
				continue
			}
		}
		if (r < 0x20 && r != '\t' && r != '\n') || (r >= 0x7f && r <= 0x9f) {
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}

// cutLine keeps a line to maxLineBytes bytes, with an ellipsis where it was cut.
func cutLine(line string) string {
	if len(line) <= maxLineBytes {
		return line
	}
	const ellipsis = "…"
	end := maxLineBytes - len(ellipsis)
	for end > 0 && !utf8.RuneStart(line[end]) {
		end--
	}
	return line[:end] + ellipsis
}
