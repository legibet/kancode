package remote

import (
	"bytes"
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/legibet/kancode/internal/host"
	"github.com/legibet/kancode/internal/local"
)

// link is a connection with a network's faults: it takes delay to carry
// what is written at one end to the other, drops what the server answers
// while mute, and ends when cut.
type link struct {
	client, server net.Conn
	inner          [2]net.Conn
	mute           atomic.Bool
	done           chan struct{} // closed as it is cut
}

func newLink(delay time.Duration) *link {
	c, ci := net.Pipe()
	s, si := net.Pipe()
	l := &link{client: c, server: s, inner: [2]net.Conn{ci, si}, done: make(chan struct{})}
	go l.carry(ci, si, delay, false)
	go l.carry(si, ci, delay, true)
	return l
}

// carry takes what is read from one end to the other, delay later, and
// the end's closing after it.
func (l *link) carry(from, to net.Conn, delay time.Duration, answers bool) {
	type chunk struct {
		at   time.Time
		data []byte // nil for the end
	}
	sent := make(chan chunk, 1<<16)
	go func() {
		for {
			select {
			case c := <-sent:
				select {
				case <-time.After(time.Until(c.at)):
				case <-l.done:
					return
				}
				if c.data == nil {
					to.Close()
					return
				}
				if !answers || !l.mute.Load() {
					_, _ = to.Write(c.data)
				}
			case <-l.done:
				return
			}
		}
	}()
	buf := make([]byte, 32<<10)
	for {
		n, err := from.Read(buf)
		if n > 0 {
			select {
			case sent <- chunk{time.Now().Add(delay), bytes.Clone(buf[:n])}:
			case <-l.done:
				return
			}
		}
		if err != nil {
			select {
			case sent <- chunk{at: time.Now().Add(delay)}:
			case <-l.done:
			}
			return
		}
	}
}

func (l *link) cut() {
	select {
	case <-l.done:
		return
	default:
	}
	close(l.done)
	for _, c := range []net.Conn{l.client, l.server, l.inner[0], l.inner[1]} {
		c.Close()
	}
}

// attach connects h to srv over a new link.
func attach(t *testing.T, ctx context.Context, srv *Server, h *Host, delay time.Duration) (*link, <-chan struct{}) {
	t.Helper()
	l := newLink(delay)
	go func() { _ = srv.Serve(ctx, l.server) }()
	lost, err := h.Attach(ctx, l.client)
	if err != nil {
		t.Fatal(err)
	}
	return l, lost
}

// stubHost is a machine of files that hold their own path, for what the
// connection does around a call whatever the call does.
type stubHost struct {
	host.Host
	wrote   atomic.Int32
	reading chan struct{} // if set, receives as ReadFile starts, which then waits for it to close
	stat    chan struct{} // closed once Stat runs
	statEnd chan error    // what ended Stat
	closed  atomic.Int32  // worktrees closed
}

func (s *stubHost) ReadFile(_ context.Context, path string, _ host.Hash) (host.File, error) {
	if s.reading != nil {
		s.reading <- struct{}{}
		<-s.reading
	}
	return host.File{Path: path, Exists: true, Data: []byte(path)}, nil
}

func (s *stubHost) WriteFile(context.Context, host.Write) (host.Written, error) {
	s.wrote.Add(1)
	return host.Written{}, nil
}

// Stat waits for its caller to give up.
func (s *stubHost) Stat(ctx context.Context, _ string) (host.FileInfo, error) {
	close(s.stat)
	<-ctx.Done()
	s.statEnd <- ctx.Err()
	return host.FileInfo{}, ctx.Err()
}

func (s *stubHost) Worktree(string, *host.Repo) host.Worktree { return &stubWorktree{s: s} }

type stubWorktree struct {
	host.Worktree
	s *stubHost
}

func (w *stubWorktree) Watch(ctx context.Context, emit func(host.Change)) error {
	emit(host.Change{Started: true})
	<-ctx.Done()
	return ctx.Err()
}

func (w *stubWorktree) Close() error {
	w.s.closed.Add(1)
	return nil
}

const delay = 100 * time.Millisecond // one way: a round trip takes 200 ms

// bubble runs f with a clock of its own, which moves only when f and
// what it started wait: time passes exactly as the link delays it.
//
// yamux keeps the timers it is done with in a pool of the process, and a
// timer made under one clock fails under another. The pool is emptied
// between the two, as two collections do.
func bubble(t *testing.T, f func(t *testing.T)) {
	t.Helper()
	runtime.GC()
	runtime.GC()
	t.Cleanup(func() {
		runtime.GC()
		runtime.GC()
	})
	synctest.Test(t, f)
}

// Connecting takes one round trip, and so does a call, or many made
// together: nothing in the protocol waits for an answer the caller
// didn't ask for.
func TestOneRoundTripPerCall(t *testing.T) {
	bubble(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		srv, h := NewServer(&stubHost{}), NewHost("test")
		start := time.Now()
		l, _ := attach(t, ctx, srv, h, delay)
		defer l.cut()
		if took := time.Since(start); took != 2*delay {
			t.Errorf("connecting took %v, want one round trip", took)
		}

		start = time.Now()
		f, err := h.ReadFile(ctx, "/a", host.Hash{})
		if err != nil || string(f.Data) != "/a" {
			t.Fatalf("ReadFile: %q, %v", f.Data, err)
		}
		if took := time.Since(start); took != 2*delay {
			t.Errorf("a call took %v, want one round trip", took)
		}

		start = time.Now()
		var calls sync.WaitGroup
		for range 50 {
			calls.Go(func() {
				if _, err := h.ReadFile(ctx, "/a", host.Hash{}); err != nil {
					t.Error(err)
				}
			})
		}
		calls.Wait()
		if took := time.Since(start); took != 2*delay {
			t.Errorf("50 calls together took %v, want one round trip", took)
		}
	})
}

// A call the connection is lost under fails as offline, and the method
// it ran on the server ends. The next connection serves the same host.
func TestLostConnection(t *testing.T) {
	bubble(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		stub := &stubHost{stat: make(chan struct{}), statEnd: make(chan error, 1)}
		srv, h := NewServer(stub), NewHost("test")
		l, lost := attach(t, ctx, srv, h, delay)
		defer l.cut()

		failed := make(chan error, 1)
		go func() {
			_, err := h.Stat(ctx, "/a")
			failed <- err
		}()
		<-stub.stat
		l.cut()
		if err := <-failed; !errors.Is(err, host.ErrOffline) {
			t.Errorf("the call under way: %v, want host.ErrOffline", err)
		}
		if err := <-stub.statEnd; !errors.Is(err, context.Canceled) {
			t.Errorf("the method on the server ended with %v, want its context canceled", err)
		}
		<-lost
		if _, err := h.ReadFile(ctx, "/a", host.Hash{}); !errors.Is(err, host.ErrOffline) {
			t.Errorf("a call after: %v, want host.ErrOffline", err)
		}

		l, _ = attach(t, ctx, srv, h, delay)
		defer l.cut()
		if _, err := h.ReadFile(ctx, "/a", host.Hash{}); err != nil {
			t.Errorf("a call over the next connection: %v", err)
		}
	})
}

// A write whose answer the connection lost fails as offline, though it
// was made: the caller can't tell, and is to look once it is back.
func TestWriteWithLostAnswer(t *testing.T) {
	bubble(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		stub := &stubHost{}
		srv, h := NewServer(stub), NewHost("test")
		l, _ := attach(t, ctx, srv, h, delay)
		defer l.cut()
		l.mute.Store(true)
		failed := make(chan error, 1)
		go func() {
			_, err := h.WriteFile(ctx, host.Write{Path: "/a", Data: []byte("x")})
			failed <- err
		}()
		time.Sleep(3 * delay) // the write is made, its answer dropped
		synctest.Wait()
		if n := stub.wrote.Load(); n != 1 {
			t.Fatalf("%d writes reached the server, want 1", n)
		}
		l.cut()
		if err := <-failed; !errors.Is(err, host.ErrOffline) {
			t.Errorf("the write: %v, want host.ErrOffline", err)
		}
	})
}

// The server keeps what a client left for the time it may come back,
// counted from its last connection, and lets go of it at once when the
// client says it is done.
func TestServerKeepsWhatAClientLeft(t *testing.T) {
	watch := func(t *testing.T, ctx context.Context, h *Host) {
		t.Helper()
		started := make(chan struct{})
		go func() {
			_ = h.Worktree("/w", nil).Watch(ctx, func(c host.Change) {
				if c.Started {
					close(started)
				}
			})
		}()
		<-started
	}
	t.Run("until it has been gone too long", func(t *testing.T) {
		bubble(t, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			stub := &stubHost{}
			srv, h := NewServer(stub), NewHost("test")
			var empty atomic.Bool
			srv.Empty = func() { empty.Store(true) }

			l, _ := attach(t, ctx, srv, h, delay)
			watch(t, ctx, h)
			l.cut()
			time.Sleep(srv.Keep - time.Minute)
			l, _ = attach(t, ctx, srv, h, delay) // back in time
			defer l.cut()
			l.cut()
			time.Sleep(srv.Keep - time.Minute)
			synctest.Wait()
			if stub.closed.Load() != 0 || empty.Load() {
				t.Fatal("the server let go of a client that came back in time")
			}
			time.Sleep(2 * time.Minute)
			synctest.Wait()
			if stub.closed.Load() != 1 || !empty.Load() {
				t.Errorf("after the time it keeps: %d worktrees closed, empty %v, want 1 and true", stub.closed.Load(), empty.Load())
			}
		})
	})
	t.Run("until it says it is done", func(t *testing.T) {
		bubble(t, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			stub := &stubHost{}
			srv, h := NewServer(stub), NewHost("test")
			var empty atomic.Bool
			srv.Empty = func() { empty.Store(true) }

			l, _ := attach(t, ctx, srv, h, delay)
			defer l.cut()
			watch(t, ctx, h)
			h.Bye(ctx)
			time.Sleep(2 * delay) // the connection's end reaches the server
			synctest.Wait()
			if stub.closed.Load() != 1 || !empty.Load() {
				t.Errorf("after the goodbye: %d worktrees closed, empty %v, want 1 and true", stub.closed.Load(), empty.Load())
			}
		})
	})
}

// A worktree's file list stays as it was while its machine is out of
// reach, and catches up with what changed there once watched again.
func TestWorktreeAcrossConnections(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "a.txt"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	srv := NewServer(local.New())
	t.Cleanup(srv.Close)
	h := NewHost("test")
	wt := h.Worktree(root, nil)
	// watch watches until the list is want, or the connection ends.
	watch := func(want ...string) error {
		ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
		defer cancel()
		err := wt.Watch(ctx, func(host.Change) {
			if slices.Equal(wt.Files().Paths, want) {
				cancel()
			}
		})
		if !slices.Equal(wt.Files().Paths, want) {
			t.Fatalf("the list is %v, want %v (the watch ended with %v)", wt.Files().Paths, want, err)
		}
		return err
	}

	l, _ := attach(t, t.Context(), srv, h, 0)
	_ = watch("a.txt")
	ended := make(chan error, 1)
	go func() { ended <- wt.Watch(t.Context(), func(host.Change) {}) }()
	l.cut()
	if err := <-ended; !errors.Is(err, host.ErrOffline) {
		t.Errorf("the watch under way ended with %v, want host.ErrOffline", err)
	}
	if got := wt.Files().Paths; !slices.Equal(got, []string{"a.txt"}) {
		t.Errorf("out of reach, the list is %v, want it kept", got)
	}

	if err := os.WriteFile(filepath.Join(root, "b.txt"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(root, "a.txt")); err != nil {
		t.Fatal(err)
	}
	l, _ = attach(t, t.Context(), srv, h, 0)
	defer l.cut()
	_ = watch("b.txt")
}

// A write still waiting its turn on the server when its client connects
// again is not made: what the client reads over the new connection is
// the file as its writes left it, with none to come.
func TestWriteOfAnEndedConnectionIsNotMade(t *testing.T) {
	bubble(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		stub := &stubHost{reading: make(chan struct{})}
		srv, h := NewServer(stub), NewHost("test")
		l, _ := attach(t, ctx, srv, h, delay)
		defer l.cut()

		// A read holds the file's turn; the write waits behind it.
		go func() { _, _ = h.ReadFile(ctx, "/a", host.Hash{}) }()
		<-stub.reading
		failed := make(chan error, 1)
		go func() {
			_, err := h.WriteFile(ctx, host.Write{Path: "/a", Data: []byte("x")})
			failed <- err
		}()
		time.Sleep(3 * delay)
		l.cut()
		if err := <-failed; !errors.Is(err, host.ErrUnanswered) {
			t.Errorf("the write: %v, want host.ErrUnanswered", err)
		}

		l, _ = attach(t, ctx, srv, h, delay)
		defer l.cut()
		close(stub.reading) // the turn passes to the write of the connection that ended
		synctest.Wait()
		if n := stub.wrote.Load(); n != 0 {
			t.Errorf("%d writes were made after the client connected again, want none", n)
		}
	})
}

// The calls of a client reach the server in any order. A watch asked
// for before the one running, arriving after it, does not take its
// place; and closing a worktree leaves another of the same directory,
// opened since, as it is.
func TestWorktreeCallsOutOfOrder(t *testing.T) {
	bubble(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		stub := &stubHost{}
		svc := worktreeService{&client{host: stub, worktrees: map[uint64]*worktreeEntry{}, closed: map[uint64]bool{}}}

		ref := WorktreeRef{ID: 2, Root: "/w"}
		second := make(chan error, 1)
		go func() { second <- svc.Watch(ctx, ref, 2, func(host.Change) {}) }()
		synctest.Wait()
		if err := svc.Watch(ctx, ref, 1, func(host.Change) {}); err == nil {
			t.Error("the watch asked for first, arriving last, ran")
		}
		synctest.Wait()
		select {
		case err := <-second:
			t.Fatalf("the watch running ended with %v", err)
		default:
		}

		// The worktree numbered 1, of the same directory, closed late.
		if err := svc.Close(ctx, WorktreeRef{ID: 1, Root: "/w"}); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		select {
		case err := <-second:
			t.Fatalf("closing another worktree ended the watch with %v", err)
		default:
		}
		if n := stub.closed.Load(); n != 0 {
			t.Errorf("%d worktrees closed, want none", n)
		}
		// And a call for the one closed does not start it again.
		if err := svc.Watch(ctx, WorktreeRef{ID: 1, Root: "/w"}, 1, func(host.Change) {}); err == nil {
			t.Error("a watch of a worktree closed ran")
		}
		cancel()
		<-second
	})
}

// A connection that answers nothing more, as one whose other end went
// while this computer slept, is dropped by a probe as soon as the probe
// gives up, and one that answers is left alone.
func TestProbeDropsAConnectionThatAnswersNothing(t *testing.T) {
	bubble(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		srv, h := NewServer(&stubHost{}), NewHost("test")
		l, lost := attach(t, ctx, srv, h, delay)
		defer l.cut()

		h.Probe(5 * time.Second)
		select {
		case <-lost:
			t.Fatal("a probe dropped a connection that answers")
		default:
		}

		l.mute.Store(true)
		start := time.Now()
		h.Probe(5 * time.Second)
		select {
		case <-lost:
		default:
			t.Fatal("the connection is still there")
		}
		if took := time.Since(start); took != 5*time.Second {
			t.Errorf("the probe took %v, want its 5s", took)
		}
		if _, err := h.ReadFile(ctx, "/a", host.Hash{}); !errors.Is(err, host.ErrOffline) {
			t.Errorf("a call after it: %v, want host.ErrOffline", err)
		}
	})
}

// gateHost wraps a host.Host to pause file operations at test-controlled
// gates and optionally override path canonicalization (for simulating
// case-insensitive volumes on case-sensitive test machines).
type gateHost struct {
	host.Host
	canonical func(string) (string, error)
	onRead    func(path string)
	onWrite   func(path string)
	onCreate  func(path string)
	onMove    func(from, to string)
	onRemove  func(path string)
}

func (g *gateHost) Canonical(path string) (string, error) {
	if g.canonical != nil {
		return g.canonical(path)
	}
	if c, ok := g.Host.(interface{ Canonical(string) (string, error) }); ok {
		return c.Canonical(path)
	}
	return filepath.Clean(path), nil
}

func (g *gateHost) ReadFile(ctx context.Context, path string, unless host.Hash) (host.File, error) {
	if g.onRead != nil {
		g.onRead(path)
	}
	return g.Host.ReadFile(ctx, path, unless)
}

func (g *gateHost) WriteFile(ctx context.Context, w host.Write) (host.Written, error) {
	if g.onWrite != nil {
		g.onWrite(w.Path)
	}
	return g.Host.WriteFile(ctx, w)
}

func (g *gateHost) Create(ctx context.Context, path string, dir bool) error {
	if g.onCreate != nil {
		g.onCreate(path)
	}
	return g.Host.Create(ctx, path, dir)
}

func (g *gateHost) Move(ctx context.Context, from, to string) (host.Moved, error) {
	if g.onMove != nil {
		g.onMove(from, to)
	}
	return g.Host.Move(ctx, from, to)
}

func (g *gateHost) Remove(ctx context.Context, path string) error {
	if g.onRemove != nil {
		g.onRemove(path)
	}
	return g.Host.Remove(ctx, path)
}

func (s *stubHost) Create(context.Context, string, bool) error { return nil }

func (s *stubHost) Move(_ context.Context, from, to string) (host.Moved, error) {
	return host.Moved{From: from, To: to}, nil
}

func (s *stubHost) Remove(context.Context, string) error { return nil }

// A write and read reaching the same file through a symlink alias take
// turns on its canonical path, and a write queued through the alias
// when its connection ends never mutates disk.
func TestFileLocksSerializeSymlinkAlias(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(dir, "real.txt")
	alias := filepath.Join(dir, "alias.txt")
	if err := os.WriteFile(target, []byte("initial"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, alias); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}

	t.Run("late write through symlink aborts on reconnect", func(t *testing.T) {
		bubble(t, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			readStarted := make(chan struct{})
			readRelease := make(chan struct{})
			var writes atomic.Int32
			gh := &gateHost{
				Host: local.New(),
				onRead: func(string) {
					select {
					case <-readStarted:
					default:
						close(readStarted)
						<-readRelease
					}
				},
				onWrite: func(string) { writes.Add(1) },
			}
			srv, h := NewServer(gh), NewHost("test")
			l, _ := attach(t, ctx, srv, h, delay)
			defer l.cut()

			// Read through the real path holds the canonical lock; write through
			// the symlink alias must wait behind it.
			go func() { _, _ = h.ReadFile(ctx, target, host.Hash{}) }()
			<-readStarted
			failed := make(chan error, 1)
			go func() {
				_, err := h.WriteFile(ctx, host.Write{Path: alias, Data: []byte("stale")})
				failed <- err
			}()
			time.Sleep(3 * delay)
			l.cut()
			if err := <-failed; !errors.Is(err, host.ErrUnanswered) {
				t.Fatalf("WriteFile: %v, want host.ErrUnanswered", err)
			}

			// Reconnecting cancels the prior connection; releasing the read must
			// not allow the queued symlink write to execute.
			l, _ = attach(t, ctx, srv, h, delay)
			defer l.cut()
			close(readRelease)
			synctest.Wait()

			if n := writes.Load(); n != 0 {
				t.Errorf("%d writes ran after reconnect, want 0", n)
			}
			got, err := h.ReadFile(ctx, target, host.Hash{})
			if err != nil {
				t.Fatal(err)
			}
			if string(got.Data) != "initial" {
				t.Errorf("file content = %q, want %q", got.Data, "initial")
			}
		})
	})

	t.Run("read waits for in-flight write through symlink", func(t *testing.T) {
		bubble(t, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			writeStarted := make(chan struct{})
			writeRelease := make(chan struct{})
			var readEntered atomic.Bool
			gh := &gateHost{
				Host: local.New(),
				onWrite: func(string) {
					close(writeStarted)
					<-writeRelease
				},
				onRead: func(string) { readEntered.Store(true) },
			}
			srv, h := NewServer(gh), NewHost("test")
			l, _ := attach(t, ctx, srv, h, delay)
			defer l.cut()

			writeDone := make(chan error, 1)
			go func() {
				_, err := h.WriteFile(ctx, host.Write{Path: alias, Data: []byte("updated")})
				writeDone <- err
			}()
			<-writeStarted

			readDone := make(chan host.File, 1)
			go func() {
				f, err := h.ReadFile(ctx, target, host.Hash{})
				if err != nil {
					t.Error(err)
				}
				readDone <- f
			}()
			time.Sleep(3 * delay)
			synctest.Wait()
			if readEntered.Load() {
				t.Fatal("ReadFile entered while WriteFile through symlink was still active")
			}

			close(writeRelease)
			if err := <-writeDone; err != nil {
				t.Fatal(err)
			}
			f := <-readDone
			if string(f.Data) != "updated" {
				t.Errorf("ReadFile = %q, want %q", f.Data, "updated")
			}
		})
	})
}

// On a case-insensitive volume, operations using different case
// spellings of the same path serialize on the same canonical lock key.
func TestFileLocksSerializeCaseVariants(t *testing.T) {
	fold := func(p string) (string, error) {
		return strings.ToLower(filepath.Clean(p)), nil
	}
	bubble(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		readStarted := make(chan struct{})
		readRelease := make(chan struct{})
		stub := &stubHost{}
		gh := &gateHost{
			Host:      stub,
			canonical: fold,
			onRead: func(string) {
				close(readStarted)
				<-readRelease
			},
		}
		srv, h := NewServer(gh), NewHost("test")
		l, _ := attach(t, ctx, srv, h, delay)
		defer l.cut()

		go func() { _, _ = h.ReadFile(ctx, "/dir/Readme.md", host.Hash{}) }()
		<-readStarted
		failed := make(chan error, 1)
		go func() {
			_, err := h.WriteFile(ctx, host.Write{Path: "/dir/README.MD", Data: []byte("stale")})
			failed <- err
		}()
		time.Sleep(3 * delay)
		l.cut()
		if err := <-failed; !errors.Is(err, host.ErrUnanswered) {
			t.Fatalf("WriteFile: %v, want host.ErrUnanswered", err)
		}

		l, _ = attach(t, ctx, srv, h, delay)
		defer l.cut()
		close(readRelease)
		synctest.Wait()
		if n := stub.wrote.Load(); n != 0 {
			t.Errorf("%d writes ran across case variant after reconnect, want 0", n)
		}
	})
}

// Create, Move, and Remove block behind an active WriteFile on the same
// canonical file and never overlap with it.
func TestMutationsBlockBehindActiveWriteFile(t *testing.T) {
	for _, op := range []string{"Create", "Move", "Remove"} {
		t.Run(op, func(t *testing.T) {
			dir, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			file := filepath.Join(dir, "file.txt")
			dest := filepath.Join(dir, "moved.txt")

			bubble(t, func(t *testing.T) {
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				writeStarted := make(chan struct{})
				writeRelease := make(chan struct{})
				var active atomic.Int32
				var overlapped atomic.Bool
				var opEntered atomic.Bool
				enter := func() {
					opEntered.Store(true)
					if active.Add(1) != 1 {
						overlapped.Store(true)
					}
					active.Add(-1)
				}
				gh := &gateHost{
					Host: local.New(),
					onWrite: func(string) {
						active.Add(1)
						close(writeStarted)
						<-writeRelease
						active.Add(-1)
					},
					onCreate: func(string) { enter() },
					onMove:   func(string, string) { enter() },
					onRemove: func(string) { enter() },
				}
				srv, h := NewServer(gh), NewHost("test")
				l, _ := attach(t, ctx, srv, h, delay)
				defer l.cut()

				writeDone := make(chan error, 1)
				go func() {
					_, err := h.WriteFile(ctx, host.Write{Path: file, Data: []byte("body")})
					writeDone <- err
				}()
				<-writeStarted

				opDone := make(chan error, 1)
				go func() {
					switch op {
					case "Create":
						opDone <- h.Create(ctx, file, false)
					case "Move":
						_, err := h.Move(ctx, file, dest)
						opDone <- err
					case "Remove":
						opDone <- h.Remove(ctx, file)
					}
				}()
				time.Sleep(3 * delay)
				synctest.Wait()
				if opEntered.Load() {
					t.Fatalf("%s entered while WriteFile was still active", op)
				}

				close(writeRelease)
				if err := <-writeDone; err != nil {
					t.Fatalf("WriteFile: %v", err)
				}
				opErr := <-opDone
				if overlapped.Load() {
					t.Fatalf("%s overlapped with WriteFile", op)
				}
				switch op {
				case "Create":
					if !errors.Is(opErr, os.ErrExist) {
						t.Errorf("Create after WriteFile: %v, want os.ErrExist", opErr)
					}
				case "Move":
					if opErr != nil {
						t.Fatalf("Move: %v", opErr)
					}
					if data, err := os.ReadFile(dest); err != nil || string(data) != "body" {
						t.Errorf("moved file = %q, %v; want %q", data, err, "body")
					}
				case "Remove":
					if opErr != nil {
						t.Fatalf("Remove: %v", opErr)
					}
					if _, err := os.Stat(file); !errors.Is(err, os.ErrNotExist) {
						t.Errorf("removed file stat = %v, want os.ErrNotExist", err)
					}
				}
			})
		})
	}
}

// A directory Move or Remove waits for any in-flight WriteFile on a
// descendant file to finish, and a late WriteFile queued behind a
// directory Remove aborts when its connection ends.
func TestDirectoryMutationsWaitForDescendantWriteFile(t *testing.T) {
	for _, op := range []string{"Move", "Remove"} {
		t.Run(op, func(t *testing.T) {
			root, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			dir := filepath.Join(root, "dir")
			sub := filepath.Join(dir, "sub")
			if err := os.MkdirAll(sub, 0o755); err != nil {
				t.Fatal(err)
			}
			file := filepath.Join(sub, "a.txt")
			moved := filepath.Join(root, "moved")

			bubble(t, func(t *testing.T) {
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				writeStarted := make(chan struct{})
				writeRelease := make(chan struct{})
				var opEntered atomic.Bool
				gh := &gateHost{
					Host: local.New(),
					onWrite: func(string) {
						close(writeStarted)
						<-writeRelease
					},
					onMove:   func(string, string) { opEntered.Store(true) },
					onRemove: func(string) { opEntered.Store(true) },
				}
				srv, h := NewServer(gh), NewHost("test")
				l, _ := attach(t, ctx, srv, h, delay)
				defer l.cut()

				writeDone := make(chan error, 1)
				go func() {
					_, err := h.WriteFile(ctx, host.Write{Path: file, Data: []byte("hello")})
					writeDone <- err
				}()
				<-writeStarted

				opDone := make(chan error, 1)
				go func() {
					if op == "Move" {
						_, err := h.Move(ctx, dir, moved)
						opDone <- err
					} else {
						opDone <- h.Remove(ctx, dir)
					}
				}()
				time.Sleep(3 * delay)
				synctest.Wait()
				if opEntered.Load() {
					t.Fatalf("directory %s entered while descendant WriteFile was active", op)
				}

				close(writeRelease)
				if err := <-writeDone; err != nil {
					t.Fatalf("WriteFile: %v", err)
				}
				if err := <-opDone; err != nil {
					t.Fatalf("directory %s: %v", op, err)
				}
				if op == "Remove" {
					if _, err := os.Stat(dir); !errors.Is(err, os.ErrNotExist) {
						t.Errorf("dir stat after Remove = %v, want os.ErrNotExist", err)
					}
				} else {
					if data, err := os.ReadFile(filepath.Join(moved, "sub", "a.txt")); err != nil || string(data) != "hello" {
						t.Errorf("moved descendant = %q, %v; want %q", data, err, "hello")
					}
				}
			})
		})
	}

	t.Run("queued write behind directory Remove aborts on reconnect", func(t *testing.T) {
		root, err := filepath.EvalSymlinks(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		dir := filepath.Join(root, "dir")
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		file := filepath.Join(dir, "a.txt")

		bubble(t, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			removeStarted := make(chan struct{})
			removeRelease := make(chan struct{})
			var writes atomic.Int32
			gh := &gateHost{
				Host: local.New(),
				onRemove: func(string) {
					close(removeStarted)
					<-removeRelease
				},
				onWrite: func(string) { writes.Add(1) },
			}
			srv, h := NewServer(gh), NewHost("test")
			l, _ := attach(t, ctx, srv, h, delay)
			defer l.cut()

			removeDone := make(chan error, 1)
			go func() { removeDone <- h.Remove(ctx, dir) }()
			<-removeStarted

			writeFailed := make(chan error, 1)
			go func() {
				_, err := h.WriteFile(ctx, host.Write{Path: file, Data: []byte("late")})
				writeFailed <- err
			}()
			time.Sleep(3 * delay)
			l.cut()
			if err := <-writeFailed; !errors.Is(err, host.ErrUnanswered) {
				t.Fatalf("WriteFile: %v, want host.ErrUnanswered", err)
			}

			l, _ = attach(t, ctx, srv, h, delay)
			defer l.cut()
			close(removeRelease)
			<-removeDone
			synctest.Wait()

			if n := writes.Load(); n != 0 {
				t.Errorf("%d late writes ran after reconnect, want 0", n)
			}
			if _, err := os.Stat(file); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("file stat = %v, want os.ErrNotExist", err)
			}
		})
	})
}

// A case-only Move on a case-insensitive volume and two concurrent Move
// calls in opposite directions complete without deadlock.
func TestMoveDeadlockFreedom(t *testing.T) {
	t.Run("case-only rename", func(t *testing.T) {
		bubble(t, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			gh := &gateHost{
				Host: &stubHost{},
				canonical: func(p string) (string, error) {
					return strings.ToLower(filepath.Clean(p)), nil
				},
			}
			srv, h := NewServer(gh), NewHost("test")
			l, _ := attach(t, ctx, srv, h, delay)
			defer l.cut()

			m, err := h.Move(ctx, "/dir/readme.md", "/dir/README.md")
			if err != nil {
				t.Fatalf("Move: %v", err)
			}
			if m.From != "/dir/readme.md" || m.To != "/dir/README.md" {
				t.Errorf("Move = %+v", m)
			}
		})
	})

	t.Run("opposite-direction concurrent moves", func(t *testing.T) {
		bubble(t, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			srv, h := NewServer(&stubHost{}), NewHost("test")
			l, _ := attach(t, ctx, srv, h, delay)
			defer l.cut()

			var wg sync.WaitGroup
			for range 10 {
				wg.Go(func() {
					if _, err := h.Move(ctx, "/dir/a", "/dir/b"); err != nil {
						t.Error(err)
					}
				})
				wg.Go(func() {
					if _, err := h.Move(ctx, "/dir/b", "/dir/a"); err != nil {
						t.Error(err)
					}
				})
				wg.Go(func() {
					if _, err := h.Move(ctx, "/d1/x", "/d2/y"); err != nil {
						t.Error(err)
					}
				})
				wg.Go(func() {
					if _, err := h.Move(ctx, "/d2/y", "/d1/x"); err != nil {
						t.Error(err)
					}
				})
			}
			wg.Wait()
		})
	})
}

// Operations on sibling files in the same directory run concurrently
// because ancestor directories are locked shared.
func TestSiblingFilesRunConcurrently(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	fileA := filepath.Join(dir, "a.txt")
	fileB := filepath.Join(dir, "b.txt")

	bubble(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		aStarted := make(chan struct{})
		aRelease := make(chan struct{})
		gh := &gateHost{
			Host: local.New(),
			onWrite: func(path string) {
				if path == fileA {
					close(aStarted)
					<-aRelease
				}
			},
		}
		srv, h := NewServer(gh), NewHost("test")
		l, _ := attach(t, ctx, srv, h, delay)
		defer l.cut()

		aDone := make(chan error, 1)
		go func() {
			_, err := h.WriteFile(ctx, host.Write{Path: fileA, Data: []byte("a")})
			aDone <- err
		}()
		<-aStarted

		// While fileA's write is paused, writing and reading sibling fileB
		// must complete without waiting for fileA.
		if _, err := h.WriteFile(ctx, host.Write{Path: fileB, Data: []byte("b")}); err != nil {
			t.Fatalf("sibling WriteFile: %v", err)
		}
		f, err := h.ReadFile(ctx, fileB, host.Hash{})
		if err != nil || string(f.Data) != "b" {
			t.Fatalf("sibling ReadFile = %q, %v; want %q", f.Data, err, "b")
		}

		close(aRelease)
		if err := <-aDone; err != nil {
			t.Fatalf("fileA WriteFile: %v", err)
		}
	})
}

// A caller canceled while waiting for a target lock releases all
// ancestor locks it already acquired so directory operations proceed.
func TestCanceledWaiterReleasesAncestorLocks(t *testing.T) {
	bubble(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		var k keyed
		unlock1, err := k.lock(ctx, "/dir/a.txt")
		if err != nil {
			t.Fatal(err)
		}

		waitCtx, cancelWait := context.WithCancel(ctx)
		waitErr := make(chan error, 1)
		go func() {
			_, err := k.lock(waitCtx, "/dir/a.txt")
			waitErr <- err
		}()
		synctest.Wait()

		cancelWait()
		if err := <-waitErr; !errors.Is(err, context.Canceled) {
			t.Fatalf("canceled waiter: %v, want context.Canceled", err)
		}

		unlock1()
		// An exclusive lock on the ancestor directory must succeed immediately
		// if the canceled waiter released its shared lock on /dir.
		unlockDir, err := k.lock(ctx, "/dir")
		if err != nil {
			t.Fatalf("ancestor exclusive lock: %v", err)
		}
		unlockDir()

		// Canceling an exclusive directory waiter must also wake a shared
		// descendant waiter queued behind it while another descendant still
		// holds the shared directory lock.
		unlockA, err := k.lock(ctx, "/dir/a.txt")
		if err != nil {
			t.Fatal(err)
		}
		dirCtx, cancelDir := context.WithCancel(ctx)
		dirErr := make(chan error, 1)
		go func() {
			_, err := k.lock(dirCtx, "/dir")
			dirErr <- err
		}()
		synctest.Wait()

		bDone := make(chan error, 1)
		go func() {
			unlockB, err := k.lock(ctx, "/dir/b.txt")
			if err == nil {
				unlockB()
			}
			bDone <- err
		}()
		synctest.Wait()

		cancelDir()
		if err := <-dirErr; !errors.Is(err, context.Canceled) {
			t.Fatalf("canceled directory waiter: %v, want context.Canceled", err)
		}
		if err := <-bDone; err != nil {
			t.Fatalf("shared waiter behind canceled exclusive waiter: %v", err)
		}

		// Uncleaned paths (such as trailing slashes or non-native separators)
		// must still match ancestor keys produced by filepath.Dir.
		uncleanCtx, cancelUnclean := context.WithCancel(ctx)
		uncleanErr := make(chan error, 1)
		go func() {
			_, err := k.lock(uncleanCtx, "/dir/")
			uncleanErr <- err
		}()
		synctest.Wait()
		cancelUnclean()
		if err := <-uncleanErr; !errors.Is(err, context.Canceled) {
			t.Fatalf("uncleaned directory waiter: %v, want context.Canceled", err)
		}
		unlockA()
	})
}
