package auth

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"strings"
	"time"
)

const (
	// ResetTokenTTL is how long a password reset link works.
	ResetTokenTTL = 24 * time.Hour

	resetTokenBytes = 32
	// resetTokenLength is 32 bytes as unpadded base64url.
	resetTokenLength = 43
)

// NewResetToken makes a password reset token: 32 random bytes as unpadded
// base64url. Only hash (sha256 of the bytes) is ever stored; the plaintext
// exists in the link alone.
func NewResetToken() (plaintext string, hash []byte, err error) {
	raw := make([]byte, resetTokenBytes)
	if _, err := rand.Read(raw); err != nil {
		return "", nil, fmt.Errorf("generate reset token: %w", err)
	}
	sum := sha256.Sum256(raw)
	return base64.RawURLEncoding.EncodeToString(raw), sum[:], nil
}

// HashResetToken returns the hash to look a presented token up by. ok is false
// unless the text is exactly what NewResetToken makes: 43 characters of
// base64url that decode to 32 bytes. Anything else is refused before the
// database is asked.
func HashResetToken(plaintext string) (hash []byte, ok bool) {
	if len(plaintext) != resetTokenLength {
		return nil, false
	}
	raw, err := base64.RawURLEncoding.Strict().DecodeString(plaintext)
	if err != nil || len(raw) != resetTokenBytes {
		return nil, false
	}
	sum := sha256.Sum256(raw)
	return sum[:], true
}

// ResetLink is the address a person opens to choose a new password. The token
// is in the fragment, which browsers never send to a server or write to logs.
func ResetLink(publicURL, plaintext string) string {
	return strings.TrimSuffix(publicURL, "/") + "/reset-password#" + plaintext
}
