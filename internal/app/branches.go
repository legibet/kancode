package app

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/legibet/kancode/internal/git"
)

// Branches: the status bar's branch lists the local and remote branches
// to switch to, and creates one at HEAD. A branch checked out in
// another worktree is that worktree's: choosing it shows its session.

// pickBranch lists the branches to switch to, after the way to create
// one; a name typed that no branch has is offered as a new branch.
func (sess *Session) pickBranch() {
	if sess.repo == nil {
		return
	}
	var refs *git.Refs
	var list func() // lists the latest query's rows
	reading := false
	sess.win.quick.pick(&quickMode{
		placeholder: "Select a branch to switch to, or type a name to create one",
		icon:        icGitBranch,
		items: func(query string, done func([]quickItem)) {
			list = func() {
				if refs == nil {
					done(nil)
					return
				}
				var items []quickItem
				exists := false
				var branches []quickItem
				for _, r := range refs.Branches {
					name := r.Short()
					exists = exists || name == query
					desc := ""
					switch {
					case r.Worktree == sess.root:
						desc = "current"
					case r.Worktree != "":
						desc = "in worktree " + sess.machine.paths.Base(r.Worktree)
					}
					wt := r.Worktree
					branches = append(branches, quickItem{key: r.Name, label: name, desc: desc, icon: icGitBranch,
						accept: func() { sess.switchBranch(name, wt) }})
				}
				for _, r := range refs.Remotes {
					// origin/feature checks out a local feature tracking it,
					// unless there is one, which the list shows instead.
					name := r.Short()
					if slices.ContainsFunc(refs.Branches, func(b git.Ref) bool { return b.Short() == name[strings.IndexByte(name, '/')+1:] }) {
						continue
					}
					branches = append(branches, quickItem{key: r.Name, label: name, desc: "remote", icon: icGitBranch,
						accept: func() { sess.track(name) }})
				}
				if query != "" && !exists && !strings.ContainsAny(query, " ~^:?*[\\") {
					name := query
					items = append(items, quickItem{key: "create:" + name, label: fmt.Sprintf("Create Branch “%s”", name),
						desc: "from HEAD", icon: icPlus, accept: func() { sess.createBranch(name) }})
				} else if query == "" {
					items = append(items, quickItem{key: "create", label: "Create New Branch…", icon: icPlus,
						accept: sess.askBranchName})
				}
				done(append(items, rankItems(query, branches)...))
			}
			if refs != nil {
				list()
				return
			}
			if reading {
				return // the read under way lists them
			}
			reading = true
			go func() {
				r, err := sess.repo.Refs(sess.ctx)
				sess.win.native.Update(func() {
					reading = false
					if err == nil {
						refs = r
					}
					list()
				})
			}()
		},
	})
}

// askBranchName asks for the name of a branch to create at HEAD.
func (sess *Session) askBranchName() {
	sess.win.quick.pick(&quickMode{
		placeholder: "Name the new branch",
		icon:        icPlus,
		items: func(query string, done func([]quickItem)) {
			if query == "" {
				done(nil)
				return
			}
			done([]quickItem{{key: "create", label: fmt.Sprintf("Create Branch “%s” from HEAD", query), icon: icPlus,
				accept: func() { sess.createBranch(query) }}})
		},
	})
}

func (sess *Session) createBranch(name string) {
	sess.gitWrite("Creating "+name+"…", func(ctx context.Context) error { return sess.repo.CreateBranch(ctx, name) }, nil)
}

// track checks out a local branch tracking the remote one.
func (sess *Session) track(remote string) {
	sess.gitWrite("Switching to "+remote+"…", func(ctx context.Context) error { return sess.repo.Track(ctx, remote) }, nil)
}

// switchBranch switches the worktree to a branch; one checked out in
// another worktree shows that worktree's session instead, as Git won't
// check a branch out twice.
func (sess *Session) switchBranch(name, worktree string) {
	switch worktree {
	case sess.root:
		return
	case "":
		sess.gitWrite("Switching to "+name+"…", func(ctx context.Context) error { return sess.repo.Switch(ctx, name) }, nil)
	default:
		sess.win.switchTo(worktree, nil)
	}
}

func init() {
	inRepo := func(w *Window) bool { return w.gitSession() != nil }
	register(
		&command{id: "git.checkout", category: "Git", title: "Checkout to…", enabled: inRepo,
			run: func(w *Window) { w.session.Peek().pickBranch() }},
		&command{id: "git.branch", category: "Git", title: "Create Branch…", enabled: inRepo,
			run: func(w *Window) { w.session.Peek().askBranchName() }},
	)
}
