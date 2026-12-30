package app

import (
	"embed"

	"github.com/egoist/mygo/ui"
)

// Icons are Lucide's (ISC, see icons/LICENSE), drawn with a 1.6 stroke so
// they sit lightly beside 12–13 DIP text.
//
//go:embed icons/*.svg
var iconFS embed.FS

func icon(name string) *ui.SVG {
	data, err := iconFS.ReadFile("icons/" + name + ".svg")
	if err != nil {
		panic(err)
	}
	return ui.MustParseSVG(data)
}

var (
	icFiles        = icon("files")
	icFolder       = icon("folder")
	icFolderOpen   = icon("folder-open")
	icFile         = icon("file")
	icSearch       = icon("search")
	icGitBranch    = icon("git-branch")
	icGitCommit    = icon("git-commit-horizontal")
	icGitCompare   = icon("git-compare")
	icChevronRight = icon("chevron-right")
	icChevronDown  = icon("chevron-down")
	icChevronsUD   = icon("chevrons-up-down")
	icClose        = icon("x")
	icPlus         = icon("plus")
	icMinus        = icon("minus")
	icUndo         = icon("undo-2")
	icCheck        = icon("check")
	icRefresh      = icon("refresh-cw")
	icArrowUp      = icon("arrow-up")
	icArrowRight   = icon("arrow-right")
	icArrowDown    = icon("arrow-down")
	icFetch        = icon("cloud-download")
	icMore         = icon("ellipsis")
	icSplit        = icon("columns-2")
	icRows         = icon("rows-2")
	icTerminal     = icon("terminal")
	icServer       = icon("server")
	icPanelBottom  = icon("panel-bottom")
	icPanelRight   = icon("panel-right")
	icEye          = icon("eye")
	icLock         = icon("lock")
	icInfo         = icon("info")
	icAlert        = icon("triangle-alert")
	icImage        = icon("image")
	icTag          = icon("tag")
	icLayers       = icon("layers")
	icCollapseAll  = icon("list-collapse")
	icHash         = icon("hash")
	icAt           = icon("at-sign")
	icPanelLeft    = icon("panel-left")
	icMenu         = icon("menu")
	icCode         = icon("code")
	icCaseSens     = icon("case-sensitive")
	icWholeWord    = icon("whole-word")
	icRegex        = icon("regex")
	icReplace      = icon("replace")
	icReplaceAll   = icon("replace-all")
	icCopy         = icon("copy")
	icClock        = icon("clock")
	icFilter       = icon("list-filter")
)
