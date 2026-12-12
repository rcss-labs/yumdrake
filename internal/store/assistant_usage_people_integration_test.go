//go:build integration

package store

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"testing"
	"time"
)

func usagePeriod2032() AssistantPeriod {
	return AssistantPeriod{
		From: time.Date(2032, 3, 1, 0, 0, 0, 0, time.UTC),
		To:   time.Date(2032, 4, 1, 0, 0, 0, 0, time.UTC),
		Zone: "UTC",
	}
}

// usageSeed numbers the users, groups and requests of one test.
type usageSeed struct {
	t    *testing.T
	pool DBTX
	n    int
}

func (s *usageSeed) user(name string, disabled bool) User {
	s.t.Helper()
	s.n++
	u, err := CreateLocalUser(context.Background(), s.pool, fmt.Sprintf("usage%d@example.test", s.n), name, "local", "")
	if err != nil {
		s.t.Fatalf("CreateLocalUser: %v", err)
	}
	if disabled {
		if err := SetDisabled(context.Background(), s.pool, u.ID, true); err != nil {
			s.t.Fatalf("SetDisabled: %v", err)
		}
	}
	return u
}

func (s *usageSeed) group(name string, admin bool, members ...User) Group {
	s.t.Helper()
	g, err := CreateGroup(context.Background(), s.pool, name, admin)
	if err != nil {
		s.t.Fatalf("CreateGroup: %v", err)
	}
	for _, m := range members {
		if err := SetManualMembership(context.Background(), s.pool, m.ID, g.ID, true); err != nil {
			s.t.Fatalf("SetManualMembership: %v", err)
		}
	}
	return g
}

func (s *usageSeed) request(userID int64, at time.Time, task, outcome string, units, cost int64) {
	s.t.Helper()
	s.n++
	r := ledgerRequest(fmt.Sprintf("00000000-0000-0000-0000-%012d", s.n), userID, at, units, 0, cost)
	r.Task = task
	r.Outcome = outcome
	if err := InsertAssistantRequest(context.Background(), s.pool, r); err != nil {
		s.t.Fatalf("InsertAssistantRequest: %v", err)
	}
}

func TestAssistantUsageByPerson(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := newPool(t)
	s := &usageSeed{t: t, pool: pool}
	p := usagePeriod2032()
	day := p.From.AddDate(0, 0, 4)

	named := s.user("Bea", false)
	unnamed := s.user("", false)
	idle := s.user("Idle", false)
	s.group("usage-alpha", false, named, unnamed)
	zeta := s.group("usage-zeta", false, named)
	// the same group both manually and through the IdP is listed once
	if err := ReplaceIDPMemberships(ctx, pool, named.ID, []int64{zeta.ID}); err != nil {
		t.Fatalf("ReplaceIDPMemberships: %v", err)
	}

	s.request(named.ID, day, "ask", OutcomeDone, 100, 5000)
	s.request(named.ID, day.Add(time.Hour), "ask", OutcomeBudget, 50, 1000)
	s.request(unnamed.ID, day, "ask", OutcomeDone, 10, 300)
	// today's request is outside the period but counts for UnitsToday
	today := time.Date(2032, 4, 10, 0, 0, 0, 0, time.UTC)
	s.request(named.ID, today.Add(time.Minute), "ask", OutcomeDone, 70, 99)

	got, err := AssistantUsageByPerson(ctx, pool, p, today)
	if err != nil {
		t.Fatalf("AssistantUsageByPerson: %v", err)
	}
	byID := map[int64]AssistantPersonUsage{}
	order := []int64{}
	for _, row := range got {
		byID[row.UserID] = row
		order = append(order, row.UserID)
	}
	if _, ok := byID[idle.ID]; ok {
		t.Fatalf("person without requests listed: %+v", byID[idle.ID])
	}
	if !reflect.DeepEqual(order, []int64{named.ID, unnamed.ID}) {
		t.Fatalf("order = %v; want most cost first %v", order, []int64{named.ID, unnamed.ID})
	}
	b := byID[named.ID]
	if b.Name != "Bea" || b.Email != named.Email || b.Answers != 2 || b.CostMicros != 6000 || b.LimitHits != 1 || b.UnitsToday != 70 {
		t.Fatalf("named row = %+v", b)
	}
	if !reflect.DeepEqual(b.Groups, []string{"usage-alpha", "usage-zeta"}) {
		t.Fatalf("groups = %v; want both, each once", b.Groups)
	}
	if !b.LastAt.Equal(day.Add(time.Hour)) {
		t.Fatalf("LastAt = %v; want %v", b.LastAt, day.Add(time.Hour))
	}
	u := byID[unnamed.ID]
	if u.Name != unnamed.Email || u.Answers != 1 || u.LimitHits != 0 || u.UnitsToday != 0 || !reflect.DeepEqual(u.Groups, []string{"usage-alpha"}) {
		t.Fatalf("unnamed row = %+v", u)
	}
}

// The by-person list keeps user 0's digest cost under the name "Weekly digests".
func TestAssistantUsageByPersonNamesDigests(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := newPool(t)
	s := &usageSeed{t: t, pool: pool}
	p := usagePeriod2032()
	day := p.From.AddDate(0, 0, 4)

	named := s.user("Bea", false)
	s.request(named.ID, day, "ask", OutcomeDone, 100, 5000)
	s.request(0, day.Add(time.Hour), "weekly_digest", OutcomeDone, 10, 300)

	got, err := AssistantUsageByPerson(ctx, pool, p, day)
	if err != nil {
		t.Fatalf("AssistantUsageByPerson: %v", err)
	}
	var digest *AssistantPersonUsage
	for i := range got {
		if got[i].UserID == 0 {
			digest = &got[i]
		}
	}
	if digest == nil {
		t.Fatalf("rows = %+v; want a row for user 0", got)
	}
	if digest.Name != "Weekly digests" || digest.Email != "" || digest.Answers != 1 || digest.CostMicros != 300 {
		t.Fatalf("digest row = %+v; want name \"Weekly digests\", no email, 1 answer, cost 300", *digest)
	}
}

func TestAssistantUsageByGroup(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := newPool(t)
	s := &usageSeed{t: t, pool: pool}
	p := usagePeriod2032()
	day := p.From.AddDate(0, 0, 2)

	both := s.user("Both", false)
	other := s.user("Other", false)
	quiet := s.user("Quiet", false)
	gone := s.user("Gone", true)
	team := s.group("usage-team", false, both, other, quiet, gone)
	if err := ReplaceIDPMemberships(ctx, pool, both.ID, []int64{team.ID}); err != nil {
		t.Fatalf("ReplaceIDPMemberships: %v", err)
	}
	// "both" is in a second group, which a group list must not merge with the first
	pair := s.group("usage-pair", false, both)
	tie := s.group("usage-tie", false, other)
	silent := s.group("usage-silent", false, quiet)
	s.group("usage-empty", false)
	s.group("usage-disabled-only", false, gone)

	s.request(both.ID, day, "ask", OutcomeDone, 1, 4000)
	s.request(both.ID, day, "ask", OutcomeBudget, 1, 1000)
	s.request(other.ID, day, "explain", OutcomeDone, 1, 500)
	s.request(gone.ID, day, "ask", OutcomeDone, 1, 90000)
	s.request(other.ID, day, "alpha", OutcomeDone, 1, 0)
	s.request(other.ID, p.To.Add(time.Hour), "ask", OutcomeDone, 1, 777)

	got, err := AssistantUsageByGroup(ctx, pool, p)
	if err != nil {
		t.Fatalf("AssistantUsageByGroup: %v", err)
	}
	byID := map[int64]AssistantGroupUsage{}
	for _, row := range got {
		byID[row.GroupID] = row
	}
	mine := []int64{}
	for _, row := range got {
		if row.GroupID == team.ID || row.GroupID == pair.ID || row.GroupID == tie.ID || row.GroupID == silent.ID {
			mine = append(mine, row.GroupID)
		}
	}
	if want := []int64{team.ID, pair.ID, tie.ID, silent.ID}; !reflect.DeepEqual(mine, want) {
		t.Fatalf("order of my groups = %v; want %v (cost desc, then name)", mine, want)
	}
	if len(byID) != 4 {
		t.Fatalf("groups = %+v; want only groups with an enabled member", got)
	}
	if g := byID[team.ID]; g.Name != "usage-team" || g.Members != 3 || g.Active != 2 || g.Answers != 4 || g.CostMicros != 5500 || g.LimitHits != 1 || g.TopTask != "ask" {
		t.Fatalf("team = %+v", g)
	}
	if g := byID[pair.ID]; g.Members != 1 || g.Active != 1 || g.Answers != 2 || g.CostMicros != 5000 || g.LimitHits != 1 {
		t.Fatalf("pair (overlapping member counted again) = %+v", g)
	}
	if g := byID[tie.ID]; g.Members != 1 || g.Answers != 2 || g.TopTask != "alpha" {
		t.Fatalf("tie = %+v; want TopTask alpha (lowest name on equal answers)", g)
	}
	if g := byID[silent.ID]; g.Members != 1 || g.Active != 0 || g.Answers != 0 || g.CostMicros != 0 || g.TopTask != "" {
		t.Fatalf("silent = %+v", g)
	}
}

func TestAssistantGroupMemberIDs(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := newPool(t)
	s := &usageSeed{t: t, pool: pool}

	first := s.user("First", false)
	second := s.user("Second", false)
	gone := s.user("Gone", true)
	g := s.group("usage-members", false, second, first, gone)
	if err := ReplaceIDPMemberships(ctx, pool, first.ID, []int64{g.ID}); err != nil {
		t.Fatalf("ReplaceIDPMemberships: %v", err)
	}
	empty := s.group("usage-members-empty", false)

	ids, err := AssistantGroupMemberIDs(ctx, pool, g.ID)
	if err != nil || !reflect.DeepEqual(ids, []int64{first.ID, second.ID}) {
		t.Fatalf("AssistantGroupMemberIDs = %v, %v; want [%d %d]", ids, err, first.ID, second.ID)
	}
	ids, err = AssistantGroupMemberIDs(ctx, pool, empty.ID)
	if err != nil || ids == nil || len(ids) != 0 {
		t.Fatalf("empty group = %#v, %v; want empty non-nil slice", ids, err)
	}
	if _, err := AssistantGroupMemberIDs(ctx, pool, 999999999); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown group err = %v; want ErrNotFound", err)
	}
}

func TestAssistantGrantedPeople(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := newPool(t)
	s := &usageSeed{t: t, pool: pool}

	before, err := AssistantGrantedPeople(ctx, pool)
	if err != nil {
		t.Fatalf("AssistantGrantedPeople: %v", err)
	}

	viaAdmin := s.user("Admin", false)
	viaGrant := s.user("Grant", false)
	viaBoth := s.user("Both", false)
	disabled := s.user("Disabled", true)
	plain := s.user("Plain", false)
	otherAction := s.user("Other action", false)
	s.group("usage-admins", true, viaAdmin, viaBoth, disabled)
	granted := s.group("usage-granted", false, viaGrant, viaBoth, disabled)
	s.group("usage-plain", false, plain)
	viewers := s.group("usage-viewers", false, otherAction)
	if _, err := CreateGrant(ctx, pool, Grant{GroupID: granted.ID, Action: "use_assistant"}); err != nil {
		t.Fatalf("CreateGrant: %v", err)
	}
	if _, err := CreateGrant(ctx, pool, Grant{GroupID: viewers.ID, Action: "view_logs"}); err != nil {
		t.Fatalf("CreateGrant: %v", err)
	}

	after, err := AssistantGrantedPeople(ctx, pool)
	if err != nil {
		t.Fatalf("AssistantGrantedPeople: %v", err)
	}
	if after-before != 3 {
		t.Fatalf("granted rose by %d; want 3 (admin group, grant group, both counted once; disabled and ungranted not)", after-before)
	}
}

func TestAssistantUsageByPersonKeepsDeletedUsers(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := newPool(t)
	s := &usageSeed{t: t, pool: pool}
	p := usagePeriod2032()
	day := p.From.AddDate(0, 0, 6)
	const goneID = int64(987650002)
	kept := s.user("Kept", false)
	s.request(kept.ID, day, "ask", OutcomeDone, 10, 400)
	s.request(goneID, day, "ask", OutcomeDone, 20, 700)

	got, err := AssistantUsageByPerson(ctx, pool, p, p.To)
	if err != nil {
		t.Fatalf("AssistantUsageByPerson: %v", err)
	}
	var gone *AssistantPersonUsage
	var cost int64
	for i, row := range got {
		cost += row.CostMicros
		if row.UserID == goneID {
			gone = &got[i]
		}
	}
	if gone == nil || gone.Name != "Deleted user #987650002" || gone.Email != "" || gone.Answers != 1 || gone.CostMicros != 700 {
		t.Fatalf("deleted user's row = %+v; want a named row with its 1 answer and 700 micros", gone)
	}
	totals, err := AssistantUsageTotalsFor(ctx, pool, p)
	if err != nil {
		t.Fatalf("AssistantUsageTotalsFor: %v", err)
	}
	if cost != totals.CostMicros || int64(len(got)) != totals.ActivePeople {
		t.Fatalf("people add up to %d micros and %d people; totals say %d and %d", cost, len(got), totals.CostMicros, totals.ActivePeople)
	}
}
