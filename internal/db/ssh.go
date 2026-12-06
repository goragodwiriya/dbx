package db

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/agent"
	"golang.org/x/crypto/ssh/knownhosts"
)

// sshDialer keeps one SSH connection open and dials the database through it.
type sshDialer struct {
	cfg     SSHConfig
	sec     Secrets
	timeout time.Duration

	mu     sync.Mutex
	client *ssh.Client
	seen   string
	stop   chan struct{}
}

func (s *sshDialer) Seen() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.seen
}

func expandHome(p string) string {
	if strings.HasPrefix(p, "~/") {
		if h, err := os.UserHomeDir(); err == nil {
			return filepath.Join(h, p[2:])
		}
	}
	return p
}

func (s *sshDialer) auth() ([]ssh.AuthMethod, error) {
	switch s.cfg.Auth {
	case "password":
		pw := s.sec.SSHPassword
		return []ssh.AuthMethod{
			ssh.Password(pw),
			ssh.KeyboardInteractive(func(_, _ string, qs []string, _ []bool) ([]string, error) {
				ans := make([]string, len(qs))
				for i := range ans {
					ans[i] = pw
				}
				return ans, nil
			}),
		}, nil
	case "agent":
		sock := os.Getenv("SSH_AUTH_SOCK")
		if sock == "" {
			return nil, errors.New("ไม่พบ ssh-agent (SSH_AUTH_SOCK ว่าง)")
		}
		c, err := net.Dial("unix", sock)
		if err != nil {
			return nil, fmt.Errorf("ติดต่อ ssh-agent ไม่ได้: %w", err)
		}
		return []ssh.AuthMethod{ssh.PublicKeysCallback(agent.NewClient(c).Signers)}, nil
	}
	paths := []string{s.cfg.KeyPath}
	if s.cfg.KeyPath == "" {
		paths = []string{"~/.ssh/id_ed25519", "~/.ssh/id_ecdsa", "~/.ssh/id_rsa"}
	}
	var signers []ssh.Signer
	var lastErr error
	for _, p := range paths {
		raw, err := os.ReadFile(expandHome(p))
		if err != nil {
			lastErr = err
			continue
		}
		var signer ssh.Signer
		if s.sec.SSHPassphrase != "" {
			signer, err = ssh.ParsePrivateKeyWithPassphrase(raw, []byte(s.sec.SSHPassphrase))
		} else {
			signer, err = ssh.ParsePrivateKey(raw)
		}
		var missing *ssh.PassphraseMissingError
		if errors.As(err, &missing) {
			return nil, fmt.Errorf("คีย์ %s มีรหัสผ่าน กรุณากรอก passphrase", p)
		}
		if err != nil {
			lastErr = fmt.Errorf("อ่านคีย์ %s ไม่ได้: %w", p, err)
			continue
		}
		signers = append(signers, signer)
	}
	if len(signers) == 0 {
		if lastErr == nil {
			lastErr = errors.New("ไม่พบไฟล์คีย์ SSH")
		}
		return nil, lastErr
	}
	return []ssh.AuthMethod{ssh.PublicKeys(signers...)}, nil
}

func (s *sshDialer) hostKey(hostname string, remote net.Addr, key ssh.PublicKey) error {
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	return s.verifyHostKey(filepath.Join(home, ".ssh", "known_hosts"), hostname, remote, key)
}

func (s *sshDialer) verifyHostKey(path, hostname string, remote net.Addr, key ssh.PublicKey) error {
	fp := ssh.FingerprintSHA256(key)
	cb, err := knownhosts.New(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("known_hosts: %w", err)
	}
	if err == nil {
		err = cb(hostname, remote, key)
		var unknown *knownhosts.KeyError
		if err != nil && !(errors.As(err, &unknown) && len(unknown.Want) == 0) {
			return fmt.Errorf("SSH host key ของ %s: %w", hostname, err)
		}
	}
	pinned := s.cfg.HostKey
	if pinned == "" {
		pinned = s.seen
	}
	if pinned != "" && pinned != fp {
		return fmt.Errorf("host key ของ %s เปลี่ยนจาก %s เป็น %s — ถ้าเปลี่ยนเครื่องจริง ให้ล้างค่า host key ในการเชื่อมต่อ", hostname, pinned, fp)
	}
	s.seen = fp
	return nil
}

func (s *sshDialer) connect() (*ssh.Client, error) {
	if s.client != nil {
		return s.client, nil
	}
	auth, err := s.auth()
	if err != nil {
		return nil, err
	}
	port := s.cfg.Port
	if port == 0 {
		port = 22
	}
	cc := &ssh.ClientConfig{User: s.cfg.User, Auth: auth, HostKeyCallback: s.hostKey, Timeout: s.timeout}
	c, err := ssh.Dial("tcp", net.JoinHostPort(s.cfg.Host, strconv.Itoa(port)), cc)
	if err != nil {
		return nil, fmt.Errorf("SSH: %w", err)
	}
	s.client = c
	s.stop = make(chan struct{})
	go s.keepAlive(c, s.stop)
	return c, nil
}

func (s *sshDialer) keepAlive(c *ssh.Client, stop chan struct{}) {
	t := time.NewTicker(30 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-stop:
			return
		case <-t.C:
			if _, _, err := c.SendRequest("keepalive@openssh.com", true, nil); err != nil {
				s.mu.Lock()
				if s.client == c {
					s.client = nil
				}
				s.mu.Unlock()
				c.Close()
				return
			}
		}
	}
}

// Dial opens a TCP stream to addr from the SSH server's side.
func (s *sshDialer) Dial(ctx context.Context, network, addr string) (net.Conn, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for attempt := 0; attempt < 2; attempt++ {
		c, err := s.connect()
		if err != nil {
			return nil, err
		}
		conn, err := c.Dial(network, addr)
		if err == nil {
			return conn, nil
		}
		s.closeLocked()
		if attempt == 1 {
			return nil, fmt.Errorf("SSH เปิดช่องไปยัง %s ไม่ได้: %w", addr, err)
		}
	}
	return nil, errors.New("unreachable")
}

func (s *sshDialer) closeLocked() {
	if s.client != nil {
		close(s.stop)
		s.client.Close()
		s.client = nil
	}
}

func (s *sshDialer) Close() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.closeLocked()
}
