package git

import (
	"context"
	"path/filepath"
	"strings"
)

// Worktree is one entry of "git worktree list".
type Worktree struct {
	// Path is the worktree's directory, with symlinks resolved when it
	// still exists.
	Path string
	// Head is the checked-out commit; "" when bare or on an unborn branch.
	Head string
	// Branch is the checked-out branch without "refs/heads/"; "" when
	// detached or bare.
	Branch   string
	Detached bool
	Bare     bool
	Locked   bool
	// LockReason is the reason given to "git worktree lock", if any.
	LockReason string
	// Prunable marks a worktree whose directory is gone.
	Prunable       bool
	PrunableReason string
}

// Worktrees lists the repository's worktrees, the main one first. It runs
// in CommonDir, so it works from a worktree whose directory is gone.
func (r *Repo) Worktrees(ctx context.Context) ([]Worktree, error) {
	out, err := run(ctx, r.CommonDir, command{args: []string{"worktree", "list", "--porcelain", "-z"}})
	if err != nil {
		return nil, err
	}
	return parseWorktrees(out), nil
}

// parseWorktrees parses NUL-terminated "key value" attributes; an empty
// attribute ends each worktree's record.
func parseWorktrees(out []byte) []Worktree {
	var list []Worktree
	var w *Worktree
	for field := range strings.SplitSeq(string(out), "\x00") {
		key, value, _ := strings.Cut(field, " ")
		if key == "worktree" {
			path := filepath.Clean(value)
			if resolved, err := filepath.EvalSymlinks(path); err == nil {
				path = resolved
			}
			list = append(list, Worktree{Path: path})
			w = &list[len(list)-1]
			continue
		}
		if w == nil {
			continue
		}
		switch key {
		case "":
			w = nil
		case "HEAD":
			if !isZeroOID(value) {
				w.Head = value
			}
		case "branch":
			w.Branch = strings.TrimPrefix(value, "refs/heads/")
		case "detached":
			w.Detached = true
		case "bare":
			w.Bare = true
		case "locked":
			w.Locked, w.LockReason = true, value
		case "prunable":
			w.Prunable, w.PrunableReason = true, value
		}
	}
	return list
}

// WatchRoots returns the directories whose changes can change Git state:
// the worktree, CommonDir, and GitDir unless CommonDir already contains it
// (as it does for a linked worktree). Watch them with IgnoreWatch.
func (r *Repo) WatchRoots() []string {
	roots := []string{r.Root, r.CommonDir}
	if _, inside := within(r.CommonDir, r.GitDir); !inside && r.GitDir != r.CommonDir {
		roots = append(roots, r.GitDir)
	}
	return roots
}

// IgnoreWatch reports whether changes under the directory at path (absolute)
// can be ignored by the watches of WatchRoots: the worktree's .git
// directory, watched as a root of its own, and inside Git metadata the
// objects, logs and hooks directories and other worktrees' directories under
// CommonDir/worktrees. Changes to CommonDir/worktrees itself still count:
// they add or remove worktrees.
func (r *Repo) IgnoreWatch(path string) bool {
	path = filepath.Clean(path)
	if path == filepath.Join(r.Root, ".git") {
		return true
	}
	for _, dir := range []string{r.GitDir, r.CommonDir} {
		rel, ok := within(dir, path)
		if !ok {
			continue
		}
		first, rest, _ := strings.Cut(rel, "/")
		switch first {
		case "objects", "logs", "hooks":
			return true
		case "worktrees":
			name, _, _ := strings.Cut(rest, "/")
			if dir == r.CommonDir && name != "" && filepath.Join(dir, "worktrees", name) != r.GitDir {
				return true
			}
		}
	}
	return false
}

// within returns path relative to dir, slash-separated, when path is
// strictly inside dir.
func within(dir, path string) (string, bool) {
	rel, err := filepath.Rel(dir, path)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", false
	}
	return filepath.ToSlash(rel), true
}
