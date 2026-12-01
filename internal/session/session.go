// Package session implements server-side sign-in sessions stored in Valkey,
// the session cookie, and the same-origin check for state-changing requests.
//
// Session ids are bearer secrets: they are never logged or placed in errors.
package session

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	valkey "github.com/valkey-io/valkey-go"
)

const (
	// CookieName is the name of the session cookie.
	CookieName = "yumdrake_session"
	// IdleTimeout is how long a session survives without being used.
	IdleTimeout = 8 * time.Hour
	// MaxAge is the longest a session lives, regardless of activity.
	MaxAge = 24 * time.Hour

	idBytes  = 32
	idLength = 43 // base64url (unpadded) length of idBytes
)

var (
	// ErrNoSession means the id is unknown, expired (idle or maximum age) or malformed.
	ErrNoSession = errors.New("session: no such session")
	// ErrUnavailable means Valkey could not be reached or answered with an error.
	// Callers must treat it as neither "signed in" nor "signed out".
	ErrUnavailable = errors.New("session: store unavailable")
)

// Session is a signed-in browser session.
type Session struct {
	ID         string
	UserID     int64
	CreatedAt  time.Time
	LastSeenAt time.Time
}

// stored is the JSON document kept under session:<hex sha256 of the id>. The id is not part of the value.
type stored struct {
	UserID     int64     `json:"user_id"`
	CreatedAt  time.Time `json:"created_at"`
	LastSeenAt time.Time `json:"last_seen_at"`
}

// Manager creates, reads and deletes sessions.
type Manager struct {
	client valkey.Client
	now    func() time.Time
	prefix string // in front of every key; empty in production
	// recordKey authenticates the stored records (see record.go).
	recordKey []byte

	// afterListingUserSessions is a test seam called between reading a user's
	// session ids and deleting them, to interleave a concurrent Create.
	afterListingUserSessions func()
}

// Option adjusts a Manager.
type Option func(*Manager)

// WithKeyPrefix puts prefix in front of every Valkey key the Manager uses.
func WithKeyPrefix(prefix string) Option { return func(m *Manager) { m.prefix = prefix } }

// NewManager returns a Manager using c. now is injectable for tests.
// recordKey (from DeriveRecordKey) authenticates the records the Manager
// stores, and must be the same on every orchestrator replica and across
// restarts, or everyone is signed out. It is required: NewManager panics
// without one rather than silently use a key nobody else knows.
func NewManager(c valkey.Client, now func() time.Time, recordKey []byte, opts ...Option) *Manager {
	if len(recordKey) == 0 {
		panic("session: NewManager needs a record key")
	}
	m := &Manager{client: c, now: now, recordKey: recordKey}
	for _, opt := range opts {
		opt(m)
	}
	return m
}

// hashID is how an id appears in Valkey: the cookie value itself is never
// stored, so a reader of the keys cannot sign in with what it finds there.
func hashID(id string) string {
	sum := sha256.Sum256([]byte(id))
	return hex.EncodeToString(sum[:])
}

func (m *Manager) sessionKey(id string) string { return m.prefix + "session:" + hashID(id) }
func (m *Manager) userSessionsKey(userID int64) string {
	return m.prefix + "user-sessions:" + strconv.FormatInt(userID, 10)
}

func unavailable(err error) error {
	return fmt.Errorf("%w: %w", ErrUnavailable, err)
}

func validID(id string) bool {
	if len(id) != idLength {
		return false
	}
	raw, err := base64.RawURLEncoding.DecodeString(id)
	return err == nil && len(raw) == idBytes
}

func validHash(h string) bool {
	raw, err := hex.DecodeString(h)
	return err == nil && len(raw) == sha256.Size
}

// Create starts a session for userID.
func (m *Manager) Create(ctx context.Context, userID int64) (Session, error) {
	raw := make([]byte, idBytes)
	if _, err := rand.Read(raw); err != nil {
		return Session{}, fmt.Errorf("session: generate id: %w", err)
	}
	now := m.now()
	s := Session{
		ID:         base64.RawURLEncoding.EncodeToString(raw),
		UserID:     userID,
		CreatedAt:  now,
		LastSeenAt: now,
	}
	doc, err := json.Marshal(stored{UserID: userID, CreatedAt: now, LastSeenAt: now})
	if err != nil {
		return Session{}, fmt.Errorf("session: encode: %w", err)
	}
	b := m.client.B()
	setKey := m.userSessionsKey(userID)
	key := m.sessionKey(s.ID)
	results := m.client.DoMulti(ctx,
		b.Set().Key(key).Value(m.SealRecord(key, doc)).Px(IdleTimeout).Build(),
		b.Sadd().Key(setKey).Member(hashID(s.ID)).Build(),
		// No session outlives MaxAge, so the set may expire that long after its latest addition.
		b.Pexpire().Key(setKey).Milliseconds(MaxAge.Milliseconds()).Build(),
	)
	for _, res := range results {
		if err := res.Error(); err != nil {
			return Session{}, unavailable(err)
		}
	}
	return s, nil
}

// load reads and checks the stored session: the id must be well formed and
// the record present, readable and neither idle nor past its maximum age.
func (m *Manager) load(ctx context.Context, id string) (stored, time.Time, error) {
	if !validID(id) {
		return stored{}, time.Time{}, ErrNoSession
	}
	key := m.sessionKey(id)
	value, err := m.client.Do(ctx, m.client.B().Get().Key(key).Build()).ToString()
	if valkey.IsValkeyNil(err) {
		return stored{}, time.Time{}, ErrNoSession
	}
	if err != nil {
		return stored{}, time.Time{}, unavailable(err)
	}
	// A record that was not written by us for this key (no MAC, a wrong one,
	// or one copied from another key) is no session.
	doc, ok := m.OpenRecord(key, value)
	if !ok {
		return stored{}, time.Time{}, ErrNoSession
	}
	var st stored
	if err := json.Unmarshal(doc, &st); err != nil {
		// A corrupt record cannot authenticate anyone.
		return stored{}, time.Time{}, ErrNoSession
	}
	now := m.now()
	if now.Sub(st.LastSeenAt) > IdleTimeout || now.Sub(st.CreatedAt) > MaxAge {
		return stored{}, time.Time{}, ErrNoSession
	}
	return st, now, nil
}

// Peek returns the session like Get but writes nothing: it neither updates
// the last-seen time nor extends the key's life. It returns the same errors.
func (m *Manager) Peek(ctx context.Context, id string) (Session, error) {
	st, _, err := m.load(ctx, id)
	if err != nil {
		return Session{}, err
	}
	return Session{ID: id, UserID: st.UserID, CreatedAt: st.CreatedAt, LastSeenAt: st.LastSeenAt}, nil
}

// Get returns the session and refreshes its last-seen time. It returns
// ErrNoSession when the id is malformed, unknown, idle for 8h or older than 24h.
func (m *Manager) Get(ctx context.Context, id string) (Session, error) {
	st, now, err := m.load(ctx, id)
	if err != nil {
		return Session{}, err
	}
	key := m.sessionKey(id)

	st.LastSeenAt = now
	updated, err := json.Marshal(st)
	if err != nil {
		return Session{}, fmt.Errorf("session: encode: %w", err)
	}
	// The key must not outlive the maximum age.
	ttl := min(IdleTimeout, st.CreatedAt.Add(MaxAge).Sub(now))
	if ttl < time.Millisecond {
		return Session{}, ErrNoSession
	}
	// XX: do not resurrect a session deleted since the read above.
	setErr := m.client.Do(ctx, m.client.B().Set().Key(key).Value(m.SealRecord(key, updated)).Xx().Px(ttl).Build()).Error()
	if valkey.IsValkeyNil(setErr) {
		return Session{}, ErrNoSession
	}
	if setErr != nil {
		return Session{}, unavailable(setErr)
	}
	return Session{
		ID:         id,
		UserID:     st.UserID,
		CreatedAt:  st.CreatedAt,
		LastSeenAt: now,
	}, nil
}

// Delete removes one session. Deleting an absent session is not an error.
func (m *Manager) Delete(ctx context.Context, id string) error {
	if !validID(id) {
		return nil
	}
	key := m.sessionKey(id)
	value, err := m.client.Do(ctx, m.client.B().Get().Key(key).Build()).ToString()
	if err != nil && !valkey.IsValkeyNil(err) {
		return unavailable(err)
	}
	b := m.client.B()
	cmds := valkey.Commands{b.Del().Key(key).Build()}
	if err == nil {
		// A record that fails its MAC is still deleted; only its owner is unknown.
		var st stored
		if doc, ok := m.OpenRecord(key, value); ok && json.Unmarshal(doc, &st) == nil {
			cmds = append(cmds, b.Srem().Key(m.userSessionsKey(st.UserID)).Member(hashID(id)).Build())
		}
	}
	for _, res := range m.client.DoMulti(ctx, cmds...) {
		if err := res.Error(); err != nil {
			return unavailable(err)
		}
	}
	return nil
}

// DeleteAllForUser removes every session of userID. The user's set may list
// sessions that already expired; those are harmless to delete again.
func (m *Manager) DeleteAllForUser(ctx context.Context, userID int64) error {
	return m.DeleteAllForUserExcept(ctx, userID, "")
}

// DeleteAllForUserExcept is DeleteAllForUser that leaves the session keepID
// alone: its key is not deleted and it stays in the user's set. An empty
// keepID keeps nothing.
func (m *Manager) DeleteAllForUserExcept(ctx context.Context, userID int64, keepID string) error {
	keepHash := ""
	if keepID != "" {
		keepHash = hashID(keepID)
	}
	setKey := m.userSessionsKey(userID)
	ids, err := m.client.Do(ctx, m.client.B().Smembers().Key(setKey).Build()).AsStrSlice()
	if err != nil && !valkey.IsValkeyNil(err) {
		return unavailable(err)
	}
	if m.afterListingUserSessions != nil {
		m.afterListingUserSessions()
	}
	b := m.client.B()
	cmds := make(valkey.Commands, 0, len(ids)+1)
	// The set holds hashed ids, which are already the key suffix.
	removed := make([]string, 0, len(ids))
	for _, hashed := range ids {
		if keepHash != "" && hashed == keepHash {
			continue
		}
		removed = append(removed, hashed)
		if validHash(hashed) {
			cmds = append(cmds, b.Del().Key(m.prefix+"session:"+hashed).Build())
		}
	}
	// Remove only the ids read above rather than deleting the whole set: a
	// session created after SMEMBERS must stay listed so a later call finds it.
	// An emptied set disappears on its own.
	if len(removed) > 0 {
		cmds = append(cmds, b.Srem().Key(setKey).Member(removed...).Build())
	}
	for _, res := range m.client.DoMulti(ctx, cmds...) {
		if err := res.Error(); err != nil {
			return unavailable(err)
		}
	}
	return nil
}

// SetCookie sends the session cookie for s.
func SetCookie(w http.ResponseWriter, s Session) {
	http.SetCookie(w, &http.Cookie{
		Name:     CookieName,
		Value:    s.ID,
		Path:     "/",
		Expires:  s.CreatedAt.Add(MaxAge),
		Secure:   true,
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
	})
}

// ClearCookie tells the browser to drop the session cookie.
func ClearCookie(w http.ResponseWriter) {
	http.SetCookie(w, &http.Cookie{
		Name:     CookieName,
		Value:    "",
		Path:     "/",
		MaxAge:   -1,
		Expires:  time.Unix(0, 0),
		Secure:   true,
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
	})
}

// IDFromRequest returns the session id from the cookie. A missing or
// malformed value reports false, so no Valkey call is wasted on it.
func IDFromRequest(r *http.Request) (string, bool) {
	c, err := r.Cookie(CookieName)
	if err != nil || !validID(c.Value) {
		return "", false
	}
	return c.Value, true
}

// SameOrigin reports whether r may change state. Safe methods always pass.
// Otherwise the Origin header must match publicURL's scheme and host (port
// included); with no Origin, Sec-Fetch-Site must be "same-origin".
func SameOrigin(r *http.Request, publicURL string) bool {
	switch r.Method {
	case http.MethodGet, http.MethodHead, http.MethodOptions:
		return true
	}
	if origin := r.Header.Get("Origin"); origin != "" {
		want, err := url.Parse(publicURL)
		if err != nil || want.Scheme == "" || want.Host == "" {
			return false
		}
		got, err := url.Parse(origin) // "null" parses to an empty host and never matches
		if err != nil || got.Host == "" {
			return false
		}
		return strings.EqualFold(got.Scheme, want.Scheme) && strings.EqualFold(got.Host, want.Host)
	}
	return r.Header.Get("Sec-Fetch-Site") == "same-origin"
}
