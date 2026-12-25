package seal

import (
	"bytes"
	"encoding/base64"
	"errors"
	"testing"
)

func box(t *testing.T, fill byte, purpose string) *Box {
	t.Helper()
	b, err := New(bytes.Repeat([]byte{fill}, 32), purpose)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestOnlyTheSameKeyPurposeAndContextOpen(t *testing.T) {
	b := box(t, 1, "refresh-token")
	sealed := b.SealString([]byte("secret"), "session-1")
	if got, err := b.OpenString(sealed, "session-1"); err != nil || string(got) != "secret" {
		t.Fatalf("OpenString = %q, %v", got, err)
	}
	if b.SealString([]byte("secret"), "session-1") == sealed {
		t.Fatal("equal secrets produce equal output")
	}
	raw, err := base64.RawURLEncoding.DecodeString(sealed)
	if err != nil {
		t.Fatal(err)
	}
	for i := range raw {
		changed := bytes.Clone(raw)
		changed[i] ^= 1
		if _, err := b.Open(changed, "session-1"); !errors.Is(err, ErrOpen) {
			t.Fatalf("byte %d can be changed: %v", i, err)
		}
	}
	for name, open := range map[string]func() ([]byte, error){
		"context":    func() ([]byte, error) { return b.OpenString(sealed, "session-2") },
		"purpose":    func() ([]byte, error) { return box(t, 1, "cookie").OpenString(sealed, "session-1") },
		"key":        func() ([]byte, error) { return box(t, 2, "refresh-token").OpenString(sealed, "session-1") },
		"short":      func() ([]byte, error) { return b.OpenString("AAAA", "session-1") },
		"empty":      func() ([]byte, error) { return b.OpenString("", "session-1") },
		"not base64": func() ([]byte, error) { return b.OpenString("%%%", "session-1") },
	} {
		if _, err := open(); !errors.Is(err, ErrOpen) {
			t.Errorf("wrong %s: %v", name, err)
		}
	}
}

func TestParseKey(t *testing.T) {
	key := bytes.Repeat([]byte{0xfb, 0xff}, 16)
	for _, encoding := range []*base64.Encoding{base64.StdEncoding, base64.RawStdEncoding, base64.URLEncoding, base64.RawURLEncoding} {
		if got, err := ParseKey(encoding.EncodeToString(key) + "\n"); err != nil || !bytes.Equal(got, key) {
			t.Errorf("ParseKey = %x, %v", got, err)
		}
	}
	for _, invalid := range []string{"", "not a key", base64.StdEncoding.EncodeToString(key[:16])} {
		if _, err := ParseKey(invalid); err == nil {
			t.Errorf("%q was accepted", invalid)
		}
	}
}

func TestNewRejectsWeakSetup(t *testing.T) {
	if _, err := New(make([]byte, 16), "cookie"); err == nil {
		t.Fatal("a 16-byte key was accepted")
	}
	if _, err := New(make([]byte, 32), ""); err == nil {
		t.Fatal("an empty purpose was accepted")
	}
}
