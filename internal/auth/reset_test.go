package auth

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"strings"
	"testing"
)

func TestHashResetTokenRejectsMalformed(t *testing.T) {
	plaintext, hash, err := NewResetToken()
	if err != nil {
		t.Fatalf("NewResetToken: %v", err)
	}
	if len(plaintext) != 43 {
		t.Fatalf("token length = %d, want 43", len(plaintext))
	}
	got, ok := HashResetToken(plaintext)
	if !ok || !bytes.Equal(got, hash) {
		t.Fatalf("HashResetToken(valid) = %x, %v; want the hash NewResetToken returned", got, ok)
	}
	raw, _ := base64.RawURLEncoding.DecodeString(plaintext)
	if sum := sha256.Sum256(raw); !bytes.Equal(hash, sum[:]) {
		t.Error("the stored hash is not sha256 of the token bytes")
	}

	valid32 := strings.Repeat("A", 43)
	for name, text := range map[string]string{
		"empty":           "",
		"too short":       plaintext[:42],
		"too long":        plaintext + "A",
		"padded":          plaintext[:42] + "=",
		"standard base64": strings.Repeat("+", 43),
		"slash":           strings.Repeat("/", 43),
		"non base64":      strings.Repeat("!", 43),
		"spaces":          strings.Repeat(" ", 43),
		"unicode":         strings.Repeat("é", 22),
		"newline":         valid32[:42] + "\n",
	} {
		if hash, ok := HashResetToken(text); ok || hash != nil {
			t.Errorf("%s: HashResetToken accepted %q", name, text)
		}
	}
}

func TestResetLinkTrimsSlash(t *testing.T) {
	const token = "tok"
	for name, base := range map[string]string{
		"plain":          "https://yumdrake.test",
		"one slash":      "https://yumdrake.test/",
		"with a path":    "https://yumdrake.test/app",
		"path and slash": "https://yumdrake.test/app/",
	} {
		want := strings.TrimSuffix(base, "/") + "/reset-password#" + token
		if got := ResetLink(base, token); got != want {
			t.Errorf("%s: ResetLink = %q, want %q", name, got, want)
		}
	}
}
