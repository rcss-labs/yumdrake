//go:build integration

package store

import (
	"context"
	"strings"
	"testing"
)

func TestDoneStepOperationsAndTheRestoreSourceOfAPublishedSite(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := newPool(t)
	fx := newRunFixture(t, pool)

	insert := func(opName, opState string) int64 {
		run := fx.run("succeeded")
		run.Environment = "site-env"
		steps := []RunStep{{Name: "publish", Use: "s3-publish", GroupID: "g", Position: 0, Needs: []byte(`[]`)}}
		zero := int64(0)
		legs := []Leg{{StepID: &zero, Kind: "step", Service: "site", State: "succeeded"}}
		created, err := InsertRun(ctx, pool, run, steps, legs)
		if err != nil {
			t.Fatalf("InsertRun: %v", err)
		}
		if opName != "" {
			leg, err := LegsOfRun(ctx, pool, created.ID)
			if err != nil || len(leg) != 1 {
				t.Fatalf("legs = %v (%v)", leg, err)
			}
			if _, err := pool.Exec(ctx, `UPDATE legs SET result = '{"bucket":"b","prefix":"live/"}'::jsonb WHERE id = $1`, leg[0].ID); err != nil {
				t.Fatal(err)
			}
			if _, err := pool.Exec(ctx, `INSERT INTO operations (leg_id, seq, name, key, state, at) VALUES ($1, 1, $2, $2 || '-1', $3, now())`, leg[0].ID, opName, opState); err != nil {
				t.Fatalf("operation: %v", err)
			}
		}
		return created.ID
	}

	changed := insert("prune-objects", "done")
	unchanged := insert("", "")                       // a newer publish that changed nothing
	intended := insert("publish-objects", "intended") // and one whose change is not known to have been made

	ops, err := DoneStepOperations(ctx, pool, changed, "publish-objects", "prune-objects")
	if err != nil || len(ops) != 1 || ops[0].Service != "site" || ops[0].Step != "publish" || ops[0].Use != "s3-publish" || ops[0].Operation != "prune-objects" || len(ops[0].Result) == 0 {
		t.Fatalf("DoneStepOperations = %+v (%v)", ops, err)
	}
	for _, id := range []int64{unchanged, intended} {
		if ops, err := DoneStepOperations(ctx, pool, id, "publish-objects", "prune-objects"); err != nil || len(ops) != 0 {
			t.Errorf("run %d: DoneStepOperations = %+v (%v), want none", id, ops, err)
		}
	}

	// The service page offers the newest run of the environment that changed the site.
	sources, err := RestoreSources(ctx, pool, "site")
	if err != nil {
		t.Fatal(err)
	}
	if got := sources["site-env"]; got.RunID != changed {
		t.Errorf("restore source = %+v, want run %d (the runs %d and %d changed no site)", got, changed, unchanged, intended)
	}
}

// A publish that stopped part-way keeps its operation intended; it counts, and
// is offered for a restore, only when its leg saved an archive (in its result or
// its checkpoint) and its run has ended.
func TestAnIntendedPublishWithASavedArchiveIsMaybeDoneAndOffered(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := newPool(t)
	fx := newRunFixture(t, pool)

	insert := func(environment, runState, resume string) int64 {
		run := fx.run(runState)
		run.Environment = environment
		steps := []RunStep{{Name: "publish", Use: "s3-publish", GroupID: "g", Position: 0, Needs: []byte(`[]`)}}
		zero := int64(0)
		created, err := InsertRun(ctx, pool, run, steps, []Leg{{StepID: &zero, Kind: "step", Service: "site", State: "unknown"}})
		if err != nil {
			t.Fatalf("InsertRun: %v", err)
		}
		legs, err := LegsOfRun(ctx, pool, created.ID)
		if err != nil || len(legs) != 1 {
			t.Fatalf("legs = %v (%v)", legs, err)
		}
		if _, err := pool.Exec(ctx, `UPDATE legs SET resume = $2::jsonb WHERE id = $1`, legs[0].ID, resume); err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(ctx, `INSERT INTO operations (leg_id, seq, name, key, state, at) VALUES ($1, 1, 'publish-objects', 'publish-objects-1', 'intended', now())`, legs[0].ID); err != nil {
			t.Fatalf("operation: %v", err)
		}
		return created.ID
	}
	saved := `{"archive":{"key":"a/b.tgz","sha256":"x","plan_key":"a/b.plan.json","plan_sha256":"y"}}`
	notSaved := `{"archive":{"key":"","sha256":""},"started":"2026-01-01T00:00:00Z"}`

	stopped := insert("env-failed", "failed", saved)
	insert("env-unsaved", "failed", notSaved)
	insert("env-reconciling", "needs_reconciliation", saved)

	ops, err := MaybeDoneStepOperations(ctx, pool, stopped, "publish-objects", "prune-objects")
	if err != nil || len(ops) != 1 || ops[0].State != "intended" || len(ops[0].Resume) == 0 {
		t.Fatalf("MaybeDoneStepOperations = %+v (%v)", ops, err)
	}
	sources, err := RestoreSources(ctx, pool, "site")
	if err != nil {
		t.Fatal(err)
	}
	if got := sources["env-failed"]; got.RunID != stopped {
		t.Errorf("restore source of env-failed = %+v, want run %d", got, stopped)
	}
	if _, ok := sources["env-unsaved"]; ok {
		t.Error("a publish that saved no archive changed nothing and must not be offered")
	}
	if _, ok := sources["env-reconciling"]; ok {
		t.Error("a run waiting for reconciliation is not final and must not be offered")
	}
}

// A deployed function whose alias was moved is restorable and offered for a
// restore; one that updated its code with no alias (no update-alias operation)
// is not.
func TestAnAliasMoveIsTheRestoreSourceOfAFunctionAndItsIntentIsRead(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := newPool(t)
	fx := newRunFixture(t, pool)

	insert := func(withAlias bool) int64 {
		run := fx.run("succeeded")
		run.Environment = "fn-env"
		steps := []RunStep{{Name: "deploy-fn", Use: "lambda-deploy", GroupID: "g", Position: 0, Needs: []byte(`[]`)}}
		zero := int64(0)
		created, err := InsertRun(ctx, pool, run, steps, []Leg{{StepID: &zero, Kind: "step", Service: "orders", State: "succeeded"}})
		if err != nil {
			t.Fatalf("InsertRun: %v", err)
		}
		legs, err := LegsOfRun(ctx, pool, created.ID)
		if err != nil || len(legs) != 1 {
			t.Fatalf("legs = %v (%v)", legs, err)
		}
		names := []string{"update-code"}
		if withAlias {
			names = append(names, "publish-version", "update-alias")
		}
		for i, name := range names {
			if _, err := pool.Exec(ctx, `INSERT INTO operations (leg_id, seq, name, key, intent, state, at) VALUES ($1, $2, $3, $3 || '-1', $4::jsonb, 'done', now())`,
				legs[0].ID, i+1, name, `{"function":"orders-fn","region":"eu-west-1","alias":"live","from":"7","to":"8"}`); err != nil {
				t.Fatalf("operation: %v", err)
			}
		}
		return created.ID
	}
	withAlias, withoutAlias := insert(true), insert(false)

	ops, err := AppliedStepIntents(ctx, pool, withAlias, "update-alias")
	if err != nil || len(ops) != 1 || ops[0].Service != "orders" || ops[0].Step != "deploy-fn" || ops[0].Use != "lambda-deploy" || ops[0].Operation != "update-alias" || !strings.Contains(string(ops[0].Intent), `"orders-fn"`) {
		t.Fatalf("AppliedStepIntents = %+v (%v)", ops, err)
	}
	if ops, err := AppliedStepIntents(ctx, pool, withoutAlias, "update-alias"); err != nil || len(ops) != 0 {
		t.Errorf("without alias: %+v (%v), want none", ops, err)
	}
	sources, err := RestoreSources(ctx, pool, "orders")
	if err != nil {
		t.Fatal(err)
	}
	if got := sources["fn-env"]; got.RunID != withAlias {
		t.Errorf("restore source = %+v, want run %d (run %d moved no alias)", got, withAlias, withoutAlias)
	}
}

// A first move left intended (unanswered, not applied) and a takeover's move
// done under the next key are one change: the restore gets one source, the done one.
func TestAnIntendedAndADoneAliasMoveOfOneLegGiveOneRestoreSource(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := newPool(t)
	fx := newRunFixture(t, pool)

	type row struct {
		seq        int
		key, state string
		to         string
	}
	orders := map[string][]row{
		"done last":  {{1, "update-alias:1", "intended", "8-intended"}, {2, "update-alias:1:t2", "done", "8"}},
		"done first": {{1, "update-alias:1", "done", "8"}, {2, "update-alias:1:t2", "intended", "8-intended"}},
	}
	for name, rows := range orders {
		run := fx.run("succeeded")
		run.Environment = "fn-env3"
		steps := []RunStep{{Name: "deploy-fn", Use: "lambda-deploy", GroupID: "g", Position: 0, Needs: []byte(`[]`)}}
		zero := int64(0)
		created, err := InsertRun(ctx, pool, run, steps, []Leg{{StepID: &zero, Kind: "step", Service: "orders3", State: "succeeded"}})
		if err != nil {
			t.Fatalf("InsertRun: %v", err)
		}
		legs, err := LegsOfRun(ctx, pool, created.ID)
		if err != nil || len(legs) != 1 {
			t.Fatalf("legs = %v (%v)", legs, err)
		}
		for _, r := range rows {
			if _, err := pool.Exec(ctx, `INSERT INTO operations (leg_id, seq, name, key, intent, state, at) VALUES ($1, $2, 'update-alias', $3, $4::jsonb, $5, now())`,
				legs[0].ID, r.seq, r.key, `{"function":"orders-fn","region":"eu-west-1","alias":"live","from":"7","to":"`+r.to+`"}`, r.state); err != nil {
				t.Fatalf("operation: %v", err)
			}
		}
		ops, err := AppliedStepIntents(ctx, pool, created.ID, "update-alias")
		if err != nil || len(ops) != 1 || !strings.Contains(string(ops[0].Intent), `"to": "8"`) {
			t.Errorf("%s: AppliedStepIntents = %+v (%v), want only the done move", name, ops, err)
		}
	}
}

// A takeover that found the alias already moved leaves the operation intended
// and the leg succeeded: the run moved the alias, so it is restorable. A leg
// that did not succeed with an intended move is not: nobody confirmed it.
func TestAnAliasMoveConfirmedByReadingIsTheRestoreSourceOfAFunction(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := newPool(t)
	fx := newRunFixture(t, pool)

	insert := func(legState string) int64 {
		run := fx.run("succeeded")
		run.Environment = "fn-env2"
		steps := []RunStep{{Name: "deploy-fn", Use: "lambda-deploy", GroupID: "g", Position: 0, Needs: []byte(`[]`)}}
		zero := int64(0)
		created, err := InsertRun(ctx, pool, run, steps, []Leg{{StepID: &zero, Kind: "step", Service: "orders2", State: legState}})
		if err != nil {
			t.Fatalf("InsertRun: %v", err)
		}
		legs, err := LegsOfRun(ctx, pool, created.ID)
		if err != nil || len(legs) != 1 {
			t.Fatalf("legs = %v (%v)", legs, err)
		}
		if _, err := pool.Exec(ctx, `INSERT INTO operations (leg_id, seq, name, key, intent, state, at) VALUES ($1, 1, 'update-alias', 'update-alias-1', $2::jsonb, 'intended', now())`,
			legs[0].ID, `{"function":"orders-fn","region":"eu-west-1","alias":"live","from":"7","to":"8"}`); err != nil {
			t.Fatalf("operation: %v", err)
		}
		return created.ID
	}
	confirmed, unconfirmed := insert("succeeded"), insert("unknown")

	ops, err := AppliedStepIntents(ctx, pool, confirmed, "update-alias")
	if err != nil || len(ops) != 1 || ops[0].Use != "lambda-deploy" || !strings.Contains(string(ops[0].Intent), `"orders-fn"`) {
		t.Fatalf("AppliedStepIntents = %+v (%v)", ops, err)
	}
	if ops, err := AppliedStepIntents(ctx, pool, unconfirmed, "update-alias"); err != nil || len(ops) != 0 {
		t.Errorf("a leg that did not succeed: %+v (%v), want none", ops, err)
	}
	sources, err := RestoreSources(ctx, pool, "orders2")
	if err != nil {
		t.Fatal(err)
	}
	if got := sources["fn-env2"]; got.RunID != confirmed {
		t.Errorf("restore source = %+v, want run %d", got, confirmed)
	}
}

// A switched origin is the restore source of a service for both the cf-origin
// step and its restore; a cf-origin that changed nothing (no update-origin) is not.
func TestAnOriginSwitchIsTheRestoreSourceOfAServiceAndItsIntentIsRead(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := newPool(t)
	fx := newRunFixture(t, pool)

	insert := func(use string, switched bool) int64 {
		run := fx.run("succeeded")
		run.Environment = "origin-env-" + use
		steps := []RunStep{{Name: "switch", Use: use, GroupID: "g", Position: 0, Needs: []byte(`[]`)}}
		zero := int64(0)
		created, err := InsertRun(ctx, pool, run, steps, []Leg{{StepID: &zero, Kind: "step", Service: "web-origin", State: "succeeded"}})
		if err != nil {
			t.Fatalf("InsertRun: %v", err)
		}
		legs, err := LegsOfRun(ctx, pool, created.ID)
		if err != nil || len(legs) != 1 {
			t.Fatalf("legs = %v (%v)", legs, err)
		}
		if switched {
			if _, err := pool.Exec(ctx, `INSERT INTO operations (leg_id, seq, name, key, intent, state, at) VALUES ($1, 1, 'update-origin', 'update-origin:1', $2::jsonb, 'done', now())`,
				legs[0].ID, `{"distribution":"arn:aws:cloudfront::111122223333:distribution/E1","behaviour":"/app/*","from":"blue","to":"green","if_match":"E2"}`); err != nil {
				t.Fatalf("operation: %v", err)
			}
		}
		return created.ID
	}
	switchedRun, restoreRun, unchangedRun := insert("cf-origin", true), insert("restore-cf-origin", true), insert("cf-origin", false)

	ops, err := AppliedStepIntents(ctx, pool, switchedRun, "update-origin")
	if err != nil || len(ops) != 1 || ops[0].Use != "cf-origin" || !strings.Contains(string(ops[0].Intent), `"/app/*"`) {
		t.Fatalf("AppliedStepIntents = %+v (%v)", ops, err)
	}
	if ops, err := AppliedStepIntents(ctx, pool, unchangedRun, "update-origin"); err != nil || len(ops) != 0 {
		t.Errorf("unchanged: %+v (%v), want none", ops, err)
	}
	sources, err := RestoreSources(ctx, pool, "web-origin")
	if err != nil {
		t.Fatal(err)
	}
	if got := sources["origin-env-cf-origin"]; got.RunID != switchedRun {
		t.Errorf("restore source of the cf-origin = %+v, want run %d (run %d changed nothing)", got, switchedRun, unchangedRun)
	}
	if got := sources["origin-env-restore-cf-origin"]; got.RunID != restoreRun {
		t.Errorf("restore source of the restore = %+v, want run %d", got, restoreRun)
	}
}

// A run whose deploy succeeded and that ended failed because a step after it
// failed ("Failed afterwards") is still the newest run that changed the service:
// the service page restores from it, not from the run before.
func TestAFailedAfterwardsRunIsTheRestoreSourceOfAnEcsService(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := newPool(t)
	fx := newRunFixture(t, pool)

	insert := func(state string, deployState string) int64 {
		run := fx.run(state)
		run.Environment = "ecs-env"
		steps := []RunStep{{Name: "deploy", Use: "ecs-deploy", GroupID: "g", Position: 0, Needs: []byte(`[]`)}}
		zero := int64(0)
		created, err := InsertRun(ctx, pool, run, steps, []Leg{{StepID: &zero, Kind: "step", Service: "api", State: deployState}})
		if err != nil {
			t.Fatalf("InsertRun: %v", err)
		}
		if _, err := pool.Exec(ctx, `UPDATE runs SET manifest = '{"services":[{"name":"api","previous_task_definition":"api:7"}]}'::jsonb WHERE id = $1`, created.ID); err != nil {
			t.Fatal(err)
		}
		return created.ID
	}
	older := insert("succeeded", "succeeded")
	afterwards := insert("failed", "succeeded") // the deploy went out, a step after it failed
	insert("failed", "failed")                  // a deploy that failed changed nothing

	sources, err := RestoreSources(ctx, pool, "api")
	if err != nil {
		t.Fatalf("RestoreSources: %v", err)
	}
	if got := sources["ecs-env"].RunID; got != afterwards {
		t.Errorf("restore source = run %d, want run %d (the failed-afterwards run), not the older run %d", got, afterwards, older)
	}
}

// A record change is the restore source of a service for both the route53-record
// step and its restore, whether or not the leg went on to succeed; a change that
// is only intended on a leg that failed is not (it may never have been made).
func TestARecordChangeIsTheRestoreSourceOfAServiceAndItsIntentIsRead(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := newPool(t)
	fx := newRunFixture(t, pool)

	insert := func(env, use, legState, opState string) int64 {
		run := fx.run("failed")
		run.Environment = env
		steps := []RunStep{{Name: "shift", Use: use, GroupID: "g", Position: 0, Needs: []byte(`[]`)}}
		zero := int64(0)
		created, err := InsertRun(ctx, pool, run, steps, []Leg{{StepID: &zero, Kind: "step", Service: "web-record", State: legState}})
		if err != nil {
			t.Fatalf("InsertRun: %v", err)
		}
		legs, err := LegsOfRun(ctx, pool, created.ID)
		if err != nil || len(legs) != 1 {
			t.Fatalf("legs = %v (%v)", legs, err)
		}
		if opState != "" {
			if _, err := pool.Exec(ctx, `INSERT INTO operations (leg_id, seq, name, key, intent, state, at) VALUES ($1, 1, 'change-record', 'change-record:1', $2::jsonb, $3, now())`,
				legs[0].ID, `{"zone":"Z1","account":"111122223333","name":"app.example.com","type":"A","mode":"weighted","changes":[]}`, opState); err != nil {
				t.Fatalf("operation: %v", err)
			}
		}
		return created.ID
	}
	failedAfterChange := insert("rec-env-failed", "route53-record", "failed", "done")
	restoreRun := insert("rec-env-restore", "restore-route53-record", "succeeded", "done")
	onlyIntended := insert("rec-env-intended", "route53-record", "failed", "intended")
	confirmed := insert("rec-env-confirmed", "route53-record", "succeeded", "intended")
	unchanged := insert("rec-env-unchanged", "route53-record", "succeeded", "")

	ops, err := AppliedStepIntents(ctx, pool, failedAfterChange, "change-record")
	if err != nil || len(ops) != 1 || ops[0].Use != "route53-record" || !strings.Contains(string(ops[0].Intent), `"app.example.com"`) {
		t.Fatalf("AppliedStepIntents = %+v (%v)", ops, err)
	}
	sources, err := RestoreSources(ctx, pool, "web-record")
	if err != nil {
		t.Fatal(err)
	}
	for env, want := range map[string]int64{"rec-env-failed": failedAfterChange, "rec-env-restore": restoreRun, "rec-env-confirmed": confirmed} {
		if got := sources[env]; got.RunID != want {
			t.Errorf("restore source of %s = %+v, want run %d", env, got, want)
		}
	}
	for _, env := range []string{"rec-env-intended", "rec-env-unchanged"} {
		if got, ok := sources[env]; ok {
			t.Errorf("%s has restore source %+v (runs %d, %d changed nothing known), want none", env, got, onlyIntended, unchanged)
		}
	}
}
