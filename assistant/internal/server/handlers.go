package server

import (
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/rcss-labs/yumdrake/assistant/internal/convo"
	"github.com/rcss-labs/yumdrake/assistant/internal/redact"
	"github.com/rcss-labs/yumdrake/assistant/internal/wire"
)

const listLimit = 30

// storedContent is the content JSON of a stored message: {"text"} for a user row, the full shape for an assistant row.
type storedContent struct {
	Text      string                `json:"text"`
	Tools     []wire.StoredToolLine `json:"tools"`
	Citations []wire.Cite           `json:"citations"`
	Cards     []wire.Card           `json:"cards"`
	Risk      *wire.Risk            `json:"risk"`
	RequestID string                `json:"request_id"`
	Model     string                `json:"model"`
	Units     int64                 `json:"units"`
	Seconds   int                   `json:"seconds"`
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// ownerUser reads the required positive ?user= query parameter; it answers 400 itself when it is missing or bad.
func ownerUser(w http.ResponseWriter, r *http.Request) (int64, bool) {
	user, err := strconv.ParseInt(r.URL.Query().Get("user"), 10, 64)
	if err != nil || user <= 0 {
		http.Error(w, "user must be a positive id", http.StatusBadRequest)
		return 0, false
	}
	return user, true
}

func (s *Server) listConversations(w http.ResponseWriter, r *http.Request) {
	user, ok := ownerUser(w, r)
	if !ok {
		return
	}
	convos, err := s.deps.Conversations.List(r.Context(), user, listLimit)
	if err != nil {
		s.log.Error("list conversations failed", "user", user, "err", err)
		http.Error(w, "could not list conversations", http.StatusInternalServerError)
		return
	}
	summaries := make([]wire.ConversationSummary, 0, len(convos))
	for _, c := range convos {
		summaries = append(summaries, summaryOf(c))
	}
	writeJSON(w, http.StatusOK, map[string]any{"conversations": summaries})
}

func summaryOf(c convo.Conversation) wire.ConversationSummary {
	var page wire.PageContext
	if len(c.Context) > 0 {
		// A context that does not parse only costs the row its "where"; the list still shows.
		_ = json.Unmarshal(c.Context, &page)
	}
	return wire.ConversationSummary{
		ID:        c.ID,
		Task:      c.Task,
		Title:     c.Title,
		UpdatedAt: c.UpdatedAt.UTC().Format(time.RFC3339),
		Context:   page,
	}
}

func (s *Server) getConversation(w http.ResponseWriter, r *http.Request) {
	user, ok := ownerUser(w, r)
	if !ok {
		return
	}
	c, msgs, entries, err := s.deps.Conversations.Get(r.Context(), user, r.PathValue("id"))
	if errors.Is(err, convo.ErrNotFound) {
		http.Error(w, "conversation not found", http.StatusNotFound)
		return
	}
	if err != nil {
		s.log.Error("get conversation failed", "user", user, "err", err)
		http.Error(w, "could not read the conversation", http.StatusInternalServerError)
		return
	}
	out, err := renderConversation(c, msgs, entries)
	if err != nil {
		s.log.Error("render conversation failed", "user", user, "err", err)
		http.Error(w, "could not read the conversation", http.StatusInternalServerError)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// renderConversation shows the owner the conversation with placeholders restored. Tool rows are not stored, so only
// user and assistant rows are rendered.
func renderConversation(c convo.Conversation, msgs []convo.Message, entries []redact.Entry) (wire.Conversation, error) {
	restorer := redact.New(entries)
	var page wire.PageContext
	if len(c.Context) > 0 {
		if err := json.Unmarshal(c.Context, &page); err != nil {
			return wire.Conversation{}, err
		}
	}
	out := wire.Conversation{
		ConversationSummary: summaryOf(c),
		Context:             page,
		Messages:            make([]wire.StoredMessage, 0, len(msgs)),
	}
	for _, m := range msgs {
		if m.Role != "user" && m.Role != "assistant" {
			continue
		}
		var content storedContent
		if err := json.Unmarshal(m.Content, &content); err != nil {
			return wire.Conversation{}, err
		}
		out.Messages = append(out.Messages, restoreMessage(restorer, m.Role, content))
	}
	return out, nil
}

func restoreMessage(restorer *redact.R, role string, content storedContent) wire.StoredMessage {
	msg := wire.StoredMessage{
		Role:      role,
		Text:      restorer.Restore(content.Text),
		Tools:     content.Tools,
		Citations: content.Citations,
		Cards:     content.Cards,
		Risk:      content.Risk,
		RequestID: content.RequestID,
		Model:     content.Model,
		Units:     content.Units,
		Seconds:   content.Seconds,
	}
	for i := range msg.Tools {
		msg.Tools[i].Args = restorer.Restore(msg.Tools[i].Args)
	}
	for i := range msg.Citations {
		msg.Citations[i].Quote = restorer.Restore(msg.Citations[i].Quote)
	}
	return msg
}

func (s *Server) deleteConversation(w http.ResponseWriter, r *http.Request) {
	user, ok := ownerUser(w, r)
	if !ok {
		return
	}
	err := s.deps.Conversations.Delete(r.Context(), user, r.PathValue("id"))
	if errors.Is(err, convo.ErrNotFound) {
		http.Error(w, "conversation not found", http.StatusNotFound)
		return
	}
	if err != nil {
		s.log.Error("delete conversation failed", "user", user, "err", err)
		http.Error(w, "could not delete the conversation", http.StatusInternalServerError)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) deleteUserConversations(w http.ResponseWriter, r *http.Request) {
	user, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || user <= 0 {
		http.Error(w, "user must be a positive id", http.StatusBadRequest)
		return
	}
	deleted, err := s.deps.Conversations.DeleteUser(r.Context(), user)
	if err != nil {
		s.log.Error("delete user conversations failed", "user", user, "err", err)
		http.Error(w, "could not delete the conversations", http.StatusInternalServerError)
		return
	}
	writeJSON(w, http.StatusOK, map[string]int64{"deleted": deleted})
}

func (s *Server) test(w http.ResponseWriter, r *http.Request) {
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	var req wire.TestRequest
	if err := dec.Decode(&req); err != nil {
		http.Error(w, "the test request is not valid", http.StatusBadRequest)
		return
	}
	writeJSON(w, http.StatusOK, s.deps.Tester.Test(r.Context(), req))
}

func (s *Server) info(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, s.deps.Info)
}
