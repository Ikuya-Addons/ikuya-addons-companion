package app

import (
	"encoding/json"
	"errors"
	"strings"

	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/config"
	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/spotifyapi"
)

// SpotifyAccount is the connection to the player's own Spotify account through
// the Web API. The App only reads and steers it; the owner of the sign-in, the
// stored login and the feed implements it.
type SpotifyAccount interface {
	// Begin starts a sign-in in the background and returns at once. It fails
	// at once with spotifyapi.ErrPortBusy (or ErrBadClient) when the sign-in
	// cannot even start; every later outcome shows in Status.
	Begin(clientID string) error
	// Cancel ends a sign-in that is waiting.
	Cancel()
	// Disconnect forgets the stored login. The Client ID stays in the settings.
	Disconnect() error
	// Status is cheap and reads memory only.
	Status() AccountStatus
	// SetFollow chooses between following any playback (true) and only the
	// Spotify app on this PC (false). The settings already hold the choice;
	// this tells the connection to look again.
	SetFollow(any bool)
}

// AccountStatus is what the connection reports. The name, and the news that a
// login has been revoked, are only learned once the feed has polled, which
// needs the game to be linked.
//
// It is the status of the account section. State is one of off, waiting,
// connected, signIn, premium and failed. Name is the account's display name,
// empty until it is known. Error is only set in state failed and premium and
// is one of the sentences below, never an error's own text.
type AccountStatus struct{ State, Name, Error string }

// The states of the account section.
const (
	accOff       = "off"
	accWaiting   = "waiting"
	accConnected = "connected"
	accSignIn    = "signIn"
	accPremium   = "premium"
	accFailed    = "failed"
)

// The sentences the player reads when a sign-in fails.
const (
	msgPortBusy  = "Another program is using the port Spotify's sign-in needs (47620). Close it and try again."
	msgDenied    = "Spotify's approval page was closed or declined. Nothing was connected."
	msgTimedOut  = "Spotify never sent the sign-in back. Check that the Redirect URI in your Spotify app is exactly the one shown here, then try again."
	msgBadClient = "Spotify did not recognise that Client ID. Copy it again from your app's page."
	msgPremium   = "This needs Spotify Premium."
	msgOther     = "Signing in to Spotify did not work. Try again in a moment."

	msgSignInNote = "Spotify asks you to sign in again every six months."
	msgForgetFail = "The saved Spotify sign-in could not be removed. Try again."

	developerSite = "https://developer.spotify.com/dashboard"
)

// AccountError is the sentence to show the player for err: one of a fixed set,
// chosen from the kind of error. The error's own text is never used, so
// nothing a lower layer put in it can reach the page.
func AccountError(err error) string {
	switch {
	case errors.Is(err, spotifyapi.ErrPortBusy):
		return msgPortBusy
	case errors.Is(err, spotifyapi.ErrDenied):
		return msgDenied
	case errors.Is(err, spotifyapi.ErrTimedOut):
		return msgTimedOut
	case errors.Is(err, spotifyapi.ErrBadClient):
		return msgBadClient
	case errors.Is(err, spotifyapi.ErrPremium):
		return msgPremium
	}
	return msgOther
}

// AccountView is what the page shows about the Spotify account connection.
type AccountView struct {
	State       string `json:"state"`
	Name        string `json:"name"`
	Error       string `json:"error"`
	SignInNote  string `json:"signInNote"` // for the page to show in state signIn
	ClientID    string `json:"clientId"`
	Follow      string `json:"follow"` // "pc" or "any"
	RedirectURI string `json:"redirectUri"`
}

// accountView builds the view from a status read beforehand. It does no I/O.
func accountView(st AccountStatus, cfg config.Config) AccountView {
	v := AccountView{
		State:       st.State,
		Name:        st.Name,
		Error:       st.Error,
		ClientID:    cfg.SpotifyClientID,
		Follow:      config.NormalFollow(cfg.SpotifyFollow),
		RedirectURI: spotifyapi.RedirectURI,
	}
	if v.State == "" {
		v.State = accOff
	}
	if v.State == accSignIn {
		v.SignInNote = msgSignInNote
	}
	return v
}

var (
	errNoAccount  = errors.New("the Spotify account connection is not available in this build")
	errNeedClient = errors.New("Paste the Client ID from your Spotify app first.")
	errBadClient  = errors.New(msgBadClient)
)

// doAccount runs the account actions. They are serialised so a quick second
// click waits for the first; none of them holds the state mutex, and none
// waits for the sign-in itself.
func (a *App) doAccount(action string, arg json.RawMessage) error {
	acc := a.d.Account
	if acc == nil {
		return errNoAccount
	}
	// Decode before taking the lock; a bad argument changes nothing.
	var s string
	hasArg := len(arg) > 0 && string(arg) != "null"
	if hasArg && (action == "accountBegin" || action == "accountFollow") {
		if err := json.Unmarshal(arg, &s); err != nil {
			return errors.New(action + " needs a text value")
		}
	}
	// A sign-in and the follow choice belong to Dev App mode. The mode mutex is
	// held for the check only: a switch away that lands while Begin runs is caught
	// by the second look below, which cancels the sign-in.
	if (action == "accountBegin" || action == "accountFollow") && !a.inMode(config.ModeAccount) {
		return errPickDevApp
	}
	a.accMu.Lock()
	defer a.accMu.Unlock()
	switch action {
	case "accountBegin":
		err := a.accountBegin(acc, s)
		if !a.inMode(config.ModeAccount) {
			acc.Cancel()
			return errPickDevApp
		}
		return err
	case "accountCancel":
		acc.Cancel()
		a.refresh()
		return nil
	case "accountDisconnect":
		err := acc.Disconnect()
		a.refresh()
		if err != nil {
			return errors.New(msgForgetFail)
		}
		return nil
	case "accountFollow":
		if s != "pc" && s != "any" {
			return errors.New("accountFollow needs pc or any")
		}
		if _, err := a.d.Store.Update(func(c *config.Config) { c.SpotifyFollow = s }); err != nil {
			return err
		}
		acc.SetFollow(s == "any")
		a.refresh()
		return nil
	default: // accountOpenDeveloperSite
		if a.d.OpenURL == nil {
			return errors.New("the browser cannot be opened")
		}
		return a.d.OpenURL(developerSite)
	}
}

// accountBegin starts a sign-in with the given Client ID, or with the saved one
// when there is no argument. A new Client ID is not saved here: the connection
// saves it when the sign-in succeeds, so a failed or cancelled attempt cannot
// leave the settings pairing a new ID with the old login.
func (a *App) accountBegin(acc SpotifyAccount, id string) error {
	id = strings.TrimSpace(id)
	if id == "" {
		id = a.d.Store.Get().SpotifyClientID
		if id == "" {
			return errNeedClient
		}
	}
	if !spotifyapi.ValidClientID(id) {
		return errBadClient
	}
	if err := acc.Begin(id); err != nil {
		a.refresh()
		return errors.New(AccountError(err))
	}
	a.refresh()
	return nil
}
