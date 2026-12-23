package git

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func compare(t *testing.T, r *Repo, target string) *Comparison {
	t.Helper()
	c, err := r.Compare(t.Context(), target)
	if err != nil {
		t.Fatalf("Compare(%s): %v", target, err)
	}
	return c
}

func TestCompare(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r := newRepo(t)
	for _, name := range []string{"a", "b", "keep", "gone"} {
		writeFile(t, r.Root, name, name+"\n")
	}
	base := commitAll(t, r, "base")
	gitT(t, r.Root, "tag", "v0")
	gitT(t, r.Root, "switch", "-q", "-c", "feature")
	writeFile(t, r.Root, "a", "feature\n")
	feature := commitAll(t, r, "feature work")
	gitT(t, r.Root, "switch", "-q", "main")
	writeFile(t, r.Root, "b", "main\n")
	os.Remove(filepath.Join(r.Root, "gone"))
	head := commitAll(t, r, "main work")
	gitT(t, r.Root, "switch", "-q", "-c", "ahead")
	ahead := commitAll(t, r, "ahead of main")
	gitT(t, r.Root, "switch", "-q", "main")

	// Uncommitted: a staged change undone in the worktree, a staged
	// deletion of a file that is still on disk, an untracked file.
	writeFile(t, r.Root, "keep", "staged\n")
	gitT(t, r.Root, "add", "keep")
	writeFile(t, r.Root, "keep", "keep\n")
	gitT(t, r.Root, "rm", "-q", "--cached", "a")
	writeFile(t, r.Root, "new/file", "n\n")

	c := compare(t, r, "refs/heads/feature")
	want := Comparison{Target: "refs/heads/feature", TargetOID: feature, HeadOID: head, BaseOID: base}
	wantChanges := []Change{{Status: 'M', Path: "a"}, {Status: 'M', Path: "b"}, {Status: 'D', Path: "gone"}, {Status: 'A', Path: "new/file"}}
	if c.Target != want.Target || c.TargetOID != want.TargetOID || c.HeadOID != head || c.BaseOID != base || c.TargetAhead ||
		!slices.Equal(c.Changes, wantChanges) {
		t.Errorf("Compare(feature) =\n%+v\nwant\n%+v %+v", c, want, wantChanges)
	}

	// Tags and commits that are ancestors of HEAD are the base themselves.
	for _, target := range []string{"v0", base} {
		if c := compare(t, r, target); c.BaseOID != base || c.TargetAhead || !slices.Equal(c.Changes, wantChanges) {
			t.Errorf("Compare(%s) = %+v", target, c)
		}
	}

	// A target ahead of HEAD leaves only the uncommitted changes.
	c = compare(t, r, "ahead")
	uncommitted := []Change{{Status: 'M', Path: "a"}, {Status: 'A', Path: "new/file"}}
	if c.TargetOID != ahead || c.BaseOID != head || !c.TargetAhead || !slices.Equal(c.Changes, uncommitted) {
		t.Errorf("Compare(ahead) = %+v", c)
	}
	if c := compare(t, r, "HEAD"); c.TargetAhead || c.BaseOID != head || !slices.Equal(c.Changes, uncommitted) {
		t.Errorf("Compare(HEAD) = %+v", c)
	}

	if _, err := r.Compare(ctx, "no-such-branch"); !errors.Is(err, ErrUnknownTarget) {
		t.Errorf("Compare(unknown) error = %v", err)
	}
	if _, err := r.Compare(ctx, "--output=x"); !errors.Is(err, ErrUnknownTarget) {
		t.Errorf("Compare(option) error = %v", err)
	}
	tree := gitT(t, r.Root, "rev-parse", base+"^{tree}")
	orphan := gitT(t, r.Root, "commit-tree", "-m", "unrelated", tree)
	gitT(t, r.Root, "update-ref", "refs/heads/orphan", orphan)
	if _, err := r.Compare(ctx, "orphan"); !errors.Is(err, ErrNoMergeBase) {
		t.Errorf("Compare(orphan) error = %v", err)
	}
}

func TestCompareRenames(t *testing.T) {
	t.Parallel()
	r := newRepo(t)
	writeFile(t, r.Root, "old", "same content\nfor rename detection\n")
	base := commitAll(t, r, "base")
	gitT(t, r.Root, "mv", "old", "moved")
	commitAll(t, r, "rename")

	if c := compare(t, r, base); !slices.Equal(c.Changes, []Change{{Status: 'R', Path: "moved", OrigPath: "old"}}) {
		t.Errorf("committed rename = %+v", c.Changes)
	}
	// The source back on disk ends the rename.
	writeFile(t, r.Root, "old", "again\n")
	if c := compare(t, r, base); !slices.Equal(c.Changes, []Change{{Status: 'A', Path: "moved"}, {Status: 'M', Path: "old"}}) {
		t.Errorf("rename with source back = %+v", c.Changes)
	}
}

func TestCompareUnborn(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r := newRepo(t)
	writeFile(t, r.Root, "f", "x\n")
	if _, err := r.Compare(ctx, "main"); !errors.Is(err, ErrUnknownTarget) {
		t.Errorf("Compare in a repository without commits: %v", err)
	}
	if target, err := r.DefaultCompareTarget(ctx); target != "" || err != nil {
		t.Errorf("DefaultCompareTarget without commits = %q, %v", target, err)
	}
	main := commitAll(t, r, "init")

	// A new branch without commits: HEAD is the base, so only the
	// uncommitted files show, against an empty left side.
	gitT(t, r.Root, "switch", "-q", "--orphan", "fresh")
	writeFile(t, r.Root, "g", "y\n")
	gitT(t, r.Root, "add", "g")
	writeFile(t, r.Root, "h", "z\n")
	c := compare(t, r, "main")
	if c.TargetOID != main || c.HeadOID != "" || c.BaseOID != "" || c.TargetAhead ||
		!slices.Equal(c.Changes, []Change{{Status: 'A', Path: "g"}, {Status: 'A', Path: "h"}}) {
		t.Errorf("Compare on unborn branch = %+v", c)
	}
	if log, err := r.Log(ctx, "", 0, 10); log != nil || err != nil {
		t.Errorf("Log on unborn branch = %+v, %v", log, err)
	}
}

func TestDefaultCompareTarget(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r := newRepo(t)
	head := commitAll(t, r, "init")
	gitT(t, r.Root, "branch", "-m", "master")
	check := func(want string) {
		t.Helper()
		if got, err := r.DefaultCompareTarget(ctx); got != want || err != nil {
			t.Errorf("DefaultCompareTarget = %q, %v; want %q", got, err, want)
		}
	}
	check("refs/heads/master")
	gitT(t, r.Root, "branch", "main")
	check("refs/heads/main")
	gitT(t, r.Root, "update-ref", "refs/remotes/upstream/trunk", head)
	gitT(t, r.Root, "symbolic-ref", "refs/remotes/upstream/HEAD", "refs/remotes/upstream/trunk")
	check("refs/remotes/upstream/trunk")
	gitT(t, r.Root, "update-ref", "refs/remotes/origin/dev", head)
	gitT(t, r.Root, "symbolic-ref", "refs/remotes/origin/HEAD", "refs/remotes/origin/dev")
	check("refs/remotes/origin/dev")
	// A remote HEAD pointing at a deleted branch is skipped.
	gitT(t, r.Root, "update-ref", "-d", "refs/remotes/origin/dev")
	check("refs/remotes/upstream/trunk")
}

func TestHistory(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r := newRepo(t)
	writeFile(t, r.Root, "a", "content long enough\nto be detected as a rename\n")
	root := commitAll(t, r, "root")
	gitT(t, r.Root, "mv", "a", "b")
	renamed := commitAll(t, r, "rename a to b")
	gitT(t, r.Root, "switch", "-q", "-c", "side")
	writeFile(t, r.Root, "side", "s\n")
	side := commitAll(t, r, "side work")
	gitT(t, r.Root, "switch", "-q", "main")
	writeFile(t, r.Root, "main", "m\n")
	mainWork := commitAll(t, r, "main work")
	gitT(t, r.Root, "merge", "-q", "--no-edit", "side")
	merge := gitT(t, r.Root, "rev-parse", "HEAD")

	log, err := r.Log(ctx, merge, 0, 100)
	if err != nil {
		t.Fatal(err)
	}
	var oids []string
	for _, e := range log {
		oids = append(oids, e.OID)
	}
	if len(log) != 5 || log[0].OID != merge || log[4].OID != root || !slices.Contains(oids, side) {
		t.Fatalf("Log = %+v", log)
	}
	if m := log[0]; !slices.Equal(m.Parents, []string{mainWork, side}) || m.Author != "Test" || m.Email != "test@example.com" || m.Date.IsZero() {
		t.Errorf("merge entry = %+v", m)
	}
	if page, err := r.Log(ctx, merge, 1, 2); err != nil || len(page) != 2 || page[0].OID != log[1].OID || page[1].OID != log[2].OID {
		t.Errorf("Log(1, 2) = %+v, %v", page, err)
	}

	for oid, want := range map[string][]Change{
		root:    {{Status: 'A', Path: "a"}},
		renamed: {{Status: 'R', Path: "b", OrigPath: "a"}},
		merge:   {{Status: 'A', Path: "side"}}, // against the first parent only
	} {
		if got, err := r.CommitChanges(ctx, oid); err != nil || !slices.Equal(got, want) {
			t.Errorf("CommitChanges(%s) = %+v, %v; want %+v", oid, got, err, want)
		}
	}
}

func TestCommitBody(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r := newRepo(t)
	bare := commitAll(t, r, "Subject only")
	// The subject is the whole first paragraph, as %s joins it; the body
	// starts after the blank lines that end it, keeping its indentation.
	full := commitAll(t, r, "Subject\nwrapped\n\n    indented first line\n\nSecond paragraph.\n")
	log, err := r.Log(ctx, full, 0, 10)
	if err != nil || len(log) != 2 || log[0].Subject != "Subject wrapped" {
		t.Fatalf("Log = %+v, %v", log, err)
	}
	for oid, want := range map[string]string{
		bare: "",
		full: "    indented first line\n\nSecond paragraph.",
	} {
		if got, err := r.CommitBody(ctx, oid); err != nil || got != want {
			t.Errorf("CommitBody(%s) = %q, %v; want %q", oid, got, err, want)
		}
	}
}
