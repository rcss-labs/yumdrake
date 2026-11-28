package secrets

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
)

// formatVersionSealed is the first byte of a value sealed to a public key.
// Layout: version, ephemeral X25519 public key (32 bytes), nonce (12 bytes),
// AES-256-GCM ciphertext. Local mode uses it for deployment credentials, so
// the orchestrator can write them and only the runner can read them.
const formatVersionSealed byte = 2

const (
	x25519KeySize = 32
	sealedNonce   = 12
	// labelSealKey and labelRunnerPrivate keep the two derivations apart.
	labelSealKey       = "yumdrake local sealed value v1:"
	labelRunnerPrivate = "yumdrake local runner x25519 private key v1"
)

// runnerPrivateKey derives the runner's X25519 private key from its 32-byte
// secret.
func runnerPrivateKey(runnerKey []byte) (*ecdh.PrivateKey, error) {
	if len(runnerKey) != keySize {
		return nil, fmt.Errorf("secrets: runner key must be %d bytes, got %d", keySize, len(runnerKey))
	}
	seed, err := hkdf.Key(sha256.New, runnerKey, nil, labelRunnerPrivate, x25519KeySize)
	if err != nil {
		return nil, errors.New("secrets: cannot derive the runner private key")
	}
	private, err := ecdh.X25519().NewPrivateKey(seed)
	if err != nil {
		return nil, errors.New("secrets: cannot derive the runner private key")
	}
	return private, nil
}

// DeployPublicKey returns the X25519 public key that deployment credentials
// are sealed to for the given runner key. It is a public value.
func DeployPublicKey(runnerKey []byte) ([]byte, error) {
	private, err := runnerPrivateKey(runnerKey)
	if err != nil {
		return nil, err
	}
	return private.PublicKey().Bytes(), nil
}

func sealAEAD(shared, ephemeralPublic, recipientPublic []byte, purpose string) (cipher.AEAD, error) {
	salt := append(append([]byte{}, ephemeralPublic...), recipientPublic...)
	key, err := hkdf.Key(sha256.New, shared, salt, labelSealKey+purpose, keySize)
	if err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}

// sealTo encrypts plaintext so that only the holder of the private key for
// recipient can read it. The purpose is bound into the key and the tag.
func sealTo(recipient *ecdh.PublicKey, purpose string, plaintext []byte) ([]byte, error) {
	ephemeral, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		return nil, errors.New("secrets: cannot generate an ephemeral key")
	}
	shared, err := ephemeral.ECDH(recipient)
	if err != nil {
		return nil, errors.New("secrets: cannot seal to this public key")
	}
	aead, err := sealAEAD(shared, ephemeral.PublicKey().Bytes(), recipient.Bytes(), purpose)
	if err != nil {
		return nil, errors.New("secrets: cannot initialise the sealing cipher")
	}
	nonce := make([]byte, sealedNonce)
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return nil, errors.New("secrets: cannot generate a nonce")
	}
	out := make([]byte, 0, 1+x25519KeySize+sealedNonce+len(plaintext)+aead.Overhead())
	out = append(out, formatVersionSealed)
	out = append(out, ephemeral.PublicKey().Bytes()...)
	out = append(out, nonce...)
	return aead.Seal(out, nonce, plaintext, additionalData(formatVersionSealed, purpose)), nil
}

// openSealed reverses sealTo with the runner's secret.
func openSealed(runnerKey []byte, purpose string, sealed []byte) ([]byte, error) {
	if len(sealed) < 1+x25519KeySize+sealedNonce+16 || sealed[0] != formatVersionSealed {
		return nil, errDecrypt
	}
	private, err := runnerPrivateKey(runnerKey)
	if err != nil {
		return nil, errDecrypt
	}
	ephemeralBytes := sealed[1 : 1+x25519KeySize]
	ephemeral, err := ecdh.X25519().NewPublicKey(ephemeralBytes)
	if err != nil {
		return nil, errDecrypt
	}
	shared, err := private.ECDH(ephemeral)
	if err != nil {
		return nil, errDecrypt
	}
	aead, err := sealAEAD(shared, ephemeralBytes, private.PublicKey().Bytes(), purpose)
	if err != nil {
		return nil, errDecrypt
	}
	nonce := sealed[1+x25519KeySize : 1+x25519KeySize+sealedNonce]
	plaintext, err := aead.Open(nil, nonce, sealed[1+x25519KeySize+sealedNonce:], additionalData(sealed[0], purpose))
	if err != nil {
		return nil, errDecrypt
	}
	return plaintext, nil
}
