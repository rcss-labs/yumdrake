package runcode

import (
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
	"github.com/rcss-labs/yumdrake/internal/steps/resolve"
	"github.com/rcss-labs/yumdrake/internal/workspace"
)

// variables are what the code receives as environment variables: the built-in
// YD_* values, one YD_VAR_<NAME> for each var of the service's environment, and
// the step's own env. Nothing else reaches the code.
func (l *leg) variables() ([]Var, *queue.Outcome) {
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
	// ETag is the stored object's ETag, and KMS says it is not a content hash.
	ETag string
	KMS  bool
}

// inputs lists the workspace entries the step may read: those that cover its
// path (the path itself, a folder above it, or entries below it), or all of
// them when the step runs at the workspace root. Entries are the declared
// inputs: nothing else of the workspace is given to the code.
func (l *leg) inputs() ([]input, *queue.Outcome) {
	entries, err := l.ws.List(l.ctx)
	if err != nil {
		l.env.Log("error", "The workspace could not be listed ("+codeOf(err)+").")
		out := end("unknown", "could not list the workspace", resolve.ErrorDetail("the workspace", err))
		if l.ctx.Err() == nil {
			out.State = "failed"
		}
		return nil, &out
	}
	var inputs []input
	for _, entry := range entries {
		if l.plan.Path != "" && !spec.WorkspaceUnder(entry.Path, l.plan.Path) {
			continue
		}
		key := l.ws.FileKey(entry.Path)
		if entry.Kind == workspace.Folder {
			key = l.ws.FolderKey(entry.Path)
		}
		head, err := l.x.d.Store.HeadObject(l.ctx, &s3.HeadObjectInput{Bucket: aws.String(l.ws.Bucket()), Key: aws.String(key)})
		if err != nil {
			l.env.Log("error", "The workspace entry "+entry.Path+" could not be read ("+codeOf(err)+").")
			out := end("failed", "could not read the workspace entry "+entry.Path, resolve.ErrorDetail("the workspace", err))
			return nil, &out
		}
		inputs = append(inputs, input{
			Entry: entry, ETag: strings.Trim(aws.ToString(head.ETag), `"`),
			KMS: head.ServerSideEncryption == s3types.ServerSideEncryptionAwsKms || head.ServerSideEncryption == s3types.ServerSideEncryptionAwsKmsDsse,
		})
	}
	sort.Slice(inputs, func(i, j int) bool { return inputs[i].Entry.Path < inputs[j].Entry.Path })
	return inputs, nil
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
	in := BootstrapInput{Dir: l.plan.Path, Vars: vars, Code: l.step.Code}
	for _, input := range inputs {
		key := l.ws.FileKey(input.Entry.Path)
		if input.Entry.Kind == workspace.Folder {
			key = l.ws.FolderKey(input.Entry.Path)
		}
		link, err := l.x.d.Presign.Get(l.ctx, l.ws.Bucket(), key, lifetime)
		if err != nil {
			return fail("failed", "could not sign a link for "+input.Entry.Path, err)
		}
		in.Downloads = append(in.Downloads, Download{Path: input.Entry.Path, Folder: input.Entry.Kind == workspace.Folder, URL: remember(link)})
	}
	for _, keep := range l.plan.Keep {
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
	script, err := Bootstrap(in)
	if err != nil {
		l.env.Log("error", "The task's script could not be made: "+err.Error()+".")
		out := end("failed", "the task's script could not be made: "+err.Error(), "")
		return prepared{}, &out
	}
	scriptKey := fmt.Sprintf("%ssteps/%d-%d-%d/bootstrap.sh", l.ws.Prefix(), l.task.Leg.ID, l.task.Leg.Attempt, spot)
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
	p.command = fmt.Sprintf(`f=$(mktemp "${TMPDIR:-/tmp}/yd-boot.XXXXXX") || exit %[1]d; curl -fsS --retry 3 -o "$f" %[2]s || exit %[1]d; exec sh "$f"`,
		StatusFetch, quote(remember(link)))
	if len(p.command) > maxOverrideChars-200 {
		out := end("failed", "the task's start command is longer than ECS allows",
			fmt.Sprintf("%d characters; ECS allows %d for all overrides", len(p.command), maxOverrideChars))
		return prepared{}, &out
	}
	l.links = append(l.links, p.links...)
	return p, nil
}
