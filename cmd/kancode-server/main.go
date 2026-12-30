//go:build unix

// Command kancode-server is KanCode on the machine of a project reached
// over SSH (docs/remote.md). KanCode installs it there and runs
//
//	kancode-server attach
//
// through ssh, once per connection: it carries the connection between
// ssh's standard input and output and the server proper,
//
//	kancode-server serve
//
// which attach starts when none runs. The server is one process per user
// and build, at a socket beside its program, and outlives the connections:
// it stays while a client may come back to what it left running.
//
// It runs on Linux and macOS only (docs/remote.md).
package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/legibet/kancode/internal/local"
	"github.com/legibet/kancode/internal/remote"
)

func main() {
	log.SetFlags(log.LstdFlags | log.Lmicroseconds)
	if len(os.Args) != 2 {
		fmt.Fprintln(os.Stderr, "usage: kancode-server attach|serve|version")
		os.Exit(2)
	}
	exe, err := os.Executable()
	if err != nil {
		log.Fatal(err)
	}
	dir := filepath.Dir(exe)
	switch os.Args[1] {
	case "attach":
		err = attach(exe, dir)
	case "serve":
		err = serve(dir)
	case "version":
		fmt.Println(remote.Build)
	default:
		err = fmt.Errorf("unknown command %q", os.Args[1])
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "kancode-server:", err)
		os.Exit(1)
	}
}

func socketPath(dir string) string { return filepath.Join(dir, "server.sock") }

// attach carries standard input and output to the server and back,
// starting the server first if none answers, until either end closes.
func attach(exe, dir string) error {
	conn, err := net.Dial("unix", socketPath(dir))
	if err != nil {
		if err := start(exe, dir); err != nil {
			return err
		}
		// The server listens within moments of starting.
		for deadline := time.Now().Add(10 * time.Second); ; {
			if conn, err = net.Dial("unix", socketPath(dir)); err == nil {
				break
			}
			if time.Now().After(deadline) {
				return fmt.Errorf("the server did not start: %w (see %s)", err, filepath.Join(dir, "server.log"))
			}
			time.Sleep(20 * time.Millisecond)
		}
	}
	defer conn.Close()
	done := make(chan struct{}, 2)
	go func() {
		_, _ = io.Copy(conn, os.Stdin)
		done <- struct{}{}
	}()
	go func() {
		_, _ = io.Copy(os.Stdout, conn)
		done <- struct{}{}
	}()
	<-done
	return nil
}

// start starts the server in a session of its own, which the end of the
// SSH session that started it leaves running.
func start(exe, dir string) error {
	// Appended to: a server started beside one that runs, and leaving at
	// once, is not to empty the log of the one that stays.
	logFile, err := os.OpenFile(filepath.Join(dir, "server.log"), os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	defer logFile.Close()
	cmd := exec.Command(exe, "serve")
	cmd.Stdout, cmd.Stderr = logFile, logFile
	cmd.Dir = "/"
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		return err
	}
	return cmd.Process.Release()
}

// serve is the server: it serves the connections to its socket until no
// client is left that may come back.
func serve(dir string) error {
	// One server at a time, the one holding the lock, held until the
	// process ends. A second one, started by a connection that raced
	// with another, leaves once the first answers; one started as the
	// last is leaving waits for it to.
	lock, err := os.OpenFile(filepath.Join(dir, "server.lock"), os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return err
	}
	defer lock.Close()
	for deadline := time.Now().Add(10 * time.Second); ; {
		if syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) == nil {
			break
		}
		if conn, err := net.Dial("unix", socketPath(dir)); err == nil {
			conn.Close()
			return nil
		}
		if time.Now().After(deadline) {
			return errors.New("another server holds the lock and does not answer")
		}
		time.Sleep(20 * time.Millisecond)
	}
	// The end of the SSH session that started the server is not its own.
	// The hangup is taken and dropped, not ignored: what a process
	// ignores, so do the programs it starts, and the shells of the
	// server's terminals are to end at theirs.
	signal.Notify(make(chan os.Signal, 1), syscall.SIGHUP)
	go prune(dir)
	// A socket left by a server that crashed answers no one.
	if err := os.Remove(socketPath(dir)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	old := syscall.Umask(0o077) // the socket is the user's alone
	ln, err := net.Listen("unix", socketPath(dir))
	syscall.Umask(old)
	if err != nil {
		return err
	}
	defer os.Remove(socketPath(dir))

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	srv := remote.NewServer(local.New())
	defer srv.Close()
	// Left with no client, or never given one: nothing to run for.
	idle := time.AfterFunc(time.Minute, stop)
	srv.Empty = stop
	go func() {
		<-ctx.Done()
		ln.Close()
	}()
	log.Printf("serving %s (build %s)", socketPath(dir), remote.Build)
	for {
		conn, err := ln.Accept()
		if err != nil {
			if ctx.Err() != nil {
				log.Print("no client left: leaving")
				return nil
			}
			return err
		}
		idle.Stop()
		go func() {
			if err := srv.Serve(ctx, conn); err != nil {
				log.Printf("connection: %v", err)
			}
		}()
	}
}

// prune removes the servers of other builds beside the one in dir that
// have not started for a week: those of a KanCode since updated. One
// that runs holds its lock, and one being installed has none yet.
func prune(dir string) {
	parent := filepath.Dir(dir)
	entries, err := os.ReadDir(parent)
	if err != nil {
		return
	}
	for _, e := range entries {
		other := filepath.Join(parent, e.Name())
		started, err := os.Stat(filepath.Join(other, "server.log"))
		if other == dir || err != nil || time.Since(started.ModTime()) < 7*24*time.Hour {
			continue
		}
		lock, err := os.OpenFile(filepath.Join(other, "server.lock"), os.O_RDWR, 0)
		if err != nil {
			continue
		}
		if syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) == nil {
			if err := os.RemoveAll(other); err != nil {
				log.Printf("removing %s: %v", other, err)
			}
		}
		lock.Close()
	}
}
