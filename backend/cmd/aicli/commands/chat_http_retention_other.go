//go:build !windows

package commands

import "io/fs"

func httpLogReparsePoint(info fs.FileInfo) bool {
	return info.Mode()&fs.ModeSymlink != 0
}
