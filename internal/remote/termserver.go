package remote

import (
	"bytes"
	"cmp"
	"compress/flate"
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/egoist/mygo/plugins/terminal"
)

// The server keeps a terminal for each of a client's: the program's
// output goes to it, whether a client is connected or not, and the
// client's own terminal shows it through a terminal.Mirror, whose frames
// bring a screen that showed the frames before to what the server's
// shows now. A client that comes back after its connection was lost goes
// on from the frames it has; nothing is replayed, and the two screens
// can't come to differ, as they could were the program's output sent to
// both.
//
// Frames go in numbered chunks, which the client acknowledges as its
// terminal has taken them. The server keeps those not acknowledged, to
// send again over the client's next connection, and makes no frame while
// too much is on its way: a program that prints faster than the
// connection carries has its output drawn as often as that allows, not
// queued.

const (
	// termChunk is the most of a frame sent at once, and termWindow how
	// much may wait for the client to acknowledge before the next frame
	// is held back.
	termChunk  = 16 << 10
	termWindow = 128 << 10
	// A frame follows the one before by frameEvery at least, and by
	// frameAfterKey for keyBoost after a key was typed, whose echo is not
	// to wait; and by frameShare times what the last one took to draw, up
	// to frameSlowest, so that drawing a large screen or scrollback over
	// and over leaves the terminal time to take its program's output.
	frameEvery    = 16 * time.Millisecond
	frameAfterKey = 3 * time.Millisecond
	keyBoost      = 100 * time.Millisecond
	frameShare    = 4
	frameSlowest  = 250 * time.Millisecond
	// termKill is how long a program has to end once its terminal closed
	// before it is killed.
	termKill = 3 * time.Second
)

// endings counts what the server is letting go of and has not seen to
// its end: the clients being closed, and the terminals closed whose
// programs still run. The server waits for them before it leaves. Each
// is counted under the lock that takes it from where the server keeps
// it, so that the server closing finds it either there or counted.
// Unlike a sync.WaitGroup, it may be added to while it is waited for.
type endings struct {
	mu   sync.Mutex
	n    int
	none sync.Cond // on mu: n is 0
}

func newEndings() *endings {
	e := &endings{}
	e.none.L = &e.mu
	return e
}

func (e *endings) add(n int) {
	e.mu.Lock()
	e.n += n
	e.mu.Unlock()
}

func (e *endings) done() {
	e.mu.Lock()
	if e.n--; e.n == 0 {
		e.none.Broadcast()
	}
	e.mu.Unlock()
}

// wait returns once nothing is counted.
func (e *endings) wait() {
	e.mu.Lock()
	for e.n > 0 {
		e.none.Wait()
	}
	e.mu.Unlock()
}

// termSession is a terminal the server keeps, and the program in it.
type termSession struct {
	term   *terminal.Terminal
	mirror *terminal.Mirror
	cmd    *exec.Cmd
	pty    *os.File // the terminal's other end
	ending *endings // the server's, which the session is counted in from its closing until its programs ended
	// taking is held as a client attaches and as what a client sent is
	// taken, so that what the client attached before sent is not taken
	// after: a size or a key of a connection replaced, arriving late.
	taking sync.Mutex
	wake   chan struct{} // there may be something to send
	typed  chan struct{} // a key was typed
	done   chan struct{} // closed with the session
	reaped chan struct{} // closed once the program ended and was waited for

	// passed is how many rows may have scrolled by since the last frame,
	// and chunk how many of them with the output read last, which the
	// terminal may not have taken yet. typedAt is when a key was last
	// typed, in nanoseconds.
	passed, chunk atomic.Int64
	cols          atomic.Int64
	typedAt       atomic.Int64

	mu sync.Mutex
	// emit sends to the client attached, nil while none is. attached
	// counts the attachments.
	emit     func(TermOutput)
	attached uint64
	// restart says the client's screen is to start over, and resend that
	// it is to be sent again what it did not acknowledge: one of them as
	// a client attaches.
	restart, resend bool
	dirty           bool      // the screen may differ from the last frame
	size            *TermSize // asked for, and not taken yet
	after           []byte    // follows the next frame: the directory the shell reported last
	seq             uint64    // the last chunk made
	unacked         []TermOutput
	unackedN        int
	exited, told    bool // the program ended; the client attached was told
	closed          bool

	// The pacer's own: the stream the chunks are deflated in, which goes
	// on from one to the next until the client's screen starts over.
	zbuf bytes.Buffer
	zw   *flate.Writer
}

// ptyConn is a terminal's program, as the terminal's Conn. The terminal
// reads again once it has taken what it read before: that is when there
// is something new to frame.
type ptyConn struct {
	f       *os.File
	t       *termSession
	start   chan struct{} // closed once the terminal has its size
	pending bool
}

func (c *ptyConn) Read(p []byte) (int, error) {
	<-c.start
	if c.pending {
		c.pending = false
		c.t.output()
	}
	n, err := c.f.Read(p)
	if n > 0 {
		c.pending = true
		// No more rows than it has newlines, and lines that wrap.
		rows := int64(bytes.Count(p[:n], []byte{'\n'})) + int64(n)/max(c.t.cols.Load(), 1) + 1
		c.t.chunk.Store(rows)
		c.t.passed.Add(rows)
	}
	return n, err
}

func (c *ptyConn) Write(p []byte) (int, error) { return c.f.Write(p) }
func (c *ptyConn) Close() error                { return c.f.Close() }

func (c *ptyConn) ResizePixels(cols, rows, cellWidth, cellHeight int) error {
	c.t.cols.Store(int64(cols))
	return setWinsize(c.f, TermSize{cols, rows, cellWidth, cellHeight})
}

// startTerminal starts the user's shell in dir, as a login shell, in a
// terminal of the size and colors a's client shows it with. ending
// counts the terminals whose programs are still to end.
func startTerminal(a TermAttach, ending *endings) (*termSession, error) {
	if err := terminal.Load(); err != nil {
		return nil, err
	}
	shell := cmp.Or(os.Getenv("SHELL"), "/bin/sh")
	cmd := exec.Command(shell)
	cmd.Args = []string{"-" + filepath.Base(shell)} // a login shell, as terminals start
	cmd.Dir = a.Dir
	cmd.Env = append(os.Environ(), "TERM=xterm-256color", "COLORTERM=truecolor")
	if os.Getenv("LANG") == "" && os.Getenv("LC_ALL") == "" && os.Getenv("LC_CTYPE") == "" {
		// A server started over ssh may have no locale: one of UTF-8, as
		// the terminal is.
		locale := "C.UTF-8"
		if runtime.GOOS == "darwin" {
			locale = "en_US.UTF-8"
		}
		cmd.Env = append(cmd.Env, "LANG="+locale)
	}
	size := a.Size
	if size.Cols <= 0 || size.Rows <= 0 {
		size.Cols, size.Rows = 80, 24
	}
	f, err := startPTY(cmd, size)
	if err != nil {
		return nil, err
	}
	t := &termSession{
		cmd: cmd, pty: f, ending: ending, wake: make(chan struct{}, 1), typed: make(chan struct{}, 1),
		done: make(chan struct{}), reaped: make(chan struct{}), restart: true,
	}
	t.cols.Store(int64(size.Cols))
	conn := &ptyConn{f: f, t: t, start: make(chan struct{})}
	t.term, err = terminal.New(terminal.Options{
		Conn:          conn,
		NoExitMessage: true,
		// What a program that sets the cursor's shape back gets: the
		// client's, which the frames then name.
		Cursor: a.Cursor,
		// A program reading the clipboard is answered by the client's
		// terminal, which decides as for a program of its own computer.
		ClipboardRead: terminal.ClipboardForward,
		// The directory a shell reports is not part of what a terminal
		// shows: it follows the frames as the shell wrote it.
		OnDirChange: func(dir string) {
			t.mu.Lock()
			t.after = fmt.Appendf(nil, "\x1b]7;%s\x1b\\", (&url.URL{Scheme: "file", Path: dir}).String())
			t.dirty = true
			t.mu.Unlock()
			t.poke()
		},
	})
	if err == nil {
		t.mirror, err = t.term.NewMirror()
	}
	if err != nil {
		close(conn.start)
		if t.term != nil {
			t.term.Close()
		}
		f.Close()
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		return nil, err
	}
	if a.Colors != nil {
		t.term.UseTheme(a.Colors.theme())
	}
	t.term.ResizePixels(size.Cols, size.Rows, size.CellWidth, size.CellHeight)
	close(conn.start)
	go func() {
		<-t.term.Done()
		_ = cmd.Wait()
		close(t.reaped)
		t.mu.Lock()
		t.exited, t.dirty = true, true
		t.mu.Unlock()
		t.poke()
	}()
	go t.pace()
	return t, nil
}

func (t *termSession) poke() {
	select {
	case t.wake <- struct{}{}:
	default:
	}
}

// output tells that the screen may have changed.
func (t *termSession) output() {
	t.mu.Lock()
	t.dirty = true
	t.mu.Unlock()
	t.poke()
}

// running reports whether a command runs in the terminal's shell: one
// the shell put in the foreground, as it does all but those it is told
// to run in the background.
func (t *termSession) running() bool {
	t.mu.Lock()
	over := t.exited || t.closed
	t.mu.Unlock()
	if over {
		return false
	}
	group := foreground(t.pty)
	return group != 0 && group != t.cmd.Process.Pid
}

// attach has the terminal send to emit from now on, in place of whoever
// it sent to, and returns the attachment's number, for input and detach,
// or 0 when live reports that the connection asking is no longer its
// client's: the one made since may have attached, which a late call is
// not to undo. A client that has chunks of the stream as it stands goes
// on from them; another screen, or one that missed some, starts over.
func (t *termSession) attach(a TermAttach, emit func(TermOutput), live func() bool) (mine uint64) {
	t.taking.Lock()
	defer t.taking.Unlock()
	t.mu.Lock()
	if !live() {
		t.mu.Unlock()
		return 0
	}
	t.attached++
	mine = t.attached
	t.emit, t.told = emit, false
	if acked := t.seq - uint64(len(t.unacked)); a.Have == 0 || a.Have < acked || a.Have > t.seq {
		t.restart = true
	} else {
		t.ack(a.Have)
		t.resend = true
	}
	if a.Size.Cols > 0 && a.Size.Rows > 0 {
		t.size = &a.Size
	}
	t.dirty = true
	t.mu.Unlock()
	if a.Colors != nil {
		t.term.UseTheme(a.Colors.theme())
	}
	t.poke()
	return mine
}

// detach ends the attachment numbered mine, unless another took its
// place.
func (t *termSession) detach(mine uint64) {
	t.mu.Lock()
	if t.attached == mine {
		t.emit = nil
	}
	t.mu.Unlock()
}

// ack forgets the chunks up to seq, which the client's terminal took;
// t.mu is held.
func (t *termSession) ack(seq uint64) {
	for len(t.unacked) > 0 && t.unacked[0].Seq <= seq {
		t.unackedN -= len(t.unacked[0].Data)
		t.unacked = t.unacked[1:]
	}
}

// input takes what the client of the attachment numbered mine sends,
// while that is the terminal's attachment.
func (t *termSession) input(mine uint64, m TermInput) {
	t.taking.Lock()
	defer t.taking.Unlock()
	t.mu.Lock()
	current := t.attached == mine
	t.mu.Unlock()
	if !current {
		return
	}
	if m.Colors != nil {
		t.term.UseTheme(m.Colors.theme())
	}
	if m.Clear && t.term.ClearScreen() {
		t.output()
	}
	if len(m.Data) > 0 {
		t.typedAt.Store(time.Now().UnixNano())
		select {
		case t.typed <- struct{}{}:
		default:
		}
		t.term.Send(m.Data)
	}
	if m.Size == nil && m.Ack == 0 {
		return
	}
	t.mu.Lock()
	if m.Size != nil && m.Size.Cols > 0 && m.Size.Rows > 0 {
		t.size, t.dirty = m.Size, true
	}
	t.ack(m.Ack)
	t.mu.Unlock()
	t.poke()
}

// pace sends the client what it is to get, as there is something and
// someone to send it to.
func (t *termSession) pace() {
	var last time.Time     // when the last frame was drawn
	var took time.Duration // and how long that took
	for {
		select {
		case <-t.wake:
		case <-t.done:
			return
		}
		for t.step(&last, &took) {
		}
	}
}

// step sends the next of what the client attached is to get: the chunks
// to send again, a frame, or the program's end. It reports whether there
// may be more to send at once. Everything it sends goes to the client
// attached as it began: one attaching meanwhile is sent nothing of it,
// and is sent again, or starts over, with the step after.
func (t *termSession) step(last *time.Time, took *time.Duration) bool {
	t.mu.Lock()
	emit, attached := t.emit, t.attached
	switch {
	case emit == nil || t.closed:
		t.mu.Unlock()
		return false
	case t.restart:
		// Nothing sent before is of any use to the screen that starts
		// over.
		t.unacked, t.unackedN, t.resend = nil, 0, false
	case t.resend:
		t.resend = false
		again := slices.Clone(t.unacked)
		t.mu.Unlock()
		for _, c := range again {
			emit(c)
		}
		return true
	case t.dirty && t.unackedN >= termWindow:
		t.mu.Unlock()
		return false // until the client acknowledges
	case !t.dirty:
		tell := t.exited && !t.told
		t.told = t.told || tell
		t.mu.Unlock()
		if tell {
			emit(TermOutput{Exited: true})
		}
		return false
	}
	t.mu.Unlock()
	if !t.wait(*last, *took) {
		return false
	}

	t.mu.Lock()
	if t.attached != attached {
		// Another client attached meanwhile: what it asked for is its.
		t.mu.Unlock()
		return true
	}
	restart, size, after := t.restart, t.size, t.after
	t.restart, t.dirty, t.size, t.after = false, false, nil, nil
	t.mu.Unlock()
	if size != nil {
		t.term.ResizePixels(size.Cols, size.Rows, size.CellWidth, size.CellHeight)
	}
	// MyGo v1.0.0-beta.19's Mirror takes the growth of the scrollback for
	// the rows that passed when none it knew are left, which is fewer
	// once the scrollback is full, and the rest are lost to the client:
	// as many rows as the terminal holds may have passed, so it starts
	// over, which sends no more than the rows would have been.
	if restart || t.passed.Load() >= int64(t.term.Viewport().Total) {
		restart = true
		t.mirror.Reset()
		t.zw, _ = flate.NewWriter(&t.zbuf, flate.BestSpeed)
	}
	start := time.Now()
	frame, due := t.mirror.Frame()
	cols, rows := t.term.Size()
	*last = time.Now()
	*took = last.Sub(start)
	if due {
		// A program holds its screen back, for a second at most: its
		// output wakes the pacer, and the timer does for one that writes
		// nothing more.
		t.mu.Lock()
		t.restart, t.dirty = t.restart || restart, true
		if t.after == nil {
			t.after = after
		}
		t.mu.Unlock()
		time.AfterFunc(100*time.Millisecond, t.poke)
		return false
	}
	t.passed.Store(t.chunk.Load())
	t.send(emit, append(frame, after...), cols, rows, restart)
	return true
}

// wait waits for the time of the next frame, and reports whether the
// session is still there.
func (t *termSession) wait(last time.Time, took time.Duration) bool {
	for {
		every := frameEvery
		if time.Since(time.Unix(0, t.typedAt.Load())) < keyBoost {
			every = frameAfterKey
		}
		d := max(every, min(frameShare*took, frameSlowest)) - time.Since(last)
		if d <= 0 {
			return true
		}
		select {
		case <-time.After(d):
			return true
		case <-t.typed: // again, by the shorter wait after a key
		case <-t.done:
			return false
		}
	}
}

// send sends a frame drawn at the size given, in chunks, each kept until
// the client acknowledges it. fresh says the client's screen starts over
// with it.
func (t *termSession) send(emit func(TermOutput), frame []byte, cols, rows int, fresh bool) {
	for len(frame) > 0 {
		n := min(len(frame), termChunk)
		t.zbuf.Reset()
		_, _ = t.zw.Write(frame[:n])
		_ = t.zw.Flush()
		frame = frame[n:]
		t.mu.Lock()
		t.seq++
		c := TermOutput{Seq: t.seq, Fresh: fresh, Cols: cols, Rows: rows, Len: n, Data: bytes.Clone(t.zbuf.Bytes())}
		t.unacked = append(t.unacked, c)
		t.unackedN += len(c.Data)
		t.mu.Unlock()
		emit(c)
		fresh = false
	}
}

// dir returns the directory the terminal's shell is in, as far as it
// can tell: what the shell reported, or on Linux where its process is.
func (t *termSession) dir() string {
	if dir := t.term.Dir(); dir != "" {
		return dir
	}
	dir, _ := os.Readlink(fmt.Sprintf("/proc/%d/cwd", t.cmd.Process.Pid))
	return dir
}

// close ends the terminal and its programs: closing the terminal hangs
// it up, which the shell and the command it runs are told (SIGHUP), and
// what goes on all the same of the shell's process group and of the
// command's is killed after termKill. What a shell took off the
// terminal goes on, as it would after any terminal: the jobs it runs in
// the background, unless it ends them itself, and those started with
// nohup. A shell without job control has them in its own group, where
// they end with it.
//
// It is called once, by whoever took the terminal from its client's,
// having counted it in t.ending as it did.
func (t *termSession) close() {
	t.mu.Lock()
	t.closed = true
	t.mu.Unlock()
	close(t.done)
	shell := t.cmd.Process.Pid
	groups := []int{shell}
	if job := foreground(t.pty); job != 0 && job != shell {
		groups = append(groups, job)
	}
	t.mirror.Close()
	t.term.Close()
	go func() {
		defer t.ending.done()
		end := time.Now().Add(termKill)
		select {
		case <-t.reaped:
		case <-time.After(termKill):
		}
		// What the shell ran has as long as the shell had, though the
		// shell left at once.
		for _, group := range groups {
			for groupLives(group) && time.Now().Before(end) {
				time.Sleep(termKill / 60)
			}
			killGroup(group, shell)
		}
		<-t.reaped
	}()
}

// ErrNoTerminal is the failure of attaching to a terminal the server
// does not keep: its server ended since, or let go of it.
var ErrNoTerminal = errors.New("the terminal is gone")

// terminalService is a client's terminals, over the connection numbered
// conn.
type terminalService struct {
	c    *client
	conn uint64
}

// live reports whether the service's connection is the client's still.
func (s terminalService) live() bool { return s.c.conn.Load() == s.conn }

// get returns the client's terminal a names, starting it when a says so
// and there is none of that number, unless the client closed it. A
// connection the client replaced starts none: the one made since has
// told which terminals are open (Keep), and would not hear of this one.
func (s terminalService) get(a TermAttach) (*termSession, error) {
	c := s.c
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.gone || !s.live() {
		return nil, context.Canceled
	}
	if t := c.terminals[a.ID]; t != nil {
		return t, nil
	}
	if !a.Start || c.closedTerminals[a.ID] {
		return nil, ErrNoTerminal
	}
	t, err := startTerminal(a, c.ending)
	if err != nil {
		return nil, err
	}
	c.terminals[a.ID] = t
	return t, nil
}

// Attach shows the client a terminal, started if need be, until ctx or
// the terminal ends: what the client sends goes to the terminal, and
// emit gets the frames of its screen, then its program's end.
func (s terminalService) Attach(ctx context.Context, a TermAttach, in <-chan TermInput, emit func(TermOutput)) error {
	t, err := s.get(a)
	if err != nil {
		return err
	}
	mine := t.attach(a, emit, s.live)
	if mine == 0 {
		return context.Canceled
	}
	defer t.detach(mine)
	for {
		select {
		case m := <-in:
			t.input(mine, m)
		case <-ctx.Done():
			return ctx.Err()
		case <-t.done:
			return ErrNoTerminal
		}
	}
}

// Dir returns the directory the terminal's shell is in, "" when the
// server can't tell.
func (s terminalService) Dir(_ context.Context, id uint64) (string, error) {
	s.c.mu.Lock()
	t := s.c.terminals[id]
	s.c.mu.Unlock()
	if t == nil {
		return "", ErrNoTerminal
	}
	return t.dir(), nil
}

// Close ends the terminal and its program.
func (s terminalService) Close(_ context.Context, id uint64) error {
	s.c.closeTerminals(func(n uint64) bool { return n == id }, id)
	return nil
}

// Keep ends the client's terminals numbered below the number given but
// those listed: the ones it closed while it had no connection to say
// so.
func (s terminalService) Keep(_ context.Context, ids []uint64, below uint64) error {
	s.c.closeTerminals(func(n uint64) bool { return n < below && !slices.Contains(ids, n) })
	return nil
}

// closeTerminals ends the client's terminals that match, and has those
// numbered closed never start.
func (c *client) closeTerminals(match func(id uint64) bool, closed ...uint64) {
	var ended []*termSession
	c.mu.Lock()
	for id, t := range c.terminals {
		if match(id) {
			ended = append(ended, t)
			delete(c.terminals, id)
			closed = append(closed, id)
		}
	}
	if !c.gone {
		for _, id := range closed {
			c.closedTerminals[id] = true
		}
	}
	c.ending.add(len(ended))
	c.mu.Unlock()
	for _, t := range ended {
		t.close()
	}
}

// busy reports whether a program runs in a terminal of the client's.
func (c *client) busy() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, t := range c.terminals {
		if t.running() {
			return true
		}
	}
	return false
}
