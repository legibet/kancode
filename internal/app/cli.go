package app

import (
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/egoist/mygo"
)

// The kan command opens paths in KanCode from a terminal: a script among
// the app's resources (resources/darwin/kan), which Install "kan" Command links
// into PATH, as VS Code installs `code`.

const cliLink = "/usr/local/bin/kan"

// installCLI links cliLink to the app's script, asking for an
// administrator's password when the folder takes one. Its messages show
// on parent, or on their own without one, as the app menu runs it with
// every window closed.
func installCLI(parent *mygo.Window) {
	message := func(typ mygo.MessageType, msg, detail string) {
		_, _ = mygo.Dialog.Message(mygo.MessageOptions{Parent: parent, Type: typ, Message: msg, Detail: detail})
	}
	dir, err := mygo.App.Path(mygo.PathResources)
	script := filepath.Join(dir, "kan")
	go func() {
		if err == nil {
			_, err = os.Stat(script)
		}
		if err == nil {
			err = os.MkdirAll(filepath.Dir(cliLink), 0o755)
		}
		if err == nil {
			if err = os.Remove(cliLink); errors.Is(err, fs.ErrNotExist) {
				err = nil
			}
		}
		if err == nil {
			err = os.Symlink(script, cliLink)
		}
		if errors.Is(err, fs.ErrPermission) {
			// AppleScript asks for the password, as the Installer does.
			quoted := strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(script)
			err = exec.Command("osascript", "-e",
				`do shell script "mkdir -p /usr/local/bin && ln -sf " & quoted form of "`+quoted+`" & " `+cliLink+`" with administrator privileges`).Run()
		}
		if err != nil {
			message(mygo.MessageError, "Can't install the kan command", err.Error())
			return
		}
		message(mygo.MessageInfo, "The kan command is installed",
			"Open files and folders in KanCode from a terminal with kan <path>, a file at a line with kan <file>:<line>. See kan --help.")
	}()
}

func init() {
	if runtime.GOOS != "darwin" {
		return
	}
	register(&command{id: "workbench.action.installCommandLine", category: "Shell Command", title: "Install 'kan' command in PATH",
		run: func(w *Window) { installCLI(w.native) }})
}
