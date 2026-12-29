package app

import (
	"cmp"
	"context"
	"errors"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/egoist/mygo"
	"github.com/legibet/kancode/internal/git"
)

// activate starts what a session shown does: watching its worktree and
// Git metadata, then reading its state again, since nothing was watched
// while it was hidden. The reads wait for the watches to start, so that
// nothing changing in between is missed. A session without a folder
// watches nothing: its files are checked as the window gets the focus.
func (sess *Session) activate() {
	if sess.root == "" {
		return
	}
	sess.deactivate()
	ctx, cancel := context.WithCancel(sess.ctx)
	sess.activeCtx = ctx
	sess.stopWatch = cancel
	sess.watchStale.Set(false)
	roots := []string{sess.root}
	if sess.repo != nil {
		roots = sess.repo.WatchRoots()
	}
	pending := len(roots)
	for _, root := range roots {
		sess.watch(ctx, root, func() {
			if pending--; pending == 0 && ctx.Err() == nil {
				sess.reread()
			}
		})
	}
}

// workCtx returns the context for background refresh work: the active
// session context when activated/deactivated, else sess.ctx.
func (sess *Session) workCtx() context.Context {
	if sess.activeCtx != nil {
		return sess.activeCtx
	}
	return sess.ctx
}

// reread reads everything the session shows again: its files, open
// documents and Git state.
func (sess *Session) reread() {
	sess.tree.reloadAll()
	sess.win.app.docs.CheckDir(sess.root)
	sess.rescanFiles(".")
	sess.refreshGit()
}

// rewatch starts the session's watches again and reads everything, as the
// user asks once a watch failed.
func (sess *Session) rewatch() {
	sess.deactivate()
	sess.activate()
}

// deactivate stops the session's watches and background refreshes as
// another session is shown.
func (sess *Session) deactivate() {
	if sess.stopWatch != nil {
		sess.stopWatch()
		sess.stopWatch = nil
	}
	sess.filesPending = nil
}

// close ends the session with its window: its watches, Git commands,
// terminals and tabs, which let go of their documents.
func (sess *Session) close() {
	sess.timeline.stopGit()
	sess.cancel()
	// Emptied, so that what finishes late, as a revert closing its tab,
	// finds no tab to let go of again.
	for _, g := range sess.groups.Peek() {
		for _, t := range g.tabs.Peek() {
			t.dispose()
		}
		g.tabs.Set(nil)
	}
	if sess.symbols != nil {
		sess.symbols.Close()
	}
	for _, sh := range sess.shells.Peek() {
		sh.term.Close()
	}
}

// watch follows the directory root for hints of change, which hints
// handles on the main thread, and runs started there once the watch is in
// place or failed. A watch that fails or ends marks the session's state
// stale, for the user to refresh by hand, and reads the list of worktrees
// again: the worktree may be gone.
func (sess *Session) watch(ctx context.Context, root string, started func()) {
	repo := sess.repo
	opts := mygo.FileWatchOptions{Recursive: true, HintsOnly: true}
	if repo != nil {
		opts.Ignore = func(rel string, isDir bool) bool {
			return isDir && repo.IgnoreWatch(filepath.Join(root, filepath.FromSlash(rel)))
		}
	}
	post := sess.win.native.Update
	go func() {
		fw, err := mygo.WatchFiles(ctx, root, opts)
		post(func() {
			if err != nil && ctx.Err() == nil {
				log.Printf("watch %s: %v", root, err)
				sess.watchStale.Set(true)
				sess.win.refreshWorktrees()
			}
			started()
		})
		if err != nil {
			return
		}
		for {
			evs, err := fw.Next(ctx)
			if err != nil {
				if ctx.Err() == nil && !errors.Is(err, context.Canceled) {
					log.Printf("watch %s: %v", root, err)
					post(func() {
						sess.watchStale.Set(true)
						sess.win.refreshWorktrees()
					})
				}
				return
			}
			dirs := make([]string, 0, len(evs))
			for _, ev := range evs {
				dirs = append(dirs, filepath.Join(root, filepath.FromSlash(ev.Path)))
			}
			post(func() {
				if ctx.Err() == nil {
					sess.hints(dirs)
				}
			})
		}
	}()
}

// hints handles directories in or under which something changed: the
// file tree reads those it shows again, and Git state is read again. A
// change to the list of worktrees reads that too.
func (sess *Session) hints(dirs []string) {
	var files []string
	for _, dir := range dirs {
		// The main worktree's Git directory is inside it, but is no part
		// of its files.
		if repo := sess.repo; repo != nil && (within(repo.GitDir, dir) || within(repo.CommonDir, dir)) {
			if isWorktreesDir(repo, dir) {
				sess.win.refreshWorktrees()
			}
			continue
		}
		if rel, ok := relWithin(sess.root, dir); ok {
			sess.tree.reload(rel)
			sess.win.app.docs.CheckDir(dir)
			sess.reloadImages(dir)
			files = append(files, cmp.Or(rel, "."))
		}
	}
	if len(files) > 0 {
		sess.rescanFiles(files...)
	}
	sess.refreshGit()
}

// isWorktreesDir reports whether a hint at dir may be a worktree added or
// removed: CommonDir/worktrees itself, or CommonDir as a whole.
func isWorktreesDir(repo *git.Repo, dir string) bool {
	return dir == repo.CommonDir || dir == filepath.Join(repo.CommonDir, "worktrees")
}

// relWithin returns path relative to dir with slashes, "" for dir itself,
// when path is dir or inside it.
func relWithin(dir, path string) (string, bool) {
	rel, err := filepath.Rel(dir, path)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", false
	}
	if rel == "." {
		return "", true
	}
	return filepath.ToSlash(rel), true
}

// findRepo looks for a repository made in a plain directory since it
// opened, as by git init, for the session to adopt. Only one whose
// worktree is the directory itself: one made above it would move the
// project's root, as opening the folder again does.
func (sess *Session) findRepo() {
	if sess.root == "" {
		return
	}
	root, ctx := sess.root, sess.ctx
	go func() {
		// Asked on every hint of change: a directory without a .git, as
		// most plain ones, has no git to run for.
		if _, err := os.Lstat(filepath.Join(root, ".git")); err != nil {
			return
		}
		if _, err := gitVersion(); err != nil {
			return
		}
		repo, err := git.Open(ctx, root)
		if err != nil || repo.Root != root {
			return
		}
		sess.win.native.Update(func() {
			if sess.repo == nil && ctx.Err() == nil {
				sess.adopt(repo)
			}
		})
	}()
}

// adopt makes the session's plain directory the worktree of repo, made in
// it since it opened. The session keeps its tabs and terminals, and
// watches and reads the repository from now on; its project is known by
// the repository, as had it opened so.
func (sess *Session) adopt(repo *git.Repo) {
	w := sess.win
	// A repository another window shows stays that window's: the folder
	// became a worktree of it, and stays a plain directory here.
	if slices.ContainsFunc(w.app.windows, func(x *Window) bool { return x.commonDir == repo.CommonDir }) {
		return
	}
	w.app.state.moveProject(w.root, repo.CommonDir)
	w.commonDir = repo.CommonDir
	sess.repo = repo
	sess.hasRepo.Set(true)
	sess.eachTab(sess.attachBase)
	sess.rewatch()
	w.refreshWorktrees()
}

// refreshGit reads the worktree's Git status, one read at a time: a
// refresh asked for during a read runs once it ends, so the last state
// shown is never older than the last change seen. A plain directory has
// none to read, and is looked at for a repository made in it instead.
func (sess *Session) refreshGit() {
	if sess.repo == nil {
		sess.findRepo()
		return
	}
	if sess.removed.Peek() {
		return
	}
	if sess.gitBusy {
		sess.gitAgain = true
		return
	}
	sess.gitBusy = true
	repo, ctx, target := sess.repo, sess.ctx, sess.compareTarget.Peek()
	go func() {
		st, err := repo.Status(ctx)
		var c *git.Comparison
		var cerr error
		if err == nil {
			c, cerr = compareRead(ctx, repo, target)
		}
		sess.win.native.Update(func() {
			sess.gitBusy = false
			switch {
			case err == nil:
				sess.status.Set(st)
				sess.gitErr.Set(nil)
				if target == sess.compareTarget.Peek() {
					sess.comparison.Set(c)
					sess.compareErr.Set(cerr)
				}
				sess.refreshDiffs(st)
				sess.refreshBases(st)
				sess.refreshHistory(st)
				sess.refreshTimelineGit(st)
			case ctx.Err() == nil:
				sess.gitErr.Set(err)
			}
			if sess.gitAgain {
				sess.gitAgain = false
				sess.refreshGit()
			}
		})
	}()
}

// branchName names what the worktree has checked out: its branch, or the
// commit of a detached HEAD.
func (sess *Session) branchName() string {
	st := sess.status.Get()
	switch {
	case sess.repo == nil || st == nil:
		return ""
	case st.Branch.Name != "":
		return st.Branch.Name
	case len(st.Branch.OID) >= 7:
		return st.Branch.OID[:7]
	}
	return "HEAD"
}
