package watchtower

// Two-step sign-in for accounts (wallet/accounts.go): besides the password, a
// 6-digit code from an authenticator app on a phone (Google Authenticator,
// Microsoft Authenticator, Authy, 2FAS...), the usual time-based codes of
// RFC 6238 (HMAC-SHA1, a new code every 30 seconds).
//
// It's optional and set up in Your wallet: the wallet makes a random key,
// shows it as a QR code (wallet/twostep_qr.go) and as text, and turns it on once a code
// made from it is typed, so a phone that didn't take the key can't lock
// anyone out. The watchtower keeps the key (it has to, to check codes),
// accepts each code once, and counts wrong codes with wrong passwords
// (AcctFailsFree, then a wait).
//
// The recovery code still signs in without the phone (a lost phone), and
// then turns two-step sign-in off, so it can be set up again on a new phone.
// The operator can turn it off too (tower.html).
//
// What it protects against: someone who knows or guesses the password
// signing in through the server. Not against someone who copies the
// server's files: they can still try passwords on their own computer and
// open the wallet's copy, as the notes in wallet/accounts.go say.

import (
	"crypto/hmac"
	"crypto/sha1"
	"encoding/binary"
	"fmt"
	"strings"
	"time"

	"castlekeep-console/basics"
	"castlekeep-console/talk"
)

const (
	TwoStepPeriod = 30 // seconds a code lasts
	twoStepSkew   = 1  // codes this many periods early or late still work (a phone's clock a little off)
)

// TwoStepAsk is the watchtower's answer when the password was right and a
// code is needed; the page then asks for the code.
const TwoStepAsk = "This account uses two-step sign-in: type the 6-digit code from your authenticator app."

// TotpCode is the 6-digit code for a key at a time step.
func TotpCode(key []byte, step int64) string {
	var msg [8]byte
	binary.BigEndian.PutUint64(msg[:], uint64(step))
	m := hmac.New(sha1.New, key)
	m.Write(msg[:])
	h := m.Sum(nil)
	o := h[len(h)-1] & 0x0f
	n := binary.BigEndian.Uint32(h[o:o+4]) & 0x7fffffff
	return fmt.Sprintf("%06d", n%1_000_000)
}

// TotpCheck finds the time step a code was made for, near now and after
// last (each code works once). used: it matches a step at or before last.
func TotpCheck(key []byte, code string, now time.Time, last int64) (step int64, ok, used bool) {
	code = basics.CleanCode(code)
	if len(code) != 6 {
		return 0, false, false
	}
	cur := now.Unix() / TwoStepPeriod
	for d := int64(-twoStepSkew); d <= twoStepSkew; d++ {
		s := cur + d
		if basics.SameSecret(TotpCode(key, s), code) {
			if s > last {
				return s, true, false
			}
			used = true
		}
	}
	return 0, false, used
}

// signInAuth checks a sign-in: the password and, with two-step sign-in on, a
// code; or the recovery code, which turns two-step sign-in off (t.mu held).
// A right password without a code answers TwoStepAsk and counts nothing;
// a wrong code counts as a wrong try.
func (t *Tower) signInAuth(a *AccountRec, r talk.AcctSignInReq) (twoStepOff bool, err error) {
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
		return false, basics.UserErr("%s", TwoStepAsk)
	}
	step, ok, used := TotpCheck(a.TwoStep, r.Code, time.Now(), a.TwoStepLast)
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

func (t *Tower) acctTwoStep(r talk.AcctTwoStepReq) (talk.AcctTwoStepResp, error) {
	t.Mu.Lock()
	defer t.Mu.Unlock()
	a, _, err := t.accountOf(r.User)
	if err != nil {
		return talk.AcctTwoStepResp{}, err
	}
	if !a.sessionOK(r.Session) {
		return talk.AcctTwoStepResp{}, a.elsewhere(r.Session)
	}
	if err := t.tryAuth(a, r.Auth, ""); err != nil {
		return talk.AcctTwoStepResp{}, err
	}
	switch r.Op {
	case "on":
		if len(r.Key) != talk.TwoStepKeyLen {
			return talk.AcctTwoStepResp{}, basics.UserErr("Bad two-step key.")
		}
		step, ok, _ := TotpCheck(r.Key, r.Code, time.Now(), 0)
		if !ok {
			return talk.AcctTwoStepResp{}, basics.UserErr("That code doesn't match. Type the newest code the app shows for Castlekeep (it changes every 30 seconds), and check the phone's clock is right.")
		}
		a.TwoStep, a.TwoStepLast = r.Key, step
	case "off":
		a.TwoStep, a.TwoStepLast = nil, 0
	default:
		return talk.AcctTwoStepResp{}, basics.UserErr("Unknown two-step action.")
	}
	t.Save()
	return talk.AcctTwoStepResp{On: a.TwoStep != nil}, nil
}
