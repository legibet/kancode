package remote

import (
	"context"
	"errors"
	"net"
	"runtime"
	"testing"

	"github.com/legibet/kancode/internal/host"
	"github.com/legibet/kancode/internal/host/hosttest"
	"github.com/legibet/kancode/internal/local"
)

// connect returns a host connected to a server of this machine, over an
// in-memory connection that ends with the test.
func connect(t *testing.T, srv *Server, client string) *Host {
	t.Helper()
	a, b := net.Pipe()
	ctx, cancel := context.WithCancel(context.Background())
	served := make(chan struct{})
	go func() {
		defer close(served)
		_ = srv.Serve(ctx, b)
	}()
	h := NewHost(client)
	if _, err := h.Attach(t.Context(), a); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		h.Detach()
		cancel()
		<-served
	})
	return h
}

// A machine behaves the same reached through its server as it does
// directly.
func TestHost(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the server runs on Linux and macOS: a remote machine's paths are POSIX")
	}
	srv := NewServer(local.New())
	t.Cleanup(srv.Close)
	hosttest.Run(t, func(t *testing.T) host.Host { return connect(t, srv, t.Name()) })
}

func TestCallsFailOfflineWithoutAConnection(t *testing.T) {
	srv := NewServer(local.New())
	t.Cleanup(srv.Close)
	h := NewHost("test")
	if _, err := h.Info(t.Context()); !errors.Is(err, host.ErrOffline) {
		t.Errorf("before connecting: %v, want host.ErrOffline", err)
	}
	h = connect(t, srv, "test")
	if _, err := h.Info(t.Context()); err != nil {
		t.Fatal(err)
	}
	h.Detach()
	if _, err := h.Info(t.Context()); !errors.Is(err, host.ErrOffline) {
		t.Errorf("after the connection closed: %v, want host.ErrOffline", err)
	}
}

func TestServerOfAnotherBuildRefusesTheClient(t *testing.T) {
	srv := NewServer(local.New())
	t.Cleanup(srv.Close)
	a, b := net.Pipe()
	served := make(chan error, 1)
	go func() { served <- srv.Serve(t.Context(), b) }()
	// What a client of another build says first, and reads back.
	answered := make(chan error, 1)
	go func() {
		if err := sendLine(a, hello{Client: "test", Build: Build + "-other"}); err != nil {
			answered <- err
			return
		}
		var w welcome
		err := readLine(a, &w)
		if err == nil && w.Error == "" {
			err = errors.New("welcomed")
		} else if err == nil {
			err = ErrBuild
		}
		answered <- err
	}()
	if err := <-answered; !errors.Is(err, ErrBuild) {
		t.Errorf("the client was answered %v, want a refusal", err)
	}
	if err := <-served; !errors.Is(err, ErrBuild) {
		t.Errorf("Serve: %v, want ErrBuild", err)
	}
}
