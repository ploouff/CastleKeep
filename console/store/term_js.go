//go:build js

package store

import (
	"errors"
)

// The browser wallet has no terminal: its file lives in the browser's own
// storage and isn't protected with a password.
func isTerminal(fd int) bool { return false }

func readHidden(fd int) ([]byte, error) {
	return nil, errors.New("no terminal to read a password from")
}
