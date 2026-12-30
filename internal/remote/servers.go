package remote

import (
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
)

// servers.json says which release this build is and the SHA-256 of the
// archive it installs on each platform: the server and the terminal
// library it loads. The release workflow writes it
// (scripts/build-server); from source it is empty.
//
//go:embed servers.json
var serversJSON []byte

var released struct {
	Build  string            `json:"build"`
	SHA256 map[string]string `json:"sha256"`
}

func init() {
	if err := json.Unmarshal(serversJSON, &released); err != nil {
		panic("remote: servers.json: " + err.Error())
	}
	if released.Build != "" {
		Build = released.Build
	}
}

const releases = "https://github.com/legibet/kancode/releases/download/"

// Servers are the servers this build of KanCode installs on machines,
// one archive for each platform: a release downloads the one a machine
// needs, once, and keeps it in Cache; a build from source takes them
// from Dir, where scripts/build-server puts them.
type Servers struct {
	Dir, Cache string
}

func (s Servers) file(p Platform) string { return "kancode-server-" + p.String() + ".tar.gz" }

// Install names the directory of the servers on a machine: the release,
// or for a build from source the programs themselves, so that a machine
// takes each new build of them.
func (s Servers) Install() (string, error) {
	if released.Build != "" {
		return released.Build, nil
	}
	files, _ := filepath.Glob(filepath.Join(s.Dir, "kancode-server-*.tar.gz"))
	// Said to whoever built it, in a window: what to run.
	switch {
	case s.Dir == "":
		return "", errors.New("this KanCode is built from source and has no server to install on the host. Build one with “go run ./scripts/build-server <dir>”, then start KanCode with KANCODE_SERVER_DIR=<dir>")
	case len(files) == 0:
		return "", fmt.Errorf("%s ($KANCODE_SERVER_DIR) holds no server to install on the host. Build one with “go run ./scripts/build-server %[1]s”", s.Dir)
	}
	slices.Sort(files)
	all := sha256.New()
	for _, f := range files {
		sum, err := sumOf(f)
		if err != nil {
			return "", err
		}
		all.Write(sum)
	}
	return "dev-" + hex.EncodeToString(all.Sum(nil))[:12], nil
}

func sumOf(path string) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return nil, err
	}
	return h.Sum(nil), nil
}

// Open opens the server's archive for p and tells its size, downloading it
// first when it has to, of which progress is told from 0 to 1.
func (s Servers) Open(ctx context.Context, p Platform, progress func(float64)) (io.ReadCloser, int64, error) {
	path := filepath.Join(s.Dir, s.file(p))
	if released.Build != "" {
		want := released.SHA256[p.String()]
		if want == "" {
			return nil, 0, fmt.Errorf("this KanCode has no server for %s", p)
		}
		path = filepath.Join(s.Cache, Build+"-"+s.file(p))
		if sum, err := sumOf(path); err != nil || hex.EncodeToString(sum) != want {
			if err := download(ctx, releases+"v"+Build+"/"+s.file(p), path, want, progress); err != nil {
				return nil, 0, fmt.Errorf("downloading KanCode's server: %w", err)
			}
		}
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, 0, err
	}
	info, err := f.Stat()
	if err != nil {
		f.Close()
		return nil, 0, err
	}
	return f, info.Size(), nil
}

// download fetches url into path, which it leaves alone unless what came
// has the SHA-256 wanted.
func download(ctx context.Context, url, path, want string, progress func(float64)) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return errors.New(resp.Status)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o777); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".download-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	defer tmp.Close()
	h := sha256.New()
	got := &counter{total: resp.ContentLength, tell: progress}
	if _, err := io.Copy(io.MultiWriter(tmp, h, got), resp.Body); err != nil {
		return err
	}
	if hex.EncodeToString(h.Sum(nil)) != want {
		return errors.New("what was downloaded is not what this KanCode was built with")
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}
