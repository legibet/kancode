package git

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

func TestStatus(t *testing.T) {
	t.Parallel()
	globNames(t)
	r := newRepo(t)
	for _, name := range []string{"a*", "ab", "q?.txt", "sp ace.txt", "-dash", "ünï 中.txt", "old.txt", "keep"} {
		writeFile(t, r.Root, name, name+"\n")
	}
	head := commitAll(t, r, "init")

	writeFile(t, r.Root, "a*", "changed\n")
	writeFile(t, r.Root, "ab", "staged\n")
	gitT(t, r.Root, "add", "--", ":(literal)ab")
	writeFile(t, r.Root, "sp ace.txt", "staged\n")
	gitT(t, r.Root, "add", "--", ":(literal)sp ace.txt")
	writeFile(t, r.Root, "sp ace.txt", "and changed\n")
	gitT(t, r.Root, "mv", "old.txt", "new.txt")
	os.Remove(filepath.Join(r.Root, "-dash"))
	writeFile(t, r.Root, "ünï 中.txt", "changed\n")
	writeFile(t, r.Root, "dir/nested/u?.txt", "untracked\n")

	st := status(t, r)
	if st.Branch != (BranchState{OID: head, Name: "main"}) || st.Operation != OpNone {
		t.Fatalf("Branch = %+v, Operation = %q", st.Branch, st.Operation)
	}
	got := entries(st)
	if len(got) != 7 {
		t.Errorf("got %d entries, want 7: %+v", len(got), st.Entries)
	}
	for path, want := range map[string]string{
		"a*": ".M", "ab": "M.", "sp ace.txt": "MM", "-dash": ".D", "ünï 中.txt": ".M", "new.txt": "R.", "dir/nested/u?.txt": "??",
	} {
		if e, ok := got[path]; !ok || xy(e) != want {
			t.Errorf("%q: entry %+v, want %s", path, e, want)
		}
	}
	if e := got["new.txt"]; e.Kind != Renamed || e.OrigPath != "old.txt" || e.Score != "R100" || e.Index.Mode != ModeFile {
		t.Errorf("rename = %+v", e)
	}
	if e := got["ab"]; e.Head.IsZero() || e.Index.IsZero() || e.Head == e.Index || e.WorktreeMode != ModeFile || !e.Staged() || e.Unstaged() {
		t.Errorf("staged entry = %+v", e)
	}
	if e := got["-dash"]; e.WorktreeMode != "" || e.Index.IsZero() || e.Staged() || !e.Unstaged() {
		t.Errorf("deleted entry = %+v", e)
	}
	if e := got["dir/nested/u?.txt"]; e.Kind != Untracked || !e.Unstaged() {
		t.Errorf("untracked entry = %+v", e)
	}

	gitT(t, r.Root, "switch", "-q", "--detach")
	if st := status(t, r); st.Branch.Name != "" || st.Branch.OID != head {
		t.Errorf("detached Branch = %+v", st.Branch)
	}
}

// Ignored paths come as their rules match them: an ignored directory by
// itself, not its files; one holding tracked files by the ignored paths in
// it. They are no entries, which the Git panel lists.
func TestStatusIgnored(t *testing.T) {
	t.Parallel()
	r := newRepo(t)
	writeFile(t, r.Root, ".gitignore", "node_modules/\nbuild/\n*.log\n!keep.log\n")
	writeFile(t, r.Root, "build/sub/tracked.txt", "x\n")
	gitT(t, r.Root, "add", ".gitignore")
	gitT(t, r.Root, "add", "-f", "build/sub/tracked.txt")
	gitT(t, r.Root, "commit", "-q", "-m", "init")
	writeFile(t, r.Root, "node_modules/pkg/index.js", "")
	writeFile(t, r.Root, "build/sub/out.bin", "")
	writeFile(t, r.Root, "build/other/out.bin", "")
	writeFile(t, r.Root, "logs/a.log", "")
	writeFile(t, r.Root, "logs/keep.log", "")

	st := status(t, r)
	want := []string{"build/other/", "build/sub/out.bin", "logs/a.log", "node_modules/"}
	if got := slices.Sorted(slices.Values(st.Ignored)); !slices.Equal(got, want) {
		t.Errorf("Ignored = %q, want %q", got, want)
	}
	if got := entries(st); len(got) != 1 || got["logs/keep.log"].Kind != Untracked {
		t.Errorf("Entries = %+v, want logs/keep.log untracked only", st.Entries)
	}
}

// Status must not write the index: the watch would see it and refresh again.
func TestStatusLeavesIndexAlone(t *testing.T) {
	t.Parallel()
	r := newRepo(t)
	writeFile(t, r.Root, "f", "x\n")
	commitAll(t, r, "init")
	// Stale stat data makes a refreshing status rewrite the index.
	future := time.Now().Add(time.Hour)
	os.Chtimes(filepath.Join(r.Root, "f"), future, future)
	index := filepath.Join(r.GitDir, "index")
	before, _ := os.ReadFile(index)
	info, _ := os.Stat(index)
	status(t, r)
	after, _ := os.ReadFile(index)
	info2, _ := os.Stat(index)
	if !bytes.Equal(before, after) || !info.ModTime().Equal(info2.ModTime()) {
		t.Fatal("Status rewrote the index")
	}
}

func TestStatusUnborn(t *testing.T) {
	t.Parallel()
	r := newRepo(t)
	writeFile(t, r.Root, "a", "a\n")
	gitT(t, r.Root, "add", "a")
	st := status(t, r)
	if st.Branch != (BranchState{Name: "main"}) || !st.NoCommits {
		t.Errorf("Branch = %+v, NoCommits %v", st.Branch, st.NoCommits)
	}
	if e := entries(st)["a"]; xy(e) != "A." || !e.Head.IsZero() || e.Index.Mode != ModeFile {
		t.Errorf("entry = %+v", e)
	}
	// A branch without commits in a repository with history.
	commitAll(t, r, "init")
	gitT(t, r.Root, "switch", "-q", "--orphan", "fresh")
	if st := status(t, r); st.Branch != (BranchState{Name: "fresh"}) || st.NoCommits {
		t.Errorf("orphan: Branch = %+v, NoCommits %v", st.Branch, st.NoCommits)
	}
}

func TestConflicts(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r := newRepo(t)
	writeFile(t, r.Root, "f", "base\n")
	commitAll(t, r, "base")
	gitT(t, r.Root, "switch", "-q", "-c", "other")
	writeFile(t, r.Root, "f", "theirs\n")
	commitAll(t, r, "theirs")
	gitT(t, r.Root, "switch", "-q", "main")
	writeFile(t, r.Root, "f", "ours\n")
	commitAll(t, r, "ours")
	if _, err := run(ctx, r.Root, command{args: []string{"merge", "-q", "other"}, write: true}); err == nil {
		t.Fatal("merge succeeded, want a conflict")
	}

	st := status(t, r)
	e := entries(st)["f"]
	if st.Operation != OpMerge || e.Kind != Unmerged || xy(e) != "UU" || e.WorktreeMode != ModeFile {
		t.Fatalf("Operation = %q, entry = %+v", st.Operation, e)
	}
	for i, b := range e.Stages {
		if b.Mode != ModeFile {
			t.Errorf("stage %d = %+v", i+1, b)
		}
	}
	index, err := r.LookupIndex(ctx, "f")
	if err != nil || len(index) != 3 || index[0].Stage != 1 || index[2].Stage != 3 || index[1].Blob != e.Stages[1] {
		t.Errorf("LookupIndex = %+v, %v", index, err)
	}
	if _, err := r.ReadIndex(ctx, "f"); err == nil {
		t.Error("ReadIndex of an unmerged path succeeded")
	}

	gitT(t, r.Root, "merge", "--abort")
	if _, err := run(ctx, r.Root, command{args: []string{"rebase", "other"}, write: true}); err == nil {
		t.Fatal("rebase succeeded, want a conflict")
	}
	if op := status(t, r).Operation; op != OpRebase {
		t.Errorf("Operation = %q, want rebase", op)
	}
	gitT(t, r.Root, "rebase", "--abort")
	if _, err := run(ctx, r.Root, command{args: []string{"cherry-pick", "other"}, write: true}); err == nil {
		t.Fatal("cherry-pick succeeded, want a conflict")
	}
	if op := status(t, r).Operation; op != OpCherryPick {
		t.Errorf("Operation = %q, want cherry-pick", op)
	}
}

func TestStatusInLinkedWorktree(t *testing.T) {
	t.Parallel()
	r := newRepo(t)
	writeFile(t, r.Root, "f", "x\n")
	head := commitAll(t, r, "init")
	wt := filepath.Join(t.TempDir(), "wt")
	gitT(t, r.Root, "worktree", "add", "-q", "-b", "feature", wt)
	writeFile(t, wt, "f", "changed in wt\n")
	writeFile(t, wt, "new", "n\n")
	w, err := Open(t.Context(), wt)
	if err != nil {
		t.Fatal(err)
	}
	st := status(t, w)
	got := entries(st)
	if st.Branch.Name != "feature" || st.Branch.OID != head || xy(got["f"]) != ".M" || xy(got["new"]) != "??" || len(got) != 2 {
		t.Errorf("linked worktree status = %+v", st)
	}
	if main := status(t, r); len(main.Entries) != 0 || main.Branch.Name != "main" {
		t.Errorf("main worktree status = %+v", main)
	}
}

// TestStatusWithoutFSMonitor checks that status leaves fsmonitor off in
// a repository that turns it on: its cookies would make the file watch
// trigger status again, endlessly.
func TestStatusWithoutFSMonitor(t *testing.T) {
	t.Parallel()
	r := newRepo(t)
	gitT(t, r.Root, "config", "core.fsmonitor", "true")
	t.Cleanup(func() { exec.Command("git", "-C", r.Root, "fsmonitor--daemon", "stop").Run() })
	status(t, r)
	if _, err := os.Stat(filepath.Join(r.GitDir, "fsmonitor--daemon")); err == nil {
		t.Error("status started fsmonitor's daemon")
	}
}
