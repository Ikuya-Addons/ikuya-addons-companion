package spicetifycli

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

const childEnv = "WOWIFY_SPICETIFYCLI_CHILD"

// TestMain lets the test binary stand in for the program the runner starts.
func TestMain(m *testing.M) {
	switch os.Getenv(childEnv) {
	case "flood":
		os.Stdout.Write(bytes.Repeat([]byte("0123456789abcdef"), 4096)) // 64 KiB
		os.Exit(3)
	case "version":
		fmt.Println("2.46.7")
		os.Exit(0)
	case "userdata":
		fmt.Printf("\x1b[32m%s\x1b[0m\n", os.Getenv("WOWIFY_TEST_USERDATA"))
		os.Exit(0)
	case "hold":
		// Write a marker, then outlive the test unless killed.
		os.WriteFile(os.Getenv("WOWIFY_TEST_MARK"), []byte(strconv.Itoa(os.Getpid())), 0o644)
		time.Sleep(time.Minute)
		os.Exit(0)
	case "finish":
		// Write a marker, keep going for a moment, then write a second one.
		mark := os.Getenv("WOWIFY_TEST_MARK")
		os.WriteFile(mark, []byte("started"), 0o644)
		time.Sleep(1500 * time.Millisecond)
		os.WriteFile(mark+".done", []byte("done"), 0o644)
		os.Exit(0)
	case "parent":
		// Start a long-lived grandchild that holds our stdout, then exit.
		gc := exec.Command(os.Args[0])
		gc.Env = append(os.Environ(), childEnv+"=hold")
		gc.Stdout = os.Stdout
		if err := gc.Start(); err != nil {
			os.Exit(99)
		}
		os.WriteFile(os.Getenv("WOWIFY_TEST_MARK"), []byte(strconv.Itoa(gc.Process.Pid)), 0o644)
		fmt.Println("parent output")
		exit, _ := strconv.Atoi(os.Getenv("WOWIFY_TEST_EXIT"))
		os.Exit(exit)
	}
	os.Exit(m.Run())
}

func TestRunnerCapsOutputAndReportsExit(t *testing.T) {
	t.Setenv(childEnv, "flood")
	out, exit, err := NewRunner().Run(context.Background(), os.Args[0])
	if err != nil {
		t.Fatalf("err = %v", err)
	}
	if exit != 3 {
		t.Fatalf("exit = %d, want 3", exit)
	}
	if len(out) != maxOutput {
		t.Fatalf("len(out) = %d, want %d", len(out), maxOutput)
	}
}

func TestRunnerStartFailure(t *testing.T) {
	_, _, err := NewRunner().Run(context.Background(), filepath.Join(t.TempDir(), "nope.exe"))
	if err == nil {
		t.Fatal("expected an error for a program that cannot start")
	}
}

// waitForFile waits for a file to exist and returns its content.
func waitForFile(t *testing.T, p string) string {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		if b, err := os.ReadFile(p); err == nil && len(b) > 0 {
			return string(b)
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("%s never appeared", p)
	return ""
}

// processGone reports whether the process no longer exists, allowing a
// moment for the system to finish tearing it down.
func processGone(pid int) bool {
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		p, err := os.FindProcess(pid)
		if err != nil {
			return true
		}
		waited := make(chan struct{})
		go func() { p.Wait(); close(waited) }()
		select {
		case <-waited:
			return true
		case <-time.After(200 * time.Millisecond):
		}
	}
	return false
}

func TestRunKillsTheProgramWhenTheContextEnds(t *testing.T) {
	mark := filepath.Join(t.TempDir(), "mark")
	t.Setenv(childEnv, "hold")
	t.Setenv("WOWIFY_TEST_MARK", mark)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { waitForFile(t, mark); cancel() }()
	_, _, err := NewRunner().Run(ctx, os.Args[0])
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want canceled", err)
	}
	pid, _ := strconv.Atoi(waitForFile(t, mark))
	if !processGone(pid) {
		t.Fatal("the program was left running")
	}
}

func TestRunToEndLeavesTheProgramRunning(t *testing.T) {
	mark := filepath.Join(t.TempDir(), "mark")
	t.Setenv(childEnv, "finish")
	t.Setenv("WOWIFY_TEST_MARK", mark)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { waitForFile(t, mark); cancel() }()
	_, _, err := NewRunner().RunToEnd(ctx, os.Args[0])
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want canceled", err)
	}
	// The program was not killed: it goes on to write its second marker.
	waitForFile(t, mark+".done")
}

func TestRunDoesNotWaitForWhatTheProgramStarted(t *testing.T) {
	for _, run := range []struct {
		name string
		call func(Runner, context.Context, string) (string, int, error)
	}{
		{"Run", func(r Runner, c context.Context, e string) (string, int, error) { return r.Run(c, e) }},
		{"RunToEnd", func(r Runner, c context.Context, e string) (string, int, error) { return r.RunToEnd(c, e) }},
	} {
		for _, code := range []string{"0", "7"} {
			t.Run(run.name+" exit "+code, func(t *testing.T) {
				mark := filepath.Join(t.TempDir(), "mark")
				t.Setenv(childEnv, "parent")
				t.Setenv("WOWIFY_TEST_MARK", mark)
				t.Setenv("WOWIFY_TEST_EXIT", code)
				t.Cleanup(func() {
					if b, err := os.ReadFile(mark); err == nil {
						if pid, _ := strconv.Atoi(string(b)); pid > 0 {
							if p, err := os.FindProcess(pid); err == nil {
								p.Kill()
							}
						}
					}
				})
				ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
				defer cancel()
				start := time.Now()
				out, exit, err := run.call(NewRunner(), ctx, os.Args[0])
				if err != nil {
					t.Fatalf("err = %v", err)
				}
				if want, _ := strconv.Atoi(code); exit != want {
					t.Fatalf("exit = %d, want %s", exit, code)
				}
				if !strings.Contains(out, "parent output") {
					t.Fatalf("out = %q", out)
				}
				if time.Since(start) > 15*time.Second {
					t.Fatal("Run waited for the grandchild")
				}
			})
		}
	}
}

func TestRunRefusesARelativeProgram(t *testing.T) {
	for _, exe := range []string{"spicetify", "spicetify.exe", `.\spicetify.exe`, `sub\spicetify.exe`} {
		if _, _, err := NewRunner().Run(context.Background(), exe); err == nil {
			t.Errorf("Run accepted %q", exe)
		}
		if _, _, err := NewRunner().RunToEnd(context.Background(), exe); err == nil {
			t.Errorf("RunToEnd accepted %q", exe)
		}
	}
}

func TestVersion(t *testing.T) {
	for _, c := range []struct{ out, want string }{
		{"2.46.7\n", "2.46.7"},
		{"\x1b[1mspicetify v2.46.7 (x)\x1b[0m", "2.46.7"},
	} {
		got, err := Version(context.Background(), &fakeRunner{out: c.out}, "x")
		if err != nil || got != c.want {
			t.Errorf("Version(%q) = %q, %v", c.out, got, err)
		}
	}
	if _, err := Version(context.Background(), &fakeRunner{out: "no number here"}, "x"); err == nil {
		t.Error("expected an error with no version")
	}
	if _, err := Version(context.Background(), &fakeRunner{err: errors.New("boom")}, "x"); err == nil {
		t.Error("expected an error when the program cannot run")
	}
	fr := &fakeRunner{out: "2.46.7"}
	Version(context.Background(), fr, "x")
	if len(fr.args) != 1 || fr.args[0] != "-v" {
		t.Errorf("args = %q", fr.args)
	}
}

func TestUserData(t *testing.T) {
	roaming := t.TempDir()
	t.Setenv("APPDATA", roaming)
	fallback := filepath.Join(roaming, "spicetify")

	t.Run("env wins", func(t *testing.T) {
		t.Setenv("SPICETIFY_CONFIG", `D:\cfg`)
		if got := UserData(context.Background(), &fakeRunner{out: roaming}, "x"); got != `D:\cfg` {
			t.Fatalf("got %q", got)
		}
	})
	t.Run("program output naming a folder", func(t *testing.T) {
		t.Setenv("SPICETIFY_CONFIG", "")
		dir := t.TempDir()
		fr := &fakeRunner{out: "\x1b[32m" + dir + "\x1b[0m\r\n"}
		if got := UserData(context.Background(), fr, "x"); got != dir {
			t.Fatalf("got %q", got)
		}
		if len(fr.args) != 2 || fr.args[0] != "path" || fr.args[1] != "userdata" {
			t.Fatalf("args = %q", fr.args)
		}
	})
	t.Run("output that is not a folder", func(t *testing.T) {
		t.Setenv("SPICETIFY_CONFIG", "")
		if got := UserData(context.Background(), &fakeRunner{out: "warning: something"}, "x"); got != fallback {
			t.Fatalf("got %q", got)
		}
	})
	t.Run("env that is not absolute is ignored", func(t *testing.T) {
		for _, bad := range []string{`cfg`, `.\cfg`, `\\server\share\cfg`, `C:\a\..\b`, `C:\a\`, `\\?\C:\cfg`} {
			t.Setenv("SPICETIFY_CONFIG", bad)
			if got := UserData(context.Background(), &fakeRunner{out: "warning: x"}, "x"); got != fallback {
				t.Errorf("env %q: got %q", bad, got)
			}
		}
	})
	t.Run("program output that is not absolute is ignored", func(t *testing.T) {
		t.Setenv("SPICETIFY_CONFIG", "")
		// a relative name that exists as a folder under the working directory
		for _, bad := range []string{".", "..", `\\localhost\c$`} {
			if got := UserData(context.Background(), &fakeRunner{out: bad}, "x"); got != fallback {
				t.Errorf("output %q: got %q", bad, got)
			}
		}
	})
	t.Run("run failure", func(t *testing.T) {
		t.Setenv("SPICETIFY_CONFIG", "")
		if got := UserData(context.Background(), &fakeRunner{err: errors.New("x")}, "x"); got != fallback {
			t.Fatalf("got %q", got)
		}
	})
}

func TestRealRunnerWithVersionAndUserData(t *testing.T) {
	t.Setenv(childEnv, "version")
	got, err := Version(context.Background(), NewRunner(), os.Args[0])
	if err != nil || got != "2.46.7" {
		t.Fatalf("Version = %q, %v", got, err)
	}
	dir := t.TempDir()
	t.Setenv(childEnv, "userdata")
	t.Setenv("WOWIFY_TEST_USERDATA", dir)
	t.Setenv("SPICETIFY_CONFIG", "")
	if got := UserData(context.Background(), NewRunner(), os.Args[0]); got != dir {
		t.Fatalf("UserData = %q, want %q", got, dir)
	}
}
