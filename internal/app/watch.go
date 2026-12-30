package app

import (
	"context"
	"errors"
	"log"
	"slices"

	"github.com/legibet/kancode/internal/git"
	"github.com/legibet/kancode/internal/host"
)

// activate starts what a session shown does: watching its worktree and
// Git metadata, then reading its state again, since nothing was watched
// while it was hidden. The reads wait for the watches to be in place
// (host.Change.Started), so that nothing changing in between is missed.
// A session without a folder watches nothing: its files are checked as
// the window gets the focus.
func (sess *Session) activate() {
	if sess.wt == nil {
		return
	}
	ctx, cancel := context.WithCancel(sess.ctx)
	sess.stopWatch = cancel
	sess.watchStale.Set(false)
	wt, post := sess.wt, sess.win.native.Update
	m := sess.machine
	go func() {
		// A watch the connection to its machine ended starts again once
		// the machine is back, and with it the session reads all it
		// shows again (host.Change.Started).
		for m.online(ctx) == nil {
			err := wt.Watch(ctx, func(c host.Change) {
				post(func() {
					if ctx.Err() == nil {
						sess.changed(c)
					}
				})
			})
			if ctx.Err() != nil {
				return
			}
			if !errors.Is(err, host.ErrOffline) {
				// The watch ended by itself.
				log.Printf("watch %s: %v", sess.root, err)
				post(func() {
					if ctx.Err() == nil {
						sess.changed(host.Change{Stale: true})
					}
				})
				return
			}
		}
	}()
}

// reread reads everything the session shows again: its files, open
// documents and Git state. The worktree lists its files again by itself
// as its watch starts.
func (sess *Session) reread() {
	sess.tree.reloadAll()
	sess.machine.docs.CheckDir(sess.root)
	sess.refreshGit()
}

// rewatch starts the session's watch again and reads everything, as the
// user asks once a watch failed.
func (sess *Session) rewatch() {
	sess.deactivate()
	sess.activate()
}

// deactivate stops the session's watch as another session is shown.
func (sess *Session) deactivate() {
	if sess.stopWatch != nil {
		sess.stopWatch()
		sess.stopWatch = nil
	}
}

// close ends the session with its window: its watch, Git commands,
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
	sess.closeWorktree()
	for _, sh := range sess.shells.Peek() {
		sh.term.Close()
	}
}

// closeWorktree lets go of what scans the worktree on its machine, off
// the main thread, as that may wait for the machine.
func (sess *Session) closeWorktree() {
	if wt := sess.wt; wt != nil {
		go func() { _ = wt.Close() }()
	}
}

// changed handles what the worktree's watch tells: the file tree reads
// again the directories it shows in or under which something changed, the
// documents of the files there check them, and Git state is read again.
// A watch that failed marks the session's state stale, for the user to
// refresh by hand, and reads the list of worktrees again, as does a
// change to it: the worktree may be gone.
func (sess *Session) changed(c host.Change) {
	if c.Indexed {
		sess.symbolsIndexed()
	}
	if c.Stale {
		sess.watchStale.Set(true)
	}
	if c.Stale || c.Worktrees {
		sess.win.refreshWorktrees()
	}
	if c.Started {
		sess.reread()
		return
	}
	for _, rel := range c.Dirs {
		if rel == "." {
			rel = ""
		}
		dir := sess.abs(rel)
		sess.tree.reloadUnder(rel)
		sess.machine.docs.CheckDir(dir)
		sess.reloadImages(dir)
	}
	if c.Git || len(c.Dirs) > 0 {
		sess.refreshGit()
	}
}

// findRepo looks for a repository made in a plain directory since it
// opened, as by git init, for the session to adopt. Only one whose
// worktree is the directory itself: one made above it would move the
// project's root, as opening the folder again does.
func (sess *Session) findRepo() {
	if sess.root == "" {
		return
	}
	root, ctx, m := sess.root, sess.ctx, sess.machine
	go func() {
		repo, err := m.RepoAt(ctx, root)
		if err != nil || repo == nil {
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
func (sess *Session) adopt(repo *host.Repo) {
	w := sess.win
	// A repository another window shows stays that window's: the folder
	// became a worktree of it, and stays a plain directory here.
	if slices.ContainsFunc(w.machine.windows(), func(x *Window) bool { return x.commonDir == repo.CommonDir }) {
		return
	}
	w.app.state.moveProject(w.machine.key(w.root), w.machine.key(repo.CommonDir))
	w.commonDir = repo.CommonDir
	sess.repo = repo
	sess.hasRepo.Set(true)
	// What scans the worktree follows its repository's metadata from now
	// on, and lists its files as Git does.
	sess.deactivate()
	sess.closeWorktree()
	sess.wt = sess.machine.Worktree(sess.root, repo)
	sess.indexed = false
	sess.eachTab(sess.attachBase)
	sess.activate()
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
		// The comparison is read beside the status, not after it: the two
		// are one wait for a machine far away.
		var c *git.Comparison
		var cerr error
		compared := make(chan struct{})
		go func() {
			defer close(compared)
			if target != "" {
				c, cerr = repo.Compare(ctx, target)
			}
		}()
		st, err := repo.Status(ctx)
		<-compared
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
