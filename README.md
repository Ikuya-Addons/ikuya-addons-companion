# Ikuya Addons Companion

A small program that sits in the Windows tray and connects World of Warcraft addons to things
outside the game.

Right now it powers [WoWify](https://github.com/Ikuya-Addons/WoWify), a music player inside
World of Warcraft: Forever. The WoWify page has the screenshots, the in-game commands and
everything about the player itself. This page is about the tray program.

**Not affiliated with Spotify or Blizzard Entertainment.**

## Contents

- [Setting it up](#setting-it-up)
- [Why is there a second program?](#why-is-there-a-second-program)
- [Is it safe for my account?](#is-it-safe-for-my-account)
- [Connecting Spotify](#connecting-spotify)
- [Updates](#updates)
- [Privacy](#privacy)
- [For developers](#for-developers)
- [Credits and licence](#credits-and-licence)

## Setting it up

You need World of Warcraft: Forever on Windows 10 or 11.

1. Download `IkuyaAddonCompanion.exe` from the
   [latest release](https://github.com/Ikuya-Addons/ikuya-addons-companion/releases/latest) and start it.
2. It finds your game folder. Press `Install addon`.
3. Start the game and type `/wowify`.

That is all. The companion and the addon find each other by themselves. After setup the
companion lives in the tray; click its icon to open its window again.

If you would rather copy the addon into `Interface\AddOns` yourself, choose
`I will install it myself` in step 2.

If the window does not open, you may be missing the Microsoft Edge WebView2 Runtime, which
Windows 10 and 11 normally already have. The player in game works without it.

## Why is there a second program?

A World of Warcraft addon cannot reach outside the game. It has no internet access and cannot
see other programs, so on its own it cannot know what Spotify is playing.

The companion sits in the tray and passes that information to the addon. While the game is
closed it does nothing.

## Is it safe for my account?

The companion works from outside the game, the way streaming software and voice-chat overlays
do. It:

- never reads or changes the game's memory, and never injects anything into the game;
- never sends keystrokes, mouse clicks or chat messages to the game;
- installs no driver and no virtual controller;
- only looks at a small strip of pixels in the corner of the game window, which the addon
  draws for it, and only writes files inside WoWify's own addon folders.

## Connecting Spotify

Without a connection, WoWify still shows the song title and can play, pause and skip in any
music app. Lyrics, the queue, playlists, search and listen along need a connection to Spotify.
You pick one on the window's Spotify page. There are three, and you can switch at any time.

- **Native** (the default). Nothing to install and no sign-in. Press Connect once. From then on
  the companion starts Spotify for you, and Spotify closes when the companion closes.
- **Spicetify.** For people who use [Spicetify](https://spicetify.app) or want to. The
  companion can install it for you, and remove it again. After it is installed, open your
  profile menu in Spotify, choose WoWify, and type the code the companion shows. You do this
  once.
- **Spotify Dev App.** For Spotify Premium. You register a small app of your own with Spotify
  (the page walks you through it, about five minutes) and sign in. It leaves the Spotify app
  alone, but does less: you cannot edit the queue, and lyrics only show with Online lyrics
  turned on.

A word of honesty: Native controls the Spotify app, and Spicetify modifies it. Spotify's terms
do not allow either. Spotify Dev App is the one that stays inside Spotify's rules. Which you
use is up to you.

## Updates

The companion looks for updates when it starts and once a day. Its Updates page shows two
rows, one for the companion and one for the addon, each with its own `Update` button.

- Nothing updates by itself unless you turn on the switch on its row. Both are off to begin
  with.
- With the switch on, the addon updates only while the game is closed, and the companion only
  while nothing is playing.
- Every download is checked against a signature before it is installed. A file that does not
  match is thrown away.

## Privacy

The companion has no accounts and collects nothing. It can contact only these:

- **GitHub**, to look for and download updates. No sign-in. If you install Spicetify from the
  companion, its files come from GitHub too.
- **lrclib.net**, only if you turn on **Online lyrics** (off by default). When Spotify has no
  lyrics for a song, the companion looks them up there by the song's title, artist, album and
  length.
- **Spotify**, only with **Spotify Dev App**, after you sign in. The sign-in is kept in the
  Windows Credential Manager and removed when you disconnect.

Native and Spicetify are connections between two programs on your own PC. With Spicetify, the
WoWify extension reads what is playing, your queue and your playlists so the game can show
them, and sends them only to the companion. What it sends is listed in
[`spicetify/`](spicetify/README.md).

On your PC the companion keeps its settings, a log, and a folder of cover pictures (at most
24 MB) so they show sooner next time. They are in `%APPDATA%\IkuyaAddonCompanion`. **Keep
pictures on this PC** in the settings turns the picture folder off and deletes it.

## For developers

Players can skip this part. The program is Windows only and needs Go 1.26 to build:

```
go build -ldflags "-s -w -H=windowsgui" -o dist/IkuyaAddonCompanion.exe ./cmd/companion
go vet ./... && go test ./...
```

The rest of what a contributor needs is in [CLAUDE.md](CLAUDE.md).

## Credits and licence

The companion is free for your own use. You may not sell it or redistribute it, changed or
unchanged. The full terms are in [LICENSE](LICENSE).

The background effect in the companion window is adapted from the NoiseField component by
BAGHERIFarzad (fb-components), used under the MIT licence.
