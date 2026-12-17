package smtc

import (
	"errors"
	"testing"

	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/media"
	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/protocol"
)

func TestPlanCommand(t *testing.T) {
	cases := []struct {
		name string
		c    protocol.Command
		want action
	}{
		{"play", protocol.Command{ID: protocol.CmdPlay}, action{Kind: actPlay}},
		{"pause", protocol.Command{ID: protocol.CmdPause}, action{Kind: actPause}},
		{"next", protocol.Command{ID: protocol.CmdNext}, action{Kind: actNext}},
		{"prev", protocol.Command{ID: protocol.CmdPrev}, action{Kind: actPrev}},
		{"seek", protocol.Command{ID: protocol.CmdSeek, Arg: 30000}, action{Kind: actSeek, Ticks: 300_000_000}},
		{"seek max", protocol.Command{ID: protocol.CmdSeek, Arg: 0xFFFFFFFF}, action{Kind: actSeek, Ticks: 0xFFFFFFFF * 10000}},
		{"shuffle off", protocol.Command{ID: protocol.CmdShuffle, Arg: 0}, action{Kind: actShuffle, Shuffle: false}},
		{"shuffle on", protocol.Command{ID: protocol.CmdShuffle, Arg: 1}, action{Kind: actShuffle, Shuffle: true}},
		{"repeat off", protocol.Command{ID: protocol.CmdRepeat, Arg: 0}, action{Kind: actRepeat, Repeat: repeatNone}},
		{"repeat all", protocol.Command{ID: protocol.CmdRepeat, Arg: 1}, action{Kind: actRepeat, Repeat: repeatList}},
		{"repeat one", protocol.Command{ID: protocol.CmdRepeat, Arg: 2}, action{Kind: actRepeat, Repeat: repeatTrack}},
	}
	for _, tc := range cases {
		got, err := planCommand(tc.c)
		if err != nil {
			t.Errorf("%s: %v", tc.name, err)
			continue
		}
		if got != tc.want {
			t.Errorf("%s: got %+v, want %+v", tc.name, got, tc.want)
		}
	}
}

func TestPlanCommandRejects(t *testing.T) {
	bad := []protocol.Command{
		{ID: 0x00},
		{ID: 0x7F},
		{ID: protocol.CmdRepeat, Arg: 3},
		{ID: protocol.CmdShuffle, Arg: 2},
	}
	for _, c := range bad {
		if _, err := planCommand(c); err == nil {
			t.Errorf("%+v: want error", c)
		}
	}
}

func TestPlanCommandRefusesSearchAsUnsupported(t *testing.T) {
	for _, c := range []protocol.Command{
		{ID: protocol.CmdSearch, SearchOp: protocol.SearchOpQuery, Text: "x"},
		{ID: protocol.CmdSearchPlay, SearchRev: 1, Action: protocol.SearchActPlay},
	} {
		if _, err := planCommand(c); !errors.Is(err, media.ErrUnsupported) {
			t.Errorf("%#x: %v", c.ID, err)
		}
	}
}
