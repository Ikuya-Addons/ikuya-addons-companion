package protocol

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"os"
	"testing"
)

type commandGolden struct {
	Commands []struct {
		Name string `json:"name"`
		ID   byte   `json:"id"`
		Arg  uint32 `json:"arg"`
		Hex  string `json:"hex"`
	} `json:"commands"`
	CommandRejects []string `json:"commandRejects"`
}

func loadCommandGolden(t *testing.T) commandGolden {
	t.Helper()
	raw, err := os.ReadFile("testdata/golden.json")
	if err != nil {
		t.Fatal(err)
	}
	var g commandGolden
	if err := json.Unmarshal(raw, &g); err != nil {
		t.Fatal(err)
	}
	if len(g.Commands) == 0 || len(g.CommandRejects) == 0 {
		t.Fatal("golden.json has no commands section")
	}
	return g
}

func TestCommandGolden(t *testing.T) {
	for _, c := range loadCommandGolden(t).Commands {
		want, err := hex.DecodeString(c.Hex)
		if err != nil {
			t.Fatal(err)
		}
		cmd := Command{ID: c.ID, Arg: c.Arg}
		if got := EncodeCommand(cmd); !bytes.Equal(got, want) {
			t.Errorf("%s: encode got %x want %x", c.Name, got, want)
		}
		back, err := ParseCommand(want)
		if err != nil {
			t.Errorf("%s: parse: %v", c.Name, err)
		} else if back != cmd {
			t.Errorf("%s: round trip got %+v want %+v", c.Name, back, cmd)
		}
	}
}

func TestCommandRejects(t *testing.T) {
	for _, h := range loadCommandGolden(t).CommandRejects {
		raw, err := hex.DecodeString(h)
		if err != nil {
			t.Fatal(err)
		}
		if c, err := ParseCommand(raw); err == nil {
			t.Errorf("%q parsed as %+v, want an error", h, c)
		}
	}
}

func TestCommandConstants(t *testing.T) {
	want := []byte{CmdPlay, CmdPause, CmdNext, CmdPrev, CmdSeek, CmdShuffle, CmdRepeat, CmdLike}
	for i, v := range want {
		if v != byte(i+1) {
			t.Errorf("command %d has id %d", i+1, v)
		}
	}
}
