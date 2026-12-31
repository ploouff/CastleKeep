package watchtower

import (
	"fmt"
	"sort"
	"strings"
	"time"

	"castlekeep-console/basics"
	"castlekeep-console/door"
	http "castlekeep-console/nethttp"
	"castlekeep-console/talk"
)

const AcctFailsFree = 5 // wrong tries in a row before the account waits

// AccountRec is one account the watchtower keeps (saved in its file).
type AccountRec struct {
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
	TwoStep           []byte `json:",omitempty"` // two-step sign-in's key (watchtower/twostep.go); nil = off
	TwoStepLast       int64  `json:",omitempty"` // the time step of the last code used

	Card *talk.PayCard `json:",omitempty"` // what friends pay it with (wallet/friends.go); nil = not by username

	Notes   []talk.PayNote `json:",omitempty"` // who paid it, until its wallet collects them (wallet/requests.go)
	NoteSeq int64          `json:",omitempty"`

	touched bool // asked for since the last save (Tower.record)
}

// same: b says what a says. Quick, for the watchtower's save, which asks it
// about every account (TestSameRecords checks that no field is left out).
func (a *AccountRec) same(b *AccountRec) bool {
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
func (t *Tower) accountOf(user string) (*AccountRec, string, error) {
	key, err := basics.AcctUser(user)
	if err != nil {
		return nil, "", err
	}
	a := t.Accounts[key]
	if a == nil {
		return nil, key, basics.UserErr("There's no account called %s on this server. Check the spelling, or create one.", strings.TrimSpace(user))
	}
	a.touched = true
	return a, key, nil
}

// sessionOK checks a session token against the account's (t.mu held).
func (a *AccountRec) sessionOK(session string) bool {
	return a.Session != "" && len(session) == 64 && basics.SameSecret(a.Session, TokenHash(session))
}

// beforeKeep is how many signed-out sessions an account remembers.
const beforeKeep = 5

// signedOff ends the session, and remembers it (t.mu held).
func (a *AccountRec) signedOff() {
	if a.Session != "" {
		a.Before = append([]string{a.Session}, a.Before[:min(len(a.Before), beforeKeep-1)]...)
	}
	a.Session, a.Device, a.Since = "", "", ""
}

// wasIn: this session was signed in here not long ago. Only such a one is told
// where the account is signed in now: anyone can make one up and ask.
func (a *AccountRec) wasIn(session string) bool {
	h := TokenHash(session)
	for _, b := range a.Before {
		if len(session) == 64 && basics.SameSecret(b, h) {
			return true
		}
	}
	return false
}

// elsewhere is the "signed in on another device" message.
func (a *AccountRec) elsewhere(session string) error {
	if !a.wasIn(session) {
		return basics.UserErr(talk.NotIn, a.User)
	}
	if a.Session == "" {
		return basics.UserErr("You signed out of %s. Sign in again to use it here.", a.User)
	}
	return basics.UserErr("%s was signed in on another device (%s, since %s), so this page stopped. Sign in again to use it here; that signs the other device out.", a.User, a.Device, a.Since)
}

// tryAuth checks a password's or recovery code's auth value, counting wrong
// tries (t.mu held). Exactly one of auth and rec is used.
func (t *Tower) tryAuth(a *AccountRec, auth, rec string) error {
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
			t.Save()
		}
		return nil
	}
	return t.wrongTry(a, what, "")
}

// waitErr: the account is waiting after wrong tries.
func (a *AccountRec) waitErr() error {
	if wait := time.Until(time.Unix(a.Wait, 0)); wait > 0 {
		return door.Odd(door.OddWaiting, a.User, basics.LimitErr(fmt.Sprintf("Too many wrong tries for %s: wait %s before the next one.", a.User, basics.WaitText(wait))))
	}
	return nil
}

// authOK checks an auth value against the hash kept.
func authOK(hash, got string) bool {
	return len(got) == 64 && basics.SameSecret(hash, TokenHash(got))
}

// wrongTry counts a wrong try (t.mu held) and answers what to tell the user.
func (t *Tower) wrongTry(a *AccountRec, what, more string) error {
	now := time.Now()
	a.Fails++
	msg := fmt.Sprintf("Wrong %s for %s.%s", what, a.User, more)
	if a.Fails >= AcctFailsFree {
		wait := min(time.Minute<<min(a.Fails-AcctFailsFree, 6), basics.AcctLockMax)
		a.Wait = now.Add(wait).Unix()
		msg += fmt.Sprintf(" That's %d wrong tries in a row, so the next one has to wait %s.", a.Fails, basics.WaitText(wait))
	} else if left := AcctFailsFree - a.Fails; left <= 2 {
		msg += fmt.Sprintf(" %d more wrong and the account waits a minute between tries.", left)
	}
	t.Save()
	kind := map[string]string{"password": door.OddPassword, "recovery code": door.OddRecovery}[what] // door/odd.go
	if kind == "" {
		kind = door.OddCode
	}
	return door.Odd(kind, a.User, basics.UserErr("%s", msg))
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
func (t *Tower) signIn(a *AccountRec, device string) (session, was, since string) {
	if a.Session != "" {
		was, since = a.Device, a.Since
	}
	a.signedOff()
	session = basics.NewToken() + basics.NewToken()[:16] // 64 hex characters, like a backup token
	a.Session, a.Device, a.Since = TokenHash(session), deviceText(device), time.Now().UTC().Format("2 Jan 15:04 UTC")
	if b := t.backupOf(a); b != nil {
		b.TokenHash = a.Session // only this device may send copies now
	}
	return
}

func (t *Tower) acctCheck(r talk.AcctCheckReq) (talk.AcctCheckResp, error) {
	key, err := basics.AcctUser(r.User)
	if err != nil {
		return talk.AcctCheckResp{}, err
	}
	t.Mu.Lock()
	defer t.Mu.Unlock()
	return talk.AcctCheckResp{Free: t.Accounts[key] == nil}, nil
}

func (t *Tower) acctNew(from string, r talk.AcctNewReq) (talk.AcctNewResp, error) {
	key, err := basics.AcctUser(r.User)
	if err != nil {
		return talk.AcctNewResp{}, err
	}
	switch {
	case len(r.Auth) != 64 || len(r.Rec) != 64 || r.Auth == r.Rec:
		return talk.AcctNewResp{}, basics.UserErr("Bad sign-up values.")
	case len(r.WrapP) < 40 || len(r.WrapP) > 100 || len(r.WrapR) < 40 || len(r.WrapR) > 100:
		return talk.AcctNewResp{}, basics.UserErr("Bad locked keys.")
	case !talk.BackupIDOK(r.Backup, r.Auth):
		return talk.AcctNewResp{}, basics.UserErr("Bad backup id.")
	case len(r.Data) == 0 || len(r.Data) > BackupMax:
		return talk.AcctNewResp{}, basics.UserErr("A wallet must be between 1 byte and %s.", basics.SizeText(BackupMax))
	case len(r.Nonce) > nonceMost:
		return talk.AcctNewResp{}, basics.UserErr("Bad locked wallet.")
	}
	t.Mu.Lock()
	defer t.Mu.Unlock()
	if t.Accounts[key] != nil {
		return talk.AcctNewResp{}, basics.UserErr("The username %s is taken. Pick another.", strings.TrimSpace(r.User))
	}
	if t.Backups[r.Backup] != nil {
		return talk.AcctNewResp{}, basics.UserErr("That backup id is in use. Try again.")
	}
	if t.IsShared && t.guard != nil {
		if err := t.guard.NewAddress(from, len(t.Accounts), "account"); err != nil {
			return talk.AcctNewResp{}, err
		}
	}
	if err := t.backupRoom(nil, len(r.Data)); err != nil {
		return talk.AcctNewResp{}, err
	}
	if t.Accounts == nil {
		t.Accounts = map[string]*AccountRec{}
	}
	if t.Backups == nil {
		t.Backups = map[string]*BackupRec{}
	}
	id := r.Backup
	a := &AccountRec{User: strings.TrimSpace(r.User), AuthHash: TokenHash(r.Auth), RecHash: TokenHash(r.Rec), WrapP: r.WrapP, WrapR: r.WrapR,
		Backup: id, Created: time.Now().UTC().Format("2006-01-02 15:04")}
	t.Backups[id] = &BackupRec{Seq: r.Seq, Nonce: r.Nonce, Data: r.Data, At: a.Created, touched: true}
	a.touched = true
	t.Accounts[key] = a
	session, _, _ := t.signIn(a, r.Device)
	t.Save()
	return talk.AcctNewResp{Session: session}, nil
}

func (t *Tower) acctSignIn(r talk.AcctSignInReq) (talk.AcctSignInResp, error) {
	t.Mu.Lock()
	defer t.Mu.Unlock()
	a, _, err := t.accountOf(r.User)
	if err != nil {
		return talk.AcctSignInResp{}, door.Odd(door.OddNoUser, "", err)
	}
	off, err := t.signInAuth(a, r) // watchtower/twostep.go
	if err != nil {
		return talk.AcctSignInResp{}, err
	}
	b := t.backupOf(a)
	if b == nil {
		return talk.AcctSignInResp{}, basics.UserErr("The server has lost this account's wallet. Ask its operator.")
	}
	session, was, since := t.signIn(a, r.Device)
	t.Save()
	wrap := a.WrapP
	if r.Rec != "" {
		wrap = a.WrapR
	}
	return talk.AcctSignInResp{User: a.User, Session: session, Backup: a.Backup, Wrap: wrap, Elsewhere: was, Since: since,
		TwoStep: a.TwoStep != nil, TwoStepOff: off,
		Copy: talk.BackupGetResp{Seq: b.Seq, PrevSeq: b.PrevSeq, Nonce: b.Nonce, Data: b.Data, PrevNonce: b.PrevNonce, PrevData: b.PrevData}}, nil
}

func (t *Tower) acctSession(r talk.AcctSessionReq) (talk.AcctSessionResp, error) {
	t.Mu.Lock()
	defer t.Mu.Unlock()
	a, _, err := t.accountOf(r.User)
	if err != nil {
		return talk.AcctSessionResp{}, err
	}
	if a.sessionOK(r.Session) {
		return talk.AcctSessionResp{OK: true, TwoStep: a.TwoStep != nil}, nil
	}
	if !a.wasIn(r.Session) {
		return talk.AcctSessionResp{}, nil
	}
	return talk.AcctSessionResp{Elsewhere: a.Device, Since: a.Since}, nil
}

func (t *Tower) acctChange(r talk.AcctChangeReq) (talk.Empty, error) {
	t.Mu.Lock()
	defer t.Mu.Unlock()
	a, _, err := t.accountOf(r.User)
	if err != nil {
		return talk.Empty{}, err
	}
	if !a.sessionOK(r.Session) {
		return talk.Empty{}, a.elsewhere(r.Session)
	}
	if r.Rec != "" {
		r.Auth = ""
	}
	if err := t.tryAuth(a, r.Auth, r.Rec); err != nil {
		return talk.Empty{}, err
	}
	if r.NewAuth != "" {
		if len(r.NewAuth) != 64 || len(r.NewWrapP) < 40 || len(r.NewWrapP) > 100 {
			return talk.Empty{}, basics.UserErr("Bad new password values.")
		}
		a.AuthHash, a.WrapP = TokenHash(r.NewAuth), r.NewWrapP
	}
	if r.NewRec != "" {
		if len(r.NewRec) != 64 || len(r.NewWrapR) < 40 || len(r.NewWrapR) > 100 {
			return talk.Empty{}, basics.UserErr("Bad new recovery code values.")
		}
		a.RecHash, a.WrapR = TokenHash(r.NewRec), r.NewWrapR
	}
	t.Save()
	return talk.Empty{}, nil
}

func (t *Tower) acctSignOut(r talk.AcctSignOutReq) (talk.Empty, error) {
	t.Mu.Lock()
	defer t.Mu.Unlock()
	a, _, err := t.accountOf(r.User)
	if err != nil {
		return talk.Empty{}, err
	}
	if !a.sessionOK(r.Session) {
		return talk.Empty{}, nil // already signed out here
	}
	a.signedOff()
	if b := t.backupOf(a); b != nil {
		b.TokenHash = TokenHash(basics.NewToken()) // nobody may send copies until the next sign-in
	}
	t.Save()
	return talk.Empty{}, nil
}

func (t *Tower) AcctDelete(r talk.AcctDeleteReq) (talk.Empty, error) {
	t.Mu.Lock()
	defer t.Mu.Unlock()
	a, key, err := t.accountOf(r.User)
	if err != nil {
		return talk.Empty{}, err
	}
	if !a.sessionOK(r.Session) {
		return talk.Empty{}, a.elsewhere(r.Session)
	}
	if _, err := t.signInAuth(a, talk.AcctSignInReq{Auth: r.Auth, Code: r.Code}); err != nil {
		return talk.Empty{}, err
	}
	delete(t.Backups, a.Backup)
	delete(t.Accounts, key)
	t.Save()
	return talk.Empty{}, nil
}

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

// AccountsView lists the accounts, newest copy first (t.mu held).
func (t *Tower) AccountsView() []TowerAccountView {
	out := []TowerAccountView{}
	for _, a := range t.Accounts {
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

func (t *Tower) AccountAdmin(r TowerAccountReq) (talk.Empty, error) {
	t.Mu.Lock()
	defer t.Mu.Unlock()
	a, key, err := t.accountOf(r.User)
	if err != nil {
		return talk.Empty{}, err
	}
	switch r.Op {
	case "unlock":
		a.Fails, a.Wait = 0, 0
	case "twostep-off":
		a.TwoStep, a.TwoStepLast = nil, 0
	case "delete":
		delete(t.Backups, a.Backup)
		delete(t.Accounts, key)
	default:
		return talk.Empty{}, basics.UserErr("Unknown action.")
	}
	t.Save()
	return talk.Empty{}, nil
}

// backupOf is an account's wallet (t.mu held).
func (t *Tower) backupOf(a *AccountRec) *BackupRec {
	b := t.Backups[a.Backup]
	if b != nil {
		b.touched = true
	}
	return b
}

// accountFor is the account a backup id belongs to, if any (t.mu held).
func (t *Tower) accountFor(id string) *AccountRec {
	for _, a := range t.Accounts {
		if a.Backup == id {
			return a
		}
	}
	return nil
}

// accountHandlers adds the account endpoints to the watchtower's mux.
func (t *Tower) accountHandlers(m *http.ServeMux) {
	m.Handle("/v1/account/check", door.Handle(t.acctCheck))
	m.HandleFunc("/v1/account/new", func(w http.ResponseWriter, r *http.Request) {
		from := door.AddrOf(r)
		door.Handle(func(req talk.AcctNewReq) (talk.AcctNewResp, error) { return t.acctNew(from, req) })(w, r)
	})
	m.Handle("/v1/account/signin", door.Handle(t.acctSignIn))
	m.Handle("/v1/account/session", door.Handle(t.acctSession))
	m.Handle("/v1/account/change", door.Handle(t.acctChange))
	m.Handle("/v1/account/signout", door.Handle(t.acctSignOut))
	m.Handle("/v1/account/delete", door.Handle(t.AcctDelete))
	m.Handle("/v1/account/twostep", door.Handle(t.acctTwoStep)) // watchtower/twostep.go
	m.Handle("/v1/account/card", door.Handle(t.acctCard))       // wallet/friends.go
	m.Handle("/v1/account/find", door.Handle(t.acctFind))
	m.Handle("/v1/account/paid", door.Handle(t.AcctPaid)) // wallet/requests.go
	m.Handle("/v1/account/inbox", door.Handle(t.AcctInbox))
}
