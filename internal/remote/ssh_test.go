package remote

import (
	"cmp"
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/egoist/mygo/plugins/terminal"
	"github.com/legibet/kancode/internal/host"
)

// ssh starts the test program itself for its questions, as it does
// KanCode.
func TestMain(m *testing.M) {
	if status, ran := RunAskpass(); ran {
		os.Exit(status)
	}
	os.Exit(m.Run())
}

func TestParseTarget(t *testing.T) {
	for _, tc := range []struct {
		in   string
		want Target
		str  string
	}{
		{"box", Target{Host: "box"}, "box"},
		{" me@box ", Target{User: "me", Host: "box"}, "me@box"},
		{"me@box:2222", Target{User: "me", Host: "box", Port: 2222}, "me@box:2222"},
		{"ssh://me@box:2222", Target{User: "me", Host: "box", Port: 2222}, "me@box:2222"},
		{"me@::1", Target{User: "me", Host: "::1"}, "me@::1"},
		{"[::1]:2222", Target{Host: "::1", Port: 2222}, "[::1]:2222"},
		{"[fe80::1]", Target{Host: "fe80::1"}, "fe80::1"},
	} {
		got, err := ParseTarget(tc.in)
		if err != nil || got != tc.want || got.String() != tc.str {
			t.Errorf("ParseTarget(%q) = %+v (%q), %v, want %+v (%q)", tc.in, got, got.String(), err, tc.want, tc.str)
		}
	}
	for _, in := range []string{"", "me@", "-oProxyCommand=x", "-l@box", "box:0", "box:port", "box; rm -rf", "a b", "box/srv", "me@box/srv"} {
		if got, err := ParseTarget(in); err == nil {
			t.Errorf("ParseTarget(%q) = %+v, want an error", in, got)
		}
	}
	// A password is no part of a target, nor of why it is none.
	if got, err := ParseTarget("ssh://me:hunter2@box"); err == nil || strings.Contains(err.Error(), "hunter2") {
		t.Errorf("ParseTarget with a password = %+v, %v", got, err)
	}
}

// TestSSH connects to a real machine, which it leaves with KanCode's
// server installed: one for tests, named by $KANCODE_TEST_SSH, whose
// password, if it asks for one, is $KANCODE_TEST_SSH_PASSWORD. The
// servers come from $KANCODE_SERVER_DIR; $KANCODE_TEST_SSH_PROGRAM stands in
// for ssh, as a script that runs the command here does to try this
// computer as the machine. The user's known hosts are left
// alone: the host's key is taken on trust into a file of the test.
func TestSSH(t *testing.T) {
	where := os.Getenv("KANCODE_TEST_SSH")
	if where == "" {
		t.Skip("no $KANCODE_TEST_SSH")
	}
	target, err := ParseTarget(where)
	if err != nil {
		t.Fatal(err)
	}
	// An ssh before the system's on PATH, which reads the test's
	// configuration over the user's.
	dir := t.TempDir()
	config := filepath.Join(dir, "config")
	if err := os.WriteFile(config, []byte("UserKnownHostsFile "+filepath.Join(dir, "known_hosts")+"\nStrictHostKeyChecking ask\nIdentityAgent none\nIdentitiesOnly yes\nPubkeyAuthentication "+yesNo(os.Getenv("KANCODE_TEST_SSH_PASSWORD") == "")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "ssh"), []byte("#!/bin/sh\nexec "+cmp.Or(os.Getenv("KANCODE_TEST_SSH_PROGRAM"), "/usr/bin/ssh")+" -F "+config+" \"$@\"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))

	var mu sync.Mutex
	var asked []Question
	askpass, err := ServeAskpass(func(q Question) (string, bool) {
		mu.Lock()
		defer mu.Unlock()
		asked = append(asked, q)
		if q.Confirm {
			return "", true
		}
		return os.Getenv("KANCODE_TEST_SSH_PASSWORD"), true
	})
	if err != nil {
		t.Fatal(err)
	}
	defer askpass.Close()
	var steps []string
	dialer := &Dialer{
		Servers: Servers{Dir: os.Getenv("KANCODE_SERVER_DIR")},
		Askpass: askpass.Env,
		Progress: func(step string, _ float64) {
			if !slices.Contains(steps, step) {
				steps = append(steps, step)
			}
		},
	}
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()

	h := NewHost("test")
	start := time.Now()
	conn, err := dialer.Dial(ctx, target)
	if err != nil {
		t.Fatalf("Dial: %v (steps %q, asked %+v)", err, steps, asked)
	}
	if _, err := h.Attach(ctx, conn); err != nil {
		t.Fatalf("Attach: %v", err)
	}
	t.Logf("connected in %v: steps %q, asked %d questions", time.Since(start).Round(time.Millisecond), steps, len(asked))
	if os.Getenv("KANCODE_TEST_SSH_PASSWORD") != "" && !slices.ContainsFunc(asked, func(q Question) bool { return !q.Confirm && strings.Contains(q.Prompt, "assword") }) {
		t.Errorf("asked %+v, want the password asked for", asked)
	}

	info, err := h.Info(ctx)
	if err != nil {
		t.Fatal(err)
	}
	version, err := h.GitVersion(ctx)
	t.Logf("the host: %+v, git %q %v", info, version, err)

	root := h.Paths().Join(info.Home, ".kancode-test")
	file := h.Paths().Join(root, "sub", "a.txt")
	_ = h.Remove(ctx, root)
	if err := h.Create(ctx, h.Paths().Join(root, "sub"), true); err != nil {
		t.Fatal(err)
	}
	if _, err := h.WriteFile(ctx, host.Write{Path: file, Data: []byte("one\n")}); err != nil {
		t.Fatal(err)
	}
	wt := h.Worktree(root, nil)
	watch := func(want ...string) {
		t.Helper()
		ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
		defer cancel()
		err := wt.Watch(ctx, func(host.Change) {
			if slices.Equal(wt.Files().Paths, want) {
				cancel()
			}
		})
		if !slices.Equal(wt.Files().Paths, want) {
			t.Fatalf("the list is %v, want %v (the watch ended with %v)", wt.Files().Paths, want, err)
		}
	}
	watch("sub/a.txt")

	// A terminal: the user's shell on the machine, whichever it is.
	rt := h.OpenTerminal(root, terminal.CursorBlock)
	screen, err := terminal.New(terminal.Options{Conn: rt, ResizeByConn: true, NoExitMessage: true})
	if err != nil {
		t.Fatal(err)
	}
	defer screen.Close()
	rt.Show(screen.Resize)
	_ = rt.ResizePixels(80, 24, 8, 16)
	shows := func(text string) {
		t.Helper()
		for deadline := time.Now().Add(20 * time.Second); !strings.Contains(screen.Text(), text); time.Sleep(10 * time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatalf("the terminal shows no %q (%v):\n%s", text, rt.Err(), screen.Text())
			}
		}
	}
	start = time.Now()
	_, _ = rt.Write([]byte("cd sub && printf 'term-%d\\n' 42\n"))
	shows("term-42")
	t.Logf("a terminal's first output after %v", time.Since(start).Round(time.Millisecond))
	if dir, err := rt.Dir(ctx); err != nil || (dir != "" && dir != h.Paths().Join(root, "sub")) {
		t.Errorf("the shell is in %q, %v", dir, err)
	}

	// The connection lost and made again: the server is installed now,
	// and still runs.
	h.Detach()
	steps = nil
	start = time.Now()
	conn, err = dialer.Dial(ctx, target)
	if err != nil {
		t.Fatalf("Dial again: %v", err)
	}
	if _, err := h.Attach(ctx, conn); err != nil {
		t.Fatalf("Attach again: %v", err)
	}
	t.Logf("connected again in %v: steps %q", time.Since(start).Round(time.Millisecond), steps)
	if slices.ContainsFunc(steps, func(s string) bool { return strings.Contains(s, "Installing") }) {
		t.Errorf("steps %q: the server was installed twice", steps)
	}
	if _, err := h.WriteFile(ctx, host.Write{Path: h.Paths().Join(root, "b.txt"), Data: []byte("two\n")}); err != nil {
		t.Fatal(err)
	}
	watch("b.txt", "sub/a.txt")
	_, _ = rt.Write([]byte("printf 'again-%d\\n' 7\n"))
	shows("again-7")
	if n := strings.Count(screen.Text(), "term-42"); n != 1 {
		t.Errorf("the terminal shows what it had %d times after connecting again:\n%s", n, screen.Text())
	}
	if f, err := h.ReadFile(ctx, file, host.Hash{}); err != nil || string(f.Data) != "one\n" {
		t.Errorf("ReadFile: %q, %v", f.Data, err)
	}
	if err := h.Remove(ctx, root); err != nil {
		t.Error(err)
	}

	// Done with the machine: what ran in the terminal ends with it, as
	// another client's terminal there finds.
	_, _ = rt.Write([]byte("sleep 98765\n"))
	shows("sleep 98765")
	h.Bye(ctx)
	other := NewHost("test-after")
	conn, err = dialer.Dial(ctx, target)
	if err != nil {
		t.Fatalf("Dial after the goodbye: %v", err)
	}
	if _, err := other.Attach(ctx, conn); err != nil {
		t.Fatalf("Attach after the goodbye: %v", err)
	}
	defer other.Bye(ctx)
	rt = other.OpenTerminal(info.Home, terminal.CursorBlock)
	screen, err = terminal.New(terminal.Options{Conn: rt, ResizeByConn: true, NoExitMessage: true})
	if err != nil {
		t.Fatal(err)
	}
	defer screen.Close()
	rt.Show(screen.Resize)
	_ = rt.ResizePixels(80, 24, 8, 16)
	// By sh, whatever the user's shell: it waits a moment for the
	// command to have ended. The pattern does not match itself, in the
	// command line of the sh that looks.
	_, _ = rt.Write([]byte(`sh -c 'i=0; while pgrep -f "[s]leep 98765" >/dev/null && [ $i -lt 50 ]; do sleep 0.1; i=$((i+1)); done; pgrep -f "[s]leep 98765" >/dev/null && echo goes-on-$((1+1)) || echo ended-$((2+2))'` + "\n"))
	shows("ended-4")
}

func yesNo(b bool) string {
	if b {
		return "yes"
	}
	return "no"
}
