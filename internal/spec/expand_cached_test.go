package spec

import (
	"reflect"
	"testing"
)

// TestExpandingWithParsedTemplatesMatchesExpand pins that the parse-once path
// the validation uses gives exactly what Expand gives, including when a
// cached template is used for a second set of values.
func TestExpandingWithParsedTemplatesMatchesExpand(t *testing.T) {
	steps := map[string]Step{
		"s3-publish":       {Use: "s3-publish", To: "s3://{bucket}/{env}/{service}/", ToAccount: "{account}"},
		"output":           {Use: "slack-message", Text: "built {steps.build.tag} for {service}, {{literal}}"},
		"value with brace": {Use: "slack-message", Text: "{service}"},
		"http":             {Use: ActionHTTPRequest, URL: "https://{service}.example.com/", Headers: map[string]string{"X-Env": "{env}"}, Body: `{"service": "{service}", "n": 1}`},
		"run-code env":     {Use: "run-code", Env: map[string]string{"A": "{service}", "B": "x{{y}}"}},
		"github-workflow":  {Use: "github-workflow", Ref: "{env}", Inputs: map[string]string{"svc": "{service}"}},
		"run-job":          {Use: "run-job", Inputs: map[string]string{"a": "{env}"}, GroupVersions: map[string]string{"g": "{service}"}},
		"route53":          {Use: "route53-record", Zone: "Z1", ZoneAccount: "{account}", Record: "{service}.example.com", Weights: map[string]string{"a": "{env}"}, AliasTarget: &AliasTarget{Name: "{service}", Zone: "Z2"}},
		"unknown":          {Use: "slack-message", Text: "{nope}"},
		"unclosed":         {Use: "slack-message", Text: "{service"},
		"unmatched":        {Use: "slack-message", Text: "a}b"},
		"two errors":       {Use: "run-code", Env: map[string]string{"A": "{nope}", "B": "{service"}},
	}
	valueSets := []map[string]string{
		{"bucket": "shared", "env": "dev", "service": "api", "account": "111111111111"},
		{"bucket": "b2", "env": "prod", "service": "{steps.x.y}", "account": "222222222222"},
		{"service": "a{b"},
	}
	for name, step := range steps {
		t.Run(name, func(t *testing.T) {
			cache := newTemplateCache()
			for round := 0; round < 2; round++ {
				for _, values := range valueSets {
					want, wantErr := step.Expand(values)
					got, gotErr := step.expandWith(cache, values)
					if (wantErr == nil) != (gotErr == nil) || (wantErr != nil && wantErr.Error() != gotErr.Error()) {
						t.Fatalf("values %v: error = %v, want %v", values, gotErr, wantErr)
					}
					if !reflect.DeepEqual(got, want) {
						t.Errorf("values %v: expanded %+v, want %+v", values, got, want)
					}
				}
			}
		})
	}
}
