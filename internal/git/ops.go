package git

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
)

var (
	// ErrNothingStaged is returned by Commit when no change is staged.
	ErrNothingStaged = errors.New("git: nothing staged to commit")
	// ErrDetachedHead is returned by Push when HEAD is on no branch.
	ErrDetachedHead = errors.New("git: HEAD is detached")
	// ErrNoRemote is returned by Push when the repository has no remote.
	ErrNoRemote = errors.New("git: no remote configured")
)

// CheckedOutError is returned by Switch when the branch is checked out in
// another worktree; git refuses to check it out twice.
type CheckedOutError struct {
	Branch string
	// Worktree is the other worktree's path, symlinks resolved.
	Worktree string
}

func (e *CheckedOutError) Error() string {
	return fmt.Sprintf("git: branch %s is checked out in %s", e.Branch, e.Worktree)
}

// MultipleRemotesError is returned by Push for a branch without upstream
// when there are several remotes to choose from.
type MultipleRemotesError struct {
	Remotes []string
}

func (e *MultipleRemotesError) Error() string {
	return "git: choose a remote to push to: " + strings.Join(e.Remotes, ", ")
}

// Stage stages paths as they are in the worktree, including deletions
// ("git add -A").
func (r *Repo) Stage(ctx context.Context, paths []string) error {
	return r.pathsCommand(ctx, paths, "add", "-A")
}

// Unstage restores the index entries of paths from HEAD, or removes them on
// an unborn branch. For a rename pass both the path and OrigPath.
func (r *Repo) Unstage(ctx context.Context, paths []string) error {
	return r.pathsCommand(ctx, paths, "reset", "-q")
}

// Discard restores paths in the worktree from the index, file modes and
// types included. Untracked files are not touched; the caller moves them
// to the trash.
func (r *Repo) Discard(ctx context.Context, paths []string) error {
	return r.pathsCommand(ctx, paths, "restore")
}

func (r *Repo) pathsCommand(ctx context.Context, paths []string, args ...string) error {
	// Never run with no pathspec: "git reset" would then reset everything,
	// as would an empty path, which ":(literal)" makes the whole worktree.
	if len(paths) == 0 {
		return nil
	}
	if slices.Contains(paths, "") {
		return errors.New("git: empty path")
	}
	unlock, err := r.lock(ctx)
	if err != nil {
		return err
	}
	defer unlock()
	args = append(args, "--pathspec-from-file=-", "--pathspec-file-nul")
	_, err = r.write(ctx, command{args: args, stdin: pathspecFile(paths)})
	return err
}

// Commit commits the staged changes with message, running hooks, and
// returns the new commit id. shown is the status the user committed from:
// if HEAD, the branch or the staged changes (paths, modes, blobs) differ
// from it now, Commit returns ErrStale. A failing hook or commit is an
// *Error whose Output is git's and the hooks' output verbatim.
func (r *Repo) Commit(ctx context.Context, message string, shown *Status) (string, error) {
	unlock, err := r.lock(ctx)
	if err != nil {
		return "", err
	}
	defer unlock()
	out, err := r.read(ctx, "status", "--porcelain=v2", "-z", "--branch", "--untracked-files=no")
	if err != nil {
		return "", err
	}
	now, err := parseStatus(out)
	if err != nil {
		return "", err
	}
	if now.Branch.OID != shown.Branch.OID || now.Branch.Name != shown.Branch.Name {
		return "", fmt.Errorf("%w: HEAD moved", ErrStale)
	}
	staged := stagedChanges(now)
	if !slices.Equal(staged, stagedChanges(shown)) {
		return "", fmt.Errorf("%w: staged changes differ", ErrStale)
	}
	if len(staged) == 0 {
		return "", ErrNothingStaged
	}
	if _, err := r.write(ctx, command{args: []string{"commit", "--quiet", "--file=-"}, stdin: []byte(message), merged: true}); err != nil {
		return "", err
	}
	return r.headOID(ctx)
}

// stagedChange is what Commit compares of a staged entry.
type stagedChange struct {
	path, origPath string
	index          Blob
}

func stagedChanges(st *Status) []stagedChange {
	var list []stagedChange
	for _, e := range st.Entries {
		if e.Staged() {
			list = append(list, stagedChange{e.Path, e.OrigPath, e.Index})
		}
	}
	return list
}

// Ref is a branch, remote-tracking branch or tag.
type Ref struct {
	// Name is the full ref name, such as "refs/heads/main"; use it as a
	// revision to avoid ambiguity between a branch and a tag.
	Name string
	// OID is the commit the ref points at (annotated tags are peeled).
	OID string
	// Worktree is, for a local branch, the path of the worktree that has
	// it checked out, symlinks resolved; "" if none.
	Worktree string
}

// Short returns the name without "refs/heads/", "refs/remotes/" or
// "refs/tags/".
func (r Ref) Short() string {
	for _, prefix := range []string{"refs/heads/", "refs/remotes/", "refs/tags/"} {
		if short, ok := strings.CutPrefix(r.Name, prefix); ok {
			return short
		}
	}
	return r.Name
}

// Refs is every branch and tag, each list sorted by name.
type Refs struct {
	Branches []Ref
	Remotes  []Ref
	Tags     []Ref
}

// Refs lists local branches, remote-tracking branches (without symbolic
// refs such as origin/HEAD) and tags.
func (r *Repo) Refs(ctx context.Context) (*Refs, error) {
	out, err := r.read(ctx, "for-each-ref", "--format=%(refname)%00%(objectname)%00%(*objectname)%00%(symref)%00%(worktreepath)",
		"refs/heads", "refs/remotes", "refs/tags")
	if err != nil {
		return nil, err
	}
	refs := &Refs{}
	for line := range strings.Lines(string(out)) {
		f := strings.Split(strings.TrimSuffix(line, "\n"), "\x00")
		if len(f) != 5 || f[3] != "" {
			continue
		}
		ref := Ref{Name: f[0], OID: f[1]}
		if f[2] != "" {
			ref.OID = f[2]
		}
		if f[4] != "" {
			ref.Worktree = resolvePath(f[4])
		}
		switch {
		case strings.HasPrefix(ref.Name, "refs/heads/"):
			refs.Branches = append(refs.Branches, ref)
		case strings.HasPrefix(ref.Name, "refs/remotes/"):
			refs.Remotes = append(refs.Remotes, ref)
		default:
			refs.Tags = append(refs.Tags, ref)
		}
	}
	return refs, nil
}

// resolvePath cleans path and resolves its symlinks when it exists.
func resolvePath(path string) string {
	path = filepath.Clean(path)
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		return resolved
	}
	return path
}

// CreateBranch creates a branch at HEAD and switches to it.
func (r *Repo) CreateBranch(ctx context.Context, name string) error {
	if strings.HasPrefix(name, "-") {
		return fmt.Errorf("git: invalid branch name %q", name)
	}
	unlock, err := r.lock(ctx)
	if err != nil {
		return err
	}
	defer unlock()
	_, err = r.write(ctx, command{args: []string{"switch", "-c", name}, merged: true})
	return err
}

// Track creates a local branch tracking the remote-tracking branch
// remote, as "origin/feature", and switches to it: of the same name,
// "feature", which must not exist yet.
func (r *Repo) Track(ctx context.Context, remote string) error {
	if strings.HasPrefix(remote, "-") {
		return fmt.Errorf("git: invalid branch name %q", remote)
	}
	unlock, err := r.lock(ctx)
	if err != nil {
		return err
	}
	defer unlock()
	_, err = r.write(ctx, command{args: []string{"switch", "--track", remote}, merged: true})
	return err
}

// Switch switches to the local branch name with "git switch". A name that
// exists only on one remote creates a tracking branch, as git does. If the
// branch is checked out in another worktree it returns *CheckedOutError.
func (r *Repo) Switch(ctx context.Context, name string) error {
	if strings.HasPrefix(name, "-") {
		return fmt.Errorf("git: invalid branch name %q", name)
	}
	unlock, err := r.lock(ctx)
	if err != nil {
		return err
	}
	defer unlock()
	// Ask the refs where the branch is checked out rather than parse
	// git's localized refusal.
	ref := "refs/heads/" + name
	out, err := r.read(ctx, "for-each-ref", "--format=%(refname)%00%(worktreepath)", ref)
	if err != nil {
		return err
	}
	for line := range strings.Lines(string(out)) {
		refname, wt, _ := strings.Cut(strings.TrimSuffix(line, "\n"), "\x00")
		if refname == ref && wt != "" {
			if wt = resolvePath(wt); wt != r.Root {
				return &CheckedOutError{Branch: name, Worktree: wt}
			}
		}
	}
	_, err = r.write(ctx, command{args: []string{"switch", name}, merged: true})
	return err
}

// Remotes returns the names of the configured remotes.
func (r *Repo) Remotes(ctx context.Context) ([]string, error) {
	out, err := r.read(ctx, "remote")
	if err != nil {
		return nil, err
	}
	return strings.Fields(string(out)), nil
}

// Fetch fetches all remotes. It does not change the worktree, so it does
// not wait for other writes to it.
func (r *Repo) Fetch(ctx context.Context) error {
	_, err := r.write(ctx, command{args: []string{"fetch", "--all"}, merged: true})
	return err
}

// Pull fast-forwards the current branch to its upstream. Diverged history
// is git's error; merging or rebasing is left to the terminal.
func (r *Repo) Pull(ctx context.Context) error {
	unlock, err := r.lock(ctx)
	if err != nil {
		return err
	}
	defer unlock()
	return r.pull(ctx)
}

// pull fast-forwards the current branch; the caller holds the worktree
// lock.
func (r *Repo) pull(ctx context.Context) error {
	// --no-rebase keeps a pull.rebase setting from turning this into a
	// rebase; with --ff-only it can only fast-forward.
	_, err := r.write(ctx, command{args: []string{"pull", "--no-rebase", "--ff-only"}, merged: true})
	return err
}

// Sync pulls the current branch, then pushes it, as VS Code's Sync. It
// holds the worktree lock across both: a switch waiting to run can't
// come between them and have another branch pushed.
func (r *Repo) Sync(ctx context.Context) error {
	unlock, err := r.lock(ctx)
	if err != nil {
		return err
	}
	defer unlock()
	if err := r.pull(ctx); err != nil {
		return err
	}
	return r.Push(ctx, "")
}

// Push pushes the current branch. With remote "" a branch with an upstream
// is pushed as "git push" does; one without is pushed to the only remote
// and that becomes its upstream, or *MultipleRemotesError lists the
// remotes so the user can choose and call Push again with one. A non-empty
// remote pushes there and sets it as the upstream. Rejections and
// authentication failures are *Error with git's message.
// Like Fetch it does not wait for other writes to the worktree.
func (r *Repo) Push(ctx context.Context, remote string) error {
	out, err := r.read(ctx, "symbolic-ref", "-q", "HEAD")
	if e, ok := errors.AsType[*Error](err); ok && e.ExitCode == 1 {
		return ErrDetachedHead
	}
	if err != nil {
		return err
	}
	ref := strings.TrimSpace(string(out))
	if remote == "" {
		out, err := r.read(ctx, "for-each-ref", "--format=%(refname)%00%(upstream)", ref)
		if err != nil {
			return err
		}
		for line := range strings.Lines(string(out)) {
			refname, upstream, _ := strings.Cut(strings.TrimSuffix(line, "\n"), "\x00")
			if refname == ref && upstream != "" {
				_, err := r.write(ctx, command{args: []string{"push"}, merged: true})
				return err
			}
		}
		remotes, err := r.Remotes(ctx)
		if err != nil {
			return err
		}
		switch len(remotes) {
		case 0:
			return ErrNoRemote
		case 1:
			remote = remotes[0]
		default:
			return &MultipleRemotesError{Remotes: remotes}
		}
	}
	// A full refspec: a bare branch name is ambiguous when a tag shares it.
	_, err = r.write(ctx, command{args: []string{"push", "-u", remote, ref + ":" + ref}, merged: true})
	return err
}
