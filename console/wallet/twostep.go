package wallet

import (
	"net/url"
	"strings"

	"castlekeep-console/basics"
	"castlekeep-console/talk"
)

// twoStepKeyText is a key as the letters an app takes ("ABCD EFGH ...").
func twoStepKeyText(key []byte) string {
	s := basics.CodeEnc.EncodeToString(key)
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
	return "otpauth://totp/Castlekeep:" + url.PathEscape(name) + "?secret=" + basics.CodeEnc.EncodeToString(key) + "&issuer=Castlekeep"
}

// TwoStepSetup is what the page shows to set two-step sign-in up.
type TwoStepSetup struct {
	Key string // the key as letters, for typing into the app
	URI string // what the QR code holds
	QR  string // the QR code as SVG
}

// TwoStepStart makes a new key for two-step sign-in, kept until TwoStepOn
// (not saved: setting up again after a restart makes a new one).
func (w *Wallet) TwoStepStart() (TwoStepSetup, error) {
	user, _, towerURL, _, err := w.AcctSession()
	if err != nil {
		return TwoStepSetup{}, err
	}
	key := basics.Random(talk.TwoStepKeyLen)
	host := ""
	if u, err := url.Parse(towerURL); err == nil {
		host = u.Host
	}
	s := TwoStepSetup{Key: twoStepKeyText(key), URI: twoStepURI(key, user, host)}
	if c, err := qrEncode([]byte(s.URI)); err == nil {
		s.QR = c.svg("QR code for an authenticator app")
	}
	w.Mu.Lock()
	w.TwoStepNew = key
	w.Mu.Unlock()
	return s, nil
}

// TwoStepOn turns two-step sign-in on with the key from TwoStepStart, once a
// code made from it checks out.
func (w *Wallet) TwoStepOn(password, code string) error {
	w.Mu.Lock()
	key := w.TwoStepNew
	w.Mu.Unlock()
	if key == nil {
		return basics.UserErr("Start the setup again: the wallet restarted since the QR code was made.")
	}
	if c := basics.CleanCode(code); len(c) != 6 || strings.Trim(c, "0123456789") != "" {
		return basics.UserErr("Type the 6-digit code the app shows for Castlekeep.")
	}
	if err := w.twoStep(password, talk.AcctTwoStepReq{Op: "on", Key: key, Code: code}); err != nil {
		return err
	}
	w.Mu.Lock()
	w.TwoStepNew = nil
	w.Mu.Unlock()
	return nil
}

// TwoStepOff turns two-step sign-in off.
func (w *Wallet) TwoStepOff(password string) error {
	return w.twoStep(password, talk.AcctTwoStepReq{Op: "off"})
}

func (w *Wallet) twoStep(password string, req talk.AcctTwoStepReq) error {
	user, session, towerURL, _, err := w.AcctSession()
	if err != nil {
		return err
	}
	if password == "" {
		return basics.UserErr("Type your password.")
	}
	pk, err := PasswordKeys(user, password)
	if err != nil {
		return err
	}
	req.User, req.Session, req.Auth = user, session, pk.Auth
	var r talk.AcctTwoStepResp
	if err := BackupCall(towerURL, "/v1/account/twostep", req, &r); err != nil {
		return err
	}
	w.noteTwoStep(r.On)
	return nil
}

// noteTwoStep keeps whether the account has two-step sign-in on (saved with
// the account setting, for the page).
func (w *Wallet) noteTwoStep(on bool) {
	w.Mu.Lock()
	defer w.Mu.Unlock()
	if b := w.KeptCopy; b != nil && b.twoStep != on {
		b.twoStep = on
		w.Keep()
	}
}

// TwoStepIsOn says whether the wallet's account has two-step sign-in on.
func (w *Wallet) TwoStepIsOn() bool {
	w.Mu.Lock()
	defer w.Mu.Unlock()
	return w.KeptCopy != nil && w.KeptCopy.twoStep
}
