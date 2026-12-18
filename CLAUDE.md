# Ikuya Addons Companion

A small Windows tray program that bridges the game's sandbox for World of Warcraft addons. Today
it serves WoWify (`Ikuya-Addons/WoWify`, a music player for Spotify and any other Windows media
app inside WoW: Forever); it is built to serve more than one addon. The addon repository sits
beside this one on disk as `../WoWify`; its guide is `../WoWify/CLAUDE.md`. Each guide binds
inside its own repository.

## Names

- Display name: "Ikuya Addons Companion". Short name: `IkuyaAddonCompanion`. Both live in
  `internal/brand/brand.go`, the one place that names the program; do not write them elsewhere.
- Fresh downloads are `IkuyaAddonCompanion.exe`. A copy installed under an older name keeps its
  file name and is updated in place.
- Settings folder: `%APPDATA%\IkuyaAddonCompanion` (settings file, log, the `covers` picture
  folder). An older `%APPDATA%\WoWify` folder is moved there once, by itself.
- Autostart registry value: `IkuyaAddonCompanion` under
  `HKCU\Software\Microsoft\Windows\CurrentVersion\Run`. An older value named `WoWify` is
  replaced once.
- The Spotify login entry in the Windows Credential Manager is still `WoWify/spotify-refresh`.
- Players on the old `wowify-companion.exe` (v0.1.6 or older) cannot update by themselves: they
  download `IkuyaAddonCompanion.exe` once by hand and run it; their settings, autostart and
  Spotify sign-in carry over.

## How the two halves talk

There are exactly two channels, and no input channel of any kind:

- **Pixel strip, addon to companion.** The addon draws a row of coloured cells in the bottom-left
  corner of the game window; the companion reads them from the screen.
- **Slot files, companion to addon.** The companion writes small font files into pre-existing
  placeholders under `Interface\AddOns\WoWify\linkdata`; the addon reads them by measuring text.

Cover art rides on the second channel: the companion writes the cover into one of the
pre-existing image files under `Interface\AddOns\WoWify\art` and names that file in the state
message. The game caches a texture until `/reload`, so a file is written at most once per UI load: it holds
one picture (the playing song's cover) or a sheet of up to 16 (rows of lists, search results and
songs), and an answer names the file and the cell (a game before this change gets the file alone
for rows, and the cell is implied by the row's position).

Protocol constants (message ids, CRC-8, frame layout) live in `internal/protocol` here and in
`addon/WoWify/Link/Protocol.lua` in the WoWify repository, and must stay byte-identical. Both
sides run the same golden test vectors in CI: `internal/protocol/testdata/golden.json` here is
read by the Lua specs of the WoWify repository, which find it at `../companion/...`, so the two
repositories are checked out side by side, and WoWify's CI checks this one out beside itself. A
protocol change is two commits, one in each repository.

## Layout

The Go module is at the root of this repository: module path
`github.com/Ikuya-Addons/ikuya-addons-companion`.

```
cmd/companion/       the program
cmd/linkcheck/
cmd/signsums/        key generation, signing and checking of checksums.txt
internal/            addon, app, applog, art, autostart, brand, capture, config, engine, link,
                     lyrics, media, memtune, protocol, secret, spicetify, spicetifycli,
                     spotifyapi, spotifydirect, tray, ui, update, version, wow
spicetify/           the scripts that run inside Spotify (the extension and the direct adapter,
                     plain JavaScript) and their tests
tools/               release-notes.sh and its test, sync-extension.ps1
.github/workflows/   ci.yml and release.yml
```

## Conventions

- Go 1.26, `GOOS=windows`, `CGO_ENABLED=0`. No native DLL ships with the companion: the only
  non-stdlib native calls are Win32 screen capture (`user32`/`gdi32`) and WinRT for the Windows
  media session, both loaded via `syscall`/`golang.org/x/sys/windows`.
- The companion only ever reads pixels from the WoW window region and writes files under its own
  AddOns folders and `%APPDATA%\IkuyaAddonCompanion`.
- The default log holds rare events only (start, stop, link, errors). Per-request diagnostic
  lines are opt-in (`-trace`).
- The settings window is a WebView2 page served from embedded assets. It opens no local port and
  loads nothing remote. No DLL ships.
- The companion opens two listeners and no others, both on `127.0.0.1` only. The optional
  Spicetify link is origin-checked, paired, and off until the user turns it on. The Spotify
  sign-in listener (port 47620) is open only while the user is signing in: it accepts the one
  reply that carries that attempt's one-time code, then closes, and closes by itself after
  five minutes.
- `spicetify/wowify.js` (the extension) and `spicetify/wowify-direct.js` (the direct adapter)
  are the sources; the companion embeds copies that `tools/sync-extension.ps1` refreshes and Go
  tests compare. Run it after editing a script.
- The companion reaches Spotify in one of three modes, picked by the player on the Spotify
  page, never more than one at a time: Native (the direct connection, the default, which does
  nothing until the player clicks Connect once), Spicetify (the extension) and Spotify Dev App
  (the player's own Spotify account). Whatever belongs to the other two modes is off: no
  listener, no `spicetify.exe`, no request to Spotify. The Windows media session works in
  every mode.
- The direct Spotify connection (Native mode, off until the player clicks Connect): the companion
  starts the player's own Spotify desktop app by its full path with fixed arguments and two
  private pipes it created, and runs its two embedded scripts in Spotify's page through those
  pipes. It opens no port for this and connects to none, so no other program can use the
  connection. It closes Spotify only to start it again this way (when the companion starts, on
  the player's Reopen click, or under the automatic-reopen setting while nothing is playing). A
  Spotify it started closes when the connection ends: when the companion quits, when a start
  fails, or when the player turns the connection off or picks another mode, which asks first
  while it is connected (as does a companion update). When the player picks another mode while
  it is connected, the companion starts Spotify once more the ordinary way, with no arguments
  and no pipes. The scripts change no Spotify file. The player's Spotify login stays inside
  Spotify's page: it is never given to the extension, the companion, a file or the log.
  Protocol traffic is logged only under `-trace`, and never message bodies.

## Write locations

Exactly:

- The game's `Interface\AddOns\WoWify` and `Interface\AddOns\WoWify_FullPlayer`. The Full Player
  comes with the WoWify addon: one download, one version, one row ("WoWify addon") on the
  Updates page. The companion writes both folders on the same click (the row's button or
  `Update all`) or under the row's own switch, whoever put the folders there. It never deletes
  the Full Player on its own. There is no Full Player row, no separate install and no Remove.
- `%APPDATA%\IkuyaAddonCompanion`. An older `%APPDATA%\WoWify` is moved there once, by itself.
- The registry value `IkuyaAddonCompanion` under
  `HKCU\Software\Microsoft\Windows\CurrentVersion\Run` (an older value named `WoWify` is
  replaced once). These two are the only registry writes.
- During an update, the companion's own exe and a `.old` copy beside it.
- When the user installs the optional Spicetify extension, also the one file `wowify.js` in
  Spicetify's `Extensions` folder.
- When the user connects a Spotify account, also one entry in the Windows Credential Manager
  (`WoWify/spotify-refresh`), which holds the login and is deleted on disconnect. The login is
  never written to a file, the log, the settings window or the game.
- When the user installs, updates or removes Spicetify from the companion, also Spicetify's own
  two folders (`%LOCALAPPDATA%\spicetify` and its user data folder, normally
  `%APPDATA%\spicetify`).

## Spicetify

The companion runs `spicetify.exe` by its full path with fixed arguments and no shell. It
changes something only on the user's click or under the automatic-update setting (off by
default). To show what is installed it also asks an installed Spicetify for its version and
its extension list, only in Spicetify mode: once when the companion starts, after one of
its own jobs, when Spicetify's files changed, or when the Spotify page is shown, never on
a timer. Spicetify, not the companion, changes the Spotify app's files. Nothing the
user typed is ever passed to it, and its output is shown in the window, never logged. A
Spicetify release is unpacked only after its SHA-256 matches the one GitHub publishes for it.
The companion does not change `PATH`.

## Network use

The companion's own code makes no network request other than anonymous HTTPS to GitHub for
release lookup and download: its own releases (`Ikuya-Addons/ikuya-addons-companion`); the WoWify addon's
releases (`Ikuya-Addons/WoWify`); the latest `spicetify/cli` release, looked up only in
Spicetify mode, while a Spicetify is installed or the Spotify page is shown; and, when the user
installs or updates Spicetify from the companion, the `spicetify/cli` and
`spicetify/marketplace` downloads plus the one `color.ini` file of Marketplace's placeholder
theme from `raw.githubusercontent.com`. And, only while the user has turned on online lyrics
(off by default), anonymous HTTPS to `lrclib.net` to look up the playing song's lyrics by
title, artist, album and length. Once the user has connected a Spotify account (off until they
do, with their own Spotify app's Client ID; no client secret exists), also HTTPS to
`accounts.spotify.com` and `api.spotify.com` as that user, and to Spotify's image hosts for
covers without the login. Nothing is asked of Spotify while the game is not linked, or
while another mode than Spotify Dev App is picked.

## Release contract

- Tag `vX.Y.Z` (three numbers). Assets: `IkuyaAddonCompanion.exe`,
  `wowify-spicetify-X.Y.Z.zip`, `checksums.txt` (`<sha256>  <name>` lines) and
  `checksums.txt.sig` (its Ed25519 signature; the companion installs nothing from a release
  without a valid one).
- The release build sets `version.Version`, `update.Repo`, `update.AddonRepo` and
  `update.SigningKey` with `-X`. The companion looks for its own releases in `update.Repo`
  (`Ikuya-Addons/ikuya-addons-companion`) and for the WoWify addon's in `update.AddonRepo`
  (`Ikuya-Addons/WoWify`).
- The addon release contract belongs to the WoWify repository: tag `vA.B.C`, asset
  `WoWify-A.B.C.zip` with two top-level folders (`WoWify/` and `WoWify_FullPlayer/`),
  `checksums.txt` and `checksums.txt.sig`. The companion and the addons have separate,
  unrelated version numbers; there is no notice that one is older or newer than the other.
- The Updates page has two rows: the companion and the WoWify addon. Each has its own button
  and its own automatic-update switch (off by default); `Update all` runs both. The companion
  replaces the addon only on the player's click on its button (or `Update all`) or under its
  own switch; a companion-only update leaves the installed addon alone.
- One key signs both repositories' releases: the secret `COMPANION_SIGNING_KEY` is set in both and
  must never change, and must never be written down or shown. Companions already installed
  accept only releases signed with it.

## Commands

Run from the root of this repository:

```
go vet ./... && go test ./...
golangci-lint run ./...
node --test "spicetify/*.test.js"
powershell -NoProfile -File tools/sync-extension.ps1
go build -ldflags "-s -w -H=windowsgui" -o dist/IkuyaAddonCompanion.exe ./cmd/companion
```

`go test ./...` takes about a minute. The last command is a local build; release builds are made
by the release workflow.

## Releasing

A release is one tag on `main`, nothing else: the tag `vX.Y.Z` starts the release workflow,
which tests, builds, signs and publishes the GitHub release (the exe, the Spicetify archive and
the signed checksums, with a changelog written from the commit subjects since the previous
tag). Installed companions find it by themselves.

```
git switch main && git pull
git tag v0.2.0          # the next number; three numbers, with the leading v
git push origin v0.2.0  # this one tag only: never --tags, --mirror or other refs
```

- Tag only a commit that is on `origin/main`, after the checks under Commands pass on your
  machine. The checks do not run on every push: the release workflow runs them first and
  publishes nothing unless they pass (they also run on pull requests, and by hand from the
  Actions tab). Pick the next number up from
  `git tag --list 'v*' --sort=-v:refname | head -1`; a tag that is not `vX.Y.Z` is refused.
- Nothing in the tree is edited for a release: the build stamps the version into the exe.
- Commit subjects become the changelog, one bullet each: write them as plain sentences a player
  can read.
- The release is created as a draft and published only after every file uploaded, so a failed
  run publishes nothing. Fix the cause on `main`, then move the tag to the fixed commit
  (`git push origin :refs/tags/vX.Y.Z`, tag again, push it). Never move the tag of a release
  that was published: release the next number instead.
- If the addon needs a new companion, release the companion first and say so in the addon's
  notes.

## Account safety (non-negotiable)

The companion must stay in the "peripheral and overlay" category that streaming software, voice
overlays and other companion apps occupy. Any change that crosses one of these lines is rejected
regardless of what it enables:

- Never inject code into, attach a debugger to, or open a handle to the WoW process beyond what
  `PrintWindow`/`BitBlt` on its window needs. These rules are about the game. The only program
  WoWify ever scripts is the player's own Spotify app, at their request (the Spicetify
  extension, or the direct connection's private pipes); that never touches the game.
- Never read or write WoW process memory, hook game functions, or touch Blizzard DLLs or files
  outside WoWify's own two AddOns folders (`Interface\AddOns\WoWify`, `Interface\AddOns\WoWify_FullPlayer`).
- Never send keyboard or mouse input to the game, and never type into chat.
- Do not add a virtual input device of any kind. Users should never need a driver.
- Never use captured pixels for anything but decoding the addon's own strip (no OCR of game
  state, no bot logic, no automation triggers).
- No multi-client broadcasting of any input, ever.
- Write only to the locations listed under Write locations. The registry value is the only
  registry write. Running `spicetify.exe` changes the Spotify app only, never
  the game. Network use is anonymous HTTPS to GitHub; when the user opts in to online
  lyrics, to `lrclib.net`; and when the user connects their Spotify account, to Spotify as that
  user; nothing else.

## What not to do

- Do not add an input channel of any kind.
- Do not create files in the game's AddOns folder directly; the addon's files come from the
  WoWify repository.
