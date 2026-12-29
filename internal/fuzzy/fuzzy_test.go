package fuzzy

import (
	"context"
	"fmt"
	"io/fs"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// Most cases here are ported from VS Code's
// src/vs/base/test/common/fuzzyScorer.test.ts.

// resource makes the Item VS Code's ResourceAccessor makes of URI.file(p):
// paths are absolute, so a file at the root has "/" as its description.
func resource(p string) Item {
	if !strings.HasPrefix(p, "/") {
		p = "/" + p
	}
	dir, base := path.Split(p)
	if dir = strings.TrimSuffix(dir, "/"); dir == "" {
		dir = "/"
	}
	return Item{Label: base, Description: dir, Path: p}
}

// scoreString runs the string scorer the way VS Code's tests do.
func scoreString(target string, p piece, allowNonContiguous bool) (int, []int) {
	var s scratch
	if !p.mayMatch(target, "", "") {
		return 0, nil
	}
	s.load(target, "", "")
	score := s.score(&p, allowNonContiguous)
	if score == 0 {
		return 0, nil
	}
	return score, slices.Clone(s.pos)
}

func scoreQuery(target, query string, allowNonContiguous bool) (int, []int) {
	return scoreString(target, PrepareQuery(query).whole, allowNonContiguous)
}

func TestScoreFuzzyOrder(t *testing.T) {
	const target = "HelLo-World"
	queries := []string{
		"HelLo-World", // direct case match
		"hello-world", // direct mix-case match
		"HW",          // direct case prefix (multiple)
		"hw",          // direct mix-case prefix (multiple)
		"H",           // direct case prefix
		"h",           // direct mix-case prefix
		"W",           // direct case word prefix
		"Ld",          // in-string case match (multiple)
		"ld",          // in-string mix-case match (consecutive, avoids scattered hit)
		"w",           // direct mix-case word prefix
		"L",           // in-string case match
		"l",           // in-string mix-case match
		"4",           // no match
	}
	prev := 1 << 30
	for _, q := range queries {
		score, _ := scoreQuery(target, q, true)
		if score > prev {
			t.Errorf("score(%q) = %d, above the previous query's %d", q, score, prev)
		}
		prev = score
	}
}

func TestScoreFuzzyValues(t *testing.T) {
	cases := []struct {
		target, query string
		score         int
		pos           []int
	}{
		{`a\b`, "a/b", 36, []int{0, 1, 2}},
		{"a/b", `a\b`, 36, []int{0, 1, 2}},
		{"i", "İ", 9, []int{0}},
		{"abc", "ac", 12, []int{0, 2}},
	}
	for _, c := range cases {
		// Like VS Code's test, score the raw query, not a normalized one.
		score, pos := scoreString(c.target, newPiece(c.query, false), true)
		if score != c.score || !slices.Equal(pos, c.pos) {
			t.Errorf("score(%q, %q) = %d %v, want %d %v", c.target, c.query, score, pos, c.score, c.pos)
		}
	}
}

func TestScoreFuzzyNonContiguous(t *testing.T) {
	const target = "HelLo-World"
	if score, pos := scoreQuery(target, "HelLo-World", false); score == 0 || len(pos) != len(target) {
		t.Errorf("exact: %d %v", score, pos)
	}
	for _, q := range []string{"hello-world", "h", "ello", "ld"} {
		if score, _ := scoreQuery(target, q, false); score == 0 {
			t.Errorf("%q should match contiguously", q)
		}
	}
	for _, q := range []string{"HW", "eo"} {
		if score, _ := scoreQuery(target, q, false); score != 0 {
			t.Errorf("%q should not match contiguously, got %d", q, score)
		}
	}
}

func TestQuotedQuery(t *testing.T) {
	q := PrepareQuery(`"contguous"`)
	if score, _ := scoreString("contiguous", q.whole, !q.whole.contiguous); score != 0 {
		t.Errorf("quoted query matched non-contiguously: %d", score)
	}
	q = PrepareQuery(`"contiguous"`)
	if score, _ := scoreString("contiguous", q.whole, !q.whole.contiguous); score == 0 {
		t.Error("quoted query did not match")
	}
	q = PrepareQuery(`"26"`)
	score, pos := scoreString("2021-7-26.md", q.whole, !q.whole.contiguous)
	if score != 14 || !slices.Equal(pos, []int{7, 8}) {
		t.Errorf(`"26" in 2021-7-26.md = %d %v, want 14 [7 8]`, score, pos)
	}
}

func TestPrepareQuery(t *testing.T) {
	for in, want := range map[string]string{
		" f*a ":            "fa",
		" f…a ":            "fa",
		"main#":            "main",
		"foo*":             "foo",
		"model Tester.ts":  "modelTester.ts",
		`"hello"`:          "hello",
		"#SpecialFunction": "#SpecialFunction",
		"#":                "#",
		"MyClass#*":        "MyClass",
		"/some/path":       "/some/path",
		`\some\path`:       "/some/path",
	} {
		if got := PrepareQuery(in).normalized; got != want {
			t.Errorf("PrepareQuery(%q).normalized = %q, want %q", in, got, want)
		}
	}
	if PrepareQuery("ModelTester.ts").containsPathSeparator {
		t.Error("ModelTester.ts has no path separator")
	}
	if !PrepareQuery("Model/Tester.ts").containsPathSeparator || !PrepareQuery(`Model\Tester.ts`).containsPathSeparator {
		t.Error("Model/Tester.ts has a path separator")
	}
	if PrepareQuery("model Tester.ts").whole.contiguous || !PrepareQuery(`"hello"`).whole.contiguous {
		t.Error("quotes decide contiguous matching")
	}

	q := PrepareQuery("He*llo World")
	if len(q.pieces) != 2 || string(q.pieces[0].runes) != "Hello" || string(q.pieces[1].runes) != "World" ||
		string(q.pieces[1].lower) != "world" || q.normalized != "HelloWorld" {
		t.Errorf("He*llo World: %+v", q)
	}
	q = PrepareQuery(" Hello   World  \t")
	if len(q.pieces) != 2 || string(q.pieces[0].runes) != "Hello" || string(q.pieces[1].runes) != "World" {
		t.Errorf("spaced query: %+v", q.pieces)
	}
	if q := PrepareQuery("hello "); q.pieces != nil {
		t.Errorf("a single piece should not be split: %+v", q.pieces)
	}
	if !PrepareQuery(` "* `).Empty() || PrepareQuery("a").Empty() {
		t.Error("Empty")
	}
}

func TestScoreItemMatches(t *testing.T) {
	res := resource("/xyz/some/path/someFile123.txt")
	score := func(query string) ItemScore { return ScoreItem(res, PrepareQuery(query)) }
	if ScoreItem(Item{}, PrepareQuery("something")).Score != 0 {
		t.Error("an item without a label must not match")
	}

	identity := score(res.Path)
	if identity.Score == 0 || !slices.Equal(identity.LabelMatches, []Match{{0, len(res.Label)}}) ||
		!slices.Equal(identity.DescriptionMatches, []Match{{0, len(res.Description)}}) {
		t.Errorf("identity: %+v", identity)
	}

	prefix := score("som")
	if prefix.Score == 0 || prefix.DescriptionMatches != nil || !slices.Equal(prefix.LabelMatches, []Match{{0, 3}}) {
		t.Errorf("basename prefix: %+v", prefix)
	}

	camel := score("sF")
	if camel.Score == 0 || camel.DescriptionMatches != nil || !slices.Equal(camel.LabelMatches, []Match{{0, 1}, {4, 5}}) {
		t.Errorf("basename camelcase: %+v", camel)
	}

	basename := score("of")
	if basename.Score == 0 || basename.DescriptionMatches != nil || !slices.Equal(basename.LabelMatches, []Match{{1, 2}, {4, 5}}) {
		t.Errorf("basename: %+v", basename)
	}

	pathRes := score("xyz123")
	if pathRes.Score == 0 || !slices.Equal(pathRes.LabelMatches, []Match{{8, 11}}) || !slices.Equal(pathRes.DescriptionMatches, []Match{{1, 4}}) {
		t.Errorf("path: %+v", pathRes)
	}

	if ellipsis := score("…me/path/someFile123.txt"); ellipsis.Score == 0 {
		t.Errorf("ellipsis: %+v", ellipsis)
	}

	none := score("987")
	if none.Score != 0 || none.LabelMatches != nil || none.DescriptionMatches != nil {
		t.Errorf("no match: %+v", none)
	}
	if noExact := score(`"sF"`); noExact.Score != 0 {
		t.Errorf("quoted sF should not match: %+v", noExact)
	}

	if !(identity.Score > prefix.Score && prefix.Score > basename.Score && basename.Score > pathRes.Score) {
		t.Errorf("score order: identity %d, prefix %d, basename %d, path %d", identity.Score, prefix.Score, basename.Score, pathRes.Score)
	}
}

func TestScoreItemMultiple(t *testing.T) {
	res := resource("/xyz/some/path/someFile123.txt")
	score := func(query string) ItemScore { return ScoreItem(res, PrepareQuery(query)) }

	r1 := score("xyz some")
	if r1.Score == 0 || !slices.Equal(r1.LabelMatches, []Match{{0, 4}}) || !slices.Equal(r1.DescriptionMatches, []Match{{1, 4}}) {
		t.Errorf("xyz some: %+v", r1)
	}
	r2 := score("some xyz")
	if r2.Score != r1.Score || !slices.Equal(r2.LabelMatches, []Match{{0, 4}}) || !slices.Equal(r2.DescriptionMatches, []Match{{1, 4}}) {
		t.Errorf("some xyz: %+v", r2)
	}
	r3 := score("some xyz file file123")
	if r3.Score <= r2.Score || !slices.Equal(r3.LabelMatches, []Match{{0, 11}}) || !slices.Equal(r3.DescriptionMatches, []Match{{1, 4}}) {
		t.Errorf("some xyz file file123: %+v", r3)
	}
	r4 := score("path z y")
	if r4.Score == 0 || r4.Score >= r2.Score || len(r4.LabelMatches) != 0 || !slices.Equal(r4.DescriptionMatches, []Match{{2, 4}, {10, 14}}) {
		t.Errorf("path z y: %+v", r4)
	}
	if score(`xyz "sm"`).Score != 0 || score("xyz sm").Score == 0 {
		t.Error("a quoted piece must match contiguously")
	}
}

func TestScoreItemPositions(t *testing.T) {
	cases := []struct {
		path, query string
		label, desc []Match
	}{
		// xsp matches closer to the end of the path, where it is more relevant.
		{"/xyz/others/spath/some/xsp/file123.txt", "xspfile123", []Match{{0, 7}}, []Match{{23, 26}}},
		// Avoid scattering (bug #36119).
		{"projects/ui/cula/ats/target.mk", "tcltarget.mk", []Match{{0, 9}}, nil},
		// Prefer more compact matches.
		{"/1a111d1/11a1d1/something.txt", "ad", nil, []Match{{11, 12}, {13, 14}}},
		{"ede", "de", []Match{{1, 3}}, nil},
		{"/src/vs/editor/browser/viewParts/lineNumbers/flipped-cursor-2x.svg", "debug",
			[]Match{{9, 10}, {20, 21}}, []Match{{9, 10}, {36, 37}, {40, 41}}},
	}
	for _, c := range cases {
		r := ScoreItem(resource(c.path), PrepareQuery(c.query))
		if r.Score == 0 || !slices.Equal(r.LabelMatches, c.label) || (c.desc != nil && !slices.Equal(r.DescriptionMatches, c.desc)) {
			t.Errorf("%s / %s: %+v, want label %v desc %v", c.path, c.query, r, c.label, c.desc)
		}
	}
	for _, c := range []struct{ path, query string }{{"etem", "teem"}, {"abcde", "edcda"}} {
		if r := ScoreItem(resource(c.path), PrepareQuery(c.query)); r.Score != 0 {
			t.Errorf("%s / %s should not match: %+v", c.path, c.query, r)
		}
	}
}

func TestScoreItemSeparators(t *testing.T) {
	res := resource("abcde/super/duper")
	for _, q := range []string{`abcde\super\duper`, "abcde/super/duper"} {
		if ScoreItem(res, PrepareQuery(q)).Score == 0 {
			t.Errorf("%q should match %s", q, res.Path)
		}
	}
}

func TestUpperCaseBonusOnlyOutsideRuns(t *testing.T) {
	// Bug #134723.
	q := PrepareQuery("asdf")
	if ScoreItem(resource("asdfasdfasdf"), q).Score <= ScoreItem(resource("ASDFasdfasdf"), q).Score {
		t.Error("the camelCase bonus must not apply within a run")
	}
}

// sortItems orders paths the way VS Code's compareItemsByFuzzyScore does,
// keeping those that don't match.
func sortItems(query string, paths []string) []string {
	q := PrepareQuery(query)
	var s scratch
	cs := make([]candidate, len(paths))
	for i, p := range paths {
		c := candidate{index: i, item: resource(p)}
		c.score = s.scoreItem(&c.item, q)
		c.label, c.desc = boundsOf(s.label), boundsOf(s.desc)
		cs[i] = c
	}
	slices.SortFunc(cs, func(a, b candidate) int { return compare(&a, &b, q) })
	out := make([]string, len(cs))
	for i, c := range cs {
		out[i] = paths[c.index]
	}
	return out
}

func TestCompareItems(t *testing.T) {
	const (
		fileA     = "/some/path/fileA.txt"
		fileB     = "/some/path/other/fileB.txt"
		fileC     = "/unrelated/some/path/other/fileC.txt"
		fileBLong = "/some/path/other/fileBLonger.txt"
		fileCThe  = "/unrelated/the/path/other/fileC.txt"
	)
	abc := []string{fileA, fileB, fileC}
	cases := []struct {
		name    string
		queries []string
		items   []string
		want    []string // the expected order, or its start
	}{
		{"identity A", []string{fileA}, abc, []string{fileA, fileB, fileC}},
		{"identity B", []string{fileB}, abc, []string{fileB, fileA, fileC}},
		{"basename prefix A", []string{"fileA.txt"}, abc, []string{fileA, fileB, fileC}},
		{"basename prefix B", []string{"fileB.txt"}, abc, []string{fileB, fileA, fileC}},
		{"basename camelcase A", []string{"fA"}, abc, []string{fileA, fileB, fileC}},
		{"basename camelcase B", []string{"fB"}, abc, []string{fileB, fileA, fileC}},
		{"basename scores A", []string{"fileA"}, abc, []string{fileA, fileB, fileC}},
		{"basename scores B", []string{"fileB"}, abc, []string{fileB, fileA, fileC}},
		{"path scores A", []string{"pathfileA"}, abc, []string{fileA, fileB, fileC}},
		{"path scores B", []string{"pathfileB"}, abc, []string{fileB, fileA, fileC}},
		{"prefer shorter basenames", []string{"somepath"}, []string{fileA, fileBLong, fileCThe}, []string{fileA, fileBLong, fileCThe}},
		{"prefer shorter basenames (match on basename)", []string{"file"}, []string{fileA, fileBLong, fileCThe}, []string{fileA, fileCThe, fileBLong}},
		{"prefer shorter paths", []string{"somepath"}, abc, []string{fileA, fileB, fileC}},
		{"prefer shorter paths (bug #17443)", []string{"co/te"},
			[]string{"config/test/t1.js", "config/test.js", "config/test/t2.js"},
			[]string{"config/test.js", "config/test/t1.js", "config/test/t2.js"}},
		{"prefer label matches over description", []string{"partsquick"},
			[]string{"parts/quick/arrow-left-dark.svg", "parts/quickopen/quickopen.ts"},
			[]string{"parts/quickopen/quickopen.ts", "parts/quick/arrow-left-dark.svg"}},
		{"prefer camel case matches", []string{"npe", "NPE"},
			[]string{"config/test/NullPointerException.java", "config/test/nopointerexception.java"},
			[]string{"config/test/NullPointerException.java", "config/test/nopointerexception.java"}},
		{"prefer more compact camel case matches", []string{"AH"},
			[]string{"config/test/openthisAnythingHandler.js", "config/test/openthisisnotsorelevantforthequeryAnyHand.js"},
			[]string{"config/test/openthisisnotsorelevantforthequeryAnyHand.js", "config/test/openthisAnythingHandler.js"}},
		{"prefer more compact matches (label)", []string{"xp"},
			[]string{"config/test/examasdaple.js", "config/test/exampleasdaasd.ts"},
			[]string{"config/test/exampleasdaasd.ts", "config/test/examasdaple.js"}},
		{"prefer more compact matches (path)", []string{"xp"},
			[]string{"config/test/examasdaple/file.js", "config/test/exampleasdaasd/file.ts"},
			[]string{"config/test/exampleasdaasd/file.ts", "config/test/examasdaple/file.js"}},
		{"prefer more compact matches (label and path)", []string{"exfile"},
			[]string{"config/example/thisfile.ts", "config/24234243244/example/file.js"},
			[]string{"config/24234243244/example/file.js", "config/example/thisfile.ts"}},
		{"bug #34210 modu1", []string{"modu1/index.js"},
			[]string{"node_modules1/bundle/lib/model/modules/ot1/index.js", "node_modules1/bundle/lib/model/modules/un1/index.js",
				"node_modules1/bundle/lib/model/modules/modu1/index.js", "node_modules1/bundle/lib/model/modules/oddl1/index.js"},
			[]string{"node_modules1/bundle/lib/model/modules/modu1/index.js"}},
		{"bug #34210 un1", []string{"un1/index.js"},
			[]string{"node_modules1/bundle/lib/model/modules/ot1/index.js", "node_modules1/bundle/lib/model/modules/un1/index.js",
				"node_modules1/bundle/lib/model/modules/modu1/index.js", "node_modules1/bundle/lib/model/modules/oddl1/index.js"},
			[]string{"node_modules1/bundle/lib/model/modules/un1/index.js"}},
		{"bug #21019 1", []string{"StatVideoindex"},
			[]string{"app/containers/Services/NetworkData/ServiceDetails/ServiceLoad/index.js",
				"app/containers/Services/NetworkData/ServiceDetails/ServiceDistribution/index.js",
				"app/containers/Services/NetworkData/ServiceDetailTabs/ServiceTabs/StatVideo/index.js"},
			[]string{"app/containers/Services/NetworkData/ServiceDetailTabs/ServiceTabs/StatVideo/index.js"}},
		{"bug #21019 2", []string{"reproreduxts"},
			[]string{"src/build-helper/store/redux.ts", "src/repository/store/redux.ts"},
			[]string{"src/repository/store/redux.ts"}},
		{"bug #26649", []string{"bookpageIndex"},
			[]string{"photobook/src/components/AddPagesButton/index.js", "photobook/src/components/ApprovalPageHeader/index.js",
				"photobook/src/canvasComponents/BookPage/index.js"},
			[]string{"photobook/src/canvasComponents/BookPage/index.js"}},
		{"bug #33247", []string{"ui/icons"},
			[]string{"ui/src/utils/constants.js", "ui/src/ui/Icons/index.js"},
			[]string{"ui/src/ui/Icons/index.js"}},
		{"bug #33247 comment", []string{"ui/input/index"},
			[]string{"ui/src/components/IDInput/index.js", "ui/src/ui/Input/index.js"},
			[]string{"ui/src/ui/Input/index.js"}},
		{"bug #36166", []string{"djancosig"},
			[]string{"django/contrib/sites/locale/ga/LC_MESSAGES/django.mo", "django/core/signals.py"},
			[]string{"django/core/signals.py"}},
		{"bug #32918", []string{"protectedconfig.php"},
			[]string{"adsys/protected/config.php", "adsys/protected/framework/smarty/sysplugins/smarty_internal_config.php",
				"duowanVideo/wap/protected/config.php"},
			[]string{"adsys/protected/config.php", "duowanVideo/wap/protected/config.php",
				"adsys/protected/framework/smarty/sysplugins/smarty_internal_config.php"}},
		{"bug #14879", []string{"gradientmain"},
			[]string{"pkg/search/gradient/testdata/constraint_attrMatchString.yml", "cmd/gradient/main.go"},
			[]string{"cmd/gradient/main.go"}},
		{"bug #14727 1", []string{"abc"}, []string{"alpha-beta-cappa.txt", "abc.txt"}, []string{"abc.txt"}},
		{"bug #14727 2", []string{"xyz"}, []string{"xerxes-yak-zubba/index.js", "xyz/index.js"}, []string{"xyz/index.js"}},
		{"bug #18381", []string{"async"}, []string{"AssymblyInfo.cs", "IAsynchronousTask.java"}, []string{"IAsynchronousTask.java"}},
		{"bug #35572", []string{"partisettings"},
			[]string{"static/app/source/angluar/-admin/-organization/-settings/layout/layout.js",
				"static/app/source/angular/-admin/-project/-settings/_settings/settings.js"},
			[]string{"static/app/source/angular/-admin/-project/-settings/_settings/settings.js"}},
		{"bug #36810", []string{"tipsindex.cshtml"},
			[]string{"Trilby.TrilbyTV.Web.Portal/Views/Systems/Index.cshtml", "Trilby.TrilbyTV.Web.Portal/Areas/Admins/Views/Tips/Index.cshtml"},
			[]string{"Trilby.TrilbyTV.Web.Portal/Areas/Admins/Views/Tips/Index.cshtml"}},
		{"bug #20546", []string{"listview"},
			[]string{"editor/core/components/tests/list-view-spec.js", "editor/core/components/list-view.js"},
			[]string{"editor/core/components/list-view.js"}},
		{"bug #12095", []string{"filesexplorerview.ts"},
			[]string{"src/vs/workbench/contrib/files/common/explorerViewModel.ts", "src/vs/workbench/contrib/files/browser/views/explorerView.ts",
				"src/vs/workbench/contrib/files/browser/views/explorerViewer.ts"},
			[]string{"src/vs/workbench/contrib/files/browser/views/explorerView.ts"}},
		{"bug #96122", []string{"Lists.php"}, []string{"lists.php", "lib/Lists.php"}, []string{"lib/Lists.php"}},
		{"bug #103052 foo bar", []string{"foo bar", "foobar"},
			[]string{"app/emails/foo.bar.js", "app/emails/other-footer.other-bar.js"},
			[]string{"app/emails/foo.bar.js", "app/emails/other-footer.other-bar.js"}},
		{"bug #103052 payment model", []string{"payment model", "paymentmodel"},
			[]string{"app/components/payment/payment.model.js", "app/components/online-payments-history/online-payments-history.model.js"},
			[]string{"app/components/payment/payment.model.js", "app/components/online-payments-history/online-payments-history.model.js"}},
		{"bug #103052 color", []string{"color js", "colorjs"},
			[]string{"app/constants/color.js", "app/components/model/input/pick-avatar-color.js"},
			[]string{"app/constants/color.js", "app/components/model/input/pick-avatar-color.js"}},
		{"prefer strict case prefix Color", []string{"Color"},
			[]string{"app/constants/color.js", "app/components/model/input/Color.js"},
			[]string{"app/components/model/input/Color.js", "app/constants/color.js"}},
		{"prefer strict case prefix color", []string{"color"},
			[]string{"app/constants/color.js", "app/components/model/input/Color.js"},
			[]string{"app/constants/color.js", "app/components/model/input/Color.js"}},
		{"prefer prefix (bug #103052)", []string{"smoke main.ts"},
			[]string{"test/smoke/src/main.ts", "src/vs/editor/common/services/semantikTokensProviderStyling.ts"},
			[]string{"test/smoke/src/main.ts", "src/vs/editor/common/services/semantikTokensProviderStyling.ts"}},
		{"boost better prefix match with multiple queries", []string{"workbench.ts browser", "browser workbench.ts", "browser workbench", "workbench browser"},
			[]string{"src/vs/workbench/services/host/browser/browserHostService.ts", "src/vs/workbench/browser/workbench.ts"},
			[]string{"src/vs/workbench/browser/workbench.ts", "src/vs/workbench/services/host/browser/browserHostService.ts"}},
		{"boost shorter prefix match with multiple queries", []string{"window node", "window.ts node"},
			[]string{"src/vs/workbench/node/actions/windowActions.ts", "src/vs/workbench/electron-node/window.ts"},
			[]string{"src/vs/workbench/electron-node/window.ts", "src/vs/workbench/node/actions/windowActions.ts"}},
		{"skip label preference with a path separator", []string{"url/def"},
			[]string{"djangosite/ufrela/def.py", "djangosite/urls/default.py"},
			[]string{"djangosite/urls/default.py", "djangosite/ufrela/def.py"}},
		{"boost shorter prefix match with multiple queries (#99171)", []string{"m life, life m"},
			[]string{"mesh_editor_lifetime_job.h", "lifetime_job.h"},
			[]string{"lifetime_job.h", "mesh_editor_lifetime_job.h"}},
		{"boost consecutive matches in the beginning", []string{"notStatus"},
			[]string{"src/vs/server/node/extensionHostStatusService.ts", "src/vs/workbench/browser/parts/notifications/notificationsStatus.ts"},
			[]string{"src/vs/workbench/browser/parts/notifications/notificationsStatus.ts", "src/vs/server/node/extensionHostStatusService.ts"}},
	}
	for _, c := range cases {
		for _, q := range c.queries {
			reversed := slices.Clone(c.items)
			slices.Reverse(reversed)
			for _, items := range [][]string{c.items, reversed} {
				got := sortItems(q, items)
				if !slices.Equal(got[:len(c.want)], c.want) {
					t.Errorf("%s: query %q sorted %v\n got %v\nwant %v", c.name, q, items, got, c.want)
				}
			}
		}
	}
}

func TestNonASCII(t *testing.T) {
	q := PrepareQuery("文档")
	r := ScoreItem(FileItem("docs/设计文档.md"), q)
	// 设计 is 6 bytes; 文档 the next 6.
	if r.Score == 0 || !slices.Equal(r.LabelMatches, []Match{{6, 12}}) {
		t.Errorf("CJK label: %+v", r)
	}
	// The Kelvin sign lowercases to k: the byte-level precheck must not
	// reject what the scorer would match.
	if ScoreItem(FileItem("Kelvin.txt"), PrepareQuery("kelvin")).Score == 0 {
		t.Error("Kelvin sign should match k")
	}
	r = ScoreItem(FileItem("über/straße.go"), PrepareQuery("üb/str"))
	if r.Score == 0 || !slices.Equal(r.DescriptionMatches, []Match{{0, 3}}) || !slices.Equal(r.LabelMatches, []Match{{0, 3}}) {
		t.Errorf("path across non-ASCII: %+v", r)
	}
}

func TestFileItem(t *testing.T) {
	for p, want := range map[string]Item{
		"a.go":       {Label: "a.go", Path: "a.go"},
		"x/y/b.go":   {Label: "b.go", Description: "x/y", Path: "x/y/b.go"},
		"x/.github/": {Label: "", Description: "x/.github", Path: "x/.github/"},
	} {
		if got := FileItem(p); got != want {
			t.Errorf("FileItem(%q) = %+v, want %+v", p, got, want)
		}
	}
}

func TestRank(t *testing.T) {
	// Enough items for several workers and cutoffs.
	var paths []string
	for i := range 20000 {
		paths = append(paths, fmt.Sprintf("dir%d/sub%d/file%d.go", i%37, i%11, i))
	}
	paths = append(paths, "dir1/sub1/file.go", "README.md")
	for _, query := range []string{"file1", "d1/s1/f", "fil 12", "README", "nothing-matches-this"} {
		q := PrepareQuery(query)
		got := Rank(context.Background(), q, paths, FileItem, 50)

		// The same order as sorting everything.
		var s scratch
		var all []candidate
		for i, p := range paths {
			c := candidate{index: i, item: FileItem(p)}
			if c.score = s.scoreItem(&c.item, q); c.score > 0 {
				c.label, c.desc = boundsOf(s.label), boundsOf(s.desc)
				all = append(all, c)
			}
		}
		slices.SortFunc(all, func(a, b candidate) int { return compare(&a, &b, q) })
		all = all[:min(len(all), 50)]
		if len(got) != len(all) {
			t.Fatalf("%q: %d results, want %d", query, len(got), len(all))
		}
		for i := range got {
			if got[i].Index != all[i].index || got[i].Score != all[i].score {
				t.Fatalf("%q: result %d is %s (%d), want %s (%d)", query, i, paths[got[i].Index], got[i].Score, paths[all[i].index], all[i].score)
			}
			want := ScoreItem(FileItem(paths[got[i].Index]), q)
			if !slices.Equal(got[i].LabelMatches, want.LabelMatches) || !slices.Equal(got[i].DescriptionMatches, want.DescriptionMatches) {
				t.Fatalf("%q: matches of %s = %+v, want %+v", query, paths[got[i].Index], got[i].ItemScore, want)
			}
		}
	}
	if got := Rank(context.Background(), PrepareQuery("README"), paths, FileItem, 1); len(got) != 1 || paths[got[0].Index] != "README.md" {
		t.Errorf("README: %+v", got)
	}
	if Rank(context.Background(), PrepareQuery(" "), paths, FileItem, 10) != nil {
		t.Error("an empty query ranks nothing")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if Rank(ctx, PrepareQuery("file"), paths, FileItem, 10) != nil {
		t.Error("a canceled rank returns nil")
	}
}

// benchPaths returns about n slash-separated relative paths: Go's source
// tree, repeated under different prefixes.
func benchPaths(b *testing.B, n int) []string {
	out, err := exec.Command("go", "env", "GOROOT").Output()
	if err != nil {
		b.Skip(err)
	}
	root := filepath.Join(strings.TrimSpace(string(out)), "src")
	var tree []string
	err = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err == nil && d.Type().IsRegular() {
			rel, _ := filepath.Rel(root, p)
			tree = append(tree, filepath.ToSlash(rel))
		}
		return nil
	})
	if err != nil || len(tree) == 0 {
		b.Skip("no Go source tree")
	}
	var paths []string
	for i := 0; len(paths) < n; i++ {
		for _, p := range tree {
			paths = append(paths, fmt.Sprintf("module%d/%s", i, p))
		}
	}
	return paths[:n]
}

func BenchmarkRank(b *testing.B) {
	paths := benchPaths(b, 200_000)
	for _, query := range []string{"s", "fmt", "httpserver", "net/http/server.go", "reg syn parse", "zzzqqq"} {
		b.Run(query, func(b *testing.B) {
			q := PrepareQuery(query)
			for b.Loop() {
				Rank(context.Background(), q, paths, FileItem, 200)
			}
		})
	}
}

// refScorePiece is a reference rune-only DP scorer matching the original
// implementation before single-character and ASCII fast paths.
func refScoreRunes(target string, p *piece, allowNonContiguous bool) (int, []Match, int, []rune, []int) {
	var runes, lower []rune
	var offs []int
	for i, r := range target {
		runes = append(runes, r)
		lower = append(lower, toLower(r))
		offs = append(offs, i)
	}
	offs = append(offs, len(target))

	n, m := len(runes), len(p.lower)
	if m == 0 || n < m {
		return 0, nil, n, lower, offs
	}
	scores := make([]int, n*m)
	seqs := make([]int32, n*m)
	for qi := range m {
		row, prev := qi*n, (qi-1)*n
		qc, ql := p.runes[qi], p.lower[qi]
		for ti := range n {
			cur := row + ti
			left := 0
			if ti > 0 {
				left = scores[cur-1]
			}
			scores[cur], seqs[cur] = left, 0
			if !sameChar(ql, lower[ti]) {
				continue
			}
			diag, seq := 0, int32(0)
			if qi > 0 && ti > 0 {
				diag, seq = scores[prev+ti-1], seqs[prev+ti-1]
			}
			if qi > 0 && diag == 0 {
				continue
			}
			sc := 1
			if seq > 0 {
				sc += min(int(seq), 3)*6 + max(0, int(seq)-3)*3
			}
			if qc == runes[ti] {
				sc++
			}
			if ti == 0 {
				sc += 8
			} else if b := separatorBonus(runes[ti-1]); b > 0 {
				sc += b
			} else if 'A' <= runes[ti] && runes[ti] <= 'Z' && seq == 0 {
				sc += 2
			}
			sc += diag
			if sc >= left && (allowNonContiguous || qi > 0 || (ti+m <= n && slices.Equal(lower[ti:ti+m], p.lower))) {
				scores[cur], seqs[cur] = sc, seq+1
			}
		}
	}
	var pos []int
	for qi, ti := m-1, n-1; qi >= 0 && ti >= 0; ti-- {
		if seqs[qi*n+ti] != 0 {
			pos = append(pos, ti)
			qi--
		}
	}
	slices.Reverse(pos)
	var spans []Match
	for i, idx := range pos {
		if i > 0 && pos[i-1] == idx-1 {
			spans[len(spans)-1].End = offs[idx+1]
		} else {
			spans = append(spans, Match{offs[idx], offs[idx+1]})
		}
	}
	return scores[n*m-1], spans, n, lower, offs
}

func refScorePiece(it *Item, p *piece, sep string, preferLabel bool) (int, []Match, []Match) {
	allowNonContiguous := !p.contiguous
	if preferLabel || it.Description == "" {
		if score, spans, n, lower, offs := refScoreRunes(it.Label, p, allowNonContiguous); score > 0 {
			m := len(p.lower)
			if slices.Equal(lower[:m], p.lower) {
				return labelPrefixScoreThreshold + (200*m+n)/(2*n) + score, []Match{{0, offs[m]}}, nil
			}
			return labelScoreThreshold + score, spans, nil
		}
	}
	if it.Description == "" {
		return 0, nil, nil
	}
	score, spans, _, _, _ := refScoreRunes(it.Description+sep+it.Label, p, allowNonContiguous)
	if score == 0 {
		return 0, nil, nil
	}
	prefix := len(it.Description) + len(sep)
	var label, desc []Match
	for _, h := range spans {
		switch {
		case h.Start < prefix && h.End > prefix:
			label = append(label, Match{0, h.End - prefix})
			desc = append(desc, Match{h.Start, prefix})
		case h.Start >= prefix:
			label = append(label, Match{h.Start - prefix, h.End - prefix})
		default:
			desc = append(desc, h)
		}
	}
	return score, label, desc
}

func refScoreItem(it *Item, q *Query) (int, []Match, []Match) {
	if q.normalized == "" || it.Label == "" {
		return 0, nil, nil
	}
	if it.Path != "" && samePath(q.pathNormalized, it.Path) {
		var desc []Match
		if it.Description != "" {
			desc = []Match{{0, len(it.Description)}}
		}
		return pathIdentityScore, []Match{{0, len(it.Label)}}, desc
	}
	sep := ""
	if it.Path != "" {
		sep = "/"
	}
	preferLabel := it.Path == "" || !q.containsPathSeparator
	if q.pieces == nil {
		return refScorePiece(it, &q.whole, sep, preferLabel)
	}
	total := 0
	var label, desc []Match
	for i := range q.pieces {
		sc, lm, dm := refScorePiece(it, &q.pieces[i], sep, preferLabel)
		if sc == 0 {
			return 0, nil, nil
		}
		total += sc
		label = append(label, lm...)
		desc = append(desc, dm...)
	}
	return total, normalizeMatches(label), normalizeMatches(desc)
}

func refCompareAnything(a, b, lookFor string) int {
	la, lb, lookFor := strings.ToLower(a), strings.ToLower(b), strings.ToLower(lookFor)
	pa, pb := strings.HasPrefix(la, lookFor), strings.HasPrefix(lb, lookFor)
	if pa != pb {
		return boolOrder(pa)
	}
	if pa {
		if c := len(la) - len(lb); c != 0 {
			if c < 0 {
				return -1
			}
			return 1
		}
	}
	if sa, sb := strings.HasSuffix(la, lookFor), strings.HasSuffix(lb, lookFor); sa != sb {
		return boolOrder(sa)
	}
	if c := strings.Compare(la, lb); c != 0 {
		return c
	}
	return strings.Compare(a, b)
}

func TestDifferentialAgainstReference(t *testing.T) {
	items := []Item{
		FileItem("s.go"),
		FileItem("S.go"),
		FileItem("src/server.go"),
		FileItem("src/Server.go"),
		FileItem("src/net/http/server.go"),
		FileItem("src/net/http/Server.go"),
		FileItem("src/a_b-c.d'e\"f:g.go"),
		FileItem("abc/a_b.txt"),
		FileItem("dir/ab.txt"),
		FileItem("dir/ba.txt"),
		FileItem("dir1/same.go"),
		FileItem("dir2/same.go"),
		FileItem("Dir1/same.go"),
		FileItem("dir1/Same.go"),
		FileItem("alpha/file.go"),
		FileItem("beta/file.go"),
		FileItem("docs/设计文档.md"),
		FileItem("源码/解析器.go"),
		FileItem("Kelvin.txt"),
		FileItem("dir/Kelvin.txt"),
		FileItem("über/straße.go"),
		FileItem("Über/Straße.go"),
		FileItem("İstanbul/index.go"),
		FileItem("i/İ.txt"),
		FileItem("src/café/file.go"),
		FileItem("café/Server.go"),
		FileItem("x/.github/"),
		{Label: "Open File", Description: "File"},
		{Label: "Save File", Description: "File"},
		{Label: "save file", Description: "File"},
		{Label: "a\\b", Description: "c\\d"},
		{Label: "foo", Description: ""},
		{Label: "Foo", Description: ""},
		{Label: "barFoo", Description: ""},
		{Label: "fooBar", Description: ""},
	}

	queries := []string{
		"s", "S", "f", "F", "k", "K", "i", "I",
		".", "-", "_", ":", "/", `\`,
		`"s"`, `"/"`, `"\"`, `"ab"`, `"sF"`, `"文档"`, `"dir/file"`,
		"İ", "ü", "文", "K", "é",
		"fmt", "sf", "sF", "server", "net/http/server.go", `net\http\server.go`,
		"a/b", `a\b`, "üb/str", "kelvin", "café",
		"src server", "s f", "dir same", `abc "ab"`, "über str", "file open",
		"foo", "Foo", "same", "Same", "zzzqqq",
	}

	for _, raw := range queries {
		q := PrepareQuery(raw)
		for idx, it := range items {
			got := ScoreItem(it, q)
			refScore, refLabel, refDesc := refScoreItem(&it, q)
			var want ItemScore
			if refScore > 0 {
				want = ItemScore{
					Score:              refScore,
					LabelMatches:       clipMatches(refLabel, len(it.Label)),
					DescriptionMatches: clipMatches(refDesc, len(it.Description)),
				}
			}
			if got.Score != want.Score ||
				!slices.Equal(got.LabelMatches, want.LabelMatches) ||
				!slices.Equal(got.DescriptionMatches, want.DescriptionMatches) {
				t.Fatalf("query %q item[%d] %+v:\n got %+v\nwant %+v", raw, idx, it, got, want)
			}
		}

		// Verify Rank ordering and matches against reference scoring.
		for _, limit := range []int{5, len(items)} {
			got := Rank(context.Background(), q, items, func(it Item) Item { return it }, limit)
			var refAll []candidate
			for idx, it := range items {
				sc, lm, dm := refScoreItem(&it, q)
				if sc > 0 {
					refAll = append(refAll, candidate{
						index: idx,
						item:  it,
						score: sc,
						label: boundsOf(lm),
						desc:  boundsOf(dm),
					})
				}
			}
			slices.SortFunc(refAll, func(a, b candidate) int { return compare(&a, &b, q) })
			if len(refAll) > limit {
				refAll = refAll[:limit]
			}
			if len(got) != len(refAll) {
				t.Fatalf("Rank(%q, limit=%d): len = %d, want %d", raw, limit, len(got), len(refAll))
			}
			for i := range got {
				if got[i].Index != refAll[i].index || got[i].Score != refAll[i].score {
					t.Fatalf("Rank(%q, limit=%d)[%d]: got idx=%d score=%d, want idx=%d score=%d",
						raw, limit, i, got[i].Index, got[i].Score, refAll[i].index, refAll[i].score)
				}
			}
		}
	}
}

func TestCompareAnythingEquivalenceAndZeroAllocs(t *testing.T) {
	stringsSet := []string{
		"foo", "Foo", "FOO", "foobar", "fooBar", "barfoo", "barFoo",
		"abc", "Abc", "abd", "a", "A", "aa", "ab",
		"café", "Café", "über", "Über", "Kelvin", "kelvin", "İ", "i",
	}
	lookFors := []string{"foo", "FOO", "a", "A", "bar", "café", "CAFÉ", "k", "İ", "i"}
	for _, look := range lookFors {
		q := PrepareQuery(look)
		for _, a := range stringsSet {
			for _, b := range stringsSet {
				got := compareAnything(a, b, q.normalizedLower, q.normalizedLowerASCII)
				want := refCompareAnything(a, b, q.normalized)
				if got != want {
					t.Fatalf("compareAnything(%q, %q, %q) = %d, want %d", a, b, look, got, want)
				}
			}
		}
	}

	q := PrepareQuery("Foo")
	allocs := testing.AllocsPerRun(100, func() {
		_ = compareAnything("FooBar.go", "barFoo.go", q.normalizedLower, q.normalizedLowerASCII)
	})
	if allocs != 0 {
		t.Errorf("ASCII compareAnything allocated %v times, want 0", allocs)
	}
}
