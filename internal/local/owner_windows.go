package document

import (
	"io/fs"
	"os"

	"golang.org/x/sys/windows"
)

// owner returns the owner and group of the file info describes, which
// Windows doesn't tell: the process's, so that a save replaces the file.
func owner(info fs.FileInfo) (uid, gid int) {
	return os.Geteuid(), os.Getegid()
}

// links returns how many hard links the open file f has.
func links(f *os.File) uint64 {
	var d windows.ByHandleFileInformation
	if windows.GetFileInformationByHandle(windows.Handle(f.Fd()), &d) != nil {
		return 1
	}
	return uint64(d.NumberOfLinks)
}
