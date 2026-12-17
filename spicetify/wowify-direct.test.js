"use strict";
const test = require("node:test");
const assert = require("node:assert");
const fs = require("node:fs");
const path = require("node:path");
const vm = require("node:vm");
const d = require("./wowify-direct.js");

function platform(extra) {
  return Object.assign({ getRegistry: function () { return { _map: new Map() }; } }, extra || {});
}

function registry(services, broken) {
  const map = new Map();
  const bySymbol = new Map();
  for (const name of Object.keys(services)) {
    const s = Symbol(name);
    map.set(s, {});
    bySymbol.set(s, services[name]);
  }
  return {
    _map: map,
    resolve: function (s) {
      if (broken && s.description === broken) throw new Error("no such service");
      return bySymbol.get(s);
    },
  };
}

function fakePlayer(state) {
  const calls = [];
  const listeners = {};
  const p = {
    _state: state,
    _queue: {
      _queue: { nextTracks: [{ uri: "spotify:track:n1" }], prevTracks: [], track: null },
      addToQueue: function (items) { calls.push(["addToQueue", items]); },
      removeFromQueue: function (items) { calls.push(["removeFromQueue", items]); },
    },
    getState: function () { return p._state; },
    getEvents: function () { return { addListener: function (kind, fn) { listeners[kind] = fn; } }; },
    resume: function () { calls.push(["resume"]); },
    pause: function () { calls.push(["pause"]); },
    skipToNext: function () { calls.push(["skipToNext"]); },
    skipToPrevious: function () { calls.push(["skipToPrevious"]); },
    seekTo: function (ms) { calls.push(["seekTo", ms]); },
    setShuffle: function (on) { calls.push(["setShuffle", on]); },
    setRepeat: function (mode) { calls.push(["setRepeat", mode]); },
  };
  return { api: p, calls: calls, update: function () { listeners.update && listeners.update(); } };
}

function env(extra) {
  const store = {};
  return Object.assign({
    now: function () { return 10000; },
    fetch: function () { return Promise.reject(new Error("no network in tests")); },
    storage: {
      getItem: function (k) { return Object.prototype.hasOwnProperty.call(store, k) ? store[k] : null; },
      setItem: function (k, v) { store[k] = String(v); },
      removeItem: function (k) { delete store[k]; },
    },
    version: "1.2.3.4",
    appPlatform: "Win32_x86_64",
    token: function () { return "session-token"; },
    bridge: { socket: function () { return {}; } },
    definitions: {},
  }, extra || {});
}

const song = {
  isPaused: false,
  timestamp: 4000,
  positionAsOfTimestamp: 1500,
  item: { uri: "spotify:track:abc", metadata: { "collection.in_collection": "true" } },
};

test("findPlatform finds the platform in props, a context value or a platform prop", () => {
  const p = platform();
  assert.strictEqual(d.findPlatform({ memoizedProps: p }, 100), p);
  assert.strictEqual(d.findPlatform({ memoizedProps: {}, child: { memoizedProps: { value: p } } }, 100), p);
  assert.strictEqual(d.findPlatform({ child: { memoizedProps: null, sibling: { memoizedProps: { platform: p } } } }, 100), p);
});

test("findPlatform returns null for nothing, for a tree without one, and past its limit", () => {
  assert.strictEqual(d.findPlatform(null, 100), null);
  assert.strictEqual(d.findPlatform({ memoizedProps: { value: { getRegistry: 1 } }, child: { memoizedProps: "text" } }, 100), null);
  let deep = { memoizedProps: platform() };
  for (let i = 0; i < 10; i++) deep = { child: deep };
  assert.strictEqual(d.findPlatform(deep, 5), null);
  assert.notStrictEqual(d.findPlatform(deep, 50), null);
});

test("findPlatform ends on a tree that loops", () => {
  const a = { memoizedProps: {} };
  const b = { memoizedProps: {}, child: a };
  a.child = b;
  a.sibling = a;
  assert.strictEqual(d.findPlatform(a, d.MAX_FIBERS), null);
});

test("fiberRoot reads React's root from an element", () => {
  const root = {};
  assert.strictEqual(d.fiberRoot({ id: "main", "__reactContainer$x1": root }), root);
  assert.strictEqual(d.fiberRoot({ "__reactFiber$x1": root }), root);
  assert.strictEqual(d.fiberRoot({ id: "main" }), null);
  assert.strictEqual(d.fiberRoot(null), null);
});

test("readServices names each service and leaves out what cannot be resolved", () => {
  const player = {};
  const r = registry({ PlayerAPI: player, LibraryAPI: {}, Gone: undefined, Broken: {} }, "Broken");
  r._map.set("not a symbol", {});
  const svc = d.readServices(r);
  assert.deepStrictEqual(Object.keys(svc).sort(), ["LibraryAPI", "PlayerAPI"]);
  assert.strictEqual(svc.PlayerAPI, player);
  assert.deepStrictEqual(d.readServices(null), {});
  assert.deepStrictEqual(d.readServices({}), {});
});

test("readServices prefers the registry's own no-throw lookup", () => {
  const r = registry({ PlayerAPI: {} });
  let used = 0;
  r.resolveNoThrow = function (s) { used++; return r.resolve(s); };
  d.readServices(r);
  assert.strictEqual(used, 1);
});

test("allowedUrl lets through Spotify's hosts over https and nothing else", () => {
  assert.strictEqual(d.allowedUrl("https://api.spotify.com/v1/search?q=a"), "api");
  assert.strictEqual(d.allowedUrl("https://spclient.wg.spotify.com/color-lyrics/v2/track/x"), "spclient");
  assert.strictEqual(d.allowedUrl("https://gew4-spclient.spotify.com/x"), "spclient");
  for (const bad of [
    "http://api.spotify.com/v1/me",
    "https://api.spotify.com.evil.example/v1/me",
    "https://evil.example/?https://api.spotify.com/",
    "https://user:pw@api.spotify.com/v1/me",
    "https://api.spotify.com:8443/v1/me",
    "https://spclient.wg.spotify.com.evil.example/x",
    "https://notspotify.com/spclient.wg.spotify.com",
    "https://accounts.spotify.com/api/token",
    "file:///C:/x",
    "javascript:alert(1)",
    "/relative",
    "",
    null,
  ]) assert.strictEqual(d.allowedUrl(bad), "", String(bad));
});

test("versionOf prefers the platform's version, then the user agent", () => {
  assert.strictEqual(d.versionOf({ version: "1.2.3.4" }, "Spotify/9.9.9"), "1.2.3.4");
  assert.strictEqual(d.versionOf({}, "Mozilla/5.0 Chrome/1 Spotify/1.2.50.335 Safari"), "1.2.50.335");
  assert.strictEqual(d.versionOf(null, "Mozilla/5.0"), "");
});

test("missing names the player when it is not there", () => {
  assert.deepStrictEqual(d.missing({}), ["PlayerAPI"]);
  assert.deepStrictEqual(d.missing({ PlayerAPI: {} }), ["PlayerAPI"]);
  assert.deepStrictEqual(d.missing({ PlayerAPI: { getState: function () {} } }), []);
});

test("scriptUrls keeps Spotify's own scripts, each once", () => {
  const origin = "https://xpui.app.spotify.com";
  const got = d.scriptUrls([
    origin + "/xpui.js",
    origin + "/xpui.js?x=1",
    origin + "/xpui-routes-search.js",
    origin + "/helper/spicetifyWrapper.js",
    origin + "/extensions/other.js",
    origin + "/xpui.css",
    "https://elsewhere.example/a.js",
    "not an address",
    "",
  ], origin);
  assert.deepStrictEqual(got, [origin + "/xpui.js", origin + "/xpui-routes-search.js"]);
  assert.deepStrictEqual(d.scriptUrls(null, origin), []);
});

test("scriptUrls stops at its cap", () => {
  const origin = "https://xpui.app.spotify.com";
  const many = [];
  for (let i = 0; i < d.MAX_SCRIPTS + 50; i++) many.push(origin + "/" + i + ".js");
  assert.strictEqual(d.scriptUrls(many, origin).length, d.MAX_SCRIPTS);
});

const hashA = "a".repeat(64);
const hashB = "b".repeat(64);

test("findDefinitions reads a saved query's kind and hash, and only the names asked for", () => {
  const text = 'x=new l.l("searchDesktop","query","' + hashA + '",null);y=new l.l("somethingElse","mutation","' + hashB + '",null)';
  const got = d.findDefinitions(text, ["searchDesktop", "queryArtistOverview"], {});
  assert.deepStrictEqual(got, { searchDesktop: { name: "searchDesktop", operation: "query", sha256Hash: hashA, value: null } });
});

test("findDefinitions keeps the first one found and ignores a hash of the wrong shape", () => {
  const into = d.findDefinitions('("searchDesktop","query","' + hashA + '"', ["searchDesktop"], {});
  d.findDefinitions('("searchDesktop","query","' + hashB + '"', ["searchDesktop"], into);
  assert.strictEqual(into.searchDesktop.sha256Hash, hashA);
  assert.deepStrictEqual(d.findDefinitions('("searchDesktop","query","abc"', ["searchDesktop"], {}), {});
  assert.deepStrictEqual(d.findDefinitions('("searchDesktop","drop","' + hashA + '"', ["searchDesktop"], {}), {});
});

test("readDefinitions stops reading once every name is found and skips a script that fails", async () => {
  const texts = {
    a: null,
    b: '("searchDesktop","query","' + hashA + '"',
    c: '("queryArtistOverview","query","' + hashB + '"',
    d: "never read",
  };
  const read = [];
  const got = await d.readDefinitions(["a", "b", "c", "d"], function (u) {
    read.push(u);
    return texts[u] === null ? Promise.reject(new Error("gone")) : Promise.resolve(texts[u]);
  }, ["searchDesktop", "queryArtistOverview"], {});
  assert.deepStrictEqual(read, ["a", "b", "c"]);
  assert.deepStrictEqual(Object.keys(got).sort(), ["queryArtistOverview", "searchDesktop"]);
});

test("buildHost: the player's position, controls and data come from PlayerAPI", () => {
  const p = fakePlayer(song);
  const host = d.buildHost({ PlayerAPI: p.api }, env());
  assert.strictEqual(host.Player.data, song);
  assert.strictEqual(host.Player.getProgress(), 10000 - 4000 + 1500);
  p.api._state = Object.assign({}, song, { isPaused: true });
  assert.strictEqual(host.Player.getProgress(), 1500);
  host.Player.play(); host.Player.pause(); host.Player.next(); host.Player.back();
  host.Player.seek(42); host.Player.setShuffle(true); host.Player.setRepeat(2);
  assert.deepStrictEqual(p.calls, [["resume"], ["pause"], ["skipToNext"], ["skipToPrevious"], ["seekTo", 42], ["setShuffle", true], ["setRepeat", 2]]);
  assert.strictEqual(host.Platform.PlayerAPI, p.api);
  assert.strictEqual(host.Platform.version, "1.2.3.4");
  assert.strictEqual(host.Queue, p.api._queue._queue);
});

test("buildHost offers volume, like and queue editing only when Spotify has them", () => {
  const bare = fakePlayer(song);
  delete bare.api._queue.addToQueue;
  delete bare.api._queue.removeFromQueue;
  delete bare.api.setShuffle;
  const host = d.buildHost({ PlayerAPI: bare.api }, env());
  for (const k of ["getVolume", "setVolume", "getHeart", "toggleHeart", "setShuffle"]) assert.strictEqual(host.Player[k], undefined, k);
  assert.strictEqual(host.addToQueue, undefined);
  assert.strictEqual(host.removeFromQueue, undefined);
  assert.strictEqual(host.GraphQL, undefined);
});

test("buildHost: volume and like", () => {
  const p = fakePlayer(song);
  const lib = [];
  const playback = { _volume: 0.5, setVolume: function (v) { playback._volume = v; } };
  const library = {
    add: function (a) { lib.push(["add", a.uris]); },
    remove: function (a) { lib.push(["remove", a.uris]); },
  };
  const host = d.buildHost({ PlayerAPI: p.api, PlaybackAPI: playback, LibraryAPI: library }, env());
  assert.strictEqual(host.Player.getVolume(), 0.5);
  host.Player.setVolume(0.25);
  assert.strictEqual(host.Player.getVolume(), 0.25);
  assert.strictEqual(host.Player.getHeart(), true);
  host.Player.toggleHeart();
  p.api._state = Object.assign({}, song, { item: { uri: "spotify:track:abc", metadata: {} } });
  assert.strictEqual(host.Player.getHeart(), false);
  host.Player.toggleHeart();
  assert.deepStrictEqual(lib, [["remove", ["spotify:track:abc"]], ["add", ["spotify:track:abc"]]]);
  p.api._state = { isPaused: true, item: null };
  assert.strictEqual(host.Player.toggleHeart(), undefined);
  assert.strictEqual(lib.length, 2);
});

test("buildHost turns Spotify's update into song and play/pause events", () => {
  const p = fakePlayer(song);
  const host = d.buildHost({ PlayerAPI: p.api }, env());
  const seen = [];
  const onSong = function (e) { seen.push(e.type); };
  host.Player.addEventListener("songchange", onSong);
  host.Player.addEventListener("onplaypause", function (e) { seen.push(e.type); });
  host.Player.addEventListener("songchange", function () { throw new Error("a listener's own fault"); });
  p.update();
  assert.deepStrictEqual(seen, ["songchange", "onplaypause"]);
  p.update();
  assert.strictEqual(seen.length, 2);
  p.api._state = Object.assign({}, song, { isPaused: true });
  p.update();
  assert.deepStrictEqual(seen.slice(2), ["onplaypause"]);
  host.Player.removeEventListener("songchange", onSong);
  p.api._state = Object.assign({}, song, { item: { uri: "spotify:track:next", metadata: {} } });
  p.update();
  assert.deepStrictEqual(seen.slice(3), ["onplaypause"]);
});

test("buildHost: requests go to Spotify only, with the login added here", async () => {
  const p = fakePlayer(song);
  const asked = [];
  const host = d.buildHost({ PlayerAPI: p.api }, env({
    fetch: function (url, init) {
      asked.push([url, init]);
      if (url.indexOf("/missing") >= 0) return Promise.resolve({ ok: false, status: 404, statusText: "Not Found" });
      return Promise.resolve({ ok: true, json: function () { return Promise.resolve({ fine: true }); } });
    },
  }));
  assert.deepStrictEqual(await host.CosmosAsync.get("https://api.spotify.com/v1/me"), { fine: true });
  assert.strictEqual(asked[0][1].method, "GET");
  assert.strictEqual(asked[0][1].headers.Authorization, "Bearer session-token");
  assert.strictEqual(asked[0][1].headers["Spotify-App-Version"], undefined);
  await host.CosmosAsync.get("https://spclient.wg.spotify.com/color-lyrics/v2/track/x");
  assert.strictEqual(asked[1][1].headers["Spotify-App-Version"], "1.2.3.4");
  assert.strictEqual(asked[1][1].headers["App-Platform"], "Win32_x86_64");
  assert.deepStrictEqual(await host.CosmosAsync.get("https://api.spotify.com/missing"), { code: 404, error: "Not Found", message: "Failed to fetch" });
  const refused = await host.CosmosAsync.get("https://evil.example/steal");
  assert.strictEqual(refused.error, "Refused");
  assert.strictEqual(asked.length, 3, "a refused address is never asked");
});

test("buildHost never hands the login to the extension", () => {
  const p = fakePlayer(song);
  const auth = { getState: function () { return { token: { accessToken: "session-token" } }; } };
  const svc = { PlayerAPI: p.api, LibraryAPI: {}, RootlistAPI: {}, PlaylistAPI: {}, AuthorizationAPI: auth, UserAPI: {}, GraphQLLoader: function () {} };
  const host = d.buildHost(svc, env({ username: "someone" }));
  // The extension gets the named services and nothing else Spotify has.
  assert.deepStrictEqual(Object.keys(host.Platform).sort(), d.PLATFORM_SERVICES.concat(["username", "version"]).sort());
  assert.ok(!d.PLATFORM_SERVICES.includes("AuthorizationAPI"));
  // Nothing reachable from the host is the service that holds the login.
  const seen = new Set();
  (function walk(o, depth) {
    if (!o || (typeof o !== "object" && typeof o !== "function") || seen.has(o) || depth > 4) return;
    seen.add(o);
    for (const k of Object.keys(o)) walk(o[k], depth + 1);
  })(host, 0);
  assert.ok(!seen.has(auth), "the login service is reachable from the host");
  assert.ok(!seen.has(svc), "the whole service table is reachable from the host");
});

test("buildHost names the signed-in user, which names their Liked Songs", () => {
  const p = fakePlayer(song);
  assert.strictEqual(d.buildHost({ PlayerAPI: p.api }, env({ username: "someone" })).Platform.username, "someone");
  assert.strictEqual(d.buildHost({ PlayerAPI: p.api }, env()).Platform.username, "");
});

test("the album song lists are among the saved queries that are looked for", () => {
  for (const n of ["queryAlbumTracks", "getAlbum"]) assert.ok(d.QUERY_NAMES.includes(n), n);
});

test("buildHost: queue editing and saved queries pass through", async () => {
  const p = fakePlayer(song);
  const asked = [];
  const defs = { searchDesktop: { name: "searchDesktop" } };
  const host = d.buildHost({
    PlayerAPI: p.api,
    GraphQLLoader: function (def, vars) { asked.push([def, vars]); return Promise.resolve({ data: 1 }); },
  }, env({ definitions: defs }));
  host.addToQueue([{ uri: "spotify:track:q" }]);
  host.removeFromQueue([{ uri: "spotify:track:q", uid: "1" }]);
  assert.deepStrictEqual(p.calls, [["addToQueue", [{ uri: "spotify:track:q" }]], ["removeFromQueue", [{ uri: "spotify:track:q", uid: "1" }]]]);
  assert.strictEqual(host.GraphQL.Definitions, defs);
  assert.deepStrictEqual(await host.GraphQL.Request(defs.searchDesktop, { searchTerm: "a" }), { data: 1 });
  assert.deepStrictEqual(asked, [[defs.searchDesktop, { searchTerm: "a" }]]);
});

test("buildHost: storage that throws is treated as empty", () => {
  const p = fakePlayer(song);
  const boom = function () { throw new Error("denied"); };
  const host = d.buildHost({ PlayerAPI: p.api }, env({ storage: { getItem: boom, setItem: boom, removeItem: boom } }));
  assert.strictEqual(host.LocalStorage.get("k"), null);
  host.LocalStorage.set("k", "v");
  host.LocalStorage.remove("k");
});

function queueLater() {
  const q = [];
  const later = function (fn) { q.push(fn); };
  later.run = function () { while (q.length) q.shift()(); };
  return later;
}

test("createBridge: a socket opens, sends, receives and closes", () => {
  const sent = [];
  const later = queueLater();
  const b = d.createBridge(function () { return function (t) { sent.push(t); }; }, later);
  const s = b.socket();
  const seen = [];
  s.onopen = function () { seen.push("open"); };
  s.onmessage = function (e) { seen.push(e.data); };
  s.onclose = function () { seen.push("close"); };
  assert.throws(function () { s.send("early"); }, /not connected/);
  later.run();
  s.send("hello");
  s.send({ not: "text" });
  s.send("x".repeat(d.MAX_SEND_BYTES + 1));
  b.recv("welcome");
  b.recv(42);
  s.close();
  later.run();
  b.recv("after close");
  s.close();
  later.run();
  assert.deepStrictEqual(sent, ["hello"]);
  assert.deepStrictEqual(seen, ["open", "welcome", "close"]);
});

test("createBridge: without the companion's function the socket closes at once", () => {
  const later = queueLater();
  const b = d.createBridge(function () { return undefined; }, later);
  const s = b.socket();
  const seen = [];
  s.onopen = function () { seen.push("open"); };
  s.onclose = function () { seen.push("close"); };
  later.run();
  assert.deepStrictEqual(seen, ["close"]);
});

test("createBridge: messages go to the newest socket only", () => {
  const later = queueLater();
  const b = d.createBridge(function () { return function () {}; }, later);
  const seen = [];
  const a = b.socket();
  a.onmessage = function () { seen.push("a"); };
  a.onopen = function () { seen.push("a open"); };
  const c = b.socket();
  c.onmessage = function () { seen.push("c"); };
  later.run();
  b.recv("x");
  assert.deepStrictEqual(seen, ["c"]);
});

// ---- The two scripts together, in a page that has no Spicetify -------------

function fakePage(sent) {
  const timers = new Set();
  const events = {};
  const store = {};
  const p = fakePlayer({
    isPaused: true, timestamp: 0, positionAsOfTimestamp: 0, duration: 200000,
    item: { uri: "spotify:track:4uLU6hMCjMI75M1A2tKUQC", metadata: { title: "Song", artist_name: "Band", album_title: "Album", duration: "200000" } },
  });
  const plat = {
    version: "1.2.3.4",
    getRegistry: function () { return registry({ PlayerAPI: p.api }); },
    getPlatformData: function () { return { app_platform: "Win32_x86_64" }; },
  };
  const window = {
    __wowifySend: function (t) { sent.push(JSON.parse(t)); },
    location: { origin: "https://xpui.app.spotify.com" },
    localStorage: { getItem: function (k) { return k in store ? store[k] : null; }, setItem: function (k, v) { store[k] = v; }, removeItem: function (k) { delete store[k]; } },
    fetch: function () { return Promise.reject(new Error("no network in tests")); },
    addEventListener: function (kind, fn) { (events[kind] = events[kind] || []).push(fn); },
    removeEventListener: function () {},
    dispatchEvent: function (e) { (events[e.type] || []).slice().forEach(function (fn) { fn(e); }); return true; },
  };
  const ctx = {
    window: window,
    document: { getElementById: function (id) { return id === "main" ? { "__reactContainer$t": { memoizedProps: { value: plat } } } : null; }, scripts: [], addEventListener: function () {} },
    navigator: { userAgent: "test" },
    performance: { getEntriesByType: function () { return []; }, now: function () { return Date.now(); } },
    Event: function (type) { this.type = type; },
    URL: URL, Promise: Promise, JSON: JSON, Date: Date, Math: Math, console: console,
    setTimeout: function (fn, ms) { const t = setTimeout(function () { timers.delete(t); fn(); }, ms); timers.add(t); return t; },
    clearTimeout: function (t) { timers.delete(t); clearTimeout(t); },
    setInterval: function (fn, ms) { const t = setInterval(fn, ms); timers.add(t); return t; },
    clearInterval: function (t) { timers.delete(t); clearInterval(t); },
  };
  return { ctx: vm.createContext(ctx), window: window, stop: function () { timers.forEach(function (t) { clearTimeout(t); clearInterval(t); }); } };
}

async function until(cond, tries) {
  for (let i = 0; i < (tries || 200) && !cond(); i++) await new Promise(function (r) { setTimeout(r, 10); });
  return cond();
}

// The companion runs the adapter first, then the extension.
{
  const order = ["wowify-direct.js", "wowify.js"];
  test("in a stock page the extension says hello over the bridge and then sends the song", async () => {
    const sent = [];
    const page = fakePage(sent);
    try {
      for (const f of order) vm.runInContext(fs.readFileSync(path.join(__dirname, f), "utf8"), page.ctx, { filename: f });
      assert.ok(await until(function () { return sent.length > 0; }), "nothing was sent");
      assert.strictEqual(sent[0].type, "hello");
      assert.strictEqual(sent[0].spotifyVersion, "1.2.3.4");
      assert.strictEqual(sent[0].token, undefined);
      assert.strictEqual(sent[0].code, undefined);
      assert.strictEqual(page.window.__wowifyLoaded, "bridge");
      page.window.__wowifyRecv(JSON.stringify({ type: "welcome", proto: sent[0].proto }));
      assert.ok(await until(function () { return sent.some(function (m) { return m.type === "state"; }); }), "no state after welcome");
      const st = sent.find(function (m) { return m.type === "state"; });
      assert.strictEqual(st.title, "Song");
      assert.strictEqual(st.track, "spotify:track:4uLU6hMCjMI75M1A2tKUQC");
      // The companion dropped the session and says so: the extension starts over by itself.
      const before = sent.filter(function (m) { return m.type === "hello"; }).length;
      page.window.__wowifyRecv(JSON.stringify({ type: "error", reason: "start over" }));
      assert.ok(await until(function () { return sent.filter(function (m) { return m.type === "hello"; }).length > before; }, 600), "no new hello after the error");
    } finally {
      page.stop();
    }
  });
}

// ---- The loader: saved queries in scripts the page has not loaded yet ----

function fakeLoader(parts, names) {
  return { m: parts, u: function (id) { return (names[id] || id) + ".js"; }, p: "/" };
}

test("takeLoader gets the loader from the list it answers on, and null when there is none", () => {
  const loader = fakeLoader({}, {});
  const page = { rspackChunk: { push: function (entry) { entry[2](loader); } } };
  assert.strictEqual(d.takeLoader(page), loader);
  assert.strictEqual(d.takeLoader({}), null);
  assert.strictEqual(d.takeLoader({ rspackChunk: [] }), null, "a plain list never answers");
  assert.strictEqual(d.takeLoader({ rspackChunk: { push: function () { throw new Error("no"); } } }), null);
  assert.strictEqual(d.takeLoader({ rspackChunk: { push: function (entry) { entry[2]({}); } } }), null, "not a loader");
});

test("lazyFiles names the scripts asked for together with the artist screen, and no others", () => {
  const names = { 7161: "xpui-routes-artist", 4406: "xpui-routes-search", 2940: "xpui-routes-desktop-settings" };
  const nameOf = function (id) { return (names[id] || id) + ".js"; };
  const text = 'x=()=>Promise.all([a.e(6402),a.e(368),a.e(9738),a.e(4942),a.e(2009),a.e(8022),a.e(5433),a.e(1942),a.e(6590),a.e(7555),a.e(7161)]).then(a.bind(a,1));' +
    "y=()=>a.e(2940).then(a.bind(a,2));" + "                                   " +
    "z=()=>Promise.all([81,4406].map(a.e,a)).then(a.bind(a,3));q=()=>Promise.all([a.e(11),a.e(12)])";
  const got = d.lazyFiles(text, nameOf);
  assert.ok(got.indexOf("7555.js") >= 0 && got.indexOf("xpui-routes-artist.js") >= 0 && got.indexOf("6402.js") >= 0);
  assert.ok(got.indexOf("81.js") >= 0 && got.indexOf("xpui-routes-search.js") >= 0);
  assert.strictEqual(got.indexOf("xpui-routes-desktop-settings.js"), -1);
  assert.strictEqual(got.indexOf("11.js"), -1);
  assert.deepStrictEqual(d.lazyFiles("nothing here", nameOf), []);
  assert.deepStrictEqual(d.lazyFiles("a.e(7161)", function () { throw new Error("no names"); }), []);
});

test("readLoader finds a saved query in a part already loaded and lists the artist screen's scripts", async () => {
  const hash = "c".repeat(64);
  let pauses = 0;
  const parts = {
    1: function () { return ["getAlbum", "query", "HASH"]; },
    2: function (a) { return Promise.all([a.e(7555), a.e(7161)]); },
    3: "not a function",
  };
  parts[1].toString = undefined; // the text is read from the function itself, not from what it says it is
  const real = Function.prototype.toString;
  const texts = new Map([[parts[1], '("getAlbum","query","' + hash + '")'], [parts[2], "Promise.all([a.e(7555),a.e(7161)])"]]);
  Function.prototype.toString = function () { return texts.has(this) ? texts.get(this) : real.call(this); };
  let into, files;
  try {
    into = {};
    files = await d.readLoader(fakeLoader(parts, { 7161: "xpui-routes-artist" }), ["getAlbum", "queryArtistOverview"], into, function () { pauses++; return Promise.resolve(); });
  } finally { Function.prototype.toString = real; }
  assert.deepStrictEqual(into.getAlbum, { name: "getAlbum", operation: "query", sha256Hash: hash, value: null });
  assert.deepStrictEqual(files.sort(), ["7555.js", "xpui-routes-artist.js"]);
  assert.strictEqual(pauses, 0, "three parts are one slice");
  assert.deepStrictEqual(await d.readLoader(null, ["getAlbum"], {}, function () { return Promise.resolve(); }), []);
});

test("readLoader stops as soon as every name is found", async () => {
  const hash = "d".repeat(64);
  let read = 0;
  const real = Function.prototype.toString;
  const parts = {};
  for (let i = 0; i < 600; i++) parts[i] = function () {};
  Function.prototype.toString = function () {
    if (Object.values(parts).indexOf(this) < 0) return real.call(this);
    read++;
    return read === 3 ? '("getAlbum","query","' + hash + '")' : "x";
  };
  try {
    await d.readLoader(fakeLoader(parts, {}), ["getAlbum"], {}, function () { return Promise.resolve(); });
  } finally { Function.prototype.toString = real; }
  assert.strictEqual(read, 3);
});
