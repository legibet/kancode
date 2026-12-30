// Package host is KanCode's view of the machine a project lives on: this
// computer, or one reached over SSH. Everything the app does to a
// project's files, its Git repository and its worktree goes through a
// Host, so that it does the same wherever the project is. See
// docs/remote.md.
//
// Package local implements Host for the machine it runs on. The app uses
// it directly for local projects; KanCode's server, on a remote machine,
// serves the same implementation to package remote, the Host of projects
// over SSH. A method is one round trip there, so the interface is cut
// where the app's actions are: reading a file returns its identity and
// what the disk says of it with its bytes, saving checks for a conflict
// and replaces the file in one call, and what scans a worktree (the file
// index, search, symbols, watching) runs beside the files.
//
// Every method blocks until done and may be called from any goroutine,
// but never from the main thread. Paths are absolute and in the host's
// own form (Paths); those of a worktree's files, where noted, are
// relative to its root with slashes.
package host

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io/fs"
	"time"

	"github.com/legibet/kancode/internal/fileindex"
	"github.com/legibet/kancode/internal/fuzzy"
	"github.com/legibet/kancode/internal/git"
	"github.com/legibet/kancode/internal/search"
	"github.com/legibet/kancode/internal/symbols"
)

// Host is a machine with projects on it.
type Host interface {
	// Info describes the machine.
	Info(ctx context.Context) (Info, error)
	// Paths returns the form of the machine's paths.
	Paths() Paths
	// GitVersion checks the git on the user's PATH, once: the version
	// found, and why KanCode can't use it when it can't, an error
	// satisfying errors.Is with exec.ErrNotFound for none, or with
	// git.ErrUnsupportedVersion for one older than git.MinVersion.
	// Directories then open as plain ones.
	GitVersion(ctx context.Context) (string, error)

	Files

	// Locate finds the project of path, a directory or a file: the
	// directory with symlinks resolved, or the file's, and the worktree
	// holding it when it is in a Git repository KanCode can use.
	Locate(ctx context.Context, path string) (Place, error)
	// ProjectDir returns the directory a project remembered by key opens
	// in: shown, the worktree it showed last, or once that is gone the
	// first of the repository's still there, the main one unless it is
	// bare. It fails with fs.ErrNotExist when the project is gone.
	ProjectDir(ctx context.Context, key, shown string) (string, error)

	// OpenRepo returns the worktree containing dir, or an error
	// satisfying errors.Is(err, git.ErrNotRepository).
	OpenRepo(ctx context.Context, dir string) (*Repo, error)
	// RepoAt returns the repository whose worktree is dir itself, a path
	// with its symlinks resolved, nil when there is none, as most plain
	// directories: it runs git only for a directory holding a .git.
	RepoAt(ctx context.Context, dir string) (*Repo, error)

	// Worktree returns what scans the worktree at root, of repo, or of
	// no repository when repo is nil. The caller closes it.
	Worktree(root string, repo *Repo) Worktree
}

// Info describes a host.
type Info struct {
	// OS is the host's runtime.GOOS.
	OS string
	// Home is the user's home directory.
	Home string
}

// Place is where a path opens.
type Place struct {
	// Dir is the project's directory: the root of Repo's worktree, or a
	// plain directory.
	Dir string
	// File is the path itself when it is a file.
	File string
	Repo *Repo
}

// Files reads and writes a host's files.
type Files interface {
	// ReadFile reads the regular file at path. A file whose content
	// hashes to unless, when it is set, comes back without its Data, as
	// Same: what the caller holds is still the file. A missing file is
	// no error, but a File that doesn't exist.
	ReadFile(ctx context.Context, path string, unless Hash) (File, error)
	// WriteFile writes a file as w says, and returns what the disk says
	// of it then.
	WriteFile(ctx context.Context, w Write) (Written, error)
	// Stat describes the file at path, following symlinks; a symlink to
	// nothing is described itself, as neither a directory nor a regular
	// file.
	Stat(ctx context.Context, path string) (FileInfo, error)
	// ReadDir lists the directory at dir.
	ReadDir(ctx context.Context, dir string) ([]DirEntry, error)
	// Create makes an empty file at path, or a directory when dir is
	// set, with the directories above it. It fails with fs.ErrExist
	// when something is there.
	Create(ctx context.Context, path string, dir bool) error
	// Move renames the file or directory at from to to, making the
	// directories above to. It never replaces what is at to, failing
	// with fs.ErrExist, but for from itself, as a rename changing only
	// the case of its name.
	Move(ctx context.Context, from, to string) (Moved, error)
	// Remove deletes the file at path, or the directory and all in it,
	// for good. Of a symlink it deletes the link.
	Remove(ctx context.Context, path string) error
}

// Moved is a file or directory as it was renamed.
type Moved struct {
	// From and To are its identities before and after, as File.Path.
	From, To string
	// Symlink says it is a symlink, renamed itself: the file it points
	// to, which From and To both name, stays where it is.
	Symlink bool
}

// Hash is the SHA-256 of a file's content.
type Hash [sha256.Size]byte

// HashOf returns the hash of data.
func HashOf(data []byte) Hash { return sha256.Sum256(data) }

// File is a regular file as read.
type File struct {
	// Path is the file's identity: absolute, with symlinks resolved and,
	// on case-insensitive volumes, every name spelled as it is on disk.
	// Names that don't exist are kept as given, under the identity of
	// the nearest directory that does, and a dangling symlink names its
	// target.
	Path string
	// Exists says the file is there; the rest is of one that is.
	Exists  bool
	ModTime time.Time
	Size    int64
	Mode    fs.FileMode // its permission bits
	// Data is the file's content, left out when Same is set.
	Data []byte
	Same bool
}

// Write is a file to write.
type Write struct {
	Path string
	Data []byte
	// Check has the write fail with a *ConflictError when a file is
	// there that Base doesn't tell of: one of other content, or any when
	// Base says there was none. A file gone since is created anew.
	Check bool
	Base  Base
	// Mode are the permission bits of the file when the write creates
	// it, the default of new files when zero. A file replaced keeps its
	// own.
	Mode fs.FileMode
	// MaxBefore is the size up to which the content replaced comes back,
	// for local history; zero for never.
	MaxBefore int
}

// Base is what a caller last knew of a file on disk.
type Base struct {
	Exists bool
	Hash   Hash
}

// Written is a file as it was written.
type Written struct {
	// Path is the identity of the file written, as File.Path: a symlink
	// is written through.
	Path    string
	ModTime time.Time
	Mode    fs.FileMode // permission bits
	// Replaced says a file was there, and BeforeKnown that Before holds
	// its content, empty or not: it was no larger than Write.MaxBefore.
	Replaced    bool
	Before      []byte
	BeforeKnown bool
}

// ConflictError is a checked write that found the file on disk not as
// the caller last knew it.
type ConflictError struct {
	Path string
}

func (e *ConflictError) Error() string {
	return fmt.Sprintf("%s changed on disk since it was last read", e.Path)
}

// ErrOffline is the failure of a call to a host that can't be reached.
// The call was not made, unless the error is ErrUnanswered too.
var ErrOffline = errors.New("host is not connected")

// ErrUnanswered is the failure of a call the host was lost under: it was
// made or not, which only the host's state tells once it is back. It is
// an ErrOffline.
var ErrUnanswered = fmt.Errorf("%w: it was lost under a call", ErrOffline)

// ErrNotRegular is the failure of reading or writing what is not a
// regular file, as a directory or a FIFO.
var ErrNotRegular = errors.New("not a regular file")

// FileInfo describes a file.
type FileInfo struct {
	// Path is the file's identity, as File.Path.
	Path string
	// Dir and Regular say what it is; neither is set for a device, a
	// socket or a FIFO.
	Dir, Regular bool
	Size         int64
	ModTime      time.Time
	// Link is the target of the symlink the path given names, as
	// written in it; "" when it names no symlink.
	Link string
}

// DirEntry is an entry of a directory.
type DirEntry struct {
	Name string
	// Dir says it is a directory, or a symlink to one.
	Dir bool
}

// Repo is one worktree of a Git repository on a host: where it is, and
// Git's operations on it. The paths are absolute with symlinks resolved,
// so that they compare equal however the directory was reached.
type Repo struct {
	// Root is the worktree's top-level directory.
	Root string
	// GitDir is the worktree's own metadata directory.
	GitDir string
	// CommonDir is the metadata shared by all worktrees, which
	// identifies the repository.
	CommonDir string
	Git
}

// Git is the operations on a worktree: those of package git's Repo,
// which documents them.
type Git interface {
	Status(ctx context.Context) (*git.Status, error)
	Compare(ctx context.Context, target string) (*git.Comparison, error)
	DefaultCompareTarget(ctx context.Context) (string, error)
	Worktrees(ctx context.Context) ([]git.Worktree, error)
	Refs(ctx context.Context) (*git.Refs, error)
	Remotes(ctx context.Context) ([]string, error)

	Log(ctx context.Context, head string, skip, limit int) ([]git.LogEntry, error)
	CommitBody(ctx context.Context, oid string) (string, error)
	CommitChanges(ctx context.Context, oid string) ([]git.Change, error)
	FileLog(ctx context.Context, head, relPath string, limit int) ([]git.FileLogEntry, bool, error)

	ReadCommit(ctx context.Context, rev, path string) (*git.Content, error)
	ReadIndex(ctx context.Context, path string) (*git.Content, error)

	Stage(ctx context.Context, paths []string) error
	Unstage(ctx context.Context, paths []string) error
	Discard(ctx context.Context, paths []string) error
	StageHunks(ctx context.Context, path string, shown git.Blob, mode string, content []byte) error
	UnstageHunks(ctx context.Context, path string, shown git.Blob, head string, content []byte) error
	Commit(ctx context.Context, message string, shown *git.Status) (string, error)

	CreateBranch(ctx context.Context, name string) error
	Track(ctx context.Context, remote string) error
	Switch(ctx context.Context, name string) error
	Fetch(ctx context.Context) error
	Pull(ctx context.Context) error
	Sync(ctx context.Context) error
	Push(ctx context.Context, remote string) error
}

// Worktree is what scans a worktree's files: watching, the file list,
// search and symbols. It keeps the list between watches, and builds the
// index of symbols the first time one is asked for.
type Worktree interface {
	// Watch follows the worktree, and its repository's metadata, and
	// calls emit with what changed, on one goroutine, until ctx ends. It
	// starts by listing the worktree's files anew, and lists again what
	// changes. A worktree has one watch at a time: a new one ends the
	// one running. Watch returns the error that ended it, ctx's when ctx
	// did.
	Watch(ctx context.Context, emit func(Change)) error
	// Files returns the worktree's file list as the watch last told of
	// it (Change.Listed).
	Files() *fileindex.Snapshot

	// Search searches the listed files on disk, but those in opts.Skip,
	// and calls emit with the matches of each file that has any, in no
	// particular order, on one goroutine. A search started as the
	// worktree opens waits a moment for its first listing.
	Search(ctx context.Context, q search.Query, opts SearchOptions, emit func(search.FileMatches)) (search.Summary, error)

	// Symbols returns the symbols of the worktree's files best matching
	// query, best first, at most limit. Indexed says the index is built:
	// before that the answer is of the files read so far, and the watch
	// tells when it is (Change.Indexed).
	Symbols(ctx context.Context, query string, limit int) (syms []Symbol, indexed bool, err error)
	// Definition finds the definitions of name for the file at path, as
	// symbols.Index.Definition does, once the index is built. open holds
	// the outlines of the documents whose text may not be their file's,
	// by path, that of path's among them.
	Definition(ctx context.Context, path, name string, open map[string]symbols.Outline) ([]Definition, error)

	// Close stops what the worktree runs and drops what it holds.
	Close() error
}

// Change is what a watch tells of a worktree.
type Change struct {
	// Started says the watches are in place: what was read before may be
	// stale, and nothing changing from now on is missed.
	Started bool
	// Stale says a watch failed or ended: changes may be missed until
	// the worktree is watched again.
	Stale bool
	// Dirs are the directories of the worktree in or under which
	// something changed, relative to its root with slashes, "." for the
	// root itself.
	Dirs []string
	// Git says the repository's metadata changed, and Worktrees that
	// its list of worktrees may have.
	Git, Worktrees bool
	// Listed is a listing the file list just took in (Files).
	Listed *fileindex.Listing
	// Indexed says the index of symbols is built.
	Indexed bool
}

// SearchOptions say where a search looks.
type SearchOptions struct {
	// Include and Exclude are glob patterns, as search.Options has them.
	Include, Exclude []string
	// Skip are files left out, relative to the root with slashes and
	// sorted: those the caller searches itself, in its documents' text.
	Skip []string
	// MaxResults caps the number of matches, zero for the default.
	MaxResults int
}

// Symbol is a symbol of a worktree matching a query.
type Symbol struct {
	symbols.WorkspaceSymbol
	// Matches are the parts of the name the query matched.
	Matches []fuzzy.Match
}

// Definition is a place a name is defined.
type Definition struct {
	symbols.WorkspaceSymbol
	// Line is the text of the line it starts on, as the file on disk
	// has it; empty for the only definition, and for one in open.
	Line string
}
