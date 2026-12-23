package symbols

import (
	"cmp"
	"iter"
	"os"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"
)

// maxFileSize is the largest file the index parses. Larger ones are mostly
// generated tables: a 4 MB Go file takes half a second and 150 MB of
// allocations to parse, for symbols nobody looks up.
const maxFileSize = 1 << 20

// Index is the symbols of a workspace's files. It parses files in the
// background with a few goroutines, keeps only a compact table of each
// file's symbols (the syntax tree is dropped as soon as the symbols are
// out), and reads a file again only when its size or modification time
// changed. Its methods may be called from any goroutine.
type Index struct {
	workers int

	mu      sync.Mutex
	files   map[string]*fileSymbols
	queue   []string
	queued  map[string]bool
	gen     map[string]uint64 // the latest request for each path not yet answered
	seq     uint64
	running int
	idle    *sync.Cond // running reached 0 with an empty queue
	closed  bool
}

// fileSymbols is what the index keeps of a file.
type fileSymbols struct {
	path     string
	size     int64
	modTime  time.Time
	hasError bool // the parse failed, or recovered from errors
	symbols  []entry
}

// entry is a symbol as the index keeps it: no range and no children.
type entry struct {
	name, container string
	kind            Kind
	line, col       uint32 // where the name starts
	offset          uint32
}

// WorkspaceSymbol is a symbol of the workspace and where its name is.
type WorkspaceSymbol struct {
	Name      string
	Kind      Kind
	Container string
	Path      string
	Pos       Pos // the start of the name
	Offset    int // the byte the name starts at
}

// NewIndex returns an empty index that parses with at most workers
// goroutines at a time, or a quarter of the CPUs when workers is 0, so that
// indexing stays in the background of the app.
func NewIndex(workers int) *Index {
	if workers <= 0 {
		workers = max(1, runtime.NumCPU()/4)
	}
	ix := &Index{
		workers: workers,
		files:   map[string]*fileSymbols{},
		queued:  map[string]bool{},
		gen:     map[string]uint64{},
	}
	ix.idle = sync.NewCond(&ix.mu)
	return ix
}

// Update has the index read the file at path again, in the background, if
// it changed since it was last read. Call it for each file of the
// workspace, and again when the watcher reports a change; a file that no
// longer exists is dropped. Files without symbols (see Supported) are
// ignored.
func (ix *Index) Update(path string) {
	if languageFor(path) == nil {
		return
	}
	ix.mu.Lock()
	defer ix.mu.Unlock()
	if ix.closed {
		return
	}
	ix.seq++
	ix.gen[path] = ix.seq
	if !ix.queued[path] {
		ix.queued[path] = true
		ix.queue = append(ix.queue, path)
	}
	if ix.running < ix.workers {
		ix.running++
		go ix.work()
	}
}

// Remove drops the symbols of the file at path, as when it is deleted or
// leaves the workspace's files.
func (ix *Index) Remove(path string) {
	ix.mu.Lock()
	defer ix.mu.Unlock()
	delete(ix.files, path)
	// A parse of it under way is not stored (see work).
	delete(ix.gen, path)
}

// Close stops indexing and drops the symbols.
func (ix *Index) Close() {
	ix.mu.Lock()
	defer ix.mu.Unlock()
	ix.closed = true
	ix.files, ix.queue, ix.queued, ix.gen = nil, nil, nil, nil
}

// Wait blocks until the index has read every file it was asked to, or
// is closed.
func (ix *Index) Wait() {
	ix.mu.Lock()
	defer ix.mu.Unlock()
	for ix.running > 0 {
		ix.idle.Wait()
	}
}

// work reads the queued files until there are none left.
func (ix *Index) work() {
	ix.mu.Lock()
	defer ix.mu.Unlock()
	for len(ix.queue) > 0 && !ix.closed {
		path := ix.queue[0]
		ix.queue = ix.queue[1:]
		delete(ix.queued, path)
		gen, ok := ix.gen[path]
		if !ok {
			continue // removed since
		}
		old := ix.files[path]
		ix.mu.Unlock()
		fs := readFile(path, old)
		ix.mu.Lock()
		// Store the result only if nothing about the file was asked since:
		// a later Update queued it again, and a Remove dropped it.
		if !ix.closed && ix.gen[path] == gen {
			delete(ix.gen, path)
			if fs == nil {
				delete(ix.files, path)
			} else {
				ix.files[path] = fs
			}
		}
	}
	ix.running--
	if ix.running == 0 {
		ix.idle.Broadcast()
	}
}

// readFile returns the symbols of the file at path: old if the file is as
// it was when old was read, nil if it is gone.
func readFile(path string, old *fileSymbols) *fileSymbols {
	fi, err := os.Stat(path)
	if err != nil || !fi.Mode().IsRegular() {
		return nil
	}
	if old != nil && old.size == fi.Size() && old.modTime.Equal(fi.ModTime()) {
		return old
	}
	fs := &fileSymbols{path: path, size: fi.Size(), modTime: fi.ModTime()}
	if fi.Size() > maxFileSize {
		// Unread: lookups from it fall back to text search.
		fs.hasError = true
		return fs
	}
	src, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	syms, hasError := parseOutline(languageFor(path), src)
	fs.symbols, fs.hasError = flatten(nil, syms), hasError
	return fs
}

// flatten appends the symbols of a tree to dst in source order.
func flatten(dst []entry, syms []Symbol) []entry {
	for _, s := range syms {
		p := s.Selection.StartPos
		dst = append(dst, entry{
			name:      s.Name,
			container: s.Container,
			kind:      s.Kind,
			line:      uint32(p.Line),
			col:       uint32(p.Col),
			offset:    uint32(s.Selection.Start),
		})
		dst = flatten(dst, s.Children)
	}
	return dst
}

func (fs *fileSymbols) symbol(e entry) WorkspaceSymbol {
	return WorkspaceSymbol{
		Name:      e.name,
		Kind:      e.kind,
		Container: e.container,
		Path:      fs.path,
		Pos:       Pos{Line: int(e.line), Col: int(e.col)},
		Offset:    int(e.offset),
	}
}

// Symbols iterates over the symbols of every indexed file, in no
// particular order, for Quick Open to rank. It works on the files as they
// were when it started, and holds no lock while yielding.
func (ix *Index) Symbols() iter.Seq[WorkspaceSymbol] {
	return func(yield func(WorkspaceSymbol) bool) {
		ix.mu.Lock()
		files := make([]*fileSymbols, 0, len(ix.files))
		for _, fs := range ix.files {
			files = append(files, fs)
		}
		ix.mu.Unlock()
		for _, fs := range files {
			for _, e := range fs.symbols {
				if !yield(fs.symbol(e)) {
					return
				}
			}
		}
	}
}

// Definition finds the definitions of name for Go to Definition on it in
// the file at path. open holds, by path, the outlines of documents open in
// editors whose text may differ from the disk's: they count for their
// files instead of what the index read, so that positions are those of
// the text the user sees. That of the file at path counts even when the
// index doesn't hold the file, as for an untitled document; those of
// other files only for files the index holds.
//
// It returns the candidates: jump to the only one, let the user choose
// among several. None means the lookup cannot answer for sure (no
// definition is known, the file is not indexed yet, or it does not parse
// cleanly, which a grammar lagging behind the language makes common) and
// the app falls back to a text search. Definitions in the file itself win
// over those of other files; names are never resolved further than that.
func (ix *Index) Definition(path, name string, open map[string]Outline) []WorkspaceSymbol {
	var same []WorkspaceSymbol
	if o, ok := open[path]; ok {
		if o.HasError {
			return nil
		}
		same = outlineDefinitions(path, name, o.Symbols, nil)
	} else {
		ix.mu.Lock()
		fs := ix.files[path]
		ix.mu.Unlock()
		if fs == nil || fs.hasError {
			return nil
		}
		same = fs.definitions(name, nil)
	}
	if len(same) > 0 {
		return same
	}

	ix.mu.Lock()
	files := make([]*fileSymbols, 0, len(ix.files))
	for _, fs := range ix.files {
		files = append(files, fs)
	}
	ix.mu.Unlock()
	var all []WorkspaceSymbol
	for _, fs := range files {
		switch o, ok := open[fs.path]; {
		case fs.path == path:
		case ok:
			all = outlineDefinitions(fs.path, name, o.Symbols, all)
		default:
			all = fs.definitions(name, all)
		}
	}
	slices.SortFunc(all, func(a, b WorkspaceSymbol) int {
		return cmp.Or(strings.Compare(a.Path, b.Path), cmp.Compare(a.Offset, b.Offset))
	})
	return all
}

// definitions appends the definitions of name in the file to dst.
func (fs *fileSymbols) definitions(name string, dst []WorkspaceSymbol) []WorkspaceSymbol {
	for _, e := range fs.symbols {
		if e.name == name && isDefinition(e.kind) {
			dst = append(dst, fs.symbol(e))
		}
	}
	return dst
}

// outlineDefinitions appends the definitions of name among the symbols of
// the outline of the file at path, and those inside them, to dst.
func outlineDefinitions(path, name string, syms []Symbol, dst []WorkspaceSymbol) []WorkspaceSymbol {
	for _, s := range syms {
		if s.Name == name && isDefinition(s.Kind) {
			dst = append(dst, WorkspaceSymbol{Name: s.Name, Kind: s.Kind, Container: s.Container, Path: path, Pos: s.Selection.StartPos, Offset: s.Selection.Start})
		}
		dst = outlineDefinitions(path, name, s.Children, dst)
	}
	return dst
}

// isDefinition reports whether symbols of a kind define their names for
// Go to Definition: constructors repeat their class's name, and headings
// are not code.
func isDefinition(k Kind) bool {
	return k != KindConstructor && k != KindHeading
}
