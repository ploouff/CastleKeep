package main

// Accounts for the browser wallet: a username and a password instead of a
// wallet that lives only in one browser. The server's watchtower keeps the
// wallet, locked, and the page signs in to get it back on any device.
//
// What is where:
//
//	wallet key K      random, made at sign-up; locks every copy of the wallet
//	                  (AES-256-GCM, the same as watchtower_backup.go's backups)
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
// account's backup, backupRec). A page whose session was replaced finds out
// within acctCheckEvery and stops, so two copies of the same wallet never
// trade at once. Signing out sends the newest copy, ends the session and
// removes the wallet from that browser.
//
// After acctFailsFree wrong passwords (or recovery codes) in a row the
// account waits a minute before the next try, then two, four... up to an hour.
//
// The wallet program on a computer (go run . wallet) keeps working as
// before, with its file on that computer. Test networks only. Not audited.

import (
	http "castlekeep-console/nethttp"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base32"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"golang.org/x/crypto/scrypt"
)

const (
	acctMinPassword = backupMinPassword // characters
	acctFailsFree   = 5                 // wrong tries in a row before the account waits
	acctLockMax     = time.Hour
	acctUserMin     = 3
	acctUserMax     = 24
)

// acctCheckEvery is how often a signed-in page asks whether it is still the
// signed-in device (app_browser_js.go). A variable for the tests.
var acctCheckEvery = 20 * time.Second

// ------------------------------------------------------------------ names and keys

// acctUser checks a username and answers its key: the lower-case form, so
// "Sam" and "sam" are the same account.
func acctUser(user string) (string, error) {
	user = strings.TrimSpace(user)
	if n := len(user); n < acctUserMin || n > acctUserMax || !validName(user) {
		return "", userErr("A username has %d to %d letters, digits, - or _.", acctUserMin, acctUserMax)
	}
	return strings.ToLower(user), nil
}

// acctKeys is what a password or a recovery code gives: the auth value the
// watchtower checks (hex) and the key that locks the wallet key.
type acctKeys struct {
	Auth string
	wrap []byte
}

func macOf(k []byte, label string) []byte {
	h := hmac.New(sha256.New, k)
	h.Write([]byte(label))
	return h.Sum(nil)
}

// passwordKeys stretches a password (about a tenth of a second here, a
// second or two in a browser).
func passwordKeys(user, password string) (acctKeys, error) {
	key, err := acctUser(user)
	if err != nil {
		return acctKeys{}, err
	}
	if len([]rune(password)) < acctMinPassword {
		return acctKeys{}, userErr("Use a password of at least %d characters, for example four random words.", acctMinPassword)
	}
	k, err := scrypt.Key([]byte(password), []byte("castlekeep-account-1:"+key), sealN, sealR, sealP, 32)
	if err != nil {
		return acctKeys{}, err
	}
	return acctKeys{Auth: hex.EncodeToString(macOf(k, "auth")), wrap: macOf(k, "wrap")}, nil
}

// The recovery code: 100 random bits as 20 letters and digits in fives.
var codeEnc = base32.StdEncoding.WithPadding(base32.NoPadding)

func newRecoveryCode() string {
	b := make([]byte, 13)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	s := codeEnc.EncodeToString(b)[:20]
	return s[:5] + "-" + s[5:10] + "-" + s[10:15] + "-" + s[15:]
}

// recoveryKeys reads a recovery code as typed: any case, with or without
// dashes and spaces. It is random enough not to need stretching.
func recoveryKeys(user, code string) (acctKeys, error) {
	key, err := acctUser(user)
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
		return acctKeys{}, userErr("A recovery code has 20 letters and digits, like ABCDE-FGH23-JKLMN-PQRS4.")
	}
	k := macOf([]byte(c), "castlekeep-recovery-1:"+key)
	return acctKeys{Auth: hex.EncodeToString(macOf(k, "auth")), wrap: macOf(k, "wrap")}, nil
}

func (k acctKeys) gcm() (cipher.AEAD, error) {
	block, err := aes.NewCipher(k.wrap)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}

// lockKey locks the wallet key: nonce, then the sealed key.
func (k acctKeys) lockKey(user string, key []byte) ([]byte, error) {
	g, err := k.gcm()
	if err != nil {
		return nil, err
	}
	nonce := make([]byte, g.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return nil, err
	}
	return g.Seal(nonce, nonce, key, []byte("castlekeep-account:"+strings.ToLower(user))), nil
}

func (k acctKeys) unlockKey(user string, locked []byte) ([]byte, error) {
	g, err := k.gcm()
	if err != nil {
		return nil, err
	}
	if len(locked) < g.NonceSize() {
		return nil, errWrongPassword
	}
	key, err := g.Open(nil, locked[:g.NonceSize()], locked[g.NonceSize():], []byte("castlekeep-account:"+strings.ToLower(user)))
	if err != nil || len(key) != 32 {
		return nil, errWrongPassword
	}
	return key, nil
}

// ------------------------------------------------------------------ messages

type AcctCheckReq struct{ User string }
type AcctCheckResp struct{ Free bool }

type AcctNewReq struct {
	User         string
	Auth, Rec    string // from the password and from the recovery code
	WrapP, WrapR []byte // the wallet key, locked with each
	Backup       string // the id its copies are kept under (64 hex digits, chosen by the wallet)
	Seq          int64  // the first copy of the wallet: its number (UnixMilli) and the copy
	Nonce, Data  []byte
	Device       string // a few words about the device, for "signed in elsewhere"
}
type AcctNewResp struct{ Session string }

// AcctSignInReq signs in with the password's Auth, or the recovery code's
// (Rec). With two-step sign-in on, the password needs Code too (watchtower_twostep.go).
type AcctSignInReq struct {
	User, Auth, Rec, Device string
	Code                    string `json:",omitempty"`
}
type AcctSignInResp struct {
	User             string // as typed at sign-up
	Session, Backup  string
	Wrap             []byte // the wallet key, locked with what was signed in with
	Copy             BackupGetResp
	Elsewhere, Since string `json:",omitempty"` // the device this signed out, and since when it was signed in
	TwoStep          bool   `json:",omitempty"` // two-step sign-in is on
	TwoStepOff       bool   `json:",omitempty"` // the recovery code turned it off
}
type AcctSessionReq struct{ User, Session string }
type AcctSessionResp struct {
	OK               bool
	Elsewhere, Since string `json:",omitempty"` // the device signed in now, for the one it signed out ("" = nowhere, or it doesn't say)
	TwoStep          bool   `json:",omitempty"`
}

// AcctChangeReq changes the password and/or the recovery code. It needs the
// session and the current password's Auth, or the recovery code's (Rec).
type AcctChangeReq struct {
	User, Session, Auth, Rec string
	NewAuth                  string `json:",omitempty"`
	NewWrapP                 []byte `json:",omitempty"`
	NewRec                   string `json:",omitempty"`
	NewWrapR                 []byte `json:",omitempty"`
}
type AcctSignOutReq struct{ User, Session string }

// AcctDeleteReq deletes the account and the watchtower's copy of its wallet.
// It needs what signing in needs, from the signed-in device.
type AcctDeleteReq struct {
	User, Session, Auth string
	Code                string `json:",omitempty"` // two-step sign-in's
}

// ------------------------------------------------------------------ the watchtower's side

// accountRec is one account the watchtower keeps (saved in its file).
type accountRec struct {
	User              string // as typed at sign-up
	AuthHash, RecHash string
	WrapP, WrapR      []byte
	Backup            string   // the backup id its wallet is kept under (t.backups)
	Session           string   `json:",omitempty"` // SHA-256 of the signed-in device's session token
	Device, Since     string   `json:",omitempty"`
	Before            []string `json:",omitempty"` // the hashes of the sessions before it, newest first (wasIn)
	Created           string
	Fails             int    `json:",omitempty"` // wrong tries in a row
	Wait              int64  `json:",omitempty"` // no tries before this (Unix seconds)
	TwoStep           []byte `json:",omitempty"` // two-step sign-in's key (watchtower_twostep.go); nil = off
	TwoStepLast       int64  `json:",omitempty"` // the time step of the last code used

	Card *PayCard `json:",omitempty"` // what friends pay it with (wallet_friends.go); nil = not by username

	Notes   []PayNote `json:",omitempty"` // who paid it, until its wallet collects them (wallet_requests.go)
	NoteSeq int64     `json:",omitempty"`

	touched bool // asked for since the last save (Tower.record)
}

// same: b says what a says. Quick, for the watchtower's save, which asks it
// about every account (TestSameRecords checks that no field is left out).
func (a *accountRec) same(b *accountRec) bool {
	return a.User == b.User && a.AuthHash == b.AuthHash && a.RecHash == b.RecHash && a.Backup == b.Backup &&
		a.Session == b.Session && a.Device == b.Device && a.Since == b.Since && a.Created == b.Created &&
		a.Fails == b.Fails && a.Wait == b.Wait && a.TwoStepLast == b.TwoStepLast && a.NoteSeq == b.NoteSeq && a.Card == b.Card &&
		sameSlice(a.WrapP, b.WrapP) && sameSlice(a.WrapR, b.WrapR) && sameSlice(a.TwoStep, b.TwoStep) && sameSlice(a.Notes, b.Notes) && sameSlice(a.Before, b.Before)
}

// sameSlice: a and b are the same piece of memory.
func sameSlice[T any](a, b []T) bool {
	return len(a) == len(b) && (len(a) == 0 || &a[0] == &b[0])
}

// accountOf finds an account (t.mu held).
func (t *Tower) accountOf(user string) (*accountRec, string, error) {
	key, err := acctUser(user)
	if err != nil {
		return nil, "", err
	}
	a := t.accounts[key]
	if a == nil {
		return nil, key, userErr("There's no account called %s on this server. Check the spelling, or create one.", strings.TrimSpace(user))
	}
	a.touched = true
	return a, key, nil
}

// sessionOK checks a session token against the account's (t.mu held).
func (a *accountRec) sessionOK(session string) bool {
	return a.Session != "" && len(session) == 64 && subtle.ConstantTimeCompare([]byte(a.Session), []byte(tokenHash(session))) == 1
}

// beforeKeep is how many signed-out sessions an account remembers.
const beforeKeep = 5

// signedOff ends the session, and remembers it (t.mu held).
func (a *accountRec) signedOff() {
	if a.Session != "" {
		a.Before = append([]string{a.Session}, a.Before[:min(len(a.Before), beforeKeep-1)]...)
	}
	a.Session, a.Device, a.Since = "", "", ""
}

// wasIn: this session was signed in here not long ago. Only such a one is told
// where the account is signed in now: anyone can make one up and ask.
func (a *accountRec) wasIn(session string) bool {
	h := tokenHash(session)
	for _, b := range a.Before {
		if len(session) == 64 && subtle.ConstantTimeCompare([]byte(b), []byte(h)) == 1 {
			return true
		}
	}
	return false
}

// notIn is what a session that isn't signed in is told.
const notIn = "This page isn't signed in to %s any more. Sign in again to use it here."

// elsewhere is the "signed in on another device" message.
func (a *accountRec) elsewhere(session string) error {
	if !a.wasIn(session) {
		return userErr(notIn, a.User)
	}
	if a.Session == "" {
		return userErr("You signed out of %s. Sign in again to use it here.", a.User)
	}
	return userErr("%s was signed in on another device (%s, since %s), so this page stopped. Sign in again to use it here; that signs the other device out.", a.User, a.Device, a.Since)
}

// tryAuth checks a password's or recovery code's auth value, counting wrong
// tries (t.mu held). Exactly one of auth and rec is used.
func (t *Tower) tryAuth(a *accountRec, auth, rec string) error {
	if err := a.waitErr(); err != nil {
		return err
	}
	want, got, what := a.AuthHash, auth, "password"
	if rec != "" {
		want, got, what = a.RecHash, rec, "recovery code"
	}
	if authOK(want, got) {
		if a.Fails != 0 {
			a.Fails, a.Wait = 0, 0
			t.save()
		}
		return nil
	}
	return t.wrongTry(a, what, "")
}

// waitErr: the account is waiting after wrong tries.
func (a *accountRec) waitErr() error {
	if wait := time.Until(time.Unix(a.Wait, 0)); wait > 0 {
		return odd(oddWaiting, a.User, limitErr(fmt.Sprintf("Too many wrong tries for %s: wait %s before the next one.", a.User, waitText(wait))))
	}
	return nil
}

// authOK checks an auth value against the hash kept.
func authOK(hash, got string) bool {
	return len(got) == 64 && subtle.ConstantTimeCompare([]byte(hash), []byte(tokenHash(got))) == 1
}

// wrongTry counts a wrong try (t.mu held) and answers what to tell the user.
func (t *Tower) wrongTry(a *accountRec, what, more string) error {
	now := time.Now()
	a.Fails++
	msg := fmt.Sprintf("Wrong %s for %s.%s", what, a.User, more)
	if a.Fails >= acctFailsFree {
		wait := min(time.Minute<<min(a.Fails-acctFailsFree, 6), acctLockMax)
		a.Wait = now.Add(wait).Unix()
		msg += fmt.Sprintf(" That's %d wrong tries in a row, so the next one has to wait %s.", a.Fails, waitText(wait))
	} else if left := acctFailsFree - a.Fails; left <= 2 {
		msg += fmt.Sprintf(" %d more wrong and the account waits a minute between tries.", left)
	}
	t.save()
	kind := map[string]string{"password": oddPassword, "recovery code": oddRecovery}[what] // app_odd.go
	if kind == "" {
		kind = oddCode
	}
	return odd(kind, a.User, userErr("%s", msg))
}

func waitText(d time.Duration) string {
	if m := int(d.Round(time.Minute) / time.Minute); m > 1 {
		return fmt.Sprintf("%d minutes", m)
	}
	return "a minute"
}

func deviceText(d string) string {
	d = strings.Map(func(r rune) rune {
		if r < ' ' || r == 0x7f {
			return -1
		}
		return r
	}, strings.TrimSpace(d))
	if len(d) > 60 {
		d = d[:60]
	}
	if d == "" {
		d = "another browser"
	}
	return d
}

// signIn gives an account a new session (t.mu held).
func (t *Tower) signIn(a *accountRec, device string) (session, was, since string) {
	if a.Session != "" {
		was, since = a.Device, a.Since
	}
	a.signedOff()
	session = newToken() + newToken()[:16] // 64 hex characters, like a backup token
	a.Session, a.Device, a.Since = tokenHash(session), deviceText(device), time.Now().UTC().Format("2 Jan 15:04 UTC")
	if b := t.backupOf(a); b != nil {
		b.TokenHash = a.Session // only this device may send copies now
	}
	return
}

func (t *Tower) acctCheck(r AcctCheckReq) (AcctCheckResp, error) {
	key, err := acctUser(r.User)
	if err != nil {
		return AcctCheckResp{}, err
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	return AcctCheckResp{Free: t.accounts[key] == nil}, nil
}

func (t *Tower) acctNew(from string, r AcctNewReq) (AcctNewResp, error) {
	key, err := acctUser(r.User)
	if err != nil {
		return AcctNewResp{}, err
	}
	switch {
	case len(r.Auth) != 64 || len(r.Rec) != 64 || r.Auth == r.Rec:
		return AcctNewResp{}, userErr("Bad sign-up values.")
	case len(r.WrapP) < 40 || len(r.WrapP) > 100 || len(r.WrapR) < 40 || len(r.WrapR) > 100:
		return AcctNewResp{}, userErr("Bad locked keys.")
	case !backupIDOK(r.Backup, r.Auth):
		return AcctNewResp{}, userErr("Bad backup id.")
	case len(r.Data) == 0 || len(r.Data) > backupMax:
		return AcctNewResp{}, userErr("A wallet must be between 1 byte and %s.", sizeText(backupMax))
	case len(r.Nonce) > nonceMost:
		return AcctNewResp{}, userErr("Bad locked wallet.")
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.accounts[key] != nil {
		return AcctNewResp{}, userErr("The username %s is taken. Pick another.", strings.TrimSpace(r.User))
	}
	if t.backups[r.Backup] != nil {
		return AcctNewResp{}, userErr("That backup id is in use. Try again.")
	}
	if t.shared && t.guard != nil {
		if err := t.guard.newAddress(from, len(t.accounts), "account"); err != nil {
			return AcctNewResp{}, err
		}
	}
	if err := t.backupRoom(nil, len(r.Data)); err != nil {
		return AcctNewResp{}, err
	}
	if t.accounts == nil {
		t.accounts = map[string]*accountRec{}
	}
	if t.backups == nil {
		t.backups = map[string]*backupRec{}
	}
	id := r.Backup
	a := &accountRec{User: strings.TrimSpace(r.User), AuthHash: tokenHash(r.Auth), RecHash: tokenHash(r.Rec), WrapP: r.WrapP, WrapR: r.WrapR,
		Backup: id, Created: time.Now().UTC().Format("2006-01-02 15:04")}
	t.backups[id] = &backupRec{Seq: r.Seq, Nonce: r.Nonce, Data: r.Data, At: a.Created, touched: true}
	a.touched = true
	t.accounts[key] = a
	session, _, _ := t.signIn(a, r.Device)
	t.save()
	return AcctNewResp{Session: session}, nil
}

func (t *Tower) acctSignIn(r AcctSignInReq) (AcctSignInResp, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	a, _, err := t.accountOf(r.User)
	if err != nil {
		return AcctSignInResp{}, odd(oddNoUser, "", err)
	}
	off, err := t.signInAuth(a, r) // watchtower_twostep.go
	if err != nil {
		return AcctSignInResp{}, err
	}
	b := t.backupOf(a)
	if b == nil {
		return AcctSignInResp{}, userErr("The server has lost this account's wallet. Ask its operator.")
	}
	session, was, since := t.signIn(a, r.Device)
	t.save()
	wrap := a.WrapP
	if r.Rec != "" {
		wrap = a.WrapR
	}
	return AcctSignInResp{User: a.User, Session: session, Backup: a.Backup, Wrap: wrap, Elsewhere: was, Since: since,
		TwoStep: a.TwoStep != nil, TwoStepOff: off,
		Copy: BackupGetResp{Seq: b.Seq, PrevSeq: b.PrevSeq, Nonce: b.Nonce, Data: b.Data, PrevNonce: b.PrevNonce, PrevData: b.PrevData}}, nil
}

func (t *Tower) acctSession(r AcctSessionReq) (AcctSessionResp, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	a, _, err := t.accountOf(r.User)
	if err != nil {
		return AcctSessionResp{}, err
	}
	if a.sessionOK(r.Session) {
		return AcctSessionResp{OK: true, TwoStep: a.TwoStep != nil}, nil
	}
	if !a.wasIn(r.Session) {
		return AcctSessionResp{}, nil
	}
	return AcctSessionResp{Elsewhere: a.Device, Since: a.Since}, nil
}

func (t *Tower) acctChange(r AcctChangeReq) (empty, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	a, _, err := t.accountOf(r.User)
	if err != nil {
		return empty{}, err
	}
	if !a.sessionOK(r.Session) {
		return empty{}, a.elsewhere(r.Session)
	}
	if r.Rec != "" {
		r.Auth = ""
	}
	if err := t.tryAuth(a, r.Auth, r.Rec); err != nil {
		return empty{}, err
	}
	if r.NewAuth != "" {
		if len(r.NewAuth) != 64 || len(r.NewWrapP) < 40 || len(r.NewWrapP) > 100 {
			return empty{}, userErr("Bad new password values.")
		}
		a.AuthHash, a.WrapP = tokenHash(r.NewAuth), r.NewWrapP
	}
	if r.NewRec != "" {
		if len(r.NewRec) != 64 || len(r.NewWrapR) < 40 || len(r.NewWrapR) > 100 {
			return empty{}, userErr("Bad new recovery code values.")
		}
		a.RecHash, a.WrapR = tokenHash(r.NewRec), r.NewWrapR
	}
	t.save()
	return empty{}, nil
}

func (t *Tower) acctSignOut(r AcctSignOutReq) (empty, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	a, _, err := t.accountOf(r.User)
	if err != nil {
		return empty{}, err
	}
	if !a.sessionOK(r.Session) {
		return empty{}, nil // already signed out here
	}
	a.signedOff()
	if b := t.backupOf(a); b != nil {
		b.TokenHash = tokenHash(newToken()) // nobody may send copies until the next sign-in
	}
	t.save()
	return empty{}, nil
}

func (t *Tower) acctDelete(r AcctDeleteReq) (empty, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	a, key, err := t.accountOf(r.User)
	if err != nil {
		return empty{}, err
	}
	if !a.sessionOK(r.Session) {
		return empty{}, a.elsewhere(r.Session)
	}
	if _, err := t.signInAuth(a, AcctSignInReq{Auth: r.Auth, Code: r.Code}); err != nil {
		return empty{}, err
	}
	delete(t.backups, a.Backup)
	delete(t.accounts, key)
	t.save()
	return empty{}, nil
}

// ------------------------------------------------------------------ the operator's page

// TowerAccountView is one account on the watchtower's page (tower.html).
type TowerAccountView struct {
	User      string
	Created   string // UTC
	LastCopy  string `json:",omitempty"` // when the newest copy of its wallet arrived (UTC)
	Size      int    // bytes of the newest copy, locked
	SignedIn  bool
	Device    string `json:",omitempty"`
	Since     string `json:",omitempty"`
	Fails     int    `json:",omitempty"` // wrong tries in a row
	WaitUntil int64  `json:",omitempty"` // no tries before this (Unix seconds)
	TwoStep   bool   `json:",omitempty"` // two-step sign-in is on
}

// accountsView lists the accounts, newest copy first (t.mu held).
func (t *Tower) accountsView() []TowerAccountView {
	out := []TowerAccountView{}
	for _, a := range t.accounts {
		v := TowerAccountView{User: a.User, Created: a.Created, SignedIn: a.Session != "", Device: a.Device, Since: a.Since, Fails: a.Fails, TwoStep: a.TwoStep != nil}
		if a.Wait > time.Now().Unix() {
			v.WaitUntil = a.Wait
		}
		if b := t.backupOf(a); b != nil {
			v.LastCopy, v.Size = b.At, len(b.Data)
		}
		out = append(out, v)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].LastCopy != out[j].LastCopy {
			return out[i].LastCopy > out[j].LastCopy
		}
		return strings.ToLower(out[i].User) < strings.ToLower(out[j].User)
	})
	return out
}

// TowerAccountReq is the operator's: "unlock" lets an account that's waiting
// after wrong tries be tried again at once; "delete" removes the account and
// the server's copy of its wallet (the username is free again). The wallet
// stays in the browser it's signed in on, but nobody can sign in to it any
// more. "twostep-off" turns two-step sign-in off (a friend lost their phone
// and their recovery code).
type TowerAccountReq struct{ User, Op string }

func (t *Tower) accountAdmin(r TowerAccountReq) (empty, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	a, key, err := t.accountOf(r.User)
	if err != nil {
		return empty{}, err
	}
	switch r.Op {
	case "unlock":
		a.Fails, a.Wait = 0, 0
	case "twostep-off":
		a.TwoStep, a.TwoStepLast = nil, 0
	case "delete":
		delete(t.backups, a.Backup)
		delete(t.accounts, key)
	default:
		return empty{}, userErr("Unknown action.")
	}
	t.save()
	return empty{}, nil
}

// backupOf is an account's wallet (t.mu held).
func (t *Tower) backupOf(a *accountRec) *backupRec {
	b := t.backups[a.Backup]
	if b != nil {
		b.touched = true
	}
	return b
}

// accountFor is the account a backup id belongs to, if any (t.mu held).
func (t *Tower) accountFor(id string) *accountRec {
	for _, a := range t.accounts {
		if a.Backup == id {
			return a
		}
	}
	return nil
}

// accountHandlers adds the account endpoints to the watchtower's mux.
func (t *Tower) accountHandlers(m *http.ServeMux) {
	m.Handle("/v1/account/check", handle(t.acctCheck))
	m.HandleFunc("/v1/account/new", func(w http.ResponseWriter, r *http.Request) {
		from := addrOf(r)
		handle(func(req AcctNewReq) (AcctNewResp, error) { return t.acctNew(from, req) })(w, r)
	})
	m.Handle("/v1/account/signin", handle(t.acctSignIn))
	m.Handle("/v1/account/session", handle(t.acctSession))
	m.Handle("/v1/account/change", handle(t.acctChange))
	m.Handle("/v1/account/signout", handle(t.acctSignOut))
	m.Handle("/v1/account/delete", handle(t.acctDelete))
	m.Handle("/v1/account/twostep", handle(t.acctTwoStep)) // watchtower_twostep.go
	m.Handle("/v1/account/card", handle(t.acctCard))       // wallet_friends.go
	m.Handle("/v1/account/find", handle(t.acctFind))
	m.Handle("/v1/account/paid", handle(t.acctPaid)) // wallet_requests.go
	m.Handle("/v1/account/inbox", handle(t.acctInbox))
}

// ------------------------------------------------------------------ the wallet's side

// AccountNameFree asks the watchtower whether a username is free.
func AccountNameFree(towerURL, user string) (bool, error) {
	if _, err := acctUser(user); err != nil {
		return false, err
	}
	var r AcctCheckResp
	err := backupCall(towerURL, "/v1/account/check", AcctCheckReq{user}, &r)
	return r.Free, err
}

// AccountSignUp makes an account for this wallet (one that has none yet) on
// the watchtower at towerURL and sends the first copy. It answers the
// recovery code, to show once. A backup on the server without an account
// (watchtower_backup.go) is replaced: once the account is made, the account's
// copies take over and the old backup is deleted.
func (w *Wallet) AccountSignUp(towerURL, user, password, device string) (string, error) {
	pk, err := passwordKeys(user, password)
	if err != nil {
		return "", err
	}
	code := newRecoveryCode()
	rk, err := recoveryKeys(user, code)
	if err != nil {
		return "", err
	}
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		return "", err
	}
	wrapP, err := pk.lockKey(user, key)
	if err != nil {
		return "", err
	}
	wrapR, err := rk.lockKey(user, key)
	if err != nil {
		return "", err
	}
	w.mu.Lock()
	old := w.backup
	if old != nil && old.user != "" {
		w.mu.Unlock()
		return "", userErr("This wallet already belongs to the account %s.", old.user)
	}
	name := strings.TrimSpace(user)
	// The first copy holds the account setting, with the session filled in
	// once the watchtower answers; the wallet's own file gets it then too.
	b := &wBackup{url: towerURL, name: name, user: name, key: &backupKey{enc: key, ID: newToken() + newToken()[:16]}, run: newRun()}
	rec := w.record()
	w.mu.Unlock()
	rec.Backup = b.record()
	data, err := json.MarshalIndent(rec, "", " ")
	if err != nil {
		return "", err
	}
	now := backupClock()
	nonce, locked, err := b.key.lock(backupPayload{"wallet-backup", name, now.UTC().Format(time.RFC3339), data})
	if err != nil {
		return "", err
	}
	var r AcctNewResp
	if err := backupCall(towerURL, "/v1/account/new", AcctNewReq{User: name, Auth: pk.Auth, Rec: rk.Auth, WrapP: wrapP, WrapR: wrapR,
		Backup: b.key.ID, Seq: now.UnixMilli(), Nonce: nonce, Data: locked, Device: device}, &r); err != nil {
		return "", err
	}
	b.key.Token, b.last = r.Session, time.Now()
	b.known.Store(now.UnixMilli())
	w.mu.Lock()
	w.backup = b
	w.save() // a copy with the real id and session follows by itself
	w.mu.Unlock()
	if old != nil && old.key != nil {
		// Best effort: if the watchtower can't be reached, the old copy just stays there, unused.
		backupCall(old.url, "/v1/backup/delete", BackupDelReq{old.key.ID, old.key.Token}, nil)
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
	rec        wBackupRec
	run        string // where that copy came from
}

// AccountSignIn signs in with the password and fetches the wallet.
func AccountSignIn(towerURL, user, password, device string) (*AccountCopy, error) {
	return AccountSignInCode(towerURL, user, password, "", device)
}

// AccountSignInCode is AccountSignIn with a code from an authenticator app,
// for an account with two-step sign-in on (watchtower_twostep.go).
func AccountSignInCode(towerURL, user, password, code, device string) (*AccountCopy, error) {
	pk, err := passwordKeys(user, password)
	if err != nil {
		return nil, err
	}
	return acctFetch(towerURL, user, AcctSignInReq{User: user, Auth: pk.Auth, Code: code, Device: device}, pk)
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
	pk, err := passwordKeys(user, newPassword)
	if err != nil {
		return nil, err
	}
	c, err := acctFetch(towerURL, user, AcctSignInReq{User: user, Rec: rk.Auth, Device: device}, rk)
	if err != nil {
		return nil, err
	}
	wrapP, err := pk.lockKey(user, c.rec.Key)
	if err != nil {
		return nil, err
	}
	c.NewCode = newRecoveryCode()
	nk, err := recoveryKeys(user, c.NewCode)
	if err != nil {
		return nil, err
	}
	wrapR, err := nk.lockKey(user, c.rec.Key)
	if err != nil {
		return nil, err
	}
	if err := backupCall(towerURL, "/v1/account/change", AcctChangeReq{User: user, Session: c.rec.Token, Rec: rk.Auth,
		NewAuth: pk.Auth, NewWrapP: wrapP, NewRec: nk.Auth, NewWrapR: wrapR}, nil); err != nil {
		return nil, userErr("The recovery code worked, but the new password couldn't be set: %v", err)
	}
	return c, nil
}

func acctFetch(towerURL, user string, req AcctSignInReq, k acctKeys) (*AccountCopy, error) {
	var r AcctSignInResp
	if err := backupCall(towerURL, "/v1/account/signin", req, &r); err != nil {
		return nil, err
	}
	key, err := k.unlockKey(user, r.Wrap)
	if err != nil {
		return nil, userErr("The server's copy of this account can't be opened with that. Ask the server's operator.")
	}
	bk := &backupKey{enc: key, ID: r.Backup}
	p, err := bk.unlock(r.Copy.Nonce, r.Copy.Data)
	if err != nil && len(r.Copy.PrevData) > 0 {
		p, err = bk.unlock(r.Copy.PrevNonce, r.Copy.PrevData)
	}
	if err != nil {
		return nil, userErr("The wallet the server keeps for this account can't be opened: %v", err)
	}
	c := &AccountCopy{User: r.User, Elsewhere: r.Elsewhere, Since: r.Since, TwoStepOff: r.TwoStepOff,
		rec: wBackupRec{URL: towerURL, Name: r.User, User: r.User, ID: r.Backup, Token: r.Session, Key: key, TwoStep: r.TwoStep, Num: r.Copy.Seq}}
	if b := backupIn(p.Wallet); b != nil {
		c.run = b.Run
	}
	c.Saved, _ = time.Parse(time.RFC3339, p.Saved)
	if c.File, err = c.WithSession(p.Wallet); err != nil {
		return nil, userErr("The server's copy doesn't hold a wallet file.")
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
	return withBackup(file, &c.rec)
}

// Is says whether a file kept on this device is this account's wallet, and
// Newer whether it's at least as new as the server's copy (changes that
// weren't sent before the page closed). The clocks of two devices needn't
// agree, so it goes by where the server's copy came from and which copy the
// file knew of; "at", when the file was saved, is only for files from before
// those were kept.
func (c *AccountCopy) Is(file []byte) bool {
	b := backupIn(file)
	return b != nil && b.ID == c.rec.ID
}

func (c *AccountCopy) Newer(file []byte, at time.Time) bool {
	b := backupIn(file)
	switch {
	case b == nil || b.ID != c.rec.ID:
		return false
	case b.Run == "" && b.Num == 0:
		return at.After(c.Saved)
	}
	return b.Run != "" && b.Run == c.run || b.Num >= c.rec.Num
}

// UserView is the page's view of the account (/api/user).
type UserView struct {
	User    string // "" when this wallet has no account
	TwoStep bool   // two-step sign-in is on (watchtower_twostep.go)
	BackupView
}

// goByUser: an account's wallet goes by the username, also one that had a name
// of its own before it was made into an account. Only what it's called: its
// ids at the exchanges, keys and vaults stay the same.
func (w *Wallet) goByUser() {
	w.mu.Lock()
	defer w.mu.Unlock()
	if b := w.backup; b != nil && b.user != "" {
		for _, e := range w.allHeld() {
			e.Name = b.user
		}
	}
}

// AccountUser is the wallet's account, if it has one.
func (w *Wallet) AccountUser() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	if b := w.backup; b != nil {
		return b.user
	}
	return ""
}

// acctSession is the account, session and watchtower (w.mu not held).
func (w *Wallet) acctSession() (user, session, url string, key []byte, err error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	b := w.backup
	if b == nil || b.user == "" {
		return "", "", "", nil, userErr("This wallet has no account.")
	}
	return b.user, b.key.Token, b.url, b.key.enc, nil
}

// AccountChange changes the password (newPassword != ""), or makes a new
// recovery code (newPassword == ""), which it answers. Either needs the
// current password.
func (w *Wallet) AccountChange(password, newPassword string) (string, error) {
	user, session, url, key, err := w.acctSession()
	if err != nil {
		return "", err
	}
	pk, err := passwordKeys(user, password)
	if err != nil {
		return "", err
	}
	req := AcctChangeReq{User: user, Session: session, Auth: pk.Auth}
	code := ""
	if newPassword != "" {
		if newPassword == password {
			return "", userErr("That's the password already in use.")
		}
		nk, err := passwordKeys(user, newPassword)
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
	return code, backupCall(url, "/v1/account/change", req, nil)
}

// outErr is the server's clear word that it isn't. Anything else (no answer, a
// web server's error page while Castlekeep restarts, too many requests)
// doesn't say so, and nobody is signed out for it.
type outErr struct{ error }

func (e outErr) Unwrap() error { return e.error }

func signedOut(err error) bool {
	var o outErr
	return errors.As(err, &o)
}

// accountGone: the server knows no such account any more.
func accountGone(err error) bool {
	return refused(err) && strings.Contains(err.Error(), "There's no account called")
}

// AccountStillHere asks whether this is still the signed-in device. If not,
// the error (an outErr) says where the account is signed in now.
func (w *Wallet) AccountStillHere() error {
	user, session, url, _, err := w.acctSession()
	if err != nil {
		return err
	}
	var r AcctSessionResp
	if err := backupCall(url, "/v1/account/session", AcctSessionReq{user, session}, &r); err != nil {
		return err
	}
	if r.OK {
		w.noteTwoStep(r.TwoStep)
		return nil
	}
	if r.Elsewhere == "" {
		return outErr{userErr(notIn, user)}
	}
	return outErr{userErr("%s was signed in on another device (%s, since %s), so this page stopped. Sign in again to use it here; that signs the other device out.", user, r.Elsewhere, r.Since)}
}

// AccountSignOut sends the newest copy of the wallet, then ends the session.
// The browser then removes the wallet from its storage.
func (w *Wallet) AccountSignOut() error {
	user, session, url, _, err := w.acctSession()
	if err != nil {
		return err
	}
	w.mu.Lock()
	b := w.backup
	w.save()
	data := w.lastSaved
	b.paused = true // the sender stops; the last copy goes from here
	b.line.Lock()
	b.turn++ // an older one that is still waiting isn't sent after it
	w.mu.Unlock()
	if data != nil {
		err = b.put(data, false)
	}
	b.line.Unlock()
	goOn := func() {
		w.mu.Lock()
		defer w.mu.Unlock()
		if b.err == "" {
			b.paused = false
		}
		b.data = w.lastSaved
		w.backupKick()
	}
	if err != nil {
		goOn()
		return userErr("The newest copy of your wallet couldn't be sent, so you're still signed in (%v). Try again in a moment.", err)
	}
	if err := backupCall(url, "/v1/account/signout", AcctSignOutReq{user, session}, nil); err != nil {
		goOn()
		return err
	}
	return nil
}

// AccountDelete deletes the wallet's account and the copy of the wallet the
// watchtower keeps under it. The wallet itself carries on without an account:
// its keys, coins and vaults are only on this device from then on.
func (w *Wallet) AccountDelete(password, code string) error {
	user, session, url, _, err := w.acctSession()
	if err != nil {
		return err
	}
	pk, err := passwordKeys(user, password)
	if err != nil {
		return userErr("That isn't your password.")
	}
	w.mu.Lock()
	b := w.backup
	w.mu.Unlock()
	b.line.Lock() // no copy is on its way while it's deleted
	err = backupCall(url, "/v1/account/delete", AcctDeleteReq{User: user, Session: session, Auth: pk.Auth, Code: code}, nil)
	b.line.Unlock()
	if err != nil {
		if strings.Contains(err.Error(), "no account called") { // a lost answer: it's deleted
			err = nil
		} else {
			return err
		}
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.backup == b {
		w.backup, w.paid.on = nil, false // (its card went with the account)
		w.save()
	}
	return nil
}

// nothingOpen refuses while there's a vault to look after or a trade to
// finish at any exchange: removing the wallet then would lose the coins in it.
func (w *Wallet) nothingOpen() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, e := range w.allHeld() {
		for id, wc := range e.chains {
			for _, v := range wc.vaults() {
				if v.closed == "" || !v.over() {
					return userErr("Your %s vault still has coins in it or on their way out. Settle it first and wait until it says Closed, or keep the wallet.", chainName(id))
				}
			}
		}
		for id, we := range e.evm {
			if v := we.vault; v != nil && v.closed == "" {
				return userErr("Your %s vault is still open. Settle it first and wait until it says Closed, or keep the wallet.", chainName(id))
			}
		}
		if e.swap != nil || len(e.asked) > 0 {
			return userErr("A trade isn't finished yet. Try again in a moment.")
		}
	}
	return nil
}

// userAPI is the page's /api/user: GET for the account, POST to change the
// password ({"op": "password", "password", "new"}), make a new recovery
// code ({"op": "recovery", "password"}, answers "code"), or set up two-step
// sign-in: "twostep-new" answers "setup" (TwoStepSetup), "twostep-on" takes
// "password" and "code", "twostep-off" "password".
func userAPI(w *Wallet) http.HandlerFunc {
	return func(rw http.ResponseWriter, r *http.Request) {
		out := map[string]any{}
		if r.Method == http.MethodPost {
			var req struct{ Op, Password, New, Code string }
			json.NewDecoder(r.Body).Decode(&req)
			var err error
			switch req.Op {
			case "password":
				if req.New == "" {
					err = userErr("Type the new password.")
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
				err = userErr("Unknown account action.")
			}
			if err != nil {
				msg := err.Error()
				if !errors.Is(err, errUser) {
					msg = "Something went wrong: " + msg
				}
				out["error"] = msg
			}
		}
		out["user"] = UserView{User: w.AccountUser(), TwoStep: w.TwoStepIsOn(), BackupView: w.Backup()}
		writeJSON(rw, out)
	}
}
