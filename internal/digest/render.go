package digest

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/rcss-labs/yumdrake/internal/notify"
)

// footer says who wrote an answer from the assistant.
const footer = "_Written by the assistant from Yumdrake's run records._"

// factsLimit is how many lines of each list FactsText keeps.
const factsLimit = 3 * MaxItems

// runMention matches how the model names a run: "run 42", "Run #43".
var runMention = regexp.MustCompile(`(?i)\brun #?(\d+)\b`)

// Header is the first line of every digest: "*Weekly digest for #team*, 5 Dec to 12 Dec".
func Header(f Facts, loc *time.Location) string {
	return fmt.Sprintf("*Weekly digest for %s*, %s to %s",
		notify.EscapeSlack(f.Channel), f.From.In(loc).Format("2 Jan"), f.To.In(loc).Format("2 Jan"))
}

// Template writes the digest without the assistant: the header, then one
// section per non-empty list, every run linked to its page.
func Template(f Facts, publicURL string, loc *time.Location) string {
	header := Header(f, loc)
	if f.Empty() {
		return cutText(header + "\n\nNothing ran for this team this week.")
	}
	base := strings.TrimSuffix(publicURL, "/")
	var sections []string

	if len(f.Shipped) > 0 {
		lines := make([]string, 0, len(f.Shipped))
		for _, r := range f.Shipped {
			line := "• " + runLink(base, r.RunID) + " " + notify.EscapeSlack(r.Job) + " to " + notify.EscapeSlack(r.Environment)
			if r.Versions != "" {
				line += ": " + notify.EscapeSlack(r.Versions)
			}
			lines = append(lines, line)
		}
		sections = append(sections, templateSection(fmt.Sprintf("*Shipped* (%d)", len(f.Shipped)), lines))
	}

	if len(f.Failed) > 0 {
		lines := make([]string, 0, len(f.Failed))
		for _, r := range f.Failed {
			line := "• " + runLink(base, r.RunID) + " " + notify.EscapeSlack(r.Job) + " in " + notify.EscapeSlack(r.Environment)
			if r.Reason != "" {
				line += ": " + notify.EscapeSlack(r.Reason)
			}
			lines = append(lines, line)
		}
		sections = append(sections, templateSection(fmt.Sprintf("*Failed* (%d)", len(f.Failed)), lines))
	}

	if len(f.Restores) > 0 {
		lines := make([]string, 0, len(f.Restores))
		for _, r := range f.Restores {
			state := strings.ReplaceAll(notify.EscapeSlack(r.State), "_", " ")
			lines = append(lines, "• "+runLink(base, r.RunID)+" "+notify.EscapeSlack(r.Job)+" in "+notify.EscapeSlack(r.Environment)+", "+state)
		}
		sections = append(sections, templateSection(fmt.Sprintf("*Restores* (%d)", len(f.Restores)), lines))
	}

	if len(f.SlowSteps) > 0 {
		lines := make([]string, 0, len(f.SlowSteps))
		for _, s := range f.SlowSteps {
			lines = append(lines, "• "+stepName(s)+": p90 "+shortDuration(s.P90)+", "+fmt.Sprintf("%d attempts", s.Attempts))
		}
		sections = append(sections, templateSection("*Slow steps*", lines))
	}

	if len(f.FlakySteps) > 0 {
		lines := make([]string, 0, len(f.FlakySteps))
		for _, s := range f.FlakySteps {
			lines = append(lines, fmt.Sprintf("• %s: passed on retry %d times, %d of %d attempts failed, %s lost",
				stepName(s), s.PassedOnRetry, s.FailedAttempts, s.Attempts, shortDuration(s.TimeLost)))
		}
		sections = append(sections, templateSection("*Flaky steps*", lines))
	}

	if len(f.Drift) > 0 {
		lines := make([]string, 0, len(f.Drift))
		for _, d := range f.Drift {
			what := "the targets changed since planning"
			if d.Service != "" {
				what = notify.EscapeSlack(d.Service) + " changed since planning"
			}
			lines = append(lines, "• "+runLink(base, d.RunID)+" "+notify.EscapeSlack(d.Job)+" in "+notify.EscapeSlack(d.Environment)+": "+what)
		}
		sections = append(sections, templateSection("*Drift*", lines))
	}

	return cutText(header + "\n\n" + strings.Join(sections, "\n\n"))
}

// FactsText is the week as plain text for the model: one line per fact, each
// run named "run <id>", no links and no Slack markup.
func FactsText(f Facts) string {
	lines := []string{fmt.Sprintf("Team %s, %s to %s (UTC).",
		oneLine(f.Channel), f.From.UTC().Format("2006-01-02"), f.To.UTC().Format("2006-01-02"))}

	lines = append(lines, factRunLines("Shipped", f.Shipped, func(r RunFact) string {
		line := fmt.Sprintf("run %d: %s to %s (label %s)", r.RunID, r.Job, r.Environment, r.Label)
		if r.Versions != "" {
			line += "; versions " + r.Versions
		}
		return line
	})...)
	lines = append(lines, factRunLines("Failed", f.Failed, runStateLine)...)
	lines = append(lines, factRunLines("Restores", f.Restores, runStateLine)...)

	lines = append(lines, factStepLines("Slow steps", f.SlowSteps, func(s StepFact) string {
		return fmt.Sprintf("%s: p90 %s, %d attempts", factStepName(s), shortDuration(s.P90), s.Attempts)
	})...)
	lines = append(lines, factStepLines("Flaky steps", f.FlakySteps, func(s StepFact) string {
		return fmt.Sprintf("%s: %d of %d attempts failed, passed on retry %d times, %s lost",
			factStepName(s), s.FailedAttempts, s.Attempts, s.PassedOnRetry, shortDuration(s.TimeLost))
	})...)

	if len(f.Drift) == 0 {
		lines = append(lines, "Drift: none")
	} else {
		lines = append(lines, "Drift:")
		for i, d := range f.Drift {
			if i == factsLimit {
				lines = append(lines, fmt.Sprintf("- and %d more", len(f.Drift)-factsLimit))
				break
			}
			what := "the targets changed since planning"
			if d.Service != "" {
				what = d.Service + " changed since planning"
			}
			lines = append(lines, oneLine(fmt.Sprintf("- run %d: %s in %s, %s", d.RunID, d.Job, d.Environment, what)))
		}
	}
	return strings.Join(lines, "\n")
}

// Finish turns the model's answer into the message text: the text is escaped
// for Slack, every "run <id>" of a run in f becomes a link to it, and the
// header and a footer saying the assistant wrote it are added.
func Finish(answer string, f Facts, publicURL string, loc *time.Location) string {
	known := map[int64]bool{}
	for _, r := range f.Shipped {
		known[r.RunID] = true
	}
	for _, r := range f.Failed {
		known[r.RunID] = true
	}
	for _, r := range f.Restores {
		known[r.RunID] = true
	}
	for _, d := range f.Drift {
		known[d.RunID] = true
	}
	base := strings.TrimSuffix(publicURL, "/")

	text := runMention.ReplaceAllStringFunc(notify.EscapeSlack(strings.TrimSpace(answer)), func(mention string) string {
		id, err := strconv.ParseInt(runMention.FindStringSubmatch(mention)[1], 10, 64)
		if err != nil || !known[id] {
			return mention
		}
		return fmt.Sprintf("<%s/runs/%d|%s>", base, id, mention)
	})
	return cutText(Header(f, loc) + "\n\n" + text + "\n\n" + footer)
}

// runLink is the Slack link to a run's page, labelled "run <id>".
func runLink(base string, id int64) string {
	return fmt.Sprintf("<%s/runs/%d|run %d>", base, id, id)
}

// stepName is a step's use, with its service in brackets when it has one.
func stepName(s StepFact) string {
	name := notify.EscapeSlack(s.Use)
	if s.Service != "" {
		name += " (" + notify.EscapeSlack(s.Service) + ")"
	}
	return name
}

// templateSection is a heading and its lines, cut to MaxItems with a count of the rest.
func templateSection(heading string, lines []string) string {
	if len(lines) > MaxItems {
		lines = append(lines[:MaxItems:MaxItems], fmt.Sprintf("and %d more", len(lines)-MaxItems))
	}
	return heading + "\n" + strings.Join(lines, "\n")
}

// runStateLine describes a failed or restored run for FactsText.
func runStateLine(r RunFact) string {
	line := fmt.Sprintf("run %d: %s in %s (label %s); state %s", r.RunID, r.Job, r.Environment, r.Label, r.State)
	if r.Reason != "" {
		line += "; reason: " + r.Reason
	}
	return line
}

// factRunLines is a heading line and one line per run, for FactsText.
func factRunLines(heading string, runs []RunFact, line func(RunFact) string) []string {
	if len(runs) == 0 {
		return []string{heading + " (0): none"}
	}
	out := []string{fmt.Sprintf("%s (%d):", heading, len(runs))}
	for i, r := range runs {
		if i == factsLimit {
			return append(out, fmt.Sprintf("- and %d more", len(runs)-factsLimit))
		}
		out = append(out, oneLine("- "+line(r)))
	}
	return out
}

// factStepLines is a heading line and one line per step, for FactsText.
func factStepLines(heading string, steps []StepFact, line func(StepFact) string) []string {
	if len(steps) == 0 {
		return []string{heading + ": none"}
	}
	out := []string{heading + ":"}
	for i, s := range steps {
		if i == factsLimit {
			return append(out, fmt.Sprintf("- and %d more", len(steps)-factsLimit))
		}
		out = append(out, oneLine("- "+line(s)))
	}
	return out
}

// factStepName is a step's use, with its service after "for", for FactsText.
func factStepName(s StepFact) string {
	if s.Service == "" {
		return s.Use
	}
	return s.Use + " for " + s.Service
}

// oneLine joins the lines of s with spaces, so a value cannot break a line of FactsText.
func oneLine(s string) string {
	return strings.NewReplacer("\r\n", " ", "\n", " ", "\r", " ").Replace(s)
}

// cutText keeps the first MaxTextRunes runes of s, ending with an ellipsis when it cuts.
func cutText(s string) string {
	runes := []rune(s)
	if len(runes) <= MaxTextRunes {
		return s
	}
	return string(runes[:MaxTextRunes-1]) + "…"
}

// shortDuration is d rounded to the second, in the short form the digest uses.
func shortDuration(d time.Duration) string {
	d = d.Round(time.Second)
	switch {
	case d < time.Minute:
		return fmt.Sprintf("%ds", int(d/time.Second))
	case d < time.Hour:
		minutes, seconds := int(d/time.Minute), int((d%time.Minute)/time.Second)
		if seconds == 0 {
			return fmt.Sprintf("%dm", minutes)
		}
		return fmt.Sprintf("%dm%02ds", minutes, seconds)
	default:
		hours, minutes := int(d/time.Hour), int((d%time.Hour)/time.Minute)
		if minutes == 0 {
			return fmt.Sprintf("%dh", hours)
		}
		return fmt.Sprintf("%dh%02dm", hours, minutes)
	}
}
