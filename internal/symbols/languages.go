package symbols

import (
	"fmt"
	"path/filepath"
	"strings"
	"sync"

	"github.com/odvcencio/gotreesitter"
	"github.com/odvcencio/gotreesitter/grammars/bash"
	"github.com/odvcencio/gotreesitter/grammars/c"
	"github.com/odvcencio/gotreesitter/grammars/c_sharp"
	"github.com/odvcencio/gotreesitter/grammars/cpp"
	grammargo "github.com/odvcencio/gotreesitter/grammars/go"
	"github.com/odvcencio/gotreesitter/grammars/java"
	"github.com/odvcencio/gotreesitter/grammars/javascript"
	"github.com/odvcencio/gotreesitter/grammars/kotlin"
	"github.com/odvcencio/gotreesitter/grammars/lua"
	"github.com/odvcencio/gotreesitter/grammars/php"
	"github.com/odvcencio/gotreesitter/grammars/python"
	"github.com/odvcencio/gotreesitter/grammars/ruby"
	"github.com/odvcencio/gotreesitter/grammars/rust"
	"github.com/odvcencio/gotreesitter/grammars/swift"
	"github.com/odvcencio/gotreesitter/grammars/tsx"
	"github.com/odvcencio/gotreesitter/grammars/typescript"
)

// Only the standalone grammars/<name> packages are imported, never the
// aggregate grammars package: it links every grammar, copyleft ones among
// them. Each grammar package registers only its own scanner, so a
// build carries exactly the grammars listed here.

// language is a grammar and the query that finds its definitions. The
// grammar is decoded and the query compiled on first use, as each costs
// time and memory that languages a workspace never opens should not.
type language struct {
	name   string
	load   func() *gotreesitter.Language // nil for Markdown, parsed by hand
	source string                        // the query

	once    sync.Once
	ts      *gotreesitter.Language
	query   *gotreesitter.Query
	parsers *gotreesitter.ParserPool
}

// ready decodes the grammar and compiles the query, once.
func (l *language) ready() *language {
	l.once.Do(func() {
		l.ts = l.load()
		q, err := gotreesitter.NewQuery(l.source, l.ts)
		if err != nil {
			// The queries are constants that the tests compile: this is a
			// bug, or a grammar update that renamed a node.
			panic(fmt.Sprintf("symbols: the %s query does not compile: %v", l.name, err))
		}
		l.query = q
		l.parsers = gotreesitter.NewParserPool(l.ts)
	})
	return l
}

func (l *language) pool() *gotreesitter.ParserPool { return l.ready().parsers }

var markdown = &language{name: "markdown"}

var languages = []struct {
	lang       *language
	extensions []string
}{
	{&language{name: "go", load: grammargo.Language, source: goQuery}, []string{".go"}},
	{&language{name: "typescript", load: typescript.Language, source: typescriptQuery}, []string{".ts", ".mts", ".cts"}},
	{&language{name: "tsx", load: tsx.Language, source: typescriptQuery}, []string{".tsx"}},
	{&language{name: "javascript", load: javascript.Language, source: javascriptQuery}, []string{".js", ".jsx", ".mjs", ".cjs"}},
	{&language{name: "python", load: python.Language, source: pythonQuery}, []string{".py", ".pyi"}},
	{&language{name: "rust", load: rust.Language, source: rustQuery}, []string{".rs"}},
	{&language{name: "c", load: c.Language, source: cQuery}, []string{".c"}},
	// Headers go to the C++ grammar, as in VS Code: it reads C headers too,
	// and the C grammar cannot read C++ ones.
	{&language{name: "cpp", load: cpp.Language, source: cppQuery}, []string{".h", ".cc", ".cpp", ".cxx", ".c++", ".hh", ".hpp", ".hxx", ".h++", ".inl", ".ipp", ".tpp"}},
	{&language{name: "java", load: java.Language, source: javaQuery}, []string{".java"}},
	{&language{name: "csharp", load: c_sharp.Language, source: csharpQuery}, []string{".cs"}},
	{&language{name: "swift", load: swift.Language, source: swiftQuery}, []string{".swift"}},
	{&language{name: "kotlin", load: kotlin.Language, source: kotlinQuery}, []string{".kt", ".kts"}},
	{&language{name: "ruby", load: ruby.Language, source: rubyQuery}, []string{".rb", ".rake", ".gemspec"}},
	{&language{name: "php", load: php.Language, source: phpQuery}, []string{".php"}},
	{&language{name: "bash", load: bash.Language, source: bashQuery}, []string{".sh", ".bash", ".zsh"}},
	{&language{name: "lua", load: lua.Language, source: luaQuery}, []string{".lua"}},
	{markdown, []string{".md", ".markdown"}},
}

var byExtension = func() map[string]*language {
	m := map[string]*language{}
	for _, l := range languages {
		for _, ext := range l.extensions {
			m[ext] = l.lang
		}
	}
	return m
}()

// languageFor returns the language of a file by its name, or nil.
func languageFor(path string) *language {
	return byExtension[strings.ToLower(filepath.Ext(path))]
}

// Supported reports whether files named like path have symbols: source
// files of a compiled-in language, and Markdown.
func Supported(path string) bool { return languageFor(path) != nil }
