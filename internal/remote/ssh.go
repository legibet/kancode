package remote

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Target is a machine as ssh is given it: a host, which may be one of
// the user's ssh configuration with all it sets, and a user and port
// when they are not left to it.
type Target struct {
	User, Host string
	Port       int
}

// ParseTarget reads what the user types for a machine: [user@]host[:port],
// as ssh takes it or as a URL of the ssh scheme has it. A URL with a
// password or a path is refused, without repeating it: the target is
// shown, remembered and passed to ssh as it is, and ssh asks for
// passwords itself.
func ParseTarget(s string) (Target, error) {
	s = strings.TrimPrefix(strings.TrimSpace(s), "ssh://")
	var t Target
	if i := strings.LastIndex(s, "@"); i >= 0 {
		t.User, s = s[:i], s[i+1:]
	}
	if strings.ContainsAny(t.User, ":/") || strings.Contains(s, "/") {
		return Target{}, errors.New("a host is [user@]host[:port], without a password or a path")
	}
	port := ""
	switch {
	case strings.HasPrefix(s, "["): // an IPv6 address, with a port or not
		if host, p, err := net.SplitHostPort(s); err == nil {
			s, port = host, p
		} else {
			s = strings.TrimSuffix(strings.TrimPrefix(s, "["), "]")
		}
	case strings.Count(s, ":") == 1:
		s, port, _ = strings.Cut(s, ":")
	}
	t.Host = s
	if port != "" {
		n, err := strconv.Atoi(port)
		if err != nil || n <= 0 || n > 65535 {
			return Target{}, fmt.Errorf("%q is no port", port)
		}
		t.Port = n
	}
	// A host or user ssh would take for an option, or a shell for more
	// than a word, is a mistake at best.
	if t.Host == "" || strings.HasPrefix(t.Host, "-") || strings.HasPrefix(t.User, "-") || strings.ContainsAny(t.User+t.Host, " \t\r\n'\"`$;&|<>\\") {
		return Target{}, fmt.Errorf("%q is no host", s)
	}
	return t, nil
}

// String returns the target as ParseTarget reads it, the same for the
// same target: it names the machine in what KanCode remembers.
func (t Target) String() string {
	s := t.Host
	if t.Port != 0 {
		if strings.Contains(s, ":") {
			s = "[" + s + "]"
		}
		s += ":" + strconv.Itoa(t.Port)
	}
	if t.User != "" {
		s = t.User + "@" + s
	}
	return s
}

// Platform is what a server runs on, as Go names it.
type Platform struct{ OS, Arch string }

func (p Platform) String() string { return p.OS + "-" + p.Arch }

// A Dialer connects to machines through the system's ssh, which brings
// the user's configuration, keys and agent, installing KanCode's server
// on a machine that has none of this build.
type Dialer struct {
	Servers Servers
	// Askpass, if set, is the environment that has ssh ask the user
	// through KanCode (ServeAskpass) rather than a terminal it lacks.
	Askpass []string
	// Progress, if set, is told what a connection is doing while it is
	// made, and how far an upload is, from 0 to 1.
	Progress func(step string, done float64)
}

// The script ssh runs on the machine: it starts the server's attach when
// the server is installed, and installs it first when not, from what
// follows on its input: a line with the size of its archive, then the
// archive, whose files go into place with the server last, which is
// what says it is installed. Each step says a line starting with
// @kancode, past whatever the user's shell startup files print.
//
// The user's login shell runs it, whichever it is: one line within single
// quotes, which no shell reads into, and so without single quotes,
// backslashes or exclamation marks (csh's history).
const bootstrap = `d="$HOME/.kancode/server/%s"; s="$d/kancode-server"; ` +
	`if [ -x "$s" ]; then echo; echo "@kancode ready"; exec "$s" attach; fi; ` +
	`libc=; ls /lib/ld-musl-* >/dev/null 2>&1 && libc=musl; ` +
	`echo; echo "@kancode need $(uname -s) $(uname -m) $libc"; ` +
	`read -r n || exit 1; umask 077; t="$d/.upload.$$"; mkdir -p "$t" || exit 1; ` +
	`if head -c "$n" | tar -xzf - -C "$t" && mv -f "$t"/lib* "$d"/ && mv -f "$t/kancode-server" "$s"; then ` +
	`rmdir "$t"; echo "@kancode ready"; exec "$s" attach; fi; ` +
	`rm -rf "$t"; echo "@kancode failed"; exit 1`

// Dial connects to the server on the machine t names and returns the
// connection, for Host.Attach. It takes as long as the user does to
// answer what ssh asks; ctx gives it up.
func (d *Dialer) Dial(ctx context.Context, t Target) (io.ReadWriteCloser, error) {
	install, err := d.Servers.Install()
	if err != nil {
		return nil, err
	}
	args := []string{"-T", "-o", "ConnectTimeout=20", "-o", "ServerAliveInterval=15", "-o", "ServerAliveCountMax=3"}
	if t.Port != 0 {
		args = append(args, "-p", strconv.Itoa(t.Port))
	}
	dest := t.Host
	if t.User != "" {
		dest = t.User + "@" + dest
	}
	args = append(args, "--", dest, "sh -c '"+fmt.Sprintf(bootstrap, install)+"'")
	cmd := exec.Command("ssh", args...)
	hideWindow(cmd)
	// What ssh started may outlive it holding what it says into, as the
	// program it asks a question through, or a connection it shares.
	cmd.WaitDelay = time.Second
	if d.Askpass != nil {
		cmd.Env = append(os.Environ(), d.Askpass...)
	}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	said := &tail{}
	cmd.Stderr = said
	if err := cmd.Start(); err != nil {
		if errors.Is(err, exec.ErrNotFound) {
			return nil, fmt.Errorf("ssh is not installed: %w", err)
		}
		return nil, err
	}
	c := &sshConn{cmd: cmd, in: stdin, out: bufio.NewReaderSize(stdout, 64<<10), exited: make(chan struct{})}
	go func() {
		_ = cmd.Wait()
		close(c.exited)
	}()
	stop := context.AfterFunc(ctx, func() { c.Close() })
	err = d.start(ctx, c)
	if !stop() {
		err = ctx.Err()
	}
	if err != nil {
		c.Close()
		<-c.exited
		// Of an ssh that left, what it said last says why: it could not
		// reach the host, or the host would not have the user.
		if errors.Is(err, errEnded) {
			if why := said.last(); why != "" {
				return nil, SSHError(why)
			}
		}
		return nil, err
	}
	return c, nil
}

// errEnded is the failure of a connection whose ssh left before the
// server answered.
var errEnded = errors.New("the connection to the host ended")

// SSHError is why ssh left, in the words it said last.
type SSHError string

func (e SSHError) Error() string { return string(e) }

// start follows the script up to the server's attach, installing the
// server when the script asks for it.
func (d *Dialer) start(ctx context.Context, c *sshConn) error {
	d.progress("Connecting…", 0)
	step, err := c.step()
	if err != nil {
		return err
	}
	if need, ok := strings.CutPrefix(step, "need "); ok {
		p, err := platformOf(strings.Fields(need))
		if err != nil {
			return err
		}
		prog, size, err := d.Servers.Open(ctx, p, func(done float64) { d.progress("Downloading KanCode for the host…", done) })
		if err != nil {
			return err
		}
		const installing = "Installing KanCode on the host…"
		d.progress(installing, 0)
		defer prog.Close()
		if _, err := fmt.Fprintf(c.in, "%d\n", size); err != nil {
			return errEnded
		}
		sent := &counter{total: size, tell: func(done float64) { d.progress(installing, done) }}
		if n, err := io.Copy(c.in, io.TeeReader(io.LimitReader(prog, size), sent)); err != nil || n != size {
			return errEnded
		}
		if step, err = c.step(); err != nil {
			return err
		}
	}
	if step != "ready" {
		return errors.New("KanCode could not be installed on the host")
	}
	d.progress("Starting…", 0)
	return nil
}

func (d *Dialer) progress(step string, done float64) {
	if d.Progress != nil {
		d.Progress(step, done)
	}
}

// platformOf reads what the script's uname said of the machine.
func platformOf(uname []string) (Platform, error) {
	if len(uname) < 2 {
		return Platform{}, errors.New("the host did not say what it is")
	}
	var p Platform
	switch uname[0] {
	case "Linux":
		p.OS = "linux"
	case "Darwin":
		p.OS = "darwin"
	}
	switch uname[1] {
	case "x86_64", "amd64":
		p.Arch = "amd64"
	case "aarch64", "arm64":
		p.Arch = "arm64"
	}
	musl := len(uname) > 2 && uname[2] == "musl"
	if p.OS == "" || p.Arch == "" || musl || p == (Platform{"darwin", "amd64"}) {
		what := uname[0] + " " + uname[1]
		if musl {
			what += " with musl"
		}
		return Platform{}, fmt.Errorf("KanCode doesn't run on the host (%s): it takes Linux with glibc on x86-64 or ARM64, or macOS on Apple silicon", what)
	}
	return p, nil
}

// sshConn is the connection an ssh process carries.
type sshConn struct {
	cmd    *exec.Cmd
	in     io.WriteCloser
	out    *bufio.Reader
	exited chan struct{}
	close  sync.Once
}

// step reads the script's next line, past what else the machine prints.
func (c *sshConn) step() (string, error) {
	for read := 0; read < 1<<20; {
		line, err := c.out.ReadString('\n')
		if err != nil {
			return "", errEnded
		}
		read += len(line)
		if step, ok := strings.CutPrefix(strings.TrimRight(line, "\r\n"), "@kancode "); ok {
			return strings.TrimSpace(step), nil
		}
	}
	return "", errors.New("the host answered with something else than KanCode's server")
}

func (c *sshConn) Read(p []byte) (int, error)  { return c.out.Read(p) }
func (c *sshConn) Write(p []byte) (int, error) { return c.in.Write(p) }

// Close ends the connection, and returns once ssh has left or was
// killed: it leaves as its input closes, having sent what it was given,
// and is killed if it has not shortly after, as when the network takes
// nothing more. An app that quits once its connections are closed thus
// leaves no ssh behind. Called again, it returns with the first call.
func (c *sshConn) Close() error {
	c.close.Do(func() {
		c.in.Close()
		select {
		case <-c.exited:
		case <-time.After(500 * time.Millisecond):
			_ = c.cmd.Process.Kill()
		}
	})
	return nil
}

// tail keeps the end of what is written to it, as lines.
type tail struct {
	mu  sync.Mutex
	buf []byte
}

func (t *tail) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.buf = append(t.buf, p...)
	if over := len(t.buf) - 2048; over > 0 {
		t.buf = t.buf[over:]
	}
	return len(p), nil
}

// last returns the last line written that says something.
func (t *tail) last() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	lines := strings.Split(strings.TrimSpace(string(t.buf)), "\n")
	return strings.TrimSpace(lines[len(lines)-1])
}

// counter tells how much of total was written to it.
type counter struct {
	n, total int64
	told     time.Time
	tell     func(done float64)
}

func (c *counter) Write(p []byte) (int, error) {
	c.n += int64(len(p))
	if now := time.Now(); now.Sub(c.told) > 100*time.Millisecond || c.n == c.total {
		c.told = now
		c.tell(float64(c.n) / float64(max(c.total, 1)))
	}
	return len(p), nil
}
