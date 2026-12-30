//go:build unix

package remote

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/egoist/mygo/plugins/terminal"
	"github.com/legibet/kancode/internal/local"
	"github.com/legibet/kancode/internal/rpc"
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
	return srv, NewHost("test")
}

func show(t *testing.T, h *Host, dir string) *shown {
	t.Helper()
	rt := h.OpenTerminal(dir, terminal.CursorBar)
	screen, err := terminal.New(terminal.Options{Conn: rt, ResizeByConn: true, NoExitMessage: true, Cursor: terminal.CursorBar})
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

// job types line to the terminal's shell, where JOB is a command that
// tells its process and then sleeps, and returns the process.
func (s *shown) job(t *testing.T, line string) int {
	t.Helper()
	s.typeLine(strings.ReplaceAll(line, "JOB", `sh -c "echo pid-\$\$-; exec sleep 1000"`))
	var m []string
	deadline := time.Now().Add(10 * time.Second)
	for m == nil {
		if time.Now().After(deadline) {
			t.Fatalf("the job did not start:\n%s", s.screen.Text())
		}
		time.Sleep(5 * time.Millisecond)
		m = regexp.MustCompile(`pid-(\d+)-`).FindStringSubmatch(s.screen.Text())
	}
	pid, _ := strconv.Atoi(m[1])
	return pid
}

// gone waits for the process to have ended.
func gone(t *testing.T, pid int) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for syscall.Kill(pid, 0) == nil {
		if time.Now().After(deadline) {
			t.Fatalf("process %d goes on", pid)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// session returns the server's terminal that s shows, of the client
// named test.
func (s *shown) session(srv *Server) (*client, *termSession) {
	srv.mu.Lock()
	c := srv.clients["test"]
	srv.mu.Unlock()
	c.mu.Lock()
	defer c.mu.Unlock()
	return c, c.terminals[s.id]
}

// Closing a terminal hangs it up: its shell and the command that runs in
// it end at once, without being killed.
func TestClosingATerminalEndsItsProgram(t *testing.T) {
	srv, h := terminals(t)
	attachTo(t, srv, h)
	s := show(t, h, t.TempDir())
	s.await(t, "$")
	c, session := s.session(srv)
	if c.busy() {
		t.Error("a client whose terminal's shell waits for a command is busy")
	}
	pid := s.job(t, "JOB")
	if !c.busy() {
		t.Error("a client whose terminal runs a command is not busy")
	}

	start := time.Now()
	s.screen.Close()
	select {
	case <-session.reaped:
	case <-time.After(10 * time.Second):
		t.Fatal("the shell outlived its terminal")
	}
	gone(t, pid)
	if took := time.Since(start); took >= termKill {
		t.Errorf("ended after %v: killed, not hung up", took)
	}
	if c.busy() {
		t.Error("the client is still busy")
	}
}

// A server closes once the programs of its terminals have ended, those
// that ignore the hangup killed: the rest of a pipeline too, whose first
// command, which its process group is numbered by, has ended, and what a
// shell without job control ran in its own group and left behind.
func TestServerCloseEndsProgramsThatIgnoreTheHangup(t *testing.T) {
	for _, line := range []string{
		"trap '' HUP; JOB",
		"trap '' HUP; true | JOB",
		`set +m; sh -c 'trap "" HUP; exec JOB'`,
	} {
		t.Run(line, func(t *testing.T) {
			srv, h := terminals(t)
			attachTo(t, srv, h)
			s := show(t, h, t.TempDir())
			pid := s.job(t, line)
			_, session := s.session(srv)

			srv.Close()
			select {
			case <-session.reaped:
			default:
				t.Error("the server closed before the shell ended")
			}
			gone(t, pid)
		})
	}
}

// A call of a connection the client replaced, arriving late, neither
// starts a terminal nor takes one from the connection made since.
func TestTerminalIsNotTakenByAConnectionReplaced(t *testing.T) {
	srv, h := terminals(t)
	attachTo(t, srv, h)
	s := show(t, h, t.TempDir())
	s.typeLine("echo a-$((1+2))")
	s.await(t, "a-3")
	c, _ := s.session(srv)
	late := terminalService{c, c.conn.Load() - 1}
	emit := func(TermOutput) { t.Error("sent to the connection replaced") }

	if err := late.Attach(t.Context(), TermAttach{ID: s.id}, nil, emit); !errors.Is(err, context.Canceled) {
		t.Errorf("attaching late: %v", err)
	}
	if err := late.Attach(t.Context(), TermAttach{ID: s.id + 1, Start: true, Dir: t.TempDir()}, nil, emit); !errors.Is(err, context.Canceled) {
		t.Errorf("starting late: %v", err)
	}
	c.mu.Lock()
	n := len(c.terminals)
	c.mu.Unlock()
	if n != 1 {
		t.Errorf("the client has %d terminals, want the one", n)
	}
	s.typeLine("echo b-$((2+2))")
	s.await(t, "b-4")
}

// What is typed into a terminal opened while there is no connection
// waits for its shell, which starts with the next one.
func TestTerminalOpenedWithoutAConnectionTakesWhatIsTyped(t *testing.T) {
	srv, h := terminals(t)
	cut := attachTo(t, srv, h)
	cut()
	s := show(t, h, t.TempDir())
	s.typeLine("echo late-$((5+5))")
	time.Sleep(300 * time.Millisecond) // past its wait for a size, to where it would attach
	attachTo(t, srv, h)
	s.await(t, "late-10")
}

// What is typed to a terminal whose shell has not started waits through
// an attempt to attach that fails, though the attempt had taken it to
// send.
func TestTerminalKeepsWhatIsTypedThroughAFailedAttach(t *testing.T) {
	rt := NewHost("test").OpenTerminal("/", terminal.CursorBar)
	defer rt.Close()
	_, _ = rt.Write([]byte("echo kept\n"))
	a, b := net.Pipe()
	defer b.Close()
	go func() { _, _ = io.Copy(io.Discard, b) }()
	conn, err := rpc.NewClient(a)
	if err != nil {
		t.Fatal(err)
	}
	conn.Close()
	for range 200 {
		if _, err := rt.attach(t.Context(), conn); err == nil {
			t.Fatal("attached over a closed connection")
		}
	}
	rt.mu.Lock()
	defer rt.mu.Unlock()
	if string(rt.pending.Data) != "echo kept\n" {
		t.Errorf("%q waits to be sent", rt.pending.Data)
	}
}

// A host made anew, as the window of a machine closed without a
// connection opens again, starts with nothing of the one before, whose
// terminals end.
func TestAnotherHostOfTheClientStartsWithNothing(t *testing.T) {
	srv, h := terminals(t)
	cut := attachTo(t, srv, h)
	s := show(t, h, t.TempDir())
	s.typeLine("echo a-$((1+2))")
	s.await(t, "a-3")
	_, before := s.session(srv)
	cut() // without a word

	next := NewHost("test")
	attachTo(t, srv, next)
	select {
	case <-before.reaped:
	case <-time.After(10 * time.Second):
		t.Fatal("the terminal of the host before goes on")
	}
	s2 := show(t, next, t.TempDir())
	s2.typeLine("echo b-$((2+2))")
	s2.await(t, "b-4")
	if text := s2.screen.Text(); strings.Contains(text, "a-3") {
		t.Errorf("the host's first terminal shows that of the host before:\n%s", text)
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
