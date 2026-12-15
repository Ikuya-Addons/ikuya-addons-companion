package spicetifycli

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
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
	case "sleep":
		time.Sleep(1 * time.Second)
		os.Exit(0)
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

func TestRunnerAbandonsOnCancel(t *testing.T) {
	t.Setenv(childEnv, "sleep")
	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, _, err := NewRunner().Run(ctx, os.Args[0])
	if err == nil || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v, want deadline exceeded", err)
	}
	if time.Since(start) > 2*time.Second {
		t.Fatal("Run kept waiting after the context ended")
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
