package protocol

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"os"
	"strconv"
	"testing"
)

type slotsGolden struct {
	Constants struct {
		PoolSize     int `json:"poolSize"`
		PrefixBytes  int `json:"prefixBytes"`
		KindFrame    int `json:"kindFrame"`
		KindNoChange int `json:"kindNoChange"`
		KindSession  int `json:"kindSession"`
	} `json:"constants"`
	Bodies []struct {
		Name  string `json:"name"`
		Kind  byte   `json:"kind"`
		Slot  uint16 `json:"slot"`
		Nonce string `json:"nonce"`
		Frame string `json:"frame"`
		Body  string `json:"body"`
	} `json:"bodies"`
}

func loadSlotsGolden(t *testing.T) slotsGolden {
	t.Helper()
	raw, err := os.ReadFile("testdata/golden.json")
	if err != nil {
		t.Fatal(err)
	}
	var g struct {
		Slots slotsGolden `json:"slots"`
	}
	if err := json.Unmarshal(raw, &g); err != nil {
		t.Fatal(err)
	}
	return g.Slots
}

func TestSlotConstantsMatchGolden(t *testing.T) {
	c := loadSlotsGolden(t).Constants
	if c.PoolSize != PoolSize || c.PrefixBytes != SlotPrefixBytes ||
		c.KindFrame != int(SlotKindFrame) || c.KindNoChange != int(SlotKindNoChange) ||
		c.KindSession != int(SlotKindSession) {
		t.Fatalf("constants differ from golden: %+v", c)
	}
}

func TestSlotBodyGolden(t *testing.T) {
	g := loadSlotsGolden(t)
	if len(g.Bodies) < 4 {
		t.Fatalf("only %d golden bodies", len(g.Bodies))
	}
	for _, c := range g.Bodies {
		t.Run(c.Name, func(t *testing.T) {
			n, err := strconv.ParseUint(c.Nonce, 16, 32)
			if err != nil {
				t.Fatal(err)
			}
			frame, err := hex.DecodeString(c.Frame)
			if err != nil {
				t.Fatal(err)
			}
			want, err := hex.DecodeString(c.Body)
			if err != nil {
				t.Fatal(err)
			}
			if got := SlotBody(c.Kind, c.Slot, uint32(n), frame); !bytes.Equal(got, want) {
				t.Fatalf("got %x want %x", got, want)
			}
		})
	}
}
