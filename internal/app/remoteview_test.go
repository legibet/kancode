package app

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
	"github.com/legibet/kancode/internal/host"
	"github.com/legibet/kancode/internal/remote"
)

// labels returns the rows' labels, the one chosen after a ">".
func labels(items []quickItem, chosen int) []string {
	var out []string
	for i, it := range items {
		if i == chosen {
			it.label = ">" + it.label
		}
		out = append(out, it.label)
	}
	return out
}

// Typing a word finds the hosts known, and Return connects to the best;
// what names a machine by more than a word is taken as typed, so that
// me@box doesn't connect to me@box2. A host listed isn't offered twice.
func TestHostItems(t *testing.T) {
	hosts := []string{"me@box2:2222", "build", "box"}
	for _, tc := range []struct {
		query string
		want  []string
	}{
		{"", []string{">me@box2:2222", "build", "box"}},
		{"bui", []string{"Connect to bui", ">build"}},
		{"box", []string{">box", "me@box2:2222"}},
		{"me@box", []string{">Connect to me@box", "me@box2:2222"}},
		{"ssh://me@box2:2222", nil},
		{"other", []string{">Connect to other"}},
		{"-oProxyCommand=x", nil},
	} {
		if got := labels(hostItems(tc.query, hosts)); !slices.Equal(got, tc.want) {
			t.Errorf("%q lists %q, want %q", tc.query, got, tc.want)
		}
	}
}

func TestSplitTyped(t *testing.T) {
	for _, tc := range []struct {
		text, home string
		want       typedPath
	}{
		{"/home/me/", "/home/me", typedPath{"/home/me/", "/home/me", ""}},
		{"/home/me/sr", "/home/me", typedPath{"/home/me/", "/home/me", "sr"}},
		{"/home", "/home/me", typedPath{"/", "/", "home"}},
		{"/home//me/../you/", "/home/me", typedPath{"/home//me/../you/", "/home/you", ""}},
		{"~", "/home/me", typedPath{"~/", "/home/me", ""}},
		{"~/src/ka", "/home/me", typedPath{"~/src/", "/home/me/src", "ka"}},
		{"", "/home/me", typedPath{"~/", "/home/me", ""}},
		{"src/ka", "/home/me", typedPath{"src/", "/home/me/src", "ka"}},
		{"src", "/home/me", typedPath{"", "/home/me", "src"}},
		{"~/src/", "", typedPath{"~/src/", "/src", ""}},
	} {
		if got := splitTyped(tc.text, tc.home); got != tc.want {
			t.Errorf("splitTyped(%q, %q) = %+v, want %+v", tc.text, tc.home, got, tc.want)
		}
	}
}

// The rows of a path are what its directory holds by the name begun:
// folders first, hidden ones only when asked for by their dot. Return
// opens the directory, or goes down into the folder begun; saving, it
// takes the name typed, which goes along to a folder chosen.
func TestPathRows(t *testing.T) {
	m := &machine{paths: host.POSIX, home: ui.NewSignal("/home/me")}
	entries := []host.DirEntry{{Name: "zoo", Dir: true}, {Name: "src2", Dir: true}, {Name: ".ssh", Dir: true}, {Name: "Src.txt"}, {Name: "src", Dir: true}, {Name: "SRC", Dir: true}, {Name: "a.go"}}
	for _, tc := range []struct {
		name, text string
		save       bool
		want       []string
	}{
		{"a folder", "~/", false, []string{">Open ~", "SRC", "src", "src2", "zoo", "a.go", "Src.txt"}},
		{"a name begun", "~/sr", false, []string{"Open ~", ">SRC", "src", "src2", "Src.txt"}},
		{"a name in full", "~/src", false, []string{"Open ~", "SRC", ">src", "src2", "Src.txt"}},
		{"hidden", "~/.", false, []string{"Open ~", ">.ssh"}},
		{"nothing by the name", "~/x", false, []string{"Open ~", ">Nothing here starts with “x”"}},
		{"saving without a name", "~/", true, []string{">Type a name for the file", "SRC", "src", "src2", "zoo", "a.go", "Src.txt"}},
		{"saving a new file", "~/new.go", true, []string{">Save as ~/new.go", "SRC", "src", "src2", "zoo"}},
		{"saving over a file", "~/a.go", true, []string{">Save as ~/a.go", "a.go"}},
		{"saving by a folder's name", "~/zoo", true, []string{">zoo"}},
	} {
		p := &pathPick{save: tc.save}
		if got := labels(p.rows(m, splitTyped(tc.text, "/home/me"), entries)); !slices.Equal(got, tc.want) {
			t.Errorf("%s: %q lists %q, want %q", tc.name, tc.text, got, tc.want)
		}
	}

	var got []string
	p := &pathPick{save: true, accept: func(path string) { got = append(got, path) }}
	saveRow := func(text string) quickItem {
		items, _ := p.rows(m, splitTyped(text, "/home/me"), entries)
		items[0].accept()
		return items[0]
	}
	if detail := saveRow("~/new.go").detail; detail != "" {
		t.Errorf("new file detail = %q, want empty", detail)
	}
	if detail, want := saveRow("~/a.go").detail, "Replaces the file there"; detail != want {
		t.Errorf("existing file detail = %q, want %q", detail, want)
	}
	if want := []string{"/home/me/new.go", "/home/me/a.go"}; !slices.Equal(got, want) {
		t.Errorf("saved to %q, want %q", got, want)
	}
	items, _ := p.rows(m, splitTyped("~/new.go", "/home/me"), entries)
	if got, want := items[2].complete, "~/src/new.go"; got != want {
		t.Errorf("the folder src completes to %q, want %q", got, want)
	}
}

// quickTester shows a window's quick input, for a test to type in.
func quickTester(t *testing.T) (*Window, *ui.Tester) {
	sess := testSession(t)
	w := sess.win
	w.session = ui.NewSignal(sess)
	w.quick = newQuickInput(w)
	tt := ui.NewTester(func() { w.quick.view() }, 800, 600)
	t.Cleanup(tt.Close)
	return w, tt
}

// Tab puts what the chosen row completes in the input, as Return does for
// a row with nothing else to accept: the input stays, to type on after it.
func TestQuickComplete(t *testing.T) {
	w, tt := quickTester(t)
	q := w.quick
	q.pick(&quickMode{text: "/a/", items: func(query string, done func([]quickItem)) {
		done([]quickItem{{key: "x", label: "x", complete: "/a/folder/"}})
	}})
	tt.Advance(20 * time.Millisecond)
	tt.Type("f")
	tt.Key(0, ui.KeyTab)
	tt.Type("b")
	if got, want := q.text.Peek(), "/a/folder/b"; got != want {
		t.Fatalf("Tab, typed on, left %q, want %q", got, want)
	}
	q.accept(false)
	tt.Advance(20 * time.Millisecond)
	tt.Type("c")
	if got, want := q.text.Peek(), "/a/folder/c"; got != want || !q.open.Peek() {
		t.Fatalf("accepted, typed on, left %q, open %v, want %q", got, q.open.Peek(), want)
	}
	if u := tt.Untracked(); len(u) > 0 {
		t.Errorf("untracked signal reads: %+v", u)
	}
}

// A secret is hidden from the moment its mode takes the input over from
// another, comes as typed, and is forgotten. Asked for again by the same
// attempt to connect, the last was wrong; an attempt that ended takes its
// question with it, which the user didn't turn down.
func TestAskSecret(t *testing.T) {
	w, tt := quickTester(t)
	q := w.quick
	type answer struct {
		text string
		ok   bool
	}
	var got []answer
	ask := func() {
		w.askSSH(remote.Question{Prompt: "me@box's password: "}, func(text string, ok bool) { got = append(got, answer{text, ok}) })
		tt.Advance(20 * time.Millisecond)
	}
	hint := func() string { return q.items.Peek()[0].label }

	q.pick(&quickMode{items: func(_ string, done func([]quickItem)) { done(nil) }})
	tt.Advance(20 * time.Millisecond)
	ask()
	first := hint()
	if f, _ := tt.AccessNamed("Quick Input"); f.Placeholder != "me@box's password" {
		t.Errorf("the field asks for %q", f.Placeholder)
	}
	tt.Type(" pass ")
	if f, ok := tt.AccessNamed("Quick Input"); !ok || f.Value == " pass " {
		t.Errorf("the field shows %+v", f)
	}
	q.accept(false)
	if q.text.Peek() != "" {
		t.Error("the input kept the secret")
	}

	ask()
	if hint() == first {
		t.Error("asked again, it doesn't say the last answer was wrong")
	}
	q.close(false)
	if want := []answer{{" pass ", true}, {"", false}}; !slices.Equal(got, want) {
		t.Fatalf("answered %+v, want %+v", got, want)
	}

	// The attempt ends, as the window follows its machine's connection.
	conn := w.machine.conn
	conn.Set(connState{phase: connConnecting})
	follow := ui.NewTester(w.followConnection, 10, 10)
	defer follow.Close()
	ask()
	conn.Set(connState{phase: connReconnecting, err: errors.New("timed out")})
	follow.Advance(20 * time.Millisecond)
	if q.open.Peek() || len(got) != 3 || !got[2].ok {
		t.Fatalf("open %v, answered %+v after the attempt ended", q.open.Peek(), got)
	}
	conn.Set(connState{phase: connReconnecting})
	follow.Advance(20 * time.Millisecond)
	ask()
	if hint() != first {
		t.Error("the next attempt says the last answer was wrong")
	}
	q.close(false)
}

// A secret typed is gone with its question: the field that follows in
// the same moment, as the command palette or a list opened over it, has
// nothing of it to undo back.
func TestSecretIsNotUndoneBack(t *testing.T) {
	none := func(_ string, done func([]quickItem)) { done(nil) }
	for name, next := range map[string]func(q *quickInput){
		"the command palette": func(q *quickInput) { q.show(">") },
		"a list":              func(q *quickInput) { q.pick(&quickMode{text: ">", items: none}) },
	} {
		w, tt := quickTester(t)
		q := w.quick
		q.modes = []*quickMode{{prefix: ">", items: none}}
		answered := false
		w.askSSH(remote.Question{Prompt: "me@box's password: "}, func(string, bool) { answered = true })
		tt.Advance(20 * time.Millisecond)
		tt.Type("hunter2")

		next(q)
		tt.Advance(20 * time.Millisecond)
		if !answered {
			t.Errorf("%s: the question left is not answered", name)
		}
		// As the Edit menu's Undo, for as long as it has something to undo.
		for tt.Command("undo") {
			tt.Advance(20 * time.Millisecond)
			if f, _ := tt.AccessNamed("Quick Input"); strings.Contains(f.Value, "hunter") || strings.Contains(q.text.Peek(), "hunter") {
				t.Fatalf("%s: undo brought the secret back: the field shows %q", name, f.Value)
			}
		}
		q.setText(">")
		tt.Type("x")
		if got := q.text.Peek(); got != ">x" {
			t.Errorf("%s: typed on, the field holds %q", name, got)
		}
	}
}
