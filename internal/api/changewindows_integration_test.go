//go:build integration

package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"
)

// changeWindowBody is a valid window on dev-02 (label dev), Tuesday to Thursday,
// 09:00-16:00 Berlin time. An override with a nil value leaves the key out.
func changeWindowBody(overrides map[string]any) map[string]any {
	body := map[string]any{
		"name": "Release hours", "environment": "dev-02", "weekdays": []int{2, 3, 4},
		"start": "09:00", "end": "16:00", "timezone": "Europe/Berlin",
	}
	for key, value := range overrides {
		if value == nil {
			delete(body, key)
		} else {
			body[key] = value
		}
	}
	return body
}

func changeWindowPath(id int64) string {
	return fmt.Sprintf("/api/v1/admin/change-windows/%d", id)
}

// windowByID returns the window with the id from a change window list.
func windowByID(t *testing.T, list map[string]any, id int64) map[string]any {
	t.Helper()
	for _, item := range listOf(t, list, "windows") {
		if w := item.(map[string]any); int64(w["id"].(float64)) == id {
			return w
		}
	}
	t.Fatalf("window %d is not in the list %v", id, list)
	return nil
}

func TestChangeWindowsCreateListUpdateDelete(t *testing.T) {
	h := newHarness(t)
	h.freezeWorld()
	created := h.mustDo("POST", "/api/v1/admin/change-windows", changeWindowBody(nil), http.StatusCreated)
	id := int64(created["id"].(float64))
	if created["description"] != "Tue-Thu 09:00-16:00 Europe/Berlin" {
		t.Errorf("description = %v", created["description"])
	}

	listed := windowByID(t, h.mustDo("GET", "/api/v1/change-windows", nil, http.StatusOK), id)
	if listed["created_by_name"] != h.admin.Name || listed["description"] != "Tue-Thu 09:00-16:00 Europe/Berlin" {
		t.Errorf("listed window = %v", listed)
	}

	updated := h.mustDo("PUT", changeWindowPath(id), changeWindowBody(map[string]any{"end": "15:00", "enabled": false}), http.StatusOK)
	if updated["end"] != "15:00" || updated["enabled"] != false || updated["open_now"] != false || updated["next_opens_at"] != nil {
		t.Errorf("updated window = %v", updated)
	}

	h.mustDo("DELETE", changeWindowPath(id), nil, http.StatusNoContent)
	if list := h.mustDo("GET", "/api/v1/change-windows", nil, http.StatusOK); len(listOf(t, list, "windows")) != 0 {
		t.Errorf("windows after delete = %v, want []", list["windows"])
	}
	h.mustDo("PUT", changeWindowPath(999999), changeWindowBody(nil), http.StatusNotFound)
	h.mustDo("DELETE", changeWindowPath(999999), nil, http.StatusNotFound)
}

func TestChangeWindowsAuditEachChange(t *testing.T) {
	h := newHarness(t)
	h.freezeWorld()
	id := int64(h.mustDo("POST", "/api/v1/admin/change-windows", changeWindowBody(nil), http.StatusCreated)["id"].(float64))
	h.mustDo("PUT", changeWindowPath(id), changeWindowBody(map[string]any{"end": "15:00"}), http.StatusOK)
	h.mustDo("DELETE", changeWindowPath(id), nil, http.StatusNoContent)

	var got []string
	for _, action := range h.auditActions() {
		if strings.HasPrefix(action, "change_window.") {
			got = append(got, action)
		}
	}
	want := []string{"change_window.create", "change_window.update", "change_window.delete"}
	if !slices.Equal(got, want) {
		t.Errorf("change window audit actions = %v, want %v", got, want)
	}

	entries := h.auditEntriesFor("change_window.update")
	if len(entries) != 1 {
		t.Fatalf("update audit entries = %d, want 1", len(entries))
	}
	var detail struct {
		End    string         `json:"end"`
		Before map[string]any `json:"before"`
	}
	if err := json.Unmarshal(entries[0].Detail, &detail); err != nil {
		t.Fatalf("decode the update audit detail: %v", err)
	}
	if detail.End != "15:00" || detail.Before["end"] != "16:00" || detail.Before["name"] != "Release hours" {
		t.Errorf("update audit detail = %s, want end 15:00 and a before with end 16:00", entries[0].Detail)
	}
}

func TestChangeWindowsOnlyAdminsChange(t *testing.T) {
	h := newHarness(t)
	h.freezeWorld()
	id := int64(h.mustDo("POST", "/api/v1/admin/change-windows", changeWindowBody(nil), http.StatusCreated)["id"].(float64))

	ops := h.newUser("ops")
	h.grant(ops.ID, "manage_connections")
	opsToken, _ := h.newToken(ops.ID)
	if code, _ := h.doRaw("POST", "/api/v1/admin/change-windows", opsToken, changeWindowBody(nil)); code != http.StatusForbidden {
		t.Errorf("POST by a non-admin = %d, want 403", code)
	}
	if code, _ := h.doRaw("PUT", changeWindowPath(id), opsToken, changeWindowBody(map[string]any{"end": "15:00"})); code != http.StatusForbidden {
		t.Errorf("PUT by a non-admin = %d, want 403", code)
	}
	if code, _ := h.doRaw("DELETE", changeWindowPath(id), opsToken, nil); code != http.StatusForbidden {
		t.Errorf("DELETE by a non-admin = %d, want 403", code)
	}
	if list := h.mustDo("GET", "/api/v1/change-windows", nil, http.StatusOK); len(listOf(t, list, "windows")) != 1 {
		t.Errorf("refused changes altered the windows: %v", list["windows"])
	}

	viewer := h.newUser("viewer")
	viewerToken, _ := h.newToken(viewer.ID)
	h.getJSON(viewerToken, "/api/v1/change-windows", http.StatusOK)
}

func TestChangeWindowsRefuseBadInput(t *testing.T) {
	h := newHarness(t)
	h.freezeWorld()
	cases := map[string]map[string]any{
		"environment and label":         changeWindowBody(map[string]any{"label": "dev"}),
		"neither environment nor label": changeWindowBody(map[string]any{"environment": nil}),
		"unknown environment":           changeWindowBody(map[string]any{"environment": "nowhere-9"}),
		"invalid label":                 changeWindowBody(map[string]any{"environment": nil, "label": "Nope!"}),
		"no weekdays":                   changeWindowBody(map[string]any{"weekdays": []int{}}),
		"weekday 7":                     changeWindowBody(map[string]any{"weekdays": []int{7}}),
		"start without a zero":          changeWindowBody(map[string]any{"start": "9:00"}),
		"end before start":              changeWindowBody(map[string]any{"end": "08:00"}),
		"unknown time zone":             changeWindowBody(map[string]any{"timezone": "Mars/Olympus"}),
		"empty name":                    changeWindowBody(map[string]any{"name": "   "}),
	}
	for name, body := range cases {
		code, got := h.do("POST", "/api/v1/admin/change-windows", body)
		if code != http.StatusBadRequest || errorCode(t, got) != "invalid" {
			t.Errorf("%s: got %d %v, want 400 invalid", name, code, got)
		}
	}
	if list := h.mustDo("GET", "/api/v1/change-windows", nil, http.StatusOK); len(listOf(t, list, "windows")) != 0 {
		t.Errorf("a refused window was stored: %v", list["windows"])
	}
}

func TestChangeWindowsOpenNowAndNextOpening(t *testing.T) {
	// The clock is pinned to now, because the admin token is issued at real time.
	now := time.Now().UTC().Truncate(time.Second)
	h, _ := newClockHarness(t, now)
	h.freezeWorld()
	everyDay := []int{0, 1, 2, 3, 4, 5, 6}
	always := h.mustDo("POST", "/api/v1/admin/change-windows", changeWindowBody(map[string]any{
		"name": "Always", "weekdays": everyDay, "start": "00:00", "end": "24:00", "timezone": "UTC",
	}), http.StatusCreated)
	if always["open_now"] != true || always["next_opens_at"] != nil {
		t.Errorf("an every-day window = %v, want open now with no next opening", always)
	}
	// A window on tomorrow's weekday only is closed now and opens at 09:00 UTC tomorrow.
	tomorrow := now.AddDate(0, 0, 1)
	wantNext := time.Date(tomorrow.Year(), tomorrow.Month(), tomorrow.Day(), 9, 0, 0, 0, time.UTC).Format(time.RFC3339)
	other := h.mustDo("POST", "/api/v1/admin/change-windows", changeWindowBody(map[string]any{
		"name": "Tomorrow", "weekdays": []int{int(tomorrow.Weekday())}, "start": "09:00", "end": "16:00", "timezone": "UTC",
	}), http.StatusCreated)
	if other["open_now"] != false || other["next_opens_at"] != wantNext {
		t.Errorf("a window for tomorrow = %v, want closed, next opening %s", other, wantNext)
	}
	listed := h.mustDo("GET", "/api/v1/change-windows", nil, http.StatusOK)
	if got := windowByID(t, listed, int64(other["id"].(float64))); got["next_opens_at"] != wantNext {
		t.Errorf("listed window = %v", got)
	}
}
