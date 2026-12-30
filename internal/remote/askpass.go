package remote

import (
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
)

// ssh asks for what it needs of the user (a password, a key's
// passphrase, whether to trust a host it has not seen) through the
// program SSH_ASKPASS names when it has no terminal. KanCode names
// itself: started with askpassEnv set, it is that program, which passes
// the question to the KanCode that started ssh, over a socket, and says
// the answer to ssh.

const askpassEnv = "KANCODE_ASKPASS"

// Question is what ssh asks the user.
type Question struct {
	// Prompt is ssh's text, as "user@host's password:".
	Prompt string
	// Confirm says the question takes a yes or a no, as whether to
	// trust a host's key, and Notice that it takes no answer; else the
	// answer is a secret to type.
	Confirm, Notice bool
}

// Askpass answers ssh's questions with a function of the app.
type Askpass struct {
	// Env is the environment that has an ssh ask it (Dialer.Askpass).
	Env []string
	dir string
	ln  net.Listener
}

type answer struct {
	Text string
	OK   bool
}

// ServeAskpass starts answering questions with ask, which is called on a
// goroutine of the question and returns the answer, or false when the
// user gives up or says no. Close ends it.
func ServeAskpass(ask func(Question) (string, bool)) (*Askpass, error) {
	exe, err := os.Executable()
	if err != nil {
		return nil, err
	}
	// The socket is the user's alone, as its directory.
	dir, err := os.MkdirTemp("", "kancode-askpass-")
	if err != nil {
		return nil, err
	}
	addr := filepath.Join(dir, "s")
	ln, err := net.Listen("unix", addr)
	if err != nil {
		os.RemoveAll(dir)
		return nil, err
	}
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				var q Question
				if json.NewDecoder(conn).Decode(&q) != nil {
					return
				}
				text, ok := ask(q)
				_ = json.NewEncoder(conn).Encode(answer{Text: text, OK: ok})
			}()
		}
	}()
	return &Askpass{
		Env: []string{"SSH_ASKPASS=" + exe, "SSH_ASKPASS_REQUIRE=force", askpassEnv + "=" + addr},
		dir: dir, ln: ln,
	}, nil
}

// Close stops answering.
func (a *Askpass) Close() {
	a.ln.Close()
	os.RemoveAll(a.dir)
}

// RunAskpass does what ssh started this process for, if it did, and
// reports whether: the caller then exits with the status returned, and
// does nothing else.
func RunAskpass() (status int, ran bool) {
	addr := os.Getenv(askpassEnv)
	if addr == "" {
		return 0, false
	}
	q := Question{}
	if len(os.Args) > 1 {
		q.Prompt = os.Args[1]
	}
	// ssh asks whether to trust a host's key as it asks for a password,
	// and reads the word typed.
	hostKey := strings.Contains(q.Prompt, "(yes/no")
	switch os.Getenv("SSH_ASKPASS_PROMPT") {
	case "confirm":
		q.Confirm = true
	case "none":
		q.Notice = true
	default:
		q.Confirm = hostKey
	}
	conn, err := net.Dial("unix", addr)
	if err != nil {
		return 1, true
	}
	defer conn.Close()
	var a answer
	if json.NewEncoder(conn).Encode(q) != nil || json.NewDecoder(conn).Decode(&a) != nil || !a.OK {
		return 1, true
	}
	if hostKey {
		a.Text = "yes"
	}
	fmt.Println(a.Text)
	return 0, true
}
