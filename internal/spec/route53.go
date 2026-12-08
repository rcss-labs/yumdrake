package spec

import (
	"strings"
	"time"
)

// DefaultRecordTimeout and MaxRecordTimeout bound a route53-record step: the
// wait until Route 53 has applied the change to all its servers.
const (
	DefaultRecordTimeout = 5 * time.Minute
	MaxRecordTimeout     = 30 * time.Minute
)

// Record modes of a route53-record step.
const (
	RecordModeWeights = "weights"
	RecordModeAlias   = "alias"
)

// EffectiveRecordType is the record type of the step: A when none is given.
func (s Step) EffectiveRecordType() string {
	if s.RecordType == "" {
		return "A"
	}
	return s.RecordType
}

// RecordMode says what the step changes: "weights" of a weighted set, "alias"
// (the target of a simple alias record) or "" when it names neither.
func (s Step) RecordMode() string {
	switch {
	case len(s.Weights) > 0:
		return RecordModeWeights
	case s.AliasTarget != nil:
		return RecordModeAlias
	}
	return ""
}

// NormalizeRecordName is the name of a record the way Route 53 compares it:
// lower case, no trailing dot, and the octal escapes Route 53 returns (\052
// for *) decoded.
func NormalizeRecordName(name string) string {
	name = strings.TrimSuffix(strings.ToLower(name), ".")
	if !strings.Contains(name, `\`) {
		return name
	}
	var out strings.Builder
	for i := 0; i < len(name); i++ {
		if name[i] == '\\' && i+3 < len(name) && isOctal(name[i+1]) && isOctal(name[i+2]) && isOctal(name[i+3]) && name[i+1] <= '3' {
			out.WriteByte((name[i+1]-'0')<<6 | (name[i+2]-'0')<<3 | (name[i+3] - '0'))
			i += 3
			continue
		}
		out.WriteByte(name[i])
	}
	return out.String()
}

func isOctal(b byte) bool { return b >= '0' && b <= '7' }

// RecordLock is the lock resource of the record a route53-record step (or its
// restore) changes; "" for any other step. Another run that changes the same
// record waits for this one; other records of the zone stay free. The account
// is zone_account, or envAccount when the zone is in the environment's own.
func (s Step) RecordLock(envAccount string) string {
	if s.Use != "route53-record" && s.Use != "restore-route53-record" {
		return ""
	}
	account := s.ZoneAccount
	if account == "" {
		account = envAccount
	}
	return "route53:" + account + ":" + s.Zone + ":" + NormalizeRecordName(s.Record) + ":" + s.EffectiveRecordType()
}
