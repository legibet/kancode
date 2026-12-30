package local

import (
	"context"
	"errors"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/egoist/mygo"
	"github.com/legibet/kancode/internal/fileindex"
	"github.com/legibet/kancode/internal/fuzzy"
	"github.com/legibet/kancode/internal/git"
	"github.com/legibet/kancode/internal/host"
	"github.com/legibet/kancode/internal/search"
	"github.com/legibet/kancode/internal/symbols"
)

// worktree is a worktree's file list, the index of its symbols, and the
// watch that keeps them up to date.
type worktree struct {
	root   string
	repo   *git.Repo // nil for a plain directory
	files  *fileindex.Index
	ctx    context.Context // ends with Close
	cancel context.CancelFunc
	// listed is closed once the first listing of the whole worktree
	// ended, done or failed: before that the list is partial.
	listed     chan struct{}
	listedOnce sync.Once

	mu sync.Mutex
	// watch is the watch running, which hears of listings and of the
	// index.
	watch *watch
	// scanning says a goroutine lists directories, pending which it
	// lists next, and asked that a listing of the whole worktree was
	// asked for.
	scanning bool
	pending  []string
	asked    bool
	// symbols is the index, nil until asked for, and indexed is closed
	// once its first build is done.
	symbols *symbols.Index
	indexed chan struct{}
}

// watch is a call of Watch.
type watch struct {
	ctx     context.Context
	cancel  context.CancelFunc
	done    chan struct{} // closed as the call returns
	changes chan host.Change
}

// Worktree implements host.Host.
func (*Host) Worktree(root string, repo *host.Repo) host.Worktree {
	w := &worktree{root: root, files: fileindex.New(root), listed: make(chan struct{}), indexed: make(chan struct{})}
	if repo != nil {
		w.repo = &git.Repo{Root: repo.Root, GitDir: repo.GitDir, CommonDir: repo.CommonDir}
	}
	w.ctx, w.cancel = context.WithCancel(context.Background())
	return w
}

// Close implements host.Worktree.
func (w *worktree) Close() error {
	w.cancel()
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.symbols != nil {
		w.symbols.Close()
	}
	return nil
}

// Files implements host.Worktree.
func (w *worktree) Files() *fileindex.Snapshot { return w.files.Snapshot() }

// Watch implements host.Worktree. The changes wait for the watches to be
// in place, so that what the caller reads on Started misses nothing
// changing after.
func (w *worktree) Watch(ctx context.Context, emit func(host.Change)) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	stop := context.AfterFunc(w.ctx, cancel)
	defer stop()
	cur := &watch{ctx: ctx, cancel: cancel, done: make(chan struct{}), changes: make(chan host.Change, 16)}
	defer close(cur.done)

	// A watch given up before it started leaves the one running alone:
	// whoever starts two can order them by ending the first's context.
	w.mu.Lock()
	if err := ctx.Err(); err != nil {
		w.mu.Unlock()
		return err
	}
	prev := w.watch
	w.watch = cur
	indexed := w.symbols != nil && isClosed(w.indexed)
	w.mu.Unlock()
	defer func() {
		w.mu.Lock()
		if w.watch == cur {
			w.watch = nil
		}
		w.mu.Unlock()
	}()
	if prev != nil {
		prev.cancel()
		<-prev.done
	}

	roots := []string{w.root}
	if w.repo != nil {
		roots = w.repo.WatchRoots()
	}
	watchers := make([]*mygo.FileWatcher, len(roots))
	var starting sync.WaitGroup
	for i, root := range roots {
		starting.Go(func() {
			opts := mygo.FileWatchOptions{Recursive: true, HintsOnly: true}
			if repo := w.repo; repo != nil {
				opts.Ignore = func(rel string, isDir bool) bool {
					return isDir && repo.IgnoreWatch(filepath.Join(root, filepath.FromSlash(rel)))
				}
			}
			fw, err := mygo.WatchFiles(ctx, root, opts)
			if err != nil {
				if ctx.Err() == nil {
					log.Printf("watch %s: %v", root, err)
				}
				return
			}
			watchers[i] = fw
		})
	}
	starting.Wait()
	if err := ctx.Err(); err != nil {
		return err
	}
	emit(host.Change{Started: true, Stale: slices.Contains(watchers, nil), Indexed: indexed})
	for i, fw := range watchers {
		if fw != nil {
			go w.follow(cur, roots[i], fw)
		}
	}
	w.rescan(".")
	for {
		select {
		case c := <-cur.changes:
			emit(c)
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

func isClosed(ch <-chan struct{}) bool {
	select {
	case <-ch:
		return true
	default:
		return false
	}
}

// tell gives the watch running a change, waiting for it to take it.
func (w *worktree) tell(c host.Change) {
	w.mu.Lock()
	cur := w.watch
	w.mu.Unlock()
	if cur != nil {
		cur.tell(c)
	}
}

func (cur *watch) tell(c host.Change) {
	select {
	case cur.changes <- c:
	case <-cur.ctx.Done():
	}
}

// follow passes the hints of the watcher of root on to the watch, and
// lists again the directories of the worktree they name. The main
// worktree's Git directory is inside it, but is no part of its files.
func (w *worktree) follow(cur *watch, root string, fw *mygo.FileWatcher) {
	for {
		evs, err := fw.Next(cur.ctx)
		if err != nil {
			if cur.ctx.Err() == nil {
				log.Printf("watch %s: %v", root, err)
				cur.tell(host.Change{Stale: true})
			}
			return
		}
		var c host.Change
		for _, ev := range evs {
			dir := filepath.Join(root, filepath.FromSlash(ev.Path))
			if repo := w.repo; repo != nil && (within(repo.GitDir, dir) || within(repo.CommonDir, dir)) {
				c.Git = true
				if dir == repo.CommonDir || dir == filepath.Join(repo.CommonDir, "worktrees") {
					// A worktree added or removed.
					c.Worktrees = true
				}
				continue
			}
			if rel, err := filepath.Rel(w.root, dir); err == nil && within(w.root, dir) {
				c.Dirs = append(c.Dirs, filepath.ToSlash(rel))
			}
		}
		if len(c.Dirs) > 0 {
			slices.Sort(c.Dirs)
			c.Dirs = slices.Compact(c.Dirs)
			w.rescan(c.Dirs...)
		}
		cur.tell(c)
	}
}

// within reports whether path is dir or in it.
func within(dir, path string) bool {
	rel, err := filepath.Rel(dir, path)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// rescan lists the directories dirs of the worktree again, relative to
// its root, "." for all of it: one listing at a time, the directories
// asked for meanwhile in the next. The index of symbols reads the files
// under them again, and the watch hears of each listing.
func (w *worktree) rescan(dirs ...string) {
	w.mu.Lock()
	w.asked = w.asked || slices.Contains(dirs, ".")
	w.pending = append(w.pending, dirs...)
	if w.scanning {
		w.mu.Unlock()
		return
	}
	w.scanning = true
	w.mu.Unlock()
	go func() {
		for {
			w.mu.Lock()
			dirs := w.pending
			w.pending = nil
			if len(dirs) == 0 || w.ctx.Err() != nil {
				w.scanning = false
				w.mu.Unlock()
				return
			}
			w.mu.Unlock()
			old := w.files.Snapshot().Paths
			l, err := w.files.Rescan(w.ctx, dirs...)
			all := slices.Equal(l.Dirs, []string{"."})
			if all || err != nil && slices.Contains(dirs, ".") {
				w.listedOnce.Do(func() { close(w.listed) })
			}
			if err != nil {
				if w.ctx.Err() == nil {
					log.Printf("list %s: %v", w.root, err)
				}
				continue
			}
			w.reindex(l.Dirs, old)
			w.tell(host.Change{Listed: &l})
		}
	}()
}

// list starts the first listing of the whole worktree, for what reads the
// list before any watch started one.
func (w *worktree) list() {
	w.mu.Lock()
	asked := w.asked
	w.mu.Unlock()
	if !asked {
		w.rescan(".")
	}
}

// index returns the index of symbols, building it the first time from
// the first listing of the whole worktree: before that ends the list is
// partial, and the index would be built without the symbols of the files
// missing. Listings after it update the index (reindex). A listing that
// failed leaves the index with what it found.
func (w *worktree) index() *symbols.Index {
	w.list()
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.symbols != nil {
		return w.symbols
	}
	ix := symbols.NewIndex(0)
	w.symbols = ix
	go func() {
		select {
		case <-w.listed:
		case <-w.ctx.Done():
			return
		}
		for _, rel := range w.files.Snapshot().Paths {
			if symbols.Supported(rel) {
				ix.Update(filepath.Join(w.root, filepath.FromSlash(rel)))
			}
		}
		ix.Wait()
		close(w.indexed)
		w.tell(host.Change{Indexed: true})
	}()
	return ix
}

// reindex has the index of symbols read again the listed files under
// dirs, and those of old, the list before, which it drops if they left.
func (w *worktree) reindex(dirs, old []string) {
	w.mu.Lock()
	ix := w.symbols
	w.mu.Unlock()
	if ix == nil {
		return
	}
	under := func(rel string) bool {
		for _, d := range dirs {
			if d == "." || rel == d || strings.HasPrefix(rel, d+"/") {
				return true
			}
		}
		return false
	}
	for _, list := range [][]string{old, w.files.Snapshot().Paths} {
		for _, rel := range list {
			if under(rel) && symbols.Supported(rel) {
				ix.Update(filepath.Join(w.root, filepath.FromSlash(rel)))
			}
		}
	}
}

// Search implements host.Worktree.
func (w *worktree) Search(ctx context.Context, q search.Query, opts host.SearchOptions, emit func(search.FileMatches)) (search.Summary, error) {
	m, err := search.Compile(q)
	if err != nil {
		return search.Summary{}, err
	}
	w.list()
	select {
	case <-w.listed:
	case <-ctx.Done():
		return search.Summary{}, ctx.Err()
	case <-time.After(5 * time.Second):
		// What the list holds by now.
	}
	paths := w.files.Snapshot().Paths
	if len(opts.Skip) > 0 {
		skip := make(map[string]struct{}, len(opts.Skip))
		for _, p := range opts.Skip {
			skip[p] = struct{}{}
		}
		kept := make([]string, 0, len(paths))
		for _, p := range paths {
			if _, ok := skip[p]; !ok {
				kept = append(kept, p)
			}
		}
		paths = kept
	}
	return m.Search(ctx, search.Options{
		Root: w.root, Paths: paths,
		Include: opts.Include, Exclude: opts.Exclude,
		MaxResults: opts.MaxResults,
	}, emit)
}

// Symbols implements host.Worktree.
func (w *worktree) Symbols(ctx context.Context, query string, limit int) ([]host.Symbol, bool, error) {
	ix := w.index()
	indexed := isClosed(w.indexed)
	syms := slices.Collect(ix.Symbols())
	res := fuzzy.Rank(ctx, fuzzy.PrepareQuery(query), syms, func(sym symbols.WorkspaceSymbol) fuzzy.Item {
		return fuzzy.Item{Label: sym.Name}
	}, limit)
	if err := ctx.Err(); err != nil {
		return nil, false, err
	}
	out := make([]host.Symbol, len(res))
	for i, r := range res {
		out[i] = host.Symbol{WorkspaceSymbol: syms[r.Index], Matches: r.LabelMatches}
	}
	return out, indexed, nil
}

// Definition implements host.Worktree.
func (w *worktree) Definition(ctx context.Context, path, name string, open map[string]symbols.Outline) ([]host.Definition, error) {
	ix := w.index()
	select {
	case <-w.indexed:
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-w.ctx.Done():
		return nil, errors.New("worktree closed")
	}
	defs := ix.Definition(path, name, open)
	out := make([]host.Definition, len(defs))
	files := map[string][]string{}
	for i, def := range defs {
		out[i].WorkspaceSymbol = def
		if _, ok := open[def.Path]; ok || len(defs) == 1 {
			continue
		}
		lines, read := files[def.Path]
		if !read {
			data, _ := os.ReadFile(def.Path)
			lines = strings.Split(string(data), "\n")
			files[def.Path] = lines
		}
		if n := def.Pos.Line; n < len(lines) {
			out[i].Line = strings.TrimSuffix(lines[n], "\r")
		}
	}
	return out, nil
}
