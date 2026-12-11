//go:build integration

package store

import (
	"context"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// listRun inserts a run with the label, created ago before now, and one step
// leg of version 1.0 for each service.
func (f runFixture) listRun(t *testing.T, pool *pgxpool.Pool, label string, ago time.Duration, services ...string) Run {
	t.Helper()
	ctx := context.Background()
	r := f.run("succeeded")
	r.Label = label
	var steps []RunStep
	var legs []Leg
	for i, service := range services {
		index := int64(i)
		steps = append(steps, RunStep{Name: fmt.Sprintf("step-%d", i), Use: "ecs-deploy", GroupID: "g", Position: i})
		legs = append(legs, Leg{StepID: &index, Kind: "step", Service: service, Version: "1.0", State: "succeeded"})
	}
	created, err := InsertRun(ctx, pool, r, steps, legs)
	if err != nil {
		t.Fatalf("InsertRun: %v", err)
	}
	if _, err := pool.Exec(ctx, "UPDATE runs SET created_at = now() - $2::interval WHERE id = $1",
		created.ID, fmt.Sprintf("%d seconds", int(ago.Seconds()))); err != nil {
		t.Fatalf("set created_at: %v", err)
	}
	return created
}

// listIDs returns the ids ListRuns gives for the filter, newest first.
func listIDs(t *testing.T, pool *pgxpool.Pool, f RunFilter) []int64 {
	t.Helper()
	got, err := ListRuns(context.Background(), pool, f)
	if err != nil {
		t.Fatalf("ListRuns(%+v): %v", f, err)
	}
	out := []int64{}
	for _, r := range got {
		out = append(out, r.ID)
	}
	return out
}

func TestListRunsFilters(t *testing.T) {
	t.Parallel()
	pool := newPool(t)
	fx := newRunFixture(t, pool)
	a := fx.listRun(t, pool, "dev", 10*24*time.Hour, "api")
	b := fx.listRun(t, pool, "prod", 2*24*time.Hour, "api", "billing")
	c := fx.listRun(t, pool, "prod", time.Hour, "billing")

	check := func(name string, f RunFilter, want ...int64) {
		t.Helper()
		if got := listIDs(t, pool, f); !reflect.DeepEqual(got, append([]int64{}, want...)) {
			t.Fatalf("%s: got %v, want %v", name, got, want)
		}
	}
	check("label", RunFilter{Label: "prod"}, c.ID, b.ID)
	check("service", RunFilter{Service: "api"}, b.ID, a.ID)
	check("since", RunFilter{Since: time.Now().Add(-3 * 24 * time.Hour)}, c.ID, b.ID)
	check("all three", RunFilter{Label: "prod", Service: "billing", Since: time.Now().Add(-24 * time.Hour)}, c.ID)
	check("zero filter", RunFilter{}, c.ID, b.ID, a.ID)
}

func TestListRunsFiltersWithPaging(t *testing.T) {
	t.Parallel()
	pool := newPool(t)
	fx := newRunFixture(t, pool)
	fx.listRun(t, pool, "dev", 10*24*time.Hour, "api")
	fx.listRun(t, pool, "prod", 2*24*time.Hour, "api", "billing")
	c := fx.listRun(t, pool, "prod", time.Hour, "billing")
	b := listIDs(t, pool, RunFilter{Label: "prod", Limit: 1})
	if !reflect.DeepEqual(b, []int64{c.ID}) {
		t.Fatalf("first page = %v, want [%d]", b, c.ID)
	}
	next := listIDs(t, pool, RunFilter{Label: "prod", Limit: 1, BeforeID: c.ID})
	if len(next) != 1 || next[0] == c.ID {
		t.Fatalf("second page = %v, want the other prod run", next)
	}
}

func TestServiceFilterUsesAnIndex(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := newPool(t)
	fx := newRunFixture(t, pool)
	for i := range 200 {
		var services []string
		for j := range 10 {
			services = append(services, fmt.Sprintf("svc-%02d", (i+j)%20))
		}
		fx.listRun(t, pool, "prod", time.Duration(i)*time.Minute, services...)
	}
	if _, err := pool.Exec(ctx, "ANALYZE legs"); err != nil {
		t.Fatal(err)
	}
	sql, args := runListQuery(RunFilter{Service: "svc-07"})
	rows, err := pool.Query(ctx, "EXPLAIN "+sql, args...)
	if err != nil {
		t.Fatalf("EXPLAIN: %v", err)
	}
	defer rows.Close()
	plan := ""
	for rows.Next() {
		var line string
		if err := rows.Scan(&line); err != nil {
			t.Fatal(err)
		}
		plan += line + "\n"
	}
	if strings.Contains(plan, "Seq Scan on legs") {
		t.Errorf("the service filter scans every leg:\n%s", plan)
	}
}
