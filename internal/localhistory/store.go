// Package localhistory keeps per-file snapshots written when KanCode saves
// a document, so the user can compare against or restore an earlier saved
// version even after external reloads, tab closure, or restarts.
//
// Each file's history lives in its own private directory keyed by the
// SHA-256 of its canonical path: a small JSON manifest (entries.json) and
// gzip-compressed raw-byte blobs keyed by their content SHA-256. Mutations
// run in FIFO order on a background worker so saving a document never waits
// on history I/O.
package localhistory

import (
	"bytes"
	"cmp"
	"compress/gzip"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	// MaxFileEntries is the maximum number of snapshots kept per file.
	MaxFileEntries = 50
	// MaxFileSize is the largest uncompressed file recorded (256 KiB).
	MaxFileSize = 256 << 10
	// MergeWindow merges consecutive ordinary saves within this window into
	// a single entry, unless an external change occurred in between.
	MergeWindow = 10 * time.Second
	// Retention is how long an untouched file's history is kept before
	// background pruning removes it.
	Retention = 60 * 24 * time.Hour
)

// Source names how a local history snapshot came to be.
type Source string

const (
	SourceSave       Source = "save"
	SourceBeforeSave Source = "before-save"
	SourceRestore    Source = "restore"
)

// ErrNotFound is returned when a requested history entry no longer exists.
var ErrNotFound = errors.New("localhistory: entry not found")

// Entry describes one stored snapshot of a file.
type Entry struct {
	ID     string      `json:"id"`
	Time   time.Time   `json:"time"`
	Source Source      `json:"source"`
	Hash   string      `json:"hash"` // hex SHA-256 of raw disk bytes
	Size   int         `json:"size"` // uncompressed byte length
	Mode   fs.FileMode `json:"mode,omitempty"`
}

// FileSummary describes one file that has stored local history entries.
type FileSummary struct {
	Path   string
	Latest time.Time
	Count  int
}

// Record is one completed save handed to the store.
type Record struct {
	Path      string      // canonical file path
	Source    Source      // SourceSave or SourceRestore
	HasBefore bool        // true when the file existed on disk before writing
	Before    []byte      // pre-save disk bytes, nil if absent or larger than MaxFileSize
	After     []byte      // exact bytes written to disk
	Mode      fs.FileMode // file permission bits (e.g. 0o600, 0o755)
	Time      time.Time   // defaults to time.Now().UTC() when zero
}

type manifest struct {
	Version int     `json:"version"`
	Path    string  `json:"path"`
	Entries []Entry `json:"entries"` // newest first
}

const manifestVersion = 1

// Store manages local history on disk under a single root directory.
type Store struct {
	dir      string
	enabled  atomic.Bool
	onChange func([]string)

	ioMu sync.Mutex // serializes disk access between worker and readers

	qMu     sync.Mutex
	queue   []func()
	running bool
	idle    sync.WaitGroup
}

// New returns a local history store rooted at dir. An empty dir disables
// storage cleanly. onChange, if non-nil, is called after mutations with the
// affected canonical file paths (nil means all files, e.g. after Clear).
func New(dir string, enabled bool, onChange func([]string)) *Store {
	s := &Store{dir: dir, onChange: onChange}
	s.enabled.Store(enabled)
	return s
}

func (s *Store) Enabled() bool     { return s.dir != "" && s.enabled.Load() }
func (s *Store) SetEnabled(v bool) { s.enabled.Store(v) }

// enqueue appends fn to the ordered background worker queue.
func (s *Store) enqueue(fn func()) {
	s.qMu.Lock()
	s.queue = append(s.queue, fn)
	if !s.running {
		s.running = true
		s.idle.Add(1)
		go s.drain()
	}
	s.qMu.Unlock()
}

func (s *Store) drain() {
	defer s.idle.Done()
	for {
		s.qMu.Lock()
		if len(s.queue) == 0 {
			s.running = false
			s.qMu.Unlock()
			return
		}
		fn := s.queue[0]
		s.queue[0] = nil
		s.queue = s.queue[1:]
		s.qMu.Unlock()

		fn()
	}
}

// Flush waits until all queued mutations have finished.
func (s *Store) Flush() {
	s.idle.Wait()
}

// Record schedules recording a completed save. Oversized payloads are
// dropped before copying so saving large files does not allocate on the
// caller's thread.
func (s *Store) Record(rec Record) {
	if !s.Enabled() || rec.Path == "" {
		return
	}
	beforeOK := rec.HasBefore && rec.Before != nil && len(rec.Before) <= MaxFileSize
	afterOK := rec.After != nil && len(rec.After) <= MaxFileSize
	if !beforeOK && !afterOK {
		return
	}
	if beforeOK {
		rec.Before = bytes.Clone(rec.Before)
	} else {
		rec.HasBefore = false
		rec.Before = nil
	}
	if afterOK {
		rec.After = bytes.Clone(rec.After)
	} else {
		rec.After = nil
	}
	if rec.Time.IsZero() {
		rec.Time = time.Now().UTC()
	} else {
		rec.Time = rec.Time.UTC()
	}
	if rec.Source == "" {
		rec.Source = SourceSave
	}
	s.enqueue(func() {
		s.ioMu.Lock()
		changed, _ := s.recordLocked(rec)
		s.ioMu.Unlock()
		if changed && s.onChange != nil {
			s.onChange([]string{rec.Path})
		}
	})
}

// Move schedules migrating history entries when a file or directory is
// renamed or moved within KanCode.
func (s *Store) Move(from, to string) {
	if s.dir == "" || from == "" || to == "" || from == to {
		return
	}
	s.enqueue(func() {
		s.ioMu.Lock()
		moved := s.moveLocked(from, to)
		s.ioMu.Unlock()
		if len(moved) > 0 && s.onChange != nil {
			s.onChange(moved)
		}
	})
}

// PruneAsync schedules a background sweep removing histories whose newest
// entry is older than Retention and stray temporary files.
func (s *Store) PruneAsync() {
	if s.dir == "" {
		return
	}
	now := time.Now().UTC()
	s.enqueue(func() {
		s.ioMu.Lock()
		s.pruneLocked(now)
		s.ioMu.Unlock()
	})
}

// Prune runs retention pruning at timestamp now, waiting for completion.
func (s *Store) Prune(now time.Time) {
	if s.dir == "" {
		return
	}
	done := make(chan struct{})
	s.enqueue(func() {
		s.ioMu.Lock()
		s.pruneLocked(now.UTC())
		s.ioMu.Unlock()
		close(done)
	})
	<-done
}

// DeleteEntry removes one entry from path's local history.
func (s *Store) DeleteEntry(path, id string) error {
	if s.dir == "" || path == "" || id == "" {
		return nil
	}
	done := make(chan error, 1)
	s.enqueue(func() {
		s.ioMu.Lock()
		changed, err := s.deleteEntryLocked(path, id)
		s.ioMu.Unlock()
		if changed && s.onChange != nil {
			s.onChange([]string{path})
		}
		done <- err
	})
	return <-done
}

// Clear deletes all stored local history entries across all files.
func (s *Store) Clear() error {
	if s.dir == "" {
		return nil
	}
	done := make(chan error, 1)
	s.enqueue(func() {
		s.ioMu.Lock()
		err := s.clearLocked()
		s.ioMu.Unlock()
		if err == nil && s.onChange != nil {
			s.onChange(nil)
		}
		done <- err
	})
	return <-done
}

// Entries returns the stored entries for path, newest first.
func (s *Store) Entries(path string) ([]Entry, error) {
	if s.dir == "" || path == "" {
		return nil, nil
	}
	s.ioMu.Lock()
	defer s.ioMu.Unlock()
	m, ok, err := s.readManifestLocked(s.fileDir(path))
	if err != nil || !ok {
		return nil, err
	}
	return slices.Clone(m.Entries), nil
}

// Read returns the raw disk bytes stored for entry id of path.
func (s *Store) Read(path, id string) ([]byte, Entry, error) {
	if s.dir == "" || path == "" || id == "" {
		return nil, Entry{}, ErrNotFound
	}
	s.ioMu.Lock()
	defer s.ioMu.Unlock()
	dir := s.fileDir(path)
	m, ok, err := s.readManifestLocked(dir)
	if err != nil {
		return nil, Entry{}, err
	}
	if !ok {
		return nil, Entry{}, ErrNotFound
	}
	i := slices.IndexFunc(m.Entries, func(e Entry) bool { return e.ID == id })
	if i < 0 {
		return nil, Entry{}, ErrNotFound
	}
	e := m.Entries[i]
	data, err := readBlob(filepath.Join(dir, e.Hash+".gz"), e.Hash)
	if err != nil {
		return nil, Entry{}, err
	}
	return data, e, nil
}

// Files lists all files that currently have local history entries, sorted
// with the most recently recorded file first.
func (s *Store) Files() ([]FileSummary, error) {
	if s.dir == "" {
		return nil, nil
	}
	s.ioMu.Lock()
	defer s.ioMu.Unlock()
	des, err := os.ReadDir(s.dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []FileSummary
	for _, de := range des {
		if !de.IsDir() {
			continue
		}
		m, ok, err := s.readManifestLocked(filepath.Join(s.dir, de.Name()))
		if err != nil || !ok || len(m.Entries) == 0 || m.Path == "" {
			continue
		}
		out = append(out, FileSummary{
			Path:   m.Path,
			Latest: m.Entries[0].Time,
			Count:  len(m.Entries),
		})
	}
	slices.SortFunc(out, func(a, b FileSummary) int {
		return cmp.Or(b.Latest.Compare(a.Latest), cmp.Compare(a.Path, b.Path))
	})
	return out, nil
}

func (s *Store) fileDir(path string) string {
	sum := sha256.Sum256([]byte(path))
	return filepath.Join(s.dir, hex.EncodeToString(sum[:]))
}

func (s *Store) recordLocked(rec Record) (bool, error) {
	beforeOK := rec.HasBefore && rec.Before != nil && len(rec.Before) <= MaxFileSize
	afterOK := rec.After != nil && len(rec.After) <= MaxFileSize
	if !beforeOK && !afterOK {
		return false, nil
	}

	dir := s.fileDir(rec.Path)
	m, ok, err := s.readManifestLocked(dir)
	if err != nil {
		// Preserve an unreadable manifest instead of overwriting it and
		// pruning its snapshots.
		return false, err
	}
	if !ok {
		m = manifest{Version: manifestVersion, Path: rec.Path}
	}
	m.Version = manifestVersion
	m.Path = rec.Path

	var beforeHash, afterHash string
	if beforeOK {
		beforeHash = hashHex(rec.Before)
	}
	if afterOK {
		afterHash = hashHex(rec.After)
	}

	addedBefore := false
	changed := false

	// Capture the pre-save disk version when it differs from both the latest
	// recorded snapshot and the new version being written, so the user can
	// return to the state before their first edit or after an external change.
	if beforeOK && (!afterOK || beforeHash != afterHash) &&
		(len(m.Entries) == 0 || m.Entries[0].Hash != beforeHash) {
		if err := ensureBlob(dir, beforeHash, rec.Before); err != nil {
			return false, err
		}
		entry := Entry{
			ID:     newID(rec.Time.Add(-time.Millisecond)),
			Time:   rec.Time.Add(-time.Millisecond),
			Source: SourceBeforeSave,
			Hash:   beforeHash,
			Size:   len(rec.Before),
			Mode:   rec.Mode.Perm(),
		}
		m.Entries = append([]Entry{entry}, m.Entries...)
		addedBefore = true
		changed = true
	}

	if afterOK {
		// Skip writing a duplicate adjacent Save when content is unchanged.
		if rec.Source == SourceSave && len(m.Entries) > 0 && m.Entries[0].Hash == afterHash {
			// Nothing to add for After; Before (if any) still persists below.
		} else {
			if err := ensureBlob(dir, afterHash, rec.After); err != nil {
				return false, err
			}
			entry := Entry{
				ID:     newID(rec.Time),
				Time:   rec.Time,
				Source: rec.Source,
				Hash:   afterHash,
				Size:   len(rec.After),
				Mode:   rec.Mode.Perm(),
			}
			// Merge rapid consecutive ordinary saves only when no external
			// change (Before Save) occurred in between.
			if !addedBefore && rec.Source == SourceSave && len(m.Entries) > 0 &&
				m.Entries[0].Source == SourceSave &&
				rec.Time.Sub(m.Entries[0].Time) >= 0 &&
				rec.Time.Sub(m.Entries[0].Time) <= MergeWindow {
				m.Entries[0] = entry
			} else {
				m.Entries = append([]Entry{entry}, m.Entries...)
			}
			changed = true
		}
	}

	if !changed {
		return false, nil
	}

	if len(m.Entries) > MaxFileEntries {
		m.Entries = m.Entries[:MaxFileEntries]
	}
	if err := writeManifest(dir, m); err != nil {
		return false, err
	}
	pruneUnusedBlobs(dir, m.Entries)
	return true, nil
}

func (s *Store) deleteEntryLocked(path, id string) (bool, error) {
	dir := s.fileDir(path)
	m, ok, err := s.readManifestLocked(dir)
	if err != nil || !ok {
		return false, err
	}
	i := slices.IndexFunc(m.Entries, func(e Entry) bool { return e.ID == id })
	if i < 0 {
		return false, nil
	}
	m.Entries = slices.Delete(m.Entries, i, i+1)
	if len(m.Entries) == 0 {
		return true, os.RemoveAll(dir)
	}
	if err := writeManifest(dir, m); err != nil {
		return false, err
	}
	pruneUnusedBlobs(dir, m.Entries)
	return true, nil
}

func (s *Store) clearLocked() error {
	des, err := os.ReadDir(s.dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var errs []error
	for _, de := range des {
		if err := os.RemoveAll(filepath.Join(s.dir, de.Name())); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

func (s *Store) moveLocked(from, to string) []string {
	var moved []string

	// Fast path: exact file directory exists.
	srcDir := s.fileDir(from)
	if m, ok, err := s.readManifestLocked(srcDir); err == nil && ok && m.Path == from {
		if err := s.migrateFileLocked(srcDir, m, to); err == nil {
			moved = append(moved, from, to)
		}
		return moved
	}

	// Directory move: scan manifests for descendants under from.
	des, err := os.ReadDir(s.dir)
	if err != nil {
		return nil
	}
	type pendingMove struct {
		dir string
		m   manifest
		dst string
	}
	var todo []pendingMove
	prefix := filepath.Clean(from)
	for _, de := range des {
		if !de.IsDir() {
			continue
		}
		dir := filepath.Join(s.dir, de.Name())
		m, ok, err := s.readManifestLocked(dir)
		if err != nil || !ok || !withinPath(m.Path, prefix) {
			continue
		}
		dst := to + strings.TrimPrefix(m.Path, prefix)
		todo = append(todo, pendingMove{dir: dir, m: m, dst: dst})
	}
	for _, pm := range todo {
		if err := s.migrateFileLocked(pm.dir, pm.m, pm.dst); err == nil {
			moved = append(moved, pm.m.Path, pm.dst)
		}
	}
	return moved
}

func (s *Store) migrateFileLocked(srcDir string, src manifest, dstPath string) error {
	dstDir := s.fileDir(dstPath)
	if srcDir == dstDir {
		src.Path = dstPath
		return writeManifest(dstDir, src)
	}
	dst, ok, err := s.readManifestLocked(dstDir)
	if err != nil || !ok {
		src.Path = dstPath
		if err := writeManifest(srcDir, src); err != nil {
			return err
		}
		if err := os.Rename(srcDir, dstDir); err == nil {
			return nil
		}
		// Fall through to copy if rename fails (e.g. destination directory
		// exists as an empty/corrupt remnant).
		dst = manifest{Version: manifestVersion, Path: dstPath}
	}

	// Merge src entries into dst, copying referenced blobs first.
	if err := os.MkdirAll(dstDir, 0o700); err != nil {
		return err
	}
	for _, e := range src.Entries {
		if err := copyBlobIfMissing(srcDir, dstDir, e.Hash); err != nil {
			return err
		}
	}
	seen := make(map[string]bool, len(dst.Entries)+len(src.Entries))
	merged := make([]Entry, 0, len(dst.Entries)+len(src.Entries))
	for _, e := range append(dst.Entries, src.Entries...) {
		if seen[e.ID] {
			continue
		}
		seen[e.ID] = true
		merged = append(merged, e)
	}
	slices.SortFunc(merged, func(a, b Entry) int {
		return cmp.Or(b.Time.Compare(a.Time), cmp.Compare(b.ID, a.ID))
	})
	if len(merged) > MaxFileEntries {
		merged = merged[:MaxFileEntries]
	}
	dst.Version = manifestVersion
	dst.Path = dstPath
	dst.Entries = merged
	if err := writeManifest(dstDir, dst); err != nil {
		return err
	}
	pruneUnusedBlobs(dstDir, dst.Entries)
	_ = os.RemoveAll(srcDir)
	return nil
}

func (s *Store) pruneLocked(now time.Time) {
	des, err := os.ReadDir(s.dir)
	if err != nil {
		return
	}
	cutoff := now.Add(-Retention)
	for _, de := range des {
		p := filepath.Join(s.dir, de.Name())
		if !de.IsDir() {
			if strings.HasSuffix(de.Name(), ".tmp") {
				_ = os.Remove(p)
			}
			continue
		}
		m, ok, err := s.readManifestLocked(p)
		if err != nil {
			// Leave unreadable directories alone rather than deleting snapshots
			// on a transient error or damaged manifest.
			continue
		}
		if !ok {
			if kids, rerr := os.ReadDir(p); rerr == nil && len(kids) == 0 {
				_ = os.Remove(p)
			}
			continue
		}
		if len(m.Entries) == 0 || m.Entries[0].Time.Before(cutoff) {
			_ = os.RemoveAll(p)
			continue
		}
		pruneUnusedBlobs(p, m.Entries)
	}
}

func (s *Store) readManifestLocked(dir string) (manifest, bool, error) {
	data, err := os.ReadFile(filepath.Join(dir, "entries.json"))
	if errors.Is(err, fs.ErrNotExist) {
		return manifest{}, false, nil
	}
	if err != nil {
		return manifest{}, false, err
	}
	var m manifest
	if err := json.Unmarshal(data, &m); err != nil {
		return manifest{}, false, err
	}
	return m, true, nil
}

func writeManifest(dir string, m manifest) error {
	data, err := json.Marshal(m)
	if err != nil {
		return err
	}
	return writeFileAtomic(filepath.Join(dir, "entries.json"), data)
}

func ensureBlob(dir, hash string, raw []byte) error {
	dst := filepath.Join(dir, hash+".gz")
	if _, err := os.Stat(dst); err == nil {
		return nil
	}
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	if _, err := gz.Write(raw); err != nil {
		return err
	}
	if err := gz.Close(); err != nil {
		return err
	}
	return writeFileAtomic(dst, buf.Bytes())
}

func copyBlobIfMissing(srcDir, dstDir, hash string) error {
	dst := filepath.Join(dstDir, hash+".gz")
	if _, err := os.Stat(dst); err == nil {
		return nil
	}
	data, err := os.ReadFile(filepath.Join(srcDir, hash+".gz"))
	if err != nil {
		return err
	}
	return writeFileAtomic(dst, data)
}

func readBlob(path, wantHash string) ([]byte, error) {
	f, err := os.Open(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		return nil, err
	}
	defer gz.Close()
	data, err := io.ReadAll(io.LimitReader(gz, MaxFileSize+1))
	if err != nil {
		return nil, err
	}
	if len(data) > MaxFileSize {
		return nil, errors.New("localhistory: snapshot exceeds size limit")
	}
	if hashHex(data) != wantHash {
		return nil, errors.New("localhistory: snapshot checksum mismatch")
	}
	return data, nil
}

func pruneUnusedBlobs(dir string, entries []Entry) {
	keep := make(map[string]bool, len(entries))
	for _, e := range entries {
		keep[e.Hash+".gz"] = true
	}
	des, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, de := range des {
		name := de.Name()
		if name == "entries.json" {
			continue
		}
		if strings.HasSuffix(name, ".tmp") || (strings.HasSuffix(name, ".gz") && !keep[name]) {
			_ = os.Remove(filepath.Join(dir, name))
		}
	}
}

func writeFileAtomic(path string, data []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".lh-*.tmp")
	if err != nil {
		return err
	}
	tmp := f.Name()
	err = f.Chmod(0o600)
	if err == nil {
		_, err = f.Write(data)
	}
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(tmp, path)
	}
	if err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return syncDir(dir)
}

func hashHex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func newID(t time.Time) string {
	var b [4]byte
	_, _ = rand.Read(b[:])
	return fmt.Sprintf("%d-%x", t.UnixNano(), b)
}

func withinPath(p, dir string) bool {
	if p == dir {
		return true
	}
	if !strings.HasSuffix(dir, string(filepath.Separator)) {
		dir += string(filepath.Separator)
	}
	return strings.HasPrefix(p, dir)
}
