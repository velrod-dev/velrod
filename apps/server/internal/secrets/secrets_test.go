package secrets

import (
	"bytes"
	"encoding/base64"
	"errors"
	"strings"
	"testing"
)

func newBox(t *testing.T, fill byte) *Box {
	t.Helper()
	b, err := New(bytes.Repeat([]byte{fill}, KeySize))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestSealOpenRoundTrip(t *testing.T) {
	b := newBox(t, 1)
	sealed := b.Seal([]byte("private key"), "label")

	if bytes.Contains(sealed, []byte("private key")) {
		t.Fatal("sealed value contains the plaintext")
	}
	got, err := b.Open(sealed, "label")
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "private key" {
		t.Fatalf("Open = %q, want %q", got, "private key")
	}
}

func TestSealUsesAFreshNonceEachTime(t *testing.T) {
	b := newBox(t, 1)
	if bytes.Equal(b.Seal([]byte("same"), "label"), b.Seal([]byte("same"), "label")) {
		t.Fatal("sealing the same value twice gave the same output")
	}
}

func TestOpenRejects(t *testing.T) {
	b := newBox(t, 1)
	sealed := b.Seal([]byte("private key"), "label")
	tampered := bytes.Clone(sealed)
	tampered[len(tampered)-1] ^= 1
	otherVersion := bytes.Clone(sealed)
	otherVersion[0] = 2

	tests := []struct {
		name   string
		box    *Box
		sealed []byte
		label  string
	}{
		{"another key", newBox(t, 2), sealed, "label"},
		{"another label", b, sealed, "other"},
		{"altered ciphertext", b, tampered, "label"},
		{"unknown version", b, otherVersion, "label"},
		{"truncated", b, sealed[:10], "label"},
		{"empty", b, nil, "label"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if _, err := tt.box.Open(tt.sealed, tt.label); !errors.Is(err, ErrDecrypt) {
				t.Fatalf("Open error = %v, want ErrDecrypt", err)
			}
		})
	}
}

func TestFromEnv(t *testing.T) {
	valid := base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{7}, KeySize))
	short := base64.StdEncoding.EncodeToString([]byte("too-short-secret"))
	tests := []struct {
		name    string
		value   string
		wantErr string
	}{
		{"valid", valid, ""},
		{"surrounding whitespace", " " + valid + "\n", ""},
		{"unset", "", "is not set"},
		{"not base64", "not base64!", "not valid base64"},
		{"wrong length", short, "must be 32 bytes once decoded, got 16"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv(KeyEnv, tt.value)
			b, err := FromEnv()
			if tt.wantErr == "" {
				if err != nil || b == nil {
					t.Fatalf("FromEnv = %v, %v; want a box", b, err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("FromEnv error = %v, want it to contain %q", err, tt.wantErr)
			}
			if strings.TrimSpace(tt.value) != "" && strings.Contains(err.Error(), strings.TrimSpace(tt.value)) {
				t.Fatalf("error leaks the key: %v", err)
			}
		})
	}
}
