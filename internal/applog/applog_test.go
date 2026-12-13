package applog

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func read(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestCreatesDirAndAppends(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "a", "b")
	l, err := Open(dir, 0)
	if err != nil {
		t.Fatal(err)
	}
	l.Printf("hello %d", 1)
	l.Printf("world")
	l.Close()
	if l.Path() != filepath.Join(dir, "companion.log") {
		t.Fatalf("path %q", l.Path())
	}
	l2, err := Open(dir, 0)
	if err != nil {
		t.Fatal(err)
	}
	l2.Printf("again")
	l2.Close()
	lines := strings.Split(strings.TrimSpace(read(t, l.Path())), "\n")
	if len(lines) != 3 {
		t.Fatalf("lines: %q", lines)
	}
	if !strings.HasSuffix(lines[0], " hello 1") || !strings.HasSuffix(lines[2], " again") {
		t.Fatalf("lines: %q", lines)
	}
	// "2006-01-02 15:04:05.000 " prefix
	if len(lines[0]) < 24 || lines[0][4] != '-' || lines[0][19] != '.' {
		t.Fatalf("no timestamp: %q", lines[0])
	}
}

func TestRotationKeepsOneOldFile(t *testing.T) {
	dir := t.TempDir()
	l, err := Open(dir, 200)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 40; i++ {
		l.Printf("line %02d", i)
	}
	l.Close()
	ents, _ := os.ReadDir(dir)
	var names []string
	for _, e := range ents {
		names = append(names, e.Name())
	}
	if len(names) != 2 {
		t.Fatalf("files %v", names)
	}
	cur, old := read(t, filepath.Join(dir, "companion.log")), read(t, filepath.Join(dir, "companion.log.1"))
	if len(cur) > 200 || len(old) > 200 {
		t.Fatalf("sizes %d %d", len(cur), len(old))
	}
	if !strings.Contains(cur, "line 39") || strings.Contains(old, "line 39") {
		t.Fatalf("newest line misplaced")
	}
}

func TestOversizedLineTerminates(t *testing.T) {
	dir := t.TempDir()
	l, _ := Open(dir, 100)
	l.Printf("%s", strings.Repeat("x", 500))
	l.Printf("short")
	l.Close()
	if !strings.Contains(read(t, l.Path()), "short") {
		t.Fatal("lost line")
	}
}

func TestConcurrentLinesIntact(t *testing.T) {
	dir := t.TempDir()
	l, _ := Open(dir, 1<<20)
	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func(g int) {
			defer wg.Done()
			for i := 0; i < 50; i++ {
				l.Printf("g%d-%d-%s", g, i, strings.Repeat("y", 40))
			}
		}(g)
	}
	wg.Wait()
	l.Close()
	lines := strings.Split(strings.TrimSpace(read(t, l.Path())), "\n")
	if len(lines) != 400 {
		t.Fatalf("got %d lines", len(lines))
	}
	for _, ln := range lines {
		if !strings.HasSuffix(ln, strings.Repeat("y", 40)) || !strings.Contains(ln, " g") {
			t.Fatalf("torn line %q", ln)
		}
	}
	_ = fmt.Sprint()
}

func TestPrintfAfterCloseIsSafe(t *testing.T) {
	l, _ := Open(t.TempDir(), 0)
	l.Close()
	l.Printf("nope")
	l.Close()
}
