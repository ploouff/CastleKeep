package store

// Password-protected save files for the exchange and the wallets. With
// -password, the program asks for a password and seals its file:
//
//	key  = scrypt(password, salt, N=32768, r=8, p=1) -> 32 bytes
//	file = AES-256-GCM(key, random nonce, the JSON that would have been saved)
//
// The sealed file is JSON too ({"castlekeep":"sealed", ...}), so it can be
// told apart from a plain one. A wrong password fails the GCM check, and
// nothing is loaded or changed. This keeps test keys out of plain sight on
// disk; it is not a substitute for a real wallet's key storage.
//
// Test networks only. Not audited.

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"castlekeep-console/basics"
)

const minPassword = 8

// SealKey is a password and the key derived from it for one salt.
type SealKey struct {
	Pass, Salt, Key []byte
	Pin             *PinSeal // the browser wallet's PIN (wallet/pin.go); nil: a password
	SpareFor        []byte   // the account's wallet key pin.Spare is locked with
}

type SealedFile struct {
	Castlekeep string `json:"castlekeep"` // always "sealed"
	KDF        string `json:"kdf"`        // "scrypt"
	N, R, P    int
	Salt       []byte
	Nonce      []byte
	Data       []byte
	Pin        *PinSeal `json:"pin,omitempty"` // wallet/pin.go
}

var ErrWrongPassword = errors.New("wrong password (or the file is damaged)")

// NewSealKey makes a key with a new random salt.
func NewSealKey(pass []byte) (*SealKey, error) {
	salt := basics.Random(16)
	key, err := basics.Stretch(pass, salt)
	if err != nil {
		return nil, err
	}
	return &SealKey{Pass: pass, Salt: salt, Key: key}, nil
}

// AsSealed reports whether data is a sealed file.
func AsSealed(data []byte) (*SealedFile, bool) {
	var sf SealedFile
	if json.Unmarshal(data, &sf) != nil || sf.Castlekeep != "sealed" {
		return nil, false
	}
	return &sf, true
}

func (k *SealKey) Seal(plain []byte) ([]byte, error) {
	locked, err := basics.Lock(k.Key, plain, "castlekeep")
	if err != nil {
		return nil, err
	}
	sf := SealedFile{Castlekeep: "sealed", KDF: "scrypt", N: basics.StretchN, R: basics.StretchR, P: basics.StretchP, Salt: k.Salt,
		Nonce: locked[:basics.LockStart], Data: locked[basics.LockStart:], Pin: k.Pin}
	return json.MarshalIndent(sf, "", " ")
}

// Unseal opens a sealed file with pass. The key it returns seals later saves
// with the same salt, so the password is only stretched once.
func Unseal(sf *SealedFile, pass []byte) ([]byte, *SealKey, error) {
	if sf.KDF != "scrypt" || sf.N <= 1 || sf.N > 1<<20 || sf.R <= 0 || sf.P <= 0 {
		return nil, nil, errors.New("the file uses settings this version doesn't know")
	}
	key, err := basics.StretchAs(pass, sf.Salt, sf.N, sf.R, sf.P)
	if err != nil {
		return nil, nil, err
	}
	plain, err := sf.Open(key)
	if err != nil {
		return nil, nil, err
	}
	return plain, &SealKey{Pass: pass, Salt: sf.Salt, Key: key}, nil
}

// Open reads a sealed file with its key.
func (sf *SealedFile) Open(key []byte) ([]byte, error) {
	plain, ok := basics.Unlock(key, append(sf.Nonce[:len(sf.Nonce):len(sf.Nonce)], sf.Data...), "castlekeep")
	if !ok {
		return nil, ErrWrongPassword
	}
	return plain, nil
}

// ReadSaved reads a save file, opening it with *k if it is sealed. It returns
// os.ErrNotExist (wrapped) if there is no file.
func ReadSaved(path string, k *SealKey) ([]byte, error) {
	data, _, err := ReadWhole(path, k)
	return data, err
}

// ReadWhole is ReadSaved, and also gives the key the file is sealed with
// (nil: it isn't). Its changes are sealed with the same one.
func ReadWhole(path string, k *SealKey) ([]byte, *SealKey, error) {
	data, err := ReadStored(path)
	if err != nil {
		return nil, nil, err
	}
	sf, sealed := AsSealed(data)
	if !sealed {
		return data, nil, nil
	}
	if k == nil {
		return nil, nil, fmt.Errorf("%s is protected with a password", path)
	}
	if k.Key != nil && bytes.Equal(k.Salt, sf.Salt) {
		plain, err := sf.Open(k.Key) // stretched already
		return plain, k, err
	}
	return Unseal(sf, k.Pass)
}

// SealIfSet seals data when the program has a password.
func SealIfSet(k *SealKey, data []byte) ([]byte, error) {
	if k == nil {
		return data, nil
	}
	return k.Seal(data)
}

// ------------------------------------------------------------------ asking for the password

var stdinLines = bufio.NewReader(os.Stdin)

// askPassword reads a password without showing it. CASTLEKEEP_PASSWORD is
// used instead when set (for scripts and tests).
func askPassword(prompt string) ([]byte, error) {
	if p := os.Getenv("CASTLEKEEP_PASSWORD"); p != "" {
		return []byte(p), nil
	}
	fmt.Print(prompt)
	fd := int(os.Stdin.Fd())
	if isTerminal(fd) {
		b, err := readHidden(fd)
		fmt.Println()
		return b, err
	}
	// Not a console (input piped in): read a line.
	line, err := stdinLines.ReadString('\n')
	if err != nil && err != io.EOF {
		return nil, err
	}
	return []byte(strings.TrimRight(line, "\r\n")), nil
}

// passwordFor works out the password for a program's save file at start:
//   - a sealed file always needs its password (3 tries);
//   - protect: a new password (asked twice) for a plain or missing file; a
//     plain file is copied aside first, since it holds keys in plain text;
//   - remove: the file is opened with its password and saved plain again.
//
// It returns the key to read the file with, and the key to save with (nil:
// plain).
func passwordFor(path, what string, protect, remove bool) (read, save *SealKey, err error) {
	data, rerr := os.ReadFile(path)
	if rerr == nil {
		if sf, sealed := AsSealed(data); sealed {
			for try := 0; try < 3; try++ {
				p, err := askPassword(fmt.Sprintf("Password for %s: ", what))
				if err != nil {
					return nil, nil, err
				}
				if _, k, err := Unseal(sf, p); err == nil {
					if remove {
						fmt.Println("The password is removed: the file is saved in plain text from now on.")
						return k, nil, nil
					}
					return k, k, nil
				} else if !errors.Is(err, ErrWrongPassword) || os.Getenv("CASTLEKEEP_PASSWORD") != "" {
					return nil, nil, err
				}
				fmt.Println("That password doesn't open it.")
			}
			return nil, nil, ErrWrongPassword
		}
	}
	if remove {
		fmt.Println("The file has no password, so there's nothing to remove.")
	}
	if !protect {
		return nil, nil, nil
	}
	var p []byte
	for {
		p1, err := askPassword(fmt.Sprintf("New password for %s (at least %d characters): ", what, minPassword))
		if err != nil {
			return nil, nil, err
		}
		if len(p1) < minPassword {
			if os.Getenv("CASTLEKEEP_PASSWORD") != "" {
				return nil, nil, fmt.Errorf("CASTLEKEEP_PASSWORD must be at least %d characters", minPassword)
			}
			fmt.Printf("Use at least %d characters.\n", minPassword)
			continue
		}
		p2, err := askPassword("Type it again: ")
		if err != nil {
			return nil, nil, err
		}
		if string(p1) != string(p2) {
			fmt.Println("The two don't match. Try again.")
			continue
		}
		p = p1
		break
	}
	k, err := NewSealKey(p)
	if err != nil {
		return nil, nil, err
	}
	if rerr == nil {
		aside := path + ".unprotected-" + time.Now().Format("20060102-150405")
		if err := os.WriteFile(aside, data, 0o600); err != nil {
			return nil, nil, fmt.Errorf("couldn't keep a copy of the old file: %v", err)
		}
		if more, err := os.ReadFile(ChangesFile(path)); err == nil {
			if err := os.WriteFile(ChangesFile(aside), more, 0o600); err != nil {
				return nil, nil, fmt.Errorf("couldn't keep a copy of the old file's changes: %v", err)
			}
		}
		fmt.Println("Your old file (keys in plain text) was copied to", aside)
		fmt.Println("Delete that copy yourself once you're happy the password works.")
	}
	return nil, k, nil
}

// StartSealed is StartFile with passwords: -fresh first, then the password
// (if the file has one, or protect/remove asks for a change), then loading.
// setSeal sets the program's key: the reading key while loading, then the
// key it saves with from now on.
func StartSealed(path, what string, fresh, protect, remove bool, setSeal func(*SealKey), load func(string) (bool, error)) bool {
	if fresh {
		if old, err := SetAside(path); err != nil {
			fmt.Println("Couldn't move the old file aside:", err)
			os.Exit(1)
		} else if old != "" {
			fmt.Println("Started fresh. The old file is now", old)
		}
	}
	rk, sk, err := passwordFor(path, what, protect, remove)
	if err != nil {
		fmt.Println("Couldn't open the saved data:", err)
		os.Exit(1)
	}
	setSeal(rk)
	loaded := StartFile(path, false, load)
	setSeal(sk)
	if sk != nil {
		fmt.Println("The saved file is protected with your password.")
	}
	return loaded
}

// SavedHow says how a program's file is kept, for its start message.
func SavedHow(k *SealKey) string {
	if k != nil {
		return "(protected with your password; test coins only)"
	}
	return "(private keys in plain text: test coins only; start with -password to protect it)"
}
