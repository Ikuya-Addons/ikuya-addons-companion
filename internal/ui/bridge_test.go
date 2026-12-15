package ui

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

type fakeModel struct {
	snaps   int
	actions []string
	args    []string
	err     error
}

type fakeSnap struct {
	Headline string `json:"headline"`
	N        int    `json:"n"`
}

func (f *fakeModel) Snapshot() any {
	f.snaps++
	return fakeSnap{Headline: "Set up WoWify", N: f.snaps}
}

func (f *fakeModel) Do(action string, arg json.RawMessage) error {
	f.actions = append(f.actions, action)
	f.args = append(f.args, string(arg))
	return f.err
}

type reply struct {
	ID       json.RawMessage `json:"id"`
	OK       bool            `json:"ok"`
	Error    string          `json:"error"`
	Snapshot *fakeSnap       `json:"snapshot"`
}

func decode(t *testing.T, b []byte) reply {
	t.Helper()
	var r reply
	if err := json.Unmarshal(b, &r); err != nil {
		t.Fatalf("response is not JSON: %v: %s", err, b)
	}
	return r
}

func TestHandleSnapshot(t *testing.T) {
	m := &fakeModel{}
	r := decode(t, Handle(m, []byte(`{"id":7,"action":"snapshot"}`)))
	if string(r.ID) != "7" || !r.OK || r.Error != "" {
		t.Fatalf("got %+v", r)
	}
	if r.Snapshot == nil || r.Snapshot.Headline != "Set up WoWify" {
		t.Fatalf("snapshot missing: %+v", r)
	}
	if len(m.actions) != 0 {
		t.Fatalf("snapshot must not call Do: %v", m.actions)
	}
}

func TestHandleAction(t *testing.T) {
	m := &fakeModel{}
	r := decode(t, Handle(m, []byte(`{"id":2,"action":"setFolder","arg":"C:\\Games\\WoW"}`)))
	if string(r.ID) != "2" || !r.OK || r.Snapshot == nil {
		t.Fatalf("got %+v", r)
	}
	if len(m.actions) != 1 || m.actions[0] != "setFolder" {
		t.Fatalf("actions = %v", m.actions)
	}
	if m.args[0] != `"C:\\Games\\WoW"` {
		t.Fatalf("arg = %s", m.args[0])
	}
	// The snapshot is taken after the action ran.
	if r.Snapshot.N != 1 {
		t.Fatalf("snapshot count = %d", r.Snapshot.N)
	}
}

func TestHandleActionError(t *testing.T) {
	m := &fakeModel{err: errors.New("no folder given")}
	r := decode(t, Handle(m, []byte(`{"id":3,"action":"setFolder","arg":""}`)))
	if r.OK || r.Error != "no folder given" || string(r.ID) != "3" {
		t.Fatalf("got %+v", r)
	}
	if r.Snapshot == nil {
		t.Fatal("a failed action still carries a fresh snapshot")
	}
}

func TestHandleMalformed(t *testing.T) {
	const want = `{"id":0,"ok":false,"error":"bad request"}`
	cases := map[string]string{
		"not json":      `{{{`,
		"empty":         ``,
		"array":         `[1,2]`,
		"missing id":    `{"action":"snapshot"}`,
		"string id":     `{"id":"1","action":"snapshot"}`,
		"null id":       `{"id":null,"action":"snapshot"}`,
		"object id":     `{"id":{},"action":"snapshot"}`,
		"missing act":   `{"id":1}`,
		"non-str act":   `{"id":1,"action":5}`,
		"too large":     `{"id":1,"action":"setFolder","arg":"` + strings.Repeat("a", 64*1024) + `"}`,
		"trailing junk": `{"id":1,"action":"snapshot"} x`,
	}
	for name, raw := range cases {
		m := &fakeModel{}
		got := string(Handle(m, []byte(raw)))
		if got != want {
			t.Errorf("%s: got %s", name, got)
		}
		if m.snaps != 0 || len(m.actions) != 0 {
			t.Errorf("%s: the model was called", name)
		}
	}
}

func TestHandleUnknownID(t *testing.T) {
	m := &fakeModel{err: errors.New(`unknown action "nope"`)}
	// An id the page never used, larger than a float64 holds exactly, is echoed unchanged.
	r := decode(t, Handle(m, []byte(`{"id":9007199254740993,"action":"nope"}`)))
	if string(r.ID) != "9007199254740993" || r.OK || r.Error == "" || r.Snapshot == nil {
		t.Fatalf("got %+v", r)
	}
}

func TestHostActions(t *testing.T) {
	m := &fakeModel{}
	var opened []string
	var themes []string
	h := withHost(m, func(u string) error { opened = append(opened, u); return nil }, func(s string) { themes = append(themes, s) })

	r := decode(t, Handle(h, []byte(`{"id":1,"action":"ready"}`)))
	if !r.OK || r.Snapshot == nil || len(m.actions) != 0 {
		t.Fatalf("ready: %+v model calls %v", r, m.actions)
	}

	r = decode(t, Handle(h, []byte(`{"id":2,"action":"openExternal","arg":"https://github.com/owner/repo/releases/tag/v1.0.0"}`)))
	if !r.OK || len(opened) != 1 || len(m.actions) != 0 {
		t.Fatalf("openExternal: %+v opened %v", r, opened)
	}

	r = decode(t, Handle(h, []byte(`{"id":3,"action":"openExternal","arg":"https://evil.example/x"}`)))
	if r.OK || r.Error == "" || len(opened) != 1 || r.Snapshot == nil {
		t.Fatalf("refused openExternal: %+v opened %v", r, opened)
	}

	r = decode(t, Handle(h, []byte(`{"id":4,"action":"openExternal","arg":5}`)))
	if r.OK || len(opened) != 1 {
		t.Fatalf("non-string arg: %+v", r)
	}

	r = decode(t, Handle(h, []byte(`{"id":6,"action":"theme","arg":"day"}`)))
	if !r.OK || len(themes) != 1 || themes[0] != "day" || len(m.actions) != 0 {
		t.Fatalf("theme: %+v %v", r, themes)
	}
	if r = decode(t, Handle(h, []byte(`{"id":7,"action":"theme","arg":"blue"}`))); r.OK || len(themes) != 1 {
		t.Fatalf("bad theme accepted: %+v", r)
	}

	Handle(h, []byte(`{"id":5,"action":"setAutostart","arg":true}`))
	if len(m.actions) != 1 || m.actions[0] != "setAutostart" {
		t.Fatalf("other actions reach the model: %v", m.actions)
	}
}

func TestExternalPolicy(t *testing.T) {
	good := []string{
		"https://github.com/owner/repo/releases/tag/v1.2.3",
		"https://github.com/",
		"https://github.com/owner/repo?x=1#top",
	}
	bad := []string{
		"", "github.com", "http://github.com/x", "https://github.com.evil.example/x",
		"https://evil.example/https://github.com/", "https://user@github.com/x",
		"https://github.com:8443/x", "https://api.github.com/x", "javascript:alert(1)",
		"file:///C:/Windows/System32/calc.exe", "https://github.com/\x00", "//github.com/x",
		"https:github.com", "https://github.com/ x", "ms-settings:", `https://github.com\@evil.example/`,
		"https://" + strings.Repeat("a", 3000),
	}
	for _, u := range good {
		if _, ok := externalURL(u); !ok {
			t.Errorf("%q should be allowed", u)
		}
	}
	for _, u := range bad {
		if _, ok := externalURL(u); ok {
			t.Errorf("%q must be refused", u)
		}
	}
}

func TestExternalURLAllowsOnlyTheSpotifyPages(t *testing.T) {
	good := []string{
		"https://developer.spotify.com/dashboard",
		"https://accounts.spotify.com/authorize?client_id=x&state=y",
		"https://accounts.spotify.com/",
	}
	bad := []string{
		"https://developer.spotify.com/dashboard/",
		"https://developer.spotify.com/dashboard?x=1",
		"https://developer.spotify.com/",
		"https://developer.spotify.com/dashboard/applications",
		"https://api.spotify.com/v1/me",
		"https://open.spotify.com/",
		"https://spotify.com/dashboard",
		"https://accounts.spotify.com.evil.example/",
		"https://evil.example/accounts.spotify.com",
		"https://accounts.spotify.com@evil.example/",
		"https://user@accounts.spotify.com/",
		"http://accounts.spotify.com/",
		"https://developer.spotify.com.evil.example/dashboard",
	}
	for _, u := range good {
		if got, ok := externalURL(u); !ok || got != u {
			t.Errorf("%q should be allowed unchanged, got %q %v", u, got, ok)
		}
	}
	for _, u := range bad {
		if _, ok := externalURL(u); ok {
			t.Errorf("%q must be refused", u)
		}
	}
}

func TestOrigin(t *testing.T) {
	for _, s := range []string{"https://wowify.local/index.html", "https://wowify.local/", "https://wowify.local"} {
		if !originOK(s) {
			t.Errorf("%q should be accepted", s)
		}
	}
	for _, s := range []string{"", "https://wowify.local.evil.example/", "http://wowify.local/", "https://evil.example/", "https://wowify.local@evil.example/", "about:blank", "https://wowify.localx/"} {
		if originOK(s) {
			t.Errorf("%q must be refused", s)
		}
	}
}

func TestNavigationPolicy(t *testing.T) {
	for _, u := range []string{"https://wowify.local/index.html", "https://wowify.local/index.html?fixture=linked", "https://wowify.local/NOTICE.txt"} {
		if !navigationAllowed(u) {
			t.Errorf("%q should be allowed", u)
		}
	}
	for _, u := range []string{"", "about:blank", "https://github.com/x", "https://wowify.local.evil.example/", "http://wowify.local/", "file:///C:/x", "https://wowify.local@evil.example/"} {
		if navigationAllowed(u) {
			t.Errorf("%q must be refused", u)
		}
	}
}
