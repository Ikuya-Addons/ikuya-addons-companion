package smtc

import (
	"fmt"

	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/media"
	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/protocol"
)

type actionKind int

const (
	actPlay actionKind = iota + 1
	actPause
	actNext
	actPrev
	actSeek
	actShuffle
	actRepeat
)

// Repeat modes, numerically equal to Windows.Media.MediaPlaybackAutoRepeatMode.
const (
	repeatNone  int32 = 0
	repeatTrack int32 = 1
	repeatList  int32 = 2
)

// action is the WinRT call a protocol command maps to.
type action struct {
	Kind    actionKind
	Ticks   int64 // seek target in 100 ns ticks
	Shuffle bool
	Repeat  int32
}

// planCommand maps a protocol command to the session call and its argument.
func planCommand(c protocol.Command) (action, error) {
	switch c.ID {
	case protocol.CmdPlay:
		return action{Kind: actPlay}, nil
	case protocol.CmdPause:
		return action{Kind: actPause}, nil
	case protocol.CmdNext:
		return action{Kind: actNext}, nil
	case protocol.CmdPrev:
		return action{Kind: actPrev}, nil
	case protocol.CmdSeek:
		return action{Kind: actSeek, Ticks: int64(c.Arg) * 10000}, nil
	case protocol.CmdShuffle:
		if c.Arg > 1 {
			return action{}, fmt.Errorf("shuffle argument %d out of range", c.Arg)
		}
		return action{Kind: actShuffle, Shuffle: c.Arg == 1}, nil
	case protocol.CmdRepeat:
		switch c.Arg {
		case 0:
			return action{Kind: actRepeat, Repeat: repeatNone}, nil
		case 1:
			return action{Kind: actRepeat, Repeat: repeatList}, nil
		case 2:
			return action{Kind: actRepeat, Repeat: repeatTrack}, nil
		}
		return action{}, fmt.Errorf("repeat argument %d out of range", c.Arg)
	}
	if c.ID == protocol.CmdSearch || c.ID == protocol.CmdSearchPlay {
		return action{}, fmt.Errorf("%w: the system session cannot search", media.ErrUnsupported)
	}
	return action{}, fmt.Errorf("unknown command id 0x%02x", c.ID)
}
