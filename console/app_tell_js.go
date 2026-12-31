//go:build js

package main

import "errors"

// tellPost: messages to the operator come from the programs on a server
// (app_tell.go), never from a browser.
func tellPost(to, title, text string) error { return errors.New("that doesn't work in a browser") }
