// Package fileindex keeps the file list of a worktree in memory, shared by
// Quick Open and global search.
//
// In a Git work tree the list is what Git lists: tracked files that exist
// on disk plus untracked files that are not ignored, by .gitignore files,
// .git/info/exclude and core.excludesFile, exactly as Git applies them.
// Deleted tracked files are left out, as are paths Git doesn't descend
// into: submodules and nested repositories appear neither as entries (they
// are directories) nor with their contents. Outside Git the directory is
// walked without following symbolic links to directories; a repository
// found inside it lists its own files by its own rules, so a folder of
// several clones doesn't drag in their ignored build output.
//
// Updates are incremental: the file watcher reports only that something
// under a directory changed, and Rescan lists that subtree again and
// replaces its entries. Readers take an immutable Snapshot without locks.
package fileindex

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/legibet/kancode/internal/git"
)

// Snapshot is the file list at one moment. It is immutable.
type Snapshot struct {
	// Paths holds the files relative to the root, separated by slashes,
	// sorted by byte. It is shared and must not be modified.
	Paths []string
	// Ready is set once a scan of the whole worktree has completed;
	// before that Paths is incomplete.
	Ready bool
}

// Index is the file list of one worktree. Its methods are safe for
// concurrent use.
type Index struct {
	root  string
	snap  atomic.Pointer[Snapshot]
	ready chan struct{} // closed as the snapshot becomes Ready

	mu sync.Mutex
	// seq numbers scans in the order they start; running holds those not
	// yet finished.
	seq     uint64
	running map[uint64]bool
	// applied records the scans applied while an older one was still
	// running, which must not overwrite them with older listings.
	applied []scan
}

type scan struct {
	seq  uint64
	dirs []string
}

// Listing is the files under some directories of a worktree as they were
// listed at one moment.
type Listing struct {
	// Dirs are the directories listed, relative to the root and separated
	// by slashes, none inside another; "." alone for the whole worktree.
	Dirs []string
	// Paths are the files under them, as a Snapshot holds them.
	Paths []string
}

// New returns an empty index of the worktree at root. Call Rescan with no
// directories to fill it.
func New(root string) *Index {
	x := &Index{root: root, ready: make(chan struct{}), running: map[uint64]bool{}}
	x.snap.Store(&Snapshot{})
	return x
}

// Snapshot returns the current file list.
func (x *Index) Snapshot() *Snapshot { return x.snap.Load() }

// Ready returns a channel closed once a scan of the whole worktree has
// completed, when the snapshot becomes Ready.
func (x *Index) Ready() <-chan struct{} { return x.ready }

// Rescan lists the subtrees at dirs again (slash-separated paths relative
// to the root; "." or none for everything) and replaces their entries. It
// suits the watcher's hints, which say only that something under a
// directory changed. Scans may run concurrently: where two overlap, the
// one that started later wins, whichever finishes first. When ctx is done
// the scan stops and changes nothing. It returns what it listed.
func (x *Index) Rescan(ctx context.Context, dirs ...string) (Listing, error) {
	dirs, err := cleanDirs(dirs)
	if err != nil {
		return Listing{}, err
	}
	x.mu.Lock()
	x.seq++
	seq := x.seq
	x.running[seq] = true
	x.mu.Unlock()

	paths, err := x.list(ctx, dirs)

	x.mu.Lock()
	defer x.mu.Unlock()
	delete(x.running, seq)
	if err == nil {
		x.apply(seq, dirs, paths)
	}
	x.forget()
	return Listing{Dirs: dirs, Paths: paths}, err
}

// Apply replaces the entries under l's directories with its files, as the
// Rescan that returned l did to its index: an index given every listing
// of another's scans, in their order, holds the same list.
func (x *Index) Apply(l Listing) {
	x.mu.Lock()
	defer x.mu.Unlock()
	x.seq++
	x.apply(x.seq, l.Dirs, l.Paths)
	x.forget()
}

// cleanDirs cleans dirs and drops those inside others.
func cleanDirs(dirs []string) ([]string, error) {
	var cleaned []string
	for _, d := range dirs {
		d = path.Clean(filepath.ToSlash(d))
		if path.IsAbs(d) || d == ".." || strings.HasPrefix(d, "../") {
			return nil, fmt.Errorf("fileindex: %q is not inside the worktree", d)
		}
		if d == "." {
			return []string{"."}, nil
		}
		cleaned = append(cleaned, d)
	}
	if len(cleaned) == 0 {
		return []string{"."}, nil
	}
	slices.Sort(cleaned)
	cleaned = slices.Compact(cleaned)
	var out []string
	for _, d := range cleaned {
		if !slices.ContainsFunc(cleaned, func(o string) bool { return o != d && within(d, o) }) {
			out = append(out, d)
		}
	}
	return out, nil
}

// within reports whether path p is dir or inside it.
func within(p, dir string) bool {
	return dir == "." || p == dir || len(p) > len(dir) && p[len(dir)] == '/' && p[:len(dir)] == dir
}

// apply replaces the entries under dirs with paths, the result of scan
// seq, except where a scan that started later has been applied already.
func (x *Index) apply(seq uint64, dirs, paths []string) {
	var newer []string
	for _, s := range x.applied {
		if s.seq > seq {
			newer = append(newer, s.dirs...)
		}
	}
	// A directory inside a newer scan is stale here; a newer scan inside
	// one of ours keeps its entries.
	var live, keep []string
	for _, d := range dirs {
		if !slices.ContainsFunc(newer, func(n string) bool { return within(d, n) }) {
			live = append(live, d)
		}
	}
	if len(live) == 0 {
		return
	}
	for _, n := range newer {
		if slices.ContainsFunc(live, func(d string) bool { return within(n, d) }) {
			keep = append(keep, n)
		}
	}
	replaced := func(p string) bool {
		return slices.ContainsFunc(live, func(d string) bool { return within(p, d) }) &&
			!slices.ContainsFunc(keep, func(k string) bool { return within(p, k) })
	}

	// Merge the old entries that stay with the new ones; both are sorted.
	old := x.snap.Load()
	merged := make([]string, 0, len(old.Paths)+len(paths))
	for i, j := 0, 0; i < len(old.Paths) || j < len(paths); {
		switch {
		case i < len(old.Paths) && replaced(old.Paths[i]):
			i++
		case j < len(paths) && !replaced(paths[j]):
			j++
		case j == len(paths) || i < len(old.Paths) && old.Paths[i] < paths[j]:
			merged = append(merged, old.Paths[i])
			i++
		default:
			merged = append(merged, paths[j])
			j++
		}
	}
	ready := old.Ready || live[0] == "."
	x.snap.Store(&Snapshot{Paths: merged, Ready: ready})
	if ready && !old.Ready {
		close(x.ready)
	}
	x.applied = append(x.applied, scan{seq, live})
}

// forget drops the records of applied scans that no running scan is older
// than.
func (x *Index) forget() {
	if len(x.running) == 0 {
		x.applied = nil
		return
	}
	oldest := x.seq
	for s := range x.running {
		oldest = min(oldest, s)
	}
	x.applied = slices.DeleteFunc(x.applied, func(s scan) bool { return s.seq < oldest })
}

// list returns the sorted files under dirs.
func (x *Index) list(ctx context.Context, dirs []string) ([]string, error) {
	paths, err := gitFiles(ctx, x.root, ".", dirs)
	if errors.Is(err, errNotRepo) {
		paths, err = nil, nil
		for _, d := range dirs {
			if paths, err = walk(ctx, x.root, d, paths); err != nil {
				break
			}
		}
	}
	if err != nil {
		return nil, err
	}
	slices.Sort(paths)
	return compact(slices.Compact(paths)), nil
}

// compact copies paths into one string, so that the list costs one
// allocation instead of one per path, and keeps nothing else alive of what
// they were cut from.
func compact(paths []string) []string {
	n := 0
	for _, p := range paths {
		n += len(p)
	}
	var b strings.Builder
	b.Grow(n)
	for _, p := range paths {
		b.WriteString(p)
	}
	blob, off := b.String(), 0
	for i, p := range paths {
		paths[i] = blob[off : off+len(p)]
		off += len(p)
	}
	return paths
}

var errNotRepo = errors.New("not in a Git work tree")

// gitFiles lists the files Git considers part of the work tree in
// directory dir (relative to root), limited to the subtrees specs
// (relative to dir; "." for all), as paths relative to root. It returns
// errNotRepo when dir is not in a work tree or Git is missing.
func gitFiles(ctx context.Context, root, dir string, specs []string) ([]string, error) {
	// -t tags each entry, so that deleted (R) and skip-worktree (S) files
	// can be told apart; --stage gives the modes that mark submodules.
	args := []string{"ls-files", "-z", "-t", "--stage", "--cached", "--deleted", "--others", "--exclude-standard", "--"}
	for _, s := range specs {
		if s != "." {
			// Watcher paths are file names, not patterns.
			args = append(args, ":(literal)"+s)
		}
	}
	cmd := git.ReadCommand(ctx, filepath.Join(root, filepath.FromSlash(dir)), args...)
	out, err := cmd.Output()
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if errors.Is(err, exec.ErrNotFound) || !inWorkTree(ctx, cmd.Dir) {
			return nil, errNotRepo
		}
		if exit, ok := errors.AsType[*exec.ExitError](err); ok {
			err = fmt.Errorf("%w: %s", err, bytes.TrimSpace(exit.Stderr))
		}
		return nil, fmt.Errorf("git ls-files in %s: %w", cmd.Dir, err)
	}
	prefix := ""
	if dir != "." {
		prefix = dir + "/"
	}
	return parseLsFiles(string(out), root, prefix), nil
}

func inWorkTree(ctx context.Context, dir string) bool {
	cmd := git.ReadCommand(ctx, dir, "rev-parse", "--is-inside-work-tree")
	out, err := cmd.Output()
	return err == nil && strings.TrimSpace(string(out)) == "true"
}

// parseLsFiles reads the output of gitFiles' ls-files and returns the
// files, each prefixed with prefix.
func parseLsFiles(out, root, prefix string) []string {
	var paths []string
	var deleted map[string]bool
	for rec := range strings.SplitSeq(strings.TrimSuffix(out, "\x00"), "\x00") {
		// "? path" for untracked files, "T mode object stage\tpath" for
		// index entries.
		if len(rec) < 3 || rec[1] != ' ' {
			continue
		}
		tag, p, mode := rec[0], rec[2:], ""
		if tag != '?' {
			tab := strings.IndexByte(p, '\t')
			if tab < 0 {
				continue
			}
			mode, _, _ = strings.Cut(p[:tab], " ")
			p = p[tab+1:]
		}
		switch {
		case tag == '?' && strings.HasSuffix(p, "/"):
			// A nested repository, which Git doesn't descend into.
		case tag == 'R':
			if deleted == nil {
				deleted = map[string]bool{}
			}
			deleted[p] = true
		case mode == "160000":
			// A submodule.
		case tag == 'S' && !exists(root, prefix+p):
			// Skip-worktree: absent in a sparse checkout, but some use
			// the bit to keep local edits of files that are there.
		default:
			paths = append(paths, prefix+p)
		}
	}
	if deleted != nil {
		paths = slices.DeleteFunc(paths, func(p string) bool { return deleted[strings.TrimPrefix(p, prefix)] })
	}
	return paths
}

func exists(root, p string) bool {
	_, err := os.Lstat(filepath.Join(root, filepath.FromSlash(p)))
	return err == nil
}

// walk appends the files under dir to paths, for a worktree outside Git.
func walk(ctx context.Context, root, dir string, paths []string) ([]string, error) {
	// A directory in a nested repository is that repository's to list.
	for d := dir; d != "."; d = path.Dir(d) {
		if !exists(root, d+"/.git") {
			continue
		}
		files, err := gitFiles(ctx, root, d, []string{relativeTo(dir, d)})
		if !errors.Is(err, errNotRepo) {
			return append(paths, files...), err
		}
		break
	}
	return walkDir(ctx, root, dir, paths)
}

// relativeTo returns p relative to dir, which holds it.
func relativeTo(p, dir string) string {
	if p == dir {
		return "."
	}
	return p[len(dir)+1:]
}

func walkDir(ctx context.Context, root, dir string, paths []string) ([]string, error) {
	if err := ctx.Err(); err != nil {
		return paths, err
	}
	entries, err := os.ReadDir(filepath.Join(root, filepath.FromSlash(dir)))
	if err != nil {
		return paths, nil //nolint:nilerr // gone or unreadable: nothing to list
	}
	if dir != "." && slices.ContainsFunc(entries, func(e fs.DirEntry) bool { return e.Name() == ".git" }) {
		files, err := gitFiles(ctx, root, dir, nil)
		if !errors.Is(err, errNotRepo) {
			return append(paths, files...), err
		}
	}
	for _, e := range entries {
		if e.Name() == ".git" {
			continue
		}
		p := e.Name()
		if dir != "." {
			p = dir + "/" + p
		}
		switch t := e.Type(); {
		case t.IsDir():
			if paths, err = walkDir(ctx, root, p, paths); err != nil {
				return paths, err
			}
		case t.IsRegular() || t&fs.ModeSymlink != 0:
			// Like Git, list symbolic links without following them.
			// Sockets, pipes and devices are not files to open.
			paths = append(paths, p)
		}
	}
	return paths, nil
}
