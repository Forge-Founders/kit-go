// Package seal encrypts small secrets with AES-256-GCM, such as cookies and
// tokens stored in a database.
package seal

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"strings"
)

const keySize = 32

// ErrOpen means the value was changed, or was sealed with another key, purpose
// or context.
var ErrOpen = errors.New("sealed value cannot be opened")

// Box seals values for one purpose. It is safe for concurrent use.
type Box struct {
	aead cipher.AEAD
}

// ParseKey reads a 32-byte key in base64, such as the output of
// "openssl rand -base64 32". The URL-safe and unpadded forms are accepted.
func ParseKey(encoded string) ([]byte, error) {
	encoded = strings.TrimRight(strings.TrimSpace(encoded), "=")
	encoded = strings.NewReplacer("+", "-", "/", "_").Replace(encoded)
	key, err := base64.RawURLEncoding.DecodeString(encoded)
	if err != nil || len(key) != keySize {
		// The decoding error is left out because it describes the key.
		return nil, errors.New("the key must be 32 bytes in base64")
	}
	return key, nil
}

// New derives the key of one purpose from a 32-byte master key. A value sealed
// for one purpose cannot be opened by another, so one master key can serve
// several uses. Changing the master key or the purpose makes old values
// unreadable.
func New(master []byte, purpose string) (*Box, error) {
	if len(master) != keySize {
		return nil, errors.New("the master key must be 32 bytes")
	}
	if purpose == "" {
		return nil, errors.New("the purpose is required")
	}
	key, err := hkdf.Key(sha256.New, master, nil, purpose, keySize)
	if err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCMWithRandomNonce(block)
	if err != nil {
		return nil, err
	}
	return &Box{aead: aead}, nil
}

// Seal encrypts plaintext. context is not stored and must be the same in Open:
// use the record ID, so a value copied to another record does not open.
func (b *Box) Seal(plaintext []byte, context string) []byte {
	return b.aead.Seal(nil, nil, plaintext, []byte(context))
}

// Open decrypts a value from Seal. Every failure is ErrOpen.
func (b *Box) Open(sealed []byte, context string) ([]byte, error) {
	plaintext, err := b.aead.Open(nil, nil, sealed, []byte(context))
	if err != nil {
		return nil, ErrOpen
	}
	return plaintext, nil
}

// SealString is Seal with a result that fits in a cookie or a URL.
func (b *Box) SealString(plaintext []byte, context string) string {
	return base64.RawURLEncoding.EncodeToString(b.Seal(plaintext, context))
}

// OpenString decrypts a value from SealString.
func (b *Box) OpenString(sealed, context string) ([]byte, error) {
	raw, err := base64.RawURLEncoding.DecodeString(sealed)
	if err != nil {
		return nil, ErrOpen
	}
	return b.Open(raw, context)
}
