package spotifyapi

import (
	"strings"
	"testing"
)

func TestSavedAndSave(t *testing.T) {
	api := newFakeAPI(t)
	api.answer(200, `[true]`)
	c, _, _ := newTestClient(t, api)
	ok, err := c.Saved(bg, tid1)
	if err != nil || !ok {
		t.Fatalf("Saved = %v, %v", ok, err)
	}
	if r := api.requests()[0]; r.Method != "GET" || r.Path != "/me/library/contains" || r.Query.Get("uris") != "spotify:track:"+tid1 {
		t.Fatalf("request %+v", r)
	}
	api.answer(200, `[]`)
	if _, err := c.Saved(bg, tid1); err == nil {
		t.Fatal("empty answer accepted")
	}
	api.answer(200, ``)
	if err := c.Save(bg, tid1, true); err != nil {
		t.Fatal(err)
	}
	if err := c.Save(bg, tid1, false); err != nil {
		t.Fatal(err)
	}
	rs := api.requests()
	if rs[len(rs)-2].Method != "PUT" || rs[len(rs)-1].Method != "DELETE" || rs[len(rs)-1].Path != "/me/library" ||
		rs[len(rs)-1].Query.Get("uris") != "spotify:track:"+tid1 {
		t.Fatalf("requests %+v", rs)
	}
	if err := c.Save(bg, "bad", true); err == nil {
		t.Fatal("bad id accepted")
	}
}

func TestCommandsBuildTheDocumentedRequests(t *testing.T) {
	api := newFakeAPI(t)
	api.answer(204, ``)
	c, _, _ := newTestClient(t, api)
	calls := []struct {
		name   string
		do     func() error
		method string
		path   string
		query  map[string]string
		body   string
	}{
		{"play", func() error { return c.Play(bg, "dev1") }, "PUT", "/me/player/play", map[string]string{"device_id": "dev1"}, ""},
		{"play resumes without device", func() error { return c.Play(bg, "") }, "PUT", "/me/player/play", nil, ""},
		{"track", func() error { return c.PlayTrack(bg, "dev1", tid1, 5000) }, "PUT", "/me/player/play", map[string]string{"device_id": "dev1"},
			`{"position_ms":5000,"uris":["spotify:track:` + tid1 + `"]}`},
		{"context", func() error { return c.PlayContext(bg, "", "spotify:playlist:"+tid2, 3) }, "PUT", "/me/player/play", nil,
			`{"context_uri":"spotify:playlist:` + tid2 + `","offset":{"position":3}}`},
		{"pause", func() error { return c.Pause(bg, "") }, "PUT", "/me/player/pause", nil, ""},
		{"next", func() error { return c.Next(bg, "") }, "POST", "/me/player/next", nil, ""},
		{"previous", func() error { return c.Previous(bg, "") }, "POST", "/me/player/previous", nil, ""},
		{"seek", func() error { return c.Seek(bg, "", 42000) }, "PUT", "/me/player/seek", map[string]string{"position_ms": "42000"}, ""},
		{"shuffle on", func() error { return c.Shuffle(bg, "", true) }, "PUT", "/me/player/shuffle", map[string]string{"state": "true"}, ""},
		{"shuffle off", func() error { return c.Shuffle(bg, "", false) }, "PUT", "/me/player/shuffle", map[string]string{"state": "false"}, ""},
		{"repeat 0", func() error { return c.Repeat(bg, "", 0) }, "PUT", "/me/player/repeat", map[string]string{"state": "off"}, ""},
		{"repeat 1", func() error { return c.Repeat(bg, "", 1) }, "PUT", "/me/player/repeat", map[string]string{"state": "context"}, ""},
		{"repeat 2", func() error { return c.Repeat(bg, "", 2) }, "PUT", "/me/player/repeat", map[string]string{"state": "track"}, ""},
		{"volume", func() error { return c.Volume(bg, "", 55) }, "PUT", "/me/player/volume", map[string]string{"volume_percent": "55"}, ""},
		{"volume clamps", func() error { return c.Volume(bg, "", 500) }, "PUT", "/me/player/volume", map[string]string{"volume_percent": "100"}, ""},
		{"queue", func() error { return c.AddToQueue(bg, "", "spotify:track:"+tid1) }, "POST", "/me/player/queue", map[string]string{"uri": "spotify:track:" + tid1}, ""},
		{"pause on a device", func() error { return c.Pause(bg, "dev1") }, "PUT", "/me/player/pause", map[string]string{"device_id": "dev1"}, ""},
		{"next on a device", func() error { return c.Next(bg, "dev1") }, "POST", "/me/player/next", map[string]string{"device_id": "dev1"}, ""},
		{"previous on a device", func() error { return c.Previous(bg, "dev1") }, "POST", "/me/player/previous", map[string]string{"device_id": "dev1"}, ""},
		{"seek on a device", func() error { return c.Seek(bg, "dev1", 7) }, "PUT", "/me/player/seek", map[string]string{"device_id": "dev1", "position_ms": "7"}, ""},
		{"shuffle on a device", func() error { return c.Shuffle(bg, "dev1", true) }, "PUT", "/me/player/shuffle", map[string]string{"device_id": "dev1", "state": "true"}, ""},
		{"repeat on a device", func() error { return c.Repeat(bg, "dev1", 1) }, "PUT", "/me/player/repeat", map[string]string{"device_id": "dev1", "state": "context"}, ""},
		{"volume on a device", func() error { return c.Volume(bg, "dev1", 9) }, "PUT", "/me/player/volume", map[string]string{"device_id": "dev1", "volume_percent": "9"}, ""},
		{"queue on a device", func() error { return c.AddToQueue(bg, "dev1", "spotify:track:"+tid1) }, "POST", "/me/player/queue", map[string]string{"device_id": "dev1", "uri": "spotify:track:" + tid1}, ""},
		{"tracks", func() error { return c.PlayTracks(bg, "dev1", []string{tid1, tid2}, 1) }, "PUT", "/me/player/play", map[string]string{"device_id": "dev1"},
			`{"offset":{"position":1},"uris":["spotify:track:` + tid1 + `","spotify:track:` + tid2 + `"]}`},
	}
	for i, tc := range calls {
		if err := tc.do(); err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		r := api.requests()[i]
		if r.Method != tc.method || r.Path != tc.path || r.Body != tc.body || len(r.Query) != len(tc.query) {
			t.Errorf("%s: sent %+v", tc.name, r)
		}
		for k, v := range tc.query {
			if r.Query.Get(k) != v {
				t.Errorf("%s: query %s = %q, want %q", tc.name, k, r.Query.Get(k), v)
			}
		}
	}
}

func TestCommandsRefuseBadArguments(t *testing.T) {
	api := newFakeAPI(t)
	api.answer(204, ``)
	c, _, _ := newTestClient(t, api)
	for name, err := range map[string]error{
		"device":      c.Play(bg, "a&b=c"),
		"track":       c.PlayTrack(bg, "", "short", 0),
		"context":     c.PlayContext(bg, "", "spotify:track:"+tid1, 0),
		"context uri": c.PlayContext(bg, "", "spotify:playlist:../x", 0),
		"repeat":      c.Repeat(bg, "", 3),
		"queue":       c.AddToQueue(bg, "", "spotify:album:"+tid1),
		"queue dev":   c.AddToQueue(bg, "a&b", "spotify:track:"+tid1),
		"pause dev":   c.Pause(bg, "a&b"),
		"seek dev":    c.Seek(bg, "a b", 1),
		"tracks none": c.PlayTracks(bg, "", nil, 0),
		"tracks bad":  c.PlayTracks(bg, "", []string{"short"}, 0),
		"tracks many": c.PlayTracks(bg, "", make([]string, 51), 0),
	} {
		if err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if n := len(api.requests()); n != 0 {
		t.Fatalf("%d requests for invalid arguments", n)
	}
}

func TestErrorsNeverCarryTheTokenOrURL(t *testing.T) {
	api := newFakeAPI(t)
	api.answer(200, `{}`)
	c, _, _ := newTestClient(t, api)
	api.srv.Close()
	_, err := c.Me(bg)
	if err == nil {
		t.Fatal("no error from a closed server")
	}
	for _, bad := range []string{"tok-1", "stored-refresh", "http://"} {
		if strings.Contains(err.Error(), bad) {
			t.Fatalf("error %q contains %q", err, bad)
		}
	}
}
