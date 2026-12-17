# Ikuya Addons Companion

A small program that runs in the Windows tray and lets World of Warcraft addons talk to the
outside. Today it serves [WoWify](https://github.com/Ikuya-Addons/WoWify), a music player inside
World of Warcraft: Forever. The in-game side, with screenshots and the list of commands, is in
that repository. The companion is built to serve more than one addon; WoWify is the first.

**Not affiliated with Spotify or Blizzard Entertainment.**

## Contents

- [Download and first start](#download-and-first-start)
- [Why there is a companion](#why-there-is-a-companion)
- [Is it safe for my account?](#is-it-safe-for-my-account)
- [Spotify connections](#spotify-connections)
- [Updates](#updates)
- [Privacy](#privacy)
- [Coming from wowify-companion.exe](#coming-from-wowify-companionexe)
- [Building from source](#building-from-source)
- [Third-party notices](#third-party-notices)
- [Licence](#licence)

## Download and first start

1. Download `IkuyaAddonCompanion.exe` from the
   [latest release](https://github.com/Ikuya-Addons/ikuya-addons-companion/releases/latest) and start it.
2. The first time, it opens a setup window and finds your game folder. Press `Install addon`.
   If you would rather copy the addon into the game's `Interface\AddOns` folder yourself,
   choose `I will install it myself` and the companion waits for it.
3. Start the game. The companion and the addon find each other; you do not have to do
   anything.

After setup the companion lives in the tray. Click its icon to open the window again.

You need World of Warcraft: Forever on Windows 10 or 11. The companion's window needs the
Microsoft Edge WebView2 Runtime, which Windows 10 and 11 normally already have. The link to the
game works without it.

## Why there is a companion

A World of Warcraft addon cannot reach outside the game. It has no internet access, cannot see
other programs, and cannot read or write files while you play. On its own it cannot know what
Spotify is playing.

The companion sits in the tray and passes that information across. While the game is closed it
does nothing and uses almost no memory or processor time.

## Is it safe for my account?

The companion works the way streaming software and voice-chat overlays do: from outside the
game. It:

- never reads or changes the game's memory, and never injects anything into the game;
- never sends keystrokes, mouse clicks or chat messages to the game;
- installs no driver and no virtual controller;
- only looks at a small strip of pixels in the corner of the game window, which the addon
  draws for it, and only writes files inside WoWify's own addon folders.

## Spotify connections

The window's Spotify page has one dropdown, "How WoWify connects", with three choices. Only the
one you pick is used. Picking another turns the first off and removes nothing.

- **Native** (the default). Nothing to install and no sign-in. Press Connect once. The
  companion then starts Spotify itself, and restarts a Spotify that is already open. A Spotify
  opened this way closes when the companion closes. No Spotify file is changed, but this
  controls the Spotify app in a way Spotify's terms do not allow.
- **Spicetify.** For people who use [Spicetify](https://spicetify.app) or want to. The page can
  install Spicetify and the WoWify extension, and remove them again. Spicetify modifies the
  Spotify app, which Spotify's terms do not allow.
- **Spotify Dev App.** For Spotify Premium. You register a small app of your own with Spotify
  (the page walks you through it, about five minutes) and sign in. The Spotify app is left
  alone. It has fewer features: no queue editing, and lyrics only when online lyrics are on.

None of the three is required, and which one you use is up to you. Without one, the Windows
media controls still give the song's title and play, pause and skip in any music app.

The full description, including how to set up Spicetify mode, is in the
[WoWify README](https://github.com/Ikuya-Addons/WoWify#spotify-extras-optional). The scripts that
run inside Spotify are in [`spicetify/`](spicetify/README.md), with what they send and where.

## Updates

The companion checks for an update when it starts and then once a day. Each check is one
anonymous request to GitHub. You can also check from the Updates page.

The Updates page has two rows: the companion and the WoWify addon. A row shows what is installed
and whether a newer version is out. It has its own button (`Install` or `Update`) and its own
switch that lets that part update by itself. Both switches are off by default. `Update all`
runs every part that has an update, one after another, and stops at the first one that fails.

The companion looks for its own releases in `Ikuya-Addons/ikuya-addons-companion` and for the addon's in
`Ikuya-Addons/WoWify`. The two have their own version numbers, which have nothing to do with
each other. Nothing is installed from a release unless its signed `checksums.txt` is valid.

The companion changes the addon only when you press its button or when its switch is on. An
addon updates by itself only while the game is closed. The companion's own update also waits
until nothing is playing.

## Privacy

The companion has no accounts and collects nothing. These are all the places it can contact:

- **GitHub**, always: to look for and download updates of the companion and the addon, without
  signing in. If you install or update Spicetify from the companion, its files come from GitHub
  too.
- **lrclib.net**, only while **Online lyrics** is on (off by default): when Spotify has no
  lyrics for a song, the companion looks it up there, sending the song's title, artist, album
  and length.
- **Spotify**, only in **Spotify Dev App** mode, after you connect your account: the companion
  talks to Spotify as you and fetches cover pictures from Spotify. The sign-in is kept in the
  Windows Credential Manager and removed when you disconnect.

Nothing else is contacted. The Native and Spicetify connections are links between two programs
on your own PC and are off unless you turn them on.

The companion keeps a small settings file and a log on your own PC, under
`%APPDATA%\IkuyaAddonCompanion`. When it shows pictures from Spotify, in any of the three
modes, it also keeps a folder there (`covers`, never more than 24 MB) of playlist, album and
song pictures so they show sooner next time. The pictures used least recently are deleted when
the folder is full, and a picture not used for 30 days is deleted too. **Keep pictures on this
PC** in the companion's settings turns this off and deletes the folder.

## Coming from wowify-companion.exe

Older versions were called `wowify-companion.exe`. Version 0.1.6 and older cannot update
themselves to this program. Download `IkuyaAddonCompanion.exe` once, by hand, and start it.
Your settings, autostart and Spotify sign-in carry over: an older `%APPDATA%\WoWify` folder is
moved to `%APPDATA%\IkuyaAddonCompanion` once, by itself, and an older autostart value named
`WoWify` is replaced once. A copy installed under an older name keeps its file name and is
updated in place.

## Building from source

You need Go 1.26. The program is Windows only and uses no cgo and no DLL. From the root of this
repository:

```
go build -ldflags "-s -w -H=windowsgui" -o dist/IkuyaAddonCompanion.exe ./cmd/companion
go vet ./... && go test ./...
golangci-lint run ./...
node --test "spicetify/*.test.js"
```

The scripts in `spicetify/` are the sources; the program embeds copies. After editing one, run
`powershell -NoProfile -File tools/sync-extension.ps1`, and the Go tests compare the copies.

A release build also sets `version.Version`, `update.Repo`, `update.AddonRepo` and
`update.SigningKey` with `-X`. That is done by the release workflow, not by hand.

The Lua specs of the WoWify repository read the protocol test vectors from
`internal/protocol/testdata/golden.json` here, so the two repositories are checked out side by
side when those are run.

## Third-party notices

The background effect in the companion window is adapted from the NoiseField component by
BAGHERIFarzad (fb-components), used under the MIT licence.

## Licence

The companion is under the same terms as WoWify: free for your own use, and you may not sell it
or redistribute it, changed or unchanged. The full terms are in the [LICENSE](LICENSE) file.
