package resolve_test

import (
	"context"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"

	"github.com/rcss-labs/yumdrake/internal/engine"
	"github.com/rcss-labs/yumdrake/internal/manifest"
	"github.com/rcss-labs/yumdrake/internal/queue"
	"github.com/rcss-labs/yumdrake/internal/spec"
	"github.com/rcss-labs/yumdrake/internal/steps/cforigin/cforigintest"
	"github.com/rcss-labs/yumdrake/internal/steps/resolve"
	"github.com/rcss-labs/yumdrake/internal/store"
)

const originARN = "arn:aws:cloudfront::" + siteAccount + ":distribution/{dist}"

func originStep(behaviour, origin string) spec.Step {
	return spec.Step{Name: "switch", Use: "cf-origin", Group: "site", Distribution: originARN, Behaviour: behaviour, Origin: origin}
}

type originHarness struct {
	*frontendHarness
	cf *cforigintest.Fake
	// asked lists "<account> <region>" of every client built.
	asked []string
}

func newOriginHarness(t *testing.T, steps []spec.Step) (*originHarness, queue.Claimed) {
	t.Helper()
	h, task := newFrontendHarness(t, steps)
	o := &originHarness{frontendHarness: h, cf: cforigintest.New()}
	o.cf.Add("E1", cforigintest.SampleConfig())
	h.deps.Clients = func(cfg aws.Config) resolve.Clients {
		o.asked = append(o.asked, cfg.AppID+" "+cfg.Region)
		client := accountS3{w: h.world, account: cfg.AppID}
		return resolve.Clients{ECS: h.aws, ECR: h.aws, S3: client, STS: client, Scaling: h.aws, CloudFront: o.cf}
	}
	return o, task
}

func TestACFOriginPlanPinsTheBehaviourTheOriginsAndTheVersionOfTheConfiguration(t *testing.T) {
	for behaviour, now := range map[string]string{"/app/*": "blue", "default": "blue"} {
		h, task := newOriginHarness(t, []spec.Step{originStep(behaviour, "green")})
		out, m := h.run(t, task)
		if out.State != "succeeded" {
			t.Fatalf("State = %q (%s: %s)", out.State, out.FailureShort, out.FailureDetail)
		}
		plan := serviceOf(t, m, "site").Steps[0]
		want := manifest.PlannedOrigin{Behaviour: behaviour, Now: now, Target: "green", ETag: h.cf.ETag("E1"), Origins: []string{"blue", "green"}}
		if plan.Unreadable || plan.CFOrigin == nil || plan.CFOrigin.Behaviour != want.Behaviour || plan.CFOrigin.Now != want.Now ||
			plan.CFOrigin.Target != want.Target || plan.CFOrigin.ETag != want.ETag || strings.Join(plan.CFOrigin.Origins, ",") != "blue,green" || plan.CFOrigin.Unchanged {
			t.Errorf("%s: plan = %+v, want %+v", behaviour, plan.CFOrigin, want)
		}
		if plan.Distribution != "arn:aws:cloudfront::"+siteAccount+":distribution/E1" {
			t.Errorf("distribution = %q", plan.Distribution)
		}
		for _, name := range []string{"distribution exists switch", "behaviour exists switch", "origin exists switch"} {
			if c, ok := check(m, "site", name); !ok || c.Status != "passed" {
				t.Errorf("check %q = %+v (%v)", name, c, ok)
			}
		}
		if c, _ := check(m, "site", "behaviour exists switch"); !strings.Contains(c.Detail, `"blue"`) || !strings.Contains(c.Detail, `"green"`) {
			t.Errorf("the check does not show the origin now and the new one: %q", c.Detail)
		}
		if h.cf.Count("Update") != 0 {
			t.Error("a plan must not change the distribution")
		}
		if len(h.asked) == 0 || h.asked[len(h.asked)-1] != siteAccount+" us-east-1" {
			t.Errorf("clients asked for %v, want the distribution's account in us-east-1", h.asked)
		}
	}
}

func TestACFOriginPlanRefusesAnUnknownBehaviourAndNamesTheOnesThatExist(t *testing.T) {
	h, task := newOriginHarness(t, []spec.Step{originStep("/nope/*", "green")})
	out, m := h.run(t, task)
	c, ok := check(m, "site", "behaviour exists switch")
	if out.State != "failed" || !ok || c.Status != "failed" {
		t.Fatalf("state %q, check %+v (%v)", out.State, c, ok)
	}
	for _, name := range []string{`"default"`, `"/app/*"`, `"/api/*"`, `"/nope/*"`} {
		if !strings.Contains(c.Detail, name) {
			t.Errorf("detail %q does not name %s", c.Detail, name)
		}
	}
	if !serviceOf(t, m, "site").Steps[0].Unreadable {
		t.Error("a failed plan must be marked unreadable")
	}
}

func TestACFOriginPlanRefusesAnUnknownOriginAndNamesTheOnesThatExist(t *testing.T) {
	h, task := newOriginHarness(t, []spec.Step{originStep("default", "purple")})
	out, m := h.run(t, task)
	c, ok := check(m, "site", "origin exists switch")
	if out.State != "failed" || !ok || c.Status != "failed" {
		t.Fatalf("state %q, check %+v (%v)", out.State, c, ok)
	}
	for _, name := range []string{`"blue"`, `"green"`, `"purple"`} {
		if !strings.Contains(c.Detail, name) {
			t.Errorf("detail %q does not name %s", c.Detail, name)
		}
	}
}

func TestACFOriginPlanSaysWhenTheBehaviourAlreadyUsesTheOrigin(t *testing.T) {
	h, task := newOriginHarness(t, []spec.Step{originStep("/app/*", "blue")})
	out, m := h.run(t, task)
	if out.State != "succeeded" {
		t.Fatalf("State = %q (%s: %s)", out.State, out.FailureShort, out.FailureDetail)
	}
	if plan := serviceOf(t, m, "site").Steps[0]; plan.CFOrigin == nil || !plan.CFOrigin.Unchanged || plan.CFOrigin.Now != "blue" || plan.CFOrigin.ETag == "" {
		t.Errorf("plan = %+v", plan.CFOrigin)
	}
	if c, _ := check(m, "site", "behaviour exists switch"); !strings.Contains(c.Detail, `the behaviour already uses origin "blue"`) {
		t.Errorf("detail = %q", c.Detail)
	}
}

func TestACFOriginPlanFailsForADistributionThatDoesNotExistWithoutAnAWSMessage(t *testing.T) {
	step := originStep("default", "green")
	step.Distribution = "arn:aws:cloudfront::" + siteAccount + ":distribution/E9"
	h, task := newOriginHarness(t, []spec.Step{step})
	out, m := h.run(t, task)
	c, _ := check(m, "site", "distribution exists switch")
	if out.State != "failed" || c.Status != "failed" || !strings.Contains(c.Detail, "NoSuchDistribution") || strings.Contains(c.Detail, "secret detail") {
		t.Errorf("state %q, check %+v", out.State, c)
	}
}

// originRestoreHarness adds a finished source run #40 that switched /app/* from
// blue to green, and a restore task for it. /app/* uses green now.
func originRestoreHarness(t *testing.T) (*originHarness, queue.Claimed) {
	t.Helper()
	h, task := newOriginHarness(t, []spec.Step{originStep("/app/*", "green")})
	h.cf.Set("E1", "/app/*", "green")
	distribution := "arn:aws:cloudfront::" + siteAccount + ":distribution/E1"
	source := manifest.Manifest{RunID: 40, Environment: "prod-1", Label: "prod", AWSAccount: account,
		Services: []manifest.Service{{Name: "site", Group: "site", Steps: []manifest.StepPlan{{Name: "switch", Use: "cf-origin", Distribution: distribution,
			CFOrigin: &manifest.PlannedOrigin{Behaviour: "/app/*", Now: "blue", Target: "green", ETag: "ETAG-E1-1"}}}}}}
	source.ID = manifest.Identity(source)
	h.deps.SourceRun = func(context.Context, int64) (store.Run, error) {
		return store.Run{ID: 40, Kind: "deploy", Manifest: mustJSON(t, source)}, nil
	}
	h.deps.RestoreScopes = func(context.Context, int64) (engine.RestoreScopes, error) {
		return engine.RestoreScopes{"site": &engine.RestoreScope{Origins: []engine.OriginSource{{
			Step: "switch", Use: "cf-origin", Distribution: distribution, Behaviour: "/app/*", From: "blue", To: "green",
		}}}}, nil
	}
	restore := claimed(t, "prod", engine.Selection{"restore": {Services: map[string]string{"site": ""}}})
	parent := int64(40)
	restore.Run.Kind, restore.Run.ParentRunID = "restore", &parent
	restore.Run.JobSnapshot = task.Run.JobSnapshot
	return h, restore
}

func TestARestoreOfABehaviourPinsTheOriginToGoBackToTheOneItMustStillUseAndTheVersion(t *testing.T) {
	h, task := originRestoreHarness(t)
	out, m := h.run(t, task)
	if out.State != "succeeded" {
		t.Fatalf("State = %q (%s: %s)", out.State, out.FailureShort, out.FailureDetail)
	}
	site := serviceOf(t, m, "site")
	if len(site.Steps) != 1 || site.Steps[0].Name != "restore-cf-origin-switch" || site.Steps[0].Use != "restore-cf-origin" || site.Steps[0].Unreadable {
		t.Fatalf("steps = %+v", site.Steps)
	}
	want := manifest.RestoreCFOrigin{SourceRun: 40, SourceStep: "switch", Behaviour: "/app/*", BackTo: "blue", SetOrigin: "green", ETag: h.cf.ETag("E1"), Now: "green"}
	if got := site.Steps[0].RestoreCFOrigin; got == nil || *got != want {
		t.Errorf("restore pin = %+v, want %+v", got, want)
	}
	if site.Steps[0].Distribution != "arn:aws:cloudfront::"+siteAccount+":distribution/E1" {
		t.Errorf("distribution = %q", site.Steps[0].Distribution)
	}
	for _, name := range []string{"behaviour unchanged switch", "previous origin exists switch"} {
		if c, ok := check(m, "site", name); !ok || c.Status != "passed" {
			t.Errorf("check %q = %+v (%v)", name, c, ok)
		}
	}
	if site.ECSService != "" || site.TargetTaskDefinition != "" {
		t.Errorf("a distribution has no ECS side: %+v", site)
	}
	if h.cf.Count("Update") != 0 {
		t.Error("a plan must not change the distribution")
	}
}

// Review focus 3, at plan time: a behaviour somebody switched since is left alone.
func TestARestoreFailsThePlanWhenTheBehaviourWasSwitchedSinceTheRun(t *testing.T) {
	h, task := originRestoreHarness(t)
	h.cf.Set("E1", "/app/*", "yellow")
	out, m := h.run(t, task)
	c, ok := check(m, "site", "behaviour unchanged switch")
	if out.State != "failed" || !ok || c.Status != "failed" ||
		c.Detail != `behaviour "/app/*" uses origin "yellow" now, not origin "green" that run #40 set: it was changed since, so it is left as it is` {
		t.Fatalf("state %q, check %+v (%v)", out.State, c, ok)
	}
	if !serviceOf(t, m, "site").Steps[0].Unreadable {
		t.Error("a failed plan must be marked unreadable")
	}
}

func TestARestoreFailsThePlanWhenThePreviousOriginIsGone(t *testing.T) {
	h, task := originRestoreHarness(t)
	config := h.cf.Config("E1")
	config.Origins.Items = config.Origins.Items[1:] // blue is gone
	h.cf.Add("E1", config)
	out, m := h.run(t, task)
	c, ok := check(m, "site", "previous origin exists switch")
	if out.State != "failed" || !ok || c.Status != "failed" || !strings.Contains(c.Detail, `"blue"`) {
		t.Fatalf("state %q, check %+v (%v)", out.State, c, ok)
	}
}

func TestACFOriginPlanTakesAnOriginGroupAsTargetAndSaysSo(t *testing.T) {
	h, task := newOriginHarness(t, []spec.Step{originStep("/app/*", "og-blue")})
	config := cforigintest.SampleConfig()
	cforigintest.WithOriginGroup(config, "og-blue")
	h.cf.Add("E1", config)
	out, m := h.run(t, task)
	if out.State != "succeeded" {
		t.Fatalf("State = %q (%s: %s)", out.State, out.FailureShort, out.FailureDetail)
	}
	pin := serviceOf(t, m, "site").Steps[0].CFOrigin
	if pin == nil || pin.Target != "og-blue" || !pin.TargetGroup || pin.NowGroup {
		t.Errorf("plan = %+v, want the target marked as an origin group", pin)
	}
	if c, _ := check(m, "site", "origin exists switch"); !strings.Contains(c.Detail, "origin group") {
		t.Errorf("detail = %q, want it to say origin group", c.Detail)
	}
}

func TestACFOriginPlanMarksAnOriginGroupThatTheBehaviourUsesNow(t *testing.T) {
	h, task := newOriginHarness(t, []spec.Step{originStep("/app/*", "green")})
	config := cforigintest.SampleConfig()
	cforigintest.WithOriginGroup(config, "og-blue")
	*cforigintest.TargetField(config, "/app/*") = aws.String("og-blue")
	h.cf.Add("E1", config)
	_, m := h.run(t, task)
	if pin := serviceOf(t, m, "site").Steps[0].CFOrigin; pin == nil || pin.Now != "og-blue" || !pin.NowGroup {
		t.Errorf("plan = %+v", pin)
	}
}

func TestACFOriginPlanRefusalNamesOriginsAndOriginGroups(t *testing.T) {
	h, task := newOriginHarness(t, []spec.Step{originStep("default", "purple")})
	config := cforigintest.SampleConfig()
	cforigintest.WithOriginGroup(config, "og-blue")
	h.cf.Add("E1", config)
	_, m := h.run(t, task)
	c, _ := check(m, "site", "origin exists switch")
	if c.Status != "failed" || !strings.Contains(c.Detail, `origins "blue", "green"`) || !strings.Contains(c.Detail, `origin groups "og-blue"`) {
		t.Errorf("check = %+v", c)
	}
}

func TestARestoreToAnOriginGroupPassesThePlan(t *testing.T) {
	h, task := originRestoreHarness(t)
	config := h.cf.Config("E1")
	cforigintest.WithOriginGroup(config, "og-blue")
	h.cf.Add("E1", config)
	h.cf.Set("E1", "/app/*", "green")
	h.deps.RestoreScopes = func(context.Context, int64) (engine.RestoreScopes, error) {
		return engine.RestoreScopes{"site": &engine.RestoreScope{Origins: []engine.OriginSource{{
			Step: "switch", Use: "cf-origin", Distribution: "arn:aws:cloudfront::" + siteAccount + ":distribution/E1", Behaviour: "/app/*", From: "og-blue", To: "green",
		}}}}, nil
	}
	out, m := h.run(t, task)
	c, ok := check(m, "site", "previous origin exists switch")
	if out.State != "succeeded" || !ok || c.Status != "passed" {
		t.Fatalf("state %q, check %+v (%v)", out.State, c, ok)
	}
	if pin := serviceOf(t, m, "site").Steps[0].RestoreCFOrigin; pin == nil || !pin.BackToGroup {
		t.Errorf("restore pin = %+v, want back_to marked as an origin group", pin)
	}
}
