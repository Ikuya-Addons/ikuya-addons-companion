package app

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/wowify/wowify/companion/internal/config"
	"github.com/wowify/wowify/companion/internal/spicetify"
	"github.com/wowify/wowify/companion/internal/spotifyapi"
)

const goodClientID = "0123456789abcdef0123456789abcdef"

// fakeAccount is a SpotifyAccount. It holds token strings of its own that
// must never reach a snapshot.
type fakeAccount struct {
	mu       sync.Mutex
	calls    []string
	status   AccountStatus
	beginErr error
	discErr  error
	tokens   []string
}

func (f *fakeAccount) rec(s string) { f.mu.Lock(); f.calls = append(f.calls, s); f.mu.Unlock() }
func (f *fakeAccount) count(prefix string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, c := range f.calls {
		if strings.HasPrefix(c, prefix) {
			n++
		}
	}
	return n
}
func (f *fakeAccount) Begin(id string) error { f.rec("Begin " + id); return f.beginErr }
func (f *fakeAccount) Cancel()               { f.rec("Cancel") }
func (f *fakeAccount) Disconnect() error {
	f.rec("Disconnect")
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.discErr == nil {
		f.status = AccountStatus{State: "off"}
	}
	return f.discErr
}
func (f *fakeAccount) Status() AccountStatus { f.mu.Lock(); defer f.mu.Unlock(); return f.status }
func (f *fakeAccount) SetFollow(any bool)    { f.rec(fmt.Sprintf("SetFollow %v", any)) }

func newAccountApp(t *testing.T, acc *fakeAccount, cfg config.Config) (*App, *config.Store, *fake) {
	t.Helper()
	f := newFake()
	d := f.deps(t, cfg)
	d.Account = acc
	return New(d), d.Store, f
}

func jsonArg(s string) json.RawMessage { return json.RawMessage(s) }

func TestAccountBeginRejectsABadClientID(t *testing.T) {
	for _, id := range []string{"abc", strings.Repeat("g", 32), goodClientID + "0", `has space 0123456789abcdef012345`} {
		acc := &fakeAccount{}
		a, store, _ := newAccountApp(t, acc, config.Config{})
		b, _ := json.Marshal(id)
		err := a.Do("accountBegin", b)
		if err == nil || err.Error() != msgBadClient {
			t.Errorf("%q: err = %v, want the bad-client sentence", id, err)
		}
		if acc.count("Begin") != 0 || store.Get().SpotifyClientID != "" {
			t.Errorf("%q: a bad id started a sign-in or was saved", id)
		}
	}
}

func TestAccountBeginStartsWithoutSavingTheID(t *testing.T) {
	acc := &fakeAccount{}
	a, store, _ := newAccountApp(t, acc, config.Config{})
	if err := a.Do("accountBegin", jsonArg(`" `+goodClientID+` "`)); err != nil {
		t.Fatal(err)
	}
	// The connection saves a new ID once the sign-in has worked.
	if store.Get().SpotifyClientID != "" || acc.count("Begin "+goodClientID) != 1 {
		t.Fatalf("saved %q, calls %v", store.Get().SpotifyClientID, acc.calls)
	}
}

func TestAccountBeginWithoutArgumentUsesTheSavedID(t *testing.T) {
	acc := &fakeAccount{}
	a, _, _ := newAccountApp(t, acc, config.Config{SpotifyClientID: goodClientID})
	if err := a.Do("accountBegin", nil); err != nil {
		t.Fatal(err)
	}
	if acc.count("Begin "+goodClientID) != 1 {
		t.Fatalf("calls %v", acc.calls)
	}
	b, _, _ := newAccountApp(t, &fakeAccount{}, config.Config{})
	if err := b.Do("accountBegin", nil); err == nil {
		t.Fatal("no saved id and no argument was accepted")
	}
}

func TestAccountBeginFailureIsAPlayerSentence(t *testing.T) {
	acc := &fakeAccount{beginErr: fmt.Errorf("listen tcp: secret-detail: %w", spotifyapi.ErrPortBusy)}
	a, _, _ := newAccountApp(t, acc, config.Config{})
	err := a.Do("accountBegin", jsonArg(`"`+goodClientID+`"`))
	if err == nil || err.Error() != msgPortBusy {
		t.Fatalf("err = %v", err)
	}
}

func TestAccountErrorsArePlayerSentences(t *testing.T) {
	cases := []struct {
		err  error
		want string
	}{
		{spotifyapi.ErrPortBusy, "Another program is using the port Spotify's sign-in needs (47620). Close it and try again."},
		{spotifyapi.ErrDenied, "Spotify's approval page was closed or declined. Nothing was connected."},
		{spotifyapi.ErrTimedOut, "Spotify never sent the sign-in back. Check that the Redirect URI in your Spotify app is exactly the one shown here, then try again."},
		{spotifyapi.ErrBadClient, "Spotify did not recognise that Client ID. Copy it again from your app's page."},
		{spotifyapi.ErrPremium, "This needs Spotify Premium."},
		{errors.New("dial tcp 1.2.3.4: token=abc"), "Signing in to Spotify did not work. Try again in a moment."},
		{fmt.Errorf("wrapped: %w", spotifyapi.ErrDenied), "Spotify's approval page was closed or declined. Nothing was connected."},
		{nil, "Signing in to Spotify did not work. Try again in a moment."},
	}
	for _, c := range cases {
		if got := AccountError(c.err); got != c.want {
			t.Errorf("AccountError(%v) = %q, want %q", c.err, got, c.want)
		}
	}
}

func TestSnapshotNeverCarriesAToken(t *testing.T) {
	acc := &fakeAccount{
		status: AccountStatus{State: "connected", Name: "Ada"},
		tokens: []string{"access-token-xyz", "refresh-token-xyz"},
	}
	a, _, _ := newAccountApp(t, acc, config.Config{SpotifyClientID: goodClientID, SpotifyFollow: "any"})
	for _, st := range []AccountStatus{
		{State: "connected", Name: "Ada"},
		{State: "signIn"},
		{State: "failed", Error: AccountError(errors.New("token=access-token-xyz"))},
		{State: "premium", Error: msgPremium},
		{State: "waiting"},
		{State: "off"},
	} {
		acc.mu.Lock()
		acc.status = st
		acc.mu.Unlock()
		b, err := json.Marshal(a.Snapshot())
		if err != nil {
			t.Fatal(err)
		}
		for _, tok := range acc.tokens {
			if strings.Contains(string(b), tok) {
				t.Fatalf("state %s: the snapshot carries %q: %s", st.State, tok, b)
			}
		}
	}
}

func TestAccountSnapshotShape(t *testing.T) {
	acc := &fakeAccount{status: AccountStatus{State: "signIn"}}
	a, _, _ := newAccountApp(t, acc, config.Config{SpotifyClientID: goodClientID})
	b, err := json.Marshal(a.Snapshot().Account)
	if err != nil {
		t.Fatal(err)
	}
	want := `{"state":"signIn","name":"","error":"","signInNote":"Spotify asks you to sign in again every six months.","clientId":"` + goodClientID + `","follow":"pc","redirectUri":"http://127.0.0.1:47620/callback","yielding":false}`
	if string(b) != want {
		t.Fatalf("\n got %s\nwant %s", b, want)
	}
}

func TestAccountIsOffWithoutAnAccount(t *testing.T) {
	a, _ := newApp(t, newFake(), config.Config{})
	v := a.Snapshot().Account
	if v.State != "off" || v.SignInNote != "" {
		t.Fatalf("%+v", v)
	}
	if err := a.Do("accountBegin", jsonArg(`"`+goodClientID+`"`)); err == nil {
		t.Fatal("an absent account accepted a sign-in")
	}
}

func TestAccountYieldsWhileTheExtensionAnswers(t *testing.T) {
	acc := &fakeAccount{status: AccountStatus{State: "connected"}}
	link := &fakeLink{running: true, status: spicetify.Status{Port: 47611, Paired: true, Connected: true}}
	f := newFake()
	d := f.deps(t, config.Config{Spicetify: true})
	d.Account, d.Spotify = acc, link
	a := New(d)
	if !a.Snapshot().Account.Yielding {
		t.Fatal("not yielding while the extension is connected")
	}
	link.mu.Lock()
	link.status.Connected = false
	link.mu.Unlock()
	if a.Snapshot().Account.Yielding {
		t.Fatal("yielding with no extension connected")
	}
}

func TestDisconnectForgetsTokenAndKeepsClientID(t *testing.T) {
	acc := &fakeAccount{status: AccountStatus{State: "connected", Name: "Ada"}}
	a, store, _ := newAccountApp(t, acc, config.Config{SpotifyClientID: goodClientID})
	if err := a.Do("accountDisconnect", nil); err != nil {
		t.Fatal(err)
	}
	if acc.count("Disconnect") != 1 {
		t.Fatalf("calls %v", acc.calls)
	}
	if store.Get().SpotifyClientID != goodClientID {
		t.Errorf("the Client ID was dropped: %q", store.Get().SpotifyClientID)
	}
	if v := a.Snapshot().Account; v.State != "off" || v.Name != "" || v.ClientID != goodClientID {
		t.Errorf("%+v", v)
	}
}

func TestDisconnectFailureIsAFixedSentence(t *testing.T) {
	acc := &fakeAccount{discErr: errors.New("removing the stored login: access denied token=abc")}
	a, _, _ := newAccountApp(t, acc, config.Config{})
	err := a.Do("accountDisconnect", nil)
	if err == nil || err.Error() != msgForgetFail {
		t.Fatalf("err = %v", err)
	}
}

func TestAccountCancel(t *testing.T) {
	acc := &fakeAccount{status: AccountStatus{State: "waiting"}}
	a, _, _ := newAccountApp(t, acc, config.Config{})
	if err := a.Do("accountCancel", nil); err != nil || acc.count("Cancel") != 1 {
		t.Fatalf("err %v calls %v", err, acc.calls)
	}
}

func TestFollowIsSavedAndNormalised(t *testing.T) {
	acc := &fakeAccount{}
	a, store, _ := newAccountApp(t, acc, config.Config{})
	if got := a.Snapshot().Account.Follow; got != "pc" {
		t.Fatalf("default follow = %q", got)
	}
	if err := a.Do("accountFollow", jsonArg(`"any"`)); err != nil {
		t.Fatal(err)
	}
	if store.Get().SpotifyFollow != "any" || a.Snapshot().Account.Follow != "any" || acc.count("SetFollow true") != 1 {
		t.Fatalf("saved %q, calls %v", store.Get().SpotifyFollow, acc.calls)
	}
	if err := a.Do("accountFollow", jsonArg(`"pc"`)); err != nil {
		t.Fatal(err)
	}
	if store.Get().SpotifyFollow != "pc" || acc.count("SetFollow false") != 1 {
		t.Fatalf("saved %q, calls %v", store.Get().SpotifyFollow, acc.calls)
	}
	for _, bad := range []string{`"ANY"`, `"everything"`, `3`, `""`} {
		if err := a.Do("accountFollow", jsonArg(bad)); err == nil {
			t.Errorf("accountFollow %s was accepted", bad)
		}
	}
	// An odd saved value reads as this PC.
	b, store2, _ := newAccountApp(t, &fakeAccount{}, config.Config{SpotifyFollow: " Any "})
	if b.Snapshot().Account.Follow != "any" || store2.Get().SpotifyFollow != "any" {
		t.Errorf("a hand-edited value was not normalised: %q", b.Snapshot().Account.Follow)
	}
}

func TestOpenDeveloperSiteOpensOnlyTheDashboard(t *testing.T) {
	var opened []string
	f := newFake()
	d := f.deps(t, config.Config{})
	d.Account = &fakeAccount{}
	d.OpenURL = func(u string) error { opened = append(opened, u); return nil }
	a := New(d)
	if err := a.Do("accountOpenDeveloperSite", jsonArg(`"https://evil.example/"`)); err != nil {
		t.Fatal(err)
	}
	if len(opened) != 1 || opened[0] != "https://developer.spotify.com/dashboard" {
		t.Fatalf("opened %v", opened)
	}
}
