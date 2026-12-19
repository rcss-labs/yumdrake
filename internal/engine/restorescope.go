package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"

	"github.com/rcss-labs/yumdrake/internal/auth"
	"github.com/rcss-labs/yumdrake/internal/manifest"
	"github.com/rcss-labs/yumdrake/internal/spec"
	"github.com/rcss-labs/yumdrake/internal/store"
)

// What a finished run changed, per service, decides what a restore of it
// does. This file is the one place that says which operations count.

// ECSOperations are the operation names of a config copy and an ECS deploy: a
// service with one of them done is restored to its previous config files and
// task definition. "rollback-service-deployment" is a restore that had ECS roll
// back a deployment in progress instead of updating the service; it changed the
// service all the same. The ecsdeploy tests keep these names together with its
// own.
var ECSOperations = []string{"put-config", "update-service", "rollback-service-deployment"}

// PublishOperations are the operation names of an s3-publish (or restore-publish)
// step: a service with one of them done has a site to put back. They are the
// names s3publish records; its tests keep the two together.
var PublishOperations = []string{"publish-objects", "prune-objects"}

// RestorePublishUse is the internal action of a step that puts a site back.
const RestorePublishUse = "restore-publish"

// RestorePublishPrefix starts the name of each such step; the rest is the name
// of the step of the source run it puts back.
const RestorePublishPrefix = "restore-publish-"

// RestorePublishStepName is the name of the restore step for a source step.
func RestorePublishStepName(sourceStep string) string { return RestorePublishPrefix + sourceStep }

// SourceStepName is the name of the source step a restore-publish step puts back.
func SourceStepName(restoreStep string) (string, bool) {
	return strings.CutPrefix(restoreStep, RestorePublishPrefix)
}

// LambdaOperations are the operation names that point a function's alias at a
// version (a lambda-deploy, lambda-alias, lambda-shift, or a restore-lambda). A
// service with one done has an alias to point back. A lambda-deploy without an
// alias records none.
var LambdaOperations = []string{"update-alias"}

// LambdaRevertOperation is the operation that moves an alias back after a step
// moved it and a later move of the same leg failed (or a shift's check did): a
// move the same leg reverted afterwards is not something to restore.
const LambdaRevertOperation = "revert-alias"

// RestoreLambdaUse is the internal action of a step that points an alias back.
const RestoreLambdaUse = "restore-lambda"

// RestoreLambdaPrefix starts the name of each such step; the rest is the name
// of the step of the source run it points back.
const RestoreLambdaPrefix = "restore-lambda-"

// RestoreLambdaStepName is the name of the restore step for a source step.
func RestoreLambdaStepName(sourceStep string) string { return RestoreLambdaPrefix + sourceStep }

// LambdaSource is a lambda-deploy (or restore-lambda) step of the run being
// restored that moved an alias, as its operation recorded it.
type LambdaSource struct {
	Step, Use string
	Function  string
	Region    string
	Alias     string
	// From is the version the alias pointed at before; To the one it was moved to.
	From, To string
	// FromWeights are the additional version weights the alias had before (a
	// lambda-alias that reset a split alias records them as from_weights);
	// nil for an alias that was on one version.
	FromWeights map[string]float64
}

// OriginOperations are the operation names that point a behaviour of a
// distribution at an origin (a cf-origin, or a restore-cf-origin). A service
// with one done has a behaviour to point back. The name is the one cforigin
// records; its tests keep the two together.
var OriginOperations = []string{"update-origin"}

// RestoreCFOriginUse is the internal action of a step that points a behaviour back.
const RestoreCFOriginUse = "restore-cf-origin"

// RestoreCFOriginPrefix starts the name of each such step; the rest is the name
// of the step of the source run it points back.
const RestoreCFOriginPrefix = "restore-cf-origin-"

// RestoreCFOriginStepName is the name of the restore step for a source step.
func RestoreCFOriginStepName(sourceStep string) string { return RestoreCFOriginPrefix + sourceStep }

// OriginSource is a cf-origin (or restore-cf-origin) step of the run being
// restored that switched a behaviour, as its operation recorded it.
type OriginSource struct {
	Step, Use string
	// Distribution is the ARN of the distribution.
	Distribution string
	// Behaviour is "default" or a path pattern.
	Behaviour string
	// From is the origin the behaviour used before; To the one it was switched to.
	From, To string
}

// RecordOperations are the operation names that change a Route 53 record (a
// route53-record, or a restore-route53-record). A service with one done has
// records to put back. The name is the one route53record records; its tests
// keep the two together.
var RecordOperations = []string{"change-record"}

// RestoreRoute53RecordUse is the internal action of a step that puts a record back.
const RestoreRoute53RecordUse = "restore-route53-record"

// RestoreRoute53RecordPrefix starts the name of each such step; the rest is the
// name of the step of the source run it puts back.
const RestoreRoute53RecordPrefix = "restore-route53-record-"

// RestoreRoute53RecordStepName is the name of the restore step for a source step.
func RestoreRoute53RecordStepName(sourceStep string) string {
	return RestoreRoute53RecordPrefix + sourceStep
}

// RecordSource is a route53-record (or restore-route53-record) step of the run
// being restored that changed records, as its operation recorded it.
type RecordSource struct {
	Step, Use string
	Change    manifest.RecordChangeIntent
}

// RecordRestore is what a restore does for one record set (one zone, account,
// name and type) however many steps changed it. For each set identifier Before
// is what the run's last change left, which the record should hold now, and
// After what it held before the run's first change, which is put back.
// FirstStep is the source step that changed it first.
type RecordRestore struct {
	FirstStep                       string
	Zone, Account, Name, Type, Mode string
	Changes                         []manifest.RecordChange
}

// RecordRestores works out, from the sources in the order the run applied
// them, one restore per record set, sorted by FirstStep.
func RecordRestores(sources []RecordSource) []RecordRestore {
	type recordKey struct{ zone, account, name, kind string }
	var order []recordKey
	byKey := map[recordKey]*RecordRestore{}
	left := map[recordKey]map[string]int{} // per set identifier, the index in Changes
	for _, source := range sources {
		change := source.Change
		key := recordKey{change.Zone, change.Account, spec.NormalizeRecordName(change.Name), change.Type}
		restore := byKey[key]
		if restore == nil {
			restore = &RecordRestore{FirstStep: source.Step, Zone: change.Zone, Account: change.Account, Name: change.Name, Type: change.Type, Mode: change.Mode}
			byKey[key] = restore
			left[key] = map[string]int{}
			order = append(order, key)
		}
		for _, c := range change.Changes {
			// Before: what this change left; After: what the first change found.
			i, seen := left[key][c.After.SetIdentifier]
			if !seen {
				left[key][c.After.SetIdentifier] = len(restore.Changes)
				restore.Changes = append(restore.Changes, manifest.RecordChange{Before: c.After, After: c.Before})
				continue
			}
			restore.Changes[i].Before = c.After
		}
	}
	restores := make([]RecordRestore, 0, len(order))
	for _, key := range order {
		restores = append(restores, *byKey[key])
	}
	sort.SliceStable(restores, func(i, j int) bool { return restores[i].FirstStep < restores[j].FirstStep })
	return restores
}

// PublishSource is a publish (or restore) step of the run being restored,
// with the saved copy of the site it replaced.
type PublishSource struct {
	Step string // the name of the step in the source run
	Use  string // "s3-publish" or "restore-publish"
	// Bucket and Prefix are what the leg's result recorded; "" when it has no
	// result (the leg ended before it could write one).
	Bucket, Prefix string
	// The stored archive of the previous state and the stored plan; empty when
	// the leg recorded none.
	ArchiveKey, ArchiveSHA256, PlanKey, PlanSHA256 string
}

// RestoreScope is what one service of a run changed.
type RestoreScope struct {
	// ECS is set when the service put config files or updated its ECS service:
	// the restore puts the previous task definition and config files back.
	ECS bool
	// Publishes are the publish steps that changed the site, by step name.
	Publishes []PublishSource
	// Lambdas are the steps that moved a function's alias, by step name.
	Lambdas []LambdaSource
	// Origins are the steps that switched the origin of a behaviour, by step name.
	Origins []OriginSource
	// Records are the steps that changed Route 53 records, in the order the run
	// applied them.
	Records []RecordSource
	// TerraDuckTel are the terraducktel-apply steps whose legs report changes a
	// restore cannot undo (not_undone), whatever the leg's final state. A restore
	// cannot undo Terraform; it only lists them as not restored. They never make
	// a service restorable on their own.
	TerraDuckTel []TerraDuckTelSource
}

// TerraDuckTelSource is a terraducktel-apply step of the run being restored.
type TerraDuckTelSource struct {
	Step   string
	RunURL string // the TerraDuckTel run, where its changes are shown
}

// NotRestored is the reason a restore gives for a terraducktel-apply step.
func (s TerraDuckTelSource) NotRestored() string {
	if s.RunURL == "" {
		return "Terraform changes are not undone"
	}
	return "Terraform changes are not undone; see " + s.RunURL
}

// RestoreScopes is the scope of every service a run changed.
type RestoreScopes map[string]*RestoreScope

// Services lists the services of the scopes, sorted.
func (s RestoreScopes) Services() []string {
	names := make([]string, 0, len(s))
	for name := range s {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// savedLegRecord is the part of a publish leg's result, or of its last
// checkpoint, a restore reads: both carry the archive under "archive".
type savedLegRecord struct {
	Bucket  string `json:"bucket"`
	Prefix  string `json:"prefix"`
	Archive *struct {
		Key        string `json:"key"`
		SHA256     string `json:"sha256"`
		PlanKey    string `json:"plan_key"`
		PlanSHA256 string `json:"plan_sha256"`
	} `json:"archive"`
}

// LoadRestoreScopes works out, from the operations a run recorded as done, what
// each service of it changed. A publish operation still intended counts when its
// leg saved an archive: the publish stopped part-way, and what it did change is
// in the archive (a key it never wrote is "already as before" to the restore).
func LoadRestoreScopes(ctx context.Context, db store.DBTX, runID int64) (RestoreScopes, error) {
	scopes := RestoreScopes{}
	ecs, err := store.ServicesWithDoneOperation(ctx, db, runID, ECSOperations...)
	if err != nil {
		return nil, err
	}
	for _, name := range ecs {
		scopes[name] = &RestoreScope{ECS: true}
	}
	ops, err := store.MaybeDoneStepOperations(ctx, db, runID, PublishOperations...)
	if err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	for _, op := range ops {
		if op.Use != "s3-publish" && op.Use != RestorePublishUse {
			continue
		}
		if key := op.Service + "\x00" + op.Step; seen[key] {
			continue
		} else {
			seen[key] = true
		}
		source := PublishSource{Step: op.Step, Use: op.Use}
		for _, raw := range [][]byte{op.Result, op.Resume} { // the result when the leg finished, else its checkpoint
			var record savedLegRecord
			if len(raw) == 0 || json.Unmarshal(raw, &record) != nil || record.Archive == nil || record.Archive.Key == "" {
				continue
			}
			source.Bucket, source.Prefix = record.Bucket, record.Prefix
			source.ArchiveKey, source.ArchiveSHA256 = record.Archive.Key, record.Archive.SHA256
			source.PlanKey, source.PlanSHA256 = record.Archive.PlanKey, record.Archive.PlanSHA256
			break
		}
		if scopes[op.Service] == nil {
			scopes[op.Service] = &RestoreScope{}
		}
		scopes[op.Service].Publishes = append(scopes[op.Service].Publishes, source)
	}
	intents, err := store.AppliedStepIntents(ctx, db, runID, append(slices.Clone(LambdaOperations), LambdaRevertOperation)...)
	if err != nil {
		return nil, err
	}
	// A move the same leg moved back afterwards (a revert-alias of the same
	// function and alias recorded after it) is not a source of a restore.
	type aliasOf struct {
		leg             int64
		function, alias string
	}
	revertedAt := map[aliasOf]int{}
	for _, op := range intents {
		if op.Operation != LambdaRevertOperation {
			continue
		}
		var reverted struct{ Function, Alias string }
		if json.Unmarshal(op.Intent, &reverted) == nil {
			revertedAt[aliasOf{op.LegID, reverted.Function, reverted.Alias}] = max(revertedAt[aliasOf{op.LegID, reverted.Function, reverted.Alias}], op.Seq)
		}
	}
	seen = map[string]bool{}
	for _, op := range intents { // one source per service, step and function
		if op.Operation != LambdaOperations[0] || (op.Use != "lambda-deploy" && op.Use != "lambda-alias" && op.Use != "lambda-shift" && op.Use != RestoreLambdaUse) {
			continue
		}
		var moved struct {
			Function, Region, Alias, From, To string
			FromWeights                       map[string]float64 `json:"from_weights"`
		}
		if json.Unmarshal(op.Intent, &moved) != nil || moved.Function == "" || moved.Alias == "" || moved.To == "" || moved.From == "" {
			continue // an operation that does not say what it moved cannot be undone
		}
		if revertedSeq := revertedAt[aliasOf{op.LegID, moved.Function, moved.Alias}]; revertedSeq > op.Seq {
			continue
		}
		if key := op.Service + "\x00" + op.Step + "\x00" + moved.Function; seen[key] {
			continue
		} else {
			seen[key] = true
		}
		if scopes[op.Service] == nil {
			scopes[op.Service] = &RestoreScope{}
		}
		scopes[op.Service].Lambdas = append(scopes[op.Service].Lambdas, LambdaSource{
			Step: op.Step, Use: op.Use, Function: moved.Function, Region: moved.Region, Alias: moved.Alias, From: moved.From, To: moved.To, FromWeights: moved.FromWeights,
		})
	}
	origins, err := store.AppliedStepIntents(ctx, db, runID, OriginOperations...)
	if err != nil {
		return nil, err
	}
	seen = map[string]bool{}
	for _, op := range origins { // one source per service and step
		if op.Use != "cf-origin" && op.Use != RestoreCFOriginUse {
			continue
		}
		if key := op.Service + "\x00" + op.Step; seen[key] {
			continue
		} else {
			seen[key] = true
		}
		var switched struct {
			Distribution, Behaviour, From, To string
		}
		if json.Unmarshal(op.Intent, &switched) != nil || switched.Distribution == "" || switched.Behaviour == "" || switched.From == "" || switched.To == "" {
			continue // an operation that does not say what it switched cannot be undone
		}
		if scopes[op.Service] == nil {
			scopes[op.Service] = &RestoreScope{}
		}
		scopes[op.Service].Origins = append(scopes[op.Service].Origins, OriginSource{
			Step: op.Step, Use: op.Use, Distribution: switched.Distribution, Behaviour: switched.Behaviour, From: switched.From, To: switched.To,
		})
	}
	changes, err := store.AppliedStepIntents(ctx, db, runID, RecordOperations...)
	if err != nil {
		return nil, err
	}
	steps, err := store.StepsOfRun(ctx, db, runID)
	if err != nil {
		return nil, err
	}
	applied := stepApplyOrder(steps)
	// The store lists the changes by service, step name and operation; a restore
	// needs them in the order the run applied them, which the names do not tell.
	sort.SliceStable(changes, func(i, j int) bool {
		if changes[i].Service != changes[j].Service {
			return changes[i].Service < changes[j].Service
		}
		return applied[changes[i].Step] < applied[changes[j].Step]
	})
	seen = map[string]bool{}
	for _, op := range changes {
		if op.Use != "route53-record" && op.Use != RestoreRoute53RecordUse {
			continue
		}
		if key := op.Service + "\x00" + op.Step; seen[key] {
			continue
		} else {
			seen[key] = true
		}
		var change manifest.RecordChangeIntent
		if json.Unmarshal(op.Intent, &change) != nil || change.Zone == "" || change.Name == "" || change.Type == "" || len(change.Changes) == 0 {
			continue // an operation that does not say what it changed cannot be undone
		}
		if scopes[op.Service] == nil {
			scopes[op.Service] = &RestoreScope{}
		}
		scopes[op.Service].Records = append(scopes[op.Service].Records, RecordSource{Step: op.Step, Use: op.Use, Change: change})
	}
	if err := addTerraDuckTelSources(ctx, db, runID, scopes); err != nil {
		return nil, err
	}
	return scopes, nil
}

// addTerraDuckTelSources notes the terraducktel-apply legs that report not_undone on the
// services the restore already touches. A service only Terraform changed gets
// no scope: there is nothing a restore could do for it.
func addTerraDuckTelSources(ctx context.Context, db store.DBTX, runID int64, scopes RestoreScopes) error {
	if len(scopes) == 0 {
		return nil
	}
	steps, err := store.StepsOfRun(ctx, db, runID)
	if err != nil {
		return err
	}
	stepName := map[int64]string{}
	for _, s := range steps {
		if s.Use == spec.UseTerraDuckTelApply {
			stepName[s.ID] = s.Name
		}
	}
	if len(stepName) == 0 {
		return nil
	}
	legs, err := store.LegsOfRun(ctx, db, runID)
	if err != nil {
		return err
	}
	for _, l := range legs {
		name, ok := stepName[derefID(l.StepID)]
		scope := scopes[l.Service]
		if !ok || l.Kind != "step" || scope == nil {
			continue
		}
		var result struct {
			RunURL    string `json:"run_url"`
			NotUndone bool   `json:"not_undone"`
		}
		// Whatever its state, a leg that says it changed Terraform is listed: a
		// failed or cut-off apply may have changed things too. A result that
		// cannot be read says nothing, so the leg is left out.
		if json.Unmarshal(l.Result, &result) != nil || !result.NotUndone {
			continue
		}
		scope.TerraDuckTel = append(scope.TerraDuckTel, TerraDuckTelSource{Step: name, RunURL: result.RunURL})
	}
	return nil
}

func derefID(id *int64) int64 {
	if id == nil {
		return 0
	}
	return *id
}

// stepApplyOrder ranks the steps of a run by the order it applied them: a step
// comes after every step it needs, and steps that need nothing of each other
// keep their position. A need on an unknown step, or a cycle, cannot occur in a
// run that was planned; the steps left over are ranked last, by position.
func stepApplyOrder(steps []store.RunStep) map[string]int {
	needed := map[string][]string{}
	for _, step := range steps {
		var needs []spec.Need
		if json.Unmarshal(step.Needs, &needs) == nil {
			for _, need := range needs {
				needed[step.Name] = append(needed[step.Name], need.Step)
			}
		}
	}
	rank := map[string]int{}
	for {
		progressed, pending := false, false
		for _, step := range steps { // position order
			if _, done := rank[step.Name]; done {
				continue
			}
			pending = true
			ready := true
			for _, before := range needed[step.Name] {
				if _, done := rank[before]; !done && slices.ContainsFunc(steps, func(s store.RunStep) bool { return s.Name == before }) {
					ready = false
					break
				}
			}
			if ready {
				rank[step.Name] = len(rank)
				progressed = true
				break // start over from the first step by position
			}
		}
		if !pending {
			return rank
		}
		if !progressed {
			for _, step := range steps {
				if _, done := rank[step.Name]; !done {
					rank[step.Name] = len(rank)
				}
			}
		}
	}
}

// RestorePublishRef is one step a restore changes an account for: the service,
// the step of the run being restored and the AWS account it lives in. Name is
// the name of the generated restore step; empty means the restore-publish one.
type RestorePublishRef struct{ Service, SourceStep, Account, Name string }

func (r RestorePublishRef) stepName() string {
	if r.Name != "" {
		return r.Name
	}
	return RestorePublishStepName(r.SourceStep)
}

// RestoreForeignChanges works out the foreign change accounts of a restore:
// the accounts other than the environment's own that its publish restores
// write to, with the environments of each the job may run in (E(A)).
func RestoreForeignChanges(job spec.Job, inv spec.Inventory, environment spec.Environment, refs []RestorePublishRef) []spec.ForeignChange {
	found := map[string]map[string]bool{}
	for _, ref := range refs {
		if ref.Account == "" || ref.Account == environment.AWSAccount {
			continue
		}
		if found[ref.Account] == nil {
			found[ref.Account] = map[string]bool{}
		}
		found[ref.Account][ref.stepName()] = true
	}
	accounts := make([]string, 0, len(found))
	for account := range found {
		accounts = append(accounts, account)
	}
	sort.Strings(accounts)
	changes := make([]spec.ForeignChange, 0, len(accounts))
	for _, account := range accounts {
		steps := make([]string, 0, len(found[account]))
		for name := range found[account] {
			steps = append(steps, name)
		}
		sort.Strings(steps)
		changes = append(changes, spec.ForeignChange{Account: account, Steps: steps, Environments: spec.EnvironmentsOfAccount(job, inv, account)})
	}
	return changes
}

// sourcePlanOf finds the plan of a step of a service in the manifest of the run being restored.
func sourcePlanOf(source manifest.Manifest, service, step string) (manifest.StepPlan, bool) {
	for _, s := range source.Services {
		if s.Name != service {
			continue
		}
		for _, plan := range s.Steps {
			if plan.Name == step {
				return plan, true
			}
		}
	}
	return manifest.StepPlan{}, false
}

// restoreForeignOf works out the foreign change accounts of an existing
// restore run from what it pinned: the restore-publish steps and legs it has,
// and the plan of the run it restores, which says each destination account.
func restoreForeignOf(ctx context.Context, db store.DBTX, run store.Run, job spec.Job, inv spec.Inventory) ([]spec.ForeignChange, error) {
	if run.ParentRunID == nil {
		return nil, &pinnedDataError{errors.New("the restore run does not say which run it restores")}
	}
	environment, ok := inv.Environment(run.Environment)
	if !ok {
		return nil, &pinnedDataError{fmt.Errorf("environment %q is not in the inventory", run.Environment)}
	}
	source, err := store.GetRun(ctx, db, *run.ParentRunID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil, &pinnedDataError{err}
		}
		return nil, err
	}
	var sourcePlan manifest.Manifest
	if len(source.Manifest) > 0 {
		if err := json.Unmarshal(source.Manifest, &sourcePlan); err != nil {
			return nil, &pinnedDataError{fmt.Errorf("decode the plan of run #%d: %w", source.ID, err)}
		}
	}
	steps, err := store.StepsOfRun(ctx, db, run.ID)
	if err != nil {
		return nil, err
	}
	legs, err := store.LegsOfRun(ctx, db, run.ID)
	if err != nil {
		return nil, err
	}
	stepByID := map[int64]store.RunStep{}
	for _, step := range steps {
		stepByID[step.ID] = step
	}
	var refs []RestorePublishRef
	for _, leg := range legs {
		if leg.Kind != "step" || leg.StepID == nil {
			continue
		}
		step := stepByID[*leg.StepID]
		if sourceStep, isRestore := strings.CutPrefix(step.Name, RestoreCFOriginPrefix); isRestore && step.Use == RestoreCFOriginUse {
			plan, found := sourcePlanOf(sourcePlan, leg.Service, sourceStep)
			if !found {
				return nil, &pinnedDataError{fmt.Errorf("run #%d has no plan for step %q of service %q", source.ID, sourceStep, leg.Service)}
			}
			account, _ := spec.DistributionAccount(plan.Distribution)
			refs = append(refs, RestorePublishRef{Service: leg.Service, SourceStep: sourceStep, Account: account, Name: step.Name})
			continue
		}
		if sourceStep, isRestore := strings.CutPrefix(step.Name, RestoreRoute53RecordPrefix); isRestore && step.Use == RestoreRoute53RecordUse {
			plan, found := sourcePlanOf(sourcePlan, leg.Service, sourceStep)
			if !found || plan.Route53 == nil || plan.Route53.Zone == "" || plan.Route53.Account == "" {
				return nil, &pinnedDataError{fmt.Errorf("run #%d has no plan of the zone of step %q of service %q", source.ID, sourceStep, leg.Service)}
			}
			refs = append(refs, RestorePublishRef{Service: leg.Service, SourceStep: sourceStep, Account: plan.Route53.Account, Name: step.Name})
			continue
		}
		sourceStep, isRestore := SourceStepName(step.Name)
		if step.Use != RestorePublishUse || !isRestore {
			continue
		}
		plan, found := sourcePlanOf(sourcePlan, leg.Service, sourceStep)
		if !found {
			return nil, &pinnedDataError{fmt.Errorf("run #%d has no plan for step %q of service %q", source.ID, sourceStep, leg.Service)}
		}
		refs = append(refs, RestorePublishRef{Service: leg.Service, SourceStep: sourceStep, Account: plan.ToAccount})
	}
	return RestoreForeignChanges(job, inv, environment, refs), nil
}

// runAction is the permission that starts and re-checks a run of its kind: a
// restore needs restore, a deploy run. It is also the permission needed in
// every environment of a foreign account the run changes.
func runAction(run store.Run) auth.Action {
	if run.Kind == "restore" {
		return auth.Restore
	}
	return auth.Run
}
