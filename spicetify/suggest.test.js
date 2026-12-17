"use strict";
const test = require("node:test");
const assert = require("node:assert");
const h = require("./wowify.js");

const sid = (n) => String(n).padStart(22, "0");
const TYPE = { Track: "track", Artist: "artist", Album: "album", Playlist: "playlist" };

// One row of the mixed list: {item: {__typename, data}}.
function entry(wrapper, n, name) {
  const type = wrapper.replace("ResponseWrapper", "");
  return {
    item: {
      __typename: wrapper,
      data: {
        __typename: type, uri: "spotify:" + (TYPE[type] || "episode") + ":" + sid(n), name,
        profile: { name }, artists: { items: [{ profile: { name: "Band" } }] },
        duration: { totalMilliseconds: 200000 },
        coverArt: { sources: [{ url: "https://i.scdn.co/image/c" + n, width: 300, height: 300 }] },
      },
    },
  };
}

const mixedResp = (list) => ({ data: { searchV2: { topResultsV2: { itemsV2: list } } } });
const sectionResp = () => ({
  data: { searchV2: { tracksV2: { items: [entry("TrackResponseWrapper", 1, "S")] }, artists: { items: [entry("ArtistResponseWrapper", 2, "A")] } } },
});

function bigMixed() {
  const list = [
    { __typename: "SearchAutoCompleteEntity", name: "daft" },
    entry("ArtistResponseWrapper", 1, "Daft Punk"),
    { item: { __typename: "SearchSectionEntity", data: { name: "x" } } },
    entry("TrackResponseWrapper", 2, "One More Time"),
    entry("EpisodeResponseWrapper", 3, "A talk"),
    { item: { __typename: "PreReleaseResponseWrapper", data: {} } },
    { item: { __typename: "UnknownTypeWrapper", data: {} } },
    entry("PlaylistResponseWrapper", 4, "Daft Mix"),
    entry("AlbumResponseWrapper", 5, "Discovery"),
  ];
  for (let i = 10; i < 30; i++) list.push(entry(i % 2 ? "TrackResponseWrapper" : "AlbumResponseWrapper", i, "Extra " + i));
  return mixedResp(list);
}

test("suggest with a mixed list answers that order, marked, at most 12, music rows only", async () => {
  const seen = [];
  const env = {
    now: () => 0, timeout: (p) => p, searchDefs: ["desktop", "modal"], suggestDefs: ["modal", "desktop"],
    request: (def) => { seen.push(def); return Promise.resolve(bigMixed()); },
  };
  const out = await h.readSearchBudgeted(env, "daft", 5000, true);
  assert.strictEqual(out.ordered, true);
  assert.deepStrictEqual(seen, ["modal"]);
  assert.strictEqual(out.items.length, 12);
  assert.deepStrictEqual(out.items.slice(0, 5).map((i) => [i.kind, i.name]), [
    ["artist", "Daft Punk"], ["song", "One More Time"], ["playlist", "Daft Mix"], ["album", "Discovery"], ["album", "Extra 10"],
  ]);
  assert.ok(!JSON.stringify(out.items).includes("scdn.co"), "an address went into the wire items");
  assert.deepStrictEqual(Object.keys(out.items[0]).sort(), ["art", "ck", "count", "kind", "name", "sub", "uri"]);
  assert.strictEqual(Object.keys(out.covers).length, 12);
});

test("suggest with only sections answers a plain grouped search, unmarked", async () => {
  const env = { now: () => 0, timeout: (p) => p, searchDefs: ["a", "b"], suggestDefs: ["b", "a"], request: () => Promise.resolve(sectionResp()) };
  const out = await h.readSearchBudgeted(env, "x", 5000, true);
  assert.notStrictEqual(out.ordered, true);
  assert.deepStrictEqual(out.items.map((i) => i.kind), ["song", "artist"]);
});

test("suggest tries the next query when the first has no mixed list", async () => {
  const env = {
    now: () => 0, timeout: (p) => p, suggestDefs: ["modal", "desktop"],
    request: (def) => Promise.resolve(def === "modal" ? sectionResp() : bigMixed()),
  };
  const out = await h.readSearchBudgeted(env, "daft", 5000, true);
  assert.strictEqual(out.ordered, true);
  assert.strictEqual(out.items[0].name, "Daft Punk");
});

test("a plain search is unchanged: grouped, unmarked, in the sections' order", async () => {
  const env = { now: () => 0, timeout: (p) => p, searchDefs: ["a"], suggestDefs: ["z"], request: (def) => (def === "a" ? Promise.resolve(bigMixed()) : Promise.reject(new Error("no"))) };
  const out = await h.readSearchBudgeted(env, "daft", 5000);
  assert.strictEqual(out.ordered, undefined);
  const kinds = out.items.map((i) => i.kind);
  assert.deepStrictEqual(kinds.slice(0, 3), ["song", "song", "song"]);
  assert.ok(kinds.indexOf("artist") > kinds.lastIndexOf("song"));
});

test("validateSearchArg passes suggest only when it is true", () => {
  assert.deepStrictEqual(h.validateSearchArg("search", { query: " q ", suggest: true }), { ok: true, query: "q", suggest: true });
  assert.deepStrictEqual(h.validateSearchArg("search", { query: "q", suggest: "yes" }), { ok: true, query: "q" });
  assert.deepStrictEqual(h.validateSearchArg("search", { query: "q" }), { ok: true, query: "q" });
});

test("parseMixedResponse is null without a mixed list", () => {
  assert.strictEqual(h.parseMixedResponse(sectionResp(), 12), null);
  assert.strictEqual(h.parseMixedResponse(null, 12), null);
});

test("the reply to a search carries ordered:true only for rows in Spotify's order", () => {
  const items = [{ kind: "song" }];
  assert.deepStrictEqual(h.searchReply(7, { items, ordered: true }), { type: "search", id: 7, items, ordered: true });
  assert.deepStrictEqual(h.searchReply(7, { items }), { type: "search", id: 7, items });
  assert.ok(!("ordered" in h.searchReply(7, { items, ordered: false })));
});

test("a suggestion tries searchModalResults first, a plain search searchDesktop first, and missing ones are left out", () => {
  const all = h.searchDefinitionSets((n) => n);
  assert.deepStrictEqual(all.suggestDefs, ["searchModalResults", "searchDesktop"]);
  assert.deepStrictEqual(all.searchDefs, ["searchDesktop", "searchModalResults"]);
  const some = h.searchDefinitionSets((n) => (n === "searchDesktop" ? null : n));
  assert.deepStrictEqual(some, { searchDefs: ["searchModalResults"], suggestDefs: ["searchModalResults"] });
});

test("a row named twice in the mixed list is sent once, at its first place", () => {
  const out = h.parseMixedResponse(mixedResp([
    entry("TrackResponseWrapper", 1, "A"), entry("ArtistResponseWrapper", 2, "B"), entry("TrackResponseWrapper", 1, "A again"),
  ]), 12);
  assert.deepStrictEqual(out.items.map((i) => i.name), ["A", "B"]);
});

test("a mixed list with nothing playable in it is no answer, so the grouped rows are used", () => {
  const out = h.parseMixedResponse(mixedResp([
    entry("SearchAutoCompleteEntity", 1, "a phrase"), entry("UnknownTypeWrapper", 2, "x"),
  ]), 12);
  assert.strictEqual(out, null);
});
