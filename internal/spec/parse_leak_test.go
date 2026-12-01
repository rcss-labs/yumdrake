package spec

import (
	"strings"
	"testing"
)

// A problem message may reach someone who cannot read the file (a job
// registration answers with the problems of any file the connection can read),
// so it must never carry more of the file than a short excerpt.

func TestAFileThatIsOneTextValueIsNotEchoedInProblems(t *testing.T) {
	inputs := map[string]string{ //nolint:gosec // fake secrets: the test checks they are not echoed
		"pem":    "-----BEGIN RSA PRIVATE KEY-----\nMIIEsecretsecret\n-----END RSA PRIVATE KEY-----\n",
		"dotenv": "DB_PASSWORD=hunter2secret\nAPI_KEY=abc123secret\n",
	}
	parsers := map[string]func(string) Problems{
		"job":      func(s string) Problems { _, p := ParseJob("x", []byte(s)); return p },
		"service":  func(s string) Problems { _, p := ParseService("x", []byte(s)); return p },
		"accounts": func(s string) Problems { _, p := ParseAccounts("x", []byte(s)); return p },
	}
	for inputName, input := range inputs {
		for parserName, parse := range parsers {
			problems := parse(input)
			if len(problems) == 0 {
				t.Fatalf("%s as %s: no problem", inputName, parserName)
			}
			if text := problems.Error(); strings.Contains(text, "secret") || strings.Contains(text, "hunter2") || strings.Contains(text, "abc123") {
				t.Errorf("%s as %s: the file's content is in the problems:\n%s", inputName, parserName, text)
			}
		}
	}
	_, problems := ParseJob("x", []byte("-----BEGIN RSA PRIVATE KEY-----\nMIIEsecretsecret\n"))
	expectProblem(t, problems, "the top level must be a mapping, found a text value")
}

func TestWrongTypeMessagesNameTheKindNotTheValue(t *testing.T) {
	job := strings.Replace(jobYAML(siteGroup, "  - {name: a, use: cf-invalidation, group: site, distribution: \"arn:aws:cloudfront::111111111111:distribution/E1\", paths: [/a]}\n"),
		"environment:\n  labels: [dev, prod]", "environment: leakedvalue", 1)
	_, problems := ParseJob("x", []byte(job))
	expectProblem(t, problems, "environment must be a mapping, found a text value")
	if strings.Contains(problems.Error(), "leakedvalue") {
		t.Errorf("the value is in the problems: %v", problems)
	}
}

func TestQuotedValuesInProblemsAreCutAndSingleLine(t *testing.T) {
	longKey := strings.Repeat("k", 300)
	_, problems := ParseJob("x", []byte(jobYAML(siteGroup, "  - {name: a, use: cf-invalidation, group: site, "+longKey+": 1}\n")))
	expectProblem(t, problems, "unknown field")
	text := problems.Error()
	if strings.Contains(text, strings.Repeat("k", 100)) {
		t.Errorf("a long key is echoed in full: %s", text)
	}
	if !strings.Contains(text, "...") {
		t.Errorf("a cut value is not marked: %s", text)
	}

	_, problems = ParseJob("x", []byte(jobYAML(siteGroup, "  - {name: \"bad\\x1b[31mname\\nline2\", use: cf-invalidation, group: site}\n")))
	for _, problem := range problems {
		if strings.ContainsAny(problem.Message, "\n\x1b") {
			t.Errorf("a raw control character is in %q", problem.Message)
		}
	}
}
