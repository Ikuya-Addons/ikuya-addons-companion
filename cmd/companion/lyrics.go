package main

import (
	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/config"
	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/lyrics"
	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/media"
)

// openLyricsPlayer is the engine's player: openPlayer's, with the lyrics
// layer in front. Whether lyrics may be looked up on the internet is read from
// the store whenever it matters, so changing it needs no restart.
func openLyricsPlayer(store *config.Store, spot *spotifyLink, acct *spotifyAccount, trace func(string, ...any)) (media.Player, error) {
	p, err := openPlayer(store.Get().PreferredApp, spot, acct)
	if err != nil {
		return nil, err
	}
	return lyrics.Wrap(p, lyrics.Options{
		Online: func() bool { return store.Get().OnlineLyrics },
		Trace:  trace,
	}), nil
}
