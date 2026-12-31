package commands

import (
	"io/fs"
	"syscall"
)

// Lstat can classify a reparse point as an ordinary directory (e.g. a
// cloud placeholder). Do not descend into such directories or hydrate files.
func httpLogReparsePoint(info fs.FileInfo) bool {
	data, ok := info.Sys().(*syscall.Win32FileAttributeData)
	return !ok || data.FileAttributes&syscall.FILE_ATTRIBUTE_REPARSE_POINT != 0
}
