package preview

import (
	"bytes"
	"compress/gzip"
	"container/list"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
)

// The renderer turns Mermaid diagrams and TeX into SVG in a web page of a
// hidden window, which the previews then show natively. One renderer
// serves the process: it opens its page as the first diagram or formula
// asks for it and closes it once it has been idle for a while, so that a
// document without either costs no web engine at all.
//
// Bundled, minified and gzipped (see assets/):
//   - Mermaid 12.4.1 (mermaid.min.js, MIT, with the licenses of the code
//     it bundles in its comments), 5.8 MB, 1.7 MB gzipped.
//   - MathJax 3.2.2 (es5/tex-svg-full.js, Apache-2.0), 2.3 MB, 0.7 MB
//     gzipped. Not MathJax 4: its fonts load their glyphs on demand from
//     the network, which the page has none of; 3's TeX font is whole.

//go:embed assets/mermaid.min.js.gz
var mermaidGz []byte

//go:embed assets/tex-svg-full.js.gz
var mathjaxGz []byte

// renderKind is what the renderer makes.
type renderKind uint8

const (
	renderMermaid renderKind = iota + 1
	// renderMath is display math, a formula on its own lines.
	renderMath
	// renderInlineMath is math within text.
	renderInlineMath
)

// renderKey is a source to render: dark matters to diagrams, whose
// colors follow the theme; math draws in the text's color.
type renderKey struct {
	kind renderKind
	dark bool
	src  string
}

// rendered is what the renderer made of a source: an SVG, or the error
// the preview shows its source for.
type rendered struct {
	svg *ui.SVG
	// w and h are a diagram's size in DIPs, or a formula's in ems, depth
	// the part of h below the baseline.
	w, h, depth float32
	err         error
	// cost is the bytes of its SVG, for the cache's cap.
	cost int
}

// renderJob and renderOutput are what goes to the page and comes back.
type renderJob struct {
	Kind string `json:"kind"`
	Dark bool   `json:"dark,omitempty"`
	Src  string `json:"src"`
}

type renderOutput struct {
	SVG     string    `json:"svg"`
	ViewBox []float64 `json:"viewBox"`
	Err     string    `json:"err"`
}

// renderPage renders jobs in order, one output each.
type renderPage interface {
	render(ctx context.Context, jobs []renderJob) ([]renderOutput, error)
	close()
}

// renderer is the process's renderer. Tests give it another openPage.
var renderer = newRenderService(openWebPage)

// Limits of the renderer: the results it keeps, and how long its page
// lives without work.
const (
	renderCacheEntries = 600
	renderCacheBytes   = 24 << 20
	renderBatch        = 24
	renderTimeout      = 20 * time.Second
	renderIdle         = 90 * time.Second
)

type renderService struct {
	openPage func() (renderPage, error)
	idle     time.Duration

	mu      sync.Mutex
	entries map[renderKey]*list.Element // of *renderEntry, the most recent first
	order   *list.List
	bytes   int
	// waiting are the callbacks of the sources queued or rendering.
	waiting map[renderKey][]func(*rendered)
	queue   []renderKey
	// running tells that the worker runs; wake wakes it.
	running bool
	wake    chan struct{}
	quit    bool
}

type renderEntry struct {
	key renderKey
	r   *rendered
}

func newRenderService(open func() (renderPage, error)) *renderService {
	return &renderService{openPage: open, idle: renderIdle, entries: map[renderKey]*list.Element{}, order: list.New(),
		waiting: map[renderKey][]func(*rendered){}, wake: make(chan struct{}, 1)}
}

// cached returns what the renderer made of k, if it has it.
func (s *renderService) cached(k renderKey) (*rendered, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if e, ok := s.entries[k]; ok {
		s.order.MoveToFront(e)
		return e.Value.(*renderEntry).r, true
	}
	return nil, false
}

// request renders k, calling done with the result from the renderer's
// goroutine; a source already rendering is rendered once for all who ask.
// A result already made calls done at once.
func (s *renderService) request(k renderKey, done func(*rendered)) {
	if r, ok := s.cached(k); ok {
		done(r)
		return
	}
	s.mu.Lock()
	if _, queued := s.waiting[k]; !queued {
		s.queue = append(s.queue, k)
	}
	s.waiting[k] = append(s.waiting[k], done)
	s.quit = false
	if !s.running {
		s.running = true
		go s.run()
	}
	s.mu.Unlock()
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

// CloseRenderer closes the renderer's hidden window now, as the app's last
// window closes or the app quits: it would otherwise stay until the
// renderer has been idle for a while. The next diagram opens it again.
func CloseRenderer() {
	s := renderer
	s.mu.Lock()
	s.quit = true
	s.mu.Unlock()
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

// run renders what is queued, a batch at a time, opening the page for
// the first and closing it once idle.
func (s *renderService) run() {
	var page renderPage
	defer func() {
		if page != nil {
			page.close()
		}
	}()
	idle := time.NewTimer(s.idle)
	defer idle.Stop()
	for {
		s.mu.Lock()
		if s.quit && len(s.queue) == 0 {
			s.running = false
			s.mu.Unlock()
			return
		}
		batch := s.queue[:min(len(s.queue), renderBatch)]
		s.queue = s.queue[len(batch):]
		batch = append([]renderKey(nil), batch...)
		s.mu.Unlock()
		if len(batch) == 0 {
			idle.Reset(s.idle)
			select {
			case <-s.wake:
				continue
			case <-idle.C:
				s.mu.Lock()
				if len(s.queue) == 0 {
					s.running = false
					s.mu.Unlock()
					return
				}
				s.mu.Unlock()
				continue
			}
		}
		if page == nil {
			p, err := s.openPage()
			if err != nil {
				for _, k := range batch {
					s.finish(k, &rendered{err: fmt.Errorf("renderer unavailable: %w", err)})
				}
				continue
			}
			page = p
		}
		jobs := make([]renderJob, len(batch))
		for i, k := range batch {
			jobs[i] = renderJob{Kind: k.kind.name(), Dark: k.dark, Src: k.src}
		}
		ctx, cancel := context.WithTimeout(context.Background(), renderTimeout)
		outs, err := page.render(ctx, jobs)
		cancel()
		if err == nil && len(outs) != len(jobs) {
			err = errors.New("renderer answered for another number of sources")
		}
		if err != nil {
			// The page may be stuck: the next batch opens another.
			page.close()
			page = nil
			for _, k := range batch {
				s.finish(k, &rendered{err: err})
			}
			continue
		}
		for i, k := range batch {
			s.finish(k, k.kind.result(outs[i]))
		}
	}
}

func (k renderKind) name() string {
	switch k {
	case renderMermaid:
		return "mermaid"
	case renderMath:
		return "math"
	}
	return "inline-math"
}

// result makes a result of what the page answered for a source of kind k.
func (k renderKind) result(out renderOutput) *rendered {
	if out.Err != "" {
		return &rendered{err: errors.New(out.Err)}
	}
	if len(out.ViewBox) != 4 || out.ViewBox[2] <= 0 || out.ViewBox[3] <= 0 {
		return &rendered{err: errors.New("the SVG has no size")}
	}
	svg, err := ui.ParseSVG([]byte(out.SVG))
	if err != nil {
		return &rendered{err: err}
	}
	if missing := blockingFeatures(svg.Unsupported()); len(missing) > 0 {
		return &rendered{err: fmt.Errorf("the SVG uses what the preview doesn't draw: %s", strings.Join(missing, ", "))}
	}
	vb := out.ViewBox
	r := &rendered{svg: svg, cost: len(out.SVG)}
	if k == renderMermaid {
		r.w, r.h = float32(vb[2]), float32(vb[3])
	} else {
		// MathJax's viewBox is in thousandths of an em, its baseline at 0.
		r.w, r.h = float32(vb[2]/1000), float32(vb[3]/1000)
		r.depth = max(0, float32((vb[1]+vb[3])/1000))
	}
	return r
}

// blockingFeatures returns what of missing, the features of an SVG MyGo
// leaves out, loses content: elements (foreignObject, image, pattern…)
// and fonts. Animations, filters (Mermaid's drop shadows) and selectors
// of looks the diagram doesn't use only change how it looks.
func blockingFeatures(missing []string) []string {
	var out []string
	for _, m := range missing {
		if strings.HasPrefix(m, "<") || m == "@font-face" || m == "@import" {
			out = append(out, m)
		}
	}
	return out
}

// finish keeps r as k's result and tells those waiting for it.
func (s *renderService) finish(k renderKey, r *rendered) {
	s.mu.Lock()
	if e, ok := s.entries[k]; ok {
		s.bytes -= e.Value.(*renderEntry).r.cost
		s.order.Remove(e)
	}
	s.entries[k] = s.order.PushFront(&renderEntry{k, r})
	s.bytes += r.cost
	for s.order.Len() > renderCacheEntries || s.bytes > renderCacheBytes && s.order.Len() > 1 {
		last := s.order.Back()
		e := last.Value.(*renderEntry)
		s.order.Remove(last)
		delete(s.entries, e.key)
		s.bytes -= e.r.cost
	}
	waiting := s.waiting[k]
	delete(s.waiting, k)
	s.mu.Unlock()
	for _, done := range waiting {
		done(r)
	}
}

// webPage is the renderer's page: a hidden window's, which no project
// window owns, as a web view closes with its window.
type webPage struct {
	win *mygo.Window
}

// openWebPage opens the renderer's page and waits for its scripts.
func openWebPage() (renderPage, error) {
	// NewWindow panics without a web view, which Linux lacks unless
	// WebKitGTK is installed: the diagrams show their source instead.
	if !mygo.WebViewAvailable() {
		return nil, errors.New("no system web view (Linux needs WebKitGTK 6.0)")
	}
	html, err := rendererHTML()
	if err != nil {
		return nil, err
	}
	win := mygo.NewWindow(mygo.WindowOptions{
		Title: "KanCode Renderer", Hidden: true, SkipTaskbar: true, Width: 1200, Height: 900,
		Page: mygo.PageOptions{
			Untrusted: true,
			// A hidden page's timers would run once a second at most.
			BackgroundThrottling: mygo.ThrottlingOff,
			DevTools:             mygo.DevToolsDisabled,
			ContentRules:         []*mygo.ContentRules{offlineRules()},
		},
	})
	loaded := make(chan error, 1)
	page := win.Page()
	page.OnDidFinishLoad(func() {
		select {
		case loaded <- nil:
		default:
		}
	})
	page.OnDidFailLoad(func(e *mygo.LoadError) {
		select {
		case loaded <- e:
		default:
		}
	})
	// At a URL of MyGo's own scheme, which every web view handles: on
	// Windows MyGo then answers the page's request with html, where
	// without a base URL it goes to WebView2's NavigateToString, which
	// takes 2 MB at most, and the scripts are 8 MB.
	page.LoadHTML(html, "mygo://renderer/")
	select {
	case err = <-loaded:
	case <-time.After(renderTimeout):
		err = errors.New("the renderer's page didn't load")
	}
	if err == nil {
		var ready bool
		ready, err = mygo.EvalAs[bool](page, "return typeof window.kancodeRender === 'function'")
		if err == nil && !ready {
			err = errors.New("the renderer's scripts didn't start")
		}
	}
	if err != nil {
		win.Destroy()
		return nil, err
	}
	return &webPage{win: win}, nil
}

func (p *webPage) render(ctx context.Context, jobs []renderJob) ([]renderOutput, error) {
	in, err := json.Marshal(jobs)
	if err != nil {
		return nil, err
	}
	// Eval rather than messages: an untrusted page's postMessage drops
	// what is above 4 KiB, and SVGs are larger.
	raw, err := p.win.Page().EvalContext(ctx, "return await window.kancodeRender("+string(in)+")")
	if err != nil {
		return nil, err
	}
	return decodeRenderOutputs(raw)
}

// decodeRenderOutputs converts the JSON-decoded value returned by EvalContext
// into typed render outputs without marshaling and unmarshaling again.
func decodeRenderOutputs(raw any) ([]renderOutput, error) {
	if raw == nil {
		return nil, nil
	}
	items, ok := raw.([]any)
	if !ok {
		return nil, fmt.Errorf("renderer returned %T, want array", raw)
	}
	outs := make([]renderOutput, len(items))
	for i, item := range items {
		m, ok := item.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("renderer output %d is %T, want object", i, item)
		}
		var out renderOutput
		if v := m["svg"]; v != nil {
			s, ok := v.(string)
			if !ok {
				return nil, fmt.Errorf("renderer output %d svg is %T, want string", i, v)
			}
			out.SVG = s
		}
		if v := m["err"]; v != nil {
			s, ok := v.(string)
			if !ok {
				return nil, fmt.Errorf("renderer output %d err is %T, want string", i, v)
			}
			out.Err = s
		}
		if v := m["viewBox"]; v != nil {
			vb, ok := v.([]any)
			if !ok {
				return nil, fmt.Errorf("renderer output %d viewBox is %T, want array", i, v)
			}
			out.ViewBox = make([]float64, len(vb))
			for j, n := range vb {
				if n == nil {
					continue
				}
				f, ok := n.(float64)
				if !ok {
					return nil, fmt.Errorf("renderer output %d viewBox[%d] is %T, want number", i, j, n)
				}
				out.ViewBox[j] = f
			}
		}
		outs[i] = out
	}
	return outs, nil
}

func (p *webPage) close() { p.win.Destroy() }

// rendererHTML returns the page of the renderer: the bundled scripts, and
// the function rendering a batch.
func rendererHTML() (string, error) {
	mermaidJS, err := gunzip(mermaidGz)
	if err != nil {
		return "", err
	}
	mathjaxJS, err := gunzip(mathjaxGz)
	if err != nil {
		return "", err
	}
	var b strings.Builder
	b.Grow(len(mermaidJS) + len(mathjaxJS) + len(renderScript) + 1024)
	// Nothing leaves the page: no network, no fonts, no frames.
	b.WriteString(`<!doctype html><html><head><meta charset="utf-8">` +
		`<meta http-equiv="Content-Security-Policy" content="default-src 'none'; script-src 'unsafe-inline'; style-src 'unsafe-inline'; img-src data:">` +
		`<script>window.MathJax={startup:{typeset:false},options:{enableMenu:false},svg:{fontCache:'local'}};</script><script>`)
	writeScript(&b, mathjaxJS)
	b.WriteString("</script><script>")
	writeScript(&b, mermaidJS)
	b.WriteString("</script><script>")
	b.WriteString(renderScript)
	b.WriteString("</script></head><body></body></html>")
	return b.String(), nil
}

// writeScript writes js into a <script> element, which would end at a
// "</script" within it.
func writeScript(b *strings.Builder, js []byte) {
	b.WriteString(strings.ReplaceAll(string(js), "</script", `<\/script`))
}

func gunzip(data []byte) ([]byte, error) {
	r, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	return io.ReadAll(r)
}

// offlineRules returns content rules blocking every load from the
// network, compiled once, or nil where content rules aren't supported
// (the page's Content-Security-Policy still blocks them).
var offlineRules = sync.OnceValue(func() *mygo.ContentRules {
	// WebKit's patterns have no alternatives: a rule for each scheme.
	var rules []string
	for _, scheme := range []string{"https?", "wss?", "ftp"} {
		rules = append(rules, `{"trigger":{"url-filter":"^`+scheme+`:"},"action":{"type":"block"}}`)
	}
	r, err := mygo.CompileContentRules("kancode-preview-offline", "["+strings.Join(rules, ",")+"]")
	if err != nil {
		return nil
	}
	return r
})

// renderScript renders a batch of sources in the page. Mermaid labels are
// SVG text (htmlLabels off), as MyGo draws no foreignObject, and its
// strict security level escapes the HTML in labels and turns off click
// handlers. Its colors are GitHub's neutral ones (Primer), as the app's
// themes in internal/app/theme.go; the background, and the boxes under
// edge labels, are the preview's own, as the boxes are drawn half
// transparent over it. Pie slices take Primer's hues, a step brighter
// in the dark theme, as Mermaid draws them at 70% opacity.
var renderScript = `(() => {
const font = '"trebuchet ms", verdana, arial, sans-serif';
const themes = {
  light: {background: '#ffffff', primaryColor: '#f6f8fa', primaryBorderColor: '#afb8c1', primaryTextColor: '#1f2328',
    secondaryColor: '#ddf4ff', secondaryBorderColor: '#54aeff', tertiaryColor: '#f6f8fa', tertiaryBorderColor: '#d1d9e0',
    lineColor: '#59636e', textColor: '#1f2328', noteBkgColor: '#fff8c5', noteBorderColor: '#d4a72c', noteTextColor: '#1f2328',
    actorBkg: '#f6f8fa', actorBorder: '#afb8c1', actorTextColor: '#1f2328', signalColor: '#424a53', signalTextColor: '#1f2328',
    labelBackground: '#ffffff', edgeLabelBackground: '#ffffff', clusterBkg: '#ffffff', clusterBorder: '#d1d9e0',
    pie1: '#54aeff', pie2: '#4ac26b', pie3: '#d4a72c', pie4: '#fb8f44', pie5: '#ff8182', pie6: '#c297ff', pie7: '#ff80c8', pie8: '#afb8c1',
    pieStrokeColor: '#ffffff', pieOuterStrokeColor: '#d1d9e0', pieSectionTextColor: '#1f2328', pieTitleTextColor: '#1f2328', pieLegendTextColor: '#1f2328',
    fontFamily: font},
  dark: {darkMode: true, background: '#0d1117', primaryColor: '#212830', primaryBorderColor: '#3d444d', primaryTextColor: '#f0f6fc',
    secondaryColor: '#0f1b2e', secondaryBorderColor: '#1f6feb', tertiaryColor: '#151b23', tertiaryBorderColor: '#3d444d',
    lineColor: '#9198a1', textColor: '#f0f6fc', noteBkgColor: '#272215', noteBorderColor: '#9e6a03', noteTextColor: '#f0f6fc',
    actorBkg: '#212830', actorBorder: '#3d444d', actorTextColor: '#f0f6fc', signalColor: '#d1d7e0', signalTextColor: '#f0f6fc',
    labelBackground: '#0d1117', edgeLabelBackground: '#0d1117', clusterBkg: '#0d1117', clusterBorder: '#3d444d',
    pie1: '#388bfd', pie2: '#2ea043', pie3: '#bb8009', pie4: '#db6d28', pie5: '#f85149', pie6: '#a371f7', pie7: '#db61a2', pie8: '#9198a1',
    pieStrokeColor: '#0d1117', pieOuterStrokeColor: '#3d444d', pieSectionTextColor: '#f0f6fc', pieTitleTextColor: '#f0f6fc', pieLegendTextColor: '#f0f6fc',
    fontFamily: font},
};
let theme = '';
let n = 0;
const viewBox = (svg) => (svg.getAttribute('viewBox') || '').trim().split(/[\s,]+/).map(Number);
async function diagram(src, dark) {
  const want = dark ? 'dark' : 'light';
  if (theme !== want) {
    mermaid.initialize({startOnLoad: false, securityLevel: 'strict', htmlLabels: false, look: 'classic',
      flowchart: {htmlLabels: false}, theme: 'base', themeVariables: themes[want], fontFamily: font});
    theme = want;
  }
  const id = 'kc' + (++n);
  try {
    const {svg} = await mermaid.render(id, src);
    const doc = new DOMParser().parseFromString(svg, 'image/svg+xml');
    const root = doc.documentElement;
    if (root.nodeName !== 'svg') throw new Error('Mermaid made no SVG');
    const vb = viewBox(root);
    // Its own size rather than the page's width.
    root.setAttribute('width', vb[2]);
    root.setAttribute('height', vb[3]);
    root.removeAttribute('style');
    return {svg: new XMLSerializer().serializeToString(root), viewBox: vb};
  } finally {
    for (const el of [document.getElementById(id), document.getElementById('d' + id)]) el && el.remove();
  }
}
async function math(tex, display) {
  const node = await MathJax.tex2svgPromise(tex, {display});
  const svg = node.querySelector('svg');
  const err = node.querySelector('[data-mjx-error]');
  if (err) throw new Error(err.getAttribute('data-mjx-error'));
  if (!svg) throw new Error('MathJax made no SVG');
  return {svg: MathJax.startup.adaptor.outerHTML(svg), viewBox: viewBox(svg)};
}
window.kancodeRender = async (jobs) => {
  const out = [];
  for (const j of jobs) {
    try {
      out.push(j.kind === 'mermaid' ? await diagram(j.src, j.dark) : await math(j.src, j.kind === 'math'));
    } catch (e) {
      out.push({err: String((e && e.message) || e).slice(0, 300)});
    }
  }
  return out;
};
})();`

// itoa formats n for the renderer's and the previews' keys.
func itoa(n int) string { return strconv.Itoa(n) }
