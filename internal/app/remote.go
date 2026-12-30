package app

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/legibet/kancode/internal/host"
	"github.com/legibet/kancode/internal/remote"
)

// A machine reached over SSH (docs/remote.md) is connected as its first
// window opens and stays so while it has one: a connection lost, as a
// laptop sleeps or changes networks, is made again by itself, and
// everything of the machine the app holds here (documents with their
// unsaved text, tabs, the file list) stays meanwhile.

// connPhase is where a machine's connection is.
type connPhase int

const (
	connOnline       connPhase = iota // connected, as this computer always is
	connConnecting                    // being connected, for the first time or as the user asks
	connReconnecting                  // lost, and tried again by itself
	connFailed                        // given up, until the user asks again
)

// connState is a machine's connection, for the views.
type connState struct {
	phase connPhase
	// step says what connecting is at, as installing the server, and
	// done how far, from 0 to 1, when that is known.
	step string
	done float64
	err  error // why it is not connected
}

// reason is why the machine is not connected, in words for the user: ""
// while it is, and for a connection just lost, which says nothing more.
func (st connState) reason() string {
	if errors.Is(st.err, host.ErrOffline) {
		return ""
	}
	return errorText(st.err)
}

// link keeps a remote machine connected.
type link struct {
	m      *machine
	target remote.Target
	host   *remote.Host
	// known says the machine was connected before this link: a project of
	// it is remembered.
	known bool
	stop  context.CancelFunc
	gone  <-chan struct{} // closed as the app is done with the machine
	ended chan struct{}   // closed once it has let go of the machine
	retry chan struct{}   // the user asks to try now

	mu      sync.Mutex
	state   connState
	changed chan struct{} // closed as state changes
	// unasked says the attempt under way is the link's own, to connect
	// again: what ssh asks in it is turned down, not put to a user in
	// the middle of typing something else. declined says a question of
	// the attempt was turned down, by the user or so, and answered that
	// the user answered one.
	unasked, declined, answered bool
}

// Why a machine is not connected, in the app's words where ssh's would
// mislead: it reports a question turned down as a failure of its own.
var (
	errSignIn   = errors.New("connecting again needs you to sign in")
	errCanceled = errors.New("signing in was canceled")
)

// retryDelays are the waits between the attempts to connect again, the
// last one from then on.
var retryDelays = []time.Duration{0, time.Second, 2 * time.Second, 5 * time.Second, 10 * time.Second, 30 * time.Second}

// run connects the machine and keeps it so until ctx ends. A connection
// lost is made again unasked, for as long as that takes, and so is the
// first one to a machine connected before, as the windows of its projects
// are restored before the network is back. A failure waits for the user
// before the machine was ever connected, where the name typed may be
// wrong, and once ssh asks something: connecting again as the user asks
// then puts ssh's questions to them, and what they answer failing is
// theirs to see.
//
// It starts once the link before it to the same machine has ended (nil
// for none), and ends by telling the server that the app is done with
// the machine, over the connection it has then: the server stops what
// it ran for this KanCode. One link's connections thus never arrive
// among another's, which the server would take for the newer session.
func (l *link) run(ctx context.Context, before <-chan struct{}) {
	defer close(l.ended)
	if before != nil {
		<-before
	}
	if ctx.Err() != nil {
		return
	}
	var conn io.Closer // the connection made last
	defer func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		l.host.Bye(ctx)
		// Whoever closed the connection, or is closing it: this returns
		// once its ssh has left, which the app waits for as it quits.
		if conn != nil {
			conn.Close()
		}
	}()
	dialer := &remote.Dialer{
		Servers: remote.Servers{Dir: os.Getenv("KANCODE_SERVER_DIR"), Cache: userFile("Servers")},
	}
	if askpass, err := remote.ServeAskpass(l.ask); err != nil {
		log.Printf("ssh askpass: %v", err) // ssh then fails where it has to ask
	} else {
		defer askpass.Close()
		dialer.Askpass = askpass.Env
	}
	was := l.known   // connected once
	asked := true    // the user asked for the attempt
	var failed error // why the attempt before failed
	for attempt := 0; ; attempt++ {
		st := connState{phase: connConnecting, step: "Connecting…"}
		if !asked {
			// An attempt of the link's own still says why it makes it.
			st.phase, st.err = connReconnecting, failed
		}
		l.set(st)
		dialer.Progress = func(step string, done float64) {
			st.step, st.done = step, done
			l.set(st)
		}
		l.mu.Lock()
		l.unasked, l.declined, l.answered = !asked, false, false
		l.mu.Unlock()
		made, lost, err := l.connect(ctx, dialer)
		if made != nil {
			conn = made
		}
		if ctx.Err() != nil {
			return
		}
		if asked {
			l.asksNoMore() // asked for again while it was being done
		}
		if err == nil {
			was, asked, attempt = true, false, 0
			l.set(connState{})
			l.m.app.post(l.m.cameOnline)
			select {
			case <-lost:
			case <-ctx.Done():
				return
			}
			// Whoever asked while it was connected asked for nothing: a
			// window that still showed the attempt before.
			l.asksNoMore()
			l.mu.Lock()
			l.declined, l.answered = false, false
			l.mu.Unlock()
			err = host.ErrOffline
		}
		l.mu.Lock()
		declined, answered := l.declined, l.answered
		l.mu.Unlock()
		if !was || declined || answered {
			switch {
			case declined && !asked:
				err = errSignIn
			case declined:
				err = errCanceled
			}
			l.set(connState{phase: connFailed, err: err})
			select {
			case <-l.retry:
			case <-ctx.Done():
				return
			}
			asked, attempt = true, 0
			continue
		}
		asked, failed = false, err
		l.set(connState{phase: connReconnecting, err: err})
		select {
		case <-time.After(retryDelays[min(attempt, len(retryDelays)-1)]):
		case <-l.retry:
			asked, attempt = true, 0
		case <-ctx.Done():
			return
		}
	}
}

// asksNoMore forgets that the user asked for an attempt.
func (l *link) asksNoMore() {
	select {
	case <-l.retry:
	default:
	}
}

// connect makes a connection to the machine and gives it to the host:
// lost is closed as it ends.
func (l *link) connect(ctx context.Context, d *remote.Dialer) (conn io.Closer, lost <-chan struct{}, err error) {
	c, err := d.Dial(ctx, l.target)
	if err != nil {
		return nil, nil, err
	}
	lost, err = l.host.Attach(ctx, c)
	return c, lost, err
}

func (l *link) set(st connState) {
	l.mu.Lock()
	l.state = st
	close(l.changed)
	l.changed = make(chan struct{})
	l.mu.Unlock()
	l.m.app.post(func() { l.m.conn.Set(st) })
}

// ask puts a question of ssh's to the user, in a window of the machine.
func (l *link) ask(q remote.Question) (string, bool) {
	type answer struct {
		text string
		ok   bool
	}
	// ssh asks for a password again as often as it takes one: once
	// turned down, so is the rest of the attempt.
	l.mu.Lock()
	l.declined = l.declined || l.unasked
	declined := l.declined
	l.mu.Unlock()
	if declined {
		return "", false
	}
	got := make(chan answer, 1)
	l.m.app.post(func() {
		// In the window the user is at, if it is one of the machine's.
		ws := l.m.windows()
		w := l.m.app.focused
		if !slices.Contains(ws, w) {
			if len(ws) == 0 {
				got <- answer{}
				return
			}
			w = ws[len(ws)-1]
		}
		w.askSSH(q, func(text string, ok bool) { got <- answer{text, ok} })
	})
	// Nobody answers once the app is done with the machine, or quits.
	var a answer
	select {
	case a = <-got:
	case <-l.gone:
	}
	l.mu.Lock()
	l.declined, l.answered = !a.ok, a.ok
	l.mu.Unlock()
	return a.text, a.ok
}

// online waits for the machine to be connected, however long that takes:
// until ctx ends.
func (m *machine) online(ctx context.Context) error {
	l := m.link
	if l == nil {
		return nil
	}
	for {
		l.mu.Lock()
		st, changed := l.state, l.changed
		l.mu.Unlock()
		if st.phase == connOnline {
			return nil
		}
		select {
		case <-changed:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

// reconnect tries to connect the machine now, as the user asks.
func (m *machine) reconnect() {
	if l := m.link; l != nil {
		select {
		case l.retry <- struct{}{}:
		default:
		}
	}
}

// cameOnline follows the machine's being connected, for the first time
// or again: what the app holds of it may be behind. The sessions shown
// watch again by themselves (activate), and read all they show as they
// do.
func (m *machine) cameOnline() {
	m.readInfo()
	m.docs.CheckAll()
}

// why words err for the user: a machine out of reach is named.
func (m *machine) why(err error) string {
	if errors.Is(err, host.ErrOffline) {
		return m.title() + " is not connected"
	}
	return err.Error()
}

// title names the machine in a window, as the user named it: the same
// host under another user or port is another machine.
func (m *machine) title() string {
	if m.link == nil {
		return ""
	}
	return m.link.target.String()
}

// key returns what the state knows a project of the machine by: its
// path on this computer, and the machine before it on another.
func (m *machine) key(path string) string {
	if m.id == "" || path == "" {
		return path
	}
	return "ssh://" + m.id + path
}

// splitKey returns the machine and path of a project's key, "" for this
// computer. A path on a remote machine starts with a slash, which no
// target holds.
func splitKey(key string) (id, path string) {
	rest, ok := strings.CutPrefix(key, "ssh://")
	if !ok {
		return "", key
	}
	i := strings.Index(rest, "/")
	if i < 0 {
		return rest, ""
	}
	return rest[:i], rest[i:]
}

// remoteMachine returns the machine t names, which it starts connecting
// to if the app has nothing of it yet.
func (a *App) remoteMachine(t remote.Target) *machine {
	id := t.String()
	if m := a.remotes[id]; m != nil {
		return m
	}
	// What the app keeps of a machine is kept by its name, under one a
	// file system takes.
	sum := sha256.Sum256([]byte(id))
	dir := userFile(filepath.Join("Remote", hex.EncodeToString(sum[:8])))
	if a.state.Client == "" {
		a.state.Client = rand.Text()
		a.saveSoon()
	}
	// The server knows this KanCode's connections to the machine by the
	// two names: it may be reached as another target too, which is
	// another machine here.
	h := remote.NewHost(a.state.Client + " " + id)
	m := newMachine(a, h, filepath.Join(dir, "Backups"), filepath.Join(dir, "History"))
	m.id = id
	ctx, stop := context.WithCancel(context.Background())
	known := false
	for key := range a.state.Projects {
		of, _ := splitKey(key)
		known = known || of == id
	}
	m.link = &link{m: m, target: t, host: h, known: known, stop: stop, gone: ctx.Done(), ended: make(chan struct{}), retry: make(chan struct{}, 1),
		state: connState{phase: connConnecting}, changed: make(chan struct{})}
	m.conn.Set(m.link.state)
	a.remotes[id] = m
	m.restoreBackups()
	m.history.PruneAsync()
	go m.link.run(ctx, a.leaving[id])
	return m
}

// left follows a window of the machine closing. A remote machine no
// window shows any more is let go of: the server there is told, and
// stops what it ran for this KanCode.
func (a *App) left(m *machine) {
	if m.link == nil || len(m.windows()) > 0 || a.remotes[m.id] != m {
		return
	}
	delete(a.remotes, m.id)
	m.history.Flush()
	if err := m.docs.Flush(); err != nil {
		log.Printf("back up documents of %s: %v", m.id, err)
	}
	m.link.stop()
	a.leaving[m.id] = m.link.ended
}

// byeAll lets go of every remote machine as the app quits, waiting
// shortly for their servers to hear of it: one that does not keeps what
// it ran for a while, as for a connection lost.
func (a *App) byeAll() {
	var all sync.WaitGroup
	for _, m := range a.remotes {
		all.Go(func() {
			m.link.stop()
			<-m.link.ended
		})
	}
	for _, ended := range a.leaving {
		all.Go(func() { <-ended })
	}
	told := make(chan struct{})
	go func() {
		all.Wait()
		close(told)
	}()
	select {
	case <-told:
	case <-time.After(4 * time.Second):
	}
}

// openRemote opens path on the machine t names, in a window of its own
// that shows the connection being made: a folder as a project, a file
// where show puts it, and with no path what the user chooses there. A
// project restored, known by key, opens in the window numbered slot, in
// the worktree it showed last.
func (a *App) openRemote(t remote.Target, o opening) *Window {
	m := a.remoteMachine(t)
	w := a.newEmptyWindow(m, o.slot, nil)
	w.waiting = m.key(o.project)
	w.native.Focus()
	ctx := w.session.Peek().ctx // the window's session without a folder ends with it, or as a project loads
	go func() {
		if m.online(ctx) != nil {
			return
		}
		if o.path == "" && o.project == "" {
			a.post(func() {
				if ctx.Err() == nil {
					w.openRemoteFolder()
				}
			})
			return
		}
		path := o.path
		if o.project != "" {
			if dir, err := m.ProjectDir(ctx, o.project, path); err == nil {
				path = dir
			}
		}
		pl, err := m.locate(ctx, path)
		a.post(func() {
			switch {
			case ctx.Err() != nil:
			case err != nil:
				w.showError(fmt.Sprintf("Can't open “%s” on %s", path, m.title()), err)
			case pl.file != "":
				a.show(pl, 0)
			default:
				if x := a.windowShowing(pl); x != nil {
					x.native.Focus()
					w.native.Close()
					return
				}
				// The unsaved changes w showed meanwhile go to the project's
				// tabs, and those it doesn't take beside them.
				m.unclaimed = append(m.unclaimed, w.dirtyHere()...)
				a.showIn(w, pl)
				a.showLeftUnclaimed()
			}
		})
	}()
	return w
}
