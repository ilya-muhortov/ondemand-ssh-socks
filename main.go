package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

const (
	backend   = "127.0.0.1:1081"
	jumpAlias = "socks-proxy-jump.invalid"
)

var jumpHostname = regexp.MustCompile(`^[a-zA-Z0-9_][a-zA-Z0-9._-]*$`)

type session struct {
	cancel context.CancelFunc
	done   chan struct{}

	// Protected by tunnel.mu.
	clients  int
	idle     *time.Timer
	stopping bool
}

type tunnel struct {
	mu      sync.Mutex
	current *session
	ctx     context.Context
	args    []string
	idleFor time.Duration
}

func (t *tunnel) start() (*session, error) {
	ctx, cancel := context.WithCancel(t.ctx)
	cmd := exec.CommandContext(ctx, "ssh", t.args...)
	// Give OpenSSH time to terminate and reap its ProxyJump child.
	cmd.Cancel = func() error { return cmd.Process.Signal(syscall.SIGTERM) }
	cmd.WaitDelay = 2 * time.Second
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		cancel()
		return nil, err
	}

	s := &session{cancel: cancel, done: make(chan struct{})}
	t.current = s
	log.Print("starting SSH on demand")
	go func() {
		defer cancel()
		err := cmd.Wait()
		t.mu.Lock()
		defer t.mu.Unlock()
		if err != nil && !s.stopping && t.ctx.Err() == nil {
			log.Printf("SSH exited: %v", err)
		}
		if s.idle != nil {
			s.idle.Stop()
		}
		t.current = nil
		close(s.done)
	}()
	return s, nil
}

func (t *tunnel) acquire(ctx context.Context) (*session, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		s := t.current
		if s == nil {
			var err error
			s, err = t.start()
			if err != nil {
				return nil, err
			}
		}
		if !s.stopping {
			if s.idle != nil {
				s.idle.Stop()
				s.idle = nil
			}
			s.clients++
			return s, nil
		}

		// The previous process must release its listening port before a new start.
		t.mu.Unlock()
		select {
		case <-s.done:
		case <-ctx.Done():
		}
		t.mu.Lock()
	}
}

func (t *tunnel) release(s *session, connected bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	s.clients--
	if t.current != s || s.clients != 0 {
		return
	}
	if !connected {
		// All waiting clients are gone and the last one could not reach ssh.
		s.stopping = true
		s.cancel()
		return
	}
	var timer *time.Timer
	timer = time.AfterFunc(t.idleFor, func() {
		t.mu.Lock()
		defer t.mu.Unlock()
		if t.current == s && s.clients == 0 && s.idle == timer {
			log.Printf("closing idle SSH after %s", t.idleFor)
			s.stopping = true
			s.cancel()
		}
	})
	s.idle = timer
}

func dialSSH(ctx context.Context, s *session) (net.Conn, error) {
	retry := time.NewTicker(50 * time.Millisecond)
	defer retry.Stop()
	for {
		conn, err := (&net.Dialer{}).DialContext(ctx, "tcp4", backend)
		if err == nil {
			select {
			case <-s.done:
				conn.Close()
				return nil, errors.New("SSH exited during startup")
			default:
				return conn, nil
			}
		}
		select {
		case <-s.done:
			return nil, errors.New("SSH exited during startup")
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-retry.C:
		}
	}
}

func (t *tunnel) serve(client net.Conn) {
	defer client.Close()
	ctx, cancel := context.WithTimeout(t.ctx, 10*time.Second)
	defer cancel()
	s, err := t.acquire(ctx)
	if err != nil {
		log.Printf("start tunnel: %v", err)
		return
	}
	upstream, err := dialSSH(ctx, s)
	cancel()
	defer t.release(s, err == nil)
	if err != nil {
		log.Printf("connect to tunnel: %v", err)
		return
	}
	defer upstream.Close()

	// Preserve TCP half-closes so a client can finish writing and still read a reply.
	copied := make(chan error, 2)
	forward := func(dst, src net.Conn) {
		_, err := io.Copy(dst, src)
		if err == nil {
			err = dst.(*net.TCPConn).CloseWrite()
		}
		copied <- err
	}
	go forward(upstream, client)
	go forward(client, upstream)
	for range 2 {
		select {
		case err := <-copied:
			if err != nil {
				return
			}
		case <-s.done:
			return
		case <-t.ctx.Done():
			return
		}
	}
}

func envOr(name, fallback string) string {
	if value := os.Getenv(name); value != "" {
		return value
	}
	return fallback
}

// copyKey copies the private key to a 0600 temp file so OpenSSH accepts
// it regardless of the source permissions. Mounts often expose the key as
// world-readable (RouterOS disk 0644, Docker secrets 0444), which OpenSSH
// rejects with "Permissions ... are too open".
func copyKey(src, dst string) error {
	data, err := os.ReadFile(src)
	if err != nil {
		return fmt.Errorf("read SSH key %q: %w", src, err)
	}
	return os.WriteFile(dst, data, 0600)
}

func sshOptions() ([]string, error) {
	hosts := "/var/lib/socks-proxy/known_hosts"
	policy := "accept-new"
	// Respect read-only pins from earlier Compose and RouterOS installations.
	for _, pinned := range []string{"/var/lib/socks-proxy/pinned_hosts", "/run/secrets/known_hosts"} {
		if _, err := os.Stat(pinned); err == nil {
			hosts, policy = pinned, "yes"
			break
		} else if !errors.Is(err, os.ErrNotExist) {
			return nil, err
		}
	}
	if policy == "accept-new" {
		// OpenSSH can continue after a failed write. Require writable trust storage.
		f, err := os.OpenFile(hosts, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
		if err != nil {
			return nil, fmt.Errorf("open SSH host key store: %w", err)
		}
		if err := f.Close(); err != nil {
			return nil, err
		}
	}
	return []string{
		"IdentitiesOnly=yes", "BatchMode=yes",
		"ExitOnForwardFailure=yes", "ConnectTimeout=10",
		"ServerAliveInterval=15", "ServerAliveCountMax=3",
		"UserKnownHostsFile=" + hosts, "StrictHostKeyChecking=" + policy,
	}, nil
}

// OpenSSH passes -F to the jump client, but not -i or -o. Scope its key and
// options to an alias so the two servers can even share a hostname.
func writeJumpConfig(dir, host, user, keyPath string, options []string) (string, error) {
	if net.ParseIP(host) == nil && !jumpHostname.MatchString(host) {
		return "", errors.New("SSH_JUMP_HOST must be a hostname or IP address")
	}
	port, err := strconv.ParseUint(envOr("SSH_JUMP_PORT", "22"), 10, 16)
	if err != nil || port == 0 {
		return "", errors.New("SSH_JUMP_PORT must be between 1 and 65535")
	}
	if src := os.Getenv("SSH_JUMP_KEY_PATH"); src != "" {
		keyPath = filepath.Join(dir, "jump_key")
		if err := copyKey(src, keyPath); err != nil {
			return "", err
		}
	}
	config := fmt.Sprintf(`Host %s
    HostName %s
    User %q
    Port %d
    IdentityFile %q
    %s
`, jumpAlias, host, envOr("SSH_JUMP_USER", user), port, keyPath, strings.Join(options, "\n    "))
	path := filepath.Join(dir, "ssh_config")
	return path, os.WriteFile(path, []byte(config), 0600)
}

func sshArgs(destination []string, dir string, options []string) ([]string, error) {
	user := envOr("SSH_USER", "proxy-user")
	if len(destination) == 0 {
		host := os.Getenv("SSH_HOST")
		if host == "" {
			return nil, errors.New("set SSH_HOST or pass an SSH destination")
		}
		destination = []string{"-p", envOr("SSH_PORT", "22"), "-l", user, "--", host}
	}
	keyPath := filepath.Join(dir, "ssh_key")
	if err := copyKey(envOr("SSH_KEY_PATH", "/run/secrets/ssh_key"), keyPath); err != nil {
		return nil, err
	}
	args := []string{"-NT", "-D", backend, "-i", keyPath}
	for _, option := range options {
		args = append(args, "-o", option)
	}
	if jump := os.Getenv("SSH_JUMP_HOST"); jump != "" {
		config, err := writeJumpConfig(dir, jump, user, keyPath, options)
		if err != nil {
			return nil, err
		}
		args = append(args, "-F", config, "-J", jumpAlias)
	}
	return append(args, destination...), nil
}

func run() error {
	dir, err := os.MkdirTemp("/tmp", "socks-proxy-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	options, err := sshOptions()
	if err != nil {
		return err
	}
	args, err := sshArgs(os.Args[1:], dir, options)
	if err != nil {
		return err
	}
	idleFor := 10 * time.Minute
	if value, ok := os.LookupEnv("IDLE_TIMEOUT"); ok {
		var err error
		idleFor, err = time.ParseDuration(value)
		if err != nil || idleFor <= 0 {
			return fmt.Errorf("IDLE_TIMEOUT must be a positive duration, got %q", value)
		}
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	listener, err := net.Listen("tcp4", ":1080")
	if err != nil {
		return err
	}
	defer listener.Close()
	context.AfterFunc(ctx, func() { listener.Close() })
	t := &tunnel{ctx: ctx, args: args, idleFor: idleFor}
	var clients sync.WaitGroup
	log.Printf("listening on :1080; SSH idle timeout %s", idleFor)
	for {
		client, err := listener.Accept()
		if err != nil {
			if ctx.Err() == nil {
				return err
			}
			break
		}
		clients.Go(func() { t.serve(client) })
	}
	clients.Wait()
	t.mu.Lock()
	s := t.current
	t.mu.Unlock()
	if s != nil {
		<-s.done
	}
	return nil
}

func main() {
	if err := run(); err != nil {
		log.Fatal(err)
	}
}
