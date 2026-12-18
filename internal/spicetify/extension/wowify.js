// WoWify for Spicetify: the optional Spotify side of WoWify.
//
// WoWify shows your music inside World of Warcraft: Forever. For Spotify the
// companion app can read the Windows media session, which works without this
// file. This extension adds what Windows does not expose: liking the current
// track, listing the upcoming queue and editing it, setting Spotify's volume,
// browsing and starting your playlists and albums, and searching Spotify.
//
// What it does
//   - Connects to the WoWify companion on this PC, only to ws://127.0.0.1:<port>
//     (ports 47611 to 47615). Its only other network requests are reading
//     playlist covers and searching Spotify, below.
//   - Sends the current track (title, artists, album), play state, position,
//     shuffle, repeat, whether it is liked, and the next 20 queued tracks
//     (title, artist, length), and the address of the playing track and of
//     each song in a page of songs.
//   - Sends the names of your playlists and albums, how many songs the
//     playlists hold, whether a playlist has a cover picture, and, when asked,
//     a page of songs of one of them or a small copy of a playlist's cover.
//   - Reads playlist cover pictures from Spotify's own image servers (hosts
//     ending in .scdn.co or .spotifycdn.com) and nowhere else, only for
//     playlists it has listed, and shrinks them to 128 x 128 pixels.
//   - Searches Spotify only when you search from the game: the text you typed
//     there is looked up through Spotify's own search (Spotify's client asking
//     Spotify, as it does for your library), and the matching songs, artists,
//     albums and playlists (names, first artist or owner, song length, and
//     their Spotify addresses) are sent back, at most 25 rows. The same goes for
//     opening an artist: their top songs, their albums, singles, compilations
//     and the releases they appear on, and related artists, at most 53 rows.
//     The text is used for that one request and kept nowhere. Covers of the results are read like
//     playlist covers, from Spotify's image servers only.
//   - Sends Spotify's volume (0 to 100) and the address of each upcoming
//     queued song, so the game can show the volume and name a song to edit.
//   - Runs exactly seventeen commands the companion can ask for: play, pause,
//     next, prev, seek, shuffle, repeat, like, tracks (read a page of songs
//     of a playlist or album the game was shown; each song also carries the
//     identity of its album picture, never the picture's address), playList (start such a
//     playlist or album), cover (the picture of a listed playlist or of a
//     search result), search (look up what you typed in the game), artist
//     (an artist's top songs, releases and related artists), playTrack (start one
//     track by address, then seek into it; answered at once, finished in the
//     background), queueTrack (add one track to the queue), setVolume (set
//     Spotify's volume) and queueEdit (remove, play now, move or clear queued
//     songs; clear removes only the songs you queued yourself). playTrack and queueTrack happen only in a Listen Along session.
//     The volume changes and the queue is edited only when you ask from the
//     game; a queue edit is refused unless the song at that position is still
//     the one the game showed. Anything else is refused.
//   - Pairs once: you type the code shown in the companion window, and it keeps
//     the token it gets back in Spicetify.LocalStorage under "wowify:token".
//
// It does nothing at all until the companion is running and a pairing exists.

(function () {
  "use strict";

  const PROTO = 1;
  const EXT_VERSION = "1";
  const PORTS = [47611, 47612, 47613, 47614, 47615];
  const MAX_QUEUE = 20;
  const TOKEN_KEY = "wowify:token";
  const WELCOME_WAIT_MS = 6000; // the companion allows 5 s for hello
  const JUMP_MS = 1500; // a position change this far off prediction is a seek
  const RESYNC_MS = 5000;

  // ---- Pure helpers (no Spicetify, no DOM; tested with node --test) --------

  function text(v) {
    if (typeof v === "string") return v;
    return v === undefined || v === null ? "" : String(v);
  }

  // A whole, non-negative millisecond count; anything else is 0.
  function ms(v) {
    const n = Number(v);
    return Number.isFinite(n) && n > 0 ? Math.round(n) : 0;
  }

  // The address of a Spotify track, when it is one: "spotify:track:" and
  // exactly 22 ASCII letters or digits. Local files, episodes and adverts have
  // other addresses and give "". Anything else about a uri is not trusted.
  function trackUri(v) {
    return typeof v === "string" && /^spotify:track:[A-Za-z0-9]{22}$/.test(v) ? v : "";
  }

  // Builds the "state" message. Source of truth: Player.data for the track,
  // play state, shuffle and repeat. The position is the one exception: the
  // runtime reads Player.getProgress() and puts it on a copy as positionMs,
  // because Player.data only holds the position as of its own timestamp.
  // Without positionMs it falls back to positionAsOfTimestamp.
  function buildState(playerData, heart, caps) {
    const d = playerData || {};
    const item = d.item || {};
    const md = item.metadata || {};
    const c = caps || {};
    const duration = ms(md.duration) || ms(d.duration);
    let position = d.positionMs !== undefined ? ms(d.positionMs) : ms(d.positionAsOfTimestamp);
    if (duration > 0 && position > duration) position = duration;
    const repeat = Number(d.repeat);
    const track = trackUri(item.uri);
    const msg = {
      type: "state",
      playing: !d.isPaused && !!(item.uri || md.title),
      title: text(md.title),
      artist: text(md.artist_name),
      coArtists: coArtists(md),
      album: text(md.album_title),
      durationMs: duration,
      positionMs: position,
      shuffle: d.shuffle === true,
      repeat: repeat === 1 || repeat === 2 ? repeat : 0,
      liked: !!c.like && !!heart,
      can: {
        seek: !!c.seek,
        like: !!c.like,
        shuffle: !!c.shuffle,
        repeat: !!c.repeat,
        queue: !!c.queue,
        playTrack: !!c.playTrack,
        queueTrack: !!c.queueTrack,
        volume: false,
        queueEdit: !!c.queueEdit,
        search: !!c.search,
        lyrics: !!c.lyrics,
      },
    };
    // The volume is offered only together with a level: a state that says
    // the volume can be set without saying what it is would show 0.
    if (c.volume) {
      const level = volumeLevel(d.volume);
      if (level !== null) {
        msg.volume = level;
        msg.can.volume = true;
      }
    }
    if (track) msg.track = track;
    return msg;
  }

  // Spotify's volume (0..1) as a whole number 0..100; null when it is not a
  // usable level.
  function volumeLevel(v) {
    if (typeof v !== "number" || !Number.isFinite(v)) return null;
    return Math.round(Math.min(1, Math.max(0, v)) * 100);
  }

  // The address of a queue row: a track or episode (22 letters or digits) or a
  // local file, always a spotify: address. "" for anything else.
  function queueUri(v) {
    if (typeof v !== "string") return "";
    if (/^spotify:(track|episode):[A-Za-z0-9]{22}$/.test(v)) return v;
    return /^spotify:local:[^\s\u0000-\u001f]{1,300}$/.test(v) ? v : "";
  }

  // The first 20 upcoming tracks that have a title. Each row also carries the
  // song's Spotify identity: uri and uid, and whether the user queued it
  // (provider "queue") or it comes next from the playing context. Only uri is
  // sent to the companion.
  function trimQueue(nextTracks) {
    const out = [];
    if (!Array.isArray(nextTracks)) return out;
    for (let i = 0; i < nextTracks.length && out.length < MAX_QUEUE; i++) {
      const e = nextTracks[i];
      const ct = e && e.contextTrack;
      const md = ct && ct.metadata;
      if (!md || !text(md.title)) continue;
      out.push({
        title: text(md.title),
        artist: text(md.artist_name),
        durationMs: ms(md.duration),
        uri: queueUri(ct.uri),
        uid: text(ct.uid),
        queued: e.provider === "queue",
      });
    }
    return out;
  }

  // The rows as the companion gets them: no uid, no provider.
  function queueWire(rows) {
    return (rows || []).map(function (t) {
      return { title: t.title, artist: t.artist, durationMs: t.durationMs, uri: t.uri };
    });
  }

  // Equal lists give equal keys; any change or reorder changes the key.
  function queueKey(tracks) {
    return (tracks || [])
      .map(function (t) { return [t.title, t.artist, t.durationMs, t.uri || ""].join("\u0001"); })
      .join("\u0002");
  }

  // Reconnect delay: 2 s, doubling, never more than 30 s. Pass 0 for the first.
  function nextBackoff(current) {
    return current > 0 ? Math.min(current * 2, 30000) : 2000;
  }

  // What the code field accepts: upper case, no spaces, at most six characters.
  function cleanCode(s) {
    return text(s).replace(/\s+/g, "").toUpperCase().slice(0, 6);
  }

  // ---- Library helpers -----------------------------------------------------

  // UTF-8 size of one code point.
  function cpBytes(cp) {
    return cp < 0x80 ? 1 : cp < 0x800 ? 2 : cp < 0x10000 ? 3 : 4;
  }

  function byteLen(s) {
    let n = 0;
    for (const ch of text(s)) n += cpBytes(ch.codePointAt(0));
    return n;
  }

  // The longest prefix of s that fits in max UTF-8 bytes, cut on a character boundary.
  function clipBytes(s, max) {
    let n = 0;
    let out = "";
    for (const ch of text(s)) {
      const b = cpBytes(ch.codePointAt(0));
      if (n + b > max) break;
      n += b;
      out += ch;
    }
    return out;
  }

  // A time as milliseconds since the epoch; 0 when it is not a usable time.
  function toTime(v) {
    if (v instanceof Date) v = v.getTime();
    else if (typeof v === "string") v = /^\d+$/.test(v) ? Number(v) : Date.parse(v);
    return typeof v === "number" && Number.isFinite(v) && v > 0 ? v : 0;
  }

  function firstArtist(it) {
    const a = it && it.artists;
    const first = Array.isArray(a) ? a[0] : a && Array.isArray(a.items) ? a.items[0] : null;
    if (!first) return "";
    return text(first.name || (first.profile && first.profile.name));
  }

  // The names of the playing track's other artists, joined with ", ". The
  // player's metadata names the first artist as artist_name and the others as
  // artist_name:1, artist_name:2 and so on.
  const CO_ARTISTS_MOST = 8;
  function coArtists(md) {
    const first = text(md && md.artist_name);
    const out = [];
    for (let i = 1; i <= CO_ARTISTS_MOST; i++) {
      const name = text(md && md["artist_name:" + i]).trim();
      if (!name) break;
      if (name !== first && out.indexOf(name) < 0) out.push(name);
    }
    return out.join(", ");
  }

  // ---- Cover helpers ----
  // Playlist covers are read only from Spotify's own image servers.

  const IMAGE_HOSTS = [".scdn.co", ".spotifycdn.com"];
  const COVER_SIZE = 128;
  const COVER_MAX_BYTES = 40 * 1024;
  const COVER_QUALITY = 0.85;
  const ID_RE = /^[A-Za-z0-9]+$/;

  // An image address as an https address on a Spotify image host, or null.
  // Accepted: spotify:image:<id>, spotify:mosaic:<a>:<b>:<c>:<d>, and an
  // https address whose host ends in .scdn.co or .spotifycdn.com.
  function imageUrl(addr) {
    const a = text(addr);
    let built = null;
    if (a.indexOf("spotify:image:") === 0) {
      const id = a.slice("spotify:image:".length);
      if (!ID_RE.test(id)) return null;
      built = "https://i.scdn.co/image/" + id;
    } else if (a.indexOf("spotify:mosaic:") === 0) {
      const parts = a.slice("spotify:mosaic:".length).split(":");
      if (parts.length !== 4 || !parts.every(function (p) { return ID_RE.test(p); })) return null;
      built = "https://mosaic.scdn.co/300/" + parts.join("");
    } else if (a.slice(0, 6).toLowerCase() === "https:") {
      built = a;
    } else {
      return null;
    }
    let u;
    try { u = new URL(built); } catch (e) { return null; }
    if (u.protocol !== "https:" || u.username || u.password) return null;
    const host = u.hostname.toLowerCase();
    if (!IMAGE_HOSTS.some(function (s) { return host.length > s.length && host.endsWith(s); })) return null;
    return u.href;
  }

  // The https address of a playlist's or album's picture from its images array: the entry
  // labelled "standard" when it has one, else the first entry with an address.
  // Null when there is none the extension may fetch.
  function coverUrl(images) {
    if (!Array.isArray(images)) return null;
    const withUrl = images.filter(function (im) { return im && typeof im.url === "string" && im.url !== ""; });
    const pick = withUrl.find(function (im) { return im.label === "standard"; }) || withUrl[0];
    return pick ? imageUrl(pick.url) : null;
  }

  // Fetches a cover picture and returns its response. The fetch follows
  // redirects, so the address it ended at must again be an https address on an
  // allowed image host; anything else is a failure.
  async function fetchCoverResponse(fetchFn, address, signal) {
    const resp = await fetchFn(address, { signal: signal, credentials: "omit", referrerPolicy: "no-referrer" });
    if (!resp || !resp.ok) throw new Error("fetch failed");
    if (typeof resp.url !== "string" || imageUrl(resp.url) === null) throw new Error("fetch failed");
    return resp;
  }

  // The base64 text of a JPEG data address ("data:image/jpeg;base64,..."), or
  // null when the address is anything else (a canvas that cannot make a JPEG
  // answers with a PNG address, a tainted or empty one with "data:,").
  function jpegOfDataUrl(url) {
    const head = "data:image/jpeg;base64,";
    if (typeof url !== "string" || url.slice(0, head.length) !== head) return null;
    const text = url.slice(head.length);
    return text.length > 0 && /^[A-Za-z0-9+/]+={0,2}$/.test(text) ? text : null;
  }

  // How many bytes a base64 text stands for.
  function base64Bytes(text) {
    const pad = text.slice(-2) === "==" ? 2 : text.slice(-1) === "=" ? 1 : 0;
    return Math.floor(text.length / 4) * 3 - pad;
  }

  // The side of the centred square of a w x h image, and where it starts.
  function centreSquare(w, h) {
    const size = Math.min(w, h);
    return { sx: Math.floor((w - size) / 2), sy: Math.floor((h - size) / 2), size: size };
  }

  // Base64 of bytes, built in chunks so a large array cannot overflow the stack.
  function toBase64(bytes) {
    let bin = "";
    for (let i = 0; i < bytes.length; i += 0x8000) {
      bin += String.fromCharCode.apply(null, bytes.subarray ? bytes.subarray(i, i + 0x8000) : bytes.slice(i, i + 0x8000));
    }
    return btoa(bin);
  }

  // The cover addresses of the items that were sent with art: {uri: address}.
  // Items here are the builders' output; sent is what assembleLibrary kept.
  function coverMap(candidates, sent) {
    const keep = {};
    for (const it of sent || []) if (it.art) keep[it.uri] = true;
    const out = {};
    for (const it of candidates || []) {
      if (it && it.cover && keep[it.uri]) out[it.uri] = it.cover;
    }
    return out;
  }

  // Seen against a live Spotify: a playlist that no longer exists (deleted, or
  // its owner's account is gone) stays in the library with its old name.
  // Spotify does not show such a row, and opening one fails. Nothing in the
  // library's own answer tells it from a real playlist Spotify has not loaded
  // yet (it loads a playlist only once its row has been on screen), so the one
  // sure test is to ask for the playlist: Spotify refuses one that is gone
  // with "Invalid playlist ...". To keep the asking small, only the playlists
  // that could be gone are asked about: the ones not loaded whose owner has no
  // display name (a real owner has one). A playlist nobody may see (canView
  // false) is left out without asking.
  const GONE_ASK_MAX = 40; // playlists asked about in one library read
  const GONE_ASK_TIMEOUT_MS = 4000;
  const GONE_RECHECK_MS = 30 * 60 * 1000;
  // Just after Spotify starts an answer can take far longer than that. The
  // library goes out without it, the question stays open for up to
  // GONE_ANSWER_MS, and the library is read again when a late answer says a
  // playlist is gone.
  const GONE_ANSWER_MS = 60000;

  // The playlists to leave out at once (hidden, {address: true}) and the ones
  // worth asking Spotify about (ask, addresses in library order).
  function suspectPlaylists(contents, rootItems) {
    const hidden = {};
    const ask = [];
    const seen = {};
    (function walk(items, depth) {
      if (!Array.isArray(items) || depth > 20) return;
      for (const it of items) {
        if (!it) continue;
        if (it.type === "folder") { walk(it.items, depth + 1); continue; }
        if (it.type !== "playlist" || !text(it.uri) || seen[it.uri]) continue;
        seen[it.uri] = true;
        if (it.isLoaded === false && !(it.owner && text(it.owner.displayName))) ask.push(it.uri);
      }
    })(rootItems, 0);
    for (const it of Array.isArray(contents) ? contents : []) {
      if (!it || it.type !== "playlist" || !text(it.uri)) continue;
      if (it.canView === false) { hidden[it.uri] = true; continue; }
      // A playlist row that is not among the player's playlists at all.
      if (it.isLoading === true && !seen[it.uri]) { seen[it.uri] = true; ask.push(it.uri); }
    }
    return { hidden: hidden, ask: ask.filter(function (uri) { return !hidden[uri]; }) };
  }

  // Whether Spotify's refusal of a playlist says the playlist does not exist.
  // Any other failure (no answer in time, no network) says nothing.
  function saysGone(err) {
    return /invalid playlist/i.test(String((err && err.message) || err || ""));
  }

  // The suspects to ask about now: the ones with no answer yet, or an old one.
  // answers is {address: {gone: boolean, at: when}}.
  function playlistsToAsk(ask, answers, now) {
    const out = [];
    for (const uri of ask || []) {
      const a = answers && answers[uri];
      if (a && now - a.at < GONE_RECHECK_MS) continue;
      out.push(uri);
      if (out.length >= GONE_ASK_MAX) break;
    }
    return out;
  }

  // The playlists to leave out of the library: {address: true}. A suspect
  // with no answer stays in.
  function gonePlaylists(suspects, answers) {
    const gone = {};
    for (const uri of Object.keys((suspects && suspects.hidden) || {})) gone[uri] = true;
    for (const uri of (suspects && suspects.ask) || []) {
      if (answers && answers[uri] && answers[uri].gone === true) gone[uri] = true;
    }
    return gone;
  }

  // The rootlist flattened depth first: only playlists, folders walked through.
  // gone, when given, names more playlists to leave out.
  function flattenRootlist(items, depth, gone) {
    const out = [];
    if (!Array.isArray(items) || (depth || 0) > 20) return out;
    for (const it of items) {
      if (!it) continue;
      if (it.type === "folder") {
        for (const p of flattenRootlist(it.items, (depth || 0) + 1, gone)) out.push(p);
      } else if (it.type === "playlist" && text(it.uri)) {
        if (gone && gone[it.uri]) continue;
        const p = { name: text(it.name), uri: text(it.uri), count: ms(it.totalLength) };
        const cover = coverUrl(it.images);
        if (cover) p.cover = cover;
        out.push(p);
      }
    }
    return out;
  }

  // Up to n playlists and albums, the most recently played first. Items that
  // were never played carry no time and are left out.
  // gone, when given, names playlists to leave out.
  function recentItems(contents, n, gone) {
    const list = [];
    for (const it of Array.isArray(contents) ? contents : []) {
      if (!it || (it.type !== "playlist" && it.type !== "album") || !text(it.uri) || (gone && gone[it.uri])) continue;
      const t = toTime(it.lastPlayedAt);
      if (t > 0) list.push({ t: t, it: it });
    }
    list.sort(function (a, b) { return b.t - a.t; });
    return list.slice(0, n === undefined ? 5 : n).map(function (e) {
      const r = {
        kind: "recent",
        name: text(e.it.name),
        sub: e.it.type === "album" ? firstArtist(e.it) : "",
        count: e.it.type === "playlist" ? ms(e.it.totalLength) : 0,
        uri: text(e.it.uri),
      };
      const cover = coverUrl(e.it.images);
      if (cover) r.cover = cover;
      return r;
    });
  }

  // The albums of the library in an order of their own: by name without regard
  // to case, then by address. LibraryAPI.getContents returns them with the most
  // recently played first, which moves whenever something is played; the
  // companion and the game address rows by position, so the order must not move.
  function albumItems(contents) {
    const out = [];
    for (const it of Array.isArray(contents) ? contents : []) {
      if (!it || it.type !== "album" || !text(it.uri)) continue;
      const a = { kind: "album", name: text(it.name), sub: firstArtist(it), count: 0, uri: text(it.uri) };
      const cover = coverUrl(it.images);
      if (cover) a.cover = cover;
      out.push(a);
    }
    out.sort(function (x, y) {
      const nx = x.name.toLowerCase();
      const ny = y.name.toLowerCase();
      if (nx !== ny) return nx < ny ? -1 : 1;
      return x.uri < y.uri ? -1 : x.uri > y.uri ? 1 : 0;
    });
    return out;
  }

  // gone, when given, names playlists to leave out.
  function playlistItems(rootItems, gone) {
    return flattenRootlist(rootItems, 0, gone).map(function (p) {
      const r = { kind: "playlist", name: p.name, sub: "", count: p.count, uri: p.uri };
      if (p.cover) r.cover = p.cover;
      return r;
    });
  }

  // The Liked Songs entry, or null when there is no user name to address it by.
  function likedItem(total, username) {
    const u = text(username);
    if (!u) return null;
    return { kind: "liked", name: "Liked Songs", sub: "", count: ms(total), uri: likedUri(u) };
  }

  function likedUri(username) {
    return "spotify:user:" + text(username) + ":collection";
  }

  // The identity of a picture: the same for every spelling of the address of
  // one Spotify image and for every size of at least 128 pixels (the 640 and
  // 300 pixel copies); the 64 pixel copy stays apart. An address it does not
  // know is returned as given. The twin of the companion's art.ImageKey; both
  // run the same vectors.
  function imageIdentity(address) {
    const a = String(address);
    let id = null;
    if (a.indexOf("spotify:image:") === 0) {
      id = a.slice("spotify:image:".length);
    } else if (a.indexOf("https://i.scdn.co/image/") === 0) {
      id = a.slice("https://i.scdn.co/image/".length);
    } else {
      const cdn = /^https:\/\/image-cdn-[^/.:?#]+\.spotifycdn\.com\/image\/(.*)$/.exec(a);
      if (cdn) id = cdn[1];
    }
    if (id === null || !/^[0-9A-Fa-f]{40}$/.test(id)) return a;
    id = id.toLowerCase();
    const size = id.slice(8, 16);
    const cls = size === "0000b273" || size === "00001e02" ? "L" : size === "00004851" ? "S" : size;
    return "scdn:" + id.slice(0, 8) + ":" + id.slice(16) + ":" + cls;
  }

  // A short identity of a cover picture: the first 12 hex digits of the 64-bit
  // FNV-1a hash of its identity (imageIdentity). The companion keeps prepared
  // covers on disk under it, so a picture it already holds is not fetched
  // again; the address itself is never sent. Synchronous on purpose: it runs
  // for every item.
  function coverKey(address) {
    const prime = BigInt("0x100000001b3");
    let h = BigInt("0xcbf29ce484222325");
    const a = imageIdentity(address);
    for (let i = 0; i < a.length; i++) {
      h = BigInt.asUintN(64, (h ^ BigInt(a.charCodeAt(i))) * prime);
    }
    return h.toString(16).padStart(16, "0").slice(0, 12);
  }

  const MAX_LIBRARY_ITEMS = 300;
  const MAX_LIBRARY_BYTES = 60000;
  const NAME_BYTES = 64;
  const SUB_BYTES = 40;

  // Puts the sections in the wire order, clips names, and drops trailing items
  // until there are at most 300 and the whole message is under 60 000 bytes.
  // A null or missing section is left out.
  function assembleLibrary(recent, liked, playlists, albums) {
    const all = [].concat(recent || [], liked ? [liked] : [], playlists || [], albums || []);
    const items = [];
    let size = byteLen(JSON.stringify({ type: "library", items: [] }));
    for (const it of all) {
      if (items.length >= MAX_LIBRARY_ITEMS) break;
      const clipped = {
        kind: it.kind,
        name: clipBytes(it.name, NAME_BYTES),
        sub: clipBytes(it.sub, SUB_BYTES),
        count: ms(it.count),
        uri: text(it.uri),
      };
      if (it.cover) {
        clipped.art = true;
        clipped.ck = coverKey(it.cover);
      }
      const add = byteLen(JSON.stringify(clipped)) + (items.length ? 1 : 0);
      if (size + add >= MAX_LIBRARY_BYTES) break;
      size += add;
      items.push(clipped);
    }
    return items;
  }

  // What counts as a change: only liked, playlist and album items, by kind,
  // uri, name and artist in order. Recents and counts move on their own and are
  // ignored.
  function libraryKey(items) {
    return (items || [])
      .filter(function (it) { return it.kind !== "recent"; })
      .map(function (it) { return [it.kind, it.uri, it.name, it.sub].join("\u0001"); })
      .join("\u0002");
  }

  // The recent rows legitimately move whenever something is played, yet rows
  // are addressed by position, so a new first row would shift every index the
  // game already holds. They therefore stay as first sent for as long as the
  // key stays the same, and only a real change of the library refreshes them
  // (the companion then sees a new revision anyway). prev is the last library
  // sent, or null.
  function holdRecents(items, prev) {
    if (!prev || libraryKey(items) !== libraryKey(prev)) return items;
    const isRecent = function (it) { return it.kind === "recent"; };
    return prev.filter(isRecent).concat(items.filter(function (it) { return !isRecent(it); }));
  }

  // A section of the library read through read(); a failed read gives the last
  // good one kept in store, or null when there never was one, so a hiccup
  // does not drop rows (which would read as a changed library).
  async function readSection(store, name, read) {
    try {
      const v = await read();
      store[name] = v;
      return v;
    } catch (e) {
      return Object.prototype.hasOwnProperty.call(store, name) ? store[name] : null;
    }
  }

  // The user name, or the last non-empty one while Spotify reports none, so
  // the Liked Songs row does not come and go.
  function rememberUser(store, current) {
    const u = text(current);
    if (u) store.user = u;
    return u || store.user || "";
  }

  const ROW_TEXT_CHARS = 120; // a row's title and artist, so a page stays far below the size limit

  // The first n characters of s, cut on a code point so no surrogate pair is split.
  function clipChars(s, n) {
    let out = "";
    let k = 0;
    for (const ch of text(s)) {
      if (k++ >= n) break;
      out += ch;
    }
    return out;
  }

  // One raw track of any source shape to {title, artist, durationMs}, or null.
  // Playlist and Liked Songs items: name, artists[{name}], duration.milliseconds.
  // Album query items: {track: {name, artists.items[].profile.name, duration.totalMilliseconds}}.
  function mapTrack(raw) {
    const t = raw && raw.track && typeof raw.track === "object" ? raw.track : raw;
    if (!t || !text(t.name)) return null;
    const d = t.duration || {};
    const row = {
      title: clipChars(t.name, ROW_TEXT_CHARS),
      artist: clipChars(firstArtist(t), ROW_TEXT_CHARS),
      durationMs: ms(d.milliseconds !== undefined ? d.milliseconds : d.totalMilliseconds !== undefined ? d.totalMilliseconds : t.duration_ms),
    };
    const uri = trackUri(t.uri);
    if (uri) row.uri = uri;
    // The album picture, for this page only: tracksWire never sends it.
    const cover = resultCover(t);
    if (cover) row.cover = cover;
    return row;
  }

  const KEEP_SONG_COVERS = 600; // song address -> album picture address; oldest out

  // {song address: picture address} of the rows that have both.
  function songCoverMap(rows) {
    const out = {};
    for (const r of Array.isArray(rows) ? rows : []) {
      if (r && r.uri && r.cover) out[r.uri] = r.cover;
    }
    return out;
  }

  // Adds the pictures of map to the kept songs (a Map, oldest first) and drops
  // the oldest beyond KEEP_SONG_COVERS. A song seen again counts as newest.
  function rememberSongCovers(store, map) {
    for (const uri of Object.keys(map || {})) {
      store.delete(uri);
      store.set(uri, map[uri]);
    }
    while (store.size > KEEP_SONG_COVERS) store.delete(store.keys().next().value);
  }

  // The rows of a tracks reply as they go to the companion: no picture
  // address, only ck, the identity of the picture, for a row that has an
  // address and a picture. At most limit rows when limit is given.
  function tracksWire(page, limit) {
    const rows = page && Array.isArray(page.tracks) ? page.tracks : [];
    return (limit === undefined ? rows : rows.slice(0, limit)).map(function (r) {
      const out = {};
      for (const k of Object.keys(r)) if (k !== "cover") out[k] = r[k];
      if (r.uri && r.cover) out.ck = coverKey(r.cover);
      return out;
    });
  }

  function mapTracks(items) {
    const out = [];
    for (const it of Array.isArray(items) ? items : []) {
      // A row is kept even when it cannot be read: the game addresses songs
      // by their position, so dropping one would shift every later song.
      out.push(mapTrack(it) || { title: "Unknown", artist: "", durationMs: 0 });
    }
    return out;
  }

  // Playlist and Liked Songs pages: {items, totalLength}.
  function parsePage(resp) {
    if (!resp || !Array.isArray(resp.items)) return null;
    return { total: ms(resp.totalLength) || resp.items.length, tracks: mapTracks(resp.items) };
  }

  // The album answer is not verified against a real client, so both plausible
  // shapes are read: data.albumUnion.tracksV2 {items[].track, totalCount} and
  // tracks {items, totalCount}, with or without the data/albumUnion wrapping.
  // Returns {total, tracks} or null when neither is found.
  function parseAlbumTracks(resp) {
    if (!resp || typeof resp !== "object") return null;
    const roots = [];
    const data = resp.data || resp;
    if (data.albumUnion) roots.push(data.albumUnion);
    if (data.album) roots.push(data.album);
    roots.push(data);
    for (const r of roots) {
      for (const key of ["tracksV2", "tracks"]) {
        const box = r && r[key];
        if (box && Array.isArray(box.items)) {
          return { total: ms(box.totalCount) || ms(box.totalLength) || box.items.length, tracks: mapTracks(box.items) };
        }
      }
    }
    return null;
  }

  // Which source answers for an address.
  function listSource(uri, username) {
    const u = text(uri);
    if (username && u === likedUri(username)) return "liked";
    if (u.indexOf("spotify:album:") === 0) return "album";
    return "playlist";
  }

  function wholeArg(v, def) {
    if (v === undefined || v === null) return def;
    return typeof v === "number" && Number.isInteger(v) ? v : NaN;
  }

  // The address of an album or a playlist as Spotify writes it: 22 letters or
  // digits after the kind. Search results are opened and played by such an
  // address, so it is accepted for tracks and playList without being in the
  // library.
  function listUri(v) {
    return typeof v === "string" && /^spotify:(album|playlist):[A-Za-z0-9]{22}$/.test(v) ? v : "";
  }

  // Checks a tracks/playList argument against the last library that was sent.
  // The library's own addresses (Liked Songs included) are accepted as they
  // are listed; otherwise only a well-formed album or playlist address is, and
  // never for a cover.
  // Returns {ok:true, uri, offset, limit, index} or {ok:false, error}.
  function validateListArg(name, arg, libraryItems) {
    if (!arg || typeof arg !== "object" || typeof arg.uri !== "string") return { ok: false, error: "bad argument" };
    const known = (libraryItems || []).some(function (it) { return it.uri === arg.uri; });
    if (!known && !(name !== "cover" && listUri(arg.uri))) return { ok: false, error: "unknown list" };
    if (name === "cover") {
      const item = (libraryItems || []).find(function (it) { return it.uri === arg.uri; });
      if (!item.art) return { ok: false, error: "no cover" };
      return { ok: true, uri: arg.uri };
    }
    if (name === "tracks") {
      const offset = wholeArg(arg.offset, 0);
      const limit = wholeArg(arg.limit, 10);
      if (!(offset >= 0) || Number.isNaN(limit)) return { ok: false, error: "bad argument" };
      return { ok: true, uri: arg.uri, offset: offset, limit: Math.min(50, Math.max(1, limit)) };
    }
    const index = wholeArg(arg.index, -1);
    if (Number.isNaN(index)) return { ok: false, error: "bad argument" };
    return { ok: true, uri: arg.uri, index: index >= 0 ? index : -1 };
  }

  // ---- Search helpers ----
  // Nothing here runs unless the companion sends a search or artist request
  // (the user searched from the game). The Spotify answer shapes are not
  // verified against a live client, so every reader is tolerant: a field
  // that is missing is left out, a row without an address or a name is
  // skipped, and both the GraphQL and the Web API shape are read.

  const SEARCH_QUERY_BYTES = 58; // the longest query that fits one link frame
  // The sections of a search, in order, with how many rows each may have.
  const SEARCH_CAPS = [["song", 10], ["artist", 5], ["album", 5], ["playlist", 5]];
  // An artist's page: top songs, then the releases under their own headings
  // (single, compilation and appears are albums in all but the heading), then
  // the artists Spotify lists as related.
  const ARTIST_CAPS = [["song", 10], ["album", 10], ["single", 10], ["compilation", 5], ["appears", 10], ["artist", 8]];
  const SUGGEST_ROWS = 12; // the most rows a suggestion answer sends
  const MAX_SEARCH_ITEMS = 60;
  const MAX_SEARCH_BYTES = 60000;
  const KEEP_SEARCH_COVERS = 8; // the companion holds two sets; a few more replies of slack cost little (25 small entries each)
  const SEARCH_BUDGET_MS = 5000; // one request, whatever it takes; the companion gives up after 6 s
  const SEARCH_FIRST_MS = 2500; // the most the first call may take
  const SEARCH_LENGTHS_MS = 1000; // the most the song lengths may add to a search
  const ENTITY_TYPE = { song: "track", artist: "artist", album: "album", playlist: "playlist", single: "album", compilation: "album", appears: "album" };

  // The address of a result of this kind (song, artist, album, playlist) when
  // it is one: "spotify:<type>:" and 22 ASCII letters or digits. Else "".
  function entityUri(kind, v) {
    const type = ENTITY_TYPE[kind];
    if (!type || typeof v !== "string") return "";
    const prefix = "spotify:" + type + ":";
    return v.indexOf(prefix) === 0 && /^[A-Za-z0-9]{22}$/.test(v.slice(prefix.length)) ? v : "";
  }

  // The object that holds a result's fields. GraphQL wraps them as
  // {item: {data}} (songs) or {data} (the rest); the Web API does not wrap.
  function entityData(e) {
    if (!e || typeof e !== "object") return null;
    const inner = e.item && typeof e.item === "object" ? e.item : e;
    const d = inner.data && typeof inner.data === "object" ? inner.data : inner;
    return d && typeof d === "object" ? d : null;
  }

  // The picture to use from a list of {url, width, height}: the smallest one at
  // least COVER_SIZE wide, else the widest, else the first that has an address.
  function bestSource(list) {
    if (!Array.isArray(list)) return null;
    const usable = list.filter(function (s) { return s && typeof s.url === "string" && s.url !== ""; });
    if (usable.length === 0) return null;
    const sized = usable.filter(function (s) { return ms(s.width) > 0; });
    const wide = sized.filter(function (s) { return ms(s.width) >= COVER_SIZE; })
      .sort(function (a, b) { return ms(a.width) - ms(b.width); });
    if (wide.length) return wide[0];
    if (sized.length) return sized.sort(function (a, b) { return ms(b.width) - ms(a.width); })[0];
    return usable.find(function (s) { return s.label === "standard"; }) || usable[0];
  }

  // The https address of a result's picture, from whichever field it has:
  // images [{url}] (Web API), images.items[].sources, coverArt.sources,
  // visuals.avatarImage.sources (GraphQL), or the album a song belongs to.
  // Null when there is none on an allowed image host.
  function resultCover(d) {
    const lists = [];
    const add = function (v) {
      if (Array.isArray(v)) lists.push(v);
      else if (v && Array.isArray(v.sources)) lists.push(v.sources);
    };
    add(d.images);
    if (d.images && Array.isArray(d.images.items)) d.images.items.forEach(add);
    add(d.coverArt);
    add(d.visuals && d.visuals.avatarImage);
    const album = d.albumOfTrack || d.album;
    if (album && typeof album === "object") {
      add(album.coverArt);
      add(album.images);
    }
    for (const l of lists) {
      const s = bestSource(l);
      const u = s ? imageUrl(s.url) : null;
      if (u) return u;
    }
    return null;
  }

  function personName(p) {
    return p ? text(p.name || p.display_name || (p.profile && p.profile.name)) : "";
  }

  // A song's length in whole seconds.
  function seconds(d) {
    const dur = d.duration;
    let v;
    if (dur && typeof dur === "object") v = dur.totalMilliseconds !== undefined ? dur.totalMilliseconds : dur.milliseconds;
    else v = d.duration_ms !== undefined ? d.duration_ms : d.durationMs;
    return Math.round(ms(v) / 1000);
  }

  // One raw result of this kind to {kind, name, sub, count, uri, cover?}, or
  // null when it has no usable address or name. fallbackArtist stands in
  // when a song or an album names no artist (an artist's own page).
  function readResult(kind, raw, fallbackArtist) {
    const d = entityData(raw);
    if (!d) return null;
    const uri = entityUri(kind, d.uri);
    const name = text(kind === "artist" ? (d.profile && d.profile.name) || d.name : d.name);
    if (!uri || !name) return null;
    const r = { kind: kind, name: name, sub: "", count: 0, uri: uri };
    if (kind === "song") {
      r.sub = firstArtist(d) || text(fallbackArtist);
      r.count = seconds(d);
    } else if (ENTITY_TYPE[kind] === "album") {
      r.sub = firstArtist(d) || text(fallbackArtist);
    } else if (kind === "playlist") {
      r.sub = personName(d.ownerV2 && d.ownerV2.data) || personName(d.owner);
    }
    const cover = resultCover(d);
    if (cover) r.cover = cover;
    return r;
  }

  // What a row of a mixed result list is, from its type name (Track,
  // TrackResponseWrapper, Artist, Album, Playlist, ...); null for anything else.
  function mixedKind(raw) {
    const item = raw && typeof raw === "object" ? raw.item || raw : null;
    if (!item || typeof item !== "object") return null;
    const names = [item.__typename, item.data && item.data.__typename];
    for (const n of names) {
      if (typeof n !== "string") continue;
      if (n.indexOf("Track") === 0) return "song";
      if (n.indexOf("Artist") === 0) return "artist";
      if (n.indexOf("Album") === 0) return "album";
      if (n.indexOf("Playlist") === 0) return "playlist";
    }
    return null;
  }

  // The results of a search as {song, artist, album, playlist}: each a list of
  // raw rows or null when the answer has no such section; null when it has
  // none at all. GraphQL: data.searchV2 {tracksV2, artists, albumsV2,
  // playlists}, each {items}. Web API: {tracks, artists, albums, playlists},
  // each {items}.
  function searchSections(resp) {
    if (!resp || typeof resp !== "object") return null;
    const root = (resp.data && resp.data.searchV2) || resp.searchV2 || resp.data || resp;
    if (!root || typeof root !== "object") return null;
    const rows = function (keys) {
      for (const k of keys) {
        const b = root[k];
        if (b && Array.isArray(b.items)) return b.items;
        if (Array.isArray(b)) return b;
      }
      return null;
    };
    const s = { song: rows(["tracksV2", "tracks"]), artist: rows(["artists"]), album: rows(["albumsV2", "albums"]), playlist: rows(["playlists"]) };
    if (s.song || s.artist || s.album || s.playlist) return s;
    // One mixed list, best match first (searchModalResults): each row says
    // what it is, and is filed under its kind in the order it came.
    const top = root.topResultsV2;
    const mixed = top && Array.isArray(top.itemsV2) ? top.itemsV2 : null;
    if (!mixed) return null;
    const out = { song: [], artist: [], album: [], playlist: [] };
    for (const raw of mixed) {
      const kind = mixedKind(raw);
      if (kind) out[kind].push(raw);
    }
    return out;
  }

  // The wire items and the cover addresses of a set of sections, in the order
  // of caps. Rows are clipped like the library's; a row that cannot be read is
  // skipped (positions are only ever the ones sent). The covers {uri: address}
  // are for the extension alone: only art and ck go to the companion.
  // Returns {items, covers}.
  function assembleSearch(sections, caps, fallbackArtist) {
    const all = [];
    const seen = {};
    for (const pair of caps) {
      const kind = pair[0];
      let n = 0;
      for (const raw of (sections && sections[kind]) || []) {
        if (n >= pair[1]) break;
        const r = readResult(kind, raw, fallbackArtist);
        if (!r || seen[r.uri]) continue;
        seen[r.uri] = true;
        all.push(r);
        n++;
      }
    }
    return finishSearch(all);
  }

  // The mixed best-match list of a search answer (GraphQL data.searchV2.
  // topResultsV2.itemsV2, one list in Spotify's own order), or null when the
  // answer has none. UNVERIFIED: that searchDesktop answers it too; seen
  // answering: searchModalResults.
  function mixedList(resp) {
    if (!resp || typeof resp !== "object") return null;
    const root = (resp.data && resp.data.searchV2) || resp.searchV2 || resp.data || resp;
    const top = root && typeof root === "object" ? root.topResultsV2 : null;
    return top && Array.isArray(top.itemsV2) ? top.itemsV2 : null;
  }

  // The first `limit` readable songs, artists, albums and playlists of a search
  // answer's mixed list, in the list's own order, as {items, covers, ordered:
  // true}; null when the answer has no mixed list. Rows of any other type
  // (autocomplete entries, sections, pre-releases, episodes, ...) are skipped.
  function parseMixedResponse(resp, limit) {
    const mixed = mixedList(resp);
    if (!mixed) return null;
    const all = [];
    const seen = {};
    for (const raw of mixed) {
      if (all.length >= limit) break;
      const kind = mixedKind(raw);
      const r = kind ? readResult(kind, raw, "") : null;
      if (!r || seen[r.uri]) continue;
      seen[r.uri] = true;
      all.push(r);
    }
    // Only phrases or things that are not music: the grouped rows are read instead.
    if (all.length === 0) return null;
    const out = finishSearch(all);
    out.ordered = true;
    return out;
  }

  // The wire items (clipped, within the byte budget) and the cover map of rows
  // read by readResult, in the order given.
  function finishSearch(all) {
    const items = [];
    let size = byteLen(JSON.stringify({ type: "search", id: Number.MAX_SAFE_INTEGER, items: [] }));
    for (const it of all) {
      if (items.length >= MAX_SEARCH_ITEMS) break;
      const clipped = {
        kind: it.kind,
        name: clipBytes(it.name, NAME_BYTES),
        sub: clipBytes(it.sub, SUB_BYTES),
        count: ms(it.count),
        uri: it.uri,
      };
      if (it.cover) {
        clipped.art = true;
        clipped.ck = coverKey(it.cover);
      }
      const add = byteLen(JSON.stringify(clipped)) + (items.length ? 1 : 0);
      if (size + add >= MAX_SEARCH_BYTES) break;
      size += add;
      items.push(clipped);
    }
    return { items: items, covers: coverMap(all, items) };
  }

  // A search answer of either shape to {items, covers}; null when it has no
  // recognisable section.
  function parseSearchResponse(resp) {
    const sections = searchSections(resp);
    return sections ? assembleSearch(sections, SEARCH_CAPS, "") : null;
  }

  // An artist's page as {song, album, single, compilation, appears, artist,
  // name}. Seen against a live Spotify, GraphQL data.artistUnion holds
  // profile.name, discography {topTracks.items[].track, albums, singles,
  // compilations: each items[].releases.items[0]} and relatedContent
  // {appearsOn.items[].releases.items[0] (with its own artists),
  // relatedArtists.items[] {uri, profile.name, visuals.avatarImage}}. The
  // other shape is the Web API pair merged by the caller into {tracks: [...],
  // albums: {items}}. Null when neither is there.
  function artistSections(resp) {
    if (!resp || typeof resp !== "object") return null;
    const u = (resp.data && resp.data.artistUnion) || resp.artistUnion;
    if (u && typeof u === "object") {
      const disc = u.discography && typeof u.discography === "object" ? u.discography : {};
      const related = u.relatedContent && typeof u.relatedContent === "object" ? u.relatedContent : {};
      const itemsOf = function (b) { return b && Array.isArray(b.items) ? b.items : []; };
      const releases = function (b) {
        return itemsOf(b).map(function (g) {
          return g && g.releases && Array.isArray(g.releases.items) ? g.releases.items[0] : g;
        });
      };
      const songs = itemsOf(disc.topTracks).map(function (e) { return e && e.track ? e.track : e; });
      const compilations = releases(disc.compilations);
      // Spotify lists a compilation among the albums too; it goes under its own heading.
      const own = {};
      for (const c of compilations) if (c && typeof c.uri === "string") own[c.uri] = true;
      let albums = releases(disc.albums).filter(function (a) { return !(a && own[a.uri]); });
      if (!disc.albums) albums = itemsOf(disc.popularReleasesAlbums);
      return {
        song: songs, album: albums, single: releases(disc.singles), compilation: compilations,
        appears: releases(related.appearsOn), artist: itemsOf(related.relatedArtists), name: personName(u.profile),
      };
    }
    const tracks = Array.isArray(resp.tracks) ? resp.tracks : resp.tracks && Array.isArray(resp.tracks.items) ? resp.tracks.items : null;
    const albums = resp.albums && Array.isArray(resp.albums.items) ? resp.albums.items : Array.isArray(resp.albums) ? resp.albums : null;
    if (!tracks && !albums) return null;
    return { song: tracks || [], album: albums || [], name: text(resp.name) };
  }

  // An artist's page answer to {items, covers}, in the order of ARTIST_CAPS.
  function parseArtistResponse(resp) {
    const sections = artistSections(resp);
    return sections ? assembleSearch(sections, ARTIST_CAPS, sections.name) : null;
  }

  // ---- Lyrics helpers ----
  // Nothing here runs unless the companion sends a lyrics request (the Lyrics
  // tab is open in the game).

  const MAX_LYRIC_LINES = 400;
  const LYRIC_LINE_CHARS = 200;
  const LYRICS_TIMEOUT_MS = 5000;

  // The address Spotify's own client reads a song's lyrics from, for a
  // "spotify:track:<id>" address; "" for anything else.
  function lyricsUrl(uri) {
    if (!entityUri("song", uri)) return "";
    return "https://spclient.wg.spotify.com/color-lyrics/v2/track/" + uri.slice("spotify:track:".length) + "?format=json&vocalRemoval=false&market=from_token";
  }

  // Seen working against a live Spotify: CosmosAsync.get(lyricsUrl(uri))
  // answers {lyrics: {syncType: "LINE_SYNCED" | "UNSYNCED", lines:
  // [{startTimeMs: "16920", words: "..."}]}}, and an object without lyrics
  // for a song that has none. To {synced, lines: [[ms, text]]}: the times are
  // 0 when the lines are not timed. Null when there are no words at all.
  function parseLyricsResponse(resp) {
    const l = resp && typeof resp === "object" ? resp.lyrics : null;
    if (!l || typeof l !== "object" || !Array.isArray(l.lines)) return null;
    const synced = l.syncType === "LINE_SYNCED" || l.syncType === "SYLLABLE_SYNCED";
    const lines = [];
    let words = false;
    for (const raw of l.lines) {
      if (lines.length >= MAX_LYRIC_LINES) break;
      if (!raw || typeof raw !== "object") continue;
      const txt = clipChars(text(raw.words).trim(), LYRIC_LINE_CHARS);
      if (txt !== "") words = true;
      lines.push([synced ? ms(raw.startTimeMs) : 0, txt]);
    }
    return words ? { synced: synced, lines: lines } : null;
  }

  // Checks a search or artist argument. search: {query}, clipped to what the
  // link carries, never empty. artist: {uri} of an artist.
  function validateSearchArg(name, arg) {
    if (!arg || typeof arg !== "object") return { ok: false, error: "bad argument" };
    if (name === "artist") {
      return entityUri("artist", arg.uri) ? { ok: true, uri: arg.uri } : { ok: false, error: "bad argument" };
    }
    if (typeof arg.query !== "string") return { ok: false, error: "bad argument" };
    const q = clipBytes(arg.query, SEARCH_QUERY_BYTES).trim();
    if (!q) return { ok: false, error: "bad argument" };
    // suggest: true asks for the few best matches for a dropdown, in Spotify's order.
    return arg.suggest === true ? { ok: true, query: q, suggest: true } : { ok: true, query: q };
  }

  // The picture address for a cover request: a library row that has one, else
  // a result of the last searches (covers is a list of {uri: address}, newest
  // first). {ok:true, address} or {ok:false, error}.
  function coverFor(arg, libraryItems, libCovers, searchCovers, songCovers) {
    if (!arg || typeof arg !== "object" || typeof arg.uri !== "string") return { ok: false, error: "bad argument" };
    const own = Object.prototype.hasOwnProperty;
    if (songCovers && trackUri(arg.uri) && songCovers.has(arg.uri)) return { ok: true, address: songCovers.get(arg.uri) };
    const item = (libraryItems || []).find(function (it) { return it.uri === arg.uri; });
    if (item && item.art && libCovers && own.call(libCovers, arg.uri)) return { ok: true, address: libCovers[arg.uri] };
    for (const map of searchCovers || []) {
      if (map && own.call(map, arg.uri)) return { ok: true, address: map[arg.uri] };
    }
    // A song the page no longer remembers is told apart from a list it never
    // had: the companion reads the song's page again and asks once more.
    if (songCovers && trackUri(arg.uri)) return { ok: false, error: "unknown song" };
    return { ok: false, error: item ? "no cover" : "unknown list" };
  }

  // The cover maps kept for the companion's current and previous result sets.
  function rememberSearchCovers(list, map) {
    return [map].concat(list || []).slice(0, KEEP_SEARCH_COVERS);
  }

  // A search or artist request has one budget. Each call gets what is left of
  // it, up to maxMs; with nothing left it fails at once. env: {now, timeout}.
  function callWithin(env, end, maxMs, fn) {
    const ms = Math.min(maxMs, end - env.now());
    if (!(ms > 0)) return Promise.reject(new Error("timeout"));
    return env.timeout(Promise.resolve().then(fn), ms);
  }

  // The mixed result list names its songs without their lengths. One more
  // query gives them; when it fails or is not there the lengths stay unknown.
  // Seen working against a live Spotify: GraphQL.Request(Definitions.
  // decorateContextTracks, {uris}) answers {data: {tracks: [{uri, duration:
  // {totalMilliseconds}}]}}. env: {now, timeout, tracksDef, request}.
  async function fillSongLengths(env, out, end) {
    const need = out.items.filter(function (it) { return it.kind === "song" && !(it.count > 0); });
    if (!env.tracksDef || need.length === 0) return out;
    try {
      const r = await callWithin(env, end, SEARCH_LENGTHS_MS, function () {
        return env.request(env.tracksDef, { uris: need.map(function (it) { return it.uri; }) });
      });
      const list = r && r.data && Array.isArray(r.data.tracks) ? r.data.tracks : [];
      const found = {};
      for (const t of list) {
        if (t && typeof t === "object" && typeof t.uri === "string") found[t.uri] = seconds(t);
      }
      for (const it of need) {
        if (Object.prototype.hasOwnProperty.call(found, it.uri) && found[it.uri] > 0) it.count = found[it.uri];
      }
    } catch (e) { /* the rows are shown without lengths */ }
    return out;
  }

  // The variables of a search query. Spotify refuses the query when one it
  // expects is missing, so all of them are always sent.
  function searchVariables(query) {
    return {
      searchTerm: query, offset: 0, limit: 50, numberOfTopResults: 50,
      includeAudiobooks: false, includeArtistHasConcertsField: false,
      includePreReleases: false, includeLocalConcertsField: false, includeAuthors: false,
    };
  }

  // The names of the search queries tried, in order. Which one a Spotify
  // version has varies.
  const SEARCH_DEFINITIONS = ["searchDesktop", "searchModalResults"];
  // The same for a suggestion: the lighter query that gives only the mixed
  // best-match list first.
  const SUGGEST_DEFINITIONS = ["searchModalResults", "searchDesktop"];

  // The search queries this Spotify has, for a plain search and for a
  // suggestion, each in the order to try. lookup(name) gives the definition or
  // a falsy value.
  function searchDefinitionSets(lookup) {
    return {
      searchDefs: SEARCH_DEFINITIONS.map(lookup).filter(Boolean),
      suggestDefs: SUGGEST_DEFINITIONS.map(lookup).filter(Boolean),
    };
  }

  // The message that answers a search command with the result of
  // readSearchBudgeted. "ordered" is there only for rows in Spotify's own
  // best-match order; the companion ranks the rest itself.
  function searchReply(id, out) {
    const reply = { type: "search", id: id, items: out.items };
    if (out.ordered === true) reply.ordered = true;
    return reply;
  }

  // Seen working against a live Spotify: GraphQL.Request(Definitions.
  // searchModalResults, searchVariables(q)) answers {data: {searchV2:
  // {topResultsV2: {itemsV2: [{item: {__typename, data}}]}}}}, one mixed list.
  // UNVERIFIED: Definitions.searchDesktop, on versions that have it, answers
  // {data: {searchV2: {tracksV2, artists, albumsV2, playlists}}} (each with
  // items). The last resort, CosmosAsync.get on the Web API search address,
  // answers {tracks, artists, albums, playlists} (each with items); Spotify
  // often refuses it. All shapes are read by parseSearchResponse. env: {now,
  // timeout, searchDefs, tracksDef, request(def, variables), cosmos}.
  //
  // suggest: the few best matches for a dropdown. The queries of env.suggestDefs
  // (searchModalResults first, the lighter one) are tried in turn, and the first
  // answer with the mixed best-match list is sent in that order, at most
  // SUGGEST_ROWS rows, marked ordered. When no query gives that list the answer
  // is the plain grouped search, unmarked.
  async function readSearchBudgeted(env, query, totalMs, suggest) {
    const end = env.now() + totalMs;
    const defs = (suggest && env.suggestDefs) || env.searchDefs || (env.searchDef ? [env.searchDef] : []);
    let grouped = null;
    for (const def of defs) {
      try {
        const r = await callWithin(env, end, SEARCH_FIRST_MS, function () {
          return env.request(def, searchVariables(query));
        });
        const mixed = suggest ? parseMixedResponse(r, SUGGEST_ROWS) : null;
        if (mixed) return fillSongLengths(env, mixed, end);
        const out = parseSearchResponse(r);
        if (out && !suggest) return fillSongLengths(env, out, end);
        if (out && !grouped) grouped = out; // kept in case no query has the mixed list
      } catch (e) { /* try the next way */ }
    }
    if (grouped) return fillSongLengths(env, grouped, end);
    if (!env.cosmos) return null;
    const url = "https://api.spotify.com/v1/search?q=" + encodeURIComponent(query) + "&type=track,artist,album,playlist&limit=10";
    return parseSearchResponse(await callWithin(env, end, Infinity, function () { return env.cosmos.get(url); }));
  }

  // Seen working against a live Spotify: GraphQL.Request(Definitions.queryArtistOverview, {uri,
  // locale: "", includePrerelease: false}) answers {data: {artistUnion:
  // {profile.name, discography: {topTracks.items[].track,
  // popularReleasesAlbums.items, albums.items[].releases.items}}}}. The
  // fallback is the Web API: artists/<id>/top-tracks and artists/<id>/albums
  // through CosmosAsync.get, which share what is left of the budget (the songs
  // first, up to 60% of it; the albums alone may be missing). env as for
  // readSearchBudgeted, with artistDef.
  async function readArtistBudgeted(env, uri, totalMs) {
    const end = env.now() + totalMs;
    if (env.artistDef) {
      try {
        const r = await callWithin(env, end, SEARCH_FIRST_MS, function () {
          return env.request(env.artistDef, { uri: uri, locale: "", includePrerelease: false });
        });
        const out = parseArtistResponse(r);
        if (out) return out;
      } catch (e) { /* try the Web API */ }
    }
    if (!env.cosmos) return null;
    const base = "https://api.spotify.com/v1/artists/" + uri.slice("spotify:artist:".length);
    const tops = await callWithin(env, end, (end - env.now()) * 0.6, function () { return env.cosmos.get(base + "/top-tracks?market=from_token"); });
    let albums = null;
    try {
      albums = await callWithin(env, end, Infinity, function () { return env.cosmos.get(base + "/albums?limit=10&include_groups=album,single"); });
    } catch (e) { /* the songs alone are an answer */ }
    return parseArtistResponse({ tracks: tops && tops.tracks, albums: albums });
  }

  // Search generations: only the newest request gets an answer with rows.
  function createLatest() {
    let gen = 0;
    return {
      start: function () { return ++gen; },
      isCurrent: function (g) { return g === gen; },
    };
  }

  // Runs work() as the newest request of latest. When a newer one began
  // meanwhile, the result (or failure) is replaced by the error "superseded".
  async function runLatest(latest, work) {
    const mine = latest.start();
    let result;
    try {
      result = await work();
    } catch (e) {
      if (!latest.isCurrent(mine)) throw new Error("superseded");
      throw e;
    }
    if (!latest.isCurrent(mine)) throw new Error("superseded");
    return result;
  }

  const MAX_POSITION_MS = 24 * 60 * 60 * 1000;
  const SEEK_MIN_MS = 1500; // a start this near the top needs no seek
  const TRACK_WAIT_MS = 3000;
  const TRACK_POLL_MS = 100;

  // Checks a playTrack or queueTrack argument. playTrack also needs a whole
  // positionMs from 0 to 24 hours (missing is 0). Returns {ok:true, uri,
  // positionMs} or {ok:false, error}.
  function validateTrackArg(name, arg) {
    if (!arg || typeof arg !== "object" || !trackUri(arg.uri)) return { ok: false, error: "bad argument" };
    if (name === "queueTrack") return { ok: true, uri: arg.uri };
    const p = arg.positionMs === undefined ? 0 : arg.positionMs;
    if (typeof p !== "number" || !Number.isInteger(p) || p < 0 || p > MAX_POSITION_MS) return { ok: false, error: "bad argument" };
    return { ok: true, uri: arg.uri, positionMs: p };
  }

  const QUEUE_OPS = ["remove", "jump", "move", "clear"];
  const MAX_EDIT_POS = 9; // the game shows ten upcoming songs

  // Checks a setVolume argument: {level}, a whole number 0..100.
  function validateVolumeArg(arg) {
    const l = arg && typeof arg === "object" ? arg.level : undefined;
    if (typeof l !== "number" || !Number.isInteger(l) || l < 0 || l > 100) return { ok: false, error: "bad argument" };
    return { ok: true, level: l };
  }

  // Checks a queueEdit argument: {op, index, to, uri}. index and to are whole
  // numbers 0..9; uri (the address the companion believes is at index) is
  // needed for every op but clear and must be a queue row address.
  function validateQueueEditArg(arg) {
    const bad = { ok: false, error: "bad argument" };
    if (!arg || typeof arg !== "object" || QUEUE_OPS.indexOf(arg.op) < 0) return bad;
    if (arg.op === "clear") return { ok: true, op: "clear", index: 0, to: 0, uri: "" };
    const index = wholeArg(arg.index, -1);
    const to = wholeArg(arg.to, arg.op === "move" ? -1 : 0);
    if (!(index >= 0 && index <= MAX_EDIT_POS) || !(to >= 0 && to <= MAX_EDIT_POS)) return bad;
    if (!queueUri(arg.uri)) return bad;
    if (arg.op === "move" && index === to) return bad;
    return { ok: true, op: arg.op, index: index, to: arg.op === "move" ? to : 0, uri: arg.uri };
  }

  // The refusal "queue changed" unless the song at v.index (and a row at v.to
  // for a move) is still what the companion believes; null when it is.
  function checkQueueEdit(v, rows) {
    if (v.op === "clear") return null;
    const row = rows && rows[v.index];
    if (!row || !row.uri || row.uri !== v.uri) return "queue changed";
    if (v.op === "move" && !(rows[v.to] && rows[v.to].uri)) return "queue changed";
    return null;
  }

  const QUEUE_SETTLE_MS = 300; // Spotify applies an edit a moment later

  // True when two row lists name the same songs in the same order, from the
  // same source (user queue or context).
  function sameRows(a, b) {
    if (a.length !== b.length) return false;
    for (let i = 0; i < a.length; i++) {
      if (a[i].uri !== b[i].uri || a[i].uid !== b[i].uid || a[i].queued !== b[i].queued) return false;
    }
    return true;
  }

  // Edits the queue through Spicetify's calls. S is the Spicetify object,
  // readRows() the current rows from trimQueue (fresh, or null when they cannot
  // be read), call(fn) runs one Spotify call with a time limit and sleep(ms)
  // waits (defaults to a timer). run(v) resolves to null on success or the
  // refusal text; a call that throws rejects. "unchanged" means Spotify took
  // the call but the queue read again after a moment is the one before;
  // "lost" means a song taken out for a move could not be put back.
  // UNVERIFIED: every call below. Assumed shapes are noted at each one.
  function createQueueEditor(S, readRows, call, sleep) {
    const wait = sleep || function (n) { return new Promise(function (r) { setTimeout(r, n); }); };
    function pa() { return (S && S.Platform && S.Platform.PlayerAPI) || null; }
    function player(name) {
      const p = pa();
      return p && typeof p[name] === "function" ? function () { return p[name].apply(p, arguments); } : null;
    }
    function ident(r) { return { uri: r.uri, uid: r.uid }; }
    // UNVERIFIED: Spicetify.removeFromQueue([{uri, uid}]), else the same call
    // on Platform.PlayerAPI.
    function remover() {
      if (S && typeof S.removeFromQueue === "function") return function (items) { return S.removeFromQueue(items); };
      return player("removeFromQueue");
    }

    // null when the queue read again differs from before (or cannot be read,
    // which is not evidence of a refusal), else "unchanged".
    async function settled(before) {
      await wait(QUEUE_SETTLE_MS);
      const now = readRows();
      return now && sameRows(before, now) ? "unchanged" : null;
    }

    async function run(v) {
      if (v.op === "clear") {
        // UNVERIFIED: PlayerAPI.clearQueue() takes no argument and removes the
        // songs the user queued.
        const clear = player("clearQueue");
        if (!clear) return "unavailable";
        await call(function () { return clear(); });
        return null;
      }
      const rm = remover();
      if (!rm) return "unavailable";
      const rows = readRows();
      if (!rows) return "failed";
      const refused = checkQueueEdit(v, rows);
      if (refused) return refused;
      const row = rows[v.index];
      if (v.op === "remove") {
        await call(function () { return rm([ident(row)]); });
        return settled(rows);
      }
      if (v.op === "jump") {
        // UNVERIFIED: PlayerAPI.skipTo({uri, uid}) plays that queue entry now.
        // There is no fallback: removing the rows before it would also remove
        // songs that come from the playing context.
        const skip = player("skipTo");
        if (!skip) return "unavailable";
        await call(function () { return skip(ident(row)); });
        return settled(rows);
      }
      // move: the song goes before the row now at v.to when moving up, after it
      // when moving down.
      const where = v.to < v.index ? { before: ident(rows[v.to]) } : { after: ident(rows[v.to]) };
      // UNVERIFIED: PlayerAPI.reorderQueue([{uri, uid}], {before|after: {uri, uid}}).
      const reorder = player("reorderQueue");
      if (reorder) {
        await call(function () { return reorder([ident(row)], where); });
        return settled(rows);
      }
      // UNVERIFIED: PlayerAPI.insertIntoQueue([{uri}], {before|after: {uri, uid}}).
      const insert = player("insertIntoQueue");
      if (!insert) return "unavailable";
      await call(function () { return rm([ident(row)]); });
      try {
        await call(function () { return insert([{ uri: row.uri }], where); });
      } catch (e) {
        // Put the song back where it was: after the row above it, else before
        // the row below it. One retry; if that fails too, it is gone.
        const back = v.index > 0 ? { after: ident(rows[v.index - 1]) } : { before: ident(rows[v.index + 1]) };
        for (let attempt = 0; attempt < 2; attempt++) {
          try {
            await call(function () { return insert([{ uri: row.uri }], back); });
            return "failed";
          } catch (e2) { /* try once more */ }
        }
        return "lost";
      }
      return settled(rows);
    }

    return { available: function () { return remover() !== null; }, run: run };
  }

  // How many asked -> actual address pairs are remembered.
  const MAX_RELINKS = 20;
  // A player already past the wanted position by more than this is moved back.
  const SEEK_BACK_MS = 3000;

  // Starts one track at a time and keeps what it learns about relinking.
  // deps: play(uri) -> promise, current() -> the playing item's address,
  // position() -> ms, paused() -> bool, resume(), seek(ms), sleep(ms) ->
  // promise, now() -> ms. start(v) returns at once with a promise of the
  // background sequence; the promise never rejects. A newer start supersedes
  // an older one still running: the older one stops before its next step.
  function createStarter(deps) {
    let generation = 0;
    const pairs = []; // [asked, actual], oldest first

    function remember(asked, actual) {
      for (let i = pairs.length - 1; i >= 0; i--) if (pairs[i][0] === asked) pairs.splice(i, 1);
      pairs.push([asked, actual]);
      while (pairs.length > MAX_RELINKS) pairs.shift();
    }

    // The address the game asked for when the player shows actual, else actual.
    function reported(actual) {
      for (let i = pairs.length - 1; i >= 0; i--) if (pairs[i][1] === actual) return pairs[i][0];
      return actual;
    }

    async function run(v, mine) {
      const alive = function () { return generation === mine; };
      const before = deps.current();
      if (before === v.uri || (before !== "" && reported(before) === v.uri)) {
        // Already the current track: no play, which would restart it.
        const behind = v.positionMs > SEEK_MIN_MS;
        const ahead = deps.position() - v.positionMs > SEEK_BACK_MS;
        if (behind || ahead) deps.seek(v.positionMs);
        if (alive() && deps.paused()) deps.resume();
        return;
      }
      await deps.play(v.uri);
      if (!alive()) return;
      const end = deps.now() + TRACK_WAIT_MS;
      let actual = "";
      for (;;) {
        const cur = deps.current();
        if (cur === v.uri) { actual = cur; break; }
        // UNVERIFIED: Spotify may relink a track to another address in the
        // player; a different track address that appears after play is taken
        // for the asked track.
        if (cur !== before && trackUri(cur)) { actual = cur; break; }
        if (deps.now() >= end) return;
        await deps.sleep(TRACK_POLL_MS);
        if (!alive()) return;
      }
      if (actual !== v.uri) remember(v.uri, actual);
      if (v.positionMs > SEEK_MIN_MS) deps.seek(v.positionMs);
    }

    return {
      start: function (v) {
        generation++;
        return run(v, generation).catch(function () {});
      },
      reported: reported,
    };
  }

  // Rejects after ms milliseconds so a hung Spotify call cannot hold things up.
  function withTimeout(promise, limitMs) {
    let timer;
    const timeout = new Promise(function (_, reject) {
      timer = setTimeout(function () { reject(new Error("timeout")); }, limitMs);
    });
    return Promise.race([Promise.resolve(promise), timeout]).then(
      function (v) { clearTimeout(timer); return v; },
      function (e) { clearTimeout(timer); throw e; }
    );
  }

  // ---- The mark in Spotify's top bar ----
  // While the companion is connected, a small WoWify mark sits at the left of
  // the top bar's buttons (the ones beside the profile picture). It is a
  // picture, not a button: it does nothing when clicked.
  const BADGE_ID = "wowify-connected";
  const SVG_NS = "http://www.w3.org/2000/svg";
  const BADGE_SHAPES = [
    ["circle", { cx: "16", cy: "16", r: "14", fill: "#4631B0" }],
    ["circle", { cx: "16", cy: "16", r: "12.5", fill: "#7B4DFF" }],
    ["circle", { cx: "16", cy: "16", r: "11", fill: "#F062E6" }],
    ["circle", { cx: "16", cy: "16", r: "6.5", fill: "#FFD9FA" }],
    ["path", { d: "M25.7 19.5C25.2 20.1 23.7 22 22.6 22.8C21.4 23.6 20.1 24.2 18.8 24.6C17.5 24.9 16.1 25.1 14.7 24.9C13.4 24.8 12 24.5 10.7 23.8C9.4 23.2 7.6 21.6 7 21.2C7.5 21.9 8.5 24.3 9.7 25.3C10.9 26.4 12.7 27.3 14.4 27.6C16 27.9 18 27.7 19.6 27.1C21.2 26.6 22.8 25.4 23.8 24.1C24.9 22.8 25.4 20.3 25.7 19.5Z", fill: "#FFFFFF", "fill-opacity": ".95" }],
    ["path", { d: "M4.34 9.2L10.96 23.13L15.27 16.04L19.62 23.2L26.27 9.2L23.73 9.2L20.66 15.66L16.73 9.2L12.76 15.73L9.66 9.2Z", fill: "#171C36" }],
  ];

  // badgeHome finds where the mark goes: first in the group of buttons just
  // before the profile button, else just before the profile button itself.
  // Null when the top bar is not there (yet).
  function badgeHome(doc) {
    const user = doc.querySelector('[data-testid="user-widget-link"]');
    if (!user || !user.parentElement) return null;
    const group = user.previousElementSibling;
    if (group && group.tagName === "DIV" && group.id !== BADGE_ID) {
      let first = group.firstElementChild;
      if (first && first.id === BADGE_ID) first = first.nextElementSibling;
      return { parent: group, before: first || null };
    }
    return { parent: user.parentElement, before: user };
  }

  function makeBadge(doc, label) {
    const el = doc.createElement("div");
    el.id = BADGE_ID;
    el.setAttribute("role", "img");
    el.setAttribute("aria-label", label);
    el.setAttribute("title", label);
    el.setAttribute("style", "display:flex;align-items:center;justify-content:center;flex:none;width:32px;height:32px");
    const svg = doc.createElementNS(SVG_NS, "svg");
    svg.setAttribute("viewBox", "0 0 32 32");
    svg.setAttribute("width", "22");
    svg.setAttribute("height", "22");
    svg.setAttribute("aria-hidden", "true");
    for (const shape of BADGE_SHAPES) {
      const node = doc.createElementNS(SVG_NS, shape[0]);
      for (const k of Object.keys(shape[1])) node.setAttribute(k, shape[1][k]);
      svg.appendChild(node);
    }
    el.appendChild(svg);
    return el;
  }

  // placeBadge shows the mark when on, in its place, and takes it away when
  // not. Safe to call again and again: it changes the page only when the mark
  // is missing or Spotify has redrawn the bar around it.
  function placeBadge(doc, on, label) {
    const have = doc.getElementById(BADGE_ID);
    const home = on ? badgeHome(doc) : null;
    if (!home) {
      if (have && have.parentElement) have.parentElement.removeChild(have);
      return null;
    }
    if (have && have.parentElement === home.parent && have.nextElementSibling === home.before) return have;
    const el = have || makeBadge(doc, label);
    home.parent.insertBefore(el, home.before);
    return el;
  }

  const helpers = {
    badgeHome, makeBadge, placeBadge, BADGE_ID,
    buildState, trimQueue, queueKey, nextBackoff, cleanCode, PORTS, PROTO,
    byteLen, clipBytes, flattenRootlist, suspectPlaylists, saysGone, playlistsToAsk, gonePlaylists, GONE_ASK_MAX, GONE_RECHECK_MS, recentItems, albumItems, holdRecents, readSection, rememberUser, playlistItems, likedItem,
    assembleLibrary, libraryKey, coverKey, imageIdentity, songCoverMap, rememberSongCovers, tracksWire, KEEP_SONG_COVERS, mapTrack, mapTracks, parsePage, parseAlbumTracks,
    listSource, validateListArg, withTimeout, trackUri, validateTrackArg, createStarter, clipChars,
    imageUrl, coverUrl, fetchCoverResponse, centreSquare, jpegOfDataUrl, base64Bytes, toBase64, coverMap,
    volumeLevel, queueUri, queueWire, validateVolumeArg, validateQueueEditArg, checkQueueEdit, createQueueEditor,
    entityUri, entityData, bestSource, resultCover, readResult, searchSections, assembleSearch, parseSearchResponse, parseMixedResponse, searchReply, searchDefinitionSets,
    lyricsUrl, parseLyricsResponse, artistSections, parseArtistResponse, readSearchBudgeted, readArtistBudgeted, validateSearchArg, coverFor, rememberSearchCovers, createLatest, runLatest, listUri,
    MAX_LIBRARY_ITEMS, MAX_LIBRARY_BYTES, COVER_SIZE, COVER_MAX_BYTES, SEARCH_QUERY_BYTES,
  };
  if (typeof module !== "undefined" && module.exports) module.exports = helpers;
  // The host is what the runtime calls Spicetify below. Under Spicetify it is
  // Spicetify. When the companion runs this file inside Spotify itself, it is
  // the object the companion's adapter built (window.__wowifyHost), which also
  // carries the bridge to the companion. Only one copy runs in a page, and the
  // companion's copy takes over from one that Spicetify loaded.
  const page = typeof window !== "undefined" ? window : null;
  if (!page) return;

  function begin() {
    const direct = page.__wowifyHost && page.__wowifyHost.bridge ? page.__wowifyHost : null;
    const host = direct || (typeof Spicetify !== "undefined" ? Spicetify : null);
    if (!host) return;
    if (page.__wowifyLoaded === "bridge" || (page.__wowifyLoaded && !direct)) return;
    page.__wowifyLoaded = direct ? "bridge" : "link";
    if (direct) { try { page.dispatchEvent(new Event("wowify:yield")); } catch (e) { /* no other copy to tell */ } }
    main(host);
  }

  // ---- Runtime (inside Spotify) --------------------------------------------

  async function main(Spicetify) {
    const bridge = Spicetify.bridge && typeof Spicetify.bridge.socket === "function" ? Spicetify.bridge : null;
    while (!(Spicetify.Player && Spicetify.Player.data && Spicetify.Menu &&
             Spicetify.PopupModal && Spicetify.LocalStorage)) {
      await new Promise(function (r) { setTimeout(r, 300); });
    }
    const Player = Spicetify.Player;

    // Capabilities, probed once. A call that throws later switches its
    // capability off and the companion is told with a fresh state.
    const caps = {
      like: typeof Player.getHeart === "function" && typeof Player.toggleHeart === "function",
      queue: !!(Spicetify.Queue && Array.isArray(Spicetify.Queue.nextTracks)),
      seek: typeof Player.seek === "function",
      shuffle: typeof Player.setShuffle === "function",
      repeat: typeof Player.setRepeat === "function",
      // UNVERIFIED: PlayerAPI.play({uri}, {}, {}) starts a single track given
      // as its own context, the way playList starts a playlist.
      playTrack: !!(Spicetify.Platform && Spicetify.Platform.PlayerAPI && typeof Spicetify.Platform.PlayerAPI.play === "function"),
      // UNVERIFIED: Spicetify.addToQueue([{uri}]) or PlayerAPI.addToQueue([{uri}]).
      queueTrack: typeof Spicetify.addToQueue === "function" ||
        !!(Spicetify.Platform && Spicetify.Platform.PlayerAPI && typeof Spicetify.Platform.PlayerAPI.addToQueue === "function"),
      // UNVERIFIED: Player.getVolume() reads Spotify's volume as 0..1 and
      // Player.setVolume(x) sets it from 0..1.
      volume: typeof Player.getVolume === "function" && typeof Player.setVolume === "function",
      queueEdit: false, // set below, once the queue editor exists
      search: false, // refreshed by searchAvailable() before each state is sent
      lyrics: false, // the same, by lyricsAvailable()
    };

    function guarded(cap, fn, fallback) {
      try {
        return fn();
      } catch (e) {
        if (cap && caps[cap]) {
          caps[cap] = false;
          setTimeout(sendState, 0);
        }
        return fallback;
      }
    }

    function readHeart() {
      return caps.like ? guarded("like", function () { return !!Player.getHeart(); }, false) : false;
    }

    function snapshot() {
      const data = Object.assign({}, Player.data);
      data.positionMs = guarded(null, function () { return Player.getProgress(); }, undefined);
      if (caps.volume) data.volume = guarded("volume", function () { return Player.getVolume(); }, undefined);
      return data;
    }

    function spotifyVersion() {
      try { return text(Spicetify.Platform && Spicetify.Platform.version); } catch (e) { return ""; }
    }

    // ---- Connection state ----
    let ws = null;
    let connected = false;
    // Set when the companion's own copy has started in this page: this copy
    // then lets go of its socket and stays quiet.
    let yielded = false;
    let pendingCode = "";
    let retryTimer = null;
    let delay = 0;
    let statusText = "";
    let statusEl = null;

    function getToken() { return text(Spicetify.LocalStorage.get(TOKEN_KEY)); }

    function setStatus(s) {
      statusText = s;
      if (statusEl) statusEl.textContent = s;
      syncBadge();
    }

    // Keeps the mark in Spotify's top bar in step with the connection.
    function syncBadge() {
      if (yielded) return; // the mark is the other copy's now
      try { placeBadge(document, connected, "WoWify companion connected"); } catch (e) { /* the bar is Spotify's to change */ }
    }

    function idleStatus() {
      return bridge || getToken() ? "Connecting" : "Not paired";
    }

    function send(obj) {
      if (!ws || !connected) return false;
      try { ws.send(JSON.stringify(obj)); return true; } catch (e) { return false; }
    }

    // ---- Sending state and queue ----
    let last = null; // what the last state message said, and when
    let lastQueueKey = null;

    function sendState() {
      if (!connected) return;
      caps.search = searchAvailable();
      caps.lyrics = lyricsAvailable();
      const snap = snapshot();
      const msg = buildState(snap, readHeart(), caps);
      if (msg.track) msg.track = starter.reported(msg.track);
      if (send(msg)) last = { msg: msg, at: Date.now() };
    }

    function stateChanged() {
      if (!last) return true;
      const snap = snapshot();
      const m = buildState(snap, readHeart(), caps);
      const p = last.msg;
      if (m.liked !== p.liked || m.shuffle !== p.shuffle || m.repeat !== p.repeat) return true;
      if (m.volume !== p.volume || m.can.volume !== p.can.volume) return true;
      if (searchAvailable() !== p.can.search) return true;
      if (lyricsAvailable() !== p.can.lyrics) return true;
      if (m.title !== p.title || m.artist !== p.artist || m.playing !== p.playing) return true;
      const expected = p.positionMs + (p.playing ? Date.now() - last.at : 0);
      return Math.abs(m.positionMs - expected) > JUMP_MS;
    }

    function sendQueue(force) {
      if (!connected || !caps.queue) return;
      const tracks = guarded("queue", function () { return trimQueue(Spicetify.Queue.nextTracks); }, null);
      if (!tracks) return;
      const key = queueKey(tracks);
      if (!force && key === lastQueueKey) return;
      if (send({ type: "queue", tracks: queueWire(tracks) })) lastQueueKey = key;
    }

    // ---- Library ----
    // The library is the user's playlists and albums as the companion shows
    // them. Every Spotify call here can throw or hang, so each one is wrapped
    // and failures only leave a section out; state and queue reporting never wait on it.
    const API_TIMEOUT_MS = 8000;
    const LIBRARY_EVERY_MS = 60000;
    const PAGE = 200;
    const MAX_PAGES = 5;
    let libItems = null; // the items of the last library message sent on this connection
    let libKey = null;
    const songCovers = new Map(); // song address -> album picture address of the songs read last (at most 600); never sent anywhere
    let libCovers = {}; // uri -> https image address of the items sent with art; never sent anywhere
    let libGen = 0; // bumps on connect and disconnect, so a stale read is dropped
    let libRunning = -1;
    const lastSections = {}; // last good read of each section, kept for when a read fails
    const userMemory = {};
    let lastSent = null; // the last library sent, kept over reconnects so its recent rows stay the same

    function api(fn) {
      return withTimeout(Promise.resolve().then(fn), API_TIMEOUT_MS);
    }

    function platform() { return Spicetify.Platform || {}; }

    function username() {
      try {
        const u = platform().username;
        return typeof u === "string" ? u : "";
      } catch (e) { return ""; }
    }

    function section(name, read) { return readSection(lastSections, name, read); }

    // Playlists and albums of the library, a page at a time (recents and albums come from here).
    async function readContents() {
      const all = [];
      for (let p = 0; p < MAX_PAGES; p++) {
        const r = await api(function () { return platform().LibraryAPI.getContents({ offset: p * PAGE, limit: PAGE }); });
        if (!r || !Array.isArray(r.items)) throw new Error("no items");
        for (const it of r.items) all.push(it);
        if (r.items.length < PAGE || all.length >= ms(r.totalLength)) break;
      }
      return all;
    }

    // What Spotify said about each playlist that could be gone, and the
    // questions still open.
    const goneAnswers = {};
    const goneAsking = {};
    let goneWaiting = false;
    let goneTimer = null;

    // Asks Spotify about one playlist, once at a time; the answer is recorded
    // whenever it comes. Never rejects.
    function askGone(uri) {
      if (goneAsking[uri]) return goneAsking[uri];
      const asked = withTimeout(Promise.resolve().then(function () { return platform().PlaylistAPI.getMetadata(uri); }), GONE_ANSWER_MS).then(
        function () { goneAnswers[uri] = { gone: false, at: Date.now() }; },
        function (e) {
          if (!saysGone(e)) return;
          goneAnswers[uri] = { gone: true, at: Date.now() };
          // Too late for the library that was waiting: read it again.
          if (!goneWaiting && !goneTimer) {
            goneTimer = setTimeout(function () { goneTimer = null; if (connected) refreshLibrary(false); }, 500);
          }
        }
      ).then(function () { delete goneAsking[uri]; });
      goneAsking[uri] = asked;
      return asked;
    }

    // Asks Spotify about the playlists that could be gone and returns the ones
    // to leave out. The asking is bounded in count and the wait in time, so
    // the library is never held up for long.
    async function findGone(contents, rootlist) {
      const suspects = suspectPlaylists(contents, rootlist);
      const asks = playlistsToAsk(suspects.ask, goneAnswers, Date.now()).map(askGone);
      if (asks.length) {
        goneWaiting = true;
        try {
          await withTimeout(Promise.all(asks), GONE_ASK_TIMEOUT_MS);
        } catch (e) {
          /* the answers still open are recorded when they come */
        } finally {
          goneWaiting = false;
        }
      }
      return gonePlaylists(suspects, goneAnswers);
    }

    async function refreshLibrary(force) {
      if (!connected || libRunning === libGen) return;
      const gen = libGen;
      libRunning = gen;
      try {
        const contents = await section("contents", readContents);
        const rootlist = await section("rootlist", async function () {
          const r = await api(function () { return platform().RootlistAPI.getContents(); });
          if (!r || !Array.isArray(r.items)) throw new Error("no items");
          return r.items;
        });
        const user = rememberUser(userMemory, username());
        const likedTotal = user ? await section("liked", async function () {
          const r = await api(function () { return platform().LibraryAPI.getTracks({ offset: 0, limit: 1 }); });
          if (!r) throw new Error("no tracks");
          return ms(r.totalLength);
        }) : null;
        const gone = await findGone(contents, rootlist);
        const recent = recentItems(contents, undefined, gone);
        const lists = rootlist ? playlistItems(rootlist, gone) : null;
        const albums = contents ? albumItems(contents) : null;
        const items = holdRecents(assembleLibrary(
          recent,
          likedTotal === null ? null : likedItem(likedTotal, user),
          lists,
          albums
        ), lastSent);
        if (gen !== libGen || !connected || items.length === 0) return;
        const key = libraryKey(items);
        if (!force && key === libKey) return;
        if (send({ type: "library", items: items })) {
          libItems = items;
          libKey = key;
          lastSent = items;
          libCovers = coverMap([].concat(recent, lists || [], albums || []), items);
        }
      } catch (e) {
        /* a failed read is retried at the next interval */
      } finally {
        if (libRunning === gen) libRunning = -1;
      }
    }

    // One page of songs for a library address.
    async function readTracks(v) {
      const src = listSource(v.uri, username());
      if (src === "album") return readAlbumTracks(v);
      const r = await api(function () {
        const q = { offset: v.offset, limit: v.limit };
        return src === "liked" ? platform().LibraryAPI.getTracks(q) : platform().PlaylistAPI.getContents(v.uri, q);
      });
      return parsePage(r);
    }

    // UNVERIFIED: the album track query and its response shape. Both known
    // queries are tried and both plausible shapes are read.
    async function readAlbumTracks(v) {
      const defs = (Spicetify.GraphQL && Spicetify.GraphQL.Definitions) || {};
      for (const name of ["queryAlbumTracks", "getAlbum"]) {
        if (!defs[name]) continue;
        try {
          const r = await api(function () {
            return Spicetify.GraphQL.Request(defs[name], { uri: v.uri, offset: v.offset, limit: v.limit });
          });
          const page = parseAlbumTracks(r);
          if (page) return page;
        } catch (e) { /* try the other query */ }
      }
      return null;
    }

    async function onListCommand(m) {
      let err = null;
      let reply = null;
      try {
        const v = validateListArg(m.name, m.arg, libItems);
        if (!v.ok) {
          err = v.error;
        } else if (m.name === "playList") {
          await api(function () {
            return platform().PlayerAPI.play({ uri: v.uri }, {}, v.index >= 0 ? { skipTo: { index: v.index } } : {});
          });
        } else {
          const page = await readTracks(v);
          if (!page) err = "no tracks found";
          else {
            rememberSongCovers(songCovers, songCoverMap(page.tracks.slice(0, v.limit)));
            reply = { type: "tracks", id: m.id, total: page.total, offset: v.offset, tracks: tracksWire(page, v.limit) };
          }
        }
      } catch (e) {
        err = "failed";
      }
      if (reply && send(reply)) return;
      const ack = { type: "ack", id: m.id, ok: err === null && !reply };
      if (!ack.ok) ack.error = err || "failed";
      send(ack);
    }

    const starter = createStarter({
      // UNVERIFIED: a context of the track itself plays just that track.
      play: function (uri) {
        return withTimeout(Promise.resolve().then(function () { return platform().PlayerAPI.play({ uri: uri }, {}, {}); }), 2000);
      },
      current: function () {
        const it = Player.data && Player.data.item;
        return it && typeof it.uri === "string" ? it.uri : "";
      },
      position: function () { return Number(Player.getProgress()) || 0; },
      paused: function () { return !!(Player.data && Player.data.isPaused); },
      resume: function () { Player.play(); },
      seek: function (pos) { Player.seek(Math.round(pos)); },
      sleep: function (t) { return new Promise(function (r) { setTimeout(r, t); }); },
      now: function () { return Date.now(); },
    });

    // playTrack and queueTrack: always one ack. UNVERIFIED against a live
    // Spotify; every Spicetify call is inside api() or a try, so a missing
    // one fails only this command.
    async function onTrackCommand(m) {
      let err = null;
      try {
        const v = validateTrackArg(m.name, m.arg);
        if (!v.ok) {
          err = v.error;
        } else if (m.name === "queueTrack") {
          err = await queueTrack(v.uri);
        } else if (!caps.playTrack) {
          err = "playTrack unavailable";
        } else if (v.positionMs > SEEK_MIN_MS && !caps.seek) {
          err = "seek unavailable";
        } else {
          // Acked at once; the sequence runs on, and its failures are dropped.
          starter.start(v);
        }
      } catch (e) {
        err = "failed";
      }
      const ack = { type: "ack", id: m.id, ok: err === null };
      if (err !== null) ack.error = err;
      send(ack);
      if (err === null && m.name === "queueTrack") {
        // The song shows in the queue a moment later; say so as soon as it does
        // instead of at the next regular look.
        setTimeout(function () { sendQueue(true); }, 300);
        setTimeout(function () { sendQueue(false); }, 1500);
      }
    }

    async function queueTrack(uri) {
      // UNVERIFIED: both calls take an array of {uri}; the first is the
      // Spicetify helper, the second the platform's own.
      let fn = null;
      if (typeof Spicetify.addToQueue === "function") {
        fn = function () { return Spicetify.addToQueue([{ uri: uri }]); };
      } else if (platform().PlayerAPI && typeof platform().PlayerAPI.addToQueue === "function") {
        fn = function () { return platform().PlayerAPI.addToQueue([{ uri: uri }]); };
      }
      if (!fn) return "queue unavailable";
      await api(fn);
      return null;
    }

    // A playlist's picture, shrunk to a small square JPEG. Throws a short
    // reason on failure; never touches state, queue, library or tracks.
    async function makeCover(address) {
      const onPage = typeof document !== "undefined" && typeof document.createElement === "function";
      if (typeof createImageBitmap !== "function" || (!onPage && typeof OffscreenCanvas !== "function")) {
        throw new Error("images unavailable");
      }
      const ctl = typeof AbortController === "function" ? new AbortController() : null;
      try {
        return await withTimeout((async function () {
          const t0 = performance.now();
          const resp = await fetchCoverResponse(fetch, address, ctl ? ctl.signal : undefined);
          const t1 = performance.now();
          const body = await resp.blob();
          const t2 = performance.now();
          const bmp = await createImageBitmap(body);
          const t3 = performance.now();
          try {
            const sq = centreSquare(bmp.width, bmp.height);
            if (!(sq.size > 0)) throw new Error("empty image");
            // A canvas of the page encodes at once. An OffscreenCanvas waits for an
            // idle moment first, and a window in the background has none: each
            // picture then took a full second. It stays as the way out for a page
            // whose canvas gives no JPEG.
            let canvas = null;
            if (onPage) {
              canvas = document.createElement("canvas");
              canvas.width = COVER_SIZE;
              canvas.height = COVER_SIZE;
            } else {
              canvas = new OffscreenCanvas(COVER_SIZE, COVER_SIZE);
            }
            const g = canvas.getContext("2d");
            if (!g) throw new Error("no canvas");
            g.drawImage(bmp, sq.sx, sq.sy, sq.size, sq.size, 0, 0, COVER_SIZE, COVER_SIZE);
            const t4 = performance.now();
            let image = onPage ? jpegOfDataUrl(canvas.toDataURL("image/jpeg", COVER_QUALITY)) : null;
            if (image === null) {
              if (typeof OffscreenCanvas !== "function") throw new Error("images unavailable");
              const off = new OffscreenCanvas(COVER_SIZE, COVER_SIZE);
              const og = off.getContext("2d");
              if (!og) throw new Error("no canvas");
              og.drawImage(bmp, sq.sx, sq.sy, sq.size, sq.size, 0, 0, COVER_SIZE, COVER_SIZE);
              const out = await off.convertToBlob({ type: "image/jpeg", quality: COVER_QUALITY });
              if (out.size > COVER_MAX_BYTES) throw new Error("cover too large");
              image = toBase64(new Uint8Array(await out.arrayBuffer()));
            }
            const t5 = performance.now();
            if (base64Bytes(image) > COVER_MAX_BYTES) throw new Error("cover too large");
            // Measuring only: how long each step took, in whole milliseconds
            // (headers, body, decode, draw, encode, text), and whether the window was hidden.
            const steps = [t1 - t0, t2 - t1, t3 - t2, t4 - t3, t5 - t4, performance.now() - t5].map(Math.round);
            steps.push(typeof document !== "undefined" && document.visibilityState === "hidden" ? 1 : 0);
            return { image: image, steps: steps };
          } finally {
            if (typeof bmp.close === "function") bmp.close();
          }
        })(), API_TIMEOUT_MS);
      } catch (e) {
        if (ctl) { try { ctl.abort(); } catch (e2) { /* nothing to abort */ } }
        throw e;
      }
    }

    async function onCoverCommand(m) {
      let err = null;
      let image = null;
      let steps = null;
      try {
        const v = coverFor(m.arg, libItems, libCovers, searchCovers, songCovers);
        if (!v.ok) err = v.error;
        else { const made = await makeCover(v.address); image = made.image; steps = made.steps; }
      } catch (e) {
        err = e && /^(images unavailable|cover too large|fetch failed|empty image|no canvas|timeout)$/.test(e.message) ? e.message : "failed";
      }
      if (image !== null && send({ type: "cover", id: m.id, image: image, steps: steps })) return;
      send({ type: "ack", id: m.id, ok: false, error: err || "failed" });
    }

    // ---- Search ----
    // Runs only when the companion asks for it, that is, when the user searches
    // from the game. It is Spotify's own client asking Spotify, as the library
    // and the covers are; the companion makes no request. The text of a search
    // is used for this one request and kept nowhere.
    const latestSearch = createLatest();
    let searchCovers = []; // {uri: https image address} of the last answers; never sent anywhere

    function graphql() { return Spicetify.GraphQL && typeof Spicetify.GraphQL.Request === "function" ? Spicetify.GraphQL : null; }
    function definition(name) { return (graphql() && Spicetify.GraphQL.Definitions && Spicetify.GraphQL.Definitions[name]) || null; }
    function cosmos() { return Spicetify.CosmosAsync && typeof Spicetify.CosmosAsync.get === "function" ? Spicetify.CosmosAsync : null; }

    // Searching needs one of the search queries, or CosmosAsync.get.
    function searchDefinitions() { return searchDefinitionSets(definition).searchDefs; }
    function searchAvailable() { return searchDefinitions().length > 0 || !!cosmos(); }

    // The environment readSearchBudgeted and readArtistBudgeted run in.
    function searchEnv() {
      const g = graphql();
      return {
        now: function () { return Date.now(); },
        timeout: withTimeout,
        searchDefs: searchDefinitionSets(definition).searchDefs,
        suggestDefs: searchDefinitionSets(definition).suggestDefs,
        tracksDef: definition("decorateContextTracks"),
        artistDef: definition("queryArtistOverview"),
        request: function (def, vars) { return g.Request(def, vars); },
        cosmos: cosmos(),
      };
    }

    // search and artist: always one reply of type "search", with rows or with
    // an error. A newer request makes an older one still waiting answer
    // "superseded".
    async function onSearchCommand(m) {
      let err = null;
      let out = null;
      try {
        const v = validateSearchArg(m.name, m.arg);
        if (!v.ok) {
          err = v.error;
        } else if (!searchAvailable()) {
          err = "unavailable";
        } else {
          out = await runLatest(latestSearch, function () {
            return m.name === "artist" ? readArtistBudgeted(searchEnv(), v.uri, SEARCH_BUDGET_MS) : readSearchBudgeted(searchEnv(), v.query, SEARCH_BUDGET_MS, v.suggest === true);
          });
          if (!out) err = "no results found";
        }
      } catch (e) {
        err = e && e.message === "superseded" ? "superseded" : "failed";
      }
      if (out) {
        searchCovers = rememberSearchCovers(searchCovers, out.covers);
        if (send(searchReply(m.id, out))) return;
      }
      send({ type: "search", id: m.id, error: err || "failed" });
    }

    // Forgets what a search left (the connection ended) and makes an answer
    // still on its way a superseded one.
    function dropSearch() {
      latestSearch.start();
      searchCovers = [];
    }

    // ---- Lyrics ----
    // Runs only when the companion asks, that is, while the Lyrics tab is open
    // in the game. It is Spotify's own client asking Spotify for the lyrics
    // of one song; nothing is kept.
    function lyricsAvailable() { return !!cosmos(); }

    // lyrics: one reply of type "lyrics" with the lines, or a failed ack.
    async function onLyricsCommand(m) {
      let err = null;
      let out = null;
      try {
        const url = lyricsUrl(m.arg && m.arg.uri);
        if (!url) err = "bad argument";
        else if (!lyricsAvailable()) err = "unavailable";
        else {
          out = parseLyricsResponse(await withTimeout(Promise.resolve(cosmos().get(url)), LYRICS_TIMEOUT_MS));
          if (!out) err = "no lyrics";
        }
      } catch (e) {
        err = e && e.message === "timeout" ? "timeout" : "failed";
      }
      if (out && send({ type: "lyrics", id: m.id, synced: out.synced, lines: out.lines })) return;
      send({ type: "ack", id: m.id, ok: false, error: err || "failed" });
    }

    // A queue edit names a song by its position and address; the rows are read
    // afresh here, so the edit is checked against the queue as it is now.
    const queueEditor = createQueueEditor(Spicetify, function () {
      return caps.queue ? guarded("queue", function () { return trimQueue(Spicetify.Queue.nextTracks); }, null) : null;
    }, api);
    caps.queueEdit = queueEditor.available();

    // queueEdit: always one ack. UNVERIFIED against a live Spotify (see
    // createQueueEditor); every call is inside api(), so a missing or hanging
    // one fails only this command.
    async function onQueueEditCommand(m) {
      let err = null;
      try {
        const v = validateQueueEditArg(m.arg);
        if (!v.ok) err = v.error;
        else if (!caps.queueEdit) err = "unavailable";
        else err = await queueEditor.run(v);
      } catch (e) {
        err = "failed";
      }
      const ack = { type: "ack", id: m.id, ok: err === null };
      if (err !== null) ack.error = err;
      send(ack);
      if (err === null) {
        // Spotify applies the change a moment later; say so as soon as it shows.
        setTimeout(function () { sendQueue(true); }, 300);
        setTimeout(function () { sendQueue(false); }, 1500);
        setTimeout(sendState, 400);
      }
    }

    // ---- Commands ----
    function runCommand(name, arg) {
      switch (name) {
        case "play": Player.play(); return null;
        case "pause": Player.pause(); return null;
        case "next": Player.next(); return null;
        case "prev": Player.back(); return null;
        case "seek":
          if (!caps.seek) return "seek unavailable";
          if (typeof arg !== "number" || !(arg >= 0)) return "bad argument";
          Player.seek(Math.round(arg));
          return null;
        case "shuffle":
          if (!caps.shuffle) return "shuffle unavailable";
          Player.setShuffle(!!arg);
          return null;
        case "repeat":
          if (!caps.repeat) return "repeat unavailable";
          if (arg !== 0 && arg !== 1 && arg !== 2) return "bad argument";
          Player.setRepeat(arg);
          return null;
        case "setVolume": {
          if (!caps.volume) return "unavailable";
          const v = validateVolumeArg(arg);
          if (!v.ok) return v.error;
          Player.setVolume(v.level / 100);
          return null;
        }
        case "like":
          if (!caps.like) return "like unavailable";
          // Only toggle when the heart differs, so "like" on a liked track is a no-op.
          if (!!Player.getHeart() !== !!arg) Player.toggleHeart();
          return null;
      }
      return "unknown command";
    }

    function onCommand(m) {
      if (m.name === "tracks" || m.name === "playList") { onListCommand(m); return; }
      if (m.name === "cover") { onCoverCommand(m); return; }
      if (m.name === "search" || m.name === "artist") { onSearchCommand(m); return; }
      if (m.name === "lyrics") { onLyricsCommand(m); return; }
      if (m.name === "queueEdit") { onQueueEditCommand(m); return; }
      if (m.name === "playTrack" || m.name === "queueTrack") { onTrackCommand(m); return; }
      let err;
      try {
        err = runCommand(m.name, m.arg);
      } catch (e) {
        err = "failed";
        if (m.name === "like") caps.like = false;
        else if (m.name === "seek") caps.seek = false;
        else if (m.name === "shuffle") caps.shuffle = false;
        else if (m.name === "repeat") caps.repeat = false;
        else if (m.name === "setVolume") caps.volume = false;
      }
      const ack = { type: "ack", id: m.id, ok: err === null };
      if (err !== null) ack.error = err;
      send(ack);
      if (err === "failed") { sendState(); return; }
      // Spotify reports a like, shuffle or repeat change a moment after it
      // was asked for; say so as soon as it shows instead of at the next poll.
      if (err === null && m.name === "setVolume") setTimeout(sendState, 150);
      if (err === null && (m.name === "like" || m.name === "shuffle" || m.name === "repeat")) {
        setTimeout(sendState, 400);
        setTimeout(sendState, 1600);
      }
    }

    // ---- Socket ----
    if (!bridge) {
      window.addEventListener("wowify:yield", function () {
        yielded = true;
        if (retryTimer) { clearTimeout(retryTimer); retryTimer = null; }
        if (ws) { try { ws.close(); } catch (e) { /* already closed */ } }
      });
    }

    function scheduleReconnect() {
      if (yielded) return;
      if (retryTimer) clearTimeout(retryTimer);
      delay = nextBackoff(delay);
      retryTimer = setTimeout(function () { retryTimer = null; connect(0); }, delay);
    }

    // Tries PORTS[portIdx]; when nothing answers there, the next one, and
    // after the last one waits for the backoff. Never more than one socket.
    function connect(portIdx) {
      if (ws || yielded) return;
      // Over the bridge there is nothing to pair: the companion made the other end.
      const token = bridge ? "" : getToken();
      const code = bridge || token ? "" : pendingCode;
      if (!bridge && !token && !code) { setStatus("Not paired"); return; }
      const kind = bridge ? "bridge" : (token ? "token" : "code");
      let opened = false;
      let welcomed = false;
      let failure = "";
      let welcomeTimer = null;
      let sock;
      setStatus("Connecting");
      try {
        sock = bridge ? bridge.socket() : new WebSocket("ws://127.0.0.1:" + PORTS[portIdx]);
      } catch (e) {
        scheduleReconnect();
        return;
      }
      ws = sock;
      sock.onopen = function () {
        opened = true;
        const hello = { type: "hello", proto: PROTO, extVersion: EXT_VERSION, spotifyVersion: spotifyVersion() };
        if (token) hello.token = token; else if (code) hello.code = code;
        sock.send(JSON.stringify(hello));
        // A stranger on this port that never answers must not hold the socket.
        welcomeTimer = setTimeout(function () { try { sock.close(); } catch (e) { /* closing anyway */ } }, WELCOME_WAIT_MS);
      };
      sock.onmessage = function (ev) {
        let m;
        try { m = JSON.parse(ev.data); } catch (e) { return; }
        if (!m || typeof m !== "object") return;
        if (m.type === "welcome") {
          if (m.proto !== PROTO) {
            failure = "Versions differ: update WoWify and its Spotify extension";
            sock.close();
            return;
          }
          if (kind === "code" && !m.token) { failure = "Pairing failed"; sock.close(); return; }
          if (m.token && !bridge) Spicetify.LocalStorage.set(TOKEN_KEY, text(m.token));
          pendingCode = "";
          welcomed = true;
          connected = true;
          delay = 0;
          clearTimeout(welcomeTimer);
          setStatus("Connected");
          last = null;
          sendState();
          sendQueue(true);
          libGen++;
          dropSearch();
          libItems = null;
          libKey = null;
          refreshLibrary(true);
        } else if (m.type === "error") {
          failure = text(m.reason) || "Refused";
          if (kind === "token") {
            Spicetify.LocalStorage.remove(TOKEN_KEY);
            failure = "Pairing needed";
          } else if (kind === "code") {
            pendingCode = "";
          }
          // Nothing closes the companion's own line for us: close it here, so
          // a fresh one is opened and says hello again.
          if (bridge) sock.close();
        } else if (m.type === "cmd" && connected) {
          onCommand(m);
        }
      };
      sock.onerror = function () { /* onclose follows and decides */ };
      sock.onclose = function () {
        clearTimeout(welcomeTimer);
        if (ws === sock) ws = null;
        connected = false;
        last = null;
        libGen++;
        dropSearch();
        libItems = null;
        libKey = null;
        // Nothing there, or something that is not the companion: try the next port.
        if (!bridge && !welcomed && !failure && portIdx + 1 < PORTS.length) { connect(portIdx + 1); return; }
        if (failure) setStatus(failure);
        else if (!welcomed) setStatus(idleStatus());
        else setStatus("Connecting");
        if (yielded) return;
        if (bridge || getToken() || pendingCode) scheduleReconnect();
        else if (!failure) setStatus("Not paired");
      };
    }

    function restart() {
      if (retryTimer) { clearTimeout(retryTimer); retryTimer = null; }
      delay = 0;
      if (ws) {
        // onclose runs the new attempt's bookkeeping; start from there.
        const old = ws;
        old.onclose = null;
        ws = null;
        connected = false;
        try { old.close(); } catch (e) { /* already closed */ }
        libGen++;
        dropSearch();
        libItems = null;
        libKey = null;
      }
      connect(0);
    }

    function pair(raw) {
      const code = cleanCode(raw);
      if (code.length !== 6) { setStatus("Type the six-character code from the companion"); return; }
      pendingCode = code;
      if (getToken()) Spicetify.LocalStorage.remove(TOKEN_KEY);
      restart();
    }

    function forget() {
      Spicetify.LocalStorage.remove(TOKEN_KEY);
      pendingCode = "";
      if (retryTimer) { clearTimeout(retryTimer); retryTimer = null; }
      if (ws) {
        const old = ws;
        old.onclose = null;
        ws = null;
        connected = false;
        try { old.close(); } catch (e) { /* already closed */ }
      }
      last = null;
      libGen++;
      dropSearch();
      libItems = null;
      libKey = null;
      setStatus("Not paired");
    }

    // ---- Events and timers (created once; no-ops while disconnected) ----
    // onprogress fires every 100 ms and is deliberately not listened to.
    Player.addEventListener("songchange", sendState);
    Player.addEventListener("onplaypause", sendState);
    setInterval(function () {
      syncBadge(); // Spotify redraws its top bar now and then
      if (!connected) return;
      if (!last || Date.now() - last.at >= RESYNC_MS || stateChanged()) sendState();
    }, 1000);
    setInterval(function () { sendQueue(false); }, 2000);
    setInterval(function () { if (connected) refreshLibrary(false); }, LIBRARY_EVERY_MS);

    // ---- Dialog ----
    function button(label, onclick) {
      const b = document.createElement("button");
      b.textContent = label;
      b.style.cssText = "padding:6px 14px;margin-right:8px;border:0;border-radius:16px;" +
        "background:#1db954;color:#000;font-weight:600;cursor:pointer";
      b.onclick = onclick;
      return b;
    }

    function openDialog() {
      const box = document.createElement("div");
      box.style.cssText = "color:#fff;font-size:14px;line-height:1.5";
      const hint = document.createElement("p");
      hint.textContent = "Type the code shown in the WoWify companion window.";
      statusEl = document.createElement("p");
      statusEl.style.cssText = "font-weight:600;margin:8px 0";
      statusEl.textContent = statusText || idleStatus();
      const input = document.createElement("input");
      input.type = "text";
      input.maxLength = 6;
      input.placeholder = "CODE";
      input.autocomplete = "off";
      input.style.cssText = "width:110px;padding:6px 8px;margin-right:8px;font-size:16px;" +
        "letter-spacing:2px;text-transform:uppercase;color:#fff;background:#282828;" +
        "border:1px solid #535353;border-radius:4px";
      input.oninput = function () {
        const c = cleanCode(input.value);
        if (input.value !== c) input.value = c;
      };
      const row = document.createElement("div");
      row.style.cssText = "margin:8px 0";
      row.appendChild(input);
      row.appendChild(button("Pair", function () { pair(input.value); }));
      const row2 = document.createElement("div");
      row2.style.cssText = "margin-top:12px";
      row2.appendChild(button("Forget pairing", forget));
      box.appendChild(hint);
      box.appendChild(statusEl);
      box.appendChild(row);
      box.appendChild(row2);
      Spicetify.PopupModal.display({ title: "WoWify", content: box });
    }

    // The pairing dialog belongs to the Spicetify link only.
    if (!bridge) new Spicetify.Menu.Item("WoWify", false, openDialog).register();

    setStatus(idleStatus());
    connect(0);
  }

  // The adapter needs a moment to find Spotify's services; it says when the
  // host is ready.
  if (page.__wowifyAdapter && !page.__wowifyHost) page.addEventListener("wowify:host", begin, { once: true });
  else begin();
})();
