package auth

import "errors"

// FeedTokenPrefix starts every calendar feed token: ycal_ followed by the
// unpadded base64url of 32 random bytes (48 characters in all).
const FeedTokenPrefix = "ycal_"

// NewFeedToken makes a calendar feed token. Only hash (the sha256 of the 32
// random bytes) is ever stored; the plaintext exists in the link alone.
func NewFeedToken() (plaintext string, hash []byte, err error) {
	return "", nil, errors.New("auth.NewFeedToken: not implemented")
}

// HashFeedToken returns the hash to look a presented token up by. ok is false
// unless the text is exactly what NewFeedToken makes; anything else is refused
// before the database is asked.
func HashFeedToken(plaintext string) (hash []byte, ok bool) {
	_ = plaintext
	return nil, false
}
