package k8s

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

// Task F (files): reading what the tasks keep.

const (
	maxReportLines = 64
	objectColumns  = 10
)

var (
	reportKeyPattern    = regexp.MustCompile(`^[a-z][a-z0-9_]{0,31}$`)
	reportValuePattern  = regexp.MustCompile(`^[A-Za-z0-9._:/=+-]{0,256}$`)
	objectKindPattern   = regexp.MustCompile(`^[A-Z][A-Za-z0-9]{0,62}$`)
	objectNamePattern   = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]*[a-z0-9])?(\.[a-z0-9]([-a-z0-9]*[a-z0-9])?)*$`)
	objectNumberPattern = regexp.MustCompile(`^(0|[1-9][0-9]{0,5})$`)
	objectStatusPattern = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_-]{0,31}$`)
)

// splitLines returns the lines of a file without its line endings: one
// trailing newline is optional, and a CR before each newline is dropped.
func splitLines(data []byte) []string {
	text := strings.TrimSuffix(string(data), "\n")
	if text == "" {
		return nil
	}
	lines := strings.Split(text, "\n")
	for i, line := range lines {
		lines[i] = strings.TrimSuffix(line, "\r")
	}
	return lines
}

// ParseReport reads a ReportFile: key=value lines. Keys match
// ^[a-z][a-z0-9_]{0,31}$ and values ^[A-Za-z0-9._:/=+-]{0,256}$; any other
// line, a repeated key or more than 64 lines is an error.
// Errors name the line number only: a value may be sensitive.
func ParseReport(data []byte) (map[string]string, error) {
	lines := splitLines(data)
	if len(lines) > maxReportLines {
		return nil, fmt.Errorf("k8s: report has more than %d lines", maxReportLines)
	}
	report := make(map[string]string, len(lines))
	for i, line := range lines {
		number := i + 1
		key, value, found := strings.Cut(line, "=")
		if !found {
			return nil, fmt.Errorf("k8s: report line %d is not key=value", number)
		}
		if !reportKeyPattern.MatchString(key) {
			return nil, fmt.Errorf("k8s: report line %d has a key outside the rules", number)
		}
		if !reportValuePattern.MatchString(value) {
			return nil, fmt.Errorf("k8s: report line %d has a value outside the rules", number)
		}
		if _, repeated := report[key]; repeated {
			return nil, fmt.Errorf("k8s: report line %d repeats a key", number)
		}
		report[key] = value
	}
	return report, nil
}

// ParseObjects reads an ObjectsFile: one object per line, ten tab-separated
// columns kind, name, change, replicas, previous, ready, min, max, suspend,
// status, with "-" for a value not given. Kind matches ^[A-Z][A-Za-z0-9]{0,62}$,
// name a DNS subdomain (at most 253), change one of add, change, remove,
// prune or "-", numbers non-negative integers below 1e6, suspend true or
// false, status ^[A-Za-z][A-Za-z0-9_-]{0,31}$. A line that breaks a rule is an
// error. More than MaxObjects lines: the first MaxObjects and truncated.
// Errors name the line number and the column only, never the value.
func ParseObjects(data []byte) (objects []Object, truncated bool, err error) {
	for i, line := range splitLines(data) {
		if line == "" {
			continue
		}
		object, reason := parseObjectLine(line)
		if reason != "" {
			return nil, false, fmt.Errorf("k8s: objects line %d: %s", i+1, reason)
		}
		if len(objects) == MaxObjects {
			truncated = true
			continue
		}
		objects = append(objects, object)
	}
	return objects, truncated, nil
}

// parseObjectLine returns the object a line holds, or the reason it is
// refused (empty when it is valid).
func parseObjectLine(line string) (Object, string) {
	columns := strings.Split(line, "\t")
	if len(columns) != objectColumns {
		return Object{}, fmt.Sprintf("has %d columns, want %d", len(columns), objectColumns)
	}
	var object Object
	if !objectKindPattern.MatchString(columns[0]) {
		return Object{}, "column 1 (kind) is not a Kubernetes kind"
	}
	if len(columns[1]) > 253 || !objectNamePattern.MatchString(columns[1]) {
		return Object{}, "column 2 (name) is not a DNS subdomain"
	}
	object.Kind, object.Name = columns[0], columns[1]

	switch columns[2] {
	case "-":
	case "add", "change", "remove", "prune":
		object.Change = columns[2]
	default:
		return Object{}, "column 3 (change) is not add, change, remove or prune"
	}

	numbers := []struct {
		column string
		index  int
		target **int
	}{
		{"replicas", 3, &object.Replicas},
		{"previous", 4, &object.Previous},
		{"ready", 5, &object.Ready},
		{"min", 6, &object.Min},
		{"max", 7, &object.Max},
	}
	for _, number := range numbers {
		value, reason := optionalNumber(columns[number.index], number.index+1, number.column)
		if reason != "" {
			return Object{}, reason
		}
		*number.target = value
	}

	switch columns[8] {
	case "-":
	case "true":
		object.Suspend = boolPointer(true)
	case "false":
		object.Suspend = boolPointer(false)
	default:
		return Object{}, "column 9 (suspend) is not true or false"
	}

	switch {
	case columns[9] == "-":
	case objectStatusPattern.MatchString(columns[9]):
		object.Status = columns[9]
	default:
		return Object{}, "column 10 (status) is not a status word"
	}
	return object, ""
}

// optionalNumber reads a column that is "-" (nil) or a number below 1e6.
func optionalNumber(value string, column int, name string) (*int, string) {
	if value == "-" {
		return nil, ""
	}
	if !objectNumberPattern.MatchString(value) {
		return nil, fmt.Sprintf("column %d (%s) is not a number below 1000000", column, name)
	}
	number, err := strconv.Atoi(value)
	if err != nil {
		return nil, fmt.Sprintf("column %d (%s) is not a number below 1000000", column, name)
	}
	return &number, ""
}

func boolPointer(value bool) *bool {
	return &value
}
