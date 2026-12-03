//go:build integration

package api

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/rcss-labs/yumdrake/internal/audit"
	"github.com/rcss-labs/yumdrake/internal/auth"
	"github.com/rcss-labs/yumdrake/internal/store"
)

func (h *harness) userExists(id int64) bool {
	h.t.Helper()
	_, err := store.UserByID(context.Background(), h.pool, id)
	return err == nil
}

func (h *harness) rowCount(query string, args ...any) int {
	h.t.Helper()
	var n int
	if err := h.pool.QueryRow(context.Background(), query, args...).Scan(&n); err != nil {
		h.t.Fatalf("%s: %v", query, err)
	}
	return n
}

func TestDeleteUserWithoutHistoryRemovesItAndItsOwnState(t *testing.T) {
	h := newHarness(t)
	user := h.newUser("todelete")
	session := h.newSession(user.ID)
	token, _ := h.newToken(user.ID)
	group := h.createGroupVia("delete-members", false)
	h.expect(h.asAdmin("PATCH", "/api/v1/admin/users/"+itoa(user.ID), map[string]any{"group_ids": []int64{group}}), http.StatusOK, "")
	if _, err := h.pool.Exec(context.Background(),
		`INSERT INTO password_resets (user_id, token_hash, created_at, expires_at) VALUES ($1, 'x'::bytea, now(), now() + interval '1 hour')`, user.ID); err != nil {
		t.Fatalf("seed password reset: %v", err)
	}

	h.expect(h.asAdmin("DELETE", "/api/v1/admin/users/"+itoa(user.ID), nil), http.StatusNoContent, "")

	if h.userExists(user.ID) {
		t.Fatalf("the user is still stored")
	}
	for _, table := range []string{"group_members", "api_tokens", "password_resets"} {
		if n := h.rowCount(`SELECT count(*) FROM `+table+` WHERE user_id = $1`, user.ID); n != 0 {
			t.Errorf("%d rows remain in %s", n, table)
		}
	}
	if _, err := h.sessions.Get(context.Background(), session); err == nil {
		t.Errorf("a session of the deleted user is still stored")
	}
	h.expect(h.send(sent{method: "GET", path: "/api/v1/me", bearer: token}), http.StatusUnauthorized, "unauthorized")
	found := false
	for _, e := range h.auditEntries() {
		if e.Action == "user.delete" && e.TargetID == itoa(user.ID) && strings.Contains(string(e.Detail), user.Email) &&
			e.ActorID != nil && *e.ActorID == h.admin.ID {
			found = true
		}
	}
	if !found {
		t.Errorf("no user.delete audit entry by the admin for user %d with the email", user.ID)
	}
	// The address is free again.
	h.expect(h.asAdmin("POST", "/api/v1/admin/users", map[string]any{"email": user.Email, "name": "Again", "source": "local", "password": shortPassword}), http.StatusCreated, "")
	h.expect(h.asAdmin("DELETE", "/api/v1/admin/users/"+itoa(user.ID), nil), http.StatusNotFound, "not_found")
}

func TestDeleteUserWithHistoryIsRefused(t *testing.T) {
	f := newRunFixture(t)
	ctx := context.Background()
	cases := map[string]func(userID int64){
		"requested a run": func(id int64) { f.insertRun(seededRun{state: "succeeded", requestedBy: id}) },
		"cancelled a run": func(id int64) {
			run := f.insertRun(seededRun{state: "succeeded"})
			f.exec(`UPDATE runs SET cancel_requested_by = $2 WHERE id = $1`, run, id)
		},
		"requested an approval": func(id int64) {
			run := f.insertRun(seededRun{state: "waiting_approval"})
			f.exec(`INSERT INTO approvals (run_id, requested_by, requested_at, expires_at) VALUES ($1, $2, now(), now() + interval '1 hour')`, run, id)
		},
		"decided an approval": func(id int64) {
			run := f.insertRun(seededRun{state: "succeeded"})
			f.exec(`INSERT INTO approvals (run_id, requested_by, requested_at, expires_at, decided_by, decided_at, decision) VALUES ($1, $2, now(), now() + interval '1 hour', $3, now(), 'approved')`, run, f.admin.ID, id)
		},
		"created a freeze": func(id int64) {
			f.exec(`INSERT INTO freezes (environment, reason, created_by, created_at, expires_at) VALUES ('dev-02', 'r', $1, now(), now() + interval '1 hour')`, id)
		},
		"lifted a freeze": func(id int64) {
			f.exec(`INSERT INTO freezes (environment, reason, created_by, created_at, expires_at, lifted_by, lifted_at) VALUES ('dev-02', 'r', $1, now(), now() + interval '1 hour', $2, now())`, f.admin.ID, id)
		},
		"owns a schedule": func(id int64) {
			f.exec(`INSERT INTO schedules (name, job_source_id, environment, selection, kind, weekdays, local_time, timezone, state, owner_id, next_fire_at)
				VALUES ('s', $1, 'staging', '{}', 'weekly', '{1}', '10:00', 'UTC', 'active', $2, now() + interval '1 day')`, f.jobID, id)
		},
		"is the actor of an audit entry": func(id int64) {
			p := auth.Principal{UserID: id, Email: "actor@example.test"}
			if err := audit.Record(ctx, f.pool, &p, time.Now(), audit.Event{Action: "test.action"}); err != nil {
				f.t.Fatalf("audit.Record: %v", err)
			}
		},
	}
	for name, makeHistory := range cases {
		t.Run(name, func(t *testing.T) {
			user := f.newUser("history")
			f.newToken(user.ID)
			makeHistory(user.ID)
			rec := f.asAdmin("DELETE", "/api/v1/admin/users/"+itoa(user.ID), nil)
			f.expect(rec, http.StatusConflict, "conflict")
			if !strings.Contains(rec.Body.String(), "freezes, schedules or audit entries) and can only be disabled") {
				t.Errorf("body = %s, want the reason", rec.Body.String())
			}
			if !f.userExists(user.ID) {
				t.Fatalf("the user was deleted")
			}
			if n := f.rowCount(`SELECT count(*) FROM api_tokens WHERE user_id = $1`, user.ID); n != 1 {
				t.Errorf("tokens = %d, want the refused delete to leave the user's state alone", n)
			}
		})
	}
}

func TestCannotDeleteYourself(t *testing.T) {
	h := newHarness(t)
	rec := h.asAdmin("DELETE", "/api/v1/admin/users/"+itoa(h.admin.ID), nil)
	h.expect(rec, http.StatusConflict, "conflict")
	if !h.userExists(h.admin.ID) {
		t.Fatalf("the admin deleted themselves")
	}
}

func TestNonAdminCannotDeleteUsers(t *testing.T) {
	h := newHarness(t)
	user, victim := h.newUser("plain"), h.newUser("victim")
	token, _ := h.newToken(user.ID)
	h.expect(h.send(sent{method: "DELETE", path: "/api/v1/admin/users/" + itoa(victim.ID), bearer: token}), http.StatusForbidden, "forbidden")
	if !h.userExists(victim.ID) {
		t.Fatalf("the user was deleted without permission")
	}
}
