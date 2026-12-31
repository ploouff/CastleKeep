//go:build !js

package main

// The page of "Try to rob it" (app_rob.go) on the website, at /rob.

import (
	_ "embed"
	"net/http"
	"strings"

	"castlekeep-console/door"
)

//go:embed web/rob.html
var robHTML string

//go:embed web/rob.js
var robJS string

const robHead = `
<meta name="description" content="You run a crooked exchange. One bitcoin sits in a vault you share with a customer. Get more than your part.">
<meta property="og:title" content="Rob this vault">
<meta property="og:description" content="You run a crooked exchange. One bitcoin sits in a vault you share with a customer. Get more than your part. (Practice coins, in your browser.)">`

func (a *webApp) rob(w http.ResponseWriter, r *http.Request) {
	a.mu.Lock()
	ready := a.built
	a.mu.Unlock()
	if !ready { // the wallet's program, which the page needs, is still being built
		http.Redirect(w, r, "./", http.StatusSeeOther)
		return
	}
	v := a.version()
	page := withVersion(robHTML, v, a.preload(v))
	door.ServePage(w, r, strings.Replace(page, "<title>", strings.TrimPrefix(robHead, "\n")+linkPicture(r, "rob", "rob-link.png", "Rob this vault: you run the exchange, Ann's bitcoin is inside. Practice coins only.")+"\n<title>", 1))
}
