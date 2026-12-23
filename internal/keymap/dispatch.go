package keymap

import (
	"encoding/json"
	"fmt"

	"github.com/egoist/mygo/ui"
)

// Outcome is what a key press came to in a Dispatcher.
type Outcome uint8

const (
	// NoMatch: the key is not the dispatcher's; let it go on.
	NoMatch Outcome = iota
	// Match: run Result.Command, and take the key.
	Match
	// Pending: the key starts a chord; take it, show Result.Message, and
	// send the dispatcher the next key wherever it goes.
	Pending
	// Canceled: the key ended a chord that binds no command; take it, and
	// show Result.Message unless it is empty (Escape).
	Canceled
)

// Result is what a key press came to.
type Result struct {
	Outcome Outcome
	Command string
	Args    json.RawMessage
	// Message is the status a chord shows, as VS Code's: that its first
	// key was pressed, or that the keys bind no command.
	Message string
}

// Dispatcher resolves the keys of a window against a keymap, chords
// included: the keys its focused element leaves, as its root's OnKey sees
// them, and, while a chord is pending, every key, which code editors
// pass on from their OnInput (they would take the second key of a chord
// themselves).
//
// A single key bound to an editor command is no match: the focused editor
// has already run it, or declined it, as an editor that is read only
// declines edits, and nothing else runs editor commands. The editor
// commands of chords, and of the keypad's keys, match: run them with
// State.Run on the focused editor (EditorCommand). A chord pending stays so until its second key, Cancel,
// or a new keymap; VS Code also gives up after five seconds or when the
// window loses the keyboard, which is the app's to time.
type Dispatcher struct {
	keymap  *Keymap
	first   Stroke
	pending bool
}

// NewDispatcher returns a dispatcher of the keymap.
func NewDispatcher(km *Keymap) *Dispatcher { return &Dispatcher{keymap: km} }

// SetKeymap replaces the keymap, as when keybindings.json changes, and
// cancels a chord pending.
func (d *Dispatcher) SetKeymap(km *Keymap) {
	d.keymap = km
	d.pending = false
}

// Waiting reports whether a chord waits for its second key.
func (d *Dispatcher) Waiting() bool { return d.pending }

// Cancel gives up a chord pending.
func (d *Dispatcher) Cancel() { d.pending = false }

// Binds reports whether a binding starts with s in ctx, a single key or a
// chord's first, leaving a chord pending or not as it is: for a view that
// gives s a default of its own only where the keymap doesn't bind it.
func (d *Dispatcher) Binds(s Stroke, ctx Context) bool {
	return d.keymap.winner(func(sc Shortcut) bool { return sc.First == s }, ctx) != nil
}

// Key resolves a key pressed in ctx, the context as it is now.
func (d *Dispatcher) Key(s Stroke, ctx Context) Result {
	if s.Key == ui.KeyUnknown && s.Code == 0 {
		// A key of no name, as a modifier pressed on its own before the
		// second key of a chord, leaves the chord waiting.
		if d.pending {
			return Result{Outcome: Pending, Message: waitingMessage(d.first)}
		}
		return Result{}
	}
	if !d.pending {
		w := d.keymap.winner(func(sc Shortcut) bool { return sc.First == s }, ctx)
		if w == nil {
			return Result{}
		}
		if w.Shortcut.Chord() {
			d.first, d.pending = s, true
			return Result{Outcome: Pending, Message: waitingMessage(s)}
		}
		// Editors cannot bind the keypad's keys (EditorBindings), so those
		// run here.
		if _, ok := EditorCommand(w.Command); ok && s.Code == 0 {
			return Result{}
		}
		return Result{Outcome: Match, Command: w.Command, Args: w.Args}
	}
	d.pending = false
	w := d.keymap.winner(func(sc Shortcut) bool { return sc.Chord() && sc.First == d.first && sc.Second == s }, ctx)
	switch {
	case w != nil:
		return Result{Outcome: Match, Command: w.Command, Args: w.Args}
	case s == Stroke{Key: ui.KeyEscape}:
		return Result{Outcome: Canceled}
	}
	return Result{Outcome: Canceled, Message: fmt.Sprintf("The key combination (%s, %s) is not a command.", d.first.Label(), s.Label())}
}

func waitingMessage(first Stroke) string {
	return fmt.Sprintf("(%s) was pressed. Waiting for second key of chord...", first.Label())
}
