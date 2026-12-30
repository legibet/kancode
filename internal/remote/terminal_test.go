//go:build unix

package remote

import (
	"context"
	"fmt"
	"net"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/plugins/terminal"
	"github.com/legibet/kancode/internal/local"
)

// shown is a terminal of a server's as a window would show it: the
// client's terminal, reading its frames.
type shown struct {
	*Terminal
	screen *terminal.Terminal
}

// attachTo connects h to srv over a new in-memory connection, in place
// of the one it had, and returns what ends it.
func attachTo(t *testing.T, srv *Server, h *Host) (cut func()) {
	t.Helper()
	a, b := net.Pipe()
	ctx, cancel := context.WithCancel(context.Background())
	served := make(chan struct{})
	go func() {
		defer close(served)
		_ = srv.Serve(ctx, b)
	}()
	if _, err := h.Attach(t.Context(), a); err != nil {
		t.Fatal(err)
	}
	cut = func() {
		a.Close()
		cancel()
		<-served
	}
	t.Cleanup(cut)
	return cut
}

// terminals returns a server of this machine whose terminals run sh in
// an empty home directory, and a host for a client of it.
func terminals(t *testing.T) (*Server, *Host) {
	t.Helper()
	// The library is found by the home directory, in the user's cache.
	if err := terminal.Load(); err != nil {
		t.Skip(err)
	}
	t.Setenv("SHELL", "/bin/sh")
	t.Setenv("HOME", t.TempDir())
	t.Setenv("ENV", "")
	t.Setenv("PS1", "$ ")
	srv := NewServer(local.New())
	t.Cleanup(srv.Close)
	return srv, NewHost("test", "run")
}

func show(t *testing.T, h *Host, dir string) *shown {
	t.Helper()
	rt := h.OpenTerminal(dir)
	screen, err := terminal.New(terminal.Options{Conn: rt, ResizeByConn: true, NoExitMessage: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { screen.Close() })
	rt.Show(screen.Resize)
	if err := rt.ResizePixels(60, 12, 8, 16); err != nil {
		t.Fatal(err)
	}
	return &shown{rt, screen}
}

// await waits for the screen to show text, in its scrollback or on it.
func (s *shown) await(t *testing.T, text string) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !strings.Contains(s.screen.Text(), text) {
		if time.Now().After(deadline) {
			t.Fatalf("no %q on the screen:\n%s", text, s.screen.Text())
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func (s *shown) typeLine(line string) { _, _ = s.Write([]byte(line + "\n")) }

func TestTerminalShowsItsProgramAndEndsWithIt(t *testing.T) {
	srv, h := terminals(t)
	attachTo(t, srv, h)
	dir := t.TempDir()
	s := show(t, h, dir)

	// What is typed reaches the shell, which runs where it was started,
	// at the size of the view.
	s.typeLine(`echo "at $(stty size) in $(basename "$(pwd)")"`)
	s.await(t, "at 12 60 in "+filepath.Base(dir))
	if cols, rows := s.screen.Size(); cols != 60 || rows != 12 {
		t.Errorf("the screen is %dx%d, want the server's 60x12", cols, rows)
	}

	s.typeLine("exit")
	select {
	case <-s.screen.Done():
	case <-time.After(10 * time.Second):
		t.Fatal("the terminal did not end with its shell")
	}
	if err := s.Err(); err != nil {
		t.Errorf("ended with %v", err)
	}
}

func TestTerminalGoesOnAcrossConnections(t *testing.T) {
	srv, h := terminals(t)
	cut := attachTo(t, srv, h)
	s := show(t, h, t.TempDir())
	s.typeLine("echo one-$((1+1))")
	s.await(t, "one-2")

	// The program goes on writing while the connection is gone, which
	// the screen shows once there is another, after what it had.
	s.typeLine("sleep 0.5; echo two-$((2+2))")
	s.await(t, "sleep 0.5") // typed, as the shell echoes
	cut()
	time.Sleep(time.Second)
	if text := s.screen.Text(); strings.Contains(text, "two-4") {
		t.Fatalf("shown without a connection:\n%s", text)
	}
	s.typeLine("echo typed-while-away") // dropped: nothing is typed late
	attachTo(t, srv, h)
	s.await(t, "two-4")
	s.typeLine("echo three-$((3+3))")
	s.await(t, "three-6")
	text := s.screen.Text()
	if strings.Count(text, "one-2") != 1 || strings.Count(text, "two-4") != 1 {
		t.Errorf("rows lost or shown twice:\n%s", text)
	}
	if strings.Contains(text, "typed-while-away") {
		t.Errorf("what was typed without a connection was sent later:\n%s", text)
	}
}

func TestTerminalKeepsItsScrollback(t *testing.T) {
	srv, h := terminals(t)
	attachTo(t, srv, h)
	s := show(t, h, t.TempDir())
	// More rows than pass between two frames on a screen of 12.
	s.typeLine("i=0; while [ $i -lt 3000 ]; do echo row-$i-; i=$((i+1)); done; echo end-$((7*7))")
	s.await(t, "end-49")
	text := s.screen.Text()
	for _, i := range []int{0, 1, 1499, 2998, 2999} {
		if row := fmt.Sprintf("row-%d-", i); strings.Count(text, row) != 1 {
			t.Errorf("%q is there %d times, want once", row, strings.Count(text, row))
		}
	}
}

func TestClosingATerminalEndsItsProgram(t *testing.T) {
	srv, h := terminals(t)
	attachTo(t, srv, h)
	s := show(t, h, t.TempDir())
	s.typeLine("echo up-$((4+4)); sleep 1000")
	s.await(t, "up-8")
	srv.mu.Lock()
	c := srv.clients["test"]
	srv.mu.Unlock()
	if !c.busy() {
		t.Error("a client whose terminal runs a program is not busy")
	}
	c.mu.Lock()
	session := c.terminals[s.id]
	c.mu.Unlock()

	s.screen.Close()
	select {
	case <-session.reaped:
	case <-time.After(10 * time.Second):
		t.Fatal("the program outlived its terminal")
	}
	if c.busy() {
		t.Error("the client is still busy")
	}
}

// A client that closed a terminal while it had no connection has the
// server end it as it connects again.
func TestTerminalsClosedWhileAwayEndOnReconnect(t *testing.T) {
	srv, h := terminals(t)
	cut := attachTo(t, srv, h)
	gone, kept := show(t, h, t.TempDir()), show(t, h, t.TempDir())
	gone.typeLine("echo a-$((1+2))")
	kept.typeLine("echo b-$((1+3))")
	gone.await(t, "a-3")
	kept.await(t, "b-4")
	srv.mu.Lock()
	c := srv.clients["test"]
	srv.mu.Unlock()
	c.mu.Lock()
	session := c.terminals[gone.id]
	c.mu.Unlock()

	cut()
	gone.screen.Close()
	attachTo(t, srv, h)
	select {
	case <-session.reaped:
	case <-time.After(10 * time.Second):
		t.Fatal("the terminal closed while away still runs")
	}
	kept.typeLine("echo c-$((1+4))")
	kept.await(t, "c-5")
}
