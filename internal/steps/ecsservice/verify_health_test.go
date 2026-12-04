package ecsservice

import (
	"net/http"
	"strings"
	"testing"
	"time"
)

// healthStep is a verify step with health: true whose plan holds the address of
// the service's health block, on a service that has ECS fields.
func healthStep(f *fixture, url string, n *loopbackNames) {
	f.step.Health = true
	f.step.URL = "" // the job's step has no url of its own; the plan holds the block's
	f.planURL = url
	f.urlNet = urlNetwork{lookup: n.lookup, allowLoopback: true}
}

func TestVerifyHealthChecksOnlyTheAddressOfTheBlockAndReadsNothingOfECS(t *testing.T) {
	s := newSite(t, func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte(`{"status":"ok"}`)) })
	f := newFixture(t)
	healthStep(f, s.urlOf("site.test", "/health"), names("site.test"))
	f.step.StableFor = time.Minute
	f.want(f.run("verify"), "succeeded")
	if f.awsAsked != 0 || len(f.aws.calls) != 0 {
		t.Errorf("a health step on a service with ECS fields asked AWS: %d credential requests, %v", f.awsAsked, f.aws.calls)
	}
	if !strings.Contains(f.log(), "answered 200") {
		t.Errorf("the log does not say what the address answered:\n%s", f.log())
	}
}

func TestVerifyHealthFailsOnAWrongAnswerEvenWhenECSIsHealthy(t *testing.T) {
	s := newSite(t, func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusServiceUnavailable) })
	f := newFixture(t)
	healthStep(f, s.urlOf("site.test", "/health"), names("site.test"))
	f.timeout = time.Minute
	out := f.run("verify")
	f.want(out, "failed")
	if !strings.Contains(out.FailureShort+out.FailureDetail, "answered 503, expected 200") {
		t.Errorf("failure = %q / %q", out.FailureShort, out.FailureDetail)
	}
}

func TestVerifyHealthAddressIsHeldToTheSameRulesAsAStepURL(t *testing.T) {
	f := newFixture(t)
	f.step.Health = true
	f.planURL = "http://127.0.0.1/health" // loopback is refused unless a test allows it
	out := f.run("verify")
	f.want(out, "failed")
	if !strings.Contains(out.FailureShort, "may not call") {
		t.Errorf("failure = %q / %q", out.FailureShort, out.FailureDetail)
	}
}
