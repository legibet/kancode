package preview

import (
	"context"
	"fmt"
	"image"
	"image/color"
	"io/fs"
	"math"
	"strings"
	"sync"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/legibet/kancode/internal/host"
)

// Image is an image a viewer shows: a file (ImageFile), or a version of
// one that Git keeps.
type Image struct {
	// Name is its file's name or path, whose extension tells an SVG.
	Name string
	// Key names its content: the viewers decode an image once for all
	// that show the same key, as "git:" and a blob's hash.
	Key string
	// Load reads its bytes, on a goroutine of its own.
	Load func() ([]byte, error)
	// scope identifies the machine of a file's image, which its key is of.
	scope string
}

// ImageFile returns the image in the file info describes, as files, its
// machine (identified by scope, "" for this computer), just told: keyed
// by its size and modification time, so that the viewer shows the new
// picture when the app makes it again of a file that changed. Its bytes
// are read as it is first shown.
func ImageFile(ctx context.Context, scope string, files host.Files, info host.FileInfo) Image {
	// Every view of the image waits for one read, which outlasts the view
	// that asked first.
	ctx = context.WithoutCancel(ctx)
	return Image{
		Name:  info.Path,
		Key:   fmt.Sprintf("file:%s\x00%d\x00%d", info.Path, info.Size, info.ModTime.UnixNano()),
		scope: scope,
		Load: func() ([]byte, error) {
			switch {
			case !info.Regular:
				return nil, host.ErrNotRegular
			case info.Size > maxFileSize:
				return nil, fmt.Errorf("the file is too large to show (%d MB)", info.Size>>20)
			}
			f, err := files.ReadFile(ctx, info.Path, host.Hash{})
			if err != nil {
				return nil, err
			}
			// A symlink put in its place since would read another file, maybe
			// one a Markdown document may not show.
			if !f.Exists || f.Path != info.Path {
				return nil, fs.ErrNotExist
			}
			return f.Data, nil
		},
	}
}

// ImageViewerOptions are what an image viewer tells the app.
type ImageViewerOptions struct {
	// OnViewSource shows an SVG's source in the editor: without it, the
	// viewer offers none.
	OnViewSource func()
}

// ImageViewer shows an image to zoom and move about: fitted to its view
// at first, zoomed with the toolbar, ⌘+ and ⌘-, ⌘ and the wheel, or a
// pinch, and moved by dragging it or scrolling. Read in a binding, img
// follows the image the app gives, as a file changing on disk; the zero
// Image, one the app is still asking about, shows nothing.
func ImageViewer(img func() Image, o ImageViewerOptions) ui.Element {
	z := newZoom()
	pic := loadPicture(func() *Image {
		im := img()
		if im.Key == "" {
			return nil
		}
		return &im
	})
	root := ui.Column().Style(s.Width(s.Fill), s.Height(s.Fill), s.Background(s.Palette.Background))
	root.Children(func() {
		z.toolbar(func() {
			ui.Text(func() string { return pictureInfo(pic.Get()) }).
				Style(s.FontSize(12), s.TextColor(s.Palette.TextMuted), s.SingleLine(true), s.Shrink(1))
		}, pic, o.OnViewSource)
		z.pane(pic, true, "")
	})
	return root
}

// ImageDiffOptions are the labels of an image diff's sides.
type ImageDiffOptions struct {
	// BeforeLabel and AfterLabel name the versions, as "HEAD" and
	// "Working Tree".
	BeforeLabel, AfterLabel string
}

// ImageDiff shows two versions of an image side by side, zoomed and moved
// together. A version a function returns nil for is one that doesn't
// exist, an image added or deleted. Read in bindings, they follow the
// versions the app gives.
func ImageDiff(before, after func() *Image, o ImageDiffOptions) ui.Element {
	z := newZoom()
	old, cur := loadPicture(before), loadPicture(after)
	root := ui.Column().Style(s.Width(s.Fill), s.Height(s.Fill), s.Background(s.Palette.Background))
	root.Children(func() {
		z.toolbar(func() {}, cur, nil)
		ui.Row().Style(s.Width(s.Fill), s.Grow(1), s.Align(s.Stretch)).Children(func() {
			side := func(label string, pic ui.Reader[*shownPicture], report bool, absent string) {
				ui.Column().Style(s.Grow(1), s.Shrink(1), s.Width(0), s.Align(s.Stretch)).Children(func() {
					ui.Row().Style(s.Height(28), s.Padding(0, 12), s.Gap(8), s.Align(s.Center),
						s.BorderWidth(0, 0, 1, 0), s.BorderColor(s.Palette.Border)).Children(func() {
						ui.Text(label).Style(s.FontSize(12), s.FontWeight(s.Medium), s.SingleLine(true))
						ui.Text(func() string { return pictureInfo(pic.Get()) }).
							Style(s.FontSize(12), s.TextColor(s.Palette.TextMuted), s.SingleLine(true), s.Shrink(1))
					})
					z.pane(pic, report, absent)
				})
			}
			side(o.BeforeLabel, old, false, "Not in this version: the image was added")
			ui.Box().Style(s.Width(1), s.Background(s.Palette.Border))
			side(o.AfterLabel, cur, true, "Not in this version: the image was deleted")
		})
	})
	return root
}

// shownPicture is an image a viewer loaded: its picture, or why it has
// none; neither for a version that doesn't exist.
type shownPicture struct {
	pic *picture
	err error
}

// viewerSide is the longest side of the bitmaps the viewers keep, in
// pixels: larger photos show with fewer pixels than their files hold,
// 64 MB at most each.
const viewerSide = 4096

// loadPicture loads the image img returns off the main thread, and again
// as its key changes, serving the last picture until the next one comes.
// An Async rather than a Watch: img may well read no signal, as a
// version Git keeps, which never changes.
func loadPicture(img func() *Image) *ui.Async[*shownPicture] {
	return ui.NewAsyncFunc(img, func(_ context.Context, im *Image) (*shownPicture, error) {
		if im == nil {
			return &shownPicture{}, nil
		}
		pic, err := pictures.load(*im, viewerSide)
		return &shownPicture{pic: pic, err: err}, nil
	}, func(a, b *Image) bool {
		return a == nil && b == nil || a != nil && b != nil && a.scope == b.scope && a.Key == b.Key
	})
}

// pictureInfo tells an image's size, format and bytes.
func pictureInfo(sp *shownPicture) string {
	if sp == nil || sp.pic == nil {
		return ""
	}
	p := sp.pic
	return fmt.Sprintf("%.0f × %.0f  ·  %s  ·  %s", p.w, p.h, p.format, byteSize(p.size))
}

func byteSize(n int64) string {
	switch {
	case n >= 1<<20:
		return fmt.Sprintf("%.1f MB", float64(n)/(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%.1f KB", float64(n)/(1<<10))
	}
	return fmt.Sprintf("%d bytes", n)
}

// zoom is how a viewer shows its images, shared by the panes of a diff:
// fitted, or at a scale, and the point of each image at the middle of its
// pane.
type zoom struct {
	fit *ui.Signal[bool]
	// scale is DIPs per pixel of the image, while not fitted.
	scale *ui.Signal[float32]
	// cx and cy are the image's point at the middle of the pane, as
	// fractions of its width and height.
	cx, cy *ui.Signal[float32]
	// shown is the scale the reporting pane shows, for the toolbar and
	// for zooming from fitted; pannable whether its image is larger than
	// the pane.
	shown    *ui.Signal[float32]
	pannable *ui.Signal[bool]
	// last is the pane last zoomed or moved in, which keys and buttons
	// zoom about.
	last *pane
}

// The scales the viewers zoom between.
const (
	minScale  = 0.02
	maxScale  = 32
	zoomStep  = 1.25
	panePad   = 16
	checkSize = 8
)

func newZoom() *zoom {
	return &zoom{fit: ui.NewSignal(true), scale: ui.NewSignal[float32](1), cx: ui.NewSignal[float32](0.5),
		cy: ui.NewSignal[float32](0.5), shown: ui.NewSignal[float32](1), pannable: ui.NewSignal(false)}
}

// pane is where a viewer draws an image.
type pane struct {
	z   *zoom
	el  ui.Element
	pic ui.Reader[*shownPicture]
	// dev is the window's pixels per DIP.
	dev ui.Reader[float32]
	// w and h are its size as last laid out.
	w, h float32
}

// scaleFor returns the scale a pane w×h shows pic at.
func (z *zoom) scaleFor(pic *picture, fit bool, scale, w, h, dev float32) float32 {
	if pic == nil || pic.w <= 0 || pic.h <= 0 {
		return 1
	}
	top := float32(maxScale)
	if _, ok := pic.src.(*ui.SVG); ok {
		// MyGo draws no SVG larger than 4096 pixels on a side.
		top = min(top, (4096/max(dev, 1)-2)/max(pic.w, pic.h))
	}
	if fit {
		// Small images show at their size, large ones as large as fits.
		scale = min(1, (w-2*panePad)/pic.w, (h-2*panePad)/pic.h)
	}
	return max(minScale, min(scale, top))
}

// pane makes a pane showing pic; report tells the pane whose scale the
// toolbar shows, absent what it says for a version that doesn't exist.
func (z *zoom) pane(pic ui.Reader[*shownPicture], report bool, absent string) {
	c := ui.Current()
	pn := &pane{z: z, pic: pic, dev: c.Scale()}
	if z.last == nil || report {
		z.last = pn
	}
	dragging := ui.NewSignal(false)
	var dragX, dragY float32
	pn.el = ui.Box().Style(s.Width(s.Fill), s.Grow(1), s.Shrink(1), s.Height(0), s.Overflow(s.Clip), s.Dynamic(func() s.Attr {
		switch {
		case dragging.Get():
			return s.Cursor(s.CursorGrabbing)
		case report && z.pannable.Get():
			return s.Cursor(s.CursorGrab)
		}
		return s.Of()
	})).Focusable().Label("Image")
	size := pn.el.Size()
	dev := pn.dev
	scaleOf := func() float32 {
		sp := pic.Get()
		if sp == nil || sp.pic == nil {
			return 1
		}
		sz := size.Get()
		return z.scaleFor(sp.pic, z.fit.Get(), z.scale.Get(), sz.Width, sz.Height, dev.Get())
	}
	if report {
		ui.Watch(scaleOf, func(v, _ float32) { z.shown.Set(v) })
		ui.Watch(func() bool {
			sp := pic.Get()
			if sp == nil || sp.pic == nil {
				return false
			}
			sc, sz := scaleOf(), size.Get()
			return sp.pic.w*sc > sz.Width+0.5 || sp.pic.h*sc > sz.Height+0.5
		}, func(v, _ bool) { z.pannable.Set(v) })
	}
	// Draw reads no signals: what it shows changes, it paints again.
	ui.WatchFunc(func() bool {
		pic.Get()
		z.fit.Get()
		z.scale.Get()
		z.cx.Get()
		z.cy.Get()
		dev.Get()
		c.Theme()
		return true
	}, func(bool, bool) { pn.el.Repaint() }, nil)

	pn.el.Draw(func(p *ui.Painter, r ui.Rect) {
		pn.w, pn.h = r.W, r.H
		sp := pic.Peek()
		if sp == nil || sp.pic == nil {
			return
		}
		img := pn.rect(r)
		checker := checkerboard(c.Theme().Dark)
		p.Clip(intersect(r, img), 0, func() {
			tile := float32(checkerTiles * checkSize)
			for y := img.Y; y < img.Y+img.H; y += tile {
				for x := img.X; x < img.X+img.W; x += tile {
					p.Image(checker, ui.Rect{X: x, Y: y, W: tile, H: tile}, ui.FillBox)
				}
			}
		})
		p.Clip(r, 0, func() { p.Image(sp.pic.src, img, ui.FillBox) })
	})
	pn.el.Children(func() {
		ui.Dynamic(func() {
			sp := pic.Get()
			var text string
			switch {
			case sp.err != nil:
				text = "Can't show this image: " + sp.err.Error()
			case sp.pic == nil:
				text = absent
			default:
				return
			}
			ui.Box().Style(s.Position(s.Absolute), s.Top(0), s.Right(0), s.Bottom(0), s.Left(0), s.Align(s.Center),
				s.Justify(s.Center), s.Padding(24)).Children(func() {
				ui.Text(text).Style(s.FontSize(13), s.TextColor(s.Palette.TextMuted), s.TextAlign(s.Center), s.MaxWidth(420))
			})
		})
	})

	pn.el.OnPointer(func(ev ui.PointerEvent) {
		switch ev.Kind {
		case ui.PointerPress:
			z.last = pn
			pn.el.Focus()
			if ev.Clicks == 2 {
				if z.fit.Peek() {
					pn.zoomAt(1/pn.scale(), ev.X, ev.Y)
				} else {
					z.toFit()
				}
				return
			}
			dragX, dragY = ev.X, ev.Y
			dragging.Set(true)
		case ui.PointerMove:
			if dragging.Peek() {
				pn.pan(dragX-ev.X, dragY-ev.Y)
				dragX, dragY = ev.X, ev.Y
			}
		case ui.PointerRelease, ui.PointerCancel:
			dragging.Set(false)
		}
	})
	pn.el.OnScroll(func(ev ui.ScrollEvent) bool {
		z.last = pn
		if ev.Mods&(ui.Cmd|ui.Ctrl) != 0 {
			pn.zoomAt(float32(math.Exp(float64(-ev.DY)/200)), ev.X, ev.Y)
			return true
		}
		return pn.pan(ev.DX, ev.DY)
	})
	pn.el.OnPinch(func(ev ui.Pinch) {
		z.last = pn
		pn.zoomAt(ev.Scale, ev.X, ev.Y)
	})
	pn.el.OnKey(func(ev ui.KeyEvent) bool {
		if ev.Mods&ui.Cmd == 0 {
			return false
		}
		switch ev.Key {
		case ui.KeyEqual:
			pn.zoomAt(zoomStep, pn.w/2, pn.h/2)
		case ui.KeyMinus:
			pn.zoomAt(1/zoomStep, pn.w/2, pn.h/2)
		case ui.Key0:
			z.toFit()
		default:
			return false
		}
		return true
	})
}

// scale returns the scale the pane shows its image at now.
func (pn *pane) scale() float32 {
	sp := pn.pic.Peek()
	if sp == nil || sp.pic == nil {
		return 1
	}
	z := pn.z
	return z.scaleFor(sp.pic, z.fit.Peek(), z.scale.Peek(), pn.w, pn.h, pn.dev.Peek())
}

// rect returns where the image shows in r, the pane's box: centered
// where it is smaller than the pane, else at the point the zoom keeps
// in the middle, never leaving room at an edge.
func (pn *pane) rect(r ui.Rect) ui.Rect {
	pic := pn.pic.Peek().pic
	sc := pn.scale()
	w, h := pic.w*sc, pic.h*sc
	place := func(at, size, room, frac float32) float32 {
		if size <= room {
			return at + (room-size)/2
		}
		return at + min(0, max(room-size, room/2-frac*size))
	}
	return ui.Rect{X: place(r.X, w, r.W, pn.z.cx.Peek()), Y: place(r.Y, h, r.H, pn.z.cy.Peek()), W: w, H: h}
}

// pan moves the image by dx, dy DIPs, reporting whether it could: only
// an image larger than its pane moves.
func (pn *pane) pan(dx, dy float32) bool {
	sp := pn.pic.Peek()
	if sp == nil || sp.pic == nil {
		return false
	}
	sc := pn.scale()
	w, h := sp.pic.w*sc, sp.pic.h*sc
	z := pn.z
	moved := false
	if w > pn.w && dx != 0 {
		z.cx.Set(clampFrac(z.cx.Peek()+dx/w, w, pn.w))
		moved = true
	}
	if h > pn.h && dy != 0 {
		z.cy.Set(clampFrac(z.cy.Peek()+dy/h, h, pn.h))
		moved = true
	}
	return moved
}

// clampFrac keeps the point at the middle of a pane room wide where the
// image, size wide, covers the pane.
func clampFrac(f, size, room float32) float32 {
	if size <= room {
		return 0.5
	}
	half := room / 2 / size
	return min(max(f, half), 1-half)
}

// zoomAt zooms by factor, keeping the image's point at x, y of the pane
// where it is.
func (pn *pane) zoomAt(factor, x, y float32) {
	sp := pn.pic.Peek()
	if sp == nil || sp.pic == nil || factor <= 0 {
		return
	}
	z := pn.z
	old := pn.scale()
	img := pn.rect(ui.Rect{W: pn.w, H: pn.h})
	// The point under the pointer, as fractions of the image.
	fx, fy := (x-img.X)/img.W, (y-img.Y)/img.H
	z.fit.Set(false)
	z.scale.Set(max(minScale, min(maxScale, old*factor)))
	sc := pn.scale()
	w, h := sp.pic.w*sc, sp.pic.h*sc
	z.cx.Set(clampFrac(fx-(x-pn.w/2)/w, w, pn.w))
	z.cy.Set(clampFrac(fy-(y-pn.h/2)/h, h, pn.h))
}

// toFit fits the images to their panes.
func (z *zoom) toFit() {
	z.fit.Set(true)
	z.cx.Set(0.5)
	z.cy.Set(0.5)
}

// toolbar makes the viewer's toolbar: info on its left, the zoom on its
// right, and for an SVG, its source.
func (z *zoom) toolbar(info func(), pic ui.Reader[*shownPicture], onSource func()) {
	ui.Row().Style(s.Width(s.Fill), s.Height(36), s.Padding(0, 8, 0, 12), s.Gap(2), s.Align(s.Center),
		s.BorderWidth(0, 0, 1, 0), s.BorderColor(s.Palette.Border)).Children(func() {
		ui.Row().Style(s.Grow(1), s.Shrink(1), s.Gap(10), s.Align(s.Center)).Children(func() {
			info()
			ui.Dynamic(func() {
				sp := pic.Get()
				if sp == nil || sp.pic == nil || len(sp.pic.missing) == 0 {
					return
				}
				ui.Text("Partly shown").Tooltip("This SVG uses what the viewer doesn't draw: "+strings.Join(sp.pic.missing, ", ")).
					Style(s.FontSize(12), s.TextColor(s.Palette.Warning), s.SingleLine(true))
			})
		})
		zoomBy := func(f float32) {
			if pn := z.last; pn != nil {
				pn.zoomAt(f, pn.w/2, pn.h/2)
			}
		}
		toolButton("Zoom Out", func() { zoomBy(1 / zoomStep) }, func() { ui.Icon(zoomOutIcon).Style(s.Width(14), s.Height(14)) })
		ui.Text(func() string { return fmt.Sprintf("%.0f%%", z.shown.Get()*100) }).
			Style(s.FontSize(12), s.Width(44), s.TextAlign(s.Center), s.TextColor(s.Palette.TextMuted), s.FontFeatures("tnum"))
		toolButton("Zoom In", func() { zoomBy(zoomStep) }, func() { ui.Icon(zoomInIcon).Style(s.Width(14), s.Height(14)) })
		ui.Box().Style(s.Width(1), s.Height(16), s.Margin(0, 6), s.Background(s.Palette.Border))
		textButton("Fit", z.fit.Get, z.toFit)
		textButton("1:1", func() bool { return !z.fit.Get() && z.scale.Get() == 1 }, func() {
			if pn := z.last; pn != nil {
				pn.zoomAt(1/pn.scale(), pn.w/2, pn.h/2)
			}
		})
		if onSource != nil {
			ui.Show(func() bool {
				sp := pic.Get()
				return sp != nil && sp.pic != nil && sp.pic.format == "SVG"
			}, func() {
				ui.Box().Style(s.Width(1), s.Height(16), s.Margin(0, 6), s.Background(s.Palette.Border))
				textButton("Source", func() bool { return false }, onSource)
			})
		}
	})
}

// toolButton makes a quiet button of a toolbar holding an icon.
func toolButton(label string, onClick func(), icon func()) ui.Element {
	return ui.ButtonBase().Label(label).Tooltip(label).OnClick(onClick).
		Style(s.Width(26), s.Height(26), s.Radius(6), s.TextColor(s.Palette.TextMuted),
			s.Hover(s.Background(s.Palette.SurfaceHover), s.TextColor(s.Palette.Text)),
			s.Pressed(s.Background(s.Palette.SurfacePressed))).Children(icon)
}

// textButton makes a quiet button of a toolbar holding its label, marked
// while on says.
func textButton(label string, on func() bool, onClick func()) ui.Element {
	return ui.ButtonBase().Label(label).OnClick(onClick).
		Style(s.Height(26), s.Padding(0, 9), s.Radius(6), s.FontSize(12),
			s.Dynamic(func() s.Attr {
				if on() {
					return s.Of(s.Background(s.Palette.SurfacePressed), s.TextColor(s.Palette.Text))
				}
				return s.TextColor(s.Palette.TextMuted)
			}),
			s.Hover(s.Background(s.Palette.SurfaceHover), s.TextColor(s.Palette.Text))).
		Children(func() { ui.Text(label) })
}

// checkerTiles is how many squares a side of the checkerboard's bitmap
// holds, one pixel each, drawn as squares checkSize DIPs wide.
const checkerTiles = 64

// checkerboard returns the bitmap of the board behind transparent images,
// for the light theme or the dark one.
func checkerboard(dark bool) *ui.Bitmap {
	if dark {
		return darkChecker()
	}
	return lightChecker()
}

var (
	lightChecker = sync.OnceValue(func() *ui.Bitmap {
		return newChecker(color.NRGBA{0xFF, 0xFF, 0xFF, 0xFF}, color.NRGBA{0xEC, 0xEB, 0xE8, 0xFF})
	})
	darkChecker = sync.OnceValue(func() *ui.Bitmap {
		return newChecker(color.NRGBA{0x2A, 0x2B, 0x2E, 0xFF}, color.NRGBA{0x22, 0x23, 0x26, 0xFF})
	})
)

func newChecker(a, b color.NRGBA) *ui.Bitmap {
	img := image.NewNRGBA(image.Rect(0, 0, checkerTiles, checkerTiles))
	for y := range checkerTiles {
		for x := range checkerTiles {
			if (x+y)%2 == 0 {
				img.SetNRGBA(x, y, a)
			} else {
				img.SetNRGBA(x, y, b)
			}
		}
	}
	return ui.NewBitmap(img).Pixelated()
}

// intersect returns the part of a in b.
func intersect(a, b ui.Rect) ui.Rect {
	x, y := max(a.X, b.X), max(a.Y, b.Y)
	return ui.Rect{X: x, Y: y, W: max(0, min(a.X+a.W, b.X+b.W)-x), H: max(0, min(a.Y+a.H, b.Y+b.H)-y)}
}
