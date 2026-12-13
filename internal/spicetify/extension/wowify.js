// WoWify for Spicetify: the optional Spotify side of WoWify.
//
// WoWify shows your music inside World of Warcraft: Forever. For Spotify the
// companion app can read the Windows media session, which works without this
// file. This extension adds what Windows does not expose: liking the current
// track and listing the upcoming queue.
//
// What it does
//   - Connects to the WoWify companion on this PC, only to ws://127.0.0.1:<port>
//     (ports 47611 to 47615). It makes no other network request.
//   - Sends the current track (title, artist, album), play state, position,
//     shuffle, repeat, whether it is liked, and the next 20 queued tracks
//     (title, artist, length).
//   - Runs exactly eight commands the companion can ask for: play, pause,
//     next, prev, seek, shuffle, repeat, like. Anything else is refused.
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
    return {
      type: "state",
      playing: !d.isPaused && !!(item.uri || md.title),
      title: text(md.title),
      artist: text(md.artist_name),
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
      },
    };
  }

  // The first 20 upcoming tracks that have a title, as the companion wants them.
  function trimQueue(nextTracks) {
    const out = [];
    if (!Array.isArray(nextTracks)) return out;
    for (let i = 0; i < nextTracks.length && out.length < MAX_QUEUE; i++) {
      const e = nextTracks[i];
      const md = e && e.contextTrack && e.contextTrack.metadata;
      if (!md || !text(md.title)) continue;
      out.push({ title: text(md.title), artist: text(md.artist_name), durationMs: ms(md.duration) });
    }
    return out;
  }

  // Equal lists give equal keys; any change or reorder changes the key.
  function queueKey(tracks) {
    return (tracks || [])
      .map(function (t) { return [t.title, t.artist, t.durationMs].join("\u0001"); })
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

  const helpers = { buildState, trimQueue, queueKey, nextBackoff, cleanCode, PORTS, PROTO };
  if (typeof module !== "undefined" && module.exports) module.exports = helpers;
  if (typeof Spicetify === "undefined") return;

  // ---- Runtime (inside Spotify) --------------------------------------------

  async function main() {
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
      return data;
    }

    function spotifyVersion() {
      try { return text(Spicetify.Platform && Spicetify.Platform.version); } catch (e) { return ""; }
    }

    // ---- Connection state ----
    let ws = null;
    let connected = false;
    let pendingCode = "";
    let retryTimer = null;
    let delay = 0;
    let statusText = "";
    let statusEl = null;

    function getToken() { return text(Spicetify.LocalStorage.get(TOKEN_KEY)); }

    function setStatus(s) {
      statusText = s;
      if (statusEl) statusEl.textContent = s;
    }

    function idleStatus() {
      return getToken() ? "Connecting" : "Not paired";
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
      const snap = snapshot();
      const msg = buildState(snap, readHeart(), caps);
      if (send(msg)) last = { msg: msg, at: Date.now() };
    }

    function stateChanged() {
      if (!last) return true;
      const snap = snapshot();
      const m = buildState(snap, readHeart(), caps);
      const p = last.msg;
      if (m.liked !== p.liked || m.shuffle !== p.shuffle || m.repeat !== p.repeat) return true;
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
      if (send({ type: "queue", tracks: tracks })) lastQueueKey = key;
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
        case "like":
          if (!caps.like) return "like unavailable";
          // Only toggle when the heart differs, so "like" on a liked track is a no-op.
          if (!!Player.getHeart() !== !!arg) Player.toggleHeart();
          return null;
      }
      return "unknown command";
    }

    function onCommand(m) {
      let err;
      try {
        err = runCommand(m.name, m.arg);
      } catch (e) {
        err = "failed";
        if (m.name === "like") caps.like = false;
        else if (m.name === "seek") caps.seek = false;
        else if (m.name === "shuffle") caps.shuffle = false;
        else if (m.name === "repeat") caps.repeat = false;
      }
      const ack = { type: "ack", id: m.id, ok: err === null };
      if (err !== null) ack.error = err;
      send(ack);
      if (err === "failed") { sendState(); return; }
      // Spotify reports a like, shuffle or repeat change a moment after it
      // was asked for; say so as soon as it shows instead of at the next poll.
      if (err === null && (m.name === "like" || m.name === "shuffle" || m.name === "repeat")) {
        setTimeout(sendState, 400);
        setTimeout(sendState, 1600);
      }
    }

    // ---- Socket ----
    function scheduleReconnect() {
      if (retryTimer) clearTimeout(retryTimer);
      delay = nextBackoff(delay);
      retryTimer = setTimeout(function () { retryTimer = null; connect(0); }, delay);
    }

    // Tries PORTS[portIdx]; when nothing answers there, the next one, and
    // after the last one waits for the backoff. Never more than one socket.
    function connect(portIdx) {
      if (ws) return;
      const token = getToken();
      const code = token ? "" : pendingCode;
      if (!token && !code) { setStatus("Not paired"); return; }
      const kind = token ? "token" : "code";
      let opened = false;
      let welcomed = false;
      let failure = "";
      let welcomeTimer = null;
      let sock;
      setStatus("Connecting");
      try {
        sock = new WebSocket("ws://127.0.0.1:" + PORTS[portIdx]);
      } catch (e) {
        scheduleReconnect();
        return;
      }
      ws = sock;
      sock.onopen = function () {
        opened = true;
        const hello = { type: "hello", proto: PROTO, extVersion: EXT_VERSION, spotifyVersion: spotifyVersion() };
        if (token) hello.token = token; else hello.code = code;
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
          if (m.token) Spicetify.LocalStorage.set(TOKEN_KEY, text(m.token));
          pendingCode = "";
          welcomed = true;
          connected = true;
          delay = 0;
          clearTimeout(welcomeTimer);
          setStatus("Connected");
          last = null;
          sendState();
          sendQueue(true);
        } else if (m.type === "error") {
          failure = text(m.reason) || "Refused";
          if (kind === "token") {
            Spicetify.LocalStorage.remove(TOKEN_KEY);
            failure = "Pairing needed";
          } else {
            pendingCode = "";
          }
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
        // Nothing there, or something that is not the companion: try the next port.
        if (!welcomed && !failure && portIdx + 1 < PORTS.length) { connect(portIdx + 1); return; }
        if (failure) setStatus(failure);
        else if (!welcomed) setStatus(idleStatus());
        else setStatus("Connecting");
        if (getToken() || pendingCode) scheduleReconnect();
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
      setStatus("Not paired");
    }

    // ---- Events and timers (created once; no-ops while disconnected) ----
    // onprogress fires every 100 ms and is deliberately not listened to.
    Player.addEventListener("songchange", sendState);
    Player.addEventListener("onplaypause", sendState);
    setInterval(function () {
      if (!connected) return;
      if (!last || Date.now() - last.at >= RESYNC_MS || stateChanged()) sendState();
    }, 1000);
    setInterval(function () { sendQueue(false); }, 2000);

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

    new Spicetify.Menu.Item("WoWify", false, openDialog).register();

    setStatus(idleStatus());
    connect(0);
  }

  main();
})();
