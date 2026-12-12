package auth

import (
	"bytes"
	"strings"
	"testing"
)

func TestFeedTokenRoundTrip(t *testing.T) {
	plaintext, hash, err := NewFeedToken()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(plaintext, FeedTokenPrefix) || len(plaintext) != 48 {
		t.Fatalf("token shape: %q", plaintext)
	}
	got, ok := HashFeedToken(plaintext)
	if !ok || !bytes.Equal(got, hash) || len(hash) != 32 {
		t.Fatalf("HashFeedToken = %x, %v; want %x", got, ok, hash)
	}
}

func TestFeedTokensDiffer(t *testing.T) {
	a, ha, _ := NewFeedToken()
	b, hb, _ := NewFeedToken()
	if a == b || bytes.Equal(ha, hb) {
		t.Fatal("two tokens are equal")
	}
}

func TestHashFeedTokenRefusesOtherShapes(t *testing.T) {
	good, _, _ := NewFeedToken()
	body := strings.TrimPrefix(good, FeedTokenPrefix)
	cases := map[string]string{
		"wrong prefix":     "ycab_" + body,
		"no prefix":        body,
		"too short":        good[:len(good)-1],
		"too long":         good + "A",
		"standard base64":  FeedTokenPrefix + strings.Repeat("+", 43),
		"padded":           FeedTokenPrefix + body[:42] + "=",
		"trailing newline": good[:len(good)-1] + "\n",
		"empty":            "",
	}
	for name, text := range cases {
		if _, ok := HashFeedToken(text); ok {
			t.Errorf("%s: %q was accepted", name, text)
		}
	}
}
