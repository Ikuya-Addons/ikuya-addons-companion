(function () {
  'use strict';

  // The page keeps no state that matters. It renders the last snapshot it was
  // given, asks for a fresh one once a second while it is visible and after
  // every action, and sends named actions back. Everything is drawn with
  // textContent and DOM methods; no snapshot text is ever parsed as markup.

  var params = new URLSearchParams(location.search);
  var bridge = window.chrome && window.chrome.webview ? window.chrome.webview : null;
  var fixtureName = params.get('fixture') || (bridge ? '' : 'firstrun');
  var forcedTheme = params.get('theme');
  var forcedPage = params.get('page');
  var root = document.documentElement;

  function $(id) { return document.getElementById(id); }
  function show(node, on) { node.hidden = !on; }
  function setText(node, text) { if (node.textContent !== text) { node.textContent = text; } }

  // Restarts a CSS animation class on a node.
  function replay(node, cls) {
    node.classList.remove(cls);
    void node.offsetWidth;
    node.classList.add(cls);
  }
  // Sets text and, when it replaces earlier text, lets the new text ease in.
  function swapText(node, text) {
    if (node.textContent === text) { return; }
    var had = node.textContent !== '';
    node.textContent = text;
    if (had && ready) { replay(node, 'swap'); }
  }

  // ---- fixtures: canned snapshots shaped like the Go Snapshot, for checking the page in any browser ----

  function baseSnapshot() {
    return {
      version: '0.1.0', page: 'settings', setupDone: true,
      headline: 'Hole - Welcome To Rainbow', sub: 'Linked. Playing', flowing: true,
      game: { folder: 'C:\\Program Files (x86)\\World of Warcraft', found: true, error: '' },
      addon: { state: 'ok', version: '0.1.0', hint: '' },
      linked: true, linkHint: '',
      spotify: { enabled: false, state: 'off', code: '', mismatch: '', port: 0, installed: false, current: false, found: true,
        commands: ['spicetify config extensions wowify.js', 'spicetify apply'],
        removeCommands: ['spicetify config extensions wowify.js-', 'spicetify apply'],
        cli: { state: 'installed', version: '2.46.7', latest: '2.46.7', external: false, step: '', error: '', lines: [],
          canRemoveFolders: true, marketplace: false, registered: true } },
      toolsMark: false,
      settings: { musicApp: 'spotify', autostart: true, autoUpdate: false, onlineLyrics: false, appearance: 'night', capture: 'screen',
        notifications: true, spicetifyAutoUpdate: false },
      update: { state: 'idle', version: '', notes: '', done: 0, total: 0, error: '', pageUrl: '', needsConfirm: false, confirmNote: '' },
      direct: { state: 'off', error: '', autoReopen: true },
      account: { state: 'off', name: '', error: '', signInNote: '', clientId: '', follow: 'pc',
        redirectUri: 'http://127.0.0.1:47620/callback', yielding: false },
      toast: null
    };
  }
  var notes = 'Seeking answers in under half a second\nOutlines stay sharp at every player size\nFinds the game on more installs';
  var fakeId = '0123456789abcdef0123456789abcdef'; // a made-up value for the fixtures
  var releaseUrl = 'https://github.com/example/wowify/releases/tag/v0.2.0';

  function fixture(name) {
    var s = baseSnapshot();
    switch (name) {
      case 'cli-none': s.page = 'tools'; s.spotify.cli.state = 'notInstalled'; s.spotify.cli.version = ''; s.spotify.cli.latest = ''; break;
      case 'cli-working': s.page = 'tools'; s.spotify.cli.state = 'working'; s.spotify.cli.step = 'Installing Spicetify: setting up'; break;
      case 'cli-failed': s.page = 'tools'; s.spotify.cli.state = 'failed'; s.spotify.cli.error = 'Spicetify could not be applied to Spotify.';
        s.spotify.cli.lines = ['error  Spotify version 1.2.99 is not supported by this Spicetify', 'warning  backup is out of date', 'Run "spicetify restore backup apply" to continue.'];
        break;
      case 'cli-update': s.page = 'tools'; s.spotify.cli.state = 'updateAvailable'; s.spotify.cli.version = '2.46.1'; s.toolsMark = true; break;
      case 'cli-unregistered': s.page = 'tools'; s.spotify.cli.registered = false; break;
      case 'cli-needsapply': s.page = 'tools'; s.spotify.cli.state = 'needsApply'; s.toolsMark = true; break;
      case 'cli-installed': s.page = 'tools'; break;
      case 'cli-nospotify': s.page = 'tools'; s.spotify.cli.state = 'noSpotify'; s.spotify.cli.version = ''; s.spotify.cli.latest = ''; break;
      case 'cli-external': s.page = 'tools'; s.spotify.cli.state = 'updateAvailable'; s.spotify.cli.version = '2.46.1'; s.spotify.cli.external = true;
        s.spotify.cli.canRemoveFolders = false; s.spotify.enabled = true; s.spotify.state = 'waiting'; s.spotify.installed = true; s.spotify.current = true; break;
      case 'direct-off': break;
      case 'direct-starting': s.direct.state = 'starting'; break;
      case 'direct-signin': s.direct.state = 'starting'; s.direct.error = 'Sign in to Spotify to finish connecting.'; break;
      case 'direct-connected': s.direct.state = 'connected'; break;
      case 'direct-reopen': s.direct.state = 'needsReopen'; s.sub = 'Linked. Using the Windows media session'; break;
      case 'direct-failed': s.direct.state = 'failed'; s.direct.error = 'Spotify did not answer. Try again.'; break;
      case 'direct-unsupported': s.direct.state = 'unsupported';
        s.direct.error = 'This is the Microsoft Store version of Spotify. Install Spotify from spotify.com to use this.'; break;
      case 'linked':
        s.update.state = 'available'; s.update.version = '0.2.0'; s.update.notes = notes; s.update.pageUrl = releaseUrl;
        s.toast = { text: 'WoWify 0.2.0 is ready to install', action: 'showPage:updates', label: 'See what changed' };
        break;
      case 'update':
        s.page = 'updates';
        s.update.state = 'available'; s.update.version = '0.2.0'; s.update.notes = notes; s.update.pageUrl = releaseUrl;
        break;
      case 'updating':
        s.page = 'updates';
        s.update.state = 'downloading'; s.update.version = '0.2.0'; s.update.notes = notes; s.update.pageUrl = releaseUrl;
        s.update.done = 2097152; s.update.total = 3355443;
        break;
      case 'failed':
        s.page = 'updates';
        s.update.state = 'failed'; s.update.version = '0.2.0'; s.update.notes = notes; s.update.pageUrl = releaseUrl;
        s.update.error = 'The download did not finish. Check the connection and try again.';
        break;
      case 'nowrite':
        s.page = 'updates';
        s.update.state = 'notWritable'; s.update.version = '0.2.0'; s.update.notes = notes; s.update.pageUrl = releaseUrl;
        break;
      case 'spotify-pairing':
        s.spotify.enabled = true; s.spotify.state = 'pairing'; s.spotify.code = 'K7QX2M'; s.spotify.port = 47611;
        s.spotify.installed = true; s.spotify.current = true;
        break;
      case 'spotify-notinstalled':
        s.spotify.enabled = true; s.spotify.state = 'notInstalled'; s.spotify.port = 47611;
        break;
      case 'spotify-outdated':
        s.spotify.enabled = true; s.spotify.state = 'waiting'; s.spotify.port = 47611;
        s.spotify.installed = true; s.spotify.current = false;
        break;
      case 'spotify-connected':
        s.spotify.enabled = true; s.spotify.state = 'connected'; s.spotify.port = 47611;
        s.spotify.installed = true; s.spotify.current = true;
        break;
      case 'spotify-notfound':
        s.spotify.enabled = true; s.spotify.state = 'notFound'; s.spotify.found = false;
        break;
      case 'spotify-busy':
        s.spotify.enabled = true; s.spotify.state = 'portsBusy';
        break;
      case 'spotify-mismatch':
        s.spotify.enabled = true; s.spotify.state = 'mismatch'; s.spotify.mismatch = 'extension'; s.spotify.installed = true; s.spotify.current = true;
        break;
      case 'account-connected':
        s.account.state = 'connected'; s.account.name = 'Ada'; s.account.clientId = fakeId;
        break;
      case 'account-signin':
        s.account.state = 'signIn'; s.account.name = 'Ada'; s.account.clientId = fakeId;
        s.account.signInNote = 'Spotify asks you to sign in again every six months.';
        break;
      case 'account-premium':
        s.account.state = 'premium'; s.account.clientId = fakeId; s.account.error = 'This needs Spotify Premium.';
        break;
      case 'account-failed':
        s.account.state = 'failed'; s.account.clientId = fakeId;
        s.account.error = 'Spotify did not accept the Client ID or the Redirect URI. Check both against your app on Spotify.';
        break;
      case 'account-saved':
        s.account.clientId = fakeId;
        break;
      case 'account-yielding':
        s.account.state = 'connected'; s.account.yielding = true;
        break;
      default: // firstrun
        s.page = 'setup'; s.setupDone = false; s.linked = false; s.flowing = false;
        s.headline = 'Set up WoWify';
        s.sub = 'Three steps. The last one happens by itself when the game is open.';
        s.addon = { state: 'missing', version: '', hint: '' };
    }
    return s;
  }

  // ---- transport ----

  var nextId = 1;
  var pending = {};
  var pendingCount = 0;
  var last = null;          // the last snapshot rendered
  var localToast = null;    // an error from a failed action, shown when the snapshot has no toast
  var toastTimer = 0;
  var lastFolderSent = '';  // the folder value already on its way, so Enter then blur sends it once
  var fixtureState = null;
  var notices = false;
  var reportedTheme = '';
  var ready = false;        // the first snapshot has been drawn
  var lastView = '';        // the page on screen, so only a real change animates
  var toastSwap = 0;
  var walk = null;          // the walkthrough, when it is open: { step, cid, starting }
  var removedAsked = false; // the extension was removed from this window, so its two commands are shown

  function send(action, arg) {
    if (!bridge) { fixtureAction(action, arg); return; }
    var id = nextId++;
    pending[id] = { t: Date.now(), a: action };
    pendingCount++;
    var req = { id: id, action: action };
    if (arg !== undefined) { req.arg = arg; }
    bridge.postMessage(JSON.stringify(req));
  }

  function fixtureAction(action, arg) {
    var s = fixtureState;
    if (action === 'showPage' && typeof arg === 'string') { s.page = arg; }
    if (action === 'dismissToast') { s.toast = null; }
    if (action === 'setAppearance' && typeof arg === 'string') { s.settings.appearance = arg; }
    if (action === 'setMusicApp') { s.settings.musicApp = arg; }
    if (action === 'setCapture') { s.settings.capture = arg; }
    if (action === 'setAutostart') { s.settings.autostart = !!arg; }
    if (action === 'setAutoUpdate') { s.settings.autoUpdate = !!arg; }
    if (action === 'setOnlineLyrics') { s.settings.onlineLyrics = !!arg; }
    if (action === 'setNotifications') { s.settings.notifications = !!arg; }
    if (action === 'setSpicetifyAutoUpdate') { s.settings.spicetifyAutoUpdate = !!arg; }
    fixtureCLI(s, action, arg);
    fixtureSpotify(s.spotify, action, arg);
    fixtureDirect(s.direct, action, arg);
    fixtureAccount(s.account, action, arg);
    render(s);
  }

  // Just enough of the Go side's behaviour to click through the Tools page; every job ends at once.
  function fixtureCLI(s, action, arg) {
    var c = s.spotify.cli;
    if (action === 'cliInstall') { c.state = 'installed'; c.version = '2.46.7'; c.latest = '2.46.7'; c.canRemoveFolders = true; c.marketplace = !!(arg && arg.marketplace); }
    if (action === 'cliUpdate') { c.state = 'installed'; c.version = c.latest; }
    if (action === 'cliApply' || action === 'cliRetry') { c.state = 'installed'; c.error = ''; c.lines = []; }
    if (action === 'cliMarketplace') { c.marketplace = true; }
    if (action === 'cliRegister') { c.registered = true; }
    if (action === 'cliRemove') { c.state = 'notInstalled'; c.version = ''; c.marketplace = false; c.external = false; c.lines = c.canRemoveFolders ? [] : ['Left in place: C:\\Users\\player\\AppData\\Local\\spicetify']; }
    if (action.indexOf('cli') === 0) { s.toolsMark = c.state === 'needsApply' || (c.state === 'updateAvailable' && !s.settings.spicetifyAutoUpdate && !c.external); }
  }

  function fixtureAccount(a, action, arg) {
    if (action === 'accountBegin') {
      if (walk) { walk.starting = false; }
      if (typeof arg === 'string') { a.clientId = arg; }
      a.state = a.clientId ? 'waiting' : 'off';
    }
    if (action === 'accountCancel' && a.state === 'waiting') { a.state = 'off'; }
    if (action === 'accountDisconnect') { a.state = 'off'; a.name = ''; }
    if (action === 'accountFollow') { a.follow = arg === 'any' ? 'any' : 'pc'; }
  }

  function fixtureDirect(d, action, arg) {
    if (action === 'setSpotifyDirect') { d.state = arg === true ? 'connected' : 'off'; d.error = ''; }
    if (action === 'directReopen') { d.state = 'connected'; d.error = ''; }
    if (action === 'setSpotifyDirectAutoReopen') { d.autoReopen = !!arg; }
  }

  // Just enough of the Go side's behaviour to click through the Spotify section.
  function fixtureSpotify(sp, action, arg) {
    if (action === 'setSpicetify') {
      sp.enabled = !!arg;
      sp.state = !arg ? 'off' : (sp.installed ? 'pairing' : 'notInstalled');
      sp.code = sp.state === 'pairing' ? 'K7QX2M' : '';
    }
    if (action === 'installExtension') { sp.installed = true; sp.current = true; sp.state = 'pairing'; sp.code = 'K7QX2M'; removedAsked = false; }
    if (action === 'removeExtension') { sp.installed = false; sp.current = false; sp.state = 'notInstalled'; sp.code = ''; removedAsked = true; }
    if (action === 'forgetExtension') { sp.state = 'pairing'; sp.code = 'K7QX2M'; }
  }

  function onMessage(ev) {
    var m;
    try { m = typeof ev.data === 'string' ? JSON.parse(ev.data) : null; } catch (e) { return; }
    // The host echoes every request back; only replies carry a boolean ok.
    if (!m || typeof m !== 'object' || typeof m.ok !== 'boolean') { return; }
    if (m.id && Object.prototype.hasOwnProperty.call(pending, m.id)) {
      var req = pending[m.id];
      delete pending[m.id];
      pendingCount--;
      if (req.a === 'setFolder') { lastFolderSent = ''; }
      // A failure stays on screen until it is dismissed, a later action (not the
      // polling snapshot) succeeds, or a few seconds pass.
      if (!m.ok) { localToast = m.error || 'Something went wrong.'; armToastTimer(); }
      else if (req.a !== 'snapshot') { localToast = null; armToastTimer(); }
      if (req.a === 'accountBegin' && walk) { walk.starting = false; }
      if (m.ok && req.a === 'removeExtension') { removedAsked = true; }
      if (m.ok && req.a === 'installExtension') { removedAsked = false; }
    }
    if (m.snapshot) { render(m.snapshot); } else if (last) { render(last); }
  }

  function armToastTimer() {
    if (toastTimer) { clearTimeout(toastTimer); toastTimer = 0; }
    if (localToast) {
      toastTimer = setTimeout(function () {
        toastTimer = 0;
        localToast = null;
        if (last) { render(last); }
      }, 8000);
    }
  }

  // ---- rendering ----

  function effectiveTheme(s) {
    if (forcedTheme === 'night' || forcedTheme === 'day') { return forcedTheme; }
    var a = s && s.settings ? s.settings.appearance : 'system';
    if (a === 'night' || a === 'day') { return a; }
    return window.matchMedia('(prefers-color-scheme: light)').matches ? 'day' : 'night';
  }

  function applyTheme(s) {
    var t = effectiveTheme(s);
    if (root.getAttribute('data-theme') !== t) { root.setAttribute('data-theme', t); }
  }

  // The window matches its title bar to the theme; it is told once the page has drawn.
  function reportTheme(s) {
    var t = effectiveTheme(s);
    if (bridge && t !== reportedTheme) { reportedTheme = t; send('theme', t); }
  }

  function render(s) {
    last = s;
    cliSent = false;
    applyTheme(s);
    root.setAttribute('data-field', s.flowing ? 'on' : 'off');
    root.setAttribute('data-linked', s.linked ? 'on' : 'off');
    swapText($('headline'), s.headline || 'WoWify');
    // While a track plays, the line above the title says so and the line
    // under it is not needed.
    var playing = !!s.flowing;
    show($('eyebrow'), playing);
    show($('sub'), !playing);
    swapText($('sub'), s.sub || '');

    var page = s.setupDone ? s.page : 'setup';
    if (forcedPage && fixtureName) { page = forcedPage; }
    var navs = document.querySelectorAll('.navbtn');
    for (var i = 0; i < navs.length; i++) {
      if (navs[i].getAttribute('data-page') === page) { navs[i].setAttribute('aria-current', 'page'); }
      else { navs[i].removeAttribute('aria-current'); }
    }
    show($('upd-mark'), s.update.state === 'available');
    show($('tools-mark'), !!s.toolsMark);

    var sections = document.querySelectorAll('.sect[data-page]');
    for (var j = 0; j < sections.length; j++) {
      show(sections[j], !notices && !walk && sections[j].getAttribute('data-page') === page);
    }
    show($('p-notices'), notices);
    show($('p-account'), !!walk && !notices);
    show($('nav'), !!s.setupDone && !notices && !walk);

    var view = notices ? 'notices' : (walk ? 'account' : page);
    if (view !== lastView) {
      if (ready) {
        var shown = notices ? $('p-notices') : document.querySelector('.sect[data-page="' + page + '"]');
        if (shown) { replay(shown, 'enter'); }
      }
      lastView = view;
    }
    placeNavBar();

    if (page !== 'tools') { cliAsk = ''; }
    renderSetup(s);
    renderSettings(s);
    renderSpotify(s);
    renderTools(s);
    renderAccount(s);
    renderWalk(s);
    renderUpdates(s);
    renderToast(s);
    reportTheme(s);
    if (!ready) { ready = true; root.setAttribute('data-ready', ''); }
  }

  // Moves the bar under the current page's name. The first placement does not
  // animate; later ones slide.
  function placeNavBar() {
    var nav = $('nav');
    if (nav.hidden) { return; }
    var cur = nav.querySelector('.navbtn[aria-current="page"]');
    nav.style.setProperty('--nav-x', (cur ? cur.offsetLeft : 0) + 'px');
    nav.style.setProperty('--nav-w', (cur ? cur.offsetWidth : 0) + 'px');
    if (!nav.classList.contains('live')) {
      requestAnimationFrame(function () { nav.classList.add('live'); });
    }
  }

  function setFolderValue(input, value) {
    if (document.activeElement !== input && input.value !== value) { input.value = value; }
  }

  function renderSetup(s) {
    var addonState = s.addon.state;
    var done1 = !!s.game.found;
    var done2 = done1 && (addonState === 'ok' || addonState === 'dev' || addonState === 'newer' || addonState === 'unknown');
    var done3 = !!s.linked;
    var states = [done1, done2, done3];
    var current = -1;
    for (var i = 0; i < 3; i++) {
      var li = $('st' + (i + 1));
      var cls = '';
      if (states[i]) { cls = 'done'; }
      else if (current < 0) { cls = 'next'; current = i; }
      else { cls = 'later'; }
      if (li.className !== cls) { li.className = cls; }
    }

    setText($('st1-title'), done1 || s.game.folder ? 'World of Warcraft is found' : 'Find World of Warcraft');
    setFolderValue($('setup-folder'), s.game.folder || '');
    setText($('st1-note'), s.game.error || (!done1 && !s.game.folder ? 'Not found yet. Choose the folder that holds the game.' : ''));

    var note2 = s.addon.hint;
    if (!note2) {
      if (addonState === 'missing') { note2 = 'It is not in this folder yet. WoWify can put it there.'; }
      else if (s.addon.version) { note2 = 'Installed, version ' + s.addon.version + '.'; }
      else { note2 = 'Installed.'; }
    }
    setText($('st2-note'), note2);

    var note3 = s.linkHint;
    if (!note3) { note3 = done3 ? 'Linked.' : 'Open the game and log in. If it is already open, type /reload.'; }
    setText($('st3-note'), note3);

    var btn = $('install');
    show(btn.parentNode, addonState !== 'ok' && addonState !== 'dev');
    btn.disabled = !done1;

    markChoice($('cap-choice'), s.settings.capture);
  }

  function renderSettings(s) {
    setFolderValue($('set-folder'), s.game.folder || '');
    setText($('set-folder-note'), s.game.error || '');
    var music = $('set-music');
    if (document.activeElement !== music && music.value !== s.settings.musicApp) { music.value = s.settings.musicApp; }
    $('set-autostart').checked = !!s.settings.autostart;
    $('set-autoupdate').checked = !!s.settings.autoUpdate;
    $('set-lyrics').checked = !!s.settings.onlineLyrics;
    $('set-notifications').checked = s.settings.notifications !== false;
    markChoice($('appearance-choice'), s.settings.appearance);
  }

  var spotifyLines = {
    notFound: 'Spicetify was not found on this PC.',
    notInstalled: 'Install the WoWify extension to continue.',
    pairing: 'In Spotify, open your profile menu, choose WoWify and type this code:',
    waiting: 'Waiting for Spotify.',
    connected: 'Connected to Spotify.',
    portsBusy: 'Could not listen on this PC (ports 47611-47615 are in use).'
  };

  var directLines = {
    starting: 'Starting Spotify.',
    connected: 'Connected to Spotify.',
    needsReopen: 'Spotify was opened another way. WoWify needs to reopen it.',
    failed: 'Could not connect to Spotify.',
    unsupported: 'Spotify was not found on this PC.'
  };
  var directAsk = '';       // 'on' or 'off' while the page is asking before the switch takes effect

  function renderDirect(s) {
    var d = s.direct || { state: 'off', error: '', autoReopen: true };
    var on = d.state !== 'off';
    // The answer the player was asked for no longer applies once the state moved.
    if ((directAsk === 'on' && on) || (directAsk === 'off' && !on)) { directAsk = ''; }
    $('set-direct').checked = directAsk ? directAsk === 'on' : on;

    show($('direct-body'), on || !!directAsk);
    show($('direct-ask'), !!directAsk);
    show($('direct-terms'), directAsk === 'on');
    setText($('direct-ask-lead'), directAsk === 'on' ? 'Before this is turned on:' : (directAsk === 'off' ? 'Spotify will close.' : ''));
    setText($('direct-yes'), directAsk === 'off' ? 'Turn off' : 'Turn on');

    var line = '';
    if (on && !directAsk) {
      // The companion's own sentence wins where it has one: why it failed, or
      // what it is waiting for while Spotify starts.
      var own = d.state === 'failed' || d.state === 'unsupported' || d.state === 'starting';
      line = own && d.error ? d.error : (directLines[d.state] || '');
    }
    setText($('direct-line'), line);
    var act = $('direct-reopen');
    show(act, !directAsk && (d.state === 'needsReopen' || d.state === 'failed'));
    setText(act, d.state === 'failed' ? 'Try again' : 'Reopen Spotify');
    show($('direct-auto-set'), on && d.state !== 'unsupported');
    $('set-direct-auto').checked = !!d.autoReopen;
  }

  function renderSpotify(s) {
    renderDirect(s);
    var sp = s.spotify;
    var state = sp.state;
    $('set-spotify').checked = !!sp.enabled;
    var on = state !== 'off';
    show($('spot-body'), on);
    if (!on) { return; }

    var line = spotifyLines[state] || '';
    if (state === 'mismatch') {
      line = 'WoWify and its Spotify extension are different versions. Update the ' + (sp.mismatch || 'extension') + '.';
    }
    setText($('spot-line'), line);

    var code = $('spot-code');
    show(code, state === 'pairing' && !!sp.code);
    setText(code, state === 'pairing' ? sp.code : '');

    var outdated = sp.installed && !sp.current;
    var note = $('spot-note');
    show(note, outdated);
    setText(note, outdated ? 'The extension needs updating.' : '');

    // Two commands finish an install or a removal; they are shown as long as
    // they are still to be run.
    var cmds = null;
    var lead = '';
    // The companion adds the extension itself wherever it can run Spicetify (Tools,
    // or the Install button here); the commands are for a build that cannot.
    var cli = cliOf(s);
    var canRun = cli.state !== '';
    if (sp.installed && state !== 'connected' && !canRun) {
      cmds = sp.commands;
      lead = 'Then run these two commands and restart Spotify:';
    } else if (removedAsked && !sp.installed) {
      cmds = sp.removeCommands;
      lead = 'To finish removing it, run these two commands and restart Spotify:';
    }
    show($('spot-cmds'), !!cmds);
    setText($('spot-cmds-lead'), lead);
    renderCommands($('spot-cmds-list'), cmds || []);
    show($('spot-tools'), state === 'notFound' || (cli.state === 'notInstalled' && !!sp.installed));

    var canInstall = sp.found && (state === 'notInstalled' || outdated);
    var btn = $('spot-install');
    show(btn, canInstall);
    setText(btn, sp.installed ? 'Update' : 'Install extension');
    // With Spicetify in reach the button runs the same job as Tools, which also registers and applies.
    btn.setAttribute('data-job', cliPresent(cli.state) && cli.registered === false ? 'register' : '');
    show($('spot-remove'), !!sp.installed);
    show($('spot-forget'), state === 'waiting' || state === 'connected');
  }

  // One row per command: the text, then a Copy button. Rebuilt only when the commands change.
  function renderCommands(list, cmds) {
    var key = cmds.join('\n');
    if (list.getAttribute('data-cmds') === key) { return; }
    list.setAttribute('data-cmds', key);
    list.textContent = '';
    cmds.forEach(function (text) {
      var li = document.createElement('li');
      var code = document.createElement('code');
      code.textContent = text;
      var btn = document.createElement('button');
      btn.type = 'button';
      btn.className = 'text';
      btn.textContent = 'Copy';
      btn.setAttribute('aria-label', 'Copy ' + text);
      btn.addEventListener('click', function () { copyCommand(code, btn); });
      li.appendChild(code);
      li.appendChild(btn);
      list.appendChild(li);
    });
  }

  function copyCommand(code, btn) {
    // The label is swapped with the text, so a screen reader hears the confirmation too.
    var done = function () {
      if (btn.textContent === 'Copied') { return; }
      var label = btn.getAttribute('aria-label');
      btn.textContent = 'Copied';
      if (label) { btn.setAttribute('aria-label', 'Copied'); }
      setTimeout(function () {
        btn.textContent = 'Copy';
        if (label) { btn.setAttribute('aria-label', label); }
      }, 2000);
    };
    // Without clipboard access the text is selected, ready for Ctrl+C.
    var select = function () {
      var range = document.createRange();
      range.selectNodeContents(code);
      var sel = window.getSelection();
      sel.removeAllRanges();
      sel.addRange(range);
    };
    if (navigator.clipboard && navigator.clipboard.writeText) {
      navigator.clipboard.writeText(code.textContent).then(done, select);
    } else {
      select();
    }
  }

  function markChoice(group, value) {
    var bs = group.querySelectorAll('button');
    for (var i = 0; i < bs.length; i++) {
      bs[i].setAttribute('aria-pressed', bs[i].getAttribute('data-value') === value ? 'true' : 'false');
    }
  }

  // ---- tools: Spicetify itself ----

  var cliAsk = '';          // 'install' or 'remove' while the page is asking first

  function cliPresent(st) { return st === 'installed' || st === 'updateAvailable' || st === 'needsApply'; }

  function cliOf(s) {
    var c = s.spotify && s.spotify.cli;
    return c || { state: '', version: '', latest: '', external: false, step: '', error: '', lines: [], canRemoveFolders: false, marketplace: false, registered: false };
  }

  function renderTools(s) {
    $('set-cli-auto').checked = !!s.settings.spicetifyAutoUpdate;
    var c = cliOf(s), sp = s.spotify || {};
    var st = c.state;
    var present = cliPresent(st);
    var unregistered = present && c.registered === false;
    // An answer the player was asked for no longer applies once the state moved.
    if ((cliAsk === 'install' && st !== 'notInstalled') || (cliAsk === 'remove' && !present)) { cliAsk = ''; }

    var line = '', sub = [];
    switch (st) {
      case 'noSpotify': line = 'Install the Spotify desktop app first.'; break;
      case 'working': line = c.step || 'Working.'; break;
      case 'failed': line = c.error || 'Something went wrong.'; break;
      case 'notInstalled': line = 'Spicetify is not installed.'; break;
      case 'needsApply':
        line = 'Spotify was updated and Spicetify needs applying again.';
        if (c.version) { sub.push('You have Spicetify ' + c.version + '.'); }
        break;
      case 'updateAvailable':
        if (unregistered) { break; }
        line = c.latest && c.version ? 'Spicetify ' + c.latest + ' is available (you have ' + c.version + ').' : 'A newer Spicetify is available.';
        if (c.external) { sub.push('Update it with the tool you installed it with.'); }
        break;
      case 'installed': line = c.version ? 'Spicetify ' + c.version + ' is installed.' : 'Spicetify is installed.'; break;
      default: line = 'Looking for Spicetify.';
    }
    if (unregistered) {
      line = c.version ? 'Spicetify ' + c.version + ' is installed, without the WoWify extension.' : 'Spicetify is installed, without the WoWify extension.';
      sub = [];
      if (st === 'updateAvailable' && c.latest) { sub.push('Spicetify ' + c.latest + ' is available.'); }
      if (st === 'updateAvailable' && c.external) { sub.push('Update it with the tool you installed it with.'); }
    }
    if (present && c.marketplace) { sub.push('Marketplace is installed.'); }
    setText($('cli-line'), line);
    setText($('cli-sub'), sub.join(' '));
    show($('cli-meter'), st === 'working');

    // What Spicetify printed is shown as it is; a note about folders left behind is plain text.
    var lines = c.lines || [];
    var trace = $('cli-trace');
    show(trace, st === 'failed' && lines.length > 0);
    setText(trace, st === 'failed' ? lines.join('\n') : '');
    var left = $('cli-left');
    var keep = st === 'failed' ? [] : lines;
    show(left, keep.length > 0);
    var leftKey = keep.join('\n');
    if (left.getAttribute('data-lines') !== leftKey) {
      left.setAttribute('data-lines', leftKey);
      left.textContent = '';
      keep.forEach(function (t) {
        var li = document.createElement('li');
        li.textContent = t;
        left.appendChild(li);
      });
    }

    show($('cli-ask-install'), cliAsk === 'install');
    show($('cli-ask-remove'), cliAsk === 'remove');
    if (cliAsk === 'remove') { renderRemoveTerms(c); }

    var primary = $('cli-primary');
    var act = '', label = '';
    if (st === 'notInstalled') { act = 'install'; label = 'Install Spicetify'; }
    else if (unregistered) { act = 'register'; label = 'Add the WoWify extension'; }
    else if (st === 'needsApply') { act = 'apply'; label = 'Apply again'; }
    else if (st === 'updateAvailable' && !c.external) { act = 'update'; label = 'Update'; }
    else if (st === 'failed') { act = 'retry'; label = 'Try again'; }
    show(primary, act !== '');
    primary.setAttribute('data-act', act);
    setText(primary, label);
    var marketOffered = (st === 'installed' || st === 'updateAvailable') && !c.marketplace;
    show($('cli-marketplace'), marketOffered);
    // These four restart Spotify; the player is told before the click.
    show($('cli-restarts'), !cliAsk && (act === 'apply' || act === 'update' || act === 'register' || marketOffered));
    show($('cli-remove'), present);
    show($('cli-acts'), !cliAsk);
    // One click, one job: nothing more is sent until the next state arrives.
    ['cli-primary', 'cli-marketplace', 'cli-remove', 'cli-install-yes', 'cli-remove-yes'].forEach(function (id) {
      $(id).disabled = cliSent;
    });

    var pointer = present && !sp.enabled && !cliAsk;
    show($('cli-use'), pointer);
    show($('cli-use-go'), pointer);
  }

  function renderRemoveTerms(c) {
    var items = [c.canRemoveFolders ? 'Spotify is put back as it was.' : 'The WoWify extension is taken out of Spotify.', 'Spotify restarts.'];
    if (c.canRemoveFolders) {
      items.push('Spicetify and its folders are deleted, including any themes and extensions in them.');
    } else if (c.external) {
      items.push('Spicetify itself stays installed, with its folders and any themes and extensions in them. Only the WoWify extension is taken out.');
    } else {
      items.push("Spicetify's folders are kept, with any themes and extensions in them. Only the WoWify extension is taken out.");
    }
    var list = $('cli-remove-terms');
    var key = items.join('\n');
    if (list.getAttribute('data-items') === key) { return; }
    list.setAttribute('data-items', key);
    list.textContent = '';
    items.forEach(function (t) {
      var li = document.createElement('li');
      li.textContent = t;
      list.appendChild(li);
    });
  }

  function openCliAsk(kind) {
    cliAsk = kind;
    if (kind === 'install') { $('cli-mkt-tick').checked = false; }
    if (last) { renderTools(last); }
    $(kind === 'install' ? 'cli-ask-install-title' : 'cli-ask-remove-title').focus();
  }

  function closeCliAsk(back) {
    cliAsk = '';
    if (last) { renderTools(last); }
    if (back) { var b = $(back); if (!b.hidden) { b.focus(); } }
  }

  // After the player agrees, focus moves to the state line, which is announced as it changes.
  function confirmCliAsk(action, arg) {
    cliAsk = '';
    cliJob(action, arg);
    $('cli-line').focus();
  }

  // cliJob starts a Spicetify job once; the buttons stay off until the page
  // hears back (or a few seconds pass with no word).
  var cliSent = false;
  function cliJob(action, arg) {
    if (cliSent) { return; }
    cliSent = true;
    send(action, arg);
    if (last) { renderTools(last); }
    setTimeout(function () { if (cliSent) { cliSent = false; if (last) { renderTools(last); } } }, 4000);
  }

  function wireTools() {
    $('cli-primary').addEventListener('click', function () {
      var act = $('cli-primary').getAttribute('data-act');
      if (act === 'install') { openCliAsk('install'); }
      else if (act === 'apply') { cliJob('cliApply'); }
      else if (act === 'register') { cliJob('cliRegister'); }
      else if (act === 'update') { cliJob('cliUpdate'); }
      else if (act === 'retry') { cliJob('cliRetry'); }
    });
    $('cli-marketplace').addEventListener('click', function () { cliJob('cliMarketplace'); });
    $('cli-remove').addEventListener('click', function () { openCliAsk('remove'); });
    $('cli-install-yes').addEventListener('click', function () {
      confirmCliAsk('cliInstall', { marketplace: $('cli-mkt-tick').checked });
    });
    $('cli-install-no').addEventListener('click', function () { closeCliAsk('cli-primary'); });
    $('cli-remove-yes').addEventListener('click', function () { confirmCliAsk('cliRemove'); });
    $('cli-remove-no').addEventListener('click', function () { closeCliAsk('cli-remove'); });
    $('cli-use-go').addEventListener('click', function () { send('showPage', 'settings'); });
    $('spot-tools').addEventListener('click', function () { send('showPage', 'tools'); });
    $('set-cli-auto').addEventListener('change', function (e) { send('setSpicetifyAutoUpdate', e.target.checked); });
    $('set-notifications').addEventListener('change', function (e) { send('setNotifications', e.target.checked); });
    // Escape cancels the question; Enter on the panel itself (not on a button) does nothing.
    document.addEventListener('keydown', function (e) {
      if (!cliAsk) { return; }
      if (e.key === 'Escape') { e.preventDefault(); closeCliAsk(cliAsk === 'install' ? 'cli-primary' : 'cli-remove'); }
    });
    ['cli-ask-install', 'cli-ask-remove'].forEach(function (id) {
      $(id).addEventListener('keydown', function (e) {
        var t = e.target;
        if (e.key === 'Enter' && !(t && t.tagName === 'BUTTON')) { e.preventDefault(); }
      });
    });
  }

  // ---- the Spotify account: the settings entry and the walkthrough ----

  var CLIENT_ID = /^[0-9a-f]{32}$/;
  var walkTitles = ['Connect your Spotify account', 'Fill in the form', 'Paste the Client ID', 'Sign in to Spotify'];

  function account(s) { return s.account || { state: 'off', name: '', error: '', signInNote: '', clientId: '', follow: 'pc', redirectUri: '', yielding: false }; }

  function renderAccount(s) {
    var a = account(s);
    var title = 'Connect your Spotify account';
    var line = 'For Spotify Premium. Leaves the Spotify app alone, with fewer features: no queue editing, and lyrics only when online lyrics are turned on. About five minutes to set up.';
    var act = 'Set up';
    switch (a.state) {
      case 'connected':
        title = a.name ? 'Connected as ' + a.name : 'Connected';
        line = '';
        act = 'Disconnect';
        break;
      case 'signIn':
        title = 'Spotify asked you to sign in again';
        line = a.signInNote || '';
        act = 'Sign in';
        break;
      case 'premium':
        title = 'Spotify account not connected';
        line = a.error || 'This needs Spotify Premium.';
        act = 'Try again';
        break;
      case 'failed':
        title = 'Spotify account not connected';
        line = a.error || '';
        act = 'Try again';
        break;
      case 'waiting':
        title = 'Connecting your Spotify account';
        line = 'Waiting for you to approve in your browser.';
        act = 'Cancel';
        break;
      default:
    }
    setText($('acct-title'), title);
    setText($('acct-line'), line);
    var btn = $('acct-act');
    setText(btn, act);
    btn.setAttribute('data-act', a.state === 'off' || !a.state ? 'setup' : a.state);
    show($('acct-follow'), a.state === 'connected');
    markChoice($('acct-follow-choice'), a.follow === 'any' ? 'any' : 'pc');
    show($('acct-yield'), !!a.yielding);
  }

  function acctAction() {
    var a = account(last);
    switch (a.state) {
      case 'connected': send('accountDisconnect'); break;
      case 'waiting': send('accountCancel'); break;
      case 'signIn': send('accountBegin'); break;
      case 'premium':
      case 'failed':
        if (a.clientId) { send('accountBegin'); } else { openWalk(); }
        break;
      default: openWalk();
    }
  }

  function focusTitle() { $('walk-title').focus(); }

  function openWalk() {
    var saved = account(last).clientId || '';
    walk = { step: saved ? 4 : 1, cid: saved, starting: false };
    if (walk.step === 4) { beginSignIn(); }
    render(last);
    syncCid();
    focusTitle();
  }

  function leaveWalk() {
    if (account(last).state !== 'connected') { send('accountCancel'); }
    walk = null;
    render(last);
    $('acct-act').focus();
  }

  function setStep(n) {
    if (walk.step === 4 && n !== 4 && account(last).state !== 'connected') { send('accountCancel'); }
    walk.step = n;
    if (n === 4) { beginSignIn(); }
    render(last);
    syncCid();
    focusTitle();
  }

  // Starts a sign-in. The Client ID is sent only when it is not the one already saved.
  function beginSignIn() {
    walk.starting = true;
    var saved = account(last).clientId || '';
    if (CLIENT_ID.test(walk.cid) && walk.cid !== saved) { send('accountBegin', walk.cid); } else { send('accountBegin'); }
  }

  function syncCid() {
    var input = $('walk-cid');
    if (document.activeElement !== input && input.value !== walk.cid) { input.value = walk.cid; }
  }

  function renderWalk(s) {
    if (!walk) { return; }
    var a = account(s);
    var n = walk.step;
    setText($('walk-title'), walkTitles[n - 1]);
    var where = $('walk-where');
    where.setAttribute('aria-label', 'Step ' + n + ' of 4');
    var segs = where.children;
    for (var i = 0; i < segs.length; i++) { segs[i].className = i + 1 < n ? 'done' : (i + 1 === n ? 'here' : ''); }
    var steps = document.querySelectorAll('.wstep');
    for (var j = 0; j < steps.length; j++) { show(steps[j], Number(steps[j].getAttribute('data-step')) === n); }
    setText($('cp-uri'), a.redirectUri || '');

    var back = $('walk-back'), go = $('walk-go'), alt = $('walk-alt');
    var goLabel = 'Next', goOn = true, altLabel = '', showBack = true;
    if (n === 1) { goLabel = "Open Spotify's developer site"; altLabel = 'I have done this'; }
    if (n === 3) {
      var ok = CLIENT_ID.test(walk.cid);
      goOn = ok;
      var hint = $('walk-hint');
      setText(hint, ok ? 'That looks like a Client ID.' : 'A Client ID is 32 letters and digits.');
      hint.classList.toggle('bad', !ok);
    }
    if (n === 4) { goLabel = ''; showBack = a.state !== 'connected'; renderSignIn(a); }
    if (n === 4) {
      var st = walk.starting ? 'starting' : a.state;
      if (st === 'connected') { goLabel = 'Done'; }
      else if (st === 'waiting') { altLabel = 'Start again'; }
      else if (st !== 'starting') { goLabel = 'Try again'; }
    }
    setText(go, goLabel);
    show(go, goLabel !== '');
    go.disabled = !goOn;
    setText(alt, altLabel);
    show(alt, altLabel !== '');
    show(back, showBack);
  }

  function renderSignIn(a) {
    var st = walk.starting ? 'starting' : a.state;
    var status = '', note = '', busy = false;
    switch (st) {
      case 'waiting':
        status = 'Waiting for you to approve in your browser';
        note = 'Spotify will list what WoWify may do: see and control what is playing, read your playlists and albums, and like songs.';
        busy = true;
        break;
      case 'connected':
        status = a.name ? 'Connected as ' + a.name : 'Connected';
        note = 'WoWify follows Spotify on this PC. You can change that in Settings.';
        break;
      case 'premium':
        status = a.error || 'This needs Spotify Premium.';
        break;
      case 'failed':
        status = a.error || 'The sign-in did not finish. Try again.';
        break;
      case 'starting':
        status = 'Opening Spotify in your browser';
        busy = true;
        break;
      default:
        // The sign-in never began, so nothing is waiting in the browser.
        status = 'The sign-in did not start. Try again.';
    }
    setText($('walk-status'), status);
    setText($('walk-note'), note);
    show($('walk-meter'), busy);
    show($('walk-other'), !!a.clientId && st !== 'connected');
  }

  function walkGo() {
    var n = walk.step;
    if (n === 1) { send('accountOpenDeveloperSite'); }
    else if (n === 2) { setStep(3); }
    else if (n === 3) { if (CLIENT_ID.test(walk.cid)) { setStep(4); } }
    else {
      var st = walk.starting ? 'starting' : account(last).state;
      if (st === 'connected') { leaveWalk(); }
      else if (st !== 'starting' && st !== 'waiting') { beginSignIn(); render(last); focusTitle(); }
    }
  }

  function walkAlt() {
    if (walk.step === 1) { setStep(2); }
    else if (walk.step === 4) { send('accountCancel'); beginSignIn(); render(last); }
  }

  function walkBack() {
    if (walk.step === 1) { leaveWalk(); } else { setStep(walk.step - 1); }
  }

  function wireWalk() {
    $('acct-act').addEventListener('click', acctAction);
    $('acct-follow-choice').addEventListener('click', function (e) {
      var v = e.target.getAttribute && e.target.getAttribute('data-value');
      if (v) { send('accountFollow', v); }
    });
    $('walk-back').addEventListener('click', walkBack);
    $('walk-go').addEventListener('click', walkGo);
    $('walk-alt').addEventListener('click', walkAlt);
    $('walk-other').addEventListener('click', function () { setStep(3); });
    var input = $('walk-cid');
    input.addEventListener('input', function () {
      var v = input.value.replace(/\s+/g, '').toLowerCase();
      if (v !== input.value) { input.value = v; }
      walk.cid = v;
      renderWalk(last);
    });
    input.addEventListener('keydown', function (e) {
      if (e.key === 'Enter') { e.preventDefault(); if (CLIENT_ID.test(walk.cid)) { setStep(4); } }
    });
    var copies = document.querySelectorAll('[data-copy]');
    for (var i = 0; i < copies.length; i++) {
      copies[i].addEventListener('click', function (e) {
        var btn = e.currentTarget;
        copyCommand($(btn.getAttribute('data-copy')), btn);
      });
    }
    document.addEventListener('keydown', function (e) { if (e.key === 'Escape' && walk && !notices && e.target !== input) { leaveWalk(); } });
  }

  function megabytes(n) { return (n / 1048576).toFixed(1); }

  function renderUpdates(s) {
    var u = s.update;
    var state = u.state;
    var hasVersion = !!u.version;
    setText($('upd-ver'), u.version || s.version || '');

    var lead = '';
    var line = '';
    switch (state) {
      case 'unconfigured': lead = 'Updates are not set up in this build'; break;
      case 'idle': lead = 'You have the latest version'; break;
      case 'checking': lead = 'Checking for updates'; break;
      case 'available': lead = 'You have ' + s.version + '. This updates the companion and the addon together.'; line = 'Afterwards, type /reload in game.'; break;
      case 'downloading':
        lead = 'You have ' + s.version + '. This updates the companion and the addon together.';
        line = u.total > 0
          ? 'Downloading, ' + megabytes(u.done) + ' of ' + megabytes(u.total) + ' MB. Afterwards, type /reload in game.'
          : 'Downloading. Afterwards, type /reload in game.';
        break;
      case 'installing': lead = 'You have ' + s.version + '. This updates the companion and the addon together.'; line = 'Installing. WoWify restarts when this is done.'; break;
      case 'failed': lead = hasVersion ? 'The update did not finish' : 'WoWify could not check for updates'; line = u.error || ''; break;
      case 'notWritable':
        lead = 'WoWify cannot change its own folder, so it cannot update itself.';
        line = 'Download the new version from the release page.';
        break;
      default: lead = '';
    }
    setText($('upd-lead'), lead);
    setText($('upd-line'), line);

    // Notes are plain text, one line each; a leading list marker is dropped.
    var list = $('upd-notes');
    var showNotes = hasVersion && u.notes && (state === 'available' || state === 'downloading' || state === 'installing' || state === 'failed' || state === 'notWritable');
    show(list, !!showNotes);
    var key = showNotes ? u.notes : '';
    if (list.getAttribute('data-notes') !== key) {
      list.setAttribute('data-notes', key);
      list.textContent = '';
      var lines = key.split(/\r?\n/);
      for (var i = 0; i < lines.length; i++) {
        var t = lines[i].replace(/^\s*[-*]\s+/, '').trim();
        if (!t) { continue; }
        var li = document.createElement('li');
        li.textContent = t;
        list.appendChild(li);
      }
    }

    var confirm = $('upd-confirm');
    show(confirm, !!u.needsConfirm);
    // What updating interrupts: the game's link, an attached Spotify, or both.
    var warn = [];
    if (u.needsConfirm && (s.linked || !u.confirmNote)) {
      warn.push('The game is linked. The player shows "not connected" for a few seconds, and you will need to type /reload afterwards.');
    }
    if (u.needsConfirm && u.confirmNote) { warn.push(u.confirmNote); }
    setText(confirm, u.needsConfirm ? warn.join(' ') + ' Press Update now again to go on.' : '');

    var meter = $('upd-meter');
    var progress = state === 'downloading' || state === 'installing';
    var busy = state === 'checking' || (state === 'downloading' && !(u.total > 0));
    show(meter, progress || busy);
    if (busy) {
      meter.setAttribute('data-busy', '');
      meter.removeAttribute('aria-valuenow');
    } else if (progress) {
      meter.removeAttribute('data-busy');
      var p = state === 'installing' ? 1 : Math.max(0, Math.min(1, u.done / u.total));
      meter.style.setProperty('--p', String(p));
      meter.setAttribute('aria-valuenow', String(Math.round(p * 100)));
    }

    show($('upd-release'), !!u.pageUrl && (state === 'available' || state === 'failed' || state === 'notWritable'));
    show($('upd-go'), state === 'available' || state === 'failed');
    setText($('upd-go'), state === 'failed' ? 'Try again' : 'Update now');
    show($('upd-later'), state === 'available');
    show($('upd-check'), state === 'idle');
    $('upd-check').disabled = false;
    var actions = $('upd-go').parentNode;
    show(actions, state === 'available' || state === 'failed' || state === 'idle');
  }

  function renderToast(s) {
    var host = $('toast');
    var t = s.toast || (localToast ? { text: localToast, action: '', label: '' } : null);
    var key = t ? JSON.stringify([t.text, t.action, t.label, !s.toast]) : '';
    if (host.getAttribute('data-key') === key) { return; }
    host.setAttribute('data-key', key);
    // The old toast leaves before the new one arrives.
    if (toastSwap) { clearTimeout(toastSwap); toastSwap = 0; }
    var old = host.firstChild;
    if (old) {
      old.classList.add('out');
      toastSwap = setTimeout(function () { toastSwap = 0; placeToast(host, t, s); }, 160);
    } else {
      placeToast(host, t, s);
    }
  }

  function placeToast(host, t, s) {
    host.textContent = '';
    if (!t) { return; }
    var bar = document.createElement('div');
    bar.className = 'toast';
    var span = document.createElement('span');
    span.textContent = t.text;
    bar.appendChild(span);
    var acts = document.createElement('div');
    acts.className = 'acts';
    if (t.action && t.label) {
      var go = document.createElement('button');
      go.type = 'button';
      go.className = 'text';
      go.textContent = t.label;
      go.addEventListener('click', function () {
        var i = t.action.indexOf(':');
        if (i < 0) { send(t.action); } else { send(t.action.slice(0, i), t.action.slice(i + 1)); }
      });
      acts.appendChild(go);
    }
    var dismiss = document.createElement('button');
    dismiss.type = 'button';
    dismiss.className = 'text';
    dismiss.textContent = '×';
    dismiss.setAttribute('aria-label', 'Dismiss');
    dismiss.title = 'Dismiss';
    dismiss.addEventListener('click', function () {
      localToast = null;
      armToastTimer();
      if (s.toast) { send('dismissToast'); } else { render(last); }
    });
    acts.appendChild(dismiss);
    bar.appendChild(acts);
    host.appendChild(bar);
  }

  // ---- wiring ----

  function commitFolder(input) {
    var v = input.value.trim();
    if (v && last && v !== (last.game.folder || '') && v !== lastFolderSent) {
      lastFolderSent = v;
      send('setFolder', v);
    }
  }

  function wireFolder(input, pick) {
    input.addEventListener('keydown', function (e) {
      if (e.key === 'Enter') { e.preventDefault(); commitFolder(input); }
    });
    input.addEventListener('blur', function () { commitFolder(input); });
    pick.addEventListener('click', function () { send('pickFolder'); });
  }

  function wire() {
    wireFolder($('setup-folder'), $('setup-pick'));
    wireFolder($('set-folder'), $('set-pick'));

    var navs = document.querySelectorAll('.navbtn');
    for (var i = 0; i < navs.length; i++) {
      navs[i].addEventListener('click', function (e) { send('showPage', e.currentTarget.getAttribute('data-page')); });
    }
    $('install').addEventListener('click', function () { send('installAddon'); });
    $('open-log').addEventListener('click', function () { send('openLog'); });

    $('cap-choice').addEventListener('click', function (e) {
      var v = e.target.getAttribute && e.target.getAttribute('data-value');
      if (v) { send('setCapture', v); }
    });
    $('appearance-choice').addEventListener('click', function (e) {
      var v = e.target.getAttribute && e.target.getAttribute('data-value');
      if (v) { send('setAppearance', v); }
    });
    $('set-music').addEventListener('change', function (e) { send('setMusicApp', e.target.value); });
    $('set-autostart').addEventListener('change', function (e) { send('setAutostart', e.target.checked); });
    $('set-autoupdate').addEventListener('change', function (e) { send('setAutoUpdate', e.target.checked); });
    $('set-lyrics').addEventListener('change', function (e) { send('setOnlineLyrics', e.target.checked); });
    $('set-spotify').addEventListener('change', function (e) { send('setSpicetify', e.target.checked); });
    $('set-direct').addEventListener('change', function (e) {
      var d = (last && last.direct) || { state: 'off' };
      if (e.target.checked) {
        if (d.state === 'off') { directAsk = 'on'; } else { directAsk = ''; }
      } else if (d.state === 'connected' || d.state === 'starting') {
        directAsk = 'off';
      } else {
        directAsk = '';
        if (d.state !== 'off') { send('setSpotifyDirect', { on: false, confirm: true }); }
      }
      if (last) { renderDirect(last); }
      if (directAsk) { $('direct-yes').focus(); }
    });
    $('direct-yes').addEventListener('click', function () {
      var ask = directAsk;
      if (ask === 'on') { send('setSpotifyDirect', true); }
      if (ask === 'off') { send('setSpotifyDirect', { on: false, confirm: true }); }
    });
    $('direct-no').addEventListener('click', function () {
      directAsk = '';
      if (last) { renderDirect(last); }
      $('set-direct').focus();
    });
    $('direct-reopen').addEventListener('click', function () { send('directReopen'); });
    $('set-direct-auto').addEventListener('change', function (e) { send('setSpotifyDirectAutoReopen', e.target.checked); });
    $('spot-install').addEventListener('click', function () {
      if ($('spot-install').getAttribute('data-job') === 'register') { cliJob('cliRegister'); } else { send('installExtension'); }
    });
    $('spot-remove').addEventListener('click', function () { send('removeExtension'); });
    $('spot-forget').addEventListener('click', function () { send('forgetExtension'); });

    $('upd-go').addEventListener('click', function () {
      var s = last;
      if (s && s.update.needsConfirm) { send('confirmUpdate'); }
      else if (s && s.update.state === 'failed' && !s.update.version) { send('checkUpdate'); }
      else { send('startUpdate'); }
    });
    $('upd-check').addEventListener('click', function () { send('checkUpdate'); });
    $('upd-later').addEventListener('click', function () { send('dismissToast'); send('showPage', 'settings'); });
    $('upd-release').addEventListener('click', function () {
      if (last && last.update.pageUrl) { send('openExternal', last.update.pageUrl); }
    });

    wireTools();
    wireWalk();
    $('open-notices').addEventListener('click', function () { notices = true; if (last) { render(last); } $('close-notices').focus(); });
    $('close-notices').addEventListener('click', closeNotices);
    document.addEventListener('keydown', function (e) { if (e.key === 'Escape' && notices) { closeNotices(); } });

    window.matchMedia('(prefers-color-scheme: light)').addEventListener('change', function () { if (last) { applyTheme(last); reportTheme(last); } });
  }

  function closeNotices() {
    notices = false;
    if (last) { render(last); }
    $('open-notices').focus();
  }

  // ---- start ----

  var timer = 0;
  function poll() {
    // A request that never came back must not stop the polling for good.
    var now = Date.now();
    for (var id in pending) {
      if (Object.prototype.hasOwnProperty.call(pending, id) && now - pending[id].t > 10000) {
        if (pending[id].a === 'setFolder') { lastFolderSent = ''; }
        delete pending[id]; pendingCount--;
      }
    }
    if (pendingCount === 0) { send('snapshot'); }
  }
  function startPolling() { if (!timer && bridge) { timer = setInterval(poll, 1000); } }
  function stopPolling() { if (timer) { clearInterval(timer); timer = 0; } }

  function start() {
    wire();
    if (!bridge) {
      fixtureState = fixture(fixtureName);
      render(fixtureState);
      if (params.get('walk')) { openWalk(); walk.step = Math.max(1, Math.min(4, Number(params.get('walk')) || 1)); if (walk.step === 4) { beginSignIn(); } render(last); syncCid(); }
      return;
    }
    bridge.addEventListener('message', onMessage);
    send('ready');
    document.addEventListener('visibilitychange', function () {
      if (document.visibilityState === 'visible') { poll(); startPolling(); } else { stopPolling(); }
    });
    if (document.visibilityState === 'visible') { startPolling(); }
  }

  start();
}());
