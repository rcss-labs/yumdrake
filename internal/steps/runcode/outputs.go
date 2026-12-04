package runcode

import (
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	s3types "github.com/aws/aws-sdk-go-v2/service/s3/types"

	"github.com/rcss-labs/yumdrake/internal/queue"
	"github.com/rcss-labs/yumdrake/internal/spec"
	"github.com/rcss-labs/yumdrake/internal/steps/resolve"
)

// The outputs of a step travel like a kept path: the start-up script uploads
// the file YUMDRAKE_OUTPUTS through a link for one key, and the runner reads it
// from the workspace once the code has exited 0. The key is made for one try
// and one Spot attempt of the leg, so an object an interrupted task left is
// never taken for the answer of the attempt that succeeded. The values are not
// secret, but a value that holds one is refused (see refuseSecretOutputs).

// outputsKey is where the task of one Spot attempt uploads its outputs file.
// It lies beside the start-up scripts, outside the workspace's files and
// folders, so no step reads it as an input.
func (l *leg) outputsKey(spot int) string {
	return fmt.Sprintf("%ssteps/%d-outputs-%d%s", l.ws.Prefix(), l.task.Leg.ID, spot, strings.ReplaceAll(l.tryTag(), ":", "-"))
}

// declaresOutputs says whether the step lists outputs.
func (l *leg) declaresOutputs() bool { return len(l.step.Outputs) > 0 }

// collectOutputs reads, checks and logs the outputs of the task of this Spot
// attempt, after its code exited 0. Nothing is stored for a file with any
// problem, and no value is put in a log line or a failure that is not an
// accepted output.
func (l *leg) collectOutputs(spot int) *queue.Outcome {
	key := l.outputsKey(spot)
	data, found, err := l.readOutputsFile(key)
	// The object stays: a runner that takes over a finished attempt reads it
	// again. The run's workspace is deleted when the run ends, with the bucket's
	// lifecycle rule behind it (an interrupted attempt's object goes at once).
	switch {
	case err != nil:
		l.env.Log("error", "The outputs file could not be read from the workspace ("+codeOf(err)+").")
		out := end("unknown", "could not read the outputs file from the workspace", resolve.ErrorDetail("the workspace", err))
		if l.ctx.Err() == nil {
			out.State = "failed"
		}
		return &out
	case !found:
		l.env.Log("error", "The code finished, but the outputs file is not in the workspace.")
		out := end("failed", "the code finished but its outputs file is missing from the workspace", "")
		return &out
	}
	values, err := spec.ParseOutputsFile(l.step.Outputs, data)
	if err != nil {
		l.env.Log("error", redact(l.masks.apply("The outputs file is not valid: "+err.Error()+"."), l.links))
		out := end("failed", "the outputs file is not valid: "+err.Error(), "")
		return &out
	}
	for _, name := range l.step.Outputs {
		if l.masks.holds(values[name]) {
			l.dropOutputsFile(key) // a refused value must not stay around
			message := fmt.Sprintf("output %q holds the value of a secret", name)
			l.env.Log("error", message+"; no output of this step was kept.")
			out := end("failed", message, "a value that holds a secret of the step is refused, and no output of the step is kept")
			return &out
		}
	}
	for _, name := range l.step.Outputs {
		if l.holdsSignedLink(values[name]) {
			l.dropOutputsFile(key)
			message := fmt.Sprintf("output %q holds a signed link", name)
			l.env.Log("error", message+"; no output of this step was kept.")
			out := end("failed", message, "a value that holds one of the links made for this task, or a signature parameter, is refused, and no output of the step is kept")
			return &out
		}
	}
	l.outputs = values
	parts := make([]string, 0, len(l.step.Outputs))
	for _, name := range l.step.Outputs {
		parts = append(parts, name+"="+values[name])
	}
	l.env.Log("ok", "Outputs: "+strings.Join(parts, ", "))
	return nil
}

// readOutputsFile reads the object, at most one byte more than the limit, so
// that a file the code made huge is refused without being read whole.
func (l *leg) readOutputsFile(key string) (data []byte, found bool, err error) {
	callCtx, cancel := l.callContext()
	defer cancel()
	got, err := l.x.d.Store.GetObject(callCtx, &s3.GetObjectInput{Bucket: aws.String(l.ws.Bucket()), Key: aws.String(key)})
	if err != nil {
		var missing *s3types.NoSuchKey
		if errors.As(err, &missing) || resolve.ErrorCode(err) == "NoSuchKey" || resolve.ErrorCode(err) == "NotFound" {
			return nil, false, nil
		}
		return nil, false, err
	}
	defer func() { _ = got.Body.Close() }()
	data, err = io.ReadAll(io.LimitReader(got.Body, int64(spec.MaxOutputsFileBytes)+1))
	if err != nil {
		return nil, false, err
	}
	return data, true, nil
}

// dropOutputsFile deletes the object of an outputs file, best effort.
func (l *leg) dropOutputsFile(key string) {
	callCtx, cancel := l.callContext()
	defer cancel()
	_, _ = l.x.d.Store.DeleteObjects(callCtx, &s3.DeleteObjectsInput{
		Bucket: aws.String(l.ws.Bucket()),
		Delete: &s3types.Delete{Objects: []s3types.ObjectIdentifier{{Key: aws.String(key)}}, Quiet: aws.Bool(true)},
	})
}

// holds says whether the text contains a secret of the step: the value, one
// line of it, or the base64 of either, as the masker finds them. A value that
// merely is a secret is the plain case; one that has a secret inside it (a
// link with a password in it) is refused too, since showing it shows the secret.
func (m *masker) holds(text string) bool {
	if m == nil || text == "" {
		return false
	}
	for _, needle := range m.needles {
		if strings.Contains(text, needle) {
			return true
		}
	}
	return false
}

// holdsSignedLink says whether a value has a link this leg signed or a signature
// parameter, which the log never shows. Other addresses are fine as outputs.
func (l *leg) holdsSignedLink(text string) bool {
	for _, link := range l.links {
		if strings.Contains(text, link) {
			return true
		}
	}
	return paramPattern.MatchString(text)
}
