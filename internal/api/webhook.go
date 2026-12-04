package api

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/rcss-labs/yumdrake/internal/engine"
	"github.com/rcss-labs/yumdrake/internal/spec"
	"github.com/rcss-labs/yumdrake/internal/store"
)

const (
	// webhookMaxBody is the largest request body a webhook takes.
	webhookMaxBody = 16 << 10
	// webhookSkew is how far the request's timestamp may be from the server's clock.
	webhookSkew = 5 * time.Minute
	// webhookPerMinute is how many requests a trigger accepts a minute.
	webhookPerMinute = 10

	headerWebhookSignature = "X-Yumdrake-Signature"
	headerWebhookTimestamp = "X-Yumdrake-Timestamp"
	signaturePrefix        = "sha256="
)

// WebhookKeyReader reads the value that signs a webhook trigger's requests,
// from the secret whose ARN is given. The value is never logged or stored.
type WebhookKeyReader interface {
	Key(ctx context.Context, secretARN string) ([]byte, error)
}

// unsignedAnswer is what every request that does not hold the credential
// gets, whatever was wrong with it: an unknown trigger, a trigger of another
// kind, a missing or bad signature, a secret that does not exist or cannot be
// read. Nothing tells them apart.
func unsignedAnswer(w http.ResponseWriter) {
	writeError(w, http.StatusUnauthorized, codeUnauthorized, "the request is not signed correctly")
}

// webhookBody is the one JSON object a webhook request carries. Unknown fields
// are refused, so a body can never set the environment, the services or the job.
type webhookBody struct {
	// Versions maps a group of the job to the version to deploy there.
	Versions map[string]string `json:"versions"`
	// Inputs answers the job's inputs.
	Inputs map[string]any `json:"inputs"`
}

// fireTrigger answers POST /api/v1/triggers/{id}/fire, the one write of the API
// that has no session and no token: the signature is the credential. It
// works in this order, each step cheaper than the next and none expensive
// before the signature holds: read the body through a size limit; check the
// timestamp; find the trigger and its key (a trigger that is not there is
// checked against a stand-in key, so the answer and the work are the same);
// compare the HMAC-SHA256 of "<timestamp>.<raw body>" in constant time; apply
// the rate limit; refuse a replay; only then parse the body and ask the
// engine for the run.
func (s *server) fireTrigger(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, webhookMaxBody)
	raw, err := io.ReadAll(r.Body)
	if err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			writeError(w, http.StatusRequestEntityTooLarge, codeInvalid, "the request body is larger than 16 KiB")
			return
		}
		invalid(w, "the request body could not be read")
		return
	}
	now := s.Now()
	timestamp := r.Header.Get(headerWebhookTimestamp)
	if !timestampWithinSkew(timestamp, now) {
		writeError(w, http.StatusUnauthorized, codeUnauthorized, "the timestamp is missing or more than 5 minutes from the server's time")
		return
	}

	id, idOK := pathID(r)
	key, trigger, found := s.webhookKey(r.Context(), id, idOK)
	if !signatureHolds(key, timestamp, raw, r.Header.Get(headerWebhookSignature)) || !found {
		unsignedAnswer(w)
		return
	}

	recent, err := store.CountWebhookRequestsSince(r.Context(), s.Pool, trigger.ID, now.Add(-time.Minute))
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	if recent >= webhookPerMinute {
		w.Header().Set("Retry-After", "60")
		writeError(w, http.StatusTooManyRequests, codeTooMany, "this trigger takes at most 10 requests a minute")
		return
	}
	digest := sha256.Sum256([]byte(timestamp + "." + string(raw)))
	fresh, err := store.RecordWebhookSeen(r.Context(), s.Pool, trigger.ID, digest[:], now)
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	if !fresh {
		writeError(w, http.StatusConflict, codeConflict, "this signed request was already accepted; sign a new one with a new timestamp")
		return
	}

	var body webhookBody
	if !decodeWebhookBody(w, raw, &body) {
		return
	}
	inputs, err := inputTexts(body.Inputs)
	if err != nil {
		s.engineError(w, r, err)
		return
	}
	run, err := s.Runs.FireWebhook(r.Context(), trigger.ID, engine.WebhookFire{Versions: body.Versions, Inputs: inputs})
	var refused *engine.TriggerRefusedError
	switch {
	case errors.As(err, &refused) && refused.Inactive:
		writeError(w, http.StatusConflict, codeConflict, refused.Reason)
	case errors.As(err, &refused):
		unprocessable(w, refused.Reason)
	case errors.Is(err, engine.ErrNoSuchTrigger):
		unsignedAnswer(w)
	case err != nil:
		s.internalError(w, r, err)
	default:
		writeJSON(w, http.StatusAccepted, map[string]any{"run": map[string]any{
			"id": run.ID, "url": fmt.Sprintf("%s/runs/%d", s.PublicURL, run.ID)}})
	}
}

// decodeWebhookBody reads exactly one JSON object with known fields.
func decodeWebhookBody(w http.ResponseWriter, raw []byte, dst *webhookBody) bool {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	err := decoder.Decode(dst)
	if err == nil {
		if more := decoder.Decode(&struct{}{}); !errors.Is(more, io.EOF) {
			err = errors.New("the body must contain exactly one JSON object")
		}
	}
	if err != nil {
		invalid(w, "invalid request body: "+err.Error())
		return false
	}
	if problem := controlProblem(dst); problem != "" {
		invalid(w, problem)
		return false
	}
	return true
}

// timestampWithinSkew reads the header as a whole number of Unix seconds.
func timestampWithinSkew(header string, now time.Time) bool {
	if header == "" || len(header) > 12 {
		return false
	}
	for _, c := range header {
		if c < '0' || c > '9' {
			return false
		}
	}
	seconds, err := strconv.ParseInt(header, 10, 64)
	if err != nil {
		return false
	}
	return time.Unix(seconds, 0).Sub(now).Abs() <= webhookSkew
}

// standInKey signs for a trigger that is not there, so the comparison below is
// made all the same and takes as long.
var standInKey = bytes.Repeat([]byte{0x5a}, 32)

// webhookKey finds the trigger and its signing key. When anything is missing
// it returns the stand-in key and found false: the caller compares first and
// refuses afterwards, so nothing differs but the final decision.
func (s *server) webhookKey(ctx context.Context, id int64, idOK bool) (key []byte, trigger store.Trigger, found bool) {
	if !idOK {
		return standInKey, store.Trigger{}, false
	}
	trigger, err := store.GetTrigger(ctx, s.Pool, id)
	if err != nil || trigger.Kind != spec.TriggerWebhook {
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			s.Log.Error("could not read a webhook trigger", "trigger_id", id, "error", err.Error())
		}
		return standInKey, store.Trigger{}, false
	}
	name, err := s.secretNameOf(ctx, trigger)
	if err != nil {
		s.Log.Warn("a webhook trigger's job could not be read", "trigger_id", id)
		return standInKey, store.Trigger{}, false
	}
	secret, err := store.SecretByName(ctx, s.Pool, name)
	if err != nil {
		s.Log.Warn("a webhook trigger's secret is not defined", "trigger_id", id)
		return standInKey, store.Trigger{}, false
	}
	if s.WebhookKeys == nil {
		s.Log.Warn("webhook keys are not available", "trigger_id", id)
		return standInKey, store.Trigger{}, false
	}
	value, err := s.WebhookKeys.Key(ctx, secret.ARN)
	if err != nil || len(value) == 0 {
		s.Log.Warn("a webhook trigger's secret could not be read", "trigger_id", id) // the error is not logged: it may quote the value
		return standInKey, store.Trigger{}, false
	}
	return value, trigger, true
}

// secretNameOf is the secret the trigger's job names for it now: the job's
// file decides, so a changed secret takes effect (the definition check refuses
// the firing until it is switched on again).
func (s *server) secretNameOf(ctx context.Context, trigger store.Trigger) (string, error) {
	source, err := store.GetJobSource(ctx, s.Pool, trigger.JobSourceID)
	if err != nil {
		return "", err
	}
	var job spec.Job
	if err := json.Unmarshal(source.LastGood, &job); err != nil {
		return "", err
	}
	declared, ok := job.Trigger(trigger.Name)
	if !ok {
		return "", errors.New("the trigger is not in the job")
	}
	return declared.Secret, nil
}

// signatureHolds compares, in constant time, the signature given with the
// HMAC-SHA256 of "<timestamp>.<raw body>" under key. The header is
// "sha256=<hex>"; anything else does not hold.
func signatureHolds(key []byte, timestamp string, body []byte, header string) bool {
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(timestamp))
	mac.Write([]byte("."))
	mac.Write(body)
	expected := mac.Sum(nil)
	given, err := hex.DecodeString(strings.TrimPrefix(header, signaturePrefix))
	ok := err == nil && strings.HasPrefix(header, signaturePrefix)
	if !ok {
		given = make([]byte, len(expected)) // still compare, so a malformed header costs the same
	}
	return hmac.Equal(expected, given) && ok
}
