package spec

import (
	"reflect"
	"strings"
	"testing"
)

func serviceWithBlock(block string) []byte {
	return []byte("apiVersion: yumdrake/v1\nkind: Service\nname: jump\nenvironments:\n  dev-02:\n" + block)
}

func TestServiceParsesEC2AndASGBlocks(t *testing.T) {
	data := serviceWithBlock(`    ec2:
      region: eu-central-1
      tags: { Role: jumphost, Env: dev-02 }
    asg:
      region: eu-west-1
      tags: { Role: workers }
`)
	service, problems := ParseService("services/jump.yaml", data)
	if len(problems) > 0 {
		t.Fatalf("problems: %v", problems)
	}
	env := service.Environments["dev-02"]
	if !env.HasEC2() || !env.HasASG() {
		t.Fatalf("HasEC2/HasASG = %v/%v", env.HasEC2(), env.HasASG())
	}
	if env.EC2.Region != "eu-central-1" || !reflect.DeepEqual(env.EC2.Tags, map[string]string{"Role": "jumphost", "Env": "dev-02"}) {
		t.Errorf("ec2 = %+v", env.EC2)
	}
	if env.ASG.Region != "eu-west-1" || env.ASG.Tags["Role"] != "workers" || env.ASG.Line == 0 {
		t.Errorf("asg = %+v", env.ASG)
	}
	other := ServiceEnv{}
	if other.HasEC2() || other.HasASG() {
		t.Error("an empty environment has neither block")
	}
}

func TestServiceRefusesBadSelectors(t *testing.T) {
	eleven := ""
	for i := 0; i < 11; i++ {
		eleven += "        k" + string(rune('a'+i)) + ": v\n"
	}
	tests := []struct {
		name     string
		block    string
		fragment string
	}{
		{"missing region", "    ec2:\n      tags: { A: b }\n", `missing required field "region"`},
		{"bad region", "    ec2:\n      region: Europe\n      tags: { A: b }\n", `ec2.region "Europe" is invalid`},
		{"no tags", "    ec2:\n      region: eu-central-1\n", `missing required field "tags"`},
		{"empty tags", "    asg:\n      region: eu-central-1\n      tags: {}\n", "asg.tags has 0 entries, at least 1 is required"},
		{"eleven tags", "    ec2:\n      region: eu-central-1\n      tags:\n" + eleven, "ec2.tags has 11 entries, at most 10 are allowed"},
		{"empty value", "    ec2:\n      region: eu-central-1\n      tags: { A: \"\" }\n", `ec2 tag "A" must not be empty`},
		{"long key", "    ec2:\n      region: eu-central-1\n      tags: { " + strings.Repeat("k", 129) + ": v }\n", "is 129 characters, at most 128 are allowed"},
		{"long value", "    ec2:\n      region: eu-central-1\n      tags: { A: " + strings.Repeat("v", 257) + " }\n", `ec2 tag "A" is 257 characters, at most 256 are allowed`},
		{"aws prefix", "    asg:\n      region: eu-central-1\n      tags: { \"aws:foo\": v }\n", `asg tag key "aws:foo" must not start with aws:`},
		{"unknown key", "    ec2:\n      region: eu-central-1\n      tags: { A: b }\n      zone: a\n", `unknown field "zone" in ec2`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, problems := ParseService("services/jump.yaml", serviceWithBlock(tt.block))
			for _, problem := range problems {
				if strings.Contains(problem.Message, tt.fragment) {
					return
				}
			}
			t.Errorf("no problem mentions %q: %v", tt.fragment, problems)
		})
	}
}

func TestLockResourceEscapesAndSorts(t *testing.T) {
	a := TagSelector{Region: "eu-west-1", Tags: map[string]string{"b": "2", "a": "1"}}
	b := TagSelector{Region: "eu-west-1", Tags: map[string]string{"a": "1", "b": "2"}}
	if got := a.LockResource("ec2", "111111111111"); got != "ec2:111111111111:eu-west-1:a=1,b=2" || got != b.LockResource("ec2", "111111111111") {
		t.Errorf("lock = %q", got)
	}
	tricky := TagSelector{Region: "eu-west-1", Tags: map[string]string{"a": "b,c=d"}}
	split := TagSelector{Region: "eu-west-1", Tags: map[string]string{"a": "b", "c": "d"}}
	if tricky.LockResource("asg", "1") == split.LockResource("asg", "1") {
		t.Error("a value with , and = must not collide with two tags")
	}
	if got := tricky.LockResource("asg", "1"); got != `asg:1:eu-west-1:a=b\,c\=d` {
		t.Errorf("escaped lock = %q", got)
	}
	backslash := TagSelector{Region: "r", Tags: map[string]string{"a": `b\`, "c": "d"}}
	other := TagSelector{Region: "r", Tags: map[string]string{"a": `b\,c=d`}}
	if backslash.LockResource("ec2", "1") == other.LockResource("ec2", "1") {
		t.Error("backslashes must be escaped too")
	}
}
