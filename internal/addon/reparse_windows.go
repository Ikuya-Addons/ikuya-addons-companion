package addon

import "golang.org/x/sys/windows"

// isReparsePoint reports whether path itself is a junction or symlink. The
// final component is not followed.
func isReparsePoint(path string) bool {
	p, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return false
	}
	attr, err := windows.GetFileAttributes(p)
	if err != nil {
		return false
	}
	return attr&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0
}
