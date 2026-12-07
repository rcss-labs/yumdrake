package spec

import (
	"sort"
	"strings"
	"time"
)

// Limits and defaults of an ssm-command step.
const (
	SSMCommandMaxChars    = 8000
	SSMEnvMax             = 20
	SSMScriptMaxBytes     = 61440 // 64 KiB document limit minus headroom for the document body
	SSMConcurrencyMax     = 50
	SSMDefaultConcurrency = 1
	SSMTimeoutMin         = 30 * time.Second
	SSMTimeoutMax         = time.Hour
	SSMDefaultTimeout     = 10 * time.Minute
	SSMLongestAllowed     = 6 * time.Hour
	SSMWaveSlack          = time.Minute
)

// SSMScript is the text sent to the instances: command with one export line
// per env entry, sorted by name, in front. A value is single-quoted so the
// shell reads it as data. A first line starting with "#!" stays first. It never
// reads placeholders; command and env are used exactly as given.
func SSMScript(command string, env map[string]string) string {
	if len(env) == 0 {
		return command
	}
	names := make([]string, 0, len(env))
	for name := range env {
		names = append(names, name)
	}
	sort.Strings(names)
	var exports strings.Builder
	for _, name := range names {
		exports.WriteString("export " + name + "='" + strings.ReplaceAll(env[name], "'", `'\''`) + "'\n")
	}
	if strings.HasPrefix(command, "#!") {
		firstLine, rest, hasRest := strings.Cut(command, "\n")
		if !hasRest {
			return firstLine + "\n" + exports.String()
		}
		return firstLine + "\n" + exports.String() + rest
	}
	return exports.String() + command
}

// SSMLongestTime is the longest an ssm-command leg can take: the instances run
// in waves of maxConcurrency, each wave up to timeout plus SSMWaveSlack.
func SSMLongestTime(instances, maxConcurrency int, timeout time.Duration) time.Duration {
	if maxConcurrency < 1 {
		maxConcurrency = 1
	}
	waves := (instances + maxConcurrency - 1) / maxConcurrency
	return time.Duration(waves) * (timeout + SSMWaveSlack)
}
