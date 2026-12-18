package vault_test

import (
	"bytes"
	"encoding/base64"
	"errors"
	"fmt"
	"testing"

	"github.com/google/uuid"

	"inditradeos/oms-go/internal/vault"
)

func key(seed byte) []byte {
	b := make([]byte, vault.KeySize)
	for i := range b {
		b[i] = seed + byte(i)
	}
	return b
}

func TestEncryptDecryptRoundTripAndAADBinding(t *testing.T) {
	v, err := vault.New(map[uint16][]byte{1: key(1)}, 0)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if v.ActiveKeyVersion() != 1 {
		t.Fatalf("active version = %d, want 1", v.ActiveKeyVersion())
	}
	rowID, userID := uuid.New(), uuid.New()
	aad, err := vault.BrokerCredentialAAD(rowID, userID, "ZERODHA", "api_key")
	if err != nil {
		t.Fatalf("AAD: %v", err)
	}
	plaintext := []byte("super-secret-api-key-value")

	env1, err := v.Encrypt(plaintext, aad)
	if err != nil {
		t.Fatalf("Encrypt: %v", err)
	}
	if env1.KeyVersion != 1 || len(env1.Nonce) != vault.NonceSize || len(env1.Ciphertext) == 0 {
		t.Fatalf("unexpected envelope: %+v", env1)
	}
	env2, err := v.Encrypt(plaintext, aad)
	if err != nil {
		t.Fatalf("Encrypt second: %v", err)
	}
	if bytes.Equal(env1.Nonce, env2.Nonce) {
		t.Fatal("nonces must be unique per encryption")
	}
	if bytes.Equal(env1.Ciphertext, env2.Ciphertext) {
		t.Fatal("ciphertexts must differ across nonces")
	}

	got, err := v.Decrypt(env1, aad)
	if err != nil {
		t.Fatalf("Decrypt: %v", err)
	}
	if !bytes.Equal(got, plaintext) {
		t.Fatalf("decrypted = %q, want %q", got, plaintext)
	}
	if bytes.Contains(env1.Ciphertext, plaintext) {
		t.Fatal("plaintext leaked into ciphertext")
	}

	// Every AAD component must be bound.
	otherRow, otherUser := uuid.New(), uuid.New()
	badAADs := [][]byte{}
	for _, parts := range []struct {
		row, user uuid.UUID
		broker    string
		field     string
	}{
		{otherRow, userID, "ZERODHA", "api_key"},
		{rowID, otherUser, "ZERODHA", "api_key"},
		{rowID, userID, "DHAN", "api_key"},
		{rowID, userID, "ZERODHA", "api_secret"},
	} {
		a, err := vault.BrokerCredentialAAD(parts.row, parts.user, parts.broker, parts.field)
		if err != nil {
			t.Fatalf("AAD variant: %v", err)
		}
		badAADs = append(badAADs, a)
	}
	for i, bad := range badAADs {
		if _, err := v.Decrypt(env1, bad); !errors.Is(err, vault.ErrDecrypt) {
			t.Fatalf("variant %d: got err %v, want ErrDecrypt", i, err)
		}
	}

	// Tampered ciphertext, nonce and key-version handling.
	tampered := env1
	tampered.Ciphertext = append([]byte(nil), env1.Ciphertext...)
	tampered.Ciphertext[0] ^= 0x01
	if _, err := v.Decrypt(tampered, aad); !errors.Is(err, vault.ErrDecrypt) {
		t.Fatalf("tampered ciphertext err = %v, want ErrDecrypt", err)
	}
	badNonce := env1
	badNonce.Nonce = []byte("short")
	if _, err := v.Decrypt(badNonce, aad); !errors.Is(err, vault.ErrInvalidEnvelope) {
		t.Fatalf("bad nonce err = %v, want ErrInvalidEnvelope", err)
	}
	badVersion := env1
	badVersion.KeyVersion = 99
	if _, err := v.Decrypt(badVersion, aad); !errors.Is(err, vault.ErrUnknownKey) {
		t.Fatalf("unknown version err = %v, want ErrUnknownKey", err)
	}
	if _, err := v.Encrypt(plaintext, nil); !errors.Is(err, vault.ErrInvalidAAD) {
		t.Fatalf("empty AAD encrypt err = %v, want ErrInvalidAAD", err)
	}
}

func TestKeyRotationKeepsOldCiphertextReadable(t *testing.T) {
	k1, k2 := key(1), key(2)
	v1, err := vault.New(map[uint16][]byte{1: k1}, 1)
	if err != nil {
		t.Fatalf("New v1: %v", err)
	}
	aad := []byte("context")
	oldEnv, err := v1.Encrypt([]byte("old-secret"), aad)
	if err != nil {
		t.Fatalf("Encrypt old: %v", err)
	}

	v2, err := vault.New(map[uint16][]byte{1: k1, 2: k2}, 0)
	if err != nil {
		t.Fatalf("New v2: %v", err)
	}
	if v2.ActiveKeyVersion() != 2 {
		t.Fatalf("active = %d, want highest 2", v2.ActiveKeyVersion())
	}
	got, err := v2.Decrypt(oldEnv, aad)
	if err != nil || string(got) != "old-secret" {
		t.Fatalf("decrypt old with rotated ring: %q, %v", got, err)
	}
	newEnv, err := v2.Encrypt([]byte("new-secret"), aad)
	if err != nil {
		t.Fatalf("Encrypt new: %v", err)
	}
	if newEnv.KeyVersion != 2 {
		t.Fatalf("new envelope version = %d, want 2", newEnv.KeyVersion)
	}
	if _, err := v1.Decrypt(newEnv, aad); !errors.Is(err, vault.ErrUnknownKey) {
		t.Fatalf("v1 decrypting v2 envelope err = %v, want ErrUnknownKey", err)
	}
}

func TestParseKeyRing(t *testing.T) {
	k1 := base64.StdEncoding.EncodeToString(key(1))
	k2 := base64.StdEncoding.EncodeToString(key(2))
	v, err := vault.ParseKeyRing(fmt.Sprintf("1:%s, 2:%s", k1, k2), 1)
	if err != nil {
		t.Fatalf("ParseKeyRing: %v", err)
	}
	if v.ActiveKeyVersion() != 1 {
		t.Fatalf("active = %d, want explicit 1", v.ActiveKeyVersion())
	}

	badSpecs := []struct {
		name   string
		spec   string
		active uint16
	}{
		{"empty", "", 0},
		{"no colon", k1, 0},
		{"bad version", "0:" + k1, 0},
		{"duplicate", "1:" + k1 + ",1:" + k2, 0},
		{"short key", "1:" + base64.StdEncoding.EncodeToString([]byte("short")), 0},
		{"bad base64", "1:not-base64!!!", 0},
		{"missing active", "1:" + k1, 2},
		{"all zero", "1:" + base64.StdEncoding.EncodeToString(make([]byte, 32)), 0},
	}
	for _, tc := range badSpecs {
		if _, err := vault.ParseKeyRing(tc.spec, tc.active); !errors.Is(err, vault.ErrInvalidKeyRing) {
			t.Fatalf("%s: err = %v, want ErrInvalidKeyRing", tc.name, err)
		}
	}
}

func TestBrokerCredentialAADValidation(t *testing.T) {
	id := uuid.New()
	if _, err := vault.BrokerCredentialAAD(uuid.Nil, id, "ZERODHA", "api_key"); !errors.Is(err, vault.ErrInvalidAAD) {
		t.Fatalf("nil row err = %v", err)
	}
	if _, err := vault.BrokerCredentialAAD(id, id, "PAPER", "api_key"); !errors.Is(err, vault.ErrInvalidAAD) {
		t.Fatalf("unsupported broker err = %v", err)
	}
	if _, err := vault.BrokerCredentialAAD(id, id, "DHAN", "password"); !errors.Is(err, vault.ErrInvalidAAD) {
		t.Fatalf("unsupported field err = %v", err)
	}
}
