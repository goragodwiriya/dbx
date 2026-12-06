package db

import (
	"crypto/ed25519"
	"crypto/rand"
	"net"
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/knownhosts"
)

func TestRevokedHostKeyOverridesSavedPin(t *testing.T) {
	pub, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	key, err := ssh.NewPublicKey(pub)
	if err != nil {
		t.Fatal(err)
	}
	s := sshDialer{cfg: SSHConfig{HostKey: ssh.FingerprintSHA256(key)}}
	addr := &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 22}
	path := filepath.Join(t.TempDir(), "known_hosts")
	line := knownhosts.Line([]string{"db.example"}, key) + "\n"
	if err := os.WriteFile(path, []byte(line), 0600); err != nil {
		t.Fatal(err)
	}
	if err := s.verifyHostKey(path, "db.example:22", addr, key); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("@revoked "+line), 0600); err != nil {
		t.Fatal(err)
	}
	if err := s.verifyHostKey(path, "db.example:22", addr, key); err == nil {
		t.Fatal("accepted a revoked key with a matching saved fingerprint")
	}
}
