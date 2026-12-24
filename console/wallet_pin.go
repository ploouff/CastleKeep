package main

// The PIN lock of the browser wallet. A wallet's file normally sits in the
// browser's storage in plain text, so anyone at that computer can open it.
// With a PIN the file is sealed the way app_save_password.go seals files with
// a password, so it can't be read or opened without the PIN; with the page
// open, "Lock now" makes the wallet refuse everything the page asks until the
// PIN is typed (it goes on watching its vaults and filling its orders).
//
// The PIN belongs to this browser: it isn't sent anywhere, and the copies on
// the server and downloaded backups don't have it. That's also the way back
// in without it: an account signs in with its password (its file holds the
// file's key a second time, locked with the account's wallet key, so nothing
// newer kept here is lost), other wallets come back from a backup.
//
// After pinFree wrong tries in a row the next one waits a minute, then two,
// four... That only slows down someone using this page. Whoever copies the
// browser's storage can try PINs on their own computer, where a short number
// doesn't last long, so letters are allowed too. Test networks only. Not audited.

import (
	"bytes"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

const (
	pinMin       = 6
	pinMax       = 64
	pinFree      = 5 // wrong tries in a row before waiting
	pinTriesFile = "pin-tries"
	// What an error that asks for the PIN starts with (web/boot.js looks for it).
	pinAsk = "pin:"
)

var errPinAsk = errors.New(pinAsk + "Type your PIN.")

// pinSeal is what a file sealed with a PIN has besides the seal itself: whose
// it is, so the start screen can list it, and its key locked with the
// account's wallet key.
type pinSeal struct {
	Name  string `json:"name,omitempty"`
	User  string `json:"user,omitempty"` // the account it belongs to
	Spare []byte `json:"spare,omitempty"`
}

func newPinKey(pin string) (*sealKey, error) {
	if n := len([]rune(pin)); n < pinMin || n > pinMax {
		return nil, userErr("Use a PIN of at least %d digits or letters.", pinMin)
	}
	if strings.Count(pin, pin[:1]) == len(pin) || strings.Contains("01234567890 09876543210 abcdefghijklmnopqrstuvwxyz", strings.ToLower(pin)) {
		return nil, userErr("That PIN is one of the first anyone would try. Pick another.")
	}
	k, err := newSealKey([]byte(pin))
	if err != nil {
		return nil, err
	}
	k.pass, k.pin = nil, &pinSeal{}
	return k, nil
}

// openPin reads a PIN-locked file. An account's wallet key opens it too
// (openSpare).
func openPin(sf *sealedFile, pin string) (*sealKey, error) {
	if sf.Pin == nil {
		return nil, userErr("That file has a password. Start that wallet once with -remove-password to save it plain, then load it here.")
	}
	if pin == "" {
		return nil, errPinAsk
	}
	if err := pinWait(); err != nil {
		return nil, err
	}
	_, k, err := unseal(sf, []byte(pin))
	if errors.Is(err, errWrongPassword) {
		return nil, pinWrong()
	}
	if err != nil {
		return nil, err
	}
	pinRight()
	k.pass, k.pin = nil, sf.Pin
	return k, nil
}

// openSpare opens a PIN-locked file of an account with its wallet key.
func openSpare(sf *sealedFile, walletKey []byte) ([]byte, error) {
	if sf.Pin == nil {
		return nil, errWrongPassword
	}
	key, err := (acctKeys{wrap: walletKey}).unlockKey(pinLabel, sf.Pin.Spare)
	if err != nil {
		return nil, err
	}
	return sf.open(key)
}

const pinLabel = "pin-spare"

// pinIs checks a PIN against the one the running wallet's file is sealed with.
func (w *Wallet) pinIs(pin string) error {
	w.mu.Lock()
	k := w.first().seal
	w.mu.Unlock()
	if k == nil || k.pin == nil {
		return nil
	}
	if pin == "" {
		return errPinAsk
	}
	if err := pinWait(); err != nil {
		return err
	}
	got, err := deriveKey([]byte(pin), k.salt, sealN, sealR, sealP)
	if err != nil {
		return err
	}
	if subtle.ConstantTimeCompare(got, k.key) != 1 {
		return pinWrong()
	}
	pinRight()
	return nil
}

// HasPin: the wallet's file is locked with a PIN.
func (w *Wallet) HasPin() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	k := w.first().seal
	return k != nil && k.pin != nil
}

// SetPin locks the wallet's file with a PIN from now on, or with "" saves it
// plain again. old is the PIN in use, if there is one.
func (w *Wallet) SetPin(old, pin string) error {
	if err := w.pinIs(old); err != nil {
		return err
	}
	var k *sealKey
	if pin != "" {
		var err error
		if k, err = newPinKey(pin); err != nil {
			return err
		}
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	f := w.first()
	was := f.seal
	f.seal, f.lastSaved = k, nil // the same content, sealed another way
	f.save()
	if f.file != "" && f.saveErr != "" {
		err := f.saveErr
		f.seal, f.lastSaved = was, nil
		return userErr("Couldn't save the wallet, so nothing was changed: %s", err)
	}
	return nil
}

// sealed seals data for the wallet's file, if it has a password or a PIN
// (w.mu held, w the first exchange's).
func (w *Wallet) sealed(data []byte) ([]byte, error) {
	if k := w.seal; k != nil && k.pin != nil {
		p := &pinSeal{Name: w.Name}
		if b := w.backup; b != nil && b.user != "" {
			p.User = b.user
			if p.Spare = k.pin.Spare; !bytes.Equal(k.spareFor, b.key.enc) {
				spare, err := (acctKeys{wrap: b.key.enc}).lockKey(pinLabel, k.key)
				if err != nil {
					return nil, err
				}
				p.Spare, k.spareFor = spare, b.key.enc
			}
		} else {
			k.spareFor = nil
		}
		k.pin = p
	}
	return sealIfSet(w.seal, data)
}

// ------------------------------------------------------------------ wrong tries

type pinTries struct {
	Fails int
	Wait  int64 // no tries before this (Unix seconds)
}

func readTries() (p pinTries) {
	if data, err := readStored(pinTriesFile); err == nil {
		json.Unmarshal(data, &p)
	}
	return
}

func (p pinTries) keep() {
	data, _ := json.Marshal(p)
	writeStored(pinTriesFile, data)
}

func pinWait() error {
	p := readTries()
	// (A clock set back doesn't lock the wallet for longer than the longest wait.)
	if wait := time.Until(time.Unix(p.Wait, 0)); wait > 0 && wait <= acctLockMax {
		return userErr("Too many wrong tries: wait %s before the next one.", waitText(wait))
	}
	return nil
}

func pinWrong() error {
	p := readTries()
	p.Fails++
	msg := "Wrong PIN."
	if p.Fails >= pinFree {
		wait := min(time.Minute<<min(p.Fails-pinFree, 6), acctLockMax)
		p.Wait = time.Now().Add(wait).Unix()
		msg += fmt.Sprintf(" That's %d wrong tries in a row, so the next one has to wait %s.", p.Fails, waitText(wait))
	} else if left := pinFree - p.Fails; left <= 2 {
		msg += fmt.Sprintf(" %d more wrong and you have to wait between tries.", left)
	}
	p.keep()
	return userErr("%s", msg)
}

func pinRight() {
	if p := readTries(); p != (pinTries{}) {
		pinTries{}.keep()
	}
}
