//go:build js

package health

import (
	"errors"
)

// TellPost: messages to the operator come from the programs on a server
// (health/tell.go), never from a browser.
func TellPost(to, title, text string) error { return errors.New("that doesn't work in a browser") }
