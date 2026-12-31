package wallet

// Accounts for the browser wallet: a username and a password instead of a
// wallet that lives only in one browser. The server's watchtower keeps the
// wallet, locked, and the page signs in to get it back on any device.
//
// What is where:
//
//	wallet key K      random, made at sign-up; locks every copy of the wallet
//	                  (AES-256-GCM, the same as wallet/backup.go's backups)
//	password key      scrypt(password, "castlekeep-account-1:" + username)
//	  auth            HMAC(password key, "auth"): the watchtower keeps its SHA-256
//	  wrap            HMAC(password key, "wrap"): locks K ("WrapP")
//	recovery code     20 random letters and digits, shown once at sign-up
//	  auth, wrap      the same from HMAC(code, "castlekeep-recovery-1:" + username);
//	                  K locked with it is "WrapR"
//
// The watchtower gets the username, the two auth values, K locked twice and
// the locked wallet; never the password, the code or K. Signing in sends the
// auth value and gets back WrapP and the newest copy; the page unlocks them
// itself. The recovery code does the same with WrapR, after which the page
// sets a new password. Anyone who copies the watchtower's data can try
// passwords on their own computer (one scrypt each), so a short or common
// password can be guessed, and whoever does has the wallet's keys.
//
// One device at a time: each sign-in gets a new session token, and only the
// newest session may send copies of the wallet (it is the token of the
// account's backup, BackupRec). A page whose session was replaced finds out
// within AcctCheckEvery and stops, so two copies of the same wallet never
// trade at once. Signing out sends the newest copy, ends the session and
// removes the wallet from that browser.
//
// After AcctFailsFree wrong passwords (or recovery codes) in a row the
// account waits a minute before the next try, then two, four... up to an hour.
//
// The wallet program on a computer (go run . wallet) keeps working as
// before, with its file on that computer. Test networks only. Not audited.

import (
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"castlekeep-console/basics"
	"castlekeep-console/door"
	http "castlekeep-console/nethttp"
	"castlekeep-console/nodes"
	"castlekeep-console/store"
	"castlekeep-console/talk"
)

const (
	acctMinPassword = backupMinPassword // characters

)

// AcctCheckEvery is how often a signed-in page asks whether it is still the
// signed-in device (app_browser_js.go). A variable for the tests.
var AcctCheckEvery = 20 * time.Second

// acctKeys is what a password or a recovery code gives: the auth value the
// watchtower checks (hex) and the key that locks the wallet key.
type acctKeys struct {
	Auth string
	wrap []byte
}

// PasswordKeys stretches a password (about a tenth of a second here, a
// second or two in a browser).
func PasswordKeys(user, password string) (acctKeys, error) {
	key, err := basics.AcctUser(user)
	if err != nil {
		return acctKeys{}, err
	}
	if len([]rune(password)) < acctMinPassword {
		return acctKeys{}, basics.UserErr("Use a password of at least %d characters, for example four random words.", acctMinPassword)
	}
	k, err := basics.Stretch([]byte(password), []byte("castlekeep-account-1:"+key))
	if err != nil {
		return acctKeys{}, err
	}
	return acctKeys{Auth: hex.EncodeToString(basics.MacOf(k, "auth")), wrap: basics.MacOf(k, "wrap")}, nil
}

func newRecoveryCode() string {
	s := basics.CodeEnc.EncodeToString(basics.Random(13))[:20]
	return s[:5] + "-" + s[5:10] + "-" + s[10:15] + "-" + s[15:]
}

// recoveryKeys reads a recovery code as typed: any case, with or without
// dashes and spaces. It is random enough not to need stretching.
func recoveryKeys(user, code string) (acctKeys, error) {
	key, err := basics.AcctUser(user)
	if err != nil {
		return acctKeys{}, err
	}
	c := strings.Map(func(r rune) rune {
		switch {
		case r == '-' || r == ' ':
			return -1
		case r >= 'a' && r <= 'z':
			return r - 'a' + 'A'
		case r == '0': // the code has no 0, 1 or 8: they're read as O, I, B
			return 'O'
		case r == '1':
			return 'I'
		case r == '8':
			return 'B'
		}
		return r
	}, code)
	if len(c) != 20 {
		return acctKeys{}, basics.UserErr("A recovery code has 20 letters and digits, like ABCDE-FGH23-JKLMN-PQRS4.")
	}
	k := basics.MacOf([]byte(c), "castlekeep-recovery-1:"+key)
	return acctKeys{Auth: hex.EncodeToString(basics.MacOf(k, "auth")), wrap: basics.MacOf(k, "wrap")}, nil
}

// lockKey locks the wallet key.
func (k acctKeys) lockKey(user string, key []byte) ([]byte, error) {
	return basics.Lock(k.wrap, key, "castlekeep-account:"+strings.ToLower(user))
}

func (k acctKeys) unlockKey(user string, locked []byte) ([]byte, error) {
	key, ok := basics.Unlock(k.wrap, locked, "castlekeep-account:"+strings.ToLower(user))
	if !ok || len(key) != 32 {
		return nil, store.ErrWrongPassword
	}
	return key, nil
}

// ------------------------------------------------------------------ the wallet's side

// AccountNameFree asks the watchtower whether a username is free.
func AccountNameFree(towerURL, user string) (bool, error) {
	if _, err := basics.AcctUser(user); err != nil {
		return false, err
	}
	var r talk.AcctCheckResp
	err := BackupCall(towerURL, "/v1/account/check", talk.AcctCheckReq{User: user}, &r)
	return r.Free, err
}

// AccountSignUp makes an account for this wallet (one that has none yet) on
// the watchtower at towerURL and sends the first copy. It answers the
// recovery code, to show once. A backup on the server without an account
// (wallet/backup.go) is replaced: once the account is made, the account's
// copies take over and the old backup is deleted.
func (w *Wallet) AccountSignUp(towerURL, user, password, device string) (string, error) {
	pk, err := PasswordKeys(user, password)
	if err != nil {
		return "", err
	}
	code := newRecoveryCode()
	rk, err := recoveryKeys(user, code)
	if err != nil {
		return "", err
	}
	key := basics.Random(32)
	wrapP, err := pk.lockKey(user, key)
	if err != nil {
		return "", err
	}
	wrapR, err := rk.lockKey(user, key)
	if err != nil {
		return "", err
	}
	w.Mu.Lock()
	old := w.KeptCopy
	if old != nil && old.User != "" {
		w.Mu.Unlock()
		return "", basics.UserErr("This wallet already belongs to the account %s.", old.User)
	}
	name := strings.TrimSpace(user)
	// The first copy holds the account setting, with the session filled in
	// once the watchtower answers; the wallet's own file gets it then too.
	b := &wBackup{URL: towerURL, name: name, User: name, Key: &backupKey{Enc: key, ID: basics.NewToken() + basics.NewToken()[:16]}, run: newRun()}
	rec := w.Record()
	w.Mu.Unlock()
	rec.Backup = b.Record()
	data, err := json.MarshalIndent(rec, "", " ")
	if err != nil {
		return "", err
	}
	now := BackupClock()
	nonce, locked, err := b.Key.Lock(BackupPayload{"wallet-backup", name, now.UTC().Format(time.RFC3339), data})
	if err != nil {
		return "", err
	}
	var r talk.AcctNewResp
	if err := BackupCall(towerURL, "/v1/account/new", talk.AcctNewReq{User: name, Auth: pk.Auth, Rec: rk.Auth, WrapP: wrapP, WrapR: wrapR,
		Backup: b.Key.ID, Seq: now.UnixMilli(), Nonce: nonce, Data: locked, Device: device}, &r); err != nil {
		return "", err
	}
	b.Key.Token, b.last = r.Session, time.Now()
	b.known.Store(now.UnixMilli())
	w.Mu.Lock()
	w.KeptCopy = b
	w.Keep() // a copy with the real id and session follows by itself
	w.Mu.Unlock()
	if old != nil && old.Key != nil {
		// Best effort: if the watchtower can't be reached, the old copy just stays there, unused.
		BackupCall(old.URL, "/v1/backup/delete", talk.BackupDelReq{ID: old.Key.ID, Token: old.Key.Token}, nil)
	}
	return code, nil
}

// AccountCopy is an account's wallet as the watchtower had it at sign-in.
type AccountCopy struct {
	User      string
	File      []byte    // the wallet's file, with this session in its account setting
	Saved     time.Time // when that copy was made
	Elsewhere string    // the device this sign-in signed out ("" none)
	Since     string
	// TwoStepOff: signing in with the recovery code turned two-step sign-in off.
	TwoStepOff bool
	NewCode    string // the recovery code that takes the place of the one just used
	Rec        WBackupRec
	run        string // where that copy came from
}

// AccountSignIn signs in with the password and fetches the wallet.
func AccountSignIn(towerURL, user, password, device string) (*AccountCopy, error) {
	return AccountSignInCode(towerURL, user, password, "", device)
}

// AccountSignInCode is AccountSignIn with a code from an authenticator app,
// for an account with two-step sign-in on (watchtower/twostep.go).
func AccountSignInCode(towerURL, user, password, code, device string) (*AccountCopy, error) {
	pk, err := PasswordKeys(user, password)
	if err != nil {
		return nil, err
	}
	return acctFetch(towerURL, user, talk.AcctSignInReq{User: user, Auth: pk.Auth, Code: code, Device: device}, pk)
}

// AccountRecover signs in with the recovery code, sets a new password and
// fetches the wallet. A recovery code works once: the same request puts a new
// one in its place (NewCode, to show the user). If the answer is lost, the new
// password signs in, and the Account page makes another code.
func AccountRecover(towerURL, user, code, newPassword, device string) (*AccountCopy, error) {
	rk, err := recoveryKeys(user, code)
	if err != nil {
		return nil, err
	}
	pk, err := PasswordKeys(user, newPassword)
	if err != nil {
		return nil, err
	}
	c, err := acctFetch(towerURL, user, talk.AcctSignInReq{User: user, Rec: rk.Auth, Device: device}, rk)
	if err != nil {
		return nil, err
	}
	wrapP, err := pk.lockKey(user, c.Rec.Key)
	if err != nil {
		return nil, err
	}
	c.NewCode = newRecoveryCode()
	nk, err := recoveryKeys(user, c.NewCode)
	if err != nil {
		return nil, err
	}
	wrapR, err := nk.lockKey(user, c.Rec.Key)
	if err != nil {
		return nil, err
	}
	if err := BackupCall(towerURL, "/v1/account/change", talk.AcctChangeReq{User: user, Session: c.Rec.Token, Rec: rk.Auth,
		NewAuth: pk.Auth, NewWrapP: wrapP, NewRec: nk.Auth, NewWrapR: wrapR}, nil); err != nil {
		return nil, basics.UserErr("The recovery code worked, but the new password couldn't be set: %v", err)
	}
	return c, nil
}

func acctFetch(towerURL, user string, req talk.AcctSignInReq, k acctKeys) (*AccountCopy, error) {
	var r talk.AcctSignInResp
	if err := BackupCall(towerURL, "/v1/account/signin", req, &r); err != nil {
		return nil, err
	}
	key, err := k.unlockKey(user, r.Wrap)
	if err != nil {
		return nil, basics.UserErr("The server's copy of this account can't be opened with that. Ask the server's operator.")
	}
	bk := &backupKey{Enc: key, ID: r.Backup}
	p, err := bk.Unlock(r.Copy.Nonce, r.Copy.Data)
	if err != nil && len(r.Copy.PrevData) > 0 {
		p, err = bk.Unlock(r.Copy.PrevNonce, r.Copy.PrevData)
	}
	if err != nil {
		return nil, basics.UserErr("The wallet the server keeps for this account can't be opened: %v", err)
	}
	c := &AccountCopy{User: r.User, Elsewhere: r.Elsewhere, Since: r.Since, TwoStepOff: r.TwoStepOff,
		Rec: WBackupRec{URL: towerURL, Name: r.User, User: r.User, ID: r.Backup, Token: r.Session, Key: key, TwoStep: r.TwoStep, Num: r.Copy.Seq}}
	if b := backupIn(p.Wallet); b != nil {
		c.run = b.Run
	}
	c.Saved, _ = time.Parse(time.RFC3339, p.Saved)
	if c.File, err = c.WithSession(p.Wallet); err != nil {
		return nil, basics.UserErr("The server's copy doesn't hold a wallet file.")
	}
	return c, nil
}

// WithSession puts this sign-in's account setting into a wallet file (the
// server's copy, or a newer one this browser kept).
func (c *AccountCopy) WithSession(file []byte) ([]byte, error) {
	var m map[string]json.RawMessage
	if err := json.Unmarshal(file, &m); err != nil || m["Chains"] == nil && m["Account"] == nil {
		return nil, errors.New("not a wallet file")
	}
	return withBackup(file, &c.Rec)
}

// Is says whether a file kept on this device is this account's wallet, and
// Newer whether it's at least as new as the server's copy (changes that
// weren't sent before the page closed). The clocks of two devices needn't
// agree, so it goes by where the server's copy came from and which copy the
// file knew of; "at", when the file was saved, is only for files from before
// those were kept.
func (c *AccountCopy) Is(file []byte) bool {
	b := backupIn(file)
	return b != nil && b.ID == c.Rec.ID
}

func (c *AccountCopy) Newer(file []byte, at time.Time) bool {
	b := backupIn(file)
	switch {
	case b == nil || b.ID != c.Rec.ID:
		return false
	case b.Run == "" && b.Num == 0:
		return at.After(c.Saved)
	}
	return b.Run != "" && b.Run == c.run || b.Num >= c.Rec.Num
}

// UserView is the page's view of the account (/api/user).
type UserView struct {
	User    string // "" when this wallet has no account
	TwoStep bool   // two-step sign-in is on (watchtower/twostep.go)
	BackupView
}

// GoByUser: an account's wallet goes by the username, also one that had a name
// of its own before it was made into an account. Only what it's called: its
// ids at the exchanges, keys and vaults stay the same.
func (w *Wallet) GoByUser() {
	w.Mu.Lock()
	defer w.Mu.Unlock()
	if b := w.KeptCopy; b != nil && b.User != "" {
		for _, e := range w.allHeld() {
			e.Name = b.User
		}
	}
}

// AccountUser is the wallet's account, if it has one.
func (w *Wallet) AccountUser() string {
	w.Mu.Lock()
	defer w.Mu.Unlock()
	if b := w.KeptCopy; b != nil {
		return b.User
	}
	return ""
}

// AcctSession is the account, session and watchtower (w.mu not held).
func (w *Wallet) AcctSession() (user, session, url string, key []byte, err error) {
	w.Mu.Lock()
	defer w.Mu.Unlock()
	b := w.KeptCopy
	if b == nil || b.User == "" {
		return "", "", "", nil, basics.UserErr("This wallet has no account.")
	}
	return b.User, b.Key.Token, b.URL, b.Key.Enc, nil
}

// AccountChange changes the password (newPassword != ""), or makes a new
// recovery code (newPassword == ""), which it answers. Either needs the
// current password.
func (w *Wallet) AccountChange(password, newPassword string) (string, error) {
	user, session, url, key, err := w.AcctSession()
	if err != nil {
		return "", err
	}
	pk, err := PasswordKeys(user, password)
	if err != nil {
		return "", err
	}
	req := talk.AcctChangeReq{User: user, Session: session, Auth: pk.Auth}
	code := ""
	if newPassword != "" {
		if newPassword == password {
			return "", basics.UserErr("That's the password already in use.")
		}
		nk, err := PasswordKeys(user, newPassword)
		if err != nil {
			return "", err
		}
		if req.NewWrapP, err = nk.lockKey(user, key); err != nil {
			return "", err
		}
		req.NewAuth = nk.Auth
	} else {
		code = newRecoveryCode()
		rk, _ := recoveryKeys(user, code)
		if req.NewWrapR, err = rk.lockKey(user, key); err != nil {
			return "", err
		}
		req.NewRec = rk.Auth
	}
	return code, BackupCall(url, "/v1/account/change", req, nil)
}

// outErr is the server's clear word that it isn't. Anything else (no answer, a
// web server's error page while Castlekeep restarts, too many requests)
// doesn't say so, and nobody is signed out for it.
type outErr struct{ error }

func (e outErr) Unwrap() error { return e.error }

func SignedOut(err error) bool {
	var o outErr
	return errors.As(err, &o)
}

// AccountGone: the server knows no such account any more.
func AccountGone(err error) bool {
	return basics.Refused(err) && strings.Contains(err.Error(), "There's no account called")
}

// AccountStillHere asks whether this is still the signed-in device. If not,
// the error (an outErr) says where the account is signed in now.
func (w *Wallet) AccountStillHere() error {
	user, session, url, _, err := w.AcctSession()
	if err != nil {
		return err
	}
	var r talk.AcctSessionResp
	if err := BackupCall(url, "/v1/account/session", talk.AcctSessionReq{User: user, Session: session}, &r); err != nil {
		return err
	}
	if r.OK {
		w.noteTwoStep(r.TwoStep)
		return nil
	}
	if r.Elsewhere == "" {
		return outErr{basics.UserErr(talk.NotIn, user)}
	}
	return outErr{basics.UserErr("%s was signed in on another device (%s, since %s), so this page stopped. Sign in again to use it here; that signs the other device out.", user, r.Elsewhere, r.Since)}
}

// AccountSignOut sends the newest copy of the wallet, then ends the session.
// The browser then removes the wallet from its storage.
func (w *Wallet) AccountSignOut() error {
	user, session, url, _, err := w.AcctSession()
	if err != nil {
		return err
	}
	w.Mu.Lock()
	b := w.KeptCopy
	w.Keep()
	data := w.LastSaved
	b.paused = true // the sender stops; the last copy goes from here
	b.line.Lock()
	b.turn++ // an older one that is still waiting isn't sent after it
	w.Mu.Unlock()
	if data != nil {
		err = b.put(data, false)
	}
	b.line.Unlock()
	goOn := func() {
		w.Mu.Lock()
		defer w.Mu.Unlock()
		if b.err == "" {
			b.paused = false
		}
		b.data = w.LastSaved
		w.backupKick()
	}
	if err != nil {
		goOn()
		return basics.UserErr("The newest copy of your wallet couldn't be sent, so you're still signed in (%v). Try again in a moment.", err)
	}
	if err := BackupCall(url, "/v1/account/signout", talk.AcctSignOutReq{User: user, Session: session}, nil); err != nil {
		goOn()
		return err
	}
	return nil
}

// AccountDelete deletes the wallet's account and the copy of the wallet the
// watchtower keeps under it. The wallet itself carries on without an account:
// its keys, coins and vaults are only on this device from then on.
func (w *Wallet) AccountDelete(password, code string) error {
	user, session, url, _, err := w.AcctSession()
	if err != nil {
		return err
	}
	pk, err := PasswordKeys(user, password)
	if err != nil {
		return basics.UserErr("That isn't your password.")
	}
	w.Mu.Lock()
	b := w.KeptCopy
	w.Mu.Unlock()
	b.line.Lock() // no copy is on its way while it's deleted
	err = BackupCall(url, "/v1/account/delete", talk.AcctDeleteReq{User: user, Session: session, Auth: pk.Auth, Code: code}, nil)
	b.line.Unlock()
	if err != nil {
		if strings.Contains(err.Error(), "no account called") { // a lost answer: it's deleted
			err = nil
		} else {
			return err
		}
	}
	w.Mu.Lock()
	defer w.Mu.Unlock()
	if w.KeptCopy == b {
		w.KeptCopy, w.Paid.On = nil, false // (its card went with the account)
		w.Keep()
	}
	return nil
}

// NothingOpen refuses while there's a vault to look after or a trade to
// finish at any exchange: removing the wallet then would lose the coins in it.
func (w *Wallet) NothingOpen() error {
	w.Mu.Lock()
	defer w.Mu.Unlock()
	for _, e := range w.allHeld() {
		for id, wc := range e.Chains {
			for _, v := range wc.Vaults() {
				if v.Closed == "" || !v.over() {
					return basics.UserErr("Your %s vault still has coins in it or on their way out. Settle it first and wait until it says Closed, or keep the wallet.", nodes.ChainName(id))
				}
			}
		}
		for id, we := range e.EVM {
			if v := we.Vault; v != nil && v.Closed == "" {
				return basics.UserErr("Your %s vault is still open. Settle it first and wait until it says Closed, or keep the wallet.", nodes.ChainName(id))
			}
		}
		if e.SwapOpen != nil || len(e.Asked) > 0 {
			return basics.UserErr("A trade isn't finished yet. Try again in a moment.")
		}
	}
	return nil
}

// UserAPI is the page's /api/user: GET for the account, POST to change the
// password ({"op": "password", "password", "new"}), make a new recovery
// code ({"op": "recovery", "password"}, answers "code"), or set up two-step
// sign-in: "twostep-new" answers "setup" (TwoStepSetup), "twostep-on" takes
// "password" and "code", "twostep-off" "password".
func UserAPI(w *Wallet) http.HandlerFunc {
	return func(rw http.ResponseWriter, r *http.Request) {
		out := map[string]any{}
		if r.Method == http.MethodPost {
			var req struct{ Op, Password, New, Code string }
			json.NewDecoder(r.Body).Decode(&req)
			var err error
			switch req.Op {
			case "password":
				if req.New == "" {
					err = basics.UserErr("Type the new password.")
				} else {
					_, err = w.AccountChange(req.Password, req.New)
				}
			case "recovery":
				var code string
				if code, err = w.AccountChange(req.Password, ""); err == nil {
					out["code"] = code
				}
			case "twostep-new":
				var s TwoStepSetup
				if s, err = w.TwoStepStart(); err == nil {
					out["setup"] = s
				}
			case "twostep-on":
				err = w.TwoStepOn(req.Password, req.Code)
			case "twostep-off":
				err = w.TwoStepOff(req.Password)
			default:
				err = basics.UserErr("Unknown account action.")
			}
			if err != nil {
				msg := err.Error()
				if !errors.Is(err, basics.ErrUser) {
					msg = "Something went wrong: " + msg
				}
				out["error"] = msg
			}
		}
		out["user"] = UserView{User: w.AccountUser(), TwoStep: w.TwoStepIsOn(), BackupView: w.Backup()}
		door.WriteJSON(rw, out)
	}
}
