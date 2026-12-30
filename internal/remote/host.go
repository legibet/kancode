package remote

import (
	"cmp"
	"context"
	"crypto/rand"
	"errors"
	"io"
	"maps"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/legibet/kancode/internal/fileindex"
	"github.com/legibet/kancode/internal/git"
	"github.com/legibet/kancode/internal/host"
	"github.com/legibet/kancode/internal/rpc"
	"github.com/legibet/kancode/internal/search"
	"github.com/legibet/kancode/internal/symbols"
)

// Host is a machine reached through its server: a host.Host whose
// methods are calls over the connection it has, and fail with
// host.ErrOffline while it has none. Connections come and go under it
// (Attach); what was made of it, as a Repo or a Worktree, goes on with
// the next.
type Host struct {
	client, session string        // name what connects, and this host, to the server
	worktrees       atomic.Uint64 // numbers the worktrees made

	mu      sync.Mutex
	conn    *rpc.Client   // nil while not connected
	changed chan struct{} // closed as conn changes
	// terminals are the terminals open, by their numbers, and terminal
	// the last number given.
	terminals map[uint64]*Terminal
	terminal  uint64
}

var _ host.Host = (*Host)(nil)

// NewHost returns a host not connected yet. client names what connects
// to the server, the same whenever KanCode runs and for nothing else
// that connects to it: the server keeps what the host has it scan and
// run under that name, for the host's next connection, and lets go of
// what a host before this one left there, which nothing reaches any
// more.
func NewHost(client string) *Host {
	return &Host{client: client, session: rand.Text(), changed: make(chan struct{}), terminals: map[uint64]*Terminal{}}
}

// Attach connects the host to its server over conn, in place of the
// connection it had, and returns once the server took it, or ctx ended.
// Lost is closed when the connection ends, by itself or replaced.
func (h *Host) Attach(ctx context.Context, conn io.ReadWriteCloser) (lost <-chan struct{}, err error) {
	ctx, cancel := context.WithTimeout(ctx, greetTime)
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	err = greet(conn, h.client, h.session)
	if !stop() {
		err = cmp.Or(context.Cause(ctx), err)
	}
	cancel()
	if err != nil {
		conn.Close()
		return nil, err
	}
	c, err := rpc.NewClient(conn)
	if err != nil {
		conn.Close()
		return nil, err
	}
	h.mu.Lock()
	old := h.conn
	h.conn = c
	close(h.changed)
	h.changed = make(chan struct{})
	kept, below := slices.Collect(maps.Keys(h.terminals)), h.terminal+1
	h.mu.Unlock()
	if old != nil {
		old.Close()
	}
	// A connection lost is none: what waits for one, as a terminal
	// opened meanwhile, waits for the next.
	go func() {
		<-c.Done()
		h.mu.Lock()
		if h.conn == c {
			h.conn = nil
		}
		h.mu.Unlock()
	}()
	// The terminals closed while there was no connection to say so end
	// now. The terminals open attach by themselves.
	if below > 1 {
		go func() { _ = c.Call(context.Background(), "Terminal.Keep", []any{kept, below}) }()
	}
	return c.Done(), nil
}

// connection returns the host's connection once it has one other than
// not, the one that failed its caller.
func (h *Host) connection(ctx context.Context, not *rpc.Client) (*rpc.Client, error) {
	for {
		h.mu.Lock()
		c, changed := h.conn, h.changed
		h.mu.Unlock()
		if c != nil && c != not {
			return c, nil
		}
		select {
		case <-changed:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
}

// Bye tells the server the client is done with the machine, for it to
// let go of what it keeps for it, and closes the connection.
func (h *Host) Bye(ctx context.Context) {
	h.mu.Lock()
	c := h.conn
	h.mu.Unlock()
	if c != nil {
		// ctx ends the connection too: the call may wait to be sent,
		// where it does not hear of ctx.
		stop := context.AfterFunc(ctx, func() { c.Close() })
		_ = c.Call(ctx, "Client.Bye", nil)
		stop()
	}
	h.Detach()
}

// Probe drops the host's connection unless the server answers within
// d. A connection whose other end went without a word, as while this
// computer slept, is found dead by its own checks only after tens of
// seconds, which whoever comes back to the window is not to wait out.
func (h *Host) Probe(d time.Duration) {
	h.mu.Lock()
	c := h.conn
	h.mu.Unlock()
	if c == nil {
		return
	}
	// The call itself may wait on a connection that takes nothing more,
	// before it has a deadline to end by.
	unanswered := time.AfterFunc(d, func() { c.Close() })
	defer unanswered.Stop()
	_ = c.Call(context.Background(), "Client.Ping", nil)
}

// Detach closes the host's connection, if it has one.
func (h *Host) Detach() {
	h.mu.Lock()
	c := h.conn
	h.conn = nil
	h.mu.Unlock()
	if c != nil {
		c.Close()
	}
}

// stream calls method over the host's connection. A call the connection
// fails does with host.ErrOffline, and with host.ErrUnanswered when it
// may have been made.
func (h *Host) stream(ctx context.Context, method string, args []any, emit any, results ...any) error {
	h.mu.Lock()
	c := h.conn
	h.mu.Unlock()
	if c == nil {
		return host.ErrOffline
	}
	// How the connection failed is not the caller's to tell a user.
	err := c.Stream(ctx, method, args, emit, results...)
	switch {
	case errors.Is(err, rpc.ErrLost):
		return host.ErrUnanswered
	case errors.Is(err, rpc.ErrClosed):
		return host.ErrOffline
	}
	return err
}

// call calls a method of one result.
func call[T any](ctx context.Context, h *Host, method string, args ...any) (T, error) {
	var out T
	err := h.stream(ctx, method, args, nil, &out)
	return out, err
}

// do calls a method of no result.
func (h *Host) do(ctx context.Context, method string, args ...any) error {
	return h.stream(ctx, method, args, nil)
}

// Paths implements host.Host: a server runs on Linux or macOS.
func (*Host) Paths() host.Paths { return host.POSIX }

// Info implements host.Host.
func (h *Host) Info(ctx context.Context) (host.Info, error) {
	return call[host.Info](ctx, h, "Host.Info")
}

// GitVersion implements host.Host.
func (h *Host) GitVersion(ctx context.Context) (string, error) {
	return call[string](ctx, h, "Host.GitVersion")
}

// ReadFile implements host.Files.
func (h *Host) ReadFile(ctx context.Context, path string, unless host.Hash) (host.File, error) {
	return call[host.File](ctx, h, "Host.ReadFile", path, unless)
}

// WriteFile implements host.Files.
func (h *Host) WriteFile(ctx context.Context, w host.Write) (host.Written, error) {
	return call[host.Written](ctx, h, "Host.WriteFile", w)
}

// Stat implements host.Files.
func (h *Host) Stat(ctx context.Context, path string) (host.FileInfo, error) {
	return call[host.FileInfo](ctx, h, "Host.Stat", path)
}

// ReadDir implements host.Files.
func (h *Host) ReadDir(ctx context.Context, dir string) ([]host.DirEntry, error) {
	return call[[]host.DirEntry](ctx, h, "Host.ReadDir", dir)
}

// Create implements host.Files.
func (h *Host) Create(ctx context.Context, path string, dir bool) error {
	return h.do(ctx, "Host.Create", path, dir)
}

// Move implements host.Files.
func (h *Host) Move(ctx context.Context, from, to string) (host.Moved, error) {
	return call[host.Moved](ctx, h, "Host.Move", from, to)
}

// Remove implements host.Files.
func (h *Host) Remove(ctx context.Context, path string) error {
	return h.do(ctx, "Host.Remove", path)
}

// Locate implements host.Host.
func (h *Host) Locate(ctx context.Context, path string) (host.Place, error) {
	pl, err := call[Place](ctx, h, "Host.Locate", path)
	return host.Place{Dir: pl.Dir, File: pl.File, Repo: h.repo(pl.Repo)}, err
}

// ProjectDir implements host.Host.
func (h *Host) ProjectDir(ctx context.Context, key, shown string) (string, error) {
	return call[string](ctx, h, "Host.ProjectDir", key, shown)
}

// OpenRepo implements host.Host.
func (h *Host) OpenRepo(ctx context.Context, dir string) (*host.Repo, error) {
	d, err := call[*RepoDirs](ctx, h, "Host.OpenRepo", dir)
	return h.repo(d), err
}

// RepoAt implements host.Host.
func (h *Host) RepoAt(ctx context.Context, dir string) (*host.Repo, error) {
	d, err := call[*RepoDirs](ctx, h, "Host.RepoAt", dir)
	return h.repo(d), err
}

// repo returns the worktree of d on the host, nil for none.
func (h *Host) repo(d *RepoDirs) *host.Repo {
	if d == nil {
		return nil
	}
	return &host.Repo{Root: d.Root, GitDir: d.GitDir, CommonDir: d.CommonDir, Git: repoGit{h, *d}}
}

// repoGit is host.Git for a worktree on a host.
type repoGit struct {
	h *Host
	d RepoDirs
}

func (g repoGit) Status(ctx context.Context) (*git.Status, error) {
	return call[*git.Status](ctx, g.h, "Git.Status", g.d)
}

func (g repoGit) Compare(ctx context.Context, target string) (*git.Comparison, error) {
	return call[*git.Comparison](ctx, g.h, "Git.Compare", g.d, target)
}

func (g repoGit) DefaultCompareTarget(ctx context.Context) (string, error) {
	return call[string](ctx, g.h, "Git.DefaultCompareTarget", g.d)
}

func (g repoGit) Worktrees(ctx context.Context) ([]git.Worktree, error) {
	return call[[]git.Worktree](ctx, g.h, "Git.Worktrees", g.d)
}

func (g repoGit) Refs(ctx context.Context) (*git.Refs, error) {
	return call[*git.Refs](ctx, g.h, "Git.Refs", g.d)
}

func (g repoGit) Remotes(ctx context.Context) ([]string, error) {
	return call[[]string](ctx, g.h, "Git.Remotes", g.d)
}

func (g repoGit) Log(ctx context.Context, head string, skip, limit int) ([]git.LogEntry, error) {
	return call[[]git.LogEntry](ctx, g.h, "Git.Log", g.d, head, skip, limit)
}

func (g repoGit) CommitBody(ctx context.Context, oid string) (string, error) {
	return call[string](ctx, g.h, "Git.CommitBody", g.d, oid)
}

func (g repoGit) CommitChanges(ctx context.Context, oid string) ([]git.Change, error) {
	return call[[]git.Change](ctx, g.h, "Git.CommitChanges", g.d, oid)
}

func (g repoGit) FileLog(ctx context.Context, head, relPath string, limit int) (entries []git.FileLogEntry, more bool, err error) {
	err = g.h.stream(ctx, "Git.FileLog", []any{g.d, head, relPath, limit}, nil, &entries, &more)
	return entries, more, err
}

func (g repoGit) ReadCommit(ctx context.Context, rev, path string) (*git.Content, error) {
	return call[*git.Content](ctx, g.h, "Git.ReadCommit", g.d, rev, path)
}

func (g repoGit) ReadIndex(ctx context.Context, path string) (*git.Content, error) {
	return call[*git.Content](ctx, g.h, "Git.ReadIndex", g.d, path)
}

func (g repoGit) Stage(ctx context.Context, paths []string) error {
	return g.h.do(ctx, "Git.Stage", g.d, paths)
}

func (g repoGit) Unstage(ctx context.Context, paths []string) error {
	return g.h.do(ctx, "Git.Unstage", g.d, paths)
}

func (g repoGit) Discard(ctx context.Context, paths []string) error {
	return g.h.do(ctx, "Git.Discard", g.d, paths)
}

func (g repoGit) StageHunks(ctx context.Context, path string, shown git.Blob, mode string, content []byte) error {
	return g.h.do(ctx, "Git.StageHunks", g.d, path, shown, mode, content)
}

func (g repoGit) UnstageHunks(ctx context.Context, path string, shown git.Blob, head string, content []byte) error {
	return g.h.do(ctx, "Git.UnstageHunks", g.d, path, shown, head, content)
}

func (g repoGit) Commit(ctx context.Context, message string, shown *git.Status) (string, error) {
	return call[string](ctx, g.h, "Git.Commit", g.d, message, shown)
}

func (g repoGit) CreateBranch(ctx context.Context, name string) error {
	return g.h.do(ctx, "Git.CreateBranch", g.d, name)
}

func (g repoGit) Track(ctx context.Context, remote string) error {
	return g.h.do(ctx, "Git.Track", g.d, remote)
}

func (g repoGit) Switch(ctx context.Context, name string) error {
	return g.h.do(ctx, "Git.Switch", g.d, name)
}

func (g repoGit) Fetch(ctx context.Context) error { return g.h.do(ctx, "Git.Fetch", g.d) }

func (g repoGit) Pull(ctx context.Context) error { return g.h.do(ctx, "Git.Pull", g.d) }

func (g repoGit) Sync(ctx context.Context) error { return g.h.do(ctx, "Git.Sync", g.d) }

func (g repoGit) Push(ctx context.Context, remote string) error {
	return g.h.do(ctx, "Git.Push", g.d, remote)
}

// Worktree implements host.Host. The server starts scanning the worktree
// as it is first called for it.
func (h *Host) Worktree(root string, repo *host.Repo) host.Worktree {
	return &worktree{h: h, ref: WorktreeRef{ID: h.worktrees.Add(1), Root: root, Repo: dirsOf(repo)}, files: fileindex.New(root)}
}

// worktree is host.Worktree for a worktree on a host. The file list is
// here, a copy of the server's which its watch keeps up to date, so that
// Quick Open ranks names without asking the machine.
type worktree struct {
	h     *Host
	ref   WorktreeRef
	files *fileindex.Index

	mu    sync.Mutex
	watch uint64 // numbers the watch asked for last
}

func (w *worktree) Watch(ctx context.Context, emit func(host.Change)) error {
	w.mu.Lock()
	w.watch++
	n := w.watch
	w.mu.Unlock()
	return w.h.stream(ctx, "Worktree.Watch", []any{w.ref, n}, func(c host.Change) {
		// What a watch replaced still had to say is told to no one, and
		// is not the list's state.
		w.mu.Lock()
		current := w.watch == n
		if current && c.Listed != nil {
			w.files.Apply(*c.Listed)
		}
		w.mu.Unlock()
		if current {
			emit(c)
		}
	})
}

func (w *worktree) Files() *fileindex.Snapshot { return w.files.Snapshot() }

func (w *worktree) Search(ctx context.Context, q search.Query, opts host.SearchOptions, emit func(search.FileMatches)) (sum search.Summary, err error) {
	err = w.h.stream(ctx, "Worktree.Search", []any{w.ref, q, opts}, emit, &sum)
	return sum, err
}

func (w *worktree) Symbols(ctx context.Context, query string, limit int) (syms []host.Symbol, indexed bool, err error) {
	err = w.h.stream(ctx, "Worktree.Symbols", []any{w.ref, query, limit}, nil, &syms, &indexed)
	return syms, indexed, err
}

func (w *worktree) Definition(ctx context.Context, path, name string, open map[string]symbols.Outline) ([]host.Definition, error) {
	return call[[]host.Definition](ctx, w.h, "Worktree.Definition", w.ref, path, name, open)
}

// Close has the server stop scanning the worktree. One it can't tell
// now, the server lets go of with the rest it keeps for the client.
func (w *worktree) Close() error {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	return w.h.do(ctx, "Worktree.Close", w.ref)
}
