// Package git is KanCode's Git service. It runs the system git CLI for one
// worktree and parses git's machine-readable output; it knows nothing about
// the UI.
//
// Paths passed in and returned are relative to the worktree root, separated
// by slashes, and spelled as Git records them. Every file path handed to git
// as a pathspec carries the ":(literal)" magic: "--" only ends option
// parsing, so without it "a*" would also match "ab".
package git

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// MinVersion is the oldest Git release KanCode supports; it is the first
// with "git worktree list --porcelain -z".
const MinVersion = "2.36"

var (
	// ErrNotRepository is returned by Open for a directory that is not
	// inside a Git worktree. It wraps git's own error when there is one.
	ErrNotRepository = errors.New("git: not inside a Git worktree")
	// ErrUnsupportedVersion is returned by CheckVersion for a git older
	// than MinVersion.
	ErrUnsupportedVersion = errors.New("git: unsupported version")
	// ErrStale is returned by validated writes (hunk staging, commit) when
	// the index or HEAD no longer matches what the caller showed. The
	// caller refreshes and asks the user again.
	ErrStale = errors.New("git: changed since it was shown")
)

// Error is a git command that exited with a failure.
type Error struct {
	// Args are the arguments after "git".
	Args []string
	// ExitCode is git's exit status.
	ExitCode int
	// Output is what git wrote to stderr. For commands whose output is
	// not parsed (commit, switch, fetch, pull, push) it is stdout and
	// stderr interleaved as written, so hook and remote messages appear
	// verbatim.
	Output string
}

func (e *Error) Error() string {
	msg := strings.TrimSpace(e.Output)
	if msg == "" {
		msg = "exit status " + strconv.Itoa(e.ExitCode)
	}
	return "git " + e.Args[0] + ": " + msg
}

// Repo is one worktree of a Git repository. Its fields are absolute paths
// with symlinks resolved, so they compare equal however the directory was
// reached (/tmp and /private/tmp on macOS). Its methods are safe for
// concurrent use; writes to the same worktree run one at a time, across all
// Repos in the process.
type Repo struct {
	// Root is the worktree's top-level directory.
	Root string
	// GitDir is the worktree's own metadata directory: Root/.git for the
	// main worktree, commonDir/worktrees/<name> for a linked one.
	GitDir string
	// CommonDir is the metadata shared by all worktrees: objects, refs,
	// config. It identifies the repository.
	CommonDir string
}

// Open finds the worktree containing dir. A directory outside any worktree,
// including one inside a .git directory or a bare repository, yields
// ErrNotRepository.
func Open(ctx context.Context, dir string) (*Repo, error) {
	out, err := run(ctx, dir, command{args: []string{"rev-parse", "--path-format=absolute", "--show-toplevel", "--git-dir", "--git-common-dir"}})
	if err != nil {
		if _, ok := errors.AsType[*Error](err); ok {
			return nil, fmt.Errorf("%w: %w", ErrNotRepository, err)
		}
		return nil, err
	}
	lines := strings.Split(strings.TrimSuffix(string(out), "\n"), "\n")
	if len(lines) != 3 {
		return nil, fmt.Errorf("git rev-parse: unexpected output %q", out)
	}
	var paths [3]string
	for i, line := range lines {
		if paths[i], err = filepath.EvalSymlinks(filepath.Clean(line)); err != nil {
			return nil, err
		}
	}
	return &Repo{Root: paths[0], GitDir: paths[1], CommonDir: paths[2]}, nil
}

// CheckVersion returns the version of the git on PATH, with
// ErrUnsupportedVersion when it is older than MinVersion. A missing git
// yields an error satisfying errors.Is(err, exec.ErrNotFound).
func CheckVersion(ctx context.Context) (string, error) {
	out, err := run(ctx, "", command{args: []string{"version"}})
	if err != nil {
		return "", err
	}
	version := strings.TrimPrefix(strings.TrimSpace(string(out)), "git version ")
	if !versionAtLeast(version, MinVersion) {
		return version, fmt.Errorf("%w: %s, KanCode needs %s or later", ErrUnsupportedVersion, version, MinVersion)
	}
	return version, nil
}

// versionAtLeast compares the major and minor numbers of versions such as
// "2.54.0 (Apple Git-157)" or "2.45.1.windows.1".
func versionAtLeast(version, want string) bool {
	parse := func(v string) (int, int, bool) {
		major, rest, _ := strings.Cut(v, ".")
		minor := rest[:len(rest)-len(strings.TrimLeft(rest, "0123456789"))]
		a, err1 := strconv.Atoi(major)
		b, err2 := strconv.Atoi(minor)
		return a, b, err1 == nil && err2 == nil
	}
	major, minor, ok := parse(version)
	wantMajor, wantMinor, _ := parse(want)
	return ok && (major > wantMajor || major == wantMajor && minor >= wantMinor)
}

// command is one git invocation.
type command struct {
	args  []string
	stdin []byte
	// write marks commands that change the repository. All others run
	// with GIT_OPTIONAL_LOCKS=0: a read-only "git status" would otherwise
	// rewrite the index, which the file watch reports, which triggers
	// another status.
	write bool
	// merged sends stdout into Error.Output along with stderr, for
	// commands whose stdout is not parsed.
	merged bool
}

// baseArgs come before every command's own. fsmonitor stays off: the
// file watch already tells KanCode what changed, while with fsmonitor
// each status writes cookie files, in .git for git's own daemon and in
// the worktree for watchman, which the watch reports, which triggers
// another status. Nor does KanCode then start a daemon in every
// repository it opens.
var baseArgs = []string{"-c", "core.fsmonitor=false"}

// waitDelay is how long a cancelled git gets to exit after SIGTERM before
// it is killed and its pipes closed.
const waitDelay = 3 * time.Second

// run runs git in dir and returns its stdout.
func run(ctx context.Context, dir string, c command) ([]byte, error) {
	cmd := gitCommand(ctx, dir, c.write, c.args)
	if c.stdin != nil {
		cmd.Stdin = bytes.NewReader(c.stdin)
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if c.merged {
		cmd.Stdout = &stderr
	}
	// WaitDelay also bounds Wait when a hook leaves a background process
	// holding git's stderr open after git itself exited.
	cmd.WaitDelay = waitDelay
	err := cmd.Run()
	if errors.Is(err, exec.ErrWaitDelay) {
		err = nil // git succeeded; only a straggler held the pipes
	}
	if err == nil {
		return stdout.Bytes(), nil
	}
	if ctx.Err() != nil {
		if cmd.Process != nil {
			killProcessGroup(cmd)
		}
		return nil, fmt.Errorf("git %s: %w", c.args[0], ctx.Err())
	}
	if exitErr, ok := errors.AsType[*exec.ExitError](err); ok {
		return nil, &Error{Args: c.args, ExitCode: exitErr.ExitCode(), Output: stderr.String()}
	}
	return nil, fmt.Errorf("git %s: %w", c.args[0], err)
}

// strippedEnv are variables that point git at another repository or change
// how pathspecs are read. KanCode inherits them when started from a hook or
// a shell that set them, and they would break discovery and ":(literal)".
var strippedEnv = []string{
	"GIT_DIR", "GIT_WORK_TREE", "GIT_INDEX_FILE", "GIT_COMMON_DIR",
	"GIT_OBJECT_DIRECTORY", "GIT_ALTERNATE_OBJECT_DIRECTORIES", "GIT_NAMESPACE", "GIT_PREFIX",
	"GIT_LITERAL_PATHSPECS", "GIT_GLOB_PATHSPECS", "GIT_NOGLOB_PATHSPECS", "GIT_ICASE_PATHSPECS",
	"GIT_OPTIONAL_LOCKS", "GIT_TERMINAL_PROMPT",
}

// ReadCommand returns a git command that only reads, run in dir, for
// callers that run it themselves, as the file index: set up as every
// command of this package, with what would point git at another
// repository stripped from its environment, and no locks taken or
// prompts shown.
func ReadCommand(ctx context.Context, dir string, args ...string) *exec.Cmd {
	return gitCommand(ctx, dir, false, args)
}

// gitCommand returns git with args, after baseArgs, to run in dir, in an
// environment for a command that writes or one that only reads, and
// started apart from KanCode (isolate).
func gitCommand(ctx context.Context, dir string, write bool, args []string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, "git", slices.Concat(baseArgs, args)...)
	cmd.Dir = dir
	cmd.Env = environ(write)
	isolate(cmd)
	return cmd
}

func environ(write bool) []string {
	env := slices.DeleteFunc(os.Environ(), func(kv string) bool {
		name, _, _ := strings.Cut(kv, "=")
		return slices.Contains(strippedEnv, name)
	})
	env = append(env, "GIT_TERMINAL_PROMPT=0")
	if !write {
		env = append(env, "GIT_OPTIONAL_LOCKS=0")
	}
	return env
}

// read runs a read-only git command in the worktree.
func (r *Repo) read(ctx context.Context, args ...string) ([]byte, error) {
	return run(ctx, r.Root, command{args: args})
}

// write runs a git command that changes the repository. The caller holds
// the worktree lock.
func (r *Repo) write(ctx context.Context, c command) ([]byte, error) {
	c.write = true
	return run(ctx, r.Root, c)
}

// worktreeLocks serializes writes per worktree across the process: two
// windows or panels must not interleave staging, committing or switching
// in the same worktree. Values are channels of capacity one, so a waiting
// write can be cancelled.
var worktreeLocks sync.Map

func (r *Repo) lock(ctx context.Context) (unlock func(), err error) {
	v, _ := worktreeLocks.LoadOrStore(r.Root, make(chan struct{}, 1))
	ch := v.(chan struct{})
	select {
	case ch <- struct{}{}:
		return func() { <-ch }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// literal makes path a pathspec that matches only that path.
func literal(path string) string {
	return ":(literal)" + path
}

// pathspecFile is the stdin for --pathspec-from-file=- --pathspec-file-nul,
// which keeps long path lists clear of command-line length limits
// (32 KiB on Windows).
func pathspecFile(paths []string) []byte {
	var b bytes.Buffer
	for _, p := range paths {
		b.WriteString(literal(p))
		b.WriteByte(0)
	}
	return b.Bytes()
}

// headOID returns the commit HEAD points at, or "" on an unborn branch.
func (r *Repo) headOID(ctx context.Context) (string, error) {
	oid, err := r.resolve(ctx, "HEAD")
	if errors.Is(err, errNoSuchCommit) {
		return "", nil
	}
	return oid, err
}

var errNoSuchCommit = errors.New("git: no such commit")

// resolve returns the commit rev names, or errNoSuchCommit.
func (r *Repo) resolve(ctx context.Context, rev string) (string, error) {
	out, err := r.read(ctx, "rev-parse", "-q", "--verify", "--end-of-options", rev+"^{commit}")
	if e, ok := errors.AsType[*Error](err); ok && e.ExitCode == 1 {
		return "", errNoSuchCommit
	}
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}

// isZeroOID reports whether oid is git's all-zero "no object".
func isZeroOID(oid string) bool {
	return strings.Trim(oid, "0") == ""
}
