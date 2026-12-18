"use strict";
const test = require("node:test");
const assert = require("node:assert");
const fs = require("node:fs");
const path = require("node:path");
const h = require("./wowify.js");

const playerData = {
  isPaused: false,
  shuffle: true,
  repeat: 2,
  duration: 1,
  positionAsOfTimestamp: 42000,
  item: {
    uri: "spotify:track:abc",
    metadata: { title: "Song", artist_name: "Band", album_title: "Album", duration: "215000" },
  },
};
const allCaps = { seek: true, like: true, shuffle: true, repeat: true, queue: true };

test("buildState from a full Player.data", () => {
  const s = h.buildState(playerData, true, allCaps);
  assert.deepStrictEqual(s, {
    type: "state",
    playing: true,
    title: "Song",
    artist: "Band",
    coArtists: "",
    album: "Album",
    durationMs: 215000,
    positionMs: 42000,
    shuffle: true,
    repeat: 2,
    liked: true,
    can: { seek: true, like: true, shuffle: true, repeat: true, queue: true, playTrack: false, queueTrack: false, volume: false, queueEdit: false, search: false, lyrics: false },
  });
});

test("buildState names the other artists, in order, without the first or a repeat", () => {
  const md = { ...playerData.item.metadata, "artist_name:1": "Guest", "artist_name:2": " Band", "artist_name:3": "Guest", "artist_name:4": "Third" };
  const s = h.buildState({ ...playerData, item: { ...playerData.item, metadata: md } }, false, allCaps);
  assert.strictEqual(s.artist, "Band");
  assert.strictEqual(s.coArtists, "Guest, Third");
  const gap = { ...playerData.item.metadata, "artist_name:2": "Skipped" };
  assert.strictEqual(h.buildState({ ...playerData, item: { ...playerData.item, metadata: gap } }, false, allCaps).coArtists, "");
});

test("buildState prefers the live positionMs and clamps it to the duration", () => {
  assert.strictEqual(h.buildState({ ...playerData, positionMs: 1234 }, false, allCaps).positionMs, 1234);
  assert.strictEqual(h.buildState({ ...playerData, positionMs: 999999 }, false, allCaps).positionMs, 215000);
});

test("buildState with missing metadata gives empty strings", () => {
  for (const d of [undefined, null, {}, { item: {} }, { item: { metadata: {} } }]) {
    const s = h.buildState(d, undefined, undefined);
    assert.strictEqual(s.title, "");
    assert.strictEqual(s.artist, "");
    assert.strictEqual(s.album, "");
    assert.strictEqual(s.durationMs, 0);
    assert.strictEqual(s.positionMs, 0);
    assert.strictEqual(s.playing, false);
    assert.strictEqual(s.liked, false);
    assert.deepStrictEqual(s.can, { seek: false, like: false, shuffle: false, repeat: false, queue: false, playTrack: false, queueTrack: false, volume: false, queueEdit: false, search: false, lyrics: false });
    assert.ok(!("track" in s));
  }
});

test("buildState: a heart without the like capability is not liked; a paused track is not playing", () => {
  assert.strictEqual(h.buildState(playerData, true, { ...allCaps, like: false }).liked, false);
  assert.strictEqual(h.buildState({ ...playerData, isPaused: true }, false, allCaps).playing, false);
});

const entry = (title, artist, duration) => ({
  contextTrack: { uri: "spotify:track:" + title, uid: "u", metadata: { title, artist_name: artist, duration } },
  provider: "context",
  removed: [],
  blocked: [],
});

test("trimQueue reads title, artist and numeric duration", () => {
  assert.deepStrictEqual(h.trimQueue([entry("A", "X", "180000"), entry("B", "Y", "90000")]), [
    { title: "A", artist: "X", durationMs: 180000, uri: "", uid: "u", queued: false },
    { title: "B", artist: "Y", durationMs: 90000, uri: "", uid: "u", queued: false },
  ]);
});

test("trimQueue skips entries without a title and bad shapes", () => {
  const out = h.trimQueue([entry("", "X", "1"), null, {}, { contextTrack: {} }, entry("Ok", "Z", "x")]);
  assert.deepStrictEqual(out, [{ title: "Ok", artist: "Z", durationMs: 0, uri: "", uid: "u", queued: false }]);
  assert.deepStrictEqual(h.trimQueue(undefined), []);
});

test("trimQueue keeps at most 20", () => {
  const many = Array.from({ length: 80 }, (_, i) => entry("T" + i, "A", "1000"));
  const out = h.trimQueue(many);
  assert.strictEqual(out.length, 20);
  assert.strictEqual(out[19].title, "T19");
});

test("queueKey is stable for equal lists and changes on reorder", () => {
  const a = h.trimQueue([entry("A", "X", "1"), entry("B", "Y", "2")]);
  const same = h.trimQueue([entry("A", "X", "1"), entry("B", "Y", "2")]);
  const swapped = h.trimQueue([entry("B", "Y", "2"), entry("A", "X", "1")]);
  assert.strictEqual(h.queueKey(a), h.queueKey(same));
  assert.notStrictEqual(h.queueKey(a), h.queueKey(swapped));
  assert.notStrictEqual(h.queueKey(a), h.queueKey([]));
});

test("nextBackoff starts at 2000, doubles and caps at 30000", () => {
  let d = 0;
  const seen = [];
  for (let i = 0; i < 7; i++) { d = h.nextBackoff(d); seen.push(d); }
  assert.deepStrictEqual(seen, [2000, 4000, 8000, 16000, 30000, 30000, 30000]);
});

test("cleanCode uppercases, strips spaces and limits to six", () => {
  assert.strictEqual(h.cleanCode(" ab c d-2 3x9 "), "ABCD-2");
});

const pl = (name, uri, n, extra) => ({ type: "playlist", name, uri, totalLength: n, ...extra });
const al = (name, uri, artist, extra) => ({ type: "album", name, uri, artists: [{ name: artist }], ...extra });

test("flattenRootlist walks folders depth first and keeps only playlists", () => {
  const out = h.flattenRootlist([
    pl("A", "spotify:playlist:a", 3),
    { type: "folder", name: "F", items: [pl("B", "spotify:playlist:b", 4), { type: "folder", items: [pl("C", "spotify:playlist:c", 5)] }] },
    pl("D", "spotify:playlist:d", 6),
    null,
    { type: "other", uri: "x" },
  ]);
  assert.deepStrictEqual(out.map((p) => p.name), ["A", "B", "C", "D"]);
  assert.strictEqual(out[2].count, 5);
  assert.deepStrictEqual(h.flattenRootlist(undefined), []);
});

test("recentItems picks the five newest played, playlists and albums only", () => {
  const contents = [];
  for (let i = 0; i < 7; i++) contents.push(pl("P" + i, "spotify:playlist:" + i, 10 + i, { lastPlayedAt: new Date(1000 + i * 1000).toISOString() }));
  contents.push(al("Alb", "spotify:album:z", "Band", { lastPlayedAt: 9e12 }));
  contents.push(pl("Never", "spotify:playlist:n", 1));
  contents.push({ type: "artist", uri: "spotify:artist:q", name: "Q", lastPlayedAt: 9e12 });
  const out = h.recentItems(contents);
  assert.strictEqual(out.length, 5);
  assert.deepStrictEqual(out[0], { kind: "recent", name: "Alb", sub: "Band", count: 0, uri: "spotify:album:z" });
  assert.deepStrictEqual(out.slice(1).map((r) => r.name), ["P6", "P5", "P4", "P3"]);
  assert.strictEqual(out[1].count, 16);
  assert.strictEqual(out[1].sub, "");
});

test("albumItems keeps albums with the first artist, count 0", () => {
  assert.deepStrictEqual(h.albumItems([pl("P", "spotify:playlist:p", 1), al("Alb", "spotify:album:a", "Band")]), [
    { kind: "album", name: "Alb", sub: "Band", count: 0, uri: "spotify:album:a" },
  ]);
});

test("albumItems come in a stable order that does not follow play history", () => {
  const a = al("beta", "spotify:album:2", "X");
  const b = al("Alpha", "spotify:album:9", "X");
  const c = al("alpha", "spotify:album:1", "X");
  const want = ["spotify:album:1", "spotify:album:9", "spotify:album:2"];
  assert.deepStrictEqual(h.albumItems([a, b, c]).map((i) => i.uri), want);
  assert.deepStrictEqual(h.albumItems([c, a, b]).map((i) => i.uri), want);
  assert.deepStrictEqual(h.albumItems([b, c, a]).map((i) => i.uri), want);
});

test("the library key is the same when Spotify returns the albums in another order", () => {
  const contents = [al("B", "spotify:album:b", "X"), al("A", "spotify:album:a", "X"), pl("P", "spotify:playlist:p", 3)];
  const send = (c) => h.assembleLibrary(h.recentItems(c), null, [], h.albumItems(c));
  assert.strictEqual(h.libraryKey(send(contents)), h.libraryKey(send([contents[1], contents[2], contents[0]])));
});

test("libraryKey sees an album's artist change", () => {
  const row = { kind: "album", name: "A", sub: "X", count: 0, uri: "u:a" };
  assert.notStrictEqual(h.libraryKey([row]), h.libraryKey([{ ...row, sub: "Y" }]));
});

test("holdRecents keeps the recent rows as first sent while the key is unchanged", () => {
  const rec = (n) => ({ kind: "recent", name: n, sub: "", count: 1, uri: "u:" + n });
  const rest = [{ kind: "playlist", name: "P", sub: "", count: 3, uri: "u:p" }];
  const prev = [rec("r1"), rec("r2"), ...rest];
  const same = [rec("r9"), ...rest.map((r) => ({ ...r, count: 4 }))];
  assert.deepStrictEqual(h.holdRecents(same, prev), [rec("r1"), rec("r2"), { ...rest[0], count: 4 }]);
  const changed = [rec("r9"), { ...rest[0], name: "P2" }];
  assert.strictEqual(h.holdRecents(changed, prev), changed);
  assert.strictEqual(h.holdRecents(same, null), same);
});

test("a failed section read re-uses the last good read; a first failure gives null", async () => {
  const store = {};
  assert.strictEqual(await h.readSection(store, "x", async () => { throw new Error("no"); }), null);
  assert.deepStrictEqual(await h.readSection(store, "x", async () => [1, 2]), [1, 2]);
  assert.deepStrictEqual(await h.readSection(store, "x", async () => { throw new Error("no"); }), [1, 2]);
  assert.deepStrictEqual(await h.readSection(store, "x", async () => []), []);
  assert.deepStrictEqual(await h.readSection(store, "x", async () => { throw new Error("no"); }), []);
});

test("a briefly empty user name falls back to the last known one", () => {
  const store = {};
  assert.strictEqual(h.rememberUser(store, ""), "");
  assert.strictEqual(h.rememberUser(store, "me"), "me");
  assert.strictEqual(h.rememberUser(store, ""), "me");
  assert.strictEqual(h.rememberUser(store, "you"), "you");
});

test("likedItem needs a user name", () => {
  assert.deepStrictEqual(h.likedItem(596, "me"), { kind: "liked", name: "Liked Songs", sub: "", count: 596, uri: "spotify:user:me:collection" });
  assert.strictEqual(h.likedItem(5, undefined), null);
  assert.strictEqual(h.likedItem(5, ""), null);
});

test("clipBytes cuts on a character boundary", () => {
  assert.strictEqual(h.clipBytes("abcdef", 4), "abcd");
  assert.strictEqual(h.clipBytes("h\u00e9llo", 2), "h"); // the accented letter is 2 bytes
  assert.strictEqual(h.clipBytes("h\u00e9llo", 3), "h\u00e9");
  assert.strictEqual(h.clipBytes("\u{1F3B5}\u{1F3B5}", 7), "\u{1F3B5}");
  assert.strictEqual(h.clipBytes("\u65e5\u672c", 5), "\u65e5");
  assert.strictEqual(h.byteLen("\u65e5a"), 4);
});

test("assembleLibrary orders sections, clips text and omits missing ones", () => {
  const long = "x".repeat(100);
  const items = h.assembleLibrary(
    [{ kind: "recent", name: "R", sub: "", count: 1, uri: "u:r" }],
    { kind: "liked", name: "Liked Songs", sub: "", count: 9, uri: "u:l" },
    [{ kind: "playlist", name: long, sub: "", count: 2, uri: "u:p" }],
    [{ kind: "album", name: "A", sub: long, count: 0, uri: "u:a" }]
  );
  assert.deepStrictEqual(items.map((i) => i.kind), ["recent", "liked", "playlist", "album"]);
  assert.strictEqual(items[2].name.length, 64);
  assert.strictEqual(items[3].sub.length, 40);
  assert.deepStrictEqual(h.assembleLibrary(null, null, null, null), []);
});

test("assembleLibrary caps at 300 items and under 60000 bytes", () => {
  const many = Array.from({ length: 500 }, (_, i) => ({ kind: "playlist", name: "P" + i, sub: "", count: i, uri: "spotify:playlist:" + i }));
  const capped = h.assembleLibrary([], null, many, []);
  assert.strictEqual(capped.length, 300);
  assert.strictEqual(capped[299].name, "P299");

  const fat = Array.from({ length: 300 }, (_, i) => ({ kind: "playlist", name: "\u65e5".repeat(40) + i, sub: "", count: 0, uri: "spotify:playlist:" + "u".repeat(200) + i }));
  const out = h.assembleLibrary([], null, fat, []);
  assert.ok(out.length < 300 && out.length > 100);
  assert.ok(Buffer.byteLength(JSON.stringify({ type: "library", items: out })) < 60000);
  assert.strictEqual(out[out.length - 1].uri, fat[out.length - 1].uri);
});

test("coverKey is the first 12 hex digits of FNV-1a 64 over the address", () => {
  assert.strictEqual(h.coverKey("a"), "af63dc4c8601");
  assert.strictEqual(h.coverKey(""), "cbf29ce48422");
  assert.match(h.coverKey("https://i.scdn.co/image/ab67616d0000b273"), /^[0-9a-f]{12}$/);
  assert.notStrictEqual(h.coverKey("https://i.scdn.co/image/x"), h.coverKey("https://i.scdn.co/image/y"));
});

test("assembleLibrary gives art items a ck, never sends the address, and libraryKey ignores it", () => {
  const mk = (cover) => [{ kind: "playlist", name: "P", sub: "", count: 1, uri: "u:p", cover }, { kind: "playlist", name: "Q", sub: "", count: 1, uri: "u:q" }];
  const a = h.assembleLibrary([], null, mk("https://i.scdn.co/image/one"), []);
  const b = h.assembleLibrary([], null, mk("https://i.scdn.co/image/two"), []);
  assert.strictEqual(a[0].art, true);
  assert.strictEqual(a[0].ck, h.coverKey("https://i.scdn.co/image/one"));
  assert.notStrictEqual(a[0].ck, b[0].ck);
  assert.ok(!("ck" in a[1]) && !("art" in a[1]));
  assert.ok(!JSON.stringify(a).includes("scdn"));
  assert.strictEqual(h.libraryKey(a), h.libraryKey(b));
});

test("libraryKey ignores recents and counts, sees renames and reorders", () => {
  const base = [
    { kind: "recent", name: "R", sub: "", count: 1, uri: "u:r" },
    { kind: "liked", name: "Liked Songs", sub: "", count: 5, uri: "u:l" },
    { kind: "playlist", name: "P", sub: "", count: 3, uri: "u:p" },
  ];
  const k = h.libraryKey(base);
  const moved = [{ kind: "recent", name: "Other", sub: "", count: 9, uri: "u:o" }, { ...base[1], count: 6 }, { ...base[2], count: 4 }];
  assert.strictEqual(h.libraryKey(moved), k);
  assert.notStrictEqual(h.libraryKey([base[0], base[1], { ...base[2], name: "P2" }]), k);
  assert.notStrictEqual(h.libraryKey([base[2], base[1]]), k);
});

test("mapTrack reads the playlist shape and the album query shape", () => {
  assert.deepStrictEqual(h.mapTrack({ name: "S", artists: [{ name: "A" }, { name: "B" }], duration: { milliseconds: 1234 } }), { title: "S", artist: "A", durationMs: 1234 });
  assert.deepStrictEqual(
    h.mapTrack({ track: { name: "T", artists: { items: [{ profile: { name: "Z" } }] }, duration: { totalMilliseconds: 99 } } }),
    { title: "T", artist: "Z", durationMs: 99 }
  );
  assert.strictEqual(h.mapTrack({}), null);
  assert.strictEqual(h.mapTrack(null), null);
  assert.deepStrictEqual(h.mapTrack({ name: "N" }), { title: "N", artist: "", durationMs: 0 });
});

test("parsePage reads a playlist page", () => {
  assert.deepStrictEqual(h.parsePage({ items: [{ name: "S", artists: [{ name: "A" }], duration: { milliseconds: 5 } }], totalLength: 40 }), {
    total: 40,
    tracks: [{ title: "S", artist: "A", durationMs: 5 }],
  });
  assert.strictEqual(h.parsePage({}), null);
});

test("parseAlbumTracks reads both plausible shapes and refuses others", () => {
  const t = { track: { name: "T", artists: { items: [{ profile: { name: "Z" } }] }, duration: { totalMilliseconds: 7 } } };
  const want = { total: 12, tracks: [{ title: "T", artist: "Z", durationMs: 7 }] };
  assert.deepStrictEqual(h.parseAlbumTracks({ data: { albumUnion: { tracksV2: { totalCount: 12, items: [t] } } } }), want);
  assert.deepStrictEqual(h.parseAlbumTracks({ data: { albumUnion: { tracks: { totalCount: 12, items: [t] } } } }), want);
  assert.deepStrictEqual(h.parseAlbumTracks({ tracks: { totalCount: 12, items: [t] } }), want);
  assert.strictEqual(h.parseAlbumTracks({ data: { albumUnion: {} } }), null);
  assert.strictEqual(h.parseAlbumTracks(null), null);
});

test("listSource tells liked, album and playlist addresses apart", () => {
  assert.strictEqual(h.listSource("spotify:user:me:collection", "me"), "liked");
  assert.strictEqual(h.listSource("spotify:user:me:collection", ""), "playlist");
  assert.strictEqual(h.listSource("spotify:album:a", "me"), "album");
  assert.strictEqual(h.listSource("spotify:playlist:p", "me"), "playlist");
});

test("validateListArg checks the address against the last library and clamps", () => {
  const lib = [{ uri: "spotify:playlist:p" }, { uri: "spotify:album:a" }];
  assert.deepStrictEqual(h.validateListArg("tracks", { uri: "spotify:playlist:p", offset: 20, limit: 10 }, lib), { ok: true, uri: "spotify:playlist:p", offset: 20, limit: 10 });
  assert.strictEqual(h.validateListArg("tracks", { uri: "spotify:playlist:p", limit: 500 }, lib).limit, 50);
  assert.strictEqual(h.validateListArg("tracks", { uri: "spotify:playlist:p", limit: 0 }, lib).limit, 1);
  assert.strictEqual(h.validateListArg("tracks", { uri: "spotify:playlist:p" }, lib).offset, 0);
  assert.deepStrictEqual(h.validateListArg("tracks", { uri: "spotify:playlist:zzz" }, lib), { ok: false, error: "unknown list" });
  assert.deepStrictEqual(h.validateListArg("tracks", { uri: "spotify:playlist:p" }, null), { ok: false, error: "unknown list" });
  assert.strictEqual(h.validateListArg("tracks", { uri: "spotify:playlist:p", offset: -1 }, lib).ok, false);
  assert.strictEqual(h.validateListArg("tracks", { uri: "spotify:playlist:p", limit: "5" }, lib).ok, false);
  assert.strictEqual(h.validateListArg("tracks", "spotify:playlist:p", lib).error, "bad argument");
  assert.strictEqual(h.validateListArg("playList", { uri: "spotify:album:a", index: 3 }, lib).index, 3);
  assert.strictEqual(h.validateListArg("playList", { uri: "spotify:album:a" }, lib).index, -1);
  assert.strictEqual(h.validateListArg("playList", { uri: "spotify:album:a", index: -4 }, lib).index, -1);
  assert.strictEqual(h.validateListArg("playList", { uri: "spotify:album:a", index: 1.5 }, lib).ok, false);
});

test("withTimeout passes results and errors through and rejects when it hangs", async () => {
  assert.strictEqual(await h.withTimeout(Promise.resolve(5), 50), 5);
  await assert.rejects(h.withTimeout(Promise.reject(new Error("boom")), 50), /boom/);
  await assert.rejects(h.withTimeout(new Promise(() => {}), 20), /timeout/);
});

test("constants", () => {
  assert.deepStrictEqual(h.PORTS, [47611, 47612, 47613, 47614, 47615]);
  assert.strictEqual(h.PROTO, 1);
});

test("the file has no dynamic code and no URL but the companion's and Spotify's own servers", () => {
  const raw = fs.readFileSync(path.join(__dirname, "wowify.js"), "utf8");
  // The one exception: the name of the SVG format, which the mark in Spotify's top bar is drawn
  // with. It is a name the browser knows, not an address; nothing is ever asked of it.
  const svgName = '"http://www.w3.org/2000/svg"';
  assert.strictEqual(raw.split(svgName).length, 2, "the SVG format's name appears exactly once");
  const src = raw.replace(svgName, '""');
  for (const bad of ["eval(", "new Function", "innerHTML", "http://", "import("]) {
    assert.ok(!src.includes(bad), "wowify.js must not contain " + bad);
  }
  // api.spotify.com is Spotify's own Web API, asked through Spotify's client (Spicetify.CosmosAsync)
  // only as the fallback of a search the user made from the game.
  // spclient.wg.spotify.com/color-lyrics is where Spotify's client reads a song's lyrics, asked
  // the same way and only while the Lyrics tab is open in the game.
  const allowed = ["ws://127.0.0.1", "https://i.scdn.co/image/", "https://mosaic.scdn.co/300/", "https://api.spotify.com/v1/", "https://spclient.wg.spotify.com/color-lyrics/v2/track/"];
  for (const m of src.matchAll(/\b[a-z]+:\/\/[^"'\s]*/g)) {
    assert.ok(allowed.some((a) => m[0].startsWith(a)), "unexpected URL " + m[0]);
  }
});

test("imageUrl turns the three address forms into https addresses", () => {
  assert.strictEqual(h.imageUrl("spotify:image:ab67706c0000da84"), "https://i.scdn.co/image/ab67706c0000da84");
  assert.strictEqual(h.imageUrl("spotify:mosaic:aa:bb:cc:dd"), "https://mosaic.scdn.co/300/aabbccdd");
  assert.strictEqual(h.imageUrl("https://image-cdn-ak.spotifycdn.com/image/x"), "https://image-cdn-ak.spotifycdn.com/image/x");
  assert.strictEqual(h.imageUrl("https://i.scdn.co/image/x"), "https://i.scdn.co/image/x");
});

test("imageUrl refuses anything else", () => {
  for (const bad of [
    "", undefined, null, 5, "spotify:image:", "spotify:image:a/b", "spotify:image:a:b",
    "spotify:mosaic:a:b:c", "spotify:mosaic:a:b:c:d:e", "spotify:mosaic:a:b:c:",
    "http://i.scdn.co/image/x", "https://example.com/x", "https://scdn.co/x",
    "https://evil.com/.scdn.co", "https://i.scdn.co.evil.com/x", "https://evilscdn.co/x",
    "https://u:p@i.scdn.co/x", "https://i.scdn.co@evil.com/x", "ftp://i.scdn.co/x", "data:image/png;base64,AAAA",
  ]) {
    assert.strictEqual(h.imageUrl(bad), null, String(bad));
  }
});

test("coverUrl prefers the standard entry, else the first with an address", () => {
  const std = "https://i.scdn.co/image/std";
  assert.strictEqual(h.coverUrl([{ url: "spotify:image:aa" }, { url: "spotify:image:std", label: "standard" }]), "https://i.scdn.co/image/std");
  assert.strictEqual(h.coverUrl([{ label: "small" }, { url: "spotify:image:bb" }, { url: "spotify:image:cc", label: "x" }]), "https://i.scdn.co/image/bb");
  assert.strictEqual(h.coverUrl([{ url: std, label: "standard" }]), std);
  assert.strictEqual(h.coverUrl([{ url: "https://example.com/x" }]), null);
  assert.strictEqual(h.coverUrl([null, {}, { url: "" }]), null);
  assert.strictEqual(h.coverUrl(undefined), null);
  assert.strictEqual(h.coverUrl([]), null);
});

test("library items carry art for playlists and albums with a usable picture, and art is not in the change key", () => {
  const withImg = { type: "playlist", uri: "spotify:playlist:p", name: "P", totalLength: 3, images: [{ url: "spotify:image:aa" }], lastPlayedAt: 5000 };
  const noImg = { type: "playlist", uri: "spotify:playlist:q", name: "Q", totalLength: 1, images: [{ url: "https://example.com/x" }] };
  const album = { type: "album", uri: "spotify:album:a", name: "A", artists: [{ name: "B" }], images: [{ url: "spotify:image:zz" }], lastPlayedAt: 6000 };
  const recent = h.recentItems([withImg, album]);
  const lists = h.playlistItems([withImg, noImg]);
  const albums = h.albumItems([album]);
  const items = h.assembleLibrary(recent, null, lists, albums);
  assert.deepStrictEqual(items.map((i) => i.art), [true, true, true, undefined, true]);
  assert.ok(!JSON.stringify(items).includes("scdn"));
  assert.deepStrictEqual(h.coverMap([].concat(recent, lists, albums), items), {
    "spotify:playlist:p": "https://i.scdn.co/image/aa",
    "spotify:album:a": "https://i.scdn.co/image/zz",
  });
  const plain = items.map((i) => ({ ...i, art: undefined }));
  assert.strictEqual(h.libraryKey(items), h.libraryKey(plain));
  assert.strictEqual(h.libraryKey(items), h.libraryKey(items.map((i) => ({ ...i, art: true }))));
});

test("validateListArg for cover needs a listed address with art", () => {
  const lib = [{ kind: "playlist", uri: "u:a", name: "A", art: true }, { kind: "playlist", uri: "u:b", name: "B" }];
  assert.deepStrictEqual(h.validateListArg("cover", { uri: "u:a" }, lib), { ok: true, uri: "u:a" });
  assert.strictEqual(h.validateListArg("cover", { uri: "u:b" }, lib).ok, false);
  assert.strictEqual(h.validateListArg("cover", { uri: "u:zz" }, lib).error, "unknown list");
  assert.strictEqual(h.validateListArg("cover", { uri: 4 }, lib).ok, false);
  assert.strictEqual(h.validateListArg("cover", { uri: "u:a" }, null).ok, false);
});

test("jpegOfDataUrl takes the text of a JPEG address and nothing else", () => {
  assert.strictEqual(h.jpegOfDataUrl("data:image/jpeg;base64,/9j/4AAQ"), "/9j/4AAQ");
  assert.strictEqual(h.jpegOfDataUrl("data:image/jpeg;base64,QUI="), "QUI=");
  assert.strictEqual(h.jpegOfDataUrl("data:image/png;base64,iVBORw0K"), null);
  assert.strictEqual(h.jpegOfDataUrl("data:,"), null);
  assert.strictEqual(h.jpegOfDataUrl("data:image/jpeg;base64,"), null);
  assert.strictEqual(h.jpegOfDataUrl("data:image/jpeg;base64,ab cd"), null);
  assert.strictEqual(h.jpegOfDataUrl(null), null);
});

test("base64Bytes counts the bytes a base64 text stands for", () => {
  for (const n of [1, 2, 3, 4, 5, 255, 4096]) {
    assert.strictEqual(h.base64Bytes(h.toBase64(new Uint8Array(n))), n);
  }
});

test("centreSquare takes the middle of a non-square image", () => {
  assert.deepStrictEqual(h.centreSquare(300, 300), { sx: 0, sy: 0, size: 300 });
  assert.deepStrictEqual(h.centreSquare(400, 200), { sx: 100, sy: 0, size: 200 });
  assert.deepStrictEqual(h.centreSquare(200, 301), { sx: 0, sy: 50, size: 200 });
});

test("toBase64 matches Buffer, empty and large inputs", () => {
  assert.strictEqual(h.toBase64(new Uint8Array(0)), "");
  const small = Uint8Array.from([0, 1, 2, 250, 255]);
  assert.strictEqual(h.toBase64(small), Buffer.from(small).toString("base64"));
  const big = new Uint8Array(1000000).map((_, i) => (i * 31) & 255);
  assert.strictEqual(h.toBase64(big), Buffer.from(big).toString("base64"));
});

test("the cover size bound leaves room for its base64 inside the 64 KiB message cap", () => {
  assert.strictEqual(h.COVER_MAX_BYTES, 40 * 1024);
  assert.ok(Math.ceil(h.COVER_MAX_BYTES / 3) * 4 + 200 < 64 * 1024);
});

test("fetchCoverResponse refuses a redirect that ended off the image hosts", async () => {
  const reply = (url) => async () => ({ ok: true, url });
  const good = await h.fetchCoverResponse(reply("https://i.scdn.co/image/x"), "https://i.scdn.co/image/x");
  assert.strictEqual(good.url, "https://i.scdn.co/image/x");
  for (const url of ["https://evil.example/x.jpg", "http://i.scdn.co/image/x", "https://i.scdn.co.evil.example/x", "", undefined]) {
    await assert.rejects(h.fetchCoverResponse(reply(url), "https://i.scdn.co/image/x"), /fetch failed/, String(url));
  }
  await assert.rejects(h.fetchCoverResponse(async () => ({ ok: false, url: "https://i.scdn.co/image/x" }), "https://i.scdn.co/image/x"), /fetch failed/);
});

const ID = "4uLU6hMCjMI75M1A2tKUQC";
const URI = "spotify:track:" + ID;

test("trackUri accepts only spotify:track: plus 22 letters or digits", () => {
  assert.strictEqual(h.trackUri(URI), URI);
  for (const bad of ["", "spotify:track:abc", URI + "x", "spotify:episode:" + ID, "spotify:local:a:b:c:1", "spotify:ad:" + ID,
    "spotify:track:" + ID.slice(0, 21) + "-", "spotify:track:" + ID + "\n", undefined, null, 5, {}]) {
    assert.strictEqual(h.trackUri(bad), "", String(bad));
  }
});

test("buildState names the playing track only when it is a track", () => {
  assert.strictEqual(h.buildState({ ...playerData, item: { ...playerData.item, uri: URI } }, false, allCaps).track, URI);
  assert.ok(!("track" in h.buildState(playerData, false, allCaps)));
  assert.ok(!("track" in h.buildState({ ...playerData, item: { uri: "spotify:episode:" + ID, metadata: {} } }, false, allCaps)));
  assert.strictEqual(h.buildState(playerData, false, { ...allCaps, playTrack: true, queueTrack: true }).can.playTrack, true);
});

test("track rows carry uri only for real tracks", () => {
  assert.deepStrictEqual(h.mapTrack({ name: "S", uri: URI, artists: [{ name: "A" }], duration: { milliseconds: 1 } }), { title: "S", artist: "A", durationMs: 1, uri: URI });
  assert.deepStrictEqual(h.mapTrack({ track: { name: "T", uri: URI } }), { title: "T", artist: "", durationMs: 0, uri: URI });
  assert.ok(!("uri" in h.mapTrack({ name: "S", uri: "spotify:local:a:b:c:9" })));
});

test("a 40-row page with uris stays inside the message limits", () => {
  const items = Array.from({ length: 40 }, (_, i) => ({ name: "T".repeat(100), artists: [{ name: "A".repeat(100) }], uri: "spotify:track:" + String(i).padStart(22, "0"), duration: { milliseconds: 1 } }));
  const page = h.parsePage({ items, totalLength: 40 });
  const bytes = h.byteLen(JSON.stringify({ type: "tracks", id: 1, total: 40, offset: 0, tracks: page.tracks }));
  assert.ok(bytes < 60000, String(bytes));
});

test("validateTrackArg", () => {
  assert.deepStrictEqual(h.validateTrackArg("playTrack", { uri: URI, positionMs: 5000 }), { ok: true, uri: URI, positionMs: 5000 });
  assert.strictEqual(h.validateTrackArg("playTrack", { uri: URI }).positionMs, 0);
  assert.strictEqual(h.validateTrackArg("playTrack", { uri: URI, positionMs: 86400000 }).ok, true);
  for (const a of [{ uri: URI, positionMs: -1 }, { uri: URI, positionMs: 86400001 }, { uri: URI, positionMs: 1.5 }, { uri: URI, positionMs: "5" },
    { uri: "spotify:track:short" }, { uri: "spotify:playlist:" + ID }, null, "x", {}]) {
    assert.strictEqual(h.validateTrackArg("playTrack", a).ok, false, JSON.stringify(a));
  }
  assert.deepStrictEqual(h.validateTrackArg("queueTrack", { uri: URI }), { ok: true, uri: URI });
  assert.strictEqual(h.validateTrackArg("queueTrack", { uri: "nope" }).ok, false);
});

const URI2 = "spotify:track:" + "b".repeat(22);
const RELINKED = "spotify:track:" + "c".repeat(22);
const trackId = (i) => "spotify:track:" + String(i).padStart(22, "0");

// A fake player with a virtual clock. opts: cur (item before play), lag (ms
// until the played track shows), never (play shows a non-track item), relink
// (address shown instead of the asked one), reject, paused, pos (progress in
// ms), onSleep(t) (runs after every virtual sleep).
function fakePlayer(opts) {
  const log = [];
  let t = 0;
  let cur = opts.cur || "";
  let pending = null;
  const state = { paused: !!opts.paused };
  const deps = {
    play: async (uri) => {
      log.push("play " + uri);
      if (opts.reject) throw new Error("no");
      pending = opts.never ? "spotify:track:other" + "0".repeat(10) : opts.relink || uri;
      if (!opts.lag) cur = pending;
    },
    current: () => { if (opts.lag && pending && t >= opts.lag) cur = pending; return cur; },
    position: () => opts.pos || 0,
    paused: () => state.paused,
    resume: () => { log.push("resume"); state.paused = false; },
    seek: (ms) => log.push("seek " + ms),
    sleep: async (ms) => { t += ms; if (opts.onSleep) opts.onSleep(t); },
    now: () => t,
  };
  return { deps, log };
}

async function run(f, v) {
  const s = h.createStarter(f.deps);
  await s.start(v);
  return s;
}

test("a track is played, then seeked past 1500 ms", async () => {
  const f = fakePlayer({});
  await run(f, { uri: URI, positionMs: 9000 });
  assert.deepStrictEqual(f.log, ["play " + URI, "seek 9000"]);
});

test("a start near the top is not seeked", async () => {
  const f = fakePlayer({});
  await run(f, { uri: URI, positionMs: 1500 });
  assert.deepStrictEqual(f.log, ["play " + URI]);
});

test("the sequence waits for the player to report the track", async () => {
  const f = fakePlayer({ lag: 700 });
  await run(f, { uri: URI, positionMs: 4000 });
  assert.deepStrictEqual(f.log, ["play " + URI, "seek 4000"]);
});

test("the sequence gives up after 3 s when the track never plays", async () => {
  const f = fakePlayer({ never: true });
  await run(f, { uri: URI, positionMs: 4000 });
  assert.deepStrictEqual(f.log, ["play " + URI]);
});

test("a rejected play is swallowed", async () => {
  const f = fakePlayer({ reject: true });
  await run(f, { uri: URI, positionMs: 4000 });
  assert.deepStrictEqual(f.log, ["play " + URI]);
});

test("a newer start supersedes an older one: its late seek never fires", async () => {
  const f = fakePlayer({ lag: 500 });
  const s = h.createStarter(f.deps);
  const first = s.start({ uri: URI, positionMs: 4000 });
  const second = s.start({ uri: URI2, positionMs: 7000 });
  await Promise.all([first, second]);
  assert.ok(!f.log.includes("seek 4000"), f.log.join(","));
  assert.ok(f.log.includes("seek 7000"), f.log.join(","));
});

test("a superseded sequence stops after a poll step", async () => {
  let s;
  const f = fakePlayer({ lag: 700, onSleep: (t) => { if (t === 300) s.start({ uri: URI2, positionMs: 0 }); } });
  s = h.createStarter(f.deps);
  await s.start({ uri: URI, positionMs: 4000 });
  assert.ok(!f.log.includes("seek 4000"), f.log.join(","));
});

test("the current track is not played again: seek, no play", async () => {
  const f = fakePlayer({ cur: URI, pos: 100 });
  await run(f, { uri: URI, positionMs: 9000 });
  assert.deepStrictEqual(f.log, ["seek 9000"]);
});

test("the current track resumes when paused", async () => {
  const f = fakePlayer({ cur: URI, pos: 100, paused: true });
  await run(f, { uri: URI, positionMs: 9000 });
  assert.deepStrictEqual(f.log, ["seek 9000", "resume"]);
});

test("the current track near the top is left alone unless far ahead", async () => {
  let f = fakePlayer({ cur: URI, pos: 2000 });
  await run(f, { uri: URI, positionMs: 0 });
  assert.deepStrictEqual(f.log, []);
  f = fakePlayer({ cur: URI, pos: 3001 });
  await run(f, { uri: URI, positionMs: 0 });
  assert.deepStrictEqual(f.log, ["seek 0"]);
});

test("a relinked track is taken for the asked one and reported under its address", async () => {
  const f = fakePlayer({ cur: URI2, relink: RELINKED });
  const s = await run(f, { uri: URI, positionMs: 5000 });
  assert.deepStrictEqual(f.log, ["play " + URI, "seek 5000"]);
  assert.strictEqual(s.reported(RELINKED), URI);
  assert.strictEqual(s.reported(URI2), URI2);
});

test("a relinked track already playing is not played again", async () => {
  const f = fakePlayer({ cur: URI2, relink: RELINKED });
  const s = await run(f, { uri: URI, positionMs: 5000 });
  f.deps.current = () => RELINKED;
  f.log.length = 0;
  await s.start({ uri: URI, positionMs: 6000 });
  assert.deepStrictEqual(f.log, ["seek 6000"]);
});

test("only the last 20 relinked pairs are kept", async () => {
  let n = 0;
  let cur = URI2;
  const deps = Object.assign({}, fakePlayer({}).deps, {
    play: async () => { n++; cur = trackId(1000 + n); },
    current: () => cur,
  });
  const st = h.createStarter(deps);
  for (let i = 0; i < 21; i++) { cur = URI2; await st.start({ uri: trackId(i), positionMs: 0 }); }
  assert.strictEqual(st.reported(trackId(1001)), trackId(1001)); // the oldest pair is gone
  assert.strictEqual(st.reported(trackId(1002)), trackId(1));
  assert.strictEqual(st.reported(trackId(1021)), trackId(20));
});

test("a row's title and artist are clipped to 120 characters, whole code points", () => {
  const raw = { name: "\u{1D11E}".repeat(130), artists: [{ name: "a".repeat(500) }], duration: { milliseconds: 1 } };
  const row = h.mapTrack(raw);
  assert.strictEqual(Array.from(row.title).length, 120);
  assert.ok(!/[\ud800-\udbff](?![\udc00-\udfff])/.test(row.title));
  assert.strictEqual(row.artist.length, 120);
});

test("a 40-row page of 1000-character names stays inside the message limits", () => {
  for (const ch of ["\u{1D11E}", "x", "€"]) {
    const items = Array.from({ length: 40 }, (_, i) => ({ name: ch.repeat(1000), artists: [{ name: ch.repeat(1000) }], uri: trackId(i), duration: { milliseconds: 1 } }));
    const page = h.parsePage({ items, totalLength: 40 });
    const bytes = h.byteLen(JSON.stringify({ type: "tracks", id: 1, total: 40, offset: 0, tracks: page.tracks }));
    assert.ok(bytes < 60000, String(bytes));
  }
});

// ---- Volume and queue editing ----

const T1 = "spotify:track:" + "a".repeat(22);
const T2 = "spotify:track:" + "b".repeat(22);
const T3 = "spotify:track:" + "c".repeat(22);
const T4 = "spotify:track:" + "d".repeat(22);

test("volumeLevel maps 0..1 to a whole 0..100 and rejects non-numbers", () => {
  assert.strictEqual(h.volumeLevel(0), 0);
  assert.strictEqual(h.volumeLevel(0.5), 50);
  assert.strictEqual(h.volumeLevel(0.333), 33);
  assert.strictEqual(h.volumeLevel(1), 100);
  assert.strictEqual(h.volumeLevel(1.7), 100);
  assert.strictEqual(h.volumeLevel(-1), 0);
  for (const v of [undefined, null, "0.5", NaN, Infinity]) assert.strictEqual(h.volumeLevel(v), null);
});

test("buildState carries volume only with the capability and a usable level", () => {
  const caps = { ...allCaps, volume: true, queueEdit: true };
  const s = h.buildState({ ...playerData, volume: 0.25 }, false, caps);
  assert.strictEqual(s.volume, 25);
  assert.strictEqual(s.can.volume, true);
  assert.strictEqual(s.can.queueEdit, true);
  assert.ok(!("volume" in h.buildState({ ...playerData, volume: 0.25 }, false, allCaps)));
  // No level yet (startup): the state neither carries one nor claims the capability.
  const none = h.buildState(playerData, false, caps);
  assert.ok(!("volume" in none));
  assert.strictEqual(none.can.volume, false);
  assert.strictEqual(none.can.queueEdit, true);
  assert.strictEqual(h.buildState({ ...playerData, volume: "x" }, false, caps).can.volume, false);
  assert.strictEqual(h.buildState({ ...playerData, volume: 0 }, false, caps).can.volume, true);
});

test("validateVolumeArg takes whole numbers 0..100 only", () => {
  assert.deepStrictEqual(h.validateVolumeArg({ level: 0 }), { ok: true, level: 0 });
  assert.deepStrictEqual(h.validateVolumeArg({ level: 100 }), { ok: true, level: 100 });
  for (const a of [undefined, null, 5, {}, { level: -1 }, { level: 101 }, { level: 50.5 }, { level: "50" }, { level: NaN }]) {
    assert.deepStrictEqual(h.validateVolumeArg(a), { ok: false, error: "bad argument" });
  }
});

test("queueUri accepts tracks, episodes and local files only", () => {
  assert.strictEqual(h.queueUri(T1), T1);
  assert.strictEqual(h.queueUri("spotify:episode:" + "E".repeat(22)), "spotify:episode:" + "E".repeat(22));
  assert.strictEqual(h.queueUri("spotify:local:Artist:Album:Title:215"), "spotify:local:Artist:Album:Title:215");
  for (const v of ["", "spotify:track:short", "spotify:album:" + "a".repeat(22), "https://x", "spotify:local:a b", "spotify:local:", undefined, 5]) {
    assert.strictEqual(h.queueUri(v), "");
  }
});

test("trimQueue keeps identity and says whether a row was queued by the user", () => {
  const rows = h.trimQueue([
    { contextTrack: { uri: T1, uid: "u1", metadata: { title: "A", artist_name: "X", duration: "1" } }, provider: "queue" },
    { contextTrack: { uri: T2, uid: "u2", metadata: { title: "B", artist_name: "Y", duration: "2" } }, provider: "context" },
  ]);
  assert.deepStrictEqual(rows.map((r) => [r.uri, r.uid, r.queued]), [[T1, "u1", true], [T2, "u2", false]]);
  assert.deepStrictEqual(h.queueWire(rows)[0], { title: "A", artist: "X", durationMs: 1, uri: T1 });
  assert.notStrictEqual(h.queueKey(rows), h.queueKey([{ ...rows[0], uri: T3 }, rows[1]]));
});

test("validateQueueEditArg checks op, positions and address", () => {
  assert.deepStrictEqual(h.validateQueueEditArg({ op: "remove", index: 2, uri: T1 }), { ok: true, op: "remove", index: 2, to: 0, uri: T1 });
  assert.deepStrictEqual(h.validateQueueEditArg({ op: "move", index: 3, to: 0, uri: T1 }), { ok: true, op: "move", index: 3, to: 0, uri: T1 });
  assert.deepStrictEqual(h.validateQueueEditArg({ op: "clear" }), { ok: true, op: "clear", index: 0, to: 0, uri: "" });
  const bad = { ok: false, error: "bad argument" };
  for (const a of [
    undefined, null, {}, { op: "swap", index: 0, uri: T1 }, { op: "remove", uri: T1 },
    { op: "remove", index: -1, uri: T1 }, { op: "remove", index: 10, uri: T1 }, { op: "remove", index: 1.5, uri: T1 },
    { op: "remove", index: "1", uri: T1 }, { op: "remove", index: 1 }, { op: "remove", index: 1, uri: "spotify:album:" + "a".repeat(22) },
    { op: "move", index: 1, uri: T1 }, { op: "move", index: 1, to: 10, uri: T1 }, { op: "move", index: 2, to: 2, uri: T1 },
  ]) {
    assert.deepStrictEqual(h.validateQueueEditArg(a), bad, JSON.stringify(a));
  }
});

// A fake Spicetify whose queue is rows 1..4 and which records every call.
function fakeSpicetify(parts) {
  const calls = [];
  const rec = (name) => (...a) => { calls.push([name, ...a]); return Promise.resolve(); };
  const S = { Player: { next: rec("next") }, Platform: { PlayerAPI: {} } };
  for (const p of parts) {
    if (p === "removeFromQueue") S.removeFromQueue = rec("removeFromQueue");
    else if (p === "pa.removeFromQueue") S.Platform.PlayerAPI.removeFromQueue = rec("pa.removeFromQueue");
    else S.Platform.PlayerAPI[p] = rec(p);
  }
  return { S, calls };
}
const rowsOf = () => [T1, T2, T3, T4].map((u, i) => ({ title: "t" + i, artist: "", durationMs: 1, uri: u, uid: "u" + i, queued: i === 0 }));
const call = (fn) => Promise.resolve().then(fn);
const id = (i) => ({ uri: rowsOf()[i].uri, uid: "u" + i });
const noSleep = () => Promise.resolve();
// The first read is the queue before the edit; later reads are the queue after
// it, which differs from the first unless `after` says otherwise.
function editor(parts, rows = rowsOf(), after) {
  const f = fakeSpicetify(parts);
  let reads = 0;
  const read = () => (reads++ === 0 ? rows : after !== undefined ? after : rows.slice(1));
  return { ...f, ed: h.createQueueEditor(f.S, read, call, noSleep) };
}

test("queue editor: available when a remove call exists", () => {
  assert.strictEqual(editor([]).ed.available(), false);
  assert.strictEqual(editor(["removeFromQueue"]).ed.available(), true);
  assert.strictEqual(editor(["pa.removeFromQueue"]).ed.available(), true);
});

test("queue editor: remove uses the helper, else the platform call", async () => {
  let e = editor(["removeFromQueue", "pa.removeFromQueue"]);
  assert.strictEqual(await e.ed.run({ op: "remove", index: 1, to: 0, uri: T2 }), null);
  assert.deepStrictEqual(e.calls, [["removeFromQueue", [id(1)]]]);
  e = editor(["pa.removeFromQueue"]);
  assert.strictEqual(await e.ed.run({ op: "remove", index: 2, to: 0, uri: T3 }), null);
  assert.deepStrictEqual(e.calls, [["pa.removeFromQueue", [id(2)]]]);
  e = editor([]);
  assert.strictEqual(await e.ed.run({ op: "remove", index: 2, to: 0, uri: T3 }), "unavailable");
});

test("queue editor: a different song at the position is refused with 'queue changed' and nothing runs", async () => {
  const calls = [];
  for (const v of [
    { op: "remove", index: 1, to: 0, uri: T3 },
    { op: "jump", index: 1, to: 0, uri: T3 },
    { op: "move", index: 1, to: 0, uri: T3 },
    { op: "remove", index: 7, to: 0, uri: T3 },
    { op: "move", index: 1, to: 6, uri: T2 },
  ]) {
    const e = editor(["removeFromQueue", "skipTo", "reorderQueue"]);
    assert.strictEqual(await e.ed.run(v), "queue changed", JSON.stringify(v));
    calls.push(...e.calls);
  }
  assert.deepStrictEqual(calls, []);
});

test("queue editor: an unreadable queue fails without a call", async () => {
  const f = fakeSpicetify(["removeFromQueue"]);
  const ed = h.createQueueEditor(f.S, () => null, call);
  assert.strictEqual(await ed.run({ op: "remove", index: 0, to: 0, uri: T1 }), "failed");
  assert.deepStrictEqual(f.calls, []);
});

test("queue editor: jump skips to the entry when skipTo exists", async () => {
  const e = editor(["removeFromQueue", "skipTo"]);
  assert.strictEqual(await e.ed.run({ op: "jump", index: 2, to: 0, uri: T3 }), null);
  assert.deepStrictEqual(e.calls, [["skipTo", id(2)]]);
});

test("queue editor: jump without skipTo is unavailable and removes nothing", async () => {
  const e = editor(["removeFromQueue"]);
  assert.strictEqual(await e.ed.run({ op: "jump", index: 2, to: 0, uri: T3 }), "unavailable");
  assert.deepStrictEqual(e.calls, []);
});

test("queue editor: an edit that leaves the queue as it was is 'unchanged'", async () => {
  for (const [parts, v] of [
    [["removeFromQueue"], { op: "remove", index: 1, to: 0, uri: T2 }],
    [["removeFromQueue", "skipTo"], { op: "jump", index: 1, to: 0, uri: T2 }],
    [["removeFromQueue", "reorderQueue"], { op: "move", index: 1, to: 0, uri: T2 }],
  ]) {
    const e = editor(parts, rowsOf(), rowsOf());
    assert.strictEqual(await e.ed.run(v), "unchanged", v.op);
  }
  // A queue that cannot be read again is not reported as unchanged.
  const f = fakeSpicetify(["removeFromQueue"]);
  let n = 0;
  const ed = h.createQueueEditor(f.S, () => (n++ === 0 ? rowsOf() : null), call, noSleep);
  assert.strictEqual(await ed.run({ op: "remove", index: 1, to: 0, uri: T2 }), null);
});

test("queue editor: waits before reading the queue again", async () => {
  const f = fakeSpicetify(["removeFromQueue"]);
  const waits = [];
  const ed = h.createQueueEditor(f.S, () => rowsOf(), call, (n) => { waits.push(n); return Promise.resolve(); });
  await ed.run({ op: "remove", index: 1, to: 0, uri: T2 });
  assert.deepStrictEqual(waits, [300]);
});

test("queue editor: move reorders before the target going up and after it going down", async () => {
  let e = editor(["removeFromQueue", "reorderQueue"]);
  assert.strictEqual(await e.ed.run({ op: "move", index: 2, to: 0, uri: T3 }), null);
  assert.deepStrictEqual(e.calls, [["reorderQueue", [id(2)], { before: id(0) }]]);
  e = editor(["removeFromQueue", "reorderQueue"]);
  assert.strictEqual(await e.ed.run({ op: "move", index: 0, to: 2, uri: T1 }), null);
  assert.deepStrictEqual(e.calls, [["reorderQueue", [id(0)], { after: id(2) }]]);
});

test("queue editor: move without reorder removes and inserts; without both it is unavailable", async () => {
  let e = editor(["removeFromQueue", "insertIntoQueue"]);
  assert.strictEqual(await e.ed.run({ op: "move", index: 3, to: 1, uri: T4 }), null);
  assert.deepStrictEqual(e.calls, [["removeFromQueue", [id(3)]], ["insertIntoQueue", [{ uri: T4 }], { before: id(1) }]]);
  e = editor(["removeFromQueue"]);
  assert.strictEqual(await e.ed.run({ op: "move", index: 3, to: 1, uri: T4 }), "unavailable");
  assert.deepStrictEqual(e.calls, []);
});

test("queue editor: a rejected reorder is a rejection, not a success", async () => {
  const f = fakeSpicetify(["removeFromQueue"]);
  f.S.Platform.PlayerAPI.reorderQueue = () => Promise.reject(new Error("no"));
  const ed = h.createQueueEditor(f.S, () => rowsOf(), call, noSleep);
  await assert.rejects(ed.run({ op: "move", index: 2, to: 0, uri: T3 }));
});

test("queue editor: a failed insert puts the song back at its old place", async () => {
  // index 3 was moved before index 1; it goes back after the row that was above it
  let f = fakeSpicetify(["removeFromQueue"]);
  const ins = [];
  f.S.Platform.PlayerAPI.insertIntoQueue = (items, where) => {
    ins.push([items, where]);
    return ins.length === 1 ? Promise.reject(new Error("no")) : Promise.resolve();
  };
  let ed = h.createQueueEditor(f.S, () => rowsOf(), call, noSleep);
  assert.strictEqual(await ed.run({ op: "move", index: 3, to: 1, uri: T4 }), "failed");
  assert.deepStrictEqual(ins, [[[{ uri: T4 }], { before: id(1) }], [[{ uri: T4 }], { after: id(2) }]]);
  // the first row has nothing above it: it goes back before the row below
  f = fakeSpicetify(["removeFromQueue"]);
  const ins2 = [];
  f.S.Platform.PlayerAPI.insertIntoQueue = (items, where) => {
    ins2.push(where);
    return ins2.length === 1 ? Promise.reject(new Error("no")) : Promise.resolve();
  };
  ed = h.createQueueEditor(f.S, () => rowsOf(), call, noSleep);
  assert.strictEqual(await ed.run({ op: "move", index: 0, to: 2, uri: T1 }), "failed");
  assert.deepStrictEqual(ins2, [{ after: id(2) }, { before: id(1) }]);
});

test("queue editor: a song that cannot be put back is 'lost'", async () => {
  const f = fakeSpicetify(["removeFromQueue"]);
  let n = 0;
  f.S.Platform.PlayerAPI.insertIntoQueue = () => { n++; return Promise.reject(new Error("no")); };
  const ed = h.createQueueEditor(f.S, () => rowsOf(), call, noSleep);
  assert.strictEqual(await ed.run({ op: "move", index: 3, to: 1, uri: T4 }), "lost");
  assert.strictEqual(n, 3); // the insert, the restore, one retry
});

test("queue editor: clear needs clearQueue", async () => {
  let e = editor(["removeFromQueue", "clearQueue"]);
  assert.strictEqual(await e.ed.run({ op: "clear", index: 0, to: 0, uri: "" }), null);
  assert.deepStrictEqual(e.calls, [["clearQueue"]]);
  e = editor(["removeFromQueue"]);
  assert.strictEqual(await e.ed.run({ op: "clear", index: 0, to: 0, uri: "" }), "unavailable");
});

test("queue editor: a throwing or hanging call rejects, so the command acks once as failed", async () => {
  const f = fakeSpicetify(["removeFromQueue"]);
  f.S.removeFromQueue = () => { throw new Error("boom"); };
  const ed = h.createQueueEditor(f.S, () => rowsOf(), call);
  await assert.rejects(ed.run({ op: "remove", index: 0, to: 0, uri: T1 }));
  const slow = h.createQueueEditor({ removeFromQueue: () => new Promise(() => {}) }, () => rowsOf(), (fn) => h.withTimeout(call(fn), 20));
  await assert.rejects(slow.run({ op: "remove", index: 0, to: 0, uri: T1 }), /timeout/);
});

// ---- Search ----

const sid = (n) => String(n).padStart(22, "0");
const gqlImg = (name) => ({ sources: [{ url: "https://i.scdn.co/image/" + name + "64", width: 64 }, { url: "https://i.scdn.co/image/" + name + "300", width: 300 }, { url: "https://i.scdn.co/image/" + name + "640", width: 640 }] });

function gqlSearch(counts) {
  const n = Object.assign({ song: 12, artist: 7, album: 7, playlist: 7 }, counts);
  const list = (k, f) => Array.from({ length: n[k] }, (_, i) => f(i));
  return {
    data: {
      searchV2: {
        tracksV2: { items: list("song", (i) => ({ item: { data: { uri: "spotify:track:" + sid(i), name: "Song " + i, duration: { totalMilliseconds: 215400 + i }, artists: { items: [{ profile: { name: "Band " + i } }, { profile: { name: "Other" } }] }, albumOfTrack: { coverArt: gqlImg("t" + i) } } } })) },
        artists: { items: list("artist", (i) => ({ data: { uri: "spotify:artist:" + sid(100 + i), profile: { name: "Artist " + i }, visuals: { avatarImage: gqlImg("a" + i) } } })) },
        albumsV2: { items: list("album", (i) => ({ data: { uri: "spotify:album:" + sid(200 + i), name: "Album " + i, artists: { items: [{ profile: { name: "Maker " + i } }] }, coverArt: gqlImg("b" + i) } })) },
        playlists: { items: list("playlist", (i) => ({ data: { uri: "spotify:playlist:" + sid(300 + i), name: "List " + i, ownerV2: { data: { name: "Owner " + i } }, images: { items: [gqlImg("p" + i)] } } })) },
      },
    },
  };
}

function restSearch() {
  return {
    tracks: { items: [{ uri: "spotify:track:" + sid(1), name: "Rest Song", duration_ms: 61000, artists: [{ name: "Rest Band" }], album: { images: [{ url: "https://i.scdn.co/image/r640", width: 640 }, { url: "https://i.scdn.co/image/r300", width: 300 }, { url: "https://i.scdn.co/image/r64", width: 64 }] } }] },
    artists: { items: [{ uri: "spotify:artist:" + sid(2), name: "Rest Artist", images: [{ url: "https://i.scdn.co/image/ra" }] }] },
    albums: { items: [{ uri: "spotify:album:" + sid(3), name: "Rest Album", artists: [{ name: "Rest Maker" }], images: [{ url: "https://i.scdn.co/image/rb" }] }] },
    playlists: { items: [null, { uri: "spotify:playlist:" + sid(4), name: "Rest List", owner: { display_name: "Rest Owner" }, images: [] }] },
  };
}

test("parseSearchResponse reads the GraphQL shape in section order with the caps", () => {
  const out = h.parseSearchResponse(gqlSearch());
  const kinds = out.items.map((i) => i.kind);
  assert.deepStrictEqual(kinds, [].concat(Array(10).fill("song"), Array(5).fill("artist"), Array(5).fill("album"), Array(5).fill("playlist")));
  assert.deepStrictEqual(
    { kind: out.items[0].kind, name: out.items[0].name, sub: out.items[0].sub, count: out.items[0].count, uri: out.items[0].uri, art: out.items[0].art },
    { kind: "song", name: "Song 0", sub: "Band 0", count: 215, uri: "spotify:track:" + sid(0), art: true }
  );
  const artist = out.items.find((i) => i.kind === "artist");
  assert.strictEqual(artist.sub, "");
  assert.strictEqual(artist.count, 0);
  assert.strictEqual(out.items.find((i) => i.kind === "album").sub, "Maker 0");
  assert.strictEqual(out.items.find((i) => i.kind === "playlist").sub, "Owner 0");
});

// The one mixed list a Spotify without the sectioned search query answers.
function mixedSearch() {
  const g = gqlSearch({ song: 3, artist: 2, album: 2, playlist: 2 }).data.searchV2;
  const wrap = (type, inner) => (e) => ({ item: { __typename: type + "ResponseWrapper", data: Object.assign({ __typename: inner }, e.item ? e.item.data : e.data) } });
  const songs = g.tracksV2.items.map(wrap("Track", "Track"));
  const artists = g.artists.items.map(wrap("Artist", "Artist"));
  const albums = g.albumsV2.items.map(wrap("Album", "Album"));
  const lists = g.playlists.items.map(wrap("Playlist", "Playlist"));
  const other = { item: { __typename: "EpisodeResponseWrapper", data: { __typename: "Episode", uri: "spotify:episode:" + sid(9), name: "Talk" } } };
  return { data: { searchV2: { topResultsV2: { itemsV2: [artists[0], songs[0], other, albums[0], lists[0], songs[1], null, artists[1], lists[1], albums[1], songs[2]] } } } };
}

test("parseSearchResponse files one mixed list into songs, artists, albums and playlists", () => {
  const out = h.parseSearchResponse(mixedSearch());
  assert.deepStrictEqual(out.items.map((i) => i.kind), ["song", "song", "song", "artist", "artist", "album", "album", "playlist", "playlist"]);
  assert.deepStrictEqual(out.items.map((i) => i.name).slice(0, 4), ["Song 0", "Song 1", "Song 2", "Artist 0"]);
  assert.strictEqual(out.items[0].sub, "Band 0");
  assert.strictEqual(out.items[0].art, true);
  assert.ok(out.covers["spotify:track:" + sid(0)]);
});

test("a search asks each query it knows in turn, with every variable Spotify expects", async () => {
  const seen = [];
  const env = {
    now: () => 0,
    timeout: (p) => p,
    searchDefs: ["first", "second"],
    request: (def, vars) => { seen.push([def, vars]); return def === "first" ? Promise.reject(new Error("no")) : Promise.resolve(mixedSearch()); },
  };
  const out = await h.readSearchBudgeted(env, "abba", 5000);
  assert.strictEqual(out.items.length, 9);
  assert.deepStrictEqual(seen.map((c) => c[0]), ["first", "second"]);
  assert.deepStrictEqual(seen[1][1], {
    searchTerm: "abba", offset: 0, limit: 50, numberOfTopResults: 50,
    includeAudiobooks: false, includeArtistHasConcertsField: false,
    includePreReleases: false, includeLocalConcertsField: false, includeAuthors: false,
  });
});

test("a search whose songs came without lengths asks for them once and fills them in", async () => {
  const mixed = mixedSearch();
  for (const e of mixed.data.searchV2.topResultsV2.itemsV2) if (e && e.item.data.duration) delete e.item.data.duration;
  const asked = [];
  const env = {
    now: () => 0, timeout: (p) => p, searchDefs: ["s"], tracksDef: "t",
    request: (def, vars) => {
      if (def === "s") return Promise.resolve(mixed);
      asked.push(vars);
      return Promise.resolve({ data: { tracks: [{ uri: "spotify:track:" + sid(0), duration: { totalMilliseconds: 215400 } }, null, { uri: "spotify:track:" + sid(2), duration: {} }] } });
    },
  };
  const out = await h.readSearchBudgeted(env, "abba", 5000);
  assert.deepStrictEqual(asked, [{ uris: [0, 1, 2].map((n) => "spotify:track:" + sid(n)) }]);
  assert.deepStrictEqual(out.items.slice(0, 3).map((i) => i.count), [215, 0, 0]);
});

test("a search keeps its rows when the lengths cannot be had, and asks nothing when it has them", async () => {
  const mixed = mixedSearch();
  let asks = 0;
  const env = { now: () => 0, timeout: (p) => p, searchDefs: ["s"], tracksDef: "t", request: (def) => { if (def === "s") return Promise.resolve(mixed); asks++; return Promise.reject(new Error("no")); } };
  assert.strictEqual((await h.readSearchBudgeted(env, "abba", 5000)).items[0].count, 215);
  assert.strictEqual(asks, 0);
  for (const e of mixed.data.searchV2.topResultsV2.itemsV2) if (e && e.item.data.duration) delete e.item.data.duration;
  const out = await h.readSearchBudgeted(env, "abba", 5000);
  assert.strictEqual(asks, 1);
  assert.strictEqual(out.items.length, 9);
  assert.strictEqual(out.items[0].count, 0);
});

test("parseSearchResponse keeps the cover addresses to itself and names the pictures by ck", () => {
  const out = h.parseSearchResponse(gqlSearch());
  const s = out.items[0];
  assert.strictEqual(out.covers[s.uri], "https://i.scdn.co/image/t0300"); // the smallest picture at least 128 wide
  assert.strictEqual(s.ck, h.coverKey("https://i.scdn.co/image/t0300"));
  assert.match(s.ck, /^[0-9a-f]{12}$/);
  assert.ok(!JSON.stringify(out.items).includes("scdn.co"), "an address went into the wire items");
  assert.strictEqual(Object.keys(out.covers).length, out.items.length);
});

test("parseSearchResponse reads the Web API shape and skips rows it cannot use", () => {
  const out = h.parseSearchResponse(restSearch());
  assert.deepStrictEqual(out.items.map((i) => [i.kind, i.name, i.sub, i.count]), [
    ["song", "Rest Song", "Rest Band", 61],
    ["artist", "Rest Artist", "", 0],
    ["album", "Rest Album", "Rest Maker", 0],
    ["playlist", "Rest List", "Rest Owner", 0],
  ]);
  assert.strictEqual(out.covers["spotify:track:" + sid(1)], "https://i.scdn.co/image/r300");
  assert.strictEqual(out.items[3].art, undefined); // no pictures: no art, no ck
  assert.strictEqual(out.items[3].ck, undefined);
});

test("parseSearchResponse tolerates missing fields and refuses what is not a search answer", () => {
  const resp = gqlSearch({ song: 0, artist: 0, album: 0, playlist: 0 });
  resp.data.searchV2.tracksV2.items = [
    null, 5, {}, { item: { data: { uri: "spotify:track:" + sid(1) } } }, // no name
    { item: { data: { name: "No address" } } },
    { item: { data: { uri: "spotify:track:short", name: "Short" } } },
    { item: { data: { uri: "spotify:episode:" + sid(2), name: "Episode" } } },
    { item: { data: { uri: "spotify:track:" + sid(3), name: "Bare" } } },
  ];
  resp.data.searchV2.artists = undefined;
  const out = h.parseSearchResponse(resp);
  assert.deepStrictEqual(out.items, [{ kind: "song", name: "Bare", sub: "", count: 0, uri: "spotify:track:" + sid(3) }]);
  assert.deepStrictEqual(out.covers, {});
  assert.strictEqual(h.parseSearchResponse(null), null);
  assert.strictEqual(h.parseSearchResponse({}), null);
  assert.strictEqual(h.parseSearchResponse({ data: { errors: [] } }), null);
  assert.deepStrictEqual(h.parseSearchResponse({ tracks: { items: [] } }).items, []);
});

test("search rows are clipped like the library's and a picture from another host is dropped", () => {
  const resp = gqlSearch({ song: 1, artist: 0, album: 0, playlist: 0 });
  const d = resp.data.searchV2.tracksV2.items[0].item.data;
  d.name = "é".repeat(100);
  d.artists.items[0].profile.name = "x".repeat(100);
  d.albumOfTrack.coverArt = { sources: [{ url: "https://evil.example/c.jpg", width: 300 }] };
  const out = h.parseSearchResponse(resp);
  assert.ok(h.byteLen(out.items[0].name) <= 64);
  assert.ok(h.byteLen(out.items[0].sub) <= 40);
  assert.strictEqual(out.items[0].art, undefined);
  assert.deepStrictEqual(out.covers, {});
});

test("a search reply stays under the message limit", () => {
  const resp = gqlSearch();
  for (const sec of ["tracksV2", "artists", "albumsV2", "playlists"]) {
    for (const e of resp.data.searchV2[sec].items) (e.item || e).data.name = "é".repeat(200);
  }
  const out = h.parseSearchResponse(resp);
  assert.ok(JSON.stringify({ type: "search", id: Number.MAX_SAFE_INTEGER, items: out.items }).length < 60000);
});

test("parseArtistResponse reads top songs and albums from the GraphQL shape", () => {
  const resp = {
    data: { artistUnion: { profile: { name: "The Artist" }, discography: {
      topTracks: { items: Array.from({ length: 12 }, (_, i) => ({ uid: "u" + i, track: { uri: "spotify:track:" + sid(i), name: "Top " + i, duration: { totalMilliseconds: 180000 }, albumOfTrack: { coverArt: gqlImg("x" + i) } } })) },
      popularReleasesAlbums: { items: [{ uri: "spotify:album:" + sid(50), name: "Popular", coverArt: gqlImg("pop") }] },
      albums: { items: [
        { releases: { items: [{ uri: "spotify:album:" + sid(51), name: "Release A", coverArt: gqlImg("ra") }] } },
        { releases: { items: [{ uri: "spotify:album:" + sid(50), name: "Popular", coverArt: gqlImg("pop") }] } }, // already listed
        { releases: { items: [] } },
      ] },
    } } },
  };
  const out = h.parseArtistResponse(resp);
  assert.strictEqual(out.items.filter((i) => i.kind === "song").length, 10);
  assert.deepStrictEqual(out.items.filter((i) => i.kind === "album").map((i) => [i.name, i.sub]), [["Release A", "The Artist"], ["Popular", "The Artist"]]);
  assert.strictEqual(out.items[0].kind, "song");
  assert.strictEqual(out.items[0].sub, "The Artist"); // the page's own artist stands in
  assert.strictEqual(out.items[0].count, 180);
  assert.ok(out.covers["spotify:album:" + sid(51)]);
  assert.strictEqual(h.parseArtistResponse({ data: {} }), null);
  assert.deepStrictEqual(h.parseArtistResponse({ data: { artistUnion: {} } }).items, []);
});

test("parseArtistResponse puts singles, compilations, appearances and related artists under kinds of their own", () => {
  const rel = (n, name, more) => ({ releases: { items: [Object.assign({ uri: "spotify:album:" + sid(n), name: name, coverArt: gqlImg("c" + n) }, more || {})] } });
  const resp = { data: { artistUnion: { profile: { name: "The Artist" },
    discography: {
      topTracks: { items: [{ track: { uri: "spotify:track:" + sid(1), name: "Top", duration: { totalMilliseconds: 1000 } } }] },
      popularReleasesAlbums: { items: [{ uri: "spotify:album:" + sid(20), name: "A single that is popular" }] },
      albums: { items: [rel(10, "Album"), rel(30, "Best of")] },
      singles: { items: Array.from({ length: 12 }, (_, i) => rel(20 + i, "Single " + i)).concat([{ releases: { items: [] } }]) },
      compilations: { items: [rel(30, "Best of")] },
    },
    relatedContent: {
      appearsOn: { items: [rel(40, "Someone's album", { artists: { items: [{ profile: { name: "Someone" } }] } })] },
      relatedArtists: { items: Array.from({ length: 9 }, (_, i) => ({ uri: "spotify:artist:" + sid(60 + i), profile: { name: "Related " + i }, visuals: { avatarImage: gqlImg("av" + i) } })) },
      featuringV2: { items: [{ data: { uri: "spotify:playlist:" + sid(70), name: "This Is" } }] },
    },
  } } };
  const out = h.parseArtistResponse(resp);
  const of = (kind) => out.items.filter((i) => i.kind === kind);
  assert.deepStrictEqual(out.items.map((i) => i.kind).filter((k, i, a) => a.indexOf(k) === i), ["song", "album", "single", "compilation", "appears", "artist"]);
  assert.deepStrictEqual(of("album").map((i) => i.name), ["Album"], "a compilation is not listed among the albums as well, and a popular single is not an album");
  assert.strictEqual(of("single").length, 10);
  assert.deepStrictEqual([of("single")[0].name, of("single")[0].sub], ["Single 0", "The Artist"]);
  assert.deepStrictEqual(of("compilation").map((i) => i.name), ["Best of"]);
  assert.deepStrictEqual(of("appears").map((i) => [i.name, i.sub]), [["Someone's album", "Someone"]], "an appearance names the release's own artist");
  assert.strictEqual(of("artist").length, 8);
  assert.deepStrictEqual([of("artist")[0].name, of("artist")[0].uri, of("artist")[0].art], ["Related 0", "spotify:artist:" + sid(60), true]);
  assert.ok(out.items.length <= 60);
  assert.ok(out.items.every((i) => i.kind === "song" || i.kind === "artist" || i.uri.indexOf("spotify:album:") === 0));
});

test("parseArtistResponse caps albums at ten and reads the Web API pair", () => {
  const albums = Array.from({ length: 14 }, (_, i) => ({ uri: "spotify:album:" + sid(i), name: "Al " + i, images: [] }));
  const out = h.parseArtistResponse({ data: { artistUnion: { discography: { popularReleasesAlbums: { items: albums } } } } });
  assert.strictEqual(out.items.length, 10);
  const rest = h.parseArtistResponse({ tracks: [{ uri: "spotify:track:" + sid(1), name: "T", artists: [{ name: "A" }] }], albums: { items: [{ uri: "spotify:album:" + sid(2), name: "Al", artists: [{ name: "A" }] }] } });
  assert.deepStrictEqual(rest.items.map((i) => [i.kind, i.name, i.sub]), [["song", "T", "A"], ["album", "Al", "A"]]);
});

test("validateSearchArg clips the query on a character boundary and refuses the empty one", () => {
  assert.deepStrictEqual(h.validateSearchArg("search", { query: "  daft punk " }), { ok: true, query: "daft punk" });
  const long = "é".repeat(40); // 80 bytes
  const v = h.validateSearchArg("search", { query: long });
  assert.strictEqual(v.ok, true);
  assert.strictEqual(h.byteLen(v.query), 58);
  assert.strictEqual(h.SEARCH_QUERY_BYTES, 58);
  for (const bad of [undefined, null, "x", {}, { query: 5 }, { query: "   " }, { query: "" }]) {
    assert.strictEqual(h.validateSearchArg("search", bad).ok, false, JSON.stringify(bad));
  }
  assert.deepStrictEqual(h.validateSearchArg("artist", { uri: "spotify:artist:" + sid(1) }), { ok: true, uri: "spotify:artist:" + sid(1) });
  for (const bad of [{}, { uri: "spotify:album:" + sid(1) }, { uri: "spotify:artist:short" }, { uri: 5 }]) {
    assert.strictEqual(h.validateSearchArg("artist", bad).ok, false, JSON.stringify(bad));
  }
});

test("runLatest answers only the newest request and the older ones with superseded", async () => {
  const latest = h.createLatest();
  const gates = [];
  const work = (v) => () => new Promise((resolve) => gates.push(() => resolve(v)));
  const first = h.runLatest(latest, work("old"));
  const second = h.runLatest(latest, work("new"));
  gates[1]();
  gates[0]();
  assert.strictEqual(await second, "new");
  await assert.rejects(first, /superseded/);
  // An older request that fails is superseded too; the newest one's failure is its own.
  const a = h.runLatest(latest, () => Promise.reject(new Error("boom")));
  const b = h.runLatest(latest, () => Promise.reject(new Error("boom")));
  await assert.rejects(a, /superseded/);
  await assert.rejects(b, /boom/);
  // A request begun after the last one finished is simply current.
  assert.strictEqual(await h.runLatest(latest, async () => 7), 7);
  // Bumping the generation (a connection ended) supersedes one in flight.
  const c = h.runLatest(latest, work("late"));
  latest.start();
  gates[gates.length - 1]();
  await assert.rejects(c, /superseded/);
});

test("tracks and playList accept a well-formed album or playlist address that is not in the library", () => {
  const lib = [{ uri: "spotify:playlist:mine" }];
  const album = "spotify:album:" + sid(9);
  const list = "spotify:playlist:" + sid(8);
  assert.deepStrictEqual(h.validateListArg("tracks", { uri: album, offset: 0, limit: 10 }, lib), { ok: true, uri: album, offset: 0, limit: 10 });
  assert.deepStrictEqual(h.validateListArg("playList", { uri: list, index: 3 }, lib), { ok: true, uri: list, index: 3 });
  assert.deepStrictEqual(h.validateListArg("playList", { uri: album }, null), { ok: true, uri: album, index: -1 });
  for (const bad of ["spotify:album:short", "spotify:playlist:" + sid(8) + "x", "spotify:artist:" + sid(1), "spotify:track:" + sid(1), "spotify:user:me:collection", "https://x", "spotify:album:" + "é".repeat(22)]) {
    assert.deepStrictEqual(h.validateListArg("tracks", { uri: bad }, lib), { ok: false, error: "unknown list" }, bad);
    assert.strictEqual(h.validateListArg("playList", { uri: bad }, lib).ok, false, bad);
  }
  // A cover is only ever for something the extension itself listed.
  assert.deepStrictEqual(h.validateListArg("cover", { uri: album }, lib), { ok: false, error: "unknown list" });
});

test("coverFor serves library covers first, then those of the last eight searches", () => {
  const lib = [{ uri: "spotify:playlist:p", art: true }, { uri: "spotify:playlist:q", art: false }];
  const libCovers = { "spotify:playlist:p": "https://i.scdn.co/image/lib" };
  let maps = [];
  for (const k of ["a", "b", "c"]) maps = h.rememberSearchCovers(maps, { [k]: k.toUpperCase() });
  assert.deepStrictEqual(maps, [{ c: "C" }, { b: "B" }, { a: "A" }]);
  assert.deepStrictEqual(h.coverFor({ uri: "spotify:playlist:p" }, lib, libCovers, maps), { ok: true, address: "https://i.scdn.co/image/lib" });
  assert.deepStrictEqual(h.coverFor({ uri: "b" }, lib, libCovers, maps), { ok: true, address: "B" });
  assert.deepStrictEqual(h.coverFor({ uri: "a" }, lib, libCovers, maps), { ok: true, address: "A" });
  for (const k of ["d", "e", "f", "g", "h", "i"]) maps = h.rememberSearchCovers(maps, { [k]: k.toUpperCase() });
  assert.strictEqual(maps.length, 8);
  assert.deepStrictEqual(h.coverFor({ uri: "b" }, lib, libCovers, maps), { ok: true, address: "B" });
  assert.deepStrictEqual(h.coverFor({ uri: "a" }, lib, libCovers, maps), { ok: false, error: "unknown list" });
  assert.deepStrictEqual(h.coverFor({ uri: "spotify:playlist:q" }, lib, libCovers, maps), { ok: false, error: "no cover" });
  assert.deepStrictEqual(h.coverFor({ uri: "__proto__" }, lib, libCovers, maps), { ok: false, error: "unknown list" });
  assert.strictEqual(h.coverFor(null, lib, libCovers, maps).error, "bad argument");
});

test("a cover of the first query still resolves after artist, back, artist, back", () => {
  // Back asks the extension nothing, so the replies are: query, artist A, artist B.
  let maps = [];
  for (const m of [{ q1: "Q" }, { a1: "A" }, { b1: "B" }]) maps = h.rememberSearchCovers(maps, m);
  for (const [uri, want] of [["q1", "Q"], ["a1", "A"], ["b1", "B"]]) {
    assert.deepStrictEqual(h.coverFor({ uri }, [], {}, maps), { ok: true, address: want });
  }
});

function clockEnv(costs, answers) {
  let t = 0;
  const calls = [];
  const env = {
    now: () => t,
    timeout: (p, ms) => { calls.push(ms); t += costs.shift() ?? 0; return p; },
    searchDef: {},
    artistDef: {},
    request: () => { const a = answers.shift(); return a instanceof Error ? Promise.reject(a) : Promise.resolve(a); },
    cosmos: { get: () => { const a = answers.shift(); return a instanceof Error ? Promise.reject(a) : Promise.resolve(a); } },
  };
  return { env, calls, elapsed: () => t };
}

const searchBody = restSearch();

test("a search shares one 5 s budget: the first call gets 2.5 s, the fallback what is left", async () => {
  const { env, calls, elapsed } = clockEnv([2500, 2500], [new Error("timeout"), searchBody]);
  const out = await h.readSearchBudgeted(env, "x", 5000);
  assert.ok(out && out.items.length > 0);
  assert.deepStrictEqual(calls, [2500, 2500]);
  assert.ok(elapsed() <= 5000);
});

test("a search with no budget left for the fallback fails at once instead of waiting", async () => {
  const { env, calls } = clockEnv([5000], [new Error("timeout"), searchBody]);
  env.timeout = (p, ms) => { calls.push(ms); env.now = () => 5000; return p; };
  await assert.rejects(h.readSearchBudgeted(env, "x", 5000), /timeout/);
  assert.deepStrictEqual(calls, [2500]);
});

test("an artist page never spends more than the whole budget", async () => {
  const body = { tracks: [{ uri: "spotify:track:" + sid(1), name: "T", artists: [{ name: "A" }] }] };
  const { env, calls, elapsed } = clockEnv([2500, 1500, 1000], [new Error("timeout"), body, new Error("timeout")]);
  const out = await h.readArtistBudgeted(env, "spotify:artist:" + sid(2), 5000);
  assert.ok(out && out.items.length >= 1);
  assert.strictEqual(calls.length, 3);
  assert.strictEqual(calls[0], 2500);
  assert.ok(calls[1] + calls[2] <= 2500);
  assert.ok(elapsed() <= 5000);
});

test("buildState reports can.search only when it was probed", () => {
  assert.strictEqual(h.buildState(playerData, false, { ...allCaps, search: true }).can.search, true);
  assert.strictEqual(h.buildState(playerData, false, allCaps).can.search, false);
});

// ---- Lyrics ----

test("lyricsUrl is made only for a song's address", () => {
  assert.strictEqual(h.lyricsUrl("spotify:track:" + sid(1)), "https://spclient.wg.spotify.com/color-lyrics/v2/track/" + sid(1) + "?format=json&vocalRemoval=false&market=from_token");
  for (const bad of [undefined, "", "spotify:album:" + sid(1), "spotify:track:short", "spotify:track:" + sid(1) + "/../x"]) assert.strictEqual(h.lyricsUrl(bad), "");
});

test("parseLyricsResponse reads timed lines, keeps gaps, and tolerates bad rows", () => {
  const out = h.parseLyricsResponse({ lyrics: { syncType: "LINE_SYNCED", lines: [
    { startTimeMs: "16920", words: " You can dance " }, null, { startTimeMs: "20000", words: "" }, { startTimeMs: 24700, words: "x".repeat(300) }, { words: null },
  ] } });
  assert.strictEqual(out.synced, true);
  assert.deepStrictEqual(out.lines.slice(0, 2), [[16920, "You can dance"], [20000, ""]]);
  assert.strictEqual(out.lines[2][0], 24700);
  assert.strictEqual(out.lines[2][1].length, 200);
  assert.deepStrictEqual(out.lines[3], [0, ""]);
});

test("parseLyricsResponse gives untimed lines time 0, caps the count, and refuses what has no words", () => {
  const plain = h.parseLyricsResponse({ lyrics: { syncType: "UNSYNCED", lines: [{ startTimeMs: "5", words: "a" }, { startTimeMs: "9", words: "b" }] } });
  assert.deepStrictEqual(plain, { synced: false, lines: [[0, "a"], [0, "b"]] });
  const many = h.parseLyricsResponse({ lyrics: { syncType: "LINE_SYNCED", lines: Array.from({ length: 500 }, (_, i) => ({ startTimeMs: i, words: "w" })) } });
  assert.strictEqual(many.lines.length, 400);
  for (const none of [null, {}, { code: 404 }, { lyrics: {} }, { lyrics: { lines: [] } }, { lyrics: { syncType: "LINE_SYNCED", lines: [{ startTimeMs: "1", words: " " }] } }]) {
    assert.strictEqual(h.parseLyricsResponse(none), null);
  }
});

test("buildState reports can.lyrics only when it was probed", () => {
  assert.strictEqual(h.buildState(playerData, false, { ...allCaps, lyrics: true }).can.lyrics, true);
  assert.strictEqual(h.buildState(playerData, false, allCaps).can.lyrics, false);
});

test("the search code logs nothing and the file stays free of console output", () => {
  const src = fs.readFileSync(path.join(__dirname, "wowify.js"), "utf8");
  assert.ok(!/console\./.test(src), "wowify.js must not log");
});

// ---- The mark in Spotify's top bar ----

function fakeEl(tag) {
  const el = {
    tagName: String(tag).toUpperCase(), id: "", attrs: {}, children: [], parentElement: null,
    setAttribute: function (k, v) { el.attrs[k] = String(v); },
    getAttribute: function (k) { return Object.prototype.hasOwnProperty.call(el.attrs, k) ? el.attrs[k] : null; },
    appendChild: function (c) { return el.insertBefore(c, null); },
    insertBefore: function (c, before) {
      if (c.parentElement) c.parentElement.removeChild(c);
      const i = before ? el.children.indexOf(before) : -1;
      if (before && i < 0) throw new Error("not a child");
      if (i < 0) el.children.push(c); else el.children.splice(i, 0, c);
      c.parentElement = el;
      return c;
    },
    removeChild: function (c) {
      const i = el.children.indexOf(c);
      if (i < 0) throw new Error("not a child");
      el.children.splice(i, 1);
      c.parentElement = null;
      return c;
    },
  };
  Object.defineProperty(el, "firstElementChild", { get: function () { return el.children[0] || null; } });
  Object.defineProperty(el, "nextElementSibling", { get: function () {
    const sibs = el.parentElement ? el.parentElement.children : [];
    return sibs[sibs.indexOf(el) + 1] || null;
  } });
  Object.defineProperty(el, "previousElementSibling", { get: function () {
    const sibs = el.parentElement ? el.parentElement.children : [];
    return sibs[sibs.indexOf(el) - 1] || null;
  } });
  return el;
}

// A top bar: [group of buttons][profile button]; group is left out when withGroup is false.
function fakeTopBar(withGroup) {
  const root = fakeEl("div");
  const bar = fakeEl("div");
  root.appendChild(bar);
  let group = null;
  if (withGroup) {
    group = fakeEl("div");
    group.appendChild(fakeEl("button"));
    group.appendChild(fakeEl("button"));
    bar.appendChild(group);
  }
  const user = fakeEl("button");
  user.setAttribute("data-testid", "user-widget-link");
  bar.appendChild(user);
  function walk(el, fn) { if (fn(el)) return el; for (const c of el.children) { const r = walk(c, fn); if (r) return r; } return null; }
  const doc = {
    createElement: fakeEl,
    createElementNS: function (ns, tag) { const el = fakeEl(tag); el.ns = ns; return el; },
    getElementById: function (id) { return walk(root, function (e) { return e.id === id; }); },
    querySelector: function (sel) {
      assert.strictEqual(sel, '[data-testid="user-widget-link"]');
      return walk(root, function (e) { return e.getAttribute("data-testid") === "user-widget-link"; });
    },
  };
  return { doc: doc, bar: bar, group: group, user: user };
}

test("placeBadge puts the mark first among the top bar's buttons, once", () => {
  const t = fakeTopBar(true);
  const notif = t.group.children[0];
  const el = h.placeBadge(t.doc, true, "WoWify companion connected");
  assert.strictEqual(el.id, h.BADGE_ID);
  assert.strictEqual(t.group.children[0], el);
  assert.strictEqual(t.group.children[1], notif, "the mark sits left of the first button");
  assert.strictEqual(el.getAttribute("role"), "img");
  assert.strictEqual(el.getAttribute("aria-label"), "WoWify companion connected");
  assert.strictEqual(el.getAttribute("title"), "WoWify companion connected", "the hover tooltip");
  assert.strictEqual(el.children[0].tagName, "SVG");
  assert.strictEqual(el.children[0].ns, "http://www.w3.org/2000/svg");
  assert.strictEqual(h.placeBadge(t.doc, true, "WoWify companion connected"), el);
  assert.strictEqual(t.group.children.length, 3);
});

test("placeBadge moves the mark back when Spotify redraws around it", () => {
  const t = fakeTopBar(true);
  const el = h.placeBadge(t.doc, true, "x");
  const added = fakeEl("button");
  t.group.insertBefore(added, el); // Spotify added a button in front
  h.placeBadge(t.doc, true, "x");
  assert.strictEqual(t.group.children[0], el);
  assert.strictEqual(t.group.children.length, 4);
  t.group.removeChild(el); // Spotify threw the mark away
  const again = h.placeBadge(t.doc, true, "x");
  assert.strictEqual(t.group.children[0], again);
});

test("placeBadge takes the mark away when not connected", () => {
  const t = fakeTopBar(true);
  h.placeBadge(t.doc, true, "x");
  assert.strictEqual(h.placeBadge(t.doc, false, "x"), null);
  assert.strictEqual(t.group.children.length, 2);
  assert.strictEqual(t.doc.getElementById(h.BADGE_ID), null);
  assert.strictEqual(h.placeBadge(t.doc, false, "x"), null);
});

test("placeBadge without a button group sits just before the profile button", () => {
  const t = fakeTopBar(false);
  const el = h.placeBadge(t.doc, true, "x");
  assert.deepStrictEqual(t.bar.children, [el, t.user]);
  assert.strictEqual(h.placeBadge(t.doc, true, "x"), el);
  assert.strictEqual(t.bar.children.length, 2);
});

test("placeBadge does nothing while Spotify has no top bar", () => {
  const doc = { getElementById: function () { return null; }, querySelector: function () { return null; } };
  assert.strictEqual(h.placeBadge(doc, true, "x"), null);
  assert.strictEqual(h.badgeHome(doc), null);
});

test("a playlist is left out only when Spotify says it does not exist, or when it cannot be viewed", () => {
  const root = [
    { type: "playlist", uri: "spotify:playlist:live", name: "Live", totalLength: 3, isLoaded: true, owner: { displayName: "Someone" } },
    { type: "playlist", uri: "spotify:playlist:dead", name: "Old name", totalLength: 33, isLoaded: false, owner: { displayName: "" } },
    { type: "folder", items: [
      { type: "playlist", uri: "spotify:playlist:hidden", name: "", totalLength: 0 },
      { type: "playlist", uri: "spotify:playlist:slow", name: "Slow", totalLength: 9, isLoaded: false, owner: { displayName: "Someone" } },
    ] },
  ];
  const contents = [
    { type: "playlist", uri: "spotify:playlist:live", isLoading: false, canView: true, lastPlayedAt: "2026-01-02T00:00:00Z" },
    { type: "playlist", uri: "spotify:playlist:hidden", isLoading: true, canView: false, lastPlayedAt: "2026-01-03T00:00:00Z" },
    { type: "playlist", uri: "spotify:playlist:dead", isLoading: true, canView: true, lastPlayedAt: "2026-01-04T00:00:00Z" },
    { type: "playlist", uri: "spotify:playlist:slow", isLoading: true, canView: true },
    { type: "playlist", uri: "spotify:playlist:stray", isLoading: true, canView: true, lastPlayedAt: "2026-01-05T00:00:00Z" },
    { type: "album", uri: "spotify:album:a", isLoading: true, lastPlayedAt: "2026-01-01T00:00:00Z" },
  ];
  const suspects = h.suspectPlaylists(contents, root);
  assert.deepStrictEqual(suspects, { hidden: { "spotify:playlist:hidden": true }, ask: ["spotify:playlist:dead", "spotify:playlist:stray"] });

  // Before Spotify answered, only the unviewable one goes: a playlist that is
  // merely not loaded yet stays.
  const before = h.gonePlaylists(suspects, {});
  assert.deepStrictEqual(before, { "spotify:playlist:hidden": true });
  assert.deepStrictEqual(h.playlistItems(root, before).map((p) => p.uri), ["spotify:playlist:live", "spotify:playlist:dead", "spotify:playlist:slow"]);
  assert.deepStrictEqual(h.playlistsToAsk(suspects.ask, {}, 1000), ["spotify:playlist:dead", "spotify:playlist:stray"]);

  // Spotify refused the dead one and answered for the stray one.
  const answers = { "spotify:playlist:dead": { gone: true, at: 1000 }, "spotify:playlist:stray": { gone: false, at: 1000 } };
  const after = h.gonePlaylists(suspects, answers);
  assert.deepStrictEqual(after, { "spotify:playlist:hidden": true, "spotify:playlist:dead": true });
  assert.deepStrictEqual(h.playlistItems(root, after).map((p) => p.uri), ["spotify:playlist:live", "spotify:playlist:slow"]);
  assert.deepStrictEqual(h.recentItems(contents, undefined, after).map((r) => r.uri), ["spotify:playlist:stray", "spotify:playlist:live", "spotify:album:a"]);

  // An answer is kept for a while, then asked for again; the old one holds
  // until a new one comes.
  assert.deepStrictEqual(h.playlistsToAsk(suspects.ask, answers, 1000 + h.GONE_RECHECK_MS - 1), []);
  assert.deepStrictEqual(h.playlistsToAsk(suspects.ask, answers, 1000 + h.GONE_RECHECK_MS), ["spotify:playlist:dead", "spotify:playlist:stray"]);
  const many = [];
  for (let i = 0; i < h.GONE_ASK_MAX + 5; i++) many.push("spotify:playlist:m" + i);
  assert.strictEqual(h.playlistsToAsk(many, {}, 0).length, h.GONE_ASK_MAX);

  // Only Spotify's own "no such playlist" counts; a slow or failed answer does not.
  assert.strictEqual(h.saysGone(new Error("Invalid playlist or members response!")), true);
  assert.strictEqual(h.saysGone(new Error("Invalid playlist response!")), true);
  assert.strictEqual(h.saysGone(new Error("timeout")), false);
  assert.strictEqual(h.saysGone(new Error("Failed to fetch")), false);
  assert.strictEqual(h.saysGone(undefined), false);

  // Nothing to go on, nothing gone; the builders work without the list.
  assert.deepStrictEqual(h.suspectPlaylists(null, null), { hidden: {}, ask: [] });
  assert.deepStrictEqual(h.gonePlaylists(null, null), {});
  assert.strictEqual(h.playlistItems(root).length, 4);
});

// ---- Album pictures of songs ----

const imageVectors = JSON.parse(fs.readFileSync(path.join(__dirname, "..", "internal", "art", "testdata", "imagekey.json"), "utf8"));
const imgAt = (size) => "https://i.scdn.co/image/ab67616d" + size + "0123456789abcdef01234567";
const TRACK_A = "spotify:track:" + "A".repeat(22);
const TRACK_B = "spotify:track:" + "B".repeat(22);

test("imageIdentity agrees with every case of the shared vectors", () => {
  assert.ok(imageVectors.length > 10);
  for (const v of imageVectors) assert.strictEqual(h.imageIdentity(v.address), v.key, v.name);
});

test("coverKey agrees with every case of the shared vectors, which the companion's own form matches", () => {
  for (const v of imageVectors) assert.strictEqual(h.coverKey(v.address), v.coverKey, v.name);
});

test("coverKey is one value for the 640, 300 and spotify image forms of a picture and another for 64", () => {
  const big = h.coverKey(imgAt("0000b273"));
  assert.strictEqual(h.coverKey(imgAt("00001e02")), big);
  assert.strictEqual(h.coverKey("spotify:image:ab67616d0000b2730123456789abcdef01234567"), big);
  assert.notStrictEqual(h.coverKey(imgAt("00004851")), big);
  assert.match(big, /^[0-9a-f]{12}$/);
});

test("mapTrack keeps the album picture of a Web API song and of a GraphQL song", () => {
  const web = h.mapTrack({ name: "S", uri: TRACK_A, album: { images: [{ url: imgAt("0000b273"), width: 640 }, { url: imgAt("00001e02"), width: 300 }] } });
  assert.strictEqual(web.cover, imgAt("00001e02"));
  const gql = h.mapTrack({ track: { name: "T", uri: TRACK_A, albumOfTrack: { coverArt: gqlImg("g") } } });
  assert.strictEqual(gql.cover, "https://i.scdn.co/image/g300");
});

test("mapTrack drops a picture on a host that is not Spotify's and has none without album data", () => {
  const evil = h.mapTrack({ name: "S", uri: TRACK_A, album: { images: [{ url: "https://evil.example/x.jpg", width: 640 }] } });
  assert.ok(!("cover" in evil));
  assert.ok(!("cover" in h.mapTrack({ name: "S", uri: TRACK_A })));
});

test("songCoverMap lists the rows that have both an address and a picture", () => {
  const rows = [{ title: "a", uri: TRACK_A, cover: "https://i.scdn.co/image/one" }, { title: "b", uri: TRACK_B }, { title: "c", cover: "https://i.scdn.co/image/two" }];
  assert.deepStrictEqual(h.songCoverMap(rows), { [TRACK_A]: "https://i.scdn.co/image/one" });
  assert.deepStrictEqual(h.songCoverMap(null), {});
});

test("tracksWire gives ck only to rows with an address and a picture and never an image address", () => {
  const addr = imgAt("0000b273");
  const page = { total: 3, tracks: [
    { title: "a", artist: "x", durationMs: 1, uri: TRACK_A, cover: addr },
    { title: "b", artist: "x", durationMs: 1, uri: TRACK_B },
    { title: "c", artist: "x", durationMs: 1, cover: addr },
  ] };
  const wire = h.tracksWire(page);
  assert.strictEqual(wire[0].ck, h.coverKey(addr));
  assert.ok(!("ck" in wire[1]) && !("ck" in wire[2]));
  assert.ok(wire.every((r) => !("cover" in r)));
  assert.ok(!JSON.stringify(wire).includes("https://"));
  assert.ok("cover" in page.tracks[0]);
  assert.strictEqual(h.tracksWire(page, 1).length, 1);
});

test("rememberSongCovers keeps 600 pictures and drops the oldest first", () => {
  const store = new Map();
  const fill = (from, to) => {
    const m = {};
    for (let i = from; i < to; i++) m["spotify:track:" + String(i).padStart(22, "0")] = "https://i.scdn.co/image/p" + i;
    h.rememberSongCovers(store, m);
  };
  fill(0, 600);
  assert.strictEqual(store.size, 600);
  fill(600, 601);
  assert.strictEqual(store.size, 600);
  assert.ok(!store.has("spotify:track:" + "0".repeat(22)));
  assert.ok(store.has("spotify:track:" + String(600).padStart(22, "0")));
  assert.strictEqual(h.KEEP_SONG_COVERS, 600);
});

test("coverFor resolves a kept song, refuses an unknown one and still serves library and search covers", () => {
  const store = new Map([[TRACK_A, "https://i.scdn.co/image/song"]]);
  const lib = [{ uri: "spotify:playlist:p", art: true }];
  const libCovers = { "spotify:playlist:p": "https://i.scdn.co/image/lib" };
  const maps = [{ s: "S" }];
  assert.deepStrictEqual(h.coverFor({ uri: TRACK_A }, lib, libCovers, maps, store), { ok: true, address: "https://i.scdn.co/image/song" });
  assert.deepStrictEqual(h.coverFor({ uri: TRACK_B }, lib, libCovers, maps, store), { ok: false, error: "unknown song" });
  assert.deepStrictEqual(h.coverFor({ uri: "spotify:track:short" }, lib, libCovers, maps, store), { ok: false, error: "unknown list" });
  assert.deepStrictEqual(h.coverFor({ uri: "spotify:album:abc" }, lib, libCovers, maps, store), { ok: false, error: "unknown list" });
  assert.deepStrictEqual(h.coverFor({ uri: "spotify:playlist:p" }, lib, libCovers, maps, store), { ok: true, address: "https://i.scdn.co/image/lib" });
  assert.deepStrictEqual(h.coverFor({ uri: "s" }, lib, libCovers, [{ s: "S" }], undefined), { ok: true, address: "S" });
});

test("validateListArg takes a song address for neither a cover nor a list; songs go through coverFor", () => {
  assert.strictEqual(h.validateListArg("cover", { uri: TRACK_A }, []).ok, false);
  assert.strictEqual(h.validateListArg("tracks", { uri: TRACK_A }, []).ok, false);
});
