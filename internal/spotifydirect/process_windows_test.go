package spotifydirect

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

func TestHandleIsDecision(t *testing.T) {
	const want = `C:\Users\x\AppData\Roaming\Spotify\Spotify.exe`
	returns := func(p string, err error) pathOfHandle {
		return func(windows.Handle) (string, error) { return p, err }
	}
	cases := []struct {
		name   string
		pathOf pathOfHandle
		want   bool
	}{
		{"match", returns(want, nil), true},
		{"match ignoring case", returns(strings.ToUpper(want), nil), true},
		{"mismatch", returns(`C:\Windows\notepad.exe`, nil), false},
		{"same name elsewhere", returns(`C:\Other\Spotify.exe`, nil), false},
		{"query error", returns(want, errors.New("denied")), false},
	}
	for _, c := range cases {
		if got := handleIs(0, want, c.pathOf); got != c.want {
			t.Errorf("%s: handleIs = %v, want %v", c.name, got, c.want)
		}
	}
}

// childEnv makes this test binary act as a stand-in for Spotify: it reads the
// two inherited handles from its command line, echoes one message and exits
// when its input ends.
const childEnv = "WOWIFY_SPOTIFYDIRECT_TEST_CHILD"

func TestMain(m *testing.M) {
	if os.Getenv(childEnv) == "1" {
		os.Exit(runChild())
	}
	os.Exit(m.Run())
}

func runChild() int {
	if len(os.Args) != 3 || os.Args[1] != "--remote-debugging-pipe" {
		return 4
	}
	var rh, wh uintptr
	if _, err := fmt.Sscanf(os.Args[2], "--remote-debugging-io-pipes=%d,%d", &rh, &wh); err != nil {
		return 5
	}
	in := bufio.NewReader(os.NewFile(rh, "in"))
	out := os.NewFile(wh, "out")
	msg, err := in.ReadString(0)
	if err != nil {
		return 6
	}
	if _, err := out.Write([]byte("echo:" + msg)); err != nil {
		return 7
	}
	for {
		if _, err := in.ReadString(0); err != nil {
			if errors.Is(err, io.EOF) {
				return 0
			}
			return 3
		}
	}
}

// copyOfTestBinary returns a copy of the running test binary under its own
// path, so that matching by image path never matches the test process itself.
func copyOfTestBinary(t *testing.T) string {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(self)
	if err != nil {
		t.Fatal(err)
	}
	dst := filepath.Join(t.TempDir(), "FakeSpotify.exe")
	if err := os.WriteFile(dst, data, 0o755); err != nil {
		t.Fatal(err)
	}
	return dst
}

type child struct {
	exe  string
	r    io.ReadCloser
	w    io.WriteCloser
	wait func() error
}

func startChild(t *testing.T) *child {
	t.Helper()
	t.Setenv(childEnv, "1")
	exe := copyOfTestBinary(t)
	l := SystemLauncher()
	r, w, wait, err := l.Start(exe)
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	c := &child{exe: exe, r: r, w: w, wait: wait}
	t.Cleanup(func() {
		_ = l.Close(exe, 0)
		w.Close()
		r.Close()
	})
	return c
}

func waitResult(t *testing.T, wait func() error) error {
	t.Helper()
	res := make(chan error, 1)
	go func() { res <- wait() }()
	select {
	case err := <-res:
		return err
	case <-time.After(20 * time.Second):
		t.Fatal("child did not exit")
		return nil
	}
}

func TestStartExchangesMessagesAndSeesEOF(t *testing.T) {
	c := startChild(t)
	if _, err := c.w.Write([]byte("hello\x00")); err != nil {
		t.Fatal(err)
	}
	got, err := bufio.NewReader(c.r).ReadString(0)
	if err != nil {
		t.Fatal(err)
	}
	if got != "echo:hello\x00" {
		t.Fatalf("reply = %q", got)
	}
	// Closing our end of the child's input is all it takes for it to see EOF
	// and exit cleanly.
	c.w.Close()
	if err := waitResult(t, c.wait); err != nil {
		t.Fatalf("child exit: %v", err)
	}
	// Once the child is gone nothing else holds the write end of its output,
	// so we see EOF: the parent closed its own copy of the child's ends.
	done := make(chan error, 1)
	go func() {
		_, err := io.ReadAll(c.r)
		done <- err
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("read after exit: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("output pipe never reached EOF: a copy of the child's end is still open")
	}
}

func TestStartMissingExe(t *testing.T) {
	_, _, _, err := SystemLauncher().Start(filepath.Join(t.TempDir(), "nothing.exe"))
	if err == nil {
		t.Fatal("Start of a missing file succeeded")
	}
}

func TestRunningAndClose(t *testing.T) {
	c := startChild(t)
	l := SystemLauncher()

	pids, err := l.Running(c.exe)
	if err != nil {
		t.Fatal(err)
	}
	if len(pids) != 1 {
		t.Fatalf("Running = %v, want exactly the child", pids)
	}
	if upper, err := l.Running(strings.ToUpper(c.exe)); err != nil || len(upper) != 1 {
		t.Fatalf("case-insensitive Running = %v, %v", upper, err)
	}
	self, _ := os.Executable()
	if other, err := l.Running(filepath.Join(filepath.Dir(c.exe), "Other.exe")); err != nil || len(other) != 0 {
		t.Fatalf("Running(other) = %v, %v", other, err)
	}
	if self == c.exe {
		t.Fatal("test setup: child must not share the test binary's path")
	}

	if err := l.Close(c.exe, 100*time.Millisecond); err != nil {
		t.Fatalf("Close: %v", err)
	}
	// The child's process object still exists (we hold its handle); it must
	// not be reported as running.
	if left, err := l.Running(c.exe); err != nil || len(left) != 0 {
		t.Fatalf("Running after Close = %v, %v", left, err)
	}
	if err := waitResult(t, c.wait); err == nil {
		t.Fatal("child exited cleanly, expected it to have been terminated")
	}
	if err := l.Close(c.exe, 100*time.Millisecond); err != nil {
		t.Fatalf("Close with nothing running: %v", err)
	}
}
