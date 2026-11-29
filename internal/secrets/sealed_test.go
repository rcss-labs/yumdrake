package secrets

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/hkdf"
	"crypto/sha256"
	"testing"
)

func TestSealedRoundTripAndTamper(t *testing.T) {
	ctx := context.Background()
	orchestrator, runner, _ := localPair(t)
	plaintext := []byte("AKIAEXAMPLE:secret-access-key")

	sealed, err := orchestrator.Encrypt(ctx, "aws-deploy", plaintext)
	if err != nil {
		t.Fatalf("Encrypt: %v", err)
	}
	if sealed[0] != 2 {
		t.Errorf("version byte = %d, want 2", sealed[0])
	}
	if got, err := runner.Decrypt(ctx, "aws-deploy", sealed); err != nil || !bytes.Equal(got, plaintext) {
		t.Fatalf("round trip = %q, %v", got, err)
	}
	again, _ := orchestrator.Encrypt(ctx, "aws-deploy", plaintext)
	if bytes.Equal(sealed, again) {
		t.Error("two seals of the same value are identical")
	}

	// A flipped bit in each field: version, ephemeral key, nonce, ciphertext, tag.
	for name, offset := range map[string]int{"version": 0, "ephemeral key": 1, "nonce": 1 + 32, "ciphertext": 1 + 32 + 12, "tag": len(sealed) - 1} {
		t.Run("flip "+name, func(t *testing.T) {
			tampered := bytes.Clone(sealed)
			tampered[offset] ^= 0x01
			if got, err := runner.Decrypt(ctx, "aws-deploy", tampered); err == nil {
				t.Errorf("a tampered %s still opened: %q", name, got)
			}
		})
	}
	if _, err := runner.Decrypt(ctx, "aws-deploy", sealed[:len(sealed)-1]); err == nil {
		t.Error("a truncated value opened")
	}
	if _, err := runner.Decrypt(ctx, "aws-deploy", sealed[:10]); err == nil {
		t.Error("a short value opened")
	}

	// The purpose is bound in: open the same bytes as another purpose.
	if _, err := openSealed(keyOf(3), "github-connection", sealed); err == nil {
		t.Error("a value sealed for aws-deploy opened under another purpose")
	}
	// Another runner's key cannot open it.
	if _, err := openSealed(keyOf(9), "aws-deploy", sealed); err == nil {
		t.Error("a value opened with the wrong runner key")
	}
	if got, err := openSealed(keyOf(3), "aws-deploy", sealed); err != nil || !bytes.Equal(got, plaintext) {
		t.Errorf("control: openSealed with the right key = %q, %v", got, err)
	}
}

// openByHand follows the documented format with the standard library only, so
// the format cannot drift without this test noticing: version 2, ephemeral
// X25519 key, nonce, AES-256-GCM; key = HKDF-SHA256 over the ECDH secret with
// salt = ephemeral key then recipient key and info = label then purpose; data
// authenticated = version byte then purpose.
func openByHand(t *testing.T, runnerKey []byte, sealed []byte, salt func(ephemeral, recipient []byte) []byte, aad []byte, purpose string) ([]byte, error) {
	t.Helper()
	private, err := runnerPrivateKey(runnerKey)
	if err != nil {
		t.Fatal(err)
	}
	ephemeralBytes := sealed[1:33]
	ephemeral, err := ecdh.X25519().NewPublicKey(ephemeralBytes)
	if err != nil {
		t.Fatal(err)
	}
	shared, err := private.ECDH(ephemeral)
	if err != nil {
		t.Fatal(err)
	}
	key, err := hkdf.Key(sha256.New, shared, salt(ephemeralBytes, private.PublicKey().Bytes()), "yumdrake local sealed value v1:"+purpose, 32)
	if err != nil {
		t.Fatal(err)
	}
	block, _ := aes.NewCipher(key)
	gcm, _ := cipher.NewGCM(block)
	return gcm.Open(nil, sealed[33:45], sealed[45:], aad)
}

func TestSealedFormatIsPinned(t *testing.T) {
	ctx := context.Background()
	orchestrator, _, _ := localPair(t)
	plaintext := []byte("AKIAEXAMPLE:secret-access-key")
	sealed, err := orchestrator.Encrypt(ctx, "aws-deploy", plaintext)
	if err != nil {
		t.Fatal(err)
	}
	runnerKey := keyOf(3)
	rightSalt := func(e, r []byte) []byte { return append(append([]byte{}, e...), r...) }
	rightAAD := append([]byte{2}, "aws-deploy"...)

	if got, err := openByHand(t, runnerKey, sealed, rightSalt, rightAAD, "aws-deploy"); err != nil || !bytes.Equal(got, plaintext) {
		t.Fatalf("opening by hand = %q, %v; the sealed format is not the documented one", got, err)
	}
	// Controls: each part of the derivation and the tag matters.
	swapped := func(e, r []byte) []byte { return append(append([]byte{}, r...), e...) }
	noSalt := func(e, r []byte) []byte { return nil }
	if _, err := openByHand(t, runnerKey, sealed, swapped, rightAAD, "aws-deploy"); err == nil {
		t.Error("opened with the recipient key before the ephemeral key in the salt")
	}
	if _, err := openByHand(t, runnerKey, sealed, noSalt, rightAAD, "aws-deploy"); err == nil {
		t.Error("opened with no salt")
	}
	if _, err := openByHand(t, runnerKey, sealed, rightSalt, []byte{2}, "aws-deploy"); err == nil {
		t.Error("opened with additional data that does not name the purpose")
	}
	if _, err := openByHand(t, runnerKey, sealed, rightSalt, nil, "aws-deploy"); err == nil {
		t.Error("opened with no additional data")
	}
}

func TestSealedValueWithAnAllZeroEphemeralKeyDoesNotOpen(t *testing.T) {
	ctx := context.Background()
	orchestrator, runner, _ := localPair(t)
	sealed, err := orchestrator.Encrypt(ctx, "aws-deploy", []byte("value"))
	if err != nil {
		t.Fatal(err)
	}
	copy(sealed[1:33], make([]byte, 32))
	if got, err := runner.Decrypt(ctx, "aws-deploy", sealed); err == nil {
		t.Errorf("a value with an all-zero ephemeral key opened: %q", got)
	}
}
