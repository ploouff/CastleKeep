package main

// Two-step sign-in for accounts (watchtower_accounts.go): besides the password, a
// 6-digit code from an authenticator app on a phone (Google Authenticator,
// Microsoft Authenticator, Authy, 2FAS...), the usual time-based codes of
// RFC 6238 (HMAC-SHA1, a new code every 30 seconds).
//
// It's optional and set up in Your wallet: the wallet makes a random key,
// shows it as a QR code (watchtower_twostep_qr.go) and as text, and turns it on once a code
// made from it is typed, so a phone that didn't take the key can't lock
// anyone out. The watchtower keeps the key (it has to, to check codes),
// accepts each code once, and counts wrong codes with wrong passwords
// (acctFailsFree, then a wait).
//
// The recovery code still signs in without the phone (a lost phone), and
// then turns two-step sign-in off, so it can be set up again on a new phone.
// The operator can turn it off too (tower.html).
//
// What it protects against: someone who knows or guesses the password
// signing in through the server. Not against someone who copies the
// server's files: they can still try passwords on their own computer and
// open the wallet's copy, as the notes in watchtower_accounts.go say.

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha1"
	"crypto/subtle"
	"encoding/binary"
	"fmt"
	"net/url"
	"strings"
	"time"
)

const (
	twoStepPeriod = 30 // seconds a code lasts
	twoStepSkew   = 1  // codes this many periods early or late still work (a phone's clock a little off)
)

const twoStepKeyLen = 20 // bytes of key (160 bits, as RFC 4226 suggests)

// twoStepAsk is the watchtower's answer when the password was right and a
// code is needed; the page then asks for the code.
const twoStepAsk = "This account uses two-step sign-in: type the 6-digit code from your authenticator app."

// totpCode is the 6-digit code for a key at a time step.
func totpCode(key []byte, step int64) string {
	var msg [8]byte
	binary.BigEndian.PutUint64(msg[:], uint64(step))
	m := hmac.New(sha1.New, key)
	m.Write(msg[:])
	h := m.Sum(nil)
	o := h[len(h)-1] & 0x0f
	n := binary.BigEndian.Uint32(h[o:o+4]) & 0x7fffffff
	return fmt.Sprintf("%06d", n%1_000_000)
}

// cleanCode drops spaces and dashes ("123 456").
func cleanCode(code string) string {
	return strings.Map(func(r rune) rune {
		if r == ' ' || r == '-' || r == '\t' {
			return -1
		}
		return r
	}, code)
}

// totpCheck finds the time step a code was made for, near now and after
// last (each code works once). used: it matches a step at or before last.
func totpCheck(key []byte, code string, now time.Time, last int64) (step int64, ok, used bool) {
	code = cleanCode(code)
	if len(code) != 6 {
		return 0, false, false
	}
	cur := now.Unix() / twoStepPeriod
	for d := int64(-twoStepSkew); d <= twoStepSkew; d++ {
		s := cur + d
		if subtle.ConstantTimeCompare([]byte(totpCode(key, s)), []byte(code)) == 1 {
			if s > last {
				return s, true, false
			}
			used = true
		}
	}
	return 0, false, used
}

// twoStepKeyText is a key as the letters an app takes ("ABCD EFGH ...").
func twoStepKeyText(key []byte) string {
	s := codeEnc.EncodeToString(key)
	var b strings.Builder
	for i := 0; i < len(s); i += 4 {
		if i > 0 {
			b.WriteByte(' ')
		}
		b.WriteString(s[i:min(i+4, len(s))])
	}
	return b.String()
}

// twoStepURI is what the QR code holds: the key, and names for the app's list.
func twoStepURI(key []byte, user, host string) string {
	name := user
	if host != "" {
		name += "@" + host
	}
	return "otpauth://totp/Castlekeep:" + url.PathEscape(name) + "?secret=" + codeEnc.EncodeToString(key) + "&issuer=Castlekeep"
}

// ------------------------------------------------------------------ the watchtower's side

// AcctTwoStepReq turns two-step sign-in on (Op "on", with the key and a code
// made from it) or off (Op "off"). Both need the session and the password.
type AcctTwoStepReq struct {
	User, Session, Auth, Op string
	Key                     []byte `json:",omitempty"`
	Code                    string `json:",omitempty"`
}
type AcctTwoStepResp struct{ On bool }

// signInAuth checks a sign-in: the password and, with two-step sign-in on, a
// code; or the recovery code, which turns two-step sign-in off (t.mu held).
// A right password without a code answers twoStepAsk and counts nothing;
// a wrong code counts as a wrong try.
func (t *Tower) signInAuth(a *accountRec, r AcctSignInReq) (twoStepOff bool, err error) {
	if r.Rec != "" || a.TwoStep == nil {
		if err := t.tryAuth(a, r.Auth, r.Rec); err != nil {
			return false, err
		}
		if r.Rec != "" && a.TwoStep != nil {
			a.TwoStep, a.TwoStepLast = nil, 0 // the recovery code stands in for the phone
			return true, nil
		}
		return false, nil
	}
	if err := a.waitErr(); err != nil {
		return false, err
	}
	if !authOK(a.AuthHash, r.Auth) {
		return false, t.wrongTry(a, "password", "")
	}
	if strings.TrimSpace(r.Code) == "" {
		return false, userErr("%s", twoStepAsk)
	}
	step, ok, used := totpCheck(a.TwoStep, r.Code, time.Now(), a.TwoStepLast)
	if !ok {
		more := " Check the phone's clock is right, and type the newest code."
		if used {
			more = " Each code works once: wait for the next one."
		}
		return false, t.wrongTry(a, "code from the authenticator app", more)
	}
	a.TwoStepLast = step
	a.Fails, a.Wait = 0, 0
	return false, nil
}

func (t *Tower) acctTwoStep(r AcctTwoStepReq) (AcctTwoStepResp, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	a, _, err := t.accountOf(r.User)
	if err != nil {
		return AcctTwoStepResp{}, err
	}
	if !a.sessionOK(r.Session) {
		return AcctTwoStepResp{}, a.elsewhere(r.Session)
	}
	if err := t.tryAuth(a, r.Auth, ""); err != nil {
		return AcctTwoStepResp{}, err
	}
	switch r.Op {
	case "on":
		if len(r.Key) != twoStepKeyLen {
			return AcctTwoStepResp{}, userErr("Bad two-step key.")
		}
		step, ok, _ := totpCheck(r.Key, r.Code, time.Now(), 0)
		if !ok {
			return AcctTwoStepResp{}, userErr("That code doesn't match. Type the newest code the app shows for Castlekeep (it changes every 30 seconds), and check the phone's clock is right.")
		}
		a.TwoStep, a.TwoStepLast = r.Key, step
	case "off":
		a.TwoStep, a.TwoStepLast = nil, 0
	default:
		return AcctTwoStepResp{}, userErr("Unknown two-step action.")
	}
	t.save()
	return AcctTwoStepResp{On: a.TwoStep != nil}, nil
}

// ------------------------------------------------------------------ the wallet's side

// TwoStepSetup is what the page shows to set two-step sign-in up.
type TwoStepSetup struct {
	Key string // the key as letters, for typing into the app
	URI string // what the QR code holds
	QR  string // the QR code as SVG
}

// TwoStepStart makes a new key for two-step sign-in, kept until TwoStepOn
// (not saved: setting up again after a restart makes a new one).
func (w *Wallet) TwoStepStart() (TwoStepSetup, error) {
	user, _, towerURL, _, err := w.acctSession()
	if err != nil {
		return TwoStepSetup{}, err
	}
	key := make([]byte, twoStepKeyLen)
	if _, err := rand.Read(key); err != nil {
		return TwoStepSetup{}, err
	}
	host := ""
	if u, err := url.Parse(towerURL); err == nil {
		host = u.Host
	}
	s := TwoStepSetup{Key: twoStepKeyText(key), URI: twoStepURI(key, user, host)}
	if c, err := qrEncode([]byte(s.URI)); err == nil {
		s.QR = c.svg("QR code for an authenticator app")
	}
	w.mu.Lock()
	w.twoStepNew = key
	w.mu.Unlock()
	return s, nil
}

// TwoStepOn turns two-step sign-in on with the key from TwoStepStart, once a
// code made from it checks out.
func (w *Wallet) TwoStepOn(password, code string) error {
	w.mu.Lock()
	key := w.twoStepNew
	w.mu.Unlock()
	if key == nil {
		return userErr("Start the setup again: the wallet restarted since the QR code was made.")
	}
	if c := cleanCode(code); len(c) != 6 || strings.Trim(c, "0123456789") != "" {
		return userErr("Type the 6-digit code the app shows for Castlekeep.")
	}
	if err := w.twoStep(password, AcctTwoStepReq{Op: "on", Key: key, Code: code}); err != nil {
		return err
	}
	w.mu.Lock()
	w.twoStepNew = nil
	w.mu.Unlock()
	return nil
}

// TwoStepOff turns two-step sign-in off.
func (w *Wallet) TwoStepOff(password string) error {
	return w.twoStep(password, AcctTwoStepReq{Op: "off"})
}

func (w *Wallet) twoStep(password string, req AcctTwoStepReq) error {
	user, session, towerURL, _, err := w.acctSession()
	if err != nil {
		return err
	}
	if password == "" {
		return userErr("Type your password.")
	}
	pk, err := passwordKeys(user, password)
	if err != nil {
		return err
	}
	req.User, req.Session, req.Auth = user, session, pk.Auth
	var r AcctTwoStepResp
	if err := backupCall(towerURL, "/v1/account/twostep", req, &r); err != nil {
		return err
	}
	w.noteTwoStep(r.On)
	return nil
}

// noteTwoStep keeps whether the account has two-step sign-in on (saved with
// the account setting, for the page).
func (w *Wallet) noteTwoStep(on bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if b := w.backup; b != nil && b.twoStep != on {
		b.twoStep = on
		w.save()
	}
}

// TwoStepIsOn says whether the wallet's account has two-step sign-in on.
func (w *Wallet) TwoStepIsOn() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.backup != nil && w.backup.twoStep
}
