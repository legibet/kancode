// Package remote is a machine reached over SSH: the server KanCode runs
// there, which serves that machine as package local has it, and Host,
// the host.Host of its projects here, whose every method is a call to the
// server (package rpc). See docs/remote.md.
//
// A server outlives its connections: it keeps for each client what scans
// its worktrees and the terminals it started, so that one that comes
// back, as after a laptop's sleep, finds them as it left them.
package remote

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"time"

	"github.com/legibet/kancode/internal/git"
	"github.com/legibet/kancode/internal/host"
	"github.com/legibet/kancode/internal/rpc"
)

// Build names the build of KanCode this is. A client talks only to the
// server of its own build, which it installs: the calls between them
// have no versions. A release's is its version (servers.json); builds
// from source are all "dev".
var Build = "dev"

// hello is what a client says first on a connection, in one line of JSON,
// and welcome what the server answers, before the calls.
type hello struct {
	// Client names what connects, the same each time it does, and
	// Session the Host it connects for: what the server keeps for a
	// client is found by the first, and is of no use to another session,
	// as one after a crash, which starts with nothing.
	Client  string `json:"client"`
	Session string `json:"session"`
	Build   string `json:"build"`
}

type welcome struct {
	// Error says why the server takes no calls from the client.
	Error string `json:"error,omitempty"`
}

// ErrBuild is the failure of connecting to a server of another build.
var ErrBuild = errors.New("remote: the server is of another build of KanCode")

func sendLine(w io.Writer, v any) error {
	line, err := json.Marshal(v)
	if err != nil {
		return err
	}
	_, err = w.Write(append(line, '\n'))
	return err
}

// readLine reads the line of JSON one end starts with. It reads no byte
// past it: what follows is the other end's first call.
func readLine(r io.Reader, v any) error {
	var line []byte
	for b := make([]byte, 1); ; {
		if _, err := io.ReadFull(r, b); err != nil {
			return err
		}
		if b[0] == '\n' {
			break
		}
		if line = append(line, b[0]); len(line) > 4096 {
			return errors.New("remote: no greeting")
		}
	}
	return json.Unmarshal(line, v)
}

// RepoDirs are a worktree's directories, which say all of a host.Repo
// that is not its machine.
type RepoDirs struct {
	Root, GitDir, CommonDir string
}

func dirsOf(r *host.Repo) *RepoDirs {
	if r == nil {
		return nil
	}
	return &RepoDirs{r.Root, r.GitDir, r.CommonDir}
}

func (d RepoDirs) repo() *git.Repo {
	return &git.Repo{Root: d.Root, GitDir: d.GitDir, CommonDir: d.CommonDir}
}

// Place is a host.Place as sent.
type Place struct {
	Dir, File string
	Repo      *RepoDirs
}

// WorktreeRef names a worktree a client has scanned: what it gave
// host.Host.Worktree, and the number it gave that worktree, which tells
// it from another of the same directory, as one the client closed just
// before.
type WorktreeRef struct {
	ID   uint64
	Root string
	Repo *RepoDirs
}

// The errors the app tells apart, which cross the connection as what
// they are.
func init() {
	for name, err := range map[string]error{
		"exec.ErrNotFound":          exec.ErrNotFound,
		"host.ErrNotRegular":        host.ErrNotRegular,
		"git.ErrNotRepository":      git.ErrNotRepository,
		"git.ErrUnsupportedVersion": git.ErrUnsupportedVersion,
		"git.ErrStale":              git.ErrStale,
		"git.ErrPathNotFound":       git.ErrPathNotFound,
		"git.ErrUnknownTarget":      git.ErrUnknownTarget,
		"git.ErrNoMergeBase":        git.ErrNoMergeBase,
		"git.ErrNothingStaged":      git.ErrNothingStaged,
		"git.ErrDetachedHead":       git.ErrDetachedHead,
		"git.ErrNoRemote":           git.ErrNoRemote,
	} {
		rpc.RegisterError(name, err)
	}
	rpc.RegisterErrorType[host.ConflictError]("host.ConflictError")
	rpc.RegisterErrorType[git.Error]("git.Error")
	rpc.RegisterErrorType[git.CheckedOutError]("git.CheckedOutError")
	rpc.RegisterErrorType[git.MultipleRemotesError]("git.MultipleRemotesError")
}

// greetTime is how long either end waits for the other's greeting.
const greetTime = 20 * time.Second

// greet says hello on conn and reads the server's answer.
func greet(conn io.ReadWriter, client, session string) error {
	if err := sendLine(conn, hello{Client: client, Session: session, Build: Build}); err != nil {
		return err
	}
	var w welcome
	if err := readLine(conn, &w); err != nil {
		return err
	}
	if w.Error != "" {
		return fmt.Errorf("%w: %s", ErrBuild, w.Error)
	}
	return nil
}
