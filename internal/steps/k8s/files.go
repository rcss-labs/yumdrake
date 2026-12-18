package k8s

import "errors"

// Task F (files): reading what the tasks keep.

// ParseReport reads a ReportFile: key=value lines. Keys match
// ^[a-z][a-z0-9_]{0,31}$ and values ^[A-Za-z0-9._:/=+-]{0,256}$; any other
// line, a repeated key or more than 64 lines is an error.
func ParseReport(data []byte) (map[string]string, error) {
	return nil, errors.New("k8s: not implemented")
}

// ParseObjects reads an ObjectsFile: one object per line, ten tab-separated
// columns kind, name, change, replicas, previous, ready, min, max, suspend,
// status, with "-" for a value not given. Kind matches ^[A-Z][A-Za-z0-9]{0,62}$,
// name a DNS subdomain (at most 253), change one of add, change, remove,
// prune or "-", numbers non-negative integers below 1e6, suspend true or
// false, status ^[A-Za-z][A-Za-z0-9_-]{0,31}$. A line that breaks a rule is an
// error. More than MaxObjects lines: the first MaxObjects and truncated.
func ParseObjects(data []byte) (objects []Object, truncated bool, err error) {
	return nil, false, errors.New("k8s: not implemented")
}

// SanitizeLogLine makes one line of a Job's log safe to show: control
// characters and invalid UTF-8 go, and the line is cut to 500 bytes with "…".
func SanitizeLogLine(line string) string { return "" }
