package addon

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
)

const (
	tocName    = "WoWify.toc"
	versionKey = "## Version:"
)

// State describes the addon folder as found on disk.
type State struct {
	// Installed is true when the folder exists and contains WoWify.toc.
	Installed bool
	// Version is the trimmed "## Version:" value of WoWify.toc; "" when unreadable.
	Version string
	// Dev is true when the addon folder itself is a junction or symlink (a
	// developer's checkout).
	Dev bool
}

// Inspect reads the addon folder. It never returns an error: a folder that
// cannot be read is reported as not installed.
func Inspect(addonDir string) (st State) {
	defer func() {
		if recover() != nil {
			st = State{}
		}
	}()
	if addonDir == "" {
		return State{}
	}
	st.Dev = isReparsePoint(addonDir)
	toc := filepath.Join(addonDir, tocName)
	if fi, err := os.Stat(toc); err == nil && !fi.IsDir() {
		st.Installed = true
	}
	if !st.Installed {
		return st
	}
	if data, err := os.ReadFile(toc); err == nil {
		st.Version = tocVersion(data)
	}
	return st
}

// tocVersion returns the trimmed value of the first "## Version:" line, after
// dropping a UTF-8 byte order mark. Line endings may be CRLF or LF.
func tocVersion(data []byte) string {
	data = bytes.TrimPrefix(data, []byte("\xEF\xBB\xBF"))
	for line := range strings.SplitSeq(string(data), "\n") {
		// Matched as the client does: any case, any spacing after the "##".
		rest, ok := strings.CutPrefix(strings.TrimSpace(line), "##")
		if !ok {
			continue
		}
		key, value, ok := strings.Cut(rest, ":")
		if ok && strings.EqualFold(strings.TrimSpace(key), "Version") {
			return strings.TrimSpace(value)
		}
	}
	return ""
}
