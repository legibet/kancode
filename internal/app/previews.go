package app

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/egoist/mygo"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/editor"
	"github.com/legibet/kancode/internal/document"
	"github.com/legibet/kancode/internal/host"
	"github.com/legibet/kancode/internal/preview"
)

// Previews are tabs like the others: images and PDFs open in tabs of
// their own, and a Markdown document shows its preview in its own tab
// (⇧⌘V) or in a tab beside it (⌘K V).

// viewerExts are the images the image viewer shows; SVG is text that
// opens there too, with its source a click away.
var viewerExts = []string{".png", ".jpg", ".jpeg", ".gif", ".webp", ".bmp", ".svg"}

func isViewerImage(p string) bool {
	return slices.Contains(viewerExts, strings.ToLower(path.Ext(p)))
}

func isPDF(p string) bool { return strings.EqualFold(path.Ext(p), ".pdf") }

// isMarkdown reports whether a text tab's document is Markdown.
func isMarkdown(t *Tab) bool {
	l := t.language()
	return l != nil && l.Name == "Markdown"
}

// openViewer opens an image or a PDF in a tab, reporting whether path is
// one; the group's tab of it is chosen if it has one.
func (sess *Session) openViewer(path string, opts openOptions) bool {
	kind := tabImage
	switch {
	case opts.asText || opts.at != nil:
		return false
	case isViewerImage(path):
	case isPDF(path):
		kind = tabPDF
	default:
		return false
	}
	g := opts.group
	if g == nil {
		g = sess.focused.Peek()
	}
	if i := g.find(func(t *Tab) bool { return t.kind == kind && t.path == path }); i >= 0 {
		if !opts.preview {
			g.tabs.Peek()[i].preview.Set(false)
		}
		g.sel.Set(i)
		return true
	}
	g.add(sess.viewerTab(kind, path, opts.preview), opts.preview)
	return true
}

// viewerTab makes the tab of an image or a PDF, which shows nothing until
// the machine has told of the file.
func (sess *Session) viewerTab(kind tabKind, path string, asPreview bool) *Tab {
	name := sess.machine.paths.Base(path)
	t := &Tab{id: sess.id(), kind: kind, path: path, title: func() string { return name },
		preview: ui.NewSignal(asPreview)}
	switch kind {
	case tabImage:
		t.image = ui.NewSignalFunc(preview.Image{}, func(a, b preview.Image) bool { return a.Key == b.Key })
		sess.readImage(t)
	case tabPDF:
		// Its web view is made as the tab first shows.
		var fetch func() (string, error)
		if m := sess.machine; !m.local {
			var mu sync.Mutex
			var release func()
			var closed bool
			t.pdfRelease = func() {
				mu.Lock()
				closed = true
				rel := release
				release = nil
				mu.Unlock()
				if rel != nil {
					rel()
				}
			}
			fetch = func() (string, error) {
				file, rel, err := m.app.pdfs.fetch(sess.ctx, m, path)
				if err != nil {
					return "", err
				}
				mu.Lock()
				if closed {
					mu.Unlock()
					rel()
					return "", context.Canceled
				}
				release = rel
				mu.Unlock()
				return file, nil
			}
		}
		t.pdf = preview.NewPDF(sess.win.native, path, fetch)
	}
	return t
}

// readImage asks the machine for the file of an image's tab, and shows it
// when it isn't what the tab shows already.
func (sess *Session) readImage(t *Tab) {
	shown, path := t.image.Peek().Key, t.path
	go func() {
		var img preview.Image
		if info, err := sess.machine.Stat(sess.ctx, path); err == nil {
			img = preview.ImageFile(sess.ctx, sess.machine.id, sess.machine, info)
		} else {
			img = preview.Image{Name: path, Key: "error:" + err.Error(), Load: func() ([]byte, error) { return nil, err }}
		}
		sess.win.native.Update(func() {
			switch {
			case sess.ctx.Err() != nil:
			case t.image.Peek().Key != shown:
				// Another answer came first, which may be the newer one.
				sess.readImage(t)
			default:
				t.image.Set(img)
			}
		})
	}()
}

const (
	pdfCacheMaxBytes = 128 << 20
	pdfCacheMaxAge   = 7 * 24 * time.Hour
)

// pdfCacheDir returns the directory holding cached remote PDFs, or ""
// when the cache directory is unavailable.
func pdfCacheDir() string {
	dir, err := mygo.App.Path(mygo.PathCache)
	if err != nil {
		return ""
	}
	return filepath.Join(dir, "PDFs")
}

// pdfCache bounds the local copies of remote PDFs under <PathCache>/PDFs
// by total size and idle age, while keeping files currently shown by open
// PDF tabs.
type pdfCache struct {
	dir      string
	maxBytes int64
	maxAge   time.Duration
	now      func() time.Time

	mu     sync.Mutex // guards active; never held across I/O
	active map[string]int
	ioMu   sync.Mutex // serializes local cache stat/write/prune off the main thread
}

func newPDFCache(dir string, maxBytes int64, maxAge time.Duration) *pdfCache {
	return &pdfCache{
		dir:      dir,
		maxBytes: maxBytes,
		maxAge:   maxAge,
		now:      time.Now,
		active:   map[string]int{},
	}
}

func (c *pdfCache) retain(file string) func() {
	c.mu.Lock()
	c.active[file]++
	c.mu.Unlock()
	var once sync.Once
	return func() {
		once.Do(func() {
			c.mu.Lock()
			if n := c.active[file]; n <= 1 {
				delete(c.active, file)
			} else {
				c.active[file] = n - 1
			}
			c.mu.Unlock()
		})
	}
}

func (c *pdfCache) isActive(file string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.active[file] > 0
}

// fetch copies the PDF at path from m into the cache directory and returns
// the local copy's path together with a release function to call when the
// tab closes. Its name tells the machine, and the file's path, size and
// time, so that a file that didn't change is copied once.
func (c *pdfCache) fetch(ctx context.Context, m *machine, path string) (string, func(), error) {
	dir := c.dir
	if dir == "" {
		base, err := mygo.App.Path(mygo.PathCache)
		if err != nil {
			return "", nil, err
		}
		dir = filepath.Join(base, "PDFs")
	}
	info, err := m.Stat(ctx, path)
	if err != nil {
		return "", nil, err
	}
	id := fmt.Sprintf("%s\x00%s\x00%d\x00%d", m.id, info.Path, info.Size, info.ModTime.UnixNano())
	file := filepath.Join(dir, fmt.Sprintf("%x.pdf", host.HashOf([]byte(id))))
	release := c.retain(file)

	c.ioMu.Lock()
	if _, err := os.Stat(file); err == nil {
		now := c.now()
		_ = os.Chtimes(file, now, now)
		c.ioMu.Unlock()
		return file, release, nil
	}
	c.ioMu.Unlock()

	f, err := m.ReadFile(ctx, path, host.Hash{})
	if err != nil {
		release()
		return "", nil, err
	}
	if !f.Exists {
		release()
		return "", nil, fs.ErrNotExist
	}

	c.ioMu.Lock()
	err = writeAtomic(file, f.Data)
	if err == nil {
		now := c.now()
		_ = os.Chtimes(file, now, now)
		c.pruneLocked(dir)
	}
	c.ioMu.Unlock()
	if err != nil {
		release()
		return "", nil, err
	}
	return file, release, nil
}

// pruneAsync removes stale or excess unreferenced PDFs on a background
// goroutine.
func (c *pdfCache) pruneAsync() {
	if c.dir == "" {
		return
	}
	go c.prune()
}

func (c *pdfCache) prune() {
	if c.dir == "" {
		return
	}
	c.ioMu.Lock()
	defer c.ioMu.Unlock()
	c.pruneLocked(c.dir)
}

type cachedPDF struct {
	path    string
	size    int64
	modTime time.Time
}

func (c *pdfCache) pruneLocked(dir string) {
	if dir == "" {
		return
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	now := c.now()
	cutoff := now.Add(-c.maxAge)
	var total int64
	var evictable []cachedPDF
	for _, de := range entries {
		if de.IsDir() {
			continue
		}
		name := de.Name()
		full := filepath.Join(dir, name)
		if strings.HasPrefix(name, ".state-") {
			_ = os.Remove(full)
			continue
		}
		if !strings.EqualFold(filepath.Ext(name), ".pdf") {
			continue
		}
		fi, err := de.Info()
		if err != nil || !fi.Mode().IsRegular() {
			continue
		}
		active := c.isActive(full)
		if !active && c.maxAge > 0 && fi.ModTime().Before(cutoff) {
			if err := os.Remove(full); err == nil || errors.Is(err, fs.ErrNotExist) {
				continue
			}
			total += fi.Size()
			continue
		}
		total += fi.Size()
		if !active {
			evictable = append(evictable, cachedPDF{path: full, size: fi.Size(), modTime: fi.ModTime()})
		}
	}
	if c.maxBytes <= 0 || total <= c.maxBytes {
		return
	}
	slices.SortFunc(evictable, func(a, b cachedPDF) int {
		if d := a.modTime.Compare(b.modTime); d != 0 {
			return d
		}
		return cmp.Compare(a.path, b.path)
	})
	for _, item := range evictable {
		if total <= c.maxBytes {
			break
		}
		if c.isActive(item.path) {
			continue
		}
		if err := os.Remove(item.path); err == nil || errors.Is(err, fs.ErrNotExist) {
			total -= item.size
		}
	}
}

// reloadImages asks again for the images in or under dir, as a watch
// hints that something there changed: their keys follow the files' size
// and time, so only those that changed are read again.
func (sess *Session) reloadImages(dir string) {
	sess.eachTab(func(t *Tab) {
		if t.kind == tabImage && sess.machine.within(dir, t.path) {
			sess.readImage(t)
		}
	})
}

func (sess *Session) imageView(t *Tab) {
	var opts preview.ImageViewerOptions
	if strings.EqualFold(path.Ext(t.path), ".svg") {
		opts.OnViewSource = func() { sess.openFile(t.path, openOptions{asText: true}) }
	}
	preview.ImageViewer(t.image.Get, opts).Style(grow, s.Width(s.Fill))
}

// markdownView shows the preview of a Markdown document: in its own text
// tab, or in a tab beside the editor it follows.
func (sess *Session) markdownView(t *Tab, doc *document.Document) {
	if t.mdScroll == nil {
		t.mdScroll = ui.NewScrollState()
	}
	// The editor a preview beside its source follows, as tabs open, close
	// and move; none for a preview in place of its editor.
	source := func() *editor.State { return nil }
	if t.kind == tabMarkdown {
		source = ui.NewMemo(func() *editor.State { return sess.sourceOf(t) }).Get
	}
	// Links and images resolve against the file's folder, which a rename
	// moves: the preview follows it, scrolled as it was. They stay in the
	// worktree, or for a file outside it, in the file's own folder.
	ui.DynamicOn(doc.Path().Get, func(path string) {
		src := preview.MarkdownSource{
			Buffer:  doc.Buffer(),
			Version: doc.Version().Get,
			Scope:   sess.machine.id,
			Files:   sess.machine,
			Paths:   sess.machine.paths,
			Path:    path,
		}
		if _, ok := sess.relWithin(path); ok {
			src.Root = sess.root
		}
		md := preview.Markdown(src, preview.MarkdownOptions{
			Scroll: t.mdScroll,
			OnOpen: func(path, fragment string) { sess.openLinked(path, fragment) },
			OnScroll: func(ratio float64) {
				// The editor beside it follows the preview, as far as a ratio
				// tells.
				if ed := ui.Untrack(source); ed != nil {
					ed.SetScrollY(ratio * max(0, ed.LineTop(ed.Buffer.LineCount())-ed.ViewportHeight()))
				}
			},
		})
		md.Focusable().FocusRing(false).Style(grow, s.Width(s.Fill))
		// "@" lists its headings, and the keyboard comes back to it.
		t.md = md
		ui.OnCleanup(func() {
			if t.md == md {
				t.md = nil
			}
		})
		if t.wantFocus {
			t.wantFocus = false
			md.AutoFocus(ui.FocusOptions{PreventScroll: true})
		}
		// The place a link asked for shows once the preview's views are made,
		// as the batch making this one ends.
		if name := t.mdReveal; name != "" {
			t.mdReveal = ""
			sess.win.ctx.Post(func() { md.RevealAnchor(name) })
		}
		// The preview beside an editor follows its caret.
		if t.kind == tabMarkdown {
			ui.Watch(func() int {
				if ed := source(); ed != nil {
					return ed.CursorPos().Line
				}
				return -1
			}, func(line, _ int) {
				if line >= 0 {
					md.RevealLine(line)
				}
			})
		}
	})
}

// togglePreview shows the focused Markdown tab's preview in its place, or
// its source again.
func (w *Window) togglePreview() {
	t := ui.Untrack(w.session.Peek().focused.Peek().active)
	switch {
	case t == nil:
	case t.kind == tabMarkdown:
		// A preview beside its source goes back to it.
		w.session.Peek().closeTab(w.session.Peek().focused.Peek(), w.session.Peek().focused.Peek().sel.Peek())
	case t.editor != nil && isMarkdown(t):
		// The keyboard goes to what shows, for ⇧⌘V to come back.
		t.wantFocus = true
		t.mdPreview.Set(!t.mdPreview.Peek())
	}
}

// previewToSide opens the focused Markdown tab's preview in the group to
// its right, making one if there is none, and leaves the keyboard in the
// editor, as VS Code does.
func (sess *Session) previewToSide() {
	g := sess.focused.Peek()
	t := ui.Untrack(g.active)
	if t == nil || t.editor == nil || !isMarkdown(t) {
		return
	}
	groups := sess.groups.Peek()
	i := slices.Index(groups, g)
	var right *Group
	if i+1 < len(groups) {
		right = groups[i+1]
	} else {
		right = sess.addGroup(g)
	}
	if j := right.find(func(p *Tab) bool { return p.kind == tabMarkdown && p.doc == t.doc }); j >= 0 {
		right.sel.Set(j)
		return
	}
	right.add(sess.markdownTab(t.doc), false)
	t.focus()
}

// sourceOf returns the editor the preview tab t follows, as one ⌘K V
// opened: that of a tab of its document in the group to its left, its
// chosen one first; nil for none. A binding reading it follows the groups
// and their tabs.
func (sess *Session) sourceOf(t *Tab) *editor.State {
	groups := sess.groups.Get()
	i := slices.IndexFunc(groups, func(g *Group) bool { return slices.Contains(g.tabs.Get(), t) })
	if i < 1 {
		return nil
	}
	left := groups[i-1]
	of := func(x *Tab) bool { return x.kind == tabText && x.doc == t.doc }
	if x := left.active(); x != nil && of(x) {
		return x.editor
	}
	if j := slices.IndexFunc(left.tabs.Get(), of); j >= 0 {
		return left.tabs.Get()[j].editor
	}
	return nil
}

// markdownTab makes a tab showing doc's preview, which follows the editor
// of doc beside it (sourceOf).
func (sess *Session) markdownTab(doc *document.Document) *Tab {
	doc.Retain()
	return &Tab{
		id: sess.id(), kind: tabMarkdown, path: doc.Path().Peek(),
		title:   func() string { return "Preview " + docTitle(doc) },
		preview: ui.NewSignal(false),
		doc:     doc,
	}
}

// openLinked opens a file a preview links to: Markdown as a preview in
// the focused group, at the heading the link names; others as files.
func (sess *Session) openLinked(file, fragment string) {
	if ext := path.Ext(file); !strings.EqualFold(ext, ".md") && !strings.EqualFold(ext, ".markdown") {
		sess.openFile(file, openOptions{})
		return
	}
	g := sess.focused.Peek()
	sess.machine.whenRestored(func() {
		sess.machine.docs.Open(file, func(doc *document.Document, err error) {
			if err != nil {
				return
			}
			defer doc.Release()
			if sess.ctx.Err() != nil || !slices.Contains(sess.groups.Peek(), g) {
				return
			}
			t := sess.markdownTab(doc)
			t.mdReveal = fragment
			g.add(t, false)
		})
	})
}

func init() {
	activeMarkdown := func(w *Window) bool {
		t := ui.Untrack(w.session.Peek().focused.Peek().active)
		return t != nil && (t.kind == tabMarkdown || t.editor != nil && isMarkdown(t))
	}
	register(
		&command{id: "markdown.togglePreview", category: "Markdown", title: "Toggle Preview",
			enabled: activeMarkdown, run: (*Window).togglePreview},
		&command{id: "markdown.showPreviewToSide", category: "Markdown", title: "Open Preview to the Side",
			enabled: activeMarkdown, run: func(w *Window) { w.session.Peek().previewToSide() }},
	)
}
