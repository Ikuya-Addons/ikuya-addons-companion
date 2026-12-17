// Package applog is the companion's log file: one file, rotated once.
package applog

import (
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/brand"
)

// DefaultMaxBytes is the rotation size used when Open is given maxBytes <= 0.
const DefaultMaxBytes = 2 << 20

const (
	fileName = "companion.log"
	oldName  = "companion.log.1"
)

// Logger appends timestamped lines to dir\companion.log. It is safe for
// concurrent use, and it never fails the program: after the first write error
// (reported once to stderr) further errors are swallowed.
type Logger struct {
	mu       sync.Mutex
	dir      string
	path     string
	max      int64
	f        *os.File
	size     int64
	reported bool
}

// Open creates dir if needed and opens (appending) dir\companion.log.
func Open(dir string, maxBytes int64) (*Logger, error) {
	if maxBytes <= 0 {
		maxBytes = DefaultMaxBytes
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	l := &Logger{dir: dir, path: filepath.Join(dir, fileName), max: maxBytes}
	if err := l.openFile(); err != nil {
		return nil, err
	}
	return l, nil
}

func (l *Logger) openFile() error {
	f, err := os.OpenFile(l.path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return err
	}
	st, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return err
	}
	l.f, l.size = f, st.Size()
	return nil
}

// Path is the current log file's path.
func (l *Logger) Path() string { return l.path }

func (l *Logger) fail(err error) {
	if !l.reported {
		l.reported = true
		fmt.Fprintf(os.Stderr, "%s: log write failed: %v\n", brand.Short, err)
	}
}

// Printf writes one line, prefixed with a local timestamp.
func (l *Logger) Printf(format string, args ...any) {
	line := time.Now().Format("2006-01-02 15:04:05.000") + " " + fmt.Sprintf(format, args...) + "\n"
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.f == nil {
		return
	}
	// Rotate once per line at most; a single oversized line still gets written.
	if l.size > 0 && l.size+int64(len(line)) > l.max {
		_ = l.f.Close()
		l.f = nil
		_ = os.Remove(filepath.Join(l.dir, oldName))
		if err := os.Rename(l.path, filepath.Join(l.dir, oldName)); err != nil {
			l.fail(err)
			_ = os.Remove(l.path)
		}
		if err := l.openFile(); err != nil {
			l.fail(err)
			return
		}
	}
	n, err := l.f.WriteString(line)
	l.size += int64(n)
	if err != nil {
		l.fail(err)
	}
}

// Close closes the file. Later Printf calls are ignored.
func (l *Logger) Close() {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.f != nil {
		_ = l.f.Close()
		l.f = nil
	}
}
