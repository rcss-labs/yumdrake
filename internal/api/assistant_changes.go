package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/rcss-labs/yumdrake/internal/store"
)

const (
	changesDefaultLimit = 5
	changesMaxLimit     = 20
	// changesScanned is how many audit entries one request reads to find that many that changed something.
	changesScanned = 60
)

// assistantSettingChange is one setting that differs between two saves; From is "" for a setting that was not
// there before.
type assistantSettingChange struct {
	Field string `json:"field"`
	From  string `json:"from"`
	To    string `json:"to"`
}

type assistantSettingsChange struct {
	At      time.Time                `json:"at"`
	Actor   string                   `json:"actor"`
	Changes []assistantSettingChange `json:"changes"`
}

// assistantChangesView is the answer of GET /api/v1/admin/assistant/changes.
type assistantChangesView struct {
	Items []assistantSettingsChange `json:"items"`
}

// flattenSettings writes every scalar of a decoded JSON value into out, keyed by its dotted path. The prices
// are skipped: entries written before they were looked up carry them, and an administrator no longer sets them.
func flattenSettings(prefix string, value any, out map[string]string) {
	switch typed := value.(type) {
	case map[string]any:
		for key, item := range typed {
			path := key
			if prefix != "" {
				path = prefix + "." + key
			}
			if path == "prices" {
				continue
			}
			flattenSettings(path, item, out)
		}
	case nil:
		out[prefix] = ""
	case string:
		out[prefix] = typed
	case float64:
		out[prefix] = strconv.FormatFloat(typed, 'f', -1, 64)
	default:
		out[prefix] = fmt.Sprint(typed)
	}
}

func flatSettings(raw json.RawMessage) map[string]string {
	out := map[string]string{}
	var decoded any
	if err := json.Unmarshal(raw, &decoded); err == nil {
		flattenSettings("", decoded, out)
	}
	return out
}

// diffAssistantSettings lists the settings that differ between two audit details, by field name.
func diffAssistantSettings(before, after json.RawMessage) []assistantSettingChange {
	was, now := flatSettings(before), flatSettings(after)
	fields := make([]string, 0, len(now))
	for field := range now {
		fields = append(fields, field)
	}
	for field := range was {
		if _, ok := now[field]; !ok {
			fields = append(fields, field)
		}
	}
	sort.Strings(fields)
	changes := []assistantSettingChange{}
	for _, field := range fields {
		from, hadBefore := was[field]
		to, hasNow := now[field]
		if hadBefore && hasNow && from == to {
			continue
		}
		changes = append(changes, assistantSettingChange{Field: field, From: from, To: to})
	}
	return changes
}

// getAssistantChanges lists the latest saves of the settings that changed something, newest first, each with
// what it changed. A save is compared with the one before it, so the very first has nothing to show.
func (s *server) getAssistantChanges(w http.ResponseWriter, r *http.Request) {
	if !s.requireAssistantAdmin(w, r) {
		return
	}
	limit := changesDefaultLimit
	if raw := r.URL.Query().Get("limit"); raw != "" {
		parsed, err := strconv.Atoi(raw)
		if err != nil || parsed < 1 || parsed > changesMaxLimit {
			invalid(w, fmt.Sprintf("limit must be from 1 to %d", changesMaxLimit))
			return
		}
		limit = parsed
	}
	entries, err := store.ListAudit(r.Context(), s.Pool, store.AuditFilter{Limit: changesScanned, Action: "assistant.settings.update"})
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	view := assistantChangesView{Items: []assistantSettingsChange{}}
	for i := 0; i+1 < len(entries) && len(view.Items) < limit; i++ {
		changes := diffAssistantSettings(entries[i+1].Detail, entries[i].Detail)
		if len(changes) == 0 {
			continue
		}
		actor := strings.TrimSpace(entries[i].Actor)
		view.Items = append(view.Items, assistantSettingsChange{At: entries[i].At, Actor: actor, Changes: changes})
	}
	writeJSON(w, http.StatusOK, view)
}
