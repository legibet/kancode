package git

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"
	"unicode"
)

// LogEntry is one commit in the history.
type LogEntry struct {
	OID     string
	Parents []string
	// Author and Email are the author's, after .mailmap.
	Author  string
	Email   string
	Date    time.Time
	Subject string
}

// Log returns up to limit commits of the history of commit head, newest
// first, after skipping skip of them, as a flat list in "git log" order.
// Pages of one head follow each other, whatever HEAD does meanwhile. An
// empty head, an unborn branch's, has none.
func (r *Repo) Log(ctx context.Context, head string, skip, limit int) ([]LogEntry, error) {
	if head == "" {
		return nil, nil
	}
	if strings.HasPrefix(head, "-") {
		return nil, fmt.Errorf("git: invalid revision %q", head)
	}
	// --no-show-signature: log.showSignature would mix gpg output into the
	// records.
	out, err := r.read(ctx, "log", "-z", "--no-show-signature", "--format=%H%x00%P%x00%aN%x00%aE%x00%aI%x00%s",
		"--skip="+strconv.Itoa(skip), "--max-count="+strconv.Itoa(limit), head, "--")
	if err != nil {
		return nil, err
	}
	if len(out) == 0 {
		return nil, nil
	}
	// -z ends each record with NUL, and the format separates fields with
	// NUL, so every 6 fields are one commit.
	f := strings.Split(strings.TrimSuffix(string(out), "\x00"), "\x00")
	if len(f)%6 != 0 {
		return nil, fmt.Errorf("git log: unexpected output %q", out)
	}
	entries := make([]LogEntry, 0, len(f)/6)
	for i := 0; i < len(f); i += 6 {
		date, err := time.Parse(time.RFC3339, f[i+4])
		if err != nil {
			return nil, fmt.Errorf("git log: %w", err)
		}
		entries = append(entries, LogEntry{
			OID: f[i], Parents: strings.Fields(f[i+1]), Author: f[i+2], Email: f[i+3], Date: date, Subject: f[i+5],
		})
	}
	return entries, nil
}

// CommitBody returns commit oid's message after its subject, as git's %b
// has it (the subject being the first paragraph, %s, and the body what
// follows the blank lines after it), without trailing space: empty for a
// commit with a subject only.
func (r *Repo) CommitBody(ctx context.Context, oid string) (string, error) {
	out, err := r.read(ctx, "log", "-1", "--no-show-signature", "--format=%b", oid, "--")
	if err != nil {
		return "", err
	}
	// %b starts at a line with text, whose indentation is the author's.
	return strings.TrimRightFunc(string(out), unicode.IsSpace), nil
}

// CommitChanges lists the files commit oid changed against its first
// parent, or against the empty tree for a root commit, with renames.
func (r *Repo) CommitChanges(ctx context.Context, oid string) ([]Change, error) {
	out, err := r.read(ctx, "rev-list", "--parents", "-n", "1", oid, "--")
	if err != nil {
		return nil, err
	}
	f := strings.Fields(string(out))
	if len(f) == 0 {
		return nil, fmt.Errorf("git rev-list: unexpected output %q", out)
	}
	args := []string{"diff-tree", "-r", "-z", "-M", "--name-status", "--no-commit-id"}
	if len(f) > 1 {
		args = append(args, f[1], f[0])
	} else {
		args = append(args, "--root", f[0])
	}
	if out, err = r.read(ctx, args...); err != nil {
		return nil, err
	}
	return parseChanges(out)
}

// FileLogEntry is one commit in a single file's history, as "git log
// --follow" walks it across renames.
type FileLogEntry struct {
	LogEntry
	// CommitDate is the committer date (%cI), which git log orders by.
	CommitDate time.Time
	// Path is the file's path in this commit, and OrigPath its path in the
	// first parent when this commit renamed or copied it.
	Path     string
	OrigPath string
	Status   byte
}

// FileLog returns up to limit commits touching relPath in the history of
// commit head, following renames, and reports whether older commits exist.
// Callers paginate by increasing limit against the same pinned head rather
// than using --skip, which Git applies before --follow path matching.
func (r *Repo) FileLog(ctx context.Context, head, relPath string, limit int) ([]FileLogEntry, bool, error) {
	if head == "" || relPath == "" || limit <= 0 {
		return nil, false, nil
	}
	if strings.HasPrefix(head, "-") {
		return nil, false, fmt.Errorf("git: invalid revision %q", head)
	}
	out, err := r.read(ctx, "log", "-z", "--follow", "-M", "--name-status",
		"--no-show-signature", "--no-color", "--no-ext-diff",
		"--format=%H%x00%P%x00%aN%x00%aE%x00%aI%x00%cI%x00%s",
		"--max-count="+strconv.Itoa(limit+1), head, "--", literal(relPath))
	if err != nil {
		return nil, false, err
	}
	if len(out) == 0 {
		return nil, false, nil
	}
	entries, err := parseFileLog(out, relPath)
	if err != nil {
		return nil, false, err
	}
	more := false
	if len(entries) > limit {
		more = true
		entries = entries[:limit]
	}
	return entries, more, nil
}

// parseFileLog parses "git log -z --follow --name-status" output without a
// sentinel byte: every commit starts with 7 NUL-delimited header fields
// (the first being a hex OID, never starting with '\n'), optionally
// followed by "\n<status>\x00<path>\x00" (or "\nR...\x00<old>\x00<new>\x00").
func parseFileLog(out []byte, startPath string) ([]FileLogEntry, error) {
	f := strings.Split(string(out), "\x00")
	var entries []FileLogEntry
	trackPath := startPath
	for i := 0; i < len(f); {
		if f[i] == "" {
			i++
			continue
		}
		if i+6 >= len(f) {
			return nil, fmt.Errorf("git log --follow: truncated record at field %d", i)
		}
		authorDate, err := time.Parse(time.RFC3339, f[i+4])
		if err != nil {
			return nil, fmt.Errorf("git log --follow: %w", err)
		}
		commitDate, err := time.Parse(time.RFC3339, f[i+5])
		if err != nil {
			return nil, fmt.Errorf("git log --follow: %w", err)
		}
		e := FileLogEntry{
			OID:        f[i],
			Parents:    strings.Fields(f[i+1]),
			Author:     f[i+2],
			Email:      f[i+3],
			Date:       authorDate,
			Subject:    f[i+6],
			CommitDate: commitDate,
			Path:       trackPath,
		}
		i += 7
		// Diff output for this commit begins with '\n'; a commit OID never does.
		if i < len(f) && strings.HasPrefix(f[i], "\n") {
			st := strings.TrimLeft(f[i], "\n")
			i++
			if st != "" && (st[0] == 'R' || st[0] == 'C') && i+1 < len(f) {
				e.Status = st[0]
				e.OrigPath = f[i]
				e.Path = f[i+1]
				trackPath = e.OrigPath
				i += 2
			} else if st != "" && i < len(f) {
				e.Status = st[0]
				e.Path = f[i]
				trackPath = e.Path
				i++
			}
		}
		entries = append(entries, e)
	}
	return entries, nil
}
