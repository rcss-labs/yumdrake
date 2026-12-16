//go:build integration

package api

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	runengine "github.com/rcss-labs/yumdrake/internal/engine"
	"github.com/rcss-labs/yumdrake/internal/spec"
	"github.com/rcss-labs/yumdrake/internal/store"
	"github.com/rcss-labs/yumdrake/internal/versions"
)

const (
	webhookSecretName  = "pipeline_hook_key"
	webhookSecretValue = "s3cr3t-hmac-key-value-do-not-log"
	webhookSecretARN   = "arn:aws:secretsmanager:eu-west-1:111122223333:secret:yumdrake-jobs/pipeline-AbCdEf"
)

// fakeKeys serves signing keys by secret ARN and counts the reads.
type fakeKeys struct {
	mu    sync.Mutex
	keys  map[string][]byte
	err   error
	reads int
}

func (k *fakeKeys) Key(_ context.Context, arn string) ([]byte, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.reads++
	if k.err != nil {
		return nil, k.err
	}
	key, ok := k.keys[arn]
	if !ok {
		return nil, errors.New("ResourceNotFoundException")
	}
	return key, nil
}

// fakeVersions lists the versions it holds (newest first) for every group of a job.
type fakeVersions struct {
	mu       sync.Mutex
	versions []string
	err      error
}

func (v *fakeVersions) ForJob(_ context.Context, job spec.Job, _ spec.Inventory, _ string) (versions.JobVersions, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.err != nil {
		return versions.JobVersions{}, v.err
	}
	out := versions.JobVersions{Groups: map[string]versions.GroupVersions{}}
	for _, group := range job.Groups {
		out.Groups[group.ID] = versions.GroupVersions{Common: append([]string{}, v.versions...), Services: map[string][]versions.Version{}, Unavailable: map[string]string{}}
	}
	return out, nil
}

func (v *fakeVersions) ConfigBranches(context.Context, spec.Job, spec.Inventory, string) (versions.JobConfigBranches, error) {
	return versions.JobConfigBranches{Groups: []versions.GroupConfigBranches{}}, nil
}

func (v *fakeVersions) set(err error, list ...string) {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.err, v.versions = err, list
}

type webhookFixture struct {
	*runFixture
	lister  *fakeVersions
	engine  *runengine.Engine
	keys    *fakeKeys
	handler http.Handler
	now     time.Time
	hookID  int64
	ownerID int64
	// newVersionID is the number of a trigger that is not a webhook.
	newVersionID int64
}

func newWebhookFixture(t *testing.T) *webhookFixture {
	t.Helper()
	f := &webhookFixture{runFixture: newRunFixture(t), now: time.Now().UTC().Truncate(time.Second)}
	f.keys = &fakeKeys{keys: map[string][]byte{webhookSecretARN: []byte(webhookSecretValue)}}
	if _, err := store.CreateSecret(context.Background(), f.pool, store.Secret{Name: webhookSecretName, Label: "Pipeline", ARN: webhookSecretARN}, 0, f.now); err != nil {
		t.Fatalf("CreateSecret: %v", err)
	}
	job := spec.Job{
		ID: "release", Title: "release", Labels: []string{"dev", "prod"},
		Groups: []spec.Group{{ID: "g", Services: []string{"s1", "s2", "s3", "s4"}}},
		Steps: []spec.Step{
			{Name: "config", Use: "copy-config", Group: "g"},
			{Name: "deploy", Use: "ecs-deploy", Group: "g", Needs: []spec.Need{{Step: "config", Scope: "service"}}},
		},
		Triggers: []spec.Trigger{
			{Name: "from-pipeline", On: spec.TriggerWebhook, Environment: devEnvironment, Secret: webhookSecretName},
			{Name: "new-backend", On: spec.TriggerNewVersion, Group: "g", Environment: devEnvironment},
		},
	}
	ctx := context.Background()
	if err := store.SaveJobGood(ctx, f.pool, f.jobID, mustMarshal(t, job), "", job.ID, job.Title, "jc2", f.now); err != nil {
		t.Fatalf("SaveJobGood: %v", err)
	}
	_, f.ownerID = f.userWithID("owner", store.Grant{Action: "run"})
	switchOn := func(name string) int64 {
		declared, _ := job.Trigger(name)
		on, err := store.SwitchOnTrigger(ctx, f.pool, store.Trigger{JobSourceID: f.jobID, Name: name, Kind: declared.On,
			Definition: declared.Definition(job), Environment: devEnvironment, OwnerID: f.ownerID}, f.now)
		if err != nil {
			t.Fatalf("SwitchOnTrigger: %v", err)
		}
		return on.ID
	}
	f.hookID, f.newVersionID = switchOn("from-pipeline"), switchOn("new-backend")
	f.lister = &fakeVersions{versions: []string{"1.0.1"}}
	deps := f.deps
	deps.Versions = f.lister
	f.engine = runengine.New(runengine.Deps{DB: f.pool, Log: f.deps.Log, Versions: f.lister})
	deps.Runs = f.engine
	deps.WebhookKeys = f.keys
	deps.Now = func() time.Time { return f.now }
	f.handler = New(deps)
	f.runFixture.handler = f.handler // requests made with as() reach the same server
	return f
}

func sign(key string, timestamp string, body []byte) string {
	mac := hmac.New(sha256.New, []byte(key))
	mac.Write([]byte(timestamp + "."))
	mac.Write(body)
	return "sha256=" + hex.EncodeToString(mac.Sum(nil))
}

// bodyOnlySignature is what a sender signs who leaves the timestamp out.
func bodyOnlySignature(key string, body []byte) string {
	mac := hmac.New(sha256.New, []byte(key))
	mac.Write(body)
	return "sha256=" + hex.EncodeToString(mac.Sum(nil))
}

type hookRequest struct {
	id        int64
	body      string
	timestamp string // "" means now
	signature string // "" means a correct one
	key       string // "" means the right key
	omitTime  bool
	omitSig   bool
}

func (f *webhookFixture) fire(r hookRequest) *httptest.ResponseRecorder {
	f.t.Helper()
	if r.id == 0 {
		r.id = f.hookID
	}
	if r.timestamp == "" {
		r.timestamp = strconv.FormatInt(f.now.Unix(), 10)
	}
	if r.key == "" {
		r.key = webhookSecretValue
	}
	if r.signature == "" {
		r.signature = sign(r.key, r.timestamp, []byte(r.body))
	}
	req := httptest.NewRequest("POST", fmt.Sprintf("/api/v1/triggers/%d/fire", r.id), bytes.NewReader([]byte(r.body)))
	req.Header.Set("Content-Type", "application/json")
	if !r.omitSig {
		req.Header.Set("X-Yumdrake-Signature", r.signature)
	}
	if !r.omitTime {
		req.Header.Set("X-Yumdrake-Timestamp", r.timestamp)
	}
	rec := httptest.NewRecorder()
	f.handler.ServeHTTP(rec, req)
	return rec
}

func (f *webhookFixture) runs() int {
	f.t.Helper()
	var n int
	if err := f.pool.QueryRow(context.Background(), "SELECT count(*) FROM runs").Scan(&n); err != nil {
		f.t.Fatal(err)
	}
	return n
}

const goodBody = `{"versions":{"g":"1.0.7"}}`

func TestASignedWebhookStartsARunAsTheOwnerAndAnswers202(t *testing.T) {
	f := newWebhookFixture(t)
	rec := f.fire(hookRequest{body: goodBody})
	if rec.Code != http.StatusAccepted {
		t.Fatalf("status = %d, body %s", rec.Code, rec.Body)
	}
	body := decodeObject(t, rec)
	run, _ := body["run"].(map[string]any)
	if run == nil || run["id"] == nil || !strings.HasPrefix(fmt.Sprint(run["url"]), publicURL+"/runs/") {
		t.Fatalf("body = %v, want the run's number and link", body)
	}
	stored, err := store.GetRun(context.Background(), f.pool, int64(run["id"].(float64)))
	if err != nil || stored.Via != "trigger" || stored.RequestedBy != f.ownerID || stored.Environment != devEnvironment {
		t.Fatalf("run = %+v, %v", stored, err)
	}
	if f.runs() != 1 {
		t.Errorf("runs = %d", f.runs())
	}
	shown := f.mustDo("GET", fmt.Sprintf("/api/v1/runs/%d", stored.ID), nil, http.StatusOK)
	if shown["trigger_name"] != "from-pipeline" || shown["via"] != "trigger" || int64(shown["trigger_id"].(float64)) != f.hookID {
		t.Errorf("a run shows the trigger that started it: %v %v %v", shown["via"], shown["trigger_id"], shown["trigger_name"])
	}
}

// Every way of not holding the credential gets the same answer, byte for byte,
// so that nobody can tell which triggers exist or which part was wrong.
func TestEveryFailureOfTheCredentialLooksTheSame(t *testing.T) {
	f := newWebhookFixture(t)
	stamp := strconv.FormatInt(f.now.Unix(), 10)
	wrong := map[string]hookRequest{
		"a wrong signature":                    {body: goodBody, signature: "sha256=" + strings.Repeat("0", 64)},
		"a signature made with another key":    {body: goodBody, key: "another-key"},
		"a body changed after signing":         {body: goodBody, signature: sign(webhookSecretValue, stamp, []byte(`{"versions":{"g":"9.9.9"}}`))},
		"a signature that leaves out the time": {body: goodBody, signature: sign(webhookSecretValue, "", []byte(goodBody))},
		"a signature over the body alone":      {body: goodBody, signature: bodyOnlySignature(webhookSecretValue, []byte(goodBody))},
		"no signature":                         {body: goodBody, omitSig: true},
		"a signature that is not hex":          {body: goodBody, signature: "sha256=zz"},
		"a signature without the prefix":       {body: goodBody, signature: strings.TrimPrefix(sign(webhookSecretValue, stamp, []byte(goodBody)), "sha256=")},
		"a trigger number that does not exist": {id: 99999, body: goodBody},
		"a trigger that is not a webhook":      {id: f.newVersionID, body: goodBody},
	}
	var reference string
	for name, request := range wrong {
		rec := f.fire(request)
		if rec.Code != http.StatusUnauthorized {
			t.Errorf("%s: status = %d, want 401", name, rec.Code)
		}
		if reference == "" {
			reference = rec.Body.String()
		} else if rec.Body.String() != reference {
			t.Errorf("%s: body %q differs from %q", name, rec.Body, reference)
		}
	}
	if f.runs() != 0 {
		t.Errorf("runs = %d after refused credentials", f.runs())
	}
}

func TestASecretThatDoesNotExistOrCannotBeReadIsAnsweredLikeABadSignature(t *testing.T) {
	f := newWebhookFixture(t)
	reference := f.fire(hookRequest{body: goodBody, signature: "sha256=" + strings.Repeat("0", 64)})

	f.keys.err = errors.New("AccessDeniedException")
	rec := f.fire(hookRequest{body: goodBody})
	if rec.Code != http.StatusUnauthorized || rec.Body.String() != reference.Body.String() {
		t.Errorf("a secret that cannot be read: %d %s", rec.Code, rec.Body)
	}
	f.keys.err = nil
	if _, err := f.pool.Exec(context.Background(), "DELETE FROM secrets WHERE name = $1", webhookSecretName); err != nil {
		t.Fatal(err)
	}
	rec = f.fire(hookRequest{body: goodBody})
	if rec.Code != http.StatusUnauthorized || rec.Body.String() != reference.Body.String() {
		t.Errorf("a secret that is not defined: %d %s", rec.Code, rec.Body)
	}
	f.keys.keys[webhookSecretARN] = []byte{}
	if _, err := store.CreateSecret(context.Background(), f.pool, store.Secret{Name: webhookSecretName, Label: "P", ARN: webhookSecretARN}, 0, f.now); err != nil {
		t.Fatal(err)
	}
	if rec := f.fire(hookRequest{body: goodBody, key: "x"}); rec.Code != http.StatusUnauthorized {
		t.Errorf("an empty key must never verify anything: %d", rec.Code)
	}
	if f.runs() != 0 {
		t.Error("no run may start")
	}
}

func TestTheTimestampMustBePresentRecentAndSigned(t *testing.T) {
	f := newWebhookFixture(t)
	at := func(d time.Duration) string { return strconv.FormatInt(f.now.Add(d).Unix(), 10) }
	for name, request := range map[string]hookRequest{
		"missing":                {body: goodBody, omitTime: true},
		"not a number":           {body: goodBody, timestamp: "yesterday"},
		"six minutes old":        {body: goodBody, timestamp: at(-6 * time.Minute)},
		"six minutes in future":  {body: goodBody, timestamp: at(6 * time.Minute)},
		"negative":               {body: goodBody, timestamp: "-5"},
		"far in the past":        {body: goodBody, timestamp: "1"},
		"a number with a prefix": {body: goodBody, timestamp: "+" + at(0)},
	} {
		if rec := f.fire(request); rec.Code != http.StatusUnauthorized {
			t.Errorf("%s: status = %d, want 401", name, rec.Code)
		}
	}
	// A fresh timestamp that was not what was signed is a bad signature.
	signedForAnother := sign(webhookSecretValue, at(-time.Minute), []byte(goodBody))
	if rec := f.fire(hookRequest{body: goodBody, timestamp: at(0), signature: signedForAnother}); rec.Code != http.StatusUnauthorized {
		t.Errorf("a timestamp that is not the signed one = %d", rec.Code)
	}
	for _, offset := range []time.Duration{-4 * time.Minute, 4 * time.Minute} {
		if rec := f.fire(hookRequest{body: fmt.Sprintf(`{"versions":{"g":"1.0.%d"}}`, offset/time.Minute+10), timestamp: at(offset)}); rec.Code != http.StatusAccepted {
			t.Errorf("a timestamp %v away is within the window, got %d %s", offset, rec.Code, rec.Body)
		}
	}
	if f.runs() != 2 {
		t.Errorf("runs = %d, want 2", f.runs())
	}
}

func TestTheSameSignedRequestIsAcceptedOnce(t *testing.T) {
	f := newWebhookFixture(t)
	if rec := f.fire(hookRequest{body: goodBody}); rec.Code != http.StatusAccepted {
		t.Fatalf("first = %d", rec.Code)
	}
	again := f.fire(hookRequest{body: goodBody})
	if again.Code != http.StatusConflict {
		t.Fatalf("a replay = %d %s, want 409", again.Code, again.Body)
	}
	if f.runs() != 1 {
		t.Errorf("runs = %d, a replay must not start a second run", f.runs())
	}
	// The same body with a new timestamp is a new request.
	if rec := f.fire(hookRequest{body: goodBody, timestamp: strconv.FormatInt(f.now.Unix()+1, 10)}); rec.Code != http.StatusAccepted {
		t.Errorf("a new timestamp = %d", rec.Code)
	}
}

func TestABodyOverSixteenKiBIsRefusedBeforeAnythingElse(t *testing.T) {
	f := newWebhookFixture(t)
	big := `{"versions":{"g":"` + strings.Repeat("1", 16*1024) + `"}}`
	f.keys.reads = 0
	// Not even signed: the size comes first, so no key is fetched and nothing is parsed.
	rec := f.fire(hookRequest{body: big, omitSig: true, omitTime: true})
	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("status = %d, want 413", rec.Code)
	}
	if f.keys.reads != 0 {
		t.Errorf("the key was read %d times for an oversized body", f.keys.reads)
	}
	exact := `{"versions":{"g":"1.0.7"},"inputs":{}}`
	exact += strings.Repeat(" ", 16*1024-len(exact))
	if rec := f.fire(hookRequest{body: exact}); rec.Code != http.StatusAccepted {
		t.Errorf("a body of exactly 16 KiB = %d %s", rec.Code, rec.Body)
	}
}

func TestTheRateLimitIsTenAcceptedRequestsAMinutePerTrigger(t *testing.T) {
	f := newWebhookFixture(t)
	for i := 0; i < 10; i++ {
		rec := f.fire(hookRequest{body: fmt.Sprintf(`{"versions":{"g":"1.0.%d"}}`, i)})
		if rec.Code != http.StatusAccepted {
			t.Fatalf("request %d = %d %s", i+1, rec.Code, rec.Body)
		}
	}
	rec := f.fire(hookRequest{body: `{"versions":{"g":"1.0.11"}}`})
	if rec.Code != http.StatusTooManyRequests || rec.Header().Get("Retry-After") == "" {
		t.Fatalf("the 11th = %d, headers %v", rec.Code, rec.Header())
	}
	f.keys.reads = 0
	// Someone without the key cannot use up the limit of the legitimate sender.
	f.now = f.now.Add(2 * time.Minute)
	for i := 0; i < 30; i++ {
		f.fire(hookRequest{body: goodBody, signature: "sha256=" + strings.Repeat("0", 64)})
	}
	if rec := f.fire(hookRequest{body: `{"versions":{"g":"1.0.12"}}`}); rec.Code != http.StatusAccepted {
		t.Errorf("unsigned requests must not count against the limit: %d %s", rec.Code, rec.Body)
	}
}

func TestNothingInTheBodyCanChooseTheEnvironmentTheServicesOrTheJob(t *testing.T) {
	f := newWebhookFixture(t)
	for name, body := range map[string]string{
		"environment": `{"versions":{"g":"1.0.7"},"environment":"prod-1"}`,
		"services":    `{"versions":{"g":"1.0.7"},"services":["s1"]}`,
		"job":         `{"versions":{"g":"1.0.7"},"job":"hotfix"}`,
		"selection":   `{"selection":{"g":{"version":"1.0.7","services":{"s1":""}}}}`,
		"start":       `{"versions":{"g":"1.0.7"},"start":false}`,
		"two objects": `{"versions":{"g":"1.0.7"}}{"versions":{"g":"1.0.8"}}`,
		"not json":    `versions`,
		"empty":       ``,
	} {
		rec := f.fire(hookRequest{body: body})
		if rec.Code != http.StatusBadRequest {
			t.Errorf("%s: status = %d %s, want 400", name, rec.Code, rec.Body)
		}
	}
	f.now = f.now.Add(2 * time.Minute) // a new minute: every signed request counts against the limit
	// An input that the job does not declare, a group it lacks and a version
	// that breaks its pattern are the problems a person would get.
	for name, body := range map[string]string{
		"an input the job lacks": `{"versions":{"g":"1.0.7"},"inputs":{"environment":"prod-1"}}`,
		"a group the job lacks":  `{"versions":{"nope":"1.0.7"}}`,
		"a bad version":          `{"versions":{"g":"latest"}}`,
		"no version":             `{}`,
	} {
		rec := f.fire(hookRequest{body: body})
		if rec.Code != http.StatusUnprocessableEntity {
			t.Errorf("%s: status = %d %s, want 422", name, rec.Code, rec.Body)
		}
	}
	if f.runs() != 0 {
		t.Errorf("runs = %d, none may start", f.runs())
	}
}

func TestASwitchedOffWebhookRefusesEvenWhenSigned(t *testing.T) {
	f := newWebhookFixture(t)
	if err := store.SetTriggerState(context.Background(), f.pool, f.hookID, "off", "", "switched off"); err != nil {
		t.Fatal(err)
	}
	if rec := f.fire(hookRequest{body: goodBody}); rec.Code != http.StatusConflict {
		t.Errorf("status = %d, want 409", rec.Code)
	}
	if f.runs() != 0 {
		t.Error("an off trigger starts nothing")
	}
}

func TestTheSecretAndTheBodyNeverReachTheLogOrTheAnswer(t *testing.T) {
	f := newWebhookFixture(t)
	hostile := `{"versions":{"g":"1.0.7\u001b[31m forged log line"},"inputs":{"x":"` + webhookSecretValue + `"}}`
	f.fire(hookRequest{body: hostile})
	f.fire(hookRequest{body: goodBody, signature: "sha256=" + strings.Repeat("0", 64)})
	f.keys.err = errors.New("AccessDenied " + webhookSecretValue)
	rec := f.fire(hookRequest{body: goodBody})
	logged := f.logs.String()
	for _, secret := range []string{webhookSecretValue, "forged log line", strings.Repeat("0", 64)} {
		if strings.Contains(logged, secret) || strings.Contains(rec.Body.String(), secret) {
			t.Errorf("%q reached the log or an answer", secret)
		}
	}
}

func TestTheWebhookRouteAcceptsNoSessionAndNeedsNoOrigin(t *testing.T) {
	f := newWebhookFixture(t)
	rec := f.fire(hookRequest{body: goodBody})
	if rec.Code != http.StatusAccepted {
		t.Fatalf("a signed request without a session or origin = %d", rec.Code)
	}
	// A bearer token is not a substitute for the signature.
	req := httptest.NewRequest("POST", fmt.Sprintf("/api/v1/triggers/%d/fire", f.hookID), strings.NewReader(goodBody))
	req.Header.Set("Authorization", "Bearer "+f.adminToken)
	out := httptest.NewRecorder()
	f.handler.ServeHTTP(out, req)
	if out.Code != http.StatusUnauthorized {
		t.Errorf("a token without a signature = %d", out.Code)
	}
}

// A request that created no run must not use up its replay record: the sender
// retries the same signed request and it has to be able to succeed.
func TestARequestThatStartedNothingCanBeSentAgain(t *testing.T) {
	f := newWebhookFixture(t)
	ctx := context.Background()
	if err := store.SetTriggerState(ctx, f.pool, f.hookID, "off", "", "switched off"); err != nil {
		t.Fatal(err)
	}
	if rec := f.fire(hookRequest{body: goodBody}); rec.Code != http.StatusConflict {
		t.Fatalf("an off trigger = %d", rec.Code)
	}
	if err := store.SetTriggerState(ctx, f.pool, f.hookID, "active", "", ""); err != nil {
		t.Fatal(err)
	}
	if rec := f.fire(hookRequest{body: goodBody}); rec.Code != http.StatusAccepted {
		t.Fatalf("the same signed request after the trigger is on = %d %s, want 202", rec.Code, rec.Body)
	}
	var seen int
	if err := f.pool.QueryRow(ctx, "SELECT count(*) FROM trigger_webhook_seen").Scan(&seen); err != nil || seen != 1 {
		t.Errorf("replay records = %d, %v; one request was accepted", seen, err)
	}
}

// Concurrent signed requests cannot get past the limit of ten a minute.
func TestConcurrentSignedRequestsCannotExceedTheRateLimit(t *testing.T) {
	f := newWebhookFixture(t)
	const sent = 25
	codes := make(chan int, sent)
	var wg sync.WaitGroup
	for i := 0; i < sent; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			codes <- f.fire(hookRequest{body: fmt.Sprintf(`{"versions":{"g":"1.0.%d"}}`, i)}).Code
		}()
	}
	wg.Wait()
	close(codes)
	accepted, limited := 0, 0
	for code := range codes {
		switch code {
		case http.StatusAccepted:
			accepted++
		case http.StatusTooManyRequests:
			limited++
		}
	}
	if accepted != webhookPerMinute || limited != sent-webhookPerMinute {
		t.Errorf("accepted %d, limited %d of %d concurrent requests; want %d and %d", accepted, limited, sent, webhookPerMinute, sent-webhookPerMinute)
	}
	if f.runs() != webhookPerMinute {
		t.Errorf("runs = %d", f.runs())
	}
}

// The stand-in key is public in the source, so a request signed with it must
// be refused like any other bad signature: for an id that is not there, for a
// trigger that is not a webhook and for one whose secret cannot be read.
func TestARequestSignedWithTheStandInKeyIsRefused(t *testing.T) {
	f := newWebhookFixture(t)
	reference := f.fire(hookRequest{body: goodBody, signature: "sha256=" + strings.Repeat("0", 64)})
	stand := string(standInKey)
	for name, r := range map[string]hookRequest{
		"an unknown id":             {id: f.hookID + 1000, body: goodBody, key: stand},
		"a trigger of another kind": {id: f.newVersionID, body: goodBody, key: stand},
	} {
		if rec := f.fire(r); rec.Code != http.StatusUnauthorized || rec.Body.String() != reference.Body.String() {
			t.Errorf("%s signed with the stand-in key: %d %s", name, rec.Code, rec.Body)
		}
	}
	f.keys.err = errors.New("AccessDeniedException")
	if rec := f.fire(hookRequest{body: goodBody, key: stand}); rec.Code != http.StatusUnauthorized || rec.Body.String() != reference.Body.String() {
		t.Errorf("an unreadable secret, signed with the stand-in key: %d %s", rec.Code, rec.Body)
	}
	if f.runs() != 0 {
		t.Errorf("runs = %d, nothing may start", f.runs())
	}
}
