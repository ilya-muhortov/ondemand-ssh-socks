package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func setupSSH(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	src := filepath.Join(dir, "client.key")
	if err := os.WriteFile(src, []byte("target"), 0644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("SSH_KEY_PATH", src)
	t.Setenv("SSH_HOST", "target.internal")
	t.Setenv("SSH_USER", "alice")
	t.Setenv("SSH_PORT", "2222")
	for _, name := range []string{"SSH_JUMP_HOST", "SSH_JUMP_USER", "SSH_JUMP_PORT", "SSH_JUMP_KEY_PATH"} {
		t.Setenv(name, "")
	}
	return dir
}

func TestDirectSSH(t *testing.T) {
	dir := setupSSH(t)
	t.Setenv("SSH_JUMP_KEY_PATH", filepath.Join(dir, "missing"))
	for _, dest := range [][]string{nil, {"-p", "2223", "bob@other.internal"}} {
		args, err := sshArgs(dest, dir, nil)
		if err != nil {
			t.Fatal(err)
		}
		if dest == nil {
			dest = []string{"-p", "2222", "-l", "alice", "--", "target.internal"}
		}
		want := append([]string{"-NT", "-D", backend, "-i", filepath.Join(dir, "ssh_key")}, dest...)
		if !slices.Equal(args, want) {
			t.Errorf("got %q, want %q", args, want)
		}
	}
}

func TestJumpSSH(t *testing.T) {
	for _, separate := range []bool{false, true} {
		dir := setupSSH(t)
		t.Setenv("SSH_JUMP_HOST", "bastion.example.com")
		user, port, key := "alice", "22", "ssh_key"
		if separate {
			user, port, key = "bob", "2200", "jump_key"
			src := filepath.Join(dir, "jump.key")
			if err := os.WriteFile(src, []byte("jump"), 0644); err != nil {
				t.Fatal(err)
			}
			t.Setenv("SSH_JUMP_KEY_PATH", src)
			t.Setenv("SSH_JUMP_USER", user)
			t.Setenv("SSH_JUMP_PORT", port)
		}
		options := []string{"BatchMode=yes", "UserKnownHostsFile=/test/pins", "StrictHostKeyChecking=yes"}
		args, err := sshArgs(nil, dir, options)
		if err != nil {
			t.Fatal(err)
		}
		i := slices.Index(args, "-F")
		if i < 0 || !slices.Equal(args[i+2:], []string{"-J", jumpAlias, "-p", "2222", "-l", "alice", "--", "target.internal"}) {
			t.Fatalf("unexpected SSH arguments %q", args)
		}
		// Ask OpenSSH to evaluate the jump configuration without connecting.
		out, err := exec.Command("ssh", "-G", "-T", "-F", args[i+1], jumpAlias).CombinedOutput()
		if err != nil {
			t.Fatalf("ssh -G: %v\n%s", err, out)
		}
		lines := strings.Split(string(out), "\n")
		for _, want := range []string{
			"hostname bastion.example.com", "user " + user, "port " + port,
			"identityfile " + filepath.Join(dir, key), "batchmode yes",
			"userknownhostsfile /test/pins", "stricthostkeychecking true",
		} {
			if !slices.Contains(lines, want) {
				t.Errorf("missing jump option %q", want)
			}
		}
	}
}

func TestInvalidJump(t *testing.T) {
	dir := setupSSH(t)
	t.Setenv("SSH_JUMP_HOST", "bastion\nHost *")
	if _, err := sshArgs(nil, dir, nil); err == nil {
		t.Error("accepted a multiline jump host")
	}
	t.Setenv("SSH_JUMP_HOST", "bastion")
	for _, port := range []string{"0", "65536", "abc"} {
		t.Setenv("SSH_JUMP_PORT", port)
		if _, err := sshArgs(nil, dir, nil); err == nil {
			t.Errorf("accepted port %q", port)
		}
	}
}
