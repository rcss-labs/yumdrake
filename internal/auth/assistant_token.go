package auth

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"fmt"
	"time"

	"github.com/rcss-labs/yumdrake/internal/store"
)

// AssistantTokenTTL is how long the delegated token of one assistant request lives.
const AssistantTokenTTL = 5 * time.Minute

// NewAssistantToken mints the delegated token the assistant reads with for one
// request of userID: read-only, limited to view_logs, view_inventory,
// view_audit and use_assistant, and valid for AssistantTokenTTL. The secret
// and its hash are made exactly as NewToken does. Minting writes no audit entry.
func NewAssistantToken(ctx context.Context, db store.DBTX, userID int64, requestID string, now time.Time) (plaintext string, tok store.Token, err error) {
	secret := make([]byte, tokenBytes)
	if _, err := rand.Read(secret); err != nil {
		return "", store.Token{}, fmt.Errorf("generate assistant token: %w", err)
	}
	tok, err = store.CreateAssistantToken(ctx, db, userID, requestID, hashTokenSecret(secret), now.Add(AssistantTokenTTL))
	if err != nil {
		return "", store.Token{}, fmt.Errorf("create assistant token: %w", err)
	}
	return tokenPrefix + base64.RawURLEncoding.EncodeToString(secret), tok, nil
}
