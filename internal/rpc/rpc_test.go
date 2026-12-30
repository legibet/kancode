package rpc

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

type point struct{ X, Y int }

type notFound struct{ Name string }

func (e *notFound) Error() string { return "no " + e.Name }

var errBusy = errors.New("busy")

// service is what the tests call.
type service struct {
	started chan struct{} // closed as Block starts
	ended   chan error    // gets the error of Block's context as it ends
}

func (service) Add(_ context.Context, a, b int) (int, error) { return a + b, nil }

func (service) Echo(_ context.Context, p *point, list []string, m map[string]int) (*point, []string, map[string]int, error) {
	return p, list, m, nil
}

func (service) Count(_ context.Context, n int, emit func(point)) (int, error) {
	for i := range n {
		emit(point{i, i * i})
	}
	return n, nil
}

func (service) Fail(_ context.Context, kind string) error {
	switch kind {
	case "sentinel":
		return fmt.Errorf("open x: %w", fs.ErrNotExist)
	case "typed":
		return fmt.Errorf("lookup: %w", &notFound{Name: "main"})
	case "own":
		return fmt.Errorf("try later: %w", errBusy)
	}
	return errors.New("plain")
}

func (s service) Block(ctx context.Context) error {
	close(s.started)
	<-ctx.Done()
	s.ended <- ctx.Err()
	return ctx.Err()
}

func (service) Size(_ context.Context, data []byte) (int, error) { return len(data), nil }

// Double answers each point it is sent until one is the stop, and
// returns how many it took.
func (service) Double(ctx context.Context, stop point, in <-chan point, emit func(point)) (int, error) {
	for n := 0; ; n++ {
		select {
		case p := <-in:
			if p == stop {
				return n, nil
			}
			emit(point{2 * p.X, 2 * p.Y})
		case <-ctx.Done():
			return n, ctx.Err()
		}
	}
}

// Version returns a result with its error, as a check that found
// something it can't use.
func (service) Version(context.Context) (string, error) { return "1.0", errBusy }

// Flood streams more than a stream's window holds, until told to stop.
func (s service) Flood(ctx context.Context, emit func([]byte)) error {
	close(s.started)
	big := make([]byte, 1<<20)
	for ctx.Err() == nil {
		emit(big)
	}
	s.ended <- ctx.Err()
	return ctx.Err()
}

// connect serves svc to a client over an in-memory connection, which
// ends with the test.
func connect(t *testing.T, svc service) *Client {
	t.Helper()
	a, b := net.Pipe()
	srv := NewServer()
	srv.Register("T", svc)
	ctx, cancel := context.WithCancel(context.Background())
	served := make(chan struct{})
	go func() {
		defer close(served)
		_ = srv.Serve(ctx, b)
	}()
	c, err := NewClient(a)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		c.Close()
		cancel()
		<-served
	})
	return c
}

func TestCallReturnsResults(t *testing.T) {
	c := connect(t, service{})
	var sum int
	if err := c.Call(context.Background(), "T.Add", []any{2, 3}, &sum); err != nil {
		t.Fatal(err)
	}
	if sum != 5 {
		t.Errorf("sum = %d, want 5", sum)
	}
}

func TestNilAndEmptyValuesSurvive(t *testing.T) {
	c := connect(t, service{})
	tests := []struct {
		name string
		p    *point
		list []string
		m    map[string]int
	}{
		{"nil", nil, nil, nil},
		{"empty", &point{}, []string{}, map[string]int{}},
		{"full", &point{1, 2}, []string{"a", ""}, map[string]int{"a": 0}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var p *point
			var list []string
			var m map[string]int
			if err := c.Call(context.Background(), "T.Echo", []any{tt.p, tt.list, tt.m}, &p, &list, &m); err != nil {
				t.Fatal(err)
			}
			if (p == nil) != (tt.p == nil) || p != nil && *p != *tt.p {
				t.Errorf("point = %v, want %v", p, tt.p)
			}
			if (list == nil) != (tt.list == nil) || !slices.Equal(list, tt.list) {
				t.Errorf("list = %#v, want %#v", list, tt.list)
			}
			if (m == nil) != (tt.m == nil) || len(m) != len(tt.m) {
				t.Errorf("map = %#v, want %#v", m, tt.m)
			}
		})
	}
}

func TestStreamDeliversItemsInOrderBeforeResults(t *testing.T) {
	c := connect(t, service{})
	var got []point
	var n int
	err := c.Stream(context.Background(), "T.Count", []any{3}, func(p point) { got = append(got, p) }, &n)
	if err != nil {
		t.Fatal(err)
	}
	if want := []point{{0, 0}, {1, 1}, {2, 4}}; !slices.Equal(got, want) || n != 3 {
		t.Errorf("got %v and %d, want %v and 3", got, n, want)
	}
}

func TestPipeSendsTheMethodWhatTheCallerFeedsInOrder(t *testing.T) {
	c := connect(t, service{})
	feed := make(chan point)
	var got []point
	var n int
	go func() {
		for i := range 100 {
			feed <- point{i, -i}
		}
		feed <- point{-1, -1}
	}()
	err := c.Pipe(context.Background(), "T.Double", []any{point{-1, -1}}, feed, func(p point) { got = append(got, p) }, &n)
	if err != nil {
		t.Fatal(err)
	}
	if n != 100 || len(got) != 100 || got[0] != (point{0, 0}) || got[99] != (point{198, -198}) ||
		!slices.IsSortedFunc(got, func(a, b point) int { return a.X - b.X }) {
		t.Errorf("took %d and answered %v", n, got)
	}
}

func TestPipeEndsWithItsContextWhileNothingIsFed(t *testing.T) {
	c := connect(t, service{})
	ctx, cancel := context.WithCancel(context.Background())
	feed := make(chan point)
	answered := make(chan struct{})
	go func() {
		feed <- point{1, 1}
		<-answered
		cancel()
	}()
	err := c.Pipe(ctx, "T.Double", []any{point{-1, -1}}, feed, func(point) { close(answered) })
	if !errors.Is(err, context.Canceled) {
		t.Errorf("got %v, want the context's error", err)
	}
}

func TestErrorsKeepWhatTheyAre(t *testing.T) {
	RegisterError("test.errBusy", errBusy)
	RegisterErrorType[notFound]("test.notFound")
	c := connect(t, service{})

	err := c.Call(context.Background(), "T.Fail", []any{"sentinel"})
	if !errors.Is(err, fs.ErrNotExist) || err.Error() != "open x: file does not exist" {
		t.Errorf("sentinel: got %v", err)
	}
	err = c.Call(context.Background(), "T.Fail", []any{"own"})
	if !errors.Is(err, errBusy) || errors.Is(err, fs.ErrNotExist) {
		t.Errorf("own sentinel: got %v", err)
	}
	err = c.Call(context.Background(), "T.Fail", []any{"typed"})
	var nf *notFound
	if !errors.As(err, &nf) || nf.Name != "main" {
		t.Errorf("typed: got %v (%v)", err, nf)
	}
	err = c.Call(context.Background(), "T.Fail", []any{"plain"})
	if err == nil || err.Error() != "plain" || errors.Is(err, ErrClosed) {
		t.Errorf("plain: got %v", err)
	}
}

func TestCancelEndsTheMethodAndTheCall(t *testing.T) {
	svc := service{started: make(chan struct{}), ended: make(chan error, 1)}
	c := connect(t, svc)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- c.Call(ctx, "T.Block", nil) }()
	<-svc.started
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Errorf("call returned %v, want context.Canceled", err)
	}
	select {
	case err := <-svc.ended:
		if !errors.Is(err, context.Canceled) {
			t.Errorf("method's context ended with %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the method's context did not end")
	}
}

func TestLostConnectionFailsRunningAndLaterCalls(t *testing.T) {
	svc := service{started: make(chan struct{}), ended: make(chan error, 1)}
	c := connect(t, svc)
	done := make(chan error, 1)
	go func() { done <- c.Call(context.Background(), "T.Block", nil) }()
	<-svc.started
	c.Close()
	// The call under way may have run for all its caller knows; one
	// made after did not.
	if err := <-done; !errors.Is(err, ErrLost) || !errors.Is(err, ErrClosed) {
		t.Errorf("running call returned %v, want ErrLost, an ErrClosed", err)
	}
	if err := c.Call(context.Background(), "T.Add", []any{1, 1}, new(int)); !errors.Is(err, ErrClosed) || errors.Is(err, ErrLost) {
		t.Errorf("later call returned %v, want ErrClosed and not ErrLost", err)
	}
	select {
	case <-c.Done():
	default:
		t.Error("Done is not closed")
	}
	<-svc.ended // the method's context ended with the connection
}

func TestConcurrentCallsAndLargeValues(t *testing.T) {
	c := connect(t, service{})
	big := []byte(strings.Repeat("x", 4<<20)) // well over a stream's window
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Go(func() {
			var n, sum int
			if err := c.Call(context.Background(), "T.Size", []any{big}, &n); err != nil || n != len(big) {
				t.Errorf("Size = %d, %v", n, err)
			}
			if err := c.Call(context.Background(), "T.Add", []any{i, i}, &sum); err != nil || sum != 2*i {
				t.Errorf("Add = %d, %v", sum, err)
			}
		})
	}
	wg.Wait()
}

func TestResultsComeWithTheError(t *testing.T) {
	RegisterError("test.errBusy", errBusy)
	c := connect(t, service{})
	version := "stale"
	err := c.Call(context.Background(), "T.Version", nil, &version)
	if !errors.Is(err, errBusy) || version != "1.0" {
		t.Errorf("got %q, %v", version, err)
	}
}

func TestResultReplacesWhatItsVariableHeld(t *testing.T) {
	c := connect(t, service{})
	p, list, m := &point{X: 99}, []string{"old"}, map[string]int{"old": 1}
	if err := c.Call(context.Background(), "T.Echo", []any{&point{Y: 42}, []string{}, map[string]int{}}, &p, &list, &m); err != nil {
		t.Fatal(err)
	}
	if *p != (point{Y: 42}) || list == nil || len(list) != 0 || m == nil || len(m) != 0 {
		t.Errorf("got %v, %#v, %#v", *p, list, m)
	}
}

// A caller that gives up on a stream it no longer reads ends the method,
// though what it writes finds no room.
func TestCancelEndsAMethodWaitingToStream(t *testing.T) {
	svc := service{started: make(chan struct{}), ended: make(chan error, 1)}
	c := connect(t, svc)
	ctx, cancel := context.WithCancel(context.Background())
	got := 0
	err := c.Stream(ctx, "T.Flood", nil, func([]byte) {
		got++
		cancel()
	})
	if !errors.Is(err, context.Canceled) || got != 1 {
		t.Errorf("call returned %v after %d items, want context.Canceled after 1", err, got)
	}
	select {
	case <-svc.ended:
	case <-time.After(5 * time.Second):
		t.Fatal("the method still waits to stream")
	}
}

func TestCallsThatCanNotRunAreRefused(t *testing.T) {
	c := connect(t, service{})
	big := make([]byte, 2<<20) // more than the stream takes unread
	tests := []struct {
		name, method string
		args         []any
	}{
		{"no such method", "T.Missing", []any{big}},
		{"too few arguments", "T.Add", []any{1}},
		{"too many arguments", "T.Size", []any{big, big}},
		{"an argument of another type", "T.Add", []any{"one", big}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			err := c.Call(ctx, tt.method, tt.args, new(int))
			if err == nil || errors.Is(err, ErrClosed) || ctx.Err() != nil {
				t.Errorf("got %v", err)
			}
		})
	}
	// The connection is as good as before.
	var sum int
	if err := c.Call(context.Background(), "T.Add", []any{2, 3}, &sum); err != nil || sum != 5 {
		t.Errorf("a call after: %d, %v", sum, err)
	}
}

func TestServeEndsWithItsContext(t *testing.T) {
	svc := service{started: make(chan struct{}), ended: make(chan error, 1)}
	a, b := net.Pipe()
	srv := NewServer()
	srv.Register("T", svc)
	ctx, cancel := context.WithCancel(context.Background())
	served := make(chan error, 1)
	go func() { served <- srv.Serve(ctx, b) }()
	c, err := NewClient(a)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	done := make(chan error, 1)
	go func() { done <- c.Call(context.Background(), "T.Block", nil) }()
	<-svc.started
	cancel()
	select {
	case err := <-served:
		if err != nil {
			t.Errorf("Serve returned %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Serve waits for a call its context should have ended")
	}
	if err := <-done; !errors.Is(err, ErrClosed) {
		t.Errorf("the call returned %v, want ErrClosed", err)
	}
}
