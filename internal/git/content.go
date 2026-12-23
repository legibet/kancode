package git

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
)

// Mode values of Blob.Mode.
const (
	ModeFile       = "100644"
	ModeExecutable = "100755"
	ModeSymlink    = "120000"
	ModeSubmodule  = "160000"
)

// Blob is an entry of a tree or of the index: its mode and object id. The
// zero Blob means no entry.
type Blob struct {
	Mode string
	OID  string
}

// IsZero reports whether b means no entry.
func (b Blob) IsZero() bool { return b.Mode == "" }

// ErrPathNotFound is returned when a commit or the index has no file at a
// path: the file was added or deleted on the other side of a diff.
var ErrPathNotFound = errors.New("git: path not found")

// Content is one version of a file, ready to diff against the worktree.
type Content struct {
	Blob
	// Data is the file in working-tree form: line endings,
	// working-tree-encoding and ident as a checkout writes them. For a
	// symlink it is the link target, for a submodule the commit id. When
	// Filter is set it is the blob as stored, without the filter.
	// Detecting binary content is left to the caller.
	Data []byte
	// Filter is the path's filter attribute, such as "lfs". Such files are
	// not run through their filter and allow only whole-file operations,
	// as do symlinks and submodules.
	Filter string
}

// ReadCommit reads path as of rev, usually a commit id from Status,
// Comparison or Log. It returns ErrPathNotFound when rev has no file there.
func (r *Repo) ReadCommit(ctx context.Context, rev, path string) (*Content, error) {
	out, err := r.read(ctx, "ls-tree", "-z", "--end-of-options", rev, "--", literal(path))
	if err != nil {
		return nil, err
	}
	for record := range strings.SplitSeq(string(out), "\x00") {
		meta, p, _ := strings.Cut(record, "\t")
		f := strings.Fields(meta)
		if p != path || len(f) != 3 || f[1] == "tree" {
			continue
		}
		return r.readBlob(ctx, Blob{Mode: f[0], OID: f[2]}, path)
	}
	return nil, fmt.Errorf("%s:%s: %w", rev, path, ErrPathNotFound)
}

// ReadIndex reads the index version (stage 0) of path. It returns
// ErrPathNotFound when the index has no stage-0 entry there, which includes
// unmerged paths.
func (r *Repo) ReadIndex(ctx context.Context, path string) (*Content, error) {
	entries, err := r.LookupIndex(ctx, path)
	if err != nil {
		return nil, err
	}
	for _, e := range entries {
		if e.Stage == 0 {
			return r.readBlob(ctx, e.Blob, path)
		}
	}
	return nil, fmt.Errorf("index:%s: %w", path, ErrPathNotFound)
}

func (r *Repo) readBlob(ctx context.Context, b Blob, path string) (*Content, error) {
	c := &Content{Blob: b}
	var err error
	switch b.Mode {
	case ModeSubmodule:
		c.Data = []byte(b.OID)
		return c, nil
	case ModeSymlink:
		c.Data, err = r.read(ctx, "cat-file", "blob", b.OID)
		return c, err
	}
	filters, err := r.Filters(ctx, []string{path})
	if err != nil {
		return nil, err
	}
	if c.Filter = filters[path]; c.Filter != "" {
		c.Data, err = r.read(ctx, "cat-file", "blob", b.OID)
	} else {
		c.Data, err = r.read(ctx, "cat-file", "--filters", "--path="+path, b.OID)
	}
	if err != nil {
		return nil, err
	}
	return c, nil
}

// Filters returns the filter attribute of those paths that have one, such
// as "lfs" or "git-crypt". Attributes come from the worktree's
// .gitattributes, as they do for checkouts.
func (r *Repo) Filters(ctx context.Context, paths []string) (map[string]string, error) {
	filters := map[string]string{}
	if len(paths) == 0 {
		return filters, nil
	}
	// check-attr takes plain path names, not pathspecs: no ":(literal)".
	var in bytes.Buffer
	for _, p := range paths {
		in.WriteString(p)
		in.WriteByte(0)
	}
	out, err := run(ctx, r.Root, command{args: []string{"check-attr", "-z", "--stdin", "filter"}, stdin: in.Bytes()})
	if err != nil {
		return nil, err
	}
	f := strings.Split(string(out), "\x00")
	for i := 0; i+2 < len(f); i += 3 {
		switch value := f[i+2]; value {
		case "unspecified", "unset", "set":
			// A filter without a driver name is no filter to git either.
		default:
			filters[f[i]] = value
		}
	}
	return filters, nil
}

// IndexEntry is one entry of the index.
type IndexEntry struct {
	Blob
	// Stage is 0, or 1–3 for the base, ours and theirs of an unmerged path.
	Stage int
	// SkipWorktree marks entries that git does not compare with the
	// worktree (sparse checkout, "update-index --skip-worktree"). They
	// allow only whole-file operations.
	SkipWorktree bool
}

// LookupIndex returns the index entries of path: none when absent, one at
// stage 0 normally, up to three when unmerged.
func (r *Repo) LookupIndex(ctx context.Context, path string) ([]IndexEntry, error) {
	// -t prefixes each entry with a tag, "S" for skip-worktree.
	out, err := r.read(ctx, "ls-files", "-z", "--stage", "-t", "--", literal(path))
	if err != nil {
		return nil, err
	}
	var entries []IndexEntry
	for record := range strings.SplitSeq(string(out), "\x00") {
		meta, p, _ := strings.Cut(record, "\t")
		f := strings.Fields(meta)
		if p != path || len(f) != 4 {
			continue // a directory pathspec also matches the files in it
		}
		stage, err := strconv.Atoi(f[3])
		if err != nil {
			return nil, fmt.Errorf("git ls-files: unexpected line %q", record)
		}
		entries = append(entries, IndexEntry{Mode: f[1], OID: f[2], Stage: stage, SkipWorktree: f[0] == "S"})
	}
	return entries, nil
}

// StageHunks makes content (working-tree form) the index version of path,
// for staging hunks or lines: content is the shown index version plus the
// selected changes. shown is the stage-0 entry the caller displayed (zero:
// none); if the index no longer has exactly that entry it returns ErrStale.
// mode is shown.Mode, or for a path not yet in the index the worktree
// file's mode.
func (r *Repo) StageHunks(ctx context.Context, path string, shown Blob, mode string, content []byte) error {
	return r.writeIndex(ctx, path, shown, nil, mode, content)
}

// UnstageHunks makes content the index version of path, for unstaging
// hunks: content is the shown index version with the selected changes
// reverted to HEAD. Nil content removes the entry, for unstaging every
// change of a file HEAD doesn't have. It returns ErrStale unless the index
// entry still is shown and HEAD still is head ("" for an unborn branch).
func (r *Repo) UnstageHunks(ctx context.Context, path string, shown Blob, head string, content []byte) error {
	if shown.IsZero() {
		return fmt.Errorf("git: %s has no index entry to unstage from", path)
	}
	return r.writeIndex(ctx, path, shown, &head, shown.Mode, content)
}

// writeIndex makes content the index version of path, or removes the
// entry for nil content, if the index entry is shown and HEAD is head.
func (r *Repo) writeIndex(ctx context.Context, path string, shown Blob, head *string, mode string, content []byte) error {
	if path == "" {
		return errors.New("git: hunk operation without a path")
	}
	if mode != ModeFile && mode != ModeExecutable {
		return fmt.Errorf("git: hunk operations need a regular file, %s has mode %q", path, mode)
	}
	unlock, err := r.lock(ctx)
	if err != nil {
		return err
	}
	defer unlock()
	if head != nil {
		current, err := r.headOID(ctx)
		if err != nil {
			return err
		}
		if current != *head {
			return fmt.Errorf("%w: HEAD moved", ErrStale)
		}
	}
	entries, err := r.LookupIndex(ctx, path)
	if err != nil {
		return err
	}
	var current Blob
	if len(entries) > 0 {
		if len(entries) > 1 || entries[0].Stage != 0 {
			return fmt.Errorf("%w: %s is unmerged", ErrStale, path)
		}
		if entries[0].SkipWorktree {
			return fmt.Errorf("git: %s is a skip-worktree entry, which allows only whole-file operations", path)
		}
		current = entries[0].Blob
	}
	if current != shown {
		return fmt.Errorf("%w: index entry of %s changed", ErrStale, path)
	}
	if content == nil {
		// update-index takes paths as they are, not as pathspecs.
		_, err = r.write(ctx, command{args: []string{"update-index", "--force-remove", "--", path}})
		return err
	}
	// --path applies the clean conversions of the path (eol, encoding,
	// ident), so content read in working-tree form round-trips, unless
	// git keeps the index version as it is.
	asIs := false
	if !shown.IsZero() {
		if asIs, err = r.storedAsIs(ctx, path, shown.OID); err != nil {
			return err
		}
	}
	hash := []string{"hash-object", "-w", "--stdin"}
	if !asIs {
		hash = append(hash, "--path="+path)
	}
	out, err := r.write(ctx, command{args: hash, stdin: content})
	if err != nil {
		return err
	}
	// The three-argument --cacheinfo takes the path as is: no comma
	// splitting, no pathspec. It leaves the entry's stat data empty, so
	// plumbing like diff-files reports the file modified until git status
	// refreshes it; status itself is right.
	_, err = r.write(ctx, command{args: []string{"update-index", "--add", "--cacheinfo", mode, strings.TrimSpace(string(out)), path}})
	return err
}

// storedAsIs reports whether the blob oid, the index version of path, is
// its own working-tree form, which the clean conversions of path would
// change: CRLF line endings in the index. When core.autocrlf or text=auto
// makes the file text, as core.autocrlf does on Windows by default, git
// add leaves such a file's line endings as they are; hash-object doesn't
// read the index to know, and would store every line changed to LF.
func (r *Repo) storedAsIs(ctx context.Context, path, oid string) (bool, error) {
	form, err := r.read(ctx, "cat-file", "--filters", "--path="+path, oid)
	if err != nil {
		return false, err
	}
	hash := func(args ...string) (string, error) {
		out, err := run(ctx, r.Root, command{args: append([]string{"hash-object", "--stdin"}, args...), stdin: form})
		return strings.TrimSpace(string(out)), err
	}
	cleaned, err := hash("--path=" + path)
	if err != nil || cleaned == oid {
		return false, err
	}
	raw, err := hash()
	return raw == oid, err
}
