package auth

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"strings"
)

// FeedTokenPrefix starts every calendar feed token: ycal_ followed by the
// unpadded base64url of 32 random bytes (48 characters in all).
const FeedTokenPrefix = "ycal_"

const (
	feedTokenBytes = 32
	// feedTokenLength is the prefix plus 32 bytes as unpadded base64url (43).
	feedTokenLength = len(FeedTokenPrefix) + 43
)

// NewFeedToken makes a calendar feed token. Only hash (the sha256 of the 32
// random bytes) is ever stored; the plaintext exists in the link alone.
func NewFeedToken() (plaintext string, hash []byte, err error) {
	raw := make([]byte, feedTokenBytes)
	if _, err := rand.Read(raw); err != nil {
		return "", nil, fmt.Errorf("generate calendar feed token: %w", err)
	}
	sum := sha256.Sum256(raw)
	return FeedTokenPrefix + base64.RawURLEncoding.EncodeToString(raw), sum[:], nil
}

// HashFeedToken returns the hash to look a presented token up by. ok is false
// unless the text is exactly what NewFeedToken makes; anything else is refused
// before the database is asked.
func HashFeedToken(plaintext string) (hash []byte, ok bool) {
	if len(plaintext) != feedTokenLength || !strings.HasPrefix(plaintext, FeedTokenPrefix) {
		return nil, false
	}
	raw, err := base64.RawURLEncoding.Strict().DecodeString(plaintext[len(FeedTokenPrefix):])
	if err != nil || len(raw) != feedTokenBytes {
		return nil, false
	}
	sum := sha256.Sum256(raw)
	return sum[:], true
}
