package git

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
)

var (
	// ErrUnknownTarget is returned by Compare when the target names no
	// commit, for example because the branch was deleted.
	ErrUnknownTarget = errors.New("git: comparison target not found")
	// ErrNoMergeBase is returned by Compare when the target and HEAD have
	// no common ancestor.
	ErrNoMergeBase = errors.New("git: no common ancestor with HEAD")
)

// Change is a changed path in a comparison or a commit.
type Change struct {
	// Status is git's letter: 'A' added, 'M' modified, 'D' deleted,
	// 'R' renamed or 'T' type changed (file, symlink, submodule).
	Status byte
	Path   string
	// OrigPath is the source path of a rename.
	OrigPath string
}

// Comparison is the net change from the merge base of a target and HEAD to
// the worktree.
type Comparison struct {
	// Target is the revision compared with, as given.
	Target string
	// TargetOID is the commit Target resolved to.
	TargetOID string
	// HeadOID is HEAD's commit; "" on an unborn branch.
	HeadOID string
	// BaseOID is the merge base of HEAD and the target, the left side of
	// every file. "" on an unborn branch: HEAD is the base and the left
	// side is empty.
	BaseOID string
	// TargetAhead reports that the target is ahead of HEAD (the base is
	// HEAD itself), so only uncommitted changes remain to show.
	TargetAhead bool
	// Changes are committed, staged, unstaged and untracked changes since
	// the base as one list, sorted by path. Changes undone in the worktree
	// do not appear; a staged deletion of a file that is back as an
	// untracked file is one modification.
	Changes []Change
}

// Compare compares the worktree with target, a branch, tag or commit, as of
// their merge base. It returns ErrUnknownTarget or ErrNoMergeBase when there
// is nothing to compare with.
func (r *Repo) Compare(ctx context.Context, target string) (*Comparison, error) {
	targetOID, err := r.resolve(ctx, target)
	if errors.Is(err, errNoSuchCommit) {
		return nil, fmt.Errorf("%w: %s", ErrUnknownTarget, target)
	}
	if err != nil {
		return nil, err
	}
	c := &Comparison{Target: target, TargetOID: targetOID}
	if c.HeadOID, err = r.headOID(ctx); err != nil {
		return nil, err
	}
	base := c.HeadOID
	if base == "" {
		if base, err = r.emptyTree(ctx); err != nil {
			return nil, err
		}
	} else {
		out, err := r.read(ctx, "merge-base", c.HeadOID, targetOID)
		if e, ok := errors.AsType[*Error](err); ok && e.ExitCode == 1 {
			return nil, fmt.Errorf("%w: %s", ErrNoMergeBase, target)
		}
		if err != nil {
			return nil, err
		}
		base = strings.TrimSpace(string(out))
		c.BaseOID = base
		c.TargetAhead = base == c.HeadOID && base != targetOID
	}
	if c.Changes, err = r.changesSince(ctx, base); err != nil {
		return nil, err
	}
	return c, nil
}

// changesSince lists the net change from the tree-ish base to the worktree,
// untracked files included.
func (r *Repo) changesSince(ctx context.Context, base string) ([]Change, error) {
	// Porcelain "git diff" rather than diff-index: it compares contents of
	// entries whose stat data is stale (as update-index --cacheinfo leaves
	// them) instead of reporting them modified.
	out, err := r.read(ctx, "diff", "--no-ext-diff", "--no-color", "--name-status", "-z", "-M", base, "--")
	if err != nil {
		return nil, err
	}
	changes, err := parseChanges(out)
	if err != nil {
		return nil, err
	}
	// git diff leaves out untracked files.
	out, err = r.read(ctx, "ls-files", "-z", "--others", "--exclude-standard")
	if err != nil {
		return nil, err
	}
	byPath := map[string]int{}
	bySource := map[string]int{}
	for i, c := range changes {
		byPath[c.Path] = i
		if c.Status == 'R' {
			bySource[c.OrigPath] = i
		}
	}
	for path := range strings.SplitSeq(strings.TrimSuffix(string(out), "\x00"), "\x00") {
		if path == "" {
			continue
		}
		if i, ok := byPath[path]; ok && changes[i].Status == 'D' {
			// Deleted from the index but back on disk: a modification.
			changes[i].Status = 'M'
			continue
		}
		if i, ok := bySource[path]; ok {
			// The rename's source is back on disk, so it is no rename:
			// the destination is new and the source modified.
			changes[i] = Change{Status: 'A', Path: changes[i].Path}
			changes = append(changes, Change{Status: 'M', Path: path})
			continue
		}
		changes = append(changes, Change{Status: 'A', Path: path})
	}
	slices.SortFunc(changes, func(a, b Change) int { return cmp.Compare(a.Path, b.Path) })
	return changes, nil
}

// emptyTree returns the id of the empty tree in the repository's hash
// algorithm. git knows it without the object being stored.
func (r *Repo) emptyTree(ctx context.Context) (string, error) {
	out, err := run(ctx, r.Root, command{args: []string{"hash-object", "-t", "tree", "--stdin"}, stdin: []byte{}})
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}

// parseChanges parses "--name-status -z" output.
func parseChanges(out []byte) ([]Change, error) {
	var changes []Change
	f := strings.Split(strings.TrimSuffix(string(out), "\x00"), "\x00")
	for i := 0; i < len(f); i++ {
		if f[i] == "" {
			continue
		}
		c := Change{Status: f[i][0]}
		n := 1
		if c.Status == 'R' || c.Status == 'C' {
			n = 2
		}
		if i+n >= len(f) {
			return nil, fmt.Errorf("git: unexpected name-status output %q", out)
		}
		if n == 2 {
			c.OrigPath = f[i+1]
		}
		c.Path = f[i+n]
		i += n
		changes = append(changes, c)
	}
	return changes, nil
}

// DefaultCompareTarget suggests the branch to compare with: the default
// branch of a remote (refs/remotes/<remote>/HEAD, origin's first), so a
// stale local branch is not used, then a local main or master. It returns
// the full ref name, or "" when there is no candidate.
func (r *Repo) DefaultCompareTarget(ctx context.Context) (string, error) {
	out, err := r.read(ctx, "for-each-ref", "--format=%(refname)%00%(symref)", "refs/remotes", "refs/heads")
	if err != nil {
		return "", err
	}
	exists := map[string]bool{}
	var remoteHeads []string // targets of refs/remotes/*/HEAD, in remote order
	for line := range strings.Lines(string(out)) {
		name, symref, _ := strings.Cut(strings.TrimSuffix(line, "\n"), "\x00")
		exists[name] = true
		if symref == "" {
			continue
		}
		remote, ok := strings.CutPrefix(name, "refs/remotes/")
		if !ok {
			continue
		}
		if remote, ok = strings.CutSuffix(remote, "/HEAD"); !ok {
			continue
		}
		if remote == "origin" {
			remoteHeads = slices.Insert(remoteHeads, 0, symref)
		} else {
			remoteHeads = append(remoteHeads, symref)
		}
	}
	for _, ref := range append(remoteHeads, "refs/heads/main", "refs/heads/master") {
		if exists[ref] {
			return ref, nil
		}
	}
	return "", nil
}
