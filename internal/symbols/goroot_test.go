//go:build unix

package symbols

import (
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"runtime/pprof"
	"strings"
	"syscall"
	"testing"
	"time"
)

// TestIndexGOROOT indexes $(go env GOROOT)/src and reports time and memory.
// It is slow: set SYMBOLS_GOROOT=1 to run it.
func TestIndexGOROOT(t *testing.T) {
	if os.Getenv("SYMBOLS_GOROOT") == "" {
		t.Skip("set SYMBOLS_GOROOT=1 to index GOROOT/src")
	}
	out, err := exec.Command("go", "env", "GOROOT").Output()
	if err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(strings.TrimSpace(string(out)), "src")
	var paths []string
	filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() && Supported(p) {
			paths = append(paths, p)
		}
		return nil
	})
	runtime.GC()
	var before runtime.MemStats
	runtime.ReadMemStats(&before)

	ix := NewIndex(0)
	start := time.Now()
	for _, p := range paths {
		ix.Update(p)
	}
	ix.Wait()
	elapsed := time.Since(start)

	runtime.GC()
	runtime.GC() // the second empties sync.Pools' victim caches
	var after runtime.MemStats
	runtime.ReadMemStats(&after)
	var ru syscall.Rusage
	syscall.Getrusage(syscall.RUSAGE_SELF, &ru)
	peak := float64(ru.Maxrss) // bytes on macOS, KiB elsewhere
	if runtime.GOOS != "darwin" {
		peak *= 1024
	}

	var files, failed, large, symbols int
	for _, fs := range ix.files {
		files++
		switch {
		case fs.size > maxFileSize:
			large++
		case fs.hasError:
			failed++
			if os.Getenv("SYMBOLS_VERBOSE") != "" {
				t.Log("parse error:", fs.path)
			}
		}
		symbols += len(fs.symbols)
	}
	t.Logf("%d files (%d with parse errors, %d too large), %d symbols, %d workers", files, failed, large, symbols, ix.workers)
	for _, l := range languages {
		if l.lang.ts != nil {
			t.Logf("decoded %s grammar: %.1f MiB", l.lang.name, float64(l.lang.ts.Size())/(1<<20))
		}
	}
	t.Logf("indexing took %v", elapsed.Round(time.Millisecond))
	t.Logf("heap after GC: %.1f MiB (before %.1f MiB); peak RSS %.0f MiB", float64(after.HeapAlloc)/(1<<20), float64(before.HeapAlloc)/(1<<20), peak/(1<<20))
	// gotreesitter keeps up to 128 MiB of node pages for the next parse,
	// and frees them once they wait 30 s; its timer can take two rounds.
	time.Sleep(65 * time.Second)
	runtime.GC()
	runtime.GC()
	runtime.ReadMemStats(&after)
	t.Logf("heap after GC once gotreesitter's page pool emptied: %.1f MiB", float64(after.HeapAlloc)/(1<<20))
	if out := os.Getenv("SYMBOLS_HEAPPROFILE"); out != "" {
		f, _ := os.Create(out)
		pprof.WriteHeapProfile(f)
		f.Close()
	}
	runtime.KeepAlive(ix)
}
