# WoWify for Spicetify

An optional extension for the Spotify desktop app. WoWify works with Spotify without it, by
reading what Windows knows about the playing track. This extension adds what Windows does
not offer: liking the current track from the game, a list of the upcoming queue and editing it,
Spotify's volume, browsing and starting your playlists and albums, and searching Spotify.

Spicetify modifies the Spotify app, which Spotify's terms do not allow. If you would rather
not do that and you have Spotify Premium, the WoWify app can connect to your Spotify account
instead: open its Spotify page and pick "Spotify Dev App". That gives the same
features except lyrics from Spotify and removing songs from the queue.

## What it sends, and where

It sends only to `ws://127.0.0.1` (ports 47611 to 47615), that is, to the WoWify companion on
the same PC. Its only other network requests are the cover picture read, the search and the lyrics described below,
all to Spotify itself. It sends:

- the current track's title, artists and album, whether it is playing, its length and position,
  shuffle, repeat, and whether it is liked;
- the next 20 queued tracks (title, artist, length, and the song's Spotify address, so the game
  can name a song it wants to edit);
- Spotify's volume, 0 to 100;
- your library: the names of your playlists and saved albums (with the first artist of each
  album), how many songs each playlist holds, your five most recently played playlists and
  albums, and Liked Songs. At most 300 entries. It is read again every minute and sent again
  when a playlist or album is added, removed or renamed;
- the address of the playing track, and of each song in a page of songs (local files, episodes
  and adverts have none);
- on request, one page (up to 50) of songs, with title, artist and length, of a playlist, album
  or Liked Songs that it listed;
- on request, a small 128 by 128 picture of a playlist's cover, so the game can show it;
- when you search from the game, the matching songs, artists, albums and playlists (names, first
  artist or owner, song length and Spotify address, at most 25 rows), and for an artist you open,
  their top songs, their albums, singles, compilations and the releases they appear on, and
  related artists (at most 53 rows). It does not search unless you do from the game. The text you typed
  is looked up through Spotify's own search, Spotify's client asking Spotify as it does for your
  library, and is used for that one request and kept nowhere. Covers of results are read like
  playlist covers;
- while the Lyrics tab is open in the game, the lyrics of the playing song (the lines and, when
  Spotify has them, their times), read through Spotify's own client like the rest and kept nowhere.

To make that picture it reads the playlist's cover from Spotify's own image servers (addresses
ending in `.scdn.co` or `.spotifycdn.com`), the same pictures Spotify itself shows. It reads
nothing from anywhere else, and only for playlists or search results it has listed. The lists
only say whether there is a cover; the picture's address is never sent to the companion.

The companion can ask it for exactly eighteen things: play, pause, next, previous, seek, shuffle,
repeat and like (eight); read a page of songs of a playlist or album; start a playlist or album
(from the top or from a chosen song), listed in your library or found by a search from the game;
`cover` (the small picture of a listed playlist or of a search result); `search` (look up the text
you typed in the game) and `artist` (an artist's top songs, releases and related artists); `playTrack` and `queueTrack` (start one track and move into it, or add it to the
queue); `setVolume` (set Spotify's volume); `lyrics` (the lyrics of one song); and `queueEdit` (remove a queued song, play it now,
move it up or down, or clear the songs you queued yourself). `playTrack` is answered at once and
finished in the background; a newer one replaces an older one still running. The companion asks
for `playTrack` and `queueTrack` only in a Listen Along session you joined or are hosting. Volume
and queue edits happen only when you ask from the game, and a queue edit is refused unless the
song at that position is still the one the game showed. Songs, playlists and albums are read or
started only by a well-formed Spotify address. Nothing else is run. The file is one short script you can read in full: `wowify.js`.

The pairing token is kept in Spotify's local storage, which other Spicetify extensions can read.
They can already read and control your playback directly, so it gives them nothing new.

## Install from the companion

The companion's **Spotify** page, with Spicetify picked, can install Spicetify itself, add this extension, apply it to
Spotify again after a Spotify update, keep Spicetify up to date, and remove it. Nothing below
is needed then.

## Install by hand

1. Copy `wowify.js` into Spicetify's `Extensions` folder (`%APPDATA%\spicetify\Extensions`).
2. Run `spicetify config extensions wowify.js`
3. Run `spicetify apply`

## Pair

1. In the WoWify companion window, switch on the Spotify section. It shows a six-character code.
2. In Spotify, open your profile menu and choose WoWify.
3. Type the code and press Pair. The status line says Connected.

You pair once. The extension reconnects by itself whenever Spotify or the companion restarts.
"Forget pairing" in the dialog (or in the companion window) removes the pairing.

## Remove

The Spotify page does this in one click when the companion can run Spicetify. By hand:

1. Run `spicetify config extensions wowify.js-`
2. Run `spicetify apply`
3. Delete `wowify.js` from the `Extensions` folder.

## Without Spicetify: the direct connection

The companion can also run this same extension in an unmodified Spotify, with **Native** picked on its
Spotify page. Nothing is installed and no Spotify file is changed. The companion starts
Spotify itself with two private pipes that only the companion holds, and through them runs two
scripts in Spotify's page: `wowify-direct.js`, then `wowify.js`.

`wowify-direct.js` is a second short script you can read in full. It does three things:

- It finds Spotify's own player, library and playlist services in the page, the ones Spotify's
  own screens use.
- It hands `wowify.js` the few functions it needs from them, under the names Spicetify uses.
- It carries the messages above between `wowify.js` and the companion over the pipes, in place
  of the local WebSocket. There is no port and no pairing code on this path, because no other
  program can reach the pipes.

What it sends and does is the same list as above. Your Spotify login stays inside Spotify: the
script adds it to requests for Spotify's own servers (lyrics) and gives it to nothing else, not
to `wowify.js` and not to the companion. Search and artist lookups go through Spotify's own
search, as when you type in Spotify's search box.

Things to know: Spotify opened this way closes when the companion closes, a Spotify that was
opened another way is restarted, and this controls the Spotify app in a way Spotify's terms do
not allow, like Spicetify does. It is optional and does nothing until you press Connect.
