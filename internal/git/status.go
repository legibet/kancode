package git

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// Status is the state of the worktree as "git status" reports it.
type Status struct {
	Branch BranchState
	// NoCommits reports a repository without a single commit: HEAD is
	// unborn and no branch, remote branch or tag exists. A branch without
	// commits in a repository with history (an orphan) is not one.
	NoCommits bool
	// Operation is the merge, rebase or similar operation in progress.
	Operation Operation
	// Entries are the changed, unmerged and untracked paths, in git's
	// order.
	Entries []Entry
	// Ignored are the untracked paths that ignore rules match, in git's
	// order. A directory, which ends in a slash, stands for everything in
	// it, which is not listed. A directory holding tracked files is not
	// listed itself, only the ignored paths in it are.
	Ignored []string
}

// BranchState is the "# branch" header of "git status --porcelain=v2".
type BranchState struct {
	// OID is the commit HEAD points at; "" on an unborn branch.
	OID string
	// Name is the current branch; "" when HEAD is detached.
	Name string
	// Upstream is the configured upstream, such as "origin/main"; "" when
	// there is none.
	Upstream string
	// UpstreamGone means the upstream is configured but its ref does not
	// exist (deleted on the remote and pruned).
	UpstreamGone bool
	// Ahead and Behind count commits relative to the upstream.
	Ahead, Behind int
}

// Operation is an operation git has stopped in the middle of.
type Operation string

// Operations detected from markers in GitDir.
const (
	OpNone       Operation = ""
	OpMerge      Operation = "merge"
	OpRebase     Operation = "rebase"
	OpAm         Operation = "am"
	OpCherryPick Operation = "cherry-pick"
	OpRevert     Operation = "revert"
	OpBisect     Operation = "bisect"
)

// EntryKind is the kind of a status entry, named after its porcelain v2
// line type.
type EntryKind byte

// Entry kinds.
const (
	Changed   EntryKind = '1' // modified, added, deleted or type-changed
	Renamed   EntryKind = '2' // renamed or copied; OrigPath is the source
	Unmerged  EntryKind = 'u'
	Untracked EntryKind = '?'
)

// Entry is one path in Status.
type Entry struct {
	Kind EntryKind
	// X and Y are the index and worktree status letters: '.' unchanged,
	// 'M', 'T', 'A', 'D', 'R' or 'C'; '?' for both of an untracked file.
	// An unmerged entry has the conflict type, such as "UU", "AA" or "DU".
	X, Y byte
	Path string
	// OrigPath is the path in HEAD of a renamed or copied entry.
	OrigPath string
	// Score is the rename or copy similarity, such as "R100".
	Score string
	// Submodule is "N..." for a file, or "S" and three flags (commit
	// changed, tracked changes, untracked files) for a submodule.
	Submodule string
	// Head and Index are the path's entries in HEAD and in the index;
	// zero when absent. Unset for unmerged and untracked entries.
	Head, Index Blob
	// WorktreeMode is the file's mode in the worktree; "" when deleted.
	WorktreeMode string
	// Stages are the base, ours and theirs entries of an unmerged path;
	// zero when a side has none.
	Stages [3]Blob
}

// Staged reports whether the entry has changes between HEAD and the index.
func (e Entry) Staged() bool {
	return (e.Kind == Changed || e.Kind == Renamed) && e.X != '.'
}

// Unstaged reports whether the entry has changes between the index and
// the worktree, or is untracked.
func (e Entry) Unstaged() bool {
	return e.Kind == Untracked || (e.Kind == Changed || e.Kind == Renamed) && e.Y != '.'
}

// Status runs "git status" with every untracked file and ignored path
// listed, and on an unborn branch looks for any ref to tell whether the
// repository has commits at all. Ignored paths come as their rules match
// them ("--ignored=matching"): an ignored directory is not descended into,
// so a large one, as node_modules, costs nothing.
func (r *Repo) Status(ctx context.Context) (*Status, error) {
	out, err := r.read(ctx, "status", "--porcelain=v2", "-z", "--branch", "--untracked-files=all", "--ignored=matching")
	if err != nil {
		return nil, err
	}
	st, err := parseStatus(out)
	if err != nil {
		return nil, err
	}
	if st.Branch.OID == "" {
		refs, err := r.read(ctx, "for-each-ref", "--count=1", "--format=%(refname)", "refs/heads", "refs/remotes", "refs/tags")
		if err != nil {
			return nil, err
		}
		st.NoCommits = len(refs) == 0
	}
	st.Operation = r.operation()
	return st, nil
}

// operation reads the markers git leaves in GitDir while an operation is
// stopped. A rebase checks first: it can stop on a merge or a pick.
func (r *Repo) operation() Operation {
	exists := func(name string) bool {
		_, err := os.Stat(filepath.Join(r.GitDir, name))
		return err == nil
	}
	switch {
	case exists("rebase-merge"):
		return OpRebase
	case exists("rebase-apply/applying"):
		return OpAm
	case exists("rebase-apply"):
		return OpRebase
	case exists("MERGE_HEAD"):
		return OpMerge
	case exists("CHERRY_PICK_HEAD"):
		return OpCherryPick
	case exists("REVERT_HEAD"):
		return OpRevert
	case exists("BISECT_START"):
		return OpBisect
	}
	return OpNone
}

// parseStatus parses "git status --porcelain=v2 -z --branch", with or
// without untracked and ignored paths.
func parseStatus(out []byte) (*Status, error) {
	st := &Status{}
	upstreamAB := false
	fields := strings.Split(string(out), "\x00")
	for i := 0; i < len(fields); i++ {
		line := fields[i]
		if line == "" {
			continue
		}
		bad := fmt.Errorf("git status: unexpected line %q", line)
		switch line[0] {
		case '#':
			key, value, _ := strings.Cut(strings.TrimPrefix(line, "# "), " ")
			switch key {
			case "branch.oid":
				if value != "(initial)" {
					st.Branch.OID = value
				}
			case "branch.head":
				if value != "(detached)" {
					st.Branch.Name = value
				}
			case "branch.upstream":
				st.Branch.Upstream = value
			case "branch.ab":
				ahead, behind, _ := strings.Cut(value, " ")
				a, err1 := strconv.Atoi(strings.TrimPrefix(ahead, "+"))
				b, err2 := strconv.Atoi(strings.TrimPrefix(behind, "-"))
				if err1 != nil || err2 != nil {
					return nil, bad
				}
				st.Branch.Ahead, st.Branch.Behind, upstreamAB = a, b, true
			}
		case '1', '2':
			n := 9
			if line[0] == '2' {
				n = 10
			}
			f := strings.SplitN(line, " ", n)
			if len(f) != n || len(f[1]) != 2 {
				return nil, bad
			}
			e := Entry{
				Kind: EntryKind(line[0]), X: f[1][0], Y: f[1][1], Submodule: f[2],
				Head: blob(f[3], f[6]), Index: blob(f[4], f[7]), WorktreeMode: mode(f[5]),
				Path: f[n-1],
			}
			if e.Kind == Renamed {
				if i+1 >= len(fields) {
					return nil, bad
				}
				i++
				e.Score, e.OrigPath = f[8], fields[i]
			}
			st.Entries = append(st.Entries, e)
		case 'u':
			f := strings.SplitN(line, " ", 11)
			if len(f) != 11 || len(f[1]) != 2 {
				return nil, bad
			}
			st.Entries = append(st.Entries, Entry{
				Kind: Unmerged, X: f[1][0], Y: f[1][1], Submodule: f[2], WorktreeMode: mode(f[6]),
				Stages: [3]Blob{blob(f[3], f[7]), blob(f[4], f[8]), blob(f[5], f[9])},
				Path:   f[10],
			})
		case '?':
			st.Entries = append(st.Entries, Entry{Kind: Untracked, X: '?', Y: '?', Path: strings.TrimPrefix(line, "? ")})
		case '!':
			st.Ignored = append(st.Ignored, strings.TrimPrefix(line, "! "))
		default:
			return nil, bad
		}
	}
	st.Branch.UpstreamGone = st.Branch.Upstream != "" && !upstreamAB
	return st, nil
}

// mode maps git's "000000" (no entry) to "".
func mode(m string) string {
	if m == "000000" {
		return ""
	}
	return m
}

func blob(m, oid string) Blob {
	if m = mode(m); m == "" {
		return Blob{}
	}
	return Blob{Mode: m, OID: oid}
}
