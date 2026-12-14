package protocol

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"os"
	"testing"
)

type queueVolumeGolden struct {
	QueueVolume struct {
		StateBoth    []int `json:"stateBoth"`
		StateNeither []int `json:"stateNeither"`
		Commands     []struct {
			Name     string `json:"name"`
			ID       byte   `json:"id"`
			Level    uint32 `json:"level"`
			Op       byte   `json:"op"`
			QueueRev byte   `json:"queueRev"`
			Index    byte   `json:"index"`
			To       byte   `json:"to"`
			Hex      string `json:"hex"`
		} `json:"commands"`
		CommandRejects []string `json:"commandRejects"`
	} `json:"queueVolume"`
}

func loadQueueVolumeGolden(t *testing.T) queueVolumeGolden {
	t.Helper()
	raw, err := os.ReadFile("testdata/golden.json")
	if err != nil {
		t.Fatal(err)
	}
	var g queueVolumeGolden
	if err := json.Unmarshal(raw, &g); err != nil {
		t.Fatal(err)
	}
	if len(g.QueueVolume.Commands) == 0 {
		t.Fatal("golden.json has no queueVolume section")
	}
	return g
}

func TestQueueVolumeConstants(t *testing.T) {
	if CmdVolume != 0x0C || CmdQueueEdit != 0x0D || MaxVolume != 100 {
		t.Fatal("volume or queue-edit ids changed")
	}
	if QueueOpRemove != 1 || QueueOpJump != 2 || QueueOpMove != 3 || QueueOpClear != 4 {
		t.Fatal("queue ops changed")
	}
}

func TestEncodeStateVolumeFlagsGolden(t *testing.T) {
	g := loadQueueVolumeGolden(t).QueueVolume
	s := stateGoldenState(t)
	if got, want := EncodeState(s), toBytes(g.StateNeither); !bytes.Equal(got, want) {
		t.Fatalf("neither flag got % d\nwant % d", got, want)
	}
	s.CanVolume, s.CanQueueEdit = true, true
	if got, want := EncodeState(s), toBytes(g.StateBoth); !bytes.Equal(got, want) {
		t.Fatalf("both flags got % d\nwant % d", got, want)
	}
	// Each flag is written alone, and only when true.
	s.CanQueueEdit = false
	if got := EncodeState(s); len(got) != len(g.StateNeither)+2 || got[len(got)-2] != 0x17 {
		t.Fatalf("canVolume alone: % d", got)
	}
	s.CanVolume, s.CanQueueEdit = false, true
	if got := EncodeState(s); len(got) != len(g.StateNeither)+2 || got[len(got)-2] != 0x18 {
		t.Fatalf("canQueueEdit alone: % d", got)
	}
}

func TestVolumeQueueEditCommandGolden(t *testing.T) {
	g := loadQueueVolumeGolden(t).QueueVolume
	for _, c := range g.Commands {
		want, err := hex.DecodeString(c.Hex)
		if err != nil {
			t.Fatal(err)
		}
		cmd := Command{ID: c.ID}
		if c.ID == CmdVolume {
			cmd.Arg = c.Level
		} else {
			cmd.QueueOp, cmd.QueueRev, cmd.Index, cmd.To = c.Op, c.QueueRev, c.Index, c.To
		}
		if got := EncodeCommand(cmd); !bytes.Equal(got, want) {
			t.Errorf("%s: encode got %x want %x", c.Name, got, want)
		}
		back, err := ParseCommand(want)
		if err != nil || back != cmd {
			t.Errorf("%s: parse got %+v, %v", c.Name, back, err)
		}
	}
	for _, h := range g.CommandRejects {
		raw, err := hex.DecodeString(h)
		if err != nil {
			t.Fatal(err)
		}
		if c, err := ParseCommand(raw); err == nil {
			t.Errorf("%q parsed as %+v, want an error", h, c)
		}
	}
}
