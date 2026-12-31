package preview

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"weak"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/editor"
	"github.com/egoist/mygo/ui/markdown/parser"
	"github.com/legibet/kancode/internal/host"
)

func TestResolveLocal(t *testing.T) {
	const root, doc = "/work", "/work/docs/guide.md"
	cases := []struct {
		dest, path, frag string
		ok               bool
	}{
		{"img/a.png", "/work/docs/img/a.png", "", true},
		{"./a.md#install", "/work/docs/a.md", "install", true},
		{"/README.md", "/work/README.md", "", true},
		{"../README.md?raw=1", "/work/README.md", "", true},
		{"my%20file.png", "/work/docs/my file.png", "", true},
		{`a\b.png`, `/work/docs/a\b.png`, "", true},
		{"../../etc/passwd", "", "", false},
		{"../../workshop/a.png", "", "", false},
		{"/../x", "", "", false},
		{"https://example.com/a.png", "", "", false},
		{"//example.com/a.png", "", "", false},
		{"file:///etc/passwd", "", "", false},
		{"#heading", "", "", false},
	}
	for _, c := range cases {
		path, frag, ok := resolveLocal(host.POSIX, root, doc, c.dest)
		if ok != c.ok || path != c.path || frag != c.frag {
			t.Errorf("%q: got %q #%q, %v", c.dest, path, frag, ok)
		}
	}
	// An untitled document has no directory to resolve in.
	if _, _, ok := resolveLocal(host.POSIX, "", "", "a.png"); ok {
		t.Error("resolved a path of an untitled document")
	}
}

// diskFiles is a machine whose files are this one's, counting what is
// asked of it.
type diskFiles struct {
	host.Files
	stats, reads atomic.Int32
}

func (d *diskFiles) Stat(_ context.Context, path string) (host.FileInfo, error) {
	d.stats.Add(1)
	real, err := filepath.EvalSymlinks(path)
	if err != nil {
		return host.FileInfo{}, err
	}
	fi, err := os.Stat(real)
	if err != nil {
		return host.FileInfo{}, err
	}
	return host.FileInfo{Path: real, Dir: fi.IsDir(), Regular: fi.Mode().IsRegular(), Size: fi.Size(), ModTime: fi.ModTime()}, nil
}

func (d *diskFiles) ReadFile(_ context.Context, path string, _ host.Hash) (host.File, error) {
	d.reads.Add(1)
	real, err := filepath.EvalSymlinks(path)
	if err != nil {
		return host.File{}, err
	}
	data, err := os.ReadFile(real)
	return host.File{Path: real, Exists: err == nil, Data: data, Size: int64(len(data))}, err
}

// tempDir returns a temporary directory by its identity: macOS keeps
// them behind a symlink.
func tempDir(t *testing.T) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return dir
}

const readme = `---
title: Demo
---

<!-- comment -->

<p align="center">
  <img src="logo.png" width="96" alt="Logo">
</p>

<h1 align="center">Demo</h1>

<p align="center">
  <a href="https://example.com"><img src="https://img.shields.io/badge/a-b-blue" alt="Badge A"></a>
  <a href="LICENSE"><img src="badge.svg" alt="Badge B"></a>
</p>

## Intro

Some text, a [guide](docs/guide.md#install), [the web](https://go.dev) and [intro](#intro).

> [!NOTE]
> Useful information.

<details>
<summary>More</summary>

Hidden **text**.

</details>

## Intro

| A | B |
| - | - |
| 1 | 2 |

<script>alert(1)</script>
`

func TestAnalyze(t *testing.T) {
	d := parser.New(previewExtensions)
	d.Set(readme)
	a := analyze(d, readme)
	if got, want := strings.Count(a.shown, "\n"), strings.Count(readme, "\n"); got != want {
		t.Fatalf("shown has %d lines, the source %d", got, want)
	}
	if strings.Contains(a.shown, "<!--") {
		t.Error("the comment shows")
	}
	if len(a.regions) != 1 || len(a.regions[0].bodies) != 1 || a.regions[0].bodies[0] != "Hidden **text**." {
		t.Fatalf("regions: %+v", a.regions)
	}
	if !strings.Contains(a.shown, "~~~"+regionLang) || strings.Contains(a.shown, "<details>") {
		t.Errorf("the region isn't fenced:\n%s", a.shown)
	}
	var slugs []string
	for _, h := range a.headings {
		slugs = append(slugs, h.Slug)
	}
	if !slices.Equal(slugs, []string{"intro", "intro-1"}) {
		t.Errorf("slugs = %v", slugs)
	}
	if a.headings[0].Line != strings.Count(readme[:strings.Index(readme, "## Intro")], "\n") {
		t.Errorf("heading line = %d", a.headings[0].Line)
	}
}

func TestHTMLSubset(t *testing.T) {
	for _, h := range []string{"<script>x</script>", "<iframe src=x>", "<table><tr><td>a</td></tr></table>", `<p><img src=a onerror="x"><style>p{}</style></p>`} {
		if _, ok := parseHTML(h); ok {
			t.Errorf("%q shows", h)
		}
	}
	root, ok := parseHTML(`<p align="center"><a href="https://x"><img src="a.svg" alt="A"></a> <picture><source media="(prefers-color-scheme: dark)" srcset="d.png 2x"><img src="l.png" alt="L" width="40"></picture><br><img src="c.png"></p>`)
	if !ok {
		t.Fatal("README HTML doesn't show")
	}
	p := root.kids[0]
	if alignOf(p, alignLeft) != alignCenter {
		t.Error("align ignored")
	}
	items, ok := imageRun(p.kids)
	if !ok || len(items) != 4 {
		t.Fatalf("images = %+v", items)
	}
	if items[0].href != "https://x" || items[1].dark != "d.png" || items[1].width != "40" || !items[2].brk {
		t.Errorf("images = %+v", items)
	}
	if _, ok := imageRun([]*hnode{{text: "words"}, {tag: "img"}}); ok {
		t.Error("text made a row of images")
	}
	if got := inlineMarkdown([]*hnode{{tag: "b", kids: []*hnode{{text: "a*b"}}}, {text: "\n  c "}, {tag: "a", attrs: map[string]string{"href": "x y"}, kids: []*hnode{{text: "d"}}}}); got != `<b>a\*b</b> c [d](<x%20y>)` {
		t.Errorf("inline Markdown = %q", got)
	}
}

func TestParagraphHTML(t *testing.T) {
	d := parser.New(previewExtensions)
	d.Set("[![A](a.svg)](https://a) ![B](b.png \"T\")\n\nText ![C](c.png)\n")
	var paras []int
	for j := range d.Children(0) {
		paras = append(paras, j)
	}
	h, ok := paragraphHTML(d, paras[0])
	if !ok {
		t.Fatal("badges aren't images")
	}
	root, _ := parseHTML(h)
	items, ok := imageRun(root.kids)
	if !ok || len(items) != 2 || items[0].href != "https://a" || items[1].title != "T" {
		t.Errorf("items = %+v from %q", items, h)
	}
	if _, ok := paragraphHTML(d, paras[1]); ok {
		t.Error("text with an image made a row of images")
	}
}

func TestMarkdownDollarMath(t *testing.T) {
	cases := []struct {
		src  string
		want []string
	}{
		{"Use $HOME/$USER for config.", nil},
		{"Export $HOME,$PATH before running.", nil},
		{"Evaluate $x + y = z$ inline.", []string{"x + y = z"}},
	}
	for _, c := range cases {
		d := parser.New(previewExtensions)
		d.Set(c.src)
		var got []string
		for i := range d.Len() {
			for _, in := range d.Inlines(i) {
				if in.Kind == parser.Math {
					if in.Display {
						t.Errorf("%q: got display math %q, want inline only", c.src, in.Text)
					}
					got = append(got, in.Text)
				}
			}
		}
		if !slices.Equal(got, c.want) {
			t.Errorf("%q: inline math = %q, want %q", c.src, got, c.want)
		}
	}
}

func TestBlockingFeatures(t *testing.T) {
	got := blockingFeatures([]string{"@keyframes", "filter", "selector #m [data-look]", "<foreignObject>", "@font-face"})
	if !slices.Equal(got, []string{"<foreignObject>", "@font-face"}) {
		t.Errorf("blocking = %v", got)
	}
}

// fakePage renders sources as small SVGs, counting what it renders.
type fakePage struct {
	jobs   *atomic.Int32
	closed *atomic.Int32
	fail   bool
}

func (p fakePage) render(_ context.Context, jobs []renderJob) ([]renderOutput, error) {
	p.jobs.Add(int32(len(jobs)))
	if p.fail {
		return nil, errors.New("stuck")
	}
	out := make([]renderOutput, len(jobs))
	for i, j := range jobs {
		if j.Src == "bad" {
			out[i] = renderOutput{Err: "Parse error"}
			continue
		}
		out[i] = renderOutput{SVG: `<svg xmlns="http://www.w3.org/2000/svg" width="20" height="10" viewBox="0 -800 2000 1000"><rect width="10" height="10"/></svg>`, ViewBox: []float64{0, -800, 2000, 1000}}
	}
	return out, nil
}

func (p fakePage) close() { p.closed.Add(1) }

func TestRendererCache(t *testing.T) {
	var jobs, opened, closed atomic.Int32
	fail := false
	s := newRenderService(func() (renderPage, error) {
		opened.Add(1)
		return fakePage{jobs: &jobs, closed: &closed, fail: fail}, nil
	})
	s.idle = 20 * time.Millisecond
	render := func(k renderKey) *rendered {
		ch := make(chan *rendered, 1)
		s.request(k, func(r *rendered) { ch <- r })
		select {
		case r := <-ch:
			return r
		case <-time.After(2 * time.Second):
			t.Fatal("no result")
			return nil
		}
	}

	k := renderKey{kind: renderInlineMath, src: "x^2"}
	var wg sync.WaitGroup
	for range 5 {
		wg.Go(func() {
			if r := render(k); r.err != nil || r.svg == nil {
				t.Errorf("result = %+v", r)
			}
		})
	}
	wg.Wait()
	if jobs.Load() != 1 {
		t.Errorf("rendered %d times, want once", jobs.Load())
	}
	r, ok := s.cached(k)
	if !ok || r.w != 2 || r.h != 1 || r.depth < 0.19 || r.depth > 0.21 {
		t.Errorf("cached = %+v, %v", r, ok)
	}
	if r := render(renderKey{kind: renderMermaid, src: "bad"}); r.err == nil || r.err.Error() != "Parse error" {
		t.Errorf("error = %v", r.err)
	}
	// Idle, the page closes; asked again, it opens again.
	deadline := time.Now().Add(2 * time.Second)
	for closed.Load() == 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if closed.Load() != 1 {
		t.Fatalf("the idle page didn't close")
	}
	render(renderKey{kind: renderMath, src: "y"})
	if opened.Load() != 2 {
		t.Errorf("opened %d pages", opened.Load())
	}
	// A page failing is closed, and its sources fail.
	running := func() bool {
		s.mu.Lock()
		defer s.mu.Unlock()
		return s.running
	}
	for running() && time.Now().Before(deadline.Add(2*time.Second)) {
		time.Sleep(5 * time.Millisecond)
	}
	fail = true
	if r := render(renderKey{kind: renderMath, src: "z"}); r.err == nil {
		t.Error("a stuck page rendered")
	}

	// The cache keeps the most recent results.
	for i := range renderCacheEntries + 10 {
		s.finish(renderKey{kind: renderMath, src: itoa(i)}, &rendered{cost: 1})
	}
	if _, ok := s.cached(renderKey{kind: renderMath, src: "0"}); ok {
		t.Error("the oldest result is kept beyond the cap")
	}
	if _, ok := s.cached(renderKey{kind: renderMath, src: itoa(renderCacheEntries + 9)}); !ok {
		t.Error("the newest result is gone")
	}
}

func pngBytes(w, h int) []byte {
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	img.SetNRGBA(0, 0, color.NRGBA{255, 0, 0, 128})
	var b bytes.Buffer
	png.Encode(&b, img)
	return b.Bytes()
}

func TestPictureCache(t *testing.T) {
	c := newPictureCache(10 * 10 * 4 * 2)
	var reads atomic.Int32
	img := func(key string) Image {
		return Image{Name: key + ".png", Key: key, Load: func() ([]byte, error) { reads.Add(1); return pngBytes(10, 10), nil }}
	}
	kept := func(key string) bool {
		_, ok := c.get(pictureKey{key: key, side: 4096})
		return ok
	}
	p, err := c.load(img("a"), 4096)
	if err != nil || p.w != 10 || p.format != "PNG" {
		t.Fatalf("picture = %+v, %v", p, err)
	}
	c.load(img("a"), 4096)
	if reads.Load() != 1 {
		t.Error("a kept picture was read again")
	}
	c.load(img("b"), 4096)
	c.load(img("c"), 4096)
	if kept("a") {
		t.Error("the cache holds more than its limit")
	}
	if !kept("c") {
		t.Error("the newest picture is gone")
	}
	svg, err := decodePicture("x.svg", []byte(`<svg xmlns="http://www.w3.org/2000/svg" width="8" height="4"><foreignObject/></svg>`), 4096)
	if err != nil || svg.format != "SVG" || svg.w != 8 || len(svg.missing) == 0 {
		t.Errorf("svg = %+v, %v", svg, err)
	}
	if _, err := decodePicture("x.png", []byte("not an image"), 4096); err == nil {
		t.Error("garbage decoded")
	}
}

func TestImageFile(t *testing.T) {
	c := newPictureCache(1 << 20)
	path := filepath.Join(tempDir(t), "a.png")
	os.WriteFile(path, pngBytes(10, 10), 0o644)
	here, there := &diskFiles{}, &diskFiles{}
	image := func(scope string, files host.Files) Image {
		t.Helper()
		info, err := files.Stat(t.Context(), path)
		if err != nil {
			t.Fatal(err)
		}
		return ImageFile(t.Context(), scope, files, info)
	}
	for range 2 {
		if p, err := c.load(image("box", here), 4096); err != nil || p.w != 10 {
			t.Fatalf("picture = %+v, %v", p, err)
		}
	}
	if n := here.reads.Load(); n != 1 {
		t.Errorf("read an unchanged file %d times", n)
	}
	// Reconnecting to the same host scope reuses the cached image without
	// reading again.
	reconnected := &diskFiles{}
	if p, err := c.load(image("box", reconnected), 4096); err != nil || p.w != 10 || reconnected.reads.Load() != 0 {
		t.Errorf("reconnected read %d times, %+v, %v", reconnected.reads.Load(), p, err)
	}
	// Another machine's file is another, the same as its path, size and
	// time may be.
	if _, err := c.load(image("other", there), 4096); err != nil || there.reads.Load() != 1 {
		t.Errorf("the other machine's file was read %d times, %v", there.reads.Load(), err)
	}
	// A closed host.Files implementation is not retained by the cache.
	closedRef := func() weak.Pointer[diskFiles] {
		closed := &diskFiles{}
		if _, err := c.load(image("closed-host", closed), 4096); err != nil {
			t.Fatal(err)
		}
		return weak.Make(closed)
	}()
	for deadline := time.Now().Add(3 * time.Second); closedRef.Value() != nil && time.Now().Before(deadline); {
		runtime.GC()
		time.Sleep(5 * time.Millisecond)
	}
	if closedRef.Value() != nil {
		t.Error("pictureCache retained closed host.Files")
	}

	old := image("box", here)
	os.WriteFile(path, pngBytes(20, 10), 0o644)
	if image("box", here).Key == old.Key {
		t.Error("a changed file keeps its key")
	}

	reads := here.reads.Load()
	for _, info := range []host.FileInfo{
		{Path: path, Regular: true, Size: maxFileSize + 1},
		{Path: filepath.Dir(path), Dir: true},
	} {
		if _, err := ImageFile(t.Context(), "box", here, info).Load(); err == nil {
			t.Errorf("read %+v", info)
		}
	}
	if here.reads.Load() != reads {
		t.Error("asked for the content of what doesn't show")
	}
}

// waitFor runs the tester's frames until cond holds, as work of other
// goroutines lands.
func waitFor(t *testing.T, tt *ui.Tester, what string, cond func() bool) {
	t.Helper()
	for deadline := time.Now().Add(3 * time.Second); time.Now().Before(deadline); {
		tt.Advance(50 * time.Millisecond)
		if cond() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("waiting for %s; shows %q", what, tt.Texts())
}

func TestMarkdownPreview(t *testing.T) {
	// No web page in tests: diagrams and math render as their sources.
	renderer = newRenderService(func() (renderPage, error) { return nil, errors.New("no page in tests") })
	root, outside := tempDir(t), tempDir(t)
	path := filepath.Join(root, "README.md")
	os.WriteFile(filepath.Join(root, "logo.png"), pngBytes(4, 3), 0o644)
	os.WriteFile(filepath.Join(outside, "secret.md"), nil, 0o644)
	if err := os.Symlink(outside, filepath.Join(root, "link")); err != nil {
		t.Skip(err)
	}
	buf := editor.NewBuffer(readme)
	version := ui.NewSignal(buf.Version())
	var opened []string
	var md *MarkdownPreview
	tt := ui.NewTester(func() {
		md = Markdown(MarkdownSource{Buffer: buf, Version: version.Get, Files: &diskFiles{}, Path: path, Root: root},
			MarkdownOptions{OnOpen: func(p, frag string) { opened = append(opened, p+"#"+frag) }})
		md.Style(s.Width(s.Fill), s.Height(s.Fill))
	}, 800, 2400)

	for _, want := range []string{"Front matter", "Demo", "Some text", "Note", "Useful information.", "More", "Badge A", "Badge B", "<script>alert(1)</script>"} {
		if !tt.HasText(want) {
			t.Errorf("doesn't show %q: %q", want, tt.Texts())
		}
	}
	if tt.HasText("comment") || tt.HasText("<details>") || tt.HasText("Hidden") {
		t.Error("shows a comment, HTML or a closed <details>")
	}
	waitFor(t, tt, "the logo", func() bool {
		// Its width attribute sizes it.
		r, ok := tt.Find("Logo")
		return ok && r.W == 96 && r.H == 72
	})

	// <details> opens, and keeps open as text before it changes.
	if err := tt.Click("More"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if !tt.HasText("Hidden") {
		t.Fatalf("the details didn't open: %q", tt.Texts())
	}
	buf.Set(strings.Replace(readme, "Some text", "Some longer text", 1))
	version.Set(buf.Version())
	waitFor(t, tt, "the edit", func() bool { return tt.HasText("Some longer text") })
	if !tt.HasText("Hidden") {
		t.Error("the details closed with an edit before them")
	}

	// Links: outside the worktree, by their path or through a symbolic
	// link, to a file of it, even one not there, and to the web.
	md.pv.follow("../../outside.md")
	md.pv.follow("link/secret.md")
	time.Sleep(20 * time.Millisecond)
	md.pv.follow("docs/guide.md#install")
	waitFor(t, tt, "the link", func() bool { return len(opened) > 0 })
	if want := filepath.Join(root, "docs", "guide.md") + "#install"; !slices.Equal(opened, []string{want}) {
		t.Errorf("opened %v, want %s", opened, want)
	}
	md.pv.follow("https://go.dev")
	md.pv.follow("javascript:alert(1)")
	if !slices.Equal(tt.OpenedURLs(), []string{"https://go.dev"}) {
		t.Errorf("opened URLs %v", tt.OpenedURLs())
	}
	hs := md.Headings().Peek()
	if len(hs) != 2 || hs[1].Slug != "intro-1" || !md.RevealAnchor("#intro-1") || md.RevealAnchor("missing") {
		t.Errorf("headings %+v", hs)
	}

	if u := tt.Untracked(); len(slices.DeleteFunc(u, func(s string) bool { return strings.Contains(s, "mygo") })) > 0 {
		t.Errorf("untracked reads: %v", u)
	}
	if w := tt.OwnedWrites(); len(w) > 0 {
		t.Errorf("writes in bodies: %v", w)
	}
	if e := tt.StaticEffects(); len(e) > 0 {
		t.Errorf("static effects: %v", e)
	}
}

// boxPage renders each source, a viewBox, as a filled box of that size.
type boxPage struct{}

func (boxPage) render(_ context.Context, jobs []renderJob) ([]renderOutput, error) {
	out := make([]renderOutput, len(jobs))
	for i, j := range jobs {
		var x, y, w, h float64
		if _, err := fmt.Sscan(j.Src, &x, &y, &w, &h); err != nil {
			return nil, err
		}
		out[i] = renderOutput{SVG: fmt.Sprintf(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="%s"><rect x="%v" y="%v" width="%v" height="%v"/></svg>`, j.Src, x, y, w, h),
			ViewBox: []float64{x, y, w, h}}
	}
	return out, nil
}

func (boxPage) close() {}

// Inline math stands on the baseline of the text around it, wherever the
// formula ends: MathJax's viewBox has the baseline at 0.
func TestInlineMathBaseline(t *testing.T) {
	renderer = newRenderService(func() (renderPage, error) { return boxPage{}, nil })
	const scale = 2
	for _, c := range []struct{ like, viewBox string }{
		{"^2", "0 -834 1000 834"},
		{"f(x)", "0 -750 1900 1000"},
		{"a matrix", "0 -1450 2001 2400"},
		{`\cdots, above the baseline`, "0 -310 1172 120"},
		{`{}_{\ldots}, below the baseline`, "0 66 820 84"},
	} {
		buf := editor.NewBuffer("H $" + c.viewBox + "$\n")
		var md *MarkdownPreview
		tt := ui.NewTester(func() {
			md = Markdown(MarkdownSource{Buffer: buf, Version: buf.Version, Path: filepath.Join(t.TempDir(), "a.md")}, MarkdownOptions{})
			md.Style(s.Width(s.Fill), s.Height(s.Fill))
		}, 400, 200)
		tt.SetScale(scale)
		waitFor(t, tt, c.like, func() bool { return tt.HasText("H \uFFFC") })

		var y, h float64
		fmt.Sscan(c.viewBox, new(float64), &y, new(float64), &h)
		px := float64(md.pv.th.FontSize*mathScale) * scale / 1000
		text, box := inkRuns(tt.Image())
		if top, bottom := float64(text.Max.Y)+y*px, float64(text.Max.Y)+(y+h)*px; math.Abs(float64(box.Min.Y)-top) > 1.5 || math.Abs(float64(box.Max.Y)-bottom) > 1.5 {
			t.Errorf("%s: drawn from %d to %d px, want %.1f to %.1f, the baseline at %d", c.like, box.Min.Y, box.Max.Y, top, bottom, text.Max.Y)
		}
		// Nor does a formula make its line taller than itself and the text.
		if line, _ := tt.Find("H \uFFFC"); float64(line.H) > max(h*px/scale, float64(md.pv.th.FontSize*md.pv.th.LineHeight))+1 {
			t.Errorf("%s: a line of %v DIPs for a formula of %.1f", c.like, line.H, h*px/scale)
		}
	}
}

// inkRuns returns the bounds of the first and the last run of columns with
// dark pixels in img.
func inkRuns(img *image.RGBA) (first, last image.Rectangle) {
	b := img.Bounds()
	inRun := false
	for x := b.Min.X; x < b.Max.X; x++ {
		var col image.Rectangle
		for y := b.Min.Y; y < b.Max.Y; y++ {
			if img.RGBAAt(x, y).G < 128 {
				col = col.Union(image.Rect(x, y, x+1, y+1))
			}
		}
		if !col.Empty() {
			if !inRun {
				last = image.Rectangle{}
			}
			last = last.Union(col)
		} else if inRun && first.Empty() {
			first = last
		}
		inRun = !col.Empty()
	}
	return first, last
}

// Images show from the document's directory when it has no root, but none
// a symbolic link leads to outside it.
func TestMarkdownImageBoundary(t *testing.T) {
	renderer = newRenderService(func() (renderPage, error) { return nil, errors.New("no page in tests") })
	dir, outside := tempDir(t), tempDir(t)
	for _, p := range []string{filepath.Join(dir, "in.png"), filepath.Join(outside, "secret.png")} {
		os.WriteFile(p, pngBytes(40, 30), 0o644)
	}
	if err := os.Symlink(filepath.Join(outside, "secret.png"), filepath.Join(dir, "link.png")); err != nil {
		t.Skip(err)
	}
	files := &diskFiles{}
	buf := editor.NewBuffer("![Linked](link.png)\n\n![Above](../in.png)\n\n![Inside](in.png)\n")
	tt := ui.NewTester(func() {
		Markdown(MarkdownSource{Buffer: buf, Version: buf.Version, Files: files, Path: filepath.Join(dir, "a.md")}, MarkdownOptions{}).
			Style(s.Width(s.Fill), s.Height(s.Fill))
	}, 800, 600)
	waitFor(t, tt, "the image inside", func() bool { r, ok := tt.Find("Inside"); return ok && r.W == 40 })
	waitFor(t, tt, "the linked one's refusal", func() bool { return files.stats.Load() == 2 })
	if n := files.reads.Load(); n != 1 || !tt.HasText("Linked") || !tt.HasText("Above") {
		t.Errorf("read %d files, shows %q", n, tt.Texts())
	}
}

func TestImageViewer(t *testing.T) {
	data := pngBytes(40, 30)
	img := Image{Name: "a.png", Key: "test:a", Load: func() ([]byte, error) { return data, nil }}
	// Nothing shows until the app knows the image.
	shown := ui.NewSignalFunc(Image{}, func(a, b Image) bool { return a.Key == b.Key })
	tt := ui.NewTester(func() {
		ImageViewer(shown.Get, ImageViewerOptions{}).Style(s.Width(s.Fill), s.Height(s.Fill))
	}, 600, 400)
	tt.Advance(50 * time.Millisecond)
	if slices.ContainsFunc(tt.Texts(), func(text string) bool { return strings.Contains(text, "Can't show") }) {
		t.Errorf("shows %q before the image is known", tt.Texts())
	}
	shown.Set(img)
	waitFor(t, tt, "the image", func() bool { return tt.HasText("40 × 30") })
	if !tt.HasText("100%") {
		t.Errorf("a small image doesn't show at its size: %q", tt.Texts())
	}
	tt.Click("Zoom In")
	tt.Frame()
	if !tt.HasText("125%") {
		t.Errorf("zoom in: %q", tt.Texts())
	}
	tt.Click("Fit")
	tt.Frame()
	if !tt.HasText("100%") {
		t.Errorf("fit: %q", tt.Texts())
	}
	if e := tt.StaticEffects(); len(e) > 0 {
		t.Errorf("static effects: %v", e)
	}

	// A diff of an image added: the old side says so.
	tt = ui.NewTester(func() {
		ImageDiff(func() *Image { return nil }, func() *Image { return &img }, ImageDiffOptions{BeforeLabel: "HEAD", AfterLabel: "Working Tree"}).
			Style(s.Width(s.Fill), s.Height(s.Fill))
	}, 800, 400)
	waitFor(t, tt, "the diff", func() bool { return tt.HasText("40 × 30") && tt.HasText("image was added") })
}

// A document may hold the tag that marks where a region's Markdown goes:
// one of its own shows nothing, whatever it names.
func TestMarkdownForgedBodyTag(t *testing.T) {
	renderer = newRenderService(func() (renderPage, error) { return nil, errors.New("no page in tests") })
	src := "<div>\n<" + bodyTag + ` n="-1"></` + bodyTag + ">\n<" + bodyTag + ` n="x"></` + bodyTag + ">\n\nInside the div\n\n</div>\n"
	buf := editor.NewBuffer(src)
	tt := ui.NewTester(func() {
		Markdown(MarkdownSource{Buffer: buf, Version: buf.Version, Path: filepath.Join(t.TempDir(), "a.md")}, MarkdownOptions{}).
			Style(s.Width(s.Fill), s.Height(s.Fill))
	}, 800, 600)
	if !tt.HasText("Inside the div") {
		t.Errorf("doesn't show the region's Markdown: %q", tt.Texts())
	}
}

// An HTML anchor shows nothing, neither in the text nor in the heading
// that holds it, and links go to it as to a heading.
func TestMarkdownHTMLAnchors(t *testing.T) {
	renderer = newRenderService(func() (renderPage, error) { return nil, errors.New("no page in tests") })
	filler := strings.Repeat("Filler.\n\n", 60)
	src := "# Title\n\n" + filler + "<a id=\"start\"></a>\n\nBegin here.\n\n" + filler +
		"## <a name=\"setup\"></a>Install\n\n" + filler
	buf := editor.NewBuffer(src)
	scroll := ui.NewScrollState()
	var md *MarkdownPreview
	tt := ui.NewTester(func() {
		md = Markdown(MarkdownSource{Buffer: buf, Version: buf.Version, Path: filepath.Join(t.TempDir(), "a.md")},
			MarkdownOptions{Scroll: scroll})
		md.Style(s.Width(s.Fill), s.Height(s.Fill))
	}, 800, 400)

	if hs := md.Headings().Peek(); len(hs) != 2 || hs[1].Text != "Install" || hs[1].Slug != "install" {
		t.Errorf("headings %+v", hs)
	}
	top := func(anchor string) float32 {
		t.Helper()
		if !md.RevealAnchor(anchor) {
			t.Fatalf("no anchor %s", anchor)
		}
		tt.Advance(time.Second)
		return ui.Untrack(scroll.Y)
	}
	start, install := top("#start"), top("#install")
	if start <= 0 || install <= start {
		t.Errorf("start at %v, install at %v", start, install)
	}
	if setup := top("#setup"); setup != install {
		t.Errorf("setup at %v, its heading at %v", setup, install)
	}
	if md.RevealAnchor("#missing") {
		t.Error("found a missing anchor")
	}
}
