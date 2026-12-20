package runcode

import (
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	s3types "github.com/aws/aws-sdk-go-v2/service/s3/types"

	"github.com/rcss-labs/yumdrake/internal/queue"
	"github.com/rcss-labs/yumdrake/internal/spec"
	"github.com/rcss-labs/yumdrake/internal/steps/pin"
	"github.com/rcss-labs/yumdrake/internal/steps/resolve"
	"github.com/rcss-labs/yumdrake/internal/workspace"
)

// variables are what the code receives as environment variables: the built-in
// YD_* values, one YD_VAR_<NAME> for each var of the service's environment, and
// the step's own env. Nothing else reaches the code.
func (l *leg) variables() ([]Var, *queue.Outcome) {
	if l.asTask {
		vars, out := l.builtinVars()
		if out != nil {
			return nil, out
		}
		return append(vars, l.taskVars...), nil
	}
	vars, out := l.builtinVars()
	if out != nil {
		return nil, out
	}
	return vars, nil
}

// builtinVars are the YD_* values every task gets: the run's, the leg's and the
// service environment's vars.
func (l *leg) builtinVars() ([]Var, *queue.Outcome) {
	run := l.task.Run
	vars := []Var{
		{"YD_ENV", run.Environment}, {"YD_LABEL", run.Label}, {"YD_SERVICE", l.task.Leg.Service},
		{"YD_VERSION", l.task.Leg.Version}, {"YD_ACCOUNT", run.AWSAccount}, {"YD_RUN", strconv.FormatInt(run.ID, 10)},
	}
	if l.x.d.Inventory != nil {
		inventory, err := l.x.d.Inventory(l.ctx, run.InventorySnapshotID)
		if err != nil {
			l.env.Log("error", "The inventory the run was planned against could not be read.")
			out := end("failed", "could not read the inventory the run was planned against", resolve.ErrorDetail("reading the inventory", err))
			return nil, &out
		}
		own := inventory.Services[l.task.Leg.Service].Environments[run.Environment].Vars
		for _, name := range sortedKeys(own) {
			vars = append(vars, Var{"YD_VAR_" + strings.ToUpper(name), own[name]})
		}
	}
	for _, name := range sortedKeys(l.plan.Env) {
		if strings.HasPrefix(name, "YD_") || strings.HasPrefix(name, "AWS_") {
			l.env.Log("error", "The step sets "+name+", a name Yumdrake reserves.")
			out := end("failed", "the step's env sets "+name+", a name Yumdrake reserves", "")
			return nil, &out
		}
		vars = append(vars, Var{name, l.plan.Env[name]})
	}
	return vars, nil
}

// input is one workspace entry the task downloads.
type input struct {
	Entry workspace.Entry
	// At is the identity the producing step recorded and the entry was verified
	// to have: the download is signed for exactly this object. ETag is At's
	// without its quotes, and KMS says it is not a content hash.
	At   workspace.At
	ETag string
	KMS  bool
}

// inputs lists the workspace entries the step is given: those that cover its
// path (the path itself, a folder above it, or entries below it), or all of
// them when the step runs at the workspace root, and that a step it needs
// (directly or through others, in its group) wrote. An entry only a step it does
// not wait for wrote is not given. Each entry given is held to what its producing
// step recorded (pin.Verify) before any task starts: an entry that is not that
// object is refused, and the link the task downloads it by is signed for it.
func (l *leg) inputs() ([]input, *queue.Outcome) {
	if l.asTask {
		return l.taskInputs()
	}
	entries, err := l.ws.List(l.ctx)
	if err != nil {
		l.env.Log("error", "The workspace could not be listed ("+codeOf(err)+").")
		out := end("unknown", "could not list the workspace", resolve.ErrorDetail("the workspace", err))
		if l.ctx.Err() == nil {
			out.State = "failed"
		}
		return nil, &out
	}
	var job spec.Job
	if err := json.Unmarshal(l.task.Run.JobSnapshot, &job); err != nil {
		l.env.Log("error", "The run's job could not be read.")
		out := end("failed", "the run's job could not be read", "")
		return nil, &out
	}
	var inputs []input
	seen := map[string]bool{}
	for _, entry := range entries {
		if l.dir != "" && !spec.WorkspaceUnder(entry.Path, l.dir) {
			continue
		}
		if seen[entry.Path] || len(job.WorkspaceWriters(l.stepName, entry.Path)) == 0 {
			continue
		}
		seen[entry.Path] = true
		pinned, at, err := pin.Verify(l.ctx, l.env, l.ws, l.task.Run, l.stepName, l.task.Leg.Service, entry.Path)
		if err != nil {
			var changed *workspace.ErrChanged
			if errors.As(err, &changed) && l.ownsAlready(entry.Path) {
				// This step's own earlier attempt rewrote a path it also reads: its
				// task has already started, so the entry is not given to a new one.
				l.env.Log("warn", "The workspace entry "+entry.Path+" was rewritten by an earlier attempt of this step; it is not given to a new task.")
				continue
			}
			return nil, l.inputRefused(entry.Path, err)
		}
		in, out := l.headInput(pinned, at)
		if out != nil {
			return nil, out
		}
		inputs = append(inputs, in)
	}
	sort.Slice(inputs, func(i, j int) bool { return inputs[i].Entry.Path < inputs[j].Entry.Path })
	return inputs, nil
}

// headInput checks that the entry is still the object at (If-Match) and returns
// it as an input the task downloads by a link signed for exactly that object.
func (l *leg) headInput(entry workspace.Entry, at workspace.At) (input, *queue.Outcome) {
	head, err := l.x.d.Store.HeadObject(l.ctx, &s3.HeadObjectInput{Bucket: aws.String(l.ws.Bucket()), Key: aws.String(keyOf(l.ws, entry)), IfMatch: aws.String(at.ETag), VersionId: versionOf(at)})
	if err != nil {
		if isPreconditionFailed(err) {
			return input{}, l.inputRefused(entry.Path, &workspace.ErrChanged{Path: entry.Path})
		}
		l.env.Log("error", "The workspace entry "+entry.Path+" could not be read ("+codeOf(err)+").")
		out := end("failed", "could not read the workspace entry "+entry.Path, resolve.ErrorDetail("the workspace", err))
		return input{}, &out
	}
	return input{
		Entry: entry, At: at, ETag: strings.Trim(at.ETag, `"`),
		KMS: head.ServerSideEncryption == s3types.ServerSideEncryptionAwsKms || head.ServerSideEncryption == s3types.ServerSideEncryptionAwsKmsDsse,
	}, nil
}

// taskInputs are the entries a Task is given: its Reads, each of which a step
// this step needs must have written and each held to what that step recorded,
// and its Own entries, held to what an earlier phase of the leg confirmed. A
// path that is both is given once, pinned as a read.
func (l *leg) taskInputs() ([]input, *queue.Outcome) {
	var job spec.Job
	if err := json.Unmarshal(l.task.Run.JobSnapshot, &job); err != nil {
		l.env.Log("error", "The run's job could not be read.")
		out := end("failed", "the run's job could not be read", "")
		return nil, &out
	}
	var inputs []input
	seen := map[string]bool{}
	for _, path := range l.reads {
		if seen[path] {
			continue
		}
		seen[path] = true
		if len(job.WorkspaceWriters(l.stepName, path)) == 0 {
			l.env.Log("error", "No step this step needs wrote "+path+".")
			out := end("failed", "no step this step needs wrote "+path, "")
			return nil, &out
		}
		pinned, at, err := pin.Verify(l.ctx, l.env, l.ws, l.task.Run, l.stepName, l.task.Leg.Service, path)
		if err != nil {
			return nil, l.inputRefused(path, err)
		}
		in, out := l.headInput(pinned, at)
		if out != nil {
			return nil, out
		}
		inputs = append(inputs, in)
	}
	for _, own := range l.own {
		if seen[own.Path] {
			continue
		}
		seen[own.Path] = true
		entry := workspace.Entry{Path: own.Path, Kind: workspace.Kind(own.Kind), Size: own.Size, ETag: own.ETag, VersionID: own.VersionID}
		in, out := l.headInput(entry, workspace.At{ETag: own.ETag, VersionID: own.VersionID})
		if out != nil {
			return nil, out
		}
		inputs = append(inputs, in)
	}
	sort.Slice(inputs, func(i, j int) bool { return inputs[i].Entry.Path < inputs[j].Entry.Path })
	return inputs, nil
}

// ownsAlready says path is one this step keeps and an earlier attempt of the leg
// already started a task, which may have written it.
func (l *leg) ownsAlready(path string) bool {
	if l.st.Marks == nil {
		return false
	}
	for _, keep := range l.keep {
		if spec.WorkspaceCovers(keep, path) {
			return true
		}
	}
	return false
}

// inputRefused ends the step before any task starts: nothing was changed.
func (l *leg) inputRefused(path string, err error) *queue.Outcome {
	var unverified *pin.ErrCannotVerify
	var changed *workspace.ErrChanged
	if errors.As(err, &unverified) || errors.As(err, &changed) {
		l.env.Log("error", err.Error()+".")
		out := end("failed", err.Error(), "")
		return &out
	}
	l.env.Log("error", "The workspace entry "+path+" could not be read ("+codeOf(err)+").")
	out := end("unknown", "could not read the workspace entry "+path, resolve.ErrorDetail("the workspace", err))
	if l.ctx.Err() == nil {
		out.State = "failed"
	}
	return &out
}

func keyOf(ws *workspace.Workspace, e workspace.Entry) string {
	if e.Kind == workspace.Folder {
		return ws.FolderKey(e.Path)
	}
	return ws.FileKey(e.Path)
}

func versionOf(at workspace.At) *string {
	if at.VersionID == "" {
		return nil
	}
	return aws.String(at.VersionID)
}

// prepared is what a task needs, ready to hand to RunTask.
type prepared struct {
	command string
	links   []string
}

// prepare writes the bootstrap script into the workspace and returns the
// command that fetches it. Every link lives as long as the step may run, but
// never past the credentials that signed it.
func (l *leg) prepare(spot int, inputs []input, vars []Var) (prepared, *queue.Outcome) {
	fail := func(state, short string, err error) (prepared, *queue.Outcome) {
		l.env.Log("error", short+" ("+codeOf(err)+").")
		out := end(state, short, resolve.ErrorDetail("preparing the task", err))
		return prepared{}, &out
	}
	remaining := l.deadline.Sub(l.x.d.Clock.Now())
	lifetime := max(remaining, 0) + linkMargin
	left, limited, err := l.x.d.Presign.CredentialLife(l.ctx)
	if err != nil {
		return fail("failed", "could not tell how long the runner's AWS credentials last", err)
	}
	if refresher, ok := l.x.d.Presign.(CredentialRefresher); ok && limited && left < lifetime {
		// The SDK hands out cached role credentials until shortly before they
		// expire, so the life seen here can be far below what new ones give.
		refresher.RefreshCredentials(l.ctx)
		if left, limited, err = l.x.d.Presign.CredentialLife(l.ctx); err != nil {
			return fail("failed", "could not tell how long the runner's AWS credentials last", err)
		}
	}
	if limited {
		if left < minLinkLife {
			l.env.Log("error", "The runner's AWS credentials expire in "+left.Round(time.Second).String()+"; the task's links would not outlive the task.")
			out := end("failed", "the runner's AWS credentials expire too soon to start the code",
				"they expire in "+left.Round(time.Second).String()+"; the links the task uses are signed with them, so the runner's role session must last longer than the longest run-code step")
			return prepared{}, &out
		}
		if left < lifetime {
			l.env.Log("warn", "The runner's AWS credentials expire in "+left.Round(time.Second).String()+", before the step's timeout; the task must finish its file transfers by then.")
			lifetime = left
		}
	}
	lifetime = lifetime.Round(time.Second)

	// Scripts of earlier attempts hold links that may still be live: they go
	// before a new one is written.
	l.scriptsPending = true
	l.removeScripts()

	var p prepared
	remember := func(link string) string { p.links = append(p.links, link); return link }
	in := BootstrapInput{Dir: l.dir, Vars: vars, Code: l.code}
	for _, secret := range l.secrets {
		in.SecretNames = append(in.SecretNames, secret.Env)
	}
	for _, input := range inputs {
		link, err := l.x.d.Presign.GetAt(l.ctx, l.ws.Bucket(), keyOf(l.ws, input.Entry), input.At, lifetime)
		if err != nil {
			return fail("failed", "could not sign a link for "+input.Entry.Path, err)
		}
		in.Downloads = append(in.Downloads, Download{Path: input.Entry.Path, Folder: input.Entry.Kind == workspace.Folder, URL: remember(link.URL), Headers: link.Headers})
	}
	for _, keep := range l.keep {
		fileLink, err := l.x.d.Presign.Put(l.ctx, l.ws.Bucket(), l.ws.FileKey(keep), lifetime)
		if err != nil {
			return fail("failed", "could not sign a link for "+keep, err)
		}
		folderLink, err := l.x.d.Presign.Put(l.ctx, l.ws.Bucket(), l.ws.FolderKey(keep), lifetime)
		if err != nil {
			return fail("failed", "could not sign a link for "+keep, err)
		}
		in.Uploads = append(in.Uploads, Upload{Path: keep, FileURL: remember(fileLink), FolderURL: remember(folderLink)})
	}
	if l.declaresOutputs() {
		link, err := l.x.d.Presign.Put(l.ctx, l.ws.Bucket(), l.outputsKey(spot), lifetime)
		if err != nil {
			return fail("failed", "could not sign a link for the outputs file", err)
		}
		in.Outputs = &OutputsUpload{URL: remember(link)}
	}
	script, err := Bootstrap(in)
	if err != nil {
		l.env.Log("error", "The task's script could not be made: "+err.Error()+".")
		out := end("failed", "the task's script could not be made: "+err.Error(), "")
		return prepared{}, &out
	}
	scriptKey := fmt.Sprintf("%ssteps/%d-%d-%d%s/bootstrap.sh", l.ws.Prefix(), l.task.Leg.ID, l.task.Leg.Attempt, spot, strings.ReplaceAll(l.tryTag(), ":", "-"))
	if _, err := workspace.Upload(l.ctx, l.x.d.Store, l.ws.Bucket(), scriptKey, strings.NewReader(script), 16<<20); err != nil {
		return fail("failed", "could not store the task's script in the workspace", err)
	}
	l.scriptsPending = true
	// The start command is the one link that can be read from the task's
	// description: it lives only long enough for a task to start.
	link, err := l.x.d.Presign.Get(l.ctx, l.ws.Bucket(), scriptKey, min(lifetime, bootstrapLinkLife))
	if err != nil {
		return fail("failed", "could not sign a link for the task's script", err)
	}
	// If the script is cut short, sh would run what arrived: it goes to a file
	// first, and a failed download is its own exit status.
	p.command = startCommand(remember(link))
	if len(p.command) > maxOverrideChars-200 {
		out := end("failed", "the task's start command is longer than ECS allows",
			fmt.Sprintf("%d characters; ECS allows %d for all overrides", len(p.command), maxOverrideChars))
		return prepared{}, &out
	}
	l.links = append(l.links, p.links...)
	return p, nil
}

// startCommand is the task's start command: it downloads the script at link to
// a file and runs it. The HTTP status is read rather than curl's exit status,
// because some curl builds exit 0 after an HTTP error when --retry is set, and
// sh would then run the error page.
func startCommand(link string) string {
	return fmt.Sprintf(`f=$(mktemp "${TMPDIR:-/tmp}/yd-boot.XXXXXX") || exit %[1]d; c=$(curl -sS --retry 3 -o "$f" -w '%%{http_code}' %[2]s) || exit %[1]d; case $c in (2??) ;; (*) echo "curl: the server answered HTTP $c" >&2; exit %[1]d;; esac; exec sh "$f"`,
		StatusFetch, quote(link))
}
