package sshkeys

import (
	"bytes"
	"strings"
	"testing"

	"golang.org/x/crypto/ssh"
)

func TestGenerate(t *testing.T) {
	line, pemBytes, err := generate()
	if err != nil {
		t.Fatal(err)
	}

	if !strings.HasPrefix(line, "ssh-ed25519 ") || strings.Contains(line, "\n") {
		t.Fatalf("public key = %q, want one ssh-ed25519 authorized_keys line", line)
	}
	pub, gotComment, _, _, err := ssh.ParseAuthorizedKey([]byte(line))
	if err != nil {
		t.Fatal(err)
	}
	if gotComment != comment {
		t.Fatalf("comment = %q, want %q", gotComment, comment)
	}

	if !bytes.HasPrefix(pemBytes, []byte("-----BEGIN OPENSSH PRIVATE KEY-----")) {
		t.Fatalf("private key is not in OpenSSH format: %.40q", pemBytes)
	}
	signer, err := ssh.ParsePrivateKey(pemBytes)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(signer.PublicKey().Marshal(), pub.Marshal()) {
		t.Fatal("private key doesn't match the public key")
	}
}

func TestGenerateMakesANewKeyEachTime(t *testing.T) {
	a, _, err := generate()
	if err != nil {
		t.Fatal(err)
	}
	b, _, err := generate()
	if err != nil {
		t.Fatal(err)
	}
	if a == b {
		t.Fatal("two calls generated the same key")
	}
}
