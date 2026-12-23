package git

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestStageUnstageDiscardLiteralPaths(t *testing.T) {
	t.Parallel()
	globNames(t)
	ctx := t.Context()
	r := newRepo(t)
	names := []string{"a*", "ab", "q?.txt", "qx.txt", "sp ace.txt", "-dash", "ünï 中.txt"}
	for _, name := range names {
		writeFile(t, r.Root, name, "old\n")
	}
	commitAll(t, r, "init")
	for _, name := range names {
		writeFile(t, r.Root, name, "new\n")
	}

	check := func(step string, want map[string]string) {
		t.Helper()
		got := entries(status(t, r))
		for path, w := range want {
			if xy(got[path]) != w {
				t.Errorf("%s: %q is %s, want %s", step, path, xy(got[path]), w)
			}
		}
	}
	if err := r.Stage(ctx, []string{"a*", "q?.txt"}); err != nil {
		t.Fatal(err)
	}
	check("stage a*", map[string]string{"a*": "M.", "ab": ".M", "q?.txt": "M.", "qx.txt": ".M"})

	if err := r.Stage(ctx, []string{"ab", "sp ace.txt", "-dash", "ünï 中.txt"}); err != nil {
		t.Fatal(err)
	}
	if err := r.Unstage(ctx, []string{"a*"}); err != nil {
		t.Fatal(err)
	}
	check("unstage a*", map[string]string{"a*": ".M", "ab": "M.", "-dash": "M.", "ünï 中.txt": "M."})

	if err := r.Discard(ctx, []string{"a*", "q?.txt"}); err != nil {
		t.Fatal(err)
	}
	if readFile(t, r.Root, "a*") != "old\n" || readFile(t, r.Root, "ab") != "new\n" || readFile(t, r.Root, "qx.txt") != "new\n" {
		t.Error("Discard(a*) touched other files")
	}
	// q?.txt was staged: discarding restores the staged version.
	if readFile(t, r.Root, "q?.txt") != "new\n" {
		t.Error("Discard(q?.txt) did not restore the index version")
	}
	if err := r.Unstage(ctx, nil); err != nil {
		t.Fatal(err)
	}
	check("unstage nothing", map[string]string{"ab": "M."})

	// A rename unstages with both its paths.
	gitT(t, r.Root, "mv", "qx.txt", "renamed.txt")
	if err := r.Unstage(ctx, []string{"renamed.txt", "qx.txt"}); err != nil {
		t.Fatal(err)
	}
	check("unstage rename", map[string]string{"renamed.txt": "??", "qx.txt": ".D"})
}

func TestUnbornUnstageAndCommit(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r := newRepo(t)
	writeFile(t, r.Root, "a", "a\n")
	writeFile(t, r.Root, "b", "b\n")
	if err := r.Stage(ctx, []string{"a", "b"}); err != nil {
		t.Fatal(err)
	}
	if err := r.Unstage(ctx, []string{"b"}); err != nil {
		t.Fatal(err)
	}
	st := status(t, r)
	if got := entries(st); xy(got["a"]) != "A." || xy(got["b"]) != "??" {
		t.Fatalf("after unstage on unborn branch: %+v", st.Entries)
	}
	oid, err := r.Commit(ctx, "first", st)
	if err != nil {
		t.Fatal(err)
	}
	if head := gitT(t, r.Root, "rev-parse", "HEAD"); oid != head {
		t.Errorf("Commit = %s, HEAD = %s", oid, head)
	}
	if log, err := r.Log(ctx, oid, 0, 10); err != nil || len(log) != 1 || len(log[0].Parents) != 0 {
		t.Errorf("Log = %+v, %v", log, err)
	}
}

func TestCommitValidation(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r := newRepo(t)
	writeFile(t, r.Root, "a", "a\n")
	writeFile(t, r.Root, "b", "b\n")
	commitAll(t, r, "init")

	if _, err := r.Commit(ctx, "empty", status(t, r)); !errors.Is(err, ErrNothingStaged) {
		t.Errorf("Commit with nothing staged: %v, want ErrNothingStaged", err)
	}

	writeFile(t, r.Root, "a", "a2\n")
	r.Stage(ctx, []string{"a"})
	shown := status(t, r)
	// Something else gets staged after the panel showed the status.
	writeFile(t, r.Root, "b", "b2\n")
	gitT(t, r.Root, "add", "b")
	if _, err := r.Commit(ctx, "stale", shown); !errors.Is(err, ErrStale) {
		t.Errorf("Commit with stale index: %v, want ErrStale", err)
	}
	// The same file staged again with other content.
	gitT(t, r.Root, "reset", "-q", "b")
	writeFile(t, r.Root, "a", "a3\n")
	gitT(t, r.Root, "add", "a")
	if _, err := r.Commit(ctx, "stale", shown); !errors.Is(err, ErrStale) {
		t.Errorf("Commit with restaged file: %v, want ErrStale", err)
	}

	shown = status(t, r)
	gitT(t, r.Root, "switch", "-q", "-c", "elsewhere")
	if _, err := r.Commit(ctx, "stale", shown); !errors.Is(err, ErrStale) {
		t.Errorf("Commit after a branch switch: %v, want ErrStale", err)
	}
	shown = status(t, r)
	gitT(t, r.Root, "commit", "-q", "--allow-empty", "-m", "moved")
	if _, err := r.Commit(ctx, "stale", shown); !errors.Is(err, ErrStale) {
		t.Errorf("Commit after HEAD moved: %v, want ErrStale", err)
	}

	writeFile(t, r.Root, "b", "b3\n")
	r.Stage(ctx, []string{"b"})
	message := "Subject line\n\nBody with # not a comment\n"
	oid, err := r.Commit(ctx, message, status(t, r))
	if err != nil {
		t.Fatal(err)
	}
	if got := gitT(t, r.Root, "log", "-1", "--format=%B", oid); got != strings.TrimSpace(message) {
		t.Errorf("message = %q", got)
	}
	if st := status(t, r); len(st.Entries) != 0 {
		t.Errorf("after commit: %+v", st.Entries)
	}
}

func TestCommitHookFailure(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r := newRepo(t)
	writeFile(t, r.Root, "a", "a\n")
	commitAll(t, r, "init")
	hook := "#!/bin/sh\necho 'lint: stdout line'\necho 'lint: bad file a' >&2\nexit 3\n"
	if err := os.WriteFile(filepath.Join(r.GitDir, "hooks", "pre-commit"), []byte(hook), 0o755); err != nil {
		t.Fatal(err)
	}
	writeFile(t, r.Root, "a", "a2\n")
	r.Stage(ctx, []string{"a"})
	_, err := r.Commit(ctx, "blocked", status(t, r))
	gitErr, ok := errors.AsType[*Error](err)
	if !ok || gitErr.ExitCode == 0 || !strings.Contains(gitErr.Output, "lint: stdout line\nlint: bad file a\n") {
		t.Fatalf("Commit error = %#v, want the hook's output", err)
	}
	if xy(entries(status(t, r))["a"]) != "M." {
		t.Error("a failed commit lost the staged change")
	}
}

func TestBranches(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r := newRepo(t)
	writeFile(t, r.Root, "f", "x\n")
	head := commitAll(t, r, "init")
	gitT(t, r.Root, "tag", "light")
	gitT(t, r.Root, "tag", "-a", "-m", "annotated", "v1")
	gitT(t, r.Root, "update-ref", "refs/remotes/origin/main", head)
	gitT(t, r.Root, "symbolic-ref", "refs/remotes/origin/HEAD", "refs/remotes/origin/main")
	wt := filepath.Join(t.TempDir(), "wt")
	gitT(t, r.Root, "worktree", "add", "-q", "-b", "feature", wt)

	refs, err := r.Refs(ctx)
	if err != nil {
		t.Fatal(err)
	}
	want := Refs{
		Branches: []Ref{{Name: "refs/heads/feature", OID: head, Worktree: resolved(t, wt)}, {Name: "refs/heads/main", OID: head, Worktree: r.Root}},
		Remotes:  []Ref{{Name: "refs/remotes/origin/main", OID: head}},
		Tags:     []Ref{{Name: "refs/tags/light", OID: head}, {Name: "refs/tags/v1", OID: head}},
	}
	if !slices.Equal(refs.Branches, want.Branches) || !slices.Equal(refs.Remotes, want.Remotes) || !slices.Equal(refs.Tags, want.Tags) {
		t.Fatalf("Refs =\n%+v\nwant\n%+v", refs, want)
	}
	if s := refs.Remotes[0].Short(); s != "origin/main" {
		t.Errorf("Short = %q", s)
	}

	if err := r.CreateBranch(ctx, "topic"); err != nil {
		t.Fatal(err)
	}
	if b := status(t, r).Branch; b.Name != "topic" || b.OID != head {
		t.Errorf("after CreateBranch: %+v", b)
	}
	if err := r.Switch(ctx, "main"); err != nil {
		t.Fatal(err)
	}
	if b := status(t, r).Branch; b.Name != "main" {
		t.Errorf("after Switch: %+v", b)
	}
	err = r.Switch(ctx, "feature")
	if e, ok := errors.AsType[*CheckedOutError](err); !ok || e.Branch != "feature" || e.Worktree != resolved(t, wt) {
		t.Errorf("Switch to a branch checked out elsewhere: %v", err)
	}
	if err := r.Switch(ctx, "-q"); err == nil {
		t.Error("Switch accepted an option as a branch name")
	}
	if err := r.Switch(ctx, "no-such-branch"); !errors.As(err, new(*Error)) {
		t.Errorf("Switch to a missing branch: %v, want *Error", err)
	}

	// Of two remotes with the branch, the one asked for.
	for _, remote := range []string{"origin", "upstream"} {
		gitT(t, r.Root, "remote", "add", remote, "https://example.invalid/"+remote)
		gitT(t, r.Root, "update-ref", "refs/remotes/"+remote+"/shared", head)
	}
	if err := r.Track(ctx, "upstream/shared"); err != nil {
		t.Fatal(err)
	}
	if b := status(t, r).Branch; b.Name != "shared" || b.Upstream != "upstream/shared" {
		t.Errorf("after Track: %+v", b)
	}
}

func TestSync(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	base := t.TempDir()
	origin := filepath.Join(base, "origin.git")
	gitT(t, base, "init", "-q", "--bare", "-b", "main", origin)
	a := initRepo(t, mkdir(t, base, "a"))
	writeFile(t, a.Root, "f", "1\n")
	commitAll(t, a, "a1")
	gitT(t, a.Root, "remote", "add", "origin", origin)
	if err := a.Push(ctx, ""); err != nil {
		t.Fatal(err)
	}
	gitT(t, base, "clone", "-q", origin, "b")
	b := initRepo(t, filepath.Join(base, "b"))
	writeFile(t, b.Root, "g", "b1\n")
	commitAll(t, b, "b1")
	if err := b.Push(ctx, ""); err != nil {
		t.Fatal(err)
	}

	// Behind: Sync pulls.
	if err := a.Sync(ctx); err != nil {
		t.Fatal(err)
	}
	if readFile(t, a.Root, "g") != "b1\n" {
		t.Fatal("Sync didn't pull")
	}
	// Ahead: Sync pushes.
	writeFile(t, a.Root, "f", "2\n")
	commitAll(t, a, "a2")
	if err := a.Sync(ctx); err != nil {
		t.Fatal(err)
	}
	if got := strings.TrimSpace(gitT(t, origin, "log", "-1", "--format=%s", "main")); got != "a2" {
		t.Errorf("origin's main is at %q after Sync, want a2", got)
	}
}

func TestRemotes(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	base := t.TempDir()
	origin := filepath.Join(base, "origin.git")
	gitT(t, base, "init", "-q", "--bare", "-b", "main", origin)

	a := initRepo(t, mkdir(t, base, "a"))
	if err := a.Push(ctx, ""); !errors.Is(err, ErrNoRemote) {
		t.Errorf("Push without remotes: %v, want ErrNoRemote", err)
	}
	writeFile(t, a.Root, "f", "1\n")
	commitAll(t, a, "a1")
	gitT(t, a.Root, "remote", "add", "origin", origin)
	if err := a.Push(ctx, ""); err != nil {
		t.Fatal(err)
	}
	if b := status(t, a).Branch; b.Upstream != "origin/main" || b.Ahead != 0 || b.Behind != 0 {
		t.Fatalf("after first push: %+v", b)
	}

	gitT(t, base, "clone", "-q", origin, "b")
	b := initRepo(t, filepath.Join(base, "b"))
	writeFile(t, b.Root, "g", "b1\n")
	commitAll(t, b, "b1")
	if err := b.Push(ctx, ""); err != nil {
		t.Fatal(err)
	}

	if err := a.Fetch(ctx); err != nil {
		t.Fatal(err)
	}
	if st := status(t, a).Branch; st.Behind != 1 || st.Ahead != 0 {
		t.Fatalf("after fetch: %+v", st)
	}
	if err := a.Pull(ctx); err != nil {
		t.Fatal(err)
	}
	if st := status(t, a).Branch; st.Behind != 0 || readFile(t, a.Root, "g") != "b1\n" {
		t.Fatalf("after pull: %+v", st)
	}

	// Diverged: push is rejected and pull cannot fast-forward.
	writeFile(t, b.Root, "g", "b2\n")
	commitAll(t, b, "b2")
	b.Push(ctx, "")
	writeFile(t, a.Root, "f", "a2\n")
	commitAll(t, a, "a2")
	if err := a.Push(ctx, ""); !errors.As(err, new(*Error)) {
		t.Errorf("non-fast-forward push: %v, want *Error", err)
	}
	if err := a.Fetch(ctx); err != nil {
		t.Fatal(err)
	}
	if err := a.Pull(ctx); !errors.As(err, new(*Error)) {
		t.Errorf("diverged pull: %v, want *Error", err)
	}

	// A new branch with two remotes to choose from.
	backup := filepath.Join(base, "backup.git")
	gitT(t, base, "init", "-q", "--bare", backup)
	gitT(t, a.Root, "remote", "add", "backup", backup)
	gitT(t, a.Root, "switch", "-q", "-c", "topic")
	err := a.Push(ctx, "")
	if e, ok := errors.AsType[*MultipleRemotesError](err); !ok || !slices.Equal(e.Remotes, []string{"backup", "origin"}) {
		t.Fatalf("Push with two remotes: %v", err)
	}
	if err := a.Push(ctx, "backup"); err != nil {
		t.Fatal(err)
	}
	if st := status(t, a).Branch; st.Upstream != "backup/topic" || st.UpstreamGone {
		t.Errorf("after push to backup: %+v", st)
	}
	gitT(t, a.Root, "update-ref", "-d", "refs/remotes/backup/topic")
	if st := status(t, a).Branch; !st.UpstreamGone {
		t.Errorf("upstream ref deleted: %+v", st)
	}

	gitT(t, a.Root, "switch", "-q", "--detach")
	if err := a.Push(ctx, ""); !errors.Is(err, ErrDetachedHead) {
		t.Errorf("Push detached: %v, want ErrDetachedHead", err)
	}
}

func mkdir(t *testing.T, parent, name string) string {
	t.Helper()
	dir := filepath.Join(parent, name)
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	return dir
}
