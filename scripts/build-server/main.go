// Command build-server builds what KanCode installs on the machines it
// connects to over SSH, for every platform a server runs on: the server
// (cmd/kancode-server) and the terminal library it loads, as
// kancode-server-<os>-<arch>.tar.gz in the directory given.
//
//	go run ./scripts/build-server <directory>
//
// A KanCode built from source installs them from $KANCODE_SERVER_DIR.
// With -release, the release workflow has it write which release this
// is and the archives' SHA-256 to internal/remote/servers.json, before
// it builds the apps, which then download them from the release.
package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

var platforms = []string{"linux-amd64", "linux-arm64", "darwin-arm64"}

func main() {
	log.SetFlags(0)
	release := flag.String("release", "", "the release's version, written to internal/remote/servers.json with the archives' SHA-256")
	flag.Parse()
	if flag.NArg() != 1 {
		log.Fatal("usage: build-server [-release version] <directory>")
	}
	out := flag.Arg(0)
	if err := os.MkdirAll(out, 0o777); err != nil {
		log.Fatal(err)
	}
	libs, err := libraries()
	if err != nil {
		log.Fatal(err)
	}
	sums := map[string]string{}
	// The servers embed the manifest too, for the build they are: the
	// one the apps name, or a client would take them for another's.
	if *release != "" {
		writeManifest(*release, nil)
	}
	for _, p := range platforms {
		archive, err := build(p, libs[p])
		if err != nil {
			log.Fatalf("%s: %v", p, err)
		}
		if err := os.WriteFile(filepath.Join(out, "kancode-server-"+p+".tar.gz"), archive, 0o666); err != nil {
			log.Fatal(err)
		}
		sum := sha256.Sum256(archive)
		sums[p] = hex.EncodeToString(sum[:])
		fmt.Printf("kancode-server-%s.tar.gz  %.1f MB\n", p, float64(len(archive))/(1<<20))
	}
	if *release != "" {
		writeManifest(*release, sums)
	}
}

// writeManifest writes the manifest the build embeds, of the release
// and its archives' hashes.
func writeManifest(release string, sums map[string]string) {
	manifest, _ := json.MarshalIndent(map[string]any{"build": release, "sha256": sums}, "", "\t")
	if err := os.WriteFile("internal/remote/servers.json", append(manifest, '\n'), 0o666); err != nil {
		log.Fatal(err)
	}
}

// library is a build of libghostty-vt, as MyGo's terminal plugin names
// those it binds (mygo-plugin.json).
type library struct {
	Name   string `json:"name"`
	URL    string `json:"url"`
	SHA256 string `json:"sha256"`
}

// libraries returns the terminal library of each platform, by the
// version of MyGo the module requires.
func libraries() (map[string]library, error) {
	dir, err := exec.Command("go", "list", "-m", "-f", "{{.Dir}}", "github.com/egoist/mygo").Output()
	if err != nil {
		return nil, err
	}
	data, err := os.ReadFile(filepath.Join(strings.TrimSpace(string(dir)), "plugins", "terminal", "mygo-plugin.json"))
	if err != nil {
		return nil, err
	}
	var manifest struct {
		Libraries []struct {
			Name  string             `json:"name"`
			Files map[string]library `json:"files"`
		} `json:"libraries"`
	}
	if err := json.Unmarshal(data, &manifest); err != nil {
		return nil, err
	}
	for _, l := range manifest.Libraries {
		if l.Name == "libghostty-vt" {
			return l.Files, nil
		}
	}
	return nil, fmt.Errorf("MyGo's terminal plugin names no libghostty-vt")
}

// build returns the archive for a platform: the server and its library.
func build(platform string, lib library) ([]byte, error) {
	goos, goarch, _ := strings.Cut(platform, "-")
	tmp, err := os.MkdirTemp("", "kancode-server-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(tmp)
	exe := filepath.Join(tmp, "kancode-server")
	cmd := exec.Command("go", "build", "-trimpath", "-ldflags=-s -w", "-o", exe, "./cmd/kancode-server")
	cmd.Env = append(os.Environ(), "CGO_ENABLED=0", "GOOS="+goos, "GOARCH="+goarch)
	cmd.Stderr = os.Stderr
	if err := cmd.Run(); err != nil {
		return nil, err
	}
	server, err := os.ReadFile(exe)
	if err != nil {
		return nil, err
	}
	if lib.URL == "" {
		return nil, fmt.Errorf("MyGo has no libghostty-vt for it")
	}
	native, err := fetch(lib)
	if err != nil {
		return nil, err
	}
	var archive bytes.Buffer
	zw, _ := gzip.NewWriterLevel(&archive, gzip.BestCompression)
	tw := tar.NewWriter(zw)
	for _, f := range []struct {
		name string
		data []byte
	}{{lib.Name, native}, {"kancode-server", server}} {
		if err := tw.WriteHeader(&tar.Header{Name: f.name, Mode: 0o755, Size: int64(len(f.data))}); err != nil {
			return nil, err
		}
		if _, err := tw.Write(f.data); err != nil {
			return nil, err
		}
	}
	if err := tw.Close(); err != nil {
		return nil, err
	}
	if err := zw.Close(); err != nil {
		return nil, err
	}
	return archive.Bytes(), nil
}

// fetch returns a library, downloaded once into the user's cache, where
// MyGo keeps the one of this platform too.
func fetch(lib library) ([]byte, error) {
	cache, err := os.UserCacheDir()
	if err != nil {
		return nil, err
	}
	path := filepath.Join(cache, "mygo", "natives", lib.SHA256, lib.Name)
	check := func(data []byte) bool {
		sum := sha256.Sum256(data)
		return hex.EncodeToString(sum[:]) == lib.SHA256
	}
	if data, err := os.ReadFile(path); err == nil && check(data) {
		return data, nil
	}
	resp, err := http.Get(lib.URL)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%s: %s", lib.URL, resp.Status)
	}
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}
	if !check(data) {
		return nil, fmt.Errorf("%s is not the library MyGo names", lib.URL)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o777); err != nil {
		return nil, err
	}
	return data, os.WriteFile(path, data, 0o666)
}
