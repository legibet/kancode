// Package rpc carries method calls between KanCode and its server on a
// remote host, over one byte stream (ssh's stdin and stdout).
//
// Both ends are always the same build (the client installs the server it
// was released with), so the protocol has no versions and describes
// nothing: a call names a method and sends its arguments as gob, and each
// end knows their types from the method's own signature.
//
// The byte stream is multiplexed with yamux, one stream per call. That
// gives every call its own flow control, and what it sends goes in small
// pieces between which the other calls' go, so a large file or a search
// with many results holds up a keystroke on its way to a terminal no
// longer than one piece takes. Canceling a call is closing its stream.
//
// A method served is
//
//	func (recv) Name(ctx context.Context, args...) (results..., error)
//
// with at most one argument of a type func(T), which stands for a stream:
// the method calls it with each value, and the caller's function gets
// them in order, before the call returns. A call that lasts, as a
// subscription to a watch, is a method that streams until its context
// ends. The results come back with the error, as a method may return
// both.
//
// Calls are separate streams, which arrive in no order: what must stay
// in order goes through one call. A method takes what its caller sends
// while it runs, as what is typed into a terminal, from at most one
// argument of a type <-chan T: the values the caller's channel gives
// (Client.Pipe), in order. Such a method receives from the channel for
// as long as it runs: the caller giving up reaches it behind what the
// caller sent before, so one that stopped taking that would not hear of
// it until the connection closes.
package rpc

import (
	"bufio"
	"context"
	"encoding/gob"
	"errors"
	"fmt"
	"io"
	"reflect"
	"sync"
	"sync/atomic"
	"time"

	"github.com/hashicorp/yamux"
)

// ErrClosed is the failure of a call whose connection is gone. The
// method did not run, unless the error is ErrLost too.
var ErrClosed = errors.New("rpc: connection closed")

// ErrLost is the failure of a call whose connection went while it was
// made or ran: whether the method ran is not known. It is an ErrClosed.
var ErrLost = fmt.Errorf("%w under a call", ErrClosed)

// link is a call's stream, which remembers the connection failing it.
type link struct {
	st  *yamux.Stream
	err atomic.Pointer[error]
}

func (l *link) Read(p []byte) (int, error) {
	n, err := l.st.Read(p)
	if err != nil {
		l.err.CompareAndSwap(nil, &err)
	}
	return n, err
}

func (l *link) Write(p []byte) (int, error) {
	n, err := l.st.Write(p)
	if err != nil {
		l.err.CompareAndSwap(nil, &err)
	}
	return n, err
}

// chunk is the most a call sends at once. yamux sends a write as one
// frame, up to the stream's window, and frames one after another: a
// megabyte written whole would hold every other call up for as long as
// the connection takes to carry it.
const chunk = 32 << 10

// chunked writes to a stream in pieces of at most chunk.
type chunked struct{ w io.Writer }

func (c chunked) Write(p []byte) (int, error) {
	n := 0
	for len(p) > 0 {
		m, err := c.w.Write(p[:min(len(p), chunk)])
		n += m
		if err != nil {
			return n, err
		}
		p = p[m:]
	}
	return n, nil
}

// call starts a call on its stream. The arguments follow, but the
// func(T).
type call struct {
	Method string
	Args   int
}

// keepAlive is how often an idle connection is checked, and how long a
// write may wait on one that takes nothing before it is given up: a
// connection whose other end went away without saying, as a laptop
// asleep, is found dead within twice this.
const keepAlive = 10 * time.Second

func muxConfig() *yamux.Config {
	c := yamux.DefaultConfig()
	c.KeepAliveInterval = keepAlive
	c.ConnectionWriteTimeout = keepAlive
	c.LogOutput = io.Discard
	return c
}

var (
	ctxType   = reflect.TypeFor[context.Context]()
	errorType = reflect.TypeFor[error]()
)

// method is a method served.
type method struct {
	fn     reflect.Value
	args   []reflect.Type // after the context; the stream's and the feed's among them
	stream int            // the index in args of the func(T), -1 for none
	item   reflect.Type   // T
	feed   int            // the index in args of the <-chan T, -1 for none
	fed    reflect.Type   // T
	sent   int            // the arguments the caller sends with the call
	nres   int            // results before the error
}

// Server serves the methods of the values registered with it.
type Server struct {
	methods map[string]method
}

// NewServer returns a server of no method.
func NewServer() *Server { return &Server{methods: map[string]method{}} }

// Register serves the exported methods of rcvr as name.Method. It panics
// on a method that can't be served, a mistake of the program's.
func (s *Server) Register(name string, rcvr any) {
	v := reflect.ValueOf(rcvr)
	t := v.Type()
	for i := range t.NumMethod() {
		m := t.Method(i)
		mt := m.Type // with the receiver first
		full := name + "." + m.Name
		if mt.NumIn() < 2 || mt.In(1) != ctxType || mt.NumOut() == 0 || mt.Out(mt.NumOut()-1) != errorType || mt.IsVariadic() {
			panic("rpc: " + full + " must take a context first, no variadic argument, and return an error last")
		}
		if _, ok := s.methods[full]; ok {
			panic("rpc: " + full + " registered twice")
		}
		md := method{fn: v.Method(i), stream: -1, feed: -1, nres: mt.NumOut() - 1}
		for j := 2; j < mt.NumIn(); j++ {
			in := mt.In(j)
			switch in.Kind() {
			case reflect.Func:
				if md.stream >= 0 || in.NumIn() != 1 || in.NumOut() != 0 {
					panic("rpc: " + full + " may take one func(T) to stream to")
				}
				md.stream, md.item = len(md.args), in.In(0)
			case reflect.Chan:
				if md.feed >= 0 || in.ChanDir() != reflect.RecvDir {
					panic("rpc: " + full + " may take one <-chan T to be sent values by")
				}
				md.feed, md.fed = len(md.args), in.Elem()
			default:
				md.sent++
			}
			md.args = append(md.args, in)
		}
		s.methods[full] = md
	}
}

// Serve serves the calls arriving on conn, each on its own goroutine,
// until conn closes or ctx ends, and returns once every call has
// returned: their contexts end with the connection.
func (s *Server) Serve(ctx context.Context, conn io.ReadWriteCloser) error {
	sess, err := yamux.Server(conn, muxConfig())
	if err != nil {
		return err
	}
	ctx, cancel := context.WithCancel(ctx)
	stop := context.AfterFunc(ctx, func() { sess.Close() })
	var calls sync.WaitGroup
	// However it ends, as on a stream it could not accept: the calls'
	// contexts end and their streams close before it waits for them.
	defer func() {
		cancel()
		stop()
		sess.Close()
		calls.Wait()
	}()
	for {
		st, err := sess.AcceptStream()
		if err != nil {
			if ctx.Err() != nil || errors.Is(err, yamux.ErrSessionShutdown) || errors.Is(err, io.EOF) {
				return nil
			}
			return err
		}
		calls.Go(func() { s.serve(ctx, sess, st) })
	}
}

// reply is what follows a call on its stream: an item streamed, whose
// value comes next, or the end, with the method's error and its results
// next. Refused is the end of a call that never ran, for the error it
// has.
type reply struct {
	Item    bool
	Refused bool
	Err     *wireError
}

func (s *Server) serve(serving context.Context, sess *yamux.Session, st *yamux.Stream) {
	defer st.Close()
	dec := gob.NewDecoder(st)
	w := bufio.NewWriter(chunked{st})
	enc := gob.NewEncoder(w)
	// refuse answers a call that can't run, and reads what the caller
	// still sends of it, which would wait for room otherwise.
	refuse := func(why string) {
		_ = enc.Encode(reply{Refused: true, Err: &wireError{Msg: "rpc: " + why}})
		_ = w.Flush()
		_, _ = io.Copy(io.Discard, st)
	}
	var c call
	if dec.Decode(&c) != nil {
		return
	}
	md, ok := s.methods[c.Method]
	if !ok {
		refuse("no method " + c.Method)
		return
	}
	if c.Args != md.sent {
		refuse(fmt.Sprintf("%s takes %d arguments, not %d", c.Method, md.sent, c.Args))
		return
	}
	ctx, cancel := context.WithCancel(serving)
	defer cancel()
	in := make([]reflect.Value, 1, 1+len(md.args))
	in[0] = reflect.ValueOf(ctx)
	// The method may stream from any goroutine; what it streams once it
	// has returned, a mistake of its own, is dropped rather than written
	// over the results.
	var (
		mu       sync.Mutex
		failed   error
		returned bool
	)
	var fed reflect.Value // the channel the method is sent values by
	for i, t := range md.args {
		if i == md.feed {
			fed = reflect.MakeChan(reflect.ChanOf(reflect.BothDir, md.fed), 0)
			in = append(in, fed.Convert(t))
			continue
		}
		if i == md.stream {
			in = append(in, reflect.MakeFunc(t, func(item []reflect.Value) []reflect.Value {
				mu.Lock()
				defer mu.Unlock()
				if failed == nil && !returned {
					failed = errors.Join(enc.Encode(reply{Item: true}), encodeValue(enc, item[0]), w.Flush())
				}
				if failed != nil {
					cancel() // the caller is gone: nobody takes the rest
				}
				return nil
			}))
			continue
		}
		v := reflect.New(t).Elem()
		if err := decodeValue(dec, v); err != nil {
			refuse(fmt.Sprintf("%s: argument %d: %v", c.Method, i+1, err))
			return
		}
		in = append(in, v)
	}
	// After the arguments the caller sends what the method is fed, if
	// anything: the stream closing, or anything else on it, is the caller
	// giving up. Nobody takes what the method still writes then, which
	// the deadline fails rather than leave waiting for room in the
	// stream.
	go func() {
		for fed.IsValid() {
			v := reflect.New(md.fed).Elem()
			if decodeValue(dec, v) != nil {
				break
			}
			if i, _, _ := reflect.Select([]reflect.SelectCase{
				{Dir: reflect.SelectSend, Chan: fed, Send: v},
				{Dir: reflect.SelectRecv, Chan: reflect.ValueOf(ctx.Done())},
			}); i == 1 {
				return // the method returned, or the server stops
			}
		}
		if !fed.IsValid() {
			var b struct{}
			_ = dec.Decode(&b)
		}
		cancel()
		_ = st.SetWriteDeadline(time.Now())
	}()
	out := md.fn.Call(in)
	mu.Lock()
	returned = true
	mu.Unlock()
	if failed != nil {
		return
	}
	// A method the server ended, as it stops serving, has no answer of
	// its own: its caller is to see the connection close, not the method
	// report a cancellation the caller never asked for.
	if serving.Err() != nil {
		sess.Close()
		return
	}
	var end reply
	if err, _ := reflect.TypeAssert[error](out[md.nres]); err != nil {
		end.Err = encodeError(err)
	}
	if enc.Encode(end) != nil {
		return
	}
	for _, v := range out[:md.nres] {
		if encodeValue(enc, v) != nil {
			return
		}
	}
	_ = w.Flush()
}

// Client calls the methods a Server serves at the other end of a
// connection. Its methods are safe for concurrent use.
type Client struct {
	sess *yamux.Session
}

// NewClient returns a client calling over conn, which it closes with
// Close.
func NewClient(conn io.ReadWriteCloser) (*Client, error) {
	sess, err := yamux.Client(conn, muxConfig())
	if err != nil {
		return nil, err
	}
	return &Client{sess: sess}, nil
}

// Close closes the connection. Calls running fail with ErrClosed.
func (c *Client) Close() error { return c.sess.Close() }

// Done is closed once the connection is gone, closed or lost.
func (c *Client) Done() <-chan struct{} { return c.sess.CloseChan() }

// Call calls method with args and stores its results, but the error, in
// what results point to, whether it failed or not. An error the method
// returned comes back as one that errors.Is and errors.As tell like the
// original (RegisterError); ErrClosed is the connection's failing,
// ErrLost when the method may have run all the same, and ctx's error its
// ending first, which also ends the method's context.
func (c *Client) Call(ctx context.Context, method string, args []any, results ...any) error {
	return c.Stream(ctx, method, args, nil, results...)
}

// Stream calls method as Call does, and calls emit, a func(T) in the
// place of the method's, with each value the method streams, in order, on
// the calling goroutine, until ctx ends.
func (c *Client) Stream(ctx context.Context, method string, args []any, emit any, results ...any) error {
	return c.Pipe(ctx, method, args, nil, emit, results...)
}

// Pipe calls method as Stream does, and sends it the values feed gives,
// a channel of the T of the method's <-chan T, in order, for as long as
// the call runs. A value taken from feed as the call ends may be lost;
// none is taken once Pipe has returned.
func (c *Client) Pipe(ctx context.Context, method string, args []any, feed, emit any, results ...any) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	st, err := c.sess.OpenStream()
	if err != nil {
		// A connection that opens no stream, as one that takes nothing
		// more, is of no use to any call: it closes, and the call was
		// not made.
		c.Close()
		return fmt.Errorf("%w: %w", ErrClosed, err)
	}
	l := &link{st: st}
	// fail is the error of a call that got no answer: the connection's
	// when it failed the call, else a mistake in the call, as an argument
	// gob can't send. A connection that fails one call, as by taking
	// nothing more for too long, is of no use to the others: it closes,
	// for all to see it gone the same.
	fail := func(err error) error {
		lost := l.err.Load()
		switch {
		case ctx.Err() != nil:
			return ctx.Err()
		case lost != nil:
			c.sess.Close()
			return fmt.Errorf("%w: %w", ErrLost, *lost)
		}
		return fmt.Errorf("rpc: %s: %w", method, err)
	}
	// The deadlines fail what the call waits for here; closing the stream
	// ends the method's context at the other end.
	stop := context.AfterFunc(ctx, func() {
		_ = st.SetDeadline(time.Now())
		st.Close()
	})
	defer func() {
		stop()
		st.Close()
	}()

	w := bufio.NewWriter(chunked{l})
	enc := gob.NewEncoder(w)
	if err := enc.Encode(call{Method: method, Args: len(args)}); err != nil {
		return fail(err)
	}
	for _, a := range args {
		if err := encodeValue(enc, reflect.ValueOf(a)); err != nil {
			return fail(err)
		}
	}
	if err := w.Flush(); err != nil {
		return fail(err)
	}
	if feed != nil {
		// What is fed goes after the arguments, by the encoder that sent
		// them, which nothing else uses from here on. A value that can't
		// be sent ends the call: closing the stream ends the method.
		done, stopped := make(chan struct{}), make(chan struct{})
		// Before the call returns, the stream closed for one that waits
		// to write.
		defer func() {
			close(done)
			st.Close()
			<-stopped
		}()
		go func() {
			defer close(stopped)
			cases := []reflect.SelectCase{
				{Dir: reflect.SelectRecv, Chan: reflect.ValueOf(feed)},
				{Dir: reflect.SelectRecv, Chan: reflect.ValueOf(done)},
			}
			for {
				i, v, ok := reflect.Select(cases)
				if i == 1 || !ok {
					return
				}
				if encodeValue(enc, v) != nil || w.Flush() != nil {
					st.Close()
					return
				}
			}
		}()
	}

	dec := gob.NewDecoder(l)
	var fn reflect.Value
	var item reflect.Type
	if emit != nil {
		fn = reflect.ValueOf(emit)
		item = fn.Type().In(0)
	}
	for {
		var r reply
		if err := dec.Decode(&r); err != nil {
			return fail(err)
		}
		switch {
		case r.Refused:
			return r.Err.decode()
		case r.Item:
			v := reflect.New(item).Elem()
			if err := decodeValue(dec, v); err != nil {
				return fail(err)
			}
			// What the method streamed before it heard of ctx ending
			// is here already.
			if err := ctx.Err(); err != nil {
				return err
			}
			fn.Call([]reflect.Value{v})
		default:
			for _, res := range results {
				if err := decodeValue(dec, reflect.ValueOf(res).Elem()); err != nil {
					return fail(err)
				}
			}
			if r.Err != nil {
				return r.Err.decode()
			}
			return nil
		}
	}
}

// nilable reports whether values of type t may be nil where gob can't
// say so: it refuses a nil pointer, and reads a nil slice or map back as
// it was only by leaving the variable alone.
func nilable(t reflect.Type) bool {
	switch t.Kind() {
	case reflect.Pointer, reflect.Slice, reflect.Map:
		return true
	}
	return false
}

// encodeValue writes v, after whether it is there when it may be nil.
func encodeValue(enc *gob.Encoder, v reflect.Value) error {
	if nilable(v.Type()) {
		if err := enc.Encode(!v.IsNil()); err != nil || v.IsNil() {
			return err
		}
	}
	return enc.EncodeValue(v)
}

// decodeValue reads into v what encodeValue wrote. gob leaves alone
// what the value sent has zero, a field as an empty slice: v is zeroed
// first, so that it holds nothing of what it did.
func decodeValue(dec *gob.Decoder, v reflect.Value) error {
	v.SetZero()
	if nilable(v.Type()) {
		var there bool
		if err := dec.Decode(&there); err != nil || !there {
			return err
		}
		// An empty slice or map is one all the same.
		switch v.Kind() {
		case reflect.Slice:
			v.Set(reflect.MakeSlice(v.Type(), 0, 0))
		case reflect.Map:
			v.Set(reflect.MakeMap(v.Type()))
		}
	}
	return dec.DecodeValue(v)
}
