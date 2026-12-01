package hostrules

import (
	"net/netip"
	"testing"
)

func TestParseAndMatch(t *testing.T) {
	rules, err := Parse(Split(" 10.0.0.0/8, 192.168.1.7 ,db.internal, *.corp.example.com ,fd00::/8,"))
	if err != nil {
		t.Fatal(err)
	}
	for _, addr := range []string{"10.1.2.3", "192.168.1.7", "fd12::1", "::ffff:10.9.9.9"} {
		if !rules.MatchAddr(netip.MustParseAddr(addr)) {
			t.Errorf("%s should match", addr)
		}
	}
	for _, addr := range []string{"11.0.0.1", "192.168.1.8", "2001:db8::1"} {
		if rules.MatchAddr(netip.MustParseAddr(addr)) {
			t.Errorf("%s should not match", addr)
		}
	}
	for _, host := range []string{"db.internal", "DB.INTERNAL.", "a.corp.example.com", "a.b.corp.example.com"} {
		if !rules.MatchHost(host) {
			t.Errorf("%s should match", host)
		}
	}
	for _, host := range []string{"corp.example.com", "xcorp.example.com", "db.internal.evil.com", "10.1.2.3", "other"} {
		if rules.MatchHost(host) {
			t.Errorf("%s should not match", host)
		}
	}
}

func TestParseRefusesWhatItCannotRead(t *testing.T) {
	for _, entry := range []string{"10.0.0.0/33", "http://db.internal", "db.internal:5432", "*db.internal", "a b", "*.", "exa*mple.com"} {
		if _, err := Parse([]string{entry}); err == nil {
			t.Errorf("%q was accepted", entry)
		}
	}
}

func TestEmptyMatchesNothing(t *testing.T) {
	var rules Rules
	if !rules.Empty() || rules.MatchHost("a") || rules.MatchAddr(netip.MustParseAddr("10.0.0.1")) {
		t.Error("an empty list matched")
	}
}

// A rule written in IPv4-mapped form names the same hosts as the IPv4 form:
// addresses are matched unmapped, so the prefix must be too.
func TestAMappedIPv6RuleMatchesTheIPv4Address(t *testing.T) {
	rules, err := Parse([]string{"::ffff:10.0.0.0/104", "::ffff:192.168.1.7/128"})
	if err != nil {
		t.Fatal(err)
	}
	for _, addr := range []string{"10.1.2.3", "::ffff:10.9.9.9", "192.168.1.7"} {
		if !rules.MatchAddr(netip.MustParseAddr(addr)) {
			t.Errorf("%s should match", addr)
		}
	}
	for _, addr := range []string{"11.0.0.1", "192.168.1.8", "2001:db8::1"} {
		if rules.MatchAddr(netip.MustParseAddr(addr)) {
			t.Errorf("%s should not match", addr)
		}
	}
}
