package spec

import "testing"

func TestNormalizeRecordName(t *testing.T) {
	for name, tc := range map[string]struct{ in, want string }{
		"lower case":          {"WWW.Example.COM", "www.example.com"},
		"trailing dot":        {"www.example.com.", "www.example.com"},
		"both":                {"WWW.Example.com.", "www.example.com"},
		"wildcard escape":     {`\052.example.com.`, "*.example.com"},
		"wildcard literal":    {"*.example.com", "*.example.com"},
		"other octal escape":  {`a\100b.example.com`, "a@b.example.com"},
		"escape in upper":     {`\052.EXAMPLE.com`, "*.example.com"},
		"backslash not octal": {`a\9.example.com`, `a\9.example.com`},
		"empty":               {"", ""},
	} {
		if got := NormalizeRecordName(tc.in); got != tc.want {
			t.Errorf("%s: NormalizeRecordName(%q) = %q, want %q", name, tc.in, got, tc.want)
		}
	}
}

func TestEffectiveRecordTypeAndMode(t *testing.T) {
	if got := (Step{}).EffectiveRecordType(); got != "A" {
		t.Errorf("empty type is %q, want A", got)
	}
	if got := (Step{RecordType: "AAAA"}).EffectiveRecordType(); got != "AAAA" {
		t.Errorf("type AAAA is %q", got)
	}
	for name, tc := range map[string]struct {
		step Step
		want string
	}{
		"weights": {Step{Weights: map[string]string{"blue": "100"}}, "weights"},
		"alias":   {Step{AliasTarget: &AliasTarget{Name: "x.example.com", Zone: "Z1"}}, "alias"},
		"neither": {Step{}, ""},
	} {
		if got := tc.step.RecordMode(); got != tc.want {
			t.Errorf("%s: mode %q, want %q", name, got, tc.want)
		}
	}
}

func TestRecordLock(t *testing.T) {
	step := Step{Use: "route53-record", Zone: "Z123", Record: "WWW.Example.com.", Weights: map[string]string{"blue": "1"}}
	if got, want := step.RecordLock("111111111111"), "route53:111111111111:Z123:www.example.com:A"; got != want {
		t.Errorf("env account: %q, want %q", got, want)
	}
	step.ZoneAccount = "222222222222"
	step.RecordType = "AAAA"
	if got, want := step.RecordLock("111111111111"), "route53:222222222222:Z123:www.example.com:AAAA"; got != want {
		t.Errorf("zone_account: %q, want %q", got, want)
	}
	step.Use = "restore-route53-record"
	if got, want := step.RecordLock("111111111111"), "route53:222222222222:Z123:www.example.com:AAAA"; got != want {
		t.Errorf("restore: %q, want %q", got, want)
	}
	for _, use := range []string{"cf-origin", "s3-publish", ""} {
		step.Use = use
		if got := step.RecordLock("111111111111"); got != "" {
			t.Errorf("use %q has lock %q, want none", use, got)
		}
	}
}

func TestRoute53RecordIsAnActionThatNeedsNoVersion(t *testing.T) {
	if !contains(Actions, "route53-record") {
		t.Fatal("route53-record is not in Actions")
	}
	if !contains(InternalActions, "restore-route53-record") {
		t.Fatal("restore-route53-record is not in InternalActions")
	}
	for _, use := range []string{"route53-record", "restore-route53-record"} {
		if ActionNeedsVersion(use) {
			t.Errorf("%s needs a version", use)
		}
	}
	for i, use := range Actions {
		if use == "cf-origin" && Actions[i+1] != "route53-record" {
			t.Errorf("route53-record is not right after cf-origin: %q", Actions[i+1])
		}
	}
}

func TestChangedAccountsOfARecordStep(t *testing.T) {
	for _, use := range []string{"route53-record", "restore-route53-record"} {
		if got := (Step{Use: use, ZoneAccount: "222222222222"}).ChangedAccounts(); len(got) != 1 || got[0] != "222222222222" {
			t.Errorf("%s: %v", use, got)
		}
		if got := (Step{Use: use}).ChangedAccounts(); len(got) != 0 {
			t.Errorf("%s without zone_account: %v", use, got)
		}
	}
}
