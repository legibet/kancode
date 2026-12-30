package remote

import (
	"bytes"
	"compress/flate"
	"context"
	"errors"
	"io"
	"sync"
	"time"

	"github.com/egoist/mygo/plugins/terminal"
	"github.com/egoist/mygo/style"
	"github.com/legibet/kancode/internal/rpc"
)

// TermSize is the size of a terminal's screen in cells, and of a cell in
// pixels, which programs may ask.
type TermSize struct {
	Cols, Rows            int
	CellWidth, CellHeight int
}

// TermColors are the colors of the window showing a terminal, which the
// server's terminal answers the programs that ask them with: each as
// 0xRRGGBBAA, zero for none.
type TermColors struct {
	Foreground, Background, Cursor uint32
	Palette                        [16]uint32
}

func packColor(c style.Color) uint32 {
	if c == (style.Color{}) {
		return 0
	}
	return uint32(c.R)<<24 | uint32(c.G)<<16 | uint32(c.B)<<8 | uint32(c.A)
}

func unpackColor(v uint32) style.Color {
	if v == 0 {
		return style.Color{}
	}
	return style.RGBA(uint8(v>>24), uint8(v>>16), uint8(v>>8), float32(uint8(v))/255)
}

func colorsOf(t *terminal.Theme) *TermColors {
	c := &TermColors{Foreground: packColor(t.Foreground), Background: packColor(t.Background), Cursor: packColor(t.Cursor)}
	for i, p := range t.Palette {
		c.Palette[i] = packColor(p)
	}
	return c
}

func (c *TermColors) theme() *terminal.Theme {
	t := &terminal.Theme{Foreground: unpackColor(c.Foreground), Background: unpackColor(c.Background), Cursor: unpackColor(c.Cursor)}
	for i, p := range c.Palette {
		t.Palette[i] = unpackColor(p)
	}
	return t
}

// TermAttach is what a client attaches to a terminal with.
type TermAttach struct {
	// ID numbers the terminal among the client's.
	ID uint64
	// Start has the server start the terminal, a shell in Dir, when it
	// has none of the number: a client sets it until it has heard from
	// the terminal.
	Start bool
	Dir   string
	// Have is the last chunk the client has of the terminal's screen, 0
	// for none: its screen then starts over.
	Have   uint64
	Size   TermSize
	Colors *TermColors
	// Cursor is the cursor of the terminal that shows this one, which a
	// program that sets the cursor's shape back is to get.
	Cursor terminal.CursorStyle
}

// TermInput is what a client sends a terminal it is attached to, any of:
// what was typed, the size its window fits or the colors it shows, the
// last chunk its terminal took, and the user's clearing the screen.
type TermInput struct {
	Data   []byte
	Size   *TermSize
	Colors *TermColors
	Ack    uint64
	Clear  bool
}

// TermOutput is what a terminal sends a client attached: a chunk of a
// frame of its screen, or that its program ended.
type TermOutput struct {
	// Seq numbers the chunk; a client is sent each once and in order,
	// over however many connections. Fresh says the client's screen
	// starts over with it, and the stream the chunks are deflated in.
	Seq   uint64
	Fresh bool
	// Cols and Rows are the size of the screen the frame was drawn at,
	// which the client's takes before the chunk.
	Cols, Rows int
	// Data is the chunk, deflated, of Len bytes inflated.
	Len  int
	Data []byte

	Exited bool
}

func init() {
	rpc.RegisterError("remote.ErrNoTerminal", ErrNoTerminal)
}

// resizeDelay is how long a terminal's size stays as it is before the
// server is told: its terminal starts the client's screen over at each
// size it takes, which a window being dragged larger is not to ask for
// at every step.
const resizeDelay = 100 * time.Millisecond

// Terminal is a terminal on a machine, as the connection of the terminal
// that shows it here (terminal.Options.Conn, with ResizeByConn): what is
// typed goes to the server's terminal, and what that one shows comes
// back as frames this one reads. It outlives the host's connections:
// while there is none the screen stays as it is and what is typed is
// dropped, and with the next it goes on from where it was.
type Terminal struct {
	h      *Host
	id     uint64
	dir    string
	cursor terminal.CursorStyle
	stop   context.CancelFunc

	shown  chan struct{} // closed by Show
	resize func(cols, rows int)
	sized  chan struct{}   // closed as the size is first known
	chunks chan TermOutput // inflated, for Read
	ended  chan struct{}   // closed once nothing more comes
	closed chan struct{}   // closed by Close

	// Read's own: what is left of the chunk being read, its number, and
	// the size of the screen.
	cur        []byte
	curSeq     uint64
	cols, rows int

	mu sync.Mutex
	// away says the connection the terminal was attached over is gone:
	// what is typed meanwhile is dropped, not sent late. Before it first
	// attaches, a moment after it opens, what is typed waits.
	away     bool
	pending  TermInput     // what is to be sent
	notify   chan struct{} // there is something to send
	size     TermSize
	resizing *time.Timer
	colors   *TermColors
	err      error // why it ended, when not by its program ending
	once     sync.Once

	// run's own: the last chunk taken, whether the server was heard
	// from, and the stream the chunks are inflated from.
	have  uint64
	begun bool
	zin   bytes.Buffer
	zr    io.ReadCloser
}

// OpenTerminal returns a terminal of the machine, a login shell started
// in dir once the host is connected, for a terminal with the cursor
// given to show.
func (h *Host) OpenTerminal(dir string, cursor terminal.CursorStyle) *Terminal {
	ctx, stop := context.WithCancel(context.Background())
	t := &Terminal{
		h: h, dir: dir, cursor: cursor, stop: stop,
		shown: make(chan struct{}), sized: make(chan struct{}), chunks: make(chan TermOutput, 8),
		ended: make(chan struct{}), closed: make(chan struct{}), notify: make(chan struct{}, 1),
	}
	h.mu.Lock()
	h.terminal++
	t.id = h.terminal
	h.terminals[t.id] = t
	h.mu.Unlock()
	go t.run(ctx)
	return t
}

// Show starts the terminal's output: resize is called, from Read, with
// the size the server's screen took, before what was drawn at that size
// is read.
func (t *Terminal) Show(resize func(cols, rows int)) {
	t.resize = resize
	close(t.shown)
}

// Err returns why the terminal ended, when it did for another reason
// than its program ending or its being closed: its shell could not
// start, or its server let go of it.
func (t *Terminal) Err() error {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.err
}

// Dir returns the directory the terminal's shell is in, "" when the
// server can't tell.
func (t *Terminal) Dir(ctx context.Context) (string, error) {
	return call[string](ctx, t.h, "Terminal.Dir", t.id)
}

// run keeps the terminal attached to the server's, over one connection
// of the host after another, until it ends or is closed.
func (t *Terminal) run(ctx context.Context) {
	defer close(t.ended)
	// The shell starts at the size of the view, which is told as the
	// view is laid out: a moment later at most.
	select {
	case <-t.sized:
	case <-time.After(250 * time.Millisecond):
	case <-ctx.Done():
		return
	}
	var conn *rpc.Client
	for {
		var err error
		if conn, err = t.h.connection(ctx, conn); err != nil {
			return
		}
		exited, err := t.attach(ctx, conn)
		switch {
		case ctx.Err() != nil || exited:
			return
		case errors.Is(err, rpc.ErrClosed), errors.Is(err, errBroken):
			// Again over the next connection, or this one for a stream
			// that went wrong.
			if errors.Is(err, errBroken) {
				conn = nil
			}
		default:
			t.mu.Lock()
			t.err = err
			t.mu.Unlock()
			return
		}
	}
}

// errBroken is the failure of a stream of chunks that can't be followed.
var errBroken = errors.New("remote: terminal stream out of order")

// attach attaches to the server's terminal over conn until the call
// ends, and reports whether the terminal's program ended.
func (t *Terminal) attach(ctx context.Context, conn *rpc.Client) (exited bool, err error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	t.mu.Lock()
	a := TermAttach{ID: t.id, Start: !t.begun, Dir: t.dir, Have: t.have, Size: t.size, Colors: t.colors, Cursor: t.cursor}
	t.away = false
	// They go with the attaching.
	t.pending.Size, t.pending.Colors, t.pending.Ack = nil, nil, 0
	t.mu.Unlock()
	feed, fed := make(chan TermInput), make(chan struct{})
	var untaken []byte // what was typed and taken to send, but not sent
	// Nothing is taken to send over this connection once it has ended:
	// what is typed then is the next one's. Typed to a terminal the
	// server was not heard from yet, it still waits, with what this
	// connection was not given of it.
	defer func() {
		cancel()
		<-fed
		t.mu.Lock()
		if t.begun {
			t.away, t.pending = true, TermInput{}
		} else {
			t.pending.Data = append(untaken, t.pending.Data...)
		}
		t.mu.Unlock()
	}()
	go func() {
		defer close(fed)
		for {
			t.mu.Lock()
			m := t.pending
			t.pending = TermInput{}
			t.mu.Unlock()
			if len(m.Data) > 0 || m.Size != nil || m.Colors != nil || m.Ack > 0 || m.Clear {
				select {
				case feed <- m:
				case <-ctx.Done():
					untaken = m.Data
					return
				}
			}
			select {
			case <-t.notify:
			case <-ctx.Done():
				return
			}
		}
	}()
	var broken error
	err = conn.Pipe(ctx, "Terminal.Attach", []any{a}, feed, func(o TermOutput) {
		t.begun = true
		switch {
		case broken != nil:
		case o.Exited:
			exited = true
			cancel()
		default:
			if broken = t.take(o); broken != nil {
				cancel()
			}
		}
	})
	return exited, errors.Join(broken, err)
}

// take inflates a chunk and queues it for Read, unless it has it
// already, as one sent again.
func (t *Terminal) take(o TermOutput) error {
	switch {
	case o.Fresh:
		t.zin.Reset()
		t.zr = flate.NewReader(&t.zin)
	case o.Seq <= t.have:
		return nil
	case o.Seq != t.have+1 || t.zr == nil:
		t.have = 0 // start over
		return errBroken
	}
	t.zin.Write(o.Data)
	o.Data = make([]byte, o.Len)
	if _, err := io.ReadFull(t.zr, o.Data); err != nil {
		t.have = 0
		return errBroken
	}
	t.have = o.Seq
	select {
	case t.chunks <- o:
	case <-t.closed:
	}
	return nil
}

// Read reads the frames of the server's screen, and blocks while there
// is none, connected or not: an error would end the terminal that reads.
// It ends once the program did and its last frame was read.
func (t *Terminal) Read(p []byte) (int, error) {
	select {
	case <-t.shown:
	case <-t.closed:
		return 0, io.EOF
	}
	for len(t.cur) == 0 {
		// The terminal reads again once it took what it read: the chunk
		// before is acknowledged.
		if t.curSeq > 0 {
			t.send(func(m *TermInput) { m.Ack = t.curSeq })
			t.curSeq = 0
		}
		var c TermOutput
		select {
		case c = <-t.chunks:
		case <-t.closed:
			return 0, io.EOF
		case <-t.ended:
			select {
			case c = <-t.chunks: // queued before the end
			default:
				return 0, io.EOF
			}
		}
		if c.Cols != t.cols || c.Rows != t.rows {
			t.cols, t.rows = c.Cols, c.Rows
			t.resize(c.Cols, c.Rows)
		}
		t.cur, t.curSeq = c.Data, c.Seq
	}
	n := copy(p, t.cur)
	t.cur = t.cur[n:]
	return n, nil
}

// send has set add to what is sent next, unless the connection is gone.
func (t *Terminal) send(set func(m *TermInput)) {
	t.mu.Lock()
	if !t.away {
		set(&t.pending)
	}
	t.mu.Unlock()
	select {
	case t.notify <- struct{}{}:
	default:
	}
}

// Write sends what was typed, and never fails: an error would end the
// input of the terminal that writes for good.
func (t *Terminal) Write(p []byte) (int, error) {
	t.send(func(m *TermInput) { m.Data = append(m.Data, p...) })
	return len(p), nil
}

// ResizePixels tells the size the view fits, which the server's screen
// takes: this one's follows it (Show).
func (t *Terminal) ResizePixels(cols, rows, cellWidth, cellHeight int) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	first := t.size == TermSize{}
	t.size = TermSize{cols, rows, cellWidth, cellHeight}
	switch {
	case first:
		// It goes with the attaching, which waited for it, or follows
		// one that waited no longer.
		close(t.sized)
		if !t.away {
			size := t.size
			t.pending.Size = &size
			select {
			case t.notify <- struct{}{}:
			default:
			}
		}
	case t.resizing == nil:
		t.resizing = time.AfterFunc(resizeDelay, t.sendSize)
	default:
		t.resizing.Reset(resizeDelay)
	}
	return nil
}

func (t *Terminal) sendSize() {
	t.send(func(m *TermInput) {
		size := t.size
		m.Size = &size
	})
}

// UseTheme tells the colors the view shows.
func (t *Terminal) UseTheme(theme *terminal.Theme) error {
	if theme == nil {
		return nil
	}
	colors := colorsOf(theme)
	t.mu.Lock()
	t.colors = colors
	t.mu.Unlock()
	t.send(func(m *TermInput) { m.Colors = colors })
	return nil
}

// Clear clears the server's screen, as the user asks of the terminal
// here (terminal.Options.OnClear).
func (t *Terminal) Clear() {
	t.send(func(m *TermInput) { m.Clear = true })
}

// Close ends the terminal and its program on the machine.
func (t *Terminal) Close() error {
	t.once.Do(func() {
		close(t.closed)
		t.stop()
		t.h.mu.Lock()
		delete(t.h.terminals, t.id)
		t.h.mu.Unlock()
		// Told now if the host is connected; else as it next connects,
		// by the terminals it still has (Host.Attach).
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			_ = t.h.do(ctx, "Terminal.Close", t.id)
		}()
	})
	return nil
}
