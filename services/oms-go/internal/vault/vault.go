// Package vault provides AES-256-GCM encryption for secrets stored at rest.
//
// The master key ring is supplied exclusively from environment variables by
// internal/config. Ciphertexts are stored as separate ciphertext, nonce and
// key-version columns so keys can be rotated without re-encrypting every row
// at once. Every encryption/decryption requires non-empty associated data
// (AAD); broker credentials bind the row id, user id, broker and field name.
package vault

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"

	"github.com/google/uuid"
)

const (
	KeySize   = 32
	NonceSize = 12

	maxKeyVersion = 32767 // PostgreSQL SMALLINT upper bound
)

var (
	ErrInvalidKeyRing  = errors.New("vault: invalid key ring")
	ErrInvalidEnvelope = errors.New("vault: invalid envelope")
	ErrUnknownKey      = errors.New("vault: unknown key version")
	ErrDecrypt         = errors.New("vault: decryption failed")
	ErrInvalidAAD      = errors.New("vault: invalid associated data")
)

// Envelope is the encrypted form of one secret. Nonce is always 12 bytes.
type Envelope struct {
	Ciphertext []byte
	Nonce      []byte
	KeyVersion uint16
}

// Vault holds a versioned AES-256-GCM key ring and a single active version
// used for new encryptions. Older versions remain available for decryption.
type Vault struct {
	active uint16
	keys   map[uint16][]byte
}

// ParseKeyRing parses a spec of comma-separated "version:base64-key" entries,
// for example "1:base64...==,2:base64...==". If activeVersion is zero the
// highest version in the ring is used as the active encryption key.
func ParseKeyRing(spec string, activeVersion uint16) (*Vault, error) {
	spec = strings.TrimSpace(spec)
	if spec == "" {
		return nil, fmt.Errorf("%w: empty key ring", ErrInvalidKeyRing)
	}

	keys := make(map[uint16][]byte)
	for _, entry := range strings.Split(spec, ",") {
		entry = strings.TrimSpace(entry)
		if entry == "" {
			return nil, fmt.Errorf("%w: blank entry", ErrInvalidKeyRing)
		}
		parts := strings.SplitN(entry, ":", 2)
		if len(parts) != 2 {
			return nil, fmt.Errorf("%w: entry must be version:base64", ErrInvalidKeyRing)
		}
		v, err := strconv.ParseUint(strings.TrimSpace(parts[0]), 10, 16)
		if err != nil || v == 0 || v > maxKeyVersion {
			return nil, fmt.Errorf("%w: key version must be between 1 and %d", ErrInvalidKeyRing, maxKeyVersion)
		}
		if _, exists := keys[uint16(v)]; exists {
			return nil, fmt.Errorf("%w: duplicate key version %d", ErrInvalidKeyRing, v)
		}
		raw := strings.TrimSpace(parts[1])
		key, err := base64.StdEncoding.DecodeString(raw)
		if err != nil {
			// Accept unpadded base64 as a convenience while still requiring
			// exactly 32 decoded bytes.
			key, err = base64.RawStdEncoding.DecodeString(raw)
			if err != nil {
				return nil, fmt.Errorf("%w: key version %d is not valid base64", ErrInvalidKeyRing, v)
			}
		}
		if len(key) != KeySize {
			return nil, fmt.Errorf("%w: key version %d must decode to %d bytes", ErrInvalidKeyRing, v, KeySize)
		}
		keys[uint16(v)] = key
	}

	return New(keys, activeVersion)
}

// New builds a vault from raw key bytes. The map and slices are copied.
// If active is zero, the highest key version is activated.
func New(keys map[uint16][]byte, active uint16) (*Vault, error) {
	if len(keys) == 0 {
		return nil, fmt.Errorf("%w: no keys", ErrInvalidKeyRing)
	}
	copied := make(map[uint16][]byte, len(keys))
	var highest uint16
	for version, key := range keys {
		if version == 0 || version > maxKeyVersion {
			return nil, fmt.Errorf("%w: key version must be between 1 and %d", ErrInvalidKeyRing, maxKeyVersion)
		}
		if len(key) != KeySize {
			return nil, fmt.Errorf("%w: key version %d must be %d bytes", ErrInvalidKeyRing, version, KeySize)
		}
		allZero := true
		for _, b := range key {
			if b != 0 {
				allZero = false
				break
			}
		}
		if allZero {
			return nil, fmt.Errorf("%w: key version %d must not be all zero", ErrInvalidKeyRing, version)
		}
		copied[version] = append([]byte(nil), key...)
		if version > highest {
			highest = version
		}
	}
	if active == 0 {
		active = highest
	}
	if _, ok := copied[active]; !ok {
		return nil, fmt.Errorf("%w: active key version %d is not in the key ring", ErrInvalidKeyRing, active)
	}
	return &Vault{active: active, keys: copied}, nil
}

// ActiveKeyVersion returns the version used for new encryptions.
func (v *Vault) ActiveKeyVersion() uint16 {
	return v.active
}

// Encrypt seals plaintext under the active key using a fresh random 96-bit
// nonce. aad is mandatory and must be reproduced exactly for decryption.
func (v *Vault) Encrypt(plaintext, aad []byte) (Envelope, error) {
	if v == nil {
		return Envelope{}, fmt.Errorf("%w: nil vault", ErrInvalidKeyRing)
	}
	if len(aad) == 0 {
		return Envelope{}, fmt.Errorf("%w: associated data is required", ErrInvalidAAD)
	}
	gcm, err := newGCM(v.keys[v.active])
	if err != nil {
		return Envelope{}, err
	}
	nonce := make([]byte, NonceSize)
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return Envelope{}, fmt.Errorf("vault: generate nonce: %w", err)
	}
	ciphertext := gcm.Seal(nil, nonce, plaintext, aad)
	return Envelope{
		Ciphertext: ciphertext,
		Nonce:      nonce,
		KeyVersion: v.active,
	}, nil
}

// Decrypt opens an envelope with the key version recorded in it. The supplied
// AAD must match the AAD used during encryption.
func (v *Vault) Decrypt(env Envelope, aad []byte) ([]byte, error) {
	if v == nil {
		return nil, fmt.Errorf("%w: nil vault", ErrInvalidKeyRing)
	}
	if len(aad) == 0 {
		return nil, fmt.Errorf("%w: associated data is required", ErrInvalidAAD)
	}
	if env.KeyVersion == 0 || len(env.Nonce) != NonceSize || len(env.Ciphertext) == 0 {
		return nil, ErrInvalidEnvelope
	}
	key, ok := v.keys[env.KeyVersion]
	if !ok {
		return nil, fmt.Errorf("%w: %d", ErrUnknownKey, env.KeyVersion)
	}
	gcm, err := newGCM(key)
	if err != nil {
		return nil, err
	}
	if len(env.Nonce) != gcm.NonceSize() || len(env.Ciphertext) < gcm.Overhead() {
		return nil, ErrInvalidEnvelope
	}
	plaintext, err := gcm.Open(nil, env.Nonce, env.Ciphertext, aad)
	if err != nil {
		return nil, ErrDecrypt
	}
	return plaintext, nil
}

func newGCM(key []byte) (cipher.AEAD, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, fmt.Errorf("vault: init AES: %w", err)
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, fmt.Errorf("vault: init GCM: %w", err)
	}
	return gcm, nil
}

// BrokerCredentialAAD builds canonical AAD binding a broker_connections row
// to its owner, broker and encrypted field ("api_key", "api_secret" or
// "access_token"). Changing any component makes decryption fail.
func BrokerCredentialAAD(rowID, userID uuid.UUID, broker, field string) ([]byte, error) {
	if rowID == uuid.Nil || userID == uuid.Nil {
		return nil, fmt.Errorf("%w: row id and user id are required", ErrInvalidAAD)
	}
	switch broker {
	case "ZERODHA", "DHAN":
	default:
		return nil, fmt.Errorf("%w: unsupported broker %q", ErrInvalidAAD, broker)
	}
	switch field {
	case "api_key", "api_secret", "access_token":
	default:
		return nil, fmt.Errorf("%w: unsupported field %q", ErrInvalidAAD, field)
	}
	canonical := "inditradeos:broker_credential:v1" +
		"\x00row_id=" + rowID.String() +
		"\x00user_id=" + userID.String() +
		"\x00broker=" + broker +
		"\x00field=" + field
	return []byte(canonical), nil
}

// WebhookSecretAAD builds canonical AAD binding a webhook_endpoints row to its
// owner/strategy and encrypted HMAC field. Changing any component makes
// decryption fail.
func WebhookSecretAAD(endpointID, userID, strategyID uuid.UUID, field string) ([]byte, error) {
	if endpointID == uuid.Nil || userID == uuid.Nil || strategyID == uuid.Nil {
		return nil, fmt.Errorf("%w: endpoint, user and strategy ids are required", ErrInvalidAAD)
	}
	if field != "hmac_secret" {
		return nil, fmt.Errorf("%w: unsupported webhook field %q", ErrInvalidAAD, field)
	}
	canonical := "inditradeos:webhook_secret:v1" +
		"\x00endpoint_id=" + endpointID.String() +
		"\x00user_id=" + userID.String() +
		"\x00strategy_id=" + strategyID.String() +
		"\x00field=" + field
	return []byte(canonical), nil
}
