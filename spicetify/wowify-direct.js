// WoWify direct adapter
//
// The WoWify companion can run its Spotify extension (wowify.js) inside an
// unmodified Spotify desktop app that the companion itself started. This file
// is what makes that possible. It is run in Spotify's page by the companion,
// just before wowify.js, and it does three things and nothing else:
//
//   - Finds Spotify's own services (player, library, playlists, volume) in the
//     page, the same ones the app's own screens use.
//   - Builds window.__wowifyHost from them: the small set of functions
//     wowify.js calls, under the names wowify.js already uses.
//   - Gives wowify.js a line to the companion: window.__wowifySend, which the
//     companion provides, and window.__wowifyRecv, which the companion calls.
//
// It opens no connection, changes no file and shows nothing in Spotify. The
// only requests it makes are the ones wowify.js asks for, to Spotify's own
// hosts, as the signed-in player. The player's login never leaves the page:
// it is put on those requests here and is never given to wowify.js or sent to
// the companion.
//
// Where each member of the host comes from (names are Spotify's own):
//   Platform.*            the service registry, by service name
//   Platform.version      the platform object's version, else the user agent
//   Player.data           PlayerAPI's current state
//   Player.play/pause/... PlayerAPI resume, pause, skipToNext, skipToPrevious,
//                         seekTo, setShuffle, setRepeat
//   Player.getVolume/set  PlaybackAPI
//   Player.getHeart       the playing item's "collection.in_collection" flag
//   Player.toggleHeart    LibraryAPI add / remove
//   Player events         PlayerAPI's "update" event
//   Queue                 PlayerAPI's queue
//   addToQueue/remove...  PlayerAPI's queue
//   CosmosAsync.get       fetch, to Spotify's hosts only
//   GraphQL.Request       Spotify's own query loader
//   GraphQL.Definitions   the four saved queries wowify.js uses (search, an
//                         artist's songs, song details), read from the text of
//                         the scripts Spotify's page has already loaded, and of
//                         the ones its loader would load for the artist, album
//                         and search screens

(function () {
  "use strict";

  const MAX_FIBERS = 5000;
  const FIND_EVERY_MS = 500;
  const FIND_FOR_MS = 60000;
  const MAX_SEND_BYTES = 256 * 1024;
  const MAX_SCRIPTS = 200;
  // The saved queries wowify.js asks for by name; no other is read or offered.
  const QUERY_NAMES = [
    "searchDesktop", "searchModalResults", "queryArtistOverview", "decorateContextTracks",
    "queryAlbumTracks", "getAlbum",
  ];
  // The only services wowify.js is given. Everything else Spotify has stays
  // out of its reach, the one that holds the login above all.
  const PLATFORM_SERVICES = ["PlayerAPI", "LibraryAPI", "RootlistAPI", "PlaylistAPI"];
  const SEARCH_QUERIES = ["searchDesktop", "searchModalResults"];
  const SCAN_AGAIN_MS = [15000, 60000];
  // Spotify's script loader keeps its list of loaded scripts under one of these names.
  const LOADER_LISTS = ["rspackChunk", "webpackChunkclient_web", "webpackChunkopen"];
  const MAX_MODULES = 30000;
  const MODULES_PER_SLICE = 250;
  const MAX_LAZY_SCRIPTS = 24;
  // Scripts loaded together with one of these screens may hold a saved query.
  const LAZY_SCREENS = /routes-(artist|album|search)[.]js$/;
  const LAZY_GAP_CHARS = 24;

  // ---- Pure parts (tested without Spotify) ---------------------------------

  // looksLikePlatform reports whether v is the object that hands out Spotify's
  // service registry.
  function looksLikePlatform(v) {
    return !!v && typeof v === "object" && typeof v.getRegistry === "function";
  }

  // findPlatform walks a React fiber tree from root, child first, and returns
  // the first props (or context value) that looks like the platform. It gives
  // up after limit fibers.
  function findPlatform(root, limit) {
    const stack = [root];
    const seen = new Set();
    let n = 0;
    while (stack.length && n < limit) {
      const f = stack.pop();
      if (!f || typeof f !== "object" || seen.has(f)) continue;
      seen.add(f);
      n++;
      const props = f.memoizedProps;
      if (props && typeof props === "object") {
        if (looksLikePlatform(props.value)) return props.value;
        if (looksLikePlatform(props.platform)) return props.platform;
        if (looksLikePlatform(props)) return props;
      }
      if (f.sibling) stack.push(f.sibling);
      if (f.child) stack.push(f.child);
    }
    return null;
  }

  // fiberRoot returns the React root fiber kept on el, or null.
  function fiberRoot(el) {
    if (!el) return null;
    const keys = Object.keys(el);
    for (let i = 0; i < keys.length; i++) {
      if (keys[i].indexOf("__reactContainer$") === 0 || keys[i].indexOf("__reactFiber$") === 0) return el[keys[i]];
    }
    return null;
  }

  // readServices resolves every service of the registry by its name. A service
  // that cannot be resolved is left out.
  function readServices(registry) {
    const out = {};
    const map = registry && registry._map;
    if (!map || typeof map.forEach !== "function") return out;
    map.forEach(function (_, key) {
      const name = typeof key === "symbol" ? key.description : "";
      if (!name || Object.prototype.hasOwnProperty.call(out, name)) return;
      try {
        const v = typeof registry.resolveNoThrow === "function" ? registry.resolveNoThrow(key) : registry.resolve(key);
        if (v) out[name] = v;
      } catch (e) { /* not available in this build */ }
    });
    return out;
  }

  // allowedUrl says whether a request may go to raw: https, and Spotify's web
  // API or one of its spclient hosts. It returns "api", "spclient" or "".
  function allowedUrl(raw) {
    let u;
    try { u = new URL(raw); } catch (e) { return ""; }
    if (u.protocol !== "https:" || u.username || u.password || u.port) return "";
    const h = u.hostname.toLowerCase();
    if (h === "api.spotify.com") return "api";
    if (/^[a-z0-9-]*spclient[a-z0-9-]*\.(wg\.)?spotify\.com$/.test(h)) return "spclient";
    return "";
  }

  // versionOf reads Spotify's version from the platform, else the user agent.
  function versionOf(platform, userAgent) {
    const v = platform && typeof platform.version === "string" ? platform.version : "";
    if (v) return v;
    const m = /Spotify\/([0-9.]+)/.exec(String(userAgent || ""));
    return m ? m[1] : "";
  }

  // scriptUrls picks, from the addresses of the scripts a page loaded, the
  // ones that are Spotify's own: same origin as the page, a .js file, and not
  // something Spicetify added. Each address once, at most MAX_SCRIPTS.
  function scriptUrls(list, origin) {
    const out = [];
    const seen = new Set();
    for (const raw of list || []) {
      if (out.length >= MAX_SCRIPTS) break;
      let u;
      try { u = new URL(raw); } catch (e) { continue; }
      if (u.origin !== origin || !/[.]js$/.test(u.pathname)) continue;
      if (/^[/](helper|extensions)[/]/.test(u.pathname)) continue;
      const key = u.origin + u.pathname;
      if (seen.has(key)) continue;
      seen.add(key);
      out.push(key);
    }
    return out;
  }

  // findDefinitions looks in a script's text for the saved queries in names
  // and adds each one found to into as {name, operation, sha256Hash, value}.
  function findDefinitions(text, names, into) {
    for (const n of names) {
      if (into[n]) continue;
      const m = new RegExp('"' + n + '","(query|mutation)","([0-9a-f]{64})"').exec(text);
      if (m) into[n] = { name: n, operation: m[1], sha256Hash: m[2], value: null };
    }
    return into;
  }

  // readDefinitions reads the scripts at urls one by one until every name is
  // found. A script that cannot be read is skipped.
  async function readDefinitions(urls, fetchText, names, into) {
    for (const u of urls) {
      if (names.every(function (n) { return !!into[n]; })) break;
      let text = "";
      try { text = await fetchText(u); } catch (e) { continue; }
      if (typeof text === "string") findDefinitions(text, names, into);
    }
    return into;
  }

  // takeLoader asks the page's script loader for itself: the object that holds
  // the parts of every script loaded so far (m) and names the file of a script
  // it would load later (u). Null when this build has no such loader.
  function takeLoader(page) {
    for (const name of LOADER_LISTS) {
      const list = page && page[name];
      if (!list || typeof list.push !== "function") continue;
      let got = null;
      try { list.push([[Symbol("wowify")], {}, function (r) { got = r; }]); } catch (e) { got = null; }
      if (got && got.m && typeof got.m === "object") return got;
    }
    return null;
  }

  // lazyFiles reads, in a script part's text, the places where it asks for
  // scripts to be loaded later, and returns the file names asked for together
  // with one of the screens in LAZY_SCREENS. nameOf turns a script's number
  // into its file name.
  function lazyFiles(text, nameOf) {
    const asks = [];
    const re = /[.]e[(](\d{1,7})[)]|\[(\d{1,7}(?:,\d{1,7}){0,15})\][.]map[(]\w{1,3}[.]e\b/g;
    let m;
    while ((m = re.exec(text)) && asks.length < 2000) {
      const ids = m[1] ? [m[1]] : m[2].split(",");
      for (const id of ids) {
        let name = "";
        try { name = String(nameOf(Number(id)) || ""); } catch (e) { name = ""; }
        if (name) asks.push({ at: m.index, name: name });
      }
    }
    // Scripts asked for in one breath stand right behind each other in the text.
    const out = [];
    let group = [];
    const close = function () {
      if (group.some(function (g) { return LAZY_SCREENS.test(g.name); })) {
        for (const g of group) if (out.indexOf(g.name) < 0) out.push(g.name);
      }
      group = [];
    };
    for (const a of asks) {
      if (group.length && a.at - group[group.length - 1].at > LAZY_GAP_CHARS) close();
      group.push(a);
    }
    close();
    return out;
  }

  // readLoader looks for the saved queries in names in the parts the loader
  // already holds, a slice at a time so the page stays smooth, and returns the
  // names of the scripts worth reading next: the ones loaded with a screen in
  // LAZY_SCREENS. It stops once every name is found.
  async function readLoader(loader, names, into, pause) {
    const files = [];
    const parts = loader && loader.m;
    if (!parts || typeof parts !== "object") return files;
    const nameOf = typeof loader.u === "function" ? function (id) { return loader.u(id); } : function () { return ""; };
    let n = 0;
    for (const key in parts) {
      if (names.every(function (q) { return !!into[q]; })) break;
      if (++n > MAX_MODULES) break;
      const part = parts[key];
      if (typeof part !== "function") continue;
      let text = "";
      try { text = Function.prototype.toString.call(part); } catch (e) { continue; }
      findDefinitions(text, names, into);
      if (text.indexOf(".e") >= 0) {
        for (const f of lazyFiles(text, nameOf)) {
          if (files.indexOf(f) < 0) files.push(f);
        }
      }
      if (n % MODULES_PER_SLICE === 0) await pause();
    }
    return files;
  }

  // missing lists what the extension cannot do without, given the services.
  function missing(svc) {
    const out = [];
    const p = svc.PlayerAPI;
    if (!p || typeof p.getState !== "function") out.push("PlayerAPI");
    return out;
  }

  // buildHost makes the object wowify.js runs against. env carries what is not
  // a Spotify service: fetch, token(), appPlatform, version and the bridge.
  function buildHost(svc, env) {
    const player = svc.PlayerAPI;
    const playback = svc.PlaybackAPI;
    const library = svc.LibraryAPI;
    const listeners = { songchange: [], onplaypause: [] };

    function state() {
      return (player && (player._state || (typeof player.getState === "function" ? player.getState() : null))) || null;
    }
    function queueOf() {
      const q = player && player._queue;
      return (q && q._queue) || null;
    }
    function fire(kind) {
      const list = listeners[kind] || [];
      for (let i = 0; i < list.length; i++) {
        try { list[i]({ type: kind, data: state() }); } catch (e) { /* a listener's own fault */ }
      }
    }

    const Player = {
      origin: player,
      get data() { return state(); },
      addEventListener: function (kind, fn) { if (listeners[kind] && typeof fn === "function") listeners[kind].push(fn); },
      removeEventListener: function (kind, fn) {
        const list = listeners[kind];
        if (!list) return;
        const i = list.indexOf(fn);
        if (i >= 0) list.splice(i, 1);
      },
      getProgress: function () {
        const s = state();
        if (!s) return 0;
        return (s.isPaused ? 0 : env.now() - s.timestamp) + s.positionAsOfTimestamp;
      },
      play: function () { return player.resume(); },
      pause: function () { return player.pause(); },
      next: function () { return player.skipToNext(); },
      back: function () { return player.skipToPrevious(); },
      seek: function (ms) { return player.seekTo(ms); },
    };
    if (player && typeof player.setShuffle === "function") Player.setShuffle = function (on) { return player.setShuffle(on); };
    if (player && typeof player.setRepeat === "function") Player.setRepeat = function (mode) { return player.setRepeat(mode); };
    if (playback && typeof playback.setVolume === "function") {
      Player.getVolume = function () {
        return typeof playback._volume === "number" ? playback._volume : undefined;
      };
      Player.setVolume = function (level) { return playback.setVolume(level); };
    }
    if (library && typeof library.add === "function" && typeof library.remove === "function") {
      Player.getHeart = function () {
        const s = state();
        const md = s && s.item && s.item.metadata;
        return !!md && md["collection.in_collection"] === "true";
      };
      Player.toggleHeart = function () {
        const s = state();
        const uri = s && s.item && s.item.uri;
        if (!uri) return undefined;
        return Player.getHeart() ? library.remove({ uris: [uri] }) : library.add({ uris: [uri] });
      };
    }

    // One "update" from Spotify becomes the two events wowify.js listens for.
    let lastUri = null;
    let lastPaused = null;
    function onUpdate() {
      const s = state();
      const uri = s && s.item ? s.item.uri : "";
      const paused = !!(s && s.isPaused);
      const song = uri !== lastUri;
      const toggled = paused !== lastPaused;
      lastUri = uri;
      lastPaused = paused;
      if (song) fire("songchange");
      if (toggled) fire("onplaypause");
    }
    try {
      const ev = player && typeof player.getEvents === "function" ? player.getEvents() : null;
      if (ev && typeof ev.addListener === "function") ev.addListener("update", onUpdate);
    } catch (e) { /* wowify.js also resends on a timer */ }

    const Platform = { version: env.version, username: typeof env.username === "string" ? env.username : "" };
    for (const name of PLATFORM_SERVICES) if (svc[name]) Platform[name] = svc[name];

    const host = {
      Platform: Platform,
      Player: Player,
      get Queue() { return queueOf(); },
      // The pairing dialog is for the Spicetify link; here they do nothing.
      Menu: { Item: function () { this.register = function () {}; } },
      PopupModal: { display: function () {} },
      LocalStorage: {
        get: function (k) { try { return env.storage.getItem(k); } catch (e) { return null; } },
        set: function (k, v) { try { env.storage.setItem(k, v); } catch (e) { /* storage is optional */ } },
        remove: function (k) { try { env.storage.removeItem(k); } catch (e) { /* storage is optional */ } },
      },
      CosmosAsync: {
        // get asks one of Spotify's hosts as the signed-in player and returns
        // the parsed answer, or {code, error, message} when it is refused.
        get: function (url) {
          const kind = allowedUrl(url);
          if (!kind) return Promise.resolve({ code: 0, error: "Refused", message: "Not one of Spotify's hosts" });
          const headers = { "Content-Type": "application/json" };
          const token = env.token();
          if (token) headers.Authorization = "Bearer " + token;
          if (kind === "spclient") {
            headers["Spotify-App-Version"] = env.version;
            headers["App-Platform"] = env.appPlatform;
          }
          return env.fetch(url, { method: "GET", headers: headers }).then(function (r) {
            if (!r.ok) return { code: r.status, error: r.statusText, message: "Failed to fetch" };
            return r.json();
          });
        },
      },
      bridge: env.bridge,
    };
    const loader = svc.GraphQLLoader;
    if (typeof loader === "function" && env.definitions) {
      host.GraphQL = {
        Request: function (def, vars) { return loader(def, vars); },
        Definitions: env.definitions,
      };
    }
    const q = player && player._queue;
    if (q && typeof q.addToQueue === "function") host.addToQueue = function (items) { return q.addToQueue(items); };
    if (q && typeof q.removeFromQueue === "function") host.removeFromQueue = function (items) { return q.removeFromQueue(items); };
    return host;
  }

  // createBridge makes the line to the companion look like a socket to
  // wowify.js. send is the companion's function; the returned recv is what the
  // companion calls with each message for the page.
  function createBridge(getSend, later) {
    let current = null;
    function recv(text) {
      const s = current;
      if (s && typeof s.onmessage === "function" && typeof text === "string") s.onmessage({ data: text });
    }
    function socket() {
      const s = { onopen: null, onmessage: null, onerror: null, onclose: null };
      let open = false;
      s.send = function (text) {
        const send = getSend();
        if (!open || typeof send !== "function") throw new Error("not connected");
        if (typeof text !== "string" || text.length > MAX_SEND_BYTES) return;
        send(text);
      };
      s.close = function () {
        if (current === s) current = null;
        if (!open) return;
        open = false;
        later(function () { if (typeof s.onclose === "function") s.onclose({}); });
      };
      current = s;
      later(function () {
        if (current !== s) return;
        if (typeof getSend() !== "function") {
          current = null;
          if (typeof s.onclose === "function") s.onclose({});
          return;
        }
        open = true;
        if (typeof s.onopen === "function") s.onopen({});
      });
      return s;
    }
    return { socket: socket, recv: recv };
  }

  const exported = {
    looksLikePlatform, findPlatform, fiberRoot, readServices, allowedUrl, versionOf, missing,
    scriptUrls, findDefinitions, readDefinitions,
    buildHost, createBridge, MAX_FIBERS, MAX_SEND_BYTES, MAX_SCRIPTS, QUERY_NAMES, PLATFORM_SERVICES,
    takeLoader, lazyFiles, readLoader, MAX_LAZY_SCRIPTS,
  };
  if (typeof module !== "undefined" && module.exports) module.exports = exported;
  if (typeof window === "undefined" || typeof document === "undefined") return;
  if (window.__wowifyHost || window.__wowifyAdapter) return;
  window.__wowifyAdapter = true;

  // ---- Runtime (inside Spotify) --------------------------------------------

  const later = function (fn) { setTimeout(fn, 0); };
  const bridge = createBridge(function () { return window.__wowifySend; }, later);
  window.__wowifyRecv = bridge.recv;

  // The saved queries, filled in a moment after the host is built. Until a
  // search query is there wowify.js falls back to a plain request.
  const definitions = {};
  function scanScripts(attempt) {
    const loaded = Array.from(document.scripts).map(function (el) { return el.src; })
      .concat(performance.getEntriesByType("resource").map(function (e) { return e.name; }));
    const urls = scriptUrls(loaded, window.location.origin);
    const read = function (u) { return window.fetch(u).then(function (r) { return r.ok ? r.text() : ""; }); };
    readDefinitions(urls, read, QUERY_NAMES, definitions).then(function () {
      scanLoader(read);
      // Spotify loads the search screen's script late; look again if it was not there yet.
      const found = SEARCH_QUERIES.some(function (n) { return !!definitions[n]; });
      if (!found && attempt < SCAN_AGAIN_MS.length) setTimeout(function () { scanScripts(attempt + 1); }, SCAN_AGAIN_MS[attempt]);
    }, function () { /* search then uses the plain request */ });
  }

  // Some saved queries are in no script the page has loaded yet: an artist's
  // page is in one Spotify loads only when an artist is opened. Once, the
  // loader is asked what it holds and which scripts go with those screens,
  // and those are read as text. Nothing is run.
  let loaderScanned = false;
  function scanLoader(read) {
    if (loaderScanned || QUERY_NAMES.every(function (n) { return !!definitions[n]; })) return;
    loaderScanned = true;
    const loader = takeLoader(window);
    if (!loader) return;
    const pause = function () { return new Promise(function (done) { setTimeout(done, 0); }); };
    readLoader(loader, QUERY_NAMES, definitions, pause).then(function (files) {
      const base = typeof loader.p === "string" && loader.p ? loader.p : "/";
      const list = [];
      for (const f of files.slice(0, MAX_LAZY_SCRIPTS)) {
        try { list.push(new URL(base + f, window.location.href).href); } catch (e) { /* not an address */ }
      }
      return readDefinitions(scriptUrls(list, window.location.origin), read, QUERY_NAMES, definitions);
    }).catch(function () { /* the plain request is used instead */ });
  }

  function tryBuild() {
    const platform = findPlatform(fiberRoot(document.getElementById("main")), MAX_FIBERS);
    if (!platform) return false;
    let svc;
    try { svc = readServices(platform.getRegistry()); } catch (e) { return false; }
    const player = svc.PlayerAPI;
    // The player has no state for a moment after Spotify starts.
    if (missing(svc).length || !(player._state || player.getState())) return false;
    let data = null;
    try { data = typeof platform.getPlatformData === "function" ? platform.getPlatformData() : null; } catch (e) { /* optional */ }
    const auth = svc.AuthorizationAPI;
    window.__wowifyHost = buildHost(svc, {
      now: function () { return Date.now(); },
      fetch: function (url, init) { return window.fetch(url, init); },
      storage: window.localStorage,
      version: versionOf(platform, navigator.userAgent),
      username: userOf(platform),
      appPlatform: (data && typeof data.app_platform === "string" && data.app_platform) || "Win32_x86_64",
      token: function () {
        try {
          const st = auth && typeof auth.getState === "function" ? auth.getState() : null;
          return (st && st.token && st.token.accessToken) || "";
        } catch (e) { return ""; }
      },
      bridge: { socket: bridge.socket },
      definitions: definitions,
    });
    scanScripts(0);
    return true;
  }

  // userOf reads the signed-in user's name, which names their Liked Songs.
  function userOf(platform) {
    try {
      if (typeof platform.username === "string" && platform.username) return platform.username;
      const u = platform.initialUser;
      return u && typeof u.username === "string" ? u.username : "";
    } catch (e) { return ""; }
  }

  const startedAt = Date.now();
  (function wait() {
    let ok = false;
    try { ok = tryBuild(); } catch (e) { ok = false; }
    if (ok) {
      // wowify.js may have been run before the host existed; it asks to be
      // started again through this event.
      try { window.dispatchEvent(new Event("wowify:host")); } catch (e) { /* it polls too */ }
      return;
    }
    if (Date.now() - startedAt < FIND_FOR_MS) { setTimeout(wait, FIND_EVERY_MS); return; }
    // Spotify's services were not found (signed out, or a build this adapter
    // does not know). Step aside, so a copy of wowify.js that Spicetify loaded
    // stops waiting for this one and starts by itself.
    window.__wowifyAdapter = false;
    try { window.dispatchEvent(new Event("wowify:host")); } catch (e) { /* nothing is waiting */ }
  })();
})();
