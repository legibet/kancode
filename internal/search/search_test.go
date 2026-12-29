package search

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

func compile(t testing.TB, q Query) *Matcher {
	t.Helper()
	m, err := Compile(q)
	if err != nil {
		t.Fatalf("Compile(%+v): %v", q, err)
	}
	return m
}

// spans renders matches as "line:col-line:col" for comparison.
func spans(ms []Match) []string {
	var out []string
	for _, m := range ms {
		out = append(out, fmt.Sprintf("%d:%d-%d:%d", m.Start.Line, m.Start.Col, m.End.Line, m.End.Col))
	}
	return out
}

func TestFind(t *testing.T) {
	const text = "foo Foo FOO\r\nbar foo_bar (foo)\nfoofoo\n\u212Aelvin cla\u017F\u017F CAFÉ"
	cases := []struct {
		q    Query
		want []string
	}{
		{Query{Pattern: "foo", CaseSensitive: true},
			[]string{"0:0-0:3", "1:4-1:7", "1:13-1:16", "2:0-2:3", "2:3-2:6"}},
		{Query{Pattern: "foo"},
			[]string{"0:0-0:3", "0:4-0:7", "0:8-0:11", "1:4-1:7", "1:13-1:16", "2:0-2:3", "2:3-2:6"}},
		{Query{Pattern: "foo", WholeWord: true, CaseSensitive: true}, []string{"0:0-0:3", "1:13-1:16"}},
		// No \b after a non-word character, as in VS Code.
		{Query{Pattern: "(foo", WholeWord: true}, []string{"1:12-1:16"}},
		{Query{Pattern: `^f\w+`, Regex: true, CaseSensitive: true}, []string{"0:0-0:3", "2:0-2:6"}},
		{Query{Pattern: `O$`, Regex: true, CaseSensitive: true}, nil}, // the line ends in \r
		{Query{Pattern: `\)$`, Regex: true}, []string{"1:16-1:17"}},
		// Case folding beyond ASCII: the Kelvin sign is a k, ſ an s, É an é.
		{Query{Pattern: "kelvin"}, []string{"3:0-3:8"}},
		{Query{Pattern: "class"}, []string{"3:9-3:16"}},
		{Query{Pattern: "café"}, []string{"3:17-3:22"}},
	}
	for _, c := range cases {
		got := spans(compile(t, c.q).Find([]byte(text), 0))
		if !slices.Equal(got, c.want) {
			t.Errorf("%+v: got %v, want %v", c.q, got, c.want)
		}
	}
}

func TestLines(t *testing.T) {
	const text = "a b\na\nb\r\nx(1)\n"
	cases := []struct {
		q    Query
		want []string
	}{
		// Within a line unless the pattern asks for line breaks.
		{Query{Pattern: `a\sb`, Regex: true}, []string{"0:0-0:3"}},
		{Query{Pattern: `a[^x]b`, Regex: true}, []string{"0:0-0:3"}},
		{Query{Pattern: `a\nb`, Regex: true}, []string{"1:0-2:1"}},
		{Query{Pattern: `b\r?\nx`, Regex: true}, []string{"2:0-3:1"}},
		{Query{Pattern: `a\Wb`, Regex: true}, []string{"0:0-0:3", "1:0-2:1"}},
		{Query{Pattern: "a\nb"}, []string{"1:0-2:1"}},
		{Query{Pattern: "x(1)"}, []string{"3:0-3:4"}},
		{Query{Pattern: `\(\d\)`, Regex: true}, []string{"3:1-3:4"}},
		// Empty matches are dropped.
		{Query{Pattern: `x*`, Regex: true}, []string{"3:0-3:1"}},
	}
	for _, c := range cases {
		got := spans(compile(t, c.q).Find([]byte(text), 0))
		if !slices.Equal(got, c.want) {
			t.Errorf("%q: got %v, want %v", c.q.Pattern, got, c.want)
		}
	}
}

func TestPreview(t *testing.T) {
	m := compile(t, Query{Pattern: "needle"})
	ms := m.Find([]byte("x\r\n  a needle and a needle\r\n"), 0)
	if len(ms) != 2 || ms[0].Preview != "  a needle and a needle" || ms[0].PreviewStart != 4 || ms[0].PreviewEnd != 10 ||
		ms[1].PreviewStart != 17 {
		t.Errorf("preview: %+v", ms)
	}
	long := strings.Repeat("é", 300) + "needle" + strings.Repeat("x", 1000)
	ms = m.Find([]byte(long), 0)
	if len(ms) != 1 {
		t.Fatalf("long line: %+v", ms)
	}
	p := ms[0]
	if len(p.Preview) > maxPreview || p.Preview[p.PreviewStart:p.PreviewEnd] != "needle" || !strings.HasPrefix(p.Preview, "é") || p.Start.Col != 600 {
		t.Errorf("long line preview: %q %d-%d col %d", p.Preview, p.PreviewStart, p.PreviewEnd, p.Start.Col)
	}
	// A multi-line match is cut at the end of its first line.
	ms = compile(t, Query{Pattern: "and\nmore"}).Find([]byte("this and\nmore"), 0)
	if len(ms) != 1 || ms[0].Preview != "this and" || ms[0].PreviewEnd != 8 {
		t.Errorf("multi-line preview: %+v", ms)
	}
}

func TestReplace(t *testing.T) {
	text := []byte("ann@example bob@test\n$1")
	cases := []struct {
		q    Query
		want []string
	}{
		{Query{Pattern: `(\w+)@(\w+)`, Regex: true, Replace: "$2 at ${1}x"}, []string{"example at annx", "test at bobx"}},
		{Query{Pattern: `(?P<user>\w+)@\w+`, Regex: true, Replace: "<${user}> $$"}, []string{"<ann> $", "<bob> $"}},
		{Query{Pattern: `(\w+)@`, Regex: true, Replace: "$1x"}, []string{"", ""}}, // $1x is ${1x}
		{Query{Pattern: "@", Replace: "$1"}, []string{"$1", "$1"}},
		{Query{Pattern: `\$1`, Regex: true, Replace: "one"}, []string{"one"}},
		{Query{Pattern: "@"}, []string{"", ""}},
	}
	for _, c := range cases {
		var got []string
		for _, m := range compile(t, c.q).Find(text, 0) {
			got = append(got, m.Replacement)
		}
		if !slices.Equal(got, c.want) {
			t.Errorf("%q → %q: got %q, want %q", c.q.Pattern, c.q.Replace, got, c.want)
		}
	}
}

func TestCompileErrors(t *testing.T) {
	if _, err := Compile(Query{}); err == nil {
		t.Error("an empty pattern must fail")
	}
	_, err := Compile(Query{Pattern: "a(b", Regex: true})
	if err == nil || strings.Contains(err.Error(), "(?m") {
		t.Errorf("error should quote the pattern as typed: %v", err)
	}
	if _, err := Compile(Query{Pattern: "a(b"}); err != nil {
		t.Errorf("a literal can't be invalid: %v", err)
	}
}

func TestLiterals(t *testing.T) {
	render := func(m *Matcher) string {
		var cs []string
		for _, c := range m.clauses {
			var ns []string
			for _, n := range c {
				s := string(n.text)
				if n.fold {
					s += "/i"
				}
				ns = append(ns, s)
			}
			cs = append(cs, strings.Join(ns, "|"))
		}
		return strings.Join(cs, " & ")
	}
	cases := []struct {
		pattern string
		fold    bool
		want    string
	}{
		{`foo\w+bar`, false, "foo & bar"},
		{`colou?r`, false, "colour|color"},
		{`gr[ae]y`, false, "gray|grey"},
		{`(foo|bar)baz`, false, "foobaz|barbaz"},
		{`\w+(Error|Exception)\(`, false, "Error|Exception & ("},
		{`(alpha\d+|beta.*gamma)`, false, "alpha|gamma"},
		{`\d+`, false, ""},
		{`a|\w+`, false, ""},
		{`hello`, true, "hello/i"},
		{`kelvin`, true, "elvin/i"},
		{`straße`, true, "tra/i"},
		{`x+y`, false, "x & y"},
		{`123`, true, "123"},
	}
	for _, c := range cases {
		m := compile(t, Query{Pattern: c.pattern, Regex: true, CaseSensitive: !c.fold})
		if got := render(m); got != c.want {
			t.Errorf("%q: clauses %q, want %q", c.pattern, got, c.want)
		}
	}
}

// reference finds the matches the slow way, without filters: in multi-line
// mode with the matcher's regexp over the whole text; otherwise with the
// query compiled plainly, without the rewrite that keeps it off line
// breaks, run on each line alone.
func reference(q Query, m *Matcher, text []byte) [][2]int {
	var out [][2]int
	add := func(re *regexp.Regexp, text []byte, offset int) {
		for _, loc := range re.FindAllIndex(text, -1) {
			if loc[0] != loc[1] {
				out = append(out, [2]int{offset + loc[0], offset + loc[1]})
			}
		}
	}
	if m.multiline {
		add(m.re, text, 0)
		return out
	}
	src := q.Pattern
	if !q.Regex {
		src = regexp.QuoteMeta(src)
	}
	if q.WholeWord {
		src = wholeWord(src)
	}
	flags := "(?m)"
	if !q.CaseSensitive {
		flags = "(?mi)"
	}
	re := regexp.MustCompile(flags + src)
	offset := 0
	for line := range bytes.SplitSeq(text, []byte{'\n'}) {
		add(re, line, offset)
		offset += len(line) + 1
	}
	return out
}

func found(m *Matcher, text []byte) [][2]int {
	var s scratch
	m.find(text, 0, &s)
	return s.spans
}

// checkFilters reports where the filters and the per-line runs change
// what the regexp finds: they must never drop a match.
func checkFilters(t *testing.T, q Query, texts ...[]byte) {
	m, err := Compile(q)
	if err != nil {
		return
	}
	// Without needles for lines, the regexp runs on every line.
	all := *m
	all.lines = nil
	for _, text := range texts {
		want := reference(q, m, text)
		if got := found(m, text); !slices.Equal(got, want) {
			t.Errorf("%+v in %q:\n got %v\nwant %v", q, text, got, want)
		}
		if got := found(&all, text); !slices.Equal(got, want) {
			t.Errorf("%+v in %q on every line:\n got %v\nwant %v", q, text, got, want)
		}
	}
}

var filterPatterns = []string{
	`foo`, `Foo`, `KELVIN`, `class`, `café`, `straße`, `foo|bar`, `colou?r`, `gr[ae]y`, `(foo|bar)baz`,
	`\w+bar`, `ba+r`, `[a-c]+o`, `fo{2,3}`, `\bfoo\b`, `^foo`, `bar$`, `o\s+b`, `a.b`, `[^x]oo`, `x*`,
	`(?i)FOO`, `(?-i:Foo)bar`, `\d+`, `k`, `s+`, `é`, `ar\nf`, `o\Wb`, `(f|g)(o|p)(o|q)`, `\pL+`, `.`,
}

func TestFiltersNeverDropMatches(t *testing.T) {
	alphabet := []rune("fobarkclasKSÉéſ\u212A ._-\n\r(x1")
	rng := rand.New(rand.NewPCG(1, 2))
	var texts [][]byte
	for range 500 {
		text := make([]rune, rng.IntN(60))
		for i := range text {
			text[i] = alphabet[rng.IntN(len(alphabet))]
		}
		texts = append(texts, []byte(string(text)))
	}
	for _, p := range filterPatterns {
		for _, cs := range []bool{false, true} {
			checkFilters(t, Query{Pattern: p, Regex: true, CaseSensitive: cs}, texts...)
			checkFilters(t, Query{Pattern: p, CaseSensitive: cs, WholeWord: !cs}, texts...)
		}
		checkFilters(t, Query{Pattern: p}, texts...)
	}
	// Also test pure-ASCII texts so the case-insensitive ASCII literal fast path is exercised.
	asciiTexts := [][]byte{
		[]byte("foo Foo FOO\r\nbar foo_bar (foo)\nfoofoo\nkelvin class cafe"),
		[]byte("a\nb\nA\nB\nerrors.New Errors.NEW"),
		[]byte(""),
	}
	for _, p := range filterPatterns {
		checkFilters(t, Query{Pattern: p}, asciiTexts...)
	}
}

func FuzzFilters(f *testing.F) {
	for _, p := range filterPatterns {
		f.Add(p, "foo bar\nKELVIN \u212Aelvin claſſ CAFÉ", true, false)
	}
	f.Fuzz(func(t *testing.T, pattern, text string, regex, caseSensitive bool) {
		if pattern == "" {
			return
		}
		checkFilters(t, Query{Pattern: pattern, Regex: regex, CaseSensitive: caseSensitive}, []byte(text))
	})
}

func TestGlobs(t *testing.T) {
	cases := []struct {
		pattern string
		match   []string
		miss    []string
	}{
		{"*.go", []string{"a.go", "x/y/b.go"}, []string{"a.go.txt", "go"}},
		{"node_modules", []string{"node_modules/x.js", "a/node_modules/b/c.js"}, []string{"node_modules2/x"}},
		{"./src", []string{"src/a.go", "src/b/c.go"}, []string{"x/src/a.go"}},
		{"src/**/*.ts", []string{"src/a.ts", "x/src/b/c.ts"}, []string{"src/a.tsx"}},
		{"*.{ts,tsx}", []string{"a.ts", "b/c.tsx"}, []string{"a.js"}},
		{"file?.[ch]", []string{"file1.c", "d/fileX.h"}, []string{"file12.c", "file1.o"}},
		{"[!a]*.md", []string{"b.md"}, []string{"a.md"}},
		{"docs/", []string{"docs/a.md", "x/docs/b"}, []string{"docs.md"}},
		{".github", []string{".github/workflows/ci.yml"}, []string{"github/x"}},
	}
	for _, c := range cases {
		re, err := compileGlobs([]string{c.pattern})
		if err != nil {
			t.Fatalf("%q: %v", c.pattern, err)
		}
		for _, p := range c.match {
			if !re.MatchString(p) {
				t.Errorf("%q should match %q (%s)", c.pattern, p, re)
			}
		}
		for _, p := range c.miss {
			if re.MatchString(p) {
				t.Errorf("%q should not match %q (%s)", c.pattern, p, re)
			}
		}
	}
	if re, _ := compileGlobs([]string{" ", ""}); re != nil {
		t.Error("blank patterns mean no filter")
	}
}

func writeFiles(t *testing.T, files map[string]string) (root string, paths []string) {
	t.Helper()
	root = t.TempDir()
	for name, content := range files {
		p := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
		paths = append(paths, name)
	}
	slices.Sort(paths)
	return root, paths
}

func collect(t *testing.T, m *Matcher, opts Options) (map[string][]string, Summary) {
	t.Helper()
	got := map[string][]string{}
	sum, err := m.Search(context.Background(), opts, func(fm FileMatches) {
		got[fm.Path] = spans(fm.Matches)
	})
	if err != nil {
		t.Fatal(err)
	}
	return got, sum
}

func TestSearch(t *testing.T) {
	root, paths := writeFiles(t, map[string]string{
		"a.txt":         "needle\n",
		"open.txt":      "no match on disk\n",
		"src/b.go":      "x needle needle\n",
		"src/c_test.go": "needle\n",
		"bom.txt":       "\uFEFFneedle",
		"binary.bin":    "needle\x00",
		"late-nul.txt":  strings.Repeat("x", 9000) + "\x00 needle",
		"big.txt":       strings.Repeat("needle ", 2000),
	})
	paths = append(paths, "missing.txt")
	m := compile(t, Query{Pattern: "needle"})
	opts := Options{
		Root:        root,
		Paths:       paths,
		MaxFileSize: 10000,
		Overlay: func(p string) (string, bool) {
			if p == "open.txt" {
				return "the needle is in the document", true
			}
			return "", false
		},
	}
	got, sum := collect(t, m, opts)
	want := map[string][]string{
		"a.txt":         {"0:0-0:6"},
		"open.txt":      {"0:4-0:10"},
		"src/b.go":      {"0:2-0:8", "0:9-0:15"},
		"src/c_test.go": {"0:0-0:6"},
		"bom.txt":       {"0:0-0:6"},       // columns as in the document, without the BOM
		"late-nul.txt":  {"0:9002-0:9008"}, // NUL only after the first 8 KiB
	}
	if fmt.Sprint(got) != fmt.Sprint(want) || sum != (Summary{Files: 6, Matches: 7}) {
		t.Errorf("got %v %+v\nwant %v", got, sum, want)
	}

	opts.Include, opts.Exclude = []string{"src"}, []string{"*_test.go"}
	if got, _ := collect(t, m, opts); fmt.Sprint(got) != fmt.Sprint(map[string][]string{"src/b.go": {"0:2-0:8", "0:9-0:15"}}) {
		t.Errorf("globs: %v", got)
	}

	opts.Include, opts.Exclude, opts.MaxResults = nil, nil, 3
	got, sum = collect(t, m, opts)
	n := 0
	for _, ms := range got {
		n += len(ms)
	}
	if n != 3 || sum.Matches != 3 || !sum.LimitHit {
		t.Errorf("limit: %v %+v", got, sum)
	}
}

func TestSearchCanceled(t *testing.T) {
	root, paths := writeFiles(t, map[string]string{"a.txt": "needle"})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := compile(t, Query{Pattern: "needle"}).Search(ctx, Options{Root: root, Paths: paths}, func(FileMatches) {})
	if !errors.Is(err, context.Canceled) {
		t.Errorf("Search with a canceled context = %v", err)
	}
}

// BenchmarkSearch searches Go's source tree; compare with
// rg --hidden --no-ignore -c PATTERN $(go env GOROOT)/src.
func BenchmarkSearch(b *testing.B) {
	out, err := exec.Command("go", "env", "GOROOT").Output()
	if err != nil {
		b.Skip(err)
	}
	root := filepath.Join(strings.TrimSpace(string(out)), "src")
	var paths []string
	filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
		if err == nil && d.Type().IsRegular() {
			rel, _ := filepath.Rel(root, p)
			paths = append(paths, filepath.ToSlash(rel))
		}
		return nil
	})
	for _, q := range []Query{
		{Pattern: "func main", CaseSensitive: true},
		{Pattern: "errors.new"},
		{Pattern: `func \w+Handler`, Regex: true, CaseSensitive: true},
		{Pattern: `[A-Z][a-z]+[0-9]+\b`, Regex: true, CaseSensitive: true},
		{Pattern: `\w+\s*:=\s*\d+`, Regex: true, CaseSensitive: true},
	} {
		b.Run(q.Pattern, func(b *testing.B) {
			m := compile(b, q)
			opts := Options{Root: root, Paths: paths, MaxResults: 1 << 30}
			var n int
			for b.Loop() {
				sum, _ := m.Search(context.Background(), opts, func(FileMatches) {})
				n = sum.Matches
			}
			b.ReportMetric(float64(n), "matches")
		})
	}
}
