package remote

import (
	"context"
	"errors"
	"io"
	"sync"
	"sync/atomic"
	"time"

	"github.com/legibet/kancode/internal/git"
	"github.com/legibet/kancode/internal/host"
	"github.com/legibet/kancode/internal/rpc"
	"github.com/legibet/kancode/internal/search"
	"github.com/legibet/kancode/internal/symbols"
)

// Server serves a machine to the clients that connect to it.
type Server struct {
	host host.Host
	// Keep is how long the server keeps what a client left, once its
	// connection is gone without a goodbye: time for a laptop to wake,
	// or a network to come back. KeepBusy is how long when a program
	// runs in a terminal of the client's: until the next day's work.
	Keep, KeepBusy time.Duration
	// Empty, if set, is called each time the server is left with no
	// connection and nothing kept for any client: nothing it is running
	// for.
	Empty func()

	mu      sync.Mutex
	clients map[string]*client
	conns   int // connections under way, greeted or not
	files   keyed
	closed  bool
	ending  *endings // what is being let go of
}

// client is what the server keeps for a client, between its connections
// too. A client has one connection at a time: the one it makes ends the
// one before, whose calls then change nothing more. They may still be
// returning as the next one's arrive: what a late one could undo, as
// attaching to a terminal, goes by the connection's number (conn).
type client struct {
	host    host.Host
	session string // the client's session it is kept for
	// conn counts the client's connections, and end ends the one it has,
	// nil for none. expiry, set while it has none, lets go of what is
	// kept for it. They change under the server's lock.
	conn   atomic.Uint64
	end    context.CancelFunc
	expiry *time.Timer

	mu        sync.Mutex
	gone      bool // let go of: it keeps nothing more
	worktrees map[uint64]*worktreeEntry
	closed    map[uint64]bool // the worktrees the client closed
	// terminals are the client's terminals by the numbers it gave them,
	// and closedTerminals the numbers of those it closed. ending is the
	// server's count of what it is letting go of.
	terminals       map[uint64]*termSession
	closedTerminals map[uint64]bool
	ending          *endings
}

// worktreeEntry is a worktree a client scans, and its watch.
type worktreeEntry struct {
	wt host.Worktree
	// watch numbers the watch the client asked for last, and end ends
	// it: one asked for before it, arriving late, is not to replace it.
	watch uint64
	end   context.CancelFunc
}

// NewServer returns a server of the machine h, this one.
func NewServer(h host.Host) *Server {
	return &Server{host: h, Keep: 30 * time.Minute, KeepBusy: 24 * time.Hour, clients: map[string]*client{}, ending: newEndings()}
}

// Serve greets the client on conn and serves its calls until conn closes
// or ctx ends. What the client had the server keep stays for when it
// connects again.
func (s *Server) Serve(ctx context.Context, conn io.ReadWriteCloser) error {
	s.mu.Lock()
	s.conns++
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		s.conns--
		s.mu.Unlock()
		s.checkEmpty()
	}()
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	// A connection that says nothing is not waited for.
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	defer stop()
	greeting := time.AfterFunc(greetTime, cancel)
	defer greeting.Stop()

	var h hello
	if err := readLine(conn, &h); err != nil {
		return err
	}
	if h.Build != Build {
		_ = sendLine(conn, welcome{Error: "the server is " + Build + ", the client " + h.Build})
		return ErrBuild
	}
	// The client's connection before, if it still has one, ends before
	// this one is welcomed. What was kept for another session of the
	// client goes: that one is over, as after a crash, and this one
	// knows nothing of it.
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return errors.New("the server is leaving")
	}
	c := s.clients[h.Client]
	var left *client
	if c != nil && c.session != h.Session {
		left, c = c, nil
		s.ending.add(1)
	}
	if c == nil {
		c = &client{
			host: s.host, session: h.Session,
			worktrees: map[uint64]*worktreeEntry{}, closed: map[uint64]bool{},
			terminals: map[uint64]*termSession{}, closedTerminals: map[uint64]bool{}, ending: s.ending,
		}
		s.clients[h.Client] = c
	}
	for _, c := range []*client{left, c} {
		if c == nil {
			continue
		}
		if c.end != nil {
			c.end()
		}
		if c.expiry != nil {
			c.expiry.Stop()
			c.expiry = nil
		}
	}
	mine := c.conn.Add(1)
	c.end = cancel
	s.mu.Unlock()
	if left != nil {
		left.close()
	}
	defer func() {
		keep := s.Keep
		if c.busy() {
			keep = s.KeepBusy
		}
		s.mu.Lock()
		defer s.mu.Unlock()
		if c.conn.Load() == mine && s.clients[h.Client] == c {
			c.end = nil
			c.expiry = time.AfterFunc(keep, func() { s.expire(h.Client, c, mine) })
		}
	}()
	if err := sendLine(conn, welcome{}); err != nil {
		return err
	}
	greeting.Stop()

	srv := rpc.NewServer()
	srv.Register("Host", hostService{s.host, &s.files})
	srv.Register("Git", gitService{})
	srv.Register("Worktree", worktreeService{c})
	srv.Register("Terminal", terminalService{c, mine})
	srv.Register("Client", clientService{s, h.Client, c, mine})
	return srv.Serve(ctx, conn)
}

// expire lets go of what the server keeps for the client named name, if
// it has made no connection since the one numbered conn ended.
func (s *Server) expire(name string, c *client, conn uint64) {
	s.mu.Lock()
	if s.clients[name] != c || c.conn.Load() != conn || c.end != nil {
		s.mu.Unlock()
		return
	}
	delete(s.clients, name)
	s.ending.add(1)
	s.mu.Unlock()
	c.close()
	s.checkEmpty()
}

// checkEmpty tells that the server runs for nothing, when it does.
func (s *Server) checkEmpty() {
	s.mu.Lock()
	empty := len(s.clients) == 0 && s.conns == 0
	s.mu.Unlock()
	if empty && s.Empty != nil {
		s.Empty()
	}
}

// close lets go of what is kept for the client, for good. Whoever took
// the client from the server's counted it in ending as it did.
func (c *client) close() {
	defer c.ending.done()
	c.mu.Lock()
	worktrees, terminals := c.worktrees, c.terminals
	c.worktrees, c.terminals, c.gone = nil, nil, true
	c.ending.add(len(terminals))
	c.mu.Unlock()
	for _, e := range worktrees {
		e.wt.Close()
	}
	for _, t := range terminals {
		t.close()
	}
}

// Close lets go of what the server keeps for its clients, and returns
// once the programs of the terminals it closed, now or before, have
// ended: a server that left before would leave those to go on that
// ignore their terminal's hanging up. It takes no client after.
func (s *Server) Close() {
	s.mu.Lock()
	clients := s.clients
	s.clients, s.closed = map[string]*client{}, true
	s.ending.add(len(clients))
	s.mu.Unlock()
	for _, c := range clients {
		c.close()
	}
	s.ending.wait()
}

// clientService is what a client asks of the server about itself, over
// the connection numbered conn.
type clientService struct {
	s    *Server
	name string
	c    *client
	conn uint64
}

// Ping answers, for a client to tell that its connection is alive.
func (clientService) Ping(context.Context) error { return nil }

// Bye has the server let go of what it keeps for the client now, as the
// client quits or closes its last window of the machine: nothing of it
// is to come back to. One that arrives after the client connected again
// is of no account.
func (s clientService) Bye(context.Context) error {
	s.s.mu.Lock()
	current := s.s.clients[s.name] == s.c && s.c.conn.Load() == s.conn
	if current {
		delete(s.s.clients, s.name)
		s.s.ending.add(1)
	}
	s.s.mu.Unlock()
	if current {
		s.c.close()
	}
	return nil
}

// keyed is a lock for each key in use.
type keyed struct {
	mu    sync.Mutex
	locks map[string]*keyedLock
}

type keyedLock struct {
	held chan struct{} // holds a value while locked
	uses int
}

// lock locks key and returns what unlocks it, or ctx's error if ctx ends
// before its turn.
func (k *keyed) lock(ctx context.Context, key string) (unlock func(), err error) {
	k.mu.Lock()
	if k.locks == nil {
		k.locks = map[string]*keyedLock{}
	}
	l := k.locks[key]
	if l == nil {
		l = &keyedLock{held: make(chan struct{}, 1)}
		k.locks[key] = l
	}
	l.uses++
	k.mu.Unlock()
	release := func() {
		k.mu.Lock()
		if l.uses--; l.uses == 0 {
			delete(k.locks, key)
		}
		k.mu.Unlock()
	}
	select {
	case l.held <- struct{}{}:
	case <-ctx.Done():
		release()
		return nil, ctx.Err()
	}
	// Its turn and the end of ctx may have come together.
	if err := ctx.Err(); err != nil {
		<-l.held
		release()
		return nil, err
	}
	return func() {
		<-l.held
		release()
	}, nil
}

// hostService is host.Host's methods as calls, but those of worktrees.
//
// The reads and writes of a file take their turn, and a write whose
// connection ended before its turn is not made. A client that lost its
// connection under a write can thus tell, by reading the file over the
// next, whether the write was made: none of its own comes after.
type hostService struct {
	h     host.Host
	files *keyed
}

func (s hostService) Info(ctx context.Context) (host.Info, error) { return s.h.Info(ctx) }

func (s hostService) GitVersion(ctx context.Context) (string, error) { return s.h.GitVersion(ctx) }

func (s hostService) ReadFile(ctx context.Context, path string, unless host.Hash) (host.File, error) {
	unlock, err := s.files.lock(ctx, path)
	if err != nil {
		return host.File{}, err
	}
	defer unlock()
	return s.h.ReadFile(ctx, path, unless)
}

func (s hostService) WriteFile(ctx context.Context, w host.Write) (host.Written, error) {
	unlock, err := s.files.lock(ctx, w.Path)
	if err != nil {
		return host.Written{}, err
	}
	defer unlock()
	return s.h.WriteFile(ctx, w)
}

func (s hostService) Stat(ctx context.Context, path string) (host.FileInfo, error) {
	return s.h.Stat(ctx, path)
}

func (s hostService) ReadDir(ctx context.Context, dir string) ([]host.DirEntry, error) {
	return s.h.ReadDir(ctx, dir)
}

func (s hostService) Create(ctx context.Context, path string, dir bool) error {
	return s.h.Create(ctx, path, dir)
}

func (s hostService) Move(ctx context.Context, from, to string) (host.Moved, error) {
	return s.h.Move(ctx, from, to)
}

func (s hostService) Remove(ctx context.Context, path string) error { return s.h.Remove(ctx, path) }

func (s hostService) Locate(ctx context.Context, path string) (Place, error) {
	pl, err := s.h.Locate(ctx, path)
	return Place{Dir: pl.Dir, File: pl.File, Repo: dirsOf(pl.Repo)}, err
}

func (s hostService) ProjectDir(ctx context.Context, key, shown string) (string, error) {
	return s.h.ProjectDir(ctx, key, shown)
}

func (s hostService) OpenRepo(ctx context.Context, dir string) (*RepoDirs, error) {
	r, err := s.h.OpenRepo(ctx, dir)
	return dirsOf(r), err
}

func (s hostService) RepoAt(ctx context.Context, dir string) (*RepoDirs, error) {
	r, err := s.h.RepoAt(ctx, dir)
	return dirsOf(r), err
}

// gitService is host.Git's methods as calls, each of the worktree whose
// directories it is given: the server keeps nothing of a repository.
type gitService struct{}

func (gitService) Status(ctx context.Context, d RepoDirs) (*git.Status, error) {
	return d.repo().Status(ctx)
}

func (gitService) Compare(ctx context.Context, d RepoDirs, target string) (*git.Comparison, error) {
	return d.repo().Compare(ctx, target)
}

func (gitService) DefaultCompareTarget(ctx context.Context, d RepoDirs) (string, error) {
	return d.repo().DefaultCompareTarget(ctx)
}

func (gitService) Worktrees(ctx context.Context, d RepoDirs) ([]git.Worktree, error) {
	return d.repo().Worktrees(ctx)
}

func (gitService) Refs(ctx context.Context, d RepoDirs) (*git.Refs, error) {
	return d.repo().Refs(ctx)
}

func (gitService) Remotes(ctx context.Context, d RepoDirs) ([]string, error) {
	return d.repo().Remotes(ctx)
}

func (gitService) Log(ctx context.Context, d RepoDirs, head string, skip, limit int) ([]git.LogEntry, error) {
	return d.repo().Log(ctx, head, skip, limit)
}

func (gitService) CommitBody(ctx context.Context, d RepoDirs, oid string) (string, error) {
	return d.repo().CommitBody(ctx, oid)
}

func (gitService) CommitChanges(ctx context.Context, d RepoDirs, oid string) ([]git.Change, error) {
	return d.repo().CommitChanges(ctx, oid)
}

func (gitService) FileLog(ctx context.Context, d RepoDirs, head, relPath string, limit int) ([]git.FileLogEntry, bool, error) {
	return d.repo().FileLog(ctx, head, relPath, limit)
}

func (gitService) ReadCommit(ctx context.Context, d RepoDirs, rev, path string) (*git.Content, error) {
	return d.repo().ReadCommit(ctx, rev, path)
}

func (gitService) ReadIndex(ctx context.Context, d RepoDirs, path string) (*git.Content, error) {
	return d.repo().ReadIndex(ctx, path)
}

func (gitService) Stage(ctx context.Context, d RepoDirs, paths []string) error {
	return d.repo().Stage(ctx, paths)
}

func (gitService) Unstage(ctx context.Context, d RepoDirs, paths []string) error {
	return d.repo().Unstage(ctx, paths)
}

func (gitService) Discard(ctx context.Context, d RepoDirs, paths []string) error {
	return d.repo().Discard(ctx, paths)
}

func (gitService) StageHunks(ctx context.Context, d RepoDirs, path string, shown git.Blob, mode string, content []byte) error {
	return d.repo().StageHunks(ctx, path, shown, mode, content)
}

func (gitService) UnstageHunks(ctx context.Context, d RepoDirs, path string, shown git.Blob, head string, content []byte) error {
	return d.repo().UnstageHunks(ctx, path, shown, head, content)
}

func (gitService) Commit(ctx context.Context, d RepoDirs, message string, shown *git.Status) (string, error) {
	return d.repo().Commit(ctx, message, shown)
}

func (gitService) CreateBranch(ctx context.Context, d RepoDirs, name string) error {
	return d.repo().CreateBranch(ctx, name)
}

func (gitService) Track(ctx context.Context, d RepoDirs, remote string) error {
	return d.repo().Track(ctx, remote)
}

func (gitService) Switch(ctx context.Context, d RepoDirs, name string) error {
	return d.repo().Switch(ctx, name)
}

func (gitService) Fetch(ctx context.Context, d RepoDirs) error { return d.repo().Fetch(ctx) }

func (gitService) Pull(ctx context.Context, d RepoDirs) error { return d.repo().Pull(ctx) }

func (gitService) Sync(ctx context.Context, d RepoDirs) error { return d.repo().Sync(ctx) }

func (gitService) Push(ctx context.Context, d RepoDirs, remote string) error {
	return d.repo().Push(ctx, remote)
}

// worktreeService is host.Worktree's methods as calls, each of a
// worktree of the client's, which it starts scanning the first time.
type worktreeService struct{ c *client }

var errWorktreeClosed = errors.New("remote: the worktree is closed")

func (s worktreeService) get(ref WorktreeRef) (*worktreeEntry, error) {
	c := s.c
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.gone || c.closed[ref.ID] {
		return nil, errWorktreeClosed
	}
	e := c.worktrees[ref.ID]
	if e == nil {
		var repo *host.Repo
		if d := ref.Repo; d != nil {
			repo = &host.Repo{Root: d.Root, GitDir: d.GitDir, CommonDir: d.CommonDir}
		}
		e = &worktreeEntry{wt: c.host.Worktree(ref.Root, repo)}
		c.worktrees[ref.ID] = e
	}
	return e, nil
}

// Watch watches the worktree as the watch numbered n of those the client
// asked of it. The calls of a client arrive in any order: one numbered
// lower than a watch already asked for is late, and ends at once.
func (s worktreeService) Watch(ctx context.Context, ref WorktreeRef, n uint64, emit func(host.Change)) error {
	e, err := s.get(ref)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	s.c.mu.Lock()
	if n < e.watch {
		s.c.mu.Unlock()
		return context.Canceled
	}
	// The watch before is ended here, under the lock, so that it can't
	// start after this one and take its place (host.Worktree.Watch).
	if e.end != nil {
		e.end()
	}
	e.watch, e.end = n, cancel
	s.c.mu.Unlock()
	return e.wt.Watch(ctx, emit)
}

func (s worktreeService) Search(ctx context.Context, ref WorktreeRef, q search.Query, opts host.SearchOptions, emit func(search.FileMatches)) (search.Summary, error) {
	e, err := s.get(ref)
	if err != nil {
		return search.Summary{}, err
	}
	return e.wt.Search(ctx, q, opts, emit)
}

func (s worktreeService) Symbols(ctx context.Context, ref WorktreeRef, query string, limit int) ([]host.Symbol, bool, error) {
	e, err := s.get(ref)
	if err != nil {
		return nil, false, err
	}
	return e.wt.Symbols(ctx, query, limit)
}

func (s worktreeService) Definition(ctx context.Context, ref WorktreeRef, path, name string, open map[string]symbols.Outline) ([]host.Definition, error) {
	e, err := s.get(ref)
	if err != nil {
		return nil, err
	}
	return e.wt.Definition(ctx, path, name, open)
}

// Close stops scanning the worktree, for good: a call for it that
// arrives after does not start it again.
func (s worktreeService) Close(_ context.Context, ref WorktreeRef) error {
	c := s.c
	c.mu.Lock()
	e := c.worktrees[ref.ID]
	delete(c.worktrees, ref.ID)
	if !c.gone {
		c.closed[ref.ID] = true
	}
	c.mu.Unlock()
	if e == nil {
		return nil
	}
	return e.wt.Close()
}
