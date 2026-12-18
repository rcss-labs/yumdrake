package helm

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

const (
	maxChangesBytes = 16 << 20
	maxSmallBytes   = 1 << 20
)

var (
	digestPattern = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)
	renderPattern = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

// diffEntry is the part of a helm-diff JSON entry the summary keeps. The
// report holds no value, and the fields it has beyond these are never read.
type diffEntry struct {
	API       string `json:"api"`
	Kind      string `json:"kind"`
	Namespace string `json:"namespace"`
	Name      string `json:"name"`
	Change    string `json:"change"`
}

// ParseChanges reads a ChangesFile: helm-diff's JSON report, a list of
// {"api","kind","namespace","name","change"} with change ADD, MODIFY, REMOVE
// or OWNERSHIP (counted as a change). Unknown fields are ignored; its errors
// never quote the file.
func ParseChanges(raw []byte) (Summary, error) {
	if len(raw) > maxChangesBytes {
		return Summary{}, fmt.Errorf("helm: the diff report is larger than %d bytes", maxChangesBytes)
	}
	if len(bytes.TrimSpace(raw)) == 0 {
		return Summary{}, nil
	}
	var entries []diffEntry
	dec := json.NewDecoder(bytes.NewReader(raw))
	if err := dec.Decode(&entries); err != nil {
		// encoding/json's errors can quote a character or value of the input.
		return Summary{}, errors.New("helm: the diff report is not a JSON list of changes")
	}
	if dec.More() {
		return Summary{}, errors.New("helm: the diff report has content after the list")
	}
	var s Summary
	resources := make([]Resource, 0, len(entries))
	for i, e := range entries {
		var change string
		switch strings.ToUpper(e.Change) {
		case "ADD":
			s.Add++
			change = "add"
		case "MODIFY", "OWNERSHIP":
			s.Change++
			change = "change"
		case "REMOVE":
			s.Remove++
			change = "remove"
		default:
			return Summary{}, fmt.Errorf("helm: change %d of the diff report has a change type that is not known", i+1)
		}
		resources = append(resources, Resource{Change: change, API: e.API, Kind: e.Kind, Namespace: e.Namespace, Name: e.Name})
	}
	sort.SliceStable(resources, func(i, j int) bool {
		a, b := resources[i], resources[j]
		if a.Kind != b.Kind {
			return a.Kind < b.Kind
		}
		if a.Namespace != b.Namespace {
			return a.Namespace < b.Namespace
		}
		if a.Name != b.Name {
			return a.Name < b.Name
		}
		return a.Change < b.Change
	})
	if len(resources) > MaxResources {
		resources, s.Truncated = resources[:MaxResources], true
	}
	if len(resources) > 0 {
		s.Resources = resources
	}
	return s, nil
}

// keyValues reads key=value lines; blank lines are skipped and a line without
// "=" is an error that does not quote it.
func keyValues(raw []byte, what string) (map[string]string, error) {
	if len(raw) > maxSmallBytes {
		return nil, fmt.Errorf("helm: the %s file is larger than %d bytes", what, maxSmallBytes)
	}
	out := map[string]string{}
	for i, line := range strings.Split(string(raw), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		key, value, ok := strings.Cut(line, "=")
		if !ok {
			return nil, fmt.Errorf("helm: line %d of the %s file has no =", i+1, what)
		}
		out[key] = value
	}
	return out, nil
}

// revisionNumber reads a revision: digits only, at most what an int32 holds.
func revisionNumber(value, key string) (int, error) {
	n, err := strconv.ParseUint(value, 10, 31)
	if err != nil || value == "" || value[0] == '+' {
		return 0, fmt.Errorf("helm: %s is not a revision number", key)
	}
	return int(n), nil
}

// ParseMeta reads a MetaFile.
func ParseMeta(raw []byte) (Meta, error) {
	kv, err := keyValues(raw, "meta")
	if err != nil {
		return Meta{}, err
	}
	var m Meta
	if v, ok := kv["revision"]; ok {
		if m.Revision, err = revisionNumber(v, "revision"); err != nil {
			return Meta{}, err
		}
	}
	if v, ok := kv["target"]; ok {
		if m.Target, err = revisionNumber(v, "target"); err != nil {
			return Meta{}, err
		}
	}
	if v, ok := kv["chart_digest"]; ok {
		if v != "" && !digestPattern.MatchString(v) {
			return Meta{}, errors.New("helm: chart_digest is not sha256:<64 hex digits>")
		}
		m.ChartDigest = v
	}
	if v, ok := kv["render"]; ok {
		if v != "" && !renderPattern.MatchString(v) {
			return Meta{}, errors.New("helm: render is not 64 hex digits")
		}
		m.Render = v
	}
	return m, nil
}

// ParseResult reads the act task's ResultFile: the release's revision after the change.
func ParseResult(raw []byte) (int, error) {
	kv, err := keyValues(raw, "result")
	if err != nil {
		return 0, err
	}
	v, ok := kv["revision"]
	if !ok {
		return 0, errors.New("helm: the result file has no revision")
	}
	return revisionNumber(v, "revision")
}
