package secrets

import (
	"bytes"
	"context"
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
