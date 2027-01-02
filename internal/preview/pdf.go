package preview

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"

	"github.com/egoist/mygo"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

// PDF is the web view of a PDF's tab, which shows the file with the
// system's own PDF viewer (WebKit's, WebView2's, or WebKitGTK's PDF.js
// where it has it). Made as the tab first shows and closed with it, it
// keeps its page, and where the reader was, while the tab is hidden.
type PDF struct {
	win  *mygo.Window
	path string
	// fetch brings the file from another machine, nil for one of this
	// computer, and cancel ends it; file is where the web view reads it,
	// set by ready.
	fetch  func(context.Context) (string, error)
	cancel context.CancelFunc
	file   string
	view   *mygo.WebView // nil until the tab first shows
	// failed tells why the page can't show the PDF, "" while it can; set on the
	// main thread. noView tells why there is no web view at all.
	failed *ui.Signal[string]
	noView string
	// rules are the content rules keeping the page offline, which ready
	// tells have compiled, and the file is here; loaded that the web view
	// was asked for it.
	rules  *mygo.ContentRules
	ready  *ui.Signal[bool]
	loaded bool
	closed bool
}

// NewPDF makes the tab state of the PDF at path in win, a window showing
// native UI. Its web view is made as View first shows, and loads the
// file once laid out: the page is untrusted and reaches no network;
// links in the document open in the browser.
//
// A web view reads files of this computer only. For a file of another
// machine, fetch copies it here and returns the copy's path; it is called
// once, on a goroutine. The copy is the tab's own, deleted with it. fetch
// is nil for a file of this computer, which also opens in the system's PDF
// app.
func NewPDF(win *mygo.Window, path string, fetch func(context.Context) (string, error)) *PDF {
	return &PDF{win: win, path: path, fetch: fetch, failed: ui.NewSignal(""), ready: ui.NewSignal(false)}
}

// open makes the web view.
func (p *PDF) open() error {
	v, err := p.win.NewWebView(mygo.WebViewOptions{
		Page:            mygo.PageOptions{Untrusted: true, DevTools: mygo.DevToolsDisabled},
		BackgroundColor: "light-dark(#ffffff, #0d1117)",
	})
	if err != nil {
		return err
	}
	p.view = v
	page := v.Page()
	// A response the page can't show comes as a download: a PDF where the
	// web view has no viewer of PDFs, as WebKitGTK without PDF.js. WebKit
	// and WebView2 always have one, and a download there is the viewer's
	// own button, which Open in Default App stands for.
	page.OnWillDownload(func(e *mygo.DownloadEvent) {
		e.PreventDefault()
		if runtime.GOOS != "linux" {
			return
		}
		mygo.RunOnMain(func() { p.failed.Set("This system's web view can't show PDFs.") })
	})
	page.OnDidFailLoad(func(e *mygo.LoadError) {
		mygo.RunOnMain(func() { p.failed.Set("Can't show this PDF: " + e.Error()) })
	})
	page.OnWillNavigate(func(e *mygo.NavigateEvent) {
		// The document stays: links leave for the browser, when clicked.
		e.PreventDefault()
		if e.UserInitiated && ui.SafeToOpen(e.URL) && !strings.HasPrefix(e.URL, "file:") {
			_ = mygo.Shell.OpenExternal(e.URL)
		}
	})
	ctx, cancel := context.WithCancel(context.Background())
	p.cancel = cancel
	// The rules compile once, off the main thread; the file loads after
	// them (View), so that nothing it asks for reaches the network.
	go func() {
		file, err := p.path, error(nil)
		var fetching sync.WaitGroup
		if p.fetch != nil {
			fetching.Go(func() { file, err = p.fetch(ctx) })
		}
		rules := offlineRules()
		fetching.Wait()
		mygo.RunOnMain(func() {
			if err != nil {
				p.failed.Set("Can't open this PDF: " + err.Error())
				return
			}
			p.rules, p.file = rules, file
			if p.closed {
				p.removeCopy()
				return
			}
			p.ready.Set(true)
		})
	}()
	return nil
}

// Close destroys the web view and deletes the copy it showed, as the tab
// closes.
func (p *PDF) Close() {
	p.closed = true
	if p.view != nil {
		p.cancel()
		p.view.Destroy()
		p.removeCopy()
	}
}

// removeCopy deletes the copy of another machine's file, if it is here:
// only once the web view is destroyed, which may read it at any time
// before. Where the system won't delete a file still held open, as
// Windows, the copy may stay, until the app next starts.
func (p *PDF) removeCopy() {
	if p.fetch != nil && p.file != "" {
		os.Remove(p.file)
	}
}

// OpenInDefaultApp opens the PDF, a file of this computer, in the
// system's PDF app.
func (p *PDF) OpenInDefaultApp() { _ = mygo.Shell.OpenPath(p.path) }

// View shows the PDF, with a bar that opens a file of this computer in
// the system's PDF app: put it in the tab's content while the tab shows.
func (p *PDF) View() ui.Element {
	if p.view == nil && p.noView == "" && !p.closed {
		if err := p.open(); err != nil {
			p.noView = "Can't show this PDF: " + err.Error()
		}
	}
	root := ui.Column().Style(s.Width(s.Fill), s.Height(s.Fill), s.Align(s.Stretch), s.Background(s.Palette.Background))
	root.Children(func() {
		ui.Row().Style(s.Width(s.Fill), s.Height(36), s.Padding(0, 8, 0, 12), s.Gap(8), s.Align(s.Center),
			s.BorderWidth(0, 0, 1, 0), s.BorderColor(s.Palette.Border)).Children(func() {
			ui.Text(filepath.Base(p.path)).Style(s.Grow(1), s.Shrink(1), s.FontSize(12), s.TextColor(s.Palette.TextMuted), s.SingleLine(true))
			if p.fetch != nil {
				return
			}
			ui.ButtonBase().Label("Open in Default App").OnClick(p.OpenInDefaultApp).
				Style(s.Height(26), s.Padding(0, 9), s.Gap(6), s.Radius(6), s.FontSize(12), s.TextColor(s.Palette.TextMuted),
					s.Hover(s.Background(s.Palette.SurfaceHover), s.TextColor(s.Palette.Text)),
					s.Pressed(s.Background(s.Palette.SurfacePressed))).
				Children(func() {
					ui.Icon(externalIcon).Style(s.Width(13), s.Height(13))
					ui.Text("Open in Default App")
				})
		})
		ui.Dynamic(func() {
			msg := p.failed.Get()
			if msg == "" {
				msg = p.noView
			}
			if msg != "" {
				ui.Column().Style(s.Grow(1), s.Align(s.Center), s.Justify(s.Center), s.Gap(12), s.Padding(24)).Children(func() {
					ui.Text(msg).Style(s.FontSize(13), s.TextColor(s.Palette.TextMuted), s.TextAlign(s.Center))
					if p.fetch == nil {
						ui.Button("Open in Default App").OnClick(p.OpenInDefaultApp)
					}
				})
				return
			}
			wv := ui.WebView(p.view).Style(s.Grow(1))
			// Loaded before it has a size, WebKit fits the document to none, and
			// keeps it that small: the file loads once the view is laid out.
			size := wv.Size()
			ui.Watch(func() bool { return p.ready.Get() && size.Get().Width > 0 }, func(ok, _ bool) {
				if !ok || p.loaded || p.closed {
					return
				}
				p.loaded = true
				page := p.view.Page()
				page.SetContentRules(p.rules)
				if err := page.LoadFile(p.file); err != nil {
					p.failed.Set("Can't open this PDF: " + err.Error())
				}
			})
		})
	})
	return root
}
