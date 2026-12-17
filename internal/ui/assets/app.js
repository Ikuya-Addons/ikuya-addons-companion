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

  // One row of the snapshot's parts, as the app sends it.
  function pv(id, over) {
    var v = { id: id, installed: true, version: '', latest: '', status: 'unknown', action: '', disabled: '', canRemove: false, removeDisabled: '',
      autoUpdate: false, job: '', done: 0, total: 0, note: '' };
    for (var k in over) { v[k] = over[k]; }
    return v;
  }

  function baseSnapshot() {
    return {
      version: '0.1.0', page: 'settings', setupDone: true,
      headline: 'Hole - Welcome To Rainbow', sub: 'Linked. Playing', flowing: true,
      game: { folder: 'C:\\Program Files (x86)\\World of Warcraft', found: true, error: '' },
      addon: { state: 'ok', version: '0.1.0', hint: '' },
      linked: true, linkHint: '',
      spotify: { mode: 'native', enabled: false, state: 'off', code: '', mismatch: '', port: 0, installed: false, current: false, found: true,
        commands: ['spicetify config extensions wowify.js', 'spicetify apply'],
        removeCommands: ['spicetify config extensions wowify.js-', 'spicetify apply'],
        cli: { state: 'installed', version: '2.46.7', latest: '2.46.7', external: false, step: '', error: '', lines: [],
          canRemoveFolders: true, marketplace: false, registered: true } },
      spotifyMark: false,
      settings: { musicApp: 'spotify', autostart: true, onlineLyrics: false, keepPictures: true, appearance: 'night', capture: 'screen',
        notifications: true, spicetifyAutoUpdate: false },
      notice: '',
      parts: {
        companion: pv('companion', { version: '0.1.0' }),
        addon: pv('addon', { version: '0.1.0' }),
        full: pv('full', { installed: false, version: '', status: 'missing', action: 'install' })
      },
      update: { state: 'idle', version: '', notes: '', done: 0, total: 0, error: '', pageUrl: '', needsConfirm: false, confirmFor: '', confirmText: '', restartNote: '', allParts: [] },
      direct: { state: 'off', error: '', autoReopen: true, armed: false },
      account: { state: 'off', name: '', error: '', signInNote: '', clientId: '', follow: 'pc',
        redirectUri: 'http://127.0.0.1:47620/callback' },
      toast: null
    };
  }
  var notes = 'Addon version: 0.2.0\n\n## Addon\n\n- Up next shows an added song within about a second: Spotify reports its queue right after a song is added.\n- The full player has a side panel for the playing song, the queue and the lyrics.\n- Outlines stay sharp at every player size.\n- New files need a game restart, not `/reload`.\n\n## Companion\n\n- Finds the game on more installs.\n- The Updates page sets the changelog as headings and bullets.';
  var fakeId = '0123456789abcdef0123456789abcdef'; // a made-up value for the fixtures
  var releaseUrl = 'https://github.com/example/wowify/releases/tag/v0.2.0';

  // The three modes, each as the snapshot shows it on the Spotify tab.
  function nativeMode(s, directState) {
    s.page = 'spotify'; s.spotify.mode = 'native';
    s.direct.state = directState || 'off'; s.direct.armed = s.direct.state !== 'off';
  }
  function spicetifyMode(s, state) {
    s.page = 'spotify'; s.spotify.mode = 'spicetify'; s.spotify.enabled = true;
    s.spotify.state = state || 'waiting'; s.spotify.port = 47611; s.spotify.installed = true; s.spotify.current = true;
  }
  function accountMode(s) { s.page = 'spotify'; s.spotify.mode = 'account'; }

  // The page the Updates fixtures open on: a known release and its notes.
  function releaseOut(s, state) {
    s.page = 'updates';
    s.update.state = state || 'available'; s.update.version = '0.2.0'; s.update.notes = notes; s.update.pageUrl = releaseUrl;
  }
  // The reason the app gives for the Full Player's greyed button while the WoWify addon is behind.
  var wowifyFirst = 'Update the WoWify addon first';
  // The reason every other button gets while one job runs.
  var anotherRuns = 'Another update is running';
  // What the app says about the companion restarting, and the question before an update that closes something.
  var restartLater = 'The companion restarts when it is updated.';
  var restartNow = 'The companion restarts when this is done.';
  var askLinked = 'The game is linked. Updating the companion restarts it, so the player shows "not connected" for a few seconds.';
  var spotifyCloses = 'Spotify will close.';
  // Set by the fixture whose question also names Spotify.
  var fixtureSpotifyCloses = false;
  var askLinkedAllOnly = 'The game is linked. Updating all restarts the companion, so the player shows "not connected" for a few seconds.';
  var askLinkedAll = 'The game is linked. Updating all restarts the companion, so the player shows "not connected" for a few seconds. Afterwards the Updates page says whether to type /reload or restart the game.';
  // All three parts have a newer release.
  function behind(s) {
    releaseOut(s); s.update.allParts = ['addon', 'full', 'companion'];
    s.parts.companion = pv('companion', { version: '0.1.0', latest: '0.2.0', status: 'available', action: 'update', autoUpdate: true });
    s.parts.addon = pv('addon', { version: '0.1.0', latest: '0.2.0', status: 'available', action: 'update' });
    s.parts.full = pv('full', { version: '0.1.0', latest: '0.2.0', status: 'available', action: 'update', canRemove: true, autoUpdate: true, disabled: wowifyFirst });
    s.addon.state = 'older';
  }

  function fixture(name) {
    var s = baseSnapshot();
    fixtureSpotifyCloses = false;
    switch (name) {
      case 'cli-none':
      case 'mode-spicetify-none':
        spicetifyMode(s, 'notFound'); s.spotify.found = false; s.spotify.installed = false; s.spotify.current = false; s.spotify.port = 0;
        s.spotify.cli.state = 'notInstalled'; s.spotify.cli.version = ''; s.spotify.cli.latest = ''; s.spotify.cli.registered = false;
        break;
      case 'cli-working': spicetifyMode(s); s.spotify.cli.state = 'working'; s.spotify.cli.step = 'Installing Spicetify: setting up'; break;
      case 'cli-failed': spicetifyMode(s); s.spotify.cli.state = 'failed'; s.spotify.cli.error = 'Spicetify could not be applied to Spotify.';
        s.spotify.cli.lines = ['error  Spotify version 1.2.99 is not supported by this Spicetify', 'warning  backup is out of date', 'Run "spicetify restore backup apply" to continue.'];
        break;
      case 'cli-update': spicetifyMode(s); s.spotify.cli.state = 'updateAvailable'; s.spotify.cli.version = '2.46.1'; s.spotifyMark = true; break;
      case 'cli-unregistered': spicetifyMode(s, 'notInstalled'); s.spotify.installed = false; s.spotify.current = false; s.spotify.cli.registered = false; break;
      case 'cli-needsapply': spicetifyMode(s); s.spotify.cli.state = 'needsApply'; s.spotifyMark = true; break;
      case 'cli-installed': spicetifyMode(s); break;
      case 'cli-nospotify':
        spicetifyMode(s, 'notFound'); s.spotify.found = false; s.spotify.installed = false; s.spotify.current = false; s.spotify.port = 0;
        s.spotify.cli.state = 'noSpotify'; s.spotify.cli.version = ''; s.spotify.cli.latest = '';
        break;
      case 'cli-external': spicetifyMode(s); s.spotify.cli.state = 'updateAvailable'; s.spotify.cli.version = '2.46.1'; s.spotify.cli.external = true;
        s.spotify.cli.canRemoveFolders = false; break;
      case 'mode-native-new':
      case 'direct-off': nativeMode(s); break;
      case 'mode-native-ask': nativeMode(s, 'connected'); break; // the question is opened once the page is drawn
      case 'direct-starting': nativeMode(s, 'starting'); break;
      case 'direct-signin': nativeMode(s, 'starting'); s.direct.error = 'Sign in to Spotify to finish connecting.'; break;
      case 'direct-connected': nativeMode(s, 'connected'); break;
      case 'direct-reopen': nativeMode(s, 'needsReopen'); s.sub = 'Linked. Using the Windows media session'; break;
      case 'direct-failed': nativeMode(s, 'failed'); s.direct.error = 'Spotify did not answer. Try again.'; break;
      case 'direct-unsupported': nativeMode(s, 'unsupported');
        s.direct.error = 'This is the Microsoft Store version of Spotify. Install Spotify from spotify.com to use this.'; break;
      case 'linked':
        s.update.state = 'available'; s.update.version = '0.2.0'; s.update.notes = notes; s.update.pageUrl = releaseUrl;
        s.toast = { text: 'Ikuya Addons Companion 0.2.0 is ready to install', action: 'showPage:updates', label: 'See what changed' };
        break;
      case 'update':
        releaseOut(s);
        s.parts.companion = pv('companion', { version: '0.1.0', latest: '0.2.0', status: 'available', action: 'update' });
        break;
      case 'update-ask': // Update was pressed while the game is linked
        releaseOut(s); s.update.needsConfirm = true; s.update.confirmFor = 'companion';
        s.parts.companion = pv('companion', { version: '0.1.0', latest: '0.2.0', status: 'available', action: 'update' });
        break;
      case 'update-ask-all':
        behind(s); s.update.needsConfirm = true; s.update.confirmFor = 'all'; fixtureSpotifyCloses = true;
        break;
      case 'updating':
        releaseOut(s, 'downloading');
        s.update.done = 2097152; s.update.total = 3355443;
        s.parts.companion = pv('companion', { version: '0.1.0', latest: '0.2.0', status: 'available', action: 'update', job: 'downloading', done: 2097152, total: 3355443 });
        break;
      case 'failed':
        releaseOut(s, 'failed');
        s.update.error = 'The download did not finish. Check the connection and try again.';
        s.parts.companion = pv('companion', { version: '0.1.0', latest: '0.2.0', status: 'available', action: 'update', job: 'failed', note: s.update.error });
        break;
      case 'nowrite':
        releaseOut(s, 'notWritable');
        s.parts.companion = pv('companion', { version: '0.1.0', latest: '0.2.0', status: 'available', action: 'update', job: 'notWritable' });
        break;
      case 'parts-all-behind': behind(s); break;
      case 'parts-addon-only':
        releaseOut(s, 'idle');
        s.parts.companion = pv('companion', { version: '0.1.0', latest: '0.1.0', status: 'upToDate', autoUpdate: true });
        s.parts.addon = pv('addon', { version: '0.1.0', latest: '0.2.0', status: 'available', action: 'update' });
        s.parts.full = pv('full', { installed: false, latest: '0.2.0', status: 'missing', action: 'install', disabled: wowifyFirst });
        s.addon.state = 'older';
        break;
      case 'parts-full-install':
        releaseOut(s, 'idle');
        s.parts.companion = pv('companion', { version: '0.1.0', latest: '0.1.0', status: 'upToDate' });
        s.parts.addon = pv('addon', { version: '0.1.0', latest: '0.1.0', status: 'upToDate', autoUpdate: true });
        s.parts.full = pv('full', { installed: false, latest: '0.1.0', status: 'missing', action: 'install' });
        break;
      case 'parts-full-greyed':
        releaseOut(s, 'idle'); s.update.allParts = ['addon', 'full'];
        s.parts.companion = pv('companion', { version: '0.2.0', latest: '0.2.0', status: 'upToDate' });
        s.parts.addon = pv('addon', { version: '0.1.0', latest: '0.2.0', status: 'available', action: 'update' });
        s.parts.full = pv('full', { version: '0.1.0', latest: '0.2.0', status: 'available', action: 'update', canRemove: true, disabled: wowifyFirst });
        s.addon.state = 'older';
        break;
      case 'parts-full-greyed-newer':
        releaseOut(s, 'idle');
        s.parts.companion = pv('companion', { version: '0.2.0', latest: '0.2.0', status: 'upToDate' });
        s.parts.addon = pv('addon', { version: '0.3.0', latest: '0.2.0', status: 'upToDate' });
        s.parts.full = pv('full', { version: '0.1.0', latest: '0.2.0', status: 'available', action: 'update', canRemove: true,
          disabled: 'The WoWify addon is newer than this release' });
        s.addon = { state: 'newer', version: '0.3.0', hint: '' };
        break;
      case 'parts-working-addon':
        behind(s);
        s.parts.addon.job = 'downloading'; s.parts.addon.done = 1258291; s.parts.addon.total = 3355443;
        s.parts.full.disabled = '';
        break;
      case 'parts-failed':
        behind(s);
        s.parts.addon.job = 'failed'; s.parts.addon.note = 'The download did not finish. Check the connection and try again.';
        s.parts.full.disabled = '';
        break;
      case 'parts-dev':
        releaseOut(s, 'idle');
        s.parts.companion = pv('companion', { version: '0.2.0', latest: '0.2.0', status: 'upToDate' });
        s.parts.addon = pv('addon', { version: '', latest: '0.2.0', status: 'dev', note: 'Development install. Ikuya Addons Companion will not change it' });
        s.parts.full = pv('full', { version: '', latest: '0.2.0', status: 'dev', note: 'Development install. Ikuya Addons Companion will not change the Full Player' });
        s.addon.state = 'dev';
        break;
      case 'parts-no-game':
        releaseOut(s, 'idle');
        s.game = { folder: '', found: false, error: '' };
        s.parts.companion = pv('companion', { version: '0.1.0', latest: '0.2.0', status: 'available', action: 'update' });
        s.parts.addon = pv('addon', { installed: false, latest: '0.2.0', status: 'unavailable', note: 'Choose the game folder first' });
        s.parts.full = pv('full', { installed: false, latest: '0.2.0', status: 'unavailable', note: 'Choose the game folder first' });
        s.addon = { state: 'missing', version: '', hint: '' };
        break;
      case 'parts-no-release':
        s.page = 'updates'; s.update.state = 'failed'; s.update.error = 'Ikuya Addons Companion could not reach GitHub. Check the connection and try again.';
        s.parts.companion = pv('companion', { version: '0.1.0', job: 'failed', note: s.update.error });
        s.parts.addon = pv('addon', { version: '0.1.0' });
        s.parts.full = pv('full', { installed: false, status: 'missing', action: 'install' });
        break;
      case 'notice-older':
        releaseOut(s, 'idle');
        s.notice = 'The WoWify addon is older than this companion. Some things may not work until it is updated.';
        s.parts.companion = pv('companion', { version: '0.1.0', latest: '0.1.0', status: 'upToDate' });
        s.parts.addon = pv('addon', { version: '0.1.0', latest: '0.2.0', status: 'available', action: 'update' });
        s.parts.full = pv('full', { installed: false, latest: '0.2.0', status: 'missing', action: 'install', disabled: wowifyFirst });
        s.addon.state = 'older';
        break;
      case 'notice-newer':
        releaseOut(s, 'available');
        s.notice = 'The WoWify addon is newer than this companion. Update the companion.';
        s.parts.companion = pv('companion', { version: '0.1.0', latest: '0.2.0', status: 'available', action: 'update' });
        s.parts.addon = pv('addon', { version: '0.3.0', latest: '0.1.0', status: 'upToDate' });
        s.addon = { state: 'newer', version: '0.3.0', hint: '' };
        break;
      case 'setup-self':
        s.page = 'setup'; s.setupDone = false; s.linked = false; s.flowing = false;
        s.headline = 'Set up WoWify'; s.sub = 'Three steps. The last one happens by itself when the game is open.';
        s.addon = { state: 'missing', version: '', hint: '' };
        s.parts.addon = pv('addon', { installed: false, status: 'missing', action: 'install' });
        break;
      // In these, Spicetify cannot be run by the companion (cli state empty), so the extension's own buttons show.
      case 'spotify-pairing':
        spicetifyMode(s, 'pairing'); s.spotify.code = 'K7QX2M';
        break;
      case 'spotify-notinstalled':
        spicetifyMode(s, 'notInstalled'); s.spotify.installed = false; s.spotify.current = false; s.spotify.cli.state = '';
        break;
      case 'spotify-outdated':
        spicetifyMode(s, 'waiting'); s.spotify.current = false; s.spotify.cli.state = '';
        break;
      case 'spotify-connected':
        spicetifyMode(s, 'connected');
        break;
      case 'spotify-notfound':
        spicetifyMode(s, 'notFound'); s.spotify.found = false; s.spotify.installed = false; s.spotify.current = false; s.spotify.port = 0; s.spotify.cli.state = '';
        break;
      case 'spotify-busy':
        spicetifyMode(s, 'portsBusy'); s.spotify.port = 0;
        break;
      case 'spotify-mismatch':
        spicetifyMode(s, 'mismatch'); s.spotify.mismatch = 'extension';
        break;
      case 'mode-account-new': accountMode(s); break;
      case 'account-connected':
      case 'account-yielding':
        accountMode(s); s.account.state = 'connected'; s.account.name = 'Ada'; s.account.clientId = fakeId;
        break;
      case 'account-signin':
        accountMode(s); s.account.state = 'signIn'; s.account.name = 'Ada'; s.account.clientId = fakeId;
        s.account.signInNote = 'Spotify asks you to sign in again every six months.';
        break;
      case 'account-premium':
        accountMode(s); s.account.state = 'premium'; s.account.name = 'Ada'; s.account.clientId = fakeId; s.account.error = 'This needs Spotify Premium.';
        break;
      case 'account-failed':
        accountMode(s); s.account.state = 'failed'; s.account.clientId = fakeId;
        s.account.error = 'Spotify did not accept the Client ID or the Redirect URI. Check both against your app on Spotify.';
        break;
      case 'account-saved':
        accountMode(s); s.account.clientId = fakeId;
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
  var modeAsk = '';         // the mode being asked about ("Spotify will restart."), while that question is open
  var modePending = '';     // the mode a switch was sent for, until the host answers

  function send(action, arg) {
    if (!bridge) { fixtureAction(action, arg); return; }
    var id = nextId++;
    pending[id] = { t: Date.now(), a: action };
    pendingCount++;
    var req = { id: id, action: action };
    if (arg !== undefined) { req.arg = arg; }
    bridge.postMessage(JSON.stringify(req));
  }

  // What the app works out and the real snapshot carries, for a fixture that changes as it is clicked: the
  // reason every button waits while another job runs, the restart line, and the whole question.
  function fixtureDerive(s) {
    var ids = ['companion', 'addon', 'full'], i, j, v, other;
    for (i = 0; i < ids.length; i++) {
      other = false;
      for (j = 0; j < ids.length; j++) { if (j !== i && isRunning(s.parts[ids[j]])) { other = true; } }
      v = s.parts[ids[i]];
      if (other && v.action) {
        if (v.disabled !== anotherRuns) { v.was = v.disabled; v.disabled = anotherRuns; }
      } else if (v.disabled === anotherRuns) {
        v.disabled = v.was || '';
      }
    }
    var anyRunning = false;
    for (i = 0; i < ids.length; i++) { if (isRunning(s.parts[ids[i]])) { anyRunning = true; } }
    s.parts.full.removeDisabled = s.parts.full.canRemove && anyRunning ? anotherRuns : '';
    var u = s.update, c = s.parts.companion;
    u.restartNote = isRunning(c) ? restartNow : (c.action === 'update' ? restartLater : '');
    u.confirmText = '';
    if (u.needsConfirm) {
      var asked = [];
      var addonInRun = u.allParts.indexOf('addon') >= 0 || u.allParts.indexOf('full') >= 0;
      if (s.linked || !fixtureSpotifyCloses) {
        asked.push(u.confirmFor === 'all' ? (addonInRun ? askLinkedAll : askLinkedAllOnly) : askLinked);
      }
      if (fixtureSpotifyCloses) { asked.push(spotifyCloses); }
      asked.push('Update anyway?');
      u.confirmText = asked.join(' ');
    }
  }
  function renderFixture(s) { fixtureDerive(s); render(s); }

  // A part's job the way the real app plays it: the row is downloading at once, then it settles.
  function fixtureJob(s, id) {
    var v = s.parts[id];
    if (!v || !v.action) { return; }
    v.job = 'downloading'; v.done = 524288; v.total = 3355443; v.note = '';
    var settle = function () {
      v.job = ''; v.done = 0; v.total = 0; v.installed = true; v.version = v.latest || v.version;
      v.status = 'upToDate'; v.action = ''; v.disabled = '';
      v.note = id === 'companion' ? '' : 'Type /reload in game';
      if (id === 'full') { v.canRemove = true; }
      if (id === 'addon') { s.addon = { state: 'ok', version: v.version, hint: '' }; s.parts.full.disabled = ''; }
      s.update.allParts = [];
      if (s.update.state === 'available') { s.update.state = 'idle'; }
      s.notice = '';
      renderFixture(s);
    };
    setTimeout(function () { v.job = 'installing'; renderFixture(s); }, 1000);
    setTimeout(settle, 1800);
  }
  function fixtureAll(s) {
    var order = s.update.allParts.slice();
    var next = function () {
      var id = order.shift();
      if (!id) { return; }
      s.parts[id].disabled = '';
      fixtureJob(s, id);
      setTimeout(next, 2000);
    };
    next();
  }

  function fixtureAction(action, arg) {
    var s = fixtureState;
    if (action === 'showPage' && typeof arg === 'string') { s.page = arg; }
    if (action === 'dismissToast') { s.toast = null; }
    if (action === 'setAppearance' && typeof arg === 'string') { s.settings.appearance = arg; }
    if (action === 'setMusicApp') { s.settings.musicApp = arg; }
    if (action === 'setCapture') { s.settings.capture = arg; }
    if (action === 'setAutostart') { s.settings.autostart = !!arg; }
    if (action === 'setPartAutoUpdate' && arg && s.parts[arg.part]) { s.parts[arg.part].autoUpdate = !!arg.on; }
    if (action === 'updatePart' || action === 'installAddon') { fixtureJob(s, action === 'installAddon' ? 'addon' : arg); }
    if (action === 'updateAll') { fixtureAll(s); }
    if (action === 'removeFullPlayer') {
      var f = s.parts.full;
      f.installed = false; f.version = ''; f.status = 'missing'; f.action = 'install'; f.canRemove = false; f.note = 'Type /reload in game';
      s.update.allParts = [];
    }
    if (action === 'confirmUpdate') { s.update.needsConfirm = false; s.update.confirmFor = ''; fixtureAll(s); }
    if (action === 'installAddonMyself') { s.setupDone = true; s.page = 'settings'; }
    if (action === 'setOnlineLyrics') { s.settings.onlineLyrics = !!arg; }
    if (action === 'setKeepPictures') { s.settings.keepPictures = !!arg; }
    if (action === 'setNotifications') { s.settings.notifications = !!arg; }
    if (action === 'setSpicetifyAutoUpdate') { s.settings.spicetifyAutoUpdate = !!arg; }
    if (action === 'setSpotifyMode') { fixtureMode(s, arg || {}); }
    fixtureCLI(s, action, arg);
    fixtureSpotify(s.spotify, action, arg);
    fixtureDirect(s.direct, action, arg);
    fixtureAccount(s.account, action, arg);
    renderFixture(s);
  }

  // The Go side's setSpotifyMode, including the two refusals, so the question can be tried in a browser.
  function fixtureMode(s, arg) {
    var sp = s.spotify, d = s.direct, to = arg.mode, from = sp.mode;
    var refusal = '';
    if (to !== 'native' && to !== 'spicetify' && to !== 'account') { refusal = 'unknown Spotify mode'; }
    else if (to === from) { return; }
    else if (sp.cli.state === 'working') { refusal = 'Spicetify is busy.'; }
    else if (((from === 'native' && (d.state === 'starting' || d.state === 'connected')) || (to === 'native' && d.armed)) && !arg.confirm) {
      refusal = 'Spotify will restart.';
    }
    if (refusal) { localToast = refusal; armToastTimer(); modeReply(false, refusal); return; }
    sp.mode = to;
    sp.enabled = to === 'spicetify';
    sp.state = to === 'spicetify' ? (sp.installed ? 'pairing' : 'notInstalled') : 'off';
    sp.code = sp.state === 'pairing' ? 'K7QX2M' : '';
    d.state = to === 'native' && d.armed ? 'connected' : 'off';
    s.spotifyMark = false;
    localToast = null;
    modeReply(true);
  }

  // Just enough of the Go side's behaviour to click through the Spicetify panel; every job ends at once.
  function fixtureCLI(s, action, arg) {
    var c = s.spotify.cli;
    if (action === 'cliInstall') { c.state = 'installed'; c.version = '2.46.7'; c.latest = '2.46.7'; c.canRemoveFolders = true; c.marketplace = !!(arg && arg.marketplace); }
    if (action === 'cliUpdate') { c.state = 'installed'; c.version = c.latest; }
    if (action === 'cliApply' || action === 'cliRetry') { c.state = 'installed'; c.error = ''; c.lines = []; }
    if (action === 'cliMarketplace') { c.marketplace = true; }
    if (action === 'cliRegister') { c.registered = true; }
    if (action === 'cliUnregister') { c.registered = false; s.spotify.installed = false; s.spotify.current = false; }
    if (action === 'cliRemove') { c.state = 'notInstalled'; c.version = ''; c.marketplace = false; c.external = false; c.lines = c.canRemoveFolders ? [] : ['Left in place: C:\\Users\\player\\AppData\\Local\\spicetify', 'Spicetify itself was installed another way. Remove it with the tool you installed it with.']; }
    if (action.indexOf('cli') === 0) { s.spotifyMark = c.state === 'needsApply' || (c.state === 'updateAvailable' && !s.settings.spicetifyAutoUpdate && !c.external); }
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
    if (action === 'setSpotifyDirect') {
      var on = arg === true;
      d.state = on ? 'connected' : 'off'; d.armed = on; d.error = '';
    }
    if (action === 'directReopen') { d.state = 'connected'; d.error = ''; }
    if (action === 'setSpotifyDirectAutoReopen') { d.autoReopen = !!arg; }
  }

  // Just enough of the Go side's behaviour to click through the Spicetify extension's own buttons.
  function fixtureSpotify(sp, action, arg) {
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
      if (req.a === 'setSpotifyMode') { modeReply(m.ok, m.error); }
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
    swapText($('headline'), s.headline || 'Ikuya Addons Companion');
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
    show($('upd-mark'), s.update.state === 'available' || !!s.notice);
    show($('spotify-mark'), !!s.spotifyMark);

    var sections = document.querySelectorAll('.sect[data-page]');
    for (var j = 0; j < sections.length; j++) {
      show(sections[j], !notices && sections[j].getAttribute('data-page') === page);
    }
    show($('p-notices'), notices);
    show($('nav'), !!s.setupDone && !notices);

    var view = notices ? 'notices' : page;
    if (view !== lastView) {
      if (ready) {
        var shown = notices ? $('p-notices') : document.querySelector('.sect[data-page="' + page + '"]');
        if (shown) { replay(shown, 'enter'); }
      }
      lastView = view;
    }
    placeNavBar();

    var mode = modeOf(s);
    if (page !== 'spotify' || mode !== 'spicetify') { cliAsk = ''; }
    if (page !== 'spotify') { modeAsk = ''; }
    syncWalk(s, mode);
    renderSetup(s);
    renderSettings(s);
    renderMode(s);
    renderDirect(s);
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
    var done2 = done1 && (addonState === 'ok' || addonState === 'dev' || addonState === 'newer' || addonState === 'unknown' ||
      (!!s.setupDone && addonState !== 'missing'));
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
      if (addonState === 'missing') { note2 = 'It is not in this folder yet.'; }
      else if (s.addon.version) { note2 = 'Installed, version ' + s.addon.version + '.'; }
      else { note2 = 'Installed.'; }
    }
    setText($('st2-note'), note2);

    var note3 = s.linkHint;
    if (!note3) { note3 = done3 ? 'Linked.' : 'Open the game and log in. If it is already open, type /reload.'; }
    setText($('st3-note'), note3);

    show($('st2-self'), addonState === 'missing');
    var btn = $('install');
    var self = $('setup-self');
    show(btn.parentNode, addonState !== 'ok' && addonState !== 'dev');
    // The button is the addon row's own action: with none, a click would only be refused.
    // Until the folder is chosen it shows greyed, so the page does not shift when it is.
    show(btn, !!s.parts.addon.action || !done1);
    show(self, !s.setupDone);
    btn.disabled = !done1 || !!s.parts.addon.disabled;
    self.disabled = !done1;

    markChoice($('cap-choice'), s.settings.capture);
  }

  function renderSettings(s) {
    setFolderValue($('set-folder'), s.game.folder || '');
    setText($('set-folder-note'), s.game.error || '');
    var music = $('set-music');
    if (document.activeElement !== music && music.value !== s.settings.musicApp) { music.value = s.settings.musicApp; }
    $('set-autostart').checked = !!s.settings.autostart;
    $('set-lyrics').checked = !!s.settings.onlineLyrics;
    $('set-pictures').checked = s.settings.keepPictures !== false;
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
  var directAsk = false;    // the page is asking "Spotify will close." before disconnecting

  function renderDirect(s) {
    var d = s.direct || { state: 'off', error: '', autoReopen: true, armed: false };
    var on = d.state !== 'off';
    // The question no longer applies once the connection is gone.
    if (!on) { directAsk = false; }
    show($('direct-connect-body'), !on);
    show($('direct-body'), on);
    show($('direct-ask'), directAsk);

    var line = '';
    if (on && !directAsk) {
      // The companion's own sentence wins where it has one: why it failed, or
      // what it is waiting for while Spotify starts.
      var own = d.state === 'failed' || d.state === 'unsupported' || d.state === 'starting';
      line = own && d.error ? d.error : (directLines[d.state] || '');
    }
    setText($('direct-line'), line);
    // Something the player has to act on reads as that, not as a status.
    var stuck = d.state === 'failed' || d.state === 'unsupported';
    $('direct-line').classList.toggle('strong', stuck);
    var act = $('direct-reopen');
    show(act, !directAsk && (d.state === 'needsReopen' || stuck));
    setText(act, stuck ? 'Try again' : 'Reopen Spotify');
    show($('direct-off'), !directAsk);
    show($('direct-auto-set'), on && d.state !== 'unsupported');
    $('set-direct-auto').checked = !!d.autoReopen;
  }

  // ---- the mode: one dropdown, one panel ----

  var modeLines = {
    native: "The best experience: every feature, including Spotify's own lyrics and queue editing, and the fastest controls. Nothing to install and no sign-in.",
    spicetify: "Every feature too, for people who already use Spicetify. Spicetify modifies the Spotify app, which Spotify's terms do not allow.",
    account: 'For Spotify Premium. Leaves the Spotify app alone, with fewer features: no queue editing, and lyrics only when online lyrics are turned on. About five minutes to set up.'
  };
  var MSG_RESTART = 'Spotify will restart.';
  var modeFocusAsk = false;    // the question was reopened by a refusal and takes the focus
  var modeSelectDirty = false; // the select has to be put back to what the snapshot says

  function modeOf(s) {
    var m = s && s.spotify && s.spotify.mode;
    return m === 'spicetify' || m === 'account' ? m : 'native';
  }

  // Whether a switch to `to` restarts Spotify, which is asked about first.
  function modeNeedsAsk(s, to) {
    var d = s.direct || {};
    var from = modeOf(s);
    return (from === 'native' && (d.state === 'starting' || d.state === 'connected')) || (to === 'native' && !!d.armed);
  }

  // The host has answered a switch. Whatever it said, the select goes back to the snapshot.
  // When the host refused for want of the question (the page decided from an older snapshot),
  // the question opens for the same target instead of showing the sentence as an error.
  function modeReply(ok, error) {
    var target = modePending;
    modePending = '';
    modeAsk = '';
    if (!ok && target && error === MSG_RESTART) {
      modeAsk = target;
      modeFocusAsk = true;
      localToast = null;
      armToastTimer();
    }
    modeSelectDirty = true;
  }

  function renderMode(s) {
    var mode = modeOf(s);
    if (modeAsk === mode) { modeAsk = ''; }
    var shown = modeAsk || modePending || mode;
    var sel = $('spot-mode');
    if (modeSelectDirty || document.activeElement !== sel) { if (sel.value !== shown) { sel.value = shown; } }
    sel.disabled = !!modePending || cliOf(s).state === 'working';
    if (modeSelectDirty) {
      modeSelectDirty = false;
      // A disabled select lost the focus it had; it gets it back once it can.
      if (!sel.disabled && document.activeElement === document.body && !$('p-spotify').hidden) { sel.focus(); }
    }
    setText($('spot-mode-line'), modeLines[shown]);
    show($('mode-ask'), !!modeAsk);
    if (modeAsk && modeFocusAsk) { modeFocusAsk = false; $('mode-ask-lead').focus(); }
    ['native', 'spicetify', 'account'].forEach(function (m) { show($('mode-' + m), mode === m); });
  }

  function sendMode(to, confirm) {
    modeAsk = '';
    modePending = to;
    send('setSpotifyMode', { mode: to, confirm: !!confirm });
    if (last) { renderMode(last); }
    $('spot-mode').focus();
  }

  function closeModeAsk() {
    modeAsk = '';
    $('spot-mode').value = modeOf(last);
    if (last) { renderMode(last); }
    $('spot-mode').focus();
  }

  function renderSpotify(s) {
    var sp = s.spotify;
    var state = sp.state;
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
    // The companion adds the extension itself wherever it can run Spicetify; the
    // extension's own buttons and the commands are for a build that cannot.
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

    var canInstall = !canRun && sp.found && (state === 'notInstalled' || outdated);
    var btn = $('spot-install');
    show(btn, canInstall);
    setText(btn, sp.installed ? 'Update' : 'Install extension');
    show($('spot-remove'), !canRun && !!sp.installed);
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

  // ---- the Spicetify panel ----

  var cliAsk = '';          // 'install' or 'remove' while the page is asking first

  function cliPresent(st) { return st === 'installed' || st === 'updateAvailable' || st === 'needsApply'; }

  function cliOf(s) {
    var c = s.spotify && s.spotify.cli;
    return c || { state: '', version: '', latest: '', external: false, step: '', error: '', lines: [], canRemoveFolders: false, keepsUserData: false, marketplace: false, registered: false };
  }

  function renderTools(s) {
    $('set-cli-auto').checked = !!s.settings.spicetifyAutoUpdate;
    var c = cliOf(s);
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
    // The extension can be taken out on its own while there is something of it to take out.
    var unregOffered = present && (c.registered !== false || !!(s.spotify && s.spotify.installed));
    show($('cli-restarts'), !cliAsk && (act === 'apply' || act === 'update' || act === 'register' || marketOffered || unregOffered));
    show($('cli-unregister'), unregOffered);
    show($('cli-remove'), present);
    show($('cli-acts'), !cliAsk);
    // One click, one job: nothing more is sent until the next state arrives.
    ['cli-primary', 'cli-marketplace', 'cli-unregister', 'cli-remove', 'cli-install-yes', 'cli-remove-yes'].forEach(function (id) {
      $(id).disabled = cliSent;
    });
  }

  function renderRemoveTerms(c) {
    var items = ['Spotify is put back to how it was.', 'Spotify restarts.'];
    if (c.canRemoveFolders && c.keepsUserData) {
      items.push("Spicetify's own folder is deleted.");
      items.push('The folder with your themes and extensions stays; the WoWify extension is removed from it.');
    } else if (c.canRemoveFolders) {
      items.push("Spicetify's folders are deleted, and any themes and extensions in them go too.");
    } else {
      items.push('The WoWify extension is removed.');
      items.push("Spicetify's own files stay.");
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
    $('cli-unregister').addEventListener('click', function () { cliJob('cliUnregister'); });
    $('cli-remove').addEventListener('click', function () { openCliAsk('remove'); });
    $('cli-install-yes').addEventListener('click', function () {
      confirmCliAsk('cliInstall', { marketplace: $('cli-mkt-tick').checked });
    });
    $('cli-install-no').addEventListener('click', function () { closeCliAsk('cli-primary'); });
    $('cli-remove-yes').addEventListener('click', function () { confirmCliAsk('cliRemove'); });
    $('cli-remove-no').addEventListener('click', function () { closeCliAsk('cli-remove'); });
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

  // ---- the Spotify Dev App: the connected panel and the walkthrough ----

  var CLIENT_ID = /^[0-9a-f]{32}$/;
  var walkTitles = ['Connect your Spotify account', 'Fill in the form', 'Paste the Client ID', 'Sign in to Spotify'];

  function account(s) { return s.account || { state: 'off', name: '', error: '', signInNote: '', clientId: '', follow: 'pc', redirectUri: '' }; }

  // The account is connected, in the sense that the panel shows its name and a way to disconnect.
  function acctConnected(a) { return a.state === 'connected' || a.state === 'premium'; }

  // The walkthrough is the panel while the account is not connected. It opens on the step
  // that fits what is saved, and never starts a sign-in by itself.
  function syncWalk(s, mode) {
    if (mode !== 'account') { walk = null; return; }
    var a = account(s);
    // A signed-in account without Premium ends the walk-through: nothing may offer another sign-in.
    if (a.state === 'premium') { walk = null; return; }
    if (walk) { return; }
    if (acctConnected(a)) { return; }
    var saved = a.clientId || '';
    var step = 1;
    if (saved) { step = a.state === 'off' ? 3 : 4; }
    walk = { step: step, cid: saved, starting: false };
  }

  function renderAccount(s) {
    var a = account(s);
    show($('acct-set'), !walk && acctConnected(a));
    show($('walk'), !!walk);
    setText($('acct-title'), a.name ? 'Connected as ' + a.name : 'Connected');
    setText($('acct-line'), a.state === 'premium' ? (a.error || 'This needs Spotify Premium.') : '');
    markChoice($('acct-follow-choice'), a.follow === 'any' ? 'any' : 'pc');
  }

  function focusTitle() { $('walk-title').focus(); }

  // Done, once the account is connected: the walkthrough gives way to the connected panel.
  function leaveWalk() {
    walk = null;
    render(last);
    if (!$('acct-act').hidden && !$('acct-set').hidden) { $('acct-act').focus(); }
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
    var goLabel = 'Next', goOn = true, altLabel = '', showBack = n > 1;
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
      else if (st !== 'starting') { goLabel = st === 'signIn' ? 'Sign in' : 'Try again'; }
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
        note = 'WoWify follows Spotify on this PC. You can change that on this page.';
        break;
      case 'signIn':
        status = 'Spotify asked you to sign in again';
        note = a.signInNote || '';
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
    if (walk.step > 1) { setStep(walk.step - 1); }
  }

  function wireWalk() {
    $('acct-act').addEventListener('click', function () { send('accountDisconnect'); });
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
  }

  function megabytes(n) { return (n / 1048576).toFixed(1); }

  var partIds = ['companion', 'addon', 'full'];

  function isRunning(v) { return v.job === 'downloading' || v.job === 'installing'; }

  function progressLine(v) {
    if (v.job === 'installing') { return 'Installing'; }
    return v.total > 0 ? 'Downloading, ' + megabytes(v.done) + ' of ' + megabytes(v.total) + ' MB' : 'Downloading';
  }

  // Sentences one after the other; one that already ends in a stop is not given a second.
  function joinSentences(list) {
    var out = '';
    for (var i = 0; i < list.length; i++) {
      if (out) { out += (/[.!?]$/.test(out) ? ' ' : '. '); }
      out += list[i];
    }
    return out;
  }

  // The value a switch was just given stays on screen until a snapshot agrees
  // with it, or two seconds pass, so a snapshot that was already on its way
  // does not flip it back.
  var autoWant = {};
  function switchValue(id, actual) {
    var w = autoWant[id];
    if (w && w.on !== actual && Date.now() - w.at < 2000) { return w.on; }
    delete autoWant[id];
    return actual;
  }

  // One row of the Updates list. The snapshot says what is offered and why a
  // button is greyed; the row only draws it.
  function renderPart(id, v) {
    var ownRunning = isRunning(v);
    var have = v.status === 'dev' ? 'Development copy, left as it is'
      : v.installed ? 'Installed' + (v.version ? ' ' + v.version : '')
      : 'Not installed';
    setText($('part-' + id + '-have'), have);

    var status = '';
    if (ownRunning) { status = progressLine(v); }
    else if (v.status === 'upToDate') { status = 'Up to date'; }
    else if (v.status === 'available' && v.latest) { status = v.latest + ' available'; }
    setText($('part-' + id + '-status'), status);

    var go = $('part-' + id + '-go');
    show(go, !!v.action && !ownRunning);
    setText(go, v.action === 'install' ? 'Install' : 'Update');
    go.disabled = !!v.disabled;
    if (v.disabled) {
      go.title = v.disabled;
      go.setAttribute('aria-describedby', 'part-' + id + '-line');
    } else {
      go.removeAttribute('title');
      go.removeAttribute('aria-describedby');
    }

    $('auto-' + id).checked = switchValue(id, !!v.autoUpdate);

    var lines = [];
    if (!ownRunning) {
      if (v.disabled) { lines.push(v.disabled); }
      if (v.note) { lines.push(v.note); }
    }
    var line = $('part-' + id + '-line');
    setText(line, joinSentences(lines));
    line.classList.toggle('bad', v.job === 'failed');
  }

  function partsOffered(s) {
    for (var i = 0; i < partIds.length; i++) {
      if (s.parts[partIds[i]].action) { return true; }
    }
    return false;
  }

  function renderParts(s) {
    var parts = s.parts;
    var running = false;
    for (var i = 0; i < partIds.length; i++) {
      if (isRunning(parts[partIds[i]])) { running = true; }
    }
    for (var j = 0; j < partIds.length; j++) {
      renderPart(partIds[j], parts[partIds[j]]);
    }
    var rm = $('part-full-remove');
    show(rm, !!parts.full.canRemove && !isRunning(parts.full));
    rm.disabled = !!parts.full.removeDisabled;
    if (parts.full.removeDisabled) { rm.title = parts.full.removeDisabled; } else { rm.removeAttribute('title'); }
    return running;
  }

  function renderUpdates(s) {
    var running = renderParts(s);
    var u = s.update;
    var note = s.notice || '';
    setText($('upd-notice'), note);
    show($('upd-notice'), note !== '');
    var state = u.state;
    var hasVersion = !!u.version;
    setText($('upd-ver'), u.version || s.version || '');

    var lead = '';
    var line = '';
    switch (state) {
      case 'unconfigured': lead = 'Updates are not set up in this build'; break;
      case 'idle': lead = running || partsOffered(s) ? 'You have ' + s.version + '.' : 'You have the latest version'; break;
      case 'checking': lead = 'Checking for updates'; break;
      case 'available':
      case 'downloading':
      case 'installing':
        lead = 'You have ' + s.version + '.';
        line = u.restartNote || '';
        break;
      // The reason is on the companion's row, not repeated here.
      case 'failed': lead = hasVersion ? 'The update did not finish' : 'Ikuya Addons Companion could not check for updates'; break;
      case 'notWritable':
        lead = 'Ikuya Addons Companion cannot change its own folder, so it cannot update itself.';
        line = 'Download the new version from the release page.';
        break;
      default: lead = '';
    }
    setText($('upd-lead'), lead);
    setText($('upd-line'), line);

    // Notes come as the release's Markdown. A "## Title" line is a heading, a "- " line a
    // bullet under it, any other line plain text; the marks themselves are dropped. The
    // "Addon version: X" line is shown beside the Addon heading.
    var list = $('upd-notes');
    var showNotes = hasVersion && u.notes && (state === 'available' || state === 'downloading' || state === 'installing' || state === 'failed' || state === 'notWritable');
    show(list, !!showNotes);
    var key = showNotes ? u.notes : '';
    if (list.getAttribute('data-notes') !== key) {
      list.setAttribute('data-notes', key);
      list.textContent = '';
      var lines = key.split(/\r?\n/);
      var addonVersion = '', bullets = null, addonHead = null;
      var el = function (tag, cls, text) {
        var node = document.createElement(tag);
        if (cls) { node.className = cls; }
        if (text) { node.textContent = text; }
        return node;
      };
      // Inline marks: `code` becomes monospace, **strong** and __strong__ heavier. Text
      // goes in as text nodes; a mark with no partner stays as typed.
      var inline = function (parent, text) {
        var re = /`([^`]+)`|\*\*([^*]+)\*\*|__([^_]+)__/g, at = 0, m;
        while ((m = re.exec(text))) {
          if (m.index > at) { parent.appendChild(document.createTextNode(text.slice(at, m.index))); }
          parent.appendChild(m[1] ? el('code', '', m[1]) : el('strong', '', m[2] || m[3]));
          at = m.index + m[0].length;
        }
        if (at < text.length) { parent.appendChild(document.createTextNode(text.slice(at))); }
        return parent;
      };
      for (var i = 0; i < lines.length; i++) {
        var raw = lines[i].trim();
        if (!raw) { continue; }
        var isHead = /^#+\s/.test(raw), isBullet = /^[-*]\s+/.test(raw);
        var t = raw.replace(/^#+\s+/, '').replace(/^[-*]\s+/, '').trim();
        if (!t) { continue; }
        if (isHead) {
          var head = el('h3');
          head.appendChild(el('span', '', t.replace(/\*\*|__|`/g, '')));
          if (/^addon$/i.test(t)) { addonHead = head; }
          list.appendChild(head);
          bullets = null;
        } else if (isBullet) {
          if (!bullets) { bullets = el('ul'); list.appendChild(bullets); }
          var li = el('li');
          // "What changed: how or why" shows its second half quieter. The words are not changed.
          var cut = t.indexOf(': ');
          if (cut > 0 && cut < t.length - 2 && t.slice(0, cut).indexOf('`') < 0) {
            inline(li, t.slice(0, cut + 1));
            li.appendChild(inline(el('span', 'n-why'), t.slice(cut + 1)));
          } else {
            inline(li, t);
          }
          bullets.appendChild(li);
        } else {
          var ver = /^Addon version:\s*(\S+)$/i.exec(t);
          if (ver) { addonVersion = ver[1]; } else { list.appendChild(inline(el('p'), t)); bullets = null; }
        }
      }
      if (addonVersion) {
        if (addonHead) { addonHead.appendChild(el('span', 'n-ver', addonVersion)); }
        else { list.insertBefore(el('p', '', 'Addon version ' + addonVersion), list.firstChild); }
      }
      list.scrollTop = 0;
    }
    // The fade at the foot shows only while there is more below.
    if (!list.onscroll) {
      list.onscroll = function () {
        if (list.scrollHeight - list.scrollTop - list.clientHeight > 2) { list.setAttribute('data-more', ''); }
        else { list.removeAttribute('data-more'); }
      };
    }
    list.onscroll();

    var confirm = $('upd-confirm');
    show(confirm, !!u.needsConfirm);
    // What updating interrupts, and the question, as the app words them.
    setText(confirm, u.needsConfirm ? u.confirmText : '');
    var asking = u.needsConfirm && !confirm.hasAttribute('data-asked');
    if (asking) { confirm.setAttribute('data-asked', ''); }
    else if (!u.needsConfirm) { confirm.removeAttribute('data-asked'); }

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

    var idle = !running && state !== 'checking' && state !== 'downloading' && state !== 'installing';
    var all = u.allParts || [];
    var asked = !!u.needsConfirm;
    show($('upd-release'), !!u.pageUrl);
    show($('upd-yes'), asked);
    show($('upd-no'), asked);
    show($('upd-all'), all.length >= 2 && idle && !asked);
    show($('upd-check'), idle && !asked && state !== 'unconfigured');
    var actions = $('upd-check').parentNode;
    // The question sits below the notes: bring it and the buttons that answer it into view, once.
    if (asking && actions.scrollIntoView) { actions.scrollIntoView({ block: 'end' }); }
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

  function wirePart(id) {
    $('auto-' + id).addEventListener('change', function (e) {
      autoWant[id] = { on: e.target.checked, at: Date.now() };
      send('setPartAutoUpdate', { part: id, on: e.target.checked });
    });
    $('part-' + id + '-go').addEventListener('click', function () { send('updatePart', id); });
  }

  function wire() {
    wireFolder($('setup-folder'), $('setup-pick'));
    wireFolder($('set-folder'), $('set-pick'));

    var navs = document.querySelectorAll('.navbtn');
    for (var i = 0; i < navs.length; i++) {
      navs[i].addEventListener('click', function (e) { send('showPage', e.currentTarget.getAttribute('data-page')); });
    }
    $('install').addEventListener('click', function () { send('installAddon'); });
    $('setup-self').addEventListener('click', function () { send('installAddonMyself'); });
    $('open-log').addEventListener('click', function () { send('openLog'); });
    $('part-full-remove').addEventListener('click', function () { send('removeFullPlayer'); });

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
    $('set-lyrics').addEventListener('change', function (e) { send('setOnlineLyrics', e.target.checked); });
    $('set-pictures').addEventListener('change', function (e) { send('setKeepPictures', e.target.checked); });
    $('spot-mode').addEventListener('change', function (e) {
      var to = e.target.value;
      if (!last || modePending) { return; }
      if (to === modeOf(last)) { modeAsk = ''; renderMode(last); return; }
      if (modeNeedsAsk(last, to)) {
        modeAsk = to;
        renderMode(last);
        $('mode-ask-lead').focus();
      } else {
        sendMode(to, false);
      }
    });
    $('mode-yes').addEventListener('click', function () { if (modeAsk) { sendMode(modeAsk, true); } });
    $('mode-no').addEventListener('click', closeModeAsk);
    // Escape closes the question; Enter on the question itself (not on a button) does nothing.
    document.addEventListener('keydown', function (e) {
      if (e.key === 'Escape' && modeAsk && !notices) { e.preventDefault(); closeModeAsk(); }
    });
    $('mode-ask').addEventListener('keydown', function (e) {
      if (e.key === 'Enter' && !(e.target && e.target.tagName === 'BUTTON')) { e.preventDefault(); }
    });
    $('direct-connect').addEventListener('click', function () { send('setSpotifyDirect', true); });
    $('direct-off').addEventListener('click', function () {
      var d = (last && last.direct) || { state: 'off' };
      if (d.state === 'connected' || d.state === 'starting') {
        directAsk = true;
        if (last) { renderDirect(last); }
        $('direct-yes').focus();
      } else if (d.state !== 'off') {
        send('setSpotifyDirect', { on: false, confirm: true });
      }
    });
    $('direct-yes').addEventListener('click', function () { send('setSpotifyDirect', { on: false, confirm: true }); });
    $('direct-no').addEventListener('click', function () {
      directAsk = false;
      if (last) { renderDirect(last); }
      $('direct-off').focus();
    });
    $('direct-reopen').addEventListener('click', function () { send('directReopen'); });
    $('set-direct-auto').addEventListener('change', function (e) { send('setSpotifyDirectAutoReopen', e.target.checked); });
    $('spot-install').addEventListener('click', function () { send('installExtension'); });
    $('spot-remove').addEventListener('click', function () { send('removeExtension'); });
    $('spot-forget').addEventListener('click', function () { send('forgetExtension'); });

    for (var pi = 0; pi < partIds.length; pi++) {
      wirePart(partIds[pi]);
    }
    $('upd-all').addEventListener('click', function () { send('updateAll'); });
    $('upd-yes').addEventListener('click', function () { send('confirmUpdate'); });
    $('upd-no').addEventListener('click', function () { send('showPage', 'updates'); });
    $('upd-check').addEventListener('click', function () { send('checkUpdate'); });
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
        if (pending[id].a === 'setSpotifyMode') { modeReply(false); }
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
      renderFixture(fixtureState);
      if (fixtureName === 'mode-native-ask') { modeAsk = 'spicetify'; render(last); }
      if (params.get('walk') && walk) { walk.step = Math.max(1, Math.min(4, Number(params.get('walk')) || 1)); if (walk.step === 4) { beginSignIn(); } render(last); syncCid(); }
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
