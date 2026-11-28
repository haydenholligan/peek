package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// An outer tmux stands in for a terminal window. Only fixture processes run
// inside it; closing it must also stop peek's private server and agent.
func TestDisconnectStopsPrivateSession(t *testing.T) {
	if testing.Short() {
		t.Skip("terminal test")
	}
	for _, need := range []string{"tmux", "lsof"} {
		if _, err := exec.LookPath(need); err != nil {
			t.Skip(need + " not installed")
		}
	}
	bin := t.TempDir()
	peek := filepath.Join(bin, "peek")
	if out, err := exec.Command("go", "build", "-o", peek, ".").CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}
	quote := func(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }
	for _, mode := range []string{"terminal-close", "terminate", "killed-launcher"} {
		t.Run(mode, func(t *testing.T) {
			// Keep nested Unix socket paths below macOS's 104-byte limit.
			dir, err := os.MkdirTemp("/tmp", "peek-test-")
			if err != nil {
				t.Fatal(err)
			}
			defer os.RemoveAll(dir)
			state := filepath.Join(dir, "agent")
			fixture := "#!/bin/sh\nprintf '%s\\n%s\\n' \"$$\" \"$TMUX\" > " + quote(state) + "\nexec sleep 120\n"
			if err := os.WriteFile(filepath.Join(dir, "codex"), []byte(fixture), 0o755); err != nil {
				t.Fatal(err)
			}
			outer := filepath.Join(dir, "outer.sock")
			run := func(socket string, args ...string) (string, error) {
				out, err := exec.Command("tmux", append([]string{"-S", socket, "-f", "/dev/null"}, args...)...).CombinedOutput()
				return strings.TrimSpace(string(out)), err
			}
			defer func() {
				run(outer, "kill-server")
				// Also clean a failed test's leaked server.
				sockets, _ := filepath.Glob(filepath.Join(dir, "peek-*", "tmux.sock"))
				for _, socket := range sockets {
					run(socket, "kill-server")
				}
			}()
			command := "exec env -u TMUX -u ZELLIJ SHELL=/bin/sh PATH=" + quote(dir+":"+os.Getenv("PATH")) +
				" TMPDIR=" + quote(dir) + " " + quote(peek) + " codex --fixture"
			if out, err := run(outer, "new-session", "-d", "-x", "80", "-y", "24", command); err != nil {
				t.Fatalf("outer terminal: %v: %s", err, out)
			}
			until := func(what string, ok func() bool) {
				t.Helper()
				for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(25 * time.Millisecond) {
					if ok() {
						return
					}
				}
				t.Fatal("timed out waiting for " + what)
			}
			var socket string
			var agentPID int
			until("attached fixture agent", func() bool {
				data, _ := os.ReadFile(state)
				fields := strings.Fields(string(data))
				if len(fields) != 2 {
					return false
				}
				agentPID, _ = strconv.Atoi(fields[0])
				socket = strings.Split(fields[1], ",")[0]
				clients, err := run(socket, "display-message", "-p", "#{session_attached}")
				return err == nil && clients == "1"
			})
			if mode != "terminal-close" {
				pidText, err := run(outer, "display-message", "-p", "#{pane_pid}")
				if err != nil {
					t.Fatal(err)
				}
				pid, err := strconv.Atoi(pidText)
				if err != nil {
					t.Fatal(err)
				}
				sig := syscall.SIGTERM
				if mode == "killed-launcher" {
					sig = syscall.SIGKILL
				}
				if err := syscall.Kill(pid, sig); err != nil {
					t.Fatal(err)
				}
			} else if out, err := run(outer, "kill-server"); err != nil {
				t.Fatalf("close terminal: %v: %s", err, out)
			}
			until("private server to exit", func() bool {
				_, err := run(socket, "list-sessions")
				return err != nil
			})
			until("agent to exit", func() bool { return syscall.Kill(agentPID, 0) == syscall.ESRCH })
			if mode != "killed-launcher" {
				until("temporary directory cleanup", func() bool {
					_, err := os.Stat(filepath.Dir(socket))
					return os.IsNotExist(err)
				})
			}
		})
	}
}
