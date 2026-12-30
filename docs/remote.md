# Remote Projects over SSH

A project can live on another machine. Read this before changing `internal/host`, `internal/local`, `internal/remote`, `internal/rpc`, `cmd/kancode-server`, or how `internal/app` reaches a project's files.

## Model

- **Editor state is local; the project's machine is served.** Buffers, undo, tabs, highlighting, Hot Exit backups, and Local History stay in the app. A `kancode-server` on the machine serves what needs its disk and processes: files, Git, watching, the file list, search, symbols, and terminals. Typing never waits for the network, and losing the connection loses no work.
- **One seam: `host.Host`.** Everything the app does to a project's machine goes through `internal/host` (implemented by `internal/local` in-process and by `internal/remote` over the connection), always off the main thread. `internal/host/hosttest` is the conformance suite both run. New project-facing features go through this interface; desktop-only ones (Trash, Reveal in Finder, system panels, default apps) branch on `machine.local`.
- **A window shows files of one machine.** `internal/app`'s `machine` holds what the app keeps per machine: the host, documents, backups, Local History, and the connection state. Paths of a project are in the machine's form (`host.Paths`; a remote machine is always POSIX), never `filepath`.
- **One round trip per user action.** Calls that are independent are made concurrently by the client, not merged into batch methods. `internal/remote/link_test.go` checks the round-trip counts under simulated latency.
- **No LSP, no port forwarding, no remote extensions.** The scope is what KanCode does locally.

## Connection

- **System `ssh`, one session.** KanCode runs `ssh -T <target> "sh -c '<bootstrap>'"` and speaks over its stdin and stdout, so the user's `~/.ssh/config`, keys, agent, jump hosts, and known hosts apply unchanged. No Go SSH library: it would reimplement all of that differently. Needs OpenSSH 8.4+ (`SSH_ASKPASS_REQUIRE`).
- **ssh's questions** (password, passphrase, OTP, host key) reach the app through `SSH_ASKPASS`, with the KanCode executable itself as the helper (`remote.RunAskpass`, first thing in `main`). An unknown host key arrives as a plain prompt containing `(yes/no`, not as `SSH_ASKPASS_PROMPT=confirm`.
- **The bootstrap** is one POSIX line the login shell passes to `sh`, written without single quotes, backslashes, or `!` so that bash, zsh, fish, and tcsh all carry it. It prints `@kancode ready|need <os> <arch> [musl]|failed` lines past whatever the shell's startup files print.
- **The server outlives the connection.** The ssh session runs `kancode-server attach`, a proxy to the server proper: a process in its own session at a private Unix socket under `~/.kancode/server/<build>/`. A laptop that slept finds its file lists and terminals as it left them. The server exits when it has no client left; old builds' directories are pruned after a week.
- **Lifetimes.** Closing the last window of a machine, or quitting, says goodbye and the server lets go at once. After a connection lost without that, it keeps a client's state 30 minutes, or 24 hours while a command runs in the foreground of one of its terminals.
- **Who a connection is.** The server keeps state per client name, which is this KanCode's id (`State.json`) plus the ssh target: two targets that reach the same account are two machines in the app and must not share state. Under that name, each `remote.Host` is one session with an id of its own. A hello with another session id (a relaunch after a crash, or a machine's window reopened after it closed without a connection) makes the server drop what the previous session left: its numbering of worktrees and terminals starts over, and nothing can reach the old ones.
- **Late calls of a replaced connection.** A new connection ends the client's previous one but does not wait for its calls to return (one stuck on a slow disk would block every reconnect). Calls are therefore written to be harmless when late: watches are numbered, writes are not performed once their connection ended, and terminal calls check that their connection is still the client's current one.
- **Reconnecting.** A lost connection is made again automatically with backoff. An automatic attempt never shows ssh's questions (the user may be typing in an editor): it gives up with "needs you to sign in", and the attempt the user starts from the status bar asks. An attempt in which the user answered or declined a question also stops at its failure instead of retrying, so ssh's own message stays visible.
- **Offline behavior.** Calls fail with `host.ErrOffline` (not made) or `host.ErrUnanswered` (outcome unknown). Only the latter makes a document's save "unsure": it stays dirty until the file is next read, whose hash tells whether the write landed. The server takes a file's reads and writes in turn and never performs a write whose connection ended, so that read is conclusive. Watches restart when the machine is back, and the session then rereads everything it shows.

## Protocol

- **Same build on both ends, no versions.** The client installs the server it was built with, and the handshake refuses any other build (`remote.Build`). Calls are Go method signatures encoded with gob (`internal/rpc`): there is no schema to keep compatible.
- **yamux, one stream per call.** A large file or a search never delays a keystroke, canceling a call is closing its stream, and each call has its own flow control. A method may stream results (`func(T)`) and take ordered input from its caller (`<-chan T`, `Client.Pipe`): separate calls arrive in no order, so anything ordered goes through one call.
- **Errors keep their identity** across the connection for registered sentinels and types (`rpc.RegisterError`), because the app tells them apart with `errors.Is`/`errors.As`.

## Terminals

- **The server keeps the terminal; the window mirrors it.** The server owns the PTY and a view-less MyGo terminal that the program's output always goes to. The window's terminal shows it through `terminal.Mirror` frames (VT sequences that bring a screen showing the previous frames to the current one). Forwarding the program's raw output and replaying it after a reconnect was rejected: the two screens can diverge (resize races, cursor-relative redraws), and replay needs unbounded buffering.
- **Frames** go as numbered, deflated chunks that the client acknowledges once its terminal has parsed them. The server resends unacknowledged chunks after a reconnect and draws no new frame while 128 KB is unacknowledged, so fast output is drawn as often as the link carries instead of queuing. Pacing (`internal/remote/termserver.go`): 16 ms between frames, 3 ms for 100 ms after a key, and at least 4× the last frame's draw time. These numbers come from a measured spike; typing adds well under 1 ms over the link's latency.
- **Input** typed while the connection is away is dropped, not replayed later; input typed before a new terminal first attaches is queued.
- **Closing a terminal** closes the PTY, which hangs up the shell and its foreground command (SIGHUP); after 3 s whatever of the two still runs is killed. Background jobs and `nohup` survive, as after any terminal. The server exits only once the programs of closed terminals have ended. Two details this depends on: the PTY master is duplicated into a non-blocking descriptor (with the `pty` package's blocking file, `Close` does not interrupt the pending `Read` and the PTY stays open until every program in it exits), and the server handles SIGHUP instead of ignoring it (an ignored signal is inherited by the shells it starts, which then never end on hangup).
- **A terminal that ended abnormally** (its server is gone, or its shell could not start) stays open with a dim note in it instead of a dialog: all terminals of a machine end together when its server restarts.
- **Not carried:** zsh shell integration (it is injected only into shells the plugin starts itself). The shell's directory for relative path links comes from OSC 7 when the shell reports it, else from `/proc/<pid>/cwd` on Linux, else the worktree root.
- See [platform-constraints.md](platform-constraints.md) for the MyGo limits behind the PTY-as-`Conn` arrangement and the frame restart guard.

## Distribution and Support

- **What is installed** on a machine is one archive per platform, `kancode-server-<os>-<arch>.tar.gz`: the server and `libghostty-vt` (the terminal plugin loads it next to the executable). `go run ./scripts/build-server <dir>` builds them all.
- **Releases** download the archive from the GitHub release to this computer, verify its SHA-256 against `internal/remote/servers.json` (written by the release workflow before the apps are built), cache it, and upload it over the ssh session. The machine needs no internet access and no `curl`; it needs `sh`, `tar`, `gzip`, `head`, and `uname`. Builds from source take the archives from `$KANCODE_SERVER_DIR`.
- **Supported machines:** Linux with glibc 2.27+ on x86-64 or ARM64, and macOS on Apple silicon. Not supported: musl (the server and `libghostty-vt` link glibc through `purego`), Intel Macs, Windows as the remote machine. The client runs wherever KanCode does.

## Testing

- `internal/remote/link_test.go` simulates latency, lost connections, and lost answers under `testing/synctest`; `terminal_test.go` runs real shells in PTYs through the server.
- `TestSSH` runs the whole chain against a real machine named by `$KANCODE_TEST_SSH` (with `$KANCODE_TEST_SSH_PASSWORD` and `$KANCODE_SERVER_DIR`). It uses a private known-hosts file. `$KANCODE_TEST_SSH_PROGRAM` substitutes a script for `ssh`, which is how this computer is tested as the machine without enabling Remote Login.
