package wallet

// The PIN lock of the browser wallet. A wallet's file normally sits in the
// browser's storage in plain text, so anyone at that computer can open it.
// With a PIN the file is sealed the way store/save_password.go seals files with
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
// After PinFree wrong tries in a row the next one waits a minute, then two,
// four... That only slows down someone using this page. Whoever copies the
// browser's storage can try PINs on their own computer, where a short number
// doesn't last long, so letters are allowed too. Test networks only. Not audited.

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"castlekeep-console/basics"
	"castlekeep-console/store"
)

const (
	pinMin       = 6
	pinMax       = 64
	PinFree      = 5 // wrong tries in a row before waiting
	pinTriesFile = "pin-tries"
	// What an error that asks for the PIN starts with (web/start/pin.js looks for it).
	PinAsk = "pin:"
)

var ErrPinAsk = errors.New(PinAsk + "Type your PIN.")

func newPinKey(pin string) (*store.SealKey, error) {
	if n := len([]rune(pin)); n < pinMin || n > pinMax {
		return nil, basics.UserErr("Use a PIN of at least %d digits or letters.", pinMin)
	}
	if strings.Count(pin, pin[:1]) == len(pin) || strings.Contains("01234567890 09876543210 abcdefghijklmnopqrstuvwxyz", strings.ToLower(pin)) {
		return nil, basics.UserErr("That PIN is one of the first anyone would try. Pick another.")
	}
	k, err := store.NewSealKey([]byte(pin))
	if err != nil {
		return nil, err
	}
	k.Pass, k.Pin = nil, &store.PinSeal{}
	return k, nil
}

// OpenPin reads a PIN-locked file. An account's wallet key opens it too
// (OpenSpare).
func OpenPin(sf *store.SealedFile, pin string) (*store.SealKey, error) {
	if sf.Pin == nil {
		return nil, basics.UserErr("That file has a password. Start that wallet once with -remove-password to save it plain, then load it here.")
	}
	if pin == "" {
		return nil, ErrPinAsk
	}
	if err := pinWait(); err != nil {
		return nil, err
	}
	_, k, err := store.Unseal(sf, []byte(pin))
	if errors.Is(err, store.ErrWrongPassword) {
		return nil, pinWrong()
	}
	if err != nil {
		return nil, err
	}
	PinRight()
	k.Pass, k.Pin = nil, sf.Pin
	return k, nil
}

// OpenSpare opens a PIN-locked file of an account with its wallet key.
func OpenSpare(sf *store.SealedFile, walletKey []byte) ([]byte, error) {
	if sf.Pin == nil {
		return nil, store.ErrWrongPassword
	}
	key, err := (acctKeys{wrap: walletKey}).unlockKey(pinLabel, sf.Pin.Spare)
	if err != nil {
		return nil, err
	}
	return sf.Open(key)
}

const pinLabel = "pin-spare"

// PinIs checks a PIN against the one the running wallet's file is sealed with.
func (w *Wallet) PinIs(pin string) error {
	w.Mu.Lock()
	k := w.First().Seal
	w.Mu.Unlock()
	if k == nil || k.Pin == nil {
		return nil
	}
	if pin == "" {
		return ErrPinAsk
	}
	if err := pinWait(); err != nil {
		return err
	}
	got, err := basics.Stretch([]byte(pin), k.Salt)
	if err != nil {
		return err
	}
	if !basics.SameSecret(string(k.Key), string(got)) {
		return pinWrong()
	}
	PinRight()
	return nil
}

// HasPin: the wallet's file is locked with a PIN.
func (w *Wallet) HasPin() bool {
	w.Mu.Lock()
	defer w.Mu.Unlock()
	k := w.First().Seal
	return k != nil && k.Pin != nil
}

// SetPin locks the wallet's file with a PIN from now on, or with "" saves it
// plain again. old is the PIN in use, if there is one.
func (w *Wallet) SetPin(old, pin string) error {
	if err := w.PinIs(old); err != nil {
		return err
	}
	var k *store.SealKey
	if pin != "" {
		var err error
		if k, err = newPinKey(pin); err != nil {
			return err
		}
	}
	w.Mu.Lock()
	defer w.Mu.Unlock()
	f := w.First()
	was := f.Seal
	f.Seal, f.LastSaved = k, nil // the same content, sealed another way
	f.Keep()
	if f.File != "" && f.SaveErr != "" {
		err := f.SaveErr
		f.Seal, f.LastSaved = was, nil
		return basics.UserErr("Couldn't save the wallet, so nothing was changed: %s", err)
	}
	return nil
}

// sealed seals data for the wallet's file, if it has a password or a PIN
// (w.mu held, w the first exchange's).
func (w *Wallet) sealed(data []byte) ([]byte, error) {
	if k := w.Seal; k != nil && k.Pin != nil {
		p := &store.PinSeal{Name: w.Name}
		if b := w.KeptCopy; b != nil && b.User != "" {
			p.User = b.User
			if p.Spare = k.Pin.Spare; !bytes.Equal(k.SpareFor, b.Key.Enc) {
				spare, err := (acctKeys{wrap: b.Key.Enc}).lockKey(pinLabel, k.Key)
				if err != nil {
					return nil, err
				}
				p.Spare, k.SpareFor = spare, b.Key.Enc
			}
		} else {
			k.SpareFor = nil
		}
		k.Pin = p
	}
	return store.SealIfSet(w.Seal, data)
}

// ------------------------------------------------------------------ wrong tries

type PinTries struct {
	Fails int
	Wait  int64 // no tries before this (Unix seconds)
}

func ReadTries() (p PinTries) {
	if data, err := store.ReadStored(pinTriesFile); err == nil {
		json.Unmarshal(data, &p)
	}
	return
}

func (p PinTries) Keep() {
	data, _ := json.Marshal(p)
	store.WriteStored(pinTriesFile, data)
}

func pinWait() error {
	p := ReadTries()
	// (A clock set back doesn't lock the wallet for longer than the longest wait.)
	if wait := time.Until(time.Unix(p.Wait, 0)); wait > 0 && wait <= basics.AcctLockMax {
		return basics.UserErr("Too many wrong tries: wait %s before the next one.", basics.WaitText(wait))
	}
	return nil
}

func pinWrong() error {
	p := ReadTries()
	p.Fails++
	msg := "Wrong PIN."
	if p.Fails >= PinFree {
		wait := min(time.Minute<<min(p.Fails-PinFree, 6), basics.AcctLockMax)
		p.Wait = time.Now().Add(wait).Unix()
		msg += fmt.Sprintf(" That's %d wrong tries in a row, so the next one has to wait %s.", p.Fails, basics.WaitText(wait))
	} else if left := PinFree - p.Fails; left <= 2 {
		msg += fmt.Sprintf(" %d more wrong and you have to wait between tries.", left)
	}
	p.Keep()
	return basics.UserErr("%s", msg)
}

func PinRight() {
	if p := ReadTries(); p != (PinTries{}) {
		PinTries{}.Keep()
	}
}
