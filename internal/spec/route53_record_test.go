package spec

import (
	"reflect"
	"strings"
	"testing"
	"time"
)

const (
	route53Zone  = "Z0123456789ABCDEFGHIJ"
	route53Alias = "green-123.eu-central-1.elb.amazonaws.com"
)

// route53Job is a job whose only step is the given route53-record line, with
// inputs (may be "") written before the groups.
func route53Job(inputs, step string) string {
	return inputs + jobYAML(siteGroup, step+"\n")
}

// route53Base is a route53-record step with its zone and record, plus extra.
func route53Base(extra string) string {
	return "  - {name: shift, use: route53-record, group: site, zone: " + route53Zone + ", record: app.example.com" + extra + "}"
}

// route53Line is a route53-record step weighting blue and green, plus extra.
func route53Line(extra string) string {
	return route53Base(", weights: {blue: 0, green: 100}" + extra)
}

func TestRoute53RecordFields(t *testing.T) {
	longName := strings.Repeat("a.", 127) + "com"
	cases := []struct{ name, step, fragment string }{
		{"weights", route53Line(""), ""},
		{"alias with type AAAA and a trailing dot", "  - {name: shift, use: route53-record, group: site, zone: " + route53Zone + ", record: app.example.com., type: AAAA, alias_target: {name: " + route53Alias + ", zone: Z215JYRZR1TBD5, evaluate_target_health: true}}", ""},
		{"zone missing", "  - {name: shift, use: route53-record, group: site, record: app.example.com, weights: {blue: 0}}", `missing required field "zone"`},
		{"zone is a name", "  - {name: shift, use: route53-record, group: site, zone: example.com, record: app.example.com, weights: {blue: 0}}", `zone "example.com" is invalid: expected a hosted zone id such as Z0123456789ABCDEFGHIJ`},
		{"zone_account not quoted", route53Line(", zone_account: 222222222222"), "must be written as a quoted string"},
		{"zone_account not 12 digits", route53Line(", zone_account: \"123\""), `zone_account "123" is invalid: expected exactly 12 digits`},
		{"record missing", "  - {name: shift, use: route53-record, group: site, zone: " + route53Zone + ", weights: {blue: 0}}", `missing required field "record"`},
		{"record not a full name", "  - {name: shift, use: route53-record, group: site, zone: " + route53Zone + ", record: app, weights: {blue: 0}}", `record "app" is invalid: expected a full DNS name such as app.example.com`},
		{"record longer than 253", "  - {name: shift, use: route53-record, group: site, zone: " + route53Zone + ", record: \"" + longName + "\", weights: {blue: 0}}", "is invalid: expected a full DNS name such as app.example.com"},
		{"wildcard record", "  - {name: shift, use: route53-record, group: site, zone: " + route53Zone + ", record: \"*.example.com\", weights: {blue: 0}}", `record "*.example.com": wildcard records are not supported`},
		{"type MX", route53Line(", type: MX"), `type "MX" is invalid: use A, AAAA or CNAME`},
		{"neither weights nor alias_target", "  - {name: shift, use: route53-record, group: site, zone: " + route53Zone + ", record: app.example.com}", "a route53-record step needs weights or alias_target"},
		{"both weights and alias_target", route53Line(", alias_target: {name: " + route53Alias + ", zone: Z215JYRZR1TBD5}"), "weights and alias_target cannot be used together"},
		{"weight over 255", route53Base(", weights: {blue: 0, green: 300}"), `weights "green": 300 is not between 0 and 255`},
		{"weight quoted number", route53Base(", weights: {blue: 0, green: \"100\"}"), `weights "green" must be a whole number or a placeholder`},
		{"weight placeholder", route53Base(", weights: {blue: 0, green: \"{green_weight}\"}"), ""},
		{"too many weights", route53Base(", weights: {s1: 0, s2: 0, s3: 0, s4: 0, s5: 0, s6: 0, s7: 0, s8: 0, s9: 0, s10: 0, s11: 0}"), "weights has 11 entries, at most 10 are allowed"},
		{"set identifier with a placeholder", route53Base(", weights: {\"{name}\": 0}"), `weights set identifier "{name}" is invalid: expected 1 to 128 characters with no placeholder`},
		{"alias name not a DNS name", route53Base(", alias_target: {name: \"not a name\", zone: Z215JYRZR1TBD5}"), `alias_target name "not a name" is invalid: expected a DNS name such as green-123.eu-central-1.elb.amazonaws.com`},
		{"alias zone not an id", "  - {name: shift, use: route53-record, group: site, zone: " + route53Zone + ", record: app.example.com, alias_target: {name: " + route53Alias + ", zone: nope}}", `alias_target zone "nope" is invalid: expected a hosted zone id such as Z0123456789ABCDEFGHIJ`},
		{"alias on CNAME", "  - {name: shift, use: route53-record, group: site, zone: " + route53Zone + ", record: app.example.com, type: CNAME, alias_target: {name: " + route53Alias + ", zone: Z215JYRZR1TBD5}}", "alias_target is only allowed with type A or AAAA"},
		{"evaluate_target_health not a boolean", "  - {name: shift, use: route53-record, group: site, zone: " + route53Zone + ", record: app.example.com, alias_target: {name: " + route53Alias + ", zone: Z215JYRZR1TBD5, evaluate_target_health: sometimes}}", "evaluate_target_health must be a boolean"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, problems := ParseJob("jobs/frontend.yaml", []byte(route53Job("", tc.step)))
			if tc.fragment == "" {
				if len(problems) > 0 {
					t.Fatalf("parse: %v", problems)
				}
				return
			}
			expectProblem(t, problems, tc.fragment)
		})
	}
}

func TestRoute53RecordPlaceholdersRecheckedOnceFilled(t *testing.T) {
	step := "  - {name: shift, use: route53-record, group: site, zone: \"{dns_zone}\", record: \"{name}.example.com\", weights: {blue: 0, green: \"{green}\"}}"
	job, problems := ParseJob("jobs/frontend.yaml", []byte(route53Job("", step)))
	if len(problems) > 0 {
		t.Fatalf("parse with placeholders: %v", problems)
	}
	good, err := job.Steps[0].Expand(map[string]string{"dns_zone": route53Zone, "name": "app", "green": "100"})
	if err != nil {
		t.Fatal(err)
	}
	if got := good.CheckExpanded(); len(got) > 0 {
		t.Fatalf("filled in: %v", got)
	}
	bad, err := job.Steps[0].Expand(map[string]string{"dns_zone": "example.com", "name": "*", "green": "300"})
	if err != nil {
		t.Fatal(err)
	}
	text := strings.Join(bad.CheckExpanded(), "\n")
	for _, fragment := range []string{
		`zone "example.com" is invalid: expected a hosted zone id such as Z0123456789ABCDEFGHIJ once the placeholders are filled in`,
		`weights "green": 300 is not between 0 and 255 once the placeholders are filled in`,
	} {
		if !strings.Contains(text, fragment) {
			t.Errorf("want %q in %q", fragment, text)
		}
	}
}

func TestRoute53RecordAccountFields(t *testing.T) {
	const inputs = "inputs:\n  reason: {type: text, required: true}\n"
	cases := []struct {
		name, inputs, extra, fragment string
	}{
		{"zone_account names an account", "", ", zone_account: \"222222222222\"", ""},
		{"zone_account with run", "", ", zone_account: \"{run}\"", `zone_account "{run}": an account cannot depend on {run}`},
		{"zone_account from an input", inputs, ", zone_account: \"{input.reason}\"", `zone_account "{input.reason}": an account cannot depend on an input`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			job, problems := ParseJob("jobs/frontend.yaml", []byte(route53Job(tc.inputs, route53Line(tc.extra))))
			if tc.fragment != "" {
				expectProblem(t, problems, tc.fragment)
				return
			}
			if len(problems) > 0 {
				t.Fatalf("parse: %v", problems)
			}
			if got := job.Steps[0].AccountFields()["zone_account"]; got != "222222222222" {
				t.Errorf("AccountFields zone_account = %q", got)
			}
		})
	}

	job, problems := ParseJob("jobs/frontend.yaml", []byte(route53Job("", route53Line(""))))
	if len(problems) > 0 {
		t.Fatalf("parse: %v", problems)
	}
	if _, listed := job.Steps[0].AccountFields()["zone_account"]; listed {
		t.Error("a zone without zone_account must not name an account")
	}

	step := route53Line(", zone_account: \"{acct}\"")
	placeholderJob, problems := ParseJob("jobs/frontend.yaml", []byte(route53Job("", step)))
	if len(problems) > 0 {
		t.Fatalf("parse with placeholder: %v", problems)
	}
	expanded, err := placeholderJob.Steps[0].Expand(map[string]string{"acct": "12"})
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(expanded.CheckExpanded(), "; "); !strings.Contains(got, `zone_account "12" is not an AWS account id (exactly 12 digits) once the placeholders are filled in`) {
		t.Errorf("expanded check = %q", got)
	}
}

func TestRoute53RecordOutputs(t *testing.T) {
	if got, want := FixedOutputs("route53-record", ""), []string{"record", "previous", "current"}; !reflect.DeepEqual(got, want) {
		t.Errorf("FixedOutputs = %v, want %v", got, want)
	}
	_, problems := ParseJob("jobs/frontend.yaml", []byte(route53Job("", route53Line("")+"\n  - {name: say, use: slack-message, group: site, channel: \"#ops\", text: \"shifted: {steps.shift.current}\", needs: [shift]}")))
	if len(problems) > 0 {
		t.Fatalf("a later step may read the outputs: %v", problems)
	}
	_, problems = ParseJob("jobs/frontend.yaml", []byte(route53Job("", "  - {name: shift, use: route53-record, group: site, zone: \"{steps.shift.previous}\", record: app.example.com, weights: {blue: 0}}")))
	if len(problems) == 0 {
		t.Fatal("a route53-record field must not read an output")
	}
}

func TestRoute53RecordRefusesRetryAndAllowFailure(t *testing.T) {
	cases := []struct{ name, extra, fragment string }{
		{"retry", ", retry: {attempts: 3}", "retry is not allowed on route53-record steps"},
		{"allow_failure", ", allow_failure: true", "allow_failure is not allowed on route53-record steps"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, problems := ParseJob("jobs/frontend.yaml", []byte(route53Job("", route53Line(tc.extra))))
			expectProblem(t, problems, tc.fragment)
		})
	}
}

func TestRoute53RecordTimeoutLimit(t *testing.T) {
	job, problems := ParseJob("jobs/frontend.yaml", []byte(route53Job("", route53Line(", timeout: 30m"))))
	if len(problems) > 0 {
		t.Fatalf("parse: %v", problems)
	}
	if job.Steps[0].Timeout != 30*time.Minute {
		t.Errorf("timeout = %v", job.Steps[0].Timeout)
	}
	_, problems = ParseJob("jobs/frontend.yaml", []byte(route53Job("", route53Line(", timeout: 45m"))))
	expectProblem(t, problems, "timeout 45m is more than 30m on a route53-record step")
}

func TestRoute53RecordTwoStepsSameRecordMustNeed(t *testing.T) {
	first := "  - {name: a, use: route53-record, group: site, zone: " + route53Zone + ", record: app.example.com, weights: {blue: 0}}"
	second := "  - {name: b, use: route53-record, group: site, zone: " + route53Zone + ", record: App.Example.com., weights: {green: 100}}"
	cases := []struct{ name, steps, fragment string }{
		{"same record, no order", first + "\n" + second, `steps "a" and "b" change the same record: one must need the other`},
		{"second needs the first", first + "\n" + strings.Replace(second, "weights", "needs: [a], weights", 1), ""},
		{"ordered through a third step", first + "\n  - {name: c, use: verify, group: site, url: \"https://x\", needs: [a]}\n" + strings.Replace(second, "weights", "needs: [c], weights", 1), ""},
		{"other type", first + "\n" + strings.Replace(strings.Replace(second, "weights: {green: 100}", "type: AAAA, alias_target: {name: "+route53Alias+", zone: Z215JYRZR1TBD5}", 1), "App.Example.com.", "app.example.com", 1), ""},
		{"other zone account", first + "\n" + strings.Replace(second, "zone: ", "zone_account: \"222222222222\", zone: ", 1), ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, problems := ParseJob("jobs/frontend.yaml", []byte(route53Job("", tc.steps)))
			if tc.fragment == "" {
				if len(problems) > 0 {
					t.Fatalf("parse: %v", problems)
				}
				return
			}
			expectProblem(t, problems, tc.fragment)
		})
	}
}

func TestRoute53RecordAllowedInOnFailure(t *testing.T) {
	block := "  steps:\n    - {name: shift-back, use: route53-record, group: site, zone: " + route53Zone + ", record: app.example.com, weights: {blue: 100, green: 0}}\n"
	job, problems := ParseJob("jobs/frontend.yaml", []byte(onFailureJob(block)))
	if len(problems) > 0 {
		t.Fatalf("parse: %v", problems)
	}
	if job.OnFailure == nil || len(job.OnFailure.Steps) != 1 || job.OnFailure.Steps[0].Use != "route53-record" {
		t.Fatalf("on_failure = %+v", job.OnFailure)
	}
}
